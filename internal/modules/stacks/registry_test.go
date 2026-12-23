package stacks

import (
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/modules/docker/registryauth"
	"github.com/darkraise/darkpanel/internal/modules/docker/registryauth/registryauthtest"
)

// Every deploy, update and undo of a stack finds the host's sign-ins, whatever an
// agent that stopped left of their file, and with the docker module off too.
func TestRegistryCompose(t *testing.T) {
	r := newDeployRig(t)
	r.exec("INSERT INTO core_meta (key, value) VALUES ('module_enabled.docker', '0')")
	r.w.commit(c1, map[string]string{"compose.yaml": webCompose})
	r.w.commit(c2, map[string]string{"compose.yaml": webCompose + "    restart: always\n"})
	var found []string
	r.w.onCompose = func(c composeCall) {
		if verb, _, _ := strings.Cut(c.verb, " "); verb == "pull" || verb == "up" {
			found = append(found, verb+" "+r.signIns.Entries()[registryauth.Key(registryauth.Hub)])
		}
	}
	ran := func(what string, err error, want ...string) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if !slices.Equal(found, want) {
			t.Errorf("%s: Compose found %q, want %q", what, found, want)
		}
		found = nil
	}
	signIn := func(password string) { registryauthtest.SignIn(t, r.env, registryauth.Hub, password) }
	signIn("one")
	r.mustDeploy("shop", c1)
	ran("a first deploy", nil, "pull one", "up one")
	signIn("two")
	e := r.mustDeploy("shop", c2)
	ran("a deploy", nil, "pull two", "up two")
	signIn("three")
	ran("its undo", r.undo(e, rigAdmin), "up three")
	signIn("four")
	_, _, err := r.update("shop")
	ran("an update", err, "pull four", "up four")
}
