package backups

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/backups/controller"
)

var probeLocation = regexp.MustCompile(`^s3:https://minio:9000/b/p/\.darkpanel-probe-[0-9a-f]{16}$`)

func TestProbeResults(t *testing.T) {
	for _, c := range []struct {
		name   string
		cat    core.CmdResult
		result string
	}{
		{"no config", core.CmdResult{ExitCode: 1, Stderr: []byte("Fatal: unable to open config file: Stat: The specified key does not exist.")}, controller.ProbeReachable},
		{"no repository", noRepo, controller.ProbeReachable},
		{"access denied", core.CmdResult{ExitCode: 1, Stderr: []byte("Fatal: unable to open config file: Stat: Access Denied.\nIs there a repository at the following location?")}, controller.ProbeUnauthorised},
		{"403", core.CmdResult{ExitCode: 1, Stderr: []byte("Fatal: unable to open repository: client.BucketExists: 403 Forbidden")}, controller.ProbeUnauthorised},
		{"ssh key refused", core.CmdResult{ExitCode: 1, Stderr: []byte("backup@sftp.example: permission denied (publickey).\nFatal: unable to open repository")}, controller.ProbeUnauthorised},
		{"host key", core.CmdResult{ExitCode: 1, Stderr: []byte("Host key verification failed.\nFatal: unable to start the sftp session")}, controller.ProbeHostKeyMismatch},
		{"dial", core.CmdResult{ExitCode: 1, Stderr: []byte("Fatal: Get \"https://minio:9000/b/\": dial tcp 10.0.0.9:9000: connect: connection refused")}, controller.ProbeUnreachable},
		{"timeout", core.CmdResult{ExitCode: 1, Stderr: []byte("Fatal: read tcp: i/o timeout")}, controller.ProbeUnreachable},
		{"dns", core.CmdResult{ExitCode: 1, Stderr: []byte("Fatal: dial tcp: lookup minio: no such host")}, controller.ProbeUnreachable},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newAgentRig(t)
			r.run.answer = answers(map[string]core.CmdResult{"cat config": c.cat})
			raw, err := json.Marshal(ProbeInput{Target: s3Target(), Secret: repoSecret}) //nolint:gosec // G117: a test input
			if err != nil {
				t.Fatal(err)
			}
			out, err := r.engine.ReadInternal(context.Background(), agentAdmin, core.ActionRef{Name: ID + ".destination.probe", Version: 1}, raw)
			if err != nil {
				t.Fatal(err)
			}
			var got controller.ProbeResult
			if err := json.Unmarshal(out, &got); err != nil {
				t.Fatalf("%s: %v", out, err)
			}
			if got.Result != c.result {
				t.Errorf("result %q, want %q", got.Result, c.result)
			}
			if len(r.run.calls) != 1 {
				t.Fatalf("restic ran %d times, want 1", len(r.run.calls))
			}
			call := r.run.calls[0]
			if subcommand(call.Args) != "cat config" || call.Env["AWS_SECRET_ACCESS_KEY"] != repoSecret {
				t.Errorf("restic %q with env %v: want cat config with the destination's secret", call.Args, call.Env)
			}
			for i, a := range call.Args {
				if a == "--repo" && (i+1 == len(call.Args) || !probeLocation.MatchString(call.Args[i+1])) {
					t.Errorf("restic %q: want --repo a probe location under the destination", call.Args)
				}
			}
			if strings.Contains(string(out), repoSecret) {
				t.Errorf("the probe answer holds the secret: %s", out)
			}
		})
	}
}
