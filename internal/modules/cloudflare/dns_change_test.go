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

// The names in use of the tests.
var (
	dnsPanel  = core.UsedName{Name: "panel.example.com", User: "the panel", Page: "/hosts/01J/panel", PageTitle: "Panel exposure", Advice: core.AdviceNewAddress, Source: "panel"}
	dnsAgents = core.UsedName{Name: "agents.example.com", User: "the agent of vps-1", Direct: true, Source: core.ModuleIDCore,
		Advice: "enroll it again with another controller address first; to move the controller, change the record on the restored one or at Cloudflare"}
)

func dnsInUse(names ...core.UsedName) core.UsedNames { return core.UsedNames{Names: names} }

func TestDNSScopes(t *testing.T) {
	defs := regDefs(t)
	for _, verb := range []string{"create", "update", "delete"} {
		s := defs["cloudflare.record."+verb].Spec
		if got := core.RequiredScope(s); got != core.ScopeAdmin {
			t.Errorf("%s needs the scope %q, want admin", verb, got)
		}
		// The reads show records and comments to admins only.
		if !s.AdminRecord {
			t.Errorf("whoever may read the change reads what %s recorded", verb)
		}
		// A fresh code would shut out every API token.
		if s.StepUp || s.UndoStepUp || s.TypedConfirmation {
			t.Errorf("%s asks for more than an admin", verb)
		}
		var guards []string
		for _, g := range s.Guards {
			if g.Overridable {
				guards = append(guards, g.ID)
			}
		}
		if want := []string{"cloudflare.mail", "cloudflare.names", "cloudflare.certificates", "cloudflare.origin"}; !slices.Equal(guards, want) {
			t.Errorf("%s: guards that can be overridden: %v, want %v", verb, guards, want)
		}
	}
}

// TestDNSForeignZone: a token can read domains of other accounts, and none of
// them is changed.
func TestDNSForeignZone(t *testing.T) {
	r := newDNSRig(t)
	theirs := r.srv.AddZone("example.org")
	r.srv.EditZone(theirs, func(z *fake.Zone) { z.AccountID = "ffffffffffffffffffffffffffffffff" })
	id := r.srv.AddRecord(theirs, fake.Record{Type: "A", Name: "www.example.org", Content: "203.0.113.10"})
	for _, zone := range []string{theirs, "example.org"} {
		for action, members := range map[string]string{
			"create": `"name":"new.example.org","type":"A","content":"203.0.113.10"`,
			"update": `"name":"www.example.org","record":"` + id + `","ttl":300`,
			"delete": `"name":"www.example.org","record":"` + id + `"`,
		} {
			_, err := r.plan(action, `"zone":"`+zone+`",`+members)
			if e := apWantCode(t, err, errcode.NotFound); e.Detail != "the connected Cloudflare account has no domain "+zone {
				t.Errorf("%s in %s: %q", action, zone, e.Detail)
			}
		}
	}
}

func TestDNSCreateKinds(t *testing.T) {
	r := newDNSRig(t)
	for _, tc := range []struct {
		members string
		line    string
		want    fake.Record // but for its id and its comment
	}{
		{`"name":"WWW.example.com.","type":"A","content":"203.0.113.10","proxied":true`, "A www.example.com -> 203.0.113.10, proxied",
			fake.Record{Type: "A", Name: "www.example.com", Content: "203.0.113.10", TTL: 1, Proxied: true}},
		{`"name":"example.com","type":"AAAA","content":"2001:DB8:0::1","ttl":300`, "AAAA example.com -> 2001:db8::1",
			fake.Record{Type: "AAAA", Name: "example.com", Content: "2001:db8::1", TTL: 300}},
		{`"name":"example.com","type":"MX","content":"mail.example.net","priority":0,"ttl":86400`, "MX example.com -> 0 mail.example.net",
			fake.Record{Type: "MX", Name: "example.com", Content: "mail.example.net", TTL: 86400}},
		{`"name":"none.example.com","type":"MX","content":".","priority":0`, "MX none.example.com -> 0 .",
			fake.Record{Type: "MX", Name: "none.example.com", Content: ".", TTL: 1}},
		{`"name":"txt.example.com","type":"TXT","content":"say \"hi\""`, `TXT txt.example.com -> say "hi"`,
			fake.Record{Type: "TXT", Name: "txt.example.com", Content: `"say \"hi\""`, TTL: 1}},
		{`"name":"example.com","type":"TXT","content":"\"v=spf1 -all\""`, "TXT example.com -> v=spf1 -all",
			fake.Record{Type: "TXT", Name: "example.com", Content: `"v=spf1 -all"`, TTL: 1}},
		{`"name":"_sip._tcp.example.com","type":"SRV","priority":10,"weight":65535,"port":5060,"target":"Sip.example.net"`, "SRV _sip._tcp.example.com -> 10 65535 5060 sip.example.net",
			fake.Record{Type: "SRV", Name: "_sip._tcp.example.com", Content: "65535 5060 sip.example.net", Priority: 10, TTL: 1,
				Data: `{"port":5060,"priority":10,"target":"sip.example.net","weight":65535}`}},
		{`"name":"_imap._tcp.example.com","type":"SRV","priority":0,"weight":0,"port":0,"target":"."`, "SRV _imap._tcp.example.com -> 0 0 0 .",
			fake.Record{Type: "SRV", Name: "_imap._tcp.example.com", Content: "0 0 .", TTL: 1, Data: `{"port":0,"priority":0,"target":".","weight":0}`}},
		{`"name":"example.com","type":"CAA","tag":"issue","value":"letsencrypt.org"`, `CAA example.com -> 0 issue "letsencrypt.org"`,
			fake.Record{Type: "CAA", Name: "example.com", Content: `0 issue "letsencrypt.org"`, TTL: 1, Data: `{"flags":0,"tag":"issue","value":"letsencrypt.org"}`}},
		{`"name":"example.com","type":"CAA","flags":128,"tag":"iodef","value":"mailto:ca@example.com"`, `CAA example.com -> 128 iodef "mailto:ca@example.com"`,
			fake.Record{Type: "CAA", Name: "example.com", Content: `128 iodef "mailto:ca@example.com"`, TTL: 1, Data: `{"flags":128,"tag":"iodef","value":"mailto:ca@example.com"}`}},
		{`"name":"sub.example.com","type":"NS","content":"ns1.example.net"`, "NS sub.example.com -> ns1.example.net",
			fake.Record{Type: "NS", Name: "sub.example.com", Content: "ns1.example.net", TTL: 1}},
		{`"name":"*.example.com","type":"CNAME","content":"Shop.example.net."`, "CNAME *.example.com -> shop.example.net",
			fake.Record{Type: "CNAME", Name: "*.example.com", Content: "shop.example.net", TTL: 1}},
	} {
		pv := r.mustPlan("create", tc.members)
		if len(pv.Diff) == 0 || pv.Diff[0] != (core.DiffLine{Op: "+", Text: tc.line}) || len(pv.Guards) != 0 {
			t.Errorf("%s: plan %+v with the guards %+v, want + %s first", tc.members, pv.Diff, pv.Guards, tc.line)
		}
		cv, err := r.apply(pv)
		if err != nil || cv.State != core.StateCompleted {
			t.Errorf("%s: %s", tc.members, dnsOutcome(cv, err))
			continue
		}
		stored := r.srv.Records(r.zone)
		got := stored[len(stored)-1]
		tc.want.ID, tc.want.Comment = got.ID, "darkpanel:"+cv.ID
		if got != tc.want {
			t.Errorf("%s: stored\n%+v\nwant\n%+v", tc.members, got, tc.want)
		}
		out := dnsDecode[RecordResult](t, cv.Output)
		if listed := r.record(got.ID); out.Zone.ID != r.zone || listed.ChangeID != cv.ID || listed.Comment != "" || out.Record.text() != listed.text() {
			t.Errorf("%s: answers %s of %s, listed as %s", tc.members, out.Record.text(), out.Zone.Name, listed.text())
		}
		e := r.effect(cv.ID)
		if e.Kind != core.EffectCreate || e.State != core.EffectMade || e.Resource != "cloudflare.record:"+r.zone+"/"+got.ID {
			t.Errorf("%s: effect %+v", tc.members, e)
		}
	}

	const second = `"name":"example.com","type":"TXT","content":"v=spf1 mx -all"`
	if pv := r.mustPlan("create", second); len(pv.Guards) != 1 || pv.Guards[0].ID != "cloudflare.mail" || pv.Guards[0].OK || !pv.Guards[0].Overridable {
		t.Errorf("a second SPF text: guards %+v, want cloudflare.mail to fail", pv.Guards)
	}
	_, err := r.plan("create", `"name":"www.example.com","type":"A","content":"203.0.113.10","proxied":true`)
	if e := apWantCode(t, err, errcode.InvalidInput); e.Detail != "the same record exists already" || e.Fields[0].Path != "/name" {
		t.Errorf("the same record again: %+v", e)
	}
}

