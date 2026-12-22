package core

import (
	"errors"
	"fmt"
	"path"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

// ReservedNames are top-level CLI names no module id may take (ADR 0006 and
// ADR 0011). system is not listed: the CLI's hand-written group of that name
// adopts the system module (ADR 0016).
var ReservedNames = []string{
	"serve", "agent", "update", "user", "controller", "change", "uninstall", "version",
	"host", "module", "token", "audit", "help", "completion",
}

var (
	moduleIDPattern     = regexp.MustCompile(`^[a-z][a-z0-9]*$`)
	actionNamePattern   = regexp.MustCompile(`^[a-z][a-z0-9]*\.[a-z][a-z0-9]*\.[a-z][a-z0-9-]*$`)
	lockPrefixPattern   = regexp.MustCompile(`^[a-z][a-z0-9.-]*:$`)
	resourceNamePattern = regexp.MustCompile(`^[a-z][a-z0-9]*\.[a-z][a-z0-9]*$`)
	moduleUnitPattern   = regexp.MustCompile(`^/etc/systemd/system/darkpanel-[a-z0-9-]+\.service$`)
	sysctlSegment       = regexp.MustCompile(`^[a-z0-9_.-]+$`)
	subdirPattern       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	externalUnitPattern = regexp.MustCompile(`^[A-Za-z0-9@._-]+\.(service|socket)$`)
	streamNamePattern   = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	unitSetPrefixRE     = regexp.MustCompile(`^darkpanel-[a-z0-9]+-`)
)

// sysctlIface is the one segment of a sysctl key that stands for a network
// interface name.
const sysctlIface = "<iface>"

// Registry holds every module, action, resource and stream, validated once.
type Registry struct {
	modules   []Manifest
	tasks     []BackgroundTask // of every Background module, in registration order
	actions   map[ActionRef]ActionDef
	resources map[string]ResourceDef
	streams   map[string]ModuleStream // by "<module>.<name>"
	channels  map[string]ChannelDef   // by "<module>.<name>"
	names     map[string]bool         // action names, any version
	hooks     map[string]EnablementHook
	files     map[string]FileManager
}

// ModuleStream is one stream and the module that serves it.
type ModuleStream struct {
	Module string
	Def    StreamDef
}

// NewRegistry validates the modules against the registration rules (spec
// section 2) and returns the registry, or every violation joined.
func NewRegistry(mods ...Module) (*Registry, error) {
	r := &Registry{
		actions:   map[ActionRef]ActionDef{},
		resources: map[string]ResourceDef{},
		streams:   map[string]ModuleStream{},
		channels:  map[string]ChannelDef{},
		names:     map[string]bool{},
		hooks:     map[string]EnablementHook{},
		files:     map[string]FileManager{},
	}
	var errs []error
	fail := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }

	ids := map[string]bool{}
	for _, mod := range mods {
		m := mod.Manifest()
		switch {
		case !moduleIDPattern.MatchString(m.ID):
			fail("module id %q must match %s", m.ID, moduleIDPattern)
		case slices.Contains(ReservedNames, m.ID):
			fail("module id %q is a reserved CLI name", m.ID)
		case ids[m.ID]:
			fail("module id %q registered twice", m.ID)
		}
		ids[m.ID] = true
		if h, ok := mod.(EnablementHook); ok {
			r.hooks[m.ID] = h
		}
		if f, ok := mod.(FileManager); ok {
			r.files[m.ID] = f
		}
		if m.Version < 1 {
			fail("module %s: version %d, want at least 1", m.ID, m.Version)
		}
		for side := range m.Migrations {
			if side != SideController && side != SideAgent {
				fail("module %s: migrations for unknown side %q", m.ID, side)
			}
		}
		errs = append(errs, checkOwnedPaths(m)...)
		errs = append(errs, checkExternalUnits(m)...)
		for _, a := range m.Actions {
			if err := checkAction(m.ID, a); err != nil {
				errs = append(errs, err)
				continue
			}
			if _, dup := r.actions[a.Ref()]; dup {
				fail("action %s registered twice", a.Ref())
				continue
			}
			r.actions[a.Ref()] = a
			r.names[a.Spec.Name] = true
		}
		for _, res := range m.Resources {
			switch {
			case !resourceNamePattern.MatchString(res.Name) || !strings.HasPrefix(res.Name, m.ID+"."):
				fail("resource %q must match %s and start with %q", res.Name, resourceNamePattern, m.ID+".")
			case res.Read == nil:
				fail("resource %s has no Read", res.Name)
			case r.resources[res.Name].Name != "":
				fail("resource %s registered twice", res.Name)
			default:
				r.resources[res.Name] = res
			}
		}
		if st, ok := mod.(Streamer); ok {
			errs = append(errs, r.addStreams(m.ID, st.Streams())...)
		}
		if ch, ok := mod.(Channeler); ok {
			errs = append(errs, r.addChannels(m.ID, ch.Channels())...)
		}
		if bg, ok := mod.(Background); ok {
			tasks := bg.BackgroundTasks()
			errs = append(errs, checkBackgroundTasks(m.ID, tasks)...)
			r.tasks = append(r.tasks, tasks...)
		}
		r.modules = append(r.modules, m)
	}
	for _, a := range r.actions {
		if a.Spec.CompensatedBy != "" && !r.names[a.Spec.CompensatedBy] {
			fail("action %s: compensating action %q is not registered", a.Ref(), a.Spec.CompensatedBy)
		}
		if a.Spec.Class == ClassRevertible {
			errs = append(errs, r.checkRepairedBy(a)...)
		}
		for _, id := range a.Spec.Rechecks {
			if !ids[id] {
				fail("action %s: rechecks module %q, which is not registered", a.Ref(), id)
			}
		}
	}
	errs = append(errs, r.checkCLINames(ids)...)
	errs = append(errs, checkOwnership(r.modules)...)
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return r, nil
}

