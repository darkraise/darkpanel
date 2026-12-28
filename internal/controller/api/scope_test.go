package api

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/controller/coreactions"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/install"
	"github.com/darkraise/darkpanel/internal/modules"
	"github.com/darkraise/darkpanel/internal/registry"
)

func TestDefaultScope(t *testing.T) {
	const unknownClass, unknownSide = core.Class("bogus"), core.Side("bogus")
	want := map[core.Class]map[core.Side]core.Scope{
		core.ClassRead: {
			core.SideAgent: core.ScopeRead, core.SideController: core.ScopeRead, unknownSide: core.ScopeRead,
		},
		core.ClassRevertible: {
			core.SideAgent: core.ScopeOperate, core.SideController: core.ScopeAdmin, unknownSide: core.ScopeAdmin,
		},
		core.ClassCompensable: {
			core.SideAgent: core.ScopeOperate, core.SideController: core.ScopeAdmin, unknownSide: core.ScopeAdmin,
		},
		core.ClassIrreversible: {
			core.SideAgent: core.ScopeOperate, core.SideController: core.ScopeAdmin, unknownSide: core.ScopeAdmin,
		},
		unknownClass: {
			core.SideAgent: core.ScopeAdmin, core.SideController: core.ScopeAdmin, unknownSide: core.ScopeAdmin,
		},
	}
	// The needs each principal scope satisfies, written out rather than
	// derived, so the test does not share the code's ordering.
	satisfies := map[core.Scope]map[core.Scope]bool{
		core.ScopeRead:    {core.ScopeRead: true},
		core.ScopeOperate: {core.ScopeRead: true, core.ScopeOperate: true},
		core.ScopeAdmin:   {core.ScopeRead: true, core.ScopeOperate: true, core.ScopeAdmin: true},
		"":                {},
		"superuser":       {},
	}
	for class, sides := range want {
		for side, need := range sides {
			if got := core.DefaultScope(class, side); got != need {
				t.Errorf("RequiredScope(%s, %s) = %s, want %s", class, side, got, need)
			}
			for scope, ok := range satisfies {
				err := authorize(core.Principal{Actor: "token:t1", Scope: scope}, core.DefaultScope(class, side))
				if ok[need] != (err == nil) {
					t.Errorf("scope %q, class %s, side %s: authorize = %v, want allowed %v", scope, class, side, err, ok[need])
				}
				var e *errcode.Error
				if err != nil && (!errors.As(err, &e) || e.Code != errcode.Forbidden || e.Detail != "this request needs the "+string(need)+" scope") {
					t.Errorf("scope %q, need %s: error = %v, want auth.forbidden naming the scope", scope, need, err)
				}
			}
		}
	}
}

// mscComposite is the handler of msc.stack.deploy; no test runs it.
type mscComposite struct{}

func (mscComposite) Steps(context.Context, core.Env, demoInput) ([]core.Step, error) { return nil, nil }

func (mscComposite) Output(context.Context, core.Env, demoInput, map[string]json.RawMessage) (demoOutput, error) {
	return demoOutput{}, nil
}

// mscModule raises two agent actions to admin with MinScope, the second an
// AdminRecord one, and leaves a third at its default scope.
type mscModule struct{}

func (mscModule) Manifest() core.Manifest {
	h := demoHandler[demoInput, demoOutput]{}
	return core.Manifest{ID: "msc", Version: 1, Actions: []core.ActionDef{
		core.DefineRead(core.ActionSpec{Name: "msc.secret.list", Version: 1, Side: core.SideAgent, MinScope: core.ScopeAdmin}, h),
		core.DefineMutating(core.ActionSpec{Name: "msc.key.rotate", Version: 1, Class: core.ClassCompensable, Side: core.SideAgent,
			ForwardOnly: true, Converges: true, MinScope: core.ScopeAdmin, AdminRecord: true}, h),
		core.DefineMutating(core.ActionSpec{Name: "msc.item.add", Version: 1, Class: core.ClassCompensable, Side: core.SideAgent,
			ForwardOnly: true, Converges: true}, h),
		core.DefineComposite(core.ActionSpec{Name: "msc.stack.deploy", Version: 1, Unwind: core.UnwindReverse}, mscComposite{}),
		core.DefineRevertible(core.ActionSpec{Name: "msc.route.set", Version: 1, Side: core.SideAgent, LockKeys: []string{"msc"},
			RepairedBy: "msc.route.repair"}, h),
		core.DefineMutating(core.ActionSpec{Name: "msc.route.repair", Version: 1, Class: core.ClassIrreversible,
			Side: core.SideAgent, LockKeys: []string{"msc"}, MinScope: core.ScopeAdmin}, h),
	}}
}

