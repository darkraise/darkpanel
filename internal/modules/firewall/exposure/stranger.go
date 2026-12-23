package exposure

import (
	"net/netip"
	"slices"
	"strings"
	"sync"

	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/modules/firewall/eval"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/platform/netfilter"
	"github.com/darkraise/darkpanel/internal/platform/subnets"
)

// What happens to the first connection of a stranger, an address of the
// internet that no rule names.
const (
	StrangerOpen        = "open"        // let in at a public address
	StrangerInside      = "inside"      // let in at a private address that a default route leaves from: a router or the provider decides who gets that far
	StrangerUnknown     = "unknown"     // a rule cannot be evaluated
	StrangerRefused     = "refused"     // not let in
	StrangerUnreachable = "unreachable" // the port is bound to no address that the internet could reach
)

// Where the rule that decides about a stranger comes from.
const (
	OriginPolicy    = "policy"
	OriginUFW       = "ufw"
	OriginFramework = "ufw-framework"
	OriginDarkpanel = "darkpanel"
	OriginDocker    = "docker"
	OriginTailscale = "tailscale"
	OriginOther     = "other"
)

// The sources that packets from the internet carry are those of internet4
// without elsewhere4, and those of internet6.
var (
	internet4  = netip.MustParsePrefix("0.0.0.0/0")
	internet6  = netip.MustParsePrefix("2000::/3")
	elsewhere4 = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),
		netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("100.64.0.0/10"),
		netip.MustParsePrefix("127.0.0.0/8"),
		netip.MustParsePrefix("169.254.0.0/16"),
		netip.MustParsePrefix("172.16.0.0/12"),
		netip.MustParsePrefix("192.168.0.0/16"),
		netip.MustParsePrefix("224.0.0.0/3"),
	}
)

// stranger sets what happens to a stranger at the target, and whose rule
// decides it. A note names the rule that cannot be evaluated.
func (r *evRun) stranger(v *Verdict) {
	points, public := r.ways()
	switch {
	case len(points) == 0:
		v.Stranger = StrangerUnreachable
		return
	case r.in.Rules == nil:
		v.Stranger = StrangerUnknown
		return
	}
	res := r.admit(points)
	switch {
	case res.Verdict == fwstate.Unknown:
		v.Stranger, v.Note = StrangerUnknown, res.Reason
		return
	case res.Verdict != fwstate.Accept:
		v.Stranger = StrangerRefused
	case public:
		v.Stranger = StrangerOpen
	default:
		v.Stranger = StrangerInside
	}
	v.Origin = origin(res)
}

// ways returns where a stranger's packets for the target come in, which is at no
// interface whose sources leave strangers out, and at which address. public says
// that these addresses are. A private one that a default route leaves from
// counts for a port bound to it, because the provider may translate a public
// address to it, and for a port bound to every address only on a host without a
// public one in the family.
func (r *evRun) ways() (points []evPoint, public bool) {
	bound := r.t.Addr.IsValid() && !r.t.Addr.IsUnspecified()
	outside := slices.DeleteFunc(Outside(r.in.Ifaces), func(o Iface) bool {
		return o.Sources != nil && !slices.ContainsFunc(r.unnamed(r.srcs), func(a netip.Addr) bool { return receives(o.Sources, a) })
	})
	routed := slices.ContainsFunc(outside, func(o Iface) bool { return o.Default })
	var open, inside []evPoint
	for _, i := range r.in.Ifaces {
		if !i.Up {
			continue
		}
		// An address of lo, of a bridge or of another network behind the host
		// is reached through the interfaces that strangers come in by. Without
		// a default route nobody is known to send a container's network here.
		var from []Iface
		here := slices.ContainsFunc(outside, func(o Iface) bool { return o.Name == i.Name })
		switch {
		case here:
			from = []Iface{i}
		case routed || i.Loopback:
			from = outside
		}
		for _, a := range i.Addrs {
			switch {
			case a.Is4() != evIs4(r.in.Family) || bound && a != r.t.Addr:
			case subnets.Public(a):
				for _, o := range from {
					open = append(open, evPoint{iface: o.Name, dst: a, sources: o.Sources})
				}
			case i.Default && here && (!bound || a.Is4() && a.IsPrivate()):
				inside = append(inside, evPoint{iface: i.Name, dst: a, sources: i.Sources})
			}
		}
	}
	if len(open) > 0 {
		return open, true
	}
	return inside, false
}

