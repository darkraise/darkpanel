package docker

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/core/schema"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// TestM12NoSecretsAnywhere gives a project of the host, a stack and a
// database instance env values that stand in their containers' environment,
// labels and command, in Compose's resolved configuration and in what a
// failing Compose prints. It then runs every read for each role, and the
// plans, results and errors of the update and the update window, and checks
// that no value comes back in an answer, a plan, an error, an effect, the
// journal or the log (M12 A3, A7). The same goes for the passwords of registry
// sign-ins, which the registry repeats in what it answers to a sign-in, a check, a
// pull and Compose, and no table holds them unsealed.
func TestM12NoSecretsAnywhere(t *testing.T) {
	ctx := context.Background()
	secrets := []string{"m12-env-value-one", "m12-env-value-two", "m12-registry-first", "m12-registry-second"}
	for _, password := range secrets[2:] {
		secrets = append(secrets, base64.StdEncoding.EncodeToString([]byte("acme:"+password)))
	}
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
	var disk registryRig
	base.Files = registryFiles{h, &disk}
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
		t.Fatalf("docker.project.autoupdate = %+v, %+v, %v", v, v.Error, err)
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

	signIn := func(password string, answer error) core.ChangeView {
		t.Helper()
		h.docker.onAuth = func(_ context.Context, auth dockerapi.RegistryAuth) error {
			if auth.Username == "acme" {
				return answer
			}
			return dkAPIError(401, "unauthorized")
		}
		in := `{"registry":"r.example","user":"acme","password":"` + password + `"}`
		pv, err := eng.Plan(ctx, admin, ref("registry.login"), json.RawMessage(in), core.PlanOptions{})
		keep(pv, err)
		if err != nil {
			return core.ChangeView{}
		}
		v, err := eng.Apply(ctx, admin, pv.PlanID, core.ApplyOptions{})
		keep(v, err)
		effects, err := eng.Effects(ctx, v.ID)
		keep(effects, err)
		raw, err := eng.Read(ctx, admin, ref("registry.list"), json.RawMessage(`{}`))
		keep(string(raw), err)
		return v
	}
	for _, words := range []string{"denied: no %s, %s", "odd: %s, %s", "login attempt to https://r.example/v2/ failed with status: 418 %s, %s"} {
		if v := signIn(secrets[2], dkAPIError(500, words, secrets[2], secrets[4])); v.ID != "" {
			t.Errorf("a sign-in that the registry answers with %q went through", words)
		}
	}
	if !strings.Contains(log.String(), "odd: [redacted]") {
		t.Error("the log has nothing of an answer that the refusal sends the reader there for")
	}
	// Once it is stored, the registry repeats it to whatever uses it, and takes it no
	// more or says nothing that the Engine knows.
	private := ccProject(t, h, "private")
	ccConfig(h, private, private.Profiles, `{"name":"private","services":{"web":{"image":"r.example/app:1"}}}`)
	icImage(h, "r.example/app:1", icDigest('3'), icDigest('3'))
	icContainer(h, "private-1", "r.example/app:1", nil)
	h.docker.pulls["r.example/app:1"] = []dockerapi.PullMessage{{Status: "Pull complete"}}
	said := func(words string) string { return words + " " + secrets[2] + ", " + secrets[4] }
	h.docker.onRequest = func(ref string, auth dockerapi.RegistryAuth) error {
		if !strings.HasPrefix(ref, "r.example/") || auth.Password == "" {
			return nil
		}
		return dkAPIError(500, "%s", said("denied:"))
	}
	stderr := []byte(" Image r.example/app:1 Error " + said("denied:") + "\n")
	for _, args := range [][]string{{"pull"}, {"up", "-d", "--no-build"}} {
		h.results[cuKey(composeArgs(private, private.Profiles, args...))] = core.CmdResult{ExitCode: 18, Stderr: stderr}
	}
	for words, code := range map[string]errcode.Code{"unauthorized:": errcode.DockerRegistryRefused, "strange:": errcode.DockerRegistryUnreachable} {
		for action, in := range map[string]string{"images.check": `{"force":true}`, "image.pull": `{"image":"r.example/app:1"}`,
			"compose.pull": `{"project":"private"}`, "compose.up": `{"project":"private"}`} {
			if v := signIn(secrets[2], nil); v.State != core.StateCompleted {
				t.Fatalf("the sign-in ended %s: %+v", v.State, v.Error)
			}
			h.docker.onAuth = func(context.Context, dockerapi.RegistryAuth) error { return dkAPIError(500, "%s", said(words)) }
			if action == "images.check" {
				raw, err := eng.Read(ctx, admin, ref(action), json.RawMessage(in))
				keep(string(raw), err)
				if want := map[errcode.Code]string{errcode.DockerRegistryRefused: "current", errcode.DockerRegistryUnreachable: "unreachable"}[code]; !strings.Contains(string(raw), want) {
					t.Errorf("a registry that says %q: the check answers %s, %v, want r.example/app:1 %s", words, raw, err, want)
				}
				continue
			}
			pv, err := eng.Plan(ctx, admin, ref(action), json.RawMessage(in), core.PlanOptions{})
			keep(pv, err)
			v, err := eng.Apply(ctx, admin, pv.PlanID, core.ApplyOptions{Confirmation: pv.Confirmation})
			for err == nil && v.State == core.StateApplying {
				time.Sleep(time.Millisecond)
				v, err = eng.Change(ctx, v.ID)
			}
			keep(v, err)
			feed, stop := mod.pulls.subscribe(ctx, v.ID)
			if action == "image.pull" {
				keep(plDrain(t, feed), nil)
			}
			stop()
			// The pull goes on without a sign-in that is refused.
			if goesOn := action == "image.pull" && code == errcode.DockerRegistryRefused; goesOn != (v.State == core.StateCompleted) ||
				!goesOn && (v.Error == nil || v.Error.Code != string(code)) {
				t.Errorf("a registry that says %q: docker.%s ended %s: %+v, want %s", words, action, v.State, v.Error, code)
			}
		}
	}
	if !strings.Contains(log.String(), "strange: [redacted]") {
		t.Error("the log has nothing of an answer that the Engine does not know")
	}
	h.docker.onRequest = nil
	first, second := signIn(secrets[2], nil), signIn(secrets[3], nil)
	if first.State != core.StateCompleted || second.State != core.StateCompleted {
		t.Fatalf("the sign-ins ended %s and %s", first.State, second.State)
	}
	disk.onWrite = func() error { return errDKBoom }
	if v := signIn(secrets[2], nil); v.State != core.StateFailed {
		t.Errorf("a sign-in whose file cannot be written ended %s", v.State)
	}
	if _, err := eng.Undo(ctx, admin, second.ID, nil); err != nil {
		t.Fatal(err)
	}
	for v := second; v.State != core.StateReverted; time.Sleep(time.Millisecond) {
		if v, err = eng.Change(ctx, second.ID); err != nil || v.State == core.StateNeedsRepair {
			t.Fatalf("the undo ended %s, %v", v.State, err)
		}
		keep(v, err)
	}
	disk.onWrite = nil
	pv, err = eng.Plan(ctx, admin, ref("registry.logout"), json.RawMessage(`{"registry":"r.example"}`), core.PlanOptions{})
	keep(pv, err)
	v, err = eng.Apply(ctx, admin, pv.PlanID, core.ApplyOptions{Confirmation: pv.Confirmation})
	keep(v, err)
	if v.State != core.StateCompleted {
		t.Errorf("the sign-out ended %s: %+v", v.State, v.Error)
	}
	seen = append(seen, tables(t, h.db))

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

// tables is what every table of db holds, a blob as the text it may be.
func tables(t *testing.T, db *store.DB) []string {
	t.Helper()
	read := func(query string) (out []string) {
		rows, err := db.Read().Query(query)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		columns, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		values, into := make([]sql.RawBytes, len(columns)), make([]any, len(columns))
		for i := range values {
			into[i] = &values[i]
		}
		for rows.Next() {
			if err := rows.Scan(into...); err != nil {
				t.Fatal(err)
			}
			for _, v := range values {
				out = append(out, string(v))
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	var out []string
	for _, table := range read("SELECT name FROM sqlite_master WHERE type = 'table'") {
		out = append(out, read(`SELECT * FROM "`+table+`"`)...)
	}
	return out
}
