package dockerapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestRegistryAuthSent(t *testing.T) {
	auth := RegistryAuth{Username: "acme-bot", Password: `pa"ss>wörd`, ServerAddress: "ghcr.io"} //nolint:gosec // G101: made up
	want := map[string]string{"username": auth.Username, "password": auth.Password, "serveraddress": auth.ServerAddress}
	sent := map[string]http.Header{}
	var body map[string]string
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1.49/auth", func(w http.ResponseWriter, r *http.Request) {
		sent["auth"], body = r.Header, nil
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		_, _ = io.WriteString(w, `{"IdentityToken":"t0ken","Status":"Login Succeeded"}`)
	})
	mux.HandleFunc("POST /v1.49/images/create", func(_ http.ResponseWriter, r *http.Request) { sent["pull"] = r.Header })
	mux.HandleFunc("GET /v1.49/distribution/", func(w http.ResponseWriter, r *http.Request) {
		sent["inspect"] = r.Header
		_, _ = io.WriteString(w, `{"Descriptor":{"digest":"sha256:feed"}}`)
	})
	c := newFakeDaemon(t, "1.49", mux)
	ctx := t.Context()

	for _, a := range []RegistryAuth{auth, {}} {
		s, err := c.PullImage(ctx, "ghcr.io/acme/app:1", a)
		if err != nil {
			t.Fatal(err)
		}
		_ = s.Close()
		if _, err := c.DistributionInspect(ctx, "ghcr.io/acme/app:1", a); err != nil {
			t.Fatal(err)
		}
		for _, call := range []string{"pull", "inspect"} {
			values, ok := sent[call]["X-Registry-Auth"]
			if a == (RegistryAuth{}) {
				if ok {
					t.Errorf("%s without a sign-in sent X-Registry-Auth %q", call, values)
				}
				continue
			}
			var got map[string]string
			raw, err := base64.URLEncoding.DecodeString(strings.Join(values, ""))
			if err == nil {
				err = json.Unmarshal(raw, &got)
			}
			if err != nil || fmt.Sprint(got) != fmt.Sprint(want) {
				t.Errorf("%s sent the sign-in %v (%v), want %v", call, got, err, want)
			}
		}
	}

	if err := c.CheckAuth(ctx, auth); err != nil || fmt.Sprint(body) != fmt.Sprint(want) {
		t.Errorf("CheckAuth = %v with the body %v, want none and %v", err, body, want)
	}
	if v, ok := sent["auth"]["X-Registry-Auth"]; ok {
		t.Errorf("CheckAuth sent X-Registry-Auth %q beside its body", v)
	}
	for _, format := range []string{"%v", "%+v", "%s"} {
		if got := fmt.Sprintf(format, auth); got != "[redacted]" {
			t.Errorf("a sign-in printed with %s reads %q", format, got)
		}
	}
}

