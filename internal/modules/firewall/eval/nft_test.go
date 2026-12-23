package eval

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/modules/firewall/loaded"
	"github.com/darkraise/darkpanel/internal/platform/netfilter"
)

var nfSystems = []string{"debian-12", "debian-13", "ubuntu-22.04", "ubuntu-24.04", "ubuntu-26.04"}

func nfFile(t *testing.T, system, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("../dockerfw/testdata/nftables", system, name)) //nolint:gosec // G304: a recording under testdata
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// nfLoaded is the recorded state of a system whose Docker keeps its rules in
// nftables. edit changes the text of a table, named "v4-filter", "docker4",
// "docker6" or "gate"; one it leaves empty is not there.
func nfLoaded(t *testing.T, system string, edit func(table, text string) string) fwstate.Loaded {
	t.Helper()
	st := fwstate.Loaded{Variant: "nft", NFT: &fwstate.DockerNFT{}}
	for f, rs := range map[fwstate.Family]**netfilter.Ruleset{fwstate.V4: &st.V4, fwstate.V6: &st.V6} {
		*rs = &netfilter.Ruleset{}
		for _, table := range netfilter.Tables() {
			name := string(f) + "-" + table
			one, err := netfilter.Parse(strings.NewReader(edit(name, nfFile(t, system, "save/nft-"+name+".txt"))))
			if err != nil {
				t.Fatal(err)
			}
			(*rs).Tables = append((*rs).Tables, one.Tables...)
		}
	}
	for table, set := range map[string]func(text string){
		"docker4": func(text string) { loaded.SetDocker(st.NFT, fwstate.V4, []byte(text), nil) },
		"docker6": func(text string) { loaded.SetDocker(st.NFT, fwstate.V6, []byte(text), nil) },
		"gate":    func(text string) { loaded.SetGate(st.NFT, []byte(text), nil) },
	} {
		file := map[string]string{"docker4": "ip-docker-bridges", "docker6": "ip6-docker-bridges", "gate": "inet-darkpanel_docker"}[table]
		if text := edit(table, nfFile(t, system, "nft/"+file+".txt")); text != "" {
			set(text)
		}
	}
	return st
}

// nfRouter routes by the recorded addresses and routes of a system.
func nfRouter(t *testing.T, system string) fwstate.Router {
	t.Helper()
	local := map[netip.Addr]bool{}
	for _, w := range strings.Fields(nfFile(t, system, "nft/addresses.txt")) {
		if p, err := netip.ParsePrefix(w); err == nil {
			local[p.Addr()] = true
		}
	}
	type route struct {
		to    netip.Prefix
		iface string
	}
	var routes []route
	for line := range strings.Lines(nfFile(t, system, "nft/routes.txt")) {
		w := strings.Fields(line)
		to, err := netip.ParsePrefix(w[0])
		if a, addrErr := netip.ParseAddr(w[0]); addrErr == nil {
			to, err = netip.PrefixFrom(a, a.BitLen()), nil
		}
		if err == nil && w[1] == "dev" {
			routes = append(routes, route{to, w[2]})
		}
	}
	return func(p fwstate.Packet) (string, string, error) {
		if local[p.Dst] {
			return "input", "", nil
		}
		best := route{}
		for _, r := range routes {
			if r.to.Contains(p.Dst) && (best.iface == "" || r.to.Bits() > best.to.Bits()) {
				best = r
			}
		}
		if best.iface == "" {
			return "", "", fmt.Errorf("no route to %s", p.Dst)
		}
		return "forward", best.iface, nil
	}
}

type nfAsk struct {
	Name, From, In, Proto, Src, Dst string
	Port                            uint16
	Got                             map[string]string // what came of the connection in each state
}

// packet is the first packet of the connection as it arrives at the host, or as
// it leaves when the host itself connects.
func (a nfAsk) packet(t *testing.T, route fwstate.Router) fwstate.Packet {
	t.Helper()
	p := fwstate.Packet{Family: fwstate.V4, InIface: a.In, Src: netip.MustParseAddr(cmp.Or(a.Src, a.Dst)), Dst: netip.MustParseAddr(a.Dst), SrcPort: 40000, DstPort: a.Port, Proto: a.Proto, CtState: "NEW"}
	if p.Dst.Is6() {
		p.Family = fwstate.V6
	}
	if a.From == "" {
		p.Path, p.OutIface = "output", "lo"
		return p
	}
	var err error
	if p.Path, p.OutIface, err = route(p); err != nil {
		t.Fatal(err)
	}
	return p
}

