// Package backups is the backups module (M12 spec section 2): restic
// repositories on each host at the fleet's destinations, plans run in their
// own systemd units, and restores. Its controller half, in
// internal/modules/backups/controller, holds the destinations.
package backups

import (
	"embed"
	"io/fs"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/ext"
	"github.com/darkraise/darkpanel/internal/modules/backups/controller"
	"github.com/darkraise/darkpanel/internal/paths"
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

type module struct{}

var _ ext.Controller = module{}

// Module returns the backups module.
func Module() core.Module { return module{} }

// Manifest declares the module: its trees, its actions and migrations.
func (module) Manifest() core.Manifest {
	return core.Manifest{
		ID:             ID,
		Version:        1,
		DefaultEnabled: true,
		Actions:        append(append(controller.Actions(), repoActions()...), probeActions()...),
		Migrations: map[core.Side]fs.FS{
			core.SideAgent:      migrations("agent"),
			core.SideController: migrations("controller"),
		},
		OwnedPaths: []core.OwnedPath{
			{Path: ToolsDir, Kind: core.OwnedTree},
			{Path: CacheDir, Kind: core.OwnedTree},
			{Path: StateDir, Kind: core.OwnedTree},
			{Path: RestoresDir, Kind: core.OwnedTree, Keep: true},
		},
	}
}

// Controller hands the repository actions and the destination test the
// controller's dispatcher and runs the credentials pusher.
func (module) Controller(deps ext.Deps) ([]ext.Route, []ext.Service, error) {
	return nil, controller.Services(deps), nil
}
