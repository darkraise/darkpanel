package backups

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/oklog/ulid/v2"
	"golang.org/x/sys/unix"

	"github.com/darkraise/darkpanel/internal/agent/runtime"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
	"github.com/darkraise/darkpanel/internal/modules/databases"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// HostLockPath is the host's backup lock: runs and restores on one host
// never overlap. Tests point it at a temporary file.
var HostLockPath = "/run/darkpanel-backup.lock"

// HostLockWait is how long a run waits for the host lock before it is
// recorded skipped.
const HostLockWait = time.Hour

// noDueTimeout bounds what backups.run.list spends on the due times of plans
// that have none on record.
const noDueTimeout = 5 * time.Second

// keepRuns is how many run records each plan keeps.
const keepRuns = 200

// maxCause is the longest cause a run record holds, in bytes.
const maxCause = 300

// The run states and snapshot states of a run record.
const (
	RunSucceeded = "succeeded"
	RunPartial   = "partial"
	RunFailed    = "failed"
	RunSkipped   = "skipped"
)

// fixedExcludes are excluded from every files snapshot, whatever the plan's
// sources: the refused roots, so a source of / or one reached through a
// mount never copies Darkpanel's keys or databases, and the module's own
// cache and restored copies.
var fixedExcludes = slices.Concat(RefusedRoots, ownDirs)

