package headscale

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
	"github.com/darkraise/darkpanel/internal/modules/headscale/hsapi"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
)

const userResource = ID + ".user:"

var userForm = lazyregexp.New(`^[a-z][a-z0-9-]{0,30}$`)

func (m module) userActions() []core.ActionDef {
	return []core.ActionDef{
		core.DefineRead[wire.UserListInput, wire.Users](reading("user.list", "List the users of the Headscale server of this host."), userLister{m}),
		core.DefineMutating[wire.UserCreateInput, wire.User](locking(
			changing("user.create", "Add a user, who can own laptops and phones.", core.ClassCompensable, core.ActionSpec{}),
			func(in wire.UserCreateInput) []string { return []string{userLock + in.Name} }, userLock), userCreate{m}),
		core.DefineMutating[wire.UserInput, wire.User](locking(
			changing("user.delete", "Delete a user without devices, and the user's keys.", core.ClassIrreversible, core.ActionSpec{}),
			func(in wire.UserInput) []string { return []string{userLock + in.User} }, userLock), userDelete{m}),
	}
}

// devicesOf names the devices of a user.
func devicesOf(name string, nodes []hsapi.Node) []string {
	var out []string
	for _, n := range nodes {
		if len(n.Tags) == 0 && n.User == name {
			out = append(out, n.Name)
		}
	}
	return out
}

func wireUser(u hsapi.User, nodes []hsapi.Node) wire.User {
	return wire.User{ID: u.ID, Name: u.Name, Devices: len(devicesOf(u.Name, nodes)), CreatedAt: u.CreatedAt}
}

type userLister struct{ m module }

func (h userLister) Read(ctx context.Context, env core.Env, _ wire.UserListInput) (wire.Users, error) {
	t, err := h.m.tailnet(ctx, env)
	if err != nil {
		return wire.Users{}, err
	}
	all := make([]wire.User, len(t.users))
	for i, u := range t.users {
		all[i] = wireUser(u, t.nodes)
	}
	slices.SortFunc(all, func(a, b wire.User) int { return cmp.Compare(a.Name, b.Name) })
	var out wire.Users
	out.Users, out.Truncated = listed(all)
	return out, nil
}

// emptied refuses to delete a user who still has devices, but for those named in except.
func emptied(name string, nodes []hsapi.Node, except ...string) error {
	devices := slices.DeleteFunc(devicesOf(name, nodes), func(d string) bool { return slices.Contains(except, d) })
	if len(devices) == 0 {
		return nil
	}
	return refuse(errcode.HeadscaleInUse, "%s still has %s: %s", name, quantity(len(devices), "device"), some(devices, namedDevices))
}

// newUser refuses a name that no user can be given.
func (t tailnet) newUser(name, field string) error {
	switch {
	case !userForm.MatchString(name):
		return invalid(field, "a user's name is a lower-case letter, then at most 30 lower-case letters, digits or hyphens")
	case t.userNamed(name) != nil:
		return refuseAt(errcode.HeadscaleNameTaken, field, "there is a user %s already", name)
	}
	return nil
}

func userEntry(u hsapi.User) entry {
	return entry{resource: userResource + u.ID, state: doc(map[string]any{"name": u.Name, "createdAt": second(u.CreatedAt)})}
}

// observeUser finds the user that a change added.
func (m module) observeUser(ctx context.Context, env core.Env, e core.Effect) (core.Observation, error) {
	all, err := held(ctx, env, m, users)
	return observation(e, all, func(u hsapi.User) bool {
		if e.State == core.EffectIntended {
			return u.Name == e.Recovery.Value
		}
		return userResource+u.ID == e.Resource
	}, userEntry), err
}

// dropUser takes back the user that a change added.
func (m module) dropUser(ctx context.Context, env core.Env, o core.Observer, e core.Effect) (core.InverseResult, error) {
	t, err := m.tailnet(ctx, env)
	if err != nil {
		return core.InverseResult{}, core.Definite(err)
	}
	id := strings.TrimPrefix(e.Resource, userResource)
	for _, u := range t.users {
		if u.ID == id {
			if err := emptied(u.Name, t.nodes); err != nil {
				return core.InverseResult{}, core.Definite(err)
			}
		}
	}
	return m.inverse(ctx, env, t.r, o, e, t.api.DeleteUser(ctx, id))
}

type userCreate struct{ m module }

