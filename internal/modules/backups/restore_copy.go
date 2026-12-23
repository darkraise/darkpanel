package backups

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/backups/controller"
)

// RestoreLockKey is held by every restore and by the deletion of a restored
// copy, so one of them runs on a host at a time.
const RestoreLockKey = ID + ":restore"

const (
	restoreTimeout       = 24 * time.Hour
	restoreDeleteTimeout = 10 * time.Minute
	// restoreReserve is the free space a side-by-side restore leaves.
	restoreReserve      = 1 << 30
	maxRestorePaths     = 100
	restoreEffectPrefix = ID + ".restore:"
	restoreKindCopy     = "copy"
	// maxStatsOutput is the most restic stats --json may write.
	maxStatsOutput = 1 << 20
)

// restoreIDPattern is a restore's id: the id of the change that made it.
var restoreIDPattern = regexp.MustCompile(`^[0-9A-HJKMNP-TV-Z]{26}$`)

// RestoreCopyInput is the input of backups.restore.copy/v1.
type RestoreCopyInput struct {
	Repo     string   `json:"repo" jsonschema:"minLength=1" jsonschema_description:"The destination id of the host's repository."`
	Snapshot string   `json:"snapshot" jsonschema:"pattern=^[0-9a-f]{8\\,64}$" jsonschema_description:"The snapshot's id."`
	Paths    []string `json:"paths,omitempty" jsonschema:"maxItems=100" jsonschema_description:"The files and directories to restore, absolute; the whole snapshot when empty."`
}

// RestoredCopy is a snapshot, or chosen paths of it, restored side by side.
type RestoredCopy struct {
	ID       string   `json:"id" jsonschema_description:"The restore's id, which backups.restore.delete asks for as its phrase."`
	Snapshot string   `json:"snapshot"`
	Paths    []string `json:"paths" jsonschema_description:"The paths that were chosen; empty for the whole snapshot."`
	// Path is the copy on the host: the restore's directory, or a database
	// snapshot's dump file in it.
	Path      string    `json:"path"`
	Size      int64     `json:"size" jsonschema_description:"The bytes of the files restored, as restic counted them before the restore."`
	CreatedAt time.Time `json:"createdAt"`
}

// RestoreList is the output of backups.restore.list/v1, newest first.
type RestoreList struct {
	Restores []RestoredCopy `json:"restores"`
}

// RestoreDeleteInput is the input of backups.restore.delete/v1.
type RestoreDeleteInput struct {
	ID string `json:"id" jsonschema:"minLength=1" jsonschema_description:"The restore's id."`
}

func (m module) restoreActions() []core.ActionDef {
	return []core.ActionDef{
		core.DefineTask[RestoreCopyInput, RestoredCopy](core.ActionSpec{
			Name: ID + ".restore.copy", Version: 1, Class: core.ClassCompensable, Side: core.SideAgent,
			Summary: "Restore a snapshot, or chosen paths of it, into a new directory under " + RestoresDir +
				"; a database snapshot is restored as its dump file.",
			LockKeys: []string{RestoreLockKey}, MinScope: core.ScopeAdmin, ApplyTimeout: restoreTimeout,
		}, restoreCopy{m: m}),
		core.DefineMutating[RestoreDeleteInput, RestoredCopy](core.ActionSpec{
			Name: ID + ".restore.delete", Version: 1, Class: core.ClassIrreversible, Side: core.SideAgent,
			Summary:  "Delete a restored copy and its directory.",
			LockKeys: []string{RestoreLockKey}, MinScope: core.ScopeAdmin, ApplyTimeout: restoreDeleteTimeout, LongRunning: true,
		}, restoreDelete{m: m}),
		core.DefineRead[controller.NoInput, RestoreList](core.ActionSpec{
			Name: ID + ".restore.list", Version: 1, Side: core.SideAgent, MinScope: core.ScopeRead,
			Summary: "List the copies restored side by side that are still on this host.",
		}, restoreList{}),
		m.restoreInplaceAction(),
	}
}

// freeBytes is the space an unprivileged write may still use on the file
// system of dir.
func freeBytes(dir string) (uint64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return 0, fmt.Errorf("backups: read the free space of %s: %w", dir, err)
	}
	return st.Bavail * uint64(st.Bsize), nil //nolint:gosec // G115: a block size is positive
}

