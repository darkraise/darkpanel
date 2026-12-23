package controller

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/ext"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
)

const (
	askTime     = 10 * time.Second // for all hosts of one question
	askedAtOnce = 16
	kept        = 10 * time.Minute // a good answer; as long as a plan can be applied
)

// The states of a host that could join a network, beside mesh.MemberOffline,
// mesh.MemberOld and mesh.MemberOff.
const (
	hostReady       = "ready"
	hostMember      = "member"
	hostSilent      = "silent"
	hostContainer   = "container"
	hostUnsupported = "unsupported"
	hostRefused     = "refused"
)

var (
	refCheck  = core.ActionRef{Name: moduleID + ".host.check", Version: 1}
	refStatus = core.ActionRef{Name: moduleID + ".host.status", Version: 1}
)

// given is what the controller gave the module, with what it remembers of the
// hosts until the controller stops. The handlers of the actions belong to
// another module value than the contribution, so they find it in current.
type given struct {
	ext.Deps
	changed chan struct{}  // wakes the service
	work    sync.WaitGroup // what the service has hosts do

	mu      sync.Mutex
	answers map[question]answer
	silence map[string]error // why a host that is online did not say what it holds, by its id
	busy    map[string]bool  // the hosts that the service changes now
	copies  map[seat]failure // how often a host has dropped a network lately, and until when it is not told again
}

var current atomic.Pointer[given]

// question is what a host was asked.
type question struct {
	host string
	in   mesh.HostCheckInput
}

type answer struct {
	at    time.Time
	check mesh.HostCheck
}

// sessionOf is where the live session of a host comes from, and why the host
// did not answer the last time.
func sessionOf(hostID string) (from netip.Addr, online bool, silence error) {
	g := current.Load()
	if g == nil || g.AgentAddr == nil {
		return netip.Addr{}, false, nil
	}
	if from, online = g.AgentAddr(hostID); online {
		g.mu.Lock()
		silence = g.silence[hostID]
		g.mu.Unlock()
	}
	return from.Unmap(), online, silence
}

// answered notes whether a host said what it holds.
func (g *given) answered(hostID string, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.silence[hostID] = err; err == nil {
		delete(g.silence, hostID)
	}
}

// occupy takes a host for a change, and reports false when another one runs
// there. It is free again after leave.
func (g *given) occupy(hostID string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.busy[hostID] {
		return false
	}
	g.busy[hostID] = true
	return true
}

func (g *given) leave(hostID string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.busy, hostID)
}

func (g *given) occupied(hostID string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.busy[hostID]
}

// dropped counts that a host has dropped a network.
func (g *given) dropped(at seat, now time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	f := g.copies[at]
	if now.Sub(f.RetryAt) >= longestWait {
		f.Count = 0
	}
	f.again(now)
	g.copies[at] = f
}

// droppedLately reports whether a host has to wait until it is told again to
// drop the network that it says it has.
func (g *given) droppedLately(at seat, now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.copies[at].waits(now)
}

// remembered is the good answer that a host gave to the same question lately.
func (g *given) remembered(q question, now time.Time) (mesh.HostCheck, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	a, ok := g.answers[q]
	return a.check, ok && now.Sub(a.at) < kept
}

func (g *given) remember(q question, check mesh.HostCheck, now time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	answers := map[question]answer{q: {at: now, check: check}}
	for old, a := range g.answers {
		if old != q && now.Sub(a.at) < kept {
			answers[old] = a
		}
	}
	g.answers = answers
}

// reply is what came of asking a host whether it can join a network.
type reply struct {
	mesh.HostCheck
	state  string
	reason string // why it cannot join, in words
	code   errcode.Code
	busy   string // who has the asked port there, such as "by dnsmasq"; empty when the host does not say
}

// ask reads wireguard.host.check of hosts side by side. For the apply of a plan
// a host that could join when that was made is not asked again.
func ask(ctx context.Context, env core.Env, hosts []host, input func(host) mesh.HostCheckInput) map[string]reply {
	ctx, cancel := context.WithTimeout(ctx, askTime)
	defer cancel()
	replies := make([]reply, len(hosts))
	sideBySide(askedAtOnce, hosts, func(i int, h host) { replies[i] = askOne(ctx, env, h, input(h)) })
	out := make(map[string]reply, len(hosts))
	for i, h := range hosts {
		out[h.id] = replies[i]
	}
	return out
}

// sideBySide calls do for each of all, for most of them at once, and waits for
// the end.
func sideBySide[T any](most int, all []T, do func(i int, of T)) {
	places := make(chan struct{}, most)
	var wg sync.WaitGroup
	for i, of := range all {
		wg.Go(func() {
			places <- struct{}{}
			defer func() { <-places }()
			do(i, of)
		})
	}
	wg.Wait()
}

