package loaded

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/platform/netfilter"
)

// The nftables.conf that Debian and Ubuntu ship, as nft lists it once it is
// loaded: three chains that let everything pass.
const brStock = `table inet filter {
	chain input {
		type filter hook input priority filter; policy accept;
	}

	chain forward {
		type filter hook forward priority filter; policy accept;
	}

	chain output {
		type filter hook output priority filter; policy accept;
	}
}
`

const brDrops = `table inet filter {
	chain input {
		type filter hook input priority filter; policy drop;
		iif "lo" accept
		ct state established,related accept
		tcp dport 22 accept
	}

	chain forward {
		type filter hook forward priority filter; policy accept;
	}
}
`

// The wiki's set for a server, https://wiki.nftables.org, "Simple ruleset for a
// server".
const brServer = `table inet firewall {
	chain inbound_ipv4 {
	}

	chain inbound_ipv6 {
		icmpv6 type { nd-router-advert, nd-neighbor-solicit, nd-neighbor-advert } accept
	}

	chain inbound {
		type filter hook input priority filter; policy drop;
		ct state vmap { invalid : drop, established : accept, related : accept }
		iifname "lo" accept
		meta protocol vmap { ip : jump inbound_ipv4, ip6 : jump inbound_ipv6 }
		tcp dport { 22, 80, 443 } accept
	}

	chain forward {
		type filter hook forward priority filter; policy drop;
	}
}
`

const brRoutes6 = `table ip6 routes {
	chain pre {
		type filter hook forward priority filter - 5; policy drop;
	}

	chain fwd {
		type filter hook forward priority filter; policy drop;
		oifname "eth1" accept
	}
}
`

// brHost answers the version checks of a host whose iptables is of the given
// variant, "" for a host without one.
func brHost(variant string, answers map[string]ldResult) *ldRunner {
	x := &ldRunner{answers: map[string]ldResult{}}
	for _, tool := range []string{"iptables", "ip6tables"} {
		x.answers["/usr/sbin/"+tool+" --version"] = ldResult{out: tool + " v1.8.9 (" + variant + ")\n"}
		if variant == "" {
			x.answers["/usr/sbin/"+tool+" --version"] = ldResult{err: ldMissing("/usr/sbin/" + tool)}
		}
	}
	for k, v := range answers {
		x.answers[k] = v
	}
	return x
}

// brNative answers nft for tables, each a name ("inet filter") and what nft
// lists of it.
func brNative(tables ...string) map[string]ldResult {
	out := map[string]ldResult{}
	var list strings.Builder
	for t := range slices.Chunk(tables, 2) {
		list.WriteString("table " + t[0] + "\n")
		out["/usr/sbin/nft list table "+t[0]] = ldResult{out: t[1]}
	}
	out["/usr/sbin/nft list tables"] = ldResult{out: list.String()}
	return out
}

