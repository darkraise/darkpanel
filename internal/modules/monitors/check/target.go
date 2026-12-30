package check

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/netguard"
)

// The kinds of a check.
const (
	KindHTTP = "http" // a website
	KindTCP  = "tcp"  // a port
	KindTLS  = "tls"  // a certificate
	KindPing = "ping" // a machine
)

const (
	maxTarget       = 2048 // bytes
	maxName         = 253
	maxLabel        = 63
	maxText         = 200 // bytes
	maxStatusRanges = 10
	maxTimeout      = 30 // seconds
)

const hostRule = "must be a name of letters, digits, hyphens and underscores, or an IP address"

var (
	errKind = errors.New("must be http, tcp, tls or ping")
	errPort = errors.New("the port must be a number from 1 to 65535")
	errHost = errors.New("the host " + hostRule)
)

// Target is where a check goes.
type Target struct {
	Host string   // a name or an IP address, without brackets
	Port uint16   // 0 for a ping
	URL  *url.URL // of a website, else nil
}

// Address is the host and the port. It leaves out the path and the query of a URL, which can hold a token.
func (t Target) Address() string {
	if t.Port == 0 {
		return t.Host
	}
	return net.JoinHostPort(t.Host, strconv.Itoa(int(t.Port)))
}

// String is the target as ParseTarget reads it, unless escapes make it longer than a target may be.
func (t Target) String() string {
	if t.URL != nil {
		return t.URL.String()
	}
	return t.Address()
}

// ParseTarget reads the target of a check of kind. Its errors are for the person who typed the target and do not
// repeat it, except for an address no monitor may check.
func ParseTarget(kind, target string) (Target, error) {
	if len(target) > maxTarget {
		return Target{}, fmt.Errorf("at most %d characters", maxTarget)
	}
	if strings.ContainsFunc(target, unprintable) {
		return Target{}, errors.New("only printable ASCII characters, without spaces")
	}
	var t Target
	var err error
	switch kind {
	case KindHTTP:
		t, err = parseURL(target)
	case KindTCP, KindTLS:
		if t.Host, t.Port, err = splitHostPort(target, 0); err == nil && t.Port == 0 {
			err = errors.New("must be a host and a port, such as shop.example.com:443")
		}
	case KindPing:
		if t.Host = target; !isHost(target) {
			err = errHost
		}
	default:
		err = errKind
	}
	if err != nil {
		return Target{}, err
	}
	if a, err := netip.ParseAddr(t.Host); err == nil && !netguard.Named.Allows(a) {
		return Target{}, fmt.Errorf("no monitor may check %s: link-local, multicast and cloud metadata addresses are refused", a)
	}
	return t, nil
}

// unprintable reports whether r is a space or no printable ASCII character.
func unprintable(r rune) bool { return r <= ' ' || r > '~' }

func parseURL(s string) (Target, error) {
	scheme, _, ok := strings.Cut(s, "://")
	if !ok || !strings.EqualFold(scheme, "http") && !strings.EqualFold(scheme, "https") {
		return Target{}, errors.New("must begin with http:// or https://")
	}
	if strings.Contains(s, "#") {
		return Target{}, errors.New("leave out # and what follows it")
	}
	u, err := url.Parse(s)
	if err != nil {
		return Target{}, errors.New("is not a valid URL")
	}
	if u.User != nil {
		return Target{}, errors.New("leave out the user name and the password")
	}
	t := Target{URL: u}
	t.Host, t.Port, err = splitHostPort(u.Host, standardPort(u.Scheme))
	return t, err
}

func standardPort(scheme string) uint16 {
	if scheme == "https" {
		return 443
	}
	return 80
}

// splitHostPort reads "host:port", an IPv6 address in brackets. Without a port it answers standard.
func splitHostPort(s string, standard uint16) (host string, port uint16, err error) {
	host, port = s, standard
	if i := strings.LastIndexByte(s, ':'); i > strings.LastIndexByte(s, ']') {
		n, err := strconv.ParseUint(s[i+1:], 10, 16)
		if err != nil || s[i+1] == '0' {
			return "", 0, errPort
		}
		host, port = s[:i], uint16(n)
	}
	if inner, ok := strings.CutPrefix(host, "["); ok {
		inner, ok = strings.CutSuffix(inner, "]")
		if a, err := netip.ParseAddr(inner); !ok || err != nil || !a.Is6() {
			return "", 0, errHost
		}
		return inner, port, nil
	}
	if strings.Contains(host, ":") {
		return "", 0, errors.New("write an IPv6 address in brackets, such as [2001:db8::1]:443")
	}
	if !isHost(host) {
		return "", 0, errHost
	}
	return host, port, nil
}

