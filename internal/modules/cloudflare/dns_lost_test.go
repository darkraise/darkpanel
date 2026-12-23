package cloudflare

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/controller/cloud/cloudfake"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/cloudflare/fake"
	"github.com/darkraise/darkpanel/internal/modules/cloudflare/records"
)

// dnsLost are the ways in which Cloudflare can carry a write out without saying
// so.
var dnsLost = map[string]cloudfake.Fault{
	"no answer":                     {LoseResponse: true},
	"an error":                      {LoseResponse: true, Status: http.StatusBadGateway},
	"an answer that cannot be read": {LoseResponse: true, Status: http.StatusOK, Body: "<html>"},
}

// sent counts the requests of a method since the first n.
func (r *dnsRig) sent(n int, method string) int {
	return len(slices.DeleteFunc(r.requests(n), func(s string) bool { return !strings.HasPrefix(s, method+" ") }))
}

// TestDNSLostCreate: a creation without an answer completes without another
// one. Its record is found by the marker, and by its value where the comment
// has no room for that.
func TestDNSLostCreate(t *testing.T) {
	for name, fault := range dnsLost {
		for by, comment := range map[string]string{"marker": "note", "value": strings.Repeat("x", 80)} {
			t.Run(name+", by the "+by, func(t *testing.T) {
				r := newDNSRig(t)
				r.add(
					fake.Record{Type: "MX", Name: "mx.example.com", Content: "mx.example.net", Priority: 20, Comment: comment},
					fake.Record{Type: "TXT", Name: "mx.example.com", Content: `"mx.example.net"`, Comment: comment},
				)
				pv := r.mustPlan("create", fmt.Sprintf(`"name":"mx.example.com","type":"MX","content":"mx.example.net","priority":10,"comment":%q`, comment))
				before := len(r.requests(0))
				r.srv.Cloud().Fail(http.MethodPost, r.path("/dns_records"), fault)
				cv, err := r.apply(pv)
				if err != nil || cv.State != core.StateCompleted {
					t.Fatalf("%s, want it completed", dnsOutcome(cv, err))
				}
				stored := r.srv.Records(r.zone)
				made := stored[len(stored)-1]
				if len(stored) != 3 || made.Priority != 10 || r.sent(before, http.MethodPost) != 1 {
					t.Errorf("%d creations leave %+v, want one new record", r.sent(before, http.MethodPost), stored)
				}
				if e := r.effect(cv.ID); e.State != core.EffectMade || r.recordID(cv.ID) != made.ID || string(e.Post.State) != string(e.After.State) {
					t.Errorf("effect %+v, want the record %s made as it was asked for", e, made.ID)
				}
				if out := dnsDecode[RecordResult](t, cv.Output).Record; out.ID != made.ID || out.ChangeID != cv.ID {
					t.Errorf("answers %s, made by %q", out.text(), out.ChangeID)
				}
				r.undo(cv.ID)
			})
		}
	}
}

func TestDNSLostUpdate(t *testing.T) {
	for name, fault := range dnsLost {
		t.Run(name, func(t *testing.T) {
			r := newDNSRig(t)
			id := r.add(fake.Record{Type: "A", Name: "api.example.com", Content: "203.0.113.10"})[0]
			pv := r.mustPlan("update", fmt.Sprintf(`"record":%q,"name":"api.example.com","content":"203.0.113.11"`, id))
			before := len(r.requests(0))
			r.srv.Cloud().Fail(http.MethodPatch, r.path("/dns_records/"+id), fault)
			cv, err := r.apply(pv)
			if err != nil || cv.State != core.StateCompleted || r.sent(before, http.MethodPatch) != 1 {
				t.Fatalf("%s after %d edits, want it completed after one", dnsOutcome(cv, err), r.sent(before, http.MethodPatch))
			}
			if out := dnsDecode[RecordResult](t, cv.Output).Record; out.Content != "203.0.113.11" {
				t.Errorf("answers %s", out.text())
			}
			r.undo(cv.ID)
		})
	}
}

