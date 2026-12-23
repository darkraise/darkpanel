package dispatch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

var (
	refDrvReveal      = core.ActionRef{Name: "drv.key.reveal", Version: 1}
	refDrvInternal    = core.ActionRef{Name: "drv.cert.get", Version: 1}
	refDrvRead        = core.ActionRef{Name: "drv.item.get", Version: 1}
	refDrvCtlReveal   = core.ActionRef{Name: "drv.ctl.reveal", Version: 1}
	refDrvCtlInternal = core.ActionRef{Name: "drv.ctl.get", Version: 1}
)

type drvIn struct {
	Name string `json:"name"`
}

type drvOut struct {
	Secret string `json:"secret" secret:"true"`
}

func drvValue(_ context.Context, env core.Env, in drvIn) (core.Revealed[drvOut], error) {
	return core.Revealed[drvOut]{Identity: "drv secret " + in.Name, Value: drvOut{Secret: "s-" + in.Name + "-" + env.Principal.Actor}}, nil
}

// drvModule has a reveal action and an Internal read on each side, and a
// plain agent read.
type drvModule struct{}

func (drvModule) Manifest() core.Manifest {
	return core.Manifest{ID: "drv", Version: 1, DefaultEnabled: true, Actions: []core.ActionDef{
		core.DefineReveal(core.ActionSpec{Name: refDrvReveal.Name, Version: 1, Side: core.SideAgent, MinScope: core.ScopeAdmin}, drvValue),
		core.DefineInternalRead(core.ActionSpec{Name: refDrvInternal.Name, Version: 1, Side: core.SideAgent}, drvValue),
		core.DefineRead(core.ActionSpec{Name: refDrvRead.Name, Version: 1, Side: core.SideAgent}, echo{}),
		core.DefineReveal(core.ActionSpec{Name: refDrvCtlReveal.Name, Version: 1, Side: core.SideController, MinScope: core.ScopeAdmin},
			drvValue),
		core.DefineInternalRead(core.ActionSpec{Name: refDrvCtlInternal.Name, Version: 1, Side: core.SideController}, drvValue),
	}}
}

// drvAgent records the reveals h1's agent receives and reports the actions
// in unavailable as unavailable, with their reasons.
type drvAgent struct {
	mu          sync.Mutex
	calls       []string // "<action> internal=<bool> as <actor> <input>"
	unavailable map[string]string
}

func (a *drvAgent) recorded() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.calls)
}

func (a *drvAgent) availability(_ context.Context, moduleID string) (core.ModuleAvailability, error) {
	m := core.ModuleAvailability{Module: moduleID, Available: true}
	for _, name := range []string{refDrvReveal.Name, refDrvInternal.Name, refDrvRead.Name} {
		reason := a.unavailable[name]
		m.Actions = append(m.Actions, core.ActionAvailability{Name: name, Available: reason == "", Reason: reason})
	}
	return m, nil
}

// drvDispatcher is a dispatcher of a controller at version over a harness
// serving drvModule. Its h1 agent is the harness's runtime reporting
// agentVersion in Hello ("" keeps the runtime's) and the actions in
// unavailable as unavailable. The controller engine journals to the
// returned journal, and every dispatcher ingest is recorded.
func drvDispatcher(t *testing.T, version, agentVersion string, unavailable map[string]string) (*harness, *Dispatcher, *drvAgent, *coretest.MemJournal, *ingestCalls) {
	t.Helper()
	h := newHarnessWith(t, drvModule{})
	a := &drvAgent{unavailable: unavailable}
	h.clients.Add(testHost, &coretest.FakeAgent{
		HelloFunc: func(ctx context.Context) (core.AgentHello, error) {
			hello, err := h.rt.Hello(ctx)
			if agentVersion != "" {
				hello.BinaryVersion = agentVersion
			}
			return hello, err
		},
		ReadFunc:         h.rt.Read,
		AvailabilityFunc: a.availability,
		RevealFunc: func(ctx context.Context, p core.Principal, ref core.ActionRef, input json.RawMessage, internal bool) (json.RawMessage, error) {
			a.mu.Lock()
			a.calls = append(a.calls, fmt.Sprintf("%s internal=%t as %s %s", ref.Name, internal, p.Actor, input))
			a.mu.Unlock()
			return h.rt.Reveal(ctx, p, ref, input, internal)
		},
	})
	journal := &coretest.MemJournal{}
	cfg := h.config(journal)
	cfg.Version = version
	ingests := &ingestCalls{}
	cfg.Ingest = ingests
	d, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return h, d, a, journal, ingests
}

