package system

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/url"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/platform"
)

const (
	aptMark          = "/usr/bin/apt-mark"
	dpkgBin          = "/usr/bin/dpkg"
	updatesTTL       = 60 * time.Second
	refreshStamp     = "/var/lib/apt/periodic/update-success-stamp" // Ubuntu's, of any refresh
	dailyStamp       = "/var/lib/apt/periodic/update-stamp"         // apt's own, of its daily one
	aptLists         = "/var/lib/apt/lists"
	dpkgStatus       = "/var/lib/dpkg/status"
	dpkgJournal      = "/var/lib/dpkg/updates"
	failedSourcesDir = "/var/lib/darkpanel/system"
	// failedSourcesFile lists the sources the last refresh could not fetch,
	// one per line; the refresh action writes it in the module's managed
	// directory. Without any, its time is that of a refresh that missed none.
	failedSourcesFile = failedSourcesDir + "/failed-sources"
)

// updatesFiles are what a change of the packages or their lists leaves
// changed: dpkg's records, or its journal alone when it was cut off, apt's
// lists, and the end of a refresh that found nothing new.
var updatesFiles = [...]string{dpkgStatus, dpkgJournal, aptLists, failedSourcesFile}

// policyNames is how many names one run of apt-cache policy is given.
const policyNames = 500

// releaseHead is how much is read of a Release file: its fields stand before
// the list of the archive's files, which is long.
const releaseHead = 4 << 10

// releaseDate is the Date of a Release file; it also reads a day or an hour
// of one digit, as some archives write them.
const releaseDate = "Mon, 2 Jan 2006 15:04:05 MST"

// phasedOpts makes a simulation include phased updates, so the names it adds
// over the plain one are the updates phasing holds back.
var phasedOpts = []string{"-o", "APT::Get::Always-Include-Phased-Updates=true"}

// Updates is the updates resource.
type Updates struct {
	Upgradable        []Upgradable `json:"upgradable"`
	Removals          []string     `json:"removals"`
	HeldBack          []Held       `json:"heldBack"`
	RefreshedAt       *string      `json:"refreshedAt" jsonschema:"nullable"`
	SecurityArchiveAt *string      `json:"securityArchiveAt" jsonschema:"nullable" jsonschema_description:"When Debian or Ubuntu signed the list of its security archive that apt holds; empty when apt holds lists, but not that one, and null when it holds none."`
	FailedSources     []string     `json:"failedSources"`
	DpkgInterrupted   bool         `json:"dpkgInterrupted"`
}

// Upgradable is a package a full upgrade would install or upgrade.
type Upgradable struct {
	Name     string `json:"name"`
	From     string `json:"from"`
	To       string `json:"to"`
	Origin   string `json:"origin"`
	Security bool   `json:"security" jsonschema_description:"The security archive offers a version newer than the installed one, also when the update is a later one from another archive."`
}

// Held is a package with a newer version a full upgrade leaves alone.
type Held struct {
	Name     string `json:"name"`
	Version  string `json:"version"`
	Origin   string `json:"origin" jsonschema_description:"As for an upgradable package; empty when apt does not say."`
	Reason   string `json:"reason" jsonschema_description:"held: on hold; phased: the update does not reach this host yet; blocked: another package stands in the way, for example one on hold that needs the installed version."`
	Security bool   `json:"security" jsonschema_description:"As for an upgradable package."`
}

// updatesKey keys the cache by host and agent database, so two agents in one
// process (tests) never share an answer.
type updatesKey struct {
	host string
	db   *store.DB
}

var updatesCache = struct {
	sync.Mutex
	m map[updatesKey]updatesEntry
}{m: map[updatesKey]updatesEntry{}}

type updatesEntry struct {
	at    time.Time
	files [len(updatesFiles)]int64 // when each of updatesFiles last changed
	out   Updates
}

// updatesFilesAt is when each of updatesFiles last changed, 0 for a missing one.
func (m module) updatesFilesAt() (at [len(updatesFiles)]int64) {
	for i, name := range updatesFiles {
		if t, err := m.d.modTime(name); err == nil {
			at[i] = t.UnixNano()
		}
	}
	return at
}

func (m module) updatesResource() core.ResourceDef {
	return core.DefineResource(ID+".updates", m.updates)
}

