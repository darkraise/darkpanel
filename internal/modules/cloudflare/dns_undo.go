package cloudflare

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/darkraise/darkpanel/internal/controller/cloud"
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
	resource, id := e.Resource, e.Recovery
	if e.UndoTo != nil && e.Kind == core.EffectDelete {
		resource, id = e.UndoResource, e.InverseRecovery
	}
	a, _, err := h.c.connected(ctx, env.DB, env.Sealer, env.Clock)
	if err != nil {
		return core.Observation{}, err
	}
	var obs core.Observation
	if resource == "" || strings.HasPrefix(resource, recordNoun+"?") {
		obs, err = a.seek(ctx, e, id)
	} else {
		obs, err = a.look(ctx, env.DB.Read(), resource)
	}
	if err != nil {
		return core.Observation{}, err
	}
	left := e.After
	if e.Post != nil {
		left = e.Post
	}
	if is := obs.Current.State; !tunnelSameJSON(is, e.Before.State) && !tunnelSameJSON(is, left.State) {
		// Somebody else changed it. Reconciled, that would count as made by this
		// change, and to take it back would undo their work or put the old record
		// beside theirs.
		obs.Allowed = []string{core.ResolutionAccept}
	}
	return obs, nil
}

// look observes the record that resource names, under the id it has now.
func (a *api) look(ctx context.Context, q queryer, resource string) (core.Observation, error) {
	zoneID, id, err := presentRecord(ctx, q, resource)
	if err != nil {
		return core.Observation{}, err
	}
	obs := core.Observation{Current: core.StateDoc{State: json.RawMessage("null")}, Resource: recordResource(zoneID, id), Matches: 1, Exclusive: true}
	switch r, err := a.Record(ctx, Zone{ID: zoneID, Name: thisDomain}, id); {
	case recordGone(err):
	case err != nil:
		return core.Observation{}, err
	default:
		obs.Current = recordDoc(r)
	}
	return obs, nil
}

// seek observes the record that the creation of e made, or the undo of the
// deletion that e is. id describes it as recoveryID wrote it: a name can hold a
// slash, its zone, kind and tag cannot. A record that is found by its value
// alone can be somebody else's.
func (a *api) seek(ctx context.Context, e core.Effect, id *core.RecoveryID) (core.Observation, error) {
	if id == nil {
		return core.Observation{}, fmt.Errorf("cloudflare: the effect does not say how its DNS record is found")
	}
	zoneID, rest, _ := strings.Cut(id.Value, "/")
	kind, rest, _ := strings.Cut(rest, "/")
	end := strings.LastIndexByte(rest, '/')
	if end < 0 {
		return core.Observation{}, fmt.Errorf("cloudflare: %q describes no DNS record", id.Value)
	}
	name, tag := rest[:end], rest[end+1:]
	found, err := a.RecordsNamed(ctx, Zone{ID: zoneID, Name: thisDomain}, name, kind)
	if err != nil {
		return core.Observation{}, err
	}
	if e.Kind == core.EffectDelete {
		was, err := answered(e.Before)
		if err != nil {
			return core.Observation{}, err
		}
		found = successor(found, *was, tag)
	} else {
		found = slices.DeleteFunc(found, func(r records.Record) bool { return valueTag(r) != tag && !hasMarker(r, tag) })
	}
	obs := core.Observation{Current: core.StateDoc{State: json.RawMessage("null")}, Matches: len(found)}
	if len(found) == 1 {
		r := found[0]
		obs.Current, obs.Resource, obs.Exclusive = recordDoc(r), recordResource(zoneID, r.ID), hasMarker(r, tag)
		return obs, nil
	}
	for _, r := range found {
		obs.Candidates = append(obs.Candidates, core.Candidate{Resource: recordResource(zoneID, r.ID), State: recordDoc(r)})
	}
	return obs, nil
}

