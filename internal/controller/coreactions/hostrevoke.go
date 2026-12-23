package coreactions

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/darkraise/darkpanel/internal/controller/fleet"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

func (m module) hostRevokeActions() []core.ActionDef {
	return []core.ActionDef{
		core.DefineMutating[core.HostIDInput, core.Host](core.ActionSpec{
			Name: "core.host.revoke", Version: 1, Class: core.ClassIrreversible, Side: core.SideController,
			Summary: "Revoke a host's agent certificates and enrollment token and close its live session; the confirmation phrase is the host name.",
		}, hostRevoke{m}),
		core.DefineMutating[core.HostIDInput, core.Host](core.ActionSpec{
			Name: "core.host.delete", Version: 1, Class: core.ClassIrreversible, Side: core.SideController,
			Summary: "Delete a pending or revoked host other than the local one; the confirmation phrase is the host name.",
		}, hostDelete{m}),
	}
}

// HostReferrer says, one line each, what the revocation or the deletion of
// host hostID means for a module's rows, such as "monitor shop stays and
// belongs to no host". A module that stores host ids registers one with
// RegisterHostReferrer.
type HostReferrer func(ctx context.Context, q GroupQuerier, hostID string, deleted bool) ([]string, error)

var hostReferrers referrers[HostReferrer]

// RegisterHostReferrer adds r under id, replacing any referrer with that id,
// and returns a function that removes it.
func RegisterHostReferrer(id string, r HostReferrer) (remove func()) {
	return hostReferrers.register(id, r)
}

// RestoreReferrer says, a sentence or two each, what somebody has to look at in
// a module after a backup of the time at was restored: what its hosts did since
// is unknown to the controller now. A module that keeps something on the hosts
// registers one with RegisterRestoreReferrer.
type RestoreReferrer func(ctx context.Context, q GroupQuerier, at time.Time) ([]string, error)

var restoreReferrers referrers[RestoreReferrer]

// RegisterRestoreReferrer adds r under id, replacing any referrer with that id,
// and returns a function that removes it.
func RegisterRestoreReferrer(id string, r RestoreReferrer) (remove func()) {
	return restoreReferrers.register(id, r)
}

// RestoreReferences returns what every registered referrer says of the restore
// of a backup of the time at, in referrer id order.
func RestoreReferences(ctx context.Context, q GroupQuerier, at time.Time) ([]string, error) {
	return restoreReferrers.collect("restore", func(r RestoreReferrer) ([]string, error) { return r(ctx, q, at) })
}

// hostReferences returns what every registered referrer says about hostID,
// in referrer id order, and the same as lines of a plan.
func hostReferences(ctx context.Context, q GroupQuerier, hostID string, deleted bool) (texts []string, lines []core.DiffLine, err error) {
	texts, err = hostReferrers.collect("host", func(r HostReferrer) ([]string, error) { return r(ctx, q, hostID, deleted) })
	for _, t := range texts {
		lines = append(lines, core.DiffLine{Op: " ", Text: t})
	}
	return texts, lines, err
}

// hostRecord is the part of a core_hosts row the host state rules read.
type hostRecord struct {
	name  string
	state string
	local bool
}

// readHost returns hostID's record, or not_found.
func readHost(ctx context.Context, q querier, hostID string) (hostRecord, error) {
	var r hostRecord
	err := q.QueryRowContext(ctx, `SELECT name, state, is_local FROM core_hosts WHERE id = ?`, hostID).
		Scan(&r.name, &r.state, &r.local)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return hostRecord{}, errcode.New(errcode.NotFound, fmt.Sprintf("no host %s", hostID))
	case err != nil:
		return hostRecord{}, fmt.Errorf("coreactions: read host: %w", err)
	}
	return r, nil
}

// hostView returns hostID as core.host.list shows it to a caller below admin,
// or not_found. It becomes the output of a change, which such callers may read.
func (m module) hostView(ctx context.Context, env core.Env, hostID string) (core.Host, error) {
	h, err := m.host(ctx, env, hostID)
	h.ControllerAddress = nil
	return h, err
}

// disconnect closes hostID's live session once its revocation or deletion
// has committed, so the agent's next dial meets the new state.
func (m module) disconnect(hostID string) {
	if m.d.Sessions != nil {
		m.d.Sessions.Disconnect(hostID)
	}
}

type hostRevoke struct{ m module }

