package facts

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
	"github.com/darkraise/darkpanel/internal/modules/users"
)

const (
	// maxSudoers is how many files of sudo's rules are read.
	maxSudoers = 100
	// maxAliased and maxAliasDepth bound what the aliases of a list stand for:
	// some that name each other would never come to an end.
	maxAliased    = 20_000
	maxAliasDepth = 16
)

// sudoRS is where Debian and Ubuntu put sudo-rs, which Ubuntu 26.04 has for its
// sudo. It knows less than the classic one, which can be there as well under
// the name sudo.ws, and it reads sudoersRS in the place of sudoersFile.
const (
	sudoRS      = "/usr/lib/cargo/bin/sudo"
	sudoersRS   = "/etc/sudoers-rs"
	sudoersFile = "/etc/sudoers"
)

// readSudo reads the rules that allow every command as root on this host.
func (d *deps) readSudo(_ context.Context, env core.Env, _ Input) (reading, error) {
	k, err := d.disk()
	if err != nil {
		return reading{}, err
	}
	s := sudoEnv{disk: k, known: map[string]string{}}
	if s.accounts, _, err = d.accounts(env.Clock.Now()); err != nil {
		return reading{}, err
	}
	know := func(name string) {
		for _, key := range []string{name, strings.ToLower(name)} {
			if s.known[key] == "" {
				s.known[key] = name
			}
		}
	}
	for _, a := range s.accounts {
		know(a.Name)
		for _, group := range a.Groups {
			know("%" + group)
		}
	}
	if s.name, err = d.hostname(); err != nil {
		return reading{}, err
	}
	interfaces, err := d.interfaces()
	if err != nil {
		return reading{}, err
	}
	for _, i := range interfaces {
		if !i.Loopback {
			s.addresses = append(s.addresses, i.Addrs...)
		}
	}
	at, _, err := k.follow("/usr/bin/sudo", nobody)
	classic := err == nil && at != sudoRS || k.isFile("/usr/bin/sudo.ws")
	got, rules := reading{}, []SudoRule{}
	if k.isFile(sudoRS) {
		file := sudoersFile
		if k.isFile(sudoersRS) {
			file = sudoersRS
		}
		if rules, err = s.rules(false, file, &got); err != nil {
			return reading{}, err
		}
	}
	if classic {
		others := rules
		if rules, err = s.rules(true, sudoersFile, &got); err != nil {
			return reading{}, err
		}
		rules = either(s.accounts, rules, others)
	}
	got.set = func(f *Facts) { f.Sudo = rules }
	return k.with(got), nil
}

// either is the rules of one program with what others, those of a second one,
// allow an account beyond them: everybody can start both.
func either(accounts []users.AccountFact, rules, others []SudoRule) []SudoRule {
	last := func(rules []SudoRule, a users.AccountFact) (SudoRule, bool) {
		for _, r := range slices.Backward(rules) {
			if names(r.Who, a) {
				return r, true
			}
		}
		return SudoRule{}, false
	}
	for _, a := range accounts {
		o, other := last(others, a)
		if r, ok := last(rules, a); other && (!ok || r.Password && !o.Password) {
			rules = append(rules, SudoRule{Who: []string{a.Name}, File: o.File, Password: o.Password})
		}
	}
	return rules
}

// sudoEnv is what sudo knows of the host beside its rules.
type sudoEnv struct {
	disk      *disk
	accounts  []users.AccountFact
	known     map[string]string // the accounts and %groups by their names, also in small letters
	name      string
	addresses []netip.Prefix // without those of loopback
}

// rules reads the rules for every command as root of file and of those that it
// includes, as the classic sudo or sudo-rs takes them. It tells got what it
// could not follow.
func (e sudoEnv) rules(classic bool, file string, got *reading) ([]SudoRule, error) {
	s := &sudoers{sudoEnv: e, classic: classic, reading: map[string]bool{}, aliases: map[string][]sudoItem{}}
	if err := s.load(file); err != nil {
		return nil, err
	}
	for _, l := range s.lines {
		s.define(l)
	}
	s.settle()
	out := []SudoRule{}
	for _, l := range s.lines {
		out = append(out, s.allowed(l)...)
	}
	for _, why := range s.missed {
		if !slices.Contains(got.missed, why) {
			got.missed = append(got.missed, why)
		}
	}
	got.cut = got.cut || s.cut
	return out, nil
}

