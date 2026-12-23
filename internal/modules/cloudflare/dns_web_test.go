package cloudflare

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"regexp"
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

const webAnswersFile = "../../../web/src/modules/cloudflare/dns/answers.json"

// update rewrites the file: go test -run '^TestWebAnswers$' ./internal/modules/cloudflare -args -update
var update = flag.Bool("update", false, "rewrite "+webAnswersFile)

const webRouting = `{"email_routing":true,"read_only":true}`

// webRecords stand in example.com before anything is changed here.
var webRecords = []fake.Record{
	{Type: "A", Name: "example.com", Content: "203.0.113.10", Proxied: true, Comment: "Web server"},
	{Type: "AAAA", Name: "example.com", Content: "2001:db8:10::80", Proxied: true, Comment: "Web server"},
	{Type: "CAA", Name: "example.com", Content: `0 issue "letsencrypt.org"`, Data: `{"flags":0,"tag":"issue","value":"letsencrypt.org"}`},
	{Type: "CAA", Name: "example.com", Content: `0 iodef "mailto:security@example.com"`, Data: `{"flags":0,"tag":"iodef","value":"mailto:security@example.com"}`},
	{Type: "MX", Name: "example.com", Content: "route1.mx.cloudflare.net", Priority: 14, Meta: webRouting},
	{Type: "MX", Name: "example.com", Content: "route2.mx.cloudflare.net", Priority: 62, Meta: webRouting},
	{Type: "TXT", Name: "example.com", Content: `"v=spf1 include:_spf.mx.cloudflare.net ~all"`, Meta: webRouting},
	{Type: "TXT", Name: "example.com", Content: `"google-site-verification=rXOxyZounnZasA8Z7oaD3c14JdjS9aKSWvsR1EbUSIQ"`, TTL: 3600, Comment: "Search Console"},
	{Type: "TXT", Name: "_dmarc.example.com", Content: `"v=DMARC1; p=quarantine; rua=mailto:dmarc@example.com"`},
	{Type: "TLSA", Name: "_25._tcp.mail.example.com", Content: "3 1 1 8D02536C887482BC34FF54E41D2BA659BF85B341A0A20AFADB5813DCFBCF286D", TTL: 3600, Data: `{"usage":3}`},
	{Type: "SRV", Name: "_sip._tls.example.com", Content: "1 443 sip.example.net", Priority: 100, TTL: 3600, Data: `{"priority":100,"weight":1,"port":443,"target":"sip.example.net"}`},
	{Type: "A", Name: "a.sub.example.com", Content: "203.0.113.60"},
	{Type: "A", Name: "agents.example.com", Content: "203.0.113.5", TTL: 60, Comment: "Dialled by every agent"},
	{Type: "AAAA", Name: "api.example.com", Content: "100::", Proxied: true, Meta: `{"read_only":true}`},
	{Type: "A", Name: "blog.example.com", Content: "203.0.113.41", Proxied: true},
	{Type: "A", Name: "cdn.example.com", Content: "203.0.113.21", Proxied: true},
	{Type: "A", Name: "cdn.example.com", Content: "203.0.113.22"},
	{Type: "A", Name: "derp.example.com", Content: "203.0.113.30"},
	{Type: "A", Name: "*.dev.example.com", Content: "10.20.0.5", TTL: 300, Comment: "Only inside the office network"},
	{Type: "CNAME", Name: "ftp.example.com", Content: "old.example.com"},
	{Type: "MX", Name: "lists.example.com", Content: "mail.example.com", Priority: 20},
	{Type: "A", Name: "mail.example.com", Content: "203.0.113.25", TTL: 3600},
	{Type: "LOC", Name: "office.example.com", Content: "52 22 23.000 N 4 53 32.000 E -2.00 0.00 10000.00 10.00", Data: `{"altitude":-2}`},
	{Type: "A", Name: "old.example.com", Content: "203.0.113.9"},
	{Type: "A", Name: "panel.example.com", Content: "203.0.113.5", Proxied: true},
	{Type: "CNAME", Name: "shop.example.com", Content: "example.com", TTL: 300},
	{Type: "TXT", Name: "s1._domainkey.example.com", TTL: 3600, Content: `"v=DKIM1; k=rsa; p=` + strings.Repeat("MIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8A", 7) + `MIIBIjANBgkqh" "` + strings.Repeat("kiG9w0BAQEFAAOCAQ8AMIIBIjANBgkq", 4) + `DAQAB"`},
	{Type: "A", Name: "ssh.example.com", Content: "203.0.113.11", Comment: "Ask Mia first\u202e"},
	{Type: "SSHFP", Name: "ssh.example.com", Content: "4 2 123456789ABCDEF67890123456789ABCDEF67890123456789ABCDEF123456789", Data: `{"algorithm":4}`},
	{Type: "NS", Name: "sub.example.com", Content: "ns1.example.net", TTL: 86400},
	{Type: "NS", Name: "sub.example.com", Content: "ns2.example.net", TTL: 86400},
	{Type: "NAPTR", Name: "voice.example.com", Content: `100 10 "S" "SIP+D2U" "" _sip._udp.example.com`, Data: `{"order":100}`},
}

