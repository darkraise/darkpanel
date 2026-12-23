package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func TestCoreMigrationsApply(t *testing.T) {
	tests := []struct {
		side   string
		tables []string
	}{
		{SideController, []string{"core_meta", "core_hosts", "core_module_state", "core_ca",
			"core_agent_certs", "core_enroll_tokens", "core_host_update",
			"core_effects", "core_lock_epochs", "core_composites", "core_composite_steps", "core_listeners"}},
		{SideAgent, []string{"core_meta", "core_effects", "core_lock_epochs", "core_task_runs"}},
	}
	for _, tt := range tests {
		t.Run(tt.side, func(t *testing.T) {
			db := openTemp(t)
			set, err := CoreMigrations(tt.side)
			if err != nil {
				t.Fatal(err)
			}
			opts := migrateOpts(t, "v1", time.Now())
			opts.Side = tt.side
			res, err := Migrate(context.Background(), db, opts, set, nil)
			if err != nil {
				t.Fatalf("Migrate: %v", err)
			}
			if len(res.Applied) == 0 {
				t.Fatal("no core migration applied")
			}
			for _, table := range tt.tables {
				if !tableExists(t, db, table) {
					t.Errorf("table %s missing", table)
				}
			}
		})
	}
}

func TestCoreMigrationsUnknownSide(t *testing.T) {
	if _, err := CoreMigrations("browser"); err == nil {
		t.Fatal("CoreMigrations accepted an unknown side")
	}
}

