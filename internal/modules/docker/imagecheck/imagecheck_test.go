package imagecheck

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// record is one file Task 1's probe wrote: an image pulled by tag under one
// image store, and the digest the registry served for the tag.
type record struct {
	OS                 string   `json:"os"`
	Store              string   `json:"store"`
	Driver             string   `json:"driver"`
	ImageID            string   `json:"imageId"`
	RepoDigests        []string `json:"repoDigests"`
	DistributionDigest string   `json:"distributionDigest"`
}

// probeRef is the reference the probe pulled.
const probeRef = "localhost:5000/probe:1"

func TestCompareRecordings(t *testing.T) {
	files, err := filepath.Glob("testdata/digest/*.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 10 {
		t.Fatalf("%d records, want 10 (five OS, two stores)", len(files))
	}
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) {
			data, err := os.ReadFile(f) //nolint:gosec // G304: a testdata file the glob above found
			if err != nil {
				t.Fatal(err)
			}
			var r record
			if err := json.Unmarshal(data, &r); err != nil {
				t.Fatal(err)
			}
			local := dockerapi.ImageInspect{ID: r.ImageID, RepoDigests: r.RepoDigests}
			if got := Compare(local, probeRef, dockerapi.Descriptor{Digest: r.DistributionDigest}, r.Store); got != Current {
				t.Errorf("Compare with the served digest = %s, want %s", got, Current)
			}
			moved := "sha256:" + hex64('0')
			if got := Compare(local, probeRef, dockerapi.Descriptor{Digest: moved}, r.Store); got != UpdateAvailable {
				t.Errorf("Compare with another digest = %s, want %s", got, UpdateAvailable)
			}
		})
	}
}

func TestCompareClassicMatchesOnlyTheReferencesRepository(t *testing.T) {
	d := "sha256:" + hex64('a')
	local := dockerapi.ImageInspect{ID: "sha256:" + hex64('b'), RepoDigests: []string{"ghcr.io/acme/other@" + d}}
	if got := Compare(local, "ghcr.io/acme/app:1", dockerapi.Descriptor{Digest: d}, StoreClassic); got != UpdateAvailable {
		t.Errorf("a digest of another repository counts: %s", got)
	}
	// The image ID is not the classic store's registry digest.
	local = dockerapi.ImageInspect{ID: d, RepoDigests: []string{"ghcr.io/acme/app@sha256:" + hex64('c')}}
	if got := Compare(local, "ghcr.io/acme/app:1", dockerapi.Descriptor{Digest: d}, StoreClassic); got != UpdateAvailable {
		t.Errorf("the image ID counts under the classic store: %s", got)
	}
	// Docker Hub references compare in their familiar form.
	local = dockerapi.ImageInspect{ID: "sha256:" + hex64('b'), RepoDigests: []string{"nginx@" + d}}
	if got := Compare(local, "docker.io/library/nginx:1.27", dockerapi.Descriptor{Digest: d}, StoreClassic); got != Current {
		t.Errorf("docker.io/library/nginx against nginx: %s", got)
	}
}

func TestStore(t *testing.T) {
	containerd := dockerapi.SystemInfo{Driver: "overlayfs", DriverStatus: [][2]string{{"driver-type", "io.containerd.snapshotter.v1"}}}
	if got := Store(containerd); got != StoreContainerd {
		t.Errorf("Store(containerd) = %s", got)
	}
	classic := dockerapi.SystemInfo{Driver: "overlay2", DriverStatus: [][2]string{{"Backing Filesystem", "extfs"}}}
	if got := Store(classic); got != StoreClassic {
		t.Errorf("Store(classic) = %s", got)
	}
}

