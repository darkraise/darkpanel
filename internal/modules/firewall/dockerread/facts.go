package dockerread

import (
	"cmp"
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/modules/firewall/loaded"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
	"github.com/darkraise/darkpanel/internal/platform/netfilter"
)

const (
	bridgeOption = "com.docker.network.bridge.name"
	gatewayV4    = "com.docker.network.bridge.gateway_mode_ipv4"
	gatewayV6    = "com.docker.network.bridge.gateway_mode_ipv6"
	projectLabel = "com.docker.compose.project"
	serviceLabel = "com.docker.compose.service"
)

// API is the part of the Engine API client that this package uses.
type API interface {
	Info(ctx context.Context) (dockerapi.SystemInfo, error)
	ListContainers(ctx context.Context, o dockerapi.ListContainersOptions) ([]dockerapi.ContainerSummary, error)
	InspectContainer(ctx context.Context, id string) (dockerapi.ContainerJSON, error)
	ListNetworks(ctx context.Context, f dockerapi.Filters) ([]dockerapi.Network, error)
}

// VariantReader reads tables of one family as one iptables variant holds them,
// as loaded.Reader.ReadVariant does.
type VariantReader func(ctx context.Context, env core.Env, f fwstate.Family, variant string, tables []string) (*netfilter.Ruleset, error)

// Driver is the firewall backend that the daemon reports. One that reports none
// has iptables alone.
func Driver(info dockerapi.SystemInfo) string {
	if b := info.FirewallBackend; b != nil && b.Driver != "" {
		return b.Driver
	}
	return string(dockerfw.BackendIPTables)
}

// OnNFTables reports whether a driver keeps Docker's rules in nftables.
func OnNFTables(driver string) bool {
	return strings.HasPrefix(driver, string(dockerfw.BackendNFTables))
}

// Facts reads the daemon's networks and running containers, each sorted by name.
// internal names the networks that Docker reports as internal.
func Facts(ctx context.Context, api API) (facts dockerfw.Facts, internal map[string]bool, err error) {
	nets, err := api.ListNetworks(ctx, nil)
	if err != nil {
		return dockerfw.Facts{}, nil, err
	}
	internal = map[string]bool{}
	bridges := map[string]dockerfw.Network{}
	for _, n := range nets {
		fn := networkFact(n)
		facts.Networks = append(facts.Networks, fn)
		if fn.Driver == "bridge" {
			bridges[fn.Name] = fn
		}
		if n.Internal {
			internal[n.Name] = true
		}
	}
	slices.SortFunc(facts.Networks, func(a, b dockerfw.Network) int { return strings.Compare(a.Name, b.Name) })

	list, err := api.ListContainers(ctx, dockerapi.ListContainersOptions{Filters: dockerapi.Filters{"status": {"running"}}})
	if err != nil {
		return dockerfw.Facts{}, nil, err
	}
	for _, s := range list {
		c, err := api.InspectContainer(ctx, s.ID)
		if dockerapi.IsNotFound(err) {
			continue // it ended after the list was made
		}
		if err != nil {
			return dockerfw.Facts{}, nil, err
		}
		if !c.State.Running {
			continue
		}
		facts.Containers = append(facts.Containers, containerFact(c, bridges))
	}
	slices.SortFunc(facts.Containers, func(a, b dockerfw.Container) int { return strings.Compare(a.Name, b.Name) })
	return facts, internal, nil
}

func networkFact(n dockerapi.Network) dockerfw.Network {
	fn := dockerfw.Network{ID: n.ID, Name: n.Name, Driver: n.Driver, IPv6: n.EnableIPv6,
		GatewayModeV4: n.Options[gatewayV4], GatewayModeV6: n.Options[gatewayV6]}
	for _, c := range n.IPAM.Config {
		if c.Subnet.IsValid() {
			fn.Subnets = append(fn.Subnets, c.Subnet.Masked())
		}
	}
	if n.Driver == "bridge" {
		fn.Bridge = n.Options[bridgeOption]
		if fn.Bridge == "" {
			fn.Bridge = dockerfw.Bridge(fn)
		}
	}
	return fn
}

