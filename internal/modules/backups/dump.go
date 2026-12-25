package backups

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
	"github.com/darkraise/darkpanel/internal/modules/databases"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// managedInstance reports whether the databases module records instance
// name on this host.
func managedInstance(ctx context.Context, env core.Env, name string) (bool, error) {
	list, err := databases.ListInstances(ctx, env.DB)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(list, func(i databases.Instance) bool { return i.Name == name }), nil
}

// execer is what the run's dump commands run through.
func (d RunDeps) execer() databases.Execer {
	switch {
	case d.Dumps != nil:
		return d.Dumps
	case d.Docker != nil:
		return d.Docker
	}
	return nil
}

// How long an engine whose container was just started may take to accept
// connections, and how often its health check is read meanwhile.
const (
	engineStartFor   = 3 * time.Minute
	engineStartEvery = time.Second
)

// awaitEngine waits while the health check of an instance's container says
// that its engine is starting, as after a run that stopped it to read its
// volume. It decides nothing: what the engine answers next says more.
func awaitEngine(ctx context.Context, docker *dockerapi.Client, clock core.Clock, container string) {
	if docker == nil {
		return
	}
	starting := func() bool {
		ctx, cancel := context.WithTimeout(ctx, lookLimit)
		defer cancel()
		c, err := docker.InspectContainer(ctx, container)
		return err == nil && c.State.Running && c.State.Health != nil && c.State.Health.Status == "starting"
	}
	for deadline := clock.Now().Add(engineStartFor); clock.Now().Before(deadline) && starting(); {
		if sleep(ctx, clock, engineStartEvery) != nil {
			return
		}
	}
}

// instances dumps every database of each instance source and its globals
// into snapshots of their own (spec 2.4 step 5).
func (r *runner) instances(ctx context.Context) {
	for _, name := range r.plan.Sources.Instances {
		r.snaps = append(r.snaps, r.instance(ctx, name)...)
	}
}

// instance dumps instance name while the run holds its Compose key as a
// lock row, so no update recreates its container under a dump. The instance
// counts as dumped, for the databases module's last-dump time, only when
// every database and the globals were stored.
func (r *runner) instance(ctx context.Context, name string) []SnapshotRun {
	failed := func(source string, err error, secrets ...string) SnapshotRun {
		code, cause := failureIn(ctx, err, append(r.secrets(), secrets...))
		return SnapshotRun{Kind: "db", Source: source, State: RunFailed, ErrorCode: code, Cause: cause}
	}
	api := r.d.execer()
	if api == nil {
		return []SnapshotRun{failed(name, errcode.New(errcode.ModuleUnavailable, "this host has no Docker to reach instance "+name+" through"))}
	}
	inst, err := databases.LoadInstance(ctx, r.d.DB, r.d.Sealer, name)
	if err != nil {
		return []SnapshotRun{failed(name, err)}
	}
	owner := runOwner(r.plan.Slug)
	if err := r.holdKey(ctx, "compose:"+inst.Container, owner, "instance "+name); err != nil {
		return []SnapshotRun{failed(name, err)}
	}
	defer r.releaseAfterDump(ctx, owner)

	awaitEngine(ctx, r.d.Docker, r.d.Clock, inst.Container)
	start := r.d.Clock.Now()
	names, err := databases.DatabaseNames(ctx, api, inst)
	if err != nil {
		return []SnapshotRun{failed(name, err, inst.SuperPassword)}
	}
	snaps := make([]SnapshotRun, 0, len(names)+1)
	for _, db := range names {
		if !databases.DumpableName(db) {
			snaps = append(snaps, failed(name+"/"+db, errcode.New(errcode.DatabasesNameUnsupported, fmt.Sprintf(
				"database %q of instance %s was not dumped: a dump takes a name of letters, digits, _, . and -, at most 63", db, name))))
			continue
		}
		snaps = append(snaps, r.dumpDatabase(ctx, api, inst, db))
	}
	snaps = append(snaps, r.dumpGlobals(ctx, api, inst))
	if !slices.ContainsFunc(snaps, func(s SnapshotRun) bool { return s.State != RunSucceeded }) {
		r.dumped[name] = start
	}
	return snaps
}

