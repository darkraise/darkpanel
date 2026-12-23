package mesh

import (
	"net/netip"
	"reflect"
	"testing"
	"time"
)

var noon = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

func ago(d time.Duration) time.Time { return noon.Add(-d) }

// member is a host that is as it should be since long, answered half a minute
// ago and has its address, if it has one, on its interface.
func member(name, endpoint string) Host {
	old := ago(100 * time.Hour)
	h := Host{Name: name, Port: 51820, EndpointSince: old, PublicKey: name, KeySince: old, Joined: old, PushedAt: old, Online: true,
		Rules: []string{KindPort, KindHosts}, Placed: []string{KindPort, KindHosts},
		ReadAt: ago(30 * time.Second), Key: name, Families: []string{"ipv4"}, Firewall: FirewallState{Installed: true, Active: true}, PortOpen: PortYes,
		Held: RuleStates{Port: RuleHeld, Hosts: RuleHeld, Devices: RuleMissing}, Peers: map[string]Peer{}}
	if endpoint != "" {
		h.Endpoint = netip.MustParseAddrPort(endpoint)
		h.Addresses = []HostAddress{{Address: netip.PrefixFrom(h.Endpoint.Addr(), 24), Default: true}}
	}
	return h
}

// TestMemberState makes one state after the other hold, from the last row of
// the table to the first, so each has to win over all that it is above.
func TestMemberState(t *testing.T) {
	at := func(d time.Duration) *time.Time { return orNil(ago(d)) }
	h := member("web-2", "203.0.113.2:51820")
	for _, tt := range []struct {
		change func()
		want   Standing
	}{
		{func() {}, Standing{State: "current", Detail: "Up to date"}},
		{func() { h.Behind = true }, Standing{State: "working", Detail: "Setting up"}},
		{func() { h.RetryAt = ago(-3 * time.Hour) },
			Standing{State: "working", Detail: "Something on web-2 undoes what Darkpanel sets up there", RetryAt: at(-3 * time.Hour)}},
		{func() { h.RulesError, h.RulesRetryAt = "the change would cut ssh", ago(-time.Hour) },
			Standing{State: "firewall", Detail: "the change would cut ssh", RetryAt: at(-time.Hour)}},
		{func() { h.PushError, h.RetryAt = "51820/udp is in use by dnsmasq", ago(-2*time.Hour) },
			Standing{State: "refused", Detail: "51820/udp is in use by dnsmasq", RetryAt: at(-2 * time.Hour)}},
		{func() { h.Key, h.KeySince = "another", ago(5*time.Hour) },
			Standing{State: "key", Detail: "web-2 uses another key than Darkpanel knows. It is taken over in 19 h."}},
		{func() { h.RetireKey = "another" },
			Standing{State: "key", Detail: "web-2 uses a key it must not use: 51820/udp is in use by dnsmasq", RetryAt: at(-2 * time.Hour)}},
		{func() { h.ReadAt = ago(4 * time.Minute) }, Standing{State: "offline", Detail: "Offline", Since: at(4 * time.Minute)}},
		{func() { h.Silent = "Internal error" }, Standing{State: "silent", Detail: "It does not say what it holds: Internal error", Since: at(4 * time.Minute)}},
		{func() { h.Module = MemberOff }, Standing{State: "off", Detail: "Turned off on this host"}},
		{func() { h.Module = MemberOld }, Standing{State: "old", Detail: "Update its agent"}},
		{func() { h.Online, h.LastSeen = false, ago(time.Hour) }, Standing{State: "offline", Detail: "Offline", Since: at(time.Hour)}},
		{func() { h.Revoked = true }, Standing{State: "revoked", Detail: "Revoked"}},
	} {
		tt.change()
		if got := MemberState(h, noon); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%+v, want %+v", got, tt.want)
		}
	}

	joined := member("web-2", "")
	joined.Joined, joined.ReadAt = ago(10*time.Second), time.Time{}
	if got := MemberState(joined, noon).State; got != MemberWorking {
		t.Errorf("a host that has just joined is %s", got)
	}
	renewed := member("web-2", "")
	renewed.PublicKey, renewed.KeySince = "new", ago(10*time.Second)
	if got := MemberState(renewed, noon).State; got != MemberCurrent {
		t.Errorf("a host whose new key was stored after its last answer is %s", got)
	}

	h = member("web-2", "203.0.113.2:51820")
	for _, tt := range []struct {
		change func()
		want   string
	}{
		{func() {}, "open"},
		{func() { h.Held.Port = RulePart }, "open"},
		{func() { h.Held.Port = RuleMissing }, "other"},
		{func() { h.PortOpen = PortNo }, "closed"},
		{func() { h.Firewall.Active = false }, "off"},
		{func() { h.NoFirewall = true }, "unmanaged"},
		{func() { h.Endpoint = netip.AddrPort{} }, "none"},
	} {
		tt.change()
		if got := h.PortState(); got != tt.want {
			t.Errorf("the port of %+v is %s, want %s", h, got, tt.want)
		}
	}
	for want, change := range map[string]func(*Host){
		"unknown":   func(h *Host) { h.PortOpen = PortUnknown },
		"unmanaged": func(h *Host) { h.Firewall = FirewallState{} },
	} {
		h := member("web-2", "203.0.113.2:51820")
		change(&h)
		if got := h.PortState(); got != want {
			t.Errorf("the port of %+v is %s, want %s", h, got, want)
		}
	}
	if got := (Host{Endpoint: h.Endpoint}).PortState(); got != "none" {
		t.Errorf("the port of a host without an address is %s", got)
	}
	if got := (Host{Endpoint: netip.MustParseAddrPort("203.0.113.2:51820")}).PortState(); got != "unknown" {
		t.Errorf("the port of a host that never answered is %s", got)
	}
}

