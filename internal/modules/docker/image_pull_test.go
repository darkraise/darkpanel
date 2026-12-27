package docker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/docker/registryauth"
	"github.com/darkraise/darkpanel/internal/modules/docker/registryauth/registryauthtest"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

const plRef = "busybox:1.37"

// plImage is a local image whose tag is ref, with one repository digest.
func plImage(ref string) dockerapi.ImageSummary {
	img := dkImage(ref, 4096)
	img.RepoDigests = []string{"busybox@sha256:" + strings.Repeat("a", 64)}
	return img
}

func plShort(id string) string {
	id = strings.TrimPrefix(id, "sha256:")
	return id[:min(12, len(id))]
}

func plInput(image string) json.RawMessage {
	b, err := json.Marshal(ImagePullInput{Image: image})
	if err != nil {
		panic(err)
	}
	return b
}

func plCode(t *testing.T, err error) errcode.Code {
	t.Helper()
	if err == nil {
		t.Fatal("no error")
	}
	return errcode.From(err).Code
}

// plStep is one read of a scripted pull stream.
type plStep struct {
	msg dockerapi.PullMessage
	err error
}

type plStream struct {
	steps  []plStep
	closed *bool
}

func (s *plStream) Next() (dockerapi.PullMessage, error) {
	if len(s.steps) == 0 {
		return dockerapi.PullMessage{}, io.EOF
	}
	st := s.steps[0]
	s.steps = s.steps[1:]
	return st.msg, st.err
}

func (s *plStream) Close() error {
	*s.closed = true
	return nil
}

// plDocker is the fake engine with a scripted pull stream.
type plDocker struct {
	*fakeDocker
	steps  []plStep
	closed bool
}

func (d *plDocker) PullImage(context.Context, string, dockerapi.RegistryAuth) (pullStream, error) {
	return &plStream{steps: d.steps, closed: &d.closed}, nil
}

func TestPLPullSpec(t *testing.T) {
	h := newDKHost(t)
	def := h.dk().imagePull(newPullHub(h.clock))
	s := def.Spec
	if s.Name != "docker.image.pull" || s.Version != 1 || s.Class != core.ClassCompensable || s.Side != core.SideAgent {
		t.Errorf("spec %+v, want docker.image.pull v1, compensable, agent-side", s)
	}
	if !reflect.DeepEqual(s.LockKeys, []string{"docker"}) || !s.LongRunning || s.ApplyTimeout != 30*time.Minute {
		t.Errorf("spec %+v, want lock key docker, long-running, a 30 minute ApplyTimeout", s)
	}
	if s.CompensatedBy != "" || s.ForwardOnly {
		t.Errorf("spec %+v: the undo handler is the only compensation", s)
	}
	if def.Handler.Plan == nil || def.Handler.Apply == nil || def.Handler.Verify == nil || def.Handler.Observe == nil || def.Handler.Inverse == nil {
		t.Errorf("handler %+v lacks Plan, Apply, Verify, Observe or Inverse", def.Handler)
	}
	if def.InputType != reflect.TypeFor[ImagePullInput]() || def.OutputType != reflect.TypeFor[PulledImage]() {
		t.Errorf("types %v -> %v, want ImagePullInput -> PulledImage", def.InputType, def.OutputType)
	}
}

