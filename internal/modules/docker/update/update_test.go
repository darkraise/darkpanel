package update

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine/enginetest"
	"github.com/darkraise/darkpanel/internal/platform"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

var errNoSuch = &dockerapi.APIError{StatusCode: 404, Message: "no such object"}

// fakeAPI is the daemon the routine sees: containers, image IDs and tags in
// memory, and every call in order in log, which the fake runner shares.
type fakeAPI struct {
	mu         sync.Mutex
	containers map[string]dockerapi.ContainerJSON
	images     map[string]bool
	created    map[string]string // when an image was built, by ID
	tags       map[string]string // image ID by "<repo>:<tag>"
	log        []string
	listErr    error
	inspectErr map[string]error
	imageErr   error
	tagErr     map[string]error
	// inspected runs before each container inspection is answered, so a
	// test can change a container between polls.
	inspected func(n int)
	inspects  int
}

func newFakeAPI() *fakeAPI {
	return &fakeAPI{containers: map[string]dockerapi.ContainerJSON{}, images: map[string]bool{}, created: map[string]string{}, tags: map[string]string{},
		inspectErr: map[string]error{}, tagErr: map[string]error{}}
}

func (a *fakeAPI) add(project, service, id, image, ref string, state dockerapi.ContainerState, policy string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.containers[id] = dockerapi.ContainerJSON{
		ID: id, Name: "/" + project + "-" + service + "-1", Image: image, State: state,
		Config:     dockerapi.ContainerConfig{Image: ref, Labels: map[string]string{projectLabel: project, serviceLabel: service}},
		HostConfig: dockerapi.HostConfig{RestartPolicy: dockerapi.RestartPolicy{Name: policy}},
	}
	a.images[image] = true
}

func (a *fakeAPI) ListContainers(_ context.Context, opts dockerapi.ListContainersOptions) ([]dockerapi.ContainerSummary, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.listErr != nil {
		return nil, a.listErr
	}
	if !opts.All {
		return nil, errors.New("fakeAPI: the list leaves out stopped containers")
	}
	if len(opts.Filters["label"]) != 1 || !strings.HasPrefix(opts.Filters["label"][0], projectLabel+"=") {
		return nil, errors.New("fakeAPI: the list is not filtered by one project label")
	}
	// The daemon's filter is not applied: the routine must check the label
	// itself.
	var out []dockerapi.ContainerSummary
	for id := range a.containers {
		out = append(out, dockerapi.ContainerSummary{ID: id})
	}
	slices.SortFunc(out, func(x, y dockerapi.ContainerSummary) int { return strings.Compare(y.ID, x.ID) })
	return out, nil
}

func (a *fakeAPI) InspectContainer(_ context.Context, id string) (dockerapi.ContainerJSON, error) {
	a.mu.Lock()
	a.inspects++
	n, hook := a.inspects, a.inspected
	a.mu.Unlock()
	if hook != nil {
		hook(n)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.inspectErr[id]; err != nil {
		return dockerapi.ContainerJSON{}, err
	}
	if c, ok := a.containers[id]; ok {
		return c, nil
	}
	for _, c := range a.containers {
		if c.Name == "/"+id {
			return c, nil
		}
	}
	return dockerapi.ContainerJSON{}, errNoSuch
}

func (a *fakeAPI) InspectImage(_ context.Context, ref string) (dockerapi.ImageInspect, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.imageErr != nil {
		return dockerapi.ImageInspect{}, a.imageErr
	}
	if !a.images[ref] {
		return dockerapi.ImageInspect{}, errNoSuch
	}
	return dockerapi.ImageInspect{ID: ref, Created: a.created[ref]}, nil
}

// InspectImageIdentity knows the image of each reference in tags, and that of
// built as one that Docker built.
func (a *fakeAPI) InspectImageIdentity(_ context.Context, ref string) (dockerapi.ImageInspect, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.imageErr != nil {
		return dockerapi.ImageInspect{}, a.imageErr
	}
	id, ok := a.tags[ref]
	if !ok {
		return dockerapi.ImageInspect{}, errNoSuch
	}
	img := dockerapi.ImageInspect{ID: id, RepoDigests: []string{ref + "@" + id}}
	if id == "sha256:built" {
		img.Identity = &dockerapi.ImageIdentity{Build: []dockerapi.ImageBuild{{}}}
	}
	return img, nil
}

func (a *fakeAPI) TagImage(_ context.Context, id, repo, tag string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.tagErr[repo+":"+tag]; err != nil {
		return err
	}
	a.log = append(a.log, "tag "+id+" "+repo+" "+tag)
	a.tags[strings.TrimPrefix(repo, "docker.io/library/")+":"+tag] = id
	return nil
}

func (a *fakeAPI) RemoveContainer(_ context.Context, id string, opts dockerapi.RemoveContainerOptions) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if opts != (dockerapi.RemoveContainerOptions{}) {
		return errors.New("fakeAPI: a container is removed with its volumes, or while it runs")
	}
	a.log = append(a.log, "remove "+id)
	delete(a.containers, id)
	return nil
}

func (a *fakeAPI) setState(id string, state dockerapi.ContainerState) {
	a.mu.Lock()
	defer a.mu.Unlock()
	c := a.containers[id]
	c.State = state
	a.containers[id] = c
}

func (a *fakeAPI) logged() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.log)
}

// fakeRunner records each Compose command in the daemon's log by its verb
// and plays it through on. answer, when set, answers those that it gives a
// result for.
type fakeRunner struct {
	api    *fakeAPI
	mu     sync.Mutex
	cmds   []core.Cmd
	exit   map[string]int
	err    map[string]error
	on     func(verb string)
	answer func(ctx context.Context, cmd core.Cmd, verb string) *core.CmdResult
}

func (f *fakeRunner) Run(ctx context.Context, cmd core.Cmd) (core.CmdResult, error) {
	verb := ""
	for _, v := range []string{"pull", "up", "down", "config"} {
		if slices.Contains(cmd.Args, v) {
			verb = v
		}
	}
	f.mu.Lock()
	f.cmds = append(f.cmds, cmd)
	f.mu.Unlock()
	f.api.mu.Lock()
	f.api.log = append(f.api.log, verb)
	f.api.mu.Unlock()
	if err := f.err[verb]; err != nil {
		return core.CmdResult{}, err
	}
	if f.answer != nil {
		if res := f.answer(ctx, cmd, verb); res != nil {
			return *res, nil
		}
	}
	if code := f.exit[verb]; code != 0 {
		return core.CmdResult{ExitCode: code, Stderr: []byte("POSTGRES_PASSWORD=hunter2 is not valid")}, nil
	}
	if f.on != nil {
		f.on(verb)
	}
	return core.CmdResult{}, nil
}

func (f *fakeRunner) Stream(context.Context, string, []string, func([]byte) error) error {
	return errors.New("fakeRunner: Stream")
}

func (f *fakeRunner) Pipe(context.Context, core.Cmd, io.Reader, io.Writer) error {
	return errors.New("fakeRunner: Pipe")
}

func (f *fakeRunner) vectors() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.cmds))
	for i, c := range f.cmds {
		out[i] = c.Path + " " + strings.Join(c.Args, " ")
	}
	return out
}

var (
	healthy = dockerapi.ContainerState{Status: "running", Running: true, Health: &dockerapi.ContainerHealth{Status: "healthy"}}
	running = dockerapi.ContainerState{Status: "running", Running: true}
	shop    = Project{Name: "shop", Dir: "/srv/shop", Files: []string{"/srv/shop/compose.yaml", "/srv/shop/extra.yaml"},
		EnvFiles: []string{"/srv/shop/.env"}, Profiles: []string{"web"}}
)

const shopPrefix = "/usr/bin/docker compose --project-directory /srv/shop -p shop -f /srv/shop/compose.yaml -f /srv/shop/extra.yaml " +
	"--env-file /srv/shop/.env --profile web "

// shopRig is project shop with services web and db running, and a runner
// whose up recreates both from newer images.
func shopRig() (*fakeAPI, *fakeRunner, Deps) {
	api := newFakeAPI()
	api.add("shop", "web", "c-web", "sha256:web1", "nginx:1.27", running, "unless-stopped")
	api.add("shop", "db", "c-db", "sha256:db1", "registry.example:5000/team/postgres:17", healthy, "unless-stopped")
	api.add("other", "web", "c-other", "sha256:other", "nginx:1.27", running, "no")
	run := &fakeRunner{api: api, exit: map[string]int{}, err: map[string]error{}}
	run.on = func(verb string) {
		if verb != "up" {
			return
		}
		api.mu.Lock()
		delete(api.containers, "c-web")
		delete(api.containers, "c-db")
		api.mu.Unlock()
		api.add("shop", "web", "c-web2", "sha256:web2", "nginx:1.27", running, "unless-stopped")
		api.add("shop", "db", "c-db2", "sha256:db2", "registry.example:5000/team/postgres:17", healthy, "unless-stopped")
	}
	return api, run, Deps{Exec: run, Docker: api, Registries: noSignIns{}, Poll: time.Millisecond, Lstat: enginetest.Lstat, ReadFile: enginetest.ReadFile}
}

