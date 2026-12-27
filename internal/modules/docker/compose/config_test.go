package compose

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// cpLoad reads testdata/<name>.json.
func cpLoad(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name+".json")) //nolint:gosec // G304: name is a constant of the calling test.
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func cpKeys(k ...string) []string { return k }

// TestCPParseScenarios parses real `docker compose config --format json`
// output, one file per scenario of testdata/capture.sh.
func TestCPParseScenarios(t *testing.T) {
	tests := []struct {
		name string
		want Config
	}{
		{"simple", Config{
			Name:    "simple",
			TopKeys: cpKeys("name", "networks", "services", "volumes"),
			Services: map[string]Service{
				"db": {Keys: cpKeys("command", "entrypoint", "image", "networks"), Image: "postgres:16",
					Networks: cpKeys("back")},
				"web": {
					Keys: cpKeys("command", "container_name", "entrypoint", "environment", "image", "labels", "networks",
						"ports", "volumes"),
					Image: "nginx:1.27", ContainerName: "simple-web", Networks: cpKeys("back", "front"),
					Volumes: cpKeys("data"), Labels: map[string]string{"com.example.tier": "front"}},
			},
			Networks: map[string]Object{
				"back": {Keys: cpKeys("internal", "ipam", "labels", "name"), Name: "simple_back",
					Labels: map[string]string{"com.example.net": "back"}},
				"front": {Keys: cpKeys("ipam", "name"), Name: "simple_front"},
			},
			Volumes: map[string]Object{
				"data": {Keys: cpKeys("labels", "name"), Name: "simple_data",
					Labels: map[string]string{"com.example.vol": "data"}},
			},
		}},
		{"build", Config{
			Name:    "build",
			TopKeys: cpKeys("name", "networks", "services"),
			Services: map[string]Service{
				"app":    {Keys: cpKeys("build", "command", "entrypoint", "networks"), Build: true, Networks: cpKeys("default")},
				"plain":  {Keys: cpKeys("command", "entrypoint", "image", "networks"), Image: "busybox:1.36", Networks: cpKeys("default")},
				"tagged": {Keys: cpKeys("build", "command", "entrypoint", "image", "networks"), Build: true, Image: "example/tagged:1", Networks: cpKeys("default")},
			},
			Networks: map[string]Object{"default": {Keys: cpKeys("ipam", "name"), Name: "build_default"}},
		}},
		{"provider", Config{
			Name:    "provider",
			TopKeys: cpKeys("name", "networks", "services"),
			Services: map[string]Service{
				"ext": {Keys: cpKeys("command", "entrypoint", "provider"), Provider: true},
				"web": {Keys: cpKeys("command", "entrypoint", "image", "networks"), Image: "nginx:1.27", Networks: cpKeys("default")},
			},
			Networks: map[string]Object{"default": {Keys: cpKeys("ipam", "name"), Name: "provider_default"}},
		}},
		{"profiles", Config{
			Name:    "profiles",
			TopKeys: cpKeys("name", "networks", "services"),
			Services: map[string]Service{
				"debug": {Keys: cpKeys("command", "entrypoint", "image", "networks", "profiles"), Image: "busybox:1.36", Networks: cpKeys("default")},
				"web":   {Keys: cpKeys("command", "entrypoint", "image", "networks"), Image: "nginx:1.27", Networks: cpKeys("default")},
			},
			Networks: map[string]Object{"default": {Keys: cpKeys("ipam", "name"), Name: "profiles_default"}},
		}},
		{"external", Config{
			Name:    "external",
			TopKeys: cpKeys("configs", "name", "networks", "secrets", "services", "volumes", "x-note"),
			Services: map[string]Service{
				"api": {Keys: cpKeys("command", "entrypoint", "image", "labels", "networks", "volumes"), Image: "nginx:1.27",
					Labels: map[string]string{"a": "b", "c": ""}, Networks: cpKeys("shared"), Volumes: cpKeys("plain")},
				"web": {Keys: cpKeys("command", "configs", "entrypoint", "image", "network_mode", "secrets", "volumes"),
					Image: "nginx:1.27", Volumes: cpKeys("ext", "other"), Configs: cpKeys("cfg"), Secrets: cpKeys("sec")},
			},
			Networks: map[string]Object{"shared": {Keys: cpKeys("external", "ipam", "name"), Name: "my-shared-net", External: true}},
			Volumes: map[string]Object{
				"ext":   {Keys: cpKeys("external", "name"), Name: "ext", External: true},
				"other": {Keys: cpKeys("external", "name"), Name: "real-other", External: true},
				"plain": {Keys: cpKeys("name"), Name: "external_plain"},
			},
			Configs: map[string]Object{"cfg": {Keys: cpKeys("content", "labels", "name"), Name: "external_cfg",
				Labels: map[string]string{"k": "v"}}},
			Secrets: map[string]Object{"sec": {Keys: cpKeys("environment", "name"), Name: "external_sec"}},
		}},
		{"include", Config{
			Name:    "include",
			TopKeys: cpKeys("name", "networks", "services"),
			Services: map[string]Service{
				"included": {Keys: cpKeys("command", "entrypoint", "image", "networks"), Image: "busybox:1.36", Networks: cpKeys("default")},
				"main":     {Keys: cpKeys("command", "entrypoint", "image", "networks"), Image: "nginx:1.27", Networks: cpKeys("default")},
			},
			Networks: map[string]Object{"default": {Keys: cpKeys("ipam", "name"), Name: "include_default"}},
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Parse(cpLoad(t, tc.name))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got  %+v\nwant %+v", got, tc.want)
			}
		})
	}
}

