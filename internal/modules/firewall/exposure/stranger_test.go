package exposure

import (
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/platform/netfilter"
)

// The recordings of UFW alone and of UFW beside Docker, one directory per
// system and scenario.
const (
	stUFW    = "../testdata/golden"
	stDocker = "../dockerfw/testdata/capture"
)

var stSystems = []string{"debian-12", "debian-13", "ubuntu-22.04", "ubuntu-24.04", "ubuntu-26.04"}

// stRecorded parses the five tables a recording holds of one family, after
// edit has changed the text of the filter table.
func stRecorded(t *testing.T, dir string, f fwstate.Family, edit func(filter string) string) *netfilter.Ruleset {
	t.Helper()
	out := &netfilter.Ruleset{}
	for _, table := range netfilter.Tables() {
		data, err := os.ReadFile(filepath.Join(dir, "save", "nft-"+string(f)+"-"+table+".txt")) //nolint:gosec // G304: a recording under testdata
		if err != nil {
			t.Fatal(err)
		}
		text := string(data)
		if table == "filter" && edit != nil {
			if text = edit(text); text == string(data) {
				t.Fatal("the edit changed nothing")
			}
		}
		out.Tables = append(out.Tables, stParse(t, text).Tables...)
	}
	return out
}

func stParse(t *testing.T, text string) *netfilter.Ruleset {
	t.Helper()
	rs, err := netfilter.Parse(strings.NewReader(text))
	if err != nil {
		t.Fatal(err)
	}
	return rs
}

// stFirst puts rules at the top of the chain of UFW's own rules.
func stFirst(rules ...string) func(string) string { return stBefore("-A ufw-user-input", rules...) }

// stLast puts rules at the end of the filter table.
func stLast(rules ...string) func(string) string { return stBefore("COMMIT", rules...) }

func stBefore(marker string, rules ...string) func(string) string {
	return func(filter string) string {
		return strings.Replace(filter, marker, strings.Join(rules, "\n")+"\n"+marker, 1)
	}
}

// stBans is fail2ban's chain for SSH with n banned addresses.
func stBans(n int) func(string) string {
	rules := []string{"-A INPUT -p tcp -m multiport --dports 22 -j f2b-sshd"}
	for i := range n {
		rules = append(rules, fmt.Sprintf("-A f2b-sshd -s 203.0.%d.%d/32 -j REJECT --reject-with icmp-port-unreachable", i/200, 1+i%200))
	}
	rules = append(rules, "-A f2b-sshd -j RETURN")
	return func(filter string) string {
		filter = strings.Replace(filter, ":FORWARD", ":f2b-sshd - [0:0]\n:FORWARD", 1)
		return stBefore("-A INPUT", rules...)(filter)
	}
}

// stParts allows Redis to each sixteenth of all addresses but the one denied.
func stParts(denied int) func(string) string {
	var rules []string
	for i := range 16 {
		target := "ACCEPT"
		if i == denied {
			target = "DROP"
		}
		rules = append(rules, fmt.Sprintf("-A ufw-user-input -s %d.0.0.0/4 -p tcp -m tcp --dport 6379 -j %s", 16*i, target))
	}
	return stLast(rules...)
}

// stPolicy makes the default policy of incoming packets another one, with
// the rules ufw writes for it beside the policy of INPUT.
func stPolicy(policy, chain string, rules ...string) func(string) string {
	return func(filter string) string {
		filter = strings.Replace(filter, ":INPUT DROP", ":INPUT "+policy, 1)
		filter = strings.Replace(filter, "-A "+chain+"-skip-to-policy-input -j DROP", "-A "+chain+"-skip-to-policy-input -j "+policy, 1)
		return stLast(rules...)(filter)
	}
}

// stIfaces reads interfaces as "name address... flag...", up unless a flag
// says down.
func stIfaces(specs ...string) []Iface {
	var out []Iface
	for _, s := range specs {
		f := strings.Fields(s)
		i := Iface{Name: f[0], Up: true, Loopback: f[0] == "lo", Tailnet: f[0] == "tailscale0"}
		for _, w := range f[1:] {
			switch w {
			case "default":
				i.Default = true
			case "docker":
				i.Bridge = true
			case "port":
				i.BridgePort = true
			case "down":
				i.Up = false
			default:
				i.Addrs = append(i.Addrs, netip.MustParseAddr(w))
			}
		}
		out = append(out, i)
	}
	return out
}

const stLo = "lo 127.0.0.1 ::1"

var (
	stPublic = stIfaces(stLo, "eth0 198.51.100.10 2001:db8::10 default", "docker0 172.17.0.1 docker", "veth1 port", "tailscale0 100.101.102.103 fd7a:115c:a1e0::5")
	stOnly4  = stIfaces(stLo, "eth0 198.51.100.10 default")
	stTwo    = stIfaces(stLo, "eth0 198.51.100.10 default", "eth1 10.0.0.5")
	stHome   = stIfaces(stLo, "eth0 192.168.1.10 fd00::10 default", "eth1 10.0.0.5")
	stVPN    = stIfaces(stLo, "eth0 198.51.100.10 2001:db8::10 default", "wg0 10.8.0.1 203.0.113.80 2001:db8:5::1")
)

