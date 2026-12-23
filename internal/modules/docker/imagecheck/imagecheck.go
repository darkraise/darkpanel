// Package imagecheck decides whether a local image is the one its registry
// serves for its reference (M12 spec 5). The compare rule is the one Task 1's
// probe recorded on every harness OS, kept in testdata/digest.
package imagecheck

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/lazyregexp"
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
	ReasonSignIn        = "needs registry sign-in"
	ReasonSignInRefused = "registry sign-in refused"
	ReasonNoAccess      = "registry sign-in lacks access"
	ReasonNotFound      = "not found"
	ReasonRateLimited   = "rate limited"
	ReasonUnreachable   = "unreachable"
	// These two are about the host: no registry was asked.
	ReasonUnreadable          = "Docker cannot read the image"
	ReasonUnreadableContainer = "Docker cannot read the container"
)

// Reason is an error of a DistributionInspect that names the reason of the
// Unknown status it leads to.
type Reason string

func (r Reason) Error() string { return string(r) }

// ErrLockedOut stands beside ReasonRateLimited in the error of a
// DistributionInspect when the limit is one of some minutes: too many wrong
// sign-ins came from the host.
var ErrLockedOut = errors.New("locked out after too many wrong sign-ins")

// ReasonOf is the reason of the Unknown status of a reference whose registry
// answered err: the one in its chain, or else what the answer says.
func ReasonOf(err error) string {
	var known Reason
	if errors.As(err, &known) {
		return string(known)
	}
	switch answer, _ := dockerapi.ClassifyRegistry(err); answer {
	case dockerapi.AnswerRefused:
		return ReasonSignIn
	case dockerapi.AnswerNotFound, dockerapi.AnswerNoPlatform:
		return ReasonNotFound
	case dockerapi.AnswerRateLimited, dockerapi.AnswerLockedOut:
		return ReasonRateLimited
	}
	return ReasonUnreachable
}

// The image stores, as Store names them.
const (
	StoreContainerd = "containerd"
	StoreClassic    = "classic"
)

