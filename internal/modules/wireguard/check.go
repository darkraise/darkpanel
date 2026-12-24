package wireguard

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
	"github.com/darkraise/darkpanel/internal/modules/tailscale/link"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
	"github.com/darkraise/darkpanel/internal/platform/subnets"
	"github.com/darkraise/darkpanel/internal/platform/wg"
)

// kernel says whether this host's kernel has WireGuard. It looks at files only:
// a question to the kernel would make it load the module, and a container shares
// its kernel with others.
func (h host) kernel() string {
	release := strings.TrimSpace(h.text("proc/sys/kernel/osrelease"))
	switch {
	case h.has("sys/module/wireguard"), strings.Contains(h.text("lib/modules/"+release+"/modules.dep"), "/wireguard.ko"):
		return mesh.KernelYes
	case h.has("run/systemd/container"):
		return mesh.KernelContainer
	}
	return mesh.KernelNo
}

// unsupported refuses a host by what its kernel is.
func unsupported(kernel string) error {
	switch kernel {
	case mesh.KernelYes:
		return nil
	case mesh.KernelContainer:
		return errcode.New(errcode.WireGuardUnsupported, `this container's machine has not loaded WireGuard: run "modprobe wireguard" there, `+
			"and add wireguard to a file in its /etc/modules-load.d")
	}
	return errcode.New(errcode.WireGuardUnsupported, "the kernel of this host has no WireGuard. After a kernel update restart the host first")
}

func notOurs(iface string) error {
	return errcode.New(errcode.WireGuardNameInUse, "this host has an interface "+iface+" that Darkpanel did not make")
}

func tooMany() error {
	return errcode.New(errcode.WireGuardLimitReached, fmt.Sprintf("a host is in at most %d networks", mesh.MaxHostNetworks))
}

// portTaken refuses a UDP port that something of this host has beside the
// interface own.
func (h host) portTaken(sockets []netstat.Socket, port uint16, own string) error {
	i := slices.IndexFunc(sockets, func(s netstat.Socket) bool { return s.Proto == netstat.ProtoUDP && s.Local.Port() == port })
	if i < 0 {
		return nil
	}
	by := ""
	if p := sockets[i].Processes; len(p) > 0 {
		by = " by " + p[0].Comm
	} else if names, err := h.list(); err == nil {
		// The socket of an interface belongs to the kernel, not to a process.
		for _, name := range names {
			if d, err := h.read(name); err == nil && d.Port == port && name != own {
				by = " by the WireGuard interface " + name
			}
		}
	}
	return errcode.New(errcode.WireGuardPortInUse, fmt.Sprintf("%d/udp is in use%s", port, by))
}

// surroundings are what the range of a network must leave alone.
type surroundings struct {
	taken []netip.Prefix // the networks this host uses
	kept  []kept
}

// kept is an address that this host has to go on reaching.
type kept struct {
	addr netip.Addr
	what string
}

// around reads the surroundings of a network. Its own interface, which is
// called own, is no part of them.
func (h host) around(ctx context.Context, env core.Env, own string, networks listed, sockets []netstat.Socket, guards []*core.GuardContext) (surroundings, error) {
	var s surroundings
	keep := func(what string, addrs ...netip.Addr) {
		for _, a := range addrs {
			s.kept = append(s.kept, kept{a.Unmap(), what})
		}
	}
	routes := func(f netstat.Family) ([]netstat.Route, error) {
		all, err := h.routes(f)
		return slices.DeleteFunc(all, func(r netstat.Route) bool { return r.OutIface == own }), err
	}
	interfaces := func() ([]netstat.Interface, error) {
		all, err := h.interfaces()
		return slices.DeleteFunc(all, func(i netstat.Interface) bool { return i.Name == own }), err
	}
	var err error
	if s.taken, err = subnets.Taken(ctx, networks, routes, interfaces); err != nil {
		return surroundings{}, err
	}
	all, err := routes(netstat.IPv4)
	if err != nil {
		return surroundings{}, fmt.Errorf("wireguard: read the routes: %w", err)
	}
	for _, r := range all {
		if r.Dst.Bits() == 0 && r.Gateway.IsValid() {
			keep("a gateway of this host", r.Gateway)
		}
	}
	// The first file has the servers that systemd-resolved asks, of which the
	// second then says nothing.
	for _, name := range []string{"run/systemd/resolve/resolv.conf", "etc/resolv.conf"} {
		keep("a DNS server of this host", nameservers(h.text(name))...)
	}
	live, named, _, err := h.controllerEnds(env, sockets)
	if err != nil {
		return surroundings{}, err
	}
	keep("the controller", slices.Concat(live, named)...)
	keep("the client of an SSH session", sshClients(sockets)...)
	pid, here, err := controllerHere(ctx, env)
	if err != nil || !here {
		return s, err
	}
	for _, g := range guards {
		keep("where an agent comes from", g.AgentPeers...)
		if g.Client != nil {
			keep("the address your browser comes from", g.Client.Addr)
		}
	}
	keep("where a client of the controller comes from", clients(sockets, func(p netstat.Process) bool { return pid != 0 && p.PID == pid })...)
	return s, nil
}

