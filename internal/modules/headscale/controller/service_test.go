package controller_test

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/controller/coreactions"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/ext"
	"github.com/darkraise/darkpanel/internal/modules/headscale/controller"
	"github.com/darkraise/darkpanel/internal/modules/headscale/known"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
	"github.com/darkraise/darkpanel/internal/modules/npm"
	"github.com/darkraise/darkpanel/internal/modules/tailscale/control"
)

func TestServicePublicState(t *testing.T) {
	works := control.Result{State: control.OK, ServerKey: key}
	drops := control.Result{State: control.Upgrade, Detail: "the proxy there drops the upgrade that a device signs in with", ServerKey: key}
	own := func(st *wire.Status) { st.Proxy = wire.ProxyOwn }
	off, turnedOff := proxied(), proxied()
	off.Websockets, turnedOff.Enabled = false, false
	for _, tt := range []struct {
		name    string
		found   control.Result
		server  wire.Status
		proxies []npm.ProxyHostView // nil when Nginx Proxy Manager does not answer
		state   string
		detail  string
	}{
		{"a name that works", works, server(), nil, "ok", ""},
		{"one that shows another key", control.Result{State: control.OK, ServerKey: "mkey:85"}, server(own), nil, "other", "another Headscale server answers there"},
		{"one that shows another key, published here", control.Result{State: control.OK, ServerKey: "mkey:85"}, server(), []npm.ProxyHostView{proxied()},
			"other", "another Headscale server answers there"},
		{"one with WebSockets off", drops, server(), []npm.ProxyHostView{off}, "upgrade", drops.Detail},
		{"one behind Cloudflare", control.Result{State: control.Upgrade, Detail: drops.Detail, Cloudflare: true}, server(own), nil,
			"cloudflare", "Cloudflare's proxy is in between"},
		{"one without a proxy host", control.Result{State: control.Certificate, Detail: "the server there shows no certificate for this name"}, server(),
			[]npm.ProxyHostView{{ID: 1, Domains: []string{"www.example.com"}}}, "unpublished", "Nginx Proxy Manager has no proxy host for it"},
		{"one whose proxy host is turned off", control.Result{State: control.Certificate, Detail: "the server there shows no certificate for this name"}, server(),
			[]npm.ProxyHostView{turnedOff}, "unpublished", "its proxy host is turned off in Nginx Proxy Manager"},
		{"one behind a proxy of the admin's", control.Result{State: control.DNS, Detail: "the name does not resolve"}, server(own),
			[]npm.ProxyHostView{}, "dns", "the name does not resolve"},
		{"one whose Nginx Proxy Manager does not answer", control.Result{State: control.Unreachable, Detail: "the connection was refused"}, server(), nil,
			"unreachable", "the connection was refused"},
		{"a server that does not answer on its host", works, server(func(st *wire.Status) { st.Healthy, st.ServerKey = false, "" }), nil, "unknown", ""},
		{"a server whose key is not known", works, server(func(st *wire.Status) { st.ServerKey = "" }), nil, "unknown", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			e.name = tt.found
			e.says("web-1", status, tt.server)
			if tt.proxies != nil {
				e.publishes("web-1", tt.proxies...)
			}
			e.pass()
			got := e.list()["web-1"].Public
			if got.State != tt.state || got.Detail != tt.detail || (got.CheckedAt == nil) != (tt.state == "unknown") {
				t.Errorf("the name is %+v, want %s: %s", got, tt.state, tt.detail)
			}
			if want := map[bool][]string{false: {origin}}[tt.state == "unknown"]; !slices.Equal(e.probed, want) {
				t.Errorf("asked was %q, want %q", e.probed, want)
			}
		})
	}
}

