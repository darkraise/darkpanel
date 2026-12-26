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
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/agent/runtime"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/backups/controller"
	"github.com/darkraise/darkpanel/internal/modules/databases"
	"github.com/darkraise/darkpanel/internal/platform"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

const (
	runHost     = "01JHOSTAAAAAAAAAAAAAAAAAAA"
	appdataPath = "/var/lib/docker/volumes/appdata/_data"
	snapshotA   = "4f1c2d3e4f1c2d3e4f1c2d3e4f1c2d3e4f1c2d3e4f1c2d3e4f1c2d3e4f1c2d3e"
)

// pipeFake is the runner of a run: Pipe answers restic backup through
// backup, which writes restic's stdout, after reading its input to the end,
// and restic snapshots through list, which lists nothing when nil. Run
// answers systemd-analyze through elapse, the next 03:00 UTC when nil, and
// restic through run, which succeeds when nil.
type pipeFake struct {
	// open answers the opening of the repository, which is not among calls.
	open   func(context.Context) (core.CmdResult, error)
	mu     sync.Mutex
	calls  []core.Cmd
	backup func(cmd core.Cmd, stdout io.Writer) error
	inputs []pipeInput
	run    func(cmd core.Cmd) (core.CmdResult, error)
	list   func(cmd core.Cmd) (string, error)
	elapse func(cmd core.Cmd) (core.CmdResult, error)
	// hangs picks the Pipe calls that last until their context ends.
	hangs func(cmd core.Cmd) bool
}

// pipeInput is what a Pipe call read from its input and the error that
// reading ended on.
type pipeInput struct {
	args []string
	data string
	err  error
}

// notStarted is what the agent's runner answers once ctx has ended.
func notStarted(ctx context.Context, cmd core.Cmd) error {
	if ctx.Err() == nil {
		return nil
	}
	return fmt.Errorf("platform: run %s: %w", cmd.Path, ctx.Err())
}

func (f *pipeFake) Run(ctx context.Context, cmd core.Cmd) (core.CmdResult, error) {
	if err := notStarted(ctx, cmd); err != nil {
		return core.CmdResult{}, err
	}
	if slices.Contains(cmd.Args, "cat") && slices.Contains(cmd.Args, "config") && slices.Contains(cmd.Args, "--no-lock") {
		if f.open != nil {
			return f.open(ctx)
		}
		return core.CmdResult{}, nil
	}
	f.mu.Lock()
	f.calls = append(f.calls, cmd)
	f.mu.Unlock()
	switch {
	case cmd.Path == platform.SystemdAnalyzePath && f.elapse != nil:
		return f.elapse(cmd)
	case cmd.Path == platform.SystemdAnalyzePath:
		return elapseAt0300(cmd)
	case f.run != nil:
		return f.run(cmd)
	}
	return core.CmdResult{}, nil
}

// elapseAt0300 answers platform.NextElapseArgs as a UTC host does for a
// schedule that elapses daily at 03:00.
func elapseAt0300(cmd core.Cmd) (core.CmdResult, error) {
	secs, err := strconv.ParseInt(strings.TrimPrefix(cmd.Args[2], "--base-time=@"), 10, 64)
	if err != nil || len(cmd.Args) != 5 {
		return core.CmdResult{}, fmt.Errorf("unexpected systemd-analyze %q", cmd.Args)
	}
	base := time.Unix(secs, 0).UTC()
	next := time.Date(base.Year(), base.Month(), base.Day(), 3, 0, 0, 0, time.UTC)
	if !next.After(base) {
		next = next.AddDate(0, 0, 1)
	}
	return core.CmdResult{Stdout: []byte("  Original form: daily\n    Next elapse: " + next.Format("Mon 2006-01-02 15:04:05 UTC") + "\n")}, nil
}

// ran are the restic calls of subcommand sub, in order.
func (f *pipeFake) ran(sub string) []core.Cmd {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []core.Cmd
	for _, c := range f.calls {
		if c.Path == platform.ResticPath() && c.Args[0] == sub {
			out = append(out, c)
		}
	}
	return out
}

func (f *pipeFake) Stream(context.Context, string, []string, func([]byte) error) error {
	return errors.New("pipeFake: Stream")
}

func (f *pipeFake) Pipe(ctx context.Context, cmd core.Cmd, stdin io.Reader, stdout io.Writer) error {
	if err := notStarted(ctx, cmd); err != nil {
		return err
	}
	if f.hangs != nil && f.hangs(cmd) {
		<-ctx.Done()
		return fmt.Errorf("platform: %s: %w", cmd.Path, context.Cause(ctx))
	}
	var in pipeInput
	if stdin != nil {
		data, err := io.ReadAll(stdin)
		in = pipeInput{args: cmd.Args, data: string(data), err: err}
	}
	f.mu.Lock()
	f.calls = append(f.calls, cmd)
	if stdin != nil {
		f.inputs = append(f.inputs, in)
	}
	f.mu.Unlock()
	if cmd.Args[0] == "snapshots" {
		out := "[]"
		if f.list != nil {
			var err error
			if out, err = f.list(cmd); err != nil {
				return err
			}
		}
		_, err := io.WriteString(stdout, out)
		return err
	}
	if f.backup == nil {
		return nil
	}
	if in.err != nil && in.data == "" {
		// The runner kills restic when its input fails.
		return fmt.Errorf("platform: %s: %w", cmd.Path, in.err)
	}
	if err := f.backup(cmd, stdout); err != nil {
		return err
	}
	return readNothing(cmd, in.data)
}

// readNothing is how restic 0.20.0 ends a backup --stdin whose input was
// empty: it writes a snapshot without the file and exits 3.
func readNothing(cmd core.Cmd, input string) error {
	if !slices.Contains(cmd.Args, "--stdin") || input != "" {
		return nil
	}
	return &platform.StreamExit{Path: cmd.Path, Code: 3, Stderr: "error: failed to save /" + values(cmd.Args, "--stdin-filename")[0] + ": no data read\n"}
}

// summaryOK writes a status line and restic's summary for snapshotA.
func summaryOK(_ core.Cmd, stdout io.Writer) error {
	_, err := io.WriteString(stdout, `{"message_type":"status","percent_done":0.5}`+"\n"+
		`{"message_type":"summary","files_new":3,"files_changed":1,"files_unmodified":10,"total_files_processed":14,`+
		`"data_added":2048,"snapshot_id":"`+snapshotA+`"}`+"\n")
	return err
}

// toolsFake ensures restic at the pinned path and records each Prune with
// whether the host lock was held then.
type toolsFake struct {
	held   *bool
	prunes []string
	err    error
}

func (t *toolsFake) Ensure(context.Context, string) (string, error) {
	return platform.ResticPath(), t.err
}

func (t *toolsFake) Prune(name, keep string) error {
	t.prunes = append(t.prunes, name+" "+keep+" held="+map[bool]string{true: "yes", false: "no"}[*t.held])
	return nil
}

// runRig is a plan rig whose repository D1 holds real sealed secrets, with
// a fake Docker that has volume appdata.
type runRig struct {
	*planRig
	pipe  *pipeFake
	tools *toolsFake
	held  bool
	locks int
	deps  RunDeps
}

