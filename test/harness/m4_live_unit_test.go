//go:build harness

package harness

import (
	"regexp"
	"strings"
	"testing"
)

func TestM4lCommand(t *testing.T) {
	got := m4lCommand("/var/tmp/dockerapi.test", "registry.example/alpine@sha256:"+strings.Repeat("a", 64))
	want := "sudo env DARKPANEL_DOCKER_LIVE=1 DARKPANEL_DOCKER_LIVE_IMAGE=registry.example/alpine@sha256:" + strings.Repeat("a", 64) +
		" /var/tmp/dockerapi.test -test.run '^TestDockerLive$' -test.v -test.timeout 5m 2>&1"
	if got != want {
		t.Errorf("m4lCommand =\n%s\nwant\n%s", got, want)
	}
	if !regexp.MustCompile(`^[a-z0-9.-]+(/[a-z0-9._-]+)+@sha256:[0-9a-f]{64}$`).MatchString(m4lImage) {
		t.Errorf("m4lImage = %q, want a registry reference pinned by digest alone", m4lImage)
	}
}

func TestM4lVerdict(t *testing.T) {
	const pass = "=== RUN   TestDockerLive\n--- PASS: TestDockerLive (12.34s)\nPASS\n"
	cases := []struct {
		name, out string
		want      string // "" when accepted, else a substring of the error
	}{
		{"pass", pass, ""},
		{"pass with logs", "    live_test.go:1: pulled\n" + pass, ""},
		{"skipped, which the binary still reports as PASS", "=== RUN   TestDockerLive\n    live_test.go:24: set DARKPANEL_DOCKER_LIVE=1\n--- SKIP: TestDockerLive (0.00s)\nPASS\n", "--- SKIP"},
		{"failed", "=== RUN   TestDockerLive\n    live_test.go:90: boom\n--- FAIL: TestDockerLive (1.00s)\nFAIL\n", "--- FAIL"},
		{"failed without the summary line", "FAIL\n", "FAIL"},
		{"panic", "panic: runtime error\n", "panic:"},
		{"empty", "", "no --- PASS"},
		{"another test passed", "--- PASS: TestOther (0.00s)\nPASS\n", "no --- PASS"},
		{"another test whose name begins the same passed", "--- PASS: TestDockerLiveRegistry (0.00s)\nPASS\n", "no --- PASS"},
	}
	for _, c := range cases {
		err := m4lVerdict("TestDockerLive", c.out)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: %v, want it accepted", c.name, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%s: %v, want an error containing %q", c.name, err, c.want)
		}
	}
}

func TestM4lServerVersion(t *testing.T) {
	for in, want := range map[string]string{
		"5:29.9.1-1~ubuntu.22.04~jammy": "29.9.1",
		"5:29.9.1-1~debian.12~bookworm": "29.9.1",
		"29.9.1-1":                      "29.9.1",
		"29.9.1":                        "29.9.1",
	} {
		if got, err := m4lServerVersion(in); err != nil || got != want {
			t.Errorf("m4lServerVersion(%q) = %q, %v, want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "5:", "5:-1~x"} {
		if got, err := m4lServerVersion(in); err == nil {
			t.Errorf("m4lServerVersion(%q) = %q, want an error", in, got)
		}
	}
	pins, err := LoadPins(PinsFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range pins.OS {
		for _, p := range o.Packages {
			if p.Name != "docker-ce" {
				continue
			}
			if got, err := m4lServerVersion(p.Version); err != nil || !regexp.MustCompile(`^\d+\.\d+\.\d+$`).MatchString(got) {
				t.Errorf("%s pins docker-ce %q, which gives the server version %q, %v", o.ID, p.Version, got, err)
			}
		}
	}
}
