package docker

import (
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

const v1r05Secret = "placeholder-secret"

// hostCommand is the start of a command for the operator, up to docker.
const hostCommand = "to see why, run this on the host: HOME= DOCKER_CONFIG=/var/lib/darkpanel/agent/docker-config docker "

// v1r05Stderr is a Compose diagnostic whose last line quotes a value that came from an env file.
func v1r05Stderr() []byte {
	return []byte("warning: the TAG variable is not set\nservice \"web\" has an invalid image \"nginx:" + v1r05Secret + "\"\n\n")
}

// v1r05Clean fails the test when the error carries any part of the diagnostics the fake Compose printed.
func v1r05Clean(t *testing.T, err error) {
	t.Helper()
	text := err.Error() + " " + errcode.From(err).Detail
	for _, leaked := range []string{v1r05Secret, "invalid image", "TAG variable", "ZZZZ"} {
		if strings.Contains(text, leaked) {
			t.Errorf("error %q carries %q from Compose's stderr", text, leaked)
		}
	}
}

func TestV1r05FailedConfigReportsOnlyTheExitStatus(t *testing.T) {
	tests := []struct {
		name   string
		code   int
		stderr []byte
	}{
		{"stderr quotes a secret", 1, v1r05Stderr()},
		{"long stderr line", 15, []byte(strings.Repeat("Z", 500) + v1r05Secret + "\n")},
		{"no stderr", 2, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newDKHost(t)
			p := ccProject(t, h, "shop")
			h.results[strings.Join(composeArgs(p, nil, "config", "--format", "json"), " ")] = core.CmdResult{ExitCode: tc.code, Stderr: tc.stderr}
			_, err := ccPrepare(h, "shop", nil)
			ccRefused(t, err, errcode.DockerComposeUnavailable)
			want := fmt.Sprintf(`the docker compose config command failed with exit status %d; %s%s`,
				tc.code, hostCommand, strings.Join(composeArgs(p, nil, "config"), " "))
			if got := errcode.From(err).Detail; got != want {
				t.Errorf("detail %q, want %q", got, want)
			}
			v1r05Clean(t, err)
		})
	}
}

// The file is named as the Compose files write it, so a path that holds a
// variable, whose value is another env file's, is left to the operator.
func TestFailedConfigNamesTheEnvFileItNeeds(t *testing.T) {
	const general = "to see why, run this on the host: "
	for name, c := range map[string]struct{ service, want string }{
		"gone":              {`"env_file": [{"path": "/srv/shop/.env", "required": true}, {"path": "/srv/shop/app.env", "required": true}]`, "env file /srv/shop/app.env of service web does not exist"},
		"a directory":       {`"env_file": [{"path": "/srv/shop/dir.env", "required": false}]`, "env file /srv/shop/dir.env of service web cannot be read"},
		"active profile":    {`"profiles": ["debug"], "env_file": [{"path": "/srv/shop/app.env", "required": true}]`, "env file /srv/shop/app.env of service web does not exist"},
		"another profile":   {`"profiles": ["other"], "env_file": [{"path": "/srv/shop/app.env", "required": true}]`, general},
		"not required":      {`"env_file": [{"path": "/srv/shop/app.env", "required": false}]`, general},
		"variable":          {`"env_file": [{"path": "/srv/shop/${STAGE}.env", "required": true}]`, general},
		"a pipe":            {`"env_file": [{"path": "/srv/shop/pipe.env", "required": true}]`, general},
		"every file there":  {`"env_file": [{"path": "/srv/shop/.env", "required": true}]`, general},
		"unexpected answer": {`"env_file": "/srv/shop/app.env"`, general},
	} {
		t.Run(name, func(t *testing.T) {
			h, profiles := newDKHost(t), []string{"debug"}
			p := ccProject(t, h, "shop")
			h.files["/srv/shop/dir.env"], h.files["/srv/shop/pipe.env"] = dkFile{Mode: ccDirMode}, dkFile{Mode: fs.ModeNamedPipe | 0o600}
			h.results[cuKey(composeArgs(p, profiles, "config", "--format", "json"))] = core.CmdResult{ExitCode: 1, Stderr: v1r05Stderr()}
			h.results[cuKey(composeArgs(p, profiles, "config", "--format", "json", "--no-interpolate"))] =
				core.CmdResult{Stdout: []byte(`{"name": "shop", "services": {"db": {"image": "postgres:17"}, "web": {` + c.service + `}}}`)}
			_, err := ccPrepare(h, "shop", &profiles)
			ccRefused(t, err, errcode.DockerComposeUnavailable, c.want)
			if c.want == general && strings.Contains(errcode.From(err).Detail, "env file") {
				t.Errorf("error %q names an env file", errcode.From(err).Detail)
			}
			v1r05Clean(t, err)
		})
	}
}

