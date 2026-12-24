package docker

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/docker/autoupdate"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

const (
	csNginx   = `{"image": "nginx:1.27", "networks": {"default": null}}`
	csLeaves  = " does not run and stays as it is"
	csStarts  = " does not run now and is started again"
	csAnother = " than the project's files declare now"
)

// csLines are the plan's lines on services and containers.
func csLines(out core.PlanOutcome) []string {
	var lines []string
	for _, l := range out.Diff {
		if strings.HasPrefix(l.Text, "service ") || strings.HasPrefix(l.Text, "container ") {
			lines = append(lines, l.Op+l.Text)
		}
	}
	return lines
}

func (w *upWorld) plan(def core.ActionDef) (core.PlanOutcome, error) {
	return def.Handler.Plan(context.Background(), w.env("", ""), json.RawMessage(cuInput))
}

func csArgs(w *upWorld, verb string) []string {
	return composeArgs(w.p, w.p.Profiles, strings.Fields(verb)...)
}

// An update acts on the services that run, each with the containers it has, and
// on the jobs whose end one of them waits for. What else the project has or
// declares stays as it is, and the plan says so.
func TestComposeUpdateActsOnWhatRuns(t *testing.T) {
	ctx := context.Background()
	w := newUpWorld(t)
	w.declare(`{"held": `+csNginx+`, "job": `+csNginx+`, "prep": `+csNginx+`, "seed": `+csNginx+`, "spare": {"image": "nginx:1.27", "scale": 0}, "web": `+csNginx+`, "worker": `+csNginx+`}`, "")
	w.add("held", 1, dkRunning, func(c *dockerapi.ContainerJSON) { c.State.Status, c.State.Paused = "paused", true })
	const webWaits = "job:service_completed_successfully:false,seed:service_started:false,worker:service_started:true"
	w.add("web", 1, dkRunning, waits(webWaits))
	w.add("web", 2, dkRunning, waits(webWaits))
	w.add("web", 3, waits(webWaits))
	w.add("job", 1, waits("prep:service_completed_successfully"))
	w.add("prep", 1)
	w.add("seed", 1)
	w.add("worker", 1, waits("job:service_completed_successfully:false"))
	w.add("gone", 1, dkRunning, waits("seed:service_completed_successfully:false"))
	w.add("web", 9, dkRunning, func(c *dockerapi.ContainerJSON) { c.Config.Labels[oneOffLabel] = "True" })

	def := w.h.dk().composeUpdate()
	out, err := w.plan(def)
	if err != nil {
		t.Fatal(err)
	}
	pulled := func(s string) string {
		return "+service " + s + ": nginx:1.27 is pulled, and its container recreated when the image changed"
	}
	if got, want := csLines(out), []string{
		pulled("job"), "+container shop-job-1" + csStarts, pulled("prep"), "+container shop-prep-1" + csStarts,
		pulled("web"), "+container shop-web-3" + csStarts,
		" service held" + csLeaves, " service seed" + csLeaves, " service spare" + csLeaves, " service worker" + csLeaves,
		" container shop-gone-1 stays as it is: the project's files declare no service gone with its profiles",
	}; !slices.Equal(got, want) {
		t.Errorf("the plan says\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if text := "docker compose pull, then up -d --no-build of job, prep, web for project shop"; !cuHasLine(out.Diff, "+", text) {
		t.Errorf("plan %+v lacks %q", out.Diff, text)
	}

	res, err := w.task(t, w.env("chg1", ""), cuInput)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"job", "prep", "web"}; !slices.Equal(res.Services, want) || !slices.Equal(res.Changed, want) {
		t.Errorf("output %+v, want %q updated", res, want)
	}
	const services = " --no-deps --scale=job=1 --scale=prep=1 --scale=web=3 -- job prep web"
	n := len(w.h.cmds)
	if !slices.Equal(w.h.cmds[n-2].Args, csArgs(w, "pull --policy always -- job prep web")) || !slices.Equal(w.h.cmds[n-1].Args, csArgs(w, "up -d --no-build"+services)) {
		t.Errorf("the update ran %q and %q", w.h.cmds[n-2].Args, w.h.cmds[n-1].Args)
	}
	e := w.h.journal.effects()[0]
	if rec := w.record(e, false); len(rec.Services) != 3 || rec.Services["web"].ID != uwOld {
		t.Errorf("the update recorded %+v, want the images of what it updates", rec)
	}
	raw, _ := json.Marshal(res)
	if err := def.Handler.Verify(ctx, w.env("chg1", ""), json.RawMessage(cuInput), raw); err != nil {
		t.Errorf("Verify with services that do not run: %v", err)
	}
	if obs, err := def.Handler.Observe(ctx, w.env("chg1", ""), e); err != nil || string(obs.Current.State) != string(e.Post.State) {
		t.Errorf("Observe = %s, %v; want %s", obs.Current.State, err, e.Post.State)
	}
	for _, name := range []string{"shop-seed-1", "shop-worker-1", "shop-gone-1", "shop-web-9"} {
		if c, _ := w.h.docker.container(name); c.Image != uwOld || c.State.Running != (name == "shop-gone-1" || name == "shop-web-9") {
			t.Errorf("%s runs %s (%s), want it as it was", name, c.Image, c.State.Status)
		}
	}
	if _, err := def.Handler.Inverse(ctx, w.env("chg2", ""), e); err != nil {
		t.Fatal(err)
	}
	if last := w.h.cmds[len(w.h.cmds)-1].Args; !slices.Equal(last, csArgs(w, "up -d --no-build --pull missing"+services)) {
		t.Errorf("the undo ran %q", last)
	}
	if obs, err := def.Handler.Observe(ctx, w.env("chg1", ""), e); err != nil || string(obs.Current.State) != string(e.Before.State) || string(obs.Current.Version) != string(e.Before.Version) {
		t.Errorf("after the undo Observe = %s %s, %v; want %s %s", obs.Current.State, obs.Current.Version, err, e.Before.State, e.Before.Version)
	}

	t.Run("nothing runs", func(t *testing.T) {
		w := newUpWorld(t)
		w.add("web", 1)
		_, err := w.plan(w.h.dk().composeUpdate())
		ccRefused(t, err, errcode.DockerComposeUnavailable, "no service of project shop runs", "docker.compose.up")
		if _, err = w.task(t, w.env("chg1", ""), cuInput); len(w.verbs()) != 0 || len(w.h.journal.effects()) != 0 {
			t.Errorf("a refused update ran %v and journaled %v (%v)", w.verbs(), w.h.journal.effects(), err)
		}
	})
}

