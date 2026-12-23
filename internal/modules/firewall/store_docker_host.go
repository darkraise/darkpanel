package firewall

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/darkraise/darkpanel/internal/core/store"
)

// dockerHost is what Darkpanel changed for Docker outside its own files, the
// one firewall_docker_host row.
type dockerHost struct {
	Pinned       bool   // the line in daemon.json that keeps Docker on iptables is Darkpanel's
	PinCreated   bool   // and Darkpanel made the file for it
	RoutedBefore string // routedAllow when the integration changed UFW's default for routed traffic from that
}

// readDockerHost returns the row, the zero value without one.
func readDockerHost(ctx context.Context, db *store.DB) (dockerHost, error) {
	var h dockerHost
	err := db.Read().QueryRowContext(ctx, "SELECT pinned, pin_created, routed_before FROM firewall_docker_host WHERE id = 1").
		Scan(&h.Pinned, &h.PinCreated, &h.RoutedBefore)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return dockerHost{}, fmt.Errorf("firewall: read what was changed for Docker: %w", err)
	}
	return h, nil
}

// writeRoutedBefore stores RoutedBefore alone on tx.
func writeRoutedBefore(ctx context.Context, tx *sql.Tx, was string) error {
	_, err := tx.ExecContext(ctx,
		`INSERT INTO firewall_docker_host (id, routed_before) VALUES (1, ?)
		 ON CONFLICT (id) DO UPDATE SET routed_before = excluded.routed_before`, was)
	if err == nil {
		_, err = tx.ExecContext(ctx, "DELETE FROM firewall_docker_host WHERE pinned = 0 AND pin_created = 0 AND routed_before = ''")
	}
	if err != nil {
		return fmt.Errorf("firewall: store UFW's former default for routed traffic: %w", err)
	}
	return nil
}

// writeDockerHost stores h, for which the zero value has no row.
func writeDockerHost(ctx context.Context, db *store.DB, h dockerHost) error {
	err := db.Write(ctx, func(tx *sql.Tx) error {
		if h == (dockerHost{}) {
			_, err := tx.ExecContext(ctx, "DELETE FROM firewall_docker_host")
			return err
		}
		_, err := tx.ExecContext(ctx,
			`INSERT INTO firewall_docker_host (id, pinned, pin_created, routed_before) VALUES (1, ?, ?, ?)
			 ON CONFLICT (id) DO UPDATE SET pinned = excluded.pinned, pin_created = excluded.pin_created, routed_before = excluded.routed_before`,
			h.Pinned, h.PinCreated, h.RoutedBefore)
		return err
	})
	if err != nil {
		return fmt.Errorf("firewall: store what was changed for Docker: %w", err)
	}
	return nil
}
