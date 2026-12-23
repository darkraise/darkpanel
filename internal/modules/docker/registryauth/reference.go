// Package registryauth holds the sign-ins of a host to its container
// registries: sealed rows, and the Docker configuration that is written from
// them for Compose. The docker module lists and changes them; the modules that
// pull images use them.
package registryauth

import (
	"strconv"
	"strings"

	"github.com/darkraise/darkpanel/internal/lazyregexp"
	"github.com/darkraise/darkpanel/internal/modules/docker/imagecheck"
)

// Hub is Docker Hub, the registry of an image that names none.
const Hub = "docker.io"

// maxRegistry leaves room for "/" and one letter in the 255 characters that
// the name of an image may have.
const maxRegistry = 253

var hostPattern = lazyregexp.New(`^` + imagecheck.Host + `$`)

// webAddresses are what people type for a registry that has another name.
var webAddresses = map[string]string{
	"github.com": "GitHub's registry is ghcr.io",
	"gitlab.com": "GitLab's registry is registry.gitlab.com",
	"docker.com": "Docker Hub is " + Hub,
}

// Normalize is the registry that a person means by typed: its host, with its
// port if it has one. problem is what is wrong with typed when it names none.
func Normalize(typed string) (registry, problem string) {
	name := strings.ToLower(strings.TrimSpace(typed))
	name = strings.TrimPrefix(strings.TrimPrefix(name, "https://"), "http://")
	name = strings.TrimRight(name, "/")
	switch name {
	case "index.docker.io", "index.docker.io/v1", "hub.docker.com":
		return Hub, ""
	}
	name, _, path := strings.Cut(name, "/")
	if problem := webAddresses[strings.TrimPrefix(name, "www.")]; problem != "" {
		return "", problem
	}
	host, port, hasPort := strings.Cut(name, ":")
	switch n, _ := strconv.Atoi(port); {
	case path:
		return "", "name the registry without a path, such as ghcr.io"
	case host != "localhost" && !hasPort && !strings.Contains(host, "."):
		return "", "a registry's name has a dot or a port, such as registry.example.com"
	case len(name) > maxRegistry, !hostPattern.MatchString(host), hasPort && (n < 1 || n > 65535 || strconv.Itoa(n) != port):
		return "", "a registry's name is a host with an optional port, such as registry.example.com:5000"
	}
	return name, ""
}

// Of is the registry of an image reference by Docker's rules: its first part
// when that holds a dot or a colon or is localhost, and Docker Hub otherwise.
// It is "" for an image ID and for what is no reference.
func Of(ref string) string {
	if _, ok := imagecheck.Normalize(ref); !ok {
		return ""
	}
	first, _, ok := strings.Cut(ref, "/")
	switch {
	case !ok, first == "index.docker.io", first != "localhost" && !strings.ContainsAny(first, ".:"):
		return Hub
	}
	return first
}

// Key is what registry is called in Docker's configuration and in the sign-in
// that the Engine takes.
func Key(registry string) string {
	if registry == Hub {
		return "https://index.docker.io/v1/"
	}
	return registry
}
