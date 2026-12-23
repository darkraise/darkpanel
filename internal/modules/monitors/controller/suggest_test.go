package controller_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/ext"
	"github.com/darkraise/darkpanel/internal/modules/cloudflare"
	"github.com/darkraise/darkpanel/internal/modules/derp"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
	"github.com/darkraise/darkpanel/internal/modules/monitors/controller"
	"github.com/darkraise/darkpanel/internal/modules/npm"
	"github.com/darkraise/darkpanel/internal/modules/panel"
)

// known is what the modules answer that know names: by the action, and for that of npm by the host.
type known struct {
	panel     panel.StatusOutput
	derp      derp.Servers
	headscale wire.Servers
	tunnels   cloudflare.HostnameList
	npm       map[string]func(ctx context.Context) (any, error)
}

// suggestions reads what is suggested when the modules know k. Every host of k.npm has that module on.
func (e *env) suggestions(k known) controller.SuggestionList {
	e.Helper()
	for host := range k.npm {
		e.sql(`INSERT OR IGNORE INTO core_module_state (host_id, module_id, enabled, available, checked_at) VALUES (?, 'npm', 1, 1, '')`, host)
	}
	controller.Services(ext.Deps{Dispatch: &coretest.FakeDispatcher{ReadFunc: func(ctx context.Context, p core.Principal, host string, a core.ActionRef, _ json.RawMessage) (json.RawMessage, error) {
		var out any
		var err error
		switch {
		case p.Actor != admin.Actor || a.Version != 1:
			e.Errorf("%s was read as %s", a, p.Actor)
		case host == "" && a.Name == "panel.exposure.status":
			out = k.panel
		case host == "" && a.Name == "derp.server.list":
			out = k.derp
		case host == "" && a.Name == "headscale.server.list":
			out = k.headscale
		case host == "" && a.Name == "cloudflare.hostname.list":
			out = k.tunnels
		case a.Name == "npm.proxyhost.list" && k.npm[host] != nil:
			out, err = k.npm[host](ctx)
		default:
			e.Errorf("%q was asked for %s", host, a)
		}
		if err != nil {
			return nil, err
		}
		return json.Marshal(out)
	}}})
	return get[controller.SuggestionList](e, admin, "suggestion.list", controller.NoInput{})
}

// proxies answers these proxy hosts, all of them turned on.
func proxies(list ...npm.ProxyHostView) func(context.Context) (any, error) {
	for i := range list {
		list[i].Enabled = true
	}
	return func(context.Context) (any, error) { return npm.ProxyHostList{Items: list}, nil }
}

func (e *env) wantSuggestions(got controller.SuggestionList, want ...string) {
	e.Helper()
	var all []string
	for _, s := range got.Suggestions {
		all = append(all, fmt.Sprintf("%s: %s of %q (%s), status %q, accepts any certificate %t, from %s", s.Name, s.Target, s.HostID, s.HostName, s.ExpectStatus,
			s.AcceptUntrusted, strings.Join(s.Sources, ", ")))
	}
	if !slices.Equal(all, want) {
		e.Errorf("suggested are\n%s\nwant\n%s", strings.Join(all, "\n"), strings.Join(want, "\n"))
	}
}

