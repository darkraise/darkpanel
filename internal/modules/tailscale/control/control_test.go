package control

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/darkraise/darkpanel/internal/platform/tslocal"
)

const (
	name = "hs.example.test"
	key  = "mkey:8468e0a0334155d8d7c64e2bfec70e990a81df8fcd97deea61b85a895a729c1c"
)

func TestParseServer(t *testing.T) {
	for s, want := range map[string]string{
		"https://hs.example.com":                              "https://hs.example.com",
		"https://hs.example.com/":                             "https://hs.example.com",
		"HTTPS://HS.Example.com":                              "https://hs.example.com",
		"https://hs.example.com:443":                          "https://hs.example.com",
		"https://hs.example.com:8443/":                        "https://hs.example.com:8443",
		"https://a-1.xn--bcher-kva.xn--p1":                    "https://a-1.xn--bcher-kva.xn--p1",
		"https://" + strings.Repeat("a", 63) + ".example.com": "https://" + strings.Repeat("a", 63) + ".example.com",
		"https://controlplane.tailscale.com":                  tslocal.TailscaleControl,
		"https://Login.Tailscale.com/":                        tslocal.TailscaleControl,
	} {
		got, err := ParseServer(s)
		if err != nil || got != want {
			t.Errorf("ParseServer(%q) = %q, %v; want %q", s, got, err, want)
		}
		if stored := tslocal.ControlServer(&tslocal.Prefs{ControlURL: s}); stored != want {
			t.Errorf("a node that stores %q names %q, which does not compare with %q", s, stored, want)
		}
	}
	for _, s := range []string{
		"", "hs.example.com", "http://hs.example.com", "https://", "https:hs.example.com", "https://hs", "https://10.0.0.5",
		"https://[fd00::1]", "https://hs.example.com/headscale", "https://hs.example.com//", "https://hs.example.com?a=b",
		"https://hs.example.com?", "https://hs.example.com#a", "https://alice@hs.example.com", "https://hs.example.com:0",
		"https://hs.example.com:", "https://hs.example.com:65536", "https://hs.example.com:08443", "https://hs_1.example.com",
		"https://-hs.example.com", "https://hs.example.com.", "https://hs..example.com", " https://hs.example.com", "https://hs.example.com\n", "https://hs.example.%63om/%2e",
		"https://" + strings.Repeat("a", 64) + ".example.com", "https://" + strings.Repeat("a.", 126) + "ab",
	} {
		if got, err := ParseServer(s); err == nil {
			t.Errorf("ParseServer(%q) = %q, want it refused", s, got)
		}
	}
}

// names is a name server: the addresses of each name it knows, none for one that it cannot tell.
type names struct {
	known map[string][]string

	mu    sync.Mutex
	asked []string
}

// resolver asks n in the place of the name servers of this host.
func (n *names) resolver(t *testing.T) *net.Resolver {
	t.Helper()
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	go func() {
		query := make([]byte, 1500)
		for {
			size, from, err := conn.ReadFrom(query)
			if err != nil {
				return
			}
			_, _ = conn.WriteTo(n.answer(query[:size]), from)
		}
	}()
	return &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "udp", conn.LocalAddr().String())
	}}
}

func (n *names) answer(query []byte) []byte {
	rest := string(query[12:])
	question := rest[:strings.IndexByte(rest, 0)+5] // the name, two bytes of type and two of class
	var labels []string
	for left := question; left[0] != 0; left = left[1+left[0]:] {
		labels = append(labels, left[1:1+left[0]])
	}
	asked := strings.Join(labels, ".")
	n.mu.Lock()
	n.asked = append(n.asked, asked)
	n.mu.Unlock()
	out := append([]byte{query[0], query[1], 0x81, 0x80, 0, 1, 0, 0, 0, 0, 0, 0}, question...)
	addrs, known := n.known[asked]
	switch {
	case !known:
		out[3] |= 3 // no such name
	case len(addrs) == 0:
		out[3] |= 2 // the server failed
	}
	kind := question[len(question)-3]
	for _, s := range addrs {
		a := netip.MustParseAddr(s)
		if a.Is4() != (kind == 1) {
			continue
		}
		out[7]++
		out = append(out, 0xc0, 12, 0, kind, 0, 1, 0, 0, 0, 60)
		out = append(binary.BigEndian.AppendUint16(out, uint16(a.BitLen()/8)), a.AsSlice()...) //nolint:gosec // G115: 4 or 16
	}
	return out
}