// stRoute sends the containers' addresses of the recordings to their bridge.
func stRoute(p fwstate.Packet) (string, string, error) {
	for prefix, bridge := range map[string]string{"172.18.0.0/16": "docker0", "172.30.0.0/24": "dpcustom"} {
		if netip.MustParsePrefix(prefix).Contains(p.Dst) {
			return "forward", bridge, nil
		}
	}
	return "", "", fmt.Errorf("no route to %s", p.Dst)
}

func stInternet(t *testing.T, in Input, target Target) Verdict {
	t.Helper()
	var out Verdict
	for _, v := range Evaluate(in, target) {
		if v.Class == "internet" {
			out = v
		} else if v.Stranger != "" || v.Origin != "" {
			t.Errorf("class %s has the stranger %q of origin %q", v.Class, v.Stranger, v.Origin)
		}
	}
	return out
}

// TestStranger: what the rules of five systems do with the first connection
// of an address that none of them names, and whose rule decides.
func TestStranger(t *testing.T) {
	const redis = "-p tcp -m tcp --dport 6379"
	for _, tt := range []struct {
		name   string
		dir    string // under stUFW or stDocker
		edit   func(filter string) string
		ifaces []Iface
		target string // <proto> <address> <port>
		want   string // <stranger> [<origin>]
	}{
		{"allowed", "rules", nil, stPublic, "tcp 0.0.0.0 22", "open ufw"},
		{"allowed over IPv6", "rules", nil, stPublic, "tcp :: 22", "open ufw"},
		{"one ban", "rules", stBans(1), stPublic, "tcp 0.0.0.0 22", "open ufw"},
		{"2,000 bans", "rules", stBans(2000), stPublic, "tcp 0.0.0.0 22", "open ufw"},
		{"limited", "rules", nil, stPublic, "tcp 0.0.0.0 2222", "open ufw"},
		{"limited over IPv6", "rules", nil, stPublic, "tcp :: 2222", "open ufw"},
		{"rejected", "rules", nil, stPublic, "tcp 0.0.0.0 3000", "refused ufw"},
		{"one address denied", "rules", stFirst("-A ufw-user-input -s 198.51.100.7/32 -j DROP", "-A ufw-user-input "+redis+" -j ACCEPT"),
			stPublic, "tcp 0.0.0.0 6379", "open ufw"},
		{"one network allowed", "rules", stFirst("-A ufw-user-input -s 198.51.100.0/24 " + redis + " -j ACCEPT"), stPublic, "tcp 0.0.0.0 6379", "refused policy"},
		{"a private network allowed", "rules", nil, stPublic, "tcp 0.0.0.0 443", "refused policy"},
		{"allowed on the outside interface", "rules", stFirst("-A ufw-user-input -i eth0 " + redis + " -j ACCEPT"), stTwo, "tcp 0.0.0.0 6379", "open ufw"},
		{"allowed on the inside interface", "rules", stFirst("-A ufw-user-input -i eth1 " + redis + " -j ACCEPT"), stTwo, "tcp 0.0.0.0 6379", "refused policy"},
		{"allowed on the tailnet", "rules", stFirst("-A ufw-user-input -i tailscale0 " + redis + " -j ACCEPT"), stPublic, "tcp 0.0.0.0 6379", "refused policy"},
		{"allowed from a source port", "rules", stFirst("-A ufw-user-input -p tcp -m tcp --sport 53 -j ACCEPT"), stPublic, "tcp 0.0.0.0 6379", "open ufw"},
		{"closed", "enabled", nil, stPublic, "tcp 0.0.0.0 6379", "refused policy"},
		{"a line of UFW's framework", "enabled", stBefore("-A ufw-before-input", "-A ufw-before-input "+redis+" -j ACCEPT"), stPublic, "tcp 0.0.0.0 6379", "open ufw-framework"},
		{"incoming allowed by default", "enabled", stPolicy("ACCEPT", "ufw", "-A ufw-track-input -p tcp -m conntrack --ctstate NEW -j ACCEPT",
			"-A ufw-track-input -p udp -m conntrack --ctstate NEW -j ACCEPT"), stPublic, "tcp 0.0.0.0 6379", "open policy"},
		{"a port UFW does not log, incoming allowed by default", "enabled", stPolicy("ACCEPT", "ufw", "-A ufw-track-input -p tcp -m conntrack --ctstate NEW -j ACCEPT"),
			stPublic, "tcp 0.0.0.0 445", "open policy"},
		{"incoming rejected by default", "enabled", func(filter string) string {
			return stBefore("COMMIT", "-A ufw-reject-input -j REJECT --reject-with icmp-port-unreachable")(filter)
		}, stPublic, "tcp 0.0.0.0 6379", "refused policy"},

		{"no address of the family", "enabled", nil, stOnly4, "tcp :: 6379", "unreachable"},
		{"UFW off, no address of the family", "disabled", nil, stOnly4, "tcp :: 6379", "unreachable"},
		{"a home network, closed", "enabled", nil, stHome, "tcp 0.0.0.0 6379", "refused policy"},
		{"a home network, UFW off", "fresh", nil, stHome, "tcp 0.0.0.0 6379", "inside policy"},
		{"a home network, UFW off, IPv6", "fresh", nil, stHome, "tcp :: 6379", "inside policy"},
		{"a home network, allowed on the interface without a default route", "enabled",
			stLast("-A ufw-user-input -i eth1 " + redis + " -j ACCEPT"), stHome, "tcp 0.0.0.0 6379", "refused policy"},
		{"a private address without a default route", "fresh", nil, stIfaces(stLo, "eth1 10.0.0.5"), "tcp 0.0.0.0 6379", "unreachable"},
		{"a home network whose traffic leaves through an exit node", "enabled", stLast("-A ufw-user-input -i tailscale0 " + redis + " -j ACCEPT"),
			stIfaces(stLo, "eth0 192.168.1.10 default", "tailscale0 100.101.102.103 default"), "tcp 0.0.0.0 6379", "refused policy"},

		{"UFW off", "disabled", nil, stPublic, "tcp 0.0.0.0 6379", "open policy"},
		{"UFW off, IPv6", "disabled", nil, stPublic, "tcp :: 6379", "open policy"},
		{"UFW never on", "fresh", nil, stPublic, "udp 0.0.0.0 53", "open policy"},
		{"bound to a public address", "fresh", nil, stPublic, "tcp 198.51.100.10 5432", "open policy"},
		{"bound to a private address without a default route", "fresh", nil, stTwo, "tcp 10.0.0.5 6379", "unreachable"},
		{"bound to a private address with a default route", "fresh", nil, stHome, "tcp 192.168.1.10 6379", "inside policy"},
		{"bound to a private address with a default route, closed", "enabled", nil, stHome, "tcp 192.168.1.10 6379", "refused policy"},
		{"bound to a private address with a default route, allowed elsewhere", "enabled", stLast("-A ufw-user-input -i eth1 " + redis + " -j ACCEPT"),
			stHome, "tcp 192.168.1.10 6379", "refused policy"},
		{"bound to a private address beside a public one", "fresh", nil, stIfaces(stLo, "eth0 198.51.100.10 10.17.0.5 default"), "tcp 10.17.0.5 6379", "inside policy"},
		{"bound to a private address on a Docker bridge with a default route", "fresh", nil, stIfaces(stLo, "br0 10.17.0.5 default docker"), "tcp 10.17.0.5 6379", "inside policy"},
		{"bound to a shared address with a default route", "fresh", nil, stIfaces(stLo, "eth0 100.64.1.5 default"), "tcp 100.64.1.5 6379", "unreachable"},
		{"bound to a unique-local address with a default route", "fresh", nil, stHome, "tcp fd00::10 6379", "unreachable"},
		{"bound to Docker's address", "fresh", nil, stPublic, "tcp 172.17.0.1 5432", "unreachable"},
		{"bound to libvirt's address", "fresh", nil, stPublic, "udp 192.168.122.1 53", "unreachable"},
		{"bound to a tailnet address", "fresh", nil, stPublic, "tcp 100.101.102.103 8080", "unreachable"},
		{"bound to a unique-local address", "fresh", nil, stPublic, "tcp fd7a:115c:a1e0::5 8080", "unreachable"},
		{"bound to loopback", "fresh", nil, stPublic, "tcp 127.0.0.1 5432", "unreachable"},
		{"bound to an address the host no longer has", "fresh", nil, stPublic, "tcp 198.51.100.11 5432", "unreachable"},

		{"a public address on lo", "enabled", stLast("-A ufw-user-input -i eth0 " + redis + " -j ACCEPT"),
			stIfaces("lo 127.0.0.1 203.0.113.80", "eth0 10.0.0.2 default"), "tcp 0.0.0.0 6379", "open ufw"},
		{"a public address on an interface nobody is behind", "enabled", stLast("-A ufw-user-input -i eth0 " + redis + " -j ACCEPT"),
			stIfaces(stLo, "eth0 10.0.0.2 default", "dummy0 203.0.113.80"), "tcp 0.0.0.0 6379", "open ufw"},
		{"a public address on a Docker bridge", "fresh", nil,
			stIfaces(stLo, "eth0 2001:db8::10 default", "docker0 2001:db8:1::1 docker"), "tcp 2001:db8:1::1 6379", "open policy"},
		{"trusted containers do not open a port", "enabled", stLast("-A ufw6-user-input -i docker0 -j ACCEPT"),
			stIfaces(stLo, "eth0 2001:db8::10 default", "docker0 2001:db8:1::1 docker"), "tcp :: 6379", "refused policy"},
		{"a second uplink", "enabled", stLast("-A ufw-user-input -i eth1 " + redis + " -j ACCEPT"),
			stIfaces(stLo, "eth0 198.51.100.10 default", "eth1 203.0.113.80 default"), "tcp 0.0.0.0 6379", "open ufw"},
		{"a second uplink that is down", "enabled", stLast("-A ufw-user-input -i eth1 " + redis + " -j ACCEPT"),
			stIfaces(stLo, "eth0 198.51.100.10 default", "eth1 203.0.113.80 down"), "tcp 0.0.0.0 6379", "refused policy"},
		{"bound to the address of one of two uplinks", "enabled", stLast("-A ufw-user-input -i eth1 " + redis + " -j ACCEPT"),
			stIfaces(stLo, "eth0 198.51.100.10 default", "eth1 203.0.113.80 default"), "tcp 198.51.100.10 6379", "refused policy"},
		{"a public address on an interface that is down", "fresh", nil,
			stIfaces(stLo, "eth0 192.168.1.10 default", "eth1 203.0.113.80 down"), "tcp 0.0.0.0 6379", "inside policy"},
		{"a trusted network inside with public addresses", "enabled", stLast("-A ufw6-user-input -i wg0 -j ACCEPT"), stVPN, "tcp :: 6379", "refused policy"},
		{"bound to a public address of a trusted network inside", "enabled", stLast("-A ufw6-user-input -i wg0 -j ACCEPT"), stVPN, "tcp 2001:db8:5::1 6379", "refused policy"},
		{"bound to a public address inside, allowed on the outside interface", "enabled", stLast("-A ufw6-user-input -i eth0 -j ACCEPT"), stVPN,
			"tcp 2001:db8:5::1 6379", "open ufw"},
		{"a public address on lo that a default route leaves through", "enabled", stLast("-A ufw-user-input -i eth0 " + redis + " -j ACCEPT"),
			stIfaces("lo 127.0.0.1 203.0.113.80 default", "eth0 10.0.0.2 default"), "tcp 203.0.113.80 6379", "open ufw"},
		{"a public address on lo with two uplinks", "enabled", stLast("-A ufw-user-input -i eth1 " + redis + " -j ACCEPT"),
			stIfaces("lo 127.0.0.1 203.0.113.80", "eth0 10.0.0.2 default", "eth1 10.0.1.2 default"), "tcp 203.0.113.80 6379", "open ufw"},
		{"public addresses without a default route", "enabled", stLast("-A ufw-user-input -i eth1 " + redis + " -j ACCEPT"),
			stIfaces(stLo, "eth0 198.51.100.10", "eth1 203.0.113.80"), "tcp 0.0.0.0 6379", "open ufw"},
		{"bound to one of two public addresses without a default route", "enabled", stLast("-A ufw-user-input -i eth1 " + redis + " -j ACCEPT"),
			stIfaces(stLo, "eth0 198.51.100.10", "eth1 203.0.113.80"), "tcp 198.51.100.10 6379", "refused policy"},
		{"a public address on lo without a default route", "enabled", stLast("-A ufw-user-input -i eth0 " + redis + " -j ACCEPT"),
			stIfaces("lo 127.0.0.1 203.0.113.80", "eth0 10.0.0.2", "eth1 10.0.1.2"), "tcp 203.0.113.80 6379", "open ufw"},
		{"a public address on a Docker bridge without a default route", "fresh", nil, stIfaces(stLo, "eth0 10.0.0.2", "docker0 2001:db8:1::1 docker"), "tcp :: 6379", "unreachable"},
		{"containers on the host's own bridge", "fresh", nil, stIfaces(stLo, "br0 198.51.100.10 default docker", "eth0 port"), "tcp 0.0.0.0 6379", "open policy"},

		{"a last rule made by hand", "fresh", stLast("-A INPUT -p tcp -m tcp --dport 22 -j ACCEPT", "-A INPUT -j DROP"), stPublic, "tcp 0.0.0.0 6379", "refused other"},
		{"allowed by hand", "fresh", stLast("-A INPUT -p tcp -m tcp --dport 22 -j ACCEPT", "-A INPUT -j DROP"), stPublic, "tcp 0.0.0.0 22", "open other"},
		{"only one network allowed by hand", "fresh", stLast("-A INPUT ! -s 198.51.100.0/24 " + redis + " -j DROP"), stPublic, "tcp 0.0.0.0 6379", "refused other"},
		{"an address set", "fresh", stLast("-A INPUT -p tcp -m set --match-set office src -j DROP"), stPublic, "tcp 0.0.0.0 6379", "unknown"},
		{"an address set that decides about other ports", "fresh", stLast("-A INPUT -p tcp -m tcp --dport 22 -m set --match-set office src -j DROP"),
			stPublic, "tcp 0.0.0.0 6379", "open policy"},
		{"an address set behind one interface of two", "fresh", stLast("-A INPUT -i eth0 -m set --match-set office src -j DROP"),
			stIfaces(stLo, "eth0 198.51.100.10 default", "eth1 203.0.113.80 default"), "tcp 0.0.0.0 6379", "open policy"},
		{"an address set behind one uplink, the other closed", "fresh", stLast("-A INPUT -i eth0 -j DROP", "-A INPUT -i eth1 -m set --match-set office src -j DROP"),
			stIfaces(stLo, "eth0 198.51.100.10 default", "eth1 203.0.113.80 default"), "tcp 0.0.0.0 6379", "unknown"},
		{"only who knocked is let in", "fresh", stLast("-A INPUT " + redis + " -m recent ! --rcheck --name knock --mask 255.255.255.255 --rsource -j DROP"),
			stPublic, "tcp 0.0.0.0 6379", "refused other"},

		{"every address named, both halves allowed", "enabled", stLast("-A ufw-user-input -s 0.0.0.0/1 "+redis+" -j ACCEPT", "-A ufw-user-input -s 128.0.0.0/1 "+redis+" -j ACCEPT"),
			stPublic, "tcp 0.0.0.0 6379", "open ufw"},
		{"every address named, one half allowed", "enabled", stLast("-A ufw-user-input -s 0.0.0.0/1 "+redis+" -j ACCEPT", "-A ufw-user-input -s 128.0.0.0/1 "+redis+" -j DROP"),
			stPublic, "tcp 0.0.0.0 6379", "refused ufw"},
		{"every address named, one half by a set", "enabled", stLast("-A ufw-user-input -s 0.0.0.0/1 "+redis+" -j ACCEPT", "-A ufw-user-input -s 128.0.0.0/1 -m set --match-set office src -j ACCEPT"),
			stPublic, "tcp 0.0.0.0 6379", "unknown"},
		{"every address named, one half refused, the other by a set", "enabled", stLast("-A ufw-user-input -s 0.0.0.0/1 "+redis+" -j DROP", "-A ufw-user-input -s 128.0.0.0/1 -m set --match-set office src -j ACCEPT"),
			stPublic, "tcp 0.0.0.0 6379", "refused ufw"},
		{"every address named, one denied", "enabled", stLast("-A ufw-user-input -s 203.0.113.7/32 -j DROP", "-A ufw-user-input -s 0.0.0.0/1 "+redis+" -j ACCEPT",
			"-A ufw-user-input -s 128.0.0.0/1 "+redis+" -j ACCEPT"), stPublic, "tcp 0.0.0.0 6379", "open ufw"},
		{"every address named, one denied and one half", "enabled", stLast("-A ufw-user-input -s 5.0.0.1/32 -j DROP", "-A ufw-user-input -s 0.0.0.0/1 "+redis+" -j ACCEPT",
			"-A ufw-user-input -s 128.0.0.0/1 "+redis+" -j DROP"), stPublic, "tcp 0.0.0.0 6379", "refused ufw"},
		{"every address named, one allowed", "enabled", stLast("-A ufw-user-input -s 5.0.0.1/32 "+redis+" -j ACCEPT", "-A ufw-user-input -s 0.0.0.0/1 -j DROP",
			"-A ufw-user-input -s 128.0.0.0/1 -j DROP"), stPublic, "tcp 0.0.0.0 6379", "refused ufw"},
		{"every address named in sixteen parts, all allowed", "enabled", stParts(-1), stPublic, "tcp 0.0.0.0 6379", "open ufw"},
		{"every address named in sixteen parts, one denied", "enabled", stParts(2), stPublic, "tcp 0.0.0.0 6379", "refused ufw"},
		{"the whole IPv6 internet allowed", "enabled", stLast("-A ufw6-user-input -s 2000::/3 " + redis + " -j ACCEPT"), stPublic, "tcp :: 6379", "open ufw"},
		{"the whole IPv6 internet allowed, one address denied", "enabled",
			stLast("-A ufw6-user-input -s 2001:db8:7::1/128 -j DROP", "-A ufw6-user-input -s 2000::/3 "+redis+" -j ACCEPT"), stPublic, "tcp :: 6379", "open ufw"},

		{"published by Docker", stDocker + "/base", nil, stPublic, "tcp 0.0.0.0 8080", "open docker"},
		{"published by Docker, served by docker-proxy", stDocker + "/base", nil, stPublic, "tcp :: 8080", "refused policy"},
		{"published by Docker on loopback", stDocker + "/base", nil, stPublic, "tcp 127.0.0.1 8081", "unreachable"},
		{"allowed in Darkpanel's block", stDocker + "/block", nil, stPublic, "tcp 0.0.0.0 8080", "open darkpanel"},
		{"not allowed in Darkpanel's block", stDocker + "/block", nil, stPublic, "tcp 0.0.0.0 9090", "refused darkpanel"},
		{"SSH beside Darkpanel's block", stDocker + "/block", nil, stPublic, "tcp 0.0.0.0 22", "open ufw"},
		{"allowed by hand before Docker", stDocker + "/base", stBefore("-A DOCKER-FORWARD", "-A DOCKER-USER -i eth0 -p tcp -m tcp --dport 80 -j ACCEPT"),
			stPublic, "tcp 0.0.0.0 8080", "open other"},
		{"closed by hand before Docker", stDocker + "/base", stBefore("-A DOCKER-FORWARD", "-A DOCKER-USER ! -s 198.51.100.0/24 -i eth0 -j DROP"),
			stPublic, "tcp 0.0.0.0 8080", "refused other"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := strings.Fields(tt.target)
			target := Target{Proto: f[0], Addr: netip.MustParseAddr(f[1])}
			if _, err := fmt.Sscan(f[2], &target.Port); err != nil {
				t.Fatal(err)
			}
			family := fwstate.V6
			if target.Addr.Is4() {
				family = fwstate.V4
			}
			root, scenario := stUFW, tt.dir
			if s, ok := strings.CutPrefix(tt.dir, stDocker+"/"); ok {
				root, scenario = stDocker, s
			}
			for _, system := range stSystems {
				in := Input{Rules: stRecorded(t, filepath.Join(root, system, scenario), family, tt.edit), Family: family, Route: stRoute, Ifaces: tt.ifaces, Private: exPrivate()}
				v := stInternet(t, in, target)
				if got := strings.TrimSpace(v.Stranger + " " + v.Origin); got != tt.want {
					t.Errorf("%s: %s (verdict %s, note %q), want %s", system, got, v.Verdict, v.Note, tt.want)
				}
				if v.Stranger == StrangerUnknown && !strings.Contains(v.Note, "match set") {
					t.Errorf("%s: the note %q does not say which rule cannot be read", system, v.Note)
				}
			}
		})
	}
}

