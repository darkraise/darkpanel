package model

import (
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

// Covers reports whether e matches every packet that r matches, and Overlaps
// whether some packet matches both. The callers compare the families; a rule
// outside the model matches nothing here. Both rules must be normalized.
func Covers(e, r Rule) bool {
	return comparableTo(e, r) && (e.Proto == ProtoAny || e.Proto == r.Proto) &&
		covers(e.InIface, r.InIface) && covers(e.OutIface, r.OutIface) &&
		addrCovers(e.From, r.From) && addrCovers(e.To, r.To) &&
		portsCover(e.FromPort, r.FromPort) && portsCover(e.ToPort, r.ToPort)
}

// Overlaps is described with Covers.
func Overlaps(e, r Rule) bool {
	meet := func(a, b string) bool { return covers(a, b) || covers(b, a) }
	return comparableTo(e, r) && (e.Proto == ProtoAny || r.Proto == ProtoAny || e.Proto == r.Proto) &&
		meet(e.InIface, r.InIface) && meet(e.OutIface, r.OutIface) &&
		(addrCovers(e.From, r.From) || addrCovers(r.From, e.From)) && (addrCovers(e.To, r.To) || addrCovers(r.To, e.To)) &&
		portsMeet(e.FromPort, r.FromPort) && portsMeet(e.ToPort, r.ToPort)
}

func comparableTo(e, r Rule) bool {
	if (ported(e) && portless(r)) || (ported(r) && portless(e)) {
		return false
	}
	return e.Raw == "" && r.Raw == "" && e.Direction == r.Direction
}

// ported is a rule for any protocol with a port, which UFW writes for TCP and UDP.
func ported(r Rule) bool { return r.Proto == ProtoAny && r.FromPort+r.ToPort != "" }

func portless(r Rule) bool { return !slices.Contains([]Proto{ProtoAny, ProtoTCP, ProtoUDP}, r.Proto) }

// covers compares two interfaces, where "" is every one.
func covers(e, r string) bool { return e == "" || e == r }

func addrCovers(e, r string) bool {
	if e == Any || r == Any {
		return e == Any
	}
	a, err1 := parseAddr(e)
	b, err2 := parseAddr(r)
	return err1 == nil && err2 == nil && contains(a, b)
}

func contains(a, b netip.Prefix) bool { return a.Bits() <= b.Bits() && a.Contains(b.Addr()) }

type portRange struct{ lo, hi int }

// portRanges reads a port list that Validate accepts; "" is every port.
func portRanges(s string) []portRange {
	if s == "" {
		return []portRange{{0, 65535}}
	}
	var out []portRange
	for item := range strings.SplitSeq(s, ",") {
		lo, hi, isRange := strings.Cut(item, ":")
		if !isRange {
			hi = lo
		}
		a, _ := strconv.Atoi(lo)
		b, _ := strconv.Atoi(hi)
		out = append(out, portRange{a, b})
	}
	return out
}

func portsCover(e, r string) bool {
	in := portRanges(e)
	return !slices.ContainsFunc(portRanges(r), func(p portRange) bool {
		return !slices.ContainsFunc(in, func(q portRange) bool { return q.lo <= p.lo && p.hi <= q.hi })
	})
}

func portsMeet(e, r string) bool {
	in := portRanges(e)
	return slices.ContainsFunc(portRanges(r), func(p portRange) bool {
		return slices.ContainsFunc(in, func(q portRange) bool { return q.lo <= p.hi && p.lo <= q.hi })
	})
}
