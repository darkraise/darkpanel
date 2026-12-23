package check

import (
	"bytes"
	"context"
	"crypto/x509"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/darkraise/darkpanel/internal/netguard"
)

// panicConn panics when it is read, as a parser would for an answer nobody thought of.
type panicConn struct{ net.Conn }

func (panicConn) Read([]byte) (int, error) { panic("reader: s3cret") }

func TestPanicIsAResult(t *testing.T) {
	p := newPKI(t)
	secured := listenTLS(t, p.leaf(t, nil, "judge.test", "shop.test").forTLS(p.sub))
	port := serve(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	b := newBench(t, map[string][]string{"shop.test": {inside1}, "judge.test": {inside1}, "dial.test": {inside2},
		"race.test": {inside6, inside2}, "read.test": {outside1}})
	b.store.file = p.file
	b.judge = func(shown []*x509.Certificate, name string, roots *x509.CertPool, now time.Time) ([]string, time.Time) {
		if name == "judge.test" {
			panic("judge: s3cret")
		}
		return judge(shown, name, roots, now)
	}
	open := b.dial
	b.dial = func(ctx context.Context, d *net.Dialer, to netip.AddrPort) (net.Conn, error) {
		switch to.Addr().String() {
		case inside2, inside6:
			panic("dial: s3cret")
		}
		conn, err := open(ctx, d, to)
		if to.Addr().String() == outside1 {
			return panicConn{conn}, err
		}
		return conn, err
	}
	var logged bytes.Buffer
	checks := []Check{
		{ID: "a", Kind: KindHTTP, Target: "http://shop.test:" + port + "/", TimeoutSeconds: 5},
		{ID: "judge", Kind: KindHTTP, Target: "https://judge.test:" + secured + "/?s3cret", TimeoutSeconds: 5},
		{ID: "dial", Kind: KindTCP, Target: "dial.test:" + port, TimeoutSeconds: 5},
		{ID: "race", Kind: KindTCP, Target: "race.test:" + port, TimeoutSeconds: 5},
		{ID: "read", Kind: KindHTTP, Target: "http://read.test:" + port + "/?s3cret", TimeoutSeconds: 5},
		{ID: "z", Kind: KindTLS, Target: "shop.test:" + secured, TimeoutSeconds: 5},
	}
	out, err := b.Run(t.Context(), slog.New(slog.NewTextHandler(&logged, nil)), RunInput{Checks: checks, At: time.Now(), Now: true})
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range out.Results {
		want := BadAnswer
		if i == 0 || i == len(checks)-1 {
			want = ""
		}
		b.want(checks[i].ID, r, want)
	}
	// The connection of race.test panics in both of its races.
	if n := strings.Count(logged.String(), "handler panic"); n != 5 || strings.Contains(logged.String(), "s3cret") {
		t.Errorf("%d panics in the log, want 5, without their values:\n%s", n, logged.String())
	}
}

// TestAddressFamilies follows net.Dialer: the family of the first address goes first, the other joins after 300 ms
// or a failure, and the first family's error counts.
func TestAddressFamilies(t *testing.T) {
	refused := &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}
	noRoute := &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ENETUNREACH)}
	for _, tt := range []struct {
		name    string
		addrs   []string
		answers map[string]any // nil answers, a time answers after it, an error fails at once, "silent" waits
		reason  string
		address string
		took    time.Duration
	}{
		{"both answer", []string{inside6, inside1}, map[string]any{}, "", inside6, 0},
		{"the first is silent", []string{inside6, inside1}, map[string]any{inside6: "silent"}, "", inside1, 300 * time.Millisecond},
		{"the first fails", []string{inside6, inside1}, map[string]any{inside6: refused}, "", inside1, 0},
		{"both silent", []string{inside6, inside1}, map[string]any{inside6: "silent", inside1: "silent"}, Timeout, inside6, 10 * time.Second},
		{"the first is silent, the other has no route", []string{inside1, inside6}, map[string]any{inside1: "silent", inside6: noRoute}, Timeout, inside1, 10 * time.Second},
		{"two of one family", []string{inside1, inside2}, map[string]any{inside1: refused}, "", inside2, 0},
		{"two of one family, the first silent", []string{inside1, inside2}, map[string]any{inside1: "silent"}, "", inside2, 5 * time.Second},
		{"two of one family, none answers", []string{inside1, inside2}, map[string]any{inside1: refused, inside2: "silent"}, ConnectionRefused, inside1, 10 * time.Second},
		{"six of one family, each of which has 2 s", []string{inside1, "198.18.0.11", "198.18.0.12", "198.18.0.13", inside2, "198.18.0.14"},
			map[string]any{inside1: "silent", "198.18.0.11": "silent", "198.18.0.12": "silent", "198.18.0.13": "silent"}, "", inside2, 8 * time.Second},
		{"a refused one between", []string{"fe80::1", inside1}, map[string]any{}, "", inside1, 0},
		{"both answer late, the first before the other", []string{inside6, inside1},
			map[string]any{inside6: 400 * time.Millisecond, inside1: 200 * time.Millisecond}, "", inside6, 400 * time.Millisecond},
	} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t, map[string][]string{"shop.test": tt.addrs})
			var mu sync.Mutex
			opened, closed := 0, 0
			b.dial = func(ctx context.Context, _ *net.Dialer, to netip.AddrPort) (net.Conn, error) {
				switch what := tt.answers[to.Addr().String()].(type) {
				case error:
					return nil, what
				case string:
					<-ctx.Done()
					return nil, ctx.Err()
				case time.Duration:
					time.Sleep(what) // and answers although nobody waits any more
				}
				here, there := net.Pipe()
				mu.Lock()
				opened++
				mu.Unlock()
				go func() {
					_, _ = there.Read(make([]byte, 1))
					mu.Lock()
					defer mu.Unlock()
					closed++
				}()
				return here, nil
			}
			began := time.Now()
			r := b.one(Check{Kind: KindTCP, Target: "shop.test:80", TimeoutSeconds: 10})
			took := time.Since(began)
			time.Sleep(time.Second)
			synctest.Wait()
			b.want(tt.name, r, tt.reason)
			if r.Address != tt.address || took != tt.took {
				t.Errorf("%s: %s after %v, want %s after %v", tt.name, r.Address, took, tt.address, tt.took)
			}
			if both := tt.reason != "" && slices.Contains(tt.addrs, inside6); r.BothTried != both {
				t.Errorf("%s: both families failed: %t, want %t", tt.name, r.BothTried, both)
			}
			mu.Lock()
			defer mu.Unlock()
			if opened != closed {
				t.Errorf("%s: %d connections were opened and %d closed", tt.name, opened, closed)
			}
		})
	}
}

