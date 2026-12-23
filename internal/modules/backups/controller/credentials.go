package controller

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/ext"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/platform"
)

// The answers of backups.destination.test.
const (
	ProbeReachable       = "reachable"
	ProbeUnauthorised    = "unauthorised"
	ProbeHostKeyMismatch = "host_key_mismatch"
	ProbeUnreachable     = "unreachable"
)

// ProbeTimeout is how long restic has to reach a destination that is tested:
// it retries an unreachable one for longer than a person waits.
const ProbeTimeout = 20 * time.Second

var (
	refProbe       = core.ActionRef{Name: moduleID + ".destination.probe", Version: 1}
	refCredentials = core.ActionRef{Name: moduleID + ".repo.credentials", Version: 1}
)

// credentialsPrincipal applies the credentials pushes.
var credentialsPrincipal = core.Principal{Actor: core.ActorBackupCredentials, Scope: core.ScopeAdmin}

// DestinationTestInput is the input of backups.destination.test/v1.
type DestinationTestInput struct {
	Destination string `json:"destination" jsonschema:"minLength=1" jsonschema_description:"The destination's id."`
	HostID      string `json:"hostId" jsonschema:"minLength=1" jsonschema_description:"The host restic reaches the destination from."`
}

// ProbeResult is the answer of backups.destination.test/v1 and of the
// agent's probe behind it.
type ProbeResult struct {
	Result string `json:"result" jsonschema:"enum=reachable,enum=unauthorised,enum=host_key_mismatch,enum=unreachable" jsonschema_description:"reachable | unauthorised | host_key_mismatch | unreachable."`
	Detail string `json:"detail,omitempty" jsonschema_description:"restic's message when the destination is not reachable, at most 300 bytes."`
}

func credentialsActions() []core.ActionDef {
	return []core.ActionDef{
		core.DefineRead[DestinationTestInput, ProbeResult](core.ActionSpec{
			Name: moduleID + ".destination.test", Version: 1, Side: core.SideController, MinScope: core.ScopeAdmin,
			HostData: core.HostDataFleet,
			// A host's first test is what downloads restic there.
			AnswerTimeout: platform.ToolDownloadTimeout + ProbeTimeout,
			Summary:       "Check from a host that restic reaches a backup destination; the host is given its credentials for that, and nothing changes.",
		}, destinationTest{}),
	}
}

type destinationTest struct{}

func (destinationTest) Read(ctx context.Context, env core.Env, in DestinationTestInput) (ProbeResult, error) {
	if err := fleetAdmin(env.Principal); err != nil {
		return ProbeResult{}, err
	}
	if in.HostID == "" {
		return ProbeResult{}, invalid("/hostId", "is required")
	}
	r, err := load(ctx, env.DB.Read(), in.Destination)
	if err != nil {
		return ProbeResult{}, err
	}
	secret, err := destinationSecret(env.Sealer, r)
	if err != nil {
		return ProbeResult{}, err
	}
	// Asked once the secret is read, as a setup asks.
	by, err := givenUp(ctx, env.DB.Read(), in.HostID, r.ID)
	if err != nil {
		return ProbeResult{}, err
	}
	gone, err := undone(ctx, env.DB.Read(), in.HostID, r.ID)
	if err != nil {
		return ProbeResult{}, err
	}
	if by != "" || gone {
		return ProbeResult{}, errcode.New(errcode.BackupsWithheld, "the host is sent no credentials of destination "+r.Name+
			", since its repository there was given up, and a test would give it the current ones; test from another host")
	}
	d, err := dispatcher()
	if err != nil {
		return ProbeResult{}, err
	}
	probe, err := json.Marshal(map[string]any{"target": r.target(), "secret": secret})
	if err != nil {
		return ProbeResult{}, fmt.Errorf("backups: encode the probe: %w", err)
	}
	raw, err := d.ReadInternal(ctx, env.Principal, in.HostID, refProbe, probe)
	if err != nil {
		return ProbeResult{}, err
	}
	var out ProbeResult
	if err := json.Unmarshal(raw, &out); err != nil {
		return ProbeResult{}, fmt.Errorf("backups: decode the probe answer: %w", err)
	}
	return out, nil
}

// pushSignal wakes the credentials pusher after a destination's
// credentials version rose.
var pushSignal = make(chan struct{}, 1)

func credentialsChanged() {
	select {
	case pushSignal <- struct{}{}:
	default:
	}
}

// pushTimeout bounds one host's credentials push, so a host that does not
// answer holds back the others only that long. An apply answers within
// lifecycle.SyncAnswer, 50 s. Tests shorten it.
var pushTimeout = time.Minute

// pusher is the service backups.credentials: woken after a destination
// update or its undo, it pushes the new credentials to every host behind;
// an offline host stays behind until PushCredentials reaches it.
type pusher struct{ deps ext.Deps }

func (p pusher) run(ctx context.Context) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-pushSignal:
			hosts, err := hostsBehind(ctx, p.deps.DB)
			if err != nil {
				p.deps.Log.Error("backups: read the hosts behind on credentials", "error", err)
				continue
			}
			for _, h := range hosts {
				err := PushCredentials(ctx, p.deps, h)
				switch {
				case err == nil, errcode.From(err).Code == errcode.HostOffline:
				default:
					p.deps.Log.Warn("backups: push credentials", "host", h, "error", err)
				}
			}
		}
	}
}