func nfAsks(t *testing.T, system string) []nfAsk {
	t.Helper()
	var asks []nfAsk
	if err := json.Unmarshal([]byte(nfFile(t, system, "packets.json")), &asks); err != nil {
		t.Fatal(err)
	}
	return asks
}

const nfMarkLine = " -m mark --mark 0x1000000/0x1000000 -j ACCEPT\n"

// nfWithoutMarkLine takes UFW's line for what Darkpanel's table marks out.
func nfWithoutMarkLine(table, text string) string {
	if table == "v4-filter" {
		return strings.Replace(text, "-A ufw-after-forward"+nfMarkLine, "", 1)
	}
	return strings.Replace(text, "-A ufw6-after-forward"+nfMarkLine, "", 1)
}

// nfStates make a recorded host what it was in each state that its connections
// were tried in; it was recorded in the first.
var nfStates = map[string]func(table, text string) string{
	"gate and mark line": func(_, text string) string { return text },
	"gate and mark line, and a rule before them sets the mark": func(table, text string) string {
		if strings.HasSuffix(table, "-mangle") {
			return strings.Replace(text, "COMMIT", "-A PREROUTING -i ext0 -j MARK --set-xmark 0x1000000/0x1000000\nCOMMIT", 1)
		}
		return text
	},
	"no gate": func(table, text string) string {
		if table == "gate" {
			return ""
		}
		return text
	},
	"no mark line": nfWithoutMarkLine,
	"gate, UFW off": func(table, text string) string {
		if strings.HasSuffix(table, "-filter") {
			return "*filter\n:INPUT ACCEPT [0:0]\n:FORWARD ACCEPT [0:0]\n:OUTPUT ACCEPT [0:0]\nCOMMIT\n"
		}
		return text
	},
	// UFW lets routed traffic pass by default.
	"Docker alone": func(table, text string) string {
		if table == "gate" {
			return ""
		}
		u, isFilter := map[string]string{"v4-filter": "ufw", "v6-filter": "ufw6"}[table]
		if !isFilter {
			return text
		}
		return strings.NewReplacer(":FORWARD DROP", ":FORWARD ACCEPT", "-skip-to-policy-forward -j DROP", "-skip-to-policy-forward -j ACCEPT",
			"COMMIT", "-A "+u+"-track-forward -p tcp -m conntrack --ctstate NEW -j ACCEPT\n-A "+u+"-track-forward -p udp -m conntrack --ctstate NEW -j ACCEPT\nCOMMIT").
			Replace(nfWithoutMarkLine(table, text))
	},
}

// TestNFTCaptureDecisions: for every connection that was tried on the recorded
// systems, in each of six states, the walk says what came of it.
func TestNFTCaptureDecisions(t *testing.T) {
	for _, system := range nfSystems {
		route, asks := nfRouter(t, system), nfAsks(t, system)
		if len(asks) < 50 {
			t.Fatalf("%s: %d connections were recorded", system, len(asks))
		}
		for state, edit := range nfStates {
			st := nfLoaded(t, system, edit)
			for _, a := range asks {
				if a.Got[state] == "ENETUNREACH" {
					continue // the container has no way out, so no packet came
				}
				p := a.packet(t, route)
				got := Evaluate(st.Evaluated(p.Family, true), p, route)
				ok := (a.Got[state] == "answer") == (got.Verdict == fwstate.Accept) && got.Verdict != fwstate.Unknown
				if p.Dst.String() == "172.24.0.2" {
					// Docker names the interfaces it trusts there in a set.
					ok = got.Verdict == fwstate.Unknown && strings.Contains(got.Reason, `set of "iifname"`)
				}
				if !ok || a.Got[state] == "" {
					t.Errorf("%s, %s, %s: %s by %s (%s), and what came was %q", system, state, a.Name, got.Verdict, got.Decided, got.Reason, a.Got[state])
				}
			}
			// Who let a published port in: the rule of the gate, not UFW's line
			// for the mark, and without a gate Docker's, not UFW's default.
			p := asks[0].packet(t, route)
			want := map[string]string{"gate and mark line": "darkpanel_docker/dp-b-", "gate, UFW off": "darkpanel_docker/dp-b-", "Docker alone": "docker-bridges/filter-forward-in__docker0#"}[state]
			if got := Evaluate(st.Evaluated(p.Family, true), p, route).Decided; !strings.HasPrefix(got, want) {
				t.Errorf("%s, %s: %s was let in by %s, want %s", system, state, asks[0].Name, got, want)
			}
		}
	}
}

