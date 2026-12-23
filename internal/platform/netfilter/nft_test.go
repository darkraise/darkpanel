package netfilter

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// nfRecorded holds hosts whose Docker keeps its rules in nftables, one
// directory per system.
var nfRecorded = filepath.Join("..", "..", "modules", "firewall", "dockerfw", "testdata", "nftables")

func nfRead(t *testing.T, path string, v6 bool) (*Table, map[string]NFTHook) {
	t.Helper()
	data, err := os.ReadFile(path) //nolint:gosec // G304: a recording under testdata
	if err != nil {
		t.Fatal(err)
	}
	table, hooks, err := ParseNFT(bytes.NewReader(data), v6)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return table, hooks
}

// TestParseNFTCaptures: what the nft of five systems lists of Docker's tables
// and of Darkpanel's is read whole.
func TestParseNFTCaptures(t *testing.T) {
	want := map[string]string{ // a rule as it is listed, without its counter, and what it is in iptables
		`iifname != "docker0" ip daddr 203.0.113.1 tcp dport 8082 dnat to 172.17.0.2:80 comment "DNAT"`:   "-d 203.0.113.1/32 ! -i docker0 -p tcp -m multiport --dports 8082 -m comment --comment DNAT -j DNAT --to-destination 172.17.0.2:80",
		`fib daddr type local jump nat-prerouting-and-output`:                                             "-m addrtype --dst-type LOCAL -j nat-prerouting-and-output",
		`iifname "vapart" ip daddr 172.23.0.2 tcp dport 80 ct original ip daddr != 172.23.0.2 accept`:     "-d 172.23.0.2/32 -i vapart -p tcp -m multiport --dports 80 -m conntrack ! --ctorigdst 172.23.0.2 -j ACCEPT",
		`iifname != "vsource" tcp dport 7007 dnat to 172.25.0.2:81 comment "DNAT"`:                        "! -i vsource -p tcp -m multiport --dports 7007 -m comment --comment DNAT -j DNAT --to-destination 172.25.0.2:81",
		`oifname != "vsource" ip saddr 172.25.0.0/24 snat to 203.0.113.1 comment "SNAT"`:                  "-s 172.25.0.0/24 ! -o vsource -m comment --comment SNAT -j SNAT --to-source 203.0.113.1",
		`ip daddr 172.18.0.2 udp dport 53 ct original proto-dst 5054 jump dp-b-6730ab15f53d`:              "-d 172.18.0.2/32 -p udp -m multiport --dports 53 -m conntrack --ctorigdstport 5054 -j dp-b-6730ab15f53d",
		`iifname "br-*" jump from-bridge`:                                                                 "-i br-+ -j from-bridge",
		`meta mark set meta mark & 0xfeffffff`:                                                            "-j MARK --set-xmark 0x0/0x1000000",
		`limit rate 3/minute burst 10 packets log prefix "[DARKPANEL DOCKER DENY] "`:                      `-m limit --limit 3/min --limit-burst 10 -j LOG --log-prefix "[DARKPANEL DOCKER DENY] "`,
		`ct state established,related accept`:                                                             "-m conntrack --ctstate RELATED,ESTABLISHED -j ACCEPT",
		`iifname != "br-" ip6 saddr != fe80::/10 tcp dport 8443 dnat to [fd00:dead::2]:80 comment "DNAT"`: "! -s fe80::/10 ! -i br- -p tcp -m multiport --dports 8443 -m comment --comment DNAT -j DNAT --to-destination [fd00:dead::2]:80",
		`meta l4proto ipv6-icmp accept comment "ICMP"`:                                                    "-p ipv6-icmp -m comment --comment ICMP -j ACCEPT",

		`ip daddr 172.24.0.2 iifname != { "ext0", "vtrusting", "tailscale0" } drop comment "DROP DIRECT ACCESS"`: `-d 172.24.0.2/32 -m iifname ! --iifname ext0 vtrusting tailscale0 -m comment --comment "DROP DIRECT ACCESS" -j DROP`,
	}
	seen := map[string]bool{}
	for _, system := range []string{"debian-12", "debian-13", "ubuntu-22.04", "ubuntu-24.04", "ubuntu-26.04"} {
		for _, f := range []struct {
			file  string
			v6    bool
			other string // the family whose rules are left out
			hooks map[string]NFTHook
		}{
			{"ip-docker-bridges.txt", false, "", nil}, {"ip6-docker-bridges.txt", true, "", nil},
			{"inet-darkpanel_docker.txt", false, "ip6 ", map[string]NFTHook{"gate": {"filter", "forward", -10}}},
			{"inet-darkpanel_docker.txt", true, "ip ", map[string]NFTHook{"gate": {"filter", "forward", -10}}},
		} {
			path := filepath.Join(nfRecorded, system, "nft", f.file)
			table, hooks := nfRead(t, path, f.v6)
			if f.hooks == nil {
				f.hooks = map[string]NFTHook{
					"raw-PREROUTING": {"filter", "prerouting", -300}, "nat-PREROUTING": {"nat", "prerouting", -100}, "nat-OUTPUT": {"nat", "output", -100},
					"filter-FORWARD": {"filter", "forward", 0}, "nat-POSTROUTING": {"nat", "postrouting", 100},
				}
			}
			for name, h := range f.hooks {
				if c := table.Chain(name); hooks[name] != h || c == nil || !c.Builtin || c.Policy != "ACCEPT" {
					t.Errorf("%s: base chain %s is at %+v (%+v), want %+v and policy ACCEPT", path, name, hooks[name], c, h)
				}
			}
			if len(hooks) != len(f.hooks) {
				t.Errorf("%s: %d base chains, want %d", path, len(hooks), len(f.hooks))
			}

			byLine := map[int][]Rule{}
			for _, c := range table.Chains {
				for _, r := range c.Rules {
					byLine[r.Line] = append(byLine[r.Line], r)
				}
			}
			data, err := os.ReadFile(path) //nolint:gosec // G304: a recording under testdata
			if err != nil {
				t.Fatal(err)
			}
			inChain := false
			for i, line := range strings.Split(string(data), "\n") {
				line, isRule := strings.CutPrefix(line, "\t\t")
				if !isRule {
					inChain = strings.HasPrefix(line, "\tchain ")
					continue
				}
				if !inChain || strings.HasPrefix(line, "type ") {
					continue
				}
				line = nftText(line)
				rules := byLine[i+1]
				if f.other != "" && (strings.HasPrefix(line, f.other) || strings.Contains(line, " "+f.other+"daddr ")) {
					if len(rules) != 0 {
						t.Errorf("%s: %q is of the other family and gave %d rules", path, line, len(rules))
					}
					continue
				}
				if len(rules) == 0 || rules[0].Text != line {
					t.Errorf("%s: %q gave the rules %+v", path, line, rules)
					continue
				}
				if rules[0].Opaque() {
					t.Errorf("%s: %q is unread: %q", path, line, rules[0].Unsupported)
				}
				if bridge := "br-"; strings.Contains(line, `"`+bridge) && strings.Contains(line, "ip6 saddr") {
					line = line[:strings.Index(line, bridge)+3] + line[strings.Index(line, bridge)+15:]
					rules[0].In.Name = bridge
				}
				if key, ok := want[line]; ok {
					seen[line] = true
					if got := Key(rules[0], f.v6); got != key {
						t.Errorf("%s: %q is %s, want %s", path, line, got, key)
					}
				}
			}
			if f.file != "inet-darkpanel_docker.txt" {
				// A rule on a map is one for each of its entries.
				if in := table.Chain("filter-FORWARD").Rules; len(in) < 4 || !in[0].Target.Chain || in[0].Target.Name != "filter-forward-in__"+in[0].Out.Name {
					t.Errorf("%s: the bridges lead to %+v", path, in)
				}
				continue
			}
			// A rule that marks and accepts is two.
			mark := table.Chain("from-bridge").Rules
			if len(mark) != 3 || Key(mark[1], f.v6) != "-j MARK --set-xmark 0x1000000/0x1000000" || Key(mark[2], f.v6) != "-j ACCEPT" || mark[1].Text != mark[2].Text {
				t.Errorf("%s: from-bridge is %+v", path, mark)
			}
		}
	}
	for line := range want {
		if !seen[line] {
			t.Errorf("no system has the rule %q", line)
		}
	}
	// A set of anything but plain names of interfaces is not read.
	for _, set := range []string{`iifname { "a" "b" }`, `iifname { "a", }`, `iifname { }`, `iifname { "a", b }`, `iifname { "a+" }`, `ip saddr { 10.0.0.1, 10.0.0.2 }`} {
		table, _, err := ParseNFT(strings.NewReader("table ip t {\n\tchain c {\n\t\t"+set+" drop\n\t}\n}\n"), false)
		if err != nil {
			t.Fatal(err)
		}
		if rules := table.Chains[0].Rules; len(rules) != 1 || !rules[0].Opaque() || rules[0].Target.Name != "DROP" {
			t.Errorf("%q gave %+v, want it unread beside what is understood", set, rules)
		}
	}
	// Docker 29.10.2 writes these for options that no recorded host has.
	for line, key := range map[string]string{
		`meta mark 0x00000002 counter packets 0 bytes 0 accept comment "ALLOW FW MARK"`:                           "-m mark --mark 0x2 -m comment --comment \"ALLOW FW MARK\" -j ACCEPT",
		`meta mark & 0x0000000f == 0x00000002 counter packets 0 bytes 0 accept`:                                   "-m mark --mark 0x2/0xf -j ACCEPT",
		`iifname "br-x" icmpv6 type { nd-neighbor-solicit, nd-neighbor-advert } counter packets 0 bytes 0 accept`: "-i br-x -p ipv6-icmp -m icmp6 --icmpv6-type nd-neighbor-solicit,nd-neighbor-advert -j ACCEPT",
	} {
		table, _, err := ParseNFT(strings.NewReader("table ip6 docker-bridges {\n\tchain c {\n\t\t"+line+"\n\t}\n}\n"), true)
		if err != nil {
			t.Fatal(err)
		}
		if rules := table.Chains[0].Rules; len(rules) != 1 || Key(rules[0], true) != key {
			t.Errorf("%q gave %+v, want %s", line, rules, key)
		}
	}
}

