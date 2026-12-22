// Package dispatch routes the calls of the HTTP API and the controller socket
// (spec section 3, Dispatch): controller-side actions to the controller's
// lifecycle engine, agent actions and resources to the host's AgentClient. It
// keeps core_module_state current from each agent's Hello, refuses the
// actions and resources of a module that is not usable on a host, and records
// which host owns every agent change.
package dispatch

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/darkraise/darkpanel/internal/controller/coreactions"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/store"
)

// ReasonDisabled is the reason of a module an operator disabled on a host.
const ReasonDisabled = "disabled"

// timeFormat is RFC 3339 in UTC with a fixed width, as every core table
// stores times.
const timeFormat = "2006-01-02T15:04:05.000000000Z"

// HostsConfig wires a Hosts.
type HostsConfig struct {
	DB       *store.DB      // the controller database: core_module_state
	Registry *core.Registry // the one registry of the process
	Clients  ClientSource   // the agent client of each host
	Clock    core.Clock
	Log      *slog.Logger
}

// Hosts is the controller's core.HostDirectory: the agent client of each
// host, from its ClientSource. Before handing out a client of a generation
// it has not greeted, Hosts calls its Hello and records the agent's version,
// platform and every module's availability; a failed Hello is tried again on
// the next reach. Its methods are safe for concurrent use.
type Hosts struct {
	cfg HostsConfig

	mu      sync.Mutex          // guards greeted and locks; never held across I/O
	greeted map[string]greeting // each host's last Hello, while no later one has failed
	// locks holds one per host, held across the client lookup and Hello: a
	// one-slot semaphore rather than a mutex, so that a wait ends with its context.
	locks map[string]chan struct{}
}

// greeting is a host's last successful Hello and the client generation that
// answered it. repush asks the next reach of the host to say Hello again,
// which pushes every module's enabled flag again.
type greeting struct {
	gen    uint64
	hello  core.AgentHello
	repush bool
}

var _ core.HostDirectory = (*Hosts)(nil)

// NewHosts returns a directory over cfg.Clients. A nil Clients is a wiring
// mistake in the one place that builds a Hosts, so it panics there rather
// than failing every later call.
func NewHosts(cfg HostsConfig) *Hosts {
	if cfg.Clients == nil {
		panic("dispatch: HostsConfig.Clients is required")
	}
	return &Hosts{cfg: cfg, greeted: map[string]greeting{}, locks: map[string]chan struct{}{}}
}

