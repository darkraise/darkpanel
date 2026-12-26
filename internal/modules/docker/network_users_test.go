package docker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/docker/dstate"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// nuUses gives a container the network of the one called name.
func nuUses(name string) func(*dockerapi.ContainerJSON) {
	return func(c *dockerapi.ContainerJSON) { c.HostConfig.NetworkMode = "container:" + dkID(name) }
}

// nuFurther is what a plan says of one that uses the network of one that loses its own.
const nuFurther = ", and has none from then on: first give that one its network again, then restart this one, or make it anew when that one was made anew"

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

func TestContainerRestartNamesAllThatFail(t *testing.T) {
	h, k, d := crSetup(t, true)
	for name, of := range map[string]string{"one": "web", "two": "web", "behind": "two"} {
		h.docker.put(dkContainer(name, dkRunning, nuUses(of)))
	}
	k.d.docker = &nuFailing{crDocker: d, id: dkID("one"), also: dkID("two"), err: &dockerapi.APIError{StatusCode: 500, Message: "placeholder"}}
	h.clock.Advance(time.Minute)
	_, err := k.containerRestart().Handler.Apply(context.Background(), h.env("c1"), crIn("web"))
	got := errcode.From(err).Detail
	for _, name := range []string{"but container one, which", "container two was not restarted either", "container behind runs without a network now"} {
		if !strings.Contains(got, name) {
			t.Errorf("err = %v, want %q", err, name)
		}
	}
}

func TestContainerRestartNamesWhatIsStoppedNow(t *testing.T) {
	h, k, _ := crSetup(t, true)
	for name, of := range map[string]string{"one": "web", "two": "web", "behind": "two"} {
		h.docker.put(dkContainer(name, dkRunning, nuUses(of)))
	}
	k.d.docker = &nuDocker{fakeDocker: h.docker, taken: "one two"}
	h.clock.Advance(time.Minute)
	_, err := k.containerRestart().Handler.Apply(context.Background(), h.env("c1"), crIn("web"))
	const want = "container web runs, but container one, which uses the network of another one, is stopped now and did not start again: container one: port 8080 is already in use on this host; " +
		"stop what uses it, or publish another port; container two is stopped now; container behind runs without a network now"
	if got := errcode.From(err).Detail; got != want {
		t.Errorf("the change says %q, want %q", got, want)
	}
}

// nuDeadline is a context whose deadline comes nearer with each container that dies
// only when it is killed.
type nuDeadline struct {
	context.Context
	d *nuDocker
}

func (c nuDeadline) Deadline() (time.Time, bool) {
	c.d.mu.Lock()
	defer c.d.mu.Unlock()
	return time.Now().Add(45*time.Second - time.Duration(len(c.d.timeouts))*(stopTimeout+time.Second/4)), true
}

// A restart that is cut off would keep the lock of the host's Docker.
func TestContainerRestartOfALongChainEndsInTime(t *testing.T) {
	h, k, _ := crSetup(t, true)
	of := "web"
	for _, name := range []string{"one", "two", "three", "four", "five"} {
		h.docker.put(dkContainer(name, dkRunning, nuUses(of)))
		of = name
	}
	d := &nuDocker{fakeDocker: h.docker}
	k.d.docker = d
	h.clock.Advance(time.Minute)
	_, err := k.containerRestart().Handler.Apply(nuDeadline{context.Background(), d}, h.env("c1"), crIn("web"))
	const want = "container web runs, but container four, which uses the network of another one, was not restarted after it and has none now: " +
		"the change had no time left for it; restart it now; container five runs without a network now"
	if got := errcode.From(err); got.Code != errcode.DockerNotPossible || got.Detail != want {
		t.Errorf("the change says %s: %q, want %q", got.Code, got.Detail, want)
	}
	for _, e := range h.journal.effects() {
		var name string
		for _, n := range []string{"web", "one", "two", "three", "four", "five"} {
			if e.Resource == containerResource(dkID(n)) {
				name = n
			}
		}
		if want := map[bool]core.EffectState{true: core.EffectSkipped, false: core.EffectMade}[name == "four" || name == "five"]; e.State != want {
			t.Errorf("the effect on %s is %s, want %s", name, e.State, want)
		}
	}
}

// nuFailing fails to restart one container, or two.
type nuFailing struct {
	*crDocker
	id, also string
	err      error
}

