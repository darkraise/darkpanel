package controller

import (
	"context"
	"crypto/rand"
	"database/sql"
	"fmt"
	"net/netip"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
)

type networkCreate struct{}

// begin is the network that in asks for, as far as that needs no answer of a
// host.
func (networkCreate) begin(in mesh.NetworkCreateInput) func(context.Context, querier) (*addition, error) {
	return func(ctx context.Context, q querier) (*addition, error) {
		f, err := read(ctx, q, everything)
		if err != nil {
			return nil, err
		}
		if len(f.networks) >= mesh.MaxNetworks {
			return nil, errcode.New(errcode.WireGuardLimitReached, fmt.Sprintf("Darkpanel keeps at most %d networks", mesh.MaxNetworks))
		}
		var no refusals
		a := &addition{fleet: f, network: &network{name: in.Name, port: uint16(in.Port), mtu: in.MTU, //nolint:gosec // G115: the schema bounds the port
			hostsOpen: in.HostsOpen == nil || *in.HostsOpen, devicesOpen: in.DevicesOpen != nil && *in.DevicesOpen}}
		switch {
		case !mesh.ValidName(in.Name):
			no.add("/name", errcode.InvalidInput, mesh.WrongName)
		case f.network(in.Name) != nil:
			no.add("/name", errcode.WireGuardNameInUse, "there is a network %s already", in.Name)
		}
		if in.Range != "" {
			r, wrong := mesh.ParseRange(in.Range)
			if wrong != "" {
				no.add("/range", errcode.InvalidInput, "%s", wrong)
			}
			for _, n := range f.networks {
				if r.Overlaps(n.addresses) {
					no.add("/range", errcode.WireGuardRangeInUse, "%s overlaps the network %s", r, n.name)
				}
			}
			a.addresses = r
		}
		if in.Port == 0 {
			var ports []uint16
			for _, n := range f.networks {
				ports = append(ports, n.port)
			}
			a.port, _ = mesh.FreePort(mesh.DefaultPort, ports)
		}
		for i, h := range in.Hosts {
			path := fmt.Sprintf("/hosts/%d", i)
			a.join(&no, path, path+"/endpoint", h.HostID, h.Endpoint)
		}
		if err := no.err(); err != nil {
			return nil, err
		}
		return a, a.protect(ctx, in.Guarded)
	}
}

func (c networkCreate) Plan(ctx context.Context, env core.Env, in mesh.NetworkCreateInput) (core.PlanOutcome, error) {
	a, err := planAddition(ctx, env, c.begin(in))
	if err != nil {
		return core.PlanOutcome{}, err
	}
	return outcome(a.hash(), append([]core.DiffLine{
		line("+", "network %s: %s, MTU %d, port %d", a.name, a.addresses, a.mtu, a.port),
		line("+", "hosts may reach %s, devices %s", reach(a.hostsOpen, "each other"), reach(a.devicesOpen, "their hosts")),
	}, a.lines()...)), nil
}

