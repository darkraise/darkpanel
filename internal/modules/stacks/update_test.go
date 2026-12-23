package stacks

import (
	"context"
	"encoding/json"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/modules/docker/autoupdate"
	"github.com/darkraise/darkpanel/internal/platform"
)

var refUpdate = core.ActionRef{Name: "stacks.stack.update", Version: 1}

func (r *deployRig) updater() stackUpdate { return stackUpdate{m: r.m} }

func (r *deployRig) planUpdate(name string) (core.PlanOutcome, error) {
	return r.updater().Plan(context.Background(), r.planEnv(), UpdateInput{Name: name})
}

// update runs an update's task as rigAdmin and answers its error and its
// effect.
func (r *deployRig) update(name string) (Updated, core.Effect, error) {
	r.t.Helper()
	env, j := r.changeEnv(rigAdmin)
	out, err := r.updater().Task(context.Background(), env, UpdateInput{Name: name})
	list, _ := j.List(context.Background())
	var e core.Effect
	switch {
	case len(list) == 1:
		e = list[0]
	case len(list) > 1:
		r.t.Fatalf("an update journaled %d effects, want at most 1", len(list))
	}
	return out, e, err
}

// deployed is a deploy rig whose stack shop runs commit c1 with web on
// nginx:1, and the image ID web runs.
func deployed(t *testing.T) (*deployRig, string) {
	t.Helper()
	r := newDeployRig(t)
	r.w.commit(c1, map[string]string{"compose.yaml": webCompose})
	r.mustDeploy("shop", c1)
	return r, r.w.running("shop")["web"]
}

func TestUpdateSpec(t *testing.T) {
	r := newRig(t)
	def, ok := r.reg.Action(refUpdate)
	if !ok {
		t.Fatal("stacks.stack.update is not registered")
	}
	s := def.Spec
	if s.Class != core.ClassCompensable || !s.Task || !s.LongRunning || s.ApplyTimeout != 30*time.Minute || s.MinScope != core.ScopeOperate ||
		s.Side != core.SideAgent || s.StepUp || s.UndoStepUp || s.TypedConfirmation {
		t.Errorf("spec = %+v, want a compensable operate task action of 30 minutes", s)
	}
	if s.AnswerLimit() < planTimeout {
		t.Errorf("the plan may take %s, and its answer is waited for %s", planTimeout, s.AnswerLimit())
	}
	keys, err := s.LockKeysFor(json.RawMessage(`{"name":"shop"}`))
	if err != nil || !slices.Equal(keys, []string{"compose:shop", "stacks:shop"}) {
		t.Errorf("locks %q (%v), want compose:shop and stacks:shop", keys, err)
	}
}

