package npm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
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

// thPulls are the module's pulls of an image that the host does not have.
func thPulls(h *thHost) map[string]func(env core.Env) error {
	return map[string]func(env core.Env) error{
		"deploy": func(env core.Env) error {
			_, err := h.nm().instanceDeploy().Handler.Apply(context.Background(), env, dpInput(dpEmail))
			return err
		},
		"upgrade": func(env core.Env) error {
			return instanceUpgradeHandler{n: h.nm()}.pull(context.Background(), env, "jc21/nginx-proxy-manager:2.13.5")
		},
	}
}

// Docker Hub limits what it gives to nobody in particular, so each pull is made
// with the host's sign-in to it, and goes on without one that it takes no more.
func TestRegistryPull(t *testing.T) {
	for name, c := range map[string]struct {
		password, state string // of the sign-in, "" is none; Docker Hub takes "right"
		private         bool
		sent            []string
		now             string
		text            string // "" is a pull that works
	}{
		"nothing stored":    {"", "", false, []string{""}, "", ""},
		"signed in":         {"right", registryauth.Accepted, true, []string{"right"}, registryauth.Accepted, ""},
		"no longer":         {"old", registryauth.Accepted, false, []string{"old", ""}, registryauth.Refused, ""},
		"set aside":         {"old", registryauth.Refused, false, []string{""}, registryauth.Refused, ""},
		"accepted again":    {"right", registryauth.Refused, true, []string{"", "right"}, registryauth.Accepted, ""},
		"refused all along": {"old", registryauth.Accepted, true, []string{"old", ""}, registryauth.Refused, ": it no longer accepts the sign-in stored on this host; turn the docker module on to change its sign-ins"},
	} {
		for action := range thPulls(newTHHost(t)) {
			h := newTHHost(t)
			if _, err := h.db.Writer().Exec("INSERT INTO core_meta (key, value) VALUES ('module_enabled.docker', '0')"); err != nil {
				t.Fatal(err)
			}
			env := h.env("c1")
			if c.password != "" {
				registryauthtest.SignIn(t, env, registryauth.Hub, c.password)
				if _, err := h.db.Writer().Exec("UPDATE docker_registry_logins SET state = ?", c.state); err != nil {
					t.Fatal(err)
				}
			}
			h.clock.Advance(time.Hour)
			request, sent := h.docker.Serve("right", c.private)
			h.docker.onPull = func(auth dockerapi.RegistryAuth) error {
				if auth.Password != "" && (auth.Username != "acme" || auth.ServerAddress != registryauth.Key(registryauth.Hub)) {
					t.Errorf("%s: the pull is made as %s at %s", action, auth.Username, auth.ServerAddress)
				}
				return request(auth)
			}
			err := thPulls(h)[action](env)
			if e := errcode.From(err); c.text == "" && err != nil || c.text != "" && (e.Code != errcode.DockerRegistryRefused ||
				!strings.HasPrefix(e.Detail, "Docker Hub refused jc21/nginx-proxy-manager:") || !strings.HasSuffix(e.Detail, c.text)) {
				t.Errorf("%s, %s: %v, want %q", action, name, err, c.text)
			}
			if got, now := sent(), registryauthtest.State(t, env, registryauth.Hub); !slices.Equal(got, c.sent) || now != c.now {
				t.Errorf("%s, %s: requests with %q, then the sign-in is %q; want %q and %q", action, name, got, now, c.sent, c.now)
			}
			want := map[string]string{}
			if c.now == registryauth.Accepted {
				want[registryauth.Key(registryauth.Hub)] = c.password
			}
			if got := h.signIns.Entries(); len(got) > 0 && !maps.Equal(got, want) {
				t.Errorf("%s, %s: the file holds %q, want %q", action, name, got, want)
			}
		}
	}
}

// The registry repeats the password in whatever it answers. Nothing that the
// module returns, journals or logs does.
func TestRegistryNoSecrets(t *testing.T) {
	const password = "m1-registry-password"
	for _, about := range []string{"unauthorized: ", "strange: "} {
		for action := range thPulls(newTHHost(t)) {
			h := newTHHost(t)
			var log bytes.Buffer
			env := h.env("c1")
			env.Log = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
			registryauthtest.SignIn(t, env, registryauth.Hub, password)
			said := func(words string) error {
				return &dockerapi.APIError{StatusCode: 500, Message: words + strings.Join(registryauthtest.Forms(password), " ")}
			}
			h.docker.Answer = func(dockerapi.RegistryAuth) error { return said(about) }
			h.docker.onPull = func(dockerapi.RegistryAuth) error { return said("denied: ") }
			err := thPulls(h)[action](env)
			if err == nil {
				t.Fatalf("%s: a refused pull went through", action)
			}
			b, _ := json.Marshal([]any{err.Error(), errcode.From(err), h.journal.effects(), log.String()})
			for e := err; e != nil; e = errors.Unwrap(e) {
				b = append(b, e.Error()...)
			}
			for _, form := range registryauthtest.Forms(password) {
				if bytes.Contains(b, []byte(form)) {
					t.Errorf("%s after %q: the password is in %s", action, about, b)
				}
			}
			if about == "strange: " && !strings.Contains(log.String(), "strange: [redacted]") {
				t.Errorf("%s: the log %q has nothing of an answer that the Engine does not know", action, log.String())
			}
		}
	}
}