func TestDispatcherReveal(t *testing.T) {
	ctx := context.Background()
	h, d, a, journal, ingests := drvDispatcher(t, "", "", nil)
	in := json.RawMessage(`{"name":"a"}`)
	out, err := d.Reveal(ctx, alice, testHost, refDrvReveal, in)
	if err != nil || string(out) != `{"secret":"s-a-user:alice"}` {
		t.Fatalf("agent reveal = %s, %v; want the value unredacted", out, err)
	}
	if want := []string{`drv.key.reveal internal=false as user:alice {"name":"a"}`}; !slices.Equal(a.recorded(), want) {
		t.Errorf("the agent got %q, want %q", a.recorded(), want)
	}
	out, err = d.Reveal(ctx, alice, "", refDrvCtlReveal, in)
	if err != nil || string(out) != `{"secret":"s-a-user:alice"}` {
		t.Fatalf("controller reveal = %s, %v; want the value unredacted", out, err)
	}
	if e := journal.Entries(); len(e) != 1 || e[0].Phase != "reveal" || e[0].Action != refDrvCtlReveal.Name || e[0].Actor != alice.Actor {
		t.Errorf("controller journal %+v, want one reveal entry of %s", e, refDrvCtlReveal.Name)
	}
	for _, tc := range []struct {
		name, host string
		ref        core.ActionRef
	}{
		{"agent internal read", testHost, refDrvInternal},
		{"controller internal read", "", refDrvCtlInternal},
		{"plain read", testHost, refDrvRead},
		{"agent reveal without a host", "", refDrvReveal},
		{"controller reveal with a host", testHost, refDrvCtlReveal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := d.Reveal(ctx, alice, tc.host, tc.ref, in)
			_ = wantCode(t, err, errcode.ActionUnknown)
		})
	}
	if len(a.recorded()) != 1 || len(ingests.hosts) != 0 {
		t.Errorf("agent reveals %q, ingests %q; want the first reveal only and no ingest", a.recorded(), ingests.hosts)
	}
	if n := h.count("SELECT count(*) FROM core_plan_index") + h.count("SELECT count(*) FROM core_change_index"); n != 0 {
		t.Errorf("%d index rows after the reveals, want none", n)
	}
	if _, err := h.db.Writer().Exec("UPDATE core_module_state SET enabled = 0 WHERE module_id = 'drv'"); err != nil {
		t.Fatal(err)
	}
	_, err = d.Reveal(ctx, alice, testHost, refDrvReveal, in)
	_ = wantCode(t, err, errcode.ModuleUnavailable)
}

func TestDispatcherRevealRefusals(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name, version, agentVersion string
		unavailable                 map[string]string
		code                        errcode.Code
		detail                      string
	}{
		{"agent outside the support window", "1.3.0", "1.1.0", nil, errcode.HostVersionUnsupported, "outside the support window"},
		{"action unavailable", "", "", map[string]string{refDrvReveal.Name: "the vault is sealed"}, errcode.ModuleUnavailable,
			"the vault is sealed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, d, a, _, _ := drvDispatcher(t, tc.version, tc.agentVersion, tc.unavailable)
			_, err := d.Reveal(ctx, alice, testHost, refDrvReveal, json.RawMessage(`{"name":"a"}`))
			if e := wantCode(t, err, tc.code); !strings.Contains(e.Detail, tc.detail) {
				t.Errorf("detail %q, want %q", e.Detail, tc.detail)
			}
			if len(a.recorded()) != 0 {
				t.Errorf("a refused reveal reached the agent: %q", a.recorded())
			}
		})
	}
}