func TestNormalize(t *testing.T) {
	cases := map[string]string{
		"nginx":                                             "nginx:latest",
		"nginx:1.27":                                        "nginx:1.27",
		"library/nginx:1.27":                                "nginx:1.27",
		"docker.io/library/nginx:1.27":                      "nginx:1.27",
		"index.docker.io/acme/app":                          "acme/app:latest",
		"localhost:5000/probe":                              "localhost:5000/probe:latest",
		"localhost:5000/probe:1":                            "localhost:5000/probe:1",
		"ghcr.io/acme/app@sha256:" + hex64('a'):             "ghcr.io/acme/app@sha256:" + hex64('a'),
		"pgsty/minio:RELEASE.2026-08-04T00-00-00Z":          "pgsty/minio:RELEASE.2026-08-04T00-00-00Z",
		"app:1.0-RC1":                                       "app:1.0-RC1",
		"mcr.microsoft.com/mssql/server:2022-CU14":          "mcr.microsoft.com/mssql/server:2022-CU14",
		"app:_nightly":                                      "app:_nightly",
		"app:" + strings.Repeat("T", 128):                   "app:" + strings.Repeat("T", 128),
		"docker.io/library/nginx:1.27@sha256:" + hex64('a'): "nginx:1.27@sha256:" + hex64('a'),
	}
	for in, want := range cases {
		if got, ok := Normalize(in); !ok || got != want {
			t.Errorf("Normalize(%q) = %q, %t; want %q", in, got, ok, want)
		}
	}
	for _, id := range []string{"sha256:" + hex64('a'), hex64('a'), "", "UPPER:1", "nginx:1.27:alpine", "localhost:5000/app:1:2", "app:", ":1",
		"app:-1", "app:.1", "app:" + strings.Repeat("T", 129), "acme//app", "/app", "app/", "../app", "a..b/app", "localhost:port/app",
		"app@", "app@sha256:abc", "app@sha256:" + hex64('g'), strings.Repeat("a", 256) + ":1"} {
		if got, ok := Normalize(id); ok {
			t.Errorf("Normalize(%q) = %q, want no reference", id, got)
		}
	}
}

// fakeAPI answers one image and one registry answer per reference.
type fakeAPI struct {
	images   map[string]dockerapi.ImageInspect
	registry map[string]dockerapi.Descriptor
	errs     map[string]error
	failure  error // InspectImage's
	asked    []string
}

func (f *fakeAPI) InspectImage(_ context.Context, ref string) (dockerapi.ImageInspect, error) {
	if f.failure != nil {
		return dockerapi.ImageInspect{}, f.failure
	}
	i, ok := f.images[ref]
	if !ok {
		return dockerapi.ImageInspect{}, &dockerapi.APIError{StatusCode: 404, Message: "No such image"}
	}
	return i, nil
}

func (f *fakeAPI) InspectImageIdentity(ctx context.Context, ref string) (dockerapi.ImageInspect, error) {
	return f.InspectImage(ctx, ref)
}

func (f *fakeAPI) DistributionInspect(_ context.Context, ref string) (dockerapi.Descriptor, error) {
	f.asked = append(f.asked, ref)
	if err := f.errs[ref]; err != nil {
		return dockerapi.Descriptor{}, err
	}
	return f.registry[ref], nil
}

func TestCheckKeepsTheCachedRegistryDigestUntilDue(t *testing.T) {
	now := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	d1, d2 := "sha256:"+hex64('1'), "sha256:"+hex64('2')
	api := &fakeAPI{
		images:   map[string]dockerapi.ImageInspect{"app:1": {ID: d1, RepoDigests: []string{"app@" + d1}}},
		registry: map[string]dockerapi.Descriptor{"app:1": {Digest: d2}},
	}
	r, present, err := Check(context.Background(), api, "app:1", nil, StoreContainerd, Result{}, false, now, false)
	if err != nil || !present || r.Status != UpdateAvailable || r.RegistryDigest != d2 || r.LocalDigest != d1 {
		t.Fatalf("first check = %+v, %t, %v", r, present, err)
	}
	// The update is pulled: the cached registry digest now matches, with
	// no registry request.
	api.images["app:1"] = dockerapi.ImageInspect{ID: d2, RepoDigests: []string{"app@" + d2}}
	r2, _, err := Check(context.Background(), api, "app:1", nil, StoreContainerd, r, true, now.Add(time.Hour), false)
	if err != nil || r2.Status != Current || !r2.CheckedAt.Equal(now) || len(api.asked) != 1 {
		t.Fatalf("cached check = %+v, %v, asked %v", r2, err, api.asked)
	}
	if _, _, err := Check(context.Background(), api, "app:1", nil, StoreContainerd, r, true, now.Add(Interval), false); err != nil || len(api.asked) != 2 {
		t.Fatalf("a check a day later asked %v, %v", api.asked, err)
	}
	if _, present, err := Check(context.Background(), api, "gone:1", nil, StoreContainerd, Result{}, false, now, false); err != nil || present {
		t.Errorf("an image not on the host: present %t, %v", present, err)
	}
	api.errs = map[string]error{"app:1": context.Canceled}
	if _, _, err := Check(context.Background(), api, "app:1", nil, StoreContainerd, Result{}, false, now, true); !errors.Is(err, context.Canceled) {
		t.Errorf("a cancelled request = %v, want the cancellation", err)
	}
}

