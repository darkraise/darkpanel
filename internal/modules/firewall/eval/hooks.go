package eval

import (
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"

	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/platform/netfilter"
)

// step is one table's built-in chain on the packet's path.
type step struct{ table, chain string }

// nat reports whether the step gives connections other addresses.
func (s step) nat() bool { return s.table == "nat" || strings.HasPrefix(s.chain, "nat-") }

const (
	docker = fwstate.DockerTable
	gate   = fwstate.GateTable
)

// unknown is the step at a hook for the base chains of Docker's table that
// Darkpanel does not know.
func unknown(hook string) step { return step{docker, fwstate.UnknownChain + hook} }

// run walks the hooks the packet traverses (spec 2.3), each in the
// kernel's priority order: raw, mangle and nat before routing; mangle,
// filter and security on the input or forward path; then mangle and nat
// POSTROUTING for a packet that leaves. Docker's table in nftables has its
// chains at the priorities of raw, nat and filter, and Darkpanel's stands right
// before filter. An unknown chain of Docker's can send a packet elsewhere before
// routing, so it comes early there; behind it, what the others drop is dropped.
func (w *walker) run() fwstate.Result {
	before := []step{{"raw", "PREROUTING"}, {docker, "raw-PREROUTING"}, unknown("PREROUTING"),
		{"mangle", "PREROUTING"}, {"nat", "PREROUTING"}, {docker, "nat-PREROUTING"}}
	if w.pkt.Path == "output" {
		before = []step{{"raw", "OUTPUT"}, unknown("OUTPUT"), {"mangle", "OUTPUT"}, {"nat", "OUTPUT"}, {docker, "nat-OUTPUT"}}
	}
	if !w.steps(before) || !w.reroute() {
		return w.res
	}
	var after []step
	switch w.pkt.Path {
	case "input":
		after = []step{{"mangle", "INPUT"}, {"filter", "INPUT"}, {"security", "INPUT"}, unknown("INPUT")}
	case "forward":
		after = []step{{"mangle", "FORWARD"}, {gate, "gate"}, {"filter", "FORWARD"}, {docker, "filter-FORWARD"}, {"security", "FORWARD"}, unknown("FORWARD"),
			{"mangle", "POSTROUTING"}, {"nat", "POSTROUTING"}, unknown("POSTROUTING")}
	default:
		after = []step{{"filter", "OUTPUT"}, {"security", "OUTPUT"}, {"mangle", "POSTROUTING"}, {"nat", "POSTROUTING"}, unknown("POSTROUTING")}
	}
	if !w.steps(after) {
		return w.res
	}
	// nat INPUT runs after security INPUT; its SNAT rules are outside the
	// model.
	if w.pkt.Path == "input" && (w.pkt.CtState == "NEW" || w.pkt.CtState == "RELATED") && w.hasRules("nat", "INPUT") {
		w.stop(fwstate.Unknown, "nat/INPUT has rules; the walk does not model that hook")
		return w.res
	}
	w.res.Verdict, w.res.Decided = fwstate.Accept, w.acceptedBy()
	return w.res
}

// acceptedBy is the rule or policy that let the packet through: the filter
// table's. Where Docker keeps its rules in nftables that says too little. What
// Darkpanel's table marked got in by the rule that marked it, since UFW only
// lets the mark through; and where UFW lets everything through by default,
// Docker's own rule decided.
func (w *walker) acceptedBy() string {
	byDefault := !strings.Contains(w.filterBy, "#") || strings.Contains(w.filterBy, "-track-") || strings.Contains(w.filterBy, "-skip-to-policy-")
	switch {
	case w.gateBy != "":
		return w.gateBy
	case byDefault && strings.Contains(w.dockerBy, "#"):
		return w.dockerBy
	case w.filterBy != "":
		return w.filterBy
	}
	return w.lastBy
}

// steps walks each step's hook and reports whether the packet survived.
func (w *walker) steps(seq []step) bool {
	for _, s := range seq {
		// Only a connection's first packet passes the nat table's chains;
		// later packets reuse the mapping conntrack recorded. A related
		// connection passes them only when its expectation set no mapping,
		// which the walk cannot see.
		if s.nat() && w.pkt.CtState != "NEW" {
			if w.pkt.CtState == "RELATED" && w.hasRules(s.table, s.chain) {
				w.stop(fwstate.Unknown, s.table+"/"+s.chain+" has rules a related connection may or may not pass")
				return false
			}
			continue
		}
		if s.table == docker && s.nat() && w.dnat {
			if w.contested(s) {
				return false
			}
			continue
		}
		if w.hook(s.table, s.chain) == final {
			return false
		}
		if w.hookBy != "" {
			w.lastBy = w.hookBy
			switch {
			case s.table == "filter":
				w.filterBy = w.hookBy
			case s.table == docker && s.chain == "filter-FORWARD":
				w.dockerBy = w.hookBy
			}
		}
	}
	return true
}