// TestStrangerOfTailscale: the port tailscaled opens for WireGuard is
// Tailscale's, on a host whose other rules are made by hand.
func TestStrangerOfTailscale(t *testing.T) {
	data, err := os.ReadFile("../eval/testdata/tailscale/v1.102-v4.save")
	if err != nil {
		t.Fatal(err)
	}
	in := Input{Rules: stParse(t, string(data)), Family: fwstate.V4, Ifaces: stPublic, Private: exPrivate()}
	for port, want := range map[string]string{"udp 41641": "open tailscale", "tcp 22": "open other", "tcp 6379": "refused policy"} {
		var target Target
		if _, err := fmt.Sscan(port, &target.Proto, &target.Port); err != nil {
			t.Fatal(err)
		}
		target.Addr = netip.IPv4Unspecified()
		if v := stInternet(t, in, target); v.Stranger+" "+v.Origin != want {
			t.Errorf("%s: %s %s, want %s", port, v.Stranger, v.Origin, want)
		}
	}
}

// TestStrangerNotes: a note names the rule that keeps the stranger unknown,
// also where the class is unknown for another rule or for the number of its
// groups, and stands beside a stranger that is known.
func TestStrangerNotes(t *testing.T) {
	const limit = "-A ufw-user-input -p tcp -m tcp --dport 22 -m limit --limit 3/min -j ACCEPT\n"
	const set = "-A ufw-user-input -p tcp -m tcp --dport 22 -m set --match-set office src -j ACCEPT\n"
	var many strings.Builder
	for i := range 5000 {
		fmt.Fprintf(&many, "-A ufw-user-input -s 198.18.%d.%d/32 -j DROP\n", 2*i/256, 2*i%256)
	}
	halves := "-A ufw-user-input -s 0.0.0.0/1 -j ACCEPT\n-A ufw-user-input -s 128.0.0.0/1 -j ACCEPT\n"
	for _, tt := range []struct{ name, rules, stranger, verdict, note string }{
		{"a rate alone", limit, StrangerOpen, evUnknown, "match limit"},
		{"a rate for the first group, a set for the others", "-A ufw-user-input -s 0.0.0.0/8 -p tcp -m tcp --dport 22 -m limit --limit 3/min -j ACCEPT\n" + set, StrangerUnknown, evUnknown, "match set"},
		{"too many groups for the class", many.String() + exOpen, StrangerOpen, evUnknown, "too many partitions"},
		{"too many groups, then a set", many.String() + set, StrangerUnknown, evUnknown, "match set"},
		{"every address named, many denied", many.String() + halves, StrangerOpen, evUnknown, "too many partitions"},
	} {
		in := Input{Rules: exRules(t, tt.rules), Family: fwstate.V4, Ifaces: stOnly4, Private: exPrivate()}
		v := stInternet(t, in, Target{Proto: "tcp", Addr: netip.IPv4Unspecified(), Port: 22})
		if v.Stranger != tt.stranger || v.Verdict != tt.verdict || !strings.Contains(v.Note, tt.note) {
			t.Errorf("%s: stranger %s, verdict %s, note %q; want %s, %s and a note with %q", tt.name, v.Stranger, v.Verdict, v.Note, tt.stranger, tt.verdict, tt.note)
		}
	}
	in := Input{Rules: exRules(t, halves), Family: fwstate.V4, Ifaces: stOnly4, Private: exPrivate(), MaxProbes: 1}
	if v := stInternet(t, in, Target{Proto: "tcp", Addr: netip.IPv4Unspecified(), Port: 22}); v.Stranger != StrangerUnknown || v.Note != "too many partitions" {
		t.Errorf("more groups than probes: stranger %s, note %q; want it unknown for too many partitions", v.Stranger, v.Note)
	}
}

