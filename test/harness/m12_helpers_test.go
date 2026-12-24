//go:build harness

package harness

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/modules/backups"
	"github.com/darkraise/darkpanel/internal/modules/backups/controller"
	"github.com/darkraise/darkpanel/internal/modules/databases"
	"github.com/darkraise/darkpanel/internal/paths"
	"github.com/darkraise/darkpanel/internal/update"
)

const (
	m12Dir = "/srv/m12"
	// m12PGOld is the patch release the PostgreSQL instance is created from:
	// tagged postgres:17 on the host, it leaves an update something to pull.
	// It is also the image of the client containers, for its psql.
	m12PGOld   = "postgres:17.5"
	m12PGTag   = "postgres:17"
	m12MySQL84 = "mysql:8.4"
	m12MySQL97 = "mysql:9.7"

	m12MinIO     = "m12-minio"
	m12MinIOAddr = "127.0.0.1:9443"
	m12MinIOData = "/var/lib/m12-minio"
	m12Bucket    = "m12-backups"

	m12BackupLock = "/run/darkpanel-backup.lock"
	// m12StepUpFresh stays under the 15 minutes a step-up lasts, less the
	// longest action that follows one.
	m12StepUpFresh = 8 * time.Minute
	m12Never       = "*-01-01 00:00:00"
)

// m12Run is what the steps of TestM12 and TestM12Databases share. The m11Run
// gives its state and waitUsable.
type m12Run struct {
	m11Run
	steppedUp            time.Time
	accessKey, secretKey string
	// s3 and sftp are the destinations that hold a repository of the agent's
	// host, with their recovery kits.
	s3, sftp       string
	s3Kit, sftpKit controller.Kit
	// pg are the sign-ins of the instance m12PG.
	pg *m12Users
}

// m12Step is one subtest; later ones need a gate.
type m12Step struct {
	name string
	gate bool
	run  func(t *testing.T)
}

func m12Steps(t *testing.T, steps []m12Step) {
	for _, s := range steps {
		if !t.Run(s.name, s.run) && s.gate {
			return
		}
	}
}

// stepUp elevates the session unless it still is.
func (r *m12Run) stepUp(t *testing.T) {
	t.Helper()
	if time.Since(r.steppedUp) > m12StepUpFresh {
		m11StepUp(r.ctx, t, r.f, r.f.api)
		r.steppedUp = time.Now()
	}
}

// apply runs version 1 of action on the agent's host to its end and decodes
// the recorded output, whose secrets are redacted, into out unless out is nil.
func (r *m12Run) apply(t *testing.T, action string, input, out any) Change {
	t.Helper()
	return r.applyOn(t, r.f.agentID, action, input, out)
}

// applyOn is apply on host, or on the controller when host is empty.
func (r *m12Run) applyOn(t *testing.T, host, action string, input, out any) Change {
	t.Helper()
	ch := m4ApplyAsync(r.ctx, t, r.f.api, host, action, input)
	if out != nil {
		if err := json.Unmarshal(ch.Output, out); err != nil {
			t.Fatalf("output of %s: %v", action, err)
		}
	}
	return ch
}

// take takes the full output of the completed change id, which the API gives
// once. Nothing it decodes may be printed.
func (r *m12Run) take(t *testing.T, id string, out any) {
	t.Helper()
	var v struct {
		Value json.RawMessage `json:"value"`
	}
	path := "/api/v1/changes/" + url.PathEscape(id) + "/output"
	if err := r.f.api.do(r.ctx, http.MethodPost, path, nil, &v); err != nil {
		t.Fatalf("take the output of change %s: %v", id, err)
	}
	if err := json.Unmarshal(v.Value, out); err != nil {
		t.Fatalf("the output of change %s does not decode", id)
	}
	if err := r.f.api.do(r.ctx, http.MethodPost, path, nil, nil); err == nil {
		t.Errorf("the output of change %s was given a second time", id)
	}
}

