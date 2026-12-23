package panel

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/netip"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/schema"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/modules/cloudflare"
	"github.com/darkraise/darkpanel/internal/modules/firewall"
	"github.com/darkraise/darkpanel/internal/modules/firewall/model"
	"github.com/darkraise/darkpanel/internal/modules/npm"
)

const (
	eaHost   = "h1"
	eaName   = "panel.example.com"
	eaTunnel = "8e6f7a8b-9c0d-4e1f-a2b3-c4d5e6f70819"
	eaChange = "01JEXPOSURE0000000000000A"
)

var (
	eaSubnet  = netip.MustParsePrefix("172.31.255.248/29")
	eaGateway = netip.MustParseAddr("172.31.255.249")
	eaProxy   = netip.MustParseAddr("172.31.255.250")
)

// eaEnv is a controller env over a database that holds the controller's host h1, another host h2 and an
// administrator who has enrolled TOTP, so that no refusal applies until a test adds its cause.
func eaEnv(t *testing.T) (core.Env, *store.DB) {
	t.Helper()
	db := fdDB(t)
	fdInsertHost(t, db, eaHost, true)
	fdInsertHost(t, db, "h2", false)
	fdInsertUser(t, db, "admin", "active")
	return fdEnv(t, db, fdNewListeners(), core.CallContext{}), db
}

func eaNPMInput(port int) ExposeInput {
	return ExposeInput{Via: ViaNPM, Hostname: eaName, HostID: eaHost, Port: port}
}

func eaTunnelInput(port int) ExposeInput {
	return ExposeInput{Via: ViaTunnel, Hostname: eaName, HostID: eaHost, Tunnel: eaTunnel, Port: port}
}

func eaJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// eaSteps asks the composite for its steps the way the engine does, through the erased handler.
func eaSteps(t *testing.T, env core.Env, in ExposeInput) ([]core.Step, error) {
	t.Helper()
	return exposureAddAction().Handler.Steps(context.Background(), env, eaJSON(t, in))
}

// eaOK returns the steps of in, which must be accepted.
func eaOK(t *testing.T, in ExposeInput) []core.Step {
	t.Helper()
	env, _ := eaEnv(t)
	steps, err := eaSteps(t, env, in)
	if err != nil {
		t.Fatalf("steps: %v", err)
	}
	return steps
}

