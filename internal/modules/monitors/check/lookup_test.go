package check

import (
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

// TestLookup: however a host's resolver is set up, a lookup without an answer takes half of the timeout at most, 5 s
// at the longest, and asks once more after a quarter of it.
func TestLookup(t *testing.T) {
	for _, tt := range []struct {
		name     string
		seconds  int
		answers  []answer // of the first try and the second
		reason   string
		patience time.Duration
		took     time.Duration
	}{
		{"silent servers", 10, []answer{lost}, DNSFailed, 2500 * time.Millisecond, 5 * time.Second},
		{"silent servers and a short timeout", 2, []answer{lost}, DNSFailed, 500 * time.Millisecond, time.Second},
		{"silent servers and a long timeout", 30, []answer{lost}, DNSFailed, 2500 * time.Millisecond, 5 * time.Second},
		{"a name", 10, []answer{found}, "", 2500 * time.Millisecond, 0},
		{"an unknown name", 10, []answer{unknown}, NameUnknown, 2500 * time.Millisecond, 0},
		{"a server in trouble", 10, []answer{broken, broken}, DNSFailed, 2500 * time.Millisecond, 2500 * time.Millisecond},
		{"a server in trouble for a moment", 10, []answer{broken, found}, "", 2500 * time.Millisecond, 2500 * time.Millisecond},
		{"one query, which is lost, in a try", 10, []answer{gaveUp, found}, "", 2500 * time.Millisecond, 2500 * time.Millisecond},
		{"one query in a try and silence", 10, []answer{gaveUp, gaveUp}, DNSFailed, 2500 * time.Millisecond, 5 * time.Second},
		{"a host that opens no socket", 10, []answer{refused, refused}, PlaceRefused, 2500 * time.Millisecond, 2500 * time.Millisecond},
		{"a host that opens none for a moment", 10, []answer{refused, found}, "", 2500 * time.Millisecond, 2500 * time.Millisecond},
		{"a name without an address", 10, []answer{empty}, DNSFailed, 2500 * time.Millisecond, 0},
	} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t, nil)
			asked := 0
			b.lookup = func(ctx context.Context, _ string, patience time.Duration) ([]netip.Addr, error) {
				if patience != tt.patience {
					t.Errorf("%s: patience of %v, want %v", tt.name, patience, tt.patience)
				}
				asked++
				return tt.answers[min(asked, len(tt.answers))-1](ctx, patience)
			}
			b.dial = func(context.Context, *net.Dialer, netip.AddrPort) (net.Conn, error) {
				here, there := net.Pipe()
				_ = there.Close()
				return here, nil
			}
			began := time.Now()
			r := b.one(Check{Kind: KindTCP, Target: "shop.test:80", TimeoutSeconds: tt.seconds})
			b.want(tt.name, r, tt.reason)
			if took := time.Since(began); took != tt.took || asked != len(tt.answers) {
				t.Errorf("%s: it took %v and %d tries, want %v and %d", tt.name, took, asked, tt.took, len(tt.answers))
			}
		})
	}
}

// answer is how a lookup ends.
type answer func(ctx context.Context, patience time.Duration) ([]netip.Addr, error)

func lost(ctx context.Context, _ time.Duration) ([]netip.Addr, error) {
	<-ctx.Done()
	return nil, &net.DNSError{Err: "i/o timeout", IsTimeout: true}
}

func gaveUp(ctx context.Context, patience time.Duration) ([]netip.Addr, error) {
	ctx, cancel := context.WithTimeout(ctx, patience)
	defer cancel()
	return lost(ctx, patience)
}

func found(context.Context, time.Duration) ([]netip.Addr, error) {
	return []netip.Addr{netip.MustParseAddr("::ffff:" + inside1)}, nil
}

func empty(context.Context, time.Duration) ([]netip.Addr, error) { return nil, nil }

func unknown(context.Context, time.Duration) ([]netip.Addr, error) {
	return nil, &net.DNSError{Err: "no such host", IsNotFound: true}
}

func broken(context.Context, time.Duration) ([]netip.Addr, error) {
	return nil, &net.DNSError{Err: "server misbehaving", IsTemporary: true}
}

func refused(context.Context, time.Duration) ([]netip.Addr, error) { return nil, failure(PlaceRefused) }

// question is what a name server is asked.
type question struct {
	name string // without a final dot
	six  bool   // for the IPv6 addresses, not for those of IPv4
	turn int    // how often it was asked before and now, over either protocol
}

// nameServer is a DNS server that does with each question what play says: it "finds" inside1 for one about IPv4 and
// no address for the other, says "no such name", that it "cannot tell" or that its answer is "too long" for UDP, or
// says nothing. It listens at one port over both protocols.
type nameServer struct {
	t       *testing.T
	play    func(question) string
	address string

	mu    sync.Mutex
	asked []question
}

