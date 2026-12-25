package dockerfw

import (
	"bytes"
	"cmp"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/platform/netfilter"
)

const (
	// GateTable is Darkpanel's own nftables table, of the family inet. It does
	// for a Docker that keeps its rules in nftables what the block does for one
	// that uses iptables.
	GateTable = fwstate.GateTable
	// GateMark is the packet mark of what the gate lets through to and from
	// Docker's networks.
	GateMark uint32 = 1 << 24
)

// RenderGate returns the gate as a file for nft -f: the policy of the block, in
// its order, for both families at once. What the block returns to Docker is
// marked, so that UFW lets it through (MarkBlock); what has nothing to do with
// Docker is accepted without a mark, which leaves it to UFW. Without marks the
// gate only closes.
//
// Every br-* interface counts as Docker's, so that a new network works at once,
// except others, which belong to no Docker network. A name that is not a plain
// interface name would change the text around it and is left out: a host with
// one is unsupported.
//
// The file replaces the table whether or not there is one, and its lines before
// the second "table" remove it.
func RenderGate(in BlockInput, others []string, marks bool) []byte {
	pass := "accept"
	if marks {
		pass = fmt.Sprintf("meta mark set meta mark | %#08x accept", GateMark)
	}
	bridges, others := gateNames(in.CustomBridges), gateNames(others)

	var b bytes.Buffer
	b.WriteString("# Written by Darkpanel (firewall.docker); Darkpanel rewrites this file.\n" +
		"table inet " + GateTable + " {\n}\ndelete table inet " + GateTable + "\ntable inet " + GateTable + " {\n")
	apart := ""
	chain := func(name string, rules ...string) {
		b.WriteString(apart + "\tchain " + name + " {\n\t\t" + strings.Join(rules, "\n\t\t") + "\n\t}\n")
		apart = "\n"
	}
	// each is one rule for every name, on the interface key.
	each := func(rules []string, key string, names []string, verdict string) []string {
		for _, n := range names {
			rules = append(rules, key+` "`+n+`" `+verdict)
		}
		return rules
	}

	gate := []string{"type filter hook forward priority filter - 10; policy accept;"}
	if marks {
		gate = append(gate, fmt.Sprintf("meta mark set meta mark & %#x", ^GateMark))
	}
	gate = append(gate, "ct state established,related accept", `iifname "docker0" `+pass, `iifname "br-*" jump from-bridge`)
	gate = each(gate, "iifname", bridges, pass)
	for _, p := range in.Settings.PrivateSources {
		gate = append(gate, gateFamily(p.Addr())+" saddr "+gatePrefix(p)+" jump private")
	}
	for _, e := range in.Settings.ForwardExemptions {
		gate = append(gate, gateExemption(e))
	}
	gate = append(gate, "ct status dnat jump bindings", `oifname "docker0" jump deny`)
	gate = each(gate, "oifname", others, "accept")
	gate = append(gate, `oifname "br-*" jump deny`)
	gate = each(gate, "oifname", bridges, "jump deny")
	for _, d := range blockV4Dests {
		gate = append(gate, "ip daddr "+d+" jump deny")
	}
	chain("gate", append(gate, "ip6 daddr fc00::/7 jump deny")...)

	chain("from-bridge", append(each(nil, "iifname", others, "return"), pass)...)

	private := each([]string{`oifname "docker0" ` + pass}, "oifname", others, "accept")
	private = append(private, `oifname "br-*" `+pass)
	chain("private", append(each(private, "oifname", bridges, pass), "accept")...)

	var bindings []string
	used := map[string]bool{}
	for _, l := range gateLines(in) {
		bindings = append(bindings, gateLine(l))
		used[l.Chain] = true
	}
	chain("bindings", append(bindings, "jump deny")...)
	for _, c := range in.Chains {
		if !used[c.Name] {
			continue
		}
		var rules []string
		for _, p := range c.Deny {
			rules = append(rules, gateFamily(p.Addr())+" saddr "+gatePrefix(p)+" jump deny")
		}
		for _, p := range c.Allow {
			rules = append(rules, gateFamily(p.Addr())+" saddr "+gatePrefix(p)+" "+pass)
		}
		last := "jump deny"
		if len(c.Allow) == 0 {
			last = pass
		}
		if !c.Shared || len(c.Allow) == 0 {
			rules = append(rules, last)
		}
		chain(c.Name, rules...)
	}

	chain("deny", `limit rate 3/minute burst 10 packets log prefix "`+LogPrefix+`"`, "drop")
	b.WriteString("}\n")
	return b.Bytes()
}

// MarkBlock is the block of a host whose Docker uses nftables: the one line of
// UFW's rules that lets through what the gate has marked. The admin's own routed
// rules run before it. The chain is not declared, which would empty it.
func MarkBlock(f fwstate.Family) []byte {
	chain := "ufw-after-forward"
	if f == fwstate.V6 {
		chain = "ufw6-after-forward"
	}
	return fmt.Appendf(nil, "*filter\n-A %s -m mark --mark %#x/%#x -j ACCEPT\nCOMMIT\n", chain, GateMark, GateMark)
}