// TestDNSLostDelete: the client sends a deletion again by itself, and a record
// that is gone then is deleted. When none of the attempts says so, the record
// itself does.
func TestDNSLostDelete(t *testing.T) {
	lost, down := cloudfake.Fault{LoseResponse: true}, cloudfake.Fault{Status: http.StatusBadGateway}
	forbidden := dnFailure(http.StatusForbidden, 10000, "Authentication error")
	const (
		refused = "failed: cloud.permission_missing: the stored token may not do this for example.com; it needs DNS: Edit"
		unknown = "needs_repair: core.needs_repair: Cloudflare did not say whether it stored the change; unresolved effects: 1 "
	)
	for name, tc := range map[string]struct {
		faults []cloudfake.Fault // of the attempts one after the other
		want   string
		sent   int
	}{
		"the first answer":                             {[]cloudfake.Fault{lost}, core.StateCompleted, 2},
		"every answer":                                 {[]cloudfake.Fault{lost, lost, lost, lost}, core.StateCompleted, 4},
		"the first answer, then the permission":        {[]cloudfake.Fault{lost, forbidden}, core.StateCompleted, 2},
		"the first attempt itself, then a refusal":     {[]cloudfake.Fault{down, forbidden}, refused, 2},
		"every attempt itself, and nobody knows":       {[]cloudfake.Fault{down, down, down, down}, unknown, 4},
		"no attempt, and Cloudflare refuses the first": {[]cloudfake.Fault{forbidden}, refused, 1},
	} {
		t.Run(name, func(t *testing.T) {
			r := newDNSRig(t)
			id := r.add(fake.Record{Type: "A", Name: "api.example.com", Content: "203.0.113.10"})[0]
			pv := r.mustPlan("delete", fmt.Sprintf(`"record":%q,"name":"api.example.com"`, id))
			before := len(r.requests(0))
			for _, f := range tc.faults {
				r.srv.Cloud().Fail(http.MethodDelete, r.path("/dns_records/"+id), f)
			}
			cv, err := r.apply(pv)
			if got := dnsOutcome(cv, err); !strings.HasPrefix(got, tc.want) {
				t.Errorf("%s\nwant %s", got, tc.want)
			}
			if tc.want == unknown && cv.Error.Cause != string(errcode.CloudUncertainOutcome) {
				t.Errorf("an unknown outcome is caused by %s", cv.Error.Cause)
			}
			if got := r.sent(before, http.MethodDelete); got != tc.sent {
				t.Errorf("%d attempts, want %d", got, tc.sent)
			}
			if left := len(r.srv.Records(r.zone)); (left == 0) != (cv.State == core.StateCompleted) {
				t.Errorf("a change that is %s leaves %d records", cv.State, left)
			}
			if cv.State == core.StateFailed && (r.effect(cv.ID).State != core.EffectSkipped || r.locks(cv.ID) != nil) {
				t.Errorf("a refusal leaves the effect %s and the locks %v", r.effect(cv.ID).State, r.locks(cv.ID))
			}
		})
	}
}

