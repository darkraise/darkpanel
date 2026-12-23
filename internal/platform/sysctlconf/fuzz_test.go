package sysctlconf

import (
	"strings"
	"testing"
)

// FuzzAssignments feeds arbitrary text to Assignments: a name is never empty
// and holds no "=", no line break and no blank at its ends, a value has single
// blanks only, and writing the assignments down again reads as the same ones,
// each of which sets the parameter it names.
func FuzzAssignments(f *testing.F) {
	f.Add([]byte("# a\n-vm.swappiness = 10\nnet/ipv4/conf/eth0.100/rp_filter=2\n-net.ipv4.conf.all.rp_filter\n"))
	f.Add([]byte("net.ipv4.conf.*.rp_filter = 2\r\n;b\n= 1\n--x = 1"))
	f.Fuzz(func(t *testing.T, data []byte) {
		got := Assignments(data)
		if lines := strings.Count(string(data), "\n") + 1; len(got) > lines {
			t.Fatalf("%q: %d assignments in %d lines", data, len(got), lines)
		}
		var again strings.Builder
		for _, a := range got {
			if a.Name == "" || strings.ContainsAny(a.Name, "=\n") || strings.TrimSpace(a.Name) != a.Name {
				t.Fatalf("%q: name %q", data, a.Name)
			}
			if a.Value != strings.Join(strings.Fields(a.Value), " ") {
				t.Fatalf("%q: value %q of %s", data, a.Value, a.Name)
			}
			if !a.Sets(a.Name) {
				t.Fatalf("%q: the line for %q does not set it", data, a.Name)
			}
			// The "-" keeps a name that starts like a comment from reading as one.
			again.WriteString("-" + a.Name + " = " + a.Value + "\n")
		}
		back := Assignments([]byte(again.String()))
		if len(back) != len(got) {
			t.Fatalf("%q: %d assignments, %d when written down again", data, len(got), len(back))
		}
		for i := range got {
			if back[i] != got[i] {
				t.Fatalf("%q: %+v reads back as %+v", data, got[i], back[i])
			}
		}
	})
}
