package docker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/core/schema"
	"github.com/darkraise/darkpanel/internal/modules/docker/registryauth"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

var registryAdmin = core.Principal{Actor: "user:u1", UserID: "u1", Scope: core.ScopeAdmin, Source: "203.0.113.7"}

const registryFile = dockerConfigDir + "/config.json"

// registryRig runs the registry actions as the agent does, through the change
// engine and its journal. onWrite, when set, runs ahead of each write of the
// file and fails it with its error.
type registryRig struct {
	t       *testing.T
	h       *dkHost
	k       dk
	journal *coretest.MemJournal
	log     bytes.Buffer
	eng     *lifecycle.Engine
	onWrite func() error
}

type registryFiles struct {
	*dkHost
	r *registryRig
}

func (f registryFiles) WriteManaged(ctx context.Context, module, dir, name string, data []byte, mode fs.FileMode, uid, gid int) error {
	if f.r.onWrite != nil {
		if err := f.r.onWrite(); err != nil {
			return err
		}
	}
	return f.dkHost.WriteManaged(ctx, module, dir, name, data, mode, uid, gid)
}

func newRegistryRig(t *testing.T) *registryRig {
	t.Helper()
	h, k := icHost(t)
	r := &registryRig{t: t, h: h, k: k, journal: &coretest.MemJournal{}}
	r.start()
	t.Cleanup(func() { r.eng.Close() })
	return r
}

// start starts the agent's engine, again after it was closed.
func (r *registryRig) start() {
	r.t.Helper()
	reg, err := core.NewRegistry(newModule(r.k, r.h.clock))
	if err != nil {
		r.t.Fatal(err)
	}
	r.eng, err = lifecycle.New(lifecycle.Config{
		Side: core.SideAgent, Registry: reg, Validator: schema.NewValidator(), Journal: r.journal, Redact: schema.Redact,
		Base: core.Env{HostID: "h1", DB: r.h.db, Exec: r.h, Files: registryFiles{r.h, r}, Sealer: coretest.Sealer{}, Clock: r.h.clock,
			Log: slog.New(slog.NewTextHandler(&r.log, nil))},
	})
	if err != nil {
		r.t.Fatal(err)
	}
}

func (r *registryRig) plan(verb string, in any) (core.PlanView, error) {
	r.t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		r.t.Fatal(err)
	}
	return r.eng.Plan(context.Background(), registryAdmin, core.ActionRef{Name: "docker.registry." + verb, Version: 1}, raw, core.PlanOptions{})
}

// change plans and applies, and returns the change however it ended.
func (r *registryRig) change(verb string, in any) core.ChangeView {
	r.t.Helper()
	pv, err := r.plan(verb, in)
	if err != nil {
		r.t.Fatalf("plan of a %s: %v, %+v", verb, err, errcode.From(err).Fields)
	}
	v, err := r.eng.Apply(context.Background(), registryAdmin, pv.PlanID, core.ApplyOptions{Confirmation: pv.Confirmation})
	if err != nil {
		r.t.Fatalf("apply of a %s: %v", verb, err)
	}
	return v
}

func (r *registryRig) signIn(registry, user, password string) core.ChangeView {
	r.t.Helper()
	v := r.change("login", RegistryLoginInput{Registry: registry, User: user, Password: password})
	if v.State != core.StateCompleted {
		r.t.Fatalf("the sign-in to %s ended %s: %+v", registry, v.State, v.Error)
	}
	return v
}

// ended waits for the end of what the engine does to change id in the
// background.
func (r *registryRig) ended(id string) core.ChangeView {
	r.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(2 * time.Millisecond) {
		v, err := r.eng.Change(context.Background(), id)
		if err != nil {
			r.t.Fatal(err)
		}
		if v.State != core.StateUndoing && v.State != core.StateApplying {
			return v
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("change %s is still %s", id, v.State)
		}
	}
}

func (r *registryRig) undo(id string) core.ChangeView {
	r.t.Helper()
	if _, err := r.eng.Undo(context.Background(), registryAdmin, id, nil); err != nil {
		r.t.Fatalf("undo of %s: %v", id, err)
	}
	return r.ended(id)
}

func (r *registryRig) signIns() *registryauth.Host { return r.k.signIns(r.h.env("")) }

// stored is the sign-in to registry with its password, nil without one.
func (r *registryRig) stored(registry string) *registryauth.Login {
	r.t.Helper()
	l, err := r.signIns().Get(context.Background(), registry)
	if err != nil {
		r.t.Fatal(err)
	}
	return l
}