// fits refuses the range r where it touches the surroundings.
func (s surroundings) fits(r netip.Prefix) error {
	var widest netip.Prefix // a network says more than the route to one address of it
	for _, p := range s.taken {
		if p.Overlaps(r) && (!widest.IsValid() || p.Bits() < widest.Bits()) {
			widest = p.Masked()
		}
	}
	if widest.IsValid() {
		return errcode.New(errcode.WireGuardRangeInUse, fmt.Sprintf("%s overlaps %s, which this host already uses", r, widest))
	}
	for _, k := range s.kept {
		if r.Contains(k.addr) {
			return errcode.New(errcode.WireGuardRangeInUse, fmt.Sprintf("%s holds %s, %s", r, k.addr, k.what))
		}
	}
	return nil
}

// nameservers are the DNS servers of a resolv.conf.
func nameservers(conf string) []netip.Addr {
	var out []netip.Addr
	for line := range strings.Lines(conf) {
		if f := strings.Fields(line); len(f) > 1 && f[0] == "nameserver" {
			if a, err := netip.ParseAddr(f[1]); err == nil {
				out = append(out, a.WithZone("").Unmap())
			}
		}
	}
	return out
}

// dockerBridge are the names Docker gives a bridge that nobody named.
var dockerBridge = lazyregexp.New(`^(docker0|docker_gwbridge|br-[0-9a-f]{12})$`)

// places are the addresses at which another host may reach this one, and the
// families that it has a default route for. The addresses of tunnels and of
// Docker's bridges lead nobody here, and a temporary one of IPv6 is gone
// tomorrow.
func (h host) places(wireguards []string, networks listed) ([]mesh.HostAddress, []string, error) {
	interfaces, err := h.interfaces()
	if err != nil {
		return nil, nil, fmt.Errorf("wireguard: read the interfaces: %w", err)
	}
	mtu := map[string]int{}
	for _, i := range interfaces {
		named := slices.ContainsFunc(networks, func(n dockerapi.Network) bool { return n.Options["com.docker.network.bridge.name"] == i.Name })
		if i.Up && !i.Loopback && i.Name != link.Interface && !slices.Contains(wireguards, i.Name) && !named && !dockerBridge.MatchString(i.Name) {
			mtu[i.Name] = i.MTU
		}
	}
	type exit struct {
		v4    bool
		iface string
	}
	defaults, families := map[exit]bool{}, []string{}
	for _, f := range []struct {
		family netstat.Family
		name   string
	}{{netstat.IPv4, "ipv4"}, {netstat.IPv6, "ipv6"}} {
		routes, err := h.routes(f.family)
		if err != nil {
			return nil, nil, fmt.Errorf("wireguard: read the routes: %w", err)
		}
		for _, r := range routes {
			if r.Dst.Bits() != 0 || r.Type != "unicast" {
				continue
			}
			defaults[exit{f.family == netstat.IPv4, r.OutIface}] = true
			if !slices.Contains(families, f.name) {
				families = append(families, f.name)
			}
		}
	}
	all, err := h.addresses()
	if err != nil {
		return nil, nil, fmt.Errorf("wireguard: read the addresses: %w", err)
	}
	places := []mesh.HostAddress{}
	for _, a := range all {
		m, ok := mtu[a.Iface]
		if !ok || a.Temporary || a.Deprecated || a.Tentative || a.Prefix.Addr().IsLinkLocalUnicast() {
			continue
		}
		places = append(places, mesh.HostAddress{Interface: a.Iface, Address: a.Prefix, MTU: m, Default: defaults[exit{a.Prefix.Addr().Is4(), a.Iface}]})
	}
	return places, families, nil
}

