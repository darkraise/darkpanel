package headscale

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
	"github.com/darkraise/darkpanel/internal/modules/headscale/hsapi"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
)

// signInResource is a device that the server knew before and that a change signed in again. The undo signs it out, while
// a device that a change added, a nodeResource, is deleted.
const signInResource = ID + ".signin:"

var codeForm = lazyregexp.New(`^hskey-authreq-[A-Za-z0-9_-]{24}$`)

func (m module) nodeRegister() core.ActionDef {
	return core.DefineMutating[wire.NodeRegisterInput, wire.Registered](locking(
		changing("node.register", "Let a device in that waits for it, by the code or the link it shows.", core.ClassCompensable, core.ActionSpec{}),
		func(in wire.NodeRegisterInput) []string {
			code, _, _ := registrationCode(in.Code)
			locks := []string{codeLock + digest(code)}
			if in.CreateUser {
				locks = append(locks, userLock+in.User)
			}
			return locks
		}, codeLock, userLock), nodeRegister{m: m})
}

// registrationCode reads what an admin pastes, the code that a device shows or the link with it. server is the name in
// the link, "" for a bare code.
func registrationCode(text string) (code, server string, ok bool) {
	code = strings.TrimSpace(text)
	if u, err := url.Parse(code); err == nil && u.Host != "" {
		code, server = path.Base(u.Path), strings.TrimSuffix(strings.ToLower(u.Host), ":443")
	}
	return code, server, codeForm.MatchString(code)
}

type nodeRegister struct {
	m     module
	known *hsapi.Node // the device that an undo signs out again, as it was before that
}

func (h nodeRegister) prepare(ctx context.Context, env core.Env, in wire.NodeRegisterInput) (t tailnet, code string, err error) {
	code, server, ok := registrationCode(in.Code)
	if !ok {
		return t, "", invalid("/code", "this is neither the code that a device shows, hskey-authreq- and 24 characters, nor the link with it")
	}
	if t, err = h.m.tailnet(ctx, env); err != nil {
		return t, "", err
	}
	switch {
	case server != "" && server != t.r.Domain:
		err = invalid("/code", "the device wants to sign in at "+server+", not at "+t.r.Domain)
	case in.CreateUser:
		err = t.newUser(in.User, "/user")
	case t.userNamed(in.User) == nil:
		err = invalid("/user", "there is no user "+in.User+"; add the user first")
	}
	return t, code, err
}