// authority signs the certificates of the test's servers.
type authority struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func newAuthority(t *testing.T) authority {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	a := authority{key: k, cert: &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test root"},
		NotBefore: time.Now().AddDate(-2, 0, 0), NotAfter: time.Now().AddDate(2, 0, 0),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}}
	a.cert = a.sign(t, a.cert, k)
	return a
}

func (a authority) sign(t *testing.T, tmpl *x509.Certificate, k *ecdsa.PrivateKey) *x509.Certificate {
	t.Helper()
	der, err := x509.CreateCertificate(rand.Reader, tmpl, a.cert, &k.PublicKey, a.key)
	if err != nil {
		t.Fatal(err)
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// leaf is a server's certificate for host.
func (a authority) leaf(t *testing.T, host string, from, until time.Time) tls.Certificate {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	c := a.sign(t, &x509.Certificate{SerialNumber: big.NewInt(2), DNSNames: []string{host}, NotBefore: from, NotAfter: until,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}, k)
	return tls.Certificate{Certificate: [][]byte{c.Raw}, PrivateKey: k}
}

func (a authority) pool() *x509.CertPool {
	p := x509.NewCertPool()
	p.AddCert(a.cert)
	return p
}

// serve starts an HTTPS server with these certificates and returns its port. It would answer nobody who takes its offer
// of HTTP/2.
func serve(t *testing.T, h http.Handler, certs ...tls.Certificate) string {
	t.Helper()
	return serveWith(t, h, &tls.Config{Certificates: certs, NextProtos: []string{"h2", "http/1.1"}, MinVersion: tls.VersionTLS12})
}

func serveWith(t *testing.T, h http.Handler, c *tls.Config) string {
	t.Helper()
	s := httptest.NewUnstartedServer(h)
	s.Listener = tls.NewListener(s.Listener, c)
	s.Config.ErrorLog = log.New(io.Discard, "", 0)
	s.Start()
	t.Cleanup(s.Close)
	return portOf(t, s.Listener.Addr())
}

// accept starts a server that does with each connection what play does, and returns its port.
func accept(t *testing.T, play func(net.Conn)) string {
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
			go play(c)
		}
	}()
	return portOf(t, l.Addr())
}

func portOf(t *testing.T, a net.Addr) string {
	t.Helper()
	_, port, err := net.SplitHostPort(a.String())
	if err != nil {
		t.Fatal(err)
	}
	return port
}

// headscale answers as Headscale 0.29.9 does.
func headscale() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /key", func(w http.ResponseWriter, r *http.Request) {
		var version int
		if _, err := fmt.Sscan(r.URL.Query().Get("v"), &version); err != nil || version < 113 {
			reply(w, http.StatusBadRequest, "unsupported client version\n")
			return
		}
		reply(w, http.StatusOK, `{"legacyPublicKey":"mkey:`+strings.Repeat("0", 64)+`","publicKey":"`+key+`"}`+"\n")
	})
	mux.HandleFunc("GET /version", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, http.StatusOK, `{"version":"v0.29.9","commit":"22e4ee9a","buildTime":"2026-12-22T08:27:27Z","go":{"version":"go1.27.5"},"dirty":false}`)
	})
	mux.HandleFunc("POST /ts2021", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") != "tailscale-control-protocol" || !strings.EqualFold(r.Header.Get("Connection"), "upgrade") {
			reply(w, http.StatusInternalServerError, "Internal error\n")
			return
		}
		reply(w, http.StatusBadRequest, "missing Tailscale handshake header\ninternal server error")
	})
	return mux
}

