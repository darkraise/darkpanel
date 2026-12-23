package dockerfw

import (
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/modules/firewall/eval"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/modules/firewall/loaded"
	"github.com/darkraise/darkpanel/internal/platform/netfilter"
)

// gdWorld is a recorded host whose Docker keeps its rules in nftables, with the
// gate for rows in place of the recorded one. Without markLine UFW lacks the
// line for what the gate marks, and without gate there is none.
func gdWorld(t *testing.T, image string, rows []ContainerRule, gate, markLine bool) dcWorld {
	t.Helper()
	const recorded = "../nftables"
	w := dcLoad(t, recorded, image)
	nft := &fwstate.DockerNFT{}
	loaded.SetDocker(nft, fwstate.V4, capFile(t, recorded, image, "nft/ip-docker-bridges.txt"), nil)
	loaded.SetDocker(nft, fwstate.V6, capFile(t, recorded, image, "nft/ip6-docker-bridges.txt"), nil)
	if gate {
		loaded.SetGate(nft, RenderGate(Realize(rows, w.facts, DefaultSettings()).Block, []string{"br-lan"}, true), nil)
	}
	if len(nft.Unknown) > 0 || gate && nft.Gate4.Incompatible != "" {
		t.Fatalf("%s: not read: %q, the gate %+v", image, nft.Unknown, nft.Gate4)
	}
	if !markLine {
		for _, rs := range w.rs {
			for i, c := range rs.Table("filter").Chains {
				rs.Table("filter").Chains[i].Rules = slices.DeleteFunc(c.Rules, func(r netfilter.Rule) bool { return strings.Contains(r.Text, "--mark 0x1000000/0x1000000") })
			}
		}
	}
	st := fwstate.Loaded{V4: w.rs[fwstate.V4], V6: w.rs[fwstate.V6], NFT: nft}
	w.rs = map[fwstate.Family]*netfilter.Ruleset{fwstate.V4: st.Evaluated(fwstate.V4, true), fwstate.V6: st.Evaluated(fwstate.V6, true)}
	return w
}

// gdDecide is what w decides for c. The raw table of Docker is left out where
// that of iptables is.
func gdDecide(t *testing.T, w dcWorld, c dcCase) fwstate.Result {
	t.Helper()
	p := c.pkt(t, w)
	rs := *w.rs[p.Family]
	if c.noRaw {
		rs.Tables = slices.Clone(rs.Tables)
		docker := rs.Table(fwstate.DockerTable)
		docker.Chains = slices.DeleteFunc(slices.Clone(docker.Chains), func(c netfilter.Chain) bool { return c.Name == "raw-PREROUTING" })
	}
	return eval.Evaluate(&rs, p, w.route)
}

// gdRows are the rows of the capture's scenario block.
func gdRows() []ContainerRule {
	web := Binding{Selector: "web", HostPort: 8080, Proto: "tcp"}
	return []ContainerRule{{ID: dcRowAllow, Binding: web, Kind: Allow}, {ID: dcRowDeny, Binding: web, Kind: Deny, From: netip.MustParsePrefix("203.0.113.0/24")}}
}

// TestGateDecisions: the gate and UFW's line for its mark decide as the block
// does where Docker uses iptables.
func TestGateDecisions(t *testing.T) {
	for _, image := range capImages {
		w := gdWorld(t, image, gdRows(), true, true)
		for _, c := range dcCases() {
			got := gdDecide(t, w, c)
			if got.Verdict != c.block || got.Verdict == fwstate.Drop && !strings.HasPrefix(got.Decided, GateTable+"/deny#") {
				t.Errorf("%s, %s: %s by %s (%s), want %s", image, c.name, got.Verdict, got.Decided, got.Reason, c.block)
			}
		}
	}
}

// TestGateMissingCloses: without the gate, and without UFW's line for its mark,
// no port and no way out is open.
func TestGateMissingCloses(t *testing.T) {
	for _, image := range capImages {
		for name, w := range map[string]dcWorld{"no gate": gdWorld(t, image, gdRows(), false, true), "no mark line": gdWorld(t, image, gdRows(), true, false)} {
			for _, c := range dcCases() {
				if got := gdDecide(t, w, c); got.Verdict != fwstate.Drop && c.pkt(t, w).CtState == "NEW" {
					t.Errorf("%s, %s, %s: %s by %s (%s), want drop", image, name, c.name, got.Verdict, got.Decided, got.Reason)
				}
			}
		}
	}
}

