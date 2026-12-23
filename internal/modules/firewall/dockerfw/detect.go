package dockerfw

import (
	"cmp"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/darkraise/darkpanel/internal/lazyregexp"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/platform/netfilter"
)

// Detection is what the host shows about Docker and UFW that decides whether
// the integration is supported.
type Detection struct {
	Version       string // daemon ServerVersion
	Driver        string // FirewallBackend.Driver, "iptables" when absent
	DockerVariant string // "nft" | "legacy" | "" (neither holds DOCKER-USER and DOCKER-FORWARD) | "both"; "" where Docker uses nftables
	UFWVariant    string
	RawProtection bool

	// What counts where Docker uses nftables, or would.
	SetIn     string // the file that names the backend, "" when none does
	Swarm     bool
	RulesOff  string // the file that has Docker write no rules ("iptables": false), "" when it writes them
	NoNFT     bool   // the program nft is missing
	MarkInUse string // the first rule that is not Darkpanel's and uses GateMark, "" for none
}

// Unsupported returns the reasons the integration cannot manage this host, in
// a fixed order. An empty result means the host is supported.
func Unsupported(d Detection) []string {
	var reasons []string
	if d.Driver != string(BackendIPTables) && d.Driver != string(BackendNFTables) {
		reasons = append(reasons, fmt.Sprintf(`Docker's firewall backend is %q; only "iptables" and "nftables" are supported`, d.Driver))
	}
	if strings.HasPrefix(d.Driver, string(BackendNFTables)) {
		return append(reasons, detNFT(d, fmt.Sprintf(`Docker %s uses its nftables backend, which Darkpanel supports from Docker 29.10.0: update Docker, or set "firewall-backend" to "iptables" in %s and restart Docker`,
			d.Version, cmp.Or(d.SetIn, DaemonFile)))...)
	}
	if major, _, ok := detVersion(d.Version); !ok {
		reasons = append(reasons, detUnknownVersion(d))
	} else if major < 28 {
		reasons = append(reasons, fmt.Sprintf("Docker %s is older than 28.0", d.Version))
	}
	ufwKnown := detUFWKnown(d)
	if !ufwKnown {
		reasons = append(reasons, detNoUFWVariant)
	}
	switch d.DockerVariant {
	case "nft", "legacy":
		if ufwKnown && d.DockerVariant != d.UFWVariant {
			reasons = append(reasons, fmt.Sprintf("Docker's chains are in iptables-%s but UFW uses iptables-%s", d.DockerVariant, d.UFWVariant))
		}
	case "both":
		reasons = append(reasons, "Docker's chains are in both iptables variants")
	default:
		reasons = append(reasons, "Docker's chains DOCKER-USER and DOCKER-FORWARD are in neither iptables variant")
	}
	if !d.RawProtection {
		reasons = append(reasons, "Docker's raw-table protection of published ports is not loaded")
	}
	return reasons
}

// AgainstNFT returns what would make a host whose Docker uses iptables
// unsupported with Docker's nftables backend.
func AgainstNFT(d Detection) []string {
	return detNFT(d, fmt.Sprintf("Docker 29.10.0 or later is needed, and this host has %s", d.Version))
}

// detNFT are the reasons against Docker's nftables backend. old says that Docker
// is too old for it.
func detNFT(d Detection, old string) []string {
	var reasons []string
	if major, minor, ok := detVersion(d.Version); !ok {
		reasons = append(reasons, detUnknownVersion(d))
	} else if major < 29 || major == 29 && minor < 10 {
		reasons = append(reasons, old)
	}
	if d.Swarm {
		reasons = append(reasons, "Docker Swarm is on, which Darkpanel does not support with Docker's nftables backend")
	}
	if d.RulesOff != "" {
		reasons = append(reasons, `Docker's firewall rules are switched off ("iptables": false in `+d.RulesOff+")")
	}
	if !detUFWKnown(d) {
		reasons = append(reasons, detNoUFWVariant)
	}
	if d.NoNFT {
		reasons = append(reasons, "install the nftables package so Darkpanel can read every rule")
	}
	if d.MarkInUse != "" {
		reasons = append(reasons, fmt.Sprintf("the packet mark %#x is used by a rule that is not Darkpanel's: %s", GateMark, d.MarkInUse))
	}
	return reasons
}

const detNoUFWVariant = "UFW's iptables variant is not known"

func detUFWKnown(d Detection) bool { return d.UFWVariant == "nft" || d.UFWVariant == "legacy" }

func detUnknownVersion(d Detection) string {
	return fmt.Sprintf("Docker version %q is not recognised", d.Version)
}

// PinnedFrom reports whether a Docker of this version starts with the setting
// that PinBackend writes. An older one refuses its whole file for it.
func PinnedFrom(version string) bool {
	major, _, ok := detVersion(version)
	return ok && major >= 29
}

