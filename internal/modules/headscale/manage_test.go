package headscale

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
)

// TestNodePlansRefuse: what a device cannot be given is refused in the plan, before the server is asked to change
// anything.
func TestNodePlansRefuse(t *testing.T) {
	r := peopled(t)
	r.done("node.expire", wire.NodeInput{Node: "2"})
	changes := 0
	r.setStep(func(step string) error {
		if !strings.HasPrefix(step, "GET ") {
			changes++
		}
		return nil
	})
	past := rigT0.Add(-time.Hour)
	for _, tt := range []struct {
		name, action string
		in           any
		code         errcode.Code
		words        string
	}{
		{"a tag that the policy does not name", "node.set-tags", wire.NodeTagsInput{Node: "1", Tags: []string{"tag:server", "tag:web"}}, errcode.InvalidInput, "tag:web is not among the tagOwners"},
		{"the name of another device", "node.rename", wire.NodeRenameInput{Node: "1", Name: "laptop"}, errcode.HeadscaleNameTaken, "another device is called laptop"},
		{"a name that is none", "node.rename", wire.NodeRenameInput{Node: "1", Name: "Web 1"}, errcode.InvalidInput, "lower-case"},
		{"a network that it never offered", "node.set-routes", wire.NodeRoutesInput{Node: "1", Routes: []string{"10.0.0.0/24", "10.9.0.0/24"}}, errcode.InvalidInput, "web-1 does not offer a way to 10.9.0.0/24"},
		{"the internet that it never offered", "node.set-routes", wire.NodeRoutesInput{Node: "3", Routes: []string{"::/0"}}, errcode.InvalidInput, "laptop does not offer a way to the internet"},
		{"an address in place of a network", "node.set-routes", wire.NodeRoutesInput{Node: "1", Routes: []string{"10.0.0.1/24"}}, errcode.InvalidInput, "is not a network"},
		{"a time that has passed", "node.set-expiry", wire.NodeExpiryInput{Node: "1", Expires: &past}, errcode.InvalidInput, "has passed"},
		{"a device that is signed out", "node.expire", wire.NodeInput{Node: "2"}, errcode.InvalidInput, "web-2 is signed out already"},
		{"a device that nobody knows", "node.delete", wire.NodeInput{Node: "9"}, errcode.NotFound, "no device"},
		{"a user with a device", "user.delete", wire.UserInput{User: "1"}, errcode.HeadscaleInUse, "laptop still has 1 device: laptop"},
		{"a user that is there", "user.create", wire.UserCreateInput{Name: "laptop"}, errcode.HeadscaleNameTaken, "there is a user laptop already"},
		{"a key for nobody", "key.create", wire.KeyCreateInput{ExpiresInSeconds: 3600}, errcode.InvalidInput, "or the user"},
		{"a key with an unknown tag", "key.create", wire.KeyCreateInput{Tags: []string{"tag:web"}, ExpiresInSeconds: 3600}, errcode.InvalidInput, "tagOwners"},
	} {
		_, err := r.plan(tt.action, tt.in)
		refuses(t, tt.name, err, tt.code, tt.words)
	}
	if changes != 0 {
		t.Errorf("the plans made %d calls that change something", changes)
	}
}

