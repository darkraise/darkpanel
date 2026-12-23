package facts

import (
	"errors"
	"io/fs"
	"maps"
	"net/netip"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/darkraise/darkpanel/internal/lazyregexp"
)

// localUnitDir is where the units of the host's own admin are.
const localUnitDir = "/etc/systemd/system"

// unitDirs are the folders of systemd's unit files; a file in one of them
// hides a file of the same name in those after it.
func unitDirs() []string {
	return []string{localUnitDir, "/run/systemd/system", "/run/systemd/generator", "/usr/local/lib/systemd/system", "/usr/lib/systemd/system",
		"/run/systemd/generator.late"}
}

// unitLine is a setting in a unit's file or in a drop-in.
type unitLine struct {
	section, key, value string
	local               bool // the file is in localUnitDir and no link
}

// parseUnit reads a unit file or a drop-in (systemd.syntax(7)). Like systemd it
// reads no further than a section without its closing bracket.
func parseUnit(text []byte) []unitLine {
	var out []unitLine
	section, open := "", ""
	take := func(line string) bool {
		line = strings.TrimSpace(line)
		if name, ok := strings.CutPrefix(line, "["); ok {
			section, ok = strings.CutSuffix(name, "]")
			return ok
		}
		if key, value, ok := strings.Cut(line, "="); ok {
			out = append(out, unitLine{section: section, key: strings.TrimSpace(key), value: strings.TrimSpace(value)})
		}
		return true
	}
	for line := range strings.Lines(string(text)) {
		line = strings.TrimRight(line, "\r\n")
		if start := strings.TrimSpace(line); strings.HasPrefix(start, "#") || strings.HasPrefix(start, ";") {
			continue
		}
		if part, ok := goesOn(line); ok {
			open += part + " "
			continue
		}
		if !take(open + line) {
			return out
		}
		open = ""
	}
	take(open)
	return out
}