// literalPattern escapes what restic reads as a pattern, so a path given as
// an exclude matches itself.
var literalPattern = strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`)

// fixedExcludeArgs are the restic options that leave out the fixed excludes
// wherever they are on this host.
func fixedExcludeArgs() ([]string, error) {
	paths, err := hostForms(fixedExcludes)
	if err != nil {
		return nil, err
	}
	var args []string
	for _, p := range paths {
		args = append(args, "--exclude", literalPattern.Replace(p))
	}
	return args, nil
}

// HostLock takes the host's backup lock, an flock on HostLockPath, waiting
// at most wait; a lock still held then answers backups.busy. release frees
// it.
func HostLock(ctx context.Context, wait time.Duration) (release func(), err error) {
	fd, err := unix.Open(HostLockPath, unix.O_RDWR|unix.O_CREAT|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, fmt.Errorf("backups: open %s: %w", HostLockPath, err)
	}
	deadline := time.Now().Add(wait)
	for {
		err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			return func() { _ = unix.Close(fd) }, nil
		}
		if !errors.Is(err, unix.EWOULDBLOCK) {
			_ = unix.Close(fd)
			return nil, fmt.Errorf("backups: lock %s: %w", HostLockPath, err)
		}
		left := time.Until(deadline)
		if left <= 0 {
			_ = unix.Close(fd)
			return nil, errcode.New(errcode.BackupsBusy, fmt.Sprintf("another backup or restore held this host's backup lock for %s", core.InWords(wait)))
		}
		t := time.NewTimer(min(left, 100*time.Millisecond))
		select {
		case <-ctx.Done():
			t.Stop()
			_ = unix.Close(fd)
			return nil, fmt.Errorf("backups: wait for %s: %w", HostLockPath, ctx.Err())
		case <-t.C:
		}
	}
}

// RunDeps is what a run reaches: the agent database and its sealer, the
// runner, Docker, the pinned tools, the clock, this host's id (restic's
// --host) and name, and the host lock. Dumps runs the dump commands in the
// instances' containers; nil is Docker.
type RunDeps struct {
	DB       *store.DB
	Sealer   core.Sealer
	Exec     core.Runner
	Docker   *dockerapi.Client
	Dumps    databases.Execer
	Tools    core.ToolEnsurer
	Clock    core.Clock
	HostID   string
	HostName string
	Lock     func(ctx context.Context, wait time.Duration) (release func(), err error)
}

// RunRecord is one run of a plan. Times are RFC 3339 in UTC.
type RunRecord struct {
	ID        string        `json:"id"`
	Plan      string        `json:"plan"`
	Start     string        `json:"start"`
	End       string        `json:"end"`
	State     string        `json:"state" jsonschema:"enum=succeeded,enum=partial,enum=failed,enum=skipped"`
	Snapshots []SnapshotRun `json:"snapshots"`
	ErrorCode string        `json:"errorCode,omitempty"`
	Cause     string        `json:"cause,omitempty" jsonschema_description:"Why the run failed, secrets redacted, at most 300 bytes. What a database engine said, here or in a snapshot's cause, is shown to admins of the host; others read that it refused."`
	NextDue   string        `json:"nextDue,omitempty"`
}

// SnapshotRun is one snapshot a run took, or one source it could not take.
type SnapshotRun struct {
	ID         string `json:"id,omitempty"`
	Kind       string `json:"kind" jsonschema:"enum=files,enum=volume,enum=db"`
	Source     string `json:"source"`
	Files      int64  `json:"files"`
	BytesAdded int64  `json:"bytesAdded"`
	State      string `json:"state" jsonschema:"enum=succeeded,enum=partial,enum=failed"`
	Incomplete bool   `json:"incomplete,omitempty" jsonschema_description:"restic could not read all of the source, so the snapshot lacks files, or a container used the volume meanwhile."`
	ErrorCode  string `json:"errorCode,omitempty"`
	Cause      string `json:"cause,omitempty"`
}

// policyDenied reports whether the host's policy file turns the module off.
// An unreadable policy file denies what the runtime denies then: every
// module the file may deny.
var policyDenied = func() bool {
	p, err := runtime.ReadPolicy(runtime.PolicyPath, 0)
	if err != nil {
		return slices.Contains(runtime.PolicyModules, ID)
	}
	return p.Denied(ID)
}

// moduleOn reports whether the module is on in the agent's own state: its
// enabled flag (on by default) and the policy file.
func moduleOn(ctx context.Context, q querier) (bool, error) {
	var v string
	err := q.QueryRowContext(ctx, `SELECT value FROM core_meta WHERE key = ?`, runtime.MetaModuleEnabledPrefix+ID).Scan(&v)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return false, fmt.Errorf("backups: read the module's flag: %w", err)
	case v != "1":
		return false, nil
	}
	return !policyDenied(), nil
}

// nextRunID is the id of a run recorded at now when last is the greatest
// id recorded so far: a ULID of now, or last plus one when that would not
// sort after last. Runs record from their own processes, whose clocks may
// step back, so only the write transaction, which every recorder holds in
// turn, can keep ids in the order they were written; a reader's cursor then
// never passes a record written later.
func nextRunID(now time.Time, last string) (string, error) {
	id, err := ulid.New(ulid.Timestamp(now), rand.Reader)
	if err != nil {
		return "", err
	}
	if last == "" {
		return id.String(), nil
	}
	prev, err := ulid.ParseStrict(last)
	if err != nil {
		return "", fmt.Errorf("backups: the last run id %q: %w", last, err)
	}
	if id.Compare(prev) > 0 {
		return id.String(), nil
	}
	for i := len(prev) - 1; i >= 0; i-- {
		prev[i]++
		if prev[i] != 0 {
			break
		}
	}
	return prev.String(), nil
}

// Run runs plan slug once: it takes the host lock, ensures restic, takes the
// files snapshot, one snapshot of each volume whose containers it stops and
// one of each database and the globals of every instance, applies the
// plan's retention, and writes the run record with the plan's next due
// time, keeping the plan's last 200.
// It refuses a plan whose module is off with module.unavailable, writing
// nothing. A run that cannot take the lock within an hour is recorded
// skipped; a failed run is recorded failed and returns no error.
func Run(ctx context.Context, d RunDeps, slug string) (RunRecord, error) {
	if !slugPattern.MatchString(slug) {
		return RunRecord{}, errcode.New(errcode.InvalidInput, fmt.Sprintf("plan %q: use lower case letters, digits and hyphens, at most 40", slug))
	}
	on, err := moduleOn(ctx, d.DB.Read())
	if err != nil {
		return RunRecord{}, err
	}
	if !on {
		return RunRecord{}, errcode.New(errcode.ModuleUnavailable, "module backups is off on this host; plan "+slug+" did not run")
	}
	p, err := loadPlan(ctx, d.DB.Read(), slug)
	if err != nil {
		return RunRecord{}, err
	}
	if p == nil {
		return RunRecord{}, errcode.New(errcode.NotFound, "there is no plan "+slug)
	}
	start := d.Clock.Now()
	if err := d.begin(ctx, slug, start); err != nil {
		slog.Warn("backups: note that a run began", "plan", slug, "error", err)
	}
	rec := RunRecord{Plan: slug, Snapshots: []SnapshotRun{}}
	release, err := d.Lock(ctx, HostLockWait)
	if err != nil {
		rec.State = RunSkipped
		if errcode.From(err).Code != errcode.BackupsBusy {
			rec.State = RunFailed
		}
		rec.ErrorCode, rec.Cause = failure(err, nil)
		return d.record(ctx, p, rec, start, nil)
	}
	defer release()
	// The module or the plan may have changed during the wait.
	if on, err = moduleOn(ctx, d.DB.Read()); err != nil {
		return RunRecord{}, err
	}
	if !on {
		return RunRecord{}, errors.Join(errcode.New(errcode.ModuleUnavailable, "module backups was turned off on this host; plan "+slug+" did not run"),
			d.unbegin(ctx, slug))
	}
	if p, err = loadPlan(ctx, d.DB.Read(), slug); err != nil {
		return RunRecord{}, err
	}
	if p == nil {
		return RunRecord{}, errors.Join(errcode.New(errcode.NotFound, "plan "+slug+" was deleted; it did not run"), d.unbegin(ctx, slug))
	}
	r := runner{d: d, plan: p, snaps: []SnapshotRun{}, dumped: map[string]time.Time{}}
	r.run(ctx)
	rec.Snapshots, rec.State = r.snaps, r.state()
	rec.ErrorCode, rec.Cause = r.why()
	return d.record(ctx, p, rec, start, r.dumped)
}

// runner is one run in progress under the host lock.
type runner struct {
	d     RunDeps
	plan  *planRecord
	rc    resticCtx
	snaps []SnapshotRun
	// series are the tags of the series that the run added a snapshot to.
	series []string
	// locked says that the last snapshot found the repository locked.
	locked bool
	// code and cause are the run's own failure, before any snapshot.
	code, cause string
	// keepCode and keepCause are why retention or the check failed.
	keepCode, keepCause string
	// dumped are the instances dumped whole, with when each dump began.
	dumped map[string]time.Time
}

func (r *runner) fail(ctx context.Context, err error) {
	r.code, r.cause = failureIn(ctx, err, r.secrets())
}

// runOpenTimeout is longer than that of a setup: at night nobody is there to try again
// when a storage server has just restarted. Tests shorten it.
var runOpenTimeout = 3 * time.Minute

// errPlanTimeout is why a run's context ends at its plan's timeout.
var errPlanTimeout = errcode.Wrap(errcode.DeadlineExceeded, context.DeadlineExceeded, "the run took longer than its plan's timeout")

func (r *runner) run(ctx context.Context) {
	ctx, cancel := context.WithTimeoutCause(ctx, time.Duration(r.plan.TimeoutSeconds)*time.Second, errPlanTimeout)
	defer cancel()
	if r.d.HostID == "" {
		r.fail(ctx, errcode.New(errcode.Internal, "this agent is not enrolled, so it has no host id to tag snapshots with"))
		return
	}
	repo, err := loadRepo(ctx, r.d.DB.Read(), r.plan.Repo)
	if err != nil {
		r.fail(ctx, err)
		return
	}
	password, secret, err := opened(core.Env{Sealer: r.d.Sealer}, repo)
	if err != nil {
		r.fail(ctx, err)
		return
	}
	bin, err := r.d.Tools.Ensure(ctx, "restic")
	if err != nil {
		r.fail(ctx, err)
		return
	}
	// Other versions are removed only under the host lock, which every
	// restic call of a run or restore holds; one left behind on a failure
	// goes at the next run.
	if p, ok := r.d.Tools.(interface{ Prune(name, keep string) error }); ok {
		_ = p.Prune("restic", resticVersion())
	}
	r.rc = resticCtxFor(r.d.Exec, bin, repo.Target, repo.Location, password, secret)
	if r.rc.sftp != nil {
		// The key exists only in the run unit's own runtime directory while
		// the unit runs, never in the agent's.
		if r.rc.runtime, err = core.TaskRuntimeDir(); err != nil {
			r.fail(ctx, errcode.New(errcode.Internal, "this run has no runtime directory for its SFTP key, since it does not run in its unit "+serviceName(r.plan.Slug)))
			return
		}
	}
	// Each call below repeats a refused key for 15 minutes, while the run holds up the
	// other backups and restores of the host.
	if err := openRepo(ctx, r.rc, runOpenTimeout); err != nil {
		r.fail(ctx, err)
		return
	}
	unlockStale(ctx, r.rc, r.d.Clock.Now(), r.secrets())
	r.files(ctx)
	r.volumes(ctx)
	r.instances(ctx)
	if err := r.retain(ctx); err != nil {
		r.keepCode, r.keepCause = failureIn(ctx, err, r.secrets())
		slog.Warn("backups: retention", "plan", r.plan.Slug, "code", r.keepCode, "cause", r.keepCause)
	}
	if held, ok := measure(ctx, r.d.DB, r.d.Clock, r.rc, r.plan.Repo, r.secrets(), runMeasureTimeout); ok {
		if err := dropDumps(ctx, r.d.DB, r.plan.Repo, held); err != nil {
			slog.Warn("backups: drop the records of forgotten dumps", "plan", r.plan.Slug, "error", err)
		}
	}
}

// files takes the "files" snapshot: every path source and every volume
// without the stop setting, in one restic backup.
func (r *runner) files(ctx context.Context) {
	var from []place
	var names []string
	for _, p := range r.plan.Sources.Paths {
		target, err := allowedTarget(p)
		if err != nil {
			code, cause := failure(err, r.secrets())
			r.snaps = append(r.snaps, SnapshotRun{Kind: "files", Source: p, State: RunFailed, ErrorCode: code, Cause: cause})
			continue
		}
		from, names = append(from, place{named: p, real: target}), append(names, p)
	}
	for _, v := range r.plan.Sources.Volumes {
		if v.StopContainers {
			continue
		}
		mount, err := r.volumePlace(ctx, v.Name)
		if err != nil {
			code, cause := failureIn(ctx, err, r.secrets())
			r.snaps = append(r.snaps, SnapshotRun{Kind: "files", Source: "volume " + v.Name, State: RunFailed, ErrorCode: code, Cause: cause})
			continue
		}
		from, names = append(from, mount), append(names, "volume "+v.Name)
	}
	if len(from) == 0 {
		return
	}
	snap := r.snapshot(ctx, "files", "", strings.Join(names, ", "), from, lockWait)
	r.markLacking(ctx, &snap)
	r.snaps = append(r.snaps, snap)
}

// sourceNames are the sources that the source of a run's files snapshot
// lists.
func sourceNames(source string) []string { return strings.Split(source, ", ") }

// snapshot takes one restic backup of from, tagged kind and the extra tags
// (each with a leading comma), with the plan's and the fixed excludes. The
// tag run is on every snapshot of a run and on no other: the recovery kit
// finds a run's files by it. One that is Incomplete is left to markLacking. wait
// is how long it waits for a lock of another host.
func (r *runner) snapshot(ctx context.Context, kind, tags, source string, from []place, wait string) SnapshotRun {
	holds := sourceNames(source)
	for _, p := range from {
		// It counts like a source that is not there: a disk that is not
		// mounted must not push out the snapshots that have its files.
		if emptyDir(p.real) {
			holds = append(holds, "nothing in "+p.named)
		}
	}
	series := r.plan.series(kind, holds...)
	args := []string{"backup", "--json", "--tag", "darkpanel,plan:" + r.plan.Slug + ",run,kind:" + kind + tags + "," + series,
		"--host", r.d.HostID, "--retry-lock", wait}
	args = append(args, planExcludeArgs(r.plan.Excludes, from)...)
	targets := make([]string, len(from))
	for i, p := range from {
		targets[i] = p.real
	}
	snap := SnapshotRun{Kind: kind, Source: source}
	fixed, err := fixedExcludeArgs()
	if err != nil {
		snap.State = RunFailed
		snap.ErrorCode, snap.Cause = failure(err, r.secrets())
		return snap
	}
	var out summaryWriter
	err = resticPipe(ctx, r.rc, nil, &out, slices.Concat(args, fixed, targets)...)
	r.locked = exitCode(err) == resticLocked
	sum, ok := out.summary()
	switch {
	case err == nil && ok:
		snap.State = RunSucceeded
	case ok && exitCode(err) == resticIncomplete:
		// restic saved the snapshot without the files it could not read.
		snap.State, snap.Incomplete = RunPartial, true
		snap.ErrorCode, snap.Cause = failureIn(ctx, err, r.secrets())
	case err == nil:
		snap.State = RunFailed
		snap.ErrorCode, snap.Cause = string(errcode.Internal), "restic ended without a summary"
	default:
		snap.State = RunFailed
		snap.ErrorCode, snap.Cause = failureIn(ctx, err, r.secrets())
	}
	if ok {
		snap.ID, snap.Files, snap.BytesAdded = sum.SnapshotID, sum.TotalFilesProcessed, sum.DataAdded
	}
	if snap.State != RunFailed {
		r.stored(series)
	}
	return snap
}

// markLacking marks the snapshot of snap in the repository when it is
// Incomplete. When that fails, retention does it before its keep rules.
func (r *runner) markLacking(ctx context.Context, snap *SnapshotRun) {
	if snap.Incomplete {
		r.unlockFailed(ctx)
		if id, err := markIncomplete(ctx, r.rc, snap.ID); err == nil {
			snap.ID = id
		}
	}
}

// stored notes that the run added a snapshot to series.
func (r *runner) stored(series string) {
	if !slices.Contains(r.series, series) {
		r.series = append(r.series, series)
	}
}

// tagIncomplete is on a snapshot that lacks files restic could not read, and on
// one of a volume that a container used meanwhile. The keep rules count such
// snapshots by themselves, so they never take the place of a whole one, and
// every host that has the repository can tell them.
const tagIncomplete = "incomplete"

// markIncomplete gives snapshot id tagIncomplete and answers the id it has
// then: restic stores the changed snapshot as a new one.
func markIncomplete(ctx context.Context, rc resticCtx, id string) (string, error) {
	out, err := resticRun(ctx, rc, "tag", "--json", "--add", tagIncomplete, "--retry-lock", lockWait, id)
	if err != nil {
		return "", err
	}
	for line := range bytes.Lines(out) {
		var m struct {
			Type string `json:"message_type"`
			Old  string `json:"old_snapshot_id"`
			New  string `json:"new_snapshot_id"`
		}
		if json.Unmarshal(line, &m) == nil && m.Type == "changed" && m.Old == id && snapshotIDPattern.MatchString(m.New) {
			return m.New, nil
		}
	}
	return "", errors.New("restic did not say which snapshot it changed")
}

// Seams for tests.
var (
	evalSymlinks = filepath.EvalSymlinks
	emptyDir     = holdsNothing
)

// holdsNothing reports whether path is a directory without an entry, as a mount
// point is without its disk.
func holdsNothing(path string) bool {
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		return false
	}
	d, err := os.Open(path) //nolint:gosec // G304: a source of the plan, which the run reads as root anyway
	if err != nil {
		return false
	}
	defer func() { _ = d.Close() }()
	_, err = d.Readdirnames(1)
	return errors.Is(err, io.EOF)
}

// allowedTarget is the path restic reads for source p: p with every
// symbolic link resolved, so the fixed excludes match what is walked. The
// plan refused the fixed excludes by name; a link created since could lead
// a source into one, and that source is refused.
func allowedTarget(p string) (string, error) {
	resolved, err := evalSymlinks(p)
	if errors.Is(err, fs.ErrNotExist) {
		return "", errcode.New(errcode.NotFound, p+" does not exist")
	}
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", p, err)
	}
	refused, err := refusedSource(resolved)
	if err != nil {
		return "", err
	}
	if refused {
		return "", errcode.New(errcode.BackupsSourceRefused, p+" leads to "+resolved+", which no backup may read")
	}
	own, err := within(resolved, ownDirs)
	if err != nil {
		return "", err
	}
	if own {
		return "", errcode.New(errcode.BackupsSourceRefused, p+" leads to "+resolved+", which "+leftOut)
	}
	return resolved, nil
}

// mountpoint is where the data of Docker volume name is on this host.
func (r *runner) mountpoint(ctx context.Context, name string) (string, error) {
	p, err := r.volumePlace(ctx, name)
	return p.real, err
}

// errNoVolume is of a volume that Docker does not have, unlike one whose directory
// is missing.
var errNoVolume = errors.New("no such volume")

// volumePlace is the mount point of Docker volume name and where its data
// is.
func (r *runner) volumePlace(ctx context.Context, name string) (place, error) {
	if r.d.Docker == nil {
		return place{}, errcode.New(errcode.ModuleUnavailable, "this host has no Docker to read volume "+name+" from")
	}
	v, err := r.d.Docker.InspectVolume(ctx, name)
	if dockerapi.IsNotFound(err) {
		return place{}, errcode.Wrap(errcode.NotFound, errNoVolume, "there is no Docker volume "+name)
	}
	if err != nil {
		return place{}, err
	}
	return dataOf(name, v)
}

// dataOf is volumePlace of volume name, which Docker describes as v.
func dataOf(name string, v dockerapi.Volume) (place, error) {
	if v.Mountpoint == "" || !filepath.IsAbs(v.Mountpoint) || filepath.Clean(v.Mountpoint) != v.Mountpoint {
		return place{}, fmt.Errorf("docker volume %s has no usable mount point (%q)", name, v.Mountpoint)
	}
	// A local volume may bind any host directory; its data is that
	// directory's, so it is held to the path sources' rule and read there,
	// where the fixed excludes match what restic walks.
	dev := v.Options["device"]
	if bindOptions(v.Options["o"]) {
		if !filepath.IsAbs(dev) {
			return place{}, fmt.Errorf("docker volume %s binds %q, which is not an absolute path", name, dev)
		}
		target, err := allowedTarget(filepath.Clean(dev))
		if errcode.From(err).Code == errcode.BackupsSourceRefused {
			return place{}, errcode.New(errcode.BackupsSourceRefused, "volume "+name+" binds "+dev+", which no backup may read")
		}
		return place{named: v.Mountpoint, real: target}, err
	}
	// Any other mount (a device, NFS, tmpfs) is mounted by Docker only while
	// a running container uses it, so its mount point may be an empty
	// directory: backing it up would record nothing as a success.
	if v.Options["type"] != "" || dev != "" {
		return place{}, errcode.New(errcode.BackupsSourceRefused, fmt.Sprintf("volume %s is a %s mount, which Docker mounts only while a container uses it; back up its files with a path source instead", name, cmp.Or(v.Options["type"], "device")))
	}
	target, err := allowedTarget(v.Mountpoint)
	return place{named: v.Mountpoint, real: target}, err
}

// bindOptions reports whether a local volume's mount options o make it a
// bind of its device.
func bindOptions(o string) bool {
	return slices.ContainsFunc(strings.Split(o, ","), func(opt string) bool { return opt == "bind" || opt == "rbind" })
}

// state is the run's state from its snapshots: succeeded when every one
// succeeded, failed when none did (or the run failed before any), partial
// otherwise, and partial at best when retention or the check failed.
func (r *runner) state() string {
	if r.code != "" {
		return RunFailed
	}
	ok, bad := 0, 0
	for _, s := range r.snaps {
		if s.State == RunSucceeded {
			ok++
		} else {
			bad++
		}
		if s.State == RunPartial {
			ok++
		}
	}
	switch {
	case bad == 0 && r.keepCode == "":
		return RunSucceeded
	case ok == 0 && bad > 0:
		return RunFailed
	default:
		return RunPartial
	}
}

// why is the code and cause of the run's record: the run's own failure or
// that of its first snapshot that did not succeed, with what retention or
// the check failed on after it, or alone.
func (r *runner) why() (code, cause string) {
	code, cause = r.code, r.cause
	if i := slices.IndexFunc(r.snaps, func(s SnapshotRun) bool { return s.State != RunSucceeded }); code == "" && i >= 0 {
		code, cause = r.snaps[i].ErrorCode, r.snaps[i].Cause
	}
	switch {
	case code == "":
		return r.keepCode, r.keepCause
	case r.keepCause == "", r.keepCause == cause:
		// The plan's timeout ends both for the same reason.
		return code, cause
	}
	// Two long causes share the room.
	const also = "; retention or check: "
	room := maxCause - len(also)
	keep := clipTo(r.keepCause, max(room/2, room-len(cause)))
	return code, clipTo(cause, room-len(keep)) + also + keep
}

// secrets are the values no record may hold: every secret restic is given.
func (r *runner) secrets() []string {
	var out []string
	for _, v := range r.rc.env {
		out = append(out, v)
	}
	if r.rc.key != "" {
		out = append(out, r.rc.key)
	}
	return out
}

// record writes rec, ended now, with plan p's next due time and the dump
// time of each instance in dumped, confirms its finished dumps, also those
// whose own end could not be recorded, and trims the plan's records to the
// last 200, in one transaction: an instance counts as dumped only once all
// its snapshots are confirmed. A cancelled run is still recorded.
func (d RunDeps) record(ctx context.Context, p *planRecord, rec RunRecord, start time.Time, dumped map[string]time.Time) (RunRecord, error) {
	return d.recordRun(ctx, p, rec, start, dumped, "")
}

// recordRun is record; with cutOff it is for a run that began then and was cut
// off, and answers errNotRunning when that one has a record.
func (d RunDeps) recordRun(ctx context.Context, p *planRecord, rec RunRecord, start time.Time, dumped map[string]time.Time, cutOff string) (RunRecord, error) {
	end := d.Clock.Now()
	if start.After(end) {
		// The clock was set back during the run: only its end is right.
		start = end
	}
	rec.Start, rec.End = stamp(start), stamp(end)
	snaps, err := json.Marshal(rec.Snapshots)
	if err != nil {
		return rec, fmt.Errorf("backups: record run of %s: %w", rec.Plan, err)
	}
	excludes, err := json.Marshal(p.Excludes)
	if err != nil {
		return rec, fmt.Errorf("backups: record run of %s: %w", rec.Plan, err)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	// A time of the plan's creation, turning on or new schedule later than
	// the end was stamped while the clock was ahead. It would pass for newer
	// than every success until that time came, so the plan counts from this
	// run on.
	began, until := start.UTC().Format(timeFormat), end.UTC().Format(timeFormat)
	plan := *p
	for _, at := range []*string{&plan.CreatedAt, &plan.EnabledAt, &plan.ScheduledAt} {
		if *at > until {
			*at = began
		}
	}
	// An empty next due time reads as never overdue, so one that cannot be
	// worked out is not left empty in silence: the run does not count as a
	// success, which leaves the plan's last success, and so the due time its
	// newest record holds, as they were.
	due, err := d.nextDueAfter(ctx, &plan, start, rec.State == RunSucceeded)
	if err != nil {
		slog.Warn("backups: work out when the plan is next due", "plan", p.Slug, "error", err)
		due = d.lastNextDue(ctx, &plan)
		if rec.State == RunSucceeded {
			rec.State = RunPartial
		}
		if rec.ErrorCode == "" {
			rec.ErrorCode, rec.Cause = failure(fmt.Errorf("the plan's next due time could not be worked out: %w", err), nil)
		}
	}
	rec.NextDue = due
	dumped = d.stillRecorded(ctx, dumped)
	err = d.DB.Write(ctx, func(tx *sql.Tx) error {
		begun, err := tx.ExecContext(ctx, `DELETE FROM backups_running WHERE plan = ? AND (? = '' OR started_at = ?)`, rec.Plan, cutOff, cutOff)
		if err != nil {
			return err
		}
		if n, err := begun.RowsAffected(); err != nil {
			return err
		} else if n == 0 && cutOff != "" {
			return errNotRunning
		}
		var last string
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(id), '') FROM backups_runs`).Scan(&last); err != nil {
			return err
		}
		id, err := nextRunID(end, last)
		if err != nil {
			return err
		}
		rec.ID = id
		if _, err := tx.ExecContext(ctx, `INSERT INTO backups_runs (id, plan, started_at, ended_at, state, snapshots_json, excludes_json, error_code,
			cause, next_due) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, rec.ID, rec.Plan, began, until, rec.State, string(snaps), string(excludes),
			rec.ErrorCode, rec.Cause, rec.NextDue); err != nil {
			return err
		}
		// The plan may have changed since the run read it.
		if _, err := tx.ExecContext(ctx, `UPDATE backups_plans SET created_at = CASE WHEN created_at > ? THEN ? ELSE created_at END,
			enabled_at = CASE WHEN enabled_at > ? THEN ? ELSE enabled_at END,
			scheduled_at = CASE WHEN scheduled_at > ? THEN ? ELSE scheduled_at END WHERE slug = ?`,
			until, began, until, began, until, began, p.Slug); err != nil {
			return err
		}
		if err := confirmDumps(ctx, tx, p.Repo, rec.Snapshots); err != nil {
			return err
		}
		for _, name := range slices.Sorted(maps.Keys(dumped)) {
			if err := databases.RecordDump(ctx, tx, name, dumped[name]); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM backups_runs WHERE plan = ? AND id NOT IN
			(SELECT id FROM backups_runs WHERE plan = ? ORDER BY id DESC LIMIT ?)`, rec.Plan, rec.Plan, keepRuns)
		return err
	})
	if err != nil {
		return rec, fmt.Errorf("backups: record run of %s: %w", rec.Plan, err)
	}
	return rec, nil
}