// TestNodeUndo: each change of a device is taken back to the state before, but for tags on a person's device, whose
// owner the server has forgotten.
func TestNodeUndo(t *testing.T) {
	r := peopled(t)
	r.done("node.set-routes", wire.NodeRoutesInput{Node: "1", Routes: []string{"10.1.0.0/24"}})
	r.done("policy.set", wire.PolicySetInput{Base: read[wire.Policy](r, "policy.get").Hash, Text: strings.Replace(firstPolicy, `"tag:server": []`, `"tag:server": [], "tag:web": []`, 1)})
	soon := rigT0.Add(30 * 24 * time.Hour)
	for _, tt := range []struct {
		action string
		in     any
		has    func(n wire.Node) bool
		plan   string
	}{
		{"node.rename", wire.NodeRenameInput{Node: "1", Name: "db-1"}, func(n wire.Node) bool { return n.Name == "db-1" && n.Hostname == "web-1" }, "+ name db-1.tailnet.internal"},
		{"node.set-tags", wire.NodeTagsInput{Node: "1", Tags: []string{"tag:web", "tag:web"}}, func(n wire.Node) bool { return slices.Equal(n.Tags, []string{"tag:web"}) }, "- tag:server\n+ tag:web"},
		{"node.set-routes", wire.NodeRoutesInput{Node: "1", Routes: []string{"10.0.0.0/24", "0.0.0.0/0"}}, func(n wire.Node) bool {
			return n.ExitNode.Approved && reflect.DeepEqual(n.Routes, []wire.Route{{Prefix: "10.0.0.0/24", Approved: true, Serving: true}, {Prefix: "10.1.0.0/24"}})
		}, "- way to 10.1.0.0/24 through it\n+ way to the internet through it\n+ way to 10.0.0.0/24 through it"},
		{"node.set-expiry", wire.NodeExpiryInput{Node: "1", Expires: &soon}, func(n wire.Node) bool { return n.Expires != nil && n.Expires.Equal(soon) }, "+ it has to sign in again on 22 Jan 2027"},
		{"node.expire", wire.NodeInput{Node: "1"}, func(n wire.Node) bool { return n.Expires != nil && !n.Expires.After(rigT0) }, "- its sign-in"},
	} {
		before := r.device("web-1")
		p, err := r.plan(tt.action, tt.in)
		if err != nil || !strings.Contains(text(p), "  device web-1 with tag:server\n") || !strings.Contains(text(p), tt.plan) || (p.Confirmation == "web-1") != (tt.action == "node.expire") {
			t.Errorf("%s: the plan asks for %q, %v\n%s", tt.action, p.Confirmation, err, text(p))
		}
		c := r.done(tt.action, tt.in)
		if n := decoded[wire.Node](r, c.Output); !tt.has(n) {
			t.Errorf("%s left the device as %+v", tt.action, n)
		}
		if tt.action != "node.expire" {
			if p, err := r.plan(tt.action, tt.in); err != nil || len(p.Diff) != 0 {
				t.Errorf("%s: planned again: %v\n%s", tt.action, err, text(p))
			}
		}
		r.undone(c)
		if after := r.device("web-1"); !reflect.DeepEqual(after, before) {
			t.Errorf("the undo of %s left the device as %+v, want %+v", tt.action, after, before)
		}
	}

	c := r.done("node.set-tags", wire.NodeTagsInput{Node: "3", Tags: []string{"tag:server"}})
	_, err := r.undo(c.ID)
	refuses(t, "the undo of tags on a person's device", err, errcode.UndoConflict, "belonged to laptop")
	if n := r.device("laptop"); n.User != "" || !slices.Equal(n.Tags, []string{"tag:server"}) {
		t.Errorf("the refused undo left the device as %+v", n)
	}
}

// TestRegisterKnownDevice: a device that the server knew signs in under its old name, and the undo signs it out and
// keeps it. One that had tags belongs to the person from then on, which no undo can change.
func TestRegisterKnownDevice(t *testing.T) {
	r := peopled(t)
	before := r.device("laptop")
	r.done("node.expire", wire.NodeInput{Node: before.ID})
	c := r.done("node.register", wire.NodeRegisterInput{Code: "https://hs.example.com/register/" + r.docker.server().Wait("laptop"), User: "laptop"})
	out := decoded[wire.Registered](r, c.Output)
	if !out.Again || out.ID != before.ID || out.Name != "laptop" || out.NodeKey == before.NodeKey || out.Expires != nil {
		t.Errorf("the device that signed in again is %+v, want the one from before with another key", out)
	}
	r.undone(c)
	if n := r.device("laptop"); n.ID != before.ID || n.Expires == nil || n.Expires.After(rigT0) || n.User != "laptop" {
		t.Errorf("the undo left the device as %+v, want it signed out", n)
	}

	c = r.done("node.register", wire.NodeRegisterInput{Code: r.docker.server().Wait("web-1"), User: "laptop"})
	if out = decoded[wire.Registered](r, c.Output); !out.Again || out.User != "laptop" || len(out.Tags) != 0 {
		t.Errorf("the device with tags is %+v after it signed in for a person", out)
	}
	_, err := r.undo(c.ID)
	refuses(t, "the undo for a device that had tags", err, errcode.UndoConflict, "tag:server before")
	if n := r.device("web-1"); n.Expires != nil {
		t.Errorf("the refused undo left the device as %+v", n)
	}
}

// TestRegisterRefuses: a link of another server, a text that is no code and a code that was used are refused, and a
// user added for a device that did not come in is not left behind.
func TestRegisterRefuses(t *testing.T) {
	r := peopled(t)
	code := r.docker.server().Wait("phone")
	for name, tt := range map[string]struct {
		in    wire.NodeRegisterInput
		words string
	}{
		"a link of another server": {wire.NodeRegisterInput{Code: "https://hs.other.com/register/" + code, User: "laptop"}, "at hs.other.com, not at hs.example.com"},
		"a text that is no code":   {wire.NodeRegisterInput{Code: "hskey-auth-" + code[14:], User: "laptop"}, "neither the code"},
		"a link without a code":    {wire.NodeRegisterInput{Code: "https://hs.example.com/register/", User: "laptop"}, "neither the code"},
		"a user that is not there": {wire.NodeRegisterInput{Code: code, User: "alice"}, "no user alice"},
	} {
		_, err := r.plan("node.register", tt.in)
		refuses(t, name, err, errcode.InvalidInput, tt.words)
	}
	c := r.done("node.register", wire.NodeRegisterInput{Code: code, User: "alice", CreateUser: true})
	again := r.apply("node.register", wire.NodeRegisterInput{Code: code, User: "bob", CreateUser: true})
	if again.State != core.StateFailed || again.Error.Code != string(errcode.HeadscaleCodeUnknown) {
		t.Errorf("a used code ended %s: %+v, want %s", again.State, again.Error, errcode.HeadscaleCodeUnknown)
	}
	names := func() (out []string) {
		for _, u := range read[wire.Users](r, "user.list").Users {
			out = append(out, u.Name)
		}
		return out
	}
	if got := names(); !slices.Equal(got, []string{"alice", "laptop"}) {
		t.Errorf("the users are %q, want none for the device that did not come in", got)
	}
	r.docker.server().SetOnline("phone", true)
	r.undone(c)
	if got := names(); !slices.Equal(got, []string{"laptop"}) || len(read[wire.Nodes](r, "node.list").Nodes) != 3 {
		t.Errorf("the undo left the users %q and %d devices", got, len(read[wire.Nodes](r, "node.list").Nodes))
	}
}

