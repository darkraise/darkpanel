// Package controller is the controller's half of the wireguard module: what
// the networks shall be, and what their hosts said last. Its actions write what
// is wanted; the service brings each host to it.
package controller

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	"github.com/darkraise/darkpanel/internal/controller/coreactions"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/ext"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
)

const (
	moduleID = "wireguard"

	networkKey = moduleID + ".network:"
	hostKey    = moduleID + ".host:"
	deviceKey  = moduleID + ".device:"

	askingPlan = 15 * time.Second // askTime, and the rest of a plan
)

var networkID = lazyregexp.New(`^[0-9A-HJKMNP-TV-Z]{26}$`)

// Actions are the reads and changes that run on the controller.
func Actions() []core.ActionDef {
	// A change that is only told declares the guard to learn who uses the panel
	// and which agents are connected. It refuses by itself.
	told, reports := []core.GuardSpec{{ID: mesh.GuardLockout}}, []core.GuardSpec{{ID: mesh.GuardLockout, Overridable: true}}
	read := func(name, summary string) core.ActionSpec {
		return core.ActionSpec{Name: moduleID + "." + name, Version: 1, Side: core.SideController, MinScope: core.ScopeAdmin,
			HostData: core.HostDataFleet, Summary: summary}
	}
	return []core.ActionDef{
		core.DefineMutating[mesh.NetworkCreateInput, mesh.Network](spec("network.create", networkKey, "Connect hosts with each other through encrypted tunnels.",
			func(s *core.ActionSpec) {
				s.CompensatedBy, s.Guards, s.AnswerTimeout = moduleID+".network.delete", told, askingPlan
			}), networkCreate{}),
		core.DefineMutating[mesh.NetworkUpdateInput, mesh.Network](spec("network.update", networkKey, "Change what hosts and devices of a network may reach, or its MTU.",
			func(s *core.ActionSpec) { s.Guards = reports }), networkUpdate{}),
		core.DefineMutating[mesh.NetworkDeleteInput, mesh.Network](spec("network.delete", networkKey, "Delete a network with its devices; the confirmation phrase is its name.",
			func(s *core.ActionSpec) {
				s.Class, s.Guards, s.AnswerTimeout = core.ClassIrreversible, reports, askingPlan
			}), networkDelete{}),
		core.DefineMutating[mesh.HostAddInput, mesh.Member](spec("host.add", hostKey, "Add a host to a network.",
			func(s *core.ActionSpec) {
				s.CompensatedBy, s.Guards, s.AnswerTimeout = moduleID+".host.remove", told, askingPlan
			}), hostAdd{}),
		core.DefineMutating[mesh.HostUpdateInput, mesh.Member](spec("host.update", hostKey, "Change where the other hosts of a network reach a host.", nil), hostUpdate{}),
		core.DefineMutating[mesh.HostRemoveInput, mesh.Member](spec("host.remove", hostKey, "Take a host out of a network, and the devices with it that have no other host.",
			func(s *core.ActionSpec) { s.CompensatedBy, s.Guards = moduleID+".host.add", reports }), hostRemove{}),
		core.DefineMutating[mesh.HostSyncInput, mesh.Member](spec("host.sync", hostKey, "Set a host of a network up again now: end the wait after a refusal, put its firewall rules back and accept the key it uses.",
			func(s *core.ActionSpec) { s.ForwardOnly, s.Converges = true, true }), hostSync{}),
		core.DefineMutating[mesh.HostClearInput, mesh.Removal](spec("host.clear", hostKey, "Take a network off a host that is no part of it here.",
			func(s *core.ActionSpec) { s.ForwardOnly, s.Converges, s.AnswerTimeout = true, true, askingPlan }), hostClear{}),
		core.DefineMutating[mesh.DeviceAddInput, mesh.DeviceAdded](spec("device.add", deviceKey, "Add a phone or another machine without an agent to a network. The answer holds its configuration, once.",
			func(s *core.ActionSpec) { s.CompensatedBy = moduleID + ".device.remove" }), deviceAdd{}),
		core.DefineMutating[mesh.DeviceRemoveInput, mesh.Device](spec("device.remove", deviceKey, "Take a device out of a network.",
			func(s *core.ActionSpec) { s.Guards = reports }), deviceRemove{}),

		core.DefineRead[mesh.NoInput, mesh.NetworkList](read("network.list", "List the networks with their states, and what hosts still have to take down."), networkList{}),
		core.DefineRead[mesh.NetworkGetInput, mesh.NetworkDetails](read("network.get", "Show a network with its hosts, its devices and their connections."), networkGet{}),
		core.DefineRead[mesh.HostListInput, mesh.HostList](read("host.list", "Ask the hosts whether they can join a network, and where the others may reach them."), hostList{}),
		core.DefineRead[mesh.HostGetInput, mesh.HostDetails](read("host.get", "Show the networks of a host, and what WireGuard interfaces it has beside them."), hostGet{}),
	}
}

