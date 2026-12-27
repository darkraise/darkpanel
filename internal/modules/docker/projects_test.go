package docker

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// pjDocker lists the containers a test scripts, whatever the fake engine holds.
type pjDocker struct {
	*fakeDocker
	listed []dockerapi.ContainerSummary
	opts   []dockerapi.ListContainersOptions
}

func (d *pjDocker) ListContainers(ctx context.Context, o dockerapi.ListContainersOptions) ([]dockerapi.ContainerSummary, error) {
	d.opts = append(d.opts, o)
	if _, err := d.fakeDocker.ListContainers(ctx, o); err != nil {
		return nil, err
	}
	return d.listed, nil
}

func pjRead(t *testing.T, h *dkHost, k dk) (ProjectList, error) {
	t.Helper()
	raw, err := k.projectsResource().Read(context.Background(), h.env(""))
	var out ProjectList
	if err == nil {
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
	}
	return out, err
}

func pjHost(t *testing.T, listed ...dockerapi.ContainerSummary) (*dkHost, dk, *pjDocker) {
	t.Helper()
	h := newDKHost(t)
	h.db = pjDB(t)
	d := &pjDocker{fakeDocker: h.docker, listed: listed}
	k := h.dk()
	k.d.docker = d
	return h, k, d
}

func TestPjProjectsResourceDefinition(t *testing.T) {
	_, k, _ := pjHost(t)
	def := k.projectsResource()
	if def.Name != "docker.projects" || def.OutputType != reflect.TypeFor[ProjectList]() {
		t.Errorf("resource %s with output %v, want docker.projects with ProjectList", def.Name, def.OutputType)
	}
}

