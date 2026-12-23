package cloudflare

import (
	"context"
	"database/sql"
	"encoding/json"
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
)

// dnsReads are the reads of the domains, each with an input.
var dnsReads = map[string]string{
	"cloudflare.zone.list":   `{}`,
	"cloudflare.zone.get":    `{"zone":"example.com"}`,
	"cloudflare.record.list": `{"zone":"example.com"}`,
	"cloudflare.zone.export": `{"zone":"example.com"}`,
}

func TestDNSZones(t *testing.T) {
	r := newDNSRig(t)
	for name, edit := range map[string]func(*fake.Zone){
		"waiting.example":  func(z *fake.Zone) { z.Status = "pending" },
		"cname.example":    func(z *fake.Zone) { z.Type = "partial" },
		"copy.example":     func(z *fake.Zone) { z.Type = "secondary" },
		"paused.example":   func(z *fake.Zone) { z.Paused = true },
		"somebody.example": func(z *fake.Zone) { z.AccountID = "ffffffffffffffffffffffffffffffff" },
	} {
		r.srv.EditZone(r.srv.AddZone(name), edit)
	}
	var list ZoneList
	r.mustRead("cloudflare.zone.list", `{}`, &list)
	var got []string
	for _, z := range list.Zones {
		if len(z.ID) != 32 {
			t.Errorf("%s has the id %q", z.Name, z.ID)
		}
		got = append(got, fmt.Sprintf("%s %s %s paused=%t editable=%t %q", z.Name, z.Status, z.Type, z.Paused, z.Editable, z.Reason))
	}
	if want := []string{
		`cname.example active partial paused=false editable=false "partial"`,
		`copy.example active secondary paused=false editable=false "secondary"`,
		`example.com active full paused=false editable=true ""`,
		`paused.example active full paused=true editable=true ""`,
		`waiting.example pending full paused=false editable=false "status"`,
	}; !slices.Equal(got, want) {
		t.Errorf("domains:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if !list.ReadAt.Equal(r.h.clock.Now()) {
		t.Errorf("read at %s, want %s", list.ReadAt, r.h.clock.Now())
	}

	r.srv.EditZone(r.zone, func(z *fake.Zone) { z.Quota, z.DNSSEC = 200, "active" })
	r.add(fake.Record{Type: "A", Name: "www.example.com", Content: "203.0.113.10"})
	var z ZoneDetails
	for _, ask := range []string{"example.com", "Example.COM.", r.zone} {
		r.mustRead("cloudflare.zone.get", fmt.Sprintf(`{"zone":%q}`, ask), &z)
		if z.Zone.ID != r.zone || z.Zone.Name != "example.com" || !z.Zone.Editable || z.Records == nil || *z.Records != 1 || z.Quota == nil || *z.Quota != 200 ||
			z.DNSSEC != "active" || !slices.Equal(z.NameServers, []string{"ada.ns.cloudflare.com", "bob.ns.cloudflare.com"}) || z.Changes == nil {
			t.Errorf("asked for %q: %+v", ask, z)
		}
	}

	r.down(http.MethodGet, "/dns_records/usage")
	r.down(http.MethodGet, "/dnssec")
	z = ZoneDetails{}
	r.mustRead("cloudflare.zone.get", `{"zone":"example.com"}`, &z)
	if z.Records != nil || z.Quota != nil || z.DNSSEC != "unknown" || z.Zone.Name != "example.com" {
		t.Errorf("with a usage and a DNSSEC state that cannot be read: %+v, want null and unknown", z)
	}
	r.srv.EditZone(r.zone, func(z *fake.Zone) { z.Quota = 0 })
	r.mustRead("cloudflare.zone.get", `{"zone":"example.com"}`, &z)
	if z.Records == nil || *z.Records != 1 || z.Quota != nil {
		t.Errorf("a domain that counts towards its account's quota: %+v, want 1 record and no quota", z)
	}

	for _, action := range []string{"cloudflare.zone.get", "cloudflare.record.list", "cloudflare.zone.export"} {
		if err := r.read(action, `{"zone":"somebody.example"}`, &z); dnsCode(err) != errcode.NotFound {
			t.Errorf("%s of a domain of another account: %v, want %s", action, err, errcode.NotFound)
		}
	}
}

// TestDNSZonesOfALargeAccount: the domains come in pages of 50.
func TestDNSZonesOfALargeAccount(t *testing.T) {
	r := newDNSRig(t)
	for i := range 59 {
		r.srv.AddZone(fmt.Sprintf("d%02d.example", i))
	}
	var list ZoneList
	r.mustRead("cloudflare.zone.list", `{}`, &list)
	if len(list.Zones) != 60 {
		t.Errorf("%d domains, want 60", len(list.Zones))
	}
	if got := r.requests(0); len(got) != 2 {
		t.Errorf("requests %v, want two pages", got)
	}
}

// TestDNSReadsOfAnInternationalDomain: its name stands in the form that its
// records have, whatever the API calls it and whoever asks for it.
func TestDNSReadsOfAnInternationalDomain(t *testing.T) {
	r := newDNSRig(t)
	const name = "xn--bcher-kva.example"
	id := r.srv.AddZone(name)
	r.srv.EditZone(id, func(z *fake.Zone) { z.Unicode = "bücher.example" })
	r.srv.AddRecord(id, fake.Record{Type: "A", Name: "www." + name, Content: "203.0.113.10"})
	var zones ZoneList
	r.mustRead("cloudflare.zone.list", `{}`, &zones)
	if len(zones.Zones) != 2 || zones.Zones[1].ID != id || zones.Zones[1].Name != name {
		t.Errorf("domains %+v, want %s among them", zones.Zones, name)
	}
	for _, ask := range []string{id, name, "Bücher.example"} {
		var z ZoneDetails
		r.mustRead("cloudflare.zone.get", fmt.Sprintf(`{"zone":%q}`, ask), &z)
		var list RecordList
		r.mustRead("cloudflare.record.list", fmt.Sprintf(`{"zone":%q}`, ask), &list)
		if z.Zone.ID != id || z.Zone.Name != name || list.Zone.Name != name || len(list.Records) != 1 {
			t.Errorf("asked for %s: %+v with the records %+v", ask, z.Zone, list.Records)
		}
	}
}

// dnsKinds is a record of each of the 21 kinds, as Cloudflare answers it.
var dnsKinds = []fake.Record{
	{Type: "A", Name: "a.example.com", Content: "203.0.113.10", TTL: 300},
	{Type: "AAAA", Name: "aaaa.example.com", Content: "2001:db8::1"},
	{Type: "CAA", Name: "caa.example.com", Content: `0 issue "letsencrypt.org"`, Data: `{"flags":0,"tag":"issue","value":"letsencrypt.org"}`},
	{Type: "CERT", Name: "cert.example.com", Content: "9 0 0 TUlJ", Data: `{"algorithm":0,"certificate":"TUlJ","key_tag":0,"type":9}`},
	{Type: "CNAME", Name: "cname.example.com", Content: "a.example.com"},
	{Type: "DNSKEY", Name: "dnskey.example.com", Content: "257 3 13 mdss", Data: `{"algorithm":13,"flags":257,"protocol":3,"public_key":"mdss"}`},
	{Type: "DS", Name: "ds.example.com", Content: "2371 13 2 ABCD", Data: `{"algorithm":13,"digest":"ABCD","digest_type":2,"key_tag":2371}`},
	{Type: "HTTPS", Name: "https.example.com", Content: `1 . alpn="h2"`, Data: `{"priority":1,"target":".","value":"alpn=\"h2\""}`},
	{Type: "LOC", Name: "loc.example.com", Content: "52 22 23.000 N 4 53 32.000 E -2.00 0.00 10000.00 10.00", Data: `{"altitude":-2}`},
	{Type: "MX", Name: "mx.example.com", Content: "mail.example.net", Priority: 10},
	{Type: "NAPTR", Name: "naptr.example.com", Content: `100 10 "S" "SIP+D2U" "" _sip._udp.example.com`, Data: `{"order":100}`},
	{Type: "NS", Name: "ns.example.com", Content: "ns1.example.net"},
	{Type: "OPENPGPKEY", Name: "openpgpkey.example.com", Content: "mQEN"},
	{Type: "PTR", Name: "ptr.example.com", Content: "host.example.net"},
	{Type: "SMIMEA", Name: "smimea.example.com", Content: "3 0 0 ABCD", Data: `{"certificate":"ABCD","matching_type":0,"selector":0,"usage":3}`},
	{Type: "SRV", Name: "_sip._tcp.example.com", Content: "5 5060 sip.example.net", Priority: 10, Data: `{"port":5060,"priority":10,"target":"sip.example.net","weight":5}`},
	{Type: "SSHFP", Name: "sshfp.example.com", Content: "4 2 ABCD", Data: `{"algorithm":4,"fingerprint":"ABCD","type":2}`},
	{Type: "SVCB", Name: "svcb.example.com", Content: "0 pool.example.net", Data: `{"priority":0,"target":"pool.example.net","value":""}`},
	{Type: "TLSA", Name: "tlsa.example.com", Content: "3 1 1 ABCD", Data: `{"certificate":"ABCD","matching_type":1,"selector":1,"usage":3}`},
	{Type: "TXT", Name: "txt.example.com", Content: `"one" "tw\"o"`, Comment: "from bob\u202e"},
	{Type: "URI", Name: "uri.example.com", Content: `1 "https://example.net/"`, Priority: 10, Data: `{"target":"https://example.net/","weight":1}`},
}

// text shows the fields of a record that every kind has or that say how it is
// answered, and those of its kind.
func (v RecordView) text() string {
	s := fmt.Sprintf("%s %s %q ttl=%d", v.Type, v.Name, v.Content, v.TTL)
	for _, n := range []struct {
		name  string
		value *int
	}{{"priority", v.Priority}, {"weight", v.Weight}, {"port", v.Port}, {"flags", v.Flags}} {
		if n.value != nil {
			s += fmt.Sprintf(" %s=%d", n.name, *n.value)
		}
	}
	for _, x := range [][2]string{{"target", v.Target}, {"tag", v.Tag}, {"value", v.Value}, {"comment", v.Comment}, {"hidden by", v.HiddenBy}, {"change", v.ChangeID}} {
		if x[1] != "" {
			s += fmt.Sprintf(" %s=%q", x[0], x[1])
		}
	}
	for _, x := range []struct {
		name string
		on   bool
	}{{"proxied", v.Proxied}, {"through proxy", v.ThroughProxy}, {"proxiable", v.Proxiable}} {
		if x.on {
			s += ", " + x.name
		}
	}
	return s
}

func TestDNSRecordList(t *testing.T) {
	r := newDNSRig(t)
	r.add(dnsKinds...)
	list := r.list()
	var got []string
	for _, v := range list.Records {
		if v.ID == "" || v.CreatedOn.IsZero() || v.ModifiedOn.IsZero() || v.Lock != nil {
			t.Errorf("%s: id %q, created %s, modified %s, lock %+v", v.Name, v.ID, v.CreatedOn, v.ModifiedOn, v.Lock)
		}
		got = append(got, v.text())
	}
	want := []string{
		`SRV _sip._tcp.example.com "5 5060 sip.example.net" ttl=1 priority=10 weight=5 port=5060 target="sip.example.net"`,
		`A a.example.com "203.0.113.10" ttl=300, proxiable`,
		`AAAA aaaa.example.com "2001:db8::1" ttl=1, proxiable`,
		`CAA caa.example.com "0 issue \"letsencrypt.org\"" ttl=1 flags=0 tag="issue" value="letsencrypt.org"`,
		`CERT cert.example.com "9 0 0 TUlJ" ttl=1`,
		`CNAME cname.example.com "a.example.com" ttl=1, proxiable`,
		`DNSKEY dnskey.example.com "257 3 13 mdss" ttl=1`,
		`DS ds.example.com "2371 13 2 ABCD" ttl=1`,
		`HTTPS https.example.com "1 . alpn=\"h2\"" ttl=1`,
		`LOC loc.example.com "52 22 23.000 N 4 53 32.000 E -2.00 0.00 10000.00 10.00" ttl=1`,
		`MX mx.example.com "mail.example.net" ttl=1 priority=10`,
		`NAPTR naptr.example.com "100 10 \"S\" \"SIP+D2U\" \"\" _sip._udp.example.com" ttl=1`,
		`NS ns.example.com "ns1.example.net" ttl=1`,
		`OPENPGPKEY openpgpkey.example.com "mQEN" ttl=1`,
		`PTR ptr.example.com "host.example.net" ttl=1`,
		`SMIMEA smimea.example.com "3 0 0 ABCD" ttl=1`,
		`SSHFP sshfp.example.com "4 2 ABCD" ttl=1`,
		`SVCB svcb.example.com "0 pool.example.net" ttl=1`,
		`TLSA tlsa.example.com "3 1 1 ABCD" ttl=1`,
		`TXT txt.example.com "\"one\" \"tw\\\"o\"" ttl=1 comment="from bob\u202e"`,
		`URI uri.example.com "1 \"https://example.net/\"" ttl=1 priority=10`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("records:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if list.Total != 21 || list.Truncated || list.Zone.ID != r.zone || !list.Zone.Editable || !list.ReadAt.Equal(r.h.clock.Now()) {
		t.Errorf("%d in all, truncated %t, %+v, read at %s", list.Total, list.Truncated, list.Zone, list.ReadAt)
	}

	for input, want := range map[string][]string{
		`{"zone":"example.com","name":"MX.example.com."}`:            {"mx.example.com"},
		`{"zone":"example.com","type":"aaaa"}`:                       {"aaaa.example.com"},
		`{"zone":"example.com","name":"a.example.com","type":"MX"}`:  nil,
		`{"zone":"example.com","name":"example.com","type":"CNAME"}`: nil,
	} {
		var some RecordList
		r.mustRead("cloudflare.record.list", input, &some)
		var names []string
		for _, v := range some.Records {
			names = append(names, v.Name)
		}
		if !slices.Equal(names, want) || some.Total != 21 || some.Records == nil {
			t.Errorf("%s lists %v of %d, want %v of 21", input, names, some.Total, want)
		}
	}
}

// TestDNSRecordListAnswers: beside the stored flag stands whether visitors
// pass the proxy, and which delegated name takes a record away.
func TestDNSRecordListAnswers(t *testing.T) {
	r := newDNSRig(t)
	r.add(
		fake.Record{Type: "A", Name: "two.example.com", Content: "203.0.113.10", Proxied: true},
		fake.Record{Type: "A", Name: "two.example.com", Content: "203.0.113.11"},
		fake.Record{Type: "NS", Name: "sub.example.com", Content: "ns1.example.net"},
		fake.Record{Type: "A", Name: "a.sub.example.com", Content: "203.0.113.12", Proxied: true},
	)
	answers := func() string {
		var out []string
		for _, v := range r.list().Records {
			out = append(out, fmt.Sprintf("%s %s %t %t %s", v.Name, v.Content, v.Proxied, v.ThroughProxy, v.HiddenBy))
		}
		return strings.Join(out, "\n")
	}
	const active = "a.sub.example.com 203.0.113.12 true false sub.example.com\nsub.example.com ns1.example.net false false \n" +
		"two.example.com 203.0.113.10 true true \ntwo.example.com 203.0.113.11 false true "
	if got := answers(); got != active {
		t.Errorf("answers:\n%s\nwant:\n%s", got, active)
	}
	bare := strings.NewReplacer("true true", "true false", "203.0.113.11 false true", "203.0.113.11 false false").Replace(active)
	r.srv.EditZone(r.zone, func(z *fake.Zone) { z.Paused = true })
	if got := answers(); got != bare {
		t.Errorf("answers of a paused domain:\n%s", got)
	}
	for _, status := range []string{"pending", "initializing", "moved"} {
		r.srv.EditZone(r.zone, func(z *fake.Zone) { z.Paused, z.Status = false, status })
		if got := answers(); got != bare {
			t.Errorf("answers of a domain that is %s:\n%s", status, got)
		}
	}
}

// TestDNSRecordListLocks: what is managed elsewhere, and what a name in use
// cannot do without, says so with its page.
func TestDNSRecordListLocks(t *testing.T) {
	r := newDNSRig(t)
	tunnel := trTunnel(t, r.h, r.srv, "darkpanel-a")
	ids := r.add(
		fake.Record{Type: "MX", Name: "example.com", Content: "route1.mx.cloudflare.net", Priority: 10, Meta: `{"email_routing":true,"read_only":true}`},
		fake.Record{Type: "CNAME", Name: "app.example.com", Content: tunnel.ID + ".cfargotunnel.com", Proxied: true, Comment: "darkpanel:c-app"},
		fake.Record{Type: "A", Name: "panel.example.com", Content: "203.0.113.10"},
		fake.Record{Type: "A", Name: "derp.example.com", Content: "203.0.113.11"},
		fake.Record{Type: "A", Name: "www.example.com", Content: "203.0.113.12"},
	)
	trWrite(t, r.h, func(ctx context.Context, tx *sql.Tx) error {
		return insertHostname(ctx, tx, hostnameRow{Hostname: "app.example.com", TunnelID: tunnel.ID, Service: haService, ZoneID: r.zone, RecordID: ids[1],
			Phase: "active", ChangeID: "c-app", UpdatedAt: r.h.clock.Now()})
	})
	r.names.set(core.UsedNames{Names: []core.UsedName{
		{Name: "panel.example.com", User: "the panel", Page: "/hosts/01J/panel", PageTitle: "Panel exposure", Advice: core.AdviceNewAddress, Source: "panel"},
		{Name: "derp.example.com", User: "the DERP server of vps-1", Direct: true, Page: "/derp", PageTitle: "DERP", Advice: core.AdviceNewAddress, Source: "derp"},
	}})
	const taken = ", and this change would take its address away; " + core.AdviceNewAddress
	want := map[string]*RecordLock{
		ids[0]: {Scope: "all", Reason: "Email Routing manages this record; change it at Cloudflare"},
		ids[1]: {Scope: "all", Reason: "app.example.com is a tunnel host name", Page: "/cloudflare/hostnames", PageTitle: "Hostnames"},
		ids[2]: {Scope: "value", Reason: "panel.example.com is in use by the panel" + taken, Page: "/hosts/01J/panel", PageTitle: "Panel exposure"},
		ids[3]: {Scope: "value", Reason: "derp.example.com is in use by the DERP server of vps-1" + taken, Page: "/derp", PageTitle: "DERP"},
		ids[4]: nil,
	}
	list := r.list()
	if len(list.Records) != len(want) {
		t.Fatalf("%d records, want %d", len(list.Records), len(want))
	}
	for _, v := range list.Records {
		if !reflect.DeepEqual(v.Lock, want[v.ID]) {
			t.Errorf("%s: lock %+v, want %+v", v.Name, v.Lock, want[v.ID])
		}
	}

	r.names.set(core.UsedNames{Unread: []string{"the DERP module"}})
	if list := r.list(); len(list.Records) != 5 || list.Zone.Editable || list.Zone.Reason != "names" {
		t.Errorf("with a source of names that cannot be read: %d records of %+v, want 5 of a domain that cannot be changed for its names", len(list.Records), list.Zone)
	}
}

// TestDNSRecordListOfALargeZone: a domain is shown up to 5,000 records, and
// one with more cannot be changed.
func TestDNSRecordListOfALargeZone(t *testing.T) {
	r := newDNSRig(t)
	for i := range 5000 {
		r.add(fake.Record{Type: "A", Name: fmt.Sprintf("h%04d.example.com", i), Content: "203.0.113.10"})
	}
	if list := r.list(); len(list.Records) != 5000 || list.Total != 5000 || list.Truncated || !list.Zone.Editable {
		t.Errorf("%d of %d records, truncated %t, of %+v; want all 5,000", len(list.Records), list.Total, list.Truncated, list.Zone)
	}
	r.add(fake.Record{Type: "A", Name: "last.example.com", Content: "203.0.113.10"})
	if list := r.list(); len(list.Records) != 5000 || list.Total != 5001 || !list.Truncated || list.Zone.Editable || list.Zone.Reason != "large" {
		t.Errorf("%d of %d records, truncated %t, of %+v; want 5,000 of a domain that is too large", len(list.Records), list.Total, list.Truncated, list.Zone)
	}
}

// TestDNSRecordOrigin: the journal, not the comment, says which change made a
// record. It follows one that was deleted and brought back under a new id.
func TestDNSRecordOrigin(t *testing.T) {
	r := newDNSRig(t)
	const mine, tunnels, noted, foreign = "01J00000000000000000000R01", "01J00000000000000000000R02", "01J00000000000000000000R03", "01J00000000000000000000R09"
	ids := r.add(
		fake.Record{Type: "A", Name: "bare.example.com", Content: "203.0.113.10", Comment: "darkpanel:" + mine},
		fake.Record{Type: "A", Name: "copied.example.com", Content: "203.0.113.10", Comment: "darkpanel:" + foreign},
		fake.Record{Type: "A", Name: "noted.example.com", Content: "203.0.113.10", Comment: "mail relay darkpanel:" + noted},
		fake.Record{Type: "A", Name: "other.example.com", Content: "203.0.113.10", Comment: "note darkpanel:" + foreign},
		fake.Record{Type: "CNAME", Name: "tunnel.example.com", Content: "t1.cfargotunnel.com", Comment: "darkpanel:" + tunnels},
	)
	noun := "cloudflare.record:" + r.zone + "/"
	r.journal(mine, "cloudflare.record.create", "completed", core.Effect{Kind: core.EffectCreate, Resource: noun + ids[0], State: core.EffectMade})
	r.journal(tunnels, "cloudflare.hostname.add", "completed", core.Effect{Kind: core.EffectCreate, Resource: "cloudflare.dnsrecord:" + r.zone + "/" + ids[4], State: core.EffectMade})
	// Another change made noted.example.com. It was deleted and brought back twice, and changed in between.
	r.journal(noted, "cloudflare.record.create", "completed", core.Effect{Kind: core.EffectCreate, Resource: noun + "first", State: core.EffectMade})
	r.journal("01J00000000000000000000R04", "cloudflare.record.delete", "reverted",
		core.Effect{Kind: core.EffectDelete, Resource: noun + "first", UndoResource: noun + "second", State: core.EffectUndone})
	r.journal("01J00000000000000000000R05", "cloudflare.record.update", "completed", core.Effect{Kind: core.EffectModify, Resource: noun + "second", State: core.EffectMade})
	r.journal("01J00000000000000000000R06", "cloudflare.record.delete", "reverted",
		core.Effect{Kind: core.EffectDelete, Resource: noun + "second", UndoResource: noun + ids[2], State: core.EffectUndone})
	// Nobody here made other.example.com, though a change brought it back; and the copy has its id in another domain.
	r.journal("01J00000000000000000000R07", "cloudflare.record.delete", "reverted",
		core.Effect{Kind: core.EffectDelete, Resource: noun + "theirs", UndoResource: noun + ids[3], State: core.EffectUndone})
	r.journal(foreign, "cloudflare.record.create", "completed", core.Effect{Kind: core.EffectCreate, Resource: "cloudflare.record:0123/" + ids[1], State: core.EffectMade})

	for _, tc := range []struct{ id, change, comment string }{
		{ids[0], mine, ""},
		{ids[1], "", "darkpanel:" + foreign},
		{ids[2], noted, "mail relay"},
		{ids[3], "", "note darkpanel:" + foreign},
		{ids[4], tunnels, ""},
	} {
		if v := r.record(tc.id); v.ChangeID != tc.change || v.Comment != tc.comment {
			t.Errorf("%s: made by %q with the comment %q, want %q and %q", v.Name, v.ChangeID, v.Comment, tc.change, tc.comment)
		}
	}
}

func TestDNSRecentChanges(t *testing.T) {
	r := newDNSRig(t)
	other := r.srv.AddZone("example.org")
	noun := "cloudflare.record:"
	state := func(kind, name string) core.StateDoc {
		return core.StateDoc{State: json.RawMessage(fmt.Sprintf(`{"type":%q,"name":%q}`, kind, name))}
	}
	for i := range 9 {
		r.journal(fmt.Sprintf("01J00000000000000000000A%02d", i), "cloudflare.record.update", "completed",
			core.Effect{Kind: core.EffectModify, Resource: noun + r.zone + "/r1", Before: state("A", fmt.Sprintf("h%d.example.com", i)), State: core.EffectMade})
	}
	r.journal("01J00000000000000000000B01", "cloudflare.record.update", "completed",
		core.Effect{Kind: core.EffectModify, Resource: noun + other + "/r2", Before: state("A", "www.example.org"), State: core.EffectMade})
	r.journal("01J00000000000000000000B02", "cloudflare.record.create", "needs_repair",
		core.Effect{Kind: core.EffectCreate, Resource: noun + "?" + r.zone + "/A/lost.example.com/darkpanel:x", Before: state("A", "lost.example.com"), State: core.EffectUnresolved})
	r.journal("01J00000000000000000000B03", "cloudflare.record.delete", "completed",
		core.Effect{Kind: core.EffectDelete, Resource: noun + r.zone + "/r3", Before: state("MX", "example.com"), State: core.EffectMade})
	var z ZoneDetails
	r.mustRead("cloudflare.zone.get", `{"zone":"example.com"}`, &z)
	var got []string
	for _, c := range z.Changes {
		if !c.At.Equal(cfT0) {
			t.Errorf("%s is from %s, want %s", c.ChangeID, c.At, cfT0)
		}
		got = append(got, strings.Join([]string{c.ChangeID[23:], c.Kind, c.Type, c.Name, c.State}, " "))
	}
	want := []string{"B03 delete MX example.com completed", "B02 create A lost.example.com needs_repair"}
	for i := 8; i > 0; i-- {
		want = append(want, fmt.Sprintf("A%02d update A h%d.example.com completed", i, i))
	}
	if !slices.Equal(got, want) {
		t.Errorf("changes:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestDNSRecentChangesOfTunnelNames: the records of tunnel host names are the
// domain's as well. Their states name no kind, and a creation whose answer got
// lost does not say in which domain it was.
func TestDNSRecentChangesOfTunnelNames(t *testing.T) {
	r := newDNSRig(t)
	r.srv.AddZone("example.org")
	tunnel := trTunnel(t, r.h, r.srv, "darkpanel-a")
	run := func(action, input, want string) core.ChangeView {
		t.Helper()
		_, cv, err := acRun(t, r.eng, "cloudflare.hostname."+action, input)
		if err != nil || cv.State != want {
			t.Fatalf("%s %s ends %s: %+v, %v; want %s", action, input, cv.State, cv.Error, err, want)
		}
		return cv
	}
	add := func(hostname, want string) {
		t.Helper()
		run("add", haInputWith(tunnel.Name, hostname, haService), want)
	}
	add("app.example.com", core.StateCompleted)
	add("app.example.org", core.StateCompleted)

	// This removal has two effects on the record: the first did not reach Cloudflare, the second came with the repair.
	r.down(http.MethodDelete, "/dns_records/"+r.srv.Records(r.zone)[0].ID)
	removed := run("remove", `{"hostname":"app.example.com"}`, core.StateNeedsRepair)
	r.h.clock.Advance(11 * time.Minute)
	if _, err := r.eng.Resolve(t.Context(), acAdmin, removed.ID, 1, core.ResolveRequest{Resolution: core.ResolutionReconcile}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.eng.Repair(t.Context(), acAdmin, removed.ID, core.RepairRequest{}); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(10 * time.Second); removed.State != core.StateCompleted; time.Sleep(time.Millisecond) {
		var err error
		if removed, err = r.eng.Change(t.Context(), removed.ID); err != nil || time.Now().After(end) {
			t.Fatalf("the repair ends %s: %+v, %v", removed.State, removed.Error, err)
		}
	}
	if effects, err := r.eng.Effects(t.Context(), removed.ID); err != nil || len(effects) < 3 {
		t.Fatalf("the removal has the effects %+v, %v; want two on the record and one on the rule", effects, err)
	}

	r.srv.Cloud().Fail(http.MethodPost, r.path("/dns_records"), cloudfake.Fault{LoseResponse: true})
	add("lost.example.com", core.StateNeedsRepair)

	for zone, want := range map[string][]string{
		"example.com": {"create CNAME lost.example.com needs_repair", "delete CNAME app.example.com completed", "create CNAME app.example.com completed"},
		"example.org": {"create CNAME app.example.org completed"},
	} {
		var z ZoneDetails
		r.mustRead("cloudflare.zone.get", fmt.Sprintf(`{"zone":%q}`, zone), &z)
		var got []string
		for _, c := range z.Changes {
			got = append(got, strings.Join([]string{c.Kind, c.Type, c.Name, c.State}, " "))
		}
		if !slices.Equal(got, want) {
			t.Errorf("changes of %s:\n%s\nwant:\n%s", zone, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
}

func TestDNSExport(t *testing.T) {
	r := newDNSRig(t)
	r.add(fake.Record{Type: "A", Name: "www.example.com", Content: "203.0.113.10", TTL: 300})
	var out ZoneExport
	r.mustRead("cloudflare.zone.export", `{"zone":"example.com"}`, &out)
	if want := ";; Domain:     example.com.\nwww.example.com.\t300\tIN\tA\t203.0.113.10\n"; out.Text != want {
		t.Errorf("text %q, want %q", out.Text, want)
	}
	if out.Zone.ID != r.zone || out.Zone.Name != "example.com" || !out.ReadAt.Equal(r.h.clock.Now()) {
		t.Errorf("%+v read at %s", out.Zone, out.ReadAt)
	}
}

// TestDNSReadLimit: the reads of the module together leave half of what
// Cloudflare allows in five minutes to everybody else.
func TestDNSReadLimit(t *testing.T) {
	r := newDNSRig(t)
	trTunnel(t, r.h, r.srv, "darkpanel-a")
	var tunnels TunnelList
	r.mustRead("cloudflare.tunnel.list", `{}`, &tunnels)
	if len(r.requests(0)) != 2 {
		t.Fatalf("one tunnel takes %v, want two requests", r.requests(0))
	}
	r.h.clock.Advance(time.Minute)
	var zones ZoneList
	for range 598 {
		r.mustRead("cloudflare.zone.list", `{}`, &zones)
	}
	spent := len(r.srv.Cloud().Requests())
	if spent != 600 {
		t.Fatalf("%d requests, want 600", spent)
	}
	refused := func(when string) {
		t.Helper()
		for action, input := range dnsReads {
			var out any
			if err := r.read(action, input, &out); dnsCode(err) != errcode.CloudRateLimited {
				t.Errorf("%s: %s: %v, want %s", when, action, err, errcode.CloudRateLimited)
			}
		}
		if err := r.read("cloudflare.tunnel.list", `{}`, &tunnels); dnsCode(err) != errcode.CloudRateLimited {
			t.Errorf("%s: cloudflare.tunnel.list: %v, want %s", when, err, errcode.CloudRateLimited)
		}
		if n := len(r.srv.Cloud().Requests()); n != spent {
			t.Errorf("%s: %d requests more, want none", when, n-spent)
		}
	}
	refused("after 600 requests")
	r.h.clock.Advance(4*time.Minute - time.Second)
	refused("a second before the oldest two are five minutes old")

	// The two oldest no longer count.
	r.h.clock.Advance(time.Second)
	var out ZoneExport
	r.mustRead("cloudflare.zone.export", `{"zone":"example.com"}`, &out)
	spent += 2
	refused("after two more")

	// The check of the tunnel host names and the changes do not wait for it.
	a, _, err := r.c.connected(t.Context(), r.h.db, r.h.env("").Sealer, r.h.clock)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Zones(t.Context()); err != nil {
		t.Errorf("a request of no read: %v", err)
	}
}

// TestDNSReadLimitCountsEveryAttempt: Cloudflare counts a request that is sent
// again as another one.
func TestDNSReadLimitCountsEveryAttempt(t *testing.T) {
	r := newDNSRig(t)
	r.srv.Cloud().Fail(http.MethodGet, "/zones", cloudfake.Fault{Status: http.StatusServiceUnavailable, Times: 1000})
	var out ZoneList
	for range 150 {
		if err := r.read("cloudflare.zone.list", `{}`, &out); dnsCode(err) != errcode.CloudUnavailable {
			t.Fatalf("while Cloudflare is down: %v", err)
		}
	}
	if err := r.read("cloudflare.zone.list", `{}`, &out); dnsCode(err) != errcode.CloudRateLimited {
		t.Errorf("after 150 reads of four attempts each: %v, want %s", err, errcode.CloudRateLimited)
	}
	if n := len(r.requests(0)); n != 600 {
		t.Errorf("%d requests, want 600", n)
	}
}

// TestDNSReadsGiveUp: a read ends after 20 seconds without an answer.
func TestDNSReadsGiveUp(t *testing.T) {
	for action, input := range dnsReads {
		t.Run(action, func(t *testing.T) {
			r := newDNSRig(t)
			arrived, _ := r.srv.Cloud().Hold(http.MethodGet, "/zones")
			done := make(chan struct{})
			var err error
			go func() {
				defer close(done)
				var out any
				err = r.read(action, input, &out)
			}()
			dnsWait(t, "the request", arrived)
			r.h.clock.Advance(20*time.Second - time.Nanosecond)
			select {
			case <-done:
				t.Fatalf("it ended early: %v", err)
			case <-time.After(20 * time.Millisecond):
			}
			r.h.clock.Advance(time.Nanosecond)
			dnsWait(t, "the end of the read", done)
			if dnsCode(err) != errcode.CloudUnavailable {
				t.Errorf("%v, want %s", err, errcode.CloudUnavailable)
			}
		})
	}
}

// TestDNSZoneWithSlowUsage: a domain is answered with what could be read when
// the time runs out over the rest.
func TestDNSZoneWithSlowUsage(t *testing.T) {
	r := newDNSRig(t)
	r.journal("01J00000000000000000000A01", "cloudflare.record.delete", "completed",
		core.Effect{Kind: core.EffectDelete, Resource: recordResource(r.zone, "r1"), State: core.EffectMade})
	arrived, _ := r.srv.Cloud().Hold(http.MethodGet, r.path("/dns_records/usage"))
	done := make(chan struct{})
	var err error
	var z ZoneDetails
	go func() {
		defer close(done)
		err = r.read("cloudflare.zone.get", `{"zone":"example.com"}`, &z)
	}()
	dnsWait(t, "the question for the usage", arrived)
	r.h.clock.Advance(20 * time.Second)
	dnsWait(t, "the end of the read", done)
	if err != nil || z.Zone.Name != "example.com" || z.Records != nil || z.DNSSEC != "unknown" || len(z.Changes) != 1 {
		t.Errorf("%+v, %v; want the domain and its change with an unknown usage", z, err)
	}
}

// TestDNSSlowNames: the sources of the names in use count as unread when the
// time runs out while they are asked. That is no reason to call the domain
// closed.
func TestDNSSlowNames(t *testing.T) {
	r := newDNSRig(t)
	asked := r.names.hang()
	done := make(chan struct{})
	var err error
	go func() {
		defer close(done)
		var out RecordList
		err = r.read("cloudflare.record.list", `{"zone":"example.com"}`, &out)
	}()
	dnsWait(t, "the question for the names in use", asked)
	r.h.clock.Advance(20 * time.Second)
	dnsWait(t, "the end of the read", done)
	if e := apWantCode(t, err, errcode.CloudUnavailable); e.Detail != "the checks of example.com took too long" {
		t.Errorf("%q", e.Detail)
	}
}

// TestDNSReadErrors: what Cloudflare refuses comes in Darkpanel's words, and
// the list of all domains names the account.
func TestDNSReadErrors(t *testing.T) {
	r := newDNSRig(t)
	r.srv.SetPermissions(fake.PermTunnelWrite)
	var out any
	err := r.read("cloudflare.zone.list", `{}`, &out)
	if e := apWantCode(t, err, errcode.CloudPermissionMissing); e.Detail != "the stored token may not do this for the connected account; it needs Zone Read" {
		t.Errorf("%q", e.Detail)
	}
	r.srv.SetPermissions(fake.PermZoneRead)
	for _, action := range []string{"cloudflare.record.list", "cloudflare.zone.export"} {
		if e := apWantCode(t, r.read(action, dnsReads[action], &out), errcode.CloudPermissionMissing); !strings.Contains(e.Detail, "for example.com; it needs DNS: Edit") {
			t.Errorf("%s: %q", action, e.Detail)
		}
	}
	bare := newDNSRig(t)
	cfWrite(t, bare.h.db, func(ctx context.Context, tx *sql.Tx) error { return deleteAccount(ctx, tx, acAccountChange) })
	for action, input := range dnsReads {
		if err := bare.read(action, input, &out); dnsCode(err) != errcode.CloudNotConnected {
			t.Errorf("%s without an account: %v, want %s", action, err, errcode.CloudNotConnected)
		}
	}
}
