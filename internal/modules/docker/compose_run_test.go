package docker

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/docker/dstate"
	"github.com/darkraise/darkpanel/internal/modules/docker/registryauth/registryauthtest"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// cuConfigJSON is `docker compose config --format json` of a project named
// shop whose Compose file has one service, web, running nginx:1.27 (Compose
// v5.1.4).
const cuConfigJSON = `{
  "name": "shop",
  "networks": {"default": {"name": "shop_default", "ipam": {}}},
  "services": {
    "web": {"command": null, "entrypoint": null, "image": "nginx:1.27", "networks": {"default": null},
      "ports": [{"mode": "ingress", "target": 80, "published": "8080", "protocol": "tcp"}]}
  }
}`

// cuModule registers the four Compose actions the way the module's
// manifest will, so the registry's own rules check their declarations.
type cuModule struct{ k dk }

func (m cuModule) Manifest() core.Manifest {
	return core.Manifest{ID: ID, Version: 1, Actions: []core.ActionDef{
		m.k.composeUp(), m.k.composeDown(), m.k.composePull(), m.k.composeRestart(),
	}}
}

// cuExec runs a hook before the host's runner answers a command.
type cuExec struct {
	core.Runner
	before func(cmd core.Cmd)
}

func (e cuExec) Run(ctx context.Context, cmd core.Cmd) (core.CmdResult, error) {
	if e.before != nil {
		e.before(cmd)
	}
	return e.Runner.Run(ctx, cmd)
}

func cuKey(args []string) string { return strings.Join(args, " ") }

// cuConfig makes `config --format json` of p answer cuConfigJSON for profiles.
func cuConfig(h *dkHost, p projectRow, profiles []string) {
	h.results[cuKey(composeArgs(p, profiles, "config", "--format", "json"))] = core.CmdResult{Stdout: []byte(cuConfigJSON)}
}

// cuProject puts the valid project shop, the system plugin files and the
// answer of its config command into h.
func cuProject(t *testing.T, h *dkHost) projectRow {
	t.Helper()
	p := ccProject(t, h, "shop")
	cuConfig(h, p, p.Profiles)
	return p
}

// cuCacheToo makes the project's files declare the service cache beside web.
func cuCacheToo(h *dkHost, p projectRow) {
	ccConfig(h, p, p.Profiles, strings.Replace(cuConfigJSON, `"services": {`, `"services": {"cache": {"image": "redis:8", "networks": {"default": null}},`, 1))
}

// cuContainers puts the containers of project shop into the fake daemon: web
// and cache running, db stopped, and a running container of another project.
func cuContainers(h *dkHost) {
	label := func(project string) func(*dockerapi.ContainerJSON) {
		return dkLabels(map[string]string{"com.docker.compose.project": project})
	}
	h.docker.put(dkContainer("shop-web-1", dkRunning, dkLabels(map[string]string{projectLabelName: "shop", serviceLabel: "web", configHashLabel: "x"})))
	h.docker.put(dkContainer("shop-cache-1", dkRunning, dkLabels(map[string]string{projectLabelName: "shop", serviceLabel: "cache", configHashLabel: "x"})))
	h.docker.put(dkContainer("shop-db-1", label("shop")))
	h.docker.put(dkContainer("other-web-1", dkRunning, label("other")))
}

const cuInput = `{"project":"shop"}`

func cuApply(t *testing.T, h *dkHost, def core.ActionDef, input string) (json.RawMessage, error) {
	t.Helper()
	return def.Handler.Apply(context.Background(), h.env("chg1"), json.RawMessage(input))
}

func cuPlan(t *testing.T, h *dkHost, def core.ActionDef, input string) (core.PlanOutcome, error) {
	t.Helper()
	return def.Handler.Plan(context.Background(), h.env(""), json.RawMessage(input))
}

func cuRow(t *testing.T, h *dkHost) projectRow {
	t.Helper()
	row, ok, err := loadProject(context.Background(), h.db, "shop")
	if err != nil || !ok {
		t.Fatalf("loadProject = %v, %v, want the shop row", ok, err)
	}
	return row
}

func cuHasLine(diff []core.DiffLine, op, text string) bool {
	return slices.Contains(diff, core.DiffLine{Op: op, Text: text})
}

func cuLastCmd(t *testing.T, h *dkHost) core.Cmd {
	t.Helper()
	if len(h.cmds) == 0 {
		t.Fatal("no command ran")
	}
	return h.cmds[len(h.cmds)-1]
}

