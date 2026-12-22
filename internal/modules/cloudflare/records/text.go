package records

import (
	"fmt"
	"strconv"
	"strings"
)

const (
	maxText   = 4000 // characters a person may give a text, each border between two strings counted as one
	maxString = 255  // bytes one string of a text can hold
)

// ParseText reads a text as a person types it and gives the content that is
// sent for it, quoted strings of at most 255 bytes. A text that begins with a
// quote is read as quoted strings, so that a pasted value gets no second pair
// of quotes; every other text is one string.
func ParseText(typed string) (string, error) {
	const path = "/content"
	if !printable(typed) {
		return "", invalid(path, "the text holds printable ASCII characters only")
	}
	list := []string{typed}
	if strings.HasPrefix(typed, `"`) {
		var ok bool
		if list, ok = readStrings(typed); !ok {
			return "", invalid(path, `a text in quotes consists of quoted strings only; write \" for a quote inside one`)
		}
	}
	switch {
	case strings.Join(list, "") == "":
		return "", invalid(path, "the text is required")
	case len(strings.Join(list, " ")) > maxText:
		return "", invalid(path, "the text is at most 4,000 characters")
	}
	return writeStrings(list), nil
}

// ShowText is the content of a TXT record as a person reads and types it: the
// text itself when it is one string that ParseText would take as it stands,
// and otherwise the content.
func ShowText(content string) string {
	list, ok := readStrings(content)
	if !ok || len(list) > 1 || list[0] == "" || list[0][0] == '"' || !printable(list[0]) {
		return content
	}
	return list[0]
}

func printable(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r > '~' })
}

// readStrings reads quoted strings with the escapes of a zone file; ok is
// false when s is anything else. A longer text is split at 255 bytes, so a
// string that is full goes on in the next one; every other border between two
// strings has a meaning.
func readStrings(s string) (list []string, ok bool) {
	var last []byte
	for first := true; ; first = false {
		s = strings.TrimLeft(s, " ")
		if s == "" {
			if first {
				return nil, false
			}
			return append(list, string(last)), true
		}
		if full := len(last) > 0 && len(last)%maxString == 0; !first && !full {
			list, last = append(list, string(last)), last[:0]
		}
		if last, s, ok = readString(last, s); !ok {
			return nil, false
		}
	}
}

// readString appends the quoted string at the beginning of s to b and gives
// what follows it.
func readString(b []byte, s string) (all []byte, rest string, ok bool) {
	if s[0] != '"' {
		return nil, "", false
	}
	for i := 1; i < len(s); i++ {
		switch c := s[i]; {
		case c == '"':
			return b, s[i+1:], true
		case c != '\\':
			b = append(b, c)
		case i+1 == len(s):
			return nil, "", false
		case s[i+1] < '0' || s[i+1] > '9':
			i++
			b = append(b, s[i])
		default:
			if len(s) < i+4 {
				return nil, "", false
			}
			n, err := strconv.ParseUint(s[i+1:i+4], 10, 8)
			if err != nil {
				return nil, "", false
			}
			b = append(b, byte(n)) //nolint:gosec // G115: ParseUint bounds n to 8 bits
			i += 3
		}
	}
	return nil, "", false
}

// writeStrings writes list as Cloudflare answers it, each string in quotes
// and split at 255 bytes.
func writeStrings(list []string) string {
	var b strings.Builder
	for _, s := range list {
		for first := true; first || s != ""; first = false {
			if b.Len() > 0 {
				b.WriteByte(' ')
			}
			b.WriteByte('"')
			part := s[:min(len(s), maxString)]
			for _, c := range []byte(part) {
				switch {
				case c == '"' || c == '\\':
					b.WriteByte('\\')
					b.WriteByte(c)
				case c < ' ' || c > '~':
					fmt.Fprintf(&b, `\%03d`, c)
				default:
					b.WriteByte(c)
				}
			}
			b.WriteByte('"')
			s = s[len(part):]
		}
	}
	return b.String()
}
