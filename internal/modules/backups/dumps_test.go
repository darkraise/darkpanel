package backups

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/databases"
	"github.com/darkraise/darkpanel/internal/platform"
)

// resticRepo is a repository behind the pipeFake of a run rig, or of several:
// restic backup adds a snapshot, snapshots lists them, tag puts a changed one
// in the place of the old, and forget removes the ids it is given or applies
// --keep-last to each group of equal tags.
type resticRepo struct {
	r     *runRig
	taken int
	snaps []resticSnapshot
	// unread are the directories in which restic cannot read a file.
	unread map[string]bool
}

func (r *runRig) useRepository() *resticRepo {
	repo := &resticRepo{r: r, unread: map[string]bool{}}
	r.attach(repo)
	return repo
}

// attach puts repo behind the rig too, as when another host uses it.
func (r *runRig) attach(repo *resticRepo) {
	r.pipe.backup = func(cmd core.Cmd, stdout io.Writer) error {
		repo.taken++
		id := snapshotN(repo.taken)
		paths := operands(cmd.Args)
		if file := values(cmd.Args, "--stdin-filename"); len(file) == 1 {
			paths = []string{"/" + file[0]}
		}
		repo.snaps = append(repo.snaps, resticSnapshot{ID: id, Time: r.clock.Now(), Host: values(cmd.Args, "--host")[0], Paths: paths,
			Tags: strings.Split(values(cmd.Args, "--tag")[0], ",")})
		if _, err := fmt.Fprintf(stdout, `{"message_type":"summary","total_files_processed":1,"data_added":512,"snapshot_id":%q}`+"\n", id); err != nil {
			return err
		}
		if i := slices.IndexFunc(paths, func(p string) bool { return repo.unread[p] }); i >= 0 {
			return &platform.StreamExit{Path: cmd.Path, Code: 3, Stderr: "error: open " + paths[i] + "/f: input/output error\n"}
		}
		return nil
	}
	r.pipe.list = func(cmd core.Cmd) (string, error) {
		held := []resticSnapshot{}
		for _, s := range repo.snaps {
			if repo.picks(cmd.Args, s) {
				held = append(held, s)
			}
		}
		out, err := json.Marshal(held)
		return string(out), err
	}
	r.pipe.run = func(cmd core.Cmd) (core.CmdResult, error) {
		switch cmd.Args[0] {
		case "stats":
			return core.CmdResult{Stdout: []byte(`{"total_size":1}`)}, nil
		case "tag":
			return repo.tag(cmd.Args), nil
		case "forget":
		default:
			return core.CmdResult{}, nil
		}
		ids := operands(cmd.Args)
		if len(ids) == 0 {
			ids = repo.beyondLast(cmd.Args)
		}
		repo.snaps = slices.DeleteFunc(repo.snaps, func(s resticSnapshot) bool { return slices.Contains(ids, s.ID) })
		return core.CmdResult{}, nil
	}
}

func (p *resticRepo) add(id string, at time.Time, file string, tags ...string) {
	p.snaps = append(p.snaps, resticSnapshot{ID: id, Time: at, Host: runHost, Paths: []string{file}, Tags: tags})
}

// picks reports whether restic considers s for args: --host names its host,
// and it has every tag of one --tag.
func (p *resticRepo) picks(args []string, s resticSnapshot) bool {
	if host := values(args, "--host"); len(host) > 0 && !slices.Contains(host, s.Host) {
		return false
	}
	lists := values(args, "--tag")
	return len(lists) == 0 || slices.ContainsFunc(lists, func(tags string) bool {
		return !slices.ContainsFunc(strings.Split(tags, ","), func(t string) bool { return !slices.Contains(s.Tags, t) })
	})
}

// tag is restic tag --add, which stores a changed snapshot under a new id.
func (p *resticRepo) tag(args []string) core.CmdResult {
	for i, s := range p.snaps {
		if !slices.Contains(operands(args), s.ID) {
			continue
		}
		p.taken++
		p.snaps[i].ID, p.snaps[i].Tags = snapshotN(p.taken), append(slices.Clone(s.Tags), values(args, "--add")...)
		return core.CmdResult{Stdout: fmt.Appendf(nil, `{"message_type":"changed","old_snapshot_id":%q,"new_snapshot_id":%q}`+"\n"+
			`{"message_type":"summary","changed_snapshots":1}`+"\n", s.ID, p.snaps[i].ID)}
	}
	return core.CmdResult{ExitCode: 1, Stderr: []byte("Fatal: no matching ID found")}
}

func (p *resticRepo) beyondLast(args []string) []string {
	keep, err := strconv.Atoi(values(args, "--keep-last")[0])
	if err != nil {
		p.r.t.Fatal(err)
	}
	if by := values(args, "--group-by"); !slices.Equal(by, []string{"tags"}) {
		p.r.t.Fatalf("restic forget groups by %q, which this repository cannot", by)
	}
	groups := map[string][]resticSnapshot{}
	for _, s := range p.snaps {
		if p.picks(args, s) {
			key := strings.Join(slices.Sorted(slices.Values(s.Tags)), ",")
			groups[key] = append(groups[key], s)
		}
	}
	var out []string
	for _, g := range groups {
		slices.SortFunc(g, func(a, b resticSnapshot) int { return b.Time.Compare(a.Time) })
		for _, s := range g[min(keep, len(g)):] {
			out = append(out, s.ID)
		}
	}
	return out
}