func (d *nuFailing) RestartContainer(ctx context.Context, id string, timeout time.Duration) error {
	if id == d.id || id == d.also {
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

// One that a backup keeps stopped starts at its end, which the stop would prevent.
func TestContainerStopNamesWhatABackupHolds(t *testing.T) {
	h, k, _ := crSetup(t, true)
	h.docker.put(dkContainer("held", nuUses("web")))
	h.docker.put(dkContainer("down", nuUses("web"), func(c *dockerapi.ContainerJSON) {
		c.Mounts = []dockerapi.MountPoint{{Type: "volume", Name: "data"}}
	}))
	h.docker.put(dkContainer("unknown", nuUses("web")))
	k.d.held = func(_ context.Context, id string, volumes ...string) error {
		switch {
		case id == dkID("held") || slices.Contains(volumes, "data"):
			return errcode.New(errcode.BackupsBusy, "a backup holds it")
		case id == dkID("unknown"):
			return errors.New("the stop-state file cannot be read")
		}
		return nil
	}
	out, err := k.containerStop().Handler.Plan(context.Background(), h.env(""), crIn("web"))
	want := []string{"-container held uses the network of container web: a backup or a restore stopped it, and it does not start again until that one runs"}
	if err != nil || !slices.Equal(nuLines(out), want) {
		t.Errorf("the plan says %q (%v), want %q", nuLines(out), err, want)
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
			if e := w.h.journal.effects(); len(e) != 3 || e[1].Resource != containerResource(dkID("outside")) || e[1].State != core.EffectMade || e[2].Resource != containerResource(web.ID) {
				t.Errorf("the restart journaled %+v, want the container outside the project too, and the owner of the network last", e)
			}
		}
		if n != len(tc.again) {
			t.Errorf("%s restarted %d containers itself, want %q", tc.verb, n, tc.again)
		}
	}
}

// Compose starts a stopped container at once, while the one whose network it uses is
// still stopping: it has the old network then, and none once that one runs again.
func TestComposeRestartReconnectsAUserThatWasStopped(t *testing.T) {
	ctx := context.Background()
	const web, side, outside = "shop-web-1", "shop-side-1", "outside"
	w := newUpWorld(t)
	w.declare(`{"side": {"image": "nginx:1.27", "network_mode": "container:shop-web-1"}, "web": `+csNginx+`}`, "")
	w.add("side", 1, nuUses(web), func(c *dockerapi.ContainerJSON) { c.NetworkSettings.Networks = nil })
	w.h.docker.put(dkContainer(outside, nuUses(web)))
	d := &nuDocker{fakeDocker: w.h.docker}
	k := w.h.dk()
	k.d.docker = d
	env := w.h.env("chg1")
	env.Exec = cuExec{Runner: w.h, before: func(c core.Cmd) {
		if slices.Contains(c.Args, "restart") {
			_ = d.RestartContainer(ctx, side, 0)
			_ = d.RestartContainer(ctx, web, 0)
		}
	}}
	if _, err := k.composeRestart().Handler.Apply(ctx, env, json.RawMessage(cuInput)); err != nil {
		t.Fatal(err)
	}
	owner, _ := d.container(web)
	user, _ := d.container(side)
	if !user.State.Running || !startedBefore(owner, user) {
		t.Errorf("%s started at %s and %s at %s, so it has no network", web, owner.State.StartedAt, side, user.State.StartedAt)
	}
	if c, _ := d.container(outside); c.State.Running {
		t.Error("a stopped container outside the project was started")
	}
}

// One that was stopped before loses the race against its owner like one that ran, and
// nothing is wrong once it runs.
func TestComposeRestartOfAStoppedUserThatIsOutrun(t *testing.T) {
	ctx := context.Background()
	const web, side = "shop-web-1", "shop-side-1"
	w := newUpWorld(t)
	w.declare(`{"side": {"image": "nginx:1.27", "network_mode": "container:shop-web-1"}, "web": `+csNginx+`}`, "")
	w.add("side", 1, nuUses(web), func(c *dockerapi.ContainerJSON) { c.NetworkSettings.Networks = nil })
	w.h.results[cuKey(composeArgs(w.p, w.p.Profiles, "restart"))] = core.CmdResult{ExitCode: 1}
	d := &nuDocker{fakeDocker: w.h.docker}
	k := w.h.dk()
	k.d.docker = d
	env := w.h.env("chg1")
	env.Exec = cuExec{Runner: w.h, before: func(c core.Cmd) {
		if slices.Contains(c.Args, "restart") {
			_ = d.RestartContainer(ctx, web, 0)
		}
	}}
	if _, err := k.composeRestart().Handler.Apply(ctx, env, json.RawMessage(cuInput)); err != nil {
		t.Error(err)
	}
	if c, _ := d.container(side); !c.State.Running {
		t.Error("the user of the network is stopped")
	}
}

// After a run of Compose all of a chain of containers in a project that use the network
// of the one before have it, and the plan says what restarts them.
func TestComposeReconnectsAChainAsPlanned(t *testing.T) {
	ctx := context.Background()
	const web, side, chain = "shop-web-1", "shop-side-1", "shop-chain-1"
	for _, tc := range []struct {
		verb string
		def  func(dk) core.ActionDef
		web  []func(*dockerapi.ContainerJSON)
		plan []string
	}{
		{verb: "up", def: dk.composeUp, plan: []string{
			"+container " + side + " uses the network of container " + web + ", and is restarted after it",
			"+container " + chain + " uses the network of container " + side + ", and is restarted after it"}},
		{verb: "restart", def: dk.composeRestart, web: []func(*dockerapi.ContainerJSON){dkRunning}},
	} {
		w := newUpWorld(t)
		w.declare(`{"chain": {"image": "nginx:1.27", "network_mode": "container:shop-side-1"}, "side": {"image": "nginx:1.27", "network_mode": "container:shop-web-1"}, "web": `+csNginx+`}`, "")
		unnetworked := func(c *dockerapi.ContainerJSON) { c.NetworkSettings.Networks = nil }
		w.add("web", 1, tc.web...)
		w.add("side", 1, dkRunning, nuUses(web), unnetworked)
		w.add("chain", 1, dkRunning, nuUses(side), unnetworked)
		def := tc.def(w.h.dk())
		out, err := w.plan(def)
		if err != nil || !slices.Equal(nuLines(out), tc.plan) {
			t.Errorf("the plan of %s says %q (%v), want %q", tc.verb, nuLines(out), err, tc.plan)
		}
		w.h.clock.Advance(time.Hour)
		d := &nuDocker{fakeDocker: w.h.docker}
		k := w.h.dk()
		k.d.docker = d
		env := w.h.env("chg1")
		env.Exec = cuExec{Runner: w.h, before: func(c core.Cmd) {
			switch {
			case slices.Contains(c.Args, "restart"):
				for _, name := range []string{chain, side, web} {
					_ = d.RestartContainer(ctx, name, 0)
				}
			case slices.Contains(c.Args, "up"):
				_, _ = d.StartContainer(ctx, web)
			}
		}}
		if _, err := tc.def(k).Handler.Apply(ctx, env, json.RawMessage(cuInput)); err != nil {
			t.Fatal(err)
		}
		webNow, _ := d.container(web)
		sideNow, _ := d.container(side)
		chainNow, _ := d.container(chain)
		if !startedBefore(webNow, sideNow) || !startedBefore(sideNow, chainNow) {
			t.Errorf("after %s web started at %s, side at %s and chain at %s", tc.verb, webNow.State.StartedAt, sideNow.State.StartedAt, chainNow.State.StartedAt)
		}
	}
}

// nuDocker takes time for a restart and, like Docker, does not start a container
// without the one whose network it uses. taken are containers whose port another
// program has.
type nuDocker struct {
	*fakeDocker
	taken    string
	mu       sync.Mutex
	timeouts map[string]time.Duration // of the last restart, by name
}

func (d *nuDocker) RestartContainer(ctx context.Context, id string, timeout time.Duration) error {
	c, _ := d.container(id)
	d.mu.Lock()
	if d.timeouts == nil {
		d.timeouts = map[string]time.Duration{}
	}
	d.timeouts[containerName(c)] = timeout
	d.mu.Unlock()
	d.clock.Advance(time.Second)
	var err error
	if owner, shares := sharedNetwork(c.HostConfig.NetworkMode); shares {
		if o, _ := d.container(owner); !o.State.Running {
			err = dkAPIError(500, "Cannot restart container %s: namespace path: lstat /proc/1/ns/net: no such file or directory", c.ID)
		}
	}
	if slices.Contains(strings.Fields(d.taken), containerName(c)) {
		err = dkAPIError(500, "driver failed programming external connectivity: Bind for 0.0.0.0:8080 failed: port is already allocated")
	}
	if err != nil {
		_, _ = d.StopContainer(ctx, id, timeout)
		return err
	}
	return d.fakeDocker.RestartContainer(ctx, id, timeout)
}

func (d *nuDocker) StartContainer(ctx context.Context, id string) (bool, error) {
	c, _ := d.container(id)
	if owner, shares := sharedNetwork(c.HostConfig.NetworkMode); shares {
		if o, _ := d.container(owner); !o.State.Running {
			return false, dkAPIError(409, "cannot join network namespace of a non running container: container %s is exited", o.ID)
		}
	}
	d.clock.Advance(time.Millisecond)
	return d.fakeDocker.StartContainer(ctx, id)
}

// The undo of a restart that left the owner of a network and its users stopped
// starts the owner first.
func TestUndoOfAComposeRestartStartsOwnersFirst(t *testing.T) {
	ctx := context.Background()
	const names = "shop-alpha-1 shop-beta-1 shop-gamma-1"
	w := newUpWorld(t)
	w.declare(`{"gamma": {"image": "nginx:1.27", "network_mode": "container:shop-beta-1"}, "beta": {"image": "nginx:1.27", "network_mode": "container:shop-alpha-1"}, "alpha": `+csNginx+`}`, "")
	w.add("gamma", 1, dkRunning, nuUses("shop-beta-1"))
	w.add("beta", 1, dkRunning, nuUses("shop-alpha-1"))
	w.add("alpha", 1, dkRunning)
	d := &nuDocker{fakeDocker: w.h.docker, taken: "shop-alpha-1"}
	k := w.h.dk()
	k.d.docker = d
	w.h.results[cuKey(composeArgs(w.p, w.p.Profiles, "restart"))] = core.CmdResult{ExitCode: 1}
	env := w.h.env("chg1")
	env.Exec = cuExec{Runner: w.h, before: func(c core.Cmd) {
		for name := range strings.FieldsSeq(names) {
			if slices.Contains(c.Args, "restart") {
				_, _ = d.StopContainer(ctx, name, 0)
			}
		}
	}}
	handler := k.composeRestart().Handler
	if _, err := handler.Apply(ctx, env, json.RawMessage(cuInput)); err == nil {
		t.Fatal("a restart that left all containers stopped did not fail")
	}
	effects := w.h.journal.effects()
	if err := handler.UndoCheck(ctx, env, effects); err != nil {
		t.Fatal(err)
	}
	for _, e := range slices.Backward(effects) {
		if e.State != core.EffectMade {
			continue
		}
		if _, err := handler.Inverse(ctx, env, e); err != nil {
			t.Errorf("the undo stops at %s: %v", e.Resource, err)
		}
	}
	for name := range strings.FieldsSeq(names) {
		if c, _ := d.container(name); !c.State.Running {
			t.Errorf("%s is stopped after the undo", name)
		}
	}
}

// The undo starts the owner of a network and with it restarts the user, which ran on
// since Compose restarted it, and is not in its own way by that.
func TestUndoOfAComposeRestartWithAUserThatRuns(t *testing.T) {
	ctx := context.Background()
	for _, names := range [][2]string{{"alpha", "beta"}, {"beta", "alpha"}} {
		owner, user := "shop-"+names[0]+"-1", "shop-"+names[1]+"-1"
		w := newUpWorld(t)
		w.declare(`{"`+names[1]+`": {"image": "nginx:1.27", "network_mode": "container:`+owner+`"}, "`+names[0]+`": `+csNginx+`}`, "")
		w.add(names[1], 1, dkRunning, nuUses(owner))
		w.add(names[0], 1, dkRunning)
		d := &nuDocker{fakeDocker: w.h.docker}
		k := w.h.dk()
		k.d.docker = d
		w.h.results[cuKey(composeArgs(w.p, w.p.Profiles, "restart"))] = core.CmdResult{ExitCode: 1}
		env := w.h.env("chg1")
		env.Exec = cuExec{Runner: w.h, before: func(c core.Cmd) {
			if slices.Contains(c.Args, "restart") {
				_ = d.RestartContainer(ctx, user, 0)
				d.taken = owner
				_ = d.RestartContainer(ctx, owner, 0)
			}
		}}
		w.h.clock.Advance(time.Minute)
		handler := k.composeRestart().Handler
		if _, err := handler.Apply(ctx, env, json.RawMessage(cuInput)); err == nil {
			t.Fatalf("the restart that left %s stopped did not fail", owner)
		}
		d.taken = ""
		w.h.clock.Advance(time.Minute)
		effects := w.h.journal.effects()
		if err := handler.UndoCheck(ctx, env, effects); err != nil {
			t.Fatal(err)
		}
		undone := 0
		for _, e := range slices.Backward(effects) {
			if e.State == core.EffectSkipped {
				continue
			}
			obs, err := handler.Observe(ctx, env, e)
			if err != nil || !dstate.SameState(obs.Current.State, e.Post.State) {
				t.Fatalf("the undo stops at %s: it is %s now (%v), and was %s after the restart", e.Resource, obs.Current.State, err, e.Post.State)
			}
			if _, err := handler.Inverse(ctx, env, e); err != nil {
				t.Fatal(err)
			}
			undone++
		}
		o, _ := d.container(owner)
		u, _ := d.container(user)
		if undone != 2 || !o.State.Running || !u.State.Running || !startedBefore(o, u) {
			t.Errorf("after the undo of %d effects %s is %+v and %s is %+v, want the user running since after the owner", undone, owner, o.State, user, u.State)
		}
		if timeout := d.timeouts[user]; timeout >= 0 {
			t.Errorf("the undo gave %s %s to stop, want the time that it was made with", user, timeout)
		}
	}
}

// Compose restarts a container and one that uses its network by its name side by
// side, and fails when Docker cannot start the second one.
func TestComposeRestartThatFailsIsFinished(t *testing.T) {
	const web, side, chain, alone, outside = "shop-web-1", "shop-side-1", "shop-chain-1", "shop-alone-1", "outside"
	all := []string{web, side, chain, alone, outside}
	for _, tc := range []struct {
		name    string
		compose []string // what Compose restarts before it fails
		taken   string
		held    string
		want    string // the error, "" for none
		stopped []string
		same    []string // run on as before
	}{
		{name: "the user of a network is left stopped", compose: []string{web}},
		{name: "Compose fails on something else", compose: []string{web, side, chain},
			want: "the containers of project shop were restarted, but the docker compose restart command of project shop failed with exit status 1; to see why, run this on the host: "},
		{name: "the owner cannot start", taken: web,
			want: "project shop was not restarted completely: container shop-web-1 is stopped now, container shop-chain-1 was not restarted, container shop-side-1 is stopped now; container shop-web-1: port 8080 is already in use on this host; stop what uses it, or publish another port; " +
				"containers outside, shop-chain-1 run without a network now",
			stopped: []string{web, side}, same: []string{chain, outside}},
		{name: "two do not start again", taken: web, held: alone,
			want:    "project shop was not restarted completely: container shop-alone-1 was not restarted, container shop-web-1 is stopped now, container shop-chain-1 was not restarted, container shop-side-1 is stopped now; a backup holds it; container shop-web-1: port 8080 is already in use",
			stopped: []string{web, side}, same: []string{alone, chain, outside}},
		{name: "a backup holds one meanwhile", compose: []string{web, side, chain}, held: alone,
			want: "project shop was not restarted completely: container shop-alone-1 was not restarted; a backup holds it", same: []string{alone}},
		{name: "one outside the project does not start again either", compose: []string{web, side, chain}, held: alone, taken: outside,
			want: "project shop was not restarted completely: container shop-alone-1 was not restarted; a backup holds it; other containers of the project run, " +
				"but container outside, which uses the network of another one, is stopped now and did not start again: container outside: port 8080 is already in use",
			stopped: []string{outside}, same: []string{alone}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			w := newUpWorld(t)
			w.declare(`{"alone": `+csNginx+`, "chain": {"image": "nginx:1.27", "network_mode": "container:shop-side-1"}, "side": {"image": "nginx:1.27", "network_mode": "container:shop-web-1"}, "web": `+csNginx+`}`, "")
			unnetworked := func(c *dockerapi.ContainerJSON) { c.NetworkSettings.Networks = nil }
			w.add("alone", 1, dkRunning)
			w.add("side", 1, dkRunning, nuUses(web), unnetworked)
			w.add("chain", 1, dkRunning, nuUses(side), unnetworked)
			w.h.docker.put(dkContainer("shop-task-run-1", dkLabels(map[string]string{projectLabelName: "shop", serviceLabel: "alone", oneOffLabel: "True"})))
			w.h.docker.put(dkContainer(outside, dkRunning, nuUses(web)))
			before := map[string]string{}
			for _, name := range all {
				before[name] = nuStarted(t, w.h, name)
			}
			w.h.results[cuKey(composeArgs(w.p, w.p.Profiles, "restart"))] = core.CmdResult{ExitCode: 1}
			d := &nuDocker{fakeDocker: w.h.docker, taken: tc.taken}
			k := w.h.dk()
			k.d.docker = d
			ran := false
			k.d.held = func(_ context.Context, id string, _ ...string) error {
				if ran && tc.held != "" && id == dkID(tc.held) {
					return errcode.New(errcode.BackupsBusy, "a backup holds it")
				}
				return nil
			}
			env := w.h.env("chg1")
			env.Exec = cuExec{Runner: w.h, before: func(c core.Cmd) {
				if !slices.Contains(c.Args, "restart") {
					return
				}
				ran = true
				for _, name := range tc.compose {
					_ = d.RestartContainer(ctx, name, 0)
				}
				if !slices.Contains(tc.compose, side) {
					_, _ = d.StopContainer(ctx, side, 0)
				}
			}}
			_, err := k.composeRestart().Handler.Apply(ctx, env, json.RawMessage(cuInput))
			if got := errcode.From(err).Detail; (err != nil) != (tc.want != "") || err != nil && !strings.HasPrefix(got, tc.want) || core.IsDefinite(err) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
			effects := map[string]core.EffectState{}
			for _, e := range w.h.journal.effects() {
				effects[e.Resource] = e.State
			}
			for _, name := range all {
				c, _ := d.container(name)
				stopped, same := slices.Contains(tc.stopped, name), slices.Contains(tc.same, name)
				if timeout, ok := d.timeouts[name]; ok && timeout >= 0 && !slices.Contains(tc.compose, name) {
					t.Errorf("%s had %s to stop, want the time that it was made with", name, timeout)
				}
				if c.State.Running == stopped || !stopped && (c.State.StartedAt == before[name]) != same {
					t.Errorf("%s runs: %v, since %s", name, c.State.Running, c.State.StartedAt)
				}
				id, shares := sharedNetwork(c.HostConfig.NetworkMode)
				if owner, _ := d.container(id); shares && c.State.Running && owner.State.Running && startedBefore(c, owner) {
					t.Errorf("%s started before %s and has no network", name, containerName(owner))
				}
				if want := map[bool]core.EffectState{true: core.EffectSkipped, false: core.EffectMade}[same]; effects[containerResource(c.ID)] != want {
					t.Errorf("the effect on %s is %q, want %s", name, effects[containerResource(c.ID)], want)
				}
			}
			if c, _ := d.container("shop-task-run-1"); c.State.Running {
				t.Error("a container of docker compose run was started")
			}
		})
	}
}

