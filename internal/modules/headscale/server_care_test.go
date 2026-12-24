package headscale

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/firewall"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// TestServerRemove: a server is not taken from under another container, its plan says who loses the network and when
// the data was last backed up, the data stays unless asked for, and a removal that was cut off can be run again.
func TestServerRemove(t *testing.T) {
	r := newRig(t)
	r.deploy(wire.RunInput{Domain: rigDomain})
	for i := range 23 {
		r.docker.server().Join(fmt.Sprintf("web-%02d", i), false, "tag:server")
	}
	r.docker.change(func() { r.docker.proxy("caddy") })
	if _, err := r.plan("server.remove", wire.RemoveInput{}); errcode.From(err).Code != errcode.HeadscaleInUse || !strings.Contains(err.Error(), "caddy") {
		t.Errorf("with a proxy on its network: %v, want %s that names it", err, errcode.HeadscaleInUse)
	}
	r.docker.change(func() { delete(r.docker.containers, "caddy") })
	r.docker.change(func() {
		r.docker.containers["sidecar"] = &dockerapi.ContainerJSON{ID: "x", Name: "/sidecar", HostConfig: dockerapi.HostConfig{Mounts: []dockerapi.Mount{{Source: volumeName}}}}
	})
	_, err := r.plan("server.remove", wire.RemoveInput{DeleteData: true})
	refuses(t, "with another container on its volume", err, errcode.HeadscaleInUse, "the volume "+volumeName+" is also used by sidecar")
	if _, err := r.plan("server.remove", wire.RemoveInput{}); err != nil {
		t.Errorf("a removal that keeps that volume: %v", err)
	}
	r.docker.change(func() { delete(r.docker.containers, "sidecar") })

	p, err := r.plan("server.remove", wire.RemoveInput{})
	if err != nil {
		t.Fatal(err)
	}
	if got := text(p); p.Confirmation != rigDomain || !strings.Contains(got, "- the network of web-00, web-01") || !strings.Contains(got, "web-19 and 3 more") ||
		!strings.Contains(got, "with the data stays") || strings.Contains(got, "backed up") {
		t.Errorf("the plan asks for %q and says\n%s", p.Confirmation, got)
	}
	all := wire.RemoveInput{DeleteData: true}
	if p, err = r.plan("server.remove", all); err != nil || !strings.Contains(text(p), "- volume "+volumeName) || !strings.Contains(text(p), "never backed up") {
		t.Errorf("the plan with the data is %v\n%s", err, text(p))
	}
	backup := func(id, at string) {
		r.exec(`INSERT INTO backups_runs (id, plan, started_at, state, excludes_json, snapshots_json) VALUES (?, 'nightly', ?, 'succeeded', '["*-wal"]', ?)`,
			id, at, `[{"kind":"volume","source":"volume `+volumeName+`","state":"succeeded"}]`)
	}
	backup("r1", "2026-06-01T03:00:00.000000000Z") // of an earlier server
	if p, err = r.plan("server.remove", all); err != nil || !strings.Contains(text(p), "never backed up since the volume was made on 23 Dec 2026, 12:00 UTC\n") || strings.Contains(text(p), "Jun") {
		t.Errorf("the plan after a backup of an earlier server is %v\n%s", err, text(p))
	}
	backup("r2", "2026-12-24T03:00:00.000000000Z")
	if p, err = r.plan("server.remove", all); err != nil || !strings.Contains(text(p), "last backed up on 24 Dec 2026, 03:00 UTC, without what its plan leaves out: *-wal\n") {
		t.Errorf("the plan after a backup is %v\n%s", err, text(p))
	}

	r.setStep(func(step string) error {
		if step == "remove container" {
			return errors.New("no more room")
		}
		return nil
	})
	if c := r.apply("server.remove", wire.RemoveInput{}); c.State != core.StateFailed || r.count("SELECT count(*) FROM headscale_server") != 1 {
		t.Errorf("the removal that failed ended %s: %+v, want its record kept", c.State, c.Error)
	}
	r.setStep(nil)
	c := r.apply("server.remove", wire.RemoveInput{})
	if c.State != core.StateCompleted || string(c.Output) != `{"domain":"hs.example.com","keptVolume":"darkpanel-headscale-data"}` {
		t.Errorf("the removal ended %s with %s: %+v", c.State, c.Output, c.Error)
	}
	if left := r.docker.left(); !slices.Equal(left, []string{"volume"}) || r.count("SELECT count(*) FROM headscale_server") != 0 {
		t.Errorf("the removal left %q, want the volume alone", left)
	}

	r.deploy(wire.RunInput{Domain: rigDomain, UseExisting: true})
	r.copied("01EARLIER.tar")
	r.copied(killedCopy)
	// One that cannot be deleted keeps the record, and nothing else.
	stuck := filepath.Join(r.m.d.copies, "00STUCK.tar")
	if err := os.Mkdir(stuck, 0o700); err != nil {
		t.Fatal(err)
	}
	if p, err = r.plan("server.remove", all); err != nil || !strings.Contains(text(p), "- the copy of the data from before the last update") {
		t.Errorf("the plan after an update is %v\n%s", err, text(p))
	}
	if c := r.apply("server.remove", all); c.State != core.StateFailed || !strings.Contains(c.Error.Message, stuck+", cannot be deleted") || !slices.Equal(r.copies(), []string{"00STUCK.tar"}) ||
		r.count("SELECT count(*) FROM headscale_server") != 1 {
		t.Errorf("the removal that a copy withstands ended %s and left %q: %+v", c.State, r.copies(), c.Error)
	}
	if err := os.Remove(stuck); err != nil {
		t.Fatal(err)
	}
	r.copied("01EARLIER.tar")
	if p, err = r.plan("server.remove", all); err != nil || !strings.Contains(text(p), "- the copy of the data from before the last update") {
		t.Errorf("the plan without the volume is %v\n%s", err, text(p))
	}
	if c := r.apply("server.remove", all); c.State != core.StateCompleted || len(r.docker.left())+len(r.copies())+r.count("SELECT count(*) FROM headscale_server") != 0 {
		t.Errorf("the removal with the data ended %s and left %q and %q: %+v", c.State, r.docker.left(), r.copies(), c.Error)
	}
}

