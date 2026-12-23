package records

import (
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
)

func TestExamineNotes(t *testing.T) {
	const (
		stop   = "Cloudflare's proxy passes HTTP and HTTPS only; SSH, mail and other services on this name stop"
		noName = `resolvers that asked for the name before can keep "no such name" for up to 30 minutes`
		old5   = "resolvers can keep the old answer for up to 5 minutes"
		undo   = "an undo creates the record again; Cloudflare gives it a new id"
		kept   = "an undo would be refused while a name in use depends on this change"
		always = "a change made at Cloudflare between this check and the write is not detected"
		silent = "vps-1 and db-1 do not say which address they dial; if it is this name they go offline, so update their agents first"
	)
	hosts := func(names ...string) func(*Zone) { return func(z *Zone) { z.InUse.Silent = names } }
	agents := func(z *Zone) { z.InUse.Names = []core.UsedName{agentName} }
	quota := func(used int) func(*Zone) { return func(z *Zone) { q := 200; z.Used, z.Quota = used, &q } }
	for name, tc := range map[string]struct {
		zone, change string
		with         func(*Zone)
		want         []string // without the line that every plan has
	}{
		"a new record":                          {"", "+ api A 203.0.113.10", nil, []string{noName}},
		"TTL and comment":                       {"api A 203.0.113.10", "api A 203.0.113.10 > api A 203.0.113.10 ttl=60", hosts("vps-1"), nil},
		"another value":                         {"api A 203.0.113.10", "api A 203.0.113.10 > api A 203.0.113.11", nil, []string{old5}},
		"another value, TTL of a minute":        {"api A 203.0.113.10 ttl=60", "api A 203.0.113.10 > api A 203.0.113.11", nil, []string{"resolvers can keep the old answer for up to 1 minute"}},
		"another value, TTL of 90 seconds":      {"api A 203.0.113.10 ttl=90", "api A 203.0.113.10 > api A 203.0.113.11", nil, []string{"resolvers can keep the old answer for up to 90 seconds"}},
		"another value, TTL of 2 hours":         {"api A 203.0.113.10 ttl=7200", "api A 203.0.113.10 > api A 203.0.113.11", nil, []string{"resolvers can keep the old answer for up to 2 hours"}},
		"a deletion, TTL of a day":              {"api A 203.0.113.10 ttl=86400", "- api A 203.0.113.10", nil, []string{"resolvers can keep the old answer for up to 1 day", undo}},
		"another name":                          {"api A 203.0.113.10", "api A 203.0.113.10 > api2 A 203.0.113.10", nil, []string{noName, old5}},
		"a second address":                      {"api A 203.0.113.10 ttl=3600", "+ api A 203.0.113.11 ttl=60", nil, []string{"resolvers can keep the old answer for up to 1 hour"}},
		"a second kind":                         {"api A 203.0.113.10", `+ api TXT "text"`, nil, []string{noName}},
		"the proxy goes on":                     {"api A 203.0.113.10", "api A 203.0.113.10 > api A 203.0.113.10 proxied", nil, []string{stop, old5}},
		"the proxy of a second address goes on": {"api A 203.0.113.10 proxied\napi A 203.0.113.11", "api A 203.0.113.11 > api A 203.0.113.11 proxied", nil, []string{old5}},
		"a new proxied name":                    {"", "+ api A 203.0.113.10 proxied", nil, []string{noName}},
		"a deep proxied name":                   {"", "+ a.b A 203.0.113.10 proxied", nil, []string{"Cloudflare's included certificate covers one level below example.com, so browsers warn on a.b.example.com", noName}},
		"TTL of a deep proxied name":            {"a.b A 203.0.113.10 proxied", "a.b A 203.0.113.10 > a.b A 203.0.113.10 proxied ttl=60", nil, nil},
		"a deep proxied wildcard":               {"", "+ *.b A 203.0.113.10 proxied", nil, []string{"Cloudflare's included certificate covers one level below example.com, so browsers warn on *.b.example.com", noName, "every name below b.example.com without a record of its own answers with this record"}},
		"a deep name without the proxy":         {"", "+ a.b A 203.0.113.10", nil, []string{noName}},
		"a proxied record of a paused zone":     {"", "+ api A 203.0.113.10 proxied", func(z *Zone) { z.Paused = true }, []string{"example.com is paused at Cloudflare; until it is resumed this record answers as DNS only", noName}},
		"a DNS-only record of a paused zone":    {"", "+ api A 203.0.113.10", func(z *Zone) { z.Paused = true }, []string{noName}},
		"the proxy goes, others show it":        {"api A 203.0.113.10 proxied\nssh A 203.0.113.10\nmail A 203.0.113.10", "api A 203.0.113.10 > api A 203.0.113.10", nil, []string{"203.0.113.10 is public already through mail.example.com and ssh.example.com", old5}},
		"the proxy goes, an MX record showed it": {"api A 203.0.113.10 proxied\n@ MX 10 api", "api A 203.0.113.10 > api A 203.0.113.10", nil,
			[]string{"203.0.113.10 is public already through the MX record of example.com", old5}},
		"the proxy goes, a server of mail shows it": {"api A 203.0.113.10 proxied\nmail A 203.0.113.10\n@ MX 10 mail", "api A 203.0.113.10 > api A 203.0.113.10", nil, []string{"203.0.113.10 is public already through mail.example.com", old5}},
		"silent hosts, the address goes":            {"api A 203.0.113.10", "- api A 203.0.113.10", hosts("vps-1", "db-1"), []string{silent, old5, undo}},
		"silent hosts, it is replaced":              {"api A 203.0.113.10", "api A 203.0.113.10 > api A 203.0.113.11", hosts("vps-1", "db-1"), []string{silent, old5}},
		"silent hosts, the proxy goes on":           {"api A 203.0.113.10", "api A 203.0.113.10 > api A 203.0.113.10 proxied", hosts("vps-1", "db-1"), []string{stop, silent, old5}},
		"silent hosts, a second address":            {"api A 203.0.113.10", "+ api A 203.0.113.11", hosts("vps-1", "db-1"), []string{silent, old5}},
		"silent hosts, the target goes":             {"api CNAME web\nweb A 203.0.113.10", "web A 203.0.113.10 > web A 203.0.113.11", hosts("vps-1", "db-1"), []string{silent, old5, "api.example.com points to this name and changes with it"}},
		"silent hosts, names leave a wildcard":      {"* A 203.0.113.10", "+ api A 203.0.113.10", hosts("vps-1", "db-1"), []string{silent, old5, "names below api.example.com are no longer answered by *.example.com"}},
		"silent hosts, a wildcard below another":    {"* A 203.0.113.10", "+ *.sub A 203.0.113.11", hosts("vps-1", "db-1"), []string{silent, old5, "every name below sub.example.com without a record of its own answers with this record"}},
		"silent hosts, a delegation":                {"* A 203.0.113.10", "+ sub NS ns1.example.org.", hosts("vps-1", "db-1"), []string{silent, noName, "names below sub.example.com are no longer answered by *.example.com"}},
		"silent hosts, other name servers":          {"sub NS ns1.example.org.", "sub NS ns1.example.org. > sub NS ns2.example.org.", hosts("vps-1", "db-1"), []string{silent, old5}},
		"silent hosts, a wildcard in their place":   {"sub NS ns1.example.org.\n* A 203.0.113.10", "- sub NS ns1.example.org.", hosts("vps-1", "db-1"), []string{silent, old5, undo}},
		"silent hosts, another address of one":      {"sub NS ns1.sub\nns1.sub A 203.0.113.5", "ns1.sub A 203.0.113.5 > ns1.sub A 203.0.113.6", hosts("vps-1", "db-1"), []string{silent, old5}},
		"silent hosts, a delegation of nothing":     {"", "+ sub NS ns1.example.org.", hosts("vps-1", "db-1"), []string{noName}},
		"silent hosts, a new name":                  {"", "+ api A 203.0.113.10", hosts("vps-1", "db-1"), []string{noName}},
		"silent hosts, a text":                      {`api TXT "text"`, `- api TXT "text"`, hosts("vps-1", "db-1"), []string{old5, undo}},
		"one silent host":                           {"api A 203.0.113.10", "- api A 203.0.113.10", hosts("vps-1"), []string{"vps-1 does not say which address it dials; if it is this name it goes offline, so update its agent first", old5, undo}},
		"five silent hosts":                         {"api A 203.0.113.10", "- api A 203.0.113.10", hosts("a", "b", "c", "d", "e"), []string{"a, b, c and 2 more do not say which address they dial; if it is this name they go offline, so update their agents first", old5, undo}},
		"external-dns, the record goes":             {"api A 203.0.113.10\na-api TXT \"heritage=external-dns,external-dns/owner=default\"", "- api A 203.0.113.10", nil, []string{old5, "external-dns manages this name and can write its own record back", undo}},
		"a name of external-dns":                    {"api A 203.0.113.10\na-api TXT \"heritage=external-dns,external-dns/owner=default\"", "api A 203.0.113.10 > api A 203.0.113.10 ttl=60", nil, []string{"external-dns manages this name and can write its own record back"}},
		"one it marks on the name itself":           {"api TXT \"heritage=external-dns,external-dns/owner=default\"", "+ api A 203.0.113.10", nil, []string{noName, "external-dns manages this name and can write its own record back"}},
		"the mark of another name":                  {"a-api TXT \"heritage=external-dns,external-dns/owner=default\"", "+ web A 203.0.113.10", nil, []string{noName}},
		"a foreign tunnel":                          {"", "+ api CNAME 6ff42ae2.cfargotunnel.com.", func(z *Zone) { z.Tunnels = []string{"7ff42ae2"} }, []string{noName, "the target is a Cloudflare tunnel that Darkpanel does not manage"}},
		"a tunnel of its own":                       {"", "+ api CNAME 6ff42ae2.cfargotunnel.com.", func(z *Zone) { z.Tunnels = []string{"6ff42ae2"} }, []string{noName}},
		"a foreign tunnel gets another target":      {"api CNAME 6ff42ae2.cfargotunnel.com.", "api CNAME 6ff42ae2.cfargotunnel.com. > api CNAME web", nil, []string{old5}},
		"another target becomes a foreign tunnel":   {"api CNAME web", "api CNAME web > api CNAME 6ff42ae2.cfargotunnel.com.", nil, []string{old5, "the target is a Cloudflare tunnel that Darkpanel does not manage"}},
		"a project of Pages goes":                   {"api CNAME shop.pages.dev.", "- api CNAME shop.pages.dev.", nil, []string{old5, "the target is a Cloudflare Pages project, which has its own domain setting", undo}},
		"a proxied address beside another":          {"api A 203.0.113.10", "+ api A 203.0.113.11 proxied", nil, []string{stop, old5, "Cloudflare treats all addresses of this name as proxied when one is"}},
		"another address beside a proxied one":      {"api A 203.0.113.10 proxied", "+ api A 203.0.113.11", nil, []string{old5, "Cloudflare treats all addresses of this name as proxied when one is"}},
		"a CNAME beside a text":                     {`api TXT "text"`, "+ api CNAME web", nil, []string{noName, "resolvers follow the CNAME and never see the other records of this name"}},
		"a text beside a CNAME":                     {"api CNAME web", `+ api TXT "text"`, nil, []string{noName, "resolvers follow the CNAME and never see the other records of this name"}},
		"a text beside a proxied CNAME":             {"api CNAME web proxied", `+ api TXT "text"`, nil, []string{noName}},
		"a text beside the domain's CNAME":          {"@ CNAME web", `+ @ TXT "text"`, nil, []string{noName}},
		"a record below a delegation":               {"sub NS ns1.example.org.", "+ a.sub A 203.0.113.10", nil, []string{"sub.example.com is delegated to other name servers, so this record does not answer"}},
		"one that a wildcard covers too":            {"* A 203.0.113.10\nsub NS ns1.example.org.", "+ a.sub A 203.0.113.10", nil, []string{"sub.example.com is delegated to other name servers, so this record does not answer"}},
		"one whose wildcard is hidden too":          {"*.sub A 203.0.113.10\nsub NS ns1.example.org.", "+ a.sub A 203.0.113.10", nil, []string{"sub.example.com is delegated to other name servers, so this record does not answer"}},
		"a second name server":                      {"sub NS ns1.example.org.", "+ sub NS ns2.example.org.", nil, []string{old5}},
		"CNAMEs that point here":                    {"b CNAME a\na CNAME api\napi A 203.0.113.10", "api A 203.0.113.10 > api A 203.0.113.11", nil, []string{old5, "a.example.com and b.example.com point to this name and change with it"}},
		"CNAMEs to a name of other name servers":    {"a CNAME api.sub\nsub NS ns1.example.org.", "sub NS ns1.example.org. > sub NS ns2.example.org.", nil, []string{old5, "a.example.com points to this name and changes with it"}},
		"a CNAME that gets behind the proxy":        {"a CNAME api\napi A 203.0.113.10", "api A 203.0.113.10 > api A 203.0.113.10 proxied", nil, []string{stop, old5, "a.example.com points to this name and changes with it"}},
		"a CNAME that a delegation hides":           {"a.sub CNAME web\nweb A 203.0.113.10", "+ sub NS ns1.example.org.", nil, []string{noName}},
		"a CNAME that stops with it":                {"a CNAME api\napi A 203.0.113.10", "- api A 203.0.113.10", nil, []string{old5, undo}},
		"a CNAME that waited for it":                {"a CNAME api", "+ api A 203.0.113.11", nil, []string{noName, "a.example.com points to this name and changes with it"}},
		"a wildcard":                                {"api A 203.0.113.10", "+ * A 203.0.113.10", nil, []string{noName, "every name below example.com without a record of its own answers with this record"}},
		"another value for a wildcard":              {"* A 203.0.113.10", "* A 203.0.113.10 > * A 203.0.113.11", nil, []string{old5}},
		"a wildcard below another":                  {"* A 203.0.113.10", "+ *.sub A 203.0.113.11", nil, []string{old5, "every name below sub.example.com without a record of its own answers with this record"}},
		"a second record of a wildcard":             {"* A 203.0.113.10", `+ * TXT "text"`, nil, []string{noName, "every name below example.com without a record of its own answers with this record"}},
		"names leave a wildcard":                    {"* A 203.0.113.10 ttl=60\nx.api TXT \"text\"", "+ api A 203.0.113.10", nil, []string{"resolvers can keep the old answer for up to 1 minute", "names below api.example.com are no longer answered by *.example.com"}},
		"names stay with a nearer wildcard":         {"* A 203.0.113.10\n*.api A 203.0.113.10", "+ api A 203.0.113.10", nil, []string{old5}},
		"names leave a wildcard that is a CNAME":    {"* CNAME web\nweb A 203.0.113.10", "+ api A 203.0.113.10", nil, []string{old5, "names below api.example.com are no longer answered by *.example.com"}},
		"names leave a wildcard for a CNAME":        {"* A 203.0.113.10\nweb A 203.0.113.10", "+ api CNAME web", nil, []string{old5, "names below api.example.com are no longer answered by *.example.com"}},
		"names left it before":                      {"* A 203.0.113.10\napi TXT \"text\"", "+ api A 203.0.113.10", nil, []string{noName}},
		"names leave the wildcard that moves":       {"*.sub A 203.0.113.1\n*.a.sub A 203.0.113.1", "*.a.sub A 203.0.113.1 > a.sub A 203.0.113.1", nil, []string{old5, "names below a.sub.example.com are no longer answered by *.a.sub.example.com"}},
		"85 percent of the quota":                   {"", "+ api A 203.0.113.10", quota(170), []string{noName, "example.com uses 170 of 200 records"}},
		"less than that":                            {"", "+ api A 203.0.113.10", quota(169), []string{noName}},
		"85 percent, an edit":                       {"api A 203.0.113.10", "api A 203.0.113.10 > api A 203.0.113.11", quota(170), []string{old5}},
		"a deletion at a full quota":                {"api A 203.0.113.10", "- api A 203.0.113.10", quota(200), []string{old5, undo}},
		"85 percent, a deletion":                    {"api A 203.0.113.10", "- api A 203.0.113.10", quota(170), []string{old5, undo}},
		"agents get their first address":            {"", "+ agents A 203.0.113.10", agents, []string{noName, kept}},
		"they get it from a wildcard":               {"agents TXT \"text\"\n* A 203.0.113.10", `- agents TXT "text"`, agents, []string{old5, kept}},
		"they get out of the proxy":                 {"agents A 203.0.113.10 proxied\nssh A 203.0.113.10", "agents A 203.0.113.10 > agents A 203.0.113.10", agents, []string{"203.0.113.10 is public already through ssh.example.com", old5, kept}},
		"an address goes from beside NS":            {"sub NS ns1.example.org.\nsub A 203.0.113.10", "- sub A 203.0.113.10", nil, []string{"an undo would be refused: sub.example.com has an NS record; delete it or change it first"}},
		"it moves away from there":                  {"sub NS ns1.example.org.\nsub A 203.0.113.10", "sub A 203.0.113.10 > api A 203.0.113.10", nil, []string{noName, "an undo would be refused: sub.example.com has an NS record; delete it or change it first"}},
		"NS goes from beside an address":            {"sub NS ns1.example.org.\nsub A 203.0.113.10", "- sub NS ns1.example.org.", nil, []string{old5, undo}},
		"a circle goes":                             {"www CNAME www", "- www CNAME www", nil, []string{old5, "an undo would be refused: a CNAME record cannot point to its own name"}},
		"they get a second address":                 {"agents A 203.0.113.10", "+ agents A 203.0.113.11", agents, []string{old5}},
	} {
		z := zone(t, tc.zone)
		if tc.with != nil {
			tc.with(&z)
		}
		got := permitted(t, name, z, change(t, z, tc.change))
		if want := append(slices.Clone(tc.want), always); !slices.Equal(got.Notes, want) {
			t.Errorf("%s: notes\n%s\nwant\n%s", name, strings.Join(got.Notes, "\n"), strings.Join(want, "\n"))
		}
	}
}
