package registryauth

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

const hubKey = "https://index.docker.io/v1/"

func TestRegistrySync(t *testing.T) {
	// The Docker CLI runs a credential helper of the host as root while the file
	// names no registry.
	t.Run("without a sign-in", func(t *testing.T) {
		const none = `{"auths":{"none.invalid":{}}}` + "\n"
		r := newRig(t)
		p := r.process()
		ok(t, p.Sync(t.Context()))
		name := filepath.Join(r.dir, "config.json")
		first, err := os.Lstat(name)
		if err != nil || first.Mode() != 0o600 || r.text() != none {
			t.Fatalf("a run without a sign-in finds %q (%v, %v), want %s in a file of mode 0600", r.text(), first, err, none)
		}
		if registries, settings, err := p.ByHand(t.Context()); err != nil || len(registries)+len(settings) != 0 {
			t.Errorf("made by hand: %q and %q, %v; want nothing", registries, settings, err)
		}
		ok(t, p.Sync(t.Context()))
		if again, err := os.Lstat(name); err != nil || !os.SameFile(first, again) {
			t.Errorf("Sync wrote a file again that is right (%v)", err)
		}
		for text, want := range map[string]string{
			"{}\n": none, `{"auths":{}}`: none, // of an older agent, and of docker logout
			`{"auths":{"quay.io":{"auth":"eA=="}},"psFormat":"x"}`: "", `{"psFormat":"x"}`: "", `{"auths":{"none.invalid":{},"quay.io":{"auth":"eA=="}}}`: "",
		} {
			r.write(text)
			ok(t, p.Sync(t.Context()))
			ok(t, p.InSync(t.Context()))
			if want == "" {
				want = text // root's own stays as it is
			}
			if got := r.text(); got != want {
				t.Errorf("a file with %s holds %s after a run, want %s", text, got, want)
			}
		}
		if log := p.log.String(); log != "" {
			t.Errorf("log %q, want none", log)
		}
	})

	// Only a host with a helper needs the file then.
	t.Run("without a sign-in and without the file", func(t *testing.T) {
		for name, prepare := range map[string]func(r *rig, p *process){
			"a directory of somebody else's": func(r *rig, _ *process) { r.write("{}") },
			"no space": func(_ *rig, p *process) {
				p.files.fail = map[string]error{"WriteManaged": errors.New("no space left on device")}
			},
		} {
			r := newRig(t)
			p := r.process()
			prepare(r, p)
			before := r.text()
			if err := p.Sync(t.Context()); err != nil || r.text() != before {
				t.Errorf("%s: Sync = %v and the file holds %q, want the run to go on without it", name, err, r.text())
			}
			if log := p.log.String(); !strings.Contains(log, "level=WARN") {
				t.Errorf("%s: log %q, want a warning", name, log)
			}
		}
	})

	t.Run("with sign-ins", func(t *testing.T) {
		r := newRig(t)
		p := r.process()
		p.put(t, login("quay.io", Refused), login("harbor.example.com:5000", Unchecked), login("ghcr.io", Accepted), login(Hub, Accepted))
		if err := p.InSync(t.Context()); err == nil {
			t.Error("InSync of a missing file = nil")
		}
		ok(t, p.Sync(t.Context()))
		ok(t, p.InSync(t.Context()))
		name := filepath.Join(r.dir, "config.json")
		first, err := os.Lstat(name)
		ok(t, err)
		data, err := os.ReadFile(name) //nolint:gosec // G304: the test's own file
		ok(t, err)
		const want = `{"auths":{"ghcr.io":{"auth":"YWNtZTpwdyBvZiBnaGNyLmlv"},` +
			`"harbor.example.com:5000":{"auth":"YWNtZTpwdyBvZiBoYXJib3IuZXhhbXBsZS5jb206NTAwMA=="},` +
			`"https://index.docker.io/v1/":{"auth":"YWNtZTpwdyBvZiBkb2NrZXIuaW8="}}}` + "\n"
		if string(data) != want || first.Mode() != 0o600 {
			t.Errorf("the file has mode %v and holds\n%swant 0600 and\n%s", first.Mode(), data, want)
		}
		if dir, err := os.Lstat(r.dir); err != nil || dir.Mode() != fs.ModeDir|0o700 {
			t.Errorf("the directory: %v, %v; want it 0700", dir, err)
		}

		ok(t, p.Sync(t.Context()))
		if again, err := os.Lstat(name); err != nil || !os.SameFile(first, again) {
			t.Errorf("Sync wrote a file again that is right (%v)", err)
		}
		for what, text := range map[string]string{
			"lost an entry":           `{"auths":{"ghcr.io":{"auth":"YWNtZTpwdyBvZiBnaGNyLmlv"}}}` + "\n",
			"gained an entry":         strings.Replace(want, `{"auths":{`, `{"auths":{"quay.io":{"auth":"eA=="},`, 1),
			"was emptied by an agent": "{}\n",
			"is no JSON":              "{",
		} {
			r.write(text)
			if err := p.InSync(t.Context()); err == nil {
				t.Errorf("InSync of a file that %s = nil", what)
			}
			ok(t, p.Sync(t.Context()))
			if data, _ := os.ReadFile(name); string(data) != want { //nolint:gosec // G304: the test's own file
				t.Errorf("after a Sync of a file that %s it holds %s", what, data)
			}
		}
	})

	t.Run("with refused sign-ins alone", func(t *testing.T) {
		r := newRig(t)
		p := r.process()
		p.put(t, login("ghcr.io", Refused))
		for _, text := range []string{"", "{}\n", `{"auths":{"ghcr.io":{"auth":"eA=="}}}`} {
			if text != "" {
				r.write(text)
			}
			ok(t, p.Sync(t.Context()))
			ok(t, p.InSync(t.Context()))
			if got := r.text(); got != noEntry {
				t.Errorf("a file with %q holds %s, want %s", text, got, noEntry)
			}
		}
	})

	t.Run("with a password that does not open", func(t *testing.T) {
		r := newRig(t)
		p := r.process()
		p.put(t, login("ghcr.io", Accepted), login("quay.io", Accepted))
		p.spoil(t, "ghcr.io")
		ok(t, p.Sync(t.Context()))
		if got := r.entries(); !maps.Equal(got, map[string]string{"quay.io": "pw of quay.io"}) {
			t.Errorf("the file holds %v, want quay.io alone", got)
		}
		if got := p.states(t); got["ghcr.io"] != Unreadable || got["quay.io"] != Accepted {
			t.Errorf("states %v, want ghcr.io unreadable", got)
		}
		if log := p.log.String(); !strings.Contains(log, "level=WARN") || !strings.Contains(log, "registry=ghcr.io") {
			t.Errorf("log %q, want a warning that names ghcr.io", log)
		}
	})
}

