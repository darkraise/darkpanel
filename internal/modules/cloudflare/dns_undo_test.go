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

// undo takes a change back, which has to work.
func (r *dnsRig) undo(changeID string) {
	r.Helper()
	if v := acUndo(r.T, r.eng, changeID); v.State != core.StateReverted {
		r.Fatalf("the undo of %s ends %s", changeID, dnsOutcome(v, nil))
	}
}

func TestDNSUndo(t *testing.T) {
	r := newDNSRig(t)
	made := r.do("create", `"name":"www.example.com","type":"A","content":"203.0.113.10"`)
	r.undo(made.ID)
	if got := r.srv.Records(r.zone); len(got) != 0 {
		t.Errorf("the undo of a creation leaves %+v", got)
	}

	for _, tc := range []struct {
		was     fake.Record
		members string
	}{
		{fake.Record{Type: "A", Name: "api.example.com", Content: "203.0.113.10", TTL: 300, Comment: "x", Tags: "team:web"},
			`"newName":"web.example.com","content":"203.0.113.11","proxied":true,"comment":"moved"`},
		{fake.Record{Type: "TXT", Name: "txt.example.com", Content: `"one" "two"`, TTL: 1}, `"content":"one two","ttl":60`},
		{fake.Record{Type: "SRV", Name: "_a._tcp.example.com", Content: "1 2 x.example.net", Priority: 3, TTL: 1,
			Data: `{"port":2,"priority":3,"target":"x.example.net","weight":1}`}, `"priority":0,"target":"."`},
	} {
		r.srv.EditZone(r.zone, func(z *fake.Zone) { z.TagQuota = 5 })
		tc.was.ID = r.add(tc.was)[0]
		cv := r.do("update", fmt.Sprintf(`"record":%q,"name":%q,%s`, tc.was.ID, tc.was.Name, tc.members))
		if list := r.srv.Records(r.zone); list[len(list)-1] == tc.was {
			t.Fatalf("%s was not changed", tc.was.Name)
		}
		r.undo(cv.ID)
		if list := r.srv.Records(r.zone); list[len(list)-1] != tc.was {
			t.Errorf("after the undo:\n%+v\nwant\n%+v", list[len(list)-1], tc.was)
		}
		if held := r.locks(cv.ID); held != nil {
			t.Errorf("the undone change holds %v", held)
		}
	}
}

// TestDNSUndoDeletion: the record comes back under a new id with everything
// Cloudflare had answered, also what has no field here.
func TestDNSUndoDeletion(t *testing.T) {
	r := newDNSRig(t)
	r.srv.EditZone(r.zone, func(z *fake.Zone) { z.TagQuota = 5 })
	own := dnsDecode[RecordResult](t, r.do("create", `"name":"own.example.com","type":"A","content":"203.0.113.10","comment":"note"`).Output).Record
	for _, was := range []fake.Record{
		{Type: "TLSA", Name: "_443._tcp.example.com", Content: "3 1 1 ABCD", Data: `{"certificate":"ABCD","matching_type":1,"selector":1,"usage":3}`, TTL: 3600},
		{Type: "TXT", Name: "txt.example.com", Content: `"one" "two"`, TTL: 1, Comment: "two strings"},
		{Type: "CNAME", Name: "cname.example.com", Content: "x.example.net", Proxied: true, TTL: 1, Settings: "flatten_cname", Tags: "env:prod,team:web"},
		{Type: "A", Name: "inside.example.com", Content: "10.0.0.5", TTL: 1, PrivateRouting: true},
		{Type: "MX", Name: "mx.example.com", Content: "mx.example.net", Priority: 20, TTL: 1},
	} {
		was.ID = r.add(was)[0]
		cv := r.do("delete", fmt.Sprintf(`"record":%q,"name":%q,"overrides":["cloudflare.mail"]`, was.ID, was.Name))
		out := dnsDecode[RecordDeleted](t, cv.Output)
		if out.ID != was.ID || out.Type != was.Type || out.Name != was.Name || out.Zone.ID != r.zone {
			t.Errorf("%s: answers %+v", was.Name, out)
		}
		r.undo(cv.ID)
		list := r.srv.Records(r.zone)
		got := list[len(list)-1]
		e := r.effect(cv.ID)
		if got.ID == was.ID || e.UndoResource != "cloudflare.record:"+r.zone+"/"+got.ID {
			t.Errorf("%s has the id %s, and the journal names %s", was.Name, got.ID, e.UndoResource)
		}
		if got.ID = was.ID; got != was {
			t.Errorf("made again:\n%+v\nwant\n%+v", got, was)
		}
	}

	cv := r.do("delete", fmt.Sprintf(`"record":%q,"name":"own.example.com"`, own.ID))
	r.undo(cv.ID)
	list := r.list().Records
	i := slices.IndexFunc(list, func(v RecordView) bool { return v.Name == "own.example.com" })
	if i < 0 || list[i].ID == own.ID || list[i].ChangeID != own.ChangeID || list[i].Comment != "note" {
		t.Errorf("own.example.com is back as %+v, want a new id, its comment and its origin %s", list, own.ChangeID)
	}
}

