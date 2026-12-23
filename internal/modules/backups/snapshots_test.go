package backups

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/platform"
)

// readFake is the runner of the snapshot reads: Pipe writes out as
// restic's stdout and records the call, its order after Ensure and how
// long its context allows.
type readFake struct {
	mu     sync.Mutex
	events *[]string
	calls  []core.Cmd
	budget []time.Duration
	out    func(cmd core.Cmd) (string, error)
}

func (f *readFake) Run(context.Context, core.Cmd) (core.CmdResult, error) {
	return core.CmdResult{}, errors.New("readFake: unexpected Run")
}

func (f *readFake) Stream(context.Context, string, []string, func([]byte) error) error {
	return errors.New("readFake: Stream")
}

func (f *readFake) Pipe(ctx context.Context, cmd core.Cmd, _ io.Reader, stdout io.Writer) error {
	f.mu.Lock()
	f.calls = append(f.calls, cmd)
	*f.events = append(*f.events, "restic "+cmd.Args[0])
	var left time.Duration
	if dl, ok := ctx.Deadline(); ok {
		left = time.Until(dl)
	}
	f.budget = append(f.budget, left)
	f.mu.Unlock()
	out, err := f.out(cmd)
	if err != nil {
		return err
	}
	// In pieces, as a program writes: a line may span two writes.
	for len(out) > 0 {
		n := min(len(out), 4093)
		if _, err := io.WriteString(stdout, out[:n]); err != nil {
			return err
		}
		out = out[n:]
	}
	return nil
}

// ensureFake is the pinned restic at path. budget is how long the last call's
// context allows. With wait set, another caller is downloading restic, and
// the call's context ends in wait.
type ensureFake struct {
	events *[]string
	path   string
	budget time.Duration
	wait   func()
}

func (e *ensureFake) Ensure(ctx context.Context, _ string) (string, error) {
	*e.events = append(*e.events, "ensure")
	e.budget = 0
	if dl, ok := ctx.Deadline(); ok {
		e.budget = time.Until(dl)
	}
	if e.wait != nil {
		e.wait()
		return "", ctx.Err()
	}
	return e.path, nil
}

type snapRig struct {
	*runRig
	fake   *readFake
	tools  *ensureFake
	events []string
}

var viewer = core.Principal{Actor: "user:u3", UserID: "u3", Scope: core.ScopeRead, Source: "test"}

func newSnapRig(t *testing.T) *snapRig {
	t.Helper()
	r := &snapRig{runRig: newRunRig(t)}
	r.fake = &readFake{events: &r.events}
	r.tools = &ensureFake{events: &r.events, path: platform.ResticPath()}
	return r
}

func (r *snapRig) readEnv() core.Env {
	env := r.env(viewer)
	env.Exec, env.Tools = r.fake, r.tools
	return env
}

func (r *snapRig) list(cursor string) SnapshotList {
	r.t.Helper()
	out, err := snapshotList{}.Read(context.Background(), r.readEnv(), SnapshotListInput{Repo: "D1", Cursor: cursor})
	if err != nil {
		r.t.Fatal(err)
	}
	return out
}

func (r *snapRig) ls(snapshot, dir, cursor string) SnapshotLs {
	r.t.Helper()
	out, err := snapshotLs{}.Read(context.Background(), r.readEnv(), SnapshotLsInput{Repo: "D1", Snapshot: snapshot, Path: dir, Cursor: cursor})
	if err != nil {
		r.t.Fatal(err)
	}
	return out
}

func snapID(i int) string { return fmt.Sprintf("%064x", i+1) }

// resticSnap is one entry of restic snapshots --json.
func resticSnap(i int, at time.Time, tags ...string) map[string]any {
	return map[string]any{"id": snapID(i), "short_id": snapID(i)[:8], "time": at.Format(time.RFC3339Nano),
		"paths": []string{"/srv", "/etc/app"}, "hostname": runHost, "tags": tags,
		"summary": map[string]any{"total_bytes_processed": 1000 + i}}
}