// start applies version 1 of the long-running action on the agent's host and
// returns the change's id without waiting for its end.
func (r *m12Run) start(t *testing.T, action string, input any) string {
	t.Helper()
	p, err := m4Plan(r.ctx, r.f.api, r.f.agentID, action, input)
	if err != nil {
		t.Fatal(err)
	}
	path, err := actionPath(r.f.agentID, action+"/v1", "apply")
	if err != nil {
		t.Fatal(err)
	}
	body := map[string]any{"planId": p.PlanID}
	if p.Confirmation != "" {
		body["confirmation"] = p.Confirmation
	}
	var ch Change
	if err := r.f.api.do(r.ctx, http.MethodPost, path, body, &ch); err != nil {
		t.Fatalf("apply %s: %v", action, err)
	}
	if m4xTerminal(ch.State) {
		t.Fatalf("change %s of %s is already %s", ch.ID, action, ch.State)
	}
	return ch.ID
}

// completed waits until change id settles and requires it completed.
func (r *m12Run) completed(t *testing.T, id string, out any) {
	t.Helper()
	ch, err := m4Settle(r.ctx, r.f.api, id)
	if err != nil {
		t.Fatal(err)
	}
	if ch.State != core.StateCompleted {
		t.Fatalf("change %s ended %s, want %s: %s", id, ch.State, core.StateCompleted, m3JSON(ch.Error))
	}
	if err := json.Unmarshal(ch.Output, out); err != nil {
		t.Fatalf("output of change %s: %v", id, err)
	}
}

func (r *m12Run) read(t *testing.T, action string, input, out any) {
	t.Helper()
	if err := r.f.api.Read(r.ctx, r.f.agentID, action+"/v1", input, out); err != nil {
		t.Fatal(err)
	}
}

// root runs the shell script cmd as root on the agent's VM. A failure prints
// cmd and its output, so neither may hold a secret.
func (r *m12Run) root(t *testing.T, cmd string) string {
	t.Helper()
	return strings.TrimSpace(m3Run(r.ctx, t, r.f.agent, "sudo bash -c "+m3Quote(cmd)))
}

// rootInput is root for a script that needs a secret: the script comes on
// standard input, and a failure prints only its standard error.
func (r *m12Run) rootInput(t *testing.T, what, script string) string {
	t.Helper()
	out, err := r.f.agent.RunInput(r.ctx, "sudo bash -s", strings.NewReader(script))
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return strings.TrimSpace(out)
}

// put writes content to path on the agent's VM, owned by root with mode.
func (r *m12Run) put(t *testing.T, path, mode string, content []byte) {
	t.Helper()
	cmd := "sudo sh -c " + m3Quote("umask 077 && cat > "+path+" && chmod "+mode+" "+path)
	if _, err := r.f.agent.RunInput(r.ctx, cmd, bytes.NewReader(content)); err != nil {
		t.Fatal(err)
	}
}