func reply(w http.ResponseWriter, status int, body string) {
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

// before lets h change a request, or answer it itself by reporting true, before Headscale sees it.
func before(h func(w http.ResponseWriter, r *http.Request) bool) http.Handler {
	server := headscale()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !h(w, r) {
			server.ServeHTTP(w, r)
		}
	})
}

func answers(path string, status int, body string) http.Handler {
	return before(func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != path {
			return false
		}
		reply(w, status, body)
		return true
	})
}

func TestProbeStates(t *testing.T) {
	a, now := newAuthority(t), time.Now()
	good := a.leaf(t, name, now.Add(-time.Hour), now.Add(time.Hour))
	fine := Result{State: OK, Version: "0.29.9", ServerKey: key}
	with := func(r Result, change func(*Result)) Result {
		change(&r)
		return r
	}
	open := func(h http.Handler) func(*testing.T) string {
		return func(t *testing.T) string { return serve(t, h, good) }
	}
	shows := func(c ...tls.Certificate) func(*testing.T) string {
		return func(t *testing.T) string { return serve(t, headscale(), c...) }
	}
	plays := func(play func(net.Conn)) func(*testing.T) string {
		return func(t *testing.T) string { return accept(t, play) }
	}
	closed := func(t *testing.T) string {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = l.Close() }()
		return portOf(t, l.Addr())
	}
	cloudflare := func(w http.ResponseWriter, r *http.Request) bool {
		w.Header().Set("Server", "cloudflare")
		r.Header.Del("Upgrade")
		return false
	}
	stranger, day := newAuthority(t).leaf(t, name, now.Add(-time.Hour), now.Add(time.Hour)), 24*time.Hour
	for _, tt := range []struct {
		name string
		host string // of the origin, name when empty
		port func(*testing.T) string
		want Result
	}{
		{"a server", "", open(headscale()), fine},
		{"a server that does not tell its version", "", open(answers("/version", 404, "")), with(fine, func(r *Result) { r.Version = "" })},
		{"a version that is none", "", open(answers("/version", 200, `{"version":"<b>1</b>"}`)), with(fine, func(r *Result) { r.Version = "" })},

		{"a name without an address", "gone.example.test", open(headscale()), Result{State: DNS, Detail: "the name does not resolve"}},
		{"a name server in trouble", "trouble.example.test", open(headscale()), Result{State: DNS, Detail: "the name could not be looked up"}},

		{"nothing at the port", "", closed, Result{State: Unreachable, Detail: "the connection was refused"}},
		{"silence", "", plays(func(c net.Conn) { _, _ = io.Copy(io.Discard, c) }), Result{State: Unreachable, Detail: "no answer in time"}},
		{"a server that hangs", "", open(before(func(_ http.ResponseWriter, r *http.Request) bool { <-r.Context().Done(); return true })),
			Result{State: Unreachable, Detail: "no answer in time"}},
		{"a connection that closes", "", plays(func(c net.Conn) { _ = c.Close() }),
			Result{State: Unreachable, Detail: "the connection was closed without an answer"}},
		{"the address of a cloud's metadata", "metadata.example.test", closed,
			Result{State: Unreachable, Detail: "the name leads to an address that Darkpanel never connects to"}},

		{"an expired certificate", "", shows(a.leaf(t, name, time.Date(2026, 9, 4, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 3, 23, 30, 0, 0, time.UTC))),
			Result{State: Certificate, Detail: "the certificate expired on 3 Dec 2026"}},
		{"a certificate of tomorrow", "", shows(a.leaf(t, name, now.Add(30*day), now.Add(60*day))),
			Result{State: Certificate, Detail: "the certificate is not valid before " + now.Add(30*day).UTC().Format("2 Jan 2006")}},
		{"a certificate for another name", "", shows(a.leaf(t, "www.example.test", now.Add(-time.Hour), now.Add(time.Hour))),
			Result{State: Certificate, Detail: "the certificate is for another name"}},
		{"a certificate that nobody known signed", "", shows(stranger), Result{State: Certificate, Detail: "the certificate is not trusted"}},
		{"a proxy without a certificate for the name", "", shows(), Result{State: Certificate, Detail: "the server there shows no certificate for this name"}},
		{"a proxy that has not got its certificate", "", func(t *testing.T) string {
			return serveWith(t, headscale(), &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
				return nil, errors.New("no certificate available")
			}})
		}, Result{State: Certificate, Detail: "the server there shows no certificate for this name"}},
		{"a proxy that says only that the handshake failed", "", plays(func(c net.Conn) {
			_, _ = c.Read(make([]byte, 4<<10))
			_, _ = c.Write([]byte{21, 3, 3, 0, 2, 2, 40}) // a TLS record with a fatal alert
			_, _ = io.Copy(io.Discard, c)
		}), Result{State: Certificate, Detail: "the server there shows no certificate for this name"}},

		{"a proxy that drops the upgrade", "", open(before(func(_ http.ResponseWriter, r *http.Request) bool { r.Header.Del("Upgrade"); return false })),
			with(fine, func(r *Result) {
				r.State, r.Detail = Upgrade, "the proxy there drops the upgrade that a device signs in with"
			})},
		{"a proxy that refuses the upgrade itself", "", open(answers("/ts2021", 403, "")),
			with(fine, func(r *Result) {
				r.State, r.Detail = Upgrade, "the proxy there drops the upgrade that a device signs in with"
			})},
		{"a program that takes the upgrade and waits", "", open(before(func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/ts2021" {
				return false
			}
			w.Header().Set("Connection", "upgrade")
			w.Header().Set("Upgrade", r.Header.Get("Upgrade"))
			w.WriteHeader(http.StatusSwitchingProtocols)
			_ = http.NewResponseController(w).Flush()
			<-r.Context().Done()
			return true
		})), with(fine, func(r *Result) {
			r.State, r.Detail = Upgrade, "the proxy there drops the upgrade that a device signs in with"
		})},
		{"Cloudflare", "", open(before(cloudflare)), with(fine, func(r *Result) {
			r.State, r.Detail, r.Cloudflare = Upgrade, "the proxy there drops the upgrade that a device signs in with", true
		})},

		{"a proxy without its server", "", open(answers("/key", 502, "<h1>Bad Gateway</h1>")),
			Result{State: Proxy, Detail: "the proxy there answers 502 and does not reach the server"}},
		{"a proxy that loses its server", "", open(answers("/ts2021", 504, "")),
			with(fine, func(r *Result) {
				r.State, r.Detail = Proxy, "the proxy there answers 504 and does not reach the server"
			})},

		{"another website", "", open(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { reply(w, 200, "<h1>Shop</h1>") })),
			Result{State: Other, Detail: "another program answers there"}},
		{"a redirect to a server", "", open(before(func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.RawQuery != "v="+protocol {
				return false
			}
			http.Redirect(w, r, "/key?v=113", http.StatusFound)
			return true
		})), Result{State: Other, Detail: "another program answers there"}},
		{"a server with 64 KiB of headers", "", open(before(func(w http.ResponseWriter, _ *http.Request) bool {
			w.Header().Set("X-Long", strings.Repeat("a", 64<<10))
			return false
		})), Result{State: Other, Detail: "another program answers there"}},
		{"a key that is none", "", open(answers("/key", 200, `{"publicKey":"mkey:12"}`)), Result{State: Other, Detail: "another program answers there"}},
		{"a port without TLS", "", plays(func(c net.Conn) { _, _ = io.WriteString(c, "220 mail.example.test ESMTP\r\n") }),
			Result{State: Other, Detail: "another program answers there"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			n := &names{known: map[string][]string{name: {"127.0.0.1"}, "trouble.example.test": nil, "metadata.example.test": {"169.254.169.254"}}}
			p := prober{resolver: n.resolver(t), roots: a.pool()}
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			defer time.AfterFunc(20*time.Second, func() { panic("the probe goes on although its context has ended") }).Stop()
			host := name
			if tt.host != "" {
				host = tt.host
			}
			if got := p.probe(ctx, "https://"+host+":"+tt.port(t)); got != tt.want {
				t.Errorf("probe = %+v\nwant    %+v", got, tt.want)
			}
			for _, asked := range n.asked {
				if asked != host {
					t.Errorf("the name server was asked for %s, which is not %s", asked, host)
				}
			}
		})
	}
}

