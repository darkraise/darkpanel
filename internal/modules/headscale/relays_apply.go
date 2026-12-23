package headscale

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

const (
	relaysTime     = 3 * time.Minute
	relaysResource = ID + ".relays:"
)

func (m module) relaysApply() core.ActionDef {
	return core.DefineMutating[wire.RelaysInput, wire.Relays](changing("relays.apply",
		"Set which relays the devices of this host's Headscale server may use, and restart the server.", core.ClassCompensable,
		core.ActionSpec{LockKeys: []string{lockKey}, ApplyTimeout: relaysTime, LongRunning: true}), relaysHandler{m: m})
}

// relaysHandler gives the server another list of relays. The record of the server has the present one until the server
// has answered with the new one.
type relaysHandler struct{ m module }

func relaysState(tailscale bool, relays []wire.Relay) core.StateDoc {
	return doc(map[string]any{"tailscale": tailscale, "relays": append([]wire.Relay{}, relays...)})
}

func (r *row) relaysState() core.StateDoc { return relaysState(!r.RelaysFrom.IsZero(), r.Relays) }

func relaysOf(r *row) wire.Relays {
	out := wire.Relays{Relays: append([]wire.Relay{}, r.Relays...)}
	if !r.RelaysFrom.IsZero() {
		out.RelaysFrom = &r.RelaysFrom
	}
	return out
}

// checkRelays refuses what the server could not read, or a device not tell apart.
func checkRelays(in wire.RelaysInput) error {
	if !in.Tailscale && len(in.Relays) == 0 {
		return invalid("/relays", "a network needs a relay: choose at least one, or allow Tailscale's")
	}
	seen := map[string]bool{}
	again := func(kind, value string) bool {
		was := seen[kind+value]
		seen[kind+value] = true
		return was
	}
	for i, r := range in.Relays {
		field, message := "", ""
		switch {
		case r.RegionID < ownRegions || r.RegionID > lastRegion:
			field, message = "regionId", fmt.Sprintf("the region of a relay of your own has an id from %d to %d", ownRegions, lastRegion)
		case again("id ", strconv.Itoa(r.RegionID)):
			field, message = "regionId", fmt.Sprintf("two relays have the region id %d", r.RegionID)
		case !relayCode.MatchString(r.Code):
			field, message = "code", "a region's code has letters, digits and hyphens, at most 32"
		case again("code ", r.Code):
			field, message = "code", "two relays have the region code "+r.Code
		case !relayTitle(r.Name):
			field, message = "name", "a region's name has 1 to 64 characters in one line"
		case again("host ", r.HostID):
			field, message = "hostId", "this relay is in the list twice"
		case !ownRegion(r).Nodes[0].good(r.RegionID):
			field, message = "hostId", "the name, an address or the certificate of this relay does not have the form it must have"
		}
		if field != "" {
			return invalid(fmt.Sprintf("/relays/%d/%s", i, field), message)
		}
	}
	return nil
}

// relaysChange is another list for the server of r.
type relaysChange struct {
	r             *row
	volume        *dockerapi.Volume
	relays        []wire.Relay // by region
	before, after core.StateDoc
}

func (h relaysHandler) prepare(ctx context.Context, env core.Env, in wire.RelaysInput) (relaysChange, error) {
	if err := checkRelays(in); err != nil {
		return relaysChange{}, err
	}
	r, api, err := h.m.open(ctx, env)
	if err != nil {
		return relaysChange{}, err
	}
	// One that does not answer now would be taken for one that the new relays keep from starting.
	if err := healthy(ctx, api); err != nil {
		return relaysChange{}, h.m.answer(ctx, env, r, err)
	}
	c := relaysChange{r: r, relays: slices.SortedFunc(slices.Values(in.Relays), func(a, b wire.Relay) int { return cmp.Compare(a.RegionID, b.RegionID) })}
	c.before, c.after = r.relaysState(), relaysState(in.Tailscale, c.relays)
	c.volume, err = h.m.volume(ctx)
	return c, err
}

