package registryauth

import (
	"slices"
	"testing"

	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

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

// FuzzRefusedServices feeds arbitrary output of Compose to refusedServices,
// which neither panics nor names anything but services of the project, sorted.
func FuzzRefusedServices(f *testing.F) {
	for _, s := range []string{compose5Denied, compose5Up, compose5Wrong, compose235Denied, compose235Wrong, compose224Denied, compose224Wrong,
		compose5Classic, compose235Classic, compose235ClassicWrong, compose224Classic, compose224ClassicWrong} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, stderr string) {
		services, sure := refusedServices(composeImages, []byte(stderr), dockerapi.RegistryDenied)
		if len(services) == 0 || !slices.IsSorted(services) {
			t.Fatalf("services %q (%t), want some, sorted", services, sure)
		}
		for _, s := range services {
			if composeImages[s] == "" {
				t.Fatalf("service %q is none of the project's", s)
			}
		}
	})
}
