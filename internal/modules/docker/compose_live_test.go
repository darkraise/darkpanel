package docker

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/platform"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// liveImages are images that differ by a label alone, but for broken, whose
// containers exit with status 1.
type liveImages struct{ repo, one, two, three, broken string }

func newLiveImages(t *testing.T) liveImages {
	t.Helper()
	base := os.Getenv("DARKPANEL_DOCKER_LIVE_IMAGE")
	if base == "" {
		base = "alpine:3"
	}
	im := liveImages{repo: fmt.Sprintf("dp-live-%d", os.Getpid())}
	from := liveDocker(t, "create", "--memory", "32m", base)
	t.Cleanup(func() { liveDocker(t, "rm", from) })
	for tag, id := range map[string]*string{"one": &im.one, "two": &im.two, "three": &im.three, "broken": &im.broken} {
		change := "LABEL rev=" + tag
		if tag == "broken" {
			change = `ENTRYPOINT ["false"]`
		}
		*id = liveDocker(t, "commit", "--change", change, from, im.repo+":"+tag)
		t.Cleanup(func() { liveDocker(t, "rmi", im.repo+":"+tag) })
	}
	return im
}

// liveDocker runs the host's Docker CLI, as a person does.
func liveDocker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := liveTry(args...)
	if err != nil {
		t.Errorf("docker %s: %v", strings.Join(args, " "), err)
	}
	return out
}

func liveTry(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, composeDockerPath, args...).Output() //nolint:gosec // G204: the test's own arguments
	var x *exec.ExitError
	if errors.As(err, &x) {
		err = fmt.Errorf("%w: %s", err, x.Stderr)
	}
	return strings.TrimSpace(string(out)), err
}

// live is a Compose project on the host's daemon, on which the module's
// actions run the host's Compose as the agent may run it. A pull stands in for
// a registry: it moves the references in pull to other images.
type live struct {
	t         *testing.T
	h         *dkHost
	k         dk
	exec      core.Runner
	may       func(args []string) error
	name, dir string
	actor     string // who asks, "" for a person
	im        liveImages
	ref       string // the project's own reference, which names image one
	pull      map[string]string
	// A kill of the up that comes after ups others, after cut lines of its
	// progress, and of what called it. cut is 0 again when it has fewer.
	ups, cut int
}

var liveCount atomic.Int32

func newLive(t *testing.T, im liveImages) *live {
	t.Helper()
	rules := platform.ProductionRules()
	rule := rules[slices.IndexFunc(rules, func(r platform.ExecRule) bool { return r.Path == composeDockerPath })]
	n := liveCount.Add(1)
	l := &live{t: t, h: newDKHost(t), im: im, exec: platform.NewRunner([]platform.ExecRule{rule}), may: rule.Match,
		name: fmt.Sprintf("dp-live-%d-%d", os.Getpid(), n), ref: fmt.Sprintf("%s:p%d", im.repo, n), dir: t.TempDir()}
	l.h.db = pjDB(t)
	l.k = dk{d: deps{docker: newDockerClient(dockerapi.DefaultSocket), lstat: os.Lstat, readFile: os.ReadFile, tryOpen: tryOpen, readRegular: readRegular}}
	l.pull = map[string]string{l.ref: im.two}
	liveDocker(t, "tag", im.one, l.ref)
	t.Cleanup(func() { liveDocker(t, "rmi", l.ref) })
	return l
}

// write writes a file of the project. SLEEPS stands for the image reference of
// the project and a command that sleeps and is healthy at once, and ALONE for
// no network.
func (l *live) write(name, text string) {
	l.t.Helper()
	const sleeps = `init: true
    command: sleep 3600
    mem_limit: 32m
    stop_grace_period: 0s
    healthcheck: {test: ["CMD", "true"], interval: 1s}`
	text = strings.NewReplacer("SLEEPS", "image: "+l.ref+"\n    "+sleeps, "THREE", "image: "+l.im.repo+":three\n    "+sleeps,
		"JOB", "image: "+l.ref+"\n    command: \"true\"\n    mem_limit: 32m", "ALONE", "network_mode: none", "PROJECT", l.name).Replace(text)
	if err := os.WriteFile(filepath.Join(l.dir, name), []byte(text), 0o600); err != nil {
		l.t.Fatal(err)
	}
}

