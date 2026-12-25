package firewall

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerread"
	"github.com/darkraise/darkpanel/internal/modules/firewall/exposure"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/modules/firewall/model"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
	"github.com/darkraise/darkpanel/internal/platform/netfilter"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
	"github.com/darkraise/darkpanel/internal/platform/wg"
)

// ExposureView is the output of resource firewall.exposure (v1, spec 2.7):
// one row per listening socket or published port, each with the verdict of
// the loaded rules for every source class, and the notes that qualify them.
type ExposureView struct {
	Rows              []ExposureRow      `json:"rows"`
	Notes             []string           `json:"notes,omitempty"` // out of sync, unsupported, Docker unavailable
	Defaults          []exposure.Default `json:"defaults" jsonschema_description:"What happens to a stranger's packet that no rule names, for each family."`
	UFW               string             `json:"ufw" jsonschema_description:"missing, off, not loaded (turned on, but its chains are not in the kernel) or on."`
	Unsupported       []string           `json:"unsupported,omitempty" jsonschema_description:"Why the rules of this host cannot be judged; rows is empty then."`
	DockerUnavailable string             `json:"dockerUnavailable,omitempty" jsonschema_description:"Why Docker did not answer; its published ports are missing from rows then."`
}

// ExposureRow is one port a source can try to reach: a listening socket, a
// published container port, or both when docker-proxy holds the socket.
type ExposureRow struct {
	Proto     string             `json:"proto"`
	Addr      string             `json:"addr"`
	Port      uint16             `json:"port"`
	Family    string             `json:"family"`
	Process   string             `json:"process,omitempty"`
	Container *ExposureContainer `json:"container,omitempty" jsonschema:"nullable"`
	Classes   []exposure.Verdict `json:"classes"`
}

// ExposureContainer is the published port of a container that a row stands
// for.
type ExposureContainer struct {
	Name          string           `json:"name"`
	Binding       dockerfw.Binding `json:"binding"`
	ContainerPort uint16           `json:"containerPort"`
	Proxied       bool             `json:"proxied"`
}

// exposureInput is everything an exposure is computed from.
type exposureInput struct {
	cfg     fwstate.Config
	cur     fwstate.Loaded
	st      dockerState
	sockets []netstat.Socket
	ifaces  []netstat.Interface
	// wireguards are the WireGuard interfaces whose peers could be read; any
	// other interface is taken to receive packets from every address.
	wireguards []wg.Device
	routes     []netstat.Route // of both families
	routeGet   func(netstat.RouteQuery) (netstat.Route, error)
	shieldsUp  bool
}

// What ExposureView.UFW says.
const (
	ufwMissing   = "missing"
	ufwOff       = "off"
	ufwNotLoaded = "not loaded"
	ufwOn        = "on"
)

// ufwWord says whether UFW filters, on a host that has it. A filter table of
// which iptables prints no chain, because nft put a rule into it that iptables
// does not know, may hold UFW's.
func ufwWord(cfg fwstate.Config, cur fwstate.Loaded) string {
	filter := cur.V4.Table("filter")
	unprinted := filter != nil && filter.Chains == nil
	switch {
	case !cfg.Enabled:
		return ufwOff
	case !ufwRunning(cur) && !unprinted:
		return ufwNotLoaded
	}
	return ufwOn
}

// exposureResource is resource firewall.exposure.
func (f fw) exposureResource() core.ResourceDef {
	return core.DefineResource(ID+".exposure", readLocked(f, f.exposureView))
}

// exposureView reads resource firewall.exposure.
func (f fw) exposureView(ctx context.Context, env core.Env) (ExposureView, error) {
	cfg, err := f.d.readConfig(f.d.root)
	var cur fwstate.Loaded
	if err == nil {
		cur, err = f.d.readLoaded(ctx, env)
	}
	if err != nil || !ufwRunning(cur) {
		err = f.orGone(ctx, env, err)
	}
	if err != nil {
		return ExposureView{}, fmt.Errorf("firewall: exposure: %w", err)
	}
	docker, err := readDockerConfig(ctx, env.DB)
	if err != nil {
		return ExposureView{}, fmt.Errorf("firewall: exposure: %w", err)
	}
	return f.exposureOf(ctx, env, exposureInput{cfg: cfg, cur: cur, st: dockerState{cfg: docker}}, ufwWord(cfg, cur))
}

