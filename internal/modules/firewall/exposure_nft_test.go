package firewall

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/modules/firewall/loaded"
	"github.com/darkraise/darkpanel/internal/modules/firewall/model"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
)

// xvBridges is Docker's table in nftables with the ports of xvDocker.
const xvBridges = `table ip docker-bridges {
	map filter-forward-in-jumps {
		type ifname : verdict
		elements = { "docker0" : jump filter-forward-in__docker0 }
	}

	chain filter-FORWARD {
		type filter hook forward priority filter; policy accept;
		oifname vmap @filter-forward-in-jumps
	}

	chain nat-PREROUTING {
		type nat hook prerouting priority dstnat; policy accept;
		fib daddr type local counter packets 7 bytes 420 jump nat-prerouting-and-output
	}

	chain nat-prerouting-and-output {
		iifname != "docker0" tcp dport 8080 counter packets 7 bytes 420 dnat to 172.17.0.2:80 comment "DNAT"
		iifname != "docker0" tcp dport 9090 counter packets 0 bytes 0 dnat to 172.17.0.3:80 comment "DNAT"
	}

	chain filter-forward-in__docker0 {
		ip daddr 172.17.0.2 tcp dport 80 counter packets 7 bytes 420 accept
		ip daddr 172.17.0.3 tcp dport 80 counter packets 0 bytes 0 accept
		counter packets 0 bytes 0 drop comment "UNPUBLISHED PORT DROP"
	}
}
`

// xvNFTInput is xvInput on a host whose Docker keeps its rules in nftables, with
// routed as what UFW does with routed traffic. The gate lets everybody reach web.
func xvNFTInput(t *testing.T, docker string, gate bool, routed string) exposureInput {
	t.Helper()
	in := xvInput(t)
	in.sockets = nil
	in.cur.V4 = fhParse(t, "*filter\n:INPUT DROP [0:0]\n:FORWARD "+routed+" [0:0]\n:OUTPUT ACCEPT [0:0]\n:ufw-after-forward - [0:0]\n:ufw-user-forward - [0:0]\n"+
		"-A FORWARD -j ufw-user-forward\n-A FORWARD -j ufw-after-forward\n-A ufw-after-forward -m mark --mark 0x1000000/0x1000000 -j ACCEPT\nCOMMIT\n")
	in.cur.NFT = &fwstate.DockerNFT{}
	loaded.SetDocker(in.cur.NFT, fwstate.V4, []byte(docker), nil)
	if gate {
		rows := []dockerfw.ContainerRule{{ID: "01J00000000000000000000001", Binding: dockerfw.Binding{Selector: "web", HostPort: 8080, Proto: "tcp"}, Kind: dockerfw.Allow}}
		loaded.SetGate(in.cur.NFT, dockerfw.RenderGate(dockerfw.Realize(rows, in.st.facts, in.st.cfg.Settings).Block, nil, true), nil)
	}
	return in
}

