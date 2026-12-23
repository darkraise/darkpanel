package registryauth

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// What Compose 5.6, 2.35 and 2.24 write to stderr, as recorded with Docker 29.9
// and registries whose names are changed, of a project whose services have these
// images.
var (
	composeImages = map[string]string{"web": "r1.example/acme/private-app:1", "worker": "r1.example/acme/private-app:1",
		"db": "r2.example:5000/acme/private-db", "cache": "r3.example/acme/cache:1"}

	compose5Denied = ` Image r3.example/acme/cache:1 Pulling 
 Image r2.example:5000/acme/private-db Pulling 
 Image r1.example/acme/private-app:1 Pulling 
 Image r2.example:5000/acme/private-db Error failed to resolve reference "r2.example:5000/acme/private-db:latest": pull access denied, repository does not exist or may require authorization: authorization failed: no basic auth credentials
 Image r3.example/acme/cache:1 Interrupted 
 Image r1.example/acme/private-app:1 Interrupted 
Error response from daemon: failed to resolve reference "r2.example:5000/acme/private-db:latest": pull access denied, repository does not exist or may require authorization: authorization failed: no basic auth credentials
Error response from daemon: failed to resolve reference "r2.example:5000/acme/private-db:latest": pull access denied, repository does not exist or may require authorization: authorization failed: no basic auth credentials
`
	compose5Up = ` Image r1.example/acme/private-app:1 Pulling 
 Image r3.example/acme/cache:1 Pulling 
 Image r1.example/acme/private-app:1 Error unknown: failed to resolve reference "r1.example/acme/private-app:1": unexpected status from HEAD request to https://r1.example/v2/acme/private-app/manifests/1: 401 Unauthorized
 Image r3.example/acme/cache:1 Interrupted 
Error response from daemon: unknown: failed to resolve reference "r1.example/acme/private-app:1": unexpected status from HEAD request to https://r1.example/v2/acme/private-app/manifests/1: 401 Unauthorized
Error response from daemon: No such image: r3.example/acme/cache:1
`
	compose5Wrong = ` Image r3.example/acme/cache:1 Pulling 
 Image r2.example:5000/acme/private-db Pulling 
 Image r1.example/acme/private-app:1 Pulling 
 Image r3.example/acme/cache:1 Error error from registry: incorrect username or password
 Image r1.example/acme/private-app:1 Interrupted 
 Image r2.example:5000/acme/private-db Interrupted 
Error response from daemon: error from registry: incorrect username or password
Error response from daemon: error from registry: incorrect username or password
`
	compose235Denied = ` web Skipped - Image is already being pulled by worker 
 worker Pulling 
 cache Pulling 
 db Pulling 
 db Error failed to resolve reference "r2.example:5000/acme/private-db:latest": pull access denied, repository does not exist or may require authorization: authorization failed: no basic auth credentials
 cache Error failed to resolve reference "r2.example:5000/acme/private-db:latest": pull access denied, repository does not exist or may require authorization: authorization failed: no basic auth credentials
 worker Error failed to resolve reference "r2.example:5000/acme/private-db:latest": pull access denied, repository does not exist or may require authorization: authorization failed: no basic auth credentials
Error response from daemon: failed to resolve reference "r2.example:5000/acme/private-db:latest": pull access denied, repository does not exist or may require authorization: authorization failed: no basic auth credentials
`
	compose235Wrong = ` web Skipped - Image is already being pulled by worker 
 cache Pulling 
 db Pulling 
 worker Pulling 
 db Pulled 
 worker Pulled 
 cache Error error from registry: incorrect username or password
Error response from daemon: error from registry: incorrect username or password
`
	compose224Denied = ` worker Skipped - Image is already being pulled by web 
 db Pulling 
 web Pulling 
 cache Pulling 
 db Error 
 web Error 
 cache Error 
Error response from daemon: failed to resolve reference "r2.example:5000/acme/private-db:latest": pull access denied, repository does not exist or may require authorization: authorization failed: no basic auth credentials
`
	compose224Wrong = ` worker Skipped - Image is already being pulled by web 
 db Pulling 
 web Pulling 
 cache Pulling 
 db Pulled 
 web Pulled 
 cache Error 
Error response from daemon: error from registry: incorrect username or password
`
	// Docker's older image store says less, and names the image in an address.
	compose5Classic = ` Image r3.example/acme/cache:1 Pulling 
 Image r1.example/acme/private-app:1 Pulling 
 ebf76b954d08 Pulling fs layer 0B
 ebf76b954d08 Download complete 0B
 Image r1.example/acme/private-app:1 Error denied
 Image r3.example/acme/cache:1 Interrupted 
Error response from daemon: denied
Error response from daemon: No such image: r3.example/acme/cache:1
`
	compose235Classic = ` cache Pulling 
 web Pulling 
 worker Pulling 
 web Error denied
 cache Error denied
 worker Error denied
Error response from daemon: denied
`
	compose235ClassicWrong = ` web Skipped - Image is already being pulled by worker 
 cache Pulling 
 worker Pulling 
 cache Error Head "https://r3.example/v2/acme/cache/manifests/1": unauthorized: incorrect username or password
 worker Error Head "https://r3.example/v2/acme/cache/manifests/1": unauthorized: incorrect username or password
Error response from daemon: Head "https://r3.example/v2/acme/cache/manifests/1": unauthorized: incorrect username or password
`
	compose224Classic = ` worker Skipped - Image is already being pulled by web 
 cache Pulling 
 web Pulling 
 ebf76b954d08 Extracting [=====>                                             ]  32.77kB/299.2kB
 web Error 
Error response from daemon: denied
`
	compose224ClassicWrong = ` worker Skipped - Image is already being pulled by web 
 cache Pulling 
 web Pulling 
 cache Error 
 web Error 
Error response from daemon: Head "https://r3.example/v2/acme/cache/manifests/1": unauthorized: incorrect username or password
`
	compose224Both = ` db Pulling 
 web Pulling 
 cache Pulling 
 db Pulled 
 web Error 
 cache Error 
Error response from daemon: error from registry: incorrect username or password
`
)

