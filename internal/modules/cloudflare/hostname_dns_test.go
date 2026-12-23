package cloudflare

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/modules/cloudflare/fake"
)

// The tests in this file see the host names of tunnels beside the DNS records
// of their domain.

// planHostname plans a change of a tunnel host name, for the composite parent
// unless that is "".
func (r *dnsRig) planHostname(action, input, parent string) (core.PlanView, error) {
	var opts core.PlanOptions
	if parent != "" {
		opts.Call = &core.CallContext{ParentChangeID: "01HPARENT", ParentAction: parent, StepID: "hostname"}
	}
	return r.eng.Plan(context.Background(), acAdmin, core.ActionRef{Name: "cloudflare.hostname." + action, Version: 1}, json.RawMessage(input), opts)
}

func (r *dnsRig) mustPlanHostname(action, input string) core.PlanView {
	r.Helper()
	pv, err := r.planHostname(action, input, "")
	if err != nil {
		r.Fatalf("plan %s %s: %v", action, input, err)
	}
	return pv
}

// addHostname adds a tunnel host name, which has to complete.
func (r *dnsRig) addHostname(input string) core.ChangeView {
	r.Helper()
	cv, err := r.apply(r.mustPlanHostname("add", input))
	if err != nil || cv.State != core.StateCompleted {
		r.Fatalf("add %s: %s", input, dnsOutcome(cv, err))
	}
	return cv
}

// TestHANameInUse: a tunnel host name takes its name out of the wildcard that
// answers it, so nobody may need that answer.
func TestHANameInUse(t *testing.T) {
	const (
		loss    = "cloudflare.record_locked: agents.example.com is in use by the agent of vps-1, and this change would take its address away; "
		proxied = "cloudflare.record_locked: agents.example.com is in use by the agent of vps-1, which cannot pass Cloudflare's proxy; "
		panel   = `cloudflare.record_locked: panel.example.com is in use by the panel, and this change would take its address away; managed on the page "Panel exposure" (/hosts/01J/panel)`
		large   = "cloudflare.record_locked: agents.example.com is in use by the agent of vps-1, and example.com holds 5001 records, too many to see what this change would do to it"
		away    = "agents.example.com is in use by the agent of vps-1, now offline. An agent comes back only when this name leads to this controller."
		unsaid  = "vps-1 and db-1 do not say which address they dial; if it is this name they go offline, so update their agents first"
	)
	exposure, container := "panel.exposure.add", "cloudflare.expose.container"
	idle := dnsAgents
	idle.Idle = true
	below := dnsAgents
	below.Name = "a.app.example.com"
	silent := core.UsedNames{Silent: []string{"vps-1", "db-1"}}
	wildcard := fake.Record{Type: "A", Name: "*.example.com", Content: "203.0.113.10"}
	filled := make([]fake.Record, 5001)
	for i := range filled {
		filled[i] = fake.Record{Type: "A", Name: fmt.Sprintf("h%04d.example.com", i), Content: "203.0.113.10"}
	}
	for name, tc := range map[string]struct {
		used     core.UsedNames
		records  []fake.Record
		hostname string
		parents  []string // who asks: nobody else, or a composite
		want     string   // the refusal, or "" and
		line     string   // what the plan says besides
	}{
		"only a wildcard answers it":           {dnsInUse(dnsAgents), []fake.Record{wildcard}, "agents.example.com", []string{"", container, exposure}, loss + dnsAgents.Advice, ""},
		"nothing answers it here":              {dnsInUse(dnsAgents), nil, "agents.example.com", []string{"", container, exposure}, proxied + dnsAgents.Advice, ""},
		"it hides a name below it":             {dnsInUse(below), []fake.Record{wildcard}, "app.example.com", []string{"", container}, strings.Replace(loss, "agents.", "a.app.", 1) + dnsAgents.Advice, ""},
		"the panel's name":                     {dnsInUse(dnsPanel), []fake.Record{wildcard}, "panel.example.com", []string{"", container}, panel, ""},
		"the panel's name, for the panel":      {dnsInUse(dnsPanel), []fake.Record{wildcard}, "panel.example.com", []string{exposure}, "", ""},
		"nobody reaches it now":                {dnsInUse(idle), []fake.Record{wildcard}, "agents.example.com", []string{"", container}, "", away},
		"another name":                         {dnsInUse(dnsAgents, dnsPanel), []fake.Record{wildcard}, "app.example.com", []string{""}, "", ""},
		"in a large domain":                    {dnsInUse(dnsAgents), filled, "agents.example.com", []string{""}, large, ""},
		"in a large domain, nobody reaches it": {dnsInUse(idle), filled, "agents.example.com", []string{""}, "", away},
		"another name in a large domain":       {dnsInUse(dnsAgents, below), filled, "app.example.com", []string{""}, "", ""},
		"hosts that do not say what they dial": {silent, []fake.Record{wildcard}, "app.example.com", []string{"", container}, "", unsaid},
		"they are not answered here now":       {silent, nil, "app.example.com", []string{""}, "", ""},
		"a record of a large domain that was not read": {dnsInUse(), append(slices.Clone(filled), fake.Record{Type: "TXT", Name: "zz.example.com", Content: `"x"`}), "zz.example.com", []string{""},
			"request.invalid_input: zone example.com already has 1 DNS records for zz.example.com", ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := newDNSRig(t)
			tunnel := trTunnel(t, r.h, r.srv, "darkpanel-a")
			r.add(tc.records...)
			r.names.set(tc.used)
			for _, parent := range tc.parents {
				pv, err := r.planHostname("add", haInputWith(tunnel.Name, tc.hostname, haService), parent)
				if tc.want != "" {
					if got := errcode.From(err); err == nil || string(got.Code)+": "+got.Detail != tc.want || !core.IsDefinite(err) {
						t.Errorf("for %q: %v\nwant %s", parent, err, tc.want)
					}
					continue
				}
				if err != nil {
					t.Errorf("for %q: %v", parent, err)
					continue
				}
				var said []string
				for _, l := range pv.Diff[2 : len(pv.Diff)-1] { // beside the rule, the record and the last word
					said = append(said, l.Text)
				}
				if got := strings.Join(said, "\n"); got != tc.line {
					t.Errorf("for %q the plan says %q, want %q", parent, got, tc.line)
				}
			}
			if got := r.writes(); len(got) != 0 {
				t.Errorf("the plans wrote %v", got)
			}
		})
	}
}

