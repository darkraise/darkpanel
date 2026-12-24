package controller_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/schema"
	"github.com/darkraise/darkpanel/internal/modules/firewall"
	"github.com/darkraise/darkpanel/internal/modules/firewall/model"
	"github.com/darkraise/darkpanel/internal/modules/wireguard"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/controller"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
)

const service = "system:wireguard.sync"

// kept is what the service made a host keep, and how the host takes it.
type kept struct {
	networks map[string]*held      // by id
	rules    map[string]model.Rule // by id, each with its label
	made     int                   // its keys

	refuses func(what string) error // the plan of a change, which what names as e.changes does
	takes   time.Duration           // that each plan of a change takes
	begun   int                     // how many of these it began
	guard   string                  // the text of a guard that fails for the firewall's rules
	loses   string                  // the answer of this change
	repair  *core.ChangeError       // with which its changes end in needs_repair, when set
}

// held is a network that a host holds.
type held struct {
	mesh.InterfaceApplyInput
	key     string
	foreign bool
	state   string                    // of its interface, up when empty
	noUnit  bool                      // which would bring it up at boot
	stopped bool                      // the unit is there, and not as it should be
	at      map[string]netip.AddrPort // where it looks for a peer, by its key, when that is not where it was told to
	since   map[string]time.Time      // when its session with a device began, by the key of that
}

// order is a change that was planned on a host.
type order struct {
	host, what string
	input      json.RawMessage
}

// held is what the host holds of the network office, nil for nothing.
func (e *env) held(host string) *held {
	return e.hosts[host].networks[e.column(`SELECT id FROM wireguard_networks WHERE name = 'office'`)]
}

// holds is the answer of a host about its networks.
func (e *env) holds(host string) mesh.HostStatus {
	e.mu.Lock()
	defer e.mu.Unlock()
	m := e.hosts[host]
	out := mesh.HostStatus{Docker: m.check.Docker, Firewall: m.check.Firewall, Networks: []mesh.NetworkStatus{}}
	if len(m.networks) > 0 {
		out.Addresses, out.Families = m.check.Addresses, m.check.Families
	}
	known := map[string]bool{}
	for id, h := range m.networks {
		rule := func(kind string) string {
			wanted := mesh.Rule(kind, id, h.Name, h.Address.Masked(), h.Port)
			rid := wanted.ID
			known[rid] = true
			switch r, is := m.rules[rid]; {
			case is && kind == mesh.KindPort && r.ToPort != fmt.Sprint(h.Port):
				return mesh.RuleChanged
			case is && kind == mesh.KindPort && r.Family != model.FamilyBoth:
				return mesh.RulePart
			case is:
				return mesh.RuleHeld
			case m.heldBeside(wanted):
				return mesh.RuleOther
			}
			return mesh.RuleMissing
		}
		s := mesh.NetworkStatus{Network: id, Name: h.Name, Foreign: h.foreign, Revision: h.Revision, PublicKey: h.key, Address: h.Address, Port: h.Port, MTU: h.MTU,
			State: cmp.Or(h.state, mesh.InterfaceUp), BootUnit: !h.noUnit && !h.stopped, HasUnit: !h.noUnit, PathMTU: 1500, PortOpen: mesh.PortYes,
			Rules: mesh.RuleStates{Port: rule(mesh.KindPort), Hosts: rule(mesh.KindHosts), Devices: rule(mesh.KindDevices)}}
		if s.Rules.Port == mesh.RuleMissing || s.Rules.Port == mesh.RuleChanged {
			s.PortOpen = mesh.PortNo
		}
		for _, p := range h.Peers {
			o := mesh.PeerStatus{PublicKey: p.PublicKey, Endpoint: p.Endpoint}
			if at, elsewhere := h.at[p.PublicKey]; elsewhere {
				o.Endpoint = at
			}
			if e.connected(id, h, p) {
				o.HandshakeAge, o.RX, o.TX = new(int64(5)), 1000, 1000
			}
			if since, ok := h.since[p.PublicKey]; ok {
				o.HandshakeAge = new(int64(e.clock.Now().Sub(since) / time.Second))
			}
			s.Peers = append(s.Peers, o)
		}
		out.Networks = append(out.Networks, s)
	}
	for id, r := range m.rules {
		if !known[id] {
			out.StrayRules = append(out.StrayRules, mesh.StrayRule{ID: id, Label: r.Comment})
		}
	}
	return out
}

// connected reports whether h has a session with its peer p: both hold each
// other, are there, and one of them finds the other.
func (e *env) connected(network string, h *held, p mesh.InterfacePeer) bool {
	finds := func(h *held, key string, at netip.AddrPort) bool {
		_, elsewhere := h.at[key]
		return at.IsValid() && !elsewhere
	}
	for name, m := range e.hosts {
		o := m.networks[network]
		if o == nil || o == h || o.key != p.PublicKey || e.sessions[name] == (netip.Addr{}) {
			continue
		}
		i := slices.IndexFunc(o.Peers, func(p mesh.InterfacePeer) bool { return p.PublicKey == h.key })
		return i >= 0 && (finds(h, p.PublicKey, p.Endpoint) || finds(o, h.key, o.Peers[i].Endpoint))
	}
	return false
}

