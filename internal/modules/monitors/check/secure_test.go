package check

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

// secureServer serves h with the certificate that current holds at each handshake. It returns the port.
func secureServer(t *testing.T, h http.Handler, current *atomic.Pointer[tls.Certificate]) string {
	t.Helper()
	s := httptest.NewUnstartedServer(h)
	s.Config.ErrorLog = quiet()
	s.TLS = &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return current.Load(), nil }}
	s.StartTLS()
	t.Cleanup(s.Close)
	return portOf(t, s.URL)
}

func holding(c tls.Certificate) *atomic.Pointer[tls.Certificate] {
	p := &atomic.Pointer[tls.Certificate]{}
	p.Store(&c)
	return p
}

func TestCertificateFaults(t *testing.T) {
	p := newPKI(t)
	now := time.Now()
	lasting := func(from, until time.Duration) func(*x509.Certificate) {
		return func(c *x509.Certificate) { c.NotBefore, c.NotAfter = now.Add(from), now.Add(until) }
	}
	named := func(c *x509.Certificate) { c.DNSNames = []string{"shop.test"} }
	private, old := certifyCA(t, nil, "private", -10, 100), certifyCA(t, p.root, "old", -500, -5)
	fine := p.leaf(t, func(c *x509.Certificate) { publicly(t, c) }, "shop.test")
	var requests atomic.Int32
	count := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) })
	b := newBench(t, map[string][]string{"shop.test": {inside1}})
	b.store.file = p.file
	for _, tt := range []struct {
		fault string
		by    *holder
		sends []*holder
	}{
		{"", fine, []*holder{p.sub}},
		{Expired, p.leaf(t, lasting(-90*day, -day), "shop.test"), []*holder{p.sub}},
		{NotYetValid, p.leaf(t, lasting(day, 90*day), "shop.test"), []*holder{p.sub}},
		{WrongName, p.leaf(t, nil, "www.test"), []*holder{p.sub}},
		{SelfSigned, certify(t, nil, "alone", named), nil},
		{UnknownAuthority, certify(t, private, "leaf", named), []*holder{private}},
		{IncompleteChain, fine, nil},
		{ExpiredIntermediate, certify(t, old, "leaf", named), []*holder{old}},
		{InvalidChain, p.leaf(t, func(c *x509.Certificate) { c.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth} }, "shop.test"), []*holder{p.sub}},
	} {
		port := secureServer(t, count, holding(tt.by.forTLS(tt.sends...)))
		want, ends := []string{tt.fault}, tt.by.cert.NotAfter
		switch tt.fault {
		case "":
			want = []string{}
		case ExpiredIntermediate:
			ends = old.cert.NotAfter
		}
		for _, c := range []Check{{Kind: KindHTTP, Target: "https://shop.test:" + port + "/"}, {Kind: KindTLS, Target: "shop.test:" + port}} {
			for _, accept := range []bool{false, true} {
				requests.Store(0)
				c.AcceptUntrusted = accept
				what := c.Kind + " with " + tt.fault
				reason, ended := "", []string{}
				if tt.fault != "" && !accept {
					reason, ended = BadCertificate, want
				}
				r := b.one(c)
				b.want(what, r, reason)
				if !slices.Equal(r.Faults, ended) || r.Certificate == nil || !slices.Equal(r.Certificate.Faults, want) ||
					r.Certificate.NotAfter.Unix() != ends.Unix() || r.Certificate.NotBefore.Unix() != tt.by.cert.NotBefore.Unix() ||
					r.Certificate.Address != inside1 || r.Certificate.Issuer == "" || r.Ms < 1 {
					t.Errorf("%s, accept %v: %+v with %+v, want the fault %q", what, accept, r, r.Certificate, tt.fault)
				}
				if sent := requests.Load() == 1; sent != (c.Kind == KindHTTP && reason == "") {
					t.Errorf("%s, accept %v: %d requests reached the server", what, accept, requests.Load())
				}
			}
		}
	}

	// The time of the controller counts, not that of the host: here they are a month apart.
	port := secureServer(t, count, holding(p.leaf(t, lasting(-day, 20*day), "shop.test").forTLS(p.sub)))
	for at, want := range map[time.Duration]string{0: "", 30 * day: BadCertificate, -30 * day: BadCertificate} {
		out, err := b.Run(t.Context(), slog.New(slog.DiscardHandler), RunInput{At: now.Add(at), Now: true,
			Checks: []Check{{ID: "x", Kind: KindTLS, Target: "shop.test:" + port, TimeoutSeconds: 5}}})
		if err != nil {
			t.Fatal(err)
		}
		b.want("judged "+at.String()+" from now", out.Results[0], want)
	}
}

