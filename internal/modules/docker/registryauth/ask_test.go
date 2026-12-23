package registryauth

import (
	"context"
	"errors"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

func TestRegistryAsk(t *testing.T) {
	refusal := &dockerapi.APIError{StatusCode: 500, Message: `Get "https://ghcr.io/v2/": denied: denied`}
	locked := &dockerapi.APIError{StatusCode: 500, Message: "toomanyrequests: too many failed login attempts for username or IP address"}
	proxy := &dockerapi.APIError{StatusCode: 500, Message: `Get "https://ghcr.io/v2/": Forbidden`}
	const wait = 15 * time.Minute
	asked, later := rigStart.Add(-48*time.Hour), rigStart.Add(time.Hour)

	for name, c := range map[string]struct {
		state    string
		answer   error
		want     error  // of the call
		now      string // the state afterwards
		stateAt  time.Time
		usable   time.Time
		inFile   bool
		due, log bool
	}{
		"an accepted one is accepted":         {Accepted, nil, nil, Accepted, later, asked, true, false, false},
		"an accepted one is refused":          {Accepted, refusal, errRefused, Refused, later, asked, false, false, true},
		"an accepted one is locked out":       {Accepted, locked, errRefused, Refused, later, asked, false, false, true},
		"a proxy answers for an accepted one": {Accepted, proxy, proxy, Accepted, asked, asked, true, false, false},
		"a refused one is accepted":           {Refused, nil, nil, Accepted, later, later, true, true, true},
		"a refused one is refused":            {Refused, refusal, errRefused, Refused, later, asked, false, false, false},
		"a proxy answers for a refused one":   {Refused, proxy, proxy, Refused, asked, asked, false, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			p := r.process()
			ctx := t.Context()
			p.put(t, login("ghcr.io", c.state), login("quay.io", Accepted))
			ok(t, p.Sync(ctx))
			p.exec(t, "INSERT INTO docker_image_checks (ref, status, checked_at) VALUES ('ghcr.io/acme/app:1', 'unknown', ?)", stamp(rigStart))
			r.clock.Advance(time.Hour)
			p.engine.answer = func(ctx context.Context, _ dockerapi.RegistryAuth) error {
				if at, limited := ctx.Deadline(); !limited || time.Until(at) > 10*time.Second {
					t.Errorf("the registry has until %v, %t; want 10 seconds", at, limited)
				}
				return c.answer
			}
			before, err := p.Get(ctx, "ghcr.io")
			ok(t, err)

			if err := p.askAbout(ctx, *before, askAgain); !errors.Is(err, c.want) || (err == nil) != (c.want == nil) {
				t.Errorf("askAbout = %v, want %v", err, c.want)
			}
			if a := p.engine.asked; len(a) != 1 || a[0].Username != "acme" || a[0].Password != "pw of ghcr.io" || a[0].ServerAddress != "ghcr.io" {
				t.Errorf("the registry was asked about %d sign-ins, want the stored one once", len(a))
			}
			want := login("ghcr.io", c.now)
			want.StateAt, want.AskedAt, want.UsableSince = c.stateAt, later, c.usable
			if got, err := p.Get(ctx, "ghcr.io"); err != nil || *got != want {
				t.Errorf("the row is %+v, %v; want %+v", *got, err, want)
			}
			if got := r.entries(); (got["ghcr.io"] != "") != c.inFile || got["quay.io"] == "" {
				t.Errorf("the file holds %v, want ghcr.io in it: %t", got, c.inFile)
			}
			var retry string
			ok(t, p.env.DB.Read().QueryRow("SELECT retry_after FROM docker_image_checks").Scan(&retry))
			if (retry != "") != c.due {
				t.Errorf("the image is due %q, want it due: %t", retry, c.due)
			}
			if log := p.log.String(); (log != "") != c.log || strings.Contains(log, "pw of") || strings.Contains(log, "denied") {
				t.Errorf("log %q, want a line: %t", log, c.log)
			}

			// A refused one waits for the next question, an accepted one does not.
			after, err := p.Get(ctx, "ghcr.io")
			ok(t, err)
			questions := 1
			for _, passed := range []time.Duration{wait - time.Nanosecond, time.Nanosecond} {
				r.clock.Advance(passed)
				err := p.askAbout(ctx, *after, askAgain)
				if c.now == Accepted || passed == time.Nanosecond {
					questions++
				} else if !errors.Is(err, errRefused) {
					t.Errorf("within the wait: %v, want the sign-in still refused", err)
				}
				if len(p.engine.asked) != questions {
					t.Errorf("%d questions, want %d", len(p.engine.asked), questions)
				}
			}
		})
	}
}

// What a registry that takes anything says of a sign-in is not worth storing.
func TestRegistryAskUnchecked(t *testing.T) {
	p := newRig(t).process()
	l := login("ghcr.io", Unchecked)
	p.put(t, l)
	ok(t, p.askAbout(t.Context(), l, 0))
	if got, err := p.Get(t.Context(), "ghcr.io"); err != nil || *got != l || len(p.engine.asked) != 0 {
		t.Errorf("after %d questions the row is %+v, %v; want none and %+v", len(p.engine.asked), got, err, l)
	}
}

