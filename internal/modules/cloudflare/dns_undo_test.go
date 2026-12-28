package cloudflare

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"reflect"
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

// undoRefused asks for an undo that has to be refused, and tells why. The change
// and its effect have to stay as they were.
func (r *dnsRig) undoRefused(changeID string) string {
	r.Helper()
	change := func() any {
		v, err := r.eng.Change(context.Background(), changeID)
		if err != nil {
			r.Fatal(err)
		}
		return []any{v, r.effect(changeID)}
	}
	was := change()
	_, err := r.eng.Undo(context.Background(), acAdmin, changeID, nil)
	if err == nil {
		r.Fatalf("the undo of %s is not refused", changeID)
	}
	if now := change(); !reflect.DeepEqual(now, was) {
		r.Errorf("the refused undo leaves\n%+v\nof\n%+v", now, was)
	}
	return string(errcode.From(err).Code) + ": " + errcode.From(err).Detail
}

// recordID is the id of the record that the change made or found.
func (r *dnsRig) recordID(changeID string) string {
	r.Helper()
	_, id, err := recordOf(r.effect(changeID).Resource)
	if err != nil {
		r.Fatal(err)
	}
	return id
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
	cv := r.applyLost(r.mustPlan("update", fmt.Sprintf(`"record":%q,"name":"www.example.com","ttl":300`, id)), http.MethodPatch, "/dns_records/"+id)
	if err := r.elsewhere().DeleteDNSRecord(t.Context(), r.zone, id); err != nil {
		t.Fatal(err)
	}
	before := len(r.writes())

	// There is nothing left that could be taken back, so the change can only end as it is.
	if err := r.resolve(cv.ID, core.ResolutionReconcile); dnsCode(err) != errcode.InvalidInput {
		t.Errorf("reconciled with a record that is gone: %v, want %s", err, errcode.InvalidInput)
	}
	if err := r.resolve(cv.ID, core.ResolutionAccept); err != nil {
		t.Fatal(err)
	}
	if got := r.repair(cv.ID); got != core.StateKept || r.locks(cv.ID) != nil {
		t.Errorf("the change ends %s with the locks %v, want it kept", got, r.locks(cv.ID))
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

// TestDNSInverseChecksAgain: what comes between the check of an undo and its
// write refuses it as well. The change then holds the name, and says what a
// person can do all the same.
func TestDNSInverseChecksAgain(t *testing.T) {
	for name, way := range map[string]func(r *dnsRig, changeID, mx string){
		"take it back and repair": func(r *dnsRig, changeID, mx string) {
			if err := r.elsewhere().DeleteDNSRecord(t.Context(), r.zone, mx); err != nil {
				t.Fatal(err)
			}
			if got := r.repair(changeID); got != core.StateReverted || len(r.srv.Records(r.zone)) != 0 {
				t.Errorf("the repair ends %s with %+v", got, r.srv.Records(r.zone))
			}
		},
		"release and override": func(r *dnsRig, changeID, _ string) {
			if _, err := r.eng.Release(t.Context(), acAdmin, changeID, "mail does not matter here", nil); err != nil {
				t.Fatal(err)
			}
			r.do("delete", fmt.Sprintf(`"record":%q,"name":"api.example.com","overrides":["cloudflare.mail"]`, r.recordID(changeID)))
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newDNSRig(t)
			cv := r.do("create", `"name":"api.example.com","type":"A","content":"203.0.113.10"`)
			before := len(r.writes())
			release := r.toCheck(func() {
				if _, err := r.eng.Undo(t.Context(), acAdmin, cv.ID, nil); err != nil {
					t.Fatal(err)
				}
			})
			mx := r.add(fake.Record{Type: "MX", Name: "example.com", Content: "api.example.com", Priority: 10})[0]
			release()
			got := dnsOutcome(r.settled(cv.ID, core.StateUndoing), nil)
			if want := "needs_repair: core.needs_repair: the undo stopped at effect 1 (" + r.effect(cv.ID).Resource + "), which is made: example.com has changed since: " +
				"api.example.com receives the mail of example.com and would have no address; take back what changed and repair this change, " +
				"or release it and use Delete on the DNS page, where this can be overridden"; got != want {
				t.Errorf("%s\nwant %s", got, want)
			}
			if got := r.writes()[before:]; !slices.Equal(got, []string{"DELETE /zones/{zone}/dns_records/" + strings.Repeat("0", 32)}) {
				t.Errorf("sent %v, want only the question whether the token may write", got)
			}
			way(r, cv.ID, mx)
		})
	}
}

// TestDNSInverseBesideAnother: a record that comes to the name after the check
// keeps the old one away. The change locks the name, so only Cloudflare's own
// page can remove that one.
func TestDNSInverseBesideAnother(t *testing.T) {
	r := newDNSRig(t)
	id := r.add(fake.Record{Type: "A", Name: "api.example.com", Content: "203.0.113.10"})[0]
	cv := r.do("delete", fmt.Sprintf(`"record":%q,"name":"api.example.com"`, id))
	release := r.toCheck(func() {
		if _, err := r.eng.Undo(t.Context(), acAdmin, cv.ID, nil); err != nil {
			t.Fatal(err)
		}
	})
	other := r.add(fake.Record{Type: "CNAME", Name: "api.example.com", Content: "x.example.net"})[0]
	release()
	if got, want := dnsOutcome(r.settled(cv.ID, core.StateUndoing), nil), "which is made: api.example.com has a CNAME record; delete it or change it first; "+
		"settle that at Cloudflare and repair this change, or release it"; !strings.HasSuffix(got, want) {
		t.Errorf("%s\nwant it to end with %s", got, want)
	}
	if err := r.elsewhere().DeleteDNSRecord(t.Context(), r.zone, other); err != nil {
		t.Fatal(err)
	}
	if got := r.repair(cv.ID); got != core.StateReverted {
		t.Errorf("the repair ends %s", got)
	}
}

// TestDNSObserveLost: a creation whose answer was lost is found by its kind and
// name, and then by the marker, or by its value when the comment had no room
// for that.
func TestDNSObserveLost(t *testing.T) {
	r := newDNSRig(t)
	long := strings.Repeat("x", 80)
	lost := func(members string) core.ChangeView {
		t.Helper()
		return r.applyLost(r.mustPlan("create", members), http.MethodPost, "/dns_records")
	}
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
		if marked := strings.Contains(got.Effect.Resource, "/darkpanel:"); o.Matches == 1 && o.Exclusive != marked {
			t.Errorf("%s: the record is no other's: %t, want %t", got.Effect.Resource, o.Exclusive, marked)
		}
		return o.Matches, o.Resource
	}
	last := func() string {
		list := r.srv.Records(r.zone)
		return "cloudflare.record:" + r.zone + "/" + list[len(list)-1].ID
	}

	marked := lost(`"name":"www.example.com","type":"A","content":"203.0.113.10","comment":"note"`)
	if n, at := observe(marked); n != 1 || at != last() {
		t.Errorf("by its marker: %d matches at %s, want %s", n, at, last())
	}
	plain := lost(fmt.Sprintf(`"name":"mx.example.com","type":"MX","content":"mx.example.net","priority":10,"comment":%q`, long))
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
	r.undoLost(gone.ID, http.MethodPost, "/dns_records")
	if got, err := r.eng.Observe(t.Context(), acAdmin, gone.ID, 1); err != nil || got.Observation.Matches != 1 || got.Observation.Resource != last() {
		t.Errorf("the record that a lost undo made: %+v, %v; want %s", got.Observation, err, last())
	}

	r.srv.Cloud().Fail(http.MethodPost, r.path("/dns_records"), cloudfake.Fault{Status: http.StatusBadGateway})
	never, err := r.apply(r.mustPlan("create", `"name":"api.example.com","type":"A","content":"203.0.113.10"`))
	if err != nil || never.State != core.StateNeedsRepair {
		t.Fatalf("a creation that failed: %s", dnsOutcome(never, err))
	}
	if n, _ := observe(never); n != 0 {
		t.Errorf("one that was never made: %d matches", n)
	}
	if e := r.effect(marked.ID); e.State != core.EffectUnresolved || !strings.HasPrefix(e.Resource, "cloudflare.record:?"+r.zone+"/A/www.example.com/darkpanel:") {
		t.Errorf("the effect of a lost creation: %+v", e)
	}
}

