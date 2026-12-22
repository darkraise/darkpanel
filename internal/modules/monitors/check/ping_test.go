package check

import (
	"context"
	"encoding/binary"
	"maps"
	"net"
	"net/netip"
	"os"
	"slices"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

type packet struct {
	from  string
	bytes []byte
}

// wire plays the raw socket: answers says what comes back for the request with that number, and after how long.
type wire struct {
	answers func(number int, request []byte) []packet
	delay   time.Duration
	sendErr error

	mu       sync.Mutex
	sent     []time.Time
	deadline time.Time
	moved    chan struct{} // closed when deadline changes
	in       chan packet
	closed   bool
}

func newWire(answers func(int, []byte) []packet) *wire {
	return &wire{answers: answers, moved: make(chan struct{}), in: make(chan packet, 100)}
}

func (w *wire) WriteTo(b []byte, _ net.Addr) (int, error) {
	if w.sendErr != nil {
		return 0, w.sendErr
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.sent = append(w.sent, time.Now())
	for _, p := range w.answers(len(w.sent)-1, append([]byte{}, b...)) {
		time.AfterFunc(w.delay, func() { w.in <- p })
	}
	return len(b), nil
}

func (w *wire) ReadFrom(b []byte) (int, net.Addr, error) {
	for {
		w.mu.Lock()
		deadline, moved := w.deadline, w.moved
		w.mu.Unlock()
		var over <-chan time.Time
		if !deadline.IsZero() {
			over = time.After(time.Until(deadline))
		}
		select {
		case p := <-w.in:
			return copy(b, p.bytes), &net.IPAddr{IP: net.ParseIP(p.from)}, nil
		case <-over:
			return 0, nil, &net.OpError{Op: "read", Net: "ip", Err: os.ErrDeadlineExceeded}
		case <-moved:
		}
	}
}

func (w *wire) SetReadDeadline(at time.Time) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.deadline = at
	close(w.moved)
	w.moved = make(chan struct{})
	return nil
}

func (w *wire) SetDeadline(at time.Time) error   { return w.SetReadDeadline(at) }
func (w *wire) SetWriteDeadline(time.Time) error { return nil }
func (w *wire) LocalAddr() net.Addr              { return &net.IPAddr{} }

func (w *wire) Close() error {
	w.closed = true
	return nil
}

// reply turns an echo request into its answer.
func reply(request []byte) []byte {
	b := append([]byte{}, request...)
	b[0] = map[byte]byte{8: 0, 128: 129}[b[0]]
	return b
}

func TestPing(t *testing.T) {
	changed := func(b []byte, i int) []byte {
		b[i]++
		return b
	}
	// What a raw socket sees besides the answer: other people's, and its own request on loopback.
	strange := func(host string, request []byte) []packet {
		return []packet{
			{host, request},
			{host, changed(reply(request), 1)},  // another code
			{host, changed(reply(request), 5)},  // another id
			{host, changed(reply(request), 23)}, // another body
			{host, reply(request)[:20]},
			{host, append(reply(request), 0)},
			{host, []byte{}},
			{inside2, reply(request)},
			{host, func() []byte { b := reply(request); binary.BigEndian.PutUint16(b[6:], 7); return b }()}, // a number never sent
		}
	}
	for _, tt := range []struct {
		name    string
		addrs   []string // to inside2 this host has no route
		seconds int
		delay   time.Duration
		answers func(host string, number int, request []byte) []packet
		reason  string
		address string
		sent    int
		ms      int
		took    time.Duration
	}{
		{"an answer", []string{inside1}, 10, 20 * time.Millisecond,
			func(host string, _ int, r []byte) []packet { return []packet{{host, reply(r)}} }, "", inside1, 1, 20, 20 * time.Millisecond},
		{"over IPv6", []string{inside6}, 10, 20 * time.Millisecond,
			func(host string, _ int, r []byte) []packet { return []packet{{host, reply(r)}} }, "", inside6, 1, 20, 20 * time.Millisecond},
		{"both families", []string{inside6, inside1}, 10, time.Millisecond,
			func(host string, _ int, r []byte) []packet { return []packet{{host, reply(r)}} }, "", inside1, 1, 1, time.Millisecond},
		{"both families, without a way over IPv4", []string{inside6, inside2}, 10, time.Millisecond,
			func(host string, _ int, r []byte) []packet { return []packet{{host, reply(r)}} }, "", inside6, 1, 1, time.Millisecond},
		{"both families, with a way to the second of IPv4", []string{inside2, inside6, inside1}, 10, time.Millisecond,
			func(host string, _ int, r []byte) []packet { return []packet{{host, reply(r)}} }, "", inside1, 1, 1, time.Millisecond},
		{"strangers first", []string{inside1}, 10, time.Millisecond,
			func(host string, _ int, r []byte) []packet { return append(strange(host, r), packet{host, reply(r)}) }, "", inside1, 1, 1, time.Millisecond},
		{"strangers only", []string{inside1}, 10, time.Millisecond,
			func(host string, _ int, r []byte) []packet { return strange(host, r) }, Timeout, inside1, 3, 10000, 10 * time.Second},
		{"strangers only over IPv6", []string{inside6}, 5, time.Millisecond,
			func(host string, _ int, r []byte) []packet { return strange(host, r) }, Timeout, inside6, 3, 5000, 5 * time.Second},
		{"the third is answered", []string{inside1}, 10, 30 * time.Millisecond, func(host string, n int, r []byte) []packet {
			if n < 2 {
				return nil
			}
			return []packet{{host, reply(r)}}
		}, "", inside1, 3, 30, 2030 * time.Millisecond},
		{"the first is answered late", []string{inside1}, 10, 1500 * time.Millisecond, func(host string, n int, r []byte) []packet {
			if n > 0 {
				return nil
			}
			return []packet{{host, reply(r)}}
		}, "", inside1, 2, 1500, 1500 * time.Millisecond},
		{"nobody", []string{inside1}, 2, 0, func(string, int, []byte) []packet { return nil }, Timeout, inside1, 2, 2000, 2 * time.Second},
	} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t, map[string][]string{"router.test": tt.addrs})
			w := newWire(func(n int, request []byte) []packet { return tt.answers(tt.address, n, request) })
			w.delay = tt.delay
			b.source = func(a netip.Addr) (netip.Addr, error) {
				if a.String() == inside2 {
					return netip.Addr{}, syscall.ENETUNREACH
				}
				return netip.MustParseAddr(ownInside), nil
			}
			network := ""
			b.packets = func(_ context.Context, asked string, hops int) (net.PacketConn, error) {
				if hops != 0 {
					t.Errorf("%s: a hop limit of %d", tt.name, hops)
				}
				network = asked
				return w, nil
			}
			began := time.Now()
			r := b.one(Check{Kind: KindPing, Target: "router.test", TimeoutSeconds: tt.seconds})
			took := time.Since(began)
			b.want(tt.name, r, tt.reason)
			if r.Address != tt.address || r.Network != "private" || r.Ms != tt.ms || took != tt.took || len(w.sent) != tt.sent || !w.closed {
				t.Errorf("%s: %+v after %v and %d requests; want %s, %d ms, %v and %d", tt.name, r, took, len(w.sent), tt.address, tt.ms, tt.took, tt.sent)
			}
			for i, at := range w.sent {
				if at.Sub(began) != time.Duration(i)*time.Second {
					t.Errorf("%s: request %d was sent after %v", tt.name, i, at.Sub(began))
				}
			}
			want := "ip4:icmp"
			if netip.MustParseAddr(tt.address).Is6() {
				want = "ip6:ipv6-icmp"
			}
			if network != want {
				t.Errorf("%s: the socket is one of %q, want %q", tt.name, network, want)
			}
		})
	}
}

