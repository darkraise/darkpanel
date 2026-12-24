package controller

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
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

// waits reports whether the interface of m is not to be told t yet. A refusal
// holds until something else is wanted. That m has to make a key once more holds
// for whatever is wanted: its new key changes what the others shall hold, so two
// such hosts would end each other's wait again and again.
func (m *member) waits(t task, now time.Time) bool {
	return t.newKey && m.keyError.waits(now) || m.tried == t.want.Revision && m.pushError.waits(now)
}

func (f failure) waits(now time.Time) bool { return now.Before(f.RetryAt) }

// again counts one more time that a host has to be told, and has it wait longer
// each time.
func (f *failure) again(now time.Time) {
	f.Count++
	f.RetryAt = now.Add(min(firstWait<<min(f.Count-1, 5), longestWait))
}

// refused is again, with the reason that the host gave.
func (f *failure) refused(err error, now time.Time) {
	why := failureOf(err)
	f.Code, f.Detail = why.Code, why.Detail
	f.again(now)
}

// told ends the wait of what is told now, or was about something else (anew).
func (f *failure) told(anew, now bool) {
	if anew {
		f.Count = 0
	}
	if anew || now {
		f.RetryAt = time.Time{}
	}
}

// taken forgets the reason, and not how often there was one.
func (f *failure) taken() { f.Code, f.Detail = "", "" }

// forgive ends every wait of m, and counts anew.
func (m *member) forgive() {
	m.pushError, m.rulesError, m.keyError, m.cutError = failure{}, failure{}, failure{}, failure{}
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

// overdue reports whether the host let a change run into its deadline. Nobody
// waits for it a second time in one pass.
func overdue(err error) bool { return err != nil && errcode.From(err).Code == errcode.DeadlineExceeded }

func failureOf(err error) failure {
	e := errcode.From(err)
	return failure{Code: e.Code, Detail: cmp.Or(brief(e.ForEveryone()), e.Code.Title())}
}

// change plans an action on a host and applies the plan, confirmed at once:
// nobody is there to do it. It overrides no guard.
func (p *pass) change(ctx context.Context, hostID string, ref core.ActionRef, in, out any) (err error) {
	service := ctx
	ctx, cancel := context.WithTimeout(ctx, changeTime)
	defer cancel()
	defer func() {
		if err != nil && ctx.Err() != nil && service.Err() == nil {
			err = errcode.Wrap(errcode.DeadlineExceeded, err, "it did not answer within a minute")
		}
	}()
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
		return errcode.Received(errcode.Code(v.Error.Code), v.Error.Message, nil)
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
	name     string // of the network
	task     task
	repeated bool // it has taken this before, so somebody else changes it too
	cut      bool // only to let go of somebody, because it refused the whole lately
}

// job is what a step has to tell m, if anything.
func (p *pass) job(step step, n *network, m *member) (j job, ok bool) {
	r, there := p.said[m.id]
	j = job{seat: seat{n.id, m.id}, name: n.name, task: n.task(m)}
	revision := j.task.want.Revision
	j.repeated = m.confirmed == revision
	if !there || p.told[j.seat].want.Revision == revision || !step.takes(n, m, &j.task) {
		return j, false
	}
	if m.tried == revision && m.rulesError.waits(r.at) {
		j.task.rules = nil
	}
	switch waits := m.waits(j.task, r.at); {
	case waits && step.cuts:
		// Whoever was removed is let go of at once, and also when a host has him
		// again, as from an older image. Only one that goes on so waits.
		j.cut = true
		return j, !j.repeated || !m.cutError.waits(r.at)
	case waits:
		j.task.iface, j.task.newKey = false, false
	}
	return j, j.task.iface || j.task.rules != nil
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
			if j, ok := p.job(step, n, m); ok && !p.occupied(m.id) {
				jobs[m.id] = append(jobs[m.id], j)
				p.told[j.seat] = j.task
			}
		}
	}
	unsure := p.onHosts(slices.DeleteFunc(f.hosts, func(h host) bool { return jobs[h.id] == nil }), func(h host) (sure bool) {
		sure = true
		for _, j := range jobs[h.id] {
			if p.over() {
				break
			}
			if err := p.push(ctx, j, step.cuts); err != nil {
				sure = false
				p.Log.Warn("wireguard: a host did not take its part of a network", "host", h.id, "network", j.name, "error", err)
				if overdue(err) {
					break
				}
			}
		}
		return sure
	})
	if len(unsure) == 0 {
		return nil
	}
	return p.look(ctx, unsure, statusPatience, nil)
}