// First is what the rules do with the first packet from src to t. It gets in
// when one of the interfaces of in lets it, and has no verdict when none
// receives it.
func First(in Input, t Target, src netip.Addr) fwstate.Result {
	r := newRun(in, t)
	return r.first(src, r.points(Class{Name: "internet"}))
}

// Stranger is what happens to a stranger at t, in the words of Verdict.Stranger.
// note says why it is unknown.
func Stranger(in Input, t Target) (word, note string) {
	r := newRun(in, t)
	var v Verdict
	r.stranger(&v)
	return v.Stranger, v.Note
}

// Reaching returns a function for the targets of one host, whose rules are gone
// through once. It returns those of srcs that the rules let in to t from another host,
// and those of which that cannot be told. For nil srcs it asks for strangers and for
// the groups of addresses that the rules tell apart; what there is no room to ask for
// cannot be told.
func Reaching(in Input) func(t Target, srcs []netip.Addr) (to, unsure []netip.Addr) {
	host := newRun(in, Target{})
	groups := sync.OnceValue(host.groups)
	return func(t Target, srcs []netip.Addr) (to, unsure []netip.Addr) {
		r := host
		r.t = t
		points := r.points(Class{Name: "internet"})
		for _, p := range r.points(Class{Name: "tailnet"}) {
			p.sources = []netip.Prefix{evTailscale(evIs4(in.Family))}
			points = append(points, p)
		}
		if len(points) == 0 {
			return nil, nil
		}
		if srcs == nil {
			srcs = groups()
		}
		srcs = slices.DeleteFunc(slices.Clone(srcs), func(a netip.Addr) bool { return a.Is4() != evIs4(in.Family) })
		if in.Rules == nil {
			return nil, srcs
		}
		if room := max(1, r.maxProbes/(len(points)*len(r.ports))); room < len(srcs) {
			srcs, unsure = srcs[:room], slices.Clone(srcs[room:])
		}
		for _, a := range srcs {
			switch r.first(a, points).Verdict {
			case fwstate.Accept:
				to = append(to, a)
			case fwstate.Unknown:
				unsure = append(unsure, a)
			}
		}
		return to, unsure
	}
}

// groups returns strangers and an address of each part of the networks that the rules
// or the interfaces name and that may get further than a stranger. A rule that only
// takes away, such as a ban, tells no more than one address that it does not name, so
// it splits a part only where such rules leave none.
func (r *evRun) groups() []netip.Addr {
	var named, bans []netip.Prefix
	for _, i := range r.in.Ifaces {
		if named = append(named, i.Sources...); i.Tailnet {
			named = append(named, evTailscale(evIs4(r.in.Family)))
		}
	}
	if r.in.Rules != nil {
		for _, table := range r.in.Rules.Tables {
			for _, c := range table.Chains {
				for _, ru := range c.Rules {
					if ru.Source.Prefix.Bits() <= 0 {
						continue
					}
					ban := ru.Source.Neg
					switch ru.Target.Name {
					case "LOG", "SNAT", "MASQUERADE":
						continue
					case "DROP", "REJECT":
						ban = !ban
					case "ACCEPT":
					default:
						ban = false
					}
					if ban {
						bans = append(bans, ru.Source.Prefix)
					} else {
						named = append(named, ru.Source.Prefix)
					}
				}
			}
		}
	}
	named = slices.DeleteFunc(named, func(p netip.Prefix) bool { return p.Addr().Is4() != evIs4(r.in.Family) })
	out := r.unnamed(r.srcs)
	seen := map[netip.Addr]bool{}
	for _, a := range out {
		seen[a] = true
	}
	add := func(a netip.Addr) {
		if !seen[a] {
			seen[a] = true
			out = append(out, a)
		}
	}
	never := evNever(evIs4(r.in.Family))
	free := Atoms(named, slices.Concat(never, bans), named)
	i := 0
	for _, part := range Atoms(named, never, named) {
		for i < len(free) && free[i].From.Less(part.From) {
			i++
		}
		if i < len(free) && free[i].From.Compare(part.To) <= 0 {
			add(free[i].From)
			continue
		}
		for _, a := range Atoms(part.Prefixes(), nil, bans) {
			add(a.From)
		}
	}
	return out
}