// retry runs cmd as root until it succeeds: registries and package mirrors
// fail now and then on shared runners.
func (r *m12Run) retry(t *testing.T, cmd string) {
	t.Helper()
	if err := eventually(r.ctx, 5*time.Minute, func(ctx context.Context) error {
		_, err := r.f.agent.Run(ctx, "sudo bash -c "+m3Quote(cmd))
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// eventually requires check to pass within timeout.
func (r *m12Run) eventually(t *testing.T, timeout time.Duration, check func(ctx context.Context) error) {
	t.Helper()
	if err := eventually(r.ctx, timeout, check); err != nil {
		t.Fatal(err)
	}
}

// agentUp waits until the agent answers a read of its own.
func (r *m12Run) agentUp(t *testing.T) {
	t.Helper()
	r.eventually(t, 3*time.Minute, func(ctx context.Context) error {
		return r.f.api.Read(ctx, r.f.agentID, "backups.plan.list/v1", struct{}{}, nil)
	})
}

// restartAgent restarts the agent while unit runs, and requires that the same
// run of unit outlives it.
func (r *m12Run) restartAgent(t *testing.T, unit string) {
	t.Helper()
	r.outlives(t, unit, "the agent's restart", func() {
		r.root(t, "systemctl restart "+update.AgentUnit)
		r.agentUp(t)
	})
}

// outlives requires that the run of unit under way before during, which what
// names, is still under way after it.
func (r *m12Run) outlives(t *testing.T, unit, what string, during func()) {
	t.Helper()
	const show = "systemctl show -p InvocationID --value "
	before := r.root(t, show+unit)
	during()
	if after := r.root(t, show+unit); before == "" || after != before {
		t.Errorf("%s runs as invocation %q after %s, want %q", unit, after, what, before)
	}
	if err := r.inUnit(r.ctx, unit, "/"); err != nil {
		t.Errorf("%s ended %s: %v", what, unit, err)
	}
}

// release is the version the controller's host runs, and so the one an agent
// is installed at: the update step moves both hosts to a later one.
func (r *m12Run) release(t *testing.T) string {
	t.Helper()
	hosts, err := r.f.api.Hosts(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	h, _ := findHost(hosts, r.f.localID)
	if h.AgentVersion == nil {
		t.Fatal("the controller's host reports no version")
	}
	return *h.AgentVersion
}

// inUnit reports an error unless a process of unit runs a program whose path
// holds exe.
func (r *m12Run) inUnit(ctx context.Context, unit, exe string) error {
	out, err := r.f.agent.Run(ctx, "sudo bash -c "+m3Quote(
		`cg=$(systemctl show -p ControlGroup --value `+unit+`); [ -n "$cg" ] || exit 0
for p in $(cat "/sys/fs/cgroup$cg/cgroup.procs" 2>/dev/null); do readlink "/proc/$p/exe"; done; true`))
	if err != nil {
		return err
	}
	if !strings.Contains(out, exe) {
		return fmt.Errorf("harness: %s runs %q, want a program with %s in its path", unit, out, exe)
	}
	return nil
}

// acrossRestart starts action, restarts the agent while the action's task unit
// runs, and requires the change completed. The unit is frozen from its start,
// so it cannot end before the agent is back. No other task may run meanwhile.
func (r *m12Run) acrossRestart(t *testing.T, action string, input, out any) (changeID string) {
	t.Helper()
	const cgroups = "/sys/fs/cgroup/system.slice/"
	// A task that is frozen in the middle of a write holds the database's
	// lock, and no agent starts beside it: that one goes on for a moment.
	r.put(t, "/run/m12-freeze.sh", "0600", []byte(`until u=$(compgen -G '`+cgroups+`darkpanel-task-*.service/cgroup.procs') &&
	for p in $(cat "$u"); do readlink "/proc/$p/exe"; done | grep -q /darkpanel; do sleep 0.02; done
until echo 1 > "${u%procs}freeze" && sqlite3 `+paths.Production().AgentDB()+` 'BEGIN IMMEDIATE; ROLLBACK;'; do
	echo 0 > "${u%procs}freeze"
	sleep 0.02
done
`))
	r.root(t, "systemd-run --quiet --collect --unit=m12-freeze bash /run/m12-freeze.sh")
	t.Cleanup(func() { _, _ = r.f.agent.Run(r.ctx, "sudo systemctl stop m12-freeze.service") })
	id := r.start(t, action, input)
	unit := m12TaskUnit(id)
	file := cgroups + unit + "/cgroup.freeze"
	thaw := "[ ! -e " + file + " ] || echo 0 > " + file
	t.Cleanup(func() { _, _ = r.f.agent.Run(r.ctx, "sudo bash -c "+m3Quote(thaw)) })
	r.eventually(t, time.Minute, func(ctx context.Context) error {
		got, err := r.f.agent.Run(ctx, "! systemctl -q is-active m12-freeze.service && sudo cat "+file)
		if err == nil && strings.TrimSpace(got) != "1" {
			err = fmt.Errorf("harness: %s is not frozen", unit)
		}
		return err
	})
	r.restartAgent(t, unit)
	r.root(t, thaw)
	r.completed(t, id, out)
	return id
}

func m12TaskUnit(changeID string) string {
	return lifecycle.TaskUnitName(changeID, core.TaskOpApply, 1)
}

func m12BackupUnit(plan string) string { return "darkpanel-backup-" + plan + ".service" }

// pauseS3 freezes the S3 server: restic waits for it and tries again, so a
// run or restore stays where it is until resumeS3.
func (r *m12Run) pauseS3(t *testing.T) {
	t.Helper()
	r.root(t, "docker pause "+m12MinIO)
	t.Cleanup(r.resumeS3)
}

// resumeS3 does nothing when the server is not paused.
func (r *m12Run) resumeS3() {
	_, _ = r.f.agent.Run(r.ctx, "sudo docker unpause "+m12MinIO)
}

func (r *m12Run) waitS3(t *testing.T) {
	t.Helper()
	r.eventually(t, 2*time.Minute, func(ctx context.Context) error {
		_, err := r.f.agent.Run(ctx, "curl -fsS --max-time 10 https://"+m12MinIOAddr+"/minio/health/live")
		return err
	})
}

// container is a field of docker inspect's answer for name, as format reads it.
func (r *m12Run) container(ctx context.Context, name, format string) (string, error) {
	out, err := r.f.agent.Run(ctx, "sudo docker inspect -f "+m3Quote(format)+" "+name)
	return strings.TrimSpace(out), err
}

func (r *m12Run) waitRunning(t *testing.T, name string, want bool, timeout time.Duration) {
	t.Helper()
	r.eventually(t, timeout, func(ctx context.Context) error {
		got, err := r.container(ctx, name, "{{.State.Running}}")
		if err == nil && got != fmt.Sprint(want) {
			err = fmt.Errorf("harness: container %s runs: %s, want %t", name, got, want)
		}
		return err
	})
}

// manifest lists every entry below dir with its type, mode, owner, link
// target and, for a file, its SHA-256.
func (r *m12Run) manifest(t *testing.T, dir string) string {
	t.Helper()
	return r.root(t, "set -o pipefail; cd "+dir+` && find . -mindepth 1 -printf '%P|%y|%m|%U:%G|%l\n' | LC_ALL=C sort && `+
		"find . -type f -print0 | LC_ALL=C sort -z | xargs -0 -r sha256sum")
}

func m12VolumeDir(name string) string { return "/var/lib/docker/volumes/" + name + "/_data" }

// upstream runs script as root with the restic that upstreamRestic downloads and
// the S3 repository of the agent's host, opened with its recovery kit.
func (r *m12Run) upstream(ctx context.Context, script string) (string, error) {
	env := "set -eu\nexport PATH=/root:$PATH RESTIC_REPOSITORY=" + m3Quote(r.s3Kit.Location) + " RESTIC_PASSWORD=" + m3Quote(r.s3Kit.Password) +
		" AWS_ACCESS_KEY_ID=" + m3Quote(r.accessKey) + " AWS_SECRET_ACCESS_KEY=" + m3Quote(r.secretKey) + "\n"
	out, err := r.f.agent.RunInput(ctx, "sudo bash -s", strings.NewReader(env+script))
	return strings.TrimSpace(out), err
}

// snapshots are the snapshots the agent's S3 repository offers, newest first.
func (r *m12Run) snapshots(t *testing.T) []backups.Snapshot {
	t.Helper()
	var l backups.SnapshotList
	r.read(t, "backups.snapshot.list", backups.SnapshotListInput{Repo: r.s3}, &l)
	return l.Snapshots
}

// runs are plan's recorded runs, oldest first.
func (r *m12Run) runs(ctx context.Context, plan string) ([]backups.RunRecord, error) {
	var l backups.RunList
	err := r.f.api.Read(ctx, r.f.agentID, "backups.run.list/v1", backups.RunListInput{Plan: plan}, &l)
	return l.Runs, err
}

func (r *m12Run) countRuns(t *testing.T, plan string) int {
	t.Helper()
	l, err := r.runs(r.ctx, plan)
	if err != nil {
		t.Fatal(err)
	}
	return len(l)
}

// waitRun waits until plan has more than n recorded runs and returns the
// newest.
func (r *m12Run) waitRun(t *testing.T, plan string, n int, timeout time.Duration) backups.RunRecord {
	t.Helper()
	var rec backups.RunRecord
	r.eventually(t, timeout, func(ctx context.Context) error {
		l, err := r.runs(ctx, plan)
		if err != nil {
			return err
		}
		if len(l) <= n {
			return fmt.Errorf("harness: plan %s has %d recorded runs, want more than %d", plan, len(l), n)
		}
		rec = l[len(l)-1]
		return nil
	})
	return rec
}

// waitIdle waits until no run of plan is under way.
func (r *m12Run) waitIdle(t *testing.T, plan string, timeout time.Duration) {
	t.Helper()
	r.eventually(t, timeout, func(ctx context.Context) error {
		if st := unitState(ctx, r.f.agent, m12BackupUnit(plan)); st != "inactive" && st != "failed" {
			return fmt.Errorf("harness: %s is %s", m12BackupUnit(plan), st)
		}
		return nil
	})
}

// runNow runs plan to its end and requires that everything in it succeeded. A
// run is on record a moment before its unit has ended, and until then the next
// one is refused.
func (r *m12Run) runNow(t *testing.T, plan string, timeout time.Duration) backups.RunRecord {
	t.Helper()
	n := r.countRuns(t, plan)
	r.apply(t, "backups.plan.run", backups.SlugInput{Slug: plan}, nil)
	rec := m12Succeeded(t, r.waitRun(t, plan, n, timeout))
	r.waitIdle(t, plan, time.Minute)
	return rec
}

func m12Succeeded(t *testing.T, rec backups.RunRecord) backups.RunRecord {
	t.Helper()
	if rec.State != backups.RunSucceeded {
		t.Fatalf("the run of plan %s ended %s, want %s: %s", rec.Plan, rec.State, backups.RunSucceeded, m3JSON(rec))
	}
	return rec
}

// m12Snapshot is the id of rec's one snapshot of kind.
func m12Snapshot(t *testing.T, rec backups.RunRecord, kind string) string {
	t.Helper()
	id, n := "", 0
	for _, s := range rec.Snapshots {
		if s.Kind == kind {
			id, n = s.ID, n+1
		}
	}
	if n != 1 || id == "" {
		t.Fatalf("the run of plan %s took %d snapshots of kind %s: %s", rec.Plan, n, kind, m3JSON(rec.Snapshots))
	}
	return id
}

// m12xNextDue accepts a run whose next due time is later than its start.
func m12xNextDue(rec backups.RunRecord) error {
	start, err := time.Parse(time.RFC3339, rec.Start)
	if err != nil {
		return fmt.Errorf("harness: run %s starts at %q: %w", rec.ID, rec.Start, err)
	}
	due, err := time.Parse(time.RFC3339, rec.NextDue)
	if err != nil {
		return fmt.Errorf("harness: run %s of %s is next due at %q: %w", rec.ID, rec.Plan, rec.NextDue, err)
	}
	if !due.After(start) {
		return fmt.Errorf("harness: run %s of %s started %s and is next due %s, want later", rec.ID, rec.Plan, rec.Start, rec.NextDue)
	}
	return nil
}

// m12xRefused are the paths of listing, one a line, at or below a root no
// backup may read.
func m12xRefused(listing string) []string {
	roots := append(slices.Clone(backups.RefusedRoots), backups.CacheDir, backups.RestoresDir)
	var out []string
	for path := range strings.Lines(listing) {
		path = strings.TrimSpace(path)
		if slices.ContainsFunc(roots, func(root string) bool { return path == root || strings.HasPrefix(path, root+"/") }) {
			out = append(out, path)
		}
	}
	return out
}

// m12Certs makes a CA and a certificate it signed for addr, both valid from
// from until until, in PEM.
func m12Certs(from, until time.Time, addr net.IP) (ca, cert, key []byte, err error) {
	template := func(serial int64, name string) *x509.Certificate {
		return &x509.Certificate{SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: name},
			NotBefore: from, NotAfter: until, BasicConstraintsValid: true}
	}
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, nil, err
	}
	root := template(1, "m12 lab CA")
	root.IsCA, root.KeyUsage = true, x509.KeyUsageCertSign
	caDER, err := x509.CreateCertificate(rand.Reader, root, root, caKey.Public(), caKey)
	if err != nil {
		return nil, nil, nil, err
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, nil, err
	}
	leaf := template(2, "m12 minio")
	leaf.IPAddresses, leaf.KeyUsage = []net.IP{addr}, x509.KeyUsageDigitalSignature
	leaf.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, root, leafKey.Public(), caKey)
	if err != nil {
		return nil, nil, nil, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(leafKey)
	if err != nil {
		return nil, nil, nil, err
	}
	block := func(kind string, der []byte) []byte { return pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}) }
	return block("CERTIFICATE", caDER), block("CERTIFICATE", leafDER), block("PRIVATE KEY", keyDER), nil
}