// TestDNSUndoBasis: a change stores what its undo may hit and which records
// stand beside the old one, so that the undo can tell them from what came
// later.
func TestDNSUndoBasis(t *testing.T) {
	r := newDNSRig(t)
	ids := r.add(
		fake.Record{Type: "NS", Name: "sub.example.com", Content: "ns1.example.net"},
		fake.Record{Type: "NS", Name: "sub.example.com", Content: "ns2.example.net"},
		fake.Record{Type: "A", Name: "api.example.com", Content: "203.0.113.10"},
	)
	r.names.set(dnsInUse(dnsAgents))
	for _, tc := range []struct{ action, members, want string }{
		{"create", `"name":"example.com","type":"MX","content":"mx.example.net","priority":10`, `{"hits":["cloudflare.mail/last/example.com"],"beside":[]}`},
		{"create", `"name":"x.example.com","type":"TXT","content":"x"`, `{"hits":[],"beside":[]}`},
		{"delete", fmt.Sprintf(`"record":%q,"name":"sub.example.com"`, ids[0]), fmt.Sprintf(`{"hits":[],"beside":[%q]}`, ids[1])},
		{"update", fmt.Sprintf(`"record":%q,"name":"api.example.com","proxied":true`, ids[2]), `{"hits":["cloudflare.origin/203.0.113.10/api.example.com"],"beside":[]}`},
		// Its undo is refused right after it, since it would take the address away from the agents.
		{"create", `"name":"agents.example.com","type":"A","content":"203.0.113.99"`, `{"hits":["cloudflare.names/used/agents.example.com/core"],"beside":[]}`},
	} {
		cv := r.do(tc.action, tc.members)
		e := r.effect(cv.ID)
		if e.After == nil || string(e.After.Version) != tc.want {
			t.Errorf("%s %s stores %s, want %s", tc.action, tc.members, e.After.Version, tc.want)
		}
		if want := "null"; tc.action == "delete" && (string(e.After.State) != want || string(e.Post.State) != want || e.Post.Version != nil) {
			t.Errorf("a deletion leaves %+v, asked for %+v", e.Post, e.After)
		}
		if tc.action != "delete" && (string(e.After.State) != string(e.Post.State) || !strings.Contains(string(e.Post.Version), `"modified_on"`)) {
			t.Errorf("%s %s leaves %s with %s, asked for %s", tc.action, tc.members, e.Post.State, e.Post.Version, e.After.State)
		}
		if tc.action != "create" && !strings.Contains(string(e.Before.Version), `"modified_on"`) {
			t.Errorf("%s %s found %+v", tc.action, tc.members, e.Before)
		}
	}
}

// TestDNSUndoBasisOfARefusedUndo: a name in use can hold the undo off right
// after the change, and what that refusal advises makes it possible later. It
// then hits what was there from the start, and that is stored.
func TestDNSUndoBasisOfARefusedUndo(t *testing.T) {
	r := newDNSRig(t)
	r.names.set(dnsInUse(dnsPanel))
	made := r.do("create", `"name":"*.example.com","type":"A","content":"203.0.113.10"`)
	id := dnsDecode[RecordResult](t, made.Output).Record.ID
	undo := func() (records.Report, error) {
		t.Helper()
		env := r.h.env("")
		env.Names = r.names
		d, err := readDomain(t.Context(), env, r.elsewhere(), "example.com", false)
		if err != nil {
			t.Fatal(err)
		}
		rec, err := d.find(id)
		if err != nil {
			t.Fatal(err)
		}
		return records.Examine(d.Zone, records.Change{Name: rec.Name, Before: &rec, Undo: true})
	}
	_, err := undo()
	if e := apWantCode(t, err, errcode.CloudflareRecordLocked); !strings.Contains(e.Detail, "add the same record for the name itself first") {
		t.Fatalf("the undo right after the change: %s", e.Detail)
	}
	r.do("create", `"name":"panel.example.com","type":"A","content":"203.0.113.10"`)
	rep, err := undo()
	if err != nil || len(rep.Findings) == 0 {
		t.Fatalf("the undo after that: %+v, %v; want guards that fail", rep, err)
	}
	stored := dnsDecode[undoBasis](t, r.effect(made.ID).After.Version).Hits
	for _, f := range rep.Findings {
		for _, key := range f.Keys {
			if !slices.Contains(stored, key) {
				t.Errorf("%s was there from the start, and only %v is stored", key, stored)
			}
		}
	}
}

