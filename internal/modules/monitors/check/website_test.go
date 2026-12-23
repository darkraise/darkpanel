package check

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/netguard"
)

func TestHTTPCheck(t *testing.T) {
	filler := strings.Repeat("x", 1<<20-5)
	var mux http.ServeMux
	mux.HandleFunc("/headers/{kilobytes}", func(w http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(r.PathValue("kilobytes"))
		w.Header().Set("X-Filler", filler[:n<<10])
	})
	mux.HandleFunc("/hints/{kilobytes}", func(w http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(r.PathValue("kilobytes"))
		w.Header().Set("Link", filler[:n<<10])
		w.WriteHeader(http.StatusEarlyHints)
		w.WriteHeader(http.StatusEarlyHints)
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/status/{code}", func(w http.ResponseWriter, r *http.Request) {
		code, _ := strconv.Atoi(r.PathValue("code"))
		w.WriteHeader(code)
	})
	mux.HandleFunc("/hops/{n}", func(w http.ResponseWriter, r *http.Request) {
		if n, _ := strconv.Atoi(r.PathValue("n")); n > 0 {
			http.Redirect(w, r, fmt.Sprint("/hops/", n-1), []int{301, 302, 303, 307, 308}[n%5])
		}
	})
	mux.HandleFunc("/to", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", r.URL.Query().Get("u"))
		w.WriteHeader(http.StatusFound)
	})
	mux.HandleFunc("/nowhere", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusFound) })
	mux.HandleFunc("/query", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "a%20b" {
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	mux.HandleFunc("/early", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusEarlyHints)
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/cut", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "the word is hel")
		_ = http.NewResponseController(w).Flush()
		time.Sleep(50 * time.Millisecond)
		_, _ = io.WriteString(w, "lo, world")
	})
	mux.HandleFunc("/last", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, filler+"hello") })
	mux.HandleFunc("/beyond", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, filler+"-hello") })
	port := serve(t, &mux)
	b := newBench(t, map[string][]string{"shop.test": {inside1}, "login.test": {inside2}})
	at := func(host, path string) string { return "http://" + host + ":" + port + path }
	for _, tt := range []struct {
		path   string
		check  Check
		reason string
		status int
		final  string
	}{
		{path: "/status/200", status: 200},
		{path: "/status/204", status: 204},
		{path: "/status/404", reason: WrongStatus, status: 404},
		{path: "/status/500", reason: WrongStatus, status: 500},
		{path: "/status/401", check: Check{ExpectStatus: "200-299,401"}, status: 401},
		{path: "/status/200", check: Check{ExpectStatus: "401"}, reason: WrongStatus, status: 200},
		{path: "/early", status: 200},
		{path: "/headers/60", status: 200},
		{path: "/headers/70", reason: BadAnswer},
		{path: "/hints/20", status: 200},
		{path: "/hints/30", reason: BadAnswer}, // three times 30 KiB
		{path: "/hops/1", status: 200},
		{path: "/hops/5", status: 200},
		{path: "/hops/6", reason: TooManyRedirects, status: 302},
		{path: "/hops/1", check: Check{NoRedirects: true}, reason: WrongStatus, status: 302},
		{path: "/hops/1", check: Check{NoRedirects: true, ExpectStatus: "300-399"}, status: 302},
		{path: "/nowhere", reason: WrongStatus, status: 302},
		{path: "/to?u=" + at("login.test", "/status/200"), status: 200, final: "login.test"},
		{path: "/to?u=" + at("login.test", "/to%3Fu="+at("shop.test", "/status/200")), status: 200},
		{path: "/to?u=" + at("gone.test", "/"), reason: NameUnknown, final: "gone.test"},
		{path: "/to?u=/query%3Fa%2520b", status: 200},
		{path: "/to?u=/query%3Fa%20b", status: 200},
		{path: "/to?u=ftp://login.test/", reason: BadAnswer, status: 302},
		{path: "/to?u=http:///nohost", reason: BadAnswer, status: 302},
		{path: "/cut", check: Check{ExpectText: "hello"}, status: 200},
		{path: "/cut", check: Check{ExpectText: "Hello"}, reason: TextMissing, status: 200},
		{path: "/status/500", check: Check{ExpectText: "hello"}, reason: WrongStatus, status: 500},
		{path: "/last", check: Check{ExpectText: "hello"}, status: 200},
		{path: "/beyond", check: Check{ExpectText: "hello"}, reason: TextMissing, status: 200},
	} {
		tt.check.Kind, tt.check.Target = KindHTTP, at("shop.test", tt.path)
		r := b.one(tt.check)
		b.want(tt.path, r, tt.reason)
		if r.Status != tt.status || r.FinalHost != tt.final || r.Ms < 1 || r.Certificate != nil || len(r.Faults) != 0 {
			t.Errorf("%s: %+v, want status %d and final host %q", tt.path, r, tt.status, tt.final)
		}
	}
	r := b.one(Check{Kind: KindHTTP, Target: at("shop.test", "/status/200")})
	if r.Address != inside1 || r.Network != "private" {
		t.Errorf("the address is %s, %s; want %s, private", r.Address, r.Network, inside1)
	}
	r = b.one(Check{Kind: KindTCP, Target: "shop.test:" + port})
	b.want("a port", r, "")
	if r.Ms < 1 || r.Address != inside1 {
		t.Errorf("a port: %+v", r)
	}
	r = b.one(Check{Kind: KindHTTP, Target: "http://gone.test/"})
	b.want("an unknown name", r, NameUnknown)
	if r.Address != "" || r.Network != "" {
		t.Errorf("an unknown name has the address %q, %q", r.Address, r.Network)
	}
}

