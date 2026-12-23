package controller_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
	"github.com/darkraise/darkpanel/internal/modules/npm"
)

const (
	publicStep  = `public  npm.public.check/v1 {"hostId":"${input.hostId}"}`
	networkStep = `network h-web-1 npm.network.attach/v1 {"claimant":"headscale","network":"darkpanel-headscale","target":"darkpanel-headscale"}`
)

func deploy(proxy string) wire.DeployInput {
	return wire.DeployInput{HostID: "h-web-1", Domain: domain, Proxy: proxy}
}

func TestDeploySteps(t *testing.T) {
	e := newEnv(t)
	e.publishes("web-1")
	in := deploy(wire.ProxyNPM)
	in.BaseDomain, in.UseExisting = "home.internal", true
	const (
		run   = `server h-web-1 headscale.server.run/v1 {"baseDomain":"${input.baseDomain}","domain":"${input.domain}","useExisting":true}`
		proxy = `proxy h-web-1 npm.proxyhost.add/v1 {"certificateId":"${steps.cert.output.id}","domains":["${input.domain}"],` +
			`"forwardHost":"${steps.server.output.address}","forwardPort":8080,"forwardScheme":"http","hsts":true,"sslForced":true,"websockets":true}`
	)
	e.wantSteps("server.deploy", in, publicStep, run, networkStep+" at its turn",
		`cert h-web-1 npm.certificate.request/v1 {"domains":["${input.domain}"]}`, proxy)

	// A proxy of the admin's needs nothing of Nginx Proxy Manager, nor that there is one.
	e.wantSteps("server.deploy", wire.DeployInput{HostID: "h-web-2", Domain: domain, Proxy: wire.ProxyOwn},
		`server h-web-2 headscale.server.run/v1 {"domain":"${input.domain}"}`)

	// Of the certificates for exactly this name the one that ends last is used again, unless it ends within a week.
	ends := func(id int, days float64, domains ...string) npm.CertificateView {
		layout := "2006-01-02T15:04:05.000Z"
		if id%2 == 0 {
			layout = time.DateTime // as of another database behind Nginx Proxy Manager
		}
		return npm.CertificateView{ID: id, Domains: domains, ExpiresOn: t0.Add(time.Duration(days * 24 * float64(time.Hour))).Format(layout)}
	}
	unread := npm.CertificateView{ID: 9, Domains: []string{domain}, ExpiresOn: "soon"}
	for _, tt := range []struct {
		held []npm.CertificateView
		id   string // "" when a new one is requested
	}{
		{[]npm.CertificateView{ends(4, 8, domain), ends(6, 30, domain), ends(5, 60, "HS.example.com"), ends(7, 90, domain, "www.example.com"), ends(8, 90, "example.com"), unread}, "5"},
		{[]npm.CertificateView{ends(4, 6.9, domain), unread}, ""},
	} {
		e.says("web-1", certs, npm.CertificateList{Items: tt.held})
		steps, err := e.steps("server.deploy", deploy(wire.ProxyNPM))
		if err != nil {
			t.Fatal(err)
		}
		var last struct{ CertificateID json.RawMessage }
		if err := json.Unmarshal(steps[len(steps)-1].Input, &last); err != nil {
			t.Fatal(err)
		}
		if want := map[bool]int{true: 5, false: 4}[tt.id == ""]; len(steps) != want || tt.id != "" && string(last.CertificateID) != tt.id {
			t.Errorf("with %+v there are %d steps, and the proxy host gets certificate %s; want %d and %q", tt.held, len(steps), last.CertificateID, want, tt.id)
		}
	}
}

