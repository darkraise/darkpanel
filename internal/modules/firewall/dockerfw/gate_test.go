package dockerfw

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
)

// gtHost has every kind of rule, network and forward that a gate has a line
// for, and the bridges that belong to no Docker network.
func gtHost() (rows []ContainerRule, facts Facts, s Settings, others []string) {
	row := func(id, selector, addr string, port uint16, proto string, kind Kind, from string) {
		r := ContainerRule{ID: id, Binding: Binding{Selector: selector, HostPort: port, Proto: proto}, Kind: kind}
		if addr != "" {
			r.Binding.HostAddr = bkA(addr)
		}
		if from != "" {
			r.From = bkP(from)
		}
		rows = append(rows, r)
	}
	row("01", "web", "", 8080, "tcp", Allow, "")
	row("02", "web", "", 8080, "tcp", Deny, "203.0.113.0/24")
	row("03", "web", "", 8080, "tcp", Deny, "198.51.100.9/32")
	row("04", "web", "", 8080, "tcp", Deny, "2001:db8:bad::/48")
	row("05", "web", "203.0.113.1", 8082, "tcp", Allow, "198.51.100.0/24")
	row("06", "six", "", 8443, "tcp", Allow, "0.0.0.0/0")
	row("07", "six", "", 8443, "tcp", Allow, "::/0")
	row("08", "six", "", 8443, "tcp", Deny, "2001:db8:bad::1/128")
	row("09", "six", "2001:db8:1::1", 5354, "udp", Allow, "")
	row("10", "shop/api", "", 9090, "tcp", Allow, "198.51.100.7/32")

	v4, v6 := bkA("0.0.0.0"), bkA("::")
	facts = Facts{
		Networks: []Network{
			{ID: "aaaaaaaaaaaaaaaa", Name: "bridge", Driver: "bridge", Bridge: "docker0", Subnets: bkPs("172.17.0.0/16")},
			{ID: "bbbbbbbbbbbbbbbb", Name: "custom", Driver: "bridge", Bridge: "dpcustom", Subnets: bkPs("172.30.0.0/24")},
			{ID: "cccccccccccccccc", Name: "dotted", Driver: "bridge", Bridge: "dp_net.2-a", Subnets: bkPs("172.31.0.0/24", "fd00:beef::/64"), IPv6: true},
			{ID: "dddddddddddddddd", Name: "host", Driver: "host"},
			{ID: "0123456789abcdef", Name: "v6net", Driver: "bridge", Bridge: "br-0123456789ab", Subnets: bkPs("172.18.0.0/16", "fd00:dead::/64"), IPv6: true},
		},
		Containers: []Container{
			{ID: "a1", Name: "shop-api-1", Project: "shop", Service: "api",
				Ports:     []Published{{HostAddr: bkA("203.0.113.1"), HostPort: 9090, ContainerPort: 80, Proto: "tcp"}},
				Endpoints: []Endpoint{{Network: "custom", Bridge: "dpcustom", Addr4: bkA("172.30.0.9")}}},
			{ID: "a2", Name: "shop-api-2", Project: "shop", Service: "api",
				Ports: []Published{{HostAddr: bkA("203.0.113.2"), HostPort: 9090, ContainerPort: 80, Proto: "tcp"}},
				Endpoints: []Endpoint{{Network: "custom", Bridge: "dpcustom", Addr4: bkA("172.30.0.3")},
					{Network: "dotted", Bridge: "dp_net.2-a", Addr4: bkA("172.31.0.3"), Addr6: bkA("fd00:beef::3")}}},
			{ID: "a3", Name: "six",
				Ports: []Published{{HostAddr: v4, HostPort: 8443, ContainerPort: 80, Proto: "tcp"}, {HostAddr: v6, HostPort: 8443, ContainerPort: 80, Proto: "tcp"},
					{HostAddr: v4, HostPort: 5354, ContainerPort: 53, Proto: "udp"}, {HostAddr: v6, HostPort: 5354, ContainerPort: 53, Proto: "udp"}},
				Endpoints: []Endpoint{{Network: "v6net", Bridge: "br-0123456789ab", Addr4: bkA("172.18.0.2"), Addr6: bkA("fd00:dead::2")}}},
			{ID: "a4", Name: "web",
				Ports: []Published{{HostAddr: v4, HostPort: 8080, ContainerPort: 80, Proto: "tcp"}, {HostAddr: v6, HostPort: 8080, ContainerPort: 80, Proto: "tcp"},
					{HostAddr: bkA("203.0.113.1"), HostPort: 8082, ContainerPort: 80, Proto: "tcp"}},
				Endpoints: []Endpoint{{Network: "bridge", Bridge: "docker0", Addr4: bkA("172.17.0.2")}}},
		},
	}
	s = DefaultSettings()
	s.PrivateSources = append(s.PrivateSources, bkPs("203.0.113.77/32", "2001:db8:4000::/35", "2001:db8:5::7/128")...)
	s.ForwardExemptions = []Exemption{
		{InInterface: "eth+", OrigDestination: bkA("203.0.113.1"), OrigPort: 2222, Destination: bkA("10.8.0.2"), Proto: "tcp", Port: 22},
		{OrigDestination: bkA("203.0.113.1"), Destination: bkA("10.8.0.3"), Proto: "udp"},
		{InInterface: "eth0", OrigDestination: bkA("2001:db8:1::1"), Destination: bkA("fd00:8::2"), Proto: "udp", Port: 51820},
		{OrigDestination: bkA("2001:db8:1::1"), OrigPort: 2200, Destination: bkA("fd00:8::3"), Proto: "tcp"},
	}
	return rows, facts, s, []string{"br-vm0", "br-lan"}
}

