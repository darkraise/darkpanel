package control

import (
	"net/netip"
	"net/url"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/platform/tslocal"
)

// FuzzParseServer: what is accepted is a DNS name after https:// and, read again, stays what it is.
func FuzzParseServer(f *testing.F) {
	for _, s := range []string{"https://hs.example.com", "HTTPS://HS.example.com:8443/", "https://alice:x@hs.example.com", "https://[::1]:443",
		"https://hs.example.com:443?", "https://%68s.example.com", "https://hs.example.com\\@a.b", "http://hs.example.com", "https://login.tailscale.com"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		origin, err := ParseServer(s)
		if err != nil {
			return
		}
		u, err := url.Parse(origin)
		if err != nil || u.Scheme != "https" || u.Host != strings.TrimPrefix(origin, "https://") || strings.ContainsAny(u.Host, "/?#@ \\%") {
			t.Fatalf("ParseServer(%q) = %q, which is not scheme and host: %v", s, origin, err)
		}
		if _, err := netip.ParseAddr(u.Hostname()); err == nil {
			t.Fatalf("ParseServer(%q) = %q, an address", s, origin)
		}
		if again, err := ParseServer(origin); err != nil || again != origin {
			t.Fatalf("ParseServer(%q) = %q, and of that %q, %v", s, origin, again, err)
		}
		if stored := tslocal.ControlServer(&tslocal.Prefs{ControlURL: s}); stored != origin {
			t.Fatalf("ParseServer(%q) = %q, but a node that stores it names %q", s, origin, stored)
		}
	})
}

// FuzzProbeAnswer: whatever a server answers, a result holds no text of it but a public key and a release number.
func FuzzProbeAnswer(f *testing.F) {
	for _, body := range []string{`{"publicKey":"` + key + `"}`, `{"publicKey":"mkey:` + strings.Repeat("Z", 64) + `"}`, `{"version":"v0.29.9"}`, `{"version":"<script>"}`,
		"missing Tailscale handshake header", "Internal error", "", `{"publicKey":["mkey"]}`} {
		for _, path := range []string{keyPath, versionPath, signInPath} {
			f.Add(path, 200, body)
			f.Add(path, 400, body)
			f.Add(path, 503, body)
		}
	}
	f.Fuzz(func(t *testing.T, path string, status int, body string) {
		var r Result
		done := r.classify(path, answer{status: status, body: []byte(body)})
		if done == (r.State == "") {
			t.Fatalf("classify said done %v with the state %q", done, r.State)
		}
		if r.ServerKey != "" && !publicKey.MatchString(r.ServerKey) || r.Version != "" && !release.MatchString(r.Version) {
			t.Fatalf("a result holds the key %q and the version %q", r.ServerKey, r.Version)
		}
		if len(r.Detail) > 80 || len(body) > 8 && strings.Contains(r.Detail, body) {
			t.Fatalf("a result says %q", r.Detail)
		}
	})
}