// TestDNSLostUndo: an undo without an answer completes in the same way.
func TestDNSLostUndo(t *testing.T) {
	was := fake.Record{Type: "A", Name: "api.example.com", Content: "203.0.113.10", TTL: 300, Comment: "x"}
	for name, tc := range map[string]struct{ action, members, method string }{
		"a creation": {"create", `"name":"api.example.com","type":"A","content":"203.0.113.10"`, http.MethodDelete},
		"an edit":    {"update", `"record":%q,"name":"api.example.com","content":"203.0.113.11"`, http.MethodPatch},
		"a deletion": {"delete", `"record":%q,"name":"api.example.com"`, http.MethodPost},
	} {
		t.Run(name, func(t *testing.T) {
			r := newDNSRig(t)
			members := tc.members
			if tc.action != "create" {
				members = fmt.Sprintf(members, r.add(was)[0])
			}
			stored := r.srv.Records(r.zone)
			cv := r.do(tc.action, members)
			path, times := "/dns_records/"+r.recordID(cv.ID), 1
			switch tc.method {
			case http.MethodPost:
				path = "/dns_records"
			case http.MethodDelete:
				times = 4
			}
			before := len(r.requests(0))
			r.srv.Cloud().Fail(tc.method, r.path(path), cloudfake.Fault{LoseResponse: true, Times: times})
			r.undo(cv.ID)
			probe := 0
			if tc.method == http.MethodDelete {
				probe = 1 // whether the token may write
			}
			if got := r.sent(before, tc.method); got != times+probe {
				t.Errorf("%d times %s, want %d", got, tc.method, times+probe)
			}
			now := r.srv.Records(r.zone)
			if tc.action == "delete" && len(now) == 1 {
				if want := recordResource(r.zone, now[0].ID); r.effect(cv.ID).UndoResource != want {
					t.Errorf("the journal names %q, want %s", r.effect(cv.ID).UndoResource, want)
				}
				now[0].ID = stored[0].ID
			}
			if !slices.Equal(now, stored) {
				t.Errorf("the undo leaves %+v of %+v", now, stored)
			}
		})
	}
}

// TestDNSLostUndoBesideACopy: the record that an undo without an answer made
// is told from a copy of it that somebody made with its comment.
func TestDNSLostUndoBesideACopy(t *testing.T) {
	r := newDNSRig(t)
	id := r.recordID(r.do("create", `"name":"api.example.com","type":"A","content":"203.0.113.10"`).ID)
	twin := r.srv.Records(r.zone)[0]
	twin.ID, twin.Content = "", "203.0.113.11"
	r.add(twin)
	cv := r.do("delete", fmt.Sprintf(`"record":%q,"name":"api.example.com"`, id))
	r.srv.Cloud().Fail(http.MethodPost, r.path("/dns_records"), cloudfake.Fault{LoseResponse: true})
	r.undo(cv.ID)
}

// TestDNSLookBack: Cloudflare can carry a write out after its time is up. The
// change looks for it three times, two seconds apart.
func TestDNSLookBack(t *testing.T) {
	for late, want := range map[int]string{1: core.StateCompleted, 2: core.StateCompleted, 3: core.StateNeedsRepair} {
		t.Run(fmt.Sprintf("after %d looks", late), func(t *testing.T) {
			r := newDNSRig(t)
			r.c.d.sleep = nil // waits on the clock
			r.boot()
			pv := r.mustPlan("create", `"name":"api.example.com","type":"A","content":"203.0.113.10"`)
			arrived, release := r.srv.Cloud().Hold(http.MethodPost, r.path("/dns_records"))
			a := r.start(pv)
			dnsWait(t, "the creation", arrived)
			r.h.clock.Advance(15 * time.Second)
			for look := 1; look < 3; look++ {
				// How long the caller waits, how long the change may take, and the pause.
				r.waiting(3, a)
				if look == late {
					release()
					r.until("the late creation", func() bool { return len(r.srv.Records(r.zone)) == 1 })
				}
				before := len(r.requests(0))
				r.h.clock.Advance(2*time.Second - time.Nanosecond)
				time.Sleep(20 * time.Millisecond)
				if got := r.requests(before); len(got) != 0 {
					t.Errorf("before the pause %d is over it asks %v", look, got)
				}
				r.h.clock.Advance(time.Nanosecond)
				if look == late {
					break
				}
			}
			if got := a.end(t); a.view.State != want {
				t.Errorf("%s, want %s", got, want)
			}
		})
	}
}