func newNameServer(t *testing.T, play func(question) string) *nameServer {
	t.Helper()
	streams, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &nameServer{t: t, play: play, address: streams.Addr().String()}
	packets, err := net.ListenPacket("udp", s.address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = streams.Close()
		_ = packets.Close()
	})
	go func() {
		query := make([]byte, 1500)
		for {
			n, from, err := packets.ReadFrom(query)
			if err != nil {
				return
			}
			if answer := s.answer(query[:n]); answer != nil {
				_, _ = packets.WriteTo(answer, from)
			}
		}
	}()
	go func() {
		for {
			c, err := streams.Accept()
			if err != nil {
				return
			}
			var length [2]byte
			_, _ = io.ReadFull(c, length[:])
			query := make([]byte, binary.BigEndian.Uint16(length[:]))
			_, _ = io.ReadFull(c, query)
			answer := s.answer(query)
			_, _ = c.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(answer))), answer...)) //nolint:gosec // G115: a short answer
			_ = c.Close()
		}
	}()
	return s
}

func (s *nameServer) answer(query []byte) []byte {
	rest := string(query[12:])
	asked := rest[:strings.IndexByte(rest, 0)+5] // the name, two bytes of type and two of class
	q := question{six: asked[len(asked)-3] == 28, turn: 1}
	var labels []string
	for left := asked; left[0] != 0; left = left[1+left[0]:] {
		labels = append(labels, left[1:1+left[0]])
	}
	q.name = strings.Join(labels, ".")
	s.mu.Lock()
	for _, before := range s.asked {
		if before.name == q.name && before.six == q.six {
			q.turn++
		}
	}
	s.asked = append(s.asked, q)
	s.mu.Unlock()
	answer := append([]byte{query[0], query[1], 0x81, 0x80, 0, 1, 0, 0, 0, 0, 0, 0}, asked...)
	switch s.play(q) {
	case "finds":
		if !q.six {
			answer[7] = 1
			answer = append(answer, 0xc0, 12, 0, 1, 0, 1, 0, 0, 0, 60, 0, 4, 198, 18, 0, 5)
		}
	case "no such name":
		answer[3] |= 3
	case "cannot tell":
		answer[3] |= 2
	case "too long":
		answer[2] |= 2
	default:
		return nil
	}
	return answer
}

// names are those it was asked for, each once.
func (s *nameServer) names() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, q := range s.asked {
		out = append(out, q.name)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// lookup is the real one, with s in the place of every name server of this host.
func (s *nameServer) lookup() func(context.Context, string, time.Duration) ([]netip.Addr, error) {
	return lookupBy(func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, s.address)
	})
}

// TestNameServers has Go's resolver ask a server of the test in the place of those of this host.
func TestNameServers(t *testing.T) {
	server := newNameServer(t, func(q question) string {
		host, domain, _ := strings.Cut(q.name, ".")
		switch {
		case domain != "example.com": // the search list of this host, where every name exists
			return "finds"
		case host == "silent", host == "lost" && q.turn == 1, host == "silent-for-6" && q.six, host == "silent-for-4" && !q.six:
			return ""
		case host == "unknown":
			return "no such name"
		case host == "trouble", host == "trouble-once" && q.turn == 1:
			return "cannot tell"
		case host == "large" && q.turn == 1:
			return "too long"
		}
		return "finds"
	})
	port := listen(t, func(net.Conn) {})
	b := newBench(t, nil)
	b.lookup = server.lookup()
	// Of a timeout of 4 s a lookup may take 2 s, and a server has 1 s to answer.
	cases := []struct {
		name, reason   string
		atLeast, below int // ms
	}{
		{"shop", "", 0, 1000},
		{"large", "", 0, 1000},
		{"lost", "", 1000, 2000},
		{"silent", DNSFailed, 2000, 2900},
		{"silent-for-6", "", 2000, 2900},
		{"silent-for-4", DNSFailed, 2000, 2900},
		{"unknown", NameUnknown, 0, 1000},
		{"trouble", DNSFailed, 1000, 2000},
		{"trouble-once", "", 0, 1000},
	}
	var checks []Check
	for _, c := range cases {
		checks = append(checks, Check{Kind: KindTCP, Target: c.name + ".example.com:" + port, TimeoutSeconds: 4})
	}
	for i, r := range b.run(checks...) {
		c := cases[i]
		b.want(c.name, r, c.reason)
		if r.Ms < c.atLeast || r.Ms >= c.below || c.reason == "" && r.Address != inside1 {
			t.Errorf("%s: %+v, want at least %d ms, less than %d, and the address of the server", c.name, r, c.atLeast, c.below)
		}
	}
	for _, name := range server.names() {
		if !strings.HasSuffix(name, ".example.com") {
			t.Errorf("asked for %s, which nobody named", name)
		}
	}

	// The first server of this host is down, so the name is found where the host has another one.
	conf, _ := os.ReadFile("/etc/resolv.conf")
	want := ""
	if strings.Count("\n"+string(conf), "\nnameserver") == 1 {
		want = DNSFailed
	}
	down, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = down.Close() }()
	var mu sync.Mutex
	first := ""
	b.lookup = lookupBy(func(ctx context.Context, _, address string) (net.Conn, error) {
		mu.Lock()
		first = cmp.Or(first, address)
		to := server.address
		if address == first {
			to = down.LocalAddr().String()
		}
		mu.Unlock()
		return (&net.Dialer{}).DialContext(ctx, "udp", to)
	})
	b.want("a server that is down", b.one(Check{Kind: KindTCP, Target: "shop.example.com:" + port, TimeoutSeconds: 4}), want)
}

