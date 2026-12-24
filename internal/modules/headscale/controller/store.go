package controller

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
)

// record is a row of headscale_servers: what the controller last read of a host.
type record struct {
	hostID string
	wire.Facts
	updateAvailable string
	keptDomain      string
	recorded        bool // this controller deployed or published the server
	relayDrift      []wire.Drift
	renewTriedAt    *time.Time
	renewErr        string // why that try gave the server no other API key, or left an older one there
	public          wire.Public
	checkedAt       time.Time // when the reading began that the row holds
	err             string    // why the host could not be read since
}

const (
	timeFormat = "2006-01-02T15:04:05.000000000Z"
	columns    = `host_id, domain, base_domain, address, proxy, phase, container, busy, healthy, server_key, version, update_available, key_state,
		key_expires_at, renew_tried_at, renew_error, nodes, nodes_online, cache_line, relays, relay_drift, kept_domain, recorded, public_state, public_detail,
		public_checked_at, checked_at, error`
)

func timeText(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.UTC().Format(timeFormat)
}

// moment is a stored time as it is read. One that cannot be read is none, so that a bad row of one host never keeps the
// others from being read, and the next good reading replaces it.
type moment struct{ to **time.Time }

func (m moment) Scan(v any) error {
	*m.to = nil
	s, _ := v.(string)
	if t, err := time.Parse(timeFormat, s); err == nil {
		*m.to = &t
	}
	return nil
}

// document is a value that is stored as JSON.
type document struct{ to any }

func (d document) Scan(v any) error {
	s, ok := v.(string)
	if !ok {
		return fmt.Errorf("a document stored as %T", v)
	}
	return json.Unmarshal([]byte(s), d.to)
}

func scanRecord(row interface{ Scan(...any) error }) (record, error) {
	r := record{Facts: wire.Facts{Deployed: true}}
	var checked *time.Time
	err := row.Scan(&r.hostID, &r.Domain, &r.BaseDomain, &r.Address, &r.Proxy, &r.Phase, &r.Container, &r.Busy, &r.Healthy, &r.ServerKey, &r.Version,
		&r.updateAvailable, &r.Key, moment{&r.KeyExpires}, moment{&r.renewTriedAt}, &r.renewErr, &r.Nodes, &r.NodesOnline, &r.CacheLine, document{&r.Relays},
		document{&r.relayDrift}, &r.keptDomain, &r.recorded, &r.public.State, &r.public.Detail, moment{&r.public.CheckedAt}, moment{&checked}, &r.err)
	if err != nil {
		return record{}, err
	}
	if checked != nil {
		r.checkedAt = *checked
	}
	if r.Domain == "" {
		r.Deployed = false
	} else {
		r.URL = "https://" + r.Domain
	}
	return r, nil
}

