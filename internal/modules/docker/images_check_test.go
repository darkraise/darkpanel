package docker

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/docker/autoupdate"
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

func icContainer(h *dkHost, name, ref string, labels map[string]string) {
	h.docker.put(dkContainer(name, func(c *dockerapi.ContainerJSON) {
		c.Config.Image = ref
		c.Config.Labels = labels
	}))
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
	h.docker.putImage(dockerapi.ImageSummary{ID: icDigest('b'), RepoTags: []string{"built:1"}})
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
	icContainer(h, "web", "nginx:1.27", nil) // stopped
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
	// Eight references ask the registry, each once; pinned and local ones never.
	if n := icRegistryCalls(h); n != 8 {
		t.Errorf("%d registry requests, want 8", n)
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
	asked = icRegistryCalls(h)
	h.clock.Advance(24 * time.Hour)
	icCheck(t, h, k, `{}`)
	if n := icRegistryCalls(h) - asked; n != 7 {
		t.Errorf("a day later: %d registry requests, want 7", n)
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

func TestCheckForgetsReferencesNoLongerUsed(t *testing.T) {
	h, k := icHost(t)
	icImage(h, "nginx:1.27", icDigest('d'), icDigest('d'))
	icContainer(h, "web", "nginx:1.27", nil)
	icCheck(t, h, k, `{}`)
	if err := h.docker.RemoveContainer(context.Background(), dkID("web"), dockerapi.RemoveContainerOptions{}); err != nil {
		t.Fatal(err)
	}
	if u := icCheck(t, h, k, `{}`); len(u.References) != 0 {
		t.Errorf("references %+v, want none", u.References)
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
	shop := map[string]string{projectLabelName: "shop", projectLabelDir: "/srv/shop", projectLabelFiles: "/srv/shop/compose.yaml"}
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
	if err := autoupdate.Forget(ctx, h.db, "shop"); err != nil {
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