// mscReached records the dispatcher calls that passed authorization.
func mscReached(h *harness) *[]string {
	var reached []string
	h.disp.ReadFunc = func(_ context.Context, _ core.Principal, _ string, a core.ActionRef, _ json.RawMessage) (json.RawMessage, error) {
		reached = append(reached, "read "+a.Name)
		return json.RawMessage(`{}`), nil
	}
	h.disp.PlanFunc = func(_ context.Context, _ core.Principal, hostID string, a core.ActionRef, _ json.RawMessage, _ core.PlanOptions) (core.PlanView, error) {
		reached = append(reached, "plan "+a.Name)
		return core.PlanView{PlanID: "p1", HostID: hostID, Action: a.Name, Version: a.Version}, nil
	}
	return &reached
}

func TestMinScopeOnActionRoutes(t *testing.T) {
	h := newHarnessWith(t, mscModule{})
	reached := mscReached(h)
	operate, admin := h.token(core.ScopeOperate), h.token(core.ScopeAdmin)
	const host = "/api/v1/hosts/h1/actions/"
	body := `{"input":{"name":"x"}}`
	for _, tc := range []struct {
		path, token string
		need        core.Scope // "" when the call is authorized
	}{
		{host + "msc.secret.list/v1/read", operate, core.ScopeAdmin},
		{host + "msc.secret.list/v1/read", admin, ""},
		{host + "msc.key.rotate/v1/plan", operate, core.ScopeAdmin},
		{host + "msc.key.rotate/v1/plan", admin, ""},
		{host + "msc.item.add/v1/plan", operate, ""},
		{"/api/v1/actions/msc.stack.deploy/v1/plan", operate, core.ScopeAdmin},
		{"/api/v1/actions/msc.stack.deploy/v1/plan", admin, ""},
	} {
		rec := h.serve(withToken(request("POST", tc.path, body), tc.token))
		if tc.need == "" {
			if rec.Code != 200 {
				t.Errorf("%s: %d %s, want it dispatched", tc.path, rec.Code, rec.Body)
			}
			continue
		}
		p := decodeProblem(t, rec, 403, errcode.Forbidden)
		if p.Detail != "this request needs the "+string(tc.need)+" scope" {
			t.Errorf("%s: detail %q, want it to name %s", tc.path, p.Detail, tc.need)
		}
	}
	want := []string{"read msc.secret.list", "plan msc.key.rotate", "plan msc.item.add", "plan msc.stack.deploy"}
	if !slices.Equal(*reached, want) {
		t.Errorf("the dispatcher saw %v, want %v", *reached, want)
	}
}