func TestPLPlanDescribesThePullAndHashesTheLocalImage(t *testing.T) {
	h := newDKHost(t)
	def := h.dk().imagePull(newPullHub(h.clock))
	ctx := context.Background()

	absent, err := def.Handler.Plan(ctx, h.env(""), plInput(plRef))
	if err != nil {
		t.Fatal(err)
	}
	wantAbsent := []core.DiffLine{
		{Op: "+", Text: "pull image busybox:1.37 from its registry"},
		{Op: " ", Text: "image busybox:1.37 is not present locally"},
		{Op: " ", Text: "undo changes nothing: a pulled or re-pointed tag is not reverted"},
	}
	if !reflect.DeepEqual(absent.Diff, wantAbsent) {
		t.Errorf("diff\n got %+v\nwant %+v", absent.Diff, wantAbsent)
	}
	if absent.Confirmation != "" || absent.StateHash == "" {
		t.Errorf("plan %+v, want no confirmation and a state hash", absent)
	}
	again, err := def.Handler.Plan(ctx, h.env(""), plInput(plRef))
	if err != nil || again.StateHash != absent.StateHash {
		t.Errorf("a second plan of the same state hashed %q, %v; want %q", again.StateHash, err, absent.StateHash)
	}

	img := plImage(plRef)
	h.docker.putImage(img)
	present, err := def.Handler.Plan(ctx, h.env(""), plInput(plRef))
	if err != nil {
		t.Fatal(err)
	}
	wantPresent := []core.DiffLine{
		{Op: "+", Text: "pull image busybox:1.37 from its registry"},
		{Op: " ", Text: "image busybox:1.37 is local as " + plShort(img.ID) + "; a moved tag is re-pointed to the pulled image"},
		{Op: " ", Text: "undo changes nothing: a pulled or re-pointed tag is not reverted"},
	}
	if !reflect.DeepEqual(present.Diff, wantPresent) {
		t.Errorf("diff\n got %+v\nwant %+v", present.Diff, wantPresent)
	}
	if present.StateHash == absent.StateHash {
		t.Error("the state hash does not change when the local image appears")
	}
}

func TestPLPlanRefusals(t *testing.T) {
	for _, ref := range []string{"", " busybox", "bad ref", "busybox:", "a..b", "x?y", "x#y", "x%y", "a\tb"} {
		h := newDKHost(t)
		def := h.dk().imagePull(newPullHub(h.clock))
		_, err := def.Handler.Plan(context.Background(), h.env(""), plInput(ref))
		if got := plCode(t, err); got != errcode.InvalidInput {
			t.Errorf("reference %q: code %s, want %s", ref, got, errcode.InvalidInput)
		}
		if calls := h.docker.calls(); len(calls) != 0 {
			t.Errorf("reference %q reached the engine: %v", ref, calls)
		}
	}

	h := newDKHost(t)
	def := h.dk().imagePull(newPullHub(h.clock))
	h.docker.fail("InspectImage", dockerapi.ErrUnavailable)
	_, err := def.Handler.Plan(context.Background(), h.env(""), plInput(plRef))
	if got := plCode(t, err); got != errcode.DockerEngineUnavailable {
		t.Errorf("unreachable engine: code %s, want %s", got, errcode.DockerEngineUnavailable)
	}
}

func TestPLApplyPullsPublishesProgressAndReportsTheImage(t *testing.T) {
	h, k := icHost(t)
	hub := newPullHub(h.clock)
	def := k.imagePull(hub)
	img := plImage(plRef)
	h.docker.putImage(img)
	h.docker.pulls = map[string][]dockerapi.PullMessage{plRef: {
		{Status: "Pulling from library/busybox", ID: "1.37"},
		{Status: "Downloading", ID: "abc", Progress: "[=>]", ProgressDetail: &dockerapi.ProgressDetail{Current: 10, Total: 100}},
		{Status: "Status: Downloaded newer image for busybox:1.37"},
	}}

	raw, err := def.Handler.Apply(context.Background(), h.env("chg1"), plInput(plRef))
	if err != nil {
		t.Fatal(err)
	}
	var out PulledImage
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if want := (PulledImage{Image: plRef, ID: img.ID, Digests: img.RepoDigests}); !reflect.DeepEqual(out, want) {
		t.Errorf("output %+v, want %+v", out, want)
	}
	if got := h.docker.calls(); !slices.Equal(got, []string{"PullImage", "InspectImage"}) {
		t.Errorf("engine calls %v, want PullImage then InspectImage", got)
	}
	if effects := h.journal.effects(); len(effects) != 0 {
		t.Errorf("a pull journaled %d effects, want none", len(effects))
	}

	ch, stop := hub.subscribe(context.Background(), "chg1")
	defer stop()
	want := []PullEvent{
		{Status: "Pulling from library/busybox", ID: "1.37"},
		{Status: "Downloading", ID: "abc", Progress: "[=>]", Current: 10, Total: 100},
		{Status: "Status: Downloaded newer image for busybox:1.37"},
	}
	if got := plDrain(t, ch); !reflect.DeepEqual(got, want) {
		t.Errorf("events\n got %+v\nwant %+v", got, want)
	}
}