// TestDNSComment: the marker that finds a record stands behind its comment
// where Cloudflare takes both, and an edit keeps it.
func TestDNSComment(t *testing.T) {
	r := newDNSRig(t)
	add := func(name, comment string) (id, marker string) {
		t.Helper()
		cv := r.do("create", fmt.Sprintf(`"name":%q,"type":"A","content":"203.0.113.10","comment":%q`, name, comment))
		return dnsDecode[RecordResult](t, cv.Output).Record.ID, "darkpanel:" + cv.ID
	}
	stored := func(id string) string {
		for _, rec := range r.srv.Records(r.zone) {
			if rec.ID == id {
				return rec.Comment
			}
		}
		return "no record"
	}
	fits, tooLong := strings.Repeat("x", 100-1-36), strings.Repeat("x", 100-36)
	bare, bareMarker := add("bare.example.com", "")
	noted, notedMarker := add("noted.example.com", "  mail relay ")
	full, fullMarker := add("full.example.com", fits)
	long, _ := add("long.example.com", tooLong)
	theirs := r.add(fake.Record{Type: "A", Name: "theirs.example.com", Content: "203.0.113.10", Comment: "note " + bareMarker})[0]
	for _, tc := range []struct{ id, stored, shown string }{
		{bare, bareMarker, ""},
		{noted, "mail relay " + notedMarker, "mail relay"},
		{full, fits + " " + fullMarker, fits},
		{long, tooLong, tooLong},
	} {
		if got := stored(tc.id); got != tc.stored || r.record(tc.id).Comment != tc.shown {
			t.Errorf("comment %q, shown %q; want %q and %q", got, r.record(tc.id).Comment, tc.stored, tc.shown)
		}
	}

	for _, tc := range []struct{ id, name, comment, want string }{
		{bare, "bare.example.com", "now with a note", "now with a note " + bareMarker},
		{noted, "noted.example.com", "", notedMarker},
		{full, "full.example.com", tooLong, tooLong},
		{long, "long.example.com", "short", "short"}, // it had no marker to keep
		{theirs, "theirs.example.com", "mine", "mine"},
	} {
		r.do("update", fmt.Sprintf(`"record":%q,"name":%q,"comment":%q`, tc.id, tc.name, tc.comment))
		if got := stored(tc.id); got != tc.want {
			t.Errorf("%s edited to %q: stored %q, want %q", tc.name, tc.comment, got, tc.want)
		}
	}
	// The TTL of a record leaves its comment alone.
	r.do("update", fmt.Sprintf(`"record":%q,"name":"bare.example.com","ttl":300`, bare))
	if got := stored(bare); got != "now with a note "+bareMarker {
		t.Errorf("after a change of the TTL: %q", got)
	}
}

func TestDNSUpdateSendsChangedFields(t *testing.T) {
	r := newDNSRig(t)
	r.srv.EditZone(r.zone, func(z *fake.Zone) { z.TagQuota = 5 })
	for _, tc := range []struct {
		from    fake.Record
		members string
		body    string
	}{
		{fake.Record{Type: "A", Name: "a.example.com", Content: "203.0.113.10", TTL: 300, Tags: "team:web", Comment: "x"}, `"content":"203.0.113.11"`, `{"content":"203.0.113.11"}`},
		{fake.Record{Type: "A", Name: "b.example.com", Content: "203.0.113.10", TTL: 300, Tags: "team:web"}, `"proxied":true`, `{"proxied":true,"ttl":1}`},
		{fake.Record{Type: "A", Name: "c.example.com", Content: "203.0.113.10", Proxied: true}, `"proxied":false,"ttl":60,"overrides":["cloudflare.origin"]`, `{"proxied":false,"ttl":60}`},
		{fake.Record{Type: "AAAA", Name: "d.example.com", Content: "2001:db8::1"}, `"newName":"D2.example.com","ttl":1`, `{"name":"d2.example.com"}`},
		{fake.Record{Type: "CNAME", Name: "e.example.com", Content: "x.example.net"}, `"content":"y.example.net","comment":"moved"`, `{"comment":"moved","content":"y.example.net"}`},
		{fake.Record{Type: "MX", Name: "f.example.com", Content: "mx.example.net", Priority: 10}, `"priority":0`, `{"priority":0}`},
		{fake.Record{Type: "SRV", Name: "_a._tcp.example.com", Content: "1 2 x.example.net", Priority: 3, Data: `{"port":2,"priority":3,"target":"x.example.net","weight":1}`}, `"weight":7`,
			`{"data":{"port":2,"priority":3,"target":"x.example.net","weight":7}}`},
		{fake.Record{Type: "SRV", Name: "_b._tcp.example.com", Content: "1 2 x.example.net", Priority: 3, Data: `{"port":2,"priority":3,"target":"x.example.net","weight":1}`}, `"priority":4`,
			`{"data":{"port":2,"priority":4,"target":"x.example.net","weight":1}}`},
		{fake.Record{Type: "CAA", Name: "g.example.com", Content: `0 issue "letsencrypt.org"`, Data: `{"flags":0,"tag":"issue","value":"letsencrypt.org"}`}, `"flags":128`,
			`{"data":{"flags":128,"tag":"issue","value":"letsencrypt.org"}}`},
		{fake.Record{Type: "TXT", Name: "h.example.com", Content: `"one" "two"`}, `"comment":"y"`, `{"comment":"y"}`},
		{fake.Record{Type: "TXT", Name: "i.example.com", Content: `"one" "two"`}, `"content":"\"one\" \"three\""`, `{"content":"\"one\" \"three\""}`},
		{fake.Record{Type: "NS", Name: "j.example.com", Content: "ns1.example.net"}, `"content":"ns2.example.net"`, `{"content":"ns2.example.net"}`},
		// What could not be made here is no fault of a change that leaves it alone.
		{fake.Record{Type: "MX", Name: "k.example.com", Content: ".", Priority: 10}, `"ttl":300`, `{"ttl":300}`},
		{fake.Record{Type: "CAA", Name: "l.example.com", Content: `0 contactphone "+1 555"`, Data: `{"flags":0,"tag":"contactphone","value":"\"1\""}`}, `"ttl":300`, `{"ttl":300}`},
	} {
		id := r.add(tc.from)[0]
		r.do("update", fmt.Sprintf(`"record":%q,"name":%q,%s`, id, tc.from.Name, tc.members))
		writes := r.writes()
		if got, want := writes[len(writes)-1], "PATCH /zones/{zone}/dns_records/"+id+" "+tc.body; got != want {
			t.Errorf("%s with %s sends\n%s\nwant\n%s", tc.from.Name, tc.members, got, want)
		}
	}
}