// exposureDaemon is how long Docker and how long Tailscale has to answer, so
// that one that hangs takes nothing else along.
const exposureDaemon = 8 * time.Second

// exposureOf is the exposure of the host with the configuration, the loaded
// rules and the Docker settings of in. A host that is an unsupported
// configuration has no rows, since no verdict can be trusted; every other
// shortcoming of the inputs is a note beside the rows.
func (f fw) exposureOf(ctx context.Context, env core.Env, in exposureInput, ufw string) (ExposureView, error) {
	unread, err := f.exposureNet(&in)
	if err != nil {
		return ExposureView{}, fmt.Errorf("firewall: exposure: %w", err)
	}
	view := ExposureView{Rows: []ExposureRow{}, UFW: ufw}
	if reasons := hostUnsupported(in.cfg, in.cur); len(reasons) > 0 {
		view.Unsupported = reasons
		view.Notes = []string{"the host is an unsupported configuration, so no verdict is computed: " + strings.Join(reasons, "; ")}
		view.Defaults = exposureDefaults(in, true)
		return view, nil
	}
	in.st = f.exposureDocker(ctx, env, in.st.cfg)
	if in.sockets, err = f.d.sockets(); err != nil {
		return ExposureView{}, fmt.Errorf("firewall: exposure: read the sockets: %w", err)
	}

	tailscale, cancel := context.WithTimeout(ctx, exposureDaemon)
	defer cancel()
	on, known, err := f.d.shieldsUp(tailscale)
	if err != nil {
		on, known = false, false
		view.Notes = append(view.Notes, "tailscaled's shields-up state could not be read, so the tailnet class assumes it is off: "+err.Error())
	}
	in.shieldsUp = on && known
	if unread != nil {
		view.Notes = append(view.Notes, "the peers of a WireGuard interface could not be read, so any address is taken to come in on it: "+unread.Error())
	}
	if ufw != ufwMissing {
		view.Notes = append(view.Notes, f.exposureSyncNotes(in.cfg, in.cur)...)
	}
	if !in.st.available {
		view.DockerUnavailable = in.st.reason
		view.Notes = append(view.Notes, "Docker is unavailable ("+in.st.reason+"): published ports are not listed")
	}
	unknown, unlisted := in.cur.NFT.Unread()
	if len(unknown) > 0 {
		view.Notes = append(view.Notes, "Darkpanel does not know parts of Docker's nftables tables, so what they may decide is unknown: "+strings.Join(unknown, ", "))
	}
	if len(unlisted) > 0 {
		view.Notes = append(view.Notes, "Docker's nftables tables could not be read, so what they may decide is unknown: "+strings.Join(unlisted, ", "))
	}
	if dockerOnNFT(in.cur) && ufwAlone(in.cur) {
		in.st.seen.open = openings(in)
	}
	if in.st.cfg.Enabled && in.st.available {
		rows, err := listContainerRules(ctx, env.DB)
		if err != nil {
			return ExposureView{}, fmt.Errorf("firewall: exposure: %w", err)
		}
		in.st.realized = dockerfw.Realize(rows, in.st.facts, in.st.cfg.Settings)
	}
	view.Notes = append(view.Notes, exposureManualNotes(in.cfg, in.cur, in.st)...)

	view.Rows, view.Defaults = exposureRows(in), exposureDefaults(in, false)
	return view, nil
}

// exposureNet reads the host's interfaces and routes into in. unread says why
// the peers of a WireGuard interface could not be read.
func (f fw) exposureNet(in *exposureInput) (unread, err error) {
	if in.ifaces, err = f.d.interfaces(); err != nil {
		return nil, fmt.Errorf("read the interfaces: %w", err)
	}
	in.wireguards, unread = f.d.wireguards()
	for _, family := range []netstat.Family{netstat.IPv4, netstat.IPv6} {
		routes, err := f.d.routes(family)
		if err != nil {
			return nil, fmt.Errorf("read the routes: %w", err)
		}
		in.routes = append(in.routes, routes...)
	}
	in.routeGet = f.d.routeGet
	return unread, nil
}