func TestRefusedAddresses(t *testing.T) {
	refused := []string{
		"0.0.0.0", "0.1.2.3", "169.254.0.1", "169.254.169.254", "169.254.170.2", "100.100.100.200", "168.63.129.16",
		"224.0.0.1", "239.1.1.1", "240.0.0.1", "255.255.255.255", "::ffff:169.254.169.254", "::ffff:100.100.100.200",
		"::", "::2", "::a9fe:a9fe", "::ffff:0:a9fe:a9fe", "64:ff9b:1::1", "64:ff9b::a9fe:a9fe", "2001::1", "2002:a9fe:a9fe::1",
		"fe80::1", "fe80::a9fe:a9fe", "fec0::1", "ff02::1",
		"fd00:ec2::254", "fd00:ec2::23", "fd20:ce::254", "fd00:c1::a9fe:a9fe", "fd00:42::42", "fd00:a9fe:a9fe::1",
		"fe80::1%eth0", "2606:4700::1%eth0", "fe80::1% <b>",
	}
	behind, count := connections(t)
	front := serve(t, http.HandlerFunc(redirector))
	names := map[string][]string{"front.test": {inside1}, "outside.test": {outside1}}
	for i, a := range refused {
		names[fmt.Sprintf("refused%d.test", i)] = []string{a}
	}
	b := newBench(t, names)
	for i, a := range refused {
		literal := net.JoinHostPort(a, behind)
		for kind, target := range map[string]string{KindHTTP: "http://" + literal + "/", KindTCP: literal, KindTLS: literal, KindPing: a} {
			if _, err := ParseTarget(kind, target); err == nil {
				t.Errorf("%s %s is accepted as a target", kind, target)
			}
		}
		name := fmt.Sprintf("refused%d.test", i)
		redirected := url.QueryEscape((&url.URL{Scheme: "http", Host: literal}).String())
		for what, c := range map[string]Check{
			"a website":              {Kind: KindHTTP, Target: "http://" + name + ":" + behind},
			"a port":                 {Kind: KindTCP, Target: name + ":" + behind},
			"a machine":              {Kind: KindPing, Target: name},
			"a redirect to the name": {Kind: KindHTTP, Target: "http://front.test:" + front + "/?u=http://" + name + ":" + behind},
			"a redirect":             {Kind: KindHTTP, Target: "http://front.test:" + front + "/?u=" + redirected},
			"a stranger's redirect":  {Kind: KindHTTP, Target: "http://outside.test:" + front + "/?u=" + redirected},
		} {
			r := b.one(c)
			b.want(what+" to "+a, r, AddressRefused)
			// A zone names an interface of this host, and in a redirect it is what the server likes.
			if want := netip.MustParseAddr(a).Unmap().WithZone("").String(); r.Address != want {
				t.Errorf("%s to %s: the address is %q", what, a, r.Address)
			}
			if strings.Contains(r.FinalHost, "%") {
				t.Errorf("%s to %s: the final host is %q", what, a, r.FinalHost)
			}
		}
		// The dialer refuses it too, if nothing did before.
		if _, err := b.connectOne(t.Context(), netguard.Named, netip.MustParseAddrPort(literal), 0); !errors.Is(err, netguard.ErrRefused) {
			t.Errorf("a connection to %s: %v, want it refused", a, err)
		}
	}
	mixed := newBench(t, map[string][]string{"mixed.test": {"169.254.169.254", inside1}})
	r := mixed.one(Check{Kind: KindTCP, Target: "mixed.test:" + front})
	mixed.want("a name with a refused and an allowed address", r, "")
	if r.Address != inside1 {
		t.Errorf("a name with a refused and an allowed address went to %s", r.Address)
	}
	// The real dialer, with an address a server listens on.
	loopback := netip.MustParseAddrPort("127.0.0.1:" + behind)
	if _, err := NewRunner().connectOne(t.Context(), netguard.NamedPublic, loopback, 0); !errors.Is(err, netguard.ErrRefused) {
		t.Errorf("a real connection from a public address to loopback: %v, want it refused", err)
	}
	if n := count(); n != 0 {
		t.Errorf("the server behind the refused addresses saw %d connections", n)
	}
}