// addStreams checks and indexes module's streams.
func (r *Registry) addStreams(module string, defs []StreamDef) []error {
	var errs []error
	for _, d := range defs {
		key := module + "." + d.Name
		switch {
		case !streamNamePattern.MatchString(d.Name):
			errs = append(errs, fmt.Errorf("module %s: stream %q must match %s", module, d.Name, streamNamePattern))
		case d.Run == nil || d.ParamsType == nil || d.EventType == nil:
			errs = append(errs, fmt.Errorf("stream %s needs Run, ParamsType and EventType", key))
		case r.streams[key].Module != "":
			errs = append(errs, fmt.Errorf("stream %s registered twice", key))
		default:
			r.streams[key] = ModuleStream{Module: module, Def: d}
		}
	}
	return errs
}

func (r *Registry) addChannels(module string, defs []ChannelDef) []error {
	var errs []error
	for _, d := range defs {
		key := module + "." + d.Name
		switch {
		case !streamNamePattern.MatchString(d.Name):
			errs = append(errs, fmt.Errorf("module %s: channel %q must match %s", module, d.Name, streamNamePattern))
		case d.Open == nil || d.ParamsType == nil:
			errs = append(errs, fmt.Errorf("channel %s needs Open and ParamsType", key))
		case r.channels[key].Open != nil:
			errs = append(errs, fmt.Errorf("channel %s registered twice", key))
		default:
			r.channels[key] = d
		}
	}
	return errs
}

// checkCLINames refuses names whose CLI commands (spec section 15) would
// clash: an action <m>.<noun>.<verb> is `<m> <noun> <verb>`, a resource
// <m>.<r> is `<m> <r> get`, and the core drops its module segment, so a core
// noun or resource must not be a module id. A stream <m>.<n> is the command
// `<m> <n> --follow`, with the core dropping its module segment here too,
// which can be neither another command nor the group of one.
func (r *Registry) checkCLINames(moduleIDs map[string]bool) []error {
	var errs []error
	owners := map[string]string{}
	claim := func(owner string, words []string) {
		if words[0] == ModuleIDCore {
			words = words[1:]
			if moduleIDs[words[0]] {
				errs = append(errs, fmt.Errorf("%s takes the top-level CLI name %q of module %s", owner, words[0], words[0]))
			}
		}
		cmd := strings.Join(words, " ")
		if other, ok := owners[cmd]; ok && other != owner {
			errs = append(errs, fmt.Errorf("%s and %s map to the same CLI command", other, owner))
		}
		owners[cmd] = owner
	}
	for _, a := range r.Actions() {
		claim(a.Spec.Name, strings.Split(a.Spec.Name, "."))
	}
	for _, res := range r.Resources() {
		claim(res.Name, append(strings.Split(res.Name, "."), "get"))
	}
	for _, st := range r.Streams() {
		words := []string{st.Module, st.Def.Name}
		if st.Module == ModuleIDCore {
			words = words[1:]
			if moduleIDs[words[0]] {
				errs = append(errs, fmt.Errorf("stream %s.%s takes the top-level CLI name %q of module %s", st.Module, st.Def.Name, words[0], words[0]))
			}
		}
		cmd := strings.Join(words, " ")
		var clashes []string
		for other, owner := range owners {
			if other == cmd || strings.HasPrefix(other, cmd+" ") {
				clashes = append(clashes, owner)
			}
		}
		slices.Sort(clashes)
		for _, owner := range slices.Compact(clashes) {
			errs = append(errs, fmt.Errorf("stream %s.%s: the CLI command %q clashes with %s", st.Module, st.Def.Name, cmd, owner))
		}
	}
	return errs
}