// holdKey takes key as a lock row of owner. A key a change holds is asked
// for again every 5 s; after 10 minutes what fails with backups.busy.
func (r *runner) holdKey(ctx context.Context, key, owner, what string) error {
	return retryKey(ctx, r.d.Clock, fmt.Sprintf("%s was held by a change for 10 minutes, so %s was not dumped", key, what),
		func() (bool, error) { return borrowKey(ctx, r.d, key, owner) })
}

// retryKey asks take for a lock key every 5 s until it has it; after 10
// minutes it fails with backups.busy, which says busy.
func retryKey(ctx context.Context, clock core.Clock, busy string, take func() (bool, error)) error {
	deadline := clock.Now().Add(lockRetryFor)
	for {
		ok, err := take()
		if err != nil || ok {
			return err
		}
		if !clock.Now().Before(deadline) {
			return errcode.New(errcode.BackupsBusy, busy)
		}
		if err := sleep(ctx, clock, lockRetryEvery); err != nil {
			return err
		}
	}
}

// releaseAfterDump frees the run's lock rows once an instance is dumped.
// Releasing frees every row of the run, so while the plan's stop-state file
// lists containers a volume could not start again, whose rows guard them,
// nothing is released here: finish releases them all once it put the
// containers back.
func (r *runner) releaseAfterDump(ctx context.Context, owner string) {
	tree, err := openStateTree()
	if err == nil {
		var left bool
		if _, left, err = readStopState(tree, r.plan.Slug+".stopped"); err == nil && !left {
			r.release(ctx, owner)
			return
		}
	}
	if err != nil {
		slog.Warn("backups: read the stop-state file before releasing the run's lock rows", "owner", owner, "error", err)
	}
}

// dumpFile is the name the dump of database db of inst has in a snapshot.
func dumpFile(inst databases.Instance, db string) string {
	if inst.Engine == databases.EnginePostgres {
		return inst.Name + "/" + db + ".pgdump"
	}
	return inst.Name + "/" + db + ".sql"
}

// globalsFile is the name an instance's globals have in a snapshot.
func globalsFile(inst databases.Instance) string { return inst.Name + "/globals.sql" }

// dumpFeed writes the dump of database db of inst to w.
func dumpFeed(api databases.Execer, inst databases.Instance, db string) func(ctx context.Context, w io.Writer) error {
	return func(ctx context.Context, w io.Writer) error {
		cmd, err := databases.DumpCmd(ctx, api, inst, db)
		if err != nil {
			return fmt.Errorf("dump %s of instance %s: %w", db, inst.Name, err)
		}
		code, tail, err := api.ExecAttach(ctx, inst.Container, cmd, nil, w)
		switch {
		case err != nil:
			return fmt.Errorf("dump %s of instance %s: %w", db, inst.Name, err)
		case code != 0:
			return errcode.New(errcode.DatabasesEngineRefused, fmt.Sprintf("the dump of %s in %s exited %d: %s", db, inst.Container, code, dumpError(tail)))
		}
		return nil
	}
}

func (r *runner) dumpDatabase(ctx context.Context, api databases.Execer, inst databases.Instance, db string) SnapshotRun {
	return r.stdinSnapshot(ctx, inst.Name+"/"+db, inst.Name, db, dumpFile(inst, db), inst.SuperPassword, dumpFeed(api, inst, db))
}

func (r *runner) dumpGlobals(ctx context.Context, api databases.Execer, inst databases.Instance) SnapshotRun {
	source := inst.Name + " globals"
	sql, err := databases.GlobalsDump(ctx, api, inst)
	if err != nil {
		code, cause := failureIn(ctx, err, append(r.secrets(), inst.SuperPassword))
		return SnapshotRun{Kind: "db", Source: source, State: RunFailed, ErrorCode: code, Cause: cause}
	}
	return r.stdinSnapshot(ctx, source, inst.Name, "", globalsFile(inst), inst.SuperPassword, bytesFeed(sql))
}

