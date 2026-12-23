package controller

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
)

// state is v as an effect keeps it.
func state(v any) core.StateDoc {
	raw, _ := json.Marshal(v) // texts and numbers always marshal
	return core.StateDoc{State: raw}
}

// absent is the state of a thing that is not there.
var absent = core.StateDoc{State: json.RawMessage("null")}

// record journals that a change turns resource from before into after, writes it
// with do in one transaction, and notes that it is made. An error of do that is
// Definite says that nothing was written.
func record(ctx context.Context, env core.Env, resource string, before, after core.StateDoc, do func(tx *sql.Tx) error) error {
	seq, err := env.Effects.Intend(ctx, core.Effect{Kind: core.EffectModify, Resource: resource, Local: true, InverseLocal: true, Before: before, After: &after}, nil)
	if err != nil {
		return err
	}
	defer wake()
	if err := env.DB.Write(ctx, do); err != nil {
		if core.IsDefinite(err) {
			err = errors.Join(err, env.Effects.Skipped(ctx, seq))
		}
		return err
	}
	return env.Effects.Made(ctx, seq, resource, after)
}

// subject is what an effect is about: its network, or nil when that was
// deleted, and the id of the host or the name of the device in it.
func subject(ctx context.Context, q querier, e core.Effect) (n *network, of string, err error) {
	_, identity, _ := strings.Cut(e.Resource, ":")
	id, of, _ := strings.Cut(identity, "/")
	f, err := read(ctx, q, "n.id = ?", id)
	if err != nil || len(f.networks) == 0 {
		return nil, of, err
	}
	return f.networks[0], of, nil
}

func found(doc core.StateDoc, e core.Effect) core.Observation {
	return core.Observation{Current: doc, Resource: e.Resource, Matches: 1, Exclusive: true}
}

func undoRefused(format string, args ...any) error {
	return errcode.New(errcode.UndoConflict, fmt.Sprintf(format, args...))
}

// checkAll asks check about every effect that an undo would take back.
func checkAll(ctx context.Context, env core.Env, effects []core.Effect, check func(context.Context, querier, core.Effect) error) error {
	for _, e := range effects {
		if e.State == core.EffectMade {
			if err := check(ctx, env.DB.Read(), e); err != nil {
				return err
			}
		}
	}
	return nil
}

// takeBack runs the undo of an effect in one transaction: check, which refuses
// it, then write.
func takeBack(ctx context.Context, env core.Env, e core.Effect, check func(context.Context, querier, core.Effect) error, write func(tx *sql.Tx, n *network, of string) error) (core.InverseResult, error) {
	defer wake()
	return core.InverseResult{}, env.DB.Write(ctx, func(tx *sql.Tx) error {
		if err := check(ctx, tx, e); err != nil {
			return core.Definite(err)
		}
		n, of, err := subject(ctx, tx, e)
		if err != nil {
			return err
		}
		return write(tx, n, of)
	})
}

// undoNetwork gives a network its former settings back.
type undoNetwork struct{}

var (
	_ core.Undoer      = undoNetwork{}
	_ core.UndoChecker = undoNetwork{}
	_ core.Undoer      = undoEndpoint{}
	_ core.UndoChecker = undoEndpoint{}
	_ core.Undoer      = undoDevice{}
	_ core.UndoChecker = undoDevice{}
)

func (undoNetwork) Observe(ctx context.Context, env core.Env, e core.Effect) (core.Observation, error) {
	n, _, err := subject(ctx, env.DB.Read(), e)
	if n == nil {
		return found(absent, e), err
	}
	return found(state(n.settings()), e), nil
}

func (undoNetwork) check(ctx context.Context, q querier, e core.Effect) error {
	n, _, err := subject(ctx, q, e)
	if err != nil {
		return err
	}
	if n == nil {
		return undoRefused("the network was deleted since")
	}
	var was, is settings
	if err := errors.Join(json.Unmarshal(e.Before.State, &was), json.Unmarshal(e.After.State, &is)); err != nil {
		return fmt.Errorf("wireguard: read an effect: %w", err)
	}
	if n.settings() != is {
		return undoRefused("the network %s was changed since; change it again instead", n.name)
	}
	if c := was.locksOut(n, clients(ctx, core.Guarded{})); c.IsValid() {
		return undoRefused("you use the panel from %s, through this network, and this undo ends that. Change the settings of %s instead: there you can override it", c, n.name)
	}
	return was.allowed(n)
}

