package headscale

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/headscale/hsapi"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
)

const keyResource = ID + ".key:"

func (m module) keyActions() []core.ActionDef {
	create := changing("key.create", "Create a key that signs a device in, for a user or with tags. The key is in the completed change's output, taken once.",
		core.ClassCompensable, core.ActionSpec{LongRunning: true}) // only then the output can be taken after the apply was answered
	create.LockKeyPrefixes = []string{keyLock}
	create.LockKeysFor = func(raw json.RawMessage) ([]string, error) { return []string{keyLock + digest(string(raw))}, nil }
	return []core.ActionDef{
		core.DefineRead[wire.KeyListInput, wire.JoinKeys](reading("key.list", "List the keys that sign devices in, without what they are."), keyLister{m}),
		core.DefineMutating[wire.KeyCreateInput, wire.NewJoinKey](create, keyCreate{m}),
		core.DefineMutating[wire.KeyRevokeInput, wire.KeyRevoked](locking(
			changing("key.revoke", "Revoke a key. Devices that signed in with it stay.", core.ClassCompensable, core.ActionSpec{ForwardOnly: true, Converges: true}),
			func(in wire.KeyRevokeInput) []string { return []string{keyLock + in.Key} }, keyLock), keyRevoke{m}),
	}
}

func wireKey(k hsapi.Key) wire.JoinKey {
	out := wire.JoinKey{ID: k.ID, Prefix: k.Prefix, User: k.User, Tags: append([]string{}, k.Tags...), Reusable: k.Reusable, Ephemeral: k.Ephemeral, Used: k.Used,
		Expires: k.Expires, CreatedAt: k.CreatedAt}
	if len(k.Tags) > 0 {
		out.User = ""
	}
	return out
}

// forWhom is what a key signs in, for a plan.
func forWhom(user string, tags []string) string {
	if len(tags) > 0 {
		return "devices with " + strings.Join(tags, ", ")
	}
	return "devices of " + user
}

type keyLister struct{ m module }

func (h keyLister) Read(ctx context.Context, env core.Env, _ wire.KeyListInput) (wire.JoinKeys, error) {
	all, err := ask(ctx, env, h.m, keys)
	if err != nil {
		return wire.JoinKeys{}, err
	}
	joins := make([]wire.JoinKey, len(all))
	for i, k := range all {
		joins[len(all)-1-i] = wireKey(k)
	}
	var out wire.JoinKeys
	out.Keys, out.Truncated = listed(joins)
	return out, nil
}

func keyEntry(k hsapi.Key) entry {
	return entry{resource: keyResource + k.ID, state: doc(map[string]any{"expires": keyMark(k.Expires)})}
}

