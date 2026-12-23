package controller_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/ext"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/modules/backups"
	"github.com/darkraise/darkpanel/internal/modules/backups/controller"
)

func (r *repoRig) destinationTest(p core.Principal, host string) (json.RawMessage, error) {
	r.t.Helper()
	raw, err := json.Marshal(controller.DestinationTestInput{Destination: r.destination, HostID: host})
	if err != nil {
		r.t.Fatal(err)
	}
	return r.ctrl.Read(context.Background(), p, ref("test"), raw)
}

func TestDestinationTestNoSecretsAudited(t *testing.T) {
	r := newRepoRig(t)
	r.run.set(map[string]core.CmdResult{"cat config": noRepo})
	raw, err := r.destinationTest(admin, repoHost)
	if err != nil {
		t.Fatal(err)
	}
	var got controller.ProbeResult
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
	if got.Result != controller.ProbeReachable {
		t.Errorf("result %q, want %s", got.Result, controller.ProbeReachable)
	}
	if want := []string{repoHost + " backups.destination.probe"}; !slices.Equal(r.disp.reads, want) {
		t.Errorf("the test read %v on the host, want %v", r.disp.reads, want)
	}
	if strings.Contains(string(raw), secret) {
		t.Errorf("the answer holds the destination's secret: %s", raw)
	}
	r.leaks(secret)

	r.run.set(map[string]core.CmdResult{"cat config": {ExitCode: 1, Stderr: []byte("Fatal: unable to open config file: Stat: Access Denied.")}})
	raw, err = r.destinationTest(admin, repoHost)
	if err != nil || !strings.Contains(string(raw), controller.ProbeUnauthorised) {
		t.Errorf("an access denied probe: %s, %v; want %s", raw, err, controller.ProbeUnauthorised)
	}

	hostAdmin := core.Principal{Actor: "user:u3", UserID: "u3", Source: "203.0.113.9",
		Access: core.Access{Hosts: map[string]core.Scope{repoHost: core.ScopeAdmin}}}
	if _, err := r.destinationTest(hostAdmin, repoHost); errcode.From(err).Code != errcode.Forbidden {
		t.Errorf("a host admin's test: %v, want %s", err, errcode.Forbidden)
	}
	r.disp.setOffline(repoHost, true)
	if _, err := r.destinationTest(admin, repoHost); errcode.From(err).Code != errcode.HostOffline {
		t.Errorf("a test on an offline host: %v, want %s", err, errcode.HostOffline)
	}
}

// A test hands the host the credentials it checks. A host whose repository was
// given up is sent no newer ones, so it is given none this way either.
func TestNoDestinationTestAfterAGiveUp(t *testing.T) {
	for name, giveUp := range map[string]func(r *repoRig){
		"by an update": func(r *repoRig) {
			r.env.run("update", r.withholding("S3CRET-new"))
			r.forgetLocally(repoHost)
		},
		"by a forget": func(r *repoRig) {
			r.forget(repoHost)
			r.env.run("update", updateOf(r.destination, rotated("AKIA2", "S3CRET-new")))
		},
		"by an undo of its setup": func(r *repoRig) {
			r.undoSetup()
			r.watch(&hostReads{})
			r.env.run("update", updateOf(r.destination, rotated("AKIA2", "S3CRET-new")))
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRepoRig(t)
			r.setUp(repoHost, false)
			giveUp(r)
			r.run.set(map[string]core.CmdResult{"cat config": noRepo})
			_, err := r.destinationTest(admin, repoHost)
			wantCode(t, "a test from the host", err, errcode.BackupsWithheld)
			if len(r.run.envs) != 0 {
				t.Errorf("the refused test ran restic on the host with %v", r.run.envs)
			}
			r.addHost("h2", "web-2")
			if _, err := r.destinationTest(admin, "h2"); err != nil {
				t.Errorf("a test from another host: %v", err)
			}
			r.setUp(repoHost, true)
			if _, err := r.destinationTest(admin, repoHost); err != nil {
				t.Errorf("a test from the host once it is set up again: %v", err)
			}
		})
	}
}

// A setup that failed gives nothing up: the test tells why it failed.
func TestDestinationTestAfterAFailedSetup(t *testing.T) {
	r := newRepoRig(t)
	r.run.set(map[string]core.CmdResult{"cat config": noRepo, "init": {ExitCode: 1, Stderr: []byte("Fatal: Access Denied.")}})
	if _, cv := r.init(false); cv.State == core.StateCompleted {
		t.Fatal("the setup completed though restic failed")
	}
	r.run.set(map[string]core.CmdResult{"cat config": noRepo})
	if _, err := r.destinationTest(admin, repoHost); err != nil {
		t.Errorf("a test from the host after its setup failed: %v", err)
	}
}