func brRead(t *testing.T, x *ldRunner, nftLoaded bool, procNet string) fwstate.Loaded {
	t.Helper()
	r := fhReader(nftLoaded)
	r.Bare = true
	st, err := r.read(context.Background(), ldEnv(x, nil), procNet)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// TestBareReader: a host without UFW is read without running a program that
// makes the kernel load a module. What is there filters, and what is not
// there does not.
func TestBareReader(t *testing.T) {
	versions := []string{"/usr/sbin/iptables --version", "/usr/sbin/ip6tables --version"}
	nft := func(tables ...string) []string {
		out := append(slices.Clone(versions), "/usr/sbin/nft list tables")
		for _, name := range tables {
			out = append(out, "/usr/sbin/nft list table "+name)
		}
		return out
	}
	f2b := f2bRecording(t, "debian-13-sshd.nft")
	for _, tt := range []struct {
		name       string
		x          *ldRunner
		nftLoaded  bool
		legacy     string // the legacy IPv4 tables the kernel lists
		calls      []string
		reasons    []string
		refuses    []fwstate.Refusal
		neighbours int
		rules4     int // rules read for IPv4
	}{
		{name: "nothing installed, nothing loaded", x: brHost("", nil)},
		{name: "iptables installed, nothing loaded", x: brHost("nf_tables", nil)},
		{name: "iptables-legacy installed, nothing loaded", x: brHost("legacy", nil)},
		{name: "fail2ban alone", x: brHost("", brNative("inet f2b-table", f2b)), nftLoaded: true,
			calls: nft("inet f2b-table"), neighbours: 1},
		{name: "the distribution's own file and fail2ban", x: brHost("", brNative("inet filter", brStock, "inet f2b-table", f2b)), nftLoaded: true,
			calls: nft("inet filter", "inet f2b-table"), neighbours: 1},
		{name: "a set made by hand", x: brHost("", brNative("inet filter", brDrops)), nftLoaded: true, calls: nft("inet filter"),
			reasons: []string{`nft table inet filter: base chain "input" on hook "input" has 3 rule(s) and policy drop`},
			refuses: []fwstate.Refusal{{Hook: "ip input", Trusts: []string{"lo"}}, {Hook: "ip6 input", Trusts: []string{"lo"}}}},
		{name: "the wiki's set for a server", x: brHost("", brNative("inet firewall", brServer)), nftLoaded: true, calls: nft("inet firewall"),
			reasons: []string{
				`nft table inet firewall: base chain "inbound" on hook "input" has 4 rule(s) and policy drop`,
				`nft table inet firewall: base chain "forward" on hook "forward" has 0 rule(s) and policy drop`,
			}, refuses: []fwstate.Refusal{{Hook: "ip input", Trusts: []string{"lo"}}, {Hook: "ip6 input", Trusts: []string{"lo"}}, {Hook: "ip forward"}, {Hook: "ip6 forward"}}},
		{name: "a set that is switched off", x: brHost("", brNative("inet filter", strings.Replace(brDrops, "{\n", "{\n\tflags dormant\n\n", 1))), nftLoaded: true, calls: nft("inet filter"),
			reasons: []string{`nft table inet filter: base chain "input" on hook "input" has 3 rule(s) and policy drop`}},
		{name: "a set that filters one interface alone", x: brHost("", brNative("inet filter", strings.Replace(brDrops, `iif "lo"`, `iifname != "wg0"`, 1))), nftLoaded: true, calls: nft("inet filter"),
			reasons: []string{`nft table inet filter: base chain "input" on hook "input" has 3 rule(s) and policy drop`}},
		{name: "a set for forwarded IPv6", x: brHost("", brNative("ip6 routes", brRoutes6)), nftLoaded: true, calls: nft("ip6 routes"),
			reasons: []string{
				`nft table ip6 routes: base chain "pre" on hook "forward" has 0 rule(s) and policy drop`,
				`nft table ip6 routes: base chain "fwd" on hook "forward" has 1 rule(s) and policy drop`,
			}, refuses: []fwstate.Refusal{{Hook: "ip6 forward"}, {Hook: "ip6 forward", Trusts: []string{"eth1"}}}},
		{name: "tables without the tool to list them", x: brHost("", map[string]ldResult{"/usr/sbin/nft list tables": {err: ldMissing("/usr/sbin/nft")}}), nftLoaded: true,
			calls: nft(), reasons: []string{nftMissing}},
		{name: "legacy tables without a tool", x: brHost("", map[string]ldResult{"/usr/sbin/iptables-legacy-save -t filter": {err: ldMissing("/usr/sbin/iptables-legacy-save")}}),
			legacy: "filter\n", calls: []string{"/usr/sbin/iptables-legacy-save -t filter"},
			reasons: []string{"the kernel holds legacy iptables rules, and /usr/sbin/iptables-legacy-save is not installed to read them"}},
		{name: "legacy tables under iptables-nft", x: brHost("nf_tables", map[string]ldResult{"/usr/sbin/iptables-legacy-save -t filter": {out: ldLegacyFilter}}),
			legacy: "filter\n", calls: []string{"/usr/sbin/iptables-legacy-save -t filter"}, rules4: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			st := brRead(t, tt.x, tt.nftLoaded, fhProcNet(t, tt.legacy, ""))
			if !slices.Equal(tt.x.calls, tt.calls) {
				t.Errorf("ran %q, want %q", tt.x.calls, tt.calls)
			}
			if !slices.Equal(st.Unsupported, tt.reasons) || !reflect.DeepEqual(st.Refuses, tt.refuses) || len(st.Neighbours) != tt.neighbours {
				t.Errorf("unsupported %q, refuses %q, %d neighbours; want %q, %q, %d", st.Unsupported, st.Refuses, len(st.Neighbours), tt.reasons, tt.refuses, tt.neighbours)
			}
			if st.V4 == nil || st.V6 == nil {
				t.Fatalf("v4 %v, v6 %v; want a ruleset for both", st.V4, st.V6)
			}
			n := 0
			for _, tb := range st.V4.Tables {
				for _, c := range tb.Chains {
					n += len(c.Rules)
				}
			}
			if n != tt.rules4 || len(st.V6.Tables) != 0 {
				t.Errorf("%d IPv4 rules and %d IPv6 tables, want %d and none", n, len(st.V6.Tables), tt.rules4)
			}
		})
	}
}