func (h userCreate) Plan(ctx context.Context, env core.Env, in wire.UserCreateInput) (core.PlanOutcome, error) {
	t, err := h.m.tailnet(ctx, env)
	if err == nil {
		err = t.newUser(in.Name, "/name")
	}
	if err != nil {
		return core.PlanOutcome{}, err
	}
	return core.PlanOutcome{Diff: []core.DiffLine{line("+", "user %s", in.Name), line(" ", "the access policy writes this user %s@", in.Name)},
		StateHash: stateHash(t.r.ChangeID)}, nil
}

func (h userCreate) Apply(ctx context.Context, env core.Env, in wire.UserCreateInput) (wire.User, error) {
	t, err := h.m.tailnet(ctx, env)
	if err == nil {
		err = t.newUser(in.Name, "/name")
	}
	if err != nil {
		return wire.User{}, err
	}
	if _, err := h.m.perform(ctx, env, t.r, h, creation(userResource, "name", in.Name), nil, func() (entry, error) {
		u, err := t.api.CreateUser(ctx, in.Name)
		return userEntry(u), err
	}); err != nil {
		return wire.User{}, err
	}
	if t, err = h.m.tailnet(ctx, env); err != nil {
		return wire.User{}, err
	}
	u := t.userNamed(in.Name)
	if u == nil {
		return wire.User{}, fmt.Errorf("headscale: the user %s is gone right after it was added", in.Name)
	}
	return wireUser(*u, t.nodes), nil
}

func (h userCreate) Verify(ctx context.Context, env core.Env, _ wire.UserCreateInput, _ wire.User) error {
	return h.m.verify(ctx, env, h)
}

func (h userCreate) Observe(ctx context.Context, env core.Env, e core.Effect) (core.Observation, error) {
	return h.m.observeUser(ctx, env, e)
}

func (h userCreate) UndoCheck(ctx context.Context, env core.Env, effects []core.Effect) error {
	if err := h.m.undoable(ctx, env, h, effects, "the user is gone", "the user has another name now"); err != nil {
		return err
	}
	t, err := h.m.tailnet(ctx, env)
	if err != nil {
		return err
	}
	for _, e := range effects {
		for _, u := range t.users {
			if e.State == core.EffectMade && userResource+u.ID == e.Resource {
				return emptied(u.Name, t.nodes)
			}
		}
	}
	return nil
}

func (h userCreate) Inverse(ctx context.Context, env core.Env, e core.Effect) (core.InverseResult, error) {
	return h.m.dropUser(ctx, env, h, e)
}

type userDelete struct{ m module }

func (h userDelete) prepare(ctx context.Context, env core.Env, in wire.UserInput) (tailnet, hsapi.User, error) {
	t, err := h.m.tailnet(ctx, env)
	if err != nil {
		return t, hsapi.User{}, err
	}
	i := slices.IndexFunc(t.users, func(u hsapi.User) bool { return u.ID == in.User })
	if i < 0 {
		return t, hsapi.User{}, refuse(errcode.NotFound, "%s knows no user with the id %s", t.r.Domain, in.User)
	}
	return t, t.users[i], emptied(t.users[i].Name, t.nodes)
}

func (h userDelete) Plan(ctx context.Context, env core.Env, in wire.UserInput) (core.PlanOutcome, error) {
	t, u, err := h.prepare(ctx, env, in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	all, err := t.api.Keys(ctx)
	if err != nil {
		return core.PlanOutcome{}, h.m.answer(ctx, env, t.r, err)
	}
	diff, owned := []core.DiffLine{line("-", "user %s", u.Name)}, 0
	for _, k := range all {
		if len(k.Tags) == 0 && k.User == u.Name {
			owned++
		}
	}
	if owned > 0 {
		diff = append(diff, line("-", "%s of %s", quantity(owned, "key"), u.Name))
	}
	return core.PlanOutcome{Diff: diff, Confirmation: u.Name, StateHash: stateHash(t.r.ChangeID, u.ID, second(u.CreatedAt), u.Name, owned)}, nil
}

func (h userDelete) Apply(ctx context.Context, env core.Env, in wire.UserInput) (wire.User, error) {
	t, u, err := h.prepare(ctx, env, in)
	if err != nil {
		return wire.User{}, err
	}
	if err := h.m.remove(ctx, env, t.r, observer(h.m.observeUser), userEntry(u), t.api.DeleteUser(ctx, u.ID)); err != nil {
		return wire.User{}, err
	}
	return wireUser(u, t.nodes), nil
}

func (h userDelete) Verify(ctx context.Context, env core.Env, in wire.UserInput, _ wire.User) error {
	all, err := ask(ctx, env, h.m, users)
	if err == nil && slices.ContainsFunc(all, func(u hsapi.User) bool { return u.ID == in.User }) {
		err = fmt.Errorf("headscale: the server still knows the user %s", in.User)
	}
	return err
}
