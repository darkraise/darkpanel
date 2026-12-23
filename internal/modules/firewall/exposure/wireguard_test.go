package exposure

import (
	"fmt"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/platform/wg"
)

// wsNetwork is the interface of a host in a full network: 62 other hosts in the
// lower half of the range, 100 devices in the upper one.
func wsNetwork(n int) Iface {
	d := wg.Device{Name: fmt.Sprintf("wg-n%d", n), Up: true, Addresses: []netip.Prefix{netip.PrefixFrom(netip.AddrFrom4([4]byte{10, 83, byte(n), 1}), 24)}}
	for i := 2; i < 230; i++ {
		if i < 64 || i >= 130 {
			d.Peers = append(d.Peers, wg.Peer{Allowed: []netip.Prefix{netip.PrefixFrom(netip.AddrFrom4([4]byte{10, 83, byte(n), byte(i)}), 32)}})
		}
	}
	return Iface{Name: d.Name, Up: true, Addrs: []netip.Addr{d.Addresses[0].Addr()}, Sources: d.Sources()}
}

// TestWireGuardSources: an interface is probed with what its peers may send
// alone, so a port that is open to the internet reads open beside it, and one
// that the hosts of its network may reach names these.
func TestWireGuardSources(t *testing.T) {
	for _, networks := range []int{1, 8} {
		t.Run(fmt.Sprintf("%d networks", networks), func(t *testing.T) {
			lines := "-A ufw-user-input -i eth0 -p tcp -m tcp --dport 443 -j ACCEPT\n" +
				"-A ufw-user-input -i wg-n0 -p tcp -m tcp --dport 8080 -j ACCEPT\n"
			in := Input{Family: fwstate.V4, Ifaces: exIfaces(), Private: exPrivate()}
			var want []Allowed
			for n := range networks {
				i := wsNetwork(n)
				in.Ifaces = append(in.Ifaces, i)
				lines += fmt.Sprintf("-A ufw-user-input -s 10.83.%d.0/25 -i %s -j ACCEPT\n", n, i.Name)
				want = append(want, Allowed{Sources: []string{fmt.Sprintf("10.83.%d.0/25", n)}, Ifaces: []string{i.Name},
					DecidedBy: fmt.Sprintf("filter/ufw-user-input#%d", n+3)})
			}
			slices.SortFunc(want, func(a, b Allowed) int { return strings.Compare(a.DecidedBy, b.DecidedBy) })
			in.Rules = exRules(t, lines)
			evaluate := func(port uint16) map[string]Verdict {
				return exIndex(t, Evaluate(in, Target{Proto: "tcp", Addr: netip.IPv4Unspecified(), Port: port}))
			}

			if v := evaluate(443)["internet"]; v.Verdict != "open" || v.Stranger != StrangerOpen {
				t.Errorf("a port open to the internet: %+v, want open", v)
			}
			private := evaluate(5432)
			if v := private["internet"]; v.Verdict != "filtered" || v.Stranger != StrangerRefused {
				t.Errorf("a private port: internet = %+v, want filtered and refused", v)
			}
			if v := private["private 10.0.0.0/8"]; v.Verdict != "partial" || !reflect.DeepEqual(v.Allowed, want) {
				t.Errorf("a private port: %+v\nwant partial for %+v", v, want)
			}
			// Nobody but a peer comes in on the interface that this port is open on.
			if v := evaluate(8080)["internet"]; v.Verdict != "filtered" || v.Stranger != StrangerRefused || strings.Contains(v.DecidedBy, "#2") {
				t.Errorf("a port open on wg-n0: internet = %+v, want filtered and refused", v)
			}
		})
	}
}