// TestServiceRenews: a key that ends soon or is refused is renewed once and not again within six hours, whatever came of
// it. Why there is no new one stays beside the key until it is good again.
func TestServiceRenews(t *testing.T) {
	fails := func(message string) func() (core.ChangeView, error) {
		return func() (core.ChangeView, error) {
			return core.ChangeView{State: core.StateFailed, Error: &core.ChangeError{Code: "headscale.not_ready", Message: message}}, nil
		}
	}
	done := func() (core.ChangeView, error) { return core.ChangeView{State: core.StateCompleted}, nil }
	for _, tt := range []struct {
		name  string
		key   string
		renew func() (core.ChangeView, error)
		why   string
	}{
		{"a key that ends soon", wire.KeyExpiring, done, ""},
		{"a refused key", wire.KeyRefused, done, ""},
		{"a renewal that fails", wire.KeyRefused, fails("the container is stopped"), "the API key was not renewed: the container is stopped"},
		{"a renewal that leaves an older key", wire.KeyExpiring, fails(wire.OlderKeyLeft + "the server did not answer in time"),
			"an older API key could not be deleted: the server did not answer in time"},
		{"a renewal that is refused", wire.KeyExpiring, func() (core.ChangeView, error) {
			return core.ChangeView{}, errcode.New(errcode.LockHeld, "lock headscale.apikey is held by change c1")
		}, "the API key was not renewed: lock headscale.apikey is held by change c1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			e.renew = tt.renew
			e.says("web-1", status, server(func(st *wire.Status) { st.Key = tt.key }))
			e.publishes("web-1", proxied())
			for range 3 {
				e.pass()
				if got := e.list()["web-1"].Error; got != tt.why {
					t.Errorf("beside the key stands %q, want %q", got, tt.why)
				}
				e.clock.Advance(time.Minute)
			}
			e.clock.Advance(6*time.Hour - 4*time.Minute)
			e.pass()
			if !slices.Equal(e.tries, []string{"h-web-1"}) {
				t.Errorf("within six hours the hosts %q were asked for another key", e.tries)
			}
			e.clock.Advance(time.Minute)
			e.pass()
			if len(e.tries) != 2 {
				t.Errorf("after six hours the host was asked %d times", len(e.tries))
			}
			e.says("web-1", status, server())
			e.clock.Advance(7 * time.Hour)
			e.pass()
			if got := e.list()["web-1"].Error; len(e.tries) != 2 || got != "" {
				t.Errorf("a good key was renewed %d times, and beside it stands %q", len(e.tries)-2, got)
			}
		})
	}
	e := newEnv(t)
	e.renew = func() (core.ChangeView, error) {
		return core.ChangeView{State: core.StateNeedsRepair, Error: &core.ChangeError{Code: "core.needs_repair", Cause: "headscale.failed", Message: "hunter2"}}, nil
	}
	e.says("web-1", status, server(func(st *wire.Status) { st.Key = wire.KeyExpiring }))
	e.publishes("web-1", proxied())
	e.pass()
	if got := e.list()["web-1"].Error; got != "the API key was not renewed: hunter2" || strings.Contains(e.log.String(), "hunter2") {
		t.Errorf("beside the key stands %q, and the controller logs %s", got, &e.log)
	}
	e = newEnv(t)
	e.says("web-1", status, server(func(st *wire.Status) { st.Key, st.Healthy = wire.KeyExpiring, false }))
	e.says("web-2", status, asFunc(func() any {
		e.offline("web-2") // right after it answered
		return server(func(st *wire.Status) { st.Key, st.Domain = wire.KeyExpiring, "two.example.com" })
	}))
	e.pass()
	if got := e.list(); !slices.Equal(e.tries, []string{"h-web-2"}) || got["web-2"].Error != "the API key was not renewed: web-2 is offline" {
		t.Errorf("asked were %q, and web-2 says %q", e.tries, got["web-2"].Error)
	}
}

// A name that an agent makes up leads the controller nowhere.
func TestNameOfAgent(t *testing.T) {
	for _, name := range []string{"127.0.0.1", "hs.example.com:8443", "user@hs.example.com", "hs.example.com/x", "localhost", "HS.example.com"} {
		e := newEnv(t)
		e.says("web-1", status, server(func(st *wire.Status) { st.Domain = name }))
		e.pass()
		if got := e.list()["web-1"].Public; len(e.probed) != 0 || got.State != wire.PublicUnknown || !strings.HasPrefix(got.Detail, "the host reports the server name") {
			t.Errorf("%s: asked was %q, and the name is %+v", name, e.probed, got)
		}
	}
}

