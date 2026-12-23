package controller

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/firewall"
	"github.com/darkraise/darkpanel/internal/modules/firewall/model"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
)

const (
	firstWait   = time.Hour // after a host refused what it was told, doubling up to longestWait
	longestWait = 24 * time.Hour
)

var (
	refApply  = core.ActionRef{Name: moduleID + ".interface.apply", Version: 1}
	refRemove = core.ActionRef{Name: moduleID + ".interface.remove", Version: 1}
	refRules  = core.ActionRef{Name: "firewall.rules.apply", Version: 1}
)

// waits reports whether m is not to be told the revision again yet.
func (m *member) waits(revision string, now time.Time) bool {
	return m.tried == revision && now.Before(m.retryAt)
}

// retryAfter is when a host is told again after so many failures.
func retryAfter(failures int, now time.Time) time.Time {
	return now.Add(min(firstWait<<min(failures-1, 5), longestWait))
}

// transient reports whether err says nothing against the change itself: the host
// was not there or was busy, or its answer was lost. The next pass tries again.
func transient(err error) bool {
	var e *errcode.Error
	if !errors.As(err, &e) {
		return true
	}
	switch e.Code {
	case errcode.HostOffline, errcode.LockHeld, errcode.ChangeBusy, errcode.PlanStateChanged, errcode.ModuleUnavailable, errcode.WireGuardAgentsUnknown:
		return true
	}
	return false
}

func failureOf(err error) failure {
	e := errcode.From(err)
	return failure{Code: e.Code, Detail: cmp.Or(brief(e.Detail), e.Code.Title())}
}

// change plans an action on a host and applies the plan, confirmed at once:
// nobody is there to do it. It overrides no guard.
func (p *pass) change(ctx context.Context, hostID string, ref core.ActionRef, in, out any) error {
	ctx, cancel := context.WithTimeout(ctx, changeTime)
	defer cancel()
	raw, err := json.Marshal(in)
	if err != nil {
		return fmt.Errorf("wireguard: encode the input of %s: %w", ref, err)
	}
	plan, err := p.Dispatch.Plan(ctx, syncPrincipal, hostID, ref, raw, core.PlanOptions{})
	if err != nil {
		return err
	}
	for _, g := range plan.Guards {
		if !g.OK {
			return errcode.New(errcode.PlanGuardFailed, g.Message)
		}
	}
	p.touched.Store(true)
	v, err := p.Dispatch.Apply(ctx, syncPrincipal, hostID, ref, plan.PlanID, core.ApplyOptions{ConfirmNow: true})
	switch {
	case err != nil:
		return err
	case v.State != core.StateCompleted && v.State != core.StateConfirmed && v.Error != nil:
		return errcode.New(errcode.Code(v.Error.Code), v.Error.Message)
	case v.State != core.StateCompleted && v.State != core.StateConfirmed:
		return fmt.Errorf("wireguard: the change %s is %s", v.ID, v.State)
	}
	if err := json.Unmarshal(v.Output, out); err != nil {
		return fmt.Errorf("wireguard: read the output of %s: %w", ref, err)
	}
	return nil
}

// step is a part of a pass: the hosts that take part, and whether they have to
// let go of somebody.
type step struct {
	takes func(n *network, m *member, t *task) bool // it may add to t
	cuts  bool
}

// job is what one host is told of one network.
type job struct {
	seat
	name  string // of the network
	task  task
	waits bool // it refused this lately
}

// tell has the hosts of a step told what they lack, and asks those anew that
// did not take it. One host gets one change after the other.
func (p *pass) tell(ctx context.Context, step step) error {
	f, err := read(ctx, p.DB.Read(), everything)
	if err != nil {
		return err
	}
	jobs := map[string][]job{}
	for _, n := range f.networks {
		for _, m := range n.members {
			r, there := p.said[m.id]
			j := job{seat: seat{n.id, m.id}, name: n.name, task: n.task(m)}
			j.waits = m.waits(j.task.want.Revision, r.at)
			if there && p.told[j.seat].want.Revision != j.task.want.Revision && step.takes(n, m, &j.task) && (step.cuts || !j.waits) {
				jobs[m.id] = append(jobs[m.id], j)
			}
		}
	}
	hosts := slices.DeleteFunc(f.hosts, func(h host) bool { return jobs[h.id] == nil })
	unsure := make([]bool, len(hosts))
	sideBySide(hostsAtOnce, hosts, func(i int, h host) {
		for _, j := range jobs[h.id] {
			if ctx.Err() != nil {
				return
			}
			if err := p.push(ctx, j, step.cuts); err != nil {
				unsure[i] = true
				p.Log.Warn("wireguard: a host did not take its part of a network", "host", h.id, "network", j.name, "error", err)
			}
		}
	})
	for _, all := range jobs {
		for _, j := range all {
			p.told[j.seat] = j.task
		}
	}
	again := make([]host, 0, len(hosts))
	for i, h := range hosts {
		if unsure[i] {
			again = append(again, h)
		}
	}
	if len(again) == 0 {
		return nil
	}
	return p.look(ctx, again)
}