func newRunRig(t *testing.T) *runRig {
	t.Helper()
	pr := newPlanRig(t)
	r := &runRig{planRig: pr, pipe: &pipeFake{backup: summaryOK}}
	r.tools = &toolsFake{held: &r.held}
	ctx := context.Background()
	s := coretest.Sealer{}
	pw, err := s.Seal(passwordAD("D1"), []byte(repoPassword))
	if err != nil {
		t.Fatal(err)
	}
	sec, err := s.Seal(secretAD("D1"), []byte(repoSecret))
	if err != nil {
		t.Fatal(err)
	}
	target, err := json.Marshal(s3Target())
	if err != nil {
		t.Fatal(err)
	}
	if err := pr.db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE backups_repos SET target_json = ?, password_ct = ?, secret_ct = ? WHERE destination_id = 'D1'`,
			string(target), pw, sec)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	r.deps = RunDeps{DB: pr.db, Sealer: s, Exec: r.pipe, Docker: dockerapi.New(fakeDockerSocket(t)), Tools: r.tools, Clock: r.clock,
		HostID: runHost, HostName: "web-1",
		Lock: func(context.Context, time.Duration) (func(), error) {
			r.held = true
			r.locks++
			return func() { r.held = false }, nil
		},
	}
	// The sources are named only: whether this machine has them says nothing.
	oldPolicy, oldEmpty := policyDenied, emptyDir
	policyDenied, emptyDir = func() bool { return false }, func(string) bool { return false }
	t.Cleanup(func() { policyDenied, emptyDir = oldPolicy, oldEmpty })
	return r
}

// fakeDockerSocket serves volume appdata on a Unix socket.
func fakeDockerSocket(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "dk")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	mux := http.NewServeMux()
	mux.HandleFunc("GET /version", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"Version":"29.9.1","ApiVersion":"1.49","MinAPIVersion":"1.44"}`)
	})
	mux.HandleFunc("GET /v1.49/volumes/appdata", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"Name":"appdata","Driver":"local","Mountpoint":"`+appdataPath+`"}`)
	})
	mux.HandleFunc("GET /v1.49/volumes/keys", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"Name":"keys","Driver":"local","Mountpoint":"/var/lib/docker/volumes/keys/_data",`+
			`"Options":{"type":"none","o":"bind","device":"/etc/darkpanel"}}`)
	})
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

func (r *runRig) runs(slug string) []string {
	r.t.Helper()
	rows, err := r.db.Read().Query(`SELECT id FROM backups_runs WHERE plan = ? ORDER BY id`, slug)
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			r.t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return ids
}

func (r *runRig) runList(in RunListInput) RunList {
	r.t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		r.t.Fatal(err)
	}
	out, err := r.engine.Read(context.Background(), operator, core.ActionRef{Name: ID + ".run.list", Version: 1}, raw)
	if err != nil {
		r.t.Fatal(err)
	}
	var l RunList
	if err := json.Unmarshal(out, &l); err != nil {
		r.t.Fatal(err)
	}
	return l
}

