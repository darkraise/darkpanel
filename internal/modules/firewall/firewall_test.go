package firewall

import (
	"context"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/schema"
	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/platform"
)

// mfUnits answers State for any unit, with sub and err, and records the calls
// that reach it.
type mfUnits struct {
	core.Units
	sub, active string
	err         error
	asked       []string
}

func (u *mfUnits) State(_ context.Context, unit string) (core.UnitState, error) {
	u.asked = append(u.asked, unit)
	return core.UnitState{SubState: u.sub, ActiveState: u.active}, u.err
}

func (u *mfUnits) Start(_ context.Context, unit string) error {
	u.asked = append(u.asked, "start "+unit)
	return nil
}

// TestManifestDeclaresTheHost: the module is registered, enabled by
// default, migrates its snapshot tables, runs its preflight, and declares
// UFW's state files and sysctl file and Docker's own file (kind restore) with
// its directory, the file and the unit of its own table for Docker, the sysctl
// keys of spec 2.1 (kind sysctl) and four units of others (state only).
func TestManifestDeclaresTheHost(t *testing.T) {
	m := Module().Manifest()
	if m.ID != ID || m.Version != 1 || !m.DefaultEnabled {
		t.Errorf("manifest %s v%d enabled %v, want firewall v1 enabled by default", m.ID, m.Version, m.DefaultEnabled)
	}
	if mig := m.Migrations[core.SideAgent]; mig == nil || len(m.Migrations) != 1 {
		t.Errorf("migrations %v, want the agent's only", m.Migrations)
	} else if _, err := fs.Stat(mig, "0001_firewall.sql"); err != nil {
		t.Errorf("agent migrations: %v", err)
	}
	var ids []string
	for _, c := range m.Preflight {
		ids = append(ids, c.ID)
	}
	if want := []string{"ufw", "ufw-version", "iptables-tools"}; !reflect.DeepEqual(ids, want) {
		t.Errorf("preflight %v, want %v", ids, want)
	}
	want := []core.OwnedPath{
		{Path: "/etc/ufw/user.rules", Kind: core.OwnedRestore},
		{Path: "/etc/ufw/user6.rules", Kind: core.OwnedRestore},
		{Path: "/etc/ufw/before.rules", Kind: core.OwnedRestore},
		{Path: "/etc/ufw/before6.rules", Kind: core.OwnedRestore},
		{Path: "/etc/ufw/after.rules", Kind: core.OwnedRestore},
		{Path: "/etc/ufw/after6.rules", Kind: core.OwnedRestore},
		{Path: "/etc/ufw/ufw.conf", Kind: core.OwnedRestore},
		{Path: "/etc/default/ufw", Kind: core.OwnedRestore},
		{Path: "/etc/ufw/sysctl.conf", Kind: core.OwnedRestore},
		{Path: "/etc/docker/daemon.json", Kind: core.OwnedRestore},
		{Path: "/etc/docker", Kind: core.OwnedDir},
		{Path: "/etc/ufw/darkpanel-docker.nft", Kind: core.OwnedFile},
		{Path: "/etc/systemd/system/darkpanel-docker-gate.service", Kind: core.OwnedUnit},
		{Path: "net/ipv4/ip_forward", Kind: core.OwnedSysctl, Pattern: "^[01]$"},
		{Path: "net/ipv6/conf/<iface>/forwarding", Kind: core.OwnedSysctl, Pattern: "^[01]$"},
		{Path: "net/ipv6/conf/<iface>/accept_ra", Kind: core.OwnedSysctl, Pattern: "^[012]$"},
		{Path: "net/ipv4/conf/<iface>/rp_filter", Kind: core.OwnedSysctl, Pattern: "^[012]$"},
		{Path: "net/ipv4/conf/<iface>/accept_source_route", Kind: core.OwnedSysctl, Pattern: "^[01]$"},
	}
	if !reflect.DeepEqual(m.OwnedPaths, want) {
		t.Errorf("owned paths\n%+v\nwant\n%+v", m.OwnedPaths, want)
	}
	units := []core.ExternalUnit{{Name: "docker.socket", Ops: []string{core.UnitOpState}}, {Name: "docker.service", Ops: []string{core.UnitOpState}},
		{Name: "darkpanel-controller.service", Ops: []string{core.UnitOpState}}, {Name: "nftables.service", Ops: []string{core.UnitOpState}}}
	if !reflect.DeepEqual(m.ExternalUnits, units) {
		t.Errorf("external units %+v, want %+v", m.ExternalUnits, units)
	}
	if _, err := core.NewRegistry(Module()); err != nil {
		t.Errorf("core.NewRegistry: %v", err)
	}
}

