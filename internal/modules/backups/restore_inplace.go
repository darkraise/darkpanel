package backups

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/modules/databases"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// The kinds of a restore in place, and the outcomes of one that is under
// way: from its record on, and for a PostgreSQL database from the start of its
// load and from the end of one that brought the whole dump.
const (
	restoreKindFiles    = "files"
	restoreKindVolume   = "volume"
	restoreKindDatabase = "database"
	restoreRunning      = "running"
	restoreLoading      = "loading"
	restoreLoaded       = "loaded"
)

// composeKeyPrefix starts the lock key of a Compose project, and
// containerKeyPrefix that of a module's container outside any project.
const (
	composeKeyPrefix   = "compose:"
	containerKeyPrefix = "container:"
)

const restoreInplaceName = ID + ".restore.inplace"

// lstatPath and walkDir are seams for tests.
var (
	lstatPath = os.Lstat
	walkDir   = filepath.WalkDir
)

// shown is code, or unavailable for internal: the engine logs an internal
// error's detail and shows none, and a restore in place that failed must
// tell the operator what it left behind and where the way back is.
func shown(code errcode.Code) errcode.Code {
	if code == errcode.Internal {
		return errcode.Unavailable
	}
	return code
}

// RestoreInplaceInput is the input of backups.restore.inplace/v1.
type RestoreInplaceInput struct {
	Repo     string   `json:"repo" jsonschema:"minLength=1" jsonschema_description:"The destination id of the host's repository."`
	Snapshot string   `json:"snapshot" jsonschema:"pattern=^[0-9a-f]{8\\,64}$" jsonschema_description:"The snapshot's id."`
	Kind     string   `json:"kind" jsonschema:"enum=files,enum=volume,enum=database,enum=globals" jsonschema_description:"What the snapshot holds, and so what is overwritten: files at their paths, a Docker volume, a database of a managed instance, or an instance's users and grants (globals)."`
	Paths    []string `json:"paths,omitempty" jsonschema:"maxItems=100" jsonschema_description:"Kind files: the files and directories to restore, absolute; every path of the snapshot when empty."`
	NewName  string   `json:"newName,omitempty" jsonschema:"pattern=^[a-z_][a-z0-9_]{0\\,62}$" jsonschema_description:"Kind database: create a database of this name in the instance and load the dump into it, leaving the database it was taken of untouched; restored in place when omitted. An unconfirmed dump needs it, and it may then be the name of the dumped database, which the instance must not have."`
	// Superuser is what a person chooses; no restore falls back to it.
	Superuser bool `json:"superuser,omitempty" jsonschema_description:"Kind database, PostgreSQL only: run the dump with the superuser's rights instead of those of the users who own what it holds. Whoever made the dump or owned something in the database can then take over the whole instance. Needed only for a dump that is refused with backups.superuser_needed."`
}

// RestoredInplace is the result of a restore in place.
type RestoredInplace struct {
	Snapshot string   `json:"snapshot"`
	Kind     string   `json:"kind" jsonschema:"enum=files,enum=volume,enum=database,enum=globals"`
	Targets  []string `json:"targets" jsonschema_description:"What was overwritten: the paths, the volume's mount point, <instance>/<database>, or <instance> globals."`
	// PreRestoreSnapshot holds the targets as they were before the restore.
	PreRestoreSnapshot string `json:"preRestoreSnapshot,omitempty" jsonschema_description:"The snapshot taken of the targets before they were overwritten, to restore back from; absent when no target existed and for a database loaded into a new name."`
	// ViewsNotFilled do not fail a restore, since a new try would end alike.
	ViewsNotFilled []string `json:"viewsNotFilled,omitempty" jsonschema_description:"Kind database, PostgreSQL only: the materialized views that were restored without their rows, because their query failed."`
	// NoGrants gives none itself: only the instance's globals say whose they were.
	NoGrants string `json:"noGrants,omitempty" jsonschema_description:"Kind database, MySQL only: that no grant is for the database, so that only users with rights on all databases get in, and how to give one; absent when there is one."`
}

func (m module) restoreInplaceAction() core.ActionDef {
	return core.DefineTask[RestoreInplaceInput, RestoredInplace](core.ActionSpec{
		Name: restoreInplaceName, Version: 1, Class: core.ClassIrreversible, Side: core.SideAgent,
		Summary: "Restore a snapshot over what it was taken of: files at their paths, a Docker volume, whose containers are " +
			"stopped meanwhile, a database of a managed instance, or an instance's users and grants. A snapshot of the targets " +
			"is taken first. A database's dump can instead be loaded into a new database.",
		LockKeys: []string{RestoreLockKey}, LockKeyPrefixes: []string{composeKeyPrefix, containerKeyPrefix}, StepUp: true,
		MinScope: core.ScopeAdmin, ApplyTimeout: restoreTimeout,
		// The plan reads the snapshot, then asks the instance of a dump and
		// reads the start of that.
		AnswerTimeout: snapshotReadTimeout + instanceAskTimeout + dumpHeadTimeout,
	}, restoreInplace{m: m})
}