// However a pull fails, its feed ends with what the change says, in Darkpanel's
// words.
func TestPLApplyRefusalsFinishTheChange(t *testing.T) {
	for name, c := range map[string]struct {
		err  error
		want errcode.Code
		text string
	}{
		"registry refuses": {&dockerapi.APIError{StatusCode: 404, Message: "pull access denied for busybox"}, errcode.DockerRegistryRefused,
			"Docker Hub refused busybox:1.37: it asks for a sign-in, or has no such image; an admin can sign in under Registries on the host's Docker tab"},
		"no such image": {&dockerapi.APIError{StatusCode: 404, Message: "manifest unknown"}, errcode.NotFound, "Docker Hub has no image busybox:1.37"},
		"engine down":   {dockerapi.ErrUnavailable, errcode.DockerEngineUnavailable, "the Docker Engine is not reachable"},
	} {
		t.Run(name, func(t *testing.T) {
			h, k := icHost(t)
			hub := newPullHub(h.clock)
			h.docker.fail("PullImage", c.err)
			_, err := k.imagePull(hub).Handler.Apply(context.Background(), h.env("chg1"), plInput(plRef))
			if got := plCode(t, err); got != c.want {
				t.Errorf("code %s, want %s", got, c.want)
			}
			ch, stop := hub.subscribe(context.Background(), "chg1")
			defer stop()
			if got, want := plDrain(t, ch), []PullEvent{{Error: c.text}}; !reflect.DeepEqual(got, want) {
				t.Errorf("events %+v, want %+v", got, want)
			}
		})
	}
}

func TestPLApplyReportsAFailureInsideTheStream(t *testing.T) {
	h, k := icHost(t)
	hub := newPullHub(h.clock)
	refused := dockerapi.PullMessage{Error: "unauthorized: the token m1-secret has expired"}
	d := &plDocker{fakeDocker: h.docker, steps: []plStep{
		{msg: dockerapi.PullMessage{Status: "Pulling from library/busybox", ID: "1.37"}},
		{msg: refused, err: refused.Err()},
	}}
	k.d.docker = d
	_, err := k.imagePull(hub).Handler.Apply(context.Background(), h.env("chg1"), plInput(plRef))
	if got := plCode(t, err); got != errcode.DockerRegistryRefused || strings.Contains(err.Error(), "m1-secret") {
		t.Fatalf("Apply = %v, want %s without the registry's words", err, errcode.DockerRegistryRefused)
	}
	if !d.closed {
		t.Error("the pull stream was not closed")
	}
	ch, stop := hub.subscribe(context.Background(), "chg1")
	defer stop()
	want := []PullEvent{{Status: "Pulling from library/busybox", ID: "1.37"}, {Error: errcode.From(err).Detail}}
	if got := plDrain(t, ch); !reflect.DeepEqual(got, want) {
		t.Errorf("events\n got %+v\nwant %+v", got, want)
	}
}

// silentRegistry is an Engine whose registry stops answering after its first
// words, of which there may be none; waits tells when the pull waits for more.
type silentRegistry struct {
	*fakeDocker
	words []dockerapi.PullMessage
	waits chan struct{}
	ctx   context.Context
	// unpacked ends the pull well; nil never does.
	unpacked chan struct{}
}

func (d *silentRegistry) PullImage(ctx context.Context, _ string, _ dockerapi.RegistryAuth) (pullStream, error) {
	d.ctx = ctx
	if len(d.words) == 0 {
		_, err := d.Next()
		return nil, err
	}
	return d, nil
}

func (d *silentRegistry) Next() (dockerapi.PullMessage, error) {
	if len(d.words) > 0 {
		m := d.words[0]
		d.words = d.words[1:]
		return m, nil
	}
	d.waits <- struct{}{}
	select {
	case <-d.ctx.Done():
		return dockerapi.PullMessage{}, d.ctx.Err()
	case <-d.unpacked:
		return dockerapi.PullMessage{}, io.EOF
	}
}

func (d *silentRegistry) Close() error { return nil }

