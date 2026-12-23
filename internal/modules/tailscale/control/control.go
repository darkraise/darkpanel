// Package control asks from this host whether a device could sign in at a control server of Tailscale's protocol, such
// as Headscale, and where the server's name leads.
package control

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/darkraise/darkpanel/internal/lazyregexp"
	"github.com/darkraise/darkpanel/internal/netguard"
	"github.com/darkraise/darkpanel/internal/platform/tslocal"
)

// State is what became of a probe.
type State string

// The states of a control server's name.
const (
	OK          State = "ok"          // a device can sign in there
	DNS         State = "dns"         // the name leads nowhere
	Unreachable State = "unreachable" // nothing answers there
	Certificate State = "certificate" // the server does not prove to be the one of that name
	Upgrade     State = "upgrade"     // the server answers, but a proxy in front of it drops the upgrade of a sign-in
	Proxy       State = "proxy"       // a proxy answers that it does not reach its server
	Other       State = "other"       // it is no control server
)

// Result is what Probe found. It holds nothing else of what the server said than its release and its public key.
type Result struct {
	State      State
	Detail     string // why, to stand after a colon, such as "the certificate expired on 3 Dec 2026"; empty for OK
	Version    string // the server's release, such as "0.29.9"; empty when it names none
	ServerKey  string // its public key, "mkey:" with 64 hexadecimal digits, by which two servers are told apart
	Cloudflare bool   // Cloudflare's proxy or a tunnel of it answered
}

const (
	// protocol is the version of the protocol that a probe names, that of Tailscale 1.106. A server refuses one that is
	// older than all it serves, 113 for Headscale 0.29 and 123 for 0.30, and none that is newer.
	protocol = "152"

	keyPath     = "/key"
	versionPath = "/version"
	signInPath  = "/ts2021"

	maxAnswer = 4 << 10         // of a body
	lookTime  = 5 * time.Second // for each half of Look
	maxName   = 253             // bytes of a DNS name
	date      = "2 Jan 2006"    // of a certificate, in UTC
)