func TestServiceSchedule(t *testing.T) {
	for _, tt := range []struct {
		state control.State
		every int // minutes
	}{{control.OK, 10}, {control.DNS, 2}} {
		e := newEnv(t)
		e.name.State = tt.state
		e.says("web-1", status, server(func(st *wire.Status) { st.Proxy = wire.ProxyOwn }))
		var at []int
		for minute := range 21 {
			before := len(e.probed)
			e.pass()
			if len(e.probed) > before {
				at = append(at, minute)
			}
			e.clock.Advance(time.Minute)
		}
		var want []int
		for m := 0; m <= 20; m += tt.every {
			want = append(want, m)
		}
		if !slices.Equal(at, want) {
			t.Errorf("a name that is %s was checked in the minutes %v, want every %d", tt.state, at, tt.every)
		}
	}

	// Another server behind the name is checked at once.
	e := newEnv(t)
	e.says("web-1", status, server())
	e.pass()
	e.clock.Advance(time.Minute)
	e.says("web-1", status, server(func(st *wire.Status) { st.ServerKey = "mkey:85" }))
	e.publishes("web-1", proxied())
	e.pass()
	if got := e.list()["web-1"].Public.State; len(e.probed) != 2 || got != "other" {
		t.Errorf("after the server got another key its name was asked %d times and is %s, want 2 and other", len(e.probed), got)
	}
}

// The service makes a pass as it starts and one each minute after, and ends with its context.
func TestServiceRuns(t *testing.T) {
	e := newEnv(t)
	services := e.with().Services(ext.Deps{DB: e.db, Clock: e.clock, Log: slog.New(slog.DiscardHandler), Hosts: e})
	if len(services) != 1 || services[0].Name != controller.ServiceName {
		t.Fatalf("services %+v", services)
	}
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan error, 1)
	go func() { ended <- services[0].Run(ctx) }()
	passes := func(want int) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
			e.mu.Lock()
			asked := len(e.asked)
			e.mu.Unlock()
			if e.clock.Pending() == 1 && asked == want*4 {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("the four hosts were asked %d times, want %d passes", asked, want)
			}
		}
	}
	passes(1)
	e.clock.Advance(59 * time.Second)
	passes(1)
	e.clock.Advance(time.Second)
	passes(2)
	cancel()
	if err := <-ended; err != nil || e.clock.Pending() != 0 {
		t.Errorf("the service ended with %v and %d timers", err, e.clock.Pending())
	}
}

func TestServerCheck(t *testing.T) {
	e := newEnv(t)
	in := wire.HostInput{HostID: "h-web-1"}
	if got := read[wire.Server](e, "server.check", in); got.Deployed || got.Host != "web-1" || !got.Online || got.Error != "" || got.CheckedAt != nil || len(e.list()) != 0 {
		t.Errorf("a host without a server: %+v", got)
	}

	// A pass reads the host just before a deployment ends there, and stores what it read just after it was checked.
	deployed, answered := make(chan struct{}), make(chan struct{})
	first := true
	e.says("web-1", status, asFunc(func() any {
		if !first {
			return server()
		}
		first = false
		close(answered)
		<-deployed
		return wire.Status{}
	}))
	ended := make(chan error, 1)
	go func() { ended <- e.with().Pass(t.Context(), e.core(watcher)) }()
	<-answered
	e.clock.Advance(time.Second)
	got := read[wire.Server](e, "server.check", in)
	close(deployed)
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
	if got.Domain != domain || got.Public.State != "ok" || got.CheckedAt == nil || !got.CheckedAt.Equal(e.clock.Now()) {
		t.Errorf("the check answers %+v", got)
	}
	if listed := e.list()["web-1"]; !reflect.DeepEqual(listed, got) {
		t.Errorf("after a pass that began before the check the list has\n%+v\nwant\n%+v", listed, got)
	}

	// A check of a name does not wait until it is due, and one of a host that does not answer keeps the last facts.
	e.clock.Advance(time.Second)
	if read[wire.Server](e, "server.check", in); len(e.probed) != 2 {
		t.Errorf("the name was asked %d times by two checks", len(e.probed))
	}
	last := *got.CheckedAt
	e.clock.Advance(time.Second)
	e.offline("web-1")
	if got := read[wire.Server](e, "server.check", in); got.Online || got.Error != "web-1 is offline" || got.Domain != domain || !got.CheckedAt.After(last) ||
		got.CheckedAt.Equal(e.clock.Now()) {
		t.Errorf("of an offline host the check answers %+v", got)
	}
	e.offline("web-2")
	if got := read[wire.Server](e, "server.check", wire.HostInput{HostID: "h-web-2"}); got.Error != "web-2 is offline" || got.Deployed {
		t.Errorf("of an offline host without a server the check answers %+v", got)
	}
	if _, err := e.handler("server.check").Read(t.Context(), e.core(admin), text(wire.HostInput{HostID: "h-none"})); errcode.From(err).Code != errcode.NotFound {
		t.Errorf("an unknown host: %v", err)
	}
}