func TestRedirectPolicy(t *testing.T) {
	var mu sync.Mutex
	arrived := 0
	port := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirector(w, r)
		if r.URL.RawQuery == "" {
			mu.Lock()
			defer mu.Unlock()
			arrived++
		}
	}))
	b := newBench(t, map[string][]string{
		"outside1.test": {outside1}, "outside2.test": {outside2}, "outside6.test": {outside6}, "natted1.test": {natted1},
		"natted2.test": {natted2}, "inside1.test": {inside1}, "inside2.test": {inside2}, "tailnet.test": {tailnet1},
		"both.test": {inside1, outside2}, "own1.test": {own1}, "own2.test": {own2}, "own6.test": {own6},
		"neighbour1.test": {neighbour1}, "neighbour2.test": {neighbour2}, "neighbour6.test": {neighbour6},
		"own-and-other.test": {own6, own1, neighbour1, outside2}, "own-pair.test": {own6, own1},
		"own1-natted.test": {"64:ff9b::5db8:d905"}, "neighbour1-natted.test": {"64:ff9b::5db8:d909"},
	})
	for _, tt := range []struct {
		from, over, to string
		reason, last   string
	}{
		{"outside1.test", "", "outside2.test", "", outside2},
		{"outside1.test", "", "outside6.test", "", outside6},
		{"outside1.test", "", "natted2.test", "", natted2},
		{"natted1.test", "", "natted2.test", "", natted2},
		{"natted1.test", "", "outside2.test", "", outside2},
		{"inside1.test", "", "inside2.test", "", inside2},
		{"inside1.test", "", "outside1.test", "", outside1},
		{"tailnet.test", "", "inside1.test", "", inside1},
		{"outside1.test", "", "both.test", "", outside2},
		{"outside1.test", "", "inside1.test", RedirectRefused, inside1},
		{"outside1.test", "", inside1, RedirectRefused, inside1},
		{"outside1.test", "", "tailnet.test", RedirectRefused, tailnet1},
		{"outside1.test", "", "127.0.0.1", RedirectRefused, "127.0.0.1"},
		{"natted1.test", "", "inside1.test", RedirectRefused, inside1},
		{"inside1.test", "outside1.test", "inside2.test", RedirectRefused, inside2},
		{"outside1.test", "outside2.test", "inside1.test", RedirectRefused, inside1},

		// A stranger does not get at this host over its public address either, nor at its neighbours.
		{"outside1.test", "", "own1.test", RedirectRefused, own1},
		{"outside1.test", "", own1, RedirectRefused, own1},
		{"outside1.test", "", "own6.test", RedirectRefused, own6},
		{"outside1.test", "", "neighbour1.test", RedirectRefused, neighbour1},
		{"outside1.test", "", "neighbour6.test", RedirectRefused, neighbour6},
		{"outside1.test", "", "own1-natted.test", RedirectRefused, "64:ff9b::5db8:d905"},
		{"outside1.test", "", "neighbour1-natted.test", RedirectRefused, "64:ff9b::5db8:d909"},
		{"outside1.test", "outside2.test", "own1.test", RedirectRefused, own1},
		{"own1.test", "outside1.test", "own1.test", RedirectRefused, own1},
		{"outside1.test", "", "own-and-other.test", "", outside2},
		{"neighbour1.test", "", "own1.test", RedirectRefused, own1},
		{"neighbour1.test", "", "inside1.test", RedirectRefused, inside1},
		{"own1.test", "", "own2.test", RedirectRefused, own2},
		{"own1.test", "", "inside1.test", RedirectRefused, inside1},
		// A site of this host or of a neighbour leads to itself, from http to https for one.
		{"own1.test", "", "own1.test", "", own1},
		{"own1.test", "", "own-pair.test", "", own1},
		{"neighbour1.test", "", "neighbour1.test", "", neighbour1},
		{"neighbour1.test", "", "neighbour2.test", "", neighbour2},
		{"own1.test", "", "neighbour1.test", "", neighbour1},
		{"own1.test", "", "outside1.test", "", outside1},
		{"inside1.test", "", "own1.test", "", own1},
	} {
		mu.Lock()
		arrived = 0
		mu.Unlock()
		at := func(host string) string { return "http://" + host + ":" + port + "/" }
		target := at(tt.from) + "?u=" + at(tt.to)
		if tt.over != "" {
			target = at(tt.from) + "?u=" + at(tt.over) + "%3Fu=" + at(tt.to)
		}
		what := strings.Join([]string{tt.from, tt.over, tt.to}, " > ")
		r := b.one(Check{Kind: KindHTTP, Target: target})
		b.want(what, r, tt.reason)
		if r.Address != tt.last {
			t.Errorf("%s: the last address is %s, want %s", what, r.Address, tt.last)
		}
		mu.Lock()
		if (arrived == 1) != (tt.reason == "") {
			t.Errorf("%s: %d requests reached the last server", what, arrived)
		}
		mu.Unlock()
	}
}

