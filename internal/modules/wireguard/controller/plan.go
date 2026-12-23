package controller

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
)

// maxApart is how many pairs of hosts that do not reach each other a plan
// names.
const maxApart = 10

func line(op, format string, args ...any) core.DiffLine {
	return core.DiffLine{Op: op, Text: fmt.Sprintf(format, args...)}
}

func outcome(hash string, lines []core.DiffLine, guards ...core.Guard) core.PlanOutcome {
	return core.PlanOutcome{Diff: append([]core.DiffLine{}, lines...), Guards: append([]core.Guard{}, guards...), StateHash: hash}
}

// where says how the others reach a host at a.
func where(a netip.AddrPort) string {
	if !a.IsValid() {
		return "only connects to others"
	}
	return "reached at " + a.String()
}

// reach says what hosts or devices may reach by one of the switches.
func reach(open bool, of string) string {
	if open {
		return "every port of " + of
	}
	return "open ports only"
}

// ruleLines names the firewall rules of a kind that hosts of n get or lose. A
// host whose firewall Darkpanel does not manage gets none.
func (n *network) ruleLines(op, kind string, members []*member) []core.DiffLine {
	var rules []string
	hosts := map[string][]string{} // by rule
	for _, m := range members {
		if n.view(m).FirewallMode() == mesh.FirewallUnmanaged {
			continue
		}
		var rule string
		switch kind {
		case mesh.KindPort:
			rule = fmt.Sprintf("%d/udp for everybody", m.port)
		case mesh.KindHosts:
			rule = fmt.Sprintf("every port for hosts, %s on %s", mesh.HostHalf(n.addresses), mesh.Interface(n.name))
		default:
			rule = fmt.Sprintf("every port for devices, %s on %s", mesh.DeviceHalf(n.addresses), mesh.Interface(n.name))
		}
		if hosts[rule] == nil {
			rules = append(rules, rule)
		}
		hosts[rule] = append(hosts[rule], m.name)
	}
	var out []core.DiffLine
	for _, rule := range rules {
		out = append(out, line(op, "firewall rule on %s: allow %s", mesh.List(hosts[rule]), rule))
	}
	return out
}

// newRules are the rules of hosts that are new in n.
func (n *network) newRules(members []*member) []core.DiffLine {
	var out []core.DiffLine
	for _, kind := range mesh.Kinds {
		out = append(out, n.ruleLines("+", kind, slices.DeleteFunc(slices.Clone(members), func(m *member) bool {
			_, wanted := n.wanted(m)
			return !slices.Contains(wanted, kind)
		}))...)
	}
	return out
}

// cautions says what lets more in to m than n does, and what its address needs.
func (n *network) cautions(m *member) []core.DiffLine {
	h := n.view(m)
	var out []core.DiffLine
	switch mode := h.FirewallMode(); {
	case mode == mesh.FirewallOff:
		out = append(out, line(" ", "%s's firewall is off: every port of it can be reached through this network", m.name))
	case mode == mesh.FirewallUnmanaged && m.endpoint.IsValid():
		out = append(out, line(" ", "%s has no firewall Darkpanel manages: open %d/udp yourself, and every port it leaves open can be reached", m.name, m.port))
	case mode == mesh.FirewallUnmanaged:
		out = append(out, line(" ", "%s has no firewall Darkpanel manages: every port it leaves open can be reached", m.name))
	}
	if d := m.observed.Docker; d == mesh.DockerPresent || d == mesh.DockerSilent {
		out = append(out, line(" ", "%s runs Docker: private addresses, this network's too, may reach published container ports as set on the Docker tab", m.name))
	}
	return append(out, passedOn(m)...)
}

// passedOn says that the address of m is that of a router or provider in front
// of it, where that is so.
func passedOn(m *member) []core.DiffLine {
	if m.endpointKind() != mesh.EndpointSeen {
		return nil
	}
	return []core.DiffLine{line(" ", "%s is reached at %s, which is on none of its interfaces: this works only if its router or provider passes %d/udp on",
		m.name, m.endpoint.Addr(), m.endpoint.Port())}
}

// lines are what the plan says of the hosts that are added.
func (a *addition) lines() []core.DiffLine {
	var out, ports, cautions []core.DiffLine
	var members []*member
	for _, j := range a.joiners {
		members = append(members, j.member)
		out = append(out, line("+", "%s in %s: %s, %s", j.name, a.name, j.address, where(j.endpoint)))
		if j.port != a.port {
			ports = append(ports, line(" ", "%s", strings.TrimSpace(fmt.Sprintf("%s listens on %d/udp: %d/udp is in use there %s", j.name, j.port, a.port, j.busy))))
		}
		cautions = append(cautions, a.cautions(j.member)...)
	}
	return slices.Concat(out, a.newRules(members), ports, cautions, a.apart())
}

