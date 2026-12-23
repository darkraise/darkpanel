package wg

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"reflect"
	"runtime"
	"slices"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/darkraise/darkpanel/internal/platform/netlink"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
)

// recordings holds what was said to a kernel in the steps of TestMessages, and
// what it answered.
const recordings = "testdata/linux-7.0.json"

// recorded is one step of recordings.
type recorded struct {
	Step      string     `json:"step"`
	Exchanges []exchange `json:"exchanges"`
}

// exchange is one request and its answer, with the payloads in hexadecimal.
type exchange struct {
	Protocol int        `json:"protocol"`
	Type     uint16     `json:"type"`
	Flags    uint16     `json:"flags"`
	Body     string     `json:"body"`
	Answer   []string   `json:"answer,omitempty"`
	Errno    unix.Errno `json:"errno,omitempty"`
}

// messageSteps are the steps: an interface is made, applied again, changed in
// every way at once, put right after somebody changed it by hand, read and
// removed. The keys are made up.
func messageSteps() []struct {
	name string
	have []netip.Prefix // the addresses before the step
	run  func(k kernel) (changed bool, err error)
	want bool
} {
	key := func(b byte) (k Key) {
		for i := range k {
			k[i] = b
		}
		k[31] = b&127 | 64
		return k
	}
	first := Config{Name: "wg-office", Address: netip.MustParsePrefix("10.83.7.1/24"), MTU: 1420, Port: 51820, PrivateKey: key(8), Peers: []Peer{
		{PublicKey: key(1), Endpoint: addrPort("203.0.113.9:51820"), Keepalive: 25, Allowed: prefixes("10.83.7.2/32")},
		{PublicKey: key(2), Endpoint: addrPort("[2001:db8::3]:51821"), Keepalive: 25, Allowed: prefixes("10.83.7.3/32")},
		{PublicKey: key(3), Allowed: prefixes("10.83.7.130/32")},
	}}
	second := first
	second.Address, second.MTU, second.Port, second.PrivateKey = netip.MustParsePrefix("10.83.7.9/24"), 1380, 51900, key(16)
	second.Peers = []Peer{
		{PublicKey: key(2), Endpoint: addrPort("198.51.100.4:51821"), Keepalive: 25, Allowed: prefixes("10.83.7.3/32")},
		{PublicKey: key(3), Allowed: prefixes("10.83.7.130/32")},
		{PublicKey: key(4), Endpoint: addrPort("203.0.113.9:51820"), Keepalive: 25, Allowed: prefixes("10.83.7.2/32")},
	}
	second.Changed = map[Key]bool{key(2): true}
	apply := func(c Config) func(kernel) (bool, error) {
		return func(k kernel) (bool, error) { return k.apply(c) }
	}
	byHand := func(k kernel) (bool, error) {
		l, err := k.link("wg-office")
		if err != nil {
			return false, err
		}
		peer := key(2)
		if _, err := k.wireguard(unix.WG_CMD_SET_DEVICE, unix.NLM_F_ACK, netlink.Attr(unix.WGDEVICE_A_IFINDEX, u32(l.index)), netlink.Nest(unix.WGDEVICE_A_PEERS,
			netlink.Nest(0, netlink.Attr(unix.WGPEER_A_PUBLIC_KEY, peer[:]), netlink.Attr(unix.WGPEER_A_PRESHARED_KEY, peer[:])))); err != nil {
			return false, err
		}
		route := []byte{unix.AF_INET, 24, 0, 0, unix.RT_TABLE_MAIN, 0, unix.RT_SCOPE_LINK, unix.RTN_UNICAST, 0, 0, 0, 0}
		_, err = k.request(unix.NETLINK_ROUTE, unix.RTM_DELROUTE, unix.NLM_F_ACK,
			slices.Concat(route, netlink.Attr(unix.RTA_DST, []byte{10, 83, 7, 0}), netlink.Attr(unix.RTA_OIF, u32(l.index))))
		return false, err
	}
	return []struct {
		name string
		have []netip.Prefix
		run  func(k kernel) (bool, error)
		want bool
	}{
		{"create", nil, apply(first), true},
		{"apply again", prefixes("10.83.7.1/24"), apply(first), false},
		{"change", prefixes("10.83.7.1/24"), apply(second), true},
		{"apply the change again", prefixes("10.83.7.9/24"), apply(second), false},
		{"give a peer a preshared key and delete the route", nil, byHand, false},
		{"put both right", prefixes("10.83.7.9/24"), apply(second), true},
		{"apply that again", prefixes("10.83.7.9/24"), apply(second), false},
		{"list", nil, func(k kernel) (bool, error) {
			names, err := k.list()
			if err == nil && !reflect.DeepEqual(names, []string{"wg-office"}) {
				err = errors.New("the interface is not listed alone")
			}
			return false, err
		}, false},
		{"remove", nil, func(k kernel) (bool, error) { return false, k.remove("wg-office") }, false},
		{"remove again", nil, func(k kernel) (bool, error) { return false, k.remove("wg-office") }, false},
	}
}

