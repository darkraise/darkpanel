package databases

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/modules/docker/autoupdate"
	"github.com/darkraise/darkpanel/internal/modules/docker/update"
	"github.com/darkraise/darkpanel/internal/platform"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

var (
	refUpdate = core.ActionRef{Name: "databases.instance.update", Version: 1}
	refAuto   = core.ActionRef{Name: "databases.instance.autoupdate", Version: 1}
)

// The image pg1's tag names when the instance is created, and the one a
// pull moves the tag to.
const (
	pgRef   = "postgres:16"
	pgFirst = "sha256:postgres-16-1"
	pgNext  = "sha256:postgres-16-2"
)

// fakeImages is the fake daemon's image store: what each tag names, what
// the next pull moves it to, and the images whose container never reports
// healthy.
type fakeImages struct {
	mu        sync.Mutex
	tags      map[string]string
	next      map[string]string
	known     map[string]bool
	unhealthy map[string]bool
}

var composeImagePattern = regexp.MustCompile(`(?m)^\s+image: (\S+)$`)

// composeImage is the image of the Compose file a command names with -f.
func composeImage(t *testing.T, args []string) string {
	t.Helper()
	i := slices.Index(args, "-f")
	if i < 0 || i+1 >= len(args) {
		t.Fatalf("the command %v names no Compose file", args)
	}
	b, err := os.ReadFile(args[i+1])
	if err != nil {
		t.Fatal(err)
	}
	m := composeImagePattern.FindSubmatch(b)
	if m == nil {
		t.Fatalf("%s names no image", args[i+1])
	}
	return string(m[1])
}

// keepImages makes the fake daemon keep images: up makes a container from
// the image its Compose file's tag names, and a pull moves the tag.
func (r *rig) keepImages() *fakeImages {
	im := &fakeImages{tags: map[string]string{}, next: map[string]string{}, known: map[string]bool{}, unhealthy: map[string]bool{}}
	r.docker.images = im
	r.docker.onUp = func(project string, c *dockerapi.ContainerJSON) {
		name := strings.TrimPrefix(project, "darkpanel-db-")
		ref := composeImage(r.t, []string{"-f", filepath.Join(r.treeDir, name, composeFileName)})
		im.mu.Lock()
		defer im.mu.Unlock()
		id, ok := im.tags[ref]
		if !ok {
			id = "sha256:" + strings.ReplaceAll(ref, ":", "-") + "-1"
			im.tags[ref] = id
		}
		im.known[id] = true
		c.Image, c.Config.Image = id, ref
		c.Config.Labels["com.docker.compose.service"] = serviceName
		if im.unhealthy[id] {
			c.State.Health = &dockerapi.ContainerHealth{Status: "unhealthy"}
		}
	}
	r.run.onPull = func(cmd core.Cmd) {
		ref := composeImage(r.t, cmd.Args)
		im.mu.Lock()
		defer im.mu.Unlock()
		if next, ok := im.next[ref]; ok {
			im.tags[ref], im.known[next] = next, true
		}
	}
	return im
}

func (im *fakeImages) tag(ref string) string {
	im.mu.Lock()
	defer im.mu.Unlock()
	return im.tags[ref]
}