func (r *registryRig) count(query string, args ...any) int {
	r.t.Helper()
	var n int
	if err := r.h.db.Read().QueryRow(query, args...).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

// asks lets answer decide about each sign-in that a registry is asked about.
func (r *registryRig) asks(answer func(context.Context, dockerapi.RegistryAuth) error) {
	r.h.docker.mu.Lock()
	defer r.h.docker.mu.Unlock()
	r.h.docker.asked, r.h.docker.onAuth = nil, answer
}

// takesOnly is a registry that looks at passwords.
func takesOnly(password string) func(context.Context, dockerapi.RegistryAuth) error {
	return func(_ context.Context, auth dockerapi.RegistryAuth) error {
		if auth.Password != password {
			return dkAPIError(401, `Get "https://%s/v2/": unauthorized: incorrect username or password`, auth.ServerAddress)
		}
		return nil
	}
}

// serves has registry take password alone, and give the images in private to
// nobody without it. Its refusals repeat the password of a request. asked are the
// requests for its images, each with the password it was made with.
func (r *registryRig) serves(registry, password string, private ...string) (asked func() []string) {
	r.asks(takesOnly(password))
	var requests []string
	r.h.docker.onRequest = func(ref string, auth dockerapi.RegistryAuth) error {
		if registryauth.Of(ref) != registry {
			return nil
		}
		r.h.docker.mu.Lock()
		requests = append(requests, strings.TrimSpace(ref+" "+auth.Password))
		r.h.docker.mu.Unlock()
		switch {
		case auth.Password == password:
			return nil
		case auth.Password != "":
			return dkAPIError(500, `Get "https://%s/v2/": unauthorized: incorrect username or password %s`, registry, auth.Password)
		case slices.Contains(private, ref):
			return dkAPIError(500, `Head "https://%s/v2/manifests/1": denied: denied`, registry)
		}
		return nil
	}
	return func() []string {
		r.h.docker.mu.Lock()
		defer r.h.docker.mu.Unlock()
		return slices.Clone(requests)
	}
}

// uses puts a container of each image on the host, which its registry has
// unchanged.
func (r *registryRig) uses(refs ...string) {
	for i, ref := range refs {
		icImage(r.h, ref, icDigest(byte('1'+i)), icDigest(byte('1'+i)))
		icContainer(r.h, fmt.Sprintf("uses-%d", i), ref, nil)
	}
}

// check runs an image check and returns the reason of each unknown reference,
// or else its status.
func (r *registryRig) check(force bool) map[string]string {
	r.t.Helper()
	u, err := r.checked(force)
	if err != nil {
		r.t.Fatal(err)
	}
	out := map[string]string{}
	for _, ref := range u.References {
		if out[ref.Ref] = ref.Reason; ref.Reason == "" {
			out[ref.Ref] = ref.Status
		}
	}
	return out
}

func (r *registryRig) checked(force bool) (ImageUpdates, error) {
	r.t.Helper()
	raw, err := r.eng.Read(context.Background(), registryAdmin, core.ActionRef{Name: "docker.images.check", Version: 1}, json.RawMessage(fmt.Sprintf(`{"force":%t}`, force)))
	var out ImageUpdates
	if err == nil {
		err = json.Unmarshal(raw, &out)
	}
	return out, err
}

// state is that of the sign-in to registry, "" without one, and whether the file
// has an entry for it.
func (r *registryRig) state(registry string) (state string, entry bool) {
	r.t.Helper()
	if l := r.stored(registry); l != nil {
		state = l.State
	}
	return state, strings.Contains(string(r.h.files[registryFile].Data), `"`+registryauth.Key(registry)+`"`)
}

// questions is how often a registry was asked about a sign-in.
func (r *registryRig) questions() int {
	r.h.docker.mu.Lock()
	defer r.h.docker.mu.Unlock()
	return len(r.h.docker.asked)
}

// wantProblem holds err to one definite refusal beside the field at path.
func wantProblem(t *testing.T, what string, err error, code errcode.Code, path, text string) {
	t.Helper()
	e := errcode.From(err)
	if e.Code != code || e.Detail != text || !core.IsDefinite(err) || len(e.Fields) != 1 || e.Fields[0] != (errcode.FieldError{Path: path, Message: text}) {
		t.Errorf("%s: %s %q with fields %+v, want %s %q at %s", what, e.Code, e.Detail, e.Fields, code, text, path)
	}
}

func diffText(diff []core.DiffLine) string {
	var b strings.Builder
	for _, l := range diff {
		b.WriteString(l.Op + " " + l.Text + "\n")
	}
	return b.String()
}

func TestRegistryLoginStores(t *testing.T) {
	r := newRegistryRig(t)
	v := r.signIn("ghcr.io", "acme-bot", "right")
	if got, want := string(v.Output), `{"registry":"ghcr.io","user":"acme-bot","state":"accepted","replaced":false}`; got != want {
		t.Errorf("output %s, want %s", got, want)
	}
	now, first := r.h.clock.Now(), r.stored("ghcr.io")
	if first == nil || !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(first.Tag) {
		t.Fatalf("the row is %+v, want one with a tag", first)
	}
	want := registryauth.Login{Registry: "ghcr.io", Username: "acme-bot", Password: "right", Tag: first.Tag, State: registryauth.Accepted,
		SetAt: now, StateAt: now, AskedAt: now, UsableSince: now}
	if *first != want {
		t.Errorf("the row is %+v, want %+v", *first, want)
	}
	var sealed []byte
	if err := r.h.db.Read().QueryRow("SELECT password_ct FROM docker_registry_logins").Scan(&sealed); err != nil || bytes.Contains(sealed, []byte("right")) {
		t.Errorf("the row holds the password as %q (%v), want it sealed", sealed, err)
	}
	f := r.h.files[registryFile]
	if got, want := string(f.Data), `{"auths":{"ghcr.io":{"auth":"YWNtZS1ib3Q6cmlnaHQ="}}}`+"\n"; got != want || f.Mode != 0o600 || f.UID != 0 {
		t.Errorf("the file has mode %v, belongs to %d and holds %s, want 0600 of root and %s", f.Mode, f.UID, got, want)
	}
	// Once for the plan and once when the apply starts, and about nobody else.
	sent := dockerapi.RegistryAuth{Username: "acme-bot", Password: "right", ServerAddress: "ghcr.io"}
	if got := r.h.docker.asked; !slices.Equal(got, []dockerapi.RegistryAuth{sent, sent}) {
		t.Errorf("ghcr.io was asked about %d sign-ins, want twice about the one", len(got))
	}

	v = r.signIn(" https://GHCR.io/ ", "new-bot", "other")
	if got, want := string(v.Output), `{"registry":"ghcr.io","user":"new-bot","state":"accepted","replaced":true}`; got != want {
		t.Errorf("output of a replacement %s, want %s", got, want)
	}
	if l := r.stored("ghcr.io"); l == nil || l.Username != "new-bot" || l.Password != "other" || l.Tag == first.Tag {
		t.Errorf("the row is %+v, want the new sign-in with a tag of its own", l)
	}
	// However the registry was typed, both changes held one lock.
	if n := r.count(`SELECT count(*) FROM core_changes WHERE lock_keys = '["docker.registry:ghcr.io"]'`); n != 2 {
		t.Errorf("%d changes held the lock docker.registry:ghcr.io, want 2", n)
	}
	r.signIn("hub.docker.com", "acme", "hub")
	if got, want := string(r.h.files[registryFile].Data),
		`{"auths":{"ghcr.io":{"auth":"bmV3LWJvdDpvdGhlcg=="},"https://index.docker.io/v1/":{"auth":"YWNtZTpodWI="}}}`+"\n"; got != want {
		t.Errorf("the file holds %s, want %s", got, want)
	}
	if got := r.h.docker.asked[len(r.h.docker.asked)-1].ServerAddress; got != "https://index.docker.io/v1/" || r.stored(registryauth.Hub) == nil {
		t.Errorf("Docker Hub was asked as %s and is stored as %+v", got, r.stored(registryauth.Hub))
	}
}

func TestRegistryLoginRefused(t *testing.T) {
	r := newRegistryRig(t)
	for registry, status := range map[string]int{"ghcr.io": 500, "docker.io": 401, "r.example": 403} {
		r.asks(func(context.Context, dockerapi.RegistryAuth) error { return dkAPIError(status, "denied: denied") })
		_, err := r.plan("login", RegistryLoginInput{Registry: registry, User: "acme", Password: "wrong"})
		wantProblem(t, registry, err, errcode.DockerRegistryRefused, "/password",
			registryauth.Name(registry)+" refused this user with this password or token. An account with two-factor sign-in needs a token.")
		if n := len(r.h.docker.asked); n != 1 {
			t.Errorf("%s was asked %d times, want once", registry, n)
		}
	}
	for _, table := range []string{"docker_registry_logins", "core_plans", "core_changes"} {
		if n := r.count("SELECT count(*) FROM " + table); n != 0 {
			t.Errorf("%s has %d rows, want none", table, n)
		}
	}
	if f, ok := r.h.files[registryFile]; ok || len(r.journal.Entries()) != 0 || r.log.Len() != 0 {
		t.Errorf("a refusal left the file %q, %d journal entries and the log %q", f.Data, len(r.journal.Entries()), r.log.String())
	}
}

func TestRegistryLoginUnreachable(t *testing.T) {
	r := newRegistryRig(t)
	for name, c := range map[string]struct {
		err  error
		code errcode.Code
		text string
	}{
		"no address": {dkAPIError(500, `Get "https://r.example/v2/": dial tcp: lookup r.example on 127.0.0.53:53: no such host`),
			errcode.DockerRegistryUnreachable, "no address was found for r.example; check the name"},
		"no answer": {dkAPIError(500, `Get "https://r.example/v2/": dial tcp 192.0.2.7:443: connect: connection refused`),
			errcode.DockerRegistryUnreachable, "nothing answered at r.example"},
		"certificate": {dkAPIError(500, `Get "https://r.example/v2/": tls: failed to verify certificate: x509: certificate signed by unknown authority`),
			errcode.DockerRegistryUnreachable, "Docker does not trust the certificate of r.example; put its CA certificate into /etc/docker/certs.d/r.example/ca.crt on the host"},
		"plain HTTP": {dkAPIError(500, `Get "https://r.example/v2/": http: server gave HTTP response to HTTPS client`),
			errcode.DockerRegistryUnreachable, "r.example answers without TLS, which Docker takes only from a registry that insecure-registries in /etc/docker/daemon.json names"},
		"rate limit": {dkAPIError(429, "toomanyrequests: slow down"),
			errcode.DockerRegistryUnreachable, "r.example takes no more requests for now; try again later"},
		"lockout": {dkAPIError(429, "toomanyrequests: too many failed login attempts for username or IP address"),
			errcode.DockerRegistryUnreachable, "r.example has locked this user or this host's address out for some minutes after too many wrong sign-ins; try again later"},
		"proxy": {dkAPIError(500, `Get "https://r.example/v2/": Forbidden`),
			errcode.DockerRegistryUnreachable, "a proxy or firewall between this host and r.example refused the request; check the proxy that Docker uses on this host"},
		"firewall": {dkAPIError(403, `Get "https://r.example/v2/": denied: <html>Access denied</html>`),
			errcode.DockerRegistryUnreachable, "a proxy or firewall between this host and r.example refused the request; check the proxy that Docker uses on this host"},
		"busy": {dkAPIError(500, `login attempt to https://r.example/v2/ failed with status: 503 Service Unavailable`),
			errcode.DockerRegistryUnreachable, "r.example answers with HTTP 503; try again later"},
		"no registry": {dkAPIError(500, `login attempt to https://r.example/v2/ failed with status: 404 Not Found`),
			errcode.DockerRegistryInvalid, "r.example answered, but not as a container registry (HTTP 404)"},
	} {
		r.asks(func(context.Context, dockerapi.RegistryAuth) error { return c.err })
		_, err := r.plan("login", RegistryLoginInput{Registry: "r.example", User: "acme", Password: "right"})
		wantProblem(t, name, err, c.code, "/registry", c.text)
		if n := len(r.h.docker.asked); n != 1 {
			t.Errorf("%s: the registry was asked %d times, want once", name, n)
		}
	}
	if n := r.count("SELECT count(*) FROM core_plans"); n != 0 {
		t.Errorf("%d plans are left, want none", n)
	}

	r.asks(func(context.Context, dockerapi.RegistryAuth) error {
		return fmt.Errorf("dockerapi: POST /auth: %w: no socket", dockerapi.ErrUnavailable)
	})
	if _, err := r.plan("login", RegistryLoginInput{Registry: "r.example", User: "acme", Password: "right"}); errcode.From(err).Code != errcode.DockerEngineUnavailable {
		t.Errorf("without the Engine: %v, want %s", err, errcode.DockerEngineUnavailable)
	}
	if r.log.Len() != 0 {
		t.Errorf("log %q, want nothing where the refusal says it all", r.log.String())
	}
}

// A registry has 15 seconds for each question of a plan. One that needs 12 for
// every answer can still show that it looks at passwords.
func TestRegistryLoginTimeLimit(t *testing.T) {
	h := newDKHost(t)
	login, env := registryLoginHandler{k: h.dk()}, h.env("")
	s := signIn{registry: "r.example", user: "acme", password: "right"}
	hangs := func(ctx context.Context, _ dockerapi.RegistryAuth) error {
		<-ctx.Done()
		return fmt.Errorf("dockerapi: POST /auth: %w", ctx.Err())
	}
	after := func(d time.Duration, err error) func(context.Context, dockerapi.RegistryAuth) error {
		return func(ctx context.Context, auth dockerapi.RegistryAuth) error {
			select {
			case <-ctx.Done():
				return hangs(ctx, auth)
			case <-time.After(d):
				return err
			}
		}
	}
	for name, c := range map[string]struct {
		first, second func(context.Context, dockerapi.RegistryAuth) error
		took          time.Duration
		verdict       verdict
		text          string
	}{
		"silent": {hangs, nil, 15 * time.Second, "", "r.example did not answer within 15 s"},
		"given up by the Engine": {after(15*time.Second-time.Millisecond, dkAPIError(500, `Get "https://r.example/v2/": net/http: request canceled (Client.Timeout exceeded while awaiting headers)`)), nil,
			15*time.Second - time.Millisecond, "", "r.example did not answer within 15 s"},
		"closed": {after(time.Second, dkAPIError(500, `Get "https://r.example/v2/": dial tcp 192.0.2.7:443: connect: connection refused`)), nil,
			time.Second, "", "nothing answered at r.example"},
		"slow":              {after(12*time.Second, nil), after(12*time.Second, dkAPIError(401, "unauthorized")), 24 * time.Second, looked, ""},
		"silent afterwards": {after(10*time.Second, nil), hangs, 25 * time.Second, silent, ""},
	} {
		synctest.Test(t, func(t *testing.T) {
			h.docker.onAuth = func(ctx context.Context, auth dockerapi.RegistryAuth) error {
				if auth.Password == "right" {
					return c.first(ctx, auth)
				}
				return c.second(ctx, auth)
			}
			start := time.Now()
			got, err := login.ask(t.Context(), env, s)
			if took := time.Since(start); got != c.verdict || took != c.took {
				t.Errorf("%s: %q after %s, want %q after %s", name, got, took, c.verdict, c.took)
			}
			if c.text != "" {
				wantProblem(t, name, err, errcode.DockerRegistryUnreachable, "/registry", c.text)
			} else if err != nil {
				t.Errorf("%s: %v", name, err)
			}
		})
	}
	if limit := login.k.registryLogin().Spec.AnswerLimit(); limit != 35*time.Second {
		t.Errorf("the plan has %s to answer, want 35 s, more than its two questions take", limit)
	}
}

func TestRegistryLoginUnchecked(t *testing.T) {
	const (
		refusal    = "unauthorized: incorrect username or password"
		takesAll   = " takes any password, so this one is not checked; a wrong one shows at the first pull\n"
		saysNought = " did not say whether it looks at passwords, so this one counts as not checked; a wrong one shows at the first pull\n"
	)
	for name, c := range map[string]struct {
		typed  string
		madeUp error  // the registry's answer to a sign-in that nobody has
		doubt  string // what the plan says of the registry, "" for an accepted sign-in
		asked  int
	}{
		"takes any password":         {"harbor.example.com", nil, takesAll, 2},
		"looks at them":              {"harbor.example.com", dkAPIError(500, refusal), "", 2},
		"has locked the address out": {"harbor.example.com", dkAPIError(500, "too many failed login attempts for username or IP address"), "", 2},
		"is busy then":               {"harbor.example.com", dkAPIError(500, "failed with status: 503 Service Unavailable"), saysNought, 2},
		"takes too long then":        {"harbor.example.com", context.DeadlineExceeded, saysNought, 2},
		"is behind a proxy then":     {"harbor.example.com", dkAPIError(500, `Get "https://harbor.example.com/v2/": Forbidden`), saysNought, 2},
		"Docker Hub":                 {"docker.io", nil, "", 1},
		"a server of Docker Hub":     {"registry-1.docker.io", nil, "", 1},
		"another of Docker Hub":      {"registry.hub.docker.com", nil, "", 1},
		"GitHub":                     {"ghcr.io", nil, "", 1},
		"GitHub with the port":       {"https://ghcr.io:443", nil, "", 1},
		"Quay":                       {"quay.io", nil, "", 1},
		"GitLab":                     {"registry.gitlab.com", nil, "", 1},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRegistryRig(t)
			r.asks(func(_ context.Context, auth dockerapi.RegistryAuth) error {
				if auth.Password == "right" {
					return nil
				}
				return c.madeUp
			})
			registry, _ := registryauth.Normalize(c.typed)
			state := registryauth.Accepted
			if c.doubt != "" {
				state = registryauth.Unchecked
			}
			pv, err := r.plan("login", RegistryLoginInput{Registry: c.typed, User: "acme", Password: "right"})
			if err != nil {
				t.Fatal(err)
			}
			if n := len(r.h.docker.asked); n != c.asked {
				t.Fatalf("the registry was asked %d times, want %d", n, c.asked)
			}
			text := diffText(pv.Diff)
			if c.doubt != "" && !strings.Contains(text, "  "+registry+c.doubt) || strings.Contains(text, "just accepted") != (c.doubt == "") ||
				strings.Count(text, "not checked") != strings.Count(c.doubt, "not checked") {
				t.Errorf("the plan of an %s sign-in says\n%s", state, text)
			}
			if _, err := r.eng.Apply(context.Background(), registryAdmin, pv.PlanID, core.ApplyOptions{}); err != nil {
				t.Fatal(err)
			}
			if l := r.stored(registry); l == nil || l.State != state {
				t.Errorf("the row is %+v, want it %s", l, state)
			}
			var out RegistryLogin
			if v := r.signIn(c.typed, "acme", "right"); json.Unmarshal(v.Output, &out) != nil || out.State != state {
				t.Errorf("output %s, want the state %s", v.Output, state)
			}
			seen := map[string]bool{}
			for i, auth := range r.h.docker.asked {
				if auth.Password == "right" {
					continue
				}
				for _, s := range []string{auth.Username, auth.Password} {
					if !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(s) || seen[s] || auth.ServerAddress != registryauth.Key(registry) {
						t.Errorf("question %d is about %q at %s, want 16 random digits for the same registry", i, s, auth.ServerAddress)
					}
					seen[s] = true
				}
			}
		})
	}
}