// TestCPParseRecordsUnknownKeys: members Parse does not read are recorded by
// name only, whatever their value.
func TestCPParseRecordsUnknownKeys(t *testing.T) {
	in := `{"name":"p","x-ext":1,"include":[{"path":"x"}],` +
		`"services":{"a":{"image":"i","zzz":{"deep":[1,2]},"extends":{"service":"b"}}},` +
		`"volumes":{"v":{"driver":"local","driver_opts":{"o":"1"}}}}`
	got, err := Parse([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	if want := cpKeys("include", "name", "services", "volumes", "x-ext"); !reflect.DeepEqual(got.TopKeys, want) {
		t.Errorf("TopKeys %v, want %v", got.TopKeys, want)
	}
	if want := cpKeys("extends", "image", "zzz"); !reflect.DeepEqual(got.Services["a"].Keys, want) {
		t.Errorf("service Keys %v, want %v", got.Services["a"].Keys, want)
	}
	if want := cpKeys("driver", "driver_opts"); !reflect.DeepEqual(got.Volumes["v"].Keys, want) {
		t.Errorf("volume Keys %v, want %v", got.Volumes["v"].Keys, want)
	}
}

func TestIncludes(t *testing.T) {
	const services = "services: {web: {image: nginx, labels: {include: a}}}\n"
	for file, want := range map[string]bool{
		services:                           false,
		"":                                 false,
		"# include: [a.yaml]\n" + services: false,
		"name: !reset null\n" + services:   false,
		"include: [a.yaml]\n" + services:   true,
		services + "\"include\":\n  - path: a.yaml\n": true,
		`{"services": {}, "include": ["a.yaml"]}`:     true,
		"  include: [a.yaml]\n":                       true,
		services + "---\ninclude: [a.yaml]\n":         true,
		"x-a: &a {include: [a.yaml]}\n<<: *a\n":       true,
		"services: [\n":                               true,
		"- a\n":                                       true,
	} {
		if got := Includes([]byte(file)); got != want {
			t.Errorf("Includes(%q) = %v, want %v", file, got, want)
		}
	}
}

func TestNeverPulled(t *testing.T) {
	got := NeverPulled([]byte("x-own: &own {pull_policy: never}\nservices:\n  a: {<<: *own, image: x}\n  b: {build: ., pull_policy: build}\n"+
		"  c: {pull_policy: always}\n  d: {image: x}\n  e: {pull_policy: \"${P:-never}\"}\n  f: {pull_policy: never}\n  g: {pull_policy: missing}\n"),
		[]byte("services: [\n"), []byte("services: {c: {pull_policy: never}, f: {pull_policy: always}}\n---\nservices: {a: {image: y}}\n"))
	for service, want := range map[string]bool{"a": true, "b": true, "c": true, "d": false, "e": false, "f": false, "g": false} {
		if got[service] != want {
			t.Errorf("service %s is never pulled: %t, want %t", service, got[service], want)
		}
	}
}

func TestBuiltHere(t *testing.T) {
	got, named := BuiltHere([]byte("services:\n  a: {build: .}\n  b: {build: ., image: x}\n  c: {image: x}\n  d: {build: ., extends: {service: c}}\n  e: {build: {context: e}}\n  f: {build: .}\n"),
		[]byte("services: {e: {image: y}, f: {ports: [80]}}\n"))
	if want := map[string]bool{"a": true, "f": true}; !reflect.DeepEqual(got, want) {
		t.Errorf("built here: %v, want %v", got, want)
	}
	if want := map[string]bool{"b": true, "d": true, "e": true}; !reflect.DeepEqual(named, want) {
		t.Errorf("built here under a name: %v, want %v", named, want)
	}
	if got, named := BuiltHere([]byte("services: {a: {build: .}, b: {build: ., image: x}}\n"), []byte("services: [\n")); len(got)+len(named) != 0 {
		t.Errorf("built here: %v and %v although a file is no YAML", got, named)
	}
}

// TestCPParseNamedVolumes: only mounts of type volume with a source count,
// once each.
func TestCPParseNamedVolumes(t *testing.T) {
	in := `{"services":{"a":{"volumes":[` +
		`{"type":"volume","source":"zed","target":"/z"},{"type":"volume","source":"alpha","target":"/a"},` +
		`{"type":"volume","source":"zed","target":"/z2"},{"type":"volume","target":"/anon"},` +
		`{"type":"bind","source":"/srv","target":"/s"},{"type":"tmpfs","target":"/t"},{"target":"/none"}]}}}`
	got, err := Parse([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	if want := cpKeys("alpha", "zed"); !reflect.DeepEqual(got.Services["a"].Volumes, want) {
		t.Errorf("Volumes %v, want %v", got.Services["a"].Volumes, want)
	}
}

// TestCPParseMemberPresence: build and provider count as present whatever
// their value, so a service cannot hide one behind an odd value.
func TestCPParseMemberPresence(t *testing.T) {
	got, err := Parse([]byte(`{"services":{"a":{"build":".","provider":{"type":"x"}},"b":{"build":null},"c":{"provider":null},"d":{}}}`))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][2]bool{"a": {true, true}, "b": {true, false}, "c": {false, true}, "d": {false, false}}
	for name, w := range want {
		if s := got.Services[name]; s.Build != w[0] || s.Provider != w[1] {
			t.Errorf("service %s: Build %v Provider %v, want %v %v", name, s.Build, s.Provider, w[0], w[1])
		}
	}
}

// TestCPParseContainerRefs: the containers a service names through
// network_mode, pid, ipc, volumes_from and external_links, in the shapes
// `docker compose config --format json` prints them. Service references
// (service:<name> and bare volumes_from entries) name no container.
func TestCPParseContainerRefs(t *testing.T) {
	in := `{"services":{` +
		`"web":{"image":"nginx:1.27","network_mode":"container:netbox","pid":"container:pidbox","ipc":"container:ipcbox",` +
		`"volumes_from":["container:volbox:ro","container:volbox2","db","db:rw","container:netbox"],` +
		`"external_links":["linkbox:alias","plainbox","pidbox"]},` +
		`"db":{"image":"postgres:16","pid":"host","ipc":"shareable"},` +
		`"side":{"image":"busybox:1.36","network_mode":"service:db","ipc":"service:db"},` +
		`"empty":{"network_mode":"container:","volumes_from":["container:"],"external_links":[""]}}}`
	got, err := Parse([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		"web":   cpKeys("ipcbox", "linkbox", "netbox", "pidbox", "plainbox", "volbox", "volbox2"),
		"db":    nil,
		"side":  nil,
		"empty": nil,
	}
	for name, w := range want {
		if refs := got.Services[name].ContainerRefs; !reflect.DeepEqual(refs, w) {
			t.Errorf("service %s: ContainerRefs %q, want %q", name, refs, w)
		}
	}

	rejects := []struct{ name, in string }{
		{"network_mode is a number", `{"services":{"a":{"network_mode":1}}}`},
		{"pid is a bool", `{"services":{"a":{"pid":true}}}`},
		{"ipc is null", `{"services":{"a":{"ipc":null}}}`},
		{"volumes_from is a string", `{"services":{"a":{"volumes_from":"container:x"}}}`},
		{"a volumes_from entry is a number", `{"services":{"a":{"volumes_from":[1]}}}`},
		{"external_links is an object", `{"services":{"a":{"external_links":{}}}}`},
		{"an external_links entry is null", `{"services":{"a":{"external_links":[null]}}}`},
	}
	for _, tc := range rejects {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := Parse([]byte(tc.in)); err == nil || !strings.HasPrefix(err.Error(), "compose:") {
				t.Errorf("Parse(%s) = %+v, %v; want an error starting with \"compose:\"", tc.in, got, err)
			}
		})
	}
}

// TestCPParseFiles: the configs and secrets each service is given, and the file
// of each that has one.
func TestCPParseFiles(t *testing.T) {
	got, err := Parse([]byte(`{"services":{"a":{"configs":[{"source":"c"},{"source":"b","target":"/etc/b"},{"source":"c","target":"/x"}],"secrets":[{"source":"s"}]},"b":{}},` +
		`"configs":{"b":{"name":"p_b","file":"/srv/b.conf"},"c":{"name":"p_c","content":"x"}},"secrets":{"s":{"name":"p_s","environment":"PW"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if s := got.Services["a"]; !reflect.DeepEqual(s.Configs, cpKeys("b", "c")) || !reflect.DeepEqual(s.Secrets, cpKeys("s")) {
		t.Errorf("service a is given the configs %q and the secrets %q", s.Configs, s.Secrets)
	}
	if got.Configs["b"].File != "/srv/b.conf" || got.Configs["c"].File != "" || got.Secrets["s"].File != "" {
		t.Errorf("configs %+v, secrets %+v; want the file of b alone", got.Configs, got.Secrets)
	}
	for _, in := range []string{`{"configs":{}}`, `{"configs":["c"]}`, `{"secrets":[{"source":1}]}`} {
		if got, err := Parse([]byte(`{"services":{"a":` + in + `}}`)); err == nil {
			t.Errorf("Parse of the service %s = %+v, want an error", in, got)
		}
	}
	if got, err := Parse([]byte(`{"configs":{"c":{"file":1}}}`)); err == nil {
		t.Errorf("Parse of a config whose file is a number = %+v, want an error", got)
	}
}

// TestNetworkHashes: Compose 5.1.4 labelled the network it made from this
// output of its own with the hash.
func TestNetworkHashes(t *testing.T) {
	const want = "5bf968850a09f7d19d16c0de7685553531acb722459c23b0c993847da0b806a4"
	in := `{
  "networks": {
    "n": {
      "name": "m12fxds-x7_n",
      "ipam": {},
      "attachable": true,
      "labels": {
        "a": "$$b \u003c\u0026\u003e"
      }
    }
  },
  "services": {}
}`
	got, err := NetworkHashes([]byte(in))
	if err != nil || len(got) != 1 || got["n"] != want {
		t.Errorf("NetworkHashes = %v, %v; want %s", got, err, want)
	}
	if got, err := NetworkHashes([]byte(`{"services":{}}`)); err != nil || len(got) != 0 {
		t.Errorf("NetworkHashes without a network = %v, %v", got, err)
	}
	if _, err := NetworkHashes([]byte(`{"networks":[]}`)); err == nil {
		t.Error("NetworkHashes read a list of networks")
	}
}

// TestCPParseScaleAndShares: how many containers a service declares, by its
// scale or its deploy section, and the services whose network, processes or IPC
// it uses, as `docker compose config --format json` prints them.
func TestCPParseScaleAndShares(t *testing.T) {
	in := `{"services":{` +
		`"plain":{"image":"i","network_mode":"host"},"none":{"scale":0},"three":{"deploy":{"replicas":3,"resources":{},"placement":{}}},` +
		`"both":{"scale":2,"deploy":{"replicas":2}},"limits":{"deploy":{"resources":{"limits":{"memory":"1"}}}},` +
		`"shares":{"network_mode":"service:plain","pid":"service:none","ipc":"service:plain"}}}`
	got, err := Parse([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]int{"plain": 1, "none": 0, "three": 3, "both": 2, "limits": 1, "shares": 1} {
		if n := got.Services[name].Containers(); n != want {
			t.Errorf("service %s declares %d containers, want %d", name, n, want)
		}
	}
	for name, want := range map[string][]string{"plain": nil, "shares": cpKeys("none", "plain")} {
		if s := got.Services[name].Shares; !reflect.DeepEqual(s, want) {
			t.Errorf("service %s shares with %q, want %q", name, s, want)
		}
	}
	for _, in := range []string{`{"scale":"2"}`, `{"scale":-1}`, `{"scale":1.5}`, `{"deploy":[]}`, `{"deploy":{"replicas":"2"}}`} {
		if got, err := Parse([]byte(`{"services":{"a":` + in + `}}`)); err == nil {
			t.Errorf("Parse of the service %s = %+v, want an error", in, got)
		}
	}
}

func TestCPParseRejects(t *testing.T) {
	tests := []struct{ name, in string }{
		{"empty input", ``},
		{"an array", `[]`},
		{"a string", `"x"`},
		{"two objects", `{"name":"a"} {"name":"b"}`},
		{"trailing garbage", `{"name":"a"}x`},
		{"truncated", `{"name":"a"`},
		{"duplicate top-level key", `{"name":"a","name":"b"}`},
		{"duplicate service", `{"services":{"a":{"image":"x"},"a":{"image":"y"}}}`},
		{"duplicate service key", `{"services":{"a":{"image":"x","image":"y"}}}`},
		{"name is a number", `{"name":3}`},
		{"name is null", `{"name":null}`},
		{"services is an array", `{"services":[]}`},
		{"a service is an array", `{"services":{"a":[]}}`},
		{"image is a number", `{"services":{"a":{"image":1}}}`},
		{"image is null", `{"services":{"a":{"image":null}}}`},
		{"container_name is a bool", `{"services":{"a":{"container_name":true}}}`},
		{"service networks is an array", `{"services":{"a":{"networks":["x"]}}}`},
		{"service labels value is a number", `{"services":{"a":{"labels":{"k":1}}}}`},
		{"service labels is an array", `{"services":{"a":{"labels":["k=v"]}}}`},
		{"service volumes is an object", `{"services":{"a":{"volumes":{}}}}`},
		{"a service volume is a string", `{"services":{"a":{"volumes":["/a:/b"]}}}`},
		{"a service volume type is a number", `{"services":{"a":{"volumes":[{"type":1}]}}}`},
		{"a service volume source is an object", `{"services":{"a":{"volumes":[{"type":"volume","source":{}}]}}}`},
		{"networks is an array", `{"networks":[]}`},
		{"a secret is a number", `{"secrets":{"s":1}}`},
		{"external is a string", `{"volumes":{"v":{"external":"yes"}}}`},
		{"external is an object", `{"volumes":{"v":{"external":{"name":"x"}}}}`},
		{"object name is a number", `{"volumes":{"v":{"name":1}}}`},
		{"object labels is an array", `{"networks":{"n":{"labels":[]}}}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := Parse([]byte(tc.in)); err == nil || !strings.HasPrefix(err.Error(), "compose:") {
				t.Errorf("Parse(%s) = %+v, %v; want an error starting with \"compose:\"", tc.in, got, err)
			}
		})
	}
}

func TestCPParseSizeLimit(t *testing.T) {
	doc := []byte(`{"name":"x"}`)
	at := make([]byte, MaxConfigBytes)
	copy(at, doc)
	for i := len(doc); i < len(at); i++ {
		at[i] = ' '
	}
	if c, err := Parse(at); err != nil || c.Name != "x" {
		t.Errorf("a configuration of exactly MaxConfigBytes: %+v, %v", c, err)
	}
	if _, err := Parse(append(at, ' ')); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Errorf("a configuration of MaxConfigBytes+1: error %v, want one saying it exceeds the limit", err)
	}
}

func TestCPImageName(t *testing.T) {
	tests := []struct {
		project, service string
		s                Service
		want             string
	}{
		{"web", "app", Service{Image: "nginx:1.27"}, "nginx:1.27"},
		{"web", "app", Service{Image: "example/tagged:1", Build: true}, "example/tagged:1"},
		{"web", "app", Service{Build: true}, "web-app"},
		{"my-proj", "db", Service{}, "my-proj-db"},
	}
	for _, tc := range tests {
		if got := ImageName(tc.project, tc.service, tc.s); got != tc.want {
			t.Errorf("ImageName(%q, %q, %+v) = %q, want %q", tc.project, tc.service, tc.s, got, tc.want)
		}
	}
}