const explainTab = " under Registries on the host's Docker tab"

func TestRegistryExplain(t *testing.T) {
	const (
		asks = ": it asks for a sign-in, or has no such image; an admin can sign in" + explainTab
		lost = ": it no longer accepts the sign-in stored on this host; an admin can replace it" + explainTab + ", and Check now there asks "
	)
	db := "r2.example:5000 refused the image of service db in project shop"
	app := "r1.example refused the image of services web and worker in project shop"
	cache := "r3.example refused the image of service cache in project shop"
	for name, c := range map[string]struct {
		stderr string
		images map[string]string // nil is composeImages
		stored []Login
		again  bool
		text   string
	}{
		"5.6, nothing stored":  {compose5Denied, nil, nil, false, db + asks},
		"5.6, two services":    {compose5Up, nil, nil, false, app + asks},
		"5.6, wrong password":  {compose5Wrong, nil, []Login{login("r3.example", Accepted)}, true, cache + lost + "r3.example again"},
		"2.35, nothing stored": {compose235Denied, nil, nil, false, db + asks},
		"2.35, wrong password": {compose235Wrong, nil, []Login{login("r3.example", Accepted)}, true, cache + lost + "r3.example again"},
		"2.24, nothing stored": {compose224Denied, nil, nil, false, db + asks},
		"2.24, wrong password": {compose224Wrong, nil, []Login{login("r3.example", Accepted)}, true, cache + lost + "r3.example again"},
		"2.24, one of two": {compose224Both, nil, []Login{login("r1.example", Accepted), login("r3.example", Accepted)}, true,
			"r1.example or r3.example refused an image of project shop, and Compose does not say which of them; an admin can see the sign-ins" + explainTab},
		"5.6, older store":                  {compose5Classic, nil, nil, false, app + asks},
		"2.24, older store":                 {compose224Classic, nil, nil, false, app + asks},
		"2.24, older store, wrong password": {compose224ClassicWrong, nil, []Login{login("r3.example", Accepted)}, true, cache + lost + "r3.example again"},
		"2.35, older store, wrong password": {compose235ClassicWrong, nil, []Login{login("r3.example", Accepted)}, true, cache + lost + "r3.example again"},
		"2.35, older store": {compose235Classic, nil, nil, false,
			"r1.example or r3.example refused an image of project shop, and Compose does not say which of them; an admin can see the sign-ins" + explainTab},
		"the older image store": {"Error response from daemon: pull access denied for app, repository does not exist or may require 'docker login': denied: requested access to the resource is denied\n",
			map[string]string{"web": "app:1", "db": "ghcr.io/acme/db", "job": "postgres:17"}, nil, false,
			"Docker Hub refused the image of service web in project shop" + asks},
		"an address": {`Error response from daemon: Head "https://registry-1.docker.io/v2/acme/app/manifests/1": unauthorized: incorrect username or password` + "\n",
			map[string]string{"web": "acme/app:1", "db": "ghcr.io/acme/db"}, nil, false, "Docker Hub refused the image of service web in project shop" + asks},
		"no image named and none failed": {"Error response from daemon: unauthorized: authentication required\n",
			map[string]string{"web": "ghcr.io/acme/app:1", "db": "ghcr.io/acme/db"}, nil, false, "ghcr.io refused an image of services db and web in project shop" + asks},
		"many services": {"Error response from daemon: denied: denied\n",
			map[string]string{"a": "ghcr.io/x/a", "b": "ghcr.io/x/b", "c": "ghcr.io/x/c", "d": "ghcr.io/x/d", "e": "ghcr.io/x/e"}, nil, false,
			"ghcr.io refused an image of services a, b, c and 2 more in project shop" + asks},
		"many registries": {"Error response from daemon: denied: denied\n",
			map[string]string{"a": "a.example/x", "b": "b.example/x", "c": "c.example/x", "d": "d.example/x", "e": "e.example/x"}, nil, false,
			"a.example, b.example, c.example or 2 more refused an image of project shop, and Compose does not say which of them; an admin can see the sign-ins" + explainTab},
		"two at once": {" Image a.example/x:1 Error pull access denied for a.example/x, repository does not exist\n Image b.example/y Error denied: denied\n",
			map[string]string{"a": "a.example/x:1", "b": "b.example/y"}, nil, false,
			"a.example refused the image of service a in project shop" + asks + ". b.example refused the image of service b in project shop" + asks},
		// up pulls the image of a volume too, and release 5.6 that of a hook.
		"the image of a volume": {" Image ghcr.io/acme/models:1 Pulling \n Image ghcr.io/acme/models:1 Error failed to resolve reference \"ghcr.io/acme/models:1\": pull access denied, " +
			"repository does not exist or may require authorization: authorization failed: no basic auth credentials\n",
			map[string]string{"web": "nginx:1.27", "web:volume 1": "ghcr.io/acme/models:1"}, []Login{login("ghcr.io", Accepted), login(Hub, Accepted)}, true,
			"ghcr.io refused the image of service web's volume in project shop" + lost + "ghcr.io again"},
		"2.35, older store, the image of a volume": {" web Pulling \n web:volume 1 Pulling \n web Pulled \n web:volume 1 Error denied\nError response from daemon: denied\n",
			map[string]string{"web": "nginx:1.27", "web:volume 1": "ghcr.io/acme/models:1"}, nil, false, "ghcr.io refused the image of service web's volume in project shop" + asks},
		"the image of a hook": {" Image ghcr.io/acme/init:1 Error denied: denied\n", map[string]string{"web": "nginx:1.27", "web:pre_start 0": "ghcr.io/acme/init:1"}, nil, false,
			"ghcr.io refused the image of service web's pre_start in project shop" + asks},
		"a long name": {" Image ghcr.io/x/a Error denied: denied\n", map[string]string{strings.Repeat("x", 500): "ghcr.io/x/a", "b": "ghcr.io/x/b"}, nil, false,
			"ghcr.io refused the image of service " + strings.Repeat("x", 60) + "… in project shop" + asks},
	} {
		t.Run(name, func(t *testing.T) {
			p := newRig(t).process()
			p.put(t, c.stored...)
			ok(t, p.Sync(t.Context()))
			p.engine.answer = func(context.Context, dockerapi.RegistryAuth) error {
				return &dockerapi.APIError{StatusCode: 401, Message: "unauthorized: incorrect username or password"}
			}
			images := c.images
			if images == nil {
				images = composeImages
			}
			again, err := p.Explain(t.Context(), "project shop", images, []byte(c.stderr))
			if e := errcode.From(err); again != c.again || e.Code != errcode.DockerRegistryRefused || e.Detail != c.text {
				t.Errorf("again %t, %s %q\nwant %t, %q", again, e.Code, e.Detail, c.again, c.text)
			}
		})
	}
}

