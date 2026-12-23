package cloudflare

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/controller/cloud/cloudfake"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/core/schema"
	"github.com/darkraise/darkpanel/internal/modules/cloudflare/fake"
	"github.com/darkraise/darkpanel/internal/modules/cloudflare/records"
)

// dnsRig is a controller with every action of the module. Its Cloudflare
// account is the fake, which holds the domain example.com.
type dnsRig struct {
	*testing.T
	h     *cfHost
	srv   *fake.Server
	c     cf
	eng   *lifecycle.Engine
	names *dnsNames
	zone  string // the id of example.com
}

// dnsNames answers the names in use that a test sets.
type dnsNames struct {
	mu    sync.Mutex
	used  core.UsedNames
	asked chan struct{} // closed by the next question, which then hangs; nil answers
}

func (n *dnsNames) InUse(ctx context.Context) core.UsedNames {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.asked == nil {
		return n.used
	}
	close(n.asked)
	n.asked = nil
	<-ctx.Done()
	return core.UsedNames{Unread: []string{"the DERP module"}}
}

// hang makes the next question wait until its context ends, as a database
// does that answers too late.
func (n *dnsNames) hang() (asked <-chan struct{}) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.asked = make(chan struct{})
	return n.asked
}

func (n *dnsNames) set(used core.UsedNames) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.used = used
}

func newDNSRig(t *testing.T) *dnsRig {
	t.Helper()
	r := &dnsRig{T: t, h: newCFHost(t), srv: fake.New(t), names: &dnsNames{}}
	r.c = cfWith(r.srv)
	acConnect(t, r.h, r.srv)
	r.zone = r.srv.AddZone("example.com")
	r.boot()
	return r
}

// boot starts the controller's engine. A second time it is that of the process
// that follows the first one. A test can edit the actions of one process.
func (r *dnsRig) boot(edit ...func(*core.ActionDef)) {
	r.Helper()
	actions := r.c.actions()
	for i := range actions {
		for _, e := range edit {
			e(&actions[i])
		}
	}
	reg, err := core.NewRegistry(acModule{actions})
	if err != nil {
		r.Fatal(err)
	}
	r.eng, err = lifecycle.New(lifecycle.Config{
		Side: core.SideController, Registry: reg, Validator: schema.NewValidator(), Journal: &coretest.MemJournal{}, Redact: schema.Redact,
		Base: core.Env{DB: r.h.db, Sealer: coretest.Sealer{}, Clock: r.h.clock, Log: slog.New(slog.DiscardHandler), Names: r.names},
	})
	if err != nil {
		r.Fatal(err)
	}
	r.Cleanup(r.eng.Close)
}

// add stores records in example.com and answers their ids.
func (r *dnsRig) add(list ...fake.Record) []string {
	var ids []string
	for _, rec := range list {
		ids = append(ids, r.srv.AddRecord(r.zone, rec))
	}
	return ids
}

// elsewhere is another client of the account, which nobody here knows of.
func (r *dnsRig) elsewhere() *api {
	r.Helper()
	a, err := r.c.newAPI(fake.AccountID, []byte(fake.Token), r.h.clock)
	if err != nil {
		r.Fatal(err)
	}
	return a
}

// edit changes a record of example.com as another client does.
func (r *dnsRig) edit(id string, change func(*records.Record)) {
	r.Helper()
	a, z := r.elsewhere(), Zone{ID: r.zone}
	was, err := a.Record(context.Background(), z, id)
	if err != nil {
		r.Fatal(err)
	}
	to := was
	change(&to)
	if _, err := a.PatchRecord(context.Background(), z, was, to); err != nil {
		r.Fatal(err)
	}
}

// path is a request path below the domain example.com.
func (r *dnsRig) path(rest string) string { return "/zones/" + r.zone + rest }

// requests names the requests that the fake got since the first n of them.
func (r *dnsRig) requests(n int) []string {
	var out []string
	for _, req := range r.srv.Cloud().Requests()[n:] {
		out = append(out, req.Method+" "+strings.ReplaceAll(req.Path, r.zone, "{zone}"))
	}
	return out
}

func (r *dnsRig) read(action, input string, out any) error {
	r.Helper()
	raw, err := r.eng.Read(context.Background(), acAdmin, core.ActionRef{Name: action, Version: 1}, json.RawMessage(input))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, out); err != nil {
		r.Fatal(err)
	}
	return nil
}