func TestServerList(t *testing.T) {
	e := newEnv(t)
	e.says("web-1", status, server(func(st *wire.Status) {
		st.Image, st.Version = image("0.29.8"), "0.29.8"
		st.Relays = []wire.Relay{{HostID: "h-web-3", RegionID: 900, Code: "home", Name: "Home", HostName: "203.0.113.9"}}
	}))
	e.says("web-2", status, wire.Status{Facts: wire.Facts{Relays: []wire.Relay{}}, KeptData: &wire.KeptData{Domain: "old.example.com", Usable: true}})
	e.says("web-3", status, server(func(st *wire.Status) { st.Domain = "three.example.com" }))
	// This controller deployed the server of web-1. That of web-3 it made under another name, or tried to.
	e.deployed("web-1", "headscale.server.deploy", "completed", origin)
	e.deployed("web-3", "headscale.server.deploy", "completed", "https://before.example.com")
	e.deployed("web-3", "headscale.server.publish", "failed", "https://three.example.com")
	e.deployed("ctl", "headscale.server.publish", "completed", "https://three.example.com")
	e.pass()

	got := e.list()
	if !slices.Equal(names(got), []string{"web-1", "web-2", "web-3"}) {
		t.Fatalf("listed are %v", names(got))
	}
	want := server()
	want.Version, want.Relays = "0.29.8", []wire.Relay{{HostID: "h-web-3", RegionID: 900, Code: "home", Name: "Home", HostName: "203.0.113.9"}}
	first := got["web-1"]
	if got, want := string(text(first.Facts)), string(text(want.Facts)); got != want {
		t.Errorf("the facts of web-1 are\n%s\nwant\n%s", got, want)
	}
	if first.HostID != "h-web-1" || !first.Online || first.Off || !first.Recorded || first.UpdateAvailable != "0.29.9" ||
		first.KeptDomain != "" || first.RelayDrift == nil || first.CheckedAt == nil || !first.CheckedAt.Equal(t0) || first.Error != "" {
		t.Errorf("web-1 is %+v", first)
	}
	if kept := got["web-2"]; kept.Deployed || kept.URL != "" || kept.KeptDomain != "old.example.com" || kept.Public.State != wire.PublicUnknown || kept.Recorded {
		t.Errorf("web-2 with kept data is %+v", kept)
	}
	if got["web-3"].Recorded || got["web-3"].UpdateAvailable != "" || got["web-3"].Relays == nil {
		t.Errorf("web-3 is %+v, want one that this controller did not deploy", got["web-3"])
	}
	servers, err := known.Servers(t.Context(), e.db)
	at := netip.MustParseAddr("172.31.254.242")
	if err != nil || !reflect.DeepEqual(servers, []known.Server{{HostID: "h-web-1", Host: "web-1", Domain: domain, Address: at, Relays: []string{"h-web-3"}},
		{HostID: "h-web-3", Host: "web-3", Domain: "three.example.com", Address: at}}) {
		t.Errorf("other modules know %+v, %v", servers, err)
	}

	// A host that cannot be read keeps its last facts, and one where the module is off is not asked.
	e.clock.Advance(time.Minute)
	e.offline("web-1")
	e.says("web-3", status, errcode.New(errcode.DockerEngineUnavailable, "the Docker Engine is not reachable"))
	e.sql(`UPDATE core_module_state SET enabled = 0 WHERE host_id = 'h-web-2' AND module_id = 'headscale'`)
	// Without Docker the module cannot be used on web-3, which had a server, and on ctl, which had none.
	e.sql(`UPDATE core_module_state SET available = 0 WHERE host_id IN ('h-web-3', 'h-ctl') AND module_id = 'headscale'`)
	e.asked = nil
	e.pass()
	got = e.list()
	off := got["web-1"]
	if off.Online || off.Error != "web-1 is offline" || !off.CheckedAt.Equal(t0) || string(text(off.Facts)) != string(text(want.Facts)) || !off.Recorded {
		t.Errorf("offline web-1 is %+v, want its last facts, their time and the reason", off)
	}
	if got["web-3"].Error != "the Docker Engine is not reachable" || !got["web-3"].Online {
		t.Errorf("web-3 is %+v, want what its agent said", got["web-3"])
	}
	if !got["web-2"].Off || slices.Contains(e.asked, "web-2 "+status) {
		t.Errorf("web-2 is %+v and was asked %q; want it off and left alone", got["web-2"], e.asked)
	}
	if slices.Contains(e.asked, "ctl "+status) {
		t.Errorf("ctl was asked %q, want it left alone without Docker", e.asked)
	}

	// What is read again is no longer an error, and a host with nothing left has no row.
	e.clock.Advance(time.Minute)
	e.says("web-3", status, wire.Status{})
	e.host("web-9")
	e.sql(`DELETE FROM core_hosts WHERE name = 'web-2'`)
	e.pass()
	if got := e.list(); !slices.Equal(names(got), []string{"web-1"}) {
		t.Errorf("listed are %v, want only web-1", names(got))
	}
}

