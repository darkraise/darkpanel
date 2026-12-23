package cloudflare

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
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