func (h nodeRegister) Plan(ctx context.Context, env core.Env, in wire.NodeRegisterInput) (core.PlanOutcome, error) {
	t, _, err := h.prepare(ctx, env, in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	var diff []core.DiffLine
	if in.CreateUser {
		diff = append(diff, line("+", "user %s", in.User))
	}
	diff = append(diff, line("+", "the device that shows this code, for %s", in.User),
		line(" ", "whoever sent the code gets into the network; add only a device that you have in front of you"))
	return core.PlanOutcome{Diff: diff, StateHash: stateHash(t.r.ChangeID, in.CreateUser)}, nil
}

// signIn is how a device was signed in.
type signIn struct {
	NodeKey string   `json:"nodeKey"`
	Tags    []string `json:"tags,omitempty"`
}

// waiting is what tells, once a code was used, which device showed it: for whom that was, and who was in the network.
type waiting struct {
	User  string            `json:"user"`
	Known map[string]signIn `json:"known"` // by the device's id
}

// entry is a device after the code was used. One that the server knew has kept its id and has another key.
func (w waiting) entry(n hsapi.Node) entry {
	before, again := w.Known[n.ID]
	if !again {
		return nodeEntry(n)
	}
	e := entry{resource: signInResource + n.ID, state: signInState(n)}
	e.state.Version, _ = json.Marshal(before) // texts always marshal
	return e
}

func signInState(n hsapi.Node) core.StateDoc {
	return doc(map[string]any{"createdAt": second(n.CreatedAt), "nodeKey": n.NodeKey})
}

func (h nodeRegister) Apply(ctx context.Context, env core.Env, in wire.NodeRegisterInput) (wire.Registered, error) {
	t, code, err := h.prepare(ctx, env, in)
	if err != nil {
		return wire.Registered{}, err
	}
	register := func() (entry, error) { return h.register(ctx, env, t, code, in.User) }
	var made entry
	if in.CreateUser {
		made, err = h.withUser(ctx, env, t, in.User, register)
	} else {
		made, err = register()
	}
	if err != nil {
		return wire.Registered{}, err
	}
	_, id, _ := strings.Cut(made.resource, ":")
	n, err := h.m.readNode(ctx, env, id)
	return wire.Registered{Node: wireNode(n), Again: strings.HasPrefix(made.resource, signInResource)}, err
}

func (h nodeRegister) register(ctx context.Context, env core.Env, t tailnet, code, user string) (entry, error) {
	w := waiting{User: user, Known: map[string]signIn{}}
	for _, n := range t.nodes {
		w.Known[n.ID] = signIn{NodeKey: n.NodeKey, Tags: n.Tags}
	}
	known, err := json.Marshal(w)
	if err != nil {
		return entry{}, fmt.Errorf("headscale: encode who is in the network: %w", err)
	}
	return h.m.perform(ctx, env, t.r, h, creation(signInResource, "marker", digest(code)), known, func() (entry, error) {
		n, err := t.api.Register(ctx, code, user)
		return w.entry(n), err
	})
}

// withUser adds a user for what then does. It holds the effect of that open meanwhile, since a user whose device the
// server refuses is taken back.
func (h nodeRegister) withUser(ctx context.Context, env core.Env, t tailnet, name string, then func() (entry, error)) (entry, error) {
	e, err := intend(ctx, env, creation(userResource, "name", name), nil)
	if err != nil {
		return entry{}, err
	}
	user, err := h.m.attempt(ctx, env, t.r, h, e, func() (entry, error) {
		u, err := t.api.CreateUser(ctx, name)
		return userEntry(u), err
	})
	if err != nil {
		return entry{}, record(ctx, env, e, user, err)
	}
	made, err := then()
	if !core.IsDefinite(err) {
		return made, errors.Join(err, record(ctx, env, e, user, nil))
	}
	gone := t.api.DeleteUser(ctx, strings.TrimPrefix(user.resource, userResource))
	if h.m.remove(ctx, env, t.r, observer(h.m.observeUser), user, gone) != nil {
		return entry{}, err // the engine finds the user, whom the undo deletes
	}
	return entry{}, record(ctx, env, e, entry{}, err)
}

func (h nodeRegister) Verify(ctx context.Context, env core.Env, _ wire.NodeRegisterInput, _ wire.Registered) error {
	return h.m.verify(ctx, env, h)
}

func (h nodeRegister) Observe(ctx context.Context, env core.Env, e core.Effect) (core.Observation, error) {
	switch {
	case strings.HasPrefix(e.Resource, userResource):
		return h.m.observeUser(ctx, env, e)
	case strings.HasPrefix(e.Resource, nodeResource):
		return h.m.observeNode(ctx, env, e)
	}
	if e.State != core.EffectIntended {
		// Signed out again, the device is there without the sign-in that the change made.
		all, err := held(ctx, env, h.m, nodes)
		return observation(e, all, func(n hsapi.Node) bool { return signInResource+n.ID == e.Resource && !signedOut(n, env.Clock.Now()) },
			func(n hsapi.Node) entry { return entry{resource: e.Resource, state: signInState(n)} }), err
	}
	var w waiting
	known, err := env.Effects.Secret(ctx, e.Seq)
	if err == nil {
		err = json.Unmarshal(known, &w)
	}
	if err != nil {
		return core.Observation{}, fmt.Errorf("headscale: read who was in the network before: %w", err)
	}
	all, err := held(ctx, env, h.m, nodes)
	return observation(e, all, func(n hsapi.Node) bool { return n.User == w.User && w.Known[n.ID].NodeKey != n.NodeKey }, w.entry), err
}

// refused refuses to sign a device out again that had tags before: it would still belong to the person.
func (nodeRegister) refused(e core.Effect) error {
	if !strings.HasPrefix(e.Resource, signInResource) || e.Post == nil {
		return nil
	}
	var before signIn
	if err := json.Unmarshal(e.Post.Version, &before); err != nil {
		return fmt.Errorf("headscale: read what the device was before: %w", err)
	}
	if len(before.Tags) > 0 {
		return refuse(errcode.UndoConflict, "the device had %s before and belongs to a person now; give it its tags again instead", strings.Join(before.Tags, ", "))
	}
	return nil
}

func (h nodeRegister) UndoCheck(ctx context.Context, env core.Env, effects []core.Effect) error {
	var user, device string
	for _, e := range effects {
		if e.State != core.EffectMade {
			continue
		}
		if err := h.refused(e); err != nil {
			return err
		}
		if id, ok := strings.CutPrefix(e.Resource, userResource); ok {
			user = id
		} else {
			_, device, _ = strings.Cut(e.Resource, ":")
		}
	}
	if err := h.m.undoable(ctx, env, h, effects, "the device is gone or signed out already",
		"the device was signed in again since or belongs to somebody else now"); err != nil || user == "" {
		return err
	}
	t, err := h.m.tailnet(ctx, env)
	if err != nil {
		return err
	}
	others := slices.DeleteFunc(slices.Clone(t.nodes), func(n hsapi.Node) bool { return n.ID == device })
	for _, u := range t.users {
		if u.ID == user {
			return emptied(u.Name, others)
		}
	}
	return nil
}

func (h nodeRegister) Inverse(ctx context.Context, env core.Env, e core.Effect) (core.InverseResult, error) {
	if strings.HasPrefix(e.Resource, userResource) {
		return h.m.dropUser(ctx, env, h, e)
	}
	r, api, err := h.m.open(ctx, env)
	if err == nil {
		err = h.refused(e)
	}
	if id, again := strings.CutPrefix(e.Resource, signInResource); err == nil && again {
		var n hsapi.Node
		n, err = h.m.readNode(ctx, env, id)
		h.known = &n
	}
	if err != nil {
		return core.InverseResult{}, core.Definite(err)
	}
	return h.m.inverse(ctx, env, r, h, e, expel(ctx, api, e.Resource, env.Clock.Now()))
}

// expel takes away what the use of a code made: it signs a device out that the server knew before, and deletes a new one
// and a user.
func expel(ctx context.Context, api hsapi.API, resource string, now time.Time) error {
	if id, again := strings.CutPrefix(resource, signInResource); again {
		_, err := api.SetExpiry(ctx, id, wholeSeconds(now))
		return err
	}
	if id, ok := strings.CutPrefix(resource, userResource); ok {
		return api.DeleteUser(ctx, id)
	}
	return api.DeleteNode(ctx, strings.TrimPrefix(resource, nodeResource))
}

// restore takes away what a call let in, and signs a device in again that an undo signed out.
func (h nodeRegister) restore(ctx context.Context, env core.Env, api hsapi.API, obs core.Observation, to core.StateDoc) error {
	switch {
	case same(obs.Current, to):
		return nil
	case same(to, absent()):
		return expel(ctx, api, obs.Resource, env.Clock.Now())
	case h.known != nil:
		_, err := api.SetExpiry(ctx, h.known.ID, h.known.Expires)
		return err
	}
	return errors.New("headscale: only the device itself can join again")
}
