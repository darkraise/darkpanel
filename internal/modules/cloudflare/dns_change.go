package cloudflare

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/darkraise/darkpanel/internal/controller/cloud"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/modules/cloudflare/records"
)

// nameLockPrefix starts the lock key of a DNS name. A change locks the names it
// touches and not the domain, or it would end the undo of every earlier one.
const nameLockPrefix = "cloudflare.dns:"

// The times of a change. An apply or an undo spends up to gateWait at the gate,
// checkTime behind it and cloud.Timeout on its write. What is left of
// changeTime is for reading back a write without an answer: lookBacks times,
// with lookBackWait between them.
const (
	planTime     = 8 * time.Second
	checkTime    = 15 * time.Second
	changeTime   = 45 * time.Second
	lookBacks    = 3
	lookBackWait = 2 * time.Second
)

func recordSpec(verb, summary string) core.ActionSpec {
	return core.ActionSpec{
		Name: ID + ".record." + verb, Summary: summary, Version: 1, Class: core.ClassCompensable, Side: core.SideController,
		LockKeysFor: recordLockKeys, LockKeyPrefixes: []string{nameLockPrefix},
		Guards: []core.GuardSpec{
			{ID: records.GuardMail, Overridable: true},
			{ID: records.GuardNames, Overridable: true},
			{ID: records.GuardCertificates, Overridable: true},
			{ID: records.GuardOrigin, Overridable: true},
		},
		ApplyTimeout: changeTime, AnswerTimeout: planTime, AdminRecord: true,
	}
}

// recordLockKeys are the names a change touches: the one the record has or
// gets, and with a new name both.
func recordLockKeys(input json.RawMessage) ([]string, error) {
	var in struct {
		Name    string  `json:"name"`
		NewName *string `json:"newName"`
	}
	if err := json.Unmarshal(input, &in); err != nil {
		return nil, err
	}
	keys := []string{nameLockPrefix + records.FoldName(in.Name)}
	if in.NewName != nil {
		keys = append(keys, nameLockPrefix+records.FoldName(*in.NewName))
	}
	return keys, nil
}

func (c cf) recordCreate() core.ActionDef {
	return core.DefineMutating[RecordCreateInput, RecordResult](
		recordSpec("create", "Add a DNS record to a domain of the connected Cloudflare account."), recordCreateHandler{recordHandler{c}})
}

func (c cf) recordUpdate() core.ActionDef {
	return core.DefineMutating[RecordUpdateInput, RecordResult](
		recordSpec("update", "Change a DNS record of a domain of the connected Cloudflare account."), recordUpdateHandler{recordHandler{c}})
}

func (c cf) recordDelete() core.ActionDef {
	return core.DefineMutating[RecordDeleteInput, RecordDeleted](
		recordSpec("delete", "Delete a DNS record of a domain of the connected Cloudflare account."), recordDeleteHandler{recordHandler{c}})
}

type recordCreateHandler struct{ recordHandler }

func (h recordCreateHandler) Plan(ctx context.Context, env core.Env, in RecordCreateInput) (core.PlanOutcome, error) {
	q, err := in.request("<change id>")
	if err != nil {
		return core.PlanOutcome{}, err
	}
	return h.plan(ctx, env, q)
}

func (h recordCreateHandler) Apply(ctx context.Context, env core.Env, in RecordCreateInput) (RecordResult, error) {
	q, err := in.request(env.ChangeID)
	if err != nil {
		return RecordResult{}, err
	}
	d, c, err := h.apply(ctx, env, q)
	if err != nil {
		return RecordResult{}, err
	}
	return d.result(c), nil
}

func (h recordCreateHandler) Verify(ctx context.Context, env core.Env, _ RecordCreateInput, out RecordResult) error {
	return h.verify(ctx, env, out.Record.ID)
}

type recordUpdateHandler struct{ recordHandler }

func (h recordUpdateHandler) Plan(ctx context.Context, env core.Env, in RecordUpdateInput) (core.PlanOutcome, error) {
	return h.plan(ctx, env, in.request())
}