func TestCUActionSpecs(t *testing.T) {
	k := newDKHost(t).dk()
	tests := []struct {
		def     core.ActionDef
		name    string
		class   core.Class
		timeout time.Duration
		undo    bool
	}{
		{k.composeUp(), "docker.compose.up", core.ClassIrreversible, 15 * time.Minute, false},
		{k.composeDown(), "docker.compose.down", core.ClassIrreversible, 10 * time.Minute, false},
		{k.composePull(), "docker.compose.pull", core.ClassCompensable, 30 * time.Minute, true},
		{k.composeRestart(), "docker.compose.restart", core.ClassCompensable, 10 * time.Minute, true},
	}
	for _, tc := range tests {
		s := tc.def.Spec
		if s.Name != tc.name || s.Version != 1 || s.Class != tc.class || s.Side != core.SideAgent {
			t.Errorf("%s: spec %+v, want version 1, class %s on the agent", tc.name, s, tc.class)
		}
		if !slices.Equal(s.LockKeys, []string{"docker"}) || s.MinScope != core.ScopeAdmin || !s.LongRunning || s.ApplyTimeout != tc.timeout {
			t.Errorf("%s: spec %+v, want lock docker, admin scope, long-running, timeout %s", tc.name, s, tc.timeout)
		}
		if (tc.def.Handler.Inverse != nil) != tc.undo || (tc.undo && tc.def.Handler.Observe == nil) {
			t.Errorf("%s: undo handler %v, want %v with an observer", tc.name, tc.def.Handler.Inverse != nil, tc.undo)
		}
	}
	if _, err := core.NewRegistry(cuModule{k}); err != nil {
		t.Errorf("NewRegistry: %v", err)
	}
}

func TestCUDownNamesUnnamedVolumes(t *testing.T) {
	h := newDKHost(t)
	cuProject(t, h)
	id := strings.Repeat("0123456789abcdef", 4)
	h.docker.put(dkContainer("shop-web-1", dkRunning, dkLabels(map[string]string{projectLabelName: "shop", serviceLabel: "web", configHashLabel: "x"}), func(c *dockerapi.ContainerJSON) {
		c.Mounts = []dockerapi.MountPoint{{Type: "volume", Name: id, Destination: "/var/www/html"}, {Type: "volume", Name: "shop_db", Destination: "/data"},
			{Type: "bind", Name: id, Destination: "/etc/app"}}
	}))
	want := core.DiffLine{Op: " ", Text: "container shop-web-1 keeps /var/www/html in the unnamed volume " + id +
		": it stays on the host, but the next up starts with a new one, without these files"}
	out, err := cuPlan(t, h, h.dk().composeDown(), cuInput)
	if err != nil || !slices.Contains(out.Diff, want) || strings.Count(fmt.Sprint(out.Diff), "unnamed volume") != 1 {
		t.Errorf("the plan says %+v (%v), want %+v alone about volumes", out.Diff, err, want)
	}

	// One that Compose did not make stays, and its files with it.
	h.docker.put(dkContainer("shop-web-1", dkRunning, dkLabels(map[string]string{projectLabelName: "shop", serviceLabel: "web"}), func(c *dockerapi.ContainerJSON) {
		c.Mounts = []dockerapi.MountPoint{{Type: "volume", Name: id, Destination: "/var/www/html"}}
	}))
	stays := core.DiffLine{Op: " ", Text: "container shop-web-1 stays as it is: Compose did not make it"}
	out, err = cuPlan(t, h, h.dk().composeDown(), cuInput)
	if err != nil || !slices.Contains(out.Diff, stays) || strings.Contains(fmt.Sprint(out.Diff), "unnamed volume") {
		t.Errorf("the plan says %+v (%v), want %+v and nothing about volumes", out.Diff, err, stays)
	}
}

