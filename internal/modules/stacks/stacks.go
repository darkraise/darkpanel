// Package stacks is the Compose stacks module (M12 spec section 4): Compose
// projects deployed from a Git repository, each with its checkout, its data
// directory and its .env file in one directory of the module's tree.
package stacks

import (
	"context"
	"embed"
	"errors"
	"io/fs"
	"os"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/ext"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine"
	"github.com/darkraise/darkpanel/internal/modules/firewall"
	"github.com/darkraise/darkpanel/internal/modules/stacks/controller"
	"github.com/darkraise/darkpanel/internal/paths"
	"github.com/darkraise/darkpanel/internal/platform"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// ID is the module id.
const ID = "stacks"

// TreeDir holds one directory for each stack. It is the operator's data,
// which uninstall leaves in place.
const TreeDir = paths.DataRoot + "/stacks"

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

// dockerAPI is the part of the Docker Engine API the module calls;
// *dockerapi.Client has it.
type dockerAPI interface {
	engine.API
	ListContainers(ctx context.Context, opts dockerapi.ListContainersOptions) ([]dockerapi.ContainerSummary, error)
	ListVolumes(ctx context.Context, filters dockerapi.Filters) ([]dockerapi.Volume, error)
	ListNetworks(ctx context.Context, filters dockerapi.Filters) ([]dockerapi.Network, error)
	StopContainer(ctx context.Context, id string, timeout time.Duration) (bool, error)
	RemoveContainer(ctx context.Context, id string, opts dockerapi.RemoveContainerOptions) error
	RemoveVolume(ctx context.Context, name string, force bool) error
	RemoveNetwork(ctx context.Context, id string) error
	InspectContainer(ctx context.Context, id string) (dockerapi.ContainerJSON, error)
	InspectImage(ctx context.Context, ref string) (dockerapi.ImageInspect, error)
	InspectImageIdentity(ctx context.Context, ref string) (dockerapi.ImageInspect, error)
	TagImage(ctx context.Context, id, repo, tag string) error
	CheckAuth(ctx context.Context, auth dockerapi.RegistryAuth) error
}

// deps is what the module reaches outside core.Env; tests replace it.
type deps struct {
	docker  dockerAPI
	treeDir string
	// runtime holds the 0700 directory of the files of each call;
	// runtimeBase() when empty.
	runtime string
	// lstat looks for the Docker Compose plugin and the ssh client; with
	// readFile it is what engine.CheckComposeRun reads the host with before
	// each Compose run.
	lstat    func(string) (fs.FileInfo, error)
	readFile func(string) ([]byte, error)
	// logTail is the last lines of a container's log.
	logTail func(ctx context.Context, id string, lines int) ([]byte, error)
	// gitInstalled reports whether platform.GitPath is on the host.
	gitInstalled func() (bool, error)
	// keyPair makes a deploy key: the OpenSSH private key and the
	// authorized_keys line of its public half.
	keyPair func(comment string) (private, public string, err error)
	// healthPoll is how often a deploy's wait inspects the containers, and
	// healthWait, when set, replaces every stack's health wait.
	healthPoll, healthWait time.Duration
	// planFetch, when set, replaces planFetchTimeout.
	planFetch time.Duration
	// planLock, when set, replaces planLockWait.
	planLock time.Duration
	// plan and config, when set, replace planTimeout and configTimeout.
	plan, config time.Duration
	// resolved checks a resolved configuration; CheckResolved when nil.
	resolved func(cfg []byte, repoDir, dataDir string) []Violation
}

type module struct{ d deps }

// Module returns the stacks module.
func Module() core.Module {
	docker := dockerapi.New(dockerapi.DefaultSocket)
	return module{d: deps{
		docker: docker, logTail: docker.LogTail, treeDir: TreeDir, lstat: os.Lstat, readFile: os.ReadFile, gitInstalled: gitInstalled,
		keyPair: keyPair, healthPoll: 2 * time.Second,
	}}
}

func gitInstalled() (bool, error) {
	switch _, err := os.Stat(platform.GitPath); {
	case err == nil:
		return true, nil
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	default:
		return false, err
	}
}

// Manifest declares the module: its tree, its actions and migrations. It is
// available on a host whose Docker Engine answers and that has the Compose
// plugin (spec 0).
func (m module) Manifest() core.Manifest {
	return core.Manifest{
		ID:             ID,
		Version:        1,
		DefaultEnabled: true,
		Actions:        m.stackActions(),
		Preflight:      []core.PreflightCheck{{ID: ID + ".docker", Run: m.dockerCheck}},
		Migrations:     map[core.Side]fs.FS{core.SideAgent: migrations("agent"), core.SideController: migrations("controller")},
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
		return errors.New("Install Docker to use stacks: " + strings.TrimPrefix(err.Error(), "docker: "))
	}
	if err := engine.CheckCompose(m.d.lstat); err != nil {
		return errors.New("Install the Docker Compose plugin to use stacks: " + strings.TrimPrefix(err.Error(), "docker: "))
	}
	return nil
}

// available refuses an action on a host whose Docker Engine stopped
// answering since the last preflight.
func (m module) available(ctx context.Context, env core.Env) error {
	if err := m.dockerCheck(ctx, env); err != nil {
		return core.Definite(errcode.New(errcode.ModuleUnavailable, err.Error()))
	}
	return nil
}

var _ ext.Controller = module{}

// Controller runs the stacks.poll service, which fetches each stack at its
// poll interval and deploys new heads of stacks with auto-deploy on.
func (module) Controller(deps ext.Deps) ([]ext.Route, []ext.Service, error) {
	return nil, controller.Services(deps), nil
}