// sudoers are sudo's rules as its files hold them (sudoers(5)).
type sudoers struct {
	sudoEnv
	classic bool // the program is the classic sudo, not sudo-rs

	files   int
	reading map[string]bool // the files that include the one being read
	lines   []sudoLine
	cut     bool
	missed  []string

	aliases  map[string][]sudoItem // by kind and name, such as "User_Alias OPS"
	aliased  int                   // how many items the aliases of a list stood for so far
	defaults []sudoDefault
}

// sudoLine is a line of a file, with those that it goes on in.
type sudoLine struct {
	file   string
	number int
	text   string
}

// sudoItem is an entry of a list, such as !%ops.
type sudoItem struct {
	not  bool
	name string
}

// The settings of a Defaults line that change what a rule allows.
const (
	// sudoAsks says whether sudo asks for a password where a rule does not.
	sudoAsks = "authenticate"
	// sudoExempt is the group whose members sudo asks for nothing.
	sudoExempt = "exempt_group"
	// sudoRunas is whom a rule without a runas list is for.
	sudoRunas = "runas_default"
)

// sudoDefault is one of these settings with those that it is for.
type sudoDefault struct {
	line  sudoLine
	kind  byte // what list is about: '@' hosts, ':' users, '>' whom to become, '!' commands, ' ' nothing
	list  []sudoItem
	who   []string // of a list of users, as in a SudoRule; nil for everybody
	name  string
	value string // "" for one that is turned off
}

func (s *sudoers) miss(l sudoLine) {
	if why := fmt.Sprintf("%s line %d could not be followed", l.file, l.number); !slices.Contains(s.missed, why) {
		s.missed = append(s.missed, why)
	}
}

var sudoInclude = lazyregexp.New(`^[ \t]*[#@]include(dir)?[ \t]+(.*)$`)

// load reads the lines of a file and of those that it includes. A file that
// does not exist has none.
func (s *sudoers) load(file string) error {
	if s.files == maxSudoers {
		s.cut = true
		return nil
	}
	s.files++
	text, err := s.disk.read(file, maxSmall)
	switch {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, errAway):
		return nil
	case err != nil:
		return err
	}
	s.reading[file] = true
	defer delete(s.reading, file)
	line := sudoLine{file: file}
	number := 0
	for part := range strings.Lines(string(text)) {
		number++
		part = strings.TrimRight(part, " \t\r\n")
		if line.text == "" {
			line.number = number
			if m := sudoInclude.FindStringSubmatch(part); m != nil {
				s.include(line, m[1] != "", m[2])
				continue
			}
		}
		line.text += withoutComment(part)
		if part, ok := goesOn(line.text); ok {
			line.text = part + " "
			continue
		}
		s.lines = append(s.lines, line)
		line.text = ""
	}
	s.lines = append(s.lines, line)
	return nil
}

// include reads the file, or every file of the folder, that a line names.
func (s *sudoers) include(l sudoLine, folder bool, name string) {
	c := scan{rest: name}
	short, _, _ := strings.Cut(s.name, ".")
	name = strings.ReplaceAll(c.path(), "%h", short)
	if !path.IsAbs(name) {
		name = path.Join(path.Dir(l.file), name)
	}
	files := []string{name}
	if folder {
		files = nil
		_, names, err := s.disk.list(name)
		if err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, errAway) {
			s.miss(l)
		}
		for _, n := range names {
			if !strings.Contains(n, ".") && !strings.HasSuffix(n, "~") && s.disk.isFile(path.Join(name, n)) {
				files = append(files, path.Join(name, n))
			}
		}
	}
	for _, file := range files {
		if c.bad || s.reading[file] {
			s.miss(l)
		} else if err := s.load(file); err != nil {
			s.missed = append(s.missed, reason(err))
		}
	}
}

