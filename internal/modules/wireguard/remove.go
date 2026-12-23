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

// find is the name under which this host has the network of in, empty when it has
// nothing of it, and what it has. Its record says so, whose removal therefore
// comes last. Without one that can be read the name has to do: only Darkpanel
// makes a record or a unit of that name, and nobody else would take the interface
// down.
func (r interfaceRemove) find(ctx context.Context, env core.Env, in mesh.InterfaceRemoveInput) (name string, p present, err error) {
	records, err := r.h.records(env)
	if err != nil {
		return "", p, err
	}
	name = in.Name
	if i := slices.IndexFunc(records, func(o record) bool { return o.Network == in.Network }); i >= 0 {
		name = records[i].Name
	} else if name == "" || slices.ContainsFunc(records, func(o record) bool { return o.Name == name }) {
		return "", p, nil
	}
	if p, err = r.h.present(ctx, env, name); err == nil && p.file == nil && p.unit.text == "" {
		return "", present{}, nil
	}
	return name, p, err
}

// holding is find for a network that this host may let go of.
func (r interfaceRemove) holding(ctx context.Context, env core.Env, in mesh.InterfaceRemoveInput) (string, present, error) {
	name, p, err := r.find(ctx, env, in)
	if err != nil || p.device == nil {
		return name, p, err
	}
	sockets, err := r.h.sockets()
	if err != nil {
		return name, p, fmt.Errorf("wireguard: read the sockets: %w", err)
	}
	return name, p, r.h.keepsAgents(ctx, env, in.Guarded, sockets, loss{record: p.record, name: name, device: *p.device, gone: true, whole: true})
}

func (r interfaceRemove) Plan(ctx context.Context, env core.Env, in mesh.InterfaceRemoveInput) (core.PlanOutcome, error) {
	name, p, err := r.holding(ctx, env, in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	out := core.PlanOutcome{Diff: []core.DiffLine{}, Guards: []core.Guard{}, StateHash: p.hash()}
	if d := p.device; d != nil {
		is := fmt.Sprintf("port %d, %s", d.Port, mesh.Count(len(d.Peers), "peer"))
		for _, a := range d.Addresses {
			is = a.String() + ", " + is
		}
		out.Diff = append(out.Diff, line("-", "%s: %s", mesh.Interface(name), is))
	}
	if p.unit.text != "" {
		out.Diff = append(out.Diff, line("-", "%s", unitName(name)))
	}
	if p.file != nil {
		out.Diff = append(out.Diff, line("-", "this host's record of the network %s and its key", name))
	}
	return out, nil
}

// Apply takes the interface down with its unit, which would otherwise bring it
// back, and then what is left. What is gone already is passed over, so the next
// change completes one that was cut off.
func (r interfaceRemove) Apply(ctx context.Context, env core.Env, in mesh.InterfaceRemoveInput) (mesh.InterfaceRemoved, error) {
	out := mesh.InterfaceRemoved{Network: in.Network}
	name, p, err := r.holding(ctx, env, in)
	if err != nil || name == "" {
		return out, err
	}
	if err := stop(ctx, env, name, p.unit); err != nil {
		return out, err
	}
	release, err := lockDir(ctx, r.h.dir)
	if err != nil {
		return out, err
	}
	defer release()
	if err := r.h.remove(mesh.Interface(name)); err != nil && !errors.Is(err, wg.ErrForeign) {
		return out, r.h.refused(record{Name: name}, err)
	}
	if err := dropUnit(ctx, env, name); err != nil {
		return out, err
	}
	return out, errors.Join(env.Files.RemoveManaged(ctx, ID, recordDir, seenFile(name)), env.Files.RemoveManaged(ctx, ID, recordDir, recordFile(name)))
}

func (r interfaceRemove) Verify(ctx context.Context, env core.Env, in mesh.InterfaceRemoveInput, _ mesh.InterfaceRemoved) error {
	name, _, err := r.find(ctx, env, in)
	if err == nil && name != "" {
		err = fmt.Errorf("wireguard: the network %s is still there", name)
	}
	return err
}
