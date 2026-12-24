package controller

import (
	"context"
	"database/sql"
	"fmt"
	"net/netip"
	"slices"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
	"github.com/darkraise/darkpanel/internal/platform/wg"
)

type deviceAdd struct{}

// newDevice is a device that is added to a network, with its hosts in the order
// of the input. Without publicKey its pair is still to be made.
type newDevice struct {
	*device
	network *network
	members []*member
}

func (deviceAdd) begin(ctx context.Context, q querier, in mesh.DeviceAddInput) (newDevice, error) {
	_, n, err := find(ctx, q, in.Network)
	if err != nil {
		return newDevice{}, err
	}
	d := newDevice{device: &device{name: in.Name, publicKey: in.PublicKey, hosts: map[string]time.Time{}}, network: n}
	var no refusals
	switch old := n.device(in.Name); {
	case !mesh.ValidDeviceName(in.Name):
		no.add("/name", errcode.InvalidInput, mesh.WrongDeviceName)
	case old != nil && old.removed():
		no.add("/name", errcode.WireGuardNameInUse, "%s is still being removed from the network %s", in.Name, n.name)
	case old != nil:
		no.add("/name", errcode.WireGuardNameInUse, "there is a device %s in the network %s already", in.Name, n.name)
	}
	if in.PublicKey != "" {
		if _, err := wg.ParseKey(in.PublicKey); err != nil {
			no.add("/publicKey", errcode.InvalidInput, mesh.WrongKey)
		} else if owner := n.hadKey(in.PublicKey); owner != "" {
			no.add("/publicKey", errcode.InvalidInput, "this is a key of %s", owner)
		}
	}
	for i, id := range in.Hosts {
		path, m := fmt.Sprintf("/hosts/%d", i), n.member(id)
		switch {
		case m == nil:
			no.add(path, errcode.InvalidInput, "there is no host %s in the network %s", id, n.name)
		case m.revoked():
			no.add(path, errcode.InvalidInput, "%s is revoked", m.name)
		case !m.usableKey():
			no.add(path, errcode.WireGuardNotReady, "%s has not set the network up yet", m.name)
		case !m.endpoint.IsValid():
			no.add(path, errcode.WireGuardNotReady, "%s has no address a device can reach", m.name)
		default:
			d.hosts[id] = time.Time{}
			d.members = append(d.members, m)
		}
	}
	if err := no.err(); err != nil {
		return newDevice{}, err
	}
	if len(n.devices) >= mesh.MaxDevices {
		return newDevice{}, errcode.New(errcode.WireGuardLimitReached, fmt.Sprintf("a network holds at most %d devices", mesh.MaxDevices))
	}
	used := make([]netip.Addr, len(n.devices))
	for i, o := range n.devices {
		used[i] = o.address
	}
	var ok bool
	if d.address, ok = mesh.NextAddress(mesh.DeviceHalf(n.addresses), n.lastDevice, used); !ok {
		return newDevice{}, errcode.New(errcode.WireGuardLimitReached, fmt.Sprintf("%s has no address left for %s", n.addresses, in.Name))
	}
	return d, nil
}

// hash covers what the configuration names.
func (d newDevice) hash() string {
	of := []any{d.network.id, d.name, d.address, d.network.mtu}
	for _, m := range d.members {
		of = append(of, m.id, m.publicKey, m.address, m.endpoint.String())
	}
	return fingerprint(of...)
}

