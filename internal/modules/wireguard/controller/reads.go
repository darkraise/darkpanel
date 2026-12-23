package controller

import (
	"cmp"
	"context"
	"net/netip"
	"slices"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
)

type networkList struct{}

func (networkList) Read(ctx context.Context, env core.Env, _ mesh.NoInput) (mesh.NetworkList, error) {
	f, err := read(ctx, env.DB.Read(), everything)
	if err != nil {
		return mesh.NetworkList{}, err
	}
	out := mesh.NetworkList{Networks: []mesh.Network{}, Removals: []mesh.Removal{}, AsOf: answered(f.networks...)}
	for _, n := range f.networks {
		out.Networks = append(out.Networks, n.summary(env.Clock.Now()))
	}
	for _, r := range f.removals {
		out.Removals = append(out.Removals, r.show())
	}
	return out, nil
}

type networkGet struct{}

func (networkGet) Read(ctx context.Context, env core.Env, in mesh.NetworkGetInput) (mesh.NetworkDetails, error) {
	_, n, err := find(ctx, env.DB.Read(), in.Network)
	if err != nil {
		return mesh.NetworkDetails{}, err
	}
	now, views := env.Clock.Now(), n.views()
	out := mesh.NetworkDetails{Network: n.summary(now), Members: []mesh.Member{}, Devices: []mesh.Device{}, AsOf: answered(n)}
	for i := range n.members {
		out.Members = append(out.Members, n.showMember(i, views, now))
	}
	for _, d := range n.devices {
		out.Devices = append(out.Devices, n.showDevice(d, views, now))
	}
	return out, nil
}

