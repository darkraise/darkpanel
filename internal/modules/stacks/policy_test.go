package stacks

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine"
	"github.com/darkraise/darkpanel/internal/modules/docker/update"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// policyRepo is a checkout holding testdata/policy/<name>.yaml as
// compose.yaml, its @REPO@ and @DATA@ placeholders replaced, a file
// outside the checkout, and the link symlink pointing at it.
func policyRepo(t *testing.T, name string) (repo, data string) {
	t.Helper()
	base := t.TempDir()
	repo, data = filepath.Join(base, "shop", "repo"), filepath.Join(base, "shop", "data")
	outside := filepath.Join(base, "outside.yaml")
	for _, d := range []string{repo, data} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(filepath.Join("testdata", "policy", name+".yaml")) //nolint:gosec // G304: the test's own data
	if err != nil {
		t.Fatal(err)
	}
	text := strings.NewReplacer("@REPO@", repo, "@DATA@", data).Replace(string(raw))
	write := func(path, body string) {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil { //nolint:gosec // G703: the test's own temporary tree
			t.Fatal(err)
		}
	}
	write(filepath.Join(repo, "compose.yaml"), text)
	write(outside, "services:\n  base:\n    image: nginx:1\n")
	if err := os.Symlink(outside, filepath.Join(repo, "link")); err != nil {
		t.Fatal(err)
	}
	return repo, data
}

