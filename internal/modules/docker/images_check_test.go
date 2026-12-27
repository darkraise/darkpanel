package docker

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/modules/docker/autoupdate"
	"github.com/darkraise/darkpanel/internal/modules/docker/imagecheck"
	"github.com/darkraise/darkpanel/internal/modules/docker/registryauth"
	"github.com/darkraise/darkpanel/internal/modules/docker/registryauth/registryauthtest"
	"github.com/darkraise/darkpanel/internal/platform"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

var icContainerd = [][2]string{{"driver-type", "io.containerd.snapshotter.v1"}}

func icDigest(c byte) string { return "sha256:" + strings.Repeat(string(c), 64) }

// icHost is a host with the docker tables, the containerd store and no
// containers.
func icHost(t *testing.T) (*dkHost, dk) {
	t.Helper()
	h := newDKHost(t)
	h.db = pjDB(t)
	h.docker.store = icContainerd
	return h, h.dk()
}

// icImage puts an image of ref pulled from a registry at digest, the image ID
// under the containerd store, and has the registry serve served for ref.
func icImage(h *dkHost, ref, digest, served string) {
	h.docker.putImage(dockerapi.ImageSummary{ID: digest, RepoTags: []string{ref},
		RepoDigests: []string{strings.SplitN(ref, ":", 2)[0] + "@" + digest}})
	if served != "" {
		h.docker.registry[ref] = dockerapi.Descriptor{Digest: served}
	}
}

// icContainer puts a container of ref on the host that runs the image ref
// tags now.
func icContainer(h *dkHost, name, ref string, labels map[string]string, opts ...func(*dockerapi.ContainerJSON)) {
	h.docker.put(dkContainer(name, append([]func(*dockerapi.ContainerJSON){dkRunning, func(c *dockerapi.ContainerJSON) {
		c.Config.Image = ref
		c.Config.Labels = labels
		familiar, _ := imagecheck.Normalize(ref)
		if id, ok := h.docker.findImage(familiar); ok {
			c.Image = id
		}
	}}, opts...)...))
}

func icStopped(c *dockerapi.ContainerJSON) { c.State = dockerapi.ContainerState{Status: "exited"} }

// icRun has the container name run the image id, as a recreation does.
func icRun(t *testing.T, h *dkHost, name, id string) {
	t.Helper()
	c, ok := h.docker.container(name)
	if !ok {
		t.Fatalf("no container %s", name)
	}
	c.Image = id
	h.docker.put(c)
}

func icProject(u ImageUpdates, name string) ProjectUpdate {
	for _, p := range u.Projects {
		if p.Project == name {
			return p
		}
	}
	return ProjectUpdate{}
}

func icContainerOf(u ImageUpdates, name string) ContainerUpdate {
	for _, c := range u.Containers {
		if c.Name == name {
			return c
		}
	}
	return ContainerUpdate{}
}

func icLabels(project string) map[string]string {
	return map[string]string{projectLabelName: project, projectLabelDir: "/srv/" + project, projectLabelFiles: "/srv/" + project + "/compose.yaml",
		serviceLabel: "cache"}
}

// icBuilt puts the image that the client's recording of a local build under
// the containerd store describes on the host.
func icBuilt(t *testing.T, h *dkHost) {
	t.Helper()
	b, err := os.ReadFile("../../platform/dockerapi/testdata/image-inspect-1.53-built.json")
	if err != nil {
		t.Fatal(err)
	}
	var img dockerapi.ImageInspect
	if err := json.Unmarshal(b, &img); err != nil {
		t.Fatal(err)
	}
	h.docker.putImage(dockerapi.ImageSummary{ID: img.ID, RepoTags: img.RepoTags, RepoDigests: img.RepoDigests})
	h.docker.identity[img.ID] = img.Identity
}