func TestSnapshotListPages(t *testing.T) {
	r := newSnapRig(t)
	ctx := context.Background()
	base := agentT0.Add(-48 * time.Hour)
	var snaps []map[string]any
	for i := range 446 {
		snaps = append(snaps, resticSnap(i, base.Add(time.Duration(i)*time.Minute), "darkpanel", "plan:nightly", "kind:files"))
	}
	at := func(i int) time.Time { return base.Add(time.Duration(i) * time.Minute) }
	// 446 a stop-marked volume; 447 a dump a run names succeeded; 448 one a
	// run names failed; 449 one no record names; 450 a restore's
	// pre-restore dump; 451 a pre-restore snapshot of files; 452 what a dump
	// that was cut short left.
	snaps = append(snaps,
		resticSnap(446, at(446), "darkpanel", "plan:nightly", "kind:volume", "volume:appdata"),
		resticSnap(447, at(447), "darkpanel", "plan:nightly", "kind:db", "instance:main", "db:shop"),
		resticSnap(448, at(448), "darkpanel", "plan:nightly", "kind:db", "instance:main", "db:cut"),
		resticSnap(449, at(449), "darkpanel", "plan:nightly", "kind:db", "instance:main", "db:stray"),
		resticSnap(450, at(450), "darkpanel", "pre-restore", "restore-of:nightly", "kind:db", "instance:main", "db:shop"),
		resticSnap(451, at(451), "darkpanel", "pre-restore", "restore-of:nightly"),
		resticSnap(452, at(452), "darkpanel", "plan:nightly", "kind:db", "instance:main", "db:cut"))
	r.begin("D1", "nightly", "main", "cut", at(452))
	raw, err := json.Marshal(snaps)
	if err != nil {
		t.Fatal(err)
	}
	r.fake.out = func(core.Cmd) (string, error) { return string(raw) + "\n", nil }
	record, err := json.Marshal([]SnapshotRun{
		{ID: snapID(0), Kind: "files", Source: "/srv, volume appdata", State: RunSucceeded},
		{ID: snapID(447), Kind: "db", Source: "main/shop", State: RunSucceeded},
		{ID: snapID(448), Kind: "db", Source: "main/cut", State: RunFailed},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.db.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO backups_runs (id, plan, started_at, ended_at, state, snapshots_json)
			VALUES ('01JE0000000000000000000A00', 'nightly', ?, ?, 'partial', ?)`,
			agentT0.Format(timeFormat), agentT0.Format(timeFormat), string(record)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO backups_restores (id, change_id, kind, snapshot, target, pre_restore_snapshot, created_at)
			VALUES ('r1', 'c1', 'db', ?, 'main/shop', ?, ?)`, snapID(447), snapID(450), agentT0.Format(timeFormat))
		return err
	}); err != nil {
		t.Fatal(err)
	}

	p1 := r.list("")
	if len(p1.Snapshots) != 200 || p1.Cursor == "" {
		t.Fatalf("page 1: %d snapshots, cursor %q; want 200 and a cursor", len(p1.Snapshots), p1.Cursor)
	}
	want := []Snapshot{
		{ID: snapID(451), Time: at(451), Kind: "files", Source: "/srv, /etc/app", Size: 1451, PreRestoreOf: "nightly"},
		{ID: snapID(450), Time: at(450), Kind: "db", Source: "main/shop", Size: 1450, PreRestoreOf: "nightly"},
		{ID: snapID(449), Time: at(449), Plan: "nightly", Kind: "db", Source: "main/stray", Size: 1449, Unconfirmed: true},
		{ID: snapID(447), Time: at(447), Plan: "nightly", Kind: "db", Source: "main/shop", Size: 1447},
		{ID: snapID(446), Time: at(446), Plan: "nightly", Kind: "volume", Source: "volume appdata", Size: 1446},
		{ID: snapID(445), Time: at(445), Plan: "nightly", Kind: "files", Source: "/srv, /etc/app", Size: 1445},
	}
	if got := p1.Snapshots[:6]; !slices.Equal(got, want) {
		t.Errorf("newest six:\n%+v\nwant\n%+v", got, want)
	}
	p2 := r.list(p1.Cursor)
	if len(p2.Snapshots) != 200 || p2.Cursor == "" {
		t.Fatalf("page 2: %d snapshots, cursor %q; want 200 and a cursor", len(p2.Snapshots), p2.Cursor)
	}
	p3 := r.list(p2.Cursor)
	if len(p3.Snapshots) != 51 || p3.Cursor != "" {
		t.Fatalf("page 3: %d snapshots, cursor %q; want 51 and none", len(p3.Snapshots), p3.Cursor)
	}
	all := slices.Concat(p1.Snapshots, p2.Snapshots, p3.Snapshots)
	seen := map[string]bool{}
	for i, s := range all {
		if seen[s.ID] {
			t.Fatalf("snapshot %s is on two pages", s.ID)
		}
		seen[s.ID] = true
		if i > 0 && !s.Time.Before(all[i-1].Time) {
			t.Fatalf("snapshot %d at %s follows %s: want newest first", i, s.Time, all[i-1].Time)
		}
	}
	if seen[snapID(448)] || seen[snapID(452)] {
		t.Error("a dump that a run names failed, or one that was cut short, is listed")
	}
	// The record's own source is shown for a snapshot a run names.
	if last := all[len(all)-1]; last.ID != snapID(0) || last.Source != "/srv, volume appdata" {
		t.Errorf("oldest %+v: want snapshot 0 with its run record's source", last)
	}
	if _, err := (snapshotList{}).Read(ctx, r.readEnv(), SnapshotListInput{Repo: "D1", Cursor: "not a cursor"}); errcode.From(err).Code != errcode.InvalidInput {
		t.Errorf("a cursor that is none: %v, want %s", err, errcode.InvalidInput)
	}
	if _, err := (snapshotList{}).Read(ctx, r.readEnv(), SnapshotListInput{Repo: "nope"}); errcode.From(err).Code != errcode.NotFound {
		t.Errorf("an unknown repository: %v, want %s", err, errcode.NotFound)
	}
}

