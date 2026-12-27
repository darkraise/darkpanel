package databases

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/modules/docker/compose"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

var (
	refStart        = core.ActionRef{Name: "databases.instance.start", Version: 1}
	refStop         = core.ActionRef{Name: "databases.instance.stop", Version: 1}
	refRestart      = core.ActionRef{Name: "databases.instance.restart", Version: 1}
	refRemove       = core.ActionRef{Name: "databases.instance.remove", Version: 1}
	refVolumeDelete = core.ActionRef{Name: "databases.volume.delete", Version: 1}
)

func (d *fakeDocker) StartContainer(_ context.Context, id string) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, "start "+id)
	c, ok := d.containers[id]
	if !ok {
		return false, errNoSuch
	}
	if c.State.Running {
		return false, nil
	}
	c.State = dockerapi.ContainerState{Status: "running", Running: true, Health: &dockerapi.ContainerHealth{Status: "healthy"}}
	if d.startState != nil {
		c.State = *d.startState
	}
	d.containers[id] = c
	return true, nil
}

func (d *fakeDocker) StopContainer(_ context.Context, id string, timeout time.Duration) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, "stop "+id+" "+timeout.String())
	c, ok := d.containers[id]
	if !ok {
		return false, errNoSuch
	}
	if !c.State.Running {
		return false, nil
	}
	c.State = dockerapi.ContainerState{Status: "exited"}
	d.containers[id] = c
	return true, nil
}

func (d *fakeDocker) RestartContainer(_ context.Context, id string, timeout time.Duration) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, "restart "+id+" "+timeout.String())
	c, ok := d.containers[id]
	if !ok {
		return errNoSuch
	}
	c.State = dockerapi.ContainerState{Status: "running", Running: true, Health: &dockerapi.ContainerHealth{Status: "healthy"}}
	d.containers[id] = c
	return nil
}

func (d *fakeDocker) RemoveContainer(_ context.Context, id string, opts dockerapi.RemoveContainerOptions) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, "rm "+id)
	c, ok := d.containers[id]
	switch {
	case !ok:
		return errNoSuch
	case c.State.Running && !opts.Force:
		return &dockerapi.APIError{StatusCode: 409, Message: "container is running"}
	}
	delete(d.containers, id)
	return nil
}

func (d *fakeDocker) ListVolumes(_ context.Context, f dockerapi.Filters) ([]dockerapi.Volume, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, "volumes "+strings.Join(f["label"], ",")+strings.Join(f["name"], ","))
	var out []dockerapi.Volume
	for name := range d.volumes {
		labels := d.volumeLabels[name]
		keep := true
		for _, l := range f["label"] {
			k, v, _ := strings.Cut(l, "=")
			keep = keep && labels[k] == v
		}
		for _, n := range f["name"] {
			keep = keep && strings.Contains(name, n)
		}
		if keep {
			out = append(out, dockerapi.Volume{Name: name, Labels: labels, CreatedAt: "2026-12-01T15:00:00+07:00"})
		}
	}
	slices.SortFunc(out, func(a, b dockerapi.Volume) int { return strings.Compare(b.Name, a.Name) })
	return out, nil
}

func (d *fakeDocker) RemoveVolume(_ context.Context, name string, force bool) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, "rmvol "+name)
	switch {
	case force:
		return errors.New("fakeDocker: a forced volume removal")
	case !d.volumes[name]:
		return errNoSuch
	case d.volumeBusy[name]:
		return &dockerapi.APIError{StatusCode: 409, Message: "volume is in use"}
	}
	delete(d.volumes, name)
	delete(d.volumeLabels, name)
	return nil
}

func (d *fakeDocker) called() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.calls)
}

func (d *fakeDocker) container(name string) dockerapi.ContainerJSON {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.containers[name]
}

func (d *fakeDocker) edit(f func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	f()
}

func (r *rig) planOf(ref core.ActionRef, in any) (core.PlanView, error) {
	r.t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		r.t.Fatal(err)
	}
	return r.engine.Plan(context.Background(), rigAdmin, ref, raw, core.PlanOptions{})
}

