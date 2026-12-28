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

// causes are common reasons of the daemon in words that hold nothing of its
// own. The first that matches is the cause.
var causes = []struct {
	says *lazyregexp.Regexp
	why  string
}{
	{lazyregexp.New(`(?i)pool overlaps with other one on this address space`), "the subnet overlaps with that of another network"},
	{lazyregexp.New(`all predefined address pools have been fully subnetted`), "Docker has no free subnet left for a network; remove networks that nothing uses"},
	{lazyregexp.New(`cannot assign requested address`), "an address that a port is published on is none of this host's"},
	{lazyregexp.New(`chdir to cwd|current working directory is outside of container mount namespace`), "the container's working directory does not exist or cannot be entered"},
	{lazyregexp.New(`exec format error|does not provide the specified platform|does not match the (?:specified|detected host) platform`), "the image is not made for the platform of this host"},
	// Without the container's process, it is a program of the host that is missing, such as runc.
	{lazyregexp.New(`(?s)container process.*exec: .*: (?:executable file not found in \$PATH|no such file or directory)`), "the program that the container starts is not in its image"},
	{lazyregexp.New(`(?s)container process.*exec: .*: permission denied`), "the program that the container starts may not be run; it is not executable, or the host does not permit it"},
	{lazyregexp.New(`container name \S+ is already in use`), "another container has the name"},
	{lazyregexp.New(`network with name \S+ already exists`), "another network has the name"},
	{lazyregexp.New(`no space left on device`), "no space is left on the disk that Docker uses"},
	{lazyregexp.New(`joining network namespace of container: No such container`), "a container cannot start once the one whose network it uses is gone; it has to be made anew"},
	{lazyregexp.New(`cannot join network namespace of a non running container|namespace path: lstat /proc/\d+/ns/net`), "a container starts only while the one whose network it uses runs"},
	{lazyregexp.New(`error gathering device information`), "a device that the container uses is not on this host"},
	{lazyregexp.New(`unknown or invalid runtime name|could not select device driver`), "a runtime or device driver that the container needs is not installed on this host"},
	// A restart that finds the source of a mount missing says no more than that.
	{lazyregexp.New(`bind source path does not exist|Cannot restart container \S+: no such file or directory(?:\s*\n|\s*$)`), "a file or directory of this host that the container mounts does not exist"},
	{lazyregexp.New(`(?is)(?:OCI runtime|runc).*(?:apparmor|permission denied|operation not permitted)`), "the kernel or AppArmor does not permit what the container needs"},
}

// Cause is the common reason that text, an answer of the daemon or what Compose
// printed of one, has, in words of Darkpanel's own, or "" when it is another.
func Cause(text string) string {
	if port := TakenPort(text); port != "" {
		return "port " + port + " is already in use on this host; stop what uses it, or publish another port"
	}
	for _, c := range causes {
		if c.says.MatchString(text) {
			return c.why
		}
	}
	return ""
}

// Redact is s without the value of a password option and the user part of a URL.
func Redact(s string) string {
	return urlUserinfo.ReplaceAllString(secretOption.ReplaceAllString(s, "${1}[redacted]"), "://[redacted]@")
}

// Reason is why the daemon refused or failed the call that err ended, in its own
// words, on one line and cut to a length a person reads, or "" when err is no
// answer. They may quote a command line, an environment or a file, so they are
// for admins alone. The value of a password option and the user part of a URL,
// which a volume driver quotes, are left out all the same.
func Reason(err error) string {
	var e *APIError
	if !errors.As(err, &e) {
		return ""
	}
	clean := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(e.Message, ""))
	s := strings.Join(strings.Fields(clean), " ")
	s = Redact(s)
	s = longID.ReplaceAllString(s, "${1}")
	if s == "" {
		return "Docker answered with status " + strconv.Itoa(e.StatusCode) + " and gave no reason"
	}
	if r := []rune(s); len(r) > maxReason {
		s = strings.TrimSpace(string(r[:maxReason])) + "…"
	}
	return "Docker answered: " + s
}