func TestRegistryCheckAuthFailure(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1.49/auth", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"message":"Get \"https://ghcr.io/v2/\": denied: denied"}`)
	})
	err := newFakeDaemon(t, "1.49", mux).CheckAuth(t.Context(), RegistryAuth{Username: "acme", Password: "wrong", ServerAddress: "ghcr.io"})
	var ae *APIError
	if !errors.As(err, &ae) || ae.StatusCode != 500 {
		t.Fatalf("CheckAuth = %v, want the daemon's 500", err)
	}
	if got, _ := ClassifyRegistry(err); got != AnswerRefused {
		t.Errorf("class %q, want refused", got)
	}
}

// nginx401 is what nginx says to a wrong password.
const nginx401 = "<html>\r\n<head><title>401 Authorization Required</title></head>\r\n<body>\r\n" +
	"<center><h1>401 Authorization Required</h1></center>\r\n<hr><center>nginx/1.26.3</center>\r\n</body>\r\n</html>\r\n"

// The answers that the Engines 25.0.0, 28.1.1 and 29.9.1 gave, each with both
// image stores, about stand-in registries (TestDockerLiveRegistry), those of
// real registries and proxies, and some made up as near misses. R is the
// address of a registry. An answer with two statuses had the first from Engine
// 29 and the second from the older ones.
var registryAnswers = []struct {
	statuses []int
	text     string
	want     RegistryAnswer
	http     int
}{
	// A sign-in that the registry does not take, asked about at /auth.
	{[]int{500}, `login attempt to http://R/v2/ failed with status: 401 Unauthorized`, AnswerRefused, 0},
	{[]int{401, 500}, `Get "http://R/v2/": unauthorized: incorrect username or password`, AnswerRefused, 0},
	{[]int{500}, `Get "http://R/v2/": unknown: Authentication failed for user acme`, AnswerRefused, 0},
	{[]int{403, 500}, `Get "https://ghcr.io/v2/": denied: denied`, AnswerRefused, 0},
	{[]int{401, 500}, `Get "https://registry-1.docker.io/v2/": unauthorized: incorrect username or password`, AnswerRefused, 0},
	{[]int{401, 500}, `Get "https://quay.io/v2/auth?account=x": unauthorized: Invalid Username or Password`, AnswerRefused, 0},
	{[]int{401, 500}, `Get "https://gitlab.com/v2/": unauthorized: HTTP Basic: Access denied. If a password was provided for Git authentication, the password was incorrect`, AnswerRefused, 0},
	{[]int{401, 500}, `Get "https://gcr.io/v2/": unauthorized: authentication failed`, AnswerRefused, 0},
	{[]int{403, 500}, `Get "https://public.ecr.aws/v2/": denied: Not Authorized`, AnswerRefused, 0},
	{[]int{403, 500}, "Get \"https://cgr.dev/v2/\": denied: {\"errors\":[{\"code\":\"FORBIDDEN\",\"message\":\"Forbidden\"}]}\n", AnswerRefused, 0},
	{[]int{401}, `Get "http://R/v2/": unknown: sign in first`, AnswerRefused, 0},
	{[]int{403}, `Get "http://R/v2/": unknown: this account is closed`, AnswerRefused, 0},
	{[]int{500}, `Get "http://R/v2/": unknown: Not Authorized`, AnswerRefused, 0},
	{[]int{500}, "Get \"http://R/v2/\": errors:\ndenied: requested access to the resource is denied\nunauthorized: authentication required\n", AnswerRefused, 0},
	{[]int{500}, `Get "http://R/v2/": error parsing HTTP 403 response body: no error details found in HTTP response body: "{\"message\":\"Access denied\"}"`, AnswerRefused, 0},

	// Images that the account, or somebody without one, may not read.
	{[]int{500}, `Head "http://R/v2/acme/app/manifests/1": no basic auth credentials`, AnswerRefused, 0},
	{[]int{401, 500}, `unauthorized`, AnswerRefused, 0},
	{[]int{403, 500}, `denied`, AnswerRefused, 0},
	{[]int{403}, "errors:\ndenied: requested access to the resource is denied\nunauthorized: authentication required\n", AnswerRefused, 0},
	{[]int{403}, "errors:\ndenied: requested access to the resource is denied\ndenied\n", AnswerRefused, 0},
	{[]int{401, 500}, `Head "http://R/v2/acme/app/manifests/1": unauthorized: incorrect username or password`, AnswerRefused, 0},
	{[]int{500}, `Head "http://R/v2/acme/app/manifests/1": unknown: Authentication failed for user acme`, AnswerRefused, 0},
	{[]int{500}, `Get "https://acme.jfrog.io/v2/acme/app/manifests/1": unknown: Authentication is required`, AnswerRefused, 0},
	{[]int{403, 500}, `Head "https://ghcr.io/v2/acme/app/manifests/1": denied`, AnswerRefused, 0},
	{[]int{403, 500}, `Head "https://registry.gitlab.com/v2/acme/app/manifests/1": denied: access forbidden`, AnswerRefused, 0},
	{[]int{404}, `pull access denied for R/acme/app, repository does not exist or may require 'docker login'`, AnswerRefused, 0},
	{[]int{404}, `pull access denied for R/acme/app, repository does not exist or may require 'docker login': denied: requested access to the resource is denied`, AnswerRefused, 0},
	{[]int{500}, `failed to resolve reference "R/acme/app:1": pull access denied, repository does not exist or may require authorization: authorization failed: no basic auth credentials`, AnswerRefused, 0},
	{[]int{500}, `failed to resolve reference "R/acme/app:1": unexpected status from HEAD request to http://R/v2/acme/app/manifests/1: 401 Unauthorized`, AnswerRefused, 0},
	{[]int{500}, `failed to resolve reference "R/acme/app:1": unexpected status from HEAD request to http://R/v2/acme/app/manifests/1: 403 Forbidden`, AnswerRefused, 0},
	{[]int{500}, `unknown: failed to resolve reference "R/acme/app:1": unexpected status from HEAD request to http://R/v2/acme/app/manifests/1: 403 Forbidden`, AnswerRefused, 0},
	{[]int{500}, `failed to resolve reference "R/acme/app:1": failed to authorize: failed to fetch oauth token: unexpected status from GET request to http://R/token?scope=repository%3Aacme%2Fapp%3Apull&service=r: 401 Unauthorized`, AnswerRefused, 0},
	{[]int{500}, `failed to resolve reference "R/acme/app:1": failed to authorize: failed to fetch oauth token: unexpected status from POST request to http://R/token: 403 Forbidden`, AnswerRefused, 0},
	{[]int{401, 500}, `error from registry: incorrect username or password`, AnswerRefused, 0},
	{[]int{500}, `error from registry: Authentication failed for user acme`, AnswerRefused, 0},
	{[]int{500}, "error from registry: denied\ndenied", AnswerRefused, 0},
	{[]int{403, 500}, `error from registry: access forbidden`, AnswerRefused, 0},
	{[]int{500}, `authentication required - incorrect username or password`, AnswerRefused, 0},
	{[]int{500}, `failed to resolve reference "R/acme/app:1": authorization failed: the token has expired`, AnswerRefused, 0},
	{[]int{500}, `error parsing HTTP 403 response body: no error details found in HTTP response body: "{\"message\":\"Access denied\"}"`, AnswerRefused, 0},
	{[]int{500}, `error parsing HTTP 401 response body: unexpected end of JSON input: ""`, AnswerRefused, 0},
	{[]int{500}, `Head "http://R/v2/acme/app/manifests/1": error parsing HTTP 403 response body: no error details found in HTTP response body: "{\"message\":\"Access denied\"}"`, AnswerRefused, 0},
	{[]int{500}, `error pulling image configuration: download failed after attempts=1: denied: requested access to the resource is denied`, AnswerRefused, 0},
	// The server in front of a registry looks at the password itself, or puts a
	// page in the place of each 401: nginx, Apache.
	{[]int{401, 500}, "unauthorized: " + nginx401, AnswerRefused, 0},
	{[]int{401, 500}, "unauthorized: <!DOCTYPE HTML PUBLIC \"-//IETF//DTD HTML 2.0//EN\">\n<html><head>\n<title>401 Unauthorized</title>\n</head><body>\n<h1>Unauthorized</h1>\n</body></html>\n", AnswerRefused, 0},
	{[]int{403}, "errors:\ndenied: requested access to the resource is denied\nunauthorized: " + nginx401 + "\n", AnswerRefused, 0},

	// A proxy or a firewall between the Engine and the registry.
	{[]int{500}, `Get "https://ghcr.io/v2/": Forbidden`, AnswerBlocked, 0},
	{[]int{500}, `Get "https://ghcr.io/v2/": forbidden`, AnswerBlocked, 0},
	{[]int{500}, `Get "https://ghcr.io/v2/": Proxy Authentication Required`, AnswerBlocked, 0},
	{[]int{500}, `Get "https://ghcr.io/v2/": Unauthorized`, AnswerBlocked, 0},
	{[]int{500}, `Get "https://ghcr.io/v2/": Bad Gateway`, AnswerBlocked, 0},
	{[]int{500}, `Head "https://ghcr.io/v2/acme/app/manifests/1": Access Denied`, AnswerBlocked, 0},
	{[]int{500}, `failed to resolve reference "ghcr.io/acme/app:1": failed to do request: Head "https://ghcr.io/v2/acme/app/manifests/1": Access Denied`, AnswerBlocked, 0},
	{[]int{500}, `Get "https://ghcr.io/v2/": Access Denied (policy_denied)`, AnswerBlocked, 0},
	{[]int{500}, `Get "https://ghcr.io/v2/": Forbidden by policy.`, AnswerBlocked, 0},
	{[]int{500}, `Get "https://ghcr.io/v2/": Blocked, category 12`, AnswerBlocked, 0},
	{[]int{500}, `Get "https://quay.io/v2/": Get "https://quay.io/v2/auth?account=acme": access denied`, AnswerBlocked, 0},
	{[]int{500}, "failed to do request: Head \"https://mirror.example/v2/acme/app/manifests/1\": access denied\nfailed to do request: Head \"https://ghcr.io/v2/acme/app/manifests/1\": access denied", AnswerBlocked, 0},
	{[]int{500}, `Get "https://ghcr.io/v2/": access denied`, AnswerBlocked, 0},
	{[]int{500}, `Get "https://ghcr.io/v2/": denied by policy`, AnswerBlocked, 0},
	{[]int{500}, `Get "https://ghcr.io/v2/": Host forbidden, see https://proxy.example/why?x=1`, AnswerBlocked, 0},
	{[]int{500}, `Get "https://ghcr.io/v2/": Proxy Error ( Forefront TMG denied the specified Uniform Resource Locator (URL).  )`, AnswerBlocked, 0},
	{[]int{500}, `Get "https://ghcr.io/v2/": `, AnswerBlocked, 0},
	{[]int{500}, `Get "https://ghcr.io/v2/": unknown status code`, AnswerBlocked, 0},
	{[]int{500}, `Get "https://ghcr.io/v2/": remote error: tls: access denied`, AnswerBlocked, 0},
	{[]int{500}, `failed to resolve reference "ghcr.io/acme/app:1": failed to do request: Head "https://ghcr.io/v2/acme/app/manifests/1": remote error: tls: access denied`, AnswerBlocked, 0},
	{[]int{500}, `failed to copy: httpReadSeeker: failed open: failed to do request: Get "https://cdn.example/blob": Access Denied (policy_denied)`, AnswerBlocked, 0},
	{[]int{500}, `error pulling image configuration: download failed after attempts=6: Access Denied (policy_denied)`, AnswerBlocked, 0},
	{[]int{500}, `error pulling image configuration: download failed after attempts=6: Forbidden`, AnswerBlocked, 0},
	{[]int{500}, `error pulling image configuration: download failed after attempts=6: remote error: tls: access denied`, AnswerBlocked, 0},
	{[]int{500}, `failed to copy: remote error: tls: access denied`, AnswerBlocked, 0},
	{[]int{500}, `Get "https://ghcr.io/v2/": proxyconnect tcp: dial tcp 10.0.0.1:3128: connect: connection refused`, AnswerBlocked, 0},
	{[]int{403, 500}, `Get "http://R/v2/": denied: <html>Access denied | the company firewall</html>`, AnswerBlocked, 0},
	{[]int{401}, `Get "http://R/v2/": unauthorized: <!DOCTYPE html><title>Sign in</title>`, AnswerBlocked, 0},
	{[]int{403, 500}, "denied: <html>\r\n<head><title>403 Forbidden</title></head>\r\n</html>", AnswerBlocked, 0},
	{[]int{404}, "pull access denied for R/acme/app, repository does not exist or may require 'docker login': denied: <html>\r\n<head><title>403 Forbidden</title></head>\r\n</html>", AnswerBlocked, 0},
	{[]int{500}, `error parsing HTTP 403 response body: invalid character '<' looking for beginning of value: "<html>Blocked</html>"`, AnswerBlocked, 0},
	{[]int{500}, `login attempt to http://R/v2/ failed with status: 403 Forbidden`, AnswerBlocked, 0},
	{[]int{500}, `login attempt to http://R/v2/ failed with status: 407 Proxy Authentication Required`, AnswerBlocked, 0},
	{[]int{500}, `login attempt to http://R/v2/ failed with status: 407 Sign in to the proxy`, AnswerBlocked, 0},
	{[]int{500}, `failed to resolve reference "R/acme/app:1": unexpected status from HEAD request to http://R/v2/acme/app/manifests/1: 407 Proxy Authentication Required`, AnswerBlocked, 0},

	{[]int{429, 500}, `Get "http://R/v2/": toomanyrequests: too many failed login attempts for username or IP address`, AnswerLockedOut, 0},
	{[]int{429, 500}, `Head "http://R/v2/acme/app/manifests/1": toomanyrequests: too many failed login attempts for username or IP address`, AnswerLockedOut, 0},
	{[]int{500}, `error from registry: too many failed login attempts for username or IP address`, AnswerLockedOut, 0},

	{[]int{429}, ``, AnswerRateLimited, 0},
	{[]int{500}, `login attempt to http://R/v2/ failed with status: 429 Too Many Requests`, AnswerRateLimited, 0},
	{[]int{500}, `failed to resolve reference "R/acme/app:1": failed to authorize: failed to fetch oauth token: unexpected status from POST request to http://R/token: 429 Too Many Requests`, AnswerRateLimited, 0},
	{[]int{429, 500}, `toomanyrequests: You have reached your pull rate limit. You may increase the limit by authenticating and upgrading`, AnswerRateLimited, 0},
	{[]int{429, 500}, `Head "https://ghcr.io/v2/acme/app/manifests/1": toomanyrequests: retry-after: 1.2ms, allowed: 44000/minute`, AnswerRateLimited, 0},
	{[]int{500}, `error from registry: You have reached your unauthenticated pull rate limit. https://www.docker.com/increase-rate-limit`, AnswerRateLimited, 0},

	{[]int{500}, `login attempt to http://R/v2/ failed with status: 503 Service Unavailable`, AnswerBusy, 503},
	{[]int{500}, `login attempt to http://R/v2/ failed with status: 502 Bad Gateway`, AnswerBusy, 502},
	{[]int{500}, `received unexpected HTTP status: 503 Service Unavailable`, AnswerBusy, 503},
	{[]int{500}, `Get "http://R/v2/": received unexpected HTTP status: 503 Service Unavailable`, AnswerBusy, 503},
	{[]int{500}, `unknown: failed to resolve reference "R/acme/app:1": unexpected status from HEAD request to http://R/v2/acme/app/manifests/1: 503 Service Unavailable`, AnswerBusy, 503},
	{[]int{500}, `failed to resolve reference "R/acme/app:1": failed to authorize: failed to fetch oauth token: unexpected status from POST request to http://R/token: 500 Internal Server Error`, AnswerBusy, 500},

	{[]int{500}, `Get "https://127.0.0.1:8080/v2/": http: server gave HTTP response to HTTPS client`, AnswerPlainHTTP, 0},
	{[]int{500}, `Get "https://self-signed.example/v2/": tls: failed to verify certificate: x509: certificate signed by unknown authority`, AnswerCertificate, 0},
	{[]int{500}, `Get "https://old.example/v2/": x509: certificate has expired or is not yet valid`, AnswerCertificate, 0},
	{[]int{500}, `Get "https://old.example/v2/": tls: failed to verify certificate: not trusted`, AnswerCertificate, 0},
	{[]int{500}, `Get "https://ghcr.io/v2/": tls: failed to verify certificate: x509: certificate is valid for denied.example, not ghcr.io`, AnswerCertificate, 0},
	{[]int{500}, `error pulling image configuration: download failed after attempts=6: x509: certificate signed by unknown authority`, AnswerCertificate, 0},
	{[]int{500}, `Get "https://nope.invalid/v2/": dial tcp: lookup nope.invalid on 127.0.0.53:53: no such host`, AnswerNoAddress, 0},
	{[]int{500}, `Get "https://forbidden.invalid/v2/": dial tcp: lookup forbidden.invalid on 127.0.0.53:53: no such host`, AnswerNoAddress, 0},
	{[]int{500}, `Get "https://ghcr.io/v2/": dial tcp: lookup ghcr.io on 127.0.0.53:53: server misbehaving`, AnswerNoAddress, 0},
	{[]int{500}, `Get "http://R/v2/": Get "https://auth.invalid/token?account=acme": dial tcp: lookup auth.invalid on 127.0.0.53:53: no such host`, AnswerNoAddress, 0},
	{[]int{500}, `Get "https://ghcr.io/v2/": dial tcp: lookup ghcr.io: Temporary failure in name resolution`, AnswerNoAddress, 0},
	{[]int{500}, `Get "https://127.0.0.1:1/v2/": dial tcp 127.0.0.1:1: connect: connection refused`, AnswerNoConnection, 0},
	{[]int{500}, `Get "https://10.0.0.9/v2/": dial tcp 10.0.0.9:443: connect: no route to host`, AnswerNoConnection, 0},
	{[]int{500}, `Get "https://10.0.0.9/v2/": connect: connection refused`, AnswerNoConnection, 0},
	{[]int{500}, `Get "https://ghcr.io/v2/": read tcp 10.0.0.2:4312->140.82.121.33:443: read: connection reset by peer`, AnswerNoConnection, 0},
	{[]int{500}, `Get "https://codeberg.org/v2/": unexpected EOF`, AnswerNoConnection, 0},
	{[]int{500}, `Get "https://codeberg.org/v2/": EOF`, AnswerNoConnection, 0},
	{[]int{500}, `Get "https://slow.example/v2/": net/http: request canceled while waiting for connection (Client.Timeout exceeded while awaiting headers)`, AnswerNoConnection, 0},
	{[]int{500}, `Get "https://slow.example/v2/": context deadline exceeded`, AnswerNoConnection, 0},

	{[]int{500}, `login attempt to https://example.com/v2/ failed with status: 404 Not Found`, AnswerNotRegistry, 404},
	{[]int{500}, `login attempt to https://1234.dkr.ecr.eu-central-1.amazonaws.com/v2/ failed with status: 400 Bad Request`, AnswerNotRegistry, 400},

	{[]int{404, 500}, `manifest unknown`, AnswerNotFound, 0},
	{[]int{404}, `no such image`, AnswerNotFound, 0},
	{[]int{404, 500}, `name unknown: repository name not known to registry`, AnswerNotFound, 0},
	{[]int{500}, `repository R/nope/app does not exist`, AnswerNotFound, 0},
	{[]int{404, 500}, `failed to resolve reference "R/nope/app:1": R/nope/app:1: not found`, AnswerNotFound, 0},
	{[]int{404}, `failed to resolve reference "docker.io/acme/unauthorized:1": docker.io/acme/unauthorized:1: not found`, AnswerNotFound, 0},
	{[]int{404}, `failed to resolve reference "ghcr.io/denied/forbidden:1": ghcr.io/denied/forbidden:1: not found`, AnswerNotFound, 0},

	// The host has no room for the image, or another platform than it.
	{[]int{500}, `write /var/lib/docker/tmp/x: no space left on device`, AnswerNoSpace, 0},
	{[]int{500}, `failed to register layer: write /usr/lib/x86_64-linux-gnu/libLLVM.so: no space left on device`, AnswerNoSpace, 0},
	{[]int{500}, `error pulling image configuration: download failed after attempts=6: write /var/lib/docker/tmp/GetImageBlob1: no space left on device`, AnswerNoSpace, 0},
	{[]int{500}, `failed to copy: failed to send write: write /var/lib/containerd/io.containerd.content.v1.content/ingest/1/data: no space left on device: unknown`, AnswerNoSpace, 0},
	{[]int{500}, `failed to prepare extraction snapshot "extract-1 sha256:2": disk quota exceeded`, AnswerNoSpace, 0},
	{[]int{404, 500}, `no matching manifest for linux/arm64/v8 in the manifest list entries`, AnswerNoPlatform, 0},
	{[]int{404, 500}, `no matching manifest for linux/arm64/v8 in the manifest list entries: no match for platform in manifest: not found`, AnswerNoPlatform, 0},
	{[]int{404}, `image with reference R/acme/app:1 was found but does not provide the specified platform (linux/arm64)`, AnswerNoPlatform, 0},
	{[]int{500}, `image operating system "windows" cannot be used on this platform: operating system is not supported`, AnswerNoPlatform, 0},

	// The Engine's own failures.
	{[]int{500}, `mkdir /var/lib/docker/tmp/x: permission denied`, AnswerOther, 0},
	{[]int{500}, `mkdir /var/lib/docker/overlay2/x: read-only file system`, AnswerOther, 0},
	{[]int{500}, `failed to register layer: error creating overlay mount to /var/lib/docker/overlay2/x/merged: too many levels of symbolic links`, AnswerOther, 0},
	{[]int{500}, `unexpected commit digest sha256:1, expected sha256:2: failed precondition`, AnswerOther, 0},
	{[]int{500}, `open /var/lib/docker/image/overlay2/repositories.json: too many open files`, AnswerOther, 0},
	{[]int{500}, `unexpected key in "acme: denied by root"`, AnswerOther, 0},
	{[]int{403}, `authorization denied by plugin acme: not on this host`, AnswerOther, 0},
	{[]int{500}, `Get "https://registry.example.com/v2/": remote error: tls: certificate required`, AnswerOther, 0},
	{[]int{500}, ``, AnswerOther, 0},
}