func (in RestoreInplaceInput) check() error {
	if err := (RestoreCopyInput{Snapshot: in.Snapshot, Paths: in.Paths}).check(); err != nil {
		return err
	}
	if in.NewName != "" && in.Kind != restoreKindDatabase {
		return invalid("/newName", "Only a database is restored into a new name")
	}
	if in.Superuser && in.Kind != restoreKindDatabase {
		return invalid("/superuser", onlyPostgres)
	}
	switch in.Kind {
	case restoreKindFiles:
		for i, p := range in.Paths {
			refused, err := refusedSource(p)
			if err != nil {
				return err
			}
			if refused {
				return fieldRefusal(errcode.BackupsSourceRefused, fmt.Sprintf("/paths/%d", i), p+" holds system or Darkpanel state and cannot be restored in place")
			}
		}
	case restoreKindVolume:
		if len(in.Paths) > 0 {
			return invalid("/paths", "A volume is restored whole; choose no paths")
		}
	case restoreKindDatabase, restoreKindGlobals:
		if len(in.Paths) > 0 {
			return invalid("/paths", "A database dump is loaded whole; choose no paths")
		}
	default:
		return invalid("/kind", "Choose files, volume, database or globals")
	}
	return nil
}

// inplaceTarget is what a restore in place overwrites, as the snapshot's
// tags and, for a volume, Docker name it.
type inplaceTarget struct {
	// slug is the plan the snapshot belongs to: the phrase the apply
	// repeats, and the restore-of: tag of the pre-restore snapshot.
	slug string
	// paths are what a files restore overwrites: the chosen paths, or the
	// snapshot's.
	paths []string
	// volume is the volume's name, recorded its mount point when the
	// snapshot was taken and mount its mount point now.
	volume, recorded, mount string
	// inst is the instance a database or globals restore writes into, newer
	// tells that it was made after the snapshot, source is the database the
	// dump was taken of, db the one it is loaded into and file the dump's path
	// in the snapshot.
	inst             databases.Instance
	newer            bool
	source, db, file string
}

// target reads what a restore of snap as in overwrites and refuses what no
// restore in place may touch.
func (h restoreInplace) target(ctx context.Context, env core.Env, docker *dockerapi.Client, snap resticSnapshot, in RestoreInplaceInput) (inplaceTarget, error) {
	short := shortID(snap.ID)
	t := inplaceTarget{slug: tagValue(snap.Tags, "plan:")}
	if slices.Contains(snap.Tags, "pre-restore") {
		t.slug = tagValue(snap.Tags, "restore-of:")
	}
	if !slugPattern.MatchString(t.slug) {
		return t, invalid("/snapshot", "snapshot "+short+" names no backup plan, so it cannot be restored in place; restore a copy of it")
	}
	want := in.Kind
	if ofInstance(in.Kind) {
		want = "db"
	}
	if kind := tagValue(snap.Tags, "kind:"); kind != want {
		return t, invalid("/kind", fmt.Sprintf("snapshot %s is of kind %q, not %s", short, kind, in.Kind))
	}
	switch in.Kind {
	case restoreKindDatabase, restoreKindGlobals:
		return h.database(ctx, env, t, snap, in)
	case restoreKindFiles:
		t.paths = in.Paths
		if len(t.paths) == 0 {
			t.paths = snap.Paths
		}
		if len(t.paths) == 0 {
			return t, invalid("/snapshot", "snapshot "+short+" names no path")
		}
		for _, p := range t.paths {
			refused, err := refusedSource(p)
			switch {
			case err != nil:
				return t, err
			case !filepath.IsAbs(p) || filepath.Clean(p) != p:
				return t, invalid("/snapshot", fmt.Sprintf("snapshot %s names the path %q, which is not understood", short, p))
			case refused:
				return t, errcode.New(errcode.BackupsSourceRefused, p+" holds system or Darkpanel state and cannot be restored in place")
			case strings.ContainsAny(p, resticPatternChars):
				return t, invalid("/paths", "snapshot "+short+" was taken of "+p+
					", which holds *, ?, [ or \\, so restic cannot be told to restore exactly it; choose paths in it or restore a copy")
			}
		}
	case restoreKindVolume:
		t.volume = tagValue(snap.Tags, "volume:")
		// The name comes from the repository and goes to Docker and into a
		// restic tag list, where a comma would start another tag.
		if !volumePattern.MatchString(t.volume) || len(snap.Paths) != 1 || !filepath.IsAbs(snap.Paths[0]) || filepath.Clean(snap.Paths[0]) != snap.Paths[0] {
			return t, invalid("/snapshot", "snapshot "+short+" is not understood as a volume's")
		}
		// An instance's data directory holds its superuser password and the
		// files of its engine. One from before the instance was made is of
		// another, whose password Darkpanel no longer has.
		inst, created, err := databases.VolumeInstance(ctx, env.DB, t.volume)
		switch {
		case err != nil:
			return t, err
		case inst != "" && snap.Time.Before(created):
			return t, invalid("/snapshot", fmt.Sprintf("volume %s holds the data of database instance %s, which was created after snapshot %s: "+
				"the old data has an earlier instance's superuser password, so Darkpanel could not use %s any more; "+
				"restore the dumps of its databases, or a copy of this snapshot", t.volume, inst, short, inst))
		}
		t.recorded = snap.Paths[0]
		mount, err := (&runner{d: RunDeps{Docker: docker}}).mountpoint(ctx, t.volume)
		if errors.Is(err, errNoVolume) {
			return t, errcode.New(errcode.NotFound, errcode.From(err).Detail+": create it under Docker, Volumes, or bring up the Compose project that declares it, then restore again")
		}
		if err != nil {
			return t, err
		}
		// The restore deletes what the snapshot does not hold, and no
		// snapshot holds the fixed excludes: a mount point above one of them
		// would lose it.
		excluded, err := hostForms(fixedExcludes)
		if err != nil {
			return t, err
		}
		for _, x := range excluded {
			if mount == "/" || x == mount || strings.HasPrefix(x, mount+"/") {
				return t, errcode.New(errcode.BackupsSourceRefused, fmt.Sprintf(
					"volume %s is the host directory %s, which holds %s; restoring it in place would delete what backups leave out", t.volume, mount, x))
			}
		}
		t.mount = mount
	}
	return t, nil
}