// Agent returns hostID's client, after the first successful Hello of its
// current generation. An id with no core_hosts row is not_found; a host
// without a client answers host.offline. A Hello that hangs delays only the
// calls for its own host, each only until its own context ends.
func (h *Hosts) Agent(ctx context.Context, hostID string) (core.AgentClient, error) {
	unlock, err := h.lockHost(ctx, hostID)
	if err != nil {
		return nil, err
	}
	defer unlock()
	c, gen, err := h.cfg.Clients.Client(ctx, hostID)
	if err != nil {
		return nil, err
	}
	// A source may number its generations from 0, so a missing entry must not
	// read as a greeted generation 0.
	h.mu.Lock()
	greeted, ok := h.greeted[hostID]
	h.mu.Unlock()
	if !ok || greeted.gen != gen || greeted.repush {
		if err := h.hello(ctx, hostID, c, gen); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// RepushEnablement makes the next reach of hostID say Hello again, which
// pushes every module's enabled flag again. It does nothing for a host with no
// Hello on record: its next reach says Hello anyway.
func (h *Hosts) RepushEnablement(hostID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if g, ok := h.greeted[hostID]; ok {
		g.repush = true
		h.greeted[hostID] = g
	}
}

// Hello calls hostID's Hello now and records every module's availability.
// The server calls it for the local host at startup, which seeds the host's
// module rows. A failure, the client lookup's included, forgets the host's
// last Hello, so the next reach says Hello again.
func (h *Hosts) Hello(ctx context.Context, hostID string) error {
	unlock, err := h.lockHost(ctx, hostID)
	if err != nil {
		return err
	}
	defer unlock()
	c, gen, err := h.cfg.Clients.Client(ctx, hostID)
	if err != nil {
		h.forget(hostID)
		return err
	}
	return h.hello(ctx, hostID, c, gen)
}

// lockHost takes hostID's lock once core_hosts has the host, so that a
// mistyped id stays not_found without growing the lock table and only a known
// host is reported offline. Holding the lock across the client lookup and
// Hello keeps concurrent calls for one host to a single Hello. A wait for the
// lock ends with ctx and answers ctx's error wrapped.
func (h *Hosts) lockHost(ctx context.Context, hostID string) (unlock func(), err error) {
	var one int
	err = h.cfg.DB.Read().QueryRowContext(ctx, "SELECT 1 FROM core_hosts WHERE id = ?", hostID).Scan(&one)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, errcode.New(errcode.NotFound, fmt.Sprintf("no host %s", hostID))
	case err != nil:
		return nil, fmt.Errorf("dispatch: read host %s: %w", hostID, err)
	}
	h.mu.Lock()
	l, ok := h.locks[hostID]
	if !ok {
		l = make(chan struct{}, 1)
		h.locks[hostID] = l
	}
	h.mu.Unlock()
	select {
	case l <- struct{}{}:
		return func() { <-l }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("dispatch: wait for host %s: %w", hostID, ctx.Err())
	}
}

// forget drops hostID's last Hello: one that failed since no longer
// vouches for the agent.
func (h *Hosts) forget(hostID string) {
	h.mu.Lock()
	delete(h.greeted, hostID)
	h.mu.Unlock()
}

// greetingOf returns hostID's last successful Hello in this process.
func (h *Hosts) greetingOf(hostID string) (core.AgentHello, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	g, ok := h.greeted[hostID]
	return g.hello, ok
}

// JournalEpoch is the journal epoch hostID's agent reported in its last
// successful Hello: empty before one, or from an agent that reports none.
// The audit ingester reads it right after Agent, which says Hello first.
func (h *Hosts) JournalEpoch(hostID string) string {
	hello, _ := h.greetingOf(hostID)
	return hello.JournalEpoch
}

// hello runs under hostID's lock. It writes what the agent says about itself
// and last_seen_at to its core_hosts row, and available, reason and
// checked_at of every module the registry has; a missing row takes enabled
// from the module's DefaultEnabled, and an existing row keeps its enabled,
// which only core.module.enable and core.module.disable change. The row of
// a module the Hello does not name turns unavailable: an agent put back to
// an older version lacks the modules that came later. On success it records
// the Hello as gen's and pushes each reported module's enabled flag to the
// agent; on any failure it forgets the host's last Hello.
func (h *Hosts) hello(ctx context.Context, hostID string, c core.AgentClient, gen uint64) (err error) {
	defer func() {
		if err != nil {
			h.forget(hostID)
		}
	}()
	hello, err := c.Hello(ctx)
	if err != nil {
		return fmt.Errorf("dispatch: hello %s: %w", hostID, err)
	}
	if hello.HostID != hostID {
		return fmt.Errorf("dispatch: host %s answered Hello as %s", hostID, hello.HostID)
	}
	now := h.cfg.Clock.Now().UTC().Format(timeFormat)
	var flags []moduleFlag
	err = h.cfg.DB.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`UPDATE core_hosts SET agent_version = ?, protocol_version = ?, os = ?, arch = ?, controller_address = ?, last_seen_at = ? WHERE id = ?`,
			nullText(hello.BinaryVersion), hello.ProtocolVersion, nullText(hello.OS), nullText(hello.Arch),
			nullText(hello.ControllerAddress), now, hostID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE core_module_state SET available = 0, reason = ?, checked_at = ? WHERE host_id = ?`,
			coreactions.ReasonNotReported, now, hostID); err != nil {
			return err
		}
		for _, st := range hello.Modules {
			m, ok := h.cfg.Registry.Module(st.ID)
			if !ok || m.ID == core.ModuleIDCore {
				continue
			}
			var reason any
			if !st.Available {
				reason = st.Reason
			}
			var enabled bool
			if err := tx.QueryRowContext(ctx,
				`INSERT INTO core_module_state (host_id, module_id, enabled, available, reason, checked_at)
				 VALUES (?, ?, ?, ?, ?, ?)
				 ON CONFLICT (host_id, module_id) DO UPDATE SET available = excluded.available,
				 reason = excluded.reason, checked_at = excluded.checked_at
				 RETURNING enabled`,
				hostID, st.ID, m.DefaultEnabled, st.Available, reason, now).Scan(&enabled); err != nil {
				return err
			}
			flags = append(flags, moduleFlag{id: st.ID, enabled: enabled})
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("dispatch: record the hello of %s: %w", hostID, err)
	}
	h.mu.Lock()
	h.greeted[hostID] = greeting{gen: gen, hello: hello}
	h.mu.Unlock()
	h.cfg.Log.Info("dispatch: host said hello", "host", hostID, "protocol", hello.ProtocolVersion,
		"version", hello.BinaryVersion, "os", hello.OS, "arch", hello.Arch, "journalEpoch", hello.JournalEpoch)
	if h.pushEnablement(ctx, hostID, c, flags) {
		h.mu.Lock()
		if g, ok := h.greeted[hostID]; ok && g.gen == gen {
			g.repush = true
			h.greeted[hostID] = g
		}
		h.mu.Unlock()
	}
	return nil
}

// moduleFlag is one module's enabled flag in core_module_state.
type moduleFlag struct {
	id      string
	enabled bool
}

// pushEnablement hands the agent the stored enabled flag of every module its
// hello reported (spec 1.4): the agent runs a module's background tasks only
// while the flag is set. A failed push is logged and leaves the hello
// standing; unless the agent answered not_found or module.unavailable, the
// next Agent call says hello again, which pushes every flag again. It
// reports whether any push failed that way. An agent without the route
// answers not_found, and one whose policy file denies the module answers
// module.unavailable; trying again cannot help either.
func (h *Hosts) pushEnablement(ctx context.Context, hostID string, c core.AgentClient, flags []moduleFlag) (retry bool) {
	for _, f := range flags {
		if err := c.SetModuleEnabled(ctx, f.id, f.enabled); err != nil {
			h.cfg.Log.Warn("dispatch: push module enablement", "host", hostID, "module", f.id, "error", err)
			if !pushFinal(err) {
				retry = true
			}
		}
	}
	return retry
}

// pushFinal reports whether an agent's refusal of an enabled flag is one
// that pushing again cannot change: not_found from an agent without the
// route or the module, module.unavailable from one whose policy file denies
// the module.
func pushFinal(err error) bool {
	var coded *errcode.Error
	return errors.As(err, &coded) && (coded.Code == errcode.NotFound || coded.Code == errcode.ModuleUnavailable)
}

// nullText stores an empty string as NULL, which reads as "not reported".
func nullText(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// usable answers module.unavailable unless moduleID is enabled and available
// on hostID; the detail carries the reason: "disabled", the row's reason, or
// coreactions.ReasonNotReported when the host has no row for it.
func (h *Hosts) usable(ctx context.Context, hostID, moduleID string) error {
	var enabled, available bool
	var reason sql.NullString
	err := h.cfg.DB.Read().QueryRowContext(ctx,
		"SELECT enabled, available, reason FROM core_module_state WHERE host_id = ? AND module_id = ?",
		hostID, moduleID).Scan(&enabled, &available, &reason)
	var why string
	switch {
	case errors.Is(err, sql.ErrNoRows):
		why = coreactions.ReasonNotReported
	case err != nil:
		return fmt.Errorf("dispatch: read module state: %w", err)
	case !enabled:
		why = ReasonDisabled
	case !available:
		why = reason.String
		if why == "" {
			why = "unavailable"
		}
	default:
		return nil
	}
	return errcode.New(errcode.ModuleUnavailable,
		fmt.Sprintf("module %s is unavailable on host %s: %s", moduleID, hostID, why))
}