// recorded is the image inspect of a real Docker 29.5.3 under the containerd
// store that the client's tests hold: "built" by the daemon, or "pulled".
func recorded(t *testing.T, name string) dockerapi.ImageInspect {
	t.Helper()
	b, err := os.ReadFile("../../../platform/dockerapi/testdata/image-inspect-1.53-" + name + ".json") //nolint:gosec // G304: a recording of this repository
	if err != nil {
		t.Fatal(err)
	}
	var img dockerapi.ImageInspect
	if err := json.Unmarshal(b, &img); err != nil {
		t.Fatal(err)
	}
	return img
}

func TestCheckLocalBuild(t *testing.T) {
	now := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	built, pulled := recorded(t, "built"), recorded(t, "pulled")
	pushed := built
	pushed.Identity = &dockerapi.ImageIdentity{Build: built.Identity.Build, Pull: []dockerapi.ImagePull{{Repository: "docker.io/acme/built"}}}
	unreported := built
	unreported.Identity = nil
	digestless := dockerapi.ImageInspect{ID: built.ID}
	untagged := pulled
	untagged.RepoTags, untagged.RepoDigests = nil, nil
	for name, c := range map[string]struct {
		img   dockerapi.ImageInspect
		store string
		local bool
	}{
		"built here":                              {built, StoreContainerd, true},
		"pulled":                                  {pulled, StoreContainerd, false},
		"built here, then pushed":                 {pushed, StoreContainerd, false},
		"an Engine that reports no identity":      {unreported, StoreContainerd, false},
		"no digest and no identity":               {digestless, StoreClassic, true},
		"pulled, its tag and digests now removed": {untagged, StoreContainerd, false},
	} {
		api := &fakeAPI{images: map[string]dockerapi.ImageInspect{"built:1": c.img}, registry: map[string]dockerapi.Descriptor{"built:1": {Digest: "sha256:" + hex64('9')}}}
		r, present, err := Check(context.Background(), api, "built:1", nil, c.store, Result{}, false, now, false)
		if err != nil || !present || (r.Status == Local) != c.local || (len(api.asked) == 0) != c.local {
			t.Errorf("%s: %+v, %t, %v, asked %v; want local %t", name, r, present, err, api.asked, c.local)
		}
	}
}

func TestCheckAsksForAnImageWithoutItsTag(t *testing.T) {
	now := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	pulled := recorded(t, "pulled")
	pulled.RepoTags, pulled.RepoDigests = nil, nil
	api := &fakeAPI{images: map[string]dockerapi.ImageInspect{pulled.ID: pulled}, registry: map[string]dockerapi.Descriptor{"alpine:3": {Digest: pulled.ID}}}
	r, present, err := Check(context.Background(), api, "alpine:3", []string{"sha256:" + hex64('0'), pulled.ID}, StoreContainerd, Result{}, false, now, false)
	if err != nil || !present || r.Status != Current || r.LocalDigest != pulled.ID {
		t.Errorf("a container's image whose tag was removed: %+v, %t, %v; want it current", r, present, err)
	}
	if _, present, err := Check(context.Background(), api, "alpine:3", []string{"sha256:" + hex64('0')}, StoreContainerd, Result{}, false, now, false); err != nil || present {
		t.Errorf("a container whose image was deleted: present %t, %v; want nothing to check", present, err)
	}
}