// above are the directories above paths. restic 0.20.0 restores what a
// snapshot has of them too, but it has nothing of / itself.
func above(paths []string) []string {
	var dirs []string
	for _, p := range paths {
		for dir := filepath.Dir(p); dir != "/"; dir = filepath.Dir(dir) {
			dirs = append(dirs, dir)
		}
	}
	slices.Sort(dirs)
	return slices.Compact(dirs)
}

// stoppable is usersOf for a restore of volume, refused while one of its
// containers cannot go down.
func stoppable(ctx context.Context, docker *dockerapi.Client, volume string) (volumeUse, error) {
	use, err := usersOf(ctx, docker, volume)
	if err == nil && use.cannot != "" {
		err = errcode.New(errcode.DockerInUse, "volume "+volume+" was not restored: "+use.cannot)
	}
	return use, err
}

// existingTargets are the paths the pre-restore snapshot reads: each target
// that exists on the host and, for one that does not, a file that stands
// where the snapshot has a directory above it, which restic replaces. A
// target below a symbolic link is refused: restic's restore replaces the
// link by a directory, hiding what the link leads to.
func existingTargets(targets []string) ([]string, error) {
	var out []string
	for _, p := range targets {
		at := p
		var info fs.FileInfo
		for {
			var err error
			if info, err = lstatPath(at); err == nil {
				break
			}
			if !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
				return nil, fmt.Errorf("backups: look at %s: %w", at, err)
			}
			if at == "/" {
				return nil, fmt.Errorf("backups: look at /: %w", err)
			}
			at = filepath.Dir(at)
		}
		// The target itself may be a link, which restic restores as one.
		above := at
		if at == p {
			above = filepath.Dir(p)
		}
		resolved, err := evalSymlinks(above)
		if err != nil {
			return nil, fmt.Errorf("backups: resolve %s: %w", above, err)
		}
		if resolved != above {
			return nil, invalid("/paths", fmt.Sprintf(
				"%s lies below a symbolic link on this host (%s leads to %s), which a restore in place would replace by a directory; restore a copy instead",
				p, above, resolved))
		}
		if (at == p || !info.IsDir()) && !slices.Contains(out, at) {
			out = append(out, at)
		}
	}
	return out, nil
}

// preRestore takes the snapshot a restore in place can be restored back
// from: targets as they are now, tagged pre-restore and restore-of:<slug>
// with no plan: tag, so no plan's keep rules touch it and a run forgets it
// after 30 days, and no run tag, so the recovery kit does not restore it.
// Anything short of a complete snapshot is an error, since the restore that
// follows overwrites what it should hold. wait is how long it waits for a lock of
// another host.
func preRestore(ctx context.Context, rc resticCtx, secrets []string, hostID, slug, kindTags string, targets []string, wait string) (string, error) {
	args := []string{"backup", "--json", "--tag", "darkpanel,pre-restore,restore-of:" + slug + "," + kindTags, "--host", hostID, "--retry-lock", wait}
	fixed, err := fixedExcludeArgs()
	if err != nil {
		return "", err
	}
	var out summaryWriter
	err = resticPipe(ctx, rc, nil, &out, slices.Concat(args, fixed, targets)...)
	sum, ok := out.summary()
	switch {
	case err != nil && ok && exitCode(err) == resticIncomplete:
		_, cause := failure(err, secrets)
		return "", errcode.New(errcode.Unavailable, fmt.Sprintf(
			"the pre-restore snapshot %s misses files restic could not read, so nothing was restored: %s", shortID(sum.SnapshotID), cause))
	case err != nil:
		e := errcode.From(resticFailure("take the pre-restore snapshot, so nothing was restored", err, secrets))
		return "", errcode.New(shown(e.Code), e.Detail)
	case !ok || !snapshotIDPattern.MatchString(sum.SnapshotID):
		return "", errcode.New(errcode.Unavailable, "restic ended the pre-restore snapshot without a summary, so nothing was restored")
	}
	return sum.SnapshotID, nil
}

type restoreInplace struct{ m module }

// open is the repository of in as restic reaches it, and its secrets.
func (h restoreInplace) open(ctx context.Context, env core.Env, in RestoreInplaceInput) (repoRow, resticCtx, []string, error) {
	repo, err := loadRepo(ctx, env.DB.Read(), in.Repo)
	if err != nil {
		return repo, resticCtx{}, nil, err
	}
	password, secret, err := opened(env, repo)
	if err != nil {
		return repo, resticCtx{}, nil, err
	}
	rc, err := newResticCtx(ctx, env, repo.Target, repo.Location, password, secret)
	return repo, rc, []string{password, secret, rc.env["AWS_ACCESS_KEY_ID"]}, err
}

