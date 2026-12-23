package controller_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
	"github.com/darkraise/darkpanel/internal/modules/tailscale"
	"github.com/darkraise/darkpanel/internal/modules/tailscale/control"
)

// joining is a fleet with a server on web-1, in whose network are a laptop and web-3, and web-2, which can join.
func joining(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	e.says("web-1", status, server())
	e.deployed("web-1", "headscale.server.deploy", "completed", origin)
	e.says("web-1", nodes, wire.Nodes{Nodes: []wire.Node{
		{ID: "1", Name: "laptop", User: "alice", NodeKey: "nodekey:aa", Addresses: []string{"100.64.0.1", "fd7a:115c:a1e0::1"}},
		{ID: "3", Name: "web-3", Tags: []string{"tag:server"}, NodeKey: "nodekey:33", Addresses: []string{"100.64.0.5", "fd7a:115c:a1e0::5"}},
	}})
	e.says("web-2", node, signedOut())
	e.says("web-2", check, tailscale.ControlCheck{State: "ok", Version: "0.29.9", ServerKey: key})
	e.says("web-3", node, signedIn(origin, "nodekey:33"))
	return e
}

func join(host string) wire.JoinInput {
	return wire.JoinInput{ServerHostID: "h-web-1", HostID: "h-" + host, Tags: []string{"tag:server"}}
}

func TestJoinSteps(t *testing.T) {
	e := joining(t)
	const (
		keyStep   = `key h-web-1 headscale.key.create/v1 {"expiresInSeconds":3600,"forHost":"${input.hostId}","tags":"${input.tags}"}`
		loginStep = `login h-web-2 tailscale.node.login/v1 {"authKey":"${steps.key.output.key}","loginServer":"https://hs.example.com"}`
	)
	e.wantSteps("host.join", join("web-2"), keyStep, loginStep)

	e.says("web-2", node, errcode.New(errcode.TailscaleUnavailable, "tailscaled does not answer on its socket"))
	in := join("web-2")
	in.Install = true
	e.wantSteps("host.join", in, `install h-web-2 tailscale.package.install/v1 {}`, keyStep, loginStep)
}