// errKilled is what a run that is killed panics with.
const errKilled = "killed"

// dies runs plan slug, which something the run calls ends with errKilled.
func (r *runRig) dies(slug string) {
	r.t.Helper()
	defer func() {
		if e := recover(); e != errKilled {
			r.t.Fatalf("the run was not killed: %v", e)
		}
	}()
	_, _ = Run(context.Background(), r.deps, slug)
}

// killed runs plan slug until restic is given the dump file, where a kill
// ends the run. With stored, restic took the end of the dead run's stream
// for the dump's and stored what it had.
func (p *resticRepo) killed(slug, file string, stored bool) {
	p.r.t.Helper()
	store := p.r.pipe.backup
	p.r.pipe.backup = func(cmd core.Cmd, stdout io.Writer) error {
		if values(cmd.Args, "--stdin-filename")[0] != file {
			return store(cmd, stdout)
		}
		if stored {
			_ = store(cmd, io.Discard)
		}
		panic(errKilled)
	}
	defer func() { p.r.pipe.backup = store }()
	p.r.dies(slug)
}

func (p *resticRepo) holds(id string) bool {
	return slices.ContainsFunc(p.snaps, func(s resticSnapshot) bool { return s.ID == id })
}

// offers is every snapshot backups.snapshot.list offers of the rig's
// repository, by id.
func (r *runRig) offers() map[string]Snapshot {
	r.t.Helper()
	env := r.env(viewer)
	env.Exec, env.Tools = r.pipe, r.tools
	out := map[string]Snapshot{}
	for cursor := ""; ; {
		page, err := snapshotList{}.Read(context.Background(), env, SnapshotListInput{Repo: "D1", Cursor: cursor})
		if err != nil {
			r.t.Fatal(err)
		}
		for _, s := range page.Snapshots {
			out[s.ID] = s
		}
		if cursor = page.Cursor; cursor == "" {
			return out
		}
	}
}

// attachedAt sets when the host attached repository D1.
func (r *runRig) attachedAt(at time.Time) {
	r.t.Helper()
	r.exec(`UPDATE backups_repos SET created_at = ? WHERE destination_id = 'D1'`, at.Format(timeFormat))
}

// dumpRows are the snapshots backups_dumps names, in order.
func (r *runRig) dumpRows() []string {
	r.t.Helper()
	recs, err := recorded(context.Background(), r.db.Read())
	if err != nil {
		r.t.Fatal(err)
	}
	return slices.Sorted(maps.Keys(recs.complete))
}

// begin puts a dump that plan slug began at at into repository repo on
// record, as a run that was killed leaves it.
func (r *runRig) begin(repo, slug, instance, db string, at time.Time) {
	r.t.Helper()
	r.exec(`INSERT INTO backups_dumps_begun (plan, repo, instance, db, began_at, window_end) VALUES (?, ?, ?, ?, ?, ?)`,
		slug, repo, instance, db, at.Format(timeFormat), at.Add(dumpWindow).Format(timeFormat))
}

// begunRows are the dumps on record as begun, "repo plan instance/db".
func (r *runRig) begunRows() []string {
	r.t.Helper()
	begun, err := begunDumps(context.Background(), r.db.Read())
	if err != nil {
		r.t.Fatal(err)
	}
	var out []string
	for _, d := range begun {
		out = append(out, d.repo+" "+d.plan+" "+d.instance+"/"+d.db)
	}
	return out
}

func lastPlan(slug string, last int, instances ...string) PlanInput {
	in := instancePlan(slug, instances...)
	in.Retention = &Retention{Last: last}
	return in
}

func TestFirstDumpOfferedAfter201Runs(t *testing.T) {
	r := newRunRig(t)
	d := r.useDumps("pg1", databases.EnginePostgres)
	d.names["darkpanel-db-pg1"] = []string{"shop"}
	repo := r.useRepository()
	r.apply("create", lastPlan("a", 500, "pg1"))
	for range 202 {
		r.clock.Advance(time.Hour)
		if rec := r.mustRun("a"); rec.State != RunSucceeded {
			t.Fatalf("record %+v, want succeeded", rec)
		}
	}
	if runs := r.runs("a"); len(runs) != keepRuns {
		t.Fatalf("%d run records, want the first two trimmed to %d", len(runs), keepRuns)
	}
	offers := r.offers()
	for n, source := range map[int]string{1: "pg1/shop", 2: "pg1 globals"} {
		id := snapshotN(n)
		if !repo.holds(id) {
			t.Fatalf("the repository lost snapshot %d, which its keep rules keep", n)
		}
		if s, ok := offers[id]; !ok || s.Source != source {
			t.Errorf("the first run's dump %d is %+v, offered %v; want %s offered", n, s, ok, source)
		}
	}
}