// TestExposureOnNFTables: the view names the rules of Docker's table and of
// Darkpanel's, a manual rule that closes a container's port whatever Darkpanel
// allows, and what of Docker's nobody can read.
func TestExposureOnNFTables(t *testing.T) {
	internet := func(in exposureInput) map[string]string {
		out := map[string]string{}
		for _, r := range exposureRows(in) {
			if v := xvClass(r, "internet"); r.Family == "v4" && !strings.HasPrefix(r.Addr, "127.") {
				out[fmt.Sprint(r.Port)] = v.Verdict + " " + v.DecidedBy + v.Note
			}
		}
		return out
	}
	const mark = "meta mark set meta mark | 0x01000000 accept [Darkpanel Docker table]"
	for name, tt := range map[string]struct {
		in   exposureInput
		want map[string]string // by port
	}{
		"Darkpanel decides": {xvNFTInput(t, xvBridges, true, "DROP"), map[string]string{
			"8080": "open darkpanel_docker/dp-b-76d26265fc2a#1: " + mark,
			"9090": "filtered darkpanel_docker/deny#2: drop [Darkpanel Docker table]",
		}},
		"Docker decides": {xvNFTInput(t, xvBridges, false, "ACCEPT"), map[string]string{
			"8080": "open docker-bridges/filter-forward-in__docker0#1: ip daddr 172.17.0.2 tcp dport 80 accept [Docker nftables]",
			"9090": "open docker-bridges/filter-forward-in__docker0#2: ip daddr 172.17.0.3 tcp dport 80 accept [Docker nftables]",
		}},
		"a rule of Docker's is unread": {xvNFTInput(t, strings.Replace(xvBridges, "tcp dport 9090 ", "tcp dport 9090 ip dscp cs1 ", 1), true, "DROP"), map[string]string{
			"8080": "open darkpanel_docker/dp-b-76d26265fc2a#1: " + mark,
			"9090": `unknown docker-bridges/nat-prerouting-and-output#2: nft statement "ip dscp"`,
		}},
	} {
		if got := internet(tt.in); fmt.Sprint(got) != fmt.Sprint(tt.want) {
			t.Errorf("%s:\n got %q\nwant %q", name, got, tt.want)
		}
	}

	denied := xvNFTInput(t, xvBridges, true, "DROP")
	for _, line := range []string{
		"### tuple ### route:deny tcp 80 172.17.0.2 any 0.0.0.0/0 in",
		"### tuple ### route:deny tcp 25 0.0.0.0/0 any 0.0.0.0/0 in",
		"### tuple ### route:allow tcp 80 172.17.0.3 any 0.0.0.0/0 in",
	} {
		tuple, err := model.ParseTuple(line, false)
		if err != nil {
			t.Fatal(err)
		}
		denied.cfg.Rules4 = append(denied.cfg.Rules4, tuple)
	}
	forward := denied.cur.V4.Table("filter").Chain("ufw-user-forward")
	for _, rule := range []string{"-A FORWARD -d 172.17.0.2/32 -p tcp -m tcp --dport 80 -j DROP", "-A FORWARD -p tcp -m tcp --dport 25 -j DROP", "-A FORWARD -d 172.17.0.3/32 -p tcp -m tcp --dport 80 -j ACCEPT"} {
		forward.Rules = append(forward.Rules, fhParse(t, "*filter\n:FORWARD ACCEPT [0:0]\n"+rule+"\nCOMMIT\n").Table("filter").Chains[0].Rules...)
	}
	rules := model.Merge(denied.cfg.Rules4, nil)
	got := internet(denied)
	if !strings.HasPrefix(got["8080"], "filtered filter/ufw-user-forward#1: ") || !strings.HasSuffix(got["8080"], "[ufw "+ruleText(rules[0])+"]") || !strings.HasPrefix(got["9090"], "filtered darkpanel_docker/deny#2") {
		t.Errorf("a manual denial and a manual allowance: %q", got)
	}
	notes := exposureManualNotes(denied.cfg, denied.cur, denied.st.facts)
	if want := []string{ruleText(rules[2]) + ": no effect without a Darkpanel binding", ruleText(rules[0]) + ": closes a container's port, whatever Darkpanel allows"}; !slices.Equal(notes, want) {
		t.Errorf("notes %q, want %q", notes, want)
	}

	h := xvHost(t)
	h.loaded.NFT = xvNFTInput(t, strings.Replace(xvBridges, "tcp dport 9090 ", "tcp dport 9090 ip dscp cs1 ", 1), false, "DROP").cur.NFT
	v := xvView(t, h, xvDeps(h, newFakeDocker(), []netstat.Socket{xvSocket(netstat.ProtoTCP, "0.0.0.0:22", "sshd")}))
	if len(v.Rows) != 1 || xvClass(v.Rows[0], "internet").Verdict != "open" || len(v.Notes) != 1 || !strings.Contains(v.Notes[0], `ip docker-bridges nat-prerouting-and-output: nft statement "ip dscp"`) {
		t.Errorf("view %+v, want SSH open and a note for what is unread", v)
	}
}

// TestExposureKnowsDocker: everything that Docker loads on a recorded host is known,
// the rule of a network with trusted host interfaces too, so no note says otherwise.
// One for a table that nft did not list does not blame what Darkpanel knows.
func TestExposureKnowsDocker(t *testing.T) {
	h := nbNewHost(t)
	notes := func() []string {
		return slices.DeleteFunc(deeRead[ExposureView](t, h.deeHost, "firewall.exposure").Notes, func(n string) bool { return !strings.Contains(n, "Docker") })
	}
	if got := notes(); len(got) > 0 {
		t.Errorf("notes %q, want none about Docker's tables", got)
	}
	h.unlisted()
	if got, want := notes(), "Docker's nftables tables could not be read, so what they may decide is unknown: ip docker-bridges: exec: timed out"; len(got) != 1 || got[0] != want {
		t.Errorf("notes %q, want %q", got, want)
	}
}