// HasMarkLine reports whether the rules of a family hold that line of UFW's.
func HasMarkLine(rs *netfilter.Ruleset, f fwstate.Family) bool {
	if rs == nil || rs.Table("filter") == nil {
		return false
	}
	name, key := MarkLine(f)
	c := rs.Table("filter").Chain(name)
	return c != nil && slices.ContainsFunc(c.Rules, func(r netfilter.Rule) bool { return netfilter.Key(r, f == fwstate.V6) == key })
}

// IsMarkBlock reports whether the block of a family is that line, and not the one
// of a host whose Docker uses iptables.
func IsMarkBlock(block []byte, f fwstate.Family) bool {
	rs, err := BlockRules(block)
	return err == nil && HasMarkLine(rs, f)
}

// MarkLine is the chain of that line and its key.
func MarkLine(f fwstate.Family) (chain, key string) {
	rs, err := BlockRules(MarkBlock(f))
	if err != nil {
		panic(fmt.Sprintf("dockerfw: the line for the mark does not parse: %v", err))
	}
	c := rs.Table("filter").Chains[0]
	return c.Name, netfilter.Key(c.Rules[0], f == fwstate.V6)
}

// GateDiff names the first chain in which got, the gate of one family as it is
// loaded, is not want, or returns "" when both are the same. A gate that could
// not be read differs in its base chain.
func GateDiff(want, got *netfilter.Table) string {
	if got.Incompatible != "" {
		return "gate"
	}
	for _, c := range want.Chains {
		if g := got.Chain(c.Name); g == nil || c.Policy != g.Policy || !slices.EqualFunc(c.Rules, g.Rules, func(a, b netfilter.Rule) bool {
			return !b.Opaque() && netfilter.Key(a, false) == netfilter.Key(b, false)
		}) {
			return c.Name
		}
	}
	for _, c := range got.Chains {
		if want.Chain(c.Name) == nil {
			return c.Name
		}
	}
	return ""
}

// gateNames are the plain interface names among names, sorted.
func gateNames(names []string) []string {
	var out []string
	for _, n := range names {
		if bridgeNameRe.MatchString(n) {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func gateFamily(a netip.Addr) string {
	if a.Is4() {
		return "ip"
	}
	return "ip6"
}

// gatePrefix is a range as nft prints it, a single address without its length.
func gatePrefix(p netip.Prefix) string {
	if p.IsSingleIP() {
		return p.Addr().String()
	}
	return p.String()
}

// gateLines are the lines in the order of their chains, which decides when two
// bindings publish the same port. Those of one chain are sorted, so that the
// text does not depend on the order of the containers.
func gateLines(in BlockInput) []BindingLine {
	at := map[string]int{ChainDeny: -1}
	for i, c := range in.Chains {
		at[c.Name] = i
	}
	lines := slices.Clone(in.Lines)
	slices.SortStableFunc(lines, func(a, b BindingLine) int {
		return cmp.Or(cmp.Compare(at[a.Chain], at[b.Chain]), a.ContainerAddr.Compare(b.ContainerAddr), cmp.Compare(a.ContainerPort, b.ContainerPort))
	})
	return lines
}

func gateLine(l BindingLine) string {
	f := gateFamily(l.ContainerAddr)
	to := l.Chain
	var s string
	if to == ChainDeny {
		s, to = f+" saddr "+gatePrefix(l.From)+" ", "deny"
	}
	s += f + " daddr " + l.ContainerAddr.String() + " " + l.Proto + " dport " + strconv.Itoa(int(l.ContainerPort))
	if l.HostAddr.IsValid() {
		s += " ct original " + f + " daddr " + l.HostAddr.String()
	}
	return s + " ct original proto-dst " + strconv.Itoa(int(l.HostPort)) + " jump " + to
}

func gateExemption(e Exemption) string {
	var s string
	if e.InInterface != "" {
		name := e.InInterface
		if n, ok := strings.CutSuffix(name, "+"); ok {
			name = n + "*"
		}
		s = `iifname "` + name + `" `
	}
	f := gateFamily(e.Destination)
	s += f + " daddr " + e.Destination.String()
	switch {
	case e.Port != 0:
		s += " " + e.Proto + " dport " + strconv.Itoa(int(e.Port))
	// By number: nft looks a name up in /etc/protocols, which may be missing.
	case e.Proto == "udp":
		s += " meta l4proto 17"
	default:
		s += " meta l4proto 6"
	}
	s += " ct status dnat ct original " + f + " daddr " + e.OrigDestination.String()
	if e.OrigPort != 0 {
		s += " ct original proto-dst " + strconv.Itoa(int(e.OrigPort))
	}
	return s + " accept"
}