// isHost reports whether s is an IP address or a name that Go's resolver looks up: labels of letters, digits, hyphens
// and underscores, with a hyphen neither first nor last, that are not all digits.
func isHost(s string) bool {
	if _, err := netip.ParseAddr(s); err == nil {
		return true
	}
	if len(s) > maxName {
		return false
	}
	digits := true
	for label := range strings.SplitSeq(s, ".") {
		if label == "" || len(label) > maxLabel || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := range len(label) {
			switch c := label[i]; {
			case '0' <= c && c <= '9':
			case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', c == '-', c == '_':
				digits = false
			default:
				return false
			}
		}
	}
	return !digits
}

// Statuses is a list of accepted status codes.
type Statuses []statusRange

type statusRange struct{ from, to int }

// ParseStatus reads a list of codes and ranges such as "200-299,401"; "" stands for 200-299.
func ParseStatus(s string) (Statuses, error) {
	if s == "" {
		return Statuses{{200, 299}}, nil
	}
	parts := strings.SplitN(s, ",", maxStatusRanges+1)
	if len(parts) > maxStatusRanges {
		return nil, fmt.Errorf("at most %d codes or ranges", maxStatusRanges)
	}
	out := make(Statuses, len(parts))
	for i, part := range parts {
		from, to, isRange := strings.Cut(strings.TrimSpace(part), "-")
		if !isRange {
			to = from
		}
		r := statusRange{statusCode(from), statusCode(to)}
		if r.from == 0 || r.to < r.from {
			return nil, errors.New("codes or ranges from 100 to 599, such as 200-299,401")
		}
		out[i] = r
	}
	return out, nil
}

// statusCode is the code s names, or 0.
func statusCode(s string) int {
	n, err := strconv.ParseUint(s, 10, 16)
	if err != nil || len(s) != 3 || n < 100 || n > 599 {
		return 0
	}
	return int(n)
}

// Has reports whether code is in the list.
func (s Statuses) Has(code int) bool {
	return slices.ContainsFunc(s, func(r statusRange) bool { return r.from <= code && code <= r.to })
}

func (s Statuses) String() string {
	parts := make([]string, len(s))
	for i, r := range s {
		if parts[i] = strconv.Itoa(r.from); r.to != r.from {
			parts[i] += "-" + strconv.Itoa(r.to)
		}
	}
	return strings.Join(parts, ",")
}

// Errors names each setting that c cannot have, by its JSON name. A plan refuses with them, and an agent leaves out a
// check that has any: a stored monitor can outlive the version that accepted it.
func (c Check) Errors() []errcode.FieldError {
	_, _, errs := c.parse()
	return errs
}

func (c Check) parse() (t Target, s Statuses, errs []errcode.FieldError) {
	refuse := func(path, message string) { errs = append(errs, errcode.FieldError{Path: path, Message: message}) }
	// used reports whether a setting is set and c is of one of the kinds that have it; it refuses one that is set in vain.
	used := func(path string, set bool, what string, kinds ...string) bool {
		if set && !slices.Contains(kinds, c.Kind) {
			refuse(path, "is only for "+what)
			return false
		}
		return set
	}
	if !slices.Contains([]string{KindHTTP, KindTCP, KindTLS, KindPing}, c.Kind) {
		refuse("/kind", errKind.Error())
		return t, s, errs
	}
	t, err := ParseTarget(c.Kind, c.Target)
	if err != nil {
		refuse("/target", err.Error())
	}
	if used("/serverName", c.ServerName != "", "certificates", KindTLS) && !isHost(c.ServerName) {
		refuse("/serverName", hostRule)
	}
	if used("/expectStatus", c.ExpectStatus != "", "websites", KindHTTP) || c.Kind == KindHTTP {
		if s, err = ParseStatus(c.ExpectStatus); err != nil {
			refuse("/expectStatus", err.Error())
		}
	}
	if used("/expectText", c.ExpectText != "", "websites", KindHTTP) && len(c.ExpectText) > maxText {
		refuse("/expectText", fmt.Sprintf("at most %d bytes", maxText))
	}
	used("/noRedirects", c.NoRedirects, "websites", KindHTTP)
	used("/acceptUntrusted", c.AcceptUntrusted, "websites and certificates", KindHTTP, KindTLS)
	if c.TimeoutSeconds < 1 || c.TimeoutSeconds > maxTimeout {
		refuse("/timeoutSeconds", fmt.Sprintf("1 to %d, and shorter than the interval", maxTimeout))
	}
	return t, s, errs
}