// updates answers from the cache for 60 seconds while the host's files stay as
// they are, else reads apt. Package changes run in processes of their own, so
// nothing but the files tells the agent of one.
func (m module) updates(ctx context.Context, env core.Env) (Updates, error) {
	key := updatesKey{host: env.HostID, db: env.DB}
	now, files := env.Clock.Now(), m.updatesFilesAt()
	updatesCache.Lock()
	e, ok := updatesCache.m[key]
	updatesCache.Unlock()
	if ok && now.Sub(e.at) < updatesTTL && !now.Before(e.at) && files == e.files {
		return e.out, nil
	}
	out, err := m.readUpdates(ctx, env)
	if err != nil {
		return Updates{}, err
	}
	updatesCache.Lock()
	updatesCache.m[key] = updatesEntry{at: now, files: files, out: out}
	updatesCache.Unlock()
	return out, nil
}

func (m module) readUpdates(ctx context.Context, env core.Env) (Updates, error) {
	out := Updates{Upgradable: []Upgradable{}, Removals: []string{}, HeldBack: []Held{}}
	var err error
	if out.FailedSources, err = m.failedSources(); err != nil {
		return Updates{}, err
	}
	if out.RefreshedAt, err = m.refreshedAt(len(out.FailedSources) == 0); err != nil {
		return Updates{}, err
	}
	if out.SecurityArchiveAt, err = m.securityArchiveAt(); err != nil {
		return Updates{}, err
	}
	audit, err := runOK(ctx, env, dpkgBin, platform.SystemDpkgAudit())
	if err != nil {
		return Updates{}, err
	}
	if strings.TrimSpace(string(audit)) != "" {
		out.DpkgInterrupted = true
		return out, nil
	}
	plain, err := aptRead(ctx, env, "dist-upgrade", nil, nil)
	if err != nil {
		return Updates{}, err
	}
	phased, err := aptRead(ctx, env, "dist-upgrade", phasedOpts, nil)
	if err != nil {
		return Updates{}, err
	}
	b, err := runOK(ctx, env, aptMark, platform.SystemAptMarkShowhold())
	if err != nil {
		return Updates{}, err
	}
	kept := slices.Concat(plain.Kept, phased.Kept)
	policy, err := waitingPolicy(ctx, env, slices.Concat(plain.Ops, phased.Ops), kept)
	if err != nil {
		return Updates{}, err
	}
	update := func(op SimOp) Upgradable {
		u := upgradable(op)
		u.Security = u.Security || policy[op.Name].security
		return u
	}
	back := map[string]Held{}
	origins := map[string]string{} // by the archive as the policy prints it
	for _, n := range kept {
		p, ok := policy[n]
		if !ok { // both architectures of a library wait for the same version
			p = policy[nativeName(n)]
		}
		if _, ok := origins[p.archive]; !ok && p.archive != "" {
			if origins[p.archive], err = m.originOf(p.archive); err != nil {
				return Updates{}, err
			}
		}
		back[n] = Held{Name: n, Version: p.candidate, Origin: origins[p.archive], Reason: "blocked", Security: p.security}
	}
	for _, op := range phased.Ops {
		if op.Kind == "Inst" {
			u := update(op)
			back[op.Name] = Held{Name: op.Name, Version: op.To, Origin: u.Origin, Reason: "phased", Security: u.Security}
		}
	}
	for _, n := range parseShowhold(b) {
		if h, ok := back[n]; ok {
			h.Reason = "held"
			back[n] = h
		}
	}
	for _, op := range plain.Ops {
		switch op.Kind {
		case "Inst":
			delete(back, op.Name)
			out.Upgradable = append(out.Upgradable, update(op))
		case "Remv", "Purg":
			out.Removals = append(out.Removals, op.Name)
		}
	}
	for _, n := range slices.Sorted(maps.Keys(back)) {
		out.HeldBack = append(out.HeldBack, back[n])
	}
	slices.SortFunc(out.Upgradable, func(a, b Upgradable) int { return strings.Compare(a.Name, b.Name) })
	slices.Sort(out.Removals)
	out.Removals = slices.Compact(out.Removals)
	return out, nil
}

// nativeName is name without the architecture that apt adds to a foreign one.
func nativeName(name string) string {
	name, _, _ = strings.Cut(name, ":")
	return name
}

// upgradable is op as an update; its origin is the security archive when apt
// names one, else the first archive.
func upgradable(op SimOp) Upgradable {
	u := Upgradable{Name: op.Name, From: op.From, To: op.To}
	for _, o := range op.Origins {
		if strings.HasSuffix(o, "-security") {
			u.Origin, u.Security = o, true
			return u
		}
	}
	if len(op.Origins) > 0 {
		u.Origin = op.Origins[0]
	}
	return u
}