func TestPairState(t *testing.T) {
	// The rows from the last to the first, as in TestMemberState.
	a, b := member("web-1", "203.0.113.1:51820"), member("web-2", "203.0.113.2:51820")
	heard := Peer{Heard: ago(40 * time.Second)}
	a.Peers["web-2"], b.Peers["web-1"] = heard, heard
	const nothing = "Nothing from web-1 arrives at web-2"
	for _, tt := range []struct {
		change func()
		want   Verdict
	}{
		{func() {}, Verdict{"down", "web-1 hears web-2, but its answers do not arrive", "A firewall in front of web-2 may hold them back."}},
		{func() { b.Peers["web-1"] = Peer{Heard: ago(4 * time.Minute)} }, Verdict{"down", nothing,
			"A firewall in front of web-2, such as its provider's, may block 51820/udp, its address may be wrong, or the clock of web-1 went back."}},
		{func() { b.Endpoint = netip.MustParseAddrPort("198.51.100.4:51820") },
			Verdict{"down", nothing, "198.51.100.4 belongs to its router or provider, which must pass 51820/udp on."}},
		{func() { b.NoFirewall = true }, Verdict{"down", nothing, "Darkpanel cannot see whether web-2 lets 51820/udp in."}},
		{func() { a.Endpoint, b.Endpoint = netip.AddrPort{}, netip.MustParseAddrPort("10.0.0.5:51820") },
			Verdict{"down", "10.0.0.5 is a private address of web-2", "web-1 is not in that network. Choose an address of web-2 that web-1 can reach."}},
		{func() { b.PortOpen = PortNo }, Verdict{"down", "The firewall of web-2 does not let 51820/udp in", "Put the rule back, or allow the port yourself."}},
		{func() { a.Families = []string{"ipv6"} }, Verdict{"down", "web-1 has no IPv4, and web-2 is reached at an IPv4 address", ""}},
		{func() { a.PushedAt = ago(20 * time.Second) }, Verdict{State: "connecting"}},
		{func() { b.Endpoint = netip.AddrPort{} }, Verdict{"impossible", "Neither host has an address the other can reach",
			"Give one of them an address, or use Tailscale, which can relay."}},
		{func() { b.PushError = "no" }, Verdict{"waiting", "web-2 has not taken the last change yet", ""}},
		{func() { a.Key = "another" }, Verdict{"waiting", "web-1 uses a key the others do not know", ""}},
		{func() { b.ReadAt, b.Silent = ago(4*time.Minute), "no" }, Verdict{"unknown", "web-2 does not answer", ""}},
		{func() { b.Module = MemberOff }, Verdict{"unknown", "WireGuard is turned off on web-2", ""}},
		{func() { b.Module = MemberOld }, Verdict{"unknown", "The agent of web-2 is too old", ""}},
		{func() { b.Online = false }, Verdict{"unknown", "web-2 is offline", ""}},
		{func() { b.Revoked = true }, Verdict{"unknown", "web-2 is revoked", ""}},
		{func() { a.Peers["web-2"] = Peer{Handshake: ago(3 * time.Minute)} }, Verdict{State: "connected"}},
	} {
		tt.change()
		if got := PairState(a, b, noon); got != tt.want {
			t.Errorf("%+v, want %+v", got, tt.want)
		}
		if got := PairState(b, a, noon); got.State != tt.want.State {
			t.Errorf("seen from the other end it is %s, want %s", got.State, tt.want.State)
		}
	}
	b.KeySince = ago(time.Minute)
	if got := PairState(a, b, noon); got.State == PairConnected {
		t.Error("a session with a key that was replaced counts as a connection")
	}

	// Two private addresses count as one when they are in one network.
	a, b = member("home-1", "192.168.1.5:51820"), member("home-2", "192.168.1.6:51820")
	far := member("web-3", "10.0.0.5:51820")
	if got := PairState(a, b, noon); got.Why != "Nothing from home-2 arrives at home-1" || Apart(a, b) || !Apart(a, far) {
		t.Errorf("%+v; apart: %v and %v", got, Apart(a, b), Apart(a, far))
	}

	// home-2 loses its power right after a session began. home-1 goes on
	// answering once a minute.
	b.Online, b.LastSeen, b.ReadAt = false, noon, noon
	b.Peers["home-1"] = Peer{Handshake: ago(time.Second)}
	for after := time.Duration(0); after <= 4*time.Minute; after += 10 * time.Second {
		now := noon.Add(after)
		a.ReadAt = now.Truncate(time.Minute)
		a.Peers["home-2"] = Peer{Handshake: ago(time.Second)}
		if got := PairState(a, b, now); got.State != PairConnected && got != (Verdict{State: PairUnknown, Why: "home-2 is offline"}) ||
			after == 4*time.Minute && got.State != PairUnknown {
			t.Errorf("%s after home-2 went off: %+v", after, got)
		}
	}
}