// contested walks Docker's chain s with the packet as it was before a rule of
// iptables sent it elsewhere. The kernel lets the first of the two translate that
// has a rule for it, and which one is first depends on who came last. So the walk
// ends, and contested is true, when Docker might translate the packet too.
func (w *walker) contested(s step) bool {
	now := *w
	w.pkt.Dst, w.pkt.DstPort, w.dnat = w.origDst, w.origPort, false
	if w.hook(s.table, s.chain) == accept && !w.dnat {
		*w = now
		return false
	}
	if w.res.Verdict != fwstate.Unknown {
		w.stop(fwstate.Unknown, "a rule of iptables and one of Docker's in nftables both give the packet another destination")
	}
	return true
}

// hasRules reports whether a built-in chain of a table has rules, or
// cannot be read.
func (w *walker) hasRules(table, chain string) bool {
	t := w.rs.Table(table)
	if t == nil {
		return false
	}
	if t.Incompatible != "" {
		return true
	}
	c := t.Chain(chain)
	return c != nil && len(c.Rules) > 0
}

// reroute asks the router where the packet goes after nat rewrote its
// destination or mangle changed its mark, which policy routing may read,
// and reports whether the walk can go on.
func (w *walker) reroute() bool {
	if !w.dnat && w.mark.val == w.pkt.Mark {
		return true
	}
	dst := w.pkt.Dst.String()
	if w.route == nil {
		why := "the destination was rewritten to " + dst
		if !w.dnat {
			why = fmt.Sprintf("the mark was changed to %#x", w.mark.val)
		}
		w.stop(fwstate.Unknown, why+" and no router was given")
		return false
	}
	w.pkt.Mark = w.mark.val
	path, out, err := w.route(w.pkt)
	if err != nil {
		w.stop(fwstate.Unknown, fmt.Sprintf("route to %s: %v", dst, err))
		return false
	}
	valid := path == "input" || path == "forward" && out != ""
	if w.pkt.Path == "output" {
		valid = path == "output" && out != ""
	}
	if !valid {
		w.stop(fwstate.Unknown, fmt.Sprintf("route to %s gave path %q out %q", dst, path, out))
		return false
	}
	w.pkt.Path, w.pkt.OutIface = path, out
	if path == "input" {
		w.pkt.OutIface = ""
	}
	return true
}

// natTarget applies DNAT, SNAT and MASQUERADE, which end the nat table's
// hook. Only DNAT matters to the verdict: it changes where the packet goes.
func (w *walker) natTarget(t *netfilter.Table, tg netfilter.Target, ref string) outcome {
	if t.Name != "nat" && t.Name != docker {
		return w.stopAt(fwstate.Unknown, ref, ref+": target "+tg.Name+" outside the nat table")
	}
	if tg.Name != "DNAT" {
		return accept
	}
	to := ""
	for _, o := range tg.Options {
		if o.Name == "to-destination" {
			to = o.Values[0]
		}
	}
	addr, port, err := natDestination(to, w.pkt.Family)
	if err != nil {
		return w.stopAt(fwstate.Unknown, ref, ref+": "+err.Error())
	}
	w.pkt.Dst, w.dnat = addr, true
	if port != 0 {
		w.pkt.DstPort = port
	}
	return accept
}

// natDestination parses DNAT's --to-destination as iptables-save prints it:
// "addr", "addr:port", "[v6addr]" or "[v6addr]:port". Address and port
// ranges spread connections over several destinations, which a single walk
// cannot follow.
func natDestination(s string, fam fwstate.Family) (netip.Addr, uint16, error) {
	if s == "" {
		return netip.Addr{}, 0, errors.New("DNAT without --to-destination")
	}
	host, port := s, ""
	switch {
	case strings.HasPrefix(s, "["):
		h, rest, ok := strings.Cut(s[1:], "]")
		p, hasPort := strings.CutPrefix(rest, ":")
		if !ok || rest != "" && !hasPort {
			return netip.Addr{}, 0, fmt.Errorf("DNAT destination %q is malformed", s)
		}
		host, port = h, p
	case fam == fwstate.V4:
		host, port, _ = strings.Cut(s, ":")
	}
	if strings.Contains(host, "-") || strings.Contains(port, "-") {
		return netip.Addr{}, 0, fmt.Errorf("DNAT to a range %q is not modelled", s)
	}
	a, err := netip.ParseAddr(host)
	if err != nil || a.Is4() != (fam == fwstate.V4) || a.Zone() != "" {
		return netip.Addr{}, 0, fmt.Errorf("DNAT destination %q is not a %s address", s, fam)
	}
	if port == "" {
		return a, 0, nil
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 {
		return netip.Addr{}, 0, fmt.Errorf("DNAT destination %q has a bad port", s)
	}
	return a, uint16(n), nil
}