func TestSuggestionsJoin(t *testing.T) {
	e := newEnv(t)
	e.sql(`UPDATE core_hosts SET name = 'Web 1' WHERE id = 'web-1'`)
	got := e.suggestions(known{
		panel: panel.StatusOutput{Exposed: true, Exposure: &panel.ExposureView{Hostname: "all.example.com", HostID: "ctl", State: panel.StateOpen}},
		derp: derp.Servers{Servers: []derp.ServerView{
			{HostID: "ctl", HostName: "all.example.com", Mode: "letsencrypt"},
			{HostID: "web-1", HostName: "203.0.113.7", Mode: "ip"}, {HostID: "web-2", HostName: "2001:db8::7", Mode: "ip"},
		}},
		headscale: wire.Servers{Servers: []wire.Server{{HostID: "web-1", KeptDomain: "old.example.com", Recorded: true}, {HostID: "web-1", Facts: wire.Facts{Domain: "www.bank.example"}},
			{HostID: "web-2", Recorded: true, Facts: wire.Facts{Deployed: true, Domain: "hs.example.com"}}}},
		tunnels: cloudflare.HostnameList{Hostnames: []cloudflare.HostnameView{
			{Hostname: "all.example.com", Service: "http://npm:80", Phase: "active"}, {Hostname: "both.example.com", Service: "https://web:443", Phase: "active"},
		}},
		npm: map[string]func(context.Context) (any, error){
			"ctl": proxies(npm.ProxyHostView{Domains: []string{"all.example.com"}, AccessListID: 3}, npm.ProxyHostView{Domains: []string{"two.example.com"}}),
			"web-1": proxies(npm.ProxyHostView{Domains: []string{"Both.example.com", "secure.example.com"}, CertificateID: 4},
				npm.ProxyHostView{Domains: []string{"closed.example.com"}, CertificateID: 4, AccessListID: 3}),
			"web-2": proxies(npm.ProxyHostView{Domains: []string{"two.example.com"}, CertificateID: 1}, npm.ProxyHostView{Domains: []string{"hs.example.com"}, CertificateID: 2}),
		},
	})
	e.wantSuggestions(got,
		`2001-db8--7: https://[2001:db8::7]/derp/probe of "web-2" (web-2), status "", accepts any certificate true, from DERP server on web-2`,
		`203.0.113.7: https://203.0.113.7/derp/probe of "web-1" (Web 1), status "", accepts any certificate true, from DERP server on Web 1`,
		`all.example.com: https://all.example.com/healthz of "ctl" (ctl), status "200-299,401,403", accepts any certificate false, from This panel, DERP server on ctl, Cloudflare tunnel, Nginx Proxy Manager on ctl`,
		`both.example.com: https://both.example.com/ of "web-1" (Web 1), status "", accepts any certificate false, from Cloudflare tunnel, Nginx Proxy Manager on Web 1`,
		`closed.example.com: https://closed.example.com/ of "web-1" (Web 1), status "200-299,401,403", accepts any certificate false, from Nginx Proxy Manager on Web 1`,
		`hs.example.com: https://hs.example.com/health of "web-2" (web-2), status "", accepts any certificate false, from Headscale server on web-2, Nginx Proxy Manager on web-2`,
		`secure.example.com: https://secure.example.com/ of "web-1" (Web 1), status "", accepts any certificate false, from Nginx Proxy Manager on Web 1`,
		`two.example.com: http://two.example.com/ of "" (), status "", accepts any certificate false, from Nginx Proxy Manager on ctl, Nginx Proxy Manager on web-2`,
	)
	if got.Monitored != 0 || got.TurnedOff != 0 || got.Unreadable == nil || len(got.Unreadable) != 0 {
		t.Errorf("beside the suggestions the answer is %s", short(got))
	}

	// What is suggested can be added as it stands.
	var in controller.AddInput
	for _, s := range got.Suggestions {
		in.Monitors = append(in.Monitors, controller.Added{Name: s.Name, Target: s.Target, HostID: s.HostID, ExpectStatus: s.ExpectStatus, AcceptUntrusted: s.AcceptUntrusted})
	}
	e.run("suggestion.add", in)
	if n := e.number(`SELECT count(*) FROM monitors_monitors`); n != 8 {
		t.Errorf("%d of 8 suggestions were added", n)
	}
}

func TestSuggestionsLeftOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := &wall{}
		w.set(time.Until(t0))
		e := newEnvAt(t, w)
		long := strings.Repeat("a", 60) + ".example.com"
		e.add(website("Known"))
		e.add(controller.Definition{Name: "Taken.example.com", Kind: "tcp", Target: "port.example.com:22"})
		e.add(controller.Definition{Name: long[:64], Kind: "ping", Target: "ping.example.com"})
		for _, host := range []string{"old", "none", "away", "off", "gone"} {
			e.host(host)
		}
		e.sql(`INSERT INTO core_module_state (host_id, module_id, enabled, available, checked_at) VALUES ('off', 'npm', 0, 1, ''), ('gone', 'npm', 1, 1, '')`)
		e.sql(`UPDATE core_hosts SET state = 'revoked' WHERE id = 'gone'`)
		k := known{
			panel: panel.StatusOutput{Exposed: true, Exposure: &panel.ExposureView{Hostname: "panel.example.com", HostID: "ctl", State: panel.StateRevoked}},
			tunnels: cloudflare.HostnameList{Hostnames: []cloudflare.HostnameView{{Hostname: "ssh.example.com", Service: "ssh://web:22", Phase: "active"},
				{Hostname: "gone.example.com", Service: "http://web:80", Phase: "dns_pending"}, {Hostname: "known.example.com", Service: "http://web:80", Phase: "active"}}},
			npm: map[string]func(context.Context) (any, error){
				"web-1": func(context.Context) (any, error) {
					return npm.ProxyHostList{Items: []npm.ProxyHostView{{Domains: []string{"off.example.com"}}, {Domains: []string{"*.example.org"}, Enabled: true},
						{Domains: []string{"KNOWN.example.com", "taken.example.com", long, "port.example.com"}, Enabled: true}}}, nil
				},
				"old": func(context.Context) (any, error) {
					return json.RawMessage(`{"items":[{"domains":["old.example.com"],"certificateId":0}]}`), nil
				},
				"none": func(context.Context) (any, error) { return nil, errcode.New(errcode.NotFound, "no instance") },
				"away": func(context.Context) (any, error) { return nil, offline },
			},
		}
		got := e.suggestions(k)
		var names []string
		for _, s := range got.Suggestions {
			names = append(names, s.Name)
		}
		if want := []string{long[:62] + "-2", "old.example.com", "port.example.com", "taken.example.com-2"}; !slices.Equal(names, want) {
			t.Errorf("suggested are %q, want %q", names, want)
		}
		if got.Monitored != 1 || got.TurnedOff != 1 || !slices.Equal(got.Unreadable, []string{"away"}) {
			t.Errorf("left out are %s", short(got))
		}

		// Sixty hosts that do not answer.
		k.npm = map[string]func(context.Context) (any, error){"web-1": k.npm["web-1"]}
		e.sql(`UPDATE core_module_state SET enabled = 0 WHERE module_id = 'npm' AND host_id <> 'web-1'`)
		var asked, most atomic.Int32
		for i := range 60 {
			name := fmt.Sprintf("silent-%02d", i)
			e.host(name)
			k.npm[name] = func(ctx context.Context) (any, error) {
				most.Store(max(most.Load(), asked.Add(1)))
				defer asked.Add(-1)
				began := time.Now()
				<-ctx.Done()
				if took := time.Since(began); took > 10*time.Second {
					t.Errorf("a host was given %v", took)
				}
				return nil, ctx.Err()
			}
		}
		began := time.Now()
		got = e.suggestions(k)
		if took := time.Since(began); took != 40*time.Second || most.Load() != 8 {
			t.Errorf("the read took %v and asked %d hosts at once", took, most.Load())
		}
		if len(got.Unreadable) < 60 || got.Unreadable[0] != "silent-00" {
			t.Errorf("%d hosts are named, %q", len(got.Unreadable), got.Unreadable)
		}
	})
}