// exposureDocker is Docker's containers and networks beside the settings of
// cfg. A daemon that does not answer costs its published ports alone, and so
// does one that is stopped, which is left alone.
func (f fw) exposureDocker(ctx context.Context, env core.Env, cfg dockerConfig) dockerState {
	st := dockerState{cfg: cfg}
	ctx, cancel := context.WithTimeout(ctx, exposureDaemon)
	defer cancel()
	var facts dockerfw.Facts
	err := MayAskDocker(ctx, env.Units)
	if err == nil {
		facts, _, err = dockerread.Facts(ctx, f.d.docker)
	}
	switch {
	case errors.Is(err, dockerapi.ErrUnavailable):
		st.reason = dfUnreachable
	case errors.Is(err, context.DeadlineExceeded):
		st.reason = errDockerHangs.Error()
	case errors.Is(err, ErrDockerStopped):
		st.reason = err.Error()
	case err != nil:
		// Everybody who reads the host reads the reason, and Docker can quote
		// anything in an answer.
		env.Log.Warn("firewall: cannot read Docker's containers and networks", "error", err)
		st.reason = dfUnlisted
	default:
		st.available, st.facts = true, facts
	}
	return st
}

// exposureSyncNotes says where the loaded rules are not those of UFW's
// configuration.
func (f fw) exposureSyncNotes(cfg fwstate.Config, cur fwstate.Loaded) []string {
	diffs, err := f.outOfSync(cfg, cur)
	switch {
	case err != nil:
		return []string{"the comparison with UFW's configuration failed: " + err.Error()}
	case len(diffs) == 0:
		return nil
	}
	names := make([]string, len(diffs))
	for i, d := range diffs {
		names[i] = string(d.Family) + " " + d.Table + "/" + d.Chain
	}
	return []string{"out of sync with UFW's configuration (" + strings.Join(names, ", ") + "): verdicts describe the loaded state"}
}

// exposureDefaults is what happens to a packet that no rule names, for IPv4
// and IPv6. While some of the host's rules cannot be read, a refusal is
// certain, since a packet has to pass every base chain of a hook, and so is a
// missing address; everything else is unknown.
func exposureDefaults(in exposureInput, unread bool) []exposure.Default {
	inputs, _ := exposureInputs(in)
	out := make([]exposure.Default, len(inputs))
	for i, nft := range [2]string{"ip", "ip6"} {
		d := exposure.Defaults(inputs[i])
		if unread {
			d.In = exposureCertain(d.In, exposureDrops(in.cur.Refuses, nft+" input", inputs[i].Ifaces))
			d.Forward = exposureCertain(d.Forward, exposureDrops(in.cur.Refuses, nft+" forward", inputs[i].Ifaces))
		}
		out[i] = d
	}
	return out
}

// exposureDrops reports whether one of refuses drops at hook what no rule
// names, whichever of the interfaces a stranger comes in by.
func exposureDrops(refuses []fwstate.Refusal, hook string, ifaces []exposure.Iface) bool {
	outside := exposure.Outside(ifaces)
	return slices.ContainsFunc(refuses, func(r fwstate.Refusal) bool {
		return r.Hook == hook && !slices.ContainsFunc(outside, func(i exposure.Iface) bool {
			return slices.ContainsFunc(r.Trusts, func(name string) bool {
				prefix, wild := strings.CutSuffix(name, "*")
				return name == i.Name || wild && strings.HasPrefix(i.Name, prefix)
			})
		})
	})
}

// exposureCertain is what still holds of word beside rules nobody has read;
// drops says that they refuse by default.
func exposureCertain(word string, drops bool) string {
	switch {
	case word == exposure.StrangerUnreachable:
		return word
	case word == exposure.StrangerRefused || drops:
		return exposure.StrangerRefused
	}
	return exposure.StrangerUnknown
}

