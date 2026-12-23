package controller

import (
	"context"
	"fmt"
	"net/netip"
	"slices"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
)

// clients are the addresses that the person who makes a change uses the panel
// from: that of the plan, and that of the apply, which plans again.
func clients(ctx context.Context, in core.Guarded) []netip.Addr {
	var out []netip.Addr
	if in.Guard != nil && in.Guard.Client != nil {
		out = append(out, in.Guard.Client.Addr.Unmap())
	}
	if p, ok := core.ClientPeer(ctx); ok {
		out = append(out, p.Addr.WithZone("").Unmap())
	}
	return out
}

// panelGuard fails a change of n that ends the way by which the person who
// makes it uses the panel. ends says so for an address in the network.
func panelGuard(ctx context.Context, in core.Guarded, n *network, ends func(client netip.Addr) bool) core.Guard {
	g := core.Guard{ID: mesh.GuardLockout, OK: true, Message: "This change does not end your way to the panel."}
	if n.local() == nil { // nobody comes to the panel through n
		return g
	}
	for _, c := range clients(ctx, in) {
		if n.addresses.Contains(c) && ends(c) {
			g.OK, g.Message = false, fmt.Sprintf("You use the panel from %s, through this network. This change ends that.", c)
		}
	}
	if !g.OK && slices.Contains(in.Overrides, mesh.GuardLockout) {
		g.OK, g.Overridden = true, true
	}
	return g
}

// throughHere reports whether the agent of m reaches the controller through the
// network of m: by its session, or by its last answer when it has none.
func (m *member) throughHere() bool {
	switch {
	case m.revoked():
		return false
	case m.online:
		return m.agent == m.address
	}
	return m.observed.ControllerPath
}

// dependents are the hosts of n that reach the controller through it, but for
// the one with that id.
func (n *network) dependents(but string) []string {
	var out []string
	for _, m := range n.members {
		if m.id != but && m.throughHere() {
			out = append(out, m.name)
		}
	}
	return out
}

// cutOff refuses a change of n that ends the way of these hosts to the
// controller; nil without one.
func (n *network) cutOff(hosts []string) error {
	if len(hosts) == 0 {
		return nil
	}
	detail := "%s reaches the controller through the network %s, and this change would cut it off. Enroll it again with another controller address, or revoke it"
	if len(hosts) > 1 {
		detail = "%s reach the controller through the network %s, and this change would cut them off. Enroll them again with another controller address, or revoke them"
	}
	return errcode.New(errcode.WireGuardAgentPath, fmt.Sprintf(detail, mesh.List(hosts), n.name))
}
