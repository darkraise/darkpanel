package loaded

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// The captures were made with nft 1.0.2, 1.0.6, 1.0.9 and 1.1.3, which
// print them byte for byte alike.
const nftTestDir = "testdata/nft"

func nftTestRead(t testing.TB, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(nftTestDir, name)) //nolint:gosec // G304: a fixed name under testdata
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestParseNFTTables(t *testing.T) {
	tables, bad := parseNFTTables(nftTestRead(t, "tables.txt"))
	want := []nftTable{{"inet", "dpforeign"}, {"netdev", "dpnetdev"}, {"ip", "dpnat"}, {"ip6", "dpsetonly"}, {"ip", "filter"}}
	if !reflect.DeepEqual(tables, want) || bad != nil {
		t.Errorf("tables %v, bad %q", tables, bad)
	}
	tables, bad = parseNFTTables([]byte("table ip a\n\ntable ip b c\ntable\nchain ip x\n  table inet -dash  \n"))
	if want := []nftTable{{"ip", "a"}, {"inet", "-dash"}}; !reflect.DeepEqual(tables, want) {
		t.Errorf("tables %v, want %v", tables, want)
	}
	if want := []string{"table ip b c", "table", "chain ip x"}; !reflect.DeepEqual(bad, want) {
		t.Errorf("bad %q, want %q", bad, want)
	}
}

func TestParseNFTTableCaptures(t *testing.T) {
	cases := map[string][]nftChain{
		"inet-dpforeign.txt": {
			{Name: "empty", Base: true, Hook: "input", Policy: "accept"},
			{Name: "dropper", Base: true, Hook: "forward", Policy: "drop"},
			{Name: "ruled", Base: true, Hook: "input", Policy: "accept", Rules: 2},
			{Name: "regular", Rules: 2},
			{Name: "commented", Base: true, Hook: "output", Policy: "accept"},
		},
		"netdev-dpnetdev.txt": {{Name: "ingress", Base: true, Hook: "ingress", Policy: "accept"}},
		"ip-dpnat.txt":        {{Name: "post", Base: true, Hook: "postrouting", Policy: "accept", Rules: 1}},
		"ip6-dpsetonly.txt":   {{Name: "regular", Rules: 1}},
	}
	for name, want := range cases {
		got, dormant, err := parseNFTTable(nftTestRead(t, name))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !reflect.DeepEqual(got, want) || dormant {
			t.Errorf("%s:\n got %+v, dormant %v\nwant %+v", name, got, dormant, want)
		}
	}
}

func TestParseNFTTableShapes(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want []nftChain
	}{
		{"empty table", "table ip t {\n}\n", nil},
		{"multi-line statement", "table inet t {\n\tchain c {\n\t\ttype filter hook input priority 0; policy accept;\n" +
			"\t\ttcp dport vmap {\n\t\t\t22 : accept,\n\t\t\t80 : drop\n\t\t}\n\t\tdrop\n\t}\n}\n",
			[]nftChain{{Name: "c", Base: true, Hook: "input", Policy: "accept", Rules: 2, Trusts: []string{"*"}}}},
		{"braces in strings", "table ip t {\n\tchain \"odd name\" {\n\t\tcomment \"{ not a block\"\n" +
			"\t\ttype filter hook output priority 0; policy drop;\n\t\tmeta mark 1 counter comment \"}}\" accept\n\t}\n}\n",
			[]nftChain{{Name: "odd name", Base: true, Hook: "output", Policy: "drop", Rules: 1, Trusts: []string{"*"}}}},
		{"policy on its own line", "table ip t {\n\tchain c {\n\t\ttype filter hook input priority 0;\n\t\tpolicy drop;\n\t}\n}\n",
			[]nftChain{{Name: "c", Base: true, Hook: "input", Policy: "drop"}}},
		{"no policy printed", "table ip t {\n\tchain c {\n\t\ttype filter hook input priority 0;\n\t}\n}\n",
			[]nftChain{{Name: "c", Base: true, Hook: "input"}}},
		{"netdev devices", "table netdev t {\n\tchain c {\n\t\ttype filter hook ingress priority 0; policy accept;\n" +
			"\t\tdevices = { eth0, eth1 }\n\t}\n}\n",
			[]nftChain{{Name: "c", Base: true, Hook: "ingress", Policy: "accept"}}},
		{"objects skipped", "table ip t {\n\tflags dormant\n\tcounter cnt {\n\t\tpackets 0 bytes 0\n\t}\n" +
			"\tmap m {\n\t\ttype ipv4_addr : verdict\n\t\telements = { 192.0.2.1 : drop,\n\t\t\t     192.0.2.2 : accept }\n\t}\n}\n",
			nil},
	}
	for _, c := range cases {
		got, _, err := parseNFTTable([]byte(c.in))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s:\n got %+v\nwant %+v", c.name, got, c.want)
		}
	}
}