// What another run is worth, by what the registry says of the sign-in. Each of
// the project's registries is asked at once: Compose stops at the first refusal,
// and one more run has to do for all of them.
func TestRegistryExplainAgain(t *testing.T) {
	refusal := &dockerapi.APIError{StatusCode: 401, Message: "unauthorized: pw of r3.example"}
	proxy := &dockerapi.APIError{StatusCode: 500, Message: `Get "https://r3.example/v2/": Forbidden`}
	const cache = "r3.example refused the image of service cache in project shop: "
	for name, c := range map[string]struct {
		state   string
		asked   time.Duration
		answer  error
		again   bool
		now     string
		refused bool
		text    string
	}{
		"no longer accepted":       {Accepted, 0, refusal, true, Refused, true, cache + "it no longer accepts the sign-in stored on this host; "},
		"not for this image":       {Accepted, 0, nil, false, Accepted, true, cache + "the stored sign-in may not read it, or there is no such image; "},
		"unchecked":                {Unchecked, 0, nil, false, Unchecked, true, cache + "the stored sign-in may not read it or its password is wrong, or "},
		"no verdict":               {Accepted, 0, proxy, false, Accepted, false, "a proxy or firewall between this host and r3.example refused the request; "},
		"accepted again":           {Refused, 15 * time.Minute, nil, true, Accepted, true, cache + "it was asked without the sign-in stored on this host, which it accepts again; try again"},
		"still refused":            {Refused, 15 * time.Minute, refusal, false, Refused, true, cache + "it no longer accepts the sign-in stored on this host; "},
		"refused a short time ago": {Refused, time.Minute, nil, false, Refused, true, cache + "it no longer accepts the sign-in stored on this host; "},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			p := r.process()
			l := login("r3.example", c.state)
			l.AskedAt = rigStart.Add(-c.asked)
			// Of the two others, one is in the project and one is not.
			p.put(t, l, login("r1.example", Accepted), login("ghcr.io", Accepted))
			ok(t, p.Sync(t.Context()))
			p.engine.answer = func(_ context.Context, auth dockerapi.RegistryAuth) error {
				if auth.ServerAddress == "r3.example" {
					return c.answer
				}
				return refusal
			}
			again, err := p.Explain(t.Context(), "project shop", composeImages, []byte(compose5Wrong))
			e, code := errcode.From(err), errcode.DockerRegistryUnreachable
			if c.refused {
				code = errcode.DockerRegistryRefused
			}
			if again != c.again || e.Code != code || !strings.HasPrefix(e.Detail, c.text) || strings.Contains(e.Detail, "r1.example") {
				t.Errorf("again %t, %s %q\nwant %t, %s %q", again, e.Code, e.Detail, c.again, code, c.text)
			}
			if got := p.states(t); got["r3.example"] != c.now || got["r1.example"] != Refused || got["ghcr.io"] != Accepted {
				t.Errorf("states %v, want r3.example %s, r1.example %s, and nothing asked about ghcr.io", got, c.now, Refused)
			}
			if text := err.Error() + p.log.String(); strings.Contains(text, "pw of") {
				t.Errorf("the password is in %q", text)
			}
		})
	}

	p := newRig(t).process()
	ctx, cancel := context.WithCancel(t.Context())
	p.put(t, login("r3.example", Accepted))
	ok(t, p.Sync(ctx))
	p.engine.answer = func(context.Context, dockerapi.RegistryAuth) error { cancel(); return context.Canceled }
	if again, err := p.Explain(ctx, "project shop", composeImages, []byte(compose5Wrong)); again || !errors.Is(err, context.Canceled) {
		t.Errorf("when the action ends: again %t, %v; want its end", again, err)
	}
}

