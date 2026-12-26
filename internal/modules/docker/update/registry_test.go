package update

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/modules/docker/registryauth"
	"github.com/darkraise/darkpanel/internal/modules/docker/registryauth/registryauthtest"
	"github.com/darkraise/darkpanel/internal/platform"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

const (
	shopRegistry = "registry.example:5000" // of service db
	shopImages   = `{"name":"shop","services":{"web":{"image":"nginx:1.27"},"db":{"image":"registry.example:5000/team/postgres:17","environment":{"POSTGRES_PASSWORD":"hunter2"}}}}`
	shopDB       = shopRegistry + "/team/postgres:17"
	sharedTab    = " under Registries on the host's Docker tab"
)

// signInRig is shop on a host whose sign-ins are in an agent's database.
type signInRig struct {
	t          *testing.T
	api        *fakeAPI
	run        *fakeRunner
	env        core.Env
	clock      *coretest.FakeClock
	log        strings.Builder
	dir        registryauthtest.Dir
	registries registryauthtest.Registries
}

func newSignInRig(t *testing.T) (*signInRig, func() Deps) {
	t.Helper()
	r := &signInRig{t: t, clock: coretest.NewFakeClock(time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC))}
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "agent.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	set, err := store.CoreMigrations(store.SideAgent)
	if err != nil {
		t.Fatal(err)
	}
	res, err := store.Migrate(t.Context(), db, store.MigrateOptions{Side: store.SideAgent, BinaryVersion: "test",
		BackupRoot: filepath.Join(t.TempDir(), "backups"), Keep: 5, Now: r.clock.Now()}, set, []store.MigrationSet{{Module: "docker", FS: os.DirFS("../migrations/agent")}})
	if err != nil || len(res.Failed) > 0 {
		t.Fatalf("migrate: %+v, %v", res, err)
	}
	r.env = core.Env{DB: db, Files: r.dir.Files(platform.NewFiles(platform.FilesConfig{TestMode: true})), Sealer: coretest.Sealer{}, Clock: r.clock,
		Log: slog.New(slog.NewTextHandler(&r.log, nil))}
	var d Deps
	r.api, r.run, d = shopRig()
	d.Lstat, d.ReadFile = r.dir.Lstat(d.Lstat), r.dir.ReadFile(d.ReadFile)
	// Each call of an action has its own.
	return r, func() Deps {
		d := d
		d.Registries = registryauth.New(r.env, &r.registries, d.Lstat, d.ReadFile)
		return d
	}
}