// apart names the pairs with a new host that do not reach each other.
func (a *addition) apart() []core.DiffLine {
	var out []core.DiffLine
	views, more := a.views(), 0
	for i, h := range views {
		for k, o := range views[i+1:] {
			if !a.added(a.members[i]) && !a.added(a.members[i+1+k]) {
				continue
			}
			var why string
			switch {
			case !h.Endpoint.IsValid() && !o.Endpoint.IsValid():
				why = "cannot reach each other: neither has an address"
			case h.ReadAt.IsZero() || o.ReadAt.IsZero() || !mesh.Apart(h, o):
				continue
			case h.Endpoint.IsValid() && o.Endpoint.IsValid():
				why = "may not reach each other: their addresses are private and in different networks"
			default:
				why = "may not reach each other: the one address they have is private, and the other host is not in its network"
			}
			if len(out) == maxApart {
				more++
				continue
			}
			out = append(out, line(" ", "%s and %s %s", h.Name, o.Name, why))
		}
	}
	if more > 0 {
		out = append(out, line(" ", "and %s", mesh.Count(more, "more pair")))
	}
	return out
}

func (a *addition) added(m *member) bool {
	return slices.ContainsFunc(a.joiners, func(j *joiner) bool { return j.member == m })
}

// keeps says why h does not drop at once what it shall drop, empty when it
// does.
func (h host) keeps(what string) string {
	switch {
	case h.revoked():
		return fmt.Sprintf("%s is revoked and %s until Darkpanel is uninstalled there", h.name, what)
	case !h.online:
		return fmt.Sprintf("%s is offline and %s until it is back", h.name, what)
	case h.needs() == mesh.MemberOld:
		return fmt.Sprintf("%s has an old agent and %s until that is updated", h.name, what)
	case h.needs() == mesh.MemberOff:
		return fmt.Sprintf("%s has WireGuard turned off and %s until it is on again", h.name, what)
	case h.silent() != "":
		return fmt.Sprintf("%s does not answer and %s until it does", h.name, what)
	}
	return ""
}

const keepsInterface = "keeps the interface"

// leaving says what the end of a host means for its networks, in the plans of
// core.host.revoke and core.host.delete.
func leaving(ctx context.Context, q querier, hostID string, deleted bool) ([]string, error) {
	f, err := read(ctx, q, "n.id IN (SELECT network_id FROM wireguard_members WHERE host_id = ?)", hostID)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, n := range f.networks {
		m := n.member(hostID)
		if m == nil || m.local && !deleted {
			continue
		}
		devices, last := n.devicesOf(hostID)
		text := fmt.Sprintf("it is cut out of the WireGuard network %s within a minute", n.name)
		if deleted {
			text, devices = "it leaves the WireGuard network "+n.name, last
		}
		if len(devices) > 0 {
			verb := map[bool]string{false: "reach it no longer", true: "go with it"}[deleted]
			if len(devices) == 1 {
				verb = map[bool]string{false: "reaches it no longer", true: "goes with it"}[deleted]
			}
			text += fmt.Sprintf("%s %s %s", map[bool]string{false: ";", true: ", and"}[deleted], mesh.List(devices), verb)
		}
		out = append(out, text)
	}
	return out, nil
}

// restored says what the restore of a backup of that time means for the
// networks, whose hosts went on without this controller.
func restored(ctx context.Context, q querier, at time.Time) ([]string, error) {
	f, err := read(ctx, q, everything)
	if err != nil || len(f.networks) == 0 {
		return nil, err
	}
	all := make([]string, len(f.networks))
	for i, n := range f.networks {
		all[i] = n.name
	}
	what := "The WireGuard networks " + mesh.List(all) + " go"
	if len(all) == 1 {
		what = "The WireGuard network " + all[0] + " goes"
	}
	return []string{what + " back to the backup of " + at.UTC().Format("2006-01-02 15:04 UTC") + ". " +
		"Hosts and devices that were added since are cut off within a minute of the release: add them again, in the order of that time and a device with its public key, " +
		"so that its configuration still fits. Those that were removed since are let in again: remove them once more."}, nil
}