// Two processes, each with a connection of its own, work on one host. What the
// first has read when the other changes the rows never comes back.
func TestRegistrySyncRace(t *testing.T) {
	// meanwhile runs other once, as soon as p looks at a path of the host.
	meanwhile := func(p *process, other func()) {
		p.before = func(string) {
			p.before = nil
			other()
		}
	}
	ctx := t.Context()

	t.Run("a sign-in", func(t *testing.T) {
		r := newRig(t)
		a, b := r.process(), r.process()
		a.put(t, login("ghcr.io", Accepted))
		meanwhile(a, func() {
			b.put(t, login("quay.io", Accepted))
			ok(t, b.Sync(ctx))
		})
		ok(t, a.Sync(ctx))
		if got := r.entries(); got["quay.io"] == "" || got["ghcr.io"] == "" {
			t.Errorf("the file holds %v, want both sign-ins", got)
		}
	})

	t.Run("a sign-out", func(t *testing.T) {
		r := newRig(t)
		a, b := r.process(), r.process()
		a.put(t, login("ghcr.io", Accepted), login("quay.io", Accepted))
		ok(t, a.Sync(ctx))
		r.write("{}\n")
		meanwhile(a, func() { ok(t, b.Remove(ctx, "ghcr.io")) })
		ok(t, a.Sync(ctx))
		if got := r.entries(); !maps.Equal(got, map[string]string{"quay.io": "pw of quay.io"}) {
			t.Errorf("the file holds %v, want quay.io alone", got)
		}
	})

	t.Run("the last sign-out", func(t *testing.T) {
		r := newRig(t)
		a, b := r.process(), r.process()
		a.put(t, login("ghcr.io", Accepted))
		ok(t, a.Sync(ctx))
		r.write("{}\n")
		meanwhile(a, func() { ok(t, b.Remove(ctx, "ghcr.io")) })
		ok(t, a.Sync(ctx))
		if got := r.text(); got != noEntry {
			t.Errorf("the file holds %s, want no entry", got)
		}
	})

	t.Run("a sign-out while the file is written", func(t *testing.T) {
		r := newRig(t)
		a, b := r.process(), r.process()
		a.put(t, login("ghcr.io", Accepted), login("quay.io", Accepted))
		done := make(chan error, 1)
		looks := 0
		a.before = func(string) {
			if looks++; looks != 3 { // the first two choose what to do, the third is inside the transaction
				return
			}
			go func() { done <- b.Remove(ctx, "ghcr.io") }()
			time.Sleep(200 * time.Millisecond)
		}
		ok(t, a.Sync(ctx))
		ok(t, <-done)
		if got := r.entries(); looks != 3 || !maps.Equal(got, map[string]string{"quay.io": "pw of quay.io"}) {
			t.Errorf("after %d looks the file holds %v, want quay.io alone", looks, got)
		}
	})

	t.Run("a sign-out just before the file is written", func(t *testing.T) {
		r := newRig(t)
		a, b := r.process(), r.process()
		a.put(t, login("ghcr.io", Accepted), login("quay.io", Accepted))
		done := make(chan error, 1)
		a.files.before = map[string]func(){"WriteManaged": func() {
			go func() { done <- b.Remove(ctx, "ghcr.io") }()
			time.Sleep(200 * time.Millisecond)
		}}
		ok(t, a.Sync(ctx))
		ok(t, <-done)
		if got := r.entries(); !maps.Equal(got, map[string]string{"quay.io": "pw of quay.io"}) {
			t.Errorf("the file holds %v, want quay.io alone", got)
		}
	})

	// Who makes the directory waits for the database with its lock held.
	t.Run("a sign-out while the directory is made", func(t *testing.T) {
		r := newRig(t)
		p := r.process()
		p.put(t, login("ghcr.io", Accepted))
		made := make(chan error, 1)
		meanwhile(p, func() {
			go func() {
				limited, cancel := context.WithTimeout(ctx, 30*time.Second)
				defer cancel()
				made <- p.files.WriteManaged(limited, "docker", "", "config.json", []byte("{}\n"), 0o600, 0, 0)
			}()
			time.Sleep(200 * time.Millisecond)
		})
		ok(t, p.Remove(ctx, "ghcr.io"))
		if err := <-made; err != nil {
			t.Errorf("the first write into the directory: %v", err)
		}
	})

	t.Run("the directory", func(t *testing.T) {
		r := newRig(t)
		a, b := r.process(), r.process()
		a.put(t, login("ghcr.io", Accepted))
		a.files.before = map[string]func(){"MakeDir": func() { ok(t, b.Sync(ctx)) }}
		ok(t, a.Sync(ctx))
		if got := r.entries(); got["ghcr.io"] == "" {
			t.Errorf("the file holds %v, want the sign-in", got)
		}
	})
}