var detVersionRe = lazyregexp.New(`^([0-9]{1,6})\.([0-9]{1,6})`)

// detVersion reads the leading <major>.<minor> of a Docker version. Whatever
// follows is ignored.
func detVersion(version string) (major, minor int, ok bool) {
	m := detVersionRe.FindStringSubmatch(version)
	if m == nil {
		return 0, 0, false
	}
	major, _ = strconv.Atoi(m[1])
	minor, _ = strconv.Atoi(m[2])
	return major, minor, true
}

// MarkInUse finds a rule that is not Darkpanel's and that reads or writes
// GateMark after the gate has set it, or that carries it over to the connection:
// one that a forwarded packet can reach behind the gate, or a match on the mark
// in Docker's own tables. It is "<table>/<chain>: <rule>", "" for none. What
// marks packets before the gate does no harm, because the gate clears the mark.
func MarkInUse(l fwstate.Loaded) string {
	for _, f := range []fwstate.Family{fwstate.V4, fwstate.V6} {
		rs := l.V4
		if f == fwstate.V6 {
			rs = l.V6
		}
		if rs == nil {
			continue
		}
		ownChain, own := MarkLine(f)
		for _, from := range [][2]string{{"filter", "FORWARD"}, {"security", "FORWARD"}, {"mangle", "POSTROUTING"}, {"nat", "POSTROUTING"}} {
			t := rs.Table(from[0])
			for _, name := range detReached(t, from[1]) {
				for _, r := range t.Chain(name).Rules {
					if detUsesMark(r) && (name != ownChain || netfilter.Key(r, f == fwstate.V6) != own) {
						return t.Name + "/" + name + ": " + r.Text
					}
				}
			}
		}
	}
	if l.NFT == nil {
		return ""
	}
	for _, t := range []*netfilter.Table{l.NFT.Docker4, l.NFT.Docker6} {
		if t == nil {
			continue
		}
		for _, c := range t.Chains {
			if i := slices.IndexFunc(c.Rules, detUsesMark); i >= 0 {
				return t.Name + "/" + c.Name + ": " + c.Rules[i].Text
			}
		}
	}
	return ""
}

// detReached are the chains of t that a packet can come to from one of its
// chains, that one first.
func detReached(t *netfilter.Table, from string) []string {
	if t == nil || t.Chain(from) == nil {
		return nil
	}
	out := []string{from}
	for i := 0; i < len(out); i++ {
		for _, r := range t.Chain(out[i]).Rules {
			next := r.Goto
			if r.Target.Chain {
				next = r.Target.Name
			}
			if next != "" && t.Chain(next) != nil && !slices.Contains(out, next) {
				out = append(out, next)
			}
		}
	}
	return out
}

// detUsesMark reports whether r asks for GateMark, sets or clears it, or copies
// it to the connection or back.
func detUsesMark(r netfilter.Rule) bool {
	for _, m := range r.Matches {
		if m.Module == "mark" && slices.ContainsFunc(m.Options, func(o netfilter.Option) bool { return detMarkBits(o.Values)&GateMark != 0 }) {
			return true
		}
	}
	if r.Target.Chain || r.Target.Name != "MARK" && r.Target.Name != "CONNMARK" {
		return false
	}
	masked := false
	for _, o := range r.Target.Options {
		bits := uint32(0)
		switch o.Name {
		case "set-xmark":
			bits, masked = detMarkBits(o.Values), true
		case "nfmask", "ctmask":
			bits, masked = detMarkBits([]string{"0/" + strings.Join(o.Values, "/")}), true
		}
		if bits&GateMark != 0 {
			return true
		}
	}
	return !masked
}

// detMarkBits are the bits that "value/mask" concerns: those of either, and all
// of them for a value without a mask or for text that is neither.
func detMarkBits(values []string) uint32 {
	if len(values) != 1 {
		return ^uint32(0)
	}
	value, mask, masked := strings.Cut(values[0], "/")
	v, err := strconv.ParseUint(value, 0, 32)
	if err != nil {
		return ^uint32(0)
	}
	if !masked {
		return ^uint32(0)
	}
	m, err := strconv.ParseUint(mask, 0, 32)
	if err != nil {
		return ^uint32(0)
	}
	return uint32(v | m)
}

// DockerChains reports whether the filter table declares both DOCKER-USER and
// DOCKER-FORWARD, with or without rules. A table nft cannot fully show counts
// as false even when it still lists both chains.
func DockerChains(filter *netfilter.Table) bool {
	return filter != nil && filter.Incompatible == "" && filter.Chain("DOCKER-USER") != nil && filter.Chain("DOCKER-FORWARD") != nil
}

