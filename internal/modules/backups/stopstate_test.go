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
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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

// stopDocker is a Docker daemon with containers, whose stops and starts, and
// the rig's restic backups, it logs in one ordered list. Its volume pgdata is
// mounted by running containers c1 and c2 and stopped c3 of project shop, and
// cache by c5 of project web.
type stopDocker struct {
	mu     sync.Mutex
	events []string
	// containers are the host's, in the order the daemon lists them; what of
	// them runs is in stopped and idle.
	containers []dockerapi.ContainerJSON
	// volumes are the answers of a volume's inspection.
	volumes   map[string]string
	failStart map[string]bool
	failStop  map[string]bool
	// netless is a container whose network was removed, "" for none.
	netless string
	// stopped are the containers a stop left exited until a start, idle those
	// that have never run, and paused those that a stop thaws.
	// Those in gone were removed.
	stopped, idle, paused, gone map[string]bool
	// crashing is one that ends again and again, which Docker says runs.
	crashing string
	// silent, when set, is a daemon that answers no list of containers, and
	// stuck a container it cannot get hold of, whose inspection never ends.
	silent bool
	stuck  string
	// stopping are those a stop is still taking down, which a start leaves
	// as they are, each with a channel that its end closes.
	stopping map[string]chan struct{}
	// starts counts the starts of each container, whose number is the time
	// it says it was started at.
	starts  map[string]int
	onStop  func(id string)
	onStart func(id string)
	// health, when set, is what the health check of a container says, "" for
	// one without a check.
	health func(id string) string
	// answer, when set, may answer a stop before the container is down, as
	// the daemon does when it gives up on one: true when it did.
	answer func(w http.ResponseWriter, req *http.Request, id string) bool
	sock   string
}

// dockerContainer is container id of a Compose project, "" for none, that
// mounts volumes.
func dockerContainer(id, project string, volumes ...string) dockerapi.ContainerJSON {
	c := dockerapi.ContainerJSON{ID: id, Name: "/" + id}
	if project != "" {
		c.Config.Labels = map[string]string{composeProjectLabel: project}
	}
	for _, v := range volumes {
		c.Mounts = append(c.Mounts, dockerapi.MountPoint{Type: "volume", Name: v, Source: "/var/lib/docker/volumes/" + v + "/_data", RW: true})
	}
	return c
}

// has makes containers those of the host.
func (d *stopDocker) has(containers ...dockerapi.ContainerJSON) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.containers = containers
}

func (d *stopDocker) add(e string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.events = append(d.events, e)
}

// stop is container id stopped by somebody else.
func (d *stopDocker) stop(id string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.stopped[id] = true
}

// create is container c made by somebody else, who also starts it or not.
func (d *stopDocker) create(c dockerapi.ContainerJSON, start bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.containers = append([]dockerapi.ContainerJSON{c}, d.containers...)
	d.idle[c.ID] = !start
}

// remove is container id removed by somebody else.
func (d *stopDocker) remove(id string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.containers = slices.DeleteFunc(slices.Clone(d.containers), func(c dockerapi.ContainerJSON) bool { return c.ID == id })
	d.gone[id] = true
}

// start is container id started by somebody else.
func (d *stopDocker) start(id string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.stopped, id)
	delete(d.idle, id)
	d.starts[id]++
}

func (d *stopDocker) take() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := d.events
	d.events = nil
	return out
}

// goDown ends the stop that is taking id down. Docker then removes one that
// was started with --rm.
func (d *stopDocker) goDown(id string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if ended := d.stopping[id]; ended != nil {
		delete(d.stopping, id)
		if !d.failStop[id] {
			d.stopped[id] = true
			delete(d.paused, id)
			d.containers = slices.DeleteFunc(slices.Clone(d.containers), func(c dockerapi.ContainerJSON) bool { return c.ID == id && c.HostConfig.AutoRemove })
		}
		close(ended)
	}
}

// again puts every container back as it was at first: running since its
// first start.
func (d *stopDocker) again() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.events = nil
	clear(d.stopped)
	clear(d.starts)
}

func (d *stopDocker) runs(id string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return !d.stopped[id] && !d.idle[id]
}