func TestDeployRefuses(t *testing.T) {
	for _, tt := range []struct {
		name   string
		set    func(e *env)
		code   errcode.Code
		detail string // "" when it is planned
	}{
		{"no Nginx Proxy Manager", func(e *env) { e.says("web-1", npmIs, npm.InstanceStatus{Public: "no"}) },
			errcode.NPMNotPublic, "Nginx Proxy Manager is not deployed on host web-1"},
		{"one that nobody confirmed", func(e *env) {
			e.says("web-1", npmIs, npm.InstanceStatus{Deployed: true, Public: "no"})
			e.says("web-1", "firewall.docker", map[string]any{})
		}, errcode.NPMNotPublic, "the Nginx Proxy Manager instance on host web-1 is not confirmed public: confirm that ports 80 and 443 are reachable from outside, " +
			"or open them through the firewall integration"},
		{"a proxy host with the name", func(e *env) {
			e.publishes("web-1", npm.ProxyHostView{ID: 7, Enabled: true, Domains: []string{"example.com", "HS.example.com"}})
		},
			errcode.HeadscaleNameTaken, "Nginx Proxy Manager on web-1 already has a proxy host for hs.example.com; remove it there first"},
		{"a server on the host", func(e *env) { e.says("web-1", status, server(func(st *wire.Status) { st.Domain = "old.example.com" })) },
			errcode.HeadscaleAlreadyDeployed, "host web-1 already runs the Headscale server old.example.com"},
		{"a server of the name elsewhere", func(e *env) {
			e.says("web-2", status, server())
			e.pass()
		}, errcode.HeadscaleNameTaken, "hs.example.com is served by web-2; remove that server first, or remove web-2 from the fleet if it no longer exists"},
		{"one on a host that is gone", func(e *env) {
			e.says("web-2", status, server())
			e.pass()
			e.offline("web-2")
			e.sql(`UPDATE core_hosts SET state = 'revoked' WHERE name = 'web-2'`)
		}, errcode.HeadscaleNameTaken, "hs.example.com is served by web-2; remove that server first, or remove web-2 from the fleet if it no longer exists"},
		{"one that was removed since", func(e *env) {
			e.says("web-2", status, server())
			e.pass()
			e.says("web-2", status, wire.Status{})
		}, "", ""},
		{"the module is off", func(e *env) {
			e.sql(`UPDATE core_module_state SET enabled = 0 WHERE host_id = 'h-web-1' AND module_id = 'headscale'`)
		},
			errcode.ModuleUnavailable, "Headscale is turned off on web-1"},
		{"the host is offline", func(e *env) { e.offline("web-1") }, errcode.HostOffline, "web-1 is offline"},
		{"its agent is from before the module", func(e *env) {
			e.mu.Lock()
			defer e.mu.Unlock()
			delete(e.hosts["h-web-1"], status)
		}, errcode.ModuleUnavailable, "the agent of web-1 is too old for this; update it first"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			e.publishes("web-1")
			tt.set(e)
			_, err := e.steps("server.deploy", deploy(wire.ProxyNPM))
			if tt.detail == "" {
				if err != nil {
					t.Errorf("refused: %v", err)
				}
				return
			}
			e.refused("the deployment", err, tt.code, tt.detail)
		})
	}
	e := newEnv(t)
	_, err := e.steps("server.deploy", wire.DeployInput{HostID: "h-none", Domain: domain, Proxy: wire.ProxyOwn})
	e.refused("an unknown host", err, errcode.NotFound, "no host h-none")
}