// byHand runs Compose on the project as a person does.
func (l *live) byHand(args ...string) {
	l.t.Helper()
	liveDocker(l.t, append([]string{"compose", "--project-directory", l.dir, "-p", l.name, "-f", filepath.Join(l.dir, "compose.yaml")}, args...)...)
}

// start writes the Compose file, starts the project by hand and has the module
// find it.
func (l *live) start(file string, up ...string) *live {
	l.t.Helper()
	l.write("compose.yaml", file)
	l.t.Cleanup(func() {
		l.byHand("--profile", "*", "down", "-v", "-t", "0", "--remove-orphans")
		// Those that the Compose file names no more.
		for _, kind := range []string{"network", "volume"} {
			if left := liveDocker(l.t, kind, "ls", "-q", "--filter", "label="+projectLabelName+"="+l.name); left != "" {
				liveDocker(l.t, append([]string{kind, "rm"}, strings.Fields(left)...)...)
			}
		}
	})
	l.byHand(append([]string{"up", "-d", "--no-build"}, up...)...)
	cs, err := l.k.d.docker.ListContainers(context.Background(), dockerapi.ListContainersOptions{All: true,
		Filters: dockerapi.Filters{"label": {projectLabelName + "=" + l.name}}})
	if err == nil {
		err = l.k.recordProjects(context.Background(), l.h.db, time.Now(), cs)
	}
	if err != nil {
		l.t.Fatal(err)
	}
	return l
}

// ps is each container of the project with its state and the image it runs. One
// that Compose made in the place of another has that one's ID before its name
// until the other is gone, and keeps it when the up ends before; this leaves it
// out. A container may go between the two answers after a kill.
func (l *live) ps() string {
	l.t.Helper()
	var out string
	for try := 0; ; try++ {
		ids := strings.Fields(liveDocker(l.t, "ps", "-aq", "--no-trunc", "--filter", "label="+projectLabelName+"="+l.name))
		if len(ids) == 0 {
			return ""
		}
		var err error
		if out, err = liveTry(append([]string{"inspect", "--format", "{{.Name}} {{.State.Status}} {{.Image}}"}, ids...)...); err == nil {
			break
		} else if try == 10 {
			l.t.Fatal(err)
		}
		time.Sleep(200 * time.Millisecond)
	}
	out = regexp.MustCompile("(?m)^/([0-9a-f]{12}_)?"+l.name+"-").ReplaceAllString(out, "")
	out = strings.NewReplacer(l.im.one, "one", l.im.two, "two", l.im.three, "three", l.im.broken, "broken").Replace(out)
	lines := strings.Split(out, "\n")
	slices.Sort(lines)
	return strings.Join(lines, ", ")
}

// quiet is ps once the daemon has ended what a killed up had asked of it: it
// may make a container after that.
func (l *live) quiet() string {
	l.t.Helper()
	for last, since := l.ps(), time.Now(); ; {
		time.Sleep(200 * time.Millisecond)
		now := l.ps()
		if now != last {
			last, since = now, time.Now()
		}
		if time.Since(since) > 2*time.Second {
			return now
		}
	}
}

func (l *live) runs(when, want string) {
	l.t.Helper()
	if got := l.ps(); got != want {
		l.t.Errorf("%s the project runs\n%s, want\n%s", when, got, want)
	}
}

// Run implements core.Runner.
func (l *live) Run(ctx context.Context, cmd core.Cmd) (core.CmdResult, error) {
	if err := l.may(cmd.Args); err != nil {
		l.t.Errorf("the agent may not run %q", cmd.Args)
	}
	if slices.Contains(cmd.Args, "pull") {
		for ref, id := range l.pull {
			liveDocker(l.t, "tag", id, ref)
		}
		return core.CmdResult{}, nil
	}
	if slices.Contains(cmd.Args, "up") {
		if l.ups--; l.ups == -1 && l.cut > 0 {
			l.runCut(cmd.Args)
			runtime.Goexit()
		}
	}
	res, err := l.exec.Run(ctx, cmd)
	if res.ExitCode != 0 {
		l.t.Logf("%q exits with status %d: %s", cmd.Args[len(cmd.Args)-1], res.ExitCode, res.Stderr)
	}
	return res, err
}

func (*live) Stream(context.Context, string, []string, func([]byte) error) error { return errDKUnused }

func (*live) Pipe(context.Context, core.Cmd, io.Reader, io.Writer) error { return errDKUnused }