// TestDatesNoAnswerHolds: Go reads dates in certificates that it does not write into JSON. The checks of such a server
// bring their results all the same, and so do the others of the batch.
func TestDatesNoAnswerHolds(t *testing.T) {
	private := certifyCA(t, nil, "private", -10, 100)
	leaf := certify(t, private, "leaf", nil)
	b := newBench(t, map[string][]string{"shop.test": {inside1}})
	b.store.file = newPKI(t).file
	for _, tt := range []struct{ from, until, begins, ends string }{
		{"20200101000000+2400", "20600101000000+2400", "2019-12-31T00:00:00Z", "2059-12-31T00:00:00Z"},
		{"20200101000000-0100", "99991231235959-0100", "2020-01-01T01:00:00Z", "9999-12-31T23:59:59Z"},
		{"00000101000000+0100", "99991231235959Z", "0000-01-01T00:00:00Z", "9999-12-31T23:59:59Z"},
	} {
		c := leaf.redated(t, private, tt.from, tt.until)
		at := "shop.test:" + secureServer(t, http.HandlerFunc(redirector), holding(c.forTLS()))
		results := b.run(
			Check{Kind: KindTCP, Target: at},
			Check{Kind: KindTLS, Target: at},
			Check{Kind: KindTLS, Target: at, AcceptUntrusted: true},
			Check{Kind: KindHTTP, Target: "https://" + at + "/", AcceptUntrusted: true},
			Check{Kind: KindTCP, Target: at},
		)
		for i, want := range []string{"", BadCertificate, "", "", ""} {
			r := results[i]
			b.want(fmt.Sprintf("check %d of a server with a certificate until %s", i, tt.until), r, want)
			if i == 0 || i == 4 {
				continue
			}
			begins, ends := r.Certificate.NotBefore.Format(time.RFC3339), r.Certificate.NotAfter.Format(time.RFC3339)
			if begins != tt.begins || ends != tt.ends {
				t.Errorf("a certificate from %s until %s is reported from %s until %s, want %s and %s", tt.from, tt.until, begins, ends, tt.begins, tt.ends)
			}
		}
	}
}

// TestServerName asks a server at an address for a name, as in front of a proxy that serves many.
func TestServerName(t *testing.T) {
	p := newPKI(t)
	var asked atomic.Value
	s := httptest.NewUnstartedServer(http.NotFoundHandler())
	s.TLS = &tls.Config{MinVersion: tls.VersionTLS12,
		Certificates: []tls.Certificate{p.leaf(t, nil, "other.test").forTLS(p.sub), p.leaf(t, nil, "shop.test").forTLS(p.sub)},
		GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) {
			asked.Store(h.ServerName)
			return nil, nil
		}}
	s.StartTLS()
	defer s.Close()
	b := newBench(t, nil)
	b.store.file = p.file
	target := inside1 + ":" + portOf(t, s.URL)
	b.want("asked for the name", b.one(Check{Kind: KindTLS, Target: target, ServerName: "shop.test"}), "")
	if asked.Load() != "shop.test" {
		t.Errorf("asked for %q", asked.Load())
	}
	r := b.one(Check{Kind: KindTLS, Target: target})
	b.want("asked for the address", r, BadCertificate)
	if asked.Load() != "" || !slices.Equal(r.Faults, []string{WrongName}) {
		t.Errorf("asked for %q, faults %q; want no name and %s", asked.Load(), r.Faults, WrongName)
	}
}