// withoutComment cuts a line before a # that begins a comment: one that is
// neither in quotes, nor behind a backslash, nor the start of an id.
func withoutComment(line string) string {
	quoted := false
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case '\\':
			i++
		case '"':
			quoted = !quoted
		case '#':
			id := strings.TrimPrefix(line[i+1:], "-")
			if !quoted && (id == "" || id[0] < '0' || id[0] > '9') {
				return line[:i]
			}
		}
	}
	return line
}

// scan reads a line from the left.
type scan struct {
	rest    string
	bad     bool // the line has a form that is not known
	rs      bool // it is sudo-rs that reads the line
	refused bool // sudo-rs leaves the line out, since it has a form that only the classic one knows
}

// classicOnly notes a form that sudo-rs does not know.
func (c *scan) classicOnly() { c.bad, c.refused = c.bad || c.rs, c.refused || c.rs }

// next skips blanks and reports whether mark comes then.
func (c *scan) next(mark string) bool {
	c.rest = strings.TrimLeft(c.rest, " \t")
	return strings.HasPrefix(c.rest, mark)
}

// take is next, and skips mark.
func (c *scan) take(mark string) bool {
	if !c.next(mark) {
		return false
	}
	c.rest = c.rest[len(mark):]
	return true
}

func (c *scan) want(ok bool) { c.bad = c.bad || !ok }

// upTo reads what stands in quotes, or else up to a character of end that has
// no backslash in front.
func (c *scan) upTo(end string) string {
	quoted := c.take(`"`)
	if quoted {
		end = `"`
	}
	var text []byte
	i := 0
	for ; i < len(c.rest) && strings.IndexByte(end, c.rest[i]) < 0; i++ {
		if c.rest[i] == '\\' && i+1 < len(c.rest) {
			i++
		}
		text = append(text, c.rest[i])
	}
	c.rest = c.rest[i:]
	c.want(len(text) > 0 && (!quoted || c.take(`"`)))
	return string(text)
}

func (c *scan) path() string { return c.upTo(" \t") }

// name reads the name of an account, a group or an alias.
func (c *scan) name() string {
	if c.take("%:") { // a group of another source
		return "%:" + c.upTo(" \t,:=!()")
	}
	if c.next("+") { // a netgroup
		c.classicOnly()
	}
	return c.upTo(" \t,:=!()")
}

// hostName reads a name or an address, which can hold colons.
func (c *scan) hostName() string {
	c.next("")
	word := c.rest
	if i := strings.IndexAny(word, " \t,=!"); i >= 0 {
		word = word[:i]
	}
	if _, ok := network(word); ok {
		c.classicOnly()
		c.rest = c.rest[len(word):]
		return word
	}
	return c.name()
}

var (
	// sudoHostName is one without a pattern.
	sudoHostName = lazyregexp.New(`^[A-Za-z0-9._-]+$`)
	sudoDigest   = lazyregexp.New(`^sha(224|256|384|512)[ \t]*:[ \t]*[^ \t,]+[ \t]*,?[ \t]*`)
	sudoAlias    = lazyregexp.New(`^[A-Z][A-Z0-9_]*$`)
	// sudoCommandName is how a command begins: with an alias, a path, a
	// regular expression or a word of sudo's own.
	sudoCommandName = lazyregexp.New(`^([A-Z][A-Z0-9_]*$|[/^]|(sudoedit|list)([ \t]|$))`)
	// sudoExpression is a regular expression, which can hold a comma.
	sudoExpression = lazyregexp.New(`^(\^(?:[^\\]|\\.)*?\$)(?:[ \t,:]|$)`)
	sudoTag        = lazyregexp.New(`^(NO)?(PASSWD|EXEC|FOLLOW|INTERCEPT|LOG_INPUT|LOG_OUTPUT|MAIL|SETENV)[ \t]*:`)
	sudoOption     = lazyregexp.New(`^(ROLE|TYPE|PRIVS|LIMITPRIVS|APPARMOR_PROFILE|TIMEOUT|CWD|CHROOT)[ \t]*=`)
)

