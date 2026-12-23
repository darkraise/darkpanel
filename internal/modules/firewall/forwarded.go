package firewall

import (
	"context"
	"database/sql"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/modules/firewall/eval"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/modules/firewall/model"
	"github.com/darkraise/darkpanel/internal/platform/netfilter"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
)

// deResourceRouted is the note of what UFW's default for routed traffic was before
// the Docker integration changed it.
const deResourceRouted = nounSetting + ":routed-before"

// routedAllow is that note's value; without the note nothing was changed.
const routedAllow = "allow"

// What a plan says about published ports once the integration is off, where Docker
// uses nftables.
const (
	portsOpenAgain = "Docker's published ports are open again to every address UFW does not deny"
	portsCutOff    = "UFW does not let routed traffic pass: published ports close, and containers lose their connections until the integration is on again"
)

// What the uninstall says about them instead, after which there is no integration to
// turn on. portsClosedYet is for a host without ufw's program, whose last rules stay
// loaded. The gap in both is for the ports that rules of UFW's open.
const (
	portsDockerOpens = "Docker alone decides about its published ports while it uses iptables, and they are open to everyone"
	portsUFWCloses   = "UFW does not let routed traffic pass: Docker's published ports are closed%s, and containers have no connections. The command sudo ufw default allow routed gives them connections again, and opens every published port"
	portsClosedYet   = "the rules that UFW has left loaded do not let routed traffic pass: until the next start of the host Docker's published ports are closed%s, and containers have no connections. Then these ports are open to everyone"
)

// routedOp stores the note.
func routedOp(was string) dockerOp {
	return dockerOp{Kind: core.EffectModify, Resource: deResourceRouted, After: was,
		apply: func(ctx context.Context, env core.Env) error {
			return env.DB.Write(ctx, func(tx *sql.Tx) error { return writeRoutedBefore(ctx, tx, was) })
		}}
}

// noted is c with the note was in place of the one the host has.
func (c change) noted(host dockerHost, was string) change {
	c.routedBefore = nil
	if host.RoutedBefore != was {
		c.routedBefore = &was
	}
	return c
}

// closeRouted is c with UFW's default for routed traffic at deny. The gate needs
// that: while its table is missing, a default of allow leaves every published port
// open. Turning the integration off puts allow back.
func (f fw) closeRouted(c change, cfg fwstate.Config, st dockerState) (change, error) {
	if cfg.DefaultForward != "ACCEPT" {
		return c, nil
	}
	op, err := defaultOp("routed", "DROP")
	if err != nil {
		return change{}, err
	}
	c.ops = append(slices.Clone(c.ops), op)
	if c.forwarded, err = f.forwardedOn(st); err != nil {
		return change{}, err
	}
	return c.noted(st.host, routedAllow), nil
}

// reopenRouted is c, which turns the integration off, with that default at allow
// again, unless somebody has set another one since. Where Docker uses nftables it
// says what becomes of the published ports.
func reopenRouted(c change, cfg fwstate.Config, cur fwstate.Loaded, st dockerState) (change, error) {
	if goesBack(cfg, st.host) {
		op, err := defaultOp("routed", "ACCEPT")
		if err != nil {
			return change{}, err
		}
		c.ops = append(slices.Clone(c.ops), op)
	}
	if st.onNFT() {
		text := portsCutOff
		if opensWhenOff(cfg, cur, st) {
			text = portsOpenAgain
		}
		c.notes = append(slices.Clone(c.notes), core.DiffLine{Op: " ", Text: text})
	}
	return c.noted(st.host, ""), nil
}

// goesBack reports whether turning the integration off sets UFW's default for
// routed traffic to allow again.
func goesBack(cfg fwstate.Config, host dockerHost) bool {
	return host.RoutedBefore == routedAllow && cfg.DefaultForward == "DROP"
}

// opensWhenOff reports whether published ports are open once the integration is off
// on a host whose Docker uses nftables.
func opensWhenOff(cfg fwstate.Config, cur fwstate.Loaded, st dockerState) bool {
	return routedPasses(cur) || goesBack(cfg, st.host)
}

// maxForwarders is how many interfaces are checked beside those of the default
// routes: each pair of them is walked.
const maxForwarders = 16

// forwarded are the interfaces between which the host may forward traffic that has
// nothing to do with Docker.
type forwarded struct {
	ends      []forwarder
	unchecked []string // the interfaces beyond maxForwarders
}

