package listen

import (
	"net/netip"
	"reflect"
	"strings"
	"testing"
)

func TestParseSpecsDefaults(t *testing.T) {
	got, err := ParseSpecs(nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []Spec{{Kind: KindLoopback}, {Kind: KindTailscale}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseSpecs(nil) = %v, want %v", got, want)
	}
}

func TestParseSpecsValues(t *testing.T) {
	got, err := ParseSpecs([]string{
		"tailscale",
		"https://192.168.1.5:9443",
		"https://[2001:db8::5]:443",
		"http://127.0.0.2:8081",
		"http://[::1]:9090",
		"https://[::ffff:10.0.0.1]:8443",
		"http://192.168.1.5:8080",
		"http://[2001:db8::1]:8080",
		"tailscale",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []Spec{
		{Kind: KindTailscale},
		{Kind: KindHTTPS, Addr: netip.MustParseAddrPort("192.168.1.5:9443")},
		{Kind: KindHTTPS, Addr: netip.MustParseAddrPort("[2001:db8::5]:443")},
		{Kind: KindHTTP, Addr: netip.MustParseAddrPort("127.0.0.2:8081")},
		{Kind: KindHTTP, Addr: netip.MustParseAddrPort("[::1]:9090")},
		{Kind: KindHTTPS, Addr: netip.MustParseAddrPort("10.0.0.1:8443")},
		{Kind: KindHTTP, Addr: netip.MustParseAddrPort("192.168.1.5:8080")},
		{Kind: KindHTTP, Addr: netip.MustParseAddrPort("[2001:db8::1]:8080")},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseSpecs = %v, want %v", got, want)
	}
	var s []string
	for _, sp := range got {
		s = append(s, sp.String())
	}
	if joined := strings.Join(s, " "); joined != "tailscale https://192.168.1.5:9443 https://[2001:db8::5]:443 http://127.0.0.2:8081 http://[::1]:9090 https://10.0.0.1:8443 http://192.168.1.5:8080 http://[2001:db8::1]:8080" {
		t.Fatalf("String() = %q", joined)
	}
}

func TestParseSpecsRefuses(t *testing.T) {
	cases := []struct {
		value, msg string
	}{
		{"http://localhost:8080", "is not loopback, tailscale, https://<ip>:<port> or http://<ip>:<port>"},
		{"https://example.com:443", "is not loopback, tailscale, https://<ip>:<port> or http://<ip>:<port>"},
		{"https://192.168.1.5", "is not loopback, tailscale, https://<ip>:<port> or http://<ip>:<port>"},
		{"https://192.168.1.5:8443/", "is not loopback, tailscale, https://<ip>:<port> or http://<ip>:<port>"},
		{"tcp://127.0.0.1:80", "is not loopback, tailscale, https://<ip>:<port> or http://<ip>:<port>"},
		{"", "is not loopback, tailscale, https://<ip>:<port> or http://<ip>:<port>"},
		{"https://192.168.1.5:0", "needs a port between 1 and 65535"},
		{"https://0.0.0.0:8443", "must be a specific address"},
		{"https://[::]:8443", "must be a specific address"},
		{"https://224.0.0.1:8443", "must be a specific address"},
		{"https://[fe80::1%eth0]:8443", "must not carry a zone"},
		{"http://0.0.0.0:8080", "must be a specific address"},
		{"http://[::]:8080", "must be a specific address"},
		{"http://224.0.0.1:8080", "must be a specific address"},
	}
	for _, c := range cases {
		_, err := ParseSpecs([]string{c.value})
		if err == nil || !strings.Contains(err.Error(), c.msg) {
			t.Errorf("ParseSpecs(%q) error = %v, want it to contain %q", c.value, err, c.msg)
		}
	}
}

func TestParseSpecsRefusesSchemeConflict(t *testing.T) {
	for _, values := range [][]string{
		{"loopback", "https://127.0.0.1:8080"},
		{"http://127.0.0.1:9000", "https://127.0.0.1:9000"},
	} {
		_, err := ParseSpecs(values)
		if err == nil || !strings.Contains(err.Error(), "is listed as both HTTP and HTTPS") {
			t.Errorf("ParseSpecs(%q) error = %v, want a scheme conflict", values, err)
		}
	}
}

func TestEndpoints(t *testing.T) {
	specs := []Spec{
		{Kind: KindTailscale},
		{Kind: KindLoopback},
		{Kind: KindHTTPS, Addr: netip.MustParseAddrPort("100.64.0.7:8443")},
		{Kind: KindHTTPS, Addr: netip.MustParseAddrPort("192.168.1.5:9443")},
		{Kind: KindHTTP, Addr: netip.MustParseAddrPort("127.0.0.1:8080")},
	}
	ts := []netip.Addr{netip.MustParseAddr("fd7a:115c:a1e0::7"), netip.MustParseAddr("100.64.0.7")}
	got := Endpoints(specs, ts)
	want := []Endpoint{
		{Addr: netip.MustParseAddrPort("100.64.0.7:8443"), TLS: true, FreeBind: true, Retry: true},
		{Addr: netip.MustParseAddrPort("127.0.0.1:8080")},
		{Addr: netip.MustParseAddrPort("192.168.1.5:9443"), TLS: true, Retry: true},
		{Addr: netip.MustParseAddrPort("[::1]:8080"), Optional: true},
		{Addr: netip.MustParseAddrPort("[fd7a:115c:a1e0::7]:8443"), TLS: true, FreeBind: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Endpoints = %v,\nwant %v", got, want)
	}
	if u := got[4].URL(); u != "https://[fd7a:115c:a1e0::7]:8443" {
		t.Fatalf("URL() = %q", u)
	}
	if u := got[1].URL(); u != "http://127.0.0.1:8080" {
		t.Fatalf("URL() = %q", u)
	}
}

// TestEndpointsAListedIPv6LoopbackIsOptional: the installer lists it for
// another web port, and a host may lose IPv6 later.
func TestEndpointsAListedIPv6LoopbackIsOptional(t *testing.T) {
	specs, err := ParseSpecs([]string{"http://127.0.0.1:18080", "http://[::1]:18080"})
	if err != nil {
		t.Fatal(err)
	}
	want := []Endpoint{
		{Addr: netip.MustParseAddrPort("127.0.0.1:18080")},
		{Addr: netip.MustParseAddrPort("[::1]:18080"), Optional: true},
	}
	if got := Endpoints(specs, nil); !reflect.DeepEqual(got, want) {
		t.Fatalf("Endpoints = %v, want %v", got, want)
	}
}

// TestEndpointsRetryAndTLSMerge: an explicit non-loopback listener is Retry,
// the defaults and an explicit loopback one are not, and a plain listing of
// a Tailscale address never strips its TLS (spec A21, A22).
func TestEndpointsRetryAndTLSMerge(t *testing.T) {
	specs, err := ParseSpecs([]string{"loopback", "tailscale", "http://127.0.0.2:8081",
		"http://203.0.113.7:8080", "https://[2001:db8::7]:9443", "http://100.64.0.7:8443"})
	if err != nil {
		t.Fatal(err)
	}
	got := Endpoints(specs, []netip.Addr{netip.MustParseAddr("100.64.0.7")})
	want := []Endpoint{
		{Addr: netip.MustParseAddrPort("100.64.0.7:8443"), TLS: true, FreeBind: true, Retry: true},
		{Addr: netip.MustParseAddrPort("127.0.0.1:8080")},
		{Addr: netip.MustParseAddrPort("127.0.0.2:8081")},
		{Addr: netip.MustParseAddrPort("203.0.113.7:8080"), Retry: true},
		{Addr: netip.MustParseAddrPort("[::1]:8080"), Optional: true},
		{Addr: netip.MustParseAddrPort("[2001:db8::7]:9443"), TLS: true, Retry: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Endpoints = %v,\nwant %v", got, want)
	}
	// The listing order must not matter for the TLS merge.
	rev, err := ParseSpecs([]string{"http://100.64.0.7:8443", "tailscale"})
	if err != nil {
		t.Fatal(err)
	}
	if e := Endpoints(rev, []netip.Addr{netip.MustParseAddr("100.64.0.7")}); len(e) != 1 || !e[0].TLS {
		t.Fatalf("Endpoints = %v, want the Tailscale address kept on TLS", e)
	}
}

func TestEndpointsWithoutTailscaleAddresses(t *testing.T) {
	got := Endpoints([]Spec{{Kind: KindLoopback}, {Kind: KindTailscale}}, nil)
	want := []Endpoint{
		{Addr: netip.MustParseAddrPort("127.0.0.1:8080")},
		{Addr: netip.MustParseAddrPort("[::1]:8080"), Optional: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Endpoints = %v, want %v", got, want)
	}
	if HasTailscale([]Spec{{Kind: KindLoopback}}) || !HasTailscale([]Spec{{Kind: KindTailscale}}) {
		t.Fatal("HasTailscale is wrong")
	}
}