// Nobody has the password of an unreadable one any more, so there is nothing to
// ask about.
func TestRegistryAskUnreadable(t *testing.T) {
	for _, stored := range []string{Accepted, Unchecked, Refused} {
		p := newRig(t).process()
		ctx := t.Context()
		p.put(t, login("ghcr.io", stored))
		p.spoil(t, "ghcr.io")
		l, err := p.Get(ctx, "ghcr.io")
		ok(t, err)
		if err := p.askAbout(ctx, *l, 0); !errors.Is(err, errUnreadable) || len(p.engine.asked) != 0 {
			t.Errorf("askAbout = %v after %d questions, want errUnreadable without one", err, len(p.engine.asked))
		}
		var state, asked string
		ok(t, p.env.DB.Read().QueryRow("SELECT state, asked_at FROM docker_registry_logins").Scan(&state, &asked))
		if state != stored || asked != stamp(l.AskedAt) {
			t.Errorf("the row is %s, asked about at %s; want it as it was, %s at %s", state, asked, stored, stamp(l.AskedAt))
		}
	}
}

// However many processes come across a refused sign-in, its registry is asked
// about it once.
func TestRegistryAskOnce(t *testing.T) {
	r := newRig(t)
	a, b := r.process(), r.process()
	ctx := t.Context()
	a.put(t, login(Hub, Refused))
	stale, err := b.Get(ctx, Hub)
	ok(t, err)
	a.engine.answer = func(ctx context.Context, _ dockerapi.RegistryAuth) error {
		if err := b.askAbout(ctx, *stale, 0); !errors.Is(err, errRefused) {
			t.Errorf("the second process: %v, want the sign-in still refused", err)
		}
		return nil
	}
	ok(t, a.askAbout(ctx, *stale, 0))
	if len(a.engine.asked) != 1 || len(b.engine.asked) != 0 {
		t.Errorf("%d and %d questions, want one of the first process", len(a.engine.asked), len(b.engine.asked))
	}
	if got := a.engine.asked[0].ServerAddress; got != hubKey {
		t.Errorf("Docker Hub is asked as %q, want %s", got, hubKey)
	}
	// Now that it is accepted again, what the second one read is old.
	ok(t, b.askAbout(ctx, *stale, 0))
}

// An answer about a password that was replaced or removed meanwhile says
// nothing about what is stored now.
func TestRegistryAskLateAnswer(t *testing.T) {
	refusal := &dockerapi.APIError{StatusCode: 401, Message: "unauthorized"}
	for name, meanwhile := range map[string]func(t *testing.T, p *process) map[string]string{
		"a new sign-in": func(t *testing.T, p *process) map[string]string {
			l := login("ghcr.io", Accepted)
			l.Password, l.Tag = "another", "t2"
			p.put(t, l)
			ok(t, p.Sync(t.Context()))
			return map[string]string{"ghcr.io": Accepted}
		},
		"a sign-out": func(t *testing.T, p *process) map[string]string {
			ok(t, p.Remove(t.Context(), "ghcr.io"))
			return map[string]string{}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			p, other := r.process(), r.process()
			p.put(t, login("ghcr.io", Accepted))
			ok(t, p.Sync(t.Context()))
			l, err := p.Get(t.Context(), "ghcr.io")
			ok(t, err)
			var want map[string]string
			p.engine.answer = func(context.Context, dockerapi.RegistryAuth) error {
				want = meanwhile(t, other)
				return refusal
			}
			if err := p.askAbout(t.Context(), *l, 0); !errors.Is(err, errRefused) {
				t.Errorf("askAbout = %v, want the old sign-in refused", err)
			}
			if got := p.states(t); !maps.Equal(got, want) || len(r.entries()) != len(want) {
				t.Errorf("states %v with %d entries, want %v", got, len(r.entries()), want)
			}
			if err := p.askAbout(t.Context(), *l, 0); !errors.Is(err, errRefused) || len(p.engine.asked) != 1 {
				t.Errorf("once more about the old sign-in: %v after %d questions, want it refused without another", err, len(p.engine.asked))
			}
		})
	}
}

// The next Compose run writes the file, or says why it cannot.
func TestRegistryAskFileFails(t *testing.T) {
	r := newRig(t)
	p := r.process()
	p.put(t, login("ghcr.io", Accepted))
	ok(t, p.Sync(t.Context()))
	p.files.fail = map[string]error{"WriteManaged": errors.New("no space left on device")}
	p.engine.answer = func(context.Context, dockerapi.RegistryAuth) error {
		return &dockerapi.APIError{StatusCode: 401, Message: "unauthorized: pw of ghcr.io"}
	}
	if err := p.askAbout(t.Context(), login("ghcr.io", Accepted), askAgain); !errors.Is(err, errRefused) {
		t.Errorf("askAbout = %v, want the refusal", err)
	}
	if got := p.states(t); got["ghcr.io"] != Refused || len(r.entries()) != 1 {
		t.Errorf("states %v with %d entries, want it refused and the file as it was", got, len(r.entries()))
	}
	if log := p.log.String(); !strings.Contains(log, "no space left on device") || strings.Contains(log, "pw of") {
		t.Errorf("log %q, want why the file was not written", log)
	}
}