// startPusher runs the module's controller services over the rig until the
// test ends and returns the deps they use.
func (r *repoRig) startPusher() ext.Deps {
	r.t.Helper()
	deps := ext.Deps{DB: r.env.db, Sealer: coretest.Sealer{}, Clock: r.clock, Log: slog.New(slog.DiscardHandler), Dispatch: r.disp}
	c, ok := backups.Module().(ext.Controller)
	if !ok {
		r.t.Fatal("the backups module contributes no controller side")
	}
	_, services, err := c.Controller(deps)
	if err != nil {
		r.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var done []chan struct{}
	for _, s := range services {
		ch := make(chan struct{})
		done = append(done, ch)
		go func() {
			defer close(ch)
			_ = s.Run(ctx)
		}()
	}
	r.t.Cleanup(func() {
		cancel()
		for _, ch := range done {
			<-ch
		}
	})
	return deps
}

// credentialsChanges are the actors of the backups.repo.credentials changes
// on host id.
func (r *repoRig) credentialsChanges(id string) []string {
	r.t.Helper()
	rows, err := r.agentDBs[id].Read().Query(`SELECT actor FROM core_changes WHERE action = 'backups.repo.credentials' ORDER BY created_at`)
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			r.t.Fatal(err)
		}
		out = append(out, a)
	}
	return out
}

func agentVersion(t *testing.T, db *store.DB, dest string) int {
	t.Helper()
	var v int
	if err := db.Read().QueryRow(`SELECT credentials_version FROM backups_repos WHERE destination_id = ?`, dest).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func (r *repoRig) pushedVersion(host string) int {
	r.t.Helper()
	var v int
	err := r.env.db.Read().QueryRow(`SELECT pushed_version FROM backups_repo_passwords WHERE host_id = ? AND destination_id = ?`,
		host, r.destination).Scan(&v)
	if err != nil && err != sql.ErrNoRows {
		r.t.Fatal(err)
	}
	return v
}

func TestCredentialsPush(t *testing.T) {
	r := newRepoRig(t)
	ctx := context.Background()
	if err := r.env.db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO core_hosts (id, name, created_at) VALUES ('h2', 'web-2', ?)`, t0.Format(time.RFC3339))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	r.addAgent("h2", &coretest.MemJournal{})
	r.run.set(map[string]core.CmdResult{"cat config": noRepo})
	r.init(false)
	if _, cv, err := r.apply(admin, "init", controller.InitInput{HostID: "h2", Destination: r.destination}); err != nil || cv.State != core.StateCompleted {
		t.Fatalf("init on h2: %v, %+v", err, cv)
	}
	deps := r.startPusher()
	r.disp.setOffline("h2", true)

	const newSecret = "S3CRET-rotated"
	r.env.run("update", controller.DestinationUpdateInput{ID: r.destination, Name: "offsite", Kind: controller.KindS3,
		S3: &controller.S3Input{Endpoint: "https://minio:9000", Bucket: "b", Prefix: "p", AccessKeyID: "AKIA2", SecretKey: newSecret}})
	for deadline := time.Now().Add(10 * time.Second); r.pushedVersion(repoHost) != 2; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("h1's pushed version is %d, want 2", r.pushedVersion(repoHost))
		}
	}
	if got := r.credentialsChanges(repoHost); !slices.Equal(got, []string{core.ActorBackupCredentials}) {
		t.Errorf("h1 credentials changes by %v, want one by %s", got, core.ActorBackupCredentials)
	}
	if got := r.credentialsChanges("h2"); len(got) != 0 {
		t.Errorf("offline h2 got credentials changes by %v", got)
	}
	if v := agentVersion(t, r.agentDBs[repoHost], r.destination); v != 2 {
		t.Errorf("h1 holds credentials version %d, want 2", v)
	}
	if v := r.pushedVersion("h2"); v != 1 || agentVersion(t, r.agentDBs["h2"], r.destination) != 1 {
		t.Errorf("h2 pushed version %d: want 1, behind", v)
	}
	list, _ := r.env.list()
	if len(list.Destinations) != 1 || !slices.Equal(list.Destinations[0].OutOfDate, []string{"web-2"}) {
		t.Fatalf("destination list %+v: want web-2 out of date", list.Destinations)
	}

	r.disp.setOffline("h2", false)
	if err := controller.PushCredentials(ctx, deps, "h2"); err != nil {
		t.Fatal(err)
	}
	if v := r.pushedVersion("h2"); v != 2 || agentVersion(t, r.agentDBs["h2"], r.destination) != 2 {
		t.Errorf("after the push h2's pushed version is %d, want 2", v)
	}
	if got := r.credentialsChanges("h2"); !slices.Equal(got, []string{core.ActorBackupCredentials}) {
		t.Errorf("h2 credentials changes by %v, want one by %s", got, core.ActorBackupCredentials)
	}
	if err := controller.PushCredentials(ctx, deps, repoHost); err != nil {
		t.Fatal(err)
	}
	if got := r.credentialsChanges(repoHost); len(got) != 1 {
		t.Errorf("a push to a current host made %d changes, want none more", len(got)-1)
	}
	list, _ = r.env.list()
	if len(list.Destinations[0].OutOfDate) != 0 {
		t.Errorf("hosts still out of date: %v", list.Destinations[0].OutOfDate)
	}
	r.leaks(secret, newSecret)
}
