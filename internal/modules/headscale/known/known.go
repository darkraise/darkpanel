// Package known tells the controller's other modules which Headscale servers the fleet runs. It imports no other module.
package known

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/darkraise/darkpanel/internal/core/store"
)

// Container is the name of a server's container and of its Docker network.
const Container = "darkpanel-headscale"

// Server is a Headscale server as the controller last read it from its host.
type Server struct {
	HostID  string
	Domain  string   // its public name
	Address string   // where it listens in a Docker network of its host, at port 8080
	Relays  []string // the ids of the hosts whose DERP servers its devices use
}

// Servers lists the servers of the fleet by host id, those on hosts that are offline or revoked included.
func Servers(ctx context.Context, db *store.DB) ([]Server, error) {
	rows, err := db.Read().QueryContext(ctx, `SELECT host_id, domain, address, relays FROM headscale_servers WHERE domain <> '' ORDER BY host_id`)
	if err != nil {
		return nil, fmt.Errorf("headscale: read the servers: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Server
	for rows.Next() {
		var s Server
		var list string
		if err := rows.Scan(&s.HostID, &s.Domain, &s.Address, &list); err != nil {
			return nil, fmt.Errorf("headscale: read the servers: %w", err)
		}
		var relays []struct{ HostID string }
		if err := json.Unmarshal([]byte(list), &relays); err != nil {
			return nil, fmt.Errorf("headscale: read the relays of %s: %w", s.Domain, err)
		}
		for _, r := range relays {
			s.Relays = append(s.Relays, r.HostID)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("headscale: read the servers: %w", err)
	}
	return out, nil
}