func TestMinScopeOnChanges(t *testing.T) {
	h := newHarnessWith(t, mscModule{})
	changes := map[string]core.ChangeView{
		"c-raised": {ID: "c-raised", HostID: "h1", Action: "msc.key.rotate", Version: 1, Class: core.ClassCompensable,
			State: core.StateCompleted},
		"c-gone": {ID: "c-gone", HostID: "h1", Action: "gone.thing.set", Version: 1, Class: core.ClassCompensable,
			State: core.StateCompleted},
	}
	var reached []string
	h.disp.ChangeFunc = func(_ context.Context, _ core.Principal, id string) (core.ChangeView, error) {
		return changes[id], nil
	}
	answer := func(op string) func(context.Context, core.Principal, core.ChangeRef) (core.ChangeView, error) {
		return func(_ context.Context, _ core.Principal, ch core.ChangeRef) (core.ChangeView, error) {
			reached = append(reached, op+" "+ch.ID)
			return changes[ch.ID], nil
		}
	}
	h.disp.ConfirmFunc, h.disp.RevertFunc, h.disp.UndoFunc = answer("confirm"), answer("revert"), answer("undo")
	operate, admin := h.token(core.ScopeOperate), h.token(core.ScopeAdmin)
	changes["c-plain"] = core.ChangeView{ID: "c-plain", HostID: "h1", Action: "msc.item.add", Version: 1, Class: core.ClassCompensable,
		State: core.StateCompleted}
	for id, want := range map[string]bool{"c-raised": true, "c-gone": true, "c-plain": false} {
		rec := h.serve(withToken(request("GET", "/api/v1/changes/"+id, ""), operate))
		if got := strings.Contains(rec.Body.String(), `"needsAdmin":true`); rec.Code != 200 || got != want {
			t.Errorf("change %s: %d, needsAdmin %v, want %v: %s", id, rec.Code, got, want, rec.Body)
		}
	}
	for _, op := range []string{"confirm", "revert", "undo"} {
		rec := h.serve(withToken(request("POST", "/api/v1/changes/c-raised/"+op, ""), operate))
		if p := decodeProblem(t, rec, 403, errcode.Forbidden); p.Detail != "this request needs the admin scope" {
			t.Errorf("%s by operate: detail %q", op, p.Detail)
		}
		if rec := h.serve(withToken(request("POST", "/api/v1/changes/c-raised/"+op, ""), admin)); rec.Code != 200 {
			t.Errorf("%s by admin: %d %s", op, rec.Code, rec.Body)
		}
		if p := decodeProblem(t, h.serve(withToken(request("POST", "/api/v1/changes/c-gone/"+op, ""), operate)), 403, errcode.Forbidden); p.Detail != "this request needs the admin scope" {
			t.Errorf("%s of an unregistered action by operate: detail %q", op, p.Detail)
		}
		if rec := h.serve(withToken(request("POST", "/api/v1/changes/c-gone/"+op, ""), admin)); rec.Code != 200 {
			t.Errorf("%s of an unregistered action by admin: %d %s", op, rec.Code, rec.Body)
		}
	}
	want := []string{"confirm c-raised", "confirm c-gone", "revert c-raised", "revert c-gone", "undo c-raised", "undo c-gone"}
	if !slices.Equal(reached, want) {
		t.Errorf("the dispatcher saw %v, want %v", reached, want)
	}
}

// TestAdminRecord: below admin on a change's host, what an AdminRecord
// action recorded is hidden, and so is what an action the registry no longer
// has recorded; that the change ran, and how it ended, is not.
func TestAdminRecord(t *testing.T) {
	h := newHarnessWith(t, mscModule{})
	member := core.Principal{Actor: "user:m", UserID: "m",
		Access: core.Access{Hosts: map[string]core.Scope{"h1": core.ScopeAdmin, "h2": core.ScopeOperate}}}
	record := json.RawMessage(`{"place":"here"}`)
	for _, tc := range []struct {
		action, host string
		shown        bool
	}{
		{"msc.key.rotate", "h1", true},
		{"msc.key.rotate", "h2", false},
		{"msc.item.add", "h2", true},
		{"gone.thing.set", "h1", true},
		{"gone.thing.set", "h2", false},
	} {
		want := `"[redacted]"`
		if tc.shown {
			want = string(record)
		}
		v := core.ChangeView{ID: "c1", HostID: tc.host, Action: tc.action, Version: 1, State: core.StateFailed,
			Object: "here", Output: record, Override: record, Error: &core.ChangeError{Code: "core.internal", Message: "why"}}
		got := h.srv.changeFor(member, v)
		if string(got.Output) != want || string(got.Override) != want {
			t.Errorf("%s on %s: output %s, override %s; want %s", tc.action, tc.host, got.Output, got.Override, want)
		}
		if (got.Object != "") != tc.shown {
			t.Errorf("%s on %s: the name of its object is shown: %t, want %t", tc.action, tc.host, got.Object != "", tc.shown)
		}
		if got.State != core.StateFailed || got.Error == nil || got.Error.Message != "why" {
			t.Errorf("%s on %s: %+v lost its state or its error", tc.action, tc.host, got)
		}
		v.Output, v.Override = nil, nil
		if got := h.srv.changeFor(member, v); string(got.Output) != "null" || string(got.Override) != "null" {
			t.Errorf("%s on %s without a record: output %s, override %s; want null", tc.action, tc.host, got.Output, got.Override)
		}
	}

	doc := func() *core.StateDoc { return &core.StateDoc{State: record, Version: record} }
	effects := []core.EffectView{
		{Seq: 1, Resource: "msc.key:k1", State: core.EffectUnresolved, Before: *doc(), After: doc(), Post: doc(), UndoTo: doc(), Current: doc()},
		{Seq: 2, Resource: "msc.key:k2", State: core.EffectIntended, Before: *doc()},
	}
	hideStates(effects)
	b, err := json.Marshal(effects)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "here") || strings.Count(string(b), `"[redacted]"`) != 6 {
		t.Errorf("hidden effects %s: want the six states hidden and no other", b)
	}
	if effects[0].Resource != "msc.key:k1" || effects[0].State != core.EffectUnresolved || effects[1].After != nil {
		t.Errorf("hidden effects %s lost what they did to which resource, or gained a state", b)
	}
}