// down are the containers that a stop left exited, once no stop is under
// way.
func (d *stopDocker) down() []string {
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		d.mu.Lock()
		busy, out := len(d.stopping) > 0, slices.Sorted(maps.Keys(d.stopped))
		d.mu.Unlock()
		if !busy {
			return out
		}
	}
	return []string{"a stop never ended"}
}

// inspect is container id as the daemon describes it. One that the host's
// list lacks is a running one without a project, unless it is gone.
func (d *stopDocker) inspect(id string) (dockerapi.ContainerJSON, bool) {
	runs := d.runs(id)
	d.mu.Lock()
	defer d.mu.Unlock()
	c := dockerContainer(id, "")
	if i := slices.IndexFunc(d.containers, func(c dockerapi.ContainerJSON) bool { return c.ID == id }); i >= 0 {
		c = d.containers[i]
	}
	c.State.Running, c.State.Paused, c.State.Restarting = runs, runs && d.paused[id], runs && d.crashing == id
	if d.health != nil && d.health(id) != "" {
		c.State.Health = &dockerapi.ContainerHealth{Status: d.health(id)}
	}
	c.State.StartedAt = time.Unix(int64(d.starts[id]), 0).UTC().Format(time.RFC3339Nano)
	if d.idle[id] {
		c.State.StartedAt = "0001-01-01T00:00:00Z"
	}
	return c, !d.gone[id]
}

