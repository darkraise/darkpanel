package docker

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// rdSecretValues are the environment values of rdWeb that must never appear in an inspect answer.
var rdSecretValues = []string{"hunter2", "a=b=c", "/usr/local/bin"}

// rdWeb is a running Compose container with every member the inspect answer reports.
func rdWeb(opts ...func(*dockerapi.ContainerJSON)) dockerapi.ContainerJSON {
	base := func(c *dockerapi.ContainerJSON) {
		c.Created = "2026-10-01T02:00:00.5+02:00"
		c.Image = "sha256:" + strings.Repeat("a", 64)
		c.State = dockerapi.ContainerState{Status: "running", Running: true, ExitCode: 0,
			StartedAt: "2026-10-01T10:00:00.25+02:00", FinishedAt: "0001-01-01T00:00:00Z"}
		c.Config = dockerapi.ContainerConfig{
			Image:      "nginx:1.27",
			Env:        []string{"PATH=/usr/local/bin", "DB_PASSWORD=hunter2", "EMPTY=", "FLAG", "TOKEN=a=b=c"},
			Cmd:        []string{"nginx", "-g", "daemon off;"},
			Entrypoint: []string{"/docker-entrypoint.sh"},
			WorkingDir: "/srv",
			User:       "nginx",
			Labels:     map[string]string{"com.docker.compose.project": "shop", "com.docker.compose.service": "web", "tier": "front"},
		}
		c.HostConfig.RestartPolicy = dockerapi.RestartPolicy{Name: "unless-stopped"}
		c.NetworkSettings = dockerapi.NetworkSettings{
			Ports: map[string][]dockerapi.PortBinding{
				"80/tcp":   {{HostIP: "::", HostPort: "8080"}, {HostIP: "0.0.0.0", HostPort: "8080"}},
				"53/udp":   {{HostIP: "", HostPort: "5353"}},
				"443/tcp":  nil,
				"9000/tcp": {{HostIP: "127.0.0.1", HostPort: ""}},
			},
			Networks: map[string]*dockerapi.EndpointSettings{
				"bridge": {NetworkID: dkID("bridge"), EndpointID: "ep-bridge", IPAddress: netip.MustParseAddr("172.17.0.2")},
				"app": {NetworkID: dkID("app"), EndpointID: "ep-app", Aliases: []string{"web", "api"},
					IPAddress: netip.MustParseAddr("10.0.0.2"), GlobalIPv6Address: netip.MustParseAddr("fd00::2")},
			},
		}
		c.Mounts = []dockerapi.MountPoint{
			{Type: "volume", Name: "data", Source: "/var/lib/docker/volumes/data/_data", Destination: "/data", RW: true},
			{Type: "bind", Source: "/etc/web.conf", Destination: "/etc/nginx/nginx.conf", RW: false},
		}
	}
	return dkContainer("web", append([]func(*dockerapi.ContainerJSON){base}, opts...)...)
}

func rdOwned(c *dockerapi.ContainerJSON) { c.Config.Labels["darkpanel.module"] = "npm" }

// rdRead runs a read action's handler with a raw JSON input.
func rdRead(t *testing.T, def core.ActionDef, h *dkHost, input string) (json.RawMessage, error) {
	t.Helper()
	return def.Handler.Read(context.Background(), h.env(""), json.RawMessage(input))
}

// rdSame compares two JSON documents without regard to member order.
func rdSame(t *testing.T, got json.RawMessage, want string) {
	t.Helper()
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatalf("answer is not JSON: %v\n%s", err, got)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatalf("expectation is not JSON: %v", err)
	}
	if !reflect.DeepEqual(g, w) {
		t.Errorf("answer\n%s\nwant\n%s", got, want)
	}
}

func rdCode(err error) errcode.Code { return errcode.From(err).Code }