func TestRegistrySyncDirectory(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		r := newRig(t)
		p := r.process()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		ok(t, p.CheckDir(ctx))
		ok(t, p.Put(ctx, login("ghcr.io", Accepted)))
		if err := p.Sync(ctx); err != nil {
			t.Fatalf("the first sign-in on a host: %v", err)
		}
		ok(t, p.CheckDir(ctx))
		if got := r.entries(); got["ghcr.io"] == "" {
			t.Errorf("the file holds %v, want the sign-in", got)
		}
	})

	t.Run("somebody else's", func(t *testing.T) {
		r := newRig(t)
		p := r.process()
		r.write("{}")
		p.put(t, login("ghcr.io", Accepted))
		for what, err := range map[string]error{"CheckDir": p.CheckDir(t.Context()), "Sync": p.Sync(t.Context())} {
			e := errcode.From(err)
			if e.Code != errcode.DockerComposeUnavailable || !core.IsDefinite(err) ||
				e.Detail != "/var/lib/darkpanel/agent/docker-config exists and is not Darkpanel's; move it away" {
				t.Errorf("%s = %v, want a definite refusal that says what to do", what, err)
			}
		}
		const theirs = `{"auths":{"ghcr.io":{"auth":"eA=="}}}`
		r.write(theirs)
		ok(t, p.TakeBack(t.Context(), login("ghcr.io", Accepted), nil))
		p.put(t, login("ghcr.io", Accepted))
		ok(t, p.Remove(t.Context(), "ghcr.io"))
		if got := p.states(t); len(got) != 0 || r.text() != theirs {
			t.Errorf("rows %v, and the file of somebody else holds %s", got, r.text())
		}
	})
}