// TestDNSUndoCheck: what came after a change refuses its undo before anything
// is claimed, so the change stays as it was.
func TestDNSUndoCheck(t *testing.T) {
	address := fake.Record{Type: "A", Name: "api.example.com", Content: "203.0.113.10", TTL: 300}
	const (
		create  = `"name":"api.example.com","type":"A","content":"203.0.113.10"`
		gone    = "cloud.conflict: the record is gone; nothing is left to undo"
		changed = "cloud.conflict: the record is no longer as this change left it: it was changed again, here or at Cloudflare"
		used    = "cloudflare.record_locked: agents.example.com is in use by the agent of vps-1"
	)
	remove := func(r *dnsRig, id string) {
		if err := r.elsewhere().DeleteDNSRecord(t.Context(), r.zone, id); err != nil {
			t.Fatal(err)
		}
	}
	for name, tc := range map[string]struct {
		was             fake.Record // the record that is changed or deleted
		action, members string
		since           func(r *dnsRig, id string) // id is that of the changed record
		want            string
	}{
		"the new record is gone": {action: "create", members: create, since: remove, want: gone},
		"the new record was changed": {action: "create", members: create, want: changed,
			since: func(r *dnsRig, id string) { r.edit(id, func(rec *records.Record) { rec.TTL = 60 }) }},
		"the edited record is gone": {address, "update", `"ttl":60`, remove, gone},
		"the comment of the edited record was changed": {address, "update", `"ttl":60`,
			func(r *dnsRig, id string) { r.edit(id, func(rec *records.Record) { rec.Comment = "mine" }) }, changed},
		"another record keeps the deleted one away": {address, "delete", "",
			func(r *dnsRig, _ string) {
				r.add(fake.Record{Type: "CNAME", Name: "api.example.com", Content: "x.example.net"})
			},
			"cloud.conflict: api.example.com has a CNAME record; delete it or change it first"},
		"another record keeps the old name": {address, "update", `"newName":"web.example.com"`,
			func(r *dnsRig, _ string) {
				r.add(fake.Record{Type: "CNAME", Name: "api.example.com", Content: "x.example.net"})
			},
			"cloud.conflict: api.example.com has a CNAME record; delete it or change it first"},
		"somebody made the deleted record again": {address, "delete", "", func(r *dnsRig, _ string) { r.add(address) },
			"cloud.conflict: the same record exists already"},
		"the quota is used up": {address, "delete", "",
			func(r *dnsRig, _ string) {
				r.add(fake.Record{Type: "TXT", Name: "txt.example.com", Content: `"x"`})
				r.srv.EditZone(r.zone, func(z *fake.Zone) { z.Quota = 1 })
			},
			"cloudflare.record_quota: example.com holds 1 of 1 records"},
		"the domain is no longer active": {action: "create", members: create,
			since: func(r *dnsRig, _ string) { r.srv.EditZone(r.zone, func(z *fake.Zone) { z.Status = "moved" }) },
			want:  "cloudflare.record_locked: example.com is not active at Cloudflare (moved); its records are shown only"},
		"the new record gives a name in use its address": {action: "create", members: `"name":"agents.example.com","type":"A","content":"203.0.113.10"`,
			since: func(r *dnsRig, _ string) { r.names.set(dnsInUse(dnsAgents)) },
			want:  used + ", and this change would take its address away; " + dnsAgents.Advice},
		"the old record would put a name in use behind the proxy": {fake.Record{Type: "A", Name: "agents.example.com", Content: "203.0.113.10", Proxied: true},
			"update", `"proxied":false,"overrides":["cloudflare.origin"]`, func(r *dnsRig, _ string) { r.names.set(dnsInUse(dnsAgents)) },
			used + ", which cannot pass Cloudflare's proxy; " + dnsAgents.Advice},
		"a source of names in use cannot be read": {action: "create", members: create,
			since: func(r *dnsRig, _ string) { r.names.set(core.UsedNames{Unread: []string{"the DERP module"}}) },
			want:  "cloudflare.record_locked: Darkpanel cannot read which names the DERP module uses, so it changes no record; the controller's log says why"},
		"mail goes to the new address": {action: "create", members: create,
			since: func(r *dnsRig, _ string) {
				r.add(fake.Record{Type: "MX", Name: "example.com", Content: "api.example.com", Priority: 10})
			},
			want: "cloud.conflict: example.com has changed since: api.example.com receives the mail of example.com and would have no address; use Delete on the DNS page, where this can be overridden"},
		"mail goes to the new name": {address, "update", `"newName":"web.example.com"`,
			func(r *dnsRig, _ string) {
				r.add(fake.Record{Type: "MX", Name: "exam\u202eple.example.com", Content: "web.example.com", Priority: 10})
			},
			`cloud.conflict: example.com has changed since: web.example.com receives the mail of exam\u202eple.example.com and would have no address; use Edit on the DNS page, where this can be overridden`},
		"the deleted record takes a name from a wildcard": {fake.Record{Type: "TXT", Name: "api.example.com", Content: `"x"`}, "delete", "",
			func(r *dnsRig, _ string) {
				r.add(fake.Record{Type: "A", Name: "*.example.com", Content: "203.0.113.10"})
			},
			"cloud.conflict: example.com has changed since: api.example.com is answered by *.example.com today. With this record it has no address; use Add record on the DNS page, where this can be overridden"},
		"the same for a kind that nobody can add here": {fake.Record{Type: "TLSA", Name: "api.example.com", Content: "3 1 1 ABCD",
			Data: `{"certificate":"ABCD","matching_type":1,"selector":1,"usage":3}`}, "delete", "",
			func(r *dnsRig, _ string) {
				r.add(fake.Record{Type: "A", Name: "*.example.com", Content: "203.0.113.10"})
			},
			"cloud.conflict: example.com has changed since: api.example.com is answered by *.example.com today. With this record it has no address; add the record at Cloudflare, since the DNS page has no form for TLSA records"},
		"the token may only read": {action: "create", members: create,
			since: func(r *dnsRig, _ string) { r.srv.SetPermissions(fake.PermZoneRead, fake.PermDNSRead) },
			want: "cloudflare.record_locked: the stored token may not change records of example.com; " +
				"add DNS: Edit to it at Cloudflare, where its value stays the same, or connect a better one"},
		"Cloudflare is down": {action: "create", members: create, since: func(r *dnsRig, _ string) { r.down(http.MethodGet, "/dns_records") },
			want: "cloud.unavailable: Cloudflare did not answer in time"},
		"the account is disconnected": {action: "create", members: create,
			since: func(r *dnsRig, _ string) {
				cfWrite(t, r.h.db, func(ctx context.Context, tx *sql.Tx) error { return deleteAccount(ctx, tx, acAccountChange) })
			},
			want: "cloud.not_connected: no Cloudflare account is connected"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newDNSRig(t)
			members := tc.members
			if tc.action != "create" {
				members = strings.TrimSuffix(fmt.Sprintf(`"record":%q,"name":%q,%s`, r.add(tc.was)[0], tc.was.Name, members), ",")
			}
			cv := r.do(tc.action, members)
			tc.since(r, r.recordID(cv.ID))
			stored := r.srv.Records(r.zone)
			if got := r.undoRefused(cv.ID); got != tc.want {
				t.Errorf("%s\nwant %s", got, tc.want)
			}
			if now := r.srv.Records(r.zone); !slices.Equal(now, stored) {
				t.Errorf("the refused undo leaves the records\n%+v\nof\n%+v", now, stored)
			}
		})
	}
}

