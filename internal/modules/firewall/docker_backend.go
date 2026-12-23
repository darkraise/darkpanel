package firewall

import (
	"bytes"
	"cmp"
	"context"
	"net/netip"
	"path/filepath"
	"slices"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/modules/firewall/eval"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
	"github.com/darkraise/darkpanel/internal/platform/sysctlconf"
)

// DockerBackend is where Docker keeps its firewall rules, now and after its next
// start, and what follows from that.
type DockerBackend struct {
	Strategy   dockerfw.Backend    `json:"strategy" jsonschema:"enum=iptables,enum=nftables" jsonschema_description:"The backend in use."`
	Next       dockerfw.Backend    `json:"next" jsonschema:"enum=iptables,enum=nftables" jsonschema_description:"The backend after Docker's next start."`
	SetIn      string              `json:"setIn,omitempty" jsonschema_description:"The file that names the backend."`
	AlsoIn     string              `json:"alsoIn,omitempty" jsonschema_description:"A second file that names one. Docker does not start with both."`
	ConfigFile string              `json:"configFile,omitempty" jsonschema_description:"The file that Docker reads its settings from; left out when it is told to read none."`
	Pin        string              `json:"pin" jsonschema:"enum=darkpanel,enum=other,enum=unset,enum=blocked,enum=none" jsonschema_description:"Who keeps Docker on iptables: darkpanel or other where that backend is named, unset where none is, blocked where Darkpanel cannot name it, none where Docker uses nftables now or next or is older than 29.0."`
	PinBlocked string              `json:"pinBlocked,omitempty" jsonschema_description:"Why Darkpanel cannot keep Docker on iptables."`
	Against    []string            `json:"against,omitempty" jsonschema_description:"What speaks against moving this host to nftables."`
	Table      string              `json:"table,omitempty" jsonschema:"enum=loaded,enum=missing,enum=different" jsonschema_description:"Darkpanel's nftables table, where there is or should be one."`
	AtBoot     bool                `json:"tableAtBoot,omitempty" jsonschema_description:"The next start of the host loads the table that it should have, before Docker starts."`
	Published  string              `json:"published,omitempty" jsonschema:"enum=darkpanel,enum=closed,enum=some,enum=open" jsonschema_description:"Who decides on published ports while Docker uses nftables: darkpanel, or UFW, which has them all closed, closed but for some that rules of its own open, or all open."`
	WhenOff    string              `json:"whenOff" jsonschema:"enum=open,enum=some,enum=closed" jsonschema_description:"What published ports are once the integration is off, in the words of published."`
	Forwarding dockerfw.Forwarding `json:"forwarding"`
}

// The values of DockerBackend.Pin.
const (
	pinOwn     = "darkpanel"
	pinOther   = "other"
	pinUnset   = "unset"
	pinBlocked = "blocked"
	pinNone    = "none"
)

// The values of DockerBackend.Published and WhenOff.
const (
	portsDarkpanel = "darkpanel"
	portsClosed    = "closed"
	portsSome      = "some" // closed but for those that UFW's own rules open
	portsOpen      = "open"
)

const (
	// gateUnit loads gatePath at boot, once it is linked into gateWants.
	gateUnitName = "darkpanel-docker-gate.service"
	gateUnit     = core.UnitSetDir + "/" + gateUnitName
	gateWants    = core.UnitSetDir + "/multi-user.target.wants/" + gateUnitName
	// nftablesUnit is the distributions' unit, which empties the ruleset when it
	// stops.
	nftablesUnit = "nftables.service"
)

// dockerSeen is what only the status reads of the host.
type dockerSeen struct {
	pinBlocked string // why Darkpanel cannot keep Docker on iptables
	forwarding dockerfw.Forwarding
	gateUnit   bool // gateUnit is as Darkpanel writes it and turned on
	// nftables is true while nftablesUnit runs and starts at boot. One that has been
	// turned off since does no harm but for the rest of this boot.
	nftables bool
	// open are the published ports that UFW's own rules let somebody in to on a host
	// whose Docker uses nftables, as long as they decide, and openOff those that they
	// open once the integration is off. The plan of turning it on reads open as well.
	open, openOff []opening
}