// admit is what the rules do with a stranger's first connection at points.
// When the rules name every address, each group they tell apart must get in.
func (r *evRun) admit(points []evPoint) fwstate.Result {
	srcs := r.unnamed(r.srcs)
	if len(srcs)*len(points)*len(r.ports) > r.maxProbes {
		return fwstate.Result{Verdict: fwstate.Unknown, Reason: evTooMany}
	}
	var out fwstate.Result
	for _, src := range srcs {
		res := r.first(src, points)
		switch {
		case res.Verdict == fwstate.Drop || res.Verdict == fwstate.Reject:
			return res
		case res.Verdict == fwstate.Unknown || out.Verdict == "":
			out = res
		}
	}
	return out
}

// first is what the rules do with the first connection from src. It gets in
// when one source port at one of the points does, and is undecided when none
// does but one cannot be decided. It has no verdict when src comes in at none.
func (r *evRun) first(src netip.Addr, points []evPoint) fwstate.Result {
	var out fwstate.Result
	for _, pt := range points {
		if !receives(pt.sources, src) {
			continue
		}
		for _, port := range r.ports {
			p := r.packet(src, port.From, pt)
			p.First = true
			res := eval.Evaluate(r.in.Rules, p, r.in.Route)
			switch {
			case res.Verdict == fwstate.Accept:
				return res
			case out.Verdict == "" || res.Verdict == fwstate.Unknown && out.Verdict != fwstate.Unknown:
				out = res
			}
		}
	}
	return out
}

// unnamed returns an address of the internet outside every one of named. When
// they hold it all, the widest networks among them count as naming nobody, one
// prefix length after the other, until the narrower ones leave somebody out:
// so a ban costs nothing beside a rule for each half of the internet. It then
// returns an address of each group that the widest divide the rest into. The
// admin's private ranges are not the internet, whatever they hold.
func (r *evRun) unnamed(named []netip.Prefix) []netip.Addr {
	space, elsewhere := internet6, r.in.Private
	if evIs4(r.in.Family) {
		space, elsewhere = internet4, slices.Concat(r.in.Private, elsewhere4)
	}
	for bits := space.Bits(); bits <= space.Addr().BitLen(); bits++ {
		var wide []netip.Prefix
		narrow := slices.Clone(elsewhere)
		for _, p := range named {
			if p.Bits() <= bits {
				wide = append(wide, p)
			} else {
				narrow = append(narrow, p)
			}
		}
		free := Atoms([]netip.Prefix{space}, narrow, wide)
		var out []netip.Addr
		for _, group := range Atoms([]netip.Prefix{space}, nil, wide) {
			i := slices.IndexFunc(free, func(a Range) bool { return group.From.Compare(a.From) <= 0 && a.From.Compare(group.To) <= 0 })
			if i >= 0 {
				out = append(out, free[i].From)
			}
		}
		if out != nil {
			return out
		}
	}
	return []netip.Addr{space.Addr()}
}

// origin says where the rule or the policy that ended a walk comes from.
func origin(res fwstate.Result) string {
	table, _, _ := strings.Cut(res.Decided, "/")
	chain := evChain(res.Decided)
	own, isUFW := strings.CutPrefix(chain, "ufw-")
	if !isUFW {
		own, isUFW = strings.CutPrefix(chain, "ufw6-")
	}
	part, _, _ := strings.Cut(own, "-")
	switch {
	case chain == "":
		return OriginPolicy
	case table == fwstate.GateTable:
		return OriginDarkpanel
	case table == fwstate.DockerTable:
		return OriginDocker
	case isUFW && part == "user":
		// The chain of a port that Darkpanel opens to a container ends in
		// UFW's chain of routed rules, where the container's rule stands.
		if slices.ContainsFunc(res.Trace, func(ref string) bool { return evInBlock(evChain(ref)) }) {
			return OriginDarkpanel
		}
		return OriginUFW
	case isUFW && (part == "track" || part == "reject" || part == "skip"):
		// UFW writes its default policy into these chains too.
		return OriginPolicy
	case isUFW:
		return OriginFramework
	case evInBlock(chain):
		return OriginDarkpanel
	case chain == "DOCKER", strings.HasPrefix(chain, "DOCKER-") && chain != dockerfw.ChainDockerUser:
		return OriginDocker
	case strings.HasPrefix(chain, "ts-"):
		return OriginTailscale
	}
	return OriginOther
}

