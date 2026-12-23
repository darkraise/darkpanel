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
	"log/slog"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"
	"unicode/utf8"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/modules/databases"
	"github.com/darkraise/darkpanel/internal/platform"
)

const day = 24 * time.Hour

// bare is a restic call's arguments before the repository's global options.
func bare(c core.Cmd) []string {
	if i := slices.Index(c.Args, "--repo"); i >= 0 {
		return c.Args[:i]
	}
	return c.Args
}

// forgotten are the snapshot ids the run's restic forget calls named.
func (f *pipeFake) forgotten() []string {
	var ids []string
	for _, c := range f.ran("forget") {
		ids = append(ids, operands(c.Args)...)
	}
	return ids
}

func (r *runRig) mustRun(slug string) RunRecord {
	r.t.Helper()
	rec, err := Run(context.Background(), r.deps, slug)
	if err != nil {
		r.t.Fatal(err)
	}
	return rec
}

func (r *runRig) exec(query string, args ...any) {
	r.t.Helper()
	if err := r.db.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(query, args...)
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
}

// marks are when the repository at destination dest was last pruned and
// last checked.
func (r *runRig) marks(dest string) (prune, check string) {
	r.t.Helper()
	if err := r.db.Read().QueryRow(`SELECT last_prune, last_check FROM backups_repos WHERE destination_id = ?`, dest).Scan(&prune, &check); err != nil {
		r.t.Fatal(err)
	}
	return prune, check
}

// addRuns records n runs of plan slug, an hour apart from first, each
// naming the snapshots of ids in turn.
func (r *runRig) addRuns(slug string, first time.Time, n int, ids ...string) {
	r.t.Helper()
	var last string
	if err := r.db.Read().QueryRow(`SELECT COALESCE(MAX(id), '') FROM backups_runs`).Scan(&last); err != nil {
		r.t.Fatal(err)
	}
	for i := range n {
		at := first.Add(time.Duration(i) * time.Hour)
		id, err := nextRunID(at, last)
		if err != nil {
			r.t.Fatal(err)
		}
		last = id
		snaps := "[]"
		if i < len(ids) {
			snaps = `[{"id":"` + ids[i] + `","kind":"db","source":"pg1/shop","state":"succeeded"}]`
		}
		r.exec(`INSERT INTO backups_runs (id, plan, started_at, ended_at, state, snapshots_json) VALUES (?, ?, ?, ?, 'failed', ?)`,
			id, slug, at.Format(timeFormat), at.Format(timeFormat), snaps)
	}
}

// addRun records a run of plan slug that ended partial at that time and left
// snaps.
func (r *runRig) addRun(slug string, at time.Time, snaps ...SnapshotRun) {
	r.t.Helper()
	id, err := nextRunID(at, "")
	if err != nil {
		r.t.Fatal(err)
	}
	raw, err := json.Marshal(snaps)
	if err != nil {
		r.t.Fatal(err)
	}
	r.exec(`INSERT INTO backups_runs (id, plan, started_at, ended_at, state, snapshots_json) VALUES (?, ?, ?, ?, 'partial', ?)`,
		id, slug, at.Format(timeFormat), at.Format(timeFormat), string(raw))
}

