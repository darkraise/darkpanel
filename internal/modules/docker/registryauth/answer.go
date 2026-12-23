package registryauth

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// maxLogged is how many characters of an answer the log holds.
const maxLogged = 200

var addressPattern = lazyregexp.New(`[A-Za-z][A-Za-z0-9+.-]*://\S*`)

// Name is what a message calls registry, which is "" when Of finds none.
func Name(registry string) string {
	switch registry {
	case Hub:
		return "Docker Hub"
	case "":
		return "the registry"
	}
	return registry
}

// Unanswered is what a person reads when err, the Engine's about registry,
// leaves open whether the registry takes auth and has an image. A refusal and
// a missing image are answers and not for it. It neither quotes nor wraps err,
// in which a registry may repeat the password.
func (h *Host) Unanswered(registry string, auth dockerapi.RegistryAuth, err error) *errcode.Error {
	name := Name(registry)
	code, detail := errcode.DockerRegistryUnreachable, ""
	switch answer, status := dockerapi.ClassifyRegistry(err); answer {
	case dockerapi.AnswerNoAddress:
		detail = "no address was found for " + name + "; check the name"
	case dockerapi.AnswerNoConnection:
		detail = "nothing answered at " + name
	case dockerapi.AnswerBlocked:
		detail = "a proxy or firewall between this host and " + name + " refused the request; check the proxy that Docker uses on this host"
	case dockerapi.AnswerBusy:
		detail = fmt.Sprintf("%s answers with HTTP %d; try again later", name, status)
	case dockerapi.AnswerRateLimited:
		detail = name + " takes no more requests for now; try again later"
	case dockerapi.AnswerLockedOut:
		detail = name + " has locked this user or this host's address out for some minutes after too many wrong sign-ins; try again later"
	case dockerapi.AnswerCertificate:
		detail = "Docker does not trust the certificate of " + name + "; put its CA certificate into /etc/docker/certs.d/" + registry + "/ca.crt on the host"
		if registry == Hub {
			// Docker reads no certs.d for it.
			detail = "Docker does not trust the certificate that it was shown for Docker Hub; " +
				"if a proxy or firewall opens the connection, add its CA certificate to those of the host and restart Docker"
		}
	case dockerapi.AnswerPlainHTTP:
		detail = name + " answers without TLS, which Docker takes only from a registry that insecure-registries in /etc/docker/daemon.json names"
	case dockerapi.AnswerNotRegistry:
		code, detail = errcode.DockerRegistryInvalid, fmt.Sprintf("%s answered the sign-in with HTTP %d; check the name, the user and the password", name, status)
		if status == http.StatusNotFound {
			detail = fmt.Sprintf("%s answered, but not as a container registry (HTTP %d)", name, status)
		}
	default:
		h.logAnswer(registry, auth, err)
		detail = "Docker could not ask " + name + "; the agent's log has its answer"
	}
	return errcode.New(code, detail)
}

// logAnswer keeps an answer that has no text of its own, without auth.
func (h *Host) logAnswer(registry string, auth dockerapi.RegistryAuth, err error) {
	h.env.Log.Warn("docker: a request to a registry failed on the host", "registry", registry, "answer", loggable(err, auth))
}

// loggable is what err says, on one line, without addresses and without auth
// in any form that it is sent in or repeated in.
func loggable(err error, auth dockerapi.RegistryAuth) string {
	var hidden []string
	for _, s := range []string{auth.Username + ":" + auth.Password, auth.Password, auth.Username} {
		if s == "" || s == ":" {
			continue
		}
		hidden = append(hidden, escaped(s), escaped(base64.RawStdEncoding.EncodeToString([]byte(s))), escaped(base64.RawURLEncoding.EncodeToString([]byte(s))))
	}
	text := err.Error()
	// The sign-in goes first: an address ends at a space, which it may hold.
	if len(hidden) > 0 {
		text = regexp.MustCompile("(?i)"+strings.Join(hidden, "|")).ReplaceAllLiteralString(text, "[redacted]")
	}
	text = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, addressPattern.ReplaceAllString(text, "[address]"))
	if r := []rune(text); len(r) > maxLogged {
		text = string(r[:maxLogged])
	}
	return text
}

// escaped is a pattern for s, to be matched regardless of case, however the text
// that holds it is written: as an address, JSON, HTML or a string of Go. Each
// escapes other characters, and none the letters and digits of ASCII.
func escaped(s string) string {
	var p strings.Builder
	for _, r := range s {
		if r < utf8.RuneSelf && (unicode.IsLetter(r) || unicode.IsDigit(r)) {
			p.WriteRune(r)
			continue
		}
		fmt.Fprintf(&p, `(?:\\*%s|&#(?:%d|x%x);|`, regexp.QuoteMeta(string(r)), r, r)
		for _, b := range []byte(string(r)) {
			fmt.Fprintf(&p, "%%%02x", b)
		}
		p.WriteByte('|')
		for _, unit := range utf16.Encode([]rune{r}) {
			fmt.Fprintf(&p, `\\+u%04x`, unit)
		}
		if name := entities[r]; name != "" {
			p.WriteString("|" + name)
		}
		p.WriteByte(')')
	}
	return p.String()
}

// entities are the names that HTML has for a character, and the plus that
// stands for a space in a query.
var entities = map[rune]string{'&': "&amp;", '<': "&lt;", '>': "&gt;", '"': "&quot;", '\'': "&apos;", ' ': `\+`}
