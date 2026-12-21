package backups

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/darkraise/darkpanel/internal/core"
)

var _ core.EnablementHook = module{}

// OnEnabled keeps every backup plan from running while the module is off
// (M12 spec section 2.3), as the jobs module does for its timers: off stops
// and disables every plan timer and marks in was_active those that ran or
// were starting; on enables and starts exactly the marked timers again. The
// runtime calls it on each flag change and at agent start. Disabling keeps
// a reboot from starting a timer, a catch-up run included, before the
// agent's start call. Either way it first puts back what ended runs and
// restores left changed (Reconcile), the agent's start trigger of spec 1.4.
func (m module) OnEnabled(ctx context.Context, env core.Env, enabled bool) error {
	reconcileNow(ctx, env)
	slugs, err := planSlugs(ctx, env.DB.Read())
	if err != nil {
		return err
	}
	if !enabled {
		// One timer that cannot be stopped leaves the others to stop.
		var errs []error
		for _, slug := range slugs {
			errs = append(errs, pausePlan(ctx, env, slug))
		}
		return errors.Join(errs...)
	}
	rows, err := env.DB.Read().QueryContext(ctx, `SELECT slug, enabled FROM backups_plans WHERE was_active = 1 ORDER BY slug`)
	if err != nil {
		return fmt.Errorf("backups: read the paused plans: %w", err)
	}
	type paused struct {
		slug    string
		enabled bool
	}
	var list []paused
	for rows.Next() {
		var p paused
		if err := rows.Scan(&p.slug, &p.enabled); err != nil {
			_ = rows.Close()
			return fmt.Errorf("backups: read the paused plans: %w", err)
		}
		list = append(list, p)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return fmt.Errorf("backups: read the paused plans: %w", err)
	}
	var errs []error
	for _, p := range list {
		if p.enabled {
			timer := timerName(p.slug)
			if err := errors.Join(env.Units.Enable(ctx, timer), env.Units.Start(ctx, timer)); err != nil {
				// Still marked, so the next on starts it.
				errs = append(errs, err)
				continue
			}
		}
		errs = append(errs, resumed(ctx, env, p.slug))
	}
	return errors.Join(errs...)
}

// pausePlan marks plan slug when its timer runs, is starting or has a start
// queued, then stops and disables the timer whatever its state. The mark
// goes first, so a crash in between still starts the timer when the module
// comes back; a timer whose state cannot be read is still stopped.
func pausePlan(ctx context.Context, env core.Env, slug string) error {
	timer := timerName(slug)
	st, err := env.Units.State(ctx, timer)
	if err == nil && (st.ActiveState == "active" || st.ActiveState == "activating" || (st.PendingJob != "" && st.PendingJob != "stop")) {
		err = markActive(ctx, env, slug)
	}
	return errors.Join(err, env.Units.Stop(ctx, timer), env.Units.Disable(ctx, timer))
}

func markActive(ctx context.Context, env core.Env, slug string) error {
	return updatePlan(ctx, env, slug, `UPDATE backups_plans SET was_active = 1 WHERE slug = ?`, slug)
}

// resumed takes the mark off plan slug and, when its timer was started
// again, records when.
func resumed(ctx context.Context, env core.Env, slug string) error {
	return updatePlan(ctx, env, slug, `UPDATE backups_plans SET was_active = 0,
		enabled_at = CASE WHEN enabled = 1 THEN ? ELSE enabled_at END WHERE slug = ?`,
		env.Clock.Now().UTC().Format(timeFormat), slug)
}

func updatePlan(ctx context.Context, env core.Env, slug, query string, args ...any) error {
	if err := env.DB.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, query, args...)
		return err
	}); err != nil {
		return fmt.Errorf("backups: mark plan %s: %w", slug, err)
	}
	return nil
}
