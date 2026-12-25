package backups

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine"
	"github.com/darkraise/darkpanel/internal/platform"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// How long a run waits for a Compose project's lock key, and how often it
// asks again.
const (
	lockRetryFor   = 10 * time.Minute
	lockRetryEvery = 5 * time.Second
)

// stopTimeout is how long a container has to stop before Docker kills it.
const stopTimeout = 60 * time.Second

// Tests shorten these.
var (
	// stopLimit bounds the wait for a container to go down. Docker gives up
	// on one that outlasts the kill after some 15 s more; the rest is for a
	// daemon that is slow to answer.
	stopLimit = 5 * time.Minute
	// agentStopWait is what the agent waits of that each time it looks, since
	// its own start and the answers of backups.run.list wait with it.
	agentStopWait = 5 * time.Second
	// putBackTimeout bounds starting containers again, which happens even
	// after the run's own context ended.
	putBackTimeout = 5 * time.Minute
	// lookLimit bounds a look at the host's containers, and planLookLimit
	// those of a backup plan's own plan. Docker does not answer for a
	// container it has lost hold of, and those that are down wait meanwhile.
	lookLimit     = time.Minute
	planLookLimit = 10 * time.Second
)

// releaseTimeout bounds freeing a run's lock rows, which happens then too.
const releaseTimeout = 30 * time.Second

const composeProjectLabel = "com.docker.compose.project"

// stopState is a stop-state file: the unit whose process wrote it, the volume
// it reads or restores and the containers it stopped for that, which must be
// started again once that unit is gone. Volume is "" once it is done with it
// and only containers that would not start are left. Stopping is the one of
// them that Docker is taking down, "" for none, and Started when Docker says
// that one was started: with another time there it has been started since. No
// clock is read for it, since that of a host that lost its power may be behind.
type stopState struct {
	Unit       string   `json:"unit"`
	Volume     string   `json:"volume,omitempty"`
	Containers []string `json:"containers"`
	Stopping   string   `json:"stopping,omitempty"`
	Started    string   `json:"started,omitempty"`
}

// The stop-state files a run and a restore write.
var (
	runStopFile     = lazyregexp.New(`^([a-z0-9][a-z0-9-]{0,39})\.stopped$`)
	restoreStopFile = lazyregexp.New(`^restore-([0-9A-Za-z-]{1,64})\.restore-stopped$`)
)

// Seams for tests.
var (
	openStateTree = func() (core.TreeFiles, error) {
		return platform.NewFiles(platform.FilesConfig{
			Owned: map[string][]core.OwnedPath{ID: {{Path: StateDir, Kind: core.OwnedTree}}},
		}).Tree(StateDir)
	}
	newDocker        = func() *dockerapi.Client { return dockerapi.New(dockerapi.DefaultSocket) }
	reconcileStopped = Reconcile
)

// runOwner is the owner of the lock rows a run of plan slug holds.
func runOwner(slug string) string { return "backup-run:" + slug }

// volumes takes one snapshot of each volume with the stop setting, its
// running containers stopped while it is read.
func (r *runner) volumes(ctx context.Context) {
	for _, v := range r.plan.Sources.Volumes {
		if !v.StopContainers {
			continue
		}
		r.locked = false
		snap := r.stoppedVolume(ctx, v.Name)
		if r.locked {
			// Another host took the repository once the containers were down. They
			// run again while this waits for it.
			snap = r.stoppedVolume(ctx, v.Name)
		}
		// Now that the containers run again: this can wait for another host too.
		r.markLacking(ctx, &snap)
		r.snaps = append(r.snaps, snap)
	}
}