func TestPullGivesUpOnASilentRegistry(t *testing.T) {
	for name, tt := range map[string]struct {
		words []dockerapi.PullMessage
		after time.Duration
	}{
		"no answer":     {nil, answerTimeout},
		"in the middle": {[]dockerapi.PullMessage{{Status: "Pulling from library/busybox"}, {Status: "Downloading"}}, silenceTimeout},
		"before the last layer": {[]dockerapi.PullMessage{{ID: "a", Status: "Pulling fs layer"}, {ID: "b", Status: "Pulling fs layer"},
			{ID: "a", Status: "Download complete"}}, silenceTimeout},
	} {
		t.Run(name, func(t *testing.T) {
			h, k := icHost(t)
			d := &silentRegistry{fakeDocker: h.docker, words: tt.words, waits: make(chan struct{})}
			k.d.docker = d
			ended := make(chan error, 1)
			go func() {
				_, err := k.imagePull(newPullHub(h.clock)).Handler.Apply(context.Background(), h.env("chg1"), plInput(plRef))
				ended <- err
			}()
			<-d.waits
			h.clock.Advance(tt.after - time.Second)
			if err := d.ctx.Err(); err != nil {
				t.Fatalf("the pull ended a second early: %v", err)
			}
			h.clock.Advance(time.Second)
			err := <-ended
			if got := plCode(t, err); got != errcode.DockerRegistryUnreachable || !strings.Contains(errcode.From(err).Detail, "Docker Hub sent nothing for too long") {
				t.Errorf("Apply = %v", err)
			}
		})
	}
}

// An Engine may unpack what it has downloaded without a word.
func TestPullWaitsForASilentUnpacking(t *testing.T) {
	h, k := icHost(t)
	icImage(h, plRef, "sha256:aa", "")
	d := &silentRegistry{fakeDocker: h.docker, waits: make(chan struct{}), unpacked: make(chan struct{}), words: []dockerapi.PullMessage{
		{ID: "1.37", Status: "Pulling from library/busybox"}, {ID: "a", Status: "Pulling fs layer"}, {ID: "b", Status: "Pulling fs layer"},
		{ID: "b", Status: "Already exists"}, {ID: "a", Status: "Downloading"}, {ID: "a", Status: "Download complete"}}}
	k.d.docker = d
	ended := make(chan error, 1)
	go func() {
		_, err := k.imagePull(newPullHub(h.clock)).Handler.Apply(context.Background(), h.env("chg1"), plInput(plRef))
		ended <- err
	}()
	<-d.waits
	h.clock.Advance(10 * silenceTimeout)
	if err := d.ctx.Err(); err != nil {
		t.Fatalf("the pull ended while its image was unpacked: %v", err)
	}
	close(d.unpacked)
	if err := <-ended; err != nil {
		t.Errorf("Apply = %v", err)
	}
}

// lateRefusals is an Engine that has begun its answer when the registry refuses.
type lateRefusals struct{ *fakeDocker }

func (d lateRefusals) PullImage(ctx context.Context, ref string, auth dockerapi.RegistryAuth) (pullStream, error) {
	s, err := d.fakeDocker.PullImage(ctx, ref, auth)
	var refused *dockerapi.APIError
	if errors.As(err, &refused) {
		m := dockerapi.PullMessage{Error: refused.Message}
		return &plStream{steps: []plStep{{msg: dockerapi.PullMessage{Status: "Pulling from acme"}}, {msg: m, err: m.Err()}}, closed: new(bool)}, nil
	}
	return s, err
}