// spec is what the changes have in common: a compensable change by an admin,
// whose record names other hosts, and which holds the lock of its object.
func spec(name, prefix, summary string, more func(*core.ActionSpec)) core.ActionSpec {
	s := core.ActionSpec{Name: moduleID + "." + name, Version: 1, Class: core.ClassCompensable, Side: core.SideController, Summary: summary,
		MinScope: core.ScopeAdmin, AdminRecord: true, LockKeyPrefixes: []string{prefix},
		LockKeysFor: func(raw json.RawMessage) ([]string, error) {
			var in struct{ Network, Name, HostID string }
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, fmt.Errorf("wireguard: read the input for its lock: %w", err)
			}
			switch {
			case prefix == hostKey:
				return []string{prefix + in.Network + "/" + in.HostID}, nil
			case prefix == deviceKey:
				return []string{prefix + in.Network + "/" + in.Name}, nil
			case in.Network != "":
				return []string{prefix + in.Network}, nil
			}
			return []string{prefix + in.Name}, nil
		}}
	if more != nil {
		more(&s)
	}
	return s
}

// Services hands the module what the controller gives it, and answers its
// services.
func Services(deps ext.Deps) []ext.Service {
	g := &given{Deps: deps, changed: make(chan struct{}, 1),
		answers: map[question]answer{}, silence: map[string]error{}, busy: map[string]bool{}, copies: map[seat]failure{}}
	current.Store(g)
	coreactions.RegisterHostReferrer(moduleID, leaving)
	coreactions.RegisterRestoreReferrer(moduleID, restored)
	return []ext.Service{{Name: serviceName, Run: keeper{g}.run}}
}

// wake tells the service that the networks are to be different.
func wake() {
	if g := current.Load(); g != nil {
		g.wake()
	}
}

func (g *given) wake() {
	select {
	case g.changed <- struct{}{}:
	default:
	}
}

// fingerprint stands for what a plan found and what its change writes.
func fingerprint(of ...any) string {
	raw, _ := json.Marshal(of) // texts and numbers always marshal
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// unchanged refuses to write a change, in its transaction, when that finds
// other things than its plan did.
func unchanged(ctx context.Context, tx *sql.Tx, env core.Env, hash string) error {
	var planned string
	err := tx.QueryRowContext(ctx, `SELECT p.state_hash FROM core_changes c JOIN core_plans p ON p.id = c.plan_id WHERE c.id = ?`, env.ChangeID).Scan(&planned)
	switch {
	case err != nil:
		return fmt.Errorf("wireguard: read the plan of the change: %w", err)
	case planned != hash:
		return errcode.New(errcode.PlanStateChanged, "something this change depends on is different since the plan; plan again")
	}
	return nil
}

// exec runs statements in tx, each with its arguments.
func exec(ctx context.Context, tx *sql.Tx, what, query string, args ...any) error {
	if _, err := tx.ExecContext(ctx, query, args...); err != nil {
		return fmt.Errorf("wireguard: %s: %w", what, err)
	}
	return nil
}