func TestDeviceState(t *testing.T) {
	h := member("web-1", "203.0.113.1:51820")
	d := Attached{PublicKey: "phone", Created: ago(50 * time.Hour)}
	for _, tt := range []struct {
		change func()
		want   Verdict
	}{
		{func() {}, Verdict{"never", "Never connected", "Nothing from it has arrived at web-1."}},
		{func() { h.Endpoint = netip.MustParseAddrPort("198.51.100.4:51820") },
			Verdict{"never", "Never connected", "198.51.100.4 belongs to its router or provider, which must pass 51820/udp on."}},
		{func() { h.Endpoint = netip.MustParseAddrPort("10.0.0.5:51820") },
			Verdict{"never", "Never connected", "It reaches 10.0.0.5 only in the same network."}},
		{func() { d.SeenAt = ago(3*time.Hour + 50*time.Minute) }, Verdict{"seen", "Last seen 3 h ago", ""}},
		{func() { h.PortOpen = PortNo }, Verdict{"blocked", "The firewall of web-1 does not let 51820/udp in", "Put the rule back, or allow the port yourself."}},
		{func() { h.Behind = true }, Verdict{"blocked", "web-1 has not taken the last change yet", ""}},
		{func() { h.Online = false }, Verdict{"blocked", "web-1 is offline", ""}},
		{func() { h.EndpointSince = ago(time.Hour) }, Verdict{"old-address", "Needs the new address of web-1", ""}},
		{func() { h.Endpoint = netip.AddrPort{} }, Verdict{"old-address", "web-1 has no address a device can reach", ""}},
		{func() { h.KeySince = ago(2 * time.Hour) }, Verdict{"old-key", "Needs the new key of web-1", ""}},
		{func() { h.Peers["phone"] = Peer{Handshake: ago(time.Minute)} }, Verdict{"connected", "Connected", ""}},
		{func() { d.Removed = true }, Verdict{"removed", "Removed; web-1 still lets it in", "web-1 is offline"}},
	} {
		tt.change()
		if got := DeviceState(h, d, noon); got != tt.want {
			t.Errorf("%+v, want %+v", got, tt.want)
		}
	}
	firewall := member("web-1", "203.0.113.1:51820")
	firewall.RulesError = "no"
	firewall.KeySince, firewall.EndpointSince = ago(2*time.Hour), ago(2*time.Hour)
	if got := DeviceState(firewall, Attached{Created: ago(50 * time.Hour), SeenAt: ago(time.Hour)}, noon); got.State != DeviceSeen {
		t.Errorf("seen since key and address are new, on a host whose firewall refused a rule: %+v", got)
	}

	at := func(host, state, why string, seen time.Duration) DeviceMember {
		return DeviceMember{Host: host, State: state, Why: why, SeenAt: orNil(ago(seen))}
	}
	for _, tt := range []struct {
		hosts         []DeviceMember
		state, detail string
	}{
		{[]DeviceMember{at("web-1", "blocked", "web-1 is offline", 0), at("web-2", "connected", "Connected", 0)}, "connected", "web-1 is offline"},
		{[]DeviceMember{at("web-1", "blocked", "web-1 is offline", 0), at("web-2", "old-key", "Needs the new key of web-2", 0), at("web-3", "never", "Never connected", 0)},
			"old-key", "Needs the new key of web-2; web-1 is offline"},
		{[]DeviceMember{at("web-1", "never", "Never connected", 0), at("web-2", "seen", "Last seen 5 h ago", 5*time.Hour), at("web-3", "seen", "Last seen 1 h ago", time.Hour)},
			"seen", "Last seen 1 h ago"},
		{[]DeviceMember{at("web-1", "removed", "", 0), at("web-2", "removed", "", 0)}, "removed", "Removed; web-1 and web-2 still let it in"},
		{nil, "removed", "Removed"},
	} {
		if state, detail := DeviceSummary(tt.hosts); state != tt.state || detail != tt.detail {
			t.Errorf("%+v gives %s, %q; want %s, %q", tt.hosts, state, detail, tt.state, tt.detail)
		}
	}
}