// Whatever one host answers, and whatever stands in its row, the others are read, checked, listed and given other keys as
// before. So is the one host, once it answers well again.
func TestOneHostHoldsUpNobody(t *testing.T) {
	const late = "10000-01-01T00:59:59.000000000Z"
	end := time.Date(9999, 12, 31, 23, 59, 59, 0, time.FixedZone("", -3600)) // the year 10000 in UTC
	begin := time.Date(0, 1, 1, 0, 0, 0, 0, time.FixedZone("", 3600))
	for _, tt := range []struct {
		name string
		says any
		row  string // a statement about what is stored of the host
		why  string
	}{
		{"a time after the last year", server(func(st *wire.Status) { st.KeyExpires = &end }), "", "web-2 names a time that no calendar has"},
		{"a time before the first year", server(func(st *wire.Status) { st.KeyExpires = &begin }), "", "web-2 names a time that no calendar has"},
		{"a flood", server(func(st *wire.Status) { st.Version = strings.Repeat("9", 1<<20) }), "", "web-2 answers more about its server than there is to say"},
		{"no answer", errors.New("no"), "", "the agent of web-2 did not answer"},
		{"a row with such a time", errors.New("no"), `UPDATE headscale_servers SET key_expires_at = '` + late + `', renew_tried_at = 'x', public_checked_at = '` + late + `',
			checked_at = '` + late + `' WHERE host_id = 'h-web-2'`, "the agent of web-2 did not answer"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			e.renew = func() (core.ChangeView, error) { return core.ChangeView{State: core.StateCompleted}, nil }
			two := func(st *wire.Status) { st.Domain, st.Proxy = "two.example.com", wire.ProxyOwn }
			e.says("web-1", status, server(func(st *wire.Status) { st.Proxy = wire.ProxyOwn }))
			e.says("web-2", status, server(two))
			e.deployed("web-1", "headscale.server.deploy", "completed", origin)
			e.deployed("web-2", "headscale.server.deploy", "completed", "https://two.example.com")
			e.pass()

			e.says("web-1", status, server(func(st *wire.Status) { st.Proxy, st.Key = wire.ProxyOwn, wire.KeyExpiring }))
			e.says("web-2", status, tt.says)
			if tt.row != "" {
				e.sql(tt.row)
			}
			for range 11 {
				e.clock.Advance(time.Minute)
				e.pass()
			}
			good := e.list()["web-1"]
			if good.Error != "" || !good.CheckedAt.Equal(e.clock.Now()) || !slices.Equal(e.tries, []string{"h-web-1"}) {
				t.Errorf("web-1 is %+v, and asked for another key was %q", good, e.tries)
			}
			if n := len(slices.DeleteFunc(slices.Clone(e.probed), func(s string) bool { return s != origin })); n != 2 {
				t.Errorf("in eleven minutes the name of web-1 was checked %d times, want twice", n)
			}
			if bad := e.list()["web-2"]; bad.Error != tt.why || bad.Domain != "two.example.com" {
				t.Errorf("web-2 is %+v, want its last facts and why it could not be read: %s", bad, tt.why)
			}
			read[wire.Server](e, "server.check", wire.HostInput{HostID: "h-web-1"})
			used, err := controller.NamesInUse(t.Context(), e.db)
			if err != nil || len(used) != 2 {
				t.Errorf("the names in use are %+v, %v", used, err)
			}
			if servers, err := known.Servers(t.Context(), e.db); err != nil || len(servers) != 2 {
				t.Errorf("other modules know %+v, %v", servers, err)
			}

			e.says("web-2", status, server(two))
			e.clock.Advance(time.Minute)
			e.pass()
			if got := e.list()["web-2"]; got.Error != "" || !got.CheckedAt.Equal(e.clock.Now()) || got.KeyExpires == nil {
				t.Errorf("once it answers well again web-2 is %+v", got)
			}
		})
	}
}

