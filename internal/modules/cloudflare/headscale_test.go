package cloudflare

import (
	"context"
	"database/sql"
	"net/netip"
	"testing"

	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// Whether the server's container is named or its address, no hostname of a tunnel leads to a Headscale server of the
// fleet, and what only looks like one passes.
func TestHeadscaleNotThroughTunnel(t *testing.T) {
	f := newHAFixture(t)
	f.c.d.lookup = func(_ context.Context, host string) ([]netip.Addr, error) {
		return map[string][]netip.Addr{
			"hs.app.test":  {netip.MustParseAddr("203.0.113.9"), netip.MustParseAddr("::ffff:172.31.254.242")},
			"web.app.test": {netip.MustParseAddr("172.31.254.243")},
		}[host], nil
	}
	f.eng.Close()
	f.eng = haEngine(t, f.h, f.c)
	t.Cleanup(f.eng.Close)
	add := func(service string) error {
		_, err := f.plan(haInputWith(haTunnelName, "hs.example.com", service), nil)
		return err
	}
	const address = "http://172.31.254.242:8080"
	if err := add(address); err != nil {
		t.Fatalf("before any server is known: %v", err)
	}
	cfWrite(t, f.h.db, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO core_hosts (id, name, state, created_at) VALUES ('h1', 'web-1', 'enrolled', '2026-12-23T12:00:00Z')`); err != nil {
			return err
		}
		// A host that was broken into names an address where no server can be, to keep tunnels from it.
		_, err := tx.ExecContext(ctx, `INSERT INTO core_hosts (id, name, state, created_at) VALUES ('h2', 'web-2', 'enrolled', '2026-12-23T12:00:00Z');
			INSERT INTO headscale_servers (host_id, domain, address, checked_at) VALUES
			('h1', 'hs.example.com', '172.31.254.242', '2026-12-23T12:00:00.000000000Z'), ('h2', 'hs2.example.com', '10.0.0.5', '2026-12-23T12:00:00.000000000Z')`)
		return err
	})
	refused := func(what string, err error, leads string) {
		t.Helper()
		if got := errcode.From(err); got.Code != errcode.CloudflareUnsupportedTarget ||
			got.Detail != leads+"a Cloudflare tunnel removes the upgrade a device signs in with, so nothing could join; publish Headscale through Nginx Proxy Manager" {
			t.Errorf("%s: %v, want %s and what to do", what, err, errcode.CloudflareUnsupportedTarget)
		}
	}
	for _, service := range []string{"http://darkpanel-headscale:8080", "http://Darkpanel-Headscale.:8080", "tcp://darkpanel-headscale.darkpanel-headscale:8080"} {
		refused(service, add(service), "")
	}
	for _, service := range []string{address, "http://[::ffff:172.31.254.242]:8080", "http://hs.app.test:8080"} {
		refused(service, add(service), "web-1 says that its Headscale server listens at 172.31.254.242; ")
	}
	for _, service := range []string{"http://web.app.test:8080", "http://172.31.254.243:8080", "http://10.0.0.5:8080", "http://darkpanel-headscale-ui:8080", "http_status:404"} {
		if err := add(service); err != nil {
			t.Errorf("%s: %v, want it accepted", service, err)
		}
	}

	h := newCFHost(t)
	exSeed(t, h)
	in := exBase()
	in.Container = "darkpanel-headscale"
	_, err := exSteps(t, h, cf{}.exposeContainer(), in)
	refused("the container on the Docker tab", err, "")
}