func TestRegistryFileFails(t *testing.T) {
	errDisk := errors.New("no space left on device")
	setup := func(t *testing.T) (*rig, *process) {
		r := newRig(t)
		p := r.process()
		p.put(t, login("ghcr.io", Accepted), login("quay.io", Accepted))
		ok(t, p.Sync(t.Context()))
		return r, p
	}
	refused := func(t *testing.T, err error) {
		t.Helper()
		if errcode.From(err).Code != errcode.DockerComposeUnavailable || !errors.Is(err, errDisk) || !core.IsDefinite(err) {
			t.Errorf("error %v, want docker.compose_unavailable with the cause", err)
		}
	}

	t.Run("a sign-out that cannot write", func(t *testing.T) {
		r, p := setup(t)
		p.files.fail = map[string]error{"WriteManaged": errDisk}
		ok(t, p.Remove(t.Context(), "ghcr.io"))
		if got := r.entries(); got != nil {
			t.Errorf("the file holds %v, want it deleted", got)
		}
		if got := p.states(t); len(got) != 1 || got["quay.io"] != Accepted {
			t.Errorf("rows %v, want quay.io alone", got)
		}
		p.files.fail = nil
		ok(t, p.Sync(t.Context()))
		if got := r.entries(); !maps.Equal(got, map[string]string{"quay.io": "pw of quay.io"}) {
			t.Errorf("the file holds %v after the next run, want quay.io back", got)
		}
	})

	t.Run("a sign-out of what is not in the file", func(t *testing.T) {
		r, p := setup(t)
		p.put(t, login(Hub, Refused))
		p.files.fail = map[string]error{"WriteManaged": errDisk}
		ok(t, p.Remove(t.Context(), Hub))
		if got := r.entries(); len(got) != 2 {
			t.Errorf("the file holds %v, want it left alone", got)
		}
	})

	t.Run("a sign-out that can do nothing", func(t *testing.T) {
		r, p := setup(t)
		p.files.fail = map[string]error{"WriteManaged": errDisk, "RemoveManaged": errDisk}
		refused(t, p.Remove(t.Context(), "ghcr.io"))
		refused(t, p.RemoveAll(t.Context()))
		if got := p.states(t); len(got) != 2 || len(r.entries()) != 2 {
			t.Errorf("rows %v and entries %v, want nothing changed", got, r.entries())
		}
	})

	t.Run("no directory", func(t *testing.T) {
		p := newRig(t).process()
		p.put(t, login("ghcr.io", Accepted))
		p.files.fail = map[string]error{"MakeDir": errDisk}
		refused(t, p.Sync(t.Context()))
	})
}

