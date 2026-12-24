package api

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/backups"
	"github.com/darkraise/darkpanel/internal/modules/databases"
	"github.com/darkraise/darkpanel/internal/modules/docker"
	"github.com/darkraise/darkpanel/internal/modules/stacks"
)

// m12Operate is spec section 0's operate row.
var m12Operate = []string{
	"backups.plan.run",
	"databases.instance.start", "databases.instance.stop", "databases.instance.restart", "databases.instance.update",
	"stacks.stack.fetch", "docker.images.check", "stacks.stack.deploy", "stacks.stack.update", "docker.compose.update",
}

// m12Read are the host reads of these modules (spec section 0: every host
// read is read scope).
var m12Read = []string{
	"backups.repo.list", "backups.plan.list", "backups.run.list", "backups.snapshot.list", "backups.snapshot.ls", "backups.restore.list",
	"databases.instance.list", "databases.instance.get",
	"stacks.stack.list", "stacks.stack.get",
	"docker.images.updates",
}

var m12Docker = []string{"docker.compose.update", "docker.images.check", "docker.images.updates", "docker.project.autoupdate",
	"docker.registry.login", "docker.registry.logout", "docker.registry.list"}

// m12Harness serves the M12 modules over a dispatcher that plans, reads,
// reveals and applies everything it is handed, counting each call.
func m12Harness(t *testing.T) (*harness, *int) {
	t.Helper()
	h := newHarnessWith(t, backups.Module(), databases.Module(backups.PlansOf), stacks.Module(), docker.Module())
	var calls int
	h.disp.PlanFunc = func(context.Context, core.Principal, string, core.ActionRef, json.RawMessage, core.PlanOptions) (core.PlanView, error) {
		calls++
		return core.PlanView{}, nil
	}
	h.disp.ApplyFunc = func(context.Context, core.Principal, string, core.ActionRef, string, core.ApplyOptions) (core.ChangeView, error) {
		calls++
		return core.ChangeView{}, nil
	}
	h.disp.ReadFunc = func(context.Context, core.Principal, string, core.ActionRef, json.RawMessage) (json.RawMessage, error) {
		calls++
		return json.RawMessage(`{}`), nil
	}
	h.disp.RevealFunc = h.disp.ReadFunc
	return h, &calls
}

// m12Actions are the swept actions the API routes: every action of
// backups, databases and stacks and the docker ones M12 adds, internal
// reads left out (they have no route).
func m12Actions(t *testing.T, h *harness) []core.ActionDef {
	t.Helper()
	var out []core.ActionDef
	for _, m := range []core.Module{backups.Module(), databases.Module(backups.PlansOf), stacks.Module(), docker.Module()} {
		id := m.Manifest().ID
		for _, a := range m.Manifest().Actions {
			if id == "docker" && !slices.Contains(m12Docker, a.Spec.Name) {
				continue
			}
			def, ok := h.cfg.Registry.Action(core.ActionRef{Name: a.Spec.Name, Version: a.Spec.Version})
			if !ok {
				t.Fatalf("%s is not in the server's registry", a.Spec.Name)
			}
			if !def.Spec.Internal {
				out = append(out, def)
			}
		}
	}
	return out
}

// m12Route is the route that plans, reads or reveals def.
func m12Route(def core.ActionDef) string {
	op := opPlan
	switch {
	case def.Spec.Reveal:
		op = opReveal
	case def.Spec.Class == core.ClassRead:
		op = opRead
	}
	base := "/api/v1/actions/"
	if def.Spec.Side == core.SideAgent {
		base = "/api/v1/hosts/" + testHostID + "/actions/"
	}
	return base + def.Spec.Name + "/v1/" + op
}

func m12Scope(name string) core.Scope {
	switch {
	case slices.Contains(m12Read, name):
		return core.ScopeRead
	case slices.Contains(m12Operate, name):
		return core.ScopeOperate
	}
	return core.ScopeAdmin
}