// stillRecorded is dumped without the instances removed since their dump:
// a dump time written for one would pass to a later instance of its name.
// When the instances cannot be read no dump time is written, which only
// makes a plan warn of a missing dump.
func (d RunDeps) stillRecorded(ctx context.Context, dumped map[string]time.Time) map[string]time.Time {
	if len(dumped) == 0 {
		return nil
	}
	list, err := databases.ListInstances(ctx, d.DB)
	if err != nil {
		slog.Warn("backups: read the instances to record their dumps", "error", err)
		return nil
	}
	out := map[string]time.Time{}
	for _, inst := range list {
		if at, ok := dumped[inst.Name]; ok {
			out[inst.Name] = at
		}
	}
	return out
}

// restic's exit codes for a snapshot saved without some unreadable files, and
// for a repository that another program has to itself.
const (
	resticIncomplete = 3
	resticLocked     = 11
)

// How long restic waits for a repository that another host prunes or checks: a
// call that nobody else waits for, and one that containers are down for.
const (
	lockWait     = "30m"
	lockWaitDown = "1m"
)

// awaitRepository waits, before containers go down for a backup, until no other
// host has the repository to itself.
func awaitRepository(ctx context.Context, rc resticCtx) error {
	_, err := resticRun(ctx, rc, "cat", "config", "--retry-lock", lockWait)
	return err
}