func TestOneLocalHost(t *testing.T) {
	db := openTemp(t)
	ctx := context.Background()
	set, _ := CoreMigrations(SideController)
	if _, err := Migrate(ctx, db, migrateOpts(t, "v1", time.Now()), set, nil); err != nil {
		t.Fatal(err)
	}
	insert := "INSERT INTO core_hosts (id, name, is_local, created_at) VALUES (?, ?, 1, '2026-10-17T00:00:00Z')"
	if _, err := db.Writer().ExecContext(ctx, insert, "01A", "one"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Writer().ExecContext(ctx, insert, "01B", "two"); err == nil {
		t.Fatal("a second local host was accepted")
	}
}

// coreSetUpTo returns side's core migrations numbered at most last, so a
// test can build a database as an older release left it.
func coreSetUpTo(t *testing.T, side string, last int) MigrationSet {
	t.Helper()
	set, err := CoreMigrations(side)
	if err != nil {
		t.Fatal(err)
	}
	files, err := fs.Glob(set.FS, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	sub := fstest.MapFS{}
	for _, name := range files {
		m := migrationName.FindStringSubmatch(name)
		if n, _ := strconv.Atoi(m[1]); n > last {
			continue
		}
		data, err := fs.ReadFile(set.FS, name)
		if err != nil {
			t.Fatal(err)
		}
		sub[name] = &fstest.MapFile{Data: data}
	}
	return MigrationSet{Module: set.Module, FS: sub}
}

// migratedController returns a controller database with every core
// migration applied.
func migratedController(t *testing.T) *DB {
	t.Helper()
	return migratedCore(t, SideController)
}

// migratedCore returns a database of side with every core migration applied.
func migratedCore(t *testing.T, side string) *DB {
	t.Helper()
	db := openTemp(t)
	set, err := CoreMigrations(side)
	if err != nil {
		t.Fatal(err)
	}
	opts := migrateOpts(t, "v1", time.Now())
	opts.Side = side
	if _, err := Migrate(context.Background(), db, opts, set, nil); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestFleetMigrationKeepsTheM1LocalHost(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	if _, err := Migrate(ctx, db, migrateOpts(t, "m1", time.Now()), coreSetUpTo(t, SideController, 4), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Writer().ExecContext(ctx,
		"INSERT INTO core_hosts (id, name, is_local, created_at) VALUES ('01L', 'local', 1, '2026-10-17T00:00:00.000000000Z')"); err != nil {
		t.Fatal(err)
	}
	set, err := CoreMigrations(SideController)
	if err != nil {
		t.Fatal(err)
	}
	res, err := Migrate(ctx, db, migrateOpts(t, "m2", time.Now()), set, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Applied) == 0 || res.Applied[0].Number != 5 || res.Applied[0].Name != "fleet" {
		t.Fatalf("applied %+v, want 0005_fleet first", res.Applied)
	}
	var state string
	var enrolled, seen, version, os, arch *string
	var protocol *int64
	if err := db.Read().QueryRowContext(ctx,
		`SELECT state, enrolled_at, last_seen_at, agent_version, protocol_version, os, arch FROM core_hosts WHERE id = '01L'`).
		Scan(&state, &enrolled, &seen, &version, &protocol, &os, &arch); err != nil {
		t.Fatal(err)
	}
	if state != "pending" || enrolled != nil || seen != nil || version != nil || protocol != nil || os != nil || arch != nil {
		t.Fatalf("migrated local host: state %q, enrolled %v, seen %v, version %v, protocol %v, os %v, arch %v",
			state, enrolled, seen, version, protocol, os, arch)
	}
}

func TestFleetMigrationConstraints(t *testing.T) {
	ctx := context.Background()
	db := migratedController(t)
	exec := func(query string, args ...any) error {
		_, err := db.Writer().ExecContext(ctx, query, args...)
		return err
	}
	const at = "2026-10-19T00:00:00.000000000Z"
	if err := exec("INSERT INTO core_hosts (id, name, created_at) VALUES ('01H', 'web', ?)", at); err != nil {
		t.Fatal(err)
	}
	var state string
	if err := db.Read().QueryRowContext(ctx, "SELECT state FROM core_hosts WHERE id = '01H'").Scan(&state); err != nil || state != "pending" {
		t.Fatalf("default state = %q, %v; want pending", state, err)
	}
	for _, s := range []string{"enrolled", "revoked", "pending"} {
		if err := exec("UPDATE core_hosts SET state = ? WHERE id = '01H'", s); err != nil {
			t.Fatalf("state %s refused: %v", s, err)
		}
	}
	if err := exec(`INSERT INTO core_agent_certs (serial, host_id, not_before, not_after, created_at) VALUES ('a1', '01H', ?, ?, ?)`, at, at, at); err != nil {
		t.Fatal(err)
	}
	if err := exec(`INSERT INTO core_enroll_tokens (host_id, hash, expires_at, created_at) VALUES ('01H', x'00', ?, ?)`, at, at); err != nil {
		t.Fatal(err)
	}
	if err := exec(`INSERT INTO core_host_update (host_id, channel) VALUES ('01H', 'beta')`); err != nil {
		t.Fatal(err)
	}

	refused := []struct {
		name, query string
		args        []any
	}{
		{"unknown host state", "UPDATE core_hosts SET state = 'lost' WHERE id = '01H'", nil},
		{"null host state", "UPDATE core_hosts SET state = NULL WHERE id = '01H'", nil},
		{"certificate of an unknown host", `INSERT INTO core_agent_certs (serial, host_id, not_before, not_after, created_at) VALUES ('a2', 'nope', ?, ?, ?)`, []any{at, at, at}},
		{"duplicate serial", `INSERT INTO core_agent_certs (serial, host_id, not_before, not_after, created_at) VALUES ('a1', '01H', ?, ?, ?)`, []any{at, at, at}},
		{"second token of a host", `INSERT INTO core_enroll_tokens (host_id, hash, expires_at, created_at) VALUES ('01H', x'01', ?, ?)`, []any{at, at}},
		{"token without a hash", `INSERT INTO core_enroll_tokens (host_id, expires_at, created_at) VALUES ('01H', ?, ?)`, []any{at, at}},
		{"text hash", `UPDATE core_enroll_tokens SET hash = 'abc' WHERE host_id = '01H'`, nil},
		{"unknown channel", `UPDATE core_host_update SET channel = 'nightly' WHERE host_id = '01H'`, nil},
		{"update policy of an unknown host", `INSERT INTO core_host_update (host_id, channel) VALUES ('nope', 'stable')`, nil},
	}
	for _, tc := range refused {
		if err := exec(tc.query, tc.args...); err == nil {
			t.Errorf("%s: accepted", tc.name)
		}
	}

	if err := exec("DELETE FROM core_hosts WHERE id = '01H'"); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"core_agent_certs", "core_enroll_tokens", "core_host_update"} {
		var n int
		if err := db.Read().QueryRowContext(ctx, "SELECT count(*) FROM "+table).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s rows after the host was deleted = %d, %v; want 0", table, n, err)
		}
	}
}

func TestFleetTablesAreStrict(t *testing.T) {
	db := migratedController(t)
	for _, table := range []string{"core_agent_certs", "core_enroll_tokens", "core_host_update"} {
		var sql string
		if err := db.Read().QueryRow("SELECT sql FROM sqlite_master WHERE type = 'table' AND name = ?", table).Scan(&sql); err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(strings.TrimSpace(sql), "STRICT") {
			t.Errorf("%s is not STRICT: %s", table, sql)
		}
	}
}

// lifecycleRows inserts one plan and one change, as every release since M1
// writes them.
func lifecycleRows(t *testing.T, db *DB) {
	t.Helper()
	const at = "2026-10-21T00:00:00.000000000Z"
	if _, err := db.Writer().ExecContext(context.Background(),
		`INSERT INTO core_plans (id, host_id, action, version, actor, input_hash, state_hash, diff_json, guards_json,
		 confirmation, created_at, expires_at) VALUES ('P1', 'H1', 'fix.item.add', 1, 'user:alice', 'ih', 'sh', '[]', '[]', '', ?, ?)`,
		at, at); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Writer().ExecContext(context.Background(),
		`INSERT INTO core_changes (id, plan_id, host_id, action, version, class, compensated_by, actor, state, input_json,
		 created_at, updated_at) VALUES ('C1', 'P1', 'H1', 'fix.item.add', 1, 'compensable', 'fix.item.remove', 'user:alice',
		 'completed', '{}', ?, ?)`, at, at); err != nil {
		t.Fatal(err)
	}
}

func TestLifecycleMigrationKeepsChangesAndPlans(t *testing.T) {
	tests := []struct {
		side     string
		previous int
		number   int
	}{
		{SideAgent, 5, 6},
		{SideController, 8, 9},
	}
	for _, tt := range tests {
		t.Run(tt.side, func(t *testing.T) {
			ctx := context.Background()
			db := openTemp(t)
			opts := migrateOpts(t, "w0", time.Now())
			opts.Side = tt.side
			if _, err := Migrate(ctx, db, opts, coreSetUpTo(t, tt.side, tt.previous), nil); err != nil {
				t.Fatal(err)
			}
			lifecycleRows(t, db)
			set, err := CoreMigrations(tt.side)
			if err != nil {
				t.Fatal(err)
			}
			opts = migrateOpts(t, "w0a", time.Now())
			opts.Side = tt.side
			res, err := Migrate(ctx, db, opts, set, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Applied) == 0 || res.Applied[0].Number != tt.number || res.Applied[0].Name != "lifecycle_core" {
				t.Fatalf("applied %+v, want %04d_lifecycle_core first", res.Applied, tt.number)
			}
			var state, owner string
			var retry int
			var parent, repairedBy, outcome, epochs, override, cause *string
			if err := db.Read().QueryRowContext(ctx,
				`SELECT state, recovery_owner, recovery_retry, parent_change_id, repaired_by, repair_outcome, lock_epochs,
				 override_json, error_cause FROM core_changes WHERE id = 'C1'`).
				Scan(&state, &owner, &retry, &parent, &repairedBy, &outcome, &epochs, &override, &cause); err != nil {
				t.Fatal(err)
			}
			if state != "completed" || owner != "" || retry != 0 || parent != nil || repairedBy != nil || outcome != nil ||
				epochs != nil || override != nil || cause != nil {
				t.Errorf("migrated change: state %q, owner %q, retry %d, parent %v, repaired by %v, outcome %v, epochs %v, override %v, cause %v",
					state, owner, retry, parent, repairedBy, outcome, epochs, override, cause)
			}
			var action string
			var repairs, call, retired *string
			if err := db.Read().QueryRowContext(ctx, `SELECT action, repairs, call, retired_at FROM core_plans WHERE id = 'P1'`).
				Scan(&action, &repairs, &call, &retired); err != nil {
				t.Fatal(err)
			}
			if action != "fix.item.add" || repairs != nil || call != nil || retired != nil {
				t.Errorf("migrated plan: action %q, repairs %v, call %v, retired %v", action, repairs, call, retired)
			}
		})
	}
}

func TestLifecycleMigrationConstraints(t *testing.T) {
	const at = "2026-10-21T00:00:00.000000000Z"
	effect := `INSERT INTO core_effects (change_id, seq, kind, resource, local, inverse_local, before_json, state, reason,
		resolution, created_at, updated_at) VALUES (?, ?, ?, 'fix.item:a', ?, 0, '{"state":null}', ?, ?, ?, ?, ?)`
	taskRun := `INSERT INTO core_task_runs (change_id, op, attempt, state, started_at) VALUES ('C1', ?, ?, ?, ?)`
	step := `INSERT INTO core_composite_steps (change_id, step_id, ordinal, host_id, action, input_template, state, updated_at)
		VALUES ('C1', ?, ?, 'H1', 'fix.item.add/v1', '{}', ?, ?)`
	composite := `INSERT INTO core_composites (change_id, direction, cursor, steps_deadline) VALUES ('C1', ?, 0, ?)`
	type stmt struct {
		name, query string
		args        []any
	}
	tests := []struct {
		side              string
		accepted, refused []stmt
	}{
		{SideAgent, []stmt{
			{"effect", effect, []any{"C1", 1, "create", 1, "unresolved", "uncertain", "", at, at}},
			{"task run", taskRun, []any{"apply", 1, "starting", at}},
		}, []stmt{
			{"task op", taskRun, []any{"restart", 1, "starting", at}},
			{"task state", taskRun, []any{"undo", 1, "done", at}},
			{"task attempt 0", taskRun, []any{"undo", 0, "running", at}},
		}},
		{SideController, []stmt{
			{"effect", effect, []any{"C1", 1, "delete", 0, "accepted", "", "accept", at, at}},
			{"composite", composite, []any{"forward", at}},
			{"step", step, []any{"join", 0, "pending", at}},
		}, []stmt{
			{"step state", step, []any{"route", 1, "done", at}},
			{"duplicate ordinal", step, []any{"route", 0, "pending", at}},
			{"composite direction", `UPDATE core_composites SET direction = 'backward' WHERE change_id = 'C1'`, nil},
		}},
	}
	shared := []stmt{
		{"effect state", effect, []any{"C1", 2, "modify", 1, "pending", "", "", at, at}},
		{"effect reason", effect, []any{"C1", 2, "modify", 1, "unresolved", "stale", "", at, at}},
		{"effect resolution", effect, []any{"C1", 2, "modify", 1, "made", "", "ignore", at, at}},
		{"effect kind", effect, []any{"C1", 2, "rename", 1, "made", "", "", at, at}},
		{"effect seq 0", effect, []any{"C1", 0, "modify", 1, "made", "", "", at, at}},
		{"effect locality", effect, []any{"C1", 2, "modify", 2, "made", "", "", at, at}},
		{"effect of an unknown change", effect, []any{"C9", 1, "modify", 1, "made", "", "", at, at}},
		{"recovery retry", `UPDATE core_changes SET recovery_retry = 2 WHERE id = 'C1'`, nil},
	}
	for _, tt := range tests {
		t.Run(tt.side, func(t *testing.T) {
			db := migratedCore(t, tt.side)
			lifecycleRows(t, db)
			exec := func(s stmt) error {
				_, err := db.Writer().ExecContext(context.Background(), s.query, s.args...)
				return err
			}
			for _, s := range tt.accepted {
				if err := exec(s); err != nil {
					t.Fatalf("%s refused: %v", s.name, err)
				}
			}
			for _, s := range append(slices.Clone(shared), tt.refused...) {
				if err := exec(s); err == nil {
					t.Errorf("%s: accepted", s.name)
				}
			}
		})
	}
}

func TestLifecycleTablesAreStrict(t *testing.T) {
	tests := []struct {
		side   string
		tables []string
	}{
		{SideAgent, []string{"core_effects", "core_lock_epochs", "core_task_runs"}},
		{SideController, []string{"core_effects", "core_lock_epochs", "core_composites", "core_composite_steps"}},
	}
	for _, tt := range tests {
		db := migratedCore(t, tt.side)
		for _, table := range tt.tables {
			var sql string
			if err := db.Read().QueryRow("SELECT sql FROM sqlite_master WHERE type = 'table' AND name = ?", table).Scan(&sql); err != nil {
				t.Fatalf("%s %s: %v", tt.side, table, err)
			}
			if !strings.HasSuffix(strings.TrimSpace(sql), "STRICT") {
				t.Errorf("%s %s is not STRICT: %s", tt.side, table, sql)
			}
		}
	}
}

func TestAuditMigrationWidensPhasesAndKeepsRows(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	opts := migrateOpts(t, "w0", time.Now())
	opts.Side = SideController
	if _, err := Migrate(ctx, db, opts, coreSetUpTo(t, SideController, 9), nil); err != nil {
		t.Fatal(err)
	}
	const at = "2026-10-21T00:00:00.000000000Z"
	insert := `INSERT INTO core_audit (id, seq, epoch, at, actor, host_id, action, version, phase, change_id, input_json,
		result, error_code, source) VALUES (?, ?, ?, ?, ?, ?, 'fix.item.add', 1, ?, ?, ?, ?, ?, ?)`
	exec := func(args ...any) error {
		_, err := db.Writer().ExecContext(ctx, insert, args...)
		return err
	}
	// A controller-side row (no host, no sequence, the empty epoch) and an
	// ingested agent row, as releases before this migration wrote them.
	if err := exec("A1", nil, "", at, "user:alice", nil, "apply", "C1", `{"name":"a"}`, "ok", nil, "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	if err := exec("A2", 7, "E1", at, "system:recovery", "H1", "interrupt", "C2", nil, "error", "core.interrupted", nil); err != nil {
		t.Fatal(err)
	}
	snapshot := func() []string {
		t.Helper()
		rows, err := db.Read().QueryContext(ctx, `SELECT json_array(id, seq, epoch, at, actor, host_id, action, version, phase,
			change_id, input_json, result, error_code, source) FROM core_audit ORDER BY id`)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		var out []string
		for rows.Next() {
			var row string
			if err := rows.Scan(&row); err != nil {
				t.Fatal(err)
			}
			out = append(out, row)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	before := snapshot()
	if len(before) != 2 {
		t.Fatalf("rows before the migration = %v, want 2", before)
	}

	set, err := CoreMigrations(SideController)
	if err != nil {
		t.Fatal(err)
	}
	opts = migrateOpts(t, "w0a", time.Now())
	opts.Side = SideController
	res, err := Migrate(ctx, db, opts, set, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Applied) == 0 || res.Applied[0].Number != 10 || res.Applied[0].Name != "audit_phases" {
		t.Fatalf("applied %+v, want 0010_audit_phases first", res.Applied)
	}
	if after := snapshot(); !slices.Equal(after, before) {
		t.Errorf("rows after the migration = %v, want %v", after, before)
	}
	var tableSQL, indexSQL string
	if err := db.Read().QueryRowContext(ctx, "SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'core_audit'").
		Scan(&tableSQL); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(strings.TrimSpace(tableSQL), "STRICT") {
		t.Errorf("core_audit is not STRICT: %s", tableSQL)
	}
	if err := db.Read().QueryRowContext(ctx,
		"SELECT sql FROM sqlite_master WHERE type = 'index' AND name = 'core_audit_host_epoch_seq' AND tbl_name = 'core_audit'").
		Scan(&indexSQL); err != nil {
		t.Fatalf("index core_audit_host_epoch_seq: %v", err)
	}
	if !strings.Contains(indexSQL, "UNIQUE") {
		t.Errorf("core_audit_host_epoch_seq is not unique: %s", indexSQL)
	}

	accepted := []struct{ id, phase, result string }{
		{"N1", "undo", "ok"}, {"N2", "resolve", "ok"}, {"N3", "release", "ok"},
		{"N4", "revert-watchdog", "error"}, {"N5", "revert", "override"}, {"N6", "logout", "ok"},
	}
	for i, a := range accepted {
		if err := exec(a.id, i+1, "E2", at, "user:alice", "H1", a.phase, "C3", nil, a.result, nil, nil); err != nil {
			t.Errorf("phase %s with result %s refused: %v", a.phase, a.result, err)
		}
	}
	refused := []struct {
		name string
		args []any
	}{
		{"unknown phase", []any{"R1", nil, "", at, "user:alice", nil, "bogus", "C3", nil, "ok", nil, nil}},
		{"unknown result", []any{"R2", nil, "", at, "user:alice", nil, "undo", "C3", nil, "partial", nil, nil}},
		{"duplicate host, epoch and seq", []any{"R3", 7, "E1", at, "system:recovery", "H1", "undo", "C2", nil, "ok", nil, nil}},
	}
	for _, r := range refused {
		if err := exec(r.args...); err == nil {
			t.Errorf("%s: accepted", r.name)
		}
	}
}

// surfacesRows lists a table's rows, each as one JSON array of columns, in a
// stable order.
func surfacesRows(t *testing.T, db *DB, query string) []string {
	t.Helper()
	rows, err := db.Read().QueryContext(context.Background(), query)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatal(err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// surfacesMigrate migrates db, built to side's migration previous, to the
// newest, and checks that 00<number>_platform_surfaces ran first and that
// core_changes.system reads 0 for lifecycleRows' change C1, accepts 1 and
// refuses 2.
func surfacesMigrate(t *testing.T, db *DB, side string, number int) {
	t.Helper()
	ctx := context.Background()
	set, err := CoreMigrations(side)
	if err != nil {
		t.Fatal(err)
	}
	opts := migrateOpts(t, "w0b", time.Now())
	opts.Side = side
	res, err := Migrate(ctx, db, opts, set, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Applied) == 0 || res.Applied[0].Number != number || res.Applied[0].Name != "platform_surfaces" {
		t.Fatalf("applied %+v, want %04d_platform_surfaces first", res.Applied, number)
	}
	var system int
	if err := db.Read().QueryRowContext(ctx, "SELECT system FROM core_changes WHERE id = 'C1'").Scan(&system); err != nil || system != 0 {
		t.Errorf("system of the old change = %d, %v; want 0", system, err)
	}
	if _, err := db.Writer().ExecContext(ctx, "UPDATE core_changes SET system = 1 WHERE id = 'C1'"); err != nil {
		t.Errorf("system = 1 refused: %v", err)
	}
	if _, err := db.Writer().ExecContext(ctx, "UPDATE core_changes SET system = 2 WHERE id = 'C1'"); err == nil {
		t.Error("system = 2 accepted")
	}
}

func TestAgentPlatformSurfacesMigration(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	opts := migrateOpts(t, "w0a", time.Now())
	opts.Side = SideAgent
	if _, err := Migrate(ctx, db, opts, coreSetUpTo(t, SideAgent, 6), nil); err != nil {
		t.Fatal(err)
	}
	lifecycleRows(t, db)
	const at = "2026-10-22T00:00:00.000000000Z"
	insert := "INSERT INTO core_owned_files (path, module, kind, block_id, created_at) VALUES (?, ?, ?, ?, ?)"
	exec := func(path, kind, blockID string) error {
		_, err := db.Writer().ExecContext(ctx, insert, path, "demo", kind, blockID, at)
		return err
	}
	for _, r := range []struct{ path, kind, blockID string }{
		{"/etc/demo.conf", "file", ""}, {"/etc/hosts", "block", "demo-hosts"}, {"/var/lib/demo", "dir", ""},
		{"darkpanel-demo", "user", ""}, {"/etc/systemd/system/darkpanel-demo.service", "unit", ""},
	} {
		if err := exec(r.path, r.kind, r.blockID); err != nil {
			t.Fatalf("owned %s row: %v", r.kind, err)
		}
	}
	const owned = `SELECT json_array(path, module, kind, block_id, created_at) FROM core_owned_files
		ORDER BY path, module, block_id`
	before := surfacesRows(t, db, owned)

	surfacesMigrate(t, db, SideAgent, 7)

	if after := surfacesRows(t, db, owned); !slices.Equal(after, before) {
		t.Errorf("owned rows after the migration = %v, want %v", after, before)
	}
	var tableSQL string
	if err := db.Read().QueryRowContext(ctx, "SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'core_owned_files'").
		Scan(&tableSQL); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(strings.TrimSpace(tableSQL), "STRICT") {
		t.Errorf("core_owned_files is not STRICT: %s", tableSQL)
	}
	if err := exec("/var/lib/darkpanel/agent/demo-debs", "managed-dir", ""); err != nil {
		t.Errorf("kind managed-dir refused: %v", err)
	}
	if err := exec("/var/lib/darkpanel-demo", "service-dir", ""); err != nil {
		t.Errorf("kind service-dir refused: %v", err)
	}
	refused := []struct{ name, path, kind, blockID string }{
		{"unknown kind", "/run/demo.sock", "socket", ""},
		{"block without a block id", "/etc/fstab", "block", ""},
		{"managed-dir with a block id", "/var/lib/demo-cache", "managed-dir", "x"},
		{"duplicate path, module and block id", "/etc/demo.conf", "file", ""},
	}
	for _, r := range refused {
		if err := exec(r.path, r.kind, r.blockID); err == nil {
			t.Errorf("%s: accepted", r.name)
		}
	}
}

func TestControllerPlatformSurfacesMigration(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	opts := migrateOpts(t, "w0a", time.Now())
	opts.Side = SideController
	if _, err := Migrate(ctx, db, opts, coreSetUpTo(t, SideController, 10), nil); err != nil {
		t.Fatal(err)
	}
	lifecycleRows(t, db)
	const at = "2026-10-22T00:00:00.000000000Z"
	insert := `INSERT INTO core_audit (id, seq, epoch, at, actor, host_id, action, version, phase, change_id, input_json,
		result, error_code, source) VALUES (?, ?, ?, ?, ?, ?, 'fix.item.add', 1, ?, ?, ?, ?, ?, ?)`
	exec := func(args ...any) error {
		_, err := db.Writer().ExecContext(ctx, insert, args...)
		return err
	}
	for _, args := range [][]any{
		{"A1", nil, "", at, "user:alice", nil, "apply", "C1", `{"name":"a"}`, "ok", nil, "127.0.0.1"},
		{"A2", 7, "E1", at, "system:recovery", "H1", "interrupt", "C2", nil, "error", "core.interrupted", nil},
		{"A3", 8, "E1", at, "user:alice", "H1", "undo", "C2", nil, "ok", nil, "192.0.2.7"},
		{"A4", 9, "E1", at, "user:alice", "H1", "revert", "C2", nil, "override", nil, nil},
	} {
		if err := exec(args...); err != nil {
			t.Fatalf("audit row %v: %v", args[0], err)
		}
	}
	const audit = `SELECT json_array(id, seq, epoch, at, actor, host_id, action, version, phase, change_id, input_json,
		result, error_code, source) FROM core_audit ORDER BY id`
	before := surfacesRows(t, db, audit)

	surfacesMigrate(t, db, SideController, 11)

	if after := surfacesRows(t, db, audit); !slices.Equal(after, before) {
		t.Errorf("audit rows after the migration = %v, want %v", after, before)
	}
	var tableSQL, indexSQL string
	if err := db.Read().QueryRowContext(ctx, "SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'core_audit'").
		Scan(&tableSQL); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(strings.TrimSpace(tableSQL), "STRICT") {
		t.Errorf("core_audit is not STRICT: %s", tableSQL)
	}
	if err := db.Read().QueryRowContext(ctx,
		"SELECT sql FROM sqlite_master WHERE type = 'index' AND name = 'core_audit_host_epoch_seq' AND tbl_name = 'core_audit'").
		Scan(&indexSQL); err != nil {
		t.Fatalf("index core_audit_host_epoch_seq: %v", err)
	}
	if !strings.Contains(indexSQL, "UNIQUE") {
		t.Errorf("core_audit_host_epoch_seq is not unique: %s", indexSQL)
	}
	// The change watcher's query reads core_changes through the new index.
	var node, parent, notUsed int
	var plan string
	if err := db.Read().QueryRowContext(ctx, "EXPLAIN QUERY PLAN SELECT id FROM core_changes WHERE updated_at > ?", at).
		Scan(&node, &parent, &notUsed, &plan); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan, "USING INDEX core_changes_updated") {
		t.Errorf("query plan %q, want it to use core_changes_updated", plan)
	}
	accepted := []struct{ id, phase, result string }{
		{"N1", "reveal", "ok"}, {"N2", "uninstall-abort", "ok"}, {"N3", "release", "ok"}, {"N4", "revert-watchdog", "error"},
	}
	for i, a := range accepted {
		if err := exec(a.id, i+1, "E2", at, "user:alice", "H1", a.phase, nil, nil, a.result, nil, nil); err != nil {
			t.Errorf("phase %s refused: %v", a.phase, err)
		}
	}
	refused := []struct {
		name string
		args []any
	}{
		{"unknown phase", []any{"R1", nil, "", at, "user:alice", nil, "bogus", nil, nil, "ok", nil, nil}},
		{"unknown result", []any{"R2", nil, "", at, "user:alice", nil, "reveal", nil, nil, "partial", nil, nil}},
		{"duplicate host, epoch and seq", []any{"R3", 7, "E1", at, "system:recovery", "H1", "reveal", nil, nil, "ok", nil, nil}},
	}
	for _, r := range refused {
		if err := exec(r.args...); err == nil {
			t.Errorf("%s: accepted", r.name)
		}
	}
}

func TestW10AuServicePhasesMigration(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	if _, err := Migrate(ctx, db, migrateOpts(t, "w9", time.Now()), coreSetUpTo(t, SideController, 14), nil); err != nil {
		t.Fatal(err)
	}
	const at = "2026-11-06T00:00:00.000000000Z"
	insert := `INSERT INTO core_audit (id, seq, epoch, at, actor, host_id, action, version, phase, change_id, input_json,
		result, error_code, source) VALUES (?, ?, ?, ?, ?, ?, 'fix.item.add', 1, ?, ?, ?, ?, ?, ?)`
	exec := func(args ...any) error {
		_, err := db.Writer().ExecContext(ctx, insert, args...)
		return err
	}
	for _, args := range [][]any{
		{"A1", nil, "", at, "user:alice", nil, "apply", "C1", `{"name":"a"}`, "ok", nil, "127.0.0.1"},
		{"A2", 7, "E1", at, "system:recovery", "H1", "interrupt", "C2", nil, "error", "core.interrupted", nil},
		{"A3", 8, "E1", at, "user:alice", "H1", "reveal", "C2", nil, "ok", nil, "192.0.2.7"},
		{"A4", 9, "E1", at, "user:alice", "H1", "revert", "C2", nil, "override", nil, nil},
	} {
		if err := exec(args...); err != nil {
			t.Fatalf("audit row %v: %v", args[0], err)
		}
	}
	for i, phase := range []string{"check", "delete"} {
		if err := exec(fmt.Sprintf("B%d", i), nil, "", at, "system:fix.service", nil, phase, nil, nil, "ok", nil, nil); err == nil {
			t.Fatalf("phase %s was accepted before the migration", phase)
		}
	}
	const audit = `SELECT json_array(id, seq, epoch, at, actor, host_id, action, version, phase, change_id, input_json,
		result, error_code, source) FROM core_audit ORDER BY id`
	before := surfacesRows(t, db, audit)

	set, err := CoreMigrations(SideController)
	if err != nil {
		t.Fatal(err)
	}
	res, err := Migrate(ctx, db, migrateOpts(t, "w10a", time.Now()), set, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Applied) == 0 || res.Applied[0].Number != 15 || res.Applied[0].Name != "audit_service_phases" {
		t.Fatalf("applied %+v, want 0015_audit_service_phases first", res.Applied)
	}
	if after := surfacesRows(t, db, audit); !slices.Equal(after, before) {
		t.Errorf("audit rows after the migration = %v, want %v", after, before)
	}
	var tableSQL, indexSQL string
	if err := db.Read().QueryRowContext(ctx, "SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'core_audit'").
		Scan(&tableSQL); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(strings.TrimSpace(tableSQL), "STRICT") {
		t.Errorf("core_audit is not STRICT: %s", tableSQL)
	}
	if err := db.Read().QueryRowContext(ctx,
		"SELECT sql FROM sqlite_master WHERE type = 'index' AND name = 'core_audit_host_epoch_seq' AND tbl_name = 'core_audit'").
		Scan(&indexSQL); err != nil {
		t.Fatalf("index core_audit_host_epoch_seq: %v", err)
	}
	if !strings.Contains(indexSQL, "UNIQUE") {
		t.Errorf("core_audit_host_epoch_seq is not unique: %s", indexSQL)
	}

	phases := []string{
		"apply", "confirm", "revert", "recover", "interrupt", "login", "logout", "undo", "resolve", "release",
		"revert-watchdog", "reveal", "uninstall-abort", "check", "delete",
	}
	for i, phase := range phases {
		if err := exec(fmt.Sprintf("N%02d", i), i+1, "E2", at, "system:fix.service", "H1", phase, nil, nil, "ok", nil, nil); err != nil {
			t.Errorf("phase %s refused: %v", phase, err)
		}
	}
	if err := exec("N90", 90, "E2", at, "system:fix.service", "H1", "check", nil, nil, "error", "fix.failed", nil); err != nil {
		t.Errorf("phase check with result error refused: %v", err)
	}
	if err := exec("N91", 91, "E2", at, "user:alice", "H1", "revert", nil, nil, "override", nil, nil); err != nil {
		t.Errorf("result override refused: %v", err)
	}
	refused := []struct {
		name string
		args []any
	}{
		{"unknown phase", []any{"R1", nil, "", at, "system:fix.service", nil, "bogus", nil, nil, "ok", nil, nil}},
		{"unknown result", []any{"R2", nil, "", at, "system:fix.service", nil, "check", nil, nil, "partial", nil, nil}},
		{"duplicate host, epoch and seq", []any{"R3", 7, "E1", at, "system:fix.service", "H1", "delete", nil, nil, "ok", nil, nil}},
	}
	for _, r := range refused {
		if err := exec(r.args...); err == nil {
			t.Errorf("%s: accepted", r.name)
		}
	}
}

func TestControllerListenersMigration(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	opts := migrateOpts(t, "w0b", time.Now())
	opts.Side = SideController
	if _, err := Migrate(ctx, db, opts, coreSetUpTo(t, SideController, 11), nil); err != nil {
		t.Fatal(err)
	}
	set, err := CoreMigrations(SideController)
	if err != nil {
		t.Fatal(err)
	}
	opts = migrateOpts(t, "w0c", time.Now())
	res, err := Migrate(ctx, db, opts, set, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Applied) == 0 || res.Applied[0].Number != 12 || res.Applied[0].Name != "listeners" {
		t.Fatalf("applied %+v, want 0012_listeners first", res.Applied)
	}
	var tableSQL string
	if err := db.Read().QueryRowContext(ctx, "SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'core_listeners'").
		Scan(&tableSQL); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(strings.TrimSpace(tableSQL), "STRICT") {
		t.Errorf("core_listeners is not STRICT: %s", tableSQL)
	}
	const at = "2026-10-23T00:00:00.000000000Z"
	insert := `INSERT INTO core_listeners (id, address, port, allowed_peer, client_header, public_host, change_id, state,
		created_at, updated_at) VALUES (?, '172.31.255.1', ?, '172.31.255.2', ?, 'panel.example.com', 'C1', ?, ?, ?)`
	exec := func(id string, port int, header, state string) error {
		_, err := db.Writer().ExecContext(ctx, insert, id, port, header, state, at, at)
		return err
	}
	for i, a := range []struct{ header, state string }{
		{"X-Darkpanel-Client", "open"}, {"Cf-Connecting-IP", "revoked"}, {"X-Darkpanel-Client", "closed"},
	} {
		if err := exec("L"+strconv.Itoa(i), 9443, a.header, a.state); err != nil {
			t.Errorf("header %s state %s refused: %v", a.header, a.state, err)
		}
	}
	refused := []struct {
		name          string
		port          int
		header, state string
	}{
		{"unknown header", 9443, "X-Forwarded-For", "open"},
		{"unknown state", 9443, "X-Darkpanel-Client", "paused"},
		{"port 0", 0, "X-Darkpanel-Client", "open"},
		{"port 65536", 65536, "X-Darkpanel-Client", "open"},
	}
	for i, r := range refused {
		if err := exec("R"+strconv.Itoa(i), r.port, r.header, r.state); err == nil {
			t.Errorf("%s: accepted", r.name)
		}
	}
	if err := exec("L0", 9443, "X-Darkpanel-Client", "open"); err == nil {
		t.Error("a duplicate id was accepted")
	}
}

// rqRolloutStates are the states core_rollouts.state accepts once migration
// 0013 has run, and the enum of the rollout view's state.
var rqRolloutStates = []string{"running", "draining", "quarantined", "succeeded", "failed", "cancelled"}

const rqAt = "2026-11-04T00:00:00.000000000Z"

const (
	rqRolloutRows = `SELECT json_array(id, version, channel, state, outcome, error_code, error_message, change_id,
		created_at, updated_at) FROM core_rollouts ORDER BY id`
	rqHostRows = `SELECT json_array(rollout_id, host_id, position, state, plan_id, apply_sent_at, operation_id,
		error_code, error_message, followed_at) FROM core_rollout_hosts ORDER BY rollout_id, host_id`
)

// rqSeed fills a database migrated to 0012 with four rollouts, one of them
// active in state active, and eight hosts in every rollout host state.
func rqSeed(t *testing.T, db *DB, active string) {
	t.Helper()
	ctx := context.Background()
	activeOutcome := ""
	if active == "draining" {
		activeOutcome = "failed"
	}
	for _, r := range []struct{ id, state, outcome, code, message, change string }{
		{"RO1", "succeeded", "", "", "", "C1"},
		{"RO2", "failed", "failed", "update.failed", "host H2 did not commit", ""},
		{"RO3", "cancelled", "cancelled", "", "", ""},
		{"RO4", active, activeOutcome, "", "", "C2"},
	} {
		if _, err := db.Writer().ExecContext(ctx, `INSERT INTO core_rollouts (id, version, channel, state, outcome,
			error_code, error_message, change_id, created_at, updated_at)
			VALUES (?, '0.2.0', 'stable', ?, NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, ''), ?, ?)`,
			r.id, r.state, r.outcome, r.code, r.message, r.change, rqAt, rqAt); err != nil {
			t.Fatalf("rollout %s: %v", r.id, err)
		}
	}
	for _, h := range []struct {
		rollout, host string
		position      int
		state         string
		plan, op      string
		code, message string
	}{
		{"RO1", "H1", 0, "committed", "P1", "OP1", "", ""},
		{"RO1", "H2", 1, "skipped", "", "", "", ""},
		{"RO2", "H1", 0, "committed", "P2", "OP2", "", ""},
		{"RO2", "H2", 1, "failed", "P3", "OP3", "update.timeout", "the update did not finish"},
		{"RO2", "H3", 2, "skipped", "", "", "", ""},
		{"RO3", "H1", 0, "waiting", "", "", "", ""},
		{"RO4", "H1", 0, "updating", "P4", "OP4", "", ""},
		{"RO4", "H2", 1, "waiting", "", "", "", ""},
	} {
		sent := ""
		if h.plan != "" {
			sent = rqAt
		}
		if _, err := db.Writer().ExecContext(ctx, `INSERT INTO core_rollout_hosts (rollout_id, host_id, position, state,
			plan_id, apply_sent_at, operation_id, error_code, error_message, followed_at)
			VALUES (?, ?, ?, ?, NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, ''))`,
			h.rollout, h.host, h.position, h.state, h.plan, sent, h.op, h.code, h.message, sent); err != nil {
			t.Fatalf("host %s of %s: %v", h.host, h.rollout, err)
		}
	}
}

// rqCount runs a query that returns one integer.
func rqCount(t *testing.T, db *DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := db.Read().QueryRowContext(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func TestRqRestoreQuarantineMigration(t *testing.T) {
	for _, active := range []string{"running", "draining"} {
		t.Run(active, func(t *testing.T) {
			ctx := context.Background()
			db := openTemp(t)
			opts := migrateOpts(t, "w7", time.Now())
			opts.Side = SideController
			if _, err := Migrate(ctx, db, opts, coreSetUpTo(t, SideController, 12), nil); err != nil {
				t.Fatal(err)
			}
			lifecycleRows(t, db)
			rqSeed(t, db, active)
			rolloutsBefore, hostsBefore := surfacesRows(t, db, rqRolloutRows), surfacesRows(t, db, rqHostRows)
			if len(rolloutsBefore) != 4 || len(hostsBefore) != 8 {
				t.Fatalf("seeded %d rollouts and %d hosts, want 4 and 8", len(rolloutsBefore), len(hostsBefore))
			}

			set, err := CoreMigrations(SideController)
			if err != nil {
				t.Fatal(err)
			}
			res, err := Migrate(ctx, db, migrateOpts(t, "w7a", time.Now()), set, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Applied) == 0 || res.Applied[0].Number != 13 || res.Applied[0].Name != "restore_quarantine" {
				t.Fatalf("applied %+v, want 0013_restore_quarantine first", res.Applied)
			}

			// Rows, integrity and shape.
			if after := surfacesRows(t, db, rqRolloutRows); !slices.Equal(after, rolloutsBefore) {
				t.Errorf("rollouts after the migration = %v, want %v", after, rolloutsBefore)
			}
			if after := surfacesRows(t, db, rqHostRows); !slices.Equal(after, hostsBefore) {
				t.Errorf("rollout hosts after the migration = %v, want %v", after, hostsBefore)
			}
			if n := rqCount(t, db, `SELECT count(*) FROM core_rollouts WHERE quarantined_from IS NOT NULL`); n != 0 {
				t.Errorf("%d migrated rollouts carry quarantined_from, want none", n)
			}
			violations, err := db.Read().QueryContext(ctx, "PRAGMA foreign_key_check")
			if err != nil {
				t.Fatal(err)
			}
			if violations.Next() {
				t.Error("PRAGMA foreign_key_check reports a violation")
			}
			if err := violations.Close(); err != nil {
				t.Fatal(err)
			}
			var integrity string
			if err := db.Read().QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&integrity); err != nil || integrity != "ok" {
				t.Errorf("PRAGMA integrity_check = %q, %v; want ok", integrity, err)
			}
			for _, table := range []string{"core_rollouts", "core_rollout_hosts"} {
				var tableSQL string
				if err := db.Read().QueryRowContext(ctx, "SELECT sql FROM sqlite_master WHERE type = 'table' AND name = ?", table).
					Scan(&tableSQL); err != nil {
					t.Fatalf("table %s: %v", table, err)
				}
				if !strings.HasSuffix(strings.TrimSpace(tableSQL), "STRICT") {
					t.Errorf("%s is not STRICT: %s", table, tableSQL)
				}
			}
			if n := rqCount(t, db, `SELECT count(*) FROM sqlite_master WHERE name LIKE '%\_new' ESCAPE '\'`); n != 0 {
				t.Errorf("%d leftover _new objects", n)
			}
			var parent, from, to, onDelete string
			if err := db.Read().QueryRowContext(ctx,
				`SELECT "table", "from", "to", on_delete FROM pragma_foreign_key_list('core_rollout_hosts')`).
				Scan(&parent, &from, &to, &onDelete); err != nil {
				t.Fatal(err)
			}
			if parent != "core_rollouts" || from != "rollout_id" || to != "id" || onDelete != "CASCADE" {
				t.Errorf("core_rollout_hosts references %s(%s) from %s ON DELETE %s, want core_rollouts(id) from rollout_id ON DELETE CASCADE",
					parent, to, from, onDelete)
			}
			for _, ix := range []struct {
				table, name     string
				unique, partial int
			}{
				{"core_rollouts", "core_rollouts_one_active", 1, 1},
				{"core_rollouts", "core_rollouts_created", 0, 0},
				{"core_rollout_hosts", "core_rollout_hosts_one_updating", 1, 1},
			} {
				var unique, partial int
				if err := db.Read().QueryRowContext(ctx, `SELECT "unique", partial FROM pragma_index_list(?) WHERE name = ?`,
					ix.table, ix.name).Scan(&unique, &partial); err != nil {
					t.Errorf("index %s: %v", ix.name, err)
					continue
				}
				if unique != ix.unique || partial != ix.partial {
					t.Errorf("index %s unique %d partial %d, want %d and %d", ix.name, unique, partial, ix.unique, ix.partial)
				}
			}

			// A quarantined rollout is not active; the one-active index still
			// refuses a second running or draining rollout beside RO4.
			insert := func(id, state, outcome, quarantinedFrom string) error {
				_, err := db.Writer().ExecContext(ctx, `INSERT INTO core_rollouts (id, version, channel, state, outcome,
					quarantined_from, created_at, updated_at) VALUES (?, '0.3.0', 'stable', ?, NULLIF(?, ''), NULLIF(?, ''), ?, ?)`,
					id, state, outcome, quarantinedFrom, rqAt, rqAt)
				return err
			}
			if err := insert("Q1", "quarantined", "", "running"); err != nil {
				t.Errorf("a quarantined rollout beside an active one: %v", err)
			}
			if err := insert("Q2", "quarantined", "failed", "draining"); err != nil {
				t.Errorf("a second quarantined rollout: %v", err)
			}
			var kept string
			if err := db.Read().QueryRowContext(ctx, "SELECT quarantined_from FROM core_rollouts WHERE id = 'Q2'").Scan(&kept); err != nil || kept != "draining" {
				t.Errorf("quarantined_from of Q2 = %q, %v; want draining", kept, err)
			}
			refused := []struct{ name, state, outcome string }{
				{"a second running rollout", "running", ""},
				{"a second draining rollout", "draining", "failed"},
				{"an unknown state", "paused", ""},
				{"an unknown outcome", "succeeded", "bogus"},
			}
			for i, r := range refused {
				if err := insert("X"+strconv.Itoa(i), r.state, r.outcome, ""); err == nil {
					t.Errorf("%s: accepted", r.name)
				}
			}

			// The host table keeps its constraints and its reference.
			host := func(rollout, host string, position int, state string) error {
				_, err := db.Writer().ExecContext(ctx, `INSERT INTO core_rollout_hosts (rollout_id, host_id, position, state)
					VALUES (?, ?, ?, ?)`, rollout, host, position, state)
				return err
			}
			if err := host("Q1", "H1", 0, "updating"); err != nil {
				t.Errorf("a first updating host: %v", err)
			}
			hostRefused := []struct {
				name, rollout, host string
				position            int
				state               string
			}{
				{"a second updating host", "Q1", "H2", 1, "updating"},
				{"a repeated position", "Q1", "H3", 0, "waiting"},
				{"a repeated host", "Q1", "H1", 2, "waiting"},
				{"a negative position", "Q1", "H4", -1, "waiting"},
				{"an unknown host state", "Q1", "H5", 3, "paused"},
				{"an unknown rollout", "NOPE", "H1", 0, "waiting"},
			}
			for _, r := range hostRefused {
				if err := host(r.rollout, r.host, r.position, r.state); err == nil {
					t.Errorf("%s: accepted", r.name)
				}
			}

			// Deleting a rollout still deletes its hosts and only its hosts.
			if _, err := db.Writer().ExecContext(ctx, "DELETE FROM core_rollouts WHERE id = 'RO1'"); err != nil {
				t.Fatal(err)
			}
			for rollout, want := range map[string]int{"RO1": 0, "RO2": 3, "RO3": 1, "RO4": 2, "Q1": 1} {
				if n := rqCount(t, db, "SELECT count(*) FROM core_rollout_hosts WHERE rollout_id = ?", rollout); n != want {
					t.Errorf("hosts of %s after deleting RO1 = %d, want %d", rollout, n, want)
				}
			}
			if _, err := db.Writer().ExecContext(ctx, "DELETE FROM core_rollouts"); err != nil {
				t.Fatal(err)
			}
			if n := rqCount(t, db, "SELECT count(*) FROM core_rollout_hosts"); n != 0 {
				t.Errorf("%d host rows are left after every rollout was deleted", n)
			}

			// Every state of the view is stored, and the draining rule holds.
			for _, state := range rqRolloutStates {
				outcome := ""
				if state == "draining" {
					outcome = "failed"
				}
				if err := insert("S-"+state, state, outcome, ""); err != nil {
					t.Errorf("state %s refused: %v", state, err)
				}
				if _, err := db.Writer().ExecContext(ctx, "DELETE FROM core_rollouts WHERE id = ?", "S-"+state); err != nil {
					t.Fatal(err)
				}
			}
			if err := insert("D1", "draining", "", ""); err == nil {
				t.Error("a draining rollout without an outcome was accepted")
			}
			if err := insert("A1", "running", "", ""); err != nil {
				t.Errorf("a running rollout with none active: %v", err)
			}
			if err := insert("A2", "running", "", ""); err == nil {
				t.Error("a second running rollout was accepted")
			}

			// core_changes remembers the state a restore quarantined a change from.
			var changeFrom sql.NullString
			if err := db.Read().QueryRowContext(ctx, "SELECT quarantined_from FROM core_changes WHERE id = 'C1'").Scan(&changeFrom); err != nil || changeFrom.Valid {
				t.Errorf("quarantined_from of the old change = %v, %v; want NULL", changeFrom, err)
			}
			if _, err := db.Writer().ExecContext(ctx,
				"UPDATE core_changes SET state = 'quarantined', quarantined_from = 'applying' WHERE id = 'C1'"); err != nil {
				t.Fatal(err)
			}
			if err := db.Read().QueryRowContext(ctx, "SELECT quarantined_from FROM core_changes WHERE id = 'C1'").Scan(&changeFrom); err != nil ||
				changeFrom.String != "applying" {
				t.Errorf("quarantined_from after the update = %v, %v; want applying", changeFrom, err)
			}
		})
	}
}

// TestRqRolloutViewListsEveryStoredState: the committed snapshot of the
// rollout view enumerates the states the table accepts, so a rollout in
// restore quarantine can be listed.
func TestRqRolloutViewListsEveryStoredState(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "schemas", "core.update.rollouts", "v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	var snapshot struct {
		Output struct {
			Defs struct {
				Rollout struct {
					Properties struct {
						State struct {
							Enum []string `json:"enum"`
						} `json:"state"`
					} `json:"properties"`
				} `json:"Rollout"`
			} `json:"$defs"`
		} `json:"output"`
	}
	if err := json.Unmarshal(data, &snapshot); err != nil {
		t.Fatal(err)
	}
	got := slices.Sorted(slices.Values(snapshot.Output.Defs.Rollout.Properties.State.Enum))
	if want := slices.Sorted(slices.Values(rqRolloutStates)); !slices.Equal(got, want) {
		t.Errorf("the rollout view's state enum = %v, want %v", got, want)
	}
}

func TestRtCompositeRetiresMigration(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	opts := migrateOpts(t, "w8", time.Now())
	opts.Side = SideController
	if _, err := Migrate(ctx, db, opts, coreSetUpTo(t, SideController, 13), nil); err != nil {
		t.Fatal(err)
	}
	lifecycleRows(t, db)
	const at = "2026-11-04T00:00:00.000000000Z"
	const step = `INSERT INTO core_composite_steps (change_id, step_id, ordinal, host_id, action, input_template, state, updated_at%s)
		VALUES ('C1', ?, ?, 'H1', 'fix.item.add/v1', '{}', 'applied', ?%s)`
	if _, err := db.Writer().ExecContext(ctx, fmt.Sprintf(step, "", ""), "old", 0, at); err != nil {
		t.Fatal(err)
	}

	set, err := CoreMigrations(SideController)
	if err != nil {
		t.Fatal(err)
	}
	res, err := Migrate(ctx, db, migrateOpts(t, "w8a", time.Now()), set, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Applied) == 0 || res.Applied[0].Number != 14 || res.Applied[0].Name != "composite_retires" {
		t.Fatalf("applied %+v, want 0014_composite_retires first", res.Applied)
	}

	retires := func(id string) string {
		t.Helper()
		var got string
		if err := db.Read().QueryRowContext(ctx, `SELECT retires FROM core_composite_steps WHERE step_id = ?`, id).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := retires("old"); got != "" {
		t.Errorf("a step recorded before the migration retires %q, want the empty default", got)
	}
	if _, err := db.Writer().ExecContext(ctx, fmt.Sprintf(step, ", retires", ", ?"), "new", 1, at, "exp1"); err != nil {
		t.Fatal(err)
	}
	if got := retires("new"); got != "exp1" {
		t.Errorf("a step recorded with retires exp1 reads back %q", got)
	}
	if _, err := db.Writer().ExecContext(ctx, `UPDATE core_composite_steps SET retires = NULL WHERE step_id = 'new'`); err == nil {
		t.Error("a NULL retires was accepted")
	}
}

func TestAuditConsolePhasesMigration(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	if _, err := Migrate(ctx, db, migrateOpts(t, "m10", time.Now()), coreSetUpTo(t, SideController, 20), nil); err != nil {
		t.Fatal(err)
	}
	const at = "2026-11-27T00:00:00.000000000Z"
	insert := `INSERT INTO core_audit (id, seq, epoch, at, actor, host_id, action, version, phase, change_id, input_json,
		result, error_code, source) VALUES (?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?, ?, ?, ?)`
	exec := func(args ...any) error {
		_, err := db.Writer().ExecContext(ctx, insert, args...)
		return err
	}
	for _, args := range [][]any{
		{"A1", nil, "", at, "user:alice", nil, "fix.item.add", "apply", "C1", `{"name":"a"}`, "ok", nil, "127.0.0.1"},
		{"A2", 7, "E1", at, "system:fix.service", "H1", "fix.item.add", "check", nil, nil, "error", "fix.failed", nil},
	} {
		if err := exec(args...); err != nil {
			t.Fatalf("audit row %v: %v", args[0], err)
		}
	}
	phases := []string{"open", "close", "intent", "result"}
	for i, phase := range phases {
		if err := exec(fmt.Sprintf("B%d", i), nil, "", at, "user:alice", "H1", "console.terminal.open", phase, nil, nil, "ok", nil, nil); err == nil {
			t.Fatalf("phase %s was accepted before the migration", phase)
		}
	}
	const audit = `SELECT json_array(id, seq, epoch, at, actor, host_id, action, version, phase, change_id, input_json,
		result, error_code, source) FROM core_audit ORDER BY id`
	const indexes = "SELECT sql FROM sqlite_master WHERE type = 'index' AND tbl_name = 'core_audit' AND sql IS NOT NULL ORDER BY name"
	rowsBefore, indexesBefore := surfacesRows(t, db, audit), surfacesRows(t, db, indexes)

	res, err := Migrate(ctx, db, migrateOpts(t, "m11", time.Now()), coreSetUpTo(t, SideController, 21), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Applied) != 1 || res.Applied[0].Number != 21 || res.Applied[0].Name != "audit_console_phases" {
		t.Fatalf("applied %+v, want 0021_audit_console_phases alone", res.Applied)
	}
	if after := surfacesRows(t, db, audit); !slices.Equal(after, rowsBefore) {
		t.Errorf("audit rows after the migration = %v, want %v", after, rowsBefore)
	}
	if after := surfacesRows(t, db, indexes); !slices.Equal(after, indexesBefore) {
		t.Errorf("core_audit indexes after the migration = %v, want %v", after, indexesBefore)
	}
	for i, phase := range phases {
		if err := exec(fmt.Sprintf("N%d", i), i+1, "E2", at, "user:alice", "H1", "console.file.upload", phase, nil, `{"path":"/tmp/x"}`, "ok", nil, "192.0.2.7"); err != nil {
			t.Errorf("phase %s refused: %v", phase, err)
		}
	}
	if err := exec("R1", nil, "", at, "user:alice", "H1", "console.terminal.open", "bogus", nil, nil, "ok", nil, nil); err == nil {
		t.Error("an unknown phase was accepted after the migration")
	}
}

// Nothing deletes entries of the audit log, so who asks for those of one change
// must not read all of it.
func TestAuditLogIsReadByChange(t *testing.T) {
	db := migratedController(t)
	var node, parent, notUsed int
	var plan string
	if err := db.Read().QueryRow("EXPLAIN QUERY PLAN SELECT host_id, action FROM core_audit WHERE change_id = ?", "c1").
		Scan(&node, &parent, &notUsed, &plan); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan, "USING INDEX core_audit_change_id") {
		t.Errorf("query plan %q, want it to use core_audit_change_id", plan)
	}
}