func TestRegistryClassify(t *testing.T) {
	for _, c := range registryAnswers {
		text := strings.ReplaceAll(c.text, "R/", "127.0.0.1:5000/")
		for _, status := range c.statuses {
			errs := []error{&APIError{StatusCode: status, Message: text}, fmt.Errorf("denied: %w", &APIError{StatusCode: status, Message: text})}
			if status < 500 {
				errs = append(errs, &RegistryError{Status: status, Message: text})
			} else if text != "" {
				errs = append(errs, PullMessage{Error: text}.Err(), PullMessage{ErrorDetail: &ErrorDetail{Message: text}}.Err())
			}
			for _, err := range errs {
				if got, code := ClassifyRegistry(err); got != c.want || code != c.http {
					t.Errorf("%d %q as %T = %q, %d; want %q, %d", status, text, err, got, code, c.want, c.http)
				}
			}
		}
	}
}

// Only what the Engine answers is read: the text of a failure to reach the
// Engine itself is about its socket.
func TestRegistryClassifyWithoutAnswer(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Nanosecond)
	defer cancel()
	<-ctx.Done()
	for _, c := range []struct {
		err  error
		want RegistryAnswer
	}{
		{fmt.Errorf("dockerapi: POST /auth: %w", ctx.Err()), AnswerNoConnection},
		{fmt.Errorf("%w: dial unix /var/run/docker.sock: connect: connection refused", ErrUnavailable), AnswerOther},
		{fmt.Errorf("dockerapi: POST /auth: %w", context.Canceled), AnswerOther},
		{errors.New("denied"), AnswerOther},
	} {
		if got, code := ClassifyRegistry(c.err); got != c.want || code != 0 {
			t.Errorf("%v = %q, %d; want %q", c.err, got, code, c.want)
		}
	}
}