// TestDNSUndoCheckBesideTheSame: a record that stood beside the old one from
// the start can have its value by now, and Cloudflare holds no two alike.
func TestDNSUndoCheckBesideTheSame(t *testing.T) {
	for action, members := range map[string]string{"delete": "", "update": `,"content":"203.0.113.12"`} {
		r := newDNSRig(t)
		ids := r.add(
			fake.Record{Type: "A", Name: "api.example.com", Content: "203.0.113.10"},
			fake.Record{Type: "A", Name: "api.example.com", Content: "203.0.113.11"},
		)
		cv := r.do(action, fmt.Sprintf(`"record":%q,"name":"api.example.com"`, ids[0])+members)
		r.edit(ids[1], func(rec *records.Record) { rec.Content = "203.0.113.10" })
		if got, want := r.undoRefused(cv.ID), "cloud.conflict: the same record exists already"; got != want {
			t.Errorf("%s: %s\nwant %s", action, got, want)
		}
	}
}

// TestDNSUndoCheckOfNothing: a change that made nothing leaves nothing to check.
func TestDNSUndoCheckOfNothing(t *testing.T) {
	r := newDNSRig(t)
	for _, effects := range [][]core.Effect{nil, {{Kind: core.EffectCreate, State: core.EffectSkipped}}} {
		if err := r.c.recordCreate().Handler.UndoCheck(t.Context(), r.h.env("c1"), effects); err != nil {
			t.Errorf("of %+v: %v", effects, err)
		}
	}
	if got := r.requests(0); len(got) != 0 {
		t.Errorf("it asks %v", got)
	}
}

