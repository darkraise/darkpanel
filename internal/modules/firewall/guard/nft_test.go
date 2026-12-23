package guard

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/modules/firewall/eval"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/modules/firewall/loaded"
	"github.com/darkraise/darkpanel/internal/modules/firewall/predict"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
)

// ngDocker is Docker's table with port 443 published for 172.30.0.2 on dp-panel
// and 8080 for 172.30.0.9. Its three empty places are for rules that no version
// has yet.
const ngDocker = `table ip docker-bridges {
	map filter-forward-in-jumps {
		type ifname : verdict
		elements = { "dp-panel" : jump filter-forward-in__dp-panel }
	}

	chain filter-FORWARD {
		type filter hook forward priority filter; policy accept;
		oifname vmap @filter-forward-in-jumps
	}
BASE
	chain nat-OUTPUT {
		type nat hook output priority -100; policy accept;
		ip daddr != 127.0.0.0/8 fib daddr type local counter packets 0 bytes 0 jump nat-prerouting-and-output
	}

	chain nat-PREROUTING {
		type nat hook prerouting priority dstnat; policy accept;
		fib daddr type local counter packets 0 bytes 0 jump nat-prerouting-and-output
	}

	chain nat-prerouting-and-output {
		NAT
		iifname != "dp-panel" tcp dport 443 counter packets 0 bytes 0 dnat to 172.30.0.2:443 comment "DNAT"
		iifname != "dp-panel" tcp dport 8080 counter packets 0 bytes 0 dnat to 172.30.0.9:80 comment "DNAT"
	}

	chain raw-PREROUTING {
		type filter hook prerouting priority raw; policy accept;
		RAW
		ip daddr 172.30.0.2 iifname != "dp-panel" counter packets 0 bytes 0 drop comment "DROP DIRECT ACCESS"
	}

	chain filter-forward-in__dp-panel {
		ct state established,related counter packets 0 bytes 0 accept
		ip daddr 172.30.0.2 tcp dport 443 counter packets 0 bytes 0 accept
		ip daddr 172.30.0.9 tcp dport 80 counter packets 0 bytes 0 accept
		counter packets 0 bytes 0 drop comment "UNPUBLISHED PORT DROP"
	}
}
`

// ngUnread fills the three places.
func ngUnread(base, nat, raw string) string {
	return strings.NewReplacer("BASE", base, "NAT", nat, "RAW", raw).Replace(ngDocker)
}

// ngGate is Darkpanel's table that lets everybody reach the published ports.
func ngGate(ports ...uint16) string {
	in := dockerfw.BlockInput{CustomBridges: []string{panelBridge}, Settings: dockerfw.DefaultSettings()}
	for _, port := range ports {
		b := dockerfw.Binding{Selector: "npm", HostPort: port, Proto: "tcp"}
		to := map[uint16]netip.AddrPort{443: netip.MustParseAddrPort("172.30.0.2:443"), 8080: netip.MustParseAddrPort("172.30.0.9:80")}[port]
		in.Lines = append(in.Lines, dockerfw.BindingLine{Proto: "tcp", ContainerAddr: to.Addr(), ContainerPort: to.Port(), HostPort: port, Chain: b.Chain()})
		in.Chains = append(in.Chains, dockerfw.BindingChain{Name: b.Chain()})
	}
	return string(dockerfw.RenderGate(in, nil, true))
}

// ngState is a host with UFW, which denies incoming and routed traffic but for
// its rules, beside Docker's table and Darkpanel's.
func ngState(t *testing.T, docker, gate string, input ...string) fwstate.Loaded {
	t.Helper()
	table := func(rules ...string) string {
		return "*filter\n:INPUT DROP [0:0]\n:FORWARD DROP [0:0]\n:OUTPUT ACCEPT [0:0]\n" + strings.Join(rules, "\n") + "\nCOMMIT\n"
	}
	proxy := "-A INPUT -i dp-panel -p tcp -m tcp --dport 8080 -j ACCEPT"
	st := v1r21State(t, table(append(input, proxy, "-A FORWARD -m mark --mark 0x1000000/0x1000000 -j ACCEPT")...), table(input...))
	st.NFT = &fwstate.DockerNFT{}
	loaded.SetDocker(st.NFT, fwstate.V4, []byte(docker), nil)
	if gate != "" {
		loaded.SetGate(st.NFT, []byte(gate), nil)
	}
	return st
}

