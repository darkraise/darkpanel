package wireguard

import (
	"testing"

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