func (r *dnsRig) mustRead(action, input string, out any) {
	r.Helper()
	if err := r.read(action, input, out); err != nil {
		r.Fatalf("%s %s: %v", action, input, err)
	}
}

// list reads the records of example.com.
func (r *dnsRig) list() RecordList {
	r.Helper()
	var out RecordList
	r.mustRead("cloudflare.record.list", `{"zone":"example.com"}`, &out)
	return out
}

// record is the listed record with the id.
func (r *dnsRig) record(id string) RecordView {
	r.Helper()
	list := r.list().Records
	i := slices.IndexFunc(list, func(v RecordView) bool { return v.ID == id })
	if i < 0 {
		r.Fatalf("no record %s is listed", id)
	}
	return list[i]
}

// down makes Cloudflare fail every attempt of the next request.
func (r *dnsRig) down(method, path string) {
	r.srv.Cloud().Fail(method, r.path(path), cloudfake.Fault{Status: http.StatusServiceUnavailable, Times: 4})
}

// journal stores a change of the module with one effect. A test uses it for
// what no action of the module leaves by itself.
func (r *dnsRig) journal(changeID, action, state string, e core.Effect) {
	r.Helper()
	at := cfT0.Format(storeTimeFormat)
	cfWrite(r.T, r.h.db, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO core_plans (id, host_id, action, version, actor, input_hash, state_hash,
			diff_json, guards_json, confirmation, created_at, expires_at)
			VALUES (?, '', ?, 1, 'user:u1', '', '', '[]', '[]', '', ?, ?)`, "p-"+changeID, action, at, at); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO core_changes (id, plan_id, host_id, action, version, class, compensated_by,
			actor, state, input_json, created_at, updated_at)
			VALUES (?, ?, '', ?, 1, 'compensable', '', 'user:u1', ?, '{}', ?, ?)`, changeID, "p-"+changeID, action, state, at, at); err != nil {
			return err
		}
		before := cmp.Or(string(e.Before.State), "null")
		_, err := tx.ExecContext(ctx, `INSERT INTO core_effects (change_id, seq, kind, resource, local, inverse_local, undo_resource, before_json,
			state, created_at, updated_at) VALUES (?, 1, ?, ?, 0, 0, ?, ?, ?, ?, ?)`,
			changeID, string(e.Kind), e.Resource, e.UndoResource, fmt.Sprintf(`{"state":%s}`, before), string(e.State), at, at)
		return err
	})
}

func dnsCode(err error) errcode.Code {
	if err == nil {
		return ""
	}
	return errcode.From(err).Code
}

// dnsWait fails the test when done is not closed soon.
func dnsWait(t *testing.T, what string, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("%s did not happen", what)
	}
}

// plan plans one of the module's changes. The input is the members of a JSON
// object; zone is example.com unless they name another.
func (r *dnsRig) plan(action, members string) (core.PlanView, error) {
	if !strings.Contains(members, `"zone":`) {
		members = `"zone":"example.com",` + members
	}
	return r.eng.Plan(context.Background(), acAdmin, core.ActionRef{Name: "cloudflare.record." + action, Version: 1},
		json.RawMessage("{"+members+"}"), core.PlanOptions{})
}

func (r *dnsRig) mustPlan(action, members string) core.PlanView {
	r.Helper()
	pv, err := r.plan(action, members)
	if err != nil {
		r.Fatalf("plan %s %s: %v", action, members, err)
	}
	return pv
}

func (r *dnsRig) apply(pv core.PlanView) (core.ChangeView, error) {
	return r.eng.Apply(context.Background(), acAdmin, pv.PlanID, core.ApplyOptions{})
}

// do makes a change, which has to complete.
func (r *dnsRig) do(action, members string) core.ChangeView {
	r.Helper()
	cv, err := r.apply(r.mustPlan(action, members))
	if err != nil || cv.State != core.StateCompleted {
		r.Fatalf("%s %s: %s, %+v, %v", action, members, cv.State, cv.Error, err)
	}
	return cv
}

// applying is an apply that runs beside the test.
type applying struct {
	done chan struct{}
	view core.ChangeView
	err  error
}

func (r *dnsRig) start(pv core.PlanView) *applying {
	a := &applying{done: make(chan struct{})}
	go func() {
		defer close(a.done)
		a.view, a.err = r.apply(pv)
	}()
	return a
}