const rdWebDetail = `{
  "id": "%ID%", "name": "web", "image": "nginx:1.27", "imageId": "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
  "created": "2026-10-01T00:00:00.5Z", "state": "running", "running": true,
  "startedAt": "2026-10-01T08:00:00.25Z", "exitCode": 0, "restartPolicy": "unless-stopped",
  "cmd": ["nginx", "-g", "daemon off;"], "entrypoint": ["/docker-entrypoint.sh"], "workingDir": "/srv", "user": "nginx",
  "env": [
    {"name": "PATH", "value": "[redacted]"}, {"name": "DB_PASSWORD", "value": "[redacted]"}, {"name": "EMPTY", "value": "[redacted]"},
    {"name": "FLAG", "value": "[redacted]"}, {"name": "TOKEN", "value": "[redacted]"}
  ],
  "labels": {"com.docker.compose.project": "shop", "com.docker.compose.service": "web", "tier": "front"},
  "ports": [
    {"privatePort": 53, "publicPort": 5353, "proto": "udp"},
    {"ip": "0.0.0.0", "privatePort": 80, "publicPort": 8080, "proto": "tcp"},
    {"ip": "::", "privatePort": 80, "publicPort": 8080, "proto": "tcp"}
  ],
  "mounts": [
    {"type": "volume", "name": "data", "source": "/var/lib/docker/volumes/data/_data", "destination": "/data", "rw": true},
    {"type": "bind", "source": "/etc/web.conf", "destination": "/etc/nginx/nginx.conf", "rw": false}
  ],
  "networks": [
    {"network": "app", "networkId": "%APP%", "container": "web", "endpointId": "ep-app", "aliases": ["web", "api"], "ipv4": "10.0.0.2", "ipv6": "fd00::2"},
    {"network": "bridge", "networkId": "%BRIDGE%", "container": "web", "endpointId": "ep-bridge", "ipv4": "172.17.0.2"}
  ],
  "project": "shop", "service": "web"
}`

func rdExpectedDetail(owner string) string {
	s := strings.NewReplacer("%ID%", dkID("web"), "%APP%", dkID("app"), "%BRIDGE%", dkID("bridge")).Replace(rdWebDetail)
	// Owned or not, no command argument and only the listed labels are shown.
	s = strings.Replace(s, `"cmd": ["nginx", "-g", "daemon off;"]`, `"cmd": ["[redacted]", "[redacted]", "[redacted]"]`, 1)
	s = strings.Replace(s, `"tier": "front"`, `"tier": "[redacted]"`, 1)
	if owner != "" {
		s = strings.Replace(s, `"service": "web"`, `"service": "web", "owner": "`+owner+`"`, 1)
		s = strings.Replace(s, `"tier": "[redacted]"`, `"tier": "[redacted]", "darkpanel.module": "`+owner+`"`, 1)
	}
	return s
}

func TestRdInspectReportsTheContainer(t *testing.T) {
	for _, tc := range []struct {
		name  string
		opts  []func(*dockerapi.ContainerJSON)
		owner string
	}{
		{"unlabelled", nil, ""},
		{"owned by a module", []func(*dockerapi.ContainerJSON){rdOwned}, "npm"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newDKHost(t)
			h.docker.put(rdWeb(tc.opts...))
			for _, ref := range []string{"web", dkID("web")} {
				raw, err := rdRead(t, h.dk().containerInspect(), h, `{"container":"`+ref+`"}`)
				if err != nil {
					t.Fatalf("inspect %q: %v", ref, err)
				}
				rdSame(t, raw, rdExpectedDetail(tc.owner))
				for _, secret := range rdSecretValues {
					if strings.Contains(string(raw), secret) {
						t.Errorf("inspect %q leaks the environment value %q:\n%s", ref, secret, raw)
					}
				}
			}
		})
	}
}