// The plan that an apply makes again asks the registry before the engine takes
// its lock: whatever that takes, no other change waits, and a refusal is no
// change.
func TestRegistryLoginAsksAgain(t *testing.T) {
	r := newRegistryRig(t)
	ctx := context.Background()
	in := RegistryLoginInput{Registry: "ghcr.io", User: "acme", Password: "right"}
	pv, err := r.plan("login", in)
	if err != nil {
		t.Fatal(err)
	}
	asking, answer := make(chan struct{}), make(chan error)
	r.asks(func(_ context.Context, auth dockerapi.RegistryAuth) error {
		if auth.ServerAddress != "ghcr.io" {
			return nil
		}
		close(asking)
		return <-answer
	})
	applied := make(chan error, 1)
	go func() {
		_, err := r.eng.Apply(ctx, registryAdmin, pv.PlanID, core.ApplyOptions{})
		applied <- err
	}()
	<-asking
	other := make(chan core.ChangeView, 1)
	go func() {
		other <- r.change("login", RegistryLoginInput{Registry: "quay.io", User: "acme", Password: "right"})
	}()
	select {
	case v := <-other:
		if v.State != core.StateCompleted {
			t.Errorf("the change beside it ended %s: %+v", v.State, v.Error)
		}
	case <-time.After(10 * time.Second):
		t.Error("another change waits for the registry")
	}
	answer <- dkAPIError(403, "denied: denied")
	wantProblem(t, "the apply", <-applied, errcode.DockerRegistryRefused, "/password",
		"ghcr.io refused this user with this password or token. An account with two-factor sign-in needs a token.")
	if n := r.count("SELECT count(*) FROM core_changes"); n != 1 || r.stored("ghcr.io") != nil {
		t.Errorf("%d changes and the row %+v, want the other change alone", n, r.stored("ghcr.io"))
	}

	// What the plan said of the password holds no more.
	in.Registry = "r.example"
	r.asks(takesOnly("right"))
	if pv, err = r.plan("login", in); err != nil {
		t.Fatal(err)
	}
	r.asks(nil)
	if _, err := r.eng.Apply(ctx, registryAdmin, pv.PlanID, core.ApplyOptions{}); errcode.From(err).Code != errcode.PlanStateChanged || r.stored("r.example") != nil {
		t.Errorf("an apply that finds the password unchecked = %v, want %s and nothing stored", err, errcode.PlanStateChanged)
	}

	// While ghcr.io is asked for the last time, the host's first sign-in takes
	// what the plan said of root's entries.
	r.asks(nil)
	for _, registry := range []string{"quay.io", "ghcr.io"} {
		if err := r.signIns().Remove(ctx, registry); err != nil {
			t.Fatal(err)
		}
	}
	r.h.files[registryFile] = dkFile{Mode: 0o600, Data: []byte(`{"auths":{"harbor.example.com":{"auth":"eA=="}}}`)}
	if pv, err = r.plan("login", RegistryLoginInput{Registry: "ghcr.io", User: "acme", Password: "right"}); err != nil {
		t.Fatal(err)
	}
	r.asks(func(_ context.Context, auth dockerapi.RegistryAuth) error {
		if auth.ServerAddress == "ghcr.io" {
			r.signIn("quay.io", "acme", "right")
		}
		return nil
	})
	v, err := r.eng.Apply(ctx, registryAdmin, pv.PlanID, core.ApplyOptions{})
	if err != nil || v.State != core.StateFailed || v.Error == nil || v.Error.Code != string(errcode.PlanStateChanged) || r.stored("ghcr.io") != nil {
		t.Errorf("an apply beside the host's first sign-in ended %s: %+v, %v, with the row %+v; want %s and nothing stored",
			v.State, v.Error, err, r.stored("ghcr.io"), errcode.PlanStateChanged)
	}
	r.asks(nil)

	// Somebody else signed in meanwhile, once where there was none and once as
	// the same user, which no line of the plan tells.
	for _, password := range []string{"theirs", "theirs again"} {
		if pv, err = r.plan("login", in); err != nil {
			t.Fatal(err)
		}
		r.signIn("r.example", "acme", password)
		if _, err := r.eng.Apply(ctx, registryAdmin, pv.PlanID, core.ApplyOptions{}); errcode.From(err).Code != errcode.PlanStateChanged || r.stored("r.example").Password != password {
			t.Errorf("an apply over another sign-in = %v, want %s and that one kept", err, errcode.PlanStateChanged)
		}
	}
}

