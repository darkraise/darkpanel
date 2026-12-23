package check

import (
	"crypto/x509"
	"crypto/x509/pkix"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"
)

func TestJudge(t *testing.T) {
	p := newPKI(t)
	const name = "shop.example.com"
	now := time.Now()
	lasting := func(from, until int) func(*x509.Certificate) {
		return func(c *x509.Certificate) {
			c.NotBefore, c.NotAfter = now.Add(time.Duration(from)*day), now.Add(time.Duration(until)*day)
		}
	}
	public := func(c *x509.Certificate) { publicly(t, c) }
	other := certifyCA(t, nil, "other root", -1000, 2)
	crossed := certifyKey(t, p.sub.key, other, "sub", authority(-500, 1)) // the same authority, signed by both roots
	roots := x509.NewCertPool()
	roots.AddCert(p.root.cert)
	roots.AddCert(other.cert)

	good := p.leaf(t, public, name)
	expired := p.leaf(t, lasting(-90, -10), name)
	alone := certify(t, nil, "alone", func(c *x509.Certificate) { c.DNSNames = []string{name} })
	private := certifyCA(t, nil, "private", -10, 100)
	byPrivate := certify(t, private, "leaf", func(c *x509.Certificate) { c.DNSNames = []string{name} })
	oldSub := certifyCA(t, p.root, "old", -500, -5)
	byOld := certify(t, oldSub, "leaf", func(c *x509.Certificate) { c.DNSNames = []string{name} })
	soonSub := certifyCA(t, p.root, "soon", -500, 3)
	bySoon := certify(t, soonSub, "leaf", func(c *x509.Certificate) { c.DNSNames = []string{name} })
	forClients := p.leaf(t, func(c *x509.Certificate) { c.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth} }, name)
	twice := p.leaf(t, func(c *x509.Certificate) { lasting(-90, -10)(c); public(c) }, "other.example.com")
	newRoot := certifyCA(t, nil, "new root", -10, 1000)
	newSub := certifyCA(t, newRoot, "new", -10, 500)
	byNew := certify(t, newSub, "leaf", func(c *x509.Certificate) { c.DNSNames = []string{name}; public(c) })

	for _, tt := range []struct {
		name   string
		shown  []*x509.Certificate
		host   string
		faults []string
		ends   time.Time
	}{
		{"a good one", good.shown(p.sub), name, nil, good.cert.NotAfter},
		{"an address of it", good.shown(p.sub), "127.0.0.1", nil, good.cert.NotAfter},
		{"with an old certificate nobody needs", good.shown(p.sub, oldSub), name, nil, good.cert.NotAfter},
		{"two chains of trust, one of which ends tomorrow", good.shown(crossed, p.sub), name, nil, good.cert.NotAfter},
		{"the one that ends tomorrow only", good.shown(crossed), name, nil, crossed.cert.NotAfter},
		{"an authority that ends first", bySoon.shown(soonSub), name, nil, soonSub.cert.NotAfter},
		{"an expired one", expired.shown(p.sub), name, []string{Expired}, expired.cert.NotAfter},
		{"one of tomorrow", p.leaf(t, lasting(1, 90), name).shown(p.sub), name, []string{NotYetValid}, now.Add(90 * day)},
		{"another name", good.shown(p.sub), "www.example.com", []string{WrongName}, good.cert.NotAfter},
		{"another address", good.shown(p.sub), "127.0.0.2", []string{WrongName}, good.cert.NotAfter},
		{"a self-signed one", alone.shown(), name, []string{SelfSigned}, alone.cert.NotAfter},
		{"a private authority", byPrivate.shown(private), name, []string{UnknownAuthority}, byPrivate.cert.NotAfter},
		{"a private authority that is not sent", byPrivate.shown(), name, []string{UnknownAuthority}, byPrivate.cert.NotAfter},
		{"no intermediate", good.shown(), name, []string{IncompleteChain}, good.cert.NotAfter},
		{"the root in place of the intermediate", good.shown(p.root), name, []string{IncompleteChain}, good.cert.NotAfter},
		{"another intermediate than its own", good.shown(oldSub), name, []string{IncompleteChain}, good.cert.NotAfter},
		{"a new public authority the host does not know", byNew.shown(newSub), name, []string{UnknownAuthority}, byNew.cert.NotAfter},
		{"the same with its root", byNew.shown(newSub, newRoot), name, []string{UnknownAuthority}, byNew.cert.NotAfter},
		{"the same behind ten others", byNew.shown(append(slices.Repeat([]*holder{oldSub}, 10), newSub)...), name, []string{IncompleteChain}, byNew.cert.NotAfter},
		{"an expired intermediate", byOld.shown(oldSub), name, []string{ExpiredIntermediate}, oldSub.cert.NotAfter},
		{"one for clients", forClients.shown(p.sub), name, []string{InvalidChain}, forClients.cert.NotAfter},
		{"three at once", twice.shown(), name, []string{Expired, WrongName, IncompleteChain}, twice.cert.NotAfter},
	} {
		faults, ends := judge(tt.shown, tt.host, roots, now)
		if !slices.Equal(faults, tt.faults) || ends.Unix() != tt.ends.Unix() {
			t.Errorf("%s: %q until %v, want %q until %v", tt.name, faults, ends, tt.faults, tt.ends)
		}
	}
	if faults, ends := judge(good.shown(p.sub), name, nil, now); !slices.Equal(faults, []string{InvalidChain}) || !ends.Equal(good.cert.NotAfter) {
		t.Errorf("without a trust store: %q until %v, want %q", faults, ends, InvalidChain)
	}
}