// checkOwnership refuses two modules, the core included, that declare the
// same owned path, marked block or user: the file writer and uninstall could
// not tell which module a path or block belongs to. Blocks of one file with
// distinct ids are how modules share a file, so they are allowed.
func checkOwnership(mods []Manifest) []error {
	var decls []declaration
	for _, m := range mods {
		for _, op := range m.OwnedPaths {
			decls = append(decls, declaration{m.ID, op})
		}
	}
	var errs []error
	for i, a := range decls {
		for _, b := range decls[i+1:] {
			if a.module == b.module || a.path.Path != b.path.Path {
				continue
			}
			aUser, bUser := a.path.Kind == OwnedUser, b.path.Kind == OwnedUser
			switch {
			case aUser != bUser:
				// A user name and a file path never name the same thing.
			case aUser:
				errs = append(errs, fmt.Errorf("user %s is declared by modules %s and %s", a.path.Path, a.module, b.module))
			case a.path.Kind == OwnedUnitSet && b.path.Kind == OwnedUnitSet:
				// Sets share their directory; distinct prefixes keep their names apart.
				if pa := UnitSetPrefix(a.path.Pattern); pa != "" && pa == UnitSetPrefix(b.path.Pattern) {
					errs = append(errs, fmt.Errorf("unit sets %s* are declared by modules %s and %s", pa, a.module, b.module))
				}
			case a.path.Kind == OwnedBlock && b.path.Kind == OwnedBlock:
				for _, id := range a.path.BlockIDs {
					if slices.Contains(b.path.BlockIDs, id) {
						errs = append(errs, fmt.Errorf("marked block %s of %s is declared by modules %s and %s",
							id, a.path.Path, a.module, b.module))
					}
				}
			default:
				errs = append(errs, fmt.Errorf("owned path %s is declared by modules %s and %s", a.path.Path, a.module, b.module))
			}
		}
	}
	errs = append(errs, checkTreeOverlaps(decls)...)
	for _, set := range decls {
		prefix := UnitSetPrefix(set.path.Pattern)
		if set.path.Kind != OwnedUnitSet || prefix == "" {
			continue
		}
		// A set's own units are written through UnitSetWriter, so a unit of
		// the same module in the set would hold a second lock on its file.
		for _, u := range decls {
			if u.path.Kind == OwnedUnit && strings.HasPrefix(path.Base(u.path.Path), prefix) {
				errs = append(errs, fmt.Errorf("unit %s of module %s is in the unit set %s* of module %s",
					u.path.Path, u.module, prefix, set.module))
			}
		}
		// The set's module writes its units through UnitSetWriter, so it
		// drives none of them as an external unit either.
		for _, m := range mods {
			for _, u := range m.ExternalUnits {
				if strings.HasPrefix(u.Name, prefix) {
					errs = append(errs, fmt.Errorf("external unit %s of module %s is in the unit set %s* of module %s",
						u.Name, m.ID, prefix, set.module))
				}
			}
		}
	}
	return errs
}

// declaration is one owned path and the module that declares it.
type declaration struct {
	module string
	path   OwnedPath
}

// checkTreeOverlaps refuses a tree that lies inside or around another tree, a
// managed-dir or a service-dir, of any module: each is written through its own
// FileWriter calls, and uninstall removes or keeps it as a whole (spec 1.2). A
// tree may lie inside a dir, such as the core's /var/lib/darkpanel. The same
// path declared by two modules is checkOwnership's error already.
func checkTreeOverlaps(decls []declaration) []error {
	var errs []error
	for i, a := range decls {
		if a.path.Kind != OwnedTree {
			continue
		}
		for j, b := range decls {
			switch {
			case i == j, b.path.Kind == OwnedTree && j < i:
			case b.path.Kind != OwnedTree && b.path.Kind != OwnedManagedDir && b.path.Kind != OwnedServiceDir:
			case a.module != b.module && a.path.Path == b.path.Path:
			case pathWithin(a.path.Path, b.path.Path) || pathWithin(b.path.Path, a.path.Path):
				errs = append(errs, fmt.Errorf("tree %s of module %s overlaps %s %s of module %s",
					a.path.Path, a.module, b.path.Kind, b.path.Path, b.module))
			}
		}
	}
	return errs
}

// pathWithin reports whether p is dir or lies below it.
func pathWithin(p, dir string) bool { return p == dir || strings.HasPrefix(p, dir+"/") }

// checkOwnedPaths applies the rules of each owned-path kind to one module's
// declarations (spec 1.8). Only the core writes unit files outside
// /etc/systemd/system/darkpanel-*.service, and a sysctl key never leaves
// /proc/sys.
func checkOwnedPaths(m Manifest) []error {
	var errs []error
	fail := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }
	users := map[string]bool{}
	for _, op := range m.OwnedPaths {
		if op.Kind == OwnedUser {
			users[op.Path] = true
		}
	}
	for _, op := range m.OwnedPaths {
		p := op.Path
		switch op.Kind {
		case OwnedFile, OwnedBlock, OwnedUser:
		case OwnedDir:
			if op.Pattern == "" {
				break
			}
			if !path.IsAbs(p) || path.Clean(p) != p || p == "/" {
				fail("module %s: dir path %q is not absolute and clean", m.ID, p)
			}
			if !anchored(op.Pattern) {
				fail("module %s: dir %s: Pattern `%s` must start with ^ and end with $", m.ID, p, op.Pattern)
			}
		case OwnedUnitSet:
			if p != UnitSetDir {
				fail("module %s: unit-set path %s must be %s", m.ID, p, UnitSetDir)
			}
			if op.Pattern == "" {
				fail("module %s: unit-set %s has no Pattern", m.ID, p)
			} else if problem := unitSetProblem(op.Pattern); problem != "" {
				fail("module %s: unit-set pattern `%s`%s", m.ID, op.Pattern, problem)
			}
		case OwnedUnit:
			if m.ID != ModuleIDCore && !moduleUnitPattern.MatchString(p) {
				fail("module %s: unit path %s must match %s", m.ID, p, moduleUnitPattern)
			}
		case OwnedRestore, OwnedManagedDir, OwnedServiceDir, OwnedTree:
			if !path.IsAbs(p) || path.Clean(p) != p {
				fail("module %s: %s path %q is not absolute and clean", m.ID, op.Kind, p)
			}
			if p == "/" {
				fail("module %s: %s path %q is the root directory", m.ID, op.Kind, p)
			}
		case OwnedSysctl:
			if problem := sysctlKeyProblem(p); problem != "" {
				fail("module %s: sysctl key %q %s", m.ID, p, problem)
			}
			if op.Pattern == "" {
				fail("module %s: sysctl key %q has no value Pattern", m.ID, p)
			}
		default:
			fail("module %s: owned path %q has unknown kind %q", m.ID, p, op.Kind)
		}
		if op.Pattern != "" {
			if _, err := regexp.Compile(op.Pattern); err != nil {
				fail("module %s: owned path %s: Pattern does not compile: %v", m.ID, p, err)
			}
			if !slices.Contains([]string{OwnedSysctl, OwnedManagedDir, OwnedServiceDir, OwnedDir, OwnedUnitSet}, op.Kind) {
				fail("module %s: owned path %s: Pattern is for kinds sysctl, managed-dir, service-dir, dir and unit-set only", m.ID, p)
			}
		}
		switch {
		case op.Kind == OwnedServiceDir && (op.User == "" || !users[op.User]):
			fail("module %s: service-dir %s: User %q is not an owned user of the module", m.ID, p, op.User)
		case op.Kind != OwnedServiceDir && op.User != "":
			fail("module %s: owned path %s: User is for kind service-dir only", m.ID, p)
		}
		if op.Keep && op.Kind != OwnedTree {
			fail("module %s: owned path %s: Keep is for kind tree only", m.ID, p)
		}
		if len(op.Subdirs) > 0 && op.Kind != OwnedServiceDir {
			fail("module %s: owned path %s: Subdirs is for kind service-dir only", m.ID, p)
		}
		seen := map[string]bool{}
		for _, d := range op.Subdirs {
			switch {
			case !subdirPattern.MatchString(d):
				fail("module %s: service-dir %s: subdirectory %q must match %s", m.ID, p, d, subdirPattern)
			case seen[d]:
				fail("module %s: service-dir %s: subdirectory %s listed twice", m.ID, p, d)
			}
			seen[d] = true
		}
	}
	return errs
}

