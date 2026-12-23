package wireguard

import (
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
)

func TestManifest(t *testing.T) {
	m := Module().Manifest()
	if m.ID != "wireguard" || m.Version != 1 || !m.DefaultEnabled || len(m.Preflight) != 0 {
		t.Errorf("manifest = %+v, want wireguard, on for every host and available everywhere", m)
	}
	if _, err := core.NewRegistry(Module()); err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, p := range m.OwnedPaths {
		kinds = append(kinds, p.Kind+" "+p.Path)
	}
	want := []string{"managed-dir /var/lib/darkpanel/agent/wireguard", "unit-set /etc/systemd/system"}
	if len(kinds) != 2 || kinds[0] != want[0] || kinds[1] != want[1] {
		t.Errorf("the module declares %q, want %q", kinds, want)
	}
}