func (r *runRig) setFlag(on bool) {
	r.t.Helper()
	v := map[bool]string{true: "1", false: "0"}[on]
	if err := r.db.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO core_meta (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`,
			runtime.MetaModuleEnabledPrefix+ID, v)
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
}

// values are the values of each name option in args, in order.
func values(args []string, name string) []string {
	var out []string
	for i := 0; i+1 < len(args); i++ {
		if args[i] == name {
			out = append(out, args[i+1])
		}
	}
	return out
}

// operands are the arguments of a restic backup call that are no option or
// option value.
func operands(args []string) []string {
	valued := map[string]bool{"--tag": true, "--add": true, "--host": true, "--retry-lock": true, "--exclude": true, "--repo": true, "--cache-dir": true, "-o": true,
		"--stdin-filename": true, "--group-by": true, "--keep-last": true, "--keep-hourly": true, "--keep-daily": true, "--keep-weekly": true,
		"--keep-monthly": true, "--keep-yearly": true}
	var out []string
	for i := 1; i < len(args); i++ {
		switch {
		case valued[args[i]]:
			i++
		case strings.HasPrefix(args[i], "-"):
		default:
			out = append(out, args[i])
		}
	}
	return out
}

func TestRunFilesSnapshot(t *testing.T) {
	r := newRunRig(t)
	in := validPlan("a")
	in.Sources = Sources{Paths: []string{"/srv", "/"}, Volumes: []VolumeSource{{Name: "appdata"}}}
	in.Excludes = []string{"*.tmp", "/srv/cache"}
	r.apply("create", in)
	r.clock.Advance(time.Minute)

	rec, err := Run(context.Background(), r.deps, "a")
	if err != nil {
		t.Fatal(err)
	}
	if len(r.pipe.ran("backup")) != 1 {
		t.Fatalf("restic calls %+v, want one backup", r.pipe.calls)
	}
	c := r.pipe.ran("backup")[0]
	if c.Path != platform.ResticPath() || c.Args[0] != "backup" || !slices.Contains(c.Args, "--json") {
		t.Errorf("call %s %q, want restic backup --json", c.Path, c.Args)
	}
	if got := operands(c.Args); !slices.Equal(got, []string{"/srv", "/", appdataPath}) {
		t.Errorf("backup targets %q, want /srv, / and the volume's mount point", got)
	}
	if got := values(c.Args, "--tag"); !slices.Equal(got, []string{"darkpanel,plan:a,run,kind:files," + r.row("a").series("files", "/", "/srv", "volume appdata")}) {
		t.Errorf("tags %q", got)
	}
	if got := values(c.Args, "--host"); !slices.Equal(got, []string{runHost}) {
		t.Errorf("--host %q, want the host id", got)
	}
	wantEx := []string{"*.tmp", "/srv/cache", "/proc", "/sys", "/dev", "/run", "/etc/darkpanel", "/var/lib/darkpanel",
		"/var/cache/darkpanel-restic", "/var/lib/darkpanel-data/restores"}
	if got := values(c.Args, "--exclude"); !slices.Equal(got, wantEx) {
		t.Errorf("excludes %q, want %q", got, wantEx)
	}
	if c.Env["RESTIC_PASSWORD"] != repoPassword || c.Env["AWS_SECRET_ACCESS_KEY"] != repoSecret {
		t.Errorf("restic environment %v lacks the repository's secrets", c.Env)
	}
	// The production allowlist takes the vector: the runner refuses before
	// it starts anything, and this host has no pinned restic to start.
	if err := platform.NewRunner(platform.ProductionRules()).Pipe(context.Background(), c, nil, io.Discard); err == nil ||
		strings.Contains(err.Error(), "not allowed") || strings.Contains(err.Error(), "allowlist") {
		t.Errorf("the production runner on %q: %v, want only the missing program", c.Args, err)
	}
	want := SnapshotRun{ID: snapshotA, Kind: "files", Source: "/srv, /, volume appdata", Files: 14, BytesAdded: 2048, State: RunSucceeded}
	if rec.State != RunSucceeded || len(rec.Snapshots) != 1 || rec.Snapshots[0] != want {
		t.Errorf("record %+v, want succeeded with %+v", rec, want)
	}
	if rec.Start != "2026-12-06T12:01:00Z" || rec.End != rec.Start || rec.ID == "" {
		t.Errorf("record times %s to %s, id %q", rec.Start, rec.End, rec.ID)
	}
	if r.locks != 1 || r.held {
		t.Errorf("the host lock was taken %d times and held after the run: %v", r.locks, r.held)
	}
	l := r.runList(RunListInput{})
	if len(l.Runs) != 1 || l.Runs[0].ID != rec.ID || l.Runs[0].Snapshots[0] != want {
		t.Errorf("run.list %+v, want the record", l.Runs)
	}
}

func TestRunRefusesLinkedSource(t *testing.T) {
	r := newRunRig(t)
	in := validPlan("a")
	in.Sources = Sources{Paths: []string{"/srv", "/opt/keys"}}
	r.apply("create", in)
	evalSymlinks = func(p string) (string, error) {
		switch p {
		case "/opt/keys":
			return "/etc/darkpanel/keys", nil
		case "/srv":
			return "/data/srv", nil
		}
		return p, nil
	}
	rec, err := Run(context.Background(), r.deps, "a")
	if err != nil {
		t.Fatal(err)
	}
	// restic reads the resolved path, so the fixed excludes match what it
	// walks.
	if got := operands(r.pipe.ran("backup")[0].Args); !slices.Equal(got, []string{"/data/srv"}) {
		t.Errorf("backup targets %q, want /data/srv alone", got)
	}
	if rec.State != RunPartial || len(rec.Snapshots) != 2 || rec.Snapshots[0].ErrorCode != string(errcode.BackupsSourceRefused) ||
		rec.ErrorCode != string(errcode.BackupsSourceRefused) {
		t.Errorf("record %+v, want partial with /opt/keys refused", rec)
	}
}

// TestRunRefusesSourcesItLeavesOut: restic stores nothing of a source that
// its own excludes cover and calls that a success.
func TestRunRefusesSourcesItLeavesOut(t *testing.T) {
	r := newRunRig(t)
	r.useStopDocker()
	rigVolumes["data"] = true
	t.Cleanup(func() { delete(rigVolumes, "data") })
	in := validPlan("a")
	in.Sources = Sources{Paths: []string{"/opt/kept"}, Volumes: []VolumeSource{{Name: "data"}}}
	r.apply("create", in)
	evalSymlinks = func(p string) (string, error) {
		switch p {
		case "/opt/kept", "/data/lib":
			return RestoresDir + "/01JRESTORE", nil
		}
		return p, nil
	}
	rec := r.mustRun("a")
	if n := len(r.pipe.ran("backup")); n != 0 || rec.State != RunFailed || rec.ErrorCode != string(errcode.BackupsSourceRefused) || len(rec.Snapshots) != 2 {
		t.Fatalf("record %+v after %d backups, want both sources refused and no backup", rec, n)
	}
	for i, want := range []string{"/opt/kept leads to " + RestoresDir + "/01JRESTORE", "volume data binds /data/lib"} {
		if s := rec.Snapshots[i]; s.ErrorCode != string(errcode.BackupsSourceRefused) || !strings.Contains(s.Cause, want) {
			t.Errorf("source %s: %s, %q; want %s and %q", s.Source, s.ErrorCode, s.Cause, errcode.BackupsSourceRefused, want)
		}
	}
}

// TestRunRefusesLinkedRoots: on a host whose /var is a link to another
// disk, restic walks the disk, so the refused roots, the cache and the
// restored copies are excluded and refused where they really are too.
func TestRunRefusesLinkedRoots(t *testing.T) {
	r := newRunRig(t)
	evalSymlinks = func(p string) (string, error) {
		switch {
		case p == "/opt/state":
			return "/mnt/[d]1/lib/darkpanel/agent", nil
		case p == CacheDir:
			return "", &fs.PathError{Op: "lstat", Path: p, Err: fs.ErrNotExist}
		case strings.HasPrefix(p, "/var/"):
			return "/mnt/[d]1" + strings.TrimPrefix(p, "/var"), nil
		}
		return p, nil
	}
	for _, p := range []string{"/mnt/[d]1/lib/darkpanel", "/mnt/[d]1/lib/darkpanel/agent"} {
		in := validPlan("x")
		in.Sources.Paths = []string{p}
		if _, err := r.planAs(agentAdmin, "create", in); errcode.From(err).Code != errcode.BackupsSourceRefused {
			t.Errorf("a plan of %s: %v, want %s", p, err, errcode.BackupsSourceRefused)
		}
	}
	in := validPlan("a")
	in.Sources = Sources{Paths: []string{"/mnt/[d]1", "/opt/state"}, Volumes: []VolumeSource{{Name: "appdata"}}}
	r.apply("create", in)
	rec := r.mustRun("a")
	if len(r.pipe.ran("backup")) != 1 {
		t.Fatalf("restic calls %+v, want one backup", r.pipe.calls)
	}
	c := r.pipe.ran("backup")[0]
	if got := operands(c.Args); !slices.Equal(got, []string{"/mnt/[d]1", "/mnt/[d]1/lib/docker/volumes/appdata/_data"}) {
		t.Errorf("backup targets %q, want the disk and the volume", got)
	}
	// restic reads an exclude as a pattern, where [d] matches the letter d.
	want := append(slices.Clone(fixedExcludes), `/mnt/\[d]1/lib/darkpanel`, `/mnt/\[d]1/lib/darkpanel-data/restores`)
	if got := values(c.Args, "--exclude"); !slices.Equal(got, want) {
		t.Errorf("excludes %q, want %q", got, want)
	}
	allowedByRules(t, []core.Cmd{c})
	if rec.State != RunPartial || len(rec.Snapshots) != 2 || rec.Snapshots[0].Source != "/opt/state" ||
		rec.Snapshots[0].ErrorCode != string(errcode.BackupsSourceRefused) {
		t.Errorf("record %+v, want partial with /opt/state refused", rec)
	}

	// Where a root really is must be known before anything is read.
	evalSymlinks = func(p string) (string, error) {
		if p == "/var/lib/darkpanel" {
			return "", &fs.PathError{Op: "lstat", Path: p, Err: syscall.EIO}
		}
		return p, nil
	}
	if rec := r.mustRun("a"); rec.State != RunFailed || len(r.pipe.ran("backup")) != 1 {
		t.Errorf("a run that cannot tell where a refused root is: %+v after %d backups, want failed and none more", rec, len(r.pipe.ran("backup")))
	}
}

// linkRig is a run rig over real directories and symbolic links below a base
// directory of its own; every other path is taken for the one it names.
func linkRig(t *testing.T, dirs []string, links map[string]string) (r *runRig, base string) {
	t.Helper()
	r = newRunRig(t)
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range dirs {
		if err := os.MkdirAll(filepath.Join(base, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for link, to := range links {
		if err := os.Symlink(filepath.Join(base, to), filepath.Join(base, link)); err != nil {
			t.Fatal(err)
		}
	}
	evalSymlinks = func(p string) (string, error) {
		if strings.HasPrefix(p, base) {
			return filepath.EvalSymlinks(p)
		}
		return p, nil
	}
	return r, base
}

// createExcluding creates the plan in with excludes that its check would not
// let through, as a link made since can leave them.
func (r *runRig) createExcluding(in PlanInput) {
	r.t.Helper()
	raw, err := json.Marshal(in.Excludes)
	if err != nil {
		r.t.Fatal(err)
	}
	in.Excludes = nil
	r.apply("create", in)
	r.exec(`UPDATE backups_plans SET excludes_json = ? WHERE slug = ?`, string(raw), in.Slug)
}

// TestExcludesBelowALink: restic walks each source with its symbolic links
// resolved, where a pattern with the source's written path matches nothing.
// Such a pattern is also given with the source's real path.
func TestExcludesBelowALink(t *testing.T) {
	r, base := linkRig(t, []string{"disk/[d]1/srv/cache", "disk/al", "big/www", "home", "logs/app"},
		map[string]string{"srv": "disk/[d]1/srv", "home/al": "disk/al", "disk/[d]1/srv/www": "big/www", "disk/[d]1/srv/logs": "logs"})
	r.useStopDocker()
	rigVolumes["data"] = true
	t.Cleanup(func() { delete(rigVolumes, "data") })
	// B stands for the base directory; restic reads [d] as the letter d.
	const srv = `B/disk/\[d]1/srv`
	cases := []struct{ exclude, also string }{
		{"B/srv/cache", srv + "/cache"},
		{"B/srv/cache/", srv + "/cache"},
		{"B/srv/new/tmp", srv + "/new/tmp"},
		{"B/srv/*/tmp", srv + "/*/tmp"},
		{"B/srv/**/node_modules", srv + "/**/node_modules"},
		{`B/srv/\[x]/tmp`, srv + `/\[x]/tmp`},
		{"B/srv/[ax]/tmp", srv + "/[ax]/tmp"},
		// A later pattern overrides an earlier one, so each keeps its place.
		{"!B/srv/cache/keep", "!" + srv + "/cache/keep"},
		// All of a source but one directory.
		{"B/srv/*", srv + "/*"},
		{"!B/srv/[x]", "!" + srv + "/[x]"},
		// A source that an earlier pattern covers is brought back whole.
		{"!B/srv", "!" + srv},
		{"!B/home/*", "!B/disk/al"},
		// restic stores a link in a source as one and does not follow it, so
		// what such a link leads to stays.
		{"B/srv/www/cache", srv + "/www/cache"},
		{"B/srv/logs/*/old", srv + "/logs/*/old"},
		{"B/srv/logs/app/*", srv + "/logs/app/*"},
		// A wildcard may stand for the source's own names.
		{"B/home/*/.cache", "B/disk/al/.cache"},
		{"B/home/a[l]/tmp", "B/disk/al/tmp"},
		{"B/home/**/node_modules", "B/disk/al/**/node_modules"},
		{"B/ho*/al/x/**/y", "B/disk/al/x/**/y"},
		// A volume that binds a directory is read there.
		{"/var/lib/docker/volumes/data/_data/tmp", "/data/lib/tmp"},
		{"/var/lib/docker/volumes/*/_data/log", "/data/lib/log"},
		// As typed they match there too.
		{"B/**/thumbs", ""},
		{"/**/dist", ""},
		// They name a source itself, or no part of one.
		{"B/srv", ""},
		{"B/home/*", ""},
		{"B/home/**", ""},
		{"B/opt/app/tmp", ""},
		{"B/srv2/cache", ""},
		{"*.tmp", ""},
		{"srv/cache", ""},
	}
	at := func(s string) string { return strings.Replace(s, "B/", base+"/", 1) }
	in := validPlan("a")
	in.Sources = Sources{Paths: []string{base + "/srv", base + "/home/al", base + "/logs/app"}, Volumes: []VolumeSource{{Name: "data"}}}
	var want []string
	for _, c := range cases {
		in.Excludes = append(in.Excludes, at(c.exclude))
		if want = append(want, at(c.exclude)); c.also != "" {
			want = append(want, at(c.also))
		}
	}
	want = append(want, fixedExcludes...)
	r.createExcluding(in)
	r.mustRun("a")
	c := r.pipe.ran("backup")[0]
	got := values(c.Args, "--exclude")
	for i := range max(len(got), len(want)) {
		if i >= len(got) || i >= len(want) || got[i] != want[i] {
			t.Fatalf("exclude %d differs:\n%q\nwant\n%q", i, got[min(i, len(got)):], want[min(i, len(want)):])
		}
	}
	allowedByRules(t, []core.Cmd{c})
}

// TestExcludesSpareOtherSources: whoever may write in a directory can put a
// link there. An exclude that leads through it takes nothing from what the
// plan names as a source by another name.
func TestExcludesSpareOtherSources(t *testing.T) {
	for _, c := range []struct {
		name     string
		dirs     []string
		link, to string
		sources  []string
		excludes []string
		also     []string // what the run gives besides the plan's own and the fixed ones
	}{
		{"a user links his cache to another's home", []string{"home/alice", "home/bob"}, "home/bob/cache", "home/alice",
			[]string{"home"}, []string{"home/bob/cache/*"}, nil},
		{"a container links its volume to a site", []string{"volume", "srv/shop"}, "volume/cache", "srv/shop",
			[]string{"volume", "srv"}, []string{"volume/cache/*"}, nil},
		{"a source links to part of another", []string{"srv", "var/log"}, "srv/logs", "var/log",
			[]string{"srv", "var"}, []string{"srv/logs/*"}, nil},
		{"a link names the newest dump", []string{"dumps/day2"}, "dumps/latest", "dumps/day2",
			[]string{"dumps"}, []string{"dumps/latest/*"}, nil},
		// The source itself is the link.
		{"a user links his site to another's files", []string{"home/alice/docs", "home/bob"}, "home/bob/site", "home/alice/docs",
			[]string{"home/alice", "home/bob/site"}, []string{"home/bob/site/*", "home/*/site/**/*.db"}, nil},
		{"a source holds another's part", []string{"disk/srv/app", "disk/srv/cache"}, "srv", "disk/srv",
			[]string{"srv", "disk/srv/app"}, []string{"srv/*/tmp", "srv/a*", "srv/cache"}, []string{"disk/srv/cache"}},
		// Both sources go by the same names there.
		{"a source lies in another", []string{"disk/srv/app"}, "srv", "disk/srv",
			[]string{"srv", "srv/app"}, []string{"srv/app/tmp", "srv/*/log", "srv/**/x"},
			[]string{"disk/srv/app/tmp", "disk/srv/*/log", "disk/srv/**/x"}},
	} {
		r, base := linkRig(t, c.dirs, map[string]string{c.link: c.to})
		in := validPlan("a")
		in.Sources = Sources{}
		for _, s := range c.sources {
			in.Sources.Paths = append(in.Sources.Paths, filepath.Join(base, s))
		}
		for _, x := range c.excludes {
			in.Excludes = append(in.Excludes, base+"/"+x)
		}
		r.createExcluding(in)
		r.mustRun("a")
		var also []string
		for _, x := range values(r.pipe.ran("backup")[0].Args, "--exclude") {
			if !slices.Contains(in.Excludes, x) && !slices.Contains(fixedExcludes, x) {
				also = append(also, strings.TrimPrefix(x, base+"/"))
			}
		}
		if !slices.Equal(also, c.also) {
			t.Errorf("%s: with excludes %q a run also leaves out %q, want %q", c.name, c.excludes, also, c.also)
		}
	}
}

func TestRunSkippedWhenBusy(t *testing.T) {
	r := newRunRig(t)
	r.apply("create", validPlan("a"))
	var waited time.Duration
	r.deps.Lock = func(_ context.Context, wait time.Duration) (func(), error) {
		waited = wait
		r.clock.Advance(wait + time.Second)
		return nil, errcode.New(errcode.BackupsBusy, "held")
	}
	rec, err := Run(context.Background(), r.deps, "a")
	if err != nil {
		t.Fatal(err)
	}
	if waited != time.Hour {
		t.Errorf("waited at most %s for the lock, want 1 h", waited)
	}
	if rec.State != RunSkipped || rec.ErrorCode != string(errcode.BackupsBusy) || len(rec.Snapshots) != 0 {
		t.Errorf("record %+v, want skipped with %s", rec, errcode.BackupsBusy)
	}
	if rec.Start != "2026-12-06T12:00:00Z" || rec.End != "2026-12-06T13:00:01Z" {
		t.Errorf("record times %s to %s", rec.Start, rec.End)
	}
	if slices.ContainsFunc(r.pipe.calls, func(c core.Cmd) bool { return c.Path == platform.ResticPath() }) || len(r.tools.prunes) != 0 {
		t.Errorf("a skipped run ran %+v and pruned %q", r.pipe.calls, r.tools.prunes)
	}
	if len(r.runs("a")) != 1 {
		t.Errorf("runs %q, want the skipped one recorded", r.runs("a"))
	}
}

func TestRunRefusedWhenModuleOff(t *testing.T) {
	for _, c := range []struct {
		name   string
		flag   bool
		denied bool
	}{{"flag off", false, false}, {"denied by policy", true, true}} {
		t.Run(c.name, func(t *testing.T) {
			r := newRunRig(t)
			r.apply("create", validPlan("a"))
			r.setFlag(c.flag)
			policyDenied = func() bool { return c.denied }
			_, err := Run(context.Background(), r.deps, "a")
			if errcode.From(err).Code != errcode.ModuleUnavailable {
				t.Errorf("Run: %v, want %s", err, errcode.ModuleUnavailable)
			}
			if len(r.pipe.calls) != 0 || r.locks != 0 || len(r.runs("a")) != 0 {
				t.Errorf("an off module ran %+v, took the lock %d times and recorded %q", r.pipe.calls, r.locks, r.runs("a"))
			}
			if l := r.runList(RunListInput{}); l.Module != "off" {
				t.Errorf("run.list module %q, want off", l.Module)
			}
		})
	}
}

func TestRunFailureRedacted(t *testing.T) {
	r := newRunRig(t)
	r.apply("create", validPlan("a"))
	r.pipe.backup = func(core.Cmd, io.Writer) error {
		return &platform.StreamExit{Path: platform.ResticPath(), Code: 1,
			Stderr: "Fatal: unable to open repository with password " + repoPassword + " and key " + repoSecret + " " + strings.Repeat("x", 400)}
	}
	rec, err := Run(context.Background(), r.deps, "a")
	if err != nil {
		t.Fatal(err)
	}
	if rec.State != RunFailed || len(rec.Snapshots) != 1 || rec.Snapshots[0].State != RunFailed {
		t.Fatalf("record %+v, want failed", rec)
	}
	if !strings.Contains(rec.Cause, "[redacted]") || len(rec.Cause) > 300 {
		t.Errorf("cause %q (%d bytes), want [redacted] and at most 300 bytes", rec.Cause, len(rec.Cause))
	}
	raw, err := json.Marshal(r.runList(RunListInput{}))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{repoPassword, repoSecret} {
		if strings.Contains(string(raw), s) {
			t.Errorf("the stored record holds a secret: %s", raw)
		}
	}
}

func TestRunThatFailsBeforeItsSnapshots(t *testing.T) {
	r := newRunRig(t)
	r.apply("create", validPlan("a"))
	r.tools.err = errcode.New(errcode.ToolsChecksumMismatch, "restic does not match its pinned checksum")
	rec, err := Run(context.Background(), r.deps, "a")
	if err != nil {
		t.Fatal(err)
	}
	if rec.State != RunFailed || rec.ErrorCode != string(errcode.ToolsChecksumMismatch) {
		t.Errorf("record %+v, want failed with %s", rec, errcode.ToolsChecksumMismatch)
	}
	raw, err := r.engine.Read(context.Background(), operator, core.ActionRef{Name: ID + ".run.list", Version: 1}, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"snapshots":[]`) {
		t.Errorf("run.list answers %s, want an empty list of snapshots", raw)
	}
}