// TestDNSUndoOfALostEdit: the undo of an edit writes no record that is gone,
// which somebody else can have deleted for a reason.
func TestDNSUndoOfALostEdit(t *testing.T) {
	r := newDNSRig(t)
	id := r.add(fake.Record{Type: "A", Name: "www.example.com", Content: "203.0.113.10"})[0]
	pv := r.mustPlan("update", fmt.Sprintf(`"record":%q,"name":"www.example.com","ttl":300`, id))
	r.srv.Cloud().Fail(http.MethodPatch, r.path("/dns_records/"+id), cloudfake.Fault{LoseResponse: true})
	cv, err := r.apply(pv)
	if err != nil || cv.State != core.StateNeedsRepair {
		t.Fatalf("an edit without an answer: %s", dnsOutcome(cv, err))
	}
	if err := r.elsewhere().DeleteDNSRecord(t.Context(), r.zone, id); err != nil {
		t.Fatal(err)
	}
	r.h.clock.Advance(11 * time.Minute)
	before := len(r.writes())

	// There is nothing left that could be taken back, so the change can only end as it is.
	resolve := func(resolution string) error {
		_, err := r.eng.Resolve(t.Context(), acAdmin, cv.ID, 1, core.ResolveRequest{Resolution: resolution})
		return err
	}
	if err := resolve(core.ResolutionReconcile); dnsCode(err) != errcode.InvalidInput {
		t.Errorf("reconciled with a record that is gone: %v, want %s", err, errcode.InvalidInput)
	}
	if err := resolve(core.ResolutionAccept); err != nil {
		t.Fatal(err)
	}
	if v := acUndo(t, r.eng, cv.ID); v.State != core.StateKept || r.locks(cv.ID) != nil {
		t.Errorf("the change ends %s with the locks %v, want it kept", dnsOutcome(v, nil), r.locks(cv.ID))
	}

	// The record can also go right before the inverse.
	e := r.effect(cv.ID)
	gone := core.Effect{Kind: core.EffectModify, Resource: e.Resource, Before: e.Before, Post: &core.StateDoc{State: json.RawMessage("null")}}
	_, err = r.c.recordUpdate().Handler.Inverse(t.Context(), r.h.env(cv.ID), gone)
	if e := apWantCode(t, err, errcode.CloudConflict); e.Detail != "the record is gone; nothing is left to undo" || !core.IsDefinite(err) {
		t.Errorf("the inverse of an edit whose record is gone: %v", err)
	}
	if got := r.writes()[before:]; len(got) != 0 {
		t.Errorf("wrote %v", got)
	}
}

// TestDNSInverseWritesNothing: an inverse that does not come to its write says
// so, and the undo can be asked for again.
func TestDNSInverseWritesNothing(t *testing.T) {
	r := newDNSRig(t)
	cv := r.do("create", `"name":"www.example.com","type":"A","content":"203.0.113.10"`)
	v := r.effect(cv.ID)
	e := core.Effect{ChangeID: v.ChangeID, Seq: v.Seq, Kind: v.Kind, Resource: v.Resource, Before: v.Before, After: v.After, Post: v.Post, State: v.State}
	inverse := func() error {
		_, err := r.c.recordCreate().Handler.Inverse(t.Context(), r.h.env(cv.ID), e)
		return err
	}

	r.c.gate <- struct{}{} // another change is being written
	done := make(chan struct{})
	var err error
	go func() {
		defer close(done)
		err = inverse()
	}()
	r.waiting(1, &applying{done: done})
	r.h.clock.Advance(10 * time.Second)
	dnsWait(t, "the end of the inverse", done)
	if dnsCode(err) != errcode.LockHeld || !core.IsDefinite(err) {
		t.Errorf("behind another change: %v, want a definite %s", err, errcode.LockHeld)
	}
	<-r.c.gate

	r.down(http.MethodGet, "")
	if err := inverse(); dnsCode(err) != errcode.CloudUnavailable || !core.IsDefinite(err) {
		t.Errorf("while the domain cannot be read: %v, want a definite %s", err, errcode.CloudUnavailable)
	}
	if got := r.writes(); len(got) != 1 {
		t.Errorf("requests %v, want the creation alone", got)
	}
	r.undo(cv.ID)
}