// A sign-in to ghcr.io that cannot be written for Compose fails, and the rows
// and the file are what they were before it.
func TestRegistryFileFailsTakeBack(t *testing.T) {
	errDisk := errors.New("no space left on device")
	const same = `"ghcr.io":{"auth":"YWNtZTpwdyBvZiBnaGNyLmlv"}` // of the sign-in itself
	former := login("ghcr.io", Refused)
	former.Password, former.Tag = "former", "t0"
	former.StateAt, former.AskedAt = rigStart.Add(-time.Hour), rigStart.Add(-time.Minute)

	for name, c := range map[string]struct {
		rows   []Login
		spoilt bool              // the stored password of ghcr.io does not open
		byHand string            // the file of root's
		want   map[string]string // the rows afterwards
		late   map[string]string // the file afterwards, when it did hold the sign-in for a moment
	}{
		"no file":                                      {want: map[string]string{}},
		"root's sign-in to another registry":           {byHand: `{"auths":{"quay.io":{"auth":"eA=="}}}`, want: map[string]string{}},
		"root's sign-in to the same one":               {byHand: `{"auths":{"ghcr.io":{"auth":"eA=="},"quay.io":{"auth":"eA=="}}}`, want: map[string]string{}},
		"root's sign-in with the same password":        {byHand: `{"auths":{` + same + `,"quay.io":{"auth":"eA=="}}}`, want: map[string]string{}},
		"root's with the same password, by docker":     {byHand: "{\n\t\"auths\": {\n\t\t" + same + "\n\t}\n}", want: map[string]string{}},
		"a sign-in to another registry":                {rows: []Login{login("quay.io", Accepted)}, want: map[string]string{"quay.io": Accepted}, late: map[string]string{"quay.io": "pw of quay.io"}},
		"a former sign-in":                             {rows: []Login{former}, want: map[string]string{"ghcr.io": Refused}, late: map[string]string{}},
		"a former sign-in that is unreadable":          {rows: []Login{former}, spoilt: true, want: map[string]string{}},
		"a former one that is unreadable, and quay.io": {rows: []Login{former, login("quay.io", Accepted)}, spoilt: true, want: map[string]string{"quay.io": Accepted}, late: map[string]string{"quay.io": "pw of quay.io"}},
	} {
		for how, fail := range map[string]func(p *process){
			"":                       func(p *process) { p.files.fail = map[string]error{"WriteManaged": errDisk} },
			", written all the same": func(p *process) { p.files.late = map[string]error{"WriteManaged": errDisk} },
		} {
			t.Run(name+how, func(t *testing.T) {
				r := newRig(t)
				p := r.process()
				ctx := t.Context()
				p.put(t, login("ghcr.io", Accepted)) // the directory is Darkpanel's
				ok(t, p.Sync(ctx))
				ok(t, p.Remove(ctx, "ghcr.io"))
				if c.byHand != "" {
					r.write(c.byHand)
				}
				p.put(t, c.rows...)
				if c.spoilt {
					p.spoil(t, "ghcr.io")
				}
				ok(t, p.Sync(ctx))
				before := r.text()
				found, err := p.Get(ctx, "ghcr.io")
				ok(t, err)

				l := login("ghcr.io", Accepted)
				p.put(t, l)
				fail(p)
				if err := p.Sync(ctx); errcode.From(err).Code != errcode.DockerComposeUnavailable || !errors.Is(err, errDisk) || !core.IsDefinite(err) {
					t.Fatalf("Sync = %v, want docker.compose_unavailable with the cause", err)
				}
				p.files.late = nil
				ended, cancel := context.WithCancel(ctx) // which may be why the Sync failed
				cancel()
				ok(t, p.TakeBack(ended, l, found))

				if got := p.states(t); !maps.Equal(got, c.want) {
					t.Errorf("rows %v, want %v", got, c.want)
				}
				if now, err := p.Get(ctx, "ghcr.io"); err != nil || c.want["ghcr.io"] != "" && *now != former {
					t.Errorf("the row is %+v, %v; want it as it was", now, err)
				}
				if how == "" && r.text() != before {
					t.Errorf("the file holds %s, want it as it was: %s", r.text(), before)
				}
				if how != "" && !maps.Equal(r.entries(), c.late) {
					t.Errorf("the file holds %v, want %v", r.entries(), c.late)
				}
			})
		}
	}

	t.Run("in place of an unreadable one whose password is still in the file", func(t *testing.T) {
		r := newRig(t)
		p := r.process()
		ctx := t.Context()
		p.put(t, login("ghcr.io", Accepted))
		ok(t, p.Sync(ctx))
		p.spoil(t, "ghcr.io")
		found, err := p.Get(ctx, "ghcr.io")
		ok(t, err)
		l := login("ghcr.io", Accepted)
		l.Password, l.Tag = "new", "t2"
		p.put(t, l)
		p.files.fail = map[string]error{"WriteManaged": errDisk}
		if err := p.Sync(ctx); !errors.Is(err, errDisk) {
			t.Fatalf("Sync = %v, want the failure", err)
		}
		ok(t, p.TakeBack(ctx, l, found))
		if got := p.states(t); len(got) != 0 || r.entries() != nil {
			t.Errorf("rows %v and entries %v, want neither", got, r.entries())
		}
	})

	t.Run("that was not even stored", func(t *testing.T) {
		p := newRig(t).process()
		ctx := t.Context()
		ok(t, p.TakeBack(ctx, login("ghcr.io", Accepted), nil))
		p.put(t, former)
		p.spoil(t, "ghcr.io")
		found, err := p.Get(ctx, "ghcr.io")
		ok(t, err)
		ok(t, p.TakeBack(ctx, login("ghcr.io", Accepted), found))
		if got := p.states(t); got["ghcr.io"] != Unreadable {
			t.Errorf("rows %v, want the one that is still there", got)
		}
	})

	t.Run("the row decides", func(t *testing.T) {
		r := newRig(t)
		p := r.process()
		ctx := t.Context()
		was, l := login("ghcr.io", Accepted), login("ghcr.io", Accepted)
		was.Password, was.Tag = "former", "t0"
		p.put(t, was)
		ok(t, p.Sync(ctx))
		p.put(t, l)
		ok(t, p.Sync(ctx)) // whose transaction, say, ended with an error
		p.files.fail = map[string]error{"WriteManaged": errDisk}
		ok(t, p.TakeBack(ctx, l, &was))
		if now, err := p.Get(ctx, "ghcr.io"); err != nil || *now != was {
			t.Errorf("the row is %+v, %v; want the former one", now, err)
		}
		if log := p.log.String(); !strings.Contains(log, "no space left on device") || strings.Contains(log, "former") || strings.Contains(log, "pw of") {
			t.Errorf("log %q, want why the file was not written", log)
		}
		p.files.fail = nil
		ok(t, p.Sync(ctx))
		if got := r.entries(); got["ghcr.io"] != "former" {
			t.Errorf("after the next run the file holds %v, want the former password", got)
		}
	})
}