func TestDNSUpdateNothing(t *testing.T) {
	r := newDNSRig(t)
	ids := r.add(
		fake.Record{Type: "A", Name: "www.example.com", Content: "203.0.113.10", TTL: 300, Comment: "x"},
		fake.Record{Type: "TXT", Name: "old.example.com", Content: "v=spf1 -all"},     // an old text without quotes
		fake.Record{Type: "TXT", Name: "two.example.com", Content: `"v=spf1" "-all"`}, // one that begins with a quote
	)
	for _, members := range []string{
		fmt.Sprintf(`"record":%q,"name":"www.example.com"`, ids[0]),
		fmt.Sprintf(`"record":%q,"name":"www.example.com","newName":"WWW.example.com.","content":"203.0.113.10","ttl":300,"proxied":false,"comment":" x "`, ids[0]),
		fmt.Sprintf(`"record":%q,"name":"old.example.com","content":"v=spf1 -all"`, ids[1]),
		fmt.Sprintf(`"record":%q,"name":"two.example.com","content":"\"v=spf1\" \"-all\""`, ids[2]),
	} {
		pv := r.mustPlan("update", members)
		if len(pv.Diff) != 0 || len(pv.Guards) != 0 {
			t.Errorf("%s: plan %+v, guards %+v; want both empty", members, pv.Diff, pv.Guards)
		}
		cv, err := r.apply(pv)
		if err != nil || cv.State != core.StateCompleted {
			t.Errorf("%s: %s", members, dnsOutcome(cv, err))
		}
		if out := dnsDecode[RecordResult](t, cv.Output); !strings.Contains(members, out.Record.ID) {
			t.Errorf("%s: answers the record %s", members, out.Record.text())
		}
		if effects, err := r.eng.Effects(context.Background(), cv.ID); err != nil || len(effects) != 0 {
			t.Errorf("%s: journals %+v, %v", members, effects, err)
		}
	}
	if got := r.writes(); got != nil {
		t.Errorf("sent %v, want no write", got)
	}
}

