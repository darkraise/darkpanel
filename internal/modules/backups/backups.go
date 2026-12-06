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

func controllerMigrations() fs.FS {
	sub, err := fs.Sub(migrationsFS, "migrations/controller")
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

// Manifest declares the module: its trees, the controller's destination
// actions and the controller migration.
func (module) Manifest() core.Manifest {
	return core.Manifest{
		ID:             ID,
		Version:        1,
		DefaultEnabled: true,
		Actions:        controller.Actions(),
		Migrations:     map[core.Side]fs.FS{core.SideController: controllerMigrations()},
		OwnedPaths: []core.OwnedPath{
			{Path: ToolsDir, Kind: core.OwnedTree},
			{Path: CacheDir, Kind: core.OwnedTree},
			{Path: StateDir, Kind: core.OwnedTree},
			{Path: RestoresDir, Kind: core.OwnedTree, Keep: true},
		},
	}
}

// Controller contributes nothing yet: the destinations are actions only.
func (module) Controller(ext.Deps) ([]ext.Route, []ext.Service, error) { return nil, nil, nil }
