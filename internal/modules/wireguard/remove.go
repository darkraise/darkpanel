package wireguard

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
	"github.com/darkraise/darkpanel/internal/platform/wg"
)

type interfaceRemove struct{ h host }

// holding is what this host has of the network with that id. It is asked by the
// record, whose removal therefore comes last.
func (r interfaceRemove) holding(ctx context.Context, env core.Env, in mesh.InterfaceRemoveInput) (present, error) {
	records, err := r.h.records(env)
	if err != nil {
		return present{}, err
	}
	i := slices.IndexFunc(records, func(o record) bool { return o.Network == in.Network })
	if i < 0 {
		return present{}, nil
	}
	p, err := r.h.present(ctx, env, records[i].Name)
	if err != nil || p.record == nil || p.device == nil {
		return p, err
	}
	sockets, err := r.h.sockets()
	if err != nil {
		return p, fmt.Errorf("wireguard: read the sockets: %w", err)
	}
	return p, r.h.keepsAgents(ctx, env, in.Guarded, sockets, loss{record: p.record, name: p.record.Name, device: *p.device, gone: true, whole: true})
}

func (r interfaceRemove) Plan(ctx context.Context, env core.Env, in mesh.InterfaceRemoveInput) (core.PlanOutcome, error) {
	p, err := r.holding(ctx, env, in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	out := core.PlanOutcome{Diff: []core.DiffLine{}, Guards: []core.Guard{}, StateHash: p.hash()}
	if old := p.record; old != nil {
		if p.device != nil {
			out.Diff = append(out.Diff, line("-", "%s: %s, port %d, %d peers", mesh.Interface(old.Name), old.Address, old.Port, len(old.Peers)))
		}
		if p.unit.text != "" {
			out.Diff = append(out.Diff, line("-", "%s", unitName(old.Name)))
		}
		out.Diff = append(out.Diff, line("-", "this host's record of the network %s and its key", old.Name))
	}
	return out, nil
}

// Apply takes the interface down with its unit, which would otherwise bring it
// back, and then what is left. What is gone already is passed over, so the next
// change completes one that was cut off.
func (r interfaceRemove) Apply(ctx context.Context, env core.Env, in mesh.InterfaceRemoveInput) (mesh.InterfaceRemoved, error) {
	out := mesh.InterfaceRemoved{Network: in.Network}
	p, err := r.holding(ctx, env, in)
	if err != nil || p.record == nil {
		return out, err
	}
	name := p.record.Name
	if err := stop(ctx, env, name, p.unit); err != nil {
		return out, err
	}
	release, err := lockDir(ctx, r.h.dir)
	if err != nil {
		return out, err
	}
	defer release()
	if err := r.h.remove(mesh.Interface(name)); err != nil && !errors.Is(err, wg.ErrForeign) {
		return out, r.h.refused(*p.record, err)
	}
	if err := dropUnit(ctx, env, name); err != nil {
		return out, err
	}
	return out, errors.Join(env.Files.RemoveManaged(ctx, ID, recordDir, seenFile(name)), env.Files.RemoveManaged(ctx, ID, recordDir, recordFile(name)))
}

// Verify looks for the record alone: the rest went before it.
func (r interfaceRemove) Verify(_ context.Context, env core.Env, in mesh.InterfaceRemoveInput, _ mesh.InterfaceRemoved) error {
	records, err := r.h.records(env)
	if err == nil && slices.ContainsFunc(records, func(o record) bool { return o.Network == in.Network }) {
		err = fmt.Errorf("wireguard: the record of the network %s is still there", in.Network)
	}
	return err
}