// evChain is the chain of a rule's reference, "" for a policy.
func evChain(ref string) string {
	_, rest, _ := strings.Cut(ref, "/")
	chain, _, isRule := strings.Cut(rest, "#")
	if !isRule {
		return ""
	}
	return chain
}

// evInBlock reports whether chain is one of Darkpanel's Docker block, except
// DOCKER-USER: the block's rules there only return or jump, so a rule that
// decides in it was put there by hand.
func evInBlock(chain string) bool {
	return dockerfw.Owned(chain) && chain != dockerfw.ChainDockerUser
}

// Defaults is what the rules do with a stranger's packets that none of them
// names: to the highest port of the host that no rule names, and to another
// host of the internet, in and out by an interface with a default route. TCP
// and UDP are both asked, and the one that gets further counts.
func Defaults(in Input) Default {
	var dsts []netip.Prefix
	port := uint16(65535)
	if in.Rules != nil {
		dsts, port = evUnnamedTarget(in.Rules)
	}
	out := Default{Family: string(in.Family), In: StrangerUnreachable, Forward: StrangerRefused}
	for _, proto := range []string{"tcp", "udp"} {
		r := newRun(in, Target{Proto: proto, Port: port})
		var v Verdict
		r.stranger(&v)
		out.In = evFurther(out.In, v.Stranger)
		out.Forward = evFurther(out.Forward, r.forwarded(dsts))
	}
	return out
}

// evFurther returns the one of two words that lets a stranger get further.
func evFurther(a, b string) string {
	for _, w := range []string{StrangerOpen, StrangerInside, StrangerUnknown, StrangerRefused} {
		if a == w || b == w {
			return w
		}
	}
	return StrangerUnreachable
}

// evNoIface is an interface that no rule can name.
const evNoIface = "/"

// forwarded is what the rules do with a stranger's packet to a host of the
// internet that none of dsts names.
func (r *evRun) forwarded(dsts []netip.Prefix) string {
	if r.in.Rules == nil {
		return StrangerUnknown
	}
	dst := r.unnamed(dsts)[0]
	var points []evPoint
	for _, i := range r.in.Ifaces {
		if i.entry() && i.Default {
			points = append(points, evPoint{iface: i.Name, out: i.Name, dst: dst, sources: i.Sources})
		}
	}
	if points == nil {
		points = []evPoint{{iface: evNoIface, out: evNoIface, dst: dst}}
	}
	switch r.admit(points).Verdict {
	case fwstate.Accept:
		return StrangerOpen
	case fwstate.Unknown:
		return StrangerUnknown
	}
	return StrangerRefused
}

// evUnnamedTarget returns the destinations that rules of rs name and the
// highest port that none names, the highest of all when they name every one.
func evUnnamedTarget(rs *netfilter.Ruleset) ([]netip.Prefix, uint16) {
	var dsts []netip.Prefix
	var ports []PortRange
	for _, t := range rs.Tables {
		for _, c := range t.Chains {
			for _, ru := range c.Rules {
				if ru.Dest.Prefix.IsValid() {
					dsts = append(dsts, ru.Dest.Prefix)
				}
				for _, m := range ru.Matches {
					for _, o := range m.Options {
						switch o.Name {
						case "dport", "dports", "ctorigdstport":
							if len(o.Values) > 0 {
								ports = append(ports, ptPortRanges(o.Values[0])...)
							}
						}
					}
				}
			}
		}
	}
	for _, a := range slices.Backward(PortAtoms(ports)) {
		if !slices.ContainsFunc(ports, func(p PortRange) bool { return p.From <= a.From && a.From <= p.To }) {
			return dsts, a.To
		}
	}
	return dsts, 65535
}
