package jobs

import (
	"context"
	"errors"
	"testing"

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
