package coreactions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// fillAudit records a failed login, a controller-side change and an ingested
// agent event, in that order.
func (e *testEnv) fillAudit() {
	e.t.Helper()
	ctx := context.Background()
	if err := e.audit.Record(ctx, core.AuditEntry{
		Actor: "anonymous", Action: "core.auth.login", Version: 1, Phase: "login", Result: "error",
		ErrorCode: "auth.invalid_credentials", Source: "127.0.0.1", At: t0, Input: json.RawMessage(`{"username":"mallory"}`),
	}); err != nil {
		e.t.Fatal(err)
	}
	if err := e.audit.Append(ctx, nil, core.JournalEntry{
		At: t0, Actor: "user:u1", Action: "core.token.create", Version: 1, Phase: "apply", ChangeID: "c1",
		Input: json.RawMessage(`{"name":"ci","scope":"read","nested":{"list":[1,{"deep":true}]}}`), Result: "ok",
	}); err != nil {
		e.t.Fatal(err)
	}
	if err := e.audit.Ingest(ctx, "h1", []core.JournalEntry{{
		Seq: 1, At: t0, Actor: "user:u1", Action: "demo.item.add", Version: 2, Phase: "confirm", ChangeID: "c2",
		Input: json.RawMessage(`{"password":"[redacted]"}`), Result: "ok",
	}}); err != nil {
		e.t.Fatal(err)
	}
}

