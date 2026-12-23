package controller

import (
	"context"
	"database/sql"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
	"github.com/darkraise/darkpanel/internal/platform/wg"
)

const (
	serviceName = moduleID + ".sync"

	passEvery   = time.Minute
	passSoon    = 10 * time.Second // after a pass that changed a host, so that the first sessions show
	soonInARow  = 3
	passTime    = 5 * time.Minute // what is left then is for the next pass
	statusTime  = 15 * time.Second
	changeTime  = time.Minute
	hostsAtOnce = 8

	// How long the others wait for a host that is slow. It goes on by itself
	// then.
	statusPatience = 3 * time.Second
	changePatience = 10 * time.Second
)

var syncPrincipal = core.Principal{Actor: "system:" + serviceName, Scope: core.ScopeAdmin, Source: "service"}

// keeper is the service wireguard.sync, which brings every host to what is
// wanted. The answer of a host decides whether it is behind, and not what it was
// sent: a host can have been rebuilt or restored since.
type keeper struct{ *given }

func (k keeper) run(ctx context.Context) error {
	defer k.work.Wait()
	for soon := 0; ; {
		changedHost, woken, err := k.round(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			k.Log.Error("wireguard: bring the hosts in line with their networks", "error", err)
		}
		if woken {
			soon = 0
			continue
		}
		wait := passEvery
		if soon++; changedHost && soon <= soonInARow {
			wait = passSoon
		} else {
			soon = 0
		}
		due := make(chan struct{})
		timer := k.Clock.AfterFunc(wait, func() { close(due) })
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-k.changed:
			timer.Stop()
			soon = 0
		case <-due:
		}
	}
}

// round is a pass that ends early when an action wakes the service: whoever was
// removed is cut off first in the next one.
func (k keeper) round(ctx context.Context) (changedHost, woken bool, err error) {
	until, stop := context.WithTimeout(ctx, passTime)
	defer stop()
	over := make(chan struct{})
	go func() {
		defer close(over)
		changedHost, err = k.pass(ctx, until)
	}()
	select {
	case <-over:
	case <-k.changed:
		woken = true
		stop()
		<-over
	}
	return changedHost, woken, err
}

// seat is the place of a host in a network, both by their ids.
type seat struct{ network, host string }

// pass is one round of the service.
type pass struct {
	keeper
	until   context.Context    // when it ends nothing more is begun
	said    map[string]reading // the hosts that answered in it, by id
	told    map[seat]task      // what they were told in it
	touched atomic.Bool        // a host was changed, or may have been
}

// reading is what a host answered to a question of that time.
type reading struct {
	mesh.HostStatus
	at time.Time
}

func (p *pass) over() bool { return p.until.Err() != nil }