func TestRdInspectOfAStoppedContainerKeepsEmptyListsAsArrays(t *testing.T) {
	h := newDKHost(t)
	h.docker.put(dkContainer("job", func(c *dockerapi.ContainerJSON) {
		c.Image = "sha256:" + strings.Repeat("b", 64)
		c.State = dockerapi.ContainerState{Status: "exited", ExitCode: 137,
			StartedAt: "0001-01-01T00:00:00Z", FinishedAt: "2026-10-01T11:00:00+01:00"}
		c.Config = dockerapi.ContainerConfig{Image: "busybox"}
	}))
	raw, err := rdRead(t, h.dk().containerInspect(), h, `{"container":"job"}`)
	if err != nil {
		t.Fatal(err)
	}
	rdSame(t, raw, `{"id":"`+dkID("job")+`","name":"job","image":"busybox","imageId":"sha256:`+strings.Repeat("b", 64)+`",
	  "created":"2026-10-01T00:00:00Z","state":"exited","running":false,"finishedAt":"2026-10-01T10:00:00Z","exitCode":137,
	  "env":[],"ports":[],"mounts":[],"networks":[]}`)
}

func TestRdInspectRefusals(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input string
		prep  func(h *dkHost)
		code  errcode.Code
		path  string
	}{
		{"an empty container", `{"container":""}`, nil, errcode.InvalidInput, "/container"},
		{"an absent container", `{"container":"ghost"}`, nil, errcode.NotFound, ""},
		{"an unreachable daemon", `{"container":"web"}`, func(h *dkHost) { h.docker.fail("InspectContainer", dockerapi.ErrUnavailable) }, errcode.DockerEngineUnavailable, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newDKHost(t)
			h.docker.put(rdWeb())
			if tc.prep != nil {
				tc.prep(h)
			}
			_, err := rdRead(t, h.dk().containerInspect(), h, tc.input)
			if rdCode(err) != tc.code {
				t.Fatalf("code %q (%v), want %q", rdCode(err), err, tc.code)
			}
			if tc.path != "" {
				if f := errcode.From(err).Fields; len(f) != 1 || f[0].Path != tc.path {
					t.Errorf("fields %+v, want one at %s", f, tc.path)
				}
			}
		})
	}
}

func TestRdRevealEnvReturnsTheValuesAndNamesTheContainerForTheAudit(t *testing.T) {
	h := newDKHost(t)
	h.docker.put(rdWeb())
	def := h.dk().containerRevealEnv()
	identity, value, err := def.Handler.Reveal(context.Background(), h.env(""), json.RawMessage(`{"container":"web"}`))
	if err != nil {
		t.Fatal(err)
	}
	if identity != "environment of container web, host h1" {
		t.Errorf("identity %q", identity)
	}
	rdSame(t, value, `{"env":[
	  {"name":"PATH","value":"/usr/local/bin"},{"name":"DB_PASSWORD","value":"hunter2"},{"name":"EMPTY","value":""},
	  {"name":"FLAG","value":""},{"name":"TOKEN","value":"a=b=c"}]}`)
	if !def.Spec.Reveal || def.Spec.Class != core.ClassRead || def.Spec.MinScope != core.ScopeAdmin || def.Spec.Side != core.SideAgent {
		t.Errorf("spec %+v: want a reveal read action on the agent for admin", def.Spec)
	}
}

func TestRdRevealEnvRefusesAnOwnedContainerWithoutReadingItsValues(t *testing.T) {
	h := newDKHost(t)
	h.docker.put(rdWeb(rdOwned))
	_, value, err := h.dk().containerRevealEnv().Handler.Reveal(context.Background(), h.env(""), json.RawMessage(`{"container":"web"}`))
	if rdCode(err) != errcode.DockerOwned || !core.IsDefinite(err) {
		t.Fatalf("error %v: want a definite docker.owned", err)
	}
	if d := errcode.From(err).Detail; d != "container web belongs to module npm" {
		t.Errorf("detail %q", d)
	}
	if len(value) != 0 {
		t.Errorf("value %s returned with the refusal", value)
	}
}