// bytesFeed writes b to w.
func bytesFeed(b []byte) func(context.Context, io.Writer) error {
	return func(_ context.Context, w io.Writer) error {
		if len(b) == 0 {
			return nil
		}
		_, err := w.Write(b)
		return err
	}
}

// ranStatement matches where pg_dump, once it has said what went wrong, names
// the statement it ran, which may take many lines.
var ranStatement = lazyregexp.New(`(?i)^pg_dump: (?:error|detail): (?:the )?(?:command|query) was: `)

// dumpError is the line of a dump command's stderr that says why it failed: the
// last one that names an error, or the last one.
func dumpError(stderr []byte) string {
	lines := strings.Split(strings.TrimSpace(string(stderr)), "\n")
	if at := slices.IndexFunc(lines, ranStatement.MatchString); at > 0 {
		lines = lines[:at]
	}
	for _, line := range slices.Backward(lines) {
		if strings.Contains(strings.ToLower(line), "error") {
			return strings.TrimSpace(line)
		}
	}
	return strings.TrimSpace(lines[len(lines)-1])
}

var errResticEnded = errors.New("restic ended before the dump did")

// dumpWindow is how long after a dump went on record restic may start for
// it, and so stamp its snapshot: restic 0.20.0 does that before it waits for
// a lock or reads its input.
const dumpWindow = time.Minute

// beginDump puts the dump of database db of instance, "" for its users and
// grants, on record before restic starts for it, and answers the row's id.
// What an earlier dump of that database left is older, whatever the plan's
// schedule, so its window ends here.
func (r *runner) beginDump(ctx context.Context, instance, db string) (id int64, err error) {
	err = r.d.DB.Write(ctx, func(tx *sql.Tx) error {
		now := r.d.Clock.Now().UTC()
		began := now.Format(timeFormat)
		if _, err := tx.ExecContext(ctx, `UPDATE backups_dumps_begun SET window_end = ?
			WHERE plan = ? AND repo = ? AND instance = ? AND db = ? AND began_at < ? AND window_end > ?`,
			began, r.plan.Slug, r.plan.Repo, instance, db, began, began); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, `INSERT INTO backups_dumps_begun (plan, repo, instance, db, began_at, window_end)
			VALUES (?, ?, ?, ?, ?, ?) RETURNING id`, r.plan.Slug, r.plan.Repo, instance, db, began,
			now.Add(dumpWindow).Format(timeFormat)).Scan(&id)
	})
	if err != nil {
		return 0, fmt.Errorf("the dump was not made, since its start could not be recorded: %w", err)
	}
	return id, nil
}

// endDumps takes the dumps ids off the record and confirms the finished ones
// among snaps in the same transaction, also when the run's own context has
// ended.
func (r *runner) endDumps(ctx context.Context, snaps []SnapshotRun, ids ...int64) error {
	list, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if err := r.d.DB.Write(ctx, func(tx *sql.Tx) error {
		if err := confirmDumps(ctx, tx, r.plan.Repo, snaps); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM backups_dumps_begun WHERE id IN (SELECT value FROM json_each(?))`, string(list))
		return err
	}); err != nil {
		return fmt.Errorf("backups: record that the dumps of plan %s ended: %w", r.plan.Slug, err)
	}
	return nil
}

// confirmDumps records the finished dumps among snaps, which a run stored in
// the repository at destination repo, as complete.
func confirmDumps(ctx context.Context, tx *sql.Tx, repo string, snaps []SnapshotRun) error {
	for _, s := range snaps {
		if s.Kind != "db" || s.State != RunSucceeded {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO backups_dumps (snapshot, repo) VALUES (?, ?)`, s.ID, repo); err != nil {
			return err
		}
	}
	return nil
}