// TestUnknownNetworks: when this host cannot tell which addresses are its own, a stranger's redirect is not followed,
// which says nothing about the site.
func TestUnknownNetworks(t *testing.T) {
	port := serve(t, http.HandlerFunc(redirector))
	b := newBench(t, map[string][]string{"outside1.test": {outside1}, "outside2.test": {outside2}})
	b.networks = func() ([]netip.Prefix, error) { return nil, os.NewSyscallError("netlinkrib", syscall.EMFILE) }
	at := func(host string) string { return "http://" + host + ":" + port + "/" }
	b.want("no redirect", b.one(Check{Kind: KindHTTP, Target: at("outside1.test")}), "")
	b.want("a redirect", b.one(Check{Kind: KindHTTP, Target: at("outside1.test") + "?u=" + at("outside2.test")}), PlaceRefused)
	if got := b.went(); !slices.Equal(got, []string{outside1, outside1}) {
		t.Errorf("connected to %q, want the first site only", got)
	}
}

func TestFreshConnection(t *testing.T) {
	p := newPKI(t)
	var mu sync.Mutex
	opened, protocols := 0, []string{}
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		protocols = append(protocols, r.Proto)
	}))
	s.EnableHTTP2 = true
	s.TLS = &tls.Config{Certificates: []tls.Certificate{p.leaf(t, nil, "shop.test").forTLS(p.sub)}}
	s.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			mu.Lock()
			defer mu.Unlock()
			opened++
		}
	}
	s.StartTLS()
	defer s.Close()
	for _, name := range []string{"HTTPS_PROXY", "HTTP_PROXY", "https_proxy", "http_proxy"} {
		t.Setenv(name, "http://"+inside2+":3128")
	}
	b := newBench(t, map[string][]string{"shop.test": {outside1}})
	b.store.file = p.file
	c := Check{Kind: KindHTTP, Target: "https://shop.test:" + portOf(t, s.URL) + "/"}
	b.want("the first", b.one(c), "")
	b.want("the second", b.one(c), "")
	mu.Lock()
	defer mu.Unlock()
	if opened != 2 || !slices.Equal(protocols, []string{"HTTP/1.1", "HTTP/1.1"}) {
		t.Errorf("two checks opened %d connections and spoke %q", opened, protocols)
	}
	if got := b.went(); !slices.Equal(got, []string{outside1, outside1}) {
		t.Errorf("connected to %q, want the name's address only", got)
	}
}

