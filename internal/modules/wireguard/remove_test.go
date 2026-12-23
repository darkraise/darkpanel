package wireguard

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
)

// TestRemoveCutOff: a removal that was killed after any of its steps is
// completed by the next one, and leaves nothing of the network.
func TestRemoveCutOff(t *testing.T) {
	in := mesh.InterfaceRemoveInput{Network: testNetwork}
	for n := 1; ; n++ {
		m, _ := member(t)
		cut := killedAt(m, interfaceRemove{m.h}, in, n)
		if !cut && n < 6 {
			t.Errorf("only %d steps", n-1)
		}
		complete := len(m.status().Networks) == 0
		if diff, err := m.drop(); err != nil || (diff == "") != complete {
			t.Errorf("killed after step %d: the next removal does %q, %v; was the network gone: %t", n, diff, err, complete)
		}
		if left := m.left(); len(left) != 0 || len(m.units) != 0 {
			t.Errorf("killed after step %d: %q and the units %v are left", n, left, m.units)
		}
		if diff, err := m.drop(); err != nil || diff != "" {
			t.Errorf("killed after step %d: a third removal does %q, %v", n, diff, err)
		}
		if !cut {
			break
		}
	}
}

// TestRemoveUnread: a network whose record nobody can read goes by its name. An
// empty plan would end the removal, and whoever was attached would stay in.
func TestRemoveUnread(t *testing.T) {
	path := filepath.Join(recordDir, recordFile("office"))
	for name, spoil := range map[string]func(m *machine){
		"damaged":            func(m *machine) { m.file(path, "{") },
		"of a later version": func(m *machine) { m.file(path, `{"v":2,"network":"`+testNetwork+`","name":"office"}`) },
		"deleted by hand": func(m *machine) {
			if err := os.Remove(filepath.Join(m.h.root, path)); err != nil {
				m.t.Fatal(err)
			}
		},
	} {
		m, _ := member(t)
		spoil(m)
		if diff, _, err := change(m, interfaceRemove{m.h}, mesh.InterfaceRemoveInput{Network: testNetwork}); err != nil || diff != "" {
			t.Errorf("%s: a removal that does not know the name does %q, %v", name, diff, err)
		}
		m.controller = core.UnitState{LoadState: "loaded", ActiveState: "active", MainPID: controllerPID}
		_, err := m.drop()
		refusal(t, name+", on the controller's host with agents that nobody knows", err, errcode.WireGuardAgentsUnknown, "cannot tell")
		m.controller = core.UnitState{LoadState: "not-found", ActiveState: "inactive"}

		want := "- wg-office: 10.83.7.1/24, port 51820, 2 peers\n- darkpanel-wg-office.service\n"
		if name != "deleted by hand" {
			want += "- this host's record of the network office and its key\n"
		}
		if diff, err := m.drop(); err != nil || diff != want {
			t.Errorf("%s: the removal does\n%s%v\nwant\n%s", name, diff, err, want)
		}
		if left := m.left(); len(left) != 0 || len(m.units) != 0 {
			t.Errorf("%s: %q and the units %v are left", name, left, m.units)
		}
	}
	// One that cannot even be opened is no reason to say that all is gone.
	m, _ := member(t)
	file := filepath.Join(m.h.root, path)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(file, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := m.drop(); err == nil || len(m.devices) != 1 {
		t.Errorf("a record that cannot be opened: %v, and the interfaces are %d", err, len(m.devices))
	}
}
