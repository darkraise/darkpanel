package modules_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/spf13/cobra"

	"github.com/darkraise/darkpanel/internal/cli"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/schema"
)

// The registration rules of spec section 2, written out here rather than
// taken from internal/core, so that a rule weakened there fails this test.
var (
	moduleIDRule   = regexp.MustCompile(`^[a-z][a-z0-9]*$`)
	actionNameRule = regexp.MustCompile(`^[a-z][a-z0-9]*\.[a-z][a-z0-9]*\.[a-z][a-z0-9-]*$`)
	resourceRule   = regexp.MustCompile(`^[a-z][a-z0-9]*\.[a-z][a-z0-9]*$`)
	reservedCLI    = []string{
		"serve", "agent", "update", "user", "controller", "change", "uninstall", "version",
		"host", "module", "token", "audit", "help", "completion",
	}
)

// TestRegistrationRules checks every rule of spec section 2 over the real
// registry: module ids, action and resource names, unique versions,
// compensating actions, and the sides of break-glass and revertible actions.
func TestRegistrationRules(t *testing.T) {
	reg := built(t)
	names := map[string]bool{}
	for _, def := range reg.Actions() {
		names[def.Spec.Name] = true
	}
	ids := map[string]bool{}
	for _, m := range reg.Modules() {
		switch {
		case !moduleIDRule.MatchString(m.ID):
			t.Errorf("module id %q does not match %s", m.ID, moduleIDRule)
		case slices.Contains(reservedCLI, m.ID):
			t.Errorf("module id %q is a reserved CLI name", m.ID)
		case ids[m.ID]:
			t.Errorf("module id %q is registered twice", m.ID)
		}
		ids[m.ID] = true
		refs := map[core.ActionRef]bool{}
		for _, a := range m.Actions {
			s := a.Spec
			if !actionNameRule.MatchString(s.Name) || !strings.HasPrefix(s.Name, m.ID+".") {
				t.Errorf("action %s: name must match %s and start with %s.", s.Name, actionNameRule, m.ID)
			}
			if refs[a.Ref()] {
				t.Errorf("action %s is registered twice", a.Ref())
			}
			refs[a.Ref()] = true
			if s.Class == core.ClassCompensable && a.Handler.Inverse == nil && !s.ForwardOnly && !names[s.CompensatedBy] {
				t.Errorf("action %s: compensating action %q is not registered", a.Ref(), s.CompensatedBy)
			}
			if s.CompensatedBy != "" && !names[s.CompensatedBy] {
				t.Errorf("action %s: names compensating action %q, which is not registered", a.Ref(), s.CompensatedBy)
			}
			if s.BreakGlass && s.Side != core.SideController {
				t.Errorf("action %s: break-glass but %s-side", a.Ref(), s.Side)
			}
			if s.Class == core.ClassRevertible && s.Side != core.SideAgent {
				t.Errorf("action %s: revertible but %s-side", a.Ref(), s.Side)
			}
			// lifecycle.Holders tells by the locks what has not ended on a host. An
			// update of Darkpanel takes them all as an operation of its own.
			if s.Side == core.SideAgent && s.Class != core.ClassRead && len(s.LockKeys) == 0 && s.LockKeysFor == nil &&
				!strings.HasPrefix(s.Name, "core.update.") {
				t.Errorf("action %s: changes a host and has no lock key", a.Ref())
			}
			if def, ok := reg.Action(a.Ref()); !ok || def.Spec.Name != s.Name {
				t.Errorf("action %s of module %s is not in the registry", a.Ref(), m.ID)
			}
		}
		for i, res := range m.Resources {
			if !resourceRule.MatchString(res.Name) || !strings.HasPrefix(res.Name, m.ID+".") {
				t.Errorf("resource %s: name must match %s and start with %s.", res.Name, resourceRule, m.ID)
			}
			if slices.ContainsFunc(m.Resources[:i], func(r core.ResourceDef) bool { return r.Name == res.Name }) {
				t.Errorf("resource %s is registered twice", res.Name)
			}
			if _, ok := reg.Resource(res.Name); !ok {
				t.Errorf("resource %s of module %s is not in the registry", res.Name, m.ID)
			}
		}
	}
	if !ids[core.ModuleIDCore] || reg.Modules()[0].ID != core.ModuleIDCore {
		t.Errorf("the core module is not registered first")
	}
}