// TestStrangerWithoutRules: without rules to read, only a port that nobody
// can address is decided.
func TestStrangerWithoutRules(t *testing.T) {
	for _, tt := range []struct {
		ifaces []Iface
		want   string
	}{{stPublic, StrangerUnknown}, {stOnly4, StrangerUnreachable}} {
		v := stInternet(t, Input{Family: fwstate.V6, Ifaces: tt.ifaces, Private: exPrivate()}, Target{Proto: "tcp", Addr: netip.IPv6Unspecified(), Port: 22})
		if v.Stranger != tt.want || v.Note != "no ruleset for this family" {
			t.Errorf("stranger %s, note %q; want %s", v.Stranger, v.Note, tt.want)
		}
	}
	empty := Input{Rules: &netfilter.Ruleset{}, Family: fwstate.V4, Ifaces: stPublic, Private: exPrivate()}
	if v := stInternet(t, empty, Target{Proto: "tcp", Addr: netip.IPv4Unspecified(), Port: 22}); v.Stranger != StrangerOpen || v.Origin != OriginPolicy {
		t.Errorf("no table at all: %s %s, want open by the policy", v.Stranger, v.Origin)
	}
}

// TestStrangerIsOfTheInternet: the address asked for is one that packets
// from the internet carry, and none the admin counts as private.
func TestStrangerIsOfTheInternet(t *testing.T) {
	asked := map[netip.Addr]bool{}
	in := Input{
		Rules: stParse(t, "*nat\n:PREROUTING ACCEPT [0:0]\n-A PREROUTING -p tcp -m tcp --dport 80 -j DNAT --to-destination 192.168.122.10\nCOMMIT\n"),
		Route: func(p fwstate.Packet) (string, string, error) {
			if p.First {
				asked[p.Src] = true
			}
			return "forward", "virbr0", nil
		},
		Family: fwstate.V4, Ifaces: stOnly4, Private: append(exPrivate(), netip.MustParsePrefix("1.0.0.0/8")),
	}
	if v := stInternet(t, in, Target{Proto: "tcp", Addr: netip.IPv4Unspecified(), Port: 80}); v.Stranger != StrangerOpen {
		t.Errorf("stranger %s, want open", v.Stranger)
	}
	if want := netip.MustParseAddr("2.0.0.0"); len(asked) != 1 || !asked[want] {
		t.Errorf("asked the way of %v, want of %s alone", asked, want)
	}
}

