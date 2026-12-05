package server

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/controller/events"
	"github.com/darkraise/darkpanel/internal/core"
)

type arRecheck chan string

func (c arRecheck) RecheckModules(_ context.Context, host string, modules []string) error {
	c <- host + ":" + strings.Join(modules, ",")
	return nil
}

func TestA14_IngestedPolicyReloadEntriesReachPolicyReloads(t *testing.T) {
	s := start(t, embeddedOptions(t))
	rec := make(arRecheck, 4)
	on := s.ingestedEntries(func(...string) {},
		func(_ context.Context, hostID, changeID string) (core.ChangeView, error) {
			return core.ChangeView{ID: changeID, HostID: hostID}, nil
		}, events.WithRechecker(rec))
	on("host-9", []core.JournalEntry{
		{Action: "services.unit.start", Phase: "apply", Result: "ok", Input: []byte(`{"modules":["jobs"]}`)},
		{Action: "agent.policy.reload", Phase: "apply", Result: "ok", Input: []byte(`{"modules":["console","jobs"]}`)},
	})
	select {
	case got := <-rec:
		if got != "host-9:console,jobs" {
			t.Errorf("recheck = %q, want host-9:console,jobs", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("an ingested agent.policy.reload entry caused no recheck")
	}
}