// hostPlan is a host's side of the plan of a change. The input has to be one
// that a real host takes.
func (e *env) hostPlan(ctx context.Context, p core.Principal, host string, a core.ActionRef, input json.RawMessage, _ core.PlanOptions) (core.PlanView, error) {
	what := host + " " + strings.TrimPrefix(a.Name, "wireguard.interface.")
	if h := e.hosts[host]; h.takes > 0 {
		e.mu.Lock()
		h.begun++
		e.mu.Unlock()
		select {
		case <-time.After(h.takes):
		case <-ctx.Done():
			return core.PlanView{}, ctx.Err()
		}
	}
	for _, m := range []core.Module{wireguard.Module(), firewall.Module()} {
		for _, def := range m.Manifest().Actions {
			if def.Ref() == a {
				if err := schema.NewValidator().ValidateInput(def, input); err != nil {
					e.Errorf("%s: %v %+v", what, err, errcode.From(err).Fields)
				}
			}
		}
	}
	var in mesh.InterfaceApplyInput
	if a.Name == "firewall.rules.apply" {
		what = host + " rules"
	} else if err := json.Unmarshal(input, &in); err != nil {
		return core.PlanView{}, err
	} else if in.Cut {
		what = host + " cut"
	}

	e.mu.Lock()
	defer e.mu.Unlock()
	m := e.hosts[host]
	if p.Actor != service || e.sessions[host] == (netip.Addr{}) {
		return core.PlanView{}, errcode.New(errcode.HostOffline, "host is offline")
	}
	if m.refuses != nil {
		if err := m.refuses(what); err != nil {
			return core.PlanView{}, err
		}
	}
	e.plans = append(e.plans, order{host, what, input})
	v := core.PlanView{PlanID: fmt.Sprint(len(e.plans) - 1), HostID: host, Action: a.Name, Version: a.Version}
	if a.Name == "firewall.rules.apply" && m.guard != "" {
		v.Guards = []core.Guard{{ID: "firewall.lockout", Message: m.guard, Overridable: true}}
	}
	return v, nil
}

// hostApply is a host's side of a change.
func (e *env) hostApply(_ context.Context, _ core.Principal, host string, a core.ActionRef, planID string, opts core.ApplyOptions) (core.ChangeView, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	var n int
	if _, err := fmt.Sscan(planID, &n); err != nil || e.plans[n].host != host {
		return core.ChangeView{}, errors.New("no such plan")
	}
	o, m := e.plans[n], e.hosts[host]
	if m.networks == nil {
		m.networks, m.rules = map[string]*held{}, map[string]model.Rule{}
	}
	e.changes = append(e.changes, o.what)
	v := core.ChangeView{ID: planID, State: core.StateCompleted}
	if m.repair != nil {
		v.State, v.Error = core.StateNeedsRepair, m.repair
		return v, nil
	}
	var out any
	switch a.Name {
	case "firewall.rules.apply":
		if v.State = core.StatePending; opts.ConfirmNow {
			v.State = core.StateConfirmed
		}
		out = m.changeRules(e, o.input)
	case "wireguard.interface.remove":
		var in mesh.InterfaceRemoveInput
		if err := json.Unmarshal(o.input, &in); err != nil {
			return v, err
		}
		if h := m.networks[in.Network]; h != nil && h.Name != in.Name {
			e.Errorf("%s drops the network %s, and is told %q", host, h.Name, in.Name)
		}
		delete(m.networks, in.Network)
		out = mesh.InterfaceRemoved{Network: in.Network}
	default:
		var in mesh.InterfaceApplyInput
		if err := json.Unmarshal(o.input, &in); err != nil {
			return v, err
		}
		out = m.apply(host, in)
	}
	v.Output, _ = json.Marshal(out)
	if m.loses == o.what {
		return core.ChangeView{}, errors.New("connection reset by peer")
	}
	return v, nil
}

func (m *kept) apply(host string, in mesh.InterfaceApplyInput) mesh.InterfaceApplied {
	h := m.networks[in.Network]
	if in.Cut {
		before := len(h.Peers)
		h.Peers = slices.DeleteFunc(h.Peers, func(p mesh.InterfacePeer) bool {
			return !slices.ContainsFunc(in.Peers, func(o mesh.InterfacePeer) bool { return o.PublicKey == p.PublicKey })
		})
		if len(h.Peers) < before {
			h.Revision = ""
		}
	} else {
		var key string
		if h != nil && !h.foreign && h.key != in.RetireKey {
			key = h.key
		} else {
			m.made++
			key = controller.Key(fmt.Sprintf("%s %d", host, m.made))
		}
		h = &held{InterfaceApplyInput: in, key: key}
		m.networks[in.Network] = h
	}
	return mesh.InterfaceApplied{Network: in.Network, PublicKey: h.key, Revision: h.Revision}
}