// restic would repeat it for 15 minutes in each of the run's calls.
func TestRunEndsWhenTheRepositoryDoesNotOpen(t *testing.T) {
	old := runOpenTimeout
	runOpenTimeout = 10 * time.Millisecond
	t.Cleanup(func() { runOpenTimeout = old })
	r := newRunRig(t)
	r.apply("create", validPlan("a"))
	r.pipe.open = func(ctx context.Context) (core.CmdResult, error) {
		<-ctx.Done()
		return core.CmdResult{Stderr: []byte("Load(<config/0>, 0, 0) returned error, retrying after 1.1s: The access key ID you provided does not exist\n")}, ctx.Err()
	}
	before := len(r.pipe.calls)
	rec, err := Run(context.Background(), r.deps, "a")
	if err != nil {
		t.Fatal(err)
	}
	if rec.State != RunFailed || !strings.Contains(rec.Cause, "The access key ID you provided does not exist") {
		t.Errorf("record %+v, want failed with what the server said", rec)
	}
	for _, c := range r.pipe.calls[before:] {
		if c.Path == platform.ResticPath() {
			t.Errorf("restic %q ran after the repository did not open", c.Args)
		}
	}
	if rows := r.lockRows(); len(rows) != 0 {
		t.Errorf("lock rows after the run %q, want none", rows)
	}
}

