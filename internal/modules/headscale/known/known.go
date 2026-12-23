// Package known tells the controller's other modules which Headscale servers the fleet runs. It imports no other module.
package known

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"

	"github.com/darkraise/darkpanel/internal/core/store"
)

// Container is the name of a server's container and of its Docker network.
const Container = "darkpanel-headscale"

// Networks are the ranges that a server's Docker network is taken from.
var Networks = []netip.Prefix{netip.MustParsePrefix("172.31.254.0/24"), netip.MustParsePrefix("192.168.254.0/24")}

// Server is a Headscale server as the controller last read it from its host.
type Server struct {
	HostID  string
	Host    string     // the name of the host
	Domain  string     // its public name
	Address netip.Addr // where it listens in a Docker network of its host, at port 8080; not valid when the host names one outside of Networks
	Relays  []string   // the ids of the hosts whose DERP servers its devices use
}

// Servers lists the servers of the fleet by host id, those on hosts that are offline or revoked included.
func Servers(ctx context.Context, db *store.DB) ([]Server, error) {
	rows, err := db.Read().QueryContext(ctx, `SELECT s.host_id, h.name, s.domain, s.address, s.relays FROM headscale_servers s
		JOIN core_hosts h ON h.id = s.host_id WHERE s.domain <> '' ORDER BY s.host_id`)
	if err != nil {
		return nil, fmt.Errorf("headscale: read the servers: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Server
	for rows.Next() {
		var s Server
		var address, list string
		if err := rows.Scan(&s.HostID, &s.Host, &s.Domain, &address, &list); err != nil {
			return nil, fmt.Errorf("headscale: read the servers: %w", err)
		}
		if a, err := netip.ParseAddr(address); err == nil && slices.ContainsFunc(Networks, func(n netip.Prefix) bool { return n.Contains(a) }) {
			s.Address = a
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
