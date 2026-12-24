package wireguard

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/firewall"
	"github.com/darkraise/darkpanel/internal/modules/firewall/model"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
	"github.com/darkraise/darkpanel/internal/platform/wg"
)

type hostStatus struct{ h host }

// Read says how this host holds its networks. The controller asks every host
// once a minute, so one that has nothing to do with WireGuard answers without
// asking Docker or reading its addresses. A host that does not answer is told
// nothing any more, not even to let go of somebody, so an interface or a peer
// that cannot be read keeps nothing else back.
func (s hostStatus) Read(ctx context.Context, env core.Env, _ mesh.NoInput) (mesh.HostStatus, error) {
	h, fail := s.h, func(err error) (mesh.HostStatus, error) { return mesh.HostStatus{}, err }
	records, err := h.records(env)
	if err != nil {
		return fail(err)
	}
	wireguards, err := h.list()
	if err != nil {
		return fail(err)
	}
	out := mesh.HostStatus{Addresses: []mesh.HostAddress{}, Families: []string{}, Docker: mesh.DockerAbsent,
		Networks: []mesh.NetworkStatus{}, StrayRules: []mesh.StrayRule{}, Unmanaged: []mesh.Unmanaged{}}
	var held firewall.Held
	out.Firewall, held = h.firewall(env, records)
	for _, r := range held.Strays {
		if strings.HasPrefix(r.Comment, mesh.RuleLabel("")) {
			out.StrayRules = append(out.StrayRules, mesh.StrayRule{ID: r.ID, Label: r.Comment})
		}
	}
	if len(records) == 0 && len(wireguards) == 0 {
		if h.has(dockerapi.DefaultSocket) {
			out.Docker = mesh.DockerPresent
		}
		return out, nil
	}

	var networks listed
	out.Docker, networks = h.dockerNetworks(ctx, env)
	if out.Addresses, out.Families, err = h.places(wireguards, networks); err != nil {
		return fail(err)
	}
	interfaces, err := h.interfaces()
	if err != nil {
		return fail(fmt.Errorf("wireguard: read the interfaces: %w", err))
	}
	for _, r := range records {
		n, err := h.network(ctx, env, r, held, interfaces, out.Families)
		if err != nil {
			return fail(err)
		}
		out.Networks = append(out.Networks, n)
	}
	for _, name := range wireguards {
		if slices.ContainsFunc(records, func(r record) bool { return mesh.Interface(r.Name) == name }) {
			continue
		}
		d, err := h.read(name)
		switch {
		case err == nil:
			out.Unmanaged = append(out.Unmanaged, mesh.Unmanaged{Interface: name, Port: d.Port, Peers: len(d.Peers)})
		case !errors.Is(err, wg.ErrNotFound):
			env.Log.Warn("wireguard: an interface cannot be read", "interface", name, "error", err)
		}
	}
	return out, nil
}

// firewall reads how UFW holds the rules of the networks of records. A UFW that
// cannot be read is none that rules can be added to, and holds nothing else up.
func (h host) firewall(env core.Env, records []record) (mesh.FirewallState, firewall.Held) {
	var rules []model.Rule
	for _, r := range records {
		for _, kind := range mesh.Kinds {
			rules = append(rules, mesh.Rule(kind, r.Network, r.Name, r.Address, r.Port))
		}
	}
	held, err := h.held(rules, mesh.RulePrefix)
	if err != nil {
		env.Log.Warn("wireguard: read the firewall's rules", "error", err)
		held = firewall.Held{}
	}
	return mesh.FirewallState{Installed: held.Installed, Active: held.Active}, held
}