// TestDataDelete: the data of a server that is there is not deleted, nor that which another container still uses.
func TestDataDelete(t *testing.T) {
	r := newRig(t)
	refused := func(code errcode.Code, words string) {
		t.Helper()
		if _, err := r.plan("data.delete", wire.DataDeleteInput{}); err == nil || errcode.From(err).Code != code || !strings.Contains(err.Error(), words) {
			t.Errorf("the plan answers %v, want %s with %q", err, code, words)
		}
	}
	refused(errcode.NotFound, volumeName)
	r.deploy(wire.RunInput{Domain: rigDomain})
	refused(errcode.HeadscaleInUse, rigDomain)
	r.exec("DELETE FROM headscale_server")
	refused(errcode.HeadscaleInUse, containerName)
	r.docker.change(func() { clear(r.docker.containers) })
	p, err := r.plan("data.delete", wire.DataDeleteInput{})
	if err != nil || p.Confirmation != volumeName || !strings.Contains(text(p), "the data of hs.example.com") || !strings.Contains(text(p), "never backed up") {
		t.Errorf("the plan asks for %q, %v\n%s", p.Confirmation, err, text(p))
	}
	r.copied("01EARLIER.tar")
	if c := r.apply("data.delete", wire.DataDeleteInput{}); c.State != core.StateCompleted || slices.Contains(r.docker.left(), "volume") || len(r.copies()) != 0 {
		t.Errorf("the deletion ended %s and left %q: %+v", c.State, r.docker.left(), c.Error)
	}

	// The copy has the server's private key, also once somebody deleted the volume.
	for _, name := range []string{"01EARLIER.tar", killedCopy} {
		if s := r.status(); s.KeptData != nil {
			t.Errorf("a host with nothing of a server keeps %+v", s.KeptData)
		}
		r.copied(name)
		if s := r.status(); s.KeptData == nil || s.KeptData.Usable || !strings.Contains(s.KeptData.Reason, "only the copy") {
			t.Errorf("with %s alone the host keeps %+v", name, s.KeptData)
		}
		if p, err := r.plan("data.delete", wire.DataDeleteInput{}); err != nil || p.Confirmation != volumeName || text(p) != "- the copy of the data from before the last update\n" {
			t.Errorf("the plan asks for %q, %v\n%s", p.Confirmation, err, text(p))
		}
		if r.done("data.delete", wire.DataDeleteInput{}); len(r.copies()) != 0 {
			t.Errorf("the deletion left %q", r.copies())
		}
	}
	refused(errcode.NotFound, volumeName)
}