// do plans ref with in, applies the plan with phrase and returns the change
// once it left applying.
func (r *rig) do(ref core.ActionRef, in any, phrase string) (core.ChangeView, error) {
	r.t.Helper()
	pv, err := r.planOf(ref, in)
	if err != nil {
		return core.ChangeView{}, err
	}
	v, err := r.engine.Apply(context.Background(), rigAdmin, pv.PlanID, core.ApplyOptions{Confirmation: phrase})
	if err != nil {
		return core.ChangeView{}, err
	}
	return r.settled(v.ID, core.StateApplying), nil
}

func (r *rig) completed(ref core.ActionRef, in any, phrase string) core.ChangeView {
	r.t.Helper()
	v, err := r.do(ref, in, phrase)
	if err != nil {
		r.t.Fatalf("%s: %v", ref.Name, err)
	}
	if v.State != core.StateCompleted {
		r.t.Fatalf("%s ended %s: %+v", ref.Name, v.State, v.Error)
	}
	return v
}

func (r *rig) spec(ref core.ActionRef) core.ActionSpec {
	r.t.Helper()
	def, ok := r.reg.Action(ref)
	if !ok {
		r.t.Fatalf("%s is not registered", ref.Name)
	}
	return def.Spec
}

// wantKey fails unless ref computes the lock key want from in and the
// engine refuses its apply while another owner holds that key.
func (r *rig) wantKey(ref core.ActionRef, in any, phrase, want string) {
	r.t.Helper()
	ctx := context.Background()
	raw, _ := json.Marshal(in)
	s := r.spec(ref)
	if s.LockKeysFor == nil || !slices.Equal(s.LockKeyPrefixes, []string{"compose:"}) || len(s.LockKeys) != 0 {
		r.t.Fatalf("%s: lock keys %v, prefixes %v, computed %v", ref.Name, s.LockKeys, s.LockKeyPrefixes, s.LockKeysFor != nil)
	}
	if keys, err := s.LockKeysFor(raw); err != nil || !slices.Equal(keys, []string{want}) {
		r.t.Fatalf("%s: lock keys of %s = %v, %v, want %s", ref.Name, raw, keys, err, want)
	}
	pv, err := r.planOf(ref, in)
	if err != nil {
		r.t.Fatalf("%s: plan: %v", ref.Name, err)
	}
	const owner = "backup-run:nightly"
	if ok, err := lifecycle.HoldLockKey(ctx, r.db, want, owner); err != nil || !ok {
		r.t.Fatalf("hold %s: %v, %v", want, ok, err)
	}
	before := len(r.docker.called())
	_, err = r.engine.Apply(ctx, rigAdmin, pv.PlanID, core.ApplyOptions{Confirmation: phrase})
	if errcode.From(err).Code != errcode.LockHeld {
		r.t.Errorf("%s while %s is held: %v, want %s", ref.Name, want, err, errcode.LockHeld)
	}
	if got := r.docker.called(); len(got) != before {
		r.t.Errorf("%s changed the daemon while %s was held: %v", ref.Name, want, got[before:])
	}
	if err := lifecycle.ReleaseLockOwner(ctx, r.db, owner); err != nil {
		r.t.Fatal(err)
	}
}