// successor picks from list, the records of the same kind on the same name, the
// one that stands in the place of the deleted record was: one just like it, or
// else one that carries its marker or has its value. Cloudflare takes no second
// record with that value.
func successor(list []records.Record, was records.Record, marker string) []records.Record {
	for _, fits := range []func(records.Record) bool{
		was.Same,
		func(r records.Record) bool { return hasMarker(r, marker) },
		func(r records.Record) bool { return valueTag(r) == valueTag(was) },
	} {
		if i := slices.IndexFunc(list, fits); i >= 0 {
			return list[i : i+1]
		}
	}
	return nil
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

// presentRecord is recordOf with the id that the record has now: a deletion
// that was undone brought it back under another one.
func presentRecord(ctx context.Context, q queryer, resource string) (zoneID, id string, err error) {
	for {
		var next string
		err := q.QueryRowContext(ctx, `SELECT undo_resource FROM core_effects WHERE kind = ? AND resource = ? AND undo_resource NOT IN ('', resource)`,
			string(core.EffectDelete), resource).Scan(&next)
		if errors.Is(err, sql.ErrNoRows) {
			return recordOf(resource)
		}
		if err != nil {
			return "", "", fmt.Errorf("cloudflare: find what became of %s: %w", resource, err)
		}
		resource = next
	}
}

// UndoCheck refuses an undo that Inverse would refuse, and one that the token
// may not make, while the change is still as it was. An effect that is not made
// left nothing to undo.
func (h recordHandler) UndoCheck(ctx context.Context, env core.Env, effects []core.Effect) error {
	i := slices.IndexFunc(effects, func(e core.Effect) bool { return e.State == core.EffectMade })
	if i < 0 {
		return nil
	}
	leave, err := h.c.gate.enter(ctx, env.Clock)
	if err != nil {
		return err
	}
	defer leave()
	ctx, cancel := within(ctx, env.Clock, readTime)
	defer cancel()
	r, err := h.reverse(ctx, env, effects[i])
	if err != nil {
		return err
	}
	return r.a.mayChange(ctx, r.d.zone())
}

// mayChange refuses when the token may not change the records of z. Only a
// write shows that, so it deletes a record that cannot exist.
func (a *api) mayChange(ctx context.Context, z Zone) error {
	err := a.DeleteRecord(ctx, z, records.Record{ID: strings.Repeat("0", 32)})
	if cloud.Status(err) != http.StatusForbidden {
		return nil
	}
	return errcode.Wrap(errcode.CloudflareRecordLocked, err, "the stored token may not change records of "+z.Name+
		"; add DNS: Edit to it at Cloudflare, where its value stays the same, or connect a better one")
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
	check, cancel := within(ctx, env.Clock, checkTime)
	r, err := h.reverse(check, env, e)
	cancel()
	if err != nil {
		// Nothing was sent that changes anything.
		return core.InverseResult{}, core.Definite(err)
	}
	made, err := h.write(ctx, env, r.a, r.d.zone(), r.c, e, e.UndoTo.State)
	if err != nil || e.Kind != core.EffectDelete {
		return core.InverseResult{}, err
	}
	return core.InverseResult{Resource: recordResource(r.d.id, made.ID)}, nil
}

// reversal is the change c that takes an effect back, in the domain d as it is
// now.
type reversal struct {
	a *api
	d domain
	c records.Change
}

// reverse finds the reversal of e. It refuses when the record is not what e
// left, when the old one no longer fits, and when it would hit something that
// came after e.
func (h recordHandler) reverse(ctx context.Context, env core.Env, e core.Effect) (reversal, error) {
	zoneID, id, err := presentRecord(ctx, env.DB.Read(), e.Resource)
	if err != nil {
		return reversal{}, err
	}
	a, _, err := h.c.connected(ctx, env.DB, env.Sealer, env.Clock)
	if err != nil {
		return reversal{}, err
	}
	d, err := readDomain(ctx, env, a, zoneID, e.Kind == core.EffectDelete)
	if err != nil {
		return reversal{}, err
	}
	var basis undoBasis
	if err := json.Unmarshal(e.After.Version, &basis); err != nil {
		return reversal{}, fmt.Errorf("cloudflare: read what the undo of %s may hit: %w", e.Resource, err)
	}
	for i, other := range basis.Beside {
		if _, basis.Beside[i], err = presentRecord(ctx, env.DB.Read(), recordResource(zoneID, other)); err != nil {
			return reversal{}, err
		}
	}
	c := records.Change{Undo: true, Beside: basis.Beside}
	if c.After, err = answered(e.Before); err != nil {
		return reversal{}, err
	}
	if e.Kind != core.EffectDelete {
		if c.Before, err = d.leftBy(e, id); err != nil {
			return reversal{}, err
		}
		c.Name = c.Before.Name
		if c.After != nil {
			c.After.ID = id
		}
	}
	return reversal{a, d, c}, d.undoable(c, basis.Hits, e.State == core.EffectUndoing)
}

// leftBy finds the record that e made or changed, which has the id now, and
// refuses when it is no longer what e left.
func (d domain) leftBy(e core.Effect, id string) (*records.Record, error) {
	r, err := d.find(id)
	switch {
	case err != nil && errcode.From(err).Code == errcode.NotFound:
		return nil, errcode.New(errcode.CloudConflict, "the record is gone; nothing is left to undo")
	case err != nil:
		return nil, err
	case !tunnelSameJSON(r.State(), e.Post.State):
		return nil, errcode.New(errcode.CloudConflict, "the record is no longer as this change left it: it was changed again, here or at Cloudflare")
	}
	return &r, nil
}

// undoable checks the undo c. What it hits right after the change, hits, does
// not hold it up; anything else came later, and a person has to decide on it.
// Once the undo has begun, the change locks its names, and their records cannot
// be changed on the DNS page before it ends.
func (d domain) undoable(c records.Change, hits []string, begun bool) error {
	rep, err := records.Examine(d.Zone, c)
	if err != nil {
		if e := errcode.From(err); e.Code == errcode.InvalidInput {
			why := e.Detail
			if begun {
				why += "; settle that at Cloudflare and repair this change, or release it"
			}
			err = errcode.New(errcode.CloudConflict, why)
		}
		return visibleError(err)
	}
	var later []string
	for _, f := range rep.Findings {
		if slices.ContainsFunc(f.Keys, func(key string) bool { return !slices.Contains(hits, key) }) {
			later = append(later, f.Message)
		}
	}
	if len(later) == 0 {
		return nil
	}
	button := "Edit"
	switch {
	case c.Before == nil:
		button = "Add record"
	case c.After == nil:
		button = "Delete"
	}
	way := "use " + button + " on the DNS page, where this can be overridden"
	if c.After != nil && formOf(c.After.Type) == nil {
		way = "add the record at Cloudflare, since the DNS page has no form for " + c.After.Type + " records"
	}
	if begun {
		way = "take back what changed and repair this change, or release it and " + way
	}
	return errcode.New(errcode.CloudConflict, visible(fmt.Sprintf("%s has changed since: %s; %s",
		d.Name, strings.TrimSuffix(strings.Join(later, " "), "."), way)))
}

// answered is the record in a state document, nil when there is none.
func answered(doc core.StateDoc) (*records.Record, error) {
	if len(doc.Version) == 0 {
		return nil, nil
	}
	r, err := records.Parse(doc.Version)
	return &r, err
}