// toCheck runs an apply or an undo until its check behind the gate, which then
// waits for its records until release is called. What the engine asks before,
// the plan again or whether the undo may start, reads them as usual.
func (r *dnsRig) toCheck(run func()) (release func()) {
	r.Helper()
	_, goOn := r.srv.Cloud().Hold(http.MethodGet, r.path("/dns_records"))
	goOn()
	check, release := r.srv.Cloud().Hold(http.MethodGet, r.path("/dns_records"))
	run()
	dnsWait(r.T, "the check behind the gate", check)
	return release
}

func (r *dnsRig) startToCheck(pv core.PlanView) (a *applying, release func()) {
	r.Helper()
	release = r.toCheck(func() { a = r.start(pv) })
	return a, release
}

// applyChanged applies pv while something changes between the engine's second
// plan and the check behind the gate, so that nothing may be written. It tells
// how the apply ends.
func (r *dnsRig) applyChanged(pv core.PlanView, meanwhile func()) string {
	r.Helper()
	a, release := r.startToCheck(pv)
	meanwhile()
	before := len(r.writes())
	release()
	got := a.end(r.T)
	if more := r.writes()[before:]; len(more) != 0 {
		r.Errorf("wrote %v", more)
	}
	return got
}

// end waits for the apply and tells the state and the error of the change, or
// the error of an apply that made none.
func (a *applying) end(t *testing.T) string {
	t.Helper()
	dnsWait(t, "the end of the apply", a.done)
	return dnsOutcome(a.view, a.err)
}

func dnsOutcome(cv core.ChangeView, err error) string {
	switch {
	case err != nil:
		return errcode.From(err).Error()
	case cv.Error != nil:
		return cv.State + ": " + cv.Error.Code + ": " + cv.Error.Message
	}
	return cv.State
}

// waiting waits until n timers run or a has ended. A change at the gate has
// three: how long its caller waits, how long it may take, and how long it waits
// there.
func (r *dnsRig) waiting(n int, a *applying) {
	r.Helper()
	for end := time.Now().Add(10 * time.Second); r.h.clock.Pending() < n; time.Sleep(time.Millisecond) {
		select {
		case <-a.done:
			return
		default:
		}
		if time.Now().After(end) {
			r.Fatalf("%d timers run, want %d", r.h.clock.Pending(), n)
		}
	}
}

// lose lets the next write at path be carried out without an answer, and takes
// the answers of the reads that look for its outcome as well.
func (r *dnsRig) lose(method, path string) {
	lost := cloudfake.Fault{LoseResponse: true}
	if method == http.MethodDelete {
		lost.Times = 4 // the client sends it again
	}
	r.srv.Cloud().Fail(method, r.path(path), lost)
	r.srv.Cloud().Fail(http.MethodGet, r.path(path), cloudfake.Fault{Status: http.StatusServiceUnavailable, Times: 12})
}

// applyLost applies pv, whose write at path is lost, so the change needs
// repair.
func (r *dnsRig) applyLost(pv core.PlanView, method, path string) core.ChangeView {
	r.Helper()
	a, release := r.startToCheck(pv)
	r.lose(method, path)
	release()
	if got := a.end(r.T); a.view.State != core.StateNeedsRepair {
		r.Fatalf("a lost write: %s", got)
	}
	return a.view
}

// undoLost undoes the change. The write of that at path is lost, so the change
// needs repair.
func (r *dnsRig) undoLost(changeID, method, path string) {
	r.Helper()
	release := r.toCheck(func() {
		if _, err := r.eng.Undo(context.Background(), acAdmin, changeID, nil); err != nil {
			r.Fatal(err)
		}
	})
	r.lose(method, path)
	release()
	if v := r.settled(changeID, core.StateUndoing); v.State != core.StateNeedsRepair {
		r.Fatalf("an undo without an answer: %s", dnsOutcome(v, nil))
	}
}

// unknown plans and applies a change whose write stays unknown.
func (r *dnsRig) unknown(action, members string) core.ChangeView {
	r.Helper()
	cv, err := r.apply(r.mustPlan(action, members))
	if err != nil || cv.State != core.StateNeedsRepair || r.effect(cv.ID).State != core.EffectUnresolved {
		r.Fatalf("a write that stays unknown: %s", dnsOutcome(cv, err))
	}
	return cv
}

// undoUnknown undoes the change, and the write of that stays unknown.
func (r *dnsRig) undoUnknown(changeID string) {
	r.Helper()
	if _, err := r.eng.Undo(context.Background(), acAdmin, changeID, nil); err != nil {
		r.Fatal(err)
	}
	if v := r.settled(changeID, core.StateUndoing); v.State != core.StateNeedsRepair || r.effect(changeID).State != core.EffectUnresolved {
		r.Fatalf("an undo that stays unknown: %s", dnsOutcome(v, nil))
	}
}