// answered is when a host of networks last answered, nil before the first time.
func answered(networks ...*network) *time.Time {
	var last time.Time
	for _, n := range networks {
		for _, m := range n.members {
			last = later(last, m.observedAt)
		}
	}
	return orNil(last)
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func orNil(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// summary is n in a list.
func (n *network) summary(now time.Time) mesh.Network {
	views := n.views()
	var states []string
	for _, d := range n.devices {
		if !d.removed() {
			states = append(states, n.showDevice(d, views, now).State)
		}
	}
	s := mesh.NetworkState(views, states, now)
	return mesh.Network{Name: n.name, Range: n.addresses.String(), Port: int(n.port), MTU: n.mtu, HostsOpen: n.hostsOpen, DevicesOpen: n.devicesOpen,
		Hosts: len(n.members), Devices: len(states), Connected: s.Connected, Pairs: s.Pairs, State: s.State, StateDetail: s.Detail, CreatedAt: n.createdAt}
}

// show is m with its connections.
func (n *network) show(m *member, now time.Time) mesh.Member {
	return n.showMember(slices.Index(n.members, m), n.views(), now)
}

// showMember is the host i of n, whose hosts are views.
func (n *network) showMember(i int, views []mesh.Host, now time.Time) mesh.Member {
	m, h := n.members[i], views[i]
	s := mesh.MemberState(h, now)
	out := mesh.Member{HostID: m.id, Host: m.name, Address: m.address.String(), Port: int(m.port), Endpoint: addressText(m.endpoint), EndpointKind: m.endpointKind(),
		PublicKey: m.publicKey, State: s.State, Since: s.Since, Detail: s.Detail, RetryAt: s.RetryAt, Firewall: h.FirewallMode(), PortState: h.PortState(),
		PortRule: h.RuleState(mesh.KindPort), HostsRule: h.RuleState(mesh.KindHosts), DevicesRule: h.RuleState(mesh.KindDevices), Docker: m.observed.Docker,
		ControllerPath: m.throughHere(), SuggestEndpoint: n.suggestEndpoint(m, views, now), ReadAt: orNil(m.observedAt), Peers: []mesh.Connection{}}
	if path := m.observed.status().PathMTU; path > 0 && mesh.TunnelMTU(path) < n.mtu {
		out.SuggestMTU = mesh.TunnelMTU(path)
	}
	add := func(host, device, key string, v mesh.Verdict) {
		p := m.observed.peer(key)
		out.Peers = append(out.Peers, mesh.Connection{Host: host, Device: device, State: v.State, Why: v.Why, Hint: v.Hint, Endpoint: addressText(p.Endpoint),
			HandshakeAt: orNil(fromUnix(p.Handshake)), RX: p.RX, TX: p.TX})
	}
	for k, o := range n.members {
		if k != i {
			add(o.name, "", o.publicKey, mesh.PairState(h, views[k], now))
		}
	}
	for _, d := range n.devices {
		if at, ok := d.at(m); ok {
			add("", d.name, d.publicKey, mesh.DeviceState(h, at, now))
		}
	}
	return out
}

// endpointKind is the kind of the address of m, as far as m has said what
// addresses it has itself.
func (m *member) endpointKind() string {
	kind := mesh.EndpointKind(m.endpoint.Addr(), m.observed.Addresses)
	if kind == mesh.EndpointSeen && len(m.observed.Addresses) == 0 {
		return ""
	}
	return kind
}

// suggestEndpoint is where the others reach m when none of them reaches it at
// its address. A router that translates picks another port each time, to which
// nobody else gets through, so the port has to be the host's own.
func (n *network) suggestEndpoint(m *member, views []mesh.Host, now time.Time) string {
	if !m.endpoint.IsValid() || m.publicKey == "" {
		return ""
	}
	seen := map[netip.AddrPort]int{}
	var places []netip.AddrPort
	for i, o := range n.members {
		at := o.observed.peer(m.publicKey).Endpoint
		if o.id == m.id || !at.IsValid() || !views[i].Connected(m.publicKey, m.keySince, now) {
			continue
		}
		if at == m.endpoint {
			return ""
		}
		if at.Port() == m.port && n.holder(at, m.id) == "" {
			if seen[at]++; seen[at] == 1 {
				places = append(places, at)
			}
		}
	}
	if len(places) == 0 {
		return ""
	}
	return slices.MaxFunc(places, func(a, b netip.AddrPort) int { return cmp.Compare(seen[a], seen[b]) }).String()
}

// letsIn reports whether m may have d as a peer: by its last answer, or because
// it was told since and nobody knows whether it took that.
func (m *member) letsIn(d *device) bool {
	unsure := m.tried != m.confirmed && !m.pushedAt.Before(m.observedAt) && !m.pushedAt.Before(d.createdAt)
	return m.observed.peer(d.publicKey).PublicKey != "" || unsure
}

// at is d as it is attached to m. One that was removed is only where a host may
// still let it in; one that is revoked is not waited for.
func (d *device) at(m *member) (mesh.Attached, bool) {
	seen, ok := d.hosts[m.id]
	if d.removed() && (m.revoked() || !m.letsIn(d)) {
		ok = false
	}
	return mesh.Attached{PublicKey: d.publicKey, Created: d.createdAt, Removed: d.removed(), SeenAt: later(seen, fromUnix(m.observed.peer(d.publicKey).Handshake))}, ok
}

// showDevice is d with its state at each of its hosts.
func (n *network) showDevice(d *device, views []mesh.Host, now time.Time) mesh.Device {
	out := mesh.Device{Name: d.name, Address: d.address.String(), PublicKey: d.publicKey, CreatedAt: d.createdAt, Hosts: []mesh.DeviceMember{}}
	var seen time.Time
	for i, m := range n.members {
		at, ok := d.at(m)
		if !ok {
			continue
		}
		v, p := mesh.DeviceState(views[i], at, now), m.observed.peer(d.publicKey)
		out.Hosts = append(out.Hosts, mesh.DeviceMember{HostID: m.id, Host: m.name, State: v.State, Why: v.Why, Hint: v.Hint, SeenAt: orNil(at.SeenAt), RX: p.RX, TX: p.TX})
		seen = later(seen, at.SeenAt)
	}
	out.State, out.Detail = mesh.DeviceSummary(out.Hosts)
	out.SeenAt = orNil(seen)
	return out
}

func (r removal) show() mesh.Removal {
	out := mesh.Removal{Network: r.network, Name: r.name, HostID: r.id, Host: r.host.name}
	out.State, out.Detail = mesh.RemovalState(mesh.Host{Name: r.host.name, Revoked: r.revoked(), Online: r.online, Module: r.needs(), Silent: r.silent(), PushError: r.failure.Detail})
	if out.State == mesh.MemberRefused {
		out.RetryAt = orNil(r.failure.RetryAt)
	}
	return out
}
