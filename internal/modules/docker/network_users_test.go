package docker

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// nuUses gives a container the network of the one called name.
func nuUses(name string) func(*dockerapi.ContainerJSON) {
	return func(c *dockerapi.ContainerJSON) { c.HostConfig.NetworkMode = "container:" + dkID(name) }
}

func nuPaused(c *dockerapi.ContainerJSON) { c.State.Paused = true }

// nuLines are the plan's lines on a shared network.
func nuLines(out core.PlanOutcome) []string {
	var lines []string
	for _, l := range out.Diff {
		if strings.Contains(l.Text, " the network of container ") || strings.Contains(l.Text, "whose network") {
			lines = append(lines, l.Op+l.Text)
		}
	}
	return lines
}

func nuStarted(t *testing.T, h *dkHost, name string) string {
	t.Helper()
	c, ok := h.docker.container(name)
	if !ok {
		t.Fatalf("container %s is gone", name)
	}
	return c.State.StartedAt
}

// A container has no network once the one whose network it uses stopped, until it
// starts again after that one.
func TestContainerRunReconnectsNetworkUsers(t *testing.T) {
	const uses = " uses the network of container web"
	restarted, byHand := "+container side"+uses+", and is restarted after it", "-container asleep"+uses+", and has none from then on until you restart it"
	tests := []struct {
		action   string
		running  bool
		plan     []string
		restarts bool
	}{
		{"docker.container.restart", true, []string{byHand, restarted}, true},
		{"docker.container.restart", false, []string{byHand, restarted}, true},
		{"docker.container.start", false, []string{byHand, restarted}, true},
		{"docker.container.start", true, nil, false},
		{"docker.container.stop", true, []string{"-container asleep" + uses + ", and has none until both have started again", "-container side" + uses + ", and has none until both have started again"}, false},
		{"docker.container.stop", false, nil, false},
	}
	for _, tc := range tests {
		h, k, _ := crSetup(t, tc.running)
		h.docker.put(dkContainer("side", dkRunning, nuUses("web")))
		h.docker.put(dkContainer("asleep", dkRunning, nuPaused, nuUses("web")))
		h.docker.put(dkContainer("down", nuUses("web")))
		h.docker.put(dkContainer("other", dkRunning, nuUses("db")))
		def := crDef(k, tc.action)
		out, err := def.Handler.Plan(context.Background(), h.env(""), crIn("web"))
		if err != nil {
			t.Fatal(err)
		}
		if got := nuLines(out); !slices.Equal(got, tc.plan) {
			t.Errorf("the plan of %s (running: %v) says %q, want %q", tc.action, tc.running, got, tc.plan)
		}
		before := map[string]string{}
		for _, name := range []string{"side", "asleep", "down", "other"} {
			before[name] = nuStarted(t, h, name)
		}
		h.clock.Advance(time.Hour)
		if _, err := def.Handler.Apply(context.Background(), h.env("c1"), crIn("web")); err != nil {
			t.Fatal(err)
		}
		for name, was := range before {
			if now := nuStarted(t, h, name); (now != was) != (tc.restarts && name == "side") {
				t.Errorf("after %s (running: %v) %s started at %s, before it at %s", tc.action, tc.running, name, now, was)
			}
		}
		var made []string
		for _, e := range h.journal.effects() {
			if e.State != core.EffectMade {
				t.Errorf("%s left effect %+v", tc.action, e)
			}
			made = append(made, e.Resource)
		}
		want := []string{containerResource(dkID("web"))}
		if tc.restarts {
			want = append(want, containerResource(dkID("side")))
		}
		if !slices.Equal(made, want) {
			t.Errorf("%s journaled %q, want %q", tc.action, made, want)
		}
	}
}

func TestContainerRunPlanFollowsNetworkUsers(t *testing.T) {
	h, k, _ := crSetup(t, true)
	hash := func() string {
		out, err := k.containerRestart().Handler.Plan(context.Background(), h.env(""), crIn("web"))
		if err != nil {
			t.Fatal(err)
		}
		return out.StateHash
	}
	alone := hash()
	h.docker.put(dkContainer("side", dkRunning, nuUses("web")))
	if hash() == alone {
		t.Error("a plan made before another container used the network has the same state hash")
	}
}