// checkRaw is CheckRaw with all the time it needs.
func checkRaw(t *testing.T, repoDir, projectDir string, files []string, dataDir string) (map[string][]byte, []Violation) {
	t.Helper()
	checked, vs, err := CheckRaw(context.Background(), repoDir, projectDir, files, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	return checked, vs
}

func TestPolicyRefusals(t *testing.T) {
	for name, want := range map[string]Violation{
		"privileged":                {Service: "web", Key: "privileged"},
		"cap_add":                   {Service: "web", Key: "cap_add"},
		"devices":                   {Service: "web", Key: "devices"},
		"pid":                       {Service: "web", Key: "pid"},
		"ipc":                       {Service: "web", Key: "ipc"},
		"cgroup":                    {Service: "web", Key: "cgroup"},
		"post_start":                {Service: "web", Key: "post_start"},
		"pre_stop":                  {Service: "web", Key: "pre_stop"},
		"build":                     {Service: "web", Key: "build"},
		"provider":                  {Service: "web", Key: "provider"},
		"network_mode":              {Service: "web", Key: "network_mode"},
		"volumes_from":              {Service: "web", Key: "volumes_from"},
		"security_opt":              {Service: "web", Key: "security_opt"},
		"deploy_devices":            {Service: "web", Key: "deploy.resources.reservations.devices"},
		"volume_name":               {Key: "volumes.db.name"},
		"volume_external":           {Key: "volumes.db.external"},
		"volume_driver_opts":        {Key: "volumes.db.driver_opts"},
		"network_name":              {Key: "networks.back.name"},
		"network_ipam":              {Key: "networks.back.ipam"},
		"network_driver_opts":       {Key: "networks.back.driver_opts"},
		"network_external":          {Key: "networks.other.external"},
		"secret_key":                {Key: "secrets.s.external"},
		"config_key":                {Key: "configs.c.template_driver"},
		"include_project_directory": {Key: "include[0].project_directory"},
		"include_no_path":           {Key: "include[0].path"},
		"net_aliases":               {Service: "web", Key: "networks.default.aliases"},
		"net_ipv4_address":          {Service: "web", Key: "networks.default.ipv4_address"},
		"net_ipv6_address":          {Service: "web", Key: "networks.default.ipv6_address"},
		"net_mac_address":           {Service: "web", Key: "networks.default.mac_address"},
		"net_driver_opts":           {Service: "web", Key: "networks.default.driver_opts"},
		"service_name":              {Service: "darkpanel-db", Key: "name"},
		"container_name":            {Service: "web", Key: "container_name"},
		"hostname":                  {Service: "web", Key: "hostname"},
		"dollar_include":            {Key: "include[0].path"},
		"dollar_extends":            {Service: "web", Key: "extends.file"},
		"dollar_env_file":           {Service: "web", Key: "env_file"},
		"dollar_secret_file":        {Key: "secrets.s.file"},
		"dollar_config_file":        {Key: "configs.c.file"},
		"docker_sock":               {Service: "web", Key: "volumes[0]"},
		"data_root":                 {Service: "web", Key: "volumes[0]"},
		"data_deep":                 {Service: "web", Key: "volumes[0]"},
		"data_deep_readonly":        {Service: "web", Key: "volumes[0]"},
		"srv_writable":              {Service: "web", Key: "volumes[0]"},
		"etc_readonly":              {Service: "web", Key: "volumes[0]"},
		"dotdot_env_file":           {Service: "web", Key: "env_file"},
		"dotdot_include":            {Key: "include[0].path"},
		"dotdot_extends":            {Service: "web", Key: "extends.file"},
		"dotdot_secret_file":        {Key: "secrets.s.file"},
		"dotdot_config_file":        {Key: "configs.c.file"},
		"home_env_file":             {Service: "web", Key: "env_file"},
		"home_secret_file":          {Key: "secrets.s.file"},
		"home_config_file":          {Key: "configs.c.file"},
		"link_env_file":             {Service: "web", Key: "env_file"},
		"link_include":              {Key: "include[0].path"},
		"link_extends":              {Service: "web", Key: "extends.file"},
		"link_secret_file":          {Key: "secrets.s.file"},
		"link_config_file":          {Key: "configs.c.file"},
		"link_bind_ro":              {Service: "web", Key: "volumes[0]"},
		"second_document":           {Service: "web", Key: "privileged"},
		"logging_syslog":            {Service: "web", Key: "logging.driver"},
	} {
		t.Run(name, func(t *testing.T) {
			repo, data := policyRepo(t, name)
			want.File = "compose.yaml"
			_, got := checkRaw(t, repo, repo, []string{"compose.yaml"}, data)
			if !slices.Contains(got, want) {
				t.Errorf("violations %v, want %v among them", got, want)
			}
		})
	}
}

// acceptRepo is a checkout of testdata/policy/accept.yaml with every file
// it names.
func acceptRepo(t *testing.T) (repo, data string) {
	t.Helper()
	repo, data = policyRepo(t, "accept")
	for rel, body := range map[string]string{
		"inc.yaml":  "services:\n  inc:\n    image: redis:7\n",
		"inc2.yaml": "services:\n  inc2:\n    image: redis:7\n    env_file: app.env\n",
		"base.yaml": "services:\n  base:\n    image: alpine:3\n    volumes:\n      - ./conf:/conf:ro\n",
		"app.env":   "A=1\n", "s.txt": "s\n",
	} {
		if err := os.WriteFile(filepath.Join(repo, rel), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return repo, data
}

func TestPolicyAccepts(t *testing.T) {
	repo, data := acceptRepo(t)
	if _, got := checkRaw(t, repo, repo, []string{"compose.yaml"}, data); len(got) != 0 {
		t.Errorf("raw violations %v, want none", got)
	}
	raw, err := os.ReadFile(filepath.Join("testdata", "policy", "resolved.json"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := strings.NewReplacer("@REPO@", repo, "@DATA@", data).Replace(string(raw))
	if got := CheckResolved([]byte(cfg), repo, data); len(got) != 0 {
		t.Errorf("resolved violations %v, want none", got)
	}

	t.Run("resolved refusals", func(t *testing.T) {
		for _, tc := range []struct {
			from, to string
			want     Violation
		}{
			{`"source": "` + data + `/db"`, `"source": "` + data + `"`, Violation{Service: "web", Key: "volumes[0]"}},
			{`"source": "` + data + `/db"`, `"source": "/var/run/docker.sock"`, Violation{Service: "web", Key: "volumes[0]"}},
			{`"source": "` + data + `/db"`, `"source": "` + data + `/db/x"`, Violation{Service: "web", Key: "volumes[0]"}},
			{`"source": "` + repo + `/conf"`, `"source": "/etc"`, Violation{Service: "web", Key: "volumes[1]"}},
			{`"source": "` + repo + `/conf"`, `"source": "` + data + `/db/x"`, Violation{Service: "web", Key: "volumes[1]"}},
			{`"name": "shop_vol"`, `"name": "other_vol"`, Violation{Key: "volumes.vol.name"}},
			{`"name": "shop_default"`, `"name": "other_default"`, Violation{Key: "networks.default.name"}},
			{`"file": "` + repo + `/s.txt"`, `"file": "/etc/shadow"`, Violation{Key: "secrets.s.file"}},
			{`"placement": {}`, `"placement": {"constraints": ["node.role==manager"]}`, Violation{Service: "web", Key: "deploy.placement"}},
			{`"image": "nginx:1",`, `"image": "nginx:1", "privileged": true,`, Violation{Service: "web", Key: "privileged"}},
		} {
			if !strings.Contains(cfg, tc.from) {
				t.Fatalf("fixture has no %s", tc.from)
			}
			got := CheckResolved([]byte(strings.Replace(cfg, tc.from, tc.to, 1)), repo, data)
			if !slices.Contains(got, tc.want) {
				t.Errorf("%s: violations %v, want %v", tc.to, got, tc.want)
			}
		}
	})
}

// A container writes below its data subdirectory while the policy is checked
// and until the up. A link there that leads into the checkout for the check can
// lead anywhere afterwards, so no path through the data directory passes.
func TestPolicyRefusesAWayThroughTheData(t *testing.T) {
	repo, data := acceptRepo(t)
	if err := os.MkdirAll(filepath.Join(data, "db"), 0o750); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"app.env", "inc.yaml", "base.yaml", "s.txt", "compose.yaml"} {
		if err := os.Symlink(filepath.Join(repo, name), filepath.Join(data, "db", name)); err != nil {
			t.Fatal(err)
		}
	}
	service := "services:\n  web:\n    image: nginx:1\n"
	// The last two read as a path in the checkout. Compose opens an absolute
	// path as it is written, so the kernel follows a link before the "..".
	for _, way := range []string{data + "/db/", "../data/db/", data + "/db/link/../../../repo/", data + "/../repo/"} {
		for name, c := range map[string]struct {
			body string
			want Violation
		}{
			"env_file":       {service + "    env_file: " + way + "app.env\n", Violation{Service: "web", Key: "env_file"}},
			"include":        {"include: [" + way + "inc.yaml]\n" + service, Violation{Key: "include[0].path"}},
			"extends":        {"services:\n  web:\n    extends: {file: " + way + "base.yaml, service: base}\n", Violation{Service: "web", Key: "extends.file"}},
			"secret":         {service + "secrets:\n  s: {file: " + way + "s.txt}\n", Violation{Key: "secrets.s.file"}},
			"config":         {service + "configs:\n  c: {file: " + way + "s.txt}\n", Violation{Key: "configs.c.file"}},
			"read-only bind": {service + "    volumes: [\"" + way + "s.txt:/x:ro\"]\n", Violation{Service: "web", Key: "volumes[0]"}},
		} {
			c.want.File = "compose.yaml"
			if err := os.WriteFile(filepath.Join(repo, "compose.yaml"), []byte(c.body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, got := checkRaw(t, repo, repo, []string{"compose.yaml"}, data); !slices.Contains(got, c.want) {
				t.Errorf("%s through %s: violations %v, want %v among them", name, way, got, c.want)
			}
		}
	}
	for _, source := range []string{data + `/db/s.txt","read_only":true`, data + `/db/link/../../../repo/s.txt","read_only":true`, data + `/db/link/../../other"`} {
		resolved := `{"name":"shop","services":{"web":{"image":"x","volumes":[{"type":"bind","target":"/x","source":"` + source + `}]}}}`
		if got := CheckResolved([]byte(resolved), repo, data); !slices.Contains(got, Violation{Service: "web", Key: "volumes[0]"}) {
			t.Errorf("source %s: resolved violations %v, want the bind among them", source, got)
		}
	}
}

// Compose gives a tag of its own a meaning: it drops a key tagged !reset, and
// what a merge gives in its place counts.
func TestPolicyRefusesTags(t *testing.T) {
	repo, data := acceptRepo(t)
	for name, c := range map[string]struct{ body, tag string }{
		"an env_file":            {"services:\n  web:\n    image: nginx:1\n    <<: {env_file: ../../other/.env}\n    env_file: !reset app.env\n", "!reset"},
		"an include":             {"include:\n  - <<: {path: ../data/db/inc.yaml}\n    path: !reset inc.yaml\nservices: {web: {image: nginx:1}}\n", "!reset"},
		"an extends":             {"services:\n  web:\n    extends:\n      <<: {file: ../data/db/base.yaml}\n      file: !reset base.yaml\n      service: base\n", "!reset"},
		"through an alias":       {"x-a: &a !reset app.env\nservices:\n  web:\n    image: nginx:1\n    <<: {env_file: ../../other/.env}\n    env_file: *a\n", "!reset"},
		"inside an override":     {"services:\n  web:\n    image: nginx:1\n    ports: !override [\"80\"]\n", "!override"},
		"by a handle":            {"%TAG !r! !re\n---\nservices:\n  web:\n    image: nginx:1\n    ports: !r!set [\"80\"]\n", "!reset"},
		"written out":            {"services:\n  web:\n    image: nginx:1\n    ports: !<!reset> [\"80\"]\n", "!reset"},
		"percent-encoded":        {"services:\n  web:\n    image: nginx:1\n    ports: !%72eset [\"80\"]\n", "!reset"},
		"one Compose lacks":      {"services:\n  web:\n    image: !mine nginx:1\n", "!mine"},
		"one of YAML's own":      {"services:\n  web:\n    image: !!str nginx:1\n", ""},
		"in an included file":    {"include: [tagged.yaml]\nservices: {web: {image: nginx:1}}\n", "!reset"},
		"in the second document": {"services:\n  web:\n    image: nginx:1\n---\nservices:\n  web:\n    ports: !reset []\n", "!reset"},
	} {
		t.Run(name, func(t *testing.T) {
			for rel, body := range map[string]string{"compose.yaml": c.body, "tagged.yaml": "services:\n  inc:\n    image: !reset redis:7\n"} {
				if err := os.WriteFile(filepath.Join(repo, rel), []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var want []Violation
			if c.tag != "" {
				want = []Violation{{File: "compose.yaml", Key: "YAML tag " + c.tag}}
			}
			if name == "in an included file" {
				want[0].File = "tagged.yaml"
			}
			if _, got := checkRaw(t, repo, repo, []string{"compose.yaml"}, data); !slices.Equal(got, want) {
				t.Errorf("violations %v, want %v", got, want)
			}
		})
	}
}

// Compose ignores the version of a file, and refuses one that is no plain
// value.
func TestPolicyVersion(t *testing.T) {
	repo, data := policyRepo(t, "accept")
	for version, accepted := range map[string]bool{`"3.8"`: true, "3.8": true, "3": true, "{a: 1}": false, "[3]": false, "true": false} {
		body := "version: " + version + "\nservices:\n  web:\n    image: nginx:1\n"
		if err := os.WriteFile(filepath.Join(repo, "compose.yaml"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		_, got := checkRaw(t, repo, repo, []string{"compose.yaml"}, data)
		if refused := slices.Contains(got, Violation{File: "compose.yaml", Key: "version"}); refused == accepted || accepted && len(got) != 0 {
			t.Errorf("version %s: violations %v, accepted want %t", version, got, accepted)
		}
	}
}

// Which entries of ports Compose 5.1.4 takes: a text, a whole number, however it
// is written, and a mapping.
func TestPolicyPorts(t *testing.T) {
	repo, data := policyRepo(t, "accept")
	for ports, accepted := range map[string]bool{
		`3000`: true, `80, 443`: true, `0x50`: true, `0o120`: true, `1_000`: true, `"3000"`: true, `80:80`: true, `'80', 443, {target: 80}`: true,
		`3000.5`: false, `3000.0`: false, `08080`: false, `1e3`: false, `true`: false, `[80]`: false, `2026-12-22`: false, `12345678901234567890`: false,
	} {
		body := "services:\n  web:\n    image: nginx:1\n    ports: [" + ports + "]\n"
		if err := os.WriteFile(filepath.Join(repo, "compose.yaml"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		_, got := checkRaw(t, repo, repo, []string{"compose.yaml"}, data)
		want := []Violation{}
		if !accepted {
			want = []Violation{{File: "compose.yaml", Service: "web", Key: "ports[0]"}}
		}
		if !slices.Equal(got, want) {
			t.Errorf("ports: [%s]: violations %v, want %v", ports, got, want)
		}
	}
}

// Darkpanel leaves an object alone that carries core.LabelModule: it is that
// module's. A stack gives no object of its own that label, however its files
// write it. Docker takes a container's from its image unless the container has
// one, so each service gets an empty one.
func TestPolicyTakesTheModuleLabel(t *testing.T) {
	const label = core.LabelModule
	const built = `["a=b", "${K:-darkpanel.module}=databases"]`
	for name, c := range map[string]struct {
		key  string // the labels of each object, as its last key
		want any
	}{
		"a mapping":                   {"    labels: {a: b, darkpanel.module: databases}\n", map[string]any{"a": "b", label: ""}},
		"a mapping without it":        {"    labels: {a: b}\n", map[string]any{"a": "b", label: ""}},
		"an empty key":                {"    labels:\n", map[string]any{label: ""}},
		"no key":                      {"", map[string]any{label: ""}},
		"a list":                      {"    labels: [darkpanel.module=databases, a=b, darkpanel.module]\n", []any{"a=b", label + "="}},
		"a list that builds the name": {"    labels: " + built + "\n", []any{"a=b", "${K:-darkpanel.module}=databases", label + "="}},
	} {
		t.Run(name, func(t *testing.T) {
			repo, data := policyRepo(t, "accept")
			text := []byte("services:\n  web:\n    image: nginx:1\n" + c.key + "volumes:\n  v:\n    driver: local\n" + c.key +
				"networks:\n  n:\n    driver: bridge\n" + c.key)
			// The second round reads what the first wrote, as the next plan does.
			for range 2 {
				if err := os.WriteFile(filepath.Join(repo, "compose.yaml"), text, 0o600); err != nil {
					t.Fatal(err)
				}
				checked, vs := checkRaw(t, repo, repo, []string{"compose.yaml"}, data)
				if len(vs) > 0 {
					t.Fatalf("violations %v, want none", vs)
				}
				text = checked["compose.yaml"]
				docs, err := decodeYAML(text)
				if err != nil {
					t.Fatal(err)
				}
				doc, _ := asMap(docs[0])
				for section, object := range map[string]string{"services": "web", "volumes": "v", "networks": "n"} {
					all, _ := asMap(doc[section])
					o, _ := asMap(all[object])
					want := c.want
					if section != "services" && c.key == "" {
						want = nil // No image gives a volume or a network a label.
					}
					if !reflect.DeepEqual(o["labels"], want) {
						t.Errorf("%s of %s: labels %#v, want %#v", object, section, o["labels"], want)
					}
				}
			}
		})
	}

	t.Run("as Compose resolves it", func(t *testing.T) {
		run := machineCompose(t)
		repo, data := policyRepo(t, "accept")
		for rel, body := range map[string]string{
			"compose.yaml": "include: [inc.yaml]\nx-a: &a\n  labels: {darkpanel.module: npm}\nservices:\n  plain:\n    image: nginx:1\n    volumes: [\"vol:/v\"]\n" +
				"  merged:\n    <<: *a\n    image: nginx:1\n  built:\n    image: nginx:1\n    labels: " + built + "\n" +
				"  child:\n    extends: {service: built}\n    labels: {c: d}\n  other:\n    extends: {file: base.yaml, service: base}\n" +
				"volumes:\n  vol: {labels: {darkpanel.module: npm}}\nnetworks:\n  default: {labels: " + built + "}\n",
			"second.yaml": "services:\n  plain:\n    labels: " + built + "\n",
			"inc.yaml":    "services:\n  inc:\n    image: nginx:1\n    labels: [darkpanel.module=npm]\n  silent:\n    image: nginx:1\n",
			"base.yaml":   "services:\n  base:\n    image: nginx:1\n    labels: " + built + "\n",
		} {
			if err := os.WriteFile(filepath.Join(repo, rel), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		checked, vs := checkRaw(t, repo, repo, []string{"compose.yaml", "second.yaml"}, data)
		if len(vs) > 0 {
			t.Fatalf("violations %v, want none", vs)
		}
		for rel, text := range checked {
			if err := os.WriteFile(filepath.Join(repo, rel), text, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		p := update.Project{Name: "shop", Dir: repo, Files: []string{filepath.Join(repo, "compose.yaml"), filepath.Join(repo, "second.yaml")}}
		res, err := run.Run(context.Background(), core.Cmd{Path: update.DockerPath, Args: p.Args("config", "--format", "json")})
		if err != nil || res.ExitCode != 0 {
			t.Fatalf("config: %v, status %d: %s", err, res.ExitCode, res.Stderr)
		}
		if vs := CheckResolved(res.Stdout, repo, data); len(vs) > 0 {
			t.Errorf("violations %v in the resolved configuration, want none", vs)
		}
		type object struct {
			Labels map[string]string `json:"labels"`
		}
		var cfg struct {
			Services map[string]object `json:"services"`
			Volumes  map[string]object `json:"volumes"`
			Networks map[string]object `json:"networks"`
		}
		if err := json.Unmarshal(res.Stdout, &cfg); err != nil {
			t.Fatal(err)
		}
		if len(cfg.Services) != 7 || len(cfg.Volumes) != 1 || len(cfg.Networks) != 1 {
			t.Fatalf("config has %+v, want seven services, a volume and a network", cfg)
		}
		for _, all := range []map[string]object{cfg.Services, cfg.Volumes, cfg.Networks} {
			for name, o := range all {
				if got, ok := o.Labels[label]; !ok || got != "" {
					t.Errorf("%s has the labels %q, want an empty %s", name, o.Labels, label)
				}
			}
		}
	})

	t.Run("in the resolved configuration", func(t *testing.T) {
		repo, data := policyRepo(t, "accept")
		for value, refused := range map[string]bool{`"npm"`: true, `""`: false, `null`: false} {
			labels := `"labels":{"a":"b","` + label + `":` + value + `}`
			got := CheckResolved([]byte(`{"name":"shop","services":{"web":{"image":"x",`+labels+`}},"volumes":{"v":{"name":"shop_v",`+labels+
				`}},"networks":{"n":{"name":"shop_n",`+labels+`}}}`), repo, data)
			want := []Violation{}
			if refused {
				want = []Violation{{Key: "networks.n.labels." + label}, {Service: "web", Key: "labels." + label}, {Key: "volumes.v.labels." + label}}
			}
			if !slices.Equal(got, want) {
				t.Errorf("%s: violations %v, want %v", value, got, want)
			}
		}
	})
}

func TestRefusalNamesNoValue(t *testing.T) {
	repo, data := policyRepo(t, "privileged")
	body := "services:\n  web:\n    image: nginx:1\n    env_file: ${S3CRET}/x.env\n    volumes:\n      - /srv/S3CRET:/x\n" +
		"secrets:\n  s:\n    environment: S3CRET\n    file: /S3CRET\n"
	if err := os.WriteFile(filepath.Join(repo, "compose.yaml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	_, got := checkRaw(t, repo, repo, []string{"compose.yaml"}, data)
	if len(got) < 3 {
		t.Fatalf("violations %v, want the env_file, the bind and the secret file", got)
	}
	resolved := CheckResolved([]byte(`{"name":"shop","services":{"web":{"image":"x","volumes":[{"type":"bind","source":"/srv/S3CRET","target":"/x"}]}}}`),
		repo, data)
	for _, v := range append(got, resolved...) {
		if strings.Contains(v.String(), "S3CRET") {
			t.Errorf("violation %q names a value", v)
		}
	}
	err := restricted(append(got, resolved...))
	if e := errcode.From(err); e.Code != errcode.StacksRestricted || strings.Contains(e.Error(), "S3CRET") ||
		!strings.Contains(e.Error(), "compose.yaml: service web: env_file") {
		t.Errorf("refusal %v, want stacks.restricted naming the file, service and key and no value", err)
	}
}

// Trust does not mend a file that is no YAML, so its refusal does not speak of it.
func TestRefusalOfBrokenYAML(t *testing.T) {
	err := restricted([]Violation{{File: "compose.yaml", Service: "web", Key: "privileged"}, {File: "b.yaml", Key: "not valid YAML near line 4"}})
	if e := errcode.From(err); e.Code != errcode.DockerComposeUnavailable || !core.IsDefinite(err) ||
		e.Detail != "b.yaml is not valid YAML near line 4; correct it in the repository" {
		t.Errorf("refusal %v", err)
	}
}

// Trust does not have Darkpanel build an image, so nobody is told to give it for that.
func TestRefusalOfABuild(t *testing.T) {
	build := Violation{File: "compose.yaml", Service: "web", Key: "build"}
	alone := errcode.From(restricted([]Violation{build})).Detail
	if !strings.Contains(alone, "service web: build; "+noBuilds) || strings.Contains(alone, "an admin can trust") {
		t.Errorf("refusal of a build alone %q", alone)
	}
	both := errcode.From(restricted([]Violation{build, {File: "compose.yaml", Service: "web", Key: "privileged"}})).Detail
	if !strings.Contains(both, noBuilds) || !strings.HasSuffix(both, "; an admin can trust the stack to lift the rest") {
		t.Errorf("refusal of a build and another key %q", both)
	}
}

// silentDocker does not answer, and its error holds the image that was asked for.
type silentDocker struct{ dockerAPI }

func (silentDocker) InspectImage(_ context.Context, ref string) (dockerapi.ImageInspect, error) {
	return dockerapi.ImageInspect{}, fmt.Errorf("dockerapi: GET /images/%s/json: %w", ref, dockerapi.ErrUnavailable)
}

func TestABuildWithoutDockerKeepsTheImageBack(t *testing.T) {
	m := module{d: deps{docker: silentDocker{}}}
	_, err := m.builds(t.Context(), "shop", []byte(`{"services":{"web":{"image":"registry.example/s3cret:1","build":{}}}}`))
	if e := errcode.From(err); e.Code != errcode.Unavailable || !strings.Contains(e.Detail, "service web") || strings.Contains(err.Error(), "s3cret") {
		t.Errorf("err = %v, want the service named and not its image", err)
	}
}

func TestRefusalFields(t *testing.T) {
	err := restricted([]Violation{
		{File: "compose.yaml", Service: "web", Key: "network_mode"},
		{File: "compose.yaml", Service: "a/b~c", Key: "volumes[0].type"},
		{File: "more/extra.yaml", Key: "volumes.data.driver"},
		{Key: "networks.front.name"},
		{File: "compose.yaml", Key: "include[0].path"},
		{File: "compose.yaml", Key: "unreadable"},
	})
	want := []errcode.FieldError{
		{Path: "/services/web/network_mode", Message: "compose.yaml"},
		{Path: "/services/a~1b~0c/volumes[0].type", Message: "compose.yaml"},
		{Path: "/volumes/data.driver", Message: "more/extra.yaml"},
		{Path: "/networks/front.name", Message: "the resolved configuration"},
		{Path: "/include/[0].path", Message: "compose.yaml"},
		{Path: "/unreadable", Message: "compose.yaml"},
	}
	if e := errcode.From(err); e.Code != errcode.StacksRestricted || !slices.Equal(e.Fields, want) || !strings.Contains(e.Detail, "compose.yaml: service web: network_mode") {
		t.Errorf("refusal %q with fields %+v, want the sentence and %+v", e.Detail, e.Fields, want)
	}
	if !core.IsDefinite(err) {
		t.Error("the refusal is not definite")
	}
}

// TestPolicyPathBases: every -f file reads its paths from the project
// directory, as Compose does, and a symlink whose target is missing is
// followed.
func TestPolicyPathBases(t *testing.T) {
	repo, data := policyRepo(t, "accept")
	write := func(rel, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(repo, rel)), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, rel), []byte(body), 0o600); err != nil { //nolint:gosec // G703: the test's own temporary tree
			t.Fatal(err)
		}
	}
	write("compose.yaml", "services:\n  web:\n    image: nginx:1\n")
	write("a/b/inner.env", "A=1\n")
	if err := os.Symlink(filepath.Join(filepath.Dir(repo), "missing.env"), filepath.Join(repo, "dangling")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		envFile string
		refused bool
	}{
		{"../../victim/.env", true}, // inside a/b, but outside the project directory
		{"link", true},              // <repo>/link, pointing outside
		{"dangling", true},          // a link to a missing file outside
		{"a/b/inner.env", false},    // from the project directory
		{"inner.env", false},        // missing: optional, inside
	} {
		write("a/b/override.yaml", "services:\n  web:\n    env_file: "+tc.envFile+"\n")
		_, got := checkRaw(t, repo, repo, []string{"compose.yaml", "a/b/override.yaml"}, data)
		want := Violation{File: "a/b/override.yaml", Service: "web", Key: "env_file"}
		if slices.Contains(got, want) != tc.refused {
			t.Errorf("env_file %s: violations %v, refused want %v", tc.envFile, got, tc.refused)
		}
	}
}

// Which directory Compose 5.1.4 reads a relative path from. A policy that takes
// another one checks another file than the one that runs, and an env_file it
// let through is not in the resolved configuration: only its values are.
func TestPolicyFollowsComposeDirectories(t *testing.T) {
	service := func(name, more string) string { return "services:\n  " + name + ":\n    image: nginx:1\n" + more }
	const (
		outside    = "    env_file: ../x.env\n"
		privileged = "    privileged: true\n"
	)
	for name, c := range map[string]struct {
		project string
		files   []string
		tree    map[string]string
		want    *Violation
	}{
		"a first file below the project directory": {"", []string{"deploy/compose.yaml"},
			map[string]string{"deploy/compose.yaml": service("web", outside)},
			&Violation{File: "deploy/compose.yaml", Service: "web", Key: "env_file"}},
		"what such a file includes": {"", []string{"deploy/compose.yaml"},
			map[string]string{"deploy/compose.yaml": "include: [inc.yaml]\n" + service("web", ""), "deploy/inc.yaml": service("inc", ""), "inc.yaml": service("inc", privileged)},
			&Violation{File: "inc.yaml", Service: "inc", Key: "privileged"}},
		"what such a file extends": {"", []string{"deploy/compose.yaml"},
			map[string]string{"deploy/compose.yaml": "services:\n  web:\n    extends: {file: base.yaml, service: base}\n", "deploy/base.yaml": service("base", ""), "base.yaml": service("base", privileged)},
			&Violation{File: "base.yaml", Service: "base", Key: "privileged"}},
		"an include found in the project directory alone": {"", []string{"deploy/compose.yaml"},
			map[string]string{"deploy/compose.yaml": "include: [inc.yaml]\n" + service("web", ""), "inc.yaml": service("inc", "")}, nil},
		"a subdirectory": {"deploy", []string{"deploy/compose.yaml"},
			map[string]string{"deploy/compose.yaml": service("web", outside)}, nil},
		"the second file of an include entry": {"", []string{"compose.yaml"},
			map[string]string{"compose.yaml": "include:\n  - path: [a.yaml, s/b.yaml]\n" + service("web", ""), "a.yaml": service("a", ""), "s/b.yaml": service("b", outside)},
			&Violation{File: "s/b.yaml", Service: "b", Key: "env_file"}},
		"what the second file of an include entry includes": {"", []string{"compose.yaml"},
			map[string]string{"compose.yaml": "include:\n  - path: [a.yaml, s/b.yaml]\n" + service("web", ""), "a.yaml": service("a", ""),
				"s/b.yaml": "include: [n.yaml]\n" + service("b", ""), "s/n.yaml": service("n", ""), "n.yaml": service("n", privileged)},
			&Violation{File: "n.yaml", Service: "n", Key: "privileged"}},
		"a file read from two directories": {"", []string{"compose.yaml", "s/b.yaml"},
			map[string]string{"compose.yaml": "include: [s/b.yaml]\n" + service("web", ""), "s/b.yaml": service("b", outside)},
			&Violation{File: "s/b.yaml", Service: "b", Key: "env_file"}},
		"a file that names another from each of two directories": {"", []string{"compose.yaml", "s/b.yaml"},
			map[string]string{"compose.yaml": "include: [s/b.yaml]\n" + service("web", ""), "s/b.yaml": service("b", "    env_file: x.env\n")},
			&Violation{File: "s/b.yaml", Key: "relative paths that start from two directories"}},
		"a file that names none, from two directories": {"", []string{"compose.yaml", "s/b.yaml"},
			map[string]string{"compose.yaml": "include: [s/b.yaml]\n" + service("web", ""), "s/b.yaml": service("b", "")}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			repo, data := policyRepo(t, "accept")
			for rel, body := range c.tree {
				if err := os.MkdirAll(filepath.Dir(filepath.Join(repo, rel)), 0o750); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(repo, rel), []byte(body), 0o600); err != nil { //nolint:gosec // G703: the test's own temporary tree
					t.Fatal(err)
				}
			}
			_, got := checkRaw(t, repo, filepath.Join(repo, c.project), c.files, data)
			switch {
			case c.want == nil && len(got) != 0:
				t.Errorf("violations %v, want none", got)
			case c.want != nil && !slices.Contains(got, *c.want):
				t.Errorf("violations %v, want %v among them", got, *c.want)
			}
		})
	}
}

// Compose gets every file by the path that was checked, so it depends neither on
// the directory it would start from nor on the spelling.
func TestCheckedFilesNameCheckedPaths(t *testing.T) {
	repo, data := acceptRepo(t)
	for rel, body := range map[string]string{
		"compose.yaml": "include:\n  - s/one.yaml\n  - path: ./s/two.yaml\n  - path: [s/three.yaml, s/t/four.yaml]\n" +
			"services:\n  web:\n    image: nginx:1\n    extends: {file: s/base.yaml, service: base}\n    env_file: [app.env, {path: s/../app.env, required: false}]\n" +
			"secrets:\n  s: {file: ./s.txt}\nconfigs:\n  c: {file: " + repo + "/s.txt}\n",
		"s/one.yaml":    "services:\n  one:\n    image: nginx:1\n    env_file: ../app.env\n",
		"s/two.yaml":    "services:\n  two:\n    image: nginx:1\n    env_file: {path: two.env}\n",
		"s/three.yaml":  "services: {}\n",
		"s/t/four.yaml": "services:\n  four:\n    image: nginx:1\n    env_file: four.env\n",
		"s/base.yaml":   "services:\n  base:\n    image: nginx:1\n    extends: {file: t/last.yaml, service: last}\n",
		"s/t/last.yaml": "services:\n  last:\n    image: nginx:1\n    env_file: last.env\n",
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(repo, rel)), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, rel), []byte(body), 0o600); err != nil { //nolint:gosec // G703: the test's own temporary tree
			t.Fatal(err)
		}
	}
	checked, vs := checkRaw(t, repo, repo, []string{"compose.yaml"}, data)
	if len(vs) > 0 {
		t.Fatalf("violations %v, want none", vs)
	}
	want := map[string][]string{
		"compose.yaml": {"app.env", "app.env", "s.txt", "s.txt", "s/base.yaml", "s/one.yaml", "s/t/four.yaml", "s/three.yaml", "s/two.yaml"},
		"s/one.yaml":   {"app.env"}, "s/two.yaml": {"s/two.env"}, "s/three.yaml": nil, "s/t/four.yaml": {"s/four.env"},
		"s/base.yaml": {"s/t/last.yaml"}, "s/t/last.yaml": {"s/t/last.env"},
	}
	got := map[string][]string{}
	for rel, text := range checked {
		got[rel] = nil
		for _, m := range regexp.MustCompile(`"([^"]*\.(?:env|txt|yaml))"`).FindAllStringSubmatch(string(text), -1) {
			got[rel] = append(got[rel], strings.TrimPrefix(m[1], repo+"/"))
			if !strings.HasPrefix(m[1], repo+"/") {
				t.Errorf("%s names %s, want an absolute path", rel, m[1])
			}
		}
		slices.Sort(got[rel])
	}
	if !maps.EqualFunc(got, want, slices.Equal) {
		t.Errorf("files named: %v, want %v", got, want)
	}
}

// The Docker configuration of the Compose runs holds the passwords of the
// host's registries. Whatever way an untrusted stack names it, no Compose runs.
func TestRegistryFileOutOfReach(t *testing.T) {
	const (
		dir     = engine.DockerConfigDir
		service = "services:\n  web:\n    image: nginx:1\n"
	)
	r := newDeployRig(t)
	r.w.commit(c1, map[string]string{"compose.yaml": webCompose})
	r.mustDeploy("shop", c1)
	// What a container of the stack can leave in its data.
	if err := os.Symlink(dir, filepath.Join(r.treeDir, "shop", dataDir, "db", "conf")); err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"the Engine's socket":        service + "    use_api_socket: true\n",
		"a bind":                     service + "    volumes: [\"" + dir + ":/x:ro\"]\n",
		"a bind of what is above it": service + "    volumes: [\"" + filepath.Dir(dir) + ":/x:ro\"]\n",
		"a bind through the data":    service + "    volumes: [\"../data/db/conf:/x:ro\"]\n",
	}
	for _, path := range []string{"~/config.json", "~/../docker-config/config.json", "${DOCKER_CONFIG}/config.json", dir + "/config.json", "../data/db/conf/config.json"} {
		cases["env_file "+path] = service + "    env_file: [{path: \"" + path + "\", format: raw}]\n"
		cases["secret "+path] = service + "secrets:\n  s: {file: \"" + path + "\"}\n"
		cases["config "+path] = service + "configs:\n  c: {file: \"" + path + "\"}\n"
		cases["include "+path] = "include: [\"" + path + "\"]\n" + service
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			r.w.commit(c2, map[string]string{"compose.yaml": body})
			at := r.w.mark()
			_, err := r.planDeploy("shop", c2)
			wantCode(t, err, errcode.StacksRestricted)
			_, _, err = r.deploy("shop", c2)
			wantCode(t, err, errcode.StacksRestricted)
			if got := r.w.since(at); hasEvent(got, "config ") || hasEvent(got, "pull") || hasEvent(got, "up ") {
				t.Errorf("events = %q, want Compose not to run", got)
			}
		})
	}

	repo, data := r.repo("shop"), filepath.Join(r.treeDir, "shop", dataDir)
	for name, service := range map[string]string{
		"the Engine's socket": `"use_api_socket":true`,
		"a bind":              `"volumes":[{"type":"bind","source":"` + dir + `","target":"/x","read_only":true}]`,
	} {
		if vs := CheckResolved([]byte(`{"name":"shop","services":{"web":{"image":"nginx:1",`+service+`}}}`), repo, data); len(vs) == 0 {
			t.Errorf("%s passes in the resolved configuration", name)
		}
	}
}