func (u undoNetwork) UndoCheck(ctx context.Context, env core.Env, effects []core.Effect) error {
	return checkAll(ctx, env, effects, u.check)
}

func (u undoNetwork) Inverse(ctx context.Context, env core.Env, e core.Effect) (core.InverseResult, error) {
	return takeBack(ctx, env, e, u.check, func(tx *sql.Tx, n *network, _ string) error {
		var was settings
		if err := json.Unmarshal(e.Before.State, &was); err != nil {
			return fmt.Errorf("wireguard: read an effect: %w", err)
		}
		return was.write(ctx, tx, n.id, env.Clock.Now())
	})
}

// undoEndpoint gives a host its former address back.
type undoEndpoint struct{}

// place is where the others reach a host, and since when: devices that have
// known it since then need no other configuration.
type place struct {
	Endpoint string `json:"endpoint"` // empty for none
	Since    int64  `json:"since"`
}

func (m *member) place() place { return place{addressText(m.endpoint), m.endpointSince.Unix()} }

func (undoEndpoint) Observe(ctx context.Context, env core.Env, e core.Effect) (core.Observation, error) {
	n, id, err := subject(ctx, env.DB.Read(), e)
	if n == nil || n.member(id) == nil {
		return found(absent, e), err
	}
	return found(state(n.member(id).place()), e), nil
}

func (undoEndpoint) check(ctx context.Context, q querier, e core.Effect) error {
	n, id, err := subject(ctx, q, e)
	if err != nil {
		return err
	}
	if n == nil {
		return undoRefused("the network was deleted since")
	}
	m := n.member(id)
	if m == nil {
		return undoRefused("the host left the network %s since", n.name)
	}
	var was, is place
	if err := errors.Join(json.Unmarshal(e.Before.State, &was), json.Unmarshal(e.After.State, &is)); err != nil {
		return fmt.Errorf("wireguard: read an effect: %w", err)
	}
	if m.place() != is {
		return undoRefused("the address of %s was changed since; change it again instead", m.name)
	}
	var at netip.AddrPort
	if was.Endpoint != "" {
		if at, err = netip.ParseAddrPort(was.Endpoint); err != nil {
			return fmt.Errorf("wireguard: read an effect: %w", err)
		}
	}
	if other := n.holder(at, m.id); other != "" {
		return undoRefused("%s has the former address of %s now", other, m.name)
	}
	return n.moves(m, at)
}

func (u undoEndpoint) UndoCheck(ctx context.Context, env core.Env, effects []core.Effect) error {
	return checkAll(ctx, env, effects, u.check)
}

func (u undoEndpoint) Inverse(ctx context.Context, env core.Env, e core.Effect) (core.InverseResult, error) {
	return takeBack(ctx, env, e, u.check, func(tx *sql.Tx, n *network, id string) error {
		var was place
		if err := json.Unmarshal(e.Before.State, &was); err != nil {
			return fmt.Errorf("wireguard: read an effect: %w", err)
		}
		return was.write(ctx, tx, n.id, id)
	})
}

func (p place) write(ctx context.Context, tx *sql.Tx, networkID, hostID string) error {
	return exec(ctx, tx, "change the address of a host", `UPDATE wireguard_members SET endpoint = ?, endpoint_since = ? WHERE network_id = ? AND host_id = ?`,
		p.Endpoint, p.Since, networkID, hostID)
}

// undoDevice lets a device in again that was removed.
type undoDevice struct{}

// deviceState tells a device from another one that has its name by now.
type deviceState struct {
	Address   netip.Addr `json:"address"`
	PublicKey string     `json:"publicKey"`
}