func TestPjProjectsResourceListsDiscoveredProjects(t *testing.T) {
	ctx := context.Background()
	h, k, d := pjHost(t,
		pjSummary("blog-web", "blog", "/srv/blog", "/srv/blog/compose.yaml", "/srv/blog/.env"),
		pjSummary("blog-db", "blog", "/srv/blog", "/srv/blog/compose.yaml", "/srv/blog/.env"),
		dockerapi.ContainerSummary{ID: dkID("solo"), Names: []string{"/solo"}, State: "running"},
	)
	d.listed[0].Status, d.listed[1].State = "Up 8 minutes (unhealthy)", "exited"
	defer func() {
		if len(d.opts) == 0 || !d.opts[0].All {
			t.Errorf("containers listed with %+v, want stopped containers included", d.opts)
		}
	}()
	for _, dir := range []string{"/", "/srv", "/srv/blog"} {
		h.files[dir] = dkFile{Mode: ccDirMode}
	}
	h.files["/srv/blog/compose.yaml"] = dkFile{Data: []byte("services: {}\n")}
	h.files["/srv/blog/.env"] = dkFile{Data: []byte("A=1\n")}

	got, err := pjRead(t, h, k)
	if err != nil || len(got.Projects) != 1 {
		t.Fatalf("projects %+v (%v), want only blog", got.Projects, err)
	}
	row, _, _ := loadProject(ctx, h.db, "blog")
	hash := k.configHash(row)
	want := Project{
		Name: "blog", Directory: "/srv/blog", Files: []string{"/srv/blog/compose.yaml"}, EnvFiles: []string{"/srv/blog/.env"},
		Profiles: []string{}, ConfigHash: hash, Containers: []string{"blog-db", "blog-web"}, Running: 1, Unhealthy: 1, FirstSeen: h.clock.Now(),
	}
	if hash == "" || !reflect.DeepEqual(got.Projects[0], want) {
		t.Errorf("project\n got %+v\nwant %+v", got.Projects[0], want)
	}

	// A run records the hash; the project then reports a changed file.
	ran := h.clock.Now().Add(time.Minute)
	if err := h.db.Write(ctx, func(tx *sql.Tx) error { return setProjectRun(ctx, tx, "blog", []string{"web"}, hash, ran) }); err != nil {
		t.Fatal(err)
	}
	got, _ = pjRead(t, h, k)
	if p := got.Projects[0]; p.HashChanged || p.LastRun == nil || !p.LastRun.Equal(ran) || !reflect.DeepEqual(p.Profiles, []string{"web"}) {
		t.Errorf("after a run: %+v, want the run recorded and the hash unchanged", p)
	}
	h.files["/srv/blog/compose.yaml"] = dkFile{Data: []byte("services: {web: {}}\n")}
	got, _ = pjRead(t, h, k)
	if p := got.Projects[0]; !p.HashChanged || p.ConfigHash == hash || p.ConfigHash == "" {
		t.Errorf("after an edit: %+v, want hashChanged with a new hash", p)
	}

	// An unreadable file has no hash and is not reported as a change.
	delete(h.files, "/srv/blog/compose.yaml")
	got, _ = pjRead(t, h, k)
	if p := got.Projects[0]; p.HashChanged || p.ConfigHash != "" || p.FilesIssue != "/srv/blog/compose.yaml does not exist; when the project was moved or this file was taken away, run docker compose -p blog up -d --force-recreate once in the project's directory, with each -f it was started with" {
		t.Errorf("with a missing file: %+v, want an empty hash, no change and the reason", p)
	}

	// A file that can be read and that no action takes has its reason too.
	h.files["/srv/blog/compose.yaml"] = dkFile{Mode: 0o664, Data: []byte("services: {}\n")}
	got, _ = pjRead(t, h, k)
	if p := got.Projects[0]; p.ConfigHash == "" || p.FilesIssue != "/srv/blog/compose.yaml is writable by its group or others; run chmod go-w /srv/blog/compose.yaml to take that away" {
		t.Errorf("with a file others can write: %+v, want a hash and the reason", p)
	}

	// The project stays listed once its containers are gone (after down).
	d.listed = nil
	got, err = pjRead(t, h, k)
	if err != nil || len(got.Projects) != 1 || got.Projects[0].Name != "blog" || got.Projects[0].Running != 0 ||
		!reflect.DeepEqual(got.Projects[0].Containers, []string{}) {
		t.Errorf("after down: %+v (%v), want blog listed without containers", got.Projects, err)
	}

	// It goes with its files, and comes back with them.
	delete(h.files, "/srv/blog/compose.yaml")
	if got, err = pjRead(t, h, k); err != nil || len(got.Projects) != 0 {
		t.Errorf("without containers and files: %+v (%v), want no project", got.Projects, err)
	}
	h.files["/srv/blog/compose.yaml"] = dkFile{Data: []byte("services: {}\n")}
	if got, err = pjRead(t, h, k); err != nil || len(got.Projects) != 1 || !reflect.DeepEqual(got.Projects[0].Profiles, []string{"web"}) {
		t.Errorf("with its files again: %+v (%v), want blog with its profiles", got.Projects, err)
	}
}

// The list has the .env that Compose reads without being told, and says when it
// changed.
func TestPjProjectsShowTheDefaultEnvFile(t *testing.T) {
	h, k, _ := pjHost(t, pjSummary("blog-web", "blog", "/srv/blog", "/srv/blog/compose.yaml", ""))
	h.files["/srv/blog/compose.yaml"] = dkFile{Data: []byte("services: {}\n")}
	h.files["/srv/blog/.env"] = dkFile{Data: []byte("A=1\n")}
	listed := func() Project {
		t.Helper()
		got, err := pjRead(t, h, k)
		if err != nil || len(got.Projects) != 1 {
			t.Fatalf("projects %+v (%v), want blog", got.Projects, err)
		}
		return got.Projects[0]
	}
	p := listed()
	if !reflect.DeepEqual(p.EnvFiles, []string{"/srv/blog/.env"}) || p.HashChanged {
		t.Errorf("project %+v, want its .env and no change", p)
	}
	ctx := context.Background()
	if err := h.db.Write(ctx, func(tx *sql.Tx) error { return setProjectRun(ctx, tx, "blog", nil, p.ConfigHash, h.clock.Now()) }); err != nil {
		t.Fatal(err)
	}
	if p := listed(); p.HashChanged {
		t.Errorf("after a run: %+v, want no change", p)
	}
	h.files["/srv/blog/.env"] = dkFile{Data: []byte("A=2\n")}
	if p := listed(); !p.HashChanged {
		t.Errorf("after an edit of .env: %+v, want a change", p)
	}
	delete(h.files, "/srv/blog/.env")
	if p := listed(); !p.HashChanged || !reflect.DeepEqual(p.EnvFiles, []string{}) {
		t.Errorf("without .env: %+v, want a change and an empty list", p)
	}
}

