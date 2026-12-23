package check

import (
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"sync"
	"testing"
	"time"
)

// Addresses that the servers of the tests play. None of them is ever sent a packet.
const (
	outside1 = "93.184.216.34"
	outside2 = "93.184.216.35"
	outside6 = "2606:4700::1"
	natted1  = "64:ff9b::5db8:d822" // carries outside1
	natted2  = "64:ff9b::5db8:d823"
	inside1  = "198.18.0.5"
	inside2  = "198.18.0.6"
	inside6  = "fd12:3456::1"
	tailnet1 = "100.64.0.9"

	// This host's own, and public ones of other machines in its networks.
	own1       = "93.184.217.5"
	own2       = "93.184.217.6"
	own6       = "2606:4700:1::5"
	ownInside  = "198.18.5.7"
	neighbour1 = "93.184.217.9"
	neighbour2 = "93.184.217.10"
	neighbour6 = "2606:4700:1::9"
)

// bench is a Runner whose names are the test's. At each address the server answers that listens on the same port of
// 127.0.0.1, once the guard has let the address itself through.
type bench struct {
	*Runner
	t       testing.TB
	names   map[string][]string
	mu      sync.Mutex
	dialled []string // the addresses, in order
}

func newBench(t testing.TB, names map[string][]string) *bench {
	b := &bench{Runner: NewRunner(), t: t, names: names}
	b.lookup = func(_ context.Context, host string, _ time.Duration) ([]netip.Addr, error) {
		var out []netip.Addr
		for _, a := range b.names[host] {
			out = append(out, netip.MustParseAddr(a))
		}
		if out == nil {
			return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
		}
		return out, nil
	}
	b.dial = func(ctx context.Context, d *net.Dialer, to netip.AddrPort) (net.Conn, error) {
		if err := d.ControlContext(ctx, "tcp", to.String(), nil); err != nil {
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: err}
		}
		b.mu.Lock()
		b.dialled = append(b.dialled, to.Addr().String())
		b.mu.Unlock()
		return (&net.Dialer{}).DialContext(ctx, "tcp", netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), to.Port()).String())
	}
	b.within = func(context.Context, *probe) bool { return false }
	b.source = func(netip.Addr) (netip.Addr, error) { return netip.MustParseAddr(ownInside), nil }
	b.networks = func() ([]netip.Prefix, error) {
		var out []netip.Prefix
		for _, s := range []string{"127.0.0.1/8", "::1/128", own1 + "/24", own2 + "/24", own6 + "/64", ownInside + "/24"} {
			out = append(out, netip.MustParsePrefix(s))
		}
		return out, nil
	}
	return b
}

// run takes checks at once; each gets an id, and a timeout of 5 s unless it has one.
func (b *bench) run(checks ...Check) []Result {
	b.t.Helper()
	for i := range checks {
		checks[i].ID = fmt.Sprint("c", i)
		checks[i].TimeoutSeconds = cmp.Or(checks[i].TimeoutSeconds, 5)
		if errs := checks[i].Errors(); errs != nil {
			b.t.Fatalf("%+v: %+v", checks[i], errs)
		}
	}
	out, err := b.Run(context.Background(), slog.New(slog.DiscardHandler), RunInput{Checks: checks, At: time.Now(), Now: true})
	if err != nil {
		b.t.Fatal(err)
	}
	if len(out.Results) != len(checks) {
		b.t.Fatalf("%d results for %d checks", len(out.Results), len(checks))
	}
	if _, err := json.Marshal(out); err != nil {
		b.t.Errorf("the answer cannot be sent: %v", err)
	}
	for i, c := range checks {
		if r := out.Results[i]; r.ID != c.ID || !r.Valid(c.Kind) || r.Faults == nil {
			b.t.Errorf("check %d has a result that the controller would not take: %+v with %+v", i, r, r.Certificate)
		}
	}
	return out.Results
}

func (b *bench) one(c Check) Result {
	b.t.Helper()
	return b.run(c)[0]
}

// want checks how a check ended.
func (b *bench) want(what string, r Result, reason string) {
	b.t.Helper()
	if r.Reason != reason {
		b.t.Errorf("%s: %q, want %q (%+v)", what, r.Reason, reason, r)
	}
}

// serve runs h over plain HTTP and returns the port.
func serve(t testing.TB, h http.Handler) string {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return portOf(t, s.URL)
}

// redirector leads to where the query says, and answers 200 without one.
func redirector(w http.ResponseWriter, r *http.Request) {
	if to := r.URL.Query().Get("u"); to != "" {
		http.Redirect(w, r, to, http.StatusFound) //nolint:gosec // G710: the test chooses where it leads
	}
}

// quiet is the log of a server whose clients misbehave on purpose.
func quiet() *log.Logger { return log.New(io.Discard, "", 0) }

func portOf(t testing.TB, address string) string {
	t.Helper()
	u, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	return u.Port()
}

// listen hands each connection to f, on its own goroutine, and closes it afterwards. It returns the port.
func listen(t testing.TB, f func(net.Conn)) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				f(c)
			}()
		}
	}()
	_, port, err := net.SplitHostPort(l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return port
}

// listenTLS makes the handshake with each client and closes the connection when the client does. It returns the port.
func listenTLS(t testing.TB, certificate tls.Certificate) string {
	t.Helper()
	return listen(t, func(c net.Conn) {
		s := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12})
		_, _ = io.Copy(io.Discard, s)
	})
}

// connections counts the connections at a port nothing may reach.
func connections(t testing.TB) (port string, count func() int) {
	t.Helper()
	var mu sync.Mutex
	n := 0
	port = listen(t, func(net.Conn) {
		mu.Lock()
		defer mu.Unlock()
		n++
	})
	return port, func() int {
		mu.Lock()
		defer mu.Unlock()
		return n
	}
}

func (b *bench) went() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.dialled)
}