// FuzzParseNFT feeds arbitrary text to ParseNFT: it must not panic, and a rule
// is either read whole or opaque, so a word that nft does not have makes every
// rule opaque that it is added to.
func FuzzParseNFT(f *testing.F) {
	fz5Seeds(f,
		filepath.Join(nfRecorded, "debian-12", "nft", "i*.txt"),
		filepath.Join("..", "..", "modules", "firewall", "dockerfw", "testdata", "gate", "*.nft"),
		filepath.Join("..", "..", "modules", "firewall", "loaded", "testdata", "nft", "*.txt"),
	)
	f.Add("table ip t {\n\tchain c {\n\t\tjump {\n\t\t\taccept\n\t\t}\n\t}\n}\n")
	f.Fuzz(func(t *testing.T, in string) {
		for _, v6 := range []bool{false, true} {
			table, _, err := ParseNFT(strings.NewReader(in), v6)
			if err != nil {
				continue
			}
			for _, c := range table.Chains {
				for _, r := range c.Rules {
					Key(r, v6)
					if r.Opaque() || strings.Contains(r.Text, " vmap ") {
						continue
					}
					more := "table ip t {\n\tchain c {\n\t\t" + r.Text + " zzz\n\t}\n}\n"
					if strings.Contains(r.Text, "#") {
						continue
					}
					again, _, err := ParseNFT(strings.NewReader(more), v6)
					if err != nil {
						t.Fatalf("%q was read and with a word more is an error: %v", r.Text, err)
					}
					for _, r := range again.Chains[0].Rules {
						if !r.Opaque() {
							t.Fatalf("%q was read as if the last word did not stand there: %+v", r.Text, r)
						}
					}
				}
			}
		}
	})
}