// listing is restic's snapshot list of the given entries.
func listing(t *testing.T, snaps ...map[string]any) string {
	t.Helper()
	if snaps == nil {
		return "[]"
	}
	raw, err := json.Marshal(snaps)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// lists answers restic snapshots by its --tag value.
func (r *runRig) lists(byTag map[string]string) {
	r.pipe.list = func(cmd core.Cmd) (string, error) {
		if out, ok := byTag[values(cmd.Args, "--tag")[0]]; ok {
			return out, nil
		}
		return "[]", nil
	}
}

func resticFails(sub, message string) func(core.Cmd) (core.CmdResult, error) {
	return func(cmd core.Cmd) (core.CmdResult, error) {
		if cmd.Args[0] == sub && len(operands(cmd.Args)) == 0 {
			return core.CmdResult{ExitCode: 1, Stderr: []byte(message)}, nil
		}
		return core.CmdResult{}, nil
	}
}

// resticFailsFor fails every call of sub, and answers the others by next.
func resticFailsFor(sub, message string, next func(core.Cmd) (core.CmdResult, error)) func(core.Cmd) (core.CmdResult, error) {
	return func(cmd core.Cmd) (core.CmdResult, error) {
		if cmd.Args[0] == sub {
			return core.CmdResult{ExitCode: 1, Stderr: []byte(message)}, nil
		}
		return next(cmd)
	}
}

func TestForgetKeepRules(t *testing.T) {
	r := newRunRig(t)
	r.apply("create", validPlan("a"))
	custom := validPlan("b")
	custom.Retention = &Retention{Last: 3, Hourly: 24, Yearly: 2}
	r.apply("create", custom)
	start := r.clock.Now()
	r.pipe.run = func(cmd core.Cmd) (core.CmdResult, error) {
		if !r.held || len(r.pipe.ran("backup")) == 0 && cmd.Args[0] != "list" {
			t.Errorf("restic %q ran before the snapshot or outside the host lock", cmd.Args)
		}
		return core.CmdResult{}, nil
	}
	// kept runs plan slug and answers its keep rules' forget and whether it
	// pruned after it.
	kept := func(slug string) (forget []string, pruned bool) {
		t.Helper()
		forgets, prunes := len(r.pipe.ran("forget")), len(r.pipe.ran("prune"))
		if rec := r.mustRun(slug); rec.State != RunSucceeded || rec.ErrorCode != "" {
			t.Fatalf("run of %s: %+v, want succeeded", slug, rec)
		}
		calls := r.pipe.ran("forget")[forgets:]
		if len(calls) != 1 || calls[0].Env["RESTIC_PASSWORD"] != repoPassword {
			t.Fatalf("restic forget calls %+v, want one with the repository password", calls)
		}
		return bare(calls[0]), len(r.pipe.ran("prune")) > prunes
	}
	rules := []string{"forget", "--host", runHost, "--tag", r.row("a").series("files", "/srv"), "--group-by", "tags",
		"--keep-daily", "7", "--keep-weekly", "4", "--keep-monthly", "6", "--retry-lock", "30m"}
	rulesOfB := []string{"forget", "--host", runHost, "--tag", r.row("b").series("files", "/srv"), "--group-by", "tags",
		"--keep-last", "3", "--keep-hourly", "24", "--keep-yearly", "2", "--retry-lock", "30m"}
	want := func(when, slug string, rules []string, prune bool) {
		t.Helper()
		if got, pruned := kept(slug); !slices.Equal(got, rules) || pruned != prune {
			t.Errorf("%s: restic %q and pruned %v, want %q and %v", when, got, pruned, rules, prune)
		}
	}
	want("day 0", "a", rules, true)
	want("plan b, whose repository plan a has just pruned", "b", rulesOfB, false)
	if prune, _ := r.marks("D1"); prune != start.Format(timeFormat) {
		t.Errorf("last prune %q, want day 0", prune)
	}
	r.clock.Advance(3 * day)
	want("day 3", "a", rules, false)
	r.clock.Advance(4*day - time.Second)
	want("a second short of day 7", "a", rules, false)
	r.clock.Advance(day + time.Second)
	want("day 8", "a", rules, true)
	if prune, _ := r.marks("D1"); prune != start.Add(8*day).Format(timeFormat) {
		t.Errorf("last prune %q, want day 8", prune)
	}
	if got, want := bare(r.pipe.ran("prune")[0]), []string{"prune", "--retry-lock", "30m"}; !slices.Equal(got, want) {
		t.Errorf("restic %q, want %q", got, want)
	}
	allowedByRules(t, r.pipe.ran("prune"))
	allowedByRules(t, r.pipe.ran("forget"))

	// A forget that fails makes the run partial with its code, and nothing
	// after it runs. With no dump on record as cut short none is looked for.
	r.clock.Advance(8 * day)
	listed := func() (n int) {
		for _, c := range r.pipe.ran("snapshots") {
			if values(c.Args, "--tag")[0] != "darkpanel" {
				n++
			}
		}
		return n
	}
	checks, prunes, lists := len(r.pipe.ran("check")), len(r.pipe.ran("prune")), listed()
	r.pipe.run = resticFails("forget", "Fatal: unable to create lock in backend: "+repoSecret)
	rec := r.mustRun("a")
	if rec.State != RunPartial || rec.ErrorCode != string(errcode.BackupsResticFailed) || !strings.Contains(rec.Cause, "unable to create lock") ||
		strings.Contains(rec.Cause, repoSecret) || rec.Snapshots[0].State != RunSucceeded {
		t.Errorf("record %+v, want partial with restic's message redacted and its snapshot succeeded", rec)
	}
	if len(r.pipe.ran("check")) != checks || len(r.pipe.ran("prune")) != prunes || listed() != lists {
		t.Errorf("restic ran on after the failed forget: %+v", r.pipe.calls)
	}
	if l := r.runList(RunListInput{State: RunPartial}); len(l.Runs) != 1 || l.Runs[0].ErrorCode != rec.ErrorCode {
		t.Errorf("run.list of partial runs: %+v", l.Runs)
	}

	// So does a prune that fails, and the next run prunes.
	r.pipe.run = resticFails("prune", "Fatal: index is not complete")
	if rec := r.mustRun("a"); rec.State != RunPartial || !strings.Contains(rec.Cause, "index is not complete") || len(r.pipe.ran("check")) != checks {
		t.Errorf("record %+v after %d checks, want partial with the prune's message and no check", rec, len(r.pipe.ran("check"))-checks)
	}
	if prune, _ := r.marks("D1"); prune != start.Add(8*day).Format(timeFormat) {
		t.Errorf("last prune %q after a failed prune, want day 8 still", prune)
	}
	r.pipe.run = nil
	want("after a failed prune", "b", rulesOfB, true)
}

func TestForgetCutDbSnapshots(t *testing.T) {
	r := newRunRig(t)
	d := r.useDumps("pg1", databases.EnginePostgres)
	d.names["darkpanel-db-pg1"] = []string{"shop"}
	r.apply("create", instancePlan("a", "pg1"))
	r.numberSnapshots()
	r.clock.Advance(20 * day)
	now := r.clock.Now()
	db := []string{"darkpanel", "plan:a", "kind:db", "instance:pg1", "db:shop"}
	snap := func(n int, at time.Time, tags ...string) map[string]any {
		return map[string]any{"id": snapshotN(n), "time": at.Format(time.RFC3339Nano), "hostname": runHost, "tags": tags}
	}
	// Three dumps did not end as far as the record tells: shop's at began,
	// the globals' right after, and an earlier one of shop that a run record
	// names after all. Those of another repository and plan are not this
	// run's to forget.
	began, named := agentT0.Add(3*time.Hour), agentT0.Add(time.Hour)
	r.begin("D1", "a", "pg1", "shop", began)
	r.begin("D1", "a", "pg1", "", began.Add(10*time.Second))
	r.begin("D1", "a", "pg1", "shop", named)
	r.begin("D2", "a", "pg1", "shop", agentT0.Add(5*time.Hour))
	r.begin("D1", "b", "pg1", "shop", began)
	r.addRuns("a", named, 1, snapshotN(10))
	// Another host that uses the repository dumped a database of the same
	// names when this one's was cut.
	theirs := snap(23, began, db...)
	theirs["hostname"] = otherHost
	// 1 and 2 are this run's.
	r.lists(map[string]string{"plan:a": listing(t, theirs,
		snap(1, now, db...), snap(2, now, "darkpanel", "plan:a", "kind:db", "instance:pg1"),
		snap(10, named.Add(time.Second), db...), snap(11, named.Add(2*time.Second), db...),
		snap(12, began, "darkpanel", "pre-restore", "restore-of:a", "kind:db", "instance:pg1", "db:shop"),
		snap(13, began.Add(-time.Nanosecond), db...),
		snap(14, began, "darkpanel", "plan:a", "kind:files"),
		snap(15, began, "darkpanel", "plan:b", "kind:db", "instance:pg1", "db:shop"),
		snap(16, began, "darkpanel", "plan:a", "kind:db", "instance:pg2", "db:shop"),
		snap(17, began, "darkpanel", "plan:a", "kind:db", "instance:pg1", "db:other"),
		snap(18, began.Add(dumpWindow), db...), snap(19, agentT0.Add(5*time.Hour), db...),
		snap(22, began.Add(11*time.Second), "darkpanel", "plan:a", "kind:db", "instance:pg1"),
		snap(21, began.Add(30*time.Second), db...), snap(20, began, db...),
	)})
	if rec := r.mustRun("a"); rec.State != RunSucceeded || rec.Snapshots[0].ID != snapshotN(1) {
		t.Fatalf("record %+v, want succeeded with snapshot 1", rec)
	}
	forgets := r.pipe.ran("forget")
	if want := []string{"forget", "--retry-lock", "30m", snapshotN(20), snapshotN(22)}; len(forgets) != 2 || !slices.Equal(bare(forgets[0]), want) ||
		!slices.Contains(forgets[1].Args, "--keep-daily") {
		t.Fatalf("restic forget calls %+v, want %q and then the keep rules", forgets, want)
	}
	lists := r.pipe.ran("snapshots")
	if want := []string{"snapshots", "--json", "--no-lock", "--tag", "plan:a"}; len(lists) != 3 || !slices.Equal(bare(lists[0]), want) {
		t.Errorf("restic snapshots calls %+v, want first %q", lists, want)
	}
	allowedByRules(t, append(lists, forgets...))
	if rows, want := r.begunRows(), []string{"D2 a pg1/shop", "D1 b pg1/shop"}; !slices.Equal(rows, want) {
		t.Errorf("dumps on record as begun %q, want %q", rows, want)
	}

	// With none of its own left, the next run lists nothing of the plan.
	r.mustRun("a")
	if got := r.pipe.ran("snapshots")[len(lists):]; len(got) != 2 || slices.ContainsFunc(got, func(c core.Cmd) bool { return values(c.Args, "--tag")[0] == "plan:a" }) {
		t.Errorf("restic snapshots calls of the next run %+v, want none of the plan's", got)
	}
	if got := r.pipe.forgotten(); len(got) != 2 {
		t.Errorf("forgotten %q, want 20 and 22 only", got)
	}
}

func TestForgetCutFailsClosed(t *testing.T) {
	const at = "2026-12-06T13:00:00Z"
	cut := `[{"id":"` + snapshotN(40) + `","time":"` + at + `","hostname":"` + runHost + `","tags":["darkpanel","plan:a","kind:db","instance:pg1","db:shop"]}]`
	rig := func(t *testing.T) *runRig {
		r := newRunRig(t)
		r.apply("create", validPlan("a"))
		r.begin("D1", "a", "pg1", "shop", agentT0.Add(time.Hour))
		r.clock.Advance(day)
		r.lists(map[string]string{"plan:a": cut})
		return r
	}
	for name, breakIt := range map[string]func(r *runRig){
		"the listing fails": func(r *runRig) {
			r.pipe.list = func(core.Cmd) (string, error) {
				return "", &platform.StreamExit{Path: platform.ResticPath(), Code: 1, Stderr: "Fatal: unable to open repository"}
			}
		},
		"the listing is not understood": func(r *runRig) { r.lists(map[string]string{"plan:a": `{"message_type":"summary"}`}) },
		"a snapshot has no time":        func(r *runRig) { r.lists(map[string]string{"plan:a": strings.Replace(cut, `"time"`, `"at"`, 1)}) },
		"a record is not understood": func(r *runRig) {
			r.addRuns("b", agentT0, 1)
			r.exec(`UPDATE backups_runs SET snapshots_json = '[{' WHERE plan = 'b'`)
		},
		"when the dump began is not understood": func(r *runRig) { r.exec(`UPDATE backups_dumps_begun SET began_at = 'soon'`) },
	} {
		t.Run(name, func(t *testing.T) {
			r := rig(t)
			breakIt(r)
			rec := r.mustRun("a")
			code := errcode.Internal
			if name == "the listing fails" {
				code = errcode.BackupsResticFailed
			}
			if rec.State != RunPartial || rec.ErrorCode != string(code) || rec.Cause == "" || rec.Snapshots[0].State != RunSucceeded {
				t.Errorf("record %+v, want partial with the failure's code beside a succeeded snapshot", rec)
			}
			if got := r.pipe.forgotten(); len(got) != 0 {
				t.Errorf("forgotten %q, want none", got)
			}
			var n int
			if err := r.db.Read().QueryRow(`SELECT count(*) FROM backups_dumps_begun`).Scan(&n); err != nil || n != 1 {
				t.Errorf("%d dumps on record as begun (%v), want the cut one still there for the next run", n, err)
			}
		})
	}
	// The same listing with nothing broken does forget the snapshot.
	r := rig(t)
	if rec := r.mustRun("a"); rec.State != RunSucceeded || !slices.Equal(r.pipe.forgotten(), []string{snapshotN(40)}) || len(r.begunRows()) != 0 {
		t.Errorf("record %+v, forgotten %q, on record %q; want succeeded, snapshot 40 forgotten and none on record", rec, r.pipe.forgotten(), r.begunRows())
	}
}

func TestPreRestoreForget(t *testing.T) {
	r := newRunRig(t)
	r.apply("create", validPlan("a"))
	r.clock.Advance(60 * day)
	now := r.clock.Now()
	snap := func(n int, age time.Duration, tags ...string) map[string]any {
		return map[string]any{"id": snapshotN(n), "time": now.Add(-age).Format(time.RFC3339Nano), "hostname": runHost,
			"tags": append([]string{"darkpanel", "pre-restore"}, tags...)}
	}
	// Another host that uses the repository forgets its own, by its own clock.
	theirs := snap(55, 45*day, "restore-of:a")
	theirs["hostname"] = otherHost
	r.lists(map[string]string{"darkpanel,pre-restore": listing(t, theirs,
		snap(50, 29*day, "restore-of:a"), snap(51, 30*day, "restore-of:a"),
		snap(53, 31*day+time.Hour, "restore-of:a"), snap(52, 31*day, "restore-of:a"),
		snap(54, 45*day, "restore-of:gone"),
	)})
	r.mustRun("a")
	// Their data goes with the prune that follows.
	if i := slices.IndexFunc(r.pipe.calls, func(c core.Cmd) bool { return c.Args[0] == "prune" }); i < 0 ||
		slices.ContainsFunc(r.pipe.calls[i:], func(c core.Cmd) bool { return c.Args[0] == "forget" }) {
		t.Errorf("restic calls %+v, want a prune after every forget", r.pipe.calls)
	}
	forgets, lists := r.pipe.ran("forget"), r.pipe.ran("snapshots")
	if want := []string{"forget", "--retry-lock", "30m", snapshotN(52), snapshotN(53), snapshotN(54)}; len(forgets) != 2 || !slices.Equal(bare(forgets[1]), want) {
		t.Fatalf("restic forget calls %+v, want the keep rules and then %q", forgets, want)
	}
	if want := []string{"snapshots", "--json", "--no-lock", "--tag", "darkpanel,pre-restore"}; len(lists) != 2 || !slices.Equal(bare(lists[0]), want) {
		t.Errorf("restic snapshots calls %+v, want first %q", lists, want)
	}
	allowedByRules(t, append(lists, forgets...))

	r.lists(map[string]string{"darkpanel,pre-restore": listing(t, snap(50, 29*day, "restore-of:a"))})
	r.mustRun("a")
	if got := r.pipe.forgotten(); len(got) != 3 {
		t.Errorf("forgotten %q after a run with no old pre-restore snapshot, want the first three only", got)
	}
}

func TestCheckWeekly(t *testing.T) {
	r := newRunRig(t)
	r.apply("create", validPlan("a"))
	start := r.clock.Now()
	checks := func() int { return len(r.pipe.ran("check")) }
	r.mustRun("a")
	c := r.pipe.ran("check")
	if want := []string{"check", "--retry-lock", "30m"}; len(c) != 1 || !slices.Equal(bare(c[0]), want) || slices.Contains(c[0].Args, "--read-data") {
		t.Fatalf("restic check calls %+v, want one %q", c, want)
	}
	var after []string
	for _, x := range r.pipe.calls[slices.IndexFunc(r.pipe.calls, func(x core.Cmd) bool { return x.Args[0] == "check" })+1:] {
		after = append(after, x.Args[0])
	}
	if want := []string{"snapshots", "stats", "calendar"}; !slices.Equal(after, want) {
		t.Errorf("after the check ran %q, want only the repository measured and the next due time", after)
	}
	allowedByRules(t, c)
	if _, check := r.marks("D1"); check != start.Format(timeFormat) {
		t.Errorf("last check %q, want day 0", check)
	}
	r.clock.Advance(3 * day)
	r.mustRun("a")
	r.clock.Advance(4*day - time.Second)
	r.mustRun("a")
	if checks() != 1 {
		t.Fatalf("%d checks within 7 days, want one", checks())
	}

	// A check that fails makes the run partial and is tried again.
	r.clock.Advance(time.Second)
	r.pipe.run = resticFails("check", "Fatal: repository contains errors")
	rec := r.mustRun("a")
	if rec.State != RunPartial || rec.ErrorCode != string(errcode.BackupsResticFailed) || !strings.Contains(rec.Cause, "repository contains errors") {
		t.Errorf("record %+v, want partial with the check's message", rec)
	}
	if _, check := r.marks("D1"); checks() != 2 || check != start.Format(timeFormat) {
		t.Errorf("%d checks, last check %q; want a second check and day 0 still", checks(), check)
	}
	r.pipe.run = nil
	if rec := r.mustRun("a"); rec.State != RunSucceeded || checks() != 3 {
		t.Errorf("record %+v after %d checks, want succeeded with a third check", rec, checks())
	}
	if _, check := r.marks("D1"); check != start.Add(7*day).Format(timeFormat) {
		t.Errorf("last check %q, want day 7", check)
	}

	// A last check and prune in the future, left by a clock that was set
	// back, do not put the next ones off.
	ahead := start.Add(400 * day).Format(timeFormat)
	r.exec(`UPDATE backups_repos SET last_check = ?, last_prune = ?`, ahead, ahead)
	prunes := len(r.pipe.ran("prune"))
	r.mustRun("a")
	if prune, check := r.marks("D1"); checks() != 4 || len(r.pipe.ran("prune")) != prunes+1 || check != start.Add(7*day).Format(timeFormat) || prune != check {
		t.Errorf("%d checks and %d prunes, last prune %q and check %q; want a check and a prune now", checks(), len(r.pipe.ran("prune")), prune, check)
	}
}

// addRepo gives the rig's host a second repository like D1 at destination
// dest.
func (r *runRig) addRepo(dest string) {
	r.t.Helper()
	pw, err := coretest.Sealer{}.Seal(passwordAD(dest), []byte(repoPassword))
	if err != nil {
		r.t.Fatal(err)
	}
	sec, err := coretest.Sealer{}.Seal(secretAD(dest), []byte(repoSecret))
	if err != nil {
		r.t.Fatal(err)
	}
	r.exec(`INSERT INTO backups_repos (destination_id, destination_name, location, target_json, credentials_version, password_ct, secret_ct, created_at)
		SELECT ?, ?, location || '-' || ?, target_json, 1, ?, ?, created_at FROM backups_repos WHERE destination_id = 'D1'`, dest, dest, dest, pw, sec)
}

// TestPruneAndCheckOncePerRepository: a repository is pruned and checked at
// most once every 7 days, whichever of its plans runs, and each repository
// on its own.
func TestPruneAndCheckOncePerRepository(t *testing.T) {
	r := newRunRig(t)
	r.addRepo("D2")
	r.apply("create", validPlan("a"))
	r.apply("create", validPlan("b"))
	other := validPlan("c")
	other.Repo = "D2"
	r.apply("create", other)
	// upkeep runs plan slug and tells whether it pruned and checked, and
	// that it touched no repository but the plan's.
	upkeep := func(slug, dest string) (pruned, checked bool) {
		t.Helper()
		before := len(r.pipe.calls)
		if rec := r.mustRun(slug); rec.State != RunSucceeded {
			t.Fatalf("run of %s: %+v, want succeeded", slug, rec)
		}
		var location string
		if err := r.db.Read().QueryRow(`SELECT location FROM backups_repos WHERE destination_id = ?`, dest).Scan(&location); err != nil {
			t.Fatal(err)
		}
		for _, c := range r.pipe.calls[before:] {
			if c.Path == platform.ResticPath() && !slices.Equal(values(c.Args, "--repo"), []string{location}) {
				t.Errorf("run of %s: restic %q, want it in repository %s", slug, c.Args, dest)
			}
			pruned = pruned || c.Args[0] == "prune"
			checked = checked || c.Args[0] == "check"
		}
		return pruned, checked
	}
	want := func(when, slug, dest string, due bool) {
		t.Helper()
		if pruned, checked := upkeep(slug, dest); pruned != due || checked != due {
			t.Errorf("%s: the run of %s pruned %v and checked %v repository %s, want %v", when, slug, pruned, checked, dest, due)
		}
	}
	want("day 0", "a", "D1", true)
	want("day 0", "b", "D1", false)
	want("day 0", "c", "D2", true)
	r.clock.Advance(7*day - time.Second)
	want("a second short of day 7", "b", "D1", false)
	r.clock.Advance(time.Second)
	want("day 7", "b", "D1", true)
	want("day 7", "a", "D1", false)

	// The marks are the repository's: they outlast the plan that made them,
	// and a plan that moves to another repository does not take them along.
	r.apply("delete", SlugInput{Slug: "b"})
	want("day 7, plan b deleted", "a", "D1", false)
	moved := validPlan("a")
	moved.Repo = "D2"
	r.apply("update", moved)
	want("day 7, plan a moved", "a", "D2", true)
	want("day 7, after plan a moved", "c", "D2", false)
}

// TestPruneMarkMovesToTheRepository: the migration that keeps the marks with
// the repository takes the newest prune of its plans over, and leaves theirs
// to the binary before it, which a rollback runs on this schema (ADR 0005).
func TestPruneMarkMovesToTheRepository(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "agent.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	set, err := store.CoreMigrations(store.SideAgent)
	if err != nil {
		t.Fatal(err)
	}
	backups := filepath.Join(t.TempDir(), "backups")
	migrate := func(version string, files fs.FS) {
		t.Helper()
		res, err := store.Migrate(ctx, db, store.MigrateOptions{Side: store.SideAgent, BinaryVersion: version, BackupRoot: backups, Keep: 5, Now: agentT0},
			set, []store.MigrationSet{{Module: ID, FS: files}})
		if err != nil || len(res.Failed) != 0 {
			t.Fatalf("migrate to %s: %+v, %v", version, res, err)
		}
	}
	exec := func(query string) {
		t.Helper()
		if err := db.Write(ctx, func(tx *sql.Tx) error { _, err := tx.Exec(query); return err }); err != nil {
			t.Errorf("%s: %v", query, err)
		}
	}
	now := Module().Manifest().Migrations[core.SideAgent]
	before := fstest.MapFS{}
	for _, name := range []string{"0001_backups.sql", "0002_enabled_at.sql", "0003_dumps_begun.sql"} {
		data, err := fs.ReadFile(now, name)
		if err != nil {
			t.Fatal(err)
		}
		before[name] = &fstest.MapFile{Data: data}
	}
	migrate("before", before)
	const plan = `INSERT INTO backups_plans (slug, repo, sources_json, schedule, retention_json, timeout_s, created_at, last_prune) VALUES `
	exec(`INSERT INTO backups_repos (destination_id, destination_name, location, target_json, credentials_version, password_ct, secret_ct, last_check, created_at)
		SELECT value, value, value, '{}', 1, x'00', x'00', '2026-12-04T00:00:00Z', '' FROM json_each('["D1", "D2", "D3"]')`)
	exec(plan + `('a', 'D1', '{}', 'daily', '{}', 600, '', '2026-12-01T00:00:00Z'), ('b', 'D1', '{}', 'daily', '{}', 600, '', '2026-12-03T00:00:00Z'),
		('c', 'D1', '{}', 'daily', '{}', 600, '', ''), ('d', 'D2', '{}', 'daily', '{}', 600, '', '')`)
	migrate("now", now)

	var marks string
	if err := db.Read().QueryRow(`SELECT group_concat(destination_id || ' ' || last_prune || ' ' || last_check, '; ')
		FROM (SELECT * FROM backups_repos ORDER BY destination_id)`).Scan(&marks); err != nil {
		t.Fatal(err)
	}
	const check = "2026-12-04T00:00:00Z"
	if want := "D1 2026-12-03T00:00:00Z " + check + "; D2  " + check + "; D3  " + check; marks != want {
		t.Errorf("last prune and check of the repositories %q, want %q", marks, want)
	}
	exec(plan + `('e', 'D2', '{}', 'daily', '{}', 600, '', '')`)
	exec(`UPDATE backups_plans SET last_prune = '2026-12-06T00:00:00Z', last_check = '2026-12-06T00:00:00Z' WHERE slug = 'e'`)
}

// TestUpkeepFailureBesideAFailedSource: a failed retention or check is told
// in the run's record also when a source failed, whatever the length of the
// two messages.
func TestUpkeepFailureBesideAFailedSource(t *testing.T) {
	r := newRunRig(t)
	in := validPlan("a")
	in.Sources.Paths = []string{"/srv", "/opt/app"}
	r.apply("create", in)
	denied := "permission denied"
	evalSymlinks = func(p string) (string, error) {
		if p == "/srv" {
			return "", errors.New(denied)
		}
		return p, nil
	}
	damaged := "Fatal: repository contains errors"
	r.pipe.run = func(cmd core.Cmd) (core.CmdResult, error) { return resticFails("check", damaged)(cmd) }
	check := func(what string) RunRecord {
		t.Helper()
		rec := r.mustRun("a")
		s := rec.Snapshots
		if rec.State != RunPartial || len(s) != 2 || s[0].State != RunFailed || s[1].State != RunSucceeded || rec.ErrorCode != s[0].ErrorCode {
			t.Errorf("%s: record %+v, want partial with the code of the source that failed", what, rec)
		}
		if len(rec.Cause) > maxCause || !strings.HasPrefix(rec.Cause, "resolve /srv: ") || !strings.Contains(rec.Cause, "; retention or check: Fatal: ") {
			t.Errorf("%s: cause %q (%d bytes), want the source's failure and the check's in %d", what, rec.Cause, len(rec.Cause), maxCause)
		}
		if l := r.runList(RunListInput{}); l.Runs[len(l.Runs)-1].Cause != rec.Cause {
			t.Errorf("%s: run.list has the cause %q", what, l.Runs[len(l.Runs)-1].Cause)
		}
		return rec
	}
	if rec := check("both short"); rec.Cause != "resolve /srv: permission denied; retention or check: Fatal: repository contains errors" {
		t.Errorf("cause %q, want both messages whole", rec.Cause)
	}
	// The longer message gives way to the shorter one, two long ones share
	// the room, and no character is cut in two.
	denied = strings.Repeat("é", 300)
	if rec := check("a long cause of the source"); !strings.HasSuffix(rec.Cause, damaged) {
		t.Errorf("cause %q, want the check's message whole", rec.Cause)
	}
	damaged = "Fatal: " + strings.Repeat("ü", 300)
	if rec := check("both long"); strings.Count(rec.Cause, "é") < 50 || strings.Count(rec.Cause, "ü") < 50 || !utf8.ValidString(rec.Cause) {
		t.Errorf("cause %q, want a good part of both messages", rec.Cause)
	}
	denied = "permission denied"
	if rec := check("a long message of the check"); !strings.HasPrefix(rec.Cause, "resolve /srv: permission denied; ") || len(rec.Cause) < maxCause-1 {
		t.Errorf("cause %q, want the source's message whole and the check's as far as it fits", rec.Cause)
	}

	// Without a failed upkeep the record is the source's alone.
	r.pipe.run = nil
	if rec := r.mustRun("a"); rec.Cause != "resolve /srv: permission denied" {
		t.Errorf("cause %q with a good check, want the source's alone", rec.Cause)
	}
}

func TestNextDue(t *testing.T) {
	r := newRunRig(t)
	in := validPlan("a")
	delay := 1800
	in.Schedule, in.RandomDelaySeconds = "Mon,Thu 03:00", &delay
	r.apply("create", in)
	var asked []core.Cmd
	answer := "  Original form: Mon,Thu 03:00\n    Next elapse: Thu 2026-12-10 03:00:00 +07\n       (in UTC): Wed 2026-12-09 20:00:00 UTC\n       From now: 2 days left\n"
	r.pipe.elapse = func(cmd core.Cmd) (core.CmdResult, error) {
		asked = append(asked, cmd)
		return core.CmdResult{Stdout: []byte(answer)}, nil
	}
	const want = "2026-12-09T20:30:00Z"
	check := func(what string, rec RunRecord, state string, base time.Time) {
		t.Helper()
		last := asked[len(asked)-1]
		if rec.State != state || rec.NextDue != want || last.Path != platform.SystemdAnalyzePath ||
			!slices.Equal(last.Args, platform.NextElapseArgs(base, "Mon,Thu 03:00")) {
			t.Errorf("%s: %s run due %q after asking %q; want %s, %s and the elapse after %s", what, rec.State, rec.NextDue, last.Args, state, want, base)
		}
		l := r.runList(RunListInput{})
		if got := l.Runs[len(l.Runs)-1].NextDue; got != want || l.Plans[0].NextDue != want {
			t.Errorf("%s: run.list has %q on the run and %q on the plan, want %s", what, got, l.Plans[0].NextDue, want)
		}
	}
	fails := func(core.Cmd, io.Writer) error { return &platform.StreamExit{Code: 1, Stderr: "Fatal: boom"} }

	r.clock.Advance(time.Hour)
	r.pipe.backup = fails
	check("no success yet", r.mustRun("a"), RunFailed, agentT0)
	r.clock.Advance(time.Hour)
	r.pipe.backup = summaryOK
	success := r.clock.Now()
	check("a success", r.mustRun("a"), RunSucceeded, success)
	r.clock.Advance(time.Hour)
	r.pipe.backup = fails
	check("a failure after a success", r.mustRun("a"), RunFailed, success)
	lock := r.deps.Lock
	r.deps.Lock = func(context.Context, time.Duration) (func(), error) {
		return nil, errcode.New(errcode.BackupsBusy, "held")
	}
	check("a skipped run", r.mustRun("a"), RunSkipped, success)
	r.deps.Lock, r.pipe.backup = lock, summaryOK
	allowedByRules(t, asked)

	// A schedule with no later elapse is no failure and has no due time.
	answer = "    Next elapse: never\n"
	if rec := r.mustRun("a"); rec.State != RunSucceeded || rec.NextDue != "" || rec.ErrorCode != "" {
		t.Errorf("a schedule that never elapses again: %+v, want succeeded with no due time", rec)
	}
	// A host whose zone has no offset prints no "(in UTC)" line and names
	// its own zone.
	for _, zone := range []string{"UTC", "GMT"} {
		answer = "    Next elapse: Thu 2026-12-10 03:00:00 " + zone + "\n       From now: 2 days left\n"
		if rec := r.mustRun("a"); rec.State != RunSucceeded || rec.NextDue != "2026-12-10T03:30:00Z" {
			t.Errorf("%s run due %q from a %s host's answer, want succeeded and 2026-12-10T03:30:00Z", rec.State, rec.NextDue, zone)
		}
	}
	// A due time that cannot be worked out is not left empty in silence:
	// the run is partial with the reason, so it is no new success, and the
	// plan keeps the due time it had.
	unusable := func(what string) {
		t.Helper()
		rec := r.mustRun("a")
		if rec.State != RunPartial || rec.ErrorCode != string(errcode.Internal) || !strings.Contains(rec.Cause, "next due time") ||
			rec.NextDue != "2026-12-10T03:30:00Z" || rec.Snapshots[0].State != RunSucceeded {
			t.Errorf("%s: %+v, want partial with the reason and the due time the plan had", what, rec)
		}
		if l := r.runList(RunListInput{}); l.Plans[0].NextDue != rec.NextDue {
			t.Errorf("%s: run.list plan due %q, want %q", what, l.Plans[0].NextDue, rec.NextDue)
		}
	}
	for _, a := range []string{"    Next elapse: soon\n", ""} {
		answer = a
		unusable("answer " + a)
	}
	r.pipe.elapse = func(core.Cmd) (core.CmdResult, error) {
		return core.CmdResult{ExitCode: 1, Stderr: []byte("Failed to parse calendar specification")}, nil
	}
	unusable("a failed systemd-analyze")
	// A run that failed by itself keeps its own code.
	r.pipe.backup = fails
	if rec := r.mustRun("a"); rec.State != RunFailed || !strings.Contains(rec.Cause, "boom") || rec.NextDue != "2026-12-10T03:30:00Z" {
		t.Errorf("a failed run without a due time: %+v, want its own cause and the due time the plan had", rec)
	}
}

func TestRenameKeepsGroup(t *testing.T) {
	r := newRunRig(t)
	r.apply("create", validPlan("a"))
	r.mustRun("a")
	r.deps.HostName = "web-9"
	r.clock.Advance(day)
	r.mustRun("a")
	backups, forgets := r.pipe.ran("backup"), r.pipe.ran("forget")
	if len(backups) != 2 || len(forgets) != 2 {
		t.Fatalf("%d backups and %d forgets, want two of each", len(backups), len(forgets))
	}
	for _, name := range []string{"--host", "--tag", "--repo"} {
		if a, b := values(backups[0].Args, name), values(backups[1].Args, name); !slices.Equal(a, b) || len(a) != 1 {
			t.Errorf("backup %s %q before the rename and %q after, want one value unchanged", name, a, b)
		}
	}
	if got := values(backups[1].Args, "--host"); !slices.Equal(got, []string{runHost}) {
		t.Errorf("backup --host %q after the rename, want the host id", got)
	}
	for i, f := range forgets {
		if series := values(f.Args, "--tag"); len(series) != 1 || !strings.HasSuffix(values(backups[0].Args, "--tag")[0], ","+series[0]) ||
			!slices.Equal(values(f.Args, "--group-by"), []string{"tags"}) || !slices.Equal(values(f.Args, "--host"), []string{runHost}) ||
			!slices.Equal(values(f.Args, "--repo"), values(backups[0].Args, "--repo")) ||
			slices.ContainsFunc(f.Args, func(a string) bool { return strings.Contains(a, "web-9") }) {
			t.Errorf("forget %d is %q, want the series of the snapshots, of the host's id, grouped by tags in the same repository", i, f.Args)
		}
	}
}

func TestNextDueNeverRun(t *testing.T) {
	r := newRunRig(t)
	in := validPlan("a")
	delay := 1800
	in.Schedule, in.RandomDelaySeconds = "Mon,Thu 03:00", &delay
	r.apply("create", in)
	r.apply("create", validPlan("b"))
	r.apply("disable", SlugInput{Slug: "b"})
	var asked []core.Cmd
	failing := map[string]core.CmdResult{}
	elapse := func(cmd core.Cmd) (core.CmdResult, error) {
		if cmd.Path != platform.SystemdAnalyzePath || len(cmd.Args) != 5 {
			return calendarAnswer(cmd)
		}
		asked = append(asked, cmd)
		if res, ok := failing[cmd.Args[4]]; ok {
			return res, nil
		}
		return core.CmdResult{Stdout: []byte("    Next elapse: Thu 2026-12-10 03:00:00 UTC\n")}, nil
	}
	r.run.answer, r.pipe.elapse = elapse, elapse
	var log bytes.Buffer
	read := func() map[string]string {
		t.Helper()
		asked = nil
		log.Reset()
		env := r.env(operator)
		env.Log = slog.New(slog.NewTextHandler(&log, nil))
		l, err := runList{}.Read(context.Background(), env, RunListInput{})
		if err != nil {
			t.Fatal(err)
		}
		due := map[string]string{}
		for _, p := range l.Plans {
			due[p.Slug] = p.NextDue
		}
		due["runs"] = strings.Repeat("r", len(l.Runs))
		return due
	}
	const want = "2026-12-10T03:30:00Z"

	// A plan that never ran counts from its creation; a disabled one is not
	// asked about.
	if due := read(); due["a"] != want || due["b"] != "" || len(due) != 3 || len(asked) != 1 ||
		!slices.Equal(asked[0].Args, platform.NextElapseArgs(agentT0, "Mon,Thu 03:00")) {
		t.Fatalf("plans due %v after asking %+v; want a due %s from its creation and b not asked about", due, asked, want)
	}
	allowedByRules(t, asked)
	r.setFlag(false)
	if due := read(); due["a"] != "" || len(asked) != 0 {
		t.Errorf("with the module off: a due %q after asking %+v, want nothing", due["a"], asked)
	}
	r.setFlag(true)

	// A due time that cannot be worked out fails no read and stops no other
	// plan's.
	r.apply("create", validPlan("c"))
	for what, res := range map[string]core.CmdResult{
		"exit 1":             {ExitCode: 1, Stderr: []byte("Failed to parse calendar specification")},
		"an unusable answer": {Stdout: []byte("    Next elapse: soon\n")},
	} {
		failing["Mon,Thu 03:00"] = res
		if due := read(); due["a"] != "" || due["c"] != "2026-12-10T04:00:00Z" || len(due) != 4 || !strings.Contains(log.String(), "plan=a") {
			t.Errorf("%s: plans due %v with log %q; want a without a due time and logged, c due all the same", what, due, log.String())
		}
	}
	delete(failing, "Mon,Thu 03:00")

	// The first run's record holds the same time, and the read asks no more.
	r.pipe.backup = func(core.Cmd, io.Writer) error { return &platform.StreamExit{Code: 1, Stderr: "Fatal: boom"} }
	r.clock.Advance(time.Hour)
	if rec := r.mustRun("a"); rec.State != RunFailed || rec.NextDue != want {
		t.Errorf("the first run: %s, due %q; want failed and due %s", rec.State, rec.NextDue, want)
	}
	asksA := func() bool {
		return slices.ContainsFunc(asked, func(c core.Cmd) bool { return c.Args[4] == "Mon,Thu 03:00" })
	}
	if due := read(); due["a"] != want || due["runs"] != "r" || asksA() {
		t.Errorf("after a run: plans due %v after asking %+v; want the record's time and no question about a", due, asked)
	}
	// A record without a due time is of a run that could not work it out or
	// of a schedule that never elapses again, so the read asks.
	r.exec(`UPDATE backups_runs SET next_due = '' WHERE plan = 'a'`)
	if due := read(); due["a"] != want {
		t.Errorf("a record without a due time: a due %q, want %s", due["a"], want)
	}
	failing["Mon,Thu 03:00"] = core.CmdResult{Stdout: []byte("    Next elapse: never\n")}
	if due := read(); due["a"] != "" || strings.Contains(log.String(), "plan=a") {
		t.Errorf("a schedule that never elapses again: a due %q with log %q, want none and nothing logged", due["a"], log.String())
	}
}

// size is what backups.repo.list says of the rig's repository D1.
func (r *runRig) size() (bytes int64, snapshots int) {
	r.t.Helper()
	out, err := r.engine.Read(context.Background(), operator, core.ActionRef{Name: ID + ".repo.list", Version: 1}, []byte("{}"))
	if err != nil {
		r.t.Fatal(err)
	}
	var l RepoList
	if err := json.Unmarshal(out, &l); err != nil || len(l.Repos) != 1 {
		r.t.Fatalf("repo.list %s: %v", out, err)
	}
	return l.Repos[0].Size, l.Repos[0].Snapshots
}

// TestNextDueOfARecreatedPlan: the runs of a deleted plan stay on record,
// and a plan created later under its name counts from its own creation.
func TestNextDueOfARecreatedPlan(t *testing.T) {
	r := newRunRig(t)
	r.run.answer = func(cmd core.Cmd) (core.CmdResult, error) {
		if len(cmd.Args) == 5 {
			return elapseAt0300(cmd)
		}
		return calendarAnswer(cmd)
	}
	r.apply("create", validPlan("a"))
	r.clock.Advance(time.Hour)
	old := r.mustRun("a")
	deleted := r.apply("delete", SlugInput{Slug: "a"})
	r.undo(deleted.ID)
	if p := r.runList(RunListInput{}).Plans[0]; p.LastSuccess != old.Start || p.NextDue != old.NextDue {
		t.Errorf("a plan put back by the undo of its deletion: %+v, want its last success %s and due time %s", p, old.Start, old.NextDue)
	}
	r.apply("delete", SlugInput{Slug: "a"})
	r.clock.Advance(60 * day)
	r.apply("create", validPlan("a"))

	// 03:00 UTC on the day after the creation, plus the hour of delay.
	const want = "2027-02-05T04:00:00Z"
	l := r.runList(RunListInput{})
	if p := l.Plans[0]; p.LastSuccess != "" || p.NextDue != want {
		t.Errorf("the new plan: %+v, want no success yet and due %s", p, want)
	}
	if len(l.Runs) != 1 || l.Runs[0].ID != old.ID {
		t.Errorf("runs %+v, want the deleted plan's run still listed", l.Runs)
	}

	r.pipe.backup = func(core.Cmd, io.Writer) error { return &platform.StreamExit{Code: 1, Stderr: "Fatal: boom"} }
	r.pipe.elapse = func(core.Cmd) (core.CmdResult, error) { return core.CmdResult{ExitCode: 1}, nil }
	if rec := r.mustRun("a"); rec.NextDue != "" {
		t.Errorf("a first run whose due time cannot be worked out is due %q, the deleted plan's", rec.NextDue)
	}
	if p := r.runList(RunListInput{}).Plans[0]; p.NextDue != want {
		t.Errorf("after a run that could not work it out the new plan is due %q, want %s", p.NextDue, want)
	}
	r.pipe.elapse = nil
	if rec := r.mustRun("a"); rec.State != RunFailed || rec.NextDue != want {
		t.Errorf("a failed run: %s, due %q; want failed and due %s", rec.State, rec.NextDue, want)
	}
	if p := r.runList(RunListInput{}).Plans[0]; p.LastSuccess != "" || p.NextDue != want {
		t.Errorf("the new plan after failed runs: %+v, want no success yet and due %s", p, want)
	}
}

// TestNextDueAfterBeingTurnedOn: a plan is not late for the runs it could
// not make while it was off, however it was turned on again.
func TestNextDueAfterBeingTurnedOn(t *testing.T) {
	ctx := context.Background()
	enable := func(r *runRig, _ core.ChangeView) { r.apply("enable", SlugInput{Slug: "a"}) }
	disable := func(r *runRig) core.ChangeView { return r.apply("disable", SlugInput{Slug: "a"}) }
	undo := func(r *runRig, cv core.ChangeView) { r.undo(cv.ID) }
	module := func(on bool) func(r *runRig) {
		return func(r *runRig) {
			r.setFlag(on)
			if err := r.m.OnEnabled(ctx, r.env(agentAdmin), on); err != nil {
				r.t.Fatal(err)
			}
		}
	}
	for name, c := range map[string]struct {
		off func(r *runRig) core.ChangeView
		on  func(r *runRig, off core.ChangeView)
	}{
		"enabled":                    {disable, enable},
		"the undo of a disable":      {disable, undo},
		"the undo of a delete":       {func(r *runRig) core.ChangeView { return r.apply("delete", SlugInput{Slug: "a"}) }, undo},
		"the module turned on again": {func(r *runRig) core.ChangeView { module(false)(r); return core.ChangeView{} }, func(r *runRig, _ core.ChangeView) { module(true)(r) }},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRunRig(t)
			r.run.answer = func(cmd core.Cmd) (core.CmdResult, error) {
				if len(cmd.Args) == 5 {
					return elapseAt0300(cmd)
				}
				return calendarAnswer(cmd)
			}
			r.apply("create", validPlan("a"))
			r.clock.Advance(time.Hour)
			success := r.mustRun("a")
			before := r.runList(RunListInput{}).Plans[0]
			if before.LastSuccess != success.Start || before.NextDue != success.NextDue || before.EnabledAt != before.Created {
				t.Fatalf("before the pause: %+v, want the run's times and enabled at its creation", before)
			}
			// An edit turns nothing on.
			edited := validPlan("a")
			edited.TimeoutSeconds = 7200
			r.apply("update", edited)
			if p := r.runList(RunListInput{}).Plans[0]; p.EnabledAt != before.EnabledAt || p.NextDue != before.NextDue {
				t.Errorf("after an edit: %+v, want enabled at %s and due %s as before", p, before.EnabledAt, before.NextDue)
			}

			off := c.off(r)
			r.clock.Advance(60 * day)
			c.on(r, off)
			on := stamp(r.clock.Now())
			// 03:00 UTC on the day after, plus the hour of delay.
			const want = "2027-02-05T04:00:00Z"
			if p := r.runList(RunListInput{}).Plans[0]; p.LastSuccess != success.Start || p.EnabledAt != on || p.NextDue != want {
				t.Errorf("turned on again: %+v, want its last success %s, enabled at %s and due %s", p, success.Start, on, want)
			}

			r.pipe.backup = func(core.Cmd, io.Writer) error { return &platform.StreamExit{Code: 1, Stderr: "Fatal: boom"} }
			r.pipe.elapse = func(core.Cmd) (core.CmdResult, error) { return core.CmdResult{ExitCode: 1}, nil }
			if rec := r.mustRun("a"); rec.NextDue != "" {
				t.Errorf("a first run whose due time cannot be worked out is due %q, from before the pause", rec.NextDue)
			}
			if p := r.runList(RunListInput{}).Plans[0]; p.NextDue != want {
				t.Errorf("after a run that could not work it out the plan is due %q, want %s", p.NextDue, want)
			}
			r.pipe.elapse = nil
			r.clock.Advance(3 * day)
			rec := r.mustRun("a")
			if p := r.runList(RunListInput{}).Plans[0]; rec.State != RunFailed || rec.NextDue != want || p.NextDue != want {
				t.Errorf("a failed run: %s, due %q, the plan %q; want failed and due %s", rec.State, rec.NextDue, p.NextDue, want)
			}
			r.pipe.backup = summaryOK
			if rec := r.mustRun("a"); rec.State != RunSucceeded || rec.NextDue != "2027-02-08T04:00:00Z" {
				t.Errorf("a success: %s, due %q; want succeeded and due the day after it", rec.State, rec.NextDue)
			}
		})
	}
}

