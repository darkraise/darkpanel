package controller

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/monitors/check"
	"github.com/darkraise/darkpanel/internal/modules/notify"
)

const (
	maxPaused  = 200   // monitors of one pause or resume
	minPause   = 5     // minutes
	maxPause   = 10080 // minutes, 7 days
	maxAdded   = 100   // monitors of one suggestion.add
	maxNamed   = 5     // monitors, or channels, that one line names
	undoWindow = 24 * time.Hour

	sessionTimeout = 5 * time.Second
)

const (
	keyPrefix  = moduleID + ":"
	nameKey    = keyPrefix + "name:"
	idKey      = keyPrefix + "id:"
	pauseName  = moduleID + ".monitor.pause"
	resumeName = moduleID + ".monitor.resume"
)

// Actions are the module's controller-side actions and reads.
func Actions() []core.ActionDef {
	return append([]core.ActionDef{
		core.DefineMutating[Definition, Named](core.ActionSpec{
			Name: moduleID + ".monitor.create", Version: 1, Class: core.ClassCompensable, Side: core.SideController,
			MinScope: core.ScopeAdmin, AdminRecord: true, LockKeysFor: keysOf(func(in Definition) []string { return []string{lockName(in.Name)} }),
			LockKeyPrefixes: []string{keyPrefix},
			Summary:         "Add a monitor: a website, a port, a certificate or a machine that one host of the fleet checks.",
		}, monitorCreate{}),
		core.DefineMutating[UpdateInput, Named](core.ActionSpec{
			Name: moduleID + ".monitor.update", Version: 1, Class: core.ClassCompensable, Side: core.SideController,
			MinScope: core.ScopeAdmin, AdminRecord: true, LockKeysFor: keysOf(func(in UpdateInput) []string { return []string{idKey + in.ID} }),
			LockKeyPrefixes: []string{keyPrefix},
			Summary:         "Give a monitor a new definition; a setting that is left out goes back to its default.",
		}, monitorUpdate{}),
		core.DefineMutating[PauseInput, NamedList](core.ActionSpec{
			Name: pauseName, Version: 1, Class: core.ClassCompensable, Side: core.SideController,
			MinScope: core.ScopeAdmin, AdminRecord: true, CompensatedBy: resumeName,
			Summary: "Pause monitors: no checks and no alerts until they are resumed or the pause ends by itself.",
		}, monitorPause{}),
		core.DefineMutating[ResumeInput, NamedList](core.ActionSpec{
			Name: resumeName, Version: 1, Class: core.ClassCompensable, Side: core.SideController,
			MinScope: core.ScopeAdmin, AdminRecord: true, CompensatedBy: pauseName,
			Summary: "Check paused monitors again.",
		}, monitorResume{}),
		core.DefineMutating[IDInput, Named](core.ActionSpec{
			Name: moduleID + ".monitor.delete", Version: 1, Class: core.ClassIrreversible, Side: core.SideController,
			MinScope: core.ScopeAdmin, AdminRecord: true, LockKeysFor: keysOf(func(in IDInput) []string { return []string{idKey + in.ID} }),
			LockKeyPrefixes: []string{keyPrefix},
			Summary:         "Delete a monitor with its history; the confirmation phrase is its name.",
		}, monitorDelete{}),
		core.DefineMutating[AddInput, NamedList](core.ActionSpec{
			Name: moduleID + ".suggestion.add", Version: 1, Class: core.ClassCompensable, Side: core.SideController,
			MinScope: core.ScopeAdmin, AdminRecord: true, LockKeysFor: keysOf(func(in AddInput) (keys []string) {
				for _, m := range in.Monitors {
					keys = append(keys, lockName(m.Name))
				}
				return keys
			}), LockKeyPrefixes: []string{keyPrefix},
			Summary: "Add several websites as monitors at once, such as the names monitors.suggestion.list offers.",
		}, suggestionAdd{}),
	}, reads()...)
}

// UpdateInput is the input of monitors.monitor.update/v1.
type UpdateInput struct {
	ID string `json:"id" jsonschema:"minLength=1" jsonschema_description:"The monitor's id."`
	Definition
}

// PauseInput is the input of monitors.monitor.pause/v1.
type PauseInput struct {
	IDs     []string `json:"ids" jsonschema_description:"The ids of 1 to 200 monitors."`
	Minutes int      `json:"minutes,omitempty" jsonschema_description:"After how many minutes the pause ends by itself: 5 to 10080; never when left out."`
}

// ResumeInput is the input of monitors.monitor.resume/v1.
type ResumeInput struct {
	IDs []string `json:"ids" jsonschema_description:"The ids of 1 to 200 monitors; one that is not paused stays as it is."`
}