func (h recordUpdateHandler) Apply(ctx context.Context, env core.Env, in RecordUpdateInput) (RecordResult, error) {
	d, c, err := h.apply(ctx, env, in.request())
	if err != nil {
		return RecordResult{}, err
	}
	return d.result(c), nil
}

func (h recordUpdateHandler) Verify(ctx context.Context, env core.Env, _ RecordUpdateInput, out RecordResult) error {
	return h.verify(ctx, env, out.Record.ID)
}

type recordDeleteHandler struct{ recordHandler }

func (h recordDeleteHandler) Plan(ctx context.Context, env core.Env, in RecordDeleteInput) (core.PlanOutcome, error) {
	return h.plan(ctx, env, in.request())
}

func (h recordDeleteHandler) Apply(ctx context.Context, env core.Env, in RecordDeleteInput) (RecordDeleted, error) {
	d, c, err := h.apply(ctx, env, in.request())
	if err != nil {
		return RecordDeleted{}, err
	}
	return RecordDeleted{Zone: d.view(), ID: c.Before.ID, Type: c.Before.Type, Name: c.Before.Name}, nil
}

func (h recordDeleteHandler) Verify(ctx context.Context, env core.Env, _ RecordDeleteInput, out RecordDeleted) error {
	return h.verify(ctx, env, out.ID)
}

// recordRequest is what an input asks for: a change of a record of a domain.
type recordRequest struct {
	zone      string
	quota     bool // the domain gets a record more
	overrides []string
	draft     func(d domain) (records.Change, error) // the change in the domain as it was just read
}

// recordHandler plans, makes and undoes the change of one record.
type recordHandler struct{ c cf }

// read is the domain that q names, as it is now.
func (h recordHandler) read(ctx context.Context, env core.Env, q recordRequest) (*api, domain, error) {
	a, _, err := h.c.connected(ctx, env.DB, env.Sealer, env.Clock)
	if err != nil {
		return nil, domain{}, err
	}
	d, err := readDomain(ctx, env, a, q.zone, q.quota)
	return a, d, err
}

// judge drafts the change that q asks for and checks it against d.
func (q recordRequest) judge(d domain) (records.Change, records.Report, error) {
	var rep records.Report
	c, err := q.draft(d)
	if err == nil {
		rep, err = records.Examine(d.Zone, c)
	}
	if err != nil {
		return c, rep, visibleError(err)
	}
	return c, rep, nil
}

// guards are the guards that the change fails, with the overrides of q.
func (q recordRequest) guards(rep records.Report) []core.Guard {
	list := rep.Guards()
	for i := range list {
		list[i].Message = visible(list[i].Message)
		if slices.Contains(q.overrides, list[i].ID) {
			list[i].OK, list[i].Overridden = true, true
		}
	}
	return list
}

// unchanged reports whether c leaves its record as it is.
func unchanged(c records.Change) bool {
	return c.Before != nil && c.After != nil && c.Before.Same(*c.After)
}

func (h recordHandler) plan(ctx context.Context, env core.Env, q recordRequest) (core.PlanOutcome, error) {
	ctx, cancel := within(ctx, env.Clock, planTime)
	defer cancel()
	_, d, err := h.read(ctx, env, q)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	c, rep, err := q.judge(d)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	out := core.PlanOutcome{Guards: q.guards(rep), StateHash: d.stateHash(c, rep)}
	if !unchanged(c) {
		out.Diff = planLines(c, rep.Notes)
	}
	return out, nil
}

// stateHash changes with every record on the names that c touches, and with
// what the guards say, so that an apply does what the plan showed.
func (d domain) stateHash(c records.Change, rep records.Report) string {
	var onNames, said []string
	for _, r := range d.Records {
		if c.Before != nil && r.Name == c.Before.Name || c.After != nil && r.Name == c.After.Name {
			onNames = append(onNames, r.ID+" "+r.ModifiedOn.Format(time.RFC3339Nano))
		}
	}
	slices.Sort(onNames)
	for _, f := range rep.Findings {
		said = append(said, f.Message)
	}
	return tunnelStateHash(d.id, onNames, said)
}

