package dockerapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/darkraise/darkpanel/internal/lazyregexp"
)

// RegistryAuth is a sign-in to a registry. ServerAddress is the registry's
// host with its port, https://index.docker.io/v1/ for Docker Hub. The zero
// value sends none.
type RegistryAuth struct{ Username, Password, ServerAddress string }

// String keeps the sign-in out of what %v and %s make of it, which the text log
// writes too. %#v and JSON show it.
func (RegistryAuth) String() string { return "[redacted]" }

// wire is the sign-in as the Engine reads it.
func (a RegistryAuth) wire() map[string]string {
	return map[string]string{"username": a.Username, "password": a.Password, "serveraddress": a.ServerAddress}
}

// header is the value of X-Registry-Auth.
func (a RegistryAuth) header() string {
	b, _ := json.Marshal(a.wire())
	return base64.URLEncoding.EncodeToString(b)
}

// CheckAuth has the daemon ask the registry of auth whether it takes the
// sign-in. Some registries take every one. The text of its error is the
// registry's, which may repeat the password: read it with ClassifyRegistry,
// and neither show nor log it.
func (c *Client) CheckAuth(ctx context.Context, auth RegistryAuth) error {
	_, err := c.call(ctx, request{method: http.MethodPost, path: "/auth", body: auth.wire()}, nil)
	return err
}

// RegistryAnswer is what the Engine's failure says of a registry.
type RegistryAnswer string

// The answers of ClassifyRegistry.
const (
	AnswerLockedOut    RegistryAnswer = "locked out"     // too many wrong sign-ins of the user or the address
	AnswerRateLimited  RegistryAnswer = "rate limited"   // no more requests for now
	AnswerBlocked      RegistryAnswer = "blocked"        // a proxy or a firewall answered in its place
	AnswerRefused      RegistryAnswer = "refused"        // not with this sign-in, or not without one
	AnswerBusy         RegistryAnswer = "busy"           // HTTP 5xx
	AnswerPlainHTTP    RegistryAnswer = "plain HTTP"     // no TLS, which the daemon was not told to expect
	AnswerCertificate  RegistryAnswer = "certificate"    // a certificate the daemon does not trust
	AnswerNoAddress    RegistryAnswer = "no address"     // its name has none
	AnswerNoConnection RegistryAnswer = "no connection"  // nothing answered, or not in time
	AnswerNotRegistry  RegistryAnswer = "not a registry" // HTTP 4xx to a sign-in
	AnswerNotFound     RegistryAnswer = "not found"      // no such image
	AnswerNoPlatform   RegistryAnswer = "no platform"    // it has the image, but not for the platform of the host
	AnswerNoSpace      RegistryAnswer = "no space"       // the disk of the host has no room for the image
	AnswerOther        RegistryAnswer = "other"          // the Engine's own failure
)

// The Engine tells what a registry answered by its status and its words alone,
// and an older one by 500 and its words. What stands behind the address of a
// request, or behind a download that failed, came from the registry's token
// server, from the connection, or from a proxy that refused it: then it is the
// rest of the proxy's status line, which holds any text or none. The words of a
// registry start with the code of its error.
var (
	registryNames      = lazyregexp.New(`"[^"]*"|https?://\S+`)
	registryPage       = lazyregexp.New(`<(?:!doctype|html|head|body)\b`)
	registryOwnPage    = lazyregexp.New(`(?m)^unauthorized: <`)
	registryProxy      = lazyregexp.New(`proxyconnect|proxy authentication required|unknown status code|tls: access denied|failed with status: 40[37]\b`)
	registryReply      = lazyregexp.New(`(?s)^.*(?:\b(?:Get|Head|Post) "[^"]*"|download failed after attempts=\d+):\s*(.*)$`)
	registryStatusLine = lazyregexp.New(`^(?:[A-Z][a-z]|$)`)
	registryCode       = lazyregexp.New(`^(?:(?:unauthorized|denied|unknown|errors)(?::|$)|no basic auth credentials|error parsing HTTP )`)
	registryRefusal    = lazyregexp.New(`(?:^|[\s:])` + registryRefusals + `(?:$|[\s:,.])`)
	registryRefused    = lazyregexp.New(`^` + registryRefusals + `(?:$|[\s:,.])`)
	registryBusy       = lazyregexp.New(`(?:status:|request to)\s+(5\d\d)\b`)
	registryStatus     = lazyregexp.New(`failed with status: (4\d\d)\b`)
	registryOrigin     = lazyregexp.New(`/v2/|registry|pull access|requested access|resolve reference|docker login|basic auth`)
	registryMissing    = lazyregexp.New(`resolve reference|manifest unknown|name unknown|^manifest for `)
	composeErrorHead   = lazyregexp.New(`^.*?(?: Error (?:Error response from daemon: )?|daemon: )`)
)

