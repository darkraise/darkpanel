package backups

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/backups/controller"
)

var probeLocation = regexp.MustCompile(`^s3:https://minio:9000/b/p/\.darkpanel-probe-[0-9a-f]{16}$`)

// What restic 0.20.0 prints for a repository it does not find, whose exit
// code is 10, and for one its user may not read, whose exit code is 1.
const (
	resticMissing = "Fatal: repository does not exist: unable to open config file: stat /srv/site-403/.darkpanel-probe-a1b403c2d4e5f607/config: no such file or directory\n" +
		"Is there a repository at the following location?\n/srv/site-403/.darkpanel-probe-a1b403c2d4e5f607\n"
	resticDenied = "Stat(<config/>) failed: stat /srv/closed/.darkpanel-probe-a1b4c3c2d4e5f607/config: permission denied\n" +
		"Fatal: unable to open config file: stat /srv/closed/.darkpanel-probe-a1b4c3c2d4e5f607/config: permission denied\n" +
		"/srv/closed/.darkpanel-probe-a1b4c3c2d4e5f607\n"
)

func TestProbeResults(t *testing.T) {
	for _, c := range []struct {
		name   string
		cat    core.CmdResult
		result string
	}{
		{"no repository at a location that holds 403", core.CmdResult{ExitCode: 10, Stderr: []byte(resticMissing)}, controller.ProbeReachable},
		{"no repository", noRepo, controller.ProbeReachable},
		{"a base the user may not read", core.CmdResult{ExitCode: 1, Stderr: []byte(resticDenied)}, controller.ProbeUnauthorised},
		{"access denied", core.CmdResult{ExitCode: 1, Stderr: []byte("Fatal: unable to open config file: Stat: Access Denied.\nIs there a repository at the following location?")}, controller.ProbeUnauthorised},
		{"another failure to open the config", core.CmdResult{ExitCode: 1, Stderr: []byte("Fatal: unable to open config file: stat /srv/file/repo/config: not a directory\n/srv/file/repo\n")}, controller.ProbeUnreachable},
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

// stuckRunner is a restic that prints stderr and is then killed when its
// context ends, as the runner reports it.
type stuckRunner struct {
	fakeRunner
	stderr string
}

func (r *stuckRunner) Run(ctx context.Context, cmd core.Cmd) (core.CmdResult, error) {
	<-ctx.Done()
	return core.CmdResult{ExitCode: -1, Stderr: []byte(r.stderr)}, fmt.Errorf("platform: %s: %w", cmd.Path, context.Cause(ctx))
}

// restic tries an error again until the probe's time is up, also when the
// key is wrong; what it printed until then tells why.
func TestProbeClassesRetriedErrors(t *testing.T) {
	old := probeTimeout
	probeTimeout = 10 * time.Millisecond
	t.Cleanup(func() { probeTimeout = old })
	retried := func(msg string) string {
		return "Stat(<config/>) returned error, retrying after 1.111165796s: " + msg + "\n" +
			"Stat(<config/>) returned error, retrying after 1.652602158s: " + msg + "\n"
	}
	const badKey, badSignature, badCert = "The access key ID you provided does not exist in our records.",
		"The request signature we calculated does not match the signature you provided. Check your key and signing method.",
		`Head "https://minio:9000/b/p/config": tls: failed to verify certificate: x509: certificate signed by unknown authority`
	for _, c := range []struct{ name, stderr, result, detail string }{
		{"an unknown access key", retried(badKey), controller.ProbeUnauthorised, badKey},
		{"a wrong secret key", retried(badSignature), controller.ProbeUnauthorised, badSignature},
		{"an unknown certificate", retried(badCert), controller.ProbeUnreachable, "x509"},
		{"nothing printed", "", controller.ProbeUnreachable, "no answer within"},
	} {
		env := core.Env{Exec: &stuckRunner{stderr: c.stderr}, Tools: fakeTools{}}
		got, err := probe(context.Background(), env, ProbeInput{Target: s3Target(), Secret: repoSecret})
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got.Value.Result != c.result || !strings.Contains(got.Value.Detail, c.detail) || len(got.Value.Detail) > probeDetailMax {
			t.Errorf("%s: %+v, want %s with %q", c.name, got.Value, c.result, c.detail)
		}
	}
}

// A refused key and another host key are told from a server that cannot be
// reached by what ssh logged.
func TestProbeClassesWhatSSHSaid(t *testing.T) {
	withRuntimeBase(t)
	withSSH(t, true)
	target := hiddenSFTP
	target.KnownHosts = "nas.example.com ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIO8MzM9e23qqwM54E+K0sz39amGfD79ZXZ0SBU3nf2wt"
	for _, c := range []struct{ name, ssh, result string }{
		{"a refused key", "keeper@nas.example.com: Permission denied (publickey).\n", controller.ProbeUnauthorised},
		{"a refused key after a warning", weakAlgorithms + "keeper@nas.example.com: Permission denied (publickey).\n", controller.ProbeUnauthorised},
		{"another host key", changedHostKey, controller.ProbeHostKeyMismatch},
		{"an old server", "Unable to negotiate with 203.0.113.7 port 22: no matching host key type found. Their offer: ssh-rsa\n", controller.ProbeUnreachable},
	} {
		run := &fakeRunner{answer: func(cmd core.Cmd) (core.CmdResult, error) {
			sshLogs(t, cmd, c.ssh)
			return core.CmdResult{ExitCode: 1, Stderr: []byte("Fatal: unable to open repository: unable to start the sftp session, error: unexpected EOF")}, nil
		}}
		got, err := probe(context.Background(), core.Env{Exec: run, Tools: fakeTools{}}, ProbeInput{Target: target, Secret: "PRIVATE KEY"})
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		first, _, _ := strings.Cut(strings.TrimPrefix(c.ssh, weakAlgorithms), "\n")
		if got.Value.Result != c.result || !strings.HasPrefix(got.Value.Detail, first+"\n") {
			t.Errorf("%s: %+v, want %s and first %q", c.name, got.Value, c.result, first)
		}
	}
}
