package dockerapi

import (
	"archive/tar"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestDockerLive drives the host's Docker daemon, so it runs only when
// DARKPANEL_DOCKER_LIVE=1. It proves the wire shapes the fake daemon only
// asserts. Every object it creates carries the label darkpanel.live and is
// removed again; DARKPANEL_DOCKER_LIVE_IMAGE names the image (default
// alpine:3), which the test pulls.
func TestDockerLive(t *testing.T) {
	if os.Getenv("DARKPANEL_DOCKER_LIVE") != "1" {
		t.Skip("set DARKPANEL_DOCKER_LIVE=1 to drive the host's Docker daemon")
	}
	image := os.Getenv("DARKPANEL_DOCKER_LIVE_IMAGE")
	if image == "" {
		image = "alpine:3"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	c := New(DefaultSocket)
	defer c.Close()
	prefix := fmt.Sprintf("dp-live-%d-%d", os.Getpid(), time.Now().UnixNano())
	labels := map[string]string{"darkpanel.live": prefix}
	t.Cleanup(func() {
		bg := context.Background()
		for _, rm := range []struct {
			kind string
			err  error
		}{
			{"container", c.RemoveContainer(bg, prefix, RemoveContainerOptions{Force: true})},
			{"network", c.RemoveNetwork(bg, prefix)},
			{"volume", c.RemoveVolume(bg, prefix, true)},
		} {
			if rm.err != nil && !IsNotFound(rm.err) {
				t.Logf("cleanup: %s %s may be leaked: %v", rm.kind, prefix, rm.err)
			}
		}
	})

	v, err := c.APIVersion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if cmp, _ := compareVersions(v, MaxAPIVersion); cmp > 0 {
		t.Fatalf("negotiated %s above %s", v, MaxAPIVersion)
	}
	info, err := c.Info(ctx)
	if err != nil || info.ServerVersion == "" {
		t.Fatalf("info = %+v, %v", info, err)
	}
	if v == MaxAPIVersion && (info.FirewallBackend == nil || info.FirewallBackend.Driver == "") {
		t.Fatalf("API %s reports no firewall backend: %+v", v, info)
	}

	pull, err := c.PullImage(ctx, image, RegistryAuth{})
	if err != nil {
		t.Fatal(err)
	}
	for {
		_, err := pull.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	_ = pull.Close()
	if _, err := c.InspectImage(ctx, image); err != nil {
		t.Fatal(err)
	}

	events, err := c.Events(ctx, EventsOptions{Since: time.Now(), Filters: Filters{"label": {"darkpanel.live=" + prefix}}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = events.Close() }()
	seen := make(chan string, 64)
	go func() {
		for {
			ev, err := events.Next()
			if err != nil {
				close(seen)
				return
			}
			seen <- ev.Type + "/" + ev.Action
		}
	}()

	if _, err := c.CreateVolume(ctx, VolumeCreate{Name: prefix, Labels: labels}); err != nil {
		t.Fatal(err)
	}
	netID, err := c.CreateNetwork(ctx, NetworkCreate{Name: prefix, Driver: "bridge", Labels: labels})
	if err != nil {
		t.Fatal(err)
	}
	id, err := c.CreateContainer(ctx, ContainerCreate{
		Name: prefix,
		ContainerConfig: ContainerConfig{
			Image:  image,
			Cmd:    []string{"sh", "-c", "echo out; echo err >&2; exec sleep 300"},
			Labels: labels,
		},
		HostConfig: &HostConfig{Mounts: []Mount{{Type: "volume", Source: prefix, Target: "/data"}}},
		NetworkingConfig: &NetworkingConfig{EndpointsConfig: map[string]*EndpointSettings{
			prefix: {Aliases: []string{"dpalias"}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if changed, err := c.StartContainer(ctx, id); err != nil || !changed {
		t.Fatalf("start = %v, %v", changed, err)
	}
	if changed, err := c.StartContainer(ctx, id); err != nil || changed {
		t.Fatalf("second start = %v, %v; want the daemon's 304", changed, err)
	}

	got, err := c.InspectContainer(ctx, prefix)
	if err != nil {
		t.Fatal(err)
	}
	ep := got.NetworkSettings.Networks[prefix]
	if !got.State.Running || got.ID != id || ep == nil || !slices.Contains(ep.Aliases, "dpalias") || !ep.IPAddress.IsValid() {
		t.Fatalf("inspect = %+v, endpoint %+v", got, ep)
	}
	if _, err := time.Parse(time.RFC3339Nano, got.Created); err != nil {
		t.Fatalf("Created %q: %v", got.Created, err)
	}
	if len(got.Mounts) != 1 || got.Mounts[0].Name != prefix {
		t.Fatalf("mounts = %+v", got.Mounts)
	}
	n, err := c.InspectNetwork(ctx, netID)
	if err != nil || n.Containers[id].IPv4Address.Addr() != ep.IPAddress {
		t.Fatalf("network = %+v, %v", n, err)
	}
	list, err := c.ListContainers(ctx, ListContainersOptions{Filters: Filters{"label": {"darkpanel.live=" + prefix}}})
	if err != nil || len(list) != 1 || list[0].ID != id {
		t.Fatalf("list = %+v, %v", list, err)
	}

	var stdout, stderr string
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		s, err := c.Logs(ctx, id, LogsOptions{Stdout: true, Stderr: true})
		if err != nil {
			t.Fatal(err)
		}
		stdout, stderr = "", ""
		for {
			f, err := s.Next()
			if err != nil {
				break
			}
			if f.Stream == "stderr" {
				stderr += string(f.Data)
			} else {
				stdout += string(f.Data)
			}
		}
		_ = s.Close()
		if stdout == "out\n" && stderr == "err\n" {
			break
		}
	}
	if stdout != "out\n" || stderr != "err\n" {
		t.Fatalf("logs stdout %q stderr %q", stdout, stderr)
	}

	stats, err := c.Stats(ctx, id, false)
	if err != nil {
		t.Fatal(err)
	}
	sample, err := stats.Next()
	_ = stats.Close()
	if err != nil || sample.Read == "" || sample.PidsStats.Current == 0 {
		t.Fatalf("stats = %+v, %v", sample, err)
	}

	var tarball bytes.Buffer
	tw := tar.NewWriter(&tarball)
	_ = tw.WriteHeader(&tar.Header{Name: "hello", Mode: 0o644, Size: 5})
	_, _ = tw.Write([]byte("world"))
	_ = tw.Close()
	if err := c.CopyToContainer(ctx, id, "/data", &tarball); err != nil {
		t.Fatal(err)
	}
	rc, err := c.CopyFromContainer(ctx, id, "/data/hello")
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(rc)
	if hdr, err := tr.Next(); err != nil || hdr.Name != "hello" {
		t.Fatalf("archive entry = %+v, %v", hdr, err)
	}
	if b, _ := io.ReadAll(tr); string(b) != "world" {
		t.Fatalf("archive content = %q", b)
	}
	_ = rc.Close()

	if err := c.DisconnectNetwork(ctx, netID, id, false); err != nil {
		t.Fatal(err)
	}
	if err := c.ConnectNetwork(ctx, netID, id, &EndpointSettings{Aliases: []string{"again"}}); err != nil {
		t.Fatal(err)
	}
	if got, err = c.InspectContainer(ctx, id); err != nil || !slices.Contains(got.NetworkSettings.Networks[prefix].Aliases, "again") {
		t.Fatalf("reconnected endpoint = %+v, %v", got.NetworkSettings.Networks[prefix], err)
	}
	if err := c.RemoveVolume(ctx, prefix, false); !IsConflict(err) {
		t.Fatalf("removing a volume in use err = %v, want 409", err)
	}
	if changed, err := c.StopContainer(ctx, id, 2*time.Second); err != nil || !changed {
		t.Fatalf("stop = %v, %v", changed, err)
	}
	if changed, err := c.StopContainer(ctx, id, 2*time.Second); err != nil || changed {
		t.Fatalf("second stop = %v, %v; want the daemon's 304", changed, err)
	}
	if err := c.RemoveContainer(ctx, id, RemoveContainerOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := c.RemoveNetwork(ctx, netID); err != nil {
		t.Fatal(err)
	}
	if err := c.RemoveVolume(ctx, prefix, false); err != nil {
		t.Fatal(err)
	}
	if _, err := c.InspectVolume(ctx, prefix); !IsNotFound(err) {
		t.Fatalf("removed volume err = %v", err)
	}

	want := []string{"container/create", "container/start", "container/die", "container/destroy"}
	var got2 []string
	timeout := time.After(10 * time.Second)
	for len(want) > 0 {
		select {
		case ev, ok := <-seen:
			if !ok {
				t.Fatalf("event stream ended; still waiting for %v (seen %v)", want, got2)
			}
			got2 = append(got2, ev)
			if ev == want[0] {
				want = want[1:]
			}
		case <-timeout:
			t.Fatalf("still waiting for %v; seen %s", want, strings.Join(got2, " "))
		}
	}
}

// TestDockerLiveRegistry asks the host's Docker daemon about registries that
// stand in for real ones on loopback, which every daemon talks to without TLS,
// and reads its answers. It runs only when DARKPANEL_DOCKER_LIVE=1. An answer
// that is read wrong belongs into registryAnswers with the rule it needs. Where
// the host has Compose, its lines have to say what the daemon said.
func TestDockerLiveRegistry(t *testing.T) {
	if os.Getenv("DARKPANEL_DOCKER_LIVE") != "1" {
		t.Skip("set DARKPANEL_DOCKER_LIVE=1 to drive the host's Docker daemon")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Minute)
	defer cancel()
	c := New(DefaultSocket)
	defer c.Close()
	info, err := c.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("Engine %s, %s %v", info.ServerVersion, info.Driver, info.DriverStatus)
	compose := exec.CommandContext(ctx, "docker", "compose", "version").Run() == nil
	if !compose {
		t.Log("the host has no Compose, whose lines are not tried")
	}

	const (
		app, missing = "acme/app:1", "nope/app:1"
		taken        = RegistryAnswer("") // no failure
	)
	one := func(a ...RegistryAnswer) []RegistryAnswer { return a }
	for _, tc := range []struct {
		registry, user, password, image string
		auth, inspect, pull             []RegistryAnswer // what an Engine may answer; nil is not asked
	}{
		{"basic", "", "", app, nil, one(AnswerRefused), one(AnswerRefused)},
		{"basic", "acme", "wrong", app, one(AnswerRefused), one(AnswerRefused), one(AnswerRefused)},
		{"basic", "limited", "right", app, one(taken), one(AnswerRefused), one(AnswerRefused)},
		{"basic", "acme", "right", missing, nil, one(AnswerNotFound), one(AnswerNotFound)},
		{"basic", "acme", "right", app, one(taken), one(taken), one(taken)},
		{"basic behind nginx", "", "", app, nil, one(AnswerRefused), one(AnswerRefused)},
		{"basic behind nginx", "acme", "wrong", app, one(AnswerRefused), one(AnswerRefused), one(AnswerRefused)},
		{"basic behind nginx", "acme", "right", app, one(taken), one(taken), one(taken)},
		{"basic without a code", "limited", "right", app, one(taken), one(AnswerRefused), one(AnswerRefused)},
		{"token", "", "", app, nil, one(AnswerRefused), one(AnswerRefused)},
		{"token", "acme", "wrong", app, one(AnswerRefused), one(AnswerRefused), one(AnswerRefused)},
		{"token", "limited", "right", app, one(taken), one(AnswerRefused), one(AnswerRefused)},
		{"token", "acme", "right", missing, nil, one(AnswerNotFound), one(AnswerNotFound)},
		{"token", "acme", "right", app, one(taken), one(taken), one(taken)},
		{"token behind nginx", "acme", "wrong", app, one(AnswerRefused), one(AnswerRefused), one(AnswerRefused)},
		{"token behind nginx", "limited", "right", app, one(taken), one(AnswerRefused), one(AnswerRefused)},
		{"token behind nginx", "acme", "right", app, one(taken), one(taken), one(taken)},
		// It asks for a sign-in at its repositories alone, so /auth takes any
		// password, and some calls of the Engine send none.
		{"open", "", "", app, nil, one(AnswerRefused), one(AnswerRefused)},
		{"open", "acme", "wrong", app, one(taken), one(AnswerRefused), one(AnswerRefused)},
		{"open", "limited", "right", app, one(taken), one(AnswerRefused), one(AnswerRefused)},
		{"open", "acme", "right", missing, nil, one(AnswerNotFound), one(AnswerNotFound)},
		{"open", "acme", "right", app, one(taken), one(taken, AnswerRefused), one(taken, AnswerRefused)},

		{"404", "acme", "wrong", app, one(AnswerNotRegistry), nil, nil},
		{"429", "acme", "wrong", app, one(AnswerRateLimited), nil, nil},
		{"502", "acme", "wrong", app, one(AnswerBusy), nil, nil},
		{"503", "acme", "wrong", app, one(AnswerBusy), one(AnswerBusy), one(AnswerBusy)},
		{"403", "acme", "wrong", app, one(AnswerBlocked), nil, nil},
		{"token with a page and 401", "acme", "wrong", app, one(AnswerBlocked), nil, nil},
		// The containerd store leaves the page out of what it says of a pull.
		{"token with a page and 403", "acme", "wrong", app, one(AnswerBlocked), one(AnswerBlocked), one(AnswerBlocked, AnswerRefused)},
		{"token busy", "acme", "wrong", app, one(AnswerBusy), one(AnswerBusy), one(AnswerBusy)},
		// Engine 25 leaves the words out of what it says of a pull.
		{"token locked", "acme", "wrong", app, one(AnswerLockedOut), one(AnswerLockedOut), one(AnswerLockedOut, AnswerRateLimited)},
		{"token with words of its own", "acme", "wrong", app, one(AnswerRefused), one(AnswerRefused), one(AnswerRefused)},
		{"token without a code", "acme", "wrong", app, one(AnswerRefused), one(AnswerRefused), one(AnswerRefused)},
	} {
		addr, who, auth := standInRegistry(t, tc.registry), "nobody", RegistryAuth{}
		if tc.user != "" {
			who, auth = tc.user+" with "+tc.password, RegistryAuth{Username: tc.user, Password: tc.password, ServerAddress: addr}
		}
		t.Run(tc.registry+", "+who+", "+tc.image, func(t *testing.T) {
			ref := addr + "/" + tc.image
			check := func(call string, want []RegistryAnswer, ask func() error) RegistryAnswer {
				if want == nil {
					return taken
				}
				err, got := ask(), taken
				if err != nil {
					got, _ = ClassifyRegistry(err)
				}
				t.Logf("%s = %v, read as %q", call, err, got)
				if !slices.Contains(want, got) {
					t.Errorf("%s is read as %q, want one of %q", call, got, want)
				}
				return got
			}
			check("auth", tc.auth, func() error { return c.CheckAuth(ctx, auth) })
			check("inspect", tc.inspect, func() error { _, err := c.DistributionInspect(ctx, ref, auth); return err })
			pulled := check("pull", tc.pull, func() error {
				s, err := c.PullImage(ctx, ref, auth)
				if err != nil {
					return err
				}
				defer func() { _ = s.Close() }()
				for {
					if _, err := s.Next(); errors.Is(err, io.EOF) {
						return nil
					} else if err != nil {
						return err
					}
				}
			})
			remove := func() {
				if _, err := c.RemoveImage(ctx, ref, RemoveImageOptions{}); err != nil && !IsNotFound(err) {
					t.Errorf("remove %s: %v", ref, err)
				}
			}
			remove()
			if tc.pull == nil || !compose {
				return
			}
			stderr, err := composePull(ctx, t, ref, auth)
			remove()
			refused := slices.ContainsFunc(strings.Split(stderr, "\n"), RegistryDenied)
			t.Logf("Compose = %v, read as refused %t:\n%s", err, refused, stderr)
			if (err == nil) != (pulled == taken) || refused != (pulled == AnswerRefused || pulled == AnswerLockedOut) {
				t.Errorf("Compose does not say what the pull said, which is read as %q", pulled)
			}
		})
	}
}

// composePull has the host's Compose pull a project of the image ref with a
// configuration that holds auth alone.
func composePull(ctx context.Context, t *testing.T, ref string, auth RegistryAuth) (stderr string, err error) {
	t.Helper()
	dir, config := t.TempDir(), "{}"
	if auth != (RegistryAuth{}) {
		config = fmt.Sprintf(`{"auths":{%q:{"auth":%q}}}`, auth.ServerAddress, base64.StdEncoding.EncodeToString([]byte(auth.Username+":"+auth.Password)))
	}
	file := filepath.Join(dir, "compose.yaml")
	for name, text := range map[string]string{file: "services:\n  app:\n    image: " + ref + "\n", filepath.Join(dir, "config.json"): config} {
		if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.CommandContext(ctx, "docker", "compose", "--project-directory", dir, "-p", "dp-live", "-f", file, "pull") //nolint:gosec // G204: the test's own arguments
	var out strings.Builder
	cmd.Env, cmd.Stderr = []string{"PATH=" + os.Getenv("PATH"), "DOCKER_CONFIG=" + dir}, &out
	err = cmd.Run()
	return out.String(), err
}

// standInRegistry serves a registry on loopback and returns its address. It has
// the image acme/app:1, which the account acme may read and limited may not;
// the password of both is "right". kind is how it asks for a sign-in, or how it
// fails: a number is the status of a page in place of a registry. One behind
// nginx says its 401 with nginx's page, and one without a code refuses with
// JSON that is not a registry's.
func standInRegistry(t *testing.T, kind string) string {
	t.Helper()
	const (
		config = `{"architecture":"amd64","os":"linux","config":{},"rootfs":{"type":"layers","diff_ids":[]}}`
		schema = "application/vnd.docker.distribution.manifest.v2+json"
	)
	digest := func(s string) string { return fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(s))) }
	manifest := fmt.Sprintf(`{"schemaVersion":2,"mediaType":%q,"config":{"mediaType":"application/vnd.docker.container.image.v1+json","size":%d,"digest":%q},"layers":[]}`,
		schema, len(config), digest(config))
	var addr string
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer := func(status int, contentType, body string) {
			w.Header().Set("Content-Type", contentType)
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body) //nolint:gosec // G705: a test registry's own answers
		}
		page := func(status int) { answer(status, "text/html", "<html>Access denied by the company firewall</html>") }
		refuse := func(status int, code, message string) {
			switch {
			case strings.HasSuffix(kind, " behind nginx") && status == http.StatusUnauthorized && r.URL.Path != "/token":
				answer(status, "text/html", nginx401)
			case strings.HasSuffix(kind, " without a code") && message != "authentication required":
				answer(http.StatusForbidden, "application/json", `{"message":"Access denied"}`)
			default:
				answer(status, "application/json", fmt.Sprintf(`{"errors":[{"code":%q,"message":%q}]}`, code, message))
			}
		}
		if status, err := strconv.Atoi(kind); err == nil {
			page(status)
			return
		}
		tokens := strings.HasPrefix(kind, "token")
		user, password, _ := r.BasicAuth()
		if r.URL.Path == "/token" {
			if r.Method == http.MethodPost {
				user, password = r.FormValue("username"), r.FormValue("password")
			}
			switch {
			case kind == "token with a page and 401":
				page(http.StatusUnauthorized)
			case kind == "token with a page and 403":
				page(http.StatusForbidden)
			case kind == "token busy":
				answer(http.StatusServiceUnavailable, "text/plain", "busy")
			case kind == "token locked":
				refuse(http.StatusTooManyRequests, "TOOMANYREQUESTS", "too many failed login attempts for username or IP address")
			case user != "" && password != "right" && kind == "token with words of its own":
				refuse(http.StatusUnauthorized, "UNKNOWN", "Authentication failed for user "+user)
			case user != "" && password != "right":
				refuse(http.StatusUnauthorized, "UNAUTHORIZED", "incorrect username or password")
			default:
				token := cmp.Or(user, "nobody")
				answer(http.StatusOK, "application/json", fmt.Sprintf(`{"token":%q,"access_token":%q,"expires_in":300}`, token, token))
			}
			return
		}

		challenge := `Basic realm="stand-in"`
		if tokens {
			challenge = `Bearer realm="http://` + addr + `/token",service="stand-in"`
			_, user, _ = strings.Cut(r.Header.Get("Authorization"), "Bearer ")
		} else if password != "right" {
			user = ""
		}
		repository, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v2/"), "/manifests/")
		repository, _, _ = strings.Cut(repository, "/blobs/")
		private := repository == "acme/app"
		if user == "" && (tokens || private || repository == "" && kind != "open") {
			if tokens && repository != "" {
				challenge += `,scope="repository:` + repository + `:pull"`
			}
			w.Header().Set("WWW-Authenticate", challenge)
			refuse(http.StatusUnauthorized, "UNAUTHORIZED", "authentication required")
			return
		}
		switch {
		case repository == "":
			answer(http.StatusOK, "application/json", "{}")
		case private && user != "acme" && tokens:
			w.Header().Set("WWW-Authenticate", challenge+`,error="insufficient_scope"`)
			refuse(http.StatusUnauthorized, "DENIED", "requested access to the resource is denied")
		case private && user != "acme":
			refuse(http.StatusForbidden, "DENIED", "requested access to the resource is denied")
		case private && strings.Contains(r.URL.Path, "/manifests/"):
			w.Header().Set("Docker-Content-Digest", digest(manifest))
			answer(http.StatusOK, schema, manifest)
		case private && strings.HasSuffix(r.URL.Path, digest(config)):
			answer(http.StatusOK, "application/octet-stream", config)
		default:
			refuse(http.StatusNotFound, "MANIFEST_UNKNOWN", "manifest unknown")
		}
	}))
	srv.Listener = plainListener{srv.Listener}
	addr = srv.Listener.Addr().String()
	srv.Start()
	t.Cleanup(srv.Close)
	return addr
}

// plainListener takes connections of clients that try TLS first and go on
// without it once they see an HTTP answer.
type plainListener struct{ net.Listener }

func (l plainListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	return &plainConn{Conn: c}, err
}

type plainConn struct {
	net.Conn
	begun bool
}

func (c *plainConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 && !c.begun && p[0] == 0x16 { // the type of the record that a TLS client starts with
		_, _ = io.WriteString(c.Conn, "HTTP/1.0 400 Bad Request\r\n\r\n")
		return 0, io.EOF
	}
	c.begun = true
	return n, err
}