func askOne(ctx context.Context, env core.Env, h host, in mesh.HostCheckInput) reply {
	g := current.Load()
	no := func(state, reason string) reply {
		return reply{state: state, reason: reason, code: errcode.InvalidInput}
	}
	switch {
	case g == nil || !h.online:
		return no(mesh.MemberOffline, "Offline")
	case h.module == mesh.MemberOld:
		return no(mesh.MemberOld, "Update its agent")
	case h.module == mesh.MemberOff:
		return no(mesh.MemberOff, "Turned off on this host")
	}
	q := question{host: h.id, in: in}
	if env.PlansAgain || env.ChangeID != "" { // the apply of a plan
		if check, ok := g.remembered(q, env.Clock.Now()); ok {
			return judged(check)
		}
	}
	var check mesh.HostCheck
	input, err := json.Marshal(in)
	if err == nil {
		var raw json.RawMessage
		if raw, err = g.Dispatch.Read(ctx, env.Principal, h.id, refCheck, input); err == nil {
			err = json.Unmarshal(raw, &check)
		}
	}
	if err != nil {
		switch {
		case errcode.From(err).Code == errcode.HostOffline:
			return no(mesh.MemberOffline, "Offline")
		case tooOld(err):
			return no(mesh.MemberOld, "Update its agent")
		}
		env.Log.Warn("wireguard: a host did not say whether it can join a network", "host", h.id, "error", err)
		return no(hostSilent, "No answer")
	}
	check = acceptedCheck(check)
	r := judged(check)
	if r.state == hostReady {
		g.remember(q, check, env.Clock.Now())
	}
	return r
}

// judged says whether a host that answered check can join.
func judged(check mesh.HostCheck) reply {
	r := reply{HostCheck: check, state: hostReady}
	for _, p := range check.Problems {
		code := errcode.Code(p.Code)
		switch {
		case code == errcode.WireGuardPortInUse:
			// No reason to refuse: the host listens on another port instead.
			_, r.busy, _ = strings.Cut(brief(p.Detail), " is in use ")
		case r.state == hostReady:
			r.state, r.reason, r.code = hostRefused, brief(p.Detail), errcode.InvalidInput
			if strings.HasPrefix(p.Code, moduleID+".") && errcode.Known(code) {
				r.code = code
			}
		}
	}
	switch check.Kernel {
	case mesh.KernelYes:
	case mesh.KernelContainer:
		r.state = hostContainer
	default:
		r.state = hostUnsupported
	}
	if r.state != hostReady {
		r.reason, r.code = cmp.Or(r.reason, "It cannot join a network"), cmp.Or(r.code, errcode.WireGuardUnsupported)
	}
	return r
}

// fitting is r for the network n: a host can have one of the same name from
// another controller, and only this one can tell, by the id.
func (r reply) fitting(n *network) reply {
	if r.state == hostReady && slices.ContainsFunc(r.Networks, func(h mesh.HeldNetwork) bool { return h.Name == n.name && h.Network != n.id }) {
		r.state, r.code = hostRefused, errcode.WireGuardNameInUse
		r.reason = mesh.Interface(n.name) + " belongs to a network this controller does not know: remove it on the host's WireGuard tab"
	}
	return r
}

// brief is a text of a host, cut to what a page can show.
func brief(s string) string {
	if r := []rune(s); len(r) > 300 {
		return string(r[:299]) + "…"
	}
	return s
}

// refusal is why the host with that name cannot join.
func (r reply) refusal(name string) string {
	return name + ": " + strings.ToLower(r.reason[:1]) + r.reason[1:]
}

type hostList struct{}

func (hostList) Read(ctx context.Context, env core.Env, in mesh.HostListInput) (mesh.HostList, error) {
	f, err := read(ctx, env.DB.Read(), "n.name = ?", in.Network)
	if err != nil {
		return mesh.HostList{}, err
	}
	var n *network
	if in.Network != "" {
		if n = f.network(in.Network); n == nil {
			return mesh.HostList{}, errcode.New(errcode.NotFound, "there is no network "+in.Network)
		}
	}
	isMember := func(id string) bool { return n != nil && n.member(id) != nil }
	enrolled := slices.DeleteFunc(slices.Clone(f.hosts), func(h host) bool { return h.state != core.HostEnrolled })
	replies := ask(ctx, env, enrolled, func(h host) mesh.HostCheckInput {
		if n == nil || isMember(h.id) {
			return mesh.HostCheckInput{}
		}
		return n.question()
	})
	if ctx.Err() != nil {
		return mesh.HostList{}, ctx.Err()
	}
	views := make([]mesh.Host, len(enrolled))
	for i, h := range enrolled {
		views[i] = mesh.Host{Name: h.name, Agent: h.agent, Addresses: replies[h.id].Addresses}
	}
	out := mesh.HostList{Hosts: make([]mesh.HostOption, len(enrolled))}
	for i, h := range enrolled {
		r := replies[h.id]
		var taken []netip.Addr
		if n != nil {
			taken, r = n.endpoints(h.id), r.fitting(n)
			if f.stillDrops(h.id, n) {
				r.state, r.reason = hostRefused, "It still has to drop the network "+n.name+" that was deleted"
			}
		}
		o := mesh.HostOption{HostID: h.id, Name: h.name, State: r.state, Reason: r.reason,
			Endpoints: mesh.Propose(views[i], slices.Delete(slices.Clone(views), i, i+1), taken)}
		if isMember(h.id) {
			o.State, o.Reason = hostMember, "In this network already"
		}
		if o.Endpoints == nil {
			o.Endpoints = []mesh.Endpoint{}
		}
		out.Hosts[i] = o
	}
	return out, nil
}