// noSignIns is a host whose registries refuse nothing.
type noSignIns struct{}

func (noSignIns) Sync(context.Context) error { return nil }

func (noSignIns) Explain(context.Context, string, map[string]string, []byte) (bool, error) {
	return false, errors.New("noSignIns: a registry refused an image")
}

var shopRecord = Record{Services: map[string]Image{
	"web": {ID: "sha256:web1", Ref: "nginx:1.27"},
	"db":  {ID: "sha256:db1", Ref: "registry.example:5000/team/postgres:17"},
}}

func sameRecord(a, b Record) bool {
	if len(a.Services) != len(b.Services) {
		return false
	}
	for k, v := range a.Services {
		if b.Services[k] != v {
			return false
		}
	}
	return true
}

func TestRunRecordsAndPulls(t *testing.T) {
	ctx := context.Background()
	api, run, d := shopRig()
	// The wait must look at the containers up left: the new database is
	// still starting until its third inspection.
	on := run.on
	run.on = func(verb string) {
		on(verb)
		if verb == "up" {
			api.setState("c-db2", dockerapi.ContainerState{Status: "running", Running: true, Health: &dockerapi.ContainerHealth{Status: "starting"}})
		}
	}
	polls := 0
	api.inspected = func(int) {
		if !slices.Contains(api.logged(), "up") {
			return
		}
		api.mu.Lock()
		polls++
		turn := polls == 3
		if turn {
			api.log = append(api.log, "healthy")
		}
		api.mu.Unlock()
		if turn {
			api.setState("c-db2", healthy)
		}
	}
	rec, err := Run(ctx, d, shop, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !sameRecord(rec, shopRecord) {
		t.Errorf("record = %+v, want the images the containers ran before the pull: %+v", rec, shopRecord)
	}
	if got, want := run.vectors(), []string{shopPrefix + "pull", shopPrefix + "up -d --no-build"}; !slices.Equal(got, want) {
		t.Errorf("commands = %q, want %q", got, want)
	}
	if got := api.logged(); !slices.Equal(got, []string{"pull", "up", "healthy"}) {
		t.Errorf("order = %q, want the pull, the up, then a wait until the new database is healthy", got)
	}

	t.Run("remove orphans", func(t *testing.T) {
		_, run, d := shopRig()
		p := shop
		p.RemoveOrphans = true
		if _, err := Run(ctx, d, p, time.Second); err != nil {
			t.Fatal(err)
		}
		if got, want := run.vectors(), []string{shopPrefix + "pull", shopPrefix + "up -d --no-build --remove-orphans"}; !slices.Equal(got, want) {
			t.Errorf("commands = %q, want %q", got, want)
		}
	})

	// What else the project has is another service's, here one that is stopped.
	t.Run("the services it names, each with the containers it has", func(t *testing.T) {
		api, run, d := shopRig()
		api.add("shop", "worker", "c-worker", "sha256:w1", "worker:1", dockerapi.ContainerState{Status: "exited", ExitCode: 143}, "always")
		number := func(id, service, n string) {
			api.add("shop", service, id, "sha256:web1", "nginx:1.27", running, "always")
			api.containers[id].Config.Labels[NumberLabel] = n
		}
		number("c-web-2", "web", "2")
		number("c-web-3", "web", "3")
		number("c-web-3-new", "web", "3") // an up that was cut off leaves both
		p := shop
		p.Services = []string{"db", "web"}
		rec, err := Run(ctx, d, p, time.Second)
		if err != nil || len(rec.Services) != 2 {
			t.Fatalf("Run = %+v, %v; want the record of two services", rec, err)
		}
		if got, want := run.vectors(), []string{shopPrefix + "pull -- db web",
			shopPrefix + "up -d --no-build --no-deps --scale=db=1 --scale=web=3 -- db web"}; !slices.Equal(got, want) {
			t.Errorf("commands = %q, want %q", got, want)
		}
		if err := WaitHealthy(ctx, api, "shop", 0, "db", "web"); err != nil {
			t.Error(err)
		}
		if err := WaitHealthy(ctx, api, "shop", 0); err == nil {
			t.Error("a look at the whole project passes with a stopped service")
		}
	})

	t.Run("a failed pull keeps the record and runs no up", func(t *testing.T) {
		_, run, d := shopRig()
		run.exit["pull"] = 18
		rec, err := Run(ctx, d, shop, time.Second)
		if e := errcode.From(err); err == nil || e.Code != errcode.DockerComposeUnavailable || !strings.Contains(e.Detail, "exit status 18") ||
			!strings.Contains(e.Detail, "pull") || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("err = %v, want %s naming the pull and its exit status without what Compose printed", err, errcode.DockerComposeUnavailable)
		}
		if !sameRecord(rec, shopRecord) {
			t.Errorf("record after a failed pull = %+v, want %+v for the rollback", rec, shopRecord)
		}
		if got := run.vectors(); len(got) != 1 {
			t.Errorf("commands = %q, want the pull alone", got)
		}
	})

	t.Run("a failed up keeps the record", func(t *testing.T) {
		_, run, d := shopRig()
		run.exit["up"] = 1
		rec, err := Run(ctx, d, shop, time.Second)
		if errcode.From(err).Code != errcode.DockerComposeUnavailable || !sameRecord(rec, shopRecord) {
			t.Errorf("Run = %+v, %v, want the record and %s", rec, err, errcode.DockerComposeUnavailable)
		}
	})

	t.Run("a command that cannot run", func(t *testing.T) {
		_, run, d := shopRig()
		run.err["pull"] = errors.New("exec refused")
		if _, err := Run(ctx, d, shop, time.Second); err == nil || !strings.Contains(err.Error(), "exec refused") {
			t.Errorf("err = %v, want the runner's error", err)
		}
	})

	t.Run("an unhealthy result is an error and keeps the record", func(t *testing.T) {
		api, run, d := shopRig()
		on := run.on
		run.on = func(verb string) {
			on(verb)
			if verb == "up" {
				api.setState("c-db2", dockerapi.ContainerState{Status: "running", Running: true, Health: &dockerapi.ContainerHealth{Status: "unhealthy"}})
			}
		}
		rec, err := Run(ctx, d, shop, 20*time.Millisecond)
		if e := errcode.From(err); e.Code != errcode.Unavailable || !strings.Contains(e.Detail, "db") {
			t.Errorf("err = %v, want %s naming service db", err, errcode.Unavailable)
		}
		if !sameRecord(rec, shopRecord) {
			t.Errorf("record = %+v, want %+v", rec, shopRecord)
		}
	})

	t.Run("a capture that fails runs nothing", func(t *testing.T) {
		api, run, d := shopRig()
		api.listErr = &dockerapi.APIError{StatusCode: 500, Message: "daemon is down"}
		if _, err := Run(ctx, d, shop, time.Second); err == nil {
			t.Error("Run succeeded although the containers could not be listed")
		}
		if got := run.vectors(); len(got) != 0 {
			t.Errorf("commands = %q, want none", got)
		}
	})
}