// stoppedVolume waits until the repository is free, holds the lock keys of what
// uses volume name (projectKeys), lists the containers that have to go down in
// the plan's stop-state file before stopping any, stops them, takes the
// snapshot, then starts them again, clears the file and releases the rows (spec
// 2.4 step 4).
func (r *runner) stoppedVolume(ctx context.Context, name string) SnapshotRun {
	source := "volume " + name
	failed := func(err error) SnapshotRun {
		code, cause := failureIn(ctx, err, r.secrets())
		return SnapshotRun{Kind: "volume", Source: source, State: RunFailed, ErrorCode: code, Cause: cause}
	}
	from, err := r.volumePlace(ctx, name)
	if err != nil {
		return failed(err)
	}
	tree, err := openStateTree()
	if err != nil {
		return failed(err)
	}
	owner := runOwner(r.plan.Slug)
	file := r.plan.Slug + ".stopped"
	// The plan's file still lists containers an earlier volume or run could
	// not start: put them back first, and while that fails stop nothing
	// more, so the file and the rows that guard them are never overwritten
	// or released.
	if left, ok, err := readStopState(tree, file); err != nil {
		return failed(err)
	} else if ok {
		if _, err := putBackNow(ctx, r.d, tree, file, left); err != nil {
			return failed(fmt.Errorf("containers stopped earlier for plan %s did not start again, so volume %s was not read: %w", r.plan.Slug, name, err))
		}
	}
	if err := awaitRepository(ctx, r.rc); err != nil {
		return failed(err)
	}
	use, err := r.holdProjects(ctx, name, owner)
	if err != nil {
		r.release(ctx, owner)
		return failed(err)
	}
	st := stopState{Unit: serviceName(r.plan.Slug), Volume: name, Containers: ids(use.stop)}
	if err := writeStopState(tree, file, st); err != nil {
		r.release(ctx, owner)
		return failed(err)
	}
	var snap SnapshotRun
	for _, c := range use.down() {
		err := ctx.Err()
		if err == nil {
			err = stopListed(ctx, r.d.Docker, tree, file, &st, c.ID)
		}
		if err != nil {
			snap = failed(fmt.Errorf("stop container %s: %w", c.name(), err))
			break
		}
	}
	quiet := watch{docker: r.d.Docker, volume: name}
	if snap.State == "" {
		if err := quiet.look(ctx, "volume "+name+" was not read"); err != nil {
			snap = failed(err)
		} else {
			snap = r.snapshot(ctx, "volume", ",volume:"+name, source, []place{from}, lockWaitDown)
		}
	}
	// also records what else went wrong, in words that begin with what; the
	// snapshot's own failure stays first.
	also := func(what string, err error) {
		code, cause := failure(err, r.secrets())
		slog.Warn("backups: a volume's snapshot", "plan", r.plan.Slug, "volume", name, "code", code, "cause", cause)
		if snap.State == RunSucceeded {
			snap.State, snap.ErrorCode = RunPartial, code
			snap.Cause = clip(what + cause)
		} else {
			snap.Cause = clip(snap.Cause + "; " + what + engine.Beside(errcode.Code(snap.ErrorCode), errcode.Code(code), cause))
		}
	}
	if snap.ID != "" {
		if err := quiet.look(ctx, "the files of volume "+name+" may not fit together"); err != nil {
			also("", err)
			snap.Incomplete = true
		}
	}
	gone, err := putBackNow(ctx, r.d, tree, file, st)
	if err != nil {
		// The file and the rows stay for finish and the agent, which try again.
		also("the containers of volume "+name+" did not start again, and Darkpanel keeps trying: ", err)
		return snap
	}
	if len(gone) > 0 {
		also("the containers of volume "+name+" did not start again: ", errcode.New(errcode.NotFound, use.missing(gone)))
	}
	r.release(ctx, owner)
	return snap
}

// release frees the rows of owner, also when ctx has ended. One left behind
// is released by finish, the unit's ExecStopPost, or by the agent's
// reconcile, so a failure here is logged and the run goes on.
func (r *runner) release(ctx context.Context, owner string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
	defer cancel()
	if err := returnKeys(ctx, r.d, owner); err != nil {
		slog.Warn("backups: release the run's lock rows", "owner", owner, "error", err)
	}
}