// TestDNSObserveLost: a creation whose answer was lost is found by its kind and
// name, and then by the marker, or by its value when the comment had no room
// for that.
func TestDNSObserveLost(t *testing.T) {
	r := newDNSRig(t)
	long := strings.Repeat("x", 80)
	lost := func(members string, f cloudfake.Fault) core.ChangeView {
		t.Helper()
		pv := r.mustPlan("create", members)
		r.srv.Cloud().Fail(http.MethodPost, r.path("/dns_records"), f)
		cv, err := r.apply(pv)
		if err != nil || cv.State != core.StateNeedsRepair {
			t.Fatalf("%s: %s", members, dnsOutcome(cv, err))
		}
		return cv
	}
	stored := cloudfake.Fault{LoseResponse: true}
	observe := func(cv core.ChangeView) (matches int, resource string) {
		t.Helper()
		got, err := r.eng.Observe(context.Background(), acAdmin, cv.ID, 1)
		if err != nil {
			t.Fatal(err)
		}
		o := got.Observation
		if o.Matches == 0 && string(o.Current.State) != "null" || o.Matches == 1 && string(o.Current.State) != string(got.Effect.After.State) || o.Matches > 1 && len(o.Candidates) != o.Matches {
			t.Errorf("%s: observed %+v of %+v", cv.ID, o, got.Effect)
		}
		return o.Matches, o.Resource
	}
	last := func() string {
		list := r.srv.Records(r.zone)
		return "cloudflare.record:" + r.zone + "/" + list[len(list)-1].ID
	}

	marked := lost(`"name":"www.example.com","type":"A","content":"203.0.113.10","comment":"note"`, stored)
	if n, at := observe(marked); n != 1 || at != last() {
		t.Errorf("by its marker: %d matches at %s, want %s", n, at, last())
	}
	plain := lost(fmt.Sprintf(`"name":"mx.example.com","type":"MX","content":"mx.example.net","priority":10,"comment":%q`, long), stored)
	if n, at := observe(plain); n != 1 || at != last() {
		t.Errorf("by its value: %d matches at %s, want %s", n, at, last())
	}
	// Records that differ in what finds it are others.
	r.add(
		fake.Record{Type: "MX", Name: "mx.example.com", Content: "mx.example.net", Priority: 20, Comment: long},
		fake.Record{Type: "TXT", Name: "mx.example.com", Content: `"mx.example.net"`, Comment: long},
		fake.Record{Type: "A", Name: "www.example.com", Content: "203.0.113.10", Comment: "darkpanel:01J00000000000000000000R09"},
	)
	if n, _ := observe(marked); n != 1 {
		t.Errorf("beside a record of another marker: %d matches", n)
	}
	if n, _ := observe(plain); n != 1 {
		t.Errorf("beside a record of another priority: %d matches", n)
	}
	r.add(fake.Record{Type: "MX", Name: "mx.example.com", Content: "mx.example.net", Priority: 10})
	if n, _ := observe(plain); n != 2 {
		t.Errorf("beside the same record: %d matches, want 2", n)
	}
	// The undo of a deletion makes a record as well. The name of a delegated
	// part of an address range has a slash.
	id := r.add(fake.Record{Type: "NS", Name: "0/25.example.com", Content: "ns1.example.net"})[0]
	gone := r.do("delete", fmt.Sprintf(`"record":%q,"name":"0/25.example.com"`, id))
	r.srv.Cloud().Fail(http.MethodPost, r.path("/dns_records"), stored)
	if v := acUndo(t, r.eng, gone.ID); v.State != core.StateNeedsRepair {
		t.Fatalf("an undo without an answer: %s", dnsOutcome(v, nil))
	}
	if got, err := r.eng.Observe(t.Context(), acAdmin, gone.ID, 1); err != nil || got.Observation.Matches != 1 || got.Observation.Resource != last() {
		t.Errorf("the record that a lost undo made: %+v, %v; want %s", got.Observation, err, last())
	}

	never := lost(`"name":"api.example.com","type":"A","content":"203.0.113.10"`, cloudfake.Fault{Status: http.StatusBadGateway})
	if n, _ := observe(never); n != 0 {
		t.Errorf("one that was never made: %d matches", n)
	}
	if e := r.effect(marked.ID); e.State != core.EffectUnresolved || !strings.HasPrefix(e.Resource, "cloudflare.record:?"+r.zone+"/A/www.example.com/darkpanel:") {
		t.Errorf("the effect of a lost creation: %+v", e)
	}
}
