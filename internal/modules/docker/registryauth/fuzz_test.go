package registryauth

import "testing"

// FuzzReference feeds an arbitrary string to Normalize and Of: neither
// panics, Normalize gives either a registry or a problem, a normalised registry
// normalises to itself, and an image of it is found to be its own.
func FuzzReference(f *testing.F) {
	for _, s := range []string{"https://index.docker.io/v1/", "ghcr.io", "registry.example.com:5000", "localhost", "a:1", "GitHub.com", "[::1]:5000", "nginx@sha256:0", "x/y:1"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		Of(s)
		registry, problem := Normalize(s)
		if (registry == "") == (problem == "") {
			t.Fatalf("Normalize(%q) = %q, %q", s, registry, problem)
		}
		if registry == "" {
			return
		}
		if again, problem := Normalize(registry); again != registry || problem != "" {
			t.Fatalf("Normalize(%q) = %q, which normalises to %q, %q", s, registry, again, problem)
		}
		if got := Of(registry + "/a:1"); got != registry {
			t.Fatalf("an image of %q is of %q", registry, got)
		}
	})
}
