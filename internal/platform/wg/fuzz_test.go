package wg

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/darkraise/darkpanel/internal/platform/netlink"
)

// FuzzParseDevice feeds one message to parseDevice and parseLink, and cut in
// two to parseDevice, as a long answer comes: none may panic, and an accepted
// interface has only addresses that are some.
func FuzzParseDevice(f *testing.F) {
	b, err := os.ReadFile(recordings)
	if err != nil {
		f.Fatal(err)
	}
	var steps []recorded
	if err := json.Unmarshal(b, &steps); err != nil {
		f.Fatal(err)
	}
	for _, step := range steps {
		for _, e := range step.Exchanges {
			for _, a := range e.Answer {
				m, err := hex.DecodeString(a)
				if err != nil {
					f.Fatal(err)
				}
				f.Add(m, len(m)/2)
			}
		}
	}
	allowed := netlink.Nest(unix.WGPEER_A_ALLOWEDIPS, netlink.Nest(0, netlink.Attr(unix.WGALLOWEDIP_A_IPADDR, []byte{10, 83, 7, 2}), netlink.Attr(unix.WGALLOWEDIP_A_CIDR_MASK, []byte{33})))
	f.Add(append([]byte{0, 1, 0, 0}, netlink.Nest(unix.WGDEVICE_A_PEERS, netlink.Nest(0, allowed))...), 4)
	f.Add([]byte{0, 1, 0}, 0)
	f.Fuzz(func(t *testing.T, m []byte, cut int) {
		_, _ = parseLink(m)
		check := func(msgs ...[]byte) {
			d, err := parseDevice(msgs)
			if err != nil {
				return
			}
			for _, p := range d.Peers {
				for _, a := range p.Allowed {
					if !a.IsValid() {
						t.Fatalf("allowed address %v", a)
					}
				}
			}
			d.Sources()
		}
		check(m)
		if cut >= 0 && cut <= len(m) {
			check(m[:cut], m[cut:])
		}
	})
}

// FuzzParseKey: a key that is taken is written back as it was typed, and is
// not zero.
func FuzzParseKey(f *testing.F) {
	f.Add("3p7bfXt9wbTTW2HC7OQ1Nz+DQ8hbeGdNrfx+FG+IK08=")
	f.Add("AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	f.Add("3p7bfXt9wbTTW2HC7OQ1Nz\n+DQ8hbeGdNrfx+FG+IK0=")
	f.Fuzz(func(t *testing.T, s string) {
		k, err := ParseKey(s)
		if err != nil {
			return
		}
		if k.Text() != s || k == (Key{}) {
			t.Fatalf("%q read as %q", s, k.Text())
		}
	})
}