// question asks a host whether it can join n.
func (n *network) question() mesh.HostCheckInput {
	return mesh.HostCheckInput{Name: n.name, Range: n.addresses, Port: n.port}
}

// endpoints are the addresses that the others reach the hosts of n at, without
// the host with the id but.
func (n *network) endpoints(but string) []netip.Addr {
	var out []netip.Addr
	for _, m := range n.members {
		if m.endpoint.IsValid() && m.id != but {
			out = append(out, m.endpoint.Addr())
		}
	}
	return out
}

type hostGet struct{}

func (hostGet) Read(ctx context.Context, env core.Env, in mesh.HostGetInput) (mesh.HostDetails, error) {
	f, err := read(ctx, env.DB.Read(), "n.id IN (SELECT network_id FROM wireguard_members WHERE host_id = ?)", in.HostID)
	if err != nil {
		return mesh.HostDetails{}, err
	}
	h, ok := f.host(in.HostID)
	if !ok {
		return mesh.HostDetails{}, errcode.New(errcode.NotFound, "no host "+in.HostID)
	}
	now := env.Clock.Now()
	out := mesh.HostDetails{Networks: []mesh.HostNetwork{}, Removals: []mesh.Removal{}, Others: []mesh.UnknownNetwork{}, Unmanaged: []mesh.Unmanaged{}}
	known := map[string]bool{}
	for _, n := range f.networks {
		known[n.id] = true
		out.Networks = append(out.Networks, mesh.HostNetwork{Network: n.id, Name: n.name, Range: n.addresses.String(), Member: n.show(n.member(h.id), now)})
	}
	for _, r := range f.removals {
		if r.id == h.id {
			known[r.network] = true
			out.Removals = append(out.Removals, r.show())
		}
	}
	status, err := statusOf(ctx, env.Principal, h, askTime)
	if err != nil {
		h.silence = err
		online := errcode.From(err).Code != errcode.HostOffline
		out.Unread = mesh.Unread(mesh.Host{Name: h.name, Online: online, Module: h.needs(), Silent: h.silent()})
		return out, ctx.Err()
	}
	for _, s := range atMost(mesh.MaxHostNetworks, status.Networks) {
		if !known[s.Network] && networkID.MatchString(s.Network) && mesh.ValidName(s.Name) && s.Address.IsValid() {
			out.Others = append(out.Others, mesh.UnknownNetwork{Network: s.Network, Name: s.Name, Range: s.Address.Masked().String(), Foreign: s.Foreign})
		}
	}
	for _, u := range atMost(maxUnmanaged, status.Unmanaged) {
		if validInterface(u.Interface) {
			out.Unmanaged = append(out.Unmanaged, u)
		}
	}
	return out, nil
}

// maxUnmanaged is how many interfaces made outside Darkpanel are listed of a
// host.
const maxUnmanaged = 100

// statusOf asks h what it holds, and waits for the answer no longer than limit.
func statusOf(ctx context.Context, p core.Principal, h host, limit time.Duration) (mesh.HostStatus, error) {
	var out mesh.HostStatus
	g := current.Load()
	if g == nil || !h.online {
		return out, errcode.New(errcode.HostOffline, h.name+" is offline")
	}
	cut, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	raw, err := g.Dispatch.Read(cut, p, h.id, refStatus, json.RawMessage(`{}`))
	if err == nil {
		err = json.Unmarshal(raw, &out)
	}
	if err != nil && cut.Err() != nil && ctx.Err() == nil {
		err = errcode.Wrap(errcode.DeadlineExceeded, err, fmt.Sprintf("no answer within %d seconds", limit/time.Second))
	}
	if err != nil {
		return out, fmt.Errorf("wireguard: ask %s what it holds: %w", h.name, err)
	}
	return out, nil
}
