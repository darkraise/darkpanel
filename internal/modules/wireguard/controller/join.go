package controller

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
)

// refusals are the reasons why an input cannot be taken, each at its field.
type refusals struct {
	code   errcode.Code
	fields []errcode.FieldError
}

func (r *refusals) add(path string, code errcode.Code, format string, args ...any) {
	r.code = code
	r.fields = append(r.fields, errcode.FieldError{Path: path, Message: fmt.Sprintf(format, args...)})
}

// err is nil without a reason. One keeps its own code.
func (r *refusals) err() error {
	switch len(r.fields) {
	case 0:
		return nil
	case 1:
		return &errcode.Error{Code: r.code, Detail: r.fields[0].Message, Fields: r.fields}
	}
	texts := make([]string, len(r.fields))
	for i, f := range r.fields {
		texts[i] = f.Message
	}
	return &errcode.Error{Code: errcode.InvalidInput, Detail: strings.Join(texts, "; "), Fields: r.fields}
}

// addition is a network with the hosts that a change adds to it.
type addition struct {
	*network
	fleet     *fleet
	joiners   []*joiner // the new ones among its members
	needs     []needed
	mtuBefore int    // of a network that stands; 0 for a new one
	narrow    string // the host that needs the smallest MTU
	now       time.Time
}

// joiner is a host that is added.
type joiner struct {
	*member
	path         string // the JSON pointer of the host in the input, and of its address
	endpointPath string
	proposed     bool // its address is for Darkpanel to choose
	reply
}

// join takes the host with that id into a, as far as that needs no answer of
// it.
func (a *addition) join(no *refusals, path, endpointPath, hostID, endpoint string) {
	h, known := a.fleet.host(hostID)
	switch {
	case !known:
		no.add(path, errcode.InvalidInput, "there is no host %s", hostID)
	case a.member(hostID) != nil:
		no.add(path, errcode.InvalidInput, "%s is in this network already", h.name)
	case h.state != core.HostEnrolled:
		no.add(path, errcode.InvalidInput, "%s is not enrolled", h.name)
	case len(a.members) >= mesh.MaxHosts:
		no.add(path, errcode.WireGuardLimitReached, "a network holds at most %d hosts", mesh.MaxHosts)
	case len(a.fleet.of(hostID)) >= mesh.MaxHostNetworks:
		no.add(path, errcode.WireGuardLimitReached, "%s is in %d networks, and a host can be in no more", h.name, mesh.MaxHostNetworks)
	case slices.ContainsFunc(a.fleet.removals, func(r removal) bool { return r.id == hostID && r.name == a.name && r.network != a.id }):
		no.add(path, errcode.WireGuardNameInUse, "%s still has to drop the network %s that was deleted", h.name, a.name)
	default:
		j := &joiner{member: &member{host: h}, path: path, endpointPath: endpointPath, proposed: endpoint == ""}
		if !j.proposed {
			ranges := a.fleet.ranges()
			ranges[a.name] = a.addresses
			at, wrong := mesh.ParseEndpoint(endpoint, ranges)
			if wrong != "" {
				no.add(endpointPath, errcode.InvalidInput, "%s", wrong)
			}
			j.endpoint = at
		}
		a.joiners = append(a.joiners, j)
		a.members = append(a.members, j.member)
	}
}

// needed is an address that the controller's own host has to go on reaching, and
// whose it is.
type needed struct {
	address netip.Addr
	whose   string
}

// protect refuses a range that the controller's own host cannot take, when that
// is among the hosts that are added: it holds one of the addresses from which
// agents and the panel's user come.
func (a *addition) protect(ctx context.Context, in core.Guarded) error {
	if !slices.ContainsFunc(a.joiners, func(j *joiner) bool { return j.local }) {
		return nil
	}
	for _, h := range a.fleet.hosts {
		if h.online {
			a.needs = append(a.needs, needed{h.agent, "the agent of " + h.name})
		}
	}
	if in.Guard != nil {
		if !in.Guard.KnowsAgents() {
			return errcode.New(errcode.WireGuardAgentsUnknown, "the controller cannot tell now who is connected to it")
		}
		for _, p := range in.Guard.AgentPeers {
			a.needs = append(a.needs, needed{p.Unmap(), "the address of an agent"})
		}
	}
	for _, c := range clients(ctx, in) {
		a.needs = append(a.needs, needed{c, "the address your browser comes from"})
	}
	for _, p := range a.needs {
		if a.addresses.IsValid() && a.addresses.Contains(p.address) {
			return errcode.New(errcode.WireGuardRangeInUse, fmt.Sprintf("%s holds %s, %s", a.addresses, p.address, p.whose))
		}
	}
	return nil
}

// asks are the hosts that have to answer before they are added.
func (a *addition) asks(ctx context.Context, env core.Env) map[string]reply {
	hosts := make([]host, len(a.joiners))
	for i, j := range a.joiners {
		hosts[i] = j.host
	}
	return ask(ctx, env, hosts, false, func(host) mesh.HostCheckInput { return a.question() })
}