// TestWatchedCertificate: the certificate a check reports is the one shown for the target's own name, on whichever
// hop, while a fault of any hop's certificate ends the check and is named.
func TestWatchedCertificate(t *testing.T) {
	p := newPKI(t)
	redirect := http.HandlerFunc(redirector)
	shop, login := p.leaf(t, nil, "shop.test"), p.leaf(t, func(c *x509.Certificate) { c.NotAfter = time.Now().Add(5 * day) }, "login.test")
	expired := p.leaf(t, func(c *x509.Certificate) { c.NotBefore, c.NotAfter = time.Now().Add(-9*day), time.Now().Add(-day) }, "old.test")
	plain := "http://shop.test:" + serve(t, redirect) + "/?u="
	secured := "https://shop.test:" + secureServer(t, redirect, holding(shop.forTLS(p.sub))) + "/"
	toLogin := "https://login.test:" + secureServer(t, redirect, holding(login.forTLS(p.sub))) + "/"
	toOld := "https://old.test:" + secureServer(t, redirect, holding(expired.forTLS(p.sub))) + "/"
	b := newBench(t, map[string][]string{"shop.test": {inside1}, "login.test": {inside2}, "old.test": {inside2}})
	b.store.file = p.file
	for _, tt := range []struct {
		target  string
		reason  string
		watched *holder
		faults  []string
		final   string
	}{
		{secured, "", shop, []string{}, ""},
		{plain + secured, "", shop, []string{}, ""},
		{secured + "?u=" + toLogin, "", shop, []string{}, "login.test"},
		{plain + toLogin, "", nil, []string{}, "login.test"},
		{secured + "?u=" + toOld, BadCertificate, shop, []string{Expired}, "old.test"},
		{plain + toOld, BadCertificate, nil, []string{Expired}, "old.test"},
	} {
		r := b.one(Check{Kind: KindHTTP, Target: tt.target})
		b.want(tt.target, r, tt.reason)
		if !slices.Equal(r.Faults, tt.faults) || r.FinalHost != tt.final || (r.Certificate == nil) != (tt.watched == nil) {
			t.Errorf("%s: %+v, want the faults %q and the final host %q", tt.target, r, tt.faults, tt.final)
		}
		if c := r.Certificate; c != nil && (c.NotAfter.Unix() != tt.watched.cert.NotAfter.Unix() || c.Address != inside1 || len(c.Faults) != 0) {
			t.Errorf("%s reports %+v, want that of shop.test", tt.target, c)
		}
	}
}

func TestRenewalAndNewAuthority(t *testing.T) {
	p := newPKI(t)
	soon := p.leaf(t, func(c *x509.Certificate) { c.NotAfter = time.Now().Add(3 * day) }, "shop.test")
	current := holding(soon.forTLS(p.sub))
	b := newBench(t, map[string][]string{"shop.test": {inside1}})
	b.store.file = p.file
	c := Check{Kind: KindHTTP, Target: "https://shop.test:" + secureServer(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), current) + "/"}
	ends := func(when string, h *holder) {
		t.Helper()
		r := b.one(c)
		b.want(when, r, "")
		if r.Certificate == nil || r.Certificate.NotAfter.Unix() != h.cert.NotAfter.Unix() {
			t.Errorf("%s: %+v, want its end at %v", when, r.Certificate, h.cert.NotAfter)
		}
	}
	ends("before the renewal", soon)
	renewed := p.leaf(t, nil, "shop.test")
	next := renewed.forTLS(p.sub)
	current.Store(&next)
	ends("after the renewal", renewed)

	home := certifyCA(t, nil, "home", -1, 1000)
	own := certify(t, home, "leaf", func(c *x509.Certificate) { c.DNSNames = []string{"shop.test"} })
	next = own.forTLS()
	current.Store(&next)
	r := b.one(c)
	b.want("an authority of one's own", r, BadCertificate)
	if !slices.Equal(r.Faults, []string{UnknownAuthority}) {
		t.Errorf("faults %q, want %s", r.Faults, UnknownAuthority)
	}
	writeStore(t, p.file, p.root, home)
	ends("once the host trusts it", own)
}

