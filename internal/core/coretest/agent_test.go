package coretest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

func TestFakeAgent(t *testing.T) {
	ctx := context.Background()
	agent := &FakeAgent{
		PreflightFunc: func(_ context.Context, id string) (core.ModuleStatus, error) {
			return core.ModuleStatus{ID: id, Available: true}, nil
		},
	}
	if st, err := agent.Preflight(ctx, "hostinfo"); err != nil || st.ID != "hostinfo" || !st.Available {
		t.Errorf("Preflight = %+v, %v", st, err)
	}
	if _, err := agent.Hello(ctx); err == nil || !strings.Contains(err.Error(), "Hello is not configured") {
		t.Errorf("unconfigured Hello error = %v", err)
	}
}

func TestFakeAgentChangeOps(t *testing.T) {
	ctx := context.Background()
	agent := &FakeAgent{
		UndoFunc: func(_ context.Context, _ core.Principal, id string, call *core.CallContext) (core.ChangeView, error) {
			return core.ChangeView{ID: id, State: core.StateUndoing, ParentChangeID: call.ParentChangeID}, nil
		},
	}
	var client core.AgentClient = agent
	v, err := client.Undo(ctx, core.Principal{}, "01C", &core.CallContext{ParentChangeID: "01P"})
	if err != nil || v.ID != "01C" || v.State != core.StateUndoing || v.ParentChangeID != "01P" {
		t.Errorf("Undo = %+v, %v", v, err)
	}
	if _, err := client.Lookup(ctx, "01PLAN", true); err == nil || !strings.Contains(err.Error(), "Lookup is not configured") {
		t.Errorf("unconfigured Lookup error = %v", err)
	}
	if err := client.AckPrivate(ctx, "01C", false); err == nil || !strings.Contains(err.Error(), "AckPrivate is not configured") {
		t.Errorf("unconfigured AckPrivate error = %v", err)
	}
}

func TestFakeAgentEnablement(t *testing.T) {
	ctx := context.Background()
	var got []any
	var client core.AgentClient = &FakeAgent{
		SetModuleEnabledFunc: func(_ context.Context, id string, enabled bool) error {
			got = append(got, id, enabled)
			return nil
		},
	}
	if err := client.SetModuleEnabled(ctx, "demo", false); err != nil || len(got) != 2 || got[0] != "demo" || got[1] != false {
		t.Errorf("SetModuleEnabled = %v, the fake saw %v", err, got)
	}
	if err := (&FakeAgent{}).SetModuleEnabled(ctx, "demo", true); err == nil || !strings.Contains(err.Error(), "SetModuleEnabled is not configured") {
		t.Errorf("unconfigured SetModuleEnabled error = %v", err)
	}
}

func TestFakeDispatcher(t *testing.T) {
	ctx := context.Background()
	d := &FakeDispatcher{
		ChangeFunc: func(_ context.Context, _ core.Principal, id string) (core.ChangeView, error) {
			return core.ChangeView{ID: id}, nil
		},
	}
	if c, err := d.Change(ctx, core.Principal{}, "01C"); err != nil || c.ID != "01C" {
		t.Errorf("Change = %+v, %v", c, err)
	}
	if _, err := d.Apply(ctx, core.Principal{}, "", core.ActionRef{}, "", core.ApplyOptions{}); err == nil || !strings.Contains(err.Error(), "Apply is not configured") {
		t.Errorf("unconfigured Apply error = %v", err)
	}
}

