package check

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/netguard"
)

const (
	maxRedirects = 5
	maxHeaders   = 64 << 10 // of an answer, with those of the 1xx answers before it
	maxBody      = 1 << 20
	windowSize   = 4 << 10
)

// website asks the target and follows its redirects, each on a new connection, so that it sees the certificate and
// the address of the day. http.Client is not used: it reads answers on goroutines of its own, where a panic would end
// the agent, and it names the address before a redirect, which can hold a token, to the host after it.
func (p *probe) website(ctx context.Context) error {
	to, from := p.target, netip.Addr{}
	for redirects := 0; ; redirects++ {
		next, err := p.hop(ctx, to, from)
		if err != nil || next == nil {
			return err
		}
		if redirects == maxRedirects {
			return failure(TooManyRedirects)
		}
		if netguard.Network(p.at.Addr()) == "public" {
			from = p.at.Addr()
		}
		p.res.FinalHost = ""
		if host, _, _ := strings.Cut(next.Host, "%"); !strings.EqualFold(host, p.target.Host) { // without the zone of an address
			p.res.FinalHost = host
		}
		to = *next
	}
}

// hop asks one server; from is the public address whose redirect led there, if one did. It returns where a redirect
// leads, or nil when the answer was the last one and is as expected.
func (p *probe) hop(ctx context.Context, to Target, from netip.Addr) (*Target, error) {
	p.res.Ms, p.res.Status = 0, 0
	encrypted := to.URL.Scheme == "https"
	if encrypted && !p.canVerify() {
		return nil, failure(NoTrustStore)
	}
	raw, err := p.connect(ctx, to.Host, to.Port, from)
	if err != nil {
		return nil, err
	}
	defer func() { _ = raw.Close() }()
	conn := raw
	if encrypted {
		if conn, err = p.secure(ctx, raw, to.Host, strings.EqualFold(to.Host, p.target.Host)); err != nil {
			return nil, err
		}
		p.res.Ms = 0 // the answer is still to come
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
	defer stop()
	req := &http.Request{Method: http.MethodGet, URL: to.URL, Host: to.URL.Host, Close: true,
		Header: http.Header{"User-Agent": {"Darkpanel-Monitor"}, "Accept": {"*/*"}}}
	if err := req.Write(conn); err != nil {
		return nil, failure(reasonOf(err, BadAnswer))
	}
	in := &capped{Reader: conn, left: maxHeaders}
	buffered := bufio.NewReaderSize(in, windowSize)
	resp, err := http.ReadResponse(buffered, req)
	for err == nil && resp.StatusCode/100 == 1 && resp.StatusCode != http.StatusSwitchingProtocols {
		resp, err = http.ReadResponse(buffered, req)
	}
	if err != nil {
		return nil, failure(reasonOf(err, BadAnswer))
	}
	p.answered()
	p.res.Status = resp.StatusCode
	if next, err := p.redirect(to.URL, resp); next != nil || err != nil {
		return next, err
	}
	if !p.statuses.Has(resp.StatusCode) {
		return nil, failure(WrongStatus)
	}
	if p.check.ExpectText == "" {
		return nil, nil
	}
	in.left = math.MaxInt64 // find has a limit of its own
	found, err := find(resp.Body, p.check.ExpectText)
	if found {
		return nil, nil
	}
	if err != nil {
		if reason := reasonOf(err, BadAnswer); reason != ConnectionClosed {
			return nil, failure(reason)
		}
	}
	return nil, failure(TextMissing)
}

// redirect reads where an answer leads, or nil when there is nothing to follow.
func (p *probe) redirect(from *url.URL, resp *http.Response) (*Target, error) {
	location := resp.Header.Get("Location")
	switch resp.StatusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
	default:
		location = ""
	}
	if location == "" || p.check.NoRedirects {
		return nil, nil
	}
	u, err := from.Parse(location)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" {
		return nil, failure(BadAnswer)
	}
	u.User, u.Fragment, u.RawFragment = nil, "", ""
	u.RawQuery = strings.ReplaceAll(u.RawQuery, " ", "%20") // which would end the request line
	host, port, err := splitHostPort(u.Host, standardPort(u.Scheme))
	if err != nil {
		return nil, failure(BadAnswer)
	}
	return &Target{Host: host, Port: port, URL: u}, nil
}