// Two hosts can use one repository, and their plans can have the same name and
// sources, so the list tells the snapshots of the other one.
func TestSnapshotListTellsAnotherHostsSnapshots(t *testing.T) {
	r := newSnapRig(t)
	mine := resticSnap(1, agentT0.Add(-time.Hour), "darkpanel", "plan:nightly", "kind:files")
	theirs := resticSnap(0, agentT0.Add(-2*time.Hour), "darkpanel", "plan:nightly", "kind:files")
	theirs["hostname"] = otherHost
	raw, err := json.Marshal([]map[string]any{mine, theirs})
	if err != nil {
		t.Fatal(err)
	}
	r.fake.out = func(core.Cmd) (string, error) { return string(raw) + "\n", nil }
	if l := r.list("").Snapshots; len(l) != 2 || l[0].OtherHost || !l[1].OtherHost {
		t.Errorf("listed %+v, want the second marked as another host's", l)
	}
}

// The list says which snapshots lack files: the tag tells it on every host, and
// the run's record when the tag could not be set.
func TestSnapshotListSaysWhatIsIncomplete(t *testing.T) {
	r := newSnapRig(t)
	raw, err := json.Marshal([]map[string]any{
		resticSnap(3, agentT0.Add(-1*time.Hour), "darkpanel", "plan:nightly", "kind:files", "incomplete"),
		resticSnap(2, agentT0.Add(-2*time.Hour), "darkpanel", "plan:nightly", "kind:volume", "volume:appdata"),
		resticSnap(1, agentT0.Add(-3*time.Hour), "darkpanel", "plan:nightly", "kind:volume", "volume:pgdata"),
		resticSnap(0, agentT0.Add(-4*time.Hour), "darkpanel", "plan:nightly", "kind:files"),
	})
	if err != nil {
		t.Fatal(err)
	}
	r.fake.out = func(core.Cmd) (string, error) { return string(raw) + "\n", nil }
	r.addRun("nightly", agentT0,
		SnapshotRun{ID: snapID(2), Kind: "volume", Source: "volume appdata", State: RunPartial, Incomplete: true},
		// Its containers did not start again.
		SnapshotRun{ID: snapID(1), Kind: "volume", Source: "volume pgdata", State: RunPartial})
	var got []string
	for _, s := range r.list("").Snapshots {
		if s.Incomplete {
			got = append(got, s.ID)
		}
	}
	if want := []string{snapID(3), snapID(2)}; !slices.Equal(got, want) {
		t.Errorf("incomplete: %q, want %q", got, want)
	}
}