// elapses is systemd-analyze for the schedules daily, which elapses at
// midnight, and monthly, which does on the 1st.
func elapses(cmd core.Cmd) (core.CmdResult, error) {
	if len(cmd.Args) != 5 {
		return calendarAnswer(cmd)
	}
	secs, err := strconv.ParseInt(strings.TrimPrefix(cmd.Args[2], "--base-time=@"), 10, 64)
	if err != nil {
		return core.CmdResult{}, err
	}
	base := time.Unix(secs, 0).UTC()
	next := time.Date(base.Year(), base.Month(), base.Day()+1, 0, 0, 0, 0, time.UTC)
	if cmd.Args[4] == "monthly" {
		next = time.Date(base.Year(), base.Month()+1, 1, 0, 0, 0, 0, time.UTC)
	}
	return core.CmdResult{Stdout: []byte("    Next elapse: " + next.Format("Mon 2006-01-02 15:04:05 UTC") + "\n")}, nil
}

// TestNextDueAfterAScheduleChange: a plan whose schedule or random delay is
// changed is due by the new one, counted from the change.
func TestNextDueAfterAScheduleChange(t *testing.T) {
	r := newRunRig(t)
	r.run.answer, r.pipe.elapse = elapses, elapses
	at := func(schedule string, delay int) PlanInput {
		in := validPlan("a")
		in.Schedule, in.RandomDelaySeconds = schedule, &delay
		return in
	}
	due := func(what, want string) {
		t.Helper()
		if p := r.runList(RunListInput{}).Plans[0]; p.NextDue != want {
			t.Errorf("%s: the plan is due %q, want %s", what, p.NextDue, want)
		}
	}
	fail := func(core.Cmd, io.Writer) error { return &platform.StreamExit{Code: 1, Stderr: "Fatal: boom"} }
	r.apply("create", at("daily", 0))
	r.clock.Advance(time.Hour)
	success := r.mustRun("a")
	due("a daily plan after its run", "2026-12-07T00:00:00Z")

	r.apply("update", at("monthly", 0))
	due("made monthly", "2027-01-01T00:00:00Z")
	if p := r.runList(RunListInput{}).Plans[0]; p.LastSuccess != success.Start || p.EnabledAt != p.Created {
		t.Errorf("made monthly: %+v, want its last success and the time it was turned on as before", p)
	}
	// Other changes move nothing.
	edited := at("monthly", 0)
	edited.TimeoutSeconds = 7200
	r.clock.Advance(20 * day)
	r.apply("update", edited)
	due("with another timeout", "2027-01-01T00:00:00Z")

	// Made daily again on 26 December, after its last success on the 6th.
	r.apply("update", at("daily", 0))
	due("made daily again", "2026-12-27T00:00:00Z")
	r.pipe.backup = fail
	r.clock.Advance(time.Hour)
	if rec := r.mustRun("a"); rec.State != RunFailed || rec.NextDue != "2026-12-27T00:00:00Z" {
		t.Errorf("a failed run after the change: %s, due %q; want failed and due by the new schedule from the change on", rec.State, rec.NextDue)
	}
	due("after a failed run", "2026-12-27T00:00:00Z")
	r.clock.Advance(2 * day)
	r.apply("update", at("daily", 1800))
	due("with another random delay", "2026-12-29T00:30:00Z")

	// The undo of a change is one too: 1 January is the first of a month.
	r.clock.Advance(4 * day)
	back := r.apply("update", at("monthly", 1800))
	due("made monthly in January", "2027-02-01T00:30:00Z")
	r.undo(back.ID)
	due("after the undo", "2027-01-02T00:30:00Z")

	// A due time that cannot be worked out is not taken from the old schedule.
	r.apply("update", at("monthly", 0))
	r.pipe.elapse = func(core.Cmd) (core.CmdResult, error) { return core.CmdResult{ExitCode: 1}, nil }
	r.clock.Advance(time.Hour)
	if rec := r.mustRun("a"); rec.NextDue != "" {
		t.Errorf("a first run after the change whose due time cannot be worked out is due %q, by the old schedule", rec.NextDue)
	}
	due("after a run that could not work it out", "2027-02-01T00:00:00Z")
	r.pipe.elapse, r.pipe.backup = elapses, summaryOK
	if rec := r.mustRun("a"); rec.State != RunSucceeded || rec.NextDue != "2027-02-01T00:00:00Z" {
		t.Errorf("a success: %s, due %q; want succeeded and due the first of the next month", rec.State, rec.NextDue)
	}
	due("after a success", "2027-02-01T00:00:00Z")
}

