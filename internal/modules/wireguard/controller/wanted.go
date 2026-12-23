package controller

import (
	"net/netip"
	"slices"
	"time"

	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/firewall"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
)

// usableKey reports whether the others may have m as a peer: it has a key, and
// not one that it has to replace. A host can be enrolled again at any moment of
// a pass, so this does not wait until somebody has noted that its key goes.
func (m *member) usableKey() bool {
	return m.publicKey != "" && m.publicKey != m.renewFrom && !m.outdated()
}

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

// task is what the host of a member has to be told, by its last answer.
type task struct {
	want   mesh.InterfaceApplyInput  // its whole part in the network
	kinds  []string                  // of the firewall rules that go with it
	iface  bool                      // its interface is not as wanted
	newKey bool                      // it has no key that it may use, so its change makes one
	rules  *firewall.RulesApplyInput // nil when it has the rules as wanted, or no firewall
}

func (n *network) task(m *member) task {
	var t task
	t.want, t.kinds = n.wanted(m)
	s := m.observed.status()
	t.newKey = s.Foreign || s.PublicKey == "" || s.PublicKey == m.renewFrom
	t.iface = t.newKey || s.Revision != t.want.Revision || s.State != mesh.InterfaceUp || !s.BootUnit
	t.rules = n.ruleChange(m, t.kinds)
	return t
}

// due reports whether m is behind. Rules that its firewall cannot take do not
// count.
func (t task) due(m *member) bool { return t.iface || t.rules != nil && !m.unmanaged() }

// tooMany reports whether m has a peer that it must not have.
func (t task) tooMany(m *member) bool {
	return slices.ContainsFunc(m.observed.Peers, func(p observedPeer) bool { return !t.keeps(p.PublicKey) })
}

func (t task) keeps(key string) bool {
	return slices.ContainsFunc(t.want.Peers, func(p mesh.InterfacePeer) bool { return p.PublicKey == key })
}

// held is how m holds the rules of n. A host without a record of n has what it
// once got for n among the rules that belong to no network.
func (n *network) held(m *member) mesh.RuleStates {
	if m.observed.Status != nil {
		return m.observed.Status.Rules
	}
	of := func(kind string) string {
		if slices.Contains(m.observed.Strays, mesh.RuleID(n.id, kind)) {
			return mesh.RuleHeld
		}
		return mesh.RuleMissing
	}
	return mesh.RuleStates{Port: of(mesh.KindPort), Hosts: of(mesh.KindHosts), Devices: of(mesh.KindDevices)}
}

// ruleChange is what has to change of the firewall rules of m, whose kinds are
// to be kinds; nil for nothing.
func (n *network) ruleChange(m *member, kinds []string) *firewall.RulesApplyInput {
	if m.noFirewall || !m.observed.Firewall.Installed {
		return nil
	}
	in, h := firewall.RulesApplyInput{Label: mesh.RuleLabel(n.name), KeepManual: true}, mesh.Host{Rules: kinds, Placed: m.rulesPlaced, Held: n.held(m), Firewall: m.observed.Firewall}
	for _, kind := range h.RulesToAdd() {
		in.Add = append(in.Add, mesh.Rule(kind, n.id, n.name, n.addresses, m.port))
	}
	due, strays := len(in.Add) > 0, slices.Clone(m.observed.Strays)
	for _, kind := range mesh.Kinds {
		id, there := mesh.RuleID(n.id, kind), h.Held.There(kind)
		// The firewall takes no other rule under an id that it has, so the one
		// that is wanted follows once the old one is gone.
		moved := kind == mesh.KindPort && there && m.observed.Status != nil && m.observed.Status.Port != m.port
		if !slices.Contains(kinds, kind) || moved || h.Outdated(kind) {
			in.Delete, due = append(in.Delete, id), due || there
		}
		strays = slices.DeleteFunc(strays, func(s string) bool { return s == id })
	}
	if len(strays) > 0 {
		in.Delete, due = append(in.Delete, strays...), true
	}
	if !due {
		return nil
	}
	return &in
}

// noFirewall reports whether f says that there is no firewall Darkpanel can
// change, which is no failure of the network.
func (f failure) noFirewall() bool {
	return f.Code == errcode.FirewallUnsupportedConfiguration || f.Code == errcode.ModuleUnavailable
}

// unmanaged reports whether Darkpanel cannot change the firewall of m.
func (m *member) unmanaged() bool { return m.noFirewall || m.rulesError.noFirewall() }

// view is m as the states of its network are told from.
func (n *network) view(m *member) mesh.Host {
	t, status := n.task(m), m.observed.status()
	h := mesh.Host{Name: m.name, Port: m.port, Endpoint: m.endpoint, EndpointSince: m.endpointSince, PublicKey: m.publicKey, KeySince: m.keySince,
		RetireKey: m.renewFrom, Rules: t.kinds, Placed: m.rulesPlaced, Joined: m.createdAt, PushedAt: m.pushedAt, PushError: m.pushError.Detail,
		RetryAt: m.pushError.RetryAt, Revoked: m.revoked(), Online: m.online, Silent: m.silent(), LastSeen: m.lastSeen, Agent: m.agent, Module: m.needs(),
		NoFirewall: m.unmanaged(),
		ReadAt:     m.observedAt, Key: status.PublicKey, Addresses: m.observed.Addresses, Families: m.observed.Families, Firewall: m.observed.Firewall,
		PortOpen: status.PortOpen, Held: n.held(m), Peers: map[string]mesh.Peer{}, Behind: t.due(m)}
	if t.newKey {
		h.RetryAt = later(h.RetryAt, m.keyError.RetryAt)
	}
	if !h.NoFirewall {
		h.RulesError, h.RulesRetryAt = m.rulesError.Detail, m.rulesError.RetryAt
	}
	for _, p := range m.observed.Peers {
		h.Peers[p.PublicKey] = mesh.Peer{Handshake: fromUnix(p.Handshake), Heard: fromUnix(p.Heard)}
	}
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