// webPlan is a plan as far as this module makes it.
type webPlan struct {
	Action string          `json:"action"`
	Diff   []core.DiffLine `json:"diff"`
	Guards []core.Guard    `json:"guards"`
}

func (r *dnsRig) webPlan(action, members string) webPlan {
	r.Helper()
	pv := r.mustPlan(action, members)
	return webPlan{pv.Action, pv.Diff, append([]core.Guard{}, pv.Guards...)}
}

// webEnd is how a change ended.
type webEnd struct {
	State string            `json:"state"`
	Error *core.ChangeError `json:"error"`
}

func webEndOf(cv core.ChangeView) webEnd { return webEnd{cv.State, cv.Error} }

// webRefusal is a refusal as the API answers it.
type webRefusal struct {
	Code    errcode.Code         `json:"code"`
	Message string               `json:"message"`
	Fields  []errcode.FieldError `json:"fields"`
}

func (r *dnsRig) webRefused(what string, err error) webRefusal {
	r.Helper()
	if err == nil {
		r.Fatalf("%s is not refused", what)
	}
	e := errcode.From(err)
	return webRefusal{e.Code, e.Detail, append([]errcode.FieldError{}, e.Fields...)}
}

func (r *dnsRig) webRefusedPlan(action, members string) webRefusal {
	r.Helper()
	_, err := r.plan(action, members)
	return r.webRefused(action+" "+members, err)
}

func (r *dnsRig) webRefusedUndo(changeID string) webRefusal {
	r.Helper()
	_, err := r.eng.Undo(context.Background(), acAdmin, changeID, nil)
	return r.webRefused("the undo of "+changeID, err)
}

// on names a record in the input of a change: the first of the kind on a name.
func (r *dnsRig) on(kind, name string) string {
	r.Helper()
	list := r.srv.Records(r.zone)
	i := slices.IndexFunc(list, func(x fake.Record) bool { return x.Type == kind && x.Name == name })
	if i < 0 {
		r.Fatalf("there is no %s record %s", kind, name)
	}
	return fmt.Sprintf(`"record":%q,"name":%q`, list[i].ID, name)
}