// A server that a deployment has just made is known before the service has read its host, and also when it never can: its
// name is taken, and it stands in the list as one of this controller's.
func TestDeployedIsKnownAtOnce(t *testing.T) {
	e := newEnv(t)
	e.pass()
	in := wire.DeployInput{HostID: "h-web-2", Domain: domain, BaseDomain: "home.internal", Proxy: wire.ProxyOwn}
	run := text(wire.Run{URL: origin, Address: "172.31.254.242"})
	e.clock.Advance(5 * time.Second)
	if _, err := e.handler("server.deploy").Output(t.Context(), e.core(admin), text(in), map[string]json.RawMessage{"server": run}); err != nil {
		t.Fatal(err)
	}
	e.offline("web-2")
	_, err := e.steps("server.deploy", deploy(wire.ProxyOwn))
	e.refused("a second server of the name", err, errcode.HeadscaleNameTaken,
		"hs.example.com is served by web-2; remove that server first, or remove web-2 from the fleet if it no longer exists")
	got := e.list()["web-2"]
	if !got.Deployed || !got.Recorded || got.URL != origin || got.BaseDomain != "home.internal" || got.Address != "172.31.254.242" || got.Proxy != wire.ProxyOwn ||
		got.Phase != wire.PhaseReady || !got.Healthy || got.Public.State != wire.PublicUnknown || got.Error != "" {
		t.Errorf("listed is %+v", got)
	}

	// The facts of a host that was read when its server was ready stay, but not those from before that, or of an earlier
	// server of the name.
	for _, tt := range []struct {
		what    string
		says    func(*wire.Status)
		version string
	}{
		{"a server that is ready", func(*wire.Status) {}, "0.29.9"},
		{"one that is being set up", func(st *wire.Status) { st.Phase = wire.PhaseCreating }, ""},
		{"an earlier one", func(st *wire.Status) { st.Address = "172.31.254.226" }, ""},
	} {
		e := newEnv(t)
		e.says("web-2", status, server(tt.says))
		e.pass()
		if _, err := e.handler("server.deploy").Output(t.Context(), e.core(admin), text(in), map[string]json.RawMessage{"server": run}); err != nil {
			t.Fatal(err)
		}
		if got := e.list()["web-2"]; !got.Recorded || got.Phase != wire.PhaseReady || got.Address != "172.31.254.242" || got.Version != tt.version {
			t.Errorf("after a reading of %s listed is %+v", tt.what, got)
		}
	}
}

func TestPublish(t *testing.T) {
	e := newEnv(t)
	e.says("web-1", status, server(func(st *wire.Status) { st.Proxy = wire.ProxyOwn }))
	e.publishes("web-1")
	in := wire.HostInput{HostID: "h-web-1"}
	e.wantSteps("server.publish", in, publicStep, networkStep, `cert h-web-1 npm.certificate.request/v1 {"domains":["hs.example.com"]}`,
		`proxy h-web-1 npm.proxyhost.add/v1 {"certificateId":"${steps.cert.output.id}","domains":["hs.example.com"],"forwardHost":"172.31.254.242",`+
			`"forwardPort":8080,"forwardScheme":"http","hsts":true,"sslForced":true,"websockets":true}`)

	e.publishes("web-1", proxied())
	_, err := e.steps("server.publish", in)
	e.refused("a published server", err, errcode.HeadscaleNameTaken, "hs.example.com is published through Nginx Proxy Manager on web-1 already")
	e.publishes("web-1", npm.ProxyHostView{ID: 7, Enabled: true, Domains: []string{domain}, Websockets: true})
	_, err = e.steps("server.publish", in)
	e.refused("a proxy host made by hand", err, errcode.HeadscaleNameTaken,
		"Nginx Proxy Manager on web-1 already has a proxy host for hs.example.com; remove it there first")
	off := proxied()
	off.Websockets = false
	e.publishes("web-1", off)
	_, err = e.steps("server.publish", in)
	e.refused("one without WebSockets", err, errcode.HeadscaleNameTaken,
		"Nginx Proxy Manager on web-1 already has a proxy host for hs.example.com, with WebSockets off; turn them on there, since no device can sign in without them")

	off = proxied()
	off.Enabled = false
	e.publishes("web-1", off)
	_, err = e.steps("server.publish", in)
	e.refused("one that is turned off", err, errcode.HeadscaleNameTaken,
		"Nginx Proxy Manager on web-1 already has a proxy host for hs.example.com, which is turned off; turn it on there")

	// What stands in the steps as the agent said it is a name and an address, and no reference of the engine's.
	e.publishes("web-1")
	for _, lie := range []func(*wire.Status){
		func(st *wire.Status) { st.Domain = "${steps.cert.output.id}" },
		func(st *wire.Status) { st.Domain = "hs.example.com:8443" },
		func(st *wire.Status) { st.Address = "${steps.cert.output.id}" },
		func(st *wire.Status) { st.Address = "fe80::1%${steps.cert.output.id}" },
		func(st *wire.Status) { st.Address = "fd00::1" },
	} {
		e.says("web-1", status, server(lie))
		if steps, err := e.steps("server.publish", in); errcode.From(err).Code != errcode.HeadscaleNotReady {
			t.Errorf("published with %+v, %v", steps, err)
		}
	}
	e.says("web-1", status, server(func(st *wire.Status) { st.Phase = wire.PhaseUpdating }))
	_, err = e.steps("server.publish", in)
	e.refused("a server that is being updated", err, errcode.HeadscaleNotReady, "hs.example.com on web-1 cannot be published now: it is being updated")
	_, err = e.steps("server.publish", wire.HostInput{HostID: "h-web-2"})
	e.refused("a host without a server", err, errcode.HeadscaleNotDeployed, "host web-2 runs no Headscale server")
}