// With the docker module off nobody can open its tab.
func TestRegistryExplainModuleOff(t *testing.T) {
	p := newRig(t).process()
	for _, on := range []string{"1", "0"} {
		p.exec(t, "INSERT OR REPLACE INTO core_meta (key, value) VALUES ('module_enabled.docker', ?)", on)
		for stderr, want := range map[string]string{compose5Denied: "an admin can sign in" + explainTab, compose235Classic: "an admin can see the sign-ins" + explainTab} {
			if on == "0" {
				want = "turn the docker module on to change its sign-ins"
			}
			_, err := p.Explain(t.Context(), "project shop", composeImages, []byte(stderr))
			if e := errcode.From(err); !strings.HasSuffix(e.Detail, "; "+want) {
				t.Errorf("module_enabled %s: %q, want it to end with %q", on, e.Detail, want)
			}
		}
	}
}

// What a run was refused with says nothing about the sign-in that is stored when
// it ends. Whoever changed that meanwhile, the next run is made with another one,
// and nobody is asked about it.
func TestRegistryExplainChangedMeanwhile(t *testing.T) {
	newer := login("r3.example", Accepted)
	newer.Password, newer.Tag = "newer", "t2"
	for name, c := range map[string]struct {
		before    []Login
		meanwhile func(t *testing.T, other *process)
	}{
		"a first sign-in": {nil, func(t *testing.T, other *process) { other.put(t, newer) }},
		"a new password":  {[]Login{login("r3.example", Accepted)}, func(t *testing.T, other *process) { other.put(t, newer) }},
		"set aside": {[]Login{login("r3.example", Accepted)}, func(t *testing.T, other *process) {
			other.exec(t, "UPDATE docker_registry_logins SET state = 'refused', asked_at = ?", stamp(rigStart))
		}},
		"taken back": {[]Login{login("r3.example", Refused)}, func(t *testing.T, other *process) {
			other.exec(t, "UPDATE docker_registry_logins SET state = 'accepted', asked_at = ?", stamp(rigStart))
		}},
		"a sign-out": {[]Login{login("r3.example", Accepted)}, func(t *testing.T, other *process) { ok(t, other.Remove(t.Context(), "r3.example")) }},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			p := r.process()
			p.put(t, c.before...)
			ok(t, p.Sync(t.Context()))
			c.meanwhile(t, r.process())
			explain := func() (bool, string) {
				again, err := p.Explain(t.Context(), "project shop", composeImages, []byte(compose5Wrong))
				return again, errcode.From(err).Detail
			}
			const text = "r3.example refused the image of service cache in project shop: the sign-in stored on this host changed while it was asked; try again"
			if again, got := explain(); !again || got != text || len(p.engine.asked) != 0 {
				t.Errorf("again %t, %q after %d questions; want another run and %q", again, got, len(p.engine.asked), text)
			}
			ok(t, p.Sync(t.Context()))
			if _, got := explain(); got == text {
				t.Errorf("after the other run: %q", got)
			}
		})
	}
}