func TestContainerRestartNamesTheUserThatFails(t *testing.T) {
	h, k, d := crSetup(t, true)
	h.docker.put(dkContainer("side", dkRunning, nuUses("web")))
	k.d.docker = &nuFailing{crDocker: d, id: dkID("side"), err: &dockerapi.APIError{StatusCode: 500, Message: "driver failed: address already in use"}}
	_, err := k.containerRestart().Handler.Apply(context.Background(), h.env("c1"), crIn("web"))
	if e := errcode.From(err); err == nil || !strings.HasPrefix(e.Detail, "container web runs, but container side, which uses the network of another one, was not restarted after it") {
		t.Errorf("err = %v", err)
	}
	if core.IsDefinite(err) {
		t.Error("the refusal is marked as one that changed nothing")
	}
	for i, want := range []core.EffectState{core.EffectMade, core.EffectSkipped} {
		if got := h.journal.effects()[i].State; got != want {
			t.Errorf("effect %d is %s, want %s", i+1, got, want)
		}
	}
}

// nuFailing fails to restart one container.
type nuFailing struct {
	*crDocker
	id  string
	err error
}

func (d *nuFailing) RestartContainer(ctx context.Context, id string, timeout time.Duration) error {
	if id == d.id {
		return d.err
	}
	return d.crDocker.RestartContainer(ctx, id, timeout)
}

func TestContainerRestartLeavesWhatABackupHolds(t *testing.T) {
	h, k, _ := crSetup(t, true)
	h.docker.put(dkContainer("side", dkRunning, nuUses("web")))
	k.d.held = func(_ context.Context, id string, _ ...string) error {
		if id == dkID("side") {
			return errcode.New(errcode.ChangeBusy, "a backup holds it")
		}
		return nil
	}
	def := k.containerRestart()
	_, planErr := def.Handler.Plan(context.Background(), h.env(""), crIn("web"))
	_, err := def.Handler.Apply(context.Background(), h.env("c1"), crIn("web"))
	if errcode.From(planErr).Code != errcode.ChangeBusy || errcode.From(err).Code != errcode.ChangeBusy || slices.Contains(h.docker.calls(), "RestartContainer") {
		t.Errorf("plan %v, apply %v and calls %v, want both refused and nothing restarted", planErr, err, h.docker.calls())
	}
}

func TestContainerRestartLeavesWhatABackupTakesMeanwhile(t *testing.T) {
	h, k, _ := crSetup(t, true)
	h.docker.put(dkContainer("side", dkRunning, nuUses("web")))
	k.d.held = func(_ context.Context, id string, _ ...string) error {
		if id == dkID("side") && slices.Contains(h.docker.calls(), "RestartContainer") {
			return errcode.New(errcode.BackupsBusy, "a backup holds it")
		}
		return nil
	}
	was := nuStarted(t, h, "side")
	h.clock.Advance(time.Minute)
	_, err := k.containerRestart().Handler.Apply(context.Background(), h.env("c1"), crIn("web"))
	if e := errcode.From(err); e.Code != errcode.BackupsBusy || !strings.HasSuffix(e.Detail, "a backup holds it") || core.IsDefinite(err) {
		t.Errorf("err = %v, want the backup named and web's restart not denied", err)
	}
	if nuStarted(t, h, "side") != was {
		t.Error("side was restarted while a backup holds it")
	}
	if got := h.journal.effects(); len(got) != 2 || got[1].State != core.EffectSkipped {
		t.Errorf("effects %+v, want that of side skipped", got)
	}
}