// planLines say what c does, with the record itself in the first line.
func planLines(c records.Change, notes []string) []core.DiffLine {
	var list []core.DiffLine
	add := func(op, text string) { list = append(list, core.DiffLine{Op: op, Text: visible(text)}) }
	from, to := c.Before, c.After
	switch {
	case from == nil:
		add("+", recordLine(*to))
		plain := *to
		plain.TTL, plain.Comment = 1, ""
		from = &plain
	case to == nil:
		add("-", recordLine(*from))
		to = from
	default:
		add(" ", recordLine(*from))
	}
	for _, x := range records.Differences(from.State(), to.State()) {
		if c.Before != nil && x.From != "" {
			add("-", x.Field+" "+x.From)
		}
		if x.To != "" {
			add("+", x.Field+" "+x.To)
		}
	}
	for _, n := range notes {
		add(" ", n)
	}
	return list
}

// recordLine is a record in one line, such as
// "A www.example.com -> 203.0.113.10, proxied".
func recordLine(r records.Record) string {
	value := r.Value()
	if r.Type == "TXT" {
		value = records.ShowText(value)
	}
	if r.Priority != nil {
		value = strconv.Itoa(*r.Priority) + " " + value
	}
	if r.Proxied {
		value += ", proxied"
	}
	return r.Type + " " + r.Name + " -> " + value
}

// visible writes the characters that a reader does not see, or that turn the
// direction of a text, as \u202e. Whoever may edit a domain can put them there.
func visible(s string) string {
	if !strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if unicode.IsPrint(r) {
			b.WriteRune(r)
			continue
		}
		b.WriteString(strings.Trim(strconv.QuoteRuneToASCII(r), "'"))
	}
	return b.String()
}

// visibleError is a refusal in visible characters.
func visibleError(err error) error {
	e := *errcode.From(err)
	e.Detail, e.Fields = visible(e.Detail), slices.Clone(e.Fields)
	for i := range e.Fields {
		e.Fields[i].Message = visible(e.Fields[i].Message)
	}
	return &e
}

// apply checks the change that q asks for once more and makes it, both behind
// the gate. It answers the domain as it was and the change with the record that
// Cloudflare stored; one that changes nothing writes nothing, and leaves the
// changes before it as they can be undone.
func (h recordHandler) apply(ctx context.Context, env core.Env, q recordRequest) (domain, records.Change, error) {
	// The engine ends a change that reaches changeTime with an error of its own,
	// which does not say that an answer is missing.
	ctx, cancel := within(ctx, env.Clock, changeTime-time.Second)
	defer cancel()
	leave, err := h.c.gate.enter(ctx, env.Clock)
	if err != nil {
		return domain{}, records.Change{}, err
	}
	defer leave()
	a, d, c, err := h.check(ctx, env, q)
	if err == nil && unchanged(c) {
		err = lifecycle.KeepUndoWindow(ctx, env.DB, env.ChangeID)
	}
	if err != nil || unchanged(c) {
		return d, c, err
	}
	eff := d.effect(c, env.ChangeID)
	seq, err := env.Effects.Intend(ctx, eff, nil)
	if err != nil {
		return d, c, err
	}
	stored, err := h.write(ctx, env, a, d.zone(), c, eff, eff.After.State)
	if err != nil {
		return d, c, hostnameWriteFailed(ctx, env, seq, eff.Resource, err)
	}
	resource, post := eff.Resource, core.StateDoc{State: json.RawMessage("null")}
	if stored != nil {
		resource, post = recordResource(d.id, stored.ID), recordDoc(*stored)
		if c.Before == nil {
			d.origin[stored.ID] = env.ChangeID
		}
	}
	c.After = stored
	return d, c, env.Effects.Made(ctx, seq, resource, post)
}