// TestWebAnswers: the boards and the tests of the web draw a domain with what
// the controller answers for it, and not with what somebody believes that it
// does. It has a record of every kind of lock.
func TestWebAnswers(t *testing.T) {
	r := newDNSRig(t)
	r.srv.EditZone(r.zone, func(z *fake.Zone) { z.Quota, z.DNSSEC = 200, "active" })
	r.add(webRecords...)
	r.names.set(core.UsedNames{Names: []core.UsedName{
		{Name: "agents.example.com", User: "the agents of db-1, vps-1, web-1 and 4 more", Direct: true, Source: core.ModuleIDCore,
			Advice: "enroll them again with another controller address first; to move the controller, change the record on the restored one or at Cloudflare"},
		{Name: "derp.example.com", User: "the DERP server of vps-1", Direct: true, Page: "/derp", PageTitle: "DERP", Advice: core.AdviceNewAddress, Source: "derp"},
		{Name: "panel.example.com", User: "the panel", Page: "/hosts/01JE00000000000000000000H1/panel", PageTitle: "Panel exposure", Advice: core.AdviceNewAddress, Source: records.PanelModule},
	}})

	days := func(n int) { r.h.clock.Advance(time.Duration(n) * 24 * time.Hour) }
	tunnel := trTunnel(t, r.h, r.srv, "darkpanel-a")
	if _, cv, err := acRun(t, r.eng, "cloudflare.hostname.add", haInputWith(tunnel.Name, "app.example.com", haService)); err != nil || cv.State != core.StateCompleted {
		t.Fatal(dnsOutcome(cv, err))
	}
	days(3)
	r.do("create", `"name":"www.example.com","type":"CNAME","content":"example.com","proxied":true`)
	days(5)
	r.do("create", `"name":"xn--bcher-kva.example.com","type":"A","content":"203.0.113.61","comment":"Bücherei"`)
	days(2)
	r.undo(r.do("create", `"name":"beta.example.com","type":"A","content":"203.0.113.77"`).ID)
	days(4)
	r.do("update", r.on("MX", "lists.example.com")+`,"priority":10`)
	days(4)
	relay := r.do("create", `"name":"relay.example.com","type":"A","content":"203.0.113.26","comment":"Second mail server"`)
	r.add(fake.Record{Type: "MX", Name: "lists.example.com", Content: "relay.example.com", Priority: 30})
	days(5)
	blog := r.do("update", r.on("A", "blog.example.com")+`,"content":"203.0.113.42"`)
	r.edit(r.recordID(blog.ID), func(x *records.Record) { x.Comment = "Moved to web-2" })
	days(11)
	r.do("delete", r.on("CNAME", "ftp.example.com"))
	r.do("delete", r.on("A", "old.example.com"))
	days(17)
	r.down(http.MethodPost, "/dns_records")
	lost := r.unknown("create", `"name":"vpn.example.com","type":"A","content":"203.0.113.80"`)
	r.h.clock.Advance(50*time.Hour + 32*time.Minute)

	var zone ZoneDetails
	r.mustRead("cloudflare.zone.get", `{"zone":"example.com"}`, &zone)
	at := map[string]time.Time{}
	for _, c := range zone.Changes {
		at[c.Kind+c.Name] = c.At
	}
	views := r.list().Records
	for i := range views {
		// The fake takes its times from the clock of this machine.
		v := &views[i]
		v.CreatedOn = cfT0.AddDate(0, 0, i-300)
		if made, ok := at["create"+v.Name]; ok {
			v.CreatedOn = made
		}
		v.ModifiedOn = v.CreatedOn
		if changed, ok := at["update"+v.Name]; ok {
			v.ModifiedOn = changed
		}
	}

	certificates := r.webPlan("update", r.on("CAA", "example.com")+`,"value":"digicert.com"`)
	r.add(fake.Record{Type: "CAA", Name: "example.com", Content: `128 issue "letsencrypt.org"`, Data: `{"flags":128,"tag":"issue","value":"letsencrypt.org"}`})
	srv := func(priority, weight, port int, target string) string {
		return fmt.Sprintf(`"name":"_sip._tcp.example.com","type":"SRV","priority":%d,"weight":%d,"port":%d,"target":%q`, priority, weight, port, target)
	}
	doc := [][2]any{
		{"zone", zone},
		{"records", views},
		{"plans", [][2]any{
			{"create", r.webPlan("create", `"name":"status.example.com","type":"A","content":"203.0.113.7","comment":"Status page"`)},
			{"change", r.webPlan("update", r.on("A", "ssh.example.com")+`,"content":"203.0.113.12","ttl":300`)},
			{"same", r.webPlan("update", r.on("MX", "lists.example.com")+`,"content":"Mail.example.com."`)},
			{"guard", r.webPlan("update", r.on("A", "blog.example.com")+`,"proxied":false`)},
			{"overridden", r.webPlan("update", r.on("A", "blog.example.com")+`,"proxied":false,"overrides":["cloudflare.origin"]`)},
			{"certificates", certificates},
			{"delete", r.webPlan("delete", r.on("A", "blog.example.com"))},
			{"worst", webWorstPlan(t)},
		}},
		{"refused", [][2]any{
			{"name", r.webRefusedPlan("create", `"name":"www.example.com","type":"A","content":"203.0.113.7"`)},
			{"content", r.webRefusedPlan("create", `"name":"status.example.com","type":"A","content":"203.0.113"`)},
			{"proxied", r.webRefusedPlan("create", `"name":"status.example.com","type":"A","content":"10.20.0.7","proxied":true`)},
			{"comment", r.webRefusedPlan("create", `"name":"status.example.com","type":"A","content":"203.0.113.7","comment":"`+strings.Repeat("Status page ", 9)+`"`)},
			{"priority", r.webRefusedPlan("create", srv(70000, 1, 443, "sip.example.net"))},
			{"weight", r.webRefusedPlan("create", srv(100, 70000, 443, "sip.example.net"))},
			{"port", r.webRefusedPlan("create", srv(100, 1, 70000, "sip.example.net"))},
			{"target", r.webRefusedPlan("create", srv(100, 1, 443, "sip example.net"))},
			{"value", r.webRefusedPlan("create", `"name":"example.com","type":"CAA","flags":0,"tag":"iodef","value":"security@example.com"`)},
			{"flags", r.webRefusedPlan("update", r.on("CAA", "example.com")+`,"flags":128`)},
			{"proxiedInUse", r.webRefusedPlan("create", `"name":"derp.example.com","type":"A","content":"203.0.113.31","proxied":true`)},
			{"inUse", r.webRefusedPlan("delete", r.on("A", "panel.example.com"))},
			{"longest", webLongestRefusal(t)},
		}},
		{"refusedUndo", [][2]any{
			{"changed", r.webRefusedUndo(blog.ID)},
			{"later", r.webRefusedUndo(relay.ID)},
		}},
		{"ended", [][2]any{
			{"lost", webEndOf(lost)},
			{"differs", webDiffers(t)},
		}},
	}
	want := webStable(webLines(t, doc, ""))
	if *update {
		if err := os.WriteFile(webAnswersFile, want, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(webAnswersFile)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Error("web/src/modules/cloudflare/dns/answers.json is out of date; run go test -run '^TestWebAnswers$' ./internal/modules/cloudflare -args -update")
	}
}

// webDiffers is the end of a change whose record Cloudflare stored with another TTL.
func webDiffers(t *testing.T) webEnd {
	r := newDNSRig(t)
	id := r.add(fake.Record{Type: "A", Name: "ssh.example.com", Content: "203.0.113.11"})[0]
	pv := r.mustPlan("update", r.on("A", "ssh.example.com")+`,"content":"203.0.113.12","ttl":60`)
	r.srv.Cloud().Fail(http.MethodPatch, r.path("/dns_records/"+id), cloudfake.Fault{LoseResponse: true, Status: http.StatusOK, Body: fmt.Sprintf(
		`{"success":true,"errors":[],"result":{"id":%q,"type":"A","name":"ssh.example.com","content":"203.0.113.12","ttl":300,"proxied":false}}`, id)})
	cv, err := r.apply(pv)
	if cv.State != core.StateFailed {
		t.Fatal(dnsOutcome(cv, err))
	}
	return webEndOf(cv)
}

// webLongestRefusal says who needs a name, what helps first, and which page manages
// it: a wildcard answers for the name until it has a record of its own.
func webLongestRefusal(t *testing.T) webRefusal {
	r := newDNSRig(t)
	const below = "customer-portal-production.example.com"
	r.add(fake.Record{Type: "A", Name: "*." + below, Content: "203.0.113.5"})
	r.names.set(core.UsedNames{Names: []core.UsedName{
		{Name: "darkpanel." + below, User: "the panel", Page: "/hosts/01JE00000000000000000000H1/panel", PageTitle: "Panel exposure", Advice: core.AdviceNewAddress, Source: records.PanelModule},
	}})
	return r.webRefusedPlan("create", `"name":"darkpanel.`+below+`","type":"TXT","content":"v=spf1 -all"`)
}

// webWorstPlan fails every guard that the change of one address can fail, with
// as many lines as there can be then.
func webWorstPlan(t *testing.T) webPlan {
	r := newDNSRig(t)
	below := strings.Repeat("customer-portal-", 3) + "production.example.com"
	r.add(
		fake.Record{Type: "A", Name: "example.com", Content: "203.0.113.10", TTL: 86400},
		fake.Record{Type: "A", Name: "example.com", Content: "203.0.113.12"},
		fake.Record{Type: "TXT", Name: "example.com", Content: `"heritage=external-dns,external-dns/owner=k8s"`},
		fake.Record{Type: "MX", Name: "lists.example.com", Content: "example.com", Priority: 10},
		fake.Record{Type: "MX", Name: "news.example.com", Content: "example.com", Priority: 10},
		fake.Record{Type: "SRV", Name: "_sip._tls.example.com", Content: "1 443 example.com", Priority: 100, Data: `{"priority":100,"weight":1,"port":443,"target":"example.com"}`},
		fake.Record{Type: "A", Name: "vault.example.com", Content: "203.0.113.99", Proxied: true},
		fake.Record{Type: "A", Name: "*.example.com", Content: "203.0.113.40"},
	)
	for _, name := range []string{"docs", "portal", "shop", "status", "www"} {
		r.add(fake.Record{Type: "CNAME", Name: name + ".example.com", Content: "example.com"})
	}
	r.names.set(core.UsedNames{Names: []core.UsedName{
		{Name: "a." + below, User: "the agents of db-1 and vps-1", Direct: true, Idle: true, Source: core.ModuleIDCore},
		{Name: "example.com", User: "the panel", Page: "/hosts/01JE00000000000000000000H1/panel", PageTitle: "Panel exposure", Advice: core.AdviceNewAddress, Source: records.PanelModule},
	}, Silent: []string{"db-1", "vps-1", "web-1", "web-2"}})
	return r.webPlan("update", r.on("A", "example.com")+`,"newName":"*.`+below+`","content":"203.0.113.99","ttl":300,"comment":"Moved"`)
}

// webLines writes the members of a JSON object, each on a line of its own, and
// so also each record of a list and each member of an object in it. Characters
// that nobody sees stand as \u202e.
func webLines(t *testing.T, members [][2]any, indent string) string {
	t.Helper()
	line := func(v any) string {
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(v); err != nil {
			t.Fatal(err)
		}
		return visible(strings.TrimSpace(b.String()))
	}
	var out []string
	for _, m := range members {
		var value string
		switch v := m[1].(type) {
		case [][2]any:
			value = webLines(t, v, indent+"  ")
		case []RecordView:
			rows := make([]string, len(v))
			for i := range v {
				rows[i] = indent + "    " + line(v[i])
			}
			value = "[\n" + strings.Join(rows, ",\n") + "\n" + indent + "  ]"
		default:
			value = line(v)
		}
		out = append(out, indent+"  "+line(m[0])+": "+value)
	}
	return "{\n" + strings.Join(out, ",\n") + "\n" + indent + "}"
}

// webStable is doc with ids that are the same in every run, and that look like
// those of Cloudflare where they are the fake's.
func webStable(doc string) []byte {
	changes := map[string]string{}
	doc = regexp.MustCompile(`01M[0-9A-Z]{23}`).ReplaceAllStringFunc(doc, func(id string) string {
		if changes[id] == "" {
			changes[id] = fmt.Sprintf("%s%016d", id[:10], len(changes)+1)
		}
		return changes[id]
	})
	const tunnel = "9f1c2e3a-4b5d-4c6e-8f70-1a2b3c4d5e6f"
	doc = regexp.MustCompile(`0{8}-0000-4000-8000-[0-9a-f]{12}`).ReplaceAllString(doc, tunnel)
	doc = regexp.MustCompile(`rec[0-9a-f]{29}|0{20}[0-9a-f]{12}`).ReplaceAllStringFunc(doc, func(id string) string {
		sum := sha256.Sum256([]byte(id))
		return hex.EncodeToString(sum[:16])
	})
	return []byte(doc + "\n")
}
