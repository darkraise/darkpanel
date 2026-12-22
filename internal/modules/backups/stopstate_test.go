package backups

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/darkraise/darkpanel/internal/agent/runtime"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/modules/databases"
	"github.com/darkraise/darkpanel/internal/platform"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

const (
	pgdataPath = "/var/lib/docker/volumes/pgdata/_data"
	// pg1Volume is the data volume of the managed instance pg1.
	pg1Volume = "darkpanel-db-pg1-data"
)

// stopDocker is a Docker daemon whose volume pgdata is mounted by running
// containers c1 and c2 and stopped c3 of project shop. It logs every stop
// and start, and the rig's restic backups, in one ordered list.
type stopDocker struct {
	mu        sync.Mutex
	events    []string
	failStart map[string]bool
	failStop  map[string]bool
	// stopped are the containers a stop left exited until a start, stopping
	// those a stop is still taking down, which a start leaves as they are.
	stopped, stopping map[string]bool
	onStop            func(id string)
	onStart           func(id string)
	// users, when set, answers the list of the containers that mount
	// pgdata in place of c1, c2 and c3.
	users func() string
	sock  string
}

func (d *stopDocker) add(e string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.events = append(d.events, e)
}

func (d *stopDocker) take() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := d.events
	d.events = nil
	return out
}

func (d *stopDocker) setStopping(id string, on bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.stopping[id] = on
}

func (d *stopDocker) isStopping(id string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.stopping[id]
}

// down are the containers that a stop left exited, once no stop is under
// way.
func (d *stopDocker) down() []string {
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		d.mu.Lock()
		busy, out := slices.Contains(slices.Collect(maps.Values(d.stopping)), true), slices.Sorted(maps.Keys(d.stopped))
		d.mu.Unlock()
		if !busy {
			return out
		}
	}
	return []string{"a stop never ended"}
}

// serveDocker serves mux on a Unix socket and returns its path.
func serveDocker(t *testing.T, mux *http.ServeMux) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "dk")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "d.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(mux)
	_ = srv.Listener.Close()
	srv.Listener = l
	srv.Start()
	t.Cleanup(srv.Close)
	return sock
}

// useStopDocker points the rig's Docker at a stopDocker and logs each
// restic backup there by its tags.
func (r *runRig) useStopDocker() *stopDocker {
	r.t.Helper()
	d := &stopDocker{failStart: map[string]bool{}, failStop: map[string]bool{}, stopped: map[string]bool{}, stopping: map[string]bool{}}
	volumes := map[string]string{
		"pgdata":   `{"Name":"pgdata","Driver":"local","Mountpoint":"` + pgdataPath + `"}`,
		"cache":    `{"Name":"cache","Driver":"local","Mountpoint":"/var/lib/docker/volumes/cache/_data"}`,
		"appdata":  `{"Name":"appdata","Driver":"local","Mountpoint":"` + appdataPath + `"}`,
		"rootbind": `{"Name":"rootbind","Driver":"local","Mountpoint":"/var/lib/docker/volumes/rootbind/_data","Options":{"type":"none","o":"bind","device":"/"}}`,
		"data":     `{"Name":"data","Driver":"local","Mountpoint":"/var/lib/docker/volumes/data/_data","Options":{"type":"none","o":"bind","device":"/data/lib"}}`,
		"disk":     `{"Name":"disk","Driver":"local","Mountpoint":"/var/lib/docker/volumes/disk/_data","Options":{"type":"ext4","device":"/dev/sdb1"}}`,
		pg1Volume:  `{"Name":"` + pg1Volume + `","Driver":"local","Mountpoint":"/var/lib/docker/volumes/` + pg1Volume + `/_data"}`,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /version", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"Version":"29.9.1","ApiVersion":"1.49","MinAPIVersion":"1.44"}`)
	})
	mux.HandleFunc("GET /v1.49/volumes/{name}", func(w http.ResponseWriter, req *http.Request) {
		v, ok := volumes[req.PathValue("name")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"no such volume"}`)
			return
		}
		_, _ = io.WriteString(w, v)
	})
	mux.HandleFunc("GET /v1.49/containers/json", func(w http.ResponseWriter, req *http.Request) {
		var f map[string][]string
		if err := json.Unmarshal([]byte(req.URL.Query().Get("filters")), &f); err != nil || req.URL.Query().Get("all") != "1" {
			r.t.Errorf("container list %s, want every container filtered by volume", req.URL.RawQuery)
		}
		switch {
		case slices.Equal(f["volume"], []string{"cache"}):
			_, _ = io.WriteString(w, `[{"Id":"c5","State":"running","Labels":{"com.docker.compose.project":"web"}}]`)
			return
		case !slices.Equal(f["volume"], []string{"pgdata"}):
			_, _ = io.WriteString(w, `[]`)
			return
		case d.users != nil:
			_, _ = io.WriteString(w, d.users())
			return
		}
		state := func(id string) string {
			d.mu.Lock()
			defer d.mu.Unlock()
			if d.stopped[id] {
				return "exited"
			}
			return "running"
		}
		_, _ = io.WriteString(w, `[{"Id":"c1","State":"`+state("c1")+`","Labels":{"com.docker.compose.project":"shop"}},`+
			`{"Id":"c2","State":"`+state("c2")+`","Labels":{"com.docker.compose.project":"shop"}},`+
			`{"Id":"c3","State":"exited","Labels":{"com.docker.compose.project":"shop"}}]`)
	})
	mux.HandleFunc("POST /v1.49/containers/{id}/stop", func(w http.ResponseWriter, req *http.Request) {
		id := req.PathValue("id")
		d.add("stop " + id + " t=" + req.URL.Query().Get("t"))
		// Docker goes on with a stop whose caller has left.
		d.setStopping(id, true)
		if d.onStop != nil {
			d.onStop(id)
		}
		d.setStopping(id, false)
		if d.failStop[id] {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"message":"cannot stop"}`)
			return
		}
		d.mu.Lock()
		d.stopped[id] = true
		d.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /v1.49/containers/{id}/start", func(w http.ResponseWriter, req *http.Request) {
		id := req.PathValue("id")
		d.add("start " + id)
		if d.onStart != nil {
			d.onStart(id)
		}
		switch {
		case d.isStopping(id):
			w.WriteHeader(http.StatusNotModified)
		case id == "gone":
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"no such container"}`)
		case d.failStart[id]:
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"message":"cannot start"}`)
		default:
			d.mu.Lock()
			delete(d.stopped, id)
			d.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		}
	})
	d.sock = serveDocker(r.t, mux)
	r.deps.Docker = dockerapi.New(d.sock)
	r.pipe.backup = func(cmd core.Cmd, stdout io.Writer) error {
		d.add("restic " + strings.Join(values(cmd.Args, "--tag"), " "))
		return summaryOK(cmd, stdout)
	}
	for _, v := range []string{"pgdata", "cache", "rootbind", "disk"} {
		rigVolumes[v] = true
	}
	r.t.Cleanup(func() {
		for _, v := range []string{"pgdata", "cache", "rootbind", "disk"} {
			delete(rigVolumes, v)
		}
	})
	return d
}