// originOf is what a simulation calls an archive that the policy prints as
// "http://archive.ubuntu.com/ubuntu noble/main amd64 Packages": the label,
// version and suite of its Release file, and its host for what is missing.
func (m module) originOf(archive string) (string, error) {
	f := strings.Fields(archive)
	site := "localhost"
	if u, err := url.Parse(f[0]); err == nil && u.Hostname() != "" {
		site = u.Hostname()
	}
	_, place, _ := strings.Cut(f[0], ":")
	place = strings.TrimPrefix(place, "//")
	switch len(f) {
	case 4: // it has suites and components
		place += "/dists/" + path.Dir(f[1])
	case 3: // it is a folder below the address
		place += "/" + strings.TrimSuffix(f[1], "/")
	}
	for _, name := range []string{"InRelease", "Release"} {
		head, err := m.d.readHead(aptLists+"/"+listName(place+"/"+name), releaseHead)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("system: read the release of %s: %w", f[0], err)
		}
		release, origin := releaseFields(head), ""
		if label := release["Label"]; label != "" {
			origin = label + ":"
		}
		switch {
		case release["Suite"] == "":
			return origin + site, nil
		case release["Version"] == "":
			return origin + release["Suite"], nil
		}
		return origin + release["Version"] + "/" + release["Suite"], nil
	}
	return site, nil
}

// listName is the name of the file in which apt keeps what it fetched from an
// address without its scheme.
func listName(address string) string {
	var name strings.Builder
	for i := range len(address) {
		switch c := address[i]; {
		case c == '/':
			name.WriteByte('_')
		case c <= ' ', c >= 0x7f, strings.IndexByte("\\|{}[]<>\"^~_=!@#$%&*", c) >= 0:
			fmt.Fprintf(&name, "%%%02x", c)
		default:
			name.WriteByte(c)
		}
	}
	return name.String()
}

// waitingPolicy is apt's policy of the packages that ops would install and of
// those kept back. apt names in a simulation only the archives of the version
// it would install, so a security fix that a later update replaces shows in the
// policy alone. A name with an architecture is not one apt-cache is asked for.
func waitingPolicy(ctx context.Context, env core.Env, ops []SimOp, kept []string) (map[string]policyEntry, error) {
	names := map[string]bool{}
	for _, n := range kept {
		names[nativeName(n)] = true
	}
	for _, op := range ops {
		if op.Kind == "Inst" {
			names[op.Name] = true
		}
	}
	maps.DeleteFunc(names, func(n string, _ bool) bool { return !namePattern.MatchString(n) })
	return aptPolicy(ctx, env, slices.Sorted(maps.Keys(names)))
}

// parseShowhold reads the package names of apt-mark showhold, foreign ones
// with their architecture, skipping a line that is not a valid package name.
func parseShowhold(out []byte) []string {
	var names []string
	for line := range strings.Lines(string(out)) {
		if n := strings.TrimSpace(line); namePattern.MatchString(nativeName(n)) {
			names = append(names, n)
		}
	}
	return names
}

// policyEntry is one package as apt-cache policy prints it. archive is the
// first that offers the candidate, and security says that an archive whose name
// ends in -security offers a version above the installed one.
type policyEntry struct {
	installed, candidate, archive string
	security                      bool
}

// aptPolicy reads the policy of names from apt-cache policy; "(none)" reads
// as "".
func aptPolicy(ctx context.Context, env core.Env, names []string) (map[string]policyEntry, error) {
	out := map[string]policyEntry{}
	for some := range slices.Chunk(names, policyNames) {
		b, err := runOK(ctx, env, aptCache, platform.SystemAptCachePolicy(some))
		if err != nil {
			return nil, err
		}
		maps.Copy(out, parseAptPolicy(b))
	}
	return out, nil
}

// parseAptPolicy reads the package sections of apt-cache policy: the
// Installed and Candidate lines, then the version table, where each version
// is followed by the archives that offer it.
func parseAptPolicy(b []byte) map[string]policyEntry {
	out := map[string]policyEntry{}
	var cur, version string
	for line := range strings.Lines(string(b)) {
		line = strings.TrimRight(line, "\n")
		if line != "" && line[0] != ' ' && strings.HasSuffix(line, ":") {
			cur = strings.TrimSuffix(line, ":")
			continue
		}
		if cur == "" {
			continue
		}
		e := out[cur]
		switch {
		case strings.HasPrefix(line, "       "): // "500 http://security.ubuntu.com/ubuntu noble-security/main amd64 Packages"
			f := strings.Fields(line)
			if len(f) < 3 { // dpkg's own record
				break
			}
			if version == e.candidate {
				e.archive = cmp.Or(e.archive, strings.Join(f[1:], " "))
			}
			if e.installed != "" && debVersionCompare(version, e.installed) > 0 {
				suite, _, _ := strings.Cut(f[2], "/")
				e.security = e.security || strings.HasSuffix(suite, "-security")
			}
		case strings.HasPrefix(line, "     "), strings.HasPrefix(line, " *** "): // "255.4-1ubuntu8.18 500"
			version, _, _ = strings.Cut(line[5:], " ")
		default:
			key, value, _ := strings.Cut(strings.TrimSpace(line), ":")
			if value = strings.TrimSpace(value); value == "(none)" {
				value = ""
			}
			switch key {
			case "Installed":
				e.installed, e.security = value, false // the table that follows is compared with it
			case "Candidate":
				e.candidate = value
			}
		}
		out[cur] = e
	}
	return out
}