// dnsSteps plans the steps of a composite: one of the controller as the
// dispatcher does, and one on a host as if there were nothing to say.
type dnsSteps struct {
	lifecycle.Children
	eng *lifecycle.Engine
}

func (s dnsSteps) Plan(ctx context.Context, p core.Principal, host string, a core.ActionRef, input json.RawMessage, opts core.PlanOptions) (core.PlanView, error) {
	if host != "" {
		return core.PlanView{PlanID: "p1"}, nil
	}
	return s.eng.Plan(ctx, p, a, input, opts)
}

// TestHANameInUseOfAContainer: a container is not exposed at a name in use
// either, and the plan of its exposure has what the step says.
func TestHANameInUseOfAContainer(t *testing.T) {
	r := newDNSRig(t)
	r.eng.SetChildren(dnsSteps{eng: r.eng})
	tunnel := trTunnel(t, r.h, r.srv, "darkpanel-a")
	r.add(fake.Record{Type: "A", Name: "*.example.com", Content: "203.0.113.10"})
	plan := func() (core.PlanView, error) {
		return r.eng.Plan(t.Context(), acAdmin, core.ActionRef{Name: "cloudflare.expose.container", Version: 1}, json.RawMessage(fmt.Sprintf(
			`{"hostId":"h1","tunnel":%q,"container":"web","network":"app","port":8080,"hostname":"agents.example.com"}`, tunnel.Name)), core.PlanOptions{})
	}
	r.names.set(dnsInUse(dnsAgents))
	_, err := plan()
	if e := apWantCode(t, err, errcode.CloudflareRecordLocked); !strings.HasPrefix(e.Detail, "agents.example.com is in use by the agent of vps-1") {
		t.Errorf("refused with %q", e.Detail)
	}
	idle := dnsAgents
	idle.Idle = true
	r.names.set(core.UsedNames{Names: []core.UsedName{idle}, Silent: []string{"db-1"}})
	pv, err := plan()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"[hostname] agents.example.com is in use by the agent of vps-1, now offline. An agent comes back only when this name leads to this controller.",
		"[hostname] db-1 does not say which address it dials; if it is this name it goes offline, so update its agent first",
	} {
		if !slices.ContainsFunc(pv.Diff, func(l core.DiffLine) bool { return l.Text == want }) {
			t.Errorf("the plan %+v does not say %q", pv.Diff, want)
		}
	}
}

// TestHANamesUnread: without all names in use nothing is taken over, and a name
// that comes into use after the plan stops the apply.
func TestHANamesUnread(t *testing.T) {
	r := newDNSRig(t)
	tunnel := trTunnel(t, r.h, r.srv, "darkpanel-a")
	r.add(fake.Record{Type: "A", Name: "*.example.com", Content: "203.0.113.10"})
	idle := dnsAgents
	idle.Idle = true
	r.names.set(dnsInUse(idle))
	pv := r.mustPlanHostname("add", haInputWith(tunnel.Name, "agents.example.com", haService))
	for name, tc := range map[string]struct {
		now  core.UsedNames
		want errcode.Code
	}{
		"nobody is told to dial it any more": {core.UsedNames{}, errcode.PlanStateChanged},
		"an agent came back":                 {dnsInUse(dnsAgents), errcode.CloudflareRecordLocked},
		"a source cannot be read":            {core.UsedNames{Unread: []string{"the DERP module"}}, errcode.CloudflareRecordLocked},
	} {
		r.names.set(tc.now)
		if _, err := r.apply(pv); dnsCode(err) != tc.want {
			t.Errorf("%s: %v, want %s", name, err, tc.want)
		}
	}
	if got := r.writes(); len(got) != 0 {
		t.Errorf("wrote %v", got)
	}
	r.names.set(dnsInUse(idle))
	if cv, err := r.apply(pv); err != nil || cv.State != core.StateCompleted {
		t.Errorf("as it was planned: %s", dnsOutcome(cv, err))
	}
}

