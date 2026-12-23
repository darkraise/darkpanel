package dockerread

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
	"github.com/darkraise/darkpanel/internal/platform/netfilter"
)

// daemon answers from its fields.
type daemon struct {
	info       dockerapi.SystemInfo
	networks   []dockerapi.Network
	containers []dockerapi.ContainerJSON
}

func (d *daemon) Info(context.Context) (dockerapi.SystemInfo, error) { return d.info, nil }

func (d *daemon) ListNetworks(context.Context, dockerapi.Filters) ([]dockerapi.Network, error) {
	return d.networks, nil
}

func (d *daemon) ListContainers(context.Context, dockerapi.ListContainersOptions) ([]dockerapi.ContainerSummary, error) {
	var out []dockerapi.ContainerSummary
	for _, c := range d.containers {
		out = append(out, dockerapi.ContainerSummary{ID: c.ID})
	}
	return out, nil
}

func (d *daemon) InspectContainer(_ context.Context, id string) (dockerapi.ContainerJSON, error) {
	i := slices.IndexFunc(d.containers, func(c dockerapi.ContainerJSON) bool { return c.ID == id })
	return d.containers[i], nil
}

// container is a running container on one network with ports, "80/tcp" to its
// host address and port.
func container(name, network, addr string, ports map[string]string) dockerapi.ContainerJSON {
	c := dockerapi.ContainerJSON{ID: name, Name: "/" + name, State: dockerapi.ContainerState{Running: true}}
	c.NetworkSettings.Networks = map[string]*dockerapi.EndpointSettings{network: {IPAddress: netip.MustParseAddr(addr)}}
	c.NetworkSettings.Ports = map[string][]dockerapi.PortBinding{}
	for port, at := range ports {
		ip, host, _ := strings.Cut(at, ":")
		c.NetworkSettings.Ports[port] = []dockerapi.PortBinding{{HostIP: ip, HostPort: host}}
	}
	return c
}

func network(name, subnet string, internal bool) dockerapi.Network {
	return dockerapi.Network{ID: strings.Repeat(name[:1], 64), Name: name, Driver: "bridge", Internal: internal,
		IPAM: dockerapi.IPAM{Config: []dockerapi.IPAMConfig{{Subnet: netip.MustParsePrefix(subnet)}}}}
}

const (
	filterDocker = "*filter\n:FORWARD DROP [0:0]\n:DOCKER-USER - [0:0]\n:DOCKER-FORWARD - [0:0]\n-A FORWARD -j DOCKER-USER\n-A FORWARD -j DOCKER-FORWARD\nCOMMIT\n"
	filterPlain  = "*filter\n:FORWARD DROP [0:0]\nCOMMIT\n"
	rawEmpty     = "*raw\n:PREROUTING ACCEPT [0:0]\nCOMMIT\n"
	rawDrop      = "*raw\n:PREROUTING ACCEPT [0:0]\n-A PREROUTING -d 127.0.0.1/32 ! -i lo -p tcp -m tcp --dport 81 -j DROP\nCOMMIT\n"
)

// variants answers variant reads from save text: variant -> table -> text. A
// variant it holds nothing of reads as not loaded.
type variants struct {
	tables map[string]map[string]string
	err    error
	asked  []string
}

func (r *variants) read(_ context.Context, _ core.Env, f fwstate.Family, variant string, tables []string) (*netfilter.Ruleset, error) {
	r.asked = append(r.asked, variant+":"+strings.Join(tables, ","))
	if f != fwstate.V4 {
		return nil, fmt.Errorf("asked for family %s", f)
	}
	held, ok := r.tables[variant]
	if r.err != nil || !ok {
		return nil, r.err
	}
	if held[tables[0]] == "" {
		return &netfilter.Ruleset{}, nil
	}
	return netfilter.Parse(strings.NewReader(held[tables[0]]))
}