// otherCommand stands for every command that is neither ALL nor an alias.
const otherCommand = "/"

// command reads a command with its arguments, which it drops.
func (c *scan) command() string {
	c.next("")
	digest := false
	for m := sudoDigest.FindString(c.rest); m != ""; m = sudoDigest.FindString(c.rest) {
		c.rest, digest = c.rest[len(m):], true
		c.classicOnly()
	}
	if strings.HasPrefix(c.rest, "^") {
		c.classicOnly()
	}
	i := 0
	for i < len(c.rest) && c.rest[i] != ',' && c.rest[i] != ':' {
		switch begins := i == 0 || c.rest[i-1] == ' ' || c.rest[i-1] == '\t'; {
		case begins && c.rest[i] == '^':
			m := sudoExpression.FindStringSubmatch(c.rest[i:])
			if m == nil {
				c.bad = true
				return otherCommand
			}
			i += len(m[1])
		case c.rest[i] == '\\':
			i += 2
		default:
			i++
		}
	}
	i = min(i, len(c.rest))
	text := strings.TrimRight(c.rest[:i], " \t")
	c.rest = c.rest[i:]
	c.want(sudoCommandName.MatchString(text))
	if digest || !sudoAlias.MatchString(text) {
		return otherCommand
	}
	return text
}

// list reads entries with a comma between them.
func (c *scan) list(read func() string) []sudoItem {
	var out []sudoItem
	for {
		var it sudoItem
		for c.take("!") {
			it.not = !it.not
		}
		it.name = read()
		out = append(out, it)
		if c.bad || !c.take(",") {
			return out
		}
	}
}

// ended reports whether nothing of a line is left. sudo passes over the whole
// line otherwise; so does the reader, and says so unless it is sure.
func (s *sudoers) ended(l sudoLine, c *scan) bool {
	if !c.bad && c.next("") && c.rest == "" {
		return true
	}
	if !c.refused {
		s.miss(l)
	}
	return false
}

// define reads a line that defines aliases or sets defaults; any other is
// left to allowed.
func (s *sudoers) define(l sudoLine) {
	c := &scan{rest: l.text, rs: !s.classic}
	c.next("")
	kind, _, _ := strings.Cut(c.rest, " ")
	kind, _, _ = strings.Cut(kind, "\t")
	switch {
	case strings.HasPrefix(kind, "Defaults"):
		c.take("Defaults")
		s.setDefaults(l, c)
	case slices.Contains([]string{"User_Alias", "Runas_Alias", "Host_Alias", "Cmnd_Alias", "Cmd_Alias"}, kind):
		c.take(kind)
		read := c.name
		switch kind {
		case "Host_Alias":
			read = c.hostName
		case "Cmnd_Alias", "Cmd_Alias":
			kind, read = "Cmnd_Alias", c.command
		}
		for {
			name := c.name()
			c.want(sudoAlias.MatchString(name) && name != "ALL" && c.take("="))
			if c.bad {
				break
			}
			list := c.list(read)
			if key := kind + " " + name; !c.bad && s.aliases[key] == nil { // sudo keeps the first
				s.aliases[key] = list
			}
			if c.bad || !c.take(":") {
				break
			}
		}
		s.ended(l, c)
	}
}

// setDefaults reads the rest of a line behind the word Defaults.
func (s *sudoers) setDefaults(l sudoLine, c *scan) {
	set := sudoDefault{line: l, kind: ' '}
	if c.rest != "" && strings.IndexByte("@:>!", c.rest[0]) >= 0 {
		set.kind = c.rest[0]
		c.rest = c.rest[1:]
		read := c.name
		switch set.kind {
		case '@':
			read = c.hostName
		case '!':
			read = func() string { return c.upTo(" \t,:=") }
		}
		set.list = c.list(read)
	}
	var found []sudoDefault
	for more := true; more && !c.bad; more = c.take(",") {
		not := false
		for c.take("!") {
			not = !not
		}
		c.next("")
		name := c.rest
		if i := strings.IndexAny(name, "=+-, \t"); i >= 0 {
			name = name[:i]
		}
		c.rest = c.rest[len(name):]
		set.name, set.value = name, ""
		sets := c.take("=")
		if sets || c.take("+=") || c.take("-=") {
			set.value = c.upTo(" \t,=#")
			c.want(!not)
		}
		c.want(name != "")
		switch {
		case name == sudoAsks && set.value == "": // it is a switch
			if !not {
				set.value = "yes"
			}
		case name == sudoExempt && (sets || not):
		case name == sudoRunas && sets:
		default:
			continue
		}
		found = append(found, set)
	}
	if s.ended(l, c) && s.classic { // sudo-rs does not know any of them
		s.defaults = append(s.defaults, found...)
	}
}

