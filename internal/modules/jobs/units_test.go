package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// enableFails is the rig's unit client whose Enable fails with err.
type enableFails struct {
	*units
	err error
}

func (u enableFails) Enable(context.Context, ...string) error { return u.err }

// TestStartTimerRetryError checks a start that jobs being off refused and
// whose retry then fails for another reason: that error is returned, and
// the timer keeps its jobs_paused row, so the on hook still starts it.
func TestStartTimerRetryError(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	const timer = "darkpanel-job-backup.timer"
	broken := errors.New("systemd: the connection was reset")
	env := r.env(adminP)
	env.Units = enableFails{units: r.units, err: broken}
	paused, err := r.m.startTimer(ctx, env, timer, func() error {
		return errcode.New(errcode.ModuleUnavailable, "jobs is off on this host")
	})
	if paused || !errors.Is(err, broken) {
		t.Errorf("startTimer with the retry failing: paused %v, err %v; want false and the retry's error", paused, err)
	}
	if kept, err := remembered(ctx, env, timer); err != nil || !kept {
		t.Errorf("jobs_paused row for %s after the failed retry: %v, %v; want it kept", timer, kept, err)
	}
}

// TestDeleteEndsTheRun deletes a job that runs: the plan says so, the run is
// ended, by force when it does not end by itself, and nothing of it stays
// listed as failed.
func TestDeleteEndsTheRun(t *testing.T) {
	const service = "darkpanel-job-backup.service"
	for name, stubborn := range map[string]bool{"a run that ends when asked to": false, "a run that hangs": true} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.apply("jobs.job.create", `{"slug":"backup","schedule":"daily","user":"root","command":"sleep 300"}`)
			plan := func() string {
				pv, err := r.engine.Plan(context.Background(), adminP, core.ActionRef{Name: "jobs.job.delete", Version: 1}, json.RawMessage(`{"slug":"backup"}`), core.PlanOptions{})
				if err != nil {
					t.Fatal(err)
				}
				var text strings.Builder
				for _, l := range pv.Diff {
					text.WriteString(l.Text + "\n")
				}
				return text.String()
			}
			if text := plan(); strings.Contains(text, "in progress") {
				t.Errorf("the plan speaks of a run although none is in progress:\n%s", text)
			}
			r.units.stubborn = map[string]bool{service: stubborn}
			r.units.states = map[string]core.UnitState{service: {LoadState: "loaded", ActiveState: "activating"}}
			if text := plan(); !strings.Contains(text, "End the run of job backup that is in progress") {
				t.Errorf("the plan does not say that the run ends:\n%s", text)
			}
			r.units.calls = nil
			r.apply("jobs.job.delete", `{"slug":"backup"}`)
			want := []string{"Stop darkpanel-job-backup.timer", "Disable darkpanel-job-backup.timer", "Stop " + service}
			if stubborn {
				want = append(want, "Kill "+service+" 9")
			}
			want = append(want, "ResetFailed "+service, "Reload")
			if !slices.Equal(r.units.calls, want) {
				t.Errorf("delete calls %q, want %q", r.units.calls, want)
			}
		})
	}
}