// TestDNSSilence: when Cloudflare falls silent for good, the change still ends
// before the engine cuts it off, and says what is missing.
func TestDNSSilence(t *testing.T) {
	r := newDNSRig(t)
	pv := r.mustPlan("create", `"name":"api.example.com","type":"A","content":"203.0.113.10"`)
	a, check := r.startToCheck(pv)
	write, _ := r.srv.Cloud().Hold(http.MethodPost, r.path("/dns_records"))
	look, _ := r.srv.Cloud().Hold(http.MethodGet, r.path("/dns_records"))
	check()
	dnsWait(t, "the creation", write)
	r.h.clock.Advance(15 * time.Second)
	dnsWait(t, "the look for the record", look)
	r.h.clock.Advance(29*time.Second - time.Nanosecond)
	select {
	case <-a.done:
		t.Fatalf("it ended early: %s", a.end(t))
	case <-time.After(20 * time.Millisecond):
	}
	r.h.clock.Advance(time.Nanosecond)
	got := a.end(t)
	if want := "needs_repair: core.needs_repair: Cloudflare did not say whether it stored the change; unresolved effects: 1 cloudflare.record:?"; !strings.HasPrefix(got, want) ||
		a.view.Error.Cause != string(errcode.CloudUncertainOutcome) {
		t.Errorf("%s\nwant %s", got, want)
	}
}