// Plan reads the snapshot from the repository: its tags name the plan,
// which is the phrase unless a new database is made, and the volume, whose
// containers' keys the change takes.
func (h restoreInplace) Plan(ctx context.Context, env core.Env, in RestoreInplaceInput) (core.PlanOutcome, error) {
	if err := in.check(); err != nil {
		return core.PlanOutcome{}, err
	}
	rctx, cancel := context.WithTimeout(ctx, snapshotReadTimeout)
	defer cancel()
	repo, rc, secrets, err := h.open(rctx, env, in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	snap, err := findSnapshot(rctx, env, rc, repo, secrets, in.Snapshot)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	docker := newDocker()
	defer docker.Close()
	t, err := h.target(ctx, env, docker, snap, in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	from := "snapshot " + shortID(snap.ID) + " of " + snap.Time.UTC().Format(time.RFC3339)
	var diff, whose []core.DiffLine
	if snap.Host != env.HostID {
		whose = append(whose, core.DiffLine{Op: "~", Text: "snapshot " + shortID(snap.ID) +
			" is of another host, or of this one before it was enrolled anew: its host id is " + snap.Host})
	}
	if slices.Contains(snap.Tags, "pre-restore") {
		whose = append(whose, core.DiffLine{Op: "~", Text: "snapshot " + shortID(snap.ID) +
			" is a pre-restore one: it holds the state just before an earlier restore, and is no backup of plan " + t.slug})
	}
	var keys []string
	pre, state := true, ""
	switch in.Kind {
	case restoreKindDatabase, restoreKindGlobals:
		keys = []string{composeKeyPrefix + t.inst.Container}
		if api := instanceExecer(docker); isPostgres(in, t.inst) {
			diff, pre, state, err = h.planPostgres(ctx, env, docker, api, rc, secrets, snap, t, in, from)
		} else {
			diff, pre, state, err = planDatabase(ctx, api, t, in, snap, from, secrets)
		}
		if err != nil {
			return core.PlanOutcome{}, err
		}
	case restoreKindFiles:
		if _, err := existingTargets(t.paths); err != nil {
			return core.PlanOutcome{}, err
		}
		for _, p := range t.paths {
			diff = append(diff, core.DiffLine{Op: "~", Text: p + " is overwritten with its state in " + from + ", its owner and mode included"})
		}
		if dirs := above(t.paths); len(dirs) > 0 {
			diff = append(diff, core.DiffLine{Op: "~", Text: "the directories above also get the owner, mode and times that the snapshot has for them: " +
				strings.Join(dirs, ", ")})
		}
		diff = append(diff, core.DiffLine{Op: " ", Text: "files and directories that the snapshot does not hold stay as they are"})
		if snap.Incomplete {
			diff = append(diff, incompleteLine(" ", snap.ID, in.Kind, snap.Unread, "those stay as they are on this host"))
		}
		lines, running := goingOn(ctx, env, docker, t.paths, nil)
		diff, state = append(diff, lines...), strings.Join(running, "\n")
	case restoreKindVolume:
		use, err := stoppable(ctx, docker, t.volume)
		if err != nil {
			return core.PlanOutcome{}, err
		}
		lines, running := goingOn(ctx, env, docker, []string{t.mount}, use.stop)
		keys, state = use.keys, strings.Join(slices.Concat(ids(use.stop), []string{""}, running), "\n")
		diff = append(diff, core.DiffLine{Op: "~", Text: fmt.Sprintf(
			"volume %s (%s) becomes what %s holds, the owner and mode of its directory included; files that the snapshot does not hold are deleted",
			t.volume, t.mount, from)})
		if snap.Incomplete {
			diff = append(diff, incompleteLine("-", snap.ID, in.Kind, snap.Unread, "files that it lacks are deleted from the volume, and only the pre-restore snapshot has them then"))
		}
		if len(use.stop) > 0 {
			diff = append(diff, core.DiffLine{Op: "~", Text: "the running containers that use the volume are stopped meanwhile and started again: " + named(use.stop)})
		}
		diff = append(diff, lines...)
	}
	if !ofInstance(in.Kind) {
		diff = append(diff, core.DiffLine{Op: "~", Text: "a symbolic link on this host where the snapshot has a directory is replaced by that directory; " +
			"what it leads to stays as it is, and the pre-restore snapshot holds only the link"})
	}
	if pre {
		diff = append(diff, core.DiffLine{Op: "+", Text: "a pre-restore snapshot of what is overwritten, kept 30 days, to restore back from"})
	}
	busy, err := runningPlans(ctx, env)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	for _, slug := range busy {
		diff = append(diff, core.DiffLine{Op: " ", Text: fmt.Sprintf(
			"backup plan %s is running; the restore waits up to %s for it and fails when it has not ended by then", slug, h.m.d.lockWait)})
	}
	return core.PlanOutcome{
		Diff: append(whose, diff...), Guards: []core.Guard{}, Confirmation: cmp.Or(in.NewName, t.slug), LockKeys: keys,
		StateHash: stateHash(repo, snap, t, in, keys, state),
	}, nil
}

// stateHash is the state hash of a plan, from which the task tells whether its
// own look at the host still finds what was confirmed.
func stateHash(repo repoRow, snap resticSnapshot, t inplaceTarget, in RestoreInplaceInput, keys []string, state string) string {
	return digest("restore in place", repo.Location, snap.ID, in.Kind, strings.Join(in.Paths, "\n"), t.mount,
		strings.Join(keys, "\n"), in.NewName, state)
}

// Task restores under the host's backup lock. Every refusal before a
// container is stopped or the pre-restore snapshot is taken is Definite.
func (h restoreInplace) Task(ctx context.Context, env core.Env, in RestoreInplaceInput) (RestoredInplace, error) {
	if err := in.check(); err != nil {
		return RestoredInplace{}, core.Definite(err)
	}
	if !restoreIDPattern.MatchString(env.ChangeID) {
		return RestoredInplace{}, core.Definite(fmt.Errorf("backups: change id %q cannot name a restore", env.ChangeID))
	}
	if env.HostID == "" {
		return RestoredInplace{}, core.Definite(errcode.New(errcode.Internal,
			"this agent is not enrolled, so it has no host id to tag the pre-restore snapshot with"))
	}
	repo, rc, secrets, err := h.open(ctx, env, in)
	if err != nil {
		return RestoredInplace{}, core.Definite(err)
	}
	var unit string
	if rc.sftp != nil || in.Kind == restoreKindVolume {
		// The task unit's own runtime directory holds the SFTP key while the
		// unit runs, and names the unit in the stop-state file.
		dir, err := core.TaskRuntimeDir()
		if err != nil {
			return RestoredInplace{}, core.Definite(err)
		}
		unit = filepath.Base(dir) + ".service"
		if rc.sftp != nil {
			rc.runtime = dir
		}
	}
	docker := newDocker()
	defer docker.Close()
	var out RestoredInplace
	err = withHostLock(ctx, h.m.d.lockWait, func() error {
		if err := ownKeys(ctx, env); err != nil {
			return core.Definite(err)
		}
		unlockStale(ctx, rc, env.Clock.Now(), secrets)
		snap, err := findSnapshot(ctx, env, rc, repo, secrets, in.Snapshot)
		if err != nil {
			return core.Definite(err)
		}
		t, err := h.target(ctx, env, docker, snap, in)
		if err != nil {
			return core.Definite(err)
		}
		run := inplaceRun{h: h, env: env, repo: repo, rc: rc, secrets: secrets, snap: snap, t: t, in: in}
		if ofInstance(in.Kind) {
			awaitEngine(ctx, docker, env.Clock, t.inst.Container)
		}
		switch in.Kind {
		case restoreKindVolume:
			out, err = run.volume(ctx, docker, unit)
		case restoreKindDatabase:
			out, err = run.database(ctx, docker, instanceExecer(docker))
		case restoreKindGlobals:
			out, err = run.globals(ctx, instanceExecer(docker))
		default:
			out, err = run.files(ctx)
		}
		return err
	})
	if err != nil {
		return RestoredInplace{}, err
	}
	return out, nil
}

// ownKeys waits until the change holds every key its plan resolved.
// The runs it waited for borrowed those they needed, and one that was killed
// has not given them back while its unit's stop step, or the agent, is yet
// to start the containers it stopped, though the host lock is free by then.
func ownKeys(ctx context.Context, env core.Env) error {
	keys, err := lifecycle.ChangeLockKeys(ctx, env.DB, env.ChangeID)
	if err != nil {
		return err
	}
	for _, key := range keys {
		if err := retryKey(ctx, env.Clock, key+" is held by a backup run that ended before it started its containers again, so nothing was restored",
			func() (bool, error) { return lifecycle.HoldLockKey(ctx, env.DB, key, env.ChangeID) }); err != nil {
			return err
		}
	}
	return nil
}

// inplaceRun is one restore in place under the host lock.
type inplaceRun struct {
	h       restoreInplace
	env     core.Env
	repo    repoRow
	rc      resticCtx
	secrets []string
	snap    resticSnapshot
	t       inplaceTarget
	in      RestoreInplaceInput
}

func (r inplaceRun) files(ctx context.Context) (RestoredInplace, error) {
	existing, err := existingTargets(r.t.paths)
	if err != nil {
		return RestoredInplace{}, core.Definite(err)
	}
	if err := r.refusedInSnapshot(ctx); err != nil {
		return RestoredInplace{}, core.Definite(err)
	}
	size, _, err := r.checkRoom(ctx, r.t.paths, func(p string) string { return p })
	if err != nil {
		return RestoredInplace{}, core.Definite(err)
	}
	out := RestoredInplace{Snapshot: r.snap.ID, Kind: r.in.Kind, Targets: slices.Clone(r.t.paths)}
	pre, begun, err := r.earlier(ctx, "/")
	switch {
	case err != nil:
		return RestoredInplace{}, core.Definite(err)
	case begun:
		out.PreRestoreSnapshot = pre
	case len(existing) > 0:
		if out.PreRestoreSnapshot, err = preRestore(ctx, r.rc, r.secrets, r.env.HostID, r.t.slug, "kind:files", existing, lockWait); err != nil {
			return RestoredInplace{}, err
		}
	}
	// restic restores exactly the paths that were checked and snapshotted:
	// a snapshot can hold more than the paths it declares.
	args := []string{"restore", r.snap.ID, "--target", "/"}
	for _, p := range r.t.paths {
		args = append(args, "--include", p)
	}
	return out, r.restore(ctx, out, "/", size, r.resticRestore(args))
}

// checkRoom answers the size of the files at or below paths of the snapshot,
// each of which the restore puts where place says, and the first of paths
// itself as the snapshot has it. It refuses a chosen path that the snapshot
// does not hold, a path of the host at which restic would hang and, with
// backups.no_space, a restore that needs more room on a file system than that
// has. What a volume's snapshot lacks restic deletes last, so it makes no room.
func (r inplaceRun) checkRoom(ctx context.Context, paths []string, place func(string) string) (size int64, top resticNode, err error) {
	need := newRoom()
	size, err = listNodes(ctx, r.rc, r.secrets, r.snap.ID, paths, r.in.Paths, func(n resticNode) error {
		if n.Path == paths[0] {
			top = n
		}
		return need.add(place(n.Path), n)
	})
	if err != nil {
		return 0, top, err
	}
	return size, top, need.check(r.h.m.d.free)
}

// maxAsked is how many paths lookAgain asks restic about one by one.
const maxAsked = 100

// lookAgain repeats checkRoom for a volume whose containers have stopped, since
// one of them can have made a FIFO where the snapshot has a file after the
// first look. It asks restic only about those that the volume has now, when
// they are few: the whole listing can take minutes.
func (r inplaceRun) lookAgain(ctx context.Context, place func(string) string) error {
	var found []string
	err := walkDir(r.t.mount, func(p string, d fs.DirEntry, err error) error {
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil
		case err != nil:
			return err
		case d.Type()&notOpened == 0:
			return nil
		}
		// The runner takes no control character: what has one in its path is
		// asked for with the directory above.
		for hasControl(p) {
			p = filepath.Dir(p)
		}
		found = append(found, r.t.recorded+strings.TrimPrefix(p, r.t.mount))
		return nil
	})
	if err != nil {
		return errcode.New(errcode.Unavailable, fmt.Sprintf("volume %s could not be looked through, so nothing was restored: %v", r.t.volume, err))
	}
	slices.Sort(found)
	switch found = slices.Compact(found); {
	case len(found) == 0:
		return nil
	case len(found) > maxAsked:
		found = []string{r.t.recorded}
	}
	if _, _, err := r.checkRoom(ctx, found, place); err != nil {
		e := errcode.From(err)
		return errcode.New(shown(e.Code), cmp.Or(e.Detail, err.Error()))
	}
	return nil
}

// openDir opens the directory dir for giveDir, before the restore begins. The
// path is a resolved one, so no part of it may be a link: whoever can write
// above dir could have put it there to have a directory elsewhere given away.
func openDir(dir string) (*os.File, error) {
	fd, err := unix.Openat2(unix.AT_FDCWD, dir, &unix.OpenHow{
		Flags: unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS,
	})
	if err != nil {
		return nil, errcode.New(errcode.Unavailable, fmt.Sprintf(
			"the volume's directory %s could not be opened, no part of whose path may be a link, so nothing was restored: %v", dir, err))
	}
	return os.NewFile(uintptr(fd), dir), nil
}

// giveDir gives dir the owner, mode and modification time of node n, by its
// descriptor alone, when its path still leads to it. Else the restore went to
// another directory.
func giveDir(dir *os.File, n resticNode) error {
	was, err := dir.Stat()
	if err != nil {
		return err
	}
	switch is, err := os.Stat(dir.Name()); {
	case err != nil:
		return err
	case !os.SameFile(was, is):
		return fmt.Errorf("another directory took the place of %s during the restore", dir.Name())
	}
	if err := dir.Chown(n.UID, n.GID); err != nil {
		return err
	}
	// After the owner, whose change can clear bits of the mode.
	if err := dir.Chmod(n.Mode); err != nil {
		return err
	}
	times := []unix.Timespec{{Nsec: unix.UTIME_OMIT}, unix.NsecToTimespec(n.ModTime.UnixNano())}
	return unix.UtimesNanoAt(int(dir.Fd()), ".", times, 0)
}

// resticRestore is a restore that restic runs with args.
func (r inplaceRun) resticRestore(args []string) func(context.Context) error {
	return func(ctx context.Context) error {
		if err := resticPipe(ctx, r.rc, nil, io.Discard, args...); err != nil {
			return resticFailure("restore the snapshot", err, r.secrets)
		}
		return nil
	}
}

// earlier reports whether an earlier attempt of this change began to
// overwrite target, and the pre-restore snapshot it recorded. That snapshot
// holds the target as it was before the change; one taken now would hold it
// half-restored, so a later attempt takes none and keeps the recorded one.
// A record of another snapshot or target is not this restore's way back,
// and the attempt stops.
func (r inplaceRun) earlier(ctx context.Context, target string) (pre string, begun bool, err error) {
	var snapshot, recorded string
	err = r.env.DB.Read().QueryRowContext(ctx,
		`SELECT snapshot, target, pre_restore_snapshot FROM backups_restores WHERE id = ? AND kind != '`+restoreKindCopy+`'`,
		r.env.ChangeID).Scan(&snapshot, &recorded, &pre)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", false, nil
	case err != nil:
		return "", false, fmt.Errorf("backups: read restore %s: %w", r.env.ChangeID, err)
	case snapshot != r.snap.ID || recorded != target:
		return "", false, errcode.New(errcode.Unavailable, fmt.Sprintf(
			"an earlier attempt of this restore began to restore snapshot %s over %s, and this one would restore %s over %s, so nothing more was restored",
			shortID(snapshot), recorded, shortID(r.snap.ID), target))
	}
	return pre, true, nil
}