// TestManySuggestions has a host claim very many names, all alike in their first 64 characters: it can neither hold up
// the controller nor push the names of others out of the list.
func TestManySuggestions(t *testing.T) {
	e := newEnv(t)
	var claimed []npm.ProxyHostView
	for i := range 50 {
		var domains []string
		for j := range 100 {
			domains = append(domains, fmt.Sprintf("%s.x%d.example.com", strings.Repeat("a", 63), 100*i+j))
		}
		claimed = append(claimed, npm.ProxyHostView{Domains: domains})
	}
	k := known{
		tunnels: cloudflare.HostnameList{Hostnames: []cloudflare.HostnameView{{Hostname: "z.example.com", Service: "http://web:80", Phase: "active"}}},
		npm: map[string]func(context.Context) (any, error){
			"web-1": proxies(claimed...), "web-2": proxies(npm.ProxyHostView{Domains: []string{"x.example.com", "y.example.com"}}),
		},
	}
	got := e.suggestions(k)
	names := map[string]bool{}
	for _, s := range got.Suggestions {
		names[s.Name] = true
	}
	if len(got.Suggestions) != 300 || len(names) != 300 || !names["x.example.com"] || !names["y.example.com"] || !names["z.example.com"] {
		t.Errorf("suggested are %d names, %d of them different, with those of others: %t %t %t", len(got.Suggestions), len(names), names["x.example.com"],
			names["y.example.com"], names["z.example.com"])
	}
	if want := []string{"Nginx Proxy Manager on web-1"}; !slices.Equal(got.Unlisted, want) {
		t.Errorf("more names are known by %q, want %q", got.Unlisted, want)
	}

	// The others follow once these are monitored.
	for i, s := range got.Suggestions {
		e.sql(`INSERT INTO monitors_monitors (id, name, kind, target, server_name, expect_status, expect_text, no_redirects, accept_untrusted, interval_s, timeout_s,
			down_after, up_after, cert_days, severity, created_at, updated_at) VALUES (?, ?, 'http', ?, '', '', '', 0, 0, 60, 10, 3, 2, 0, 'critical', 0, 0)`, fmt.Sprint("m", i), s.Name, s.Target)
	}
	next := e.suggestions(k)
	if len(next.Suggestions) != 300 || next.Monitored != 300 || slices.ContainsFunc(next.Suggestions, func(s controller.Suggestion) bool { return names[s.Name] }) {
		t.Errorf("after that %d names are suggested, and %d are monitored", len(next.Suggestions), next.Monitored)
	}
	k.npm["web-1"] = proxies(npm.ProxyHostView{Domains: []string{"only.example.com"}})
	if got := e.suggestions(k); len(got.Suggestions) != 1 || len(got.Unlisted) != 0 {
		t.Errorf("a host with one name left answers %s", short(got))
	}
}