func loadRecords(ctx context.Context, q querier) (map[string]record, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+columns+` FROM headscale_servers`)
	if err != nil {
		return nil, fmt.Errorf("headscale: read what is known of the servers: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]record{}
	for rows.Next() {
		r, err := scanRecord(rows)
		if err != nil {
			return nil, fmt.Errorf("headscale: read what is known of the servers: %w", err)
		}
		out[r.hostID] = r
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("headscale: read what is known of the servers: %w", err)
	}
	return out, nil
}

func loadRecord(ctx context.Context, q querier, hostID string) (r record, had bool, err error) {
	r, err = scanRecord(q.QueryRowContext(ctx, `SELECT `+columns+` FROM headscale_servers WHERE host_id = ?`, hostID))
	if errors.Is(err, sql.ErrNoRows) {
		return record{}, false, nil
	} else if err != nil {
		return record{}, false, fmt.Errorf("headscale: read what is known of the server of host %s: %w", hostID, err)
	}
	return r, true, nil
}

// reading is what a look at a host found.
type reading struct {
	began    time.Time
	status   wire.Status
	drift    []wire.Drift // of the relays in the server's list
	driftErr error        // why they were not compared
	err      error        // why the host was not read
	public   *wire.Public // what the server's name leads to; nil when it was not checked
}

// keep stores a reading of a host. One that began later is not replaced, so that a slow look never puts older facts
// over newer ones. A host that was not read keeps what is known of it, and one with neither a server nor the data of one
// has no row.
func keep(ctx context.Context, env core.Env, hostID string, r reading) error {
	err := env.DB.Write(ctx, func(tx *sql.Tx) error {
		old, had, err := loadRecord(ctx, tx, hostID)
		if err != nil {
			return err
		}
		// A time ahead of the clock is from before the clock was set back, and would hold off every reading.
		if had && !r.began.After(old.checkedAt) && !old.checkedAt.After(env.Clock.Now()) {
			return nil
		}
		switch st := r.status; {
		case r.err != nil:
			_, err = tx.ExecContext(ctx, `UPDATE headscale_servers SET error = ? WHERE host_id = ?`, reason(r.err), hostID)
			return err
		case !st.Deployed && st.KeptData == nil:
			_, err = tx.ExecContext(ctx, `DELETE FROM headscale_servers WHERE host_id = ?`, hostID)
			return err
		}
		next := old
		if !had || old.Domain != r.status.Domain {
			next = record{hostID: hostID, public: wire.Public{State: wire.PublicUnknown}}
		}
		next.Facts, next.checkedAt, next.err = r.status.Facts, r.began, ""
		if r.driftErr == nil {
			next.relayDrift = r.drift
		}
		if next.Key == wire.KeyOK {
			next.renewErr = ""
		}
		next.updateAvailable, next.keptDomain = r.status.Update(), ""
		if r.status.KeptData != nil {
			next.keptDomain = r.status.KeptData.Domain
		}
		if r.public != nil {
			next.public = *r.public
		}
		if !next.recorded {
			if next.recorded, err = made(ctx, tx, hostID, next.Domain); err != nil {
				return err
			}
		}
		return save(ctx, tx, next)
	})
	if err != nil {
		return fmt.Errorf("headscale: store what host %s answered: %w", hostID, err)
	}
	return nil
}

// keepRenewal records when a host was last asked for another API key, and why it has none.
func keepRenewal(ctx context.Context, env core.Env, hostID string, at time.Time, why string) error {
	err := env.DB.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE headscale_servers SET renew_tried_at = ?, renew_error = ? WHERE host_id = ?`, timeText(&at), why, hostID)
		return err
	})
	if err != nil {
		return fmt.Errorf("headscale: store the renewal of the API key of host %s: %w", hostID, err)
	}
	return nil
}

// remember stores a server that a deployment has just made. So its name is taken and it stands in the list although the
// service has not read its host yet, and may not get to read it.
func remember(ctx context.Context, env core.Env, in wire.DeployInput, address string) error {
	err := env.DB.Write(ctx, func(tx *sql.Tx) error {
		r, had, err := loadRecord(ctx, tx, in.HostID)
		if err != nil {
			return err
		}
		// What the service read since the server was ready is more than is known here.
		if !had || r.Domain != in.Domain || r.Address != address || r.Phase != wire.PhaseReady {
			r = record{hostID: in.HostID, public: wire.Public{State: wire.PublicUnknown}, checkedAt: env.Clock.Now(), Facts: wire.Facts{Deployed: true,
				Phase: wire.PhaseReady, Domain: in.Domain, BaseDomain: in.BaseDomain, Address: address, Proxy: in.Proxy,
				Container: wire.ContainerRunning, Healthy: true, Key: wire.KeyUnknown}}
		}
		r.recorded = true
		return save(ctx, tx, r)
	})
	if err != nil {
		return fmt.Errorf("headscale: store the server that was deployed on host %s: %w", in.HostID, err)
	}
	return nil
}

// vouched reports whether this controller deployed or published the server of a name on a host. Nobody is sent to a name
// that only its host tells: one that was broken into could tell that of somebody else's server.
func vouched(ctx context.Context, q querier, hostID, domain string) (bool, error) {
	r, _, err := loadRecord(ctx, q, hostID)
	if err != nil || r.recorded && r.Domain == domain {
		return err == nil, err
	}
	return made(ctx, q, hostID, domain)
}

// made reports whether this controller's own history has a completed change that deployed or published a server of this
// name on the host.
func made(ctx context.Context, q querier, hostID, domain string) (found bool, err error) {
	err = q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM core_changes WHERE action IN (?, ?) AND state = ?
		AND json_extract(input_json, '$.hostId') = ? AND json_extract(output_json, '$.url') = ?)`,
		actionDeploy, ActionPublish, core.StateCompleted, hostID, "https://"+domain).Scan(&found)
	return found, err
}

func save(ctx context.Context, tx *sql.Tx, r record) error {
	relays, err := json.Marshal(present(r.Relays))
	if err != nil {
		return err
	}
	drift, err := json.Marshal(present(r.relayDrift))
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT OR REPLACE INTO headscale_servers (`+columns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.hostID, r.Domain, r.BaseDomain, r.Address, r.Proxy, r.Phase, r.Container, r.Busy, r.Healthy, r.ServerKey, r.Version,
		r.updateAvailable, r.Key, timeText(r.KeyExpires), timeText(r.renewTriedAt), r.renewErr, r.Nodes, r.NodesOnline, r.CacheLine, string(relays),
		string(drift), r.keptDomain, r.recorded, r.public.State, r.public.Detail, timeText(r.public.CheckedAt), timeText(&r.checkedAt), r.err)
	return err
}

// present is s, or an empty list for none, which reads as [] and not as null.
func present[T any](s []T) []T { return append([]T{}, s...) }

// view is r as the reads show it, but for whether its host is online.
func (r record) view(h host) wire.Server {
	v := wire.Server{HostID: h.id, Host: h.name, Off: h.off, Recorded: r.recorded, Facts: r.Facts, UpdateAvailable: r.updateAvailable,
		KeptDomain: r.keptDomain, RelayDrift: present(r.relayDrift), Public: r.public, Error: cmp.Or(r.err, r.renewErr)}
	v.Relays = present(r.Relays)
	if v.Public.State == "" {
		v.Public.State = wire.PublicUnknown
	}
	if !r.checkedAt.IsZero() {
		v.CheckedAt = &r.checkedAt
	}
	return v
}