// forwarder is an interface with an address behind it in each of its networks, and
// one of the internet where a default route leaves through it.
type forwarder struct {
	name  string
	addrs []netip.Addr
}

// dockerBridgeRe is how Docker names the bridge of a network.
var dockerBridgeRe = regexp.MustCompile(`^(docker0|docker_gwbridge|br-[0-9a-f]{12})$`)

// forwardedOn finds them on the host of st. A network that Darkpanel's WireGuard
// module keeps is left out: that module never forwards.
func (f fw) forwardedOn(st dockerState) (*forwarded, error) {
	internet := map[string][]netip.Addr{}
	for _, family := range []netstat.Family{netstat.IPv4, netstat.IPv6} {
		routes, err := f.d.routes(family)
		if err != nil {
			return nil, fmt.Errorf("firewall: read the routes: %w", err)
		}
		// Without rules the internet is one cell, whose address the lockout guard
		// walks as well.
		addr := eval.InternetCells(nil, family == netstat.IPv6)[0].Rep
		for _, r := range routes {
			if r.Dst.Bits() == 0 && r.Dst.Addr().Is4() == addr.Is4() && !slices.Contains(internet[r.OutIface], addr) {
				internet[r.OutIface] = append(internet[r.OutIface], addr)
			}
		}
	}
	docker := func(name string) bool {
		return dockerBridgeRe.MatchString(name) || slices.ContainsFunc(st.facts.Networks, func(n dockerfw.Network) bool { return n.Bridge == name })
	}
	out, others := &forwarded{}, 0
	for _, i := range st.interfaces {
		end := forwarder{name: i.Name, addrs: internet[i.Name]}
		uplink := len(end.addrs) > 0
		for _, p := range i.Addrs {
			if a := p.Addr(); !a.IsLinkLocalUnicast() && !a.IsLoopback() {
				end.addrs = append(end.addrs, neighbour(p))
			}
		}
		own := strings.HasPrefix(i.Name, "wg-") && f.regular(core.UnitSetDir+"/darkpanel-"+i.Name+".service") == nil
		switch {
		case !i.Up || i.Loopback || len(end.addrs) == 0, !uplink && (i.BridgePort || docker(i.Name) || own):
			continue
		case !uplink && others == maxForwarders:
			out.unchecked = append(out.unchecked, i.Name)
			continue
		case !uplink:
			others++
		}
		out.ends = append(out.ends, end)
	}
	return out, nil
}

// neighbour is an address in the network of p other than the host's own, which p
// holds. Behind a single address it is the next one.
func neighbour(p netip.Prefix) netip.Addr {
	if a := p.Masked().Addr().Next(); a != p.Addr() && p.Contains(a) {
		return a
	}
	return p.Addr().Next()
}

// stops lists the pairs of interfaces between which new connections pass in the
// loaded state before and no longer in after, each as "<from> to <to>", and what the
// plan says about them. UFW's rules alone decide that: what the gate closes besides
// is closed with every backend of Docker's. when is said behind each. A nil w has
// nothing to check.
func (w *forwarded) stops(before, after fwstate.Loaded, when string, cfgs ...fwstate.Config) (pairs []string, lines []core.DiffLine) {
	if w == nil {
		return nil, nil
	}
	port := unnamedPort(cfgs)
	gate := fwstate.Loaded{V4: &netfilter.Ruleset{}, V6: &netfilter.Ruleset{}}
	if after.NFT != nil {
		gate.NFT = &fwstate.DockerNFT{Gate4: after.NFT.Gate4, Gate6: after.NFT.Gate6}
	}
	for _, from := range w.ends {
		for _, to := range w.ends {
			stopped, keeps := false, false
			for _, p := range forwardedPackets(from, to, port) {
				if !forwardsFamily(before, p.Family) || !lets(before, p) || lets(after, p) {
					continue
				}
				stopped = true
				keeps = keeps || eval.Evaluate(gate.Evaluated(p.Family, false), p, nil).Verdict == fwstate.Accept
			}
			if !stopped {
				continue
			}
			pair := from.name + " to " + to.name
			text := "traffic forwarded from " + pair + " stops" + when
			if keeps {
				text += "; ufw route allow in on " + from.name + " out on " + to.name + " keeps it"
			}
			pairs, lines = append(pairs, pair), append(lines, core.DiffLine{Op: " ", Text: text})
		}
	}
	if len(w.unchecked) > 0 {
		lines = append(lines, core.DiffLine{Op: " ", Text: "not checked whether traffic forwarded through " + strings.Join(w.unchecked, ", ") + " stops" + when})
	}
	return pairs, lines
}