// TestLocksPerObject: the change of one device ends neither the undo of another device's nor that of a change of the
// container, and a later change of the same device ends the undo of the earlier one.
func TestLocksPerObject(t *testing.T) {
	r := newRig(t)
	r.leave("0.29.9")
	r.docker.server().Join("web-1", true, "tag:server")
	r.docker.server().Join("web-2", true, "tag:server")
	run := r.deploy(wire.RunInput{Domain: rigDomain, UseExisting: true})
	one := r.done("node.rename", wire.NodeRenameInput{Node: "1", Name: "db-1"})
	two := r.done("node.rename", wire.NodeRenameInput{Node: "2", Name: "db-2"})
	tomorrow := r.clock.Now().Add(24 * time.Hour)
	later := r.done("node.set-expiry", wire.NodeExpiryInput{Node: "2", Expires: &tomorrow})
	r.undone(one)
	_, err := r.undo(two.ID)
	refuses(t, "the undo of an earlier change of the same device", err, errcode.UndoConflict, "a later change")
	r.undone(later)
	if n := r.device("web-1"); n.ID != "1" || r.device("db-2").ID != "2" {
		t.Errorf("the undo left the devices as %+v", n)
	}
	r.undone(run)

	r = outdated(t)
	update := r.done("server.update", wire.UpdateInput{})
	r.done("node.rename", wire.NodeRenameInput{Node: "1", Name: "db-1"})
	r.done("apikey.renew", wire.APIKeyInput{Force: true})
	r.undone(update)
	r.serves(older, "db-1", "laptop", "web-2")
	update = r.done("server.update", wire.UpdateInput{})
	r.done("server.restart", wire.RestartInput{})
	_, err = r.undo(update.ID)
	refuses(t, "the undo of an update after a restart", err, errcode.UndoConflict, "a later change")
}

// TestUndoBeforeNothing: a change that finds nothing to do is no later change, so the one before it can still be undone.
func TestUndoBeforeNothing(t *testing.T) {
	r := outdated(t)
	web := r.device("web-1").ID
	for _, tt := range []struct {
		name string
		in   any
	}{
		{"server.update", wire.UpdateInput{}},
		{"relays.apply", wire.RelaysInput{Relays: []wire.Relay{office}}},
		{"policy.set", wire.PolicySetInput{Base: read[wire.Policy](r, "policy.get").Hash, Text: `{"tagOwners": {"tag:server": []}}`}},
		{"node.rename", wire.NodeRenameInput{Node: web, Name: "edge"}},
		{"node.set-routes", wire.NodeRoutesInput{Node: web, Routes: []string{"10.0.0.0/24"}}},
	} {
		first := r.done(tt.name, tt.in)
		if p, err := r.plan(tt.name, tt.in); err != nil || len(p.Diff) != 0 {
			t.Fatalf("the second %s plans %v\n%s", tt.name, err, text(p))
		}
		r.done(tt.name, tt.in)
		r.undone(first)
	}
}