// onHosts has do change hosts side by side, and answers those that it was not
// sure of. Nobody waits long for a slow host: it goes on by itself, is left
// alone until it is through, and wakes the service then if it took the change,
// because others may wait for that.
func (p *pass) onHosts(hosts []host, do func(h host) (sure bool)) (unsure []host) {
	var mu sync.Mutex
	sideBySide(hostsAtOnce, hosts, func(_ int, h host) {
		if p.over() || !p.occupy(h.id) {
			return
		}
		var sure, alone atomic.Bool
		ended := p.patiently(changePatience, func() {
			sure.Store(do(h))
			p.leave(h.id)
			if alone.Load() && sure.Load() {
				p.wake()
			}
		})
		if !ended {
			alone.Store(true)
		} else if !sure.Load() {
			mu.Lock()
			unsure = append(unsure, h)
			mu.Unlock()
		}
	})
	return unsure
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
	if j.cut {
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
	if j.task.iface = j.task.iface && !overdue(r.rules); j.task.iface {
		r.iface = p.change(ctx, j.host, refApply, j.task.want, &r.holds)
	}
	var cut error
	switch {
	case !cuts:
	case overdue(r.iface):
		j.task.rules = nil
	default:
		if r.iface != nil && !transient(r.iface) {
			cut = p.cut(ctx, j)
		}
		rules()
	}
	return errors.Join(r.rules, r.iface, cut, p.update(ctx, j.seat, func(n *network, m *member, now time.Time) []keyNote { return n.settle(m, j, r, now) }))
}

// begin notes what j sends before it is sent, so that the host is not taken for
// a restored one when it answers that and the controller stopped meanwhile. It
// ends a wait, and counts anew when something else is wanted by now. begin
// reports whether the host is still in the network.
func (p *pass) begin(ctx context.Context, j job) (there bool, err error) {
	err = p.DB.Write(ctx, func(tx *sql.Tx) error {
		var tried string
		var iface, rules failure
		err := tx.QueryRowContext(ctx, `SELECT tried, push_error, rules_error FROM wireguard_members WHERE network_id = ? AND host_id = ?`, j.network, j.host).
			Scan(&tried, document{&iface}, document{&rules})
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("wireguard: read how far a host is: %w", err)
		}
		there = true
		anew := tried != j.task.want.Revision
		iface.told(anew, j.task.iface)
		rules.told(anew, j.task.rules != nil)
		return exec(ctx, tx, "note a change", `UPDATE wireguard_members SET tried = ?, pushed_at = ?, push_error = ?, rules_error = ? WHERE network_id = ? AND host_id = ?`,
			j.task.want.Revision, p.Clock.Now().Unix(), iface.text(), rules.text(), j.network, j.host)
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
	return p.update(ctx, j.seat, func(_ *network, m *member, now time.Time) []keyNote {
		if j.repeated {
			m.cutError.again(now)
		}
		if out.Revision == "" { // it let go of somebody, and the peers that are left are of what is wanted
			m.confirmed = j.task.want.Revision
			if m.observed.Status != nil {
				m.observed.Status.Revision = ""
			}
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

// settle keeps what became of telling m the job j. That somebody else changes
// what m has taken may go on, so it counts for the wait like a refusal.
func (n *network) settle(m *member, j job, r result, now time.Time) (notes []keyNote) {
	t, rules := j.task, n.held(m)
	switch {
	case t.rules == nil:
	case r.rules == nil:
		if j.repeated && m.rulesError.Code == "" && !n.makesRoom(t) {
			m.rulesError.again(now)
		}
		m.rulesError.taken()
		rules = n.placed(m, t.rules, r.placed.Rules)
	case failureOf(r.rules).noFirewall():
		m.rulesError = failureOf(r.rules)
	case !transient(r.rules):
		m.rulesError.refused(r.rules, now)
	}
	if m.observed.Status != nil {
		m.observed.Status.Rules = rules
	}
	switch {
	case !t.iface:
	case r.iface == nil:
		m.took(t.want, r.holds.PublicKey, rules)
		notes = n.settleKey(m, t.newKey, m.pushedAt)
		if m.observed.Status.PublicKey == m.renewFrom { // it goes on with a key that it must not use
			m.keyError.again(now)
		}
		if j.repeated && !t.newKey && m.pushError.Code == "" {
			m.pushError.again(now)
		}
		m.confirmed = t.want.Revision
		m.pushError.taken()
	case !transient(r.iface):
		m.pushError.refused(r.iface, now)
	}
	return notes
}

// makesRoom reports whether t takes a rule away that is wanted with another
// content, which follows in the next pass.
func (n *network) makesRoom(t task) bool {
	return slices.ContainsFunc(t.kinds, func(kind string) bool { return slices.Contains(t.rules.Delete, mesh.RuleID(n.id, kind)) })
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
		if said, there := p.said[r.id]; there && !r.failure.waits(said.at) {
			r.noFirewall = r.noFirewall || !said.Firewall.Installed
			removals[r.id] = append(removals[r.id], r)
		}
	}
	p.onHosts(slices.DeleteFunc(f.hosts, func(h host) bool { return removals[h.id] == nil }), func(h host) (sure bool) {
		sure = true
		for _, r := range removals[h.id] {
			if p.over() {
				break
			}
			failed := p.drop(ctx, r)
			if failed != nil {
				sure = false
				p.Log.Warn("wireguard: a host did not drop a network", "host", h.id, "network", r.name, "error", failed)
			}
			if err := p.endRemoval(ctx, r, failed); err != nil {
				p.Log.Error("wireguard: store what became of a removal", "host", h.id, "network", r.name, "error", err)
			}
			if overdue(failed) {
				break
			}
		}
		return sure
	})
	return nil
}

func (p *pass) drop(ctx context.Context, r removal) error {
	if err := p.change(ctx, r.id, refRemove, mesh.InterfaceRemoveInput{Network: r.network, Name: r.name}, &mesh.InterfaceRemoved{}); err != nil {
		return err
	}
	if r.noFirewall {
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

// endRemoval stores what became of the removal r.
func (p *pass) endRemoval(ctx context.Context, r removal, err error) error {
	ctx = context.WithoutCancel(ctx)
	switch {
	case err == nil:
		p.dropped(seat{r.network, r.id}, p.Clock.Now())
		return p.DB.Write(ctx, func(tx *sql.Tx) error {
			return exec(ctx, tx, "end a removal", `DELETE FROM wireguard_removals WHERE host_id = ? AND network_id = ?`, r.id, r.network)
		})
	case transient(err):
		return nil
	}
	r.failure.refused(err, p.Clock.Now())
	return p.DB.Write(ctx, func(tx *sql.Tx) error {
		return exec(ctx, tx, "store why a removal failed", `UPDATE wireguard_removals SET error = ? WHERE host_id = ? AND network_id = ?`, r.failure.text(), r.id, r.network)
	})
}