func TestRegistryLoginInput(t *testing.T) {
	r := newRegistryRig(t)
	good := RegistryLoginInput{Registry: "ghcr.io", User: "acme", Password: "right"}
	for name, c := range map[string]struct {
		change     func(in *RegistryLoginInput)
		path, text string
	}{
		"a path":                  {func(in *RegistryLoginInput) { in.Registry = "ghcr.io/acme" }, "/registry", "name the registry without a path, such as ghcr.io"},
		"a name without a dot":    {func(in *RegistryLoginInput) { in.Registry = "registry" }, "/registry", "a registry's name has a dot or a port, such as registry.example.com"},
		"GitHub's web address":    {func(in *RegistryLoginInput) { in.Registry = "https://github.com" }, "/registry", "GitHub's registry is ghcr.io"},
		"a colon in the user":     {func(in *RegistryLoginInput) { in.User = "acme:bot" }, "/user", "a user name holds no colon"},
		"two lines in the user":   {func(in *RegistryLoginInput) { in.User = "acme\nbot" }, "/user", "a user name is one line"},
		"a long user":             {func(in *RegistryLoginInput) { in.User = strings.Repeat("ü", 128) }, "/user", "a user name is at most 255 bytes"},
		"two lines of password":   {func(in *RegistryLoginInput) { in.Password = "{\n}" }, "/password", "a password is one line; for a Google key use the user _json_key_base64"},
		"a long password":         {func(in *RegistryLoginInput) { in.Password = strings.Repeat("ü", 4097) }, "/password", "a password is at most 8192 bytes"},
		"a control character too": {func(in *RegistryLoginInput) { in.Password = "right\x7f" }, "/password", "a password is one line; for a Google key use the user _json_key_base64"},
	} {
		in := good
		c.change(&in)
		_, err := r.plan("login", in)
		wantProblem(t, name, err, errcode.InvalidInput, c.path, c.text)
	}
	_, err := r.plan("login", RegistryLoginInput{Registry: "ghcr.io/acme", User: "a:b", Password: "a\nb"})
	var paths []string
	for _, f := range errcode.From(err).Fields {
		paths = append(paths, f.Path)
	}
	if !slices.Equal(paths, []string{"/registry", "/user", "/password"}) {
		t.Errorf("three wrong fields are refused at %q", paths)
	}

	for i := range registryauth.Max {
		if err := r.signIns().Put(context.Background(), registryauth.Login{Registry: fmt.Sprintf("r%d.example", i), Username: "acme", Password: "pw", Tag: "t", State: registryauth.Accepted}); err != nil {
			t.Fatal(err)
		}
	}
	_, err = r.plan("login", good)
	wantProblem(t, "a 21st registry", err, errcode.InvalidInput, "/registry", "this host holds 20 sign-ins, the most it keeps; remove one first")
	if n := len(r.h.docker.asked); n != 0 {
		t.Errorf("a registry was asked %d times about an input that is refused", n)
	}
	good.Registry = "r7.example"
	if _, err := r.plan("login", good); err != nil {
		t.Errorf("a replacement on a full host: %v", err)
	}
}