func TestTrustStore(t *testing.T) {
	first, second := certifyCA(t, nil, "first", -1, 10), certifyCA(t, nil, "second", -1, 10)
	s := trustStore{file: filepath.Join(t.TempDir(), "store.crt")}
	knows := func(h *holder) bool {
		roots := s.roots()
		if roots == nil {
			return false
		}
		_, err := h.cert.Verify(x509.VerifyOptions{Roots: roots})
		return err == nil
	}
	if s.roots() != nil {
		t.Error("a file that is not there gives a store")
	}
	if err := os.WriteFile(s.file, []byte("no certificate\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if s.roots() != nil {
		t.Error("a file without a certificate gives a store")
	}
	writeStore(t, s.file, first)
	if !knows(first) || knows(second) {
		t.Fatalf("the first store: knows the first %v, the second %v", knows(first), knows(second))
	}
	if kept := s.roots(); s.roots() != kept {
		t.Error("an unchanged file is read again")
	}
	writeStore(t, s.file, first, second)
	if !knows(first) || !knows(second) {
		t.Error("a longer file is not read again")
	}
	writeStore(t, s.file, second, first)
	if err := os.Chtimes(s.file, time.Time{}, time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	before := s.pool
	if s.roots() == before {
		t.Error("a file of the same size with a new time is not read again")
	}
	if err := os.Remove(s.file); err != nil {
		t.Fatal(err)
	}
	if s.roots() != nil {
		t.Error("a store that is gone is still used")
	}
}

func TestIssuerText(t *testing.T) {
	for _, tt := range []struct {
		issuer pkix.Name
		want   string
	}{
		{pkix.Name{CommonName: "E7", Organization: []string{"Let's Encrypt"}}, "Let's Encrypt"},
		{pkix.Name{CommonName: "home CA"}, "home CA"},
		{pkix.Name{CommonName: "home\x00\u202e CA\n"}, "home CA"},
		{pkix.Name{CommonName: "Müller 東京"}, "Müller 東京"},
		{pkix.Name{Organization: []string{strings.Repeat("ü", 100)}}, strings.Repeat("ü", 64)},
		{pkix.Name{Organization: []string{"\x01"}, CommonName: "home CA"}, "home CA"},
		{pkix.Name{Country: []string{"DE"}}, "C=DE"},
		{pkix.Name{}, ""},
	} {
		got := issuerText(&x509.Certificate{Issuer: tt.issuer})
		if got != tt.want {
			t.Errorf("%+v reads as %q, want %q", tt.issuer, got, tt.want)
		}
		if utf8.RuneCountInString(got) > 64 || strings.ContainsFunc(got, func(r rune) bool { return !unicode.IsPrint(r) }) {
			t.Errorf("%q is too long or not printable", got)
		}
	}
}