func (h hostRevoke) Plan(ctx context.Context, env core.Env, in core.HostIDInput) (core.PlanOutcome, error) {
	r, err := readHost(ctx, env.DB.Read(), in.HostID)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	subject := fmt.Sprintf("host %s (%s)", r.name, in.HostID)
	diff := []core.DiffLine{
		{Op: "-", Text: subject + ": " + r.state},
		{Op: "+", Text: subject + ": revoked; its certificates and enrollment token are revoked and its live session closes"},
	}
	if r.state == core.HostRevoked {
		diff = []core.DiffLine{{Op: " ", Text: subject + ": already revoked; any live session closes"}}
	}
	diff = append(diff, core.DiffLine{Op: " ", Text: "core.host.token issues the host a new enrollment token"})
	// The state hash leaves these lines out: a revocation must not wait
	// because somebody edits what they name.
	_, lines, err := hostReferences(ctx, env.DB.Read(), in.HostID, false)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	return core.PlanOutcome{
		Diff: append(diff, lines...), Guards: []core.Guard{},
		StateHash:    stateHash(in.HostID, r.state),
		Confirmation: r.name,
	}, nil
}

func (h hostRevoke) Apply(ctx context.Context, env core.Env, in core.HostIDInput) (core.Host, error) {
	err := env.DB.Write(ctx, func(tx *sql.Tx) error {
		return fleet.RevokeHost(ctx, tx, in.HostID, env.Clock.Now())
	})
	if err != nil {
		return core.Host{}, err
	}
	h.m.disconnect(in.HostID)
	return h.m.hostView(ctx, env, in.HostID)
}

func (h hostRevoke) Verify(ctx context.Context, env core.Env, in core.HostIDInput, _ core.Host) error {
	r, err := readHost(ctx, env.DB.Read(), in.HostID)
	if err != nil {
		return err
	}
	if r.state != core.HostRevoked {
		return fmt.Errorf("coreactions: host %s is %s, want revoked", in.HostID, r.state)
	}
	return nil
}

type hostDelete struct{ m module }

// deletable refuses the local host, which the controller always manages,
// and an enrolled host, whose agent still holds valid credentials.
func deletable(r hostRecord) (local, enrolled core.Guard) {
	local = core.Guard{ID: "not-local", OK: !r.local, Message: r.name + " is not the local host"}
	if r.local {
		local.Message = r.name + " is the local host, which the controller always manages"
	}
	enrolled = core.Guard{ID: "not-enrolled", OK: r.state != core.HostEnrolled, Message: r.name + " is " + r.state}
	if r.state == core.HostEnrolled {
		enrolled.Message = r.name + " is enrolled; revoke it first"
	}
	return local, enrolled
}

func (h hostDelete) Plan(ctx context.Context, env core.Env, in core.HostIDInput) (core.PlanOutcome, error) {
	r, err := readHost(ctx, env.DB.Read(), in.HostID)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	texts, lines, err := hostReferences(ctx, env.DB.Read(), in.HostID, true)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	local, enrolled := deletable(r)
	return core.PlanOutcome{
		Diff: append([]core.DiffLine{
			{Op: "-", Text: fmt.Sprintf("host %s (%s, %s), with its certificates, enrollment token, module state and update policy",
				r.name, in.HostID, r.state)},
			{Op: "-", Text: "the use of any backup repository password the controller holds for it: a new record of the same name cannot use one, " +
				"so without their recovery kits its backups cannot be opened"},
			{Op: " ", Text: "its audit entries are kept"},
		}, lines...),
		Guards:       []core.Guard{local, enrolled},
		StateHash:    stateHash(append([]string{in.HostID, r.state, strconv.FormatBool(r.local)}, texts...)...),
		Confirmation: r.name,
	}, nil
}

func (h hostDelete) Apply(ctx context.Context, env core.Env, in core.HostIDInput) (core.Host, error) {
	view, err := h.m.hostView(ctx, env, in.HostID)
	if err != nil {
		return core.Host{}, err
	}
	err = env.DB.Write(ctx, func(tx *sql.Tx) error {
		r, err := readHost(ctx, tx, in.HostID)
		if err != nil {
			return err
		}
		if local, enrolled := deletable(r); !local.OK || !enrolled.OK {
			return errcode.New(errcode.PlanStateChanged, fmt.Sprintf("host %s changed since the plan; plan again", in.HostID))
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM core_hosts WHERE id = ?`, in.HostID)
		return err
	})
	var coded *errcode.Error
	switch {
	case errors.As(err, &coded):
		return core.Host{}, err
	case err != nil:
		return core.Host{}, fmt.Errorf("coreactions: delete host: %w", err)
	}
	h.m.disconnect(in.HostID)
	view.Online = false
	return view, nil
}

func (h hostDelete) Verify(ctx context.Context, env core.Env, in core.HostIDInput, _ core.Host) error {
	_, err := readHost(ctx, env.DB.Read(), in.HostID)
	var coded *errcode.Error
	switch {
	case errors.As(err, &coded) && coded.Code == errcode.NotFound:
		return nil
	case err != nil:
		return err
	}
	return fmt.Errorf("coreactions: host %s still exists", in.HostID)
}
