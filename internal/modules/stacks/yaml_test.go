package stacks

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/modules/docker/update"
)

func decodeYAML(data []byte) ([]any, error) {
	docs, _, err := readYAML(data, maxValues)
	return docs, err
}

// What is written leaves a reader nothing to choose: no anchor, alias or
// merge, no word without quotes and no character outside ASCII.
func TestEncodeYAML(t *testing.T) {
	docs, err := decodeYAML([]byte(`x-common: &common
  restart: always
  user: "0"
services:
  web:
    <<: *common
    restart: 'no'
    image: &a:/x nginx:1   # Compose 5.1.4 takes this for the text :/x nginx:1
    command: [sh, -c, "echo \"\\n\" 'é\N\x7f$$HOME'"]
    environment: {DAY: 2026-12-22, RATIO: 2.0, LARGE: 1e21, HALF: .5, MODE: 0440, ON: true, NONE: , TEXT: "true"}
    labels: {}
    tmpfs: []
    entrypoint: |
      two
      lines
---
services: {}
`))
	if err != nil {
		t.Fatal(err)
	}
	text, err := encodeYAML(docs)
	if err != nil {
		t.Fatal(err)
	}
	want := checkedHeader + `{
  "services": {
    "web": {
      "command": [
        "sh",
        "-c",
        "echo \"\\n\" '\u00e9\u0085\x7f$$HOME'"
      ],
      "entrypoint": "two\nlines\n",
      "environment": {
        "DAY": 2026-12-22T00:00:00Z,
        "HALF": 0.5,
        "LARGE": 1e+21,
        "MODE": 288,
        "NONE": null,
        "ON": true,
        "RATIO": 2.0,
        "TEXT": "true"
      },
      "image": "nginx:1",
      "labels": {
      },
      "restart": "no",
      "tmpfs": [
      ],
      "user": "0"
    }
  },
  "x-common": {
    "restart": "always",
    "user": "0"
  }
}
---
{
  "services": {
  }
}
`
	if string(text) != want {
		t.Errorf("written:\n%s\nwant:\n%s", text, want)
	}
	again, err := decodeYAML(text)
	if err != nil || !reflect.DeepEqual(again, docs) {
		t.Errorf("read again: %#v, %v; want %#v", again, err, docs)
	}
}

// What would be lost or read otherwise once written is refused as a whole.
func TestPolicyRefusesFiles(t *testing.T) {
	repo, data := policyRepo(t, "accept")
	long := strings.Repeat("a", 1<<16)
	for name, c := range map[string]struct{ body, want string }{
		"no YAML":                     {"services: [", "not valid YAML near line 1"},
		"a key twice":                 {"services: {}\nservices: {}\n", "not valid YAML near line 2"},
		"a tab for spaces":            {"services:\n  web:\n    image: nginx:1\n\tcommand: placeholder-secret\n", "not valid YAML near line 3"},
		"a key that is a number":      {"services: {}\nx-a: {1: one}\n", "a key that is no string"},
		"a key that is a list":        {"services: {}\nx-a: {? [a] : one}\n", "a key that is no string"},
		"no finite number":            {"services: {}\nx-a: .inf\n", "not valid YAML"},
		"aliases that grow to 64 MiB": {"services: {}\nx-a: &a " + long + "\nx-b: &b [" + strings.Repeat("*a, ", 32) + "]\nx-c: [" + strings.Repeat("*b, ", 32) + "]\n", errTooLarge.Error()},
	} {
		if err := os.WriteFile(filepath.Join(repo, "compose.yaml"), []byte(c.body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, got := checkRaw(t, repo, repo, []string{"compose.yaml"}, data); !slices.Equal(got, []Violation{{File: "compose.yaml", Key: c.want}}) {
			t.Errorf("%s: violations %v, want %q", name, got, c.want)
		}
	}
}

// The machine's Compose is asked which files it reads. Compose 5.1.4 takes
// each of these stacks, as committed, for one that reads a file of another
// stack or one that a container wrote; the check sees nothing of the kind.
func TestComposeReadsWhatWasChecked(t *testing.T) {
	if err := exec.Command(update.DockerPath, "compose", "version").Run(); err != nil { //nolint:gosec // G204: a constant path
		t.Skip("this machine has no Docker Compose")
	}
	for name, body := range map[string]string{
		"an anchor that ends at a colon": "services:\n  web:\n    extends:\n      service: base\n      file: &a:/../../data/db/planted.yaml\n  base:\n    image: nginx:1\n",
		"a merge by its tag":             "services:\n  web:\n    image: nginx:1\n    !!merge x-a: {env_file: ../../other/.env}\n",
		"a merge of an include":          "!!merge x-a: {include: [../data/db/planted.yaml]}\nservices:\n  web:\n    image: nginx:1\n",
	} {
		t.Run(name, func(t *testing.T) {
			repo, data := policyRepo(t, "accept")
			config := t.TempDir()
			for path, text := range map[string]string{
				filepath.Join(repo, "compose.yaml"):              body,
				filepath.Join(data, "db", "planted.yaml"):        "services:\n  base:\n    image: planted:1\n",
				filepath.Join(repo, "..", "..", "other", ".env"): "TOKEN=S3CRET\n",
			} {
				if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(text), 0o600); err != nil { //nolint:gosec // G703: the test's own temporary tree
					t.Fatal(err)
				}
			}
			checked, vs := checkRaw(t, repo, repo, []string{"compose.yaml"}, data)
			if len(vs) > 0 {
				t.Fatalf("violations %v; want none, or this test shows nothing", vs)
			}
			for rel, text := range checked {
				if err := os.WriteFile(filepath.Join(repo, rel), text, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			p := update.Project{Name: "shop", Dir: repo, Files: []string{filepath.Join(repo, "compose.yaml")}}
			cmd := exec.Command(update.DockerPath, p.Args("config", "--format", "json")...) //nolint:gosec // G204: a test's own arguments
			cmd.Env = []string{"PATH=/usr/bin:/bin", "DOCKER_CONFIG=" + config, "DOCKER_HOST=unix://" + config + "/none.sock",
				"COMPOSE_EXPERIMENTAL_GIT_REMOTE=false", "COMPOSE_EXPERIMENTAL_OCI_REMOTE=false"}
			out, err := cmd.CombinedOutput()
			if got := string(out); err != nil || !strings.Contains(got, `"nginx:1"`) || strings.Contains(got, "planted:1") || strings.Contains(got, "S3CRET") {
				t.Errorf("Compose resolved the checked files to %s (%v), want nginx:1 and nothing from outside the checkout", got, err)
			}
		})
	}
}
