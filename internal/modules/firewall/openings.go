package firewall

import (
	"fmt"
	"net/netip"
	"slices"
	"strconv"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/modules/firewall/exposure"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/modules/firewall/model"
	"github.com/darkraise/darkpanel/internal/platform/netfilter"
)

// opening is a published port that somebody on another host gets in to.
type opening struct {
	container dockerfw.Container
	port      dockerfw.Published
	to        []netip.Addr // an address of each group that gets in
	// routed is false for what docker-proxy serves for a container without an address
	// of the family: UFW decides about that as about a port of the host, whatever
	// becomes of Darkpanel's table.
	routed bool
}

func routedOnly(open []opening) []opening {
	return slices.DeleteFunc(slices.Clone(open), func(o opening) bool { return !o.routed })
}

func (o opening) String() string {
	port := strconv.Itoa(int(o.port.HostPort))
	if a := o.port.HostAddr.Unmap(); !a.IsUnspecified() {
		port = netip.AddrPortFrom(a, o.port.HostPort).String()
	}
	return "port " + port + "/" + o.port.Proto + " of " + o.container.Name
}

// openings lists the published ports of the containers of in that the loaded rules of
// in let somebody in to. Beside a rule that nobody can evaluate, a port counts that a
// manual route rule is there for.
func openings(in exposureInput) []opening {
	inputs, _ := exposureInputs(in)
	allows := slices.DeleteFunc(manualRoutes(in.cfg), func(r model.Rule) bool { return !letsIn(r) })
	var out []opening
	for _, c := range in.st.facts.Containers {
		for _, p := range c.Ports {
			v4 := p.HostAddr.Unmap().Is4()
			if !p.HostAddr.IsValid() || p.HostAddr.IsLoopback() {
				continue
			}
			to, unsure := exposure.Reaching(inputs[familyIndex(v4)], targetOf(p), nil)
			if to == nil && slices.ContainsFunc(allows, func(r model.Rule) bool { return xvFits(r, c, p) }) {
				to = unsure
			}
			if to != nil {
				out = append(out, opening{c, p, to, xvHasAddress(c, v4)})
			}
		}
	}
	return out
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

// manualRoutes are the route rules of UFW's that somebody made by hand.
func manualRoutes(cfg fwstate.Config) []model.Rule {
	return slices.DeleteFunc(model.Merge(cfg.Rules4, cfg.Rules6), func(r model.Rule) bool {
		return r.Origin != model.OriginManual || r.Direction != model.DirRoute || r.Raw != ""
	})
}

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

// closedPorts says which of the open ports are no longer open to all who get in now,
// once Darkpanel's table is loaded with text. The private ranges get in with it, too.
func closedPorts(in exposureInput, open []opening, text []byte) []core.DiffLine {
	was, _ := exposureInputs(in)
	in.cur.NFT = withGateText(in.cur.NFT, text)
	now, _ := exposureInputs(in)
	var named []netip.Addr
	for _, r := range in.st.rows {
		if r.From.IsValid() {
			named = append(named, r.From.Addr())
		}
	}
	var out []core.DiffLine
	for _, o := range open {
		i, t := familyIndex(o.port.HostAddr.Unmap().Is4()), targetOf(o.port)
		more, _ := exposure.Reaching(was[i], t, named)
		who := slices.DeleteFunc(slices.Concat(o.to, more), func(a netip.Addr) bool {
			return slices.ContainsFunc(in.st.cfg.Settings.PrivateSources, func(p netip.Prefix) bool { return p.Contains(a) })
		})
		to, unsure := exposure.Reaching(now[i], t, who)
		left := len(to) + len(unsure)
		line := core.DiffLine{Op: " ", Text: o.String() + " closes: a rule of UFW opens it now, and no container rule allows it"}
		if left > 0 {
			line.Text = o.String() + " stays open only to those whom container rules allow: a rule of UFW opens it to more now"
		}
		if left < len(who) && !slices.Contains(out, line) {
			out = append(out, line)
		}
	}
	return out
}

// openAfterwards says which published ports UFW's own rules open once Darkpanel's
// table is gone. It takes them from Docker's loaded tables, because turning the
// integration off does not wait for the daemon.
func (f fw) openAfterwards(cfg fwstate.Config, cur fwstate.Loaded, st dockerState) ([]core.DiffLine, error) {
	in := exposureInput{cfg: cfg, cur: cur, st: st}
	in.st.facts = loadedFacts(cur.NFT)
	in.cur.NFT = withGateText(cur.NFT, nil)
	if _, err := f.exposureNet(&in); err != nil {
		return nil, fmt.Errorf("firewall: %w", err)
	}
	var out []core.DiffLine
	for _, o := range routedOnly(openings(in)) {
		line := core.DiffLine{Op: " ", Text: "but " + o.String() + " is open then: a rule of UFW lets it in"}
		if !slices.Contains(out, line) {
			out = append(out, line)
		}
	}
	return out, nil
}

// loadedFacts are the containers with a published port as Docker's nftables tables
// show them, each port on its own and with the container's address for a name.
func loadedFacts(nft *fwstate.DockerNFT) dockerfw.Facts {
	var facts dockerfw.Facts
	if nft == nil {
		return facts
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
	return facts
}
