package docker

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/core/schema"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// TestM12NoSecretsAnywhere gives a project of the host, a stack and a
// database instance env values that stand in their containers' environment,
// labels and command, in Compose's resolved configuration and in what a
// failing Compose prints. It then runs every read for each role, and the
// plans, results and errors of the update and the update window, and checks
// that no value comes back in an answer, a plan, an error, an effect, the
// journal or the log (M12 A3, A7).
func TestM12NoSecretsAnywhere(t *testing.T) {
	ctx := context.Background()
	secrets := []string{"m12-env-value-one", "m12-env-value-two"}
	w := newUpWorld(t)
	h := w.h
	h.docker.store = icContainerd
	h.docker.registry["nginx:1.27"] = dockerapi.Descriptor{Digest: uwFresh}
	hold := func(name, project, dir string) {
		c, ok := h.docker.container(name)
		if !ok {
			t.Fatalf("no container %s", name)
		}
		c.Config.Env = []string{"API_KEY=" + secrets[0], "DB_URL=postgres://app:" + secrets[1] + "@db/app"}
		c.Config.Cmd = []string{"serve", "--key=" + secrets[0]}
		c.Config.Entrypoint = []string{"/run.sh", secrets[1]}
		c.Config.Labels["app.key"] = secrets[0]
		c.Config.Labels[projectLabelName], c.Config.Labels[projectLabelDir] = project, dir
		h.docker.put(c)
	}
	for _, c := range []struct{ name, project, dir string }{
		{"shop-web-1", "shop", "/srv/shop"},
		{"blog-web-1", "blog", stacksTree + "/blog/repo"},
		{"darkpanel-db-pg1", "darkpanel-db-pg1", "/var/lib/darkpanel-data/databases/pg1"},
	} {
		if c.name != "shop-web-1" {
			h.docker.put(dkContainer(c.name, dkRunning, dkLabels(map[string]string{serviceLabel: "web"}), func(j *dockerapi.ContainerJSON) {
				j.Image, j.Config.Image = uwOld, "nginx:1.27"
			}))
			ccDiscover(t, h, c.project, c.dir, []string{c.dir + "/compose.yaml"}, nil)
		}
		hold(c.name, c.project, c.dir)
	}
	const env = `"image": "nginx:1.27",`
	resolved := strings.Replace(cuConfigJSON, env, env+` "environment": {"API_KEY": "`+secrets[0]+`"}, "labels": {"app.key": "`+secrets[1]+`"},`, 1)
	if resolved == cuConfigJSON {
		t.Fatal("the resolved configuration holds no value")
	}
	ccConfig(h, w.p, w.p.Profiles, resolved)
	// The images of a project without containers are read from there.
	idle := ccProject(t, h, "idle")
	ccConfig(h, idle, idle.Profiles, strings.Replace(resolved, `"nginx:1.27"`, `"redis:7"`, 1))
	icImage(h, "redis:7", icDigest('1'), icDigest('2'))

	var log bytes.Buffer
	base := w.env("", "")
	base.Log = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	mod := newModule(h.dk(), h.clock)
	reg, err := core.NewRegistry(mod)
	if err != nil {
		t.Fatal(err)
	}
	journal := &coretest.MemJournal{}
	eng, err := lifecycle.New(lifecycle.Config{
		Side: core.SideAgent, Registry: reg, Validator: schema.NewValidator(), Journal: journal, Redact: schema.Redact, Base: base,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(eng.Close)

	var seen []any
	answers := 0
	keep := func(v any, err error) {
		t.Helper()
		if err != nil {
			seen = append(seen, err.Error(), errcode.From(err))
			return
		}
		answers++
		seen = append(seen, v)
	}
	ref := func(name string) core.ActionRef { return core.ActionRef{Name: ID + "." + name, Version: 1} }

	principals := []core.Principal{
		{Actor: "user:u2", UserID: "u2", Scope: core.ScopeRead, Source: "test"},
		{Actor: "user:u3", UserID: "u3", Scope: core.ScopeOperate, Source: "test"},
		{Actor: "user:u1", UserID: "u1", Scope: core.ScopeAdmin, Source: "test"},
	}
	for _, p := range principals {
		for _, rd := range []struct{ name, in string }{
			{"images.check", `{"force":true}`}, {"images.updates", `{}`}, {"container.inspect", `{"container":"shop-web-1"}`},
			{"container.inspect", `{"container":"blog-web-1"}`}, {"container.inspect", `{"container":"darkpanel-db-pg1"}`},
		} {
			raw, err := eng.Read(ctx, p, ref(rd.name), json.RawMessage(rd.in))
			keep(string(raw), err)
		}
		for _, res := range mod.resources() {
			env := base
			env.Principal = p
			raw, err := res.Read(ctx, env)
			keep(string(raw), err)
		}
		// Nobody is shown the values of a module's containers.
		for _, c := range []string{"blog-web-1", "darkpanel-db-pg1"} {
			raw, err := eng.Reveal(ctx, p, ref("container.reveal-env"), json.RawMessage(`{"container":"`+c+`"}`))
			if errcode.From(err).Code != errcode.DockerOwned {
				t.Errorf("reveal-env of %s for %s answered %s, %v; want %s", c, p.Scope, raw, err, errcode.DockerOwned)
			}
			keep(string(raw), err)
		}
	}
	if want := len(principals) * (5 + len(mod.resources())); answers != want {
		t.Fatalf("%d of %d reads answered: %v", answers, want, seen)
	}
	if !strings.Contains(fmt.Sprint(seen...), "redis:7") {
		t.Error("the project without containers was not read")
	}

	admin := principals[2]
	pv, err := eng.Plan(ctx, admin, ref("project.autoupdate"), json.RawMessage(`{"project":"shop","start":"02:00","end":"04:00"}`), core.PlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	keep(pv, nil)
	v, err := eng.Apply(ctx, admin, pv.PlanID, core.ApplyOptions{})
	if err != nil || v.State != core.StateCompleted {
		t.Fatalf("docker.project.autoupdate = %+v, %v", v, err)
	}
	keep(v, nil)
	pv, err = eng.Plan(ctx, admin, ref("compose.update"), json.RawMessage(cuInput), core.PlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	keep(pv, nil)

	// The task: one that works, one whose up fails and is rolled back, and
	// one whose Compose prints the values as it fails.
	run := func(changeID string) error {
		t.Helper()
		env := w.env(changeID, "")
		env.Log = base.Log
		out, err := w.task(t, env, cuInput)
		keep(out, err)
		return err
	}
	if err := run("chg1"); err != nil {
		t.Fatal(err)
	}
	w.failUps = w.ups + 1
	if err := run("chg2"); err == nil {
		t.Error("an update whose containers do not start succeeded")
	}
	printed := core.CmdResult{ExitCode: 1, Stderr: []byte("invalid interpolation of " + secrets[0] + " and " + secrets[1] + "\n")}
	for i, args := range [][]string{{"up", "-d", "--no-build", "--no-deps", "--scale=web=1", "--", "web"}, {"pull", "--", "web"}, {"config", "--hash", "*"},
		{"config", "--format", "json"}, {"config", "--format", "json", "--no-interpolate"}} {
		h.results[cuKey(composeArgs(w.p, w.p.Profiles, args...))] = printed
		if err := run("chg" + string(rune('3'+i))); err == nil {
			t.Errorf("an update whose compose %s fails succeeded", args[0])
		}
		for _, name := range []string{"compose.update", "compose.up"} {
			pv, err := eng.Plan(ctx, admin, ref(name), json.RawMessage(cuInput), core.PlanOptions{})
			keep(pv, err)
		}
	}

	seen = append(seen, h.journal.effects(), journal.Entries(), log.String())
	b, err := json.Marshal(seen)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range secrets {
		if i := bytes.Index(b, []byte(s)); i >= 0 {
			t.Errorf("an answer, plan, error, effect, the journal or the log holds the value %s: ...%s", s, b[max(0, i-200):min(len(b), i+80)])
		}
	}
}