// Compose labels a stack's container from the stack's own files, so only its
// project tells that the stacks module manages its values. That module and
// databases show them to nobody.
func TestRdRevealEnvRefusesTheContainersOfAnOwnedProject(t *testing.T) {
	for _, tc := range []struct{ name, project, dir, owner string }{
		{"a stack", "shop", "/var/lib/darkpanel-data/stacks/shop/repo", "stacks"},
		{"a stack in a subdirectory", "shop", "/var/lib/darkpanel-data/stacks/shop/repo/deploy", "stacks"},
		{"a database instance", "darkpanel-db-pg1", "/var/lib/darkpanel-data/databases/pg1", "databases"},
		{"a project of the host", "shop", "/srv/shop", ""},
		{"a directory beside the stacks", "shop", "/var/lib/darkpanel-data/stacks-old/shop", ""},
		{"no project", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newDKHost(t)
			h.docker.put(rdWeb(func(c *dockerapi.ContainerJSON) {
				if tc.project != "" {
					c.Config.Labels = map[string]string{projectLabelName: tc.project, projectLabelDir: tc.dir}
				}
			}))
			_, value, err := h.dk().containerRevealEnv().Handler.Reveal(context.Background(), h.env(""), json.RawMessage(`{"container":"web"}`))
			if tc.owner == "" {
				if err != nil || !strings.Contains(string(value), "hunter2") {
					t.Errorf("revealed %s, %v; want the values", value, err)
				}
				return
			}
			if rdCode(err) != errcode.DockerOwned || !core.IsDefinite(err) || len(value) != 0 {
				t.Fatalf("revealed %s, %v; want a definite docker.owned", value, err)
			}
			if d := errcode.From(err).Detail; d != "container web belongs to module "+tc.owner {
				t.Errorf("detail %q", d)
			}
		})
	}
}

func TestRdRevealEnvRefusals(t *testing.T) {
	h := newDKHost(t)
	for input, code := range map[string]errcode.Code{`{"container":""}`: errcode.InvalidInput, `{"container":"ghost"}`: errcode.NotFound} {
		if _, _, err := h.dk().containerRevealEnv().Handler.Reveal(context.Background(), h.env(""), json.RawMessage(input)); rdCode(err) != code {
			t.Errorf("reveal %s: code %q (%v), want %q", input, rdCode(err), err, code)
		}
	}
}

func TestRdReadActionsAreUnlockedAgentReads(t *testing.T) {
	k := newDKHost(t).dk()
	for name, def := range map[string]core.ActionDef{"docker.container.inspect": k.containerInspect(), "docker.container.logs": k.containerLogs()} {
		s := def.Spec
		if s.Name != name || s.Version != 1 || s.Class != core.ClassRead || s.Side != core.SideAgent || len(s.LockKeys) != 0 || s.Reveal || s.MinScope != "" {
			t.Errorf("%s: spec %+v", name, s)
		}
		if def.Handler.Read == nil || def.Handler.Reveal != nil {
			t.Errorf("%s: want a Read handler and no Reveal handler", name)
		}
	}
	if s := k.containerRevealEnv().Spec; s.Name != "docker.container.reveal-env" || s.Version != 1 || len(s.LockKeys) != 0 {
		t.Errorf("reveal-env spec %+v", s)
	}
}