func (d *fakeDocker) ListContainers(_ context.Context, opts dockerapi.ListContainersOptions) ([]dockerapi.ContainerSummary, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !opts.All {
		return nil, errors.New("fakeDocker: the list leaves out stopped containers")
	}
	var out []dockerapi.ContainerSummary
	for name, c := range d.containers {
		out = append(out, dockerapi.ContainerSummary{ID: name, Names: []string{"/" + name}, Image: c.Config.Image})
	}
	slices.SortFunc(out, func(a, b dockerapi.ContainerSummary) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

func (d *fakeDocker) InspectImage(_ context.Context, ref string) (dockerapi.ImageInspect, error) {
	if d.images == nil {
		return dockerapi.ImageInspect{}, errors.New("fakeDocker: this test keeps no images")
	}
	d.images.mu.Lock()
	defer d.images.mu.Unlock()
	if id, ok := d.images.tags[ref]; ok {
		ref = id
	}
	if !d.images.known[ref] {
		return dockerapi.ImageInspect{}, errNoSuch
	}
	return dockerapi.ImageInspect{ID: ref}, nil
}

func (d *fakeDocker) TagImage(_ context.Context, id, repo, tag string) error {
	if d.images == nil {
		return errors.New("fakeDocker: this test keeps no images")
	}
	d.mu.Lock()
	d.calls = append(d.calls, "tag "+id+" "+repo+":"+tag)
	d.mu.Unlock()
	d.images.mu.Lock()
	defer d.images.mu.Unlock()
	d.images.tags[repo+":"+tag] = id
	return nil
}

// memEffects is a change's effect journal in memory.
type memEffects struct {
	mu   sync.Mutex
	list []core.Effect
}

func (j *memEffects) Intend(_ context.Context, e core.Effect, _ []byte) (int, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	e.Seq, e.State = len(j.list)+1, core.EffectIntended
	j.list = append(j.list, e)
	return e.Seq, nil
}

func (j *memEffects) set(seq int, from, to core.EffectState, post *core.StateDoc) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if seq < 1 || seq > len(j.list) || j.list[seq-1].State != from {
		return errors.New("memEffects: an illegal transition")
	}
	j.list[seq-1].State, j.list[seq-1].Post = to, post
	return nil
}

func (j *memEffects) Made(_ context.Context, seq int, _ string, post core.StateDoc) error {
	return j.set(seq, core.EffectIntended, core.EffectMade, &post)
}

func (j *memEffects) Skipped(_ context.Context, seq int) error {
	return j.set(seq, core.EffectIntended, core.EffectSkipped, nil)
}

func (j *memEffects) List(context.Context) ([]core.Effect, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return slices.Clone(j.list), nil
}

func (j *memEffects) Secret(context.Context, int) ([]byte, error) { return nil, nil }

// only is the journal's single effect.
func (j *memEffects) only(t *testing.T) core.Effect {
	t.Helper()
	list, _ := j.List(context.Background())
	if len(list) != 1 {
		t.Fatalf("the journal holds %d effects, want 1: %+v", len(list), list)
	}
	return list[0]
}

func imageState(id string) string {
	return `{"services":{"db":{"id":"` + id + `","ref":"` + pgRef + `"}}}`
}

// updateRig is a rig with instance pg1 running pgFirst, a newer image for
// the next pull, and the env of an update's task.
func updateRig(t *testing.T) (*rig, *fakeImages, *memEffects, core.Env) {
	t.Helper()
	r := newRig(t)
	im := r.keepImages()
	if v := r.create(pg1); v.State != core.StateCompleted {
		t.Fatalf("create ended %s: %+v", v.State, v.Error)
	}
	if got := r.docker.container("darkpanel-db-pg1").Image; got != pgFirst {
		t.Fatalf("the created container runs %q, want %s", got, pgFirst)
	}
	im.mu.Lock()
	im.next[pgRef] = pgNext
	im.mu.Unlock()
	j := &memEffects{}
	env := r.cfg.Base
	env.Effects, env.ChangeID = j, "c-update"
	return r, im, j, env
}

func (r *rig) updateVectors(verbs ...string) []string {
	dir := filepath.Join(r.treeDir, "pg1")
	out := make([]string, len(verbs))
	for i, v := range verbs {
		out[i] = "/usr/bin/docker compose --project-directory " + dir + " -p darkpanel-db-pg1 -f " + filepath.Join(dir, "compose.yaml") + " " + v
	}
	return out
}

func tagCalls(r *rig) []string {
	var out []string
	for _, c := range r.docker.called() {
		if strings.HasPrefix(c, "tag ") {
			out = append(out, c)
		}
	}
	return out
}

func TestInstanceUpdate(t *testing.T) {
	ctx := context.Background()
	in := UpdateInput{Name: "pg1"}
	const up, upBack = "up -d --no-build", "up -d --no-build --pull missing"
	retag := []string{"tag " + pgFirst + " " + pgRef}

	t.Run("declared as a task action", func(t *testing.T) {
		r := newRig(t)
		def, ok := r.reg.Action(refUpdate)
		if !ok {
			t.Fatal("databases.instance.update is not registered")
		}
		s := def.Spec
		if !s.Task || !s.LongRunning || s.ApplyTimeout != 30*time.Minute || s.MinScope != core.ScopeOperate ||
			s.Class != core.ClassCompensable || s.Side != core.SideAgent || s.StepUp || s.UndoStepUp || s.ForwardOnly {
			t.Errorf("spec = %+v, want a compensable operate task action of 30 minutes on the agent", s)
		}
		keys, err := s.LockKeysFor(json.RawMessage(`{"name":"pg1"}`))
		if err != nil || !slices.Equal(keys, []string{"compose:darkpanel-db-pg1"}) || !slices.Equal(s.LockKeyPrefixes, []string{"compose:"}) ||
			len(s.LockKeys) != 0 {
			t.Errorf("lock keys = %v, %v, prefixes %v, static %v", keys, err, s.LockKeyPrefixes, s.LockKeys)
		}
		h := def.Handler
		if h.Task == nil || h.Apply != nil || h.Plan == nil || h.Verify == nil || h.Observe == nil || h.Inverse == nil {
			t.Errorf("handler = %+v, want a task with a plan, a verify and an undo", h)
		}
	})

	t.Run("plan", func(t *testing.T) {
		r, _, _, _ := updateRig(t)
		r.docker.edit(func() {
			for name, image := range map[string]string{"web-db": pgRef, "shop-db": pgRef, "old-db": "postgres:15"} {
				r.docker.containers[name] = dockerapi.ContainerJSON{ID: name, Name: "/" + name, Config: dockerapi.ContainerConfig{Image: image}}
			}
		})
		warned := func() bool {
			t.Helper()
			pv, err := r.planOf(refUpdate, in)
			if err != nil {
				t.Fatal(err)
			}
			if !hasLine(pv.Diff, "+", "pull "+pgRef, "recreate", "restarts") {
				t.Errorf("the plan does not say it pulls %s, recreates the container and restarts the database: %+v", pgRef, pv.Diff)
			}
			if !hasLine(pv.Diff, " ", "not healthy within 5 seconds", "previous image", "undo") {
				t.Errorf("the plan does not describe the rollback and the undo: %+v", pv.Diff)
			}
			if !hasLine(pv.Diff, " ", "darkpanel-db-pg1-data", "kept") {
				t.Errorf("the plan does not say the data volume is kept: %+v", pv.Diff)
			}
			if !hasLine(pv.Diff, " ", "the tag "+pgRef, ": shop-db, web-db") {
				t.Errorf("the plan does not name the other containers of the tag alone: %+v", pv.Diff)
			}
			return hasLine(pv.Diff, core.DiffWarning, "no successful dump", "24 h")
		}
		dump := func(age time.Duration) {
			t.Helper()
			if err := r.db.Write(ctx, func(tx *sql.Tx) error { return RecordDump(ctx, tx, "pg1", rigT0.Add(-age)) }); err != nil {
				t.Fatal(err)
			}
		}
		if !warned() {
			t.Error("the plan of an instance never dumped has no warning")
		}
		if dump(25 * time.Hour); !warned() {
			t.Error("the plan has no warning with a dump 25 h old")
		}
		if dump(24 * time.Hour); !warned() {
			t.Error("the plan has no warning with a dump exactly 24 h old")
		}
		if dump(23 * time.Hour); warned() {
			t.Error("the plan warns with a dump 23 h old")
		}

		_, err := r.planOf(refUpdate, UpdateInput{Name: "nope"})
		wantRefusal(t, err, errcode.NotFound, "")
		r.docker.edit(func() {
			c := r.docker.containers["darkpanel-db-pg1"]
			c.State = dockerapi.ContainerState{Status: "exited"}
			r.docker.containers["darkpanel-db-pg1"] = c
		})
		_, err = r.planOf(refUpdate, in)
		wantRefusal(t, err, errcode.InvalidInput, "/name")
		r.docker.down("darkpanel-db-pg1")
		_, err = r.planOf(refUpdate, in)
		wantRefusal(t, err, errcode.InvalidInput, "/name")
	})

	t.Run("pulls the tag, recreates and waits", func(t *testing.T) {
		r, im, j, env := updateRig(t)
		h := updateHandler{m: r.m}
		before := len(r.run.vectors())
		onUp := r.docker.onUp
		r.docker.onUp = func(project string, c *dockerapi.ContainerJSON) {
			onUp(project, c)
			// The new container is still starting for two inspections.
			r.docker.starting = 2
		}
		out, err := h.Task(ctx, env, in)
		if err != nil {
			t.Fatal(err)
		}
		if want := (Updated{Name: "pg1", Image: pgRef, From: pgFirst, To: pgNext}); out != want {
			t.Errorf("output = %+v, want %+v", out, want)
		}
		if got, want := r.run.vectors()[before:], r.updateVectors("pull", up); !slices.Equal(got, want) {
			t.Errorf("commands = %q, want %q", got, want)
		}
		if r.docker.starting != 0 {
			t.Errorf("the task returned with %d inspections of a starting container left, want a wait until it is healthy", r.docker.starting)
		}
		e := j.only(t)
		if e.State != core.EffectMade || e.Kind != core.EffectModify || e.Resource != "databases.image:pg1" || !e.Local || !e.InverseLocal ||
			string(e.Before.State) != imageState(pgFirst) || e.Post == nil || string(e.Post.State) != imageState(pgNext) {
			t.Errorf("effect = %+v (before %s, post %+v), want the image of pg1 made from %s to %s", e, e.Before.State, e.Post, pgFirst, pgNext)
		}
		if got := tagCalls(r); len(got) != 0 {
			t.Errorf("a successful update re-tagged: %q", got)
		}
		if im.tag(pgRef) != pgNext || !r.docker.has("volume", "darkpanel-db-pg1-data") {
			t.Errorf("tag = %s, volume kept = %t", im.tag(pgRef), r.docker.has("volume", "darkpanel-db-pg1-data"))
		}

		if err := h.Verify(ctx, env, in, out); err != nil {
			t.Errorf("verify: %v", err)
		}
		if err := h.Verify(ctx, env, in, Updated{}); err != nil {
			t.Errorf("verify with recovery's zero output: %v", err)
		}
		if err := h.Verify(ctx, env, in, Updated{Name: "pg1", To: "sha256:other"}); err == nil {
			t.Error("verify passed although the container runs another image than the update reported")
		}
		r.docker.edit(func() {
			c := r.docker.containers["darkpanel-db-pg1"]
			c.State.Health = &dockerapi.ContainerHealth{Status: "unhealthy"}
			r.docker.containers["darkpanel-db-pg1"] = c
		})
		if err := h.Verify(ctx, env, in, out); err == nil {
			t.Error("verify passed for an unhealthy container")
		}
	})

	t.Run("an image that is already current changes nothing", func(t *testing.T) {
		r, im, j, env := updateRig(t)
		im.mu.Lock()
		delete(im.next, pgRef)
		im.mu.Unlock()
		out, err := updateHandler{m: r.m}.Task(ctx, env, in)
		if err != nil || out.From != pgFirst || out.To != pgFirst {
			t.Errorf("output = %+v, %v, want from and to %s", out, err, pgFirst)
		}
		if e := j.only(t); e.State != core.EffectMade || string(e.Post.State) != imageState(pgFirst) {
			t.Errorf("effect = %+v", e)
		}
	})

	// failing runs the task on a rig whose next image never gets healthy and
	// returns the error.
	failing := func(t *testing.T, deadline, wait time.Duration, prepare func(r *rig, im *fakeImages)) (*rig, *fakeImages, *memEffects, error) {
		t.Helper()
		r, im, j, env := updateRig(t)
		im.mu.Lock()
		im.unhealthy[pgNext] = true
		im.mu.Unlock()
		if prepare != nil {
			prepare(r, im)
		}
		m := r.m
		m.d.healthWait = wait
		tctx := ctx
		if deadline > 0 {
			var cancel context.CancelFunc
			tctx, cancel = context.WithTimeout(ctx, deadline)
			defer cancel()
		}
		_, err := updateHandler{m: m}.Task(tctx, env, in)
		if err == nil {
			t.Fatal("the update succeeded")
		}
		return r, im, j, err
	}
	rolledBack := func(t *testing.T, r *rig, im *fakeImages, j *memEffects, verbs ...string) {
		t.Helper()
		if got, want := r.run.vectors()[1:], r.updateVectors(verbs...); !slices.Equal(got, want) {
			t.Errorf("commands = %q, want %q", got, want)
		}
		if got := tagCalls(r); !slices.Equal(got, retag) {
			t.Errorf("tag calls = %q, want %q", got, retag)
		}
		c := r.docker.container("darkpanel-db-pg1")
		if c.Image != pgFirst || im.tag(pgRef) != pgFirst || c.State.Health == nil || c.State.Health.Status != "healthy" {
			t.Errorf("after the rollback the container runs %s (%+v) and the tag names %s, want %s healthy", c.Image, c.State.Health, im.tag(pgRef), pgFirst)
		}
		if e := j.only(t); e.State != core.EffectSkipped {
			t.Errorf("effect state = %s, want %s after a rollback that restored the image", e.State, core.EffectSkipped)
		}
	}

	t.Run("a failed wait rolls back inside the task", func(t *testing.T) {
		r, im, j, err := failing(t, 0, 40*time.Millisecond, nil)
		e := errcode.From(err)
		if e.Code != errcode.Unavailable || !strings.Contains(e.Detail, "unhealthy") || !strings.Contains(e.Detail, "previous image") ||
			!strings.Contains(e.Detail, "restored") {
			t.Errorf("err = %v, want %s saying the new container was unhealthy and the previous image was restored", err, errcode.Unavailable)
		}
		rolledBack(t, r, im, j, "pull", up, upBack)
	})

	t.Run("a failed pull puts the tag back and leaves the container", func(t *testing.T) {
		r, im, j, err := failing(t, 0, 40*time.Millisecond, func(r *rig, _ *fakeImages) { r.run.fail["pull"], r.run.fail["up"] = 18, 18 })
		if e := errcode.From(err); e.Code != errcode.DockerComposeUnavailable || !strings.Contains(e.Detail, "pull") {
			t.Errorf("err = %v, want %s naming the pull", err, errcode.DockerComposeUnavailable)
		}
		rolledBack(t, r, im, j, "pull")
	})

	t.Run("the change's deadline still rolls back", func(t *testing.T) {
		start := time.Now()
		r, im, j, err := failing(t, 300*time.Millisecond, 30*time.Second, nil)
		if took := time.Since(start); took > 10*time.Second {
			t.Errorf("the task took %s after its deadline", took)
		}
		if e := errcode.From(err); e.Code != errcode.Unavailable || !strings.Contains(e.Detail, "deadline") || !strings.Contains(e.Detail, "restored") {
			t.Errorf("err = %v, want %s naming the deadline and the restored image", err, errcode.Unavailable)
		}
		rolledBack(t, r, im, j, "pull", up, upBack)
	})

	t.Run("a rollback that fails says so and leaves the effect open", func(t *testing.T) {
		r, im, j, err := failing(t, 0, 40*time.Millisecond, func(r *rig, _ *fakeImages) {
			onUp := r.docker.onUp
			r.docker.onUp = func(project string, c *dockerapi.ContainerJSON) {
				onUp(project, c)
				if c.Image == pgNext {
					r.run.fail["up"] = 1
				}
			}
		})
		e := errcode.From(err)
		if e.Code != errcode.Unavailable || !strings.Contains(e.Detail, "unhealthy") || !strings.Contains(e.Detail, "rollback failed") ||
			!strings.Contains(e.Detail, "exit status 1") || strings.Contains(e.Detail, "restored") {
			t.Errorf("err = %v, want %s with the failed wait and the failed rollback", err, errcode.Unavailable)
		}
		if got := j.only(t); got.State != core.EffectIntended {
			t.Errorf("effect state = %s, want it left %s for the engine to settle", got.State, core.EffectIntended)
		}
		if im.tag(pgRef) != pgFirst || r.docker.container("darkpanel-db-pg1").Image != pgNext {
			t.Errorf("tag = %s, container image = %s", im.tag(pgRef), r.docker.container("darkpanel-db-pg1").Image)
		}
	})

	t.Run("a rollback whose container is not healthy is not called restored", func(t *testing.T) {
		r, _, j, err := failing(t, 0, 40*time.Millisecond, func(_ *rig, im *fakeImages) {
			im.mu.Lock()
			im.unhealthy[pgFirst] = true
			im.mu.Unlock()
		})
		if e := errcode.From(err); !strings.Contains(e.Detail, "rollback failed") || strings.Contains(e.Detail, "restored") {
			t.Errorf("err = %v, want it to say the rollback failed", err)
		}
		if got := j.only(t); got.State != core.EffectIntended {
			t.Errorf("effect state = %s, want %s", got.State, core.EffectIntended)
		}
		if got := tagCalls(r); !slices.Equal(got, retag) {
			t.Errorf("tag calls = %q, want %q", got, retag)
		}
	})

	// A rollback that could not start answers Definite for itself: it changed
	// nothing. The failed update did: the container runs the new image.
	t.Run("a rollback that changes nothing does not make the failed update Definite", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			prepare func(r *rig, im *fakeImages)
		}{
			{"the previous image was pruned", func(_ *rig, im *fakeImages) {
				im.mu.Lock()
				delete(im.known, pgFirst)
				im.mu.Unlock()
			}},
			{"the previous image could not be looked up", func(r *rig, _ *fakeImages) {
				onUp := r.docker.onUp
				r.docker.onUp = func(project string, c *dockerapi.ContainerJSON) {
					onUp(project, c)
					if c.Image == pgNext {
						r.docker.images = nil
					}
				}
			}},
		} {
			r, _, j, err := failing(t, 0, 40*time.Millisecond, tc.prepare)
			e := errcode.From(err)
			if core.IsDefinite(err) {
				t.Errorf("%s: the failed update's error %v is Definite although the container was recreated", tc.name, err)
			}
			if !strings.Contains(e.Detail, "unhealthy") || !strings.Contains(e.Detail, "rollback failed") {
				t.Errorf("%s: err = %v, want the failed wait and the failed rollback", tc.name, err)
			}
			if got := j.only(t); got.State != core.EffectIntended {
				t.Errorf("%s: effect state = %s, want %s", tc.name, got.State, core.EffectIntended)
			}
			if got := r.docker.container("darkpanel-db-pg1").Image; got != pgNext {
				t.Errorf("%s: the container runs %s, want %s left by the failed update", tc.name, got, pgNext)
			}
		}
	})

	t.Run("refusals change nothing", func(t *testing.T) {
		r, _, j, env := updateRig(t)
		h := updateHandler{m: r.m}
		before := len(r.run.vectors())
		r.docker.edit(func() {
			c := r.docker.containers["darkpanel-db-pg1"]
			c.State = dockerapi.ContainerState{Status: "exited"}
			r.docker.containers["darkpanel-db-pg1"] = c
		})
		_, err := h.Task(ctx, env, in)
		wantRefusal(t, err, errcode.InvalidInput, "/name")
		_, err2 := h.Task(ctx, env, UpdateInput{Name: "nope"})
		wantRefusal(t, err2, errcode.NotFound, "")
		if !core.IsDefinite(err) || !core.IsDefinite(err2) {
			t.Errorf("the refusals %v and %v are not Definite", err, err2)
		}
		if list, _ := j.List(ctx); len(list) != 0 || len(r.run.vectors()) != before {
			t.Errorf("a refused update journaled %+v or ran %q", list, r.run.vectors()[before:])
		}
	})

	// updated is a rig whose update completed, with its made effect as the
	// engine hands it to an undo.
	updated := func(t *testing.T) (*rig, *fakeImages, updateHandler, core.Env, core.Effect) {
		t.Helper()
		r, im, j, env := updateRig(t)
		h := updateHandler{m: r.m}
		if _, err := h.Task(ctx, env, in); err != nil {
			t.Fatal(err)
		}
		e := j.only(t)
		e.UndoTo = &e.Before
		return r, im, h, env, e
	}
	observed := func(t *testing.T, h updateHandler, env core.Env, e core.Effect) string {
		t.Helper()
		obs, err := h.Observe(ctx, env, e)
		if err != nil {
			t.Fatal(err)
		}
		if obs.Matches != 1 || !obs.Exclusive || obs.Resource != e.Resource {
			t.Errorf("observation = %+v", obs)
		}
		return string(obs.Current.State)
	}

	t.Run("the undo re-tags the recorded image and recreates", func(t *testing.T) {
		r, im, h, env, e := updated(t)
		if got := observed(t, h, env, e); got != imageState(pgNext) || got != string(e.Post.State) {
			t.Errorf("observed %s after the update, want the effect's post state %s", got, e.Post.State)
		}
		before := len(r.run.vectors())
		if _, err := h.Inverse(ctx, env, e); err != nil {
			t.Fatal(err)
		}
		if got := tagCalls(r); !slices.Equal(got, retag) {
			t.Errorf("tag calls = %q, want %q", got, retag)
		}
		if got, want := r.run.vectors()[before:], r.updateVectors(upBack); !slices.Equal(got, want) {
			t.Errorf("commands = %q, want %q", got, want)
		}
		if c := r.docker.container("darkpanel-db-pg1"); c.Image != pgFirst || im.tag(pgRef) != pgFirst {
			t.Errorf("after the undo the container runs %s and the tag names %s, want %s", c.Image, im.tag(pgRef), pgFirst)
		}
		if got := observed(t, h, env, e); got != string(e.UndoTo.State) {
			t.Errorf("observed %s after the undo, want %s", got, e.UndoTo.State)
		}
	})

	t.Run("an undo whose image was pruned changes nothing", func(t *testing.T) {
		r, im, h, env, e := updated(t)
		im.mu.Lock()
		delete(im.known, pgFirst)
		im.mu.Unlock()
		before := len(r.run.vectors())
		_, err := h.Inverse(ctx, env, e)
		if errcode.From(err).Code != errcode.DockerImageGone || !core.IsDefinite(err) {
			t.Errorf("err = %v, want a Definite %s", err, errcode.DockerImageGone)
		}
		if got := tagCalls(r); len(got) != 0 || len(r.run.vectors()) != before || im.tag(pgRef) != pgNext {
			t.Errorf("the refused undo tagged %q or ran %q", got, r.run.vectors()[before:])
		}
	})

	t.Run("an undo whose container is not healthy fails", func(t *testing.T) {
		r, im, h, env, e := updated(t)
		im.mu.Lock()
		im.unhealthy[pgFirst] = true
		im.mu.Unlock()
		h.m.d.healthWait = 40 * time.Millisecond
		_, err := h.Inverse(ctx, env, e)
		if err == nil || core.IsDefinite(err) || errcode.From(err).Code != errcode.Unavailable {
			t.Errorf("err = %v, want %s that is not Definite", err, errcode.Unavailable)
		}
		if got := tagCalls(r); !slices.Equal(got, retag) {
			t.Errorf("tag calls = %q, want %q", got, retag)
		}
	})

	t.Run("an undo of a removed instance changes nothing", func(t *testing.T) {
		r, _, h, env, e := updated(t)
		r.completed(refRemove, RemoveInput{Name: "pg1"}, "pg1")
		before := len(r.run.vectors())
		_, err := h.Inverse(ctx, env, e)
		if errcode.From(err).Code != errcode.NotFound || !core.IsDefinite(err) {
			t.Errorf("err = %v, want a Definite %s", err, errcode.NotFound)
		}
		if got := tagCalls(r); len(got) != 0 || len(r.run.vectors()) != before {
			t.Errorf("the refused undo tagged %q or ran %q", got, r.run.vectors()[before:])
		}
		if got := observed(t, h, env, e); got != `{"services":{}}` {
			t.Errorf("observed %s for a removed instance, want no service", got)
		}
	})

	t.Run("an undo that cannot start is refused before it is claimed", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			prepare func(r *rig, im *fakeImages)
			code    errcode.Code
		}{
			{"the previous image was pruned", func(_ *rig, im *fakeImages) {
				im.mu.Lock()
				defer im.mu.Unlock()
				delete(im.known, pgFirst)
			}, errcode.DockerImageGone},
			{"the instance was removed", func(r *rig, _ *fakeImages) { r.completed(refRemove, RemoveInput{Name: "pg1"}, "pg1") }, errcode.NotFound},
			{"its Compose file is gone", func(r *rig, _ *fakeImages) {
				if err := os.Remove(filepath.Join(r.treeDir, "pg1", composeFileName)); err != nil {
					t.Fatal(err)
				}
			}, errcode.NotFound},
		} {
			r, im, h, env, e := updated(t)
			e.UndoTo = nil
			if err := h.UndoCheck(ctx, env, []core.Effect{e}); err != nil {
				t.Fatalf("%s: UndoCheck refuses before it: %v", tc.name, err)
			}
			tc.prepare(r, im)
			before := len(r.run.vectors())
			wantRefusal(t, h.UndoCheck(ctx, env, []core.Effect{e}), tc.code, "")
			_, err := h.Inverse(ctx, env, e)
			if wantRefusal(t, err, tc.code, ""); !core.IsDefinite(err) {
				t.Errorf("%s: the inverse's refusal %v is not Definite", tc.name, err)
			}
			if got := tagCalls(r); len(got) != 0 || len(r.run.vectors()) != before || im.tag(pgRef) != pgNext {
				t.Errorf("%s: the refused undo tagged %q or ran %q", tc.name, got, r.run.vectors()[before:])
			}
			e.State = core.EffectSkipped
			if err := h.UndoCheck(ctx, env, []core.Effect{e}); err != nil {
				t.Errorf("%s: UndoCheck of an effect that was rolled back: %v", tc.name, err)
			}
		}
	})

	t.Run("a corrupt effect is refused", func(t *testing.T) {
		_, _, h, env, e := updated(t)
		e.UndoTo = &core.StateDoc{State: json.RawMessage(`{"services":`)}
		if _, err := h.Inverse(ctx, env, e); err == nil || !core.IsDefinite(err) {
			t.Errorf("err = %v, want a Definite refusal", err)
		}
		e.UndoTo = &core.StateDoc{State: json.RawMessage(`{"services":{}}`)}
		if _, err := h.Inverse(ctx, env, e); err == nil || !core.IsDefinite(err) {
			t.Errorf("err = %v, want a Definite refusal of an effect without an image", err)
		}
		e.Resource = "databases.instance:pg1"
		if _, err := h.Inverse(ctx, env, e); err == nil || !core.IsDefinite(err) {
			t.Errorf("err = %v, want a Definite refusal of another resource", err)
		}
	})
}