// TestGateForeignBridge: what goes to a br-* bridge that is not Docker's, or
// comes from it, passes the gate without a mark, so UFW's own rules decide. So
// does a port forward to a machine behind it that has an exemption.
func TestGateForeignBridge(t *testing.T) {
	const iptables = `*nat
:PREROUTING ACCEPT [0:0]
-A PREROUTING -d 203.0.113.1/32 -p tcp -m tcp --dport 2222 -j DNAT --to-destination 10.8.0.2:22
-A PREROUTING -d 203.0.113.1/32 -p tcp -m tcp --dport 2223 -j DNAT --to-destination 10.8.0.2:22
COMMIT
*filter
:INPUT DROP [0:0]
:FORWARD DROP [0:0]
:OUTPUT ACCEPT [0:0]
:ufw-after-forward - [0:0]
:ufw-user-forward - [0:0]
-A FORWARD -j ufw-user-forward
-A FORWARD -j ufw-after-forward
-A ufw-user-forward -d 10.8.0.2/32 -p tcp -m tcp --dport 22 -j ACCEPT
-A ufw-user-forward -s 10.8.0.2/32 -p tcp -m tcp --dport 443 -j ACCEPT
-A ufw-after-forward -m mark --mark 0x1000000/0x1000000 -j ACCEPT
COMMIT
`
	rs, err := netfilter.Parse(strings.NewReader(iptables))
	if err != nil {
		t.Fatal(err)
	}
	s := DefaultSettings()
	s.ForwardExemptions = []Exemption{{InInterface: "eth0", OrigDestination: bkA("203.0.113.1"), OrigPort: 2222, Destination: bkA("10.8.0.2"), Proto: "tcp", Port: 22}}
	nft := &fwstate.DockerNFT{}
	loaded.SetGate(nft, RenderGate(BlockInput{Settings: s}, []string{"br-lan"}, true), nil)
	rs = fwstate.Loaded{V4: rs, NFT: nft}.Evaluated(fwstate.V4, true)
	route := func(fwstate.Packet) (string, string, error) { return "forward", "br-lan", nil }
	const policy, user, deny = "filter/FORWARD policy DROP", "filter/ufw-user-forward#", GateTable + "/deny#"
	for name, tt := range map[string]struct {
		in, out, src, dst string
		port              uint16
		by                string
	}{
		"to a machine, UFW allows":             {"eth0", "br-lan", "198.51.100.7", "10.8.0.2", 22, user},
		"to a machine, UFW does not":           {"eth0", "br-lan", "198.51.100.7", "10.8.0.2", 80, policy},
		"to a machine, a private source":       {"eth0", "br-lan", "10.9.9.9", "10.8.0.2", 80, policy},
		"from a machine, UFW allows":           {"br-lan", "eth0", "10.8.0.2", "198.51.100.7", 443, user},
		"from a machine, UFW does not":         {"br-lan", "eth0", "10.8.0.2", "198.51.100.7", 80, policy},
		"to a bridge that is Docker's":         {"eth0", "br-0123456789ab", "198.51.100.7", "172.18.0.2", 22, deny},
		"a port forward with an exemption":     {"eth0", "", "198.51.100.7", "203.0.113.1", 2222, user},
		"a port forward without an exemption":  {"eth0", "", "198.51.100.7", "203.0.113.1", 2223, deny},
		"the forward by an interface it lacks": {"eth1", "", "198.51.100.7", "203.0.113.1", 2222, deny},
	} {
		p := fwstate.Packet{Family: fwstate.V4, Path: "forward", InIface: tt.in, OutIface: tt.out, Src: bkA(tt.src), Dst: bkA(tt.dst), SrcPort: 40000, DstPort: tt.port, Proto: "tcp", CtState: "NEW"}
		if tt.out == "" {
			p.Path = "input"
		}
		got := eval.Evaluate(rs, p, route)
		if !strings.HasPrefix(got.Decided, tt.by) || (got.Verdict == fwstate.Accept) != (tt.by == user) {
			t.Errorf("%s: %s by %s (%s), want it decided by %s", name, got.Verdict, got.Decided, got.Reason, tt.by)
		}
	}
}