// A dump cut short by a run that was killed is never offered, and gives its
// place in the keep rules to the good dump before it.
func TestCutDumpTakesNoKeepSlot(t *testing.T) {
	r := newRunRig(t)
	d := r.useDumps("pg1", databases.EnginePostgres)
	d.names["darkpanel-db-pg1"] = []string{"shop"}
	repo := r.useRepository()
	r.apply("create", lastPlan("a", 1, "pg1"))
	r.clock.Advance(time.Hour)
	r.mustRun("a")
	good, cut := snapshotN(1), snapshotN(3)
	r.clock.Advance(time.Hour)
	repo.killed("a", "pg1/shop.pgdump", true)
	if !repo.holds(cut) {
		t.Fatal("the killed run left no snapshot, so this test checks nothing")
	}
	if offers := r.offers(); offers[good].ID != good || offers[cut].ID != "" {
		t.Fatalf("offered %+v, want the good dump and not the cut one", offers)
	}
	r.clock.Advance(time.Hour)
	d.fail["shop"] = 1
	if rec := r.mustRun("a"); rec.State != RunPartial {
		t.Fatalf("record %+v, want partial for the dump that failed", rec)
	}
	if repo.holds(cut) || !repo.holds(good) {
		t.Errorf("cut dump held %v, good dump held %v; want only the good one", repo.holds(cut), repo.holds(good))
	}
	if offers := r.offers(); offers[good].ID != good || offers[good].Unconfirmed {
		t.Errorf("offered %+v, want the good dump, confirmed", offers)
	}
	if rows := r.begunRows(); len(rows) != 0 {
		t.Errorf("dumps still on record as begun %q, want none", rows)
	}
}

// The dumps a run finished before it was killed are good, though the run
// left no record.
func TestKilledRunKeepsItsFinishedDumps(t *testing.T) {
	r := newRunRig(t)
	d := r.useDumps("pg1", databases.EnginePostgres)
	d.names["darkpanel-db-pg1"] = []string{"logs", "shop"}
	repo := r.useRepository()
	r.apply("create", lastPlan("a", 5, "pg1"))
	r.clock.Advance(time.Hour)
	repo.killed("a", "pg1/shop.pgdump", true)
	finished, cut := snapshotN(1), snapshotN(2)
	if rows := r.begunRows(); !slices.Equal(rows, []string{"D1 a pg1/shop"}) {
		t.Errorf("dumps on record as begun %q, want the one that was cut", rows)
	}
	offers := r.offers()
	if s, ok := offers[cut]; ok || !repo.holds(cut) {
		t.Errorf("the cut dump is offered as %+v, held %v; want it held and not offered", s, repo.holds(cut))
	}
	if s := offers[finished]; s.Source != "pg1/logs" || s.Unconfirmed {
		t.Errorf("the finished dump is %+v, want pg1/logs offered and confirmed", s)
	}
	if runs := r.runs("a"); len(runs) != 0 {
		t.Fatalf("the killed run left the records %q, so this test checks nothing", runs)
	}
	r.clock.Advance(time.Hour)
	r.mustRun("a")
	if s, ok := r.offers()[finished]; repo.holds(cut) || !repo.holds(finished) || !ok || s.Unconfirmed {
		t.Errorf("after the next run: the cut dump held %v, the finished one held %v and offered as %+v; want only the finished one, confirmed",
			repo.holds(cut), repo.holds(finished), s)
	}
}

// A dump counts as finished from its own end on, so those of a run that is
// still going are as good as any other. One that failed never does.
func TestRunningRunConfirmsItsFinishedDumps(t *testing.T) {
	r := newRunRig(t)
	d := r.useDumps("pg1", databases.EnginePostgres)
	d.names["darkpanel-db-pg1"] = []string{"logs", "mail", "shop"}
	d.fail["mail"] = 1
	r.useRepository()
	r.apply("create", lastPlan("a", 5, "pg1"))
	var during []string
	seen := func() string {
		var out []string
		for _, s := range r.offers() {
			out = append(out, fmt.Sprintf("%s unconfirmed=%v", s.Source, s.Unconfirmed))
		}
		slices.Sort(out)
		return strings.Join(out, ", ")
	}
	store := r.pipe.backup
	r.pipe.backup = func(cmd core.Cmd, stdout io.Writer) error {
		during = append(during, seen())
		return store(cmd, stdout)
	}
	r.clock.Advance(time.Hour)
	if rec := r.mustRun("a"); rec.State != RunPartial {
		t.Fatalf("record %+v, want partial for the dump that failed", rec)
	}
	const logs, shop = "pg1/logs unconfirmed=false", "pg1/shop unconfirmed=false"
	if want := []string{"", logs, logs, logs + ", " + shop}; !slices.Equal(during, want) {
		t.Errorf("offered as each dump was stored %q, want %q", during, want)
	}
	if got, want := seen(), "pg1 globals unconfirmed=false, "+logs+", "+shop; got != want {
		t.Errorf("offered after the run %q, want %q", got, want)
	}
}