// forwardedStops is what stops with the prepared change p, with the reason. While UFW
// is off afterwards nothing does yet, and nobody would be asked later: then it is what
// stops once UFW is on, compared with UFW's default from before.
func (f fw) forwardedStops(p prepared) (why string, pairs []string, lines []core.DiffLine, err error) {
	if p.c.forwarded == nil {
		return "", nil, nil, nil
	}
	before, after, when := p.cur, p.tg.pred, ""
	if !p.tg.final.Enabled {
		when = " once UFW is on"
		if before, err = f.turnedOn(p.cfg0, p.cur); err == nil {
			after, err = f.turnedOn(p.tg.final, p.tg.pred)
		}
		if err != nil {
			return "", nil, nil, err
		}
	}
	why = "UFW's default for routed traffic changes to deny"
	if p.cfg0.DefaultForward != "ACCEPT" {
		why = "the Docker integration has set UFW's default for routed traffic to deny"
	}
	pairs, lines = p.c.forwarded.stops(before, after, when, p.cfg0, p.tg.final)
	return why + ", and this traffic stops" + when, pairs, lines, nil
}

// turnedOn predicts the loaded state with UFW turned on over st, where it is off.
func (f fw) turnedOn(cfg fwstate.Config, st fwstate.Loaded) (fwstate.Loaded, error) {
	on, err := f.edit(cfg, enableArgs)
	if err != nil {
		return fwstate.Loaded{}, err
	}
	tr := fwstate.TransEnable
	if ufwRunning(st) {
		tr = fwstate.TransReload
	}
	next, err := f.d.predict(on, st, tr)
	if err != nil {
		return fwstate.Loaded{}, fmt.Errorf("firewall: predict UFW turned on: %w", err)
	}
	return next, nil
}

// forwardedPackets open a TCP and a UDP connection between every two addresses of
// one family that lie behind the two interfaces.
func forwardedPackets(from, to forwarder, port uint16) []fwstate.Packet {
	var out []fwstate.Packet
	if from.name == to.name {
		return nil
	}
	for _, src := range from.addrs {
		for _, dst := range to.addrs {
			if src.Is4() != dst.Is4() {
				continue
			}
			family := fwstate.V6
			if src.Is4() {
				family = fwstate.V4
			}
			for _, proto := range []string{"tcp", "udp"} {
				out = append(out, fwstate.Packet{Family: family, Path: "forward", InIface: from.name, OutIface: to.name,
					Src: src, Dst: dst, SrcPort: port, DstPort: port, Proto: proto, CtState: "NEW"})
			}
		}
	}
	return out
}

// lets reports whether the iptables rules of st let p pass.
func lets(st fwstate.Loaded, p fwstate.Packet) bool {
	return eval.Evaluate(familyRules(st, p.Family), p, nil).Verdict == fwstate.Accept
}

// forwardsFamily reports whether the kernel forwards packets of the family at all.
func forwardsFamily(st fwstate.Loaded, family fwstate.Family) bool {
	key := "net/ipv4/ip_forward"
	if family == fwstate.V6 {
		key = "net/ipv6/conf/all/forwarding"
	}
	return st.Sysctl[key] == "1"
}

// unnamedPort is a port that no rule of cfgs names.
func unnamedPort(cfgs []fwstate.Config) uint16 {
	names := func(ports string, port uint16) bool {
		return slices.ContainsFunc(strings.Split(ports, ","), func(part string) bool {
			first, last, isRange := strings.Cut(part, ":")
			if !isRange {
				last = first
			}
			lo, err := strconv.ParseUint(first, 10, 16)
			hi, err2 := strconv.ParseUint(last, 10, 16)
			return err == nil && err2 == nil && uint64(port) >= lo && uint64(port) <= hi
		})
	}
	const first, last = 40000, 60000
	for port := uint16(first); port < last; port++ {
		if !slices.ContainsFunc(cfgs, func(cfg fwstate.Config) bool {
			return slices.ContainsFunc(slices.Concat(cfg.Rules4, cfg.Rules6), func(t model.Tuple) bool { return names(t.DPort, port) || names(t.SPort, port) })
		}) {
			return port
		}
	}
	return first
}
