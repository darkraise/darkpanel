package records

import (
	"encoding/json"
	"errors"
	"flag"
	"maps"
	"math/rand/v2"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

const (
	dialAdvice  = "enroll them again with another controller address first; to move the controller, change the record on the restored one or at Cloudflare"
	copyAdvice  = "it comes from *.example.com, so add the same record for the name itself first"
	cnameAdvice = "no address can stand beside a CNAME record, so change it at Cloudflare"
	nsAdvice    = "no address can stand beside an NS record, so change it at Cloudflare"

	panelLoss = "panel.example.com is in use by the panel, and this change would take its address away; "
	panelPage = `managed on the page "Panel exposure" (/hosts/01J/panel)`
)

var (
	panelName = core.UsedName{Name: "panel.example.com", User: "the panel", Page: "/hosts/01J/panel", PageTitle: "Panel exposure",
		Advice: core.AdviceNewAddress, Source: "panel"}
	derpName = core.UsedName{Name: "derp.example.com", User: "the DERP server of vps-1", Direct: true, Page: "/derp", PageTitle: "DERP",
		Advice: core.AdviceNewAddress, Source: "derp"}
	agentName = core.UsedName{Name: "agents.example.com", User: "the agents of db-1 and vps-1", Direct: true, Advice: dialAdvice, Source: "core"}
	newAgents = core.UsedName{Name: "agents.example.com", User: core.NewAgents, Direct: true, Idle: true, Source: "core"}
)

func idle(n core.UsedName) core.UsedName { n.Idle = true; return n }

func at(name string, n core.UsedName) core.UsedName { n.Name = full(name); return n }

// change reads a change of z: "+ www A 203.0.113.10" adds a record, "- www A 203.0.113.10" deletes one, and
// "www A 203.0.113.10 > www A 203.0.113.11 proxied" changes one. Records of z go by their ids.
func change(t *testing.T, z Zone, s string) Change {
	t.Helper()
	find := func(id string) *Record {
		i := slices.IndexFunc(z.Records, func(r Record) bool { return r.ID == id })
		if i < 0 {
			t.Fatalf("the zone has no %q", id)
		}
		r := z.Records[i]
		return &r
	}
	if added, ok := strings.CutPrefix(s, "+ "); ok {
		to := line(t, added)
		to.ID, to.Proxiable = "", false
		return Change{After: &to}
	}
	if deleted, ok := strings.CutPrefix(s, "- "); ok {
		from := find(deleted)
		return Change{Name: from.Name, Before: from}
	}
	old, changed, ok := strings.Cut(s, " > ")
	if !ok {
		t.Fatalf("%q is no change", s)
	}
	from, to := find(old), line(t, changed)
	to.ID, to.PrivateRouting = from.ID, from.PrivateRouting
	to.Proxiable = false // only Cloudflare can say it, of a record that it has
	return Change{Name: from.Name, Before: from, After: &to}
}

// refusal fails unless Examine refuses the change of z with code and text, at the input field path when there is one.
func refusal(t *testing.T, name string, z Zone, c Change, code errcode.Code, path, text string) {
	t.Helper()
	got, err := Examine(z, c)
	var e *errcode.Error
	switch {
	case !errors.As(err, &e):
		t.Errorf("%s: error %v, want %s: %s", name, err, code, text)
	case e.Code != code || e.Detail != text:
		t.Errorf("%s: refused with %s: %s\nwant %s: %s", name, e.Code, e.Detail, code, text)
	case path == "" && len(e.Fields) > 0 || path != "" && !reflect.DeepEqual(e.Fields, []errcode.FieldError{{Path: path, Message: text}}):
		t.Errorf("%s: refused at %+v, want %q", name, e.Fields, path)
	}
	if err != nil && !reflect.DeepEqual(got, Report{}) {
		t.Errorf("%s: a refused change has the report %+v", name, got)
	}
}

// final are the cases whose undo is refused right after the change.
var final = []string{
	// A name in use needs what the change left.
	"the first address", "the first name servers", "its name server comes out of the proxy", "a tunnel host name comes back",
	"agents get their first address", "they get it from a wildcard", "they get out of the proxy",
	// Cloudflare would not take the old record again.
	"an address goes from beside NS", "it moves away from there", "a circle goes", "one of eleven name servers goes",
	"a twin goes", "a twin gets another value",
}

// permitted gives what Examine reports of a change that it must not refuse. Nor may it refuse the undo right after it:
// what Cloudflare takes can be put back where it stood, whether it could be made there or not.
func permitted(t *testing.T, name string, z Zone, c Change) Report {
	t.Helper()
	got, err := Examine(z, c)
	if err != nil {
		t.Errorf("%s: refused: %v", name, err)
		return got
	}
	if _, err := Examine(z.With(c), z.Reverse(c)); (err != nil) != slices.Contains(final, name) {
		t.Errorf("%s: its undo right after it: %v", name, err)
	}
	keys := []string{}
	for _, f := range got.Findings {
		keys = append(keys, f.Keys...)
	}
	if hits := Hits(z, c); !slices.Equal(hits, keys) {
		t.Errorf("%s: hits %q, want those of its findings %q", name, hits, keys)
	}
	return got
}

// findings are what Examine reports, each as its keys and its message.
func findings(t *testing.T, name string, z Zone, c Change) []string {
	t.Helper()
	got := permitted(t, name, z, c)
	var out []string
	for _, f := range got.Findings {
		out = append(out, strings.Join(f.Keys, ", ")+": "+f.Message)
	}
	return out
}

func TestExamineZone(t *testing.T) {
	quota := func(used, quota int) func(*Zone) { return func(z *Zone) { z.Used, z.Quota = used, &quota } }
	for name, tc := range map[string]struct {
		with func(*Zone)
		code errcode.Code
		text string
		open bool // only a new record is refused
	}{
		"pending":      {func(z *Zone) { z.Status = "pending" }, errcode.CloudflareRecordLocked, "example.com is not active at Cloudflare (pending); its records are shown only", false},
		"moved":        {func(z *Zone) { z.Status = "moved" }, errcode.CloudflareRecordLocked, "example.com is not active at Cloudflare (moved); its records are shown only", false},
		"partial":      {func(z *Zone) { z.Type = "partial" }, errcode.CloudflareRecordLocked, "another provider answers for example.com; change its records there", false},
		"secondary":    {func(z *Zone) { z.Type = "secondary" }, errcode.CloudflareRecordLocked, "example.com is copied from another server; change its records there", false},
		"internal":     {func(z *Zone) { z.Type = "internal" }, errcode.CloudflareRecordLocked, "example.com is a domain of the type internal; its records are shown only", false},
		"5001 records": {func(z *Zone) { z.Total = 5001 }, errcode.CloudflareRecordLocked, "example.com holds 5001 records; a domain with more than 5000 is shown only", false},
		"5000 records": {func(z *Zone) { z.Total = 5000 }, errcode.CloudflareRecordLocked, "example.com holds 5000 records; with one more it would be shown only", true},
		"names of a module that cannot be read": {func(z *Zone) { z.InUse.Unread = []string{"the DERP module"} }, errcode.CloudflareRecordLocked,
			"Darkpanel cannot read which names the DERP module uses, so it changes no record; the controller's log says why", false},
		"names of two sources that cannot be read": {func(z *Zone) { z.InUse.Unread = []string{"the fleet", "the DERP module"} }, errcode.CloudflareRecordLocked,
			"Darkpanel cannot read which names the fleet and the DERP module use, so it changes no record; the controller's log says why", false},
		"a full quota": {quota(200, 200), errcode.CloudflareRecordQuota, "example.com holds 200 of 200 records", true},
	} {
		z := zone(t, "www A 203.0.113.10")
		tc.with(&z)
		refusal(t, name, z, change(t, z, "+ api A 203.0.113.11"), tc.code, "", tc.text)
		if reason, text := z.Closed(); (reason == "") != tc.open || reason != "" && text != tc.text {
			t.Errorf("%s: the zone is closed for %q: %s", name, reason, text)
		}
		for _, s := range []string{"- www A 203.0.113.10", "www A 203.0.113.10 > www A 203.0.113.11"} {
			if c := change(t, z, s); tc.open {
				permitted(t, name+", "+s, z, c)
			} else {
				refusal(t, name+", "+s, z, c, tc.code, "", tc.text)
			}
		}
	}
	for name, with := range map[string]func(*Zone){
		"an open zone":            func(*Zone) {},
		"a paused one":            func(z *Zone) { z.Paused = true },
		"4999 records":            func(z *Zone) { z.Total = 4999 },
		"one place in the quota":  quota(199, 200),
		"a quota nobody knows of": func(z *Zone) { z.Used = 200 },
	} {
		z := zone(t, "www A 203.0.113.10")
		with(&z)
		permitted(t, name, z, change(t, z, "+ api A 203.0.113.11"))
		if reason, text := z.Closed(); reason != "" || text != "" {
			t.Errorf("%s: closed for %q: %s", name, reason, text)
		}
	}
	for want, with := range map[string]func(*Zone){
		"status": func(z *Zone) { z.Status, z.Type = "pending", "partial" }, "partial": func(z *Zone) { z.Type, z.Total = "partial", 5001 },
		"large": func(z *Zone) { z.Total, z.InUse.Unread = 5001, []string{"the fleet"} }, "names": func(z *Zone) { z.InUse.Unread = []string{"the fleet"} },
	} {
		z := zone(t, "")
		with(&z)
		if got, _ := z.Closed(); got != want {
			t.Errorf("closed for %q, want %q", got, want)
		}
	}
}

func TestExamineLocks(t *testing.T) {
	const (
		bounce = "Cloudflare manages the names at and below cf-bounce.example.com"
		tunnel = `app.example.com is a tunnel host name; managed on the page "Hostnames" (/cloudflare/hostnames)`
	)
	z := zone(t, `
		@          MX 10 route1.mx.cloudflare.net. readonly routing
		workers    AAAA 100:: proxied readonly
		mail       MX 10 route2.mx.cloudflare.net. routing
		cf-bounce  MX 10 feedback.example.net.
		a.cf-bounce TXT "text"
		app        CNAME 6ff42ae2.cfargotunnel.com. proxied
		app        TXT "text"
		renamed    CNAME 7ff42ae2.cfargotunnel.com. proxied
		panel      CNAME 8ff42ae2.cfargotunnel.com. proxied
		www        A 203.0.113.10
	`)
	z.TunnelNames = []TunnelName{{Name: full("app"), RecordID: "app CNAME 6ff42ae2.cfargotunnel.com."},
		{Name: full("other"), RecordID: "renamed CNAME 7ff42ae2.cfargotunnel.com."}, {Name: full("panel")}, {Name: full("adding")}}
	z.InUse.Names = []core.UsedName{agentName, panelName, at("app", derpName)}
	for s, text := range map[string]string{
		"- @ MX 10 route1.mx.cloudflare.net.":                                          "Email Routing manages this record; change it at Cloudflare",
		"@ MX 10 route1.mx.cloudflare.net. > @ MX 10 route1.mx.cloudflare.net. ttl=60": "Email Routing manages this record; change it at Cloudflare",
		"- workers AAAA 100::":                                                         "Cloudflare manages this record",
		"- cf-bounce MX 10 feedback.example.net.":                                      bounce,
		`- a.cf-bounce TXT "text"`:                                                     bounce,
		`+ cf-bounce TXT "v=spf1 -all"`:                                                bounce,
		"www A 203.0.113.10 > www.cf-bounce A 203.0.113.10":                            bounce,
		"- app CNAME 6ff42ae2.cfargotunnel.com.":                                       tunnel,
		"app CNAME 6ff42ae2.cfargotunnel.com. > app CNAME web proxied":                 tunnel,
		"+ app A 203.0.113.10":                                                         tunnel,
		"+ adding CNAME web":                                                           strings.Replace(tunnel, "app", "adding", 1),
		"www A 203.0.113.10 > app A 203.0.113.10":                                      tunnel,
		"- renamed CNAME 7ff42ae2.cfargotunnel.com.":                                   strings.Replace(tunnel, "app", "other", 1),
		"- panel CNAME 8ff42ae2.cfargotunnel.com.":                                     `panel.example.com is a tunnel host name; managed on the page "Panel exposure" (/hosts/01J/panel)`,
		"panel CNAME 8ff42ae2.cfargotunnel.com. > panel CNAME 8ff42ae2.cfargotunnel.com. proxied ttl=60": `panel.example.com is a tunnel host name; managed on the page "Panel exposure" (/hosts/01J/panel)`,
	} {
		refusal(t, s, z, change(t, z, s), errcode.CloudflareRecordLocked, "", text)
	}
	for _, s := range []string{
		`- app TXT "text"`, `+ app TXT "more"`, "+ cf-bounce.sub A 203.0.113.10", "+ xcf-bounce A 203.0.113.10", "- www A 203.0.113.10",
		"- mail MX 10 route2.mx.cloudflare.net.", "mail MX 10 route2.mx.cloudflare.net. > mail MX 10 mx.example.net.",
	} {
		permitted(t, s, z, change(t, z, s))
	}
}

func TestExamineNamesInUse(t *testing.T) {
	const (
		away    = panelLoss + core.AdviceNewAddress + "; " + panelPage
		agents  = "agents.example.com is in use by the agents of db-1 and vps-1, and this change would take its address away; " + dialAdvice
		proxied = "agents.example.com is in use by the agents of db-1 and vps-1, which cannot pass Cloudflare's proxy; " + dialAdvice
		derp    = `derp.example.com is in use by the DERP server of vps-1, which cannot pass Cloudflare's proxy; managed on the page "DERP" (/derp)`
	)
	deep := strings.Replace(agents, "agents.", "a.b.", 1)
	for name, tc := range map[string]struct {
		used         []core.UsedName
		zone, change string
		text         string
	}{
		"the only address goes": {[]core.UsedName{panelName}, "panel A 203.0.113.10", "- panel A 203.0.113.10", away},
		"that of a DERP server goes": {[]core.UsedName{derpName}, "derp AAAA 2001:db8::1", "- derp AAAA 2001:db8::1",
			"derp.example.com is in use by the DERP server of vps-1, and this change would take its address away; " + core.AdviceNewAddress + `; managed on the page "DERP" (/derp)`},
		"it is replaced":                    {[]core.UsedName{panelName}, "panel A 203.0.113.10", "panel A 203.0.113.10 > panel A 203.0.113.11", away},
		"it moves to another name":          {[]core.UsedName{panelName}, "panel A 203.0.113.10", "panel A 203.0.113.10 > panel2 A 203.0.113.10", away},
		"the target of its CNAME goes":      {[]core.UsedName{panelName}, "panel CNAME web\nweb A 203.0.113.10", "- web A 203.0.113.10", away},
		"its CNAME gets another target":     {[]core.UsedName{panelName}, "panel CNAME web\nweb A 203.0.113.10", "panel CNAME web > panel CNAME shop.example.net.", panelLoss + cnameAdvice + "; " + panelPage},
		"its CNAME goes":                    {[]core.UsedName{panelName}, "panel CNAME home.example.net.", "- panel CNAME home.example.net.", panelLoss + cnameAdvice + "; " + panelPage},
		"the target of its CNAME is hidden": {[]core.UsedName{panelName}, "panel CNAME a.sub\na.sub A 203.0.113.10", "+ sub NS ns1.example.org.", panelLoss + panelPage},
		"other name servers get its name":   {[]core.UsedName{panelName}, "panel A 203.0.113.10", "+ panel NS ns1.example.org.", panelLoss + panelPage},
		"other ones than now get it":        {[]core.UsedName{panelName}, "panel NS ns1.example.org.", "panel NS ns1.example.org. > panel NS ns2.example.org.", panelLoss + nsAdvice + "; " + panelPage},
		"a new address leaves the wildcard": {[]core.UsedName{panelName}, "* A 203.0.113.10", "+ panel A 203.0.113.11", panelLoss + copyAdvice + "; " + panelPage},
		"nobody hands out its name server's address": {[]core.UsedName{at("panel.b", panelName)}, "b NS ns1.c\nc NS ns1.c\nc NS ns9.example.org.\nns1.c A 203.0.113.5", "- c NS ns1.c",
			strings.Replace(panelLoss, "panel.", "panel.b.", 1) + nsAdvice + "; " + panelPage},
		"another one takes the place of that name server": {[]core.UsedName{at("panel.b", panelName)}, "b NS ns1.c\nc NS ns1.c\nc NS ns9.example.org.\nns1.c A 203.0.113.5",
			"c NS ns1.c > c NS ns8.example.org.", strings.Replace(panelLoss, "panel.", "panel.b.", 1) + nsAdvice + "; " + panelPage},
		"its name server gets behind the proxy":       {[]core.UsedName{panelName}, "panel NS ns1\nns1 A 203.0.113.5", "+ ns1 A 203.0.113.6 proxied", panelLoss + panelPage},
		"other name servers get it from the wildcard": {[]core.UsedName{panelName}, "* A 203.0.113.10", "+ panel NS ns1.example.org.", panelLoss + panelPage},
		"a text moves to it from another name":        {[]core.UsedName{panelName}, "* A 203.0.113.10\nold TXT \"text\"", `old TXT "text" > panel TXT "text"`, panelLoss + copyAdvice + "; " + panelPage},
		"the wildcard of its target goes":             {[]core.UsedName{panelName}, "panel CNAME web\n* A 203.0.113.10", "- * A 203.0.113.10", panelLoss + copyAdvice + "; " + panelPage},
		"only the wildcard answers and goes":          {[]core.UsedName{agentName}, "* A 203.0.113.10", "- * A 203.0.113.10", agents},
		"the wildcard is replaced":                    {[]core.UsedName{agentName}, "* A 203.0.113.10", "* A 203.0.113.10 > * A 203.0.113.11", agents},
		"it leaves the wildcard":                      {[]core.UsedName{agentName}, "* A 203.0.113.10", `+ agents TXT "text"`, agents},
		"it leaves the wildcard for a tunnel": {[]core.UsedName{agentName}, "* A 203.0.113.10", "+ agents CNAME 6ff42ae2.cfargotunnel.com. proxied",
			agents},
		"a CNAME beside which no copy can stand": {[]core.UsedName{panelName}, "* A 203.0.113.10", "+ panel CNAME shop.example.net.", panelLoss + panelPage},
		"a name above it leaves the wildcard":    {[]core.UsedName{at("a.b", agentName)}, "* A 203.0.113.10", "+ b A 203.0.113.10", deep},
		"other name servers get a name above it": {[]core.UsedName{at("a.b", agentName)}, "a.b A 203.0.113.10", "+ b NS ns1.example.org.", deep},
		"the name servers that answer it go":     {[]core.UsedName{at("a.b", agentName)}, "b NS ns1.example.org.", "- b NS ns1.example.org.", deep},
		"they go, and a wildcard answers":        {[]core.UsedName{at("a.b", agentName)}, "b NS ns1.example.org.\n* A 203.0.113.99", "- b NS ns1.example.org.", deep},
		"they go, and a record of its own does":  {[]core.UsedName{at("a.b", agentName)}, "b NS ns1.example.org.\na.b A 203.0.113.10", "- b NS ns1.example.org.", deep},
		"the same one is asked for another name": {[]core.UsedName{at("a.b", agentName)}, "b NS ns1.example.org.\nc NS ns1.example.org.\n* CNAME home.c", "- b NS ns1.example.org.", deep},
		"they are replaced":                      {[]core.UsedName{at("a.b", agentName)}, "b NS ns1.example.org.", "b NS ns1.example.org. > b NS ns1.example.net.", deep},
		"those of its CNAME's target are": {[]core.UsedName{agentName}, "agents CNAME a.b\nb NS ns1.example.org.", "b NS ns1.example.org. > b NS ns1.example.net.",
			agents},
		"others answer a name above it": {[]core.UsedName{at("a.b.c", agentName)}, "b.c NS ns1.example.org.", "+ c NS ns2.example.org.",
			strings.Replace(agents, "agents.", "a.b.c.", 1)},
		"the address of its name server goes": {[]core.UsedName{at("a.b", agentName)}, "b NS ns1.b\nns1.b A 203.0.113.5", "- ns1.b A 203.0.113.5", deep},
		"it changes":                          {[]core.UsedName{at("a.b", agentName)}, "b NS ns1.b\nns1.b A 203.0.113.5", "ns1.b A 203.0.113.5 > ns1.b A 203.0.113.6", deep},
		"it gets behind the proxy":            {[]core.UsedName{at("a.b", agentName)}, "b NS ns1\nns1 A 203.0.113.5", "ns1 A 203.0.113.5 > ns1 A 203.0.113.5 proxied", deep},
		"its name server is delegated, and other ones answer that": {[]core.UsedName{at("a.b", agentName)}, "b NS ns1.c\nc NS ns1.example.org.",
			"c NS ns1.example.org. > c NS ns2.example.org.", deep},
		"one user is away, another is there": {[]core.UsedName{newAgents, agentName}, "agents A 203.0.113.10", "- agents A 203.0.113.10", agents},
		"the proxy is switched on":           {[]core.UsedName{agentName}, "agents A 203.0.113.10", "agents A 203.0.113.10 > agents A 203.0.113.10 proxied", proxied},
		"that of the wildcard is":            {[]core.UsedName{agentName}, "* A 203.0.113.10", "* A 203.0.113.10 > * A 203.0.113.10 proxied", proxied},
		"that of its CNAME's target is":      {[]core.UsedName{agentName}, "agents CNAME web\nweb A 203.0.113.10", "web A 203.0.113.10 > web A 203.0.113.10 proxied", proxied},
		"a proxied address comes beside its own": {[]core.UsedName{agentName}, "agents A 203.0.113.10", "+ agents A 203.0.113.11 proxied",
			proxied},
		"the first address is proxied":      {[]core.UsedName{agentName}, "", "+ agents A 203.0.113.11 proxied", proxied},
		"a new address does not help there": {[]core.UsedName{derpName}, "derp A 203.0.113.10", "derp A 203.0.113.10 > derp A 203.0.113.10 proxied", derp},
	} {
		z := zone(t, tc.zone)
		z.InUse.Names = tc.used
		refusal(t, name, z, change(t, z, tc.change), errcode.CloudflareRecordLocked, "", tc.text)
		z.Paused = true
		refusal(t, name+", in a paused zone", z, change(t, z, tc.change), errcode.CloudflareRecordLocked, "", tc.text)
	}

	z := zone(t, "app.sub CNAME 6ff42ae2.cfargotunnel.com. proxied")
	z.TunnelNames = []TunnelName{{Name: full("app.sub"), RecordID: "app.sub CNAME 6ff42ae2.cfargotunnel.com."}}
	refusal(t, "a tunnel host name", z, change(t, z, "+ sub NS ns1.example.org."), errcode.CloudflareRecordLocked, "",
		`app.sub.example.com is a tunnel host name, and this change would take its address away; managed on the page "Hostnames" (/cloudflare/hostnames)`)
	// Other name servers do not lead to its tunnel, so nothing holds on to them.
	z = zone(t, "app.sub CNAME 6ff42ae2.cfargotunnel.com. proxied\nsub NS ns1.example.org.")
	z.TunnelNames = []TunnelName{{Name: full("app.sub"), RecordID: "app.sub CNAME 6ff42ae2.cfargotunnel.com."}}
	if got := findings(t, "a tunnel host name is hidden by others", z, change(t, z, "sub NS ns1.example.org. > sub NS ns2.example.org.")); got != nil {
		t.Errorf("a hidden tunnel host name, other name servers: %q", got)
	}
	back := []string{"cloudflare.names/delegation/app.sub.example.com: 1 name at or below sub.example.com answers from here again: app.sub.example.com."}
	if got := findings(t, "a tunnel host name comes back", z, change(t, z, "- sub NS ns1.example.org.")); !slices.Equal(got, back) {
		t.Errorf("a hidden tunnel host name comes back: %q, want %q", got, back)
	}

	const offline = "cloudflare.names/idle/agents.example.com/core: agents.example.com is in use by the agents of db-1 and vps-1, now offline. " +
		"An agent comes back only when this name leads to this controller."
	for name, tc := range map[string]struct {
		used         []core.UsedName
		zone, change string
		want         []string
	}{
		"a new address beside the old one": {[]core.UsedName{panelName}, "panel A 203.0.113.10", "+ panel A 203.0.113.11",
			[]string{"cloudflare.names/used/panel.example.com/panel: panel.example.com is in use by the panel. Part of its visitors would go to the new address."}},
		"one of two addresses goes": {[]core.UsedName{panelName}, "panel A 203.0.113.10\npanel A 203.0.113.11", "- panel A 203.0.113.11",
			[]string{"cloudflare.names/used/panel.example.com/panel: panel.example.com is in use by the panel. It would no longer answer 203.0.113.11."}},
		"one of two addresses is replaced": {[]core.UsedName{panelName}, "panel A 203.0.113.10\npanel A 203.0.113.11", "panel A 203.0.113.11 > panel A 203.0.113.12",
			[]string{"cloudflare.names/used/panel.example.com/panel: panel.example.com is in use by the panel. Part of its visitors would go to the new address."}},
		"one more name server": {[]core.UsedName{at("a.b", agentName)}, "b NS ns1.example.org.", "+ b NS ns2.example.org.",
			[]string{"cloudflare.names/used/a.b.example.com/core: a.b.example.com is in use by the agents of db-1 and vps-1. Part of its visitors would be answered by the new name server."}},
		"one of two name servers goes": {[]core.UsedName{at("a.b", agentName)}, "b NS ns1.example.org.\nb NS ns2.example.org.", "- b NS ns1.example.org.",
			[]string{"cloudflare.names/used/a.b.example.com/core: a.b.example.com is in use by the agents of db-1 and vps-1. It would no longer be answered by ns1.example.org."}},
		"its name server comes out of the proxy": {[]core.UsedName{at("a.b", agentName)}, "b NS ns1.b\nns1.b A 203.0.113.5 proxied", "ns1.b A 203.0.113.5 > ns1.b A 203.0.113.5",
			[]string{"cloudflare.names/used/a.b.example.com/core: a.b.example.com is in use by the agents of db-1 and vps-1. Part of its visitors would be answered by the new name server."}},
		"two users of one name": {[]core.UsedName{agentName, at("agents", derpName)}, "agents A 203.0.113.10", "+ agents A 203.0.113.11",
			[]string{"cloudflare.names/used/agents.example.com/core: agents.example.com is in use by the agents of db-1 and vps-1. Part of its visitors would go to the new address.",
				"cloudflare.names/used/agents.example.com/derp: agents.example.com is in use by the DERP server of vps-1. Part of its visitors would go to the new address."}},
		"the panel behind the proxy": {[]core.UsedName{panelName}, "panel A 203.0.113.10", "panel A 203.0.113.10 > panel A 203.0.113.10 proxied",
			[]string{"cloudflare.names/proxied/panel.example.com/panel: The panel would see Cloudflare's addresses instead of its visitors', and its sign-in limit counts by address."}},
		"offline agents, the address goes":   {[]core.UsedName{idle(agentName)}, "agents A 203.0.113.10", "- agents A 203.0.113.10", []string{offline}},
		"offline agents, it is corrected":    {[]core.UsedName{idle(agentName)}, "agents A 203.0.113.10", "agents A 203.0.113.10 > agents A 203.0.113.11", []string{offline}},
		"offline agents, the proxy":          {[]core.UsedName{idle(agentName)}, "agents A 203.0.113.10", "agents A 203.0.113.10 > agents A 203.0.113.10 proxied", []string{offline}},
		"offline agents, other name servers": {[]core.UsedName{idle(agentName)}, "agents NS ns1.example.org.", "agents NS ns1.example.org. > agents NS ns2.example.org.", []string{offline}},
		"a panel that nobody reaches, the proxy": {[]core.UsedName{idle(panelName)}, "panel A 203.0.113.10", "panel A 203.0.113.10 > panel A 203.0.113.10 proxied",
			[]string{"cloudflare.names/proxied/panel.example.com/panel: The panel would see Cloudflare's addresses instead of its visitors', and its sign-in limit counts by address."}},
		"new agents": {[]core.UsedName{newAgents}, "agents A 203.0.113.10", "- agents A 203.0.113.10",
			[]string{"cloudflare.names/idle/agents.example.com/core: New agents are told to dial agents.example.com (--agent-advertise)."}},
		"offline and new agents": {[]core.UsedName{idle(agentName), newAgents}, "agents A 203.0.113.10", "- agents A 203.0.113.10", []string{offline}},
		"a server that is not reached": {[]core.UsedName{idle(derpName)}, "derp A 203.0.113.10", "- derp A 203.0.113.10",
			[]string{"cloudflare.names/idle/derp.example.com/derp: derp.example.com belongs to the DERP server of vps-1, which Darkpanel does not reach there now."}},

		"offline agents, a second address": {[]core.UsedName{idle(agentName)}, "agents A 203.0.113.10", "+ agents A 203.0.113.11", nil},
		"the first address":                {[]core.UsedName{panelName, agentName}, "", "+ agents A 203.0.113.10", nil},
		"TTL and comment":                  {[]core.UsedName{panelName}, "panel A 203.0.113.10", "panel A 203.0.113.10 > panel A 203.0.113.10 ttl=60", nil},
		"the wildcard answers the same":    {[]core.UsedName{panelName}, "panel A 203.0.113.10\n* A 203.0.113.10", "- panel A 203.0.113.10", nil},
		"a record of another kind":         {[]core.UsedName{panelName}, "panel A 203.0.113.10", `+ panel TXT "text"`, nil},
		"a name of another domain":         {[]core.UsedName{at("panel.example.org.", panelName)}, "www2 A 203.0.113.10", "- www2 A 203.0.113.10", nil},
		"the first name servers":           {[]core.UsedName{agentName}, "", "+ agents NS ns1.example.org.", nil},
		"the same one for the name above it": {[]core.UsedName{at("a.b", agentName)}, "a.b NS ns1.example.org.", "+ b NS ns1.example.org.",
			[]string{"cloudflare.names/delegation/a.b.example.com: 1 name at or below b.example.com stops answering from here: a.b.example.com."}},
		"proxied already, and it stays":             {[]core.UsedName{at("agents", panelName), agentName}, "agents A 203.0.113.10 proxied", "agents A 203.0.113.10 > agents A 203.0.113.10 proxied ttl=1", nil},
		"the proxy goes from the name of the panel": {[]core.UsedName{panelName}, "panel A 203.0.113.10 proxied\nssh A 203.0.113.10", "panel A 203.0.113.10 > panel A 203.0.113.10", nil},
	} {
		z := zone(t, tc.zone)
		z.InUse.Names = tc.used
		if got := findings(t, name, z, change(t, z, tc.change)); !slices.Equal(got, tc.want) {
			t.Errorf("%s: findings\n%s\nwant\n%s", name, strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
		}
	}
}

// TestExamineNames: the rules on names in use are asked alone, and what is
// wrong with the change besides does not matter to them.
func TestExamineNames(t *testing.T) {
	const tunnel = "+ agents CNAME 6ff42ae2.cfargotunnel.com. proxied"
	const unsaid = "vps-1 and db-1 do not say which address they dial; if it is this name they go offline, so update their agents first"
	large := func(z *Zone) { z.Total = 5001 }
	silent := func(z *Zone) { z.InUse.Silent = []string{"vps-1", "db-1"} }
	for name, tc := range map[string]struct {
		used         []core.UsedName
		with         func(*Zone)
		zone, change string
		want         []string
		refused      string
	}{
		"a name that nobody uses":       {nil, nil, "* A 203.0.113.10", tunnel, nil, ""},
		"it leaves the wildcard":        {[]core.UsedName{agentName}, nil, "* A 203.0.113.10", tunnel, nil, "agents.example.com is in use by the agents of db-1 and vps-1, and this change would take its address away; " + dialAdvice},
		"the domain has another reason": {[]core.UsedName{agentName}, func(z *Zone) { z.Status = "pending" }, "", "+ www A 203.0.113.10", nil, ""},
		"offline and new agents": {[]core.UsedName{idle(agentName), newAgents}, nil, "* A 203.0.113.10", tunnel,
			[]string{"agents.example.com is in use by the agents of db-1 and vps-1, now offline. An agent comes back only when this name leads to this controller."}, ""},
		"other guards say nothing": {[]core.UsedName{panelName}, nil, "@ MX 10 www\n* A 203.0.113.10", "+ www CNAME 6ff42ae2.cfargotunnel.com. proxied", nil, ""},
		"a source that cannot be read": {nil, func(z *Zone) { z.InUse.Unread = []string{"the DERP module"} }, "", tunnel, nil,
			"Darkpanel cannot read which names the DERP module uses, so it changes no record; the controller's log says why"},
		"the name itself in a large domain": {[]core.UsedName{panelName}, large, "", "+ panel CNAME 6ff42ae2.cfargotunnel.com. proxied", nil,
			"panel.example.com is in use by the panel, and example.com holds 5001 records, too many to see what this change would do to it; " + panelPage},
		"another one there":                         {[]core.UsedName{panelName, at("a.agents", agentName)}, large, "* A 203.0.113.10", tunnel, nil, ""},
		"new agents there":                          {[]core.UsedName{newAgents}, large, "", tunnel, []string{"New agents are told to dial agents.example.com (--agent-advertise)."}, ""},
		"hosts that do not say what they dial":      {nil, silent, "* A 203.0.113.10", tunnel, []string{unsaid}, ""},
		"they are not answered under this name now": {nil, silent, "", tunnel, nil, ""},
		"such hosts in a large domain":              {nil, func(z *Zone) { large(z); silent(z) }, "", tunnel, []string{unsaid}, ""},
		"such hosts beside new agents": {[]core.UsedName{newAgents}, silent, "* A 203.0.113.10", tunnel,
			[]string{"New agents are told to dial agents.example.com (--agent-advertise).", unsaid}, ""},
	} {
		z := zone(t, tc.zone)
		z.InUse.Names = tc.used
		if tc.with != nil {
			tc.with(&z)
		}
		got, err := ExamineNames(z, change(t, z, tc.change))
		var e *errcode.Error
		switch {
		case tc.refused == "" && err != nil || !slices.Equal(got, tc.want):
			t.Errorf("%s: %q, %v; want %q", name, got, err, tc.want)
		case tc.refused != "" && (!errors.As(err, &e) || e.Code != errcode.CloudflareRecordLocked || e.Detail != tc.refused):
			t.Errorf("%s: %v\nwant %s: %s", name, err, errcode.CloudflareRecordLocked, tc.refused)
		}
	}
}

// TestAdvice: what a refusal says that helps can be done here, and what was refused can be done after it.
func TestAdvice(t *testing.T) {
	for name, tc := range map[string]struct{ zone, change, advice, first string }{
		"an address goes":                 {"panel A 203.0.113.10", "- panel A 203.0.113.10", core.AdviceNewAddress, "+ panel A 203.0.113.11"},
		"it is replaced":                  {"panel A 203.0.113.10", "panel A 203.0.113.10 > panel A 203.0.113.12", core.AdviceNewAddress, "+ panel A 203.0.113.11"},
		"that of its CNAME's target goes": {"panel CNAME web\nweb A 203.0.113.10", "- web A 203.0.113.10", core.AdviceNewAddress, "+ web A 203.0.113.11"},
		"that of its name server goes":    {"panel NS ns1.panel\nns1.panel A 203.0.113.5", "- ns1.panel A 203.0.113.5", core.AdviceNewAddress, "+ ns1.panel A 203.0.113.6"},
		"the wildcard goes":               {"* A 203.0.113.10", "- * A 203.0.113.10", copyAdvice, "+ panel A 203.0.113.10"},
		"the wildcard is replaced":        {"* A 203.0.113.10", "* A 203.0.113.10 > * A 203.0.113.11", copyAdvice, "+ panel A 203.0.113.10"},
		"a wildcard that is a CNAME goes": {"* CNAME home.example.net.", "- * CNAME home.example.net.", copyAdvice, "+ panel CNAME home.example.net."},
		"a new address of its own":        {"* A 203.0.113.10", "+ panel A 203.0.113.11", copyAdvice, "+ panel A 203.0.113.10"},
		"a text for its CNAME's target":   {"panel CNAME web\n* A 203.0.113.10", `+ web TXT "text"`, copyAdvice, "+ web A 203.0.113.10"},
		"a text for its name server":      {"panel NS ns1\n* A 203.0.113.5", `+ ns1 TXT "text"`, copyAdvice, "+ ns1 A 203.0.113.5"},
	} {
		z := zone(t, tc.zone)
		z.InUse.Names = []core.UsedName{panelName}
		refusal(t, name, z, change(t, z, tc.change), errcode.CloudflareRecordLocked, "", panelLoss+tc.advice+"; "+panelPage)
		first := change(t, z, tc.first)
		if _, err := Examine(z, first); err != nil {
			t.Errorf("%s: %s: %v", name, tc.first, err)
		}
		z = z.With(first)
		if _, err := Examine(z, change(t, z, tc.change)); err != nil {
			t.Errorf("%s: %s after %s: %v", name, tc.change, tc.first, err)
		}
	}
}

func TestExamineConflicts(t *testing.T) {
	const ten = "sub NS ns0.example.org.\nsub NS ns1.example.org.\nsub NS ns2.example.org.\nsub NS ns3.example.org.\nsub NS ns4.example.org.\n" +
		"sub NS ns5.example.org.\nsub NS ns6.example.org.\nsub NS ns7.example.org.\nsub NS ns8.example.org.\nsub NS ns9.example.org."
	for name, tc := range map[string]struct{ zone, change, path, text string }{
		"a CNAME beside an address":    {"www A 203.0.113.10", "+ www CNAME web", "/name", "www.example.com has an A record; delete it or change it first"},
		"a CNAME beside a CNAME":       {"www CNAME web", "+ www CNAME web2", "/name", "www.example.com has a CNAME record; delete it or change it first"},
		"an address beside a CNAME":    {"www CNAME web", "+ www AAAA 2001:db8::1", "/name", "www.example.com has a CNAME record; delete it or change it first"},
		"the same by a new name":       {"www CNAME web\napi A 203.0.113.10", "api A 203.0.113.10 > www A 203.0.113.10", "/newName", "www.example.com has a CNAME record; delete it or change it first"},
		"NS beside a text":             {`sub TXT "text"`, "+ sub NS ns1.example.org.", "/name", "sub.example.com has a TXT record; delete it or change it first"},
		"a mail server beside NS":      {"sub NS ns1.example.org.", "+ sub MX 10 mx.example.net.", "/name", "sub.example.com has an NS record; delete it or change it first"},
		"the same address":             {"www A 203.0.113.10", "+ www A 203.0.113.10 proxied", "/name", "the same record exists already"},
		"the same mail server":         {"@ MX 10 mx.example.net.", "+ @ MX 10 mx.example.net.", "/name", "the same record exists already"},
		"the same text":                {`@ TXT "text"`, `+ @ TXT "te\xt"`, "/name", "the same record exists already"},
		"the same by its new name":     {"www A 203.0.113.10\napi A 203.0.113.10", "api A 203.0.113.10 > www A 203.0.113.10", "/newName", "the same record exists already"},
		"by its name and its value":    {"www A 203.0.113.10\napi A 203.0.113.11", "api A 203.0.113.11 > www A 203.0.113.10", "/newName", "the same record exists already"},
		"by its value alone":           {"www A 203.0.113.10\nwww A 203.0.113.11", "www A 203.0.113.11 > www A 203.0.113.10", "/content", "the same record exists already"},
		"by its mail server":           {"@ MX 10 mx1.example.net.\n@ MX 20 mx2.example.net.", "@ MX 20 mx2.example.net. > @ MX 10 mx1.example.net.", "/content", "the same record exists already"},
		"by its priority":              {"@ MX 10 mx.example.net.\n@ MX 20 mx.example.net.", "@ MX 20 mx.example.net. > @ MX 10 mx.example.net.", "/priority", "the same record exists already"},
		"a service by its priority":    {"_a._tcp SRV 1 2 3 web\n_a._tcp SRV 9 2 3 web", "_a._tcp SRV 9 2 3 web > _a._tcp SRV 1 2 3 web", "/priority", "the same record exists already"},
		"a service by its weight":      {"_a._tcp SRV 1 2 3 web\n_a._tcp SRV 1 9 3 web", "_a._tcp SRV 1 9 3 web > _a._tcp SRV 1 2 3 web", "/weight", "the same record exists already"},
		"a service by its port":        {"_a._tcp SRV 1 2 3 web\n_a._tcp SRV 1 2 9 web", "_a._tcp SRV 1 2 9 web > _a._tcp SRV 1 2 3 web", "/port", "the same record exists already"},
		"a service by its target":      {"_a._tcp SRV 1 2 3 web\n_a._tcp SRV 9 9 9 api", "_a._tcp SRV 9 9 9 api > _a._tcp SRV 1 2 3 web", "/target", "the same record exists already"},
		"a CAA record by its flags":    {"@ CAA 0 issue \"a.example\"\n@ CAA 128 issue \"a.example\"", `@ CAA 128 issue "a.example" > @ CAA 0 issue "a.example"`, "/flags", "the same record exists already"},
		"a CAA record by its tag":      {"@ CAA 0 issue \"a.example\"\n@ CAA 0 issuewild \"a.example\"", `@ CAA 0 issuewild "a.example" > @ CAA 0 issue "a.example"`, "/tag", "the same record exists already"},
		"a CAA record by its value":    {"@ CAA 0 issue \"a.example\"\n@ CAA 128 issuewild \"b.example\"", `@ CAA 128 issuewild "b.example" > @ CAA 0 issue "a.example"`, "/value", "the same record exists already"},
		"an eleventh by its new name":  {ten + "\nold NS ns10.example.org.", "old NS ns10.example.org. > sub NS ns10.example.org.", "/newName", "sub.example.com has 10 NS records already, and Cloudflare takes no more"},
		"an eleventh name server":      {ten, "+ sub NS ns10.example.org.", "/name", "sub.example.com has 10 NS records already, and Cloudflare takes no more"},
		"a CNAME to itself":            {"", "+ www CNAME www", "/content", "a CNAME record cannot point to its own name"},
		"an edit to itself":            {"www CNAME web", "www CNAME web > www CNAME www", "/content", "a CNAME record cannot point to its own name"},
		"NS of the domain":             {"@ A 203.0.113.10", "+ @ NS ns1.example.org.", "/name", "Cloudflare ignores NS records on the domain itself"},
		"NS renamed to the domain":     {"sub NS ns1.example.org.", "sub NS ns1.example.org. > @ NS ns1.example.org.", "/newName", "Cloudflare ignores NS records on the domain itself"},
		"a name of another domain":     {"", "+ www.example.org. A 203.0.113.10", "/name", "www.example.org is not in example.com"},
		"a new name in another domain": {"www A 203.0.113.10", "www A 203.0.113.10 > badexample.com. A 203.0.113.10", "/newName", "badexample.com is not in example.com"},
	} {
		z := zone(t, tc.zone)
		refusal(t, name, z, change(t, z, tc.change), errcode.InvalidInput, tc.path, tc.text)
	}

	z := zone(t, "api A 203.0.113.10")
	for _, s := range []string{"- api A 203.0.113.10", "api A 203.0.113.10 > api2 A 203.0.113.10"} {
		c := change(t, z, s)
		c.Name = "www.example.com"
		refusal(t, s+", under another name", z, c, errcode.InvalidInput, "/name", "the record is named api.example.com now")
	}

	for name, tc := range map[string]struct{ zone, change string }{
		"DS beside NS":                         {"sub NS ns1.example.org.", "+ sub DS 2371 13 2 AB"},
		"NS beside DS":                         {"sub DS 2371 13 2 AB", "+ sub NS ns1.example.org."},
		"a second name server":                 {"sub NS ns1.example.org.", "+ sub NS ns2.example.org."},
		"a second address":                     {"www A 203.0.113.10", "+ www A 203.0.113.11"},
		"a text beside a CNAME":                {"www CNAME web", `+ www TXT "text"`},
		"a CNAME beside a text":                {`www TXT "text"`, "+ www CNAME web"},
		"an address beside NS of the domain":   {"@ NS ns1.example.org.", "+ @ A 203.0.113.10"},
		"the same mail server, other priority": {"@ MX 10 mx.example.net.", "+ @ MX 20 mx.example.net."},
		"an edit of one of ten name servers":   {ten, "sub NS ns0.example.org. > sub NS ns10.example.org."},
		"an edit of the TTL beside a twin":     {`www TXT "text"` + "\n" + `www TXT "te\xt"`, `www TXT "text" > www TXT "text" ttl=60`},
		"an edit of the TTL of a circle":       {"www CNAME www", "www CNAME www > www CNAME www ttl=60"},
		"an edit of NS of the domain":          {"@ NS ns1.example.org.", "@ NS ns1.example.org. > @ NS ns1.example.org. ttl=60"},
		"another value for it":                 {"@ NS ns1.example.org.", "@ NS ns1.example.org. > @ NS ns2.example.org."},
		"its deletion":                         {"@ NS ns1.example.org.\n@ A 203.0.113.10", "- @ NS ns1.example.org."},
		"another name for it":                  {"@ NS ns1.example.org.", "@ NS ns1.example.org. > sub NS ns1.example.org."},
		"an edit of one of eleven":             {ten + "\nsub NS ns10.example.org.", "sub NS ns0.example.org. > sub NS ns11.example.org."},
		"another value for NS beside a text":   {`sub NS ns1.example.org.` + "\n" + `sub TXT "text"`, "sub NS ns1.example.org. > sub NS ns2.example.org."},
		"NS goes from beside a text":           {`sub NS ns1.example.org.` + "\n" + `sub TXT "text"`, "- sub NS ns1.example.org."},
		"NS moves away from there":             {`sub NS ns1.example.org.` + "\n" + `sub TXT "text"`, "sub NS ns1.example.org. > new NS ns1.example.org."},
		"the text goes from there":             {`sub NS ns1.example.org.` + "\n" + `sub TXT "text"`, `- sub TXT "text"`},
		"an address goes from beside NS":       {"sub NS ns1.example.org.\nsub A 203.0.113.10", "- sub A 203.0.113.10"},
		"one of eleven name servers goes":      {ten + "\nsub NS ns10.example.org.", "- sub NS ns0.example.org."},
		"a twin goes":                          {`www TXT "text"` + "\n" + `www TXT "te\xt"`, `- www TXT "text"`},
		"a twin gets another value":            {`www TXT "text"` + "\n" + `www TXT "te\xt"`, `www TXT "text" > www TXT "more"`},
		"a circle goes":                        {"www CNAME www", "- www CNAME www"},
	} {
		z := zone(t, tc.zone)
		permitted(t, name, z, change(t, z, tc.change))
	}
}

// TestExamineOrder: of two reasons against a change the one that stands first in this list is said, whatever a person
// could do about the other.
func TestExamineOrder(t *testing.T) {
	const tunnel = "6ff42ae2.cfargotunnel.com."
	app := []TunnelName{{Name: full("app")}}
	full200 := func(z *Zone) { q := 200; z.Used, z.Quota = 200, &q }
	for _, tc := range []struct {
		upper, lower string
		zone, change string
		with         func(*Zone)
		text         string
	}{
		{"the state of the domain", "its size", "", "+ www A 203.0.113.10", func(z *Zone) { z.Status, z.Total = "pending", 5001 }, "example.com is not active at Cloudflare (pending); its records are shown only"},
		{"its size", "names in use that cannot be read", "", "+ www A 203.0.113.10", func(z *Zone) { z.Total, z.InUse.Unread = 5001, []string{"the fleet"} },
			"example.com holds 5001 records; a domain with more than 5000 is shown only"},
		{"names in use that cannot be read", "no room for one more", "", "+ www A 203.0.113.10", func(z *Zone) { z.Total, z.InUse.Unread = 5000, []string{"the fleet"} },
			"Darkpanel cannot read which names the fleet uses, so it changes no record; the controller's log says why"},
		{"no room for one more", "a record of Cloudflare", "", "+ cf-bounce A 203.0.113.10", func(z *Zone) { z.Total = 5000 }, "example.com holds 5000 records; with one more it would be shown only"},
		{"a record of Cloudflare", "that of a tunnel host name", "app CNAME " + tunnel + " readonly", "- app CNAME " + tunnel, func(z *Zone) { z.TunnelNames = app }, "Cloudflare manages this record"},
		{"the record of a tunnel host name", "a name in use loses its address", "app CNAME " + tunnel + "\npanel CNAME app", "- app CNAME " + tunnel,
			func(z *Zone) { z.TunnelNames, z.InUse.Names = app, []core.UsedName{panelName} }, `app.example.com is a tunnel host name; managed on the page "Hostnames" (/cloudflare/hostnames)`},
		{"a name in use loses its address", "a tunnel host name loses its", "* CNAME " + tunnel, "- * CNAME " + tunnel,
			func(z *Zone) { z.TunnelNames, z.InUse.Names = app, []core.UsedName{agentName} },
			"agents.example.com is in use by the agents of db-1 and vps-1, and this change would take its address away; " + dialAdvice},
		{"a tunnel host name loses its address", "a name in use is proxied", "* CNAME " + tunnel + " proxied\nagents A 203.0.113.10", "* CNAME " + tunnel + " > agents CNAME " + tunnel + " proxied",
			func(z *Zone) { z.TunnelNames, z.InUse.Names = app, []core.UsedName{agentName} },
			`app.example.com is a tunnel host name, and this change would take its address away; managed on the page "Hostnames" (/cloudflare/hostnames)`},
		{"a name in use is proxied", "the quota", "agents A 203.0.113.10", "+ agents A 203.0.113.11 proxied", func(z *Zone) { full200(z); z.InUse.Names = []core.UsedName{agentName} },
			"agents.example.com is in use by the agents of db-1 and vps-1, which cannot pass Cloudflare's proxy; " + dialAdvice},
		{"a name in use loses its address", "the record has another name", "agents A 203.0.113.10", "agents A 203.0.113.10 > agents A 203.0.113.11 called=www", func(z *Zone) { z.InUse.Names = []core.UsedName{agentName} },
			"agents.example.com is in use by the agents of db-1 and vps-1, and this change would take its address away; " + dialAdvice},
		{"the quota", "a name of another domain", "", "+ www.example.org. A 203.0.113.10", full200, "example.com holds 200 of 200 records"},
		{"the record has another name", "the new name is of another domain", "www A 203.0.113.10", "www A 203.0.113.10 > www.example.org. A 203.0.113.10 called=api", nil, "the record is named www.example.com now"},
		{"the record has another name", "a record that excludes it", "www CNAME web\napi A 203.0.113.10", "api A 203.0.113.10 > www A 203.0.113.10 called=web", nil, "the record is named api.example.com now"},
		{"a name of another domain", "a record that excludes it", "www.example.org. CNAME web", "+ www.example.org. A 203.0.113.10", nil, "www.example.org is not in example.com"},
		{"a record that excludes it", "a CNAME to itself", "www A 203.0.113.10", "+ www CNAME www", nil, "www.example.com has an A record; delete it or change it first"},
		{"a record that excludes it", "NS of the domain", "@ NS ns1.example.org.", "+ @ NS ns1.example.org.", nil, "the same record exists already"},
		{"a record that excludes it", "the proxy", "www CNAME web", "+ www A 10.0.0.5 proxied", nil, "www.example.com has a CNAME record; delete it or change it first"},
		{"a CNAME to itself", "the proxy", "", "+ dkim.amazonses.com. CNAME dkim.amazonses.com. proxied", func(z *Zone) { z.Name = "amazonses.com" }, "a CNAME record cannot point to its own name"},
	} {
		z := zone(t, tc.zone)
		if tc.with != nil {
			tc.with(&z)
		}
		s, called, wrong := strings.Cut(tc.change, " called=")
		c := change(t, z, s)
		if wrong {
			c.Name = full(called)
		}
		if _, err := Examine(z, c); err == nil || errcode.From(err).Detail != tc.text {
			t.Errorf("%s before %s: %v, want %s", tc.upper, tc.lower, err, tc.text)
		}
	}
}

func TestExamineProxy(t *testing.T) {
	for name, tc := range map[string]struct{ zone, change, value string }{
		"a private address":              {"", "+ www A 10.0.0.5 proxied", "10.0.0.5"},
		"a loopback address":             {"", "+ www AAAA ::1 proxied", "::1"},
		"a link-local address":           {"", "+ www A 169.254.0.5 proxied", "169.254.0.5"},
		"an address of Tailscale":        {"", "+ www A 100.64.0.5 proxied", "100.64.0.5"},
		"its IPv6 address":               {"", "+ www AAAA fd7a:115c:a1e0::5 proxied", "fd7a:115c:a1e0::5"},
		"a private one while proxied":    {"www A 203.0.113.10 proxied", "www A 203.0.113.10 > www A 10.0.0.5 proxied", "10.0.0.5"},
		"a target refused by its name":   {"", "+ k CNAME dkim2.mcsv.net. proxied", "dkim2.mcsv.net"},
		"one refused with all below it":  {"", "+ k CNAME dkim.amazonses.com. proxied", "dkim.amazonses.com"},
		"one below it":                   {"", "+ k CNAME abc.dkim.amazonses.com. proxied", "abc.dkim.amazonses.com"},
		"one below a name":               {"", "+ k CNAME a.acm-validations.aws. proxied", "a.acm-validations.aws"},
		"a record that is not proxiable": {"www A 1.1.1.1 unproxiable", "www A 1.1.1.1 > www A 1.1.1.1 proxied", "1.1.1.1"},
	} {
		z := zone(t, tc.zone)
		refusal(t, name, z, change(t, z, tc.change), errcode.InvalidInput, "/proxied", "Cloudflare cannot proxy "+tc.value)
	}
	for name, tc := range map[string]struct{ zone, change string }{
		"a public address":                                     {"", "+ www A 203.0.113.10 proxied"},
		"a private address with private routing":               {"", "+ www A 10.0.0.5 proxied private"},
		"another one":                                          {"www A 10.0.0.5 proxied private", "www A 10.0.0.5 > www A 10.0.0.6 proxied"},
		"a private address without the proxy":                  {"", "+ www A 10.0.0.5"},
		"the address for names without a server":               {"", "+ www AAAA 100:: proxied"},
		"the name above those that are refused":                {"", "+ k CNAME onmicrosoft.com. proxied"},
		"one that ends alike":                                  {"", "+ k CNAME xdkim.amazonses.com. proxied"},
		"a refused target without the proxy":                   {"", "+ k CNAME dkim2.mcsv.net."},
		"a public address in the same change":                  {"www A 10.0.0.5 unproxiable", "www A 10.0.0.5 > www A 203.0.113.10 proxied"},
		"another change of a proxied record that says nothing": {"www A 203.0.113.10 proxied unproxiable", "www A 203.0.113.10 > www2 A 203.0.113.10 proxied"},
		"the proxy goes":                                       {"www A 203.0.113.10 proxied", "www A 203.0.113.10 > www A 203.0.113.10"},
		"it goes from a private address":                       {"www A 10.0.0.5 proxied unproxiable", "www A 10.0.0.5 > www A 10.0.0.5"},
		"a proxied private address goes":                       {"www A 10.0.0.5 proxied unproxiable", "- www A 10.0.0.5"},
	} {
		z := zone(t, tc.zone)
		permitted(t, name, z, change(t, z, tc.change))
	}
}

// TestWith: a changed record keeps its place, a new one comes last, the counts follow, and z itself stays.
func TestWith(t *testing.T) {
	z := zone(t, "a A 203.0.113.1\nb A 203.0.113.2\nc A 203.0.113.3")
	z.Total, z.Used = 3, 3
	gone := line(t, "d A 203.0.113.4")
	added := line(t, "e A 203.0.113.5")
	for name, tc := range map[string]struct {
		change Change
		want   string
	}{
		"a new record":              {change(t, z, "+ d A 203.0.113.4"), "a b c d"},
		"another name":              {change(t, z, "b A 203.0.113.2 > x A 203.0.113.2"), "a x c"},
		"a deletion":                {change(t, z, "- b A 203.0.113.2"), "a c"},
		"one that is not there":     {Change{Before: &gone}, "a b c"},
		"another name for this one": {Change{Before: &gone, After: &added}, "a b c e"},
	} {
		with := z.With(tc.change)
		var got []string
		for _, r := range with.Records {
			got = append(got, strings.TrimSuffix(r.Name, ".example.com"))
		}
		if strings.Join(got, " ") != tc.want || len(z.Records) != 3 || z.Records[1].Name != "b.example.com" {
			t.Errorf("%s: %q, want %q; the zone itself has %d records", name, got, tc.want, len(z.Records))
		}
		if with.Total != len(got) || with.Used != len(got) || z.Total != 3 || z.Used != 3 {
			t.Errorf("%s: %d records and %d of the quota, want %d; the zone itself %d and %d", name, with.Total, with.Used, len(got), z.Total, z.Used)
		}
	}
}

// TestLocks: a record is locked when its deletion would be refused, and the lock says the same. Another value, name or
// proxy of a record that a name in use has its answer from is refused too, or fails a guard.
func TestLocks(t *testing.T) {
	needed := func(name string, n core.UsedName, advice string) Lock {
		return Lock{Scope: LockValue, Reason: full(name) + " is in use by " + n.User + ", and this change would take its address away; " + advice,
			Page: n.Page, PageTitle: n.PageTitle}
	}
	proxied := Lock{Scope: LockValue, Reason: "agents.example.com is in use by the agents of db-1 and vps-1, which cannot pass Cloudflare's proxy; " + dialAdvice}
	app := []TunnelName{{Name: full("app"), RecordID: "app CNAME 6ff42ae2.cfargotunnel.com."}}
	for name, tc := range map[string]struct {
		zone    string
		used    []core.UsedName
		tunnels []TunnelName
		want    map[string]Lock
	}{
		"records": {`
			@       MX 10 route1.mx.cloudflare.net. readonly routing
			app     CNAME 6ff42ae2.cfargotunnel.com. proxied
			panel   CNAME web
			web     A 203.0.113.10
			derp    A 203.0.113.10
			derp    A 203.0.113.11
			agents  A 203.0.113.10
			*       A 203.0.113.11
			old     A 203.0.113.12
			www     A 203.0.113.10`,
			[]core.UsedName{panelName, derpName, agentName, at("x.y", derpName), idle(at("old", derpName))}, app,
			map[string]Lock{
				"@ MX 10 route1.mx.cloudflare.net.":    {Scope: LockAll, Reason: "Email Routing manages this record; change it at Cloudflare"},
				"app CNAME 6ff42ae2.cfargotunnel.com.": {Scope: LockAll, Reason: "app.example.com is a tunnel host name", Page: "/cloudflare/hostnames", PageTitle: "Hostnames"},
				"panel CNAME web":                      needed("panel", panelName, cnameAdvice),
				"web A 203.0.113.10":                   needed("panel", panelName, core.AdviceNewAddress),
				"agents A 203.0.113.10":                needed("agents", agentName, dialAdvice),
				"* A 203.0.113.11":                     needed("x.y", derpName, copyAdvice),
			}},
		"a proxied wildcard with the same address": {"agents A 203.0.113.10\npanel A 203.0.113.10\n* A 203.0.113.10 proxied", []core.UsedName{panelName, agentName}, nil,
			map[string]Lock{"agents A 203.0.113.10": proxied}},
		"another kind of record keeps a proxied wildcard away": {"agents MX 10 mx.example.net.\n@ TXT \"text\"\n* A 203.0.113.10 proxied", []core.UsedName{agentName}, nil,
			map[string]Lock{"agents MX 10 mx.example.net.": proxied}},
		"one on a name above it": {"example TXT \"text\"\n* A 203.0.113.10 proxied", []core.UsedName{at("agents.example", agentName)}, nil,
			map[string]Lock{`example TXT "text"`: {Scope: LockValue, Reason: strings.Replace(proxied.Reason, "agents.example.com", "agents.example.example.com", 1)}}},
		"one on the target of its CNAME": {"agents CNAME web\nweb TXT \"text\"\n* A 203.0.113.10 proxied", []core.UsedName{agentName}, nil,
			map[string]Lock{`web TXT "text"`: proxied, "agents CNAME web": proxied}},
		"two of them": {"agents MX 10 mx.example.net.\nagents TXT \"text\"\n* A 203.0.113.10 proxied", []core.UsedName{agentName}, nil, map[string]Lock{}},
		"a wildcard that answers for a tunnel": {"* CNAME 6ff42ae2.cfargotunnel.com. proxied\nwww A 203.0.113.10", nil, []TunnelName{{Name: full("app")}},
			map[string]Lock{"* CNAME 6ff42ae2.cfargotunnel.com.": {Scope: LockValue, Reason: "app.example.com is a tunnel host name, and this change would take its address away",
				Page: "/cloudflare/hostnames", PageTitle: "Hostnames"}}},
		"a delegation": {"sub NS ns1.example.org.\ntwo NS ns1.example.org.\ntwo NS ns2.example.org.",
			[]core.UsedName{at("a.sub", derpName), at("a.two", derpName)}, nil, map[string]Lock{"sub NS ns1.example.org.": needed("a.sub", derpName, nsAdvice)}},
		"name servers in this domain": {"sub NS ns1.sub\nns1.sub A 203.0.113.5\ntwo NS ns2\nns2 A 203.0.113.6\nsix NS ns3.two\nwww A 203.0.113.10",
			[]core.UsedName{at("a.sub", derpName), at("a.six", derpName)}, nil,
			map[string]Lock{
				"sub NS ns1.sub":        needed("a.sub", derpName, nsAdvice),
				"ns1.sub A 203.0.113.5": needed("a.sub", derpName, core.AdviceNewAddress),
				"six NS ns3.two":        needed("a.six", derpName, nsAdvice),
				"two NS ns2":            needed("a.six", derpName, nsAdvice),
				"ns2 A 203.0.113.6":     needed("a.six", derpName, core.AdviceNewAddress),
			}},
	} {
		z := zone(t, tc.zone)
		z.InUse.Names, z.TunnelNames = tc.used, tc.tunnels
		if got := Locks(z); !maps.Equal(got, tc.want) {
			t.Errorf("%s: locks %+v\nwant %+v", name, got, tc.want)
		}
		for _, r := range z.Records {
			_, err := Examine(z, Change{Name: r.Name, Before: &r})
			l, locked := tc.want[r.ID]
			if locked != (err != nil) || locked && !strings.HasPrefix(errcode.From(err).Detail, l.Reason) {
				t.Errorf("%s: %s: its deletion gives %v, its lock is %+v", name, r.ID, err, l)
			}
			if l.Scope != LockValue {
				continue
			}
			for what, to := range otherwise(z, r) {
				if got, err := Examine(z, Change{Name: r.Name, Before: &r, After: &to}); err == nil && len(got.Findings) == 0 {
					t.Errorf("%s: %s is locked, and %s passes", name, r.ID, what)
				}
			}
		}
	}
}

// otherwise are the changes that the lock of r holds off: another name, and for a record that a name in use has its
// answer from also a value that no record has, and the proxy where that name does not pass it yet.
func otherwise(z Zone, r Record) map[string]Record {
	name, value, proxy := r, r, r
	name.Name, proxy.Proxied = full("elsewhere"), true
	switch r.Type {
	case "A":
		value.Content = "203.0.113.250"
	case "AAAA":
		value.Content = "2001:db8::250"
	default:
		value.Content = "elsewhere.example.net"
	}
	list := map[string]Record{"another name": name}
	answers := NewResolver(z)
	for _, n := range z.InUse.Names {
		a := answers.Answer(n.Name)
		if n.Idle || !slices.Contains(a.IDs, r.ID) {
			continue
		}
		list["another value"] = value
		if isAddress(r.Type) && !r.Proxied && !a.Proxied {
			list["the proxy"] = proxy
		}
	}
	return list
}

// TestExamineRandom tries what no table thinks of, in small zones whose records meet. No change makes Examine panic. A
// record is locked when its deletion is refused, and then what its lock holds off does not pass unseen. The undo right
// after a change is refused only when the plan said so. And what is said of a delegation is about names below it.
func TestExamineRandom(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // G404: a fixed seed makes the cases reproducible
	pick := func(list ...string) string { return list[r.IntN(len(list))] }
	random := func() Record {
		name := pick("www", "b", "c.b", "a.c.b", "ns.c.b", "*", "*.c.b", "agents")
		host := pick("www", "c.b", "a.c.b", "ns.c.b", "ns1.example.net.", "ns2.example.net.")
		switch pick("A", "A", "CNAME", "MX", "NS", "NS", "TXT") {
		case "A":
			return line(t, name+" A 203.0.113."+pick("1", "2", "3")+pick("", "", " proxied"))
		case "CNAME":
			return line(t, name+" CNAME "+host+pick("", "", " proxied"))
		case "MX":
			return line(t, name+" MX 10 "+host)
		case "NS":
			return line(t, name+" NS "+host)
		}
		return line(t, name+` TXT "text"`)
	}
	fail := func(z Zone, c Change, format string, args ...any) {
		t.Helper()
		for _, rec := range z.Records {
			t.Logf("%s", rec.State())
		}
		for what, rec := range map[string]*Record{"before": c.Before, "after": c.After} {
			if rec != nil {
				t.Logf("%s: %s", what, rec.State())
			}
		}
		t.Logf("in use %+v, tunnel host names %+v", z.InUse.Names, z.TunnelNames)
		t.Fatalf(format, args...)
	}
	examine := func(z Zone, c Change) error {
		got, err := Examine(z, c)
		if err != nil {
			return err
		}
		said := slices.ContainsFunc(got.Notes, func(n string) bool { return strings.HasPrefix(n, "an undo would be refused") })
		if _, undo := Examine(z.With(c), z.Reverse(c)); said != (undo != nil) {
			fail(z, c, "the plan says %q, its undo gives %v", got.Notes, undo)
		}
		for _, f := range got.Findings {
			if strings.Contains(f.Keys[0], "/delegation/") {
				_, by, _ := strings.Cut(f.Message, "at or below ")
				by, _, _ = strings.Cut(by, " ")
				for _, k := range f.Keys {
					if name := k[strings.LastIndexByte(k, '/')+1:]; !within(name, by) {
						fail(z, c, "%s is not there: %s", name, f.Message)
					}
				}
			}
		}
		return nil
	}
	refused, locked := 0, 0
	for range 2000 {
		z := zone(t, "")
		for range r.IntN(12) {
			rec := random()
			if !slices.ContainsFunc(z.Records, func(o Record) bool { return o.ID == rec.ID || o.Name == rec.Name && excludes(o.Type, rec.Type, true) }) {
				z.Records = append(z.Records, rec)
			}
		}
		for _, n := range []core.UsedName{agentName, at("a.c.b", derpName), at(pick("b", "www"), panelName)} {
			if r.IntN(2) == 0 {
				z.InUse.Names = append(z.InUse.Names, n)
			}
		}
		z.TunnelNames = []TunnelName{{Name: full(pick("app", "app.b", "c.b"))}}
		locks := Locks(z)
		for _, rec := range z.Records {
			c := Change{Name: rec.Name, Before: &rec}
			err := examine(z, c)
			l, ok := locks[rec.ID]
			if ok != (err != nil) {
				fail(z, c, "the lock is %+v, the deletion gives %v", l, err)
			}
			if ok {
				locked++
				for what, to := range otherwise(z, rec) {
					c.After = &to
					if got, err := Examine(z, c); err == nil && len(got.Findings) == 0 {
						fail(z, c, "the lock is %+v, and %s passes", l, what)
					}
				}
			}
			to := random()
			for to.Type != rec.Type {
				to = random()
			}
			to.ID = rec.ID
			if examine(z, Change{Name: rec.Name, Before: &rec, After: &to}) != nil {
				refused++
			}
		}
		to := random()
		to.ID = ""
		if examine(z, Change{After: &to}) != nil {
			refused++
		}
	}
	if refused < 100 || locked < 100 {
		t.Errorf("%d changes refused and %d records locked: the zones are too tame", refused, locked)
	}
}

var update = flag.Bool("update", false, "rewrite testdata/refusals.json")

// TestRefusalTexts holds testdata/refusals.json to what Examine says: every refusal, with its text and each input field
// it can be about. The web tests show the same texts. go test -run TestRefusalTexts . -update rewrites the file.
func TestRefusalTexts(t *testing.T) {
	type entry struct {
		When string       `json:"when"`
		Code errcode.Code `json:"code"`
		Path string       `json:"path"` // "" when it is about no field
		Text string       `json:"text"`
	}
	var got []entry
	add := func(when string, z Zone, c Change) {
		t.Helper()
		_, err := Examine(z, c)
		var e *errcode.Error
		if !errors.As(err, &e) {
			t.Fatalf("%s: error %v, want a refusal", when, err)
		}
		one := entry{When: when, Code: e.Code, Text: e.Detail}
		if len(e.Fields) > 0 {
			one.Path = e.Fields[0].Path
		}
		got = append(got, one)
	}
	panel := func(z *Zone) { z.InUse.Names = []core.UsedName{panelName} }
	ten := strings.TrimSpace(strings.Repeat("sub NS ns.example.org.\n", 10))
	for _, tc := range []struct {
		when, zone, change string
		with               func(*Zone)
	}{
		{"the domain is not active", "", "+ www A 203.0.113.10", func(z *Zone) { z.Status = "pending" }},
		{"another provider answers for the domain", "", "+ www A 203.0.113.10", func(z *Zone) { z.Type = "partial" }},
		{"the domain is copied from another server", "", "+ www A 203.0.113.10", func(z *Zone) { z.Type = "secondary" }},
		{"the domain is of another type", "", "+ www A 203.0.113.10", func(z *Zone) { z.Type = "internal" }},
		{"the domain has too many records", "", "+ www A 203.0.113.10", func(z *Zone) { z.Total = 12400 }},
		{"the domain can hold no more records here", "", "+ www A 203.0.113.10", func(z *Zone) { z.Total = 5000 }},
		{"the names in use cannot be read", "", "+ www A 203.0.113.10", func(z *Zone) { z.InUse.Unread = []string{"the DERP module"} }},
		{"Email Routing owns the record", "@ MX 10 route1.mx.cloudflare.net. readonly routing", "- @ MX 10 route1.mx.cloudflare.net.", nil},
		{"Cloudflare owns the record", "www AAAA 100:: proxied readonly", "- www AAAA 100::", nil},
		{"Cloudflare owns the name", "", "+ cf-bounce MX 10 mx.example.net.", nil},
		{"the record belongs to a tunnel host name", "app CNAME 6ff42ae2.cfargotunnel.com. proxied", "- app CNAME 6ff42ae2.cfargotunnel.com.",
			func(z *Zone) { z.TunnelNames = []TunnelName{{Name: full("app")}} }},
		{"the record belongs to the tunnel host name of the panel", "panel CNAME 6ff42ae2.cfargotunnel.com. proxied", "- panel CNAME 6ff42ae2.cfargotunnel.com.",
			func(z *Zone) {
				z.TunnelNames, z.InUse.Names = []TunnelName{{Name: full("panel")}}, []core.UsedName{panelName}
			}},
		{"a name in use would lose its address", "panel A 203.0.113.10", "- panel A 203.0.113.10", panel},
		{"a name in use would lose the CNAME it answers with", "panel CNAME home.example.net.", "- panel CNAME home.example.net.", panel},
		{"a name in use would lose the wildcard that answers it", "* A 203.0.113.10", "+ panel A 203.0.113.11", panel},
		{"a name in use would lose the name servers that answer it", "panel NS ns1.example.org.", "- panel NS ns1.example.org.", panel},
		{"a name in use would be left to other name servers", "panel A 203.0.113.10", "+ panel NS ns1.example.org.", panel},
		{"a name in use that no page manages would lose its address", "agents A 203.0.113.10", "- agents A 203.0.113.10", func(z *Zone) { z.InUse.Names = []core.UsedName{agentName} }},
		{"a tunnel host name would lose its address", "app.sub CNAME 6ff42ae2.cfargotunnel.com. proxied", "+ sub NS ns1.example.org.",
			func(z *Zone) { z.TunnelNames = []TunnelName{{Name: full("app.sub")}} }},
		{"a name in use would be proxied", "derp A 203.0.113.10", "derp A 203.0.113.10 > derp A 203.0.113.10 proxied", func(z *Zone) { z.InUse.Names = []core.UsedName{derpName} }},
		{"a name in use that no page manages would be proxied", "agents A 203.0.113.10", "agents A 203.0.113.10 > agents A 203.0.113.10 proxied", func(z *Zone) { z.InUse.Names = []core.UsedName{agentName} }},
		{"the quota is used up", "", "+ www A 203.0.113.10", func(z *Zone) { q := 200; z.Used, z.Quota = 200, &q }},
		{"the name is in another domain", "", "+ www.example.org. A 203.0.113.10", nil},
		{"the new name is in another domain", "www A 203.0.113.10", "www A 203.0.113.10 > www.example.org. A 203.0.113.10", nil},
		{"another record excludes it", "www CNAME web", "+ www A 203.0.113.10", nil},
		{"another record excludes the new name", "www CNAME web\napi A 203.0.113.10", "api A 203.0.113.10 > www A 203.0.113.10", nil},
		{"the same record exists", "www A 203.0.113.10", "+ www A 203.0.113.10", nil},
		{"the same record exists under the new name", "www A 203.0.113.10\napi A 203.0.113.10", "api A 203.0.113.10 > www A 203.0.113.10", nil},
		{"the same record exists with the new value", "www A 203.0.113.10\nwww A 203.0.113.11", "www A 203.0.113.11 > www A 203.0.113.10", nil},
		{"the same record exists with the new priority", "@ MX 10 mx.example.net.\n@ MX 20 mx.example.net.", "@ MX 20 mx.example.net. > @ MX 10 mx.example.net.", nil},
		{"the same record exists with the new weight", "_a._tcp SRV 1 2 3 web\n_a._tcp SRV 1 9 3 web", "_a._tcp SRV 1 9 3 web > _a._tcp SRV 1 2 3 web", nil},
		{"the same record exists with the new port", "_a._tcp SRV 1 2 3 web\n_a._tcp SRV 1 2 9 web", "_a._tcp SRV 1 2 9 web > _a._tcp SRV 1 2 3 web", nil},
		{"the same record exists with the new target", "_a._tcp SRV 1 2 3 web\n_a._tcp SRV 1 2 3 api", "_a._tcp SRV 1 2 3 api > _a._tcp SRV 1 2 3 web", nil},
		{"the same record exists with the new flags", "@ CAA 0 issue \"a.example\"\n@ CAA 128 issue \"a.example\"", `@ CAA 128 issue "a.example" > @ CAA 0 issue "a.example"`, nil},
		{"the same record exists with the new tag", "@ CAA 0 issue \"a.example\"\n@ CAA 0 issuewild \"a.example\"", `@ CAA 0 issuewild "a.example" > @ CAA 0 issue "a.example"`, nil},
		{"the same record exists with the new authority", "@ CAA 0 issue \"a.example\"\n@ CAA 0 issue \"b.example\"", `@ CAA 0 issue "b.example" > @ CAA 0 issue "a.example"`, nil},
		{"the name has ten name servers", ten, "+ sub NS ns2.example.org.", nil},
		{"the new name has ten name servers", ten + "\nold NS ns2.example.org.", "old NS ns2.example.org. > sub NS ns2.example.org.", nil},
		{"a CNAME points to itself", "", "+ www CNAME www", nil},
		{"the domain gets a name server", "", "+ @ NS ns1.example.org.", nil},
		{"the domain gets a name server by its new name", "sub NS ns1.example.org.", "sub NS ns1.example.org. > @ NS ns1.example.org.", nil},
		{"the address cannot be proxied", "", "+ www A 10.0.0.5 proxied", nil},
		{"the target cannot be proxied", "", "+ k1 CNAME dkim.amazonses.com. proxied", nil},
	} {
		z := zone(t, tc.zone)
		if tc.with != nil {
			tc.with(&z)
		}
		add(tc.when, z, change(t, z, tc.change))
	}
	z := zone(t, "api A 203.0.113.10")
	add("the record has another name than the change says", z, Change{Name: "www.example.com", Before: &z.Records[0]})

	const file = "testdata/refusals.json"
	b, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	b = append(b, '\n')
	if *update {
		if err := os.WriteFile(file, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if stored, err := os.ReadFile(file); err != nil || string(stored) != string(b) {
		t.Errorf("%s (%v) is not what Examine says:\n%s", file, err, b)
	}
}
