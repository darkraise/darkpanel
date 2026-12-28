package docker

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/modules/docker/autoupdate"
	"github.com/darkraise/darkpanel/internal/modules/docker/registryauth/registryauthtest"
	"github.com/darkraise/darkpanel/internal/modules/docker/update"
	"github.com/darkraise/darkpanel/internal/platform"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

var (
	uwHash  = strings.Repeat("a", 64)
	uwOld   = "sha256:" + dkID("image:nginx:1.27-old")
	uwFresh = "sha256:" + dkID("image:nginx:1.27-new")
)

// upWorld is project shop on a fake host whose Compose runs act on the fake
// daemon: pull moves nginx:1.27 to a fresh image, and up recreates the
// containers of the services it names, or all, from the image their reference
// tags now, leaving them exited 1 for the first failUps runs.
type upWorld struct {
	h       *dkHost
	p       projectRow
	failUps int
	ups     int
	pulls   int
}

func newUpWorld(t *testing.T) *upWorld {
	t.Helper()
	h := newDKHost(t)
	w := &upWorld{h: h, p: cuProject(t, h)}
	w.hashes("web " + uwHash + "\n")
	h.docker.putImage(dockerapi.ImageSummary{ID: uwOld, RepoTags: []string{"nginx:1.27"}, RepoDigests: []string{"nginx@" + uwOld}, Created: 1790812800, Containers: -1, SharedSize: -1})
	h.docker.putNetwork(dkNetwork("shop_default"))
	w.add("web", 1, dkRunning)
	return w
}

// add puts container shop-<service>-<n> on the host, as Compose makes it: it runs
// the old image of nginx:1.27 with the hash uwHash on the project's network.
func (w *upWorld) add(service string, n int, opts ...func(*dockerapi.ContainerJSON)) {
	c := dkContainer(fmt.Sprintf("shop-%s-%d", service, n), dkOnNetwork(dkID("network:shop_default")), dkLabels(map[string]string{
		projectLabelName: "shop", serviceLabel: service, configHashLabel: uwHash, "com.docker.compose.container-number": strconv.Itoa(n),
	}))
	c.Image, c.Config.Image = uwOld, "nginx:1.27"
	for _, o := range opts {
		o(&c)
	}
	w.h.docker.put(c)
}

// waits makes a container wait for what its service depends on, as Compose
// writes it on the container.
func waits(dependsOn string) func(*dockerapi.ContainerJSON) {
	return func(c *dockerapi.ContainerJSON) { c.Config.Labels["com.docker.compose.depends_on"] = dependsOn }
}

// declare makes the project's files declare the services, beside other members
// of the resolved configuration in more, each with the hash uwHash.
func (w *upWorld) declare(services, more string) {
	w.h.t.Helper()
	const networks = `"networks": {"default": {"name": "shop_default", "ipam": {}}}`
	if !strings.Contains(more, `"networks"`) {
		more += networks + ","
	}
	var names map[string]any
	if err := json.Unmarshal([]byte(services), &names); err != nil {
		w.h.t.Fatal(err)
	}
	ccConfig(w.h, w.p, w.p.Profiles, `{"name": "shop", `+more+`"services": `+services+`}`)
	var hashes strings.Builder
	for _, s := range slices.Sorted(maps.Keys(names)) {
		hashes.WriteString(s + " " + uwHash + "\n")
	}
	w.hashes(hashes.String())
}

// hashes scripts the output of `config --hash *`.
func (w *upWorld) hashes(out string) {
	w.h.results[cuKey(composeArgs(w.p, w.p.Profiles, "config", "--hash", "*"))] = core.CmdResult{Stdout: []byte(out)}
}

// resolved scripts what `config --hash *` answers with the override that it
// reads from its stdin.
func (w *upWorld) resolved(res core.CmdResult) {
	p := w.p
	p.Files = append(slices.Clone(p.Files), "/dev/stdin")
	w.h.results[cuKey(composeArgs(p, p.Profiles, "config", "--hash", "*"))] = res
}

func (w *upWorld) before(cmd core.Cmd) {
	f := w.h.docker
	f.mu.Lock()
	defer f.mu.Unlock()
	switch names := slices.Index(cmd.Args, "--"); {
	case slices.Contains(cmd.Args, "pull"):
		w.pulls++
		for id, i := range f.images {
			i.RepoTags = slices.DeleteFunc(i.RepoTags, func(t string) bool { return t == "nginx:1.27" })
			f.images[id] = i
		}
		f.images[uwFresh] = dockerapi.ImageSummary{ID: uwFresh, RepoTags: []string{"nginx:1.27"}, RepoDigests: []string{"nginx@" + uwFresh}, Created: 1790899200, Containers: -1, SharedSize: -1}
	case slices.Contains(cmd.Args, "up"):
		w.ups++
		for id, c := range f.containers {
			if c.Config.Labels[projectLabelName] != "shop" || c.Config.Labels[oneOffLabel] != "" || names > 0 && !slices.Contains(cmd.Args[names:], c.Config.Labels[serviceLabel]) {
				continue
			}
			if img, ok := f.findImage(c.Config.Image); ok {
				c.Image = img
			}
			c.State = dockerapi.ContainerState{Status: "running", Running: true, Pid: 1}
			if w.ups <= w.failUps {
				c.State = dockerapi.ContainerState{Status: "exited", ExitCode: 1}
			}
			f.containers[id] = c
		}
	}
}

