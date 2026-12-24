package dstate

import (
	"context"
	"encoding/json"
	"reflect"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// SameState reports whether two state documents hold the same JSON value.
func SameState(a, b json.RawMessage) bool {
	var va, vb any
	return json.Unmarshal(a, &va) == nil && json.Unmarshal(b, &vb) == nil && reflect.DeepEqual(va, vb)
}

// Untouched reports whether the Engine call of the intended effect e, which
// failed with err, is known to have changed nothing: the daemon answered, so
// the call is over, and observe finds the object as e.Before has it. The daemon
// refuses with a 5xx answer too, for example when a host port is taken.
func Untouched(ctx context.Context, env core.Env, e core.Effect, err error,
	observe func(context.Context, core.Env, core.Effect) (core.Observation, error)) bool {
	if !dockerapi.IsAnswer(err) {
		return false
	}
	// Before is in the Recorded form or, as what an undo restores, in the
	// Restored one, which an observer renders for an undone effect.
	for _, state := range []core.EffectState{core.EffectIntended, core.EffectUndone} {
		e.State = state
		if obs, err := observe(ctx, env, e); err == nil && SameState(obs.Current.State, e.Before.State) {
			return e.Kind != core.EffectCreate || obs.Matches == 0
		}
	}
	return false
}