// TestEveryActionHasACLICommand is spec section 10's parity test (register
// row 3): the CLI built from the real registry, as cmd/darkpanel builds it,
// has a generated command for every action, mutating or read, and for every
// resource.
func TestEveryActionHasACLICommand(t *testing.T) {
	reg := built(t)
	root, err := cli.NewRoot(cli.Options{Registry: reg, Commands: []*cobra.Command{{Use: "serve"}, {Use: "version"}}})
	if err != nil {
		t.Fatalf("cli.NewRoot: %v", err)
	}
	mutating := 0
	for _, def := range reg.Actions() {
		if def.Spec.Class != core.ClassRead {
			mutating++
		}
		if def.Spec.Internal || def.Spec.ServiceOnly {
			continue
		}
		if _, ok := cli.FindCommand(root, def.Spec.Name); !ok {
			t.Errorf("action %s has no CLI command darkpanel %s", def.Ref(), strings.Join(cli.CommandPath(def.Spec.Name), " "))
		}
	}
	for _, res := range reg.Resources() {
		if _, ok := cli.FindCommand(root, res.Name); !ok {
			t.Errorf("resource %s has no CLI command darkpanel %s", res.Name, strings.Join(cli.CommandPath(res.Name), " "))
		}
	}
	if mutating == 0 {
		t.Error("the registry has no mutating action, so parity proved nothing")
	}
}

// TestHostFieldsTakeNames: a command takes the name of a host in every input
// field that its action declares to name hosts.
func TestHostFieldsTakeNames(t *testing.T) {
	reg := built(t)
	root, err := cli.NewRoot(cli.Options{Registry: reg, Commands: []*cobra.Command{{Use: "serve"}, {Use: "version"}}})
	if err != nil {
		t.Fatalf("cli.NewRoot: %v", err)
	}
	checked := 0
	for _, def := range reg.Actions() {
		cmd, ok := cli.FindCommand(root, def.Spec.Name)
		if !ok {
			continue
		}
		for _, pointer := range def.Spec.HostPointers {
			name := strings.ToLower(regexp.MustCompile(`[A-Z]`).ReplaceAllString(strings.TrimPrefix(pointer, "/"), "-$0"))
			if f := cmd.Flags().Lookup(name); f == nil || !strings.Contains(f.Usage, "The name of a host works too.") {
				t.Errorf("%s: --%s does not take the name of a host; add its field to hostFields of internal/cli", def.Ref(), name)
			}
			checked++
		}
	}
	if checked == 0 {
		t.Error("no action declares host pointers")
	}
}

// TestDockerChangesRecheckItsModules: a change that can bring Docker to a host or take it away has every module
// checked again whose preflight asks for Docker, or the module keeps the answer from before the change.
func TestDockerChangesRecheckItsModules(t *testing.T) {
	reg := built(t)
	var need []string
	for _, m := range reg.Modules() {
		if m.ID == "docker" || slices.ContainsFunc(m.Preflight, func(c core.PreflightCheck) bool { return c.ID == m.ID+".docker" }) {
			need = append(need, m.ID)
		}
	}
	if len(need) < 2 {
		t.Fatalf("the modules that need Docker are %v, which proves nothing", need)
	}
	for _, a := range reg.Actions() {
		if !slices.Contains(a.Spec.Rechecks, "docker") {
			continue
		}
		for _, id := range need {
			if !slices.Contains(a.Spec.Rechecks, id) {
				t.Errorf("action %s rechecks %v, but not %s, which needs Docker too", a.Ref(), a.Spec.Rechecks, id)
			}
		}
	}
}

// TestPointerOutputsAreNullable is register row 70's guard: a pointer field
// encodes null, so every pointer field of a registered output type must be
// published with a schema that accepts null (the jsonschema:"nullable"
// tag).
func TestPointerOutputsAreNullable(t *testing.T) {
	reg := built(t)
	var problems []string
	for _, def := range reg.Actions() {
		problems = append(problems, nullableProblems(t, def.Ref().String(), def.OutputType)...)
	}
	for _, res := range reg.Resources() {
		problems = append(problems, nullableProblems(t, res.Name, res.OutputType)...)
	}
	for _, p := range problems {
		t.Error(p)
	}
}