// TestDNSUndoOfWhatStoodTogether: records that shared a name before a deletion
// may do so again, unlike one that came since.
func TestDNSUndoOfWhatStoodTogether(t *testing.T) {
	r := newDNSRig(t)
	address := func(content string) fake.Record {
		return fake.Record{Type: "A", Name: "sub.example.com", Content: content}
	}
	ids := r.add(fake.Record{Type: "NS", Name: "sub.example.com", Content: "ns1.example.net"}, address("203.0.113.10"))
	cv := r.do("delete", fmt.Sprintf(`"record":%q,"name":"sub.example.com","overrides":["cloudflare.names"]`, ids[0]))
	v := r.effect(cv.ID)
	made := []core.Effect{{Kind: v.Kind, Resource: v.Resource, Before: v.Before, After: v.After, State: v.State}}
	env := r.h.env(cv.ID)
	env.Names = r.names
	check := func() error { return r.c.recordDelete().Handler.UndoCheck(t.Context(), env, made) }
	if err := check(); err != nil {
		t.Errorf("beside the address that stood there: %v", err)
	}
	r.undo(r.do("delete", fmt.Sprintf(`"record":%q,"name":"sub.example.com"`, ids[1])).ID)
	if err := check(); err != nil {
		t.Errorf("beside the same address under a new id: %v", err)
	}
	r.add(address("203.0.113.11"))
	if e := apWantCode(t, check(), errcode.CloudConflict); e.Detail != "sub.example.com has an A record; delete it or change it first" {
		t.Errorf("beside a new address: %q", e.Detail)
	}
}