// TestRestoredConfig: a backup brings the configuration that the server had then. Its status says so until a restart
// writes the present one, also when the server goes on accepting Darkpanel's key.
func TestRestoredConfig(t *testing.T) {
	renewed := home
	renewed.CertName = "sha256-raw:" + strings.Repeat("cd", 32)
	for name, change := range map[string]struct{ then, now wire.RelaysInput }{
		"Tailscale's relays were on":      {wire.RelaysInput{Tailscale: true, Relays: []wire.Relay{home}}, wire.RelaysInput{Relays: []wire.Relay{home}}},
		"Tailscale's relays were off":     {wire.RelaysInput{Relays: []wire.Relay{home}}, wire.RelaysInput{Tailscale: true, Relays: []wire.Relay{home}}},
		"a relay had another certificate": {wire.RelaysInput{Relays: []wire.Relay{home}}, wire.RelaysInput{Relays: []wire.Relay{renewed}}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.deploy(wire.RunInput{Domain: rigDomain})
			r.done("relays.apply", change.then)
			config := filepath.Join(r.docker.volumes[volumeName].Mountpoint, configDir)
			backup := t.TempDir()
			if err := os.CopyFS(backup, os.DirFS(config)); err != nil {
				t.Fatal(err)
			}
			r.done("relays.apply", change.now)
			r.goesBy(change.now.Tailscale, change.now.Relays...)
			// The restore stops the container, puts the files back and starts it again.
			if _, err := r.docker.StopContainer(t.Context(), containerName, 0); err != nil {
				t.Fatal(err)
			}
			if err := errors.Join(os.RemoveAll(config), os.CopyFS(config, os.DirFS(backup))); err != nil {
				t.Fatal(err)
			}
			if _, err := r.docker.StartContainer(t.Context(), containerName); err != nil {
				t.Fatal(err)
			}
			if s := r.status(); !s.Healthy || s.Key != wire.KeyOK || !s.OtherConfig {
				t.Errorf("the restored server is %+v, want it to run with another configuration", s)
			}
			r.done("server.restart", wire.RestartInput{})
			r.goesBy(change.now.Tailscale, change.now.Relays...)
		})
	}
}

// TestHostileIdentity: a server that was broken into does not get what it says of itself to the controller.
func TestHostileIdentity(t *testing.T) {
	r := newRig(t)
	r.deploy(wire.RunInput{Domain: rigDomain})
	r.docker.server().SetRelease("0.29.9\x1b[2J\n" + strings.Repeat("x", 1<<20))
	if s := r.status(); !s.Healthy || s.Version != releaseOf(Image) || s.ServerKey != "" || s.LastError != "the server says something else of itself than its release and its public key" {
		t.Errorf("the version is %.40q, the key %q and the error %q", s.Version, s.ServerKey, s.LastError)
	}
}

// TestAPIKeyNeverLeaves: the key to the server is in nothing that a change, a read, a record or a log says, also when
// the command that makes it prints it where its errors go.
func TestAPIKeyNeverLeaves(t *testing.T) {
	r := newRig(t)
	var said []any
	for _, exec := range []func(key string) (int, string, string){
		func(key string) (int, string, string) { return 1, "", "cannot print " + key },
		func(key string) (int, string, string) { return 0, "a key: " + key, key },
		func(key string) (int, string, string) { return 0, strings.Repeat(key, 100), key },
		func(key string) (int, string, string) { return 0, fmt.Sprintf("%q\n", key), "made " + key },
	} {
		r.docker.change(func() { r.docker.exec = exec })
		said = append(said, r.apply("server.run", wire.RunInput{Domain: rigDomain}))
	}
	s := r.status()
	if s.Key != wire.KeyOK {
		t.Fatalf("the last deployment left the server as %+v", s)
	}
	goes := func(changes ...inside) {
		for _, c := range changes {
			p, err := r.plan(c.action, c.in)
			if err != nil {
				t.Fatal(err)
			}
			said = append(said, p, r.done(c.action, c.in))
		}
	}
	r.people()
	goes(changesOf(r)...)
	said = append(said, s, read[wire.Nodes](r, "node.list"), read[wire.Users](r, "user.list"), read[wire.JoinKeys](r, "key.list"), read[wire.Policy](r, "policy.get"))
	r.runs(older)
	goes(inside{"server.restart", wire.RestartInput{}}, inside{"server.update", wire.UpdateInput{}}, inside{"server.remove", wire.RemoveInput{}}, inside{"data.delete", wire.DataDeleteInput{}})
	for _, a := range r.m.Manifest().Actions {
		if a.Spec.Side == core.SideAgent && a.Spec.Class != core.ClassRead && r.count("SELECT count(*) FROM core_changes WHERE action = '"+a.Spec.Name+"'") == 0 {
			t.Errorf("nothing was looked for in what %s says", a.Spec.Name)
		}
	}
	said = append(said, r.journal.Entries())
	text, err := json.Marshal(said)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{r.dbFile, r.dbFile + "-wal"} {
		stored, err := os.ReadFile(name) //nolint:gosec // G304: a file of the test
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		text = append(text, stored...)
	}
	text = append(text, r.log.String()...)
	if len(r.docker.keys) != 5 {
		t.Fatalf("%d keys were made, want 5", len(r.docker.keys))
	}
	for _, key := range r.docker.keys {
		if secret := key[strings.LastIndexByte(key, '-')+1:]; strings.Contains(string(text), secret) {
			t.Errorf("the API key can be read outside the server and the sealed record")
		}
	}
}