func TestRegistryLoginPlan(t *testing.T) {
	const (
		uses   = "  every pull on this host uses it: images, Compose projects, Git stacks, databases, Darkpanel's own containers and update checks\n"
		anyone = "  whoever writes a stack or Compose file for this host, an untrusted Git stack included, can then run every image this account can read\n"
		rests  = "  the password is stored sealed, and readable by root in /var/lib/darkpanel/agent/docker-config/config.json\n"
	)
	r := newRegistryRig(t)
	r.asks(func(_ context.Context, auth dockerapi.RegistryAuth) error {
		if auth.ServerAddress != "harbor.example.com" && auth.Password != "right" {
			return dkAPIError(401, "unauthorized")
		}
		return nil
	})
	r.h.files[registryFile] = dkFile{Mode: 0o600, Data: []byte(`{"proxies":{"default":{"httpProxy":"http://proxy.lan:3128"}},` +
		`"auths":{"quay.io":{"auth":"eA=="},"https://index.docker.io/v1/":{"auth":"eA=="}},"HttpHeaders":{"X-Acme":"1"}}`)}
	r.h.files[dockerConfigDir], r.h.owned[dockerConfigDir] = dkFile{Mode: fs.ModeDir | 0o700}, true
	says := func(registry, user, want string) {
		t.Helper()
		pv, err := r.plan("login", RegistryLoginInput{Registry: registry, User: user, Password: "right"})
		if err != nil {
			t.Fatal(err)
		}
		if got := diffText(pv.Diff); got != want {
			t.Errorf("the plan for %s says\n%swant\n%s", registry, got, want)
		}
	}
	byHand := "- the entry for Docker Hub that was made by hand in config.json\n- the entry for quay.io that was made by hand in config.json\n" +
		"- the setting HttpHeaders that was made by hand in config.json\n- the setting proxies that was made by hand in config.json\n"
	says("ghcr.io", "acme-bot", byHand+"+ the sign-in of acme-bot to ghcr.io, which ghcr.io just accepted\n"+uses+anyone+rests)
	r.signIn("ghcr.io", "old-bot", "right")
	// From then on any Compose run drops what else the file holds, so a plan that
	// named it would go stale by itself.
	r.h.files[registryFile] = dkFile{Mode: 0o600, Data: []byte(`{"auths":{"quay.io":{"auth":"eA=="}},"proxies":{}}`)}
	says("ghcr.io", "acme-bot", "- the sign-in of old-bot to ghcr.io\n+ the sign-in of acme-bot to ghcr.io, which ghcr.io just accepted\n"+uses+anyone+rests)
	says("harbor.example.com", "acme", "+ the sign-in of acme to harbor.example.com\n"+
		"  harbor.example.com takes any password, so this one is not checked; a wrong one shows at the first pull\n"+uses+anyone+rests)
	says("index.docker.io", "acme", "+ the sign-in of acme to Docker Hub, which Docker Hub just accepted\n"+uses+anyone+rests+
		"  Docker Hub counts the pulls and checks of all hosts with this account together\n")
	for _, ecr := range []string{"123456789012.dkr.ecr.eu-central-1.amazonaws.com", "123456789012.dkr.ecr.eu-central-1.amazonaws.com:443",
		"123456789012.dkr.ecr.cn-north-1.amazonaws.com.cn", "123456789012.dkr-ecr.eu-central-1.on.aws", "public.ecr.aws", "ecr-public.aws.com"} {
		says(ecr, "AWS", "+ the sign-in of AWS to "+ecr+", which "+ecr+" just accepted\n"+uses+anyone+rests+
			"  this password lasts 12 hours, and Darkpanel does not renew it\n")
	}
	says("europe-docker.pkg.dev", "oauth2accesstoken", "+ the sign-in of oauth2accesstoken to europe-docker.pkg.dev, which europe-docker.pkg.dev just accepted\n"+uses+anyone+rests+
		"  this password lasts 60 minutes, and Darkpanel does not renew it\n")
	says("r.example", "AWS", "+ the sign-in of AWS to r.example, which r.example just accepted\n"+uses+anyone+rests)

	// It does not tell whether the password is the stored one.
	pv, err := r.plan("login", RegistryLoginInput{Registry: "ghcr.io", User: "old-bot", Password: "right"})
	if err != nil {
		t.Fatal(err)
	}
	r.asks(nil)
	other, err := r.plan("login", RegistryLoginInput{Registry: "ghcr.io", User: "old-bot", Password: "guess"})
	if err != nil || !reflect.DeepEqual(pv.Diff, other.Diff) ||
		r.count("SELECT count(DISTINCT state_hash) FROM core_plans WHERE id IN (?, ?)", pv.PlanID, other.PlanID) != 1 {
		t.Errorf("the plans for the stored password and for another one differ:\n%s\n%s", diffText(pv.Diff), diffText(other.Diff))
	}
}

