package headscale

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"time"

	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
)

//go:embed migrations
var migrationsFS embed.FS

func agentMigrations() fs.FS { return migrationsOf("agent") }

func controllerMigrations() fs.FS { return migrationsOf("controller") }

func migrationsOf(side string) fs.FS {
	sub, err := fs.Sub(migrationsFS, "migrations/"+side)
	if err != nil {
		// fs.Sub fails only for an invalid path, and this one is a constant.
		panic(err)
	}
	return sub
}

const timeFormat = "2006-01-02T15:04:05.000000000Z"

func timeText(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(timeFormat)
}

func readTime(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	return time.Parse(timeFormat, s)
}

// row is the headscale_server row: the server of this host.
type row struct {
	Domain, BaseDomain   string
	Subnet               netip.Prefix // of its Docker network
	Address              netip.Addr   // of the server in that network
	Image, ContainerID   string
	Relays               []wire.Relay
	RelaysFrom           time.Time // when Tailscale's relay list was read; zero when its relays are off
	APIKeyCT             []byte    // sealed with keyAD
	APIKeyPrefix         string
	APIKeyExpires        time.Time
	OldKeyPrefix         string // of the key before, or everyOther, while that is to be deleted
	Phase, Failure       string
	MadeNetwork          bool
	MadeVolume           bool
	FoundRan             bool   // whether the container ran that the deployment takes away
	ChangeID             string // of the deployment
	CreatedAt, UpdatedAt time.Time
}

const rowColumns = `domain, base_domain, subnet, address, image, container_id, relays, relays_from, api_key_ct, api_key_prefix,
	api_key_expires_at, old_key_prefix, phase, failure, made_network, made_volume, found_ran, change_id, created_at, updated_at`

// loadRow returns the server of this host, nil when it has none.
func loadRow(ctx context.Context, db *store.DB) (*row, error) {
	var (
		r                            row
		subnet, address, relays      string
		relaysFrom                   sql.NullString
		keyExpires, created, updated string
	)
	err := db.Read().QueryRowContext(ctx, "SELECT "+rowColumns+" FROM headscale_server WHERE id = 1").Scan(&r.Domain, &r.BaseDomain, &subnet, &address,
		&r.Image, &r.ContainerID, &relays, &relaysFrom, &r.APIKeyCT, &r.APIKeyPrefix, &keyExpires, &r.OldKeyPrefix, &r.Phase, &r.Failure,
		&r.MadeNetwork, &r.MadeVolume, &r.FoundRan, &r.ChangeID, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err == nil {
		var errs [7]error
		r.Subnet, errs[0] = netip.ParsePrefix(subnet)
		r.Address, errs[1] = netip.ParseAddr(address)
		errs[2] = json.Unmarshal([]byte(relays), &r.Relays)
		r.RelaysFrom, errs[3] = readTime(relaysFrom.String)
		r.APIKeyExpires, errs[4] = readTime(keyExpires)
		r.CreatedAt, errs[5] = readTime(created)
		r.UpdatedAt, errs[6] = readTime(updated)
		err = errors.Join(errs[:]...)
	}
	if err != nil {
		return nil, fmt.Errorf("headscale: read the server's record: %w", err)
	}
	return &r, nil
}

// saveRow records r as the server of this host, as of now.
func saveRow(ctx context.Context, db *store.DB, now time.Time, r *row) error {
	r.UpdatedAt = now
	if r.Relays == nil {
		r.Relays = []wire.Relay{}
	}
	relays, err := json.Marshal(r.Relays)
	if err != nil {
		return fmt.Errorf("headscale: encode the relays: %w", err)
	}
	relaysFrom := sql.NullString{String: timeText(r.RelaysFrom), Valid: !r.RelaysFrom.IsZero()}
	err = db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO headscale_server (id, "+rowColumns+") VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
			r.Domain, r.BaseDomain, r.Subnet.String(), r.Address.String(), r.Image, r.ContainerID, string(relays), relaysFrom, r.APIKeyCT, r.APIKeyPrefix,
			timeText(r.APIKeyExpires), r.OldKeyPrefix, r.Phase, r.Failure, r.MadeNetwork, r.MadeVolume, r.FoundRan, r.ChangeID, timeText(r.CreatedAt), timeText(r.UpdatedAt))
		return err
	})
	if err != nil {
		return fmt.Errorf("headscale: record the server: %w", err)
	}
	return nil
}

// A renewal of the API key runs beside a change of the container. Each of them records its own columns alone, so that
// neither takes back what the other wrote meanwhile.

// saveServer records what r says of the container, its configuration and its phase.
func saveServer(ctx context.Context, db *store.DB, now time.Time, r *row) error {
	return db.Write(ctx, func(tx *sql.Tx) error { return setServer(ctx, tx, now, r) })
}

func setServer(ctx context.Context, tx *sql.Tx, now time.Time, r *row) error {
	relays, err := json.Marshal(append([]wire.Relay{}, r.Relays...))
	if err != nil {
		return fmt.Errorf("headscale: encode the relays: %w", err)
	}
	r.UpdatedAt = now
	if _, err := tx.ExecContext(ctx, "UPDATE headscale_server SET image = ?, container_id = ?, relays = ?, relays_from = ?, phase = ?, failure = ?, updated_at = ? WHERE id = 1",
		r.Image, r.ContainerID, string(relays), sql.NullString{String: timeText(r.RelaysFrom), Valid: !r.RelaysFrom.IsZero()}, r.Phase, r.Failure, timeText(now)); err != nil {
		return fmt.Errorf("headscale: record the server: %w", err)
	}
	return nil
}