func TestStartStopRestart(t *testing.T) {
	r := newRig(t)
	const container = "darkpanel-db-pg1"
	name := NameInput{Name: "pg1"}
	for _, ref := range []core.ActionRef{refStart, refStop, refRestart} {
		s := r.spec(ref)
		if s.Class != core.ClassCompensable || s.Side != core.SideAgent || s.MinScope != core.ScopeOperate ||
			s.ApplyTimeout != 2*time.Minute || !s.LongRunning || s.Task || s.StepUp || s.TypedConfirmation {
			t.Errorf("%s declares %+v", ref.Name, s)
		}
	}
	start, stop, restart := r.spec(refStart), r.spec(refStop), r.spec(refRestart)
	if start.CompensatedBy != refStop.Name || stop.CompensatedBy != refStart.Name || start.ForwardOnly || stop.ForwardOnly {
		t.Errorf("start is undone by %q and stop by %q, want each other", start.CompensatedBy, stop.CompensatedBy)
	}
	if !restart.ForwardOnly || !restart.Converges || restart.CompensatedBy != "" {
		t.Errorf("restart declares %+v, want forward only and converging", restart)
	}

	if _, err := r.planOf(refStop, name); errcode.From(err).Code != errcode.NotFound {
		t.Errorf("stop of an unknown instance: %v, want %s", err, errcode.NotFound)
	}
	if _, err := r.planOf(refStop, NameInput{Name: "../x"}); errcode.From(err).Code != errcode.InvalidInput {
		t.Errorf("stop of a bad name: %v, want %s", err, errcode.InvalidInput)
	}
	if done := r.create(pg1); done.State != core.StateCompleted {
		t.Fatalf("create ended %s: %+v", done.State, done.Error)
	}
	_, err := r.planOf(refStart, name)
	wantRefusal(t, err, errcode.InvalidInput, "/name")
	r.wantKey(refStop, name, "", "compose:"+container)

	stopped := r.completed(refStop, name, "")
	if stopped.CompensatedBy != refStart.Name {
		t.Errorf("the stop change is compensated by %q", stopped.CompensatedBy)
	}
	if got := r.docker.called(); !slices.Equal(got, []string{"stop " + container + " 30s"}) {
		t.Errorf("daemon calls = %q", got)
	}
	var out RunState
	if err := json.Unmarshal(stopped.Output, &out); err != nil || out != (RunState{Name: "pg1", State: "exited"}) {
		t.Errorf("stop output = %s (%v)", stopped.Output, err)
	}
	_, err = r.planOf(refStop, name)
	wantRefusal(t, err, errcode.InvalidInput, "/name")

	pv, err := r.planOf(refStart, name)
	if err != nil {
		t.Fatal(err)
	}
	if want := []core.DiffLine{{Op: " ", Text: "container " + container}, {Op: "-", Text: "state: stopped"}, {Op: "+", Text: "state: running"}}; !slices.Equal(pv.Diff, want) {
		t.Errorf("start diff = %+v", pv.Diff)
	}
	r.docker.edit(func() { r.docker.starting = 3 })
	started := r.completed(refStart, name, "")
	if started.CompensatedBy != refStop.Name {
		t.Errorf("the start change is compensated by %q", started.CompensatedBy)
	}
	if err := json.Unmarshal(started.Output, &out); err != nil || out != (RunState{Name: "pg1", State: "running", Health: "healthy"}) {
		t.Errorf("start output = %s (%v), want the instance healthy after it waited", started.Output, err)
	}

	r.completed(refRestart, name, "")
	r.completed(refStop, name, "")
	restarted := r.completed(refRestart, name, "")
	if err := json.Unmarshal(restarted.Output, &out); err != nil || out.State != "running" {
		t.Errorf("restart of a stopped instance left it %s (%v)", restarted.Output, err)
	}
	want := []string{"stop " + container + " 30s", "start " + container, "restart " + container + " 30s",
		"stop " + container + " 30s", "restart " + container + " 30s"}
	if got := r.docker.called(); !slices.Equal(got, want) {
		t.Errorf("daemon calls = %q, want %q", got, want)
	}
	if got := r.run.vectors(); len(got) != 1 {
		t.Errorf("the run actions ran commands beyond create's up: %q", got)
	}
}