// TestDefaults: a port and a forwarded packet that no rule names are let in
// where nothing filters and refused by UFW's own policies, on five systems
// in both families.
func TestDefaults(t *testing.T) {
	scenarios := map[string]string{"fresh": StrangerOpen, "disabled": StrangerOpen}
	for _, s := range []string{"enabled", "rules", "ipv6no", "logging", "manual", "sysctl"} {
		scenarios[s] = StrangerRefused
	}
	for _, system := range stSystems {
		for scenario, want := range scenarios {
			for _, family := range []fwstate.Family{fwstate.V4, fwstate.V6} {
				in := Input{Rules: stRecorded(t, filepath.Join(stUFW, system, scenario), family, nil), Family: family, Ifaces: stPublic, Private: exPrivate()}
				if got := (Default{Family: string(family), In: want, Forward: want}); Defaults(in) != got {
					t.Errorf("%s %s %s: %+v, want %+v", system, scenario, family, Defaults(in), got)
				}
			}
		}
		for _, scenario := range []string{"base", "block"} {
			for _, family := range []fwstate.Family{fwstate.V4, fwstate.V6} {
				in := Input{Rules: stRecorded(t, filepath.Join(stDocker, system, scenario), family, nil), Family: family, Route: stRoute, Ifaces: stPublic, Private: exPrivate()}
				if got := Defaults(in); got.In != StrangerRefused || got.Forward != StrangerRefused {
					t.Errorf("Docker on %s %s %s: %+v, want both refused", system, scenario, family, got)
				}
			}
		}
	}
}