// reservedUnitSegments are the darkpanel-<segment>- prefixes of the units
// the core starts or installs: task units, update and rollback runners, and
// the agent's and controller's own.
var reservedUnitSegments = []string{"task", "update", "rollback", "agent", "controller"}

// anchored reports whether a pattern starts with ^ and ends with $.
func anchored(pattern string) bool {
	return strings.HasPrefix(pattern, "^") && strings.HasSuffix(pattern, "$")
}

// UnitSetPrefix is the darkpanel-<segment>- prefix that begins every name a
// unit-set pattern matches, "" when the pattern guarantees none.
func UnitSetPrefix(pattern string) string {
	re, err := regexp.Compile(pattern)
	if err != nil || !anchored(pattern) {
		return ""
	}
	// LiteralPrefix begins every match; an alternation at the top leaves it
	// empty, so a second branch cannot name a unit outside the prefix.
	literal, _ := re.LiteralPrefix()
	return unitSetPrefixRE.FindString(literal)
}

// unitSetProblem says what is wrong with a unit-set pattern, "" when
// nothing is, starting with a separator for the caller's message.
func unitSetProblem(pattern string) string {
	if _, err := regexp.Compile(pattern); err != nil {
		return "" // reported as a Pattern that does not compile
	}
	if !anchored(pattern) {
		return " must start with ^ and end with $"
	}
	prefix := UnitSetPrefix(pattern)
	if prefix == "" {
		return " must name only units that start darkpanel-<segment>-"
	}
	if segment := strings.TrimSuffix(strings.TrimPrefix(prefix, "darkpanel-"), "-"); slices.Contains(reservedUnitSegments, segment) {
		return ": units " + prefix + "* are the core's"
	}
	return ""
}

// sysctlKeyProblem says what is wrong with a sysctl key, or "" when nothing
// is: a key is relative to /proc/sys, its segments match sysctlSegment and
// are not . or .., and at most one is sysctlIface.
func sysctlKeyProblem(key string) string {
	if strings.HasPrefix(key, "/") {
		return "is absolute; want the key relative to /proc/sys"
	}
	ifaces := 0
	for _, seg := range strings.Split(key, "/") {
		switch {
		case seg == "":
			return "has an empty segment"
		case seg == sysctlIface:
			ifaces++
		case seg == "." || seg == ".." || !sysctlSegment.MatchString(seg):
			return fmt.Sprintf("has a segment %q outside %s", seg, sysctlSegment)
		}
	}
	if ifaces > 1 {
		return "has more than one " + sysctlIface + " segment"
	}
	return ""
}

// checkExternalUnits checks the units a module drives without owning them.
func checkExternalUnits(m Manifest) []error {
	var errs []error
	fail := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }
	known := []string{UnitOpState, UnitOpStart, UnitOpStop, UnitOpRestart, UnitOpReload}
	names := map[string]bool{}
	for _, u := range m.ExternalUnits {
		if !externalUnitPattern.MatchString(u.Name) {
			fail("module %s: external unit %q must match %s", m.ID, u.Name, externalUnitPattern)
		}
		if names[u.Name] {
			fail("module %s: external unit %s listed twice", m.ID, u.Name)
		}
		names[u.Name] = true
		if len(u.Ops) == 0 {
			fail("module %s: external unit %s has no Ops", m.ID, u.Name)
		}
		ops := map[string]bool{}
		for _, op := range u.Ops {
			switch {
			case strings.HasPrefix(u.Name, "darkpanel-") && op != UnitOpState:
				fail("module %s: external unit %s: a darkpanel- unit takes only op state, not %s", m.ID, u.Name, op)
			case !slices.Contains(known, op):
				fail("module %s: external unit %s: op %q is not one of %s", m.ID, u.Name, op, strings.Join(known, ", "))
			case ops[op]:
				fail("module %s: external unit %s: op %s listed twice", m.ID, u.Name, op)
			}
			ops[op] = true
		}
	}
	return errs
}

