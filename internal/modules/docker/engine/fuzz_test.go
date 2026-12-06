package engine

import (
	"fmt"
	"testing"
)

// FuzzParseAPIVersion feeds an arbitrary string to ParseAPIVersion: it never
// panics, and when it parses, major and minor are non-negative and print and
// parse back to the same pair (R74).
func FuzzParseAPIVersion(f *testing.F) {
	for _, s := range []string{
		"1.44", "1.49", "1.43", "", "1", "1.", ".1", "1.-0", "+1.+2", "1.2.3", " 1.2", "99999999999999999999.1",
	} {
		f.Add(s)
	}
	head := func(s string) string { return s[:min(len(s), 64)] }
	f.Fuzz(func(t *testing.T, s string) {
		v, ok := ParseAPIVersion(s)
		if !ok {
			return
		}
		if v[0] < 0 || v[1] < 0 {
			t.Fatalf("ParseAPIVersion(%q) = %v", head(s), v)
		}
		if back, ok := ParseAPIVersion(fmt.Sprintf("%d.%d", v[0], v[1])); !ok || back != v {
			t.Fatalf("ParseAPIVersion(%q) = %v does not parse back: %v, %v", head(s), v, back, ok)
		}
	})
}