func TestRegistryLoginUndo(t *testing.T) {
	r := newRegistryRig(t)
	ctx := context.Background()
	first := r.signIn("ghcr.io", "old-bot", "old")
	was := *r.stored("ghcr.io")
	// The state of the first one changes before it is replaced.
	was.State, was.StateAt, was.AskedAt = registryauth.Refused, was.StateAt.Add(-time.Hour), was.AskedAt.Add(-time.Minute)
	if err := r.signIns().Put(ctx, was); err != nil {
		t.Fatal(err)
	}
	r.h.clock.Advance(time.Hour)
	second := r.signIn("ghcr.io", "new-bot", "new")
	r.asks(func(context.Context, dockerapi.RegistryAuth) error {
		t.Error("the undo asked the registry")
		return nil
	})
	if v := r.undo(second.ID); v.State != core.StateReverted {
		t.Fatalf("the undo of a replacement ended %s: %+v", v.State, v.Error)
	}
	if l := r.stored("ghcr.io"); l == nil || *l != was {
		t.Errorf("the row is %+v, want it as it was: %+v", l, was)
	}
	const none = `{"auths":{"none.invalid":{}}}` + "\n"
	if got := string(r.h.files[registryFile].Data); got != none {
		t.Errorf("the file holds %s, want no entry of a refused sign-in", got)
	}

	if v := r.undo(first.ID); v.State != core.StateReverted {
		t.Fatalf("the undo of the first sign-in ended %s: %+v", v.State, v.Error)
	}
	if got := string(r.h.files[registryFile].Data); got != none || r.stored("ghcr.io") != nil {
		t.Errorf("the undo of a first sign-in left the row %+v and the file %s", r.stored("ghcr.io"), got)
	}
}

// The former sign-in is usable from the undo on: an automatic update that a
// registry refused with the one that is taken back may go through now.
func TestRegistryLoginUndoMakesUsable(t *testing.T) {
	r := newRegistryRig(t)
	r.signIn("ghcr.io", "acme", "old")
	was := *r.stored("ghcr.io")
	r.h.clock.Advance(time.Hour)
	second := r.signIn("ghcr.io", "acme", "new")
	r.h.clock.Advance(time.Hour)
	r.undo(second.ID)
	want := was
	want.UsableSince = r.h.clock.Now()
	if l := r.stored("ghcr.io"); l == nil || *l != want {
		t.Errorf("the row is %+v, want %+v", l, want)
	}
}