// goesOn reports whether a line goes on in the next one, as it does behind a
// backslash that is not the second of a pair, and returns it without that.
func goesOn(line string) (string, bool) {
	if n := len(line) - len(strings.TrimRight(line, `\`)); n%2 == 0 {
		return line, false
	}
	return line[:len(line)-1], true
}

// localUnits lists the units that a file or a drop-in in localUnitDir is for,
// of the two kinds that start programs.
func (k *disk) localUnits() ([]string, error) {
	dir, names, err := k.list(localUnitDir)
	if err != nil {
		return nil, err
	}
	units := map[string]bool{}
	for _, name := range names {
		n, err := k.look(path.Join(dir, name))
		unit, dropIns := strings.CutSuffix(name, ".d")
		runs := slices.Contains([]string{".service", ".socket"}, path.Ext(unit))
		if runs && err == nil && (n.isFile() || dropIns && n.isDir()) {
			units[unit] = true
		}
	}
	return slices.Sorted(maps.Keys(units)), nil
}

// unit reads the settings of a service or a socket in the order in which
// systemd takes them: those of its file, then those of its drop-ins by their
// names. It leaves out those that stand in a section of another kind, as
// systemd does. A unit that has no file, or whose file is masked, never starts
// and has none.
func (k *disk) unit(name string) ([]unitLine, error) {
	names := []string{name}
	if before, _, ok := strings.Cut(name, "@"); ok {
		names = append(names, before+"@"+path.Ext(name))
	}
	file, text, err := k.unitFile(names)
	if err != nil || len(text) == 0 {
		return nil, err
	}
	out := k.linesOf(file, text)
	dropIns := map[string]string{} // by their names
	for _, name := range slices.Backward(names) {
		for _, dir := range slices.Backward(unitDirs()) {
			_, files, err := k.list(path.Join(dir, name+".d"))
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return nil, err
			}
			for _, f := range files {
				if strings.HasSuffix(f, ".conf") {
					dropIns[f] = path.Join(dir, name+".d", f)
				}
			}
		}
	}
	for _, f := range slices.Sorted(maps.Keys(dropIns)) {
		text, err := k.read(dropIns[f], maxSmall)
		if err != nil && !errors.Is(err, errNull) && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		out = append(out, k.linesOf(dropIns[f], text)...)
	}
	section := map[string]string{".service": "Service", ".socket": "Socket"}[path.Ext(name)]
	return slices.DeleteFunc(out, func(l unitLine) bool { return l.section != section }), nil
}

// unitFile reads the file of the first of names that has one. It is empty for
// a unit that is masked.
func (k *disk) unitFile(names []string) (file string, text []byte, err error) {
	for _, name := range names {
		for _, dir := range unitDirs() {
			file := path.Join(dir, name)
			text, err := k.read(file, maxSmall)
			switch {
			case errors.Is(err, fs.ErrNotExist):
				continue
			case errors.Is(err, errNull):
				return file, nil, nil
			}
			return file, text, err
		}
	}
	return "", nil, nil
}

func (k *disk) linesOf(file string, text []byte) []unitLine {
	lines := parseUnit(text)
	local := strings.HasPrefix(file, localUnitDir+"/") && !k.isLink(file)
	for i := range lines {
		lines[i].local = local
	}
	return lines
}

// word is a word of a command line in a unit.
type word struct {
	text string
	bare bool // no part of it was in quotes or behind a backslash
}

// splitWords splits a command line as systemd does.
func splitWords(line string) []word {
	var out []word
	var text []byte
	in, bare := false, true
	quote := byte(0)
	end := func() {
		if in {
			out = append(out, word{string(text), bare})
		}
		text, in, bare = nil, false, true
	}
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case c == '\\' && i+1 < len(line):
			i++
			c = line[i]
			switch n, err := strconv.ParseUint(line[min(i+1, len(line)):min(i+3, len(line))], 16, 8); {
			case c == 'x' && err == nil:
				c, i = byte(n), i+2
			case c == 's':
				c = ' '
			}
			text, in, bare = append(text, c), true, false
		case quote != 0 && c == quote:
			quote = 0
		case quote == 0 && (c == '"' || c == '\''):
			quote, in, bare = c, true, false
		case quote == 0 && (c == ' ' || c == '\t'):
			end()
		default:
			text, in = append(text, c), true
		}
	}
	end()
	return out
}

// interpreter is the name of a program that runs what a file says.
var interpreter = lazyregexp.New(`^(bash|dash|sh|zsh|ksh.*|mksh|fish|busybox|python.*|perl.*|ruby.*|node|php.*|lua.*|env)$`)

// starting lists the settings of a section that start programs.
func starting(section string) []string {
	switch section {
	case "Service":
		return []string{"ExecCondition", "ExecStartPre", "ExecStart", "ExecStartPost", "ExecReload", "ExecReloadPost", "ExecStop", "ExecStopPost"}
	case "Socket":
		return []string{"ExecStartPre", "ExecStartPost", "ExecStopPre", "ExecStopPost"}
	}
	return nil
}

// switched is the state of a switch behind a line that sets it to value. A word
// that is neither yes nor no changes nothing.
func switched(was bool, value string) bool {
	switch strings.ToLower(value) {
	case "1", "yes", "y", "true", "t", "on":
		return true
	case "0", "no", "n", "false", "f", "off":
		return false
	}
	return was
}

// rootPrograms are the programs that a local file has the unit start as root,
// with the script of each that is an interpreter. Any other argument may hold
// a secret and is dropped.
func (k *disk) rootPrograms(lines []unitLine) []string {
	user, dir := "", "/"
	dynamic, startOnly := false, false // startOnly: the user is that of ExecStart alone
	var commands []unitLine
	for _, l := range lines {
		switch {
		case l.key == "User":
			user = l.value
		case l.key == "DynamicUser":
			dynamic = switched(dynamic, l.value)
		case l.key == "PermissionsStartOnly":
			startOnly = switched(startOnly, l.value)
		case l.key == "WorkingDirectory":
			dir = path.Join("/", strings.TrimPrefix(l.value, "-"))
			if dir == "/~" {
				dir = "/root"
			}
		case !slices.Contains(starting(l.section), l.key):
		case l.value == "": // it takes back those before it
			commands = slices.DeleteFunc(commands, func(c unitLine) bool { return c.key == l.key })
		default:
			commands = append(commands, l)
		}
	}
	root := user == "root" || user == "0" || user == "" && !dynamic
	var out []string
	for _, c := range commands {
		if !c.local {
			continue
		}
		for _, name := range k.commandFiles(splitWords(c.value), root || startOnly && c.key != "ExecStart", dir) {
			if !slices.Contains(out, name) {
				out = append(out, name)
			}
		}
	}
	return out
}

// commandFiles are the programs, with the script of each that is an
// interpreter, that a command line starts as root in the folder dir; root says
// that the unit does not start its programs as another user.
func (k *disk) commandFiles(words []word, root bool, dir string) []string {
	if i := slices.Index(words, word{";", true}); i >= 0 {
		return append(k.commandFiles(words[:i], root, dir), k.commandFiles(words[i+1:], root, dir)...)
	}
	if len(words) == 0 {
		return nil
	}
	program, args := strings.TrimLeft(words[0].text, "-@:+!|"), words[1:]
	prefixes := strings.TrimSuffix(words[0].text, program)
	// Two ! keep the unit's user on every kernel that has ambient capabilities.
	root = root || strings.Contains(prefixes, "+") || strings.Count(prefixes, "!") == 1
	// systemd fills in a name with a % later.
	if !root || program == "" || strings.Contains(program, "%") {
		return nil
	}
	if strings.Contains(prefixes, "@") && len(args) > 0 {
		args = args[1:] // the name that the program goes by
	}
	if !strings.Contains(program, "/") {
		dirs := []string{"/usr/local/sbin", "/usr/local/bin", "/usr/sbin", "/usr/bin"}
		i := slices.IndexFunc(dirs, func(dir string) bool { return k.isFile(path.Join(dir, program)) })
		if i < 0 {
			return nil
		}
		program = path.Join(dirs[i], program)
	}
	if !path.IsAbs(program) { // systemd refuses it
		return nil
	}
	out := []string{program}
	if !interpreter.MatchString(path.Base(program)) {
		return out
	}
	for _, a := range args {
		// A shell gets a whole line as one argument.
		for _, w := range append([]string{a.text}, strings.Fields(a.text)...) {
			w = strings.Trim(w, `;"'`)
			if !path.IsAbs(w) {
				w = path.Join(dir, w)
			}
			if k.isFile(w) {
				return append(out, w)
			}
		}
	}
	return out
}

// streamPorts are the TCP ports that a socket unit listens on.
func streamPorts(lines []unitLine) []int {
	var out []int
	for _, l := range lines {
		if l.key != "ListenStream" {
			continue
		}
		if l.value == "" {
			out = nil
			continue
		}
		port := l.value
		if at, err := netip.ParseAddrPort(l.value); err == nil {
			port = strconv.Itoa(int(at.Port()))
		}
		if n, err := strconv.ParseUint(port, 10, 16); err == nil && n > 0 {
			out = append(out, int(n))
		}
	}
	return out
}