// TestMessages holds every message to the one that a kernel took, byte for
// byte, and reads what it answered.
func TestMessages(t *testing.T) {
	if os.Getenv("DARKPANEL_WG_RECORD") == "1" {
		record(t)
	}
	b, err := os.ReadFile(recordings)
	if err != nil {
		t.Fatal(err)
	}
	var steps []recorded
	if err := json.Unmarshal(b, &steps); err != nil {
		t.Fatal(err)
	}
	for i, step := range messageSteps() {
		if i >= len(steps) || steps[i].Step != step.name {
			t.Fatalf("step %q is not recorded in its place", step.name)
		}
		left := steps[i].Exchanges
		k := kernel{now: time.Now, request: func(protocol int, typ, flags uint16, body []byte) ([][]byte, error) {
			if len(left) == 0 {
				t.Fatalf("%s: a request of type %d more than recorded: %x", step.name, typ, body)
			}
			e := left[0]
			left = left[1:]
			if e.Protocol != protocol || e.Type != typ || e.Flags != flags || e.Body != hex.EncodeToString(body) {
				t.Errorf("%s: request to %d of type %d, flags %#x\n%x\nwant to %d of type %d, flags %#x\n%s", step.name, protocol, typ, flags, body, e.Protocol, e.Type, e.Flags, e.Body)
			}
			if e.Errno != 0 {
				return nil, e.Errno
			}
			var answer [][]byte
			for _, a := range e.Answer {
				m, err := hex.DecodeString(a)
				if err != nil {
					t.Fatal(err)
				}
				answer = append(answer, m)
			}
			return answer, nil
		}, addresses: func() ([]netstat.Address, error) {
			var out []netstat.Address
			for _, a := range step.have {
				out = append(out, netstat.Address{Iface: "wg-office", Prefix: a})
			}
			return out, nil
		}}
		if changed, err := step.run(k); err != nil || changed != step.want || len(left) != 0 {
			t.Errorf("%s: %t, %v with %d recorded requests left; want %t and none", step.name, changed, err, len(left), step.want)
		}
	}
}

// record makes the recordings anew, as root on a machine that has loaded
// WireGuard:
//
//	DARKPANEL_WG_RECORD=1 go test ./internal/platform/wg -run TestMessages
//
// The interface is made in a network namespace that ends with this thread.
func record(t *testing.T) {
	t.Helper()
	if _, err := os.Stat("/sys/module/wireguard"); err != nil {
		t.Fatal("this machine has not loaded WireGuard, and a test does not make it do so")
	}
	done := make(chan []recorded)
	go func() {
		defer close(done)
		runtime.LockOSThread() // and never unlocked: the thread ends with the goroutine
		if err := unix.Unshare(unix.CLONE_NEWNET); err != nil {
			t.Error(err)
			return
		}
		var steps []recorded
		for _, step := range messageSteps() {
			r := recorded{Step: step.name}
			k := kernel{now: time.Now, addresses: netstat.Addresses, request: func(protocol int, typ, flags uint16, body []byte) ([][]byte, error) {
				msgs, err := netlink.Request(protocol, typ, flags, body)
				e := exchange{Protocol: protocol, Type: typ, Flags: flags, Body: hex.EncodeToString(body)}
				for _, m := range msgs {
					e.Answer = append(e.Answer, hex.EncodeToString(m))
				}
				if err != nil && !errors.As(err, &e.Errno) {
					t.Errorf("%s: %v", step.name, err)
				}
				r.Exchanges = append(r.Exchanges, e)
				return msgs, err
			}}
			if changed, err := step.run(k); err != nil || changed != step.want {
				t.Errorf("%s: %t, %v; want %t", step.name, changed, err, step.want)
			}
			steps = append(steps, r)
		}
		done <- steps
	}()
	steps, ok := <-done
	if !ok || t.Failed() {
		t.FailNow()
	}
	b, err := json.MarshalIndent(steps, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(recordings, append(b, '\n'), 0o644); err != nil { //nolint:gosec // G306: testdata committed to the repository
		t.Fatal(err)
	}
}