// holdProjects takes the lock keys of what uses volume name (projectKeys) as
// lock rows of owner, and returns its use, read once the rows are held. A key
// another owner holds is asked for again every 5 s; after 10 minutes the volume
// fails with backups.busy. No row is held while it waits. One with a container
// that cannot go down fails at once.
func (r *runner) holdProjects(ctx context.Context, name, owner string) (volumeUse, error) {
	deadline := r.d.Clock.Now().Add(lockRetryFor)
	var held []string
	for {
		use, err := usersOf(ctx, r.d.Docker, name)
		if err != nil {
			return use, err
		}
		if use.cannot != "" {
			return use, errcode.New(errcode.DockerInUse, "volume "+name+" was not read: "+use.cannot)
		}
		if isSubset(use.keys, held) {
			return use, nil
		}
		busy, err := holdKeys(ctx, r.d, use.keys, owner)
		if err != nil {
			return use, err
		}
		if busy == "" {
			// Look again: a container of another project may have
			// started mounting the volume meanwhile.
			held = use.keys
			continue
		}
		if err := returnKeys(ctx, r.d, owner); err != nil {
			return use, err
		}
		held = nil
		if !r.d.Clock.Now().Before(deadline) {
			return use, errcode.New(errcode.BackupsBusy, fmt.Sprintf("%s was held by a change for 10 minutes, so volume %s was not read", busy, name))
		}
		if err := sleep(ctx, r.d.Clock, lockRetryEvery); err != nil {
			return use, err
		}
	}
}

// borrowKey takes key as a lock row of owner, a run. A restore in place has
// its keys from its apply on, and then waits for the host's backup lock,
// which the run has: it has changed nothing yet, so the run borrows the key,
// and returnKeys gives it back.
func borrowKey(ctx context.Context, d RunDeps, key, owner string) (bool, error) {
	return lifecycle.BorrowLockKey(ctx, d.DB, key, owner, restoreInplaceName)
}

// returnKeys frees the lock rows of owner, a run.
func returnKeys(ctx context.Context, d RunDeps, owner string) error {
	return lifecycle.ReturnLockKeys(ctx, d.DB, owner, restoreInplaceName)
}

// holdKeys takes each key for owner and returns the first one another owner
// holds, "" when owner holds them all.
func holdKeys(ctx context.Context, d RunDeps, keys []string, owner string) (string, error) {
	for _, k := range keys {
		ok, err := borrowKey(ctx, d, k, owner)
		if err != nil {
			return "", err
		}
		if !ok {
			return k, nil
		}
	}
	return "", nil
}

func isSubset(keys, of []string) bool {
	for _, k := range keys {
		if !slices.Contains(of, k) {
			return false
		}
	}
	return true
}

// sleep waits d on clock, or until ctx ends.
func sleep(ctx context.Context, clock core.Clock, d time.Duration) error {
	ch := make(chan struct{})
	t := clock.AfterFunc(d, func() { close(ch) })
	select {
	case <-ctx.Done():
		t.Stop()
		return ctx.Err()
	case <-ch:
		return nil
	}
}

func writeStopState(tree core.TreeFiles, name string, st stopState) error {
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	// WriteFile syncs the file and its directory before it returns.
	if err := tree.WriteFile(name, b, 0o600); err != nil {
		return fmt.Errorf("write stop-state file %s: %w", name, err)
	}
	return nil
}

// readStopState reads the stop-state file name; ok is false when there is
// none.
func readStopState(tree core.TreeFiles, name string) (st stopState, ok bool, err error) {
	b, err := tree.ReadFile(name)
	if errors.Is(err, fs.ErrNotExist) {
		return stopState{}, false, nil
	}
	if err != nil {
		return stopState{}, false, fmt.Errorf("read stop-state file %s: %w", name, err)
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return stopState{}, false, fmt.Errorf("read stop-state file %s: %w", name, err)
	}
	return st, true, nil
}

// stopListed stops container id of those the stop-state file name lists in
// st and waits until it is down, also when ctx ends meanwhile: Docker
// finishes a stop whose caller has left, and a start it is given before that
// does nothing, so the container would end up down. The file and st name it
// as stopping until it is down, so that putBack waits for a stop that failed
// or whose caller was killed.
func stopListed(ctx context.Context, docker *dockerapi.Client, tree core.TreeFiles, name string, st *stopState, id string) error {
	c, err := docker.InspectContainer(ctx, id)
	if err != nil {
		return err
	}
	begun := *st
	begun.Stopping, begun.Started = id, c.State.StartedAt
	if err := writeStopState(tree, name, begun); err != nil {
		return err
	}
	*st = begun
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopLimit)
	defer cancel()
	if _, err := docker.StopContainer(ctx, id, stopTimeout); err != nil {
		return err
	}
	st.Stopping, st.Started = "", ""
	return writeStopState(tree, name, *st)
}