// The engine erases the password that a sign-in replaced once another change
// took its place. The undo of that change opens the earlier one's undo again,
// which then has nothing to put back.
func TestRegistryLoginUndoGone(t *testing.T) {
	r := newRegistryRig(t)
	ctx := context.Background()
	r.signIn("ghcr.io", "acme", "one")
	second, third := r.signIn("ghcr.io", "acme", "two"), r.signIn("ghcr.io", "acme", "three")
	refused := func(what, id, want string) {
		t.Helper()
		_, err := r.eng.Undo(ctx, registryAdmin, id, nil)
		if e := errcode.From(err); e.Code != errcode.UndoConflict || e.Detail != want {
			t.Errorf("%s: %v, want %s %q", what, err, errcode.UndoConflict, want)
		}
		if v := r.ended(id); v.State != core.StateCompleted || r.count("SELECT count(*) FROM core_locks") != 0 {
			t.Errorf("%s: the change is %s with %d locks held, want it completed and none", what, v.State, r.count("SELECT count(*) FROM core_locks"))
		}
	}
	refused("the undo of a sign-in that was replaced", second.ID, "the sign-in to ghcr.io is no longer the one that this change made")
	if err := r.eng.Purge(ctx); err != nil {
		t.Fatal(err)
	}
	if v := r.undo(third.ID); v.State != core.StateReverted || r.stored("ghcr.io").Password != "two" {
		t.Fatalf("the undo of the third ended %s with %+v", v.State, r.stored("ghcr.io"))
	}
	refused("the undo of the second", second.ID, "the sign-in that this change replaced is no longer kept; sign in again instead")
	if l := r.stored("ghcr.io"); l == nil || l.Password != "two" {
		t.Errorf("the row is %+v, want the second sign-in", l)
	}
	fourth := r.signIn("ghcr.io", "acme", "four")

	// What Docker's uninstall removes, no undo can take back.
	if err := r.signIns().RemoveAll(ctx); err != nil {
		t.Fatal(err)
	}
	refused("the undo of a sign-in that is gone", fourth.ID, "the sign-in to ghcr.io is no longer the one that this change made")
}

func TestRegistryLoginCutOff(t *testing.T) {
	for name, former := range map[string]string{"a first sign-in": "", "a replacement": "old"} {
		t.Run(name, func(t *testing.T) {
			r := newRegistryRig(t)
			ctx := context.Background()
			if former != "" {
				r.signIn("ghcr.io", "acme", former)
			}
			before := string(r.h.files[registryFile].Data)
			r.onWrite = func() error { runtime.Goexit(); return nil }
			v := r.change("login", RegistryLoginInput{Registry: "ghcr.io", User: "acme", Password: "new"})
			if l := r.stored("ghcr.io"); v.State != core.StateApplying || l == nil || l.Password != "new" || string(r.h.files[registryFile].Data) != before {
				t.Fatalf("the cut-off change is %s with the row %+v and the file %s", v.State, l, r.h.files[registryFile].Data)
			}
			r.eng.Close()
			r.onWrite = nil
			r.start()
			if err := r.eng.Recover(ctx); err != nil {
				t.Fatal(err)
			}
			if v = r.ended(v.ID); v.State != core.StateInterrupted {
				t.Fatalf("after the restart the change is %s: %+v", v.State, v.Error)
			}
			// The next Compose run repairs the file.
			if err := r.signIns().Sync(ctx); err != nil || r.signIns().InSync(ctx) != nil {
				t.Errorf("Sync = %v", err)
			}
			if v = r.undo(v.ID); v.State != core.StateReverted {
				t.Fatalf("the undo ended %s: %+v", v.State, v.Error)
			}
			if l := r.stored("ghcr.io"); (l != nil) != (former != "") || l != nil && l.Password != former || string(r.h.files[registryFile].Data) != before {
				t.Errorf("after the undo the row is %+v and the file holds %s, want what was there before", l, r.h.files[registryFile].Data)
			}
		})
	}
}

// Somebody else's directory in the place of the file's refuses a sign-in
// before the registry hears of it.
func TestRegistryLoginDirectory(t *testing.T) {
	r := newRegistryRig(t)
	r.h.files[dockerConfigDir] = dkFile{Mode: fs.ModeDir | 0o755}
	_, err := r.plan("login", RegistryLoginInput{Registry: "ghcr.io", User: "acme", Password: "right"})
	if e := errcode.From(err); e.Code != errcode.DockerComposeUnavailable || !core.IsDefinite(err) ||
		e.Detail != "/var/lib/darkpanel/agent/docker-config exists and is not Darkpanel's; move it away" || len(r.h.docker.asked) != 0 {
		t.Errorf("plan = %v after %d questions, want a definite refusal and none", err, len(r.h.docker.asked))
	}
}

// A sign-in whose file cannot be written leaves everything as it was.
func TestRegistryFileFails(t *testing.T) {
	errDisk := errors.New("no space left on device")
	fails := func(r *registryRig) core.ChangeView {
		t.Helper()
		r.onWrite = func() error { return errDisk }
		v := r.change("login", RegistryLoginInput{Registry: "ghcr.io", User: "new-bot", Password: "new"})
		r.onWrite = nil
		if v.State != core.StateFailed || v.Error == nil || v.Error.Code != string(errcode.DockerComposeUnavailable) ||
			v.Error.Message != "/var/lib/darkpanel/agent/docker-config/config.json cannot be written" {
			t.Errorf("the change ended %s: %+v", v.State, v.Error)
		}
		effects, err := r.eng.Effects(context.Background(), v.ID)
		if err != nil || len(effects) != 1 || effects[0].State != core.EffectSkipped {
			t.Errorf("effects %+v, %v; want one that was skipped", effects, err)
		}
		if err := r.eng.Purge(context.Background()); err != nil {
			t.Fatal(err)
		}
		return v
	}

	t.Run("a first sign-in", func(t *testing.T) {
		r := newRegistryRig(t)
		fails(r)
		if _, ok := r.h.files[registryFile]; ok || r.stored("ghcr.io") != nil {
			t.Errorf("the row is %+v, and there is a file: %t", r.stored("ghcr.io"), ok)
		}
		r.signIn("ghcr.io", "acme", "right")
	})

	t.Run("a replacement", func(t *testing.T) {
		r := newRegistryRig(t)
		first := r.signIn("ghcr.io", "acme", "old")
		row, file := *r.stored("ghcr.io"), string(r.h.files[registryFile].Data)
		fails(r)
		if l := r.stored("ghcr.io"); l == nil || *l != row || string(r.h.files[registryFile].Data) != file {
			t.Errorf("the row is %+v and the file holds %s, want both as they were", l, r.h.files[registryFile].Data)
		}
		if v := r.undo(first.ID); v.State != core.StateReverted {
			t.Errorf("the undo of the sign-in before it ended %s: %+v", v.State, v.Error)
		}
	})

	t.Run("the undo of a replacement", func(t *testing.T) {
		r := newRegistryRig(t)
		r.signIn("ghcr.io", "acme", "former")
		second := r.signIn("ghcr.io", "acme", "latter")
		r.onWrite = func() error { return errDisk }
		if v := r.undo(second.ID); v.State != core.StateReverted {
			t.Errorf("the undo ended %s: %+v", v.State, v.Error)
		}
		if l := r.stored("ghcr.io"); l == nil || l.Password != "former" {
			t.Errorf("the row is %+v, want the former sign-in", l)
		}
		if log := r.log.String(); !strings.Contains(log, errDisk.Error()) || strings.Contains(log, "former") || strings.Contains(log, "latter") {
			t.Errorf("log %q, want why the file was not written", log)
		}
	})
}