// RawProtected reports whether the IPv4 raw table holds the protection Docker
// 28 and later loads for the running containers in facts. An idle Docker
// loads no raw rule, so the absence of rules proves nothing until a container
// exists; a host with nothing to protect is therefore protected.
func RawProtected(raw *netfilter.Table, facts Facts) bool {
	if raw == nil || raw.Incompatible != "" {
		return false
	}
	pre := raw.Chain("PREROUTING")
	var rules []netfilter.Rule
	if pre != nil {
		rules = pre.Rules
	}
	noRule := map[string]bool{}
	for _, n := range facts.Networks {
		if n.GatewayModeV4 == "routed" || n.GatewayModeV4 == "nat-unprotected" {
			noRule[n.Name] = true
		}
	}
	for _, c := range facts.Containers {
		for _, e := range c.Endpoints {
			if e.Addr4.IsValid() && !noRule[e.Network] && !detHasDrop(rules, e.Addr4, e.Bridge, "", 0) {
				return false
			}
		}
		for _, p := range c.Ports {
			if p.HostAddr.Is4() && p.HostAddr.IsLoopback() && !detHasDrop(rules, p.HostAddr, "lo", p.Proto, p.HostPort) {
				return false
			}
		}
	}
	return true
}

// detNFTRaw is the chain in which Docker's nftables tables protect containers.
const detNFTRaw = "raw-PREROUTING"

// detNFTTables are Docker's tables in nftables, "ip docker-bridges" first.
func detNFTTables(nft *fwstate.DockerNFT) [2]struct {
	name  string
	table *netfilter.Table
} {
	if nft == nil {
		nft = &fwstate.DockerNFT{}
	}
	return [2]struct {
		name  string
		table *netfilter.Table
	}{{"ip " + fwstate.DockerTable, nft.Docker4}, {"ip6 " + fwstate.DockerTable, nft.Docker6}}
}

// MissingNFT names the tables and chains that Docker's nftables rules lack: the
// table of a family with a network, or a chain of the table or of a network's
// bridge. A table that could not be read lacks nothing that is known. Without
// ip6tables Docker has none for IPv6.
func MissingNFT(nft *fwstate.DockerNFT, facts Facts, noIP6 bool) []string {
	var out []string
	if nft != nil {
		out = slices.Clone(nft.Missing)
	}
	for i, t := range detNFTTables(nft) {
		if i == 1 && noIP6 {
			break
		}
		for _, n := range facts.Networks {
			if n.Driver != "bridge" || !slices.ContainsFunc(n.Subnets, func(s netip.Prefix) bool { return s.Addr().Is4() == (i == 0) }) {
				continue
			}
			lacks := t.name
			switch {
			case t.table == nil:
			case t.table.Incompatible != "" || slices.ContainsFunc(t.table.Chains, func(c netfilter.Chain) bool { return strings.HasSuffix(c.Name, "__"+Bridge(n)) }):
				continue
			default:
				lacks += " filter-forward-in__" + Bridge(n)
			}
			if !slices.Contains(out, lacks) {
				out = append(out, lacks)
			}
		}
	}
	return out
}

// RawMissingNFT names the chains that lack a rule with which Docker's nftables
// tables keep other hosts from the running containers in facts and from ports on
// 127.0.0.1. protected is true when every such rule is there; it is false, and
// no chain is named, for a table that is not there or could not be read. What
// Docker is told decides what to expect: with allow-direct-routing (direct) no
// rule for a container's address, without ip6tables (noIP6) none for IPv6. A
// loopback address of IPv6 needs no rule, because the kernel takes no packet for
// it from outside.
func RawMissingNFT(nft *fwstate.DockerNFT, facts Facts, direct, noIP6 bool) (missing []string, protected bool) {
	tables := detNFTTables(nft)
	drops := func(i int, addr netip.Addr, iface, proto string, port uint16) bool {
		t := tables[i].table
		return t != nil && t.Chain(detNFTRaw) != nil && slices.ContainsFunc(t.Chain(detNFTRaw).Rules,
			func(r netfilter.Rule) bool { return detNFTDrops(r, addr, iface, proto, port) })
	}
	noRule := map[string][2]bool{}
	for _, n := range facts.Networks {
		open := func(mode string) bool { return mode == "routed" || mode == "nat-unprotected" }
		noRule[n.Name] = [2]bool{open(n.GatewayModeV4), open(n.GatewayModeV6) || noIP6}
	}
	// Without a container there is no rule to look for, only the chain.
	lacks := [2]bool{tables[0].table == nil || tables[0].table.Chain(detNFTRaw) == nil, false}
	for _, c := range facts.Containers {
		for _, e := range c.Endpoints {
			for i, addr := range [2]netip.Addr{e.Addr4, e.Addr6} {
				if addr.IsValid() && !direct && !noRule[e.Network][i] && !drops(i, addr, e.Bridge, "", 0) {
					lacks[i] = true
				}
			}
		}
		for _, p := range c.Ports {
			if p.HostAddr.Is4() && p.HostAddr.IsLoopback() && !drops(0, p.HostAddr, "lo", p.Proto, p.HostPort) {
				lacks[0] = true
			}
		}
	}
	for i, lack := range lacks {
		if t := tables[i].table; lack && t != nil && t.Incompatible == "" {
			missing = append(missing, tables[i].name+" "+detNFTRaw)
		}
	}
	return missing, lacks == [2]bool{}
}

