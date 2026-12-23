package headscale

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// release is an image of the module's as an earlier Darkpanel pinned it.
func release(version string) string {
	return "ghcr.io/juanfont/headscale:" + version + "@sha256:" + strings.Repeat("ab", 32)
}

var older = release("0.29.8")

// runs has the server be one that an earlier Darkpanel deployed from image.
func (r *rig) runs(image string) {
	r.t.Helper()
	r.exec("UPDATE headscale_server SET image = ?", image)
	r.docker.change(func() {
		r.docker.images[image] = true
		r.docker.containers[containerName].Config.Image = image
		r.docker.volumes[volumeName].server.SetRelease(releaseOf(image))
		at := filepath.Join(r.docker.volumes[volumeName].Mountpoint, markerFile)
		mark, err := os.ReadFile(at) //nolint:gosec // G304: a file of the test's own volume
		if err = errors.Join(err, os.WriteFile(at, bytes.Replace(mark, []byte(`"version":"`+releaseOf(Image)), []byte(`"version":"`+releaseOf(image)), 1), 0o600)); err != nil {
			r.t.Fatal(err)
		}
	})
}

// outdated is peopled with the release before the pinned one, whose image the host does not have yet.
func outdated(t *testing.T) *rig {
	t.Helper()
	r := peopled(t)
	r.runs(older)
	r.docker.change(func() { delete(r.docker.images, Image) })
	return r
}

// copied puts a copy of the data on the host as an earlier update left one.
func (r *rig) copied(name string) {
	r.t.Helper()
	if err := errors.Join(os.MkdirAll(r.m.d.copies, 0o700), os.WriteFile(filepath.Join(r.m.d.copies, name), []byte("x"), 0o600)); err != nil {
		r.t.Fatal(err)
	}
}

// copies are the files beside the server's data, those included that a killed write left.
func (r *rig) copies() (names []string) {
	r.t.Helper()
	entries, err := os.ReadDir(r.m.d.copies)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		r.t.Fatal(err)
	}
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// killedCopy is what is left of a copy whose write was killed.
const killedCopy = ".01KILLED.tar.darkpanel-00112233445566aa"

// serves checks that the server answers as release with these devices, that its record says the same, and that nobody
// holds a lock.
func (r *rig) serves(image string, devices ...string) {
	r.t.Helper()
	s := r.status()
	if s.Image != image || s.Version != releaseOf(image) || s.Phase != wire.PhaseReady || !s.Healthy || s.OtherConfig || s.Key != wire.KeyOK || r.docker.image() != image {
		r.t.Errorf("the server is %+v in a container of %s, want one of %s that is ready", s, r.docker.image(), image)
	}
	var names []string
	for _, n := range read[wire.Nodes](r, "node.list").Nodes {
		names = append(names, n.Name)
	}
	if !slices.Equal(names, devices) {
		r.t.Errorf("its devices are %q, want %q", names, devices)
	}
	if n := r.count("SELECT count(*) FROM core_locks"); n != 0 {
		r.t.Errorf("%d locks are held", n)
	}
}

