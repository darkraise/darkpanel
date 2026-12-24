package headscale

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/firewall"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// daemon is a Docker Engine, as the check of the module asks it.
type daemon struct {
	dockerAPI
	err error
}

func (d daemon) Version(context.Context) (dockerapi.VersionInfo, error) {
	return dockerapi.VersionInfo{APIVersion: dockerapi.MaxAPIVersion}, d.err
}

// The controller repeats the check, which would start a Docker that somebody has
// stopped.
func TestPreflightLeavesAStoppedDockerAlone(t *testing.T) {
	units := &taskUnits{active: map[string]bool{firewall.DockerSocket: true}}
	m := module{d: deps{docker: daemon{err: errors.New("a stopped Docker was asked")}}}
	if err := m.Manifest().Preflight[0].Run(t.Context(), core.Env{Units: units}); err != nil {
		t.Error(err)
	}
}

func TestManifest(t *testing.T) {
	m := module{d: deps{docker: daemon{}}}.Manifest()
	if m.ID != "headscale" || m.Version != 1 || !m.DefaultEnabled || len(m.OwnedPaths) != 1 ||
		m.OwnedPaths[0].Path != "/var/lib/darkpanel/agent/headscale-copies" || m.OwnedPaths[0].Kind != core.OwnedManagedDir {
		t.Errorf("manifest %+v, want a module that is on and owns the copies of the data alone", m)
	}
	if len(m.Preflight) != 1 || m.Preflight[0].ID != "headscale.docker" {
		t.Fatalf("preflight %+v, want the one Docker check", m.Preflight)
	}
	if err := m.Preflight[0].Run(t.Context(), core.Env{}); err != nil {
		t.Errorf("on a host with Docker: %v", err)
	}
	without := module{d: deps{docker: daemon{err: fmt.Errorf("%w: dial unix /var/run/docker.sock: %w", dockerapi.ErrUnavailable, fs.ErrNotExist)}}}.Manifest()
	if err := without.Preflight[0].Run(t.Context(), core.Env{}); err == nil ||
		!strings.HasPrefix(err.Error(), "Install Docker to run a Headscale server: the Docker socket /var/run/docker.sock is missing") {
		t.Errorf("on a host without Docker: %v, want what to do and why", err)
	}
}