// detNFTDrops reports whether r drops what is for addr and does not arrive on
// iface: everything, or with a proto the packets for one port of it.
func detNFTDrops(r netfilter.Rule, addr netip.Addr, iface, proto string, port uint16) bool {
	if r.Target.Name != "DROP" || r.Target.Chain || r.Source.Prefix.IsValid() || r.Out.Name != "" ||
		r.Dest.Neg || r.Dest.Prefix != netip.PrefixFrom(addr, addr.BitLen()) || r.Proto != (netfilter.NameMatch{Name: proto}) {
		return false
	}
	if set, ok := detNFTSet(r); ok != r.Opaque() || r.Opaque() && !slices.Contains(set, strconv.Quote(iface)) ||
		!r.Opaque() && r.In != (netfilter.NameMatch{Name: iface, Neg: true}) {
		return false
	}
	ports := 0
	for _, m := range r.Matches {
		switch {
		case m.Module == "comment":
		case m.Module == "multiport" && len(m.Options) == 1 && !m.Options[0].Neg && slices.Equal(m.Options[0].Values, []string{strconv.Itoa(int(port))}):
			ports++
		default:
			return false
		}
	}
	return proto == "" && ports == 0 || proto != "" && ports == 1
}

var detNFTSetRe = lazyregexp.New(`(?:^| )iifname != \{ ([^{}]*) \}`)

// detNFTSet are the interfaces, in quotes, that a rule names as a set from which
// it does not take packets. Docker writes one for a network with trusted host
// interfaces. ok is false for a rule without one, or in which more is unread.
func detNFTSet(r netfilter.Rule) (names []string, ok bool) {
	m := detNFTSetRe.FindStringSubmatch(r.Text)
	if m == nil || len(r.Unsupported) != 1 || r.In.Name != "" {
		return nil, false
	}
	return strings.Split(m[1], ", "), true
}

// UnreadNFT names what Darkpanel does not know of Docker's tables, but for the
// rules that keep other hosts from the containers of a network with trusted host
// interfaces: these decide nothing about a published port.
func UnreadNFT(nft *fwstate.DockerNFT) []string {
	if nft == nil {
		return nil
	}
	known := *nft
	for _, t := range []**netfilter.Table{&known.Docker4, &known.Docker6} {
		if *t == nil {
			continue
		}
		cut := **t
		cut.Chains = slices.Clone(cut.Chains)
		if raw := cut.Chain(detNFTRaw); raw != nil {
			raw.Rules = slices.DeleteFunc(slices.Clone(raw.Rules), func(r netfilter.Rule) bool {
				_, set := detNFTSet(r)
				return set && r.Target.Name == "DROP" && r.Dest.Prefix.IsValid() && !r.Dest.Neg
			})
		}
		*t = &cut
	}
	return known.Unread()
}

// detHasDrop reports whether rules hold a DROP of traffic to addr that does
// not arrive on iface. With proto empty the rule has no protocol and no
// match; otherwise it matches that protocol and the single destination port.
// A rule with parts the parser did not model, or restricted by source, drops
// only some of that traffic and does not count.
func detHasDrop(rules []netfilter.Rule, addr netip.Addr, iface, proto string, port uint16) bool {
	dest := netip.PrefixFrom(addr, 32)
	for _, r := range rules {
		if r.Opaque() || r.Source.Prefix.IsValid() {
			continue
		}
		if r.Target.Name != "DROP" || r.Target.Chain || r.Goto != "" {
			continue
		}
		if r.Dest.Neg || r.Dest.Prefix != dest || !r.In.Neg || r.In.Name != iface {
			continue
		}
		if proto == "" {
			if r.Proto.Name == "" && len(r.Matches) == 0 {
				return true
			}
			continue
		}
		if r.Proto.Neg || r.Proto.Name != proto || len(r.Matches) != 1 {
			continue
		}
		m := r.Matches[0]
		if m.Module == proto && len(m.Options) == 1 {
			o := m.Options[0]
			if o.Name == "dport" && !o.Neg && len(o.Values) == 1 && o.Values[0] == strconv.Itoa(int(port)) {
				return true
			}
		}
	}
	return false
}
