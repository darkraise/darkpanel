package check

import (
	"bytes"
	"crypto/x509"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Certificate is what a server showed for the name a check watches.
type Certificate struct {
	NotBefore time.Time `json:"notBefore" jsonschema_description:"When it began."`
	NotAfter  time.Time `json:"notAfter" jsonschema_description:"When it ends, or its chain of trust when that comes first."`
	Issuer    string    `json:"issuer" jsonschema_description:"Who issued it: printable, at most 64 characters."`
	Faults    []string  `json:"faults" jsonschema_description:"What is wrong with it: expired, not_yet_valid, wrong_name, self_signed, unknown_authority, incomplete_chain, expired_intermediate, invalid_chain."`
	Address   string    `json:"address" jsonschema_description:"The IP address that showed it, which a redirect can make another one than the result's."`
}

// certificateOf describes the certificate leaf, whose chain ends at ends.
func certificateOf(leaf *x509.Certificate, ends time.Time, faults []string, address string) *Certificate {
	return &Certificate{NotBefore: Sendable(leaf.NotBefore), NotAfter: Sendable(ends), Issuer: issuerText(leaf),
		Faults: append([]string{}, faults...), Address: address}
}

// Sendable is t in UTC and within the years 0 to 9999, the only ones JSON takes. A certificate can name an offset of 24
// hours, or with its offset lie outside those years, and would then spoil the answer for every check of its batch.
func Sendable(t time.Time) time.Time {
	first, last := time.Date(0, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)
	switch t = t.UTC(); {
	case t.Before(first):
		return first
	case t.After(last):
		return last
	}
	return t
}

// maxIssuer is in characters.
const maxIssuer = 64

// storeFile is the list of authorities of the package ca-certificates of Debian and Ubuntu.
const storeFile = "/etc/ssl/certs/ca-certificates.crt"

// trustStore is the host's list of trusted authorities. Go reads that list once for each process; this one is read
// again when the file changes, so that an authority added to the host counts without a restart.
type trustStore struct {
	file    string
	mu      sync.Mutex
	size    int64
	changed time.Time
	pool    *x509.CertPool
}

// roots returns the list, or nil when the host has none.
func (s *trustStore) roots() *x509.CertPool {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := os.Stat(s.file)
	if err != nil {
		return nil
	}
	if s.pool != nil && st.Size() == s.size && st.ModTime().Equal(s.changed) {
		return s.pool
	}
	text, err := os.ReadFile(s.file)
	pool := x509.NewCertPool()
	if err != nil || !pool.AppendCertsFromPEM(text) {
		return nil
	}
	s.pool, s.size, s.changed = pool, st.Size(), st.ModTime()
	return pool
}

// publicPolicies are those of which every publicly trusted certificate carries one (Baseline Requirements of the
// CA/Browser Forum, 7.1.6.1).
var publicPolicies = [...]string{"2.23.140.1.1", "2.23.140.1.2.1", "2.23.140.1.2.2", "2.23.140.1.2.3"}

// judge names everything that is wrong at the time now with the certificate a server showed for name, where Go's own
// verification stops at the first fault and has one error for three of them. It also says when the certificate ends:
// with the first one of the chain of trust that lasts longest, and still so once that one has ended. shown holds the
// certificates the server sent, its own first; roots is nil when the host has no trust store.
func judge(shown []*x509.Certificate, name string, roots *x509.CertPool, now time.Time) (faults []string, ends time.Time) {
	leaf, at := shown[0], now // the chain is judged at a moment the leaf is valid, so that its own dates hide no other fault
	switch {
	case now.After(leaf.NotAfter):
		faults, at = append(faults, Expired), leaf.NotAfter
	case now.Before(leaf.NotBefore):
		faults, at = append(faults, NotYetValid), leaf.NotBefore
	}
	if leaf.VerifyHostname(name) != nil {
		faults = append(faults, WrongName)
	}
	if roots == nil {
		return append(faults, InvalidChain), leaf.NotAfter
	}
	sent := x509.NewCertPool()
	for _, c := range shown[1:] {
		sent.AddCert(c)
	}
	chains, err := leaf.Verify(x509.VerifyOptions{Roots: roots, Intermediates: sent, CurrentTime: at})
	if err != nil {
		ends = leaf.NotAfter
		if e, ok := errors.AsType[x509.CertificateInvalidError](err); ok && e.Reason == x509.Expired && e.Cert.NotAfter.Before(ends) {
			ends = e.Cert.NotAfter
		}
		return append(faults, chainFault(shown, err)), ends
	}
	for _, chain := range chains {
		first := slices.MinFunc(chain, func(a, b *x509.Certificate) int { return a.NotAfter.Compare(b.NotAfter) })
		if first.NotAfter.After(ends) {
			ends = first.NotAfter
		}
	}
	return faults, ends
}

// maxShown is how many certificates of a server are asked whether they issued its own. A chain has a few; a hostile
// server can send hundreds, each of which costs milliseconds.
const maxShown = 10

// chainFault names what err, of the verification of the chain, means. Go does not fetch a missing intermediate, and
// neither does Darkpanel: its address stands in the certificate, so the server under test would choose it. An
// intermediate is missing when none that was sent issued the certificate; else its authority is not known here.
func chainFault(shown []*x509.Certificate, err error) string {
	if e, ok := errors.AsType[x509.CertificateInvalidError](err); ok && e.Reason == x509.Expired {
		return ExpiredIntermediate
	}
	if _, ok := errors.AsType[x509.UnknownAuthorityError](err); !ok {
		return InvalidChain
	}
	leaf, others := shown[0], shown[1:min(len(shown), maxShown)]
	public := func(o x509.OID) bool { return slices.Contains(publicPolicies[:], o.String()) }
	issued := func(c *x509.Certificate) bool { return leaf.CheckSignatureFrom(c) == nil }
	switch {
	case bytes.Equal(leaf.RawIssuer, leaf.RawSubject):
		return SelfSigned
	case slices.ContainsFunc(leaf.Policies, public) && !slices.ContainsFunc(others, issued):
		return IncompleteChain
	}
	return UnknownAuthority
}

// issuerText names who issued c: the organization, else the common name, else the whole name.
func issuerText(c *x509.Certificate) string {
	for _, s := range append(slices.Clone(c.Issuer.Organization), c.Issuer.CommonName, c.Issuer.String()) {
		if s = printable(s); s != "" {
			return s
		}
	}
	return ""
}

// printable leaves out what cannot be printed and cuts s to maxIssuer characters.
func printable(s string) string {
	runes := []rune(strings.TrimSpace(strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) || r == unicode.ReplacementChar {
			return -1
		}
		return r
	}, s)))
	return strings.TrimSpace(string(runes[:min(len(runes), maxIssuer)]))
}
