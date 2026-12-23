package headscale

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/docker/registryauth"
	"github.com/darkraise/darkpanel/internal/modules/docker/registryauth/registryauthtest"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// TestRegistryPull: the image is pulled with the host's sign-in to its registry, and without one that the registry takes
// no more. The registry repeats a wrong password in what it answers, and nothing that the module returns, journals or
// logs does.
func TestRegistryPull(t *testing.T) {
	const registry = "ghcr.io"
	for name, c := range map[string]struct {
		password string // of the sign-in, "" is none; the registry takes "right"
		private  bool
		sent     []string
		now      string
		text     string // "" is a pull that works
	}{
		"nothing stored":    {"", false, []string{""}, "", ""},
		"signed in":         {"right", true, []string{"right"}, registryauth.Accepted, ""},
		"no longer":         {"m14-old-password", false, []string{"m14-old-password", ""}, registryauth.Refused, ""},
		"refused all along": {"m14-old-password", true, []string{"m14-old-password", ""}, registryauth.Refused, "ghcr.io refused " + Image + ": it no longer accepts the sign-in stored on this host"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			env := core.Env{DB: r.db, Sealer: coretest.Sealer{}, Clock: r.clock}
			if c.password != "" {
				registryauthtest.SignIn(t, env, registry, c.password)
			}
			r.clock.Advance(time.Hour)
			request, sent := r.docker.Serve("right", c.private)
			r.docker.onPull = func(auth dockerapi.RegistryAuth) error {
				if auth.Password != "" && (auth.Username != "acme" || auth.ServerAddress != registryauth.Key(registry)) {
					t.Errorf("the pull is made as %s at %s", auth.Username, auth.ServerAddress)
				}
				return request(auth)
			}
			ch := r.apply("server.run", wire.RunInput{Domain: rigDomain})
			if c.text == "" && ch.State != core.StateCompleted ||
				c.text != "" && (ch.State != core.StateFailed || ch.Error.Code != string(errcode.DockerRegistryRefused) || !strings.Contains(ch.Error.Message, c.text)) {
				t.Errorf("the deployment ended %s: %+v, want %q", ch.State, ch.Error, c.text)
			}
			if got, now := sent(), registryauthtest.State(t, env, registry); !slices.Equal(got, c.sent) || now != c.now {
				t.Errorf("pulls with %q, then the sign-in is %q; want %q and %q", got, now, c.sent, c.now)
			}
			want := map[string]string{}
			if c.now == registryauth.Accepted {
				want[registryauth.Key(registry)] = c.password
			}
			if got := r.signIns.Entries(); len(got) > 0 && !maps.Equal(got, want) {
				t.Errorf("the file holds %q, want %q", got, want)
			}
			if c.now != registryauth.Refused {
				return
			}
			told, err := json.Marshal([]any{ch, r.journal.Entries(), r.log.String()})
			if err != nil {
				t.Fatal(err)
			}
			for _, form := range registryauthtest.Forms(c.password) {
				if strings.Contains(string(told), form) {
					t.Errorf("the password is in %s", told)
				}
			}
		})
	}
}