// nfVerdict asks the first recorded system, changed by edit, about a connection
// from the internet to a port of the host that everybody may reach.
func nfVerdict(t *testing.T, port uint16, unread bool, edit func(table, text string) string) fwstate.Result {
	t.Helper()
	route := nfRouter(t, nfSystems[0])
	p := nfAsk{From: "cli", In: "ext0", Proto: "tcp", Src: "198.51.100.7", Dst: "203.0.113.1", Port: port}.packet(t, route)
	return Evaluate(nfLoaded(t, nfSystems[0], edit).Evaluated(fwstate.V4, unread), p, route)
}

func nfReplace(t *testing.T, in, was, is string) func(table, text string) string {
	t.Helper()
	return func(table, text string) string {
		if table != in {
			return text
		}
		if !strings.Contains(text, was) {
			t.Fatalf("%s has no %q", in, was)
		}
		return strings.Replace(text, was, is, 1)
	}
}

// TestNFTUnknownStatement: a statement that the parser does not know, in a rule
// whose other parts match, leaves the port neither open nor closed.
func TestNFTUnknownStatement(t *testing.T) {
	const dnat, in = `iifname != "docker0" tcp dport 8080 `, "chain filter-forward-in__docker0 {\n\t\tct state"
	for name, tt := range map[string]struct{ table, was, is string }{
		"Docker's translation":      {"docker4", dnat, dnat + "ip dscp cs1 "},
		"a rule before it":          {"docker4", dnat, "tcp flags syn queue to 3\n\t\t" + dnat},
		"Docker's raw table":        {"docker4", "ip daddr 172.17.0.2 iifname", "ip daddr 203.0.113.1 notrack\n\t\tip daddr 172.17.0.2 iifname"},
		"Docker's chain of the way": {"docker4", in, "chain filter-forward-in__docker0 {\n\t\tct mark 0x1 drop\n\t\tct state"},
		"another kind of address":   {"docker4", in, "chain filter-forward-in__docker0 {\n\t\tfib daddr type unicast drop\n\t\tct state"},
		"another state of a NAT":    {"docker4", in, "chain filter-forward-in__docker0 {\n\t\tct status assured drop\n\t\tct state"},
		"every state but one":       {"docker4", in, "chain filter-forward-in__docker0 {\n\t\tct state != invalid drop\n\t\tct state"},
		"a part of a mark":          {"docker4", in, "chain filter-forward-in__docker0 {\n\t\tmeta mark & 0x1 == 0x1,0x0 drop\n\t\tct state"},
		"a base chain":              {"docker4", "\tchain filter-FORWARD {", "\tchain early {\n\t\ttype filter hook forward priority mangle; policy accept;\n\t\tdrop\n\t}\n\n\tchain filter-FORWARD {"},
		"Darkpanel's own table":     {"gate", "ct status dnat jump bindings", "ct status dnat meta skuid 0 drop\n\t\tct status dnat jump bindings"},
	} {
		if got := nfVerdict(t, 8080, true, nfReplace(t, tt.table, tt.was, tt.is)); got.Verdict != fwstate.Unknown || !strings.Contains(got.Reason, "nft ") {
			t.Errorf("%s: %s (%s), want unknown for what nft says there", name, got.Verdict, got.Reason)
		}
	}
	// What is understood of the rule does not match this port.
	if got := nfVerdict(t, 8082, true, nfReplace(t, "docker4", dnat, dnat+"ip dscp cs1 ")); got.Verdict != fwstate.Accept {
		t.Errorf("another port: %s (%s), want accept", got.Verdict, got.Reason)
	}
}

// TestNFTTwoTranslations: a port that a rule of iptables and one of Docker's
// both translate goes to the one or the other.
func TestNFTTwoTranslations(t *testing.T) {
	both := nfReplace(t, "v4-nat", "COMMIT", "-A PREROUTING -d 203.0.113.1/32 -p tcp -m tcp --dport 8080 -j DNAT --to-destination 10.8.0.2:22\nCOMMIT")
	if got := nfVerdict(t, 8080, true, both); got.Verdict != fwstate.Unknown || !strings.Contains(got.Reason, "another destination") {
		t.Errorf("two translations: %s (%s), want unknown", got.Verdict, got.Reason)
	}
	if got := nfVerdict(t, 2222, true, both); got.Verdict != fwstate.Accept || !strings.HasPrefix(got.Decided, "filter/ufw-user-forward#") {
		t.Errorf("one of iptables alone: %s by %s (%s), want it let in by UFW's rule", got.Verdict, got.Decided, got.Reason)
	}
}