// m12DB is a managed database instance as the scenarios reach it.
type m12DB struct {
	name, engine, major string
	// client is the image whose psql or mysql connects to it.
	client string
	// port is the loopback port, 0 when it has none.
	port int
}

func (d m12DB) container() string { return "darkpanel-db-" + d.name }

func (d m12DB) enginePort() int {
	if d.engine == databases.EngineMySQL {
		return 3306
	}
	return 5432
}

// The clients read the password from the first line of standard input and the
// statements from the rest, so neither a command line nor an error holds it.
const (
	m12PSQL = `IFS= read -r PGPASSWORD; export PGPASSWORD; ` +
		`exec psql -X -q -At -v ON_ERROR_STOP=1 -h "$1" -p "$2" -U "$3" -d "$4"`
	m12MySQL = `IFS= read -r MYSQL_PWD; export MYSQL_PWD; ` +
		`exec mysql --batch --skip-column-names --connect-timeout=20 -h "$1" -P "$2" -u "$3" "$4"`
	m12MySQLRoot = `IFS= read -r MYSQL_PWD; export MYSQL_PWD; exec mysql --batch --skip-column-names -u root`
)

func (d m12DB) script() string {
	if d.engine == databases.EngineMySQL {
		return m12MySQL
	}
	return m12PSQL
}