// check does the work of the plan on fresh answers. The engine has just made
// that plan again, so whatever differs came after it, and ends the change: it
// does only what the plan showed, and a tick is given for nothing else.
func (h recordHandler) check(ctx context.Context, env core.Env, q recordRequest) (*api, domain, records.Change, error) {
	since := func(err error) error {
		return errcode.Wrap(errcode.PlanStateChanged, err, "the domain changed since the plan: "+errcode.From(err).Detail)
	}
	ctx, cancel := within(ctx, env.Clock, checkTime)
	defer cancel()
	a, d, err := h.read(ctx, env, q)
	if err != nil {
		return nil, domain{}, records.Change{}, err
	}
	c, rep, err := q.judge(d)
	if err != nil {
		return nil, d, c, since(err)
	}
	for _, g := range q.guards(rep) {
		if !g.OK {
			return nil, d, c, since(errcode.New(errcode.PlanGuardFailed, g.Message))
		}
	}
	planned, err := plannedState(ctx, env)
	if err == nil && planned != d.stateHash(c, rep) {
		err = errcode.New(errcode.PlanStateChanged, "the domain changed since the plan; plan again")
	}
	return a, d, c, err
}

// plannedState is the state hash of the plan that the change of env applies.
func plannedState(ctx context.Context, env core.Env) (hash string, err error) {
	err = env.DB.Read().QueryRowContext(ctx, `SELECT p.state_hash FROM core_changes c JOIN core_plans p ON p.id = c.plan_id WHERE c.id = ?`,
		env.ChangeID).Scan(&hash)
	if err != nil {
		return "", fmt.Errorf("cloudflare: read the plan of change %s: %w", env.ChangeID, err)
	}
	return hash, nil
}

// write makes c in z and answers the record as Cloudflare stored it, nil for a
// deletion. A write without an answer is never repeated: write looks for the
// record of e, and once that has the state want, the write was carried out. Its
// error is definite when it was not, and otherwise nobody knows.
func (h recordHandler) write(ctx context.Context, env core.Env, a *api, z Zone, c records.Change, e core.Effect, want json.RawMessage) (*records.Record, error) {
	stored, err := send(ctx, env, a, z, c)
	a.noteCapability(ctx, env, capDNSWrite, z, err)
	if err == nil || core.IsDefinite(err) {
		return stored, err
	}
	// The client sends a deletion again by itself: the last attempt can be
	// refused while an earlier one got no answer.
	refused := attemptRefused(recordsPath(z.ID), err)
	for i := range lookBacks {
		if i > 0 && h.c.pause(ctx, env.Clock, lookBackWait) != nil {
			break
		}
		obs, lost := h.Observe(ctx, env, e)
		switch {
		case lost != nil:
		case tunnelSameJSON(obs.Current.State, want):
			if !refused {
				a.noteCapability(ctx, env, capDNSWrite, z, nil)
			}
			return answered(obs.Current)
		case refused:
			return nil, core.Definite(err)
		}
	}
	return nil, errcode.Wrap(errcode.CloudUncertainOutcome, err, "Cloudflare did not say whether it stored the change")
}

// send sends the one request that makes c. A record that is gone already is
// deleted.
func send(ctx context.Context, env core.Env, a *api, z Zone, c records.Change) (*records.Record, error) {
	ctx, cancel := within(ctx, env.Clock, cloud.Timeout)
	defer cancel()
	var stored records.Record
	var err error
	switch {
	case c.Before == nil:
		stored, err = a.CreateRecord(ctx, z, *c.After)
	case c.After != nil:
		stored, err = a.PatchRecord(ctx, z, *c.Before, *c.After)
	default:
		if err = a.DeleteRecord(ctx, z, *c.Before); recordGone(err) {
			err = nil
		}
		return nil, err
	}
	return &stored, err
}

// zone names d in a request.
func (d domain) zone() Zone { return Zone{ID: d.id, Name: d.Name} }

// result is the output of a change that left the record c.After in d.
func (d domain) result(c records.Change) RecordResult {
	d.Zone = d.With(c)
	return RecordResult{Zone: d.view(), Record: d.views(func(r records.Record) bool { return r.ID == c.After.ID })[0]}
}