// awaitStop returns once the container st names as stopping is down or has
// been started since, and takes it off st. Docker is asked for the stop
// again: it answers that at the end of the first one, and the first may
// never have reached it.
func awaitStop(ctx context.Context, docker *dockerapi.Client, st *stopState, wait time.Duration) error {
	c, err := docker.InspectContainer(ctx, st.Stopping)
	if err != nil {
		return err
	}
	if c.State.Running && c.State.StartedAt == st.Started {
		ctx, cancel := context.WithTimeout(ctx, wait)
		defer cancel()
		if _, err := docker.StopContainer(ctx, st.Stopping, stopTimeout); err != nil {
			return err
		}
	}
	st.Stopping, st.Started = "", ""
	return nil
}

// putBackNow is putBack at the end of what the containers were stopped for.
// Its time begins now, however long that took, and it goes on when ctx has
// ended: a run or restore past its timeout still puts the host back.
func putBackNow(ctx context.Context, d RunDeps, tree core.TreeFiles, name string, st stopState) (gone []string, err error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), putBackTimeout)
	defer cancel()
	return putBack(ctx, d, tree, name, st)
}

// putBack starts every container st lists, one that was being stopped once it
// is down, and removes the file name. A container that no longer exists needs
// no start, and is in gone. When one will not go down or start, the file is
// rewritten to list those left and an error names them.
func putBack(ctx context.Context, d RunDeps, tree core.TreeFiles, name string, st stopState) (gone []string, err error) {
	return putBackWithin(ctx, d, tree, name, st, stopLimit)
}

// putBackWithin is putBack with wait for the stop that may be under way.
func putBackWithin(ctx context.Context, d RunDeps, tree core.TreeFiles, name string, st stopState, wait time.Duration) (gone []string, err error) {
	var left []string
	var down []stillDown
	start := func(id string) error {
		if id == st.Stopping {
			if err := awaitStop(ctx, d.Docker, &st, wait); err != nil {
				return err
			}
		}
		_, err := d.Docker.StartContainer(ctx, id)
		return err
	}
	for _, id := range st.Containers {
		if d.Docker == nil {
			left = append(left, id)
			continue
		}
		err := start(id)
		if err == nil {
			continue
		}
		c, inspectErr := d.Docker.InspectContainer(ctx, id)
		// Docker says so of a network that the container is to join, too.
		if dockerapi.IsNotFound(err) && dockerapi.IsNotFound(inspectErr) {
			gone = append(gone, id)
			continue
		}
		c.ID = id
		left = append(left, id)
		down = append(down, stillDown{container{ContainerJSON: c}.name(), err})
	}
	errs := []error{whyDown(down)}
	if d.Docker == nil && len(left) > 0 {
		errs = append(errs, errors.New("this host has no Docker to start containers "+strings.Join(left, ", ")+" with"))
	}
	if len(left) > 0 {
		st.Volume, st.Containers = "", left
		return gone, errors.Join(append(errs, writeStopState(tree, name, st))...)
	}
	if err := tree.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return gone, fmt.Errorf("remove stop-state file %s: %w", name, err)
	}
	return gone, nil
}

// stillDown is a container that did not go down or start, by its name, and why.
type stillDown struct {
	name string
	err  error
}

// whyDown is the error of all of down, nil for none. When Docker answered for each,
// it has a code, and its detail gives a short reason for each.
func whyDown(down []stillDown) error {
	var says []string
	var errs []error
	code, answered := errcode.DockerNotPossible, true
	for _, c := range down {
		what := "container " + c.name
		errs = append(errs, fmt.Errorf("%s: %w", what, c.err))
		if !dockerapi.IsAnswer(c.err) {
			answered = false
			continue
		}
		e := engine.Refused(what, c.err)
		says = append(says, e.Detail)
		if e.Code != errcode.DockerNotPossible {
			code = e.Code
		}
	}
	if err := errors.Join(errs...); err == nil || !answered {
		return err
	}
	return errcode.Wrap(code, errors.Join(errs...), strings.Join(says, "; "))
}

// ErrRestoring marks a refusal of Held that a restore is the reason of.
var ErrRestoring = errors.New("backups: a restore is under way")