func TestUndoOfAStopReconnectsNetworkUsers(t *testing.T) {
	ctx := context.Background()
	h, k, _ := crSetup(t, true)
	h.docker.put(dkContainer("side", dkRunning, nuUses("web")))
	def := k.containerStop()
	if _, err := def.Handler.Apply(ctx, h.env("c1"), crIn("web")); err != nil {
		t.Fatal(err)
	}
	e := h.journal.effects()[0]
	e.State, e.UndoTo = core.EffectUndoing, &e.Before
	was := nuStarted(t, h, "side")
	h.clock.Advance(time.Minute)
	if _, err := def.Handler.Inverse(ctx, h.env("c1"), e); err != nil {
		t.Fatal(err)
	}
	if nuStarted(t, h, "side") == was {
		t.Error("the undo left side without a network")
	}
}

func TestContainerRemoveNamesNetworkUsers(t *testing.T) {
	h, k, _ := crSetup(t, false)
	h.docker.put(dkContainer("side", nuUses("web")))
	out, err := k.containerRemove().Handler.Plan(context.Background(), h.env(""), crIn("web"))
	want := []string{"-container side uses the network of container web: once that one is removed, it has none and does not start again until it is made anew too"}
	if err != nil || !slices.Equal(nuLines(out), want) {
		t.Errorf("the plan says %q (%v), want %q", nuLines(out), err, want)
	}
}

// Compose starts what it started before in the containers of its project alone.
func TestComposeReconnectsNetworkUsers(t *testing.T) {
	ctx := context.Background()
	const starts = " uses the network of container shop-web-1, and is restarted after it"
	for _, tc := range []struct {
		verb    string
		def     func(dk) core.ActionDef
		running bool
		plan    []string
		again   []string
	}{
		{"restart", dk.composeRestart, true, []string{"+container outside" + starts}, []string{"outside"}},
		{"up", dk.composeUp, false, []string{"+container outside" + starts, "+container shop-side-1" + starts}, []string{"outside", "shop-side-1"}},
		{"up", dk.composeUp, true, nil, nil},
	} {
		w := newUpWorld(t)
		w.declare(`{"side": {"image": "nginx:1.27", "network_mode": "service:web"}, "web": `+csNginx+`}`, "")
		w.add("side", 1, dkRunning, nuUses("shop-web-1"), func(c *dockerapi.ContainerJSON) { c.NetworkSettings.Networks = nil })
		w.h.docker.put(dkContainer("outside", dkRunning, nuUses("shop-web-1")))
		if !tc.running {
			w.add("web", 1)
		}
		def := tc.def(w.h.dk())
		out, err := w.plan(def)
		if err != nil {
			t.Fatal(err)
		}
		if got := nuLines(out); !slices.Equal(got, tc.plan) {
			t.Errorf("the plan of %s says %q, want %q", tc.verb, got, tc.plan)
		}
		env := w.h.env("chg1")
		w.h.clock.Advance(time.Hour)
		env.Exec = cuExec{Runner: w.h, before: func(c core.Cmd) {
			switch {
			case slices.Contains(c.Args, "restart"):
				_ = w.h.docker.RestartContainer(ctx, "shop-web-1", 0)
				w.h.clock.Advance(time.Second)
				_ = w.h.docker.RestartContainer(ctx, "shop-side-1", 0)
			case slices.Contains(c.Args, "up"):
				_, _ = w.h.docker.StartContainer(ctx, "shop-web-1")
			}
			w.h.clock.Advance(time.Second)
		}}
		calls := len(w.h.docker.calls())
		if _, err := def.Handler.Apply(ctx, env, json.RawMessage(cuInput)); err != nil {
			t.Fatal(err)
		}
		web, _ := w.h.docker.container("shop-web-1")
		for _, name := range []string{"outside", "shop-side-1"} {
			c, _ := w.h.docker.container(name)
			if tc.plan != nil && !startedBefore(web, c) {
				t.Errorf("after %s %s started at %s and shop-web-1 at %s", tc.verb, name, c.State.StartedAt, web.State.StartedAt)
			}
		}
		n := 0
		for _, c := range w.h.docker.calls()[calls:] {
			if c == "RestartContainer" {
				n++
			}
		}
		if tc.verb == "restart" {
			n -= 2
			if e := w.h.journal.effects(); len(e) != 3 || e[2].Resource != containerResource(dkID("outside")) || e[2].State != core.EffectMade {
				t.Errorf("the restart journaled %+v, want the container outside the project too", e)
			}
		}
		if n != len(tc.again) {
			t.Errorf("%s restarted %d containers itself, want %q", tc.verb, n, tc.again)
		}
	}
}