// TestManifestScopesTheHostClients: the agent's file writer and unit
// client, built from the manifest, let the firewall read and write every
// supported sysctl key within its pattern, for all, default and any
// interface, and read the state of the units of the controller, of Docker's
// socket and of nftables, and nothing more.
func TestManifestScopesTheHostClients(t *testing.T) {
	ctx := context.Background()
	m := Module().Manifest()
	procSys := t.TempDir()
	keys := map[string]string{
		"net/ipv4/ip_forward": "0", "net/ipv6/conf/all/forwarding": "0", "net/ipv6/conf/eth0.5/accept_ra": "1",
		"net/ipv4/conf/default/rp_filter": "2", "net/ipv4/conf/br-1a2b/accept_source_route": "0",
		"net/ipv4/conf/all/forwarding": "0",
	}
	for k, v := range keys {
		p := filepath.Join(procSys, k)
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(v+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	files := platform.NewFiles(platform.FilesConfig{Owned: map[string][]core.OwnedPath{ID: m.OwnedPaths}, ProcSys: procSys, TestMode: true})
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		v := keys[k]
		got, err := files.ReadSysctl(ctx, ID, k)
		if k == "net/ipv4/conf/all/forwarding" {
			if err == nil {
				t.Errorf("ReadSysctl(%s) succeeds; the key is not declared", k)
			}
			continue
		}
		if err != nil || got != v {
			t.Errorf("ReadSysctl(%s) = %q, %v; want %q", k, got, err, v)
		}
	}
	if err := files.WriteSysctl(ctx, ID, "net/ipv6/conf/eth0.5/accept_ra", "2"); err != nil {
		t.Errorf("WriteSysctl accept_ra 2: %v", err)
	}
	for _, kv := range [][2]string{{"net/ipv4/ip_forward", "2"}, {"net/ipv4/conf/default/rp_filter", "3"}, {"net/ipv6/conf/all/forwarding", "2"}} {
		k, v := kv[0], kv[1]
		if err := files.WriteSysctl(ctx, ID, k, v); err == nil || !strings.Contains(err.Error(), "does not match") {
			t.Errorf("WriteSysctl(%s, %s) = %v, want a pattern refusal", k, v, err)
		}
	}

	// The directory may be missing here, or be somebody else's.
	if err := files.MayRestore(ID, dockerfw.DaemonFile); err != nil && strings.Contains(err.Error(), "does not declare") {
		t.Errorf("Darkpanel may never write Docker's file: %v", err)
	}

	u := &mfUnits{}
	scoped := platform.ScopeUnits(u, m)
	declared := []string{"darkpanel-controller.service", "docker.socket", "docker.service", "nftables.service"}
	for _, unit := range declared {
		if _, err := scoped.State(ctx, unit); err != nil {
			t.Errorf("State of %s: %v", unit, err)
		}
		if err := scoped.Start(ctx, unit); err == nil {
			t.Errorf("Start of %s is allowed", unit)
		}
	}
	if _, err := scoped.State(ctx, "darkpanel-agent.service"); err == nil {
		t.Error("State of the agent unit is allowed")
	}
	if !reflect.DeepEqual(u.asked, declared) {
		t.Errorf("calls reaching the unit client %v, want the states of %v only", u.asked, declared)
	}
}

// TestManifestActions: the actions of section 5's firewall rows, wave 1's
// ten and the eight Docker actions, each mutating one revertible on the
// agent under the firewall lock, repaired by firewall.state.repair and
// guarded by the overridable lockout guard; rules.apply converges;
// snapshot.compare reads; and the resources status, snapshots, docker and
// exposure. Every input and output has a schema.
func TestManifestActions(t *testing.T) {
	m := Module().Manifest()
	var names []string
	for _, a := range m.Actions {
		names = append(names, a.Spec.Name)
		if _, err := schema.ActionSnapshot(a); err != nil {
			t.Errorf("%s: %v", a.Ref(), err)
		}
		if a.Spec.Name == "firewall.snapshot.compare" {
			if a.Spec.Class != core.ClassRead || a.Spec.Side != core.SideAgent {
				t.Errorf("%s spec %+v, want a read action on the agent", a.Ref(), a.Spec)
			}
			continue
		}
		s := a.Spec
		if s.Class != core.ClassRevertible || s.Side != core.SideAgent || !reflect.DeepEqual(s.LockKeys, []string{"firewall"}) ||
			s.RepairedBy != "firewall.state.repair" || s.Version != 1 || s.Converges != (s.Name == "firewall.rules.apply") ||
			!reflect.DeepEqual(s.Guards, []core.GuardSpec{{ID: "firewall.lockout", Overridable: true}}) {
			t.Errorf("%s spec %+v", a.Ref(), s)
		}
	}
	want := []string{"firewall.state.enable", "firewall.state.disable", "firewall.state.repair", "firewall.defaults.set",
		"firewall.logging.set", "firewall.rules.apply", "firewall.rule.add", "firewall.rule.delete",
		"firewall.snapshot.restore", "firewall.snapshot.compare",
		"firewall.docker.enable", "firewall.docker.disable", "firewall.docker.repair", "firewall.docker.set-sources",
		"firewall.container.allow", "firewall.container.deny", "firewall.container.remove", "firewall.containers.apply"}
	if !reflect.DeepEqual(names, want) {
		t.Errorf("actions %v, want %v", names, want)
	}
	var resources []string
	for _, r := range m.Resources {
		resources = append(resources, r.Name)
		if _, err := schema.ResourceSnapshot(r); err != nil {
			t.Errorf("%s: %v", r.Name, err)
		}
	}
	if !reflect.DeepEqual(resources, []string{"firewall.status", "firewall.snapshots", "firewall.docker", "firewall.exposure"}) {
		t.Errorf("resources %v", resources)
	}
}