// ngHost has a session of somebody who came in by SSH.
func ngHost() Host {
	return v1r21Fib{&gHost{ifaces: ckIfaces(), table: v1r21HostRoutes(), sockets: []netstat.Socket{
		flSock(netstat.ProtoTCP, netstat.StateListen, "0.0.0.0:22", "", "sshd", 10),
		flSock(netstat.ProtoTCP, netstat.StateEstablished, "192.0.2.1:22", "203.0.113.7:50000", "sshd-session", 11),
	}}}
}

func ngCheck(t *testing.T, before, after fwstate.Loaded, compare string, plan *core.GuardContext) core.Guard {
	t.Helper()
	env, _, _ := ckEnv()
	ckRunning(env)
	g, _, err := Checker{Host: ngHost()}.Check(context.Background(), env, after, Input{Plan: plan, Before: &before, Compare: compare, Eval: eval.Evaluate})
	if err != nil {
		t.Fatal(err)
	}
	return g
}

const (
	ngSSH   = "-A INPUT -p tcp -m tcp --dport 22 -j ACCEPT"
	ngOther = "-A INPUT -p tcp -m tcp --dport 8443 -j ACCEPT"
)

// ngParts are Docker's table with a part that Darkpanel does not know, by the
// name that the guard has for it.
func ngParts() map[string]string {
	const base = "\n\tchain mangle-FORWARD {\n\t\ttype filter hook forward priority mangle; policy accept;\n\t\taccept\n\t}\n"
	return map[string]string{
		`ip docker-bridges raw-PREROUTING: nft statement "notrack"`:             ngUnread("", "", "notrack"),
		`ip docker-bridges nat-prerouting-and-output: nft statement "queue to"`: ngUnread("", "queue to 3", ""),
		`ip docker-bridges mangle-FORWARD`:                                      ngUnread(base, "", ""),
	}
}

// TestNFTUnread: what Darkpanel cannot read of Docker's tables keeps nobody from
// changing the rule for another port, and the guard names it.
func TestNFTUnread(t *testing.T) {
	for name, docker := range ngParts() {
		before, after := ngState(t, docker, "", ngSSH, ngOther), ngState(t, docker, "", ngSSH)
		if g := ngCheck(t, before, after, "", nil); !g.OK || !strings.Contains(g.Message, name) {
			t.Errorf("%s: the guard is %+v, want it to pass and to name it", name, g)
		}
	}
	whole := ngUnread("", "", "")
	if g := ngCheck(t, ngState(t, whole, "", ngSSH, ngOther), ngState(t, whole, "", ngSSH), "", nil); !g.OK || strings.Contains(g.Message, "left out") {
		t.Errorf("everything is known: the guard is %+v", g)
	}
}

// TestNFTUnreadGuard: beside such a part the guard still keeps the rule for SSH.
func TestNFTUnreadGuard(t *testing.T) {
	for name, docker := range ngParts() {
		g := ngCheck(t, ngState(t, docker, "", ngSSH, ngOther), ngState(t, docker, "", ngOther), "", nil)
		if g.OK || !strings.Contains(g.Message, "ssh from 203.0.113.7 to 192.0.2.1:22 on eth0: drop") {
			t.Errorf("%s: the guard is %+v, want it to refuse a change that cuts SSH", name, g)
		}
	}
}