// refusedInSnapshot refuses a snapshot that holds anything in a refused
// root below a target. Every Darkpanel run excludes the refused roots where
// they are on its host at the time, so only a snapshot that something else
// wrote to the repository, or one from before a root moved, holds one, and
// restoring it would overwrite Darkpanel's or the system's own state.
func (r inplaceRun) refusedInSnapshot(ctx context.Context) error {
	roots, err := hostForms(RefusedRoots)
	if err != nil {
		return err
	}
	for _, root := range roots {
		if !slices.ContainsFunc(r.t.paths, func(p string) bool { return p == "/" || strings.HasPrefix(root, p+"/") }) {
			continue
		}
		held := false
		out := &lineOutput{line: func(line []byte) error {
			var n resticNode
			if len(bytes.TrimSpace(line)) == 0 {
				return nil
			}
			if err := json.Unmarshal(line, &n); err != nil {
				return errors.New("backups: restic's listing is not understood")
			}
			if (n.StructType == "node" || n.MessageType == "node") && (n.Path == root || strings.HasPrefix(n.Path, root+"/")) {
				held = true
			}
			return nil
		}}
		// restic lists nothing, and exits 0, for a path the snapshot lacks.
		if err := resticPipe(ctx, r.rc, nil, out, "ls", "--no-lock", "--json", r.snap.ID, root); err != nil {
			return resticFailure("look for "+root+" in the snapshot", err, r.secrets)
		}
		if err := out.end(); err != nil {
			return err
		}
		if held {
			return errcode.New(errcode.BackupsSourceRefused, fmt.Sprintf(
				"snapshot %s holds %s, which no restore in place may overwrite; choose paths outside it or restore a copy",
				shortID(r.snap.ID), root))
		}
	}
	return nil
}