// keyMark is when a key ends. Random digits below the second tell it from every other key.
func keyMark(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

type keyCreate struct{ m module }

func (h keyCreate) prepare(ctx context.Context, env core.Env, in wire.KeyCreateInput) (t tailnet, k hsapi.NewKey, err error) {
	if (in.User == "") == (len(in.Tags) == 0) {
		return t, k, invalid("/tags", "give the tags of the devices, or the user they belong to")
	}
	if t, err = h.m.tailnet(ctx, env); err != nil {
		return t, k, err
	}
	k = hsapi.NewKey{Tags: sorted(in.Tags), Reusable: in.Reusable, Ephemeral: in.Ephemeral}
	if in.User == "" {
		return t, k, h.m.ownedTags(ctx, env, t, k.Tags)
	}
	u := t.userNamed(in.User)
	if u == nil {
		return t, k, invalid("/user", "there is no user "+in.User+"; add the user first")
	}
	k.User = u.ID
	return t, k, nil
}

// lifetime is a number of seconds in words, such as "7 days".
func lifetime(seconds int) string {
	for _, unit := range []struct {
		seconds int
		noun    string
	}{{24 * 3600, "day"}, {3600, "hour"}, {60, "minute"}} {
		if seconds%unit.seconds == 0 {
			return quantity(seconds/unit.seconds, unit.noun)
		}
	}
	return quantity(seconds, "second")
}

func (h keyCreate) Plan(ctx context.Context, env core.Env, in wire.KeyCreateInput) (core.PlanOutcome, error) {
	t, k, err := h.prepare(ctx, env, in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	times := "once"
	if in.Reusable {
		times = "several times"
	}
	diff := []core.DiffLine{line("+", "key for %s; it works %s, for %s", forWhom(in.User, k.Tags), times, lifetime(in.ExpiresInSeconds))}
	if in.Ephemeral {
		diff = append(diff, line(" ", "a device that signs in with it is removed once it has been offline for 30 minutes"))
	}
	diff = append(diff, line(" ", "the key is shown once, when the change completes"))
	return core.PlanOutcome{Diff: diff, StateHash: stateHash(t.r.ChangeID, k.User)}, nil
}

func (h keyCreate) Apply(ctx context.Context, env core.Env, in wire.KeyCreateInput) (wire.NewJoinKey, error) {
	t, k, err := h.prepare(ctx, env, in)
	if err != nil {
		return wire.NewJoinKey{}, err
	}
	digits, err := rand.Int(rand.Reader, big.NewInt(int64(time.Second)))
	if err != nil {
		return wire.NewJoinKey{}, fmt.Errorf("headscale: mark the key: %w", err)
	}
	k.Expires = wholeSeconds(env.Clock.Now()).Add(time.Duration(in.ExpiresInSeconds)*time.Second + time.Duration(digits.Int64()))
	e, err := intend(ctx, env, creation(keyResource, "marker", keyMark(k.Expires)), nil)
	if err != nil {
		return wire.NewJoinKey{}, err
	}
	var key hsapi.Key
	var text string
	made, err := h.m.attempt(ctx, env, t.r, h, e, func() (entry, error) {
		var err error
		key, text, err = t.api.CreateKey(ctx, k)
		return keyEntry(key), err
	})
	if err == nil && text == "" {
		// The key is there and its text is lost with the answer, so that nobody can use it.
		deleted := t.api.DeleteKey(ctx, strings.TrimPrefix(made.resource, keyResource))
		if h.m.remove(ctx, env, t.r, h, made, deleted) != nil {
			lost := refuse(errcode.HeadscaleNotReady, "the server's answer with the key was lost, and so was the call that deletes it again; undo this change")
			return wire.NewJoinKey{}, errors.Join(lost, record(ctx, env, e, made, nil))
		}
		err = core.Definite(refuse(errcode.HeadscaleNotReady, "the server's answer with the key was lost, so the key was deleted again; create another one"))
	}
	return wire.NewJoinKey{JoinKey: wireKey(key), Key: text}, record(ctx, env, e, made, err)
}

func (h keyCreate) Verify(ctx context.Context, env core.Env, _ wire.KeyCreateInput, _ wire.NewJoinKey) error {
	return h.m.verify(ctx, env, h)
}

func (h keyCreate) Observe(ctx context.Context, env core.Env, e core.Effect) (core.Observation, error) {
	return h.m.observeKey(ctx, env, e)
}

func (m module) observeKey(ctx context.Context, env core.Env, e core.Effect) (core.Observation, error) {
	all, err := held(ctx, env, m, keys)
	return observation(e, all, func(k hsapi.Key) bool {
		if e.State == core.EffectIntended {
			return keyMark(k.Expires) == e.Recovery.Value
		}
		return keyResource+k.ID == e.Resource
	}, keyEntry), err
}

func (h keyCreate) UndoCheck(ctx context.Context, env core.Env, effects []core.Effect) error {
	return h.m.undoable(ctx, env, h, effects, "the key is gone already", "the server gave this id to another key")
}

func (h keyCreate) Inverse(ctx context.Context, env core.Env, e core.Effect) (core.InverseResult, error) {
	r, api, err := h.m.open(ctx, env)
	if err != nil {
		return core.InverseResult{}, core.Definite(err)
	}
	return h.m.inverse(ctx, env, r, h, e, api.DeleteKey(ctx, strings.TrimPrefix(e.Resource, keyResource)))
}

type keyRevoke struct{ m module }

func (h keyRevoke) prepare(ctx context.Context, env core.Env, in wire.KeyRevokeInput) (r *row, api hsapi.API, k *hsapi.Key, err error) {
	if r, api, err = h.m.open(ctx, env); err != nil {
		return nil, nil, nil, err
	}
	all, err := api.Keys(ctx)
	if i := slices.IndexFunc(all, func(k hsapi.Key) bool { return k.ID == in.Key }); i >= 0 {
		k = &all[i]
	}
	return r, api, k, h.m.answer(ctx, env, r, err)
}

func (h keyRevoke) Plan(ctx context.Context, env core.Env, in wire.KeyRevokeInput) (core.PlanOutcome, error) {
	r, _, k, err := h.prepare(ctx, env, in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	if k == nil {
		return core.PlanOutcome{StateHash: stateHash(r.ChangeID)}, nil
	}
	return core.PlanOutcome{Diff: []core.DiffLine{line("-", "key %s… for %s", k.Prefix, forWhom(k.User, k.Tags)), line(" ", "devices that signed in with it stay")},
		StateHash: stateHash(r.ChangeID, keyMark(k.Expires))}, nil
}

func (h keyRevoke) Apply(ctx context.Context, env core.Env, in wire.KeyRevokeInput) (wire.KeyRevoked, error) {
	r, api, k, err := h.prepare(ctx, env, in)
	if err != nil || k == nil {
		return wire.KeyRevoked{ID: in.Key}, err
	}
	return wire.KeyRevoked{ID: k.ID}, h.m.remove(ctx, env, r, observer(h.m.observeKey), keyEntry(*k), api.DeleteKey(ctx, k.ID))
}

func (h keyRevoke) Verify(ctx context.Context, env core.Env, in wire.KeyRevokeInput, _ wire.KeyRevoked) error {
	_, _, k, err := h.prepare(ctx, env, in)
	if err == nil && k != nil {
		err = fmt.Errorf("headscale: the server still knows the key %s", in.Key)
	}
	return err
}