// flat is a list with the entries of an alias in the place of its name, each
// turned round where a ! stands in front of that: the last entry that fits
// decides in sudo, inside an alias as outside.
func (s *sudoers) flat(l sudoLine, kind string, list []sudoItem) []sudoItem {
	s.aliased = 0
	return s.unfold(l, kind, list, false, maxAliasDepth)
}

func (s *sudoers) unfold(l sudoLine, kind string, list []sudoItem, not bool, depth int) []sudoItem {
	var out []sudoItem
	for _, it := range list {
		it.not = it.not != not
		members, ok := s.aliases[kind+" "+it.name]
		switch {
		case ok && (depth == 0 || s.aliased > maxAliased), strings.HasPrefix(it.name, "+"), strings.HasPrefix(it.name, "%:"):
			// Aliases that name each other, a netgroup, and a group that only
			// another service knows.
			s.miss(l)
		case ok:
			s.aliased += len(members)
			out = append(out, s.unfold(l, kind, members, it.not, depth-1)...)
		default:
			out = append(out, it)
		}
	}
	return out
}

// decide reports whether the last entry of list that fits is one without a !,
// and whether any fits.
func decide(list []sudoItem, fits func(name string) bool) (yes, some bool) {
	for _, it := range slices.Backward(list) {
		if fits(it.name) {
			return !it.not, true
		}
	}
	return false, false
}

// people writes a list of accounts and groups as a SudoRule names them.
func (s *sudoers) people(l sudoLine, kind string, list []sudoItem) []string {
	var out []string
	for _, it := range s.flat(l, kind, list) {
		name := s.person(it.name)
		if name == "" {
			s.miss(l)
			continue
		}
		if it.not {
			name = "!" + name
		}
		out = append(out, name)
	}
	return out
}

// person is an account or a %group by the name that the host has for it, ""
// for a group's id that no group has. The classic sudo does not tell large
// letters from small ones.
func (s *sudoers) person(name string) string {
	if id, ok := strings.CutPrefix(name, "%#"); ok {
		gid, err := strconv.Atoi(id)
		group := ""
		if err == nil {
			group = s.disk.d.group(gid)
		}
		if group == "" {
			return ""
		}
		name = "%" + group
	}
	if s.classic && s.known[name] == "" && name != "ALL" {
		name = cmp.Or(s.known[strings.ToLower(name)], name)
	}
	return name
}

// names reports whether the entries of a SudoRule are for an account: the
// last one that fits it decides.
func names(who []string, a users.AccountFact) bool {
	for _, entry := range slices.Backward(who) {
		name, not := strings.CutPrefix(entry, "!")
		group, isGroup := strings.CutPrefix(name, "%")
		if name == "ALL" || name == a.Name || name == "#"+strconv.Itoa(a.UID) || isGroup && slices.Contains(a.Groups, group) {
			return !not
		}
	}
	return false
}

// here reports whether an entry of a list of hosts is for this one.
func (s *sudoers) here(name string) bool {
	switch {
	case name == "ALL":
		return true
	case !s.classic:
		return name == s.name
	}
	if net, ok := network(name); ok {
		return slices.ContainsFunc(s.addresses, func(p netip.Prefix) bool {
			return net.Contains(p.Addr()) || net.IsSingleIP() && net.Addr() == p.Masked().Addr()
		})
	}
	host := s.name
	if !strings.Contains(name, ".") {
		host, _, _ = strings.Cut(host, ".")
	}
	fits, err := path.Match(strings.ToLower(name), strings.ToLower(host))
	return err == nil && fits
}