// pass begins no change once until has ended. Those that run then go on until
// ctx ends.
func (k keeper) pass(ctx, until context.Context) (changedHost bool, err error) {
	var work bool
	err = k.DB.Read().QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM wireguard_networks) OR EXISTS (SELECT 1 FROM wireguard_removals)`).Scan(&work)
	if err != nil {
		return false, fmt.Errorf("wireguard: look for networks: %w", err)
	}
	if !work {
		return false, nil
	}
	f, err := read(ctx, k.DB.Read(), "FALSE")
	if err != nil {
		return false, err
	}
	p := &pass{keeper: k, until: until, said: map[string]reading{}, told: map[seat]task{}}
	err = p.look(ctx, f.hosts, statusTime, p.bring)
	return p.touched.Load(), err
}

// bring has the hosts that answered brought in line. First everybody lets go of
// those who left, then the hosts whose keys the others wait for are set up,
// then comes the rest.
func (p *pass) bring(ctx context.Context) error {
	for _, step := range []step{
		{cuts: true, takes: func(_ *network, m *member, t *task) bool {
			t.iface = true
			return t.tooMany(m)
		}},
		{takes: func(_ *network, m *member, t *task) bool {
			t.iface = true
			return t.newKey || !m.usableKey()
		}},
		{takes: func(n *network, m *member, t *task) bool {
			t.iface = t.iface || p.misled(n, m)
			return t.due(m)
		}},
	} {
		if err := p.tell(ctx, step); err != nil || p.over() {
			return err
		}
	}
	return p.takeDown(ctx)
}

// look asks hosts what they hold, each for limit at most, and stores it. A slow
// one keeps nobody waiting: then follows on the answers that are there, and once
// more on the rest.
func (p *pass) look(ctx context.Context, hosts []host, limit time.Duration, then func(context.Context) error) error {
	hosts = slices.DeleteFunc(slices.Clone(hosts), func(h host) bool {
		return h.state != core.HostEnrolled || !h.online || h.module != "" || p.occupied(h.id)
	})
	type heard struct {
		host string
		reading
		err error
	}
	answers := make(chan heard, len(hosts))
	asking, stop := context.WithCancel(ctx)
	defer stop()
	for _, h := range hosts {
		delete(p.said, h.id)
	}
	p.work.Go(func() {
		sideBySide(hostsAtOnce, hosts, func(_ int, h host) {
			p.patiently(statusPatience, func() {
				at := p.Clock.Now()
				status, err := statusOf(asking, syncPrincipal, h, limit)
				answers <- heard{h.id, reading{status, at}, err}
			})
		})
	})
	for left, first := len(hosts), true; first || left > 0; first = false {
		now, slow := map[string]reading{}, time.After(statusPatience)
		for waiting := true; waiting && left > 0; {
			select {
			case a := <-answers:
				left--
				if errcode.From(a.err).Code == errcode.HostOffline {
					continue
				}
				if p.answered(a.host, a.err); a.err != nil {
					p.Log.Warn("wireguard: a host does not say what it holds", "host", a.host, "error", a.err)
					continue
				}
				p.said[a.host], now[a.host] = a.reading, a.reading
			case <-slow:
				waiting = false
			case <-p.until.Done():
				return nil
			}
		}
		if len(now) == 0 && !first {
			continue
		}
		if err := p.store(ctx, now); err != nil {
			return err
		}
		if then == nil {
			continue
		}
		if err := then(ctx); err != nil || p.over() {
			return err
		}
	}
	return nil
}

// patiently has do run, and waits for its end no longer than limit or until the
// pass is over. It reports whether do has ended.
func (p *pass) patiently(limit time.Duration, do func()) bool {
	ended := make(chan struct{})
	p.work.Go(func() {
		defer close(ended)
		do()
	})
	select {
	case <-ended:
		return true
	case <-time.After(limit):
	case <-p.until.Done():
	}
	return false
}

// store keeps what hosts said, settles their keys with it, and takes away what
// is over with it.
func (p *pass) store(ctx context.Context, said map[string]reading) error {
	var notes []keyNote
	err := p.DB.Write(ctx, func(tx *sql.Tx) error {
		f, err := read(ctx, tx, everything)
		if err != nil {
			return err
		}
		for _, n := range f.networks {
			var known []*member // of whom there is news
			for _, m := range n.members {
				r, ok := said[m.id]
				news := n.renew(m)
				if ok {
					n.observe(m, r)
					news = append(news, n.settleKey(m, p.told[seat{n.id, m.id}].newKey, r.at)...)
				}
				if ok || news != nil {
					known, notes = append(known, m), append(notes, news...)
				}
			}
			// What a host shall hold depends on the keys of all others.
			for _, m := range known {
				if r, ok := said[m.id]; ok {
					n.judge(m, r.at)
				}
				if err := m.write(ctx, tx, n.id); err != nil {
					return err
				}
			}
			if err := n.storeDevices(ctx, tx); err != nil {
				return err
			}
		}
		for id, r := range said {
			for _, held := range atMost(mesh.MaxHostNetworks, r.Networks) {
				i := slices.IndexFunc(f.networks, func(n *network) bool { return n.id == held.Network })
				if held.Foreign && i >= 0 && f.networks[i].member(id) == nil && !p.droppedLately(seat{held.Network, id}, r.at) {
					if err := insertRemoval(ctx, tx, id, held.Network, f.networks[i].name, nil, r.at); err != nil {
						return err
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	p.audit(ctx, notes)
	return nil
}

// judge ends what is over for m now that it has answered: errors, when it is as
// wanted, and the count of its failures, when it has been so for a day.
func (n *network) judge(m *member, now time.Time) {
	t := n.task(m)
	if !t.iface {
		m.confirmed = t.want.Revision
		m.pushError.taken()
	}
	if t.rules == nil {
		m.rulesError.taken()
	}
	if !t.due(m) && now.Sub(m.pushedAt) >= longestWait {
		m.forgive()
	}
}

// storeDevices keeps when the devices of n were last connected, and drops those
// that were removed and that no host lets in any more.
func (n *network) storeDevices(ctx context.Context, tx *sql.Tx) error {
	for _, d := range n.devices {
		letIn := false
		for _, m := range n.members {
			at, ok := d.at(m)
			letIn = letIn || ok
			if ok && at.SeenAt.After(d.hosts[m.id]) {
				if err := exec(ctx, tx, "store when a device was connected", `UPDATE wireguard_device_hosts SET seen_at = ? WHERE network_id = ? AND name = ? AND host_id = ?`,
					at.SeenAt.Unix(), n.id, d.name, m.id); err != nil {
					return err
				}
			}
		}
		if d.removed() && !letIn {
			if err := exec(ctx, tx, "drop a device", `DELETE FROM wireguard_devices WHERE network_id = ? AND name = ?`, n.id, d.name); err != nil {
				return err
			}
		}
	}
	return nil
}

// misled reports whether m looks for another host at an old address while both
// are there and not connected.
func (p *pass) misled(n *network, m *member) bool {
	at := p.said[m.id].at
	view := n.view(m)
	return slices.ContainsFunc(n.members, func(o *member) bool {
		_, there := p.said[o.id]
		peer := m.observed.peer(o.publicKey)
		return o.id != m.id && there && o.usableKey() && o.endpoint.IsValid() && peer.PublicKey != "" && peer.Endpoint != o.endpoint &&
			!view.Connected(o.publicKey, time.Time{}, at) && !n.view(o).Connected(m.publicKey, time.Time{}, at)
	})
}

// How much is taken of an answer. A host is another machine, and may say
// anything.
const (
	mostPeers     = mesh.MaxHosts - 1 + mesh.MaxDevices
	mostAddresses = 64
	mostStrays    = 200
	mostPorts     = 64
	mostTaken     = 1000
	mostProblems  = 8
)

func atMost[T any](most int, all []T) []T { return all[:min(len(all), most)] }

// oneOf is s when it is one of known, else empty.
func oneOf(s string, known ...string) string {
	if slices.Contains(known, s) {
		return s
	}
	return ""
}

func validInterface(name string) bool { return name != "" && len(name) < 16 } // the kernel has no longer names

func acceptedAddresses(all []mesh.HostAddress) []mesh.HostAddress {
	return slices.DeleteFunc(slices.Clone(atMost(mostAddresses, all)), func(a mesh.HostAddress) bool { return !a.Address.IsValid() || !validInterface(a.Interface) })
}

func acceptedFamilies(all []string) []string {
	return slices.DeleteFunc([]string{"ipv4", "ipv6"}, func(family string) bool { return !slices.Contains(all, family) })
}

func acceptedDocker(is string) string {
	return oneOf(is, mesh.DockerAbsent, mesh.DockerPresent, mesh.DockerSilent)
}

// acceptedCheck is what is taken of an answer about joining a network.
func acceptedCheck(c mesh.HostCheck) mesh.HostCheck {
	return mesh.HostCheck{Kernel: c.Kernel, Addresses: acceptedAddresses(c.Addresses), Families: acceptedFamilies(c.Families), UDPPorts: atMost(mostPorts, c.UDPPorts),
		Docker: acceptedDocker(c.Docker), Firewall: c.Firewall, Problems: atMost(mostProblems, c.Problems),
		Taken: slices.DeleteFunc(slices.Clone(atMost(mostTaken, c.Taken)), func(p netip.Prefix) bool { return !p.IsValid() }),
		Networks: slices.DeleteFunc(slices.Clone(atMost(mesh.MaxHostNetworks, c.Networks)), func(h mesh.HeldNetwork) bool {
			return !mesh.ValidName(h.Name)
		})}
}

// observe keeps what r, the answer of the host of m, says about n. Whatever
// makes no sense is left out.
func (n *network) observe(m *member, r reading) {
	was := m.observed
	o := observation{Addresses: acceptedAddresses(r.Addresses), Families: acceptedFamilies(r.Families), Docker: acceptedDocker(r.Docker), Firewall: r.Firewall,
		ControllerPath: m.online && m.agent == m.address}
	for _, s := range atMost(mostStrays, r.StrayRules) {
		if s.Label == mesh.RuleLabel(n.name) && strings.HasPrefix(s.ID, mesh.RulePrefix) && networkID.MatchString(s.ID) {
			o.Strays = append(o.Strays, s.ID)
		}
	}
	networks := atMost(mesh.MaxHostNetworks, r.Networks)
	if i := slices.IndexFunc(networks, func(s mesh.NetworkStatus) bool { return s.Network == n.id }); i >= 0 {
		o.Status, o.Peers = accepted(networks[i]), acceptedPeers(networks[i].Peers, was, r.at)
	}
	m.observed, m.observedAt = o, r.at

	// Then the rules went with the state of the host, and nobody deleted them: it
	// was rebuilt, restored, or Darkpanel was uninstalled there. A unit that was
	// stopped, or that an older agent wrote, is no sign of that.
	if s := o.status(); !s.HasUnit && s.State != mesh.InterfaceUp || s.Revision != "" && s.Revision != m.confirmed && s.Revision != m.tried {
		m.rulesPlaced = nil
	}
	for _, kind := range mesh.Kinds {
		if n.held(m).Of(kind) == mesh.RuleHeld && !slices.Contains(m.rulesPlaced, kind) {
			m.rulesPlaced = append(m.rulesPlaced, kind)
		}
	}
}

// accepted is what s says of a network itself, without its peers.
func accepted(s mesh.NetworkStatus) *mesh.NetworkStatus {
	out := &mesh.NetworkStatus{Network: s.Network, Foreign: s.Foreign, PublicKey: publicKey(s.PublicKey), Address: s.Address, Port: s.Port, MTU: s.MTU,
		State: oneOf(s.State, mesh.InterfaceUp, mesh.InterfaceMissing, mesh.InterfaceDifferent), Difference: brief(s.Difference), BootUnit: s.BootUnit, HasUnit: s.HasUnit,
		PortOpen: oneOf(s.PortOpen, mesh.PortYes, mesh.PortNo, mesh.PortUnknown)}
	if len(s.Revision) <= 128 {
		out.Revision = s.Revision
	}
	if s.PathMTU > 0 && s.PathMTU < 1<<16 {
		out.PathMTU = s.PathMTU
	}
	rule := func(is string) string {
		return oneOf(is, mesh.RuleHeld, mesh.RuleOther, mesh.RulePart, mesh.RuleChanged, mesh.RuleMissing)
	}
	out.Rules = mesh.RuleStates{Port: rule(s.Rules.Port), Hosts: rule(s.Rules.Hosts), Devices: rule(s.Rules.Devices)}
	return out
}

// publicKey is s when it is a key, else empty.
func publicKey(s string) string {
	if _, err := wg.ParseKey(s); err != nil {
		return ""
	}
	return s
}

// acceptedPeers are those of an answer to a question of the time at, after what
// the host said before.
func acceptedPeers(all []mesh.PeerStatus, was observation, at time.Time) []observedPeer {
	var out []observedPeer
	for _, s := range atMost(mostPeers, all) {
		if publicKey(s.PublicKey) == "" {
			continue
		}
		p, before := observedPeer{PublicKey: s.PublicKey, RX: s.RX, TX: s.TX}, was.peer(s.PublicKey)
		if s.Endpoint.IsValid() && s.Endpoint.Addr().Zone() == "" {
			p.Endpoint = s.Endpoint
		}
		if age := s.HandshakeAge; age != nil && *age >= 0 && *age < at.Unix() {
			p.Handshake = at.Unix() - *age
		}
		// The host counts from the start of its interface.
		if p.Heard = before.Heard; p.RX > 0 && p.RX != before.RX {
			p.Heard = at.Unix()
		}
		out = append(out, p)
	}
	return out
}