// TestScheduleChangedDuringARun: the run that is under way when a plan's
// schedule changes records a due time by the old one, which does not count.
func TestScheduleChangedDuringARun(t *testing.T) {
	r := newRunRig(t)
	r.run.answer, r.pipe.elapse = elapses, elapses
	zero := 0
	in := validPlan("a")
	in.Schedule, in.RandomDelaySeconds = "daily", &zero
	r.apply("create", in)
	r.clock.Advance(time.Hour)
	in.Schedule = "monthly"
	r.pipe.backup = func(cmd core.Cmd, stdout io.Writer) error {
		r.clock.Advance(time.Minute)
		r.apply("update", in)
		r.clock.Advance(time.Minute)
		return summaryOK(cmd, stdout)
	}
	rec := r.mustRun("a")
	if p := r.runList(RunListInput{}).Plans[0]; p.LastSuccess != rec.Start || p.NextDue != "2027-01-01T00:00:00Z" {
		t.Errorf("after the run: %+v, want its success and due by the new schedule", p)
	}
}

// TestClockThatWasAhead: a time stamped while the host's clock was ahead
// does not keep a plan from being due once the clock is right again.
func TestClockThatWasAhead(t *testing.T) {
	const ahead = 365 * day
	for name, before := range map[string]func(r *runRig){
		"a plan created then": func(r *runRig) {
			r.clock.Advance(ahead)
			r.apply("create", validPlan("a"))
			r.clock.StepBack(ahead)
		},
		"a plan turned on then": func(r *runRig) {
			r.apply("create", validPlan("a"))
			r.apply("disable", SlugInput{Slug: "a"})
			r.clock.Advance(ahead)
			r.apply("enable", SlugInput{Slug: "a"})
			r.clock.StepBack(ahead)
		},
		"a plan whose schedule changed then": func(r *runRig) {
			r.apply("create", validPlan("a"))
			r.clock.Advance(ahead)
			in := validPlan("a")
			in.Schedule = "*-*-* 03:00:00"
			r.apply("update", in)
			r.clock.StepBack(ahead)
		},
		"a plan created then that ran then": func(r *runRig) {
			r.clock.Advance(ahead)
			r.apply("create", validPlan("a"))
			r.clock.Advance(time.Hour)
			r.mustRun("a")
			r.clock.StepBack(ahead)
		},
		"an older plan that ran then": func(r *runRig) {
			r.apply("create", validPlan("a"))
			r.clock.Advance(ahead)
			r.mustRun("a")
			r.clock.StepBack(ahead)
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRunRig(t)
			r.run.answer = func(cmd core.Cmd) (core.CmdResult, error) {
				if len(cmd.Args) == 5 {
					return elapseAt0300(cmd)
				}
				return calendarAnswer(cmd)
			}
			before(r)
			r.clock.Advance(time.Hour)
			check := func(what string, rec RunRecord, success, due string) {
				t.Helper()
				p := r.runList(RunListInput{}).Plans[0]
				if rec.NextDue != due || p.NextDue != due || p.LastSuccess != success || p.Created > rec.Start || p.EnabledAt > rec.Start {
					t.Errorf("%s at %s: due %q, the plan %+v; want both due %s, last success %q and no time after the run", what, rec.Start, rec.NextDue, p, due, success)
				}
			}
			r.pipe.backup = func(core.Cmd, io.Writer) error { return &platform.StreamExit{Code: 1, Stderr: "Fatal: boom"} }
			check("a failed run", r.mustRun("a"), "", "2026-12-07T04:00:00Z")
			r.pipe.backup = summaryOK
			r.clock.Advance(day)
			rec := r.mustRun("a")
			check("a success", rec, rec.Start, "2026-12-08T04:00:00Z")
		})
	}

	t.Run("a clock set right during a run", func(t *testing.T) {
		r := newRunRig(t)
		r.clock.Advance(ahead)
		r.apply("create", validPlan("a"))
		r.pipe.backup = func(cmd core.Cmd, stdout io.Writer) error {
			r.clock.StepBack(ahead)
			return summaryOK(cmd, stdout)
		}
		rec := r.mustRun("a")
		p := r.runList(RunListInput{}).Plans[0]
		if rec.NextDue != "2026-12-07T04:00:00Z" || p.NextDue != rec.NextDue || p.LastSuccess != rec.End || rec.Start != rec.End || p.Created != rec.End {
			t.Errorf("record %+v of the plan %+v, want every time at the end %s, the only one from the right clock", rec, p, rec.End)
		}
	})
}

