package guard

import (
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/platform/netfilter"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
)

// translated returns the states after and before a change as the guard judges them
// beside rules of Docker's that could not be read. Which ports go to a container is
// then told by docker-proxy, which Docker starts for each, and where there is none by
// the lines of Darkpanel's table, those of the state itself first: a flow to such a
// port would otherwise be judged by UFW's rules for the host's own ports, which its
// packets never meet. A rule of Docker's own that is known still comes first.
func (f facts) translated(after fwstate.Loaded, before *fwstate.Loaded) (fwstate.Loaded, *fwstate.Loaded) {
	was := after
	if before != nil {
		was = *before
	}
	now, then := f.withoutUnread(after, was), f.withoutUnread(was, after)
	if before == nil {
		return now, nil
	}
	return now, &then
}

// withoutUnread is st without the parts of Docker's tables that are not known and
// with what stands for them. other is the other state of the change.
func (f facts) withoutUnread(st, other fwstate.Loaded) fwstate.Loaded {
	if st.NFT == nil {
		return st
	}
	n := *st.NFT
	for _, t := range []struct {
		docker     **netfilter.Table
		gate, then *netfilter.Table
		v6         bool
	}{{&n.Docker4, n.Gate4, gateOf(other, false), false}, {&n.Docker6, n.Gate6, gateOf(other, true), true}} {
		if *t.docker == nil {
			continue
		}
		table := **t.docker
		table.Chains = slices.Clone(table.Chains)
		// Docker's own filter does not change with a rule of Darkpanel's. Without the
		// one that lets a port in, its last would refuse the port.
		if unread(table, "filter-") {
			table.Chains = slices.DeleteFunc(table.Chains, func(c netfilter.Chain) bool { return strings.HasPrefix(c.Name, "filter-") })
		}
		if table.Incompatible != "" || unread(table, "nat-pre") || unread(table, fwstate.UnknownChain+"pre") {
			const chain = "nat-PREROUTING"
			if table.Chain(chain) == nil {
				table.Chains = append(table.Chains, netfilter.Chain{Name: chain, Builtin: true, Policy: "ACCEPT"})
			}
			c := table.Chain(chain)
			c.Rules = slices.Concat(c.Rules, f.proxied(t.v6), f.bindings(t.gate), f.bindings(t.then))
			table.Incompatible = ""
		}
		*t.docker = &table
	}
	st.NFT = &n
	return st
}

func gateOf(st fwstate.Loaded, v6 bool) *netfilter.Table {
	switch {
	case st.NFT == nil:
		return nil
	case v6:
		return st.NFT.Gate6
	}
	return st.NFT.Gate4
}

// unread reports whether a chain of t whose name begins with prefix, in whatever
// case, holds a rule that is not known.
func unread(t netfilter.Table, prefix string) bool {
	return slices.ContainsFunc(t.Chains, func(c netfilter.Chain) bool {
		return strings.HasPrefix(strings.ToLower(c.Name), prefix) && slices.ContainsFunc(c.Rules, netfilter.Rule.Opaque)
	})
}

// proxied are the translations of the ports that a docker-proxy holds for a container
// with an address of the family. One without serves the port itself.
func (f facts) proxied(v6 bool) []netfilter.Rule {
	var out []netfilter.Rule
	for _, so := range f.sockets {
		if so.Proto != netstat.ProtoTCP || so.State != netstat.StateListen || so.Local.Addr().Is6() != v6 {
			continue
		}
		for _, p := range so.Processes {
			if to, ok := relayTarget(f.cmdlines[p.PID].args); ok && p.Comm == dockerProxy && to.Addr().Is6() == v6 {
				out = append(out, f.translation("tcp", so.Local, to))
			}
		}
	}
	return out
}

// bindings are the translations that the lines of a gate go by.
func (f facts) bindings(gate *netfilter.Table) []netfilter.Rule {
	if gate == nil || gate.Chain("bindings") == nil {
		return nil
	}
	var out []netfilter.Rule
	for _, r := range gate.Chain("bindings").Rules {
		var addr netip.Addr
		var from, to uint64
		for _, m := range r.Matches {
			for _, o := range m.Options {
				switch o.Name {
				case "ctorigdst":
					addr, _ = netip.ParseAddr(o.Values[0])
				case "ctorigdstport":
					from, _ = strconv.ParseUint(o.Values[0], 10, 16)
				case "dports":
					to, _ = strconv.ParseUint(o.Values[0], 10, 16)
				}
			}
		}
		if r.Dest.Prefix.IsSingleIP() && from != 0 && to != 0 {
			out = append(out, f.translation(r.Proto.Name, netip.AddrPortFrom(addr, uint16(from)), netip.AddrPortFrom(r.Dest.Prefix.Addr(), uint16(to))))
		}
	}
	return out
}

// translation is the rule with which Docker sends what arrives for a port of the
// host, at one of its addresses or at all of them, to a container. What the
// container's own network sends is not translated.
func (f facts) translation(proto string, from, to netip.AddrPort) netfilter.Rule {
	option := func(module, name, value string) netfilter.Match {
		return netfilter.Match{Module: module, Options: []netfilter.Option{{Name: name, Values: []string{value}}}}
	}
	r := netfilter.Rule{Proto: netfilter.NameMatch{Name: proto},
		Matches: []netfilter.Match{option("addrtype", "dst-type", "LOCAL"), option("multiport", "dports", strconv.Itoa(int(from.Port())))},
		Target:  netfilter.Target{Name: "DNAT", Options: []netfilter.Option{{Name: "to-destination", Values: []string{to.String()}}}}}
	if a := from.Addr(); a.IsValid() && !a.IsUnspecified() {
		r.Dest.Prefix = netip.PrefixFrom(a, a.BitLen())
	}
	for _, i := range f.ifaces {
		if slices.ContainsFunc(i.Addrs, func(p netip.Prefix) bool { return p.Contains(to.Addr()) }) {
			r.In = netfilter.NameMatch{Name: i.Name, Neg: true}
		}
	}
	return r
}
