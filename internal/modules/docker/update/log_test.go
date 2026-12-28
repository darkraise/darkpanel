package update

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// The rollback makes the container anew, so why it failed has to be read before.
func TestAFailureKeepsTheEndOfTheLog(t *testing.T) {
	log := map[string]string{}
	unhealthy := dockerapi.ContainerState{Status: "running", Running: true, Health: &dockerapi.ContainerHealth{Status: "unhealthy",
		Log: []dockerapi.HealthcheckResult{{ExitCode: 0, Output: "fine"}, {ExitCode: 7, Output: "connection\nrefused"}}}}
	fail := func(state dockerapi.ContainerState, readErr error) error {
		api, run, d := shopRig()
		on := run.on
		run.on = func(verb string) {
			if on(verb); verb == "up" {
				api.setState("c-db2", state)
			}
		}
		d.LogTail = func(_ context.Context, id string, lines int) ([]byte, error) {
			if lines != keptLines {
				t.Errorf("it asked for %d lines, want %d", lines, keptLines)
			}
			return []byte(log[id]), readErr
		}
		return PullUp(context.Background(), d, shop, 5*time.Millisecond)
	}
	text := func(err error) string { return WithLog(err, errcode.From(err).Detail+"; it was put back") }

	log["c-db2"] = strings.Repeat("noise\n", 30) + "\x1b[31mFATAL:\x1b[0m  no\tdisk password=hunter2\r\n\n" + strings.Repeat("x", 1000)
	err := fail(unhealthy, nil)
	got := errcode.ForAdmins(text(err))
	head, lines, _ := strings.Cut(got, ": \n")
	if !strings.HasSuffix(head, "is unhealthy, not healthy; it was put back\nThe end of the log of container shop-db-1, which is gone with it") {
		t.Errorf("the message begins with %q", head)
	}
	want := strings.Repeat("noise\n", keptLines-2) + "FATAL: no disk password=[redacted]\n" + strings.Repeat("x", keptLine-1) + "…\nhealthcheck, exit status 7: connection refused"
	if lines != want {
		t.Errorf("it keeps\n%s\nwant\n%s", lines, want)
	}
	if got := errcode.ForEveryone(text(err)); strings.Contains(got, "FATAL") || !strings.HasSuffix(got, "which is gone with it: "+errcode.DockerContainerLog.Title()) {
		t.Errorf("who is no admin reads %q", got)
	}
	if strings.Contains(err.Error(), "FATAL") {
		t.Errorf("the agent's log has the container's: %v", err)
	}

	for name, err := range map[string]error{
		"a stopped container without a log": fail(dockerapi.ContainerState{Status: "exited", ExitCode: 3}, nil),
		"a log that cannot be read":         fail(dockerapi.ContainerState{Status: "exited", ExitCode: 3}, errors.New("no")),
	} {
		log = map[string]string{}
		if got := text(err); strings.Contains(got, "docker logs") || name == "a log that cannot be read" && !strings.HasSuffix(got, "was empty or could not be read, and is gone with the container.") {
			t.Errorf("%s: %q", name, got)
		}
	}
}

func TestAFailedDependencyKeepsItsLog(t *testing.T) {
	for name, is := range map[string]waitedFor{"by its container": {container: "shop-db-1"}, "by its service": {service: "db"}} {
		_, _, d := shopRig()
		d.LogTail = func(_ context.Context, id string, _ int) ([]byte, error) { return []byte("the log of " + id), nil }
		cause := fmt.Errorf("up: %w", errcode.Wrap(errcode.DockerComposeUnavailable, is, "container shop-db-1, which another one waits for, exited (1); its log may say why"))
		got := WithLog(keepLog(context.Background(), d, shop, cause), errcode.From(cause).Detail)
		if strings.Contains(got, "may say why") || !strings.HasSuffix(got, "\nthe log of c-db") {
			t.Errorf("%s: %q", name, got)
		}
	}
	if got := WithLog(errors.New("the pull failed"), "detail; its log may say why"); got != "detail; its log may say why" {
		t.Errorf("a failure of no container changes the text: %q", got)
	}
}

func TestAKeptLogHidesTheEnvironment(t *testing.T) {
	c := dockerapi.ContainerJSON{}
	c.Config.Env = []string{"API_KEY=s3cret-value", "PORT=8080", "EMPTY=", "ALONE"}
	got := masked("start on 8080 with s3cret-value, not s3cret", c)
	if strings.Contains(got, "s3cret-value") || !strings.HasPrefix(got, "start on 8080 with ") || !strings.HasSuffix(got, ", not s3cret") {
		t.Errorf("it keeps %q", got)
	}
}
