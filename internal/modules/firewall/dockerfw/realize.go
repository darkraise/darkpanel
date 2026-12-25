package dockerfw

import (
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/darkraise/darkpanel/internal/modules/firewall/model"
)

// Realized is what a set of container rules needs against the running
// containers: the input of the Docker block and the tagged UFW rules.
type Realized struct {
	Block BlockInput   // CustomBridges and Settings filled
	Rules []model.Rule // the tagged UFW rules, in the order UFW must hold them; ID empty
}

// rzGroup holds the rows of one binding, each list in row ID order.
type rzGroup struct {
	binding     Binding
	allow, deny []ContainerRule
}

// Realize computes the block input and the UFW rules the container rules need
// against facts. It is pure and its output does not depend on the order of
// rows or on the order in which the facts list equal entries: the block, the
// rule operations and reconcile compare it byte for byte between passes.
func Realize(rows []ContainerRule, facts Facts, s Settings) Realized {
	out := Realized{Block: BlockInput{CustomBridges: rzCustomBridges(facts.Networks), Settings: s}}

	var generated []model.Rule
	seen := map[model.Rule]bool{}
	add := func(r model.Rule) {
		r = r.Normalize()
		key := r
		key.Comment = ""
		if !seen[key] {
			seen[key] = true
			generated = append(generated, r)
		}
	}

	// refused goes in front of the lines of every binding.
	var refused []BindingLine
	groups := rzGroups(rows)
	for _, g := range groups {
		b := g.binding
		lines, shared := 0, false
		for _, c := range facts.Containers {
			if !b.Selects(c.Name, c.Project, c.Service) {
				continue
			}
			ports, published := rzContainerPorts(b, c)
			for i, v6 := range [2]bool{false, true} {
				if !published[i] {
					continue
				}
				allow, deny := rzApplying(g.allow, v6), rzApplying(g.deny, v6)
				opened := rzOpenedBeside(groups, g, c, v6)
				if len(allow) == 0 && len(opened) == 0 {
					continue
				}
				family := model.FamilyV4
				if v6 {
					family = model.FamilyV6
				}
				rules := slices.Concat(rzUndenied(allow, deny), deny)
				targets := rzTargets(c, v6)
				if len(targets) == 0 {
					to := "any"
					if b.HostAddr.IsValid() {
						to = b.HostAddr.String()
					}
					for _, row := range rules {
						add(rzRule(b, row, model.DirIn, "", to, b.HostPort, family))
					}
					continue
				}
				for _, t := range targets {
					line := BindingLine{
						Proto: b.Proto, ContainerAddr: t.addr, ContainerPort: ports[i],
						HostAddr: b.HostAddr, HostPort: b.HostPort, Chain: b.Chain(),
					}
					if len(allow) > 0 {
						out.Block.Lines = append(out.Block.Lines, line)
						lines++
						shared = shared || slices.Contains(opened, ports[i])
					}
					for _, port := range opened {
						for _, row := range deny {
							line.ContainerPort, line.From, line.Chain = port, row.From, ChainDeny
							refused = append(refused, line)
						}
					}
					for _, row := range rules {
						add(rzRule(b, row, model.DirRoute, t.bridge, t.addr.String(), ports[i], family))
					}
				}
			}
		}
		if lines > 0 {
			chain := rzChain(g)
			chain.Shared = shared
			out.Block.Chains = append(out.Block.Chains, chain)
		}
	}
	out.Block.Lines = append(refused, out.Block.Lines...)

	var denyIn, allowIn, routeAllow, routeDeny []model.Rule
	for _, r := range generated {
		switch {
		case r.Direction == model.DirIn && r.Action == model.ActionDeny:
			denyIn = append(denyIn, r)
		case r.Direction == model.DirIn:
			allowIn = append(allowIn, r)
		case r.Action == model.ActionAllow:
			routeAllow = append(routeAllow, r)
		default:
			routeDeny = append(routeDeny, r)
		}
	}
	// UFW holds one rule for the same traffic. A forwarded packet has passed its own
	// binding's chain, which refuses what that binding denies, so what another one
	// allows wins here. docker-proxy's ports have UFW's rules alone.
	allowIn, routeDeny = rzWithout(allowIn, denyIn), rzWithout(routeDeny, routeAllow)
	out.Rules = slices.Concat(denyIn, rzMergeFamilies(allowIn), routeAllow, routeDeny)
	if len(out.Rules) == 0 {
		out.Rules = nil
	}
	return out
}

