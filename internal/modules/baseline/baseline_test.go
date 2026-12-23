package baseline

import (
	"context"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/store"
)

// The actions with who may run each and what undoes it. baseline.report.check
// is a read here; its handler asks for operate on the host.
func TestManifest(t *testing.T) {
	type decl struct {
		class     core.Class
		side      core.Side
		scope     core.Scope
		undoneBy  string
		hostData  core.HostData
		timeout   time.Duration
		refreshes bool
	}
	want := map[string]decl{
		"baseline.host.facts":     {class: core.ClassRead, side: core.SideAgent, scope: core.ScopeAdmin, timeout: 90 * time.Second, refreshes: true},
		"baseline.report.get":     {class: core.ClassRead, side: core.SideController, scope: core.ScopeRead, hostData: core.HostDataInput},
		"baseline.report.list":    {class: core.ClassRead, side: core.SideController, scope: core.ScopeRead, hostData: core.HostDataFiltered},
		"baseline.report.check":   {class: core.ClassRead, side: core.SideController, scope: core.ScopeRead, hostData: core.HostDataInput},
		"baseline.finding.accept": {class: core.ClassCompensable, side: core.SideController, scope: core.ScopeAdmin, undoneBy: "baseline.finding.reopen", timeout: 30 * time.Second},
		"baseline.finding.reopen": {class: core.ClassCompensable, side: core.SideController, scope: core.ScopeAdmin, undoneBy: "baseline.finding.accept", timeout: 30 * time.Second},
	}
	m := Module().Manifest()
	for _, a := range m.Actions {
		s := a.Spec
		w, ok := want[s.Name]
		if !ok {
			t.Errorf("unexpected action %s", s.Name)
			continue
		}
		delete(want, s.Name)
		if got := (decl{s.Class, s.Side, core.RequiredScope(s), s.CompensatedBy, s.HostData, s.ApplyTimeout, s.Refreshes}); got != w || s.Version != 1 {
			t.Errorf("%s/v%d: %+v, want %+v", s.Name, s.Version, got, w)
		}
		if s.HostData == core.HostDataInput && !slices.Equal(s.HostPointers, []string{"/hostId"}) {
			t.Errorf("%s names its host at %v, want /hostId", s.Name, s.HostPointers)
		}
		if s.StepUp || s.TypedConfirmation || s.LongRunning {
			t.Errorf("%s asks for a code or a phrase, or runs long: %+v", s.Name, s)
		}
	}
	for name := range want {
		t.Errorf("the module has no %s", name)
	}
	if !m.DefaultEnabled || len(m.OwnedPaths) != 0 || len(m.Preflight) != 0 || m.Migrations[core.SideAgent] != nil {
		t.Errorf("manifest %+v, want a module that is on, owns nothing on the host and keeps nothing on the agent", m)
	}
	units := []core.ExternalUnit{{Name: "docker.socket", Ops: []string{core.UnitOpState}}, {Name: "docker.service", Ops: []string{core.UnitOpState}}, {Name: "ssh.socket", Ops: []string{core.UnitOpState}}}
	if !reflect.DeepEqual(m.ExternalUnits, units) {
		t.Errorf("external units %+v, want %+v", m.ExternalUnits, units)
	}
	if _, err := core.NewRegistry(Module()); err != nil {
		t.Error(err)
	}
}

// The tables are STRICT, every row goes with its host, and a value no reader
// knows is refused.
func TestTables(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, err := store.Open(ctx, filepath.Join(dir, "controller.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	coreSet, err := store.CoreMigrations(store.SideController)
	if err != nil {
		t.Fatal(err)
	}
	opts := store.MigrateOptions{Side: store.SideController, BinaryVersion: "test", BackupRoot: filepath.Join(dir, "backups"), Keep: 5, Now: time.Now()}
	set := store.MigrationSet{Module: ID, FS: Module().Manifest().Migrations[core.SideController]}
	if res, err := store.Migrate(ctx, db, opts, coreSet, []store.MigrationSet{set}); err != nil || len(res.Failed) != 0 {
		t.Fatalf("migrate: %+v, %v", res, err)
	}
	exec := func(query string) error {
		_, err := db.Writer().Exec(query)
		return err
	}
	const at = `'2026-12-22T04:12:00Z'`
	for _, q := range []string{
		`INSERT INTO core_hosts (id, name, created_at) VALUES ('h1', 'web-1', ` + at + `), ('h2', 'web-2', ` + at + `)`,
		`INSERT INTO baseline_reports (host_id) VALUES ('h1'), ('h2')`,
		`INSERT INTO baseline_findings (host_id, check_id, object, severity, fingerprint, data_json, first_seen, seen_at)
			VALUES ('h1', 'ssh.password', '', 'high', 'f', '{}', ` + at + `, ` + at + `), ('h2', 'ssh.password', '', 'high', 'f', '{}', ` + at + `, ` + at + `)`,
		`INSERT INTO baseline_acceptances (host_id, check_id, object, fingerprint, severity, value, reason, by_actor, at, seen_at)
			VALUES ('h1', 'ssh.password', '', 'f', 'high', 'anna', 'VPN only', 'user:u1', ` + at + `, ` + at + `),
			('h2', 'ssh.password', '', 'f', 'high', 'anna', 'VPN only', 'user:u1', ` + at + `, ` + at + `)`,
		`INSERT INTO baseline_updates (host_id, package, installed, first_seen) VALUES ('h1', 'openssl', '3.0.1', ` + at + `), ('h2', 'openssl', '3.0.1', ` + at + `)`,
	} {
		if err := exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	for _, q := range []string{
		`INSERT INTO baseline_reports (host_id) VALUES ('h3')`,
		`UPDATE baseline_findings SET severity = 'info'`,
		`UPDATE baseline_acceptances SET severity = ''`,
		`UPDATE baseline_acceptances SET ended_reason = 'gone'`,
	} {
		if err := exec(q); err == nil {
			t.Errorf("%s was not refused", q)
		}
	}
	if err := exec(`DELETE FROM core_hosts WHERE id = 'h1'`); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"baseline_reports", "baseline_findings", "baseline_acceptances", "baseline_updates"} {
		var gone, kept int
		if err := db.Read().QueryRow(`SELECT coalesce(sum(host_id = 'h1'), 0), coalesce(sum(host_id = 'h2'), 0) FROM `+table).Scan(&gone, &kept); err != nil {
			t.Fatal(err)
		}
		if gone != 0 || kept != 1 {
			t.Errorf("%s holds %d rows of the deleted host and %d of the other, want 0 and 1", table, gone, kept)
		}
		var strict int
		if err := db.Read().QueryRow(`SELECT strict FROM pragma_table_list WHERE name = ?`, table).Scan(&strict); err != nil || strict != 1 {
			t.Errorf("%s: strict = %d, %v, want 1", table, strict, err)
		}
	}
}