func exitCode(err error) int {
	var x *resticExit
	if errors.As(err, &x) {
		return x.Code
	}
	return -1
}

// failure is the error code and cause a record holds for err: what restic
// said for a restic exit, err's message otherwise, every secret replaced by
// [redacted], at most 300 bytes. Where the cause has the words of Docker
// or of a database engine, the code keeps it for admins (AdminDetail).
func failure(err error, secrets []string) (code, cause string) {
	var text string
	var x *resticExit
	if errors.As(err, &x) {
		text, code = x.said(), resticCode(x)
	} else {
		e := errcode.From(err)
		text, code = e.Detail, string(e.Code)
		if text == "" {
			text = err.Error()
		}
		switch {
		case e.Code != errcode.Internal:
		case dockerapi.IsAnswer(err):
			// Also beside a deadline that another call ran into: the text has both.
			code = string(errcode.DockerFailed)
		case errors.Is(err, context.DeadlineExceeded):
			code = string(errcode.DeadlineExceeded)
		}
	}
	return code, clip(redact(text, secrets))
}

// resticFailure is the error of a restic call that was to do what: restic's
// last message with every secret redacted, under the code its exit maps to.
func resticFailure(what string, err error, secrets []string) error {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return errcode.New(errcode.DeadlineExceeded, "restic did not "+what+" in time")
	}
	code, cause := failure(err, secrets)
	return errcode.New(errcode.Code(code), "restic could not "+what+": "+cause)
}

