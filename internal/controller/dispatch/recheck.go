package dispatch

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/darkraise/darkpanel/internal/controller/coreactions"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// UnavailableMaxAge is how long the reason of an unavailable module is used
// before a request for the module asks the host again: what was missing may
// have been installed by hand, which no change of Darkpanel tells.
const UnavailableMaxAge = 5 * time.Second

// unavailableTimeout bounds the check a request for an unavailable module
// waits for.
const unavailableTimeout = 10 * time.Second

// recheckTimeFormat is the checked_at format core.module.enable writes.
const recheckTimeFormat = "2006-01-02T15:04:05.000000000Z"

// RecheckModules asks the agent on hostID for each module's preflight and
// records the answer in core_module_state, leaving enabled as it is. Only a
// module that already has a row is updated: rows are seeded at Hello from
// each module's default, and the recheck must not invent one. Each recorded
// module's cached availability is retired, so the next request asks the
// agent again. A module that an older agent lacks is passed over. An agent
// that cannot be reached, or a preflight that fails, leaves the rows as they
// are and is returned, so the caller can retry.
func (d *Dispatcher) RecheckModules(ctx context.Context, hostID string, modules []string) error {
	agent, err := d.cfg.Hosts.Agent(ctx, hostID)
	if err != nil {
		return fmt.Errorf("dispatch: recheck modules on host %s: host unreachable: %w", hostID, err)
	}
	var failed []error
	for _, module := range modules {
		status, err := agent.Preflight(ctx, module)
		if coded, ok := errors.AsType[*errcode.Error](err); ok && coded.Code == errcode.NotFound {
			continue
		}
		if err != nil {
			failed = append(failed, fmt.Errorf("dispatch: recheck module %s on host %s: %w", module, hostID, err))
			continue
		}
		var reason any
		if !status.Available {
			reason = status.Reason
		}
		now := d.cfg.Clock.Now().UTC().Format(recheckTimeFormat)
		err = d.cfg.DB.Write(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE core_module_state SET available = ?, reason = ?, checked_at = ?
				WHERE host_id = ? AND module_id = ?`,
				status.Available, reason, now, hostID, module)
			return err
		})
		if err != nil {
			return fmt.Errorf("dispatch: record the availability of module %s on host %s: %w", module, hostID, err)
		}
		d.avail.retire(availabilityKey{hostID, module})
	}
	return errors.Join(failed...)
}

// recheckUnavailable asks hostID's agent for moduleID's preflight again when
// the module is enabled there and was found unavailable more than
// UnavailableMaxAge ago. A check that fails is logged and leaves the recorded
// reason to answer the request.
func (d *Dispatcher) recheckUnavailable(ctx context.Context, hostID, moduleID string) error {
	var enabled, available bool
	var reason, checked sql.NullString
	err := d.cfg.DB.Read().QueryRowContext(ctx,
		"SELECT enabled, available, reason, checked_at FROM core_module_state WHERE host_id = ? AND module_id = ?",
		hostID, moduleID).Scan(&enabled, &available, &reason, &checked)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("dispatch: read module state: %w", err)
	}
	if err != nil || !enabled || available || reason.String == coreactions.ReasonNotReported {
		return nil
	}
	if at, err := time.Parse(time.RFC3339, checked.String); err == nil {
		if age := d.cfg.Clock.Now().Sub(at); age >= 0 && age <= UnavailableMaxAge {
			return nil
		}
	}
	cut, cancel := context.WithTimeout(ctx, unavailableTimeout)
	defer cancel()
	if err := d.RecheckModules(cut, hostID, []string{moduleID}); err != nil {
		d.cfg.Log.Warn("dispatch: check an unavailable module again", "host", hostID, "module", moduleID, "error", err)
	}
	return nil
}