// withHostLock runs fn while holding the host's backup lock, which it waits
// for at most wait. When the lock cannot be taken fn does not run, and the
// error, backups.busy for a lock still held, is Definite: nothing changed.
func withHostLock(ctx context.Context, wait time.Duration, fn func() error) error {
	release, err := HostLock(ctx, wait)
	if err != nil {
		return core.Definite(err)
	}
	defer release()
	return fn()
}

func (in RestoreCopyInput) check() error {
	switch {
	case !snapshotIDPattern.MatchString(in.Snapshot):
		return invalid("/snapshot", "the snapshot id is not one restic gives")
	case len(in.Paths) > maxRestorePaths:
		return invalid("/paths", fmt.Sprintf("Choose at most %d paths, or restore the whole snapshot", maxRestorePaths))
	}
	for i, p := range in.Paths {
		at := fmt.Sprintf("/paths/%d", i)
		switch {
		case !strings.HasPrefix(p, "/") || path.Clean(p) != p || len(p) > maxLsPath || hasControl(p):
			return invalid(at, "the path must be absolute, with no . or .. segment")
		case strings.ContainsAny(p, resticPatternChars):
			return invalid(at, p+" holds *, ?, [ or \\, which restic reads as a pattern; choose the directory that holds it")
		case slices.Contains(in.Paths[:i], p):
			return invalid(at, p+" is chosen twice")
		}
	}
	return nil
}