// TestDNSFieldRules: what is wrong with an input is said at its field, before
// Cloudflare is asked where that is possible.
func TestDNSFieldRules(t *testing.T) {
	r := newDNSRig(t)
	ids := map[string]string{}
	for _, rec := range []fake.Record{
		{Type: "A", Name: "a.example.com", Content: "203.0.113.10", TTL: 300},
		{Type: "A", Name: "p.example.com", Content: "203.0.113.10", Proxied: true},
		{Type: "MX", Name: "mx.example.com", Content: "mx.example.net", Priority: 10},
		{Type: "MX", Name: "none.example.com", Content: "."},
		{Type: "TLSA", Name: "tlsa.example.com", Content: "3 1 1 ABCD", Data: `{"certificate":"ABCD","matching_type":1,"selector":1,"usage":3}`},
		{Type: "CAA", Name: "caa.example.com", Content: `0 issue "x.example"`, Data: `{"flags":0,"tag":"issue","value":"x.example"}`},
		{Type: "SRV", Name: "_a._tcp.example.com", Content: "1 2 x.example.net", Priority: 3, Data: `{"port":2,"priority":3,"target":"x.example.net","weight":1}`},
	} {
		ids[rec.Name] = r.add(rec)[0]
	}
	long := strings.Repeat("x", 101)
	const number = "a number from 0 to 65535 is expected here"
	for _, tc := range []struct{ of, members, path, text string }{
		// What a kind does not have.
		{"A", `"content":"203.0.113.10","priority":1`, "/priority", "A records have no priority"},
		{"MX", `"content":"mx.example.net","priority":1,"weight":1`, "/weight", "MX records have no weight"},
		{"TXT", `"content":"x","proxied":false`, "/proxied", "TXT records have no proxy"},
		{"SRV", `"content":"x"`, "/content", "SRV records have no content"},
		{"NS", `"content":"ns.example.net","port":1`, "/port", "NS records have no port"},
		{"CNAME", `"content":"x.example.net","target":"x.example.net"`, "/target", "CNAME records have no target"},
		{"AAAA", `"content":"2001:db8::1","flags":0`, "/flags", "AAAA records have no flags"},
		{"MX", `"content":"mx.example.net","priority":1,"tag":"issue"`, "/tag", "MX records have no tag"},
		{"A", `"content":"203.0.113.10","value":"x"`, "/value", "A records have no value"},
		// What it lacks.
		{"A", ``, "/content", "an A record holds an IPv4 address"},
		{"AAAA", ``, "/content", "an AAAA record holds an IPv6 address"},
		{"CNAME", ``, "/content", "the host name is required"},
		{"TXT", ``, "/content", "the text is required"},
		{"MX", `"content":"mx.example.net"`, "/priority", "the priority is required"},
		{"MX", `"priority":1`, "/content", "the host name is required"},
		{"SRV", `"weight":1,"port":1,"target":"x.example.net"`, "/priority", "the priority is required"},
		{"SRV", `"priority":1,"port":1,"target":"x.example.net"`, "/weight", "the weight is required"},
		{"SRV", `"priority":1,"weight":1,"target":"x.example.net"`, "/port", "the port is required"},
		{"SRV", `"priority":1,"weight":1,"port":1`, "/target", "the host name is required"},
		{"CAA", `"value":"x.example"`, "/tag", "the tag is required: issue, issuewild or iodef"},
		{"CAA", `"tag":"issue"`, "/value", "the value is required"},
		// What is out of range or of another form.
		{"A", `"content":"2001:db8::1"`, "/content", "an A record holds an IPv4 address"},
		{"CNAME", `"content":"203.0.113.10"`, "/content", "a host name is expected here, not an address"},
		{"CNAME", `"content":"."`, "/content", "each label of the host name is 1 to 63 characters"},
		{"TXT", `"content":"\"a\" b"`, "/content", `a text in quotes consists of quoted strings only; write \" for a quote inside one`},
		{"MX", `"content":"mx.example.net","priority":65536`, "/priority", number},
		{"MX", `"content":"mx.example.net","priority":-1`, "/priority", number},
		{"MX", `"content":".","priority":10`, "/priority", `the mail server "." says that the domain takes no mail, and its priority is 0`},
		{"SRV", `"priority":70000,"weight":1,"port":1,"target":"x.example.net"`, "/priority", number},
		{"SRV", `"priority":1,"weight":65536,"port":1,"target":"x.example.net"`, "/weight", number},
		{"SRV", `"priority":1,"weight":1,"port":65536,"target":"x.example.net"`, "/port", number},
		{"SRV", `"priority":1,"weight":1,"port":1,"target":"x y"`, "/target", "the host name holds only the letters a to z, digits, hyphens, underscores and dots"},
		{"CAA", `"flags":256,"tag":"issue","value":"x.example"`, "/flags", "a number from 0 to 255 is expected here"},
		{"CAA", `"tag":"issue","value":"a\"b"`, "/value", `the value holds printable ASCII characters only, and neither " nor \`},
		{"CAA", `"tag":"issue","value":"b\\cher"`, "/value", `the value holds printable ASCII characters only, and neither " nor \`},
		{"CAA", `"tag":"issue","value":"bücher"`, "/value", `the value holds printable ASCII characters only, and neither " nor \`},
		{"CAA", `"tag":"issue","value":"` + strings.Repeat("x", 256) + `"`, "/value", "the value is at most 255 characters"},
		{"CAA", `"tag":"iodef","value":"ca@example.com"`, "/value", "reports go to an address that begins with mailto:, http: or https:"},
		{"A", `"content":"203.0.113.10","ttl":59`, "/ttl", "the TTL is 60 to 86400 seconds, or 1 for automatic"},
		{"A", `"content":"203.0.113.10","ttl":86401`, "/ttl", "the TTL is 60 to 86400 seconds, or 1 for automatic"},
		{"A", `"content":"203.0.113.10","ttl":60,"proxied":true`, "/ttl", "the TTL of a proxied record is automatic"},
		{"A", `"content":"203.0.113.10","comment":"` + long + `"`, "/comment", "the comment is at most 100 characters"},
		{"A", `"content":"203.0.113.10","comment":"a\tb"`, "/comment", "the comment holds no control characters"},

		// The same of a record that exists; what is left out counts as it is.
		{"a.example.com", `"priority":1`, "/priority", "A records have no priority"},
		{"a.example.com", `"content":""`, "/content", "an A record holds an IPv4 address"},
		{"a.example.com", `"newName":"a b.example.com"`, "/newName", "the name holds only the letters a to z, digits, hyphens, underscores and dots, and * as its first label"},
		{"a.example.com", `"newName":""`, "/newName", "the name is required"},
		{"p.example.com", `"ttl":300`, "/ttl", "the TTL of a proxied record is automatic"},
		{"mx.example.com", `"content":"."`, "/priority", `the mail server "." says that the domain takes no mail, and its priority is 0`},
		{"none.example.com", `"priority":5`, "/priority", `the mail server "." says that the domain takes no mail, and its priority is 0`},
		{"mx.example.com", `"priority":65536`, "/priority", number},
		{"caa.example.com", `"tag":"iodef"`, "/value", "reports go to an address that begins with mailto:, http: or https:"},
		{"_a._tcp.example.com", `"port":-1`, "/port", number},
		{"_a._tcp.example.com", `"newName":"sip.example.com"`, "/newName", "the name of an SRV record begins with its service and its protocol, such as _sip._tcp.example.com"},
		{"tlsa.example.com", `"ttl":300`, "/record", "TLSA records can be deleted here, but not changed"},
	} {
		action, members := "update", ""
		if id, ok := ids[tc.of]; ok {
			members = fmt.Sprintf(`"record":%q,"name":%q,%s`, id, tc.of, tc.members)
		} else {
			action, members = "create", fmt.Sprintf(`"type":%q,"name":"_new._tcp.example.com",%s`, tc.of, tc.members)
		}
		_, err := r.plan(action, strings.TrimSuffix(members, ","))
		if e := apWantCode(t, err, errcode.InvalidInput); e.Detail != tc.text || len(e.Fields) != 1 || e.Fields[0].Path != tc.path || e.Fields[0].Message != tc.text {
			t.Errorf("%s with %.80s: %+v\nwant %q at %s", tc.of, tc.members, e, tc.text, tc.path)
		}
	}
	for _, name := range []string{"sip.example.com", "_sip.example.com", "com"} {
		_, err := r.plan("create", fmt.Sprintf(`"type":"SRV","name":%q,"priority":1,"weight":1,"port":1,"target":"x.example.net"`, name))
		if e := apWantCode(t, err, errcode.InvalidInput); e.Fields[0].Path != "/name" {
			t.Errorf("an SRV record named %s: %+v", name, e)
		}
	}
	// A new record is checked before anybody is asked.
	r.srv.Throttle(true)
	if _, err := r.plan("create", `"type":"A","name":"new.example.com","priority":1`); dnsCode(err) != errcode.InvalidInput {
		t.Errorf("a wrong field while Cloudflare refuses everything: %v", err)
	}
}

// TestDNSPresentName: a change names its record twice, by the id and by the
// name it has now, since its locks are on the name.
func TestDNSPresentName(t *testing.T) {
	r := newDNSRig(t)
	ids := r.add(
		fake.Record{Type: "A", Name: "www.example.com", Content: "203.0.113.10"},
		fake.Record{Type: "A", Name: "sub.*.example.com", Content: "203.0.113.10"}, // no name that could be made here
	)
	for action, more := range map[string]string{"update": `,"ttl":300`, "delete": ""} {
		_, err := r.plan(action, fmt.Sprintf(`"record":%q,"name":"api.example.com"%s`, ids[0], more))
		if e := apWantCode(t, err, errcode.InvalidInput); e.Detail != "the record is named www.example.com now" || e.Fields[0].Path != "/name" {
			t.Errorf("%s: %+v", action, e)
		}
		_, err = r.plan(action, fmt.Sprintf(`"record":%q,"name":"www.example.com"%s`, strings.Repeat("0", 32), more))
		if e := apWantCode(t, err, errcode.NotFound); e.Detail != "there is no such record any more" {
			t.Errorf("%s of a record that is not there: %q", action, e.Detail)
		}
	}
	// Of a domain that is shown only not every record may have been read, so that
	// is said first.
	r.srv.EditZone(r.zone, func(z *fake.Zone) { z.Status = "moved" })
	_, err := r.plan("delete", fmt.Sprintf(`"record":%q,"name":"www.example.com"`, strings.Repeat("0", 32)))
	if e := apWantCode(t, err, errcode.CloudflareRecordLocked); e.Detail != "example.com is not active at Cloudflare (moved); its records are shown only" {
		t.Errorf("a record that is not there in a closed domain: %q", e.Detail)
	}
	r.srv.EditZone(r.zone, func(z *fake.Zone) { z.Status = "active" })

	r.do("update", fmt.Sprintf(`"record":%q,"name":"Sub.*.example.com.","ttl":300`, ids[1]))
	r.do("delete", fmt.Sprintf(`"record":%q,"name":"sub.*.example.com"`, ids[1]))
	if got := r.srv.Records(r.zone); len(got) != 1 || got[0].ID != ids[0] {
		t.Errorf("the domain holds %+v, want the other record alone", got)
	}
	r.do("delete", fmt.Sprintf(`"record":%q,"name":"WWW.example.com","overrides":["cloudflare.names"]`, ids[0]))
	if _, err := r.plan("delete", fmt.Sprintf(`"record":%q,"name":"www.example.com"`, ids[0])); dnsCode(err) != errcode.NotFound {
		t.Errorf("deleted twice: %v, want %s", err, errcode.NotFound)
	}
}

func TestDNSNameInUse(t *testing.T) {
	r := newDNSRig(t)
	ids := r.add(
		fake.Record{Type: "A", Name: "panel.example.com", Content: "203.0.113.10"},
		fake.Record{Type: "A", Name: "agents.example.com", Content: "203.0.113.11"},
	)
	r.names.set(dnsInUse(dnsPanel, dnsAgents))
	const taken = " and this change would take its address away; "
	for _, tc := range []struct{ action, members, text string }{
		{"delete", fmt.Sprintf(`"record":%q,"name":"panel.example.com"`, ids[0]),
			`panel.example.com is in use by the panel,` + taken + core.AdviceNewAddress + `; managed on the page "Panel exposure" (/hosts/01J/panel)`},
		{"update", fmt.Sprintf(`"record":%q,"name":"agents.example.com","content":"203.0.113.12"`, ids[1]), "agents.example.com is in use by the agent of vps-1," + taken + dnsAgents.Advice},
		{"update", fmt.Sprintf(`"record":%q,"name":"agents.example.com","proxied":true`, ids[1]), "agents.example.com is in use by the agent of vps-1, which cannot pass Cloudflare's proxy; " + dnsAgents.Advice},
	} {
		_, err := r.plan(tc.action, tc.members)
		if e := apWantCode(t, err, errcode.CloudflareRecordLocked); e.Detail != tc.text {
			t.Errorf("%s %s:\n%s\nwant\n%s", tc.action, tc.members, e.Detail, tc.text)
		}
	}
	// What leaves the address alone is free.
	r.do("update", fmt.Sprintf(`"record":%q,"name":"agents.example.com","ttl":300,"comment":"the fleet"`, ids[1]))
}

// TestDNSInternationalDomain: the API can name an international domain in
// Unicode. Its records and the names in use are in Punycode, and the checks
// follow them all the same.
func TestDNSInternationalDomain(t *testing.T) {
	r := newDNSRig(t)
	const name = "xn--bcher-kva.example"
	zone := r.srv.AddZone(name)
	r.srv.EditZone(zone, func(z *fake.Zone) { z.Unicode = "bücher.example" })
	add := func(rec fake.Record) string { return r.srv.AddRecord(zone, rec) }
	wildcard := add(fake.Record{Type: "A", Name: "*." + name, Content: "203.0.113.10"})
	add(fake.Record{Type: "CNAME", Name: "derp." + name, Content: "relay." + name})
	relay := add(fake.Record{Type: "A", Name: "relay." + name, Content: "203.0.113.11"})
	panel, derp := dnsPanel, core.UsedName{Name: "derp." + name, User: "the DERP server of vps-1", Direct: true, Source: "derp"}
	panel.Name = "panel." + name
	r.names.set(dnsInUse(panel, derp))

	r.do("create", `"zone":"bücher.example","name":"api.`+name+`","type":"A","content":"203.0.113.12"`)
	r.do("update", fmt.Sprintf(`"zone":%q,"record":%q,"name":"relay.%s","ttl":300`, name, relay, name))
	for _, tc := range []struct{ id, record, used string }{{wildcard, "*." + name, panel.Name}, {relay, "relay." + name, derp.Name}} {
		_, err := r.plan("delete", fmt.Sprintf(`"zone":%q,"record":%q,"name":%q,"overrides":["cloudflare.names"]`, zone, tc.id, tc.record))
		if e := apWantCode(t, err, errcode.CloudflareRecordLocked); !strings.HasPrefix(e.Detail, tc.used+" is in use by ") {
			t.Errorf("without %s: %s", tc.record, e.Detail)
		}
	}
}

func TestDNSNamesUnread(t *testing.T) {
	r := newDNSRig(t)
	r.add(fake.Record{Type: "A", Name: "www.example.com", Content: "203.0.113.10"})
	r.names.set(core.UsedNames{Unread: []string{"the DERP module"}})
	_, err := r.plan("create", `"name":"new.example.com","type":"A","content":"203.0.113.10"`)
	if e := apWantCode(t, err, errcode.CloudflareRecordLocked); e.Detail != "Darkpanel cannot read which names the DERP module uses, so it changes no record; the controller's log says why" {
		t.Errorf("%q", e.Detail)
	}
	if list := r.list(); len(list.Records) != 1 {
		t.Errorf("the list answers %+v", list)
	}
}

// TestDNSLocks: a change locks the names it touches. One whose outcome is not
// known keeps them, and the rest of the domain can still be changed.
func TestDNSLocks(t *testing.T) {
	r := newDNSRig(t)
	id := r.add(fake.Record{Type: "A", Name: "old.example.com", Content: "203.0.113.10"})[0]
	cv := r.do("update", fmt.Sprintf(`"record":%q,"name":"Old.example.com","newName":"new.example.com."`, id))
	if keys := r.lockKeys(cv.ID); !slices.Equal(keys, []string{"cloudflare.dns:new.example.com", "cloudflare.dns:old.example.com"}) {
		t.Errorf("a new name locked %v", keys)
	}
	if held := r.locks(cv.ID); held != nil {
		t.Errorf("after its end it holds %v", held)
	}

	const www = `"name":"www.example.com","type":"A","content":"203.0.113.10"`
	pv, other := r.mustPlan("create", www), r.mustPlan("create", `"name":"www.example.com","type":"TXT","content":"x"`)
	r.srv.Cloud().Fail(http.MethodPost, r.path("/dns_records"), cloudfake.Fault{LoseResponse: true})
	lost, err := r.apply(pv)
	if err != nil || lost.State != core.StateNeedsRepair {
		t.Fatalf("a creation without an answer: %s", dnsOutcome(lost, err))
	}
	if held := r.locks(lost.ID); !slices.Equal(held, []string{"cloudflare.dns:www.example.com"}) {
		t.Errorf("it holds %v, want its name alone", held)
	}
	if _, err := r.apply(other); dnsCode(err) != errcode.LockHeld || !strings.Contains(err.Error(), lost.ID) {
		t.Errorf("another change of the name: %v, want %s and the change that holds it", err, errcode.LockHeld)
	}
	r.do("create", `"name":"api.example.com","type":"A","content":"203.0.113.10"`)
}

// TestDNSGate: two deletions that are harmless alone would together take the
// address of a name in use. Their locks are on different names; the gate makes
// the second one see what the first did.
func TestDNSGate(t *testing.T) {
	r := newDNSRig(t)
	ids := r.add(
		fake.Record{Type: "A", Name: "panel.example.com", Content: "203.0.113.10"},
		fake.Record{Type: "A", Name: "*.example.com", Content: "203.0.113.10"},
	)
	r.names.set(dnsInUse(dnsPanel))
	own := r.mustPlan("delete", fmt.Sprintf(`"record":%q,"name":"panel.example.com"`, ids[0]))
	wildcard := r.mustPlan("delete", fmt.Sprintf(`"record":%q,"name":"*.example.com","overrides":["cloudflare.names"]`, ids[1]))

	arrived, release := r.srv.Cloud().Hold(http.MethodDelete, r.path("/dns_records/"+ids[0]))
	first := r.start(own)
	dnsWait(t, "the first deletion", arrived)
	running, asked := r.h.clock.Pending(), len(r.requests(0))
	second := r.start(wildcard)
	r.waiting(running+2, second)
	// Whoever is let in asks at once. The two requests are those of its plan.
	time.Sleep(50 * time.Millisecond)
	if got := r.requests(asked); len(got) != 2 {
		t.Errorf("before the first deletion is done the second asks %v, want the reads of its plan alone", got)
	}
	release()
	if got := first.end(t); got != core.StateCompleted {
		t.Errorf("the first deletion: %s", got)
	}
	const want = "failed: plan.state_changed: the domain changed since the plan: panel.example.com is in use by the panel, and this change would take its address away; " +
		"it comes from *.example.com, so add the same record for the name itself first; managed on the page \"Panel exposure\" (/hosts/01J/panel)"
	if got := second.end(t); got != want {
		t.Errorf("the second deletion:\n%s\nwant\n%s", got, want)
	}
	if left := r.srv.Records(r.zone); len(left) != 1 || left[0].ID != ids[1] {
		t.Errorf("the domain holds %+v, want the wildcard", left)
	}
	if held := r.locks(second.view.ID); held != nil {
		t.Errorf("the refused change holds %v", held)
	}
}

func TestDNSGateWait(t *testing.T) {
	r := newDNSRig(t)
	other := r.srv.AddZone("example.org")
	slow := r.mustPlan("create", `"name":"www.example.com","type":"A","content":"203.0.113.10"`)
	next := r.mustPlan("create", `"zone":"example.org","name":"www.example.org","type":"A","content":"203.0.113.10"`)
	arrived, release := r.srv.Cloud().Hold(http.MethodPost, r.path("/dns_records"))
	first := r.start(slow)
	dnsWait(t, "the first creation", arrived)
	running := r.h.clock.Pending()
	second := r.start(next)
	r.waiting(running+2, second)
	r.h.clock.Advance(10*time.Second - time.Nanosecond)
	select {
	case <-second.done:
		t.Fatalf("it gave up early: %s", second.end(t))
	case <-time.After(20 * time.Millisecond):
	}
	r.h.clock.Advance(time.Nanosecond)
	if got := second.end(t); got != "failed: lock.held: another record change is still being written at Cloudflare" {
		t.Errorf("the second creation: %s", got)
	}
	if got := r.srv.Records(other); len(got) != 0 {
		t.Errorf("it wrote %+v", got)
	}
	release()
	if got := first.end(t); got != core.StateCompleted {
		t.Errorf("the first creation: %s", got)
	}
	r.do("create", `"zone":"example.org","name":"www.example.org","type":"A","content":"203.0.113.10"`)
}

func TestDNSOverride(t *testing.T) {
	r := newDNSRig(t)
	id := r.add(fake.Record{Type: "MX", Name: "example.com", Content: "mx.example.net", Priority: 10})[0]
	members := fmt.Sprintf(`"record":%q,"name":"example.com"`, id)
	const message = "After this example.com has no MX record, so mail to it can be refused."
	pv := r.mustPlan("delete", members)
	if want := []core.Guard{{ID: "cloudflare.mail", Message: message, Overridable: true}}; !slices.Equal(pv.Guards, want) {
		t.Errorf("guards %+v, want %+v", pv.Guards, want)
	}
	if _, err := r.apply(pv); dnsCode(err) != errcode.PlanGuardFailed || r.changes() != 0 {
		t.Errorf("the apply: %v with %d changes, want %s and none", err, r.changes(), errcode.PlanGuardFailed)
	}
	if _, err := r.apply(r.mustPlan("delete", members+`,"overrides":["cloudflare.names"]`)); dnsCode(err) != errcode.PlanGuardFailed {
		t.Errorf("another guard overridden: %v, want %s", err, errcode.PlanGuardFailed)
	}
	pv = r.mustPlan("delete", members+`,"overrides":["cloudflare.mail"]`)
	if len(pv.Guards) != 1 || !pv.Guards[0].OK || !pv.Guards[0].Overridden || !strings.Contains(acDiff(pv), "guard cloudflare.mail overridden: "+message) {
		t.Errorf("overridden: %+v\n%s", pv.Guards, acDiff(pv))
	}
	if cv, err := r.apply(pv); err != nil || cv.State != core.StateCompleted || len(r.srv.Records(r.zone)) != 0 {
		t.Errorf("the apply with the override: %s", dnsOutcome(cv, err))
	}
}

func TestDNSStateChanged(t *testing.T) {
	const www = `"name":"www.example.com","type":"CNAME","content":"shop.example.net"`
	address := fake.Record{Type: "A", Name: "www.example.com", Content: "203.0.113.10"}

	t.Run("a refusal before the apply", func(t *testing.T) {
		r := newDNSRig(t)
		pv := r.mustPlan("create", www)
		r.add(address)
		_, err := r.apply(pv)
		if e := apWantCode(t, err, errcode.InvalidInput); e.Detail != "www.example.com has an A record; delete it or change it first" || r.changes() != 0 {
			t.Errorf("%q with %d changes, want the refusal itself and none", e.Detail, r.changes())
		}
	})
	t.Run("another record on the name", func(t *testing.T) {
		r := newDNSRig(t)
		pv := r.mustPlan("create", `"name":"www.example.com","type":"A","content":"203.0.113.11"`)
		r.add(address)
		if _, err := r.apply(pv); dnsCode(err) != errcode.PlanStateChanged || r.changes() != 0 {
			t.Errorf("%v with %d changes, want %s and none", err, r.changes(), errcode.PlanStateChanged)
		}
	})
	t.Run("the record was changed", func(t *testing.T) {
		r := newDNSRig(t)
		id := r.add(address)[0]
		pv := r.mustPlan("update", fmt.Sprintf(`"record":%q,"name":"www.example.com","ttl":300`, id))
		r.do("update", fmt.Sprintf(`"record":%q,"name":"www.example.com","comment":"x"`, id))
		if _, err := r.apply(pv); dnsCode(err) != errcode.PlanStateChanged {
			t.Errorf("%v, want %s", err, errcode.PlanStateChanged)
		}
	})
	t.Run("a guard that fails since", func(t *testing.T) {
		r := newDNSRig(t)
		id := r.add(address)[0]
		pv := r.mustPlan("delete", fmt.Sprintf(`"record":%q,"name":"www.example.com","overrides":["cloudflare.names"]`, id))
		r.add(fake.Record{Type: "MX", Name: "example.com", Content: "www.example.com", Priority: 10})
		if _, err := r.apply(pv); dnsCode(err) != errcode.PlanStateChanged || r.changes() != 0 {
			t.Errorf("%v with %d changes, want %s and none", err, r.changes(), errcode.PlanStateChanged)
		}
	})
	t.Run("a guard that says something else", func(t *testing.T) {
		r := newDNSRig(t)
		r.add(fake.Record{Type: "A", Name: "agents.example.com", Content: "203.0.113.10"})
		r.names.set(dnsInUse(dnsAgents))
		pv := r.mustPlan("create", `"name":"agents.example.com","type":"A","content":"203.0.113.11","overrides":["cloudflare.names"]`)
		more := dnsAgents
		more.User = "the agents of db-1 and vps-1"
		r.names.set(dnsInUse(more))
		if _, err := r.apply(pv); dnsCode(err) != errcode.PlanStateChanged || r.changes() != 0 {
			t.Errorf("%v with %d changes, want %s and none", err, r.changes(), errcode.PlanStateChanged)
		}
	})
	t.Run("something else in the domain", func(t *testing.T) {
		r := newDNSRig(t)
		pv := r.mustPlan("create", www)
		r.add(fake.Record{Type: "A", Name: "api.example.com", Content: "203.0.113.10"})
		if cv, err := r.apply(pv); err != nil || cv.State != core.StateCompleted {
			t.Errorf("%s, want it completed", dnsOutcome(cv, err))
		}
	})
	for name, tc := range map[string]struct {
		meanwhile fake.Record
		want      string
	}{
		"a refusal between the second plan and the check": {address, "www.example.com has an A record; delete it or change it first"},
		"a guard between the second plan and the check": {fake.Record{Type: "CNAME", Name: "example.com", Content: "www.example.com"},
			"The panel would see Cloudflare's addresses instead of its visitors', and its sign-in limit counts by address."},
	} {
		t.Run(name, func(t *testing.T) {
			r := newDNSRig(t)
			r.names.set(dnsInUse(core.UsedName{Name: "example.com", User: "the panel", Source: "panel"}))
			pv := r.mustPlan("create", www+`,"proxied":true`)
			got := r.applyChanged(pv, func() { r.add(tc.meanwhile) })
			if want := "failed: plan.state_changed: the domain changed since the plan: " + tc.want; got != want {
				t.Errorf("%s\nwant %s", got, want)
			}
		})
	}

	// What the plan did not show ends the change as well, also where a tick is
	// given for the guard, and where there was nothing to do.
	for name, tc := range map[string]struct {
		action, more string
		meanwhile    func(r *dnsRig, id string)
	}{
		"another harm of an overridden guard": {"delete", `"overrides":["cloudflare.names"]`, func(r *dnsRig, _ string) {
			r.add(fake.Record{Type: "CNAME", Name: "shop.example.com", Content: "www.example.com"})
		}},
		"another value": {"delete", `"overrides":["cloudflare.names"]`, func(r *dnsRig, id string) {
			r.edit(id, func(rec *records.Record) { rec.Content = "198.51.100.7" })
		}},
		"an edit of what an empty plan leaves alone": {"update", `"ttl":1`, func(r *dnsRig, id string) {
			r.edit(id, func(rec *records.Record) { rec.TTL = 60 })
		}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newDNSRig(t)
			id := r.add(address)[0]
			pv := r.mustPlan(tc.action, fmt.Sprintf(`"record":%q,"name":"www.example.com",%s`, id, tc.more))
			got := r.applyChanged(pv, func() { tc.meanwhile(r, id) })
			if want := "failed: plan.state_changed: the domain changed since the plan; plan again"; got != want {
				t.Errorf("%s\nwant %s", got, want)
			}
		})
	}
}

// TestDNSVerify: the answer to the write holds what was stored, so nothing is
// read after it, and a record that was stored differently ends the change as
// failed. The record stays, and the change can be undone.
func TestDNSVerify(t *testing.T) {
	r := newDNSRig(t)
	comment := strings.Repeat("x", 70) // no room for the marker
	pv := r.mustPlan("create", fmt.Sprintf(`"name":"www.example.com","type":"A","content":"203.0.113.10","ttl":60,"comment":%q`, comment))
	id := r.add(fake.Record{Type: "A", Name: "elsewhere.example.com", Content: "203.0.113.10"})[0]
	r.srv.Cloud().Fail(http.MethodPost, r.path("/dns_records"), cloudfake.Fault{Status: http.StatusOK, Body: fmt.Sprintf(
		`{"success":true,"errors":[],"result":{"id":%q,"type":"A","name":"www.example.com","content":"203.0.113.10","ttl":300,"proxied":false,"comment":"","tags":["\u202e"]}}`, id)})
	cv, err := r.apply(pv)
	if got, want := dnsOutcome(cv, err), "failed: cloud.conflict: Cloudflare stored the record differently: TTL 300, not 60; comment none, not "+comment+`; tags \u202e, not none`; got != want {
		t.Errorf("%s\nwant %s", got, want)
	}
	if e := r.effect(cv.ID); e.State != core.EffectMade || e.Resource != "cloudflare.record:"+r.zone+"/"+id {
		t.Errorf("effect %+v, want it made", e)
	}
	if reqs := r.requests(0); reqs[len(reqs)-1] != "POST /zones/{zone}/dns_records" {
		t.Errorf("after the write came %s", reqs[len(reqs)-1])
	}

	pv = r.mustPlan("update", fmt.Sprintf(`"record":%q,"name":"elsewhere.example.com","content":"203.0.113.11","ttl":60`, id))
	r.srv.Cloud().Fail(http.MethodPatch, r.path("/dns_records/"+id), cloudfake.Fault{Status: http.StatusOK, Body: fmt.Sprintf(
		`{"success":true,"errors":[],"result":{"id":%q,"type":"A","name":"elsewhere.example.com","content":"203.0.113.10","ttl":300,"proxied":false}}`, id)})
	cv, err = r.apply(pv)
	if got, want := dnsOutcome(cv, err), "failed: cloud.conflict: Cloudflare stored the record differently: value 203.0.113.10, not 203.0.113.11; TTL 300, not 60"; got != want {
		t.Errorf("an edit: %s\nwant %s", got, want)
	}
	if reqs := r.requests(0); reqs[len(reqs)-1] != "PATCH /zones/{zone}/dns_records/"+id {
		t.Errorf("after the edit came %s", reqs[len(reqs)-1])
	}
}

// TestDNSVerifyAfterRestart: a change that was cut off has no output, and only
// its journal says whether the record was written.
func TestDNSVerifyAfterRestart(t *testing.T) {
	r := newDNSRig(t)
	verify := r.c.recordCreate().Handler.Verify
	in := json.RawMessage(`{"zone":"example.com","name":"www.example.com","type":"A"}`)
	state := func(ttl int) core.StateDoc {
		return core.StateDoc{State: json.RawMessage(fmt.Sprintf(`{"type":"A","name":"www.example.com","content":"203.0.113.10","ttl":%d,"proxied":false}`, ttl))}
	}
	asked := state(60)
	const nothing, unknown = "nothing was written at Cloudflare", "the change does not say whether the record was written"
	for name, tc := range map[string]struct {
		journal func(env core.Env, seq int) error // nil: the change came to no write
		want    string
	}{
		"before the write": {nil, nothing},
		"during the write": {func(core.Env, int) error { return nil }, unknown},
		"after a refusal":  {func(env core.Env, seq int) error { return env.Effects.Skipped(t.Context(), seq) }, nothing},
		"after the write": {func(env core.Env, seq int) error {
			return env.Effects.Made(t.Context(), seq, "cloudflare.record:z/r1", state(60))
		}, ""},
		"after another one": {func(env core.Env, seq int) error {
			return env.Effects.Made(t.Context(), seq, "cloudflare.record:z/r1", state(300))
		}, "Cloudflare stored the record differently: TTL 300, not 60"},
	} {
		r.h.journal = &cfJournal{}
		env := r.h.env("01J00000000000000000000R01")
		if tc.journal != nil {
			seq, err := env.Effects.Intend(t.Context(), core.Effect{Kind: core.EffectCreate, Resource: "cloudflare.record:?x", After: &asked}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := tc.journal(env, seq); err != nil {
				t.Fatal(err)
			}
		}
		got := ""
		if err := verify(t.Context(), env, in, json.RawMessage("null")); err != nil {
			got = errcode.From(err).Detail
		}
		if got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
	if got := r.requests(0); got != nil {
		t.Errorf("it asks %v", got)
	}
}

// TestDNSCutOffBeforeTheWrite: whoever reads the change after a restart learns
// that there is nothing to look for at Cloudflare.
func TestDNSCutOffBeforeTheWrite(t *testing.T) {
	r := newDNSRig(t)
	pv := r.mustPlan("create", `"name":"www.example.com","type":"A","content":"203.0.113.10"`)
	r.startToCheck(pv)
	first := r.eng
	r.boot()
	if err := r.eng.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	list, err := r.eng.Changes(t.Context(), core.ChangeFilter{})
	if err != nil || len(list) != 1 {
		t.Fatalf("changes %+v, %v; want one", list, err)
	}
	got := dnsOutcome(r.settled(list[0].ID, core.StateApplying), nil)
	if want := "interrupted: internal: interrupted by a restart during apply; verify failed: nothing was written at Cloudflare"; got != want {
		t.Errorf("%s\nwant %s", got, want)
	}
	first.Close()
	if got := r.writes(); got != nil {
		t.Errorf("wrote %v", got)
	}
}

// TestDNSDeletedMeanwhile: a record that somebody else deleted before the
// request arrives is deleted all the same.
func TestDNSDeletedMeanwhile(t *testing.T) {
	r := newDNSRig(t)
	id := r.add(fake.Record{Type: "A", Name: "api.example.com", Content: "203.0.113.10"})[0]
	pv := r.mustPlan("delete", fmt.Sprintf(`"record":%q,"name":"api.example.com"`, id))
	arrived, release := r.srv.Cloud().Hold(http.MethodDelete, r.path("/dns_records/"+id))
	apply := r.start(pv)
	dnsWait(t, "the deletion", arrived)
	if err := r.elsewhere().DeleteDNSRecord(t.Context(), r.zone, id); err != nil {
		t.Fatal(err)
	}
	release()
	if got := apply.end(t); got != core.StateCompleted {
		t.Errorf("%s, want it completed", got)
	}

	// A 404 without Cloudflare's code for that says the same.
	id = r.add(fake.Record{Type: "A", Name: "api.example.com", Content: "203.0.113.10"})[0]
	pv = r.mustPlan("delete", fmt.Sprintf(`"record":%q,"name":"api.example.com"`, id))
	r.srv.Cloud().Fail(http.MethodDelete, r.path("/dns_records/"+id), dnFailure(http.StatusNotFound, 0, ""))
	if cv, err := r.apply(pv); err != nil || cv.State != core.StateCompleted {
		t.Errorf("after a bare 404: %s, want it completed", dnsOutcome(cv, err))
	}
}

// TestDNSDeletionWithoutDomain: Cloudflare that does not know the domain has
// not said that the record is gone.
func TestDNSDeletionWithoutDomain(t *testing.T) {
	r := newDNSRig(t)
	id := r.add(fake.Record{Type: "A", Name: "api.example.com", Content: "203.0.113.10"})[0]
	path := r.path("/dns_records/" + id)
	for status, code := range map[int]int{http.StatusForbidden: 9109, http.StatusBadRequest: 1001} {
		unknown := dnFailure(status, code, "Invalid zone identifier")
		pv := r.mustPlan("delete", fmt.Sprintf(`"record":%q,"name":"api.example.com"`, id))
		r.srv.Cloud().Fail(http.MethodDelete, path, unknown)
		cv, err := r.apply(pv)
		if got, want := dnsOutcome(cv, err), "failed: not_found: Cloudflare has no such domain any more"; got != want {
			t.Errorf("%d: %s\nwant %s", status, got, want)
			continue
		}
		if e := r.effect(cv.ID); e.State != core.EffectSkipped || r.locks(cv.ID) != nil {
			t.Errorf("%d leaves the effect %s and the locks %v", status, e.State, r.locks(cv.ID))
		}
		r.srv.Cloud().Fail(http.MethodGet, path, unknown)
		if got, err := r.eng.Observe(t.Context(), acAdmin, cv.ID, 1); dnsCode(err) != errcode.NotFound {
			t.Errorf("%d: observed %+v, %v; want %s", status, got.Observation, err, errcode.NotFound)
		}
	}
	if got := r.srv.Records(r.zone); len(got) != 1 {
		t.Errorf("the domain holds %+v, want the record", got)
	}
}

func TestDNSPlanBudget(t *testing.T) {
	r := newDNSRig(t)
	arrived, _ := r.srv.Cloud().Hold(http.MethodGet, r.path("/dns_records"))
	done := make(chan struct{})
	var err error
	go func() {
		defer close(done)
		_, err = r.plan("create", `"name":"www.example.com","type":"A","content":"203.0.113.10"`)
	}()
	dnsWait(t, "the question for the records", arrived)
	r.h.clock.Advance(8*time.Second - time.Nanosecond)
	select {
	case <-done:
		t.Fatalf("it ended early: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	r.h.clock.Advance(time.Nanosecond)
	dnsWait(t, "the end of the plan", done)
	if dnsCode(err) != errcode.CloudUnavailable {
		t.Errorf("%v, want %s", err, errcode.CloudUnavailable)
	}
}

// TestDNSApplyBudget: the check behind the gate and the write have 15 seconds
// each. After the first nothing was written; after the second nobody knows.
func TestDNSApplyBudget(t *testing.T) {
	for name, tc := range map[string]struct {
		method, want string
		skip         int // how many of the requests before it go through
	}{
		"the check": {http.MethodGet, "failed: cloud.unavailable: Cloudflare did not answer in time", 1},
		"the write": {http.MethodPost, "needs_repair: core.needs_repair: cloudflare did not answer; the request may still have committed; unresolved effects: 1 cloudflare.record:?", 0},
	} {
		t.Run(name, func(t *testing.T) {
			r := newDNSRig(t)
			pv := r.mustPlan("create", `"name":"www.example.com","type":"A","content":"203.0.113.10"`)
			for range tc.skip {
				_, release := r.srv.Cloud().Hold(tc.method, r.path("/dns_records"))
				release()
			}
			arrived, _ := r.srv.Cloud().Hold(tc.method, r.path("/dns_records"))
			apply := r.start(pv)
			dnsWait(t, "the request", arrived)
			r.h.clock.Advance(15*time.Second - time.Nanosecond)
			select {
			case <-apply.done:
				t.Fatalf("it ended early: %s", apply.end(t))
			case <-time.After(20 * time.Millisecond):
			}
			r.h.clock.Advance(time.Nanosecond)
			if got := apply.end(t); !strings.HasPrefix(got, tc.want) {
				t.Errorf("%s\nwant %s", got, tc.want)
			}
		})
	}
}

// TestDNSRequestCounts: how many requests a page and the changes cost, also
// when the module's reads have none left.
func TestDNSRequestCounts(t *testing.T) {
	r := newDNSRig(t)
	count := func(what string, want int, f func()) {
		t.Helper()
		before := len(r.srv.Cloud().Requests())
		f()
		if got := r.requests(before); len(got) != want {
			t.Errorf("%s takes %d requests, want %d: %v", what, len(got), want, got)
		}
	}
	count("a page", 5, func() {
		var z ZoneDetails
		r.mustRead("cloudflare.zone.get", `{"zone":"example.com"}`, &z)
		r.list()
	})
	for range 600 {
		_ = r.c.reads.take(r.h.clock.Now())
	}
	var id string
	count("a creation", 10, func() {
		id = dnsDecode[RecordResult](t, r.do("create", `"name":"www.example.com","type":"A","content":"203.0.113.10"`).Output).Record.ID
	})
	count("an edit", 7, func() { r.do("update", fmt.Sprintf(`"record":%q,"name":"www.example.com","ttl":300`, id)) })
	count("a deletion", 7, func() {
		r.do("delete", fmt.Sprintf(`"record":%q,"name":"www.example.com","overrides":["cloudflare.names"]`, id))
	})
}

func TestDNSReadOnlyToken(t *testing.T) {
	r := newDNSRig(t)
	id := r.add(fake.Record{Type: "A", Name: "www.example.com", Content: "203.0.113.10"})[0]
	r.srv.SetPermissions(fake.PermZoneRead, fake.PermDNSRead)
	for action, members := range map[string]string{
		"create": `"name":"new.example.com","type":"A","content":"203.0.113.10"`,
		"update": fmt.Sprintf(`"record":%q,"name":"www.example.com","ttl":300`, id),
		"delete": fmt.Sprintf(`"record":%q,"name":"www.example.com","overrides":["cloudflare.names"]`, id),
	} {
		cv, err := r.apply(r.mustPlan(action, members))
		if got := dnsOutcome(cv, err); got != "failed: cloud.permission_missing: the stored token may not do this for example.com; it needs DNS: Edit" {
			t.Errorf("%s: %s", action, got)
			continue
		}
		if e := r.effect(cv.ID); e.State != core.EffectSkipped || r.locks(cv.ID) != nil {
			t.Errorf("%s leaves the effect %s and the locks %v", action, e.State, r.locks(cv.ID))
		}
	}
	if got := r.srv.Records(r.zone); len(got) != 1 || got[0].TTL != 1 {
		t.Errorf("the domain holds %+v", got)
	}
}

func TestDNSPlanLines(t *testing.T) {
	r := newDNSRig(t)
	ids := r.add(
		fake.Record{Type: "A", Name: "www.example.com", Content: "203.0.113.10", TTL: 300, Comment: "ok\u202etxt.exe\x07"},
		fake.Record{Type: "CNAME", Name: "sh\u200bop.example.com", Content: "www.example.com"},
		fake.Record{Type: "TXT", Name: "txt.example.com", Content: `"one" "two"`},
		fake.Record{Type: "TXT", Name: "txt.example.com", Content: "\"b\u202ea\""},
	)
	const always = "  a change made at Cloudflare between this check and the write is not detected\n"
	for _, tc := range []struct{ action, members, want string }{
		{"create", `"name":"new.example.com","type":"MX","content":"mx.example.net","priority":10,"ttl":3600,"comment":"mail"`,
			"+ MX new.example.com -> 10 mx.example.net\n+ TTL 3600\n+ comment mail darkpanel:<change id>\n" +
				"  resolvers that asked for the name before can keep \"no such name\" for up to 30 minutes\n" + always},
		{"update", fmt.Sprintf(`"record":%q,"name":"www.example.com","content":"203.0.113.11","proxied":true,"comment":""`, ids[0]),
			"  A www.example.com -> 203.0.113.10\n- value 203.0.113.10\n+ value 203.0.113.11\n- TTL 300\n+ TTL automatic\n- proxy off\n+ proxy on\n" +
				`- comment ok\u202etxt.exe\a` + "\n" +
				"  Cloudflare's proxy passes HTTP and HTTPS only; SSH, mail and other services on this name stop\n" +
				"  resolvers can keep the old answer for up to 5 minutes\n" +
				`  sh\u200bop.example.com points to this name and changes with it` + "\n" + always},
		{"update", fmt.Sprintf(`"record":%q,"name":"txt.example.com","content":"\"one\" \"three\"","comment":"new"`, ids[2]),
			"  TXT txt.example.com -> \"one\" \"two\"\n- value \"one\" \"two\"\n+ value \"one\" \"three\"\n+ comment new\n  resolvers can keep the old answer for up to 5 minutes\n" + always},
		{"delete", fmt.Sprintf(`"record":%q,"name":"txt.example.com"`, ids[3]),
			`- TXT txt.example.com -> "b\226\128\174a"` + "\n  resolvers can keep the old answer for up to 5 minutes\n  an undo creates the record again; Cloudflare gives it a new id\n" + always},
	} {
		if got := acDiff(r.mustPlan(tc.action, tc.members)); got != tc.want {
			t.Errorf("%s %s:\n%s\nwant\n%s", tc.action, tc.members, got, tc.want)
		}
	}
	pv := r.mustPlan("delete", fmt.Sprintf(`"record":%q,"name":"www.example.com"`, ids[0]))
	if len(pv.Guards) != 1 || !strings.Contains(pv.Guards[0].Message, `sh\u200bop.example.com points to this name and would stop answering.`) {
		t.Errorf("guards %+v, want the pointer without its hidden character", pv.Guards)
	}
	_, err := r.plan("delete", fmt.Sprintf(`"record":%q,"name":"shop.example.com"`, ids[1]))
	if e := apWantCode(t, err, errcode.InvalidInput); e.Detail != `the record is named sh\u200bop.example.com now` || e.Fields[0].Message != e.Detail {
		t.Errorf("%+v", e)
	}
}

// TestDNSTunnelTarget: a plan names a tunnel as unknown only when it is not one
// of Darkpanel's.
func TestDNSTunnelTarget(t *testing.T) {
	r := newDNSRig(t)
	ours := trTunnel(t, r.h, r.srv, "darkpanel-a").ID
	for id, foreign := range map[string]bool{ours: false, "6ff42ae2-765d-4adf-8112-31c55c1551ef": true} {
		pv := r.mustPlan("create", fmt.Sprintf(`"name":"app.example.com","type":"CNAME","content":"%s.cfargotunnel.com","proxied":true`, id))
		if strings.Contains(acDiff(pv), "the target is a Cloudflare tunnel that Darkpanel does not manage") != foreign {
			t.Errorf("a CNAME to the tunnel %s:\n%s", id, acDiff(pv))
		}
	}
}

// TestDNSPlanHoldsUpNobody: the plan that an apply makes again can wait for
// Cloudflare, and no other change of the controller waits with it.
func TestDNSPlanHoldsUpNobody(t *testing.T) {
	r := newDNSRig(t)
	r.srv.AddZone("example.org")
	slow := r.mustPlan("create", `"zone":"`+r.zone+`","name":"www.example.com","type":"A","content":"203.0.113.10"`)
	next := r.mustPlan("create", `"zone":"example.org","name":"www.example.org","type":"A","content":"203.0.113.10"`)
	arrived, release := r.srv.Cloud().Hold(http.MethodGet, r.path("/dns_records"))
	first := r.start(slow)
	dnsWait(t, "the plan of the first apply", arrived)
	second := r.start(next)
	if got := second.end(t); got != core.StateCompleted {
		t.Errorf("the second change: %s", got)
	}
	release()
	if got := first.end(t); got != core.StateCompleted {
		t.Errorf("the first change: %s", got)
	}
}