func containerFact(c dockerapi.ContainerJSON, bridges map[string]dockerfw.Network) dockerfw.Container {
	fc := dockerfw.Container{ID: c.ID, Name: strings.TrimPrefix(c.Name, "/"),
		Project: c.Config.Labels[projectLabel], Service: c.Config.Labels[serviceLabel]}
	for key, bindings := range c.NetworkSettings.Ports {
		port, proto, ok := strings.Cut(key, "/")
		cport, err := strconv.ParseUint(port, 10, 16)
		if !ok || err != nil || (proto != "tcp" && proto != "udp") {
			continue
		}
		for _, b := range bindings {
			// Port 0 is no port a client can reach, so it realizes no rule.
			hport, err := strconv.ParseUint(b.HostPort, 10, 16)
			if err != nil || hport == 0 {
				continue
			}
			addr := netip.IPv4Unspecified()
			if b.HostIP != "" {
				a, err := netip.ParseAddr(b.HostIP)
				if err != nil {
					continue
				}
				addr = a.Unmap()
			}
			fc.Ports = append(fc.Ports, dockerfw.Published{HostAddr: addr, HostPort: uint16(hport), ContainerPort: uint16(cport), Proto: proto})
		}
	}
	slices.SortFunc(fc.Ports, func(a, b dockerfw.Published) int {
		return cmp.Or(cmp.Compare(a.ContainerPort, b.ContainerPort), strings.Compare(a.Proto, b.Proto),
			cmp.Compare(a.HostPort, b.HostPort), a.HostAddr.Compare(b.HostAddr))
	})
	for name, e := range c.NetworkSettings.Networks {
		n, ok := bridges[name]
		if e == nil || !ok {
			continue
		}
		ep := dockerfw.Endpoint{Network: name, Bridge: n.Bridge, Addr4: e.IPAddress.Unmap()}
		if !e.GlobalIPv6Address.Is4In6() {
			ep.Addr6 = e.GlobalIPv6Address
		}
		fc.Endpoints = append(fc.Endpoints, ep)
	}
	slices.SortFunc(fc.Endpoints, func(a, b dockerfw.Endpoint) int { return strings.Compare(a.Network, b.Network) })
	return fc
}

// IPTables finds the iptables variant that holds Docker's chains, "nft",
// "legacy", "both", or "" for none. When it is one, protected says whether its
// raw table protects the containers of facts, of which internal names the
// networks without such a rule.
func IPTables(ctx context.Context, env core.Env, read VariantReader, facts dockerfw.Facts, internal map[string]bool) (variant string, protected bool, err error) {
	var holding []string
	for _, v := range []string{"nft", "legacy"} {
		rs, err := read(ctx, env, fwstate.V4, v, []string{"filter"})
		if err != nil {
			return "", false, fmt.Errorf("firewall: read the %s filter table: %w", v, err)
		}
		if rs != nil && dockerfw.DockerChains(rs.Table("filter")) {
			holding = append(holding, v)
		}
	}
	switch len(holding) {
	case 0:
		return "", false, nil
	case 2:
		return "both", false, nil
	}
	rs, err := read(ctx, env, fwstate.V4, holding[0], []string{"raw"})
	if err != nil {
		return "", false, fmt.Errorf("firewall: read the %s raw table: %w", holding[0], err)
	}
	return holding[0], rs != nil && dockerfw.RawProtected(rs.Table("raw"), withoutInternal(facts, internal)), nil
}

// NFTables names what Docker's tables in nftables lack for the containers and
// networks of facts: tables and chains, and the chains without one of the rules
// that protect containers. protected is true when all of these rules are there.
// start is what Docker was told.
func NFTables(nft *fwstate.DockerNFT, facts dockerfw.Facts, internal map[string]bool, start Start) (missing []string, protected bool) {
	missing = dockerfw.MissingNFT(nft, facts, start.NoIP6Tables)
	raw, protected := dockerfw.RawMissingNFT(nft, withoutInternal(facts, internal), start.AllowDirectRouting, start.NoIP6Tables)
	for _, chain := range raw {
		if !slices.Contains(missing, chain) {
			missing = append(missing, chain)
		}
	}
	return missing, protected
}

// Protected reports whether Docker's rules that protect containers and ports on
// 127.0.0.1 from other hosts are loaded, whichever backend it uses.
func Protected(ctx context.Context, env core.Env, read VariantReader, api API) (bool, error) {
	return protected(ctx, env, read, api, "/")
}

func protected(ctx context.Context, env core.Env, read VariantReader, api API, root string) (bool, error) {
	info, err := api.Info(ctx)
	if err != nil {
		return false, fmt.Errorf("firewall: docker: %w", err)
	}
	facts, internal, err := Facts(ctx, api)
	if err != nil {
		return false, fmt.Errorf("firewall: docker: %w", err)
	}
	if !OnNFTables(Driver(info)) {
		_, ok, err := IPTables(ctx, env, read, facts, internal)
		return ok, err
	}
	nft, err := loaded.DockerTables(ctx, env.Exec)
	if err != nil {
		return false, fmt.Errorf("firewall: read Docker's nftables tables: %w", err)
	}
	// What it could not read of the settings leaves Docker's defaults, with
	// which every rule is expected.
	start, _ := NextStart(root, DaemonPID(root))
	_, ok := NFTables(nft, facts, internal, start)
	return ok, nil
}

// withoutInternal copies facts without the endpoints on internal networks:
// Docker's bridge driver loads no raw drop rule for them. The copy shares no
// slice with facts.
func withoutInternal(facts dockerfw.Facts, internal map[string]bool) dockerfw.Facts {
	out := dockerfw.Facts{Networks: facts.Networks, Containers: make([]dockerfw.Container, len(facts.Containers))}
	for i, c := range facts.Containers {
		c.Endpoints = slices.DeleteFunc(slices.Clone(c.Endpoints), func(e dockerfw.Endpoint) bool { return internal[e.Network] })
		out.Containers[i] = c
	}
	return out
}
