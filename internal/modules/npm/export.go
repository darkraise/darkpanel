package npm

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/store"
)

// ReservedFor returns the exposure whose proxy host is reserved for owner, the composite that published it, on the agent
// whose database db is, or "" when there is none.
func ReservedFor(ctx context.Context, db *store.DB, owner string) (exposure string, err error) {
	err = db.Read().QueryRowContext(ctx,
		"SELECT exposure FROM npm_reserved WHERE owner = ? AND kind = 'proxy_host' ORDER BY exposure LIMIT 1", owner).Scan(&exposure)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("npm: read the proxy host reserved for %s: %w", owner, err)
	}
	return exposure, nil
}

// PublicCheckSays is what npm.public.check does, for the plan of a composite that starts with it.
const PublicCheckSays = "checks that Nginx Proxy Manager on the host is known to be reachable from the internet"

// Public returns what npm.public.check answers for a host, for the composers of other modules: it refuses with
// npm.not_public where Nginx Proxy Manager is not deployed or not confirmed public.
func Public(ctx context.Context, env core.Env, hostID string) (PublicResult, error) {
	r, err := nm{}.publicCheckRead(ctx, env, PublicInput{HostID: hostID})
	return r.Value, err
}