// TestUpdate: an update keeps everybody and leaves one copy of the data, also where the write of one was killed. Its undo
// brings back the release before with who joined since, and a second update of the same server has nothing to do.
func TestUpdate(t *testing.T) {
	r := outdated(t)
	r.copied("01EARLIER.tar")
	r.copied(killedCopy)
	key := r.status().ServerKey
	p, err := r.plan("server.update", wire.UpdateInput{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"- Headscale 0.29.8", "+ Headscale 0.29.9, the image " + Image, "of data are copied", "fewer than the 3 devices and 1 user of now"} {
		if !strings.Contains(text(p), want) {
			t.Errorf("the plan lacks %q:\n%s", want, text(p))
		}
	}
	c := r.done("server.update", wire.UpdateInput{})
	if string(c.Output) != `{"from":"0.29.8","to":"0.29.9"}` {
		t.Errorf("the update answers %s", c.Output)
	}
	r.serves(Image, "laptop", "web-1", "web-2")
	if s := r.status(); s.ServerKey != key || s.Update() != "" {
		t.Errorf("after the update the server is %+v", s)
	}
	if got := r.copies(); !slices.Equal(got, []string{c.ID + ".tar"}) {
		t.Errorf("the copies are %q, want that of this update alone", got)
	}
	if p, err := r.plan("server.update", wire.UpdateInput{}); err != nil || len(p.Diff) != 0 {
		t.Errorf("a second update plans %v\n%s", err, text(p))
	}

	r.docker.server().Join("web-3", true, "tag:server")
	r.docker.change(func() { delete(r.docker.images, older) })
	_, err = r.undo(c.ID)
	refuses(t, "an undo without the image", err, errcode.DockerImageGone, "pull "+older)
	r.serves(Image, "laptop", "web-1", "web-2", "web-3")
	r.docker.change(func() { r.docker.images[older] = true })
	r.undone(c)
	r.serves(older, "laptop", "web-1", "web-2", "web-3")
}

// An undo that does not get the release before to run leaves the one that ran.
func TestUpdateUndoFails(t *testing.T) {
	r := outdated(t)
	c := r.done("server.update", wire.UpdateInput{})
	r.setStep(func(step string) error {
		if step == "GET /health" && r.docker.image() == older {
			return errors.New("not healthy")
		}
		return nil
	})
	u, err := r.undo(c.ID)
	if err != nil || u.State != core.StateNeedsRepair || !strings.Contains(u.Error.Message, "not healthy") {
		t.Errorf("the undo ended %s, %v: %+v", u.State, err, u.Error)
	}
	if s := r.status(); s.Image != Image || !s.Healthy || s.Phase != wire.PhaseReady {
		t.Errorf("the undo left the server as %+v, want the release from before the undo", s)
	}
	r.setStep(nil)
	r.undone(c)
	r.serves(older, "laptop", "web-1", "web-2")
}

// newRelease has the hook f see the steps that come while the container of the new release is there.
func (r *rig) newRelease(f func(step string) error) func(step string) error {
	return func(step string) error {
		if r.docker.image() != Image {
			return nil
		}
		return f(step)
	}
}

// TestUpdateRollsBack: whatever keeps an update from getting through, the release before runs again on the data that it
// had, the change has failed with the reason, and the next update is not held up.
func TestUpdateRollsBack(t *testing.T) {
	at := func(want string) func(*rig) func(string) error {
		return func(*rig) func(string) error {
			return func(step string) error {
				if step == want {
					return errors.New("no more room")
				}
				return nil
			}
		}
	}
	began := func(change func(r *rig)) func(*rig) func(string) error {
		return func(r *rig) func(string) error {
			return r.newRelease(func(step string) error {
				if step == "GET /health" {
					change(r)
				}
				return nil
			})
		}
	}
	for _, tt := range []struct {
		name string
		step func(r *rig) func(step string) error
		why  string
	}{
		{"no image", at("pull image"), "Docker could not pull " + Image + "; the agent's log has its answer"},
		{"no stop", at("stop container"), "Docker could not stop the container"},
		{"no copy", at("copy data"), "Docker could not copy the server's data: no more room"},
		{"half a copy", func(r *rig) func(string) error {
			r.docker.change(func() { r.docker.lacks = dataDir + "noise_private.key" })
			return func(string) error { return nil }
		}, "Docker did not copy all of the server's data"},
		{"a link in the data", func(r *rig) func(string) error {
			r.docker.change(func() { r.docker.link = dataDir + "evil" })
			return r.newRelease(func(step string) error {
				t.Errorf("the update went on to %s", step)
				return nil
			})
		}, `the server's data has "data/evil", which is no file or directory of its own and could not be put back; delete it from the volume darkpanel-headscale-data first`},
		{"no container", func(r *rig) func(string) error {
			made := false
			return func(step string) error {
				if step == "create container" && !made {
					made = true
					return errors.New("no more room")
				}
				return nil
			}
		}, "Docker could not create the container"},
		{"not healthy", func(r *rig) func(string) error {
			return r.newRelease(func(step string) error {
				if step == "GET /health" {
					return errors.New("not healthy")
				}
				return nil
			})
		}, "says that it is not healthy"},
		{"a device lost", began(func(r *rig) { r.docker.server().Lose("web-2") }), "Headscale 0.29.9 knows 2 devices and 1 user, and 0.29.8 knew 3 devices and 1 user"},
		{"another release", began(func(r *rig) { r.docker.server().SetRelease("0.29.7") }), "the new container runs Headscale 0.29.7 and not 0.29.9"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := outdated(t)
			r.copied("01EARLIER.tar")
			step := tt.step(r)
			stopped := false // the first stop alone fails, or nothing could be taken back
			r.setStep(func(s string) error {
				if s == "stop container" && tt.name == "no stop" {
					if stopped {
						return nil
					}
					stopped = true
				}
				return step(s)
			})
			c := r.apply("server.update", wire.UpdateInput{})
			if c.State != core.StateFailed || c.Error == nil || !strings.Contains(c.Error.Message, tt.why) || !strings.HasSuffix(c.Error.Message, "; the server runs Headscale 0.29.8 as before") {
				t.Errorf("the update ended %s: %+v, want failed with %q", c.State, c.Error, tt.why)
			}
			r.setStep(nil)
			r.docker.change(func() { r.docker.lacks, r.docker.link = "", "" })
			r.serves(older, "laptop", "web-1", "web-2")
			if got := r.copies(); !slices.Equal(got, []string{c.ID + ".tar"}) && !slices.Equal(got, []string{"01EARLIER.tar"}) {
				t.Errorf("the copies are %q, want the last one alone", got)
			}
			r.done("server.update", wire.UpdateInput{})
			r.serves(Image, "laptop", "web-1", "web-2")
		})
	}

	t.Run("an ephemeral device goes by itself", func(t *testing.T) {
		r := outdated(t)
		r.docker.server().SetEphemeral("web-2")
		r.setStep(began(func(r *rig) { r.docker.server().Lose("web-2") })(r))
		r.done("server.update", wire.UpdateInput{})
		r.serves(Image, "laptop", "web-1")
	})
}