func (w *upWorld) env(changeID string, actor string) core.Env {
	env := w.h.env(changeID)
	env.Exec = cuExec{Runner: w.h, before: w.before}
	if actor != "" {
		env.Principal = core.Principal{Actor: actor, Scope: core.ScopeOperate}
	}
	return env
}

func (w *upWorld) image() string {
	c, _ := w.h.docker.container("shop-web-1")
	return c.Image
}

// verbs are the Compose verbs run, in order.
func (w *upWorld) verbs() []string {
	var out []string
	for _, c := range w.h.cmds {
		switch {
		case slices.Contains(c.Args, "pull"):
			out = append(out, "pull")
		case slices.Contains(c.Args, "up"):
			out = append(out, "up")
		}
	}
	return out
}

func (w *upWorld) task(t *testing.T, env core.Env, in string) (ComposeUpdated, error) {
	t.Helper()
	raw, err := w.h.dk().composeUpdate().Handler.Task(context.Background(), env, json.RawMessage(in))
	var out ComposeUpdated
	if err == nil {
		if jerr := json.Unmarshal(raw, &out); jerr != nil {
			t.Fatal(jerr)
		}
	}
	return out, err
}

func (w *upWorld) record(e core.Effect, post bool) update.Record {
	doc := e.Before
	if post {
		doc = *e.Post
	}
	var r update.Record
	_ = json.Unmarshal(doc.State, &r)
	return r
}

