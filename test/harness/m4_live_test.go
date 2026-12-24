//go:build harness

package harness

import (
	"context"
	"flag"
	"fmt"
	"strings"
	"testing"
	"time"
)

var dockerapiTestFlag = flag.String("dockerapi-test", "", "path of the compiled dockerapi test binary")

// m4lImage is the image TestDockerLive creates containers from. Its command
// runs sh, which the pinned pebble image lacks, so this is Docker's official
// Alpine 3.14.0 as the containerd project mirrors it on ghcr.io, pinned by the
// digest of its multi-architecture index. ghcr.io is used because the harness
// already pulls the pebble images from it, while anonymous pulls from
// public.ecr.aws can exceed that registry's data quota.
const m4lImage = "ghcr.io/containerd/alpine@sha256:adab3844f497ab9171f070d4cae4114b5aec565ac772e2f2579405b78be67c96"

// m4lRemote is where the dockerapi test binary is copied on the agent.
const m4lRemote = "/var/tmp/dockerapi.test"

// m4lCommand is the command line that runs TestDockerLive from binary on a
// VM, against image.
func m4lCommand(binary, image string) string {
	return "sudo env DARKPANEL_DOCKER_LIVE=1 DARKPANEL_DOCKER_LIVE_IMAGE=" + m3dxShell(image) + " " + m3dxShell(binary) +
		" -test.run '^TestDockerLive$' -test.v -test.timeout 5m 2>&1"
}

// m4lVerdict reads the -test.v output of the one test that ran. A skipped test
// still ends with PASS, so only its --- PASS line counts.
func m4lVerdict(test, out string) error {
	passed := false
	for _, line := range strings.Split(out, "\n") {
		for _, bad := range []string{"--- SKIP", "--- FAIL", "FAIL", "panic:"} {
			if strings.HasPrefix(line, bad) {
				return fmt.Errorf("harness: %s did not pass: %q\n%s", test, line, out)
			}
		}
		if strings.HasPrefix(line, "--- PASS: "+test+" ") {
			passed = true
		}
	}
	if !passed {
		return fmt.Errorf("harness: the output has no --- PASS: %s line\n%s", test, out)
	}
	return nil
}

// m4lServerVersion is the Engine version of a pinned Debian package version:
// without the epoch and the Debian revision.
func m4lServerVersion(pkgVersion string) (string, error) {
	v := pkgVersion
	if _, after, ok := strings.Cut(v, ":"); ok {
		v = after
	}
	v, _, _ = strings.Cut(v, "-")
	if v == "" {
		return "", fmt.Errorf("harness: package version %q has no upstream version", pkgVersion)
	}
	return v, nil
}

// m4lLive runs TestDockerLive on the agent against its pinned Docker Engine.
func m4lLive(ctx context.Context, t *testing.T, f *fleet) {
	if *dockerapiTestFlag == "" {
		t.Fatal("harness: -dockerapi-test is required: the path of the dockerapi test binary the workflow builds")
	}
	want := ""
	for _, p := range f.os.Packages {
		if p.Name == "docker-ce" {
			v, err := m4lServerVersion(p.Version)
			if err != nil {
				t.Fatal(err)
			}
			want = v
		}
	}
	if want == "" {
		t.Fatalf("harness: %s pins no docker-ce package", f.os.ID)
	}
	if got := strings.TrimSpace(m3Run(ctx, t, f.agent, "sudo docker version --format '{{.Server.Version}}'")); got != want {
		t.Fatalf("harness: the agent runs Docker Engine %q, want the pinned %q", got, want)
	}
	if err := f.agent.CopyFile(ctx, *dockerapiTestFlag, m4lRemote, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		_, _ = f.agent.Run(ctx, "sudo rm -f "+m3dxShell(m4lRemote))
	})
	out, err := f.agent.Run(ctx, m4lCommand(m4lRemote, m4lImage))
	t.Logf("TestDockerLive on the agent:\n%s", out)
	if err != nil {
		t.Fatalf("harness: TestDockerLive: %v", err)
	}
	if err := m4lVerdict("TestDockerLive", out); err != nil {
		t.Fatal(err)
	}
}