// TestStartFailures covers a start that does not leave the instance
// running, each of which fails the change and says why.
func TestStartFailures(t *testing.T) {
	const container = "darkpanel-db-pg1"
	name := NameInput{Name: "pg1"}
	stoppedRig := func(t *testing.T) *rig {
		r := newRig(t)
		if done := r.create(pg1); done.State != core.StateCompleted {
			t.Fatalf("create ended %s: %+v", done.State, done.Error)
		}
		r.completed(refStop, name, "")
		return r
	}
	for _, tt := range []struct {
		name  string
		state dockerapi.ContainerState
		want  string
	}{
		{"exits", dockerapi.ContainerState{Status: "exited", ExitCode: 1}, "stopped with exit status 1"},
		{"unhealthy", dockerapi.ContainerState{Status: "running", Running: true, Health: &dockerapi.ContainerHealth{Status: "unhealthy"}}, "is unhealthy"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := stoppedRig(t)
			r.docker.edit(func() { r.docker.startState = &tt.state })
			v, err := r.do(refStart, name, "")
			if err != nil {
				t.Fatal(err)
			}
			if v.State != core.StateFailed || v.Error == nil || v.Error.Code != string(errcode.Unavailable) ||
				!strings.Contains(v.Error.Message, tt.want) || !strings.Contains(v.Error.Message, "docker logs "+container) {
				t.Errorf("start ended %s with %+v, want failed naming %q and the log command", v.State, v.Error, tt.want)
			}
		})
	}
	t.Run("still starting", func(t *testing.T) {
		r := stoppedRig(t)
		r.m.d.startWait = 20 * time.Millisecond
		r.open()
		r.docker.edit(func() { r.docker.starting = -1 })
		v := r.completed(refStart, name, "")
		var out RunState
		if err := json.Unmarshal(v.Output, &out); err != nil || out != (RunState{Name: "pg1", State: "running", Health: "starting"}) {
			t.Errorf("output = %s (%v), want the instance reported as still starting", v.Output, err)
		}
	})
	t.Run("container gone", func(t *testing.T) {
		r := stoppedRig(t)
		r.docker.down(container)
		_, err := r.planOf(refStop, name)
		wantRefusal(t, err, errcode.InvalidInput, "/name")
		pv, err := r.planOf(refStart, name)
		if err != nil || !hasLine(pv.Diff, "+", "container "+container, "made again") {
			t.Fatalf("plan of a start without the container: %v, %+v", err, pv.Diff)
		}
		r.completed(refStart, name, "")
		dir := filepath.Join(r.treeDir, "pg1")
		vectors := r.run.vectors()
		if want := "/usr/bin/docker compose --project-directory " + dir + " -p darkpanel-db-pg1 -f " + filepath.Join(dir, "compose.yaml") +
			" up -d --no-build"; vectors[len(vectors)-1] != want {
			t.Errorf("last command = %q, want %q", vectors[len(vectors)-1], want)
		}
		if !r.docker.container(container).State.Running || len(r.docker.called()) != 1 {
			t.Errorf("the container was not made again by Compose alone: %q", r.docker.called())
		}
	})
	t.Run("container and compose file gone", func(t *testing.T) {
		r := stoppedRig(t)
		r.docker.down(container)
		if err := os.Remove(filepath.Join(r.treeDir, "pg1", "compose.yaml")); err != nil {
			t.Fatal(err)
		}
		for _, ref := range []core.ActionRef{refStart, refRestart} {
			_, err := r.planOf(ref, name)
			if e := errcode.From(err); e.Code != errcode.NotFound || !strings.Contains(e.Detail, container) {
				t.Errorf("%s with nothing to start: %v, want %s naming the container", ref.Name, err, errcode.NotFound)
			}
		}
	})
	t.Run("docker down", func(t *testing.T) {
		r := stoppedRig(t)
		r.docker.edit(func() { r.docker.versionErr = errors.New("dial unix: no such file") })
		if _, err := r.planOf(refStart, name); errcode.From(err).Code != errcode.ModuleUnavailable {
			t.Errorf("start without Docker: %v, want %s", err, errcode.ModuleUnavailable)
		}
	})
}

