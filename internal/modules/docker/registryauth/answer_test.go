package registryauth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/url"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

func TestRegistryUnanswered(t *testing.T) {
	p := newRig(t).process()
	const untrusted = `Get "https://r.example/v2/": tls: failed to verify certificate: x509: certificate signed by unknown authority`
	for name, c := range map[string]struct {
		registry string
		err      error
		code     errcode.Code
		text     string
		logged   bool
	}{
		"no address": {"nope.invalid", &dockerapi.APIError{StatusCode: 500, Message: `Get "https://nope.invalid/v2/": dial tcp: lookup nope.invalid on 127.0.0.53:53: no such host`},
			errcode.DockerRegistryUnreachable, "no address was found for nope.invalid; check the name", false},
		"nothing answers": {"r.example:5000", &dockerapi.APIError{StatusCode: 500, Message: `Get "https://r.example:5000/v2/": dial tcp 192.0.2.7:5000: connect: connection refused`},
			errcode.DockerRegistryUnreachable, "nothing answered at r.example:5000", false},
		"the time is over": {"ghcr.io", fmt.Errorf("dockerapi: POST /auth: %w", context.DeadlineExceeded),
			errcode.DockerRegistryUnreachable, "nothing answered at ghcr.io", false},
		"a proxy": {"ghcr.io", &dockerapi.APIError{StatusCode: 500, Message: `Get "https://ghcr.io/v2/": Forbidden`},
			errcode.DockerRegistryUnreachable, "a proxy or firewall between this host and ghcr.io refused the request; check the proxy that Docker uses on this host", false},
		"a firewall's page": {Hub, &dockerapi.APIError{StatusCode: 403, Message: `Get "https://registry-1.docker.io/v2/": denied: <html>Access denied | the company firewall</html>`},
			errcode.DockerRegistryUnreachable, "a proxy or firewall between this host and Docker Hub refused the request; check the proxy that Docker uses on this host", false},
		"busy": {"r.example", &dockerapi.APIError{StatusCode: 500, Message: `login attempt to https://r.example/v2/ failed with status: 503 Service Unavailable`},
			errcode.DockerRegistryUnreachable, "r.example answers with HTTP 503; try again later", false},
		"rate limited": {Hub, &dockerapi.APIError{StatusCode: 429, Message: "toomanyrequests: You have reached your pull rate limit."},
			errcode.DockerRegistryUnreachable, "Docker Hub takes no more requests for now; try again later", false},
		"locked out": {Hub, &dockerapi.APIError{StatusCode: 429, Message: "toomanyrequests: too many failed login attempts for username or IP address"},
			errcode.DockerRegistryUnreachable, "Docker Hub has locked this user or this host's address out for some minutes after too many wrong sign-ins; try again later", false},
		"a certificate": {"r.example:5000", &dockerapi.APIError{StatusCode: 500, Message: untrusted},
			errcode.DockerRegistryUnreachable, "Docker does not trust the certificate of r.example:5000; put its CA certificate into /etc/docker/certs.d/r.example:5000/ca.crt on the host", false},
		"a certificate for Docker Hub": {Hub, &dockerapi.APIError{StatusCode: 500, Message: untrusted},
			errcode.DockerRegistryUnreachable, "Docker does not trust the certificate that it was shown for Docker Hub; if a proxy or firewall opens the connection, add its CA certificate to those of the host and restart Docker", false},
		"no TLS": {"r.example", &dockerapi.APIError{StatusCode: 500, Message: `Get "https://r.example/v2/": http: server gave HTTP response to HTTPS client`},
			errcode.DockerRegistryUnreachable, "r.example answers without TLS, which Docker takes only from a registry that insecure-registries in /etc/docker/daemon.json names", false},
		"no registry": {"example.com", &dockerapi.APIError{StatusCode: 500, Message: `login attempt to https://example.com/v2/ failed with status: 404 Not Found`},
			errcode.DockerRegistryInvalid, "example.com answered, but not as a container registry (HTTP 404)", false},
		"a sign-in it cannot read": {"r.example", &dockerapi.APIError{StatusCode: 500, Message: `login attempt to https://r.example/v2/ failed with status: 400 Bad Request`},
			errcode.DockerRegistryInvalid, "r.example answered the sign-in with HTTP 400; check the name, the user and the password", false},
		"the Engine's own failure": {"ghcr.io", &dockerapi.APIError{StatusCode: 500, Message: "mkdir /var/lib/docker/tmp/x: permission denied"},
			errcode.DockerRegistryUnreachable, "Docker could not ask ghcr.io; the agent's log has its answer", true},
	} {
		t.Run(name, func(t *testing.T) {
			p.log.Reset()
			e := p.Unanswered(c.registry, dockerapi.RegistryAuth{Username: "acme", Password: "s3cret"}, c.err)
			if e.Code != c.code || e.Detail != c.text || errors.Unwrap(e) != nil {
				t.Errorf("%s %q, want %s %q without a cause", e.Code, e.Detail, c.code, c.text)
			}
			if log := p.log.String(); (log != "") != c.logged {
				t.Errorf("log %q, want one: %t", log, c.logged)
			}
		})
	}
}