// network reads an address or a network, whose size may be written as a mask.
func network(s string) (netip.Prefix, bool) {
	addr, size, sized := strings.Cut(s, "/")
	a, err := netip.ParseAddr(addr)
	if err != nil {
		return netip.Prefix{}, false
	}
	bits := a.BitLen()
	if sized {
		if bits, err = strconv.Atoi(size); err != nil {
			mask := net.ParseIP(size).To4()
			ones, all := net.IPMask(mask).Size()
			if mask == nil || all == 0 || !a.Is4() {
				return netip.Prefix{}, false
			}
			bits = ones
		}
	}
	p := netip.PrefixFrom(a, bits)
	return p.Masked(), p.IsValid()
}

// settle keeps the defaults that hold on this host for every command as root.
// sudo takes those for commands after all others.
func (s *sudoers) settle() {
	var out, last []sudoDefault
	for _, d := range s.defaults {
		holds := true
		if d.name == sudoExempt && d.value != "" {
			if d.value = s.person("%" + d.value); d.value == "" {
				s.miss(d.line)
			}
		}
		switch d.kind {
		case '@':
			holds, _ = decide(s.flat(d.line, "Host_Alias", d.list), s.here)
		case ':':
			d.who = append([]string{}, s.people(d.line, "User_Alias", d.list)...)
		case '>':
			holds = names(s.people(d.line, "Runas_Alias", d.list), s.root())
		case '!':
			if every, _ := decide(s.flat(d.line, "Cmnd_Alias", d.list), isEvery); every {
				last = append(last, d)
			}
			continue
		}
		if holds {
			out = append(out, d)
		}
	}
	s.defaults = append(out, last...)
}

// setting is what the last of the defaults that hold for an account says of
// name, else unset.
func (s *sudoers) setting(a users.AccountFact, name, unset string) string {
	for _, d := range slices.Backward(s.defaults) {
		if d.name == name && (d.who == nil || names(d.who, a)) {
			return d.value
		}
	}
	return unset
}

// asks reports whether sudo asks an account for its password; tag is what the
// rule says of that, nil for nothing.
func (s *sudoers) asks(a users.AccountFact, tag *bool) bool {
	if exempt := s.setting(a, sudoExempt, ""); exempt != "" && names([]string{exempt}, a) {
		return false
	}
	if tag != nil {
		return *tag
	}
	return s.setting(a, sudoAsks, "yes") != ""
}

func isEvery(command string) bool { return command == "ALL" }

func (s *sudoers) root() users.AccountFact {
	for _, a := range s.accounts {
		if a.Name == "root" {
			return a
		}
	}
	return users.AccountFact{Name: "root", Groups: []string{"root"}}
}

// sudoCommand is a command of a rule.
type sudoCommand struct {
	command  sudoItem
	runas    []sudoItem
	hasRunas bool
	asks     *bool // what its tag says of a password
	timed    bool  // it is allowed at some times only
}

// allowed reads a line that says who may do what. Of each host's commands the
// last one that is every command, to be run as root, counts.
func (s *sudoers) allowed(l sudoLine) []SudoRule {
	c := &scan{rest: l.text, rs: !s.classic}
	c.next("")
	word, _, _ := strings.Cut(c.rest, " ")
	word, _, _ = strings.Cut(word, "\t")
	if c.rest == "" || strings.HasPrefix(word, "Defaults") || strings.HasSuffix(word, "_Alias") {
		return nil
	}
	who := c.list(c.name)
	var out []SudoRule
	for !c.bad {
		hosts := c.list(c.hostName)
		if slices.ContainsFunc(hosts, func(h sudoItem) bool { return !sudoHostName.MatchString(h.name) }) {
			c.classicOnly()
		}
		c.want(c.take("="))
		commands := c.commands()
		if c.bad {
			break
		}
		if yes, _ := decide(s.flat(l, "Host_Alias", hosts), s.here); yes {
			out = append(out, s.rule(l, who, commands)...)
		}
		if !c.take(":") {
			break
		}
	}
	if !s.ended(l, c) {
		return nil
	}
	return out
}