// A server that Darkpanel does not publish is behind a proxy of the admin's, which may well be a proxy host that somebody
// made by hand in the same Nginx Proxy Manager. That one is theirs.
func TestUnpublishRefuses(t *testing.T) {
	e := newEnv(t)
	in := wire.HostInput{HostID: "h-web-1"}
	e.says("web-1", status, server())
	e.wantSteps("server.unpublish", in, `proxy h-web-1 npm.proxyhost.remove/v1 {"domain":"hs.example.com"}`,
		`network h-web-1 npm.network.detach/v1 {"claimant":"headscale","network":""}`)

	e.says("web-1", status, server(func(st *wire.Status) { st.Proxy = wire.ProxyOwn }))
	e.publishes("web-1", npm.ProxyHostView{ID: 7, Domains: []string{domain}, Websockets: true})
	_, err := e.steps("server.unpublish", in)
	e.refused("a proxy host made by hand", err, errcode.InvalidInput, "Darkpanel does not publish hs.example.com on web-1 through Nginx Proxy Manager")
	_, err = e.steps("server.unpublish", wire.HostInput{HostID: "h-web-2"})
	e.refused("a host without a server", err, errcode.HeadscaleNotDeployed, "host web-2 runs no Headscale server")
}

func TestOutputs(t *testing.T) {
	e := newEnv(t)
	for _, tt := range []struct {
		name  string
		steps map[string]json.RawMessage
		want  string
	}{
		{"server.deploy", map[string]json.RawMessage{"server": text(wire.Run{URL: origin})}, `{"url":"https://hs.example.com"}`},
		{"server.publish", map[string]json.RawMessage{"proxy": text(proxied())}, `{"url":"https://hs.example.com"}`},
		{"server.unpublish", map[string]json.RawMessage{"proxy": text(npm.ProxyHostView{Domains: []string{domain}})}, `{"domain":"hs.example.com"}`},
		{"host.join", map[string]json.RawMessage{"login": json.RawMessage(`{"dnsName":"web-2.tailnet.internal","addresses":["100.64.0.5"]}`)},
			`{"dnsName":"web-2.tailnet.internal","addresses":["100.64.0.5"]}`},
	} {
		if got, err := e.handler(tt.name).Output(t.Context(), e.core(admin), json.RawMessage(`{}`), tt.steps); err != nil || string(got) != tt.want {
			t.Errorf("%s answers %s, %v; want %s", tt.name, got, err, tt.want)
		}
		if got, err := e.handler(tt.name).Output(t.Context(), e.core(admin), json.RawMessage(`{}`), nil); err == nil {
			t.Errorf("%s answers %s without its steps", tt.name, got)
		}
	}
}