func TestComposeUpdate(t *testing.T) {
	ctx := context.Background()

	t.Run("routine", func(t *testing.T) {
		w := newUpWorld(t)
		def := w.h.dk().composeUpdate()
		if s := def.Spec; s.Name != "docker.compose.update" || s.Class != core.ClassCompensable || !s.Task || s.MinScope != core.ScopeOperate ||
			s.ApplyTimeout.Minutes() != 30 || !slices.Equal(s.LockKeys, []string{"docker"}) {
			t.Errorf("spec %+v", s)
		}
		if keys, err := def.Spec.LockKeysFor(json.RawMessage(`{"project":"shop"}`)); err != nil || !slices.Equal(keys, []string{"compose:shop"}) {
			t.Errorf("lock keys %v, %v", keys, err)
		}
		plan, err := def.Handler.Plan(ctx, w.env("", ""), json.RawMessage(cuInput))
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		has := func(s string) bool {
			return slices.ContainsFunc(plan.Diff, func(l core.DiffLine) bool { return strings.Contains(l.Text, s) })
		}
		for _, s := range []string{"a recreated container loses its writable layer", "the undo restores the images, not data the new version wrote",
			"service web: nginx:1.27 is pulled"} {
			if !has(s) {
				t.Errorf("plan %+v lacks %q", plan.Diff, s)
			}
		}
		if len(w.verbs()) != 0 {
			t.Errorf("the plan ran %v", w.verbs())
		}
		out, err := w.task(t, w.env("chg1", ""), cuInput)
		if err != nil {
			t.Fatalf("Task: %v", err)
		}
		if !slices.Equal(w.verbs(), []string{"pull", "up"}) || w.image() != uwFresh {
			t.Errorf("verbs %v, image %s; want pull then up onto the fresh image", w.verbs(), w.image())
		}
		if out.Project != "shop" || !slices.Equal(out.Changed, []string{"web"}) {
			t.Errorf("output %+v", out)
		}
		es := w.h.journal.effects()
		if len(es) != 1 || es[0].Resource != "docker.update:shop" || es[0].State != core.EffectMade ||
			w.record(es[0], false).Services["web"].ID != uwOld || w.record(es[0], true).Services["web"].ID != uwFresh {
			t.Errorf("effects %+v", es)
		}
		if last := w.h.cmds[len(w.h.cmds)-1].Args; !slices.Equal(last, composeArgs(w.p, w.p.Profiles, "up", "-d", "--no-build", "--no-deps", "--scale=web=1", "--", "web")) {
			t.Errorf("last command %q", last)
		}

		// The undo re-tags the recorded image and runs up again.
		if _, err := def.Handler.Inverse(ctx, w.env("chg2", ""), es[0]); err != nil {
			t.Fatalf("Inverse: %v", err)
		}
		if !slices.Equal(w.verbs(), []string{"pull", "up", "up"}) || w.image() != uwOld {
			t.Errorf("after undo: verbs %v, image %s; want up onto the recorded image", w.verbs(), w.image())
		}
	})

	t.Run("config changed", func(t *testing.T) {
		w := newUpWorld(t)
		w.hashes("web " + strings.Repeat("b", 64) + "\n")
		_, err := w.h.dk().composeUpdate().Handler.Plan(ctx, w.env("", ""), json.RawMessage(cuInput))
		ccRefused(t, err, errcode.DockerComposeConfigChanged, "docker.compose.up")
		_, err = w.task(t, w.env("chg1", ""), cuInput)
		ccRefused(t, err, errcode.DockerComposeConfigChanged)
		if len(w.verbs()) != 0 || len(w.h.journal.effects()) != 0 {
			t.Errorf("a refused update ran %v and journaled %v", w.verbs(), w.h.journal.effects())
		}
	})

	// Compose hashes what an env_file holds, and config --hash its name.
	t.Run("env file", func(t *testing.T) {
		w := newUpWorld(t)
		w.declare(`{"web": {"image": "nginx:1.27", "environment": {"A": "$$b"}, "networks": {"default": null}}}`, "")
		w.hashes("web " + strings.Repeat("b", 64) + "\n")
		w.resolved(core.CmdResult{Stdout: []byte("web " + uwHash + "\n")})
		def := w.h.dk().composeUpdate()
		if _, err := def.Handler.Plan(ctx, w.env("", core.ActorAutoUpdate), json.RawMessage(cuInput)); err != nil {
			t.Fatalf("Plan: %v", err)
		}
		last := w.h.cmds[len(w.h.cmds)-1]
		if want := `{"services": {"web": {"env_file": !reset [], "environment": {"A":"$$b"}}}}`; string(last.Stdin) != want || !slices.Contains(last.Args, "/dev/stdin") {
			t.Errorf("the last command is %q with %q on its stdin, want the hashes with the values of the env files", last.Args, last.Stdin)
		}
		if out, err := w.task(t, w.env("chg1", core.ActorAutoUpdate), cuInput); err != nil || !slices.Equal(out.Changed, []string{"web"}) {
			t.Fatalf("Task = %+v, %v", out, err)
		}
		if _, err := def.Handler.Inverse(ctx, w.env("chg2", ""), w.h.journal.effects()[0]); err != nil {
			t.Fatalf("Inverse: %v", err)
		}

		w = newUpWorld(t)
		w.hashes("web " + strings.Repeat("b", 64) + "\n")
		w.resolved(core.CmdResult{ExitCode: 1, Stderr: v1r05Stderr()})
		_, err := w.h.dk().composeUpdate().Handler.Plan(ctx, w.env("", ""), json.RawMessage(cuInput))
		ccRefused(t, err, errcode.DockerComposeUnavailable, "project shop")
		v1r05Clean(t, err)
	})

	t.Run("owned", func(t *testing.T) {
		w := newUpWorld(t)
		ccDiscover(t, w.h, "darkpanel-tools", "/srv/darkpanel-tools", []string{"/srv/darkpanel-tools/compose.yaml"}, nil)
		ccDiscover(t, w.h, "blog", "/var/lib/darkpanel-data/stacks/blog/repo", []string{"/var/lib/darkpanel-data/stacks/blog/repo/compose.yaml"}, nil)
		ccDiscover(t, w.h, "darkpanel-db-pg1", "/var/lib/darkpanel-data/databases/pg1", []string{"/var/lib/darkpanel-data/databases/pg1/compose.yaml"}, nil)
		for _, p := range []string{"darkpanel-tools", "blog", "darkpanel-db-pg1"} {
			in := json.RawMessage(`{"project":"` + p + `"}`)
			_, err := w.h.dk().composeUpdate().Handler.Plan(ctx, w.env("", ""), in)
			ccRefused(t, err, errcode.DockerOwned)
			_, err = w.task(t, w.env("chg1", ""), string(in))
			ccRefused(t, err, errcode.DockerOwned)
		}
	})

	t.Run("failed wait", func(t *testing.T) {
		w := newUpWorld(t)
		w.failUps = 1
		_, err := w.task(t, w.env("chg1", ""), cuInput)
		if errcode.From(err).Code != errcode.Unavailable || !strings.Contains(errcode.From(err).Detail, "put back") || core.IsDefinite(err) {
			t.Fatalf("Task = %v, want an unavailable error that is not definite and says the images were put back", err)
		}
		if d := errcode.From(err).Detail; strings.Contains(d, "docker logs") || !strings.Contains(d, "The log of container") {
			t.Errorf("Task = %q, want no advice to read the log of a container that was replaced", d)
		}
		if !slices.Equal(w.verbs(), []string{"pull", "up", "up"}) || w.image() != uwOld {
			t.Errorf("verbs %v, image %s; want the recorded image tagged and up run again", w.verbs(), w.image())
		}
		if i, ok := w.h.docker.findImage("nginx:1.27"); !ok || i != uwOld {
			t.Errorf("nginx:1.27 tags %s, want the recorded image", i)
		}
		if es := w.h.journal.effects(); len(es) != 1 || es[0].State != core.EffectSkipped {
			t.Errorf("effects %+v, want the one effect skipped after the rollback", es)
		}
	})

	// With pull_policy: always the up of a rollback would ask the registry too.
	t.Run("a registry refuses the pull and would refuse an up", func(t *testing.T) {
		w := newUpWorld(t)
		denied := core.CmdResult{ExitCode: 18, Stderr: registryauthtest.Denied("nginx:1.27")}
		for _, verb := range [][]string{{"pull", "--policy", "always", "--", "web"}, {"up", "-d", "--no-build", "--no-deps", "--scale=web=1", "--", "web"}} {
			w.h.results[cuKey(composeArgs(w.p, w.p.Profiles, verb...))] = denied
		}
		_, err := w.task(t, w.env("chg1", ""), cuInput)
		if e := errcode.From(err); e.Code != errcode.DockerRegistryRefused || !strings.Contains(e.Detail, "were put back") || strings.Contains(e.Detail, "failed too") {
			t.Fatalf("Task = %v, want %s and the images put back", err, errcode.DockerRegistryRefused)
		}
		if i, _ := w.h.docker.findImage("nginx:1.27"); !slices.Equal(w.verbs(), []string{"pull"}) || w.image() != uwOld || i != uwOld {
			t.Errorf("verbs %v, the container runs %s and nginx:1.27 names %s; want no up and the recorded image", w.verbs(), w.image(), i)
		}
		if es := w.h.journal.effects(); len(es) != 1 || es[0].State != core.EffectSkipped {
			t.Errorf("effects %+v, want the one effect skipped, which frees the project", es)
		}
	})

	t.Run("image gone", func(t *testing.T) {
		w := newUpWorld(t)
		if _, err := w.task(t, w.env("chg1", ""), cuInput); err != nil {
			t.Fatal(err)
		}
		w.h.docker.mu.Lock()
		delete(w.h.docker.images, uwOld)
		w.h.docker.mu.Unlock()
		_, err := w.h.dk().composeUpdate().Handler.Inverse(ctx, w.env("chg2", ""), w.h.journal.effects()[0])
		ccRefused(t, err, errcode.DockerImageGone)
		// The engine asks UndoCheck before the undo starts.
		check := w.h.dk().composeUpdate().Handler.UndoCheck
		es := w.h.journal.effects()
		ccRefused(t, check(ctx, w.env("chg1", ""), es), errcode.DockerImageGone)
		if !slices.Equal(w.verbs(), []string{"pull", "up"}) || w.image() != uwFresh {
			t.Errorf("verbs %v, image %s; an undo of a pruned image must change nothing", w.verbs(), w.image())
		}
		es[0].State = core.EffectSkipped
		if err := check(ctx, w.env("chg1", ""), es); err != nil {
			t.Errorf("UndoCheck of an update that was rolled back: %v", err)
		}
	})

	t.Run("automatic attempts", func(t *testing.T) {
		const in = `{"project":"shop","autoDigest":"sha256:d1"}`
		attempt := func(w *upWorld) autoupdate.Attempt {
			t.Helper()
			a, ok, err := autoupdate.LastAttempt(ctx, w.h.db, "shop")
			if err != nil || !ok {
				t.Fatalf("LastAttempt = %v, %v", ok, err)
			}
			return a
		}

		// An update cut off at its pull leaves its digests attempted.
		w := newUpWorld(t)
		env := w.env("chg1", core.ActorAutoUpdate)
		var during autoupdate.Attempt
		env.Exec = cuExec{Runner: w.h, before: func(cmd core.Cmd) {
			if slices.Contains(cmd.Args, "pull") {
				during = attempt(w)
			}
			w.before(cmd)
		}}
		if _, err := w.task(t, env, in); err != nil {
			t.Fatal(err)
		}
		if during.Result != autoupdate.Started || during.Digest != "sha256:d1" || during.ChangeID != "chg1" || during.Code != "" {
			t.Errorf("while the update pulls the attempt is %+v, want chg1 started", during)
		}
		if a := attempt(w); a.Result != autoupdate.Succeeded || a.Digest != "sha256:d1" || a.ChangeID != "chg1" || a.Code != "" {
			t.Errorf("attempt %+v", a)
		}

		w = newUpWorld(t)
		w.failUps = 1
		if _, err := w.task(t, w.env("chg1", core.ActorAutoUpdate), in); err == nil {
			t.Fatal("the failed automatic update succeeded")
		}
		if a := attempt(w); a.Result != autoupdate.Failed || a.Digest != "sha256:d1" || a.ChangeID != "chg1" || a.Code != string(errcode.Unavailable) {
			t.Errorf("attempt %+v", a)
		}

		w = newUpWorld(t)
		w.hashes("web " + strings.Repeat("b", 64) + "\n")
		gone, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := w.h.dk().composeUpdate().Handler.Plan(gone, w.env("", core.ActorAutoUpdate), json.RawMessage(in)); err == nil {
			t.Fatal("the plan was not refused")
		}
		if a, ok, err := autoupdate.LastAttempt(ctx, w.h.db, "shop"); err != nil || ok {
			t.Errorf("a plan whose caller went away recorded %+v, %v", a, err)
		}
		if _, err := w.h.dk().composeUpdate().Handler.Plan(ctx, w.env("", core.ActorAutoUpdate), json.RawMessage(in)); err == nil {
			t.Fatal("the plan was not refused")
		}
		if a := attempt(w); a.Result != autoupdate.Refused || a.ChangeID != "" || a.Code != string(errcode.DockerComposeConfigChanged) {
			t.Errorf("attempt %+v", a)
		}

		// A failed Verify corrects the attempt.
		verify := func(ctx context.Context, w *upWorld, changeID string) error {
			return w.h.dk().composeUpdate().Handler.Verify(ctx, w.env(changeID, core.ActorAutoUpdate), json.RawMessage(in), json.RawMessage(`{"project":"shop","changed":["web"]}`))
		}
		crash := func(w *upWorld) {
			c, _ := w.h.docker.container("shop-web-1")
			c.State = dockerapi.ContainerState{Status: "exited", ExitCode: 1}
			w.h.docker.put(c)
		}
		w = newUpWorld(t)
		if _, err := w.task(t, w.env("chg1", core.ActorAutoUpdate), in); err != nil {
			t.Fatal(err)
		}
		if err := verify(ctx, w, "chg1"); err != nil {
			t.Fatal(err)
		}
		if a := attempt(w); a.Result != autoupdate.Succeeded {
			t.Errorf("after a Verify that passed: attempt %+v", a)
		}
		crash(w)
		closing, cancel := context.WithCancel(ctx)
		cancel()
		if err := verify(closing, w, "chg1"); err == nil {
			t.Error("Verify passed with its container stopped")
		}
		if a := attempt(w); a.Result != autoupdate.Succeeded {
			t.Errorf("after a Verify that the engine's end cut off, to run again: attempt %+v", a)
		}
		if err := verify(ctx, w, "chg9"); err == nil {
			t.Error("Verify passed with its container stopped")
		}
		if a := attempt(w); a.Result != autoupdate.Succeeded {
			t.Errorf("after another change's failed Verify: attempt %+v", a)
		}
		if err := verify(ctx, w, "chg1"); err == nil {
			t.Error("Verify passed with its container stopped")
		}
		if a := attempt(w); a.Result != autoupdate.Failed || a.Code != string(errcode.Unavailable) || a.ChangeID != "chg1" || a.Digest != "sha256:d1" {
			t.Errorf("after a failed Verify: attempt %+v, want it failed", a)
		}

		// A person's update records nothing.
		w = newUpWorld(t)
		if _, err := w.task(t, w.env("chg1", ""), in); err != nil {
			t.Fatal(err)
		}
		if _, ok, _ := autoupdate.LastAttempt(ctx, w.h.db, "shop"); ok {
			t.Error("a person's update recorded an automatic attempt")
		}
	})
}