// TestGuardCompare: which flow the state before the change excuses.
func TestGuardCompare(t *testing.T) {
	const undecided = "-A INPUT -p tcp -m tcp --dport 22 -m set --match-set office src -j ACCEPT"
	docker := ngUnread("", "", "")
	for name, tt := range map[string]struct {
		before, after []string
		passes        map[string]bool
	}{
		"closed before":               {nil, nil, map[string]bool{CompareClosed: true, CompareSame: true}},
		"open before":                 {[]string{ngSSH}, nil, nil},
		"undecided before and after":  {[]string{undecided}, []string{undecided}, map[string]bool{CompareSame: true}},
		"undecided before, now shut":  {[]string{undecided}, nil, nil},
		"undecided by another rule":   {[]string{undecided}, []string{ngOther, undecided}, nil},
		"closed before, open by then": {nil, []string{ngSSH}, map[string]bool{"": true, CompareClosed: true, CompareSame: true}},
	} {
		for _, compare := range []string{"", CompareClosed, CompareSame} {
			if g := ngCheck(t, ngState(t, docker, "", tt.before...), ngState(t, docker, "", tt.after...), compare, nil); g.OK != tt.passes[compare] {
				t.Errorf("%s, compared as %q: %+v, want it to pass: %v", name, compare, g, tt.passes[compare])
			}
		}
	}
	// A flow that nobody could evaluate is excused by nothing.
	incomplete := &core.GuardContext{}
	st := ngState(t, docker, "", ngSSH)
	if g := ngCheck(t, st, st, CompareSame, incomplete); g.OK {
		t.Errorf("the controller's topology is not known: %+v, want it refused", g)
	}
}

// TestGuardThroughDockerNFT: a panel behind Nginx Proxy Manager is reached at a
// port that Docker publishes, so Darkpanel's table has to let it in. The rule for
// another port may go.
func TestGuardThroughDockerNFT(t *testing.T) {
	docker, plan := ngUnread("", "", ""), w11b09Plan("0.0.0.0:443")
	before := ngState(t, docker, ngGate(443, 8080), ngSSH)
	predicted, err := predict.Predict(fwstate.Config{}, before, fwstate.TransNone)
	if err != nil {
		t.Fatal(err)
	}
	for name, tt := range map[string]struct {
		after fwstate.Loaded
		ok    bool
	}{
		"as before":                   {before, true},
		"as UFW leaves it":            {predicted, true},
		"without the rule for 443":    {ngState(t, docker, ngGate(8080), ngSSH), false},
		"without the rule for 8080":   {ngState(t, docker, ngGate(443), ngSSH), true},
		"without Darkpanel's table":   {ngState(t, docker, "", ngSSH), false},
		"without Docker's own chains": {ngState(t, strings.Replace(docker, "172.30.0.2 tcp dport 443 counter packets 0 bytes 0 accept", "172.30.0.2 tcp dport 444 accept", 1), ngGate(443, 8080), ngSSH), false},
	} {
		g := ngCheck(t, before, tt.after, "", plan)
		if g.OK != tt.ok || !tt.ok && !strings.Contains(g.Message, "exposure exp1 public from ") {
			t.Errorf("%s: %+v, want it to pass: %v", name, g, tt.ok)
		}
	}
}

// ngUnlisted is st when nft did not list Docker's table.
func ngUnlisted(st fwstate.Loaded) fwstate.Loaded {
	n := *st.NFT
	n.Docker4 = nil
	loaded.SetDocker(&n, fwstate.V4, nil, errors.New("loaded: /usr/sbin/nft list table ip docker-bridges: platform: /usr/sbin/nft: context deadline exceeded"))
	st.NFT = &n
	return st
}