// TestHADNSLock: a tunnel host name and a DNS record of the same name do not
// change at one time.
func TestHADNSLock(t *testing.T) {
	r := newDNSRig(t)
	tunnel := trTunnel(t, r.h, r.srv, "darkpanel-a")
	const text = `"name":"app.example.com","type":"TXT","content":"x"`
	input := haInputWith(tunnel.Name, "app.example.com", haService)

	// A change of the record holds the name of the host name.
	add, rec := r.mustPlanHostname("add", input), r.mustPlan("create", text)
	arrived, release := r.srv.Cloud().Hold(http.MethodPost, r.path("/dns_records"))
	a := r.start(rec)
	dnsWait(t, "the creation of the record", arrived)
	if _, err := r.apply(add); dnsCode(err) != errcode.LockHeld || !strings.Contains(err.Error(), "cloudflare.dns:app.example.com") {
		t.Errorf("adding the host name meanwhile: %v, want its name locked", err)
	}
	release()
	if got := a.end(t); got != core.StateCompleted {
		t.Fatalf("the record: %s", got)
	}
	r.undo(a.view.ID)

	// And the other way round, for the removal as well.
	r.addHostname(input)
	remove := r.mustPlanHostname("remove", `{"hostname":"app.example.com"}`)
	arrived, release = r.srv.Cloud().Hold(http.MethodPut, "/accounts/"+fake.AccountID+"/cfd_tunnel/"+tunnel.ID+"/configurations")
	a = r.start(remove)
	dnsWait(t, "the removal of the rule", arrived)
	r.srv.AddRecord(r.zone, fake.Record{Type: "A", Name: "app.example.com", Content: "203.0.113.10"})
	if _, err := r.apply(r.mustPlan("create", text)); dnsCode(err) != errcode.LockHeld || !strings.Contains(err.Error(), "cloudflare.dns:app.example.com") {
		t.Errorf("adding a record during the removal: %v, want its name locked", err)
	}
	release()
	if got := a.end(t); got != core.StateCompleted {
		t.Errorf("the removal: %s", got)
	}
}

// TestHAGateWait: an addition waits ten seconds for a record change that is
// being written, and so does its undo. When that is not enough nothing was
// written.
func TestHAGateWait(t *testing.T) {
	r := newDNSRig(t)
	tunnel := trTunnel(t, r.h, r.srv, "darkpanel-a")
	pv := r.mustPlanHostname("add", haInputWith(tunnel.Name, "app.example.com", haService))
	r.c.gate <- struct{}{} // another change is being written
	a := r.start(pv)
	r.waiting(2, a)
	r.h.clock.Advance(10 * time.Second)
	if got := a.end(t); a.view.State != core.StateFailed || a.view.Error.Code != string(errcode.LockHeld) {
		t.Errorf("the addition ends %s, want it failed with %s", got, errcode.LockHeld)
	}
	if _, found, err := loadHostname(t.Context(), r.h.db.Read(), "app.example.com"); err != nil || found || len(r.writes()) != 0 {
		t.Errorf("it wrote %v and stored a row: %t, %v", r.writes(), found, err)
	}
	<-r.c.gate

	cv := r.addHostname(haInputWith(tunnel.Name, "app.example.com", haService))
	before := len(r.writes())
	r.c.gate <- struct{}{}
	if _, err := r.eng.Undo(t.Context(), acAdmin, cv.ID, nil); err != nil {
		t.Fatal(err)
	}
	r.waiting(1, &applying{})
	r.h.clock.Advance(10 * time.Second)
	v := r.settled(cv.ID, core.StateUndoing)
	if v.State != core.StateNeedsRepair || v.Error.Cause != string(errcode.LockHeld) || len(r.writes()) != before {
		t.Errorf("the undo ends %s and wrote %v, want it to need repair for %s", dnsOutcome(v, nil), r.writes()[before:], errcode.LockHeld)
	}
	<-r.c.gate
	if got := r.repair(cv.ID); got != core.StateReverted || len(r.srv.Records(r.zone)) != 0 {
		t.Errorf("the repair ends %s with the records %+v", got, r.srv.Records(r.zone))
	}
}