// TestNullableGuardFindsUntaggedPointers proves the guard on a type with an
// untagged pointer at the top and inside a list.
func TestNullableGuardFindsUntaggedPointers(t *testing.T) {
	type item struct {
		Note *int `json:"note"`
	}
	type probe struct {
		Bare   *string  `json:"bare"`
		Tagged *string  `json:"tagged" jsonschema:"nullable"`
		Items  []item   `json:"items"`
		Nested *[]item  `json:"nested" jsonschema:"nullable"`
		Plain  []string `json:"plain"`
	}
	got := nullableProblems(t, "probe", reflect.TypeFor[probe]())
	want := []string{
		"probe: output field bare is a pointer but its schema does not accept null; tag it jsonschema:\"nullable\"",
		"probe: output field items[].note is a pointer but its schema does not accept null; tag it jsonschema:\"nullable\"",
		"probe: output field nested[].note is a pointer but its schema does not accept null; tag it jsonschema:\"nullable\"",
	}
	if !slices.Equal(got, want) {
		t.Errorf("problems:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// nullableProblems walks output type typ together with its published schema
// and describes every pointer field whose property does not accept null.
func nullableProblems(t *testing.T, owner string, typ reflect.Type) []string {
	t.Helper()
	raw, err := schema.Output(typ)
	if err != nil {
		t.Fatalf("%s: schema.Output: %v", owner, err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("%s: %v", owner, err)
	}
	defs, _ := doc["$defs"].(map[string]any)
	w := &nullWalker{t: t, owner: owner, defs: defs}
	w.walk(typ, doc, "")
	return w.problems
}

type nullWalker struct {
	t        *testing.T
	owner    string
	defs     map[string]any
	problems []string
}

// resolve follows "#/$defs/<name>" references.
func (w *nullWalker) resolve(s map[string]any) map[string]any {
	for range 32 {
		name, ok := strings.CutPrefix(fmt.Sprint(s["$ref"]), "#/$defs/")
		if !ok {
			return s
		}
		s, _ = w.defs[name].(map[string]any)
	}
	return s
}

// branches returns the alternatives of s that are not the null type: the
// members of its oneOf or anyOf, or s itself.
func (w *nullWalker) branches(s map[string]any) []map[string]any {
	s = w.resolve(s)
	var out []map[string]any
	for _, key := range []string{"oneOf", "anyOf"} {
		list, _ := s[key].([]any)
		for _, b := range list {
			if m, ok := b.(map[string]any); ok && m["type"] != "null" {
				out = append(out, w.branches(m)...)
			}
		}
	}
	if len(out) == 0 && s != nil {
		out = append(out, s)
	}
	return out
}

// acceptsNull compiles the property schema s with the document's $defs, as
// the production validator compiles schemas, and validates null.
func (w *nullWalker) acceptsNull(s map[string]any) bool {
	doc := map[string]any{"$defs": w.defs}
	for k, v := range s {
		doc[k] = v
	}
	b, err := json.Marshal(doc)
	if err != nil {
		w.t.Fatal(err)
	}
	parsed, err := jsonschema.UnmarshalJSON(bytes.NewReader(b))
	if err != nil {
		w.t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource("urn:darkpanel:property", parsed); err != nil {
		w.t.Fatal(err)
	}
	sch, err := c.Compile("urn:darkpanel:property")
	if err != nil {
		w.t.Fatalf("%s: compile a property schema: %v", w.owner, err)
	}
	return sch.Validate(nil) == nil
}

func (w *nullWalker) walk(typ reflect.Type, s map[string]any, path string) {
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	for _, b := range w.branches(s) {
		switch typ.Kind() {
		case reflect.Slice, reflect.Array:
			if items, ok := b["items"].(map[string]any); ok {
				w.walk(typ.Elem(), items, strings.TrimSuffix(path, ".")+"[].")
			}
		case reflect.Map:
			if values, ok := b["additionalProperties"].(map[string]any); ok {
				w.walk(typ.Elem(), values, strings.TrimSuffix(path, ".")+"{}.")
			}
			patterns, _ := b["patternProperties"].(map[string]any) // integer-keyed maps
			for _, p := range patterns {
				if values, ok := p.(map[string]any); ok {
					w.walk(typ.Elem(), values, strings.TrimSuffix(path, ".")+"{}.")
				}
			}
		case reflect.Struct:
			if props, ok := b["properties"].(map[string]any); ok {
				w.fields(typ, props, path)
			} // otherwise a type with its own representation, such as time.Time
		}
	}
}

func (w *nullWalker) fields(typ reflect.Type, props map[string]any, path string) {
	for f := range typ.Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		ft := f.Type
		for ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		switch {
		case name == "-":
			continue
		case f.Anonymous && name == "" && ft.Kind() == reflect.Struct:
			w.fields(ft, props, path) // embedded fields are inlined
			continue
		case !f.IsExported():
			continue
		case name == "":
			name = f.Name
		}
		p, ok := props[name].(map[string]any)
		if !ok {
			continue
		}
		if f.Type.Kind() == reflect.Pointer && !w.acceptsNull(p) {
			w.problems = append(w.problems, fmt.Sprintf(
				"%s: output field %s%s is a pointer but its schema does not accept null; tag it jsonschema:\"nullable\"",
				w.owner, path, name))
		}
		w.walk(f.Type, p, path+name+".")
	}
}

// TestPanelCLICommands is the parity test for the panel: every panel action but the internal connector check has its
// generated command, and listener revoke, the break-glass action, takes the controller socket's flags in place of
// --url and --host and refuses --local. The agent-side network commands take --host and the others --url.
func TestPanelCLICommands(t *testing.T) {
	var stdout, stderr bytes.Buffer
	root, err := cli.NewRoot(cli.Options{
		Registry: built(t), Stdout: &stdout, Stderr: &stderr,
		Commands: []*cobra.Command{{Use: "serve"}, {Use: "version"}},
	})
	if err != nil {
		t.Fatalf("cli.NewRoot: %v", err)
	}
	tests := []struct {
		action   string
		path     string
		socket   bool // the break-glass flags --socket and --dev instead of --url
		hostFlag bool // an agent-side command
	}{
		{"panel.exposure.add", "darkpanel panel exposure add", false, false},
		{"panel.exposure.remove", "darkpanel panel exposure remove", false, false},
		{"panel.exposure.status", "darkpanel panel exposure status", false, false},
		{"panel.listener.open", "darkpanel panel listener open", false, false},
		{"panel.listener.revoke", "darkpanel panel listener revoke", true, false},
		{"panel.network.create", "darkpanel panel network create", false, true},
		{"panel.network.remove", "darkpanel panel network remove", false, true},
	}
	for _, tc := range tests {
		cmd, ok := cli.FindCommand(root, tc.action)
		if !ok {
			t.Errorf("action %s has no generated command %s", tc.action, tc.path)
			continue
		}
		if cmd.CommandPath() != tc.path {
			t.Errorf("action %s: command %q, want %q", tc.action, cmd.CommandPath(), tc.path)
		}
		flags := cmd.Flags()
		hasSocket := flags.Lookup("socket") != nil && flags.Lookup("dev") != nil
		if hasSocket != tc.socket || (flags.Lookup("url") != nil) == tc.socket || (flags.Lookup("host") != nil) != tc.hostFlag {
			t.Errorf("%s: socket flags %v, url flag %v, host flag %v; want socket flags %v and host flag %v",
				tc.path, hasSocket, flags.Lookup("url") != nil, flags.Lookup("host") != nil, tc.socket, tc.hostFlag)
		}
	}
	if _, ok := cli.FindCommand(root, "panel.connector.check"); ok {
		t.Error("the internal action panel.connector.check has a generated command")
	}
	root.SetArgs([]string{"panel", "listener", "revoke", "--local"})
	if err := root.Execute(); err == nil || !strings.Contains(err.Error(), "--local reaches only this host's agent") {
		t.Errorf("darkpanel panel listener revoke --local: %v, want it refused because the action is not agent-side", err)
	}
}

// w10sfModule is a module whose manifest the test chooses.
type w10sfModule core.Manifest

func (m w10sfModule) Manifest() core.Manifest { return core.Manifest(m) }

// TestW10SfResourceRuleMatchesCore shows that the resource rule written out
// in this file accepts exactly the names core.NewRegistry accepts, so the
// test guards the rule core enforces and no looser one.
func TestW10SfResourceRuleMatchesCore(t *testing.T) {
	read := func(context.Context, core.Env) (json.RawMessage, error) { return json.RawMessage(`{}`), nil }
	tests := []struct {
		name     string
		accepted bool
	}{
		{"w10sf.status", true},
		{"w10sf.ports2", true},
		{"w10sf.docker-ports", false},
		{"w10sf.Status", false},
		{"w10sf.2status", false},
		{"w10sf", false},
		{"w10sf.a.b", false},
	}
	for _, tt := range tests {
		_, err := core.NewRegistry(w10sfModule{ID: "w10sf", Version: 1, Resources: []core.ResourceDef{{Name: tt.name, Read: read}}})
		if (err == nil) != tt.accepted {
			t.Errorf("core.NewRegistry with resource %q: error %v, want accepted = %v", tt.name, err, tt.accepted)
		}
		if got := resourceRule.MatchString(tt.name) && strings.HasPrefix(tt.name, "w10sf."); got != tt.accepted {
			t.Errorf("resourceRule on %q = %v, want %v, as core decides", tt.name, got, tt.accepted)
		}
	}
}

// TestW12cDeployPublicCommandIsV2: the generated npm instance deploy-public
// command takes the latest version, so it has v2's --firewall and --ipv6.
func TestW12cDeployPublicCommandIsV2(t *testing.T) {
	root, err := cli.NewRoot(cli.Options{Registry: built(t), Commands: []*cobra.Command{{Use: "serve"}, {Use: "version"}}})
	if err != nil {
		t.Fatalf("cli.NewRoot: %v", err)
	}
	cmd, ok := cli.FindCommand(root, "npm.instance.deploy-public")
	if !ok {
		t.Fatal("npm.instance.deploy-public has no command")
	}
	for _, flag := range []string{"host-id", "acme-email", "integration", "firewall", "ipv6"} {
		if cmd.Flags().Lookup(flag) == nil {
			t.Errorf("%s has no --%s", cmd.CommandPath(), flag)
		}
	}
}

// TestRegistry shows that the registry holds the six M11 host-administration
// modules, with console and jobs off until an admin turns them on, and the
// M12 backups, databases and stacks modules on, with their trees: restored
// copies, database instance files and stacks kept at uninstall.
func TestRegistry(t *testing.T) {
	enabled := map[string]bool{}
	trees := map[string]map[string]bool{}
	for _, m := range built(t).Modules() {
		enabled[m.ID] = m.DefaultEnabled
		for _, op := range m.OwnedPaths {
			if op.Kind == core.OwnedTree {
				if trees[m.ID] == nil {
					trees[m.ID] = map[string]bool{}
				}
				trees[m.ID][op.Path] = op.Keep
			}
		}
	}
	wantTrees := map[string]bool{
		"/var/lib/darkpanel/tools": false, "/var/cache/darkpanel-restic": false, "/var/lib/darkpanel/backups": false,
		"/var/lib/darkpanel-data/restores": true,
	}
	if !maps.Equal(trees["backups"], wantTrees) {
		t.Errorf("module backups declares the trees %v (path: keep), want %v", trees["backups"], wantTrees)
	}
	if want := map[string]bool{"/var/lib/darkpanel-data/databases": true}; !maps.Equal(trees["databases"], want) {
		t.Errorf("module databases declares the trees %v (path: keep), want %v", trees["databases"], want)
	}
	if want := map[string]bool{"/var/lib/darkpanel-data/stacks": true}; !maps.Equal(trees["stacks"], want) {
		t.Errorf("module stacks declares the trees %v (path: keep), want %v", trees["stacks"], want)
	}
	for id, want := range map[string]bool{
		"services": true, "users": true, "fail2ban": true, "tuning": true, "console": false, "jobs": false,
		"backups": true, "databases": true, "stacks": true, "baseline": true, "headscale": true,
	} {
		got, ok := enabled[id]
		switch {
		case !ok:
			t.Errorf("the registry has no module %s", id)
		case got != want:
			t.Errorf("module %s: DefaultEnabled = %v, want %v", id, got, want)
		}
	}
}

// sysctlOverlaps lists every pair of modules that declare one sysctl key:
// equal segment by segment, where an <iface> segment of either takes any.
func sysctlOverlaps(mods []core.Manifest) []string {
	type decl struct{ module, key string }
	var all []decl
	for _, m := range mods {
		for _, op := range m.OwnedPaths {
			if op.Kind == core.OwnedSysctl {
				all = append(all, decl{m.ID, op.Path})
			}
		}
	}
	overlap := func(a, b string) bool {
		as, bs := strings.Split(a, "/"), strings.Split(b, "/")
		if len(as) != len(bs) {
			return false
		}
		for i := range as {
			if as[i] != bs[i] && as[i] != "<iface>" && bs[i] != "<iface>" {
				return false
			}
		}
		return true
	}
	var out []string
	for i, a := range all {
		for _, b := range all[i+1:] {
			if a.module != b.module && overlap(a.key, b.key) {
				out = append(out, fmt.Sprintf("%s %s and %s %s", a.module, a.key, b.module, b.key))
			}
		}
	}
	return out
}

// TestSysctlKeysUnique is spec section 7's check: no two modules declare
// one sysctl key, so the key tuning sets is never one another module
// writes.
func TestSysctlKeysUnique(t *testing.T) {
	sysctl := func(id string, keys ...string) core.Manifest {
		m := core.Manifest{ID: id}
		for _, k := range keys {
			m.OwnedPaths = append(m.OwnedPaths, core.OwnedPath{Path: k, Kind: core.OwnedSysctl, Pattern: "^[0-9]+$"})
		}
		return m
	}
	for name, c := range map[string]struct {
		mods []core.Manifest
		want int
	}{
		"one key in two modules":    {[]core.Manifest{sysctl("a", "vm/swappiness"), sysctl("b", "vm/swappiness")}, 1},
		"an interface key and one":  {[]core.Manifest{sysctl("a", "net/ipv6/conf/<iface>/forwarding"), sysctl("b", "net/ipv6/conf/all/forwarding")}, 1},
		"two keys of one module":    {[]core.Manifest{sysctl("a", "vm/swappiness", "vm/dirty_ratio")}, 0},
		"different keys":            {[]core.Manifest{sysctl("a", "vm/swappiness"), sysctl("b", "vm/dirty_ratio")}, 0},
		"same prefix, other length": {[]core.Manifest{sysctl("a", "net/ipv4/conf/<iface>/rp_filter"), sysctl("b", "net/ipv4/conf/rp_filter")}, 0},
	} {
		if got := sysctlOverlaps(c.mods); len(got) != c.want {
			t.Errorf("%s: overlaps %q, want %d", name, got, c.want)
		}
	}
	reg := built(t)
	if got := sysctlOverlaps(reg.Modules()); len(got) != 0 {
		t.Errorf("modules declare one sysctl key: %q", got)
	}
	declared := 0
	for _, m := range reg.Modules() {
		for _, op := range m.OwnedPaths {
			if op.Kind == core.OwnedSysctl && (m.ID == "tuning" || m.ID == "firewall") {
				declared++
			}
		}
	}
	if declared < 28+5 {
		t.Errorf("the registry declares %d sysctl keys of tuning and firewall, want the 28 and 5 they declare", declared)
	}
}

func TestShippedUndoStepUp(t *testing.T) {
	reg := built(t)
	for name, want := range map[string]bool{
		"jobs.job.create": true, "jobs.job.update": true, "jobs.job.delete": true,
		"users.sudo.remove": true, "users.key.remove": true, "users.user.create": true,
		"jobs.job.enable": false, "services.unit.start": false,
		"databases.instance.create": true, "databases.user.create": true, "databases.database.create": false,
	} {
		def, ok := reg.Action(core.ActionRef{Name: name, Version: 1})
		if !ok {
			t.Errorf("%s/v1 is not registered", name)
			continue
		}
		if got := def.UndoNeedsStepUp(); got != want {
			t.Errorf("%s: UndoNeedsStepUp() = %v, want %v", name, got, want)
		}
	}
}