// An update pulls what a registry can have, whatever the pull policies say, and
// an image that none has does not keep the others from theirs.
func TestUpdatePullsWhatARegistryHas(t *testing.T) {
	ctx := context.Background()
	const resolved = `{"name": "shop", "services": {
		"always": {"image": "nginx:1.27", "pull_policy": "always"},
		"both": {"image": "ghcr.io/acme/app:1", "build": {"context": "/srv/shop"}},
		"built": {"image": "app:dev", "build": {"context": "/srv/shop"}, "pull_policy": "missing"},
		"loaded": {"image": "app:dev"},
		"missing": {"image": "nginx:1.27", "pull_policy": "if_not_present"},
		"never": {"image": "nginx:1.27", "pull_policy": "never"},
		"new": {"image": "redis:7"},
		"unnamed": {"build": {"context": "/srv/shop"}},
		"web": {"image": "nginx:1.27"}}}`
	api, run, d := shopRig()
	api.tags = map[string]string{"nginx:1.27": "sha256:web1", "ghcr.io/acme/app:1": "sha256:app1", "app:dev": "sha256:built"}
	images, err := ImagesOf(ctx, api, []byte(resolved))
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"always", "missing", "new", "web"}; !slices.Equal(images.Pull, want) || !slices.Equal(images.Try, []string{"both"}) {
		t.Errorf("an update pulls %q and tries %q, want %q and both", images.Pull, images.Try, want)
	}
	for service, want := range map[string]string{
		"web":     "is pulled, and its container recreated when the image changed",
		"both":    "is pulled if a registry has it, since the project can build it too, and",
		"built":   "is not pulled, because it came from no registry;",
		"loaded":  "is not pulled, because it came from no registry;",
		"never":   "is not pulled, because the service's pull policy is never;",
		"unnamed": "is not pulled, because the project builds it;",
	} {
		if got := images.Says(service); !strings.HasPrefix(got, want) {
			t.Errorf("of %s the plan says that it %q, want %q", service, got, want)
		}
	}
	p := shop
	p.RemoveOrphans = true
	if err := Update(ctx, d, p, images, time.Second); err != nil {
		t.Fatal(err)
	}
	if got, want := run.vectors(), []string{shopPrefix + "pull --policy always -- always missing new web",
		shopPrefix + "pull --policy always --ignore-pull-failures -- both", shopPrefix + "up -d --no-build --remove-orphans"}; !slices.Equal(got, want) {
		t.Errorf("commands = %q, want %q", got, want)
	}

	if some, err := ImagesOf(ctx, api, []byte(resolved), "never", "web"); err != nil || !slices.Equal(some.Pull, []string{"web"}) || len(some.Try) != 0 || len(some.Keep) != 1 {
		t.Errorf("the images of two services are %+v, %v", some, err)
	}
	for want, err := range map[errcode.Code]error{errcode.DockerFailed: &dockerapi.APIError{StatusCode: 500, Message: "placeholder"}, errcode.Unavailable: dockerapi.ErrUnavailable} {
		api.imageErr = err
		if _, err := ImagesOf(ctx, api, []byte(resolved)); errcode.From(err).Code != want {
			t.Errorf("when Docker does not tell: %v, want %s", err, want)
		}
	}
}

