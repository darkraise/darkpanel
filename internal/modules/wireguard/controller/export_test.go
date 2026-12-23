package controller

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"slices"
	"time"

	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
	"github.com/darkraise/darkpanel/internal/platform/wg"
)

type (
	Observation  = observation
	ObservedPeer = observedPeer
)

// Key is a public key for the host or device called name.
func Key(name string) string { return wg.Key(sha256.Sum256([]byte(name))).Text() }

// Settle leaves the network as the service does when each host in it holds what
// is wanted and is connected to all others: at now they answered, and told about
// themselves what says does.
func Settle(ctx context.Context, db *store.DB, name string, now time.Time, says func(host string) Observation) error {
	return db.Write(ctx, func(tx *sql.Tx) error {
		_, n, err := find(ctx, tx, name)
		if err != nil {
			return err
		}
		for _, m := range n.members {
			if m.publicKey == "" {
				m.takeKey(Key(m.name), m.createdAt.Add(-time.Hour))
			}
		}
		for _, m := range n.members {
			in, rules := n.wanted(m)
			held := func(kind string) string {
				if slices.Contains(rules, kind) {
					return mesh.RuleHeld
				}
				return mesh.RuleMissing
			}
			m.confirmed, m.tried, m.rulesPlaced = in.Revision, in.Revision, rules
			if err := m.write(ctx, tx, n.id); err != nil {
				return err
			}
			o := says(m.name)
			if o.Status == nil {
				o.Status = &mesh.NetworkStatus{Network: n.id, Name: n.name, Revision: in.Revision, PublicKey: m.publicKey, Address: in.Address, Port: in.Port,
					MTU: in.MTU, State: mesh.InterfaceUp, BootUnit: true, HasUnit: true, PathMTU: 1500, PortOpen: mesh.PortYes,
					Rules: mesh.RuleStates{Port: held(mesh.KindPort), Hosts: held(mesh.KindHosts), Devices: held(mesh.KindDevices)}}
			}
			if o.Peers == nil {
				for _, p := range in.Peers {
					o.Peers = append(o.Peers, ObservedPeer{PublicKey: p.PublicKey, Endpoint: p.Endpoint, Handshake: now.Add(-time.Minute).Unix(), Heard: now.Unix(), RX: 100, TX: 200})
				}
			}
			raw, err := json.Marshal(o)
			if err != nil {
				return err
			}
			if err := exec(ctx, tx, "store an answer", `UPDATE wireguard_members SET observed = ?, observed_at = ? WHERE network_id = ? AND host_id = ?`,
				string(raw), now.Unix(), n.id, m.id); err != nil {
				return err
			}
		}
		return nil
	})
}

// Run is the service until ctx ends.
func Run(ctx context.Context) error { return keeper{current.Load()}.run(ctx) }

// Pass is one pass of the service, and reports whether it changed a host.
func Pass(ctx context.Context) (bool, error) {
	k := keeper{current.Load()}
	select {
	case <-k.changed: // it does what woke the service
	default:
	}
	changedHost, _, err := k.round(ctx)
	return changedHost, err
}

// Wanted is what the host shall hold of the network, and the kinds of its
// firewall rules.
func Wanted(ctx context.Context, db *store.DB, name, hostID string) (mesh.InterfaceApplyInput, []string, error) {
	n, m, err := findMember(ctx, db.Read(), name, hostID)
	if err != nil {
		return mesh.InterfaceApplyInput{}, nil, err
	}
	in, rules := n.wanted(m)
	return in, rules, nil
}