// taskUnits runs a task unit as the agent task process does, in this
// process: the unit is active until the attempt ends.
type taskUnits struct {
	core.Units
	mu     sync.Mutex
	active map[string]bool
	run    func(changeID, op string, attempt int)
}

func (u *taskUnits) set(name string, on bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.active[name] = on
}

func (u *taskUnits) StartTransientService(_ context.Context, name string, svc core.TransientService) error {
	u.set(name, true)
	go func() {
		defer u.set(name, false)
		attempt, _ := strconv.Atoi(svc.ExecStart[5])
		u.run(svc.ExecStart[3], svc.ExecStart[4], attempt)
	}()
	return nil
}

func (u *taskUnits) State(_ context.Context, name string) (core.UnitState, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.active[name] {
		return core.UnitState{LoadState: "loaded", ActiveState: "active"}, nil
	}
	return core.UnitState{LoadState: "not-found", ActiveState: "inactive"}, nil
}

// runTasks reopens the rig's engine with units for its task actions.
func (r *rig) runTasks() {
	r.t.Helper()
	r.open()
	proc := r.engine
	r.engine = nil
	units := &taskUnits{active: map[string]bool{}, run: func(changeID, op string, attempt int) {
		if err := proc.RunTask(context.Background(), changeID, op, attempt); err != nil {
			r.t.Errorf("RunTask %s %s: %v", changeID, op, err)
		}
	}}
	r.cfg.Units, r.cfg.TaskBinary = units, "/usr/local/bin/darkpanel"
	r.open()
}

