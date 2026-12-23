package api

import (
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/controller/coreactions"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/core/schema"
	"github.com/darkraise/darkpanel/internal/modules/wireguard"
)

// TestWireGuardRecords shows that whoever may only look at a host does not learn
// from its changes and their audit entries who else is in its networks.
func TestWireGuardRecords(t *testing.T) {
	h := newHarnessWith(t, wireguard.Module())
	viewer := core.Principal{Actor: "user:v", UserID: "v", Access: core.Access{Hosts: map[string]core.Scope{"h1": core.ScopeRead}}}
	record := json.RawMessage(`{"peers":[{"name":"web-2","endpoint":"203.0.113.2:51820"}]}`)
	var changes int
	for _, a := range wireguard.Module().Manifest().Actions {
		if a.Spec.Class == core.ClassRead {
			continue
		}
		changes++
		got := h.srv.changeFor(viewer, core.ChangeView{ID: "c1", HostID: "h1", Action: a.Spec.Name, Version: 1, State: core.StateCompleted, Output: record})
		if string(got.Output) != `"[redacted]"` {
			t.Errorf("a viewer reads the output of %s as %s", a.Spec.Name, got.Output)
		}
		if err := h.audit.Record(t.Context(), core.AuditEntry{Actor: "system:wireguard.sync", HostID: "h1", Action: a.Spec.Name, Version: 1, Phase: "apply", Result: "ok",
			At: testStart, Input: record}); err != nil {
			t.Fatal(err)
		}
	}
	reg, err := core.NewRegistry(coreactions.Module(coreactions.Deps{Audit: h.audit, Modules: []core.Module{wireguard.Module()}}), wireguard.Module())
	if err != nil {
		t.Fatal(err)
	}
	eng, err := lifecycle.New(lifecycle.Config{Side: core.SideController, Registry: reg, Validator: schema.NewValidator(), Journal: &coretest.MemJournal{}, Redact: schema.Redact,
		Base: core.Env{DB: h.db, Sealer: coretest.Sealer{}, Clock: h.clock, Log: slog.New(slog.DiscardHandler)}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(eng.Close)
	entries, err := eng.Read(t.Context(), viewer, core.ActionRef{Name: "core.audit.list", Version: 1}, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(entries), `"input":"[redacted]"`); changes == 0 || n != changes || strings.Contains(string(entries), "web-2") {
		t.Errorf("of %d changes a viewer reads %s", changes, entries)
	}
}