const registryRefusals = `(?:unauthorized|denied|forbidden|not authorized|authentication (?:is )?required|no basic auth credentials|` +
	`authorization failed|authentication failed|incorrect username or password|error parsing http 40[13])`

// ClassifyRegistry reads what a registry answered from the error of CheckAuth,
// DistributionInspect or a pull. httpStatus is the registry's own, for
// AnswerBusy and AnswerNotRegistry alone.
func ClassifyRegistry(err error) (answer RegistryAnswer, httpStatus int) {
	var (
		re *RegistryError
		ae *APIError
		pe *pullError
	)
	switch {
	case errors.As(err, &re):
		return classifyRegistry(re.Status, re.Message)
	case errors.As(err, &ae):
		return classifyRegistry(ae.StatusCode, ae.Message)
	case errors.As(err, &pe):
		return classifyRegistry(0, pe.message)
	case errors.Is(err, context.DeadlineExceeded):
		return AnswerNoConnection, 0
	}
	return AnswerOther, 0
}

func classifyRegistry(status int, message string) (answer RegistryAnswer, httpStatus int) {
	message = strings.TrimSpace(message)
	lower := strings.ToLower(message)
	// An image, a path or a user may be called anything, and the operating
	// system has words of its own for what the Engine may not do.
	text := strings.ReplaceAll(registryNames.ReplaceAllString(lower, " "), "permission denied", " ")
	holds := func(words ...string) bool {
		return slices.ContainsFunc(words, func(w string) bool { return strings.Contains(text, w) })
	}
	reply := registryReply.FindStringSubmatch(message)
	refusal := registryRefusal.MatchString(text)
	switch {
	case strings.HasPrefix(lower, "authorization denied by plugin "):
		return AnswerOther, 0
	case holds("no space left on device", "disk quota exceeded"):
		return AnswerNoSpace, 0
	case holds("no matching manifest for", "no match for platform", "not provide the specified platform", "cannot be used on this platform"):
		return AnswerNoPlatform, 0
	case holds("too many failed login attempts"):
		return AnswerLockedOut, 0
	case status == http.StatusTooManyRequests, holds("toomanyrequests", "too many requests", "rate limit"):
		return AnswerRateLimited, 0
	// A server that looks at the password in front of the registry says its 401
	// with a page as well, which arrives without an address before it. Any other
	// page is a firewall's.
	case registryPage.MatchString(lower) && !registryOwnPage.MatchString(lower),
		registryProxy.MatchString(text), reply != nil && registryStatusLine.MatchString(reply[1]):
		return AnswerBlocked, 0
	case status == http.StatusUnauthorized, status == http.StatusForbidden, refusal && (reply == nil || registryCode.MatchString(reply[1])):
		return AnswerRefused, 0
	}
	if m := registryBusy.FindStringSubmatch(text); m != nil {
		n, _ := strconv.Atoi(m[1])
		return AnswerBusy, n
	}
	switch {
	case holds("server gave http response to https client"):
		return AnswerPlainHTTP, 0
	case holds("x509:", "tls: failed to verify"):
		return AnswerCertificate, 0
	case holds("no such host", "server misbehaving", "temporary failure in name resolution"):
		return AnswerNoAddress, 0
	case holds("dial tcp", "connection refused", "connection reset", "timeout", "deadline exceeded"), strings.HasSuffix(text, "eof"):
		return AnswerNoConnection, 0
	case refusal: // but not in the words of a registry
		return AnswerBlocked, 0
	}
	if m := registryStatus.FindStringSubmatch(text); m != nil {
		n, _ := strconv.Atoi(m[1])
		return AnswerNotRegistry, n
	}
	if status == http.StatusNotFound || holds("manifest unknown", "name unknown", "not found", "does not exist") {
		return AnswerNotFound, 0
	}
	return AnswerOther, 0
}

// RegistryMissing reports whether line, one that Compose wrote to stderr, says that
// a registry has no such image.
func RegistryMissing(line string) bool {
	text := strings.TrimPrefix(line, composeErrorHead.FindString(line))
	answer, _ := classifyRegistry(0, text)
	return answer == AnswerNotFound && registryMissing.MatchString(text)
}

// RegistryDenied reports whether line, one that Compose wrote to stderr, says
// that a registry refused an image or a sign-in.
func RegistryDenied(line string) bool {
	text := strings.TrimPrefix(line, composeErrorHead.FindString(line))
	switch answer, _ := classifyRegistry(0, text); answer {
	case AnswerLockedOut:
		return true
	case AnswerRefused:
		// Other parts of the Engine refuse things too, such as a plugin.
		text = strings.ToLower(text)
		return registryRefused.MatchString(text) || registryOrigin.MatchString(text)
	}
	return false
}