// taskEnded follows the task of change id until it left state.
func (r *rig) taskEnded(id, state string) core.ChangeView {
	r.t.Helper()
	clock := r.cfg.Base.Clock.(*coretest.FakeClock)
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(time.Millisecond) {
		v, err := r.engine.Change(context.Background(), id)
		if err != nil {
			r.t.Fatal(err)
		}
		if v.State != state {
			return v
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("change %s is still %s", id, state)
		}
		if clock.Pending() > 0 {
			clock.Advance(lifecycle.TaskPoll)
		}
	}
}

// TestUpdateUndoOfAPrunedImage undoes an update through the engine: with the
// previous image pruned the undo is refused with the reason, and the instance
// stays free for a backup and for other changes.
func TestUpdateUndoOfAPrunedImage(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	im := r.keepImages()
	r.runTasks()
	if v := r.create(pg1); v.State != core.StateCompleted {
		t.Fatalf("create ended %s: %+v", v.State, v.Error)
	}
	im.mu.Lock()
	im.next[pgRef] = pgNext
	im.mu.Unlock()
	pv, err := r.planOf(refUpdate, UpdateInput{Name: "pg1"})
	if err != nil {
		t.Fatal(err)
	}
	v, err := r.engine.Apply(ctx, rigAdmin, pv.PlanID, core.ApplyOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if v = r.taskEnded(v.ID, core.StateApplying); v.State != core.StateCompleted || r.docker.container("darkpanel-db-pg1").Image != pgNext {
		t.Fatalf("the update ended %s: %+v", v.State, v.Error)
	}
	prune := func(gone bool) {
		im.mu.Lock()
		defer im.mu.Unlock()
		im.known[pgFirst] = !gone
	}
	prune(true)
	_, err = r.engine.Undo(ctx, rigAdmin, v.ID, nil)
	wantRefusal(t, err, errcode.DockerImageGone, "")
	if now := r.taskEnded(v.ID, core.StateUndoing); now.State != core.StateCompleted {
		t.Errorf("after the refused undo the change is %s, want it still completed", now.State)
	}
	const run = "backup-run:nightly"
	if ok, err := lifecycle.HoldLockKey(ctx, r.db, "compose:darkpanel-db-pg1", run); err != nil || !ok {
		t.Errorf("a backup run cannot take the instance after the refused undo: %t, %v", ok, err)
	}
	if err := lifecycle.ReleaseLockOwner(ctx, r.db, run); err != nil {
		t.Fatal(err)
	}
	prune(false)
	if _, err := r.engine.Undo(ctx, rigAdmin, v.ID, nil); err != nil {
		t.Fatal(err)
	}
	if v = r.taskEnded(v.ID, core.StateUndoing); v.State != core.StateReverted || r.docker.container("darkpanel-db-pg1").Image != pgFirst {
		t.Errorf("with the image there the undo ended %s: %+v", v.State, v.Error)
	}
}

// TestUpdateVectorsPassTheExecRule runs the update's Compose vectors
// through the agent's production exec allowlist.
func TestUpdateVectorsPassTheExecRule(t *testing.T) {
	p := module{d: deps{treeDir: TreeDir}}.project("pg1")
	for _, verb := range [][]string{{"pull"}, {"up", "-d", "--no-build"}} {
		args := p.Args(verb...)
		if p.Dir != TreeDir+"/pg1" || !slices.Equal(p.Files, []string{TreeDir + "/pg1/" + composeFileName}) || p.Name != "darkpanel-db-pg1" ||
			p.RemoveOrphans || len(p.EnvFiles) != 0 || len(p.Profiles) != 0 {
			t.Fatalf("project = %+v, want the instance's generated project", p)
		}
		matched := false
		for _, rule := range platform.ProductionRules() {
			if rule.Path == update.DockerPath && rule.Match(args) == nil {
				matched = true
			}
		}
		if !matched {
			t.Errorf("no production exec rule allows %s %v", update.DockerPath, args)
		}
	}
}

func TestAutoUpdateSetting(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	if v := r.create(pg1); v.State != core.StateCompleted {
		t.Fatalf("create ended %s: %+v", v.State, v.Error)
	}
	window := func() UpdateState {
		t.Helper()
		list, _, err := r.list(rigViewer)
		if err != nil || len(list.Instances) != 1 {
			t.Fatalf("list = %+v, %v", list, err)
		}
		insts := r.instances()
		if len(insts) != 1 || insts[0].AutoUpdateStart != list.Instances[0].Update.AutoUpdateStart ||
			insts[0].AutoUpdateEnd != list.Instances[0].Update.AutoUpdateEnd {
			t.Errorf("ListInstances gives %+v, the list read %+v", insts, list.Instances[0].Update)
		}
		return list.Instances[0].Update
	}

	s := r.spec(refAuto)
	if s.Task || s.LongRunning || s.ApplyTimeout != 30*time.Second || s.MinScope != core.ScopeAdmin || s.Class != core.ClassCompensable ||
		s.Side != core.SideAgent || s.StepUp || s.ForwardOnly {
		t.Errorf("spec = %+v, want a compensable admin action of 30 s on the agent", s)
	}

	for _, bad := range []struct {
		name string
		in   AutoUpdateInput
		path string
	}{
		{"30 minutes", AutoUpdateInput{Name: "pg1", Start: "02:00", End: "02:30"}, "/end"},
		{"59 minutes", AutoUpdateInput{Name: "pg1", Start: "02:00", End: "02:59"}, "/end"},
		{"59 minutes across midnight", AutoUpdateInput{Name: "pg1", Start: "23:30", End: "00:29"}, "/end"},
		{"an empty window", AutoUpdateInput{Name: "pg1", Start: "02:00", End: "02:00"}, "/end"},
		{"a start without an end", AutoUpdateInput{Name: "pg1", Start: "02:00"}, "/end"},
		{"an end without a start", AutoUpdateInput{Name: "pg1", End: "04:00"}, "/start"},
		{"an hour past 23", AutoUpdateInput{Name: "pg1", Start: "24:00", End: "02:00"}, ""},
		{"a minute past 59", AutoUpdateInput{Name: "pg1", Start: "02:60", End: "04:00"}, ""},
		{"one digit", AutoUpdateInput{Name: "pg1", Start: "2:00", End: "04:00"}, ""},
		{"off while off", AutoUpdateInput{Name: "pg1"}, "/start"},
	} {
		_, err := r.planOf(refAuto, bad.in)
		if e := errcode.From(err); err == nil || e.Code != errcode.InvalidInput {
			t.Errorf("%s: err = %v, want %s", bad.name, err, errcode.InvalidInput)
			continue
		}
		if bad.path != "" {
			wantRefusal(t, err, errcode.InvalidInput, bad.path)
		}
	}
	_, err := r.planOf(refAuto, AutoUpdateInput{Name: "nope", Start: "02:00", End: "04:00"})
	wantRefusal(t, err, errcode.NotFound, "")
	if got := window(); got != (UpdateState{}) {
		t.Fatalf("window after refusals = %+v, want off", got)
	}

	night := AutoUpdateInput{Name: "pg1", Start: "02:00", End: "04:00"}
	pv, err := r.planOf(refAuto, night)
	if err != nil {
		t.Fatal(err)
	}
	if !hasLine(pv.Diff, "-", "automatic updates: off") || !hasLine(pv.Diff, "+", "automatic updates: daily between 02:00 and 04:00") ||
		!hasLine(pv.Diff, " ", "restarts the database") {
		t.Errorf("the plan does not show the change and that an update restarts the database: %+v", pv.Diff)
	}
	r.wantKey(refAuto, night, "", "compose:darkpanel-db-pg1")
	first := r.completed(refAuto, night, "")
	if got := window(); got != (UpdateState{AutoUpdateStart: "02:00", AutoUpdateEnd: "04:00"}) {
		t.Errorf("window = %+v, want 02:00 to 04:00", got)
	}
	if _, err := r.planOf(refAuto, night); errcode.From(err).Code != errcode.InvalidInput {
		t.Errorf("setting the window it already has: %v, want %s", err, errcode.InvalidInput)
	}

	// Exactly one hour, across midnight.
	late := AutoUpdateInput{Name: "pg1", Start: "23:30", End: "00:30"}
	second := r.completed(refAuto, late, "")
	if got := window(); got != (UpdateState{AutoUpdateStart: "23:30", AutoUpdateEnd: "00:30"}) {
		t.Errorf("window = %+v, want 23:30 to 00:30", got)
	}
	undo := func(id string) {
		t.Helper()
		if _, err := r.engine.Undo(ctx, rigAdmin, id, nil); err != nil {
			t.Fatal(err)
		}
		if v := r.settled(id, core.StateUndoing); v.State != core.StateReverted {
			t.Fatalf("undo ended %s: %+v", v.State, v.Error)
		}
	}
	undo(second.ID)
	if got := window(); got != (UpdateState{AutoUpdateStart: "02:00", AutoUpdateEnd: "04:00"}) {
		t.Errorf("window after the undo = %+v, want the previous 02:00 to 04:00", got)
	}
	undo(first.ID)
	if got := window(); got != (UpdateState{}) {
		t.Errorf("window after the undo to off = %+v, want empty strings", got)
	}

	// Turning it off is a change of its own, and its undo turns it on again.
	r.completed(refAuto, night, "")
	pv, err = r.planOf(refAuto, AutoUpdateInput{Name: "pg1"})
	if err != nil {
		t.Fatal(err)
	}
	if !hasLine(pv.Diff, "-", "daily between 02:00 and 04:00") || !hasLine(pv.Diff, "+", "automatic updates: off") {
		t.Errorf("the plan of turning it off: %+v", pv.Diff)
	}
	off := r.completed(refAuto, AutoUpdateInput{Name: "pg1"}, "")
	if got := window(); got != (UpdateState{}) {
		t.Errorf("window = %+v, want off", got)
	}
	undo(off.ID)
	if got := window(); got != (UpdateState{AutoUpdateStart: "02:00", AutoUpdateEnd: "04:00"}) {
		t.Errorf("window after undoing off = %+v, want 02:00 to 04:00", got)
	}
}

func TestAutoAttemptRecorded(t *testing.T) {
	ctx := context.Background()
	in := UpdateInput{Name: "pg1", AutoDigest: "sha256:d"}
	attempt := func(t *testing.T, r *rig, project string) (autoupdate.Attempt, bool) {
		t.Helper()
		a, ok, err := autoupdate.LastAttempt(ctx, r.db, project)
		if err != nil {
			t.Fatal(err)
		}
		a.At = ""
		return a, ok
	}

	t.Run("succeeded", func(t *testing.T) {
		r, _, _, env := updateRig(t)
		env.Principal.Actor = core.ActorAutoUpdate
		// An update cut off at its pull leaves its digest attempted.
		var during autoupdate.Attempt
		pull := r.run.onPull
		r.run.onPull = func(cmd core.Cmd) {
			during, _ = attempt(t, r, "darkpanel-db-pg1")
			pull(cmd)
		}
		if _, err := (updateHandler{m: r.m}).Task(ctx, env, in); err != nil {
			t.Fatal(err)
		}
		if want := (autoupdate.Attempt{Project: "darkpanel-db-pg1", Digest: "sha256:d", ChangeID: "c-update", Result: "started"}); during != want {
			t.Errorf("while the update pulls the attempt is %+v, want %+v", during, want)
		}
		want := autoupdate.Attempt{Project: "darkpanel-db-pg1", Digest: "sha256:d", ChangeID: "c-update", Result: "succeeded"}
		if a, ok := attempt(t, r, "darkpanel-db-pg1"); !ok || a != want {
			t.Errorf("attempt = %+v, %t; want %+v", a, ok, want)
		}
	})

	t.Run("failed after a rollback", func(t *testing.T) {
		r, im, _, env := updateRig(t)
		im.mu.Lock()
		im.unhealthy[pgNext] = true
		im.mu.Unlock()
		m := r.m
		m.d.healthWait = 20 * time.Millisecond
		env.Principal.Actor = core.ActorAutoUpdate
		_, err := (updateHandler{m: m}).Task(ctx, env, in)
		if err == nil {
			t.Fatal("the update succeeded")
		}
		want := autoupdate.Attempt{Project: "darkpanel-db-pg1", Digest: "sha256:d", ChangeID: "c-update", Result: "failed",
			Code: string(errcode.From(err).Code)}
		if a, ok := attempt(t, r, "darkpanel-db-pg1"); !ok || a != want || a.Code == "" {
			t.Errorf("attempt = %+v, %t; want %+v", a, ok, want)
		}
		if got := r.docker.container("darkpanel-db-pg1").Image; got != pgFirst {
			t.Errorf("the container runs %s after the rollback, want %s", got, pgFirst)
		}
	})

	t.Run("failed Verify", func(t *testing.T) {
		r, _, _, env := updateRig(t)
		h := updateHandler{m: r.m}
		env.Principal.Actor = core.ActorAutoUpdate
		out, err := h.Task(ctx, env, in)
		if err != nil {
			t.Fatal(err)
		}
		want := autoupdate.Attempt{Project: "darkpanel-db-pg1", Digest: "sha256:d", ChangeID: "c-update", Result: "succeeded"}
		verify := func(step string, ctx context.Context, out Updated, passes bool) {
			t.Helper()
			if err := h.Verify(ctx, env, in, out); (err == nil) != passes {
				t.Errorf("%s: Verify = %v, want it to pass: %t", step, err, passes)
			}
			if a, ok := attempt(t, r, "darkpanel-db-pg1"); !ok || a != want {
				t.Errorf("%s: attempt = %+v, %t; want %+v", step, a, ok, want)
			}
		}
		other := out
		other.To = "sha256:other"
		closing, cancel := context.WithCancel(ctx)
		cancel()
		verify("a healthy container", ctx, out, true)
		verify("a closing engine, which verifies again", closing, other, false)
		want.Result, want.Code = "failed", string(errcode.Internal)
		verify("another image than the update's", ctx, other, false)
	})

	t.Run("refused plan", func(t *testing.T) {
		r, _, _, env := updateRig(t)
		env.Principal.Actor = core.ActorAutoUpdate
		ghost := UpdateInput{Name: "ghost", AutoDigest: "sha256:d"}
		_, err := (updateHandler{m: r.m}).Plan(ctx, env, ghost)
		if errcode.From(err).Code != errcode.NotFound {
			t.Fatalf("plan of an unknown instance: %v", err)
		}
		want := autoupdate.Attempt{Project: "darkpanel-db-ghost", Digest: "sha256:d", Result: "refused", Code: string(errcode.NotFound)}
		if a, ok := attempt(t, r, "darkpanel-db-ghost"); !ok || a != want {
			t.Errorf("attempt = %+v, %t; want %+v", a, ok, want)
		}
		refusedAttempt(ctx, env, in, errcode.New(errcode.ChangeBusy, "busy"))
		if a, ok := attempt(t, r, "darkpanel-db-pg1"); ok {
			t.Errorf("a busy plan recorded %+v", a)
		}
		gone, cancel := context.WithCancel(ctx)
		cancel()
		refusedAttempt(gone, env, in, context.Canceled)
		if a, ok := attempt(t, r, "darkpanel-db-pg1"); ok {
			t.Errorf("a plan whose caller went away recorded %+v", a)
		}
	})

	t.Run("by a person", func(t *testing.T) {
		r, _, _, env := updateRig(t)
		env.Principal.Actor = "user:u1"
		if _, err := (updateHandler{m: r.m}).Task(ctx, env, in); err != nil {
			t.Fatal(err)
		}
		if _, err := (updateHandler{m: r.m}).Plan(ctx, env, UpdateInput{Name: "ghost"}); err == nil {
			t.Fatal("plan of an unknown instance succeeded")
		}
		for _, p := range []string{"darkpanel-db-pg1", "darkpanel-db-ghost"} {
			if a, ok := attempt(t, r, p); ok {
				t.Errorf("an update by a person recorded %+v", a)
			}
		}
	})
}
