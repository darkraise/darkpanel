package stacks

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

var (
	refTrust   = core.ActionRef{Name: "stacks.stack.trust", Version: 1}
	refUntrust = core.ActionRef{Name: "stacks.stack.untrust", Version: 1}
)

const privilegedCompose = "services:\n  web:\n    image: nginx:1\n    privileged: true\n"

func TestTrustSpec(t *testing.T) {
	r := newRig(t)
	for _, c := range []struct {
		ref                core.ActionRef
		stepUp, undoStepUp bool
	}{{refTrust, true, false}, {refUntrust, false, true}} {
		def, ok := r.reg.Action(c.ref)
		if !ok {
			t.Fatalf("%s is not registered", c.ref.Name)
		}
		s := def.Spec
		if s.Class != core.ClassCompensable || s.StepUp != c.stepUp || s.UndoStepUp != c.undoStepUp || s.ApplyTimeout != 30*time.Second ||
			s.LongRunning || s.MinScope != core.ScopeAdmin || s.Side != core.SideAgent || s.Task || s.TypedConfirmation {
			t.Errorf("%s: spec = %+v", c.ref.Name, s)
		}
		keys, err := s.LockKeysFor(json.RawMessage(`{"name":"shop"}`))
		if err != nil || !slices.Equal(keys, []string{"compose:shop", "stacks:shop"}) {
			t.Errorf("%s locks %q (%v), want compose:shop and stacks:shop", c.ref.Name, keys, err)
		}
	}
}

func TestTrust(t *testing.T) {
	r := newDeployRig(t)
	r.w.commit(c1, map[string]string{"compose.yaml": privilegedCompose})
	_, _, err := r.deploy("shop", c1)
	wantCode(t, err, errcode.StacksRestricted)

	pv, err := r.plan(refTrust, TrustInput{Name: "shop"})
	if err != nil || !says(pv.Diff, "trusted with root") {
		t.Fatalf("trust plan = %+v, %v", pv.Diff, err)
	}
	trusted := r.done(refTrust, TrustInput{Name: "shop"})
	if !r.row("shop").Trusted || !r.list()[0].Trusted {
		t.Fatalf("after trust the stack is not trusted: %+v", r.list())
	}
	r.mustDeploy("shop", c1)
	_, err = r.plan(refTrust, TrustInput{Name: "shop"})
	wantCode(t, err, errcode.InvalidInput)

	t.Run("the undo of trust restores the policy", func(t *testing.T) {
		if v := r.rig.undo(trusted.ID); v.State != core.StateReverted {
			t.Fatalf("undo ended %s: %+v", v.State, v.Error)
		}
		if r.row("shop").Trusted {
			t.Error("the stack is still trusted after the undo of trust")
		}
		_, _, err := r.update("shop")
		wantCode(t, err, errcode.StacksRestricted)
	})

	t.Run("untrust restores the policy and its undo trusts again", func(t *testing.T) {
		r.done(refTrust, TrustInput{Name: "shop"})
		pv, err := r.plan(refUntrust, TrustInput{Name: "shop"})
		if err != nil || !says(pv.Diff, "no longer trusted") {
			t.Fatalf("untrust plan = %+v, %v", pv.Diff, err)
		}
		untrusted := r.done(refUntrust, TrustInput{Name: "shop"})
		if r.row("shop").Trusted || r.list()[0].Trusted {
			t.Fatal("the stack is still trusted after untrust")
		}
		_, _, err = r.update("shop")
		wantCode(t, err, errcode.StacksRestricted)
		_, err = r.plan(refUntrust, TrustInput{Name: "shop"})
		wantCode(t, err, errcode.InvalidInput)
		if v := r.rig.undo(untrusted.ID); v.State != core.StateReverted {
			t.Fatalf("undo ended %s: %+v", v.State, v.Error)
		}
		if !r.row("shop").Trusted {
			t.Error("the undo of untrust did not trust the stack again")
		}
	})

	t.Run("an edit between plan and apply changes the plan", func(t *testing.T) {
		r := newRig(t)
		r.done(refCreate, shopHTTPS)
		pv, err := r.plan(refTrust, TrustInput{Name: "shop"})
		if err != nil {
			t.Fatal(err)
		}
		r.done(refEdit, EditInput{Name: "shop", Branch: ptr("next")})
		_, err = r.engine.Apply(t.Context(), rigAdmin, pv.PlanID, core.ApplyOptions{})
		wantCode(t, err, errcode.PlanStateChanged)
	})
}
