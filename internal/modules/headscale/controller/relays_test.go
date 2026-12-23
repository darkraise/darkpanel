package controller_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/derp"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
	"github.com/darkraise/darkpanel/internal/modules/tailscale"
)

var pin = "sha256-raw:" + strings.Repeat("ab", 32)

// relaying is joining with a DERP server on web-3, which admits only its host's network, and one on web-2 for everybody.
func relaying(t *testing.T) *env {
	t.Helper()
	e := joining(t)
	e.says("web-2", relay, derp.ServerStatus{Installed: true, Mode: "letsencrypt", HostName: "derp.example.com"})
	e.says("web-3", relay, derp.ServerStatus{Installed: true, Mode: "ip", HostName: "203.0.113.9", CertName: pin, VerifyClients: true})
	return e
}

func relays(hosts ...string) wire.RelaysSetInput {
	in := wire.RelaysSetInput{HostID: "h-web-1", Relays: []wire.RelayChoice{}}
	for i, h := range hosts {
		in.Relays = append(in.Relays, wire.RelayChoice{HostID: "h-" + h, RegionID: 900 + i, Code: h, Name: "Relay of " + h})
	}
	return in
}

// The step gets the address and the pin that the relay's host tells, and no text in it is a reference of the engine's.
func TestRelaysSetSteps(t *testing.T) {
	e := relaying(t)
	in := relays("web-3", "web-2")
	in.Tailscale, in.Relays[1].Name = true, "${steps.x.output.y}"
	e.wantSteps("relays.set", in, `relays h-web-1 headscale.relays.apply/v1 {"relays":[`+
		`{"hostId":"h-web-3","regionId":900,"code":"web-3","name":"Relay of web-3","hostName":"203.0.113.9","ipv4":"203.0.113.9","certName":"`+pin+`"},`+
		`{"hostId":"h-web-2","regionId":901,"code":"web-2","name":"$${steps.x.output.y}","hostName":"derp.example.com"}],"tailscale":true}`)
	e.says("web-3", relay, derp.ServerStatus{Installed: true, Mode: "ip", HostName: "2001:db8::9", CertName: pin})
	e.wantSteps("relays.set", relays("web-3"), `relays h-web-1 headscale.relays.apply/v1 {"relays":[`+
		`{"hostId":"h-web-3","regionId":900,"code":"web-3","name":"Relay of web-3","hostName":"2001:db8::9","ipv6":"2001:db8::9","certName":"`+pin+`"}],"tailscale":false}`)
}

func TestRelaysSetRefuses(t *testing.T) {
	const strange = "the relay of web-3 admits only devices of the network that web-3 is in, which is not this one; add the host first"
	for _, tt := range []struct {
		name   string
		set    func(e *env)
		code   errcode.Code
		detail string
	}{
		{"a relay on a host that is offline", func(e *env) { e.offline("web-3") }, errcode.InvalidInput, "web-3 is offline, so its relay cannot be checked"},
		{"a host without a relay", func(e *env) { e.says("web-3", relay, derp.ServerStatus{}) }, errcode.InvalidInput, "web-3 runs no DERP server"},
		{"a host that is unknown", func(e *env) { e.sql(`DELETE FROM core_hosts WHERE name = 'web-3'`) }, errcode.InvalidInput, "no host h-web-3"},
		{"a relay for another network", func(e *env) { e.says("web-3", node, signedIn("https://hs.other.com", "nodekey:33")) }, errcode.InvalidInput, strange},
		{"one that is signed out", func(e *env) { e.says("web-3", node, signedOut()) }, errcode.InvalidInput, strange},
		{"one that this server does not know", func(e *env) { e.says("web-3", node, signedIn(origin, "nodekey:44")) }, errcode.InvalidInput, strange},
		{"one without Tailscale", func(e *env) { e.says("web-3", node, errcode.New(errcode.TailscaleUnavailable, "no socket")) }, errcode.InvalidInput, strange},
		{"a server that does not answer", func(e *env) {
			e.says("web-1", status, server(func(st *wire.Status) {
				st.Healthy, st.Container, st.Busy = false, wire.ContainerStopped, wire.BusyBackup
			}))
		}, errcode.HeadscaleNotReady, "hs.example.com on web-1 does not answer: it is stopped for a backup"},
		{"no server", func(e *env) { e.says("web-1", status, wire.Status{}) }, errcode.HeadscaleNotDeployed, "host web-1 runs no Headscale server"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := relaying(t)
			tt.set(e)
			_, err := e.steps("relays.set", relays("web-2", "web-3"))
			e.refused("the relays", err, tt.code, tt.detail)
			if fields := errcode.From(err).Fields; tt.code == errcode.InvalidInput && (len(fields) != 1 || fields[0].Path != "/relays/1/hostId") {
				t.Errorf("the refusal is about %+v, want the second relay", fields)
			}
		})
	}
	// A relay for everybody may stand anywhere.
	e := relaying(t)
	e.says("web-2", node, signedIn("https://hs.other.com", "nodekey:22", func(st *tailscale.Status) { st.BackendState = "Running" }))
	if _, err := e.steps("relays.set", relays("web-2")); err != nil {
		t.Errorf("a relay that does not ask who its clients are: %v", err)
	}
}

// TestRelayDrift: a relay whose certificate or name is another one now shows as changed and one that was removed as gone,
// in each pass and in a check.
func TestRelayDrift(t *testing.T) {
	e := relaying(t)
	record := func(host, name, pin string) {
		e.sql(`INSERT OR REPLACE INTO derp_servers (host_id, mode, host_name, derper_version, cert_name, unit_active, checked_at) VALUES (?, 'ip', ?, 'v1', ?, 1, ?)`,
			"h-"+host, name, pin, "2026-12-23T12:00:00.000000000Z")
	}
	list := []wire.Relay{{HostID: "h-ctl", RegionID: 900, Code: "a", Name: "Same", HostName: "203.0.113.1", CertName: pin},
		{HostID: "h-web-2", RegionID: 901, Code: "b", Name: "Renewed", HostName: "203.0.113.2", CertName: pin},
		{HostID: "h-web-3", RegionID: 902, Code: "c", Name: "Removed", HostName: "203.0.113.3", CertName: pin}}
	e.says("web-1", status, server(func(st *wire.Status) { st.Relays = list }))
	record("ctl", "203.0.113.1", pin)
	record("web-2", "203.0.113.2", "sha256-raw:"+strings.Repeat("cd", 32))
	e.pass()
	if got, want := e.list()["web-1"].RelayDrift, []wire.Drift{{Name: "Renewed", State: "changed"}, {Name: "Removed", State: "gone"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("the relays that changed are %+v, want %+v", got, want)
	}
	record("ctl", "derp.example.com", "")
	record("web-2", "203.0.113.2", pin)
	record("web-3", "203.0.113.3", pin)
	e.clock.Advance(1)
	if got, want := read[wire.Server](e, "server.check", wire.HostInput{HostID: "h-web-1"}).RelayDrift, []wire.Drift{{Name: "Same", State: "changed"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("the relays that changed are %+v, want %+v", got, want)
	}
}