// dockerSeen reads those parts for the state st. A part that cannot be read
// counts as one with nothing to tell.
func (f fw) dockerSeen(ctx context.Context, env core.Env, cfg fwstate.Config, cur fwstate.Loaded, st dockerState) dockerSeen {
	s := dockerSeen{pinBlocked: f.pinBlocked(env, st), forwarding: f.forwarding(env, cfg, cur, st.facts)}
	if g, err := f.hostGate(); err != nil {
		env.Log.Warn("firewall: cannot read the unit of Darkpanel's table for Docker", "error", err)
	} else {
		s.gateUnit = g.withUnit()
	}
	if (st.onNFT() || st.nftNext()) && env.Units != nil {
		if u, err := env.Units.State(ctx, nftablesUnit); err != nil {
			env.Log.Warn("firewall: cannot read the state of a unit", "unit", nftablesUnit, "error", err)
		} else {
			links, _ := filepath.Glob(f.hostPath(core.UnitSetDir + "/*.wants/" + nftablesUnit))
			s.nftables = u.ActiveState == "active" && len(links) > 0
		}
	}
	if !st.onNFT() || len(st.facts.Containers) == 0 {
		return s
	}
	in := exposureInput{cfg: cfg, cur: cur, st: st}
	if _, err := f.exposureNet(&in); err != nil {
		env.Log.Warn("firewall: cannot tell which published ports UFW's own rules open", "error", err)
		return s
	}
	if !gateDecides(cur, st) && (st.gateLoaded || !routedPasses(cur)) {
		s.open = openings(in)
	}
	switch {
	case opensWhenOff(cfg, cur, st):
	case !st.gateLoaded:
		s.openOff = routedOnly(s.open)
	default:
		in.cur.NFT = withGateText(cur.NFT, nil)
		s.openOff = routedOnly(openings(in))
	}
	return s
}

// forwarding says whether the kernel forwards packets now and after a boot, and
// which interfaces lose their route when it begins to.
func (f fw) forwarding(env core.Env, cfg fwstate.Config, cur fwstate.Loaded, facts dockerfw.Facts) dockerfw.Forwarding {
	state := func(now bool, keys ...string) dockerfw.Forwards {
		atBoot, offIn, err := forwardsAtBoot(f.d.root, cfg, keys...)
		if err != nil {
			env.Log.Warn("firewall: cannot tell whether the host forwards packets after a boot", "error", err)
			atBoot, offIn = now, ""
		}
		return dockerfw.Forwards{Now: now, AtBoot: atBoot, OffIn: offIn}
	}
	const all, def = "net/ipv6/conf/all/forwarding", "net/ipv6/conf/default/forwarding"
	out := dockerfw.Forwarding{IPv4: state(cur.Sysctl["net/ipv4/ip_forward"] == "1", "net/ipv4/ip_forward", "net/ipv4/conf/all/forwarding")}
	if !slices.ContainsFunc(facts.Networks, func(n dockerfw.Network) bool { return n.IPv6 }) {
		return out
	}
	now := cur.Sysctl[all] == "1" && cur.Sysctl[def] == "1"
	six, others := state(now, all), state(now, def, all)
	six.AtBoot, six.OffIn = six.AtBoot && others.AtBoot, cmp.Or(six.OffIn, others.OffIn)
	out.IPv6 = &six
	routes, err := f.d.routes(netstat.IPv6)
	if err != nil {
		env.Log.Warn("firewall: cannot read the IPv6 routes", "error", err)
	}
	for _, r := range routes {
		if r.Dst.Bits() == 0 && r.Protocol == netstat.RouteProtoRA && cur.Sysctl["net/ipv6/conf/"+r.OutIface+"/accept_ra"] == "1" &&
			dockerfw.PlainInterface(r.OutIface) && !slices.Contains(out.AcceptRA, r.OutIface) {
			out.AcceptRA = append(out.AcceptRA, r.OutIface)
		}
	}
	return out
}