// maxSyncApplyTimeout is the longest ApplyTimeout an action may declare
// without LongRunning: a synchronous apply must answer before the API
// servers' 60 s write timeout.
const maxSyncApplyTimeout = 45 * time.Second

// checkRepairedBy checks a revertible action's repair action (spec 1.3): every
// registered version of it belongs to the same module and side, is
// compensable, irreversible or revertible (a revertible repair action may
// name itself), is neither a task action nor has a recovery handler, and
// locks no key the revertible action does not hold, because its repair
// change runs under the revertible change's locks. The class is checked
// before the side, so a composite, which is always controller-side, is
// refused for its class.
func (r *Registry) checkRepairedBy(a ActionDef) []error {
	ref, name := a.Ref(), a.Spec.RepairedBy
	module, _, _ := strings.Cut(a.Spec.Name, ".")
	if !r.names[name] {
		return []error{fmt.Errorf("action %s: repair action %q is not registered", ref, name)}
	}
	if !strings.HasPrefix(name, module+".") {
		return []error{fmt.Errorf("action %s: repair action %s is not of module %s", ref, name, module)}
	}
	var errs []error
	for _, rep := range r.actions {
		if rep.Spec.Name != name {
			continue
		}
		switch {
		case rep.Spec.Class != ClassCompensable && rep.Spec.Class != ClassIrreversible && rep.Spec.Class != ClassRevertible:
			errs = append(errs, fmt.Errorf("action %s: repair action %s is %s, want compensable, irreversible or revertible",
				ref, rep.Ref(), rep.Spec.Class))
			continue
		case rep.Spec.Side != a.Spec.Side:
			errs = append(errs, fmt.Errorf("action %s: repair action %s runs on side %s, not %s", ref, rep.Ref(), rep.Spec.Side, a.Spec.Side))
		case rep.Spec.Task:
			errs = append(errs, fmt.Errorf("action %s: repair action %s is a task action", ref, rep.Ref()))
		case rep.Handler.Recover != nil:
			errs = append(errs, fmt.Errorf("action %s: repair action %s has a recovery handler", ref, rep.Ref()))
		}
		for _, key := range rep.Spec.LockKeys {
			if !slices.Contains(a.Spec.LockKeys, key) {
				errs = append(errs, fmt.Errorf("action %s: repair action %s takes lock %s, which %s does not hold", ref, rep.Ref(), key, ref))
			}
		}
	}
	return errs
}

// The values of the secret struct tag. Both mark a secret field: its
// schema is writeOnly with x-secret, and redaction replaces it. An erase
// field's sealed bytes also leave the plan row once its plan has expired,
// even while the change has not ended, instead of only when it ends.
const (
	SecretTagTrue  = "true"
	SecretTagErase = "erase"
)

// IsSecretTag reports whether tag marks a secret field.
func IsSecretTag(tag reflect.StructTag) bool {
	v := tag.Get("secret")
	return v == SecretTagTrue || v == SecretTagErase
}

// hasSecretField reports whether t, or a type it contains, has a field
// tagged secret:"true" or secret:"erase".
func hasSecretField(t reflect.Type, seen map[reflect.Type]bool) bool {
	if seen[t] {
		return false
	}
	seen[t] = true
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map:
		return hasSecretField(t.Elem(), seen)
	case reflect.Struct:
		for i := range t.NumField() {
			f := t.Field(i)
			if IsSecretTag(f.Tag) || hasSecretField(f.Type, seen) {
				return true
			}
		}
	}
	return false
}

// declaresLockKeys reports whether an action takes a lock key: a static one
// or one LockKeysFor computes.
func declaresLockKeys(s ActionSpec) bool { return len(s.LockKeys) > 0 || s.LockKeysFor != nil }

// checkLockKeyPrefixes requires LockKeyPrefixes beside LockKeysFor, each a
// lowercase name ending in a colon. composite: is refused, so a computed
// key can never be a composite's key, nor the update reservation's "*".
func checkLockKeyPrefixes(a ActionDef) error {
	s := a.Spec
	if s.LockKeysFor != nil && len(s.LockKeyPrefixes) == 0 {
		return fmt.Errorf("action %s: an action with LockKeysFor declares LockKeyPrefixes", a.Ref())
	}
	for _, p := range s.LockKeyPrefixes {
		switch {
		case !lockPrefixPattern.MatchString(p):
			return fmt.Errorf("action %s: lock key prefix %q must match %s", a.Ref(), p, lockPrefixPattern)
		case p == "composite:":
			return fmt.Errorf("action %s: lock key prefix %q is reserved for composite actions", a.Ref(), p)
		}
	}
	return nil
}