const (
	// Interval is how long a registry answer stands before a check without
	// force asks the registry again. It is an hour short of a day because a
	// daily check may come earlier in the day than the one before.
	Interval = 23 * time.Hour
	// RateLimitWait is how long a rate-limited reference waits.
	RateLimitWait = 6 * time.Hour
	// LockoutWait is how long a reference with ErrLockedOut waits.
	LockoutWait = 15 * time.Minute

	// maxImages is how many images a Result keeps for a reference.
	maxImages = 50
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

// The grammar of a reference, as Docker's own parser has it: names are
// lowercase, tags are not. Host is that of a registry's host.
const (
	domainPart    = `[a-z0-9](?:[a-z0-9-]*[a-z0-9])?`
	Host          = domainPart + `(?:\.` + domainPart + `)*`
	nameComponent = `[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*`
	maxName       = 255
)

var (
	namePattern = lazyregexp.New(`^(?:` + Host + `(?::[0-9]+)?/)?` +
		nameComponent + `(?:/` + nameComponent + `)*$`)
	tagPattern    = lazyregexp.New(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)
	digestPattern = lazyregexp.New(`^[a-z0-9]+:[0-9a-f]{32,}$`)
	idPattern     = lazyregexp.New(`^(sha256:)?[0-9a-f]{64}$`)
)

// Normalize returns ref in Docker's familiar form with its tag, "latest"
// when it names none: docker.io/library/nginx and nginx both become
// nginx:latest, so one image is checked once. ok is false for an image ID
// or a string that is no reference.
func Normalize(ref string) (string, bool) {
	if idPattern.MatchString(ref) {
		return "", false
	}
	name, digest, pinned := strings.Cut(ref, "@")
	tag := ""
	if colon := strings.LastIndex(name, ":"); colon > strings.LastIndex(name, "/") {
		name, tag = name[:colon], name[colon:]
		if !tagPattern.MatchString(tag[1:]) {
			return "", false
		}
	}
	if len(name) > maxName || !namePattern.MatchString(name) || pinned && !digestPattern.MatchString(digest) {
		return "", false
	}
	switch name = familiar(name); {
	case pinned:
		return name + tag + "@" + digest, true
	case tag == "":
		return name + ":latest", true
	default:
		return name + tag, true
	}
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
	Images                      []string  // the IDs of the images the host has had for the reference up to the registry's answer
	CheckedAt                   time.Time // the last registry request, or the check of a pinned or local image
	RetryAfter                  time.Time // zero unless the registry rate-limited the reference, or the sign-in to it changed since
}

// API is the part of the Engine a check reads.
type API interface {
	InspectImage(ctx context.Context, ref string) (dockerapi.ImageInspect, error)
	InspectImageIdentity(ctx context.Context, ref string) (dockerapi.ImageInspect, error)
	DistributionInspect(ctx context.Context, ref string) (dockerapi.Descriptor, error)
}

// Image holds the image id, which a container runs or a tag names now,
// against r: its status, and its digest in the registry's terms, "" when it
// has none. Without a registry answer that is r's own status. It asks no
// registry; the error is the Engine's.
func (r Result) Image(ctx context.Context, api API, id, store string) (status, digest string, err error) {
	if r.Status != Current && r.Status != UpdateAvailable {
		return r.Status, r.LocalDigest, nil
	}
	local := dockerapi.ImageInspect{ID: id}
	if store != StoreContainerd {
		// An image deleted under its container has no digest left to match.
		got, err := api.InspectImage(ctx, id)
		if err != nil && !dockerapi.IsNotFound(err) {
			return "", "", err
		}
		local.RepoDigests = got.RepoDigests
	}
	return r.compare(local, store), localDigest(local, r.Ref, store), nil
}

// compare is Compare with r's registry digest, except that an image which
// came to the host after the registry answered is Current: a pull brought
// it, and the registry may have moved on since.
func (r Result) compare(local dockerapi.ImageInspect, store string) string {
	if len(r.Images) > 0 && !slices.Contains(r.Images, local.ID) {
		return Current
	}
	return Compare(local, r.Ref, dockerapi.Descriptor{Digest: r.RegistryDigest}, store)
}

// IsLocal reports whether no registry has img. The containerd store gives
// every image RepoDigests, a local build too, so there only the identity
// tells; an Engine that reports none leaves the RepoDigests to decide.
func IsLocal(img dockerapi.ImageInspect) bool {
	if id := img.Identity; id != nil && len(id.Build)+len(id.Pull) > 0 {
		return len(id.Pull) == 0
	}
	return len(img.RepoDigests) == 0
}

// known is the images of now and those an earlier answer knew, newest first
// and at most maxImages: an undo runs an earlier image again, which is no
// newer for it.
func known(now, before []string) []string {
	out := make([]string, 0, len(now)+len(before))
	for _, id := range slices.Concat(now, before) {
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out[:min(len(out), max(len(now), maxImages))]
}

// due reports whether a check of ref asks the registry: always with force,
// otherwise when no registry answer stands, a rate limit's wait is over, the
// sign-in to the registry changed, or the last answer is older than Interval.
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

// Check answers ref's status under store. running holds the IDs of the
// images the containers of ref run: one of them stands in for an image
// whose tag was removed. prev is the reference's last result, havePrev
// false when there is none. present is false when no image of ref is on the
// host, which has nothing to update. A registry request is made only when
// due; otherwise the last registry answer is held against the local image
// as it is now, so a pulled update shows as current at once. The error is
// the Engine's or the context's, never the registry's.
func Check(ctx context.Context, api API, ref string, running []string, store string, prev Result, havePrev bool, now time.Time, force bool) (Result, bool, error) {
	if IsPinned(ref) {
		_, digest, _ := strings.Cut(ref, "@")
		return Result{Ref: ref, Status: Pinned, LocalDigest: digest, CheckedAt: now}, true, nil
	}
	local, err := api.InspectImageIdentity(ctx, ref)
	for i := 0; dockerapi.IsNotFound(err) && i < len(running); i++ {
		local, err = api.InspectImageIdentity(ctx, running[i])
	}
	if dockerapi.IsNotFound(err) {
		return Result{}, false, nil
	}
	if err != nil {
		return Result{}, false, err
	}
	if IsLocal(local) {
		return Result{Ref: ref, Status: Local, CheckedAt: now}, true, nil
	}
	r := Result{Ref: ref, LocalDigest: localDigest(local, ref, store)}
	if !due(prev, havePrev, now, force) {
		r.CheckedAt, r.RetryAfter, r.RegistryDigest, r.Images = prev.CheckedAt, prev.RetryAfter, prev.RegistryDigest, prev.Images
		if prev.Status == Unknown {
			r.Status, r.Reason = Unknown, prev.Reason
		} else {
			r.Status = r.compare(local, store)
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
		r.Status, r.Reason, r.Images = Unknown, ReasonOf(err), prev.Images
		switch {
		case errors.Is(err, ErrLockedOut):
			r.RetryAfter = now.Add(LockoutWait)
		case r.Reason == ReasonRateLimited:
			r.RetryAfter = now.Add(RateLimitWait)
		}
		return r, true, nil
	}
	r.RegistryDigest = desc.Digest
	r.Images = known(append([]string{local.ID}, running...), prev.Images)
	r.Status = Compare(local, ref, desc, store)
	return r, true, nil
}