// TestPlanHash: a plan stays good while devices come and go and keys are used, and not when what it changes has changed.
func TestPlanHash(t *testing.T) {
	r := peopled(t)
	r.done("key.create", wire.KeyCreateInput{Tags: []string{"tag:server"}, ExpiresInSeconds: 3600})
	apply := func(p core.PlanView) error {
		t.Helper()
		_, err := r.engine.Apply(t.Context(), rigAdmin, p.PlanID, core.ApplyOptions{Confirmation: p.Confirmation})
		return err
	}
	type change struct {
		action string
		in     any
	}
	var plans []core.PlanView
	for _, c := range []change{
		{"node.set-routes", wire.NodeRoutesInput{Node: "1", Routes: []string{"10.0.0.0/24"}}},
		{"node.delete", wire.NodeInput{Node: "2"}},
		{"key.revoke", wire.KeyRevokeInput{Key: "1"}},
	} {
		p, err := r.plan(c.action, c.in)
		if err != nil {
			t.Fatal(err)
		}
		plans = append(plans, p)
	}
	s := r.docker.server()
	s.SetOnline("web-1", false)
	s.SetOnline("web-2", false)
	s.UseKeys()
	for _, p := range plans {
		if err := apply(p); err != nil {
			t.Errorf("%s is refused after a device went offline and a key was used: %v", p.Action, err)
		}
	}
	p, err := r.plan("node.set-routes", wire.NodeRoutesInput{Node: "1", Routes: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.somebody().SetRoutes(t.Context(), "1", []string{"10.1.0.0/24"}); err != nil {
		t.Fatal(err)
	}
	refuses(t, "a plan for routes that changed since", apply(p), errcode.PlanStateChanged, "")
}

// TestLostAnswers: when the server's answer is lost, what it holds decides, also when it is silent for a while. Of a
// key made that way nothing is left. A change whose agent stops in between is interrupted, holds no lock and can be
// undone.
func TestLostAnswers(t *testing.T) {
	soon := rigT0.Add(time.Hour)
	for _, tt := range []struct {
		name   string // "" for the action's
		action string
		in     func(r *rig) any
		step   string
	}{
		{"", "user.create", func(*rig) any { return wire.UserCreateInput{Name: "alice"} }, "POST /api/v1/user"},
		{"", "user.delete", func(r *rig) any {
			u, err := r.somebody().CreateUser(t.Context(), "bob")
			if err != nil {
				t.Fatal(err)
			}
			return wire.UserInput{User: u.ID}
		}, "DELETE /api/v1/user/2"},
		{"", "node.register", func(r *rig) any { return wire.NodeRegisterInput{Code: r.docker.server().Wait("phone"), User: "laptop"} }, "POST /api/v1/auth/register"},
		{"node.register again, with a new user", "node.register", func(r *rig) any {
			return wire.NodeRegisterInput{Code: r.docker.server().Wait("laptop"), User: "alice", CreateUser: true}
		}, "POST /api/v1/auth/register"},
		{"", "node.rename", func(*rig) any { return wire.NodeRenameInput{Node: "1", Name: "db-1"} }, "POST /api/v1/node/1/rename/db-1"},
		{"", "node.set-tags", func(*rig) any { return wire.NodeTagsInput{Node: "3", Tags: []string{"tag:server"}} }, "POST /api/v1/node/3/tags"},
		{"", "node.set-routes", func(*rig) any { return wire.NodeRoutesInput{Node: "1", Routes: []string{"10.0.0.0/24"}} }, "POST /api/v1/node/1/approve_routes"},
		{"", "node.set-expiry", func(*rig) any { return wire.NodeExpiryInput{Node: "1", Expires: &soon} }, "POST /api/v1/node/1/expire"},
		{"", "node.expire", func(*rig) any { return wire.NodeInput{Node: "1"} }, "POST /api/v1/node/1/expire"},
		{"", "node.delete", func(*rig) any { return wire.NodeInput{Node: "1"} }, "DELETE /api/v1/node/1"},
		{"", "key.create", func(*rig) any { return wire.KeyCreateInput{User: "laptop", ExpiresInSeconds: 3600} }, "POST /api/v1/preauthkey"},
		{"", "key.revoke", func(r *rig) any {
			r.done("key.create", wire.KeyCreateInput{User: "laptop", ExpiresInSeconds: 3600})
			return wire.KeyRevokeInput{Key: "1"}
		}, "DELETE /api/v1/preauthkey"},
		{"", "policy.set", func(r *rig) any {
			return wire.PolicySetInput{Base: read[wire.Policy](r, "policy.get").Hash, Text: `{"tagOwners": {"tag:server": []}}`}
		}, "PUT /api/v1/policy"},
	} {
		if tt.name == "" {
			tt.name = tt.action
		}
		// lose has the call end like err, and the server silent for the next few.
		lose := func(r *rig, err error) {
			var mu sync.Mutex // the server is asked by several at once
			silent := 0
			r.setStep(func(step string) error {
				mu.Lock()
				defer mu.Unlock()
				if step == tt.step && silent == 0 {
					silent = 4
					return err
				}
				if silent > 1 {
					silent--
					return errSilent
				}
				return nil
			})
		}
		held := func(r *rig) string {
			r.setStep(nil)
			return string(mustJSON(t, []any{read[wire.Users](r, "user.list"), read[wire.Nodes](r, "node.list"), read[wire.JoinKeys](r, "key.list"), read[wire.Policy](r, "policy.get").Text}))
		}
		effects := func(r *rig, c core.ChangeView) (states []core.EffectState) {
			all, err := r.engine.Effects(t.Context(), c.ID)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range all {
				states = append(states, e.State)
			}
			return states
		}
		t.Run(tt.name+" was done", func(t *testing.T) {
			r := peopled(t)
			in := tt.in(r)
			before := held(r)
			lose(r, errLost)
			c := r.apply(tt.action, in)
			switch after := held(r); {
			case tt.action == "key.create":
				if c.State != core.StateFailed || c.Error.Code != string(errcode.HeadscaleNotReady) || !strings.Contains(c.Error.Message, "deleted again") || after != before {
					t.Errorf("the key whose text is lost ended the change %s: %+v, and left\n%s", c.State, c.Error, after)
				}
			case c.State != core.StateCompleted || after == before || slices.Contains(effects(r, c), core.EffectSkipped):
				t.Errorf("the change ended %s with the effects %q: %+v, and left\n%s", c.State, effects(r, c), c.Error, after)
			}
		})
		t.Run(tt.name+" was not done", func(t *testing.T) {
			r := peopled(t)
			in := tt.in(r)
			before := held(r)
			lose(r, errSilent)
			c := r.apply(tt.action, in)
			if after := held(r); c.State != core.StateFailed || c.Error.Code != string(errcode.HeadscaleNotReady) || slices.Contains(effects(r, c), core.EffectMade) || after != before {
				t.Errorf("the change ended %s with the effects %q: %+v, and left\n%s\nin place of\n%s", c.State, effects(r, c), c.Error, after, before)
			}
		})
		if slices.Contains([]string{"user.delete", "node.delete", "key.revoke"}, tt.action) {
			continue // these have no undo and no effect
		}
		t.Run(tt.name+" when the agent stops", func(t *testing.T) {
			r := peopled(t)
			in := tt.in(r)
			before := held(r)
			reached, release := make(chan struct{}), make(chan struct{})
			t.Cleanup(func() { close(release) })
			r.docker.hang = func() {
				close(reached)
				<-release
			}
			lose(r, errLost)
			p, err := r.plan(tt.action, in)
			if err != nil {
				t.Fatal(err)
			}
			started := make(chan core.ChangeView, 1)
			go func() {
				c, err := r.engine.Apply(context.Background(), rigAdmin, p.PlanID, core.ApplyOptions{Confirmation: p.Confirmation})
				if err != nil {
					t.Error(err)
				}
				started <- c
			}()
			select {
			case <-reached:
			case <-time.After(20 * time.Second):
				t.Fatal("the change never came there")
			}
			r.clock.Advance(time.Minute) // an apply that takes longer answers the change as it is
			c := <-started
			r.open()
			if c = r.ended(c.ID); c.State != core.StateInterrupted || r.count("SELECT count(*) FROM core_locks") != 0 || slices.Contains(effects(r, c), core.EffectSkipped) {
				t.Fatalf("the change ended %s with the effects %q: %+v", c.State, effects(r, c), c.Error)
			}
			if held(r) == before {
				t.Error("the server did nothing")
			}
			if tt.action == "node.set-tags" {
				return
			}
			r.undone(c)
			if after := held(r); after != before {
				t.Errorf("the undo left\n%s\nin place of\n%s", after, before)
			}
		})
	}
}

func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// TestKeyShownOnce: a key is told once, to whoever made it, and to nobody by a list, a change or a record.
func TestKeyShownOnce(t *testing.T) {
	r := peopled(t)
	c := r.done("key.create", wire.KeyCreateInput{Tags: []string{"tag:server"}, ExpiresInSeconds: 3600, ForHost: "h2"})
	_, err := r.engine.TakeOutput(t.Context(), core.Principal{Actor: "user:u2", UserID: "u2", Scope: core.ScopeAdmin}, c.ID)
	refuses(t, "somebody else takes the key", err, errcode.ChangeNotFound, "")
	raw, err := r.engine.TakeOutput(t.Context(), rigAdmin, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	out := decoded[wire.NewJoinKey](r, raw)
	if !strings.HasPrefix(out.Key, out.Prefix+"-") || !slices.Equal(out.Tags, []string{"tag:server"}) || out.Expires.Sub(rigT0) < time.Hour || out.Expires.Sub(rigT0) > time.Hour+time.Second {
		t.Fatalf("the key is %+v", out)
	}
	_, err = r.engine.TakeOutput(t.Context(), rigAdmin, c.ID)
	refuses(t, "the key is taken again", err, errcode.ChangeNotFound, "")
	list := read[wire.JoinKeys](r, "key.list")
	if len(list.Keys) != 1 || list.Keys[0].Prefix != out.Prefix {
		t.Errorf("the keys are %+v", list)
	}
	secret := out.Key[strings.LastIndexByte(out.Key, '-')+1:]
	if said := string(mustJSON(t, []any{c, list, r.journal.Entries()})) + r.log.String(); strings.Contains(said, secret) {
		t.Error("the key can be read elsewhere")
	}
}

// TestPolicyChanged: a policy that somebody changed since the editor was opened is not written over, in the plan and
// between the plan and the apply.
func TestPolicyChanged(t *testing.T) {
	r := peopled(t)
	base := read[wire.Policy](r, "policy.get").Hash
	const theirs, mine = `{"tagOwners": {"tag:theirs": []}}`, `{"tagOwners": {"tag:mine": []}}`
	p, err := r.plan("policy.set", wire.PolicySetInput{Base: base, Text: mine})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.somebody().SetPolicy(t.Context(), theirs); err != nil {
		t.Fatal(err)
	}
	_, err = r.engine.Apply(t.Context(), rigAdmin, p.PlanID, core.ApplyOptions{})
	refuses(t, "the apply", err, errcode.HeadscalePolicyChanged, "since you opened it")
	for _, in := range []wire.PolicySetInput{{Base: base, Text: mine}, {Base: base, AddCacheLine: true}} {
		_, err = r.plan("policy.set", in)
		refuses(t, "the plan", err, errcode.HeadscalePolicyChanged, "since you opened it")
	}
	if got := read[wire.Policy](r, "policy.get"); got.Text != theirs || !slices.Equal(got.Tags, []string{"tag:theirs"}) {
		t.Errorf("the policy is %+v, want the other person's", got)
	}
}

// TestPolicySetUndo: a policy is stored as it was typed, one that the server refuses while it stores it does not stay in
// use, and the undo brings back the text before, unless somebody changed the policy since.
func TestPolicySetUndo(t *testing.T) {
	r := peopled(t)
	const next = "// Mine.\n{\n\t\"tagOwners\": {\"tag:server\": []}, // a comment\n}\n"
	set := func(text string) wire.PolicySetInput {
		return wire.PolicySetInput{Base: read[wire.Policy](r, "policy.get").Hash, Text: text}
	}
	c := r.done("policy.set", set(next))
	if got := read[wire.Policy](r, "policy.get"); got.Text != next || r.docker.server().PolicyInUse() != next {
		t.Errorf("the policy is %q, want it as it was typed", got.Text)
	}
	r.docker.server().RefusePolicy("user not found: bob@")
	bad := r.apply("policy.set", set(`{"ssh": []}`))
	if bad.State != core.StateFailed || bad.Error.Code != string(errcode.HeadscalePolicyInvalid) || !strings.Contains(bad.Error.Message, "bob@") {
		t.Errorf("the refused policy ended %s: %+v", bad.State, bad.Error)
	}
	if got := r.docker.server().PolicyInUse(); got != next {
		t.Errorf("after the refusal devices go by %q, want the policy before", got)
	}
	r.undone(c)
	if got := read[wire.Policy](r, "policy.get").Text; got != firstPolicy {
		t.Errorf("the undo left the policy %q, want the text before", got)
	}
	c = r.done("policy.set", set(next))
	later := r.done("policy.set", set(`{}`))
	if err := r.engine.Purge(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.undone(later)
	r.undone(c)
	if got := read[wire.Policy](r, "policy.get").Text; got != firstPolicy {
		t.Errorf("two undos in turn left the policy %q, want the text before both changes", got)
	}

	c = r.done("policy.set", set(next))
	if _, err := r.somebody().SetPolicy(t.Context(), `{}`); err != nil {
		t.Fatal(err)
	}
	_, err := r.undo(c.ID)
	refuses(t, "the undo after somebody else's change", err, errcode.UndoConflict, "somebody changed the policy")
}

// TestPolicyNotStored: a policy that the server uses and does not store is out of use when the change or the undo has
// failed, whether it refused it or never answered. When that cannot be done either, the change says what does it.
func TestPolicyNotStored(t *testing.T) {
	const next = `{"tagOwners": {"tag:server": []}}`
	const hint = "; the server may go by this change all the same: restart it, and it goes by what it has stored"
	for _, lost := range []bool{false, true} {
		for _, again := range []bool{true, false} {
			t.Run(fmt.Sprintf("answer lost %v, then another call works %v", lost, again), func(t *testing.T) {
				r := peopled(t)
				// refuse has the server use the next policy and refuse it, and then take one again or not.
				refuse := func() {
					r.docker.server().RefusePolicy("user not found: bob@")
					first := true
					r.setStep(func(step string) error {
						switch {
						case step != "PUT /api/v1/policy":
							return nil
						case first && lost:
							first = false
							return errLost
						case first:
							first = false
							return nil
						case !again:
							return errSilent
						}
						return nil
					})
				}
				in := wire.PolicySetInput{Base: read[wire.Policy](r, "policy.get").Hash, Text: next}
				refuse()
				c := r.apply("policy.set", in)
				if got := r.docker.server().PolicyInUse(); c.State != core.StateFailed || strings.HasSuffix(c.Error.Message, hint) == again || (got == firstPolicy) != again {
					t.Errorf("the change ended %s, %+v, and devices go by %q", c.State, c.Error, got)
				}
				if n := r.count("SELECT count(*) FROM core_locks"); n != 0 {
					t.Errorf("%d locks are held", n)
				}
				r.setStep(nil)
				r.done("server.restart", wire.RestartInput{})
				if got := r.docker.server().PolicyInUse(); got != firstPolicy {
					t.Errorf("after a restart devices go by %q", got)
				}

				c = r.done("policy.set", in)
				refuse()
				u, err := r.undo(c.ID)
				if got := r.docker.server().PolicyInUse(); err != nil || u.State != core.StateNeedsRepair || strings.Contains(u.Error.Message, hint) == again || (got == next) != again {
					t.Errorf("the undo ended %s, %v, %+v, and devices go by %q", u.State, err, u.Error, got)
				}
				r.setStep(nil)
				r.undone(c)
				if got := r.docker.server().PolicyInUse(); got != firstPolicy || read[wire.Policy](r, "policy.get").Text != firstPolicy {
					t.Errorf("after the undo went through devices go by %q", got)
				}
			})
		}
	}
}

// TestDeviceNotStored: while the server cannot store a change of a device it goes by it all the same. The change that
// failed has taken it back, so that a device whose sign-out failed is shown as signed in and can be signed out again.
func TestDeviceNotStored(t *testing.T) {
	soon := rigT0.Add(time.Hour)
	for _, tt := range []struct {
		name, action string
		in           func(r *rig) any
		stays        bool // what the server goes by cannot be taken back
	}{
		{"a name", "node.rename", func(*rig) any { return wire.NodeRenameInput{Node: "1", Name: "db-1"} }, false},
		{"tags", "node.set-tags", func(*rig) any { return wire.NodeTagsInput{Node: "1", Tags: []string{"tag:web"}} }, false},
		{"tags of a person's device", "node.set-tags", func(*rig) any { return wire.NodeTagsInput{Node: "3", Tags: []string{"tag:web"}} }, true},
		{"routes", "node.set-routes", func(*rig) any { return wire.NodeRoutesInput{Node: "1", Routes: []string{"10.0.0.0/24"}} }, false},
		{"an expiry", "node.set-expiry", func(*rig) any { return wire.NodeExpiryInput{Node: "1", Expires: &soon} }, false},
		{"a sign-out", "node.expire", func(*rig) any { return wire.NodeInput{Node: "3"} }, false},
		{"a deletion", "node.delete", func(*rig) any { return wire.NodeInput{Node: "1"} }, false},
		{"a new user", "user.create", func(*rig) any { return wire.UserCreateInput{Name: "alice"} }, false},
		{"a new device", "node.register", func(r *rig) any { return wire.NodeRegisterInput{Code: r.docker.server().Wait("phone"), User: "laptop"} }, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := peopled(t)
			r.done("policy.set", wire.PolicySetInput{Base: read[wire.Policy](r, "policy.get").Hash, Text: strings.Replace(firstPolicy, `"tag:server": []`, `"tag:server": [], "tag:web": []`, 1)})
			in := tt.in(r)
			held := func() string {
				return string(mustJSON(t, []any{read[wire.Users](r, "user.list"), read[wire.Nodes](r, "node.list")}))
			}
			before := held()
			r.docker.server().FillDisk()
			for range 2 { // asked again, it fails for the same reason
				c := r.apply(tt.action, in)
				const hint = "; the server may go by this change all the same: restart it, and it goes by what it has stored"
				if c.State != core.StateFailed || !strings.Contains(c.Error.Message, "disk is full") || strings.HasSuffix(c.Error.Message, hint) != tt.stays {
					t.Errorf("the change ended %s: %+v", c.State, c.Error)
				}
				if now := held(); (now != before) != tt.stays || r.count("SELECT count(*) FROM core_locks") != 0 {
					t.Errorf("it left\n%s\nin place of\n%s", now, before)
				}
				if tt.stays {
					r.docker.server().Restart()
				}
			}
			if now := held(); now != before {
				t.Errorf("the restarted server goes by\n%s\nin place of\n%s", now, before)
			}
			r.docker.server().ClearDisk()
			c := r.done(tt.action, in)
			after := held()
			if tt.stays || tt.action == "node.delete" {
				return
			}
			r.docker.server().FillDisk()
			if u, err := r.undo(c.ID); err != nil || u.State != core.StateNeedsRepair || !strings.Contains(u.Error.Message, "disk is full") || held() != after {
				t.Errorf("the undo ended %s, %v, %+v, and left\n%s\nin place of\n%s", u.State, err, u.Error, held(), after)
			}
			r.docker.server().ClearDisk()
			r.undone(c)
			if now := held(); now != before {
				t.Errorf("the undo left\n%s\nin place of\n%s", now, before)
			}
		})
	}

	// The device signs in under its new key before the server refuses it.
	t.Run("a device that signs in again", func(t *testing.T) {
		r := peopled(t)
		r.done("node.expire", wire.NodeInput{Node: "3"})
		in := wire.NodeRegisterInput{Code: r.docker.server().Wait("laptop"), User: "laptop"}
		r.docker.server().FillDisk()
		if c := r.apply("node.register", in); c.State != core.StateFailed || !strings.Contains(c.Error.Message, "disk is full") {
			t.Errorf("the change ended %s: %+v", c.State, c.Error)
		}
		if n := r.device("laptop"); n.Expires == nil || n.Expires.After(rigT0) {
			t.Errorf("the refused device is in the network: %+v", n)
		}
		r.docker.server().ClearDisk()
		c := r.done("node.register", in)
		if out := decoded[wire.Registered](r, c.Output); !out.Again || out.Expires != nil {
			t.Errorf("the device that signed in is %+v", out)
		}

		r.docker.server().FillDisk()
		if u, err := r.undo(c.ID); err != nil || u.State != core.StateNeedsRepair || !strings.Contains(u.Error.Message, "which is made: ") || r.device("laptop").Expires != nil {
			t.Errorf("the refused undo ended %s, %v, %+v, and left %+v", u.State, err, u.Error, r.device("laptop"))
		}
		r.docker.server().ClearDisk()
		r.undone(c)
		if n := r.device("laptop"); n.Expires == nil || n.Expires.After(rigT0) {
			t.Errorf("after the undo the device is %+v, want it signed out", n)
		}
	})
}

// TestAddCacheLine: the line is added to any policy that lacks it, and all the rest of the text stays as it was.
func TestAddCacheLine(t *testing.T) {
	const (
		rest  = "// Mine.\n{\n\t// Who may what.\n\t\"tagOwners\": {\"tag:server\": []},\n"
		attr  = `{"target": ["autogroup:member", "autogroup:tagged"], "attr": ["cache-network-maps"]},`
		added = "\n\t// Keep a device's addresses when it restarts while this server is down.\n\t\"nodeAttrs\": [" + attr + "],"
	)
	for name, tt := range map[string]struct{ text, want string }{
		"with it":             {firstPolicy, firstPolicy},
		"without nodeAttrs":   {rest + "}\n", strings.Replace(rest, "{", "{"+added, 1) + "}\n"},
		"without any section": {"{}", "{" + added + "\n}"},
		"for people alone": {rest + "\t\"nodeAttrs\": [\n\t\t{\"target\": [\"autogroup:member\"], \"attr\": [\"cache-network-maps\"]}, // phones\n\t],\n}\n",
			rest + "\t\"nodeAttrs\": [\n\t\t" + attr + "\n\t\t{\"target\": [\"autogroup:member\"], \"attr\": [\"cache-network-maps\"]}, // phones\n\t],\n}\n"},
		"for another purpose": {`{"nodeAttrs": [{"target": ["*"], "attr": ["funnel"]}]}`, `{"nodeAttrs": [` + attr + ` {"target": ["*"], "attr": ["funnel"]}]}`},
	} {
		t.Run(name, func(t *testing.T) {
			r := peopled(t)
			if _, err := r.somebody().SetPolicy(t.Context(), tt.text); err != nil {
				t.Fatal(err)
			}
			in := wire.PolicySetInput{Base: read[wire.Policy](r, "policy.get").Hash, AddCacheLine: true}
			p, err := r.plan("policy.set", in)
			if err != nil || (len(p.Diff) == 0) != (tt.want == tt.text) {
				t.Fatalf("the plan is %v\n%s", err, text(p))
			}
			if got := decoded[wire.Policy](r, r.done("policy.set", in).Output); !got.CacheLine || got.Text != tt.want {
				t.Errorf("the policy is, with the line %v,\n%s\nwant\n%s", got.CacheLine, got.Text, tt.want)
			}
		})
	}
}

// TestPolicyPlanLines: the plan of a policy says when devices would lose their addresses, and when the host could lose
// the controller, and only then.
func TestPolicyPlanLines(t *testing.T) {
	r := peopled(t)
	base := read[wire.Policy](r, "policy.get").Hash
	for _, tt := range []struct {
		text              string
		via, cache, tailn bool
	}{
		{firstPolicy + "// more\n", false, false, false},
		{`{"tagOwners": {"tag:server": []}}`, false, true, false},
		{firstPolicy + "// more\n", true, false, true},
	} {
		r.viaTailnet = tt.via
		p, err := r.plan("policy.set", wire.PolicySetInput{Base: base, Text: tt.text})
		if got := text(p); err != nil || strings.Contains(got, "cache-network-maps; one without") != tt.cache || strings.Contains(got, "through a tailnet") != tt.tailn {
			t.Errorf("%q, through a tailnet %v: %v\n%s", tt.text, tt.via, err, got)
		}
	}
	_, err := r.plan("policy.set", wire.PolicySetInput{Base: base, Text: `{"derpMap": {}}`})
	refuses(t, "a policy that the server refuses", err, errcode.HeadscalePolicyInvalid, "derpMap")
}