// TestReasonsOfErrors tells an error of the host itself, which is no result, from one of the way or of the target.
func TestReasonsOfErrors(t *testing.T) {
	b := newBench(t, map[string][]string{"shop.test": {inside1}, "six.test": {inside6}, "no-route.test": {outside6}})
	b.source = func(a netip.Addr) (netip.Addr, error) {
		if a == netip.MustParseAddr(outside6) {
			return netip.Addr{}, syscall.EACCES
		}
		return netip.MustParseAddr(inside2), nil
	}
	for _, tt := range []struct {
		errno  syscall.Errno
		target string
		reason string
	}{
		{syscall.ECONNREFUSED, "shop.test", ConnectionRefused},
		{syscall.ENETUNREACH, "shop.test", Unreachable},
		{syscall.EHOSTUNREACH, "shop.test", Unreachable},
		{syscall.EHOSTDOWN, "shop.test", Unreachable},
		{syscall.EINVAL, "shop.test", Unreachable}, // a route that swallows
		{syscall.ETIMEDOUT, "shop.test", Timeout},
		{syscall.ECONNRESET, "shop.test", ConnectionClosed},
		{syscall.EACCES, "shop.test", PlaceRefused},
		{syscall.EPERM, "shop.test", PlaceRefused},
		{syscall.EMFILE, "shop.test", PlaceRefused},
		{syscall.ENFILE, "shop.test", PlaceRefused},
		{syscall.EADDRNOTAVAIL, "shop.test", PlaceRefused},
		{syscall.ENOBUFS, "shop.test", PlaceRefused},
		{syscall.ENOMEM, "shop.test", PlaceRefused},
		{syscall.EMFILE, "six.test", PlaceRefused},
		{syscall.EACCES, "six.test", Unreachable}, // from a firewall on the way, as the host has a route
		{syscall.EACCES, "no-route.test", PlaceRefused},
	} {
		b.dial = func(context.Context, *net.Dialer, netip.AddrPort) (net.Conn, error) {
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", tt.errno)}
		}
		r := b.one(Check{Kind: KindTCP, Target: tt.target + ":80"})
		b.want(tt.target+" with "+tt.errno.Error(), r, tt.reason)
		if (r.Outcome == Unmeasured) != (tt.reason == PlaceRefused) {
			t.Errorf("%v has the outcome %s", tt.errno, r.Outcome)
		}
	}
	closed := listen(t, func(net.Conn) {})
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_ = free.Close()
	b.dial = dial
	b.names["here.test"] = []string{"127.0.0.1"}
	b.want("a port that listens", b.one(Check{Kind: KindTCP, Target: "here.test:" + closed}), "")
	b.want("a port that does not", b.one(Check{Kind: KindTCP, Target: "here.test:" + free.Addr().String()[len("127.0.0.1:"):]}), ConnectionRefused)
}