// The dispatcher logs when an agent's availability cannot be had, so this
// is where a revealed value could leak into its log; an agent's error must
// come back as the agent wrote it, never wrapped with the input or a value.
func TestDispatcherRevealKeepsTheValueOutOfLogsAndErrors(t *testing.T) {
	ctx := context.Background()
	h, d, _, _, _ := drvDispatcher(t, "", "", nil)
	var logs bytes.Buffer
	d.cfg.Log = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	refused := errors.New("drv: the vault refused")
	h.clients.Add(testHost, &coretest.FakeAgent{
		HelloFunc: h.rt.Hello,
		AvailabilityFunc: func(context.Context, string) (core.ModuleAvailability, error) {
			return core.ModuleAvailability{}, errors.New("drv: availability is down")
		},
		RevealFunc: func(ctx context.Context, p core.Principal, ref core.ActionRef, input json.RawMessage, internal bool) (json.RawMessage, error) {
			if string(input) == `{"name":"fail"}` {
				return nil, refused
			}
			return h.rt.Reveal(ctx, p, ref, input, internal)
		},
	})
	out, err := d.Reveal(ctx, alice, testHost, refDrvReveal, json.RawMessage(`{"name":"a"}`))
	if err != nil || string(out) != `{"secret":"s-a-user:alice"}` {
		t.Fatalf("agent reveal = %s, %v; want the value unredacted", out, err)
	}
	_, err = d.Reveal(ctx, alice, testHost, refDrvReveal, json.RawMessage(`{"name":"fail"}`))
	if !errors.Is(err, refused) || err.Error() != refused.Error() {
		t.Errorf("err = %v, want the agent's error unchanged", err)
	}
	if !strings.Contains(logs.String(), "availability unknown") {
		t.Fatalf("the availability warning was not logged: %q", logs.String())
	}
	if strings.Contains(logs.String(), "s-a-") {
		t.Errorf("the revealed value reached the log: %q", logs.String())
	}
}

// relayed is a module whose reveal on a host answers what relay makes of it.
type relayed struct {
	relay func(ctx context.Context, env core.Env, hostID string, input, answer json.RawMessage) (json.RawMessage, error)
}

func (m relayed) Manifest() core.Manifest {
	return core.Manifest{ID: "relayed", Version: 1, DefaultEnabled: true, Actions: []core.ActionDef{
		core.DefineReveal(core.ActionSpec{Name: "relayed.key.reveal", Version: 1, Side: core.SideAgent, MinScope: core.ScopeAdmin, Relay: m.relay}, drvValue),
	}}
}

// What a host reveals passes its module on the controller, which can rewrite or
// refuse it. A host that refuses the reveal is not second-guessed.
func TestRelayOfAReveal(t *testing.T) {
	ref := core.ActionRef{Name: "relayed.key.reveal", Version: 1}
	var seen []string
	var refuse error
	h := newHarnessWith(t, relayed{func(_ context.Context, env core.Env, hostID string, input, answer json.RawMessage) (json.RawMessage, error) {
		seen = append(seen, fmt.Sprintf("%s for %s asked %s got %s", hostID, env.Principal.Actor, input, answer))
		if env.DB == nil || env.HostID != "" {
			t.Errorf("Relay ran with database %v on host %q, want the controller's", env.DB, env.HostID)
		}
		return json.RawMessage(`{"secret":"checked"}`), refuse
	}})
	d, err := New(h.config(&coretest.MemAudit{}))
	if err != nil {
		t.Fatal(err)
	}
	reveal := func() (json.RawMessage, error) {
		return d.Reveal(context.Background(), alice, testHost, ref, json.RawMessage(`{"name":"a"}`))
	}
	if out, err := reveal(); err != nil || string(out) != `{"secret":"checked"}` {
		t.Errorf("Reveal = %s, %v; want what the module made of it", out, err)
	}
	if want := []string{`h1 for user:alice asked {"name":"a"} got {"secret":"s-a-user:alice"}`}; !slices.Equal(seen, want) {
		t.Errorf("Relay saw %q, want %q", seen, want)
	}
	refuse = errcode.New(errcode.Unavailable, "not shown")
	if out, err := reveal(); !errors.Is(err, refuse) {
		t.Errorf("Reveal = %s, %v; want the module's refusal", out, err)
	}
	seen = nil
	h.clients.Add(testHost, &coretest.FakeAgent{HelloFunc: h.rt.Hello,
		RevealFunc: func(context.Context, core.Principal, core.ActionRef, json.RawMessage, bool) (json.RawMessage, error) {
			return nil, errcode.New(errcode.NotFound, "no key a")
		}})
	_, err = reveal()
	if _ = wantCode(t, err, errcode.NotFound); len(seen) != 0 {
		t.Errorf("Relay saw %q of a refused reveal", seen)
	}
}