func TestM12Roles(t *testing.T) {
	h, calls := m12Harness(t)
	viewer, operator := h.token(core.ScopeRead), h.token(core.ScopeOperate)
	post := func(def core.ActionDef, tok string) *http.Request {
		return withToken(request("POST", m12Route(def), `{"input":{}}`), tok)
	}
	defs := m12Actions(t, h)
	for _, def := range defs {
		name, need := def.Spec.Name, m12Scope(def.Spec.Name)
		if def.Spec.Class != core.ClassRead && need == core.ScopeRead {
			t.Errorf("%s changes something but is listed as a read", name)
		}
		if need != core.ScopeRead {
			before := *calls
			wantProblem(t, name+" by a viewer", h.serve(post(def, viewer)), http.StatusForbidden, errcode.Forbidden)
			if *calls != before {
				t.Errorf("%s by a viewer reached the dispatcher", name)
			}
		}
		if need == core.ScopeAdmin {
			before := *calls
			wantProblem(t, name+" by an operator", h.serve(post(def, operator)), http.StatusForbidden, errcode.Forbidden)
			if *calls != before {
				t.Errorf("%s by an operator reached the dispatcher", name)
			}
		}
	}
	for _, name := range append(slices.Clone(m12Operate), m12Read...) {
		i := slices.IndexFunc(defs, func(d core.ActionDef) bool { return d.Spec.Name == name })
		if i < 0 {
			t.Errorf("%s has no API route", name)
			continue
		}
		before := *calls
		if rec := h.serve(post(defs[i], operator)); rec.Code != http.StatusOK {
			t.Errorf("%s by an operator: %d %s", name, rec.Code, rec.Body)
		} else if *calls != before+1 {
			t.Errorf("%s by an operator did not reach the dispatcher", name)
		}
	}
	for _, name := range m12Read {
		i := slices.IndexFunc(defs, func(d core.ActionDef) bool { return d.Spec.Name == name })
		if i < 0 {
			continue
		}
		if rec := h.serve(post(defs[i], viewer)); rec.Code != http.StatusOK {
			t.Errorf("%s by a viewer: %d %s", name, rec.Code, rec.Body)
		}
	}
	// The internal reads have no route at all.
	admin := h.token(core.ScopeAdmin)
	for _, name := range []string{"backups.destination.probe", "backups.repo.secret", "backups.repo.check"} {
		def, ok := h.cfg.Registry.Action(core.ActionRef{Name: name, Version: 1})
		if !ok {
			t.Errorf("%s is not registered", name)
			continue
		}
		for _, op := range []string{opRead, opPlan} {
			path := "/api/v1/actions/" + name + "/v1/" + op
			if def.Spec.Side == core.SideAgent {
				path = "/api/v1/hosts/" + testHostID + "/actions/" + name + "/v1/" + op
			}
			wantProblem(t, name+" "+op+" by an admin", h.serve(withToken(request("POST", path, `{"input":{}}`), admin)),
				http.StatusNotFound, errcode.ActionUnknown)
		}
	}
}

// m12StepUp is spec section 0's step-up list under the registered names
// (databases.user.password.reset, stacks.stack.secrets.set and
// stacks.stack.key.rotate are databases.user.reset-password,
// stacks.stack.set-secrets and stacks.stack.rotate-key), plus the
// Contracts' backups.repo.adopt.
var m12StepUp = []string{
	"backups.repo.reveal", "backups.restore.inplace",
	"databases.user.create", "databases.user.reset-password", "databases.superuser.reveal",
	"stacks.stack.set-secrets", "stacks.stack.rotate-key", "stacks.stack.trust",
	"backups.repo.adopt", "docker.registry.login",
}

// m12UndoStepUp are the actions whose undo needs step-up.
var m12UndoStepUp = []string{"databases.instance.create", "stacks.stack.untrust"}

func TestM12StepUp(t *testing.T) {
	h, calls := m12Harness(t)
	defs := m12Actions(t, h)
	byName := map[string]core.ActionDef{}
	for _, d := range defs {
		byName[d.Spec.Name] = d
	}
	for _, d := range defs {
		if d.Spec.StepUp && !slices.Contains(m12StepUp, d.Spec.Name) {
			t.Errorf("%s requires step-up but is not on the spec's list", d.Spec.Name)
		}
		if d.Spec.UndoStepUp != slices.Contains(m12UndoStepUp, d.Spec.Name) {
			t.Errorf("%s UndoStepUp = %v, against the spec's list", d.Spec.Name, d.Spec.UndoStepUp)
		}
	}
	session, csrf := h.login()
	tok := h.token(core.ScopeAdmin)
	bySession := func(def core.ActionDef) *http.Request {
		return withSession(request("POST", m12Route(def), `{"input":{}}`), session, csrf)
	}

	for _, name := range m12StepUp {
		def, ok := byName[name]
		if !ok {
			t.Errorf("%s has no API route", name)
			continue
		}
		wantProblem(t, name+" before step-up", h.serve(bySession(def)), http.StatusForbidden, errcode.StepUpRequired)
		wantProblem(t, name+" with a token", h.serve(withToken(request("POST", m12Route(def), `{"input":{}}`), tok)),
			http.StatusForbidden, errcode.StepUpUnavailable)
	}
	if *calls != 0 {
		t.Fatalf("the dispatcher ran %d times outside the window, want 0", *calls)
	}

	h.stepUp(session, csrf)
	for _, name := range m12StepUp {
		if def, ok := byName[name]; ok {
			if rec := h.serve(bySession(def)); rec.Code != http.StatusOK {
				t.Errorf("%s inside the window: %d %s", name, rec.Code, rec.Body)
			}
		}
	}
	if *calls != len(m12StepUp) {
		t.Errorf("the dispatcher ran %d times inside the window, want %d", *calls, len(m12StepUp))
	}
	h.clock.Advance(15*time.Minute + time.Second)
	for _, name := range m12StepUp {
		if def, ok := byName[name]; ok {
			wantProblem(t, name+" after the window", h.serve(bySession(def)), http.StatusForbidden, errcode.StepUpRequired)
		}
	}
	t.Run("undo", m12UndoNeedsStepUp)
}