// checkLifecycle applies the lifecycle declaration rules of spec 1.3 that
// one action can be checked against alone.
func checkLifecycle(moduleID string, a ActionDef) error {
	s, h := a.Spec, a.Handler
	ref := a.Ref()
	compositeKey := "composite:" + moduleID
	undoes := h.Inverse != nil
	compensations := 0
	for _, set := range []bool{undoes, s.CompensatedBy != "", s.ForwardOnly} {
		if set {
			compensations++
		}
	}
	switch {
	case s.Class == ClassComposite && s.Side != SideController:
		return fmt.Errorf("action %s: composite actions are controller-side", ref)
	case s.Class == ClassComposite && (h.Steps == nil || h.Output == nil):
		return fmt.Errorf("action %s: a composite action has Steps and Output handlers", ref)
	case s.Class == ClassComposite && s.Unwind != UnwindReverse && s.Unwind != UnwindForward:
		return fmt.Errorf("action %s: a composite action declares Unwind reverse or forward", ref)
	case s.Class == ClassComposite && (!slices.Equal(s.LockKeys, []string{compositeKey}) || s.LockKeysFor != nil || len(s.LockKeyPrefixes) > 0):
		return fmt.Errorf("action %s: a composite action holds exactly the lock key %s", ref, compositeKey)
	case s.CompositeUndo && (s.Class != ClassComposite || s.Unwind != UnwindReverse):
		return fmt.Errorf("action %s: CompositeUndo is allowed only on a reverse composite", ref)
	case s.Class == ClassComposite && hasSecretField(a.InputType, map[reflect.Type]bool{}):
		return fmt.Errorf("action %s: a composite action's input has no secret field", ref)
	case s.Class != ClassComposite && slices.ContainsFunc(s.LockKeys, func(k string) bool { return strings.HasPrefix(k, "composite:") }):
		return fmt.Errorf("action %s: only composite actions declare a composite:* lock key", ref)
	case s.Class == ClassCompensable && compensations != 1:
		return fmt.Errorf("action %s: a compensable action declares exactly one of an undo handler, CompensatedBy or ForwardOnly", ref)
	case s.ForwardOnly && !s.Converges:
		return fmt.Errorf("action %s: a ForwardOnly action must declare Converges", ref)
	case s.TypedConfirmation && s.Class != ClassCompensable:
		return fmt.Errorf("action %s: only a compensable action declares TypedConfirmation; an irreversible one always asks", ref)
	case undoes && (s.Class != ClassCompensable || !declaresLockKeys(s)):
		return fmt.Errorf("action %s: an undo handler needs a compensable action with at least one lock key", ref)
	case s.ApplyTimeout > maxSyncApplyTimeout && !s.LongRunning && !s.Refreshes:
		return fmt.Errorf("action %s: an ApplyTimeout above %s requires LongRunning", ref, maxSyncApplyTimeout)
	case s.Task && s.Class != ClassCompensable && s.Class != ClassIrreversible:
		return fmt.Errorf("action %s: a task action is compensable or irreversible", ref)
	case s.Class == ClassRevertible && s.RepairedBy == "":
		return fmt.Errorf("action %s: a revertible action names its repair action in RepairedBy", ref)
	case s.Class != ClassRevertible && s.RepairedBy != "":
		return fmt.Errorf("action %s: only revertible actions name a repair action", ref)
	case s.Task && (s.Side != SideAgent || !declaresLockKeys(s) || s.ApplyTimeout <= 0):
		return fmt.Errorf("action %s: a task action is agent-side with lock keys and an ApplyTimeout", ref)
	case s.Task && (h.Apply != nil || h.Task == nil):
		return fmt.Errorf("action %s: a task action has a Task handler and no Apply", ref)
	case !s.Task && h.Task != nil:
		return fmt.Errorf("action %s: only task actions have a Task handler", ref)
	case s.Class != ClassComposite && (h.Steps != nil || h.Output != nil):
		return fmt.Errorf("action %s: only composite actions have Steps and Output handlers", ref)
	}
	return nil
}