func TestSnapshotLsPages(t *testing.T) {
	r := newSnapRig(t)
	var b strings.Builder
	b.WriteString(`{"time":"2026-12-06T03:00:00Z","paths":["/srv"],"id":"` + snapshotA + `","struct_type":"snapshot","message_type":"snapshot"}` + "\n")
	node := func(p, typ string, size int) {
		name := p[strings.LastIndex(p, "/")+1:]
		fmt.Fprintf(&b, `{"name":%q,"type":%q,"path":%q,"size":%d,"mtime":"2026-12-05T10:00:00.5Z","struct_type":"node","message_type":"node"}`+"\n",
			name, typ, p, size)
	}
	node("/srv/data", "dir", 0)
	// Out of order and with a deeper level between, as nothing promises
	// restic's order.
	for i := 4499; i >= 0; i-- {
		node(fmt.Sprintf("/srv/data/f%04d", i), "file", i)
		if i%1000 == 0 {
			node(fmt.Sprintf("/srv/data/f%04d/deeper", i), "file", 1)
		}
	}
	r.fake.out = func(core.Cmd) (string, error) { return b.String(), nil }

	p1 := r.ls(snapshotA, "/srv/data", "")
	if len(p1.Entries) != 2000 || p1.Cursor == "" {
		t.Fatalf("page 1: %d entries, cursor %q; want 2000 and a cursor", len(p1.Entries), p1.Cursor)
	}
	mtime := time.Date(2026, 12, 5, 10, 0, 0, 500_000_000, time.UTC)
	if want := (SnapshotEntry{Name: "f0000", Type: "file", Size: 0, ModTime: mtime}); p1.Entries[0] != want {
		t.Errorf("first entry %+v, want %+v", p1.Entries[0], want)
	}
	p2 := r.ls(snapshotA, "/srv/data", p1.Cursor)
	if len(p2.Entries) != 2000 || p2.Cursor == "" {
		t.Fatalf("page 2: %d entries, cursor %q; want 2000 and a cursor", len(p2.Entries), p2.Cursor)
	}
	p3 := r.ls(snapshotA, "/srv/data", p2.Cursor)
	if len(p3.Entries) != 500 || p3.Cursor != "" {
		t.Fatalf("page 3: %d entries, cursor %q; want 500 and none", len(p3.Entries), p3.Cursor)
	}
	for i, e := range slices.Concat(p1.Entries, p2.Entries, p3.Entries) {
		if want := fmt.Sprintf("f%04d", i); e.Name != want {
			t.Fatalf("entry %d is %q, want %q: only that level, in name order", i, e.Name, want)
		}
	}
	if got := operands(r.fake.calls[0].Args); !slices.Equal(got, []string{snapshotA, "/srv/data"}) {
		t.Errorf("ls operands %q, want the snapshot and the directory", got)
	}

	ctx := context.Background()
	for _, in := range []SnapshotLsInput{
		{Repo: "D1", Snapshot: "latest", Path: "/srv"},
		{Repo: "D1", Snapshot: snapshotA, Path: "srv"},
		{Repo: "D1", Snapshot: snapshotA, Path: "/srv/../etc"},
		{Repo: "D1", Snapshot: snapshotA, Path: "/srv", Cursor: "%%"},
	} {
		if _, err := (snapshotLs{}).Read(ctx, r.readEnv(), in); errcode.From(err).Code != errcode.InvalidInput {
			t.Errorf("ls %+v: %v, want %s", in, err, errcode.InvalidInput)
		}
	}
}