// TestAdminErrorDetail: below admin on a change's host, an error whose code
// keeps its detail for admins says only what happened.
func TestAdminErrorDetail(t *testing.T) {
	h := newHarnessWith(t, mscModule{})
	member := core.Principal{Actor: "user:m", UserID: "m",
		Access: core.Access{Hosts: map[string]core.Scope{"h1": core.ScopeAdmin, "h2": core.ScopeOperate}}}
	const words = `ERROR:  database "payroll" is being accessed by other users`
	engine, repair := string(errcode.DatabasesEngineRefused), string(errcode.NeedsRepair)
	rights := string(errcode.BackupsSuperuserNeeded)
	for _, tc := range []struct{ host, code, cause, want string }{
		{"h1", engine, "", words},
		{"h2", engine, "", errcode.DatabasesEngineRefused.Title()},
		{"h1", rights, "", words},
		{"h2", rights, "", errcode.BackupsSuperuserNeeded.Title()},
		{"h1", repair, engine, words},
		{"h2", repair, engine, errcode.DatabasesEngineRefused.Title()},
		{"h2", string(errcode.Unavailable), "", words},
		{"h2", repair, string(errcode.Unavailable), words},
	} {
		v := core.ChangeView{ID: "c1", HostID: tc.host, Action: "msc.item.add", Version: 1, State: core.StateFailed,
			Error: &core.ChangeError{Code: tc.code, Message: words, Cause: tc.cause}}
		got := h.srv.changeFor(member, v).Error
		if got == nil || got.Code != tc.code || got.Cause != tc.cause || got.Message != tc.want {
			t.Errorf("%s (%s) on %s shows %+v, want the message %q", tc.code, tc.cause, tc.host, got, tc.want)
		}
		if v.Error.Message != words {
			t.Errorf("showing the change to a member changed it: %+v", v.Error)
		}
	}
	for host, want := range map[string]string{"h1": "it was put back; its log: password=x", "h2": "it was put back; its log: " + errcode.DockerContainerLog.Title()} {
		v := core.ChangeView{ID: "c1", HostID: host, Action: "msc.item.add", Version: 1, State: core.StateFailed,
			Error: &core.ChangeError{Code: string(errcode.Unavailable), Message: "it was put back; its log: " + errcode.AdminsOnly + "password=x"}}
		if got := h.srv.changeFor(member, v).Error.Message; got != want {
			t.Errorf("a kept log on %s reads %q, want %q", host, got, want)
		}
	}
}

// TestMinScopeOnRepair: repairing a change plans its RepairedBy action, so
// the repair needs that action's raised scope too.
func TestMinScopeOnRepair(t *testing.T) {
	h := newHarnessWith(t, mscModule{})
	h.disp.ChangeFunc = func(_ context.Context, _ core.Principal, id string) (core.ChangeView, error) {
		return core.ChangeView{ID: id, HostID: "h1", Action: "msc.route.set", Version: 1, Class: core.ClassRevertible,
			State: core.StateNeedsRepair}, nil
	}
	var reached []string
	h.disp.RepairFunc = func(_ context.Context, _ core.Principal, ch core.ChangeRef, _ core.RepairRequest) (core.RepairResult, error) {
		reached = append(reached, "repair "+ch.ID)
		return core.RepairResult{Plan: &core.PlanView{PlanID: "p1", HostID: "h1", Action: "msc.route.repair", Version: 1}}, nil
	}
	operate, admin := h.token(core.ScopeOperate), h.token(core.ScopeAdmin)
	rec := h.serve(withToken(request("POST", "/api/v1/changes/c1/repair", `{}`), operate))
	if p := decodeProblem(t, rec, 403, errcode.Forbidden); p.Detail != "this request needs the admin scope" {
		t.Errorf("repair by operate: detail %q", p.Detail)
	}
	if rec := h.serve(withToken(request("POST", "/api/v1/changes/c1/repair", `{}`), admin)); rec.Code != 200 {
		t.Errorf("repair by admin: %d %s", rec.Code, rec.Body)
	}
	if !slices.Equal(reached, []string{"repair c1"}) {
		t.Errorf("the dispatcher saw %v, want only the admin's repair", reached)
	}
}