// Held refuses with backups.busy while a run or a restore keeps container
// stopped, or works on one of volumes, and names it. Only the process that has
// the host's backup lock does: the stop-state file of one that was killed is
// left over, and its containers wait for nothing but their start.
func Held(ctx context.Context, container string, volumes ...string) error {
	release, err := HostLock(ctx, 0)
	if err == nil {
		release()
		return nil
	}
	if errcode.From(err).Code != errcode.BackupsBusy {
		return err
	}
	tree, err := openStateTree()
	if err != nil {
		return err
	}
	entries, err := tree.ReadDir(".")
	if err != nil {
		return fmt.Errorf("backups: read the stop-state files: %w", err)
	}
	for _, e := range entries {
		var by string
		var kind error
		if m := runStopFile.FindStringSubmatch(e.Name()); m != nil {
			by = "the run of backup plan " + m[1]
		} else if m := restoreStopFile.FindStringSubmatch(e.Name()); m != nil {
			by, kind = "the restore of change "+m[1], ErrRestoring
		} else {
			continue
		}
		st, _, err := readStopState(tree, e.Name())
		if err != nil {
			return err
		}
		if st.Volume != "" && (slices.Contains(st.Containers, container) || slices.Contains(volumes, st.Volume)) {
			return errcode.Wrap(errcode.BackupsBusy, kind, by+" keeps the containers of volume "+st.Volume+" stopped until it ends")
		}
	}
	return nil
}

// Finish is the run unit's ExecStopPost: it records a run of plan slug that
// ended without a record, starts the containers the run listed in its
// stop-state file, removes the file, and releases every lock row the run
// holds, such as one held during a database dump, which leaves no file. A container that will not go down or start keeps the
// file and the rows, for the agent's reconcile.
func Finish(ctx context.Context, d RunDeps, slug string) error {
	if !slugPattern.MatchString(slug) {
		return errcode.New(errcode.InvalidInput, fmt.Sprintf("plan %q: use lower case letters, digits and hyphens, at most 40", slug))
	}
	return errors.Join(finishRecord(ctx, d, slug), finishStopped(ctx, d, slug))
}

func finishStopped(ctx context.Context, d RunDeps, slug string) error {
	tree, err := openStateTree()
	if err != nil {
		return err
	}
	name := slug + ".stopped"
	st, ok, err := readStopState(tree, name)
	if err != nil {
		return err
	}
	if ok {
		if _, err := putBack(ctx, d, tree, name, st); err != nil {
			return fmt.Errorf("backups: finish plan %s: %w", slug, err)
		}
	}
	return returnKeys(ctx, d, runOwner(slug))
}

// Reconcile puts back what an ended run or restore left changed: for each
// stop-state file whose unit is inactive, it starts the listed containers
// and removes the file; then it releases the lock rows of every
// backup-run:<slug> owner whose unit darkpanel-backup-<slug>.service is
// inactive and whose plan has no stop-state file left. A run that ended
// without a record is recorded as failed. A unit that is
// still running is left alone, so a live snapshot never sees its
// containers started, and a container Docker is still stopping is left to a
// later call. The agent runs it at start and on each backups.run.list read.
// Every problem is returned; none stops the rest.
func Reconcile(ctx context.Context, d RunDeps, units core.Units) error {
	if units == nil {
		return errors.New("backups: reconcile needs the module's units")
	}
	// Read before the state of any unit: a run in here had begun by then, so one
	// whose unit is inactive afterwards has ended.
	began, beganErr := d.running(ctx)
	tree, err := openStateTree()
	if err != nil {
		return err
	}
	entries, err := tree.ReadDir(".")
	if err != nil {
		return fmt.Errorf("backups: read the stop-state files: %w", err)
	}
	ended := map[string]bool{}
	inactive := func(unit string) (bool, error) {
		if v, ok := ended[unit]; ok {
			return v, nil
		}
		s, err := units.State(ctx, unit)
		if err != nil {
			return false, fmt.Errorf("backups: read unit %s: %w", unit, err)
		}
		v := (s.ActiveState == "inactive" || s.ActiveState == "failed") && (s.PendingJob == "" || s.PendingJob == "stop")
		ended[unit] = v
		return v, nil
	}
	errs := []error{beganErr}
	for _, slug := range slices.Sorted(maps.Keys(began)) {
		off, err := inactive(serviceName(slug))
		if err == nil && off {
			err = d.recordCutOff(ctx, slug, began[slug], lostRun)
		}
		errs = append(errs, err)
	}
	left := map[string]bool{} // plans whose stop-state file remains
	for _, e := range entries {
		name := e.Name()
		var slug string
		if m := runStopFile.FindStringSubmatch(name); m != nil {
			slug = m[1]
		} else if !restoreStopFile.MatchString(name) {
			continue
		}
		done, err := reconcileFile(ctx, d, tree, name, inactive)
		errs = append(errs, err)
		if !done && slug != "" {
			left[slug] = true
		}
	}
	owners, err := runOwners(ctx, d)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	for _, slug := range owners {
		if left[slug] {
			continue
		}
		off, err := inactive(serviceName(slug))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if off {
			errs = append(errs, returnKeys(ctx, d, runOwner(slug)))
		}
	}
	return errors.Join(errs...)
}