func (c networkCreate) Apply(ctx context.Context, env core.Env, in mesh.NetworkCreateInput) (mesh.Network, error) {
	err := applyAddition(ctx, env, c.begin(in), func(ctx context.Context, tx *sql.Tx, a *addition) error {
		a.id = ulid.MustNew(ulid.Timestamp(a.now), rand.Reader).String()
		return exec(ctx, tx, "add the network", `INSERT INTO wireguard_networks (id, name, range, port, mtu, hosts_open, devices_open, last_host, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, a.id, a.name, a.addresses.String(), a.port, a.mtu, a.hostsOpen, a.devicesOpen, a.lastHost.String(), a.now.Unix(), a.now.Unix())
	})
	if err != nil {
		return mesh.Network{}, err
	}
	return shown(ctx, env, in.Name)
}

// Verify finds the network by its name. Its hosts can have been removed again
// from the fleet meanwhile.
func (networkCreate) Verify(ctx context.Context, env core.Env, in mesh.NetworkCreateInput, _ mesh.Network) error {
	_, _, err := find(ctx, env.DB.Read(), in.Name)
	return err
}

// shown is the network with that name as wireguard.network.list has it.
func shown(ctx context.Context, env core.Env, name string) (mesh.Network, error) {
	_, n, err := find(ctx, env.DB.Read(), name)
	if err != nil {
		return mesh.Network{}, err
	}
	return n.summary(env.Clock.Now()), nil
}

type networkUpdate struct{ undoNetwork }

// settings are what wireguard.network.update changes.
type settings struct {
	HostsOpen   bool `json:"hostsOpen"`
	DevicesOpen bool `json:"devicesOpen"`
	MTU         int  `json:"mtu"`
}

func (n *network) settings() settings { return settings{n.hostsOpen, n.devicesOpen, n.mtu} }

// after are the settings that in leaves n with.
func after(n *network, in mesh.NetworkUpdateInput) settings {
	s := n.settings()
	if in.HostsOpen != nil {
		s.HostsOpen = *in.HostsOpen
	}
	if in.DevicesOpen != nil {
		s.DevicesOpen = *in.DevicesOpen
	}
	if in.MTU != 0 {
		s.MTU = in.MTU
	}
	return s
}

// allowed refuses the settings s for n when they would cut an agent off: on the
// controller's host the rule for hosts may be all that lets it in.
func (s settings) allowed(n *network) error {
	if !n.hostsOpen || s.HostsOpen {
		return nil
	}
	return n.cutOff(n.dependents(""))
}

// locksOut is one of the addresses in n that somebody uses the panel from and
// that the settings s for n do not let in any more; not valid without one.
func (s settings) locksOut(n *network, clients []netip.Addr) netip.Addr {
	for _, c := range clients {
		if n.local() != nil && (n.hostsOpen && !s.HostsOpen && mesh.HostHalf(n.addresses).Contains(c) ||
			n.devicesOpen && !s.DevicesOpen && mesh.DeviceHalf(n.addresses).Contains(c)) {
			return c
		}
	}
	return netip.Addr{}
}

func (networkUpdate) Plan(ctx context.Context, env core.Env, in mesh.NetworkUpdateInput) (core.PlanOutcome, error) {
	_, n, err := find(ctx, env.DB.Read(), in.Network)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	was, is := n.settings(), after(n, in)
	if err := is.allowed(n); err != nil {
		return core.PlanOutcome{}, err
	}
	guard := panelGuard(ctx, in.Guarded, n, func(client netip.Addr) bool { return is.locksOut(n, []netip.Addr{client}).IsValid() })
	var lines []core.DiffLine
	var closes bool
	for _, s := range []struct {
		kind, who, of string
		was, is       bool
	}{{mesh.KindHosts, "hosts", "each other", was.HostsOpen, is.HostsOpen}, {mesh.KindDevices, "devices", "their hosts", was.DevicesOpen, is.DevicesOpen}} {
		if s.was == s.is {
			continue
		}
		lines = append(lines, line("-", "%s may reach %s", s.who, reach(s.was, s.of)), line("+", "%s may reach %s", s.who, reach(s.is, s.of)))
		with := n.members
		if s.kind == mesh.KindDevices {
			with = nil
			for _, m := range n.members {
				if devices, _ := n.devicesOf(m.id); len(devices) > 0 {
					with = append(with, m)
				}
			}
		}
		lines = append(lines, n.ruleLines(map[bool]string{true: "+", false: "-"}[s.is], s.kind, with)...)
		closes = closes || !s.is
	}
	if was.MTU != is.MTU {
		lines = append(lines, line("-", "MTU %d", was.MTU), line("+", "MTU %d", is.MTU))
	}
	if closes {
		lines = append(lines, line(" ", "connections that stand go on until they end"))
	}
	return outcome(fingerprint(n.id, was, is), lines, guard), nil
}

func (networkUpdate) Apply(ctx context.Context, env core.Env, in mesh.NetworkUpdateInput) (mesh.Network, error) {
	_, n, err := find(ctx, env.DB.Read(), in.Network)
	if err != nil {
		return mesh.Network{}, err
	}
	was, is := n.settings(), after(n, in)
	if was != is {
		err = record(ctx, env, networkKey+n.id, state(was), state(is), func(tx *sql.Tx) error {
			_, n, err := find(ctx, tx, in.Network)
			if err == nil {
				err = unchanged(ctx, tx, env, fingerprint(n.id, n.settings(), after(n, in)))
			}
			if err != nil {
				return core.Definite(err)
			}
			return is.write(ctx, tx, n.id, env.Clock.Now())
		})
	}
	if err != nil {
		return mesh.Network{}, err
	}
	return shown(ctx, env, in.Network)
}

func (s settings) write(ctx context.Context, tx *sql.Tx, id string, now time.Time) error {
	return exec(ctx, tx, "change the network", `UPDATE wireguard_networks SET hosts_open = ?, devices_open = ?, mtu = ?, updated_at = ? WHERE id = ?`,
		s.HostsOpen, s.DevicesOpen, s.MTU, now.Unix(), id)
}

func (networkUpdate) Verify(ctx context.Context, env core.Env, in mesh.NetworkUpdateInput, _ mesh.Network) error {
	_, n, err := find(ctx, env.DB.Read(), in.Network)
	if err == nil && after(n, in) != n.settings() {
		err = fmt.Errorf("wireguard: the network %s does not have the settings of the change", in.Network)
	}
	return err
}

type networkDelete struct{}

func (networkDelete) begin(ctx context.Context, q querier, in mesh.NetworkDeleteInput) (*network, string, error) {
	_, n, err := find(ctx, q, in.Network)
	if err != nil {
		return nil, "", err
	}
	hosts, devices := make([]string, len(n.members)), make([]string, len(n.devices))
	for i, m := range n.members {
		hosts[i] = m.id
	}
	for i, d := range n.devices {
		devices[i] = d.name
	}
	return n, fingerprint(n.id, hosts, devices), n.cutOff(n.dependents(""))
}

func (d networkDelete) Plan(ctx context.Context, env core.Env, in mesh.NetworkDeleteInput) (core.PlanOutcome, error) {
	n, hash, err := d.begin(ctx, env.DB.Read(), in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	lines := []core.DiffLine{line("-", "network %s: %s", n.name, n.addresses)}
	hosts := make([]host, len(n.members))
	for i, m := range n.members {
		hosts[i] = m.host
		lines = append(lines, line("-", "%s: %s and the network's firewall rules", m.name, mesh.Interface(n.name)))
	}
	for _, v := range n.devices {
		if !v.removed() {
			lines = append(lines, line("-", "device %s", v.name))
		}
	}
	for _, h := range hosts {
		if why := h.keeps(keepsInterface); why != "" {
			lines = append(lines, line(" ", "%s; the others stop talking to it now", why))
		}
	}
	sessions := 0
	for _, r := range ask(ctx, env, hosts, func(host) mesh.HostCheckInput { return mesh.HostCheckInput{} }) {
		for _, held := range r.Networks {
			if held.Network == n.id {
				sessions += max(0, held.SSHSessions)
			}
		}
	}
	if sessions > 0 {
		lines = append(lines, line(" ", "%s through it would end", mesh.Count(sessions, "SSH session")))
	}
	out := outcome(hash, lines, panelGuard(ctx, in.Guarded, n, func(netip.Addr) bool { return true }))
	out.Confirmation = n.name
	return out, ctx.Err()
}

func (d networkDelete) Apply(ctx context.Context, env core.Env, in mesh.NetworkDeleteInput) (mesh.Network, error) {
	gone, err := shown(ctx, env, in.Network)
	if err != nil {
		return mesh.Network{}, err
	}
	defer wake()
	return gone, env.DB.Write(ctx, func(tx *sql.Tx) error {
		n, hash, err := d.begin(ctx, tx, in)
		if err != nil {
			return err
		}
		if err := unchanged(ctx, tx, env, hash); err != nil {
			return err
		}
		for _, m := range n.members {
			if err := insertRemoval(ctx, tx, m.id, n.id, n.name, nil, env.Clock.Now()); err != nil {
				return err
			}
		}
		return exec(ctx, tx, "delete the network", `DELETE FROM wireguard_networks WHERE id = ?`, n.id)
	})
}

func (networkDelete) Verify(ctx context.Context, env core.Env, in mesh.NetworkDeleteInput, _ mesh.Network) error {
	_, _, err := find(ctx, env.DB.Read(), in.Network)
	switch {
	case err == nil:
		return fmt.Errorf("wireguard: the network %s is still there", in.Network)
	case errcode.From(err).Code == errcode.NotFound:
		return nil
	}
	return err
}