// TestKeyOnlyToServer: no request leaves for the server's address unless its own container runs and holds it.
func TestKeyOnlyToServer(t *testing.T) {
	r := newRig(t)
	r.deploy(wire.RunInput{Domain: rigDomain})
	requests := func() (n int) {
		r.docker.change(func() { n = r.docker.requests })
		return n
	}
	c := r.docker.containers[containerName]
	labels, before := c.Config.Labels, requests()
	if r.status(); requests() == before {
		t.Fatal("the server was not asked while all is well")
	}
	for name, change := range map[string]func(){
		"stopped":                   func() { c.State = dockerapi.ContainerState{Status: "exited"} },
		"at another address":        func() { c.NetworkSettings.Networks[networkName].IPAddress = netip.MustParseAddr("172.31.254.249") },
		"a container without label": func() { c.Config.Labels = nil },
	} {
		r.docker.change(change)
		before := requests()
		if s := r.status(); s.Healthy || s.LastError == "" && s.Container == wire.ContainerRunning {
			t.Errorf("%s: the status is %+v", name, s)
		}
		if _, err := r.plan("server.remove", wire.RemoveInput{}); name == "stopped" && err != nil {
			t.Errorf("%s: a removal answers %v", name, err)
		}
		if n := requests() - before; n != 0 {
			t.Errorf("%s: %d requests left for the server's address", name, n)
		}
		r.docker.change(func() {
			c.State, c.Config.Labels = dockerapi.ContainerState{Status: "running", Running: true}, labels
			c.NetworkSettings.Networks[networkName].IPAddress = netip.MustParseAddr("172.31.254.242")
		})
	}
}

// TestStatusBusy: a server that a backup run or a restore in place has stopped is not shown as one that somebody
// stopped, and it is not started meanwhile.
// TestStatusLeavesAStoppedDockerAlone: the controller repeats the read, and a
// connection would start a Docker that somebody has stopped.
func TestStatusLeavesAStoppedDockerAlone(t *testing.T) {
	r := newRig(t)
	r.units.set(firewall.DockerSocket, true)
	_, err := r.engine.Read(t.Context(), rigAdmin, action("server.status"), json.RawMessage(`{}`))
	if errcode.From(err).Code != errcode.DockerEngineUnavailable {
		t.Errorf("status with a stopped Docker: %v, want %s", err, errcode.DockerEngineUnavailable)
	}
}

func TestStatusBusy(t *testing.T) {
	r := peopled(t)
	changes := append(changesOf(r), inside{"server.update", wire.UpdateInput{}})
	r.runs(older)
	if _, err := r.docker.StopContainer(t.Context(), containerName, 0); err != nil {
		t.Fatal(err)
	}
	if s := r.status(); s.Container != wire.ContainerStopped || s.Busy != "" {
		t.Errorf("stopped by somebody: %+v", s)
	}
	for busy, hold := range map[string]func(){
		wire.BusyBackup: func() { r.exec("INSERT INTO core_locks (key, owner) VALUES (?, 'backup-run:nightly')", lockKey) },
		wire.BusyRestore: func() {
			r.exec(`INSERT INTO core_locks (key, owner) SELECT ?, max(id) FROM core_changes`, lockKey)
			r.exec(`UPDATE core_changes SET action = 'backups.restore.inplace'`)
		},
	} {
		hold()
		if s := r.status(); s.Container != wire.ContainerStopped || s.Busy != busy || s.Nodes != nil || s.Key != wire.KeyUnknown {
			t.Errorf("during a %s: %+v", busy, s)
		}
		p, err := r.plan("server.restart", wire.RestartInput{})
		if err == nil {
			_, err = r.engine.Apply(t.Context(), rigAdmin, p.PlanID, core.ApplyOptions{})
		}
		if errcode.From(err).Code != errcode.LockHeld {
			t.Errorf("a restart during a %s: %v, want %s", busy, err, errcode.LockHeld)
		}
		for _, c := range changes {
			_, err := r.plan(c.action, c.in)
			refuses(t, c.action+" during a "+busy, err, errcode.HeadscaleNotReady, "the container is stopped for a "+busy)
		}
		r.exec("DELETE FROM core_locks")
	}
}