func TestV1r05FailedRunReportsOnlyTheVerbAndStatus(t *testing.T) {
	tests := []struct {
		verb   string
		def    func(dk) core.ActionDef
		args   []string
		code   int
		stderr []byte
	}{
		{"up", dk.composeUp, []string{"up", "-d", "--no-build"}, 1, v1r05Stderr()},
		{"down", dk.composeDown, []string{"down"}, 2, v1r05Stderr()},
		{"pull", dk.composePull, []string{"pull"}, 3, []byte(strings.Repeat("Z", 500) + v1r05Secret)},
		{"restart", dk.composeRestart, []string{"restart"}, 4, nil},
	}
	for _, tc := range tests {
		t.Run(tc.verb, func(t *testing.T) {
			h := newDKHost(t)
			p := cuProject(t, h)
			before := cuRow(t, h)
			h.results[cuKey(composeArgs(p, p.Profiles, tc.args...))] = core.CmdResult{ExitCode: tc.code, Stderr: tc.stderr}
			_, err := cuApply(t, h, tc.def(h.dk()), cuInput)
			want := fmt.Sprintf(`the docker compose %s command of project shop failed with exit status %d; %s%s`,
				tc.verb, tc.code, hostCommand, strings.Join(composeArgs(p, p.Profiles, tc.args...), " "))
			var coded *errcode.Error
			if !errors.As(err, &coded) || coded.Code != errcode.DockerComposeUnavailable || coded.Detail != want {
				t.Fatalf("Apply = %v, want docker.compose_unavailable %q", err, want)
			}
			if core.IsDefinite(err) {
				t.Error("a failed run is marked definite, but the run may have changed containers")
			}
			v1r05Clean(t, err)
			if after := cuRow(t, h); after.RunHash != before.RunHash || !after.LastRun.Equal(before.LastRun) {
				t.Errorf("run recorded after a failure: %+v, was %+v", after, before)
			}
		})
	}
}

func TestV1r05FailureDetailNamesTheAgentsCommand(t *testing.T) {
	tests := []struct {
		verb string
		args []string
		exit int
		want string
	}{
		{"up", strings.Fields("compose --project-directory /srv/shop -p shop -f /srv/shop/compose.yaml -f /srv/shop/override.yaml --env-file /srv/shop/.env --profile debug up -d --no-build"), 3,
			`the docker compose up command failed with exit status 3; ` + hostCommand + `compose --project-directory /srv/shop -p shop -f /srv/shop/compose.yaml -f /srv/shop/override.yaml --env-file /srv/shop/.env --profile debug up -d --no-build`},
		{"config", []string{"compose", "--project-directory", "/srv/my app", "-p", "shop", "-f", "/srv/my app/$(id)/it's.yaml", "config"}, 1,
			`the docker compose config command failed with exit status 1; ` + hostCommand + `compose --project-directory '/srv/my app' -p shop -f '/srv/my app/$(id)/it'\''s.yaml' config`},
	}
	for _, tc := range tests {
		t.Run(tc.verb, func(t *testing.T) {
			got := composeFailureDetail(tc.verb, tc.args, tc.exit)
			if got != tc.want {
				t.Errorf("composeFailureDetail = %q, want %q", got, tc.want)
			}
			if strings.ContainsRune(got, '"') {
				t.Errorf("composeFailureDetail = %q holds a \", which a pasted line would expand inside", got)
			}
		})
	}
}