func checkAction(moduleID string, a ActionDef) error {
	s, h := a.Spec, a.Handler
	ref := a.Ref()
	switch {
	case !actionNamePattern.MatchString(s.Name) || !strings.HasPrefix(s.Name, moduleID+"."):
		return fmt.Errorf("action %q must match %s and start with %q", s.Name, actionNamePattern, moduleID+".")
	case s.Version < 1:
		return fmt.Errorf("action %s: version must be at least 1", s.Name)
	case s.Side != SideController && s.Side != SideAgent:
		return fmt.Errorf("action %s: unknown side %q", ref, s.Side)
	case s.BreakGlass && s.Side != SideController:
		return fmt.Errorf("action %s: break-glass actions are controller-side", ref)
	case s.UndoStepUp && s.Reveal:
		return fmt.Errorf("registry: %s: a reveal action takes no UndoStepUp", s.Name)
	case (s.StepUp || s.UndoStepUp) && s.BreakGlass:
		return fmt.Errorf("registry: %s: a break-glass action takes neither StepUp nor UndoStepUp", s.Name)
	case s.UndoStepUp && s.Class != ClassCompensable:
		return fmt.Errorf("registry: %s: UndoStepUp is for compensable actions only, not %s", s.Name, s.Class)
	case s.Class == ClassRevertible && s.Side != SideAgent:
		return fmt.Errorf("action %s: revertible actions are agent-side; controller-side actions have no revert timer", ref)
	case s.Class == ClassRevertible && s.Side == SideAgent && !declaresLockKeys(s):
		return fmt.Errorf("action %s: a revertible agent action declares at least one lock key, so an update's reservation holds it off", ref)
	case s.Class != ClassCompensable && s.CompensatedBy != "":
		return fmt.Errorf("action %s: only compensable actions name a compensating action", ref)
	case s.Class == ClassRead && (declaresLockKeys(s) || len(s.LockKeyPrefixes) > 0):
		return fmt.Errorf("action %s: read actions take no locks", ref)
	case s.Class == ClassRead && s.Planned != nil:
		return fmt.Errorf("action %s: a read action has no plan to record", ref)
	case (s.Planned == nil) != (s.Sent == nil):
		return fmt.Errorf("action %s: an action declares both Planned and Sent or neither", ref)
	case s.Relay != nil && (!s.Reveal || s.Side != SideAgent):
		return fmt.Errorf("action %s: only an agent's reveal has an answer to relay", ref)
	case s.Refreshes && (s.Class != ClassRead || s.Side != SideAgent || s.Reveal || s.Internal):
		return fmt.Errorf("action %s: only an agent read action refreshes", ref)
	case s.Refreshes && s.MinScope != ScopeOperate && s.MinScope != ScopeAdmin:
		return fmt.Errorf("action %s: a refreshing read declares MinScope operate or admin", ref)
	case s.Refreshes && s.ApplyTimeout <= 0:
		return fmt.Errorf("action %s: a refreshing read declares its ApplyTimeout", ref)
	case s.AnswerTimeout != 0 && (s.Refreshes || s.Reveal || s.Internal):
		return fmt.Errorf("action %s: a refreshing read, a reveal or an internal read takes no AnswerTimeout", ref)
	case s.ServiceOnly && (s.Class != ClassRead || s.Side != SideAgent || s.Reveal || s.Internal || s.Refreshes):
		return fmt.Errorf("action %s: ServiceOnly is for an agent read that is neither a reveal, an internal nor a refreshing read", ref)
	case s.AnyHostScope && (s.Class != ClassRead || s.Side != SideController || s.HostData != HostDataNone ||
		s.Reveal || s.Internal || (s.MinScope != ScopeOperate && s.MinScope != ScopeAdmin)):
		return fmt.Errorf("action %s: AnyHostScope is for a controller read of no host data with MinScope operate or admin", ref)
	}
	if err := checkLifecycle(moduleID, a); err != nil {
		return err
	}
	if err := checkLockKeyPrefixes(a); err != nil {
		return err
	}
	if err := checkGuardsAndScope(a); err != nil {
		return err
	}
	if err := checkReveal(a); err != nil {
		return err
	}
	switch s.Class {
	case ClassRead:
		// checkReveal let exactly one of Read and Reveal through.
		if (h.Read == nil && h.Reveal == nil) || h.Plan != nil || h.Apply != nil {
			return fmt.Errorf("action %s: a read action has only a Read handler, or a Reveal handler when it reveals", ref)
		}
	case ClassCompensable, ClassIrreversible:
		// checkLifecycle already required Task instead of Apply for a task action.
		if h.Read != nil || h.Plan == nil || (h.Apply == nil && h.Task == nil) || h.Verify == nil || h.Snapshot != nil || h.Revert != nil {
			return fmt.Errorf("action %s: a %s action has Plan, Apply and Verify handlers only", ref, s.Class)
		}
	case ClassRevertible:
		if h.Read != nil || h.Plan == nil || h.Apply == nil || h.Verify == nil || h.Snapshot == nil || h.Revert == nil {
			return fmt.Errorf("action %s: a revertible action has Plan, Apply, Verify, Snapshot and Revert handlers", ref)
		}
	case ClassComposite:
		if h.Read != nil || h.Plan != nil || h.Apply != nil || h.Verify != nil || h.Snapshot != nil || h.Revert != nil {
			return fmt.Errorf("action %s: a composite action has Steps and Output handlers only", ref)
		}
	default:
		return fmt.Errorf("action %s: unknown class %q", ref, s.Class)
	}
	return nil
}

// guardedType is the type an action with Guards embeds in its input.
var guardedType = reflect.TypeFor[Guarded]()

// embedsGuarded reports whether t is a struct with an anonymous field of type
// Guarded.
func embedsGuarded(t reflect.Type) bool {
	if t == nil || t.Kind() != reflect.Struct {
		return false
	}
	for i := range t.NumField() {
		if f := t.Field(i); f.Anonymous && f.Type == guardedType {
			return true
		}
	}
	return false
}

// checkGuardsAndScope applies the guard and scope declaration rules (spec
// 1.5, 1.7): Guards and an embedded Guarded go together, so the schema
// carries guard and overrides exactly when a plan may report a guard, and
// MinScope only raises the scope the class and side require.
func checkGuardsAndScope(a ActionDef) error {
	s := a.Spec
	ref := a.Ref()
	guarded := embedsGuarded(a.InputType)
	switch {
	case len(s.Guards) > 0 && !guarded:
		return fmt.Errorf("action %s: an action with Guards has an input type that embeds core.Guarded", ref)
	case len(s.Guards) == 0 && guarded:
		return fmt.Errorf("action %s: an input type that embeds core.Guarded belongs to an action with Guards", ref)
	}
	ids := map[string]bool{}
	for _, g := range s.Guards {
		switch {
		case g.ID == "":
			return fmt.Errorf("action %s: a guard has an empty ID", ref)
		case ids[g.ID]:
			return fmt.Errorf("action %s: guard %s is declared twice", ref, g.ID)
		}
		ids[g.ID] = true
	}
	switch need := DefaultScope(s.Class, s.Side); {
	case s.MinScope == "":
	case s.MinScope != ScopeRead && s.MinScope != ScopeOperate && s.MinScope != ScopeAdmin:
		return fmt.Errorf("action %s: unknown MinScope %q", ref, s.MinScope)
	case !s.MinScope.Allows(need):
		return fmt.Errorf("action %s: MinScope %s is below the %s scope the action needs; MinScope only raises", ref, s.MinScope, need)
	}
	if s.AdminRecord && RequiredScope(s) != ScopeAdmin {
		return fmt.Errorf("action %s: AdminRecord is for an action that needs admin; its own caller could not read what it did", ref)
	}
	return nil
}

