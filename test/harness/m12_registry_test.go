//go:build harness

package harness

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/docker"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine"
	"github.com/darkraise/darkpanel/internal/modules/docker/imagecheck"
	"github.com/darkraise/darkpanel/internal/modules/docker/registryauth"
	"github.com/darkraise/darkpanel/internal/modules/stacks"
	"github.com/darkraise/darkpanel/internal/update"
)

const (
	// m12Private is a registry that asks for a sign-in, and m12PrivateApp the
	// repository there. publish moves its tag 1; its tag v1 stays.
	m12Private         = "127.0.0.1:5001"
	m12PrivateApp      = m12Private + "/m12-private"
	m12PrivateUser     = "acme"
	m12PrivateServer   = "m12-private-registry"
	m12PrivateAccounts = "/etc/m12/registry"

	m12PrivateStack   = "m12-private-stack"
	m12PrivateProject = "m12-private-project"
	m12PrivateFile    = m12Dir + "/" + m12PrivateProject + "/compose.yaml"
	m12PrivateCompose = "docker compose --project-directory " + m12Dir + "/" + m12PrivateProject +
		" -p " + m12PrivateProject + " -f " + m12PrivateFile + " "

	// m12SignInFile gives Compose the host's sign-ins.
	m12SignInDir  = engine.DockerConfigDir
	m12SignInFile = m12SignInDir + "/config.json"
)

// registrySignIn: whatever pulls an image of a registry with passwords fails
// without the host's sign-in, says why, and goes through with it. No stack
// reaches the file that holds the password, and a sign-in that the registry
// takes no more is replaced without anybody checking the images again. The last
// one stays for the uninstall to delete.
func (r *m12Run) registrySignIn(t *testing.T) {
	r.waitUsable(t, "docker")
	r.registry(t)
	r.publish(t, "m12-private", "1", "1", m12Forever)
	password := r.privateRegistry(t)
	m4cWrite(r.ctx, t, r.f.agent, m12PrivateFile, m12StackFile(m12PrivateApp+":1"))
	t.Cleanup(func() { _, _ = r.f.agent.Run(r.ctx, "sudo "+m12PrivateCompose+"down") })
	commit := r.commit(t, m12PrivateStack, m12StackFile(m12PrivateApp+":v1"))
	r.stack(t, m12PrivateStack, stacks.CreateInput{Name: m12PrivateStack})

	pull := docker.ImagePullInput{Image: m12PrivateApp + ":1"}
	step := func(name string, gate bool, run func(t *testing.T)) m12Step {
		return m12Step{name, gate, func(t *testing.T) {
			t.Cleanup(func() { r.registryFacts(t) })
			run(t)
		}}
	}
	m12Steps(t, []m12Step{
		step("refused", false, func(t *testing.T) {
			r.needsSignIn(t, "docker.image.pull", pull, pull.Image)
			r.needsSignIn(t, "stacks.stack.deploy", stacks.DeployInput{Name: m12PrivateStack, Commit: commit},
				"the image of service app in project "+m12PrivateStack)
		}),
		step("signed-in", true, func(t *testing.T) {
			r.signIn(t, password)
			r.apply(t, "docker.image.pull", pull, nil)
			r.deploy(t, m12PrivateStack, commit)
			r.waitRunning(t, m12PrivateStack+"-app-1", true, time.Minute)
		}),
		step("update", false, func(t *testing.T) { r.registryUpdate(t, password) }),
		step("env-file", false, func(t *testing.T) { r.registryEnvFile(t, password) }),
		step("expired", false, r.registryExpired),
	})
}

// privateRegistry runs a second registry on the storage of the one that
// registry started, until the test ends: what publish pushes there is here too,
// for one account, whose password it returns.
func (r *m12Run) privateRegistry(t *testing.T) string {
	t.Helper()
	password := r.newPassword(t)
	r.root(t, "docker run -d --name "+m12PrivateServer+" --volumes-from m12-registry -p "+m12Private+":5000 -v "+m12PrivateAccounts+":/auth:ro"+
		" -e REGISTRY_AUTH=htpasswd -e REGISTRY_AUTH_HTPASSWD_REALM=m12 -e REGISTRY_AUTH_HTPASSWD_PATH=/auth/htpasswd registry:2")
	t.Cleanup(func() { _, _ = r.f.agent.Run(r.ctx, "sudo docker rm -f "+m12PrivateServer) })
	if err := eventually(r.ctx, time.Minute, func(ctx context.Context) error {
		got, err := r.f.agent.Run(ctx, "curl -sS -o /dev/null -w '%{http_code}' http://"+m12Private+"/v2/")
		if err == nil && got != "401" {
			err = fmt.Errorf("harness: %s answers %s without a sign-in, want 401", m12Private, got)
		}
		return err
	}); err != nil {
		t.Fatalf("%v\n%s", err, r.root(t, "docker logs --tail 40 "+m12PrivateServer+" 2>&1"))
	}
	return password
}

