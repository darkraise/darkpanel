package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/core/schema"
)

// arEnable refuses its first Enable as the runtime's guard does while jobs is
// off, and fails every later one for another reason.
type arEnable struct {
	*units
	calls  int
	broken error
}

func (u *arEnable) Enable(_ context.Context, unit ...string) error {
	u.calls++
	if u.calls == 1 {
		return errcode.New(errcode.ModuleUnavailable, "jobs is off on this host")
	}
	return u.broken
}

func TestA15_ARetryThatFailsForAnotherReasonLeavesTheTimerForTheOnHook(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	broken := errors.New("systemd: the connection was reset")
	units := &arEnable{units: r.units, broken: broken}
	reg, err := core.NewRegistry(r.m)
	if err != nil {
		t.Fatal(err)
	}
	base := r.env(adminP)
	base.Units = units
	eng, err := lifecycle.New(lifecycle.Config{
		Side: core.SideAgent, Registry: reg, Validator: schema.NewValidator(), Journal: r.journal, Redact: schema.Redact,
		Base: base, ModuleUnits: func(string) core.Units { return units },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(eng.Close)

	pv, err := eng.Plan(ctx, adminP, core.ActionRef{Name: "jobs.job.create", Version: 1}, json.RawMessage(backupInput), core.PlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cv, err := eng.Apply(ctx, adminP, pv.PlanID, core.ApplyOptions{})
	if err == nil && cv.State == core.StateCompleted {
		t.Fatalf("a create whose retry failed with %v completed", broken)
	}
	if units.calls != 2 {
		t.Errorf("Enable was called %d times, want 2 (the refused start and its retry)", units.calls)
	}
	const timer = "darkpanel-job-backup.timer"
	if kept, err := remembered(ctx, base, timer); err != nil || !kept {
		t.Errorf("jobs_paused row for %s: %v, %v; want it kept so the on hook starts the timer", timer, kept, err)
	}
}