func TestFakeDispatcherChangeOps(t *testing.T) {
	ctx := context.Background()
	fake := &FakeDispatcher{
		StepsFunc: func(_ context.Context, _ core.Principal, ch core.ChangeRef) ([]core.StepView, error) {
			return []core.StepView{{ID: "db", ChildChangeID: ch.ID + "-child"}}, nil
		},
	}
	var d core.Dispatcher = fake
	steps, err := d.Steps(ctx, core.Principal{}, core.ChangeRef{ID: "01C"})
	if err != nil || len(steps) != 1 || steps[0].ChildChangeID != "01C-child" {
		t.Errorf("Steps = %+v, %v", steps, err)
	}
	if _, err := d.Undo(ctx, core.Principal{}, core.ChangeRef{ID: "01C"}); err == nil || !strings.Contains(err.Error(), "Undo is not configured") {
		t.Errorf("unconfigured Undo error = %v", err)
	}
	if _, err := d.Release(ctx, core.Principal{}, core.ChangeRef{ID: "01C"}, "gone"); err == nil || !strings.Contains(err.Error(), "Release is not configured") {
		t.Errorf("unconfigured Release error = %v", err)
	}
}

func TestMapHosts(t *testing.T) {
	agent := &FakeAgent{}
	hosts := MapHosts{"H1": agent}
	var dir core.HostDirectory = hosts
	got, err := dir.Agent(context.Background(), "H1")
	if err != nil || got != agent {
		t.Errorf("Agent(H1) = %v, %v", got, err)
	}
	_, err = dir.Agent(context.Background(), "H2")
	var coded *errcode.Error
	if !errors.As(err, &coded) || coded.Code != errcode.NotFound {
		t.Errorf("Agent(H2) error = %v, want %s", err, errcode.NotFound)
	}
}

func TestFakeAgentAvailability(t *testing.T) {
	ctx := context.Background()
	var client core.AgentClient = &FakeAgent{
		AvailabilityFunc: func(_ context.Context, id string) (core.ModuleAvailability, error) {
			return core.ModuleAvailability{Module: id, Available: true}, nil
		},
	}
	if m, err := client.Availability(ctx, "docker"); err != nil || m.Module != "docker" || !m.Available {
		t.Errorf("Availability = %+v, %v", m, err)
	}
	if _, err := (&FakeAgent{}).Availability(ctx, "docker"); err == nil || !strings.Contains(err.Error(), "Availability is not configured") {
		t.Errorf("unconfigured Availability error = %v", err)
	}
}

func TestFakeAgentReveal(t *testing.T) {
	ctx := context.Background()
	var client core.AgentClient = &FakeAgent{
		RevealFunc: func(_ context.Context, _ core.Principal, a core.ActionRef, _ json.RawMessage, internal bool) (json.RawMessage, error) {
			return json.RawMessage(fmt.Sprintf(`{"action":%q,"internal":%t}`, a.Name, internal)), nil
		},
	}
	out, err := client.Reveal(ctx, core.Principal{}, core.ActionRef{Name: "x.key.reveal", Version: 1}, nil, true)
	if err != nil || string(out) != `{"action":"x.key.reveal","internal":true}` {
		t.Errorf("Reveal = %s, %v", out, err)
	}
	if _, err := (&FakeAgent{}).Reveal(ctx, core.Principal{}, core.ActionRef{}, nil, false); err == nil ||
		!strings.Contains(err.Error(), "Reveal is not configured") {
		t.Errorf("unconfigured Reveal error = %v", err)
	}
}

func TestFakeDispatcherReveal(t *testing.T) {
	ctx := context.Background()
	var d core.Dispatcher = &FakeDispatcher{
		RevealFunc: func(_ context.Context, _ core.Principal, hostID string, a core.ActionRef, _ json.RawMessage) (json.RawMessage, error) {
			return json.RawMessage(fmt.Sprintf(`{"host":%q,"action":%q}`, hostID, a.Name)), nil
		},
	}
	out, err := d.Reveal(ctx, core.Principal{}, "h1", core.ActionRef{Name: "x.key.reveal", Version: 1}, nil)
	if err != nil || string(out) != `{"host":"h1","action":"x.key.reveal"}` {
		t.Errorf("Reveal = %s, %v", out, err)
	}
	if _, err := (&FakeDispatcher{}).Reveal(ctx, core.Principal{}, "", core.ActionRef{}, nil); err == nil ||
		!strings.Contains(err.Error(), "Reveal is not configured") {
		t.Errorf("unconfigured Reveal error = %v", err)
	}
}