// m12Login is a database user's sign-in to one database.
type m12Login struct{ user, password, db string }

// sql runs statements as l from a container on the darkpanel-data network.
func (r *m12Run) sql(ctx context.Context, d m12DB, l m12Login, statements string) (string, error) {
	return r.client(ctx, "run --rm -i --network darkpanel-data --entrypoint sh "+d.client, d.script(), l, statements,
		d.container(), fmt.Sprint(d.enginePort()), l.user, l.db)
}

// loopback is sql through the instance's port on the host's 127.0.0.1.
func (r *m12Run) loopback(ctx context.Context, d m12DB, l m12Login, statements string) (string, error) {
	return r.client(ctx, "run --rm -i --network host --entrypoint sh "+d.client, d.script(), l, statements,
		"127.0.0.1", fmt.Sprint(d.port), l.user, l.db)
}

// from is sql from the running container name, which holds d's client.
func (r *m12Run) from(ctx context.Context, name string, d m12DB, l m12Login, statements string) (string, error) {
	return r.client(ctx, "exec -i "+name+" sh", d.script(), l, statements,
		d.container(), fmt.Sprint(d.enginePort()), l.user, l.db)
}

func (r *m12Run) client(ctx context.Context, docker, script string, l m12Login, statements string, args ...string) (string, error) {
	cmd := "sudo docker " + docker + " -c " + m3Quote(script) + " sh " + m3dxShell(args...)
	out, err := r.f.agent.RunInput(ctx, cmd, strings.NewReader(l.password+"\n"+statements+"\n"))
	return strings.TrimSpace(out), err
}