func TestSnapshotReadsNoLockAndEnsure(t *testing.T) {
	r := newSnapRig(t)
	r.fake.out = func(cmd core.Cmd) (string, error) {
		if cmd.Args[0] == "snapshots" {
			return "[]\n", nil
		}
		return "", nil
	}
	check := func(label, sub string) {
		t.Helper()
		if !slices.Equal(r.events, []string{"ensure", "restic " + sub}) {
			t.Errorf("%s: %q, want Ensure then restic %s", label, r.events, sub)
		}
		c := r.fake.calls[len(r.fake.calls)-1]
		if c.Path != r.tools.path || !slices.Contains(c.Args, "--no-lock") || !slices.Contains(c.Args, "--json") {
			t.Errorf("%s: ran %s %q, want %s with --no-lock and --json", label, c.Path, c.Args, r.tools.path)
		}
		if got := r.fake.budget[len(r.fake.budget)-1]; got <= 110*time.Second || got > 2*time.Minute {
			t.Errorf("%s: restic had %s, want 2 minutes", label, got)
		}
		if c.Env["RESTIC_PASSWORD"] != repoPassword {
			t.Errorf("%s: restic was not given the repository's password", label)
		}
		r.events = nil
	}
	r.list("")
	check("list", "snapshots")
	r.ls(snapshotA, "/", "")
	check("ls", "ls")

	// The production exec rules allow both vectors; the cancelled context
	// keeps the runner from starting anything.
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, c := range r.fake.calls {
		err := platform.NewRunner(platform.ProductionRules()).Pipe(cancelled, c, nil, io.Discard)
		if err == nil || strings.Contains(err.Error(), "not allowed") || strings.Contains(err.Error(), "allowlist") {
			t.Errorf("restic %q under the production rules: %v", c.Args, err)
		}
	}

	// The pin moved: the reads run the binary Ensure answers now.
	r.tools.path = platform.ToolsDir + "/restic-99.0.0"
	r.list("")
	check("list after the pin moved", "snapshots")
	r.ls(snapshotA, "/", "")
	check("ls after the pin moved", "ls")

	for _, name := range []string{"snapshot.list", "snapshot.ls"} {
		var found bool
		for _, d := range Module().Manifest().Actions {
			if d.Spec.Name == ID+"."+name {
				found = true
				if d.Spec.Class != core.ClassRead || d.Spec.Side != core.SideAgent || d.Spec.MinScope != core.ScopeRead {
					t.Errorf("%s is registered %+v: want an agent read at read scope", name, d.Spec)
				}
			}
		}
		if !found {
			t.Errorf("backups.%s is not registered", name)
		}
	}

	// A restic failure carries no secret, and restic's own words, which
	// name the location, only for an admin of the host.
	const location = "s3:https://minio:9000/b/p/web-1"
	r.fake.out = func(core.Cmd) (string, error) {
		return "", &platform.StreamExit{Path: r.tools.path, Code: 1,
			Stderr: "Fatal: unable to open repository at " + location + " with " + repoPassword}
	}
	_, err := snapshotList{}.Read(context.Background(), r.readEnv(), SnapshotListInput{Repo: "D1"})
	if d := errcode.From(err).Detail; err == nil || strings.Contains(d, repoPassword) || strings.Contains(d, location) {
		t.Errorf("a viewer's failed list: %v, want an error without the password and the location", err)
	}
	env := r.readEnv()
	env.Principal = agentAdmin
	_, err = snapshotLs{}.Read(context.Background(), env, SnapshotLsInput{Repo: "D1", Snapshot: snapshotA})
	if d := errcode.From(err).Detail; strings.Contains(d, repoPassword) || !strings.Contains(d, location) {
		t.Errorf("an admin's failed ls: %v, want restic's words without the password", err)
	}
}