// pushDue is the SQL condition that the host of p is sent the credentials of
// destination d: it has its repository there, an admin's setup of it stands,
// not only by the word of a backup, and its credentials are older. user.newer
// says when they are not, which after a restore only the host's list tells.
const pushDue = stands + ` AND p.from_backup = 0 AND p.state = 'attached'
	AND p.pushed_version < d.credentials_version AND p.host_version <= d.credentials_version
	AND (d.restored_version = 0 OR p.host_version BETWEEN 1 AND max(d.restored_version, p.offered_version))`

// hostsBehind are the hosts to send newer credentials of a destination.
func hostsBehind(ctx context.Context, db *store.DB) ([]string, error) {
	rows, err := db.Read().QueryContext(ctx, `SELECT DISTINCT p.host_id FROM backups_repo_passwords p
		JOIN backups_destinations d ON d.id = p.destination_id WHERE `+pushDue+` ORDER BY 1`)
	if err != nil {
		return nil, fmt.Errorf("backups: read the hosts behind on credentials: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			return nil, fmt.Errorf("backups: read the hosts behind on credentials: %w", err)
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// PushCredentials applies backups.repo.credentials on host hostID, as
// system:backup-credentials, for every destination whose credentials the
// host holds an older version of, and records the version each push
// delivered. An offline host answers host.offline and stays behind, and so
// does one that has not answered every push within pushTimeout.
func PushCredentials(ctx context.Context, deps ext.Deps, hostID string) error {
	ctx, cancel := context.WithTimeout(ctx, pushTimeout)
	defer cancel()
	dests, err := behindOn(ctx, deps.DB, hostID)
	if err != nil {
		return err
	}
	var errs []error
	for _, id := range dests {
		err := pushOne(ctx, deps, hostID, id)
		if errcode.From(err).Code == errcode.HostOffline {
			return err
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// behindOn are the destinations whose newer credentials hostID is to be sent.
func behindOn(ctx context.Context, db *store.DB, hostID string) ([]string, error) {
	rows, err := db.Read().QueryContext(ctx, `SELECT p.destination_id FROM backups_repo_passwords p
		JOIN backups_destinations d ON d.id = p.destination_id WHERE p.host_id = ? AND `+pushDue+` ORDER BY 1`, hostID)
	if err != nil {
		return nil, fmt.Errorf("backups: read the credentials %s is behind on: %w", hostID, err)
	}
	defer func() { _ = rows.Close() }()
	var dests []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("backups: read the credentials %s is behind on: %w", hostID, err)
		}
		dests = append(dests, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("backups: read the credentials %s is behind on: %w", hostID, err)
	}
	return dests, nil
}

func pushOne(ctx context.Context, deps ext.Deps, hostID, destID string) error {
	r, err := load(ctx, deps.DB.Read(), destID)
	if err != nil {
		return err
	}
	secret, err := destinationSecret(deps.Sealer, r)
	if err != nil {
		return err
	}
	// Asked once the secret is read: whoever gave the repository up before the
	// secret was changed is not sent it, however long the pushes before took.
	if due, err := behindOn(ctx, deps.DB, hostID); err != nil || !slices.Contains(due, destID) {
		return err
	}
	in, err := json.Marshal(map[string]any{"destination": r.ID, "target": r.target(), "credentialsVersion": r.Version,
		"secret": secret})
	if err != nil {
		return fmt.Errorf("backups: encode the credentials push: %w", err)
	}
	// A host that forgot the repository holds no copy of the credentials,
	// so it is not behind; a later re-attach sends the current version.
	pv, err := deps.Dispatch.Plan(ctx, credentialsPrincipal, hostID, refCredentials, in, core.PlanOptions{})
	switch {
	case errcode.From(err).Code == errcode.NotFound:
	case err != nil:
		return err
	default:
		// Noted first: when the answer is lost, only this tells later that the
		// version the host lists came from here.
		if err := noteVersion(ctx, deps.DB, offered, hostID, r); err != nil {
			return err
		}
		cv, err := deps.Dispatch.Apply(ctx, credentialsPrincipal, hostID, refCredentials, pv.PlanID, core.ApplyOptions{})
		if err != nil {
			return err
		}
		if cv.State != core.StateCompleted {
			return fmt.Errorf("backups: the credentials push %s to %s ended %s", cv.ID, hostID, cv.State)
		}
	}
	return noteVersion(ctx, deps.DB, arrived, hostID, r)
}

// What the controller records of a version on its way to a host.
const (
	offered = `UPDATE backups_repo_passwords SET offered_version = max(offered_version, ?) WHERE host_id = ? AND destination_id = ?`
	arrived = `UPDATE backups_repo_passwords SET pushed_version = max(pushed_version, ?) WHERE host_id = ? AND destination_id = ?`
)

// noteVersion records r's credentials version as offered to hostID, or arrived.
func noteVersion(ctx context.Context, db *store.DB, what, hostID string, r row) error {
	return db.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, what, r.Version, hostID, r.ID); err != nil {
			return fmt.Errorf("backups: record the credentials version of %s: %w", hostID, err)
		}
		return nil
	})
}

// Services are the backups controller services and set the dispatcher the
// repository actions and the destination test use.
func Services(deps ext.Deps) []ext.Service {
	UseDispatcher(deps.Dispatch)
	if deps.Log == nil {
		deps.Log = slog.New(slog.DiscardHandler)
	}
	return []ext.Service{
		{Name: moduleID + ".credentials", Run: pusher{deps: deps}.run},
		{Name: moduleID + ".watch", Run: newWatcher(deps).run},
	}
}