func TestHostLockExclusive(t *testing.T) {
	old := HostLockPath
	HostLockPath = filepath.Join(t.TempDir(), "backup.lock")
	t.Cleanup(func() { HostLockPath = old })
	ctx := context.Background()
	release, err := HostLock(ctx, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan error, 1)
	go func() {
		r2, err := HostLock(ctx, time.Hour)
		if err == nil {
			r2()
		}
		got <- err
	}()
	select {
	case err := <-got:
		t.Fatalf("a second HostLock returned %v while the first was held", err)
	case <-time.After(300 * time.Millisecond):
	}
	release()
	select {
	case err := <-got:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the second HostLock did not return after the release")
	}
	release, err = HostLock(ctx, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, err := HostLock(ctx, 50*time.Millisecond); errcode.From(err).Code != errcode.BackupsBusy {
		t.Errorf("HostLock while held with a 50 ms wait: %v, want %s", err, errcode.BackupsBusy)
	}
}

func TestRunListShape(t *testing.T) {
	r := newRunRig(t)
	r.apply("create", validPlan("a"))
	r.apply("create", validPlan("b"))
	r.apply("disable", SlugInput{Slug: "b"})
	run := func(slug string, ok bool) RunRecord {
		t.Helper()
		r.clock.Advance(time.Hour)
		r.pipe.backup = summaryOK
		if !ok {
			r.pipe.backup = func(core.Cmd, io.Writer) error { return &platform.StreamExit{Code: 1, Stderr: "Fatal: boom"} }
		}
		rec, err := Run(context.Background(), r.deps, slug)
		if err != nil {
			t.Fatal(err)
		}
		return rec
	}
	first, success, last := run("a", false), run("a", true), run("b", false)

	l := r.runList(RunListInput{Since: first.ID})
	if len(l.Runs) != 2 || l.Runs[0].ID != success.ID || l.Runs[1].ID != last.ID || l.Cursor != last.ID || l.Module != "on" {
		t.Errorf("run.list since the first run: %+v", l)
	}
	if l := r.runList(RunListInput{Since: last.ID}); len(l.Runs) != 0 || l.Cursor != last.ID {
		t.Errorf("run.list since the last run: %+v, want no runs and the same cursor", l)
	}
	if l := r.runList(RunListInput{Plan: "a", State: RunFailed}); len(l.Runs) != 1 || l.Runs[0].ID != first.ID {
		t.Errorf("run.list of a's failures: %+v", l.Runs)
	}
	want := []RunPlanInfo{
		{Slug: "a", Created: "2026-12-06T12:00:00Z", EnabledAt: "2026-12-06T12:00:00Z", Enabled: true, TimeoutSeconds: 21600, LastSuccess: success.Start, NextDue: "2026-12-07T04:00:00Z"},
		{Slug: "b", Created: "2026-12-06T12:00:00Z", EnabledAt: "2026-12-06T12:00:00Z", Enabled: false, TimeoutSeconds: 21600, NextDue: "2026-12-07T04:00:00Z"},
	}
	if !slices.Equal(l.Plans, want) || success.Start != "2026-12-06T14:00:00Z" {
		t.Errorf("plans %+v, want %+v", l.Plans, want)
	}
	raw, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"runs"`, `"cursor"`, `"module"`, `"plans"`, `"lastSuccess"`, `"nextDue"`, `"timeout"`, `"created"`, `"enabledAt"`,
		`"snapshots"`, `"start"`, `"end"`, `"state"`} {
		if !strings.Contains(string(raw), key) {
			t.Errorf("run.list answer lacks %s: %s", key, raw)
		}
	}
	r.setFlag(false)
	if l := r.runList(RunListInput{}); l.Module != "off" || len(l.Runs) != 3 {
		t.Errorf("run.list with the flag off: module %q, %d runs", l.Module, len(l.Runs))
	}
}

// TestRunListOfMixedRuns: what run.list says of each plan follows from the
// plan's own runs: its last success since it was created and the due time
// of its newest record since it runs as it does now, whatever the order of
// their times, with none from a time to come. Where that has none, it is
// worked out.
func TestRunListOfMixedRuns(t *testing.T) {
	r := newRunRig(t)
	// The due time that is worked out, with the plan's hour of delay.
	r.run.answer = func(core.Cmd) (core.CmdResult, error) {
		return core.CmdResult{Stdout: []byte("    Next elapse: Fri 2027-01-01 00:00:00 UTC\n")}, nil
	}
	const worked = "2027-01-01T01:00:00Z"
	rnd := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // G404: test data
	now := r.clock.Now()
	at := func(from, to int) string {
		return now.Add(time.Duration(from+rnd.IntN(to-from)) * time.Hour).Format(timeFormat)
	}
	seconds := func(s string) string {
		v, err := parseStamp(s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	// Written at once: a transaction for each would take seconds on a disk.
	var rows []func(tx *sql.Tx) error
	insert := func(query string, args ...any) {
		rows = append(rows, func(tx *sql.Tx) error { _, err := tx.Exec(query, args...); return err })
	}
	type plan struct {
		info  RunPlanInfo
		since string // since when it runs as it does now
	}
	plans := map[string]*plan{}
	for i := range 40 {
		slug := fmt.Sprintf("p%02d", i)
		created, enabledAt, scheduledAt := at(-60, 0), "", ""
		if rnd.IntN(2) == 0 {
			enabledAt = at(-40, 4)
		}
		if rnd.IntN(2) == 0 {
			scheduledAt = at(-40, 4)
		}
		if i == 0 {
			// Its runs are all of a deleted plan that had its name.
			enabledAt, scheduledAt = "", ""
		}
		enabled := rnd.IntN(4) > 0
		plans[slug] = &plan{info: RunPlanInfo{Slug: slug, Created: seconds(created), EnabledAt: seconds(enabledAt), Enabled: enabled, TimeoutSeconds: 600},
			since: max(created, enabledAt, scheduledAt)}
		insert(`INSERT INTO backups_plans (slug, repo, sources_json, schedule, random_delay, retention_json, timeout_s, enabled, created_at, enabled_at, scheduled_at)
			VALUES (?, 'D1', '{"paths":["/srv"]}', 'daily', '3600', '{"daily":7}', 600, ?, ?, ?, ?)`, slug, enabled, created, enabledAt, scheduledAt)
	}
	big := `[{"kind":"files","source":"` + strings.Repeat("/srv/x, ", 1500) + `","state":"succeeded"}]`
	last := ""
	newest := map[string]string{}
	for range 1200 {
		slug := fmt.Sprintf("p%02d", rnd.IntN(38)) // p38 and p39 never ran
		started, due := at(-70, 5), at(-20, 60)
		if slug == "p00" {
			started = at(-90, -61)
		}
		if rnd.IntN(8) == 0 {
			due = ""
		}
		state := []string{RunSucceeded, RunPartial, RunFailed, RunSkipped}[rnd.IntN(4)]
		id, err := nextRunID(now, last)
		if err != nil {
			t.Fatal(err)
		}
		last = id
		insert(`INSERT INTO backups_runs (id, plan, started_at, ended_at, state, snapshots_json, next_due) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			id, slug, started, started, state, []string{"[]", big}[rnd.IntN(2)], seconds(due))
		p := plans[slug]
		if started > now.Format(timeFormat) {
			continue
		}
		if start := seconds(started); state == RunSucceeded && start >= p.info.Created {
			p.info.LastSuccess = max(p.info.LastSuccess, start)
		}
		if started >= p.since {
			newest[slug], p.info.NextDue = id, seconds(due)
		}
	}
	if err := r.db.Write(context.Background(), func(tx *sql.Tx) error {
		for _, row := range rows {
			if err := row(tx); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var want []RunPlanInfo
	for _, slug := range slices.Sorted(maps.Keys(plans)) {
		p := plans[slug].info
		if p.Enabled && p.NextDue == "" {
			p.NextDue = worked
		}
		want = append(want, p)
	}
	if len(newest) < 20 || len(newest) == len(plans) || newest["p00"] != "" {
		t.Fatalf("%d of %d plans have a record that counts, so this test checks too little", len(newest), len(plans))
	}
	got := r.runList(RunListInput{Since: last}).Plans
	for i := range want {
		if i >= len(got) || got[i] != want[i] {
			t.Errorf("plan %+v\nwant %+v", got[min(i, len(got)-1)], want[i])
		}
	}
}

func TestRunKeepsLast200(t *testing.T) {
	r := newRunRig(t)
	r.apply("create", validPlan("a"))
	var first string
	for i := range 201 {
		rec, err := Run(context.Background(), r.deps, "a")
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = rec.ID
		}
	}
	ids := r.runs("a")
	if len(ids) != 200 || slices.Contains(ids, first) {
		t.Errorf("%d runs kept, the first kept %v; want 200 without the first", len(ids), slices.Contains(ids, first))
	}
}

func TestRunPrunesOldTools(t *testing.T) {
	r := newRunRig(t)
	r.apply("create", validPlan("a"))
	if _, err := Run(context.Background(), r.deps, "a"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"restic " + resticVersion() + " held=yes"}; !slices.Equal(r.tools.prunes, want) {
		t.Errorf("prunes %q, want %q", r.tools.prunes, want)
	}
}

func TestRunRefusesBoundVolume(t *testing.T) {
	r := newRunRig(t)
	rigVolumes["keys"] = true
	t.Cleanup(func() { delete(rigVolumes, "keys") })
	in := validPlan("a")
	in.Sources.Volumes = []VolumeSource{{Name: "keys"}}
	r.apply("create", in)
	rec, err := Run(context.Background(), r.deps, "a")
	if err != nil {
		t.Fatal(err)
	}
	if got := operands(r.pipe.ran("backup")[0].Args); !slices.Equal(got, []string{"/srv"}) {
		t.Errorf("backup targets %q, want /srv alone", got)
	}
	if rec.State != RunPartial || rec.Snapshots[0].Source != "volume keys" || rec.Snapshots[0].ErrorCode != string(errcode.BackupsSourceRefused) {
		t.Errorf("record %+v, want volume keys refused", rec)
	}
}

// TestRunIDsFollowWrites: a run recorded after another, whatever the
// clocks of their processes, sorts after it, so a reader holding the
// earlier one's id as its cursor still reads it.
func TestRunIDsFollowWrites(t *testing.T) {
	r := newRunRig(t)
	r.apply("create", validPlan("a"))
	ahead, err := nextRunID(agentT0.Add(24*time.Hour), "")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.db.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO backups_runs (id, plan, started_at, ended_at, state) VALUES (?, 'a', ?, ?, 'succeeded')`,
			ahead, agentT0.Format(timeFormat), agentT0.Format(timeFormat))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	rec, err := Run(context.Background(), r.deps, "a")
	if err != nil {
		t.Fatal(err)
	}
	if rec.ID <= ahead {
		t.Errorf("run id %s does not sort after %s, recorded before it", rec.ID, ahead)
	}
	if l := r.runList(RunListInput{Since: ahead}); len(l.Runs) != 1 || l.Runs[0].ID != rec.ID {
		t.Errorf("run.list since %s: %+v, want the later run", ahead, l.Runs)
	}
	const last, next = "01ZZZZZZZZZZZZZZZZZZZZZZZZ", "02000000000000000000000000"
	if id, err := nextRunID(agentT0, last); err != nil || id != next {
		t.Errorf("nextRunID after %s, later than the clock, = %s, %v; want %s", last, id, err, next)
	}
}

// TestRunRechecksAfterLock: the module turned off or the plan deleted
// during the wait for the lock runs nothing and records nothing.
func TestRunRechecksAfterLock(t *testing.T) {
	for _, c := range []struct {
		name string
		code errcode.Code
	}{{"module off", errcode.ModuleUnavailable}, {"plan deleted", errcode.NotFound}} {
		t.Run(c.name, func(t *testing.T) {
			r := newRunRig(t)
			r.apply("create", validPlan("a"))
			released := false
			r.deps.Lock = func(context.Context, time.Duration) (func(), error) {
				if c.code == errcode.ModuleUnavailable {
					r.setFlag(false)
				} else {
					r.apply("delete", SlugInput{Slug: "a"})
				}
				return func() { released = true }, nil
			}
			_, err := Run(context.Background(), r.deps, "a")
			if errcode.From(err).Code != c.code {
				t.Errorf("Run: %v, want %s", err, c.code)
			}
			if len(r.pipe.calls) != 0 || len(r.runs("a")) != 0 || !released {
				t.Errorf("ran %+v, recorded %q, released %v; want nothing run or recorded and the lock released", r.pipe.calls, r.runs("a"), released)
			}
		})
	}
}

// moveRepo puts the rig's repository D1 at destination target.
func (r *runRig) moveRepo(target controller.Target) {
	r.t.Helper()
	raw, err := json.Marshal(target)
	if err != nil {
		r.t.Fatal(err)
	}
	r.exec(`UPDATE backups_repos SET target_json = ?, location = ? WHERE destination_id = 'D1'`, string(raw), target.Location("web-1"))
}

// TestRunSFTPKey: the SFTP key and known_hosts of every restic call of a run
// go to the runtime directory of the run's own unit, no argument and no
// other file holds a secret, and a run outside its unit calls no restic
// rather than write them elsewhere.
func TestRunSFTPKey(t *testing.T) {
	r := newRunRig(t)
	withSSH(t, true)
	r.moveRepo(hiddenSFTP)
	stop := r.useStopDocker()
	d := r.useDumps("pg1", databases.EnginePostgres)
	d.names["darkpanel-db-pg1"] = []string{"shop"}
	in := stopPlan("a", "/srv")
	in.Sources.Instances = []string{"pg1"}
	r.apply("create", in)
	elsewhere, unitDir := withRuntimeBase(t), t.TempDir()
	holds := func(cmd core.Cmd) {
		o, _ := optionValue(cmd.Args, "-o")
		_, rest, _ := strings.Cut(o, " -i ")
		key, _, _ := strings.Cut(rest, " ")
		if b, err := os.ReadFile(key); err != nil || string(b) != repoSecret { //nolint:gosec // G304: a path under the test's temporary directory
			t.Errorf("restic %s reads the key from %q, which holds %q, %v", cmd.Args[0], key, b, err)
		}
		for _, dir := range []string{r.unitDir, r.stateDir, elsewhere} {
			for _, e := range files(t, dir) {
				if strings.Contains(e, repoPassword) || strings.Contains(e, repoSecret) {
					t.Errorf("during restic %s a file under %s holds a secret: %s", cmd.Args[0], dir, e)
				}
			}
		}
	}
	r.pipe.run = func(cmd core.Cmd) (core.CmdResult, error) {
		holds(cmd)
		return core.CmdResult{}, nil
	}
	r.pipe.list = func(cmd core.Cmd) (string, error) { holds(cmd); return "[]", nil }
	store := r.pipe.backup
	r.pipe.backup = func(cmd core.Cmd, stdout io.Writer) error { holds(cmd); return store(cmd, stdout) }
	restic := func() []core.Cmd {
		return slices.DeleteFunc(slices.Clone(r.pipe.calls), func(c core.Cmd) bool { return c.Path != platform.ResticPath() })
	}

	t.Setenv("RUNTIME_DIRECTORY", "")
	rec := r.mustRun("a")
	if rec.State != RunFailed || !strings.Contains(rec.Cause, serviceName("a")) || len(rec.Snapshots) != 0 {
		t.Errorf("a run outside its unit: %+v, want failed with the unit it runs in", rec)
	}
	if calls, events := restic(), stop.take(); len(calls) != 0 || len(events) != 0 || len(d.execs) != 0 {
		t.Errorf("a run outside its unit made %d restic calls, %q in Docker and %d execs; want none", len(calls), events, len(d.execs))
	}

	t.Setenv("RUNTIME_DIRECTORY", unitDir)
	if rec := r.mustRun("a"); rec.State != RunSucceeded || len(rec.Snapshots) != 4 {
		t.Fatalf("record %+v, want the files, the volume, shop and the globals stored", rec)
	}
	calls := restic()
	for _, sub := range []string{"list", "backup", "forget", "prune", "snapshots", "check", "stats"} {
		if len(r.pipe.ran(sub)) == 0 {
			t.Errorf("the run made no restic %s, so this test checks none", sub)
		}
	}
	for _, c := range calls {
		o, _ := optionValue(c.Args, "-o")
		if !strings.Contains(o, " -i "+unitDir+"/backups-sftp-") || !strings.Contains(o, "UserKnownHostsFile="+unitDir+"/backups-sftp-") {
			t.Errorf("restic %s reads its SFTP files from %q, want them under %s", c.Args[0], o, unitDir)
		}
		if args := strings.Join(c.Args, " "); strings.Contains(args, repoPassword) || strings.Contains(args, repoSecret) {
			t.Errorf("restic %s has a secret among its arguments", c.Args[0])
		}
	}
	for _, dir := range []string{unitDir, elsewhere} {
		if entries, _ := os.ReadDir(dir); len(entries) != 0 {
			t.Errorf("%d entries remain under %s after the run", len(entries), dir)
		}
	}
}

// files are the contents of the files under dir.
func files(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	if err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		b, err := os.ReadFile(p) //nolint:gosec // G304, G122: the test's temporary directory
		out = append(out, string(b))
		return err
	}); err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Error(err)
	}
	return out
}

// lost is what restic says of a repository of hiddenS3 it cannot reach,
// with everything that tells where that is.
var lost = gone(`Stat: Get "https://nas.example.com:9000/shop-backups/?location=": dial tcp 203.0.113.7:9000: connect: connection refused, for fleet/a/web-1`,
	hiddenS3.Location("web-1"), true)

// hides fails when text tells where hiddenS3 is, or does not give restic's
// reason.
func hides(t *testing.T, what, text string) {
	t.Helper()
	for _, part := range []string{"nas.example.com", "9000", "shop-backups", "fleet/a", "203.0.113.7"} {
		if strings.Contains(text, part) {
			t.Errorf("%s tells %q: %s", what, part, text)
		}
	}
	if !strings.Contains(text, "connection refused") {
		t.Errorf("%s does not give the reason: %s", what, text)
	}
}

// A viewer reads the run records, the changes and, through the services
// module, the journal of a plan's unit. None tells where the repository is,
// whichever of a run's restic calls fails.
func TestRunTellsNoLocation(t *testing.T) {
	for _, sub := range []string{"backup", "snapshots", "list", "forget", "prune", "check", "stats"} {
		t.Run(sub, func(t *testing.T) {
			var log bytes.Buffer
			old := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
			t.Cleanup(func() { slog.SetDefault(old) })
			r := newRunRig(t)
			r.useStopDocker()
			d := r.useDumps("pg1", databases.EnginePostgres)
			d.names["darkpanel-db-pg1"] = []string{"shop"}
			r.moveRepo(hiddenS3)
			in := stopPlan("a", "/srv")
			in.Sources.Instances = []string{"pg1"}
			r.apply("create", in)
			r.begin("D1", "a", "pg1", "cut", r.clock.Now())
			fails := &platform.StreamExit{Code: 10, Stderr: lost}
			r.pipe.run = func(cmd core.Cmd) (core.CmdResult, error) {
				if cmd.Args[0] == sub {
					return core.CmdResult{ExitCode: 10, Stderr: []byte(lost)}, nil
				}
				return core.CmdResult{}, nil
			}
			switch sub {
			case "backup":
				r.pipe.backup = func(core.Cmd, io.Writer) error { return fails }
			case "snapshots":
				r.pipe.list = func(core.Cmd) (string, error) { return "", fails }
			}
			rec := r.mustRun("a")
			raw, err := r.engine.Read(context.Background(), viewer, core.ActionRef{Name: ID + ".run.list", Version: 1}, json.RawMessage(`{}`))
			if err != nil {
				t.Fatal(err)
			}
			hides(t, "what a viewer reads", string(raw)+log.String())
			if want := map[string]bool{"list": true, "stats": true}[sub]; (rec.Cause == "") != want {
				t.Errorf("the record %+v has a cause %v, want %v: a failure to measure or to look at locks is only logged", rec, rec.Cause != "", !want)
			}
			if sub == "backup" && (len(rec.Snapshots) != 4 || slices.ContainsFunc(rec.Snapshots, func(s SnapshotRun) bool { return s.Cause == "" })) {
				t.Errorf("snapshots %+v, want the files, the volume, shop and the globals each with a cause", rec.Snapshots)
			}
		})
	}
}

func TestRestoreTellsNoLocation(t *testing.T) {
	fails := &platform.StreamExit{Code: 10, Stderr: lost}
	files := RestoreInplaceInput{Repo: "D1", Snapshot: snapID(0), Kind: "files", Paths: []string{"/srv/a"}}
	database := RestoreInplaceInput{Repo: "D1", Snapshot: snapID(0), Kind: "database"}
	globals := RestoreInplaceInput{Repo: "D1", Snapshot: snapID(0), Kind: "globals"}
	for _, c := range []struct {
		sub string
		in  RestoreInplaceInput
	}{{"snapshots", files}, {"ls", files}, {"backup", files}, {"restore", files}, {"backup", database}, {"dump", database}, {"dump", globals}} {
		t.Run(c.in.Kind+" "+c.sub, func(t *testing.T) {
			r := newDBRig(t)
			r.moveRepo(hiddenS3)
			switch c.in.Kind {
			case "files":
				r.fake.listing, r.on["/srv/a"] = inplaceListing, "dir"
			case "database":
				r.dumpSnapshot("pg1", "shop", "/pg1/shop.pgdump", true)
			default:
				r.dumpSnapshot("pg1", "", "/pg1/globals.sql", true)
			}
			id, release := r.waiting(c.in)
			r.fake.mu.Lock()
			r.fake.fails = map[string]error{c.sub: fails}
			r.fake.mu.Unlock()
			release()
			done := r.until(id, ended)
			if done.State != core.StateFailed || done.Error == nil {
				t.Fatalf("change %s, want failed", done.State)
			}
			hides(t, "the change's error", done.Error.Message)
		})
	}
	for _, sub := range []string{"stats", "restore"} {
		t.Run("copy "+sub, func(t *testing.T) {
			r := newRestoreRig(t, time.Hour)
			r.moveRepo(hiddenS3)
			r.fake.fails = map[string]error{sub: fails}
			cv, err := r.act("copy", RestoreCopyInput{Repo: "D1", Snapshot: snapID(0)})
			if cv.State != core.StateFailed || err == nil {
				t.Fatalf("change %s, %v; want failed", cv.State, err)
			}
			hides(t, "the change's error", err.Error())
		})
	}
}

// The errors of attach, of the check behind an adoption and of a push of
// credentials name the destination, not the place.
func TestRepositoryErrorsTellNoLocation(t *testing.T) {
	in := attachInput(true)
	errs := map[string]error{}
	for name, cat := range map[string]core.CmdResult{"none there": noRepo, "a wrong password": wrongPwd} {
		r := newAgentRig(t)
		r.run.answer = answers(map[string]core.CmdResult{"cat config": cat})
		_, errs["attach: "+name] = r.apply("attach", in)
		raw, err := json.Marshal(CheckInput{Destination: "D1", Target: in.Target, Location: in.Location, Password: "x", Secrets: "y"}) //nolint:gosec // G117: a test input
		if err != nil {
			t.Fatal(err)
		}
		_, errs["check: "+name] = r.engine.ReadInternal(context.Background(), agentAdmin, core.ActionRef{Name: ID + ".repo.check", Version: 1}, raw)
	}
	r := newAgentRig(t)
	_, errs["attach: one there"] = r.apply("attach", attachInput(false))
	moved := in.Target
	moved.Bucket = "other"
	_, errs["credentials"] = credentialsFor(core.Env{}, repoRow{Location: in.Location, Target: in.Target}, CredentialsInput{Target: moved, CredentialsVersion: 2, Secret: "y"})
	for what, err := range errs {
		if e := errcode.From(err); err == nil || e.Detail == "" || strings.Contains(e.Detail, "minio") || strings.Contains(e.Detail, "s3:") {
			t.Errorf("%s: %v, want an error that does not tell the location", what, err)
		}
	}
}
