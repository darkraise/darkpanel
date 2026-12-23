package headscale

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/headscale/hsapi"
)

// Each change locks the object that it changes and no other, so that it ends nobody else's undo.
const (
	userLock   = ID + ".user:"
	nodeLock   = ID + ".node:"
	codeLock   = ID + ".code:"
	keyLock    = ID + ".key:"
	policyLock = ID + ".policy"
)

// maxListed is how many entries a read lists.
const maxListed = 1000

// listed is the part of a list that a read answers, and whether that is not all.
func listed[T any](list []T) ([]T, bool) {
	return append([]T{}, list[:min(len(list), maxListed)]...), len(list) > maxListed
}

func reading(name, summary string) core.ActionSpec {
	return core.ActionSpec{Name: ID + "." + name, Summary: summary, Version: 1, Side: core.SideAgent, MinScope: core.ScopeAdmin}
}

// changing completes the declaration s of a change of what the server holds.
func changing(name, summary string, class core.Class, s core.ActionSpec) core.ActionSpec {
	s.Name, s.Summary, s.Version, s.Class, s.Side = ID+"."+name, summary, 1, class, core.SideAgent
	s.MinScope, s.AdminRecord = core.ScopeAdmin, true
	return s
}

// locking gives an action the lock keys that keys computes from its input, each with one of the prefixes.
func locking[In any](s core.ActionSpec, keys func(In) []string, prefixes ...string) core.ActionSpec {
	s.LockKeyPrefixes = prefixes
	s.LockKeysFor = func(raw json.RawMessage) ([]string, error) {
		var in In
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, fmt.Errorf("headscale: read the input: %w", err)
		}
		return keys(in), nil
	}
	return s
}

// hashOf is the SHA-256 of a text in hexadecimal digits, of which a lock key has the first 16.
func hashOf(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func digest(text string) string { return hashOf(text)[:16] }

// refuseAt is refuse with the field of the input that the refusal is about.
func refuseAt(code errcode.Code, field, format string, args ...any) error {
	message := fmt.Sprintf(format, args...)
	return &errcode.Error{Code: code, Detail: message, Fields: []errcode.FieldError{{Path: field, Message: message}}}
}

// quantity is a number of things in words, such as "2 devices".
func quantity(n int, noun string) string {
	if n != 1 {
		noun += "s"
	}
	return strconv.Itoa(n) + " " + noun
}

// ask makes one call to the server of this host and puts a failure into words.
func ask[T any](ctx context.Context, env core.Env, m module, call func(context.Context, hsapi.API) (T, error)) (T, error) {
	r, api, err := m.open(ctx, env)
	if err != nil {
		var none T
		return none, err
	}
	out, err := call(ctx, api)
	return out, m.answer(ctx, env, r, err)
}

// held lists what the server holds, and waits for one that is silent: it comes back by itself after a restart of its
// container or of this host. Without a server there is nothing.
func held[T any](ctx context.Context, env core.Env, m module, list func(context.Context, hsapi.API) ([]T, error)) ([]T, error) {
	ctx, cancel := context.WithTimeout(ctx, m.d.answerWait)
	defer cancel()
	for {
		out, err := ask(ctx, env, m, list)
		switch {
		case err == nil, hsapi.Answered(err):
			return out, err
		case errcode.From(err).Code == errcode.HeadscaleNotDeployed:
			return nil, nil
		}
		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(m.d.healthPoll):
		}
	}
}

func users(ctx context.Context, api hsapi.API) ([]hsapi.User, error) { return api.Users(ctx) }

func nodes(ctx context.Context, api hsapi.API) ([]hsapi.Node, error) { return api.Nodes(ctx) }

func keys(ctx context.Context, api hsapi.API) ([]hsapi.Key, error) { return api.Keys(ctx) }

// tailnet is the server and who is in its private network.
type tailnet struct {
	r     *row
	api   hsapi.API
	users []hsapi.User
	nodes []hsapi.Node
}

func (m module) tailnet(ctx context.Context, env core.Env) (tailnet, error) {
	r, api, err := m.open(ctx, env)
	if err != nil {
		return tailnet{}, err
	}
	t := tailnet{r: r, api: api}
	if t.users, err = api.Users(ctx); err == nil {
		t.nodes, err = api.Nodes(ctx)
	}
	return t, m.answer(ctx, env, r, err)
}

// userNamed is the user of that name, nil when there is none.
func (t tailnet) userNamed(name string) *hsapi.User {
	if i := slices.IndexFunc(t.users, func(u hsapi.User) bool { return u.Name == name }); i >= 0 {
		return &t.users[i]
	}
	return nil
}

