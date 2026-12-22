package sshdconf

import (
	"strings"
	"testing"
)

// FuzzParse feeds arbitrary text to Parse: every line that is not blank gives
// one value under a keyword in lower case without a space, and no value
// starts or ends with a space or holds a line break.
func FuzzParse(f *testing.F) {
	f.Add([]byte(printed))
	f.Add([]byte("usepam\nPort  22\n\n"))
	f.Add([]byte(" port 22\r\n"))
	f.Fuzz(func(t *testing.T, in []byte) {
		lines, values := 0, 0
		for line := range strings.Lines(string(in)) {
			if strings.TrimSpace(line) != "" {
				lines++
			}
		}
		s := Parse(in)
		for keyword, vs := range s {
			if keyword == "" || strings.ContainsAny(keyword, " \n") || keyword != strings.ToLower(keyword) {
				t.Errorf("Parse(%q) has the keyword %q", in, keyword)
			}
			for _, v := range vs {
				if v != strings.TrimSpace(v) || strings.Contains(v, "\n") {
					t.Errorf("Parse(%q) has %s = %q", in, keyword, v)
				}
			}
			values += len(vs)
			if s.First(keyword) != vs[0] {
				t.Errorf("Parse(%q).First(%q) = %q, want %q", in, keyword, s.First(keyword), vs[0])
			}
		}
		if values != lines {
			t.Errorf("Parse(%q) has %d values of %d lines", in, values, lines)
		}
	})
}
