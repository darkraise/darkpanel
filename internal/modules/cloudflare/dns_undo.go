package cloudflare

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/cloudflare/records"
)

// thisDomain stands in an error for the name of a domain of which only the id
// is known.
const thisDomain = "this domain"

// Observe reads the record of an effect by its id, and one whose id is not
// known by what its recovery id says of it. The undo of a deletion made another
// record than the effect names.
func (h recordHandler) Observe(ctx context.Context, env core.Env, e core.Effect) (core.Observation, error) {
	resource, sought := e.Resource, e.Recovery
	if e.UndoTo != nil && e.Kind == core.EffectDelete {
		resource, sought = e.UndoResource, e.InverseRecovery
	}
	a, _, err := h.c.connected(ctx, env.DB, env.Sealer, env.Clock)
	if err != nil {
		return core.Observation{}, err
	}
	none := core.StateDoc{State: json.RawMessage("null")}
	if resource == "" || strings.HasPrefix(resource, recordNoun+"?") {
		zoneID, found, err := a.sought(ctx, sought)
		if err != nil {
			return core.Observation{}, err
		}
		obs := core.Observation{Current: none, Matches: len(found), Exclusive: true}
		if len(found) == 1 {
			obs.Current, obs.Resource = recordDoc(found[0]), recordResource(zoneID, found[0].ID)
			return obs, nil
		}
		for _, r := range found {
			obs.Candidates = append(obs.Candidates, core.Candidate{Resource: recordResource(zoneID, r.ID), State: recordDoc(r)})
		}
		return obs, nil
	}
	zoneID, id, err := recordOf(resource)
	if err != nil {
		return core.Observation{}, err
	}
	obs := core.Observation{Current: none, Resource: resource, Matches: 1, Exclusive: true}
	switch r, err := a.Record(ctx, Zone{ID: zoneID, Name: thisDomain}, id); {
	case recordGone(err):
		if e.Kind == core.EffectModify {
			// What is reconciled counts as made, and the undo of this effect would
			// have no record to write to.
			obs.Allowed = []string{core.ResolutionAccept}
		}
	case err != nil:
		return core.Observation{}, err
	default:
		obs.Current = recordDoc(r)
	}
	return obs, nil
}

// recordOf reads what recordResource wrote.
func recordOf(resource string) (zoneID, id string, err error) {
	rest, ok := strings.CutPrefix(resource, recordNoun)
	zoneID, id, cut := strings.Cut(rest, "/")
	if !ok || !cut || zoneID == "" || id == "" {
		return "", "", fmt.Errorf("cloudflare: %q is no DNS record", resource)
	}
	return zoneID, id, nil
}

// sought finds the records that a recovery id describes, as recoveryID wrote
// it. A name can hold a slash, its zone, kind and tag cannot.
func (a *api) sought(ctx context.Context, id *core.RecoveryID) (zoneID string, found []records.Record, err error) {
	if id == nil {
		return "", nil, fmt.Errorf("cloudflare: the effect does not say how its DNS record is found")
	}
	zoneID, rest, _ := strings.Cut(id.Value, "/")
	kind, rest, _ := strings.Cut(rest, "/")
	end := strings.LastIndexByte(rest, '/')
	if end < 0 {
		return "", nil, fmt.Errorf("cloudflare: %q describes no DNS record", id.Value)
	}
	name, tag := rest[:end], rest[end+1:]
	list, err := a.RecordsNamed(ctx, Zone{ID: zoneID, Name: thisDomain}, name, kind)
	if err != nil {
		return "", nil, err
	}
	return zoneID, slices.DeleteFunc(list, func(r records.Record) bool { return valueTag(r) != tag && !hasMarker(r, tag) }), nil
}

// Inverse takes the change back that a made effect is: it deletes the record,
// writes the old values back, or makes the record again, under a new id. The
// old record is the one Cloudflare answered, with what has no field here.
func (h recordHandler) Inverse(ctx context.Context, env core.Env, e core.Effect) (core.InverseResult, error) {
	leave, err := h.c.gate.enter(ctx, env.Clock)
	if err != nil {
		return core.InverseResult{}, err
	}
	defer leave()
	z, a, c, err := h.reversal(ctx, env, e)
	if err != nil {
		// Nothing was sent that changes anything.
		return core.InverseResult{}, core.Definite(err)
	}
	made, err := write(ctx, env, a, z, c)
	if err != nil || c.Before != nil {
		return core.InverseResult{}, err
	}
	return core.InverseResult{Resource: recordResource(z.ID, made.ID)}, nil
}

// reversal is the change that takes e back, from the records as they were
// answered.
func (h recordHandler) reversal(ctx context.Context, env core.Env, e core.Effect) (Zone, *api, records.Change, error) {
	ctx, cancel := within(ctx, env.Clock, checkTime)
	defer cancel()
	var c records.Change
	zoneID, _, err := recordOf(e.Resource)
	if err != nil {
		return Zone{}, nil, c, err
	}
	if c.Before, err = answered(e.Post); err != nil {
		return Zone{}, nil, c, err
	}
	if c.After, err = answered(&e.Before); err != nil {
		return Zone{}, nil, c, err
	}
	if c.Before == nil && e.Kind != core.EffectDelete {
		// Only the undo of a deletion makes a record.
		return Zone{}, nil, c, errcode.New(errcode.CloudConflict, "the record is gone; nothing is left to undo")
	}
	a, _, err := h.c.connected(ctx, env.DB, env.Sealer, env.Clock)
	if err != nil {
		return Zone{}, nil, c, err
	}
	z, err := a.Zone(ctx, zoneID)
	return z, a, c, err
}

// answered is the record in a state document, nil when there is none.
func answered(doc *core.StateDoc) (*records.Record, error) {
	if doc == nil || len(doc.Version) == 0 {
		return nil, nil
	}
	r, err := records.Parse(doc.Version)
	return &r, err
}