func TestParseNFTTableErrors(t *testing.T) {
	cases := map[string]string{
		"":                                   "the table block is missing or not closed",
		"table ip t {\n\tchain c {\n\t}\n":   "the table block is missing or not closed",
		"table ip t {\n}\n}\n":               "want one table block",
		"table ip t {\n}}\n":                 "unbalanced braces",
		"table ip t {\n}\ntable ip u {\n}\n": "want one table block",
		"chain c {\n}\n":                     "want one table block",
		"table ip t {\n\tcomment \"x\n}\n":   "unterminated string",
		"table ip t { }\n":                   "want one table block",
		"table ip t {\n" + strings.Repeat("x", maxNFTLine+1) + "\n}\n": "token too long",
	}
	for in, want := range cases {
		_, _, err := parseNFTTable([]byte(in))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%.40q: err = %v, want %q", in, err, want)
		}
	}
}

func TestParseNFTTableDormant(t *testing.T) {
	for flags, want := range map[string]bool{"\tflags dormant\n": true, "\tflags dormant,persist\n": true, "\tflags owner,persist\n": false,
		"\tcomment \"flags dormant\"\n": false, "\tset s {\n\t\ttype ipv4_addr\n\t\tflags dormant\n\t}\n": false, "": false} {
		if _, dormant, err := parseNFTTable([]byte("table ip t {\n" + flags + "}\n")); err != nil || dormant != want {
			t.Errorf("%q: dormant %v, %v; want %v", flags, dormant, err, want)
		}
	}
}