// superuser is the sign-in databases.superuser.reveal gives, to database db.
func (r *m12Run) superuser(t *testing.T, d m12DB, db string) m12Login {
	t.Helper()
	r.stepUp(t)
	var s databases.SuperuserSecret
	if err := m4Reveal(r.ctx, r.f.api, r.f.agentID, "databases.superuser.reveal", databases.NameInput{Name: d.name}, &s); err != nil {
		t.Fatal(err)
	}
	return m12Login{user: s.User, password: s.Password, db: db}
}

// super runs statements as the instance's superuser with the password
// databases.superuser.reveal gives: over 127.0.0.1 for PostgreSQL, and on the
// container's socket for MySQL, the only place its root may sign in.
func (r *m12Run) super(t *testing.T, d m12DB, db, statements string) string {
	t.Helper()
	l := r.superuser(t, d, db)
	var out string
	var err error
	if d.engine == databases.EngineMySQL {
		out, err = r.client(r.ctx, "exec -i "+d.container()+" sh", m12MySQLRoot, l, "USE `"+db+"`;\n"+statements)
	} else {
		out, err = r.loopback(r.ctx, d, l, statements)
	}
	if err != nil {
		t.Fatalf("%s as its superuser with the revealed password: %v", d.name, err)
	}
	return out
}

// m12Typed runs its arguments on a terminal of its own and answers every
// question for a password with the first line of standard input, as a person
// would: mysql -p asks the terminal, whatever its standard input is. The
// terminal does not show the answers.
const m12Typed = `import os, pty, sys

answer = sys.stdin.buffer.readline()
pid, terminal = pty.fork()
if pid == 0:
    os.execvp(sys.argv[1], sys.argv[1:])
shown = b""
while True:
    try:
        text = os.read(terminal, 4096)
    except OSError:
        break
    if not text:
        break
    shown += text
    if shown.endswith(b"password: "):
        os.write(terminal, answer)
sys.stdout.buffer.write(shown)
sys.exit(os.waitstatus_to_exitcode(os.waitpid(pid, 0)[1]))
`