// xvRowKey identifies a row: the family is that of the address.
type xvRowKey struct {
	proto string
	addr  netip.Addr
	port  uint16
}

// xvDockerProxy is the process Docker starts to serve a published port that
// the container has no address for.
const xvDockerProxy = "docker-proxy"

// exposureRows builds the rows of in in port order: the published ports of
// the containers and the listening sockets, merged by (protocol, address,
// port, family), each with the evaluator's verdicts.
func exposureRows(in exposureInput) []ExposureRow {
	rows := map[xvRowKey]*ExposureRow{}
	row := func(k xvRowKey) *ExposureRow {
		r, ok := rows[k]
		if !ok {
			family := fwstate.V6
			if k.addr.Is4() {
				family = fwstate.V4
			}
			r = &ExposureRow{Proto: k.proto, Addr: k.addr.String(), Port: k.port, Family: string(family)}
			rows[k] = r
		}
		return r
	}

	published := map[xvRowKey]bool{}
	for _, c := range in.st.facts.Containers {
		for _, p := range c.Ports {
			if (p.Proto != "tcp" && p.Proto != "udp") || !p.HostAddr.IsValid() {
				continue
			}
			addr := p.HostAddr.Unmap()
			k := xvRowKey{p.Proto, addr, p.HostPort}
			r := row(k)
			published[k] = true
			if r.Container != nil {
				continue
			}
			binding := dockerfw.Binding{Selector: strings.TrimPrefix(c.Name, "/"), HostPort: p.HostPort, Proto: p.Proto}
			if !addr.IsUnspecified() {
				binding.HostAddr = addr
			}
			r.Container = &ExposureContainer{
				Name: binding.Selector, Binding: binding, ContainerPort: p.ContainerPort,
				Proxied: !xvHasAddress(c, addr.Is4()),
			}
		}
	}

	procs := map[xvRowKey][]string{}
	for _, s := range in.sockets {
		if !s.Listening() || s.Local.Port() == 0 {
			continue
		}
		addr := s.Local.Addr().Unmap()
		keys := []xvRowKey{{string(s.Proto), addr, s.Local.Port()}}
		if addr == netip.IPv6Unspecified() {
			// A socket bound to [::] also accepts IPv4 unless it sets IPV6_V6ONLY.
			keys = append(keys, xvRowKey{string(s.Proto), netip.IPv4Unspecified(), s.Local.Port()})
		}
		for _, k := range keys {
			row(k)
			for _, p := range s.Processes {
				if (p.Comm == xvDockerProxy && published[k]) || slices.Contains(procs[k], p.Comm) {
					continue
				}
				procs[k] = append(procs[k], p.Comm)
			}
		}
	}

	inputs, rules := exposureInputs(in)
	out := make([]ExposureRow, 0, len(rows))
	for k, r := range rows {
		r.Process = strings.Join(procs[k], ", ")
		f := 1
		if k.addr.Is4() {
			f = 0
		}
		r.Classes = exposure.Evaluate(inputs[f], exposure.Target{Proto: k.proto, Addr: k.addr, Port: k.port})
		if r.Classes == nil {
			r.Classes = []exposure.Verdict{}
		}
		if r.Container != nil && r.Container.Proxied && xvContainerRule(rules[f], k) {
			for i := range r.Classes {
				if r.Classes[i].Origin == exposure.OriginUFW {
					r.Classes[i].Origin = exposure.OriginDarkpanel
				}
			}
		}
		out = append(out, *r)
	}
	slices.SortFunc(out, func(a, b ExposureRow) int {
		return cmp.Or(cmp.Compare(a.Port, b.Port), strings.Compare(a.Proto+" "+a.Family+" "+a.Addr, b.Proto+" "+b.Family+" "+b.Addr))
	})
	return out
}

