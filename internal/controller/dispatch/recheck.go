package dispatch

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/darkraise/darkpanel/internal/controller/coreactions"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// UnavailableMaxAge is how long the reason of an unavailable module is used
// before a request for the module asks the host again: what was missing may
// have been installed by hand, which no change of Darkpanel tells.
const UnavailableMaxAge = 5 * time.Second

// unavailableTimeout bounds the check of an unavailable module. The agent gives
// a daemon that hangs 10 seconds, and then says so.
const unavailableTimeout = 15 * time.Second

// unavailableWait is how long a request waits for the check. Tests shorten it.
var unavailableWait = 3 * time.Second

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

// recheck is the check of one module on one host.
type recheck struct {
	done    chan struct{} // closed when the check that runs has ended; nil while none runs
	waitTo  time.Time     // until when a request waits for it
	triedAt time.Time     // when the last one ended, by the dispatcher's clock
	failed  bool          // the last one had no answer
}

// rechecks holds the check of each host and module. Its zero value is ready to
// use.
type rechecks struct {
	mu      sync.Mutex
	entries map[availabilityKey]*recheck
}

// recheckUnavailable asks hostID's agent for moduleID's preflight again when
// the module is enabled there and was found unavailable, or asked for in vain,
// more than UnavailableMaxAge ago. Requests that come meanwhile share the
// check, and none waits longer than unavailableWait after its start. While the
// agent has not answered, silent is true and reason the recorded one, which
// answers the request.
func (d *Dispatcher) recheckUnavailable(ctx context.Context, hostID, moduleID string) (reason string, silent bool, err error) {
	var enabled, available bool
	var recorded, checked sql.NullString
	err = d.cfg.DB.Read().QueryRowContext(ctx,
		"SELECT enabled, available, reason, checked_at FROM core_module_state WHERE host_id = ? AND module_id = ?",
		hostID, moduleID).Scan(&enabled, &available, &recorded, &checked)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", false, fmt.Errorf("dispatch: read module state: %w", err)
	}
	if err != nil || !enabled || available || recorded.String == coreactions.ReasonNotReported {
		return "", false, nil
	}
	if at, err := time.Parse(time.RFC3339, checked.String); err == nil && d.recent(at) {
		return "", false, nil
	}
	done, wait := d.startRecheck(ctx, hostID, moduleID)
	if done != nil {
		t := time.NewTimer(wait)
		defer t.Stop()
		select {
		case <-done:
		case <-t.C:
		case <-ctx.Done():
			return "", false, ctx.Err()
		}
	}
	d.rechecks.mu.Lock()
	defer d.rechecks.mu.Unlock()
	r := d.rechecks.entries[availabilityKey{hostID, moduleID}]
	return recorded.String, r.done != nil || r.failed, nil
}

// recheckGone starts a check of name's module on hostID when err, with which the agent
// answered for name, says that the module is unavailable although it is recorded as
// available: what it needs may have been removed by hand. It does not wait for the
// check, of whose record the event stream tells.
func (d *Dispatcher) recheckGone(ctx context.Context, hostID, name string, err error) {
	if coded, ok := errors.AsType[*errcode.Error](err); !ok || coded.Code != errcode.ModuleUnavailable {
		return
	}
	module := moduleOf(name)
	var stale bool
	err = d.cfg.DB.Read().QueryRowContext(ctx,
		"SELECT EXISTS (SELECT 1 FROM core_module_state WHERE host_id = ? AND module_id = ? AND enabled = 1 AND available = 1)",
		hostID, module).Scan(&stale)
	if err != nil {
		d.cfg.Log.Warn("dispatch: read module state", "host", hostID, "module", module, "error", err)
	}
	if stale {
		d.startRecheck(ctx, hostID, module)
	}
}

// recent reports whether at is at most UnavailableMaxAge ago.
func (d *Dispatcher) recent(at time.Time) bool {
	age := d.cfg.Clock.Now().Sub(at)
	return age >= 0 && age <= UnavailableMaxAge
}

// startRecheck returns the check of moduleID on hostID that runs, which it
// starts unless the last one ended a moment ago, and how long to wait for it.
// The check outlives the request, so that a slow answer is recorded too. Only
// the first failure in a row is logged.
func (d *Dispatcher) startRecheck(ctx context.Context, hostID, moduleID string) (<-chan struct{}, time.Duration) {
	key := availabilityKey{hostID, moduleID}
	d.rechecks.mu.Lock()
	defer d.rechecks.mu.Unlock()
	r := d.rechecks.entries[key]
	switch {
	case r == nil:
		r = &recheck{}
		if d.rechecks.entries == nil {
			d.rechecks.entries = map[availabilityKey]*recheck{}
		}
		d.rechecks.entries[key] = r
	case r.done != nil:
		return r.done, time.Until(r.waitTo)
	case d.recent(r.triedAt):
		return nil, 0
	}
	done := make(chan struct{})
	r.done, r.waitTo = done, time.Now().Add(unavailableWait)
	go func() {
		defer close(done)
		cut, cancel := context.WithTimeout(context.WithoutCancel(ctx), unavailableTimeout)
		defer cancel()
		err := d.RecheckModules(cut, hostID, []string{moduleID})
		d.rechecks.mu.Lock()
		logged := r.failed
		r.done, r.triedAt, r.failed = nil, d.cfg.Clock.Now(), err != nil
		d.rechecks.mu.Unlock()
		if err != nil && !logged {
			d.cfg.Log.Warn("dispatch: check an unavailable module again", "host", hostID, "module", moduleID, "error", err)
		}
	}()
	return done, unavailableWait
}