func (a deviceAdd) Plan(ctx context.Context, env core.Env, in mesh.DeviceAddInput) (core.PlanOutcome, error) {
	d, err := a.begin(ctx, env.DB.Read(), in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	n := d.network
	lines := []core.DiffLine{line("+", "device %s in %s: %s, reaches %s of %s", d.name, n.name, d.address,
		map[bool]string{true: "every port", false: "open ports"}[n.devicesOpen], mesh.List(names(d.members)))}
	if n.devicesOpen {
		lines = append(lines, n.ruleLines("+", mesh.KindDevices, slices.DeleteFunc(slices.Clone(d.members), func(m *member) bool {
			devices, _ := n.devicesOf(m.id)
			return len(devices) > 0
		}))...)
	}
	for _, m := range d.members {
		if m.endpoint.Addr().IsPrivate() {
			lines = append(lines, line(" ", "%s reaches %s only inside %s", d.name, m.name, m.inside()))
		}
		if m.port != n.port {
			lines = append(lines, line(" ", "%s listens on %d/udp instead of %d/udp", m.name, m.port, n.port))
		}
		lines = append(lines, n.cautions(m)...)
	}
	if in.PublicKey == "" {
		lines = append(lines, line(" ", "its private key is shown once, after this change, and kept nowhere"))
	}
	return outcome(d.hash(), lines), nil
}

// inside is the private network that the address of m is in.
func (m *member) inside() string {
	for _, own := range m.observed.Addresses {
		if own.Address.Contains(m.endpoint.Addr()) {
			return own.Address.Masked().String()
		}
	}
	return "the network of " + m.endpoint.Addr().String()
}

func (a deviceAdd) Apply(ctx context.Context, env core.Env, in mesh.DeviceAddInput) (mesh.DeviceAdded, error) {
	public, private := in.PublicKey, mesh.OwnDeviceKey
	if public == "" {
		key, err := wg.NewPrivateKey()
		if err != nil {
			return mesh.DeviceAdded{}, err
		}
		half, err := key.Public()
		if err != nil {
			return mesh.DeviceAdded{}, err
		}
		public, private = half.Text(), key.Text()
	}
	var d newDevice
	defer wake()
	err := env.DB.Write(ctx, func(tx *sql.Tx) (err error) {
		if d, err = a.begin(ctx, tx, in); err != nil {
			return err
		}
		if err := unchanged(ctx, tx, env, d.hash()); err != nil {
			return err
		}
		d.publicKey, d.createdAt = public, env.Clock.Now()
		if err := insertDevice(ctx, tx, d.network.id, d.device); err != nil {
			return err
		}
		return exec(ctx, tx, "change the network", `UPDATE wireguard_networks SET last_device = ? WHERE id = ?`, d.address.String(), d.network.id)
	})
	if err != nil {
		return mesh.DeviceAdded{}, err
	}
	out := mesh.DeviceAdded{Name: d.name, Address: d.address.String()}
	var peers []mesh.InterfacePeer
	for _, m := range d.members {
		out.Hosts = append(out.Hosts, mesh.DeviceHost{Host: m.name, PublicKey: m.publicKey, Endpoint: m.endpoint.String()})
		peers = append(peers, mesh.InterfacePeer{Name: m.name, PublicKey: m.publicKey, Address: m.address, Endpoint: m.endpoint})
	}
	out.Config = mesh.DeviceConfig(private, d.address, d.network.mtu, peers)
	return out, nil
}

func (deviceAdd) Verify(ctx context.Context, env core.Env, in mesh.DeviceAddInput, _ mesh.DeviceAdded) error {
	_, n, err := find(ctx, env.DB.Read(), in.Network)
	if err == nil && n.device(in.Name) == nil {
		err = fmt.Errorf("wireguard: the device %s is not in the network %s", in.Name, in.Network)
	}
	return err
}

type deviceRemove struct{ undoDevice }

func (deviceRemove) begin(ctx context.Context, q querier, in mesh.DeviceRemoveInput) (*network, *device, error) {
	_, n, err := find(ctx, q, in.Network)
	if err != nil {
		return nil, nil, err
	}
	d := n.device(in.Name)
	switch {
	case d == nil:
		return nil, nil, errcode.New(errcode.NotFound, fmt.Sprintf("there is no device %s in the network %s", in.Name, n.name))
	case d.removed():
		return nil, nil, errcode.New(errcode.NotFound, in.Name+" is being removed already")
	}
	return n, d, nil
}

// identity is what tells d from a device that gets its name later.
func (d *device) identity(n *network) string {
	return fingerprint(n.id, d.name, d.address, d.publicKey)
}

func (r deviceRemove) Plan(ctx context.Context, env core.Env, in mesh.DeviceRemoveInput) (core.PlanOutcome, error) {
	n, d, err := r.begin(ctx, env.DB.Read(), in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	var hosts, losing []*member
	for _, m := range n.members {
		if _, ok := d.hosts[m.id]; ok {
			hosts = append(hosts, m)
			if devices, _ := n.devicesOf(m.id); len(devices) == 1 {
				losing = append(losing, m)
			}
		}
	}
	lines := []core.DiffLine{line("-", "device %s in %s: %s, reaches %s", d.name, n.name, d.address, mesh.List(names(hosts)))}
	if n.devicesOpen {
		lines = append(lines, n.ruleLines("-", mesh.KindDevices, losing)...)
	}
	reachesPanel := false
	for _, m := range hosts {
		reachesPanel = reachesPanel || m.local
		if why := m.keeps("lets " + d.name + " in"); why != "" && m.letsIn(d) {
			lines = append(lines, line(" ", "%s. To cut it there by hand: systemctl disable --now darkpanel-%s. That takes %s out of the whole network until Darkpanel sets it up again",
				why, mesh.Interface(n.name), m.name))
		}
	}
	return outcome(d.identity(n), lines, panelGuard(ctx, in.Guarded, n, func(client netip.Addr) bool {
		return client == d.address && reachesPanel
	})), nil
}

func (r deviceRemove) Apply(ctx context.Context, env core.Env, in mesh.DeviceRemoveInput) (mesh.Device, error) {
	n, d, err := r.begin(ctx, env.DB.Read(), in)
	if err != nil {
		return mesh.Device{}, err
	}
	err = record(ctx, env, deviceKey+n.id+"/"+d.name, d.state(), absent, func(tx *sql.Tx) error {
		n, d, err := r.begin(ctx, tx, in)
		if err == nil {
			err = unchanged(ctx, tx, env, d.identity(n))
		}
		if err != nil {
			return core.Definite(err)
		}
		return exec(ctx, tx, "remove the device", `UPDATE wireguard_devices SET removed_at = ? WHERE network_id = ? AND name = ?`, env.Clock.Now().Unix(), n.id, d.name)
	})
	if err != nil {
		return mesh.Device{}, err
	}
	d.removedAt = env.Clock.Now()
	return n.showDevice(d, n.views(), env.Clock.Now()), nil
}

func (deviceRemove) Verify(ctx context.Context, env core.Env, in mesh.DeviceRemoveInput, _ mesh.Device) error {
	_, n, err := find(ctx, env.DB.Read(), in.Network)
	switch {
	case err != nil && errcode.From(err).Code == errcode.NotFound:
		return nil
	case err != nil:
		return err
	}
	if d := n.device(in.Name); d != nil && !d.removed() {
		return fmt.Errorf("wireguard: the device %s is still in the network %s", in.Name, in.Network)
	}
	return nil
}