// mostPorts is how many ports in use a check names.
const mostPorts = 64

type hostCheck struct{ h host }

// Read says what this host is to others and whether it can join a network. A
// network of that name that it holds already does not count against itself: the
// controller sees by its id whether it is the same one.
func (c hostCheck) Read(ctx context.Context, env core.Env, in mesh.HostCheckInput) (mesh.HostCheck, error) {
	h, fail := c.h, func(err error) (mesh.HostCheck, error) { return mesh.HostCheck{}, err }
	records, err := h.records(env)
	if err != nil {
		return fail(err)
	}
	wireguards, err := h.list()
	if err != nil {
		return fail(err)
	}
	sockets, err := h.sockets()
	if err != nil {
		return fail(fmt.Errorf("wireguard: read the sockets: %w", err))
	}
	iface, own, ownPort, taken := mesh.Interface(in.Name), "", uint16(0), false
	if in.Name != "" {
		d, err := h.read(iface)
		taken = err == nil || errors.Is(err, wg.ErrForeign)
		if !taken && !errors.Is(err, wg.ErrNotFound) {
			return fail(err)
		}
		if slices.ContainsFunc(records, func(r record) bool { return r.Name == in.Name }) {
			own, ownPort = iface, d.Port
		}
	}

	out := mesh.HostCheck{Kernel: h.kernel(), UDPPorts: []uint16{}, Problems: []mesh.Problem{}, Networks: []mesh.HeldNetwork{}}
	var networks listed
	out.Docker, networks = h.dockerNetworks(ctx, env)
	if out.Addresses, out.Families, err = h.places(wireguards, networks); err != nil {
		return fail(err)
	}
	out.Firewall, _ = h.firewall(env, nil)
	around, err := h.around(ctx, env, own, networks, sockets, nil)
	if err != nil {
		return fail(err)
	}
	out.Taken = around.list()

	first := in.Port
	if first == 0 {
		first = mesh.DefaultPort
	}
	for _, s := range sockets {
		if p := s.Local.Port(); s.Proto == netstat.ProtoUDP && p >= first && p != ownPort {
			out.UDPPorts = append(out.UDPPorts, p)
		}
	}
	slices.Sort(out.UDPPorts)
	out.UDPPorts = slices.Compact(out.UDPPorts)
	out.UDPPorts = out.UDPPorts[:min(len(out.UDPPorts), mostPorts)]

	problems := []error{unsupported(out.Kernel)}
	if in.Range.IsValid() {
		problems = append(problems, around.fits(in.Range.Masked()))
	}
	if taken && own == "" {
		problems = append(problems, notOurs(iface))
	}
	if own == "" && len(records) >= mesh.MaxHostNetworks {
		problems = append(problems, tooMany())
	}
	if in.Port != 0 && in.Port != ownPort {
		// It keeps nobody out, since the network has another port here then, but
		// the plan names who has this one.
		problems = append(problems, h.portTaken(sockets, in.Port, own))
	}
	for _, err := range problems {
		if err != nil {
			e := errcode.From(err)
			out.Problems = append(out.Problems, mesh.Problem{Code: string(e.Code), Detail: e.Detail})
		}
	}
	ssh := sshClients(sockets)
	for _, r := range records {
		held := mesh.HeldNetwork{Network: r.Network, Name: r.Name}
		for _, a := range ssh {
			if r.Address.Contains(a) {
				held.SSHSessions++
			}
		}
		out.Networks = append(out.Networks, held)
	}
	return out, nil
}

// list names what a range must leave alone, each once: the networks, and the
// addresses that lie in none of them.
func (s surroundings) list() []netip.Prefix {
	all := slices.Clone(s.taken)
	for _, k := range s.kept {
		if k.addr.Is4() && !k.addr.IsLoopback() {
			all = append(all, netip.PrefixFrom(k.addr, 32))
		}
	}
	for i, p := range all {
		all[i] = p.Masked()
	}
	slices.SortFunc(all, netip.Prefix.Compare)
	out := []netip.Prefix{}
	for _, p := range all {
		// Of two that overlap the wider one comes first.
		if n := len(out); n == 0 || !out[n-1].Overlaps(p) {
			out = append(out, p)
		}
	}
	return out
}
