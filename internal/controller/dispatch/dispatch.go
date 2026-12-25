package dispatch

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/controller/coreactions"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/schemas"
)

// PlanIndexRetention is how long core_plan_index keeps a plan that was never
// applied after it expired, both by the controller's clock, so a late apply
// answers plan.expired; after that the plan is plan.not_found. An applied plan
// is kept, so a repeated apply returns its change, also after a restart.
const PlanIndexRetention = time.Hour

// Ingester copies a host's agent journal into the audit log;
// *audit.Ingester implements it.
type Ingester interface {
	IngestHost(ctx context.Context, hostID string) error
}

// Config wires a Dispatcher.
type Config struct {
	Registry *core.Registry    // the one registry of the process
	Engine   *lifecycle.Engine // the controller's engine
	Hosts    *Hosts            // the controller engine's Base.Agents too
	DB       *store.DB         // the controller database: core_hosts, core_plan_index, core_change_index
	Clock    core.Clock
	Log      *slog.Logger
	// Ingest, when set, runs after every agent apply, confirm and revert.
	Ingest Ingester
	// Version is the controller's version, the reference of the agent support
	// window; empty leaves every agent inside it.
	Version string
	// Snapshots hold the released schema snapshots an older agent's schema
	// hashes are looked up in; nil means the embedded schemas.FS.
	Snapshots fs.FS
	// Topology is read on every plan of a guarded action and every agent
	// apply, for the guard context; nil is an empty topology.
	Topology func() Topology
	// Quarantine answers core.quarantined while the controller is in restore
	// quarantine (spec 10). Apply, Undo, Repair, Release, Resolve and a
	// composite's undo or release of a step call it first, and any error it
	// returns refuses the call; nil admits everything.
	Quarantine func(ctx context.Context) error
}

// Dispatcher is the core.Dispatcher of the controller. Its methods are safe
// for concurrent use.
type Dispatcher struct {
	cfg      Config
	neg      negotiation
	plans    planLocks
	avail    availabilityCache
	rechecks rechecks
	streams  streamSlots
}

// New returns a dispatcher for cfg; every field but Ingest, Version,
// Snapshots, Topology and Quarantine is required.
func New(cfg Config) (*Dispatcher, error) {
	required := []struct {
		name string
		set  bool
	}{
		{"Registry", cfg.Registry != nil}, {"Engine", cfg.Engine != nil}, {"Hosts", cfg.Hosts != nil},
		{"DB", cfg.DB != nil}, {"Clock", cfg.Clock != nil}, {"Log", cfg.Log != nil},
	}
	for _, r := range required {
		if !r.set {
			return nil, fmt.Errorf("dispatch: Config.%s is required", r.name)
		}
	}
	if cfg.Snapshots == nil {
		cfg.Snapshots = schemas.FS
	}
	neg, err := newNegotiation(cfg.Registry, cfg.Snapshots)
	if err != nil {
		return nil, err
	}
	return &Dispatcher{cfg: cfg, neg: neg}, nil
}

// moduleOf is the module id of an action or resource name.
func moduleOf(name string) string {
	id, _, _ := strings.Cut(name, ".")
	return id
}

// action returns the registered action ref, which must be controller-side
// when hostID is empty and agent-side when it is not.
func (d *Dispatcher) action(ref core.ActionRef, hostID string) (core.ActionDef, error) {
	def, ok := d.cfg.Registry.Action(ref)
	switch {
	case !ok:
		return def, errcode.New(errcode.ActionUnknown, fmt.Sprintf("unknown action %s", ref))
	case def.Spec.Side == core.SideController && hostID != "":
		return def, errcode.New(errcode.ActionUnknown, fmt.Sprintf("%s is a controller-side action and takes no host", ref))
	case def.Spec.Side == core.SideAgent && hostID == "":
		return def, errcode.New(errcode.ActionUnknown, fmt.Sprintf("%s is an agent action and needs a host", ref))
	}
	return def, nil
}

