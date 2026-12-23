package eval

import (
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
)

// TestFirstPacket: with Packet.First the lists of -m recent hold the source
// only from this walk and a rate has credit left. What the kernel does with
// the first connection of a fresh source by such rules was tried with
// iptables 1.8.11 on Linux 7.0.
func TestFirstPacket(t *testing.T) {
	const ssh = "-A INPUT -p tcp -m tcp --dport 22 "
	const side = " --mask 255.255.255.255 --rsource"
	set := ssh + "-m recent --set --name L" + side + "\n"
	ask := func(question string) string { return ssh + "-m recent " + question + " --name L" + side + " -j DROP\n" }
	for _, tt := range []struct {
		name, rules string
		verdict     fwstate.Verdict
		reason      string
	}{
		{"a list that does not hold the source", ask("--rcheck"), fwstate.Accept, ""},
		{"a negated question", ask("! --rcheck"), fwstate.Drop, "INPUT#1 drops"},
		{"a negated question of --update", ask("! --update --seconds 60"), fwstate.Drop, "INPUT#1 drops"},
		{"the packet itself is on the list", set + ask("--rcheck"), fwstate.Drop, "INPUT#2 drops"},
		{"one hit is enough", set + ask("--rcheck --seconds 60 --hitcount 1"), fwstate.Drop, ""},
		{"two hits are not there yet", set + ask("--rcheck --seconds 60 --hitcount 2"), fwstate.Accept, ""},
		{"two rules count twice", set + set + ask("--rcheck --hitcount 2"), fwstate.Drop, ""},
		{"an --update that matches counts", set + strings.TrimSuffix(ask("--update"), " -j DROP\n") + "\n" + ask("--rcheck --hitcount 2"), fwstate.Drop, ""},
		{"an --update that does not match counts nothing", set + strings.TrimSuffix(ask("--update --hitcount 2"), " -j DROP\n") + "\n" + ask("--rcheck --hitcount 2"), fwstate.Accept, ""},
		{"a negated --update that matches counts", set + strings.TrimSuffix(ask("! --update --hitcount 2"), " -j DROP\n") + "\n" + ask("--rcheck --hitcount 2"), fwstate.Drop, ""},
		{"a negated --update puts nothing on a list", strings.TrimSuffix(ask("! --update"), " -j DROP\n") + "\n" + ask("--rcheck"), fwstate.Accept, ""},
		{"matches run in order", "-A INPUT -p tcp -m recent --set --name L" + side + " -m tcp --dport 9999\n" + ask("--rcheck"), fwstate.Drop, "INPUT#2 drops"},
		{"a match that fails first keeps the packet off the list", "-A INPUT -p tcp -m tcp --dport 9999 -m recent --set --name L" + side + "\n" + ask("--rcheck"), fwstate.Accept, ""},
		{"another list", strings.Replace(set, "--name L", "--name M", 1) + ask("--rcheck"), fwstate.Accept, ""},
		{"--remove takes the source off", set + strings.TrimSuffix(ask("--remove"), " -j DROP\n") + "\n" + ask("--rcheck"), fwstate.Accept, ""},
		{"--remove finds no source", ask("--remove"), fwstate.Accept, ""},
		{"a negated --set does not match", ask("! --set"), fwstate.Accept, ""},
		{"a negated --set counts", strings.Replace(set, "--set", "! --set", 1) + ask("--rcheck"), fwstate.Drop, "INPUT#2 drops"},
		{"ufw limit", ssh + "-m conntrack --ctstate NEW -m recent --set --name DEFAULT" + side + "\n" +
			ssh + "-m conntrack --ctstate NEW -m recent --update --seconds 30 --hitcount 6 --name DEFAULT" + side + " -j DROP\n", fwstate.Accept, ""},
		{"a rate", ssh + "-m limit --limit 1/min --limit-burst 1 -j ACCEPT\n" + ssh + "-j DROP\n", fwstate.Accept, ""},

		// Anybody's earlier packets may have put the host's own address on a
		// list of destinations.
		{"a list of destinations", ssh + "-m recent --rcheck --name L --mask 255.255.255.255 --rdest -j DROP\n", fwstate.Unknown, "match recent"},
		{"onto a list of destinations", ssh + "-m recent --set --name L --mask 255.255.255.255 --rdest -j DROP\n", fwstate.Drop, ""},
		{"a list that may hold the packet", ssh + "-m statistic --mode random --probability 0.5 -m recent --set --name L" + side + "\n" + ask("--rcheck"), fwstate.Unknown, "INPUT#2: match recent"},
		{"chance", ssh + "-m statistic --mode random --probability 0.5 -j DROP\n", fwstate.Unknown, "match statistic"},

		// What the parser cannot read matters only where the rest of the rule
		// may match.
		{"an address set for this port", ssh + "-m set --match-set banned src -j DROP\n", fwstate.Unknown, "INPUT#1: match set"},
		{"an address set for another port", "-A INPUT -p tcp -m multiport --dports 80,443 -m set --match-set banned src -j DROP\n", fwstate.Accept, ""},
		{"another port after the address set", "-A INPUT -p tcp -m set --match-set banned src -m tcp --dport 80 -j DROP\n", fwstate.Accept, ""},
		{"a target for another port", "-A INPUT -p tcp -m tcp --dport 80 -j NFQUEUE --queue-num 0\n", fwstate.Accept, ""},
		{"a target for this port", ssh + "-j NFQUEUE --queue-num 0\n", fwstate.Unknown, "INPUT#1: target NFQUEUE"},
		{"an option that cannot be read", "-A INPUT -p tcp -m tcp --dport -m set --match-set banned src -j DROP\n", fwstate.Unknown, "--dport with 0 values"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rs := evalRuleset(t, "*filter\n:INPUT ACCEPT [0:0]\n:FORWARD ACCEPT [0:0]\n:OUTPUT ACCEPT [0:0]\n"+tt.rules+"COMMIT\n")
			p := evalPacket()
			p.First = true
			evalCheck(t, Evaluate(rs, p, nil), tt.verdict, nil, tt.reason)
		})
	}
}

// TestFirstIsAsked: without Packet.First, as the lockout guard walks, a rate,
// a list and a rule that cannot be read stay undecided.
func TestFirstIsAsked(t *testing.T) {
	for _, m := range []string{"-m limit --limit 3/min", "-m recent --rcheck --name L --mask 255.255.255.255 --rsource", "-m recent ! --rcheck --name L --mask 255.255.255.255 --rsource",
		"-m recent --set --name L --mask 255.255.255.255 --rsource"} {
		got := Evaluate(evalRuleset(t, matchFilter(m)), evalPacket(), nil)
		evalCheck(t, got, fwstate.Unknown, nil, "depends on rates or earlier packets")
	}
	got := Evaluate(evalRuleset(t, matchFilter("-p tcp -m tcp --dport 80 -m set --match-set banned src")), evalPacket(), nil)
	evalCheck(t, got, fwstate.Unknown, nil, "match set")
}