// IDInput names one monitor.
type IDInput struct {
	ID string `json:"id" jsonschema:"minLength=1" jsonschema_description:"The monitor's id."`
}

// AddInput is the input of monitors.suggestion.add/v1.
type AddInput struct {
	PlaceID  string  `json:"placeId,omitempty" jsonschema_description:"The host that checks them, as monitors.monitor.create takes it."`
	Monitors []Added `json:"monitors" jsonschema_description:"1 to 100 websites. Settings not named here have their defaults."`
}

// Added is one website that monitors.suggestion.add adds.
type Added struct {
	Name            string `json:"name" jsonschema_description:"As monitors.monitor.create takes it."`
	Target          string `json:"target" jsonschema_description:"An http or https URL, as monitors.monitor.create takes it."`
	HostID          string `json:"hostId,omitempty" jsonschema_description:"The host it belongs to; none when left out."`
	ExpectStatus    string `json:"expectStatus,omitempty" jsonschema_description:"The accepted codes and ranges, such as 200-299,401; 200-299 when left out."`
	AcceptUntrusted bool   `json:"acceptUntrusted,omitempty" jsonschema_description:"Accept a certificate that is not valid."`
}

// Named names a monitor that a change was about.
type Named struct {
	ID   string `json:"id" jsonschema_description:"The monitor's id."`
	Name string `json:"name" jsonschema_description:"The monitor's name."`
}

// NamedList is the output of a change of several monitors.
type NamedList struct {
	Monitors []Named `json:"monitors" jsonschema_description:"The monitors the change was about."`
}

func keysOf[In any](keys func(In) []string) func(json.RawMessage) ([]string, error) {
	return func(raw json.RawMessage) ([]string, error) {
		var in In
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, fmt.Errorf("monitors: read the input for its locks: %w", err)
		}
		return keys(in), nil
	}
}

// lockName is the key of a monitor's name. A creation takes it, and so do an edit, with the former name too, and a
// deletion: none of them can then come between the check of an undo and what that undo writes. The state hash of their
// plans covers the former name, so it is still the right one when they are applied.
func lockName(name string) string { return nameKey + strings.ToLower(name) }

func line(op, format string, args ...any) core.DiffLine {
	return core.DiffLine{Op: op, Text: fmt.Sprintf(format, args...)}
}

// firstRun says when the first checks of n monitors run that nothing about their host holds up.
func firstRun(n int) core.DiffLine {
	checks, when := "its first check runs", "at once"
	if n > 1 {
		checks = "their first checks run"
	}
	if !running.Load() {
		when = "when the controller checks again"
	}
	return line(" ", "%s %s", checks, when)
}

// outlook says when monitors that the same host checks are checked first, when that is asked for, and which channels
// their alerts go to. It names the warnings of a critical monitor apart when fewer channels take them.
func outlook(ctx context.Context, env core.Env, list []terms, first bool) ([]core.DiffLine, error) {
	var out []core.DiffLine
	switch {
	case !first:
	case offline(ctx, env, list[0].PlaceID):
		out = append(out, line(" ", "%s is offline: nothing is measured until it is back", list[0].place))
	default:
		out = append(out, firstRun(len(list)))
	}
	type route struct{ what, to string } // to are channels in words, "" for none
	var routes []route                   // as they come up
	names := map[route][]string{}        // of the monitors with these alerts
	add := func(t terms, what string, channels []string) {
		r := route{what, enumerate(channels, maxNamed)}
		if names[r] == nil {
			routes = append(routes, r)
		}
		names[r] = append(names[r], t.Name)
	}
	for _, t := range list {
		all, err := notify.Receivers(ctx, env.DB.Read(), core.NotifyAlertFiring, t.Severity, t.HostID)
		if err != nil {
			return nil, err
		}
		warned, err := notify.Receivers(ctx, env.DB.Read(), core.NotifyAlertFiring, t.leastSeverity(), t.HostID)
		if err != nil {
			return nil, err
		}
		add(t, "alerts", all)
		if len(warned) < len(all) {
			add(t, "certificate warnings", warned)
		}
	}
	for _, r := range routes {
		alerts := "its " + r.what
		switch {
		case len(names[r]) < len(list):
			alerts = "the " + r.what + " of " + enumerate(names[r], maxNamed)
		case len(list) > 1:
			alerts = "their " + r.what
		}
		if r.to == "" {
			out = append(out, line(" ", "no notification channel takes %s", alerts))
		} else {
			out = append(out, line(" ", "%s go to %s", alerts, r.to))
		}
	}
	return out, nil
}