// stopStateFile is the stop-state file of the restore that change id makes.
func stopStateFile(id string) string { return "restore-" + id + ".restore-stopped" }

// volume stops the volume's running containers, listed in the restore's
// stop-state file before the first stop, takes the pre-restore snapshot,
// restores, and starts them again whatever happened in between. A container
// that does not go down or will not start stays in the file, for the agent's
// reconcile.
func (r inplaceRun) volume(ctx context.Context, docker *dockerapi.Client, unit string) (RestoredInplace, error) {
	env, t := r.env, r.t
	tree, err := openStateTree()
	if err != nil {
		return RestoredInplace{}, core.Definite(err)
	}
	d := RunDeps{DB: env.DB, Docker: docker, Clock: env.Clock}
	file := stopStateFile(env.ChangeID)
	// An earlier attempt of this change that was cut off left its containers
	// in the file: they run again before this attempt lists and overwrites.
	if left, ok, err := readStopState(tree, file); err != nil {
		return RestoredInplace{}, core.Definite(err)
	} else if ok {
		if _, err := putBackNow(ctx, d, tree, file, left); err != nil {
			return RestoredInplace{}, core.Definite(fmt.Errorf(
				"backups: containers an earlier attempt of this restore stopped did not start again, so nothing was restored: %w", err))
		}
	}
	pre, begun, err := r.earlier(ctx, t.mount)
	if err != nil {
		return RestoredInplace{}, core.Definite(err)
	}
	onHost := func(p string) string { return t.mount + strings.TrimPrefix(p, t.recorded) }
	size, top, err := r.checkRoom(ctx, []string{t.recorded}, onHost)
	if err != nil {
		return RestoredInplace{}, core.Definite(err)
	}
	var dir *os.File
	if top.Mode.IsDir() {
		if dir, err = openDir(t.mount); err != nil {
			return RestoredInplace{}, core.Definite(err)
		}
		defer func() { _ = dir.Close() }()
	}
	if err := awaitRepository(ctx, r.rc); err != nil {
		return RestoredInplace{}, core.Definite(resticFailure("reach the repository, so nothing was restored", err, r.secrets))
	}
	// Listed last: the checks before can take minutes, and a container that is
	// stopped by hand meanwhile is not one to start again.
	use, err := stoppable(ctx, docker, t.volume)
	if err != nil {
		return RestoredInplace{}, core.Definite(err)
	}
	// The change holds the keys its plan resolved; a container that has begun
	// to use the volume since may be one whose key it does not hold.
	stored, err := lifecycle.ChangeLockKeys(ctx, env.DB, env.ChangeID)
	if err != nil {
		return RestoredInplace{}, core.Definite(err)
	}
	stored = slices.DeleteFunc(stored, func(k string) bool {
		return !strings.HasPrefix(k, composeKeyPrefix) && !strings.HasPrefix(k, containerKeyPrefix)
	})
	if !slices.Equal(stored, use.keys) {
		return RestoredInplace{}, core.Definite(errcode.New(errcode.PlanStateChanged, fmt.Sprintf(
			"other containers use volume %s than when the plan was made (then %s, now %s); plan again",
			t.volume, projectNames(stored), projectNames(use.keys))))
	}
	st := stopState{Unit: unit, Volume: t.volume, Containers: ids(use.stop)}
	if err := writeStopState(tree, file, st); err != nil {
		return RestoredInplace{}, core.Definite(err)
	}
	out := RestoredInplace{Snapshot: r.snap.ID, Kind: r.in.Kind, Targets: []string{t.mount}}
	err = func() error {
		for _, c := range use.down() {
			if err := stopListed(ctx, docker, tree, file, &st, c.ID); err != nil {
				return engine.Failed("container "+c.name()+" did not stop, so nothing was restored", err)
			}
		}
		quiet := watch{docker: docker, volume: t.volume}
		untouched := "volume " + t.volume + " was not restored"
		if err := quiet.look(ctx, untouched); err != nil {
			return err
		}
		if !begun {
			var err error
			if pre, err = preRestore(ctx, r.rc, r.secrets, env.HostID, t.slug, "kind:volume,volume:"+t.volume, []string{t.mount}, lockWaitDown); err != nil {
				return err
			}
		}
		out.PreRestoreSnapshot = pre
		if err := r.lookAgain(ctx, onHost); err != nil {
			return err
		}
		// The snapshot before can have taken hours.
		if err := quiet.look(ctx, untouched); err != nil {
			return err
		}
		overwrite := r.resticRestore([]string{"restore", r.snap.ID + ":" + t.recorded, "--target", t.mount, "--delete"})
		return r.restore(ctx, out, t.mount, size, func(ctx context.Context) error {
			if err := overwrite(ctx); err != nil {
				return err
			}
			if dir != nil {
				// restic leaves the target of <id>:<path> itself as it finds it,
				// and a volume made anew is root's.
				if err := giveDir(dir, top); err != nil {
					return fmt.Errorf("backups: the volume's directory did not get the owner and mode it has in the snapshot: %w", err)
				}
			}
			return quiet.look(ctx, "volume "+t.volume+" may not be as the snapshot holds it")
		})
	}()
	gone, backErr := putBackNow(ctx, d, tree, file, st)
	if backErr == nil && len(gone) > 0 {
		backErr = errors.New(use.missing(gone))
	}
	if backErr != nil {
		msg := "the containers of volume " + t.volume + " did not start again: " + cmp.Or(errcode.From(backErr).Detail, backErr.Error())
		if out.PreRestoreSnapshot != "" {
			msg += "; snapshot " + out.PreRestoreSnapshot + " holds the volume as it was before the restore"
		}
		if err != nil {
			detail := errcode.From(err).Detail
			if detail == "" {
				detail = err.Error()
			}
			msg = detail + "; " + msg
		}
		return RestoredInplace{}, errcode.New(engine.Quoting(engine.Quoting(errcode.Unavailable, err), backErr), msg)
	}
	return out, err
}