// rzCustomBridges lists the bridge interfaces of the bridge networks that the
// block's br-+ wildcard and docker0 do not already cover, sorted.
func rzCustomBridges(networks []Network) []string {
	var bridges []string
	for _, n := range networks {
		if n.Driver == "bridge" && n.Bridge != "" && n.Bridge != "docker0" && !strings.HasPrefix(n.Bridge, "br-") {
			bridges = append(bridges, n.Bridge)
		}
	}
	slices.Sort(bridges)
	return slices.Compact(bridges)
}

// bridgeNameRe is the shape of a bridge name the block can carry. The name
// goes into -i and -o matches as it is, where a '+' is iptables' wildcard and
// a space or '!' changes the rule, so only plain Linux names pass.
var bridgeNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,14}$`)

// PlainInterface reports whether name has that shape.
func PlainInterface(name string) bool { return bridgeNameRe.MatchString(name) }

// BadBridges describes each bridge network whose bridge name the block
// cannot carry, in the order of networks. Docker takes the name from the
// network's com.docker.network.bridge.name option, which it does not check.
func BadBridges(networks []Network) []string {
	var out []string
	for _, n := range networks {
		if n.Driver != "bridge" {
			continue
		}
		if br := Bridge(n); !bridgeNameRe.MatchString(br) {
			out = append(out, fmt.Sprintf("network %s: bridge name %q is not a plain interface name of at most 15 letters, digits, '_', '-' or '.'", n.Name, br))
		}
	}
	return out
}

// BadForeignBridges describes each bridge named br-* of another program that the gate
// would take for one of Docker's, because it cannot name it.
func BadForeignBridges(interfaces []string, networks []Network) []string {
	var out []string
	for _, name := range ForeignBridges(interfaces, networks) {
		if !bridgeNameRe.MatchString(name) {
			out = append(out, fmt.Sprintf("interface %q is not Docker's, and Darkpanel's table would take it for Docker's: its name has other characters than letters, digits, '_', '-' and '.'", name))
		}
	}
	return out
}

// rzGroups groups the allow and deny rows by binding. The groups follow the
// smallest row ID of each; rows of another kind are ignored.
func rzGroups(rows []ContainerRule) []*rzGroup {
	sorted := slices.Clone(rows)
	slices.SortStableFunc(sorted, func(a, b ContainerRule) int { return strings.Compare(a.ID, b.ID) })
	var groups []*rzGroup
	byID := map[string]*rzGroup{}
	for _, r := range sorted {
		if r.Kind != Allow && r.Kind != Deny {
			continue
		}
		id := r.Binding.ID()
		g := byID[id]
		if g == nil {
			g = &rzGroup{binding: r.Binding}
			byID[id] = g
			groups = append(groups, g)
		}
		if r.Kind == Allow {
			g.allow = append(g.allow, r)
		} else {
			g.deny = append(g.deny, r)
		}
	}
	return groups
}

func rzIs6(a netip.Addr) bool { return !a.Is4() }

// rzContainerPorts returns, per family (IPv4 then IPv6), the container port
// the binding's host port maps to and whether the container publishes it on
// the binding's host address in that family. The first matching entry wins.
func rzContainerPorts(b Binding, c Container) (ports [2]uint16, published [2]bool) {
	for _, p := range c.Ports {
		if p.HostPort != b.HostPort || p.Proto != b.Proto {
			continue
		}
		v6 := rzIs6(p.HostAddr)
		if b.HostAddr.IsValid() {
			v6 = rzIs6(b.HostAddr)
			unspecified := netip.IPv4Unspecified()
			if v6 {
				unspecified = netip.IPv6Unspecified()
			}
			if p.HostAddr != b.HostAddr && p.HostAddr != unspecified {
				continue
			}
		}
		i := 0
		if v6 {
			i = 1
		}
		if !published[i] {
			published[i] = true
			ports[i] = p.ContainerPort
		}
	}
	return ports, published
}

// rzApplying returns the rows that apply to a family: a row without a source
// is for every family, otherwise it is for the family of its source.
func rzApplying(rows []ContainerRule, v6 bool) []ContainerRule {
	var out []ContainerRule
	for _, r := range rows {
		if !r.From.IsValid() || rzIs6(r.From.Addr()) == v6 {
			out = append(out, r)
		}
	}
	return out
}

// rzUndenied returns the allowances of one binding and family but those whose range it
// denies as a whole: they let nobody in, and UFW has one place for both.
func rzUndenied(allow, deny []ContainerRule) []ContainerRule {
	return slices.DeleteFunc(slices.Clone(allow), func(a ContainerRule) bool {
		return slices.ContainsFunc(deny, func(d ContainerRule) bool {
			return d.From == a.From || !a.From.IsValid() && d.From.Bits() == 0
		})
	})
}

// rzWithout returns rules without those for the same traffic as one of winners.
func rzWithout(rules, winners []model.Rule) []model.Rule {
	traffic := func(r model.Rule) model.Rule {
		r.Action, r.Comment = "", ""
		return r
	}
	taken := map[model.Rule]bool{}
	for _, r := range winners {
		taken[traffic(r)] = true
	}
	return slices.DeleteFunc(rules, func(r model.Rule) bool { return taken[traffic(r)] })
}

// rzTarget is a container's address on a bridge network.
type rzTarget struct {
	addr   netip.Addr
	bridge string
}

func rzTargets(c Container, v6 bool) []rzTarget {
	var out []rzTarget
	for _, e := range c.Endpoints {
		addr := e.Addr4
		if v6 {
			addr = e.Addr6
		}
		if addr.IsValid() && e.Bridge != "" {
			out = append(out, rzTarget{addr: addr, bridge: e.Bridge})
		}
	}
	return out
}

// rzRule builds the UFW rule of one container rule. A route rule leaves
// through bridge; an incoming rule passes an empty one.
func rzRule(b Binding, row ContainerRule, direction model.Direction, bridge, to string, port uint16, family model.Family) model.Rule {
	action := model.ActionAllow
	if row.Kind == Deny {
		action = model.ActionDeny
	}
	from := "any"
	if row.From.IsValid() {
		from = row.From.String()
	}
	return model.Rule{
		Action: action, Direction: direction, Proto: model.Proto(b.Proto),
		From: from, To: to, ToPort: strconv.Itoa(int(port)),
		OutIface: bridge, Family: family, Log: model.LogOff,
		Comment: LabelPrefix + row.ID, Origin: model.OriginDarkpanel,
	}
}

// rzChain is the binding's chain: every deny source, and every allow source
// unless one allow row admits any source, which makes the others redundant.
func rzChain(g *rzGroup) BindingChain {
	chain := BindingChain{Name: g.binding.Chain()}
	for _, r := range g.deny {
		chain.Deny = append(chain.Deny, r.From)
	}
	for _, r := range g.allow {
		if !r.From.IsValid() {
			chain.Allow = nil
			break
		}
		chain.Allow = append(chain.Allow, r.From)
	}
	return chain
}

// rzTogether reports whether a and b name one published port of c: by its name and by its
// Compose service, or at every host address and at one. They decide about it together
// then, as UFW's incoming rules do: whom one denies stays out, and whom another one allows
// gets in.
func rzTogether(a, b Binding, c Container) bool {
	return a.HostPort == b.HostPort && a.Proto == b.Proto && (a.HostAddr == b.HostAddr || !a.HostAddr.IsValid() || !b.HostAddr.IsValid()) &&
		a.Selects(c.Name, c.Project, c.Service) && b.Selects(c.Name, c.Project, c.Service)
}

// Together reports whether a and b are one binding, or name one port of a container that
// runs.
func Together(a, b Binding, facts Facts) bool {
	return a == b || slices.ContainsFunc(facts.Containers, func(c Container) bool { return rzTogether(a, b, c) })
}

// rzOpenedBeside returns the private ports of c, sorted, that other bindings than g's
// open to somebody of the family at g's host port.
func rzOpenedBeside(groups []*rzGroup, g *rzGroup, c Container, v6 bool) []uint16 {
	i := 0
	if v6 {
		i = 1
	}
	var out []uint16
	for _, o := range groups {
		if o == g || !rzTogether(o.binding, g.binding, c) || len(rzApplying(o.allow, v6)) == 0 {
			continue
		}
		if ports, published := rzContainerPorts(o.binding, c); published[i] {
			out = append(out, ports[i])
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// rzMergeFamilies joins an allow-in rule for IPv4 with the equal rule for
// IPv6 when both ends are any: UFW stores them as one rule for both families.
// The merged rule keeps the position of the IPv4 one.
func rzMergeFamilies(rules []model.Rule) []model.Rule {
	both := make([]bool, len(rules))
	dropped := make([]bool, len(rules))
	for i, r := range rules {
		if r.Family != model.FamilyV4 || r.From != "any" || r.To != "any" {
			continue
		}
		twin := r
		twin.Family = model.FamilyV6
		for j, o := range rules {
			if !dropped[j] && o == twin {
				both[i], dropped[j] = true, true
				break
			}
		}
	}
	var out []model.Rule
	for i, r := range rules {
		if dropped[i] {
			continue
		}
		if both[i] {
			r.Family = model.FamilyBoth
		}
		out = append(out, r)
	}
	return out
}
