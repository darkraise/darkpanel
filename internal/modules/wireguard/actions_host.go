package wireguard

import (
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
)

// lockKey is held by both changes of a host, which share its records.
const lockKey = "wireguard"

// hostActions are the reads and changes that run on a host. Peers name other
// hosts and where they are, so all of them need admin.
func hostActions() []core.ActionDef {
	h := production()
	read := func(name, summary string) core.ActionSpec {
		return core.ActionSpec{Name: ID + "." + name, Version: 1, Side: core.SideAgent, Summary: summary, MinScope: core.ScopeAdmin}
	}
	// The guard is declared for what the dispatcher tells with it. A change
	// that cuts an agent off is refused, and nobody can override that.
	change := func(name, summary string) core.ActionSpec {
		s := read(name, summary)
		s.Class, s.ForwardOnly, s.Converges, s.LockKeys, s.ApplyTimeout = core.ClassCompensable, true, true, []string{lockKey}, 30*time.Second
		s.AdminRecord, s.Guards = true, []core.GuardSpec{{ID: mesh.GuardLockout}}
		return s
	}
	return []core.ActionDef{
		core.DefineRead(read("host.check", "Whether this host can join a WireGuard network, and where others may reach it."), hostCheck{h}),
		core.DefineRead(read("host.status", "The WireGuard networks this host holds, with their peers and firewall rules."), hostStatus{h}),
		core.DefineMutating(change("interface.apply", "Set up this host's end of a WireGuard network, or change it."), interfaceApply{h}),
		core.DefineMutating(change("interface.remove", "Take down this host's end of a WireGuard network."), interfaceRemove{h}),
	}
}