func (r *signInRig) exec(query string, args ...any) {
	r.t.Helper()
	if err := r.env.DB.Write(r.t.Context(), func(tx *sql.Tx) error {
		_, err := tx.Exec(query, args...)
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
}

// takes has shopRegistry take password alone, and give its image to nobody
// without a sign-in when it is private. A request with another password fails
// with wrong.
func (r *signInRig) takes(password string, private bool, wrong []byte) {
	r.registries.Answer = func(auth dockerapi.RegistryAuth) error {
		if auth.Password == password {
			return nil
		}
		return registryauthtest.Refusal(auth)
	}
	r.run.answer = func(_ context.Context, _ core.Cmd, verb string) *core.CmdResult {
		sent := r.dir.Entries()[shopRegistry]
		switch {
		case verb == "config":
			return &core.CmdResult{Stdout: []byte(shopImages)}
		case verb == "down", sent == password, sent == "" && !private:
			return nil
		case sent == "":
			return &core.CmdResult{ExitCode: 18, Stderr: registryauthtest.Denied(shopDB)}
		}
		return &core.CmdResult{ExitCode: 18, Stderr: wrong}
	}
}

// verbs are the Compose commands that ran so far, without their arguments.
func (r *signInRig) verbs() string {
	var out []string
	for _, cmd := range r.run.vectors() {
		verb, _, _ := strings.Cut(strings.TrimPrefix(cmd, shopPrefix), " ")
		out = append(out, verb)
	}
	return strings.Join(out, " ")
}

// Every run that may pull finds the sign-ins in its configuration, whatever an
// agent left there that stopped, and with the docker module off too.
func TestRegistryCompose(t *testing.T) {
	r, deps := newSignInRig(t)
	ctx := t.Context()
	r.exec("INSERT INTO core_meta (key, value) VALUES ('module_enabled.docker', '0')")
	registryauthtest.SignIn(t, r.env, shopRegistry, "right")
	var found []string
	on := r.run.on
	r.run.on = func(verb string) {
		found = append(found, verb+" "+r.dir.Entries()[shopRegistry])
		on(verb)
	}
	if _, err := Run(ctx, deps(), shop, time.Second); err != nil {
		t.Fatal(err)
	}
	registryauthtest.SignIn(t, r.env, shopRegistry, "newer")
	on = func(string) {
		r.api.add("shop", "web", "c-web2", "sha256:web1", "nginx:1.27", running, "unless-stopped")
		r.api.add("shop", "db", "c-db2", "sha256:db1", shopDB, healthy, "unless-stopped")
	}
	if err := Rollback(ctx, deps(), shop, shopRecord); err != nil {
		t.Fatal(err)
	}
	if want := []string{"pull right", "up right", "up newer"}; !slices.Equal(found, want) {
		t.Errorf("Compose found %q, want %q", found, want)
	}
	if n := r.registries.Asked(); n != 0 {
		t.Errorf("%d questions about a sign-in that nothing refused", n)
	}

	// Without its file a run is not made, but for one that asks no registry.
	registryauthtest.SignIn(t, r.env, shopRegistry, "newest")
	found = nil
	d := deps()
	d.Registries = registryauth.New(r.env, nil, d.Lstat, func(path string) ([]byte, error) {
		if strings.HasSuffix(path, "/config.json") {
			return nil, fs.ErrPermission
		}
		return d.ReadFile(path)
	})
	before := len(r.api.logged())
	for name, err := range map[string]error{"PullUp": PullUp(ctx, d, shop, time.Second), "Rollback": Rollback(ctx, d, shop, shopRecord)} {
		if errcode.From(err).Code != errcode.DockerComposeUnavailable || !core.IsDefinite(err) {
			t.Errorf("%s with a file that cannot be read = %v, want a Definite %s", name, err, errcode.DockerComposeUnavailable)
		}
	}
	if got := r.api.logged()[before:]; len(got) != 0 {
		t.Errorf("calls %q, want no tag moved and no command", got)
	}
	if err := Compose(ctx, d, shop, "restart"); err != nil {
		t.Errorf("restart: %v", err)
	}
	if err := Down(ctx, d, shop); err != nil {
		t.Errorf("Down: %v", err)
	}

	d.Registries = nil
	before = len(r.api.logged())
	for name, err := range map[string]error{
		"PullUp": PullUp(ctx, d, shop, time.Second), "Down": Down(ctx, d, shop), "Rollback": Rollback(ctx, d, shop, shopRecord), "restart": Compose(ctx, d, shop, "restart"),
	} {
		if err == nil {
			t.Errorf("%s without the sign-ins passed", name)
		}
	}
	if got := r.api.logged()[before:]; len(got) != 0 {
		t.Errorf("without the sign-ins: calls %q, want none", got)
	}
}

// A sign-in that its registry takes no more keeps no public image away, and one
// that it takes again gets a private one. Neither makes more than one more run.
func TestRegistryComposeOnceMore(t *testing.T) {
	const lockout = "toomanyrequests: too many failed login attempts for username or IP address"
	wrong := registryauthtest.WrongPassword(shopDB)
	for name, c := range map[string]struct {
		stored  string // the password; "old" is one that the registry no longer takes
		state   string
		private bool
		stderr  []byte
		auth    error // what the registry says of the sign-in, nil by its password
		runs    string
		now     string
		refused string
	}{
		"expired, public":           {"old", registryauth.Accepted, false, wrong, nil, "pull config pull up", registryauth.Refused, ""},
		"locked out, public":        {"old", registryauth.Accepted, false, []byte("Error response from daemon: " + lockout + "\n"), &dockerapi.APIError{StatusCode: 429, Message: lockout}, "pull config pull up", registryauth.Refused, ""},
		"expired, private":          {"old", registryauth.Accepted, true, wrong, nil, "pull config pull config", registryauth.Refused, "it no longer accepts the sign-in stored on this host; an admin can replace it" + sharedTab + ", and Check now there asks " + shopRegistry + " again"},
		"accepted again, private":   {"right", registryauth.Refused, true, wrong, nil, "pull config pull up", registryauth.Accepted, ""},
		"set aside, public":         {"old", registryauth.Refused, false, wrong, nil, "pull up", registryauth.Refused, ""},
		"set aside still, private":  {"old", registryauth.Refused, true, wrong, nil, "pull config", registryauth.Refused, "it no longer accepts the sign-in stored on this host; an admin can replace it" + sharedTab + ", and Check now there asks " + shopRegistry + " again"},
		"accepted, public, no wait": {"right", registryauth.Accepted, false, wrong, nil, "pull up", registryauth.Accepted, ""},
	} {
		t.Run(name, func(t *testing.T) {
			r, deps := newSignInRig(t)
			registryauthtest.SignIn(t, r.env, shopRegistry, c.stored)
			r.exec("UPDATE docker_registry_logins SET state = ?", c.state)
			r.clock.Advance(time.Hour)
			r.takes("right", c.private, c.stderr)
			if c.auth != nil {
				r.registries.Answer = func(dockerapi.RegistryAuth) error { return c.auth }
			}
			_, err := Run(t.Context(), deps(), shop, time.Second)
			if e := errcode.From(err); c.refused == "" && err != nil || c.refused != "" &&
				(e.Code != errcode.DockerRegistryRefused || e.Detail != shopRegistry+" refused the image of service db in project shop: "+c.refused) {
				t.Errorf("Run = %v, want the refusal %q", err, c.refused)
			}
			if got := r.verbs(); got != c.runs {
				t.Errorf("commands %q, want %q", got, c.runs)
			}
			if got := registryauthtest.State(t, r.env, shopRegistry); got != c.now {
				t.Errorf("the sign-in is %s, want %s", got, c.now)
			}
			want := map[string]string{}
			if c.now == registryauth.Accepted {
				want[shopRegistry] = c.stored
			}
			if got := r.dir.Entries(); !maps.Equal(got, want) {
				t.Errorf("the file holds %q, want %q", got, want)
			}
			if err != nil && strings.Contains(err.Error(), "old") || strings.Contains(r.log.String(), "password old") {
				t.Errorf("the password is in %v or in the log %s", err, r.log.String())
			}
		})
	}

	// One more run is the most, whatever the sign-ins say.
	_, run, always := shopRig()
	run.answer = func(_ context.Context, _ core.Cmd, verb string) *core.CmdResult {
		if verb == "config" {
			return &core.CmdResult{Stdout: []byte(shopImages)}
		}
		return &core.CmdResult{ExitCode: 18, Stderr: wrong}
	}
	always.Registries = alwaysAgain{}
	if err := PullUp(t.Context(), always, shop, time.Second); err == nil || len(run.vectors()) != 4 {
		t.Errorf("err = %v after the commands %q, want the pull twice, with a look at the images after each", err, run.vectors())
	}

	// The configuration can no longer be written: what the first run showed is
	// the better answer.
	r, deps := newSignInRig(t)
	registryauthtest.SignIn(t, r.env, shopRegistry, "old")
	r.takes("right", false, wrong)
	d := deps()
	d.Registries = brokenAfterwards{d.Registries, new(int)}
	if err := PullUp(t.Context(), d, shop, time.Second); errcode.From(err).Code != errcode.DockerRegistryRefused || r.verbs() != "pull config" {
		t.Errorf("err = %v after %q, want %s after the one run", err, r.verbs(), errcode.DockerRegistryRefused)
	}
}

// While a run is under way somebody else may change the sign-in that it had: an
// update beside it that finds the token expired, an admin, an image check. The run
// is made once more with what is stored then, and a good sign-in is not blamed.
func TestRegistryComposeSignInMeanwhile(t *testing.T) {
	for name, c := range map[string]struct {
		stored, state string
		private       bool
		meanwhile     func(t *testing.T, r *signInRig, deps func() Deps)
		runs          string
	}{
		"another update sets it aside": {"old", registryauth.Accepted, false, func(t *testing.T, _ *signInRig, deps func() Deps) {
			if _, err := Run(t.Context(), deps(), shop, time.Second); err != nil {
				t.Errorf("the other update: %v", err)
			}
		}, "pull pull config pull up config pull up"},
		"a first sign-in": {"", "", true, func(t *testing.T, r *signInRig, _ func() Deps) {
			registryauthtest.SignIn(t, r.env, shopRegistry, "right")
		}, "pull config pull up"},
		"a new password": {"old", registryauth.Accepted, true, func(t *testing.T, r *signInRig, _ func() Deps) {
			registryauthtest.SignIn(t, r.env, shopRegistry, "right")
		}, "pull config pull up"},
		"a check takes it back": {"right", registryauth.Refused, true, func(t *testing.T, _ *signInRig, deps func() Deps) {
			if err := deps().Registries.(*registryauth.Host).Recheck(t.Context(), true); err != nil {
				t.Fatal(err)
			}
		}, "pull config pull up"},
	} {
		t.Run(name, func(t *testing.T) {
			r, deps := newSignInRig(t)
			if c.stored != "" {
				registryauthtest.SignIn(t, r.env, shopRegistry, c.stored)
				r.exec("UPDATE docker_registry_logins SET state = ?", c.state)
			}
			r.clock.Advance(time.Hour)
			r.takes("right", c.private, registryauthtest.WrongPassword(shopDB))
			plain, first := r.run.answer, true
			r.run.answer = func(ctx context.Context, cmd core.Cmd, verb string) *core.CmdResult {
				res := plain(ctx, cmd, verb)
				if first {
					first = false
					c.meanwhile(t, r, deps)
				}
				return res
			}
			if _, err := Run(t.Context(), deps(), shop, time.Second); err != nil {
				t.Errorf("Run = %v, want it made once more with the sign-in of now", err)
			}
			if got := r.verbs(); got != c.runs {
				t.Errorf("commands %q, want %q", got, c.runs)
			}
		})
	}
}

// On a host with a credential helper that needs a desktop session every pull
// fails while the file names no registry, those of public images too: before the
// first sign-in, and once the last one was set aside.
func TestRegistryComposeRunsNoHelper(t *testing.T) {
	for name, password := range map[string]string{"no sign-in": "", "an expired one": "old"} {
		r, deps := newSignInRig(t)
		if password != "" {
			registryauthtest.SignIn(t, r.env, shopRegistry, password)
		}
		r.clock.Advance(time.Hour)
		r.takes("right", false, registryauthtest.WrongPassword(shopDB))
		plain := r.run.answer
		r.run.answer = func(ctx context.Context, cmd core.Cmd, verb string) *core.CmdResult {
			if verb != "config" && r.dir.RunsHelper() {
				return &core.CmdResult{ExitCode: 1, Stderr: []byte("error getting credentials - err: exit status 1, out: `Cannot autolaunch D-Bus without X11 DISPLAY`\n")}
			}
			return plain(ctx, cmd, verb)
		}
		if _, err := Run(t.Context(), deps(), shop, time.Second); err != nil {
			t.Errorf("%s: %v after %q", name, err, r.verbs())
		}
	}
}

// An update of some services asks and speaks of their registries alone, and its
// second run is for the same services as its first.
func TestRegistryComposeOfSomeServices(t *testing.T) {
	const sparse = "Error response from daemon: denied\n"
	some := shop
	some.Services = []string{"db"}
	for want, p := range map[string]Project{
		"Docker Hub or " + shopRegistry + " refused an image of project shop, and Compose does not say which of them; an admin can see the sign-ins" + sharedTab: shop,
		shopRegistry + " refused the image of service db in project shop: it asks for a sign-in, or has no such image; an admin can sign in" + sharedTab:         some,
	} {
		r, deps := newSignInRig(t)
		r.run.answer = func(_ context.Context, _ core.Cmd, verb string) *core.CmdResult {
			if verb == "config" {
				return &core.CmdResult{Stdout: []byte(shopImages)}
			}
			return &core.CmdResult{ExitCode: 18, Stderr: []byte(sparse)}
		}
		if e := errcode.From(PullUp(t.Context(), deps(), p, time.Second)); e.Code != errcode.DockerRegistryRefused || e.Detail != want {
			t.Errorf("services %q: %s %q\nwant %q", p.Services, e.Code, e.Detail, want)
		}
	}

	r, deps := newSignInRig(t)
	registryauthtest.SignIn(t, r.env, shopRegistry, "old")
	r.takes("right", false, registryauthtest.WrongPassword(shopDB))
	if err := PullUp(t.Context(), deps(), some, time.Second); err != nil {
		t.Fatal(err)
	}
	pull := shopPrefix + "pull -- db"
	if got, want := r.run.vectors(), []string{pull, shopPrefix + "config --format json", pull, shopPrefix + "up -d --no-build --no-deps --scale=db=1 -- db"}; !slices.Equal(got, want) {
		t.Errorf("commands %q, want %q", got, want)
	}
}

// An up pulls the images of volumes and hooks as well. The sign-in to their
// registry is the one to ask about, and the error names no other.
func TestRegistryComposeImagesOfVolumes(t *testing.T) {
	const models = "ghcr.io/acme/models:1"
	const config = `{"services":{"web":{"image":"nginx:1.27","volumes":[{"type":"bind","source":"/srv/shop/data","target":"/data"},` +
		`{"type":"image","source":"` + models + `","target":"/models"}],"pre_start":[{"command":["init"],"image":"quay.io/acme/init:1"}]}}}`
	for _, private := range []bool{false, true} {
		r, deps := newSignInRig(t)
		registryauthtest.SignIn(t, r.env, "ghcr.io", "old")
		r.registries.Answer = registryauthtest.Refusal
		r.run.answer = func(_ context.Context, _ core.Cmd, verb string) *core.CmdResult {
			sent := r.dir.Entries()["ghcr.io"]
			switch {
			case verb == "config":
				return &core.CmdResult{Stdout: []byte(config)}
			case verb == "up" && sent != "":
				return &core.CmdResult{ExitCode: 18, Stderr: registryauthtest.WrongPassword(models)}
			case verb == "up" && private:
				return &core.CmdResult{ExitCode: 18, Stderr: registryauthtest.Denied(models)}
			}
			return nil
		}
		err := PullUp(t.Context(), deps(), shop, time.Second)
		if !private {
			if err != nil || r.verbs() != "pull up config up" {
				t.Errorf("a public image: %v after %q, want the up once more without the sign-in", err, r.verbs())
			}
			continue
		}
		const want = "ghcr.io refused the image of service web's volume in project shop: it no longer accepts the sign-in stored on this host; "
		if e := errcode.From(err); e.Code != errcode.DockerRegistryRefused || !strings.HasPrefix(e.Detail, want) {
			t.Errorf("a private image: %s %q\nwant %q", e.Code, e.Detail, want)
		}
	}
	if got, want := shop.images(t.Context(), configOf(config), nil), map[string]string{"web": "nginx:1.27", "web:volume 1": models, "web:pre_start 0": "quay.io/acme/init:1"}; !maps.Equal(got, want) {
		t.Errorf("the project names %q, want %q", got, want)
	}
}

// configOf is a runner whose commands all print text.
func configOf(text string) core.Runner {
	return &fakeRunner{api: newFakeAPI(), answer: func(context.Context, core.Cmd, string) *core.CmdResult { return &core.CmdResult{Stdout: []byte(text)} }}
}

// alwaysAgain sees a better chance in every other run.
type alwaysAgain struct{ noSignIns }

func (alwaysAgain) Explain(context.Context, string, map[string]string, []byte) (bool, error) {
	return true, errors.New("refused")
}

// brokenAfterwards can write its file once.
type brokenAfterwards struct {
	Registries
	syncs *int
}

func (b brokenAfterwards) Sync(ctx context.Context) error {
	if *b.syncs++; *b.syncs > 1 {
		return errors.New("no space left on device")
	}
	return b.Registries.Sync(ctx)
}

// What a person reads of a failed run. Compose's stderr may hold values of the
// project's environment, and only a registry's refusal is one.
func TestRegistryComposeText(t *testing.T) {
	const denied = `failed to resolve reference "` + shopDB + `": pull access denied, repository does not exist or may require authorization: authorization failed: no basic auth credentials`
	const secret = `time="2026-12-23T11:02:27Z" level=warning msg="The \"hunter2\" variable is not set. Defaulting to a blank string."` + "\n"
	const command = "HOME= DOCKER_CONFIG=/var/lib/darkpanel/agent/docker-config " +
		"docker compose --project-directory /srv/shop -p shop -f /srv/shop/compose.yaml -f /srv/shop/extra.yaml --env-file /srv/shop/.env --profile web "
	stack := shop
	stack.Commit, stack.MaxMemory = "0123abc", 512<<20
	instance := shop
	instance.Label = "instance pg1"

	refusal := func(p Project, off bool) string {
		step := "an admin can sign in" + sharedTab
		if off {
			step = "turn the docker module on to change its sign-ins"
		}
		return shopRegistry + " refused the image of service db in " + p.label() + ": it asks for a sign-in, or has no such image; " + step
	}
	for name, stderr := range map[string]string{
		"5.6": secret + " Image nginx:1.27 Pulling \n Image " + shopDB + " Pulling \n Image " + shopDB + " Error " + denied +
			"\n Image nginx:1.27 Interrupted \nError response from daemon: " + denied + "\nError response from daemon: " + denied + "\n",
		"2.35": secret + " web Pulling \n db Pulling \n db Error " + denied + "\n web Error " + denied + "\nError response from daemon: " + denied + "\n",
		"2.24": secret + " web Pulling \n db Pulling \n web Error \n db Error \nError response from daemon: " + denied + "\n",
	} {
		for _, p := range []Project{shop, stack, instance} {
			for _, off := range []bool{false, true} {
				r, deps := newSignInRig(t)
				if off {
					r.exec("INSERT INTO core_meta (key, value) VALUES ('module_enabled.docker', '0')")
				}
				r.run.answer = func(ctx context.Context, cmd core.Cmd, verb string) *core.CmdResult {
					if verb != "config" {
						return &core.CmdResult{ExitCode: 18, Stderr: []byte(stderr)}
					}
					if until, ok := ctx.Deadline(); !ok || time.Until(until) > time.Minute || cmd.MaxMemory != p.MaxMemory {
						t.Errorf("the look at the images may last until %v and take %s, want a minute and %s", until, cmd.MaxMemory, p.MaxMemory)
					}
					return &core.CmdResult{Stdout: []byte(shopImages)}
				}
				err := PullUp(t.Context(), deps(), p, time.Second)
				if e := errcode.From(err); e.Code != errcode.DockerRegistryRefused || e.Detail != refusal(p, off) {
					t.Errorf("%s, %s, off %t: %s %q\nwant %q", name, p.label(), off, e.Code, e.Detail, refusal(p, off))
				}
				if got := r.verbs(); got != "pull config" {
					t.Errorf("%s: commands %q, want no other run", name, got)
				}
				if strings.Contains(r.log.String(), "hunter2") {
					t.Errorf("%s: the log holds what Compose printed: %s", name, r.log.String())
				}
			}
		}
	}

	general := func(command string) string {
		return "the docker compose pull command of project shop failed with exit status 18" + command
	}
	onHost := general("; to see why, run this on the host: " + command + "pull")
	for name, stderr := range map[string]string{
		"a permission of the host": "Error response from daemon: error while creating mount source path '/srv/hunter2': mkdir /srv/hunter2: permission denied\n",
		"a proxy":                  ` web Error Get "https://registry-1.docker.io/v2/": Forbidden` + "\n" + `Error response from daemon: Get "https://registry-1.docker.io/v2/": Forbidden` + "\n",
		"an invalid file":          "yaml: line 3: mapping values are not allowed in this context: hunter2\n",
		"nothing":                  "",
	} {
		for want, p := range map[string]Project{onHost: shop, general("; to see why, run docker compose pull in a clone of the repository at commit 0123abc"): stack} {
			r, deps := newSignInRig(t)
			registryauthtest.SignIn(t, r.env, shopRegistry, "right")
			r.run.answer = func(context.Context, core.Cmd, string) *core.CmdResult {
				return &core.CmdResult{ExitCode: 18, Stderr: []byte(stderr)}
			}
			err := PullUp(t.Context(), deps(), p, time.Second)
			if e := errcode.From(err); e.Code != errcode.DockerComposeUnavailable || e.Detail != want {
				t.Errorf("%s: %s %q\nwant %q", name, e.Code, e.Detail, want)
			}
			if got := r.verbs(); got != "pull" || r.registries.Asked() != 0 {
				t.Errorf("%s: commands %q and %d questions, want the one run and none", name, got, r.registries.Asked())
			}
		}
	}

	// Of an image that the registry does not have, the service is named and never
	// the image, whose name may hold a secret.
	for stderr, of := range map[string]string{
		` Image nginx:1.27 Error failed to resolve reference "docker.io/library/nginx:1.27": docker.io/library/nginx:1.27: not found` + "\n Image " + shopDB + " Interrupted \n": "the image of service web",
		` Image ` + shopDB + ` Error manifest for ` + shopDB + ` not found: manifest unknown: manifest unknown` + "\n":                                                           "the image of service db",
		"Error response from daemon: manifest unknown\n": "an image of the project",
	} {
		r, deps := newSignInRig(t)
		r.run.answer = func(_ context.Context, _ core.Cmd, verb string) *core.CmdResult {
			if verb == "config" {
				return &core.CmdResult{Stdout: []byte(shopImages)}
			}
			return &core.CmdResult{ExitCode: 18, Stderr: []byte(secret + stderr)}
		}
		want := "the docker compose pull command of project shop failed: the registry does not have " + of + "; check its name and its tag, the part after the colon"
		if e := errcode.From(PullUp(t.Context(), deps(), stack, time.Second)); e.Code != errcode.DockerComposeUnavailable || e.Detail != want {
			t.Errorf("%q: %s %q\nwant %q", stderr, e.Code, e.Detail, want)
		}
	}

	// Without the images there is nothing to say about a registry.
	for name, config := range map[string]*core.CmdResult{
		"config fails": {ExitCode: 1, Stdout: []byte(shopImages)}, "config prints something else": {Stdout: []byte("hunter2")},
		"no service has an image": {Stdout: []byte(`{"name":"shop","services":{"web":{"build":{"context":"/srv/shop"}}}}`)},
	} {
		r, deps := newSignInRig(t)
		r.run.answer = func(_ context.Context, _ core.Cmd, verb string) *core.CmdResult {
			if verb == "config" {
				return config
			}
			return &core.CmdResult{ExitCode: 18, Stderr: registryauthtest.Denied(shopDB)}
		}
		if err := PullUp(t.Context(), deps(), shop, time.Second); errcode.From(err).Detail != onHost {
			t.Errorf("%s: %v, want %q", name, err, onHost)
		}
	}
	// A down asks no registry, whatever it prints.
	r, deps := newSignInRig(t)
	r.run.answer = func(context.Context, core.Cmd, string) *core.CmdResult {
		return &core.CmdResult{ExitCode: 18, Stderr: registryauthtest.Denied(shopDB)}
	}
	if err := Down(t.Context(), deps(), shop); errcode.From(err).Code != errcode.DockerComposeUnavailable || r.verbs() != "down" {
		t.Errorf("Down = %v after %q, want %s after the one run", err, r.verbs(), errcode.DockerComposeUnavailable)
	}
}

// A pull that a registry refused has touched no container, but may have moved
// some of the tags. Those go back without a run of Compose, which asks the
// registry once more for a service that is always pulled and may not be allowed
// at all. An up may have touched any container.
func TestRegistryRetag(t *testing.T) {
	ctx := t.Context()
	const older, newer = "sha256:web1", "sha256:web2"
	rec := Record{Services: map[string]Image{"db": {ID: "sha256:db1", Ref: shopDB}, "web": {ID: older, Ref: "nginx:1.27"}, "worker": {ID: newer, Ref: "nginx:1.27"}}}
	api, run, d := shopRig()
	api.images[newer], api.created = true, map[string]string{older: "2026-01-02T00:00:00Z", newer: "2026-02-01T00:00:00Z"}
	run.answer = func(_ context.Context, _ core.Cmd, verb string) *core.CmdResult {
		if verb == "config" {
			return &core.CmdResult{Stdout: []byte(shopImages)}
		}
		api.tags["nginx:1.27"], api.tags[shopDB] = "sha256:pulled", "sha256:pulled"
		return &core.CmdResult{ExitCode: 18, Stderr: registryauthtest.Denied(shopDB)}
	}
	err := PullUp(ctx, d, shop, time.Second)
	if err == nil || !OnlyPulled(err) {
		t.Fatalf("PullUp = %v, of its pull: %t", err, OnlyPulled(err))
	}
	d.Lstat = func(string) (fs.FileInfo, error) { return nil, fs.ErrPermission }
	ran := len(run.vectors())
	if err := Retag(ctx, d, shop, rec); err != nil {
		t.Fatal(err)
	}
	if got := run.vectors()[ran:]; len(got) != 0 {
		t.Errorf("Retag ran %q", got)
	}
	if web, db := api.tags["nginx:1.27"], api.tags[shopDB]; web != newer || db != "sha256:db1" {
		t.Errorf("the tags name %s and %s, want the newer image of the two that ran, and sha256:db1", web, db)
	}
	delete(api.images, "sha256:db1")
	if err := Retag(ctx, d, shop, rec); errcode.From(err).Code != errcode.DockerImageGone {
		t.Errorf("Retag without an image = %v, want %s", err, errcode.DockerImageGone)
	}

	for verb, only := range map[string]bool{"pull": true, "up": false} {
		_, run, d := shopRig()
		run.exit[verb] = 1
		if err := PullUp(ctx, d, shop, time.Second); err == nil || OnlyPulled(err) != only {
			t.Errorf("after a failed %s: %v, of the pull alone: %t", verb, err, OnlyPulled(err))
		}
	}
	if OnlyPulled(nil) {
		t.Error("no failure is one of the pull")
	}
}