// What an up would change beside the image refuses the update, and the plan of
// the up that the refusal asks for names it.
func TestComposeUpdateRefusesWhatAnUpWouldChange(t *testing.T) {
	web := func(more string) string { return `{"web": {"image": "nginx:1.27", ` + more + `}}` }
	const vpn = `{"vpn": {"image": "nginx:1.27", "network_mode": "none"}, "web": {"image": "nginx:1.27", `
	mounted := func(m dockerapi.MountPoint) func(*dockerapi.ContainerJSON) {
		return func(c *dockerapi.ContainerJSON) { c.Mounts = []dockerapi.MountPoint{m} }
	}
	for name, tc := range map[string]struct {
		services, more string
		opts           []func(*dockerapi.ContainerJSON)
		also           func(w *upWorld)
		refused        string // "" for an update that goes on
		up             string // the line of the up's plan, "" for one that is the refusal's text
	}{
		"nothing": {services: web(`"networks": {"default": null}`)},
		"a network of another definition": {services: web(`"networks": {"default": null}`), refused: "service web runs with another network default" + csAnother,
			also: func(w *upWorld) {
				w.h.docker.putNetwork(dkNetwork("shop_default", func(n *dockerapi.Network) { n.Labels = map[string]string{configHashLabel: "other"} }))
			}},
		"a network of the same definition": {services: web(`"networks": {"default": null}`), also: func(w *upWorld) {
			// The SHA-256 of {"name":"shop_default","ipam":{}}.
			w.h.docker.putNetwork(dkNetwork("shop_default", func(n *dockerapi.Network) {
				n.Labels = map[string]string{configHashLabel: "cf68f29b281a26ea487d2f198485cc165808337181dfb0f69a28e1186000dcfa"}
			}))
		}},
		"a network outside the project": {services: web(`"networks": {"front": null}`), more: `"networks": {"front": {"name": "proxy", "external": true}},`,
			opts: []func(*dockerapi.ContainerJSON){dkOnNetwork(dkID("network:proxy"))}, also: func(w *upWorld) {
				w.h.docker.putNetwork(dkNetwork("proxy", func(n *dockerapi.Network) { n.Labels = map[string]string{configHashLabel: "of another project"} }))
			}},
		"a network it is not on": {services: web(`"networks": {"default": null, "front": null}`), refused: "service web runs with another network front" + csAnother,
			more: `"networks": {"default": {"name": "shop_default", "ipam": {}}, "front": {"name": "shop_front", "ipam": {}}},`,
			also: func(w *upWorld) { w.h.docker.putNetwork(dkNetwork("shop_front")) }},
		"a network that does not exist": {services: web(`"networks": {"front": null}`), refused: "service web runs with another network front" + csAnother,
			more: `"networks": {"front": {"name": "shop_front", "ipam": {}}},`},
		"its volume": {services: web(`"volumes": [{"type": "volume", "source": "data", "target": "/d"}]`), more: `"volumes": {"data": {"name": "shop_data"}},`,
			opts: []func(*dockerapi.ContainerJSON){mounted(dockerapi.MountPoint{Type: "volume", Name: "shop_data"})}},
		"another volume": {services: web(`"volumes": [{"type": "volume", "source": "data", "target": "/d"}]`), more: `"volumes": {"data": {"name": "shop_new"}},`,
			opts:    []func(*dockerapi.ContainerJSON){mounted(dockerapi.MountPoint{Type: "volume", Name: "shop_data"})},
			refused: "service web runs with another volume data" + csAnother},
		"its config": {services: web(`"configs": [{"source": "c"}]`), more: `"configs": {"c": {"name": "shop_c", "file": "/srv/shop/c.conf"}},`,
			opts: []func(*dockerapi.ContainerJSON){mounted(dockerapi.MountPoint{Type: "bind", Source: "/srv/shop/c.conf"})}},
		"another secret": {services: web(`"secrets": [{"source": "s"}]`), more: `"secrets": {"s": {"name": "shop_s", "file": "/srv/shop/new"}},`,
			opts:    []func(*dockerapi.ContainerJSON){mounted(dockerapi.MountPoint{Type: "bind", Source: "/srv/shop/old"})},
			refused: "service web runs with another secret s" + csAnother},
		"two images": {services: web(`"networks": {"default": null}`), refused: "service web runs two images",
			up: "service web: nginx:1.27 names another image now",
			also: func(w *upWorld) {
				w.add("web", 2, dkRunning, func(c *dockerapi.ContainerJSON) { c.Image = "sha256:" + dkID("before") })
			}},
		"the image of a container that stopped before": {services: web(`"networks": {"default": null}`), also: func(w *upWorld) {
			w.add("web", 2, func(c *dockerapi.ContainerJSON) { c.Image = "sha256:" + dkID("before") })
		}},
		"a network's owner that does not run": {services: vpn + `"network_mode": "service:vpn"}}`, refused: "service vpn does not run, and service web needs it",
			up: "container shop-vpn-1" + csStarts, also: func(w *upWorld) { w.add("vpn", 1) }},
		"a healthy service that does not run": {services: vpn + `"network_mode": "none"}}`, refused: "service vpn does not run, and service web needs it",
			opts: []func(*dockerapi.ContainerJSON){waits("vpn:service_healthy:false")},
			up:   "container shop-vpn-1" + csStarts, also: func(w *upWorld) { w.add("vpn", 1) }},
		"a healthy service that is to have no container": {services: `{"vpn": {"image": "nginx:1.27", "scale": 0}, "web": ` + csNginx + `}`,
			opts: []func(*dockerapi.ContainerJSON){waits("vpn:service_healthy:false")}},
		"a job without a container": {services: vpn + `"network_mode": "none"}}`, refused: "service vpn has no container",
			opts: []func(*dockerapi.ContainerJSON){waits("vpn:service_completed_successfully:false")}, up: "service vpn has no container"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newUpWorld(t)
			w.declare(tc.services, tc.more)
			w.add("web", 1, append([]func(*dockerapi.ContainerJSON){dkRunning}, tc.opts...)...)
			if tc.also != nil {
				tc.also(w)
			}
			_, err := w.plan(w.h.dk().composeUpdate())
			if tc.refused == "" {
				if err != nil {
					t.Fatalf("the plan answers %v", err)
				}
				if _, err := w.task(t, w.env("chg1", ""), cuInput); err != nil {
					t.Fatalf("the update answers %v", err)
				}
				return
			}
			ccRefused(t, err, errcode.DockerComposeConfigChanged, tc.refused, "docker.compose.up on project shop first")
			if _, err := w.task(t, w.env("chg1", ""), cuInput); err == nil || len(w.verbs()) != 0 || len(w.h.journal.effects()) != 0 {
				t.Errorf("the update answers %v, ran %v and journaled %v", err, w.verbs(), w.h.journal.effects())
			}
			out, err := w.plan(w.h.dk().composeUp())
			if err != nil {
				t.Fatal(err)
			}
			line := tc.up
			if line == "" {
				line = tc.refused
			}
			if !cuHasLine(out.Diff, "+", line) {
				t.Errorf("the plan of the up says %q, want %q", csLines(out), line)
			}
		})
	}
}