// TestDNSUncertain: a write that stays unknown locks its name alone. Ten
// minutes later a person settles it and repairs the change, whatever became of
// the write.
func TestDNSUncertain(t *testing.T) {
	const (
		create = `"name":"api.example.com","type":"A","content":"203.0.113.10"`
		edit   = `"record":%q,"name":"api.example.com","content":"203.0.113.11"`
		remove = `"record":%q,"name":"api.example.com"`
	)
	was := fake.Record{Type: "A", Name: "api.example.com", Content: "203.0.113.10", TTL: 300}
	for name, tc := range map[string]struct {
		action, members string
		undo            bool // the write of its undo is the unknown one
		late            bool // it is carried out after all
		resolution      string
		effect          core.EffectState // once it is settled
		end             string
		records         int
	}{
		"a creation that never came":              {"create", create, false, false, core.ResolutionReconcile, core.EffectSkipped, core.StateReverted, 0},
		"a creation that came late":               {"create", create, false, true, core.ResolutionReconcile, core.EffectMade, core.StateReverted, 0},
		"a late creation, accepted":               {"create", create, false, true, core.ResolutionAccept, core.EffectAccepted, core.StateKept, 1},
		"an edit that never came":                 {"update", edit, false, false, core.ResolutionReconcile, core.EffectSkipped, core.StateReverted, 1},
		"an edit that came late":                  {"update", edit, false, true, core.ResolutionReconcile, core.EffectMade, core.StateReverted, 1},
		"a deletion that never came":              {"delete", remove, false, false, core.ResolutionReconcile, core.EffectSkipped, core.StateReverted, 1},
		"a deletion that came late":               {"delete", remove, false, true, core.ResolutionReconcile, core.EffectMade, core.StateReverted, 1},
		"the undo of a deletion that never came":  {"delete", remove, true, false, core.ResolutionReconcile, core.EffectMade, core.StateReverted, 1},
		"the undo of a deletion that came late":   {"delete", remove, true, true, core.ResolutionReconcile, core.EffectSkipped, core.StateReverted, 1},
		"the undo of a creation that never came":  {"create", create, true, false, core.ResolutionReconcile, core.EffectMade, core.StateReverted, 0},
		"the undo of a creation that came late":   {"create", create, true, true, core.ResolutionReconcile, core.EffectSkipped, core.StateReverted, 0},
		"the undo of an edit that came late":      {"update", edit, true, true, core.ResolutionReconcile, core.EffectSkipped, core.StateReverted, 1},
		"a late undo of a deletion, accepted":     {"delete", remove, true, true, core.ResolutionAccept, core.EffectAccepted, core.StateKept, 1},
		"a creation that never came, accepted":    {"create", create, false, false, core.ResolutionAccept, core.EffectAccepted, core.StateKept, 0},
		"the undo of an edit that never came":     {"update", edit, true, false, core.ResolutionReconcile, core.EffectMade, core.StateReverted, 1},
		"a deletion that came late, and accepted": {"delete", remove, false, true, core.ResolutionAccept, core.EffectAccepted, core.StateKept, 0},
	} {
		t.Run(name, func(t *testing.T) {
			r := newDNSRig(t)
			members, path := tc.members, "/dns_records"
			if tc.action != "create" {
				id := r.add(was)[0]
				members, path = fmt.Sprintf(members, id), "/dns_records/"+id
			}
			method := map[string]string{"create": http.MethodPost, "update": http.MethodPatch, "delete": http.MethodDelete}[tc.action]
			var id string
			var written <-chan struct{}
			release := func() {}
			lose := func() {
				if tc.late {
					written, release = r.srv.Cloud().Hold(method, r.path(path))
					return
				}
				failed := cloudfake.Fault{Status: http.StatusBadGateway}
				if method == http.MethodDelete {
					failed.Times = 4
				}
				r.srv.Cloud().Fail(method, r.path(path), failed)
			}
			if tc.undo {
				id = r.do(tc.action, members).ID
				switch tc.action {
				case "create":
					method, path = http.MethodDelete, "/dns_records/"+r.recordID(id)
				case "delete":
					method, path = http.MethodPost, "/dns_records"
				}
				lose()
				if _, err := r.eng.Undo(t.Context(), acAdmin, id, nil); err != nil {
					t.Fatal(err)
				}
			} else {
				pv := r.mustPlan(tc.action, members)
				lose()
				r.start(pv)
			}
			if tc.late {
				dnsWait(t, "the write", written)
				r.h.clock.Advance(15 * time.Second)
			}
			r.until("the change", func() bool { return r.changes() == 1 })
			id = r.onlyChange()
			if v := r.settled(id, core.StateApplying, core.StateUndoing); v.State != core.StateNeedsRepair || r.effect(id).State != core.EffectUnresolved {
				t.Fatalf("an unknown write: %s with the effect %s", dnsOutcome(v, nil), r.effect(id).State)
			}
			release()
			if held := r.locks(id); !slices.Equal(held, []string{"cloudflare.dns:api.example.com"}) {
				t.Errorf("it holds %v, want its name alone", held)
			}
			r.until("the late write", func() bool { return !tc.late || !r.recordIsAsBefore(was, tc.action, tc.undo) })

			if _, err := r.eng.Resolve(t.Context(), acAdmin, id, 1, core.ResolveRequest{Resolution: tc.resolution}); dnsCode(err) != errcode.ChangeBusy {
				t.Errorf("settled before the write is out of the question: %v, want %s", err, errcode.ChangeBusy)
			}
			if err := r.resolve(id, tc.resolution); err != nil || r.effect(id).State != tc.effect {
				t.Fatalf("settled: the effect is %s, %v; want %s", r.effect(id).State, err, tc.effect)
			}
			if got := r.repair(id); got != tc.end || r.locks(id) != nil {
				t.Errorf("the repair ends %s with the locks %v, want %s and none", got, r.locks(id), tc.end)
			}
			now := r.srv.Records(r.zone)
			if len(now) != tc.records {
				t.Fatalf("the domain holds %+v, want %d records", now, tc.records)
			}
			switch {
			case tc.records == 0:
			case tc.action == "create":
				if v := r.record(now[0].ID); v.ChangeID != id || v.Comment != "" {
					t.Errorf("the record was made by %q and has the comment %q, want it made by %s", v.ChangeID, v.Comment, id)
				}
			default:
				if now[0].ID = ""; now[0] != was {
					t.Errorf("the record is %+v, want it as it was", now[0])
				}
			}
		})
	}
}

// recordIsAsBefore reports whether the write that TestDNSUncertain let go was
// not carried out yet.
func (r *dnsRig) recordIsAsBefore(was fake.Record, action string, undo bool) bool {
	now := r.srv.Records(r.zone)
	there := len(now) == 1
	switch action {
	case "create":
		return there == undo
	case "delete":
		return there != undo
	}
	return there && (now[0].Content == was.Content) != undo
}

