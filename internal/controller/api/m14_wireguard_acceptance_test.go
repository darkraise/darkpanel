package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/controller/coreactions"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/core/schema"
	"github.com/darkraise/darkpanel/internal/modules/wireguard"
)

// TestWireGuardRecords shows that whoever may only look at a host does not learn
// from its changes and their audit entries who else is in its networks.
func TestWireGuardRecords(t *testing.T) {
	h := newHarnessWith(t, wireguard.Module())
	viewer := core.Principal{Actor: "user:v", UserID: "v", Access: core.Access{Hosts: map[string]core.Scope{"h1": core.ScopeRead}}}
	record := json.RawMessage(`{"peers":[{"name":"web-2","endpoint":"203.0.113.2:51820"}]}`)
	var changes int
	for _, a := range wireguard.Module().Manifest().Actions {
		if a.Spec.Class == core.ClassRead {
			continue
		}
		changes++
		got := h.srv.changeFor(viewer, core.ChangeView{ID: "c1", HostID: "h1", Action: a.Spec.Name, Version: 1, State: core.StateCompleted, Output: record})
		if string(got.Output) != `"[redacted]"` {
			t.Errorf("a viewer reads the output of %s as %s", a.Spec.Name, got.Output)
		}
		if err := h.audit.Record(t.Context(), core.AuditEntry{Actor: "system:wireguard.sync", HostID: "h1", Action: a.Spec.Name, Version: 1, Phase: "apply", Result: "ok",
			At: testStart, Input: record}); err != nil {
			t.Fatal(err)
		}
	}
	reg, err := core.NewRegistry(coreactions.Module(coreactions.Deps{Audit: h.audit, Modules: []core.Module{wireguard.Module()}}), wireguard.Module())
	if err != nil {
		t.Fatal(err)
	}
	eng, err := lifecycle.New(lifecycle.Config{Side: core.SideController, Registry: reg, Validator: schema.NewValidator(), Journal: &coretest.MemJournal{}, Redact: schema.Redact,
		Base: core.Env{DB: h.db, Sealer: coretest.Sealer{}, Clock: h.clock, Log: slog.New(slog.DiscardHandler)}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(eng.Close)
	entries, err := eng.Read(t.Context(), viewer, core.ActionRef{Name: "core.audit.list", Version: 1}, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(entries), `"input":"[redacted]"`); changes == 0 || n != changes || strings.Contains(string(entries), "web-2") {
		t.Errorf("of %d changes a viewer reads %s", changes, entries)
	}
}

// TestWireGuardRefusesOthers shows that nobody below admin plans, applies or
// reads anything of the module, whether by a session or by an API token.
func TestWireGuardRefusesOthers(t *testing.T) {
	h := newHarnessWith(t, wireguard.Module())
	reached := func(what string) error { return errors.New(what + " reached the dispatcher") }
	h.disp.PlanFunc = func(_ context.Context, _ core.Principal, _ string, a core.ActionRef, _ json.RawMessage, _ core.PlanOptions) (core.PlanView, error) {
		return core.PlanView{}, reached(a.Name)
	}
	h.disp.ApplyFunc = func(_ context.Context, _ core.Principal, _ string, a core.ActionRef, _ string, _ core.ApplyOptions) (core.ChangeView, error) {
		return core.ChangeView{}, reached(a.Name)
	}
	h.disp.ReadFunc = func(_ context.Context, _ core.Principal, _ string, a core.ActionRef, _ json.RawMessage) (json.RawMessage, error) {
		return nil, reached(a.Name)
	}
	const input, planID = `{"input":{}}`, `{"planId":"p1"}`
	tokens := map[core.Scope]string{}
	for _, scope := range []core.Scope{core.ScopeRead, core.ScopeOperate, core.ScopeAdmin} {
		tokens[scope] = h.token(scope)
	}
	asked := 0
	for _, a := range wireguard.Module().Manifest().Actions {
		route := "/api/v1/actions/"
		if a.Spec.Side == core.SideAgent {
			route = "/api/v1/hosts/" + testHostID + "/actions/"
		}
		route += a.Spec.Name + "/v1/"
		requests := map[string]string{route + opRead: input}
		if a.Spec.Class != core.ClassRead {
			requests = map[string]string{route + opPlan: input, route + opApply: planID}
		}
		for path, body := range requests {
			for scope, token := range tokens {
				rec := h.serve(withToken(request("POST", path, body), token))
				if refused := strings.Contains(rec.Body.String(), string(errcode.Forbidden)) && rec.Code == http.StatusForbidden; refused == (scope == core.ScopeAdmin) {
					t.Errorf("a token with the scope %s gets %d from %s: %s", scope, rec.Code, path, rec.Body)
				}
			}
			asked++
		}
		for who, scope := range map[string]core.Scope{"viewer": core.ScopeRead, "operator": core.ScopeOperate} {
			member := core.Principal{Actor: "user:m", UserID: "m", Access: core.Access{Hosts: map[string]core.Scope{testHostID: scope}}}
			if err := authorizeAction(member, a, testHostID); errcode.From(err).Code != errcode.Forbidden {
				t.Errorf("a %s of the host gets %v from %s", who, err, a.Spec.Name)
			}
		}
	}
	if asked < 30 {
		t.Errorf("only %d routes were asked", asked)
	}
}