// machineCompose runs the machine's Compose as the agent may, without a daemon
// and in a home of its own.
func machineCompose(t *testing.T) core.Runner {
	t.Helper()
	if err := exec.Command(composeDockerPath, "compose", "version").Run(); err != nil { //nolint:gosec // G204: a constant path
		t.Skip("this machine has no Docker Compose")
	}
	home, rules := t.TempDir(), platform.ProductionRules()
	i := slices.IndexFunc(rules, func(r platform.ExecRule) bool { return r.Path == composeDockerPath })
	return platform.NewRunner([]platform.ExecRule{{Path: composeDockerPath, Match: rules[i].Match,
		FixedEnv: []string{"HOME=" + home, "DOCKER_CONFIG=" + home, "DOCKER_HOST=unix://" + home + "/none.sock"}}})
}

// composeShop is project shop in a folder of its own, whose plans run the
// machine's Compose.
type composeShop struct {
	t   *testing.T
	h   *dkHost
	k   dk
	run core.Runner
	dir string
}

func newComposeShop(t *testing.T, file string) *composeShop {
	t.Helper()
	s := &composeShop{t: t, h: newDKHost(t), run: machineCompose(t), dir: t.TempDir()}
	if err := os.Chmod(s.dir, 0o700); err != nil { //nolint:gosec // G302: a directory
		t.Fatal(err)
	}
	for p := s.dir; p != "/"; p = filepath.Dir(p) {
		s.h.files[p] = dkFile{Mode: ccDirMode}
	}
	s.h.installCompose(pluginDir)
	s.h.docker.putNetwork(dkNetwork("shop_default"))
	s.k = s.h.dk()
	fake := s.k.d.lstat
	s.k.d.tryOpen, s.k.d.readRegular = tryOpen, readRegular
	s.k.d.lstat = func(name string) (fs.FileInfo, error) {
		if strings.HasPrefix(name, s.dir) {
			return os.Lstat(name)
		}
		return fake(name)
	}
	s.write("compose.yaml", file)
	ccDiscover(t, s.h, "shop", s.dir, []string{filepath.Join(s.dir, "compose.yaml")}, nil)
	return s
}