// TestUndoAfterTheClockWasSetRight: the creation time a run set back is no
// change to the plan, so its changes can be undone still.
func TestUndoAfterTheClockWasSetRight(t *testing.T) {
	const ahead = 365 * day
	r := newRunRig(t)
	r.clock.Advance(ahead)
	made := r.apply("create", validPlan("a"))
	r.clock.StepBack(ahead)
	r.clock.Advance(time.Hour)
	r.mustRun("a")
	off := r.apply("disable", SlugInput{Slug: "a"})
	r.mustRun("a")
	r.undo(off.ID)
	if p := r.runList(RunListInput{}).Plans; len(p) != 1 || !p[0].Enabled {
		t.Errorf("after the undo of its disabling: %+v, want the plan enabled", p)
	}
	r.mustRun("a")
	r.undo(made.ID)
	if p := r.runList(RunListInput{}).Plans; len(p) != 0 {
		t.Errorf("after the undo of its creation: %+v, want no plan", p)
	}
}

// TestPlanTurnedOnDuringARun: the run that is under way when a plan is
// turned on again leaves that time as it is.
func TestPlanTurnedOnDuringARun(t *testing.T) {
	r := newRunRig(t)
	r.apply("create", validPlan("a"))
	created := r.runList(RunListInput{}).Plans[0].Created
	r.clock.Advance(day)
	var on string
	r.pipe.backup = func(cmd core.Cmd, stdout io.Writer) error {
		r.clock.Advance(time.Minute)
		r.apply("disable", SlugInput{Slug: "a"})
		r.apply("enable", SlugInput{Slug: "a"})
		on = stamp(r.clock.Now())
		r.clock.Advance(time.Minute)
		return summaryOK(cmd, stdout)
	}
	rec := r.mustRun("a")
	if p := r.runList(RunListInput{}).Plans[0]; p.EnabledAt != on || p.Created != created || p.LastSuccess != rec.Start {
		t.Errorf("after the run %s to %s: %+v, want it created at %s and turned on at %s still", rec.Start, rec.End, p, created, on)
	}
}