// exposureInputs are the inputs of the evaluation for IPv4 and IPv6, and the
// configured UFW rules of each.
func exposureInputs(in exposureInput) (inputs [2]exposure.Input, rules [2][]model.Rule) {
	route := exposureRoute(in.routeGet, in.ifaces, in.st.facts.Networks, in.cur.Sysctl)
	ifaces := xvEvalIfaces(in.ifaces, in.st.facts.Networks)
	for i := range ifaces {
		for _, d := range in.wireguards {
			if d.Name == ifaces[i].Name {
				// Not nil, which would mean any address, when nothing can come in.
				ifaces[i].Sources = append([]netip.Prefix{}, d.Sources()...)
			}
		}
	}
	rules = [2][]model.Rule{model.Merge(in.cfg.Rules4, nil), model.Merge(nil, in.cfg.Rules6)}
	for i, family := range [2]fwstate.Family{fwstate.V4, fwstate.V6} {
		rs := in.cur.Evaluated(family, true)
		inputs[i] = exposure.Input{
			Rules: rs, Family: family, Route: route, Ifaces: xvWithDefaults(ifaces, in.routes, family),
			Private: in.st.cfg.Settings.PrivateSources, ShieldsUp: in.shieldsUp, Describe: exposureDescribe(rs, rules[i]),
		}
	}
	return inputs, rules
}

// xvContainerRule reports whether rules hold the one that opens the port k,
// which docker-proxy serves, to everybody for the container behind it.
func xvContainerRule(rules []model.Rule, k xvRowKey) bool {
	return slices.ContainsFunc(rules, func(r model.Rule) bool {
		return r.Origin == model.OriginDarkpanel && strings.HasPrefix(r.Comment, dockerfw.LabelPrefix) && r.Direction == model.DirIn &&
			r.Action == model.ActionAllow && r.From == model.Any && string(r.Proto) == k.proto && r.ToPort == strconv.Itoa(int(k.port))
	})
}

// xvHasAddress reports whether any endpoint of c has an address of the
// family; a published port without one is served by docker-proxy.
func xvHasAddress(c dockerfw.Container, v4 bool) bool {
	return slices.ContainsFunc(c.Endpoints, func(e dockerfw.Endpoint) bool {
		if v4 {
			return e.Addr4.IsValid()
		}
		return e.Addr6.IsValid()
	})
}

// xvEvalIfaces are the interfaces as the evaluator sees them. Link-local
// addresses stand apart: no source beyond the link can reach them.
func xvEvalIfaces(ifaces []netstat.Interface, nets []dockerfw.Network) []exposure.Iface {
	bridges := map[string]bool{}
	for _, n := range nets {
		if n.Bridge != "" {
			bridges[n.Bridge] = true
		}
	}
	out := make([]exposure.Iface, 0, len(ifaces))
	for _, i := range ifaces {
		e := exposure.Iface{Name: i.Name, Up: i.Up, Loopback: i.Loopback, Tailnet: i.Name == "tailscale0", Bridge: bridges[i.Name], BridgePort: i.BridgePort}
		for _, p := range i.Addrs {
			if a := p.Addr().Unmap(); a.IsLinkLocalUnicast() {
				e.LinkLocal = append(e.LinkLocal, a)
			} else {
				e.Addrs = append(e.Addrs, a)
			}
		}
		out = append(out, e)
	}
	return out
}

// xvWithDefaults copies ifaces and marks those that a default route of the
// family f leaves through, whichever table it is in.
func xvWithDefaults(ifaces []exposure.Iface, routes []netstat.Route, f fwstate.Family) []exposure.Iface {
	out := slices.Clone(ifaces)
	for _, r := range routes {
		if r.Type != "unicast" || r.Dst.Bits() != 0 || r.Dst.Addr().Is4() != (f == fwstate.V4) {
			continue
		}
		for i := range out {
			if out[i].Name == r.OutIface {
				out[i].Default = true
			}
		}
	}
	return out
}