func TestAuthorizeInputHosts(t *testing.T) {
	def := core.ActionDef{Spec: core.ActionSpec{Name: "demo.probe", HostData: core.HostDataInput,
		HostPointers: []string{"/hostId", "/agents"}}}
	member := core.Principal{Actor: "user:m", Access: core.Access{Hosts: map[string]core.Scope{"h-in": core.ScopeRead}}}
	fleet := core.Principal{Actor: "user:a", Scope: core.ScopeRead, Access: core.Access{Fleet: true, All: core.ScopeRead}}
	cases := []struct {
		name  string
		p     core.Principal
		input string
		want  errcode.Code
	}{
		{"named host, /agents left out", member, `{"hostId": "h-in"}`, ""},
		{"named hosts", member, `{"hostId": "h-in", "agents": ["h-in"]}`, ""},
		{"outside host", member, `{"hostId": "h-out"}`, errcode.NotFound},
		{"outside host in an array", member, `{"hostId": "h-in", "agents": ["h-in", "h-out"]}`, errcode.NotFound},
		{"not a string", member, `{"hostId": 7}`, errcode.NotFound},
		{"not a string in an array", member, `{"hostId": "h-in", "agents": [7]}`, errcode.NotFound},
		{"null", member, `{"hostId": "h-in", "agents": null}`, errcode.NotFound},
		{"fleet, not a string", fleet, `{"hostId": 7}`, ""},
		{"fleet, outside host", fleet, `{"hostId": "h-out"}`, ""},
	}
	for _, c := range cases {
		err := authorizeInputHosts(c.p, def, json.RawMessage(c.input))
		if got := errcode.From(err).Code; err != nil && got != c.want || err == nil && c.want != "" {
			t.Errorf("%s: %v, want code %q", c.name, err, c.want)
		}
	}
}

// TestOwnTokenActions: a principal without fleet access runs the token
// actions of C7 v1 only from a user's session; fleet principals keep the
// admin rule.
func TestOwnTokenActions(t *testing.T) {
	def := func(name string, version int) core.ActionDef {
		return core.ActionDef{Spec: core.ActionSpec{Name: name, Version: version, Class: core.ClassCompensable, Side: core.SideController}}
	}
	member := core.Access{Hosts: map[string]core.Scope{"h1": core.ScopeRead}}
	session := core.Principal{Actor: "user:u1", UserID: "u1", Access: member}
	token := core.Principal{Actor: "token:t1", UserID: "u1", TokenID: "t1", Access: member}
	userless := core.Principal{Actor: "system:x", Access: member}
	adminRead := core.Principal{Actor: "token:t2", UserID: "u2", TokenID: "t2", Access: core.Access{Fleet: true, All: core.ScopeRead}}
	adminSession := core.Principal{Actor: "user:u2", UserID: "u2", Scope: core.ScopeAdmin}
	cases := []struct {
		name string
		p    core.Principal
		def  core.ActionDef
		ok   bool
	}{
		{"member session creates", session, def("core.token.create", 1), true},
		{"member session revokes", session, def("core.token.revoke", 1), true},
		{"member token creates", token, def("core.token.create", 1), false},
		{"member token revokes", token, def("core.token.revoke", 1), false},
		{"no user", userless, def("core.token.create", 1), false},
		{"another version", session, def("core.token.create", 2), false},
		{"another action", session, def("core.user.set-role", 1), false},
		{"admin read token", adminRead, def("core.token.create", 1), false},
		{"admin session", adminSession, def("core.token.create", 1), true},
		{"admin without a user", core.Principal{Actor: "local:root@h1", Scope: core.ScopeAdmin}, def("core.token.create", 1), true},
	}
	for _, c := range cases {
		err := authorizeController(c.p, c.def)
		if c.ok && err != nil {
			t.Errorf("%s: %v; want it allowed", c.name, err)
		}
		if !c.ok && errcode.From(err).Code != errcode.Forbidden {
			t.Errorf("%s: %v; want auth.forbidden", c.name, err)
		}
	}
}

