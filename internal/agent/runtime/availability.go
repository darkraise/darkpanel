package runtime

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
)

var _ core.AgentAvailability = (*Runtime)(nil)

// Availability runs moduleID's preflight checks again, as Preflight does, and
// answers which of the module's agent-side actions are available (spec 1.7).
// When the preflight fails, the module and every action are unavailable with
// its reason; otherwise each action name is asked through the engine's
// Available at its highest version. An unknown module is not_found.
func (r *Runtime) Availability(ctx context.Context, moduleID string) (core.ModuleAvailability, error) {
	st, err := r.Preflight(ctx, moduleID)
	if err != nil {
		return core.ModuleAvailability{}, err
	}
	out := core.ModuleAvailability{Module: moduleID, Available: st.Available, Reason: st.Reason,
		Actions: []core.ActionAvailability{}}
	for _, def := range r.latestActions(moduleID) {
		a := core.ActionAvailability{Name: def.Spec.Name, Available: st.Available, Reason: st.Reason}
		if st.Available {
			if err := r.engine.Available(ctx, def.Ref()); err != nil {
				a.Available, a.Reason = false, err.Error()
			}
		}
		out.Actions = append(out.Actions, a)
	}
	return out, nil
}

// latestActions returns the highest version of every agent-side action of
// moduleID, sorted by name.
func (r *Runtime) latestActions(moduleID string) []core.ActionDef {
	m, _ := r.cfg.Registry.Module(moduleID)
	latest := map[string]core.ActionDef{}
	for _, def := range m.Actions {
		if def.Spec.Side == core.SideAgent && def.Spec.Version > latest[def.Spec.Name].Spec.Version {
			latest[def.Spec.Name] = def
		}
	}
	return slices.SortedFunc(maps.Values(latest), func(a, b core.ActionDef) int { return strings.Compare(a.Spec.Name, b.Spec.Name) })
}