// TestPingIdentity: each ping has an id and bytes of its own, or two of one machine would take each other's answers.
func TestPingIdentity(t *testing.T) {
	b := newBench(t, map[string][]string{"router.test": {inside1}})
	ids, bodies := map[string]bool{}, map[string]bool{}
	for range 4 {
		w := newWire(func(_ int, r []byte) []packet {
			ids[string(r[4:6])], bodies[string(r[8:])] = true, true
			return []packet{{inside1, reply(r)}}
		})
		b.packets = func(context.Context, string, int) (net.PacketConn, error) { return w, nil }
		b.want("a ping", b.one(Check{Kind: KindPing, Target: "router.test"}), "")
	}
	if len(ids) < 2 || len(bodies) != 4 || bodies[string(make([]byte, 16))] {
		t.Errorf("four pings had the ids %x and the bytes %x, want random ones", slices.Collect(maps.Keys(ids)), slices.Collect(maps.Keys(bodies)))
	}
}

func TestPingErrors(t *testing.T) {
	b := newBench(t, map[string][]string{"router.test": {inside1}})
	opens := func(err error) {
		b.packets = func(context.Context, string, int) (net.PacketConn, error) {
			return nil, os.NewSyscallError("socket", err)
		}
	}
	sends := func(err error) {
		b.packets = func(context.Context, string, int) (net.PacketConn, error) {
			w := newWire(nil)
			w.sendErr = os.NewSyscallError("sendto", err)
			return w, nil
		}
	}
	for _, tt := range []struct {
		when   func(error)
		errno  syscall.Errno
		reason string
	}{
		{opens, syscall.EPERM, CannotPing},
		{opens, syscall.EACCES, CannotPing},
		{opens, syscall.EMFILE, PlaceRefused},
		{opens, syscall.EAFNOSUPPORT, Unreachable},
		{sends, syscall.EPERM, PlaceRefused},
		{sends, syscall.EACCES, PlaceRefused},
		{sends, syscall.ENOBUFS, PlaceRefused},
		{sends, syscall.ENETUNREACH, Unreachable},
		{sends, syscall.EHOSTUNREACH, Unreachable},
	} {
		tt.when(tt.errno)
		r := b.one(Check{Kind: KindPing, Target: "router.test"})
		b.want(tt.errno.Error(), r, tt.reason)
		if want := map[bool]string{true: Failed, false: Unmeasured}[tt.reason == Unreachable]; r.Outcome != want {
			t.Errorf("%v: %s, want %s", tt.errno, r.Outcome, want)
		}
	}
	b.want("an unknown name", b.one(Check{Kind: KindPing, Target: "gone.test"}), NameUnknown)
}

// TestRealPing pings this host, where its user may open a raw socket.
func TestRealPing(t *testing.T) {
	for _, address := range []string{"127.0.0.1", "::1"} {
		b := newBench(t, nil)
		r := b.one(Check{Kind: KindPing, Target: address, TimeoutSeconds: 3})
		if r.Reason == CannotPing || r.Reason == Unreachable {
			t.Logf("%s: %s", address, r.Reason)
			continue
		}
		b.want(address, r, "")
		if r.Network != "local" || r.Address != address {
			t.Errorf("%s: %+v", address, r)
		}
		p := &probe{r: NewRunner(), check: Check{Kind: KindPing}, at: netip.AddrPortFrom(netip.MustParseAddr(address), 0)}
		ctx, cancel := context.WithTimeout(t.Context(), nearTime)
		defer cancel()
		if !withinTwoRouters(ctx, p) {
			t.Errorf("%s is more than two routers away", address)
		}
	}
}