func (s *sudoers) rule(l sudoLine, who []sudoItem, commands []sudoCommand) []SudoRule {
	anybody := users.AccountFact{UID: -1} // whom no default names
	for _, cmd := range slices.Backward(commands) {
		yes, every := decide(s.flat(l, "Cmnd_Alias", []sudoItem{cmd.command}), isEvery)
		if !every || cmd.hasRunas && !names(s.people(l, "Runas_Alias", cmd.runas), s.root()) {
			continue
		}
		if cmd.timed {
			s.miss(l)
			return nil
		}
		r := SudoRule{Who: s.people(l, "User_Alias", who), File: l.file, Password: true}
		if !cmd.hasRunas {
			r.Who = s.asRoot(r.Who, anybody)
		}
		if len(r.Who) == 0 {
			return nil
		}
		// A rule that denies every command takes the right away as well as one
		// that asks for a password.
		if !yes {
			return []SudoRule{r}
		}
		r.Password = s.asks(anybody, cmd.asks)
		differs := SudoRule{File: l.file, Password: !r.Password}
		for _, a := range s.accounts {
			if names(r.Who, a) && s.asks(a, cmd.asks) == differs.Password {
				differs.Who = append(differs.Who, a.Name)
			}
		}
		if differs.Who != nil {
			return []SudoRule{r, differs}
		}
		return []SudoRule{r}
	}
	return nil
}

// asRoot limits who to those for whom a rule without a runas list is about
// root, as it is until Defaults say otherwise for some accounts or for
// anybody.
func (s *sudoers) asRoot(who []string, anybody users.AccountFact) []string {
	fits := func(a users.AccountFact) bool {
		who := s.setting(a, sudoRunas, "root")
		return strings.EqualFold(who, "root") || who == "#0"
	}
	mostly := fits(anybody)
	var out []string
	if mostly {
		out = who
	}
	for _, a := range s.accounts {
		switch {
		case !names(who, a) || fits(a) == mostly:
		case mostly:
			out = append(out, "!"+a.Name)
		default:
			out = append(out, a.Name)
		}
	}
	return out
}

// commands reads the commands of a rule for some hosts. What stands in front
// of one holds for those after it, until they say something else.
func (c *scan) commands() []sudoCommand {
	var out []sudoCommand
	var now sudoCommand
	for {
		if c.take("(") {
			now.runas, now.hasRunas = nil, true
			if !c.next(":") && !c.next(")") {
				now.runas = c.list(c.name)
			}
			if c.take(":") {
				if !c.next(")") {
					c.list(c.name) // the groups
				} else if now.runas != nil {
					c.want(c.rs)
				}
			}
			c.want(c.take(")"))
		}
		for {
			c.next("")
			if m := sudoTag.FindStringSubmatch(c.rest); m != nil {
				asks := m[1] == ""
				switch {
				case m[2] == "PASSWD":
					now.asks = &asks
				case m[2] == "INTERCEPT" && asks:
					c.classicOnly()
				}
				c.rest = c.rest[len(m[0]):]
			} else if m := sudoOption.FindStringSubmatch(c.rest); m != nil {
				if m[1] != "CWD" && m[1] != "APPARMOR_PROFILE" {
					c.classicOnly()
				}
				c.rest = c.rest[len(m[0]):]
				c.path()
			} else if c.next("NOTBEFORE") || c.next("NOTAFTER") {
				c.classicOnly()
				now.timed = true
				_, c.rest, _ = strings.Cut(c.rest, "=")
				c.path()
			} else {
				break
			}
		}
		now.command = sudoItem{}
		for c.take("!") {
			now.command.not = !now.command.not
		}
		now.command.name = c.command()
		out = append(out, now)
		if c.bad || !c.take(",") {
			return out
		}
	}
}
