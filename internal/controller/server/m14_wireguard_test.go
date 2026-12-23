package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/controller/quarantine"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/ext"
	"github.com/darkraise/darkpanel/internal/modules/wireguard"
)

// silentFleet contributes the wireguard module as if every host were connected
// and none gave an answer.
type silentFleet struct{ asked chan string }

func (f silentFleet) Controller(deps ext.Deps) ([]ext.Route, []ext.Service, error) {
	deps.AgentAddr = func(string) (netip.Addr, bool) { return netip.MustParseAddr("203.0.113.1"), true }
	deps.Dispatch = &coretest.FakeDispatcher{ReadFunc: func(_ context.Context, _ core.Principal, _ string, a core.ActionRef, _ json.RawMessage) (json.RawMessage, error) {
		select {
		case f.asked <- a.Name:
		default:
		}
		return nil, errors.New("no answer")
	}}
	return wireguard.Module().(ext.Controller).Controller(deps)
}

// TestQuarantineStopsWireGuard: a controller that was restored from a backup
// asks no host about its networks until it is released, since what it wants may
// be long out of date.
func TestQuarantineStopsWireGuard(t *testing.T) {
	opts := testOptions(t)
	clock := opts.Clock.(*coretest.FakeClock)
	first, err := Start(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	host := first.LocalHostID()
	exec(t, first, `UPDATE core_hosts SET state = 'enrolled' WHERE id = ?`, host)
	exec(t, first, `INSERT INTO core_module_state (host_id, module_id, enabled, available, checked_at) VALUES (?1, 'wireguard', 1, 1, ?2)
		ON CONFLICT (host_id, module_id) DO UPDATE SET enabled = 1, available = 1, reason = NULL`, host, t0.Format(timeFormat))
	exec(t, first, `INSERT INTO wireguard_networks (id, name, range, port, mtu, hosts_open, devices_open, created_at, updated_at) VALUES ('n', 'office', '10.83.7.0/24', 51820, 1420, 1, 0, 0, 0)`)
	exec(t, first, `INSERT INTO wireguard_members (network_id, host_id, address, port, endpoint, endpoint_since, created_at) VALUES ('n', ?, '10.83.7.1', 51820, '', 0, 0)`, host)
	exec(t, first, `INSERT INTO core_meta (key, value) VALUES (?, ?)`, quarantine.MetaKey,
		`{"tx":"01RESTORE","restoredAt":"2026-10-18T12:00:00Z","backupCreatedAt":"2026-10-17T12:00:00Z"}`)
	if err := first.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}

	fleet := silentFleet{asked: make(chan string, 1)}
	opts.Contributors = []ext.Controller{fleet}
	s := start(t, opts)
	clock.Advance(5 * time.Minute)
	select {
	case what := <-fleet.asked:
		t.Fatalf("a host is asked %s in quarantine", what)
	case <-time.After(100 * time.Millisecond):
	}
	exec(t, s, `DELETE FROM core_meta WHERE key = ?`, quarantine.MetaKey)
	for deadline := time.After(10 * time.Second); ; {
		clock.Advance(serviceDefaultPoll)
		select {
		case what := <-fleet.asked:
			if what != "wireguard.host.status" {
				t.Errorf("after the quarantine a host is asked %s", what)
			}
			return
		case <-deadline:
			t.Fatal("no host is asked after the quarantine")
		case <-time.After(20 * time.Millisecond):
		}
	}
}