// TestDNSUncertainMeanwhile: before an unknown write is settled, somebody can
// change or make the record at Cloudflare. To take the change back would then
// undo that work, or put the old record beside the new one, so the change can
// only end as it is, and writes nothing more.
func TestDNSUncertainMeanwhile(t *testing.T) {
	const (
		name   = `"name":"api.example.com"`
		create = name + `,"type":"A","content":"203.0.113.10"`
	)
	long := strings.Repeat("x", 80) // leaves no room for the marker
	byHand := fake.Record{Type: "A", Name: "api.example.com", Content: "203.0.113.10", Comment: "by hand"}
	fail := func(r *dnsRig, method, path string) {
		fault := cloudfake.Fault{Status: http.StatusBadGateway}
		if method == http.MethodDelete {
			fault.Times = 4 // the client sends it again
		}
		r.srv.Cloud().Fail(method, r.path(path), fault)
	}
	// Each case ends with a change whose write, or that of whose undo, stays
	// unknown, and with what somebody did after it.
	for title, unknown := range map[string]func(r *dnsRig) (changeID string){
		"a deletion that never came, another address": func(r *dnsRig) string {
			id := r.add(byHand)[0]
			fail(r, http.MethodDelete, "/dns_records/"+id)
			cv := r.unknown("delete", fmt.Sprintf(`"record":%q,`+name, id))
			r.edit(id, func(rec *records.Record) { rec.Content = "203.0.113.99" })
			return cv.ID
		},
		"a deletion that never came, another TTL": func(r *dnsRig) string {
			id := r.add(byHand)[0]
			fail(r, http.MethodDelete, "/dns_records/"+id)
			cv := r.unknown("delete", fmt.Sprintf(`"record":%q,`+name, id))
			r.edit(id, func(rec *records.Record) { rec.TTL = 60 })
			return cv.ID
		},
		"an edit that never came, another address": func(r *dnsRig) string {
			id := r.add(byHand)[0]
			fail(r, http.MethodPatch, "/dns_records/"+id)
			cv := r.unknown("update", fmt.Sprintf(`"record":%q,`+name+`,"content":"203.0.113.11"`, id))
			r.edit(id, func(rec *records.Record) { rec.Content = "203.0.113.99" })
			return cv.ID
		},
		"a creation that came late, another address": func(r *dnsRig) string {
			cv := r.applyLost(r.mustPlan("create", create), http.MethodPost, "/dns_records")
			r.edit(r.srv.Records(r.zone)[0].ID, func(rec *records.Record) { rec.Content = "203.0.113.99" })
			return cv.ID
		},
		"a creation that never came, the same record made by hand": func(r *dnsRig) string {
			fail(r, http.MethodPost, "/dns_records")
			cv := r.unknown("create", fmt.Sprintf(create+`,"comment":%q`, long))
			r.add(byHand)
			return cv.ID
		},
		"the undo of an edit that never came, another address": func(r *dnsRig) string {
			id := r.add(byHand)[0]
			cv := r.do("update", fmt.Sprintf(`"record":%q,`+name+`,"content":"203.0.113.11"`, id))
			fail(r, http.MethodPatch, "/dns_records/"+id)
			r.undoUnknown(cv.ID)
			r.edit(id, func(rec *records.Record) { rec.Content = "203.0.113.99" })
			return cv.ID
		},
		"the undo of a creation that never came, another TTL": func(r *dnsRig) string {
			cv := r.do("create", create)
			fail(r, http.MethodDelete, "/dns_records/"+r.recordID(cv.ID))
			r.undoUnknown(cv.ID)
			r.edit(r.recordID(cv.ID), func(rec *records.Record) { rec.TTL = 60 })
			return cv.ID
		},
		"the undo of a deletion that never came, the record made by hand": func(r *dnsRig) string {
			was := byHand
			was.TTL, was.Comment = 300, ""
			cv := r.do("delete", fmt.Sprintf(`"record":%q,`+name, r.add(was)[0]))
			fail(r, http.MethodPost, "/dns_records")
			r.undoUnknown(cv.ID)
			r.add(byHand)
			return cv.ID
		},
		"the undo of a deletion that never came, a record from here made by hand": func(r *dnsRig) string {
			cv := r.do("delete", fmt.Sprintf(`"record":%q,`+name, r.recordID(r.do("create", create).ID)))
			fail(r, http.MethodPost, "/dns_records")
			r.undoUnknown(cv.ID)
			r.add(byHand)
			return cv.ID
		},
		"the undo of a deletion that came late, another address": func(r *dnsRig) string {
			cv := r.do("delete", fmt.Sprintf(`"record":%q,`+name, r.recordID(r.do("create", create).ID)))
			r.undoLost(cv.ID, http.MethodPost, "/dns_records")
			r.edit(r.srv.Records(r.zone)[0].ID, func(rec *records.Record) { rec.Content = "203.0.113.99" })
			r.add(byHand)
			return cv.ID
		},
		"the undo of a deletion, another TTL before the engine looks at it": func(r *dnsRig) string {
			cv := r.do("delete", fmt.Sprintf(`"record":%q,`+name, r.recordID(r.do("create", create).ID)))
			r.beforeLook(func(id string) error {
				r.edit(id, func(rec *records.Record) { rec.TTL = 60 })
				return nil
			})
			r.undoUnknown(cv.ID)
			return cv.ID
		},
	} {
		t.Run(title, func(t *testing.T) {
			r := newDNSRig(t)
			id := unknown(r)
			stored, before := r.srv.Records(r.zone), len(r.writes())
			if got, err := r.eng.Observe(t.Context(), acAdmin, id, 1); err != nil || !slices.Equal(got.Allowed, []string{core.ResolutionAccept}) {
				t.Errorf("settling it allows %v, %v; want %s alone", got.Allowed, err, core.ResolutionAccept)
			}
			if err := r.resolve(id, core.ResolutionReconcile); dnsCode(err) != errcode.InvalidInput {
				t.Errorf("reconciled: %v, want %s", err, errcode.InvalidInput)
			}
			if err := r.resolve(id, core.ResolutionAccept); err != nil {
				t.Fatal(err)
			}
			if got := r.repair(id); got != core.StateKept || r.locks(id) != nil {
				t.Errorf("the change ends %s with the locks %v, want it kept", got, r.locks(id))
			}
			if got := r.writes()[before:]; len(got) != 0 {
				t.Errorf("wrote %v", got)
			}
			if now := r.srv.Records(r.zone); !slices.Equal(now, stored) {
				t.Errorf("the domain holds\n%+v\nof\n%+v", now, stored)
			}
			for _, v := range r.list().Records {
				if strings.Contains(v.Comment, "darkpanel:") {
					t.Errorf("nobody knows any more which change made %+v", v)
				}
			}
		})
	}
}

