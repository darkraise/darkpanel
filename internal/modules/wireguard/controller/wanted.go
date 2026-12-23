package controller

import (
	"net/netip"
	"slices"
	"time"

	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
)

// usableKey reports whether the others may have m as a peer: it has a key, and
// not one that it has to replace.
func (m *member) usableKey() bool { return m.publicKey != "" && m.publicKey != m.renewFrom }

// wanted is what m shall hold of n, and the kinds of firewall rules that go
// with it.
func (n *network) wanted(m *member) (mesh.InterfaceApplyInput, []string) {
	in := mesh.InterfaceApplyInput{Network: n.id, Name: n.name, Address: netip.PrefixFrom(m.address, n.addresses.Bits()), Port: m.port, MTU: n.mtu,
		RetireKey: m.renewFrom, Peers: []mesh.InterfacePeer{}}
	for _, o := range n.members {
		if o.id != m.id && !o.revoked() && o.usableKey() {
			in.Peers = append(in.Peers, mesh.InterfacePeer{Name: o.name, PublicKey: o.publicKey, Address: o.address, Endpoint: o.endpoint, Keepalive: mesh.Keepalive})
		}
	}
	devices := 0
	for _, d := range n.devices {
		if _, ok := d.hosts[m.id]; ok && !d.removed() {
			in.Peers = append(in.Peers, mesh.InterfacePeer{Name: d.name, PublicKey: d.publicKey, Address: d.address})
			devices++
		}
	}
	rules := mesh.WantedRules(m.endpoint, n.hostsOpen, n.devicesOpen, devices)
	in.Revision = mesh.Revision(in, rules)
	return in, rules
}

// unmanaged reports whether Darkpanel cannot change the firewall of m.
func (m *member) unmanaged() bool {
	return m.noFirewall || m.rulesError.Code == errcode.FirewallUnsupportedConfiguration || m.rulesError.Code == errcode.ModuleUnavailable
}

// view is m as the states of its network are told from.
func (n *network) view(m *member) mesh.Host {
	in, rules := n.wanted(m)
	status := m.observed.status()
	h := mesh.Host{Name: m.name, Port: m.port, Endpoint: m.endpoint, EndpointSince: m.endpointSince, PublicKey: m.publicKey, KeySince: m.keySince,
		RetireKey: m.renewFrom, Rules: rules, Placed: m.rulesPlaced, Joined: m.createdAt, PushedAt: m.pushedAt, PushError: m.pushError.Detail,
		RetryAt: m.retryAt, Revoked: m.revoked(), Online: m.online, LastSeen: m.lastSeen, Agent: m.agent, Module: m.module, NoFirewall: m.unmanaged(),
		ReadAt: m.observedAt, Key: status.PublicKey, Addresses: m.observed.Addresses, Families: m.observed.Families, Firewall: m.observed.Firewall,
		PortOpen: status.PortOpen, Held: status.Rules, Peers: map[string]mesh.Peer{}}
	if !h.NoFirewall {
		h.RulesError = m.rulesError.Detail
	}
	for _, p := range m.observed.Peers {
		h.Peers[p.PublicKey] = mesh.Peer{Handshake: fromUnix(p.Handshake), Heard: fromUnix(p.Heard)}
	}
	unwanted := slices.ContainsFunc(mesh.Kinds[:], func(kind string) bool {
		return !slices.Contains(rules, kind) && status.Rules.Of(kind) == mesh.RuleHeld
	})
	h.Behind = status.Foreign || status.Revision != in.Revision || status.State != mesh.InterfaceUp || !status.BootUnit ||
		!h.NoFirewall && (unwanted || len(m.observed.Strays) > 0 || len(h.RulesToAdd()) > 0)
	return h
}

func fromUnix(n int64) time.Time {
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(n, 0).UTC()
}

// views are all hosts of n, in the order of its members.
func (n *network) views() []mesh.Host {
	out := make([]mesh.Host, len(n.members))
	for i, m := range n.members {
		out[i] = n.view(m)
	}
	return out
}