func TestComposePlansNameWhatLosesItsNetwork(t *testing.T) {
	w := newUpWorld(t)
	w.declare(`{"side": {"image": "nginx:1.27", "network_mode": "service:web"}, "web": `+csNginx+`}`, "")
	w.add("side", 1, dkRunning, nuUses("shop-web-1"), func(c *dockerapi.ContainerJSON) { c.NetworkSettings.Networks = nil })
	w.h.docker.put(dkContainer("outside", nuUses("shop-web-1")))
	const lost = "-container outside uses the network of container shop-web-1: once that one is %s, it has none and does not start again until it is made anew too"
	recreated, removed := strings.Replace(lost, "%s", "recreated", 1), strings.Replace(lost, "%s", "removed", 1)
	check := func(verb string, def core.ActionDef, want ...string) {
		t.Helper()
		out, err := w.plan(def)
		if err != nil || !slices.Equal(nuLines(out), want) {
			t.Errorf("the plan of %s says %q (%v), want %q", verb, nuLines(out), err, want)
		}
	}
	k := w.h.dk()
	check("an up that changes nothing", k.composeUp())
	check("down", k.composeDown(), removed)
	check("update", k.composeUpdate(), recreated)
	w.hashes("side " + uwHash + "\nweb another\n")
	const along = "+service side is recreated along with service web, whose network, processes or IPC it uses"
	check("up", k.composeUp(), along, recreated)
	w.declare(`{"side": {"image": "nginx:1.27", "network_mode": "container:shop-web-1"}, "web": `+csNginx+`}`, "")
	w.hashes("side " + uwHash + "\nweb another\n")
	check("up of a service that names the container", k.composeUp(), along, recreated)

	w.declare(`{"chain": {"image": "nginx:1.27", "network_mode": "container:shop-side-1"}, "side": {"image": "nginx:1.27", "network_mode": "container:shop-web-1"}, "web": `+csNginx+`}`, "")
	w.add("chain", 1, dkRunning, nuUses("shop-side-1"), func(c *dockerapi.ContainerJSON) { c.NetworkSettings.Networks = nil })
	w.hashes("chain " + uwHash + "\nside " + uwHash + "\nweb another\n")
	const further = "+service chain is recreated along with service side, whose network, processes or IPC it uses"
	check("up of a chain of names", k.composeUp(), along, further, recreated)

	w.hashes("chain " + uwHash + "\nside " + uwHash + "\nweb " + uwHash + "\n")
	w.add("side", 1, dkRunning, nuUses("an earlier web"), func(c *dockerapi.ContainerJSON) { c.NetworkSettings.Networks = nil })
	const gone = "+service side is recreated, because the container whose network, processes or IPC it uses is gone"
	check("up after web was made anew", k.composeUp(), gone, further)
	check("update after web was made anew", k.composeUpdate(), gone, recreated)
	web, _ := w.h.docker.container("shop-web-1")
	if err := w.h.docker.RemoveContainer(context.Background(), web.ID, dockerapi.RemoveContainerOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	check("up after web was removed", k.composeUp(), gone, further)
	w.declare(`{"side": {"image": "nginx:1.27", "network_mode": "container:other"}}`, "")
	check("up without the container that side names", k.composeUp())
	w.h.docker.put(dkContainer("other"))
	check("up while the one that side names does not run", k.composeUp())
	w.h.docker.put(dkContainer("other", dkRunning))
	check("up while the one that side names runs", k.composeUp(), gone, "-container shop-chain-1 uses the network of container shop-side-1: once that one is recreated, it has none and does not start again until it is made anew too")
}

// A restart reaches those alone that use the network of the container itself.
func TestPlansNameWhoUsesARestartedUser(t *testing.T) {
	const by = ", and has none from then on until you restart it"
	h, k, _ := crSetup(t, true)
	h.docker.put(dkContainer("side", dkRunning, nuUses("web")))
	hash := func(def core.ActionDef, want ...string) string {
		t.Helper()
		out, err := def.Handler.Plan(context.Background(), h.env(""), crIn("web"))
		if err != nil || !slices.Equal(nuLines(out), want) {
			t.Errorf("the plan says %q (%v), want %q", nuLines(out), err, want)
		}
		return out.StateHash
	}
	const side, stopped = "+container side uses the network of container web, and is restarted after it", "-container side uses the network of container web, and has none until both have started again"
	alone := hash(k.containerRestart(), side)
	h.docker.put(dkContainer("chain", dkRunning, nuUses("side")))
	h.docker.put(dkContainer("down", nuUses("side")))
	h.docker.put(dkContainer("last", dkRunning, nuUses("chain")))
	const chain, last = "-container chain uses the network of container side" + by, "-container last uses the network of container chain" + by
	if hash(k.containerRestart(), side, chain, last) == alone {
		t.Error("a plan made before another container used the network of side has the same state hash")
	}
	hash(k.containerStop(), stopped, chain, last)

	w := newUpWorld(t)
	w.declare(`{"side": {"image": "nginx:1.27", "network_mode": "service:web"}, "web": `+csNginx+`}`, "")
	w.add("web", 1)
	w.add("side", 1, dkRunning, nuUses("shop-web-1"), func(c *dockerapi.ContainerJSON) { c.NetworkSettings.Networks = nil })
	w.h.docker.put(dkContainer("outside", dkRunning, nuUses("shop-side-1")))
	const uses, project = " uses the network of container ", "+container shop-side-1 uses the network of container shop-web-1, and is restarted after it"
	check := func(verb string, def core.ActionDef, want ...string) {
		t.Helper()
		out, err := w.plan(def)
		if err != nil || !slices.Equal(nuLines(out), want) {
			t.Errorf("the plan of %s says %q (%v), want %q", verb, nuLines(out), err, want)
		}
	}
	check("up", w.h.dk().composeUp(), project, "-container outside"+uses+"shop-side-1"+by)
	check("restart", w.h.dk().composeRestart(), "+container outside"+uses+"shop-side-1, and is restarted after it")
}

func TestInspectNamesWhoseNetworkIsUsed(t *testing.T) {
	h, k, _ := crSetup(t, true)
	h.docker.put(dkContainer("side", dkRunning, nuUses("web")))
	check := func(when, of string, lost bool) {
		t.Helper()
		d, err := containerInspectHandler{k: k}.Read(context.Background(), h.env(""), ContainerInput{Container: "side"})
		if err != nil || d.NetworkOf != of || d.NetworkLost != lost {
			t.Errorf("%s: the network of %q, lost: %v (%v); want that of %q, lost: %v", when, d.NetworkOf, d.NetworkLost, err, of, lost)
		}
	}
	check("both run", "web", false)
	ctx := context.Background()
	if err := h.docker.RestartContainer(ctx, "web", 0); err != nil {
		t.Fatal(err)
	}
	check("web started again", "web", true)
	h.clock.Advance(time.Second)
	if err := h.docker.RestartContainer(ctx, "side", 0); err != nil {
		t.Fatal(err)
	}
	check("side did too", "web", false)
	if err := h.docker.RemoveContainer(ctx, "web", dockerapi.RemoveContainerOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	check("web is gone", dkID("web")[:12], true)
	if d, err := (containerInspectHandler{k: k}).Read(ctx, h.env(""), ContainerInput{Container: "side"}); err != nil || len(d.Networks) != 0 {
		t.Errorf("networks %v (%v)", d.Networks, err)
	}
}