func TestRegistryDenied(t *testing.T) {
	const daemon = "Error response from daemon: "
	counts := []string{
		// Compose 5.6.0 in front of the six daemons.
		daemon + `Head "http://R/v2/acme/app/manifests/1": no basic auth credentials`,
		daemon + `unauthorized`,
		daemon + `denied`,
		daemon + `pull access denied for R/acme/app, repository does not exist or may require 'docker login'`,
		daemon + `pull access denied for R/acme/app, repository does not exist or may require 'docker login': denied: requested access to the resource is denied`,
		daemon + `Head "http://R/v2/acme/app/manifests/1": unauthorized: incorrect username or password`,
		daemon + `Head "http://R/v2/acme/app/manifests/1": unknown: Authentication failed for user acme`,
		daemon + `Head "http://R/v2/acme/app/manifests/1": toomanyrequests: too many failed login attempts for username or IP address`,
		daemon + `failed to resolve reference "R/acme/app:1": pull access denied, repository does not exist or may require authorization: authorization failed: no basic auth credentials`,
		daemon + `failed to resolve reference "R/acme/app:1": unexpected status from HEAD request to http://R/v2/acme/app/manifests/1: 401 Unauthorized`,
		daemon + `unknown: failed to resolve reference "R/acme/app:1": unexpected status from HEAD request to http://R/v2/acme/app/manifests/1: 403 Forbidden`,
		daemon + `failed to resolve reference "R/acme/app:1": failed to authorize: failed to fetch oauth token: unexpected status from GET request to http://R/token?scope=repository%3Aacme%2Fapp%3Apull&service=r: 401 Unauthorized`,
		daemon + `error from registry: incorrect username or password`,
		daemon + `error from registry: Authentication failed for user acme`,
		daemon + `error from registry: denied`,
		daemon + `error from registry: too many failed login attempts for username or IP address`,
		// Real registries, and the lines that name the image.
		daemon + `authentication required - incorrect username or password`,
		daemon + `Head "https://ghcr.io/v2/acme/app/manifests/1": denied`,
		daemon + `Get "https://ghcr.io/v2/": unknown: an Error of the token server: unauthorized`,
		daemon + `pull access denied for acme/app, repository does not exist`,
		daemon + `unknown: requested access to the resource is denied`,
		daemon + `unknown: unauthorized, run 'docker login' first`,
		daemon + `unknown: no basic auth credentials`,
		// The first line of a page that nginx answers in front of a registry.
		daemon + `unauthorized: <html>`,
		` Image R/acme/app:1 Error unauthorized: <html>`,
		daemon + `error parsing HTTP 403 response body: no error details found in HTTP response body: "{\"message\":\"Access denied\"}"`,
		daemon + `Head "http://R/v2/acme/app/manifests/1": error parsing HTTP 403 response body: no error details found in HTTP response body: "{\"message\":\"Access denied\"}"`,
		` Image ghcr.io/acme/app:1 Error error from registry: denied`,
		` Image busybox:1.36 Error authentication required - incorrect username or password`,
		` Image acme/app:1 Error Error response from daemon: denied`,
		// Compose prints a failure inside a pull's stream as it is.
		`denied: requested access to the resource is denied`,
	}
	others := []string{
		daemon + `manifest unknown`,
		daemon + `failed to resolve reference "R/nope/app:1": R/nope/app:1: not found`,
		daemon + `failed to resolve reference "ghcr.io/acme/denied:1": ghcr.io/acme/denied:1: not found`,
		daemon + `received unexpected HTTP status: 503 Service Unavailable`,
		daemon + `failed to resolve reference "R/acme/app:1": unexpected status from HEAD request to http://R/v2/acme/app/manifests/1: 503 Service Unavailable`,
		daemon + `failed to resolve reference "R/acme/app:1": failed to authorize: failed to fetch oauth token: unexpected status from POST request to http://R/token: 429 Too Many Requests`,
		daemon + `toomanyrequests: You have reached your unauthenticated pull rate limit. https://www.docker.com/increase-rate-limit`,
		daemon + `Get "https://ghcr.io/v2/": Forbidden`,
		daemon + `Get "https://ghcr.io/v2/": Proxy Authentication Required`,
		daemon + `failed to resolve reference "ghcr.io/acme/app:1": failed to do request: Head "https://ghcr.io/v2/acme/app/manifests/1": Access Denied`,
		daemon + `Get "https://ghcr.io/v2/": Access Denied (policy_denied)`,
		daemon + `Get "https://ghcr.io/v2/": access denied`,
		daemon + `Get "https://ghcr.io/v2/": remote error: tls: access denied`,
		` Image ghcr.io/acme/app:1 Error Get "https://ghcr.io/v2/": Proxy Error ( Forefront TMG denied the specified Uniform Resource Locator (URL).  )`,
		`error pulling image configuration: download failed after attempts=6: Access Denied (policy_denied)`,
		daemon + `pull access denied for R/acme/app, repository does not exist or may require 'docker login': denied: <html>`,
		`<head><title>401 Authorization Required</title></head>`,
		`<center><h1>401 Authorization Required</h1></center>`,
		daemon + `authorization denied by plugin acme: not on this host`,
		daemon + `error while creating mount source path '/srv/x': mkdir /srv/x: permission denied`,
		daemon + `error while creating mount source path '/srv/registry': mkdir /srv/registry: permission denied`,
		daemon + `failed to set up container networking: driver failed programming external connectivity: address already in use`,
		daemon + `OCI runtime create failed: runc create failed: exec: "/denied": permission denied`,
		`permission denied while trying to connect to the docker API at unix:///var/run/docker.sock`,
		`error during connect: permission denied while trying to connect to the docker API at unix:///var/run/docker.sock`,
		`service "web" depends on undefined service "db": invalid compose project`,
		` Image ghcr.io/acme/app:1 Pulling `,
		` web Error `,
		``,
	}
	for _, line := range counts {
		if !RegistryDenied(strings.ReplaceAll(line, "R/", "127.0.0.1:5000/")) {
			t.Errorf("RegistryDenied(%q) = false", line)
		}
	}
	for _, line := range others {
		if RegistryDenied(strings.ReplaceAll(line, "R/", "127.0.0.1:5000/")) {
			t.Errorf("RegistryDenied(%q) = true", line)
		}
	}
}
