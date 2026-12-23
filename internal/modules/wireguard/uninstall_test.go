package wireguard

import (
	"path/filepath"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/platform/wg"
)

// TestUninstall: the uninstall stops the units first, for which systemd runs no
// command where one did not start. The interface goes all the same.
func TestUninstall(t *testing.T) {
	var step core.Uninstaller = module{}
	if o := step.UninstallOptions(); len(o) != 0 {
		t.Errorf("the options %+v are no part of the guide", o)
	}
	for name, spoil := range map[string]func(m *machine){
		"a unit that runs": func(*machine) {},
		"a unit that did not start": func(m *machine) {
			m.units[unitName("office")] = core.UnitState{LoadState: "loaded", ActiveState: "activating", SubState: "auto-restart"}
		},
		"the same with a damaged record": func(m *machine) {
			m.units[unitName("office")] = core.UnitState{LoadState: "loaded", ActiveState: "failed", SubState: "failed"}
			m.file(filepath.Join(recordDir, recordFile("office")), "{")
		},
	} {
		m, _ := member(t)
		m.devices["wg0"] = wg.Device{Name: "wg0", Up: true}
		spoil(m)
		if err := m.Stop(t.Context(), unitName("office")); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if err := m.h.uninstall(t.Context()); err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}
		if len(m.devices) != 1 || m.devices["wg0"].Name == "" {
			t.Errorf("%s: the host has %+v, want only the interface made by hand", name, m.devices)
		}
	}
	m := newMachine(t)
	if err := m.h.uninstall(t.Context()); err != nil {
		t.Errorf("a host that was in no network: %v", err)
	}
	m, _ = member(t)
	delete(m.devices, "wg-office")
	m.foreign = "wg-office"
	if err := m.h.uninstall(t.Context()); err != nil {
		t.Errorf("an interface of another kind with the name: %v, want it left alone", err)
	}
}
