// Package wireguard is the module that keeps private networks between hosts
// and devices. The controller holds what is wanted; each host has an interface
// of the kernel for each network it is in, a record that the interface is made
// from, and a unit that brings it back at boot.
package wireguard

import (
	"embed"
	"io/fs"
	"slices"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/ext"
	"github.com/darkraise/darkpanel/internal/modules/firewall"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/controller"
)

// ID is the module id.
const ID = "wireguard"

//go:embed migrations
var migrations embed.FS

type module struct{}

var _ ext.Controller = module{}

// Module returns the wireguard module.
func Module() core.Module { return module{} }

// Manifest declares the module. It is on for every host, since it does nothing
// until an admin puts the host into a network, and it has no preflight check: a
// host whose kernel has no WireGuard says so when it is asked to join one.
func (module) Manifest() core.Manifest {
	tables, err := fs.Sub(migrations, "migrations/controller")
	if err != nil {
		panic(err) // fs.Sub fails only for an invalid path, and this one is a constant
	}
	return core.Manifest{
		ID:             ID,
		Version:        1,
		DefaultEnabled: true,
		Actions:        slices.Concat(hostActions(), controller.Actions()),
		Migrations:     map[core.Side]fs.FS{core.SideController: tables},
		OwnedPaths: []core.OwnedPath{
			{Path: recordDir, Kind: core.OwnedManagedDir, Pattern: recordPattern},
			{Path: core.UnitSetDir, Kind: core.OwnedUnitSet, Pattern: unitPattern},
		},
		ExternalUnits: append(firewall.DockerUnits(), core.ExternalUnit{Name: controllerUnit, Ops: []string{core.UnitOpState}}),
	}
}

// Controller contributes what the controller does for the module beside its
// actions.
func (module) Controller(deps ext.Deps) ([]ext.Route, []ext.Service, error) {
	return nil, controller.Services(deps), nil
}