// TestDNSUndoCheckWaits: the check before an undo waits for the gate like a
// change, and then as long as a read for Cloudflare. That is less than the
// engine waits before it undoes without an answer.
func TestDNSUndoCheckWaits(t *testing.T) {
	r := newDNSRig(t)
	cv := r.do("create", `"name":"api.example.com","type":"A","content":"203.0.113.10"`)
	undo := func() *applying {
		a := &applying{done: make(chan struct{})}
		go func() {
			defer close(a.done)
			_, a.err = r.eng.Undo(context.Background(), acAdmin, cv.ID, nil)
		}()
		return a
	}
	r.c.gate <- struct{}{} // another change is being written
	a := undo()
	r.waiting(1, a)
	r.h.clock.Advance(10 * time.Second)
	if got := a.end(t); got != "lock.held: another record change is still being written at Cloudflare" {
		t.Errorf("behind another change: %s", got)
	}
	<-r.c.gate

	arrived, release := r.srv.Cloud().Hold(http.MethodGet, r.path("/dns_records"))
	a = undo()
	dnsWait(t, "the question for the records", arrived)
	r.h.clock.Advance(20*time.Second - time.Nanosecond)
	select {
	case <-a.done:
		t.Fatalf("it ended early: %s", a.end(t))
	case <-time.After(20 * time.Millisecond):
	}
	r.h.clock.Advance(time.Nanosecond)
	if a.end(t); dnsCode(a.err) != errcode.CloudUnavailable {
		t.Errorf("without an answer of Cloudflare: %v, want %s", a.err, errcode.CloudUnavailable)
	}
	release()
	r.undo(cv.ID)
}