// TestHeldWithoutContainer: a backup run or a restore on the data of a server whose container is gone holds no key of it.
// The status says so all the same, and nothing makes the container anew meanwhile, deploys a server on the data or
// deletes the data.
func TestHeldWithoutContainer(t *testing.T) {
	r := newRig(t)
	r.deploy(wire.RunInput{Domain: rigDomain})
	r.runs(older)
	update := r.done("server.update", wire.UpdateInput{})
	r.docker.change(func() { clear(r.docker.containers) })
	refused := func(what string, err error) {
		t.Helper()
		refuses(t, what, err, errcode.BackupsBusy, "the restore of change r1 keeps the containers of volume "+volumeName+" stopped")
	}
	planned := func(name string, in any) error {
		_, err := r.plan(name, in)
		return err
	}
	r.held.Store(true)
	if s := r.status(); s.Container != wire.ContainerMissing || s.Busy != wire.BusyRestore || s.LastError != "" {
		t.Errorf("during a restore the server is %+v", s)
	}
	_, err := r.undo(update.ID)
	refused("the undo of an update", err)
	refused("a restart", planned("server.restart", wire.RestartInput{}))
	refused("a removal", planned("server.remove", wire.RemoveInput{DeleteData: true}))
	r.held.Store(false)
	r.done("server.remove", wire.RemoveInput{})
	again := wire.RunInput{Domain: rigDomain, UseExisting: true}
	r.held.Store(true)
	refused("a deployment on the data", planned("server.run", again))
	refused("a deletion of the data", planned("data.delete", wire.DataDeleteInput{}))
	r.held.Store(false)
	r.deploy(again)
}

// TestRelayListOffline: a server is started again, its container made anew at its address, and it is updated, given
// another key and relays of the fleet, on a host that cannot read Tailscale's relay list now: the list from before stays.
func TestRelayListOffline(t *testing.T) {
	r := newRig(t)
	r.deploy(wire.RunInput{Domain: rigDomain})
	file := filepath.Join(r.docker.volumes[volumeName].Mountpoint, relaysFile)
	before, err := os.ReadFile(file) //nolint:gosec // G304: a file of the test's own volume
	if err != nil || !strings.Contains(string(before), `"hostname":"derp1f.tailscale.com"`) {
		t.Fatalf("the relays are %s, %v", before, err)
	}
	r.relays = func() ([]byte, error) { return nil, errors.New("no route") }
	r.clock.Advance(48 * time.Hour)
	first := r.docker.containers[containerName].ID
	goesThrough := func(action string, in any) {
		t.Helper()
		r.done(action, in)
		s := r.status()
		if now, err := os.ReadFile(file); err != nil || string(now) != string(before) || !s.Healthy || s.Address != "172.31.254.242" || //nolint:gosec // G304: as above
			s.RelaysFrom == nil || !s.RelaysFrom.Equal(rigT0) {
			t.Errorf("after %s the relays are %s, %v, and the server is %+v", action, now, err, s)
		}
	}
	restart := func() {
		t.Helper()
		goesThrough("server.restart", wire.RestartInput{})
	}
	restart()
	if r.docker.containers[containerName].ID != first {
		t.Error("the restart made the container anew")
	}
	goesThrough("apikey.renew", wire.APIKeyInput{Force: true})
	goesThrough("relays.apply", wire.RelaysInput{Tailscale: true, Relays: []wire.Relay{home}})
	r.runs(older)
	goesThrough("server.update", wire.UpdateInput{})
	r.docker.change(func() { clear(r.docker.containers) })
	if s := r.status(); s.Container != wire.ContainerMissing || s.DataMissing || s.LastError != "the container is gone; the data is still there" {
		t.Errorf("without its container the server is %+v", s)
	}
	restart()
	r.docker.change(func() { clear(r.docker.containers); clear(r.docker.volumes) })
	if s := r.status(); !s.DataMissing {
		t.Errorf("without its data the server is %+v", s)
	}
	if _, err := r.plan("server.restart", wire.RestartInput{}); errcode.From(err).Code != errcode.HeadscaleDataMissing {
		t.Errorf("a restart without the data: %v, want %s", err, errcode.HeadscaleDataMissing)
	}
}