// saveKey records the API key of r.
func saveKey(ctx context.Context, db *store.DB, now time.Time, r *row) error {
	err := db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE headscale_server SET api_key_ct = ?, api_key_prefix = ?, api_key_expires_at = ?, old_key_prefix = ?, updated_at = ? WHERE id = 1",
			r.APIKeyCT, r.APIKeyPrefix, timeText(r.APIKeyExpires), r.OldKeyPrefix, timeText(now))
		return err
	})
	if err != nil {
		return fmt.Errorf("headscale: record the API key: %w", err)
	}
	return nil
}

// saveFailure records why a change of the server failed, "" once somebody was told.
func saveFailure(ctx context.Context, db *store.DB, text string) error {
	err := db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE headscale_server SET failure = ? WHERE id = 1", text)
		return err
	})
	if err != nil {
		return fmt.Errorf("headscale: record why a change of the server failed: %w", err)
	}
	return nil
}

// publicRelays is the file with Tailscale's relays, and when its list was read.
type publicRelays struct {
	Text string    `json:"text"`
	From time.Time `json:"from"`
}

// keepReplaced records what a change replaces, for its way back. An effect of the journal cannot hold it: what is sealed
// there is erased when the change fails, and also some minutes after a later change, which can be undone itself.
func keepReplaced(ctx context.Context, db *store.DB, changeID, content string) error {
	err := db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO headscale_replaced (change_id, content) VALUES (?, ?)", changeID, content)
		return err
	})
	if err != nil {
		return fmt.Errorf("headscale: record what the change replaces: %w", err)
	}
	return nil
}

// replacedBy returns what a change replaced.
func replacedBy(ctx context.Context, db *store.DB, changeID string) (content string, err error) {
	if err = db.Read().QueryRowContext(ctx, "SELECT content FROM headscale_replaced WHERE change_id = ?", changeID).Scan(&content); err != nil {
		err = fmt.Errorf("headscale: read what the change replaced: %w", err)
	}
	return content, err
}

// keepRelays is keepReplaced for a change of the relays.
func keepRelays(ctx context.Context, db *store.DB, changeID string, l publicRelays) error {
	text, err := json.Marshal(l)
	if err != nil {
		return fmt.Errorf("headscale: encode the relay list: %w", err)
	}
	return keepReplaced(ctx, db, changeID, string(text))
}

// relaysBefore returns what a change of the relays replaced.
func relaysBefore(ctx context.Context, db *store.DB, changeID string) (l publicRelays, err error) {
	text, err := replacedBy(ctx, db, changeID)
	if err == nil {
		err = json.Unmarshal([]byte(text), &l)
	}
	return l, err
}

// How far an update has got. Each phase is recorded before what it covers is done, but copied, which says that the copy
// of the data is whole.
const (
	updateRecorded   = "recorded"
	updateStopped    = "stopped"
	updateCopied     = "copied"
	updateStarting   = "starting"
	updateDone       = "done"
	updateRolledBack = "rolled_back"
	updateFailed     = "failed" // the release before did not come back either
)

// update is a row of headscale_updates: the update that a change makes.
type update struct {
	changeID, from, to string // the images
	copy, sum          string // the file with the data from before and its SHA-256, "" until it is whole
	nodes, users       int    // that the server knew before, those apart that go by themselves
	phase              string
}

const updateColumns = `change_id, from_image, to_image, copy, sha256, nodes, users, phase`

// loadUpdate returns the update of a change, nil when that has not begun one.
func loadUpdate(ctx context.Context, db *store.DB, changeID string) (*update, error) {
	var u update
	err := db.Read().QueryRowContext(ctx, "SELECT "+updateColumns+" FROM headscale_updates WHERE change_id = ?", changeID).Scan(
		&u.changeID, &u.from, &u.to, &u.copy, &u.sum, &u.nodes, &u.users, &u.phase)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("headscale: read the update: %w", err)
	}
	return &u, nil
}

// saveUpdate records how far u has got, together with the server r when that changes with it.
func saveUpdate(ctx context.Context, db *store.DB, now time.Time, u *update, r *row) error {
	return db.Write(ctx, func(tx *sql.Tx) error {
		if r != nil {
			if err := setServer(ctx, tx, now, r); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO headscale_updates ("+updateColumns+", updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)",
			u.changeID, u.from, u.to, u.copy, u.sum, u.nodes, u.users, u.phase, timeText(now)); err != nil {
			return fmt.Errorf("headscale: record the update: %w", err)
		}
		return nil
	})
}

// forget deletes what this host knows of its server, the sealed key included.
func forget(ctx context.Context, db *store.DB) error {
	err := db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "DELETE FROM headscale_server; DELETE FROM headscale_updates")
		return err
	})
	if err != nil {
		return fmt.Errorf("headscale: delete the server's record: %w", err)
	}
	return nil
}
