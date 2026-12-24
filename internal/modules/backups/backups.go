// Package backups is the backups module (M12 spec section 2): restic
// repositories on each host at the fleet's destinations, plans run in their
// own systemd units, and restores. Its controller half, in
// internal/modules/backups/controller, holds the destinations.
package backups

import (
	"context"
	"embed"
	"io/fs"
	"os"
	"slices"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/ext"
	"github.com/darkraise/darkpanel/internal/modules/backups/controller"
	"github.com/darkraise/darkpanel/internal/modules/firewall"
	"github.com/darkraise/darkpanel/internal/paths"
	"github.com/darkraise/darkpanel/internal/platform"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// ID is the module id.
const ID = "backups"

// The trees the module writes. Restored copies are the operator's data,
// which uninstall leaves in place.
const (
	ToolsDir    = "/var/lib/darkpanel/tools"
	CacheDir    = "/var/cache/darkpanel-restic"
	StateDir    = "/var/lib/darkpanel/backups"
	RestoresDir = paths.DataRoot + "/restores"
)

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

// deps is what the module reaches outside core.Env; tests replace it.
type deps struct {
	unitDir  string // core.UnitSetDir
	binary   string // the darkpanel binary the plan units run
	readFile func(name string) ([]byte, error)
	stat     func(name string) (fs.FileInfo, error)
	zone     func() string // the host's time zone, "" when it is not known
	volume   func(ctx context.Context, name string) (at place, ok bool, err error)
	users    func(ctx context.Context, volume string) (volumeUse, error)
	writers  func(ctx context.Context, paths []string) ([]container, error)
	instance func(ctx context.Context, env core.Env, name string) (bool, error)
	// restoresDir is the tree side-by-side restores go to, lockWait how
	// long a restore waits for the host's backup lock, and free the free
	// bytes of a directory's file system.
	restoresDir string
	lockWait    time.Duration
	free        func(dir string) (uint64, error)
}

type module struct{ d deps }

var _ ext.Controller = module{}

// Module returns the backups module.
func Module() core.Module {
	return module{d: deps{unitDir: core.UnitSetDir, binary: paths.Production().Binary(), readFile: os.ReadFile, stat: os.Stat, zone: platform.TimeZone,
		volume: dockerVolume, users: volumeUsers, writers: pathWriters, instance: managedInstance, restoresDir: RestoresDir, lockWait: HostLockWait, free: freeBytes}}
}

// dockerVolume is where the data of Docker volume name is; ok is false when
// there is no such volume. One that no run reads has no place: its runs tell
// why.
func dockerVolume(ctx context.Context, name string) (at place, ok bool, err error) {
	docker := newDocker()
	defer docker.Close()
	v, err := docker.InspectVolume(ctx, name)
	if err != nil {
		if dockerapi.IsNotFound(err) {
			err = nil
		}
		return place{}, false, err
	}
	if at, err = dataOf(name, v); err != nil {
		at = place{}
	}
	return at, true, nil
}

// Manifest declares the module: its trees, its actions and migrations.
func (m module) Manifest() core.Manifest {
	return core.Manifest{
		ID:             ID,
		Version:        1,
		DefaultEnabled: true,
		Actions: slices.Concat(controller.Actions(), repoActions(), probeActions(), m.planActions(), []core.ActionDef{runListAction()}, snapshotActions(),
			m.restoreActions()),
		Migrations: map[core.Side]fs.FS{
			core.SideAgent:      migrations("agent"),
			core.SideController: migrations("controller"),
		},
		OwnedPaths: []core.OwnedPath{
			{Path: ToolsDir, Kind: core.OwnedTree},
			{Path: CacheDir, Kind: core.OwnedTree},
			{Path: StateDir, Kind: core.OwnedTree},
			{Path: RestoresDir, Kind: core.OwnedTree, Keep: true},
			{Path: core.UnitSetDir, Kind: core.OwnedUnitSet, Pattern: UnitPattern},
		},
		ExternalUnits: firewall.DockerUnits(),
	}
}

// Controller hands the repository actions and the destination test the
// controller's dispatcher and runs the credentials pusher.
func (module) Controller(deps ext.Deps) ([]ext.Route, []ext.Service, error) {
	return nil, controller.Services(deps), nil
}
