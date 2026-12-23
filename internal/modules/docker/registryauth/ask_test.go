package registryauth

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/docker/imagecheck"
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

// A registry that takes any password says nothing by a yes. A refusal shows that
// it does look at them.
func TestRegistryAskUnchecked(t *testing.T) {
	refusal := &dockerapi.APIError{StatusCode: 401, Message: "unauthorized"}
	proxy := &dockerapi.APIError{StatusCode: 500, Message: `Get "https://ghcr.io/v2/": Forbidden`}
	for name, c := range map[string]struct {
		answer, want error
		now          string
	}{
		"taken": {nil, nil, Unchecked}, "refused": {refusal, errRefused, Refused}, "no verdict": {proxy, proxy, Unchecked},
	} {
		r := newRig(t)
		p := r.process()
		l := login("ghcr.io", Unchecked)
		p.put(t, l)
		ok(t, p.Sync(t.Context()))
		p.engine.answer = func(context.Context, dockerapi.RegistryAuth) error { return c.answer }
		if err := p.askAbout(t.Context(), l, 0); !errors.Is(err, c.want) || (err == nil) != (c.want == nil) || len(p.engine.asked) != 1 {
			t.Errorf("%s: askAbout = %v after %d questions, want %v after one", name, err, len(p.engine.asked), c.want)
		}
		if got := p.states(t)["ghcr.io"]; got != c.now || (len(r.entries()) == 1) != (c.now == Unchecked) {
			t.Errorf("%s: it is %s with %d entries, want %s", name, got, len(r.entries()), c.now)
		}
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

// What becomes of a request for an image, by what is stored and by what the
// registry says of the image and of the sign-in.
func TestRegistryRequest(t *testing.T) {
	const (
		ref  = "ghcr.io/acme/app:1"
		tab  = " under Registries on the host's Docker tab"
		who  = "ghcr.io refused ghcr.io/acme/app:1: "
		lost = "it no longer accepts the sign-in stored on this host; an admin can replace it" + tab + ", and Check now there asks ghcr.io again"
	)
	// It repeats the password each time.
	says := func(status int, message string) error {
		return &dockerapi.APIError{StatusCode: status, Message: message + " pw of ghcr.io"}
	}
	refusal := says(500, `Head "https://ghcr.io/v2/acme/app/manifests/1": denied:`)
	wrong := says(500, `Get "https://ghcr.io/v2/": unauthorized: incorrect username or password`)
	locked := says(429, "toomanyrequests: too many failed login attempts for username or IP address")
	proxy := says(500, `Get "https://ghcr.io/v2/": Forbidden`)
	const long, short = 48 * time.Hour, time.Minute
	const auth, none = "pw of ghcr.io", ""

	type answers map[string]error // to a request, by the password it was made with
	for name, c := range map[string]struct {
		state     string // "" is no sign-in
		asked     time.Duration
		image     answers
		signIn    error
		requests  []string
		questions int
		now       string
		code      errcode.Code // "" is no error
		reason    string
		text      string
	}{
		"nothing stored, a public image":     {"", long, answers{}, nil, []string{none}, 0, "", "", "", ""},
		"nothing stored, a private image":    {"", long, answers{none: refusal}, nil, []string{none}, 0, "", errcode.DockerRegistryRefused, imagecheck.ReasonSignIn, who + "it asks for a sign-in, or has no such image; an admin can sign in" + tab},
		"accepted":                           {Accepted, long, answers{none: refusal}, nil, []string{auth}, 0, Accepted, "", "", ""},
		"accepted, but not for this image":   {Accepted, long, answers{auth: refusal}, nil, []string{auth}, 1, Accepted, errcode.DockerRegistryRefused, imagecheck.ReasonNoAccess, who + "the stored sign-in may not read it, or there is no such image; a token may lack the permission; an admin can replace the sign-in" + tab},
		"no longer accepted, public":         {Accepted, long, answers{auth: wrong}, wrong, []string{auth, none}, 1, Refused, "", "", ""},
		"no longer accepted, private":        {Accepted, long, answers{auth: wrong, none: refusal}, wrong, []string{auth, none}, 1, Refused, errcode.DockerRegistryRefused, imagecheck.ReasonSignInRefused, who + lost},
		"locked out":                         {Accepted, long, answers{auth: locked}, locked, []string{auth, none}, 1, Refused, "", "", ""},
		"locked out of this request only":    {Accepted, long, answers{auth: locked}, nil, []string{auth}, 1, Accepted, errcode.DockerRegistryUnreachable, imagecheck.ReasonRateLimited, "ghcr.io has locked this user or this host's address out for some minutes after too many wrong sign-ins; try again later"},
		"accepted, and a proxy in between":   {Accepted, long, answers{auth: refusal}, proxy, []string{auth}, 1, Accepted, errcode.DockerRegistryUnreachable, imagecheck.ReasonUnreachable, "a proxy or firewall between this host and ghcr.io refused the request; check the proxy that Docker uses on this host"},
		"refused, public":                    {Refused, long, answers{auth: wrong}, wrong, []string{none}, 0, Refused, "", "", ""},
		"refused, private":                   {Refused, long, answers{auth: wrong, none: refusal}, wrong, []string{none}, 1, Refused, errcode.DockerRegistryRefused, imagecheck.ReasonSignInRefused, who + lost},
		"refused a minute ago":               {Refused, short, answers{none: refusal}, nil, []string{none}, 0, Refused, errcode.DockerRegistryRefused, imagecheck.ReasonSignInRefused, who + lost},
		"refused, and accepted again":        {Refused, long, answers{none: refusal}, nil, []string{none, auth}, 1, Accepted, "", "", ""},
		"accepted again, not for this image": {Refused, long, answers{none: refusal, auth: refusal}, nil, []string{none, auth}, 1, Accepted, errcode.DockerRegistryRefused, imagecheck.ReasonNoAccess, who + "the stored sign-in may not read it, or there is no such image; a token may lack the permission; an admin can replace the sign-in" + tab},
		"unchecked":                          {Unchecked, long, answers{none: refusal}, nil, []string{auth}, 0, Unchecked, "", "", ""},
		"unchecked, but not for this image":  {Unchecked, long, answers{auth: refusal}, nil, []string{auth}, 1, Unchecked, errcode.DockerRegistryRefused, imagecheck.ReasonNoAccess, who + "the stored sign-in may not read it or its password is wrong, or there is no such image; a token may lack the permission; an admin can replace the sign-in" + tab},
		"unchecked, public":                  {Unchecked, long, answers{auth: refusal}, wrong, []string{auth, none}, 1, Refused, "", "", ""},
		"unreadable, public":                 {Unreadable, long, answers{}, nil, []string{none}, 0, Unreadable, "", "", ""},
		"unreadable, private":                {Unreadable, long, answers{none: refusal}, nil, []string{none}, 0, Unreadable, errcode.DockerRegistryRefused, imagecheck.ReasonSignIn, who + "the sign-in stored on this host cannot be read; an admin can sign in again" + tab},
		"no such image":                      {Accepted, long, answers{auth: says(404, "manifest unknown")}, nil, []string{auth}, 0, Accepted, errcode.NotFound, imagecheck.ReasonNotFound, "ghcr.io has no image ghcr.io/acme/app:1"},
		"a rate limit":                       {Accepted, long, answers{auth: says(429, "toomanyrequests")}, nil, []string{auth}, 0, Accepted, errcode.DockerRegistryUnreachable, imagecheck.ReasonRateLimited, "ghcr.io takes no more requests for now; try again later"},
		"the disk is full":                   {Accepted, long, answers{auth: says(500, "write /var/lib/docker/tmp/x: no space left on device")}, nil, []string{auth}, 0, Accepted, errcode.DockerPullFailed, imagecheck.ReasonUnreachable, "the disk of this host is full, so Docker could not store ghcr.io/acme/app:1"},
		"another platform":                   {Accepted, long, answers{auth: says(404, "no matching manifest for linux/arm64/v8 in the manifest list entries: no match for platform in manifest: not found")}, nil, []string{auth}, 0, Accepted, errcode.DockerPullFailed, imagecheck.ReasonNotFound, "ghcr.io has ghcr.io/acme/app:1, but not for this host's platform"},
		"a failure of the host":              {Accepted, long, answers{auth: says(500, "mkdir /var/lib/docker/overlay2/x: read-only file system")}, nil, []string{auth}, 0, Accepted, errcode.DockerPullFailed, imagecheck.ReasonUnreachable, "Docker could not pull ghcr.io/acme/app:1; the agent's log has its answer"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			p := r.process()
			at := rigStart.Add(-c.asked)
			if c.state != "" {
				l := login("ghcr.io", c.state)
				l.StateAt, l.AskedAt = at, at
				if c.state == Unreadable {
					l.State = Accepted
				}
				p.put(t, l)
				if c.state == Unreadable {
					p.spoil(t, "ghcr.io")
				}
			}
			p.put(t, login("quay.io", Accepted))
			p.engine.answer = func(context.Context, dockerapi.RegistryAuth) error { return c.signIn }
			var requests []string
			err := p.Ask(t.Context(), ref, func(auth dockerapi.RegistryAuth) error {
				if auth != (dockerapi.RegistryAuth{}) && (auth.Username != "acme" || auth.ServerAddress != "ghcr.io") {
					t.Errorf("a request was made as %s at %s", auth.Username, auth.ServerAddress)
				}
				requests = append(requests, auth.Password)
				return c.image[auth.Password]
			})
			if c.code == "" {
				if err != nil {
					t.Errorf("Ask = %v, want the image", err)
				}
			} else if e := errcode.From(err); e.Code != c.code || e.Detail != c.text || imagecheck.ReasonOf(err) != c.reason {
				t.Errorf("Ask = %s %q (%s)\nwant %s %q (%s)", e.Code, e.Detail, imagecheck.ReasonOf(err), c.code, c.text, c.reason)
			}
			if err != nil && strings.Contains(err.Error(), "pw of") || strings.Contains(p.log.String(), "pw of") {
				t.Errorf("the password is in the error %v or in the log %s", err, p.log)
			}
			if !slices.Equal(requests, c.requests) || len(p.engine.asked) != c.questions || p.states(t)["ghcr.io"] != c.now {
				t.Errorf("requests with %q, %d questions about the sign-in, which is now %q; want %q, %d and %q",
					requests, len(p.engine.asked), p.states(t)["ghcr.io"], c.requests, c.questions, c.now)
			}
			// A use that worked says that the registry takes the sign-in.
			l, getErr := p.Get(t.Context(), "ghcr.io")
			ok(t, getErr)
			moved := err == nil && c.requests[len(c.requests)-1] == auth || c.questions > 0 && (c.now == Accepted && c.signIn == nil || c.now == Refused)
			if l != nil && l.StateAt.Equal(rigStart) != moved {
				t.Errorf("the registry's last verdict is of %v, want it new: %t", l.StateAt, moved)
			}
		})
	}
}

// Docker looks a sign-in up by the name that the image has, and Darkpanel stores
// one to a large registry without its port.
func TestRegistryRequestUnderAnotherName(t *testing.T) {
	const asks = " refused it: it asks for a sign-in, or has no such image; "
	for registry, step := range map[string]string{
		"ghcr.io:443":              "no sign-in reaches it under this name: write ghcr.io in place of ghcr.io:443",
		"registry.example.com:443": "an admin can sign in under Registries on the host's Docker tab",
	} {
		p := newRig(t).process()
		p.put(t, login("ghcr.io", Accepted))
		ref := registry + "/acme/app:1"
		err := p.Ask(t.Context(), ref, func(auth dockerapi.RegistryAuth) error {
			if auth != (dockerapi.RegistryAuth{}) {
				t.Errorf("%s was asked for with the sign-in to %s", ref, auth.ServerAddress)
			}
			return &dockerapi.APIError{StatusCode: 403, Message: "denied"}
		})
		if got, want := errcode.From(err).Detail, registry+strings.Replace(asks, "it", ref, 1)+step; got != want {
			t.Errorf("%s:\n got %q\nwant %q", ref, got, want)
		}
	}
}

// A sign-in that is made while a request is on its way is used for the same
// request.
func TestRegistryRequestSignInMeanwhile(t *testing.T) {
	for name, before := range map[string][]Login{"none before": nil, "a refused one before": {login("ghcr.io", Refused)}} {
		r := newRig(t)
		p := r.process()
		p.put(t, before...)
		var requests []string
		if err := p.Ask(t.Context(), "ghcr.io/acme/app:1", func(auth dockerapi.RegistryAuth) error {
			requests = append(requests, auth.Password)
			if auth.Password == "newer" {
				return nil
			}
			l := login("ghcr.io", Accepted)
			l.Password, l.Tag = "newer", "t2"
			r.process().put(t, l)
			return &dockerapi.APIError{StatusCode: 403, Message: "denied"}
		}); err != nil || !slices.Equal(requests, []string{"", "newer"}) || len(p.engine.asked) != 0 {
			t.Errorf("%s: %v after requests with %q and %d questions, want one more request with the new sign-in", name, err, requests, len(p.engine.asked))
		}
	}
}

// An action makes many requests: it notes one use, and asks about a sign-in once
// however many images the registry refuses.
func TestRegistryRequestMany(t *testing.T) {
	r := newRig(t)
	p := r.process()
	p.put(t, login("ghcr.io", Accepted))
	refusal := &dockerapi.APIError{StatusCode: 403, Message: "denied"}
	for _, image := range []string{"a", "b", "c"} {
		ok(t, p.Ask(t.Context(), "ghcr.io/acme/"+image, func(dockerapi.RegistryAuth) error { return nil }))
		r.clock.Advance(time.Second)
		if err := p.Ask(t.Context(), "ghcr.io/other/"+image, func(dockerapi.RegistryAuth) error { return refusal }); imagecheck.ReasonOf(err) != imagecheck.ReasonNoAccess {
			t.Errorf("%s: %v, want %s", image, err, imagecheck.ReasonNoAccess)
		}
	}
	l, err := p.Get(t.Context(), "ghcr.io")
	ok(t, err)
	if len(p.engine.asked) != 1 || !l.StateAt.Equal(rigStart.Add(time.Second)) {
		t.Errorf("%d questions, the last verdict at %v; want the one question at %v", len(p.engine.asked), l.StateAt, rigStart.Add(time.Second))
	}
}

// Neither the Engine's end nor that of the caller is a registry's answer.
func TestRegistryRequestCutOff(t *testing.T) {
	p := newRig(t).process()
	p.put(t, login("ghcr.io", Accepted))
	gone := &unavailableError{}
	if err := p.Ask(t.Context(), "ghcr.io/acme/app", func(dockerapi.RegistryAuth) error { return gone }); !errors.Is(err, dockerapi.ErrUnavailable) {
		t.Errorf("without the Engine: %v", err)
	}
	for _, during := range []string{"the request", "the question"} {
		ctx, cancel := context.WithCancel(t.Context())
		p.engine.answer = func(context.Context, dockerapi.RegistryAuth) error { cancel(); return context.Canceled }
		err := p.Ask(ctx, "ghcr.io/acme/app", func(dockerapi.RegistryAuth) error {
			if during == "the request" {
				cancel()
			}
			return &dockerapi.APIError{StatusCode: 403, Message: "denied"}
		})
		if !errors.Is(err, context.Canceled) {
			t.Errorf("an end during %s: %v, want %v", during, err, context.Canceled)
		}
		cancel()
	}
	if got := p.states(t)["ghcr.io"]; got != Accepted {
		t.Errorf("the sign-in is %s, want it as it was", got)
	}
}

type unavailableError struct{}

func (*unavailableError) Error() string { return "no socket" }
func (*unavailableError) Unwrap() error { return dockerapi.ErrUnavailable }

// An image check asks about the refused sign-ins first: in the check of every
// day after most of a day, in one that somebody asked for after a quarter of an
// hour.
func TestRegistryRecheck(t *testing.T) {
	refusal := &dockerapi.APIError{StatusCode: 401, Message: "unauthorized"}
	for name, c := range map[string]struct {
		force bool
		wait  time.Duration
	}{"every day": {false, 23 * time.Hour}, "forced": {true, 15 * time.Minute}} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			first := r.process()
			at := func(registry, state string) Login {
				l := login(registry, state)
				l.AskedAt = rigStart
				return l
			}
			first.put(t, at("a.example", Refused), at("b.example", Refused), at("ghcr.io", Accepted), at("quay.io", Unchecked), at("z.example", Refused))
			first.spoil(t, "z.example")
			// Each is an action of its own.
			check := func() *process {
				p := r.process()
				p.engine.answer = func(context.Context, dockerapi.RegistryAuth) error { return refusal }
				ok(t, p.Recheck(t.Context(), c.force))
				return p
			}
			r.clock.Advance(c.wait - time.Nanosecond)
			p := check()
			if err := p.Ask(t.Context(), "a.example/app", func(dockerapi.RegistryAuth) error { return refusal }); imagecheck.ReasonOf(err) != imagecheck.ReasonSignInRefused {
				t.Errorf("a request in this check: %v", err)
			}
			if n := len(p.engine.asked); n != 0 {
				t.Errorf("%v later: %d questions, want none", c.wait-time.Nanosecond, n)
			}
			r.clock.Advance(time.Nanosecond)
			var asked []string
			for _, a := range check().engine.asked {
				asked = append(asked, a.ServerAddress)
			}
			slices.Sort(asked)
			if !slices.Equal(asked, []string{"a.example", "b.example"}) {
				t.Errorf("%v later: asked %q, want the refused ones", c.wait, asked)
			}
			if n := len(check().engine.asked); n != 0 {
				t.Errorf("right after that: %d questions, want none", n)
			}
		})
	}
}

// Registries that hang do not hold a check up one after the other.
func TestRegistryRecheckTogether(t *testing.T) {
	r := newRig(t)
	p := r.process()
	for _, registry := range []string{"a.example", "b.example", "c.example"} {
		p.put(t, login(registry, Refused))
	}
	all := make(chan struct{}, 3)
	p.engine.answer = func(ctx context.Context, _ dockerapi.RegistryAuth) error {
		all <- struct{}{}
		for len(all) < cap(all) {
			if ctx.Err() != nil {
				t.Error("a registry was not asked while another had not answered")
				return ctx.Err()
			}
			time.Sleep(time.Millisecond)
		}
		return nil
	}
	ok(t, p.Recheck(t.Context(), true))
	if got := p.states(t); got["a.example"] != Accepted || got["b.example"] != Accepted || got["c.example"] != Accepted {
		t.Errorf("states %v, want them accepted", got)
	}
}