// TestProbeAsks shows what a server learns of a probe, and that an endless answer does not hold it up.
func TestProbeAsks(t *testing.T) {
	a := newAuthority(t)
	var asked []string
	port := serve(t, before(func(w http.ResponseWriter, r *http.Request) bool {
		asked = append(asked, fmt.Sprintf("%s %s %s from %s", r.Proto, r.Method, r.URL, r.RemoteAddr))
		if r.Host != name+":"+portOfHost(r.Host) || len(r.Cookies()) > 0 || r.Header.Get("Authorization") != "" || r.ContentLength != 0 {
			t.Errorf("a request to %s with %v and %d bytes", r.Host, r.Header, r.ContentLength)
		}
		if r.URL.Path != "/version" {
			return false
		}
		for err := error(nil); err == nil; {
			_, err = w.Write(make([]byte, 1<<16))
		}
		return true
	}), a.leaf(t, name, time.Now().Add(-time.Hour), time.Now().Add(time.Hour)))
	n := &names{known: map[string][]string{name: {"127.0.0.1"}}}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	got := prober{resolver: n.resolver(t), roots: a.pool()}.probe(ctx, "https://"+name+":"+port)
	if got.State != OK || got.Version != "" {
		t.Errorf("probe = %+v, want OK and no version", got)
	}
	var from []string
	for i, want := range []string{"HTTP/1.1 GET /key?v=152", "HTTP/1.1 GET /version", "HTTP/1.1 POST /ts2021"} {
		if len(asked) != 3 || !strings.HasPrefix(asked[i], want+" from ") {
			t.Fatalf("asked %q, want %q at %d", asked, want, i)
		}
		from = append(from, asked[i][len(want):])
	}
	if slices.Sort(from); len(slices.Compact(from)) != 3 {
		t.Errorf("asked %q, want a connection for each request", asked)
	}
}