func TestDefaultsOfOtherRules(t *testing.T) {
	docker, err := os.ReadFile("../eval/testdata/docker28/v4.save")
	if err != nil {
		t.Fatal(err)
	}
	filter := func(policy, rules string) string {
		return "*filter\n:INPUT " + policy + " [0:0]\n:FORWARD " + policy + " [0:0]\n:OUTPUT ACCEPT [0:0]\n" + rules + "COMMIT\n"
	}
	high := func(verdict string) string {
		return "-A INPUT -p tcp -m tcp --dport 60000:65535 -j " + verdict + "\n-A INPUT -p udp -m multiport --dports 53,60000:65535 -j " + verdict + "\n"
	}
	for _, tt := range []struct {
		name, rules string
		ifaces      []Iface
		in, forward string
	}{
		{"Docker without UFW", string(docker), stPublic, StrangerOpen, StrangerRefused},
		{"a last rule made by hand", filter("ACCEPT", "-A INPUT -p tcp -m tcp --dport 22 -j ACCEPT\n-A INPUT -j DROP\n"), stPublic, StrangerRefused, StrangerOpen},
		{"a last rule made by hand for forwarded packets", filter("ACCEPT", "-A FORWARD -j DROP\n"), stPublic, StrangerOpen, StrangerRefused},
		{"nothing forwarded from outside", filter("ACCEPT", "-A FORWARD -i eth0 -j DROP\n"), stPublic, StrangerOpen, StrangerRefused},
		{"high ports refused by a rule", filter("ACCEPT", high("DROP")), stPublic, StrangerOpen, StrangerOpen},
		{"high ports allowed by a rule", filter("DROP", high("ACCEPT")), stPublic, StrangerRefused, StrangerRefused},
		{"every port named", filter("ACCEPT", "-A INPUT -p tcp -m tcp --dport 1:65535 -j DROP\n-A INPUT -p udp -m udp --dport 1:65535 -j DROP\n"), stPublic, StrangerRefused, StrangerOpen},
		{"TCP alone refused", filter("ACCEPT", "-A INPUT -p tcp -j DROP\n-A FORWARD -p tcp -j DROP\n"), stPublic, StrangerOpen, StrangerOpen},
		{"a network allowed", filter("DROP", "-A INPUT -s 5.0.0.0/8 -j ACCEPT\n-A FORWARD -d 1.0.0.0/8 -j ACCEPT\n"), stPublic, StrangerRefused, StrangerRefused},
		{"an address set", filter("ACCEPT", "-A INPUT -m set --match-set office src -j DROP\n-A FORWARD -m set --match-set office src -j DROP\n"), stPublic, StrangerUnknown, StrangerUnknown},
		{"private addresses only", filter("ACCEPT", ""), stHome, StrangerInside, StrangerOpen},
		{"a trusted network inside with public addresses", filter("DROP", "-A INPUT -i wg0 -j ACCEPT\n-A FORWARD -i wg0 -j ACCEPT\n"), stVPN, StrangerRefused, StrangerRefused},
		{"the second of two uplinks trusted", filter("DROP", "-A INPUT -i eth1 -j ACCEPT\n-A FORWARD -i eth1 -j ACCEPT\n"),
			stIfaces(stLo, "eth0 198.51.100.10 default", "eth1 203.0.113.80 default"), StrangerOpen, StrangerOpen},
		{"no address", filter("ACCEPT", ""), stIfaces(stLo), StrangerUnreachable, StrangerOpen},
		{"no address, forwarding refused", filter("DROP", "-A FORWARD -i wg0 -j ACCEPT\n"), stIfaces(stLo, "wg0"), StrangerUnreachable, StrangerRefused},
	} {
		in := Input{Rules: stParse(t, tt.rules), Family: fwstate.V4, Ifaces: tt.ifaces, Private: exPrivate()}
		if got, want := Defaults(in), (Default{Family: "v4", In: tt.in, Forward: tt.forward}); got != want {
			t.Errorf("%s: %+v, want %+v", tt.name, got, want)
		}
	}
	asked := map[uint16]bool{}
	Defaults(Input{
		Rules: stParse(t, "*nat\n:PREROUTING ACCEPT [0:0]\n-A PREROUTING -p tcp -m multiport --dports 22,65000:65535 -j ACCEPT\n"+
			"-A PREROUTING -p tcp -m conntrack --ctorigdstport 64999 -j ACCEPT\n-A PREROUTING -m addrtype --dst-type LOCAL -j DNAT --to-destination 10.0.0.9\nCOMMIT\n"),
		Route:  func(p fwstate.Packet) (string, string, error) { asked[p.DstPort] = true; return "forward", "eth1", nil },
		Family: fwstate.V4, Ifaces: stPublic,
	})
	if len(asked) != 1 || !asked[64998] {
		t.Errorf("asked for the ports %v, want 64998, the highest that no rule names", asked)
	}
	for _, tt := range []struct {
		ifaces []Iface
		in     string
	}{{stPublic, StrangerUnknown}, {stOnly4, StrangerUnreachable}} {
		if got, want := Defaults(Input{Family: fwstate.V6, Ifaces: tt.ifaces}), (Default{Family: "v6", In: tt.in, Forward: StrangerUnknown}); got != want {
			t.Errorf("no rules to read: %+v, want %+v", got, want)
		}
	}
}