func TestCUPlans(t *testing.T) {
	const root = "runs the project's Compose file as root"
	tests := []struct {
		name    string
		def     func(dk) core.ActionDef
		confirm string
		lines   []core.DiffLine
		absent  []core.DiffLine
	}{
		{"up", dk.composeUp, "shop", []core.DiffLine{
			{Op: "+", Text: "service web runs with another network default than the project's files declare now"},
			{Op: "+", Text: "service web runs shop-web-1:latest, and the project's files name another image now"},
			{Op: " ", Text: "containers are created or recreated; a recreated container loses its writable layer and the networks it was connected to by hand"},
		}, nil},
		{"down", dk.composeDown, "shop", []core.DiffLine{
			{Op: "-", Text: "remove container shop-web-1 and its writable layer"},
			{Op: " ", Text: "container shop-cache-1 stays as it is: the project's files declare no service cache with its profiles"},
			{Op: " ", Text: "container shop-db-1 stays as it is: it is of no service of the project's files"},
			{Op: " ", Text: "container shop-web-run-1 stays as it is: docker compose run made it"},
		}, []core.DiffLine{
			{Op: "-", Text: "remove container shop-web-run-1 and its writable layer"},
			{Op: "-", Text: "remove container other-web-1 and its writable layer"},
			{Op: "-", Text: "remove container shop-cache-1 and its writable layer"},
		}},
		{"pull", dk.composePull, "", []core.DiffLine{
			{Op: " ", Text: "images are pulled; a tag that moved is not reverted by an undo"},
		}, nil},
		{"restart", dk.composeRestart, "", []core.DiffLine{
			{Op: " ", Text: "restart container shop-web-1"},
			{Op: " ", Text: "container shop-cache-1 stays as it is: the project's files declare no service cache with its profiles"},
			{Op: " ", Text: "container shop-db-1 stays as it is: it is of no service of the project's files"},
			{Op: " ", Text: "container shop-web-run-1 stays as it is: docker compose run made it"},
		}, []core.DiffLine{
			{Op: " ", Text: "restart container shop-cache-1"},
			{Op: " ", Text: "restart container shop-db-1"},
			{Op: " ", Text: "restart container other-web-1"},
			{Op: " ", Text: "start container other-web-1, which is stopped; an undo does not stop it again"},
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newDKHost(t)
			cuProject(t, h)
			cuContainers(h)
			h.docker.put(dkContainer("shop-web-run-1", dkLabels(map[string]string{projectLabelName: "shop", serviceLabel: "web", configHashLabel: "x", oneOffLabel: "True"})))
			out, err := cuPlan(t, h, tc.def(h.dk()), cuInput)
			if err != nil {
				t.Fatalf("Plan: %v", err)
			}
			if out.Confirmation != tc.confirm {
				t.Errorf("confirmation %q, want %q", out.Confirmation, tc.confirm)
			}
			if !slices.ContainsFunc(out.Diff, func(l core.DiffLine) bool { return strings.Contains(l.Text, root) }) {
				t.Errorf("diff %+v lacks a line saying it %s", out.Diff, root)
			}
			for _, l := range tc.lines {
				if !cuHasLine(out.Diff, l.Op, l.Text) {
					t.Errorf("diff %+v lacks %+v", out.Diff, l)
				}
			}
			for _, l := range tc.absent {
				if cuHasLine(out.Diff, l.Op, l.Text) {
					t.Errorf("diff %+v has %+v", out.Diff, l)
				}
			}
			if out.StateHash == "" {
				t.Error("state hash is empty")
			}
			for _, c := range h.cmds {
				if last := c.Args[len(c.Args)-1]; last != "json" && (tc.name != "up" || last != "*") {
					t.Errorf("plan ran %q, want only the config command, and its hashes for an up", cuKey(c.Args))
				}
			}
		})
	}
}

// Only an up makes containers, and so needs the image of a service that is built.
func TestCUOnlyAnUpNeedsABuiltImage(t *testing.T) {
	ctx := context.Background()
	h := newDKHost(t)
	ccConfig(h, cuProject(t, h), nil, ccBuild)
	k := h.dk()
	for _, def := range []core.ActionDef{k.composeDown(), k.composePull(), k.composeRestart()} {
		h.docker.put(dkContainer("shop-web-1", dkRunning, dkLabels(map[string]string{projectLabelName: "shop", serviceLabel: "web"})))
		if _, err := cuPlan(t, h, def, cuInput); err != nil {
			t.Errorf("plan %s: %v", def.Spec.Name, err)
		}
	}
	h.docker.put(dkContainer("shop-web-1", dkRunning, dkLabels(map[string]string{projectLabelName: "shop", serviceLabel: "web"})))
	if _, err := k.composeRestart().Handler.Apply(ctx, h.env("c1"), json.RawMessage(cuInput)); err != nil {
		t.Errorf("restart: %v", err)
	}
	for _, def := range []core.ActionDef{k.composeUp(), k.composeUpdate()} {
		if _, err := cuPlan(t, h, def, cuInput); err == nil || !strings.Contains(errcode.From(err).Detail, "service web builds image shop-web, which is not present locally") {
			t.Errorf("plan %s: %v, want it refused for the missing image", def.Spec.Name, err)
		}
	}
}

func TestCUPlanRestartWithNothingRunning(t *testing.T) {
	h := newDKHost(t)
	cuProject(t, h)
	h.docker.put(dkContainer("shop-web-1", dkLabels(map[string]string{projectLabelName: "shop", serviceLabel: "web", configHashLabel: "x"})))
	out, err := cuPlan(t, h, h.dk().composeRestart(), cuInput)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if !cuHasLine(out.Diff, " ", "start container shop-web-1, which is stopped; an undo does not stop it again") {
		t.Errorf("diff %+v lacks the line saying the stopped container is started", out.Diff)
	}
	if slices.ContainsFunc(out.Diff, func(l core.DiffLine) bool { return strings.Contains(l.Text, "no container") }) {
		t.Errorf("diff %+v claims the project has no running container to act on", out.Diff)
	}

	empty := newDKHost(t)
	cuProject(t, empty)
	out, err = cuPlan(t, empty, empty.dk().composeRestart(), cuInput)
	if err != nil {
		t.Fatalf("Plan without containers: %v", err)
	}
	if !cuHasLine(out.Diff, " ", "the project has no container") {
		t.Errorf("diff %+v lacks the line saying the project has no container", out.Diff)
	}
}