// interleaved runs then before the n-th query of the reads behind it.
type interleaved struct {
	querier
	n    int
	then func()
}

func (q *interleaved) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if q.n--; q.n == 0 {
		q.then()
	}
	return q.querier.QueryContext(ctx, query, args...)
}

// The agent reads the records while a run, a process of its own, writes them.
// A dump that ends in between is not offered yet or confirmed, whichever of
// the reads it ends before.
func TestDumpEndsWhileTheRecordsAreRead(t *testing.T) {
	ctx := context.Background()
	r := newRunRig(t)
	at := r.clock.Now()
	seen := map[string]int{}
	for n := 1; ; n++ {
		run := runner{d: r.deps, plan: &planRecord{Slug: "a", Repo: "D1"}}
		id, err := run.beginDump(ctx, "pg1", "shop")
		if err != nil {
			t.Fatal(err)
		}
		snap := resticSnapshot{ID: snapshotN(n), Time: at, Tags: []string{"darkpanel", "plan:a", "kind:db", "instance:pg1", "db:shop"}}
		q := &interleaved{querier: r.db.Read(), n: n, then: func() {
			if err := run.endDumps(ctx, []SnapshotRun{{ID: snap.ID, Kind: "db", State: RunSucceeded}}, id); err != nil {
				t.Fatal(err)
			}
		}}
		recs, err := recorded(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		offered, confirmed := recs.offered(snap, recs.cut("D1", "", []resticSnapshot{snap}))
		switch {
		case !offered:
			seen["not offered"]++
		case confirmed:
			seen["confirmed"]++
		default:
			t.Errorf("a dump that ended before read %d is offered unconfirmed", n)
		}
		if q.n > 0 {
			break
		}
	}
	if seen["not offered"] == 0 || seen["confirmed"] == 0 {
		t.Errorf("the dump was %v, want it both before and after its end", seen)
	}
}

// What a killed run had finished goes back over its database like any other
// dump.
func TestRestoreInPlaceAfterAKilledRun(t *testing.T) {
	r := newDBRig(t)
	repo := r.useRepository()
	r.apply("create", lastPlan("nightly", 5, "pg1"))
	repo.killed("nightly", "pg1/shop.pgdump", true)
	restore := func(n int) RestoreInplaceInput {
		s := repo.snaps[n-1]
		r.fake.snap = map[string]any{"id": s.ID, "time": s.Time, "hostname": s.Host, "paths": s.Paths, "tags": s.Tags}
		return RestoreInplaceInput{Repo: "D1", Snapshot: s.ID, Kind: "database"}
	}
	if _, err := r.planRestore("inplace", restore(2)); errcode.From(err).Code != errcode.NotFound {
		t.Errorf("a restore of the cut dump of shop: %v, want %s", err, errcode.NotFound)
	}
	if _, out := r.restored(restore(1)); !slices.Equal(out.Targets, []string{"pg1/other"}) || out.PreRestoreSnapshot != preRestoreID {
		t.Errorf("output %+v, want pg1/other overwritten after a dump of it", out)
	}
}

// restic can store a dump and not say under which id. Nothing can confirm
// that one, and it was not cut either.
func TestDumpOfUnknownIDStaysUnconfirmed(t *testing.T) {
	r := newRunRig(t)
	d := r.useDumps("pg1", databases.EnginePostgres)
	d.names["darkpanel-db-pg1"] = []string{"shop"}
	repo := r.useRepository()
	r.apply("create", lastPlan("a", 5, "pg1"))
	store := r.pipe.backup
	r.pipe.backup = func(cmd core.Cmd, stdout io.Writer) error {
		if values(cmd.Args, "--stdin-filename")[0] == "pg1/shop.pgdump" {
			stdout = io.Discard
		}
		return store(cmd, stdout)
	}
	unnamed, globals := snapshotN(1), snapshotN(2)
	check := func(when string) {
		t.Helper()
		if s, ok := r.offers()[unnamed]; !repo.holds(unnamed) || !ok || !s.Unconfirmed {
			t.Errorf("%s: the dump is held %v and offered as %+v (%v), want it held and unconfirmed", when, repo.holds(unnamed), s, ok)
		}
	}
	r.clock.Advance(time.Hour)
	if rec := r.mustRun("a"); rec.State != RunPartial || rec.Snapshots[0].State != RunFailed || rec.Snapshots[0].ID != "" {
		t.Fatalf("record %+v, want partial with a failed dump of shop without an id", rec)
	}
	if rows := r.dumpRows(); !slices.Equal(rows, []string{globals}) || len(r.begunRows()) != 0 {
		t.Errorf("recorded dumps %q with %q on record as begun, want the globals only and none", rows, r.begunRows())
	}
	check("after the run")
	r.pipe.backup = store
	r.clock.Advance(time.Hour)
	r.mustRun("a")
	check("after the next run")
}

// An image taken while a dump ran holds the dump as begun: put back later,
// it costs that dump and no other.
func TestImageTakenDuringADump(t *testing.T) {
	r := newRunRig(t)
	d := r.useDumps("pg1", databases.EnginePostgres)
	d.names["darkpanel-db-pg1"] = []string{"shop"}
	repo := r.useRepository()
	r.apply("create", lastPlan("a", 30, "pg1"))
	for range 4 {
		r.clock.Advance(day)
		r.mustRun("a")
	}
	r.exec(`DELETE FROM backups_runs WHERE id != (SELECT MIN(id) FROM backups_runs)`)
	r.exec(`DELETE FROM backups_dumps WHERE snapshot NOT IN (?, ?)`, snapshotN(1), snapshotN(2))
	// Dump 3 is the second run's of shop.
	r.begin("D1", "a", "pg1", "shop", repo.snaps[2].Time)
	if offers := r.offers(); offers[snapshotN(3)].ID != "" || len(offers) != 7 {
		t.Errorf("offered %d dumps, dump 3 as %+v; want the other seven", len(offers), offers[snapshotN(3)])
	}
	r.clock.Advance(day)
	r.mustRun("a")
	for n := 1; n <= 8; n++ {
		if held := repo.holds(snapshotN(n)); held != (n != 3) {
			t.Errorf("dump %d held %v after the next run, want only dump 3 gone", n, held)
		}
	}
}

// A schedule may start a run as soon as the last one ended, so the window
// of a dump ends when the next dump of its database begins.
func TestNextDumpEndsTheWindow(t *testing.T) {
	r := newRunRig(t)
	d := r.useDumps("pg1", databases.EnginePostgres)
	d.names["darkpanel-db-pg1"] = []string{"shop"}
	repo := r.useRepository()
	r.apply("create", lastPlan("a", 30, "pg1"))
	r.clock.Advance(time.Hour)
	repo.killed("a", "pg1/shop.pgdump", false)
	r.clock.Advance(5 * time.Second)
	repo.killed("a", "pg1/globals.sql", true)
	good, cut := snapshotN(1), snapshotN(2)
	if rows, want := r.begunRows(), []string{"D1 a pg1/shop", "D1 a pg1/"}; !slices.Equal(rows, want) {
		t.Fatalf("dumps on record as begun %q, want %q", rows, want)
	}
	if offers := r.offers(); offers[good].ID != good || offers[good].Unconfirmed || offers[cut].ID != "" {
		t.Errorf("offered %+v, want the second run's dump of shop, confirmed, and not its cut globals", offers)
	}
	r.clock.Advance(5 * time.Second)
	r.mustRun("a")
	if !repo.holds(good) || repo.holds(cut) || len(r.begunRows()) != 0 {
		t.Errorf("the finished dump held %v, the cut globals held %v, on record as begun %q; want only the first held and none on record",
			repo.holds(good), repo.holds(cut), r.begunRows())
	}
}

func TestDumpIsOnRecordUntilItEnds(t *testing.T) {
	r := newRunRig(t)
	d := r.useDumps("pg1", databases.EnginePostgres)
	d.names["darkpanel-db-pg1"] = []string{"logs", "shop"}
	repo := r.useRepository()
	r.apply("create", lastPlan("a", 5, "pg1"))
	var during []string
	store := r.pipe.backup
	r.pipe.backup = func(cmd core.Cmd, stdout io.Writer) error {
		during = append(during, strings.Join(r.begunRows(), ", "))
		return store(cmd, stdout)
	}
	r.clock.Advance(time.Hour)
	r.mustRun("a")
	if want := []string{"D1 a pg1/logs", "D1 a pg1/shop", "D1 a pg1/"}; !slices.Equal(during, want) || len(r.begunRows()) != 0 {
		t.Errorf("on record during the dumps %q and after the run %q, want %q and none", during, r.begunRows(), want)
	}

	// restic failed before it wrote a snapshot: there is none to look for.
	r.pipe.backup = func(core.Cmd, io.Writer) error { return &platform.StreamExit{Code: 1, Stderr: "Fatal: boom"} }
	lists := len(r.pipe.ran("snapshots"))
	r.clock.Advance(time.Hour)
	r.mustRun("a")
	if rows := r.begunRows(); len(rows) != 0 || len(r.pipe.ran("snapshots")) != lists+2 {
		t.Errorf("on record after dumps that wrote nothing %q, with %d listings; want none on record and no listing of the plan", rows,
			len(r.pipe.ran("snapshots"))-lists)
	}

	// The run's own context ends in the middle of a dump: nothing was
	// written, and the record says so all the same.
	ctx, cancel := context.WithCancel(context.Background())
	r.pipe.backup = func(core.Cmd, io.Writer) error { cancel(); return ctx.Err() }
	r.clock.Advance(time.Hour)
	if _, err := Run(ctx, r.deps, "a"); err != nil {
		t.Fatal(err)
	}
	if rows := r.begunRows(); len(rows) != 0 {
		t.Errorf("on record after a cancelled run %q, want none", rows)
	}

	// restic stored a stream that was cut and the forget failed: the dump
	// stays on record, not offered, until a run gets it forgotten.
	r.pipe.backup = store
	d.fail["shop"] = 1
	run := r.pipe.run
	r.pipe.run = resticFailsFor("forget", "Fatal: unable to create lock", run)
	r.clock.Advance(time.Hour)
	rec := r.mustRun("a")
	cut := repo.snaps[slices.IndexFunc(repo.snaps, func(s resticSnapshot) bool {
		return s.Time.Equal(r.clock.Now()) && slices.Contains(s.Tags, "db:shop")
	})].ID
	if rows := r.begunRows(); !slices.Equal(rows, []string{"D1 a pg1/shop"}) || rec.State != RunPartial || r.offers()[cut].ID != "" {
		t.Errorf("on record %q, run %s, the cut dump offered as %+v; want it on record and not offered", rows, rec.State, r.offers()[cut])
	}
	r.pipe.run = run
	d.fail["shop"] = 0
	r.clock.Advance(time.Hour)
	r.mustRun("a")
	if repo.holds(cut) || len(r.begunRows()) != 0 {
		t.Errorf("after the next run the cut dump is held %v, on record %q; want it forgotten and off the record", repo.holds(cut), r.begunRows())
	}
}

// A row that could not be removed after a good dump costs the dump nothing.
func TestStuckRowSparesAGoodDump(t *testing.T) {
	r := newRunRig(t)
	d := r.useDumps("pg1", databases.EnginePostgres)
	d.names["darkpanel-db-pg1"] = []string{"shop"}
	repo := r.useRepository()
	r.apply("create", lastPlan("a", 5, "pg1"))
	r.exec(`CREATE TRIGGER stuck BEFORE DELETE ON backups_dumps_begun BEGIN SELECT RAISE(ABORT, 'the disk is full'); END`)
	rec := r.mustRun("a")
	if rec.State != RunPartial || rec.Snapshots[0].State != RunSucceeded || len(r.begunRows()) != 2 {
		t.Fatalf("record %+v with %q on record, want good dumps, the failed upkeep and both rows", rec, r.begunRows())
	}
	check := func(when string) {
		t.Helper()
		for _, id := range []string{snapshotN(1), snapshotN(2)} {
			if s, ok := r.offers()[id]; !repo.holds(id) || !ok || s.Unconfirmed {
				t.Errorf("%s: the good dump %s is held %v and offered as %+v (%v), want it held and confirmed", when, id[60:], repo.holds(id), s, ok)
			}
		}
	}
	check("while the rows are stuck")
	r.exec(`DROP TRIGGER stuck`)
	r.clock.Advance(time.Second)
	if rec := r.mustRun("a"); rec.State != RunSucceeded || len(r.begunRows()) != 0 {
		t.Errorf("record %+v with %q on record, want succeeded and none", rec, r.begunRows())
	}
	check("after the next run")
}

// A dump whose end could not be recorded at first is confirmed as soon as it
// can be, which is before the run's record.
func TestLateEndConfirmsAGoodDump(t *testing.T) {
	r := newRunRig(t)
	d := r.useDumps("pg1", databases.EnginePostgres)
	d.names["darkpanel-db-pg1"] = []string{"shop"}
	repo := r.useRepository()
	r.apply("create", lastPlan("a", 5, "pg1"))
	r.exec(`CREATE TRIGGER stuck BEFORE DELETE ON backups_dumps_begun BEGIN SELECT RAISE(ABORT, 'the disk is full'); END`)
	list := r.pipe.list
	r.pipe.list = func(cmd core.Cmd) (string, error) {
		r.exec(`DROP TRIGGER IF EXISTS stuck`)
		return list(cmd)
	}
	r.pipe.run = func(cmd core.Cmd) (core.CmdResult, error) {
		if cmd.Args[0] == "forget" {
			panic(errKilled)
		}
		return core.CmdResult{}, nil
	}
	r.dies("a")
	if rows := r.begunRows(); len(rows) != 0 {
		t.Fatalf("dumps still on record as begun %q, so this test checks nothing", rows)
	}
	for _, id := range []string{snapshotN(1), snapshotN(2)} {
		if s, ok := r.offers()[id]; !repo.holds(id) || !ok || s.Unconfirmed {
			t.Errorf("the good dump %s is held %v and offered as %+v (%v), want it held and confirmed", id[60:], repo.holds(id), s, ok)
		}
	}
}

// A dump that could be cut without anybody knowing is not made.
func TestDumpThatCannotGoOnRecordFails(t *testing.T) {
	r := newRunRig(t)
	d := r.useDumps("pg1", databases.EnginePostgres)
	d.names["darkpanel-db-pg1"] = []string{"shop"}
	r.useRepository()
	r.apply("create", lastPlan("a", 5, "pg1"))
	r.exec(`CREATE TRIGGER full BEFORE INSERT ON backups_dumps_begun BEGIN SELECT RAISE(ABORT, 'the disk is full'); END`)
	rec := r.mustRun("a")
	if rec.State != RunFailed || len(rec.Snapshots) != 2 {
		t.Fatalf("record %+v, want failed with shop and the globals", rec)
	}
	for _, s := range rec.Snapshots {
		if s.State != RunFailed || s.ErrorCode != string(errcode.Internal) || !strings.Contains(s.Cause, "could not be recorded") {
			t.Errorf("snapshot %+v, want failed because its start could not be recorded", s)
		}
	}
	if n := len(r.pipe.ran("backup")); n != 0 {
		t.Errorf("restic backup ran %d times, want none", n)
	}
	if times := r.dumpTimes(); len(times) != 0 {
		t.Errorf("recorded dumps %v, want none", times)
	}
}

// A host put back to an older image lacks the records of the dumps taken
// since: they are good, and nothing deletes them.
func TestDumpsAnOlderImageLacksSurvive(t *testing.T) {
	r := newRunRig(t)
	d := r.useDumps("pg1", databases.EnginePostgres)
	d.names["darkpanel-db-pg1"] = []string{"shop"}
	repo := r.useRepository()
	r.apply("create", lastPlan("a", 30, "pg1"))
	for range 4 {
		r.clock.Advance(day)
		if rec := r.mustRun("a"); rec.State != RunSucceeded {
			t.Fatalf("record %+v, want succeeded", rec)
		}
	}
	// Each run takes two dumps: the image holds the records of 1 and 2.
	r.exec(`DELETE FROM backups_runs WHERE id != (SELECT MIN(id) FROM backups_runs)`)
	r.exec(`DELETE FROM backups_dumps WHERE snapshot NOT IN (?, ?)`, snapshotN(1), snapshotN(2))
	check := func(when string) {
		t.Helper()
		offers := r.offers()
		for n := 1; n <= 8; n++ {
			s, ok := offers[snapshotN(n)]
			if !repo.holds(snapshotN(n)) || !ok || s.Unconfirmed != (n > 2) {
				t.Errorf("%s: dump %d held %v, offered %v, unconfirmed %v; want it held and offered, unconfirmed %v", when, n,
					repo.holds(snapshotN(n)), ok, s.Unconfirmed, n > 2)
			}
		}
	}
	check("before the next run")
	r.clock.Advance(day)
	r.mustRun("a")
	check("after the next run")
}

func TestDumpRowsFollowTheRepository(t *testing.T) {
	r := newRunRig(t)
	d := r.useDumps("pg1", databases.EnginePostgres)
	d.names["darkpanel-db-pg1"] = []string{"shop"}
	repo := r.useRepository()
	r.apply("create", lastPlan("a", 1, "pg1"))
	r.exec(`INSERT INTO backups_dumps (snapshot, repo) VALUES (?, 'D2')`, snapshotN(800))
	run := func(want ...int) {
		t.Helper()
		r.clock.Advance(time.Hour)
		r.mustRun("a")
		ids := make([]string, len(want))
		for i, n := range want {
			ids[i] = snapshotN(n)
		}
		if got := r.dumpRows(); !slices.Equal(got, ids) {
			t.Errorf("recorded dumps %q, want %q", got, ids)
		}
	}
	run(1, 2, 800)
	// The keep rules forget 1 and 2; another repository's row stays.
	run(3, 4, 800)

	// A listing that fails tells nothing of what the repository holds.
	list := r.pipe.list
	r.pipe.list = func(cmd core.Cmd) (string, error) {
		if values(cmd.Args, "--tag")[0] == "darkpanel" {
			return "", errors.New("restic exited 1")
		}
		return list(cmd)
	}
	run(3, 4, 5, 6, 800)
	r.pipe.list = list
	run(7, 8, 800)

	// A dump whose run was killed later has a row too, which goes with its
	// snapshot.
	r.clock.Advance(time.Hour)
	repo.killed("a", "pg1/globals.sql", false)
	if got, want := r.dumpRows(), []string{snapshotN(7), snapshotN(8), snapshotN(9), snapshotN(800)}; !slices.Equal(got, want) {
		t.Errorf("recorded dumps after the killed run %q, want %q", got, want)
	}
	run(10, 11, 800)

	// Forgetting the repository and attaching it again loses no dump.
	r.exec(`DELETE FROM backups_runs`)
	r.clock.Advance(time.Hour)
	r.attachedAt(r.clock.Now())
	if s := r.offers()[snapshotN(10)]; s.ID == "" || s.Unconfirmed {
		t.Errorf("after attaching again dump 10 is %+v, want it confirmed", s)
	}
	if !repo.holds(snapshotN(10)) {
		t.Error("the repository lost dump 10")
	}
}

// An edit can move a plan to a repository attached after the plan was
// created, which holds an earlier enrolment's dumps of the same plan name.
func TestForgetLeavesEarlierEnrolmentDumps(t *testing.T) {
	r := newRunRig(t)
	d := r.useDumps("pg1", databases.EnginePostgres)
	d.names["darkpanel-db-pg1"] = []string{"shop"}
	repo := r.useRepository()
	r.apply("create", lastPlan("a", 10, "pg1"))
	old, newer := snapshotN(900), snapshotN(901)
	tags := []string{"darkpanel", "plan:a", "kind:db", "instance:pg1", "db:shop"}
	repo.add(old, agentT0.Add(time.Hour), "/pg1/shop.pgdump", tags...)
	r.attachedAt(agentT0.Add(2 * time.Hour))
	repo.add(newer, agentT0.Add(3*time.Hour), "/pg1/shop.pgdump", tags...)
	r.clock.Advance(4 * time.Hour)
	r.mustRun("a")
	for what, id := range map[string]string{"older": old, "newer": newer} {
		if s := r.offers()[id]; !repo.holds(id) || s.Source != "pg1/shop" || !s.Unconfirmed {
			t.Errorf("a dump %s than the attachment that no record names is held %v and offered as %+v, want it held and unconfirmed", what, repo.holds(id), s)
		}
	}
}

// A rebuilt host has no record of the dumps its repository holds: they are
// offered unconfirmed and never restored over what an instance has.
func TestUnconfirmedDumps(t *testing.T) {
	id := snapID(0)
	for _, c := range engineCases {
		t.Run(c.instance, func(t *testing.T) {
			rig := func(t *testing.T, db string, names ...string) *dbRig {
				r := newDBRig(t)
				file := "/" + c.instance + "/globals.sql"
				if db != "" {
					file = "/" + c.instance + "/" + db + "." + c.ext
				}
				r.dumpSnapshot(c.instance, db, file, false)
				r.inst.names[c.container] = names
				return r
			}
			refused := func(t *testing.T, r *dbRig, in RestoreInplaceInput, field, says string) {
				t.Helper()
				in.Repo, in.Snapshot = "D1", id
				_, err := r.planRestore("inplace", in)
				e := errcode.From(err)
				if err == nil || e.Code != errcode.InvalidInput || len(e.Fields) != 1 || e.Fields[0].Path != field || !strings.Contains(e.Detail+e.Fields[0].Message, says) {
					t.Errorf("plan of %+v: %v, want invalid_input at %s that says %q", in, err, field, says)
				}
				if got := append(r.changing(), r.programs()...); len(got) != 0 {
					t.Errorf("the refused plan ran %q", got)
				}
			}

			t.Run("over a database", func(t *testing.T) {
				r := rig(t, "shop", "other", "shop")
				refused(t, r, RestoreInplaceInput{Kind: "database"}, "/newName", "nothing here records that it finished")
				refused(t, r, RestoreInplaceInput{Kind: "database", NewName: "shop"}, "/newName", "already has")
				refused(t, r, RestoreInplaceInput{Kind: "database", NewName: "other"}, "/newName", "already has")
			})
			t.Run("without a name for a database that is gone", func(t *testing.T) {
				refused(t, rig(t, "shop", "other"), RestoreInplaceInput{Kind: "database"}, "/newName", "nothing here records that it finished")
			})
			t.Run("users and grants", func(t *testing.T) {
				r := rig(t, "", "other")
				refused(t, r, RestoreInplaceInput{Kind: "globals"}, "/snapshot", "restore a copy")
				if _, out := r.copied(RestoreCopyInput{Repo: "D1", Snapshot: id}); !strings.HasSuffix(out.Path, "/globals.sql") {
					t.Errorf("the copy is %+v, want the globals file", out)
				}
			})
			t.Run("a copy", func(t *testing.T) {
				r := rig(t, "shop", "shop")
				if _, out := r.copied(RestoreCopyInput{Repo: "D1", Snapshot: id}); !strings.HasSuffix(out.Path, "shop."+c.ext) {
					t.Errorf("the copy is %+v, want the dump file", out)
				}
			})
			for _, name := range []string{"shop", "shop_copy"} {
				t.Run("into "+name+", which the instance lacks", func(t *testing.T) {
					r := rig(t, "shop", "other")
					in := RestoreInplaceInput{Repo: "D1", Snapshot: id, Kind: "database", NewName: name}
					pv, err := r.planRestore("inplace", in)
					if err != nil {
						t.Fatal(err)
					}
					says := func(text string) bool {
						return slices.ContainsFunc(pv.Diff, func(l core.DiffLine) bool { return strings.Contains(l.Text, text) })
					}
					if !says("no record that the dump finished") || says("shop is not touched") != (name != "shop") {
						t.Errorf("the plan %+v does not warn of the dump, or names the wrong database as left alone", pv.Diff)
					}
					_, out := r.restored(in)
					did, want := r.programs(), []string{"create-database", c.load}
					if c.instance == "pg1" {
						did, want = r.inst.pg.done(false), []string{"create " + name + ` of app for ["web"]`, `user LOADER of ["app","web"]`, "load " + name + " as LOADER", "remove LOADER"}
					}
					if !slices.Equal(did, want) {
						t.Errorf("the instance ran %q, want %q", did, want)
					}
					if !slices.Equal(out.Targets, []string{c.instance + "/" + name}) || out.PreRestoreSnapshot != "" {
						t.Errorf("output %+v, want the new database %s and no pre-restore dump", out, name)
					}
				})
			}
		})
	}
}
