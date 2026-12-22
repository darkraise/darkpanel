package lifecycle

import (
	"context"
	"encoding/json"

	"github.com/darkraise/darkpanel/internal/core"
)

// Available runs ref's Spec.Available under Protect with the env of a call
// without a principal, and returns its error, whose text is the reason the
// action is unavailable (spec 1.7). An action that declares no Available is
// available. An unknown action, or one of the other side, is action.unknown.
func (e *Engine) Available(ctx context.Context, ref core.ActionRef) error {
	def, err := e.action(ref)
	if err != nil {
		return err
	}
	if def.Spec.Available == nil {
		return nil
	}
	return e.protect(ref, "Available", func() error { return def.Spec.Available(ctx, e.env(core.Principal{}, def)) })
}

// Relay runs the Relay of def, an agent's reveal that declares one, as p on
// what host hostID answered to input.
func (e *Engine) Relay(ctx context.Context, p core.Principal, def core.ActionDef, hostID string, input, answer json.RawMessage) (json.RawMessage, error) {
	var out json.RawMessage
	err := e.protect(def.Ref(), "Relay", func() (err error) {
		out, err = def.Spec.Relay(ctx, e.env(p, def), hostID, input, answer)
		return err
	})
	return out, err
}