func TestRegistryTryAgain(t *testing.T) {
	p := newRig(t).process()
	const refused = string(errcode.DockerRegistryRefused)
	began := rigStart.Add(-time.Hour)
	p.exec(t, `INSERT INTO core_plans (id, host_id, action, version, actor, input_hash, state_hash, diff_json, guards_json, confirmation, created_at, expires_at)
		VALUES ('p1', 'h1', 'docker.compose.update', 1, 'system:auto-update', '', '', '[]', '[]', '', ?, ?)`, stamp(began), stamp(began))
	p.exec(t, `INSERT INTO core_changes (id, plan_id, host_id, action, version, class, compensated_by, actor, state, input_json, created_at, updated_at)
		VALUES ('c1', 'p1', 'h1', 'docker.compose.update', 1, 'compensable', '', 'system:auto-update', 'failed', '{}', ?, ?)`, stamp(began), stamp(rigStart))
	again := func(code, changeID string) bool {
		t.Helper()
		again, err := TryAgain(t.Context(), p.env.DB.Read(), code, changeID)
		ok(t, err)
		return again
	}
	if again(refused, "c1") {
		t.Error("without a sign-in an attempt is worth another")
	}
	old, late := login("ghcr.io", Accepted), login("quay.io", Accepted)
	for since, want := range map[time.Time]bool{began: false, began.Add(time.Nanosecond): true, rigStart.Add(time.Second): true} {
		late.UsableSince = since
		p.put(t, late, old)
		if got := again(refused, "c1"); got != want {
			t.Errorf("an attempt that began at %v is worth another with a sign-in that can be used since %v: %t, want %t", began, since, got, want)
		}
	}
	if again(string(errcode.DockerComposeUnavailable), "c1") || again("", "c1") || again(refused, "") {
		t.Error("an attempt that no registry refused is worth another")
	}
}