func TestRdRedactArgs(t *testing.T) {
	const m = "[redacted]"
	for _, tc := range []struct{ in, want []string }{
		{nil, nil},
		{[]string{}, []string{}},
		{[]string{"nginx"}, []string{"nginx"}},
		{[]string{"nginx", "-g", "daemon off;"}, []string{"nginx", m, m}},
		{[]string{"/bin/sh", "-c", "app --password hunter2"}, []string{"/bin/sh", m, m}},
		{[]string{"redis-cli", "-a", "hunter2", "ping"}, []string{"redis-cli", m, m, m}},
		{[]string{"app", `"--password"`, "x", "PASSWORD=a,b", "postgres://u:p@db/x", ""}, []string{"app", m, m, m, m, m}},
	} {
		if got := redactArgs(tc.in); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("redactArgs(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestRdRedactLabels(t *testing.T) {
	labels := map[string]string{ //nolint:gosec // G101: made-up values the test masks, not credentials
		"traefik.http.middlewares.auth.basicauth.users": "admin:$apr1$x$y",
		"com.example.dsn":                  "mysql://root:hunter2@db/app",
		"com.docker.compose.project":       "shop",
		"com.docker.compose.extra":         "x1",
		core.LabelModule:                   "npm",
		core.LabelModule + ".secret":       "x2",
		"org.opencontainers.image.authors": "Jane",
		"org.opencontainers.image.secret":  "x3",
	}
	want := map[string]string{
		"traefik.http.middlewares.auth.basicauth.users": "[redacted]",
		"com.example.dsn":                  "[redacted]",
		"com.docker.compose.project":       "shop",
		"com.docker.compose.extra":         "[redacted]",
		core.LabelModule:                   "npm",
		core.LabelModule + ".secret":       "[redacted]",
		"org.opencontainers.image.authors": "Jane",
		"org.opencontainers.image.secret":  "[redacted]",
	}
	if got := redactLabels(labels); !reflect.DeepEqual(got, want) {
		t.Errorf("redactLabels = %v, want %v", got, want)
	}
	if got := redactLabels(nil); got != nil {
		t.Errorf("no labels = %v, want nil", got)
	}
}

func TestRdInspectRedactsTheCommandLineAndLabels(t *testing.T) {
	h := newDKHost(t)
	h.docker.put(rdWeb(func(c *dockerapi.ContainerJSON) {
		c.Config.Cmd = []string{"app", "--password", "hunter3"}
		c.Config.Entrypoint = []string{"/entry", "--dsn=postgres://u:hunter4@db/x"}
		c.Config.Labels["com.example.secret"] = "hunter5"
	}))
	raw, err := rdRead(t, h.dk().containerInspect(), h, `{"container":"web"}`)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"hunter3", "hunter4", "hunter5"} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("inspect leaks %q:\n%s", secret, raw)
		}
	}
}

func TestInspectHealth(t *testing.T) {
	h := newDKHost(t)
	k := h.dk()
	k.d.secrets = func(context.Context, core.Env, string) ([][]byte, error) {
		return [][]byte{[]byte("placeholder-key")}, nil
	}
	read := func(opts ...func(*dockerapi.ContainerJSON)) *Health {
		t.Helper()
		c := dkContainer("web", append([]func(*dockerapi.ContainerJSON){dkRunning}, opts...)...)
		h.docker.put(c)
		raw, err := k.containerInspect().Handler.Read(context.Background(), h.env(""), json.RawMessage(`{"container":"web"}`))
		if err != nil {
			t.Fatal(err)
		}
		var d ContainerDetail
		if err := json.Unmarshal(raw, &d); err != nil {
			t.Fatal(err)
		}
		return d.Health
	}
	health := func(output string) func(*dockerapi.ContainerJSON) {
		return func(c *dockerapi.ContainerJSON) {
			c.State.Health = &dockerapi.ContainerHealth{Status: "unhealthy", FailingStreak: 7, Log: []dockerapi.HealthcheckResult{
				{ExitCode: 0, Output: "earlier"}, {ExitCode: 127, Output: output}}}
		}
	}
	if got := read(); got != nil {
		t.Errorf("without a healthcheck: %+v", got)
	}
	if got := read(health("sh: curl: not found\n")); got == nil || *got != (Health{Status: "unhealthy", FailingStreak: 7, ExitCode: 127, Output: "sh: curl: not found"}) {
		t.Errorf("health = %+v", got)
	}
	secret := func(c *dockerapi.ContainerJSON) {
		c.Config.Env = append(c.Config.Env, "REDIS_PASSWORD=placeholder-password", "PORT=6379")
	}
	if got := read(health("AUTH placeholder-password failed on port 6379"), secret); got == nil || got.Output != "AUTH [redacted] failed on port 6379" {
		t.Errorf("health = %+v, want the value of the environment masked", got)
	}
	if got := read(health(strings.Repeat("ä", 2*maxHealthOutput))); got == nil || len([]rune(got.Output)) != maxHealthOutput {
		t.Errorf("a long output is not cut: %+v", got)
	}
	owned := dkLabels(map[string]string{core.LabelModule: "npm"})
	if got := read(health("key placeholder-key refused"), owned); got == nil || got.Output != "key [redacted] refused" {
		t.Errorf("health of a module's container = %+v, want its secret masked", got)
	}
	k.d.secrets = func(context.Context, core.Env, string) ([][]byte, error) { return nil, errors.New("no key") }
	if got := read(health("key placeholder-key refused"), owned); got == nil || got.Output != "" || got.Status != "unhealthy" {
		t.Errorf("health of a module's container = %+v, want no output without its secrets", got)
	}
	if got := read(health("x"), func(c *dockerapi.ContainerJSON) { c.State.Running = false }); got != nil {
		t.Errorf("health of a stopped container = %+v, want none", got)
	}
}