// failureIn is failure for the error of a call made in ctx. One that only
// says that ctx ended, as the database's and Docker's do, gives the reason
// ctx ended for.
func failureIn(ctx context.Context, err error, secrets []string) (code, cause string) {
	if why := context.Cause(ctx); !errors.Is(ctx.Err(), why) && errors.Is(err, ctx.Err()) {
		err = why
	}
	return failure(err, secrets)
}

// resticCode classes a restic exit.
func resticCode(x *resticExit) string {
	switch {
	case wrongPassword(x):
		return string(errcode.BackupsWrongPassword)
	case noRepository(x):
		return string(errcode.NotFound)
	case strings.Contains(strings.ToLower(x.Stderr), "no space left on device"):
		return string(errcode.BackupsNoSpace)
	}
	return string(errcode.BackupsResticFailed)
}

// filesUnread is what restic ends on once it has said which files it could not
// read.
const filesUnread = "Warning: at least one source file could not be read"

// errorCount is how a restore ends once it has said what went wrong with each
// file.
var errorCount = lazyregexp.New(`^Fatal: There were \d+ errors$`)

// fileError begins the line of a restore that says what went wrong with a file.
const fileError = "ignoring error for "

// neverWritten matches what a restore adds, once it has said why it could not
// write a file, when it goes on to set that file's owner.
var neverWritten = lazyregexp.New(`: lchown .*: no such file or directory$`)