// reconcileFile puts back the stop-state file name when the unit it names
// is inactive; done reports that the file is gone.
func reconcileFile(ctx context.Context, d RunDeps, tree core.TreeFiles, name string, inactive func(string) (bool, error)) (done bool, err error) {
	st, ok, err := readStopState(tree, name)
	if err != nil || !ok {
		return !ok && err == nil, err
	}
	if st.Unit == "" {
		return false, fmt.Errorf("backups: stop-state file %s names no unit, so it is left in place", name)
	}
	off, err := inactive(st.Unit)
	if err != nil || !off {
		return false, err
	}
	if _, err := putBackWithin(ctx, d, tree, name, st, agentStopWait); err != nil {
		return false, fmt.Errorf("backups: put back %s: %w", name, err)
	}
	return true, nil
}

// UninstallOptions declares none.
func (module) UninstallOptions() []core.UninstallOption { return nil }

// Uninstall starts the containers of every stop-state file, such as those of a
// restore that uninstall --stop-tasks ended. No unit runs by then, and the agent
// that would start them is gone. The error names each that stays down.
func (module) Uninstall(ctx context.Context, env core.Env, _ bool, _ map[string]string) error {
	tree, err := openStateTree()
	if err != nil {
		return err
	}
	entries, err := tree.ReadDir(".")
	if err != nil {
		return fmt.Errorf("backups: read the stop-state files: %w", err)
	}
	docker := newDocker()
	defer docker.Close()
	d := RunDeps{DB: env.DB, Docker: docker, Clock: env.Clock}
	var errs []error
	for _, e := range entries {
		name := e.Name()
		if !runStopFile.MatchString(name) && !restoreStopFile.MatchString(name) {
			continue
		}
		st, ok, err := readStopState(tree, name)
		if err == nil && ok {
			_, err = putBackNow(ctx, d, tree, name, st)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("containers that a backup or a restore stopped are still down: %w; start them, or remove %s/%s to leave "+
				"them down, and run the uninstall again", err, StateDir, name))
		}
	}
	return errors.Join(errs...)
}

// runOwners are the plans whose runs hold lock rows.
func runOwners(ctx context.Context, d RunDeps) ([]string, error) {
	rows, err := d.DB.Read().QueryContext(ctx, `SELECT DISTINCT owner FROM core_locks WHERE owner LIKE 'backup-run:%' ORDER BY owner`)
	if err != nil {
		return nil, fmt.Errorf("backups: read the runs' lock rows: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var slugs []string
	for rows.Next() {
		var owner string
		if err := rows.Scan(&owner); err != nil {
			return nil, fmt.Errorf("backups: read the runs' lock rows: %w", err)
		}
		if slug := strings.TrimPrefix(owner, "backup-run:"); slugPattern.MatchString(slug) {
			slugs = append(slugs, slug)
		}
	}
	return slugs, rows.Err()
}

// reconcileNow runs Reconcile for the agent and logs what it could not put
// back; it never fails its caller.
func reconcileNow(ctx context.Context, env core.Env) {
	docker := newDocker()
	defer docker.Close()
	d := RunDeps{DB: env.DB, Sealer: env.Sealer, Exec: env.Exec, Docker: docker, Clock: env.Clock}
	log := env.Log
	if log == nil {
		log = slog.Default()
	}
	if err := reconcileStopped(ctx, d, env.Units); err != nil {
		log.Warn("backups: put back what ended backups left changed", "error", err)
	}
}