// stopFile reads the rig's stop-state file name.
func (r *planRig) stopFile(name string) (stopState, bool) {
	r.t.Helper()
	b, err := os.ReadFile(filepath.Join(r.stateDir, name)) //nolint:gosec // G304: the test's temporary tree
	if errors.Is(err, os.ErrNotExist) {
		return stopState{}, false
	}
	if err != nil {
		r.t.Fatal(err)
	}
	var st stopState
	if err := json.Unmarshal(b, &st); err != nil {
		r.t.Fatalf("stop-state file %s: %v: %s", name, err, b)
	}
	return st, true
}

// putStopFile writes the stop-state file name as a run or restore would.
func (r *planRig) putStopFile(name, content string) {
	r.t.Helper()
	tree, err := openStateTree()
	if err != nil {
		r.t.Fatal(err)
	}
	if err := tree.WriteFile(name, []byte(content), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

// holdLock gives key to owner as a run or a change would.
func (r *planRig) holdLock(key, owner string) {
	r.t.Helper()
	if err := r.db.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO core_locks (key, owner) VALUES (?, ?)`, key, owner)
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
}

// lockRows are the lock rows, "key owner", sorted.
func (r *planRig) lockRows() []string {
	r.t.Helper()
	rows, err := r.db.Read().Query(`SELECT key, owner FROM core_locks ORDER BY key`)
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var k, o string
		if err := rows.Scan(&k, &o); err != nil {
			r.t.Fatal(err)
		}
		out = append(out, k+" "+o)
	}
	return out
}

func stopPlan(slug string, paths ...string) PlanInput {
	in := validPlan(slug)
	in.Sources = Sources{Paths: paths, Volumes: []VolumeSource{{Name: "pgdata", StopContainers: true}}}
	return in
}

func TestStopMarkedVolume(t *testing.T) {
	r := newRunRig(t)
	d := r.useStopDocker()
	r.apply("create", stopPlan("a"))
	want := stopState{Unit: "darkpanel-backup-a.service", Containers: []string{"c1", "c2"}}
	d.onStop = func(id string) {
		if got := r.lockRows(); !slices.Equal(got, []string{"compose:shop backup-run:a"}) {
			t.Errorf("stopping %s with lock rows %q, want compose:shop held by the run", id, got)
		}
		if st, ok := r.stopFile("a.stopped"); !ok || st.Unit != want.Unit || !slices.Equal(st.Containers, want.Containers) {
			t.Errorf("stopping %s with stop-state file %+v (%v), want %+v", id, st, ok, want)
		}
	}
	d.onStart = func(id string) {
		if _, ok := r.stopFile("a.stopped"); !ok {
			t.Errorf("starting %s after the stop-state file was cleared", id)
		}
	}

	rec, err := Run(context.Background(), r.deps, "a")
	if err != nil {
		t.Fatal(err)
	}
	wantEvents := []string{"stop c1 t=60", "stop c2 t=60", "restic darkpanel,plan:a,kind:volume,volume:pgdata", "start c1", "start c2"}
	if got := d.take(); !slices.Equal(got, wantEvents) {
		t.Errorf("events %q, want %q", got, wantEvents)
	}
	if c := r.pipe.ran("backup")[0]; !slices.Equal(operands(c.Args), []string{pgdataPath}) || !slices.Contains(values(c.Args, "--exclude"), "/etc/darkpanel") {
		t.Errorf("volume backup %q, want the mount point with the fixed excludes", c.Args)
	}
	if _, ok := r.stopFile("a.stopped"); ok {
		t.Error("the stop-state file is still there after the run")
	}
	if got := r.lockRows(); len(got) != 0 {
		t.Errorf("lock rows %q after the run, want none", got)
	}
	wantSnap := SnapshotRun{ID: snapshotA, Kind: "volume", Source: "volume pgdata", Files: 14, BytesAdded: 2048, State: RunSucceeded}
	if rec.State != RunSucceeded || len(rec.Snapshots) != 1 || rec.Snapshots[0] != wantSnap {
		t.Errorf("record %+v, want succeeded with %+v", rec, wantSnap)
	}
}

func TestStopMarkedVolumeFailure(t *testing.T) {
	r := newRunRig(t)
	d := r.useStopDocker()
	r.apply("create", stopPlan("a"))
	r.pipe.backup = func(cmd core.Cmd, stdout io.Writer) error {
		d.add("restic")
		_, _ = io.WriteString(stdout, `{"message_type":"status","percent_done":0.3}`+"\n")
		return &platform.StreamExit{Path: cmd.Path, Code: 1, Stderr: "Fatal: unable to save snapshot: connection reset"}
	}

	rec, err := Run(context.Background(), r.deps, "a")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := d.take(), []string{"stop c1 t=60", "stop c2 t=60", "restic", "start c1", "start c2"}; !slices.Equal(got, want) {
		t.Errorf("events %q, want %q", got, want)
	}
	if _, ok := r.stopFile("a.stopped"); ok {
		t.Error("the stop-state file is still there after the run")
	}
	if got := r.lockRows(); len(got) != 0 {
		t.Errorf("lock rows %q after the run, want none", got)
	}
	s := rec.Snapshots
	if rec.State != RunFailed || len(s) != 1 || s[0].Kind != "volume" || s[0].State != RunFailed || !strings.Contains(s[0].Cause, "connection reset") {
		t.Errorf("record %+v, want the volume snapshot failed", rec)
	}

	// A start failing after restic failed keeps restic's cause first.
	d.failStart["c1"] = true
	rec, err = Run(context.Background(), r.deps, "a")
	if err != nil {
		t.Fatal(err)
	}
	if c := rec.Snapshots[0].Cause; !strings.HasPrefix(c, "Fatal: unable to save snapshot") || !strings.Contains(c, "c1") {
		t.Errorf("cause %q, want restic's failure then the start failure", c)
	}
}

// TestStopMarkedVolumeNotStarted: a container that will not start again
// keeps the file and the lock rows for finish, and the run says so.
func TestStopMarkedVolumeNotStarted(t *testing.T) {
	r := newRunRig(t)
	d := r.useStopDocker()
	d.failStart["c2"] = true
	r.apply("create", stopPlan("a"))

	rec, err := Run(context.Background(), r.deps, "a")
	if err != nil {
		t.Fatal(err)
	}
	if st, ok := r.stopFile("a.stopped"); !ok || !slices.Equal(st.Containers, []string{"c2"}) {
		t.Errorf("stop-state file %+v (%v), want c2 left for finish", st, ok)
	}
	if got := r.lockRows(); !slices.Equal(got, []string{"compose:shop backup-run:a"}) {
		t.Errorf("lock rows %q, want compose:shop kept for finish", got)
	}
	s := rec.Snapshots
	if rec.State != RunPartial || len(s) != 1 || s[0].ID != snapshotA || s[0].State != RunPartial || !strings.Contains(s[0].Cause, "c2") {
		t.Errorf("record %+v, want the snapshot saved and partial, naming c2", rec)
	}
}

// TestStopMarkedVolumesShareFile: a container the first volume could not
// start keeps the plan's file and rows; the next volume tries it again and,
// while it still fails, stops nothing and overwrites nothing.
func TestStopMarkedVolumesShareFile(t *testing.T) {
	r := newRunRig(t)
	d := r.useStopDocker()
	d.failStart["c2"] = true
	in := stopPlan("a")
	in.Sources.Volumes = append(in.Sources.Volumes, VolumeSource{Name: "cache", StopContainers: true})
	r.apply("create", in)

	rec, err := Run(context.Background(), r.deps, "a")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"stop c1 t=60", "stop c2 t=60", "restic darkpanel,plan:a,kind:volume,volume:pgdata", "start c1", "start c2", "start c2"}
	if got := d.take(); !slices.Equal(got, want) {
		t.Errorf("events %q, want %q", got, want)
	}
	if st, ok := r.stopFile("a.stopped"); !ok || !slices.Equal(st.Containers, []string{"c2"}) {
		t.Errorf("stop-state file %+v (%v), want c2 still listed", st, ok)
	}
	if got := r.lockRows(); !slices.Equal(got, []string{"compose:shop backup-run:a"}) {
		t.Errorf("lock rows %q, want compose:shop kept", got)
	}
	s := rec.Snapshots
	if len(s) != 2 || s[1].Source != "volume cache" || s[1].State != RunFailed || !strings.Contains(s[1].Cause, "c2") {
		t.Errorf("record %+v, want volume cache failed naming c2", rec)
	}

	// The next run first starts what the last one left.
	delete(d.failStart, "c2")
	if _, err := Run(context.Background(), r.deps, "a"); err != nil {
		t.Fatal(err)
	}
	if got := d.take(); len(got) == 0 || got[0] != "start c2" {
		t.Errorf("events %q, want c2 started first", got)
	}
	if _, ok := r.stopFile("a.stopped"); ok {
		t.Error("the stop-state file is still there")
	}
	if got := r.lockRows(); len(got) != 0 {
		t.Errorf("lock rows %q, want none", got)
	}
}

// shorten makes limit to for the test.
func shorten(t *testing.T, limit *time.Duration, to time.Duration) {
	t.Helper()
	old := *limit
	*limit = to
	t.Cleanup(func() { *limit = old })
}

// TestLongSnapshotStartsContainers: the time for starting containers again
// begins when they are started, however long their volume took to read.
func TestLongSnapshotStartsContainers(t *testing.T) {
	r := newRunRig(t)
	d := r.useStopDocker()
	r.apply("create", stopPlan("a"))
	const limit = 500 * time.Millisecond
	shorten(t, &putBackTimeout, limit)
	r.pipe.backup = func(cmd core.Cmd, stdout io.Writer) error {
		d.add("restic")
		time.Sleep(limit + limit/2)
		return summaryOK(cmd, stdout)
	}
	rec := r.mustRun("a")
	if got, want := d.take(), []string{"stop c1 t=60", "stop c2 t=60", "restic", "start c1", "start c2"}; !slices.Equal(got, want) {
		t.Errorf("events %q, want %q", got, want)
	}
	if down := d.down(); len(down) != 0 {
		t.Errorf("containers %q are down after the run", down)
	}
	if rec.State != RunSucceeded || rec.Cause != "" {
		t.Errorf("record %+v, want succeeded", rec)
	}
	if _, left := r.stopFile("a.stopped"); left || len(r.lockRows()) != 0 {
		t.Errorf("the stop-state file is there: %v, lock rows %q; want neither", left, r.lockRows())
	}
}

// TestContainersThatNeverStart: a start that Docker never answers ends at
// its own limit, and the run does not blame its plan's timeout for it.
func TestContainersThatNeverStart(t *testing.T) {
	r := newRunRig(t)
	d := r.useStopDocker()
	r.apply("create", stopPlan("a"))
	shorten(t, &putBackTimeout, 200*time.Millisecond)
	d.onStart = func(string) { time.Sleep(400 * time.Millisecond) }
	rec := r.mustRun("a")
	s := rec.Snapshots
	if rec.State != RunPartial || len(s) != 1 || s[0].ID != snapshotA || s[0].ErrorCode != string(errcode.DeadlineExceeded) {
		t.Errorf("record %+v, want the snapshot kept and partial with %s", rec, errcode.DeadlineExceeded)
	}
	if strings.Contains(rec.Cause, "plan's timeout") || !strings.Contains(rec.Cause, "containers of volume pgdata did not start again") || !strings.Contains(rec.Cause, "c1") {
		t.Errorf("cause %q, want the containers that did not start and nothing of the plan's timeout", rec.Cause)
	}
	if st, ok := r.stopFile("a.stopped"); !ok || !slices.Equal(st.Containers, []string{"c1", "c2"}) {
		t.Errorf("stop-state file %+v (%v), want both containers left for finish", st, ok)
	}
}

const timedOut = "the run took longer than its plan's timeout"

// TestRunPastItsTimeout: when its plan's timeout passes while a volume is
// read, a run starts the volume's containers again, reads nothing more and
// records what the timeout cost, wherever the end was noticed.
func TestRunPastItsTimeout(t *testing.T) {
	r := newRunRig(t)
	d := r.useStopDocker()
	dumps := r.useDumps("pg1", databases.EnginePostgres)
	in := stopPlan("a", "/srv")
	in.Sources.Volumes = append(in.Sources.Volumes, VolumeSource{Name: "cache", StopContainers: true})
	in.Sources.Instances = []string{"pg1"}
	r.apply("create", in)
	r.exec(`UPDATE backups_plans SET timeout_s = 2`)
	r.pipe.hangs = func(cmd core.Cmd) bool {
		if tags := values(cmd.Args, "--tag"); !slices.Contains(tags, "darkpanel,plan:a,kind:volume,volume:pgdata") {
			return false
		}
		d.add("restic hangs")
		return true
	}
	rec := r.mustRun("a")
	want := []string{"restic darkpanel,plan:a,kind:files", "stop c1 t=60", "stop c2 t=60", "restic hangs", "start c1", "start c2"}
	if got := d.take(); !slices.Equal(got, want) {
		t.Errorf("events %q, want %q", got, want)
	}
	if down := d.down(); len(down) != 0 || len(dumps.execs) != 0 {
		t.Errorf("containers %q are down after the run, which ran %d commands in pg1; want neither", down, len(dumps.execs))
	}
	if _, left := r.stopFile("a.stopped"); left || len(r.lockRows()) != 0 {
		t.Errorf("the stop-state file is there: %v, lock rows %q; want neither", left, r.lockRows())
	}
	if rec.State != RunPartial || rec.ErrorCode != string(errcode.DeadlineExceeded) || rec.Cause != timedOut || len(rec.Snapshots) != 4 {
		t.Fatalf("record %+v, want partial for the timeout with four sources", rec)
	}
	if s := rec.Snapshots[0]; s.Kind != "files" || s.State != RunSucceeded {
		t.Errorf("files snapshot %+v, want the one taken before the timeout succeeded", s)
	}
	for i, source := range []string{"volume pgdata", "volume cache", "pg1"} {
		if s := rec.Snapshots[i+1]; s.Source != source || s.State != RunFailed || s.ErrorCode != string(errcode.DeadlineExceeded) || s.Cause != timedOut {
			t.Errorf("snapshot %+v, want %s failed because %s", s, source, timedOut)
		}
	}
	if l := r.runList(RunListInput{}); len(l.Runs) != 1 || l.Runs[0].Cause != timedOut || l.Runs[0].State != RunPartial {
		t.Errorf("run.list %+v, want the record", l.Runs)
	}
}

// TestRunPastItsTimeoutWhileStopping: Docker finishes a stop whose caller
// has left, and a start that comes before the container is down does nothing.
func TestRunPastItsTimeoutWhileStopping(t *testing.T) {
	r := newRunRig(t)
	d := r.useStopDocker()
	r.apply("create", stopPlan("a"))
	r.exec(`UPDATE backups_plans SET timeout_s = 2`)
	d.onStop = func(string) { time.Sleep(2500 * time.Millisecond) }
	rec := r.mustRun("a")
	if down := d.down(); len(down) != 0 {
		t.Errorf("containers %q are down after the run, want none", down)
	}
	if got, want := d.take(), []string{"stop c1 t=60", "start c1", "start c2"}; !slices.Equal(got, want) {
		t.Errorf("events %q, want %q: nothing more is stopped or read after the timeout", got, want)
	}
	if rec.State != RunFailed || rec.ErrorCode != string(errcode.DeadlineExceeded) || rec.Cause != timedOut {
		t.Errorf("record %+v, want failed because %s", rec, timedOut)
	}
}

func TestLockHeldRetries(t *testing.T) {
	r := newRunRig(t)
	d := r.useStopDocker()
	r.apply("create", stopPlan("a", "/srv"))
	r.holdLock("compose:shop", "01JCHANGEAAAAAAAAAAAAAAAAA")
	start := r.clock.Now()

	type result struct {
		rec RunRecord
		err error
	}
	done := make(chan result, 1)
	go func() {
		rec, err := Run(context.Background(), r.deps, "a")
		done <- result{rec, err}
	}()
	var res result
wait:
	for {
		select {
		case res = <-done:
			break wait
		default:
		}
		if r.clock.Now().Sub(start) > 11*time.Minute {
			t.Fatal("the run still waits for compose:shop after 11 minutes")
		}
		if r.clock.Pending() > 0 {
			r.clock.Advance(5 * time.Second)
		} else {
			time.Sleep(time.Millisecond)
		}
	}
	if res.err != nil {
		t.Fatal(res.err)
	}
	if waited := r.clock.Now().Sub(start); waited < 10*time.Minute || waited > 10*time.Minute+5*time.Second {
		t.Errorf("gave up after %s, want 10 minutes", waited)
	}
	for _, e := range d.take() {
		if strings.HasPrefix(e, "stop ") || strings.HasPrefix(e, "start ") {
			t.Errorf("event %q while compose:shop was held", e)
		}
	}
	s := res.rec.Snapshots
	if res.rec.State != RunPartial || len(s) != 2 || s[0].Kind != "files" || s[0].State != RunSucceeded ||
		s[1].Source != "volume pgdata" || s[1].State != RunFailed || s[1].ErrorCode != string(errcode.BackupsBusy) {
		t.Errorf("record %+v, want partial with pgdata failed busy", res.rec)
	}
	if got := r.lockRows(); !slices.Equal(got, []string{"compose:shop 01JCHANGEAAAAAAAAAAAAAAAAA"}) {
		t.Errorf("lock rows %q, want only the change's", got)
	}
}

func TestFinishStartsListed(t *testing.T) {
	r := newRunRig(t)
	d := r.useStopDocker()
	r.putStopFile("a.stopped", `{"unit":"darkpanel-backup-a.service","containers":["c1","gone"]}`)
	r.holdLock("compose:shop", "backup-run:a")
	r.holdLock("compose:web", "backup-run:b")

	if err := Finish(context.Background(), r.deps, "a"); err != nil {
		t.Fatal(err)
	}
	if got, want := d.take(), []string{"start c1", "start gone"}; !slices.Equal(got, want) {
		t.Errorf("events %q, want %q", got, want)
	}
	if _, ok := r.stopFile("a.stopped"); ok {
		t.Error("finish left the stop-state file")
	}
	if got := r.lockRows(); !slices.Equal(got, []string{"compose:web backup-run:b"}) {
		t.Errorf("lock rows %q, want only plan b's", got)
	}

	// A run killed during a database dump holds a row and wrote no file.
	r.holdLock("compose:darkpanel-db-pg1", "backup-run:a")
	if err := Finish(context.Background(), r.deps, "a"); err != nil {
		t.Fatal(err)
	}
	if got := d.take(); len(got) != 0 {
		t.Errorf("finish with no file: events %q, want none", got)
	}
	if got := r.lockRows(); !slices.Equal(got, []string{"compose:web backup-run:b"}) {
		t.Errorf("lock rows %q, want only plan b's", got)
	}

	// A container that will not start keeps the file and the rows.
	d.failStart["c1"] = true
	r.putStopFile("a.stopped", `{"unit":"darkpanel-backup-a.service","containers":["c1"]}`)
	r.holdLock("compose:shop", "backup-run:a")
	if err := Finish(context.Background(), r.deps, "a"); err == nil || !strings.Contains(err.Error(), "c1") {
		t.Errorf("finish with c1 failing: %v, want an error naming c1", err)
	}
	if _, ok := r.stopFile("a.stopped"); !ok {
		t.Error("finish removed the file of a container it could not start")
	}
	if got := r.lockRows(); !slices.Equal(got, []string{"compose:shop backup-run:a", "compose:web backup-run:b"}) {
		t.Errorf("lock rows %q, want plan a's kept", got)
	}
}

// stateUnits answers State from active and records each unit asked.
type stateUnits struct {
	core.Units
	mu     sync.Mutex
	asked  []string
	active map[string]bool
}

func (u *stateUnits) State(_ context.Context, unit string) (core.UnitState, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.asked = append(u.asked, unit)
	if u.active[unit] {
		return core.UnitState{LoadState: "loaded", ActiveState: "active"}, nil
	}
	return core.UnitState{LoadState: "loaded", ActiveState: "inactive"}, nil
}

func TestReconcileOnlyInactiveUnits(t *testing.T) {
	r := newRunRig(t)
	d := r.useStopDocker()
	r.putStopFile("a.stopped", `{"unit":"darkpanel-backup-a.service","containers":["c1"]}`)
	r.putStopFile("b.stopped", `{"unit":"darkpanel-backup-b.service","containers":["c2"]}`)
	r.putStopFile("restore-c9.restore-stopped", `{"unit":"darkpanel-task-c9-apply-1.service","containers":["c3"]}`)
	r.putStopFile("x.stopped", `{"containers":["c4"]}`)
	r.holdLock("compose:shop", "backup-run:a")
	r.holdLock("compose:web", "backup-run:b")
	r.holdLock("compose:darkpanel-db-pg1", "backup-run:c")
	r.holdLock("compose:darkpanel-db-pg2", "backup-run:d")
	r.holdLock("compose:blog", "01JCHANGEAAAAAAAAAAAAAAAAA")
	units := &stateUnits{active: map[string]bool{"darkpanel-backup-a.service": true, "darkpanel-backup-d.service": true}}

	err := Reconcile(context.Background(), r.deps, units)
	if err == nil || !strings.Contains(err.Error(), "x.stopped") {
		t.Errorf("Reconcile: %v, want the file without a unit reported", err)
	}
	if got, want := d.take(), []string{"start c2", "start c3"}; !slices.Equal(got, want) {
		t.Errorf("events %q, want %q", got, want)
	}
	asked := slices.Sorted(slices.Values(units.asked))
	if want := []string{"darkpanel-backup-a.service", "darkpanel-backup-b.service", "darkpanel-backup-c.service",
		"darkpanel-backup-d.service", "darkpanel-task-c9-apply-1.service"}; !slices.Equal(slices.Compact(asked), want) || len(asked) != len(want) {
		t.Errorf("asked units %q, want each of %q once", units.asked, want)
	}
	for name, want := range map[string]bool{"a.stopped": true, "b.stopped": false, "restore-c9.restore-stopped": false, "x.stopped": true} {
		if _, ok := r.stopFile(name); ok != want {
			t.Errorf("stop-state file %s there: %v, want %v", name, ok, want)
		}
	}
	want := []string{"compose:blog 01JCHANGEAAAAAAAAAAAAAAAAA", "compose:darkpanel-db-pg2 backup-run:d", "compose:shop backup-run:a"}
	if got := r.lockRows(); !slices.Equal(got, want) {
		t.Errorf("lock rows %q, want %q", got, want)
	}
}

// nextModule is the module as a later version has it, with one more
// migration, which leaves the tables usable by this one (ADR 0005).
type nextModule struct{ module }

func (m nextModule) Manifest() core.Manifest {
	man := m.module.Manifest()
	files := fstest.MapFS{"0999_next.sql": {Data: []byte(`ALTER TABLE backups_runs ADD COLUMN next TEXT NOT NULL DEFAULT '';
		ALTER TABLE backups_plans ADD COLUMN next TEXT NOT NULL DEFAULT '';
		ALTER TABLE backups_repos ADD COLUMN next TEXT NOT NULL DEFAULT '';`)}}
	now := man.Migrations[core.SideAgent]
	names, _ := fs.Glob(now, "*.sql")
	for _, name := range names {
		data, _ := fs.ReadFile(now, name)
		files[name] = &fstest.MapFile{Data: data}
	}
	man.Migrations = map[core.Side]fs.FS{core.SideAgent: files}
	return man
}

// TestRunGoesOnThroughAnUpdate: a run that holds no lock does not hold up an
// update of the agent. The new agent migrates the database and starts beside
// the run, leaves the container the run stopped alone until its snapshot
// ends, and has the record the run then writes.
func TestRunGoesOnThroughAnUpdate(t *testing.T) {
	ctx := context.Background()
	r := newRunRig(t)
	d := r.useStopDocker()
	d.users = func() string { return `[{"Id":"c7","State":"running","Labels":{}}]` }
	oldDocker := newDocker
	newDocker = func() *dockerapi.Client { return dockerapi.New(d.sock) }
	t.Cleanup(func() { newDocker = oldDocker })
	r.apply("create", stopPlan("a"))
	r.units.set(serviceName("a"), true)

	next, err := store.Open(ctx, r.db.Path())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = next.Close() })
	reg, err := core.NewRegistry(nextModule{r.m})
	if err != nil {
		t.Fatal(err)
	}
	var agent *runtime.Runtime
	r.pipe.backup = func(cmd core.Cmd, stdout io.Writer) error {
		if err := lifecycle.HeldForNow(ctx, r.db); err != nil {
			t.Errorf("the run holds up an update: %v", err)
		}
		r.engine.Close()
		agent, err = runtime.Open(ctx, runtime.Config{DB: next, Sealer: coretest.Sealer{}, Clock: r.clock, Log: slog.New(slog.DiscardHandler), Registry: reg,
			HostID: runHost, BinaryVersion: "next", BackupDir: filepath.Join(t.TempDir(), "backups"), Exec: r.run, Units: r.units, FilesTestMode: true})
		if err != nil {
			t.Fatalf("the next version's agent does not start: %v", err)
		}
		t.Cleanup(agent.Close)
		if _, listed := r.stopFile("a.stopped"); !listed || !slices.Equal(d.down(), []string{"c7"}) {
			t.Errorf("once the new agent runs, containers %q are down and listed %v; want c7 still stopped for the snapshot", d.down(), listed)
		}
		d.add("restic")
		return summaryOK(cmd, stdout)
	}
	rec := r.mustRun("a")
	if got, want := d.take(), []string{"stop c7 t=60", "restic", "start c7"}; !slices.Equal(got, want) {
		t.Errorf("events %q, want %q", got, want)
	}
	if rec.State != RunSucceeded {
		t.Errorf("record %+v, want succeeded", rec)
	}
	r.units.set(serviceName("a"), false)
	out, err := agent.Read(ctx, operator, core.ActionRef{Name: ID + ".run.list", Version: 1}, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	var l RunList
	if err := json.Unmarshal(out, &l); err != nil || len(l.Runs) != 1 || l.Runs[0].ID != rec.ID || l.Runs[0].State != RunSucceeded {
		t.Errorf("the new agent lists %s, %v; want the run's record", out, err)
	}
	if got := d.take(); len(got) != 0 {
		t.Errorf("events %q after the run, want none", got)
	}
}

func TestReconcileTriggers(t *testing.T) {
	r := newRunRig(t)
	r.apply("create", validPlan("a"))
	rec, err := Run(context.Background(), r.deps, "a")
	if err != nil {
		t.Fatal(err)
	}
	calls, withUnits := 0, 0
	old := reconcileStopped
	reconcileStopped = func(_ context.Context, d RunDeps, units core.Units) error {
		calls++
		if units != nil && d.DB != nil && d.Docker != nil {
			withUnits++
		}
		return errors.New("stop-state file x.stopped names no unit")
	}
	t.Cleanup(func() { reconcileStopped = old })
	var logged bytes.Buffer
	env := r.env(agentAdmin)
	env.Log = slog.New(slog.NewTextHandler(&logged, nil))

	if err := r.m.OnEnabled(context.Background(), env, true); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || !strings.Contains(logged.String(), "x.stopped") {
		t.Errorf("agent start: %d reconciles, log %q, want one, logged", calls, logged.String())
	}
	l := r.runList(RunListInput{})
	if calls != 2 || len(l.Runs) != 1 || l.Runs[0].ID != rec.ID {
		t.Errorf("run.list: %d reconciles, runs %+v, want a second and the record", calls, l.Runs)
	}
	logged.Reset()
	out, err := runList{}.Read(context.Background(), env, RunListInput{})
	if err != nil || len(out.Runs) != 1 || !strings.Contains(logged.String(), "x.stopped") {
		t.Errorf("run.list with a failing reconcile: %+v, %v, log %q, want the record and the error logged", out, err, logged.String())
	}
	if withUnits != calls {
		t.Errorf("%d of %d reconciles had the module's units, the database and Docker", withUnits, calls)
	}
	if _, ok := any(r.m).(core.Background); ok {
		t.Error("the module runs a background task")
	}
}

// TestRunBacksUpBindDevice: a volume that binds a host directory is read
// at that directory, so the fixed excludes match what restic walks; a
// volume on its own device, mounted only while a container uses it, is
// refused rather than read empty.
func TestRunBacksUpBindDevice(t *testing.T) {
	r := newRunRig(t)
	r.useStopDocker()
	in := validPlan("a")
	in.Sources = Sources{Volumes: []VolumeSource{{Name: "rootbind"}, {Name: "disk"}}}
	r.apply("create", in)

	rec, err := Run(context.Background(), r.deps, "a")
	if err != nil {
		t.Fatal(err)
	}
	c := r.pipe.ran("backup")[0]
	if got := operands(c.Args); !slices.Equal(got, []string{"/"}) {
		t.Errorf("backup targets %q, want /", got)
	}
	if !slices.Contains(values(c.Args, "--exclude"), "/etc/darkpanel") {
		t.Errorf("excludes %q lack the fixed ones", values(c.Args, "--exclude"))
	}
	s := rec.Snapshots
	if rec.State != RunPartial || len(s) != 2 || s[0].Source != "volume disk" || s[0].ErrorCode != string(errcode.BackupsSourceRefused) {
		t.Errorf("record %+v, want partial with volume disk refused", rec)
	}
}