var (
	dnsName   = lazyregexp.New(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]([a-z0-9-]{0,61}[a-z0-9])?$`)
	publicKey = lazyregexp.New(`^mkey:[0-9a-f]{64}$`)
	release   = lazyregexp.New(`^[0-9A-Za-z][0-9A-Za-z.+-]{0,63}$`)
)

// ParseServer reads a control server as a person names it, https://<DNS name>[:port], and returns it as
// tslocal.ControlServer names the server of a node that stores s, so that the two can be compared.
func ParseServer(s string) (origin string, err error) {
	host, https := strings.CutPrefix(strings.ToLower(strings.TrimSuffix(s, "/")), "https://")
	name, port, named := strings.Cut(host, ":")
	n, err := strconv.ParseUint(port, 10, 16)
	if !https || len(name) > maxName || !dnsName.MatchString(name) || named && (err != nil || n == 0 || port[0] == '0') {
		return "", errors.New("the control server must be https:// and its DNS name, such as https://hs.example.com")
	}
	return tslocal.ControlServer(&tslocal.Prefs{ControlURL: "https://" + host}), nil
}

// Probe asks origin, as ParseServer returns it, for its public key and its release and begins a sign-in without
// making one, each on a connection of its own that ends with the answer or with ctx. It takes as long as ctx allows.
func Probe(ctx context.Context, origin string) Result {
	return prober{resolver: net.DefaultResolver}.probe(ctx, origin)
}

// Look returns the addresses of name in ascending order, those of IPv4 first, and whether Cloudflare answers for it at
// port 80, where it answers for every name it is in front of. The error is that of the lookup: a name where nothing
// listens yet is no fault.
func Look(ctx context.Context, name string) (addrs []netip.Addr, cloudflare bool, err error) {
	return prober{resolver: net.DefaultResolver}.look(ctx, name)
}

// prober is what a probe needs of its host.
type prober struct {
	resolver *net.Resolver
	roots    *x509.CertPool                                                       // nil for those of the host
	dial     func(ctx context.Context, network, address string) (net.Conn, error) // nil for connect
}

// absolute keeps a lookup from going on with the host's search domains, where a wildcard record would answer for a
// name that does not exist.
func absolute(name string) string { return name + "." }

// connect opens a connection to a name, at an address that an admin may name.
func (p prober) connect(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	d := net.Dialer{Resolver: p.resolver, ControlContext: netguard.Named.Control}
	return d.DialContext(ctx, network, net.JoinHostPort(absolute(host), port))
}

// answer is what came back to a request.
type answer struct {
	status     int
	body       []byte // its first 4 KiB
	cloudflare bool
}

func (p prober) ask(ctx context.Context, method, address string) (answer, error) {
	req, err := http.NewRequestWithContext(ctx, method, address, nil)
	if err != nil {
		return answer{}, err
	}
	if method == http.MethodPost {
		req.Header.Set("Connection", "upgrade")
		req.Header.Set("Upgrade", "tailscale-control-protocol")
	}
	dial := p.dial
	if dial == nil {
		dial = p.connect
	}
	client := http.Client{
		// Without HTTP/2, which knows no upgrade, and without the proxies of the environment.
		Transport: &http.Transport{DialContext: dial, TLSClientConfig: &tls.Config{RootCAs: p.roots, MinVersion: tls.VersionTLS12},
			DisableKeepAlives: true, DisableCompression: true, MaxResponseHeaderBytes: 16 << 10},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	// A dial and its TLS handshake go on after the request gave up, for as long as the server likes, unless this ends them.
	defer client.CloseIdleConnections()
	res, err := client.Do(req)
	if err != nil {
		return answer{}, err
	}
	defer func() { _ = res.Body.Close() }()
	a := answer{status: res.StatusCode, cloudflare: strings.EqualFold(res.Header.Get("Server"), "cloudflare") || res.Header.Get("CF-Ray") != ""}
	if a.status != http.StatusSwitchingProtocols { // after which the server waits for the client
		a.body, err = io.ReadAll(io.LimitReader(res.Body, maxAnswer))
	}
	return a, err
}

func (p prober) probe(ctx context.Context, origin string) Result {
	var r Result
	for _, q := range []struct{ method, path, query string }{
		{http.MethodGet, keyPath, "?v=" + protocol}, {http.MethodGet, versionPath, ""}, {http.MethodPost, signInPath, ""},
	} {
		a, err := p.ask(ctx, q.method, origin+q.path+q.query)
		if err != nil {
			r.State, r.Detail = failure(err)
			return r
		}
		r.Cloudflare = r.Cloudflare || a.cloudflare
		if r.classify(q.path, a) {
			return r
		}
	}
	return r
}

// classify takes what the server answered at path into r and reports whether that decided the state.
func (r *Result) classify(path string, a answer) bool {
	var said struct{ PublicKey, Version string }
	if a.status == http.StatusOK {
		_ = json.Unmarshal(a.body, &said) // what is no JSON says nothing
	}
	switch {
	case a.status >= http.StatusBadGateway && a.status <= http.StatusGatewayTimeout:
		r.State, r.Detail = Proxy, fmt.Sprintf("the proxy there answers %d and does not reach the server", a.status)
	case path == keyPath && publicKey.MatchString(said.PublicKey):
		r.ServerKey = said.PublicKey
	case path == keyPath:
		r.State, r.Detail = Other, "another program answers there"
	case path == versionPath:
		if v := strings.TrimPrefix(said.Version, "v"); release.MatchString(v) {
			r.Version = v
		}
	case a.status == http.StatusBadRequest && strings.HasPrefix(string(a.body), "missing Tailscale handshake header"):
		r.State = OK // the upgrade arrived, and the probe goes no further
	default:
		r.State, r.Detail = Upgrade, "the proxy there drops the upgrade that a device signs in with"
	}
	return r.State != ""
}

// noCertificate are the alerts that end the handshake where a proxy has no certificate for the name: that of Nginx Proxy
// Manager, that of Caddy, which sends it too while it waits for the certificate, and that of Cloudflare.
var noCertificate = []string{"tls: unrecognized name", "tls: internal error", "tls: handshake failure"}

// failure says what a request without an answer means.
func failure(err error) (State, string) {
	if dns, ok := errors.AsType[*net.DNSError](err); ok {
		if dns.IsNotFound {
			return DNS, "the name does not resolve"
		}
		return DNS, "the name could not be looked up"
	}
	if c, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return Certificate, "the certificate " + fault(c)
	}
	// crypto/tls keeps the type of an alert to itself.
	if op, ok := errors.AsType[*net.OpError](err); ok && op.Op == "remote error" && slices.Contains(noCertificate, op.Err.Error()) {
		return Certificate, "the server there shows no certificate for this name"
	}
	switch netguard.Failure(err) {
	case "address_refused":
		return Unreachable, "the name leads to an address that Darkpanel never connects to"
	case "connection_refused":
		return Unreachable, "the connection was refused"
	case "unreachable":
		return Unreachable, "the address cannot be reached"
	case "timeout":
		return Unreachable, "no answer in time"
	case "place_refused":
		return Unreachable, "this host itself refuses to open the connection"
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) {
		return Unreachable, "the connection was closed without an answer"
	}
	return Other, "another program answers there"
}

// fault says what is wrong with a certificate, to stand after "the certificate".
func fault(err *tls.CertificateVerificationError) string {
	if _, ok := errors.AsType[x509.HostnameError](err); ok {
		return "is for another name"
	}
	if c, ok := errors.AsType[x509.CertificateInvalidError](err); ok && c.Reason == x509.Expired {
		if time.Now().Before(c.Cert.NotBefore) {
			return "is not valid before " + c.Cert.NotBefore.UTC().Format(date)
		}
		return "expired on " + c.Cert.NotAfter.UTC().Format(date)
	}
	return "is not trusted"
}

func (p prober) look(ctx context.Context, name string) (addrs []netip.Addr, cloudflare bool, err error) {
	lookup, cancel := context.WithTimeout(ctx, lookTime)
	defer cancel()
	if addrs, err = p.resolver.LookupNetIP(lookup, "ip", absolute(name)); err != nil {
		return nil, false, fmt.Errorf("control: look up %s: %w", name, err)
	}
	for i, a := range addrs {
		addrs[i] = a.Unmap()
	}
	slices.SortFunc(addrs, netip.Addr.Compare)
	asking, cancel := context.WithTimeout(ctx, lookTime)
	defer cancel()
	a, _ := p.ask(asking, http.MethodGet, "http://"+name+"/") // without an answer there is nobody in front of the name
	return addrs, a.cloudflare, nil
}