func TestAuditList(t *testing.T) {
	e := newTestEnv(t)
	e.fillAudit()
	raw, err := e.engine.Read(context.Background(), operator, ref("core.audit.list"), json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"entries":[
		{"id":"00000000000000000000000003","at":"2026-10-17T00:00:00Z","actor":"user:u1","hostId":"h1",
		 "action":"demo.item.add","version":2,"phase":"confirm","changeId":"c2","input":{"password":"[redacted]"},
		 "object":null,"result":"ok","errorCode":null,"source":null},
		{"id":"00000000000000000000000002","at":"2026-10-17T00:00:00Z","actor":"user:u1","hostId":null,
		 "action":"core.token.create","version":1,"phase":"apply","changeId":"c1",
		 "input":{"name":"ci","scope":"read","nested":{"list":[1,{"deep":true}]}},
		 "object":null,"result":"ok","errorCode":null,"source":null},
		{"id":"00000000000000000000000001","at":"2026-10-17T00:00:00Z","actor":"anonymous","hostId":null,
		 "action":"core.auth.login","version":1,"phase":"login","changeId":null,"input":{"username":"mallory"},
		 "object":null,"result":"error","errorCode":"auth.invalid_credentials","source":"127.0.0.1"}
	],"nextBefore":null}`
	if !jsonEqual(t, raw, want) {
		t.Errorf("output = %s\nwant %s", raw, want)
	}
}

func TestAuditListFiltersAndPages(t *testing.T) {
	e := newTestEnv(t)
	e.fillAudit()
	ids := func(l AuditList) []string {
		var out []string
		for _, entry := range l.Entries {
			out = append(out, entry.ID)
		}
		return out
	}
	for _, tt := range []struct {
		name string
		in   AuditListInput
		want []string
		next string
	}{
		{"actor", AuditListInput{Actor: "anonymous"}, []string{"00000000000000000000000001"}, ""},
		{"host", AuditListInput{HostID: "h1"}, []string{"00000000000000000000000003"}, ""},
		{"action", AuditListInput{Action: "core.token.create"}, []string{"00000000000000000000000002"}, ""},
		{"change", AuditListInput{ChangeID: "c1"}, []string{"00000000000000000000000002"}, ""},
		{"first page", AuditListInput{Limit: 2}, []string{"00000000000000000000000003", "00000000000000000000000002"}, "00000000000000000000000002"},
		{"second page", AuditListInput{Limit: 2, Before: "00000000000000000000000002"}, []string{"00000000000000000000000001"}, ""},
	} {
		var got AuditList
		if err := e.read(operator, "core.audit.list", tt.in, &got); err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		next := ""
		if got.NextBefore != nil {
			next = *got.NextBefore
		}
		if g := ids(got); !slices.Equal(g, tt.want) || next != tt.next {
			t.Errorf("%s: ids %v, next %q; want %v, %q", tt.name, g, next, tt.want, tt.next)
		}
	}

	var empty AuditList
	if err := e.read(operator, "core.audit.list", AuditListInput{Actor: "nobody"}, &empty); err != nil {
		t.Fatal(err)
	}
	if empty.Entries == nil || len(empty.Entries) != 0 {
		t.Errorf("entries = %#v, want an empty list", empty.Entries)
	}
}

func TestAuditListLimits(t *testing.T) {
	e := newTestEnv(t)
	for _, raw := range []string{`{"limit":0}`, `{"limit":501}`, `{"limit":-1}`, `{"since":"x"}`} {
		_, err := e.engine.Read(context.Background(), operator, ref("core.audit.list"), json.RawMessage(raw))
		var ce *errcode.Error
		if !errors.As(err, &ce) || ce.Code != errcode.InvalidInput {
			t.Errorf("%s: err = %v, want request.invalid_input", raw, err)
		}
	}
	for _, raw := range []string{`{"limit":1}`, `{"limit":500}`} {
		if _, err := e.engine.Read(context.Background(), operator, ref("core.audit.list"), json.RawMessage(raw)); err != nil {
			t.Errorf("%s: %v", raw, err)
		}
	}
}

// placeModule has one action, now at version 2, that records what only
// admins may read.
type placeModule struct{}

func (placeModule) Manifest() core.Manifest {
	return core.Manifest{ID: "place", Version: 1, Actions: []core.ActionDef{
		core.DefineMutating[NoInput, Empty](core.ActionSpec{Name: "place.item.set", Version: 2, Class: core.ClassIrreversible,
			Side: core.SideAgent, MinScope: core.ScopeAdmin, AdminRecord: true}, probeSet{}),
	}}
}

// TestAuditListHidesAdminRecords: the input of an AdminRecord action, also
// of a version that is gone, is hidden from a caller below admin on the
// entry's host, and the rest of the entry is not.
func TestAuditListHidesAdminRecords(t *testing.T) {
	e := newTestEnv(t, placeModule{})
	ctx := context.Background()
	at := json.RawMessage(`{"place":"here"}`)
	for _, host := range []string{"h1", "h2"} {
		if err := e.audit.Ingest(ctx, host, []core.JournalEntry{
			{Seq: 1, At: t0, Actor: "user:u1", Action: "place.item.set", Version: 1, Phase: "apply", Input: at, Result: "ok"},
			{Seq: 2, At: t0, Actor: "user:u1", Action: "place.item.set", Version: 2, Phase: "apply", Input: at, Result: "ok"},
			{Seq: 3, At: t0, Actor: "user:u1", Action: "place.item.set", Version: 2, Phase: "confirm", Result: "ok"},
			{Seq: 4, At: t0, Actor: "user:u1", Action: "demo.item.add", Version: 1, Phase: "apply", Input: at, Result: "ok"},
		}); err != nil {
			t.Fatal(err)
		}
	}
	inputs := func(p core.Principal) map[string]string {
		var got AuditList
		if err := e.read(p, "core.audit.list", AuditListInput{}, &got); err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, a := range got.Entries {
			if a.Actor != "user:u1" || a.Result != "ok" {
				t.Errorf("entry %+v lost who did it or how it ended", a)
			}
			out[fmt.Sprintf("%s %s/%d %s", *a.HostID, a.Action, a.Version, a.Phase)] = string(a.Input)
		}
		return out
	}
	member := core.Principal{Actor: "user:m", UserID: "m", Source: "127.0.0.1",
		Access: core.Access{Hosts: map[string]core.Scope{"h1": core.ScopeAdmin, "h2": core.ScopeOperate}}}
	fleet := core.Principal{Actor: "token:t", UserID: "u1", TokenID: "t", Source: "127.0.0.1",
		Access: core.Access{Fleet: true, All: core.ScopeRead}}
	for who, c := range map[string]struct {
		p     core.Principal
		shown map[string]bool // the hosts whose records it reads
	}{
		"an admin":                  {operator, map[string]bool{"h1": true, "h2": true}},
		"an admin of h1 alone":      {member, map[string]bool{"h1": true}},
		"an admin's own read token": {fleet, nil},
	} {
		got := inputs(c.p)
		for _, host := range []string{"h1", "h2"} {
			want := `"[redacted]"`
			if c.shown[host] {
				want = string(at)
			}
			for entry, input := range map[string]string{
				"place.item.set/1 apply": want, "place.item.set/2 apply": want, "place.item.set/2 confirm": "null",
				"demo.item.add/1 apply": string(at),
			} {
				if got[host+" "+entry] != input {
					t.Errorf("%s reads the input of %s on %s as %s, want %s", who, entry, host, got[host+" "+entry], input)
				}
			}
		}
	}
}

// The revocation of a token has its id typed, which names nothing.
func TestAuditListAnswersNoIDAsTheObject(t *testing.T) {
	e := newTestEnv(t)
	if err := e.audit.Record(context.Background(), core.AuditEntry{Actor: "user:u1", Action: "core.token.revoke", Version: 1,
		Phase: "apply", Result: "ok", Object: "01ABC", Input: json.RawMessage(`{"id":"01ABC"}`)}); err != nil {
		t.Fatal(err)
	}
	var got AuditList
	if err := e.read(operator, "core.audit.list", AuditListInput{}, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Entries) != 1 || got.Entries[0].Object != nil {
		t.Errorf("got %+v, want one entry without an object", got.Entries)
	}
}

// The name that a deletion's confirmation repeated is part of the same record.
func TestAuditListHidesTheObjectOfAdminRecords(t *testing.T) {
	e := newTestEnv(t, placeModule{})
	if err := e.audit.Record(context.Background(), core.AuditEntry{Actor: "user:u1", Action: "place.item.set", Version: 2,
		Phase: "apply", Result: "ok", Object: "here", Input: json.RawMessage(`{"id":"1"}`)}); err != nil {
		t.Fatal(err)
	}
	reader := core.Principal{Actor: "token:t", UserID: "u1", TokenID: "t", Source: "127.0.0.1", Access: core.Access{Fleet: true, All: core.ScopeRead}}
	for _, c := range []struct {
		who  core.Principal
		want string
	}{{operator, "here"}, {reader, ""}} {
		var got AuditList
		if err := e.read(c.who, "core.audit.list", AuditListInput{}, &got); err != nil {
			t.Fatal(err)
		}
		if len(got.Entries) != 1 || (c.want == "") != (got.Entries[0].Object == nil) || (c.want != "" && *got.Entries[0].Object != c.want) {
			t.Errorf("%s reads %+v, want the object %q", c.who.Actor, got.Entries, c.want)
		}
	}
}