// place gives each new host its part in the network, by what they answered.
func (a *addition) place(replies map[string]reply) error {
	var no refusals
	for _, j := range a.joiners {
		if j.reply = replies[j.id]; j.state != hostReady {
			no.add(j.path, j.code, "%s", j.refusal(j.name))
		}
		j.observedAt = a.now
		j.observed = observation{Addresses: j.Addresses, Families: j.Families, Docker: j.Docker, Firewall: j.Firewall}
	}
	if err := no.err(); err != nil {
		return err
	}
	if !a.addresses.IsValid() && !a.choose() {
		no.add("/range", errcode.WireGuardRangeInUse, "these hosts use every range that Darkpanel picks from. Enter one yourself")
		return no.err()
	}
	for _, j := range a.joiners {
		a.listen(&no, j)
	}
	a.reach(&no)
	used := make([]netip.Addr, 0, len(a.members))
	for _, m := range a.members {
		if m.address.IsValid() {
			used = append(used, m.address)
		}
	}
	for _, j := range a.joiners {
		next, ok := mesh.NextAddress(mesh.HostHalf(a.addresses), a.lastHost, used)
		if !ok {
			no.add(j.path, errcode.WireGuardLimitReached, "%s has no address left for %s", a.addresses, j.name)
			continue
		}
		j.address, a.lastHost, used = next, next, append(used, next)
	}
	needed, narrow := mesh.MTU(a.views())
	a.narrow = narrow
	if a.mtu == 0 || a.mtuBefore != 0 && needed < a.mtu {
		a.mtu = needed
	}
	return no.err()
}

// choose takes a range that nobody uses.
func (a *addition) choose() (ok bool) {
	taken := slices.Collect(maps.Values(a.fleet.ranges()))
	keep := func(address netip.Addr) {
		if address.IsValid() {
			taken = append(taken, netip.PrefixFrom(address, address.BitLen()))
		}
	}
	for _, j := range a.joiners {
		taken = append(taken, j.Taken...)
		keep(j.endpoint.Addr())
	}
	for _, p := range a.needs {
		keep(p.address)
	}
	a.addresses, ok = mesh.ChooseRange(a.name, taken)
	return ok
}

// listen gives j its port: that of the network, or the next one that is free
// there.
func (a *addition) listen(no *refusals, j *joiner) {
	others := map[uint16]string{}
	for _, n := range a.fleet.of(j.id) {
		if n != a.network {
			others[n.member(j.id).port] = n.name
		}
	}
	port, ok := mesh.FreePort(a.port, j.UDPPorts, slices.Collect(maps.Keys(others)))
	if !ok {
		no.add(j.path, errcode.WireGuardPortInUse, "every port of %s from %d on is in use", j.name, a.port)
		return
	}
	if name, taken := others[a.port]; taken {
		j.busy = "by the network " + name
	}
	j.port = port
	if j.endpoint.IsValid() && j.endpoint.Port() == 0 {
		j.endpoint = netip.AddrPortFrom(j.endpoint.Addr(), port)
	}
}

// reach settles where the others reach each new host. Those that were typed
// come first, so that none of them is proposed for another host.
func (a *addition) reach(no *refusals) {
	for _, j := range a.joiners {
		if name := a.holder(j.endpoint, j.id); name != "" {
			no.add(j.endpointPath, errcode.InvalidInput, "%s has this address and port.", name)
		}
	}
	for _, j := range a.joiners {
		if !j.proposed {
			continue
		}
		var others []mesh.Host
		for i, h := range a.views() {
			if a.members[i].id != j.id {
				others = append(others, h)
			}
		}
		if best := mesh.Propose(a.view(j.member), others, a.endpoints(j.id)); len(best) > 0 {
			j.endpoint = netip.AddrPortFrom(netip.MustParseAddr(best[0].Value), j.port)
		}
	}
}

// holder names the host of n, other than the one with the id but, that the
// others reach at a.
func (n *network) holder(a netip.AddrPort, but string) string {
	i := slices.IndexFunc(n.members, func(m *member) bool { return a.IsValid() && m.endpoint == a && m.id != but })
	if i < 0 {
		return ""
	}
	return n.members[i].name
}

// hash covers all that the change writes.
func (a *addition) hash() string {
	wants := []any{a.id, a.name, a.addresses, a.port, a.mtu, a.hostsOpen, a.devicesOpen}
	for _, j := range a.joiners {
		wants = append(wants, j.id, j.address, j.port, addressText(j.endpoint))
	}
	return fingerprint(wants...)
}

// planAddition makes the addition that begin answers, outside of a transaction.
func planAddition(ctx context.Context, env core.Env, begin func(context.Context, querier) (*addition, error)) (*addition, error) {
	a, err := begin(ctx, env.DB.Read())
	if err != nil {
		return nil, err
	}
	a.now = env.Clock.Now()
	replies := a.asks(ctx, env)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return a, a.place(replies)
}

// applyAddition makes it again in the transaction that write writes it in.
func applyAddition(ctx context.Context, env core.Env, begin func(context.Context, querier) (*addition, error), write func(context.Context, *sql.Tx, *addition) error) error {
	a, err := begin(ctx, env.DB.Read())
	if err != nil {
		return err
	}
	replies := a.asks(ctx, env)
	defer wake()
	return env.DB.Write(ctx, func(tx *sql.Tx) error {
		a, err := begin(ctx, tx)
		if err != nil {
			return err
		}
		a.now = env.Clock.Now()
		if err := a.place(replies); err != nil {
			return err
		}
		if err := unchanged(ctx, tx, env, a.hash()); err != nil {
			return err
		}
		if err := write(ctx, tx, a); err != nil {
			return err
		}
		for _, j := range a.joiners {
			if err := insertMember(ctx, tx, a.id, j.member, a.now); err != nil {
				return err
			}
		}
		return nil
	})
}