func TestJoinRefuses(t *testing.T) {
	const cannot = "web-2 cannot sign in at https://hs.example.com: "
	missing := errcode.New(errcode.TailscaleUnavailable, "tailscaled does not answer on its socket")
	checked := func(state control.State, detail string, change ...func(*tailscale.ControlCheck)) tailscale.ControlCheck {
		c := tailscale.ControlCheck{State: string(state), Detail: detail, ServerKey: key}
		for _, f := range change {
			f(&c)
		}
		return c
	}
	for _, tt := range []struct {
		name   string
		set    func(e *env)
		code   errcode.Code
		detail string
	}{
		{"in this network", func(e *env) { e.says("web-2", node, signedIn(origin, "nodekey:33")) }, errcode.InvalidInput, "web-2 is in this network already"},
		{"in this network, as far as its server tells", func(e *env) {
			e.says("web-2", node, signedIn(origin, "nodekey:22"))
			e.says("web-1", nodes, errors.New("no answer"))
		}, errcode.InvalidInput, "web-2 is in this network already"},
		{"in another network", func(e *env) { e.says("web-2", node, signedIn(tailscaleControl, "nodekey:22")) },
			errcode.TailscaleOtherNetwork, "web-2 is signed in to https://controlplane.tailscale.com; log it out first"},
		{"stopped in another network", func(e *env) {
			e.says("web-2", node, signedIn("https://hs.other.com", "nodekey:22", func(st *tailscale.Status) { st.BackendState = "Stopped" }))
		}, errcode.TailscaleOtherNetwork, "web-2 is signed in to https://hs.other.com; log it out first"},
		{"on nobody's list", func(e *env) { e.says("web-2", node, signedIn(origin, "nodekey:22")) },
			errcode.TailscaleOtherNetwork, "web-2 is signed in to an earlier server of this name; log it out first"},
		{"still starting", func(e *env) {
			e.says("web-2", node, signedOut(func(st *tailscale.Status) { st.BackendState = "NoState" }))
		},
			errcode.TailscaleUnavailable, "Tailscale is still starting on web-2; try again in a moment"},
		{"without Tailscale", func(e *env) { e.says("web-2", node, missing) },
			errcode.InvalidInput, "web-2 has no Tailscale, or it does not answer there; let the join install it first"},
		{"with an old Tailscale", func(e *env) { e.says("web-2", node, signedOut(func(st *tailscale.Status) { st.Version = "1.76.1" })) },
			errcode.TailscaleClientTooOld, "Headscale 0.29.9 accepts Tailscale 1.80 and later; this host runs 1.76.1"},
		{"with an old agent", func(e *env) { e.says("web-2", node, signedOut(func(st *tailscale.Status) { st.ControlServer = "" })) },
			errcode.ModuleUnavailable, "the agent of web-2 is too old for this; update it first"},
		{"with an agent that cannot check", func(e *env) {
			e.mu.Lock()
			defer e.mu.Unlock()
			delete(e.hosts["h-web-2"], check)
		}, errcode.ModuleUnavailable, "the agent of web-2 is too old for this; update it first"},
		{"Tailscale turned off", func(e *env) {
			e.sql(`UPDATE core_module_state SET enabled = 0 WHERE host_id = 'h-web-2' AND module_id = 'tailscale'`)
		},
			errcode.ModuleUnavailable, "Tailscale is turned off on web-2"},
		{"offline", func(e *env) { e.offline("web-2") }, errcode.HostOffline, "web-2 is offline"},
		{"where the name does not resolve", func(e *env) { e.says("web-2", check, checked(control.DNS, "the name does not resolve")) },
			errcode.TailscaleControlUnreachable, cannot + "the name does not resolve"},
		{"where WebSockets are off", func(e *env) { e.says("web-2", check, checked(control.Upgrade, "the proxy there drops the upgrade")) },
			errcode.TailscaleControlUnreachable, cannot + "WebSockets are off on its proxy host"},
		{"where a proxy of the admin's drops the upgrade", func(e *env) {
			e.says("web-1", status, server(func(st *wire.Status) { st.Proxy = wire.ProxyOwn }))
			e.says("web-2", check, checked(control.Upgrade, "the proxy there drops the upgrade"))
		}, errcode.TailscaleControlUnreachable, cannot + "the proxy there drops the upgrade"},
		{"where Cloudflare is in between", func(e *env) {
			e.says("web-2", check, checked(control.Upgrade, "the proxy there drops the upgrade", func(c *tailscale.ControlCheck) { c.Cloudflare = true }))
		}, errcode.TailscaleControlUnreachable, cannot + "Cloudflare's proxy is in between; set its DNS record to DNS only"},
		{"where the name leads to another server", func(e *env) {
			e.says("web-2", check, checked(control.OK, "", func(c *tailscale.ControlCheck) { c.ServerKey = "mkey:85" }))
		}, errcode.TailscaleControlUnreachable, cannot + "another Headscale server answers there"},
		{"to a server that does not answer", func(e *env) {
			e.says("web-1", status, server(func(st *wire.Status) {
				st.Healthy, st.ServerKey, st.Container, st.Busy = false, "", wire.ContainerStopped, wire.BusyBackup
			}))
		}, errcode.HeadscaleNotReady, "hs.example.com on web-1 does not answer: it is stopped for a backup"},
		{"to a server that ends again and again", func(e *env) {
			e.says("web-1", status, server(func(st *wire.Status) {
				st.Healthy, st.ServerKey, st.Container, st.LastError = false, "", wire.ContainerRestarting, "opening the database: disk is full"
			}))
		}, errcode.HeadscaleNotReady, "hs.example.com on web-1 does not answer: opening the database: disk is full"},
		{"to no server", func(e *env) { e.says("web-1", status, wire.Status{}) }, errcode.HeadscaleNotDeployed, "host web-1 runs no Headscale server"},
		{"to a server with a name that is none", func(e *env) {
			e.says("web-1", status, server(func(st *wire.Status) { st.Domain = "hs.example.com:8443" }))
		}, errcode.HeadscaleNotReady, `the host reports the server name "hs.example.com:8443", which is no DNS name`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := joining(t)
			tt.set(e)
			_, err := e.steps("host.join", join("web-2"))
			e.refused("the join", err, tt.code, tt.detail)
		})
	}
}