func TestNetworkState(t *testing.T) {
	a, b := member("web-1", "203.0.113.1:51820"), member("web-2", "203.0.113.2:51820")
	home1, home2 := member("home-1", ""), member("home-2", "")
	link := func(p, q Host) { p.Peers[q.PublicKey] = Peer{Handshake: ago(time.Minute), Heard: ago(time.Minute)} }
	link(a, b)
	link(a, home1)
	link(a, home2)
	link(b, home1)
	link(b, home2)
	alone := func(devices ...string) Summary { return NetworkState([]Host{a}, devices, noon) }
	all := func() Summary { return NetworkState([]Host{a, b, home1, home2}, nil, noon) }
	for _, tt := range []struct {
		change func()
		judge  func() Summary
		want   Summary
	}{
		{func() {}, func() Summary { return NetworkState([]Host{a, b}, nil, noon) }, Summary{"ok", "", 1, 1}},
		{func() {}, all, Summary{"ok", "home-1 and home-2 cannot reach each other", 5, 5}},
		{func() {}, func() Summary { return alone() }, Summary{State: "ok", Detail: "No other host yet"}},
		{func() {}, func() Summary { return alone(DeviceNever, DeviceConnected, DeviceRemoved) }, Summary{State: "ok", Detail: "2 devices, 1 connected"}},
		{func() { home2.Online = false; home2.ReadAt = ago(time.Hour) }, all, Summary{"waiting", "home-2 is offline", 5, 6}},
		{func() { home1.Revoked = true }, all, Summary{"waiting", "home-1 is revoked, and 1 more host is not there", 5, 6}},
		{func() { b.Behind = true }, all, Summary{"working", "1 of 4 hosts ready", 5, 6}},
		{func() { delete(a.Peers, "web-2"); b.Behind = false }, all, Summary{"attention", "web-1 and web-2 are not connected", 4, 6}},
		{func() { b.RulesError, b.Endpoint = "no", netip.AddrPort{}; b.Rules = []string{KindHosts} }, all,
			Summary{"attention", "The firewall of web-2 keeps the rule for 51820/udp", 4, 6}},
		{func() {
			b.Rules, b.Held.Hosts, b.Held.Port, b.Placed = []string{KindHosts}, RuleMissing, RuleMissing, nil
		}, all,
			Summary{"attention", "The firewall of web-2 refused the rule that lets hosts in", 4, 6}},
		{func() { b.PushError = "no" }, all, Summary{"attention", "web-2 refused the change", 4, 6}},
		{func() { a.Key = "another" }, all, Summary{"attention", "web-1 uses another key", 4, 6}},
	} {
		tt.change()
		if got := tt.judge(); got != tt.want {
			t.Errorf("%+v, want %+v", got, tt.want)
		}
	}

	h := member("web-2", "")
	for _, tt := range []struct {
		change        func()
		state, detail string
	}{
		{func() { h.Joined, h.ReadAt = time.Time{}, time.Time{} }, "working", "Being removed"},
		{func() { h.PushError = "no" }, "refused", "no"},
		{func() { h.Silent = "no" }, "silent", "When web-2 answers again"},
		{func() { h.Module = MemberOff }, "off", "Turned off on this host"},
		{func() { h.Module = MemberOld }, "old", "Update its agent"},
		{func() { h.Online = false }, "offline", "When web-2 is back"},
		{func() { h.Revoked = true }, "revoked", "Revoked: it keeps the interface until Darkpanel is uninstalled there"},
	} {
		tt.change()
		if state, detail := RemovalState(h); state != tt.state || detail != tt.detail {
			t.Errorf("a removal is %s, %q; want %s, %q", state, detail, tt.state, tt.detail)
		}
	}
}

