package backups

import (
	"context"
	"slices"
	"testing"
)

// wasActive are the plans the off hook remembered.
func (r *planRig) wasActive() []string {
	r.t.Helper()
	rows, err := r.db.Read().Query(`SELECT slug FROM backups_plans WHERE was_active = 1 ORDER BY slug`)
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			r.t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func TestModuleOffStopsTimers(t *testing.T) {
	ctx := context.Background()
	r := newPlanRig(t)
	r.apply("create", validPlan("a"))
	r.apply("create", validPlan("b"))
	r.units.set(timerName("b"), false)
	r.units.take()
	env := r.env(agentAdmin)

	if err := r.m.OnEnabled(ctx, env, false); err != nil {
		t.Fatal(err)
	}
	off := []string{"Stop " + timerName("a"), "Disable " + timerName("a"), "Stop " + timerName("b"), "Disable " + timerName("b")}
	if calls := r.units.take(); !slices.Equal(calls, off) {
		t.Errorf("module off: calls %q, want %q", calls, off)
	}
	if got := r.wasActive(); !slices.Equal(got, []string{"a"}) {
		t.Errorf("remembered %q, want a", got)
	}
	// The agent starts again with the module still off: nothing is forgotten.
	if err := r.m.OnEnabled(ctx, env, false); err != nil {
		t.Fatal(err)
	}
	if got := r.wasActive(); !slices.Equal(got, []string{"a"}) {
		t.Errorf("a second off remembered %q, want a", got)
	}
	r.units.take()

	if err := r.m.OnEnabled(ctx, env, true); err != nil {
		t.Fatal(err)
	}
	if calls, want := r.units.take(), []string{"Enable " + timerName("a"), "Start " + timerName("a")}; !slices.Equal(calls, want) {
		t.Errorf("module on: calls %q, want %q", calls, want)
	}
	if got := r.wasActive(); len(got) != 0 {
		t.Errorf("still remembered after on: %q", got)
	}
	if err := r.m.OnEnabled(ctx, env, true); err != nil {
		t.Fatal(err)
	}
	if calls := r.units.take(); len(calls) != 0 {
		t.Errorf("a second on: calls %q, want none", calls)
	}
}