// enumerate joins names as a sentence does, "a, b and c", and only counts those that are more than most.
func enumerate(names []string, most int) string {
	last := len(names) - 1
	switch {
	case len(names) < 2:
		return strings.Join(names, "")
	case len(names) > most:
		return fmt.Sprintf("%s and %d more", strings.Join(names[:most], ", "), len(names)-most)
	}
	return strings.Join(names[:last], ", ") + " and " + names[last]
}

func offline(ctx context.Context, env core.Env, hostID string) bool {
	ctx, cancel := context.WithTimeout(ctx, sessionTimeout)
	defer cancel()
	_, err := env.Agents.Agent(ctx, hostID)
	return err != nil
}

// stateHash covers the stored monitors that a change is about.
func stateHash(list ...monitor) string {
	h := sha256.New()
	for _, m := range list {
		d, _ := json.Marshal(m.Definition) // a definition always marshals
		_, _ = fmt.Fprintf(h, "%s %d %d %d %s\n", m.id, m.rev, m.pausedAt, m.pausedUntil, d)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// doc is the state of the monitors with these definitions, by id, as an effect keeps it: null when there are none. It
// leaves out the pause, which a change of a definition neither sets nor takes back.
func doc(definitions map[string]Definition) core.StateDoc {
	if len(definitions) == 0 {
		return core.StateDoc{State: json.RawMessage("null")}
	}
	b, _ := json.Marshal(definitions) // definitions always marshal
	return core.StateDoc{State: b}
}

// record journals that a change turns the definitions before into after, writes it with do in one transaction, and
// notes that it is made. An error of do that is Definite says that nothing was written. The checks this makes due begin
// at once.
func record(ctx context.Context, env core.Env, resource string, before, after map[string]Definition, do func(tx *sql.Tx) error) error {
	post := doc(after)
	seq, err := env.Effects.Intend(ctx, core.Effect{Kind: core.EffectModify, Resource: resource, Local: true, InverseLocal: true,
		Before: doc(before), After: &post}, nil)
	if err != nil {
		return err
	}
	if err := env.DB.Write(ctx, do); err != nil {
		if core.IsDefinite(err) {
			err = errors.Join(err, env.Effects.Skipped(ctx, seq))
		}
		return err
	}
	wake()
	return env.Effects.Made(ctx, seq, resource, post)
}

// undo takes back a change of definitions: the monitors it made go, the one it edited gets its former definition.
type undo struct{}

var (
	_ core.Undoer      = undo{}
	_ core.UndoChecker = undo{}
)

func (undo) Observe(ctx context.Context, env core.Env, e core.Effect) (core.Observation, error) {
	var made map[string]Definition
	if err := json.Unmarshal(e.After.State, &made); err != nil {
		return core.Observation{}, fmt.Errorf("monitors: read an effect: %w", err)
	}
	found := map[string]Definition{}
	for id := range made {
		m, err := load(ctx, env.DB.Read(), id)
		switch {
		case err == nil:
			found[id] = m.Definition
		case errcode.From(err).Code != errcode.NotFound:
			return core.Observation{}, err
		}
	}
	return core.Observation{Current: doc(found), Resource: e.Resource, Matches: 1, Exclusive: true}, nil
}

func (undo) UndoCheck(ctx context.Context, env core.Env, effects []core.Effect) error {
	for _, e := range effects {
		if e.State != core.EffectMade {
			continue
		}
		list, former, err := reversal(ctx, env.DB.Read(), e)
		if err != nil {
			return err
		}
		// Only here: an undo that began in time goes on after a restart, however long that took.
		for _, m := range list {
			if former == nil && env.Clock.Now().Sub(time.Unix(m.createdAt, 0)) > undoWindow {
				return undoRefused("%s is older than a day and has a history; delete it instead", m.Name)
			}
		}
	}
	return nil
}

func (undo) Inverse(ctx context.Context, env core.Env, e core.Effect) (core.InverseResult, error) {
	defer wake()
	now := env.Clock.Now().Unix()
	return core.InverseResult{}, env.DB.Write(ctx, func(tx *sql.Tx) error {
		list, former, err := reversal(ctx, tx, e)
		if err != nil {
			return core.Definite(err)
		}
		if former == nil {
			return remove(ctx, tx, list...)
		}
		for _, m := range list {
			if err := rewrite(ctx, tx, m, former[m.id], now); err != nil {
				return err
			}
		}
		return nil
	})
}

// reversal answers the monitors that the undo of e touches and the definitions they had before, nil for monitors that
// e created. It refuses what would undo more than the change did, or could not bring back what was.
func reversal(ctx context.Context, q querier, e core.Effect) (list []monitor, former map[string]Definition, err error) {
	var made map[string]Definition
	if err := errors.Join(json.Unmarshal(e.Before.State, &former), json.Unmarshal(e.After.State, &made)); err != nil {
		return nil, nil, fmt.Errorf("monitors: read an effect: %w", err)
	}
	for _, id := range slices.Sorted(maps.Keys(made)) {
		m, err := load(ctx, q, id)
		switch {
		case errcode.From(err).Code == errcode.NotFound:
			err = undoRefused("%s was deleted since", made[id].Name)
		case err != nil:
		case m.Definition != made[id]:
			err = undoRefused("%s was changed since; edit or delete it instead", m.Name)
		case former != nil:
			err = restorable(ctx, q, m, former[id])
		}
		if err != nil {
			return nil, nil, err
		}
		list = append(list, m)
	}
	return list, former, nil
}

func undoRefused(format string, args ...any) error {
	return errcode.New(errcode.MonitorsUndoRefused, fmt.Sprintf(format, args...))
}

// restorable refuses to give m the definition d back when another monitor took its name, or when a host it names is
// gone or full.
func restorable(ctx context.Context, q querier, m monitor, d Definition) error {
	taken, err := nameTaken(ctx, q, m.id, d.Name)
	if err != nil {
		return err
	}
	if taken {
		return undoRefused("another monitor is named %s now; edit %s instead", d.Name, m.Name)
	}
	place, err := hostName(ctx, q, d.PlaceID)
	if err != nil {
		return err
	}
	host := "none"
	if d.HostID != "" {
		if host, err = hostName(ctx, q, d.HostID); err != nil {
			return err
		}
	}
	if place == "" || host == "" {
		return undoRefused("a host of the former settings was deleted; edit %s instead", m.Name)
	}
	return room(ctx, q, m.id, d.PlaceID, place, 1)
}

// remove deletes the monitors with their results. These are in no index by monitor, so one pass over them has to do for
// all.
func remove(ctx context.Context, tx *sql.Tx, list ...monitor) error {
	keys := make([]int64, len(list))
	for i, m := range list {
		keys[i] = m.n
	}
	all, _ := json.Marshal(keys) // numbers always marshal
	for _, q := range []string{
		`DELETE FROM monitors_results WHERE monitor IN (SELECT value FROM json_each(?))`,
		`DELETE FROM monitors_monitors WHERE n IN (SELECT value FROM json_each(?))`,
	} {
		if _, err := tx.ExecContext(ctx, q, string(all)); err != nil {
			return fmt.Errorf("monitors: delete monitors: %w", err)
		}
	}
	return nil
}

// create stores the monitors that admit answers, in a change whose undo deletes them again.
func create(ctx context.Context, env core.Env, admit func(q querier) ([]terms, error)) ([]Named, error) {
	list, err := admit(env.DB.Read())
	if err != nil {
		return nil, core.Definite(err)
	}
	now := env.Clock.Now()
	named, made := make([]Named, len(list)), make(map[string]Definition, len(list))
	for i, t := range list {
		id, err := ulid.New(ulid.Timestamp(now), rand.Reader)
		if err != nil {
			return nil, core.Definite(fmt.Errorf("monitors: make an id: %w", err))
		}
		named[i] = Named{ID: id.String(), Name: t.Name}
		made[named[i].ID] = t.Definition
	}
	resource := moduleID + ".monitor:" + named[0].ID
	if len(named) > 1 {
		resource = moduleID + ".suggestion:" + env.ChangeID
	}
	return named, record(ctx, env, resource, nil, made, func(tx *sql.Tx) error {
		if _, err := admit(tx); err != nil {
			return core.Definite(err)
		}
		for _, m := range named {
			if err := insert(ctx, tx, m.ID, made[m.ID], now.Unix()); err != nil {
				return err
			}
		}
		return nil
	})
}

type monitorCreate struct{ undo }

func (monitorCreate) Plan(ctx context.Context, env core.Env, in Definition) (core.PlanOutcome, error) {
	t, err := admit(ctx, env.DB.Read(), monitor{}, in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	more, err := outlook(ctx, env, []terms{t}, true)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	diff := append([]core.DiffLine{line("+", "%s", t.describe())}, more...)
	return core.PlanOutcome{Diff: append(diff, line(" ", "undone by deleting it, unless it is older than a day or was changed")),
		Guards: []core.Guard{}, StateHash: "free: " + lockName(t.Name)}, nil
}

func (monitorCreate) Apply(ctx context.Context, env core.Env, in Definition) (Named, error) {
	out, err := create(ctx, env, func(q querier) ([]terms, error) {
		t, err := admit(ctx, q, monitor{}, in)
		return []terms{t}, err
	})
	if err != nil {
		return Named{}, err
	}
	return out[0], nil
}

// Verify finds the monitor by its name: after a restart that cut the apply off its id is not known.
func (monitorCreate) Verify(ctx context.Context, env core.Env, in Definition, _ Named) error {
	return verify(ctx, env.DB.Read(), "", in)
}

// verify reports an error unless the monitor with this id, or for "" the one with the name in d, has the definition d.
func verify(ctx context.Context, q querier, id string, d Definition) error {
	if id == "" {
		err := q.QueryRowContext(ctx, `SELECT id FROM monitors_monitors WHERE name = ?`, d.Name).Scan(&id)
		if err != nil {
			return fmt.Errorf("monitors: find the monitor %s: %w", d.Name, err)
		}
	}
	m, err := load(ctx, q, id)
	if err != nil {
		return err
	}
	want, _, err := resolve(ctx, q, m, d)
	if err != nil {
		return err
	}
	if m.Definition != want.Definition {
		return fmt.Errorf("monitors: monitor %s does not have the settings of the change", id)
	}
	return nil
}

type monitorUpdate struct{ undo }

// edit is what in does: the monitor as it is and the terms it gets.
func (in UpdateInput) edit(ctx context.Context, q querier) (monitor, terms, error) {
	m, err := load(ctx, q, in.ID)
	if err != nil {
		return m, terms{}, err
	}
	t, err := admit(ctx, q, m, in.Definition)
	return m, t, err
}

func (monitorUpdate) Plan(ctx context.Context, env core.Env, in UpdateInput) (core.PlanOutcome, error) {
	q := env.DB.Read()
	m, t, err := in.edit(ctx, q)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	out := core.PlanOutcome{Guards: []core.Guard{}, StateHash: stateHash(m), LockKeys: []string{lockName(m.Name), lockName(t.Name)}}
	was, err := m.terms(ctx, q)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	if m.Definition == t.Definition {
		out.Diff = []core.DiffLine{line(" ", "%s", was.describe()), line(" ", "nothing changes")}
		return out, nil
	}
	out.Diff = []core.DiffLine{line("-", "%s", was.describe()), line("+", "%s", t.describe())}
	over := m.startsOver(t.Definition)
	if over {
		text := "it starts over"
		if m.pausedAt != 0 {
			text += " once it is resumed"
		}
		alerts, err := firing(ctx, q, m)
		if err != nil {
			return core.PlanOutcome{}, err
		}
		if alerts > 0 {
			text += ", and " + silenced(alerts)
		}
		out.Diff = append(out.Diff, line(" ", "%s", text))
	}
	more, err := outlook(ctx, env, []terms{t}, over && m.pausedAt == 0)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	out.Diff = append(append(out.Diff, more...), line(" ", "undone by giving it the former settings back, unless it was changed again"))
	return out, nil
}

func (monitorUpdate) Apply(ctx context.Context, env core.Env, in UpdateInput) (Named, error) {
	m, t, err := in.edit(ctx, env.DB.Read())
	if err != nil {
		return Named{}, core.Definite(err)
	}
	now := env.Clock.Now().Unix()
	return Named{ID: m.id, Name: t.Name}, record(ctx, env, moduleID+".monitor:"+m.id,
		map[string]Definition{m.id: m.Definition}, map[string]Definition{m.id: t.Definition}, func(tx *sql.Tx) error {
			cur, _, err := in.edit(ctx, tx)
			if err == nil && cur.Definition != m.Definition {
				err = errcode.New(errcode.PlanStateChanged, m.Name+" changed since it was read")
			}
			if err != nil {
				return core.Definite(err)
			}
			return rewrite(ctx, tx, cur, t.Definition, now)
		})
}

func (monitorUpdate) Verify(ctx context.Context, env core.Env, in UpdateInput, _ Named) error {
	return verify(ctx, env.DB.Read(), in.ID, in.Definition)
}

// several reads the monitors with these ids, each once.
func several(ctx context.Context, q querier, ids []string) ([]monitor, error) {
	if len(ids) == 0 || len(ids) > maxPaused {
		return nil, refusal([]errcode.FieldError{{Path: "/ids", Message: fmt.Sprintf("1 to %d monitors", maxPaused)}})
	}
	list := make([]monitor, 0, len(ids))
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		m, err := load(ctx, q, id)
		if err != nil {
			return nil, err
		}
		list = append(list, m)
	}
	return list, nil
}

func namesOf(list []monitor) NamedList {
	out := NamedList{Monitors: make([]Named, len(list))}
	for i, m := range list {
		out.Monitors[i] = Named{ID: m.id, Name: m.Name}
	}
	return out
}

// firing counts the firing alerts of the monitors.
func firing(ctx context.Context, q querier, list ...monitor) (int, error) {
	total := 0
	for _, m := range list {
		var n int
		if err := q.QueryRowContext(ctx, `SELECT count(*) FROM monitors_alerts WHERE monitor = ? AND state = ?`, m.n, alertFiring).Scan(&n); err != nil {
			return 0, fmt.Errorf("monitors: count the alerts: %w", err)
		}
		total += n
	}
	return total, nil
}

// silenced says what becomes of n firing alerts of a monitor that starts over or goes.
func silenced(n int) string {
	if n == 1 {
		return "its alert ends without a message"
	}
	return fmt.Sprintf("its %d alerts end without a message", n)
}

type monitorPause struct{}

func (in PauseInput) monitors(ctx context.Context, q querier) ([]monitor, error) {
	if in.Minutes != 0 && (in.Minutes < minPause || in.Minutes > maxPause) {
		return nil, refusal([]errcode.FieldError{{Path: "/minutes", Message: fmt.Sprintf("%d to %d", minPause, maxPause)}})
	}
	return several(ctx, q, in.IDs)
}

// length is how long the pause lasts, in words.
func (in PauseInput) length() string {
	switch {
	case in.Minutes == 0:
		return "until somebody resumes it"
	case in.Minutes%(24*60) == 0:
		return "for " + count(in.Minutes/(24*60), "day")
	case in.Minutes%60 == 0:
		return "for " + count(in.Minutes/60, "hour")
	}
	return "for " + count(in.Minutes, "minute")
}

func (monitorPause) Plan(ctx context.Context, env core.Env, in PauseInput) (core.PlanOutcome, error) {
	q := env.DB.Read()
	list, err := in.monitors(ctx, q)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	out := core.PlanOutcome{Guards: []core.Guard{}, StateHash: stateHash(list...)}
	for _, m := range list {
		if m.pausedAt != 0 {
			out.Diff = append(out.Diff, line("+", "%s: paused already, now %s", m.Name, in.length()))
		} else {
			out.Diff = append(out.Diff, line("+", "%s: paused %s", m.Name, in.length()))
		}
	}
	alerts, err := firing(ctx, q, list...)
	switch {
	case err != nil:
		return core.PlanOutcome{}, err
	case alerts == 1:
		out.Diff = append(out.Diff, line(" ", "1 firing alert ends without a message"))
	case alerts > 1:
		out.Diff = append(out.Diff, line(" ", "%d firing alerts end without a message", alerts))
	}
	out.Diff = append(out.Diff, line(" ", "undone by resuming what this pauses"))
	return out, nil
}

// changeBegan is when the change that env belongs to was made. Unlike the moment of its Apply, a restart does not lose
// it. The fraction of the second is cut off, because SQLite would round it.
func changeBegan(ctx context.Context, env core.Env) (at int64, err error) {
	err = env.DB.Read().QueryRowContext(ctx, `SELECT unixepoch(substr(created_at, 1, 19)) FROM core_changes WHERE id = ?`, env.ChangeID).Scan(&at)
	if err != nil {
		return 0, fmt.Errorf("monitors: read when the change began: %w", err)
	}
	return at, nil
}

// end is when a pause of a change that was made at began ends, 0 for never.
func (in PauseInput) end(began int64) int64 {
	if in.Minutes == 0 {
		return 0
	}
	return began + int64(in.Minutes)*60
}

func (monitorPause) Apply(ctx context.Context, env core.Env, in PauseInput) (NamedList, error) {
	began, err := changeBegan(ctx, env)
	if err != nil {
		return NamedList{}, err
	}
	now := env.Clock.Now().Unix()
	var list []monitor
	err = env.DB.Write(ctx, func(tx *sql.Tx) (err error) {
		if list, err = in.monitors(ctx, tx); err != nil {
			return core.Definite(err)
		}
		for _, m := range list {
			if _, err := tx.ExecContext(ctx, `UPDATE monitors_monitors SET paused_at = coalesce(paused_at, ?), paused_until = nullif(?, 0) WHERE n = ?`,
				now, in.end(began), m.n); err != nil {
				return fmt.Errorf("monitors: pause monitor %s: %w", m.id, err)
			}
			if m.pausedAt != 0 {
				continue
			}
			if err := pause(ctx, tx, m, now); err != nil {
				return err
			}
		}
		return nil
	})
	return namesOf(list), err
}

// pause moves m into the state of a paused monitor. What its last check found stays, for whoever looks at it.
func pause(ctx context.Context, tx *sql.Tx, m monitor, now int64) error {
	if err := noteLapse(ctx, tx, m.n, now); err != nil {
		return err
	}
	at, err := note(ctx, tx, m.n, now, change{at: now, state: statePaused})
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE monitors_state SET state = ?, reason = 0, detail_status = 0, detail_fault = '', since = ?,
		failures = 0, successes = 0, first_at = 0 WHERE monitor = ?`, statePaused, at, m.n); err != nil {
		return fmt.Errorf("monitors: pause monitor %s: %w", m.id, err)
	}
	return dropAlerts(ctx, tx, m.n)
}

func (monitorPause) Verify(ctx context.Context, env core.Env, in PauseInput, _ NamedList) error {
	q := env.DB.Read()
	began, err := changeBegan(ctx, env)
	if err != nil {
		return err
	}
	list, err := remaining(ctx, q, in.IDs)
	if err != nil {
		return err
	}
	end := in.end(began)
	for _, m := range list {
		if m.pausedAt != 0 && m.pausedUntil == end {
			continue
		}
		// After a restart the pause can be over. Then the history has the monitor paused right up to its end.
		var over bool
		if err := q.QueryRowContext(ctx, `SELECT coalesce((SELECT state = ? FROM monitors_changes WHERE monitor = ? AND at < ?
			ORDER BY at DESC LIMIT 1), FALSE)`, statePaused, m.n, end).Scan(&over); err != nil {
			return fmt.Errorf("monitors: read the history of monitor %s: %w", m.id, err)
		}
		if m.pausedAt != 0 || !over {
			return fmt.Errorf("monitors: monitor %s was not paused as the change says", m.id)
		}
	}
	return nil
}

// remaining reads those of the monitors with these ids that still exist.
func remaining(ctx context.Context, q querier, ids []string) (list []monitor, err error) {
	for _, id := range ids {
		m, err := load(ctx, q, id)
		switch {
		case err == nil:
			list = append(list, m)
		case errcode.From(err).Code != errcode.NotFound:
			return nil, err
		}
	}
	return list, nil
}

type monitorResume struct{}

func (monitorResume) Plan(ctx context.Context, env core.Env, in ResumeInput) (core.PlanOutcome, error) {
	list, err := several(ctx, env.DB.Read(), in.IDs)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	out := core.PlanOutcome{Guards: []core.Guard{}, StateHash: stateHash(list...)}
	checked := 0
	for _, m := range list {
		switch {
		case m.pausedAt == 0:
			out.Diff = append(out.Diff, line(" ", "%s: is not paused and stays as it is", m.Name))
		case m.PlaceID == "":
			out.Diff = append(out.Diff, line("+", "%s: resumed; %s, so nothing is measured until another one is chosen", m.Name,
				check.Sentence(check.PlaceGone, check.Words{})))
		default:
			out.Diff = append(out.Diff, line("+", "%s: checked again", m.Name))
			checked++
		}
	}
	if checked > 0 && !running.Load() {
		out.Diff = append(out.Diff, firstRun(checked))
	}
	out.Diff = append(out.Diff, line(" ", "undone by pausing what this resumes"))
	return out, nil
}

func (monitorResume) Apply(ctx context.Context, env core.Env, in ResumeInput) (NamedList, error) {
	defer wake()
	var list []monitor
	err := env.DB.Write(ctx, func(tx *sql.Tx) (err error) {
		if list, err = several(ctx, tx, in.IDs); err != nil {
			return core.Definite(err)
		}
		for _, m := range list {
			if m.pausedAt == 0 {
				continue
			}
			if err := resume(ctx, tx, m, env.Clock.Now().Unix()); err != nil {
				return err
			}
		}
		return nil
	})
	return namesOf(list), err
}

// resume ends the pause of m, which then counts as never checked: a check that was on its way when it was paused does not
// count either, and holds up no new one.
func resume(ctx context.Context, tx *sql.Tx, m monitor, now int64) error {
	if _, err := tx.ExecContext(ctx, `UPDATE monitors_monitors SET paused_at = NULL, paused_until = NULL, rev = rev + 1 WHERE n = ?`, m.n); err != nil {
		return fmt.Errorf("monitors: resume monitor %s: %w", m.id, err)
	}
	return wait(ctx, tx, m.n, m.IntervalSeconds, now)
}

func (monitorResume) Verify(ctx context.Context, env core.Env, in ResumeInput, _ NamedList) error {
	list, err := remaining(ctx, env.DB.Read(), in.IDs)
	if err != nil {
		return err
	}
	for _, m := range list {
		if m.pausedAt != 0 {
			return fmt.Errorf("monitors: monitor %s is still paused", m.id)
		}
	}
	return nil
}

type monitorDelete struct{}

func (monitorDelete) Plan(ctx context.Context, env core.Env, in IDInput) (core.PlanOutcome, error) {
	q := env.DB.Read()
	m, err := load(ctx, q, in.ID)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	was, err := m.terms(ctx, q)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	alerts, err := firing(ctx, q, m)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	history := "with its history"
	if days := int(env.Clock.Now().Sub(time.Unix(m.createdAt, 0)) / (24 * time.Hour)); days > 0 {
		history += " of " + count(days, "day")
	}
	out := core.PlanOutcome{Diff: []core.DiffLine{line("-", "%s", was.describe()), line("-", "%s", history)}, Guards: []core.Guard{},
		StateHash: stateHash(m), Confirmation: m.Name, LockKeys: []string{lockName(m.Name)}}
	if alerts > 0 {
		out.Diff = append(out.Diff, line(" ", "%s", silenced(alerts)))
	}
	return out, nil
}

func (monitorDelete) Apply(ctx context.Context, env core.Env, in IDInput) (Named, error) {
	var m monitor
	err := env.DB.Write(ctx, func(tx *sql.Tx) (err error) {
		if m, err = load(ctx, tx, in.ID); err != nil {
			return core.Definite(err)
		}
		return remove(ctx, tx, m)
	})
	return Named{ID: m.id, Name: m.Name}, err
}

func (monitorDelete) Verify(ctx context.Context, env core.Env, in IDInput, _ Named) error {
	_, err := load(ctx, env.DB.Read(), in.ID)
	switch {
	case errcode.From(err).Code == errcode.NotFound:
		return nil
	case err != nil:
		return err
	}
	return fmt.Errorf("monitors: monitor %s still exists", in.ID)
}

type suggestionAdd struct{ undo }

// admit checks the monitors to add together, with the field errors of all of them.
func (in AddInput) admit(ctx context.Context, q querier) ([]terms, error) {
	if len(in.Monitors) == 0 || len(in.Monitors) > maxAdded {
		return nil, refusal([]errcode.FieldError{{Path: "/monitors", Message: fmt.Sprintf("1 to %d monitors", maxAdded)}})
	}
	list := make([]terms, len(in.Monitors))
	var errs []errcode.FieldError
	seen := map[string]bool{}
	for i, a := range in.Monitors {
		t, mine, err := resolve(ctx, q, monitor{}, Definition{Name: a.Name, Kind: check.KindHTTP, Target: a.Target, ExpectStatus: a.ExpectStatus,
			AcceptUntrusted: a.AcceptUntrusted, HostID: a.HostID, PlaceID: in.PlaceID})
		if err != nil {
			return nil, err
		}
		list[i] = t
		if key := strings.ToLower(a.Name); seen[key] {
			mine = append(mine, errcode.FieldError{Path: "/name", Message: "another of these monitors has this name"})
		} else {
			seen[key] = true
		}
		for _, e := range mine {
			if e.Path == "/placeId" { // all have the same one
				if i > 0 {
					continue
				}
			} else {
				e.Path = fmt.Sprintf("/monitors/%d%s", i, e.Path)
			}
			errs = append(errs, e)
		}
	}
	if len(errs) > 0 {
		return nil, refusal(errs)
	}
	return list, room(ctx, q, "", list[0].PlaceID, list[0].place, len(list))
}

func (suggestionAdd) Plan(ctx context.Context, env core.Env, in AddInput) (core.PlanOutcome, error) {
	list, err := in.admit(ctx, env.DB.Read())
	if err != nil {
		return core.PlanOutcome{}, err
	}
	out := core.PlanOutcome{Guards: []core.Guard{}, StateHash: "free:"}
	for _, t := range list {
		out.Diff = append(out.Diff, line("+", "%s", t.describe()))
		out.StateHash += " " + lockName(t.Name)
	}
	more, err := outlook(ctx, env, list, true)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	out.Diff = append(append(out.Diff, more...), line(" ", "undone by deleting them, unless they are older than a day or one was changed"))
	return out, nil
}

func (suggestionAdd) Apply(ctx context.Context, env core.Env, in AddInput) (NamedList, error) {
	out, err := create(ctx, env, func(q querier) ([]terms, error) { return in.admit(ctx, q) })
	return NamedList{Monitors: out}, err
}

func (suggestionAdd) Verify(ctx context.Context, env core.Env, in AddInput, _ NamedList) error {
	for _, a := range in.Monitors {
		taken, err := nameTaken(ctx, env.DB.Read(), "", a.Name)
		if err != nil {
			return err
		}
		if !taken {
			return fmt.Errorf("monitors: there is no monitor named %s", a.Name)
		}
	}
	return nil
}
