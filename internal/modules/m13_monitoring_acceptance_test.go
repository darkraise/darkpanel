package modules_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/monitors"
)

// m13Row is one action of the monitors module: who may run it, what it keeps from others and what takes it back.
type m13Row struct {
	class    core.Class
	scope    core.Scope
	hostData core.HostData // of a controller read
	flags    string        // of the specification, joined by spaces
	locks    string        // the keys it takes, of a change
	undo     string        // "handler", or the action that does it
}

func m13Monitors() map[string]m13Row {
	const change = "controller adminRecord"
	return map[string]m13Row{
		// The first leaves no trace, so only the schedule may dispatch it. The second is for a test by an admin, and hides
		// from everybody else what was tested.
		"monitors.check.run": {class: core.ClassRead, scope: core.ScopeRead, flags: "agent serviceOnly"},
		"monitors.check.try": {class: core.ClassRead, scope: core.ScopeAdmin, flags: "agent adminRecord internal"},

		"monitors.monitor.create": {class: core.ClassCompensable, scope: core.ScopeAdmin, flags: change, locks: "monitors:name:shop", undo: "handler"},
		"monitors.monitor.update": {class: core.ClassCompensable, scope: core.ScopeAdmin, flags: change, locks: "monitors:id:m1", undo: "handler"},
		"monitors.monitor.pause":  {class: core.ClassCompensable, scope: core.ScopeAdmin, flags: change, undo: "monitors.monitor.resume"},
		"monitors.monitor.resume": {class: core.ClassCompensable, scope: core.ScopeAdmin, flags: change, undo: "monitors.monitor.pause"},
		"monitors.monitor.delete": {class: core.ClassIrreversible, scope: core.ScopeAdmin, flags: change, locks: "monitors:id:m1"},
		"monitors.suggestion.add": {class: core.ClassCompensable, scope: core.ScopeAdmin, flags: change, locks: "monitors:name:a monitors:name:b", undo: "handler"},

		"monitors.monitor.list":    {class: core.ClassRead, scope: core.ScopeRead, flags: "controller", hostData: core.HostDataFiltered},
		"monitors.monitor.get":     {class: core.ClassRead, scope: core.ScopeRead, flags: "controller", hostData: core.HostDataFiltered},
		"monitors.monitor.history": {class: core.ClassRead, scope: core.ScopeRead, flags: "controller", hostData: core.HostDataFiltered},
		"monitors.monitor.events":  {class: core.ClassRead, scope: core.ScopeRead, flags: "controller", hostData: core.HostDataFiltered},
		"monitors.alert.list":      {class: core.ClassRead, scope: core.ScopeRead, flags: "controller", hostData: core.HostDataFiltered},
		"monitors.monitor.check":   {class: core.ClassRead, scope: core.ScopeOperate, flags: "controller anyHostScope", hostData: core.HostDataNone},
		"monitors.monitor.test":    {class: core.ClassRead, scope: core.ScopeAdmin, flags: "controller", hostData: core.HostDataFleet},
		"monitors.suggestion.list": {class: core.ClassRead, scope: core.ScopeAdmin, flags: "controller", hostData: core.HostDataFleet},
	}
}

func TestM13MonitorScopes(t *testing.T) {
	table := m13Monitors()
	for _, a := range monitors.Module().Manifest().Actions {
		s := a.Spec
		got := m13Row{class: s.Class, scope: core.RequiredScope(s), hostData: s.HostData, flags: string(s.Side), undo: s.CompensatedBy}
		for _, f := range []struct {
			name string
			set  bool
		}{{"adminRecord", s.AdminRecord}, {"internal", s.Internal}, {"serviceOnly", s.ServiceOnly}, {"anyHostScope", s.AnyHostScope},
			{"stepUp", s.StepUp}, {"undoStepUp", s.UndoStepUp}, {"reveal", s.Reveal}, {"refreshes", s.Refreshes}, {"breakGlass", s.BreakGlass}} {
			if f.set {
				got.flags += " " + f.name
			}
		}
		if a.Handler.Inverse != nil {
			got.undo = "handler"
		}
		locks := slices.Clone(s.LockKeys)
		if s.LockKeysFor != nil {
			keys, err := s.LockKeysFor(json.RawMessage(`{"id":"m1","name":"Shop","monitors":[{"name":"A"},{"name":"b"}]}`))
			if err != nil {
				t.Errorf("%s: %v", s.Name, err)
			}
			locks = append(locks, keys...)
		}
		got.locks = strings.Join(locks, " ")
		if want, ok := table[s.Name]; !ok || got != want {
			t.Errorf("%s is %+v, want %+v", s.Name, got, want)
		}
		delete(table, s.Name)
	}
	for name := range table {
		t.Errorf("%s is not registered", name)
	}
}