// resticPatternChars make restic read a restore's --include value as a
// pattern, where its ls reads the same value as a literal path: a chosen
// path holding one would be sized as one thing and restored as another.
const resticPatternChars = `*?[\`

func shortID(id string) string { return id[:min(len(id), 8)] }

// restoreDoc is a restored copy's effect state: its directory, or null while
// there is none. It does not say whether the copy is whole, so what a
// cut-off restore left counts as made, which frees the restore's lock and
// lets its undo delete it.
func restoreDoc(dir string) core.StateDoc {
	if dir == "" {
		return core.StateDoc{State: json.RawMessage("null")}
	}
	b, _ := json.Marshal(map[string]string{"directory": dir}) // always marshals
	return core.StateDoc{State: b}
}

// loadRestore is the record of the restored copy id, nil when there is
// none.
func loadRestore(ctx context.Context, q querier, id string) (*RestoredCopy, error) {
	list, err := queryRestores(ctx, q, ` AND id = ?`, id)
	if err != nil || len(list) == 0 {
		return nil, err
	}
	return &list[0], nil
}

func queryRestores(ctx context.Context, q querier, where string, args ...any) ([]RestoredCopy, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, snapshot, target, path, size_bytes, created_at FROM backups_restores
		WHERE kind = '`+restoreKindCopy+`'`+where+` ORDER BY created_at DESC, id DESC`, args...)
	if err != nil {
		return nil, fmt.Errorf("backups: read the restores: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []RestoredCopy{}
	for rows.Next() {
		var r RestoredCopy
		var paths, created string
		if err := rows.Scan(&r.ID, &r.Snapshot, &r.Path, &paths, &r.Size, &created); err != nil {
			return nil, fmt.Errorf("backups: read the restores: %w", err)
		}
		if err := json.Unmarshal([]byte(paths), &r.Paths); err != nil {
			return nil, fmt.Errorf("backups: read restore %s: %w", r.ID, err)
		}
		if r.CreatedAt, err = time.Parse(timeFormat, created); err != nil {
			return nil, fmt.Errorf("backups: read restore %s: %w", r.ID, err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// restoreDir reports whether the directory of restore id exists in the
// restores tree.
func (m module) restoreDir(env core.Env, id string) (bool, error) {
	tree, err := env.Files.Tree(m.d.restoresDir)
	if err != nil {
		return false, err
	}
	_, err = tree.Stat(id)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("backups: look for restore %s: %w", id, err)
	}
	return true, nil
}

// removeRestore deletes the directory of restore id, then its record: a
// record without a directory can still be deleted, and a directory without
// a record would be listed nowhere.
func (m module) removeRestore(ctx context.Context, env core.Env, id string) error {
	tree, err := env.Files.Tree(m.d.restoresDir)
	if err != nil {
		return err
	}
	if err := tree.RemoveAll(id); err != nil {
		return fmt.Errorf("backups: remove restore %s: %w", id, err)
	}
	return env.DB.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM backups_restores WHERE id = ? AND kind = '`+restoreKindCopy+`'`, id)
		return err
	})
}

// runningPlans are the plans whose run is under way.
func runningPlans(ctx context.Context, env core.Env) ([]string, error) {
	if env.Units == nil {
		return nil, nil
	}
	slugs, err := planSlugs(ctx, env.DB.Read())
	if err != nil {
		return nil, err
	}
	var out []string
	for _, slug := range slugs {
		on, err := running(ctx, env, slug)
		if err != nil {
			return nil, err
		}
		if on {
			out = append(out, slug)
		}
	}
	return out, nil
}

// incompleteLine says in the plan of a restore that snapshot id, of a kind, is
// incomplete, the cause, unless that is empty, and what follows.
func incompleteLine(op, id, kind, cause, then string) core.DiffLine {
	why := "restic could not read every file when it was taken"
	if kind == "volume" {
		why += ", or a container used the volume meanwhile"
	}
	if cause != "" {
		why += " (" + cause + ")"
	}
	return core.DiffLine{Op: op, Text: "snapshot " + shortID(id) + " is incomplete: " + why + "; " + then}
}

// findSnapshot reads the Darkpanel snapshot id of the repository, which
// must be one the snapshot list offers, as this host's records tell, and says
// whether it is an unconfirmed or an incomplete one.
func findSnapshot(ctx context.Context, env core.Env, rc resticCtx, repo repoRow, secrets []string, id string) (resticSnapshot, error) {
	out := &cappedOutput{limit: maxSnapshotsOutput}
	if err := resticPipe(ctx, rc, nil, out, "snapshots", "--json", "--no-lock", id); err != nil {
		return resticSnapshot{}, resticFailure("read the snapshot", err, secrets)
	}
	var all []resticSnapshot
	if err := json.Unmarshal(out.buf.Bytes(), &all); err != nil {
		return resticSnapshot{}, errors.New("backups: restic's snapshot list is not understood")
	}
	for _, s := range all {
		if strings.HasPrefix(s.ID, id) && slices.Contains(s.Tags, "darkpanel") {
			recs, err := recorded(ctx, env.DB.Read())
			if err != nil {
				return resticSnapshot{}, err
			}
			cut := recs.cut(repo.Destination, env.HostID, all)
			if cut[s.ID] {
				// Only the first in its window was cut, which the other
				// snapshots of its plan tell.
				peers, err := listSnapshots(ctx, rc, "plan:"+tagValue(s.Tags, "plan:"))
				if err != nil {
					return resticSnapshot{}, resticFailure("read the snapshots of its plan", err, secrets)
				}
				cut = recs.cut(repo.Destination, env.HostID, peers)
			}
			ok, confirmed := recs.offered(s, cut)
			if !ok {
				return resticSnapshot{}, errcode.New(errcode.NotFound, "snapshot "+shortID(s.ID)+
					" is a database dump that was cut short: no backup run recorded it as complete, so it is not restored")
			}
			s.Unconfirmed = !confirmed
			s.Incomplete, s.Unread = recs.incomplete(s)
			return s, nil
		}
	}
	return resticSnapshot{}, errcode.New(errcode.NotFound, "the repository holds no Darkpanel snapshot "+id)
}

// restoreSize is how many bytes a restore of in writes. restic 0.20.0's
// stats sizes a whole snapshot only, so chosen paths are sized by the files
// a recursive listing of them names.
func restoreSize(ctx context.Context, rc resticCtx, secrets []string, in RestoreCopyInput) (int64, error) {
	if len(in.Paths) == 0 {
		out := &cappedOutput{limit: maxStatsOutput}
		if err := resticPipe(ctx, rc, nil, out, "stats", "--no-lock", "--json", "--mode", "restore-size", in.Snapshot); err != nil {
			return 0, resticFailure("size the snapshot", err, secrets)
		}
		var st struct {
			TotalSize *int64 `json:"total_size"`
		}
		if err := json.Unmarshal(out.buf.Bytes(), &st); err != nil || st.TotalSize == nil || *st.TotalSize < 0 {
			return 0, errors.New("backups: restic's size of the snapshot is not understood")
		}
		return *st.TotalSize, nil
	}
	return listNodes(ctx, rc, secrets, in.Snapshot, in.Paths, in.Paths, func(resticNode) error { return nil })
}

// listNodes hands each node at or below paths of snapshot id to visit, and
// answers the size of the files among them. restic lists nothing for a path
// the snapshot does not hold and restores nothing for it, both with exit 0,
// so one of chosen that no listed node names is refused.
func listNodes(ctx context.Context, rc resticCtx, secrets []string, id string, paths, chosen []string, visit func(resticNode) error) (int64, error) {
	var total int64
	held := make([]bool, len(chosen))
	out := &lineOutput{line: func(line []byte) error {
		if len(bytes.TrimSpace(line)) == 0 {
			return nil
		}
		var n resticNode
		if err := json.Unmarshal(line, &n); err != nil {
			return errors.New("backups: restic's listing is not understood")
		}
		if n.StructType != "node" && n.MessageType != "node" {
			return nil
		}
		if i := slices.Index(chosen, n.Path); i >= 0 {
			held[i] = true
		}
		if n.Type == "file" && n.Size > 0 {
			if n.Size > math.MaxInt64-total {
				return errors.New("backups: the files to restore are larger than a size can hold")
			}
			total += n.Size
		}
		return visit(n)
	}}
	args := append([]string{"ls", "--no-lock", "--json", "--recursive", id}, paths...)
	if err := resticPipe(ctx, rc, nil, out, args...); err != nil {
		return 0, resticFailure("list the files to restore", err, secrets)
	}
	if err := out.end(); err != nil {
		return 0, err
	}
	if i := slices.Index(held, false); i >= 0 {
		return 0, invalid(fmt.Sprintf("/paths/%d", i), "snapshot "+shortID(id)+" does not hold "+chosen[i])
	}
	return total, nil
}

type restoreCopy struct{ m module }

func (h restoreCopy) Plan(ctx context.Context, env core.Env, in RestoreCopyInput) (core.PlanOutcome, error) {
	if err := in.check(); err != nil {
		return core.PlanOutcome{}, err
	}
	repo, err := loadRepo(ctx, env.DB.Read(), in.Repo)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	what := "snapshot " + shortID(in.Snapshot)
	if len(in.Paths) > 0 {
		what = strings.Join(in.Paths, ", ") + " of " + what
	}
	diff := []core.DiffLine{{Op: "+", Text: "a copy of " + what + " in a new directory under " + h.m.d.restoresDir}}
	recs, err := recorded(ctx, env.DB.Read())
	if err != nil {
		return core.PlanOutcome{}, err
	}
	for id, s := range recs.runs {
		if strings.HasPrefix(id, in.Snapshot) && s.Incomplete {
			diff = append(diff, incompleteLine(" ", id, s.Kind, s.Cause, "so is the copy"))
		}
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
		Diff: diff, Guards: []core.Guard{},
		StateHash: "restore " + repo.Location + " " + in.Snapshot + " " + strings.Join(in.Paths, "\n"),
	}, nil
}

// Task restores the copy under the host's backup lock. Every refusal before
// its effect is recorded is Definite; a restic restore that fails takes
// what it wrote away again.
func (h restoreCopy) Task(ctx context.Context, env core.Env, in RestoreCopyInput) (RestoredCopy, error) {
	if err := in.check(); err != nil {
		return RestoredCopy{}, err
	}
	if !restoreIDPattern.MatchString(env.ChangeID) {
		return RestoredCopy{}, core.Definite(fmt.Errorf("backups: change id %q cannot name a restore", env.ChangeID))
	}
	repo, err := loadRepo(ctx, env.DB.Read(), in.Repo)
	if err != nil {
		return RestoredCopy{}, core.Definite(err)
	}
	password, secret, err := opened(env, repo)
	if err != nil {
		return RestoredCopy{}, core.Definite(err)
	}
	rc, err := newResticCtx(ctx, env, repo.Target, repo.Location, password, secret)
	if err != nil {
		return RestoredCopy{}, core.Definite(err)
	}
	if rc.sftp != nil {
		// The key exists only in the task unit's own runtime directory
		// while the unit runs, never in the agent's.
		if rc.runtime, err = core.TaskRuntimeDir(); err != nil {
			return RestoredCopy{}, core.Definite(err)
		}
	}
	secrets := []string{password, secret, rc.env["AWS_ACCESS_KEY_ID"]}
	var out RestoredCopy
	err = withHostLock(ctx, h.m.d.lockWait, func() error {
		unlockStale(ctx, rc, env.Clock.Now(), secrets)
		var err error
		out, err = h.copy(ctx, env, rc, repo, secrets, in)
		return err
	})
	if err != nil {
		return RestoredCopy{}, err
	}
	return out, nil
}

func (h restoreCopy) copy(ctx context.Context, env core.Env, rc resticCtx, repo repoRow, secrets []string, in RestoreCopyInput) (RestoredCopy, error) {
	id, root := env.ChangeID, h.m.d.restoresDir
	snap, err := findSnapshot(ctx, env, rc, repo, secrets, in.Snapshot)
	if err != nil {
		return RestoredCopy{}, core.Definite(err)
	}
	size, err := restoreSize(ctx, rc, secrets, in)
	if err != nil {
		return RestoredCopy{}, core.Definite(err)
	}
	tree, err := env.Files.Tree(root)
	if err != nil {
		return RestoredCopy{}, core.Definite(err)
	}
	free, err := h.m.d.free(root)
	if err != nil {
		return RestoredCopy{}, core.Definite(err)
	}
	if free < restoreReserve || uint64(size) > free-restoreReserve { //nolint:gosec // G115: restoreSize answers no negative size
		return RestoredCopy{}, core.Definite(errcode.New(errcode.BackupsNoSpace, fmt.Sprintf(
			"the copy needs %d MiB and %s has %d MiB free, of which a restore leaves 1024 MiB", size>>20, root, free>>20)))
	}
	dir := filepath.Join(root, id)
	out := RestoredCopy{ID: id, Snapshot: in.Snapshot, Paths: append([]string{}, in.Paths...), Path: dir, Size: size,
		CreatedAt: env.Clock.Now().UTC().Truncate(time.Second)}
	if tagValue(snap.Tags, "kind:") == "db" && len(snap.Paths) == 1 && strings.HasPrefix(snap.Paths[0], "/") && path.Clean(snap.Paths[0]) == snap.Paths[0] {
		out.Path = filepath.Join(dir, snap.Paths[0])
	}
	after, resource := restoreDoc(dir), restoreEffectPrefix+id
	seq, err := env.Effects.Intend(ctx, core.Effect{
		Kind: core.EffectModify, Resource: resource, Local: true, InverseLocal: true, Before: restoreDoc(""), After: &after,
	}, nil)
	if err != nil {
		return RestoredCopy{}, err
	}
	if err := tree.MkdirAll(id, 0o700); err != nil {
		return RestoredCopy{}, fmt.Errorf("backups: make the directory of restore %s: %w", id, err)
	}
	args := []string{"restore", in.Snapshot, "--target", dir}
	for _, p := range in.Paths {
		args = append(args, "--include", p)
	}
	if err := resticPipe(ctx, rc, nil, io.Discard, args...); err != nil {
		// What stays behind when this fails too is what Observe reports.
		_ = tree.RemoveAll(id)
		return RestoredCopy{}, resticFailure("restore the snapshot", err, secrets)
	}
	paths, err := json.Marshal(out.Paths)
	if err != nil {
		return RestoredCopy{}, fmt.Errorf("backups: encode the paths of restore %s: %w", id, err)
	}
	if err := env.DB.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO backups_restores (id, change_id, kind, snapshot, target, path, size_bytes,
			outcome, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			id, id, restoreKindCopy, out.Snapshot, out.Path, string(paths), out.Size, RunSucceeded, out.CreatedAt.Format(timeFormat))
		return err
	}); err != nil {
		return RestoredCopy{}, fmt.Errorf("backups: record restore %s: %w", id, err)
	}
	return out, env.Effects.Made(ctx, seq, resource, after)
}

// Verify finds the restore by its change, so it also holds for recovery's
// zero output.
func (h restoreCopy) Verify(ctx context.Context, env core.Env, _ RestoreCopyInput, _ RestoredCopy) error {
	r, err := loadRestore(ctx, env.DB.Read(), env.ChangeID)
	if err != nil {
		return err
	}
	if r == nil {
		return fmt.Errorf("backups: restore %s is not recorded", env.ChangeID)
	}
	exists, err := h.m.restoreDir(env, r.ID)
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("backups: the directory of restore %s is missing", r.ID)
	}
	return nil
}

// Observe reports the restore's directory while the directory or a record of
// it is there, so a copy whose directory somebody removed is undone too.
func (h restoreCopy) Observe(ctx context.Context, env core.Env, e core.Effect) (core.Observation, error) {
	id := strings.TrimPrefix(e.Resource, restoreEffectPrefix)
	if !restoreIDPattern.MatchString(id) {
		return core.Observation{}, fmt.Errorf("backups: %q is not a restore", e.Resource)
	}
	r, err := loadRestore(ctx, env.DB.Read(), id)
	if err != nil {
		return core.Observation{}, err
	}
	exists, err := h.m.restoreDir(env, id)
	if err != nil {
		return core.Observation{}, err
	}
	obs := core.Observation{Resource: e.Resource, Matches: 1, Exclusive: true, Current: restoreDoc("")}
	if r != nil || exists {
		obs.Current = restoreDoc(filepath.Join(h.m.d.restoresDir, id))
	}
	return obs, nil
}

// Inverse deletes the copy and its record.
func (h restoreCopy) Inverse(ctx context.Context, env core.Env, e core.Effect) (core.InverseResult, error) {
	id := strings.TrimPrefix(e.Resource, restoreEffectPrefix)
	if !restoreIDPattern.MatchString(id) {
		return core.InverseResult{}, core.Definite(fmt.Errorf("backups: %q is not a restore", e.Resource))
	}
	return core.InverseResult{}, h.m.removeRestore(ctx, env, id)
}

type restoreDelete struct{ m module }

// find is the restored copy id. One without a snapshot is what a restore
// that was cut off left: a directory and no record.
func (h restoreDelete) find(ctx context.Context, env core.Env, id string) (*RestoredCopy, error) {
	if !restoreIDPattern.MatchString(id) {
		return nil, invalid("/id", "This is not a restore's id")
	}
	r, err := loadRestore(ctx, env.DB.Read(), id)
	if err != nil {
		return nil, err
	}
	if r != nil {
		return r, nil
	}
	// A plan looks without opening the tree, which would create it.
	dir := filepath.Join(h.m.d.restoresDir, id)
	info, err := lstatPath(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, core.Definite(errcode.New(errcode.NotFound, "there is no restored copy "+id))
	}
	if err != nil {
		return nil, fmt.Errorf("backups: look for restore %s: %w", id, err)
	}
	return &RestoredCopy{ID: id, Paths: []string{}, Path: dir, CreatedAt: info.ModTime().UTC()}, nil
}

func (h restoreDelete) Plan(ctx context.Context, env core.Env, in RestoreDeleteInput) (core.PlanOutcome, error) {
	r, err := h.find(ctx, env, in.ID)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	dir := filepath.Join(h.m.d.restoresDir, r.ID)
	what := fmt.Sprintf("the restored copy %s and everything in it (%d MiB)", dir, r.Size>>20)
	if r.Snapshot == "" {
		what = dir + ", which a restore that was cut off left, and everything in it"
	}
	return core.PlanOutcome{
		Diff: []core.DiffLine{{Op: "-", Text: what}}, Guards: []core.Guard{}, StateHash: "restore " + r.ID, Confirmation: r.ID,
	}, nil
}

func (h restoreDelete) Apply(ctx context.Context, env core.Env, in RestoreDeleteInput) (RestoredCopy, error) {
	r, err := h.find(ctx, env, in.ID)
	if err != nil {
		return RestoredCopy{}, err
	}
	return *r, h.m.removeRestore(ctx, env, r.ID)
}

func (h restoreDelete) Verify(ctx context.Context, env core.Env, in RestoreDeleteInput, _ RestoredCopy) error {
	r, err := loadRestore(ctx, env.DB.Read(), in.ID)
	if err != nil {
		return err
	}
	exists, err := h.m.restoreDir(env, in.ID)
	if err != nil {
		return err
	}
	if r != nil || exists {
		return fmt.Errorf("backups: restore %s is still on the host", in.ID)
	}
	return nil
}

type restoreList struct{}

func (restoreList) Read(ctx context.Context, env core.Env, _ controller.NoInput) (RestoreList, error) {
	list, err := queryRestores(ctx, env.DB.Read(), "")
	return RestoreList{Restores: list}, err
}