func (l *live) runCut(args []string) {
	c := exec.Command(composeDockerPath, args...) //nolint:gosec // G204: what the module runs
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	out, err := c.StderrPipe()
	if err == nil {
		err = c.Start()
	}
	if err != nil {
		l.t.Error(err)
		return
	}
	lines, seen := bufio.NewScanner(out), 0
	for seen < l.cut && lines.Scan() {
		seen++
	}
	if seen < l.cut {
		l.cut = 0
	}
	_ = syscall.Kill(-c.Process.Pid, syscall.SIGKILL)
	_ = c.Wait()
}

func (l *live) env(change string) core.Env {
	env := l.h.env(change)
	env.Exec = l
	if l.actor != "" {
		env.Principal = core.Principal{Actor: l.actor, Scope: core.ScopeOperate}
	}
	return env
}

func (l *live) input() json.RawMessage { return json.RawMessage(`{"project":"` + l.name + `"}`) }

func (l *live) plan(def core.ActionDef) (string, error) {
	out, err := def.Handler.Plan(context.Background(), l.env(""), l.input())
	var b strings.Builder
	for _, d := range out.Diff {
		b.WriteString(d.Op + d.Text + "\n")
	}
	return strings.ReplaceAll(b.String(), l.name+"-", ""), err
}

// update plans, runs and verifies docker.compose.update. It answers the plan.
func (l *live) update() (string, error) {
	def, ctx := l.k.composeUpdate(), context.Background()
	text, err := l.plan(def)
	if err != nil {
		return "", err
	}
	out, err := def.Handler.Task(ctx, l.env("chg1"), l.input())
	if err != nil {
		return text, err
	}
	return text, def.Handler.Verify(ctx, l.env("chg1"), l.input(), out)
}

// updated is the plan of an update that has to succeed.
func (l *live) updated() string {
	l.t.Helper()
	text, err := l.update()
	if err != nil {
		l.t.Fatalf("the update: %v", err)
	}
	return text
}

// up runs docker.compose.up, which has to succeed.
func (l *live) up() {
	l.t.Helper()
	if _, err := l.k.composeUp().Handler.Apply(context.Background(), l.env("chg3"), l.input()); err != nil {
		l.t.Fatal(err)
	}
}

// livePort is a port of the host that nothing uses.
func livePort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	_, port, _ := net.SplitHostPort(l.Addr().String())
	return port
}

// lvRenewed is the line of an up on a service web that is given something by value.
const lvRenewed = "+service web is recreated, because a value of its configs or secrets may have changed"

// refused wants the update refused because of what, and accepted once the up
// that the refusal asks for ran, whose plan has the line planned.
func (l *live) refused(what, planned string) {
	l.t.Helper()
	before := l.ps()
	_, err := l.update()
	if e := errcode.From(err); e.Code != errcode.DockerComposeConfigChanged || !strings.Contains(e.Detail, what) || !strings.Contains(e.Detail, "docker.compose.up") {
		l.t.Fatalf("the update answered %v, want docker.compose_config_changed that names %q", err, what)
	}
	l.runs("after the refusal", before)
	up := l.k.composeUp()
	text, err := l.plan(up)
	if err != nil || !strings.Contains(text, planned+"\n") {
		l.t.Errorf("the plan of docker.compose.up lacks %q (%v):\n%s", planned, err, text)
	}
	if _, err := up.Handler.Apply(context.Background(), l.env("chg2"), l.input()); err != nil {
		l.t.Fatal(err)
	}
	l.updated()
}

// undo undoes the last update as the engine does, one that was cut off after
// somebody told it to take what is there for what the update made: it goes on
// only while that is still there, and what the inverse leaves has to be what
// the update had found.
func (l *live) undo(when string) {
	l.t.Helper()
	def, ctx := l.k.composeUpdate(), context.Background()
	es := l.h.journal.effects()
	e := es[len(es)-1]
	observed := func(state core.EffectState) core.StateDoc {
		l.t.Helper()
		e.State = state
		obs, err := def.Handler.Observe(ctx, l.env("chg1"), e)
		if err != nil {
			l.t.Fatalf("%s: %v", when, err)
		}
		return obs.Current
	}
	if e.State == core.EffectMade {
		if err := def.Handler.UndoCheck(ctx, l.env("chg1"), []core.Effect{e}); err != nil {
			l.t.Fatalf("%s: the undo is refused: %v", when, err)
		}
	} else {
		there := observed(core.EffectUnresolved)
		e.Post = &there
	}
	if there := observed(core.EffectMade); string(there.State) != string(e.Post.State) {
		l.t.Errorf("%s: the undo finds %s and stops; the update left %s", when, there.State, e.Post.State)
	}
	if _, err := def.Handler.Inverse(ctx, l.env("chg1"), e); err != nil {
		l.t.Fatalf("%s: the undo: %v", when, err)
	}
	if left := observed(core.EffectUndoing); string(left.State) != string(e.Before.State) {
		l.t.Errorf("%s: the undo left %s, want %s", when, left.State, e.Before.State)
	}
}