// checkReveal applies the rules of reveal actions and Internal reads (spec
// 1.7, 1.14): both are read actions whose only handler is Reveal, never both
// at once, and a reveal action needs admin. Every other action has no Reveal
// handler.
func checkReveal(a ActionDef) error {
	s, h := a.Spec, a.Handler
	ref := a.Ref()
	flagged := s.Reveal || s.Internal
	switch {
	case s.Reveal && s.Internal:
		return fmt.Errorf("action %s: an action is a reveal action or an internal read, not both", ref)
	case flagged && s.Class != ClassRead:
		return fmt.Errorf("action %s: reveal actions and internal reads are read actions", ref)
	case flagged && (h.Reveal == nil || h.Read != nil):
		return fmt.Errorf("action %s: a reveal action or internal read has a Reveal handler and no Read handler", ref)
	case !flagged && h.Reveal != nil:
		return fmt.Errorf("action %s: only reveal actions and internal reads have a Reveal handler", ref)
	case s.Reveal && s.MinScope != ScopeAdmin:
		return fmt.Errorf("action %s: a reveal action declares MinScope admin", ref)
	}
	return nil
}

var taskIDPattern = regexp.MustCompile(`^[a-z][a-z0-9]*\.[a-z][a-z0-9-]*$`)

// checkBackgroundTasks applies the rules of spec 1.4 to one module's tasks:
// an id is <module>.<name> and unique, since it names the task's audit actor
// system:<id>, and every task has a Run.
func checkBackgroundTasks(moduleID string, tasks []BackgroundTask) []error {
	var errs []error
	seen := map[string]bool{}
	for _, t := range tasks {
		switch {
		case !taskIDPattern.MatchString(t.ID) || !strings.HasPrefix(t.ID, moduleID+"."):
			errs = append(errs, fmt.Errorf("background task %q must match %s and start with %q", t.ID, taskIDPattern, moduleID+"."))
		case seen[t.ID]:
			errs = append(errs, fmt.Errorf("background task %s registered twice", t.ID))
		case t.Run == nil:
			errs = append(errs, fmt.Errorf("background task %s has no Run", t.ID))
		case t.Every < 0:
			errs = append(errs, fmt.Errorf("background task %s: Every %s is negative", t.ID, t.Every))
		}
		seen[t.ID] = true
	}
	return errs
}

// BackgroundTasks returns module id's background tasks in the order its
// Background implementation lists them; nil for a module without any.
func (r *Registry) BackgroundTasks(id string) []BackgroundTask {
	var out []BackgroundTask
	for _, t := range r.tasks {
		if strings.HasPrefix(t.ID, id+".") {
			out = append(out, t)
		}
	}
	return out
}

// Action returns one action version.
func (r *Registry) Action(ref ActionRef) (ActionDef, bool) {
	a, ok := r.actions[ref]
	return a, ok
}

// Actions returns every action, sorted by name and version.
func (r *Registry) Actions() []ActionDef {
	out := make([]ActionDef, 0, len(r.actions))
	for _, a := range r.actions {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Spec.Name != out[j].Spec.Name {
			return out[i].Spec.Name < out[j].Spec.Name
		}
		return out[i].Spec.Version < out[j].Spec.Version
	})
	return out
}

// Resource returns one resource.
func (r *Registry) Resource(name string) (ResourceDef, bool) {
	res, ok := r.resources[name]
	return res, ok
}

// Resources returns every resource, sorted by name.
func (r *Registry) Resources() []ResourceDef {
	out := make([]ResourceDef, 0, len(r.resources))
	for _, res := range r.resources {
		out = append(out, res)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Stream returns one stream of module.
func (r *Registry) Stream(module, name string) (StreamDef, bool) {
	st, ok := r.streams[module+"."+name]
	return st.Def, ok
}

// Channel returns one channel of module.
func (r *Registry) Channel(module, name string) (ChannelDef, bool) {
	d, ok := r.channels[module+"."+name]
	return d, ok
}

// Streams returns every stream, sorted by module and then name.
func (r *Registry) Streams() []ModuleStream {
	out := make([]ModuleStream, 0, len(r.streams))
	for _, st := range r.streams {
		out = append(out, st)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Module != out[j].Module {
			return out[i].Module < out[j].Module
		}
		return out[i].Def.Name < out[j].Def.Name
	})
	return out
}

// Modules returns the manifests in registration order.
func (r *Registry) Modules() []Manifest { return slices.Clone(r.modules) }

// EnablementHook returns the hook of module id, when its module value
// implements EnablementHook.
func (r *Registry) EnablementHook(id string) (EnablementHook, bool) {
	h, ok := r.hooks[id]
	return h, ok
}

// FileManager returns the file manager of module id, when its module value
// implements FileManager.
func (r *Registry) FileManager(id string) (FileManager, bool) {
	f, ok := r.files[id]
	return f, ok
}

// Module returns one module's manifest.
func (r *Registry) Module(id string) (Manifest, bool) {
	for _, m := range r.modules {
		if m.ID == id {
			return m, true
		}
	}
	return Manifest{}, false
}