// forwardsAtBoot reports whether the first of keys is on after a boot. The
// others are further names under which UFW's file can set it. That file comes
// last, because UFW applies it when all its rules are loaded. offIn is the file
// that keeps it off whatever dockerfw.ForwardingFile says.
func forwardsAtBoot(root string, cfg fwstate.Config, keys ...string) (atBoot bool, offIn string, err error) {
	on := func(value string) bool {
		words := strings.Fields(value)
		return len(words) > 0 && words[0] != "0"
	}
	if cfg.Enabled {
		for _, s := range slices.Backward(cfg.Sysctl) {
			switch {
			case !slices.Contains(keys, s.Key):
			case on(s.Value):
				return true, "", nil
			default:
				return false, cfg.SysctlFile, nil
			}
		}
	}
	value, _, err := sysctlconf.AtBoot(root, keys[0])
	if err != nil || on(value) {
		return on(value), "", err
	}
	value, file, err := sysctlconf.AtBootWith(root, keys[0], dockerfw.ForwardingFile, dockerfw.ForwardingLines)
	if err != nil || on(value) {
		file = ""
	}
	return false, file, err
}

// gateText is the text of Darkpanel's nftables table that this host should have
// loaded, nil for none: while the integration is on and Docker uses nftables or
// will after its next start. With UFW turned off by hand one that is there stays.
// Without Docker's answer it is the one that the file holds.
func gateText(cfg fwstate.Config, st dockerState) []byte {
	switch {
	case !st.cfg.Enabled, !cfg.Enabled && !st.gateLoaded && st.gateFile == nil:
		return nil
	case !st.available:
		return st.gateFile
	case !st.onNFT() && (!st.nftNext() || st.det.NoNFT):
		// Without the program nft Docker does not start with nftables either, and
		// what a change does for iptables must not fail for it.
		return nil
	}
	// The mark of somebody else's rule is left alone as long as UFW does not go
	// by it.
	marks := st.det.MarkInUse == "" || st.markLine
	return dockerfw.RenderGate(st.realized.Block, dockerfw.ForeignBridges(interfaceNames(st), st.facts.Networks), marks)
}

func interfaceNames(st dockerState) []string {
	out := make([]string, len(st.interfaces))
	for i, ifc := range st.interfaces {
		out[i] = ifc.Name
	}
	return out
}

// gateState compares the table that is loaded with the one that should be. chain
// is the first in which they differ.
func gateState(cfg fwstate.Config, cur fwstate.Loaded, st dockerState) (state, chain string) {
	want := gateText(cfg, st)
	switch {
	case !st.gateLoaded && want == nil:
		return "", ""
	case !st.gateLoaded:
		return dockerfw.TableMissing, ""
	}
	if want != nil {
		if chain := gateDiffers(want, cur.NFT); chain != "" {
			return dockerfw.TableDifferent, chain
		}
	}
	return dockerfw.TableLoaded, ""
}

// routedPasses reports whether routed traffic passes the filter table by default:
// UFW lets it, or is off.
func routedPasses(cur fwstate.Loaded) bool {
	return slices.ContainsFunc(statusLoadedFamilies(cur), func(e statusRuleset) bool {
		c := chainOf(e.rs, "filter", "FORWARD")
		return c == nil || c.Policy == "ACCEPT"
	})
}

// dockerBackendOf is the backend part of the status.
func dockerBackendOf(cfg fwstate.Config, cur fwstate.Loaded, st dockerState) *DockerBackend {
	b := &DockerBackend{Strategy: dockerfw.BackendIPTables, Next: dockerfw.BackendIPTables, WhenOff: portsOpen, Forwarding: st.seen.forwarding, AlsoIn: st.start.AlsoIn, ConfigFile: st.start.ConfigFile}
	if st.onNFT() {
		b.Strategy = dockerfw.BackendNFTables
	}
	if st.nftNext() {
		b.Next = dockerfw.BackendNFTables
	}
	if st.start.Backend != "" {
		b.SetIn = st.start.SetIn
	}
	b.Table, _ = gateState(cfg, cur, st)
	b.AtBoot = b.Table != "" && st.seen.gateUnit && st.gateFile != nil && bytes.Equal(st.gateFile, gateText(cfg, st))

	switch {
	case st.onNFT() || st.nftNext():
		b.Pin = pinNone
	case st.start.Backend != "" && st.host.Pinned && st.start.SetIn == dockerfw.DaemonFile:
		b.Pin = pinOwn
	case st.start.Backend != "":
		b.Pin = pinOther
	case st.available && !dockerfw.PinnedFrom(st.det.Version):
		b.Pin = pinNone
	case st.seen.pinBlocked != "":
		b.Pin, b.PinBlocked = pinBlocked, st.seen.pinBlocked
	default:
		b.Pin = pinUnset
	}

	if !st.onNFT() {
		if st.available {
			b.Against = slices.Concat(dockerfw.AgainstNFT(st.det), dockerfw.BadBridges(st.facts.Networks), dockerfw.BadForeignBridges(interfaceNames(st), st.facts.Networks))
			for _, table := range cur.Foreign {
				b.Against = append(b.Against, "Another program's nftables table is loaded ("+table+"). Darkpanel would close every published port, and containers would have no connections.")
			}
		}
		return b
	}
	b.Published = portsOpen
	switch {
	case gateDecides(cur, st):
		b.Published = portsDarkpanel
	case st.gateLoaded || !routedPasses(cur):
		b.Published = closedBut(st.seen.open)
	}
	if !opensWhenOff(cfg, cur, st) {
		b.WhenOff = closedBut(st.seen.openOff)
	}
	return b
}