// exposureRoute is the router of the evaluation: where a packet goes once
// nat PREROUTING has set its destination. A destination in a Docker network
// is a known fact and needs no lookup from the kernel.
func exposureRoute(routeGet func(netstat.RouteQuery) (netstat.Route, error), ifaces []netstat.Interface, nets []dockerfw.Network, sysctl map[string]string) fwstate.Router {
	local := map[netip.Addr]bool{}
	for _, i := range ifaces {
		for _, p := range i.Addrs {
			local[p.Addr().Unmap()] = true
		}
	}
	return func(p fwstate.Packet) (string, string, error) {
		dst := p.Dst.Unmap()
		if dst.IsLoopback() || local[dst] {
			if p.Path == "output" {
				return "output", "lo", nil
			}
			return "input", "", nil
		}
		if p.Path == "output" {
			rt, err := routeGet(netstat.RouteQuery{Dst: dst, Src: p.Src, Mark: p.Mark})
			switch {
			case err != nil:
				return "", "", fmt.Errorf("firewall: route to %s: %w", dst, err)
			case rt.OutIface == "":
				return "", "", fmt.Errorf("firewall: the route to %s has no single out-interface", dst)
			}
			return "output", rt.OutIface, nil
		}
		key := "net/ipv4/ip_forward"
		if !dst.Is4() {
			key = "net/ipv6/conf/all/forwarding"
		}
		if sysctl[key] == "0" {
			return "", "", errors.New("firewall: forwarding is off (" + key + " = 0)")
		}
		for _, n := range nets {
			if n.Bridge != "" && slices.ContainsFunc(n.Subnets, func(s netip.Prefix) bool { return s.Contains(dst) }) {
				return "forward", n.Bridge, nil
			}
		}
		rt, err := routeGet(netstat.RouteQuery{Dst: dst, Src: p.Src, IIF: p.InIface, Mark: p.Mark})
		switch {
		case err != nil:
			return "", "", fmt.Errorf("firewall: route to %s from %s on %s: %w", dst, p.Src, p.InIface, err)
		case rt.Type == "local":
			return "input", "", nil
		case rt.OutIface == "":
			return "", "", fmt.Errorf("firewall: the route to %s has no single out-interface", dst)
		}
		return "forward", rt.OutIface, nil
	}
}

// xvUserChains are UFW's chains of user rules and the direction of the rules
// each holds, for both families.
var xvUserChains = map[string]model.Direction{
	"ufw-user-input": model.DirIn, "ufw6-user-input": model.DirIn,
	"ufw-user-output": model.DirOut, "ufw6-user-output": model.DirOut,
	"ufw-user-forward": model.DirRoute, "ufw6-user-forward": model.DirRoute,
}

// exposureDescribe names a deciding rule. A ref "<table>/<chain>#<n>" that rs
// holds becomes the rule's text and, when known, where the rule came from;
// any other ref, a policy included, is returned as it is. rules are the
// configured UFW rules of the ruleset's family.
func exposureDescribe(rs *netfilter.Ruleset, rules []model.Rule) func(ref string) string {
	return func(ref string) string {
		table, rest, ok := strings.Cut(ref, "/")
		if !ok {
			return ref
		}
		name, num, ok := strings.Cut(rest, "#")
		if !ok {
			return ref
		}
		n, err := strconv.Atoi(num)
		chain := chainOf(rs, table, name)
		if err != nil || n < 1 || chain == nil || n > len(chain.Rules) {
			return ref
		}
		return ref + ": " + chain.Rules[n-1].Text + xvOrigin(table, chain, n-1, rules)
	}
}