// TestUpdateRecover: an update whose unit is killed in any phase ends as one that failed by itself, on the data from
// before, and one that was through is complete.
func TestUpdateRecover(t *testing.T) {
	for _, tt := range []struct{ step, phase string }{
		{"pull image", updateRecorded}, {"stop container", updateStopped}, {"copy data", updateStopped}, {"create container", updateCopied},
		{"write files", updateCopied}, {"start container", updateStarting}, {"GET /version", updateStarting}, {"remove copy", updateDone},
	} {
		t.Run(tt.step, func(t *testing.T) {
			r := outdated(t)
			r.copied("01EARLIER.tar")
			reached, release, first := make(chan struct{}), make(chan struct{}), true
			t.Cleanup(func() { close(release) })
			r.setStep(func(step string) error {
				if step == "start container" && r.docker.image() == Image {
					r.docker.server().Lose("web-2") // the new release writes to the data
				}
				if step != tt.step || !first || r.count("SELECT count(*) FROM headscale_updates") == 0 {
					return nil
				}
				first = false
				close(reached)
				<-release
				return errors.New("the process is gone")
			})
			if tt.phase == updateDone {
				r.docker.server().Lose("web-2")
			}
			c := r.start("server.update", wire.UpdateInput{})
			select {
			case <-reached:
			case <-time.After(20 * time.Second):
				t.Fatal("the update never came there")
			}
			var phase string
			if err := r.db.Read().QueryRow("SELECT phase FROM headscale_updates").Scan(&phase); err != nil || phase != tt.phase {
				t.Errorf("the update is recorded as %s, %v; want %s", phase, err, tt.phase)
			}
			r.units.kill()
			c = r.ended(c.ID)
			if tt.phase == updateDone {
				if c.State != core.StateCompleted || string(c.Output) != `{"from":"0.29.8","to":"0.29.9"}` {
					t.Errorf("the update ended %s with %s: %+v", c.State, c.Output, c.Error)
				}
				r.serves(Image, "laptop", "web-1")
				return
			}
			if c.State != core.StateFailed || c.Error == nil || c.Error.Message != "the update was cut off; the server runs Headscale 0.29.8 as before" {
				t.Errorf("the update ended %s: %+v", c.State, c.Error)
			}
			r.serves(older, "laptop", "web-1", "web-2")
		})
	}

	// While Docker does not do it either, the change waits for somebody, and its repair goes on from there.
	t.Run("the way back fails too", func(t *testing.T) {
		r := outdated(t)
		r.setStep(func(step string) error {
			if step == "create volume" || step == "GET /health" && r.docker.image() == Image {
				return errors.New("no more room")
			}
			return nil
		})
		c := r.apply("server.update", wire.UpdateInput{})
		if c.State != core.StateNeedsRepair {
			t.Fatalf("the update ended %s: %+v", c.State, c.Error)
		}
		if s := r.status(); s.Phase != wire.PhaseUpdating || !strings.Contains(s.LastError, "says that it is not healthy") {
			t.Errorf("meanwhile the server is %+v", s)
		}
		r.setStep(nil)
		if _, err := r.engine.Repair(t.Context(), rigAdmin, c.ID, core.RepairRequest{}); err != nil {
			t.Fatal(err)
		}
		if c = r.ended(c.ID); c.State != core.StateFailed || !strings.Contains(c.Error.Message, "says that it is not healthy") {
			t.Errorf("after the repair the update is %s: %+v", c.State, c.Error)
		}
		r.serves(older, "laptop", "web-1", "web-2")
	})
}