func TestCUPlanOfAnUnknownProjectRunsNothing(t *testing.T) {
	h := newDKHost(t)
	cuProject(t, h)
	_, err := cuPlan(t, h, h.dk().composeUp(), `{"project":"nope"}`)
	var coded *errcode.Error
	if !errors.As(err, &coded) {
		t.Fatalf("Plan = %v, want an *errcode.Error", err)
	}
	if len(h.cmds) != 0 {
		t.Errorf("ran %d commands for an unknown project, want none", len(h.cmds))
	}
}

func TestCUStateHashFollowsWhatTheRunActsOn(t *testing.T) {
	ctx := context.Background()
	h := newDKHost(t)
	p := cuProject(t, h)
	cuContainers(h)
	def := h.dk().composeRestart()
	hash := func(input string) string {
		t.Helper()
		out, err := cuPlan(t, h, def, input)
		if err != nil {
			t.Fatalf("Plan %s: %v", input, err)
		}
		return out.StateHash
	}
	base := hash(cuInput)
	if again := hash(cuInput); again != base {
		t.Errorf("hash %q then %q for the same state, want equal", base, again)
	}

	if _, err := h.docker.StopContainer(ctx, dkID("shop-web-1"), time.Second); err != nil {
		t.Fatal(err)
	}
	stopped := hash(cuInput)
	if stopped == base {
		t.Error("hash is unchanged after a container of the project stopped")
	}
	if _, err := h.docker.StartContainer(ctx, dkID("shop-web-1")); err != nil {
		t.Fatal(err)
	}
	if restored := hash(cuInput); restored != base {
		t.Errorf("hash %q after the container started again, want %q", restored, base)
	}

	file := h.files[p.Files[0]]
	file.Data = append(slices.Clone(file.Data), []byte("\n# edited\n")...)
	h.files[p.Files[0]] = file
	if edited := hash(cuInput); edited == base {
		t.Error("hash is unchanged after the Compose file changed")
	}
	file.Data = file.Data[:len(file.Data)-len("\n# edited\n")]
	h.files[p.Files[0]] = file

	cuConfig(h, p, []string{"debug"})
	if withProfile := hash(`{"project":"shop","profiles":["debug"]}`); withProfile == base {
		t.Error("hash is unchanged after the profile list changed")
	}
}

func TestCUUpSaysWhatDidNotGoOnRunning(t *testing.T) {
	made := func(name string, opts ...func(*dockerapi.ContainerJSON)) dockerapi.ContainerJSON {
		return dkContainer(name, opts...)
	}
	ended := func(code int) func(*dockerapi.ContainerJSON) {
		return func(c *dockerapi.ContainerJSON) {
			c.State.Status, c.State.Running, c.State.ExitCode = "exited", false, code
		}
	}
	again := func(n int) func(*dockerapi.ContainerJSON) {
		return func(c *dockerapi.ContainerJSON) { c.RestartCount = n }
	}
	got := endedLines(
		[]dockerapi.ContainerJSON{made("db", dkRunning), made("app", dkRunning), made("old", dkRunning, again(3))},
		[]dockerapi.ContainerJSON{
			made("db", dkRunning), made("app", ended(0)), made("old", dkRunning, again(3)), made("job", ended(0)), made("web", ended(1)), made("loop", dkRunning, again(2)),
			made("back", func(c *dockerapi.ContainerJSON) { c.State.Status, c.State.Restarting = "restarting", true }),
			made("made", func(c *dockerapi.ContainerJSON) { c.State.Status = "created" }),
		})
	want := []string{"container app ran before and has ended", "container web has ended with exit status 1", "container loop keeps restarting", "container back keeps restarting"}
	if !slices.Equal(got, want) {
		t.Errorf("the lines are %q, want %q", got, want)
	}

	h := newDKHost(t)
	k := h.dk()
	k.d.startGap = 50 * time.Millisecond
	h.docker.put(dkContainer("shop-web-1", dkRunning, dkLabels(map[string]string{projectLabelName: "shop"}), func(c *dockerapi.ContainerJSON) {
		c.State.StartedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}))
	first, err := k.composeContainersOf(context.Background(), "shop")
	if err != nil {
		t.Fatal(err)
	}
	h.docker.put(dkContainer("shop-web-1", ended(1), dkLabels(map[string]string{projectLabelName: "shop"})))
	cs, err := k.onceStarted(context.Background(), "shop", first)
	if err != nil || len(cs) != 1 || cs[0].State.Running {
		t.Errorf("the containers are %+v (%v), want the one that has ended meanwhile", cs, err)
	}
}