// result is what became of a push.
type result struct {
	rules, iface error // nil also when nothing was to be changed
	placed       firewall.ChangeOutput
	holds        mesh.InterfaceApplied
}

// push tells a host its part of a network by at most two changes: the rules of
// its firewall, so that the port is open when the others come, and its
// interface. A host that has to let go of somebody does that first, and when it
// does not take the rest, that alone.
func (p *pass) push(ctx context.Context, j job, cuts bool) error {
	if cuts && j.waits {
		return p.cut(ctx, j)
	}
	if there, err := p.begin(ctx, j); err != nil || !there {
		return err
	}
	var r result
	rules := func() {
		if j.task.rules != nil {
			r.rules = p.change(ctx, j.host, refRules, j.task.rules, &r.placed)
		}
	}
	if !cuts {
		rules()
	}
	if j.task.iface {
		r.iface = p.change(ctx, j.host, refApply, j.task.want, &r.holds)
	}
	var cut error
	if cuts {
		if r.iface != nil && !transient(r.iface) {
			cut = p.cut(ctx, j)
		}
		rules()
	}
	return errors.Join(r.rules, r.iface, cut, p.update(ctx, j.seat, func(n *network, m *member, now time.Time) []keyNote { return n.settle(m, j.task, r, now) }))
}