func (s *composeShop) write(name, text string) {
	s.t.Helper()
	if err := os.WriteFile(filepath.Join(s.dir, name), []byte(text), 0o600); err != nil {
		s.t.Fatal(err)
	}
}

// made puts a container of each service of file on the host, except of those
// in without, labelled as one that Compose makes from it.
func (s *composeShop) made(file string, without ...string) {
	s.t.Helper()
	s.write("labels.yaml", file)
	p := projectRow{Name: "shop", Directory: s.dir, Files: []string{filepath.Join(s.dir, "labels.yaml")}}
	res, err := s.run.Run(context.Background(), core.Cmd{Path: composeDockerPath, Args: composeArgs(p, nil, "config", "--hash", "*")})
	if err != nil || res.ExitCode != 0 {
		s.t.Fatalf("config --hash: %v, %s", err, res.Stderr)
	}
	for line := range strings.Lines(string(res.Stdout)) {
		service, hash, _ := strings.Cut(strings.TrimSpace(line), " ")
		if !slices.Contains(without, service) {
			s.h.docker.put(dkContainer("shop-"+service+"-1", dkRunning, dkOnNetwork(dkID("network:shop_default")), dkLabels(map[string]string{
				projectLabelName: "shop", serviceLabel: service, configHashLabel: hash,
			})))
		}
	}
}