// TestNFTTrusts: from which interfaces a chain may let in the first packet of
// a source to a port when it names neither. The statements are as nft 1.0.2,
// 1.0.6, 1.0.9, 1.1.3 and 1.1.6 print them.
func TestNFTTrusts(t *testing.T) {
	for _, tt := range []struct {
		trusts     string
		statements []string
	}{
		{"", []string{
			"drop", "return", "counter packets 0 bytes 0", "ct state invalid drop", "reject with icmpx admin-prohibited", "limit rate over 10/second burst 5 packets drop",
			`log prefix "accept this: " drop`, `log prefix "jump all " counter packets 0 bytes 0`, `tcp dport 23 drop comment "do not accept"`,
			"ct state established,related accept", "ct state { established, related } accept", "ct state vmap { invalid : drop, established : accept, related : accept }",
			"tcp dport 22 accept", "tcp dport { 22, 80, 443 } accept", "udp dport 10000-20000 accept", "tcp dport vmap { 22 : accept, 80 : jump other }", "tcp dport 9000-9100 jump other",
			"meta l4proto { tcp, udp } th dport 53 accept", "ct state new tcp dport 22 accept", `iifname "eth0" tcp dport 22 accept`, "udp dport 5353 ip daddr 224.0.0.251 accept",
			"ip saddr 203.0.113.7 accept", "ip saddr 192.168.1.0/24 counter packets 0 bytes 0 accept", "ip saddr { 10.0.0.0/8, 192.168.0.0/16 } accept", "ip6 saddr { fc00::/7, fe80::/10 } accept",
			"ip saddr 10.0.0.0/8 goto other", "meta l4proto icmp accept", "meta l4proto { icmp, ipv6-icmp } accept", "ip protocol { icmp, igmp, esp } accept", "ip6 nexthdr ipv6-icmp accept",
			"icmp type echo-request accept", "icmp type { destination-unreachable, echo-request } limit rate 5/second burst 5 packets accept",
			"icmpv6 type { nd-router-advert, nd-neighbor-solicit, nd-neighbor-advert } accept", "meta nfproto ipv4 igmp type membership-query accept",
			"jump none", `iifname "eth0" jump none`, "meta protocol vmap { ip : jump none, ip6 : jump none }",
		}},
		{"lo", []string{`iif "lo" accept`, `iifname "lo" accept comment "loop back"`, `iifname "lo" jump other`}},
		{"lo wg*", []string{`iifname { "lo", "wg*" } accept`, `iifname vmap { "lo" : accept, "wg*" : jump other }`, "jump inside"}},
		{"wg0", []string{`iifname "wg0" oifname "eth0" counter packets 0 bytes 0 accept`, `ct state new iifname "wg0" accept`}},
		{"*", []string{
			"accept", "counter packets 0 bytes 0 accept", "limit rate 10/second burst 5 packets accept", "meta mark 0x00000001 accept", "ct status dnat accept", "queue to 0",
			`iifname != "wg0" accept`, `iif != "lo" accept`, "iif 7 accept", "iifname @inside accept", `iifname vmap { "lo" : accept, * : jump other }`,
			"ct state new accept", "ct state { established, new } accept", "ct state != invalid accept", "ct state established,related,untracked accept", "ct state vmap @states",
			"ct state vmap { invalid : drop, established : accept, related : accept, new : jump other }", "meta l4proto { tcp, udp } accept", "meta l4proto tcp accept", "meta l4proto != tcp accept",
			"meta l4proto vmap { icmp : accept, tcp : jump other }", "ip protocol 253 accept", "tcp flags syn accept",
			"tcp dport 1-65535 accept", "tcp dport { 22, 1024-65535 } accept", "tcp dport != 22 accept", "tcp dport @ports accept", "tcp dport vmap @verdicts", "udp sport 53 accept",
			"meta l4proto . th dport { tcp . 22, udp . 53 } accept", "ip saddr . tcp dport { 10.0.0.1 . 22, 10.0.0.2 . 80 } accept",
			"ip saddr 0.0.0.0/0 accept", "ip saddr 0.0.0.0/1 accept", "ip saddr { 10.0.0.0/8, 128.0.0.0/1 } accept", "ip6 saddr ::/0 accept", "ip saddr != 10.0.0.0/8 accept", "ip saddr @office accept",
			"ip saddr 1.0.0.0-223.255.255.255 accept", "ct reply ip saddr 10.0.0.0/8 accept", "meta mark set ip saddr map { 10.0.0.1 : 0x00000001 } accept",
			`log prefix "tcp dport 22 " accept`, `log prefix "ct state established " accept`, "jump other", "goto other", "jump nested", "jump gone",
		}},
	} {
		for _, stmt := range tt.statements {
			chains, _, err := parseNFTTable([]byte("table inet t {\n\tchain c {\n\t\ttype filter hook input priority filter; policy drop;\n\t\t" + stmt + "\n\t}\n" +
				"\tchain nested {\n\t\tjump other\n\t}\n\tchain other {\n\t\ttcp dport 80 drop\n\t\taccept\n\t}\n\tchain none {\n\t\ticmp type echo-request accept\n\t}\n" +
				"\tchain inside {\n\t\tiifname { \"lo\", \"wg*\" } accept\n\t}\n}\n"))
			if err != nil {
				t.Fatalf("%s: %v", stmt, err)
			}
			if got := strings.Join(chains[0].Trusts, " "); got != tt.trusts {
				t.Errorf("%s: trusts %q, want %q", stmt, got, tt.trusts)
			}
		}
	}
}

func FuzzParseNFTTable(f *testing.F) {
	for _, name := range []string{"inet-dpforeign.txt", "netdev-dpnetdev.txt", "ip-dpnat.txt", "ip6-dpsetonly.txt", "tables.txt"} {
		f.Add(nftTestRead(f, name))
	}
	f.Add([]byte("table ip t {\n\tchain c {\n\t\ttcp dport vmap {\n\t\t\t22 : accept\n\t\t}\n\t}\n}\n"))
	f.Add([]byte("table ip t {\n\tflags dormant\n\tchain a {\n\t\tjump b\n\t}\n\tchain b {\n\t\tiifname { \"lo\", } goto a\n\t\tct state vmap { , : accept }\n\t\tip saddr / accept\n\t}\n}\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		chains, _, err := parseNFTTable(data)
		if err != nil && chains != nil {
			t.Fatal("chains returned with an error")
		}
		for _, c := range chains {
			if c.Rules < 0 || !c.Base && (c.Hook != "" || c.Policy != "") || c.Rules == 0 && c.Trusts != nil {
				t.Fatalf("inconsistent chain %+v", c)
			}
		}
		parseNFTTables(data)
	})
}
