package firewall

import (
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/modules/firewall/exposure"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/modules/firewall/model"
	"github.com/darkraise/darkpanel/internal/platform/netfilter"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
)

// opening is a published port that somebody on another host gets in to, or may get
// in to.
type opening struct {
	container dockerfw.Container
	port      dockerfw.Published
	to        []netip.Addr // an address of each group that gets in, nil when nobody is known to
	unsure    []netip.Addr // of each group of which that cannot be told
	// routed is false for what docker-proxy serves for a container without an address
	// of the family: UFW decides about that as about a port of the host, whatever
	// becomes of Darkpanel's table.
	routed bool
}

func (o opening) String() string {
	port := strconv.Itoa(int(o.port.HostPort))
	addr := o.port.HostAddr.Unmap()
	if !addr.IsUnspecified() {
		port = netip.AddrPortFrom(addr, o.port.HostPort).String()
	}
	text := "port " + port + "/" + o.port.Proto + " of " + o.container.Name
	switch {
	case o.routed || !addr.IsUnspecified():
	case addr.Is4():
		text += " over IPv4"
	default:
		text += " over IPv6"
	}
	return text
}

// reachingOf is exposure.Reaching for the loaded rules of in, for IPv4 and IPv6.
func reachingOf(in exposureInput) (out [2]func(exposure.Target, []netip.Addr) (to, unsure []netip.Addr)) {
	inputs, _ := exposureInputs(in)
	for i := range inputs {
		out[i] = exposure.Reaching(inputs[i])
	}
	return out
}

// openings lists the published ports of the containers of in that the loaded rules of
// in let somebody in to, and those of which that cannot be told.
func openings(in exposureInput) []opening {
	reaching := reachingOf(in)
	var out []opening
	for _, c := range in.st.facts.Containers {
		for _, p := range c.Ports {
			v4 := p.HostAddr.Unmap().Is4()
			if !p.HostAddr.IsValid() || p.HostAddr.IsLoopback() {
				continue
			}
			to, unsure := reaching[familyIndex(v4)](targetOf(p), nil)
			if len(to)+len(unsure) == 0 {
				continue
			}
			o := opening{container: c, port: p, routed: xvHasAddress(c, v4)}
			// Those whom Darkpanel's rules for the port name are asked for as well: no
			// loaded rule needs to name them.
			named := []netip.Addr{}
			for _, r := range in.st.rows {
				if r.From.IsValid() && binds(r, o) && !slices.Contains(named, r.From.Addr()) {
					named = append(named, r.From.Addr())
				}
			}
			more, unknown := reaching[familyIndex(v4)](targetOf(p), named)
			o.to, o.unsure = append(to, more...), append(unsure, unknown...)
			out = append(out, o)
		}
	}
	return out
}

// openingsPast are the openings of in to somebody whom Darkpanel's container rules do
// not let in.
func openingsPast(in exposureInput) []opening {
	var out []opening
	for _, o := range openings(in) {
		allowed := func(a netip.Addr) bool { return in.st.allows(o, a) }
		o.to, o.unsure = slices.DeleteFunc(o.to, allowed), slices.DeleteFunc(o.unsure, allowed)
		if len(o.to) == 0 {
			o.to = nil
		}
		if len(o.to)+len(o.unsure) > 0 {
			out = append(out, o)
		}
	}
	return out
}

// allows reports whether Darkpanel's rules let the address a in to the port of o.
func (st dockerState) allows(o opening, a netip.Addr) bool {
	if holds(st.cfg.Settings.PrivateSources, a) {
		return true
	}
	allowed := false
	for _, r := range st.rows {
		if !binds(r, o) || r.From.IsValid() && !r.From.Contains(a) {
			continue
		}
		if r.Kind == dockerfw.Deny {
			return false
		}
		allowed = true
	}
	return allowed
}

// binds reports whether r is a rule for the port of o.
func binds(r dockerfw.ContainerRule, o opening) bool {
	return r.Binding.Selects(o.container.Name, o.container.Project, o.container.Service) && r.Binding.Publishes(o.port)
}

func holds(nets []netip.Prefix, a netip.Addr) bool {
	return slices.ContainsFunc(nets, func(p netip.Prefix) bool { return p.Contains(a) })
}

func targetOf(p dockerfw.Published) exposure.Target {
	return exposure.Target{Proto: p.Proto, Addr: p.HostAddr.Unmap(), Port: p.HostPort}
}

func familyIndex(v4 bool) int {
	if v4 {
		return 0
	}
	return 1
}

// ufwAlone reports whether UFW's own rules decide about published ports on a host
// whose Docker uses nftables: Darkpanel's table is not there, and UFW does not let
// routed traffic pass by default.
func ufwAlone(cur fwstate.Loaded) bool { return !gateIsLoaded(cur.NFT) && !routedPasses(cur) }

func letsIn(r model.Rule) bool { return r.Action == model.ActionAllow || r.Action == model.ActionLimit }