// newPassword replaces the password of the private registry's account. The
// registry reads a changed file at its next request.
func (r *m12Run) newPassword(t *testing.T) string {
	t.Helper()
	password := rand.Text()
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	r.root(t, "mkdir -p "+m12PrivateAccounts)
	r.put(t, m12PrivateAccounts+"/htpasswd", "0600", fmt.Appendf(nil, "%s:%s\n", m12PrivateUser, hash))
	return password
}

// signIn signs the host in to the private registry, or replaces its sign-in.
func (r *m12Run) signIn(t *testing.T, password string) {
	t.Helper()
	r.stepUp(t)
	var out docker.RegistryLogin
	r.apply(t, "docker.registry.login", docker.RegistryLoginInput{Registry: m12Private, User: m12PrivateUser, Password: password}, &out)
	if out.State != registryauth.Accepted {
		t.Errorf("the sign-in to a registry that looks at passwords is stored as %q, want %s", out.State, registryauth.Accepted)
	}
}

// needsSignIn requires that action fails because the registry asks for a
// sign-in to what.
func (r *m12Run) needsSignIn(t *testing.T, action string, input any, what string) {
	t.Helper()
	ch, err := m4ApplySettled(r.ctx, r.f.api, r.f.agentID, action, input)
	if err != nil {
		t.Errorf("without a sign-in: %v", err)
		return
	}
	want := m12Private + " refused " + what + ": it asks for a sign-in"
	if ch.State != core.StateFailed || ch.Error == nil || ch.Error.Code != string(errcode.DockerRegistryRefused) || !strings.HasPrefix(ch.Error.Message, want) {
		t.Errorf("without a sign-in %s ended %s: %s; want it %s with %s and a message that begins %q",
			action, ch.State, m3JSON(ch.Error), core.StateFailed, errcode.DockerRegistryRefused, want)
	}
}

// holdsSignIn requires that root alone reads the file of the sign-ins, which
// holds the private registry's with password and no other.
func (r *m12Run) holdsSignIn(t *testing.T, password string) {
	t.Helper()
	if got := r.root(t, "stat -c '%F %a %U:%G' "+m12SignInFile); got != "regular file 600 root:root" {
		t.Errorf("%s is a %s, want a regular file 600 root:root", m12SignInFile, got)
	}
	auth := base64.StdEncoding.EncodeToString([]byte(m12PrivateUser + ":" + password))
	if r.root(t, "cat "+m12SignInFile) != fmt.Sprintf(`{"auths":{%q:{"auth":%q}}}`, m12Private, auth) {
		t.Errorf("%s does not hold the sign-in to %s alone", m12SignInFile, m12Private)
	}
}

// registryUpdate: a sign-out takes the file away, and an update is refused and
// leaves the project as it was; after a sign-in it goes through. A run of
// Compose puts the file right first.
func (r *m12Run) registryUpdate(t *testing.T, password string) {
	const app = m12PrivateProject + "-app-1"
	r.root(t, m12PrivateCompose+"up -d")
	m4cWaitProject(r.ctx, t, r.f, m12PrivateProject, func(p docker.Project) error {
		if p.Running != 1 {
			return fmt.Errorf("harness: %d containers of %s run, want 1", p.Running, m12PrivateProject)
		}
		return nil
	})
	r.publish(t, "m12-private", "2", "1", m12Forever)

	r.apply(t, "docker.registry.logout", docker.RegistryLogoutInput{Registry: m12Private}, nil)
	if left := r.root(t, "ls -A "+m12SignInDir); left != "" {
		t.Errorf("after the sign-out %s holds %s", m12SignInDir, left)
	}
	in := docker.ComposeUpdateInput{Project: m12PrivateProject}
	r.needsSignIn(t, "docker.compose.update", in, "the image of service app in project "+m12PrivateProject)
	r.waitRunning(t, app, true, time.Minute)
	if got := r.version(t, app); got != "1" {
		t.Errorf("after the refused update the project runs version %q, want 1", got)
	}

	r.signIn(t, password)
	var out docker.ComposeUpdated
	r.apply(t, "docker.compose.update", in, &out)
	if got := r.version(t, app); got != "2" || !slices.Equal(out.Changed, []string{"app"}) {
		t.Errorf("the update changed %q and the project runs version %q, want app and 2", out.Changed, got)
	}

	// An older agent writes {} here, and root may have opened the file to others.
	r.root(t, "echo '{}' > "+m12SignInFile+" && chmod 0644 "+m12SignInFile)
	r.apply(t, "docker.compose.pull", docker.ComposeInput{Project: m12PrivateProject}, nil)
	r.holdsSignIn(t, password)
}

