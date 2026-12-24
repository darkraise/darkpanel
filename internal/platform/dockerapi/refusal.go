package dockerapi

import (
	"errors"
	"strconv"
	"strings"
	"unicode"

	"github.com/darkraise/darkpanel/internal/lazyregexp"
)

// maxReason cuts the daemon's own words in Reason.
const maxReason = 500

// IsAnswer reports whether err is an answer of the daemon, whatever its
// status: the call has ended. Unlike a 4xx answer (IsClientError), a 5xx one
// does not say whether the call changed anything before it failed.
func IsAnswer(err error) bool {
	var e *APIError
	return errors.As(err, &e)
}

var (
	// takenPort is what the daemon says of a host port that another program or
	// container has: "Bind for 0.0.0.0:80 failed: port is already allocated" and
	// "failed to bind host port 0.0.0.0:80/tcp: address already in use", which
	// some releases follow with the container's own address and port. The groups of
	// an IPv6 address without brackets look like ports, so its port is only known
	// where the word after it is.
	takenPort = lazyregexp.New(`(?:[Bb]ind for|bind (?:host )?port(?: for)?|listen (?:tcp|udp|sctp)[46]?) ` +
		`(?:(?:\[[^\]\s]*\]|\d{1,3}(?:\.\d{1,3}){3}|):(\d{1,5})(?:[/: ][^\n]*)?|[0-9a-fA-F:.]*:(\d{1,5}) failed[^\n]*)` +
		`(?:address already in use|port is already allocated)`)

	secretOption = lazyregexp.New(`(?i)((?:pass(?:word|wd)?|secret|token|credentials?)=)[^\s,;"']+`)
	longID       = lazyregexp.New(`\b([0-9a-f]{12})[0-9a-f]{52}\b`)
	urlUserinfo  = lazyregexp.New(`://[^/\s"'@]+@`)
)

// TakenPort returns the host port that text, an answer of the daemon or what
// Compose printed of one, says is in use, or "" when it names none.
func TakenPort(text string) string {
	if m := takenPort.FindStringSubmatch(text); m != nil {
		return m[1] + m[2]
	}
	return ""
}

// Reason is why the daemon refused or failed the call that err ended, on one
// line and cut to a length a person reads, or "" when err is no answer. The value of a password option and the user part of a URL, which a
// volume driver quotes, are left out.
func Reason(err error) string {
	var e *APIError
	if !errors.As(err, &e) {
		return ""
	}
	if port := TakenPort(e.Message); port != "" {
		return "port " + port + " is already in use on this host; stop what uses it, or publish another port"
	}
	clean := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(e.Message, ""))
	s := strings.Join(strings.Fields(clean), " ")
	s = secretOption.ReplaceAllString(s, "${1}[redacted]")
	s = urlUserinfo.ReplaceAllString(s, "://[redacted]@")
	s = longID.ReplaceAllString(s, "${1}")
	if s == "" {
		return "Docker answered with status " + strconv.Itoa(e.StatusCode) + " and gave no reason"
	}
	if r := []rune(s); len(r) > maxReason {
		s = strings.TrimSpace(string(r[:maxReason])) + "…"
	}
	return "Docker answered: " + s
}