// gateDecides reports whether Darkpanel's table decides about published ports: it is
// loaded, and UFW lets pass what it allows.
func gateDecides(cur fwstate.Loaded, st dockerState) bool {
	return st.gateLoaded && (st.markLine || routedPasses(cur))
}

func closedBut(open []opening) string {
	if len(open) > 0 {
		return portsSome
	}
	return portsClosed
}

// statusNFTInput is the input of the health checks for Docker's nftables backend.
func statusNFTInput(cfg fwstate.Config, cur fwstate.Loaded, st dockerState) dockerfw.HealthNFTInput {
	in := dockerfw.HealthNFTInput{
		HealthInput: statusHealthInput(cfg, cur, st), Unit: st.seen.gateUnit && st.gateFile != nil, Routed: routedPasses(cur), Opens: len(st.seen.openOff) > 0,
		ForeignRules: statusForeignRules(cfg, cur), Missing: st.nftMissing,
		Forwarding: st.seen.forwarding, NoIPForward: st.start.NoIPForward, NFTables: st.seen.nftables,
	}
	in.Table, in.Chain = gateState(cfg, cur, st)
	in.Unread, in.Unlisted = cur.NFT.Unread()
	for _, e := range statusLoadedFamilies(cur) {
		probe, ok := replyProbe(e.family, st)
		if !ok || in.Routed || e.family == fwstate.V6 && !cfg.IPv6 {
			continue
		}
		if !dockerfw.HasMarkLine(e.rs, e.family) {
			in.NoMarkLine = append(in.NoMarkLine, e.family)
		}
		// UFW's chains alone: Darkpanel's table lets a reply through unmarked.
		if v := eval.Evaluate(e.rs, probe, nil).Verdict; v == fwstate.Drop || v == fwstate.Reject {
			in.NoReplies = append(in.NoReplies, e.family)
		}
	}
	return in
}

// replyProbe is a packet of an open connection from the internet to a container
// of a Docker network of the family; ok is false when there is no such network.
func replyProbe(f fwstate.Family, st dockerState) (p fwstate.Packet, ok bool) {
	for _, n := range st.facts.Networks {
		for _, s := range n.Subnets {
			if n.Driver != "bridge" || s.Addr().Is4() != (f == fwstate.V4) {
				continue
			}
			p = fwstate.Packet{Family: f, Path: "forward", InIface: "eth0", OutIface: n.Bridge, Src: netip.MustParseAddr("198.51.100.1"), Dst: s.Addr().Next().Next(),
				SrcPort: 443, DstPort: 40000, Proto: "tcp", CtState: "ESTABLISHED"}
			if f == fwstate.V6 {
				p.Src = netip.MustParseAddr("2001:db8::1")
			}
			for _, i := range st.interfaces {
				if i.Up && !i.Loopback && !i.BridgePort && len(i.Addrs) > 0 && !slices.ContainsFunc(st.facts.Networks, func(n dockerfw.Network) bool { return n.Bridge == i.Name }) {
					p.InIface = i.Name
					break
				}
			}
			return p, true
		}
	}
	return fwstate.Packet{}, false
}