// A host that was broken into names the server of somebody else. No host is sent there, not even to look.
func TestJoinNeedsServerOfOurs(t *testing.T) {
	const why = ": this controller neither deployed nor published that server; publish it from here first, or remove it without its data and deploy it again with them"
	e := joining(t)
	e.sql(`DELETE FROM core_changes`)
	refused := func(what, name string) {
		t.Helper()
		e.asked = nil
		_, err := e.steps("host.join", join("web-2"))
		e.refused(what, err, errcode.InvalidInput, "only web-1 says that it runs "+name+why)
		if got := errcode.From(err).Fields; len(got) != 1 || got[0].Path != "/serverHostId" {
			t.Errorf("%s: it is refused at %+v", what, got)
		}
		if slices.ContainsFunc(e.asked, func(s string) bool { return strings.HasPrefix(s, "web-2 ") }) {
			t.Errorf("%s: asked were %q, want nothing of the host that would join", what, e.asked)
		}
	}
	refused("a server that only its host tells of", domain)
	e.deployed("web-2", "headscale.server.deploy", "completed", origin)
	e.deployed("web-1", "headscale.server.publish", "failed", origin)
	refused("one of this name that was made on another host, or never", domain)

	e.deployed("web-1", "headscale.server.publish", "completed", origin)
	if _, err := e.steps("host.join", join("web-2")); err != nil {
		t.Errorf("a server that was published from here: %v", err)
	}
	// What was made here once stays known when the history is gone, but only under its name.
	e.pass()
	e.sql(`DELETE FROM core_changes`)
	if _, err := e.steps("host.join", join("web-2")); err != nil {
		t.Errorf("a server that is on record as made from here: %v", err)
	}
	e.says("web-1", status, server(func(st *wire.Status) { st.Domain = "hs.evil.com" }))
	refused("another server of its host", "hs.evil.com")
}