func TestNoTrustStore(t *testing.T) {
	p := newPKI(t)
	redirect := http.HandlerFunc(redirector)
	port := secureServer(t, redirect, holding(p.leaf(t, nil, "shop.test").forTLS(p.sub)))
	b := newBench(t, map[string][]string{"shop.test": {inside1}})
	b.store.file = p.file + ".none"
	for _, c := range []Check{
		{Kind: KindHTTP, Target: "https://shop.test:" + port + "/"},
		{Kind: KindTLS, Target: "shop.test:" + port},
	} {
		r := b.one(c)
		b.want(c.Kind, r, NoTrustStore)
		if r.Outcome != Unmeasured || len(b.went()) != 0 {
			t.Errorf("%s: %+v after connections to %q", c.Kind, r, b.went())
		}
		c.AcceptUntrusted = true
		r = b.one(c)
		b.want(c.Kind+" that accepts", r, "")
		if r.Certificate == nil || !slices.Equal(r.Certificate.Faults, []string{InvalidChain}) {
			t.Errorf("%s that accepts: %+v, want a certificate nobody could verify", c.Kind, r.Certificate)
		}
		b.dialled = nil
	}
	plain := "http://shop.test:" + serve(t, redirect) + "/"
	b.want("a website without TLS", b.one(Check{Kind: KindHTTP, Target: plain}), "")
	b.want("one that leads to TLS", b.one(Check{Kind: KindHTTP, Target: plain + "?u=https://shop.test:" + port + "/"}), NoTrustStore)
}

// TestTimeOfAnswer: a check took until its answer was complete, and one without an answer until it ended. The time of
// a step before that, the connection's or the handshake's, would make a late failure look like an immediate answer.
func TestTimeOfAnswer(t *testing.T) {
	const late = 300 * time.Millisecond
	own := certify(t, nil, "alone", nil).forTLS()
	secured := func(f func(net.Conn)) string {
		return listen(t, func(c net.Conn) {
			s := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{own}, MinVersion: tls.VersionTLS12})
			_, _ = s.Read(make([]byte, 1000)) // the handshake, and the request
			f(s)
		})
	}
	silent := func(c net.Conn) { _, _ = io.Copy(io.Discard, c) }
	says := func(parts ...string) func(net.Conn) {
		return func(c net.Conn) {
			for _, s := range parts {
				time.Sleep(late)
				_, _ = io.WriteString(c, s)
			}
		}
	}
	b := newBench(t, map[string][]string{"shop.test": {inside1}})
	servers := []struct {
		name, kind, port, reason string
		atLeast                  int // ms
	}{
		{"never ends the handshake", KindTLS, listen(t, silent), Timeout, 2000},
		{"never answers", KindHTTP, secured(silent), Timeout, 2000},
		{"closes late", KindHTTP, secured(says("")), ConnectionClosed, 300},
		{"speaks no HTTP, and late", KindHTTP, secured(says("SSH-2.0\r\n\r\n")), BadAnswer, 300},
		{"sends its headers in two parts", KindHTTP, secured(says("HTTP/1.1 200 OK\r\n", "\r\n")), "", 600},
	}
	var checks []Check
	for _, s := range servers {
		target := "shop.test:" + s.port
		if s.kind == KindHTTP {
			target = "https://" + target + "/"
		}
		checks = append(checks, Check{Kind: s.kind, Target: target, AcceptUntrusted: true, TimeoutSeconds: 2})
	}
	for i, r := range b.run(checks...) {
		b.want("a server that "+servers[i].name, r, servers[i].reason)
		if r.Ms < servers[i].atLeast {
			t.Errorf("a server that %s took %d ms, want at least %d", servers[i].name, r.Ms, servers[i].atLeast)
		}
	}

	// The body, which only a check for a text reads, takes 600 ms more than the headers and does not count.
	port := secured(says("HTTP/1.1 200 OK\r\n\r\n", "", "hello"))
	began := time.Now()
	r := b.one(Check{Kind: KindHTTP, Target: "https://shop.test:" + port + "/", AcceptUntrusted: true, ExpectText: "hello"})
	b.want("a late body", r, "")
	if took := time.Since(began).Milliseconds(); r.Ms < 300 || int64(r.Ms) > took-500 {
		t.Errorf("a late body: %d ms of a check of %d ms, want the time of the headers", r.Ms, took)
	}
}