func TestDispatcherReadInternal(t *testing.T) {
	ctx := context.Background()
	_, d, a, journal, _ := drvDispatcher(t, "", "", nil)
	sys := core.Principal{Actor: "system:listen.cert", Scope: core.ScopeAdmin}
	in := json.RawMessage(`{"name":"c"}`)
	out, err := d.ReadInternal(ctx, sys, testHost, refDrvInternal, in)
	if err != nil || string(out) != `{"secret":"s-c-system:listen.cert"}` {
		t.Fatalf("agent internal read = %s, %v", out, err)
	}
	if want := []string{`drv.cert.get internal=true as system:listen.cert {"name":"c"}`}; !slices.Equal(a.recorded(), want) {
		t.Errorf("the agent got %q, want %q", a.recorded(), want)
	}
	out, err = d.ReadInternal(ctx, sys, "", refDrvCtlInternal, in)
	if err != nil || string(out) != `{"secret":"s-c-system:listen.cert"}` {
		t.Fatalf("controller internal read = %s, %v", out, err)
	}
	if e := journal.Entries(); len(e) != 1 || e[0].Phase != "reveal" || e[0].Action != refDrvCtlInternal.Name || e[0].Actor != sys.Actor {
		t.Errorf("controller journal %+v, want one reveal entry of %s", e, refDrvCtlInternal.Name)
	}
	for _, ref := range []core.ActionRef{refDrvReveal, refDrvRead} {
		_, err := d.ReadInternal(ctx, sys, testHost, ref, in)
		_ = wantCode(t, err, errcode.ActionUnknown)
	}
	if len(a.recorded()) != 1 {
		t.Errorf("the agent got %q, want only the internal read", a.recorded())
	}
}

var refTkoIssue = core.ActionRef{Name: "tko.key.issue", Version: 1}

type tkoOut struct {
	Key string `json:"key" secret:"true"`
}

type tkoIssue struct{}

func (tkoIssue) Plan(_ context.Context, _ core.Env, in drvIn) (core.PlanOutcome, error) {
	return core.PlanOutcome{Diff: []core.DiffLine{{Op: "+", Text: in.Name}}, StateHash: "tko"}, nil
}

func (tkoIssue) Apply(_ context.Context, _ core.Env, in drvIn) (tkoOut, error) {
	return tkoOut{Key: "k-" + in.Name}, nil
}

func (tkoIssue) Verify(context.Context, core.Env, drvIn, tkoOut) error { return nil }

// tkoModule has one controller-side LongRunning action with a secret
// output, which the controller engine keeps for its one take.
type tkoModule struct{}

func (tkoModule) Manifest() core.Manifest {
	return core.Manifest{ID: "tko", Version: 1, DefaultEnabled: true, Actions: []core.ActionDef{
		core.DefineMutating(core.ActionSpec{
			Name: refTkoIssue.Name, Version: 1, Class: core.ClassCompensable, Side: core.SideController,
			CompensatedBy: refTkoIssue.Name, LongRunning: true,
		}, tkoIssue{}),
	}}
}