// A process that is killed while it writes the file leaves another one with the
// same passwords. It goes with the next change, so none stays that no list shows.
func TestRegistryLeftovers(t *testing.T) {
	signOut := func(ctx context.Context, p *process) error { return p.Remove(ctx, "ghcr.io") }
	byHand := func(r *rig) { r.write(`{"auths":{"quay.io":{"auth":"YWNtZTp4"}}}`) }
	for name, c := range map[string]struct {
		rows []Login
		file func(r *rig) // nil leaves the one that Sync wrote
		do   func(ctx context.Context, p *process) error
		want map[string]string
	}{
		"a sign-in": {[]Login{login("ghcr.io", Accepted)}, nil, func(ctx context.Context, p *process) error {
			return errors.Join(p.Put(ctx, login("quay.io", Accepted)), p.Sync(ctx))
		}, map[string]string{"ghcr.io": "pw of ghcr.io", "quay.io": "pw of quay.io"}},
		"a sign-out":                   {[]Login{login("ghcr.io", Accepted), login("quay.io", Accepted)}, nil, signOut, map[string]string{"quay.io": "pw of quay.io"}},
		"a sign-out of a refused one":  {[]Login{login("ghcr.io", Refused), login("quay.io", Accepted)}, nil, signOut, map[string]string{"quay.io": "pw of quay.io"}},
		"a sign-out without the file":  {[]Login{login("ghcr.io", Accepted)}, func(r *rig) { ok(r.t, os.Remove(filepath.Join(r.dir, "config.json"))) }, signOut, nil},
		"a sign-out beside root's own": {[]Login{login("ghcr.io", Accepted)}, byHand, signOut, map[string]string{"quay.io": "x"}},
		"a sign-in taken back beside root's own": {[]Login{login("ghcr.io", Accepted)}, byHand, func(ctx context.Context, p *process) error {
			return p.TakeBack(ctx, login("ghcr.io", Accepted), nil)
		}, map[string]string{"quay.io": "x"}},
		"the end of Docker": {[]Login{login("ghcr.io", Accepted)}, nil, func(ctx context.Context, p *process) error { return p.RemoveAll(ctx) }, nil},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			p := r.process()
			p.put(t, c.rows...)
			ok(t, p.Sync(t.Context()))
			if c.file != nil {
				c.file(r)
			}
			left := filepath.Join(r.dir, ".config.json.darkpanel-0123456789abcdef")
			ok(t, os.WriteFile(left, []byte(`{"auths":{"ghcr.io":{"auth":"YWNtZTpwdyBvZiBnaGNyLmlv"}}}`), 0o600))
			ok(t, c.do(t.Context(), p))
			if _, err := os.Lstat(left); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the leftover is still there (%v)", err)
			}
			if got := r.entries(); !maps.Equal(got, c.want) || (got == nil) != (c.want == nil) {
				t.Errorf("the file holds %v, want %v", got, c.want)
			}
		})
	}

	t.Run("that cannot be cleared", func(t *testing.T) {
		r := newRig(t)
		p := r.process()
		p.put(t, login("ghcr.io", Accepted))
		ok(t, p.Sync(t.Context()))
		errIO := errors.New("input/output error")
		p.files.fail = map[string]error{"SweepManaged": errIO}
		if err := p.Remove(t.Context(), "ghcr.io"); errcode.From(err).Code != errcode.DockerComposeUnavailable || !errors.Is(err, errIO) || len(p.states(t)) != 1 {
			t.Errorf("Remove = %v with the rows %v, want an error and nothing changed", err, p.states(t))
		}
	})
}