// beforeLook runs f when the engine looks for the first time at the record
// that the undo of a deletion made. The look then fails with the error of f.
func (r *dnsRig) beforeLook(f func(id string) error) {
	r.Helper()
	var once sync.Once
	r.boot(func(def *core.ActionDef) {
		observe := def.Handler.Observe
		if def.Spec.Name != "cloudflare.record.delete" {
			return
		}
		def.Handler.Observe = func(ctx context.Context, env core.Env, e core.Effect) (core.Observation, error) {
			var err error
			if _, id, bad := recordOf(e.UndoResource); bad == nil {
				once.Do(func() { err = f(id) })
			}
			if err != nil {
				return core.Observation{}, err
			}
			return observe(ctx, env, e)
		}
	})
}

// resolve settles the one effect of the change once its write can no longer
// come.
func (r *dnsRig) resolve(changeID, resolution string) error {
	r.h.clock.Advance(11 * time.Minute)
	_, err := r.eng.Resolve(context.Background(), acAdmin, changeID, 1, core.ResolveRequest{Resolution: resolution})
	return err
}

// repair repairs the change and gives the state it ends in.
func (r *dnsRig) repair(changeID string) string {
	r.Helper()
	if _, err := r.eng.Repair(context.Background(), acAdmin, changeID, core.RepairRequest{}); err != nil {
		r.Fatal(err)
	}
	return r.settled(changeID, core.StateUndoing, core.StateRecovering).State
}

// until waits for what comes about beside the test.
func (r *dnsRig) until(what string, cond func() bool) {
	r.Helper()
	for end := time.Now().Add(10 * time.Second); !cond(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			r.Fatalf("%s did not happen", what)
		}
	}
}

// onlyChange is the id of the one change that is stored.
func (r *dnsRig) onlyChange() string {
	r.Helper()
	list, err := r.eng.Changes(context.Background(), core.ChangeFilter{})
	if err != nil || len(list) != 1 {
		r.Fatalf("changes %+v, %v; want one", list, err)
	}
	return list[0].ID
}

// settled waits until the change is no longer in one of the states from.
func (r *dnsRig) settled(changeID string, from ...string) core.ChangeView {
	r.Helper()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		v, err := r.eng.Change(context.Background(), changeID)
		if err != nil || time.Now().After(end) {
			r.Fatalf("the change %s: %s, %v", changeID, dnsOutcome(v, nil), err)
		}
		if !slices.Contains(from, v.State) {
			return v
		}
	}
}

// changes counts the stored changes.
func (r *dnsRig) changes() int {
	r.Helper()
	list, err := r.eng.Changes(context.Background(), core.ChangeFilter{})
	if err != nil {
		r.Fatal(err)
	}
	return len(list)
}

// writes are the requests that change something, with their bodies.
func (r *dnsRig) writes() []string {
	var out []string
	for _, req := range r.srv.Cloud().Requests() {
		if req.Method != http.MethodGet {
			out = append(out, strings.TrimSpace(req.Method+" "+strings.ReplaceAll(req.Path, r.zone, "{zone}")+" "+string(req.Body)))
		}
	}
	return out
}

func (r *dnsRig) effect(changeID string) core.EffectView {
	r.Helper()
	list, err := r.eng.Effects(context.Background(), changeID)
	if err != nil || len(list) != 1 {
		r.Fatalf("the change %s has the effects %+v, %v; want one", changeID, list, err)
	}
	return list[0]
}

// lockKeys are the lock keys that a change took.
func (r *dnsRig) lockKeys(changeID string) []string {
	r.Helper()
	keys, err := lifecycle.ChangeLockKeys(context.Background(), r.h.db, changeID)
	if err != nil {
		r.Fatal(err)
	}
	return keys
}

// locks are the lock keys that a change holds.
func (r *dnsRig) locks(changeID string) []string {
	r.Helper()
	rows, err := r.h.db.Read().Query(`SELECT key FROM core_locks WHERE owner = ? ORDER BY key`, changeID)
	if err != nil {
		r.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			r.Fatal(err)
		}
		out = append(out, key)
	}
	if err := rows.Err(); err != nil {
		r.Fatal(err)
	}
	return out
}

func dnsDecode[Out any](t *testing.T, raw json.RawMessage) Out {
	t.Helper()
	var out Out
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
	return out
}