func TestRunMeasuresTheRepository(t *testing.T) {
	r := newRunRig(t)
	r.apply("create", validPlan("a"))
	stats := func(n int) func(core.Cmd) (core.CmdResult, error) {
		return func(cmd core.Cmd) (core.CmdResult, error) {
			if cmd.Args[0] != "stats" {
				return core.CmdResult{}, nil
			}
			if !r.held {
				t.Errorf("restic %q ran outside the host lock", cmd.Args)
			}
			return core.CmdResult{Stdout: fmt.Appendf(nil, `{"total_size":%d,"snapshots_count":9}`, n)}, nil
		}
	}
	// The repository holds the snapshots of another plan and of a restore
	// too; the size and count are the whole repository's.
	all := func(n int) {
		snaps := make([]map[string]any, n)
		for i := range snaps {
			snaps[i] = map[string]any{"id": snapshotN(i), "time": agentT0.Format(time.RFC3339Nano), "tags": []string{"darkpanel", "plan:b", "kind:files"}}
		}
		r.lists(map[string]string{"darkpanel": listing(t, snaps...)})
	}
	want := func(when string, bytes int64, snapshots, statsCalls int) {
		t.Helper()
		if rec := r.mustRun("a"); rec.State != RunSucceeded || rec.ErrorCode != "" {
			t.Fatalf("%s: record %+v, want succeeded", when, rec)
		}
		if b, n := r.size(); b != bytes || n != snapshots {
			t.Errorf("%s: size %d and %d snapshots, want %d and %d", when, b, n, bytes, snapshots)
		}
		if got := len(r.pipe.ran("stats")); got != statsCalls {
			t.Errorf("%s: %d restic stats calls, want %d", when, got, statsCalls)
		}
	}
	r.pipe.run = stats(5000)
	all(3)
	want("first run", 5000, 3, 1)
	if got, want := bare(r.pipe.ran("stats")[0]), []string{"stats", "--mode", "raw-data", "--json", "--no-lock"}; !slices.Equal(got, want) {
		t.Errorf("restic %q, want %q", got, want)
	}
	allowedByRules(t, r.pipe.ran("stats"))

	// The count follows every run, the size at most once a day.
	r.pipe.run = stats(6000)
	all(4)
	r.clock.Advance(day - time.Second)
	want("within the day", 5000, 4, 1)
	r.clock.Advance(time.Second)
	want("a day later", 6000, 4, 2)

	// What cannot be read leaves the last one and the run succeeded. A run that
	// cannot reach the destination does not ask for the size, so the next one
	// does; a size that failed is not asked for again the same day.
	r.clock.Advance(day)
	r.pipe.list = func(cmd core.Cmd) (string, error) {
		if values(cmd.Args, "--tag")[0] == "darkpanel" {
			return "", errors.New("restic exited 1")
		}
		return "[]", nil
	}
	want("no destination", 6000, 4, 2)
	r.clock.Advance(time.Hour)
	r.pipe.run = resticFails("stats", "Fatal: unable to load index")
	all(4)
	want("an hour after no destination", 6000, 4, 3)
	r.clock.Advance(time.Hour)
	want("an hour after a failed size", 6000, 4, 3)
	r.clock.Advance(day)
	r.pipe.run = func(core.Cmd) (core.CmdResult, error) { return core.CmdResult{Stdout: []byte("not json")}, nil }
	all(5)
	want("restic answers no size", 6000, 5, 4)
}