// undoBasis is what the undo of a change may find: the keys of the guards that
// it fails right after the change, also when a name in use holds it off then,
// and the ids of the records that stand beside the one it puts back. What it
// finds besides came later and refuses it.
type undoBasis struct {
	Hits   []string `json:"hits"`
	Beside []string `json:"beside"`
}

// basis is the undoBasis of c in d.
func (d domain) basis(c records.Change) json.RawMessage {
	back := d.Reverse(c)
	// Marshalling a struct of strings cannot fail.
	doc, _ := json.Marshal(undoBasis{Hits: records.Hits(d.With(c), back), Beside: append([]string{}, back.Beside...)})
	return doc
}

// recordDoc is the state document of a record. Its version is the whole answer
// of Cloudflare, from which an undo writes the record as it was.
func recordDoc(r records.Record) core.StateDoc {
	return core.StateDoc{State: r.State(), Version: r.Raw}
}

// effect is the effect of c in d. Its After has the undoBasis as its version.
func (d domain) effect(c records.Change, changeID string) core.Effect {
	after := core.StateDoc{State: json.RawMessage("null"), Version: d.basis(c)}
	if c.After != nil {
		after.State = c.After.State()
	}
	var eff core.Effect
	switch {
	case c.Before == nil:
		id := recoveryID(d.id, *c.After, hostnameMarker(changeID))
		eff = cloudEffect(core.EffectCreate, recordNoun+"?"+id.Value, nil)
		eff.Recovery = id
	case c.After == nil:
		_, marker := d.comment(*c.Before)
		eff = cloudEffect(core.EffectDelete, recordResource(d.id, c.Before.ID), nil)
		eff.Before, eff.InverseRecovery = recordDoc(*c.Before), recoveryID(d.id, *c.Before, marker)
	default:
		eff = cloudEffect(core.EffectModify, recordResource(d.id, c.Before.ID), nil)
		eff.Before = recordDoc(*c.Before)
	}
	eff.After = &after
	return eff
}

// recoveryID finds the record r of a zone after a creation without an answer:
// by its kind and name, and then by the marker in its comment or, when that has
// no room for it, by its value.
func recoveryID(zoneID string, r records.Record, marker string) *core.RecoveryID {
	tag := valueTag(r)
	if marker != "" && hasMarker(r, marker) {
		tag = marker
	}
	return &core.RecoveryID{Kind: "marker", Value: strings.Join([]string{zoneID, r.Type, r.Name, tag}, "/")}
}

// valueTag stands for the priority and the value of r in a recovery id. No
// marker begins with "=".
func valueTag(r records.Record) string {
	priority := ""
	if r.Priority != nil {
		priority = strconv.Itoa(*r.Priority)
	}
	sum := sha256.Sum256([]byte(priority + " " + r.Value()))
	return "=" + hex.EncodeToString(sum[:])
}

// verify compares the record that was asked for with the one Cloudflare
// answered. Both are in the journal, so it asks nobody. id is the record in the
// change's output: with one and without an effect there was nothing to write.
// After a restart it is "", and without an effect the change did not get that
// far.
func (h recordHandler) verify(ctx context.Context, env core.Env, id string) error {
	effects, err := env.Effects.List(ctx)
	if err != nil {
		return err
	}
	for _, e := range effects {
		switch e.State {
		case core.EffectSkipped:
		case core.EffectMade:
			var wrong []string
			for _, x := range records.Differences(e.After.State, e.Post.State) {
				wrong = append(wrong, x.Field+" "+cmp.Or(x.To, "none")+", not "+cmp.Or(x.From, "none"))
			}
			if len(wrong) > 0 {
				return errcode.New(errcode.CloudConflict, visible("Cloudflare stored the record differently: "+strings.Join(wrong, "; ")))
			}
			return nil
		default:
			return errcode.New(errcode.CloudUncertainOutcome, "the change does not say whether the record was written")
		}
	}
	if id == "" {
		return errcode.New(errcode.CloudConflict, "nothing was written at Cloudflare")
	}
	return nil
}
