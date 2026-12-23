//go:build harness

package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/backups"
	"github.com/darkraise/darkpanel/internal/modules/backups/controller"
	"github.com/darkraise/darkpanel/internal/modules/databases"
	"github.com/darkraise/darkpanel/internal/modules/docker"
	"github.com/darkraise/darkpanel/internal/modules/stacks"
	"github.com/darkraise/darkpanel/internal/paths"
	"github.com/darkraise/darkpanel/internal/platform"
	"github.com/darkraise/darkpanel/internal/update"
)

const (
	m12Registry = "localhost:5000"
	m12App      = "m12-app"
	m12Auto     = "m12-auto"
	// m12AppImage is what the stacks run, by the tag that publish moves.
	m12AppImage = m12Registry + "/m12-stack:1"
	m12Busybox  = "busybox:1.36"
)

// m12Forever and m12Broken are image entry points: one that runs until it is
// stopped, and one that fails at once.
const (
	m12Forever = `["tail","-f","/dev/null"]`
	m12Broken  = `["false"]`
)

// registry runs an empty registry on the agent's VM until the test ends.
func (r *m12Run) registry(t *testing.T) {
	t.Helper()
	for _, image := range []string{"registry:2", m12Busybox} {
		r.retry(t, "docker pull --quiet "+image)
	}
	r.root(t, "docker run -d --name m12-registry -p 127.0.0.1:5000:5000 registry:2")
	t.Cleanup(func() { _, _ = r.f.agent.Run(r.ctx, "sudo docker rm -f m12-registry") })
	r.eventually(t, time.Minute, func(ctx context.Context) error {
		_, err := r.f.agent.Run(ctx, "curl -fsS http://127.0.0.1:5000/v2/")
		return err
	})
}

// publish makes the image name:<version>, whose label m12 is its version, and
// points the registry's name:<tag> at it. The host keeps the image it has for
// name:<tag>, as when somebody else pushes.
func (r *m12Run) publish(t *testing.T, name, version, tag, entrypoint string) {
	t.Helper()
	ref := m12Registry + "/" + name + ":v" + version
	manifests := "http://127.0.0.1:5000/v2/" + name + "/manifests/"
	r.root(t, `set -e
id=$(docker create `+m12Busybox+`)
docker commit --change 'LABEL m12=`+version+`' --change 'ENTRYPOINT `+entrypoint+`' --change 'CMD []' "$id" `+ref+` >/dev/null
docker rm "$id" >/dev/null
docker push --quiet `+ref+` >/dev/null
curl -fsS -D /run/m12-head -o /run/m12-manifest -H 'Accept: application/vnd.oci.image.index.v1+json, application/vnd.oci.image.manifest.v1+json' \
	-H 'Accept: application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.docker.distribution.manifest.v2+json' `+manifests+`v`+version+`
kind=$(tr -d '\r' < /run/m12-head | awk 'tolower($1) == "content-type:" {print $2}')
curl -fsS -X PUT -H "Content-Type: $kind" --data-binary @/run/m12-manifest `+manifests+tag)
}

