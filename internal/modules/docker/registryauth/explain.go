package registryauth

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
	"github.com/darkraise/darkpanel/internal/modules/docker/imagecheck"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

const (
	// maxServices and maxClauses bound what a message lists of the services of
	// a registry and of the registries. maxService cuts the name of a service,
	// which a Git repository may have made up.
	maxServices = 3
	maxClauses  = 3
	maxService  = 60
)

// Explain says what a failed run of Compose comes down to in whose stderr
// dockerapi.RegistryDenied found a refusal. what names the project and images
// are the references of its services, with those of a service's volumes and hooks
// under names such as "web:volume 0". err is the answer to the reader, and again
// says that a second run may go better: it is sent other sign-ins than this one,
// which had those of the last Sync.
//
// Compose gives up at the first refusal, so another registry may be about to
// refuse too. Each registry of the project that has a sign-in is asked about it,
// all at once, and one more run is enough for all of them.
func (h *Host) Explain(ctx context.Context, what string, images map[string]string, stderr []byte) (again bool, err error) {
	logins, err := h.load(ctx, h.env.DB.Read())
	if err != nil {
		return false, err
	}
	stored := map[string]*Login{}
	for _, image := range images {
		stored[Of(image)] = nil
	}
	for i, l := range logins {
		if _, ok := stored[l.Registry]; ok {
			stored[l.Registry] = &logins[i]
		}
	}
	registries := slices.Sorted(maps.Keys(stored))
	h.mu.Lock()
	given := h.given
	h.mu.Unlock()
	asked := make([]request, len(registries))
	for i, r := range registries {
		asked[i] = request{given[r], stored[r]}
	}
	verdicts := h.judgeAll(ctx, asked)
	if ctx.Err() != nil {
		return false, fmt.Errorf("registryauth: ask about the images of %s: %w", what, ctx.Err())
	}

	services, sure := refusedServices(images, stderr, dockerapi.RegistryDenied)
	var refused, open, names []string
	for i, r := range registries {
		of := slices.DeleteFunc(slices.Clone(services), func(s string) bool { return Of(images[s]) != r })
		if len(of) == 0 {
			continue
		}
		v := verdicts[i]
		again = again || v.again
		names = append(names, Name(r))
		if v.open != nil {
			open = append(open, v.open.Detail)
			continue
		}
		refused = append(refused, h.words(ctx, Name(r)+" refused "+imageOf(of, images)+" in "+what, r, v.refusal))
	}
	switch {
	case !sure && len(names) > 1:
		step := "an admin can see the sign-ins under Registries on the host's Docker tab"
		if h.moduleOff(ctx) {
			step = enableModule
		}
		return again, errcode.New(errcode.DockerRegistryRefused, list(names, "or", maxClauses)+" refused an image of "+what+
			", and Compose does not say which of them; "+step)
	case len(refused) > 0:
		return again, errcode.New(errcode.DockerRegistryRefused, strings.Join(refused[:min(len(refused), maxClauses)], ". "))
	}
	return again, errcode.New(errcode.DockerRegistryUnreachable, strings.Join(open[:min(len(open), maxClauses)], ". "))
}

var (
	// failedLine is what Compose writes of a pull that failed: release 5 names
	// the image, as the files do, and release 2 the service or its volume.
	failedLine = lazyregexp.New(`^\s*(Image )?(\S+(?::volume \d+)?)\s+Error\b`)
	// inRefusal are the words of a refusal that can name an image, and inAddress
	// is the image in an address of its registry.
	inRefusal = lazyregexp.New(`denied for ([^\s"',]+)|[^\s"',]+/[^\s"',]+`)
	inAddress = lazyregexp.New(`^https?://([^/]+)/v2/(.+)/(?:manifests|blobs)/`)
)

