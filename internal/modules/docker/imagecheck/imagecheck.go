// Package imagecheck decides whether a local image is the one its registry
// serves for its reference (M12 spec 5). The compare rule is the one Task 1's
// probe recorded on every harness OS, kept in testdata/digest.
package imagecheck

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// The statuses of a reference.
const (
	Current         = "current"
	UpdateAvailable = "update_available"
	Pinned          = "pinned"
	Local           = "local"
	Unknown         = "unknown"
)

// The reasons of an Unknown status.
const (
	ReasonSignIn      = "needs registry sign-in"
	ReasonNotFound    = "not found"
	ReasonRateLimited = "rate limited"
	ReasonUnreachable = "unreachable"
)

// The image stores, as Store names them.
const (
	StoreContainerd = "containerd"
	StoreClassic    = "classic"
)

const (
	// Interval is how long a registry answer stands before a check without
	// force asks the registry again.
	Interval = 24 * time.Hour
	// RateLimitWait is how long a rate-limited reference waits.
	RateLimitWait = 6 * time.Hour
)

// Store names the image store /info describes: the containerd store reports
// its snapshotter in the driver status, the classic store does not.
func Store(info dockerapi.SystemInfo) string {
	for _, kv := range info.DriverStatus {
		if kv[1] == "io.containerd.snapshotter.v1" {
			return StoreContainerd
		}
	}
	return StoreClassic
}

// Compare answers Current when local is the image registry describes for
// ref, else UpdateAvailable. Under the containerd store the image ID is the
// registry digest; under the classic store it is not, and the RepoDigests
// entry of ref's repository is.
func Compare(local dockerapi.ImageInspect, ref string, registry dockerapi.Descriptor, store string) string {
	if registry.Digest == "" {
		return UpdateAvailable
	}
	if store == StoreContainerd {
		if local.ID == registry.Digest {
			return Current
		}
		return UpdateAvailable
	}
	repo := Repository(ref)
	for _, rd := range local.RepoDigests {
		name, digest, ok := strings.Cut(rd, "@")
		if ok && digest == registry.Digest && Repository(name) == repo {
			return Current
		}
	}
	return UpdateAvailable
}

// localDigest is the digest of local that Compare holds against the
// registry's: the image ID under containerd, the RepoDigests entry of ref's
// repository under the classic store, "" when it has none.
func localDigest(local dockerapi.ImageInspect, ref, store string) string {
	if store == StoreContainerd {
		return local.ID
	}
	repo := Repository(ref)
	for _, rd := range local.RepoDigests {
		if name, digest, ok := strings.Cut(rd, "@"); ok && Repository(name) == repo {
			return digest
		}
	}
	return ""
}