// TestComposeUpdateLive runs updates, their rollback and their undo with the
// host's Docker and Compose, whose own rules decide what an up does. It drives
// the daemon, so it runs only when DARKPANEL_DOCKER_LIVE=1, as root, and
// removes all that it makes. It takes 3 minutes and more. The image that
// DARKPANEL_DOCKER_LIVE_IMAGE names (default alpine:3) needs a shell's basic
// commands and is not pulled.
func TestComposeUpdateLive(t *testing.T) {
	if os.Getenv("DARKPANEL_DOCKER_LIVE") != "1" {
		t.Skip("set DARKPANEL_DOCKER_LIVE=1 to drive the host's Docker daemon")
	}
	im := newLiveImages(t)
	const web = "services:\n  web:\n    SLEEPS\n    ALONE\n"
	run := func(name string, test func(l *live)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			test(newLive(t, im))
		})
	}

	run("scaled by hand", func(l *live) {
		l.start(web, "--scale", "web=3")
		l.updated()
		l.runs("after the update", "web-1 running two, web-2 running two, web-3 running two")
	})
	run("replicas nobody applied", func(l *live) {
		l.start(web + "    deploy: {replicas: 2}\n")
		l.write("compose.yaml", web+"    deploy: {replicas: 1}\n")
		l.updated()
		l.runs("after the update", "web-1 running two, web-2 running two")
		l.undo("the undo")
		l.runs("after the undo", "web-1 running one, web-2 running one")
	})
	run("services that do not run", func(l *live) {
		file := web + "  worker:\n    SLEEPS\n    ALONE\n  spare:\n    SLEEPS\n    scale: 0\n  tool:\n    SLEEPS\n    ALONE\n    profiles: [tools]\n"
		l.start(file+"  gone:\n    SLEEPS\n    ALONE\n", "gone", "tool", "web", "worker")
		l.byHand("stop", "worker")
		l.write("compose.yaml", file)
		text := l.updated()
		l.runs("after the update", "gone-1 running one, tool-1 running one, web-1 running two, worker-1 exited one")
		for _, line := range []string{" service spare does not run and stays as it is", " service worker does not run and stays as it is",
			" container gone-1 stays as it is: the project's files declare no service gone with its profiles",
			" container tool-1 stays as it is: the project's files declare no service tool with its profiles"} {
			if !strings.Contains(text, line+"\n") {
				l.t.Errorf("the plan lacks %q:\n%s", line, text)
			}
		}
		// A service that is to be healthy before it, and is stopped, would be missed.
		l.write("compose.yaml", web+"    depends_on: {worker: {condition: service_healthy}}\n  worker:\n    SLEEPS\n    ALONE\n")
		l.byHand("up", "-d", "--no-build", "--force-recreate")
		l.byHand("stop", "worker")
		l.refused("service worker does not run, and service web needs it", "+container worker-1 does not run now and is started again")
		l.byHand("stop")
		if _, err := l.update(); errcode.From(err).Code != errcode.DockerComposeUnavailable || !strings.Contains(err.Error(), "docker.compose.up") {
			l.t.Errorf("the update of a stopped project answers %v, want a refusal that says how to start it", err)
		}
	})
	run("a job that a service waits for", func(l *live) {
		l.start(web + "    depends_on: {job: {condition: service_completed_successfully}}\n  job:\n    JOB\n    ALONE\n  seed:\n    JOB\n    ALONE\n")
		text := l.updated()
		l.runs("after the update", "job-1 exited two, seed-1 exited one, web-1 running two")
		if line := "+container job-1 does not run now and is started again\n"; !strings.Contains(text, line) {
			l.t.Errorf("the plan lacks %q:\n%s", line, text)
		}
		l.undo("the undo")
		l.runs("after the undo", "job-1 exited one, seed-1 exited one, web-1 running one")
	})
	run("an edited network", func(l *live) {
		file := func(n string) string {
			return "services:\n  web:\n    SLEEPS\n    networks: [n]\nnetworks:\n  n: {labels: {a: \"$$b <&>\"}, " + n + "}\n"
		}
		l.start(file("attachable: false"))
		l.updated()
		const another = "service web runs with another network n than the project's files declare now"
		l.write("compose.yaml", file("attachable: true"))
		l.refused(another, "+"+another)
		l.write("compose.yaml", file("attachable: true, name: PROJECT-other"))
		l.refused(another, "+"+another)
	})
	run("another volume or config", func(l *live) {
		file := func(volume, config, value string) string {
			return web + "    volumes: [\"data:/data\"]\n    configs: [c, v]\n    secrets: [s]\nvolumes:\n  data: {" + volume + "}\n" +
				"configs:\n  c: {file: " + config + "}\n  v: {content: " + value + "}\nsecrets:\n  s: {file: ./one}\n"
		}
		l.write("one", "1\n")
		l.write("two", "2\n")
		l.start(file("", "./one", "a"))
		const byFiles = "service web is given config v by the project's files, and Darkpanel has no record of running them as they are now"
		l.refused(byFiles, lvRenewed)
		const another, now = "service web runs with another ", " than the project's files declare now"
		l.write("compose.yaml", file("name: PROJECT-other", "./one", "a"))
		l.refused(another+"volume data"+now, "+"+another+"volume data"+now)
		// An up gives a container that is there no other config.
		l.write("compose.yaml", file("name: PROJECT-other", "./two", "a"))
		before := l.ps()
		if _, err := l.update(); err == nil || !strings.Contains(err.Error(), another+"config c"+now) {
			l.t.Errorf("the update answers %v, want a refusal that names config c", err)
		}
		l.runs("after the refusal", before)
	})
	// Compose hashes no value that a secret or a config takes from the project's
	// .env, and names that file in no label. Its up leaves a container with the
	// value it was given, so docker.compose.up makes it anew once a file changed.
	for kind, given := range map[string]string{
		"secret": "    secrets: [v]\nsecrets:\n  v: {environment: V}\n",
		"config": "    configs: [v]\nconfigs:\n  v: {content: \"${V}\"}\n",
	} {
		run("a "+kind+" from the project's .env", func(l *live) {
			path := map[string]string{"secret": "/run/secrets/v", "config": "/v"}[kind] //nolint:gosec // G101: paths in a container, not credentials
			has := func(when, image, value string) {
				l.t.Helper()
				l.runs(when, "web-1 running "+image)
				if got := liveDocker(l.t, "exec", l.name+"-web-1", "cat", path); got != value {
					l.t.Errorf("%s the container has %q, want %q", when, got, value)
				}
			}
			unknown := "service web is given " + kind + " v by the project's files, and Darkpanel has no record of running them as they are now"
			l.write(".env", "V=one\n")
			l.start(web + given)
			l.refused(unknown, lvRenewed)
			has("after an update", "two", "one")
			l.pull[l.ref], l.actor = im.three, core.ActorAutoUpdate
			l.updated()
			has("after an automatic update", "three", "one")

			l.write(".env", "V=two\n")
			l.pull[l.ref] = im.two
			for _, l.actor = range []string{core.ActorAutoUpdate, ""} {
				if _, err := l.update(); errcode.From(err).Code != errcode.DockerComposeConfigChanged || !strings.Contains(err.Error(), unknown) {
					l.t.Errorf("the update that %q asks for answers %v, want it refused because %q", l.actor, err, unknown)
				}
			}
			es := l.h.journal.effects()
			if err := l.k.composeUpdate().Handler.UndoCheck(context.Background(), l.env("chg1"), es[len(es)-1:]); errcode.From(err).Code != errcode.DockerComposeConfigChanged || !strings.Contains(err.Error(), unknown) {
				l.t.Errorf("the undo answers %v, want it refused because %q", err, unknown)
			}
			has("after the refusals", "three", "one")
			l.write(".env", "V=one\n")
			l.undo("the undo")
			has("after the undo", "two", "one")

			l.write(".env", "V=two\n")
			l.pull[l.ref] = im.three
			l.refused(unknown, lvRenewed)
			has("after an up and an update", "three", "two")

			l.write(".env", "V=three\n")
			up := func(when string) {
				l.t.Helper()
				l.up()
				has(when, "three", "three")
			}
			up("after an up alone")
			id := liveDocker(l.t, "inspect", "--format", "{{.Id}}", l.name+"-web-1")
			up("after an up of the same files")
			if got := liveDocker(l.t, "inspect", "--format", "{{.Id}}", l.name+"-web-1"); got != id {
				l.t.Error("an up of files that did not change made the container anew")
			}
		})
	}
	run("a port that moves to a service made anew", func(l *live) {
		port := livePort(l.t)
		file := func(app, proxy, value string) string {
			return "services:\n  app:\n    SLEEPS\n    ports: [" + app + "]\n  proxy:\n    SLEEPS\n    ports: [" + proxy + "]\n    configs: [v]\n" +
				"configs:\n  v: {content: " + value + "}\n"
		}
		other := fmt.Sprintf("%q", "127.0.0.1:"+livePort(l.t)+":80")
		taken := fmt.Sprintf("%q", "127.0.0.1:"+port+":80")
		l.start(file(taken, other, "one"))
		l.write("compose.yaml", file(other, taken, "two"))
		l.up()
		l.runs("after the up", "app-1 running one, proxy-1 running one")
		if got := liveDocker(l.t, "exec", l.name+"-proxy-1", "cat", "/v"); got != "two" {
			l.t.Errorf("the proxy has %q, want the new value", got)
		}
		// The container that has the new port keeps it when its value alone changed.
		l.write("compose.yaml", file(other, taken, "three"))
		l.up()
		if got := liveDocker(l.t, "exec", l.name+"-proxy-1", "cat", "/v"); got != "three" {
			l.t.Errorf("the proxy has %q, want the third value", got)
		}
	})
	run("a network of a service made anew", func(l *live) {
		file := func(value string) string {
			return "services:\n  web:\n    SLEEPS\n    configs: [v]\n  app:\n    THREE\n    network_mode: service:web\n    pid: service:web\n" +
				"  data:\n    THREE\n    ALONE\n    volumes_from: [web]\nconfigs:\n  v: {content: " + value + "}\n"
		}
		l.start(file("one"))
		l.write("compose.yaml", file("two"))
		l.up()
		l.runs("after the up", "app-1 running three, data-1 running three, web-1 running one")
		id := liveDocker(l.t, "inspect", "--format", "{{.Id}}", l.name+"-web-1")
		if got := liveDocker(l.t, "inspect", "--format", "{{.HostConfig.NetworkMode}} {{.HostConfig.PidMode}}", l.name+"-app-1"); got != "container:"+id+" container:"+id {
			l.t.Errorf("app uses %s, want the new container %s", got, id)
		}
		if text, err := l.plan(l.k.composeUp()); err != nil || !strings.Contains(text, " no service changes") {
			l.t.Errorf("the next plan is (%v)\n%s", err, text)
		}
	})
	run("a network by the name of a container made anew", func(l *live) {
		file := func(value string) string {
			return "services:\n  web:\n    SLEEPS\n    container_name: PROJECT-base\n    configs: [v]\n" +
				"  app:\n    THREE\n    network_mode: \"container:PROJECT-base\"\n    depends_on: [web]\n" +
				"  next:\n    THREE\n    container_name: PROJECT-next\n    network_mode: service:app\n" +
				"  job:\n    image: " + l.ref + "\n    command: sh -c 'echo ran >> /out/job'\n    mem_limit: 32m\n    ALONE\n    volumes: [\"" + l.dir + ":/out\"]\n" +
				"configs:\n  v: {content: " + value + "}\n"
		}
		l.start(file("one"))
		l.write("compose.yaml", file("two"))
		l.up()
		l.runs("after the up", "app-1 running three, base running one, job-1 exited one, next running three")
		for _, name := range []string{"-app-1", "-next"} {
			if got := liveDocker(l.t, "exec", l.name+name, "ls", "/sys/class/net"); !strings.Contains(got, "eth0") {
				l.t.Errorf("%s has the network devices %q, want eth0", name, got)
			}
		}
		if got := liveDocker(l.t, "exec", l.name+"-base", "cat", "/v"); got != "two" {
			l.t.Errorf("the container has %q, want the new value", got)
		}
		if got, err := os.ReadFile(filepath.Join(l.dir, "job")); err != nil || string(got) != "ran\nran\n" {
			l.t.Errorf("the job wrote %q (%v), want a line for each of the two ups", got, err)
		}
	})
	run("a job with a changed value", func(l *live) {
		file := func(value string) string {
			return "services:\n  job:\n    image: " + l.ref + "\n    command: sh -c 'cat /v >> /out/job'\n    mem_limit: 32m\n    ALONE\n    configs: [v]\n    volumes: [\"" + l.dir + ":/out\"]\n" +
				"  web:\n    SLEEPS\n    ALONE\n    depends_on: {job: {condition: service_completed_successfully}}\nconfigs:\n  v: {content: " + value + "}\n"
		}
		l.start(file("one"))
		l.write("compose.yaml", file("two"))
		if text, err := l.plan(l.k.composeUp()); err != nil || strings.Contains(text, "made anew") || !strings.Contains(text, "container job-1 does not run now and is started again") {
			l.t.Errorf("the plan is (%v)\n%s", err, text)
		}
		l.up()
		l.runs("after the up", "job-1 exited one, web-1 running one")
		if got, err := os.ReadFile(filepath.Join(l.dir, "job")); err != nil || string(got) != "onetwo" {
			l.t.Errorf("the job wrote %q (%v), want each value once", got, err)
		}
	})
	run("a service that waits for one without the value", func(l *live) {
		file := func(value string) string {
			return "services:\n  web:\n    SLEEPS\n    ALONE\n    configs: [v]\n  db:\n    image: " + l.ref + "\n    init: true\n    command: sleep 3600\n    mem_limit: 32m\n" +
				"    stop_grace_period: 0s\n    ALONE\n    healthcheck: {test: [CMD, \"false\"], interval: 1s, retries: 2}\n" +
				"  app:\n    SLEEPS\n    ALONE\n    depends_on: {db: {condition: service_healthy}}\nconfigs:\n  v: {content: " + value + "}\n"
		}
		l.start(file("one"), "--no-deps", "web", "db")
		id := liveDocker(l.t, "inspect", "--format", "{{.Id}}", l.name+"-web-1")
		l.write("compose.yaml", file("two"))
		if _, err := l.k.composeUp().Handler.Apply(context.Background(), l.env("chg3"), l.input()); err == nil || !strings.Contains(err.Error(), "db-1") {
			l.t.Errorf("the up answers %v, want an error that names db", err)
		}
		if got := liveDocker(l.t, "inspect", "--format", "{{.Id}}", l.name+"-web-1"); got != id {
			l.t.Error("an up that failed for another service made the container anew")
		}
	})
	run("a service that waits for one with a wrong value", func(l *live) {
		file := func(value string) string {
			return "services:\n  web:\n    image: " + l.ref + "\n    init: true\n    command: sleep 3600\n    mem_limit: 32m\n    stop_grace_period: 0s\n    ALONE\n" +
				"    healthcheck: {test: [CMD, grep, -q, good, /v], interval: 1s, retries: 2}\n    configs: [v]\n  app:\n    SLEEPS\n    ALONE\n    depends_on: {web: {condition: service_healthy}}\nconfigs:\n  v: {content: " + value + "}\n"
		}
		l.start(file("bad"), "--no-deps", "web")
		l.write("compose.yaml", file("good"))
		l.up()
		l.runs("after the up", "app-1 running one, web-1 running one")
	})
	run("files of env values and labels", func(l *live) {
		l.write("app.env", "A=1\n")
		l.write("app.labels", "team=ops\n")
		l.start(web + "    env_file: [app.env]\n    label_file: [app.labels]\n")
		l.updated()
		l.runs("after the update", "web-1 running two")
		l.write("app.labels", "team=dev\n")
		l.refused("service web"+runsAnother, "+service web"+changedNow)
	})
	run("a network that another service uses", func(l *live) {
		l.start(web + "  app:\n    THREE\n    network_mode: service:web\n")
		l.updated()
		l.runs("after the update", "app-1 running three, web-1 running two")
		// A new container of app could not start without it.
		l.byHand("stop", "web")
		l.refused("service web does not run, and service app needs it", "+container web-1 does not run now and is started again")
	})
	run("a network of a service that does not run", func(l *live) {
		l.start("services:\n  vpn:\n    SLEEPS\n    ALONE\n  app:\n    THREE\n    network_mode: service:vpn\n")
		l.byHand("stop", "app")
		text, app := l.updated(), l.name+"-app-1"
		if line := "-container app-1 uses the network, processes or IPC of service vpn: once that one is recreated, it does not work again"; !strings.Contains(text, line) {
			l.t.Errorf("the plan lacks %q:\n%s", line, text)
		}
		if _, err := liveTry("start", app); err == nil {
			l.t.Error("the container of app starts again after all")
		}
		if _, err := l.k.composeUp().Handler.Apply(context.Background(), l.env("chg2"), l.input()); err != nil {
			l.t.Fatal(err)
		}
		l.runs("after an up", "app-1 running three, vpn-1 running two")
	})
	// No registry has the project's image, so what is always pulled fails here.
	run("a service that is always pulled", func(l *live) {
		l.start(web+"    pull_policy: always\n", "--pull", "missing")
		if _, err := l.update(); err == nil || !strings.Contains(err.Error(), "docker compose up command") || !strings.Contains(err.Error(), "were put back") {
			l.t.Fatalf("the update answers %v, want the image put back after a failed up", err)
		}
		l.runs("after the rollback", "web-1 running one")
	})
	run("two images of one tag", func(l *live) {
		l.start(web + "  api:\n    SLEEPS\n    ALONE\n  zero:\n    SLEEPS\n    ALONE\n")
		liveDocker(l.t, "tag", im.three, l.ref)
		l.byHand("up", "-d", "--no-build", "--no-deps", "web")
		const before = "api-1 running one, web-1 running three, zero-1 running one"
		l.runs("before the update", before)
		l.pull[l.ref] = im.broken
		if _, err := l.update(); err == nil || !strings.Contains(err.Error(), "were put back") {
			l.t.Fatalf("the update to a broken image answers %v", err)
		}
		l.runs("after the rollback", before)
		l.pull[l.ref] = im.two
		l.updated()
		l.runs("after the update", "api-1 running two, web-1 running two, zero-1 running two")
		l.undo("the undo")
		l.runs("after the undo", before)
	})
	run("two images of one service", func(l *live) {
		l.start(web)
		liveDocker(l.t, "tag", im.three, l.ref)
		l.byHand("up", "-d", "--no-build", "--no-recreate", "--scale", "web=2")
		l.runs("before the update", "web-1 running one, web-2 running three")
		l.refused("service web runs two images", "+service web: "+l.ref+" names another image now")
	})
	// An up prints a line for each step, so this cuts it off after every one: the
	// up of an update, and the one that puts back what its broken image replaced.
	for name, ups := range map[string]int{"cut off": 0, "cut off in the rollback": 1} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for cut := 1; !t.Failed(); cut++ {
				l := newLive(t, im)
				l.start("services:\n  vpn:\n    SLEEPS\n    ALONE\n  app:\n    THREE\n    network_mode: service:vpn\n  web:\n    SLEEPS\n    ALONE\n    scale: 2\n")
				before := l.ps()
				l.ups, l.cut = ups, cut
				if ups > 0 {
					l.pull[l.ref] = im.broken
				}
				done := make(chan struct{})
				go func() {
					defer close(done)
					out, err := l.k.composeUpdate().Handler.Task(context.Background(), l.env("chg1"), l.input())
					t.Errorf("the update came back: %s, %v", out, err)
				}()
				<-done
				if l.cut == 0 {
					t.Logf("the up has %d lines", cut-1)
					return
				}
				when := fmt.Sprintf("cut off after line %d with %s", cut, l.quiet())
				l.cut = 0
				// The engine takes a change that left all as it was for one
				// that did nothing, and gives it no undo.
				es := l.h.journal.effects()
				obs, err := l.k.composeUpdate().Handler.Observe(context.Background(), l.env("chg1"), es[0])
				if err != nil {
					t.Fatal(err)
				}
				if string(obs.Current.State) == string(es[0].Before.State) {
					cs, err := l.k.composeContainersOf(context.Background(), l.name)
					running := slices.DeleteFunc(cs, func(c dockerapi.ContainerJSON) bool { return !c.State.Running })
					if err != nil || len(running) != 4 {
						t.Errorf("%s: %d containers run (%v), and the update counts as one that did nothing", when, len(running), err)
					}
				}
				l.undo(when)
				l.runs(when+", then undone,", before)
			}
		})
	}
}