// label is the configuration hash of service's container.
func (s *composeShop) label(service string) string {
	c, _ := s.h.docker.container("shop-" + service + "-1")
	return c.Config.Labels[configHashLabel]
}

func (s *composeShop) plan(def core.ActionDef) (core.PlanOutcome, error) {
	env := s.h.env("")
	env.Exec = s.run
	return def.Handler.Plan(context.Background(), env, json.RawMessage(cuInput))
}

// refused is the text of the refusal of an update.
func (s *composeShop) refused(code errcode.Code, detail string) string {
	s.t.Helper()
	_, err := s.plan(s.k.composeUpdate())
	ccRefused(s.t, err, code, detail)
	return err.Error() + errcode.From(err).Detail
}

const (
	runsAnother = " runs a configuration other than the one the project's files declare now"
	changedNow  = ": configuration changed (env values or files of the project)"
)

// upNames are the services that the plan of an up says it changes. The plan
// holds none of values.
func (s *composeShop) upNames(values ...string) (names []string) {
	s.t.Helper()
	out, err := s.plan(s.k.composeUp())
	if err != nil {
		s.t.Fatalf("the plan of an up: %v", err)
	}
	for _, l := range out.Diff {
		if slices.ContainsFunc(values, func(v string) bool { return strings.Contains(l.Text, v) }) {
			s.t.Errorf("the plan line %q holds a value of an env file", l.Text)
		}
		if name, ok := strings.CutSuffix(l.Text, changedNow); ok {
			names = append(names, strings.TrimPrefix(name, "service "))
		}
	}
	return names
}

// The label Compose writes on a container covers what the env files of its
// service held at the up, as if the Compose file had the values. The machine's
// Compose tells whether a file changed since, for every way to name one.
func TestComposeUpdateKnowsEnvFiles(t *testing.T) {
	const held, other = "m12-env-value-one", "m12-env-value-two"
	files := map[string]string{"short.env": "A=" + held + "\n", "list.env": "B=" + held + "\n", "more.env": "C=1\n", "long.env": "D=" + held + "\n", ".env": "TAG=" + held + "\n"}
	s := newComposeShop(t, `services:
  beside: {image: "nginx:1.27", environment: {T: "${TAG}"}}
  dotenv: {image: "nginx:1.27", env_file: .env}
  list: {image: "nginx:1.27", env_file: [list.env, more.env]}
  long:
    image: nginx:1.27
    env_file: [{path: long.env}, {path: gone.env, required: false}]
  short: {image: "nginx:1.27", env_file: short.env}
`)
	for name, text := range files {
		s.write(name, text)
	}
	s.made(`services:
  beside: {image: "nginx:1.27", environment: {T: ` + held + `}}
  dotenv: {image: "nginx:1.27", environment: {TAG: ` + held + `}}
  list: {image: "nginx:1.27", environment: {B: ` + held + `, C: "1"}}
  long: {image: "nginx:1.27", environment: {D: ` + held + `}}
  short: {image: "nginx:1.27", environment: {A: ` + held + `}}
`)
	refused := func(code errcode.Code, detail string) {
		t.Helper()
		if text := s.refused(code, detail); strings.Contains(text, held) || strings.Contains(text, other) {
			t.Errorf("the refusal %q holds a value of an env file", text)
		}
	}

	out, err := s.plan(s.k.composeUpdate())
	if err != nil {
		t.Fatalf("the plan of a project nobody changed since its up: %v", err)
	}
	for _, l := range out.Diff {
		if strings.Contains(l.Text, held) {
			t.Errorf("the plan line %q holds a value of an env file", l.Text)
		}
	}
	files["gone.env"] = "A=1\n"
	if got := s.upNames(held, other); len(got) != 0 {
		t.Errorf("the plan of an up that changes nothing names %q", got)
	}
	for name, services := range map[string][]string{
		"short.env": {"short"}, "more.env": {"list"}, "long.env": {"long"}, "gone.env": {"long"}, ".env": {"beside", "dotenv"},
	} {
		s.write(name, files[name]+"E="+other+"\nTAG="+other+"\n")
		refused(errcode.DockerComposeConfigChanged, "service "+services[0]+runsAnother)
		if got := s.upNames(held, other); !slices.Equal(got, services) {
			t.Errorf("after an edit of %s the plan of an up names %q, want %q", name, got, services)
		}
		if name == "gone.env" {
			if err := os.Remove(filepath.Join(s.dir, name)); err != nil {
				t.Fatal(err)
			}
			continue
		}
		s.write(name, files[name])
	}

	short := filepath.Join(s.dir, "short.env")
	if err := os.Remove(short); err != nil {
		t.Fatal(err)
	}
	refused(errcode.DockerComposeUnavailable, "env file "+short+" of service short does not exist")
	if err := os.Mkdir(short, 0o700); err != nil {
		t.Fatal(err)
	}
	refused(errcode.DockerComposeUnavailable, "env file "+short+" of service short cannot be read")
}