var (
	refPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._/:@-]*$`)
	idPattern  = regexp.MustCompile(`^(sha256:)?[0-9a-f]{64}$`)
)

// Normalize returns ref in Docker's familiar form with its tag, "latest"
// when it names none: docker.io/library/nginx and nginx both become
// nginx:latest, so one image is checked once. ok is false for an image ID
// or a string that is no reference.
func Normalize(ref string) (string, bool) {
	if !refPattern.MatchString(ref) || idPattern.MatchString(ref) {
		return "", false
	}
	name, digest, pinned := strings.Cut(ref, "@")
	tag := ""
	if slash := strings.LastIndex(name, "/"); !pinned {
		if colon := strings.LastIndex(name, ":"); colon > slash {
			name, tag = name[:colon], name[colon+1:]
		}
		if tag == "" {
			tag = "latest"
		}
	}
	name = familiar(name)
	if name == "" {
		return "", false
	}
	if pinned {
		return name + "@" + digest, true
	}
	return name + ":" + tag, true
}

// familiar drops Docker Hub's domain and its library/ namespace.
func familiar(name string) string {
	first, rest, ok := strings.Cut(name, "/")
	if ok && (first == "docker.io" || first == "index.docker.io") {
		name = rest
	}
	if first, rest, ok := strings.Cut(name, "/"); ok && first == "library" && !strings.Contains(rest, "/") {
		name = rest
	}
	return name
}

// Repository is ref's familiar name without its tag or digest.
func Repository(ref string) string {
	name, _, _ := strings.Cut(ref, "@")
	if colon := strings.LastIndex(name, ":"); colon > strings.LastIndex(name, "/") {
		name = name[:colon]
	}
	return familiar(name)
}

// IsPinned reports whether ref names its image by digest.
func IsPinned(ref string) bool { return strings.Contains(ref, "@") }

// Result is one reference's check.
type Result struct {
	Ref, Status, Reason         string
	LocalDigest, RegistryDigest string
	CheckedAt                   time.Time // the last registry request, or the check of a pinned or local image
	RetryAfter                  time.Time // zero unless the registry rate-limited the reference
}

// API is the part of the Engine a check reads.
type API interface {
	InspectImage(ctx context.Context, ref string) (dockerapi.ImageInspect, error)
	DistributionInspect(ctx context.Context, ref string) (dockerapi.Descriptor, error)
}

// due reports whether a check of ref asks the registry: always with force,
// otherwise when no registry answer stands, a rate limit's wait is over, or
// the last answer is a day old.
func due(prev Result, havePrev bool, now time.Time, force bool) bool {
	switch {
	case force || !havePrev || prev.Status == Pinned || prev.Status == Local:
		return true
	case !prev.RetryAfter.IsZero():
		return !now.Before(prev.RetryAfter)
	default:
		return now.Sub(prev.CheckedAt) >= Interval
	}
}

// Check answers ref's status under store. prev is the reference's last
// result, havePrev false when there is none. present is false when no image
// of ref is on the host, which has nothing to update. A registry request is
// made only when due; otherwise the last registry digest is held against
// the local image as it is now, so a pulled update shows as current at once.
// The error is the Engine's or the context's, never the registry's.
func Check(ctx context.Context, api API, ref, store string, prev Result, havePrev bool, now time.Time, force bool) (Result, bool, error) {
	if IsPinned(ref) {
		_, digest, _ := strings.Cut(ref, "@")
		return Result{Ref: ref, Status: Pinned, LocalDigest: digest, CheckedAt: now}, true, nil
	}
	local, err := api.InspectImage(ctx, ref)
	var ae *dockerapi.APIError
	if errors.As(err, &ae) && ae.StatusCode == http.StatusNotFound {
		return Result{}, false, nil
	}
	if err != nil {
		return Result{}, false, err
	}
	if len(local.RepoDigests) == 0 {
		return Result{Ref: ref, Status: Local, CheckedAt: now}, true, nil
	}
	r := Result{Ref: ref, LocalDigest: localDigest(local, ref, store)}
	if !due(prev, havePrev, now, force) {
		r.CheckedAt, r.RetryAfter, r.RegistryDigest = prev.CheckedAt, prev.RetryAfter, prev.RegistryDigest
		if prev.Status == Unknown {
			r.Status, r.Reason = Unknown, prev.Reason
		} else {
			r.Status = Compare(local, ref, dockerapi.Descriptor{Digest: prev.RegistryDigest}, store)
		}
		return r, true, nil
	}
	r.CheckedAt = now
	desc, err := api.DistributionInspect(ctx, ref)
	if err != nil {
		if ctx.Err() != nil {
			return Result{}, false, ctx.Err()
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return Result{}, false, err
		}
		r.Status, r.Reason = Unknown, ReasonUnreachable
		var re *dockerapi.RegistryError
		if errors.As(err, &re) {
			switch re.Status {
			case http.StatusUnauthorized, http.StatusForbidden:
				r.Reason = ReasonSignIn
			case http.StatusNotFound:
				r.Reason = ReasonNotFound
			case http.StatusTooManyRequests:
				r.Reason, r.RetryAfter = ReasonRateLimited, now.Add(RateLimitWait)
			}
		}
		return r, true, nil
	}
	r.RegistryDigest = desc.Digest
	r.Status = Compare(local, ref, desc, store)
	return r, true, nil
}