// typed runs commands in container as a person types them at its terminal.
func (r *m12Run) typed(t *testing.T, container, password, commands string) {
	t.Helper()
	r.put(t, "/run/m12-typed.py", "0600", []byte(m12Typed))
	cmd := "sudo python3 /run/m12-typed.py timeout --foreground 120 docker exec -it " + container + " sh -ec " + m3Quote(commands)
	if out, err := r.f.agent.RunInput(r.ctx, cmd, strings.NewReader(password+"\n")); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

// m12Runbook is the runbook's shell block that holds text, its placeholders
// replaced by the pairs of fill. The block may hold a secret then.
func m12Runbook(t *testing.T, text string, fill ...string) string {
	t.Helper()
	page, err := os.ReadFile("../../docs/runbook.md")
	if err != nil {
		t.Fatal(err)
	}
	block, err := m12xBlock(string(page), text, fill...)
	if err != nil {
		t.Fatal(err)
	}
	return block
}

var m12Placeholder = regexp.MustCompile(`<[a-z-]+>`)

func m12xBlock(page, text string, fill ...string) (string, error) {
	var found []string
	for _, rest := range strings.Split(page, "\n```sh\n")[1:] {
		if block, _, ok := strings.Cut(rest, "```\n"); ok && strings.Contains(block, text) {
			found = append(found, block)
		}
	}
	if len(found) != 1 {
		return "", fmt.Errorf("harness: %d shell blocks of the runbook hold %q, want 1", len(found), text)
	}
	for _, name := range m12Placeholder.FindAllString(found[0], -1) {
		if i := slices.Index(fill, name); i < 0 || i%2 != 0 {
			return "", fmt.Errorf("harness: the runbook's block with %q has the placeholder %s, which nothing fills", text, name)
		}
	}
	return strings.NewReplacer(fill...).Replace(found[0]), nil
}

// must requires that statements run as l and answers what they print.
func (r *m12Run) must(t *testing.T, d m12DB, l m12Login, statements string) string {
	t.Helper()
	out, err := r.sql(r.ctx, d, l, statements)
	if err != nil {
		t.Fatalf("%s on database %s of %s: %v", l.user, l.db, d.name, err)
	}
	return out
}

// denied requires that the engine refuses statements as l with a message
// want matches; a client that could not connect at all does not pass.
func (r *m12Run) denied(t *testing.T, d m12DB, l m12Login, statements string, want *regexp.Regexp) {
	t.Helper()
	out, err := r.sql(r.ctx, d, l, statements)
	if err := m12xDenied(out, err, want); err != nil {
		t.Errorf("%s on database %s of %s: %v", l.user, l.db, d.name, err)
	}
}

func m12xDenied(out string, err error, want *regexp.Regexp) error {
	switch {
	case err == nil:
		return fmt.Errorf("harness: the statement ran and printed %q, want it refused", out)
	case !want.MatchString(err.Error()):
		return fmt.Errorf("harness: refused with %w, want a message matching %s", err, want)
	}
	return nil
}

// The engines' refusals: of a sign-in, of a whole database and of a write.
var (
	m12BadPassword = regexp.MustCompile(`password authentication failed|ERROR 1045 `)
	m12NoDatabase  = regexp.MustCompile(`permission denied for database|ERROR 1044 `)
	m12NoWrite     = regexp.MustCompile(`permission denied for table|ERROR 1142 `)
)

func TestM12xCerts(t *testing.T) {
	now := time.Now()
	ca, cert, key, err := m12Certs(now.Add(-time.Hour), now.Add(48*time.Hour), net.IPv4(127, 0, 0, 1))
	if err != nil {
		t.Fatal(err)
	}
	pair, err := tls.X509KeyPair(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		t.Fatal("the CA is no PEM certificate")
	}
	if _, err := leaf.Verify(x509.VerifyOptions{DNSName: "127.0.0.1", Roots: roots, CurrentTime: now}); err != nil {
		t.Errorf("the certificate does not verify for 127.0.0.1: %v", err)
	}
}

func TestM12xNextDue(t *testing.T) {
	for _, c := range []struct {
		start, due string
		ok         bool
	}{
		{"2026-12-17T10:00:00Z", "2026-12-17T10:01:00Z", true},
		{"2026-12-17T10:00:00Z", "2026-12-17T10:00:00Z", false},
		{"2026-12-17T10:00:00Z", "2026-12-17T09:00:00Z", false},
		{"2026-12-17T10:00:00Z", "", false},
	} {
		if err := m12xNextDue(backups.RunRecord{Start: c.start, NextDue: c.due}); (err == nil) != c.ok {
			t.Errorf("start %s, next due %q: %v, want ok %t", c.start, c.due, err, c.ok)
		}
	}
}

func TestM12xRefused(t *testing.T) {
	got := m12xRefused("/\n/etc\n/etc/darkpanel-notes\n/etc/darkpanel/agent.key\n/proc\n/procfile\n" +
		"/var/lib/darkpanel/agent.db\n/var/lib/darkpanel-data\n/var/lib/darkpanel-data/restores/x\n")
	want := []string{"/etc/darkpanel/agent.key", "/proc", "/var/lib/darkpanel/agent.db", "/var/lib/darkpanel-data/restores/x"}
	if !slices.Equal(got, want) {
		t.Errorf("refused paths %q, want %q", got, want)
	}
}

func TestM12xDenied(t *testing.T) {
	denied := errors.New("exit status 1: ERROR 1044 (42000): Access denied for user 'u'@'%' to database 'app'")
	if err := m12xDenied("", denied, m12NoDatabase); err != nil {
		t.Error(err)
	}
	for name, err := range map[string]error{
		"it ran":         m12xDenied("x", nil, m12NoDatabase),
		"no connection":  m12xDenied("", errors.New("ERROR 2005 (HY000): Unknown MySQL server host"), m12NoDatabase),
		"a bad password": m12xDenied("", errors.New("ERROR 1045 (28000): Access denied for user"), m12NoDatabase),
	} {
		if err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

// TestM12xRunbook holds the runbook to the commands runbookLoad types.
func TestM12xRunbook(t *testing.T) {
	for _, c := range []struct {
		text       string
		fill, want []string
	}{
		{"export RESTIC_PASSWORD=", []string{"<password>", "p1", "<key-id>", "k2", "<secret-key>", "s3"},
			[]string{"RESTIC_PASSWORD='p1'", "AWS_ACCESS_KEY_ID='k2'", "AWS_SECRET_ACCESS_KEY='s3'"}},
		{"restore <snapshot-id>", []string{"<location>", "s3:https://host/b/web-1", "<snapshot-id>", "0a1b"},
			[]string{"restic -r s3:https://host/b/web-1 restore 0a1b --target /restore\n"}},
		{"pg_restore ", []string{"<instance>", "pg", "<database>", "app"},
			[]string{"psql ", " /restore/pg/globals.sql\n", "createdb ", " app\n", " /restore/pg/app.pgdump\n"}},
		{"mysql ", []string{"<instance>", "my", "<database>", "app"},
			[]string{"CREATE DATABASE `app`", " app < /restore/my/app.sql\n", " < /restore/my/globals.sql\n"}},
	} {
		got := m12Runbook(t, c.text, c.fill...)
		for _, want := range c.want {
			if !strings.Contains(got, want) {
				t.Errorf("the runbook's block with %q is\n%s\nwant it to hold %q", c.text, got, want)
			}
		}
	}
}

func TestM12xBlock(t *testing.T) {
	const page = "# Page\n\n```sh\nlist <name>\n```\n\n```go\ndrop\n```\n\n```sh\nlist all\ncopy <name> <to>\n```\n"
	if got, err := m12xBlock(page, "copy", "<to>", "b", "<name>", "a"); err != nil || got != "list all\ncopy a b\n" {
		t.Errorf("m12xBlock = %q, %v", got, err)
	}
	for name, c := range map[string]struct {
		text string
		fill []string
	}{
		"two blocks":              {"list", []string{"<name>", "a", "<to>", "b"}},
		"another language":        {"drop", nil},
		"an unfilled placeholder": {"copy", []string{"<name>", "a"}},
		"a value for a name":      {"copy", []string{"<name>", "<to>"}},
	} {
		if got, err := m12xBlock(page, c.text, c.fill...); err == nil {
			t.Errorf("%s: m12xBlock = %q, want an error", name, got)
		}
	}
}
