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
	OldKeyPrefix         string
	Phase, Failure       string
	MadeNetwork          bool
	MadeVolume           bool
	ChangeID             string // of the deployment
	CreatedAt, UpdatedAt time.Time
}

const rowColumns = `domain, base_domain, subnet, address, image, container_id, relays, relays_from, api_key_ct, api_key_prefix,
	api_key_expires_at, old_key_prefix, phase, failure, made_network, made_volume, change_id, created_at, updated_at`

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
		&r.MadeNetwork, &r.MadeVolume, &r.ChangeID, &created, &updated)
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
		_, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO headscale_server (id, "+rowColumns+") VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
			r.Domain, r.BaseDomain, r.Subnet.String(), r.Address.String(), r.Image, r.ContainerID, string(relays), relaysFrom, r.APIKeyCT, r.APIKeyPrefix,
			timeText(r.APIKeyExpires), r.OldKeyPrefix, r.Phase, r.Failure, r.MadeNetwork, r.MadeVolume, r.ChangeID, timeText(r.CreatedAt), timeText(r.UpdatedAt))
		return err
	})
	if err != nil {
		return fmt.Errorf("headscale: record the server: %w", err)
	}
	return nil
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