// network compares the record r with what the host has of it.
func (h host) network(ctx context.Context, env core.Env, r record, held firewall.Held, interfaces []netstat.Interface, families []string) (mesh.NetworkStatus, error) {
	rule := func(kind string) string {
		switch held.Rules[mesh.RuleID(r.Network, kind)] {
		case firewall.RuleHeld:
			return mesh.RuleHeld
		case firewall.RuleOther:
			return mesh.RuleOther
		case firewall.RulePart:
			return mesh.RulePart
		case firewall.RuleChanged:
			return mesh.RuleChanged
		}
		return mesh.RuleMissing
	}
	s := mesh.NetworkStatus{Network: r.Network, Name: r.Name, Foreign: r.Host != env.HostID, Revision: r.Revision, PublicKey: r.PublicKey,
		Address: r.Address, Port: r.Port, MTU: r.MTU, State: mesh.InterfaceMissing, Peers: []mesh.PeerStatus{},
		Rules: mesh.RuleStates{Port: rule(mesh.KindPort), Hosts: rule(mesh.KindHosts), Devices: rule(mesh.KindDevices)}}
	now := h.now()
	d, err := h.read(mesh.Interface(r.Name))
	switch {
	case errors.Is(err, wg.ErrForeign):
		s.State, s.Difference = mesh.InterfaceDifferent, "the interface of this name is not a WireGuard one"
	case err == nil:
		s.State, s.Difference = mesh.InterfaceUp, differs(env, r, d)
		if s.Difference != "" {
			s.State = mesh.InterfaceDifferent
		}
		if d.PublicKey != (wg.Key{}) {
			s.PublicKey = d.PublicKey.Text() // the one that the others see, also when a change ended before the kernel had the new one
		}
	case !errors.Is(err, wg.ErrNotFound):
		env.Log.Warn("wireguard: an interface cannot be read", "interface", mesh.Interface(r.Name), "error", err)
		s.State, s.Difference = mesh.InterfaceDifferent, "it cannot be read"
		// Without them the controller would take a removed device for gone.
		for _, p := range r.Peers {
			s.Peers = append(s.Peers, mesh.PeerStatus{PublicKey: p.PublicKey})
		}
	}
	for _, p := range d.Peers {
		peer := mesh.PeerStatus{PublicKey: p.PublicKey.Text(), Endpoint: p.Endpoint, RX: p.RX, TX: p.TX}
		if !p.Handshake.IsZero() {
			// A session in the future began before somebody set the clock back.
			age := int64(now.Sub(p.Handshake).Abs() / time.Second)
			peer.HandshakeAge = &age
		}
		s.Peers = append(s.Peers, peer)
	}
	u, err := h.unit(ctx, env, r.Name)
	if err != nil {
		return s, err
	}
	s.BootUnit, s.HasUnit, s.PathMTU = u.placed(r.Name), u.text != "", h.pathMTU(env, r, interfaces)
	s.PortOpen = h.portOpen(ctx, env, r, d, held, families)
	return s, nil
}

// differs says in what d is not as r has it, or nothing.
func differs(env core.Env, r record, d wg.Device) string {
	c, err := r.config(env.Sealer)
	if err != nil {
		return "the private key in its record cannot be opened"
	}
	return wg.Difference(c, d)
}

// pathMTU is the smallest MTU of the interfaces through which this host sends
// to the addresses of the peers of r, 0 when it is known of none.
func (h host) pathMTU(env core.Env, r record, interfaces []netstat.Interface) int {
	mtu := 0
	for _, p := range r.Peers {
		if !p.Endpoint.IsValid() {
			continue
		}
		rt, err := h.route(netstat.RouteQuery{Dst: p.Endpoint.Addr()})
		if err != nil {
			if !nowhere(err) {
				env.Log.Warn("wireguard: find the way to a peer", "network", r.Name, "peer", p.Name, "error", err)
			}
			continue
		}
		for _, i := range interfaces {
			if i.Name == rt.OutIface && !i.Loopback && (mtu == 0 || i.MTU < mtu) {
				mtu = i.MTU
			}
		}
	}
	return mtu
}

// mostAsked is about how many addresses the loaded rules are asked, since each
// question reads all of them anew.
const mostAsked = 3

// portOpen says whether the firewall lets the peers of r in to its port. When
// the network's own rule is in place it does, unless the loaded rules keep a
// peer out that is silent.
func (h host) portOpen(ctx context.Context, env core.Env, r record, d wg.Device, held firewall.Held, families []string) string {
	if !held.Installed || !held.Active {
		return mesh.PortUnknown
	}
	now, sure := h.now(), held.Rules[mesh.RuleID(r.Network, mesh.KindPort)] == firewall.RuleHeld
	ask := !sure
	var from []netip.Addr
	for _, p := range r.Peers {
		if sure && slices.ContainsFunc(d.Peers, func(o wg.Peer) bool { return o.PublicKey.Text() == p.PublicKey && !o.Silent(now) }) {
			continue
		}
		ask = true
		if a := p.Endpoint.Addr(); a.IsValid() && !slices.Contains(from, a) {
			from = append(from, a)
		}
	}
	if !ask {
		return mesh.PortYes
	}
	if len(from) == 0 { // they come from anywhere
		from = []netip.Addr{netip.IPv4Unspecified()}
		if !slices.Contains(families, "ipv4") {
			from[0] = netip.IPv6Unspecified()
		}
	}
	known := true
	for _, a := range from[:min(len(from), mostAsked)] {
		switch open, err := h.admits(ctx, env, "udp", a, r.Port); {
		case err != nil:
			known = false
		case !open:
			return mesh.PortNo
		}
	}
	if !sure && !known {
		return mesh.PortUnknown
	}
	return mesh.PortYes
}