// registryEnvFile: no stack gets the file of the sign-ins as its environment
// by the home directory that an older agent gave Compose. An untrusted one is
// refused, and for a trusted one the path leads into its checkout.
func (r *m12Run) registryEnvFile(t *testing.T, password string) {
	// Not required, so that Compose goes on without the file.
	commit := r.commit(t, m12PrivateStack, m12StackFile(m12PrivateApp+":v1",
		`    env_file: [{path: "~/config.json", format: raw, required: false}]`))
	_, err := m4Plan(r.ctx, r.f.api, r.f.agentID, "stacks.stack.deploy", stacks.DeployInput{Name: m12PrivateStack, Commit: commit})
	if err := m11xRefused(err, string(errcode.StacksRestricted)); err != nil {
		t.Errorf("an untrusted stack with ~/config.json as its env_file: %v", err)
	}

	r.signIn(t, password)
	r.apply(t, "stacks.stack.trust", stacks.TrustInput{Name: m12PrivateStack}, nil)
	r.deploy(t, m12PrivateStack, commit)
	r.holdsSignIn(t, password)
	env, err := r.container(r.ctx, m12PrivateStack+"-app-1", "{{json .Config.Env}}")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(env, "auths") {
		t.Errorf("a trusted stack with ~/config.json as its env_file got %s as its environment", m12SignInFile)
	}
}

// registryExpired: a check tells that the registry takes the host's sign-in no
// more. After a new one the image is checked by itself.
func (r *m12Run) registryExpired(t *testing.T) {
	const ref = m12PrivateApp + ":1"
	password := r.newPassword(t)
	var u docker.ImageUpdates
	r.read(t, "docker.images.check", docker.ImagesCheckInput{Force: true}, &u)
	if x := m12Reference(u, ref); x.Reason != imagecheck.ReasonSignInRefused || !slices.Equal(u.RefusedSignIns, []string{m12Private}) {
		t.Errorf("with another password at the registry a check reads %s and the refused sign-ins %q; want the reason %q and %s",
			m3JSON(x), u.RefusedSignIns, imagecheck.ReasonSignInRefused, m12Private)
	}

	r.signIn(t, password)
	r.eventually(t, time.Minute, func(ctx context.Context) error {
		u = docker.ImageUpdates{}
		err := r.f.api.Read(ctx, r.f.agentID, "docker.images.updates/v1", struct{}{}, &u)
		if x := m12Reference(u, ref); err == nil && x.Status != imagecheck.Current {
			err = fmt.Errorf("harness: after the new sign-in the last check reads %s, want %s without a check that anybody asked for", m3JSON(x), imagecheck.Current)
		}
		return err
	})
	r.holdsSignIn(t, password)
}

func m12Reference(u docker.ImageUpdates, ref string) docker.ImageReference {
	i := slices.IndexFunc(u.References, func(x docker.ImageReference) bool { return x.Ref == ref })
	if i < 0 {
		return docker.ImageReference{}
	}
	return u.References[i]
}

// registryFacts logs, once t failed, what no message of Darkpanel shows: the
// words of the registry, Docker and Compose, by which it tells a refusal. Words
// that it reads wrong belong into the tests of dockerapi.ClassifyRegistry and
// dockerapi.RegistryDenied.
func (r *m12Run) registryFacts(t *testing.T) {
	if !t.Failed() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	out, err := r.f.agent.Run(ctx, "sudo bash -c "+m3Quote(`exec 2>&1
part() { printf '\n== %s\n' "$*"; }
part Docker, Compose and the image store
docker version --format '{{.Server.Version}}'; docker compose version --short; docker info --format '{{.DriverStatus}}'
part containers
docker ps -a --format '{{.Names}} {{.Image}} {{.Status}}'
part the file of the sign-ins, without their passwords
ls -la `+m12SignInDir+`; sed -E 's/("auth":")[^"]*/\1.../g' `+m12SignInFile+`
for config in "$(mktemp -d)" `+m12SignInDir+`; do
	part a pull of Compose with the configuration in "$config"
	HOME= DOCKER_CONFIG=$config `+m12PrivateCompose+`pull 2>&1 | cat -A
done
part the private registry
docker logs --tail 40 `+m12PrivateServer+`
part the journal of Docker
journalctl -u docker --no-pager -n 40
part the journal of Darkpanel
journalctl -u `+update.AgentUnit+` -u 'darkpanel-task-*' --no-pager -n 80`))
	t.Logf("what the host says (%v):\n%s", err, out)
	var l docker.RegistryList
	err = r.f.api.Read(ctx, r.f.agentID, "docker.registry.list/v1", struct{}{}, &l)
	t.Logf("docker.registry.list answers %s (%v)", m3JSON(l), err)
}