// routesToContainers sorts the manual route rules that concern containers by what they
// do about published ports. Denials close one: always on a host whose Docker uses
// nftables (nft), because UFW's routed rules come before its line for what Darkpanel's
// table allows, and with iptables where they stand before Darkpanel's own rule for the
// port. Allowances open one of open. The rest, idle, names an address in a Docker
// network and does nothing until such a rule of Darkpanel's is there.
func routesToContainers(cfg fwstate.Config, facts dockerfw.Facts, nft bool, open []opening) (idle, denials, allowances []model.Rule) {
	// The order of the rules is that of a family's own file.
	files := [2][]model.Rule{model.Merge(cfg.Rules4, nil), model.Merge(nil, cfg.Rules6)}
	for _, r := range model.Merge(cfg.Rules4, cfg.Rules6) {
		if r.Origin != model.OriginManual || r.Direction != model.DirRoute || r.Raw != "" {
			continue
		}
		closes, bound := false, false
		for _, c := range facts.Containers {
			for _, p := range c.Ports {
				if !xvFits(r, c, p) {
					continue
				}
				closes = closes || nft
				before := false
				for _, other := range files[familyIndex(p.HostAddr.Unmap().Is4())] {
					same := other
					same.ID, same.Family = r.ID, r.Family
					switch {
					case other.Origin == model.OriginDarkpanel && other.Direction == model.DirRoute && letsIn(other) && xvFits(other, c, p):
						closes, bound = closes || before, true
					case same == r:
						before = true
					}
				}
			}
		}
		switch {
		case !letsIn(r) && closes:
			denials = append(denials, r)
		case letsIn(r) && slices.ContainsFunc(open, func(o opening) bool { return xvFits(r, o.container, o.port) }):
			allowances = append(allowances, r)
		case !bound && xvInNetwork(r, facts):
			idle = append(idle, r)
		}
	}
	return idle, denials, allowances
}

// manualRoutes is routesToContainers for the host of st. A rule that has the place of one
// of Darkpanel's decides about the port, although no rule of Darkpanel's is there.
func manualRoutes(cfg fwstate.Config, st dockerState, nft bool) (idle, denials, allowances []model.Rule) {
	idle, denials, allowances = routesToContainers(cfg, st.facts, nft, st.seen.open)
	if !st.cfg.Enabled || nft { // with nftables Darkpanel has no routed rules in UFW
		return idle, denials, allowances
	}
	_, held, _ := besideOthers(cfg, realizedRules(st), nil)
	idle = slices.DeleteFunc(idle, func(r model.Rule) bool {
		has := slices.ContainsFunc(held, func(h dockerfw.Held) bool { return h.By == r })
		if has && !letsIn(r) {
			denials = append(denials, r)
		}
		return has
	})
	return idle, denials, allowances
}

// What a manual route rule does for a container's port where Docker uses nftables.
func opensText(r model.Rule) string {
	return ruleText(r) + ": opens a container's port" + whom(r) + " while Darkpanel's table for Docker is not loaded"
}

func closesText(r model.Rule) string {
	return ruleText(r) + ": closes a container's port" + whom(r) + ", whatever Darkpanel allows"
}

// whom says for whom alone a rule counts, "" for everybody.
func whom(r model.Rule) string {
	who, in := "everybody", ""
	if r.From != model.Any {
		who = r.From
	}
	if r.InIface != "" {
		in = " on " + r.InIface
	}
	if who+in == "everybody" {
		return ""
	}
	return " for " + who + in
}

const mayBeOpen = " may be open: a rule there cannot be evaluated"

// closedPorts says which of the open ports are no longer open to all who get in now,
// once Darkpanel's table is loaded with text, and of which that cannot be told. The
// private ranges get in with it, too.
func closedPorts(in exposureInput, open []opening, text []byte) []core.DiffLine {
	in.cur.NFT = withGateText(in.cur.NFT, text)
	now := reachingOf(in)
	var out []core.DiffLine
	for _, o := range open {
		who := slices.DeleteFunc(slices.Concat(o.to, o.unsure), func(a netip.Addr) bool { return holds(in.st.cfg.Settings.PrivateSources, a) })
		if len(who) == 0 {
			continue
		}
		to, unsure := now[familyIndex(o.port.HostAddr.Unmap().Is4())](targetOf(o.port), who)
		text := o.String()
		switch {
		case len(unsure) > 0:
			text += mayBeOpen
		case len(to) == len(who):
			continue
		case o.to == nil:
			text += " closes, if it is open now: a rule there cannot be evaluated"
		case len(to) > 0:
			text += " stays open only to those whom container rules allow: a rule of UFW opens it to more now"
		default:
			text += " closes: a rule of UFW opens it now, and no container rule allows it"
		}
		if line := (core.DiffLine{Op: " ", Text: text}); !slices.Contains(out, line) {
			out = append(out, line)
		}
	}
	return out
}