// projectNames names the projects and containers of lock keys for a message.
func projectNames(keys []string) string {
	if len(keys) == 0 {
		return "none"
	}
	names := make([]string, len(keys))
	for i, k := range keys {
		_, names[i], _ = strings.Cut(k, ":")
	}
	return strings.Join(names, ", ")
}

// toldError is the failure of a restore whose text says itself what is left
// of the target. refused is what of a dump PostgreSQL refused for want of
// rights, and rights what the users of the database have to get back, "" for
// nothing.
type toldError struct {
	err             *errcode.Error
	refused, rights string
}

func (e *toldError) Error() string { return e.err.Error() }
func (e *toldError) Unwrap() error { return e.err }

// restore records the restore, with its pre-restore snapshot, before
// overwrite writes the first byte, so a restore that is cut off still leaves
// the way back on record; then runs overwrite and records how it ended.
func (r inplaceRun) restore(ctx context.Context, out RestoredInplace, target string, size int64, overwrite func(context.Context) error) error {
	env := r.env
	paths, err := json.Marshal(append([]string{}, r.in.Paths...))
	if err != nil {
		return fmt.Errorf("backups: encode the paths of restore %s: %w", env.ChangeID, err)
	}
	if err := env.DB.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO backups_restores (id, change_id, kind, snapshot, target, path, size_bytes,
			pre_restore_snapshot, outcome, superuser, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			env.ChangeID, env.ChangeID, out.Kind, out.Snapshot, target, string(paths), size, out.PreRestoreSnapshot, restoreRunning,
			r.in.Superuser, env.Clock.Now().UTC().Truncate(time.Second).Format(timeFormat))
		return err
	}); err != nil {
		return fmt.Errorf("backups: record restore %s, so nothing was restored: %w", env.ChangeID, err)
	}
	restoreErr := overwrite(ctx)
	outcome, refused, rights := RunSucceeded, "", ""
	if restoreErr != nil {
		outcome = RunFailed
	}
	var told *toldError
	if errors.As(restoreErr, &told) {
		refused, rights = told.refused, told.rights
	}
	// The outcome is recorded even when the task's context has ended.
	bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	recErr := env.DB.Write(bg, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(bg, `UPDATE backups_restores SET outcome = ?, refused = ?, rights = ? WHERE id = ?`, outcome, refused, rights, env.ChangeID)
		return err
	})
	if restoreErr != nil {
		e := errcode.From(restoreErr)
		detail := e.Detail
		if detail == "" {
			detail = restoreErr.Error()
		}
		switch {
		case told == nil:
			detail += "; " + mayBePartly(strings.Join(out.Targets, ", "), out.PreRestoreSnapshot)
		case out.PreRestoreSnapshot != "":
			detail += "; " + wayBack(out.PreRestoreSnapshot)
		}
		return errcode.New(engine.Quoting(shown(e.Code), restoreErr), detail)
	}
	if recErr != nil {
		return fmt.Errorf("backups: record the outcome of restore %s: %w", env.ChangeID, recErr)
	}
	return nil
}