func TestNetworks(t *testing.T) {
	port := listen(t, func(c net.Conn) { _, _ = io.WriteString(c, "HTTP/1.1 500 No\r\n\r\n") })
	b := newBench(t, map[string][]string{"near.test": {outside1}, "far.test": {outside2}, "nat.test": {natted1},
		"tailnet.test": {tailnet1}, "lan.test": {inside1}, "self.test": {"127.0.0.1"}, "own.test": {ownInside},
		"own-public.test": {own1}, "own-second.test": {own2}, "own6.test": {own6}})
	var asked []string
	b.within = func(_ context.Context, p *probe) bool {
		a := p.at.Addr().String()
		asked = append(asked, a)
		return a == outside1
	}
	want := map[string]string{"near.test": "nearby", "far.test": "public", "nat.test": "public", "tailnet.test": "tailnet", "lan.test": "private", "self.test": "local",
		"own.test": "local", "own-public.test": "local", "own-second.test": "local", "own6.test": "local"}
	look := func(when string) {
		t.Helper()
		for host, network := range want {
			if r := b.one(Check{Kind: KindTCP, Target: host + ":" + port}); r.Outcome != OK || r.Network != network {
				t.Errorf("%s: %s is %q, want %q (%+v)", when, host, r.Network, network, r)
			}
		}
	}
	look("the first time")
	slices.Sort(asked)
	once := []string{natted1, outside1, outside2}
	if !slices.Equal(asked, once) {
		t.Errorf("asked %q, want the public ones: %q", asked, once)
	}
	look("the second time")
	b.dial = func(context.Context, *net.Dialer, netip.AddrPort) (net.Conn, error) { return nil, syscall.ECONNREFUSED }
	if r := b.one(Check{Kind: KindTCP, Target: "near.test:" + port}); r.Reason != ConnectionRefused || r.Network != "nearby" {
		t.Errorf("a near one that fails: %+v, want it known as near", r)
	}
	if len(asked) != 3 {
		t.Errorf("asked again on the same day: %q", asked)
	}
	b.dial = newBench(t, nil).dial
	for _, known := range b.near {
		known.until = time.Now().Add(-time.Second)
	}
	look("the next day")
	if len(asked) != 6 {
		t.Errorf("asked %d times on the second day, want 3", len(asked)-3)
	}

	// Only a check that passed is reason to ask: a router whose line is down answers for every address, and would
	// make those of the internet its neighbours for a day.
	b.names["routed.test"] = []string{"93.184.216.40"}
	asked = nil
	if r := b.one(Check{Kind: KindHTTP, Target: "http://routed.test:" + port + "/"}); r.Reason != WrongStatus || r.Network != "public" {
		t.Errorf("a site that fails: %+v, want it to be public", r)
	}
	if len(asked) != 0 {
		t.Errorf("asked %q after a check that failed", asked)
	}

	// A test that the end of the batch cuts short tells nothing.
	ctx, cancel := context.WithCancel(t.Context())
	b.near = map[netip.Addr]*proximity{}
	b.within = func(ctx context.Context, _ *probe) bool { cancel(); <-ctx.Done(); return false }
	in := RunInput{Checks: []Check{{ID: "x", Kind: KindTCP, Target: "near.test:" + port, TimeoutSeconds: 5}}, At: time.Now(), Now: true}
	if _, err := b.Run(ctx, slog.New(slog.DiscardHandler), in); !errors.Is(err, context.Canceled) {
		t.Errorf("a batch whose reader went away: %v", err)
	}
	if len(b.near) != 0 {
		t.Errorf("a test cut short is remembered: %v", b.near)
	}
}