// Where depends_on has restart: true, Compose restarts the one after the other, and
// so does what finishes its restart.
func TestComposeRestartIsFinishedInItsOrder(t *testing.T) {
	const app, db, other, side, web = "shop-app-1", "shop-db-1", "shop-other-1", "shop-side-1", "shop-web-1"
	for _, tc := range []struct {
		name  string
		taken string
		web   string // what web depends on
		want  string
		after [][2]string // the second started after the first
		same  []string
	}{
		{name: "the dependency first", after: [][2]string{{db, app}, {web, side}}},
		{name: "a dependency that does not start again", taken: db,
			want: "project shop was not restarted completely: container shop-db-1 is stopped now, container shop-app-1 was not restarted; container shop-db-1: port 8080 is already in use",
			same: []string{app}, after: [][2]string{{web, side}}},
		{name: "two that wait for each other", web: "side:service_started:true", after: [][2]string{{db, app}, {web, side}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			w := newUpWorld(t)
			w.declare(`{"app": `+csNginx+`, "db": `+csNginx+`, "other": `+csNginx+`, "side": {"image": "nginx:1.27", "network_mode": "container:shop-web-1"}, "web": `+csNginx+`}`, "")
			w.add("app", 1, dkRunning, waits("web:service_started:false,db:service_healthy:true"))
			w.add("db", 1, dkRunning)
			w.add("other", 1, dkRunning, waits("db:service_healthy:false"))
			w.add("side", 1, dkRunning, nuUses(web), func(c *dockerapi.ContainerJSON) { c.NetworkSettings.Networks = nil })
			w.add("web", 1, dkRunning, waits(tc.web))
			w.h.clock.Advance(time.Minute)
			was := nuStarted(t, w.h, app)
			w.h.results[cuKey(composeArgs(w.p, w.p.Profiles, "restart"))] = core.CmdResult{ExitCode: 1}
			d := &nuDocker{fakeDocker: w.h.docker, taken: tc.taken}
			k := w.h.dk()
			k.d.docker = d
			env := w.h.env("chg1")
			env.Exec = cuExec{Runner: w.h, before: func(c core.Cmd) {
				if slices.Contains(c.Args, "restart") {
					_, _ = d.StopContainer(ctx, side, 0)
				}
			}}
			_, err := k.composeRestart().Handler.Apply(ctx, env, json.RawMessage(cuInput))
			if got := errcode.From(err).Detail; (err != nil) != (tc.want != "") || err != nil && !strings.HasPrefix(got, tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
			for _, pair := range tc.after {
				first, _ := d.container(pair[0])
				if second, _ := d.container(pair[1]); !second.State.Running || !startedBefore(first, second) {
					t.Errorf("%s started at %s and %s at %s", pair[0], first.State.StartedAt, pair[1], second.State.StartedAt)
				}
			}
			for _, name := range []string{app, other, side, web} {
				if c, _ := d.container(name); !c.State.Running || (c.State.StartedAt == was) != slices.Contains(tc.same, name) {
					t.Errorf("%s runs: %v, since %s", name, c.State.Running, c.State.StartedAt)
				}
			}
		})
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

func TestPlansNameWhoUsesARestartedUser(t *testing.T) {
	const by = ", and has none from then on until you restart it"
	const after, both = ", and is restarted after it", ", and has none until both have started again"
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
	const chain, last = "container chain uses the network of container side", "container last uses the network of container chain"
	if hash(k.containerRestart(), side, "+"+chain+after, "+"+last+after) == alone {
		t.Error("a plan made before another container used the network of side has the same state hash")
	}
	hash(k.containerStop(), stopped, "-"+chain+both, "-"+last+both)
	h.docker.put(dkContainer("chain", dkRunning, nuPaused, nuUses("side")))
	hash(k.containerRestart(), side, "-"+chain+by, "-"+last+nuFurther)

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
	check("up", w.h.dk().composeUp(), project, "+container outside"+uses+"shop-side-1"+after)
	const outside = "+container outside" + uses + "shop-side-1, and is restarted after it"
	check("restart", w.h.dk().composeRestart(), outside)
	// Compose restarts this one before the container outside the project is restarted.
	w.add("late", 1, dkRunning, nuUses("outside"), func(c *dockerapi.ContainerJSON) { c.NetworkSettings.Networks = nil })
	check("restart", w.h.dk().composeRestart(), outside, "+container shop-late-1"+uses+"outside"+after)
}

// A container whose network's owner is gone never starts again, so nothing stops it
// without saying so.
func TestPlansOfAContainerWhoseNetworkIsGone(t *testing.T) {
	ctx := context.Background()
	const uses = "container side uses the network of a container that no longer exists"
	for _, tc := range []struct {
		action  string
		running bool
		refused bool
		plan    []string
	}{
		{"docker.container.restart", true, true, nil},
		{"docker.container.restart", false, true, nil},
		{"docker.container.start", false, true, nil},
		{"docker.container.start", true, false, nil},
		{"docker.container.stop", true, false, []string{"-" + uses + ", and does not start again until it is made anew"}},
		{"docker.container.stop", false, false, nil},
	} {
		h, k, _ := crSetup(t, true)
		side := []func(*dockerapi.ContainerJSON){nuUses("gone")}
		if tc.running {
			side = append(side, dkRunning)
		}
		h.docker.put(dkContainer("side", side...))
		def := crDef(k, tc.action)
		out, planErr := def.Handler.Plan(ctx, h.env(""), crIn("side"))
		_, err := def.Handler.Apply(ctx, h.env("c1"), crIn("side"))
		if !tc.refused {
			var lines []string
			for _, l := range out.Diff {
				if strings.Contains(l.Text, "no longer exists") {
					lines = append(lines, l.Op+l.Text)
				}
			}
			if planErr != nil || err != nil || !slices.Equal(lines, tc.plan) {
				t.Errorf("%s (running: %v): plan %q (%v), apply %v, want %q", tc.action, tc.running, lines, planErr, err, tc.plan)
			}
			continue
		}
		for _, err := range []error{planErr, err} {
			if e := errcode.From(err); e.Code != errcode.DockerNotPossible || !strings.HasPrefix(e.Detail, uses+", so it cannot start again") || !core.IsDefinite(err) {
				t.Errorf("%s (running: %v): %v, want it refused", tc.action, tc.running, err)
			}
		}
		if c, _ := h.docker.container("side"); c.State.Running != tc.running || len(h.journal.effects()) != 0 {
			t.Errorf("%s (running: %v) was refused and changed side", tc.action, tc.running)
		}
	}

	w := newUpWorld(t)
	w.declare(`{"side": `+csNginx+`, "web": `+csNginx+`}`, "")
	w.add("side", 1, dkRunning, nuUses("gone"))
	out, err := w.plan(w.h.dk().composeRestart())
	if err != nil || !cuHasLine(out.Diff, "-", "container shop-side-1 uses the network of a container that no longer exists, and stays stopped until an up makes it anew") {
		t.Errorf("the plan of a project's restart says %v (%v)", out.Diff, err)
	}
}

// The restart of a project stops a container that uses the network of a stopped one
// outside it, and cannot start it.
func TestPlanOfAProjectRestartNamesWhatCannotStart(t *testing.T) {
	const says = "container shop-side-1 uses the network of container vpn, which is stopped, so it cannot start; start that one first"
	w := newUpWorld(t)
	w.declare(`{"chain": `+csNginx+`, "side": `+csNginx+`, "web": `+csNginx+`}`, "")
	w.h.docker.put(dkContainer("vpn"))
	w.add("side", 1, dkRunning, nuUses("vpn"))
	w.add("chain", 1, dkRunning, nuUses("shop-side-1"))
	out, err := w.plan(w.h.dk().composeRestart())
	if err != nil || !cuHasLine(out.Diff, "-", says) || strings.Contains(fmt.Sprint(out.Diff), "container shop-chain-1 uses") {
		t.Errorf("the plan says %v (%v), want %q alone", out.Diff, err, says)
	}
	w.h.docker.put(dkContainer("vpn", dkRunning))
	if out, err := w.plan(w.h.dk().composeRestart()); err != nil || cuHasLine(out.Diff, "-", says) {
		t.Errorf("the plan says %v (%v) while the other one runs", out.Diff, err)
	}
}

// An up starts a stopped container again, which fails while the one outside the
// project whose network it uses is stopped.
func TestPlanOfAnUpNamesWhatCannotStart(t *testing.T) {
	const says = "container shop-side-1 uses the network of container vpn, which is stopped, so it cannot start; start that one first"
	w := newUpWorld(t)
	w.declare(`{"chain": {"image": "nginx:1.27", "network_mode": "container:shop-side-1"}, "side": {"image": "nginx:1.27", "network_mode": "container:vpn"}, "web": `+csNginx+`}`, "")
	w.hashes("chain " + uwHash + "\nside " + uwHash + "\nweb " + uwHash + "\n")
	noNetwork := func(c *dockerapi.ContainerJSON) { c.NetworkSettings.Networks = nil }
	w.h.docker.put(dkContainer("vpn"))
	w.add("side", 1, nuUses("vpn"), noNetwork)
	w.add("chain", 1, nuUses("shop-side-1"), noNetwork)
	warned := func(when string, want bool) {
		t.Helper()
		out, err := w.plan(w.h.dk().composeUp())
		if err != nil || cuHasLine(out.Diff, "-", says) != want || strings.Contains(fmt.Sprint(out.Diff), "container shop-chain-1 uses") {
			t.Errorf("%s the plan says %v (%v), want %q in it: %v", when, out.Diff, err, says, want)
		}
	}
	warned("while the other one is stopped", true)
	w.h.docker.put(dkContainer("vpn", dkRunning))
	warned("while the other one runs", false)
	w.h.docker.put(dkContainer("vpn"))
	w.add("side", 1, dkRunning, nuUses("vpn"), noNetwork)
	warned("for a container that runs, which an up leaves alone,", false)
	w.add("side", 1, nuUses("vpn"), noNetwork)
	w.add("side", 2, dkRunning, noNetwork)
	warned("for one of more containers than the service declares", false)
	w = newUpWorld(t)
	w.declare(`{"web": `+csNginx+`}`, "")
	w.hashes("web " + uwHash + "\n")
	w.h.docker.put(dkContainer("vpn"))
	w.add("side", 1, nuUses("vpn"), noNetwork)
	warned("for a service that is not declared", false)
}

// Docker takes two containers that name each other, of which neither ever starts.
func TestContainersThatNameEachOther(t *testing.T) {
	h, k, _ := crSetup(t, true, func(c *dockerapi.ContainerJSON) { c.HostConfig.NetworkMode = "container:side" })
	h.docker.put(dkContainer("side", dkRunning, nuUses("web")))
	web, _ := h.docker.container("web")
	users, err := k.networkUsers(context.Background(), web)
	if err != nil || len(users) != 2 || len(usersFirst(users)) != 2 {
		t.Errorf("users %v (%v), want both once", users, err)
	}
	if err := k.reconnect(context.Background(), "web runs", users, users, 0); err != nil {
		t.Error(err)
	}
}

func TestInspectNamesWhoseNetworkIsUsed(t *testing.T) {
	h, k, _ := crSetup(t, true)
	h.docker.put(dkContainer("side", dkRunning, nuUses("web")))
	check := func(when, of string, lost, gone bool) {
		t.Helper()
		d, err := containerInspectHandler{k: k}.Read(context.Background(), h.env(""), ContainerInput{Container: "side"})
		if err != nil || d.NetworkOf != of || d.NetworkLost != lost || d.NetworkGone != gone {
			t.Errorf("%s: the network of %q, lost: %v, gone: %v (%v); want that of %q, lost: %v, gone: %v", when, d.NetworkOf, d.NetworkLost, d.NetworkGone, err, of, lost, gone)
		}
	}
	check("both run", "web", false, false)
	ctx := context.Background()
	if err := h.docker.RestartContainer(ctx, "web", 0); err != nil {
		t.Fatal(err)
	}
	check("web started again", "web", true, false)
	h.clock.Advance(time.Second)
	if err := h.docker.RestartContainer(ctx, "side", 0); err != nil {
		t.Fatal(err)
	}
	check("side did too", "web", false, false)
	if err := h.docker.RemoveContainer(ctx, "web", dockerapi.RemoveContainerOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	check("web is gone", dkID("web")[:12], true, true)
	if d, err := (containerInspectHandler{k: k}).Read(ctx, h.env(""), ContainerInput{Container: "side"}); err != nil || len(d.Networks) != 0 {
		t.Errorf("networks %v (%v)", d.Networks, err)
	}
	if _, err := h.docker.StopContainer(ctx, "side", 0); err != nil {
		t.Fatal(err)
	}
	check("web is gone and side is stopped", dkID("web")[:12], false, true)
}