// TestReasonBeforeTheRecord: a change that fails before it has a record of its own says why, and one whose reason has no
// place to be kept says that it did nothing.
func TestReasonBeforeTheRecord(t *testing.T) {
	// applied applies the plan of a change, and calls begun once the engine has planned it again.
	applied := func(r *rig, name string, in any, begun func()) core.ChangeView {
		t.Helper()
		p, err := r.plan(name, in)
		if err != nil {
			t.Fatal(err)
		}
		begun()
		c, err := r.engine.Apply(t.Context(), rigAdmin, p.PlanID, core.ApplyOptions{Confirmation: p.Confirmation})
		if err != nil {
			t.Fatal(err)
		}
		return r.ended(c.ID)
	}
	r := outdated(t)
	if c := applied(r, "server.update", wire.UpdateInput{}, func() {
		asked := 0
		r.setStep(func(step string) error {
			if step == "GET /api/v1/node" {
				if asked++; asked > 1 {
					return errSilent
				}
			}
			return nil
		})
	}); c.State != core.StateFailed || c.Error.Code != string(errcode.HeadscaleNotReady) ||
		c.Error.Message != "the container runs, but does not answer at 172.31.254.242:8080" {
		t.Errorf("the update ended %s: %+v", c.State, c.Error)
	}
	r.setStep(nil)
	r.done("server.update", wire.UpdateInput{})

	r = newRig(t)
	gone := &leaving{fakeDocker: r.docker, answers: 1 << 20}
	r.m.d.docker = gone
	r.open()
	if c := applied(r, "server.run", wire.RunInput{Domain: rigDomain}, func() { gone.answers = 1 }); c.State != core.StateFailed || c.Error.Code != string(errcode.DockerEngineUnavailable) ||
		c.Error.Message != "the change ended before it did anything; try again" || len(r.docker.left()) != 0 {
		t.Errorf("the deployment ended %s: %+v", c.State, c.Error)
	}
	gone.answers = 1 << 20
	r.deploy(wire.RunInput{Domain: rigDomain})
}

// leaving is a Docker Engine that cannot be reached any more once it has told of a volume that often.
type leaving struct {
	*fakeDocker
	answers int
}

func (d *leaving) InspectVolume(ctx context.Context, name string) (dockerapi.Volume, error) {
	if d.answers--; d.answers < 0 {
		return dockerapi.Volume{}, dockerapi.ErrUnavailable
	}
	return d.fakeDocker.InspectVolume(ctx, name)
}

// TestUpdateLimits: what an update could not take back is refused while the server still runs.
func TestUpdateLimits(t *testing.T) {
	r := outdated(t)
	calls := 0
	r.setStep(func(step string) error {
		if !strings.HasPrefix(step, "GET ") {
			calls++
		}
		return nil
	})
	refused := func(what string, code errcode.Code, words string) {
		t.Helper()
		_, err := r.plan("server.update", wire.UpdateInput{})
		refuses(t, what, err, code, words)
	}
	database := filepath.Join(r.docker.volumes[volumeName].Mountpoint, dataDir, "db.sqlite")
	if err := errors.Join(os.WriteFile(database, nil, 0o600), os.Truncate(database, 65<<20)); err != nil {
		t.Fatal(err)
	}
	refused("more data than is copied", errcode.InvalidInput, "takes 65.0 MB, and an update copies at most 64.0 MB")
	if err := os.Truncate(database, 63<<20); err != nil {
		t.Fatal(err)
	}
	r.docker.change(func() {
		c := &dockerapi.ContainerJSON{ID: "x", Name: "/sidecar", HostConfig: dockerapi.HostConfig{Mounts: []dockerapi.Mount{{Source: volumeName}}}}
		r.docker.containers["sidecar"] = c
	})
	refused("somebody else on the volume", errcode.HeadscaleInUse, "sidecar")
	r.docker.change(func() { delete(r.docker.containers, "sidecar") })
	r.runs(release("0.28.4"))
	refused("another minor release", errcode.InvalidInput, "no way from there to 0.29.9")
	if calls != 0 {
		t.Errorf("the plans made %d calls that change something", calls)
	}
	r.runs(older)
	r.done("server.update", wire.UpdateInput{})
}
