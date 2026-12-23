package registryauth

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// The web reads the same cases.
func TestRegistryNormalize(t *testing.T) {
	raw, err := os.ReadFile("testdata/names.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct{ Typed, Registry, Problem string }
	if err := json.Unmarshal(raw, &cases); err != nil || len(cases) == 0 {
		t.Fatalf("%d cases, %v", len(cases), err)
	}
	for _, c := range cases {
		if registry, problem := Normalize(c.Typed); registry != c.Registry || problem != c.Problem {
			t.Errorf("Normalize(%q) = %q, %q; want %q, %q", c.Typed, registry, problem, c.Registry, c.Problem)
		}
	}
	// An image's name has 255 characters at most, its registry included.
	label := strings.Repeat("a", 60) + "."
	for name, ok := range map[string]bool{strings.Repeat(label, 4) + "exampl.io": true, strings.Repeat(label, 4) + "example.io": false} {
		if registry, problem := Normalize(name); (registry == name) != ok || (problem == "") != ok {
			t.Errorf("Normalize of %d characters = %q, %q; want it taken: %t", len(name), registry, problem, ok)
		}
	}
	for registry, key := range map[string]string{"docker.io": "https://index.docker.io/v1/", "ghcr.io": "ghcr.io", "registry-1.docker.io": "registry-1.docker.io", "r.example:5000": "r.example:5000"} {
		if got := Key(registry); got != key {
			t.Errorf("Key(%s) = %q, want %q", registry, got, key)
		}
	}
}

func TestRegistryOf(t *testing.T) {
	digest := "@sha256:" + strings.Repeat("a", 64)
	for ref, want := range map[string]string{
		"nginx":                             "docker.io",
		"nginx:1.27":                        "docker.io",
		"nginx" + digest:                    "docker.io",
		"acme/app:1":                        "docker.io",
		"docker.io/library/nginx":           "docker.io",
		"index.docker.io/acme/app":          "docker.io",
		"registry-1.docker.io/x/y":          "registry-1.docker.io",
		"ghcr.io/a/b" + digest:              "ghcr.io",
		"ghcr.io/a/b:1" + digest:            "ghcr.io",
		"localhost/x":                       "localhost",
		"localhost:5000":                    "docker.io", // the image localhost with the tag 5000
		"r.example:5000/x":                  "r.example:5000",
		"registry:5000/x:1":                 "registry:5000",
		"GHCR.io/a/b":                       "", // Compose compares names exactly
		strings.Repeat("a", 64):             "",
		"sha256:" + strings.Repeat("a", 64): "",
		"":                                  "",
		"not a reference":                   "",
		"[::1]:5000/x":                      "",
	} {
		if got := Of(ref); got != want {
			t.Errorf("Of(%q) = %q, want %q", ref, got, want)
		}
	}
}
