package backups

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/modules/databases"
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
		code, cause := failure(err, append(r.secrets(), secrets...))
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
	// Releasing the row outlasts the run's own context, as a volume's does.
	bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), putBackTimeout)
	defer cancel()
	defer r.releaseAfterDump(bg, owner)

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
	deadline := r.d.Clock.Now().Add(lockRetryFor)
	for {
		ok, err := lifecycle.HoldLockKey(ctx, r.d.DB, key, owner)
		if err != nil || ok {
			return err
		}
		if !r.d.Clock.Now().Before(deadline) {
			return errcode.New(errcode.BackupsBusy, fmt.Sprintf("%s was held by a change for 10 minutes, so %s was not dumped", key, what))
		}
		if err := sleep(ctx, r.d.Clock, lockRetryEvery); err != nil {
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
		code, tail, err := api.ExecAttach(ctx, inst.Container, databases.DumpCmd(inst, db), nil, w)
		switch {
		case err != nil:
			return fmt.Errorf("dump %s of instance %s: %w", db, inst.Name, err)
		case code != 0:
			return errcode.New(errcode.Unavailable, fmt.Sprintf("the dump of %s in %s exited %d: %s", db, inst.Container, code, lastLine(tail)))
		}
		return nil
	}
}

func (r *runner) dumpDatabase(ctx context.Context, api databases.Execer, inst databases.Instance, db string) SnapshotRun {
	return r.stdinSnapshot(ctx, inst.Name+"/"+db, ",instance:"+inst.Name+",db:"+db, dumpFile(inst, db), inst.SuperPassword, dumpFeed(api, inst, db))
}

func (r *runner) dumpGlobals(ctx context.Context, api databases.Execer, inst databases.Instance) SnapshotRun {
	source := inst.Name + " globals"
	sql, err := databases.GlobalsDump(ctx, api, inst)
	if err != nil {
		code, cause := failure(err, append(r.secrets(), inst.SuperPassword))
		return SnapshotRun{Kind: "db", Source: source, State: RunFailed, ErrorCode: code, Cause: cause}
	}
	return r.stdinSnapshot(ctx, source, ",instance:"+inst.Name, globalsFile(inst), inst.SuperPassword, bytesFeed(sql))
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

// lastLine is the last line of a command's stderr that says something.
func lastLine(stderr []byte) string {
	lines := strings.Split(strings.TrimSpace(string(stderr)), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

var errResticEnded = errors.New("restic ended before the dump did")

// stdinSnapshot stores what feed writes as the file of one of the plan's
// kind:db snapshots.
func (r *runner) stdinSnapshot(ctx context.Context, source, tags, file, secret string, feed func(ctx context.Context, w io.Writer) error) SnapshotRun {
	return stdinSnapshot(ctx, r.rc, r.d.HostID, "darkpanel,plan:"+r.plan.Slug+",kind:db"+tags, source, file, append(r.secrets(), secret), feed)
}

// stdinSnapshot stores what feed writes as the file name of one snapshot
// with tags. The snapshot succeeds only when feed and restic both do. A feed
// that fails closes restic's input with its error, which the runner answers
// by killing restic before it can take the cut stream for a whole one; a
// snapshot restic wrote all the same is forgotten, and is never named in
// the record, so no list offers it.
func stdinSnapshot(ctx context.Context, rc resticCtx, hostID, tags, source, file string, secrets []string,
	feed func(ctx context.Context, w io.Writer) error) SnapshotRun {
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
		"--tag", tags, "--host", hostID, "--retry-lock", "30m")
	// A feed still writing after restic ended has nowhere to write to.
	_ = pr.CloseWithError(errResticEnded)
	stop()
	ferr := <-fed

	snap := SnapshotRun{Kind: "db", Source: source}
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
		return snap
	case cause == nil:
		snap.ErrorCode, snap.Cause = string(errcode.Internal), "restic ended without a summary"
	default:
		snap.ErrorCode, snap.Cause = failure(cause, secrets)
	}
	snap.State = RunFailed
	if ok {
		if _, err := resticRun(ctx, rc, "forget", "--retry-lock", "30m", sum.SnapshotID); err != nil {
			_, why := failure(err, secrets)
			snap.Cause = clip(snap.Cause + "; the snapshot restic wrote from the cut stream was not removed: " + why)
		}
	}
	return snap
}