func TestCUUpChecksTheConfigThenRuns(t *testing.T) {
	h := newDKHost(t)
	p := cuProject(t, h)
	cuContainers(h)
	upKey := cuKey(composeArgs(p, p.Profiles, "up", "-d", "--no-build"))
	raw, err := cuApply(t, h, h.dk().composeUp(), cuInput)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	last := cuLastCmd(t, h)
	if last.Path != "/usr/bin/docker" || cuKey(last.Args) != upKey {
		t.Errorf("last command %s %q, want /usr/bin/docker %q", last.Path, cuKey(last.Args), upKey)
	}
	keys := make([]string, len(h.cmds))
	for i, c := range h.cmds {
		keys[i] = cuKey(c.Args)
	}
	cfg := slices.Index(keys, cuKey(composeArgs(p, p.Profiles, "config", "--format", "json")))
	if cfg < 0 || cfg > slices.Index(keys, upKey) {
		t.Errorf("commands %q, want the config check before up", keys)
	}

	var out ComposeResult
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	want := []ContainerState{
		{ID: dkID("shop-cache-1"), Name: "shop-cache-1", Running: true},
		{ID: dkID("shop-db-1"), Name: "shop-db-1", Running: false},
		{ID: dkID("shop-web-1"), Name: "shop-web-1", Running: true},
	}
	if out.Project != "shop" || !slices.Equal(out.Containers, want) {
		t.Errorf("result %+v, want project shop with %+v", out, want)
	}
	row := cuRow(t, h)
	if row.RunHash == "" || row.RunHash != h.dk().configHash(p) || !row.LastRun.Equal(h.clock.Now()) {
		t.Errorf("run recorded as hash %q at %s, want the config hash %q at %s", row.RunHash, row.LastRun, h.dk().configHash(p), h.clock.Now())
	}
}

// Only an up gives the containers what the files declare, so no other verb takes
// them for run.
func TestCUOtherVerbsRunTheirVectorAndRecordTheRun(t *testing.T) {
	tests := []struct {
		name string
		def  func(dk) core.ActionDef
		verb []string
	}{
		{"down", dk.composeDown, []string{"down"}},
		{"pull", dk.composePull, []string{"pull"}},
		{"restart", dk.composeRestart, []string{"restart"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newDKHost(t)
			p := cuProject(t, h)
			cuContainers(h)
			if _, err := cuApply(t, h, tc.def(h.dk()), cuInput); err != nil {
				t.Fatalf("Apply: %v", err)
			}
			last := cuLastCmd(t, h)
			if last.Path != "/usr/bin/docker" || cuKey(last.Args) != cuKey(composeArgs(p, p.Profiles, tc.verb...)) {
				t.Errorf("last command %s %q, want the %s vector", last.Path, cuKey(last.Args), tc.verb[0])
			}
			if row := cuRow(t, h); row.RunHash != p.RunHash || !row.LastRun.Equal(h.clock.Now()) {
				t.Errorf("the run is recorded as %+v, want one now and the hash %q of the last up", row, p.RunHash)
			}
		})
	}
}

func TestCUProfilesInputReplacesTheStoredList(t *testing.T) {
	h := newDKHost(t)
	p := cuProject(t, h)
	cuConfig(h, p, []string{"debug", "dev"})
	def := h.dk().composeUp()
	if _, err := cuApply(t, h, def, `{"project":"shop","profiles":["debug","dev"]}`); err != nil {
		t.Fatalf("Apply with profiles: %v", err)
	}
	want := cuKey(composeArgs(p, []string{"debug", "dev"}, "up", "-d", "--no-build"))
	if got := cuKey(cuLastCmd(t, h).Args); got != want || !strings.Contains(got, "--profile debug --profile dev") {
		t.Errorf("up ran %q, want %q", got, want)
	}
	if row := cuRow(t, h); !slices.Equal(row.Profiles, []string{"debug", "dev"}) {
		t.Errorf("stored profiles %q, want [debug dev]", row.Profiles)
	}
	if _, err := cuApply(t, h, def, cuInput); err != nil {
		t.Fatalf("Apply without profiles: %v", err)
	}
	if got := cuKey(cuLastCmd(t, h).Args); got != want {
		t.Errorf("up ran %q after the list was stored, want %q", got, want)
	}
}

