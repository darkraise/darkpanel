// Package engine is the Docker Engine check the docker module and the
// modules that build on Docker share: the daemon answers on its socket with
// an API version the client can use. It is a leaf package, so a module that
// the docker module itself imports may use it.
package engine

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strconv"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// Timeout bounds the check's call to the daemon: the runtime runs
// preflights in sequence while it opens, so a daemon that accepts the
// connection and never answers would otherwise hold up the agent's start.
const Timeout = 10 * time.Second

// ErrNoAnswer is Check's error for a daemon silent for Timeout.
var ErrNoAnswer = fmt.Errorf("docker: the Docker daemon did not answer on %s within %s", dockerapi.DefaultSocket, Timeout)

// PluginDir is the system directory of the Docker CLI plugins, and
// ComposePlugin the Compose plugin in it.
const (
	PluginDir     = "/usr/libexec/docker/cli-plugins"
	ComposePlugin = PluginDir + "/docker-compose"
)

// CheckCompose reports why the Docker Compose plugin cannot be used, or
// nil: lstat finds ComposePlugin. It checks presence alone; the docker
// module checks the plugin's owner and mode before each Compose run.
func CheckCompose(lstat func(string) (fs.FileInfo, error)) error {
	switch _, err := lstat(ComposePlugin); {
	case err == nil:
		return nil
	case errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("docker: the Docker Compose plugin %s is missing; install the Docker Compose plugin", ComposePlugin)
	default:
		return fmt.Errorf("docker: check %s: %w", ComposePlugin, err)
	}
}

// API is the one Engine call the check makes; *dockerapi.Client has it.
type API interface {
	Version(ctx context.Context) (dockerapi.VersionInfo, error)
}

// Check reports why the Docker Engine cannot be used, or nil: the daemon
// answers within Timeout on clock, nil being the system clock, with an API
// version of at least dockerapi.MinAPIVersion.
func Check(ctx context.Context, api API, clock core.Clock) error {
	if clock == nil {
		clock = core.SystemClock{}
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	timer := clock.AfterFunc(Timeout, func() { cancel(ErrNoAnswer) })
	defer timer.Stop()
	_, err := Probe(ctx, api)
	if err != nil && errors.Is(context.Cause(ctx), ErrNoAnswer) {
		return ErrNoAnswer
	}
	return err
}

// Probe asks the daemon for its version once and returns it, or the reason
// the engine cannot be used.
func Probe(ctx context.Context, api API) (dockerapi.VersionInfo, error) {
	v, err := api.Version(ctx)
	switch {
	case errors.Is(err, dockerapi.ErrUnavailable) && errors.Is(err, fs.ErrNotExist):
		return dockerapi.VersionInfo{}, fmt.Errorf("docker: the Docker socket %s is missing; install Docker Engine and start it", dockerapi.DefaultSocket)
	case errors.Is(err, dockerapi.ErrUnavailable):
		return dockerapi.VersionInfo{}, fmt.Errorf("docker: the Docker daemon is not reachable on %s: %w", dockerapi.DefaultSocket, err)
	case err != nil:
		return dockerapi.VersionInfo{}, fmt.Errorf("docker: ask the daemon for its version: %w", err)
	}
	got, ok := ParseAPIVersion(v.APIVersion)
	if !ok {
		return dockerapi.VersionInfo{}, fmt.Errorf("docker: the daemon reports the API version %q, which is not <major>.<minor>", v.APIVersion)
	}
	need, _ := ParseAPIVersion(dockerapi.MinAPIVersion)
	if got[0] < need[0] || got[0] == need[0] && got[1] < need[1] {
		return dockerapi.VersionInfo{}, fmt.Errorf("docker: the Docker API is %s; Docker Engine 25 (API %s) or later is needed", v.APIVersion, dockerapi.MinAPIVersion)
	}
	return v, nil
}

// ParseAPIVersion reads "<major>.<minor>" as two non-negative integers, the
// way dockerapi's client reads it when it negotiates, so that the check and
// the client accept the same daemons.
func ParseAPIVersion(s string) ([2]int, bool) {
	major, minor, found := strings.Cut(s, ".")
	maj, err1 := strconv.Atoi(major)
	mnr, err2 := strconv.Atoi(minor)
	if !found || err1 != nil || err2 != nil || maj < 0 || mnr < 0 {
		return [2]int{}, false
	}
	return [2]int{maj, mnr}, true
}