// eaGeneric is v as decoded JSON.
func eaGeneric(t *testing.T, v any) any {
	t.Helper()
	var out any
	if err := json.Unmarshal(eaJSON(t, v), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

var eaRef = regexp.MustCompile(`\$\{([^}]*)\}`)

// eaResolve resolves the references of a step template against the composite's input in and the outputs of earlier
// steps, as the engine does: a string that is exactly one reference becomes the referenced value with its JSON type,
// a reference inside a longer string is replaced by the value's text. A reference to a member that does not exist
// fails the test, as it fails the plan.
func eaResolve(t *testing.T, tmpl json.RawMessage, in any, outputs map[string]any) json.RawMessage {
	t.Helper()
	steps := map[string]any{}
	for id, v := range outputs {
		steps[id] = map[string]any{"output": eaGeneric(t, v)}
	}
	root := map[string]any{"input": eaGeneric(t, in), "steps": steps}
	lookup := func(ref string) any {
		var cur any = root
		for _, p := range strings.Split(ref, ".") {
			m, ok := cur.(map[string]any)
			if !ok {
				t.Errorf("reference ${%s}: %q is looked up in a value that has no members", ref, p)
				return nil
			}
			if cur, ok = m[p]; !ok {
				t.Errorf("reference ${%s}: there is no member %q", ref, p)
				return nil
			}
		}
		return cur
	}
	var walk func(v any) any
	walk = func(v any) any {
		switch x := v.(type) {
		case string:
			if m := eaRef.FindStringSubmatch(x); m != nil && m[0] == x {
				return lookup(m[1])
			}
			return eaRef.ReplaceAllStringFunc(x, func(s string) string { return fmt.Sprint(lookup(s[2 : len(s)-1])) })
		case map[string]any:
			for k, e := range x {
				x[k] = walk(e)
			}
		case []any:
			for i, e := range x {
				x[i] = walk(e)
			}
		}
		return v
	}
	var tv any
	if err := json.Unmarshal(tmpl, &tv); err != nil {
		t.Fatalf("template %s: %v", tmpl, err)
	}
	out, err := json.Marshal(walk(tv))
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// eaStrict decodes raw into a T and refuses a member T does not have.
func eaStrict[T any](t *testing.T, raw json.RawMessage) T {
	t.Helper()
	var v T
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("input %s: %v", raw, err)
	}
	return v
}

// eaOutputs are the outputs the earlier steps of an exposure on port answer.
func eaOutputs(port uint16) map[string]any {
	return map[string]any{
		"network": NetworkView{Network: NetworkName, ID: "n1", Subnet: eaSubnet, Gateway: eaGateway, Proxy: eaProxy},
		"listen": ListenerOpenOutput{
			ExposureID: eaChange, ListenerID: "l1", RuleID: RuleID(eaChange), Address: netip.AddrPortFrom(eaGateway, port),
		},
		"cert": npm.CertificateView{ID: 42},
	}
}

// eaDef returns the declaration of action name of the npm, cloudflare or firewall module.
func eaDef(t *testing.T, name string) (core.ActionDef, bool) {
	t.Helper()
	for _, m := range []core.Module{npm.Module(), cloudflare.Module(), firewall.Module()} {
		for _, a := range m.Manifest().Actions {
			if a.Spec.Name == name && a.Spec.Version == 1 {
				return a, true
			}
		}
	}
	return core.ActionDef{}, false
}

// eaWantStep fails the test unless s is the step id on host running action after the steps after.
func eaWantStep(t *testing.T, s core.Step, id, host, action string, after []string) {
	t.Helper()
	if s.ID != id || s.Host != host || s.Action.String() != action || !slices.Equal(s.After, after) {
		t.Errorf("step %+v, want %s: %s on host %q after %v", s, id, action, host, after)
	}
}

func eaIDs(steps []core.Step) []string {
	var ids []string
	for _, s := range steps {
		ids = append(ids, s.ID)
	}
	return ids
}

var eaStepRef = regexp.MustCompile(`\$\{steps\.([a-z][a-z0-9]*)\.`)

// eaCheckGraph applies the registry-time rules of the composite engine that a test can reach: unique ids, steps that
// follow earlier steps only, references only to steps the referencing step follows, host exactly for agent actions,
// a revertible step only last, and an undo handler for every compensable step of the module's neighbours. The
// resolved input of a step of another module must be valid for that action.
func eaCheckGraph(t *testing.T, steps []core.Step, in ExposeInput, port uint16) {
	t.Helper()
	pos := map[string]int{}
	follows := map[string]map[string]bool{}
	for i, s := range steps {
		if _, dup := pos[s.ID]; dup {
			t.Errorf("step id %s is used twice", s.ID)
		}
		set := map[string]bool{}
		for _, a := range s.After {
			if _, ok := pos[a]; !ok {
				t.Errorf("step %s follows %s, which is not an earlier step", s.ID, a)
			}
			set[a] = true
			for f := range follows[a] {
				set[f] = true
			}
		}
		pos[s.ID], follows[s.ID] = i, set
		for _, m := range eaStepRef.FindAllStringSubmatch(string(s.Input), -1) {
			if !set[m[1]] {
				t.Errorf("step %s references step %s, which it does not follow", s.ID, m[1])
			}
		}
		def, ok := eaDef(t, s.Action.Name)
		if !ok {
			continue
		}
		if (def.Spec.Side == core.SideController) != (s.Host == "") {
			t.Errorf("step %s: %s is a %s-side action and the step's host is %q", s.ID, s.Action, def.Spec.Side, s.Host)
		}
		if def.Spec.Class == core.ClassRevertible && i != len(steps)-1 {
			t.Errorf("step %s: %s is revertible and must be the last step", s.ID, s.Action)
		}
		if def.Spec.Class == core.ClassCompensable && def.Handler.Inverse == nil {
			t.Errorf("step %s: %s has no undo handler, which a reverse composite needs", s.ID, s.Action)
		}
		resolved := eaResolve(t, s.Input, in, eaOutputs(port))
		if err := schema.NewValidator().ValidateInput(def, resolved); err != nil {
			t.Errorf("step %s: input %s is invalid for %s: %v", s.ID, resolved, s.Action, err)
		}
	}
}

// eaPorts checks the final firewall step: one allow rule from the proxy to the gateway on the bridge, with the
// rule id the listener step answers, labelled with the hostname.
func eaPorts(t *testing.T, s core.Step, in ExposeInput, port uint16, after string) {
	t.Helper()
	eaWantStep(t, s, "ports", eaHost, "firewall.rules.apply/v1", []string{after})
	got := eaStrict[firewall.RulesApplyInput](t, eaResolve(t, s.Input, in, eaOutputs(port)))
	want := []model.Rule{{
		ID: RuleID(eaChange), Action: model.ActionAllow, Direction: model.DirIn, Proto: model.ProtoTCP,
		From: eaProxy.String(), To: eaGateway.String(), ToPort: strconv.Itoa(int(port)), InIface: BridgeName, Family: model.FamilyV4,
	}}
	if got.Label != "panel exposure "+eaName || !reflect.DeepEqual(got.Add, want) || len(got.Delete) != 0 || got.Guard != nil || len(got.Overrides) != 0 {
		t.Errorf("ports input %+v, want label %q and the rules %+v", got, "panel exposure "+eaName, want)
	}
	if !strings.Contains(string(s.Input), "${steps.listen.output.ruleId}") {
		t.Errorf("ports template %s does not take the rule id from the listen step", s.Input)
	}
}

// TestEaDeclaration: a controller-side composite that takes the module's coordination lock, unwinds in reverse and
// needs the admin scope, over an input the schema accepts.
func TestEaDeclaration(t *testing.T) {
	def := exposureAddAction()
	s := def.Spec
	if s.Name != ActionAdd || s.Version != 1 || s.Summary == "" || s.Class != core.ClassComposite || s.Side != core.SideController ||
		s.Unwind != core.UnwindReverse || s.MinScope != core.ScopeAdmin || !slices.Equal(s.LockKeys, []string{"composite:panel"}) {
		t.Errorf("spec %+v, want version 1, a summary, a controller-side composite, unwind reverse, admin scope, lock composite:panel", s)
	}
	if def.Handler.Steps == nil || def.Handler.Output == nil {
		t.Error("the handler lacks Steps or Output")
	}
	if _, err := schema.ActionSnapshot(def); err != nil {
		t.Errorf("schema: %v", err)
	}
	for _, in := range []ExposeInput{eaNPMInput(0), eaTunnelInput(0), eaNPMInput(9444)} {
		if err := schema.NewValidator().ValidateInput(def, eaJSON(t, in)); err != nil {
			t.Errorf("a valid input %+v is refused by the schema: %v", in, err)
		}
	}
}

// TestEaRefusals: Steps refuses in the order input, host, TOTP, existing exposure; each row also holds the causes
// that come after its own, to pin the order. An exposure that is gone refuses nothing.
func TestEaRefusals(t *testing.T) {
	pending := func(t *testing.T, db *store.DB) { fdInsertUser(t, db, "newcomer", "pending") }
	exposure := func(state, removal, change string) func(t *testing.T, db *store.DB) {
		return func(t *testing.T, db *store.DB) {
			if change != "" {
				fdInsertChange(t, db, removal, ActionRemove, change)
			}
			fdInsertExposure(t, db, eaExposure("01JLIVE000000000000000001", state, removal))
		}
	}
	with := func(fs ...func(t *testing.T, db *store.DB)) func(t *testing.T, db *store.DB) {
		return func(t *testing.T, db *store.DB) {
			for _, f := range fs {
				f(t, db)
			}
		}
	}
	edit := func(f func(in *ExposeInput)) ExposeInput {
		in := eaNPMInput(0)
		f(&in)
		return in
	}
	tests := []struct {
		name  string
		setup func(t *testing.T, db *store.DB)
		in    ExposeInput
		code  errcode.Code
		path  string // the field a request.invalid_input names
	}{
		{"an unknown via", with(pending, exposure(StateOpen, "", "")), edit(func(in *ExposeInput) { in.Via, in.HostID = "carrier", "h2" }), errcode.InvalidInput, "/via"},
		{"no hostname", nil, edit(func(in *ExposeInput) { in.Hostname = "" }), errcode.InvalidInput, "/hostname"},
		{"a hostname in capitals", nil, edit(func(in *ExposeInput) { in.Hostname = "Panel.Example.com" }), errcode.InvalidInput, "/hostname"},
		{"a hostname that is a reference", nil, edit(func(in *ExposeInput) { in.Hostname = "${steps.network.output.proxy}.example.com" }), errcode.InvalidInput, "/hostname"},
		{"a tunnel for npm", nil, edit(func(in *ExposeInput) { in.Tunnel = eaTunnel }), errcode.InvalidInput, "/tunnel"},
		{"a tunnel exposure without a tunnel", nil, ExposeInput{Via: ViaTunnel, Hostname: eaName, HostID: eaHost}, errcode.InvalidInput, "/tunnel"},
		{"a tunnel that is not a UUID", nil, ExposeInput{Via: ViaTunnel, Hostname: eaName, HostID: eaHost, Tunnel: "my-tunnel"}, errcode.InvalidInput, "/tunnel"},
		{"a port below 1024", nil, edit(func(in *ExposeInput) { in.Port = 80 }), errcode.InvalidInput, "/port"},
		{"a port above 65535", nil, edit(func(in *ExposeInput) { in.Port = 65536 }), errcode.InvalidInput, "/port"},
		{"another host", with(pending, exposure(StateOpen, "", "")), edit(func(in *ExposeInput) { in.HostID = "h2" }), errcode.PanelWrongHost, ""},
		{"an unknown host", nil, edit(func(in *ExposeInput) { in.HostID = "h9" }), errcode.PanelWrongHost, ""},
		{"a user still to enrol TOTP", pending, eaNPMInput(0), errcode.PanelTOTPIncomplete, ""},
		{"a user still to enrol TOTP and an exposure", with(pending, exposure(StateOpen, "", "")), eaNPMInput(0), errcode.PanelTOTPIncomplete, ""},
		{"an open exposure", exposure(StateOpen, "", ""), eaNPMInput(0), errcode.PanelAlreadyExposed, ""},
		{"a revoked exposure with no removal", exposure(StateRevoked, "", ""), eaNPMInput(0), errcode.PanelAlreadyExposed, ""},
		{"a revoked exposure whose removal failed", exposure(StateRevoked, "01JREMOVE00000000000000001", "failed"), eaNPMInput(0), errcode.PanelAlreadyExposed, ""},
		{"an exposure that needs repair", exposure(StateNeedsRepair, "", ""), eaNPMInput(0), errcode.PanelAlreadyExposed, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env, db := eaEnv(t)
			if tc.setup != nil {
				tc.setup(t, db)
			}
			steps, err := eaSteps(t, env, tc.in)
			e := errcode.From(err)
			if err == nil || e.Code != tc.code {
				t.Fatalf("steps %v, error %v; want code %s", eaIDs(steps), err, tc.code)
			}
			if tc.path != "" && !slices.ContainsFunc(e.Fields, func(f errcode.FieldError) bool { return f.Path == tc.path }) {
				t.Errorf("fields %+v, want one at %s", e.Fields, tc.path)
			}
		})
	}

	t.Run("a gone exposure", func(t *testing.T) {
		env, db := eaEnv(t)
		fdInsertChange(t, db, "01JREMOVE00000000000000001", ActionRemove, "completed")
		fdInsertExposure(t, db, eaExposure("01JGONE0000000000000000001", StateRevoked, "01JREMOVE00000000000000001"))
		if _, err := eaSteps(t, env, eaNPMInput(0)); err != nil {
			t.Errorf("steps beside a gone exposure: %v", err)
		}
	})

	t.Run("the TOTP refusal counts the users", func(t *testing.T) {
		for _, tc := range []struct {
			users []string
			want  string
		}{
			{[]string{"newcomer"}, "and 1 has not"},
			{[]string{"newcomer", "latecomer"}, "and 2 have not"},
		} {
			env, db := eaEnv(t)
			for _, u := range tc.users {
				fdInsertUser(t, db, u, "pending")
			}
			_, err := eaSteps(t, env, eaNPMInput(0))
			if e := errcode.From(err); err == nil || e.Code != errcode.PanelTOTPIncomplete || !strings.HasSuffix(e.Detail, tc.want) {
				t.Errorf("%d pending: error %v, want %s ending %q", len(tc.users), err, errcode.PanelTOTPIncomplete, tc.want)
			}
		}
	})
}

// TestEaNameInUse: a tunnel puts the hostname behind Cloudflare's proxy, so the exposure takes no name of those who
// cannot pass it. Agents that are offline count, since they come back under no other name.
func TestEaNameInUse(t *testing.T) {
	agents := core.UsedName{Name: eaName, User: "the agents of db-1 and web-2", Direct: true, Source: core.ModuleIDCore, Advice: "enroll them again first"}
	offline, elsewhere, fresh, perhaps := agents, agents, agents, agents
	offline.Idle, elsewhere.Name = true, "agents.example.com"
	fresh.User, fresh.Idle, fresh.Advice = core.NewAgents, true, ""
	perhaps.User, perhaps.Advice = core.NewAgents+" and perhaps db-1", "update its agent first"
	derp := core.UsedName{Name: eaName, User: "the DERP server of vps-1", Direct: true, Source: "derp", Advice: core.AdviceNewAddress}
	revoked := derp
	revoked.Idle = true
	const proxied = ", which cannot pass Cloudflare's proxy"
	for _, tc := range []struct {
		name string
		used core.UsedName
		in   ExposeInput
		want string // "" when the exposure can start
	}{
		{"connected agents", agents, eaTunnelInput(0), "the agents of db-1 and web-2" + proxied + "; enroll them again first"},
		{"offline agents", offline, eaTunnelInput(0), "the agents of db-1 and web-2" + proxied + "; enroll them again first"},
		{"agents that dial another name", elsewhere, eaTunnelInput(0), ""},
		{"new agents alone", fresh, eaTunnelInput(0), ""},
		{"new agents, and a connected one that does not say what it dials", perhaps, eaTunnelInput(0),
			perhaps.User + proxied + "; update its agent first"},
		{"a DERP server", derp, eaTunnelInput(0), "the DERP server of vps-1" + proxied},
		{"the DERP server of a revoked host", revoked, eaTunnelInput(0), ""},
		{"agents, and no proxy of Cloudflare", agents, eaNPMInput(0), ""},
	} {
		env, _ := eaEnv(t)
		env.Names = fdNames{Names: []core.UsedName{tc.used}}
		_, err := eaSteps(t, env, tc.in)
		if e := errcode.From(err); tc.want == "" && err != nil ||
			tc.want != "" && (e.Code != errcode.CloudflareRecordLocked || e.Detail != eaName+" is in use by "+tc.want) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
	}
}

// eaExposure is an exposure through NPM with the given id, state and removal change.
func eaExposure(id, state, removal string) exposureRow {
	return exposureRow{
		ID: id, Via: ViaNPM, Hostname: eaName, HostID: eaHost, Subnet: eaSubnet, Gateway: eaGateway, Proxy: eaProxy,
		Port: DefaultPort, ListenerID: "l1", RuleID: RuleID(id), State: state, RemovalChangeID: removal,
		CreatedAt: fdNow, UpdatedAt: fdNow,
	}
}

// TestEaNPMSteps: the public instance is checked first, the bridge network is created and the proxy attached at its
// second address, the listener opens, the certificate and the proxy host follow, and the firewall rule is last.
func TestEaNPMSteps(t *testing.T) {
	for _, tc := range []struct {
		name string
		port int
		want uint16
	}{{"the default port", 0, DefaultPort}, {"an explicit port", 9444, 9444}} {
		t.Run(tc.name, func(t *testing.T) {
			in := eaNPMInput(tc.port)
			steps := eaOK(t, in)
			if want := []string{"public", "network", "attach", "listen", "cert", "proxy", "ports"}; !slices.Equal(eaIDs(steps), want) {
				t.Fatalf("steps %v, want %v", eaIDs(steps), want)
			}
			out := eaOutputs(tc.want)
			resolve := func(i int) json.RawMessage { return eaResolve(t, steps[i].Input, in, out) }

			eaWantStep(t, steps[0], "public", "", "npm.public.check/v1", nil)
			if got := eaStrict[npm.PublicInput](t, resolve(0)); got != (npm.PublicInput{HostID: eaHost}) {
				t.Errorf("public input %+v, want host %s", got, eaHost)
			}
			eaWantStep(t, steps[1], "network", eaHost, "panel.network.create/v1", []string{"public"})
			if got := eaStrict[NetworkCreateInput](t, resolve(1)); got != (NetworkCreateInput{}) {
				t.Errorf("network input %+v, want none", got)
			}
			eaWantStep(t, steps[2], "attach", eaHost, "npm.network.attach/v1", []string{"network"})
			wantAttach := npm.AttachInput{Network: NetworkName, Claimant: Claimant, Address: eaProxy}
			if got := eaStrict[npm.AttachInput](t, resolve(2)); got != wantAttach {
				t.Errorf("attach input %+v, want %+v", got, wantAttach)
			}
			eaWantStep(t, steps[3], "listen", "", "panel.listener.open/v1", []string{"attach"})
			wantListen := ListenerOpenInput{
				Via: ViaNPM, Hostname: eaName, HostID: eaHost, Subnet: eaSubnet, Gateway: eaGateway, Proxy: eaProxy, Port: int(tc.want),
			}
			if got := eaStrict[ListenerOpenInput](t, resolve(3)); got != wantListen {
				t.Errorf("listen input %+v, want %+v", got, wantListen)
			}
			eaWantStep(t, steps[4], "cert", eaHost, "npm.certificate.request/v1", []string{"listen"})
			if got := eaStrict[npm.CertificateInput](t, resolve(4)); !reflect.DeepEqual(got, npm.CertificateInput{Domains: []string{eaName}}) {
				t.Errorf("certificate input %+v, want the hostname", got)
			}
			eaWantStep(t, steps[5], "proxy", eaHost, "npm.proxyhost.add/v1", []string{"cert"})
			wantProxy := npm.ProxyHostInput{
				Domains: []string{eaName}, ForwardScheme: "https", ForwardHost: eaGateway.String(), ForwardPort: int(tc.want),
				CertificateID: 42, SSLForced: true, HSTS: true, Websockets: true,
			}
			if got := eaStrict[npm.ProxyHostInput](t, resolve(5)); !reflect.DeepEqual(got, wantProxy) {
				t.Errorf("proxy input %+v, want %+v", got, wantProxy)
			}
			eaPorts(t, steps[6], in, tc.want, "proxy")
			eaCheckGraph(t, steps, in, tc.want)
		})
	}
}

// TestEaTunnelSteps: the connector is checked first, the proxy is the tunnel's connector, and the tunnel hostname
// routes to the gateway over HTTPS without verifying the internal certificate.
func TestEaTunnelSteps(t *testing.T) {
	for _, tc := range []struct {
		name string
		port int
		want uint16
	}{{"the default port", 0, DefaultPort}, {"an explicit port", 9444, 9444}} {
		t.Run(tc.name, func(t *testing.T) {
			in := eaTunnelInput(tc.port)
			steps := eaOK(t, in)
			if want := []string{"connector", "network", "attach", "listen", "proxy", "ports"}; !slices.Equal(eaIDs(steps), want) {
				t.Fatalf("steps %v, want %v", eaIDs(steps), want)
			}
			out := eaOutputs(tc.want)
			resolve := func(i int) json.RawMessage { return eaResolve(t, steps[i].Input, in, out) }

			eaWantStep(t, steps[0], "connector", eaHost, "panel.connector.check/v1", nil)
			if got := eaStrict[ConnectorCheckInput](t, resolve(0)); got != (ConnectorCheckInput{Tunnel: eaTunnel}) {
				t.Errorf("connector input %+v, want tunnel %s", got, eaTunnel)
			}
			eaWantStep(t, steps[1], "network", eaHost, "panel.network.create/v1", []string{"connector"})
			if got := eaStrict[NetworkCreateInput](t, resolve(1)); got != (NetworkCreateInput{}) {
				t.Errorf("network input %+v, want none", got)
			}
			eaWantStep(t, steps[2], "attach", eaHost, "cloudflare.network.attach/v1", []string{"network"})
			wantAttach := cloudflare.NetworkAttachInput{Tunnel: eaTunnel, Network: NetworkName, Claimant: Claimant, Address: eaProxy}
			if got := eaStrict[cloudflare.NetworkAttachInput](t, resolve(2)); got != wantAttach {
				t.Errorf("attach input %+v, want %+v", got, wantAttach)
			}
			eaWantStep(t, steps[3], "listen", "", "panel.listener.open/v1", []string{"attach"})
			wantListen := ListenerOpenInput{
				Via: ViaTunnel, Hostname: eaName, HostID: eaHost, Tunnel: eaTunnel, Subnet: eaSubnet, Gateway: eaGateway, Proxy: eaProxy, Port: int(tc.want),
			}
			if got := eaStrict[ListenerOpenInput](t, resolve(3)); got != wantListen {
				t.Errorf("listen input %+v, want %+v", got, wantListen)
			}
			eaWantStep(t, steps[4], "proxy", "", "cloudflare.hostname.add/v1", []string{"listen"})
			wantHostname := cloudflare.HostnameAddInput{
				Tunnel: eaTunnel, Hostname: eaName, Service: "https://" + eaGateway.String() + ":" + strconv.Itoa(int(tc.want)), NoTLSVerify: true,
			}
			if got := eaStrict[cloudflare.HostnameAddInput](t, resolve(4)); got != wantHostname {
				t.Errorf("hostname input %+v, want %+v", got, wantHostname)
			}
			eaPorts(t, steps[5], in, tc.want, "proxy")
			eaCheckGraph(t, steps, in, tc.want)
		})
	}
}

// TestEaLabelFitsTheFirewall: the firewall takes a label of at most 64 characters, and a hostname may be longer, so
// the label is cut and the step stays valid.
func TestEaLabelFitsTheFirewall(t *testing.T) {
	long := strings.Join([]string{strings.Repeat("a", 60), strings.Repeat("b", 60), strings.Repeat("c", 60), "example", "com"}, ".")
	for _, via := range []string{ViaNPM, ViaTunnel} {
		t.Run(via, func(t *testing.T) {
			in := eaNPMInput(0)
			if via == ViaTunnel {
				in = eaTunnelInput(0)
			}
			in.Hostname = long
			steps := eaOK(t, in)
			ports := steps[len(steps)-1]
			resolved := eaResolve(t, ports.Input, in, eaOutputs(DefaultPort))
			label := eaStrict[firewall.RulesApplyInput](t, resolved).Label
			if len(label) > 64 || !strings.HasPrefix(label, "panel exposure ") {
				t.Errorf("label %q (%d characters), want at most 64 characters and the prefix %q", label, len(label), "panel exposure ")
			}
			def, ok := eaDef(t, "firewall.rules.apply")
			if !ok {
				t.Fatal("firewall.rules.apply is not declared")
			}
			if err := schema.NewValidator().ValidateInput(def, resolved); err != nil {
				t.Errorf("ports input is invalid for firewall.rules.apply: %v", err)
			}
		})
	}
}

// TestEaOutput: the output is built from the network and listen steps, with the port the listener binds.
func TestEaOutput(t *testing.T) {
	def := exposureAddAction()
	steps := func(port uint16) map[string]json.RawMessage {
		out := map[string]json.RawMessage{}
		for id, v := range eaOutputs(port) {
			out[id] = eaJSON(t, v)
		}
		out["ports"] = json.RawMessage(`{}`)
		return out
	}
	tests := []struct {
		name string
		in   ExposeInput
		port uint16
		want ExposeOutput
	}{
		{"npm on the default port", eaNPMInput(0), DefaultPort, ExposeOutput{
			ExposureID: eaChange, Via: ViaNPM, Hostname: eaName, HostID: eaHost, Subnet: eaSubnet, Gateway: eaGateway, Proxy: eaProxy, Port: DefaultPort,
		}},
		{"a tunnel on another port", eaTunnelInput(9444), 9444, ExposeOutput{
			ExposureID: eaChange, Via: ViaTunnel, Hostname: eaName, HostID: eaHost, Tunnel: eaTunnel, Subnet: eaSubnet, Gateway: eaGateway, Proxy: eaProxy, Port: 9444,
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out, err := def.Handler.Output(context.Background(), core.Env{}, eaJSON(t, tc.in), steps(tc.port))
			if err != nil {
				t.Fatal(err)
			}
			if got := eaStrict[ExposeOutput](t, out); got != tc.want {
				t.Errorf("output %+v, want %+v", got, tc.want)
			}
		})
	}
	in := eaJSON(t, eaNPMInput(0))
	for _, missing := range []string{"network", "listen"} {
		partial := steps(DefaultPort)
		delete(partial, missing)
		if _, err := def.Handler.Output(context.Background(), core.Env{}, in, partial); err == nil || !strings.Contains(err.Error(), missing) {
			t.Errorf("output without the %s step: %v, want an error naming it", missing, err)
		}
	}
}

// rwStatus is the live exposure as panel.exposure.status answers it.
func rwStatus(t *testing.T, r *lsRig) *ExposureView {
	t.Helper()
	raw, err := statusAction().Handler.Read(context.Background(), r.env(core.CallContext{}, ""), lsEmptyInput)
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	return lsDecode[StatusOutput](t, raw).Exposure
}

// rwMigratedTunnel migrates a database to the module's first migration, stores an NPM and a tunnel exposure there, as
// a controller did before the websockets column existed, then runs every migration.
func rwMigratedTunnel(t *testing.T) map[string]bool {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	db, err := store.Open(ctx, filepath.Join(dir, "controller.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	coreSet, err := store.CoreMigrations(store.SideController)
	if err != nil {
		t.Fatal(err)
	}
	first, err := fs.ReadFile(controllerMigrations(), "0001_panel.sql")
	if err != nil {
		t.Fatal(err)
	}
	migrate := func(set fs.FS) {
		t.Helper()
		res, err := store.Migrate(ctx, db, store.MigrateOptions{
			Side: store.SideController, BinaryVersion: "test", BackupRoot: filepath.Join(dir, "backups"), Keep: 5, Now: fdNow,
		}, coreSet, []store.MigrationSet{{Module: ID, FS: set}})
		if err != nil || len(res.Failed) > 0 {
			t.Fatalf("migrate: %v %+v", err, res.Failed)
		}
	}
	migrate(fstest.MapFS{"0001_panel.sql": {Data: first}})
	for _, via := range []string{ViaNPM, ViaTunnel} {
		fdExec(t, db, `INSERT INTO panel_exposures (id, via, hostname, host_id, tunnel, subnet, gateway, proxy, port, listener_id,
			rule_id, state, created_at, updated_at) VALUES (?, ?, ?, 'h1', '', '172.31.255.248/29', '172.31.255.249',
			'172.31.255.250', 9443, 'l1', 'r1', 'revoked', ?, ?)`, via, via, lsName, fdStamp(fdNow), fdStamp(fdNow))
	}
	migrate(controllerMigrations())
	got := map[string]bool{}
	rows, err := db.Read().QueryContext(ctx, `SELECT via, websockets FROM panel_exposures`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var via string
		var ws bool
		if err := rows.Scan(&via, &ws); err != nil {
			t.Fatal(err)
		}
		got[via] = ws
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return got
}

// TestRepairWebSockets: an NPM exposure made before exposures asked for WebSocket upgrades reports websockets false;
// the repair turns them on through npm.proxyhost.websockets on the exposure's host and then records them, after which
// the status reports true; the repair refuses an absent, tunnel or not-open exposure; an exposure opened now, and a
// tunnel exposure after the migration, report true.
func TestRepairWebSockets(t *testing.T) {
	ctx := context.Background()
	empty := json.RawMessage(`{}`)
	repairCall := core.CallContext{ParentChangeID: lsOther, ParentAction: ActionWSRepair, StepID: "record"}

	t.Run("an old NPM exposure is repaired", func(t *testing.T) {
		r := lsNewRig(t)
		r.expose(StateOpen, "", core.ListenerOpen)
		if v := rwStatus(t, r); v == nil || v.Websockets {
			t.Fatalf("status %+v, want an exposure without websockets", v)
		}
		steps, err := websocketsRepairAction().Handler.Steps(ctx, r.env(core.CallContext{}, ""), empty)
		if err != nil {
			t.Fatal(err)
		}
		if len(steps) != 2 {
			t.Fatalf("steps %+v, want proxy then record", steps)
		}
		eaWantStep(t, steps[0], "proxy", lsHost, "npm.proxyhost.websockets/v1", nil)
		if got := eaStrict[npm.ProxyHostWebsocketsInput](t, steps[0].Input); got != (npm.ProxyHostWebsocketsInput{Domain: lsName, Websockets: true}) {
			t.Errorf("proxy input %+v, want the hostname with websockets on", got)
		}
		eaWantStep(t, steps[1], "record", "", ActionWSRecord+"/v1", []string{"proxy"})
		if string(steps[1].Input) != "{}" {
			t.Errorf("record input %s, want {}", steps[1].Input)
		}
		def, ok := eaDef(t, "npm.proxyhost.websockets")
		if !ok || def.Spec.Side != core.SideAgent || def.Spec.Class != core.ClassCompensable || def.Handler.Inverse == nil {
			t.Errorf("npm.proxyhost.websockets declared %v: %+v, want a compensable agent action with an undo", ok, def.Spec)
		}
		if err := schema.NewValidator().ValidateInput(def, steps[0].Input); err != nil {
			t.Errorf("proxy input %s is invalid for npm.proxyhost.websockets: %v", steps[0].Input, err)
		}

		record := websocketsRecordAction()
		if _, err := record.Handler.Apply(ctx, r.env(core.CallContext{}, ""), empty); errcode.From(err).Code != errcode.InvalidInput || !core.IsDefinite(err) {
			t.Errorf("record outside the repair = %v, want a definite request.invalid_input", err)
		}
		if v := rwStatus(t, r); v.Websockets {
			t.Fatal("a refused record set websockets")
		}
		plan, err := record.Handler.Plan(ctx, r.env(repairCall, ""), empty)
		if err != nil || len(plan.Diff) != 2 {
			t.Errorf("record plan %+v (%v), want the flag's line pair", plan, err)
		}
		out, err := record.Handler.Apply(ctx, r.env(repairCall, lsChild), empty)
		if err != nil {
			t.Fatal(err)
		}
		if got := lsDecode[ExposureView](t, out); !got.Websockets || got.ID != lsAdd {
			t.Errorf("record output %+v, want exposure %s with websockets", got, lsAdd)
		}
		if v := rwStatus(t, r); !v.Websockets {
			t.Errorf("status %+v after the record, want websockets", v)
		}
		if err := record.Handler.Verify(ctx, r.env(repairCall, ""), empty, out); err != nil {
			t.Errorf("verify: %v", err)
		}
		plan, err = record.Handler.Plan(ctx, r.env(repairCall, ""), empty)
		if err != nil || len(plan.Diff) != 0 {
			t.Errorf("record plan after the record %+v (%v), want an empty diff", plan, err)
		}
		view, err := websocketsRepairAction().Handler.Output(ctx, r.env(core.CallContext{}, ""), empty, nil)
		if err != nil || !lsDecode[ExposureView](t, view).Websockets {
			t.Errorf("repair output %s (%v), want the exposure with websockets", view, err)
		}
	})

	for _, tc := range []struct {
		name  string
		setup func(r *lsRig)
		code  errcode.Code
	}{
		{"no exposure", func(*lsRig) {}, errcode.PanelNotExposed},
		{"a gone exposure", func(r *lsRig) {
			fdInsertChange(t, r.db, lsRemove, ActionRemove, "completed")
			fdInsertExposure(t, r.db, lsRow(lsAdd, StateRevoked, lsRemove))
		}, errcode.PanelNotExposed},
		{"a tunnel exposure", func(r *lsRig) {
			row := lsRow(lsAdd, StateOpen, "")
			row.Via, row.Tunnel = ViaTunnel, lsTunnel
			fdInsertExposure(t, r.db, row)
		}, errcode.InvalidInput},
		{"a revoked exposure", func(r *lsRig) { r.expose(StateRevoked, "", core.ListenerClosed) }, errcode.InvalidInput},
		{"an exposure that needs repair", func(r *lsRig) { r.expose(StateNeedsRepair, "", core.ListenerClosed) }, errcode.InvalidInput},
	} {
		t.Run("refuses "+tc.name, func(t *testing.T) {
			r := lsNewRig(t)
			tc.setup(r)
			steps, err := websocketsRepairAction().Handler.Steps(ctx, r.env(core.CallContext{}, ""), empty)
			if errcode.From(err).Code != tc.code || !core.IsDefinite(err) || steps != nil {
				t.Errorf("steps %+v, error %v; want a definite %s", steps, err, tc.code)
			}
		})
	}

	t.Run("an exposure opened now passes upgrades", func(t *testing.T) {
		r := lsNewRig(t)
		if _, err := listenerOpenAction().Handler.Apply(ctx, r.env(lsAddCall, lsChild), lsJSON(t, lsOpenInput(ViaNPM))); err != nil {
			t.Fatal(err)
		}
		if v := rwStatus(t, r); v == nil || !v.Websockets {
			t.Errorf("status %+v, want websockets", v)
		}
	})

	t.Run("the migration marks tunnel exposures", func(t *testing.T) {
		if got := rwMigratedTunnel(t); len(got) != 2 || got[ViaNPM] || !got[ViaTunnel] {
			t.Errorf("websockets by way in %v, want npm false and tunnel true", got)
		}
	})
}

// TestRepairWebSocketsUndo: the record journals one local modify of the exposure's recorded flag when it sets it, its
// observation reads the flag, and its undo clears the record again, once; a record that is already set journals nothing.
func TestRepairWebSocketsUndo(t *testing.T) {
	ctx := context.Background()
	empty := json.RawMessage(`{}`)
	repairCall := core.CallContext{ParentChangeID: lsOther, ParentAction: ActionWSRepair, StepID: "record"}
	record := websocketsRecordAction()

	r := lsNewRig(t)
	r.expose(StateOpen, "", core.ListenerOpen)
	if _, err := record.Handler.Apply(ctx, r.env(repairCall, lsChild), empty); err != nil {
		t.Fatal(err)
	}
	effects, _ := r.j.List(ctx)
	if len(effects) != 1 {
		t.Fatalf("journal %+v, want one effect", effects)
	}
	e := effects[0]
	if e.Kind != core.EffectModify || e.Resource != "panel.websockets:"+lsAdd || !e.Local || !e.InverseLocal || e.State != core.EffectMade ||
		string(e.Before.State) != `{"websockets":false}` || e.After == nil || string(e.After.State) != `{"websockets":true}` {
		t.Fatalf("effect %+v, want a made local modify of panel.websockets:%s from false to true", e, lsAdd)
	}
	obs, err := record.Handler.Observe(ctx, r.env(repairCall, lsChild), e)
	if err != nil || obs.Matches != 1 || !obs.Exclusive || obs.Resource != e.Resource || string(obs.Current.State) != `{"websockets":true}` {
		t.Errorf("observation %+v (%v), want the recorded flag on", obs, err)
	}
	for i := range 2 {
		if _, err := record.Handler.Inverse(ctx, r.env(core.CallContext{}, lsChild), e); err != nil {
			t.Fatalf("inverse %d: %v", i+1, err)
		}
		if v := rwStatus(t, r); v == nil || v.Websockets {
			t.Errorf("status %+v after inverse %d, want websockets false", v, i+1)
		}
	}
	obs, err = record.Handler.Observe(ctx, r.env(repairCall, lsChild), e)
	if err != nil || string(obs.Current.State) != `{"websockets":false}` {
		t.Errorf("observation after the undo %+v (%v), want the flag off", obs, err)
	}

	set := lsNewRig(t)
	row := lsRow(lsAdd, StateOpen, "")
	row.Websockets = true
	fdInsertExposure(t, set.db, row)
	if _, err := record.Handler.Apply(ctx, set.env(repairCall, lsChild), empty); err != nil {
		t.Fatal(err)
	}
	if effects, _ := set.j.List(ctx); len(effects) != 0 {
		t.Errorf("a record already set journaled %+v", effects)
	}
}