// TestOwnAddress shows that every address of this host is local, whatever its range, with the real list of them.
func TestOwnAddress(t *testing.T) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	tried := 0
	for _, a := range addrs {
		p, err := netip.ParsePrefix(a.String())
		if err != nil || p.Addr().IsLoopback() || !netguard.Named.Allows(p.Addr()) {
			continue
		}
		l, err := net.Listen("tcp", netip.AddrPortFrom(p.Addr(), 0).String())
		if err != nil {
			t.Logf("no listener at %s: %v", p.Addr(), err)
			continue
		}
		tried++
		b := newBench(t, nil)
		b.dial, b.networks = dial, networks
		if r := b.one(Check{Kind: KindTCP, Target: l.Addr().String()}); r.Outcome != OK || r.Network != "local" {
			t.Errorf("an address of this host: %+v, want local", r)
		}
		_ = l.Close()
		if r := b.one(Check{Kind: KindTCP, Target: l.Addr().String()}); r.Reason != ConnectionRefused || r.Network != "local" {
			t.Errorf("a closed port of this host: %+v, want local", r)
		}
	}
	if tried == 0 {
		t.Skip("this host has no address but loopback")
	}
}

// TestNearness: checks that end at the same moment ask once whether their address is near and all get the answer,
// at first and when a day is over.
func TestNearness(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t, map[string][]string{"near.test": {outside1}})
		b.dial = func(context.Context, *net.Dialer, netip.AddrPort) (net.Conn, error) {
			here, there := net.Pipe()
			_ = there.Close()
			return here, nil
		}
		var mu sync.Mutex
		asked := 0
		b.within = func(context.Context, *probe) bool {
			mu.Lock()
			asked++
			mu.Unlock()
			time.Sleep(50 * time.Millisecond)
			return true
		}
		look := func(when string, want int) {
			t.Helper()
			checks := make([]Check, 20)
			for i := range checks {
				checks[i] = Check{Kind: KindTCP, Target: "near.test:80"}
			}
			networks := map[string]int{}
			for _, r := range b.run(checks...) {
				networks[r.Network]++
			}
			if networks["nearby"] != len(checks) {
				t.Errorf("%s: the networks %v, want nearby for all", when, networks)
			}
			if asked != want {
				t.Errorf("%s: asked %d times by then, want %d", when, asked, want)
			}
		}
		look("at first", 1)
		time.Sleep(24*time.Hour - time.Minute)
		look("within the day", 1)
		time.Sleep(time.Minute)
		look("the next day", 2)

		// Whoever asks waits for 1.5 s at most.
		b.near = map[netip.Addr]*proximity{}
		b.within = func(ctx context.Context, _ *probe) bool { <-ctx.Done(); return false }
		began := time.Now()
		for _, r := range b.run(Check{Kind: KindTCP, Target: "near.test:80"}, Check{Kind: KindTCP, Target: "near.test:80"}) {
			if r.Network != "public" || r.Ms > 1 {
				t.Errorf("one that is far: %+v, want public, and the time of its answer", r)
			}
		}
		if took := time.Since(began); took != 1500*time.Millisecond {
			t.Errorf("asked for %v, want 1.5 s", took)
		}

		// The others wait no longer than their own batch.
		b.near = map[netip.Addr]*proximity{}
		var first sync.WaitGroup
		first.Go(func() { b.run(Check{Kind: KindTCP, Target: "near.test:80"}) })
		synctest.Wait()
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		began = time.Now()
		in := RunInput{Checks: []Check{{ID: "x", Kind: KindTCP, Target: "near.test:80", TimeoutSeconds: 5}}, Now: true}
		if _, err := b.Run(ctx, slog.New(slog.DiscardHandler), in); !errors.Is(err, context.DeadlineExceeded) || time.Since(began) != 100*time.Millisecond {
			t.Errorf("a batch whose reader went away ended after %v with %v", time.Since(began), err)
		}
		first.Wait()
	})
}