func TestStackUpdate(t *testing.T) {
	t.Run("checks the checkout, then pulls and ups the deployed commit", func(t *testing.T) {
		r, first := deployed(t)
		r.w.next["nginx:1"] = "sha256:next"
		at := r.w.mark()
		out, e, err := r.update("shop")
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"config " + r.repo("shop"), "pull --policy always -- web", "up -d --no-build --remove-orphans"}
		if got := r.w.since(at); !slices.Equal(got, want) {
			t.Errorf("events = %q, want %q (no checkout)", got, want)
		}
		if got := r.w.running("shop")["web"]; got != "sha256:next" {
			t.Errorf("web runs %s, want the pulled image", got)
		}
		if out.Name != "shop" || out.Commit != c1 || !slices.Equal(out.Changed, []string{"web"}) {
			t.Errorf("output = %+v, want shop at c1 with web changed", out)
		}
		var before, after deployState
		if err := json.Unmarshal(e.Before.State, &before); err != nil || before.Commit != c1 || before.Images.Services["web"].ID != first {
			t.Errorf("before = %s, want c1 running %s", e.Before.State, first)
		}
		if e.State != core.EffectMade || e.Post == nil || json.Unmarshal(e.Post.State, &after) != nil ||
			after.Images.Services["web"].ID != "sha256:next" || !strings.HasPrefix(e.Resource, "stacks.update:") {
			t.Errorf("effect = %+v, want a made stacks.update effect running sha256:next", e)
		}
		if got := r.deploys("shop"); len(got) != 1 {
			t.Errorf("deploy rows = %+v, want the deploy's row only", got)
		}
		if err := r.updater().Verify(context.Background(), r.planEnv(), UpdateInput{Name: "shop"}, out); err != nil {
			t.Errorf("Verify: %v", err)
		}
		obs, err := r.updater().Observe(context.Background(), r.planEnv(), e)
		if err != nil || string(obs.Current.State) != string(e.Post.State) || !obs.Exclusive {
			t.Errorf("observation = %+v, %v; want the effect's post state", obs, err)
		}
	})

	t.Run("an untrusted checkout that breaks the policy is refused before the pull", func(t *testing.T) {
		r, first := deployed(t)
		if err := os.WriteFile(r.repo("shop")+"/compose.yaml", []byte("services:\n  web:\n    image: nginx:1\n    privileged: true\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		at := r.w.mark()
		_, e, err := r.update("shop")
		wantCode(t, err, errcode.StacksRestricted)
		if got := r.w.since(at); hasEvent(got, "pull") || hasEvent(got, "up ") {
			t.Errorf("events = %q, want no pull or up", got)
		}
		if e.State != core.EffectSkipped || r.w.running("shop")["web"] != first {
			t.Errorf("effect %s, web %s; want skipped and unchanged", e.State, r.w.running("shop")["web"])
		}
		_, err = r.planUpdate("shop")
		wantCode(t, err, errcode.StacksRestricted)

		r.exec("UPDATE stacks_stacks SET trusted = 1 WHERE name = 'shop'")
		at = r.w.mark()
		if _, _, err := r.update("shop"); err != nil {
			t.Fatalf("the update of a trusted stack: %v", err)
		}
		if got := r.w.since(at); !hasEvent(got, "up ") {
			t.Errorf("events = %q, want an up of what the policy refuses", got)
		}
	})

	t.Run("a service that is never pulled stays as it is", func(t *testing.T) {
		r := newDeployRig(t)
		r.w.commit(c1, map[string]string{"compose.yaml": webCompose + "  cache:\n    image: redis:7\n    pull_policy: never\n"})
		r.mustDeploy("shop", c1)
		was := r.w.running("shop")
		r.w.next["nginx:1"], r.w.next["redis:7"] = "sha256:next", "sha256:other"
		pv, err := r.planUpdate("shop")
		if err != nil || !says(pv.Diff, "service cache: redis:7 is not pulled, because the service's pull policy is never") || !says(pv.Diff, "service web: nginx:1 is pulled") {
			t.Errorf("the plan %+v (%v) does not say which images are pulled", pv.Diff, err)
		}
		out, _, err := r.update("shop")
		if err != nil || !slices.Equal(out.Changed, []string{"web"}) || r.w.running("shop")["cache"] != was["cache"] {
			t.Errorf("the update answers %+v, %v and leaves %q", out, err, r.w.running("shop"))
		}
	})

	t.Run("a failure inside the task puts the images back", func(t *testing.T) {
		r, first := deployed(t)
		r.w.next["nginx:1"], r.w.unhealthy["sha256:bad"] = "sha256:bad", true
		at := r.w.mark()
		_, e, err := r.update("shop")
		wantCode(t, err, errcode.Unavailable)
		if core.IsDefinite(err) || !strings.Contains(err.Error(), "put back") {
			t.Errorf("error = %v, want a non-Definite failure saying the images were put back", err)
		}
		repo := r.repo("shop")
		want := []string{"config " + repo, "pull --policy always -- web", "up -d --no-build --remove-orphans", "config " + repo,
			"tag " + first + " nginx:1", "up -d --no-build --pull missing --remove-orphans"}
		if got := r.w.since(at); !slices.Equal(got, want) {
			t.Errorf("events = %q, want %q", got, want)
		}
		if got := r.w.running("shop")["web"]; got != first || e.State != core.EffectSkipped {
			t.Errorf("web runs %s, effect %s; want %s and skipped", got, e.State, first)
		}
		if r.deployedNow("shop") != c1 || len(r.deploys("shop")) != 1 {
			t.Errorf("deployed %s with rows %+v, want c1 and the deploy's row only", r.deployedNow("shop"), r.deploys("shop"))
		}
	})

	t.Run("the undo puts the images back without a checkout", func(t *testing.T) {
		r, first := deployed(t)
		r.w.next["nginx:1"] = "sha256:next"
		_, e, err := r.update("shop")
		if err != nil {
			t.Fatal(err)
		}
		at := r.w.mark()
		env, _ := r.changeEnv(rigAdmin)
		e.UndoTo = &e.Before
		if _, err := r.updater().Inverse(context.Background(), env, e); err != nil {
			t.Fatalf("undo: %v", err)
		}
		got := r.w.since(at)
		if hasEvent(got, "checkout") || !slices.Contains(got, "tag "+first+" nginx:1") || r.w.running("shop")["web"] != first {
			t.Errorf("events = %q, web runs %s; want the tag of %s and its up, no checkout", got, r.w.running("shop")["web"], first)
		}
		if len(r.deploys("shop")) != 1 {
			t.Errorf("deploy rows = %+v, want the deploy's row only", r.deploys("shop"))
		}
	})

	t.Run("refusals", func(t *testing.T) {
		r := newDeployRig(t)
		_, _, err := r.update("shop")
		wantCode(t, err, errcode.InvalidInput)
		_, err = r.planUpdate("shop")
		wantCode(t, err, errcode.InvalidInput)
		_, _, err = r.update("nope")
		wantCode(t, err, errcode.NotFound)

		r, _ = deployed(t)
		r.w.mu.Lock()
		r.w.at[r.repo("shop")] = c2
		r.w.mu.Unlock()
		at := r.w.mark()
		_, _, err = r.update("shop")
		wantCode(t, err, errcode.Unavailable)
		if !core.IsDefinite(err) || len(r.w.since(at)) != 0 {
			t.Errorf("error = %v after events %q; want a Definite refusal before anything ran", err, r.w.since(at))
		}
		r.w.mu.Lock()
		r.w.at[r.repo("shop")] = c1
		r.w.mu.Unlock()

		unlock, ok, err := tryLockStack(r.treeDir + "/shop")
		if err != nil || !ok {
			t.Fatal(err)
		}
		_, err = r.planUpdate("shop")
		unlock()
		wantCode(t, err, errcode.ChangeBusy)
		pv, err := r.planUpdate("shop")
		if err != nil || !says(pv.Diff, "service web") || !says(pv.Diff, c1[:7]) || !says(pv.Diff, "put back") {
			t.Errorf("plan = %+v, %v; want the deployed commit, service web and the rollback", pv.Diff, err)
		}
	})
}

// TestUpdatePlanNamesImages: the plan names the image each service runs,
// and says that another one comes without naming it, since a reference can
// hold a value of the stack's environment.
func TestUpdatePlanNamesImages(t *testing.T) {
	r, _ := deployed(t)
	lines := func() string {
		t.Helper()
		out, err := r.planUpdate("shop")
		if err != nil {
			t.Fatal(err)
		}
		var b strings.Builder
		for _, l := range out.Diff {
			b.WriteString(l.Text + "\n")
		}
		return b.String()
	}
	if got := lines(); !strings.Contains(got, "service web: nginx:1 is pulled, and its container recreated when the image changed\n") {
		t.Errorf("plan = %s, want web's image named", got)
	}
	if err := os.WriteFile(r.repo("shop")+"/compose.yaml", []byte("services:\n  web:\n    image: nginx:S3CRET\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := lines(); strings.Contains(got, "S3CRET") || !strings.Contains(got, "service web: nginx:1 is replaced by the image its configuration names now") {
		t.Errorf("plan = %s, want the other image told without its name", got)
	}
}

// An update writes the stored env values and runs up like a deploy, so its plan
// names the services whose containers were made with others.
func TestUpdatePlanNamesServicesWithAnotherEnv(t *testing.T) {
	const old, now, anew = "0ld-S3CRET", "n3w-S3CRET", ": configuration changed (env values or settings of the stack)"
	r := newDeployRig(t)
	r.w.commit(c1, map[string]string{"compose.yaml": "services:\n  web:\n    image: nginx:1\n    environment:\n      TOKEN: ${TOKEN}\n  db:\n    image: redis:7\n"})
	env := func(token string) {
		r.done(refSecrets, SecretsInput{Name: "shop", Env: map[string]string{"TOKEN": token}})
	}
	plan := func(when string, web bool) core.PlanOutcome {
		t.Helper()
		pv, err := r.planUpdate("shop")
		if err != nil || says(pv.Diff, "service web"+anew) != web || says(pv.Diff, "service db"+anew) || !says(pv.Diff, "service web: nginx:1 is pulled") {
			t.Errorf("%s the plan says %+v (%v), want web's image and, %t, web's new configuration", when, pv.Diff, err, web)
		}
		r.leaks([]string{old, now}, pv)
		return pv
	}
	env(old)
	r.mustDeploy("shop", c1)
	before := plan("after a deploy", false)
	env(now)
	if pv := plan("after an env value changed", true); pv.StateHash == before.StateHash {
		t.Error("a plan made before an env value changed can still be applied, though it does not name web")
	}
	if _, _, err := r.update("shop"); err != nil {
		t.Fatal(err)
	}
	plan("after the update", false)
	r.w.failListAt = r.w.listsSinceUp + 2
	if pv, err := r.planUpdate("shop"); err != nil || !says(pv.Diff, "service db: configuration changed (perhaps env values or settings of the stack)") {
		t.Errorf("without an answer of Docker the plan says %+v (%v), want that it cannot tell", pv.Diff, err)
	}
}

// TestUpdateVectorsPassTheExecRule checks the git command an update adds to
// a deploy's against the production exec rules.
func TestUpdateVectorsPassTheExecRule(t *testing.T) {
	args := []string{"-C", TreeDir + "/shop/" + repoDir, "rev-parse", "HEAD"}
	for _, rule := range platform.ProductionRules() {
		if rule.Path == platform.GitPath && rule.Match(args) == nil {
			return
		}
	}
	t.Errorf("no production exec rule allows git %q", args)
}

func TestUpdateAutoAttemptRecorded(t *testing.T) {
	ctx := context.Background()
	auto := core.Principal{Actor: core.ActorAutoUpdate, Scope: core.ScopeOperate, Source: "service"}
	in := UpdateInput{Name: "shop", AutoDigest: "sha256:d"}
	attempt := func(t *testing.T, r *deployRig, project string) (autoupdate.Attempt, bool) {
		t.Helper()
		a, ok, err := autoupdate.LastAttempt(ctx, r.db, project)
		if err != nil {
			t.Fatal(err)
		}
		a.At = ""
		return a, ok
	}

	t.Run("succeeded", func(t *testing.T) {
		r, _ := deployed(t)
		r.w.next["nginx:1"] = "sha256:next"
		env, _ := r.changeEnv(auto)
		if _, err := r.updater().Task(ctx, env, in); err != nil {
			t.Fatal(err)
		}
		want := autoupdate.Attempt{Project: "shop", Digest: "sha256:d", ChangeID: env.ChangeID, Result: "succeeded"}
		if a, ok := attempt(t, r, "shop"); !ok || a != want {
			t.Errorf("attempt = %+v, %t; want %+v", a, ok, want)
		}
	})

	t.Run("failed after a rollback", func(t *testing.T) {
		r, first := deployed(t)
		r.w.next["nginx:1"], r.w.unhealthy["sha256:bad"] = "sha256:bad", true
		env, _ := r.changeEnv(auto)
		_, err := r.updater().Task(ctx, env, in)
		wantCode(t, err, errcode.Unavailable)
		want := autoupdate.Attempt{Project: "shop", Digest: "sha256:d", ChangeID: env.ChangeID, Result: "failed", Code: string(errcode.Unavailable)}
		if a, ok := attempt(t, r, "shop"); !ok || a != want {
			t.Errorf("attempt = %+v, %t; want %+v", a, ok, want)
		}
		if got := r.w.running("shop")["web"]; got != first {
			t.Errorf("web runs %s after the rollback, want %s", got, first)
		}
	})

	t.Run("refused plan", func(t *testing.T) {
		r, _ := deployed(t)
		env := r.planEnv()
		env.Principal = auto
		if _, err := r.updater().Plan(ctx, env, UpdateInput{Name: "ghost", AutoDigest: "sha256:d"}); errcode.From(err).Code != errcode.NotFound {
			t.Fatalf("plan of an unknown stack: %v", err)
		}
		want := autoupdate.Attempt{Project: "ghost", Digest: "sha256:d", Result: "refused", Code: string(errcode.NotFound)}
		if a, ok := attempt(t, r, "ghost"); !ok || a != want {
			t.Errorf("attempt = %+v, %t; want %+v", a, ok, want)
		}
		refusedAttempt(ctx, env, in, errcode.New(errcode.ChangeBusy, "busy"))
		if a, ok := attempt(t, r, "shop"); ok {
			t.Errorf("a busy plan recorded %+v", a)
		}
		gone, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := r.updater().Plan(gone, env, in); err == nil {
			t.Fatal("a plan whose caller is gone passed")
		}
		if a, ok := attempt(t, r, "shop"); ok {
			t.Errorf("a plan whose caller is gone recorded %+v", a)
		}
	})

	// The commit was resolved in time when it was deployed. The docker service
	// asks again in an hour, as after any plan without an attempt.
	t.Run("plan cut short", func(t *testing.T) {
		r, _ := deployed(t)
		r.m.d.config = 50 * time.Millisecond
		r.w.onConfig = func(ctx context.Context) (core.CmdResult, error) { return core.CmdResult{}, ends(ctx) }
		env := r.planEnv()
		env.Principal = auto
		_, err := r.updater().Plan(ctx, env, in)
		wantCode(t, err, errcode.DockerComposeUnavailable)
		if a, ok := attempt(t, r, "shop"); ok {
			t.Errorf("a plan that ran out of time recorded %+v", a)
		}
	})

	t.Run("cut off", func(t *testing.T) {
		r, _ := deployed(t)
		env, _ := r.changeEnv(auto)
		ended := make(chan struct{})
		r.w.onPull = runtime.Goexit
		go func() {
			defer close(ended)
			_, _ = r.updater().Task(ctx, env, in)
		}()
		<-ended
		want := autoupdate.Attempt{Project: "shop", Digest: "sha256:d", ChangeID: env.ChangeID, Result: autoupdate.Started}
		if a, ok := attempt(t, r, "shop"); !ok || a != want {
			t.Errorf("attempt = %+v, %t; want %+v", a, ok, want)
		}
	})

	t.Run("failed Verify", func(t *testing.T) {
		r, _ := deployed(t)
		env, _ := r.changeEnv(auto)
		out, err := r.updater().Task(ctx, env, in)
		if err != nil {
			t.Fatal(err)
		}
		succeeded, _ := attempt(t, r, "shop")
		for id, ct := range r.w.containers {
			ct.State.Restarting = true
			r.w.containers[id] = ct
		}
		verify := func(ctx context.Context, changeID string) autoupdate.Attempt {
			t.Helper()
			env := env
			env.ChangeID, env.Principal = changeID, core.Principal{Actor: lifecycle.ActorRecovery, Scope: core.ScopeAdmin}
			if err := r.updater().Verify(ctx, env, in, out); err == nil {
				t.Fatal("Verify passed with a restarting container")
			}
			a, _ := attempt(t, r, "shop")
			return a
		}
		closing, cancel := context.WithCancel(ctx)
		cancel()
		if a := verify(closing, env.ChangeID); a != succeeded {
			t.Errorf("a Verify the closing engine stopped recorded %+v, want %+v", a, succeeded)
		}
		if a := verify(ctx, "c-other"); a != succeeded {
			t.Errorf("another change's Verify recorded %+v, want %+v", a, succeeded)
		}
		want := autoupdate.Attempt{Project: "shop", Digest: "sha256:d", ChangeID: env.ChangeID, Result: autoupdate.Failed, Code: string(errcode.Unavailable)}
		if a := verify(ctx, env.ChangeID); a != want {
			t.Errorf("attempt = %+v, want %+v", a, want)
		}
	})

	t.Run("by a person", func(t *testing.T) {
		r, _ := deployed(t)
		r.w.next["nginx:1"] = "sha256:next"
		env, _ := r.changeEnv(rigAdmin)
		if _, err := r.updater().Task(ctx, env, in); err != nil {
			t.Fatal(err)
		}
		if _, err := r.updater().Plan(ctx, r.planEnv(), UpdateInput{Name: "ghost"}); err == nil {
			t.Fatal("plan of an unknown stack succeeded")
		}
		for _, p := range []string{"shop", "ghost"} {
			if a, ok := attempt(t, r, p); ok {
				t.Errorf("an update by a person recorded %+v", a)
			}
		}
	})
}