// A container that uses the network, the processes, the IPC or the volumes of
// another one has that one's ID in its label, where the files name a service.
func TestComposeUpdateKnowsSharedContainers(t *testing.T) {
	const file = `services:
  ipc: {image: "nginx:1.27", ipc: "service:vpn"}
  net: {image: "nginx:1.27", network_mode: "service:vpn", env_file: net.env}
  pid: {image: "nginx:1.27", pid: "service:vpn"}
  spare: {image: "nginx:1.27"}
  vols: {image: "nginx:1.27", volumes_from: ["vpn:ro", "container:data"]}
  vpn: {image: "nginx:1.27", environment: {A: "1"}}
`
	s := newComposeShop(t, file)
	s.write("net.env", "B=2\n")
	id := dkID("shop-vpn-1")
	// Compose takes a container in volumes_from for a service.
	s.made(`services:
  ipc: {image: "nginx:1.27", ipc: "container:`+id+`"}
  net: {image: "nginx:1.27", network_mode: "container:`+id+`", environment: {B: "2"}}
  pid: {image: "nginx:1.27", pid: "container:`+id+`"}
  spare: {image: "nginx:1.27"}
  vols: {image: "nginx:1.27", volumes_from: ["`+id+`", data]}
  vpn: {image: "nginx:1.27", environment: {A: "1"}}
  `+id+`: {image: x}
  data: {image: x}
`, id, "data")
	for name, labels := range map[string]map[string]string{
		"a-run":      {projectLabelName: "shop", serviceLabel: "vpn", oneOffLabel: "True"},
		"shop-vpn-2": {projectLabelName: "shop", serviceLabel: "vpn", configHashLabel: s.label("vpn")},
	} {
		s.h.docker.put(dkContainer(name, dkRunning, dkOnNetwork(dkID("network:shop_default")), dkLabels(labels), func(c *dockerapi.ContainerJSON) {
			c.Image = "sha256:" + dkID("image:shop-vpn-1")
		}))
	}
	if _, err := s.plan(s.k.composeUpdate()); err != nil {
		t.Fatalf("the plan of a project nobody changed since its up: %v", err)
	}
	for service, edit := range map[string][2]string{
		"ipc":  {`ipc: "service:vpn"`, `ipc: "service:spare"`},
		"net":  {`network_mode: "service:vpn"`, `network_mode: "service:spare"`},
		"pid":  {`pid: "service:vpn"`, `pid: host`},
		"vols": {`"vpn:ro"`, `spare`},
		"vpn":  {`A: "1"`, `A: "2"`},
	} {
		s.write("compose.yaml", strings.Replace(file, edit[0], edit[1], 1))
		s.refused(errcode.DockerComposeConfigChanged, "service "+service+runsAnother)
		if got := s.upNames(); !slices.Equal(got, []string{service}) {
			t.Errorf("after an edit of %s the plan of an up names %q", service, got)
		}
	}
	s.write("compose.yaml", file)
	s.write("net.env", "B=3\n")
	s.refused(errcode.DockerComposeConfigChanged, "service net"+runsAnother)
	s.write("net.env", "B=2\n")
	for _, name := range []string{"shop-vpn-1", "shop-vpn-2"} {
		if err := s.h.docker.RemoveContainer(context.Background(), dkID(name), dockerapi.RemoveContainerOptions{Force: true}); err != nil {
			t.Fatal(err)
		}
	}
	s.refused(errcode.DockerComposeConfigChanged, "service vpn does not run, and service ipc needs it")
}

