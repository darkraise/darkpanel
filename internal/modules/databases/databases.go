// Package databases is the managed database module (M12 spec section 3):
// PostgreSQL and MySQL instances, each one Compose project the module
// generates, with its data in a named volume.
package databases

import (
	"context"
	"embed"
	"errors"
	"io"
	"io/fs"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine"
	"github.com/darkraise/darkpanel/internal/modules/docker/update"
	"github.com/darkraise/darkpanel/internal/modules/firewall"
	"github.com/darkraise/darkpanel/internal/paths"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// ID is the module id.
const ID = "databases"

// TreeDir holds one directory of generated files for each instance. It is
// the operator's data, which uninstall leaves in place.
const TreeDir = paths.DataRoot + "/databases"

// healthWait is how long a started instance may take to report healthy.
const healthWait = 3 * time.Minute

//go:embed migrations
var migrationsFS embed.FS

func migrations(side string) fs.FS {
	sub, err := fs.Sub(migrationsFS, "migrations/"+side)
	if err != nil {
		// fs.Sub fails only for an invalid path, and this one is a constant.
		panic(err)
	}
	return sub
}

// Execer runs a command in a container with its input and output attached;
// *dockerapi.Client is one.
type Execer interface {
	ExecAttach(ctx context.Context, container string, ec dockerapi.ExecCreate, stdin io.Reader, stdout io.Writer) (exitCode int, stderrTail []byte, err error)
}

// dockerAPI is the part of the Docker Engine API the module calls;
// *dockerapi.Client has it.
type dockerAPI interface {
	engine.API
	Execer
	update.API
	InspectVolume(ctx context.Context, name string) (dockerapi.Volume, error)
	InspectNetwork(ctx context.Context, id string) (dockerapi.Network, error)
	CreateNetwork(ctx context.Context, n dockerapi.NetworkCreate) (string, error)
	StartContainer(ctx context.Context, id string) (bool, error)
	StopContainer(ctx context.Context, id string, timeout time.Duration) (bool, error)
	RestartContainer(ctx context.Context, id string, timeout time.Duration) error
	RemoveContainer(ctx context.Context, id string, opts dockerapi.RemoveContainerOptions) error
	ListVolumes(ctx context.Context, f dockerapi.Filters) ([]dockerapi.Volume, error)
	RemoveVolume(ctx context.Context, name string, force bool) error
	CheckAuth(ctx context.Context, auth dockerapi.RegistryAuth) error
}

// deps is what the module reaches outside core.Env; tests replace it.
type deps struct {
	docker   dockerAPI
	treeDir  string
	portFree func(port int) bool
	// healthWait bounds the wait for a started instance, polled every
	// healthPoll.
	healthWait, healthPoll time.Duration
	// createWait bounds a create's own work. It ends before the action's time
	// does, after which the engine puts its own error in place of the create's
	// and nobody would read what became of the instance.
	createWait time.Duration
	// startWait bounds the wait of a start or restart for its instance to
	// report healthy.
	startWait time.Duration
	password  func() (string, error)
	// lstat looks for the Docker Compose plugin; with readFile it is what
	// engine.CheckComposeRun reads the host with before each Compose run.
	lstat    func(string) (fs.FileInfo, error)
	readFile func(string) ([]byte, error)
	// logTail is the last lines of a container's log.
	logTail func(ctx context.Context, id string, lines int) ([]byte, error)
	plansOf PlansOf
}

// PlansOf answers the backup plans that dump an instance.
type PlansOf func(ctx context.Context, db *store.DB, instance string) ([]string, error)

type module struct{ d deps }

// Module returns the databases module. The backups module, which knows
// plansOf, builds on this one, so it is handed over.
func Module(plansOf PlansOf) core.Module {
	docker := dockerapi.New(dockerapi.DefaultSocket)
	return module{d: deps{
		docker: docker, logTail: docker.LogTail, treeDir: TreeDir, portFree: portFree,
		healthWait: healthWait, healthPoll: 2 * time.Second, createWait: createTimeout - 30*time.Second, startWait: startWait, password: newPassword, lstat: os.Lstat,
		readFile: os.ReadFile, plansOf: plansOf,
	}}
}

// portFree reports whether nothing listens on a loopback TCP port now.
func portFree(port int) bool {
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return false
	}
	_ = ln.Close()
	return true
}

// Manifest declares the module: its tree, its actions and migrations. It is
// available on a host whose Docker Engine answers (spec 3).
func (m module) Manifest() core.Manifest {
	return core.Manifest{
		ID:             ID,
		Version:        1,
		DefaultEnabled: true,
		Actions:        slices.Concat(m.instanceActions(), m.lifecycleActions(), m.updateActions(), m.sqlActions(), m.readActions()),
		Preflight:      []core.PreflightCheck{{ID: ID + ".docker", Run: m.dockerCheck}},
		Migrations:     map[core.Side]fs.FS{core.SideAgent: migrations("agent")},
		OwnedPaths:     []core.OwnedPath{{Path: TreeDir, Kind: core.OwnedTree, Keep: true}},
		ExternalUnits:  firewall.DockerUnits(),
	}
}

// dockerCheck is the module's preflight: the docker module's Engine check
// and the Compose plugin's presence, reported as what the operator has to do.
// A plugin that must not run leaves the reads, which do without it, and is
// their composeIssue.
func (m module) dockerCheck(ctx context.Context, env core.Env) error {
	var err error
	// The controller repeats this check, and a connection would start a Docker that
	// somebody has stopped. Whoever uses the module then starts it.
	if !firewall.DockerStopped(ctx, env) {
		err = engine.Check(ctx, m.d.docker, env.Clock)
	}
	if err != nil {
		return errors.New("Install Docker to use databases: " + strings.TrimPrefix(err.Error(), "docker: "))
	}
	if err := engine.CheckCompose(m.d.lstat); err != nil {
		return errors.New("Install the Docker Compose plugin to use databases: " + strings.TrimPrefix(err.Error(), "docker: "))
	}
	return nil
}

// composeRuns refuses a plan whose apply would run Compose and could not.
func (m module) composeRuns() error { return engine.CheckComposeRun(m.d.lstat, m.d.readFile) }

// available refuses an action on a host whose Docker Engine stopped
// answering since the last preflight.
func (m module) available(ctx context.Context, env core.Env) error {
	if err := m.dockerCheck(ctx, env); err != nil {
		return core.Definite(errcode.New(errcode.ModuleUnavailable, err.Error()))
	}
	return nil
}
