package records

import (
	"cmp"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// refusedAt fails unless err refuses the input field path with text; an empty
// text stands for any.
func refusedAt(t *testing.T, name string, err error, path, text string) {
	t.Helper()
	var e *errcode.Error
	if !errors.As(err, &e) || e.Code != errcode.InvalidInput || len(e.Fields) != 1 || e.Fields[0].Path != path ||
		e.Fields[0].Message != e.Detail || e.Detail == "" || (text != "" && e.Detail != text) {
		t.Errorf("%s: error %#v, want %q refused at %s", name, err, text, path)
	}
}

func TestText(t *testing.T) {
	const notStrings = `a text in quotes consists of quoted strings only; write \" for a quote inside one`
	dkim := "v=DKIM1; k=rsa; p=" + strings.Repeat("A", 237)
	for name, tc := range map[string]struct {
		typed, content, shown string // shown "" is as typed
	}{
		"plain":                     {`v=spf1 -all`, `"v=spf1 -all"`, ``},
		"pasted in quotes":          {`"v=spf1 -all"`, `"v=spf1 -all"`, `v=spf1 -all`},
		"two strings":               {`"a" "b"`, `"a" "b"`, ``},
		"two strings, other spaces": {`"a"  "b"" c" `, `"a" "b" " c"`, `"a" "b" " c"`},
		"a DKIM key in two strings": {`"` + dkim + `" "BBBB"`, `"` + dkim + `" "BBBB"`, dkim + "BBBB"},
		"a short string stays":      {`"` + dkim[:254] + `" "BBBB"`, `"` + dkim[:254] + `" "BBBB"`, ``},
		"one string of 300 bytes":   {`"` + strings.Repeat("c", 300) + `" "d"`, `"` + strings.Repeat("c", 255) + `" "` + strings.Repeat("c", 45) + `" "d"`, `"` + strings.Repeat("c", 255) + `" "` + strings.Repeat("c", 45) + `" "d"`},
		"a quote and a backslash":   {`in"si\de`, `"in\"si\\de"`, ``},
		"escapes in quotes":         {`"\"a\\b\059\;"`, `"\"a\\b;;"`, `"\"a\\b;;"`},
		"a byte that is no letter":  {`"\195\188"`, `"\195\188"`, ``},
		"an empty string beside":    {`"" "a"`, `"" "a"`, ``},
		"spaces around":             {` a `, `" a "`, ``},
	} {
		content, err := ParseText(tc.typed)
		if err != nil || content != tc.content {
			t.Errorf("%s: %s is sent as %s (%v), want %s", name, tc.typed, content, err, tc.content)
			continue
		}
		shown := cmp.Or(tc.shown, tc.typed)
		if got := ShowText(content); got != shown {
			t.Errorf("%s: %s is shown as %s, want %s", name, content, got, shown)
		}
		if again, err := ParseText(ShowText(content)); err != nil || !sameText(again, content) {
			t.Errorf("%s: what is shown gives %s when typed again (%v), want %s", name, again, err, content)
		}
	}

	for name, tc := range map[string]struct{ typed, text string }{
		"a quote that stays open":      {`"a`, notStrings},
		"text after a string":          {`"a" b`, notStrings},
		"a quote inside":               {`"these" ones"`, notStrings},
		"a quote only":                 {`"`, notStrings},
		"an escape at the end":         {`"a\`, notStrings},
		"an escape of two digits":      {`"\19"`, notStrings},
		"an escape cut off":            {`"\12`, notStrings},
		"an escape above a byte":       {`"\256"`, notStrings},
		"nothing":                      {``, `the text is required`},
		"nothing in quotes":            {`"" ""`, `the text is required`},
		"more than 4,000 characters":   {strings.Repeat("a", 4001), `the text is at most 4,000 characters`},
		"more than 4,000 in strings":   {`"` + strings.Repeat("a", 4000) + `" "b"`, `the text is at most 4,000 characters`},
		"thousands of empty strings":   {`"a"` + strings.Repeat(` ""`, 4000), `the text is at most 4,000 characters`},
		"a letter that is not ASCII":   {`bücher`, `the text holds printable ASCII characters only`},
		"a line break":                 {"a\nb", `the text holds printable ASCII characters only`},
		"a hidden character in quotes": {"\"a\u202eb\"", `the text holds printable ASCII characters only`},
	} {
		content, err := ParseText(tc.typed)
		if content != "" {
			t.Errorf("%s: a refused text gives %q", name, content)
		}
		refusedAt(t, name, err, "/content", tc.text)
	}
}

// TestTextOfEveryLength: a text of any length up to the limit is sent as
// strings of at most 255 bytes and reads back unchanged.
func TestTextOfEveryLength(t *testing.T) {
	chars := ""
	for c := ' '; c <= '~'; c++ {
		chars += string(c)
	}
	for n := 1; n <= maxText; n++ {
		// Each length puts other characters at the borders of its strings.
		text := (strings.Repeat(chars[n%len(chars):]+chars[:n%len(chars)], n/len(chars)+1))[:n]
		typed := text
		if text[0] == '"' {
			typed = writeStrings([]string{text})
		}
		content, err := ParseText(typed)
		if err != nil {
			t.Fatalf("%d characters: %v", n, err)
		}
		checkStrings(t, content)
		if got, ok := readStrings(content); !ok || !slices.Equal(got, []string{text}) {
			t.Fatalf("%d characters: %q reads back as %q", n, text, got)
		}
	}
}

// checkStrings fails when a string of content is longer than 255 bytes.
func checkStrings(t *testing.T, content string) {
	t.Helper()
	size, in := 0, false
	for i := 0; i < len(content); i++ {
		switch {
		case content[i] == '"':
			if in = !in; in {
				size = 0
			}
			continue
		case !in:
			if content[i] != ' ' {
				t.Fatalf("%q holds something between its strings", content)
			}
			continue
		case content[i] == '\\' && content[i+1] >= '0' && content[i+1] <= '9':
			i += 3
		case content[i] == '\\':
			i++
		}
		if size++; size > 255 {
			t.Fatalf("%q holds a string of more than 255 bytes", content)
		}
	}
}

func sameText(a, b string) bool {
	return Record{Type: "TXT", Content: a}.Same(Record{Type: "TXT", Content: b})
}

// TestShowText: only a text that can be typed as it stands is shown without
// its quotes.
func TestShowText(t *testing.T) {
	for content, want := range map[string]string{
		`"a"`:                  `a`,
		`"\"a"`:                `"\"a"`,
		`""`:                   `""`,
		`"a" "b"`:              `"a" "b"`,
		`"\195\188"`:           `"\195\188"`,
		"\"a\u202eb\"":         "\"a\u202eb\"",
		`v=spf1 -all`:          `v=spf1 -all`,
		`"half`:                `"half`,
		`"c:\\d" `:             `c:\d`,
		`"in \"the\" middle" `: `in "the" middle`,
	} {
		if got := ShowText(content); got != want {
			t.Errorf("ShowText(%s) = %s, want %s", content, got, want)
		}
	}
}

// FuzzParseText feeds an arbitrary text to ParseText, as a person types it,
// and to the state of a TXT record, as Cloudflare answers it. A text that is
// taken is sent as strings of at most 255 bytes, a plain one reads back as it
// was typed, and what is shown of it gives the same text when it is typed
// again. An answer written in the normal form keeps its state.
func FuzzParseText(f *testing.F) {
	for _, s := range []string{
		`v=spf1 -all`, `"v=spf1 -all"`, `"a" "b"`, `"a""b"`, `"in\"side"`, `"\195\188"`, `"\256"`, `"a`, `"a\`, `"" ""`, ``, ` `,
		strings.Repeat("a", 511), `"` + strings.Repeat("b", 255) + `" "c"`, "ü", `"\;"`,
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		answer := Record{Type: "TXT", Content: s}
		if normal := (Record{Type: "TXT", Content: answer.Value()}); !normal.Same(answer) || normal.Value() != answer.Value() {
			t.Fatalf("the state of %q changes when it is written in the normal form %q", s, answer.Value())
		}
		content, err := ParseText(s)
		if err != nil {
			return
		}
		checkStrings(t, content)
		if list, ok := readStrings(content); !strings.HasPrefix(s, `"`) && (!ok || !slices.Equal(list, []string{s})) {
			t.Fatalf("%q reads back as %q", s, list)
		}
		if again, err := ParseText(ShowText(content)); err != nil || !sameText(again, content) {
			t.Fatalf("%q is shown as %q, which gives %q (%v) instead of %q", s, ShowText(content), again, err, content)
		}
	})
}