// m12UndoNeedsStepUp: the undo of each m12UndoStepUp action, and of one that
// needs step-up itself, is refused outside the window and to a token, while the
// undo of a plain action is not.
func m12UndoNeedsStepUp(t *testing.T) {
	h, _ := m12Harness(t)
	changes := map[string]string{"cinst": m12UndoStepUp[0], "cuntrust": m12UndoStepUp[1], "clogin": "docker.registry.login", "cstart": "databases.instance.start"}
	h.disp.ChangeFunc = func(_ context.Context, _ core.Principal, id string) (core.ChangeView, error) {
		name, ok := changes[id]
		if !ok {
			return core.ChangeView{}, errcode.New(errcode.NotFound, "no change "+id)
		}
		def, _ := h.cfg.Registry.Action(core.ActionRef{Name: name, Version: 1})
		return core.ChangeView{ID: id, HostID: testHostID, Action: name, Version: 1, Class: def.Spec.Class,
			State: core.StateCompleted, Actor: "user:u1", CreatedAt: changeTime, UpdatedAt: changeTime}, nil
	}
	var undos int
	h.disp.UndoFunc = func(ctx context.Context, p core.Principal, ch core.ChangeRef) (core.ChangeView, error) {
		undos++
		v, err := h.disp.ChangeFunc(ctx, p, ch.ID)
		v.State = core.StateUndoing
		return v, err
	}
	session, csrf := h.login()
	tok := h.token(core.ScopeAdmin)
	undo := func(id string) *http.Request { return request("POST", "/api/v1/changes/"+id+"/undo", "") }

	if rec := h.serve(withSession(undo("cstart"), session, csrf)); rec.Code != http.StatusOK && rec.Code != http.StatusAccepted {
		t.Errorf("undo of an instance start before step-up: %d %s", rec.Code, rec.Body)
	}
	for _, id := range []string{"cinst", "cuntrust", "clogin"} {
		wantProblem(t, "undo of "+changes[id]+" before step-up", h.serve(withSession(undo(id), session, csrf)),
			http.StatusForbidden, errcode.StepUpRequired)
		wantProblem(t, "undo of "+changes[id]+" with a token", h.serve(withToken(undo(id), tok)),
			http.StatusForbidden, errcode.StepUpUnavailable)
	}
	if undos != 1 {
		t.Fatalf("the dispatcher's Undo ran %d times, want 1 (the start's)", undos)
	}
	h.stepUp(session, csrf)
	for _, id := range []string{"cinst", "cuntrust", "clogin"} {
		if rec := h.serve(withSession(undo(id), session, csrf)); rec.Code != http.StatusOK && rec.Code != http.StatusAccepted {
			t.Errorf("undo of %s inside the window: %d %s", changes[id], rec.Code, rec.Body)
		}
	}
	if undos != 4 {
		t.Errorf("the dispatcher's Undo ran %d times, want 4", undos)
	}
}

// TestRegistryRecords: whose sign-in a registry has is for admins. Below admin
// neither a change that signs in or out nor its effects say it.
func TestRegistryRecords(t *testing.T) {
	h, _ := m12Harness(t)
	const user = "acme-bot"
	h.disp.ChangeFunc = func(_ context.Context, _ core.Principal, id string) (core.ChangeView, error) {
		def, ok := h.cfg.Registry.Action(core.ActionRef{Name: id, Version: 1})
		if !ok {
			return core.ChangeView{}, errcode.New(errcode.NotFound, "no change "+id)
		}
		return core.ChangeView{ID: id, HostID: testHostID, Action: id, Version: 1, Class: def.Spec.Class, State: core.StateCompleted, Actor: "user:u1",
			CreatedAt: changeTime, UpdatedAt: changeTime, Output: json.RawMessage(`{"registry":"ghcr.io","user":"` + user + `"}`)}, nil
	}
	doc := core.StateDoc{State: json.RawMessage(`{"registry":"ghcr.io","user":"` + user + `","tag":"t"}`)}
	h.disp.EffectsFunc = func(_ context.Context, _ core.Principal, ch core.ChangeRef) ([]core.EffectView, error) {
		return []core.EffectView{{ChangeID: ch.ID, Seq: 1, Kind: core.EffectModify, Resource: "docker.registry:ghcr.io", State: core.EffectMade, Before: doc, After: &doc, Post: &doc}}, nil
	}
	for _, scope := range []core.Scope{core.ScopeRead, core.ScopeOperate, core.ScopeAdmin} {
		tok := h.token(scope)
		for _, action := range []string{"docker.registry.login", "docker.registry.logout"} {
			for _, path := range []string{"/api/v1/changes/" + action, "/api/v1/changes/" + action + "/effects"} {
				rec := h.serve(withToken(request("GET", path, ""), tok))
				body := rec.Body.String()
				if rec.Code != http.StatusOK {
					t.Errorf("%s with %s: %d %s", path, scope, rec.Code, body)
				}
				if shown := strings.Contains(body, user); shown != (scope == core.ScopeAdmin) || strings.Contains(body, `"[redacted]"`) == shown {
					t.Errorf("%s with %s answers %s", path, scope, body)
				}
			}
		}
	}
}