// fileReason is the first of a restore's lines that says why it could not
// restore a file, and "" when none does.
func fileReason(lines []string) string {
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if reason, ok := strings.CutPrefix(line, fileError); ok && !neverWritten.MatchString(line) {
			return reason
		}
	}
	return ""
}

// lastMessage is the last line of restic's stderr that gives a reason: a
// JSON message's text, or the line itself. For a repository it cannot open
// restic ends with the location, which gives none, and filesUnread is one only
// without the lines that name the files, as an errorCount is without a
// fileReason.
func lastMessage(stderr, location string) string {
	last := "restic failed without a message"
	lines := strings.Split(strings.TrimSpace(stderr), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" || line == location || line == "Is there a repository at the following location?" {
			continue
		}
		var m struct {
			Type  string `json:"message_type"`
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
			Item string `json:"item"`
			// Message is an exit_error's, with every line restic ends on.
			Message string `json:"message"`
		}
		if json.Unmarshal([]byte(line), &m) == nil {
			switch {
			case m.Type == "exit_error":
				line = lastMessage(m.Message, location)
			case m.Type == "error" && !strings.Contains(m.Error.Message, m.Item):
				line = m.Item + ": " + m.Error.Message
			case m.Type == "error":
				line = m.Error.Message
			}
		}
		if errorCount.MatchString(line) {
			return cmp.Or(fileReason(lines[:i]), line)
		}
		if line != filesUnread {
			return strings.TrimPrefix(line, fileError)
		}
		last = line
	}
	return last
}