// Missing says of which services the registry does not have the image, by what
// Compose wrote. images are as for Explain. It names no image, since its name may
// hold a secret.
func Missing(images map[string]string, stderr []byte) string {
	of := "an image of the project"
	if services, sure := refusedServices(images, stderr, dockerapi.RegistryMissing); sure || len(services) == 1 {
		of = imageOf(services, images)
	}
	return "the registry does not have " + of + "; check its name and its tag, the part after the colon"
}

// refusedServices are the services, sorted, whose image a registry refused by
// what Compose wrote, in the lines that says is true of. A refusal that names an image is sure. Without one, sure is
// false and they are those whose pull failed: release 2 writes the first failure
// for each service whose pull it then cancelled. Without those they are all.
func refusedServices(images map[string]string, stderr []byte, says func(line string) bool) (services []string, sure bool) {
	named, failed := map[string]bool{}, map[string]bool{}
	for line := range strings.Lines(string(stderr)) {
		line = strings.TrimRight(line, "\r\n")
		denied, mark := says(line), failedLine.FindStringSubmatch(line)
		if mark != nil {
			failed[mark[2]] = true
		}
		if !denied {
			continue
		}
		if mark != nil && mark[1] != "" {
			named[imagecheck.Repository(mark[2])] = true
		}
		for _, found := range inRefusal.FindAllStringSubmatch(line, -1) {
			word := strings.TrimRight(cmp.Or(found[1], found[0]), ":.")
			if m := inAddress.FindStringSubmatch(word); m != nil {
				word = strings.Replace(m[1], "registry-1.docker.io", Hub, 1) + "/" + m[2]
			}
			named[imagecheck.Repository(word)] = true
		}
	}
	of := func(refused func(image string) bool) []string {
		var out []string
		for _, s := range slices.Sorted(maps.Keys(images)) {
			if refused(images[s]) {
				out = append(out, s)
			}
		}
		return out
	}
	if services = of(func(image string) bool { return named[imagecheck.Repository(image)] }); len(services) > 0 {
		return services, true
	}
	// Services of one image are pulled once, for one of them.
	pulled := map[string]bool{}
	for s, image := range images {
		pulled[image] = pulled[image] || failed[s] || failed[image]
	}
	if services = of(func(image string) bool { return pulled[image] }); len(services) == 0 {
		services = of(func(string) bool { return true })
	}
	return services, false
}

// imageOf is what a message says that a registry refused of services.
func imageOf(services []string, images map[string]string) string {
	names := make([]string, len(services))
	image := "the image"
	for i, s := range services {
		name, part, ofPart := strings.Cut(s, ":")
		if names[i] = name; len(name) > maxService {
			names[i] = strings.ToValidUTF8(name[:maxService], "") + "…"
		}
		if ofPart {
			part, _, _ = strings.Cut(part, " ")
			names[i] += "'s " + part
		}
		if images[s] != images[services[0]] {
			image = "an image"
		}
	}
	if len(names) == 1 {
		return image + " of service " + names[0]
	}
	return image + " of services " + list(names, "and", maxServices)
}

// list is items as a sentence has them, with a count of those over limit.
func list(items []string, last string, limit int) string {
	if more := len(items) - limit; more > 0 {
		items = append(slices.Clone(items[:limit]), fmt.Sprintf("%d more", more))
	}
	if n := len(items) - 1; n > 0 {
		return strings.Join(items[:n], ", ") + " " + last + " " + items[n]
	}
	return items[0]
}

// TryAgain reports whether an automatic attempt that ended with code, as the
// change changeID, is worth another for the same version: a registry refused it,
// and a sign-in became usable since it began. One that did while it ran counts
// too, since the attempt may have asked before.
func TryAgain(ctx context.Context, q querier, code, changeID string) (again bool, err error) {
	if code != string(errcode.DockerRegistryRefused) {
		return false, nil
	}
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM docker_registry_logins l JOIN core_changes c ON c.id = ?
		WHERE l.usable_since > c.created_at)`, changeID).Scan(&again); err != nil {
		return false, fmt.Errorf("registryauth: read since when the sign-ins can be used: %w", err)
	}
	return again, nil
}