func icCheck(t *testing.T, h *dkHost, k dk, input string) ImageUpdates {
	t.Helper()
	raw, err := rdRead(t, k.imagesCheck(), h, input)
	if err != nil {
		t.Fatalf("docker.images.check: %v", err)
	}
	var out ImageUpdates
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func icUpdates(t *testing.T, h *dkHost, k dk) ImageUpdates {
	t.Helper()
	raw, err := rdRead(t, k.imagesUpdates(), h, `{}`)
	if err != nil {
		t.Fatalf("docker.images.updates: %v", err)
	}
	var out ImageUpdates
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func icRef(t *testing.T, u ImageUpdates, ref string) ImageReference {
	t.Helper()
	for _, r := range u.References {
		if r.Ref == ref {
			return r
		}
	}
	t.Fatalf("no reference %s in %+v", ref, u.References)
	return ImageReference{}
}

func icRegistryCalls(h *dkHost) int {
	n := 0
	for _, c := range h.docker.calls() {
		if c == "DistributionInspect" {
			n++
		}
	}
	return n
}

// icStatuses puts one container per status of spec 5 on the host.
func icStatuses(t *testing.T, h *dkHost) {
	t.Helper()
	icContainer(h, "pinned", "app@"+icDigest('a'), nil)
	icBuilt(t, h)
	icContainer(h, "built", "built:1", nil)
	for i, ref := range []string{"ghcr.io/acme/private:1", "ghcr.io/acme/denied:1", "ghcr.io/acme/gone:1", "ghcr.io/acme/busy:1", "ghcr.io/acme/far:1"} {
		icImage(h, ref, icDigest(byte('4'+i)), "")
		icContainer(h, strings.Split(strings.TrimPrefix(ref, "ghcr.io/acme/"), ":")[0], ref, nil)
	}
	h.docker.regErr["ghcr.io/acme/private:1"] = &dockerapi.RegistryError{Status: 401}
	h.docker.regErr["ghcr.io/acme/denied:1"] = &dockerapi.RegistryError{Status: 403}
	h.docker.regErr["ghcr.io/acme/busy:1"] = &dockerapi.RegistryError{Status: 429}
	h.docker.regErr["ghcr.io/acme/far:1"] = errors.New("dial tcp 203.0.113.9:443: connect: connection refused")
	icImage(h, "nginx:1.27", icDigest('d'), icDigest('d'))
	icContainer(h, "web", "nginx:1.27", nil, icStopped)
	icImage(h, "redis:7", icDigest('e'), icDigest('f'))
	icContainer(h, "cache-1", "redis:7", nil)
	icContainer(h, "cache-2", "docker.io/library/redis:7", nil)
}

func TestCheckStatuses(t *testing.T) {
	h, k := icHost(t)
	icStatuses(t, h)
	// A recorded project with no container is checked through its
	// resolved configuration.
	p := ccProject(t, h, "shop")
	ccConfig(h, p, p.Profiles, `{"name":"shop","services":{"web":{"image":"caddy:2"},"job":{"build":{"context":"/srv/shop"}}}}`)
	icImage(h, "caddy:2", icDigest('g'), icDigest('g'))
	icImage(h, "pgsty/minio:RELEASE.2026-08-04T00-00-00Z", icDigest('h'), icDigest('i'))
	icContainer(h, "minio", "pgsty/minio:RELEASE.2026-08-04T00-00-00Z", nil)

	u := icCheck(t, h, k, `{}`)
	want := map[string][2]string{
		"app@" + icDigest('a'):   {"pinned", ""},
		"built:1":                {"local", ""},
		"ghcr.io/acme/private:1": {"unknown", "needs registry sign-in"},
		"ghcr.io/acme/denied:1":  {"unknown", "needs registry sign-in"},
		"ghcr.io/acme/gone:1":    {"unknown", "not found"},
		"ghcr.io/acme/busy:1":    {"unknown", "rate limited"},
		"ghcr.io/acme/far:1":     {"unknown", "unreachable"},
		"nginx:1.27":             {"current", ""},
		"redis:7":                {"update_available", ""},
		"caddy:2":                {"current", ""},
		"pgsty/minio:RELEASE.2026-08-04T00-00-00Z": {"update_available", ""},
	}
	if len(u.References) != len(want) {
		t.Errorf("%d references, want %d: %+v", len(u.References), len(want), u.References)
	}
	for ref, w := range want {
		r := icRef(t, u, ref)
		if r.Status != w[0] || r.Reason != w[1] {
			t.Errorf("%s: %s %q, want %s %q", ref, r.Status, r.Reason, w[0], w[1])
		}
	}
	now := h.clock.Now()
	if r := icRef(t, u, "ghcr.io/acme/busy:1"); r.RetryAfter != checkTime(now.Add(6*time.Hour)) {
		t.Errorf("rate limited: retry after %q, want 6 h later", r.RetryAfter)
	}
	redis := icRef(t, u, "redis:7")
	if redis.LocalDigest != icDigest('e') || redis.RegistryDigest != icDigest('f') || !slices.Equal(redis.Containers, []string{"cache-1", "cache-2"}) {
		t.Errorf("redis:7 = %+v, want both containers under one reference", redis)
	}
	if caddy := icRef(t, u, "caddy:2"); !slices.Equal(caddy.Projects, []string{"shop"}) || len(caddy.Containers) != 0 {
		t.Errorf("caddy:2 = %+v, want the project shop and no container", caddy)
	}
	if web := icRef(t, u, "nginx:1.27"); !slices.Equal(web.Containers, []string{"web"}) {
		t.Errorf("the stopped container's reference = %+v", web)
	}
	// Nine references ask the registry, each once; pinned and local ones never.
	if n := icRegistryCalls(h); n != 9 {
		t.Errorf("%d registry requests, want 9", n)
	}
	if u.CheckedAt != checkTime(now) {
		t.Errorf("checkedAt %q, want %q", u.CheckedAt, checkTime(now))
	}
	if got := icUpdates(t, h, k); !jsonEqual(t, got, u) {
		t.Errorf("docker.images.updates differs from the check's answer:\n%+v\n%+v", got, u)
	}
}

func TestCheckClassicStore(t *testing.T) {
	h, k := icHost(t)
	h.docker.store = [][2]string{{"Backing Filesystem", "extfs"}}
	// Under the classic store the image ID is not the registry digest.
	h.docker.putImage(dockerapi.ImageSummary{ID: icDigest('1'), RepoTags: []string{"nginx:1.27"}, RepoDigests: []string{"nginx@" + icDigest('2')}})
	h.docker.registry["nginx:1.27"] = dockerapi.Descriptor{Digest: icDigest('2')}
	icContainer(h, "web", "nginx:1.27", nil)
	if r := icRef(t, icCheck(t, h, k, `{}`), "nginx:1.27"); r.Status != "current" || r.LocalDigest != icDigest('2') {
		t.Errorf("classic store: %+v, want current with the RepoDigests digest", r)
	}
}

func TestCheckRateLimit(t *testing.T) {
	h, k := icHost(t)
	icStatuses(t, h)
	icCheck(t, h, k, `{}`)
	asked := icRegistryCalls(h)

	h.clock.Advance(time.Hour)
	icCheck(t, h, k, `{}`)
	if n := icRegistryCalls(h) - asked; n != 0 {
		t.Errorf("a check an hour later made %d registry requests, want none", n)
	}
	h.clock.Advance(5 * time.Hour)
	icCheck(t, h, k, `{}`)
	if n := icRegistryCalls(h) - asked; n != 1 {
		t.Errorf("6 h after a rate limit: %d registry requests, want the rate-limited one", n)
	}
	asked = icRegistryCalls(h)
	u := icCheck(t, h, k, `{"force":true}`)
	if n := icRegistryCalls(h) - asked; n != 7 {
		t.Errorf("Check now made %d registry requests, want every one (7)", n)
	}
	if r := icRef(t, u, "redis:7"); r.CheckedAt != checkTime(h.clock.Now()) {
		t.Errorf("Check now: redis:7 checked at %s", r.CheckedAt)
	}
	for day := range 2 {
		asked = icRegistryCalls(h)
		h.clock.Advance(24*time.Hour - 10*time.Second)
		icCheck(t, h, k, `{}`)
		if n := icRegistryCalls(h) - asked; n != 7 {
			t.Errorf("daily check %d, 10 s earlier in the day: %d registry requests, want 7", day+1, n)
		}
	}

	def := k.imagesCheck()
	if def.Spec.Class != core.ClassRead || !def.Spec.Refreshes || def.Spec.MinScope != core.ScopeOperate ||
		def.Spec.ApplyTimeout != 5*time.Minute || len(def.Spec.LockKeys) != 0 || def.Spec.LockKeysFor != nil {
		t.Errorf("docker.images.check spec = %+v, want a refreshing operate read of 5 min with no lock key", def.Spec)
	}
	var changes int
	if err := h.db.Read().QueryRow(`SELECT count(*) FROM core_changes`).Scan(&changes); err != nil || changes != 0 {
		t.Errorf("%d change records (%v), want none", changes, err)
	}
}

// endingDocker ends the caller's context when it is asked for ref's digest, as a
// check that is cut off or runs out of time in the middle.
type endingDocker struct {
	dockerAPI
	ref string
	end context.CancelFunc
}

func (d endingDocker) DistributionInspect(ctx context.Context, ref string, auth dockerapi.RegistryAuth) (dockerapi.Descriptor, error) {
	if ref == d.ref {
		d.end()
	}
	if ctx.Err() != nil {
		return dockerapi.Descriptor{}, ctx.Err()
	}
	return d.dockerAPI.DistributionInspect(ctx, ref, auth)
}

// A check that ends in the middle is not recorded as one that was made. What it
// asked for by then is kept.
func TestCheckCutOffIsNoCheck(t *testing.T) {
	h, k := icHost(t)
	for _, ref := range []string{"a:1", "b:1", "c:1"} {
		icImage(h, ref, icDigest(ref[0]), icDigest(ref[0]))
		icContainer(h, ref[:1], ref, nil)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	whole := k.d.docker
	k.d.docker = endingDocker{whole, "b:1", cancel}
	if raw, err := k.imagesCheck().Handler.Read(ctx, h.env(""), json.RawMessage(`{}`)); !errors.Is(err, context.Canceled) {
		t.Errorf("a check that was cut off answered %s, %v; want its context's error", raw, err)
	}
	k.d.docker = whole
	if u := icUpdates(t, h, k); u.CheckedAt != "" || len(u.References) != 1 || u.References[0].Ref != "a:1" {
		t.Errorf("after a check that was cut off: checked at %q with %+v; want no check, and what it asked for", u.CheckedAt, u.References)
	}
	asked := icRegistryCalls(h)
	if u := icCheck(t, h, k, `{}`); u.CheckedAt == "" || len(u.References) != 3 || icRegistryCalls(h) != asked+2 {
		t.Errorf("the next check: checked at %q with %d references and %d registry calls; want the other two asked for", u.CheckedAt, len(u.References), icRegistryCalls(h)-asked)
	}
}

func TestCheckForgetsReferencesNoLongerUsed(t *testing.T) {
	h, k := icHost(t)
	icImage(h, "nginx:1.27", icDigest('d'), icDigest('d'))
	icContainer(h, "web", "nginx:1.27", nil)
	icCheck(t, h, k, `{}`)
	if err := h.docker.RemoveContainer(context.Background(), dkID("web"), dockerapi.RemoveContainerOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	if u := icCheck(t, h, k, `{}`); len(u.References) != 0 {
		t.Errorf("references %+v, want none", u.References)
	}
}

// A registry refuses an image that it does not have, and the Compose files tell that a
// project builds it.
func TestCheckKnowsWhatAProjectBuildsUnderAName(t *testing.T) {
	h, k := icHost(t)
	icImage(h, "infra:1", icDigest('d'), "")
	icContainer(h, "shop-cache-1", "infra:1", icLabels("shop"))
	icContainer(h, "alone", "infra:1", nil)
	look := func(service string) ImageReference {
		t.Helper()
		h.files["/srv/shop/compose.yaml"] = dkFile{Mode: 0o644, Data: []byte("services: {cache: " + service + "}\n")}
		return icRef(t, icCheck(t, h, k, `{"force":true}`), "infra:1")
	}
	if r := look("{image: infra:1}"); r.Status != imagecheck.Unknown || r.Reason != imagecheck.ReasonNotFound {
		t.Errorf("an image that no registry has: %+v, want unknown", r)
	}
	if r := look("{build: ., image: infra:1}"); r.Status != imagecheck.Local || r.Reason != "" {
		t.Errorf("the same built by a project: %+v, want local", r)
	}
	// It is pushed to a registry as well.
	icImage(h, "infra:1", icDigest('d'), icDigest('e'))
	if r := look("{build: ., image: infra:1}"); r.Status != imagecheck.UpdateAvailable {
		t.Errorf("a built image that a registry has too: %+v, want its answer", r)
	}
}

// Under the containerd store an older Engine says of an image that the host built
// what it says of a pulled one. The Compose files tell that a project builds it.
func TestCheckKnowsWhatAProjectBuilds(t *testing.T) {
	h, k := icHost(t)
	icImage(h, "shop-cache:latest", icDigest('d'), "")
	icContainer(h, "shop-cache-1", "shop-cache", icLabels("shop"))
	compose := func(service string) {
		h.files["/srv/shop/compose.yaml"] = dkFile{Mode: 0o644, Data: []byte("services: {cache: " + service + "}\n")}
	}
	const ref = "shop-cache:latest"
	compose("{image: shop-cache}")
	if r := icRef(t, icCheck(t, h, k, `{"force":true}`), ref); r.Status != imagecheck.Unknown {
		t.Fatalf("an image that only looks pulled: %+v", r)
	}
	compose("{build: .}")
	asked := icRegistryCalls(h)
	u := icCheck(t, h, k, `{"force":true}`)
	if r, c := icRef(t, u, ref), icContainerOf(u, "shop-cache-1"); r.Status != imagecheck.Local || r.Reason != "" || c.Status != imagecheck.Local || icRegistryCalls(h) != asked {
		t.Errorf("an image that the project builds: %+v, container %+v, want local without asking a registry", r, c)
	}
	h.files["/srv/shop/compose.yaml"] = dkFile{Mode: 0o644, Data: []byte("services: {cache: {build: .}}\n---\n{")}
	if r := icRef(t, icCheck(t, h, k, `{"force":true}`), ref); r.Status == imagecheck.Local {
		t.Errorf("an image of files that are not all YAML: %+v, want it checked", r)
	}
	delete(h.files, "/srv/shop/compose.yaml")
	if r := icRef(t, icCheck(t, h, k, `{"force":true}`), ref); r.Status == imagecheck.Local {
		t.Errorf("an image of files that cannot be read: %+v, want it checked", r)
	}
	compose("{build: .}")
	// The file that cannot be read may give the service an image.
	labels := icLabels("shop")
	labels[projectLabelFiles] += ",/srv/shop/gone.yaml"
	icContainer(h, "shop-cache-1", "shop-cache", labels)
	if r := icRef(t, icCheck(t, h, k, `{"force":true}`), ref); r.Status == imagecheck.Local {
		t.Errorf("an image of files of which one cannot be read: %+v, want it checked", r)
	}
	// The service had an image when this container was made.
	icImage(h, "redis:7", icDigest('e'), icDigest('f'))
	icContainer(h, "shop-cache-1", "redis:7", icLabels("shop"))
	if r := icRef(t, icCheck(t, h, k, `{"force":true}`), "redis:7"); r.Status == imagecheck.Local {
		t.Errorf("a registry's image of a service that is built now: %+v, want it checked", r)
	}
	icContainer(h, "shop-cache-1", "shop-cache", icLabels("shop"))
	icContainer(h, "alone", "shop-cache", nil)
	if r := icRef(t, icCheck(t, h, k, `{"force":true}`), ref); r.Status == imagecheck.Local {
		t.Errorf("an image that a container outside the project uses too: %+v, want it checked", r)
	}
}

func TestStandaloneReportOnly(t *testing.T) {
	h, k := icHost(t)
	icImage(h, "redis:7", icDigest('e'), icDigest('f'))
	icContainer(h, "solo", "redis:7", nil)
	icImage(h, "postgres:17-alpine", icDigest('1'), icDigest('2'))
	icContainer(h, "darkpanel-db-pg1", "postgres:17-alpine", map[string]string{
		projectLabelName: "darkpanel-db-pg1", projectLabelDir: "/var/lib/darkpanel-data/databases/pg1",
		projectLabelFiles: "/var/lib/darkpanel-data/databases/pg1/compose.yaml", core.LabelModule: "databases",
	})
	icImage(h, "caddy:2", icDigest('3'), icDigest('3'))
	icContainer(h, "shop-web-1", "caddy:2", map[string]string{
		projectLabelName: "shop", projectLabelDir: "/var/lib/darkpanel-data/stacks/shop/repo",
		projectLabelFiles: "/var/lib/darkpanel-data/stacks/shop/repo/compose.yaml",
	})

	if u := icUpdates(t, h, k); u.CheckedAt != "" || len(u.References) != 0 || u.Containers[0].Status != "" {
		t.Errorf("before any check: %+v, want no check time and no status", u)
	}
	icCheck(t, h, k, `{}`)
	u := icUpdates(t, h, k)
	byName := map[string]ContainerUpdate{}
	for _, c := range u.Containers {
		byName[c.Name] = c
	}
	if c := byName["solo"]; c.Status != "update_available" || !c.Update || c.Updatable || c.Project != "" {
		t.Errorf("standalone container = %+v, want its update reported and updatable false", c)
	}
	if c := byName["darkpanel-db-pg1"]; c.Status != "update_available" || !c.Update || !c.Updatable || c.Project != "darkpanel-db-pg1" {
		t.Errorf("database container = %+v", c)
	}
	if c := byName["shop-web-1"]; c.Status != "current" || c.Update || !c.Updatable {
		t.Errorf("stack container = %+v", c)
	}
	var got []string
	for _, p := range u.Projects {
		got = append(got, fmt.Sprintf("%s %s %t", p.Project, p.Owner, p.UpdateAvailable))
	}
	if want := []string{"darkpanel-db-pg1 databases true", "shop stacks false"}; !slices.Equal(got, want) {
		t.Errorf("projects %v, want %v", got, want)
	}
}

func jsonEqual(t *testing.T, a, b any) bool {
	t.Helper()
	x, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	y, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	return string(x) == string(y)
}

func TestUpdatesAutoFields(t *testing.T) {
	ctx := context.Background()
	h, k := icHost(t) // the clock reads 12:00 UTC
	shop := icLabels("shop")
	icImage(h, "redis:7", icDigest('e'), icDigest('f'))
	icContainer(h, "shop-cache-1", "redis:7", shop)
	icImage(h, "caddy:2", icDigest('g'), icDigest('a'))
	icContainer(h, "shop-web-1", "caddy:2", shop)
	icImage(h, "nginx:1.27", icDigest('d'), icDigest('d'))
	icContainer(h, "blog-web-1", "nginx:1.27", map[string]string{projectLabelName: "blog",
		projectLabelDir: "/var/lib/darkpanel-data/stacks/blog/repo", projectLabelFiles: "/var/lib/darkpanel-data/stacks/blog/repo/compose.yaml"})
	icImage(h, "postgres:17-alpine", icDigest('1'), icDigest('2'))
	icContainer(h, "darkpanel-db-pg1", "postgres:17-alpine", map[string]string{projectLabelName: "darkpanel-db-pg1",
		projectLabelDir: "/var/lib/darkpanel-data/databases/pg1", projectLabelFiles: "/var/lib/darkpanel-data/databases/pg1/compose.yaml"})
	if err := h.db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO databases_instances (name, engine, major, super_password_ct, auto_update_start, auto_update_end, created_at)
			VALUES ('pg1', 'postgres', '17', x'00', '11:00', '13:00', '2026-10-01T00:00:00Z')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"shop", "blog"} {
		if err := autoupdate.SetWindow(ctx, h.db, p, autoupdate.Window{Start: "11:30", End: "12:30"}); err != nil {
			t.Fatal(err)
		}
	}
	pgDigest := icDigest('2')
	if err := autoupdate.RecordAttempt(ctx, h.db, autoupdate.Attempt{Project: "darkpanel-db-pg1", Digest: pgDigest, ChangeID: "c9",
		Result: autoupdate.Failed, Code: "docker.image_gone", At: "2026-10-30T11:05:00Z"}); err != nil {
		t.Fatal(err)
	}
	icCheck(t, h, k, `{}`)

	projects := func() map[string]ProjectUpdate {
		out := map[string]ProjectUpdate{}
		for _, p := range icUpdates(t, h, k).Projects {
			out[p.Project] = p
		}
		return out
	}
	got := projects()
	shopDigest := icDigest('a') + "," + icDigest('f')
	if p := got["shop"]; p.Owner != "docker" || p.Target != "shop" || !p.WindowOpen || p.Digest != shopDigest || !p.UpdateDue || p.LastAttempt != nil {
		t.Errorf("shop = %+v, want an update due for %s", p, shopDigest)
	}
	if p := got["blog"]; p.Owner != "stacks" || p.Target != "blog" || !p.WindowOpen || p.Digest != "" || p.UpdateDue {
		t.Errorf("blog = %+v, want an open window and nothing due", p)
	}
	pg := got["darkpanel-db-pg1"]
	if pg.Owner != "databases" || pg.Target != "pg1" || !pg.WindowOpen || pg.Digest != pgDigest || pg.UpdateDue {
		t.Errorf("darkpanel-db-pg1 = %+v, want its window from the instance and nothing due, the digest attempted", pg)
	}
	if a := pg.LastAttempt; a == nil || a.ChangeID != "c9" || a.Result != "failed" || a.Code != "docker.image_gone" {
		t.Errorf("darkpanel-db-pg1's last attempt = %+v", a)
	}

	if err := autoupdate.RecordAttempt(ctx, h.db, autoupdate.Attempt{Project: "shop", Digest: shopDigest, Result: autoupdate.Succeeded}); err != nil {
		t.Fatal(err)
	}
	if p := projects()["shop"]; p.UpdateDue {
		t.Errorf("shop after an attempt for its digest: %+v", p)
	}
	if p := got["shop"]; p.WindowStart != "11:30" || p.WindowEnd != "12:30" || pg.WindowStart != "11:00" || pg.WindowEnd != "13:00" {
		t.Errorf("windows of shop %s-%s and pg1 %s-%s, want 11:30-12:30 and the instance's 11:00-13:00", p.WindowStart, p.WindowEnd, pg.WindowStart, pg.WindowEnd)
	}
	if err := h.db.Write(ctx, func(tx *sql.Tx) error { return autoupdate.Forget(ctx, tx, "shop") }); err != nil {
		t.Fatal(err)
	}
	if p := projects()["shop"]; p.WindowStart != "" || p.WindowEnd != "" || p.WindowOpen {
		t.Errorf("shop without a window: %+v, want both times empty", p)
	}
	if err := autoupdate.SetWindow(ctx, h.db, "shop", autoupdate.Window{Start: "11:30", End: "12:30"}); err != nil {
		t.Fatal(err)
	}
	h.clock.Advance(31 * time.Minute)
	if p := projects()["shop"]; p.WindowOpen || p.UpdateDue {
		t.Errorf("shop at 12:31: %+v, want the window closed and nothing due", p)
	}
}

// The controller asks for each update that is due at every tick, and keeps a
// row for each plan it is given. No update is due while a change, a backup run
// or an update of the agent holds a lock it would take, which can take hours.
func TestNoUpdateIsDueWhileItsProjectIsHeld(t *testing.T) {
	ctx := context.Background()
	h, k := icHost(t) // the clock reads 12:00 UTC
	dirs := map[string]string{"shop": "/srv/shop", "blog": "/var/lib/darkpanel-data/stacks/blog/repo", "darkpanel-db-pg1": "/var/lib/darkpanel-data/databases/pg1"}
	for name, dir := range dirs {
		icImage(h, name+":1", icDigest('1'), icDigest('2'))
		icContainer(h, name+"-app-1", name+":1", map[string]string{projectLabelName: name, projectLabelDir: dir, projectLabelFiles: dir + "/compose.yaml", serviceLabel: "app"})
		if err := autoupdate.SetWindow(ctx, h.db, name, autoupdate.Window{Start: "11:30", End: "12:30"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO databases_instances (name, engine, major, super_password_ct, auto_update_start, auto_update_end, created_at)
			VALUES ('pg1', 'postgres', '17', x'00', '11:30', '12:30', '2026-10-01T00:00:00Z')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	icCheck(t, h, k, `{}`)
	due := func() []string {
		t.Helper()
		var out []string
		for _, p := range icUpdates(t, h, k).Projects {
			if !p.WindowOpen || p.Digest != icDigest('2') {
				t.Errorf("%+v, want its window open and an update available", p)
			}
			if p.UpdateDue {
				out = append(out, p.Project)
			}
		}
		return out
	}
	all := []string{"blog", "darkpanel-db-pg1", "shop"}
	for _, c := range []struct {
		key  string
		want []string
	}{
		{"compose:shop", []string{"blog", "darkpanel-db-pg1"}},
		{"compose:blog", []string{"darkpanel-db-pg1", "shop"}},
		{"compose:darkpanel-db-pg1", []string{"blog", "shop"}},
		{"stacks:blog", []string{"darkpanel-db-pg1", "shop"}},
		{"stacks:shop", all},
		{lockKey, []string{"blog", "darkpanel-db-pg1"}},
		{lifecycle.ReserveAll, nil},
		{"compose:other", all},
	} {
		if _, err := h.db.Writer().Exec("INSERT INTO core_locks (key, owner) VALUES (?, 'other')", c.key); err != nil {
			t.Fatal(err)
		}
		if got := due(); !slices.Equal(got, c.want) {
			t.Errorf("while %s is held the updates of %v are due, want %v", c.key, got, c.want)
		}
		if _, err := h.db.Writer().Exec("DELETE FROM core_locks"); err != nil {
			t.Fatal(err)
		}
	}
	if got := due(); !slices.Equal(got, all) {
		t.Errorf("with every lock free the updates of %v are due, want %v", got, all)
	}
}

// icMoveTag has ref tag the image id alone, as a pull or a re-tag does.
func icMoveTag(t *testing.T, h *dkHost, ref, id string) {
	t.Helper()
	repo, tag, _ := strings.Cut(ref, ":")
	if err := h.docker.TagImage(context.Background(), id, repo, tag); err != nil {
		t.Fatal(err)
	}
}

// TestUpdatesFollowTheContainers: projects a and b share redis:7. What a
// container runs decides whether it is current, whatever the tag names, and
// an update and its undo show at once.
// An image that an update replaced is still known after a later check, so
// the undo that runs it again shows the update at once.
func TestUndoAfterACheckShowsTheUpdate(t *testing.T) {
	h, k := icHost(t)
	h.docker.store = icContainerd
	put := func(c byte, tags ...string) {
		h.docker.putImage(dockerapi.ImageSummary{ID: icDigest(c), RepoTags: tags, RepoDigests: []string{"redis@" + icDigest(c)}})
	}
	put('1', "redis:7")
	h.docker.registry["redis:7"] = dockerapi.Descriptor{Digest: icDigest('2')}
	icContainer(h, "a-cache-1", "redis:7", icLabels("a"))
	icCheck(t, h, k, `{}`)
	put('2')
	icMoveTag(t, h, "redis:7", icDigest('2'))
	icRun(t, h, "a-cache-1", icDigest('2'))
	icCheck(t, h, k, `{"force":true}`)
	answer := h.docker.registry["redis:7"]
	delete(h.docker.registry, "redis:7")
	icCheck(t, h, k, `{"force":true}`)
	h.docker.registry["redis:7"] = answer
	icCheck(t, h, k, `{"force":true}`)
	if c := icContainerOf(icUpdates(t, h, k), "a-cache-1"); c.Status != "current" {
		t.Fatalf("after the update: %+v, want current", c)
	}
	icMoveTag(t, h, "redis:7", icDigest('1'))
	icRun(t, h, "a-cache-1", icDigest('1'))
	u := icUpdates(t, h, k)
	if c, p := icContainerOf(u, "a-cache-1"), icProject(u, "a"); c.Status != "update_available" || !p.UpdateAvailable {
		t.Errorf("after the undo: container %+v, project %+v; want the update shown without a new check", c, p)
	}
}

func TestUpdatesFollowTheContainers(t *testing.T) {
	for name, store := range map[string][][2]string{"containerd": icContainerd, "classic": {{"Backing Filesystem", "extfs"}}} {
		t.Run(name, func(t *testing.T) {
			h, k := icHost(t)
			h.docker.store = store
			// id is the image of a registry digest: the same under containerd.
			id := func(c byte) string {
				if name == "containerd" {
					return icDigest(c)
				}
				return "sha256:1d" + strings.Repeat(string(c), 62)
			}
			put := func(c byte, tags ...string) {
				h.docker.putImage(dockerapi.ImageSummary{ID: id(c), RepoTags: tags, RepoDigests: []string{"redis@" + icDigest(c)}})
			}
			want := func(step string, ref, a, b bool) {
				t.Helper()
				u := icUpdates(t, h, k)
				status := map[bool]string{true: "update_available", false: "current"}
				if r := icRef(t, u, "redis:7"); r.Status != status[ref] {
					t.Errorf("%s: redis:7 = %+v, want %s", step, r, status[ref])
				}
				for p, outdated := range map[string]bool{"a": a, "b": b} {
					c, pu := icContainerOf(u, p+"-cache-1"), icProject(u, p)
					if c.Status != status[outdated] || c.Update != outdated {
						t.Errorf("%s: %s's container = %+v, want %s", step, p, c, status[outdated])
					}
					if pu.UpdateAvailable != outdated || (pu.Digest != "") != outdated || pu.UpdateDue != outdated {
						t.Errorf("%s: project %s = %+v, want an update due: %t", step, p, pu, outdated)
					}
				}
			}

			put('1', "redis:7")
			h.docker.registry["redis:7"] = dockerapi.Descriptor{Digest: icDigest('2')}
			for _, p := range []string{"a", "b"} {
				icContainer(h, p+"-cache-1", "redis:7", icLabels(p))
			}
			icCheck(t, h, k, `{}`)
			for _, p := range []string{"a", "b"} {
				if err := autoupdate.SetWindow(context.Background(), h.db, p, autoupdate.Window{Start: "11:30", End: "12:30"}); err != nil {
					t.Fatal(err)
				}
			}
			want("before the update", true, true, true)

			put('2')
			icMoveTag(t, h, "redis:7", id('2'))
			icRun(t, h, "a-cache-1", id('2'))
			want("a updated", true, false, true)
			if r := icRef(t, icUpdates(t, h, k), "redis:7"); r.LocalDigest != icDigest('1') || r.RegistryDigest != icDigest('2') {
				t.Errorf("a updated: redis:7 = %+v, want the digest b's container runs beside the registry's", r)
			}
			icCheck(t, h, k, `{"force":true}`)
			want("a updated, then checked", true, false, true)
			icRun(t, h, "b-cache-1", id('2'))
			want("both updated", false, false, false)

			icMoveTag(t, h, "redis:7", id('1'))
			icRun(t, h, "a-cache-1", id('1'))
			want("a undone", true, true, false)
			icCheck(t, h, k, `{"force":true}`)
			want("a undone, then checked", true, true, false)

			// The registry moved on between the check and the pull.
			put('3')
			icMoveTag(t, h, "redis:7", id('3'))
			icRun(t, h, "a-cache-1", id('3'))
			want("a updated past the last check", false, false, false)
			h.docker.registry["redis:7"] = dockerapi.Descriptor{Digest: icDigest('3')}
			icCheck(t, h, k, `{"force":true}`)
			want("a updated past the last check, then checked", true, false, true)

			// The image is deleted under b's container.
			h.docker.mu.Lock()
			delete(h.docker.images, id('2'))
			h.docker.mu.Unlock()
			want("b's image deleted", true, false, true)
		})
	}
}

func TestUpdatesOfAProjectWithoutContainers(t *testing.T) {
	h, k := icHost(t)
	icImage(h, "redis:7", icDigest('1'), icDigest('2'))
	icContainer(h, "a-cache-1", "redis:7", icLabels("a"))
	p := ccProject(t, h, "shop")
	ccConfig(h, p, p.Profiles, `{"name":"shop","services":{"cache":{"image":"redis:7"}}}`)
	if u := icCheck(t, h, k, `{}`); !icProject(u, "shop").UpdateAvailable {
		t.Errorf("shop = %+v, want the update its tag has", icProject(u, "shop"))
	}
	// a's update moves the tag that shop starts from.
	h.docker.putImage(dockerapi.ImageSummary{ID: icDigest('2'), RepoDigests: []string{"redis@" + icDigest('2')}})
	icMoveTag(t, h, "redis:7", icDigest('2'))
	icRun(t, h, "a-cache-1", icDigest('2'))
	u := icUpdates(t, h, k)
	if icProject(u, "shop").UpdateAvailable || icRef(t, u, "redis:7").Status != "current" {
		t.Errorf("after the tag moved: shop %+v, redis:7 %+v; want both current", icProject(u, "shop"), icRef(t, u, "redis:7"))
	}
}

// An update recreates no container of `docker compose run`, so one left on
// an old image does not make its project outdated for good.
func TestUpdatesLeaveOneOffRunsOut(t *testing.T) {
	h, k := icHost(t)
	icImage(h, "redis:7", icDigest('1'), icDigest('2'))
	icContainer(h, "shop-cache-1", "redis:7", icLabels("shop"))
	run := icLabels("shop")
	run[oneOffLabel] = "True"
	icContainer(h, "shop-cache-run-1", "redis:7", run)
	icCheck(t, h, k, `{}`)
	icRun(t, h, "shop-cache-1", icDigest('2'))
	u := icUpdates(t, h, k)
	if p := icProject(u, "shop"); p.UpdateAvailable || p.Digest != "" {
		t.Errorf("shop = %+v, want nothing to update", p)
	}
	if c := icContainerOf(u, "shop-cache-run-1"); !c.Update || c.Updatable {
		t.Errorf("the one-off run = %+v, want its update reported and updatable false", c)
	}
}

// An update leaves a service that does not run as it is, so neither its project
// nor its window waits for it. A job that a service which runs waits for is
// updated with that. The owner of a stack updates all of it.
func TestUpdatesLeaveOutWhatDoesNotRun(t *testing.T) {
	ctx := context.Background()
	h, k := icHost(t)
	icImage(h, "redis:7", icDigest('1'), icDigest('2'))
	icImage(h, "nginx:1.27", icDigest('3'), icDigest('3'))
	put := func(project, service, ref, dependsOn string, opts ...func(*dockerapi.ContainerJSON)) {
		l := icLabels(project)
		l[serviceLabel], l[dependsLabel] = service, dependsOn
		if project == "blog" {
			l[projectLabelDir] = "/var/lib/darkpanel-data/stacks/blog/repo"
			l[projectLabelFiles] = l[projectLabelDir] + "/compose.yaml"
		}
		icContainer(h, project+"-"+service+"-1", ref, l, opts...)
	}
	put("jobs", "web", "nginx:1.27", "migrate:service_completed_successfully:false,seed:service_started:false")
	put("jobs", "migrate", "redis:7", "", icStopped)
	put("jobs", "seed", "redis:7", "", icStopped)
	put("part", "web", "nginx:1.27", "")
	put("part", "worker", "redis:7", "", icStopped)
	put("idle", "web", "redis:7", "", icStopped)
	put("loop", "web", "redis:7", "", func(c *dockerapi.ContainerJSON) { c.State.Status, c.State.Restarting = "restarting", true })
	put("held", "web", "redis:7", "", func(c *dockerapi.ContainerJSON) { c.State.Status, c.State.Paused = "paused", true })
	put("blog", "worker", "redis:7", "", icStopped)
	put("kept", "web", "redis:7", "")
	h.files["/srv/kept/compose.yaml"] = dkFile{Mode: 0o644, Data: []byte("x-own: &own {pull_policy: never}\nservices:\n  web: {<<: *own, image: \"redis:7\"}\n")}
	put("side", "debug", "redis:7", "")
	h.files["/srv/side/compose.yaml"] = dkFile{Mode: 0o644, Data: []byte("services:\n  debug: {image: \"redis:7\", profiles: [debug]}\n")}
	p := ccProject(t, h, "gone")
	ccConfig(h, p, p.Profiles, `{"name":"gone","services":{"cache":{"image":"redis:7"}}}`)
	icCheck(t, h, k, `{}`)
	for _, name := range []string{"jobs", "part", "idle", "loop", "held", "blog", "gone", "kept", "side"} {
		if err := autoupdate.SetWindow(ctx, h.db, name, autoupdate.Window{Start: "11:30", End: "12:30"}); err != nil {
			t.Fatal(err)
		}
	}
	u := icUpdates(t, h, k)
	for name, want := range map[string][2]bool{ // has an update, and is due
		"jobs": {true, true}, "part": {false, false}, "idle": {false, false}, "loop": {true, true}, "held": {false, false}, "blog": {true, true},
		"kept": {false, false}, "side": {false, false},
		// A project without containers starts from the image that its tag names.
		"gone": {true, false},
	} {
		if p := icProject(u, name); p.UpdateAvailable != want[0] || (p.Digest != "") != want[0] || p.UpdateDue != want[1] {
			t.Errorf("project %s = %+v, want an update available and due %v", name, p, want)
		}
	}
	for name, updatable := range map[string]bool{"jobs-migrate-1": true, "jobs-seed-1": false, "part-worker-1": false, "idle-web-1": false,
		"loop-web-1": true, "held-web-1": false, "blog-worker-1": true, "kept-web-1": false, "side-debug-1": false} {
		if c := icContainerOf(u, name); !c.Update || c.Updatable != updatable {
			t.Errorf("container %s = %+v, want its update reported and updatable %t", name, c, updatable)
		}
	}
	if r := icRef(t, u, "redis:7"); r.Status != "update_available" || len(r.Containers) != 9 {
		t.Errorf("redis:7 = %+v, want an update available for the containers that do not run too", r)
	}
}

func TestCheckSkipsAReferenceTheEngineRefuses(t *testing.T) {
	h, k := icHost(t)
	for _, ref := range []string{"app:1", "odd:1", "odd:1..2", "zeta:1"} {
		icImage(h, ref, icDigest(ref[0]), icDigest(ref[0]))
		icContainer(h, strings.NewReplacer(":", "-", ".", "-").Replace(ref), ref, nil)
	}
	h.docker.imageErr["odd:1"] = &dockerapi.APIError{StatusCode: 400, Message: "invalid reference format"}
	h.docker.imageErr["odd:1..2"] = dockerapi.ErrInvalidReference
	u := icCheck(t, h, k, `{}`)
	var got []string
	for _, r := range u.References {
		got = append(got, r.Ref+" "+r.Status)
	}
	if want := []string{"app:1 current", "zeta:1 current"}; !slices.Equal(got, want) || u.CheckedAt == "" {
		t.Errorf("references %v checked at %q, want %v", got, u.CheckedAt, want)
	}
	icCheck(t, h, k, `{}`)
	if n := icRegistryCalls(h); n != 2 {
		t.Errorf("%d registry requests over two checks, want one per good reference", n)
	}
}

// An image the Engine cannot show is unknown for that reason, whether the check
// finds it or a later read does. The others are checked and shown as ever.
func TestAnImageTheEngineCannotShow(t *testing.T) {
	const unreadable = "unknown Docker cannot read the image"
	for name, store := range map[string][][2]string{"containerd": icContainerd, "classic": {{"Backing Filesystem", "extfs"}}} {
		t.Run(name, func(t *testing.T) {
			h, k := icHost(t)
			h.docker.store = store
			for _, ref := range []string{"app:1", "odd:1", "zeta:1", "idle:1"} {
				icImage(h, ref, icDigest(ref[0]), icDigest('f'))
				if ref != "idle:1" {
					icContainer(h, ref[:len(ref)-2], ref, icLabels(ref[:len(ref)-2]))
				}
			}
			p := ccProject(t, h, "shop")
			ccConfig(h, p, p.Profiles, `{"name":"shop","services":{"web":{"image":"idle:1"}}}`)
			want := func(step string, u ImageUpdates, states map[string]string) {
				t.Helper()
				for _, ref := range []string{"app:1", "odd:1", "zeta:1", "idle:1"} {
					r, state := icRef(t, u, ref), cmp.Or(states[ref], "update_available ")
					if r.Status+" "+r.Reason != state {
						t.Errorf("%s: %s is %s %q, want %q", step, ref, r.Status, r.Reason, state)
					}
					status, _, _ := strings.Cut(state, " ")
					if c := icContainerOf(u, ref[:len(ref)-2]); ref != "idle:1" && (c.Status != status || c.Update != (states[ref] == "")) {
						t.Errorf("%s: the container of %s is %+v, want %s", step, ref, c, status)
					}
				}
			}
			broken := &dockerapi.APIError{StatusCode: 500, Message: "content digest: not found"}
			h.docker.imageErr["odd:1"], h.docker.imageErr["idle:1"] = broken, broken
			u := icCheck(t, h, k, `{}`)
			want("a check", u, map[string]string{"odd:1": unreadable, "idle:1": unreadable})
			if u.CheckedAt == "" || icRegistryCalls(h) != 2 || icRef(t, u, "odd:1").CheckedAt != "" {
				t.Errorf("the check ended at %q after %d registry requests, with odd:1 checked at %q; want it done with the other two asked for",
					u.CheckedAt, icRegistryCalls(h), icRef(t, u, "odd:1").CheckedAt)
			}
			clear(h.docker.imageErr)
			h.clock.Advance(time.Hour)
			want("once they can be read", icCheck(t, h, k, `{}`), nil)

			// Another container of odd:1 runs the registry's image.
			h.docker.putImage(dockerapi.ImageSummary{ID: icDigest('f'), RepoDigests: []string{"odd@" + icDigest('f')}})
			icContainer(h, "a-odd", "odd:1", icLabels("odd"))
			icRun(t, h, "a-odd", icDigest('f'))
			// A read inspects a container's image under the classic store alone.
			h.docker.imageErr[icDigest('o')], h.docker.imageErr["idle:1"] = broken, broken
			states := map[string]string{"idle:1": unreadable}
			if name == "classic" {
				states["odd:1"] = unreadable
			}
			want("a read", icUpdates(t, h, k), states)
		})
	}
}

// So is a container the Engine cannot show, by its image's ID: which reference
// it was made from is not known.
func TestAContainerTheEngineCannotShow(t *testing.T) {
	h, k := icHost(t)
	icImage(h, "app:1", icDigest('a'), icDigest('f'))
	icImage(h, "odd:1", icDigest('0'), icDigest('f'))
	icContainer(h, "app", "app:1", icLabels("app"))
	icContainer(h, "odd", "odd:1", icLabels("odd"))
	want := func(step string, u ImageUpdates, readable bool) {
		t.Helper()
		if c := icContainerOf(u, "app"); u.CheckedAt == "" || c.Status != "update_available" || !icProject(u, "app").UpdateAvailable {
			t.Errorf("%s: checked at %q, the other container is %+v; want its update shown", step, u.CheckedAt, c)
		}
		c, p := icContainerOf(u, "odd"), icProject(u, "odd")
		if readable {
			if c.Ref != "odd:1" || c.Status != "update_available" || !p.UpdateAvailable || len(u.References) != 2 {
				t.Errorf("%s: %+v, %+v of %+v; want its update shown", step, c, p, u.References)
			}
			return
		}
		r := icRef(t, u, icDigest('0'))
		if c.Ref != r.Ref || c.Status != "unknown" || c.Update || p.UpdateAvailable || r.Status != "unknown" ||
			r.Reason != "Docker cannot read the container" || !slices.Equal(r.Containers, []string{"odd"}) || !slices.Equal(r.Projects, []string{"odd"}) {
			t.Errorf("%s: %+v of %+v, %+v; want both unknown, with the reason", step, c, r, p)
		}
	}
	id := dkID("odd")
	h.docker.inspectErr[id] = &dockerapi.APIError{StatusCode: 500, Message: "layer does not exist"}
	want("a check", icCheck(t, h, k, `{}`), false)
	delete(h.docker.inspectErr, id)
	want("a check once it can be read", icCheck(t, h, k, `{}`), true)
	h.docker.inspectErr[id] = &dockerapi.APIError{StatusCode: 500, Message: "layer does not exist"}
	want("a read", icUpdates(t, h, k), false)

	h.docker.inspectErr[id] = dockerapi.ErrUnavailable
	if _, err := rdRead(t, k.imagesCheck(), h, `{}`); err == nil {
		t.Error("a check of an Engine that went away succeeded")
	}
}

func TestCheckKeepsItsAnswersWhenTheEngineFails(t *testing.T) {
	h, k := icHost(t)
	for _, ref := range []string{"app:1", "odd:1", "zeta:1"} {
		icImage(h, ref, icDigest(ref[0]), icDigest(ref[0]))
		icContainer(h, strings.Replace(ref, ":", "-", 1), ref, nil)
	}
	h.docker.imageErr["odd:1"] = dockerapi.ErrUnavailable
	for range 3 {
		if _, err := rdRead(t, k.imagesCheck(), h, `{}`); err == nil {
			t.Fatal("a check of a failing Engine succeeded")
		}
	}
	if n := icRegistryCalls(h); n != 2 {
		t.Errorf("%d registry requests over three failed checks, want one per reference the Engine showed", n)
	}
	delete(h.docker.imageErr, "odd:1")
	if u := icUpdates(t, h, k); u.CheckedAt != "" || len(u.References) != 2 {
		t.Errorf("after failed checks: %+v, want their two answers and no check time", u)
	}
	if u := icCheck(t, h, k, `{}`); len(u.References) != 3 || icRegistryCalls(h) != 3 {
		t.Errorf("once the Engine answers: %+v after %d registry requests, want three references and requests", u.References, icRegistryCalls(h))
	}
}

func TestUpdatesNotDueForAttemptedDigests(t *testing.T) {
	ctx := context.Background()
	h, k := icHost(t)
	icImage(h, "redis:7", icDigest('1'), icDigest('2'))
	icContainer(h, "shop-cache-1", "redis:7", icLabels("shop"))
	icImage(h, "caddy:2", icDigest('3'), icDigest('4'))
	icContainer(h, "shop-web-1", "caddy:2", icLabels("shop"))
	icCheck(t, h, k, `{}`)
	if err := autoupdate.SetWindow(ctx, h.db, "shop", autoupdate.Window{Start: "11:00", End: "13:00"}); err != nil {
		t.Fatal(err)
	}
	both := icDigest('2') + "," + icDigest('4')
	want := func(step, digest string, due bool) {
		t.Helper()
		if p := icProject(icUpdates(t, h, k), "shop"); p.Digest != digest || p.UpdateDue != due || !p.WindowOpen {
			t.Errorf("%s: %+v, want digest %s, due %t", step, p, digest, due)
		}
	}
	want("before an attempt", both, true)
	for _, result := range []string{autoupdate.Started, autoupdate.Failed} {
		if err := autoupdate.RecordAttempt(ctx, h.db, autoupdate.Attempt{Project: "shop", Digest: both, ChangeID: "c1", Result: result}); err != nil {
			t.Fatal(err)
		}
		want("after an attempt that "+result, both, false)
	}
	if a := icProject(icUpdates(t, h, k), "shop").LastAttempt; a == nil || a.Result != "failed" || a.ChangeID != "c1" {
		t.Errorf("the last attempt = %+v", a)
	}

	h.docker.regErr["redis:7"] = &dockerapi.RegistryError{Status: 429}
	icCheck(t, h, k, `{"force":true}`)
	want("one registry silent", icDigest('4'), false)
	delete(h.docker.regErr, "redis:7")
	icCheck(t, h, k, `{"force":true}`)
	want("both registries back", both, false)
	h.docker.registry["caddy:2"] = dockerapi.Descriptor{Digest: icDigest('5')}
	icCheck(t, h, k, `{"force":true}`)
	want("a newer image of one", icDigest('2')+","+icDigest('5'), true)
}

func TestUpdatesReportAWaitThatIsOver(t *testing.T) {
	h, k := icHost(t)
	icImage(h, "redis:7", icDigest('1'), "")
	icImage(h, "caddy:2", icDigest('2'), icDigest('2'))
	h.docker.regErr["redis:7"] = &dockerapi.RegistryError{Status: 429}
	icContainer(h, "cache", "redis:7", nil)
	icContainer(h, "web", "caddy:2", nil)
	is := func(when string, u ImageUpdates, due bool) {
		t.Helper()
		if u.RetryDue != due || icRef(t, u, "redis:7").Due != due || icRef(t, u, "caddy:2").Due {
			t.Errorf("%s: a retry is due: %t, of redis:7: %t, of caddy:2: %t; want %t for redis:7 alone", when, u.RetryDue, icRef(t, u, "redis:7").Due, icRef(t, u, "caddy:2").Due, due)
		}
	}
	is("at once", icCheck(t, h, k, `{}`), false)
	h.clock.Advance(6*time.Hour - time.Second)
	is("before its time", icUpdates(t, h, k), false)
	h.clock.Advance(time.Second)
	is("6 h after the rate limit", icUpdates(t, h, k), true)
	is("right after it was rate limited again", icCheck(t, h, k, `{}`), false)
	delete(h.docker.regErr, "redis:7")
	h.clock.Advance(6 * time.Hour)
	u := icCheck(t, h, k, `{}`)
	if is("after an answer", u, false); icRef(t, u, "redis:7").RetryAfter != "" {
		t.Errorf("after an answer: %+v", u)
	}
}

// Each reference names its registry, and the updates name the registries that
// refuse the host's sign-in. One that cannot be read is not refused.
func TestRegistryInUpdates(t *testing.T) {
	h, k := icHost(t)
	icContainer(h, "web-1", "nginx:1.27", nil)
	icContainer(h, "app-1", "ghcr.io/acme/app:1", nil)
	icContainer(h, "tools-1", "r.example:5000/tools:2", nil)
	for i, ref := range []string{"nginx:1.27", "ghcr.io/acme/app:1", "r.example:5000/tools:2"} {
		icImage(h, ref, icDigest(byte('1'+i)), icDigest(byte('1'+i)))
	}
	got := icCheck(t, h, k, `{}`)
	for ref, want := range map[string]string{"nginx:1.27": "docker.io", "ghcr.io/acme/app:1": "ghcr.io", "r.example:5000/tools:2": "r.example:5000"} {
		if r := icRef(t, got, ref); r.Registry != want {
			t.Errorf("%s is of the registry %q, want %s", ref, r.Registry, want)
		}
	}
	if got.RefusedSignIns == nil || len(got.RefusedSignIns) != 0 {
		t.Errorf("without a sign-in these are refused: %#v, want an empty list", got.RefusedSignIns)
	}

	for registry, state := range map[string]string{"quay.io": registryauth.Refused, "ghcr.io": registryauth.Refused, "docker.io": registryauth.Accepted,
		"harbor.example.com": registryauth.Unchecked, "r.example:5000": registryauth.Refused} {
		if err := k.signIns(h.env("")).Put(context.Background(), registryauth.Login{Registry: registry, Username: "acme", Password: "pw", Tag: "t", State: state}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.db.Writer().Exec("UPDATE docker_registry_logins SET password_ct = x'00' WHERE registry = 'r.example:5000'"); err != nil {
		t.Fatal(err)
	}
	if got := icUpdates(t, h, k).RefusedSignIns; !slices.Equal(got, []string{"ghcr.io", "quay.io"}) {
		t.Errorf("refused sign-ins %q, want ghcr.io and quay.io", got)
	}
}

// Without a sign-in a private image says that it needs one, however its registry
// and the Engine put it.
func TestRegistryCheckNeedsSignIn(t *testing.T) {
	r := newRegistryRig(t)
	answers := map[string]error{
		"ghcr.io/acme/a:1": &dockerapi.RegistryError{Status: 401, Message: "unauthorized"},
		"ghcr.io/acme/b:1": &dockerapi.RegistryError{Status: 403, Message: "denied"},
		"r.example/c:1":    dkAPIError(500, `Head "https://r.example/v2/c/manifests/1": no basic auth credentials`),
		"ghcr.io/acme/d:1": dkAPIError(500, `Head "https://ghcr.io/v2/acme/d/manifests/1": denied: denied`),
	}
	r.uses(slices.Collect(maps.Keys(answers))...)
	r.h.docker.regErr = answers
	got := r.check(false)
	for ref, answer := range answers {
		if got[ref] != "needs registry sign-in" {
			t.Errorf("%s: %q after %v, want that it needs a sign-in", ref, got[ref], answer)
		}
	}
	if n := r.questions(); n != 0 {
		t.Errorf("%d questions about a sign-in that nobody made", n)
	}
}

// A sign-in that its registry takes no more is asked about once in a check, set
// aside for whatever comes, and missed only by the private images.
func TestRegistryCheckSetsAside(t *testing.T) {
	r := newRegistryRig(t)
	r.signIn("ghcr.io", "acme", "old")
	r.uses("ghcr.io/acme/app:1", "ghcr.io/acme/site:1", "ghcr.io/acme/tool:1", "nginx:1.27")
	requests := r.serves("ghcr.io", "new", "ghcr.io/acme/app:1", "ghcr.io/acme/tool:1")
	want := map[string]string{"ghcr.io/acme/app:1": "registry sign-in refused", "ghcr.io/acme/tool:1": "registry sign-in refused",
		"ghcr.io/acme/site:1": "current", "nginx:1.27": "current"}
	if got := r.check(false); !maps.Equal(got, want) {
		t.Errorf("the check says %v, want %v", got, want)
	}
	if got, want := requests(), []string{"ghcr.io/acme/app:1 old", "ghcr.io/acme/app:1", "ghcr.io/acme/site:1", "ghcr.io/acme/tool:1"}; !slices.Equal(got, want) {
		t.Errorf("requests %q, want %q", got, want)
	}
	if state, entry := r.state("ghcr.io"); state != registryauth.Refused || entry || r.questions() != 1 {
		t.Errorf("the sign-in is %s, in the file: %t, after %d questions; want it refused, gone from there, and one", state, entry, r.questions())
	}
	if got := icUpdates(t, r.h, r.k).RefusedSignIns; !slices.Equal(got, []string{"ghcr.io"}) {
		t.Errorf("refused sign-ins %q, want ghcr.io", got)
	}
}

// One set aside that is taken again is used in the check that finds it out.
func TestRegistryCheckTakesBack(t *testing.T) {
	for name, c := range map[string]struct {
		force bool
		wait  time.Duration
	}{"every day": {false, 23 * time.Hour}, "forced": {true, 15 * time.Minute}} {
		r := newRegistryRig(t)
		r.signIn("ghcr.io", "acme", "right")
		r.uses("ghcr.io/acme/app:1", "ghcr.io/acme/tool:1")
		private := []string{"ghcr.io/acme/app:1", "ghcr.io/acme/tool:1"}
		r.serves("ghcr.io", "locked for now", private...)
		if got := r.check(true); got[private[0]] != "registry sign-in refused" {
			t.Fatalf("%s: the check says %v", name, got)
		}
		r.h.clock.Advance(c.wait)
		requests := r.serves("ghcr.io", "right", private...)
		if got := r.check(c.force); got[private[0]] != "current" || got[private[1]] != "current" {
			t.Errorf("%s: the check says %v, want both current", name, got)
		}
		if got, want := requests(), []string{private[0] + " right", private[1] + " right"}; !slices.Equal(got, want) || r.questions() != 1 {
			t.Errorf("%s: requests %q after %d questions, want %q after one", name, got, r.questions(), want)
		}
		if state, entry := r.state("ghcr.io"); state != registryauth.Accepted || !entry {
			t.Errorf("%s: the sign-in is %s, in the file: %t", name, state, entry)
		}
	}
}

// Docker Hub locks a user out after ten wrong sign-ins in five minutes: nothing
// that repeats asks about a refused one more often than it may.
func TestRegistryAsksRarely(t *testing.T) {
	const app = "ghcr.io/acme/app:1"
	r := newRegistryRig(t)
	r.signIn("ghcr.io", "acme", "old")
	r.uses(app)
	r.serves("ghcr.io", "new", app)
	if got := r.check(false); got[app] != "registry sign-in refused" || r.questions() != 1 {
		t.Fatalf("the check says %v after %d questions", got, r.questions())
	}
	// Two days of checks that fail and are tried again.
	for hour := 1; hour <= 46; hour++ {
		r.h.clock.Advance(time.Hour)
		if hour%2 == 0 {
			r.h.docker.fail("ListContainers", errDKBoom)
		}
		if _, err := r.checked(false); (err != nil) != (hour%2 == 0) {
			t.Fatalf("hour %d: %v", hour, err)
		}
		if want := 1 + hour/23; r.questions() != want {
			t.Fatalf("hour %d: %d questions, want %d", hour, r.questions(), want)
		}
	}
	// Then somebody presses Check now, pulls and runs Compose every minute.
	p := ccProject(t, r.h, "shop")
	ccConfig(r.h, p, p.Profiles, `{"name":"shop","services":{"web":{"image":"`+app+`"}}}`)
	r.h.results[cuKey(composeArgs(p, p.Profiles, "pull"))] = core.CmdResult{ExitCode: 18, Stderr: registryauthtest.Denied(app)}
	before := r.questions()
	for minute := 1; minute <= 45; minute++ {
		r.h.clock.Advance(time.Minute)
		if got := r.check(true); got[app] != "registry sign-in refused" {
			t.Fatalf("minute %d: the check says %v", minute, got)
		}
		_, pull := r.k.imagePull(newPullHub(r.h.clock)).Handler.Apply(context.Background(), r.h.env("chg1"), plInput(app))
		_, compose := cuApply(t, r.h, r.k.composePull(), cuInput)
		for name, err := range map[string]error{"the pull": pull, "Compose": compose} {
			if e := errcode.From(err); e.Code != errcode.DockerRegistryRefused || !strings.Contains(e.Detail, "it no longer accepts the sign-in") {
				t.Fatalf("minute %d: %s: %v", minute, name, err)
			}
		}
		if want := minute / 15; r.questions()-before != want {
			t.Fatalf("minute %d: %d questions, want %d", minute, r.questions()-before, want)
		}
	}
}

// A sign-in that is good and may not read an image stays what it is.
func TestRegistryCheckLacksAccess(t *testing.T) {
	for _, unchecked := range []bool{false, true} {
		r := newRegistryRig(t)
		r.signIn("ghcr.io", "acme", "right")
		want := registryauth.Accepted
		if unchecked {
			want = registryauth.Unchecked
			if _, err := r.h.db.Writer().Exec("UPDATE docker_registry_logins SET state = 'unchecked'"); err != nil {
				t.Fatal(err)
			}
		}
		r.uses("ghcr.io/other/a:1", "ghcr.io/other/b:1")
		r.asks(nil)
		r.h.docker.onRequest = func(string, dockerapi.RegistryAuth) error {
			return &dockerapi.RegistryError{Status: 403, Message: "denied"}
		}
		const lacks = "registry sign-in lacks access"
		if got, want := r.check(false), map[string]string{"ghcr.io/other/a:1": lacks, "ghcr.io/other/b:1": lacks}; !maps.Equal(got, want) {
			t.Errorf("the check says %v, want %v", got, want)
		}
		if state, entry := r.state("ghcr.io"); state != want || !entry || r.questions() != 1 {
			t.Errorf("the sign-in is %s, in the file: %t, after %d questions; want it %s, there, and one", state, entry, r.questions(), want)
		}
	}
}

// Without a verdict of the registry's own nothing changes, whoever answers.
func TestRegistryCheckNoVerdict(t *testing.T) {
	for name, answer := range map[string]error{
		"no answer":  dkAPIError(500, `Get "https://ghcr.io/v2/": dial tcp 192.0.2.7:443: i/o timeout`),
		"a proxy":    dkAPIError(500, `Get "https://ghcr.io/v2/": Forbidden`),
		"a firewall": dkAPIError(403, `Get "https://ghcr.io/v2/": denied: <html>Access denied</html>`),
		"busy":       dkAPIError(500, `Get "https://ghcr.io/v2/": received unexpected HTTP status: 503 Service Unavailable`),
	} {
		for state, reason := range map[string]string{registryauth.Accepted: "unreachable", registryauth.Refused: "registry sign-in refused"} {
			r := newRegistryRig(t)
			r.signIn("ghcr.io", "acme", "right")
			r.uses("ghcr.io/acme/app:1")
			if state == registryauth.Refused {
				r.serves("ghcr.io", "locked for now", "ghcr.io/acme/app:1")
				r.check(false)
				r.h.clock.Advance(23 * time.Hour)
			}
			before := *r.stored("ghcr.io")
			r.asks(func(context.Context, dockerapi.RegistryAuth) error { return answer })
			r.h.docker.onRequest = func(string, dockerapi.RegistryAuth) error { return dkAPIError(500, "denied: denied") }
			if got := r.check(false)["ghcr.io/acme/app:1"]; got != reason || r.questions() != 1 {
				t.Errorf("%s about an %s one: %q after %d questions, want %q after one", name, state, got, r.questions(), reason)
			}
			after := *r.stored("ghcr.io")
			if before.AskedAt = after.AskedAt; after != before {
				t.Errorf("%s: the row is %+v, want %+v", name, after, before)
			}
			if _, entry := r.state("ghcr.io"); entry != (state == registryauth.Accepted) {
				t.Errorf("%s: an %s sign-in is in the file: %t", name, state, entry)
			}
		}
	}
}

// A registry that has locked the host out for some minutes is asked again after
// those, and not after the hours of a limit on requests.
func TestRegistryCheckLockedOut(t *testing.T) {
	for message, wait := range map[string]time.Duration{
		"toomanyrequests: too many failed login attempts for username or IP address": 15 * time.Minute,
		"toomanyrequests: You have reached your unauthenticated pull rate limit.":    6 * time.Hour,
	} {
		r := newRegistryRig(t)
		r.uses("ghcr.io/acme/app:1")
		r.h.docker.onRequest = func(string, dockerapi.RegistryAuth) error { return dkAPIError(429, "%s", message) }
		at := r.h.clock.Now()
		got := r.check(false)
		if ref := icRef(t, icUpdates(t, r.h, r.k), "ghcr.io/acme/app:1"); got[ref.Ref] != "rate limited" || ref.RetryAfter != checkTime(at.Add(wait)) {
			t.Errorf("%q: %q, asked again at %s; want it rate limited until %s", message, got[ref.Ref], ref.RetryAfter, checkTime(at.Add(wait)))
		}
	}
}

// Whatever changes the sign-in to a registry has the next check ask about that
// registry's images, and about no others, before a day is over. A check that was
// under way knew the sign-in of before.
func TestRegistryImagesDue(t *testing.T) {
	r := newRegistryRig(t)
	const app, tool = "ghcr.io/acme/app:1", "ghcr.io/acme/tool:1"
	r.uses(app, tool, "quay.io/acme/db:1", "nginx:1.27")
	var asked []string
	during := func() {}
	answer := func(ref string, _ dockerapi.RegistryAuth) error {
		asked = append(asked, ref)
		if ref == tool {
			first := during
			during = func() {}
			first()
		}
		return nil
	}
	r.h.docker.onRequest = answer
	r.check(false)
	due := func(what string) {
		t.Helper()
		if !icUpdates(t, r.h, r.k).RetryDue {
			t.Errorf("after %s no check is due", what)
		}
		asked = nil
		r.check(false)
		if want := []string{app, tool}; !slices.Equal(asked, want) {
			t.Errorf("after %s the check asked about %q, want %q", what, asked, want)
		}
		if icUpdates(t, r.h, r.k).RetryDue {
			t.Errorf("a check is still due after the one that followed %s", what)
		}
	}
	first := r.signIn("ghcr.io", "acme", "right")
	due("a sign-in")
	if v := r.undo(first.ID); v.State != core.StateReverted {
		t.Fatalf("the undo ended %s: %+v", v.State, v.Error)
	}
	due("its undo")
	r.signIn("ghcr.io", "acme", "right")
	due("another sign-in")
	r.change("logout", RegistryLogoutInput{Registry: "ghcr.io"})
	due("a sign-out")

	during = func() { r.signIn("ghcr.io", "acme", "right") }
	r.check(true)
	due("a sign-in while a check ran")
	during = func() { r.signIn("ghcr.io", "acme", "newer") }
	r.check(true)
	due("a replacement while a check ran")
	during = func() { r.change("logout", RegistryLogoutInput{Registry: "ghcr.io"}) }
	r.check(true)
	due("a sign-out while a check ran")
}

// An automatic update that a registry refused is worth another try once somebody
// signed in, and not before.
func TestRegistryAttemptAgain(t *testing.T) {
	ctx := context.Background()
	r := newRegistryRig(t) // the clock reads 12:00 UTC
	icImage(r.h, "redis:7", icDigest('1'), icDigest('2'))
	icContainer(r.h, "shop-cache-1", "redis:7", icLabels("shop"))
	r.check(false)
	if err := autoupdate.SetWindow(ctx, r.h.db, "shop", autoupdate.Window{Start: "11:00", End: "13:00"}); err != nil {
		t.Fatal(err)
	}
	attempts := 0
	attempt := func(result, code string, during ...func()) {
		t.Helper()
		attempts++
		id, at := fmt.Sprintf("c%d", attempts), r.h.clock.Now().Format(projectTimeFormat)
		for _, row := range []string{
			`INSERT INTO core_plans (id, host_id, action, version, actor, input_hash, state_hash, diff_json, guards_json, confirmation, created_at, expires_at)
				VALUES (?1, 'h1', 'docker.compose.update', 1, 'system:auto-update', '', '', '[]', '[]', '', ?2, ?2)`,
			`INSERT INTO core_changes (id, plan_id, host_id, action, version, class, compensated_by, actor, state, input_json, created_at, updated_at)
				VALUES (?1, ?1, 'h1', 'docker.compose.update', 1, 'compensable', '', 'system:auto-update', 'failed', '{}', ?2, ?2)`,
		} {
			if _, err := r.h.db.Writer().Exec(row, id, at); err != nil {
				t.Fatal(err)
			}
		}
		r.h.clock.Advance(time.Minute)
		for _, do := range during {
			do()
		}
		if err := autoupdate.RecordAttempt(ctx, r.h.db, autoupdate.Attempt{Project: "shop", Digest: icDigest('2'), ChangeID: id, Result: result, Code: code,
			At: r.h.clock.Now().Format(time.RFC3339)}); err != nil {
			t.Fatal(err)
		}
		r.h.clock.Advance(time.Minute)
	}
	want := func(what string, due bool) {
		t.Helper()
		if p := icProject(icUpdates(t, r.h, r.k), "shop"); p.UpdateDue != due || p.Digest != icDigest('2') {
			t.Errorf("%s: due %t for %s, want due %t", what, p.UpdateDue, p.Digest, due)
		}
	}
	refused := string(errcode.DockerRegistryRefused)
	attempt(autoupdate.Failed, refused)
	want("after the refusal", false)
	r.signIn(registryauth.Hub, "acme", "right")
	want("after a sign-in", true)
	attempt(autoupdate.Failed, refused)
	want("refused again", false)
	attempt(autoupdate.Failed, refused, func() { r.signIn(registryauth.Hub, "acme", "right") })
	want("a sign-in while the attempt ran", true)
	attempt(autoupdate.Failed, string(errcode.Unavailable))
	r.signIn(registryauth.Hub, "acme", "right")
	want("a sign-in after another failure", false)

	// The registry takes the sign-in again.
	r.serves(registryauth.Hub, "locked for now")
	r.check(true)
	attempt(autoupdate.Failed, refused)
	want("set aside", false)
	r.h.clock.Advance(15 * time.Minute)
	r.serves(registryauth.Hub, "right")
	r.check(true)
	want("accepted again", true)
}

// tzif is a time zone file with the one offset hours east of UTC.
func tzif(hours int32) []byte {
	b := append([]byte("TZif"), make([]byte, 16)...)
	for _, n := range []uint32{0, 0, 0, 0, 1, 4} { // one type, four characters of names
		b = binary.BigEndian.AppendUint32(b, n)
	}
	b = binary.BigEndian.AppendUint32(b, uint32(hours*3600)) //nolint:gosec // G115: the format's two's complement
	return append(b, 0, 0, 'T', 'S', 'T', 0)
}

func TestWindowFollowsTheHostsTimeZone(t *testing.T) {
	ctx := context.Background()
	h, k := icHost(t) // the clock reads 12:00 UTC
	icImage(h, "redis:7", icDigest('1'), icDigest('2'))
	icContainer(h, "shop-cache-1", "redis:7", icLabels("shop"))
	icCheck(t, h, k, `{}`)
	if err := autoupdate.SetWindow(ctx, h.db, "shop", autoupdate.Window{Start: "02:00", End: "04:00"}); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		zone string
		data []byte
		open bool
	}{
		{"none, which is UTC", nil, false}, {"UTC+14", tzif(14), true}, {"UTC+1", tzif(1), false}, {"UTC-9", tzif(-9), true},
		{"a file that is no zone, so the clock's own", []byte("TZif"), false},
	} {
		delete(h.files, "/etc/localtime")
		if step.data != nil {
			h.files["/etc/localtime"] = dkFile{Mode: 0o644, Data: step.data}
		}
		if p := icProject(icUpdates(t, h, k), "shop"); p.WindowOpen != step.open || p.UpdateDue != step.open {
			t.Errorf("zone %s: %+v, want the window open: %t", step.zone, p, step.open)
		}
	}
}

// stoppedDocker is systemd on a host whose Docker somebody has stopped: it
// waits at the socket.
type stoppedDocker struct{ core.Units }

func (stoppedDocker) State(context.Context, string) (core.UnitState, error) {
	return core.UnitState{LoadState: "loaded", ActiveState: "active", SubState: "listening"}, nil
}

// The controller reads the update states every 20 seconds, and a connection
// would start a Docker that somebody has stopped. The fake would answer.
func TestImageReadsLeaveAStoppedDockerAlone(t *testing.T) {
	h, k := icHost(t)
	env := h.env("")
	if _, err := (imagesUpdatesHandler{k}).Read(t.Context(), env, NoInput{}); err != nil {
		t.Fatal(err)
	}
	env.Units = platform.ScopeUnits(stoppedDocker{}, Module().Manifest())
	_, updates := imagesUpdatesHandler{k}.Read(t.Context(), env, NoInput{})
	_, check := imagesCheckHandler{k}.Read(t.Context(), env, ImagesCheckInput{})
	for what, err := range map[string]error{"updates": updates, "check": check} {
		if errcode.From(err).Code != errcode.DockerEngineUnavailable {
			t.Errorf("%s with a stopped Docker: %v, want %s", what, err, errcode.DockerEngineUnavailable)
		}
	}
}