// TestProbeLetsGo shows that a probe which runs out of time does not leave behind what it was waiting for.
func TestProbeLetsGo(t *testing.T) {
	for _, tt := range []struct {
		name string
		dial func(ctx context.Context, t *testing.T, ended chan<- struct{}) (net.Conn, error)
	}{
		{"a connection", func(ctx context.Context, t *testing.T, ended chan<- struct{}) (net.Conn, error) {
			select {
			case <-ctx.Done():
				close(ended)
			case <-t.Context().Done():
			}
			return nil, context.Canceled
		}},
		{"a handshake", func(_ context.Context, t *testing.T, ended chan<- struct{}) (net.Conn, error) {
			here, there := net.Pipe()
			t.Cleanup(func() { _ = there.Close() })
			go func() {
				_, _ = io.Copy(io.Discard, there)
				close(ended)
			}()
			return here, nil
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ended := make(chan struct{})
				p := prober{dial: func(ctx context.Context, _, _ string) (net.Conn, error) { return tt.dial(ctx, t, ended) }}
				ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
				defer cancel()
				if got, want := p.probe(ctx, "https://"+name), (Result{State: Unreachable, Detail: "no answer in time"}); got != want {
					t.Errorf("probe = %+v, want %+v", got, want)
				}
				synctest.Wait()
				select {
				case <-ended:
				default:
					t.Errorf("the probe has ended, and %s is still open", tt.name)
				}
			})
		})
	}
}

func portOfHost(host string) string { return host[strings.LastIndexByte(host, ':')+1:] }