// list answers a list of the containers that o asks for.
func (d *stopDocker) list(volumes []string, all bool) []dockerapi.ContainerSummary {
	d.mu.Lock()
	containers := slices.Clone(d.containers)
	d.mu.Unlock()
	out := []dockerapi.ContainerSummary{}
	for _, c := range containers {
		runs := d.runs(c.ID)
		if !all && !runs || len(volumes) > 0 && !slices.ContainsFunc(c.Mounts, func(m dockerapi.MountPoint) bool { return slices.Contains(volumes, m.Name) }) {
			continue
		}
		state := "exited"
		if runs && c.ID == d.crashing {
			state = "restarting"
		} else if runs {
			state = "running"
		}
		out = append(out, dockerapi.ContainerSummary{ID: c.ID, State: state, Labels: c.Config.Labels, Mounts: c.Mounts})
	}
	return out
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
	d := &stopDocker{failStart: map[string]bool{}, failStop: map[string]bool{}, stopped: map[string]bool{}, idle: map[string]bool{"c3": true},
		paused: map[string]bool{}, gone: map[string]bool{"gone": true}, stopping: map[string]chan struct{}{}, starts: map[string]int{}}
	d.has(dockerContainer("c1", "shop", "pgdata"), dockerContainer("c2", "shop", "pgdata"), dockerContainer("c3", "shop", "pgdata"), dockerContainer("c5", "web", "cache"))
	d.volumes = map[string]string{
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
		v, ok := d.volumes[req.PathValue("name")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"no such volume"}`)
			return
		}
		_, _ = io.WriteString(w, v)
	})
	mux.HandleFunc("GET /v1.49/containers/json", func(w http.ResponseWriter, req *http.Request) {
		var f map[string][]string
		q := req.URL.Query()
		if q.Has("filters") {
			if err := json.Unmarshal([]byte(q.Get("filters")), &f); err != nil || len(f["volume"]) != 1 {
				r.t.Errorf("container list %s, want a filter by one volume or none", req.URL.RawQuery)
			}
		}
		d.mu.Lock()
		silent := d.silent
		d.mu.Unlock()
		if silent {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"message":"no answer"}`)
			return
		}
		_ = json.NewEncoder(w).Encode(d.list(f["volume"], q.Get("all") == "1"))
	})
	mux.HandleFunc("GET /v1.49/containers/{id}/json", func(w http.ResponseWriter, req *http.Request) {
		d.mu.Lock()
		stuck := d.stuck
		d.mu.Unlock()
		if req.PathValue("id") == stuck {
			<-req.Context().Done()
			return
		}
		c, ok := d.inspect(req.PathValue("id"))
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"no such container"}`)
			return
		}
		_ = json.NewEncoder(w).Encode(c)
	})
	mux.HandleFunc("POST /v1.49/containers/{id}/stop", func(w http.ResponseWriter, req *http.Request) {
		id := req.PathValue("id")
		d.add("stop " + id + " t=" + req.URL.Query().Get("t"))
		// Docker goes on with a stop whose caller has left, and answers one
		// asked for meanwhile at the same end.
		d.mu.Lock()
		ended, again := d.stopping[id]
		if d.stopped[id] {
			d.mu.Unlock()
			w.WriteHeader(http.StatusNotModified)
			return
		}
		if !again {
			ended = make(chan struct{})
			d.stopping[id] = ended
		}
		d.mu.Unlock()
		if d.answer != nil && d.answer(w, req, id) {
			return
		}
		if again {
			<-ended
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if d.onStop != nil {
			d.onStop(id)
		}
		d.goDown(id)
		if d.failStop[id] {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"message":"cannot stop"}`)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /v1.49/containers/{id}/start", func(w http.ResponseWriter, req *http.Request) {
		id := req.PathValue("id")
		d.add("start " + id)
		if d.onStart != nil {
			d.onStart(id)
		}
		c, ok := d.inspect(id)
		needs := slices.IndexFunc(container{ContainerJSON: c}.needs(), func(n need) bool { return !d.runs(strings.TrimPrefix(n.of, "/")) })
		switch {
		case !ok:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"no such container"}`)
		case d.failStart[id]:
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"message":"cannot start"}`)
		case id == d.netless:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"failed to set up container networking: network abcc7fc5 not found"}`)
		case d.runs(id):
			// Also one that a stop is still taking down.
			w.WriteHeader(http.StatusNotModified)
		case needs >= 0:
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `{"message":"cannot join network namespace of a non running container"}`)
		default:
			d.start(id)
			w.WriteHeader(http.StatusNoContent)
		}
	})
	d.sock = serveDocker(r.t, mux)
	r.deps.Docker = dockerapi.New(d.sock)
	r.pipe.backup = func(cmd core.Cmd, stdout io.Writer) error {
		tags, _, _ := strings.Cut(strings.Join(values(cmd.Args, "--tag"), " "), ",series:")
		d.add("restic " + tags)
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
		if st, ok := r.stopFile("a.stopped"); !ok || st.Stopping != "" {
			t.Errorf("starting %s with stop-state file %+v (%v), want it there with no stop under way", id, st, ok)
		}
	}

	rec, err := Run(context.Background(), r.deps, "a")
	if err != nil {
		t.Fatal(err)
	}
	wantEvents := []string{"stop c1 t=60", "stop c2 t=60", "restic darkpanel,plan:a,run,kind:volume,volume:pgdata", "start c1", "start c2"}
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
	if c := rec.Snapshots[0].Cause; !strings.HasPrefix(c, "Fatal: unable to save snapshot") || !strings.Contains(c, "did not start again, and Darkpanel keeps trying: Refused by Docker") || strings.Contains(c, "cannot start") {
		t.Errorf("cause %q, want restic's failure then the start failure without Docker's words", c)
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

// Containers that do not start again are named as people know them, each with its
// reason, and with none of Docker's words where Darkpanel has its own.
func TestStoppedContainersAreNamed(t *testing.T) {
	r := newRunRig(t)
	d := r.useStopDocker()
	r.apply("create", stopPlan("a"))
	user := func(n, name string) dockerapi.ContainerJSON {
		c := sharing(dockerContainer(strings.Repeat(n, 64), "shop", "pgdata"), "network:vpn")
		c.Name = "/" + name
		return c
	}
	d.has(user("a", "shop-web"), user("b", "shop-worker"), dockerContainer("vpn", ""))
	d.onStart = func(string) { d.stop("vpn") }
	rec := r.mustRun("a")
	const why = "a container starts only while the one whose network it uses runs"
	want := "the containers of volume pgdata did not start again, and Darkpanel keeps trying: container shop-web: " + why + "; container shop-worker: " + why
	if rec.State != RunPartial || rec.Cause != want || rec.ErrorCode != string(errcode.DockerNotPossible) {
		t.Errorf("record %s %s %q\nwant %q", rec.State, rec.ErrorCode, rec.Cause, want)
	}

	refused := &dockerapi.APIError{StatusCode: 500, Message: "placeholder"}
	if e := errcode.From(whyDown([]stillDown{{"web", &dockerapi.APIError{StatusCode: 507, Message: "no space left on device"}}, {"db", refused}})); e.Code != errcode.DockerFailed ||
		!strings.HasPrefix(e.Detail, "container web: no space") || !strings.HasSuffix(e.Detail, "container db: Docker answered: placeholder") {
		t.Errorf("two reasons: %v", e)
	}
	if err := whyDown([]stillDown{{"web", refused}, {"db", context.DeadlineExceeded}}); !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "container web: ") {
		t.Errorf("one without an answer: %v", err)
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
	want := []string{"stop c1 t=60", "stop c2 t=60", "restic darkpanel,plan:a,run,kind:volume,volume:pgdata", "start c1", "start c2", "start c2"}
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
		if tags := strings.Join(values(cmd.Args, "--tag"), " "); !strings.HasPrefix(tags, "darkpanel,plan:a,run,kind:volume,volume:pgdata,") {
			return false
		}
		d.add("restic hangs")
		return true
	}
	rec := r.mustRun("a")
	want := []string{"restic darkpanel,plan:a,run,kind:files", "stop c1 t=60", "stop c2 t=60", "restic hangs", "start c1", "start c2"}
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

// gaveUp answers a stop as Docker does when a container outlasts the kill:
// it is still taken for running, and goes down later.
func gaveUp(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusInternalServerError)
	_, _ = io.WriteString(w, `{"message":"cannot stop container: tried to kill container, but did not receive an exit event"}`)
}

// TestStopThatFails: a stop may fail while Docker is still taking the
// container down, and a start does nothing until it is, so the run waits for
// that before it starts the container again.
func TestStopThatFails(t *testing.T) {
	shorten(t, &stopLimit, 2*time.Second)
	for name, first := range map[string]func(w http.ResponseWriter, req *http.Request){
		"Docker gives up": gaveUp,
		"the connection is cut": func(w http.ResponseWriter, _ *http.Request) {
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			_ = conn.Close()
		},
		"Docker does not answer in time": func(_ http.ResponseWriter, req *http.Request) { <-req.Context().Done() },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRunRig(t)
			d := r.useStopDocker()
			r.apply("create", stopPlan("a"))
			var stops atomic.Int32
			d.answer = func(w http.ResponseWriter, req *http.Request, id string) bool {
				if id != "c2" {
					return false
				}
				if stops.Add(1) == 1 {
					first(w, req)
					return true
				}
				go d.goDown(id)
				return false
			}
			rec := r.mustRun("a")
			d.goDown("c2")
			if down := d.down(); len(down) != 0 {
				t.Errorf("containers %q are down after the run, want none", down)
			}
			if got, want := d.take(), []string{"stop c1 t=60", "stop c2 t=60", "start c1", "stop c2 t=60", "start c2"}; !slices.Equal(got, want) {
				t.Errorf("events %q, want %q", got, want)
			}
			if rec.State != RunFailed || !strings.Contains(rec.Cause, "stop container c2") || strings.Contains(rec.Cause, "start again") {
				t.Errorf("record %+v, want failed for the stop alone", rec)
			}
			if _, left := r.stopFile("a.stopped"); left || len(r.lockRows()) != 0 {
				t.Errorf("the stop-state file is there: %v, lock rows %q; want neither", left, r.lockRows())
			}
		})
	}
}

// TestStopThatDoesNotEnd: a container that Docker cannot get down stays on
// record with its project's key, through the run, its unit's finish step and
// the agent's reads, none of which takes the start that does nothing for
// one. It is started once it is down.
func TestStopThatDoesNotEnd(t *testing.T) {
	ctx := context.Background()
	r := newRunRig(t)
	d := r.useStopDocker()
	r.apply("create", stopPlan("a"))
	d.answer = func(w http.ResponseWriter, req *http.Request, id string) bool {
		if id == "c2" {
			gaveUp(w, req)
		}
		return id == "c2"
	}
	kept := func(after string, want ...string) {
		t.Helper()
		if got := d.take(); !slices.Equal(got, want) {
			t.Errorf("%s: events %q, want %q", after, got, want)
		}
		if st, _ := r.stopFile("a.stopped"); !slices.Equal(st.Containers, []string{"c2"}) || st.Stopping != "c2" {
			t.Errorf("%s: stop-state file %+v, want c2 left as stopping", after, st)
		}
		if got := r.lockRows(); !slices.Equal(got, []string{"compose:shop backup-run:a"}) {
			t.Errorf("%s: lock rows %q, want compose:shop kept", after, got)
		}
	}
	rec := r.mustRun("a")
	kept("the run", "stop c1 t=60", "stop c2 t=60", "start c1", "stop c2 t=60")
	if rec.State != RunFailed || !strings.Contains(rec.Cause, "did not start again") || !strings.Contains(rec.Cause, "c2") {
		t.Errorf("record %+v, want failed, naming c2 as not started again", rec)
	}
	if err := Finish(ctx, r.deps, "a"); err == nil || !strings.Contains(err.Error(), "c2") {
		t.Errorf("finish: %v, want an error naming c2", err)
	}
	kept("finish", "stop c2 t=60")

	// The agent's start and the answers of run.list wait for each look.
	shorten(t, &stopLimit, 10*time.Second)
	shorten(t, &agentStopWait, 100*time.Millisecond)
	d.answer = func(_ http.ResponseWriter, req *http.Request, _ string) bool { <-req.Context().Done(); return true }
	began := time.Now()
	if err := Reconcile(ctx, r.deps, &stateUnits{}); err == nil || !strings.Contains(err.Error(), "c2") {
		t.Errorf("the agent: %v, want an error naming c2", err)
	}
	if took := time.Since(began); took >= stopLimit {
		t.Errorf("the agent waited %s for a stop that does not end", took)
	}
	kept("the agent", "stop c2 t=60")

	d.goDown("c2")
	if err := Reconcile(ctx, r.deps, &stateUnits{}); err != nil {
		t.Error(err)
	}
	if got := d.take(); !slices.Equal(got, []string{"start c2"}) || !d.runs("c2") {
		t.Errorf("once c2 is down: events %q, want it started", got)
	}
	if _, left := r.stopFile("a.stopped"); left || len(r.lockRows()) != 0 {
		t.Errorf("the stop-state file is there: %v, lock rows %q; want neither", left, r.lockRows())
	}
}

// TestPutBackStopsNothingThatRuns: a container that was started again since
// a run began to stop it, by an operator or by Docker at boot, is up.
func TestPutBackStopsNothingThatRuns(t *testing.T) {
	ctx := context.Background()
	r := newRunRig(t)
	d := r.useStopDocker()
	r.apply("create", stopPlan("a"))
	var killed string // the file of a run killed while c1 stops
	d.onStop = func(id string) {
		if id == "c1" {
			b, err := os.ReadFile(filepath.Join(r.stateDir, "a.stopped")) //nolint:gosec // G304: the test's temporary tree
			if err != nil {
				t.Error(err)
			}
			killed = string(b)
		}
	}
	r.mustRun("a")
	d.onStop = nil

	for name, since := range map[string]func(){
		"an operator, after finish could not": func() {
			d.failStart["c1"] = true
			if err := Finish(ctx, r.deps, "a"); err == nil || !strings.Contains(err.Error(), "c1") {
				t.Errorf("finish with c1 failing: %v, want an error naming c1", err)
			}
			delete(d.failStart, "c1")
		},
		"Docker, at boot": func() {},
	} {
		d.again()
		r.putStopFile("a.stopped", killed)
		r.holdLock("compose:shop", "backup-run:a")
		if _, err := r.deps.Docker.StopContainer(ctx, "c1", stopTimeout); err != nil {
			t.Fatal(err)
		}
		since()
		if _, err := r.deps.Docker.StartContainer(ctx, "c1"); err != nil {
			t.Fatal(err)
		}
		d.take()
		if err := Reconcile(ctx, r.deps, &stateUnits{}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if got := d.take(); slices.ContainsFunc(got, func(e string) bool { return strings.HasPrefix(e, "stop ") }) {
			t.Errorf("started by %s: events %q, want nothing stopped", name, got)
		}
		if _, left := r.stopFile("a.stopped"); left || len(r.lockRows()) != 0 {
			t.Errorf("started by %s: the stop-state file is there: %v, lock rows %q; want neither", name, left, r.lockRows())
		}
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

// TestFinishAfterAKilledStop: Docker finishes the stop that a killed run was
// waiting for, and until then a start does nothing, so what puts the
// containers back waits for that end first.
func TestFinishAfterAKilledStop(t *testing.T) {
	ctx := context.Background()
	r := newRunRig(t)
	d := r.useStopDocker()
	r.apply("create", stopPlan("a"))
	files := map[string]string{} // what a run killed while c1 or c2 stops leaves
	d.onStop = func(id string) {
		b, err := os.ReadFile(filepath.Join(r.stateDir, "a.stopped")) //nolint:gosec // G304: the test's temporary tree
		if err != nil {
			t.Error(err)
		}
		files[id] = string(b)
	}
	r.mustRun("a")

	for _, c := range []struct {
		name, id string
		// putBack calls end to let Docker finish the stop.
		putBack func(end func()) error
		want    []string
	}{
		{"finish during the first stop", "c1", func(end func()) error {
			time.AfterFunc(300*time.Millisecond, end)
			return Finish(ctx, r.deps, "a")
		}, []string{"stop c1 t=60", "start c1", "start c2"}},
		{"the agent during the last stop", "c2", func(end func()) error {
			// The read that first comes upon it does not wait for its end.
			shorten(t, &agentStopWait, 100*time.Millisecond)
			err := Reconcile(ctx, r.deps, &stateUnits{})
			if st, _ := r.stopFile("a.stopped"); err == nil || !slices.Equal(st.Containers, []string{"c2"}) || st.Stopping != "c2" {
				t.Errorf("a read during the stop: %v and stop-state file %+v, want an error and c2 left as stopping", err, st)
			}
			end()
			if down := d.down(); !slices.Equal(down, []string{"c2"}) {
				t.Errorf("containers %q are down after the stop, want c2", down)
			}
			return Reconcile(ctx, r.deps, &stateUnits{})
		}, []string{"stop c2 t=60", "start c1", "stop c2 t=60", "start c2"}},
	} {
		d.again()
		r.putStopFile("a.stopped", files[c.id])
		r.holdLock("compose:shop", "backup-run:a")
		ended := make(chan struct{})
		end := sync.OnceFunc(func() { close(ended) })
		t.Cleanup(end)
		killed, kill := context.WithCancel(ctx)
		d.onStop = func(string) { kill(); <-ended }
		if _, err := r.deps.Docker.StopContainer(killed, c.id, stopTimeout); !errors.Is(err, context.Canceled) {
			t.Fatalf("%s: the stop of a caller that left ended with %v", c.name, err)
		}
		if err := c.putBack(end); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		if down := d.down(); len(down) != 0 {
			t.Errorf("%s: containers %q are down afterwards, want none", c.name, down)
		}
		if got := slices.Compact(d.take()); !slices.Equal(got, c.want) {
			t.Errorf("%s: events %q, want %q", c.name, got, c.want)
		}
		if _, left := r.stopFile("a.stopped"); left || len(r.lockRows()) != 0 {
			t.Errorf("%s: the stop-state file is there: %v, lock rows %q; want neither", c.name, left, r.lockRows())
		}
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
	d.has(dockerContainer("c7", "", "pgdata"))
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

// A run that ended without a record gets one, once: from the unit's own finish
// after a kill, and from the agent after a power cut.
func TestCutOffRunIsRecorded(t *testing.T) {
	ctx := context.Background()
	r := newRunRig(t)
	r.useStopDocker()
	r.apply("create", validPlan("a"))
	t.Setenv("RUNTIME_DIRECTORY", t.TempDir())
	// Listing the runs is to read here, and not to reconcile.
	old := reconcileStopped
	reconcileStopped = func(context.Context, RunDeps, core.Units) error { return nil }
	t.Cleanup(func() { reconcileStopped = old })
	units := &stateUnits{active: map[string]bool{}}
	begun := func() {
		t.Helper()
		if err := r.deps.begin(ctx, "a", r.clock.Now()); err != nil {
			t.Fatal(err)
		}
	}
	wantLast := func(n int, code, cause string) {
		t.Helper()
		l := r.runList(RunListInput{})
		if len(l.Runs) != n {
			t.Fatalf("%d runs, want %d: %+v", len(l.Runs), n, l.Runs)
		}
		last := l.Runs[n-1]
		if code != "" && (last.State != RunFailed || last.ErrorCode != code || !strings.Contains(last.Cause, cause) || last.NextDue == "" || last.Start == "") {
			t.Errorf("last run %+v, want failed with %s: %s", last, code, cause)
		}
	}

	lock := r.deps.Lock
	r.deps.Lock = func(ctx context.Context, wait time.Duration) (func(), error) {
		if began, err := r.deps.running(ctx); err != nil || len(began) != 1 {
			t.Errorf("a run that waits for the lock is noted as %v, %v", began, err)
		}
		return lock(ctx, wait)
	}
	r.mustRun("a")
	if err := errors.Join(Finish(ctx, r.deps, "a"), Reconcile(ctx, r.deps, units)); err != nil {
		t.Fatal(err)
	}
	wantLast(1, "", "")

	begun()
	units.active[serviceName("a")] = true
	if err := Reconcile(ctx, r.deps, units); err != nil {
		t.Fatal(err)
	}
	wantLast(1, "", "")
	t.Setenv("SERVICE_RESULT", "oom-kill")
	if err := Finish(ctx, r.deps, "a"); err != nil {
		t.Fatal(err)
	}
	wantLast(2, "backups.interrupted", "ran out of memory")

	begun()
	units.active[serviceName("a")] = false
	for range 2 {
		if err := Reconcile(ctx, r.deps, units); err != nil {
			t.Fatal(err)
		}
	}
	wantLast(3, "backups.interrupted", "power cut")

	// One that recorded itself meanwhile is not recorded again.
	begun()
	began, err := r.deps.running(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := Finish(ctx, r.deps, "a"); err != nil {
		t.Fatal(err)
	}
	if err := r.deps.recordCutOff(ctx, "a", began["a"], "x"); err != nil {
		t.Fatal(err)
	}
	wantLast(4, "backups.interrupted", "ran out of memory")

	// The plan starts again before the agent has looked, as at the boot after a
	// power cut.
	begun()
	r.clock.Advance(time.Hour)
	if rec := r.mustRun("a"); rec.State != RunSucceeded {
		t.Errorf("the run after it: %+v", rec)
	}
	wantLast(6, "", "")
	if lost := r.runList(RunListInput{}).Runs[4]; lost.State != RunFailed || lost.ErrorCode != string(errcode.BackupsInterrupted) || !strings.Contains(lost.Cause, "power cut") {
		t.Errorf("the run before it is listed as %+v, want it cut off", lost)
	}
}

// TestDockersWordsAreForAdmins: they can quote a container's whole command. One
// container that Docker refuses and one that runs into a limit give both errors.
func TestDockersWordsAreForAdmins(t *testing.T) {
	refused := fmt.Errorf("start container c1: %w", &dockerapi.APIError{StatusCode: 500, Message: `exec: "/app --password hunter2": not found`})
	for name, err := range map[string]error{
		"alone":           refused,
		"with a deadline": errors.Join(refused, fmt.Errorf("start container c2: %w", context.DeadlineExceeded)),
		"after one":       errors.Join(context.DeadlineExceeded, refused),
	} {
		code, cause := failure(err, nil)
		if code != string(errcode.DockerFailed) || !strings.Contains(cause, "hunter2") {
			t.Fatalf("%s: failure is %s, %q; want what Docker said, under %s", name, code, cause, errcode.DockerFailed)
		}
		if got := causeBelowAdmin(code, cause); got != errcode.DockerFailed.Title() {
			t.Errorf("%s: below admin the cause is %q", name, got)
		}
	}
	for name, coded := range map[string]error{"before": errors.Join(errcode.New(errcode.Unavailable, "no answer"), refused), "after": errors.Join(refused, errcode.New(errcode.Unavailable, "no answer"))} {
		if code, cause := failure(coded, nil); causeBelowAdmin(code, cause) == cause && strings.Contains(cause, "hunter2") {
			t.Errorf("a coded error %s it: everybody reads %q", name, cause)
		}
	}
}