// A pull uses the host's sign-in, goes on without one that its registry takes no
// more, uses one that it takes again, and says in its feed what it does.
func TestRegistryPull(t *testing.T) {
	const (
		ref     = "ghcr.io/acme/app:1"
		who     = "ghcr.io refused " + ref + ": "
		tab     = " under Registries on the host's Docker tab"
		lost    = who + "it no longer accepts the sign-in stored on this host; "
		without = "the sign-in to ghcr.io was refused; pulling without it"
		again   = "ghcr.io accepts the sign-in again; pulling with it"
	)
	for name, c := range map[string]struct {
		password string // of the sign-in, "" is none; the registry takes "right"
		state    string
		private  bool
		requests []string
		feed     []string
		now      string
		text     string // "" is a pull that works
		off      string // the text while the docker module is off
	}{
		"public":                  {"", "", false, []string{ref}, nil, "", "", ""},
		"private":                 {"", "", true, []string{ref}, nil, "", who + "it asks for a sign-in, or has no such image; an admin can sign in" + tab, who + "it asks for a sign-in, or has no such image; turn the docker module on to change its sign-ins"},
		"private, signed in":      {"right", registryauth.Accepted, true, []string{ref + " right"}, nil, registryauth.Accepted, "", ""},
		"public, no longer":       {"old", registryauth.Accepted, false, []string{ref + " old", ref}, []string{without}, registryauth.Refused, "", ""},
		"private, no longer":      {"old", registryauth.Accepted, true, []string{ref + " old", ref}, []string{without}, registryauth.Refused, lost + "an admin can replace it" + tab + ", and Check now there asks ghcr.io again", lost + "turn the docker module on to change its sign-ins"},
		"public, set aside":       {"old", registryauth.Refused, false, []string{ref}, nil, registryauth.Refused, "", ""},
		"private, set aside":      {"old", registryauth.Refused, true, []string{ref}, nil, registryauth.Refused, lost + "an admin can replace it" + tab + ", and Check now there asks ghcr.io again", lost + "turn the docker module on to change its sign-ins"},
		"private, accepted again": {"right", registryauth.Refused, true, []string{ref, ref + " right"}, []string{again}, registryauth.Accepted, "", ""},
	} {
		for _, late := range []bool{false, true} {
			for _, off := range []bool{false, true} {
				if off && c.off == "" {
					continue
				}
				r := newRegistryRig(t)
				if c.password != "" {
					registryauthtest.SignIn(t, r.h.env(""), "ghcr.io", c.password)
				}
				if off {
					if _, err := r.h.db.Writer().Exec("INSERT INTO core_meta (key, value) VALUES ('module_enabled.docker', '0')"); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := r.h.db.Writer().Exec("UPDATE docker_registry_logins SET state = ?", c.state); err != nil && c.state != "" {
					t.Fatal(err)
				}
				r.h.clock.Advance(time.Hour)
				var private []string
				if c.private {
					private = []string{ref}
				}
				requests := r.serves("ghcr.io", "right", private...)
				r.h.docker.pulls[ref] = []dockerapi.PullMessage{{Status: "Pull complete"}}
				if late {
					r.k.d.docker = lateRefusals{r.h.docker}
				}
				hub := newPullHub(r.h.clock)
				_, err := r.k.imagePull(hub).Handler.Apply(context.Background(), r.h.env("chg1"), plInput(ref))
				want := c.text
				if off {
					want = c.off
				}
				if e := errcode.From(err); want == "" && err != nil || want != "" && (e.Code != errcode.DockerRegistryRefused || e.Detail != want) {
					t.Errorf("%s (late %t, off %t): %v, want %q", name, late, off, err, want)
				}
				if got := requests(); !slices.Equal(got, c.requests) {
					t.Errorf("%s (late %t): requests %q, want %q", name, late, got, c.requests)
				}
				if got, _ := r.state("ghcr.io"); got != c.now {
					t.Errorf("%s (late %t): the sign-in is %q, want %q", name, late, got, c.now)
				}
				ch, stop := hub.subscribe(context.Background(), "chg1")
				feed := slices.DeleteFunc(plDrain(t, ch), func(e PullEvent) bool { return e.Status == "Pulling from acme" })
				stop()
				var wantFeed []PullEvent
				for _, s := range c.feed {
					wantFeed = append(wantFeed, PullEvent{Status: s})
				}
				if want == "" {
					wantFeed = append(wantFeed, PullEvent{Status: "Pull complete"})
				} else {
					wantFeed = append(wantFeed, PullEvent{Error: want})
				}
				if !reflect.DeepEqual(feed, wantFeed) {
					t.Errorf("%s (late %t): feed %+v, want %+v", name, late, feed, wantFeed)
				}
			}
		}
	}
}

func TestPLVerifyNeedsTheImageLocally(t *testing.T) {
	h := newDKHost(t)
	def := h.dk().imagePull(newPullHub(h.clock))
	ctx := context.Background()
	err := def.Handler.Verify(ctx, h.env("chg1"), plInput(plRef), json.RawMessage(`{}`))
	if got := plCode(t, err); got != errcode.NotFound {
		t.Errorf("absent image: code %s, want %s", got, errcode.NotFound)
	}
	h.docker.putImage(plImage(plRef))
	if err := def.Handler.Verify(ctx, h.env("chg1"), plInput(plRef), json.RawMessage(`{}`)); err != nil {
		t.Errorf("present image: %v", err)
	}
}

func TestPLUndoChangesNothing(t *testing.T) {
	h := newDKHost(t)
	def := h.dk().imagePull(newPullHub(h.clock))
	res, err := def.Handler.Inverse(context.Background(), h.env("chg1"), core.Effect{ChangeID: "chg1"})
	if err != nil || res != (core.InverseResult{}) {
		t.Errorf("Inverse = %+v, %v; want an empty result", res, err)
	}
	if calls := h.docker.calls(); len(calls) != 0 {
		t.Errorf("the undo reached the engine: %v", calls)
	}
}

func TestPLStreamDefinition(t *testing.T) {
	h := newDKHost(t)
	def := h.dk().pullStreamDef(newPullHub(h.clock))
	if def.Name != "pull" || def.ParamsType != reflect.TypeFor[PullParams]() || def.EventType != reflect.TypeFor[PullEvent]() {
		t.Errorf("stream %q %v -> %v, want pull, PullParams -> PullEvent", def.Name, def.ParamsType, def.EventType)
	}
}

func TestPLStreamEmitsTheChangesEventsUntilItFinishes(t *testing.T) {
	h := newDKHost(t)
	hub := newPullHub(h.clock)
	def := h.dk().pullStreamDef(hub)
	hub.publish("c1", PullEvent{Status: "a"})
	hub.publish("c1", PullEvent{Status: "b", Current: 1, Total: 2})
	hub.finish("c1")

	var got []PullEvent
	err := def.Run(context.Background(), h.env(""), json.RawMessage(`{"changeId":"c1"}`), func(e any) error {
		got = append(got, e.(PullEvent))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []PullEvent{{Status: "a"}, {Status: "b", Current: 1, Total: 2}}; !reflect.DeepEqual(got, want) {
		t.Errorf("events %+v, want %+v", got, want)
	}
}

func TestPLStreamEndsWithTheReader(t *testing.T) {
	h := newDKHost(t)
	hub := newPullHub(h.clock)
	def := h.dk().pullStreamDef(hub)

	gone := errors.New("reader gone")
	hub.publish("c1", PullEvent{Status: "a"})
	err := def.Run(context.Background(), h.env(""), json.RawMessage(`{"changeId":"c1"}`), func(any) error { return gone })
	if !errors.Is(err, gone) {
		t.Errorf("Run = %v, want the emit error", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- def.Run(ctx, h.env(""), json.RawMessage(`{"changeId":"c2"}`), func(any) error { return nil })
	}()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Run = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after its context ended")
	}
}

func TestPLStreamRefusesAMissingChangeId(t *testing.T) {
	h := newDKHost(t)
	def := h.dk().pullStreamDef(newPullHub(h.clock))
	for _, params := range []string{`{}`, `{"changeId":""}`} {
		err := def.Run(context.Background(), h.env(""), json.RawMessage(params), func(any) error { return nil })
		if got := plCode(t, err); got != errcode.InvalidInput {
			t.Errorf("params %s: code %s, want %s", params, got, errcode.InvalidInput)
		}
	}
}

// What the daemon cannot read as a reference is the reader's to correct.
func TestImageNameTheDaemonCannotRead(t *testing.T) {
	bad := &dockerapi.APIError{StatusCode: 400, Message: "invalid reference format: repository name (library/Größe) must be lowercase"}
	for name, plan := range map[string]func(*dkHost) error{
		"pull": func(h *dkHost) error {
			_, err := h.dk().imagePull(newPullHub(h.clock)).Handler.Plan(context.Background(), h.env(""), json.RawMessage(`{"image":"Größe:1"}`))
			return err
		},
		"remove": func(h *dkHost) error {
			_, err := h.dk().imageRemove().Handler.Plan(context.Background(), h.env(""), json.RawMessage(`{"image":"Größe:1"}`))
			return err
		},
	} {
		h := newDKHost(t)
		h.docker.fail("InspectImage", bad)
		err := plan(h)
		if e := errcode.From(err); e.Code != errcode.InvalidInput || len(e.Fields) != 1 || e.Fields[0].Path != "/image" || !strings.Contains(e.Detail, "lower case") {
			t.Errorf("%s: %v, want an invalid /image that says how to write it", name, err)
		}
	}
}
