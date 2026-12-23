package headscale

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
	"github.com/darkraise/darkpanel/internal/modules/headscale/hsapi"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
)

const nodeResource = ID + ".node:"

var nodeNameForm = lazyregexp.New(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func (m module) nodeActions() []core.ActionDef {
	node := func(in wire.NodeInput) []string { return []string{nodeLock + in.Node} }
	return []core.ActionDef{
		core.DefineRead[wire.NodeListInput, wire.Nodes](reading("node.list", "List the devices in the network of this host's Headscale server."), nodeLister{m}),
		m.nodeRegister(),
		core.DefineMutating[wire.NodeRenameInput, wire.Node](locking(
			changing("node.rename", "Give a device another name in the network.", core.ClassCompensable, core.ActionSpec{}),
			func(in wire.NodeRenameInput) []string { return []string{nodeLock + in.Node} }, nodeLock), m.nodeRename()),
		core.DefineMutating[wire.NodeTagsInput, wire.Node](locking(
			changing("node.set-tags", "Give a device tags in place of its owner or of other tags.", core.ClassCompensable, core.ActionSpec{}),
			func(in wire.NodeTagsInput) []string { return []string{nodeLock + in.Node} }, nodeLock), m.nodeTags()),
		core.DefineMutating[wire.NodeRoutesInput, wire.Node](locking(
			changing("node.set-routes", "Say which networks a device may offer a way to, the internet included.", core.ClassCompensable, core.ActionSpec{}),
			func(in wire.NodeRoutesInput) []string { return []string{nodeLock + in.Node} }, nodeLock), m.nodeRoutes()),
		core.DefineMutating[wire.NodeExpiryInput, wire.Node](locking(
			changing("node.set-expiry", "Say when a device has to sign in again.", core.ClassCompensable, core.ActionSpec{}),
			func(in wire.NodeExpiryInput) []string { return []string{nodeLock + in.Node} }, nodeLock), m.nodeExpiry()),
		core.DefineMutating[wire.NodeInput, wire.Node](locking(
			changing("node.expire", "Sign a device out at once. The undo lets it back in by itself, or once Tailscale restarts on it.", core.ClassCompensable, core.ActionSpec{TypedConfirmation: true}),
			node, nodeLock), m.nodeExpire()),
		core.DefineMutating[wire.NodeInput, wire.Node](locking(
			changing("node.delete", "Delete a device, which signs it out and forgets its name and addresses.", core.ClassIrreversible, core.ActionSpec{}),
			node, nodeLock), nodeDelete{m}),
	}
}

// internet reports whether a route is one of the two that stand for the internet as a whole.
func internet(route string) bool { return route == "0.0.0.0/0" || route == "::/0" }

func sorted(texts []string) []string {
	return slices.Compact(slices.Sorted(slices.Values(texts)))
}

func wireNode(n hsapi.Node) wire.Node {
	out := wire.Node{ID: n.ID, Name: n.Name, Hostname: n.Hostname, User: n.User, Tags: append([]string{}, n.Tags...), Addresses: append([]string{}, n.Addresses...),
		NodeKey: n.NodeKey, Online: n.Online, LastSeen: n.LastSeen, Expires: n.Expires, Routes: []wire.Route{}, CreatedAt: n.CreatedAt,
		ExitNode: wire.ExitNode{Offered: slices.ContainsFunc(n.Offered, internet), Approved: slices.ContainsFunc(n.Approved, internet)}}
	for _, p := range sorted(slices.Concat(n.Offered, n.Approved)) {
		if !internet(p) {
			out.Routes = append(out.Routes, wire.Route{Prefix: p, Approved: slices.Contains(n.Approved, p), Serving: slices.Contains(n.Serving, p)})
		}
	}
	return out
}

// whose says who a device belongs to, for a plan.
func whose(n hsapi.Node) string {
	if len(n.Tags) > 0 {
		return n.Name + " with " + strings.Join(n.Tags, ", ")
	}
	return n.Name + " of " + n.User
}

// signedOut reports whether a device has to sign in again before it is in the network.
func signedOut(n hsapi.Node, now time.Time) bool { return n.Expires != nil && !n.Expires.After(now) }

type nodeLister struct{ m module }

func (h nodeLister) Read(ctx context.Context, env core.Env, _ wire.NodeListInput) (wire.Nodes, error) {
	all, err := ask(ctx, env, h.m, nodes)
	if err != nil {
		return wire.Nodes{}, err
	}
	devices := make([]wire.Node, len(all))
	for i, n := range all {
		devices[i] = wireNode(n)
	}
	slices.SortFunc(devices, func(a, b wire.Node) int { return cmp.Compare(a.Name, b.Name) })
	var out wire.Nodes
	out.Nodes, out.Truncated = listed(devices)
	return out, nil
}

// readNode reads one device as the list has it.
func (m module) readNode(ctx context.Context, env core.Env, id string) (hsapi.Node, error) {
	all, err := ask(ctx, env, m, nodes)
	if err != nil {
		return hsapi.Node{}, err
	}
	return nodeWith(id, all)
}

// setting is an action that sets one thing of a device, a V, and whose undo sets it back.
type setting[In, V any] struct {
	m     module
	thing string          // what it sets, as the journal and a person name it
	node  func(In) string // the id of the device
	of    func(hsapi.Node) V
	// want is what the device shall have; it refuses what no device could be given, and check what this one cannot, with
	// the lines of the plan.
	want  func(in In, now time.Time) (V, error)
	check func(ctx context.Context, env core.Env, t tailnet, n hsapi.Node, v V) ([]core.DiffLine, error)
	set   func(ctx context.Context, api hsapi.API, id string, v V) (hsapi.Node, error)
	// final says why what the device had before cannot be given back, "" when it can; nil when it always can.
	final func(before V) string
	// typed is set when the apply asks for the device's name.
	typed bool
}

// state tells the device from another one with its id, on a later server of this host.
func (h setting[In, V]) state(n hsapi.Node, v V) core.StateDoc {
	return doc(map[string]any{"createdAt": second(n.CreatedAt), h.thing: v})
}

func (h setting[In, V]) value(d core.StateDoc) (v V, err error) {
	var state map[string]json.RawMessage
	if err = json.Unmarshal(d.State, &state); err == nil {
		err = json.Unmarshal(state[h.thing], &v)
	}
	if err != nil {
		err = fmt.Errorf("headscale: read the %s that a device had before: %w", h.thing, err)
	}
	return v, err
}

func (h setting[In, V]) prepare(ctx context.Context, env core.Env, in In) (t tailnet, n hsapi.Node, v V, diff []core.DiffLine, err error) {
	if v, err = h.want(in, env.Clock.Now()); err != nil {
		return t, n, v, nil, err
	}
	if t, err = h.m.tailnet(ctx, env); err != nil {
		return t, n, v, nil, err
	}
	if n, err = nodeWith(h.node(in), t.nodes); err != nil {
		return t, n, v, nil, err
	}
	diff, err = h.check(ctx, env, t, n, v)
	return t, n, v, diff, err
}

func (h setting[In, V]) Plan(ctx context.Context, env core.Env, in In) (core.PlanOutcome, error) {
	t, n, v, diff, err := h.prepare(ctx, env, in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	out := core.PlanOutcome{StateHash: stateHash(t.r.ChangeID, n.ID, whose(n), string(h.state(n, h.of(n)).State))}
	if h.typed {
		out.Confirmation = n.Name
	}
	if !same(h.state(n, h.of(n)), h.state(n, v)) {
		out.Diff = append([]core.DiffLine{line(" ", "device %s", whose(n))}, diff...)
	}
	return out, nil
}

func (h setting[In, V]) Apply(ctx context.Context, env core.Env, in In) (wire.Node, error) {
	t, n, v, _, err := h.prepare(ctx, env, in)
	if err != nil {
		return wire.Node{}, err
	}
	before, after := h.state(n, h.of(n)), h.state(n, v)
	if same(before, after) {
		return wireNode(n), lifecycle.KeepUndoWindow(ctx, env.DB, env.ChangeID)
	}
	resource := nodeResource + n.ID
	if _, err := h.m.perform(ctx, env, t.r, h, core.Effect{Kind: core.EffectModify, Resource: resource, Before: before, After: &after}, nil, func() (entry, error) {
		_, err := h.set(ctx, t.api, n.ID, v)
		return entry{resource: resource, state: after}, err
	}); err != nil {
		return wire.Node{}, err
	}
	n, err = h.m.readNode(ctx, env, n.ID)
	return wireNode(n), err
}

func (h setting[In, V]) Verify(ctx context.Context, env core.Env, _ In, _ wire.Node) error {
	return h.m.verify(ctx, env, h)
}

func (h setting[In, V]) Observe(ctx context.Context, env core.Env, e core.Effect) (core.Observation, error) {
	all, err := held(ctx, env, h.m, nodes)
	return observation(e, all, func(n hsapi.Node) bool { return nodeResource+n.ID == e.Resource },
		func(n hsapi.Node) entry { return entry{resource: e.Resource, state: h.state(n, h.of(n))} }), err
}

// refused is why an effect cannot be taken back.
func (h setting[In, V]) refused(e core.Effect) error {
	if h.final == nil {
		return nil
	}
	before, err := h.value(e.Before)
	if err != nil {
		return err
	}
	if why := h.final(before); why != "" {
		return refuse(errcode.UndoConflict, "%s", why)
	}
	return nil
}

func (h setting[In, V]) UndoCheck(ctx context.Context, env core.Env, effects []core.Effect) error {
	for _, e := range effects {
		if e.State == core.EffectMade {
			if err := h.refused(e); err != nil {
				return err
			}
		}
	}
	return h.m.undoable(ctx, env, h, effects, "the device is gone", "somebody changed this about the device since")
}

func (h setting[In, V]) Inverse(ctx context.Context, env core.Env, e core.Effect) (core.InverseResult, error) {
	before, err := h.value(e.Before)
	if err == nil {
		err = h.refused(e)
	}
	if err != nil {
		return core.InverseResult{}, core.Definite(err)
	}
	r, api, err := h.m.open(ctx, env)
	if err != nil {
		return core.InverseResult{}, core.Definite(err)
	}
	_, err = h.set(ctx, api, strings.TrimPrefix(e.Resource, nodeResource), before)
	return h.m.inverse(ctx, env, r, h, e, err)
}

func (h setting[In, V]) restore(ctx context.Context, _ core.Env, api hsapi.API, obs core.Observation, to core.StateDoc) error {
	if same(obs.Current, to) {
		return nil
	}
	v, err := h.value(to)
	if err == nil {
		_, err = h.set(ctx, api, strings.TrimPrefix(obs.Resource, nodeResource), v)
	}
	return err
}

func (m module) nodeRename() setting[wire.NodeRenameInput, string] {
	return setting[wire.NodeRenameInput, string]{m: m, thing: "name",
		node: func(in wire.NodeRenameInput) string { return in.Node },
		of:   func(n hsapi.Node) string { return n.Name },
		want: func(in wire.NodeRenameInput, _ time.Time) (string, error) {
			if !nodeNameForm.MatchString(in.Name) {
				return "", invalid("/name", "a device's name is 1 to 63 lower-case letters, digits and hyphens, and neither starts nor ends with a hyphen")
			}
			return in.Name, nil
		},
		check: func(_ context.Context, _ core.Env, t tailnet, n hsapi.Node, name string) ([]core.DiffLine, error) {
			if slices.ContainsFunc(t.nodes, func(o hsapi.Node) bool { return o.ID != n.ID && o.Name == name }) {
				return nil, refuseAt(errcode.HeadscaleNameTaken, "/name", "another device is called %s", name)
			}
			return []core.DiffLine{line("-", "name %s.%s", n.Name, t.r.BaseDomain), line("+", "name %s.%s", name, t.r.BaseDomain)}, nil
		},
		set: func(ctx context.Context, api hsapi.API, id, name string) (hsapi.Node, error) {
			return api.RenameNode(ctx, id, name)
		},
	}
}

// owner is who a device belongs to: a user, or nobody when it has tags.
type owner struct {
	User string   `json:"user,omitempty"`
	Tags []string `json:"tags,omitempty"`
}

func (m module) nodeTags() setting[wire.NodeTagsInput, owner] {
	return setting[wire.NodeTagsInput, owner]{m: m, thing: "owner",
		node: func(in wire.NodeTagsInput) string { return in.Node },
		of:   func(n hsapi.Node) owner { return owner{User: n.User, Tags: sorted(n.Tags)} },
		want: func(in wire.NodeTagsInput, _ time.Time) (owner, error) { return owner{Tags: sorted(in.Tags)}, nil },
		check: func(ctx context.Context, env core.Env, t tailnet, n hsapi.Node, v owner) ([]core.DiffLine, error) {
			if err := m.ownedTags(ctx, env, t, v.Tags); err != nil {
				return nil, err
			}
			diff := changes(n.Tags, v.Tags, func(tag string) string { return tag })
			if len(n.Tags) == 0 {
				diff = append([]core.DiffLine{line("-", "its owner %s; with tags it belongs to nobody, and only signing it in again gives it back: this cannot be undone", n.User)}, diff...)
			}
			return diff, nil
		},
		set: func(ctx context.Context, api hsapi.API, id string, v owner) (hsapi.Node, error) {
			return api.SetTags(ctx, id, v.Tags)
		},
		final: func(before owner) string {
			if len(before.Tags) > 0 {
				return ""
			}
			return "the device belonged to " + before.User + " before it had tags, and only signing it in again gives it back"
		},
	}
}

// changes are the lines of a plan that turns one list into another.
func changes(from, to []string, say func(string) string) []core.DiffLine {
	var out []core.DiffLine
	add := func(op string, list, other []string) {
		for _, x := range list {
			if l := line(op, "%s", say(x)); !slices.Contains(other, x) && !slices.Contains(out, l) {
				out = append(out, l)
			}
		}
	}
	add("-", from, to)
	add("+", to, from)
	return out
}

func (m module) nodeRoutes() setting[wire.NodeRoutesInput, []string] {
	return setting[wire.NodeRoutesInput, []string]{m: m, thing: "routes",
		node: func(in wire.NodeRoutesInput) string { return in.Node },
		of:   func(n hsapi.Node) []string { return sorted(n.Approved) },
		want: func(in wire.NodeRoutesInput, _ time.Time) ([]string, error) {
			var out []string
			for _, text := range in.Routes {
				p, err := netip.ParsePrefix(text)
				switch {
				case err != nil || p != p.Masked():
					return nil, invalid("/routes", fmt.Sprintf("%q is not a network, such as 10.0.0.0/24", text))
				case p.Bits() == 0:
					out = append(out, "0.0.0.0/0", "::/0")
				default:
					out = append(out, p.String())
				}
			}
			return sorted(out), nil
		},
		check: func(_ context.Context, _ core.Env, _ tailnet, n hsapi.Node, routes []string) ([]core.DiffLine, error) {
			known := slices.Concat(n.Offered, n.Approved)
			for _, r := range routes {
				if !slices.Contains(known, r) && (!internet(r) || !slices.ContainsFunc(known, internet)) {
					return nil, refuseAt(errcode.InvalidInput, "/routes", "%s does not offer a way to %s", n.Name, wayTo(r))
				}
			}
			return changes(sorted(n.Approved), routes, func(r string) string { return "way to " + wayTo(r) + " through it" }), nil
		},
		set: func(ctx context.Context, api hsapi.API, id string, routes []string) (hsapi.Node, error) {
			return api.SetRoutes(ctx, id, routes)
		},
	}
}

func wayTo(route string) string {
	if internet(route) {
		return "the internet"
	}
	return route
}

// expires is when a device has to sign in again, nil for never.
func expires(n hsapi.Node) *time.Time {
	if n.Expires == nil {
		return nil
	}
	at := n.Expires.UTC()
	return &at
}

func signInAgain(at *time.Time) string {
	if at == nil {
		return "it never has to sign in again"
	}
	return "it has to sign in again on " + at.UTC().Format("2 Jan 2006, 15:04 MST")
}

// wholeSeconds is a time as the server keeps it whatever becomes of its digits below the second.
func wholeSeconds(t time.Time) *time.Time {
	t = t.UTC().Truncate(time.Second)
	return &t
}

func setExpiry(ctx context.Context, api hsapi.API, id string, at *time.Time) (hsapi.Node, error) {
	return api.SetExpiry(ctx, id, at)
}

func (m module) nodeExpiry() setting[wire.NodeExpiryInput, *time.Time] {
	return setting[wire.NodeExpiryInput, *time.Time]{m: m, thing: "expires",
		node: func(in wire.NodeExpiryInput) string { return in.Node }, of: expires, set: setExpiry,
		want: func(in wire.NodeExpiryInput, now time.Time) (*time.Time, error) {
			if in.Expires == nil {
				return nil, nil
			}
			at := wholeSeconds(*in.Expires)
			if !at.After(now) {
				return nil, invalid("/expires", "this time has passed")
			}
			return at, nil
		},
		check: func(_ context.Context, env core.Env, _ tailnet, n hsapi.Node, at *time.Time) ([]core.DiffLine, error) {
			diff := []core.DiffLine{line("-", "%s", signInAgain(n.Expires)), line("+", "%s", signInAgain(at))}
			if signedOut(n, env.Clock.Now()) {
				diff = []core.DiffLine{line("+", "%s; it is signed out now and comes back by itself, or once Tailscale restarts on it", signInAgain(at))}
			}
			return diff, nil
		},
	}
}

func (m module) nodeExpire() setting[wire.NodeInput, *time.Time] {
	return setting[wire.NodeInput, *time.Time]{m: m, thing: "expires", typed: true,
		node: func(in wire.NodeInput) string { return in.Node }, of: expires, set: setExpiry,
		want: func(_ wire.NodeInput, now time.Time) (*time.Time, error) { return wholeSeconds(now), nil },
		check: func(_ context.Context, env core.Env, _ tailnet, n hsapi.Node, _ *time.Time) ([]core.DiffLine, error) {
			if signedOut(n, env.Clock.Now()) {
				return nil, invalid("/node", n.Name+" is signed out already")
			}
			return []core.DiffLine{line("-", "its sign-in: it leaves the network at once and keeps its name and addresses"),
				line(" ", "it comes back when it signs in again, or when this change is undone: by itself, or once Tailscale restarts on it")}, nil
		},
	}
}

type nodeDelete struct{ m module }

// nodeEntry is a device that a change added or deletes, by what stays while it is there.
func nodeEntry(n hsapi.Node) entry {
	return entry{resource: nodeResource + n.ID, state: doc(map[string]any{"createdAt": second(n.CreatedAt), "user": n.User})}
}

func (m module) observeNode(ctx context.Context, env core.Env, e core.Effect) (core.Observation, error) {
	all, err := held(ctx, env, m, nodes)
	return observation(e, all, func(n hsapi.Node) bool { return nodeResource+n.ID == e.Resource }, nodeEntry), err
}

func (h nodeDelete) prepare(ctx context.Context, env core.Env, in wire.NodeInput) (tailnet, hsapi.Node, error) {
	t, err := h.m.tailnet(ctx, env)
	if err != nil {
		return t, hsapi.Node{}, err
	}
	n, err := nodeWith(in.Node, t.nodes)
	return t, n, err
}

func (h nodeDelete) Plan(ctx context.Context, env core.Env, in wire.NodeInput) (core.PlanOutcome, error) {
	t, n, err := h.prepare(ctx, env, in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	return core.PlanOutcome{Diff: []core.DiffLine{line("-", "device %s, %s", whose(n), strings.Join(n.Addresses, ", ")),
		line(" ", "it leaves the network at once; when it signs in again it is a new device with other addresses")},
		Confirmation: n.Name, StateHash: stateHash(t.r.ChangeID, n.ID, second(n.CreatedAt), whose(n))}, nil
}

func (h nodeDelete) Apply(ctx context.Context, env core.Env, in wire.NodeInput) (wire.Node, error) {
	t, n, err := h.prepare(ctx, env, in)
	if err != nil {
		return wire.Node{}, err
	}
	return wireNode(n), h.m.remove(ctx, env, t.r, observer(h.m.observeNode), nodeEntry(n), t.api.DeleteNode(ctx, n.ID))
}

func (h nodeDelete) Verify(ctx context.Context, env core.Env, in wire.NodeInput, _ wire.Node) error {
	all, err := ask(ctx, env, h.m, nodes)
	if err == nil && slices.ContainsFunc(all, func(n hsapi.Node) bool { return n.ID == in.Node }) {
		err = fmt.Errorf("headscale: the server still knows the device %s", in.Node)
	}
	return err
}