// TestDNSUndoGuards: an undo hits what the change itself left without asking
// anybody, and is refused for what came to rest on the change.
func TestDNSUndoGuards(t *testing.T) {
	address := func(name string) fake.Record {
		return fake.Record{Type: "A", Name: name, Content: "203.0.113.10", TTL: 1}
	}
	const public = "cloud.conflict: example.com has changed since: 203.0.113.10 becomes public. An undo cannot hide it again; use Edit on the DNS page, where this can be overridden"
	for name, tc := range map[string]struct {
		was             []fake.Record // the first one is changed
		action, members string
		later           string // a creation that comes after the change, a change of the second record, or "" for its deletion at Cloudflare
		want            string // "" when the undo has to work
	}{
		"a first MX record": {action: "create", members: `"name":"example.com","type":"MX","content":"mx.example.net","priority":10`},
		"an SPF text": {was: []fake.Record{{Type: "TXT", Name: "example.com", Content: `"v=spf1 -all"`, TTL: 1}}, action: "update",
			members: `"content":"v=spf1 mx -all","overrides":["cloudflare.mail"]`},
		"the proxy of the only record of an address": {was: []fake.Record{address("shop.example.com")}, action: "update", members: `"proxied":true`},
		"an added address that mail goes to": {was: []fake.Record{address("mail.example.com")}, action: "create",
			members: `"name":"mail.example.com","type":"A","content":"203.0.113.11"`, later: `"name":"example.com","type":"MX","content":"mail.example.com","priority":10`,
			want: "cloud.conflict: example.com has changed since: mail.example.com receives the mail of example.com and would answer another address; use Delete on the DNS page, where this can be overridden"},
		"a second address of a mail server, once the first is gone": {
			was:    []fake.Record{{Type: "MX", Name: "example.com", Content: "mail.example.com", Priority: 10}, address("mail.example.com")},
			action: "create", members: `"name":"mail.example.com","type":"A","content":"203.0.113.11","overrides":["cloudflare.mail"]`,
			want: "cloud.conflict: example.com has changed since: mail.example.com receives the mail of example.com and would have no address; use Delete on the DNS page, where this can be overridden"},
		"the same of a service": {
			was: []fake.Record{{Type: "SRV", Name: "_imap._tcp.example.com", Content: "1 143 mail.example.com", Priority: 10,
				Data: `{"port":143,"priority":10,"target":"mail.example.com","weight":1}`}, address("mail.example.com")},
			action: "create", members: `"name":"mail.example.com","type":"A","content":"203.0.113.11","overrides":["cloudflare.mail"]`,
			want: "cloud.conflict: example.com has changed since: mail.example.com serves _imap._tcp.example.com and would have no address; use Delete on the DNS page, where this can be overridden"},
		"the proxy, once the other record of the address has it too": {was: []fake.Record{address("shop.example.com"), address("api.example.com")}, action: "update",
			members: `"proxied":true`, later: `"proxied":true`, want: public},
		"the proxy, once a new record hides the address": {was: []fake.Record{address("shop.example.com")}, action: "update", members: `"proxied":true`,
			later: `"name":"api.example.com","type":"A","content":"203.0.113.10","proxied":true`, want: public},
	} {
		t.Run(name, func(t *testing.T) {
			r := newDNSRig(t)
			ids := r.add(tc.was...)
			stored := r.srv.Records(r.zone)
			of := func(i int, members string) string {
				return fmt.Sprintf(`"record":%q,"name":%q,%s`, ids[i], tc.was[i].Name, members)
			}
			members := tc.members
			if tc.action == "update" {
				members = of(0, members)
			}
			cv := r.do(tc.action, members)
			switch {
			case tc.want == "":
				r.undo(cv.ID)
				if now := r.srv.Records(r.zone); !slices.Equal(now, stored) {
					t.Errorf("the undo leaves\n%+v\nof\n%+v", now, stored)
				}
				return
			case tc.later == "":
				if err := r.elsewhere().DeleteDNSRecord(t.Context(), r.zone, ids[1]); err != nil {
					t.Fatal(err)
				}
			case strings.Contains(tc.later, `"name"`):
				r.do("create", tc.later)
			default:
				r.do("update", of(1, tc.later))
			}
			if got := r.undoRefused(cv.ID); got != tc.want {
				t.Errorf("%s\nwant %s", got, tc.want)
			}
		})
	}
}

// TestDNSUndoWindow: a later change ends the undo of an earlier one only when
// it touches the same name, and it says that of the same record in its own
// words. Once the later change is undone, the earlier one can be again.
func TestDNSUndoWindow(t *testing.T) {
	r := newDNSRig(t)
	add := func(name, more string) core.ChangeView {
		return r.do("create", fmt.Sprintf(`"name":%q,%s`, name, more))
	}
	const a = `"type":"A","content":"203.0.113.10"`
	first := add("www.example.com", a)
	add("api.example.com", a)
	r.undo(first.ID)

	first = add("mail.example.com", a)
	later := r.do("update", fmt.Sprintf(`"record":%q,"name":"mail.example.com","ttl":300`, r.recordID(first.ID)))
	if got, want := r.undoRefused(first.ID), "cloud.conflict: the record is no longer as this change left it: it was changed again, here or at Cloudflare"; got != want {
		t.Errorf("after a change of the record: %s\nwant %s", got, want)
	}
	r.undo(later.ID)
	r.undo(first.ID)

	first = add("txt.example.com", a)
	later = add("txt.example.com", `"type":"TXT","content":"x"`)
	if got, want := r.undoRefused(first.ID), "core.undo_conflict: lock cloudflare.dns:txt.example.com was taken by a later change, cloudflare.record.create (change "+later.ID+"); undo that one first, or make the change you need instead"; got != want {
		t.Errorf("after a change of another record on the name: %s\nwant %s", got, want)
	}
	r.undo(later.ID)
	r.undo(first.ID)
	if left := r.srv.Records(r.zone); len(left) != 1 || left[0].Name != "api.example.com" {
		t.Errorf("the domain holds %+v, want api.example.com alone", left)
	}
}

