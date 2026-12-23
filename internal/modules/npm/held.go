package npm

import (
	"context"

	"github.com/darkraise/darkpanel/internal/core"
)

// refuseHeld refuses, Definite, while a backup run or a restore works on a volume of the instance, whose container it
// keeps stopped.
func (n nm) refuseHeld(ctx context.Context) error {
	return core.Definite(n.d.held(ctx, "", dataVolume, certVolume))
}

func (h deployHandler) UndoCheck(ctx context.Context, _ core.Env, _ []core.Effect) error {
	return h.n.refuseHeld(ctx)
}

func (h instanceUpgradeHandler) UndoCheck(ctx context.Context, _ core.Env, _ []core.Effect) error {
	return h.n.refuseHeld(ctx)
}