// openAfterwards are the published ports that UFW's own rules open, or may open, once
// Darkpanel's table is gone from the loaded state after. It takes them from Docker's
// loaded tables and from the sockets of docker-proxy, because neither turning the
// integration off nor an uninstall waits for the daemon. partly is true when not all of
// these could be read.
func (f fw) openAfterwards(cfg fwstate.Config, after fwstate.Loaded, st dockerState) (open []opening, partly bool, err error) {
	sockets, err := f.d.sockets()
	if err != nil {
		return nil, false, fmt.Errorf("firewall: read the sockets: %w", err)
	}
	in := exposureInput{cfg: cfg, cur: after, st: st}
	in.st.facts = loadedFacts(after.NFT, sockets)
	in.cur.NFT = withGateText(after.NFT, nil)
	if _, err := f.exposureNet(&in); err != nil {
		return nil, false, fmt.Errorf("firewall: %w", err)
	}
	unknown, unlisted := after.NFT.Unread()
	return openings(in), len(unknown)+len(unlisted) > 0, nil
}

// openThen is what the plan of turning the integration off says about them.
func openThen(open []opening, partly bool) []core.DiffLine {
	var out []core.DiffLine
	add := func(text string) {
		if line := (core.DiffLine{Op: " ", Text: text}); !slices.Contains(out, line) {
			out = append(out, line)
		}
	}
	for _, o := range open {
		if o.to != nil {
			add("but " + o.String() + " is open then: a rule of UFW lets it in")
		} else {
			add("but " + o.String() + mayBeOpen)
		}
	}
	if partly {
		add("but further ports may be open then: not all of Docker's rules could be read")
	}
	return out
}

// butFor is the exception that they make from a sentence that says ports are closed.
func butFor(open []opening, partly bool) string {
	sure, maybe := openingTexts(open)
	if partly {
		maybe = append(maybe, "others (not all of Docker's rules could be read)")
	}
	switch text := " but for " + strings.Join(sure, ", "); {
	case len(sure)+len(maybe) == 0:
		return ""
	case len(maybe) == 0:
		return text
	case len(sure) > 0:
		return text + ", and perhaps " + strings.Join(maybe, " or ")
	}
	return ", but perhaps not " + strings.Join(maybe, " or ")
}

// loadedFacts are the containers with a published port as Docker's nftables tables
// show them, each port on its own and with the container's address for a name, and the
// ports that docker-proxy alone serves.
func loadedFacts(nft *fwstate.DockerNFT, sockets []netstat.Socket) dockerfw.Facts {
	var facts dockerfw.Facts
	if nft == nil {
		nft = &fwstate.DockerNFT{}
	}
	for _, t := range []*netfilter.Table{nft.Docker4, nft.Docker6} {
		if t == nil {
			continue
		}
		for _, c := range t.Chains {
			for _, r := range c.Rules {
				if r.Opaque() || r.Target.Name != "DNAT" {
					continue
				}
				to, err := netip.ParseAddrPort(r.Target.Options[0].Values[0])
				if err != nil {
					continue
				}
				p := dockerfw.Published{HostAddr: netip.IPv6Unspecified(), ContainerPort: to.Port(), Proto: r.Proto.Name}
				e := dockerfw.Endpoint{Bridge: r.In.Name, Addr6: to.Addr()}
				if to.Addr().Is4() {
					p.HostAddr, e.Addr4, e.Addr6 = netip.IPv4Unspecified(), to.Addr(), netip.Addr{}
				}
				if r.Dest.Prefix.IsValid() && !r.Dest.Neg {
					p.HostAddr = r.Dest.Prefix.Addr()
				}
				for _, m := range r.Matches {
					if m.Module == "multiport" {
						port, _ := strconv.ParseUint(m.Options[0].Values[0], 10, 16)
						p.HostPort = uint16(port)
					}
				}
				facts.Containers = append(facts.Containers, dockerfw.Container{Name: to.Addr().String(), Ports: []dockerfw.Published{p}, Endpoints: []dockerfw.Endpoint{e}})
				if r.In.Neg && !slices.ContainsFunc(facts.Networks, func(n dockerfw.Network) bool { return n.Bridge == r.In.Name }) {
					facts.Networks = append(facts.Networks, dockerfw.Network{Driver: "bridge", Bridge: r.In.Name})
				}
			}
		}
	}
	for _, s := range sockets {
		if !s.Listening() || !slices.ContainsFunc(s.Processes, func(p netstat.Process) bool { return p.Comm == xvDockerProxy }) {
			continue
		}
		p := dockerfw.Published{HostAddr: s.Local.Addr().Unmap(), HostPort: s.Local.Port(), Proto: string(s.Proto)}
		if !slices.ContainsFunc(facts.Containers, func(c dockerfw.Container) bool {
			q := c.Ports[0]
			return q.HostAddr == p.HostAddr && q.HostPort == p.HostPort && q.Proto == p.Proto
		}) {
			facts.Containers = append(facts.Containers, dockerfw.Container{Name: xvDockerProxy, Ports: []dockerfw.Published{p}})
		}
	}
	return facts
}