// TestDNSUndoBeforeNothing: an edit that changes nothing, however it is typed,
// is no later change. What came before it can still be undone, and to undo the
// edit itself takes nothing from the change that came after it.
func TestDNSUndoBeforeNothing(t *testing.T) {
	r := newDNSRig(t)
	r.add(fake.Record{Type: "MX", Name: "lists.example.com", Content: "mail.example.com", Priority: 10})
	stored := r.srv.Records(r.zone)
	on := r.on("MX", "lists.example.com")
	first := r.do("update", on+`,"priority":20`)
	same := r.do("update", on+`,"content":"Mail.example.com."`)
	r.undo(first.ID)
	if now := r.srv.Records(r.zone); !slices.Equal(now, stored) {
		t.Errorf("the undo leaves %+v of %+v", now, stored)
	}

	first = r.do("update", on+`,"priority":30`)
	later := r.do("update", on+`,"ttl":300`)
	r.undo(same.ID)
	if got, want := r.undoRefused(first.ID), "cloud.conflict: the record is no longer as this change left it: it was changed again, here or at Cloudflare"; got != want {
		t.Errorf("after a later change: %s\nwant %s", got, want)
	}
	r.undo(later.ID)
	r.undo(first.ID)
}

// TestDNSIdleName: the address of a name that only offline hosts dial can be
// corrected with a tick, and that can be taken back at once.
func TestDNSIdleName(t *testing.T) {
	r := newDNSRig(t)
	idle := dnsAgents
	idle.Idle = true
	r.names.set(dnsInUse(idle))
	id := r.add(fake.Record{Type: "A", Name: "agents.example.com", Content: "203.0.113.99"})[0]
	stored := r.srv.Records(r.zone)
	members := fmt.Sprintf(`"record":%q,"name":"agents.example.com","content":"203.0.113.10"`, id)
	const offline = "agents.example.com is in use by the agent of vps-1, now offline. An agent comes back only when this name leads to this controller."
	if pv := r.mustPlan("update", members); len(pv.Guards) != 1 || pv.Guards[0].OK || pv.Guards[0].Message != offline {
		t.Errorf("guards %+v, want one that fails: %s", pv.Guards, offline)
	}
	cv := r.do("update", members+`,"overrides":["cloudflare.names"]`)
	r.undo(cv.ID)
	if now := r.srv.Records(r.zone); !slices.Equal(now, stored) {
		t.Errorf("the undo leaves %+v of %+v", now, stored)
	}
}

// TestDNSUndoNewID: a deletion that was undone brought the record back under
// another id. The changes before the deletion can still be undone, and that of
// its creation removes it.
func TestDNSUndoNewID(t *testing.T) {
	r := newDNSRig(t)
	made := r.do("create", `"name":"api.example.com","type":"A","content":"203.0.113.10","comment":"note"`)
	id := r.recordID(made.ID)
	edited := r.do("update", fmt.Sprintf(`"record":%q,"name":"api.example.com","ttl":300`, id))
	for range 2 {
		r.undo(r.do("delete", fmt.Sprintf(`"record":%q,"name":"api.example.com"`, id)).ID)
		now := r.srv.Records(r.zone)
		if len(now) != 1 || now[0].ID == id {
			t.Fatalf("the undone deletion leaves %+v, want the record under a new id", now)
		}
		id = now[0].ID
	}

	// The new id can also come from a person who settled an undo without an answer.
	gone := r.do("delete", fmt.Sprintf(`"record":%q,"name":"api.example.com"`, id))
	r.undoLost(gone.ID, http.MethodPost, "/dns_records")
	if err := r.resolve(gone.ID, core.ResolutionReconcile); err != nil {
		t.Fatal(err)
	}
	if got := r.repair(gone.ID); got != core.StateReverted {
		t.Fatalf("the repair of the deletion ends %s", got)
	}
	id = r.srv.Records(r.zone)[0].ID
	if v := r.record(id); v.ChangeID != made.ID {
		t.Errorf("the record was made by %q, want %s", v.ChangeID, made.ID)
	}
	r.undo(edited.ID)
	if now := r.srv.Records(r.zone); len(now) != 1 || now[0].ID != id || now[0].TTL != 1 {
		t.Errorf("the undo of the edit leaves %+v, want an automatic TTL", now)
	}
	r.undo(made.ID)
	if now := r.srv.Records(r.zone); len(now) != 0 {
		t.Errorf("the undo of the creation leaves %+v", now)
	}
}