func TestRedirectTellsNothing(t *testing.T) {
	var seen *http.Request
	port := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.Host, "shop.test") {
			w.Header().Set("Set-Cookie", "session=c00kie")
			w.Header().Set("Location", "http://login.test:"+strings.Split(r.Host, ":")[1]+"/in")
			w.WriteHeader(http.StatusFound)
			return
		}
		seen = r.Clone(context.Background())
	}))
	b := newBench(t, map[string][]string{"shop.test": {outside1}, "login.test": {outside2}})
	b.want("the check", b.one(Check{Kind: KindHTTP, Target: "http://shop.test:" + port + "/health/t0ken?key=s3cret"}), "")
	if seen == nil {
		t.Fatal("the second host saw no request")
	}
	want := http.Header{"User-Agent": {"Darkpanel-Monitor"}, "Accept": {"*/*"}, "Connection": {"close"}}
	if fmt.Sprint(seen.Header) != fmt.Sprint(want) || seen.RequestURI != "/in" || seen.Host != "login.test:"+port || seen.Method != http.MethodGet {
		t.Errorf("the second host saw %s %s of %s with %v, want the headers %v only", seen.Method, seen.RequestURI, seen.Host, seen.Header, want)
	}
}

func TestHostileServers(t *testing.T) {
	forever := func(c net.Conn, s string) {
		block := strings.Repeat(s, 1+16<<10/len(s))
		for {
			if _, err := io.WriteString(c, block); err != nil {
				return
			}
		}
	}
	drip := func(c net.Conn, s string) {
		for {
			time.Sleep(100 * time.Millisecond)
			if _, err := io.WriteString(c, s); err != nil {
				return
			}
		}
	}
	silent := func(c net.Conn) { _, _ = io.Copy(io.Discard, c) }
	read := func(c net.Conn) { _, _ = c.Read(make([]byte, 1000)) }
	servers := []struct {
		name, scheme, reason string
		f                    func(net.Conn)
	}{
		{"never answers", "http", Timeout, silent},
		{"never answers the handshake", "https", Timeout, silent},
		{"closes at once", "http", ConnectionClosed, func(net.Conn) {}},
		{"closes in the handshake", "https", ConnectionClosed, func(net.Conn) {}},
		{"closes after the request", "http", ConnectionClosed, read},
		{"closes in the headers", "http", ConnectionClosed, func(c net.Conn) { read(c); _, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\nA: b\r\n") }},
		{"never ends its headers", "http", BadAnswer, func(c net.Conn) { _, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\n"); forever(c, "A: b\r\n") }},
		{"never ends a header", "http", BadAnswer, func(c net.Conn) { _, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\nA: "); forever(c, "bbbbbbbb") }},
		{"never ends the status", "http", BadAnswer, func(c net.Conn) { _, _ = io.WriteString(c, "HTTP/1.1 200 "); forever(c, "OKOKOKOK") }},
		{"never ends its early hints", "http", BadAnswer, func(c net.Conn) { forever(c, "HTTP/1.1 103 Early Hints\r\nLink: x\r\n\r\n") }},
		{"drips its headers", "http", Timeout, func(c net.Conn) { _, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\nA: "); drip(c, "b") }},
		{"drips early hints", "http", Timeout, func(c net.Conn) { drip(c, "HTTP/1.1 103 Early Hints\r\n\r\n") }},
		{"never ends its body", "http", TextMissing, func(c net.Conn) {
			_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\n\r\n")
			forever(c, "x")
		}},
		{"never ends its chunks", "http", TextMissing, func(c net.Conn) {
			_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n")
			forever(c, "a\r\nxxxxxxxxxx\r\n")
		}},
		{"drips its body", "http", Timeout, func(c net.Conn) { _, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\n\r\n"); drip(c, "x") }},
		{"closes in its body", "http", TextMissing, func(c net.Conn) {
			read(c)
			_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\nshort")
		}},
		{"sends chunks that are none", "http", BadAnswer, func(c net.Conn) {
			read(c)
			_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\nzz\r\n")
		}},
		{"speaks SSH", "http", BadAnswer, func(c net.Conn) { _, _ = io.WriteString(c, "SSH-2.0-OpenSSH_9.9\r\n"); silent(c) }},
		{"speaks no TLS", "https", TLSFailed, func(c net.Conn) { _, _ = io.WriteString(c, "HTTP/1.1 400 Bad Request\r\n\r\n"); silent(c) }},
		{"refuses the handshake", "https", TLSFailed, func(c net.Conn) { read(c); _, _ = c.Write([]byte{21, 3, 3, 0, 2, 2, 40}); silent(c) }},
	}
	b := newBench(t, map[string][]string{"hostile.test": {inside1}})
	b.store.file = newPKI(t).file
	var checks []Check
	for _, s := range servers {
		checks = append(checks, Check{Kind: KindHTTP, Target: s.scheme + "://hostile.test:" + listen(t, s.f) + "/", ExpectText: "never there", TimeoutSeconds: 2})
	}
	checks = append(checks, Check{Kind: KindTLS, Target: "hostile.test:" + listen(t, silent), TimeoutSeconds: 2})
	began := time.Now()
	results := b.run(checks...)
	if took := time.Since(began); took > 3*time.Second {
		t.Errorf("the batch took %v, want at most the timeout and one second", took)
	}
	for i, s := range servers {
		b.want("a server that "+s.name, results[i], s.reason)
	}
	b.want("a TLS port that never answers", results[len(servers)], Timeout)
}

// TestLateRedirect: a lookup that the end of the check cuts short does not blame the resolver.
func TestLateRedirect(t *testing.T) {
	port := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(800 * time.Millisecond)
		http.Redirect(w, r, "http://slow.test/", http.StatusFound)
	}))
	b := newBench(t, map[string][]string{"shop.test": {inside1}})
	known := b.lookup
	b.lookup = func(ctx context.Context, host string, patience time.Duration) ([]netip.Addr, error) {
		if host == "slow.test" {
			return lost(ctx, patience)
		}
		return known(ctx, host, patience)
	}
	b.want("the check", b.one(Check{Kind: KindHTTP, Target: "http://shop.test:" + port + "/", TimeoutSeconds: 1}), Timeout)
}

// TestClientCertificateWanted shows a server that turns the check away after a handshake that looked complete.
func TestClientCertificateWanted(t *testing.T) {
	p := newPKI(t)
	s := httptest.NewUnstartedServer(http.NotFoundHandler())
	s.Config.ErrorLog = quiet()
	s.TLS = &tls.Config{Certificates: []tls.Certificate{p.leaf(t, nil, "shop.test").forTLS(p.sub)}, ClientAuth: tls.RequireAnyClientCert}
	s.StartTLS()
	defer s.Close()
	b := newBench(t, map[string][]string{"shop.test": {inside1}})
	b.store.file = p.file
	b.want("the check", b.one(Check{Kind: KindHTTP, Target: "https://shop.test:" + portOf(t, s.URL) + "/"}), TLSFailed)
}