// TestMemberWithoutHosts: a member without a host is refused every read of
// hosts, and told what is missing, not that it needs the whole fleet, which
// only a fleet read does.
func TestMemberWithoutHosts(t *testing.T) {
	p := core.Principal{Actor: "user:m", UserID: "m"}
	for data, want := range map[core.HostData]string{
		core.HostDataNone:     "you have access to no host yet; an admin can give it",
		core.HostDataInput:    "you have access to no host yet; an admin can give it",
		core.HostDataFiltered: "you have access to no host yet; an admin can give it",
		core.HostDataFleet:    "this request needs access to the whole fleet",
	} {
		err := authorizeController(p, core.ActionDef{Spec: core.ActionSpec{Name: "demo.item.list", Version: 1,
			Class: core.ClassRead, Side: core.SideController, HostData: data}})
		if e := errcode.From(err); err == nil || e.Code != errcode.Forbidden || e.Detail != want {
			t.Errorf("%s read: %v, want auth.forbidden %q", data, err, want)
		}
	}
}

// TestAnyHostScope: an AnyHostScope read needs its MinScope on one host,
// where any other MinScope read needs it on every host.
func TestAnyHostScope(t *testing.T) {
	def := func(anyHost bool) core.ActionDef {
		return core.ActionDef{Spec: core.ActionSpec{Name: "demo.item.names", Version: 1, Class: core.ClassRead,
			Side: core.SideController, MinScope: core.ScopeAdmin, HostData: core.HostDataNone, AnyHostScope: anyHost}}
	}
	oneHost := core.Principal{Actor: "user:m", UserID: "m",
		Access: core.Access{Hosts: map[string]core.Scope{"h1": core.ScopeAdmin, "h2": core.ScopeRead}}}
	capped := core.Principal{Actor: "user:c", UserID: "c",
		Access: core.Access{Hosts: map[string]core.Scope{"h1": core.ScopeAdmin}, Ceil: map[string]core.Scope{"h1": core.ScopeRead}}}
	viewer := core.Principal{Actor: "user:v", UserID: "v", Access: core.Access{Fleet: true, All: core.ScopeRead}}
	operator := core.Principal{Actor: "user:o", UserID: "o", Access: core.Access{Hosts: map[string]core.Scope{"h1": core.ScopeOperate}}}
	cases := []struct {
		name    string
		p       core.Principal
		anyHost bool
		ok      bool
	}{
		{"admin of one host", oneHost, true, true},
		{"admin of one host, every-host read", oneHost, false, false},
		{"admin capped to read", capped, true, false},
		{"fleet viewer", viewer, true, false},
		{"operator", operator, true, false},
		{"admin", core.Principal{Actor: "user:a", UserID: "a", Scope: core.ScopeAdmin}, true, true},
	}
	for _, c := range cases {
		err := authorizeController(c.p, def(c.anyHost))
		if c.ok && err != nil {
			t.Errorf("%s: %v; want it allowed", c.name, err)
		}
		if !c.ok && errcode.From(err).Code != errcode.Forbidden {
			t.Errorf("%s: %v; want auth.forbidden", c.name, err)
		}
	}
}

// TestOwnReadActionsDeclareNoMinScope: authorizeController returns for an
// own read before its MinScope guard, so an own read that raised its scope
// would be served to any user's read token.
func TestOwnReadActionsDeclareNoMinScope(t *testing.T) {
	reg, err := registry.BuildWith(coreactions.Module(coreactions.Deps{
		Modules: modules.All(), Extra: registry.CoreActions(nil, ""), OwnedPaths: install.CoreOwnedPaths()}), nil)
	if err != nil {
		t.Fatal(err)
	}
	for ref := range ownReadActions {
		def, ok := reg.Action(ref)
		if !ok {
			t.Errorf("%s v%d: not registered", ref.Name, ref.Version)
			continue
		}
		if def.Spec.Class != core.ClassRead {
			t.Errorf("%s v%d: class %s; an own read must be a read", ref.Name, ref.Version, def.Spec.Class)
		}
		if def.Spec.MinScope != "" {
			t.Errorf("%s v%d: MinScope %s; an own read must declare none", ref.Name, ref.Version, def.Spec.MinScope)
		}
	}
}