// Compose keeps nothing of a value that the files or a variable give a config
// or a secret. So it counts as reviewed when the files are those that Darkpanel
// ran last.
func TestComposeUpdateHoldsValuesAgainstTheLastRun(t *testing.T) {
	w := newUpWorld(t)
	w.declare(`{"web": {"image": "nginx:1.27", "configs": [{"source": "c"}], "networks": {"default": null}}}`, `"configs": {"c": {"name": "shop_c", "content": "x"}},`)
	refused := func() {
		t.Helper()
		_, err := w.plan(w.h.dk().composeUpdate())
		ccRefused(t, err, errcode.DockerComposeConfigChanged, "service web is given config c by the project's files, and Darkpanel has no record of running them as they are now")
	}
	refused()
	up := func() {
		t.Helper()
		if _, err := w.h.dk().composeUp().Handler.Apply(context.Background(), w.env("chg1", ""), json.RawMessage(cuInput)); err != nil {
			t.Fatal(err)
		}
		if _, err := w.plan(w.h.dk().composeUpdate()); err != nil {
			t.Fatalf("after an up the plan answers %v", err)
		}
	}
	up()
	w.h.files["/srv/shop/compose.yaml"] = dkFile{Mode: 0o644, Data: []byte("services: {web: {image: nginx:1.27}}\n")}
	refused()
	// Neither gives the container the value that the files have now.
	for run, def := range map[string]core.ActionDef{"restart": w.h.dk().composeRestart(), "pull": w.h.dk().composePull()} {
		out, err := w.plan(def)
		if line := "the project's files changed since Darkpanel last ran them: docker.compose.up applies them, not a " + run; err != nil || !cuHasLine(out.Diff, " ", line) {
			t.Errorf("the plan %+v of a %s (%v) lacks %q", out.Diff, run, err, line)
		}
		if _, err := def.Handler.Apply(context.Background(), w.env("chg-"+run, ""), json.RawMessage(cuInput)); err != nil {
			t.Fatal(err)
		}
		refused()
	}
	up()
}

// An update leaves the image of a service alone that no registry has or whose
// pull policy says so, and those of the others go on. The plan says which.
func TestComposeUpdateKeepsWhatIsNotPulled(t *testing.T) {
	w := newUpWorld(t)
	const built, never = `"image": "shop/app:dev", "build": {"context": "/srv/shop"}, "networks": {"default": null}`, `"image": "nginx:1.27", "pull_policy": "never", "networks": {"default": null}`
	w.h.docker.putImage(dockerapi.ImageSummary{ID: "sha256:" + dkID("built"), RepoTags: []string{"shop/app:dev"}, Containers: -1, SharedSize: -1})
	w.add("app", 1, dkRunning, func(c *dockerapi.ContainerJSON) { c.Config.Image, c.Image = "shop/app:dev", "sha256:"+dkID("built") })
	w.declare(`{"app": {`+built+`}, "web": `+csNginx+`}`, "")
	out, err := w.plan(w.h.dk().composeUpdate())
	const kept = "service app: shop/app:dev is not pulled, because it came from no registry; its container is recreated only when another image on this host has that name now"
	if err != nil || !cuHasLine(out.Diff, "+", kept) {
		t.Errorf("the plan %+v (%v) lacks %q", out.Diff, err, kept)
	}
	res, err := w.task(t, w.env("chg1", ""), cuInput)
	if err != nil || !slices.Equal(res.Services, []string{"app", "web"}) || !slices.Equal(res.Changed, []string{"web"}) {
		t.Errorf("the update answers %+v, %v; want web changed", res, err)
	}
	n := len(w.h.cmds)
	if !slices.Equal(w.h.cmds[n-2].Args, csArgs(w, "pull --policy always -- web")) || !slices.Equal(w.h.cmds[n-1].Args, csArgs(w, "up -d --no-build --no-deps --scale=app=1 --scale=web=1 -- app web")) {
		t.Errorf("the update ran %q and %q", w.h.cmds[n-2].Args, w.h.cmds[n-1].Args)
	}

	w.declare(`{"app": {`+built+`}, "web": {`+never+`}}`, "")
	_, err = w.plan(w.h.dk().composeUpdate())
	ccRefused(t, err, errcode.DockerComposeUnavailable, "would pull no image of project shop", "service app: it came from no registry", "service web: the service's pull policy is never")
}