// gtFile is a gate as it has to be. The harness loads these files with the
// nft of every system and compares what it prints.
func gtFile(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "gate", name)) //nolint:gosec // G304: a file of this package
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRenderGate(t *testing.T) {
	rows, facts, s, others := gtHost()
	for name, marks := range map[string]bool{"marks.nft": true, "no-marks.nft": false} {
		want := gtFile(t, name)
		if got := string(RenderGate(Realize(rows, facts, s).Block, others, marks)); got != want {
			t.Errorf("%s: the gate is\n%s\nwant\n%s", name, got, want)
		}
		rows, facts := slices.Clone(rows), Facts{Containers: slices.Clone(facts.Containers), Networks: slices.Clone(facts.Networks)}
		slices.Reverse(rows)
		slices.Reverse(facts.Containers)
		slices.Reverse(facts.Networks)
		others := slices.Clone(others)
		slices.Reverse(others)
		if got := string(RenderGate(Realize(rows, facts, s).Block, others, marks)); got != want {
			t.Errorf("%s: with rows, containers and networks in another order the gate is\n%s\nwant\n%s", name, got, want)
		}
	}
}

func TestRenderGateNothingPublished(t *testing.T) {
	want := gtFile(t, "nothing.nft")
	if got := string(RenderGate(BlockInput{}, nil, true)); got != want {
		t.Errorf("the gate is\n%s\nwant\n%s", got, want)
	}
	// A chain that no line leads to.
	if got := string(RenderGate(BlockInput{Chains: []BindingChain{{Name: "dp-b-aaaaaaaaaaaa"}}}, nil, true)); got != want {
		t.Errorf("with a chain that nothing jumps to the gate is\n%s\nwant\n%s", got, want)
	}
}

// A name that is no plain interface name would change the text around it.
func TestRenderGateBadNames(t *testing.T) {
	want := gtFile(t, "nothing.nft")
	bad := []string{"", `a" accept`, "a\naccept", "a*", "a b", "sixteen-letters-", "ä"}
	if got := string(RenderGate(BlockInput{CustomBridges: bad}, bad, true)); got != want {
		t.Errorf("the gate is\n%s\nwant\n%s", got, want)
	}
}

func TestMarkBlock(t *testing.T) {
	for f, want := range map[fwstate.Family]string{
		fwstate.V4: "*filter\n-A ufw-after-forward -m mark --mark 0x1000000/0x1000000 -j ACCEPT\nCOMMIT\n",
		fwstate.V6: "*filter\n-A ufw6-after-forward -m mark --mark 0x1000000/0x1000000 -j ACCEPT\nCOMMIT\n",
	} {
		if got := string(MarkBlock(f)); got != want {
			t.Errorf("%s: %q, want %q", f, got, want)
		}
	}
}