// TestClassicHandshake looks at the first message, which some old servers do not take when it is large.
func TestClassicHandshake(t *testing.T) {
	var hello atomic.Pointer[tls.ClientHelloInfo]
	port := listen(t, func(c net.Conn) {
		_ = tls.Server(c, &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: func(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
			hello.Store(h)
			return nil, net.ErrClosed
		}}).Handshake()
	})
	b := newBench(t, map[string][]string{"shop.test": {inside1}})
	for kind, target := range map[string]string{KindHTTP: "https://shop.test:" + port + "/", KindTLS: "shop.test:" + port} {
		b.want(kind, b.one(Check{Kind: kind, Target: target, AcceptUntrusted: true}), TLSFailed)
		h := hello.Load()
		if slices.ContainsFunc(h.SupportedCurves, func(c tls.CurveID) bool { return !slices.Contains(classicCurves, c) }) || len(h.SupportedCurves) != len(classicCurves) {
			t.Errorf("%s offers the key exchanges %v", kind, h.SupportedCurves)
		}
		if want := map[string]int{KindHTTP: 1, KindTLS: 0}[kind]; len(h.SupportedProtos) != want || slices.Contains(h.SupportedProtos, "h2") {
			t.Errorf("%s offers the protocols %q", kind, h.SupportedProtos)
		}
		if slices.Min(h.SupportedVersions) != tls.VersionTLS12 {
			t.Errorf("%s offers the versions %v", kind, h.SupportedVersions)
		}
		for _, s := range slices.Concat(tls.CipherSuites(), tls.InsecureCipherSuites()) {
			if wanted := !s.Insecure || slices.Contains(oldSuites, s.ID); slices.Contains(h.CipherSuites, s.ID) != wanted {
				t.Errorf("%s offers %s: %v, want %v", kind, s.Name, !wanted, wanted)
			}
		}
	}
}

// TestOldAppliance shows servers of TLS 1.2 that know no key exchange but that of their RSA certificate.
func TestOldAppliance(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	c := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-day), NotAfter: time.Now().Add(day)}
	der, err := x509.CreateCertificate(rand.Reader, c, c, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	b := newBench(t, map[string][]string{"shop.test": {inside1}})
	for _, suite := range oldSuites {
		s := httptest.NewUnstartedServer(http.HandlerFunc(redirector))
		s.Config.ErrorLog = quiet()
		s.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, //nolint:gosec // G402: an old server
			MinVersion: tls.VersionTLS12, MaxVersion: tls.VersionTLS12, CipherSuites: []uint16{suite}}
		s.StartTLS()
		b.want("a server that knows "+tls.CipherSuiteName(suite)+" only",
			b.one(Check{Kind: KindHTTP, Target: "https://shop.test:" + portOf(t, s.URL) + "/", AcceptUntrusted: true}), "")
		s.Close()
	}
}