// A stored sign-in that cannot be read is replaced like any other. Nothing of
// it can be put back, so the undo leaves none.
func TestRegistryLoginReplacesAnUnreadableOne(t *testing.T) {
	r := newRegistryRig(t)
	ctx := context.Background()
	r.signIn("ghcr.io", "old-bot", "old")
	if _, err := r.h.db.Writer().ExecContext(ctx, "UPDATE docker_registry_logins SET password_ct = x'00'"); err != nil {
		t.Fatal(err)
	}
	in := RegistryLoginInput{Registry: "ghcr.io", User: "acme", Password: "new"}
	pv, err := r.plan("login", in)
	if err != nil || !strings.Contains(diffText(pv.Diff), "- the sign-in of old-bot to ghcr.io\n") {
		t.Fatalf("plan = %v:\n%s", err, diffText(pv.Diff))
	}
	r.onWrite = func() error { return errors.New("no space left on device") }
	if v := r.change("login", in); v.State != core.StateFailed || r.stored("ghcr.io") != nil {
		t.Errorf("a failed replacement ended %s with the row %+v, want neither password", v.State, r.stored("ghcr.io"))
	}
	r.onWrite = nil

	r.signIn("ghcr.io", "old-bot", "old")
	if _, err := r.h.db.Writer().ExecContext(ctx, "UPDATE docker_registry_logins SET password_ct = x'00'"); err != nil {
		t.Fatal(err)
	}
	v := r.signIn("ghcr.io", "acme", "new")
	if !strings.Contains(string(v.Output), `"replaced":true`) {
		t.Errorf("output %s, want a replacement", v.Output)
	}
	if v = r.undo(v.ID); v.State != core.StateReverted || r.stored("ghcr.io") != nil {
		t.Errorf("the undo ended %s with the row %+v, want none", v.State, r.stored("ghcr.io"))
	}

	// A sign-in that became unreadable since is not the one that a change made.
	v = r.signIn("ghcr.io", "acme", "new")
	if _, err := r.h.db.Writer().ExecContext(ctx, "UPDATE docker_registry_logins SET password_ct = x'00'"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.eng.Undo(ctx, registryAdmin, v.ID, nil); errcode.From(err).Code != errcode.UndoConflict {
		t.Errorf("the undo of an unreadable sign-in = %v, want %s", err, errcode.UndoConflict)
	}
}

func TestRegistryLoginVerify(t *testing.T) {
	r := newRegistryRig(t)
	ctx := context.Background()
	r.signIn("ghcr.io", "acme", "right")
	verify := func(in RegistryLoginInput) error {
		return registryLoginHandler{k: r.k}.Verify(ctx, r.h.env(""), in, RegistryLogin{})
	}
	good := RegistryLoginInput{Registry: "https://ghcr.io", User: "acme", Password: "right"}
	if err := verify(good); err != nil {
		t.Error(err)
	}
	for what, in := range map[string]RegistryLoginInput{
		"another user":     {Registry: "ghcr.io", User: "other", Password: "right"},
		"another password": {Registry: "ghcr.io", User: "acme", Password: "wrong"},
		"another registry": {Registry: "quay.io", User: "acme", Password: "right"},
	} {
		if err := verify(in); err == nil || strings.Contains(err.Error(), "right") || strings.Contains(err.Error(), "wrong") {
			t.Errorf("%s: %v, want an error without a password", what, err)
		}
	}

	// A run in another process may be writing the file at the first look.
	file := r.h.files[registryFile]
	r.h.files[registryFile] = dkFile{Mode: 0o600, Data: []byte("{}\n")}
	var looks []time.Time
	readFile := r.k.d.readFile
	r.k.d.readFile = func(name string) ([]byte, error) {
		if looks = append(looks, time.Now()); len(looks) == 2 {
			r.h.files[registryFile] = file
		}
		return readFile(name)
	}
	if err := verify(good); err != nil || len(looks) != 2 || looks[1].Sub(looks[0]) < 500*time.Millisecond {
		t.Errorf("a file that is right at the second look: %v after looks at %v, want them half a second apart", err, looks)
	}
	r.h.files[registryFile] = dkFile{Mode: 0o600, Data: []byte("{}\n")}
	if err := verify(good); err == nil {
		t.Error("a file without the entry passes")
	}
}

// A sign-in changes no container: it does not wait for a pull, which holds the
// module's lock for as long as it takes, nor does it close the undo of the change
// before it.
func TestRegistryLoginBesideAPull(t *testing.T) {
	r := newRegistryRig(t)
	ctx := context.Background()
	apply := func(action, in string) core.ChangeView {
		t.Helper()
		pv, err := r.eng.Plan(ctx, registryAdmin, core.ActionRef{Name: action, Version: 1}, json.RawMessage(in), core.PlanOptions{})
		if err != nil {
			t.Fatal(err)
		}
		v, err := r.eng.Apply(ctx, registryAdmin, pv.PlanID, core.ApplyOptions{Confirmation: pv.Confirmation})
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	r.h.docker.put(dkContainer("web", dkRunning))
	stop := apply("docker.container.stop", `{"container":"web"}`)
	r.signIn("ghcr.io", "acme", "right")
	if v := r.undo(stop.ID); v.State != core.StateReverted {
		t.Errorf("the undo of the change before a sign-in ended %s: %+v", v.State, v.Error)
	}

	pulling, done := make(chan struct{}), make(chan struct{})
	r.h.docker.pulls["busybox:1.37"] = []dockerapi.PullMessage{{Status: "Pulling from library/busybox"}}
	r.h.docker.onRequest = func(string, dockerapi.RegistryAuth) error {
		close(pulling)
		<-done
		return nil
	}
	pull := apply("docker.image.pull", `{"image":"busybox:1.37"}`)
	select {
	case <-pulling:
	case <-time.After(10 * time.Second):
		t.Fatal("the pull did not start")
	}
	if n := r.count("SELECT count(*) FROM core_locks WHERE key = 'docker'"); n != 1 {
		t.Errorf("%d changes hold the module's lock, want the pull", n)
	}
	r.signIn("quay.io", "acme", "right")
	close(done)
	if v := r.ended(pull.ID); v.State != core.StateCompleted {
		t.Errorf("the pull ended %s: %+v", v.State, v.Error)
	}
}