func TestTakeOutputOwnerHost(t *testing.T) {
	ctx := context.Background()
	h := newHarnessWith(t, tkoModule{})
	type take struct {
		p  core.Principal
		id string
	}
	var mu sync.Mutex
	var takes []take
	gone := errcode.New(errcode.ChangeNotFound, "no output to take for change 01TAKEN")
	h.clients.Add(testHost, &coretest.FakeAgent{
		HelloFunc: h.rt.Hello,
		TakeOutputFunc: func(_ context.Context, p core.Principal, id string) (json.RawMessage, error) {
			mu.Lock()
			defer mu.Unlock()
			takes = append(takes, take{p, id})
			if id == "01TAKEN" {
				return nil, gone
			}
			return json.RawMessage(`{"password":"pw-1"}`), nil
		},
	})
	d, err := New(h.config(&coretest.MemAudit{}))
	if err != nil {
		t.Fatal(err)
	}
	index := func(changeID, hostID string) {
		t.Helper()
		if _, err := h.db.Writer().Exec(`INSERT INTO core_change_index (change_id, host_id, action, version, created_at)
			VALUES (?, ?, 'kv.item.set', 1, '2026-10-17T12:00:00.000000000Z')`, changeID, hostID); err != nil {
			t.Fatal(err)
		}
	}

	pl := h.plan(d, "", refTkoIssue, `{"name":"n"}`)
	v, err := d.Apply(ctx, alice, "", refTkoIssue, pl.PlanID, core.ApplyOptions{})
	if err != nil || v.State != core.StateApplying {
		t.Fatalf("Apply = %+v, %v; want the applying change", v, err)
	}
	for deadline := time.Now().Add(10 * time.Second); v.State != core.StateCompleted; {
		if time.Now().After(deadline) {
			t.Fatalf("change %s is %s, want completed", v.ID, v.State)
		}
		time.Sleep(time.Millisecond)
		if v, err = d.Change(ctx, alice, v.ID); err != nil {
			t.Fatal(err)
		}
	}
	if string(v.Output) != `{"key":"[redacted]"}` {
		t.Errorf("recorded output %s, want the key redacted", v.Output)
	}
	if out, err := d.TakeOutput(ctx, alice, v.Ref()); err != nil || string(out) != `{"key":"k-n"}` {
		t.Errorf("take of a controller change = %s, %v", out, err)
	}
	if len(takes) != 0 {
		t.Errorf("a take the controller engine served asked an agent: %+v", takes)
	}

	index("01AGENT", testHost)
	if out, err := d.TakeOutput(ctx, alice, core.ChangeRef{ID: "01AGENT", HostID: testHost, Action: refSet}); err != nil || string(out) != `{"password":"pw-1"}` {
		t.Errorf("take of an agent change = %s, %v", out, err)
	}
	if want := []take{{alice, "01AGENT"}}; !reflect.DeepEqual(takes, want) {
		t.Errorf("the agent got %+v, want %+v", takes, want)
	}

	index("01TAKEN", testHost)
	if _, err := d.TakeOutput(ctx, alice, core.ChangeRef{ID: "01TAKEN", HostID: testHost, Action: refSet}); !errors.Is(err, gone) {
		t.Errorf("an agent's change.not_found came back as %v", err)
	}

	if _, err := h.db.Writer().Exec(
		"INSERT INTO core_hosts (id, name, is_local, created_at) VALUES ('h9', 'away', 0, '2026-10-17T00:00:00Z')"); err != nil {
		t.Fatal(err)
	}
	index("01AWAY", "h9")
	_, err = d.TakeOutput(ctx, alice, core.ChangeRef{ID: "01AWAY", HostID: "h9", Action: refSet})
	_ = wantCode(t, err, errcode.HostOffline)
	if len(takes) != 2 {
		t.Errorf("takes = %+v, want the two on %s", takes, testHost)
	}
}