// TestBareReaderReadsWhatIsLoaded: with iptables-nft and nf_tables loaded the
// host is read as one with UFW is, and each family is judged by its own
// tables, whichever variants the two tools are of.
func TestBareReaderReadsWhatIsLoaded(t *testing.T) {
	answer := func() *ldRunner {
		x := ldGolden(t, "debian-12", "rules")
		x.answers["/usr/sbin/nft list tables"] = ldResult{out: "table ip filter\ntable ip6 filter\n"}
		return x
	}
	want, err := fhReader(true).read(context.Background(), ldEnv(answer(), nil), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if got := brRead(t, answer(), true, t.TempDir()); !reflect.DeepEqual(got, want) {
		t.Errorf("a bare read of the same host differs:\n got %+v\nwant %+v", got, want)
	}

	x := answer()
	x.answers["/usr/sbin/iptables --version"] = ldResult{out: "iptables v1.8.9 (legacy)\n"}
	x.answers["/usr/sbin/iptables-legacy-save -t filter"] = ldResult{out: ldLegacyFilter}
	for _, table := range netfilter.Tables() {
		x.answers["/usr/sbin/iptables-nft-save -t "+table] = ldResult{out: fhEmpty(table)}
	}
	st := brRead(t, x, true, fhProcNet(t, "filter\n", ""))
	if len(st.Unsupported) != 0 || len(st.V4.Tables) != 1 || len(st.V6.Tables) != len(netfilter.Tables()) {
		t.Errorf("two variants: unsupported %q, %d and %d tables; want the legacy one for IPv4 and the five of ip6tables", st.Unsupported, len(st.V4.Tables), len(st.V6.Tables))
	}
}

func TestBareReaderErrors(t *testing.T) {
	r := fhReader(false)
	r.Bare = true
	x := brHost("", map[string]ldResult{"/usr/sbin/iptables-legacy-save -t filter": {code: 1, stderr: "permission denied\n"}})
	_, err := r.read(context.Background(), ldEnv(x, nil), fhProcNet(t, "filter\n", ""))
	if want := "loaded: /usr/sbin/iptables-legacy-save -t filter exited with status 1: permission denied"; err == nil || err.Error() != want {
		t.Errorf("err = %v, want %q", err, want)
	}
	r = fhReader(true)
	r.Bare = true
	x = brHost("", map[string]ldResult{"/usr/sbin/iptables --version": {err: context.DeadlineExceeded}})
	if _, err := r.read(context.Background(), ldEnv(x, nil), t.TempDir()); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want the deadline", err)
	}
}

// TestRefuses: the native chains that drop by default are named beside the
// reasons on a host with UFW too.
func TestRefuses(t *testing.T) {
	x := ldGolden(t, "debian-12", "rules")
	for k, v := range brNative("inet dpforeign", string(nftTestRead(t, "inet-dpforeign.txt"))) {
		x.answers[k] = v
	}
	st, err := fhReader(true).read(context.Background(), ldEnv(x, nil), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if want := []fwstate.Refusal{{Hook: "ip forward"}, {Hook: "ip6 forward"}}; !reflect.DeepEqual(st.Refuses, want) {
		t.Errorf("refuses %q, want %q", st.Refuses, want)
	}
}