// What a registry says to a sign-in may repeat it, as it was sent or escaped as
// its answer is. The log gets the rest.
func TestRegistryUnansweredLogsNoSignIn(t *testing.T) {
	auth := dockerapi.RegistryAuth{Username: "acme bot", Password: `pä s/"w+d&<e%2f`, ServerAddress: "r.example"} //nolint:gosec // G101: made up
	logged := func(message string) string {
		return loggable(&dockerapi.APIError{StatusCode: 500, Message: message}, auth)
	}
	b64 := base64.StdEncoding.EncodeToString
	pair := auth.Username + ":" + auth.Password
	inJSON, err := json.Marshal(auth.Password)
	ok(t, err)
	for form, repeated := range map[string]string{
		"plain":                                 auth.Password,
		"with the user":                         pair,
		"quoted by Go":                          strings.Trim(fmt.Sprintf("%q", auth.Password), `"`),
		"in a query":                            url.QueryEscape(auth.Password),
		"in a path":                             url.PathEscape(auth.Password),
		"in a query with small digits":          "p%c3%a4+s%2f%22w%2bd%26%3ce%252f",
		"in an address whose slashes stay":      "p%C3%A4%20s/%22w%2Bd%26%3Ce%252f",
		"in JSON":                               strings.Trim(string(inJSON), `"`),
		"in JSON quoted by Go":                  strings.Trim(fmt.Sprintf("%q", inJSON), `"\`),
		"in JSON of ASCII with escaped slashes": `p\u00e4 s\/\"w+d&<e%2f`,
		"in HTML":                               html.EscapeString(auth.Password),
		"in HTML with names and hex":            "p&#xE4; s/&quot;w+d&#x26;&lt;e%2f",
		"of basic access":                       b64([]byte(pair)),
		"base64":                                b64([]byte(auth.Password)),
		"base64 for URLs":                       base64.RawURLEncoding.EncodeToString([]byte(pair)),
		"base64 in a query":                     url.QueryEscape(b64([]byte(auth.Password))),
		"user":                                  auth.Username,
		"user in a query":                       url.QueryEscape(auth.Username),
		"user in base64":                        b64([]byte(auth.Username)),
		"password in an address":                "https://r.example/token?password=" + auth.Password,
	} {
		got := logged("odd: <" + repeated + "> end")
		// The padding of base64 may stay.
		if rest := strings.NewReplacer("=", "", "%3D", "").Replace(got); !strings.Contains(rest, "odd: <[redacted]> end") && !strings.Contains(rest, "odd: <[address] end") {
			t.Errorf("%s: %q, want the rest of the answer", form, got)
		}
		for _, secret := range []string{repeated, "pä", "s/", "w+d", "bot"} {
			if strings.Contains(got, secret) {
				t.Errorf("%s: the log holds %q: %s", form, secret, got)
			}
		}
	}

	got := logged("first\nsecond\x1b[31m https://r.example/token?scope=x&key=abc third " + strings.Repeat("ü", 400) + "the end")
	want := "dockerapi: daemon answered 500: first second [31m [address] third "
	want += strings.Repeat("ü", maxLogged-len(want))
	if got != want {
		t.Errorf("log %q, want one line without the address and cut to %d characters: %q", got, maxLogged, want)
	}

	// Without a sign-in there is nothing to take out.
	if got := loggable(errors.New("odd: a:b"), dockerapi.RegistryAuth{}); got != "odd: a:b" {
		t.Errorf("log %q, want the answer as it is", got)
	}
}