func TestPjProjectsResourceEmpty(t *testing.T) {
	h, k, _ := pjHost(t)
	raw, err := k.projectsResource().Read(context.Background(), h.env(""))
	if err != nil || string(raw) != `{"projects":[]}` {
		t.Errorf("read = %s (%v), want {\"projects\":[]}", raw, err)
	}
}

func TestPjProjectsResourceEngineUnavailable(t *testing.T) {
	h, k, _ := pjHost(t)
	h.docker.fail("ListContainers", fmt.Errorf("%w: dial unix", dockerapi.ErrUnavailable))
	_, err := pjRead(t, h, k)
	if e := errcode.From(err); e.Code != errcode.DockerEngineUnavailable {
		t.Errorf("err = %v, want %s", err, errcode.DockerEngineUnavailable)
	}
}

// An update leaves the hash of the last up alone and counts as the last change all the
// same, with its change; one that failed does not, nor does another action.
func TestTheLastChangeOfAProject(t *testing.T) {
	h, k, _ := pjHost(t, dockerapi.ContainerSummary{ID: "c1", Names: []string{"/blog-web"}, State: "running",
		Labels: map[string]string{projectLabelName: "blog", projectLabelDir: "/srv/blog", projectLabelFiles: "/srv/blog/compose.yaml"}})
	change := func(id, action, state, input string, at time.Time) {
		t.Helper()
		stamp := at.UTC().Format(projectTimeFormat)
		if err := h.db.Write(context.Background(), func(tx *sql.Tx) error {
			if _, err := tx.Exec(`INSERT INTO core_plans (id, host_id, action, version, actor, input_hash, state_hash, diff_json, guards_json,
				confirmation, created_at, expires_at) VALUES (?, 'h1', ?, 1, 'user:u1', 'h', 's', '[]', '[]', '', ?, ?)`, "p"+id, action, stamp, stamp); err != nil {
				return err
			}
			_, err := tx.Exec(`INSERT INTO core_changes (id, plan_id, host_id, action, version, class, compensated_by, actor, state, input_json,
				created_at, updated_at) VALUES (?, ?, 'h1', ?, 1, 'compensable', '', 'user:u1', ?, ?, ?, ?)`, id, "p"+id, action, state, input, stamp, stamp)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	last := func() (string, time.Time) {
		t.Helper()
		got, err := pjRead(t, h, k)
		if err != nil || len(got.Projects) != 1 {
			t.Fatalf("projects %+v (%v), want only blog", got.Projects, err)
		}
		if p := got.Projects[0]; p.LastRun != nil {
			return p.LastChange, *p.LastRun
		}
		return got.Projects[0].LastChange, time.Time{}
	}

	now := h.clock.Now()
	change("other", ID+".compose.update", core.StateCompleted, `{"project":"shop"}`, now)
	change("window", ID+".project.autoupdate", core.StateCompleted, `{"project":"blog"}`, now)
	change("failed", ID+".compose.update", core.StateFailed, `{"project":"blog"}`, now)
	if id, at := last(); id != "" || !at.IsZero() {
		t.Errorf("without a change of its own: %q at %s, want none", id, at)
	}
	change("up", ID+".compose.up", core.StateCompleted, `{"project":"blog"}`, now)
	change("update", ID+".compose.update", core.StateCompleted, `{"project":"blog"}`, now.Add(time.Hour))
	if id, at := last(); id != "update" || !at.Equal(now.Add(time.Hour)) {
		t.Errorf("after an update: %q at %s, want the update an hour later", id, at)
	}
}
