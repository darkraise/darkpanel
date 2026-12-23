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

	"github.com/darkraise/darkpanel/internal/controller/coreactions"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/ext"
	"github.com/darkraise/darkpanel/internal/modules/cloudflare"
	"github.com/darkraise/darkpanel/internal/modules/derp"
	"github.com/darkraise/darkpanel/internal/modules/monitors/controller"
	"github.com/darkraise/darkpanel/internal/modules/npm"
	"github.com/darkraise/darkpanel/internal/modules/panel"
)

// known is what the modules answer that know names: by the action, and for that of npm by the host.
type known struct {
	panel   panel.StatusOutput
	derp    derp.Servers
	tunnels cloudflare.HostnameList
	npm     map[string]func(ctx context.Context) (any, error)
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
		tunnels: cloudflare.HostnameList{Hostnames: []cloudflare.HostnameView{
			{Hostname: "all.example.com", Service: "http://npm:80", Phase: "active"}, {Hostname: "both.example.com", Service: "https://web:443", Phase: "active"},
		}},
		npm: map[string]func(context.Context) (any, error){
			"ctl": proxies(npm.ProxyHostView{Domains: []string{"all.example.com"}, AccessListID: 3}, npm.ProxyHostView{Domains: []string{"two.example.com"}}),
			"web-1": proxies(npm.ProxyHostView{Domains: []string{"Both.example.com", "secure.example.com"}, CertificateID: 4},
				npm.ProxyHostView{Domains: []string{"closed.example.com"}, CertificateID: 4, AccessListID: 3}),
			"web-2": proxies(npm.ProxyHostView{Domains: []string{"two.example.com"}, CertificateID: 1}),
		},
	})
	e.wantSuggestions(got,
		`2001-db8--7: https://[2001:db8::7]/derp/probe of "web-2" (web-2), status "", accepts any certificate true, from DERP server on web-2`,
		`203.0.113.7: https://203.0.113.7/derp/probe of "web-1" (Web 1), status "", accepts any certificate true, from DERP server on Web 1`,
		`all.example.com: https://all.example.com/healthz of "ctl" (ctl), status "200-299,401,403", accepts any certificate false, from This panel, DERP server on ctl, Cloudflare tunnel, Nginx Proxy Manager on ctl`,
		`both.example.com: https://both.example.com/ of "web-1" (Web 1), status "", accepts any certificate false, from Cloudflare tunnel, Nginx Proxy Manager on Web 1`,
		`closed.example.com: https://closed.example.com/ of "web-1" (Web 1), status "200-299,401,403", accepts any certificate false, from Nginx Proxy Manager on Web 1`,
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
	if n := e.number(`SELECT count(*) FROM monitors_monitors`); n != 7 {
		t.Errorf("%d of 7 suggestions were added", n)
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

func TestHostGoes(t *testing.T) {
	inFleet(t, func(f *fleet) {
		api, shop, wiki := f.at("api", "web-2", "ctl"), f.at("shop", "", "web-2"), f.at("wiki", "", "web-2")
		f.pass(time.Minute)
		eng := f.start(coreactions.Module(coreactions.Deps{}))
		plan := func(name string, want ...string) core.PlanView {
			t.Helper()
			p, err := eng.Plan(f.Context(), admin, core.ActionRef{Name: name, Version: 1}, json.RawMessage(`{"hostId":"web-2"}`), core.PlanOptions{})
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, l := range lines(p) {
				if strings.Contains(l, "monitor") {
					got = append(got, l)
				}
			}
			if !slices.Equal(got, want) {
				t.Errorf("the plan of %s says %q, want %q", name, got, want)
			}
			return p
		}
		rename := func(id, name string) {
			d := f.details(admin, id).Definition
			d.Name = name
			f.run("monitor.update", controller.UpdateInput{ID: id, Definition: d})
		}
		apply := func(p core.PlanView) error {
			_, err := eng.Apply(f.Context(), admin, p.PlanID, core.ApplyOptions{Confirmation: "web-2"})
			return err
		}

		p := plan("core.host.revoke", "  monitors shop and wiki are checked from it and are not measured until it is enrolled again or another host is chosen")
		rename(wiki, "blog")
		if err := apply(p); err != nil {
			t.Errorf("a revocation after an edit: %v", err)
		}
		f.fail("web-2", offline)
		const checked = "  monitors blog and shop are checked from it and are not measured until another host is chosen"
		p = plan("core.host.delete", "  monitor api stays and belongs to no host", checked)
		rename(api, "store")
		if err := apply(p); errcode.From(err).Code != errcode.PlanStateChanged {
			t.Errorf("a deletion after an edit answers %v", err)
		}
		if err := apply(plan("core.host.delete", "  monitor store stays and belongs to no host", checked)); err != nil {
			t.Fatal(err)
		}
		f.pass(5 * time.Minute)
		if m := f.details(admin, api).Monitor; len(f.list(admin).Monitors) != 3 || m.HostID != "" || m.State != "up" {
			t.Errorf("after the deletion there are %d monitors, and the one that belonged to the host is %s", len(f.list(admin).Monitors), short(m))
		}
		for _, id := range []string{shop, wiki} {
			if s := f.state(id); !strings.HasPrefix(s, "unmeasured since ") || !strings.HasSuffix(s, ": the host it was checked from was deleted") {
				t.Errorf("a monitor that it checked is %s", s)
			}
		}
	})
}
