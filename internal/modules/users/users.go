// Package users is the users and SSH module (M11 spec section 3): local accounts, SSH keys and the SSH daemon.
package users

import (
	"os"
	"path/filepath"
	"slices"

	"github.com/darkraise/darkpanel/internal/core"
)

// ID is the module id.
const ID = "users"

// deps is what the module reaches outside core.Env; tests replace it.
type deps struct {
	readFile func(name string) ([]byte, error)
	glob     func(pattern string) ([]string, error)
	// sameRoot reports whether the process of the directory proc in /proc sees
	// the agent's root directory as its own, unlike one in a container.
	sameRoot func(proc string) bool
}

type module struct{ d deps }

// Module returns the users module.
func Module() core.Module { return hostModule() }

func hostModule() module {
	return module{d: deps{readFile: os.ReadFile, glob: filepath.Glob, sameRoot: sameRoot}}
}

func sameRoot(proc string) bool {
	own, err := os.Stat("/")
	if err != nil {
		return false
	}
	its, err := os.Stat(filepath.Join(proc, "root"))
	return err == nil && os.SameFile(own, its)
}

// Manifest declares the module.
func (m module) Manifest() core.Manifest {
	return core.Manifest{
		ID: ID, Version: 1, DefaultEnabled: true,
		Actions: slices.Concat(m.accountActions(), m.keyActions(), m.sshdActions()),
		OwnedPaths: []core.OwnedPath{
			{Path: stateDir, Kind: core.OwnedManagedDir, Pattern: `^expiry-[a-z_][a-z0-9_-]{0,31}$`},
			{Path: dropInFile, Kind: core.OwnedFile},
		},
		ExternalUnits: []core.ExternalUnit{{Name: sshUnit, Ops: []string{core.UnitOpState, core.UnitOpReload}}},
	}
}