// TestDNSUncertainAsStored: what a change left is what Cloudflare stored, also
// where that is not what the change had asked for. Its undo that never came can
// be taken up again.
func TestDNSUncertainAsStored(t *testing.T) {
	r := newDNSRig(t)
	was := fake.Record{Type: "A", Name: "api.example.com", Content: "203.0.113.10", TTL: 300}
	was.ID = r.add(was)[0]
	pv := r.mustPlan("update", fmt.Sprintf(`"record":%q,"name":"api.example.com","ttl":60`, was.ID))
	r.srv.Cloud().Fail(http.MethodPatch, r.path("/dns_records/"+was.ID), cloudfake.Fault{Status: http.StatusOK, Body: fmt.Sprintf(
		`{"success":true,"errors":[],"result":{"id":%q,"type":"A","name":"api.example.com","content":"203.0.113.10","ttl":120,"proxied":false}}`, was.ID)})
	cv, err := r.apply(pv)
	if err != nil || cv.State != core.StateFailed {
		t.Fatalf("stored with another TTL: %s", dnsOutcome(cv, err))
	}
	r.edit(was.ID, func(rec *records.Record) { rec.TTL = 120 }) // as it was answered
	r.srv.Cloud().Fail(http.MethodPatch, r.path("/dns_records/"+was.ID), cloudfake.Fault{Status: http.StatusBadGateway})
	r.undoUnknown(cv.ID)
	if err := r.resolve(cv.ID, core.ResolutionReconcile); err != nil {
		t.Fatal(err)
	}
	if got := r.repair(cv.ID); got != core.StateReverted || r.srv.Records(r.zone)[0] != was {
		t.Errorf("the repair ends %s with %+v, want %+v", got, r.srv.Records(r.zone), was)
	}
}

