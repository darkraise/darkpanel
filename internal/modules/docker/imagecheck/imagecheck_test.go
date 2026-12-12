package imagecheck

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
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
		"nginx":                                 "nginx:latest",
		"nginx:1.27":                            "nginx:1.27",
		"library/nginx:1.27":                    "nginx:1.27",
		"docker.io/library/nginx:1.27":          "nginx:1.27",
		"index.docker.io/acme/app":              "acme/app:latest",
		"localhost:5000/probe":                  "localhost:5000/probe:latest",
		"localhost:5000/probe:1":                "localhost:5000/probe:1",
		"ghcr.io/acme/app@sha256:" + hex64('a'): "ghcr.io/acme/app@sha256:" + hex64('a'),
	}
	for in, want := range cases {
		if got, ok := Normalize(in); !ok || got != want {
			t.Errorf("Normalize(%q) = %q, %t; want %q", in, got, ok, want)
		}
	}
	for _, id := range []string{"sha256:" + hex64('a'), hex64('a'), "", "UPPER:1"} {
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
	asked    []string
}

func (f *fakeAPI) InspectImage(_ context.Context, ref string) (dockerapi.ImageInspect, error) {
	i, ok := f.images[ref]
	if !ok {
		return dockerapi.ImageInspect{}, &dockerapi.APIError{StatusCode: 404, Message: "No such image"}
	}
	return i, nil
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
	r, present, err := Check(context.Background(), api, "app:1", StoreContainerd, Result{}, false, now, false)
	if err != nil || !present || r.Status != UpdateAvailable || r.RegistryDigest != d2 || r.LocalDigest != d1 {
		t.Fatalf("first check = %+v, %t, %v", r, present, err)
	}
	// The update is pulled: the cached registry digest now matches, with
	// no registry request.
	api.images["app:1"] = dockerapi.ImageInspect{ID: d2, RepoDigests: []string{"app@" + d2}}
	r2, _, err := Check(context.Background(), api, "app:1", StoreContainerd, r, true, now.Add(time.Hour), false)
	if err != nil || r2.Status != Current || !r2.CheckedAt.Equal(now) || len(api.asked) != 1 {
		t.Fatalf("cached check = %+v, %v, asked %v", r2, err, api.asked)
	}
	if _, _, err := Check(context.Background(), api, "app:1", StoreContainerd, r, true, now.Add(Interval), false); err != nil || len(api.asked) != 2 {
		t.Fatalf("a check a day later asked %v, %v", api.asked, err)
	}
	if _, present, err := Check(context.Background(), api, "gone:1", StoreContainerd, Result{}, false, now, false); err != nil || present {
		t.Errorf("an image not on the host: present %t, %v", present, err)
	}
	api.errs = map[string]error{"app:1": context.Canceled}
	if _, _, err := Check(context.Background(), api, "app:1", StoreContainerd, Result{}, false, now, true); !errors.Is(err, context.Canceled) {
		t.Errorf("a cancelled request = %v, want the cancellation", err)
	}
}

func hex64(c byte) string {
	b := make([]byte, 64)
	for i := range b {
		b[i] = c
	}
	return string(b)
}