// TestDNSUndoGoneAgain: the record that the undo of a deletion made can be gone
// before anybody has looked at it. The repair then makes it once more, and the
// changes before the deletion follow it there.
func TestDNSUndoGoneAgain(t *testing.T) {
	r := newDNSRig(t)
	made := r.do("create", `"name":"api.example.com","type":"A","content":"203.0.113.10"`)
	gone := r.do("delete", fmt.Sprintf(`"record":%q,"name":"api.example.com"`, r.recordID(made.ID)))
	r.beforeLook(func(id string) error {
		return cmp.Or(r.elsewhere().DeleteDNSRecord(context.Background(), r.zone, id), errors.New("no answer"))
	})
	r.undoUnknown(gone.ID)
	if err := r.resolve(gone.ID, core.ResolutionReconcile); err != nil || r.effect(gone.ID).State != core.EffectMade {
		t.Fatalf("settled: the effect is %s, %v", r.effect(gone.ID).State, err)
	}
	if got := r.repair(gone.ID); got != core.StateReverted || len(r.srv.Records(r.zone)) != 1 {
		t.Fatalf("the repair ends %s with %+v, want the record once more", got, r.srv.Records(r.zone))
	}
	r.undo(made.ID)
	if now := r.srv.Records(r.zone); len(now) != 0 {
		t.Errorf("the undo of the creation leaves %+v", now)
	}
}

// TestPresentRecord: the search for the id a record has now ends, whatever the
// journal says.
func TestPresentRecord(t *testing.T) {
	r := newDNSRig(t)
	at := func(id string) string { return recordResource(r.zone, id) }
	for i, step := range [][2]string{{"a", "b"}, {"b", "c"}, {"d", "d"}} {
		r.journal(fmt.Sprintf("01J0000000000000000000RP%02d", i), "cloudflare.record.delete", core.StateReverted,
			core.Effect{Kind: core.EffectDelete, Resource: at(step[0]), UndoResource: at(step[1]), State: core.EffectUndone})
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for id, want := range map[string]string{"a": "c", "b": "c", "c": "c", "d": "d"} {
		if zone, got, err := presentRecord(ctx, r.h.db.Read(), at(id)); err != nil || zone != r.zone || got != want {
			t.Errorf("%s is %s in %s now, %v; want %s", id, got, zone, err, want)
		}
	}
}

// TestDNSUndoTokenLost: a permission that is taken away between the check of an
// undo and its write leaves a change that says why. The account can be
// connected with a better token, and then the change can be repaired.
func TestDNSUndoTokenLost(t *testing.T) {
	r := newDNSRig(t)
	cv := r.do("create", `"name":"api.example.com","type":"A","content":"203.0.113.10"`)
	look, release := r.srv.Cloud().Hold(http.MethodGet, r.path("/dns_records/"+r.recordID(cv.ID)))
	if _, err := r.eng.Undo(t.Context(), acAdmin, cv.ID, nil); err != nil {
		t.Fatal(err)
	}
	dnsWait(t, "the look at the record after the check", look)
	r.srv.SetPermissions(fake.PermTunnelWrite, fake.PermZoneRead, fake.PermDNSRead)
	release()
	v := r.settled(cv.ID, core.StateUndoing)
	if got, want := dnsOutcome(v, nil), "needs_repair: core.needs_repair: the undo stopped at effect 1 ("+r.effect(cv.ID).Resource+
		"), which is made: the stored token may not do this for example.com; it needs DNS: Edit"; got != want || v.Error.Cause != string(errcode.CloudPermissionMissing) {
		t.Errorf("%s, caused by %s\nwant %s", got, v.Error.Cause, want)
	}

	if _, dv, err := acRun(t, r.eng, "cloudflare.account.disconnect", `{}`); err != nil || dv.State != core.StateCompleted {
		t.Fatalf("disconnecting: %s", dnsOutcome(dv, err))
	}
	r.srv.SetPermissions(fake.PermTunnelWrite, fake.PermZoneRead, fake.PermDNSWrite)
	if _, dv, err := acRun(t, r.eng, "cloudflare.account.connect", acConnectInput(fake.Token)); err != nil || dv.State != core.StateCompleted {
		t.Fatalf("connecting again: %s", dnsOutcome(dv, err))
	}
	if got := r.repair(cv.ID); got != core.StateReverted || r.locks(cv.ID) != nil || len(r.srv.Records(r.zone)) != 0 {
		t.Errorf("the repair ends %s with the locks %v and the records %+v", got, r.locks(cv.ID), r.srv.Records(r.zone))
	}
}