func nodeWith(id string, all []hsapi.Node) (hsapi.Node, error) {
	if i := slices.IndexFunc(all, func(n hsapi.Node) bool { return n.ID == id }); i >= 0 {
		return all[i], nil
	}
	return hsapi.Node{}, refuse(errcode.NotFound, "the server knows no device with the id %s", id)
}

// entry is something that the server holds, as the journal of a change knows it.
type entry struct {
	resource string
	state    core.StateDoc
}

// doc is the state of an entry in the journal.
func doc(state map[string]any) core.StateDoc {
	raw, _ := json.Marshal(state) // the journal refuses a state that did not marshal
	return core.StateDoc{State: raw}
}

// second is when an entry was made, which tells it from another one with its id on a later server of this host.
func second(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func same(a, b core.StateDoc) bool { return bytes.Equal(a.State, b.State) }

// observation is what an effect finds in a list: the one entry that match tells, or that it is absent.
func observation[T any](e core.Effect, list []T, match func(T) bool, as func(T) entry) core.Observation {
	obs := core.Observation{Current: absent(), Exclusive: true}
	for _, x := range list {
		if match(x) {
			o := as(x)
			obs.Matches, obs.Resource, obs.Current = obs.Matches+1, o.resource, o.state
			obs.Candidates = append(obs.Candidates, core.Candidate{Resource: o.resource, State: o.state})
		}
	}
	if e.Kind != core.EffectCreate {
		obs.Matches = 1
	}
	if obs.Matches < 2 {
		obs.Candidates = nil
	}
	return obs
}

// creation is the effect of a call that adds an entry, which kind and value find again.
func creation(noun, kind, value string) core.Effect {
	return core.Effect{Kind: core.EffectCreate, Resource: noun + "?" + value, Recovery: &core.RecoveryID{Kind: kind, Value: value}, Before: absent()}
}

// intend records what a call is about to do. The server finishes a call in milliseconds, also without its caller, so
// the effect counts as local: Observe alone decides after a restart of the agent, and nobody has to.
func intend(ctx context.Context, env core.Env, e core.Effect, secret []byte) (core.Effect, error) {
	e.Local, e.InverseLocal = true, true
	seq, err := env.Effects.Intend(ctx, e, secret)
	e.ChangeID, e.Seq, e.State = env.ChangeID, seq, core.EffectIntended
	return e, err
}

// record writes what became of the call of an effect. One that is still open is left to the engine, which asks Observe.
func record(ctx context.Context, env core.Env, e core.Effect, made entry, err error) error {
	ctx = context.WithoutCancel(ctx)
	switch {
	case err == nil:
		return env.Effects.Made(ctx, e.Seq, made.resource, made.state)
	case core.IsDefinite(err):
		if serr := env.Effects.Skipped(ctx, e.Seq); serr != nil {
			return errors.Join(err, serr)
		}
	}
	return err
}

// perform makes the call of e, which answers the entry as it left it, and records what became of it.
func (m module) perform(ctx context.Context, env core.Env, r *row, o core.Observer, e core.Effect, secret []byte, call func() (entry, error)) (entry, error) {
	e, err := intend(ctx, env, e, secret)
	if err != nil {
		return entry{}, err
	}
	made, err := m.attempt(ctx, env, r, o, e, call)
	return made, record(ctx, env, e, made, err)
}

func (m module) attempt(ctx context.Context, env core.Env, r *row, o core.Observer, e core.Effect, call func() (entry, error)) (entry, error) {
	made, err := call()
	if err == nil {
		return made, nil
	}
	obs, err := m.settle(ctx, env, r, o, e, e.Before, e.After, err)
	return entry{resource: obs.Resource, state: obs.Current}, err
}

// eager is an Observer of what the server changes before it stores the change: a device or the access policy. It goes by
// such a change even when it refuses it, as while its disk is full, until it restarts.
type eager interface {
	core.Observer
	// restore has the server go by the state to again, which was there before a call; obs is what it shows now.
	restore(ctx context.Context, env core.Env, api hsapi.API, obs core.Observation, to core.StateDoc) error
}

// settle says what became of a call that failed: nil when it did what it should after all, a Definite error when nothing
// is left of it, and any other one when something is or nobody can tell. What the server holds decides: from is the
// state before the call and to the one after it, nil for any other than from. When its answer is lost, it is looked at
// twice, since it may still be busy with the call. What an eager one may go by without having stored it is taken back.
func (m module) settle(ctx context.Context, env core.Env, r *row, o core.Observer, e core.Effect, from core.StateDoc, to *core.StateDoc, err error) (core.Observation, error) {
	failed := m.answer(ctx, env, r, err)
	if errors.Is(err, errUnsent) || errors.Is(err, hsapi.ErrKeyRefused) {
		return core.Observation{}, core.Definite(failed)
	}
	refused, open := hsapi.Answered(err), failed
	h, early := o.(eager)
	if early {
		open = errcode.Wrap(errcode.From(failed).Code, failed, said(failed)+"; the server may go by this change all the same: restart it, and it goes by what it has stored")
	}
	if !refused {
		if _, err := o.Observe(ctx, env, e); err != nil {
			return core.Observation{}, open
		}
		select {
		case <-ctx.Done():
			return core.Observation{}, open
		case <-time.After(m.d.lastLook):
		}
	}
	obs, err := o.Observe(ctx, env, e)
	before := same(obs.Current, from)
	done := !before && (to == nil || same(obs.Current, *to))
	switch {
	case err != nil, obs.Matches > 1, !before && !done && !refused:
		return obs, open
	case done && (!early || !refused):
		return obs, nil
	case early && (before || done) && m.revert(ctx, env, h, e, obs, from) != nil:
		return obs, open
	}
	return obs, core.Definite(failed)
}

// revert has the server go by from again after a call of e that it refused or did not answer. It has a time of its own,
// since that of the change may be over.
func (m module) revert(ctx context.Context, env core.Env, h eager, e core.Effect, obs core.Observation, from core.StateDoc) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	_, api, err := m.open(ctx, env)
	if err != nil {
		return err
	}
	if err = h.restore(ctx, env, api, obs, from); err == nil || same(obs.Current, from) {
		return err
	}
	// The server also goes by what it refuses now.
	e.State, e.Resource = core.EffectMade, obs.Resource
	if now, oerr := h.Observe(ctx, env, e); oerr == nil && same(now.Current, from) {
		return nil
	}
	return err
}