func redact(s string, secrets []string) string {
	for _, v := range secrets {
		if v != "" {
			s = strings.ReplaceAll(s, v, "[redacted]")
		}
	}
	return s
}

// clip cuts s to at most maxCause bytes on a character boundary.
func clip(s string) string { return clipTo(s, maxCause) }

func clipTo(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// resticSummary is the summary message of restic backup --json.
type resticSummary struct {
	Type                string `json:"message_type"`
	SnapshotID          string `json:"snapshot_id"`
	TotalFilesProcessed int64  `json:"total_files_processed"`
	DataAdded           int64  `json:"data_added"`
}

// summaryWriter takes restic backup's JSON lines as they come and keeps
// the summary; status lines are dropped, so a long run holds no output.
type summaryWriter struct {
	line []byte
	sum  *resticSummary
}

func (w *summaryWriter) Write(b []byte) (int, error) {
	n := len(b)
	for len(b) > 0 {
		i := bytes.IndexByte(b, '\n')
		if i < 0 {
			if len(w.line)+len(b) <= 64<<10 {
				w.line = append(w.line, b...)
			}
			break
		}
		w.take(append(w.line, b[:i]...))
		w.line, b = w.line[:0], b[i+1:]
	}
	return n, nil
}

func (w *summaryWriter) take(line []byte) {
	if !bytes.Contains(line, []byte(`"summary"`)) {
		return
	}
	var s resticSummary
	if json.Unmarshal(line, &s) == nil && s.Type == "summary" && s.SnapshotID != "" {
		w.sum = &s
	}
}

func (w *summaryWriter) summary() (resticSummary, bool) {
	if len(w.line) > 0 {
		w.take(w.line)
		w.line = w.line[:0]
	}
	if w.sum == nil {
		return resticSummary{}, false
	}
	return *w.sum, true
}

var _ io.Writer = (*summaryWriter)(nil)

// RunListInput filters backups.run.list.
type RunListInput struct {
	Plan  string `json:"plan,omitempty" jsonschema:"pattern=^[a-z0-9][a-z0-9-]{0\\,39}$" jsonschema_description:"Only this plan's runs."`
	State string `json:"state,omitempty" jsonschema:"enum=succeeded,enum=partial,enum=failed,enum=skipped" jsonschema_description:"Only runs that ended in this state."`
	Since string `json:"since,omitempty" jsonschema:"maxLength=26" jsonschema_description:"Only runs recorded after this run id: the cursor of an earlier answer."`
}

// RunList is the answer of backups.run.list.
type RunList struct {
	Runs   []RunRecord   `json:"runs"`
	Cursor string        `json:"cursor" jsonschema_description:"The id of the last run recorded; pass it as since to read only newer runs."`
	Module string        `json:"module" jsonschema:"enum=on,enum=off"`
	Plans  []RunPlanInfo `json:"plans"`
}

// RunPlanInfo is what the controller needs of a plan to tell when it is
// overdue. Times are RFC 3339 in UTC, "" when there is none.
type RunPlanInfo struct {
	Slug    string `json:"slug"`
	Created string `json:"created"`
	// EnabledAt is when the plan's timer was last turned on, by its creation
	// too.
	EnabledAt      string `json:"enabledAt"`
	Enabled        bool   `json:"enabled"`
	TimeoutSeconds int    `json:"timeout"`
	LastSuccess    string `json:"lastSuccess"`
	NextDue        string `json:"nextDue"`
}

type runList struct{}

func runListAction() core.ActionDef {
	return core.DefineRead[RunListInput, RunList](core.ActionSpec{
		Name: ID + ".run.list", Version: 1, Class: core.ClassRead, Side: core.SideAgent, MinScope: core.ScopeRead,
		Summary: "List this host's backup runs, oldest first, with each plan's last success.",
	}, runList{})
}

func parseStamp(s string) (string, error) {
	if s == "" {
		return "", nil
	}
	t, err := time.Parse(timeFormat, s)
	if err != nil {
		return "", err
	}
	return stamp(t), nil
}

// causeBelowAdmin is the cause recorded under code as those who are no admins
// of the host see it: a database engine's words can quote its data.
func causeBelowAdmin(code, cause string) string {
	if c := errcode.Code(code); c.AdminDetail() {
		return c.Title()
	}
	return cause
}

func (runList) Read(ctx context.Context, env core.Env, in RunListInput) (RunList, error) {
	// The controller's once-a-minute read is the agent's tick (spec 1.4).
	reconcileNow(ctx, env)
	q := env.DB.Read()
	on, err := moduleOn(ctx, q)
	if err != nil {
		return RunList{}, err
	}
	out := RunList{Runs: []RunRecord{}, Plans: []RunPlanInfo{}, Cursor: in.Since, Module: "off"}
	if on {
		out.Module = "on"
	}
	admin := core.RequireScope(env, core.ScopeAdmin) == nil
	rows, err := q.QueryContext(ctx, `SELECT id, plan, started_at, ended_at, state, snapshots_json, error_code, cause, next_due
		FROM backups_runs WHERE (? = '' OR plan = ?) AND (? = '' OR state = ?) AND id > ? ORDER BY id`,
		in.Plan, in.Plan, in.State, in.State, in.Since)
	if err != nil {
		return RunList{}, fmt.Errorf("backups: read the runs: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var rec RunRecord
		var start, end, snaps string
		if err := rows.Scan(&rec.ID, &rec.Plan, &start, &end, &rec.State, &snaps, &rec.ErrorCode, &rec.Cause, &rec.NextDue); err != nil {
			return RunList{}, fmt.Errorf("backups: read the runs: %w", err)
		}
		if rec.Start, err = parseStamp(start); err == nil {
			rec.End, err = parseStamp(end)
		}
		if err == nil {
			err = json.Unmarshal([]byte(snaps), &rec.Snapshots)
		}
		if err != nil {
			return RunList{}, fmt.Errorf("backups: read run %s: %w", rec.ID, err)
		}
		if !admin {
			rec.Cause = causeBelowAdmin(rec.ErrorCode, rec.Cause)
			for i, s := range rec.Snapshots {
				rec.Snapshots[i].Cause = causeBelowAdmin(s.ErrorCode, s.Cause)
			}
		}
		out.Runs = append(out.Runs, rec)
		out.Cursor = rec.ID
	}
	if err := rows.Err(); err != nil {
		return RunList{}, fmt.Errorf("backups: read the runs: %w", err)
	}
	// Runs from before the plan's creation are of a deleted plan of its name,
	// one from before its timer was last turned on or its schedule changed
	// holds an old due time, and one from later than now was stamped while
	// the clock was ahead.
	// The newest record is found by its id first: its due time lies behind
	// its snapshots, which SQLite reads through to get there.
	prows, err := q.QueryContext(ctx, `WITH runs AS (SELECT id, plan, started_at, state FROM backups_runs WHERE started_at <= ?)
		SELECT p.slug, p.created_at, p.enabled_at, p.enabled, p.timeout_s,
		COALESCE((SELECT MAX(r.started_at) FROM runs r WHERE r.plan = p.slug AND r.started_at >= p.created_at AND r.state = 'succeeded'), ''),
		COALESCE(last.next_due, '')
		FROM backups_plans p LEFT JOIN backups_runs last ON last.id = (SELECT MAX(r.id) FROM runs r
			WHERE r.plan = p.slug AND r.started_at >= MAX(p.created_at, p.enabled_at, p.scheduled_at))
		ORDER BY p.slug`, env.Clock.Now().UTC().Format(timeFormat))
	if err != nil {
		return RunList{}, fmt.Errorf("backups: read the plans: %w", err)
	}
	defer func() { _ = prows.Close() }()
	var noDue []int
	for prows.Next() {
		var p RunPlanInfo
		var created, enabledAt, success string
		if err := prows.Scan(&p.Slug, &created, &enabledAt, &p.Enabled, &p.TimeoutSeconds, &success, &p.NextDue); err != nil {
			return RunList{}, fmt.Errorf("backups: read the plans: %w", err)
		}
		if p.Created, err = parseStamp(created); err == nil {
			p.LastSuccess, err = parseStamp(success)
		}
		if err == nil {
			p.EnabledAt, err = parseStamp(enabledAt)
		}
		if err != nil {
			return RunList{}, fmt.Errorf("backups: read plan %s: %w", p.Slug, err)
		}
		if on && p.Enabled && p.NextDue == "" {
			noDue = append(noDue, len(out.Plans))
		}
		out.Plans = append(out.Plans, p)
	}
	if err := prows.Err(); err != nil {
		return RunList{}, fmt.Errorf("backups: read the plans: %w", err)
	}
	_ = prows.Close()
	if len(noDue) == 0 {
		return out, nil
	}
	// A plan has no due time on record when it has not run since its timer was
	// turned on or its schedule changed, or when that run could not work one
	// out, and one whose timer never fires would never be overdue: it counts
	// from then, as its next record will. A time that cannot be worked out
	// stays empty, since failing the read would hold back every run of the
	// host.
	dctx, cancel := context.WithTimeout(ctx, noDueTimeout)
	defer cancel()
	d := RunDeps{DB: env.DB, Exec: env.Exec, Clock: env.Clock}
	for _, i := range noDue {
		slug := out.Plans[i].Slug
		p, err := loadPlan(dctx, q, slug)
		if err == nil && p != nil {
			out.Plans[i].NextDue, err = d.nextDueAfter(dctx, p, time.Time{}, false)
		}
		if err != nil {
			env.Log.Warn("backups: work out when a plan without a due time on record is due", "plan", slug, "error", err)
		}
	}
	return out, nil
}