func TestRegistryRemove(t *testing.T) {
	r := newRig(t)
	p := r.process()
	ctx := t.Context()
	ok(t, p.Remove(ctx, "ghcr.io"))
	ok(t, p.RemoveAll(ctx))
	p.put(t, login("ghcr.io", Accepted), login("quay.io", Accepted), login(Hub, Refused))
	ok(t, p.Remove(ctx, "ghcr.io")) // before anything wrote the file
	if got := r.entries(); got != nil {
		t.Errorf("a sign-out wrote %v", got)
	}
	ok(t, p.Sync(ctx))
	ok(t, p.Remove(ctx, "quay.io"))
	if got := r.entries(); got == nil || len(got) != 0 {
		t.Errorf("the file holds %v, want no entry beside a refused sign-in", got)
	}
	ok(t, p.Remove(ctx, Hub))
	if got := r.entries(); len(got) != 0 || len(p.states(t)) != 0 {
		t.Errorf("after the last sign-out the file holds %v and the rows %v", got, p.states(t))
	}

	// Whatever became of the file, the password goes from it.
	for what, text := range map[string]string{
		"is no JSON any more":   `{"auths":{"ghcr.io":{"auth":"YWNtZTpwdyBvZiBnaGNyLmlv"}}`,
		"has the entry by hand": `{"auths":{"https://ghcr.io/v2/":{"auth":"eA=="},"quay.io":{"auth":"eA=="}}}`,
	} {
		p.put(t, login("ghcr.io", Accepted))
		r.write(text)
		ok(t, p.Remove(ctx, "ghcr.io"))
		if got := r.entries(); got != nil {
			t.Errorf("a file that %s holds %v after the sign-out", what, got)
		}
	}

	// Root's own entries are no sign-in of Darkpanel's.
	r.write(`{"auths":{"quay.io":{"auth":"eA=="}}}`)
	ok(t, p.RemoveAll(ctx))
	if _, err := os.Lstat(filepath.Join(r.dir, "config.json")); err != nil {
		t.Errorf("RemoveAll without a sign-in took root's file: %v", err)
	}
	p.put(t, login("ghcr.io", Accepted), login("quay.io", Accepted))
	ok(t, p.Sync(ctx))
	ok(t, p.RemoveAll(ctx))
	if got := r.entries(); got != nil || len(p.states(t)) != 0 {
		t.Errorf("after RemoveAll the file holds %v and the rows %v", got, p.states(t))
	}
}

func TestRegistryByHand(t *testing.T) {
	r := newRig(t)
	p := r.process()
	byHand := func(settings ...string) []string {
		t.Helper()
		got, others, err := p.ByHand(t.Context())
		ok(t, err)
		if !slices.Equal(others, settings) {
			t.Errorf("other settings %q, want %q", others, settings)
		}
		return got
	}
	if got := byHand(); got != nil {
		t.Errorf("without a file: %q", got)
	}
	r.write("{")
	if got := byHand(); got != nil {
		t.Errorf("of a file that is no JSON: %q", got)
	}
	r.write(`{"psFormat":"x","Auths":{"quay.io":{}},"proxies":{"default":{"httpProxy":"http://proxy.lan:3128"}}}`)
	if got, want := byHand("proxies", "psFormat"), []string{"quay.io"}; !slices.Equal(got, want) {
		t.Errorf("entries of %q beside other settings, want %q", got, want)
	}
	r.write(`{"auths":{"https://index.docker.io/v1/":{},"https://index.docker.io/v1/access-token":{"auth":"eA=="},"quay.io":{"auth":"eA=="},` +
		`"https://ghcr.io/v2/":{"auth":"eA=="},"https://me:s3cret@registry.example.com:5000/":{"auth":"eA=="},"intranet":{"auth":"eA=="}}}`)
	if got, want := byHand(), []string{Hub, "ghcr.io", "intranet", "quay.io", "registry.example.com:5000"}; !slices.Equal(got, want) {
		t.Errorf("entries of %q, want %q", got, want)
	}
	p.put(t, login("ghcr.io", Accepted), login(Hub, Refused))
	if got, want := byHand(), []string{"intranet", "quay.io", "registry.example.com:5000"}; !slices.Equal(got, want) {
		t.Errorf("entries of %q beside two sign-ins, want %q", got, want)
	}
}