// A session that begins as soon as the hosts have their keys is told from one
// with their former keys, although the times are whole seconds and the host is
// asked some moments before it answers.
func TestConnectedFromTheStart(t *testing.T) {
	for name, tt := range map[string]struct {
		began time.Duration // before noon
		want  string
	}{
		"in the second in which the keys were stored":  {30 * time.Second, PairConnected},
		"answered three seconds after it was asked":    {34 * time.Second, PairConnected},
		"with the former keys, half a minute before":   {time.Minute, PairDown},
		"with the former keys, at the last keep-alive": {55 * time.Second, PairDown},
	} {
		a, b := member("web-1", "203.0.113.1:51820"), member("web-2", "203.0.113.2:51820")
		a.KeySince, b.KeySince = ago(30*time.Second), ago(30*time.Second)
		a.PushedAt, b.PushedAt = ago(30*time.Second), ago(30*time.Second)
		a.ReadAt, b.ReadAt = ago(20*time.Second), ago(20*time.Second)
		a.Peers["web-2"], b.Peers["web-1"] = Peer{Handshake: ago(tt.began), Heard: ago(20 * time.Second)}, Peer{Handshake: ago(tt.began), Heard: ago(20 * time.Second)}
		if got := PairState(a, b, noon); got.State != tt.want {
			t.Errorf("%s: %+v, want %s", name, got, tt.want)
		}
	}
}