func relayLine(op string, r wire.Relay) core.DiffLine {
	text := fmt.Sprintf("relay %s, region %d (%s), at %s", r.Name, r.RegionID, r.Code, r.HostName)
	if pin, ok := strings.CutPrefix(r.CertName, "sha256-raw:"); ok {
		text += ", certificate " + pin[:min(len(pin), 12)]
	}
	return core.DiffLine{Op: op, Text: text}
}

func (h relaysHandler) Plan(ctx context.Context, env core.Env, in wire.RelaysInput) (core.PlanOutcome, error) {
	c, err := h.prepare(ctx, env, in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	out := core.PlanOutcome{StateHash: stateHash(c.r.ChangeID, string(c.before.State))}
	if same(c.before, c.after) {
		return out, nil
	}
	for _, r := range c.r.Relays {
		if !slices.Contains(c.relays, r) {
			out.Diff = append(out.Diff, relayLine("-", r))
		}
	}
	for _, r := range c.relays {
		if !slices.Contains(c.r.Relays, r) {
			out.Diff = append(out.Diff, relayLine("+", r))
		}
	}
	switch had := !c.r.RelaysFrom.IsZero(); {
	case had && !in.Tailscale:
		out.Diff = append(out.Diff, line("-", "Tailscale's public relays"))
	case !had && in.Tailscale:
		if _, _, err := h.m.relays(ctx, env, c.volume); err != nil {
			return core.PlanOutcome{}, err
		}
		out.Diff = append(out.Diff, line("+", "Tailscale's public relays, which see addresses and amounts of traffic, never contents"))
	}
	out.Diff = append(out.Diff, line(" ", "the server restarts, which takes about two seconds; devices that are connected keep their connections"))
	return out, nil
}

func (h relaysHandler) Apply(ctx context.Context, env core.Env, in wire.RelaysInput) (wire.Relays, error) {
	out, err := h.apply(ctx, env, in)
	if err != nil {
		h.m.explain(ctx, env, err, "the server was not ready within 3 minutes")
	}
	return out, err
}

func (h relaysHandler) apply(ctx context.Context, env core.Env, in wire.RelaysInput) (wire.Relays, error) {
	c, err := h.prepare(ctx, env, in)
	if err != nil {
		return wire.Relays{}, err
	}
	if same(c.before, c.after) {
		return relaysOf(c.r), lifecycle.KeepUndoWindow(ctx, env.DB, env.ChangeID)
	}
	present, err := h.present(c.volume, c.r)
	if err != nil {
		return wire.Relays{}, err
	}
	next := publicRelays{Text: noRelays}
	if in.Tailscale {
		if next.Text, next.From, err = h.m.relays(ctx, env, c.volume); err != nil {
			return wire.Relays{}, err
		}
	}
	if err := keepRelays(ctx, env.DB, env.ChangeID, present); err != nil {
		return wire.Relays{}, err
	}
	resource := relaysResource + c.r.Domain
	seq, err := env.Effects.Intend(ctx, core.Effect{Kind: core.EffectModify, Resource: resource, Local: true, InverseLocal: true, Before: c.before, After: &c.after}, nil)
	if err != nil {
		return wire.Relays{}, err
	}
	r, err := h.use(ctx, env, *c.r, c.relays, next)
	if err != nil {
		return wire.Relays{}, err
	}
	return relaysOf(r), env.Effects.Made(ctx, seq, resource, c.after)
}

// present is the file with Tailscale's relays that the server of r goes by.
func (h relaysHandler) present(v *dockerapi.Volume, r *row) (publicRelays, error) {
	text, err := kept(v, relaysFile, maxRelayFile)
	if err != nil {
		return publicRelays{}, errcode.Wrap(errcode.Unavailable, err, "the server's present relay list cannot be read")
	}
	return publicRelays{Text: string(text), From: r.RelaysFrom}, nil
}

// use has the server of r go by these relays, and records them once it answers. Without a text the file with Tailscale's
// stays as it is.
func (h relaysHandler) use(ctx context.Context, env core.Env, r row, relays []wire.Relay, tailscale publicRelays) (*row, error) {
	r.Relays, r.RelaysFrom, r.Failure = relays, tailscale.From, ""
	files, err := configFiles(&r, tailscale.Text)
	if err != nil {
		return nil, err
	}
	if err := h.m.put(ctx, env, files); err != nil {
		return nil, err
	}
	if err := h.m.begin(ctx, &r); err != nil {
		return nil, err
	}
	return &r, saveServer(ctx, env.DB, env.Clock.Now(), &r)
}

func (h relaysHandler) Verify(ctx context.Context, env core.Env, _ wire.RelaysInput, _ wire.Relays) error {
	return h.m.verify(ctx, env, h)
}

// Observe goes by the record, which has the new relays only once the server has answered with them.
func (h relaysHandler) Observe(ctx context.Context, env core.Env, _ core.Effect) (core.Observation, error) {
	r, err := loadRow(ctx, env.DB)
	if err != nil {
		return core.Observation{}, err
	}
	obs := core.Observation{Current: absent(), Matches: 1, Exclusive: true}
	if r != nil {
		obs.Current = r.relaysState()
	}
	return obs, nil
}

// Recover ends a change that failed or was cut off. The server goes by the relays of its record again, unless the new ones
// are on it already.
func (h relaysHandler) Recover(ctx context.Context, env core.Env) (core.RecoveryOutcome, error) {
	effects, err := env.Effects.List(ctx)
	if err != nil {
		return core.RecoveryOutcome{}, err
	}
	r, err := h.m.deployed(ctx, env)
	if err != nil {
		return core.RecoveryOutcome{}, err
	}
	if len(effects) == 0 {
		why, err := h.m.told(ctx, env, nothingDone)
		return core.RecoveryOutcome{State: core.RecoveryFailed, Reason: why}, err
	}
	if effects[0].State == core.EffectMade {
		out, err := json.Marshal(relaysOf(r))
		return core.RecoveryOutcome{State: core.RecoveryCompleted, Output: out}, err
	}
	public, err := relaysBefore(ctx, env.DB, env.ChangeID)
	if err != nil {
		return core.RecoveryOutcome{}, err
	}
	if _, err := h.use(ctx, env, *r, r.Relays, public); err != nil {
		return core.RecoveryOutcome{}, err
	}
	return core.RecoveryOutcome{State: core.RecoveryFailed,
		Reason: cmp.Or(r.Failure, "the agent stopped while the relays were being changed") + "; the server goes by the relays from before again"}, nil
}

func (h relaysHandler) UndoCheck(ctx context.Context, env core.Env, effects []core.Effect) error {
	return h.m.undoable(ctx, env, h, effects, "the server is gone", "somebody changed the relays since")
}

func (h relaysHandler) Inverse(ctx context.Context, env core.Env, e core.Effect) (core.InverseResult, error) {
	var before struct {
		Tailscale bool
		Relays    []wire.Relay
	}
	if err := json.Unmarshal(e.Before.State, &before); err != nil {
		return core.InverseResult{}, core.Definite(fmt.Errorf("headscale: read the relays from before the change: %w", err))
	}
	to, err := relaysBefore(ctx, env.DB, env.ChangeID)
	if err != nil {
		return core.InverseResult{}, core.Definite(err)
	}
	r, err := h.m.deployed(ctx, env)
	if err != nil {
		return core.InverseResult{}, core.Definite(err)
	}
	v, err := h.m.volume(ctx)
	if err != nil {
		return core.InverseResult{}, core.Definite(err)
	}
	present, err := h.present(v, r)
	if err != nil {
		return core.InverseResult{}, core.Definite(err)
	}
	if before.Tailscale && !r.RelaysFrom.IsZero() {
		to = present // which may be newer
	}
	if _, err := h.use(ctx, env, *r, before.Relays, to); err != nil {
		back, cancel := context.WithTimeout(context.WithoutCancel(ctx), backTime)
		defer cancel()
		_, berr := h.use(back, env, *r, r.Relays, present)
		return core.InverseResult{}, errors.Join(err, berr)
	}
	return core.InverseResult{}, nil
}