// stdinSnapshot stores what feed writes as the file of one of the plan's
// kind:db snapshots: of database db of instance, or of its users and grants
// when db is "". The dump is on record until it is confirmed or nothing of a
// cut one is left, so a run killed later costs a finished dump nothing. A
// dump that cannot go on record fails, since one that was cut could not be
// told from a good one afterwards.
func (r *runner) stdinSnapshot(ctx context.Context, source, instance, db, file, secret string, feed func(ctx context.Context, w io.Writer) error) SnapshotRun {
	secrets := append(r.secrets(), secret)
	id, err := r.beginDump(ctx, instance, db)
	if err != nil {
		code, cause := failureIn(ctx, err, secrets)
		return SnapshotRun{Kind: "db", Source: source, State: RunFailed, ErrorCode: code, Cause: cause}
	}
	series := r.plan.series("db", instance)
	tags := "darkpanel,plan:" + r.plan.Slug + ",run,kind:db,instance:" + instance
	if db != "" {
		tags += ",db:" + db
	}
	snap, left := stdinSnapshot(ctx, r.d.Clock, r.rc, r.d.HostID, tags+","+series, source, file, secrets, feed)
	if snap.State == RunSucceeded {
		r.stored(series)
	}
	if !left {
		// A row that stays all the same does no harm to a good dump: the
		// run's record names it.
		if err := r.endDumps(ctx, []SnapshotRun{snap}, id); err != nil {
			slog.Warn("backups: take an ended dump off the record", "plan", r.plan.Slug, "source", source, "error", err)
		}
	}
	return snap
}

// stdinSnapshot stores what feed writes as the file name of one snapshot
// with tags. The snapshot succeeds only when feed and restic both do. A feed
// that fails closes restic's input with its error, which the runner answers
// by killing restic before it can take the cut stream for a whole one; a
// snapshot restic wrote all the same is forgotten, and left tells that this
// failed too. The lock that a killed restic leaves is removed: forget, here and
// in the run's retention, would wait for it.
func stdinSnapshot(ctx context.Context, clock core.Clock, rc resticCtx, hostID, tags, source, file string, secrets []string,
	feed func(ctx context.Context, w io.Writer) error) (snap SnapshotRun, left bool) {
	pr, pw := io.Pipe()
	fctx, stop := context.WithCancel(ctx)
	defer stop()
	fed := make(chan error, 1)
	go func() {
		err := feed(fctx, pw)
		_ = pw.CloseWithError(err)
		fed <- err
	}()
	var out summaryWriter
	rerr := resticPipe(ctx, rc, pr, &out, "backup", "--json", "--stdin", "--stdin-filename", file,
		"--tag", tags, "--host", hostID, "--retry-lock", lockWait)
	// A feed still writing after restic ended has nowhere to write to.
	_ = pr.CloseWithError(errResticEnded)
	stop()
	ferr := <-fed
	if rerr != nil && exitCode(rerr) < 0 {
		unlockStale(ctx, rc, clock.Now(), secrets)
	}

	snap = SnapshotRun{Kind: "db", Source: source}
	sum, ok := out.summary()
	// restic exiting by itself is why a feed then could not write; any
	// other restic error follows from the feed's.
	cause := ferr
	if cause == nil || exitCode(rerr) >= 0 {
		cause = rerr
	}
	switch {
	case cause == nil && ok:
		snap.State = RunSucceeded
		snap.ID, snap.Files, snap.BytesAdded = sum.SnapshotID, sum.TotalFilesProcessed, sum.DataAdded
		return snap, false
	case cause == nil:
		snap.ErrorCode, snap.Cause = string(errcode.Internal), "restic ended without a summary"
	default:
		snap.ErrorCode, snap.Cause = failureIn(ctx, cause, secrets)
	}
	snap.State = RunFailed
	if ok {
		if _, err := resticRun(ctx, rc, "forget", "--retry-lock", lockWait, sum.SnapshotID); err != nil {
			_, why := failureIn(ctx, err, secrets)
			snap.Cause = clip(snap.Cause + "; the snapshot restic wrote from the cut stream was not removed: " + why)
			return snap, true
		}
	}
	return snap, false
}