// deviceRest is what else an undo needs to put a device back whose rows are
// gone. It is no part of the state: a host of it can have left meanwhile.
type deviceRest struct {
	Created int64            `json:"created"`
	Hosts   map[string]int64 `json:"hosts"` // when their last session began, by the id of the host
}

func (d *device) state() core.StateDoc {
	doc := state(deviceState{d.address, d.publicKey})
	rest := deviceRest{Created: unix(d.createdAt), Hosts: map[string]int64{}}
	for id, seen := range d.hosts {
		rest.Hosts[id] = unix(seen)
	}
	doc.Version = state(rest).State
	return doc
}

func (undoDevice) Observe(ctx context.Context, env core.Env, e core.Effect) (core.Observation, error) {
	n, name, err := subject(ctx, env.DB.Read(), e)
	if n == nil {
		return found(absent, e), err
	}
	var was deviceState
	if err := json.Unmarshal(e.Before.State, &was); err != nil {
		return core.Observation{}, fmt.Errorf("wireguard: read an effect: %w", err)
	}
	if d := n.device(name); d != nil && !d.removed() && d.publicKey == was.PublicKey && d.address == was.Address {
		return found(d.state(), e), nil
	}
	return found(absent, e), nil
}

// former is the device that e removed, with those of its hosts that are still
// in n.
func former(n *network, name string, e core.Effect) (*device, error) {
	var was deviceState
	var rest deviceRest
	if err := errors.Join(json.Unmarshal(e.Before.State, &was), json.Unmarshal(e.Before.Version, &rest)); err != nil {
		return nil, fmt.Errorf("wireguard: read an effect: %w", err)
	}
	d := &device{name: name, address: was.Address, publicKey: was.PublicKey, createdAt: fromUnix(rest.Created), hosts: map[string]time.Time{}}
	for id, seen := range rest.Hosts {
		if n.member(id) != nil {
			d.hosts[id] = fromUnix(seen)
		}
	}
	return d, nil
}

func (undoDevice) check(ctx context.Context, q querier, e core.Effect) error {
	n, name, err := subject(ctx, q, e)
	if err != nil {
		return err
	}
	if n == nil {
		return undoRefused("the network was deleted since")
	}
	d, err := former(n, name, e)
	if err != nil {
		return err
	}
	for _, o := range n.devices {
		if o.publicKey == d.publicKey && o.address == d.address && o.name == name {
			if !o.removed() {
				return undoRefused("%s is in the network %s already", name, n.name)
			}
			return nil // its rows are still there
		}
	}
	taken := func(what, by string) error {
		return errcode.New(errcode.WireGuardNameInUse, fmt.Sprintf("the %s of %s belongs to %s now", what, name, by))
	}
	switch {
	case n.device(name) != nil:
		return taken("name", "another device")
	case n.hadKey(d.publicKey) != "":
		return taken("key", n.hadKey(d.publicKey))
	case len(d.hosts) == 0:
		return undoRefused("every host of %s has left the network %s since", name, n.name)
	case len(n.devices) >= mesh.MaxDevices:
		return errcode.New(errcode.WireGuardLimitReached, fmt.Sprintf("a network holds at most %d devices", mesh.MaxDevices))
	}
	if i := slices.IndexFunc(n.devices, func(o *device) bool { return o.address == d.address }); i >= 0 {
		return taken("address", n.devices[i].name)
	}
	return nil
}

func (u undoDevice) UndoCheck(ctx context.Context, env core.Env, effects []core.Effect) error {
	return checkAll(ctx, env, effects, u.check)
}

func (u undoDevice) Inverse(ctx context.Context, env core.Env, e core.Effect) (core.InverseResult, error) {
	return takeBack(ctx, env, e, u.check, func(tx *sql.Tx, n *network, name string) error {
		if n.device(name) != nil {
			return exec(ctx, tx, "let the device in again", `UPDATE wireguard_devices SET removed_at = 0 WHERE network_id = ? AND name = ?`, n.id, name)
		}
		d, err := former(n, name, e)
		if err != nil {
			return err
		}
		return insertDevice(ctx, tx, n.id, d)
	})
}