func TestCURestartJournalsEveryRunningContainerBeforeTheRun(t *testing.T) {
	ctx := context.Background()
	h := newDKHost(t)
	p := cuProject(t, h)
	cuCacheToo(h, p)
	cuContainers(h)
	restartKey := cuKey(composeArgs(p, p.Profiles, "restart"))
	intended := -1
	env := h.env("chg1")
	env.Exec = cuExec{Runner: h, before: func(c core.Cmd) {
		if cuKey(c.Args) == restartKey {
			intended = len(h.journal.effects())
		}
	}}
	def := h.dk().composeRestart()
	if _, err := def.Handler.Apply(ctx, env, json.RawMessage(cuInput)); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if intended != 2 {
		t.Errorf("%d effects were journaled when restart ran, want 2", intended)
	}
	effs := h.journal.effects()
	if len(effs) != 2 {
		t.Fatalf("%d effects, want one for each of the two running containers", len(effs))
	}
	for i, name := range []string{"shop-cache-1", "shop-web-1"} {
		e := effs[i]
		c, ok := h.docker.container(dkID(name))
		if !ok {
			t.Fatalf("container %s is gone", name)
		}
		wantBefore, err := dstate.ContainerRunning(dkID(name), c.Created, true)
		if err != nil {
			t.Fatal(err)
		}
		wantPost, err := dstate.ContainerRun(c, dstate.Recorded)
		if err != nil {
			t.Fatal(err)
		}
		if e.Kind != core.EffectModify || e.Resource != containerResource(dkID(name)) || e.Local || e.CommitWait != 2*time.Minute {
			t.Errorf("effect %d = %+v, want a non-local modify of %s with a 2 minute commit wait", i, e, containerResource(dkID(name)))
		}
		if string(e.Before.State) != string(wantBefore) {
			t.Errorf("effect %d before %s, want %s", i, e.Before.State, wantBefore)
		}
		if e.Post == nil || string(e.Post.State) != string(wantPost) {
			t.Errorf("effect %d post %+v, want %s", i, e.Post, wantPost)
		}
		obs, err := def.Handler.Observe(ctx, env, e)
		if err != nil || string(obs.Current.State) != string(wantPost) {
			t.Errorf("Observe of effect %d = %s (%v), want %s", i, obs.Current.State, err, wantPost)
		}
	}
}

// A restart that Compose reports as failed is over, so what it did to each
// container is journaled and nothing holds the lock.
func TestCURestartThatFails(t *testing.T) {
	h := newDKHost(t)
	p := cuProject(t, h)
	// An up gives cache no container, so Darkpanel does not finish its restart either.
	ccConfig(h, p, p.Profiles, strings.Replace(cuConfigJSON, `"services": {`, `"services": {"cache": {"image": "redis:8", "scale": 0},`, 1))
	labels := map[string]string{projectLabelName: "shop", serviceLabel: "web", configHashLabel: "x"}
	h.docker.put(dkContainer("shop-web-1", dkRunning, dkLabels(labels)))
	h.docker.put(dkContainer("shop-cache-1", dkRunning, dkLabels(map[string]string{projectLabelName: "shop", serviceLabel: "cache", configHashLabel: "x"})))
	h.results[cuKey(composeArgs(p, p.Profiles, "restart"))] = core.CmdResult{ExitCode: 1, Stderr: []byte("daemon went away\n")}
	env := h.env("chg1")
	env.Exec = cuExec{Runner: h, before: func(c core.Cmd) {
		if cuKey(c.Args) == cuKey(composeArgs(p, p.Profiles, "restart")) {
			_, _ = h.docker.StopContainer(context.Background(), dkID("shop-web-1"), 0)
		}
	}}
	_, err := h.dk().composeRestart().Handler.Apply(context.Background(), env, json.RawMessage(cuInput))
	if err == nil || core.IsDefinite(err) || errcode.From(err).Code != errcode.DockerComposeUnavailable {
		t.Fatalf("Apply = %v, want an indefinite %s", err, errcode.DockerComposeUnavailable)
	}
	effs := h.journal.effects()
	if len(effs) != 2 {
		t.Fatalf("%d effects, want the two intended before the run", len(effs))
	}
	for _, e := range effs {
		if want := map[bool]core.EffectState{true: core.EffectMade, false: core.EffectSkipped}[e.Resource == containerResource(dkID("shop-web-1"))]; e.State != want {
			t.Errorf("effect on %s is %s, want %s", e.Resource, e.State, want)
		}
	}
}

func TestCURestartInverseStartsWhatIsStopped(t *testing.T) {
	ctx := context.Background()
	h := newDKHost(t)
	cuCacheToo(h, cuProject(t, h))
	cuContainers(h)
	def := h.dk().composeRestart()
	env := h.env("chg1")
	if _, err := def.Handler.Apply(ctx, env, json.RawMessage(cuInput)); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	effs := h.journal.effects()
	if _, err := h.docker.StopContainer(ctx, dkID("shop-web-1"), time.Second); err != nil {
		t.Fatal(err)
	}
	for _, e := range effs {
		res, err := def.Handler.Inverse(ctx, env, e)
		if err != nil || res.Resource != "" {
			t.Errorf("Inverse of %s = %+v, %v, want an empty result", e.Resource, res, err)
		}
	}
	for _, name := range []string{"shop-web-1", "shop-cache-1"} {
		if c, _ := h.docker.container(dkID(name)); !c.State.Running {
			t.Errorf("%s is stopped after the undo, want it running as before", name)
		}
	}
	if c, _ := h.docker.container(dkID("shop-db-1")); c.State.Running {
		t.Error("shop-db-1 was started by the undo, but it was stopped before the restart")
	}
}