func TestCheckInterval(t *testing.T) {
	now := time.Date(2026, 12, 12, 5, 0, 15, 0, time.UTC)
	d := "sha256:" + hex64('1')
	api := &fakeAPI{images: map[string]dockerapi.ImageInspect{"app:1": {ID: d, RepoDigests: []string{"app@" + d}}}, registry: map[string]dockerapi.Descriptor{"app:1": {Digest: d}}}
	r, _, err := Check(context.Background(), api, "app:1", nil, StoreContainerd, Result{}, false, now, false)
	if err != nil || len(api.asked) != 1 {
		t.Fatalf("first check: %v, asked %v", err, api.asked)
	}
	// The next daily check may come a little earlier in the day.
	if _, _, err := Check(context.Background(), api, "app:1", nil, StoreContainerd, r, true, now.Add(24*time.Hour-10*time.Second), false); err != nil || len(api.asked) != 2 {
		t.Errorf("a day less 10 s later: %v, asked %v; want the registry asked again", err, api.asked)
	}
	if _, _, err := Check(context.Background(), api, "app:1", nil, StoreContainerd, r, true, now.Add(22*time.Hour), false); err != nil || len(api.asked) != 2 {
		t.Errorf("22 h later: %v, asked %v; want the answer kept", err, api.asked)
	}
}

// TestResultImage holds the images containers run against one check: the
// registry served d2 for app:1 while the host had d1 and d2.
func TestResultImage(t *testing.T) {
	d := func(c byte) string { return "sha256:" + hex64(c) }
	id := func(c byte) string { return "sha256:1d" + hex64(c)[:62] }
	classic := &fakeAPI{images: map[string]dockerapi.ImageInspect{
		id('1'): {ID: id('1'), RepoDigests: []string{"app@" + d('1')}},
		id('2'): {ID: id('2'), RepoDigests: []string{"other@" + d('8'), "app@" + d('2')}},
		id('3'): {ID: id('3'), RepoDigests: []string{"app@" + d('3')}},
		id('4'): {ID: id('4')},
	}}
	checked := func(status string, images ...string) Result {
		return Result{Ref: "app:1", Status: status, LocalDigest: d('2'), RegistryDigest: d('2'), Images: images}
	}
	for name, c := range map[string]struct {
		r              Result
		store, id      string
		status, digest string
	}{
		"containerd, the registry's image":              {checked(Current, d('1'), d('2')), StoreContainerd, d('2'), Current, d('2')},
		"containerd, an older image":                    {checked(Current, d('1'), d('2')), StoreContainerd, d('1'), UpdateAvailable, d('1')},
		"containerd, a pull since the check":            {checked(UpdateAvailable, d('1')), StoreContainerd, d('3'), Current, d('3')},
		"containerd, a check from before images_json":   {checked(UpdateAvailable), StoreContainerd, d('3'), UpdateAvailable, d('3')},
		"classic, the registry's image":                 {checked(Current, id('1'), id('2')), StoreClassic, id('2'), Current, d('2')},
		"classic, an older image":                       {checked(Current, id('1'), id('2')), StoreClassic, id('1'), UpdateAvailable, d('1')},
		"classic, a pull since the check":               {checked(UpdateAvailable, id('1')), StoreClassic, id('3'), Current, d('3')},
		"classic, an image that lost its digests":       {checked(Current, id('2'), id('4')), StoreClassic, id('4'), UpdateAvailable, ""},
		"classic, an image deleted under its container": {checked(Current, id('2'), id('5')), StoreClassic, id('5'), UpdateAvailable, ""},
		"a local build has no registry digest":          {Result{Ref: "app:1", Status: Local}, StoreClassic, id('1'), Local, ""},
		"no registry answer":                            {Result{Ref: "app:1", Status: Unknown, Reason: ReasonRateLimited, LocalDigest: d('1')}, StoreContainerd, d('1'), Unknown, d('1')},
	} {
		status, digest, err := c.r.Image(context.Background(), classic, c.id, c.store)
		if err != nil || status != c.status || digest != c.digest {
			t.Errorf("%s: %s %q, %v; want %s %q", name, status, digest, err, c.status, c.digest)
		}
	}
	classic.failure = errors.New("socket gone")
	if _, _, err := checked(Current, id('1')).Image(context.Background(), classic, id('1'), StoreClassic); !errors.Is(err, classic.failure) {
		t.Errorf("an Engine failure = %v, want it returned", err)
	}
}

func hex64(c byte) string {
	b := make([]byte, 64)
	for i := range b {
		b[i] = c
	}
	return string(b)
}
