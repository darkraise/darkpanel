package netguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"syscall"
	"testing"
)

func TestPolicies(t *testing.T) {
	for _, group := range []struct {
		network                    string
		public, named, namedPublic bool
		addrs                      []string
	}{
		{"public", true, true, true, []string{
			"93.184.216.34", "::ffff:93.184.216.34", "1.0.0.0", "169.253.255.255", "169.255.0.0", "168.63.129.15",
			"168.63.129.17", "192.0.1.1", "223.255.255.255", "2606:4700::1", "64:ff9b:2::1", "2001:1::1", "2003::1",
		}},
		{"public", false, true, true, []string{"64:ff9b::5db8:d822"}},
		{"private", false, true, false, []string{
			"10.0.0.5", "::ffff:10.0.0.5", "64:ff9b::a00:5", "172.16.0.1", "192.168.1.1", "192.0.0.1", "198.18.0.10",
			"fd12:3456::1", "fd00:ec2::253", "fd00:ec2::255",
		}},
		{"tailnet", false, true, false, []string{
			"100.64.0.0", "100.100.99.255", "100.100.101.0", "100.127.255.255", "::ffff:100.64.0.1", "fd7a:115c:a1e0::1",
			"fd7a:115c:a1e0:ffff:ffff:ffff:ffff:ffff",
		}},
		{"local", false, true, false, []string{"127.0.0.1", "127.255.255.255", "::1", "::ffff:127.0.0.1", "64:ff9b::7f00:1"}},
		// Azure's platform address is a public one, which the probe of a DERP server never refused.
		{"public", true, false, false, []string{"168.63.129.16", "::ffff:168.63.129.16"}},
		{"public", false, false, false, []string{"64:ff9b::a83f:8110"}},
		{"tailnet", false, false, false, []string{"100.100.100.0", "100.100.100.200", "100.100.100.255", "::ffff:100.100.100.200", "64:ff9b::6464:64c8"}},
		{"private", false, false, false, []string{
			"0.0.0.0", "0.255.255.255", "169.254.0.0", "169.254.169.254", "169.254.255.255", "::ffff:169.254.169.254",
			"64:ff9b::a9fe:a9fe", "224.0.0.0", "239.255.255.255", "240.0.0.1", "255.255.255.255", "::ffff:255.255.255.255",
			"::", "::2", "::a9fe:a9fe", "::ffff:ffff", "::ffff:0:0:0", "::ffff:0:a9fe:a9fe", "::ffff:0:ffff:ffff",
			"64:ff9b:1::", "64:ff9b:1:ffff:ffff:ffff:ffff:ffff", "2001::", "2001:0:ffff:ffff:ffff:ffff:ffff:ffff",
			"2002::", "2002:a9fe:a9fe::1", "2002:ffff:ffff:ffff:ffff:ffff:ffff:ffff",
			"fe80::1", "fe80::a9fe:a9fe", "febf:ffff:ffff:ffff:ffff:ffff:ffff:ffff", "fec0::1",
			"feff:ffff:ffff:ffff:ffff:ffff:ffff:ffff", "ff02::1", "ffff:ffff:ffff:ffff:ffff:ffff:ffff:ffff",
			"fd00:ec2::254", "fd00:ec2::23", "fd20:ce::254", "fd00:c1::a9fe:a9fe", "fd00:42::42", "fd00:a9fe:a9fe::1",
			"fe80::1%eth0", "fd12:3456::1%eth0", "2606:4700::1%eth0",
		}},
	} {
		for _, s := range group.addrs {
			a := netip.MustParseAddr(s)
			if p, n, np := Public.Allows(a), Named.Allows(a), NamedPublic.Allows(a); p != group.public || n != group.named || np != group.namedPublic {
				t.Errorf("%s: Public %v, Named %v, NamedPublic %v; want %v, %v, %v", s, p, n, np, group.public, group.named, group.namedPublic)
			}
			if got := Network(a); got != group.network {
				t.Errorf("Network(%s) = %q, want %q", s, got, group.network)
			}
			for _, p := range []Policy{Public, Named, NamedPublic} {
				err := p.Control(context.Background(), "tcp", netip.AddrPortFrom(a, 80).String(), nil)
				if errors.Is(err, ErrRefused) == p.Allows(a) || (err == nil) != p.Allows(a) {
					t.Errorf("policy %d: Control of %s = %v, while Allows says %v", p, s, err, p.Allows(a))
				}
			}
		}
	}
	for _, p := range []Policy{Public, Named, NamedPublic} {
		if p.Allows(netip.Addr{}) {
			t.Errorf("policy %d allows no address at all", p)
		}
		if err := p.Control(context.Background(), "tcp", "example.com:80", nil); !errors.Is(err, ErrRefused) {
			t.Errorf("policy %d: Control of a name = %v, want a refusal", p, err)
		}
	}
}

// TestControlStopsTheDial shows that a refused address is never connected to, and that the dialer's error still
// says so.
func TestControlStopsTheDial(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	d := net.Dialer{ControlContext: Public.Control}
	if _, err := d.DialContext(context.Background(), "tcp", l.Addr().String()); Failure(err) != "address_refused" {
		t.Errorf("a dial of loopback under Public: %v, want it refused", err)
	}
	d.ControlContext = Named.Control
	c, err := d.DialContext(context.Background(), "tcp", l.Addr().String())
	if err != nil {
		t.Fatalf("a dial of loopback under Named: %v", err)
	}
	defer func() { _ = c.Close() }()
	first, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Close() }()
	if first.RemoteAddr().String() != c.LocalAddr().String() {
		t.Errorf("the first connection came from %s, want the allowed dial from %s", first.RemoteAddr(), c.LocalAddr())
	}
}

func TestFailure(t *testing.T) {
	dial := func(errno syscall.Errno) error {
		return fmt.Errorf("probe: %w", &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", errno)})
	}
	for _, tt := range []struct {
		err  error
		want string
	}{
		{&net.OpError{Op: "dial", Net: "tcp", Err: ErrRefused}, "address_refused"},
		{dial(syscall.ECONNREFUSED), "connection_refused"},
		{dial(syscall.ENETUNREACH), "unreachable"},
		{dial(syscall.EHOSTUNREACH), "unreachable"},
		{dial(syscall.ETIMEDOUT), "timeout"},
		{&net.OpError{Op: "dial", Net: "tcp", Err: os.ErrDeadlineExceeded}, "timeout"},
		{fmt.Errorf("probe: %w", context.DeadlineExceeded), "timeout"},
		{dial(syscall.EACCES), "place_refused"},
		{dial(syscall.EPERM), "place_refused"},
		{dial(syscall.EMFILE), "place_refused"},
		{dial(syscall.ENFILE), "place_refused"},
		{dial(syscall.EADDRNOTAVAIL), "place_refused"},
		{dial(syscall.ENOBUFS), "place_refused"},
		{dial(syscall.ENOMEM), "place_refused"},
		{dial(syscall.ECONNRESET), ""},
		{context.Canceled, ""},
		{errors.New("something else"), ""},
	} {
		if got := Failure(tt.err); got != tt.want {
			t.Errorf("Failure(%v) = %q, want %q", tt.err, got, tt.want)
		}
	}
}