// agent returns hostID's client once name may run there: the agent is
// inside the support window, unless name is a core.update action, and the
// module of name is usable there, which a module found unavailable a while ago
// is asked for again. The core module is exempt from enablement: it is always
// loaded.
func (d *Dispatcher) agent(ctx context.Context, hostID, name string) (core.AgentClient, error) {
	c, err := d.cfg.Hosts.Agent(ctx, hostID)
	if err != nil {
		return nil, err
	}
	if err := d.inWindow(hostID, name); err != nil {
		return nil, err
	}
	if module := moduleOf(name); module != core.ModuleIDCore {
		if _, _, err := d.recheckUnavailable(ctx, hostID, module); err != nil {
			return nil, err
		}
		if err := d.cfg.Hosts.usable(ctx, hostID, module); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// updatePrefix starts the names of the only actions an agent outside the
// support window receives, so that it can be updated back into it.
const updatePrefix = core.ModuleIDCore + ".update."

// inWindow answers host.version_unsupported for name when hostID's agent,
// as its last Hello describes it, is outside the controller's support
// window (spec section 5).
func (d *Dispatcher) inWindow(hostID, name string) error {
	if d.cfg.Version == "" || strings.HasPrefix(name, updatePrefix) {
		return nil
	}
	hello, ok := d.cfg.Hosts.greetingOf(hostID)
	if !ok {
		return fmt.Errorf("dispatch: host %s has not said hello", hostID)
	}
	if coreactions.Supported(d.cfg.Version, hello.BinaryVersion, hello.ProtocolVersion) {
		return nil
	}
	return errcode.New(errcode.HostVersionUnsupported, fmt.Sprintf(
		"host %s runs agent %s (protocol %d), outside the support window of controller %s; only core.update actions run there",
		hostID, hello.BinaryVersion, hello.ProtocolVersion, d.cfg.Version))
}

// refreshMargin is how much longer than its ApplyTimeout a refreshing read is
// waited for. The host records a read that ran out of time, but none whose
// caller went away. The API's own answer waits longer still. Tests shorten it.
var refreshMargin = 15 * time.Second

// Read runs a read action: a controller-side one on the controller engine
// (hostID empty), an agent one on hostID's agent once its module is usable.
// The agent ends a refreshing read within its ApplyTimeout; one that has not
// answered refreshMargin later is given up.
func (d *Dispatcher) Read(ctx context.Context, p core.Principal, hostID string, a core.ActionRef, input json.RawMessage) (json.RawMessage, error) {
	def, err := d.action(a, hostID)
	if err != nil {
		return nil, err
	}
	if err := d.available(ctx, hostID, def); err != nil {
		return nil, err
	}
	if def.Spec.Side == core.SideController {
		return d.cfg.Engine.Read(ctx, p, a, input)
	}
	c, err := d.agent(ctx, hostID, a.Name)
	if err != nil {
		return nil, err
	}
	if err := d.negotiate(hostID, def, input); err != nil {
		return nil, err
	}
	if !def.Spec.Refreshes {
		out, err := c.Read(ctx, p, a, input)
		d.recheckGone(ctx, hostID, a.Name, err)
		return out, err
	}
	wait := def.Spec.ApplyTimeout + refreshMargin
	cut, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	out, err := c.Read(cut, p, a, input)
	d.recheckGone(ctx, hostID, a.Name, err)
	return out, noAnswer(ctx, cut, err, hostID, wait)
}

// noAnswer returns err, with which a call to hostID ended. If it ended because
// cut, which gave the host the time wait, was over before ctx was, the error
// says so.
func noAnswer(ctx, cut context.Context, err error, hostID string, wait time.Duration) error {
	if err == nil || ctx.Err() != nil || !errors.Is(cut.Err(), context.DeadlineExceeded) {
		return err
	}
	return errcode.Wrap(errcode.DeadlineExceeded, err, "host "+hostID+" did not answer within "+wait.String())
}

// Resource reads a resource on hostID's agent once its module is usable.
func (d *Dispatcher) Resource(ctx context.Context, p core.Principal, hostID, name string) (json.RawMessage, error) {
	if _, ok := d.cfg.Registry.Resource(name); !ok {
		return nil, errcode.New(errcode.NotFound, fmt.Sprintf("no resource %s", name))
	}
	c, err := d.agent(ctx, hostID, name)
	if err != nil {
		return nil, err
	}
	out, err := c.Resource(ctx, p, name)
	d.recheckGone(ctx, hostID, name, err)
	return out, err
}

// Plan plans a mutating action where Read would run it, and records the
// plan's host and action in core_plan_index for Apply, together with what the
// action's Planned records of it. The input of an action with Guards gets the
// guard context, replacing any the caller sent.
func (d *Dispatcher) Plan(ctx context.Context, p core.Principal, hostID string, a core.ActionRef, input json.RawMessage, opts core.PlanOptions) (core.PlanView, error) {
	def, err := d.action(a, hostID)
	if err != nil {
		return core.PlanView{}, err
	}
	if err := d.available(ctx, hostID, def); err != nil {
		return core.PlanView{}, err
	}
	if len(def.Spec.Guards) > 0 {
		if input, err = withGuard(input, d.guardContext(ctx)); err != nil {
			return core.PlanView{}, err
		}
	}
	var v core.PlanView
	if def.Spec.Side == core.SideController {
		v, err = d.cfg.Engine.Plan(ctx, p, a, input, opts)
	} else {
		var c core.AgentClient
		if c, err = d.agent(ctx, hostID, a.Name); err == nil {
			if err = d.negotiate(hostID, def, input); err == nil {
				v, err = c.Plan(ctx, p, a, input, opts)
				d.recheckGone(ctx, hostID, a.Name, err)
			}
		}
	}
	if err != nil {
		return core.PlanView{}, err
	}
	if v.HostID != hostID || v.Action != a.Name || v.Version != a.Version {
		return core.PlanView{}, fmt.Errorf("dispatch: %s on %q answered with a plan for %s/v%d on %s",
			a, hostID, v.Action, v.Version, v.HostID)
	}
	var planned func(*sql.Tx) error
	if def.Spec.Planned != nil {
		planned = func(tx *sql.Tx) error { return def.Spec.Planned(ctx, tx, hostID, v.PlanID, input) }
	}
	if err := d.remember(ctx, hostID, a, v, "", planned); err != nil {
		return core.PlanView{}, err
	}
	return v, nil
}

// remember indexes a plan (register row 69, obligation 1), runs also, when it
// is not nil, in the same transaction, and deletes the unapplied plans whose
// retention has passed. repairs names the change a repair plan repairs; ""
// stores NULL.
func (d *Dispatcher) remember(ctx context.Context, hostID string, a core.ActionRef, v core.PlanView, repairs string, also func(*sql.Tx) error) error {
	// Not the plan's own expiry: a host answers that by its clock, or as it
	// likes, and must not decide how long the controller keeps its record.
	now := d.cfg.Clock.Now().UTC()
	err := d.cfg.DB.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			"DELETE FROM core_plan_index WHERE applied = 0 AND expires_at <= ?", now.Add(-PlanIndexRetention).Format(timeFormat)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			`INSERT INTO core_plan_index (plan_id, host_id, action, version, expires_at, repairs) VALUES (?, ?, ?, ?, ?, ?)`,
			v.PlanID, hostID, a.Name, a.Version, now.Add(lifecycle.PlanTTL).Format(timeFormat),
			sql.NullString{String: repairs, Valid: repairs != ""})
		if err != nil || also == nil {
			return err
		}
		return also(tx)
	})
	if err != nil {
		return fmt.Errorf("dispatch: index plan %s: %w", v.PlanID, err)
	}
	return nil
}