// TestDNSRestart: a controller that stopped sends nothing again. A change whose
// write it had not recorded needs repair, and one whose write it had can be
// undone.
func TestDNSRestart(t *testing.T) {
	const create = `"name":"api.example.com","type":"A","content":"203.0.113.10"`
	restart := func(r *dnsRig) core.ChangeView {
		t.Helper()
		first, before := r.eng, len(r.requests(0))
		r.boot()
		if err := r.eng.Recover(t.Context()); err != nil {
			t.Fatal(err)
		}
		v := r.settled(r.onlyChange(), core.StateApplying)
		first.Close()
		if got := r.requests(before); len(got) != 0 {
			t.Errorf("after the restart it asks %v", got)
		}
		return v
	}

	t.Run("between the write and the journal", func(t *testing.T) {
		r := newDNSRig(t)
		pv := r.mustPlan("create", create)
		arrived, release := r.srv.Cloud().Hold(http.MethodPost, r.path("/dns_records"))
		r.start(pv)
		dnsWait(t, "the creation", arrived)
		v := restart(r)
		if got := dnsOutcome(v, nil); v.State != core.StateNeedsRepair || !strings.Contains(got, "; unresolved effects: 1 cloudflare.record:?") {
			t.Errorf("%s, want it to need repair for its one effect", got)
		}
		release()
		r.until("the creation", func() bool { return len(r.srv.Records(r.zone)) == 1 })
		if err := r.resolve(v.ID, core.ResolutionReconcile); err != nil || r.effect(v.ID).State != core.EffectMade {
			t.Fatalf("settled: the effect is %s, %v", r.effect(v.ID).State, err)
		}
		if got := r.repair(v.ID); got != core.StateReverted || len(r.srv.Records(r.zone)) != 0 {
			t.Errorf("the repair ends %s with %+v", got, r.srv.Records(r.zone))
		}
	})

	t.Run("after the journal", func(t *testing.T) {
		r := newDNSRig(t)
		journaled := make(chan struct{})
		r.boot(func(def *core.ActionDef) {
			if def.Spec.Name == "cloudflare.record.create" {
				def.Handler.Verify = func(ctx context.Context, _ core.Env, _, _ json.RawMessage) error {
					close(journaled)
					<-ctx.Done()
					return ctx.Err()
				}
			}
		})
		r.start(r.mustPlan("create", create))
		dnsWait(t, "the end of the write", journaled)
		v := restart(r)
		if got, want := dnsOutcome(v, nil), "interrupted: internal: interrupted by a restart during apply; verify passed"; got != want {
			t.Errorf("%s\nwant %s", got, want)
		}
		if e := r.effect(v.ID); e.State != core.EffectMade || r.locks(v.ID) != nil || len(r.srv.Records(r.zone)) != 1 {
			t.Errorf("the effect is %s with the locks %v and the records %+v", e.State, r.locks(v.ID), r.srv.Records(r.zone))
		}
		r.undo(v.ID)
	})
}