// version is the label publish gave the image that the container name runs.
func (r *m12Run) version(t *testing.T, name string) string {
	t.Helper()
	v, err := r.container(r.ctx, name, `{{index .Config.Labels "m12"}}`)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// m12StackFile is a Compose file whose service app runs image with service,
// further lines of its definition.
func m12StackFile(image string, service ...string) string {
	return "services:\n  app:\n    image: " + image + "\n    init: true\n" + strings.Join(append(service, ""), "\n")
}

// stack creates the stack of in from m12git's repository repo and lets its
// deploy key read the repository.
func (r *m12Run) stack(t *testing.T, repo string, in stacks.CreateInput) {
	t.Helper()
	in.URL, in.Auth, in.KnownHosts = "ssh://m12git@127.0.0.1/home/m12git/"+repo+".git", "key", r.hostKey(t)
	var made stacks.CreateOutput
	r.apply(t, "stacks.stack.create", in, &made)
	r.authorize(t, "m12git", made.PublicKey)
}

// fetch asks for a fetch of a stack. The controller fetches a new stack by
// itself too; while that one runs, the answer is what the last one found.
func (r *m12Run) fetch(t *testing.T, name string) (f stacks.FetchOutput) {
	t.Helper()
	r.eventually(t, 2*time.Minute, func(ctx context.Context) error {
		r.read(t, "stacks.stack.fetch", stacks.FetchInput{Name: name}, &f)
		if f.Result == "" {
			return fmt.Errorf("harness: another fetch of %s is running", name)
		}
		return nil
	})
	return f
}

func (r *m12Run) deploy(t *testing.T, name, commit string) {
	t.Helper()
	r.apply(t, "stacks.stack.deploy", stacks.DeployInput{Name: name, Commit: commit}, nil)
}

func (r *m12Run) detail(t *testing.T, name string) stacks.StackDetail {
	t.Helper()
	var d stacks.StackDetail
	r.read(t, "stacks.stack.get", stacks.GetInput{Name: name}, &d)
	return d
}

// m12StackEnv are values that a .env file, Compose and a shell each could
// change on the way to the container.
var m12StackEnv = map[string]string{
	"V_DOLLAR": "a$b", "V_HASH": "#x", "V_QUOTE": `say "hi"`, "V_WORDS": "two words", "V_BACKSLASH": `mid\dle`, "V_CR": "a\rb",
}

func m12StackDir(name string) string { return stacks.TreeDir + "/" + name }

// stacks: a stack is cloned over SSH, deployed, refused, rolled back and
// updated with its data kept, and another follows its branch by itself.
func (r *m12Run) stacks(t *testing.T) {
	r.registry(t)
	r.publish(t, "m12-stack", "1", "1", m12Forever)

	// good is the service of every commit of m12-app that runs.
	good := []string{"    restart: unless-stopped", `    volumes: ["${DARKPANEL_STACK_DATA}/db:/m12"]`, "    environment:"}
	for _, name := range slices.Sorted(maps.Keys(m12StackEnv)) {
		good = append(good, "      "+name+": ${"+name+"}")
	}
	file := m12StackFile(m12AppImage, good...)
	var deployed, pushed, data string
	m12Steps(t, []m12Step{
		{"auto-commit", false, func(t *testing.T) { pushed, data = r.stackAutoCommit(t) }},
		{"first", true, func(t *testing.T) { deployed = r.stackFirst(t, file) }},
		{"refused", false, func(t *testing.T) { r.stackRefused(t, file, deployed) }},
		{"rolled-back", false, func(t *testing.T) { r.stackRolledBack(t, good, deployed) }},
		{"checkout", false, r.stackCheckout},
		// Before the steps that freeze a task unit: this deploy is one.
		{"auto", false, func(t *testing.T) { r.stackAuto(t, pushed, data) }},
		{"agent-restart", false, func(t *testing.T) { r.stackAgentRestart(t, file) }},
		{"silent-server", false, r.stackSilentServer},
	})
}

// stackFirst: the values set before the first deploy reach the container byte
// for byte, the .env file is root's alone, and root owns the data directory.
func (r *m12Run) stackFirst(t *testing.T, file string) string {
	commit := r.commit(t, m12App, file)
	one := 1
	r.stack(t, m12App, stacks.CreateInput{Name: m12App, HealthWaitMinutes: &one})
	r.stepUp(t)
	r.apply(t, "stacks.stack.set-secrets", stacks.SecretsInput{Name: m12App, Env: m12StackEnv}, nil)
	r.deploy(t, m12App, commit)
	r.waitRunning(t, m12App+"-app-1", true, time.Minute)

	raw, err := r.container(r.ctx, m12App+"-app-1", "{{json .Config.Env}}")
	if err != nil {
		t.Fatal(err)
	}
	var env []string
	if err := json.Unmarshal([]byte(raw), &env); err != nil {
		t.Fatal(err)
	}
	for name, value := range m12StackEnv {
		if !slices.Contains(env, name+"="+value) {
			t.Errorf("the container's environment %q lacks %s with the value %q", env, name, value)
		}
	}
	dir := m12StackDir(m12App)
	if got := r.root(t, "stat -c '%a %U:%G' "+dir+"/.env"); got != "600 root:root" {
		t.Errorf("%s/.env is %s, want 600 root:root", dir, got)
	}
	if got := r.root(t, "stat -c '%F %U:%G' "+dir+"/data "+dir+"/data/db | sort -u"); got != "directory root:root" {
		t.Errorf("the data directories of %s are %q, want directories of root", m12App, got)
	}
	r.root(t, "docker exec "+m12App+"-app-1 sh -c 'echo kept > /m12/note.txt'")
	return commit
}

// stackKept requires that m12-app still runs commit with its data.
func (r *m12Run) stackKept(t *testing.T, after, commit string) stacks.StackDetail {
	t.Helper()
	r.waitRunning(t, m12App+"-app-1", true, time.Minute)
	if got := r.root(t, "docker exec "+m12App+"-app-1 cat /m12/note.txt"); got != "kept" {
		t.Errorf("after %s the stack's data reads %q", after, got)
	}
	d := r.detail(t, m12App)
	if d.Deployed != commit {
		t.Errorf("after %s the stack runs commit %s, want %s", after, d.Deployed, commit)
	}
	if got := r.root(t, "git -C "+m12StackDir(m12App)+"/repo rev-parse HEAD"); got != commit {
		t.Errorf("after %s the checkout holds commit %s, want %s", after, got, commit)
	}
	return d
}

// stackRefused: a commit that asks for the host's network is refused by
// service and key, and neither a symlink in the repository nor one planted in
// the data directory leads anywhere.
func (r *m12Run) stackRefused(t *testing.T, file, deployed string) {
	plan := func(commit string) error {
		_, err := m4Plan(r.ctx, r.f.api, r.f.agentID, "stacks.stack.deploy", stacks.DeployInput{Name: m12App, Commit: commit})
		return err
	}
	err := plan(r.commit(t, m12App, m12StackFile(m12AppImage, "    network_mode: host")))
	if err := m11xRefused(err, string(errcode.StacksRestricted)); err != nil {
		t.Errorf("a stack on the host's network: %v", err)
	}
	var refused *APIError
	want := errcode.FieldError{Path: "/services/app/network_mode", Message: "compose.yaml"}
	if errors.As(err, &refused) && !slices.Equal(refused.Fields, []errcode.FieldError{want}) {
		t.Errorf("the refusal's fields are %+v, want %+v", refused.Fields, want)
	}

	err = plan(r.commit(t, m12App, m12StackFile(m12AppImage, "    env_file: [link.env]"), "ln -s /etc/shadow link.env"))
	if err := m11xRefusedWith(err, string(errcode.InvalidInput), "is not a regular file or directory"); err != nil {
		t.Errorf("a commit that holds a symlink: %v", err)
	}

	planted := m12StackDir(m12App) + "/data/planted"
	r.root(t, "ln -s /etc "+planted)
	commit := r.commit(t, m12App, m12StackFile(m12AppImage, `    volumes: ["${DARKPANEL_STACK_DATA}/planted:/planted"]`), "rm link.env")
	ch, err := m4ApplySettled(r.ctx, r.f.api, r.f.agentID, "stacks.stack.deploy", stacks.DeployInput{Name: m12App, Commit: commit})
	switch {
	case err != nil:
		err = m11xRefused(err, string(errcode.StacksRestricted))
	case ch.State != core.StateFailed || ch.Error == nil || ch.Error.Code != string(errcode.StacksRestricted):
		err = fmt.Errorf("harness: the deploy ended %s: %s", ch.State, m3JSON(ch.Error))
	}
	if err != nil {
		t.Errorf("a data directory that is a symlink to /etc: %v", err)
	}
	if got, err := r.container(r.ctx, m12App+"-app-1", "{{range .Mounts}}{{.Source}} {{end}}"); err != nil || got != m12StackDir(m12App)+"/data/db" {
		t.Errorf("the container mounts %q (%v), want its own data directory alone", got, err)
	}
	r.root(t, "rm "+planted)
	r.stackKept(t, "the refusals", deployed)
	r.commit(t, m12App, file)
}

// stackRolledBack: a commit whose container fails, and one whose image does,
// put the deployed commit back with its data.
func (r *m12Run) stackRolledBack(t *testing.T, good []string, deployed string) {
	r.publish(t, "m12-stack", "broken", "broken", m12Broken)
	service := slices.Clone(good)
	service[0] = `    restart: "no"`
	for what, file := range map[string]string{
		"a broken commit": m12StackFile(m12AppImage, append([]string{"    entrypoint: " + m12Broken}, service...)...),
		"a broken image":  m12StackFile(m12Registry+"/m12-stack:broken", service...),
	} {
		commit := r.commit(t, m12App, file)
		ch, err := m4ApplySettled(r.ctx, r.f.api, r.f.agentID, "stacks.stack.deploy", stacks.DeployInput{Name: m12App, Commit: commit})
		if err != nil {
			t.Fatal(err)
		}
		if ch.State != core.StateFailed || ch.Error == nil || !strings.Contains(ch.Error.Message, "were put back") {
			t.Errorf("the deploy of %s ended %s, want it failed and rolled back: %s", what, ch.State, m3JSON(ch.Error))
		}
		d := r.stackKept(t, what, deployed)
		if len(d.Deploys) == 0 || d.Deploys[0].To != commit || d.Deploys[0].Result != "failed" {
			t.Errorf("the newest deploy after %s is %s, want the failed one of %s", what, m3JSON(d.Deploys[:min(len(d.Deploys), 1)]), commit)
		}
		if got := r.version(t, m12App+"-app-1"); got != "1" {
			t.Errorf("after %s the container runs version %q of the image, want 1", what, got)
		}
	}
}

// stackCheckout: what the container of a trusted stack wrote in the checkout
// outlives a commit that has files in its place, the undo of that deploy, and
// the stack.
func (r *m12Run) stackCheckout(t *testing.T) {
	const name = "m12-checkout"
	repo, file := m12StackDir(name)+"/repo", m12StackFile(m12AppImage, `    volumes: ["./:/m12"]`)
	first := r.commit(t, name, file, "echo default > state.txt")
	r.stack(t, name, stacks.CreateInput{Name: name})
	r.stepUp(t)
	r.apply(t, "stacks.stack.trust", stacks.TrustInput{Name: name}, nil)
	r.deploy(t, name, first)
	in := "docker exec " + name + "-app-1 sh -c "
	r.root(t, in+"'cd /m12 && echo used > state.txt && mkdir db && echo rows > db/1'")
	written := func(where, dir string) {
		t.Helper()
		if got := r.root(t, "cd "+dir+" && cat state.txt db/1"); got != "used\nrows" {
			t.Errorf("%s holds %q, want what the container wrote", where, got)
		}
	}

	second := r.commit(t, name, file+"    working_dir: /tmp\n", "echo next > state.txt", "echo a file > db")
	var out stacks.Deployed
	id := r.apply(t, "stacks.stack.deploy", stacks.DeployInput{Name: name, Commit: second}, &out).ID
	if got := r.root(t, "cat "+repo+"/state.txt "+repo+"/db"); got != "next\na file" {
		t.Errorf("after the deploy the checkout holds %q, want the commit's files", got)
	}
	written("the directory that the deploy names", out.Replaced)
	if err := m4Undo(r.ctx, r.f.api, id); err != nil {
		t.Fatal(err)
	}
	written("after the undo the checkout", repo)
	r.waitRunning(t, name+"-app-1", true, time.Minute)
	if got := r.root(t, in+"'cat /m12/state.txt'"); got != "used" {
		t.Errorf("after the undo the container reads %q", got)
	}

	var gone stacks.Deleted
	r.apply(t, "stacks.stack.delete", stacks.DeleteInput{Name: name}, &gone)
	if !slices.Equal(gone.KeptPaths, []string{repo}) {
		t.Errorf("the delete kept %q, want %s alone", gone.KeptPaths, repo)
	}
	written("after the delete the checkout", repo)
	r.root(t, "rm -rf "+m12StackDir(name))
}

// stackAutoCommit deploys a stack with automatic deploys on, lets its
// container write a file, and pushes a commit that stackAuto expects to run
// once the branch was polled. data is the manifest of the stack's data.
func (r *m12Run) stackAutoCommit(t *testing.T) (pushed, data string) {
	service := []string{"    restart: unless-stopped", `    volumes: ["${DARKPANEL_STACK_DATA}/db:/m12"]`}
	first := r.commit(t, m12Auto, m12StackFile(m12AppImage, service...))
	five := 5
	r.stack(t, m12Auto, stacks.CreateInput{Name: m12Auto, PollMinutes: &five, AutoDeploy: true})
	r.deploy(t, m12Auto, first)
	r.root(t, "docker exec "+m12Auto+"-app-1 sh -c 'echo kept > /m12/note.txt && chown 1234:1234 /m12/note.txt'")
	data = r.manifest(t, m12StackDir(m12Auto)+"/data")
	return r.commit(t, m12Auto, m12StackFile(m12AppImage, append(service, "    working_dir: /tmp")...)), data
}

// stackAuto: the pushed commit is deployed by itself and leaves the files of
// the stack's data as they were.
func (r *m12Run) stackAuto(t *testing.T, pushed, data string) {
	if pushed == "" {
		t.Fatal("no commit was pushed")
	}
	var d stacks.StackDetail
	r.eventually(t, 10*time.Minute, func(ctx context.Context) error {
		d = stacks.StackDetail{}
		if err := r.f.api.Read(ctx, r.f.agentID, "stacks.stack.get/v1", stacks.GetInput{Name: m12Auto}, &d); err != nil {
			return err
		}
		if d.Deployed != pushed || len(d.Deploys) == 0 || d.Deploys[0].Actor != core.ActorAutoDeploy {
			return fmt.Errorf("harness: %s runs %s, fetched %s at %s, last automatic deploy %s; want %s deployed by %s",
				m12Auto, d.Deployed, d.FetchResult, d.FetchedAt, m3JSON(d.Auto), pushed, core.ActorAutoDeploy)
		}
		return nil
	})
	// The commit shows as deployed before the change ends and frees its locks.
	r.completed(t, d.Deploys[0].ChangeID, new(stacks.Deployed))
	if got, err := r.container(r.ctx, m12Auto+"-app-1", "{{.State.Running}} {{.Config.WorkingDir}}"); err != nil || got != "true /tmp" {
		t.Errorf("the container of %s is %q (%v), want it running the pushed commit", m12Auto, got, err)
	}
	m12Same(t, "the data of "+m12Auto+" after the automatic deploy", r.manifest(t, m12StackDir(m12Auto)+"/data"), data)
	if got := r.root(t, "docker exec "+m12Auto+"-app-1 cat /m12/note.txt"); got != "kept" {
		t.Errorf("after the automatic deploy the container reads %q from its data, want kept", got)
	}
	// No more deploys of its own while later steps freeze task units.
	off := false
	r.apply(t, "stacks.stack.edit", stacks.EditInput{Name: m12Auto, AutoDeploy: &off}, nil)
}

// stackAgentRestart: a deploy and an update outlive the agent's restart.
func (r *m12Run) stackAgentRestart(t *testing.T, file string) {
	commit := r.commit(t, m12App, file+"    working_dir: /tmp\n")
	var d stacks.Deployed
	r.acrossRestart(t, "stacks.stack.deploy", stacks.DeployInput{Name: m12App, Commit: commit}, &d)
	if d.To != commit {
		t.Errorf("the deploy across the restart went to %s, want %s", d.To, commit)
	}
	r.stackKept(t, "the deploy across an agent restart", commit)

	r.publish(t, "m12-stack", "2", "1", m12Forever)
	var u stacks.Updated
	r.acrossRestart(t, "stacks.stack.update", stacks.UpdateInput{Name: m12App}, &u)
	if u.Commit != commit || !slices.Equal(u.Changed, []string{"app"}) || r.version(t, m12App+"-app-1") != "2" {
		t.Errorf("the update across the restart answers %s and runs version %s, want app changed to 2", m3JSON(u), r.version(t, m12App+"-app-1"))
	}
	r.stackKept(t, "the update across an agent restart", commit)
}

// stackSilentServer: a Git server that takes connections and never answers
// keeps a fetch running for minutes, and the controller waiting for it. That
// holds up neither the controller nor the agent when a rollout replaces them.
func (r *m12Run) stackSilentServer(t *testing.T) {
	const name, unit = "m12-silent", "m12-silent.service"
	r.root(t, "systemd-run --quiet --collect --unit="+unit+" python3 -c "+m3Quote(`import socket
server, held = socket.create_server(("127.0.0.1", 2222)), []
while True: held.append(server.accept())`))
	t.Cleanup(func() { _, _ = r.f.agent.Run(r.ctx, "sudo systemctl stop "+unit) })
	r.apply(t, "stacks.stack.create", stacks.CreateInput{Name: name, URL: "ssh://m12git@127.0.0.1:2222/home/m12git/silent.git", Auth: "key"}, nil)
	fetching := func(ctx context.Context) error { return r.inUnit(ctx, update.AgentUnit, "/git") }
	r.eventually(t, 2*time.Minute, fetching)
	// 0.3.3 is as good as versionGood, which another step may have rolled out.
	ro := followRollout(r.ctx, t, r.f, startRollout(r.ctx, t, r.f, versionReboot).ID, pollInterval, nil)
	if ro.State != core.RolloutSucceeded {
		t.Fatalf("the rollout to %s beside a fetch that hangs ended %s, want %s: %s", versionReboot, ro.State, core.RolloutSucceeded, m3JSON(ro))
	}
	requireFleetVersion(r.ctx, t, r.f, versionReboot)

	// The fetch that was cut off is made again, and ends with its server.
	r.eventually(t, 2*time.Minute, fetching)
	r.root(t, "systemctl stop "+unit)
	r.eventually(t, time.Minute, func(context.Context) error {
		if got := r.detail(t, name).FetchResult; got != "unreachable" {
			return fmt.Errorf("harness: the fetch from the stopped server is recorded as %q, want unreachable", got)
		}
		return nil
	})
	r.apply(t, "stacks.stack.delete", stacks.DeleteInput{Name: name}, nil)
}

// images checks, updates and undoes a project's image from a registry under
// both of Docker's image stores, and puts the store the host had back.
func (r *m12Run) images(t *testing.T) {
	const file = "/etc/docker/daemon.json"
	was := r.root(t, "cat "+file+" 2>/dev/null || echo '{}'")
	uses := func(t *testing.T) bool {
		return strings.Contains(r.root(t, "docker info --format '{{json .DriverStatus}}'"), "io.containerd.snapshotter.v1")
	}
	// use names the store in the file: without that, a Docker that has once
	// run with the classic store stays with it.
	use := func(t *testing.T, snapshotter bool) {
		t.Helper()
		daemon := map[string]any{}
		if err := json.Unmarshal([]byte(was), &daemon); err != nil {
			t.Fatal(err)
		}
		daemon["features"] = map[string]bool{"containerd-snapshotter": snapshotter}
		b, err := json.Marshal(daemon)
		if err != nil {
			t.Fatal(err)
		}
		r.put(t, file, "0644", b)
		r.root(t, "systemctl restart docker")
		if got := uses(t); got != snapshotter {
			t.Fatalf("Docker uses the containerd image store: %t, want %t", got, snapshotter)
		}
	}
	first := uses(t)
	t.Cleanup(func() {
		use(t, first)
		r.waitS3(t)
	})
	for _, snapshotter := range m12Stores {
		store := map[bool]string{true: "containerd", false: "classic"}[snapshotter]
		t.Run(store, func(t *testing.T) {
			use(t, snapshotter)
			r.imageUpdate(t, "m12-images-"+store)
		})
	}
}

// imageUpdate updates a project whose service app has files of values and of
// labels, and its network used by the service beside. The service idle was
// stopped, and spare is to have no container: an update leaves both.
func (r *m12Run) imageUpdate(t *testing.T, project string) {
	const ref, idle = m12Registry + "/m12-image:1", m12Registry + "/m12-idle:1"
	r.registry(t)
	r.publish(t, "m12-image", "1", "1", m12Forever)
	r.publish(t, "m12-idle", "1", "1", m12Forever)
	dir := m12Dir + "/" + project
	m4cWrite(r.ctx, t, r.f.agent, dir+"/app.env", "M12=1\n")
	m4cWrite(r.ctx, t, r.f.agent, dir+"/app.labels", "m12.team=ops\n")
	m4cWrite(r.ctx, t, r.f.agent, dir+"/compose.yaml", m12StackFile(ref, "    env_file: [app.env]", "    label_file: [app.labels]")+
		"  beside: {image: \""+ref+"\", init: true, network_mode: \"service:app\"}\n"+
		"  idle: {image: \""+idle+"\", init: true}\n"+
		"  spare: {image: \""+ref+"\", scale: 0}\n")
	compose := "docker compose --project-directory " + dir + " -p " + project + " -f " + dir + "/compose.yaml "
	r.root(t, compose+"up -d 2>/dev/null && "+compose+"stop idle 2>/dev/null")
	t.Cleanup(func() { _, _ = r.f.agent.Run(r.ctx, "sudo "+compose+"down") })
	r.imageStatus(t, project, ref, "current")
	runs := func(when, version string) {
		t.Helper()
		for _, service := range []string{"app", "beside"} {
			r.waitRunning(t, project+"-"+service+"-1", true, time.Minute)
			if got := r.version(t, project+"-"+service+"-1"); got != version {
				t.Errorf("%s service %s runs version %q, want %s", when, service, got, version)
			}
		}
		r.waitRunning(t, project+"-idle-1", false, time.Minute)
		if got := r.version(t, project+"-idle-1"); got != "1" {
			t.Errorf("%s service idle has version %q, want 1", when, got)
		}
	}

	r.publish(t, "m12-image", "2", "1", m12Forever)
	r.publish(t, "m12-idle", "2", "1", m12Forever)
	r.imageStatus(t, project, ref, "update_available")
	runs("before the update", "1")
	var out docker.ComposeUpdated
	id := r.acrossRestart(t, "docker.compose.update", docker.ComposeUpdateInput{Project: project}, &out)
	if want := []string{"app", "beside"}; !slices.Equal(out.Services, want) || !slices.Equal(out.Changed, want) {
		t.Errorf("the update acted on %q and changed %q, want %q", out.Services, out.Changed, want)
	}
	runs("after the update", "2")
	r.imageStatus(t, project, ref, "current")
	if err := m4Undo(r.ctx, r.f.api, id); err != nil {
		t.Fatal(err)
	}
	runs("after the undo", "1")
	r.imageStatus(t, project, ref, "update_available")

	// A window that is not open now, so nothing updates by itself.
	from := time.Unix(vmNow(r.ctx, t, r.f.agent), 0).UTC().Add(6 * time.Hour)
	in := docker.ProjectAutoUpdateInput{Project: project, Start: from.Format("15:04"), End: from.Add(90 * time.Minute).Format("15:04")}
	r.apply(t, "docker.project.autoupdate", in, nil)
	var u docker.ImageUpdates
	r.read(t, "docker.images.updates", struct{}{}, &u)
	if p := m12Project(u, project); p.WindowStart != in.Start || p.WindowEnd != in.End {
		t.Errorf("the window of %s reads back as %q to %q, want %s to %s", project, p.WindowStart, p.WindowEnd, in.Start, in.End)
	}
}

func m12Project(u docker.ImageUpdates, name string) docker.ProjectUpdate {
	i := slices.IndexFunc(u.Projects, func(p docker.ProjectUpdate) bool { return p.Project == name })
	if i < 0 {
		return docker.ProjectUpdate{}
	}
	return u.Projects[i]
}

// imageStatus checks the registry now and requires want of ref and of
// project, which uses it. The read itself is tried again, since the agent
// notices a restarted Docker a moment later.
func (r *m12Run) imageStatus(t *testing.T, project, ref, want string) {
	t.Helper()
	var u docker.ImageUpdates
	r.eventually(t, 3*time.Minute, func(ctx context.Context) error {
		u = docker.ImageUpdates{}
		return r.f.api.Read(ctx, r.f.agentID, "docker.images.check/v1", docker.ImagesCheckInput{Force: true}, &u)
	})
	i := slices.IndexFunc(u.References, func(x docker.ImageReference) bool { return x.Ref == ref })
	if i < 0 {
		t.Fatalf("the check does not name %s: %s", ref, m3JSON(u.References))
	}
	p := m12Project(u, project)
	if x := u.References[i]; x.Status != want || p.UpdateAvailable != (want == "update_available") || p.Owner != "docker" || p.Target != project {
		t.Fatalf("%s is %s, want %s; its project: %s", ref, m3JSON(x), want, m3JSON(p))
	}
}

// uninstall leaves the operator's data, databases and stacks as they are and
// takes the backup units and the pinned tools; the host, enrolled anew under
// its old name, then restores a database of before from its repository.
func (r *m12Run) uninstall(t *testing.T) {
	if r.pg == nil {
		t.Fatal("the databases scenario made no instance")
	}
	const (
		units   = "find /etc/systemd/system -name 'darkpanel-backup-*'"
		running = "docker inspect -f '{{.Name}} {{.Id}} {{.State.StartedAt}}' $(docker ps -q) | sort"
		volumes = "docker volume ls -q | sort"
	)
	if r.root(t, units) == "" {
		t.Fatal("no backup unit is installed before the uninstall")
	}
	r.root(t, "ls -d "+platform.ToolsDir)
	r.plan(t, "m12-stack", r.s3, m12Never, backups.Sources{Paths: []string{m12StackDir(m12App) + "/data"}})
	stackData := m12Snapshot(t, r.runNow(t, "m12-stack", 10*time.Minute), "files")
	for _, name := range []string{m12PG.container(), m12My84.container(), m12My97.container(), m12App + "-app-1", m12Auto + "-app-1"} {
		r.waitRunning(t, name, true, 2*time.Minute)
	}
	// Not the checkouts: a poll may fetch into one meanwhile.
	data := func() string {
		stack := m12StackDir(m12App)
		return r.manifest(t, backups.RestoresDir) + "\n" + r.manifest(t, databases.TreeDir) + "\n" + r.manifest(t, stack+"/data") + "\n" +
			r.root(t, "stat -c '%n %a %U:%G' "+stack+"/.env "+stack+"/repo/compose.yaml")
	}
	before, kept, held := r.root(t, running), r.root(t, volumes), data()
	out, err := r.f.agent.Run(r.ctx, "sudo darkpanel uninstall --yes")
	if err != nil {
		t.Fatalf("uninstall: %v\n%s", err, out)
	}
	for _, dir := range []string{backups.RestoresDir, databases.TreeDir, stacks.TreeDir} {
		if !strings.Contains(out, "keep tree "+dir+",") {
			t.Errorf("the uninstall does not say that it keeps %s:\n%s", dir, out)
		}
	}
	m12Same(t, "the running containers after the uninstall", r.root(t, running), before)
	m12Same(t, "the volumes after the uninstall", r.root(t, volumes), kept)
	m12Same(t, "what "+paths.DataRoot+" holds after the uninstall", data(), held)
	if left := r.root(t, units+"; systemctl list-units --all --plain --no-legend 'darkpanel-backup-*' || true"); left != "" {
		t.Errorf("the uninstall left backup units:\n%s", left)
	}
	if left := r.root(t, "ls -d "+platform.ToolsDir+" "+backups.CacheDir+" "+m12SignInDir+" 2>/dev/null || true"); left != "" {
		t.Errorf("the uninstall left %s", left)
	}
	t.Run("rebuilt-record", r.rebuiltRecord)
	t.Run("rebuilt-host", r.rebuiltHost)
	t.Run("rebuilt-stack", func(t *testing.T) { r.rebuiltStack(t, stackData) })
	t.Run("rebuilt-plan", r.rebuiltPlan)
}

// rebuiltRecord: a host enrolled anew under the record it had attaches its
// repository without the recovery kit, since the controller still holds the
// password. The next step finds the agent uninstalled again.
func (r *m12Run) rebuiltRecord(t *testing.T) {
	r.applyOn(t, "", "core.host.revoke", core.HostIDInput{HostID: r.f.agentID}, nil)
	var grant core.EnrollmentGrant
	if _, err := r.f.api.Apply(r.ctx, "", "core.host.token/v1",
		core.HostTokenInput{HostID: r.f.agentID, ControllerAddress: agentAddress}, &grant); err != nil {
		t.Fatal(err)
	}
	writeToken(r.ctx, t, r.f.agent, grant.Token)
	version := r.release(t)
	installRole(r.ctx, t, r.f.agent, version, "--role agent --token-file "+enrollFile)
	t.Cleanup(func() {
		if out, err := r.f.agent.Run(r.ctx, "sudo darkpanel uninstall --yes"); err != nil {
			t.Errorf("uninstall: %v\n%s", err, out)
		}
	})
	removeToken(r.ctx, t, r.f.agent)
	waitHosts(r.ctx, t, r.f, 2*time.Minute, hostsAt(version, r.f.localID, r.f.agentID))
	for _, m := range []string{"docker", "backups"} {
		r.waitUsable(t, m)
	}
	r.reachable(t, r.s3)
	r.stepUp(t)
	r.applyOn(t, "", "backups.repo.init", controller.InitInput{HostID: r.f.agentID, Destination: r.s3, Existing: true}, nil)
	r.dump(t, m12PG.name+"/"+m12AppDB)
}

func (r *m12Run) rebuiltHost(t *testing.T) {
	// A host that comes back from nothing has neither the container nor its
	// data. With its record deleted, only the recovery kit has the
	// repository's password.
	r.root(t, "docker rm -f "+m12PG.container()+" && docker volume rm "+m12PG.container()+"-data")
	for _, action := range []string{"core.host.revoke", "core.host.delete"} {
		r.applyOn(t, "", action, core.HostIDInput{HostID: r.f.agentID}, nil)
	}
	enrollAgent(r.ctx, t, r.f, r.release(t))
	for _, m := range []string{"docker", "backups", "databases"} {
		r.waitUsable(t, m)
	}
	r.reachable(t, r.s3)
	r.apply(t, "databases.instance.create", databases.CreateInput{Name: m12PG.name, Engine: m12PG.engine, Major: m12PG.major,
		Database: "fresh", Owner: "fresh_owner", LoopbackPort: m12PG.port}, nil)
	r.stepUp(t)
	r.applyOn(t, "", "backups.repo.adopt", controller.AdoptInput{HostID: r.f.agentID, Destination: r.s3, Password: r.s3Kit.Password}, nil)
	r.applyOn(t, "", "backups.repo.init", controller.InitInput{HostID: r.f.agentID, Destination: r.s3, Existing: true}, nil)

	// A PostgreSQL dump gives its objects to the roles they had, which a new
	// instance lacks: the users come first, as the user page says.
	r.user(t, m12PG, r.pg.owner.user, "fresh", "owner")
	r.user(t, m12PG, r.pg.reader.user, "fresh", "read-only")

	source := m12PG.name + "/" + m12AppDB
	id := r.dump(t, source)
	for _, s := range r.dbSnapshots(t) {
		if !s.Unconfirmed {
			t.Errorf("the dump of %s from before the rebuild is offered as confirmed", s.Source)
		}
	}
	_, err := m4Plan(r.ctx, r.f.api, r.f.agentID, "backups.restore.inplace", backups.RestoreInplaceInput{Repo: r.s3, Snapshot: id, Kind: "database"})
	if err := m11xRefused(err, string(errcode.InvalidInput)); err != nil {
		t.Errorf("an unconfirmed dump without a new name: %v", err)
	}
	for _, name := range []string{"app_copy", m12AppDB} {
		r.restoreDB(t, m12PG, "database", source, name)
		m12Same(t, "the old dump restored as "+name, r.super(t, m12PG, name, m12Items), r.pg.items)
	}
}

// rebuiltStack: a Git stack comes back in the order of the user page: the
// stack, its data directory from the snapshot, its first deploy.
func (r *m12Run) rebuiltStack(t *testing.T, data string) {
	dir := m12StackDir(m12App)
	r.root(t, "docker rm -f "+m12App+"-app-1 && docker network rm "+m12App+"_default && rm -rf "+dir)
	r.registry(t)
	r.publish(t, "m12-stack", "1", "1", m12Forever)

	r.stack(t, m12App, stacks.CreateInput{Name: m12App})
	r.stepUp(t)
	r.apply(t, "backups.restore.inplace", backups.RestoreInplaceInput{Repo: r.s3, Snapshot: data, Kind: "files"}, nil)
	f := r.fetch(t, m12App)
	r.deploy(t, m12App, f.Head)
	r.stackKept(t, "the stack was brought back", f.Head)
}

// rebuiltPlan: a plan created again under its old name on the rebuilt host
// backs up into the attached repository. It keeps the last snapshot of its own,
// and its retention and prune leave every snapshot from before the rebuild.
func (r *m12Run) rebuiltPlan(t *testing.T) {
	old := r.snapshots(t)
	if !slices.ContainsFunc(old, func(s backups.Snapshot) bool { return s.Plan == "m12-files" && s.Kind == "files" }) {
		t.Fatalf("the attached repository lists %d snapshots, and none of the files of m12-files", len(old))
	}
	zero := 0
	r.apply(t, "backups.plan.create", backups.PlanInput{Slug: "m12-files", Repo: r.s3, Schedule: m12Never, RandomDelaySeconds: &zero,
		Retention: &backups.Retention{Last: 1}, Sources: backups.Sources{Paths: []string{m12Files}}}, nil)
	first := m12Snapshot(t, r.runNow(t, "m12-files", 10*time.Minute), "files")
	last := m12Snapshot(t, r.runNow(t, "m12-files", 10*time.Minute), "files")
	now := map[string]bool{}
	for _, s := range r.snapshots(t) {
		now[s.ID] = true
	}
	if now[first] || !now[last] {
		t.Errorf("the repository lists the new plan's first snapshot %v and its last %v; want the last alone", now[first], now[last])
	}
	for _, s := range old {
		if !now[s.ID] {
			t.Errorf("after the new plan's run the repository lacks snapshot %s of %s, taken at %s", s.ID, s.Source, s.Time)
		}
	}
}
