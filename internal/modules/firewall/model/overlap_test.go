package model

import "testing"

func TestCoversAndOverlaps(t *testing.T) {
	rule := func(edit func(*Rule)) Rule {
		r := Rule{Action: ActionAllow, Direction: DirIn, Proto: ProtoTCP, From: Any, To: Any, Family: FamilyV4}
		edit(&r)
		return r.Normalize()
	}
	all := rule(func(r *Rule) { r.Proto = ProtoAny })
	web := rule(func(r *Rule) { r.ToPort = "80,443" })
	for _, c := range []struct {
		name             string
		e, r             Rule
		covers, overlaps bool
	}{
		{"itself", web, web, true, true},
		{"one address of a port open to all", web, rule(func(r *Rule) { r.From, r.ToPort = "192.0.2.7", "443" }), true, true},
		{"all ports of an address", web, rule(func(r *Rule) { r.From = "192.0.2.7" }), false, true},
		{"another port", web, rule(func(r *Rule) { r.ToPort = "22" }), false, false},
		{"a range", rule(func(r *Rule) { r.ToPort = "8000:8100" }), rule(func(r *Rule) { r.ToPort = "8080" }), true, true},
		{"a range at its end", rule(func(r *Rule) { r.ToPort = "8080" }), rule(func(r *Rule) { r.ToPort = "8000:8080" }), false, true},
		{"another protocol", web, rule(func(r *Rule) { r.Proto, r.ToPort = ProtoUDP, "443" }), false, false},
		{"every protocol", all, rule(func(r *Rule) { r.Proto = ProtoGRE }), true, true},
		{"a port of TCP and UDP beside GRE", rule(func(r *Rule) { r.Proto, r.ToPort = ProtoAny, "53" }), rule(func(r *Rule) { r.Proto = ProtoGRE }), false, false},
		{"another direction", all, rule(func(r *Rule) { r.Direction = DirOut }), false, false},
		{"one interface", rule(func(r *Rule) { r.InIface = "eth0" }), web, false, true},
		{"two interfaces", rule(func(r *Rule) { r.InIface = "eth0" }), rule(func(r *Rule) { r.InIface = "eth1" }), false, false},
		{"a wider network", rule(func(r *Rule) { r.From = "192.0.2.0/24" }), rule(func(r *Rule) { r.From = "192.0.2.128/25" }), true, true},
		{"a narrower network", rule(func(r *Rule) { r.From = "192.0.2.128/25" }), rule(func(r *Rule) { r.From = "192.0.2.0/24" }), false, true},
		{"another network", rule(func(r *Rule) { r.From = "192.0.2.0/24" }), rule(func(r *Rule) { r.From = "198.51.100.0/24" }), false, false},
		{"another destination", rule(func(r *Rule) { r.To = "192.0.2.1" }), rule(func(r *Rule) { r.To = "192.0.2.2" }), false, false},
		{"outside the model", Rule{Direction: DirIn, From: Any, To: Any, Proto: ProtoAny, Raw: "x"}, web, false, false},
	} {
		if got := Covers(c.e, c.r); got != c.covers {
			t.Errorf("%s: Covers = %t", c.name, got)
		}
		if got := Overlaps(c.e, c.r); got != c.overlaps {
			t.Errorf("%s: Overlaps = %t", c.name, got)
		}
	}
}