func TestCURestartInverseFailures(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		definite bool
	}{
		{"a refusal of the daemon", &dockerapi.APIError{StatusCode: 409, Message: "container is paused"}, true},
		{"a failure to reach the daemon", errors.New("connection reset"), false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			h := newDKHost(t)
			cuCacheToo(h, cuProject(t, h))
			cuContainers(h)
			def := h.dk().composeRestart()
			env := h.env("chg1")
			if _, err := def.Handler.Apply(ctx, env, json.RawMessage(cuInput)); err != nil {
				t.Fatalf("Apply: %v", err)
			}
			e := h.journal.effects()[1]
			if _, err := h.docker.StopContainer(ctx, dkID("shop-web-1"), time.Second); err != nil {
				t.Fatal(err)
			}
			h.docker.fail("StartContainer", tc.err)
			_, err := def.Handler.Inverse(ctx, env, e)
			if err == nil || core.IsDefinite(err) != tc.definite {
				t.Errorf("Inverse = %v (definite %v), want an error with definite %v", err, core.IsDefinite(err), tc.definite)
			}
		})
	}
}

func TestCUPullUndoChangesNothing(t *testing.T) {
	ctx := context.Background()
	h := newDKHost(t)
	cuProject(t, h)
	cuContainers(h)
	def := h.dk().composePull()
	env := h.env("chg1")
	if _, err := def.Handler.Apply(ctx, env, json.RawMessage(cuInput)); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if n := len(h.journal.effects()); n != 0 {
		t.Fatalf("pull journaled %d effects, want none", n)
	}
	calls, cmds := len(h.docker.calls()), len(h.cmds)
	res, err := def.Handler.Inverse(ctx, env, core.Effect{ChangeID: "chg1"})
	if err != nil || res.Resource != "" {
		t.Errorf("Inverse = %+v, %v, want an empty result", res, err)
	}
	if len(h.docker.calls()) != calls || len(h.cmds) != cmds {
		t.Error("the undo of a pull called the daemon or ran a command")
	}
}

func TestCUVerifyChecksTheContainersThatShouldExist(t *testing.T) {
	ctx := context.Background()
	empty := json.RawMessage("{}")
	input := json.RawMessage(cuInput)
	tests := []struct {
		name    string
		def     func(dk) core.ActionDef
		present string
		wantErr string
	}{
		{"up with containers", dk.composeUp, "web", ""},
		{"up without containers", dk.composeUp, "", "docker: project shop has no container after up"},
		{"down with containers left", dk.composeDown, "web", "docker compose down left container shop-web-1 of project shop"},
		{"down without containers", dk.composeDown, "", ""},
		{"down with a container that Compose leaves", dk.composeDown, "debug", ""},
		{"down with one of docker compose run", dk.composeDown, "run", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newDKHost(t)
			cuProject(t, h)
			h.docker.put(dkContainer("other-web-1", dkRunning, dkLabels(map[string]string{"com.docker.compose.project": "other"})))
			if s := tc.present; s == "run" {
				h.docker.put(dkContainer("shop-web-run-1", dkLabels(map[string]string{projectLabelName: "shop", serviceLabel: "web", configHashLabel: "x", oneOffLabel: "True"})))
			} else if s != "" {
				h.docker.put(dkContainer("shop-"+s+"-1", dkRunning, dkLabels(map[string]string{projectLabelName: "shop", serviceLabel: s, configHashLabel: "x"})))
			}
			err := tc.def(h.dk()).Handler.Verify(ctx, h.env("chg1"), input, empty)
			if (err == nil) != (tc.wantErr == "") || err != nil && !strings.HasSuffix(err.Error(), tc.wantErr) {
				t.Errorf("Verify = %v, want error %q", err, tc.wantErr)
			}
		})
	}
}

func TestCUContainersSkipOneRemovedAfterTheList(t *testing.T) {
	h := newDKHost(t)
	cuContainers(h)
	h.docker.fail("InspectContainer", dkAPIError(404, "No such container"))
	cs, err := h.dk().composeContainersOf(context.Background(), "shop")
	if err != nil {
		t.Fatal(err)
	}
	if len(cs) != 2 {
		t.Errorf("%d containers, want the two of shop still there", len(cs))
	}
	h.docker.fail("InspectContainer", dkAPIError(500, "boom"))
	if _, err := h.dk().composeContainersOf(context.Background(), "shop"); err == nil {
		t.Error("an Engine failure other than not found was ignored")
	}
}