// The refusal of an update sends the operator to an up, whose plan names what
// that changes. It does without an answer of Compose, and one made before a
// change is not applied.
func TestUpPlanNamesTheServicesItChanges(t *testing.T) {
	ctx := context.Background()
	w := newUpWorld(t)
	w.hashes("cache " + uwHash + "\nweb " + uwHash + "\n")
	ccConfig(w.h, w.p, w.p.Profiles, strings.Replace(cuConfigJSON, `"services": {`, `"services": {"cache": {"image": "redis:7"},`, 1))
	plan := func() (core.PlanOutcome, string) {
		t.Helper()
		out, err := w.h.dk().composeUp().Handler.Plan(ctx, w.env("", ""), json.RawMessage(cuInput))
		if err != nil {
			t.Fatal(err)
		}
		var services []string
		for _, l := range out.Diff {
			if strings.HasPrefix(l.Text, "service ") {
				services = append(services, l.Op+l.Text)
			}
		}
		return out, strings.Join(services, "\n")
	}
	before, got := plan()
	if got != "+service cache has no container" {
		t.Errorf("the plan says %q, want only that cache has no container", got)
	}
	w.hashes("cache " + uwHash + "\nweb " + strings.Repeat("b", 64) + "\n")
	out, got := plan()
	if got != "+service cache has no container\n+service web"+changedNow {
		t.Errorf("the plan says %q, want web named too", got)
	}
	if out.StateHash == before.StateHash {
		t.Error("a plan made before an env file changed can still be applied, though it does not name web")
	}
	if again, _ := plan(); again.StateHash != out.StateHash {
		t.Error("two plans of the same project differ in their state")
	}
	w.h.results[cuKey(composeArgs(w.p, w.p.Profiles, "config", "--hash", "*"))] = core.CmdResult{ExitCode: 1, Stderr: v1r05Stderr()}
	if out, got = plan(); got != "+service cache has no container\n+service web: configuration changed (perhaps env values or files of the project)" {
		t.Errorf("without an answer of Compose the plan says %q, want that it cannot tell", got)
	}
	if b, _ := json.Marshal(out); strings.Contains(string(b), v1r05Secret) {
		t.Errorf("the plan %s holds what Compose printed", b)
	}
}

// Every update of a host's projects takes its lock "docker", and the
// controller counts each automatic one whose plan passed. While another change
// holds a lock it needs, the plan is refused as busy, before it runs Compose,
// and leaves the attempt to a later tick.
func TestAutomaticPlanWaitsForTheLocks(t *testing.T) {
	ctx := context.Background()
	const in = `{"project":"shop","autoDigest":"sha256:d1"}`
	w := newUpWorld(t)
	plan := func(actor string) error {
		_, err := w.h.dk().composeUpdate().Handler.Plan(ctx, w.env("", actor), json.RawMessage(in))
		return err
	}
	for _, c := range []struct {
		key  string
		busy bool
	}{{lockKey, true}, {"compose:shop", true}, {lifecycle.ReserveAll, true}, {"compose:blog", false}, {"stacks:shop", false}} {
		if _, err := w.h.db.Writer().Exec("INSERT INTO core_locks (key, owner) VALUES (?, 'other')", c.key); err != nil {
			t.Fatal(err)
		}
		ran := len(w.h.cmds)
		err := plan(core.ActorAutoUpdate)
		if got := err != nil && errcode.From(err).Code == errcode.ChangeBusy && core.IsDefinite(err) && len(w.h.cmds) == ran; got != c.busy || !c.busy && err != nil {
			t.Errorf("while %s is held the automatic plan answered %v after %d commands, want it busy before the first: %t", c.key, err, len(w.h.cmds)-ran, c.busy)
		}
		if a, ok, err := autoupdate.LastAttempt(ctx, w.h.db, "shop"); err != nil || ok {
			t.Errorf("while %s is held the plan recorded the attempt %+v, %v", c.key, a, err)
		}
		if err := plan(""); err != nil {
			t.Errorf("while %s is held a person's plan answered %v, want the diff", c.key, err)
		}
		if _, err := w.h.db.Writer().Exec("DELETE FROM core_locks"); err != nil {
			t.Fatal(err)
		}
	}
	if err := plan(core.ActorAutoUpdate); err != nil {
		t.Errorf("with every lock free the automatic plan answered %v", err)
	}
}

// An automatic update that is refused is not tried again for the same images.
func TestAutomaticPlanWaitsForABackup(t *testing.T) {
	ctx := context.Background()
	w := newUpWorld(t)
	w.h.docker.put(dkContainer("side", dkRunning, func(c *dockerapi.ContainerJSON) { c.HostConfig.NetworkMode = "container:shop-web-1" }))
	k := w.h.dk()
	k.d.held = func(_ context.Context, id string, _ ...string) error {
		if id == dkID("side") {
			return errcode.New(errcode.BackupsBusy, "a backup holds container side")
		}
		return nil
	}
	for actor, want := range map[string]errcode.Code{core.ActorAutoUpdate: errcode.ChangeBusy, "": errcode.BackupsBusy} {
		_, err := k.composeUpdate().Handler.Plan(ctx, w.env("", actor), json.RawMessage(`{"project":"shop","autoDigest":"sha256:d1"}`))
		if e := errcode.From(err); e.Code != want || !strings.HasPrefix(e.Detail, "a backup holds container side") || !core.IsDefinite(err) {
			t.Errorf("the plan of actor %q answers %v, want %s", actor, err, want)
		}
	}
	if a, ok, err := autoupdate.LastAttempt(ctx, w.h.db, "shop"); err != nil || ok {
		t.Errorf("the plan recorded the attempt %+v, %v", a, err)
	}
}