// A stored DERP server that cannot be read keeps no Headscale server from being read.
func TestDriftUnread(t *testing.T) {
	e := newEnv(t)
	e.says("web-1", status, server(func(st *wire.Status) {
		st.Relays = []wire.Relay{{HostID: "h-web-3", RegionID: 900, Code: "home", Name: "Home", HostName: "203.0.113.9"}}
	}))
	e.pass()
	e.sql(`INSERT INTO derp_servers (host_id, mode, host_name, derper_version, cert_not_after, unit_active, checked_at)
		VALUES ('h-web-2', 'ip', '203.0.113.20', 'v1', '', 1, 'x')`)
	e.clock.Advance(time.Minute)
	e.pass()
	got := e.list()["web-1"]
	if got.Error != "" || !got.CheckedAt.Equal(e.clock.Now()) || !slices.Equal(got.RelayDrift, []wire.Drift{{Name: "Home", State: wire.DriftGone}}) {
		t.Errorf("web-1 is %+v, want it read now and what was known of its relays", got)
	}
}

// A pass that is cut off stores nothing, also not that the hosts did not answer.
func TestPassCutOff(t *testing.T) {
	e := newEnv(t)
	e.says("web-1", status, server())
	e.pass()
	e.clock.Advance(time.Minute)
	ctx, cancel := context.WithCancel(t.Context())
	e.says("web-1", status, asFunc(func() any {
		cancel()
		return errors.New("cut off")
	}))
	if err := e.with().Pass(ctx, e.core(watcher)); !errors.Is(err, context.Canceled) {
		t.Errorf("the pass ended with %v", err)
	}
	if got := e.list()["web-1"]; got.Error != "" || !got.CheckedAt.Equal(t0) {
		t.Errorf("web-1 is %+v, want what was known", got)
	}
}

func TestHostGoes(t *testing.T) {
	e := newEnv(t)
	e.says("web-1", status, server())
	e.says("web-2", status, wire.Status{KeptData: &wire.KeptData{Domain: domain}})
	e.pass()
	// The admin can also be rid of a host that told a time which cannot be read back.
	e.sql(`UPDATE headscale_servers SET key_expires_at = '10000-01-01T00:59:59.000000000Z' WHERE host_id = 'h-web-1'`)
	controller.Services(ext.Deps{})
	eng := e.engine(coreactions.Module(coreactions.Deps{}))
	for _, tt := range []struct{ action, host, want string }{
		{"core.host.revoke", "h-web-1", "  the Headscale server hs.example.com on it runs on, but Darkpanel no longer looks after it"},
		{"core.host.delete", "h-web-1", "  Darkpanel forgets the Headscale server hs.example.com, which runs on"},
		{"core.host.delete", "h-web-2", ""},
		{"core.host.revoke", "h-web-3", ""},
	} {
		p, err := eng.Plan(t.Context(), admin, core.ActionRef{Name: tt.action, Version: 1}, text(core.HostIDInput{HostID: tt.host}), core.PlanOptions{})
		if err != nil {
			t.Fatalf("%s of %s: %v", tt.action, tt.host, err)
		}
		var got []string
		for _, l := range p.Diff {
			if strings.Contains(l.Text, "Headscale") {
				got = append(got, l.Op+" "+l.Text)
			}
		}
		if strings.Join(got, "\n") != tt.want {
			t.Errorf("the plan of %s of %s says %q, want %q", tt.action, tt.host, got, tt.want)
		}
	}
}