func TestRememberedNetworks(t *testing.T) {
	r := NewRunner()
	add := func(i int, lasts time.Duration) {
		a := netip.AddrFrom4([4]byte{93, 184, byte(i / 256), byte(i % 256)}) //nolint:gosec // G115: i stays below 1000
		r.remember(a, &proximity{until: time.Now().Add(lasts)})
	}
	for i := range 500 {
		add(i, map[bool]time.Duration{true: -time.Hour, false: time.Hour}[i < 10])
	}
	add(500, time.Hour)
	if len(r.near) != 491 {
		t.Errorf("%d addresses, want those that are out of date gone", len(r.near))
	}
	for i := range 499 {
		add(501+i, time.Hour)
		if len(r.near) > 500 {
			t.Fatalf("%d addresses, want at most 500", len(r.near))
		}
	}
}

// TestHopLimit shows that the packets which ask whether an address is near pass two routers, and those of a check any
// number.
func TestHopLimit(t *testing.T) {
	for _, address := range []string{"127.0.0.1", "::1"} {
		l, err := net.Listen("tcp", net.JoinHostPort(address, "0"))
		if err != nil {
			t.Logf("no listener at %s: %v", address, err)
			continue
		}
		to := netip.MustParseAddrPort(l.Addr().String())
		var limits []int
		r := NewRunner()
		r.dial = func(ctx context.Context, d *net.Dialer, to netip.AddrPort) (net.Conn, error) {
			conn, err := dial(ctx, d, to)
			if err == nil {
				limits = append(limits, hopLimit(t, conn.(*net.TCPConn), to.Addr().Is6()))
			}
			return conn, err
		}
		usual, err := r.connectOne(t.Context(), netguard.Named, to, 0)
		if err != nil {
			t.Fatal(err)
		}
		_ = usual.Close()
		p := &probe{r: r, at: to}
		if !withinTwoRouters(t.Context(), p) {
			t.Errorf("%s is more than two routers away", address)
		}
		_ = l.Close()
		if len(limits) != 2 || limits[0] < 32 || limits[1] != 3 {
			t.Errorf("%s: the hop limits are %v, want this host's own and 3", address, limits)
		}
		if withinTwoRouters(t.Context(), p) {
			t.Errorf("a closed port of %s counts as an answer", address)
		}
	}
	var hops int
	r := NewRunner()
	r.packets = func(_ context.Context, _ string, limit int) (net.PacketConn, error) {
		hops = limit
		return nil, syscall.EMFILE
	}
	if withinTwoRouters(t.Context(), &probe{r: r, check: Check{Kind: KindPing}, at: netip.MustParseAddrPort(outside1 + ":0")}) || hops != 3 {
		t.Errorf("the hop limit of a ping is %d, want 3", hops)
	}
}

func hopLimit(t *testing.T, c *net.TCPConn, six bool) (hops int) {
	t.Helper()
	raw, err := c.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	level, option := syscall.IPPROTO_IP, syscall.IP_TTL
	if six {
		level, option = syscall.IPPROTO_IPV6, syscall.IPV6_UNICAST_HOPS
	}
	var asked error
	if err := raw.Control(func(fd uintptr) { hops, asked = syscall.GetsockoptInt(int(fd), level, option) }); err != nil || asked != nil { //nolint:gosec // G115: a file descriptor fits in an int
		t.Fatal(err, asked)
	}
	return hops
}