// canVerify reports whether the host can tell a good certificate, or need not.
func (p *probe) canVerify() bool { return p.check.AcceptUntrusted || p.r.store.roots() != nil }

// classicCurves leaves out the post-quantum key exchanges: their large first message times out on some old servers,
// and an address that holds a token has the protection of ordinary TLS without them.
var classicCurves = []tls.CurveID{tls.X25519, tls.CurveP256, tls.CurveP384, tls.CurveP521}

// oldSuites are for appliances of TLS 1.2 that know no key exchange but that of their RSA certificate. Go offers them
// only when it is told to, and prefers all others.
var oldSuites = []uint16{tls.TLS_RSA_WITH_AES_128_GCM_SHA256, tls.TLS_RSA_WITH_AES_256_GCM_SHA384,
	tls.TLS_RSA_WITH_AES_128_CBC_SHA, tls.TLS_RSA_WITH_AES_256_CBC_SHA}

// secure makes the TLS handshake and judges the certificate shown for name. Unless the check accepts one that is not
// valid, a fault ends the check here, before anything is sent to a server nobody could verify. watched is false for
// the certificate of a host that a redirect led to.
func (p *probe) secure(ctx context.Context, conn net.Conn, name string, watched bool) (net.Conn, error) {
	cfg := &tls.Config{ServerName: name, MinVersion: tls.VersionTLS12, CurvePreferences: classicCurves, CipherSuites: slices.Clone(oldSuites),
		InsecureSkipVerify: true} //nolint:gosec // G402: judge verifies the chain, the name and the dates below
	for _, s := range tls.CipherSuites() {
		cfg.CipherSuites = append(cfg.CipherSuites, s.ID)
	}
	if p.check.Kind == KindHTTP {
		cfg.NextProtos = []string{"http/1.1"}
	}
	c := tls.Client(conn, cfg)
	if err := c.HandshakeContext(ctx); err != nil {
		return nil, failure(reasonOf(err, TLSFailed))
	}
	p.answered()
	shown := c.ConnectionState().PeerCertificates
	faults, ends := p.r.judge(shown, name, p.r.store.roots(), p.now())
	if watched {
		p.res.Certificate = certificateOf(shown[0], ends, faults, p.at.Addr().String())
	}
	if len(faults) > 0 && !p.check.AcceptUntrusted {
		p.res.Faults = faults
		return nil, failure(BadCertificate)
	}
	return c, nil
}

// capped reads at most left bytes and then fails, where an io.LimitedReader would look like a server that closed.
type capped struct {
	io.Reader
	left int64
}

var errTooLong = errors.New("the answer is too long")

func (c *capped) Read(b []byte) (int, error) {
	if c.left <= 0 {
		return 0, errTooLong
	}
	n, err := c.Reader.Read(b[:min(int64(len(b)), c.left)])
	c.left -= int64(n)
	return n, err
}

// find reports whether text stands in the first 1 MiB of body. It reads through a window of 4 KiB and keeps nothing.
func find(body io.Reader, text string) (bool, error) {
	body = io.LimitReader(body, maxBody)
	wanted, window, kept := []byte(text), make([]byte, windowSize), 0
	for {
		n, err := body.Read(window[kept:])
		held := window[:kept+n]
		if bytes.Contains(held, wanted) {
			return true, nil
		}
		if err == io.EOF {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		kept = copy(window, held[max(0, len(held)-len(wanted)+1):]) // where a text cut in two can begin
	}
}
