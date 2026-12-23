package mesh

import (
	"net/netip"
	"testing"
)

func FuzzParseEndpoint(f *testing.F) {
	for _, s := range []string{"none", "203.0.113.7:51820", "[2001:db8::7]:1", "::ffff:10.0.0.5", "10.83.7.5", "100.101.1.2:0", "fe80::1%eth0", "web-1:51820", "[::]:99999", ""} {
		f.Add(s)
	}
	office := netip.MustParsePrefix("10.83.7.0/24")
	f.Fuzz(func(t *testing.T, s string) {
		e, wrong := ParseEndpoint(s, map[string]netip.Prefix{"office": office})
		a := e.Addr()
		if e.IsValid() != (wrong == "" && s != NoEndpoint) {
			t.Fatalf("%q reads as %s, %q", s, e, wrong)
		}
		if !e.IsValid() {
			return
		}
		if a.Is4In6() || a.Zone() != "" || a.IsLoopback() || a.IsMulticast() || a.IsLinkLocalUnicast() || a.IsUnspecified() || office.Contains(a) {
			t.Errorf("%q reads as %s", s, e)
		}
		again := a.String()
		if e.Port() != 0 {
			again = e.String()
		}
		if got, wrong := ParseEndpoint(again, nil); got != e || wrong != "" {
			t.Errorf("%q reads as %s, and that as %s, %q", s, e, got, wrong)
		}
	})
}