// TestProtectedIPTables: with Docker on iptables the raw table of the one variant
// that holds Docker's chains decides. An internal network has no rule there.
func TestProtectedIPTables(t *testing.T) {
	npm := []dockerapi.ContainerJSON{container("npm", "host", "192.0.2.1", map[string]string{"81/tcp": "127.0.0.1:81"})}
	boom := errors.New("the tool is gone")
	both := []string{"nft:filter", "legacy:filter"}
	for name, tt := range map[string]struct {
		tables     map[string]map[string]string
		containers []dockerapi.ContainerJSON
		err        error
		want       bool
		asked      []string
	}{
		"Docker's chains are in neither variant":      {map[string]map[string]string{"nft": {"filter": filterPlain}, "legacy": {"filter": filterPlain}}, nil, nil, false, both},
		"neither variant is loaded":                   {nil, nil, nil, false, both},
		"Docker's chains are in both variants":        {map[string]map[string]string{"nft": {"filter": filterDocker}, "legacy": {"filter": filterDocker}}, nil, nil, false, both},
		"an idle Docker has nothing to protect":       {map[string]map[string]string{"nft": {"filter": filterDocker, "raw": rawEmpty}}, nil, nil, true, append(both[:2:2], "nft:raw")},
		"the raw table is missing":                    {map[string]map[string]string{"nft": {"filter": filterDocker}}, nil, nil, false, append(both[:2:2], "nft:raw")},
		"a loopback port without its drop rule":       {map[string]map[string]string{"nft": {"filter": filterDocker, "raw": rawEmpty}}, npm, nil, false, append(both[:2:2], "nft:raw")},
		"a loopback port with its drop rule":          {map[string]map[string]string{"nft": {"filter": filterDocker, "raw": rawDrop}}, npm, nil, true, append(both[:2:2], "nft:raw")},
		"the legacy variant holds the chains":         {map[string]map[string]string{"legacy": {"filter": filterDocker, "raw": rawDrop}}, npm, nil, true, append(both[:2:2], "legacy:raw")},
		"a container on an internal network":          {map[string]map[string]string{"nft": {"filter": filterDocker, "raw": rawEmpty}}, []dockerapi.ContainerJSON{container("worker", "inside", "172.30.0.2", nil)}, nil, true, append(both[:2:2], "nft:raw")},
		"a container on another without its own rule": {map[string]map[string]string{"nft": {"filter": filterDocker, "raw": rawEmpty}}, []dockerapi.ContainerJSON{container("worker", "public", "172.31.0.2", nil)}, nil, false, append(both[:2:2], "nft:raw")},
		"the read fails":                              {map[string]map[string]string{"nft": {"filter": filterDocker}}, nil, boom, false, both[:1]},
	} {
		d := &daemon{networks: []dockerapi.Network{network("inside", "172.30.0.0/24", true), network("public", "172.31.0.0/24", false)}, containers: tt.containers}
		r := &variants{tables: tt.tables, err: tt.err}
		got, err := protected(t.Context(), core.Env{}, r.read, d, t.TempDir())
		if got != tt.want || !errors.Is(err, tt.err) || !slices.Equal(r.asked, tt.asked) {
			t.Errorf("%s: protected %v, %v after %q; want %v after %q", name, got, err, r.asked, tt.want, tt.asked)
		}
	}
}

// tables answers nft's listings of Docker's tables; one without text is not there.
type tables struct {
	core.Runner
	ip, ip6 string
}

func (x tables) Run(_ context.Context, cmd core.Cmd) (core.CmdResult, error) {
	text := map[string]string{"list table ip docker-bridges": x.ip, "list table ip6 docker-bridges": x.ip6}[strings.Join(cmd.Args, " ")]
	if cmd.Path != "/usr/sbin/nft" || text == "" {
		return core.CmdResult{ExitCode: 1, Stderr: []byte("Error: No such file or directory\n")}, nil
	}
	return core.CmdResult{Stdout: []byte(text)}, nil
}

