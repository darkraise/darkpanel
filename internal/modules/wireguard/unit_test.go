package wireguard

import (
	"net/netip"
	"regexp"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/modules/firewall/eval"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/platform/netfilter"
)

// TestUnitText: the unit comes up without a network, after UFW and before
// Docker and the agent, and tries on without a limit.
func TestUnitText(t *testing.T) {
	const want = `# Written by Darkpanel; change the network in Darkpanel.
[Unit]
Description=Darkpanel WireGuard network office
Wants=network-pre.target
After=network-pre.target
Before=docker.service darkpanel-agent.service
RequiresMountsFor=/var/lib/darkpanel /etc/darkpanel /usr/local/lib/darkpanel
StartLimitIntervalSec=0

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStartPre=-/usr/sbin/iptables -w 5 -t raw -I PREROUTING -i wg-office -m addrtype ! --dst-type LOCAL -j DROP
ExecStart=/usr/local/lib/darkpanel/darkpanel agent wireguard up office
ExecStop=/usr/local/lib/darkpanel/darkpanel agent wireguard down office
ExecStopPost=-/usr/sbin/iptables -w 5 -t raw -D PREROUTING -i wg-office -m addrtype ! --dst-type LOCAL -j DROP
TimeoutStartSec=30s
Restart=on-failure
RestartSec=20s

[Install]
WantedBy=multi-user.target
`
	if got := unitText("office"); got != want {
		t.Errorf("the unit is\n%s\nwant\n%s", got, want)
	}
}

// TestPassesNothingOn: UFW passes pings on by itself, and Docker before version
// 28 lets everybody in at the own address of a container to every port that it
// publishes, on 127.0.0.1 too. The rule of the unit ends both, and nothing that
// is for the host.
func TestPassesNothingOn(t *testing.T) {
	const tables = `*nat
:PREROUTING ACCEPT [0:0]
:DOCKER - [0:0]
-A PREROUTING -m addrtype --dst-type LOCAL -j DOCKER
-A DOCKER ! -i docker0 -p tcp -m tcp --dport 8080 -j DNAT --to-destination 172.18.0.2:80
-A DOCKER -d 127.0.0.1/32 ! -i docker0 -p tcp -m tcp --dport 5432 -j DNAT --to-destination 172.18.0.2:5432
COMMIT
*filter
:INPUT DROP [0:0]
:FORWARD DROP [0:0]
:DOCKER - [0:0]
:ufw-before-forward - [0:0]
:ufw-before-input - [0:0]
-A INPUT -j ufw-before-input
-A FORWARD -o docker0 -j DOCKER
-A FORWARD -j ufw-before-forward
-A DOCKER -d 172.18.0.2/32 ! -i docker0 -o docker0 -p tcp -m tcp --dport 80 -j ACCEPT
-A DOCKER -d 172.18.0.2/32 ! -i docker0 -o docker0 -p tcp -m tcp --dport 5432 -j ACCEPT
-A ufw-before-forward -p icmp -m icmp --icmp-type 8 -j ACCEPT
-A ufw-before-input -i wg-office -p tcp -m tcp --dport 22 -j ACCEPT
COMMIT
`
	_, line, _ := strings.Cut(unitText("office"), " -t raw -I ")
	rule, _, _ := strings.Cut(line, "\n")
	parse := func(text string) *netfilter.Ruleset {
		rs, err := netfilter.Parse(strings.NewReader(text))
		if err != nil {
			t.Fatal(err)
		}
		return rs
	}
	without := parse(tables)
	with := parse("*raw\n:PREROUTING ACCEPT [0:0]\n-A " + rule + "\nCOMMIT\n" + tables)
	route := func(p fwstate.Packet) (path, iface string, err error) { return "forward", "docker0", nil }
	for _, tt := range []struct {
		what, path, out, proto, to string
		port                       uint16
		stays                      bool
	}{
		{"a ping of a machine behind the host", "forward", "eth0", "icmp", "192.168.50.10", 0, false},
		{"a published port of a container at its own address", "forward", "docker0", "tcp", "172.18.0.2", 80, false},
		{"one that is published on 127.0.0.1", "forward", "docker0", "tcp", "172.18.0.2", 5432, false},
		{"a published port at the host's address", "input", "", "tcp", "10.83.7.1", 8080, true},
		{"a port of the host", "input", "", "tcp", "10.83.7.1", 22, true},
	} {
		p := fwstate.Packet{Family: fwstate.V4, Path: tt.path, InIface: "wg-office", OutIface: tt.out, Proto: tt.proto, CtState: "NEW",
			Src: netip.MustParseAddr("10.83.7.130"), Dst: netip.MustParseAddr(tt.to), SrcPort: 40000, DstPort: tt.port}
		// The evaluator knows no types of ICMP, so of a ping it says only that it
		// may pass.
		if got := eval.Evaluate(without, p, route); got.Verdict != fwstate.Accept && (tt.proto != "icmp" || got.Verdict != fwstate.Unknown) {
			t.Errorf("%s: without the rule %+v, want it let through", tt.what, got)
		}
		want := fwstate.Drop
		if tt.stays {
			want = fwstate.Accept
		}
		if got := eval.Evaluate(with, p, route); got.Verdict != want {
			t.Errorf("%s: %+v, want %s", tt.what, got, want)
		}
	}
}

func TestFileNames(t *testing.T) {
	unit, files := regexp.MustCompile(unitPattern), regexp.MustCompile(recordPattern)
	for _, name := range []string{"a", "office", "twelve-chars"} {
		if !unit.MatchString(unitName(name)) || !files.MatchString(recordFile(name)) || !files.MatchString(seenFile(name)) {
			t.Errorf("the module does not declare its files of the network %s", name)
		}
	}
	for _, s := range []string{"darkpanel-wg-.service", "darkpanel-wg-thirteenchars.service", "darkpanel-wg-a.timer", "darkpanel-job-a.service"} {
		if unit.MatchString(s) {
			t.Errorf("the module declares the unit %s", s)
		}
	}
	for _, s := range []string{".json", "office.txt", "office.old.json", "../office.json"} {
		if files.MatchString(s) {
			t.Errorf("the module declares the file %s", s)
		}
	}
}
