package stacks

import (
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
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

// A registry that refuses the pull of a deploy or an update has touched no
// container. It would refuse an up too, for a service with pull_policy: always,
// so putting the stack back runs none.
func TestRegistryRefusesThePull(t *testing.T) {
	for name, run := range map[string]func(r *deployRig) (core.Effect, error){
		"a deploy":  func(r *deployRig) (core.Effect, error) { _, e, err := r.deploy("shop", c2); return e, err },
		"an update": func(r *deployRig) (core.Effect, error) { _, e, err := r.update("shop"); return e, err },
	} {
		t.Run(name, func(t *testing.T) {
			r := newDeployRig(t)
			r.w.commit(c1, map[string]string{"compose.yaml": webCompose})
			r.w.commit(c2, map[string]string{"compose.yaml": webCompose + "    restart: always\n"})
			r.mustDeploy("shop", c1)
			first := r.w.running("shop")["web"]
			r.w.refused = func(c composeCall) []byte {
				if strings.HasPrefix(c.verb, "config") {
					return nil
				}
				r.w.mu.Lock()
				r.w.tags["nginx:1"] = "sha256:pulled"
				r.w.mu.Unlock()
				return registryauthtest.Denied("nginx:1")
			}
			at := r.w.mark()
			e, err := run(r)
			wantCode(t, err, errcode.DockerRegistryRefused)
			if detail := errcode.From(err).Detail; !strings.Contains(detail, "were put back") || strings.Contains(detail, "failed too") {
				t.Errorf("error %q, want the images put back", detail)
			}
			if e.State != core.EffectSkipped || r.deployedNow("shop") != c1 || strings.Contains(r.repoFile("shop", "compose.yaml"), "always") {
				t.Errorf("the effect is %s and commit %s deployed, want it skipped and c1 checked out", e.State, r.deployedNow("shop"))
			}
			if got := r.w.running("shop")["web"]; got != first || r.w.tags["nginx:1"] != first || !slices.Contains(r.w.since(at), "tag "+first+" nginx:1") {
				t.Errorf("web runs %s and nginx:1 names %s after %q, want both %s", got, r.w.tags["nginx:1"], r.w.since(at), first)
			}
		})
	}
}