func (r *rig) dumpRows() int {
	r.t.Helper()
	var n int
	if err := r.db.Read().QueryRow("SELECT count(*) FROM databases_dumps").Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

func hasLine(diff []core.DiffLine, op string, parts ...string) bool {
	return slices.ContainsFunc(diff, func(l core.DiffLine) bool {
		for _, p := range parts {
			if !strings.Contains(l.Text, p) {
				return false
			}
		}
		return l.Op == op
	})
}

func TestRemoveKeepsVolume(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	s := r.spec(refRemove)
	if s.Class != core.ClassIrreversible || s.Side != core.SideAgent || s.MinScope != core.ScopeAdmin ||
		s.ApplyTimeout != 10*time.Minute || !s.LongRunning || s.Task || s.StepUp {
		t.Errorf("remove declares %+v", s)
	}
	pg2 := pg1
	pg2.Name = "pg2"
	for _, in := range []CreateInput{pg1, pg2} {
		if done := r.create(in); done.State != core.StateCompleted {
			t.Fatalf("create ended %s: %+v", done.State, done.Error)
		}
	}
	if _, err := r.planOf(refRemove, RemoveInput{Name: "nope"}); errcode.From(err).Code != errcode.NotFound {
		t.Errorf("remove of an unknown instance: %v, want %s", err, errcode.NotFound)
	}
	keep := RemoveInput{Name: "pg1"}
	r.wantKey(refRemove, keep, "pg1", "compose:darkpanel-db-pg1")

	pv, err := r.planOf(refRemove, keep)
	if err != nil {
		t.Fatal(err)
	}
	if pv.Confirmation != "pg1" || !hasLine(pv.Diff, "-", "container darkpanel-db-pg1") ||
		!hasLine(pv.Diff, " ", "volume darkpanel-db-pg1-data is kept") || hasLine(pv.Diff, "-", "volume") || hasLine(pv.Diff, " ", "dump") {
		t.Errorf("plan to keep the volume: phrase %q, diff %+v", pv.Confirmation, pv.Diff)
	}
	if _, err := r.engine.Apply(ctx, rigAdmin, pv.PlanID, core.ApplyOptions{Confirmation: "pg2"}); errcode.From(err).Code != errcode.PlanConfirmationNeeded {
		t.Errorf("apply with another phrase: %v, want %s", err, errcode.PlanConfirmationNeeded)
	}
	if !r.docker.has("container", "darkpanel-db-pg1") || len(r.instances()) != 2 {
		t.Fatal("a remove without its phrase changed the instance")
	}

	done := r.completed(refRemove, keep, "pg1")
	var out Removed
	if err := json.Unmarshal(done.Output, &out); err != nil || out != (Removed{Name: "pg1", KeptVolume: "darkpanel-db-pg1-data"}) {
		t.Errorf("output = %s (%v)", done.Output, err)
	}
	dir := filepath.Join(r.treeDir, "pg1")
	vectors := r.run.vectors()
	if want := "/usr/bin/docker compose --project-directory " + dir + " -p darkpanel-db-pg1 -f " + filepath.Join(dir, "compose.yaml") + " down"; vectors[len(vectors)-1] != want {
		t.Errorf("last command = %q, want %q", vectors[len(vectors)-1], want)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the instance's files are still there: %v", err)
	}
	if list := r.instances(); len(list) != 1 || list[0].Name != "pg2" || r.docker.has("container", "darkpanel-db-pg1") {
		t.Errorf("after the removal: records %v", list)
	}
	if !r.docker.has("volume", "darkpanel-db-pg1-data") || len(r.docker.called()) != 0 {
		t.Errorf("a removal that keeps the volume asked the daemon %q", r.docker.called())
	}
	if _, err := r.plan(pg1); errcode.From(err).Code != errcode.DatabasesVolumeExists {
		t.Errorf("create over the kept volume: %v, want %s", err, errcode.DatabasesVolumeExists)
	}

	with := RemoveInput{Name: "pg2", DeleteVolume: true}
	pv, err = r.planOf(refRemove, with)
	if err != nil {
		t.Fatal(err)
	}
	if pv.Confirmation != "pg2" || !hasLine(pv.Diff, "-", "volume darkpanel-db-pg2-data") || !hasLine(pv.Diff, core.DiffWarning, "last successful dump: never backed up") {
		t.Errorf("plan to delete the volume: phrase %q, diff %+v", pv.Confirmation, pv.Diff)
	}
	if !hasLine(pv.Diff, " ", "backup plan nightly dumps this instance") || !hasLine(pv.Diff, " ", "backup plan weekly dumps this instance") {
		t.Errorf("the plan does not name the backup plans of the instance: %+v", pv.Diff)
	}
	if err := r.db.Write(ctx, func(tx *sql.Tx) error { return RecordDump(ctx, tx, "pg2", rigT0.Add(-time.Hour)) }); err != nil {
		t.Fatal(err)
	}
	pv, err = r.planOf(refRemove, with)
	if err != nil || !hasLine(pv.Diff, " ", "last successful dump: 2026-12-07 11:00 UTC", "can be restored on the Backups tab") {
		t.Errorf("plan after a dump: %v, diff %+v", err, pv.Diff)
	}

	// A volume the daemon will not remove fails the change and keeps the
	// record, so the superuser password of the data that is left stays known.
	r.docker.edit(func() { r.docker.volumeBusy["darkpanel-db-pg2-data"] = true })
	failed, err := r.do(refRemove, with, "pg2")
	if err != nil {
		t.Fatal(err)
	}
	if failed.State != core.StateFailed || failed.Error == nil || failed.Error.Code != string(errcode.DockerInUse) ||
		!strings.Contains(failed.Error.Message, "darkpanel-db-pg2-data") {
		t.Errorf("remove with a busy volume ended %s: %+v", failed.State, failed.Error)
	}
	if len(r.instances()) != 1 || r.dumpRows() != 1 || !r.docker.has("volume", "darkpanel-db-pg2-data") {
		t.Error("a removal whose volume stayed forgot the instance")
	}
	r.docker.edit(func() { delete(r.docker.volumeBusy, "darkpanel-db-pg2-data") })

	done = r.completed(refRemove, with, "pg2")
	var gone Removed
	if err := json.Unmarshal(done.Output, &gone); err != nil || gone != (Removed{Name: "pg2", VolumeDeleted: true}) {
		t.Errorf("output = %s (%v)", done.Output, err)
	}
	calls := r.docker.called()
	if n := len(calls); n < 2 || calls[n-2] != "volumes com.docker.compose.project=darkpanel-db-pg2" || calls[n-1] != "rmvol darkpanel-db-pg2-data" {
		t.Errorf("daemon calls = %q, want the volumes of the project label listed and removed", calls)
	}
	if r.docker.has("volume", "darkpanel-db-pg2-data") || !r.docker.has("volume", "darkpanel-db-pg1-data") {
		t.Error("the removal did not delete exactly its own volume")
	}
	if len(r.instances()) != 0 || r.dumpRows() != 0 {
		t.Errorf("records left: %v, %d dump rows", r.instances(), r.dumpRows())
	}
}

// TestRemoveOddStates covers an instance whose files or objects are not as
// create left them.
func TestRemoveOddStates(t *testing.T) {
	const container = "darkpanel-db-pg1"
	newInstance := func(t *testing.T) *rig {
		r := newRig(t)
		if done := r.create(pg1); done.State != core.StateCompleted {
			t.Fatalf("create ended %s: %+v", done.State, done.Error)
		}
		return r
	}
	t.Run("compose file gone", func(t *testing.T) {
		r := newInstance(t)
		if err := os.Remove(filepath.Join(r.treeDir, "pg1", "compose.yaml")); err != nil {
			t.Fatal(err)
		}
		r.completed(refRemove, RemoveInput{Name: "pg1"}, "pg1")
		if got := r.docker.called(); !slices.Equal(got, []string{"stop " + container + " 30s", "rm " + container}) {
			t.Errorf("daemon calls = %q, want the labelled container stopped and removed", got)
		}
		if len(r.run.vectors()) != 1 || len(r.instances()) != 0 || r.docker.has("container", container) {
			t.Errorf("commands %q, records %v", r.run.vectors(), r.instances())
		}
	})
	t.Run("compose file gone and a foreign container", func(t *testing.T) {
		r := newInstance(t)
		if err := os.Remove(filepath.Join(r.treeDir, "pg1", "compose.yaml")); err != nil {
			t.Fatal(err)
		}
		r.docker.edit(func() {
			c := r.docker.containers[container]
			c.Config.Labels = nil
			r.docker.containers[container] = c
		})
		v, err := r.do(refRemove, RemoveInput{Name: "pg1"}, "pg1")
		if err != nil {
			t.Fatal(err)
		}
		if v.State != core.StateFailed || v.Error == nil || !strings.Contains(v.Error.Message, container) {
			t.Errorf("remove ended %s: %+v", v.State, v.Error)
		}
		if len(r.docker.called()) != 0 || len(r.instances()) != 1 || !r.docker.has("container", container) {
			t.Errorf("a container that is not the instance's was touched: %q", r.docker.called())
		}
	})
	t.Run("down fails", func(t *testing.T) {
		r := newInstance(t)
		r.run.fail["down"] = 1
		v, err := r.do(refRemove, RemoveInput{Name: "pg1", DeleteVolume: true}, "pg1")
		if err != nil {
			t.Fatal(err)
		}
		if v.State != core.StateFailed || v.Error == nil || v.Error.Code != string(errcode.DockerComposeUnavailable) {
			t.Errorf("remove ended %s: %+v", v.State, v.Error)
		}
		if len(r.docker.called()) != 0 || len(r.instances()) != 1 || !r.docker.has("volume", container+"-data") {
			t.Errorf("a removal whose down failed went on: %q", r.docker.called())
		}
	})
	t.Run("volume without the project label", func(t *testing.T) {
		r := newInstance(t)
		r.docker.edit(func() { delete(r.docker.volumeLabels, container+"-data") })
		v, err := r.do(refRemove, RemoveInput{Name: "pg1", DeleteVolume: true}, "pg1")
		if err != nil {
			t.Fatal(err)
		}
		if v.State != core.StateFailed || v.Error == nil || !strings.Contains(v.Error.Message, container+"-data") ||
			!strings.Contains(v.Error.Message, "databases.volume.delete") {
			t.Errorf("remove ended %s: %+v", v.State, v.Error)
		}
		if !r.docker.has("volume", container+"-data") || len(r.instances()) != 1 {
			t.Error("a volume without the label was deleted, or its instance forgotten")
		}
	})
}

func TestVolumeDelete(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	const volume = "darkpanel-db-pg1-data"
	s := r.spec(refVolumeDelete)
	if s.Class != core.ClassIrreversible || s.Side != core.SideAgent || s.MinScope != core.ScopeAdmin ||
		s.ApplyTimeout != 2*time.Minute || !s.LongRunning || s.Task || s.StepUp {
		t.Errorf("volume.delete declares %+v", s)
	}
	for _, bad := range []string{`{"volume":"pg1"}`, `{"volume":"darkpanel-db--data"}`, `{"volume":"darkpanel-db-../x-data"}`, `{"volume":"darkpanel-db-pg1"}`, `{}`} {
		if keys, err := s.LockKeysFor(json.RawMessage(bad)); errcode.From(err).Code != errcode.InvalidInput {
			t.Errorf("lock keys of %s = %v, %v, want a refusal", bad, keys, err)
		}
	}
	// An instance named a-data has the volume darkpanel-db-a-data-data.
	if keys, err := s.LockKeysFor(json.RawMessage(`{"volume":"darkpanel-db-a-data-data"}`)); err != nil || !slices.Equal(keys, []string{"compose:darkpanel-db-a-data"}) {
		t.Errorf("lock keys = %v, %v", keys, err)
	}
	in := VolumeInput{Volume: volume}
	if _, err := r.planOf(refVolumeDelete, in); errcode.From(err).Code != errcode.NotFound {
		t.Errorf("delete of a missing volume: %v, want %s", err, errcode.NotFound)
	}
	if done := r.create(pg1); done.State != core.StateCompleted {
		t.Fatalf("create ended %s: %+v", done.State, done.Error)
	}
	_, err := r.planOf(refVolumeDelete, in)
	wantRefusal(t, err, errcode.InvalidInput, "/volume")
	if e := errcode.From(err); !strings.Contains(e.Detail, "instance pg1") {
		t.Errorf("the refusal does not name the instance: %v", err)
	}
	r.completed(refRemove, RemoveInput{Name: "pg1"}, "pg1")
	r.wantKey(refVolumeDelete, in, volume, "compose:darkpanel-db-pg1")

	pv, err := r.planOf(refVolumeDelete, in)
	if err != nil {
		t.Fatal(err)
	}
	if pv.Confirmation != volume || !hasLine(pv.Diff, "-", "volume "+volume) || !hasLine(pv.Diff, " ", "cannot be undone") {
		t.Errorf("plan: phrase %q, diff %+v", pv.Confirmation, pv.Diff)
	}
	if _, err := r.engine.Apply(ctx, rigAdmin, pv.PlanID, core.ApplyOptions{Confirmation: "pg1"}); errcode.From(err).Code != errcode.PlanConfirmationNeeded {
		t.Errorf("apply with another phrase: %v, want %s", err, errcode.PlanConfirmationNeeded)
	}
	r.docker.edit(func() { r.docker.volumeBusy[volume] = true })
	busy, err := r.do(refVolumeDelete, in, volume)
	if err != nil {
		t.Fatal(err)
	}
	if busy.State != core.StateFailed || busy.Error == nil || busy.Error.Code != string(errcode.DockerInUse) || !r.docker.has("volume", volume) {
		t.Errorf("delete of a volume in use ended %s: %+v", busy.State, busy.Error)
	}
	r.docker.edit(func() { delete(r.docker.volumeBusy, volume) })

	done := r.completed(refVolumeDelete, in, volume)
	var out VolumeDeleted
	if err := json.Unmarshal(done.Output, &out); err != nil || out.Volume != volume {
		t.Errorf("output = %s (%v)", done.Output, err)
	}
	if calls := r.docker.called(); r.docker.has("volume", volume) || calls[len(calls)-1] != "rmvol "+volume {
		t.Errorf("the volume is still there, or was not removed through the daemon: %q", calls)
	}
	if _, err := r.plan(pg1); err != nil {
		t.Errorf("create after the kept volume was deleted: %v", err)
	}
}

// A plan whose apply would run Compose is refused where Compose must not run,
// and one that goes through Docker alone is not.
func TestPlansWhereComposeCannotRun(t *testing.T) {
	r := newRig(t)
	if v := r.create(pg1); v.State != core.StateCompleted {
		t.Fatalf("create = %+v", v)
	}
	r.foreignCompose = true
	refused := func(ref core.ActionRef, in any) {
		t.Helper()
		_, err := r.planOf(ref, in)
		wantRefusal(t, err, errcode.DockerComposeUnavailable, "")
		if err == nil || !strings.Contains(err.Error(), "Run on the host: ") {
			t.Errorf("%s = %v, want the command that puts it right", ref.Name, err)
		}
	}
	other := pg1
	other.Name = "pg2"
	refused(refCreate, other)
	refused(refUpdate, UpdateInput{Name: "pg1"})
	refused(refRemove, RemoveInput{Name: "pg1"})
	if _, err := r.planOf(refRestart, NameInput{Name: "pg1"}); err != nil {
		t.Errorf("a restart of the container: %v", err)
	}
	r.docker.down("darkpanel-db-pg1")
	refused(refStart, NameInput{Name: "pg1"})
	if _, err := r.planOf(refRemove, RemoveInput{Name: "pg1"}); err != nil {
		t.Errorf("a removal without a container: %v", err)
	}
	if err := os.Remove(filepath.Join(r.treeDir, "pg1", composeFileName)); err != nil {
		t.Fatal(err)
	}
	if _, err := r.planOf(refRemove, RemoveInput{Name: "pg1"}); err != nil {
		t.Errorf("a removal without a Compose file: %v", err)
	}
	r.completed(refRemove, RemoveInput{Name: "pg1"}, "pg1")
}

// TestDockerFailureKeepsItsWordsForAdmins: what Docker answers can quote a
// container's command, and only its refusals have a text for everybody.
func TestDockerFailureKeepsItsWordsForAdmins(t *testing.T) {
	const words = `exec: "/app --password hunter2": executable file not found`
	for _, tt := range []struct {
		err   error
		code  errcode.Code
		shown bool
	}{
		{&dockerapi.APIError{StatusCode: 409, Message: words}, errcode.DockerInUse, false},
		{&dockerapi.APIError{StatusCode: 500, Message: words}, errcode.DockerFailed, true},
		{errors.New("dial unix /run/docker.sock: connection refused"), errcode.Unavailable, false},
	} {
		e := errcode.From(dockerFailure("start", "container", "c1", tt.err))
		if e.Code != tt.code || strings.Contains(e.Detail, words) != tt.shown || tt.shown && !e.Code.AdminDetail() {
			t.Errorf("%v gives %s, %q", tt.err, e.Code, e.Detail)
		}
	}
}

// A container on the instances' network may be the application that a stop, a
// removal or a drop breaks, so those plans name it.
func TestPlansNameWhatIsOnTheNetwork(t *testing.T) {
	r := newRig(t)
	r.create(CreateInput{Name: "pg1", Engine: EnginePostgres, Major: "17", Database: "app", Owner: "app"})
	r.answer(facts{Database: 1})
	const line = "running containers on network darkpanel-data, which may use this instance: "
	plans := map[core.ActionRef]any{refStop: NameInput{Name: "pg1"}, refRemove: RemoveInput{Name: "pg1"}, refDatabaseDrop: DatabaseInput{Name: "pg1", Database: "reports"}}
	on := func(names ...string) {
		r.docker.edit(func() {
			n := r.docker.networks[compose.DataNetwork]
			n.Containers = map[string]dockerapi.NetworkContainer{}
			for _, name := range names {
				n.Containers["id-"+name] = dockerapi.NetworkContainer{Name: name}
			}
			r.docker.networks[compose.DataNetwork] = n
		})
	}
	for ref, in := range plans {
		on("darkpanel-db-pg1", "darkpanel-db-pg2")
		if pv, err := r.planOf(ref, in); err != nil || hasLine(pv.Diff, " ", line) {
			t.Errorf("%s with nothing but instances on the network: %+v, %v", ref.Name, pv.Diff, err)
		}
		on("shop-web", "darkpanel-db-pg1", "shop-api")
		if pv, err := r.planOf(ref, in); err != nil || !hasLine(pv.Diff, " ", line+"shop-api, shop-web") {
			t.Errorf("%s does not name the containers on the network: %+v, %v", ref.Name, pv.Diff, err)
		}
	}
}