func TestInspectUnpublishedPorts(t *testing.T) {
	bindings := map[string][]dockerapi.PortBinding{"9000/tcp": {{HostPort: "9000"}}, "9001/tcp": {{HostIP: "127.0.0.1", HostPort: "9001"}}, "53/udp": {{}}}
	lost := []Port{{PrivatePort: 53, Proto: "udp"}, {PrivatePort: 9000, PublicPort: 9000, Proto: "tcp"}, {IP: "127.0.0.1", PrivatePort: 9001, PublicPort: 9001, Proto: "tcp"}}
	for name, tc := range map[string]struct {
		opt  func(*dockerapi.ContainerJSON)
		want []Port
	}{
		"without its network": {func(*dockerapi.ContainerJSON) {}, lost},
		"published": {func(c *dockerapi.ContainerJSON) {
			c.NetworkSettings.Ports = map[string][]dockerapi.PortBinding{"9000/tcp": {{HostIP: "0.0.0.0", HostPort: "9000"}}, "9001/tcp": {{HostIP: "127.0.0.1", HostPort: "9001"}}, "53/udp": {{HostPort: "32768"}}}
		}, nil},
		"stopped":            {func(c *dockerapi.ContainerJSON) { c.State.Running = false }, nil},
		"restarting":         {func(c *dockerapi.ContainerJSON) { c.State.Restarting = true }, nil},
		"the host's network": {func(c *dockerapi.ContainerJSON) { c.HostConfig.NetworkMode = "host" }, nil},
		"no network":         {func(c *dockerapi.ContainerJSON) { c.HostConfig.NetworkMode = "none" }, nil},
	} {
		c := dkContainer("rustfs", dkRunning)
		c.HostConfig.PortBindings, c.NetworkSettings.Ports = bindings, nil
		tc.opt(&c)
		if d, err := containerDetailOf(c); err != nil || !slices.Equal(d.Unpublished, tc.want) {
			t.Errorf("%s: unpublished %+v (%v), want %+v", name, d.Unpublished, err, tc.want)
		}
	}
}

// Docker publishes no port on some networks, which is no trouble to report.
func TestInspectOnNetworksThatPublishNothing(t *testing.T) {
	h := newDKHost(t)
	for name, n := range map[string]dockerapi.Network{"front": {Driver: "bridge"}, "back": {Driver: "bridge", Internal: true}, "lan": {Driver: "macvlan"}, "vlan": {Driver: "ipvlan"}} {
		n.Name, n.ID = name, dkID(name)
		h.docker.networks[n.ID] = n
	}
	for _, tc := range []struct {
		networks []string
		reported bool
	}{{nil, true}, {[]string{"front"}, true}, {[]string{"back"}, false}, {[]string{"lan", "vlan"}, false}, {[]string{"back", "front"}, true}, {[]string{"gone"}, true}} {
		c := dkContainer("web", dkRunning)
		c.HostConfig.PortBindings = map[string][]dockerapi.PortBinding{"80/tcp": {{HostPort: "8400"}}}
		c.NetworkSettings.Ports, c.NetworkSettings.Networks = nil, map[string]*dockerapi.EndpointSettings{}
		for _, n := range tc.networks {
			c.NetworkSettings.Networks[n] = &dockerapi.EndpointSettings{NetworkID: dkID(n)}
		}
		h.docker.put(c)
		raw, err := h.dk().containerInspect().Handler.Read(context.Background(), h.env(""), json.RawMessage(`{"container":"web"}`))
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(raw), "unpublishedPorts"); got != tc.reported {
			t.Errorf("on %q unpublished ports are reported: %v, want %v", tc.networks, got, tc.reported)
		}
	}
}
