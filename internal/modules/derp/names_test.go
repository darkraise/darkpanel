package derp

import (
	"context"
	"database/sql"
	"reflect"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/derp/server"
)

// TestNamesInUse: a server with a Let's Encrypt certificate needs its name; one with an IP certificate has none, and
// neither has a record whose host is gone. The name of a revoked host is idle, but not that of a host that has yet to
// enroll again with a restored controller.
func TestNamesInUse(t *testing.T) {
	h := newDPHost(t)
	ctx := context.Background()
	if got, err := Module().(core.NameUser).NamesInUse(ctx, h.ctlDB); err != nil || len(got) != 0 {
		t.Fatalf("NamesInUse without a server = %+v, %v; want none", got, err)
	}
	h.addHost("h1", "alpha", false)
	h.addHost("h2", "bravo", false)
	h.addHost("h3", "charlie", false)
	h.addHost("h4", "delta", false)
	for id, state := range map[string]string{"h1": core.HostEnrolled, "h2": core.HostEnrolled, "h3": core.HostRevoked, "h4": core.HostPending} {
		err := h.ctlDB.Write(ctx, func(tx *sql.Tx) error {
			_, err := tx.Exec(`UPDATE core_hosts SET state = ? WHERE id = ?`, state, id)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range []serverRecord{
		{HostID: "h1", Mode: server.ModeIP, HostName: "203.0.113.10"},
		{HostID: "h2", Mode: server.ModeLetsEncrypt, HostName: "derp.example.com"},
		{HostID: "h3", Mode: server.ModeLetsEncrypt, HostName: "old.example.com"},
		{HostID: "h4", Mode: server.ModeLetsEncrypt, HostName: "restored.example.com"},
		{HostID: "h9", Mode: server.ModeLetsEncrypt, HostName: "gone.example.com"},
	} {
		r.CheckedAt = h.clock.Now()
		srPut(t, h, r)
	}
	got, err := Module().(core.NameUser).NamesInUse(ctx, h.ctlDB)
	used := func(name, host string, idle bool) core.UsedName {
		return core.UsedName{Name: name, User: "the DERP server of " + host, Direct: true, Idle: idle,
			Page: "/derp", PageTitle: "DERP", Advice: core.AdviceNewAddress}
	}
	want := []core.UsedName{used("derp.example.com", "bravo", false), used("old.example.com", "charlie", true),
		used("restored.example.com", "delta", false)}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("NamesInUse = %+v, %v; want %+v", got, err, want)
	}
}