// TestSlowRepositoriesAreWaitedFor: the API waits for the answer of an action
// as long as it declares, which covers the limits of the handler. The time
// limit of restic counts from before its download, which nothing else bounds
// as short.
func TestSlowRepositoriesAreWaitedFor(t *testing.T) {
	specs := map[string]core.ActionSpec{}
	for _, d := range Module().Manifest().Actions {
		specs[d.Spec.Name] = d.Spec
	}
	limited := func(what string, tools *ensureFake) {
		t.Helper()
		if tools.budget <= 110*time.Second || tools.budget > snapshotReadTimeout {
			t.Errorf("%s: restic's download had %s, want what is left of %s", what, tools.budget, snapshotReadTimeout)
		}
	}
	r := newSnapRig(t)
	r.fake.out = func(cmd core.Cmd) (string, error) {
		if cmd.Args[0] == "snapshots" {
			return "[]", nil
		}
		return "", nil
	}
	r.list("")
	limited("backups.snapshot.list", r.tools)
	r.ls(snapshotA, "/", "")
	limited("backups.snapshot.ls", r.tools)

	p := newInplaceRig(t)
	env := p.env(agentAdmin)
	tools := &ensureFake{events: new([]string), path: platform.ResticPath()}
	env.Exec, env.Tools = p.fake, tools
	in := RestoreInplaceInput{Repo: "D1", Snapshot: snapID(0), Kind: "files"}
	if _, err := (restoreInplace{m: p.mod}).Plan(context.Background(), env, in); err != nil {
		t.Fatal(err)
	}
	limited("the plan of backups.restore.inplace", tools)

	ctx, cancel := context.WithCancel(context.Background())
	r.tools.wait = cancel
	_, err := snapshotList{}.Read(ctx, r.readEnv(), SnapshotListInput{Repo: "D1"})
	if e := errcode.From(err); e.Code != errcode.DeadlineExceeded || !strings.Contains(e.Detail, "download") {
		t.Errorf("a list that ran out of time while restic was downloaded: %v, want an error that says so", err)
	}
	ctx, cancel = context.WithCancel(context.Background())
	tools.wait = cancel
	_, err = restoreInplace{m: p.mod}.Plan(ctx, env, in)
	if e := errcode.From(err); e.Code != errcode.DeadlineExceeded || !strings.Contains(e.Detail, "download") {
		t.Errorf("a plan that ran out of time while restic was downloaded: %v, want an error that says so", err)
	}

	// The first test of a destination on a host is where restic is downloaded,
	// so it gets the whole time of a download: one cut short starts anew.
	tools.wait = nil
	env = core.Env{Exec: &fakeRunner{answer: answers(map[string]core.CmdResult{"cat config": noRepo})}, Tools: tools}
	test := ProbeInput{Target: s3Target(), Secret: repoSecret}
	if _, err := probe(context.Background(), env, test); err != nil {
		t.Fatal(err)
	}
	if most := platform.ToolDownloadTimeout; tools.budget <= most-10*time.Second || tools.budget > most {
		t.Errorf("the test of a destination: restic's download had %s, want %s", tools.budget, most)
	}
	ctx, cancel = context.WithCancel(context.Background())
	tools.wait = cancel
	_, err = probe(ctx, env, test)
	if e := errcode.From(err); e.Code != errcode.DeadlineExceeded || !strings.Contains(e.Detail, "download") {
		t.Errorf("a test that ran out of time while restic was downloaded: %v, want an error that says so", err)
	}

	for name, takes := range map[string]time.Duration{
		"backups.snapshot.list": snapshotReadTimeout, "backups.snapshot.ls": snapshotReadTimeout,
		// It also asks the instance of a dump about its users and databases, and
		// reads the start of the dump.
		"backups.restore.inplace":  snapshotReadTimeout + instanceAskTimeout + dumpHeadTimeout,
		"backups.destination.test": platform.ToolDownloadTimeout + probeTimeout,
	} {
		if s, ok := specs[name]; !ok || s.AnswerLimit() < takes {
			t.Errorf("%s declares that it may take %s to answer, and its own limits let it take %s", name, s.AnswerLimit(), takes)
		}
	}
}