// Compose makes a container under a name of its own before it takes the place
// of another one, and an up that is cut off leaves both. The next one then keeps
// either, or wants to make one of that name again and fails. The one that was
// only made goes first, and the volumes that it took over stay with the other.
func TestUpsClearWhatACutLeft(t *testing.T) {
	ctx := context.Background()
	rig := func() (*fakeAPI, *fakeRunner, Deps) {
		api, run, d := shopRig()
		put := func(service, id, number, status, made string) {
			api.add("shop", service, id, "sha256:web1", "nginx:1.27", dockerapi.ContainerState{Status: status, Running: status == "running"}, "always")
			c := api.containers[id]
			c.Created, c.Config.Labels[NumberLabel] = "2026-12-01T10:00:0"+made+"Z", number
			api.containers[id] = c
		}
		put("web", "c-web", "1", "exited", "1")
		put("web", "c-web-new", "1", "created", "2")
		put("web", "c-web-newer", "1", "created", "3")
		put("web", "c-web-2", "2", "running", "1")
		put("web", "c-web-3", "3", "created", "2") // what it replaced is gone
		put("db", "c-db", "1", "running", "1")
		put("db", "c-db-new", "1", "created", "2")
		put("db", "c-db-run", "1", "running", "3")
		return api, run, d
	}
	removed := func(api *fakeAPI) []string {
		var ids []string
		for _, l := range api.logged() {
			if id, ok := strings.CutPrefix(l, "remove "); ok {
				ids = append(ids, id)
			}
			if l == "up" {
				break
			}
		}
		slices.Sort(ids)
		return ids
	}
	some := shop
	some.Services = []string{"web"}
	for _, tc := range []struct {
		name string
		p    Project
		want []string
	}{{"all", shop, []string{"c-db-new", "c-web-new", "c-web-newer"}}, {"some", some, []string{"c-web-new", "c-web-newer"}}} {
		api, _, d := rig()
		_ = PullUp(ctx, d, tc.p, time.Millisecond)
		if got := removed(api); !slices.Equal(got, tc.want) {
			t.Errorf("before the up of %s services the update removed %q, want %q", tc.name, got, tc.want)
		}
		api, _, d = rig()
		_ = Rollback(ctx, d, tc.p, Record{Services: map[string]Image{"web": {ID: "sha256:web1", Ref: "nginx:1.27"}}})
		if got := removed(api); !slices.Equal(got, tc.want) {
			t.Errorf("before the up of %s services the rollback removed %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestCapture(t *testing.T) {
	ctx := context.Background()
	exited := dockerapi.ContainerState{Status: "exited"}

	t.Run("a stopped service is recorded", func(t *testing.T) {
		api, _, d := shopRig()
		api.setState("c-web", exited)
		rec, err := Capture(ctx, d, shop)
		if err != nil || !sameRecord(rec, shopRecord) {
			t.Errorf("Capture = %+v, %v, want %+v", rec, err, shopRecord)
		}
	})

	t.Run("the running container of a service wins", func(t *testing.T) {
		api, _, d := shopRig()
		api.add("shop", "web", "c-web-old", "sha256:web0", "nginx:1.27", exited, "unless-stopped")
		api.add("shop", "web", "c-web-zz", "sha256:web0", "nginx:1.27", exited, "unless-stopped")
		rec, err := Capture(ctx, d, shop)
		if err != nil || !sameRecord(rec, shopRecord) {
			t.Errorf("Capture = %+v, %v, want %+v", rec, err, shopRecord)
		}
	})

	// The old container is stopped, and the new one not started.
	t.Run("an up that was cut off between two containers", func(t *testing.T) {
		for _, name := range []string{"/0123456789ab_shop-web-1", "/zz_shop-web-1"} {
			api, _, d := shopRig()
			api.setState("c-web", exited)
			api.add("shop", "web", "c-web-new", "sha256:web2", "nginx:1.27", dockerapi.ContainerState{Status: "created"}, "unless-stopped")
			for id, made := range map[string]string{"c-web": "2026-12-01T10:00:00.12Z", "c-web-new": "2026-12-01T10:00:00.123Z"} {
				c := api.containers[id]
				if c.Created = made; id == "c-web-new" {
					c.Name = name
				}
				api.containers[id] = c
			}
			if rec, err := Capture(ctx, d, shop); err != nil || rec.Services["web"].ID != "sha256:web2" {
				t.Errorf("with %s: Capture = %+v, %v; want the image of the container made last", name, rec, err)
			}
			api.setState("c-web", running)
			if rec, err := Capture(ctx, d, shop); err != nil || !sameRecord(rec, shopRecord) {
				t.Errorf("with %s, before the old one is stopped: Capture = %+v, %v; want %+v", name, rec, err, shopRecord)
			}
		}
	})

	t.Run("one-off and unlabelled containers are left out", func(t *testing.T) {
		api, _, d := shopRig()
		api.add("shop", "web", "c-run", "sha256:run", "nginx:1.27", running, "no")
		api.mu.Lock()
		c := api.containers["c-run"]
		c.Config.Labels[oneOffLabel] = "True"
		api.containers["c-run"] = c
		api.mu.Unlock()
		api.add("shop", "", "c-bare", "sha256:bare", "busybox", running, "no")
		rec, err := Capture(ctx, d, shop)
		if err != nil || !sameRecord(rec, shopRecord) {
			t.Errorf("Capture = %+v, %v, want %+v", rec, err, shopRecord)
		}
	})

	t.Run("a container removed since the list is skipped", func(t *testing.T) {
		api, _, d := shopRig()
		api.inspectErr["c-web"] = errNoSuch
		rec, err := Capture(ctx, d, shop)
		if err != nil || len(rec.Services) != 1 || rec.Services["db"] != shopRecord.Services["db"] {
			t.Errorf("Capture = %+v, %v, want db alone", rec, err)
		}
	})

	t.Run("a failed inspection is an error", func(t *testing.T) {
		api, _, d := shopRig()
		api.inspectErr["c-web"] = &dockerapi.APIError{StatusCode: 500, Message: "daemon is down"}
		if _, err := Capture(ctx, d, shop); err == nil {
			t.Error("Capture succeeded although a container could not be inspected")
		}
	})

	t.Run("a project without containers has an empty record", func(t *testing.T) {
		_, _, d := shopRig()
		rec, err := Capture(ctx, d, Project{Name: "empty", Dir: "/srv/empty", Files: []string{"/srv/empty/compose.yaml"}})
		if err != nil || len(rec.Services) != 0 {
			t.Errorf("Capture = %+v, %v, want an empty record", rec, err)
		}
	})
}

func TestWaitHealthy(t *testing.T) {
	health := func(s string) dockerapi.ContainerState {
		return dockerapi.ContainerState{Status: "running", Running: true, Health: &dockerapi.ContainerHealth{Status: s}}
	}
	exit := func(code int) dockerapi.ContainerState {
		return dockerapi.ContainerState{Status: "exited", ExitCode: code}
	}
	type ctr struct {
		service string
		state   dockerapi.ContainerState
		policy  string
	}
	for _, tc := range []struct {
		name string
		cs   []ctr
		// then is the state of the first container from the third poll on.
		then    *dockerapi.ContainerState
		wantErr []string
		// fast means the error must come before the wait ends.
		fast bool
	}{
		{name: "all running and healthy", cs: []ctr{{"web", running, "always"}, {"db", healthy, "unless-stopped"}}},
		{name: "starting, then healthy", cs: []ctr{{"db", health("starting"), "always"}}, then: &healthy},
		{name: "one unhealthy past the wait", cs: []ctr{{"web", running, "always"}, {"db", health("unhealthy"), "always"}},
			wantErr: []string{"service db", "unhealthy", "docker logs shop-db-1"}},
		{name: "still starting past the wait", cs: []ctr{{"db", health("starting"), "always"}}, wantErr: []string{"service db", "starting"}},
		{name: "exited 0 under no", cs: []ctr{{"web", running, "always"}, {"migrate", exit(0), "no"}}},
		{name: "exited 0 under on-failure", cs: []ctr{{"migrate", exit(0), "on-failure"}}},
		{name: "exited 0 under the default policy", cs: []ctr{{"migrate", exit(0), ""}}},
		{name: "exited 1", cs: []ctr{{"web", running, "always"}, {"migrate", exit(1), "no"}},
			wantErr: []string{"service migrate", "exit status 1"}, fast: true},
		{name: "exited 1 under on-failure", cs: []ctr{{"migrate", exit(1), "on-failure"}},
			wantErr: []string{"service migrate", "exit status 1"}, fast: true},
		{name: "exited 0 under always", cs: []ctr{{"web", exit(0), "always"}}, wantErr: []string{"service web", "stopped"}, fast: true},
		{name: "keeps restarting", cs: []ctr{{"web", dockerapi.ContainerState{Status: "restarting", Restarting: true, ExitCode: 1}, "always"}},
			wantErr: []string{"service web", "restarting"}},
		{name: "created and never started", cs: []ctr{{"web", dockerapi.ContainerState{Status: "created"}, "always"}},
			wantErr: []string{"service web", "not started"}},
		{name: "no containers", wantErr: []string{"project shop", "no container"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := newFakeAPI()
			api.add("other", "web", "c-other", "sha256:o", "nginx", exit(1), "no")
			for i, c := range tc.cs {
				api.add("shop", c.service, "c"+string(rune('0'+i)), "sha256:i", "img", c.state, c.policy)
			}
			if tc.then != nil {
				api.inspected = func(n int) {
					if n >= 3 {
						api.setState("c0", *tc.then)
					}
				}
			}
			wait := 30 * time.Millisecond
			if tc.fast || tc.then != nil {
				wait = 30 * time.Second
			}
			start := time.Now()
			err := waitHealthy(context.Background(), api, "shop", wait, time.Millisecond)
			if took := time.Since(start); took > 10*time.Second {
				t.Errorf("the wait took %s", took)
			}
			if len(tc.wantErr) == 0 {
				if err != nil {
					t.Errorf("err = %v, want none", err)
				}
				return
			}
			e := errcode.From(err)
			if err == nil || e.Code != errcode.Unavailable {
				t.Fatalf("err = %v, want %s", err, errcode.Unavailable)
			}
			for _, part := range tc.wantErr {
				if !strings.Contains(e.Detail, part) {
					t.Errorf("error %q does not hold %q", e.Detail, part)
				}
			}
		})
	}

	// started is a container without a healthcheck, up since ago.
	started := func(ago time.Duration) dockerapi.ContainerState {
		return dockerapi.ContainerState{Status: "running", Running: true, StartedAt: time.Now().Add(-ago).UTC().Format(time.RFC3339Nano)}
	}
	t.Run("a container seen running before it crashes is no pass", func(t *testing.T) {
		api := newFakeAPI()
		api.add("shop", "web", "c0", "sha256:i", "img", started(0), "no")
		api.inspected = func(n int) {
			if n == 3 {
				api.setState("c0", exit(1))
			}
		}
		err := waitHealthy(context.Background(), api, "shop", 30*time.Second, time.Millisecond)
		if e := errcode.From(err); err == nil || !strings.Contains(e.Detail, "exit status 1") {
			t.Errorf("err = %v, want the container's exit status", err)
		}
	})
	t.Run("a container that starts again and again is never ready", func(t *testing.T) {
		api := newFakeAPI()
		api.add("shop", "web", "c0", "sha256:i", "img", started(0), "always")
		api.inspected = func(int) { api.setState("c0", started(0)) }
		err := waitHealthy(context.Background(), api, "shop", 30*time.Millisecond, time.Millisecond)
		if e := errcode.From(err); err == nil || !strings.Contains(e.Detail, "service web") || !strings.Contains(e.Detail, "less than 10 seconds") {
			t.Errorf("err = %v, want that service web has not run long enough", err)
		}
	})
	t.Run("a container that has run long enough is ready", func(t *testing.T) {
		for name, ago := range map[string]time.Duration{"for long": time.Hour, "in a moment": settle - 50*time.Millisecond, "a clock set back": -time.Hour} {
			api := newFakeAPI()
			api.add("shop", "web", "c0", "sha256:i", "img", started(ago), "always")
			begin := time.Now()
			if err := waitHealthy(context.Background(), api, "shop", 30*time.Second, time.Millisecond); err != nil || time.Since(begin) > 5*time.Second {
				t.Errorf("%s: %v after %s, want ready at once", name, err, time.Since(begin))
			}
		}
	})
	t.Run("a healthcheck that passes needs no more time", func(t *testing.T) {
		api := newFakeAPI()
		st := started(0)
		st.Health = &dockerapi.ContainerHealth{Status: "healthy"}
		api.add("shop", "db", "c0", "sha256:i", "img", st, "always")
		if err := waitHealthy(context.Background(), api, "shop", 30*time.Millisecond, time.Millisecond); err != nil {
			t.Error(err)
		}
	})
	t.Run("a look without a wait takes a container that just started", func(t *testing.T) {
		api := newFakeAPI()
		api.add("shop", "web", "c0", "sha256:i", "img", started(0), "always")
		if err := WaitHealthy(context.Background(), api, "shop", 0); err != nil {
			t.Error(err)
		}
	})

	t.Run("a failed inspection is an error, not a pass", func(t *testing.T) {
		api := newFakeAPI()
		api.add("shop", "web", "c0", "sha256:i", "img", running, "always")
		api.inspectErr["c0"] = &dockerapi.APIError{StatusCode: 500, Message: "daemon is down"}
		if err := waitHealthy(context.Background(), api, "shop", time.Second, time.Millisecond); err == nil {
			t.Error("the wait passed although the container could not be inspected")
		}
		api.listErr = &dockerapi.APIError{StatusCode: 500, Message: "daemon is down"}
		if err := waitHealthy(context.Background(), api, "shop", time.Second, time.Millisecond); err == nil {
			t.Error("the wait passed although the containers could not be listed")
		}
	})

	t.Run("a cancelled context ends the wait", func(t *testing.T) {
		api := newFakeAPI()
		api.add("shop", "db", "c0", "sha256:i", "img", health("starting"), "always")
		ctx, cancel := context.WithCancel(context.Background())
		api.inspected = func(n int) {
			if n == 2 {
				cancel()
			}
		}
		if err := waitHealthy(ctx, api, "shop", time.Minute, time.Millisecond); !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want %v", err, context.Canceled)
		}
	})

	t.Run("the exported wait polls the same way", func(t *testing.T) {
		api := newFakeAPI()
		api.add("shop", "web", "c0", "sha256:i", "img", running, "always")
		if err := WaitHealthy(context.Background(), api, "shop", time.Second); err != nil {
			t.Error(err)
		}
		if err := WaitHealthy(context.Background(), api, "gone", 5*time.Millisecond); errcode.From(err).Code != errcode.Unavailable {
			t.Errorf("err = %v, want %s for a project without containers", err, errcode.Unavailable)
		}
	})
}

func TestRollback(t *testing.T) {
	ctx := context.Background()
	rec := Record{Services: map[string]Image{
		"web":    {ID: "sha256:web1", Ref: "nginx:1.27"},
		"db":     {ID: "sha256:db1", Ref: "registry.example:5000/team/postgres:17"},
		"cache":  {ID: "sha256:cache1", Ref: "redis"},
		"local":  {ID: "sha256:local1", Ref: "registry.example:5000/app"},
		"pinned": {ID: "sha256:pin1", Ref: "nginx@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"},
		"byid":   {ID: "sha256:id1", Ref: "sha256:id1"},
	}}
	// rigOf is project shop after an update of the services of rec, whose up
	// makes those it names, or all, anew from what their reference names.
	rigOf := func(rec Record) (*fakeAPI, *fakeRunner, Deps) {
		api, run, d := shopRig()
		api.containers = map[string]dockerapi.ContainerJSON{}
		for s, img := range rec.Services {
			api.images[img.ID] = true
			api.add("shop", s, "c-"+s, "sha256:new", img.Ref, running, "always")
		}
		run.on = func(string) {
			args := run.cmds[len(run.cmds)-1].Args
			i := slices.Index(args, "--")
			for s, img := range rec.Services {
				if i > 0 && !slices.Contains(args[i:], s) {
					continue
				}
				if repo, tag, ok := splitRef(img.Ref); ok {
					img.ID = api.tags[strings.TrimPrefix(repo, "docker.io/library/")+":"+tag]
				}
				api.add("shop", s, "c-"+s, img.ID, img.Ref, running, "always")
			}
		}
		return api, run, d
	}
	rig := func() (*fakeAPI, *fakeRunner, Deps) { return rigOf(rec) }

	t.Run("re-tags each service, then runs up", func(t *testing.T) {
		api, run, d := rig()
		if err := Rollback(ctx, d, shop, rec); err != nil {
			t.Fatal(err)
		}
		want := []string{
			"tag sha256:cache1 redis latest",
			"tag sha256:db1 registry.example:5000/team/postgres 17",
			"tag sha256:local1 registry.example:5000/app latest",
			"tag sha256:web1 nginx 1.27",
			"up",
		}
		if got := api.logged(); !slices.Equal(got, want) {
			t.Errorf("calls = %q, want %q", got, want)
		}
		if got, want := run.vectors(), []string{shopPrefix + "up -d --no-build --pull missing"}; !slices.Equal(got, want) {
			t.Errorf("commands = %q, want %q: a service that is always pulled would lose its image again", got, want)
		}
	})

	t.Run("remove orphans", func(t *testing.T) {
		_, run, d := rig()
		p := shop
		p.RemoveOrphans = true
		if err := Rollback(ctx, d, p, rec); err != nil {
			t.Fatal(err)
		}
		if got, want := run.vectors(), []string{shopPrefix + "up -d --no-build --pull missing --remove-orphans"}; !slices.Equal(got, want) {
			t.Errorf("commands = %q, want %q", got, want)
		}
	})

	// A reference names one image at a time, under each of its names. A service
	// that uses the network of another one goes along each time.
	t.Run("services that ran two images of one reference", func(t *testing.T) {
		const older, newer = "sha256:web2", "sha256:web1"
		rec := Record{Services: map[string]Image{
			"api": {ID: older, Ref: "nginx"}, "db": {ID: "sha256:db1", Ref: "postgres:17"},
			"web": {ID: newer, Ref: "docker.io/library/nginx:latest"}, "zero": {ID: older, Ref: "nginx:latest"},
		}}
		api, run, d := rigOf(rec)
		api.created = map[string]string{older: "2026-01-02T00:00:00Z", newer: "2026-02-01T00:00:00Z"}
		p := shop
		p.RemoveOrphans = true
		if err := Rollback(ctx, d, p, rec); err != nil {
			t.Fatal(err)
		}
		up := shopPrefix + "up -d --no-build --pull missing --remove-orphans --no-deps -- "
		if got, want := run.vectors(), []string{up + "api db zero", up + "db web"}; !slices.Equal(got, want) {
			t.Errorf("commands = %q, want %q", got, want)
		}
		if got, err := Capture(ctx, d, p); err != nil || !sameRecord(got, rec) {
			t.Errorf("the services run %+v, %v; want %+v", got, err, rec)
		}
		if got := api.tags["nginx:latest"]; got != newer {
			t.Errorf("nginx:latest names %s, want the newer image", got)
		}
	})

	t.Run("a service that does not get its image back is named", func(t *testing.T) {
		api, run, d := rig()
		on := run.on
		run.on = func(verb string) {
			api.tags["nginx:1.27"] = "sha256:other" // another project's pull
			on(verb)
		}
		err := Rollback(ctx, d, shop, rec)
		if e := errcode.From(err); e.Code != errcode.Unavailable || !strings.Contains(e.Detail, "service web of project shop") || !strings.Contains(e.Detail, "sha256:other") {
			t.Errorf("err = %v, want %s naming service web and what it runs", err, errcode.Unavailable)
		}
	})

	t.Run("a recorded image that is gone changes nothing", func(t *testing.T) {
		api, run, d := rig()
		delete(api.images, "sha256:web1")
		err := Rollback(ctx, d, shop, rec)
		if e := errcode.From(err); err == nil || e.Code != errcode.DockerImageGone || !strings.Contains(e.Detail, "web") {
			t.Fatalf("err = %v, want %s naming service web", err, errcode.DockerImageGone)
		}
		if !core.IsDefinite(err) {
			t.Error("the refusal is not Definite although nothing changed")
		}
		if got := api.logged(); len(got) != 0 || len(run.vectors()) != 0 {
			t.Errorf("calls = %q, commands = %q, want none", got, run.vectors())
		}
	})

	t.Run("an image that cannot be looked up is not called gone", func(t *testing.T) {
		api, run, d := rig()
		api.imageErr = &dockerapi.APIError{StatusCode: 500, Message: "daemon is down"}
		err := Rollback(ctx, d, shop, rec)
		if err == nil || errcode.From(err).Code == errcode.DockerImageGone {
			t.Errorf("err = %v, want an error other than %s", err, errcode.DockerImageGone)
		}
		if got := api.logged(); len(got) != 0 || len(run.vectors()) != 0 {
			t.Errorf("calls = %q, commands = %q, want none", got, run.vectors())
		}
	})

	t.Run("a Compose run that must not start moves no tag", func(t *testing.T) {
		api, run, d := rig()
		d.Lstat = func(path string) (fs.FileInfo, error) {
			if path == engine.ComposePlugin {
				return nil, fs.ErrNotExist
			}
			return enginetest.Lstat(path)
		}
		err := Rollback(ctx, d, shop, rec)
		if errcode.From(err).Code != errcode.DockerComposeUnavailable || !core.IsDefinite(err) {
			t.Errorf("err = %v, want a Definite %s", err, errcode.DockerComposeUnavailable)
		}
		if got := api.logged(); len(got) != 0 || len(run.vectors()) != 0 {
			t.Errorf("calls = %q, commands = %q, want none: a Definite error says that nothing changed", got, run.vectors())
		}
	})

	t.Run("a failed tag stops before up", func(t *testing.T) {
		api, run, d := rig()
		api.tagErr["nginx:1.27"] = &dockerapi.APIError{StatusCode: 500, Message: "daemon is down"}
		err := Rollback(ctx, d, shop, rec)
		if err == nil || core.IsDefinite(err) {
			t.Errorf("err = %v, want an error that is not Definite: earlier tags moved", err)
		}
		if len(run.vectors()) != 0 {
			t.Errorf("commands = %q, want none after a failed tag", run.vectors())
		}
	})

	t.Run("a failed up is an error", func(t *testing.T) {
		_, run, d := rig()
		run.exit["up"] = 1
		if err := Rollback(ctx, d, shop, rec); errcode.From(err).Code != errcode.DockerComposeUnavailable {
			t.Errorf("err = %v, want %s", err, errcode.DockerComposeUnavailable)
		}
	})
}

func TestDown(t *testing.T) {
	ctx := context.Background()
	_, run, d := shopRig()
	if err := Down(ctx, d, shop); err != nil {
		t.Fatal(err)
	}
	if got, want := run.vectors(), []string{shopPrefix + "down"}; !slices.Equal(got, want) {
		t.Errorf("commands = %q, want %q", got, want)
	}
	run.exit = map[string]int{"down": 1}
	err := Down(ctx, d, shop)
	if errcode.From(err).Code != errcode.DockerComposeUnavailable || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("Down = %v, want %s without what Compose printed", err, errcode.DockerComposeUnavailable)
	}
	odd := Project{Name: "shop", Dir: "/srv/my app", Files: []string{"/srv/my app/$(id).yaml"}}
	const want = "run this on the host: HOME= DOCKER_CONFIG=/var/lib/darkpanel/agent/docker-config " +
		"docker compose --project-directory '/srv/my app' -p shop -f '/srv/my app/$(id).yaml' down"
	if err := Down(ctx, d, odd); !strings.HasSuffix(errcode.From(err).Detail, want) {
		t.Errorf("Down = %v, want it to end in a command a shell takes: %s", err, want)
	}
}

func TestSplitRef(t *testing.T) {
	for _, tc := range []struct {
		ref, repo, tag string
		ok             bool
	}{
		{"postgres:17", "postgres", "17", true},
		{"postgres", "postgres", "latest", true},
		{"library/postgres:17-alpine", "library/postgres", "17-alpine", true},
		{"registry.example:5000/team/app", "registry.example:5000/team/app", "latest", true},
		{"registry.example:5000/team/app:v2", "registry.example:5000/team/app", "v2", true},
		{"nginx@sha256:0123", "", "", false},
		{"nginx:1.27@sha256:0123", "", "", false},
		{"sha256:0123456789ab", "", "", false},
		{"", "", "", false},
		{"nginx:", "", "", false},
	} {
		repo, tag, ok := splitRef(tc.ref)
		if repo != tc.repo || tag != tc.tag || ok != tc.ok {
			t.Errorf("splitRef(%q) = %q, %q, %t, want %q, %q, %t", tc.ref, repo, tag, ok, tc.repo, tc.tag, tc.ok)
		}
	}
}

// TestVectorsPassTheExecRule runs the routine's Compose vectors through the
// agent's production exec allowlist.
func TestVectorsPassTheExecRule(t *testing.T) {
	ctx := context.Background()
	stack := Project{Name: "shop", Dir: "/var/lib/darkpanel-data/stacks/shop/repo",
		Files: []string{"/var/lib/darkpanel-data/stacks/shop/repo/compose.yaml"}, EnvFiles: []string{"/var/lib/darkpanel-data/stacks/shop/.env"},
		RemoveOrphans: true}
	some := shop
	some.Services = []string{"db", "web"}
	two := Record{Services: map[string]Image{"a": {ID: "sha256:1", Ref: "app"}, "b": {ID: "sha256:2", Ref: "app"}}}
	var vectors [][]string
	for _, p := range []Project{shop, stack, some} {
		api, run, d := shopRig()
		api.images["sha256:1"], api.images["sha256:2"] = true, true
		_ = PullUp(ctx, d, p, time.Second)
		_ = Update(ctx, d, p, Images{Pull: []string{"db"}, Try: []string{"web"}}, time.Second)
		_ = Down(ctx, d, p)
		_ = Rollback(ctx, d, p, two)
		for _, c := range run.cmds {
			vectors = append(vectors, c.Args)
		}
	}
	if len(vectors) < 21 {
		t.Errorf("the routine ran %d commands, want three pulls, a down and four ups for each project", len(vectors))
	}
	for _, args := range append(vectors, stack.Args("config", "--format", "json")) {
		matched := false
		for _, rule := range platform.ProductionRules() {
			if rule.Path == DockerPath && rule.Match(args) == nil {
				matched = true
			}
		}
		if !matched {
			t.Errorf("no production exec rule allows %s %v", DockerPath, args)
		}
	}
}

func TestComposeRunCheck(t *testing.T) {
	ctx := context.Background()
	p := Project{Name: "shop", Dir: "/srv/shop", Files: []string{"/srv/shop/compose.yaml"}}
	shadow := engine.ShadowPluginDirs[0]
	t.Run("a failing check runs no command", func(t *testing.T) {
		_, run, d := shopRig()
		d.Lstat = func(path string) (fs.FileInfo, error) {
			if path == shadow {
				return enginetest.File{Perm: fs.ModeDir | 0o777}, nil
			}
			return enginetest.Lstat(path)
		}
		for name, call := range map[string]func() error{
			"Run":      func() error { _, err := Run(ctx, d, p, time.Second); return err },
			"PullUp":   func() error { return PullUp(ctx, d, p, time.Second) },
			"Down":     func() error { return Down(ctx, d, p) },
			"Rollback": func() error { return Rollback(ctx, d, p, Record{Services: map[string]Image{}}) },
		} {
			err := call()
			if errcode.From(err).Code != errcode.DockerComposeUnavailable || !strings.Contains(err.Error(), shadow) {
				t.Errorf("%s = %v, want %s naming %s", name, err, errcode.DockerComposeUnavailable, shadow)
			}
		}
		if got := run.vectors(); len(got) != 0 {
			t.Errorf("commands ran after a failed check: %q", got)
		}
	})
	t.Run("no file access answers an error", func(t *testing.T) {
		_, run, d := shopRig()
		d.Lstat = nil
		if err := Down(ctx, d, p); err == nil {
			t.Error("Down without Lstat passed")
		}
		_, _, d2 := shopRig()
		d2.ReadFile = nil
		if err := PullUp(ctx, d2, p, time.Second); err == nil {
			t.Error("PullUp without ReadFile passed")
		}
		if got := run.vectors(); len(got) != 0 {
			t.Errorf("commands ran without file access: %q", got)
		}
	})
}

// Of what Compose printed a message repeats a port or a container's name, and
// nothing else.
func TestFailureNamesACommonCause(t *testing.T) {
	const printed = "level=warning msg=hunter2\n"
	for stderr, want := range map[string]string{
		"Error response from daemon: failed to set up container networking: driver failed programming external connectivity on endpoint shop-web-1 (4f1c): Bind for 0.0.0.0:8081 failed: port is already allocated\n": ": port 8081 is already in use on this host; stop what uses it, or publish another port",
		" Container shop-db-1  Error\ndependency failed to start: container shop-db-1 is unhealthy\n":                                                                                                                 ": container shop-db-1, which another one waits for, is unhealthy; its log may say why",
		"dependency failed to start: container shop-db-1 exited (1)\n":                                                                                                                                                ": container shop-db-1, which another one waits for, exited (1); its log may say why",
		"service \"migrate\" didn't complete successfully: exit 3\n":                                                                                                                                                  ": service migrate, which another one waits for, ended with exit 3; its log may say why",
		"failed to create network shop_default: Error response from daemon: all predefined address pools have been fully subnetted\n":                                                                                 ": Docker has no free subnet left for a network; remove networks that nothing uses",
		"Error response from daemon: OCI runtime create failed: runc create failed: unable to start container process: exec: \"hunter2\": executable file not found in $PATH: unknown\n":                              ": the program that the container starts is not in its image",
		"open hunter2: no space left on device\n": " with exit status 1; what it printed is not shown, because it can hold env values",
		"no such service: hunter2\n":              " with exit status 1; what it printed is not shown, because it can hold env values",
	} {
		err := failure(Project{Name: "shop", Commit: "0123abc"}, nil, "up", core.CmdResult{ExitCode: 1, Stderr: []byte(printed + stderr)})
		if got := errcode.From(err).Detail; got != "the docker compose up command of project shop failed"+want {
			t.Errorf("%q\nwant %q", got, want)
		}
	}
}

// The project comes up first, as it would without Anew, and only what this left
// as it was is made anew.
func TestUpMakesAnew(t *testing.T) {
	const (
		all     = "up -d --no-build --remove-orphans"
		missing = "up -d --no-build --pull missing --remove-orphans"
		web     = "up -d --no-build --pull missing --force-recreate --no-deps -- web"
		db      = "up -d --no-build --pull missing --force-recreate --no-deps -- db"
		config  = "config --format json"
		unready = "dependency failed to start: container shop-db-1 is unhealthy"
	)
	joined := dockerapi.HostConfig{NetworkMode: "container:c-web"}
	for name, tc := range map[string]struct {
		services []string // of the project
		use      dockerapi.HostConfig
		depends  string   // the label of db
		stderr   []string // of each up, "" for one that succeeds
		made     bool     // the first up makes the container of web anew
		stopped  bool     // web does not run before the first up
		dropped  bool     // the files have no service db
		want     []string
		fails    string
	}{
		"the first up leaves it":                  {want: []string{all, web}},
		"the first up makes it":                   {made: true, want: []string{all}},
		"the first up starts it":                  {stopped: true, want: []string{all}},
		"it makes one whose network another uses": {made: true, use: joined, want: []string{all, config, db}},
		"another uses its network":                {use: joined, want: []string{all, web, config, db}},
		"another uses its volumes":                {use: dockerapi.HostConfig{VolumesFrom: []string{"c-web:ro"}}, want: []string{all, web, config, db}},
		"one of no service uses it":               {use: joined, dropped: true, want: []string{all, web, config}},
		"some services": {services: []string{"db", "web"}, use: joined, want: []string{
			"up -d --no-build --remove-orphans --no-deps --scale=db=1 --scale=web=1 -- db web",
			"up -d --no-build --pull missing --force-recreate --no-deps --scale=web=1 -- web",
			config,
			"up -d --no-build --pull missing --force-recreate --no-deps --scale=db=1 -- db"}},
		"the up fails": {stderr: []string{"Error response from daemon: Bind for 0.0.0.0:80 failed: port is already allocated"}, want: []string{all}, fails: "port 80"},
		"another waits for it": {stderr: []string{"dependency failed to start: container shop-web-1 is unhealthy"},
			want: []string{all, web, missing}},
		"another waits for its service": {stderr: []string{`service "web" didn't complete successfully: exit 1`},
			want: []string{all, web, missing}},
		"it waits for one that depends on it": {depends: "cache:service_started:false,web:service_healthy:true", stderr: []string{unready, "", unready},
			want: []string{all, web, missing}, fails: "container shop-db-1"},
		"it waits for one that does not": {depends: "cache:service_started:false", stderr: []string{unready},
			want: []string{all}, fails: "container shop-db-1"},
		"another waits for the one it made": {made: true, stderr: []string{"dependency failed to start: container shop-web-1 is unhealthy"},
			want: []string{all}, fails: "container shop-web-1"},
		"another waits for the one it started": {stopped: true, stderr: []string{"dependency failed to start: container shop-web-1 is unhealthy"},
			want: []string{all}, fails: "container shop-web-1"},
		"the new one fails": {stderr: []string{"", "no such device"}, want: []string{all, web},
			fails: "docker.compose_unavailable: the project is up, but service web could not be made anew to get its new value: the docker compose up command of project shop failed with exit status 1"},
		"the one that uses it fails": {use: joined, stderr: []string{"", "", "no such device"}, want: []string{all, web, config, db},
			fails: "the project is up, but service db could not be made anew after the one whose network"},
	} {
		t.Run(name, func(t *testing.T) {
			api, run, d := shopRig()
			c := api.containers["c-db"]
			c.HostConfig, c.Config.Labels[dependsLabel] = tc.use, tc.depends
			api.containers["c-db"] = c
			if tc.stopped {
				api.setState("c-web", dockerapi.ContainerState{Status: "exited", ExitCode: 1})
			}
			anew := func(id string) {
				api.mu.Lock()
				defer api.mu.Unlock()
				c := api.containers[id]
				delete(api.containers, id)
				c.ID += "2"
				c.HostConfig = dockerapi.HostConfig{}
				api.containers[c.ID] = c
			}
			ups := 0
			run.answer = func(_ context.Context, cmd core.Cmd, verb string) *core.CmdResult {
				if verb == "config" {
					if tc.dropped {
						return &core.CmdResult{Stdout: []byte(`{"services": {"web": {}}}`)}
					}
					return &core.CmdResult{Stdout: []byte(`{"services": {"web": {}, "db": {}}}`)}
				}
				if verb != "up" {
					return &core.CmdResult{}
				}
				ups++
				if ups <= len(tc.stderr) && tc.stderr[ups-1] != "" {
					if tc.made && ups == 1 {
						anew("c-web")
					}
					return &core.CmdResult{ExitCode: 1, Stderr: []byte(tc.stderr[ups-1])}
				}
				switch {
				case tc.made && ups == 1:
					anew("c-web")
				case slices.Contains(cmd.Args, "--force-recreate"):
					anew("c-" + cmd.Args[len(cmd.Args)-1])
				case tc.stopped:
					api.setState("c-web", running)
				}
				return &core.CmdResult{}
			}
			p := shop
			p.RemoveOrphans, p.Anew, p.Services = true, []string{"web"}, tc.services
			err := up(context.Background(), d, p, tc.services)
			if got := run.vectors(); !slices.Equal(got, prefixed(tc.want)) {
				t.Errorf("Compose ran\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(prefixed(tc.want), "\n"))
			}
			if tc.fails == "" && err != nil || tc.fails != "" && (err == nil || !strings.Contains(err.Error(), tc.fails)) {
				t.Errorf("the up answers %v, want an error with %q", err, tc.fails)
			}
		})
	}
}

// Docker finds the new container by a name, but one that runs has the network of the
// old one until it starts again.
func TestUsesOfAContainerThatIsGone(t *testing.T) {
	at := func(id, started, mode string) dockerapi.ContainerJSON {
		return dockerapi.ContainerJSON{ID: id, Name: "/shop-web-1", State: dockerapi.ContainerState{Running: started != "", StartedAt: started},
			HostConfig: dockerapi.HostConfig{NetworkMode: mode}}
	}
	const early, late = "2026-10-01T00:00:01Z", "2026-10-01T00:00:03Z"
	old, now := at("c-old", early, ""), []dockerapi.ContainerJSON{at("c-new", "2026-10-01T00:00:02Z", "")}
	for name, tc := range map[string]struct {
		mode, started string
		want          bool
	}{
		"by the ID":                        {"container:c-old", late, true},
		"by the ID, stopped":               {"container:c-old", "", true},
		"by the name":                      {"container:shop-web-1", early, true},
		"by the name, started since":       {"container:shop-web-1", late, false},
		"by the name, stopped":             {"container:shop-web-1", "", false},
		"by the name of another one":       {"container:shop-db-1", early, false},
		"the new one's, or one of its own": {"container:c-new", early, false},
	} {
		if got := uses(at("c-user", tc.started, tc.mode), old, now); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

// Compose leaves a service that names the container of another one as it is, and
// Docker does not start it once that one is gone.
func TestUpJoinsTheNewContainer(t *testing.T) {
	const (
		all     = "up -d --no-build"
		missing = "up -d --no-build --pull missing"
		noStart = "up -d --no-build --pull missing --no-start --force-recreate --no-deps -- "
		again   = "up -d --no-build --pull missing --force-recreate --no-deps -- "
		config  = "config --format json"
	)
	exited := dockerapi.ContainerState{Status: "exited"}
	for name, tc := range map[string]struct {
		replaces bool   // the first up makes web anew
		before   bool   // web was made anew before
		down     bool   // and does not run
		waits    string // the label of web
		ended    bool   // there is a third service, which has ended
		job      dockerapi.ContainerState
		chain    string // whose network side uses in the files, job when set
		names    string // the container that the files name
		services []string
		other    string // what fails the first up instead
		want     []string
		fails    string
		starts   int // of job
	}{
		"a job ended, and the up makes web anew": {replaces: true, job: exited, want: []string{all, config, noStart + "job", again + "side", missing}, starts: 1},
		"a job ended, and web was made anew":     {before: true, job: exited, want: []string{all, config, noStart + "job", again + "side", missing}, starts: 1},
		"both run, and web was made anew":        {before: true, job: running, want: []string{all, config, again + "job side"}, starts: 1},
		"both run, and the up makes web anew":    {replaces: true, job: running, want: []string{all, config, again + "job side"}, starts: 1},
		"one uses the network of the other": {before: true, job: exited, chain: "shop-job-1",
			want: []string{all, config, noStart + "job", noStart + "side", missing}, starts: 1},
		"both run, and another job ended": {before: true, job: running, ended: true, chain: "shop-job-1",
			want: []string{all, config, noStart + "late", again + "job", again + "side", missing}, starts: 1},
		"the new one does not run": {before: true, down: true, job: exited, want: []string{all, config, missing + " --no-deps -- web", noStart + "job", again + "side", missing}, starts: 1},
		"the new one does not run and waits for another": {before: true, down: true, waits: "c:service_healthy:true", job: exited,
			want: []string{all, config, noStart + "job side", missing}, starts: 1},
		"nothing is gone":                   {job: exited, want: []string{all}, starts: 1},
		"no container has that name":        {before: true, job: running, names: "gone", want: []string{all, config}},
		"one that is left out":              {before: true, job: exited, services: []string{"web"}, want: []string{"up -d --no-build --no-deps -- web"}},
		"one that is left out does not run": {before: true, down: true, job: running, services: []string{"job"}, want: []string{"up -d --no-build --no-deps -- job", config}},
		"the up fails for another":          {before: true, job: running, other: "port is already allocated", want: []string{all, config}, fails: "exit status 1"},
		"the up fails for both":             {before: true, job: exited, other: "port is already allocated", want: []string{all, config, noStart + "job", again + "side", missing}, fails: "exit status 1"},
		"the up fails with none gone":       {job: exited, other: "port is already allocated", want: []string{all}, fails: "exit status 1"},
	} {
		t.Run(name, func(t *testing.T) {
			api, run, d := shopRig()
			delete(api.containers, "c-db")
			web := api.containers["c-web"]
			file := cmp.Or(tc.names, "shop-web-1")
			joins := func(id string) dockerapi.HostConfig { return dockerapi.HostConfig{NetworkMode: "container:" + id} }
			names := []string{"job", "side"}
			if tc.ended {
				names = append(names, "late")
			}
			for _, s := range names {
				api.add("shop", s, "c-"+s, "sha256:x", "busybox", running, "no")
				c := api.containers["c-"+s]
				c.HostConfig = joins("c-web")
				if s == "side" && tc.chain != "" {
					c.HostConfig = joins("c-job")
				}
				api.containers["c-"+s] = c
			}
			api.setState("c-job", tc.job)
			if tc.ended {
				api.setState("c-late", exited)
			}
			starts, made := 0, 0
			anew := func(service string, started bool) {
				id := ""
				for i, c := range api.containers {
					if c.Name == "/shop-"+service+"-1" {
						id = i
					}
				}
				c := api.containers[id]
				delete(api.containers, id)
				made++
				c.ID, c.State = fmt.Sprintf("c-%s-%d", service, made), dockerapi.ContainerState{Status: "created"}
				if started {
					c.State = running
				}
				if mode := map[string]string{"job": file, "late": file, "side": cmp.Or(tc.chain, file)}[service]; mode != "" {
					for _, o := range api.containers {
						if o.Name == "/"+mode {
							c.HostConfig = joins(o.ID)
						}
					}
				}
				api.containers[c.ID] = c
				if service == "job" && started {
					starts++
				}
			}
			if tc.before {
				delete(api.containers, "c-web")
				web.ID = "c-web2"
				if web.Config.Labels[dependsLabel] = tc.waits; tc.down {
					web.State = exited
				}
				api.containers["c-web2"] = web
			}
			ups := 0
			run.answer = func(_ context.Context, cmd core.Cmd, verb string) *core.CmdResult {
				api.mu.Lock()
				defer api.mu.Unlock()
				if verb == "config" {
					return &core.CmdResult{Stdout: fmt.Appendf(nil, `{"services": {"web": {}, "job": {"network_mode": "container:%s"}, "late": {"network_mode": "container:%[1]s"}, "side": {"network_mode": "container:%s"}}}`, file, cmp.Or(tc.chain, file))}
				}
				if ups++; ups == 1 && tc.replaces {
					anew("web", true)
				}
				names := slices.Index(cmd.Args, "--")
				if slices.Contains(cmd.Args, "--force-recreate") {
					for _, s := range cmd.Args[names+1:] {
						anew(s, !slices.Contains(cmd.Args, "--no-start"))
					}
					return &core.CmdResult{}
				}
				if tc.other != "" {
					return &core.CmdResult{ExitCode: 1, Stderr: []byte(tc.other)}
				}
				for _, id := range slices.Sorted(maps.Keys(api.containers)) {
					c := api.containers[id]
					if c.State.Running || names > 0 && !slices.Contains(cmd.Args[names:], c.Config.Labels[serviceLabel]) {
						continue
					}
					owner, shares := strings.CutPrefix(c.HostConfig.NetworkMode, "container:")
					if _, ok := api.containers[owner]; shares && !ok {
						return &core.CmdResult{ExitCode: 1, Stderr: []byte("Error response from daemon: joining network namespace of container: No such container: " + owner)}
					}
					c.State = running
					api.containers[id] = c
					if c.Config.Labels[serviceLabel] == "job" {
						starts++
					}
				}
				return &core.CmdResult{}
			}
			err := up(context.Background(), d, shop, tc.services)
			if got := run.vectors(); !slices.Equal(got, prefixed(tc.want)) {
				t.Errorf("Compose ran\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(prefixed(tc.want), "\n"))
			}
			if tc.fails == "" && err != nil || tc.fails != "" && (err == nil || !strings.Contains(err.Error(), tc.fails)) {
				t.Errorf("the up answers %v, want an error with %q", err, tc.fails)
			}
			if starts != tc.starts {
				t.Errorf("the job was started %d times, want %d", starts, tc.starts)
			}
		})
	}
}

// Compose makes those of a chain anew side by side, each for the old one before it, and
// starts them side by side, where Docker refuses each whose own one does not run yet.
func TestUpStartsAChainInOrder(t *testing.T) {
	exited := dockerapi.ContainerState{Status: "exited"}
	for name, tc := range map[string]struct {
		last   dockerapi.ContainerState
		broken bool
	}{
		"all ran":                {last: running},
		"the last one had ended": {last: exited},
		"one cannot start":       {last: running, broken: true},
	} {
		t.Run(name, func(t *testing.T) {
			api, run, d := shopRig()
			delete(api.containers, "c-db")
			chain := []string{"front", "helper", "second"}
			for i, s := range chain {
				api.add("shop", s, "c-"+s, "sha256:x", "busybox", running, "no")
				if i > 0 {
					c := api.containers["c-"+s]
					c.HostConfig.NetworkMode = "container:c-" + chain[i-1]
					api.containers[c.ID] = c
				}
			}
			api.setState("c-second", tc.last)
			now := func(service string) dockerapi.ContainerJSON {
				for _, c := range api.containers {
					if c.Name == "/shop-"+service+"-1" {
						return c
					}
				}
				return dockerapi.ContainerJSON{}
			}
			starts, made := map[string]int{}, 0
			anew := func(services []string) {
				var cs []dockerapi.ContainerJSON
				for _, s := range services {
					c := now(s)
					if i := slices.Index(chain, s); i > 0 {
						c.HostConfig.NetworkMode = "container:" + now(chain[i-1]).ID
					}
					cs = append(cs, c)
				}
				for _, c := range cs {
					delete(api.containers, c.ID)
					made++
					c.ID, c.State = fmt.Sprintf("c-new-%d", made), dockerapi.ContainerState{Status: "created"}
					api.containers[c.ID] = c
				}
			}
			start := func(services []string) *core.CmdResult {
				res := &core.CmdResult{}
				var up []dockerapi.ContainerJSON
				for _, s := range services {
					c := now(s)
					owner, shares := strings.CutPrefix(c.HostConfig.NetworkMode, "container:")
					switch {
					case c.State.Running:
					case s == "helper" && tc.broken:
						res = &core.CmdResult{ExitCode: 1, Stderr: []byte("Error response from daemon: runc create failed: unable to start container process: exec: \"/placeholder\": no such file or directory: unknown")}
					case shares && !api.containers[owner].State.Running:
						res = &core.CmdResult{ExitCode: 1, Stderr: []byte("Error response from daemon: cannot join network namespace of a non running container")}
					default:
						up = append(up, c)
					}
				}
				for _, c := range up {
					c.State = running
					api.containers[c.ID] = c
					starts[c.Config.Labels[serviceLabel]]++
				}
				return res
			}
			first := true
			run.answer = func(_ context.Context, cmd core.Cmd, verb string) *core.CmdResult {
				api.mu.Lock()
				defer api.mu.Unlock()
				if verb == "config" {
					return &core.CmdResult{Stdout: []byte(`{"services": {"front": {}, "helper": {"network_mode": "container:shop-front-1"}, "second": {"network_mode": "container:shop-helper-1"}, "web": {}}}`)}
				}
				services := append([]string{"web"}, chain...)
				if at := slices.Index(cmd.Args, "--"); at > 0 {
					services = cmd.Args[at+1:]
				}
				if first || slices.Contains(cmd.Args, "--force-recreate") {
					anew(services)
				}
				if first {
					// The failure in the chain ends the run before it starts web.
					first, services = false, chain
				}
				if slices.Contains(cmd.Args, "--no-start") {
					return &core.CmdResult{}
				}
				return start(services)
			}
			err := up(context.Background(), d, shop, nil)
			if !tc.broken && err != nil || tc.broken && (err == nil || !strings.Contains(err.Error(), "the program that the container starts is not in its image")) {
				t.Errorf("the up answers %v after\n%s", err, strings.Join(run.vectors(), "\n"))
			}
			up := []string{"web", "front", "helper", "second"}
			if tc.broken {
				up = up[:2]
			}
			for _, s := range up {
				if c := now(s); !c.State.Running || starts[s] != 1 {
					t.Errorf("%s runs: %v, and was started %d times, want once", s, c.State.Running, starts[s])
				}
			}
		})
	}
}

func prefixed(verbs []string) []string {
	out := make([]string, len(verbs))
	for i, v := range verbs {
		out[i] = shopPrefix + v
	}
	return out
}