// TestGuardUnreadTranslation: beside rules of Docker's that could not be read, a panel
// behind a port that Docker publishes is still followed to its container, although
// UFW lets that port in for the host itself. So a change that shuts it is refused, and
// one for another port, or for a container that has another address by now, is not.
func TestGuardUnreadTranslation(t *testing.T) {
	const (
		web         = "-A INPUT -p tcp -m tcp --dport 443 -j ACCEPT"
		translates  = "tcp dport 443 counter packets 0 bytes 0 dnat"
		accepts     = "ip daddr 172.30.0.2 tcp dport 443 counter"
		addr, moved = "172.30.0.2", "172.30.0.7"
	)
	whole := ngUnread("", "", "")
	newer := strings.Replace(whole, translates, "tcp dport 443 ip dscp cs0 counter packets 0 bytes 0 dnat", 1)
	newest := strings.Replace(newer, accepts, "ip daddr 172.30.0.2 tcp dport 443 ip dscp cs0 counter", 1)
	if newer == whole || newest == newer {
		t.Fatal("the table has other rules")
	}
	state := func(docker, gate string) fwstate.Loaded { return ngState(t, docker, gate, ngSSH, web) }
	gate := ngGate(443, 8080)
	for name, tt := range map[string]struct {
		docker string
		how    func(fwstate.Loaded) fwstate.Loaded
		says   string
	}{
		"everything is read":                {whole, nil, "exposure exp1"},
		"the translation is not":            {newer, nil, `nft statement "ip dscp"`},
		"nor is the rule that lets it in":   {newest, nil, `nft statement "ip dscp"`},
		"nft did not list the table":        {whole, ngUnlisted, "Docker's tables could not be read and were left out: ip docker-bridges: platform: /usr/sbin/nft: context deadline exceeded"},
		"nor one with a rule nobody knows": {newer, ngUnlisted, "could not be read"},
	} {
		if tt.how == nil {
			tt.how = func(st fwstate.Loaded) fwstate.Loaded { return st }
		}
		there := strings.ReplaceAll(tt.docker, addr, moved)
		for change, c := range map[string]struct {
			docker, before, after string
			ok                    bool
		}{
			"nothing":                         {tt.docker, gate, gate, true},
			"the rule for 443":                {tt.docker, gate, ngGate(8080), false},
			"the rule for 8080":               {tt.docker, gate, ngGate(443), true},
			"Darkpanel's table":               {tt.docker, gate, "", false},
			"the container's address":         {there, gate, strings.ReplaceAll(gate, addr, moved), true},
			"the rule for 443, which is new":  {tt.docker, ngGate(8080), gate, true},
			"the first rules that there are": {tt.docker, "", gate, true},
		} {
			g := ngCheck(t, tt.how(state(c.docker, c.before)), tt.how(state(c.docker, c.after)), "", w11b09Plan("0.0.0.0:443"))
			if g.OK != c.ok || !c.ok && !strings.Contains(g.Message, "exposure exp1 public from ") || tt.docker != whole && !strings.Contains(g.Message, tt.says) {
				t.Errorf("%s, a change of %s: %+v, want it to pass: %v", name, change, g, c.ok)
			}
		}
	}

	// Somebody in a private network needs no rule for the port. The program that
	// Docker runs for it tells where it leads.
	private := func(ranges ...string) string {
		s := dockerfw.Settings{}
		for _, r := range ranges {
			s.PrivateSources = append(s.PrivateSources, netip.MustParsePrefix(r))
		}
		return string(dockerfw.RenderGate(dockerfw.BlockInput{CustomBridges: []string{panelBridge}, Settings: s}, nil, true))
	}
	host := ngHost().(v1r21Fib)
	listener := flSock(netstat.ProtoTCP, netstat.StateListen, "0.0.0.0:443", "", dockerProxy, 900)
	host.sockets = append(host.sockets, listener)
	host.cmdlines = map[int][]string{900: w12cProxyArgs(addr, "443")}
	plan := w11b09Plan("0.0.0.0:443")
	plan.Client = &core.Peer{Addr: netip.MustParseAddr("10.0.0.9"), Port: 51000}
	for ranges, ok := range map[string]bool{"10.0.0.0/8 192.168.0.0/16": true, "192.168.0.0/16": false} {
		env, _, _ := ckEnv()
		ckRunning(env)
		before := ngUnlisted(state(whole, private("10.0.0.0/8", "192.168.0.0/16")))
		g, _, err := Checker{Host: host}.Check(context.Background(), env, ngUnlisted(state(whole, private(strings.Fields(ranges)...))), Input{Plan: plan, Before: &before, Eval: eval.Evaluate})
		if err != nil {
			t.Fatal(err)
		}
		if g.OK != ok || !ok && !strings.Contains(g.Message, "exposure exp1 client from 10.0.0.9 ") {
			t.Errorf("the private ranges %s: %+v, want it to pass: %v", ranges, g, ok)
		}
	}
}