// refreshedAt is when apt last refreshed its lists; nil when nothing says so.
// Not every host has apt's stamps, and the lists keep their date when a
// refresh finds nothing new, so Darkpanel's own last refresh counts too when it
// missed no source.
func (m module) refreshedAt(missedNone bool) (*string, error) {
	files := []string{refreshStamp, dailyStamp, aptLists}
	if missedNone {
		files = append(files, failedSourcesFile)
	}
	return newestOf(m.d.modTime, files...)
}

// newestOf is the latest time that when gives for files; nil when none of
// them exists.
func newestOf(when func(name string) (time.Time, error), files ...string) (*string, error) {
	var last time.Time
	for _, p := range files {
		t, err := when(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("system: stat %s: %w", p, err)
		}
		if t.After(last) {
			last = t
		}
	}
	if last.IsZero() {
		return nil, nil
	}
	s := last.UTC().Format(time.RFC3339)
	return &s, nil
}

// securityArchiveAt is the newest date of a list of the distribution's own
// security archive; "" when apt holds lists without one, nil when it holds
// none. apt ends without an error when a source fails, and its stamps are
// then as fresh as ever, so only the signed date says how old the list is.
func (m module) securityArchiveAt() (*string, error) {
	files, err := m.d.listDir(aptLists)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("system: list %s: %w", aptLists, err)
	}
	files = slices.DeleteFunc(files, func(name string) bool { return name == "lock" })
	if len(files) == 0 {
		return nil, nil
	}
	info, err := readOSRelease(m.d.readFile)
	if err != nil {
		return nil, err
	}
	var newest time.Time
	for _, name := range files {
		if !strings.HasSuffix(name, "_InRelease") && !strings.HasSuffix(name, "_Release") {
			continue
		}
		b, err := m.d.readHead(aptLists+"/"+name, releaseHead)
		if errors.Is(err, fs.ErrNotExist) { // a refresh runs
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("system: read %s: %w", name, err)
		}
		if t := securityRelease(b, info.Codename); t.After(newest) {
			newest = t
		}
	}
	at := ""
	if !newest.IsZero() {
		at = newest.UTC().Format(time.RFC3339)
	}
	return &at, nil
}

// securityRelease is the date in the head of an apt Release or InRelease
// file when it is that of codename's security archive, by Debian or Ubuntu
// themselves; else the zero time. Debian names the archive in Codename,
// Ubuntu in Suite.
func securityRelease(head []byte, codename string) time.Time {
	fields := releaseFields(head)
	archive := codename + "-security"
	if o := fields["Origin"]; o != "Debian" && o != "Ubuntu" || fields["Suite"] != archive && fields["Codename"] != archive {
		return time.Time{}
	}
	t, err := time.Parse(releaseDate, fields["Date"])
	if err != nil {
		return time.Time{}
	}
	return t
}

// releaseFields reads the fields in the head of an apt Release or InRelease
// file.
func releaseFields(head []byte) map[string]string {
	fields := map[string]string{}
	for line := range strings.Lines(string(head)) {
		if key, value, ok := strings.Cut(line, ":"); ok {
			fields[key] = strings.TrimSpace(value)
		}
	}
	return fields
}

func (m module) failedSources() ([]string, error) {
	b, err := m.d.readFile(failedSourcesFile)
	if errors.Is(err, fs.ErrNotExist) {
		return []string{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("system: read %s: %w", failedSourcesFile, err)
	}
	out := []string{}
	for line := range strings.Lines(string(b)) {
		if s := strings.TrimSpace(line); s != "" {
			out = append(out, s)
		}
	}
	return out, nil
}

// runOK runs path with args and returns its standard output; a non-zero exit
// is an error carrying its standard error.
func runOK(ctx context.Context, env core.Env, path string, args []string) ([]byte, error) {
	res, err := env.Exec.Run(ctx, core.Cmd{Path: path, Args: args})
	if err != nil {
		return nil, fmt.Errorf("system: run %s: %w", path, err)
	}
	if res.ExitCode != 0 {
		return nil, fmt.Errorf("system: %s %s exited %d: %s", path, strings.Join(args, " "), res.ExitCode, strings.TrimSpace(string(res.Stderr)))
	}
	return res.Stdout, nil
}