// Docker has the network, the processes and the IPC that a container shares by
// the ID of the other container. One that does not run is not recreated with that
// one, and does not start again after it.
func TestComposeUpdateNamesWhatItCutsOff(t *testing.T) {
	for _, shares := range []func(h *dockerapi.HostConfig, id string){
		func(h *dockerapi.HostConfig, id string) { h.NetworkMode = "container:" + id },
		func(h *dockerapi.HostConfig, id string) { h.PidMode = "container:" + id },
		func(h *dockerapi.HostConfig, id string) { h.IpcMode = "container:" + id },
	} {
		w := newUpWorld(t)
		w.declare(`{"app": `+csNginx+`, "job": `+csNginx+`, "web": `+csNginx+`}`, "")
		web, _ := w.h.docker.container("shop-web-1")
		uses := func(c *dockerapi.ContainerJSON) { shares(&c.HostConfig, web.ID) }
		w.add("app", 1, uses)
		w.add("job", 1)
		w.add("gone", 1, dkRunning, uses)
		out, err := w.plan(w.h.dk().composeUpdate())
		if err != nil {
			t.Fatal(err)
		}
		const cut = " uses the network, processes or IPC of service web: once that one is recreated, it does not work again until it is made anew too, as docker.compose.up does"
		if got, want := csLines(out)[1:], []string{" service app" + csLeaves, " service job" + csLeaves, "-container shop-app-1" + cut,
			" container shop-gone-1 stays as it is: the project's files declare no service gone with its profiles", "-container shop-gone-1" + cut}; !slices.Equal(got, want) {
			t.Errorf("the plan says\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
}

func TestComposeUpdatePlanFollowsNetworkUsers(t *testing.T) {
	w := newUpWorld(t)
	before, err := w.plan(w.h.dk().composeUpdate())
	if err != nil {
		t.Fatal(err)
	}
	w.h.docker.put(dkContainer("outside", dkRunning, nuUses("shop-web-1")))
	after, err := w.plan(w.h.dk().composeUpdate())
	if err != nil {
		t.Fatal(err)
	}
	if before.StateHash == after.StateHash {
		t.Error("the approved plan stays valid although another container would lose its network")
	}
}

// Compose names the .env in the project's directory in no label, and no hash of
// it holds a value that a secret takes from there. A container that is made anew
// gets the value the file has then, so neither an update, an automatic one nor
// an undo goes on once the file is another than at the last run.
func TestComposeUpdateKnowsTheDefaultEnvFile(t *testing.T) {
	ctx := context.Background()
	w := newUpWorld(t)
	w.p.EnvFiles = nil
	value := func(v string) { w.h.files["/srv/shop/.env"] = dkFile{Mode: 0o600, Data: []byte("V=" + v + "\n")} }
	value("one")
	// The last run was one of v1.0.0-rc.5, which recorded nothing of that file.
	if _, err := w.h.db.Writer().Exec("UPDATE docker_projects SET env_files_json = '[]', run_hash = ?", w.h.dk().hashFiles(w.p.Files, "")); err != nil {
		t.Fatal(err)
	}
	w.declare(`{"web": {"image": "nginx:1.27", "secrets": [{"source": "s"}], "networks": {"default": null}}}`, `"secrets": {"s": {"name": "shop_s", "environment": "V"}},`)
	def, up := w.h.dk().composeUpdate(), w.h.dk().composeUp()
	const unknown = "service web is given secret s by the project's files, and Darkpanel has no record of running them as they are now"
	const renews = "service web is recreated, because a value of its configs or secrets may have changed"
	refused := func(actor string) {
		t.Helper()
		_, err := def.Handler.Plan(ctx, w.env("", actor), json.RawMessage(cuInput))
		ccRefused(t, err, errcode.DockerComposeConfigChanged, unknown, "docker.compose.up on project shop first")
	}
	upPlan := func(changed bool) {
		t.Helper()
		out, err := w.plan(up)
		if err != nil {
			t.Fatal(err)
		}
		if got := slices.ContainsFunc(out.Diff, func(l core.DiffLine) bool { return strings.HasPrefix(l.Text, "config hash ") }); got != changed || !cuHasLine(out.Diff, "+", renews) {
			t.Errorf("the plan of the up says that the files changed: %v, want %v, and that %q: %+v", got, changed, renews, out.Diff)
		}
	}
	refused("")
	upPlan(false)
	if _, err := up.Handler.Apply(ctx, w.env("chg1", ""), json.RawMessage(cuInput)); err != nil {
		t.Fatal(err)
	}
	w.add("web", 1, dkRunning)
	if _, err := w.task(t, w.env("chg2", core.ActorAutoUpdate), cuInput); err != nil || w.image() != uwFresh {
		t.Fatalf("the update answers %v and leaves %s", err, w.image())
	}

	value("two")
	ups, es := w.ups, w.h.journal.effects()
	refused("")
	refused(core.ActorAutoUpdate)
	if a, ok, err := autoupdate.LastAttempt(ctx, w.h.db, "shop"); err != nil || !ok || a.Result != autoupdate.Refused {
		t.Errorf("the automatic update left the attempt %+v, %v", a, err)
	}
	upPlan(true)
	const back = "put the project's files back as they were"
	ccRefused(t, def.Handler.UndoCheck(ctx, w.env("chg2", ""), es), errcode.DockerComposeConfigChanged, unknown, back)
	_, err := def.Handler.Inverse(ctx, w.env("chg2", ""), es[0])
	ccRefused(t, err, errcode.DockerComposeConfigChanged, unknown, back)
	if w.ups != ups {
		t.Errorf("a refusal ran %d ups", w.ups-ups)
	}

	value("one")
	if err := def.Handler.UndoCheck(ctx, w.env("chg2", ""), es); err != nil {
		t.Fatalf("UndoCheck with the file as it was: %v", err)
	}
	if _, err := def.Handler.Inverse(ctx, w.env("chg2", ""), es[0]); err != nil || w.image() != uwOld {
		t.Errorf("the undo answers %v and leaves %s", err, w.image())
	}
}

// An update applies nothing of the project's files, so files that changed since
// Darkpanel ran them last stay changed, and the plan says who applies them.
func TestComposeUpdateLeavesTheRecordOfRuns(t *testing.T) {
	w := newUpWorld(t)
	const line = "the project's files changed since Darkpanel last ran them: docker.compose.up applies them, not an update"
	planned := func() string {
		t.Helper()
		out, err := w.plan(w.h.dk().composeUpdate())
		if err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(out.Diff, func(l core.DiffLine) bool { return strings.Contains(l.Text, "config hash") }) {
			t.Errorf("the plan %+v changes the hash of the last run", out.Diff)
		}
		if cuHasLine(out.Diff, " ", line) {
			return line
		}
		return ""
	}
	if got := planned(); got != "" {
		t.Errorf("the plan of a project that was never run says %q", got)
	}
	if _, err := w.h.dk().composeUp().Handler.Apply(context.Background(), w.env("chg1", ""), json.RawMessage(cuInput)); err != nil {
		t.Fatal(err)
	}
	if got := planned(); got != "" {
		t.Errorf("right after a run the plan says %q", got)
	}
	w.h.files["/srv/shop/compose.yaml"] = dkFile{Mode: 0o644, Data: []byte("services: {web: {image: nginx:1.27}, new: {image: redis:7}}\n")}
	if planned() == "" {
		t.Errorf("after an edit the plan lacks %q", line)
	}
	before := cuRow(t, w.h)
	w.h.clock.Advance(time.Hour)
	if _, err := w.task(t, w.env("chg2", ""), cuInput); err != nil {
		t.Fatal(err)
	}
	if after := cuRow(t, w.h); after.RunHash != before.RunHash || !after.LastRun.Equal(before.LastRun) || before.RunHash == w.h.dk().configHash(w.p) {
		t.Errorf("the update recorded a run: %+v, before it %+v", after, before)
	}
}

// The undo of an update that was cut off finds containers of both sides, and
// one made with the ID of a container that is gone. Files that declare what
// they did when the update began hold nothing new, so none of that counts.
func TestComposeUndoAfterACut(t *testing.T) {
	ctx := context.Background()
	w := newUpWorld(t)
	if _, err := w.task(t, w.env("chg1", ""), cuInput); err != nil {
		t.Fatal(err)
	}
	w.add("web", 1, dkRunning, func(c *dockerapi.ContainerJSON) { c.Config.Labels[configHashLabel] = strings.Repeat("c", 64) })
	w.add("web", 2, func(c *dockerapi.ContainerJSON) {
		c.Name = "/0123456789ab_shop-web-1"
		c.Config.Labels["com.docker.compose.container-number"] = "1"
	})
	def, es := w.h.dk().composeUpdate(), w.h.journal.effects()
	if _, err := def.Handler.Inverse(ctx, w.env("chg1", ""), es[0]); err != nil {
		t.Fatalf("Inverse: %v", err)
	}
	if last := w.h.cmds[len(w.h.cmds)-1].Args; !slices.Equal(last, csArgs(w, "up -d --no-build --pull missing --no-deps --scale=web=1 -- web")) {
		t.Errorf("the undo ran %q", last)
	}

	// A service whose containers somebody pruned since gets one again.
	for _, name := range []string{"shop-web-1", "0123456789ab_shop-web-1"} {
		if err := w.h.docker.RemoveContainer(ctx, name, dockerapi.RemoveContainerOptions{Force: true}); err != nil {
			t.Fatal(err)
		}
	}
	ups := w.ups
	short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	if _, err := def.Handler.Inverse(short, w.env("chg1", ""), es[0]); err == nil || w.ups != ups+1 {
		t.Errorf("Inverse without a container ran %d ups and answered %v; want one, which starts none on this host", w.ups-ups, err)
	}
	if last := w.h.cmds[len(w.h.cmds)-1].Args; !slices.Equal(last, csArgs(w, "up -d --no-build --pull missing --no-deps --scale=web=1 -- web")) {
		t.Errorf("the undo without a container ran %q", last)
	}
}

// The files of a project may change after its update, and somebody may start or
// remove containers by hand. An undo that would apply other files, or that
// finds other images than the update left, is refused before it starts. No
// docker.compose.up helps: it closes the undo.
func TestComposeUndoIsRefusedUpFront(t *testing.T) {
	ctx := context.Background()
	w := newUpWorld(t)
	w.add("web", 2, dkRunning)
	if _, err := w.task(t, w.env("chg1", ""), cuInput); err != nil {
		t.Fatal(err)
	}
	def, es := w.h.dk().composeUpdate(), w.h.journal.effects()
	check := func() error { return def.Handler.UndoCheck(ctx, w.env("chg1", ""), es) }
	now := func(hash, image string) func(*dockerapi.ContainerJSON) {
		return func(c *dockerapi.ContainerJSON) { c.Config.Labels[configHashLabel], c.Image = hash, image }
	}
	if err := check(); err != nil {
		t.Fatalf("UndoCheck: %v", err)
	}
	stopped := now(uwHash, uwFresh)
	w.add("web", 2, stopped)
	if err := check(); err != nil {
		t.Errorf("UndoCheck of a service somebody stopped since: %v", err)
	}

	edited := `{"web": {"image": "nginx:1.27", "environment": {"A": "b"}, "networks": {"default": null}}}`
	other := strings.Repeat("c", 64)
	w.declare(edited, "")
	w.add("web", 1, dkRunning, now(other, uwFresh))
	err := check()
	ccRefused(t, err, errcode.DockerComposeConfigChanged, "service web"+runsAnother, "put the project's files back as they were")
	if strings.Contains(err.Error(), "docker.compose.up") {
		t.Errorf("the refusal %q sends to an up, after which the undo is closed", err)
	}
	w.add("web", 1, dkRunning, now(uwHash, uwFresh))
	if err := check(); err != nil {
		t.Errorf("UndoCheck once the containers run what the files declare: %v", err)
	}
	w.declare(`{"api": `+csNginx+`}`, "")
	ccRefused(t, check(), errcode.DockerComposeConfigChanged, "the project's files declare no service web")

	w.declare(edited, "")
	w.add("web", 1, dkRunning, now(uwHash, "sha256:"+dkID("by hand")))
	ccRefused(t, check(), errcode.UndoConflict, "service web of project shop")
	for _, name := range []string{"shop-web-1", "shop-web-2"} {
		if err := w.h.docker.RemoveContainer(ctx, name, dockerapi.RemoveContainerOptions{Force: true}); err != nil {
			t.Fatal(err)
		}
	}
	ccRefused(t, check(), errcode.UndoConflict, "service web of project shop")
}

// The engine takes an update that was cut off for one that did nothing when each
// service is as it was found. One is not once a container of it is on another
// image or stopped; a container that only waits to replace one that runs is no
// change yet. What was stopped after an update has ended is no matter of its
// undo, which goes on only while the services are as the update left them.
func TestComposeUpdateObservesACut(t *testing.T) {
	ctx := context.Background()
	number := func(name, n string) func(*dockerapi.ContainerJSON) {
		return func(c *dockerapi.ContainerJSON) {
			c.Name, c.Image, c.Config.Labels["com.docker.compose.container-number"] = "/"+name, uwFresh, n
		}
	}
	stopped := func(c *dockerapi.ContainerJSON) { c.State = dockerapi.ContainerState{Status: "exited"} }
	const as, stops = `{"services":{"job":{"id":"OLD","ref":"nginx:1.27"},"web":{"id":"WEB","ref":"nginx:1.27"}}`, `,"stopped":["web"]`
	for name, tc := range map[string]struct {
		cut  func(w *upWorld)
		web  string
		stop string
	}{
		"before anything":             {func(*upWorld) {}, uwOld, ""},
		"with the new container made": {func(w *upWorld) { w.add("web", 7, number("0123456789ab_shop-web-1", "1")) }, uwOld, ""},
		"with one container stopped":  {func(w *upWorld) { w.add("web", 2, stopped) }, uwOld, stops},
		"with one container stopped for another": {func(w *upWorld) {
			w.add("web", 1, stopped)
			w.add("web", 7, number("zz_shop-web-1", "1"))
		}, uwFresh, stops},
		"after one of two containers": {func(w *upWorld) { w.add("web", 2, dkRunning, number("shop-web-2", "2")) }, uwFresh, ""},
		"after somebody scaled it down": {func(w *upWorld) {
			for _, name := range []string{"shop-web-2", "shop-web-3"} {
				if err := w.h.docker.RemoveContainer(ctx, name, dockerapi.RemoveContainerOptions{Force: true}); err != nil {
					w.h.t.Fatal(err)
				}
			}
		}, uwOld, ""},
		"after both": {func(w *upWorld) {
			w.add("web", 1, dkRunning, number("shop-web-1", "1"))
			w.add("web", 2, dkRunning, number("shop-web-2", "2"))
		}, uwFresh, ""},
	} {
		t.Run(name, func(t *testing.T) {
			w := newUpWorld(t)
			w.declare(`{"job": `+csNginx+`, "web": `+csNginx+`}`, "")
			w.add("web", 1, dkRunning, waits("job:service_completed_successfully:false"))
			w.add("web", 2, dkRunning)
			w.add("web", 3)
			w.add("job", 1)
			// An update that ends at its pull records what it found.
			w.h.results[cuKey(csArgs(w, "pull --policy always -- job web"))] = core.CmdResult{ExitCode: 1}
			env := w.env("chg1", "")
			env.Exec = cuExec{Runner: w.h}
			if _, err := w.task(t, env, cuInput); err == nil {
				t.Fatal("an update whose pull fails succeeded")
			}
			e := w.h.journal.effects()[0]
			tc.cut(w)

			state := func(web, stop string) string {
				return strings.NewReplacer("OLD", uwOld, "WEB", web).Replace(as) + stop + "}"
			}
			def := w.h.dk().composeUpdate()
			for _, s := range []core.EffectState{core.EffectIntended, core.EffectUnresolved, core.EffectUndoing} {
				e.State = s
				obs, err := def.Handler.Observe(ctx, w.env("chg1", ""), e)
				if want := state(tc.web, tc.stop); err != nil || string(obs.Current.State) != want || string(obs.Current.Version) != string(e.Before.Version) {
					t.Errorf("Observe of an effect that is %s = %s, %v; want %s", s, obs.Current.State, err, want)
				}
			}
			for _, post := range []string{"", stops} {
				e.State, e.Post = core.EffectMade, &core.StateDoc{State: json.RawMessage(state(uwFresh, post))}
				obs, err := def.Handler.Observe(ctx, w.env("chg1", ""), e)
				if want := state(tc.web, post); err != nil || string(obs.Current.State) != want {
					t.Errorf("Observe of an effect that was made and left %s = %s, %v; want %s", e.Post.State, obs.Current.State, err, want)
				}
			}
		})
	}
}

// Compose drops label_file from the configuration it prints, though it hashes
// it: beside an env_file a container's hash matches neither what the files
// declare nor what they resolve to.
func TestComposeUpdateKnowsLabelFiles(t *testing.T) {
	s := newComposeShop(t, `services:
  both: {image: "nginx:1.27", env_file: app.env, label_file: "${DIR}/app.labels"}
  labels: {image: "nginx:1.27", label_file: [app.labels]}
  plain: {image: "nginx:1.27", env_file: app.env}
`)
	s.write(".env", "DIR="+s.dir+"\n")
	s.write("app.env", "A=1\n")
	s.write("app.labels", "team=ops\n")
	s.made(`services:
  both: {image: "nginx:1.27", environment: {A: "1"}, label_file: ./app.labels}
  labels: {image: "nginx:1.27", label_file: [app.labels]}
  plain: {image: "nginx:1.27", environment: {A: "1"}}
`)
	if _, err := s.plan(s.k.composeUpdate()); err != nil {
		t.Fatalf("the plan of a project nobody changed since its up: %v", err)
	}
	if got := s.upNames(); len(got) != 0 {
		t.Errorf("the plan of an up that changes nothing names %q", got)
	}
	s.write("app.labels", "team=dev\n")
	s.refused(errcode.DockerComposeConfigChanged, "service both"+runsAnother)
	if got := s.upNames(); !slices.Equal(got, []string{"both", "labels"}) {
		t.Errorf("after an edit of app.labels the plan of an up names %q", got)
	}
	if err := os.Remove(filepath.Join(s.dir, "app.labels")); err != nil {
		t.Fatal(err)
	}
	s.refused(errcode.DockerComposeUnavailable, "config")
}

// Compose gives a service with use_api_socket more than its configuration
// says, and hashes that. No up makes the two equal, so the refusal sends
// nobody to one.
func TestComposeUpdateOfTheAPISocket(t *testing.T) {
	w := newUpWorld(t)
	w.declare(`{"web": {"image": "nginx:1.27", "use_api_socket": true, "networks": {"default": null}}}`, "")
	w.add("web", 1, dkRunning, func(c *dockerapi.ContainerJSON) { c.Config.Labels[configHashLabel] = strings.Repeat("c", 64) })
	w.resolved(core.CmdResult{Stdout: []byte("web " + uwHash + "\n")})
	_, err := w.plan(w.h.dk().composeUpdate())
	ccRefused(t, err, errcode.DockerComposeUnavailable, "service web", "use_api_socket", byHandOf(w.p.Directory, "-f", w.p.Files[0], "--env-file", w.p.EnvFiles[0]))
	if strings.Contains(err.Error(), "docker.compose.up") {
		t.Errorf("the refusal %q asks for an up that changes nothing", err)
	}
}

// byHandOf are the commands that update the project shop on the host. Without
// their first two words Docker would not find the host's registry sign-ins.
func byHandOf(dir string, files ...string) string {
	const env = "HOME= DOCKER_CONFIG=/var/lib/darkpanel/agent/docker-config docker compose"
	shop := " --project-directory " + dir + " -p shop " + strings.Join(files, " ")
	return "; to update it all the same, run this on the host: " + env + shop + " pull && " + env + shop + " up -d"
}

// Compose reads the files that a project's own include, with the .env beside
// each, and names none of them. No run of the project tells whether a value from
// there is still the one that a container was given, so the refusal sends nobody
// to one.
func TestComposeUpdateOfFilesThatIncludeOthers(t *testing.T) {
	const file = "include: [more/compose.yaml]\nservices:\n  plain: {image: \"nginx:1.27\"}\n"
	const given = "  web: {image: \"nginx:1.27\", secrets: [s]}\n"
	shop := func(t *testing.T, file string) *composeShop {
		s := newComposeShop(t, "services: {}\n")
		if err := os.Mkdir(filepath.Join(s.dir, "more"), 0o700); err != nil {
			t.Fatal(err)
		}
		s.write("more/compose.yaml", "secrets:\n  s: {environment: V}\n")
		s.write("more/.env", "V=one\n")
		s.write("compose.yaml", file)
		s.made(file)
		return s
	}
	plain := shop(t, file)
	if _, err := plain.plan(plain.k.composeUpdate()); err != nil {
		t.Errorf("the update of a service that is given no value: %v", err)
	}
	s := shop(t, file+given)
	text := s.refused(errcode.DockerComposeUnavailable, "service web is given secret s by its value, and the project's files include others")
	if want := byHandOf(s.dir, "-f", filepath.Join(s.dir, "compose.yaml")); strings.Contains(text, "docker.compose.up") || !strings.HasSuffix(text, want) {
		t.Errorf("the refusal %q does not end with %q", text, want)
	}
	const line = "service web is given secret s by its value, and the project's files include others, which Darkpanel does not compare: a container that is made anew gets the value they have now"
	if out, err := s.plan(s.k.composeUp()); err != nil || !cuHasLine(out.Diff, "+", line) || says(out, "service plain is given") {
		t.Errorf("the plan of an up %+v (%v) lacks %q", out.Diff, err, line)
	}
}

func says(out core.PlanOutcome, text string) bool {
	return slices.ContainsFunc(out.Diff, func(l core.DiffLine) bool { return strings.Contains(l.Text, text) })
}

// An up clears what one that was cut off left, or Compose can fail on it.
func TestUpClearsWhatACutLeft(t *testing.T) {
	w := newUpWorld(t)
	w.add("web", 7, func(c *dockerapi.ContainerJSON) {
		c.Name, c.Created, c.State.Status = "/0123456789ab_shop-web-1", "2026-10-02T00:00:00Z", "created"
		c.Config.Labels["com.docker.compose.container-number"] = "1"
	})
	if _, err := w.h.dk().composeUp().Handler.Apply(context.Background(), w.env("chg1", ""), json.RawMessage(cuInput)); err != nil {
		t.Fatal(err)
	}
	if _, ok := w.h.docker.container("0123456789ab_shop-web-1"); ok || w.ups != 1 {
		t.Errorf("after %d ups the container that was only made is there: %t", w.ups, ok)
	}
	if c, ok := w.h.docker.container("shop-web-1"); !ok || !c.State.Running {
		t.Error("the service's container is gone")
	}
}

// The plan of an up names what the project's files give another number of
// containers, and what it starts.
func TestUpPlanNamesNumbersAndStarts(t *testing.T) {
	w := newUpWorld(t)
	w.declare(`{"cache": `+csNginx+`, "idle": {"image": "nginx:1.27", "scale": 0}, "more": {"image": "nginx:1.27", "deploy": {"replicas": 3}}, "spare": {"image": "nginx:1.27", "scale": 0}, "web": `+csNginx+`}`, "")
	w.add("web", 1, dkRunning)
	w.add("web", 2, dkRunning)
	w.add("cache", 1)
	w.add("idle", 1)
	w.add("more", 1, dkRunning)
	out, err := w.plan(w.h.dk().composeUp())
	if err != nil {
		t.Fatal(err)
	}
	if !cuHasLine(out.Diff, " ", "no container is recreated") || says(out, "are created or recreated") {
		t.Errorf("the plan of an up that recreates nothing says %+v", out.Diff)
	}
	if got, want := csLines(out), []string{
		"+container shop-cache-1" + csStarts,
		"-service idle: the number of its containers changes from 1 to 0",
		"+service more: the number of its containers changes from 1 to 3",
		"-service web: the number of its containers changes from 2 to 1",
	}; !slices.Equal(got, want) {
		t.Errorf("the plan says\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// Compose compares no value that a container is given as a config or secret, so
// an up after a change of the files makes the containers of such a service anew
// once the whole project is up. The others stay.
func TestUpRenewsWhatIsGivenByValue(t *testing.T) {
	ctx := context.Background()
	w := newUpWorld(t)
	w.add("side", 1, dkRunning)
	w.declare(`{"web": {"image": "nginx:1.27", "secrets": [{"source": "s"}], "networks": {"default": null}},
		"side": {"image": "nginx:1.27", "networks": {"default": null}},
		"new": {"image": "nginx:1.27", "secrets": [{"source": "s"}], "networks": {"default": null}}}`,
		`"secrets": {"s": {"name": "shop_s", "environment": "V"}},`)
	up := w.h.dk().composeUp()
	const line = "service web is recreated, because a value of its configs or secrets may have changed"
	run := func(when string, renews bool) {
		t.Helper()
		out, err := w.plan(up)
		if err != nil {
			t.Fatal(err)
		}
		if cuHasLine(out.Diff, "+", line) != renews || says(out, "service side is recreated") || says(out, "service new is recreated") || says(out, "Darkpanel has no record") {
			t.Errorf("%s the plan is %+v, want web made anew: %v", when, out.Diff, renews)
		}
		w.h.cmds = nil
		if _, err := up.Handler.Apply(ctx, w.env("chg1", ""), json.RawMessage(cuInput)); err != nil {
			t.Fatal(err)
		}
		var ups []string
		for _, c := range w.h.cmds {
			if i := slices.Index(c.Args, "up"); i >= 0 {
				ups = append(ups, strings.Join(c.Args[i:], " "))
			}
		}
		want := []string{"up -d --no-build"}
		if renews {
			want = append(want, "up -d --no-build --pull missing --force-recreate --no-deps -- web")
		}
		if !slices.Equal(ups, want) {
			t.Errorf("%s Compose ran %q, want %q", when, ups, want)
		}
	}
	run("without a record", true)
	run("with the files of the last run", false)
	w.add("new", 1, dkRunning)
	if out, err := w.plan(up); err != nil || !cuHasLine(out.Diff, " ", "no service changes, so no container is recreated") || says(out, "are created or recreated") {
		t.Errorf("the plan of an up that changes nothing: %+v (%v)", out.Diff, err)
	}
	w.h.docker.fail("InspectNetwork", errNoAnswer)
	if out, err := w.plan(up); err != nil || says(out, "no service changes") {
		t.Errorf("the plan of an up that could not compare all: %+v (%v)", out.Diff, err)
	}
	if err := w.h.docker.RemoveContainer(ctx, dkID("shop-new-1"), dockerapi.RemoveContainerOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	w.h.files["/srv/shop/.env"] = dkFile{Mode: 0o600, Data: []byte("V=two\n")}
	run("after a change", true)

	// One that does not run gets the value from Compose, which starts it.
	w.h.files["/srv/shop/.env"] = dkFile{Mode: 0o600, Data: []byte("V=three\n")}
	if _, err := w.h.docker.StopContainer(ctx, dkID("shop-web-1"), 0); err != nil {
		t.Fatal(err)
	}
	run("after a change with a stopped container", false)
}

// Compose pulls the image of some services at an up although the host has it,
// so the plan cannot say that no container is recreated.
func TestUpPlanNamesWhatCanBePulled(t *testing.T) {
	w := newUpWorld(t)
	for policy, pulls := range map[string]bool{"always": true, "daily": true, "every_12h": true, "missing": false, "if_not_present": false, "never": false, "build": false} {
		w.declare(`{"web": {"image": "nginx:1.27", "pull_policy": "`+policy+`", "networks": {"default": null}}}`, "")
		out, err := w.plan(w.h.dk().composeUp())
		if err != nil || says(out, "service web has the pull policy "+policy+": ") != pulls || says(out, "no service changes") == pulls {
			t.Errorf("with the pull policy %s the plan is %+v (%v), want a line about a pull: %v", policy, out.Diff, err, pulls)
		}
	}
}