// TestHRGateWait: a removal waits for the gate too, and so does the recovery
// of one that was cut off.
func TestHRGateWait(t *testing.T) {
	r := newDNSRig(t)
	tunnel := trTunnel(t, r.h, r.srv, "darkpanel-a")
	r.addHostname(haInputWith(tunnel.Name, "app.example.com", haService))
	before := len(r.writes())
	pv := r.mustPlanHostname("remove", `{"hostname":"app.example.com"}`)
	r.c.gate <- struct{}{} // another change is being written
	a := r.start(pv)
	r.waiting(2, a)
	r.h.clock.Advance(10 * time.Second)
	if got := a.end(t); a.view.State != core.StateFailed || a.view.Error.Code != string(errcode.LockHeld) {
		t.Errorf("the removal ends %s, want it failed with %s", got, errcode.LockHeld)
	}
	row, _, err := loadHostname(t.Context(), r.h.db.Read(), "app.example.com")
	if err != nil || row.Phase != "active" || len(r.writes()) != before {
		t.Errorf("it wrote %v and leaves the row %+v, %v", r.writes()[before:], row, err)
	}

	r.setPhase("app.example.com", "removing_record")
	recovery := r.c.hostnameRemove().Handler.Recover
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, err = recovery(context.Background(), r.h.env("01J00000000000000000000002"))
	}()
	r.waiting(1, &applying{done: done})
	r.h.clock.Advance(10 * time.Second)
	dnsWait(t, "the end of the recovery", done)
	if dnsCode(err) != errcode.LockHeld || len(r.writes()) != before {
		t.Errorf("the recovery wrote %v and ends with %v, want %s", r.writes()[before:], err, errcode.LockHeld)
	}
	<-r.c.gate
	if out, err := recovery(t.Context(), r.h.env("01J00000000000000000000002")); err != nil || out.State != core.RecoveryCompleted || len(r.srv.Records(r.zone)) != 0 {
		t.Errorf("the recovery behind an open gate: %+v, %v; it leaves %+v", out, err, r.srv.Records(r.zone))
	}
	if len(r.c.gate) != 0 {
		t.Error("the recovery keeps the gate")
	}
}

// TestHRNeedsAName: a name that nobody added is removed already, but there is
// nothing to lock without a name.
func TestHRNeedsAName(t *testing.T) {
	r := newDNSRig(t)
	_, err := r.planHostname("remove", `{"hostname":""}`, "")
	if e := apWantCode(t, err, errcode.InvalidInput); len(e.Fields) != 1 || e.Fields[0].Path != "/hostname" {
		t.Errorf("refused at %+v, want /hostname", e.Fields)
	}
	if cv, err := r.apply(r.mustPlanHostname("remove", `{"hostname":"nobody.example.com"}`)); err != nil || cv.State != core.StateCompleted {
		t.Errorf("a name that nobody added: %s", dnsOutcome(cv, err))
	}
}

// setPhase stores how far a change of a tunnel host name came.
func (r *dnsRig) setPhase(hostname, phase string) {
	r.Helper()
	err := r.h.db.Write(context.Background(), func(tx *sql.Tx) error {
		return setHostnamePhase(context.Background(), tx, hostname, phase, "", "", r.h.clock.Now())
	})
	if err != nil {
		r.Fatal(err)
	}
}

// TestHAPlanBudget: while Cloudflare does not answer, the plans of both actions
// end after eight seconds.
func TestHAPlanBudget(t *testing.T) {
	r := newDNSRig(t)
	tunnel := trTunnel(t, r.h, r.srv, "darkpanel-a")
	r.addHostname(haInputWith(tunnel.Name, "app.example.com", haService))
	configuration := "/accounts/" + fake.AccountID + "/cfd_tunnel/" + tunnel.ID + "/configurations"
	for action, input := range map[string]string{
		"add":    haInputWith(tunnel.Name, "web.example.com", haService),
		"remove": `{"hostname":"app.example.com"}`,
	} {
		arrived, release := r.srv.Cloud().Hold(http.MethodGet, configuration)
		done := make(chan struct{})
		var err error
		go func() {
			defer close(done)
			_, err = r.planHostname(action, input, "")
		}()
		dnsWait(t, "the question for the configuration", arrived)
		r.h.clock.Advance(8*time.Second - time.Nanosecond)
		select {
		case <-done:
			t.Fatalf("%s: the plan ended early: %v", action, err)
		case <-time.After(20 * time.Millisecond):
		}
		r.h.clock.Advance(time.Nanosecond)
		dnsWait(t, "the end of the plan", done)
		if dnsCode(err) != errcode.CloudUnavailable {
			t.Errorf("%s: %v, want %s", action, err, errcode.CloudUnavailable)
		}
		release()
	}
}