// TestRawProtectionNFT: with Docker on nftables its own tables decide, in both
// families: each container's address on a network with NAT needs its rule, and so
// does each port on 127.0.0.1, unless Docker is told to write none.
func TestRawProtectionNFT(t *testing.T) {
	const direct = `comment "DROP DIRECT ACCESS"`
	without := func(text, part string) string {
		var out []string
		for _, line := range strings.Split(text, "\n") {
			if !strings.Contains(line, part) {
				out = append(out, line)
			}
		}
		return strings.Join(out, "\n")
	}
	for _, system := range []string{"debian-12", "debian-13", "ubuntu-22.04", "ubuntu-24.04", "ubuntu-26.04"} {
		dir := filepath.Join("../dockerfw/testdata/nftables", system)
		file := func(name string) string {
			data, err := os.ReadFile(filepath.Join(dir, name)) //nolint:gosec // G304: a recording under testdata
			if err != nil {
				t.Fatal(err)
			}
			return string(data)
		}
		d := &daemon{}
		for name, into := range map[string]any{"info.json": &d.info, "networks.json": &d.networks, "containers.json": &d.containers} {
			if err := json.Unmarshal([]byte(file(name)), into); err != nil {
				t.Fatalf("%s %s: %v", system, name, err)
			}
		}
		ip, ip6 := file("nft/ip-docker-bridges.txt"), file("nft/ip6-docker-bridges.txt")
		// The rule that names the bridge among the interfaces of a set.
		before, set, _ := strings.Cut(ip, "ip daddr 172.24.0.2 iifname != {")
		otherSet := before + "ip daddr 172.24.0.2 iifname != {" + strings.Replace(set, `"vtrusting"`, `"other"`, 1)
		for name, tt := range map[string]struct {
			ip, ip6, settings string
			want              bool
		}{
			"as recorded":                            {ip, ip6, "", true},
			"a container without its rule":           {without(ip, "ip daddr 172.17.0.2 iifname"), ip6, "", false},
			"one of IPv6":                            {ip, without(ip6, direct), "", false},
			"a port on 127.0.0.1":                    {without(ip, "DROP REMOTE LOOPBACK"), ip6, "", false},
			"the bridge is not in the set":           {otherSet, ip6, "", false},
			"a rule for another interface":           {strings.Replace(ip, `ip daddr 172.17.0.2 iifname != "docker0"`, `ip daddr 172.17.0.2 iifname != "eth0"`, 1), ip6, "", false},
			"a rule for one port only":               {strings.Replace(ip, `ip daddr 172.17.0.2 iifname != "docker0"`, `ip daddr 172.17.0.2 iifname != "docker0" tcp dport 80`, 1), ip6, "", false},
			"no table":                               {"", ip6, "", false},
			"no table of IPv6":                       {ip, "", "", false},
			"no table of IPv6, as told":              {ip, "", `{"ip6tables": false}`, true},
			"no rules for direct access":             {without(ip, direct), without(ip6, direct), "", false},
			"no rules for direct access, as told":    {without(ip, direct), without(ip6, direct), `{"allow-direct-routing": true}`, true},
			"direct access, and a port on 127.0.0.1": {without(without(ip, direct), "DROP REMOTE LOOPBACK"), ip6, `{"allow-direct-routing": true}`, false},
		} {
			root := t.TempDir()
			if tt.settings != "" {
				write(t, root, map[string]string{daemonJSON: tt.settings})
			}
			got, err := protected(t.Context(), core.Env{Exec: tables{ip: tt.ip, ip6: tt.ip6}}, nil, d, root)
			if err != nil || got != tt.want {
				t.Errorf("%s, %s: protected %v, %v; want %v", system, name, got, err, tt.want)
			}
		}
	}
}

// TestContainerFactSkipsPortZero: a binding without a host port has no rule to
// realize, so it is not a published port.
func TestContainerFactSkipsPortZero(t *testing.T) {
	c := container("web", "bridge", "172.17.0.2", nil)
	c.NetworkSettings.Ports["80/tcp"] = []dockerapi.PortBinding{{HostIP: "0.0.0.0", HostPort: "0"}, {HostIP: "0.0.0.0", HostPort: "8080"}}
	want := []dockerfw.Published{{HostAddr: netip.IPv4Unspecified(), HostPort: 8080, ContainerPort: 80, Proto: "tcp"}}
	if got := containerFact(c, nil).Ports; !reflect.DeepEqual(got, want) {
		t.Errorf("ports %+v, want %+v", got, want)
	}
}