func TestHostListNotes(t *testing.T) {
	e := joining(t)
	for _, host := range []string{"other", "earlier", "gone", "away", "off", "old", "starting", "hung", "lapsed", "lapsed-here"} {
		e.host(host)
	}
	e.sql(`INSERT INTO core_hosts (id, name, state, created_at) VALUES ('h-revoked', 'revoked', 'revoked', '2026-12-23T12:00:00Z')`)
	e.says("ctl", node, signedOut(func(st *tailscale.Status) { st.RunSSH, st.Version = true, "1.102.0" }))
	e.says("web-1", node, signedIn(origin, "nodekey:aa"))
	e.says("web-3", node, signedIn(origin, "nodekey:33", func(st *tailscale.Status) { st.Version = "1.103.9" }))
	e.says("other", node, signedIn(tailscaleControl, "nodekey:cc", func(st *tailscale.Status) { st.RunSSH = true }))
	e.says("earlier", node, signedIn(origin, "nodekey:dd"))
	e.says("starting", node, signedOut(func(st *tailscale.Status) { st.BackendState = "NoState" }))
	e.says("hung", node, errors.New("no answer"))
	// The key of a sign-in that ended in another network is still there, and a join would replace it.
	expired := func(server string) func(*tailscale.Status) {
		return func(st *tailscale.Status) { st.ControlServer, st.Expired = server, true }
	}
	e.says("lapsed", node, signedOut(expired("https://hs.other.com")))
	e.says("lapsed-here", node, signedOut(expired(origin)))
	e.offline("away")
	e.sql(`UPDATE core_module_state SET enabled = 0 WHERE host_id = 'h-off' AND module_id = 'tailscale'`)
	e.sql(`UPDATE core_module_state SET available = 0, reason = 'not reported by the host yet' WHERE host_id = 'h-old' AND module_id = 'headscale'`)
	// web-3 reached the controller through this network, web-1 through none, and other through its own, whose addresses
	// mean nothing here.
	for host, addr := range map[string]string{"web-3": "100.64.0.5", "other": "100.64.0.1"} {
		e.sql(`INSERT INTO core_host_tailnet (host_id, addr, stable_id, seen_at) VALUES (?, ?, '', '')`, "h-"+host, addr)
	}
	want := func(what string, lines ...string) {
		t.Helper()
		var got []string
		for _, h := range read[wire.Hosts](e, "host.list", wire.HostInput{HostID: "h-web-1"}).Hosts {
			if h.HostID != "h-"+h.Name || h.Notes == nil {
				t.Errorf("%s: %+v", what, h)
			}
			got = append(got, strings.TrimSpace(strings.Join([]string{h.Name, h.State, h.Server, h.Node, strings.Join(h.Notes, ",")}, " ")))
		}
		if !slices.Equal(got, lines) {
			t.Errorf("%s:\n%s\nwant\n%s", what, strings.Join(got, "\n"), strings.Join(lines, "\n"))
		}
	}
	want("a server that answers",
		"away offline",
		"ctl ready   ssh,controller,client",
		"earlier elsewhere https://hs.example.com",
		"gone missing",
		"hung offline",
		"lapsed ready https://hs.other.com  expired",
		"lapsed-here ready https://hs.example.com",
		"off off",
		"old old",
		"other elsewhere https://controlplane.tailscale.com  ssh",
		"starting starting",
		"web-1 joined https://hs.example.com 1 serverHost",
		"web-2 ready",
		"web-3 joined https://hs.example.com 3 client,agentOverTailnet",
	)

	// Whoever goes by the list has to know when it lacks the devices.
	unread := func(what, why string) {
		t.Helper()
		if got := read[wire.Hosts](e, "host.list", wire.HostInput{HostID: "h-web-1"}).Unread; got != why {
			t.Errorf("%s: the devices are unread because of %q, want %q", what, got, why)
		}
	}
	unread("a server that answers", "")

	// A host that does not answer now may come back through this network, and only through it.
	e.offline("web-3")
	// While the server does not answer, a host that names it counts as joined.
	e.says("web-1", status, server(func(st *wire.Status) { st.Healthy, st.LastError = false, "the container runs, but does not answer" }))
	unread("a server that does not answer", "the container runs, but does not answer")
	got := map[string]wire.Host{}
	for _, h := range read[wire.Hosts](e, "host.list", wire.HostInput{HostID: "h-web-1"}).Hosts {
		got[h.Name] = h
	}
	if h := got["earlier"]; h.State != wire.HostJoined || h.Node != "" {
		t.Errorf("while the server does not answer: %+v, want the host joined", h)
	}
	e.says("web-1", status, server())
	for _, h := range read[wire.Hosts](e, "host.list", wire.HostInput{HostID: "h-web-1"}).Hosts {
		got[h.Name] = h
	}
	if h := got["web-3"]; h.State != wire.HostOffline || h.Node != "3" || !slices.Equal(h.Notes, []string{wire.NoteAgentOverTailnet}) {
		t.Errorf("a host of the network that is offline: %+v, want its device and that it came through this network", h)
	}

	e.says("web-1", nodes, errcode.New(errcode.HeadscaleNotReady, "Headscale did not answer in time"))
	unread("a list that is refused", "Headscale did not answer in time")

	// While the server's own host is offline, the server is known by the name that was last read.
	e.pass()
	e.offline("web-1")
	unread("a server whose host is offline", "web-1 is offline")
	for _, h := range read[wire.Hosts](e, "host.list", wire.HostInput{HostID: "h-web-1"}).Hosts {
		got[h.Name] = h
	}
	if got["web-1"].State != wire.HostOffline || got["earlier"].State != wire.HostJoined || got["other"].State != wire.HostElsewhere {
		t.Errorf("while the server's host is offline: %+v", got)
	}
	if _, err := e.handler("host.list").Read(t.Context(), e.core(admin), json.RawMessage(`{"hostId":"h-web-2"}`)); errcode.From(err).Code != errcode.HeadscaleNotDeployed {
		t.Errorf("the hosts of no server: %v", err)
	}
}