func TestLook(t *testing.T) {
	for _, tt := range []struct {
		name, host string
		answer     http.HandlerFunc // nil when nothing listens at port 80
		addrs      []string
		cloudflare bool
	}{
		{"nothing there yet", name, nil, []string{"192.0.2.9", "198.51.100.4", "2001:db8::4"}, false},
		{"a server", name, func(w http.ResponseWriter, _ *http.Request) { w.Header().Set("Server", "nginx") }, []string{"192.0.2.9", "198.51.100.4", "2001:db8::4"}, false},
		{"Cloudflare", name, func(w http.ResponseWriter, _ *http.Request) { w.Header().Set("Server", "cloudflare") }, []string{"192.0.2.9", "198.51.100.4", "2001:db8::4"}, true},
		{"a tunnel of Cloudflare", name, func(w http.ResponseWriter, _ *http.Request) { w.Header().Set("CF-Ray", "8f2-FRA"); w.WriteHeader(530) },
			[]string{"192.0.2.9", "198.51.100.4", "2001:db8::4"}, true},
		{"a redirect", name, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/" {
				http.Redirect(w, r, "/next", http.StatusMovedPermanently)
				return
			}
			w.Header().Set("Server", "cloudflare")
		}, []string{"192.0.2.9", "198.51.100.4", "2001:db8::4"}, false},
		{"no such name", "gone.example.test", nil, nil, false},
	} {
		n := &names{known: map[string][]string{name: {"198.51.100.4", "2001:db8::4", "192.0.2.9"}}}
		p := prober{resolver: n.resolver(t), dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			if address != name+":80" {
				t.Errorf("%s: connected to %s, want port 80 of the name", tt.name, address)
			}
			if tt.answer == nil {
				return nil, &net.OpError{Op: "dial", Err: io.ErrClosedPipe}
			}
			s := httptest.NewServer(tt.answer)
			t.Cleanup(s.Close)
			return new(net.Dialer).DialContext(ctx, network, s.Listener.Addr().String())
		}}
		addrs, cloudflare, err := p.look(t.Context(), tt.host)
		var got []string
		for _, a := range addrs {
			got = append(got, a.String())
		}
		if !slices.Equal(got, tt.addrs) || cloudflare != tt.cloudflare || (err != nil) != (tt.addrs == nil) {
			t.Errorf("%s: look = %v, %v, %v; want %v, %v", tt.name, got, cloudflare, err, tt.addrs, tt.cloudflare)
		}
	}
}

// TestLookGivesUp shows that a name server and a web server that say nothing take 5 s each and no more.
func TestLookGivesUp(t *testing.T) {
	resolver := (&names{known: map[string][]string{name: {"198.51.100.4"}}}).resolver(t)
	silence := func(context.Context, string, string) (net.Conn, error) {
		here, _ := net.Pipe()
		return here, nil
	}
	// The first lookup of a process makes a channel that all others use, so it must not come from a bubble.
	if _, err := resolver.LookupNetIP(t.Context(), "ip", absolute(name)); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name  string
		p     prober
		addrs int
		least time.Duration // less than 5 s where the resolver's own configuration may end the wait before
	}{
		{"the name server", prober{resolver: &net.Resolver{PreferGo: true, Dial: silence}}, 0, 0},
		{"the web server", prober{resolver: resolver, dial: silence}, 1, 5 * time.Second},
	} {
		synctest.Test(t, func(t *testing.T) {
			began := time.Now()
			addrs, cloudflare, err := tt.p.look(t.Context(), name)
			if took := time.Since(began); took < tt.least || took > 5*time.Second {
				t.Errorf("%s: look took %v, want 5 s", tt.name, took)
			}
			if len(addrs) != tt.addrs || cloudflare || (err != nil) != (tt.addrs == 0) {
				t.Errorf("%s: look = %v, %v, %v; want %d addresses", tt.name, addrs, cloudflare, err, tt.addrs)
			}
			time.Sleep(time.Minute) // the resolver ends its last try by itself
		})
	}
}