// mayBePartly says what a restore that failed on its way left of target.
func mayBePartly(target, preRestoreSnapshot string) string {
	msg := target + " may be partly restored"
	if preRestoreSnapshot != "" {
		msg += ", and " + wayBack(preRestoreSnapshot)
	}
	return msg
}

func wayBack(preRestoreSnapshot string) string {
	return "snapshot " + preRestoreSnapshot + " holds what was there before"
}

// Verify finds the restore by its change, so it also holds for recovery's
// zero output; a volume's containers must have been started again.
func (h restoreInplace) Verify(ctx context.Context, env core.Env, _ RestoreInplaceInput, _ RestoredInplace) error {
	var outcome string
	err := env.DB.Read().QueryRowContext(ctx, `SELECT outcome FROM backups_restores WHERE id = ? AND kind != '`+restoreKindCopy+`'`, env.ChangeID).Scan(&outcome)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("backups: restore %s is not recorded", env.ChangeID)
	case err != nil:
		return fmt.Errorf("backups: read restore %s: %w", env.ChangeID, err)
	case outcome != RunSucceeded:
		return fmt.Errorf("backups: restore %s is recorded as %s", env.ChangeID, outcome)
	}
	tree, err := openStateTree()
	if err != nil {
		return err
	}
	if _, left, err := readStopState(tree, stopStateFile(env.ChangeID)); err != nil {
		return err
	} else if left {
		return fmt.Errorf("backups: containers stopped for restore %s have not started again", env.ChangeID)
	}
	return nil
}