// rfrModule has a refreshing read for operators and a plain read.
type rfrModule struct{}

func (rfrModule) Manifest() core.Manifest {
	h := demoHandler[demoInput, demoOutput]{}
	return core.Manifest{ID: "rfr", Version: 1, Actions: []core.ActionDef{
		core.DefineRead(core.ActionSpec{Name: "rfr.cache.fetch", Version: 1, Side: core.SideAgent, MinScope: core.ScopeOperate,
			Refreshes: true, ApplyTimeout: 5 * time.Minute}, h),
		core.DefineRead(core.ActionSpec{Name: "rfr.cache.get", Version: 1, Side: core.SideAgent}, h),
	}}
}

// TestRefreshingReadRoute: a viewer cannot run a refreshing read; an
// operator's answer may be written until its ApplyTimeout and a margin
// have passed, beyond the listener's write timeout; a plain read keeps the
// listener's.
func TestRefreshingReadRoute(t *testing.T) {
	h := newHarnessWith(t, rfrModule{})
	reached := mscReached(h)
	const host = "/api/v1/hosts/h1/actions/"
	body := `{"input":{"name":"x"}}`
	p := decodeProblem(t, h.serve(withToken(request("POST", host+"rfr.cache.fetch/v1/read", body), h.token(core.ScopeRead))),
		403, errcode.Forbidden)
	if p.Detail != "this request needs the operate scope" {
		t.Errorf("viewer refused with %q, want it to name operate", p.Detail)
	}
	operate := h.token(core.ScopeOperate)
	rec := newSSERecorder()
	h.srv.Handler().ServeHTTP(rec, withToken(request("POST", host+"rfr.cache.fetch/v1/read", body), operate))
	if rec.status != 200 || len(rec.deadlines) != 1 || rec.deadlines[0] <= 5*time.Minute || rec.deadlines[0] > 5*time.Minute+answerWriteMargin {
		t.Errorf("refreshing read: status %d, write deadlines %v; want 200 and one about 5 min ahead", rec.status, rec.deadlines)
	}
	plain := newSSERecorder()
	h.srv.Handler().ServeHTTP(plain, withToken(request("POST", host+"rfr.cache.get/v1/read", body), operate))
	if plain.status != 200 || len(plain.deadlines) != 0 {
		t.Errorf("plain read: status %d, write deadlines %v; want 200 and none", plain.status, plain.deadlines)
	}
	if want := []string{"read rfr.cache.fetch", "read rfr.cache.get"}; !slices.Equal(*reached, want) {
		t.Errorf("the dispatcher saw %v, want %v", *reached, want)
	}
}

// A principal limited to some hosts sees its own composite past its
// controller steps, while every step on a host still needs a host it sees.
func TestOwnCompositeControllerSteps(t *testing.T) {
	h := newHarness(t)
	h1Only := core.Access{Hosts: map[string]core.Scope{"h1": core.ScopeAdmin}}
	owner := core.Principal{Actor: "user:u1", UserID: "u1", Access: h1Only}
	other := core.Principal{Actor: "user:u2", UserID: "u2", Access: h1Only}
	steps := map[string][]core.StepView{
		"c1": {{ID: "secret", Host: ""}, {ID: "attach", Host: "h1"}, {ID: "store", Host: ""}},
		"c2": {{ID: "secret", Host: ""}, {ID: "attach", Host: "h2"}},
		"c3": {{ID: "secret", Host: ""}},
	}
	h.disp.StepsFunc = func(_ context.Context, _ core.Principal, ch core.ChangeRef) ([]core.StepView, error) {
		return steps[ch.ID], nil
	}
	view := func(id string) core.ChangeView {
		return core.ChangeView{ID: id, Action: "demo.item.add", Version: 1, Class: core.ClassComposite, Actor: "user:u1",
			State: core.StateCompleted}
	}
	ctx := context.Background()
	for _, c := range []struct {
		id   string
		p    core.Principal
		want bool
	}{
		{"c1", owner, true},
		{"c1", other, false},
		{"c2", owner, false},
		{"c3", owner, false},
	} {
		if got := h.srv.changeVisible(ctx, c.p, view(c.id)); got != c.want {
			t.Errorf("%s seen by %s: %v, want %v", c.id, c.p.Actor, got, c.want)
		}
	}
}