// xvOrigin is the suffix that says where the rule at index i of chain came
// from. A chain of user rules is attributed only when it holds exactly one
// rule per configured rule of its direction: logging and limit rules write
// several lines per rule, which would shift every later one.
func xvOrigin(table string, chain *netfilter.Chain, i int, rules []model.Rule) string {
	name := chain.Name
	if dir, ok := xvUserChains[name]; ok {
		var ofDir []model.Rule
		for _, r := range rules {
			if r.Direction == dir {
				ofDir = append(ofDir, r)
			}
		}
		if len(ofDir) != len(chain.Rules) {
			return ""
		}
		return " [ufw " + ruleText(ofDir[i]) + "]"
	}
	switch {
	case table == fwstate.GateTable:
		return " [Darkpanel Docker table]"
	case table == fwstate.DockerTable:
		return " [Docker nftables]"
	case name == dockerfw.ChainDockerUser:
		// The block's rules here only return or jump, so one that decides was
		// put there by hand.
		return ""
	case strings.HasPrefix(name, "darkpanel-docker-"), strings.HasPrefix(name, "dp-b-"):
		return " [Darkpanel Docker block]"
	case name == "DOCKER", strings.HasPrefix(name, "DOCKER-"):
		return " [Docker]"
	case table == "raw" && name == "PREROUTING" && chain.Rules[i].Target.Name == "DROP" && chain.Rules[i].Dest.Prefix.IsValid():
		return " [Docker raw-table protection]"
	case strings.HasPrefix(name, "ts-"):
		return " [tailscaled]"
	case strings.HasPrefix(name, "ufw-"), strings.HasPrefix(name, "ufw6-"):
		return " [UFW framework]"
	}
	return ""
}

// exposureManualNotes says what the manual route rules that concern containers do
// about their published ports. st.seen has those that UFW's own rules open, and
// st.realized the rules of Darkpanel's whose place one of them can have.
func exposureManualNotes(cfg fwstate.Config, cur fwstate.Loaded, st dockerState) []string {
	idle, denials, allowances := manualRoutes(cfg, st, dockerOnNFT(cur))
	var out []string
	for _, r := range idle {
		out = append(out, ruleText(r)+": no effect without a Darkpanel binding")
	}
	for _, r := range allowances {
		out = append(out, opensText(r))
	}
	for _, r := range denials {
		out = append(out, closesText(r))
	}
	return out
}

// xvFits reports whether the route rule r can match a packet to the published port p
// of c. One that docker-proxy serves is no routed traffic.
func xvFits(r model.Rule, c dockerfw.Container, p dockerfw.Published) bool {
	v4 := p.HostAddr.Unmap().Is4()
	if r.Proto != model.ProtoAny && string(r.Proto) != p.Proto || !xvPortIn(r.ToPort, p.ContainerPort) || r.Family != model.FamilyBoth && v4 != (r.Family == model.FamilyV4) {
		return false
	}
	to, _ := xvPrefix(r.To)
	return slices.ContainsFunc(c.Endpoints, func(e dockerfw.Endpoint) bool {
		if prefix, wild := strings.CutSuffix(r.OutIface, "+"); r.OutIface != "" && r.OutIface != e.Bridge && (!wild || !strings.HasPrefix(e.Bridge, prefix)) {
			return false
		}
		a := e.Addr6
		if v4 {
			a = e.Addr4
		}
		return a.IsValid() && (r.To == model.Any || to.Contains(a))
	})
}

// xvInNetwork reports whether the destination that r names lies in a Docker network.
func xvInNetwork(r model.Rule, facts dockerfw.Facts) bool {
	to, ok := xvPrefix(r.To)
	return ok && slices.ContainsFunc(facts.Networks, func(n dockerfw.Network) bool {
		return slices.ContainsFunc(n.Subnets, func(s netip.Prefix) bool { return s.Overlaps(to) })
	})
}

// xvPrefix reads the address or the network that a rule names; ok is false for any.
func xvPrefix(text string) (p netip.Prefix, ok bool) {
	if a, err := netip.ParseAddr(text); err == nil {
		return netip.PrefixFrom(a, a.BitLen()), true
	}
	p, err := netip.ParsePrefix(text)
	return p, err == nil
}

// xvPortIn reports whether port is in list, the ports and ranges of a rule, of
// which none means every port.
func xvPortIn(list string, port uint16) bool {
	return list == "" || slices.ContainsFunc(strings.Split(list, ","), func(item string) bool {
		first, last, isRange := strings.Cut(item, ":")
		if !isRange {
			last = first
		}
		lo, errLo := strconv.Atoi(first)
		hi, errHi := strconv.Atoi(last)
		return errLo == nil && errHi == nil && lo <= int(port) && int(port) <= hi
	})
}
