package rules

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// The limits of a finding's texts, in characters.
const (
	maxTitle = 90
	maxName  = 30  // of a name in a title
	maxRead  = 300 // of what was read, and of a value
)

// shorten cuts s to n characters and marks that something is missing.
func shorten(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}

// squeeze cuts s to n characters in the middle, because names often differ at
// their ends only.
func squeeze(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:(n-1)/2]) + "…" + string(r[len(r)-n/2:])
}

// title writes a finding's title. Each %s of format, which holds nothing that a
// host sent, stands for a name, which is cut where the title would be too long.
func title(format string, names ...string) string {
	room := maxTitle - utf8.RuneCountInString(format) + 2*len(names)
	args := make([]any, len(names))
	for i, name := range names {
		args[i] = squeeze(name, min(maxName, room/len(names)))
	}
	return fmt.Sprintf(format, args...)
}

// read writes what a rule looked at, each a name and its value. The page
// shows them one a line, split where they are joined here.
func read(values ...string) string {
	var out []string
	for _, v := range values {
		if v != "" {
			out = append(out, strings.ReplaceAll(v, "; ", ", "))
		}
	}
	return shorten(strings.Join(out, "; "), maxRead)
}

// list writes names in one order, each once.
func list(names []string) string { return strings.Join(sorted(names), ", ") }

// long is a list that can be too long for what was read.
type long struct {
	name   string
	things []string
}

// readLists is read with lists between the values and the last ones. Each list
// says how many more things it holds than fit.
func readLists(values []string, lists []long, last ...string) string {
	lists = slices.DeleteFunc(lists, func(l long) bool { return l.things == nil })
	for i, l := range lists {
		room := (maxRead-utf8.RuneCountInString(read(slices.Concat(values, last)...)))/(len(lists)-i) - len("; "+l.name)
		text := l.things[0]
		for n, thing := range l.things[1:] {
			more := fmt.Sprintf(" and %d more", len(l.things)-n-1)
			if utf8.RuneCountInString(text+", "+thing+more) > room {
				text += more
				break
			}
			text += ", " + thing
		}
		values = append(values, l.name+text)
	}
	return read(slices.Concat(values, last)...)
}

func sorted(names []string) []string { return slices.Compact(slices.Sorted(slices.Values(names))) }

func count(n int, thing string) string {
	if n == 1 {
		return "1 " + thing
	}
	return fmt.Sprintf("%d %ss", n, thing)
}

func date(t time.Time) string { return t.UTC().Format(time.DateOnly) }

// longDate is a day as a sentence names it.
func longDate(t time.Time) string { return t.UTC().Format("2 January 2006") }

// days is how many whole days t lies back.
func days(now, t time.Time) int { return max(0, int(now.Sub(t)/day)) }

const day = 24 * time.Hour

// moment reads a time of an answer; ok is false for null and for what is no
// time.
func moment(s *string) (t time.Time, ok bool) {
	if s == nil {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, *s)
	return t, err == nil
}

// fingerprint stands for what a finding of a check found.
func fingerprint(check, value, private string) string {
	sum := sha256.Sum256([]byte(check + "\x00" + value + "\x00" + private))
	return hex.EncodeToString(sum[:8])
}

// absolute is a path for a command, none for one that leads elsewhere than it
// says.
func absolute(p string) []string {
	if !path.IsAbs(p) || path.Clean(p) != p {
		return nil
	}
	return []string{p}
}

// systemPath is a path for a command that changes who a file belongs to, none
// outside /etc and /usr: what lies elsewhere can be somebody's own.
func systemPath(p string) []string {
	if top, _, _ := strings.Cut(strings.TrimPrefix(p, "/"), "/"); top != "etc" && top != "usr" {
		return nil
	}
	return absolute(p)
}

// matches reports whether one of patterns stands for name: itself, or with a *
// at the end every name that begins so.
func matches(patterns []string, name string) bool {
	return slices.ContainsFunc(patterns, func(pattern string) bool {
		start, open := strings.CutSuffix(pattern, "*")
		return name == start || open && strings.HasPrefix(name, start)
	})
}