// inverse is what an undo answers whose call answered err.
func (m module) inverse(ctx context.Context, env core.Env, r *row, o core.Observer, e core.Effect, err error) (core.InverseResult, error) {
	if err != nil {
		_, err = m.settle(ctx, env, r, o, e, *e.Post, e.UndoTo, err)
	}
	return core.InverseResult{}, err
}

// verify checks that the server holds what the change made or changed as the change left it. It goes by the journal, so
// it can also tell what became of a change that was cut off.
func (m module) verify(ctx context.Context, env core.Env, o core.Observer) error {
	effects, err := env.Effects.List(ctx)
	if err != nil {
		return err
	}
	for _, e := range effects {
		if e.State != core.EffectMade || e.Post == nil {
			return fmt.Errorf("headscale: the call for %s is %s", e.Resource, e.State)
		}
		obs, err := o.Observe(ctx, env, e)
		if err != nil {
			return err
		}
		if !same(obs.Current, *e.Post) {
			return fmt.Errorf("headscale: %s is no longer as the change left it", e.Resource)
		}
	}
	return nil
}

// undoable refuses an undo that has nothing to put back, since what the change left is gone or has changed. It asks at
// once, so that nobody waits for a server that is down.
func (m module) undoable(ctx context.Context, env core.Env, o core.Observer, effects []core.Effect, gone, changed string) error {
	if _, err := ask(ctx, env, m, func(ctx context.Context, api hsapi.API) (struct{}, error) { return struct{}{}, healthy(ctx, api) }); err != nil {
		return err
	}
	for _, e := range effects {
		if e.State != core.EffectMade || e.Post == nil {
			continue
		}
		obs, err := o.Observe(ctx, env, e)
		switch {
		case err != nil:
			return err
		case same(obs.Current, absent()):
			return errcode.New(errcode.UndoConflict, gone)
		case !same(obs.Current, *e.Post):
			return errcode.New(errcode.UndoConflict, changed)
		}
	}
	return nil
}

// observer is the Observe of an action that has no undo, for settle.
type observer func(ctx context.Context, env core.Env, e core.Effect) (core.Observation, error)

// Observe makes an observer a core.Observer.
func (f observer) Observe(ctx context.Context, env core.Env, e core.Effect) (core.Observation, error) {
	return f(ctx, env, e)
}

// remove says what became of the call that deletes gone and answered err.
func (m module) remove(ctx context.Context, env core.Env, r *row, o core.Observer, gone entry, err error) error {
	if err == nil {
		return nil
	}
	to := absent()
	_, err = m.settle(ctx, env, r, o, core.Effect{Kind: core.EffectDelete, Resource: gone.resource, State: core.EffectMade}, gone.state, &to, err)
	return err
}
