package wireguard

import (
	"context"
	"errors"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
	"github.com/darkraise/darkpanel/internal/platform/wg"
)

// UninstallOptions declares none.
func (module) UninstallOptions() []core.UninstallOption { return nil }

// Uninstall takes the interfaces down that are left once the units have stopped,
// also when the data stays.
func (module) Uninstall(ctx context.Context, _ core.Env, _ bool, _ map[string]string) error {
	return production().uninstall(ctx)
}

// uninstall removes the interface of every record, damaged ones too. A unit takes
// its interface down when it stops, but systemd runs nothing for one that did not
// start.
func (h host) uninstall(ctx context.Context) error {
	names, err := h.names()
	if err != nil || len(names) == 0 {
		return err
	}
	release, err := lockDir(ctx, h.dir)
	if err != nil {
		return err
	}
	defer release()
	for _, name := range names {
		if gone := h.remove(mesh.Interface(name)); !errors.Is(gone, wg.ErrForeign) {
			err = errors.Join(err, gone)
		}
	}
	return err
}