// begin notes what j sends before it is sent, so that the host is not taken for
// a restored one when it answers that and the controller stopped meanwhile. It
// ends a wait, and counts failures anew when something else is wanted by now.
// begin reports whether the host is still in the network.
func (p *pass) begin(ctx context.Context, j job) (there bool, err error) {
	err = p.DB.Write(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE wireguard_members SET failures = iif(tried = ?1, failures, 0), tried = ?1, pushed_at = ?2, retry_at = 0
			WHERE network_id = ?3 AND host_id = ?4`,
			j.task.want.Revision, p.Clock.Now().Unix(), j.network, j.host)
		if err != nil {
			return fmt.Errorf("wireguard: note a change: %w", err)
		}
		n, err := res.RowsAffected()
		there = n > 0
		return err
	})
	return there, err
}

// cut only takes the peers away that a host must not have.
func (p *pass) cut(ctx context.Context, j job) error {
	in, out := j.task.want, mesh.InterfaceApplied{}
	in.Cut = true
	if err := p.change(ctx, j.host, refApply, in, &out); err != nil {
		return err
	}
	return p.update(ctx, j.seat, func(_ *network, m *member, _ time.Time) []keyNote {
		if m.observed.Status != nil && out.Revision == "" {
			m.observed.Status.Revision = ""
		}
		m.observed.Peers = slices.DeleteFunc(m.observed.Peers, func(p observedPeer) bool { return !j.task.keeps(p.PublicKey) })
		return nil
	})
}

// update has change work on what is stored of a host in a network, as long as it
// is there, also when the pass is over.
func (p *pass) update(ctx context.Context, at seat, change func(n *network, m *member, now time.Time) []keyNote) error {
	ctx = context.WithoutCancel(ctx)
	var notes []keyNote
	err := p.DB.Write(ctx, func(tx *sql.Tx) error {
		f, err := read(ctx, tx, "n.id = ?", at.network)
		if err != nil || len(f.networks) == 0 || f.networks[0].member(at.host) == nil {
			return err
		}
		n := f.networks[0]
		m := n.member(at.host)
		notes = change(n, m, p.Clock.Now())
		return m.write(ctx, tx, n.id)
	})
	if err == nil {
		p.audit(ctx, notes)
	}
	return err
}

// settle keeps what became of telling m the task t.
func (n *network) settle(m *member, t task, r result, now time.Time) (notes []keyNote) {
	rules, failed, lost := n.held(m), false, false
	switch {
	case t.rules == nil:
	case r.rules == nil:
		m.rulesError, rules = failure{}, n.placed(m, t.rules, r.placed.Rules)
	case failureOf(r.rules).noFirewall():
		m.rulesError = failureOf(r.rules)
	case transient(r.rules):
		lost = true
	default:
		m.rulesError, failed = failureOf(r.rules), true
	}
	if m.observed.Status != nil {
		m.observed.Status.Rules = rules
	}
	switch {
	case !t.iface:
	case r.iface == nil:
		// One that was like this before is changed by somebody else too. That
		// may go on, so it counts for the wait.
		failed = failed || m.confirmed == t.want.Revision
		m.confirmed, m.pushError = t.want.Revision, failure{}
		m.took(t.want, r.holds.PublicKey, rules)
		notes = n.settleKey(m, t.newKey, now)
		failed = failed || m.observed.Status.PublicKey == m.renewFrom
	case transient(r.iface):
		lost = true
	default:
		m.pushError, failed = failureOf(r.iface), true
	}
	if failed && !lost {
		m.failures++
		m.retryAt = retryAfter(m.failures, now)
	}
	return notes
}

// placed is how m holds the rules of n after the change in, which ended with the
// rules of these ids in place.
func (n *network) placed(m *member, in *firewall.RulesApplyInput, ids []string) mesh.RuleStates {
	rules := n.held(m)
	for kind, is := range map[string]*string{mesh.KindPort: &rules.Port, mesh.KindHosts: &rules.Hosts, mesh.KindDevices: &rules.Devices} {
		id := mesh.RuleID(n.id, kind)
		switch {
		case slices.Contains(in.Delete, id):
			*is = mesh.RuleMissing
			m.rulesPlaced = slices.DeleteFunc(m.rulesPlaced, func(k string) bool { return k == kind })
		case !slices.ContainsFunc(in.Add, func(r model.Rule) bool { return r.ID == id }):
		case slices.Contains(ids, id):
			*is = mesh.RuleHeld
			m.rulesPlaced = append(m.rulesPlaced, kind)
		default: // a person has made one with the same content
			*is = mesh.RuleOther
		}
	}
	m.observed.Strays = nil
	return rules
}

// took notes that m holds in now, with that key. Its change ended only when it
// had read that back, so this is as good as an answer.
func (m *member) took(in mesh.InterfaceApplyInput, key string, rules mesh.RuleStates) {
	before := m.observed.status()
	m.observed.Status = &mesh.NetworkStatus{Network: in.Network, Revision: in.Revision, PublicKey: publicKey(key), Address: in.Address, Port: in.Port, MTU: in.MTU,
		State: mesh.InterfaceUp, BootUnit: true, HasUnit: true, PathMTU: before.PathMTU, PortOpen: before.PortOpen, Rules: rules}
	peers := make([]observedPeer, len(in.Peers))
	for i, p := range in.Peers {
		if peers[i] = m.observed.peer(p.PublicKey); peers[i].PublicKey == "" {
			peers[i] = observedPeer{PublicKey: p.PublicKey, Endpoint: p.Endpoint}
		}
	}
	m.observed.Peers = peers
}

// takeDown has hosts drop the networks that they are no longer in: the
// interface, then the rules, then the note of it.
func (p *pass) takeDown(ctx context.Context) error {
	f, err := read(ctx, p.DB.Read(), "FALSE")
	if err != nil {
		return err
	}
	removals := map[string][]removal{}
	for _, r := range f.removals {
		if said, there := p.said[r.id]; there && !said.at.Before(r.retryAt) {
			removals[r.id] = append(removals[r.id], r)
		}
	}
	hosts := slices.DeleteFunc(f.hosts, func(h host) bool { return removals[h.id] == nil })
	sideBySide(hostsAtOnce, hosts, func(_ int, h host) {
		for _, r := range removals[h.id] {
			if ctx.Err() != nil {
				return
			}
			err := p.drop(ctx, r)
			if err != nil {
				p.Log.Warn("wireguard: a host did not drop a network", "host", h.id, "network", r.name, "error", err)
			}
			if err := p.dropped(ctx, r, err); err != nil {
				p.Log.Error("wireguard: store what became of a removal", "host", h.id, "network", r.name, "error", err)
			}
		}
	})
	return nil
}

func (p *pass) drop(ctx context.Context, r removal) error {
	if err := p.change(ctx, r.id, refRemove, mesh.InterfaceRemoveInput{Network: r.network, Name: r.name}, &mesh.InterfaceRemoved{}); err != nil {
		return err
	}
	if r.noFirewall || !p.said[r.id].Firewall.Installed {
		return nil
	}
	in := firewall.RulesApplyInput{Label: mesh.RuleLabel(r.name)}
	for _, kind := range mesh.Kinds {
		in.Delete = append(in.Delete, mesh.RuleID(r.network, kind))
	}
	err := p.change(ctx, r.id, refRules, in, &firewall.ChangeOutput{})
	if err != nil && failureOf(err).noFirewall() {
		return nil
	}
	return err
}

// dropped stores what became of the removal r.
func (p *pass) dropped(ctx context.Context, r removal, err error) error {
	ctx = context.WithoutCancel(ctx)
	switch {
	case err == nil:
		return p.DB.Write(ctx, func(tx *sql.Tx) error {
			return exec(ctx, tx, "end a removal", `DELETE FROM wireguard_removals WHERE host_id = ? AND network_id = ?`, r.id, r.network)
		})
	case transient(err):
		return nil
	}
	return p.DB.Write(ctx, func(tx *sql.Tx) error {
		return exec(ctx, tx, "store why a removal failed", `UPDATE wireguard_removals SET error = ?, failures = ?, retry_at = ? WHERE host_id = ? AND network_id = ?`,
			failureOf(err).text(), r.failures+1, unix(retryAfter(r.failures+1, p.Clock.Now())), r.id, r.network)
	})
}