// heldBeside reports whether a rule under another id says the same as r. The
// firewall keeps one of them alone.
func (m *kept) heldBeside(r model.Rule) bool {
	for id, o := range m.rules {
		if o.ID, o.Comment, o.Origin = r.ID, r.Comment, r.Origin; id != r.ID && o == r {
			return true
		}
	}
	return false
}

func (m *kept) changeRules(e *env, input json.RawMessage) firewall.ChangeOutput {
	var in firewall.RulesApplyInput
	if err := json.Unmarshal(input, &in); err != nil {
		e.Error(err)
	}
	for _, r := range in.Add {
		switch old, is := m.rules[r.ID]; {
		case slices.Contains(in.Delete, r.ID), is && (old.ToPort != r.ToPort || old.Family != r.Family), !in.KeepManual:
			e.Errorf("a firewall refuses %+v", in)
		case !m.heldBeside(r):
			r.Comment = in.Label
			if err := r.Validate(); err != nil {
				e.Errorf("a firewall refuses %+v: %v", r, err)
			}
			m.rules[r.ID] = r
		}
	}
	for _, id := range in.Delete {
		delete(m.rules, id)
	}
	return firewall.ChangeOutput{Rules: slices.Collect(maps.Keys(m.rules))}
}

// revoke ends the session of a host for good, and answers where it came from.
func (e *env) revoke(host string) netip.Addr {
	e.Helper()
	from := e.sessions[host]
	delete(e.sessions, host)
	e.sql(`UPDATE core_hosts SET state = 'revoked' WHERE id = ?`, host)
	return from
}

// enroll lets a host that was revoked come back.
func (e *env) enroll(host string, from netip.Addr) {
	e.Helper()
	e.sql(`UPDATE core_hosts SET state = 'enrolled', enrolled_at = ? WHERE id = ?`, e.clock.Now().Format(time.RFC3339Nano), host)
	e.sessions[host] = from
}

// pass runs the service once, ten seconds later, and is what it changed on
// hosts, in order.
func (e *env) pass() []string {
	e.Helper()
	e.clock.Advance(10 * time.Second)
	return e.passNow()
}

func (e *env) passNow() []string {
	e.Helper()
	e.changes = nil
	if changed, err := controller.Pass(e.Context()); err != nil || changed != (len(e.changes) > 0) {
		e.Fatalf("a pass that changed %q reports %t, %v", e.changes, changed, err)
	}
	return e.changes
}

// changed wants the pass to have made exactly these changes, in any order.
func (e *env) changed(what string, got []string, want ...string) {
	e.Helper()
	if got = slices.Sorted(slices.Values(got)); !slices.Equal(got, slices.Sorted(slices.Values(want))) {
		e.Errorf("%s: the pass made the changes %q, want %q", what, got, want)
	}
}

// up has hosts make the network office and be connected.
func (e *env) up(hosts ...string) {
	e.Helper()
	e.create(hosts...)
	e.pass()
	e.pass()
	if got := e.pass(); len(got) > 0 {
		e.Fatalf("the hosts are still changed: %q", got)
	}
	if n := e.office().Network; n.State != "ok" || n.Connected != n.Pairs {
		e.Fatalf("the network is %+v", n)
	}
}

// peersOf are the keys of the peers that the host has in the network office.
func (e *env) peersOf(host string) []string {
	e.Helper()
	var out []string
	for _, p := range e.held(host).Peers {
		out = append(out, p.PublicKey)
	}
	return out
}

// knows wants the host to have the others as peers in the network office, each
// with the key it uses, and nobody else.
func (e *env) knows(host string, others ...string) {
	e.Helper()
	var want []string
	for _, o := range others {
		if e.hosts[o] == nil {
			want = append(want, e.device(o).PublicKey)
			continue
		}
		want = append(want, e.held(o).key)
	}
	if got := e.peersOf(host); !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want))) {
		e.Errorf("%s has %d peers, want %q", host, len(got), others)
	}
}

// has are the kinds of rules of the network office that the host has.
func (e *env) has(host string) string {
	e.Helper()
	id := e.held(host).Network
	var out []string
	for _, kind := range mesh.Kinds {
		if _, is := e.hosts[host].rules[mesh.RuleID(id, kind)]; is {
			out = append(out, kind)
		}
	}
	return strings.Join(out, " ")
}

// notes are the keys that the service told the audit log of.
func (e *env) notes() string {
	e.Helper()
	entries, _, err := e.audit.List(e.Context(), core.AuditQuery{Actor: service, Limit: 100})
	if err != nil {
		e.Fatal(err)
	}
	var out []string
	for _, a := range entries {
		var note struct{ Host, Outcome, Reason string }
		if a.Action != "wireguard.sync" || a.HostID != "" || json.Unmarshal(a.Input, &note) != nil {
			e.Errorf("an audit entry is %+v", a)
		}
		out = append(out, note.Host+" "+note.Outcome+": "+note.Reason)
	}
	slices.Reverse(out)
	return strings.Join(out, "\n")
}