// TestSearchList: Go's resolver goes on with the search list of the host after "no such name". The names it would make
// are looked up here as such, so that the test does not need a host with a list.
func TestSearchList(t *testing.T) {
	server := newNameServer(t, func(q question) string {
		if q.name == "large.example.com" && q.turn == 1 {
			return "too long"
		}
		return "finds"
	})
	find := func(wanted, name string) error {
		var refused atomic.Bool
		r := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			conn, err := (&net.Dialer{}).DialContext(ctx, network, server.address)
			if err != nil {
				return nil, err
			}
			return askOnly(conn, wanted, &refused), nil
		}}
		_, err := r.LookupNetIP(t.Context(), "ip", name+".")
		if refused.Load() {
			t.Errorf("%s: a name that is left out counts as a refusal of this host", name)
		}
		return err
	}
	for _, tt := range []struct {
		wanted, name string
		asked        bool
	}{
		{"shop.example.com", "shop.example.com", true},
		{"large.example.com", "large.example.com", true}, // over TCP after UDP
		{"shop.example.com", "shop.example.com.lan", false},
		{"nas.lan", "nas.lan.example.com", false},
		{"example.com", "example.com.example.com", false},
		{"nas", "nas", true},
		{"nas", "nas.lan", true},
	} {
		err := find(tt.wanted, tt.name)
		if asked := slices.Contains(server.names(), tt.name); (err == nil) != tt.asked || asked != tt.asked {
			t.Errorf("%s for %s: asked %v and %v, want asked %v", tt.name, tt.wanted, asked, err, tt.asked)
		}
	}
	// Over TCP, which "options use-vc" chooses, the length of the question stands before it.
	for name, want := range map[string]error{"\x03nas\x03lan\x00": io.ErrClosedPipe, "\x03nas\x03lan\x03nas\x03lan\x00": errOtherName} {
		here, there := net.Pipe()
		_ = there.Close()
		var refused atomic.Bool
		question := append(make([]byte, 2+12), name+"\x00\x01\x00\x01"...)
		if _, err := askOnly(here, "nas.lan", &refused).Write(question); !errors.Is(err, want) {
			t.Errorf("a question for %q over TCP: %v, want %v", name, err, want)
		}
	}
}

// deaf is a connection to a name server that this host does not let a query through.
type deaf struct{ *net.UDPConn }

func (deaf) Write([]byte) (int, error) { return 0, os.NewSyscallError("write", syscall.EPERM) }

// TestLookupErrors tells an error of the host itself, which is no result, from one of a name server.
func TestLookupErrors(t *testing.T) {
	open := func(errno syscall.Errno) func(context.Context, string, string) (net.Conn, error) {
		return func(context.Context, string, string) (net.Conn, error) {
			return nil, &net.OpError{Op: "dial", Net: "udp", Err: os.NewSyscallError("socket", errno)}
		}
	}
	closed, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	nobody := closed.LocalAddr().String()
	_ = closed.Close()
	server := newNameServer(t, func(question) string { return "no such name" })
	to := func(address string) func(context.Context, string, string) (net.Conn, error) {
		return func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, address)
		}
	}
	b := newBench(t, nil)
	for _, tt := range []struct {
		name   string
		dial   func(context.Context, string, string) (net.Conn, error)
		reason string
	}{
		{"no file descriptor left", open(syscall.EMFILE), PlaceRefused},
		{"a firewall of its own", func(ctx context.Context, _, _ string) (net.Conn, error) {
			conn, err := (&net.Dialer{}).DialContext(ctx, "udp", nobody)
			if err != nil {
				return nil, err
			}
			return deaf{conn.(*net.UDPConn)}, nil
		}, PlaceRefused},
		{"no way to the server", open(syscall.ENETUNREACH), DNSFailed},
		{"no server there", to(nobody), DNSFailed},
	} {
		b.lookup = lookupBy(tt.dial)
		r := b.one(Check{Kind: KindTCP, Target: "shop.example.com:80", TimeoutSeconds: 1})
		b.want(tt.name, r, tt.reason)
	}
	// A socket that could not be opened does not hide the answer that came over the next one.
	var turn atomic.Int32
	_, err = lookupBy(func(ctx context.Context, network, address string) (net.Conn, error) {
		if turn.Add(1) == 1 {
			return open(syscall.EMFILE)(ctx, network, address)
		}
		return to(server.address)(ctx, network, address)
	})(t.Context(), "shop.example.com", time.Second)
	if !unknownName(err) {
		t.Errorf("no such name, after a socket could not be opened: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := server.lookup()(ctx, "shop.example.com", time.Minute); err == nil || unknownName(err) {
		t.Errorf("a lookup nobody waits for: %v", err)
	}
}
