package records

import (
	"net/netip"
	"strings"
	"unicode/utf8"

	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// invalid refuses the value of the input field at path.
func invalid(path, detail string) error {
	return &errcode.Error{Code: errcode.InvalidInput, Detail: detail, Fields: []errcode.FieldError{{Path: path, Message: detail}}}
}

// FoldName is a name as Cloudflare holds it, in lower case and without a
// final dot, whatever else it is; "." stays.
func FoldName(name string) string {
	if name != "." {
		name = strings.TrimSuffix(name, ".")
	}
	return strings.ToLower(name)
}

// DomainName is the name of a domain as the names of its records have it: in
// lower case, without a final dot, and the labels of an international name in
// Punycode. The API can name such a domain in Unicode.
func DomainName(name string) string {
	labels := strings.Split(FoldName(name), ".")
	for i, label := range labels {
		runes := []rune(label)
		// No domain has a label of more than 63 characters, and the time that
		// punycode takes grows with their square.
		if len(runes) < len(label) && len(runes) <= 63 {
			labels[i] = "xn--" + punycode(runes)
		}
	}
	return strings.Join(labels, ".")
}

// punycode encodes a label as RFC 3492 says in its section 6.3.
func punycode(label []rune) string {
	const (
		digits                       = "abcdefghijklmnopqrstuvwxyz0123456789"
		base, tmin, tmax, skew, damp = len(digits), 1, 26, 38, 700
	)
	var out []byte
	for _, r := range label {
		if r < utf8.RuneSelf {
			out = utf8.AppendRune(out, r)
		}
	}
	basic := len(out)
	if basic > 0 {
		out = append(out, '-')
	}
	n, delta, bias := rune(utf8.RuneSelf), 0, 72
	for done := basic; done < len(label); {
		next := rune(utf8.MaxRune)
		for _, r := range label {
			if r >= n {
				next = min(next, r)
			}
		}
		delta += int(next-n) * (done + 1)
		n = next
		for _, r := range label {
			if r < n {
				delta++
			}
			if r != n {
				continue
			}
			q := delta
			for k := base; ; k += base {
				t := min(max(k-bias, tmin), tmax)
				if q < t {
					break
				}
				out = append(out, digits[t+(q-t)%(base-t)])
				q = (q - t) / (base - t)
			}
			out = append(out, digits[q])
			if done == basic {
				delta /= damp
			} else {
				delta /= 2
			}
			done++
			delta += delta / done
			for bias = 0; delta > (base-tmin)*tmax/2; bias += base {
				delta /= base - tmin
			}
			bias += (base - tmin + 1) * delta / (delta + skew)
			delta = 0
		}
		delta++
		n++
	}
	return string(out)
}

// ParseName checks the full name a record is to get, which the input field at
// path holds, and gives its normal form. A wildcard is "*" as the whole first
// label.
func ParseName(path, typed string) (string, error) {
	if p := labelsProblem("name", typed, true); p != "" {
		return "", invalid(path, p)
	}
	return FoldName(typed), nil
}

// ParseHost checks the name of the host that a record points to, which the
// input field at path holds, and gives its normal form.
func ParseHost(path, typed string) (string, error) {
	if _, err := netip.ParseAddr(strings.TrimSuffix(typed, ".")); err == nil {
		return "", invalid(path, "a host name is expected here, not an address")
	}
	if p := labelsProblem("host name", typed, false); p != "" {
		return "", invalid(path, p)
	}
	return FoldName(typed), nil
}

// labelsProblem says what is wrong with name, which the sentence calls what,
// and "" when nothing is.
func labelsProblem(what, name string, wildcard bool) string {
	if name == "" {
		return "the " + what + " is required"
	}
	name = strings.TrimSuffix(name, ".")
	for i, label := range strings.Split(name, ".") {
		switch {
		case wildcard && i == 0 && label == "*":
		case strings.ContainsFunc(label, notInLabel):
			letters := "the " + what + " holds only the letters a to z, digits, hyphens, underscores and dots"
			if wildcard {
				letters += ", and * as its first label"
			}
			return letters
		case label == "" || len(label) > 63:
			return "each label of the " + what + " is 1 to 63 characters"
		}
	}
	if len(name) > 253 {
		return "the " + what + " is at most 253 characters"
	}
	return ""
}

func notInLabel(r rune) bool {
	return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_'
}

// ParseAddress checks the address of an A or AAAA record, as kind says, and
// gives its normal form.
func ParseAddress(kind, typed string) (string, error) {
	a, err := netip.ParseAddr(typed)
	switch {
	case kind == "A" && (err != nil || !a.Is4()):
		return "", invalid("/content", "an A record holds an IPv4 address")
	case kind == "AAAA" && (err != nil || !a.Is6() || a.Zone() != ""):
		return "", invalid("/content", "an AAAA record holds an IPv6 address")
	}
	return a.String(), nil
}
