package check

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const day = 24 * time.Hour

// holder is a certificate with its key.
type holder struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

// certify makes a certificate that by signs, or that signs itself without one. It lasts from yesterday for 90 days
// unless edit says otherwise.
func certify(t testing.TB, by *holder, name string, edit func(*x509.Certificate)) *holder {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return certifyKey(t, key, by, name, edit)
}

func certifyKey(t testing.TB, key *ecdsa.PrivateKey, by *holder, name string, edit func(*x509.Certificate)) *holder {
	t.Helper()
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 64))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	tpl := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: name, Organization: []string{"Test " + name}},
		NotBefore: now.Add(-day), NotAfter: now.Add(89 * day), BasicConstraintsValid: true}
	if edit != nil {
		edit(tpl)
	}
	parent, signer := tpl, key
	if by != nil {
		parent, signer = by.cert, by.key
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, parent, &key.PublicKey, signer)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &holder{cert, key}
}

// certifyCA is certify for an authority that lasts the days from and until, counted from now.
func certifyCA(t testing.TB, by *holder, name string, from, until int) *holder {
	t.Helper()
	return certify(t, by, name, authority(from, until))
}

func authority(from, until int) func(*x509.Certificate) {
	return func(c *x509.Certificate) {
		c.IsCA, c.KeyUsage = true, x509.KeyUsageCertSign
		c.NotBefore, c.NotAfter = time.Now().Add(time.Duration(from)*day), time.Now().Add(time.Duration(until)*day)
	}
}

// publicly marks c as issued under the rules of the public authorities.
func publicly(t testing.TB, c *x509.Certificate) {
	t.Helper()
	oid, err := x509.ParseOID(publicPolicies[1])
	if err != nil {
		t.Fatal(err)
	}
	c.Policies = []x509.OID{oid}
}

// redated is h with the dates from and until as they stand in ASN.1, which Go writes in UTC only, signed anew by by.
func (h *holder) redated(t testing.TB, by *holder, from, until string) *holder {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	var c struct {
		Body, Algorithm asn1.RawValue
		Signature       asn1.BitString
	}
	_, err := asn1.Unmarshal(h.cert.Raw, &c)
	must(err)
	var fields []asn1.RawValue
	_, err = asn1.Unmarshal(c.Body.FullBytes, &fields)
	must(err)
	dates, err := asn1.Marshal([]asn1.RawValue{
		{Tag: asn1.TagGeneralizedTime, Bytes: []byte(from)}, {Tag: asn1.TagGeneralizedTime, Bytes: []byte(until)}})
	must(err)
	fields[4] = asn1.RawValue{FullBytes: dates} // after the version, the number, the algorithm and the issuer
	body, err := asn1.Marshal(fields)
	must(err)
	sum := sha256.Sum256(body)
	signature, err := ecdsa.SignASN1(rand.Reader, by.key, sum[:])
	must(err)
	c.Body, c.Signature = asn1.RawValue{FullBytes: body}, asn1.BitString{Bytes: signature, BitLength: 8 * len(signature)}
	der, err := asn1.Marshal(c)
	must(err)
	cert, err := x509.ParseCertificate(der)
	must(err)
	return &holder{cert, h.key}
}

// shown is what a server sends that holds h and sends the certificates of others after it.
func (h *holder) shown(others ...*holder) []*x509.Certificate {
	out := []*x509.Certificate{h.cert}
	for _, o := range others {
		out = append(out, o.cert)
	}
	return out
}

func (h *holder) forTLS(others ...*holder) tls.Certificate {
	c := tls.Certificate{PrivateKey: h.key}
	for _, x := range h.shown(others...) {
		c.Certificate = append(c.Certificate, x.Raw)
	}
	return c
}

// writeStore writes the trust store that holds the certificates of authorities.
func writeStore(t testing.TB, file string, authorities ...*holder) {
	t.Helper()
	var text []byte
	for _, a := range authorities {
		text = append(text, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: a.cert.Raw})...)
	}
	if err := os.WriteFile(file, text, 0o600); err != nil {
		t.Fatal(err)
	}
}

// pki is an authority with an intermediate one, trusted by the store in file.
type pki struct {
	root, sub *holder
	file      string
}

func newPKI(t testing.TB) pki {
	t.Helper()
	p := pki{file: filepath.Join(t.TempDir(), "store.crt")}
	p.root = certifyCA(t, nil, "root", -1000, 1000)
	p.sub = certifyCA(t, p.root, "sub", -500, 500)
	writeStore(t, p.file, p.root)
	return p
}

// leaf is a certificate of the intermediate authority for names and 127.0.0.1.
func (p pki) leaf(t testing.TB, edit func(*x509.Certificate), names ...string) *holder {
	t.Helper()
	return certify(t, p.sub, "leaf", func(c *x509.Certificate) {
		c.DNSNames, c.IPAddresses = names, []net.IP{net.IPv4(127, 0, 0, 1)}
		if edit != nil {
			edit(c)
		}
	})
}