// TestComposeLockKeys: every Compose action holds compose:<project> beside
// docker, so another module's change to the same project waits for it; a
// container action computes no project key.
func TestComposeLockKeys(t *testing.T) {
	h := newDKHost(t)
	k := h.dk()
	for _, def := range []core.ActionDef{k.composeUp(), k.composeDown(), k.composePull(), k.composeRestart()} {
		s := def.Spec
		if s.LockKeysFor == nil || !slices.Equal(s.LockKeyPrefixes, []string{"compose:"}) || !slices.Equal(s.LockKeys, []string{"docker"}) {
			t.Errorf("%s: LockKeysFor set %v, prefixes %v, static keys %v; want compose: computed beside docker",
				s.Name, s.LockKeysFor != nil, s.LockKeyPrefixes, s.LockKeys)
			continue
		}
		keys, err := s.LockKeysFor(json.RawMessage(`{"project":"web"}`))
		if err != nil || !slices.Equal(keys, []string{"compose:web"}) {
			t.Errorf("%s keys for web = %v, %v; want [compose:web]", s.Name, keys, err)
		}
		for _, bad := range []string{`{"project":""}`, `{"project":"Web/x"}`, `{}`, `[`} {
			if keys, err := s.LockKeysFor(json.RawMessage(bad)); err == nil {
				t.Errorf("%s keys for %s = %v, want an error", s.Name, bad, keys)
			}
		}
	}
	for _, def := range []core.ActionDef{k.containerStart(), k.containerStop(), k.containerRemove()} {
		if s := def.Spec; s.LockKeysFor != nil || len(s.LockKeyPrefixes) != 0 {
			t.Errorf("%s computes lock keys, want none", s.Name)
		}
	}
	if _, err := core.NewRegistry(cuModule{k: k}); err != nil {
		t.Fatalf("the registry refused the Compose actions: %v", err)
	}
}

// Every run that may pull finds the sign-ins in its configuration, whatever an
// agent that stopped left of it, and with the docker module off too. No run takes
// away what root made by hand.
func TestRegistryCompose(t *testing.T) {
	w := newUpWorld(t)
	k := w.h.dk()
	if _, err := w.h.db.Writer().Exec("INSERT INTO core_meta (key, value) VALUES ('module_enabled.docker', '0')"); err != nil {
		t.Fatal(err)
	}
	var found []string
	env := func(changeID string) core.Env {
		env := w.env(changeID, "")
		env.Exec = cuExec{Runner: w.h, before: func(cmd core.Cmd) {
			for _, verb := range []string{"up", "pull", "down", "restart"} {
				if slices.Contains(cmd.Args, verb) {
					found = append(found, verb+" "+strings.TrimSpace(string(w.h.files[registryFile].Data)))
				}
			}
			w.before(cmd)
		}}
		return env
	}
	ran := func(what string, err error, want ...string) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if !slices.Equal(found, want) {
			t.Errorf("%s: Compose found %q, want %q", what, found, want)
		}
		found = nil
	}
	ctx := context.Background()
	verb := func(def core.ActionDef) error {
		t.Helper()
		_, err := def.Handler.Apply(ctx, env("chg1"), json.RawMessage(cuInput))
		return err
	}

	const byHand = `{"auths":{"harbor.example.com":{"auth":"eA=="}}}`
	w.h.files[registryFile] = dkFile{Mode: 0o600, Data: []byte(byHand)}
	ran("up without a sign-in", verb(k.composeUp()), "up "+byHand)
	ran("pull without a sign-in", verb(k.composePull()), "pull "+byHand)

	signIn := func(password string) string {
		registryauthtest.SignIn(t, w.h.env(""), "ghcr.io", password)
		return `{"auths":{"ghcr.io":{"auth":"` + base64.StdEncoding.EncodeToString([]byte("acme:"+password)) + `"}}}`
	}
	entry := signIn("one")
	ran("up", verb(k.composeUp()), "up "+entry)
	entry = signIn("two")
	ran("pull", verb(k.composePull()), "pull "+entry)
	signIn("three")
	ran("down and restart ask no registry", errors.Join(verb(k.composeRestart()), verb(k.composeDown())), "restart "+entry, "down "+entry)
	entry = signIn("four")
	_, err := w.task(t, env("chg2"), cuInput)
	ran("an update", err, "pull "+entry, "up "+entry)
	entry = signIn("five")
	effects := w.h.journal.effects()
	_, err = k.composeUpdate().Handler.Inverse(ctx, env("chg3"), effects[len(effects)-1])
	ran("the undo of an update", err, "up "+entry)
}
