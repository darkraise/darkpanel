package controller_test

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/darkraise/darkpanel/internal/agent/runtime"
	"github.com/darkraise/darkpanel/internal/controller/audit"
	"github.com/darkraise/darkpanel/internal/controller/dispatch"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/ext"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/modules/monitors"
	"github.com/darkraise/darkpanel/internal/modules/monitors/check"
	"github.com/darkraise/darkpanel/internal/modules/monitors/controller"
	"github.com/darkraise/darkpanel/internal/platform"
)

// real gives e's controller its dispatcher, and host an agent. ingest copies the agent's journal into the audit log.
func (e *env) real(host string) (d *dispatch.Dispatcher, log *audit.Store, ingest func()) {
	e.Helper()
	reg, err := core.NewRegistry(monitors.Module())
	if err != nil {
		e.Fatal(err)
	}
	dir := e.TempDir()
	db, err := store.Open(e.Context(), filepath.Join(dir, "agent.db"))
	if err != nil {
		e.Fatal(err)
	}
	e.Cleanup(func() { _ = db.Close() })
	quiet := slog.New(slog.DiscardHandler)
	rt, err := runtime.Open(e.Context(), runtime.Config{DB: db, Sealer: coretest.Sealer{}, Clock: e.time, Log: quiet, Registry: reg, HostID: host,
		BinaryVersion: "test", BackupDir: filepath.Join(dir, "backups"), Exec: platform.NewRunner(nil), FilesTestMode: true})
	if err != nil {
		e.Fatal(err)
	}
	e.Cleanup(rt.Close)
	clients := dispatch.NewStaticClients()
	clients.Add(host, rt)
	hosts := dispatch.NewHosts(dispatch.HostsConfig{DB: e.db, Registry: reg, Clients: clients, Clock: e.time, Log: quiet})
	d, err = dispatch.New(dispatch.Config{Registry: reg, Engine: e.engine, Hosts: hosts, DB: e.db, Clock: e.time, Log: quiet, Version: "test"})
	if err != nil {
		e.Fatal(err)
	}
	log = audit.New(e.db, e.time)
	in := audit.NewIngester(audit.IngesterConfig{Store: log, Agents: hosts, Clock: e.time, Log: quiet})
	return d, log, func() {
		if err := in.IngestHost(e.Context(), host); err != nil {
			e.Error(err)
		}
	}
}

// TestTestLeavesATrace shows that a test by a person can be found in the audit log, without what may be a token.
func TestTestLeavesATrace(t *testing.T) {
	e := newEnv(t)
	d, log, ingest := e.real("web-1")
	controller.Services(ext.Deps{Dispatch: d})
	p := admin
	p.Source = "192.0.2.7"
	out := get[controller.TestOutput](e, p, "monitor.test", controller.TestInput{PlaceID: "web-1", Checks: []check.Check{
		{ID: "a", Kind: check.KindHTTP, Target: "http://127.0.0.1:1/t0ken?key=t0ken", ExpectText: "w0rd", TimeoutSeconds: 5},
		{ID: "b", Kind: check.KindTCP, Target: "127.0.0.1:1", TimeoutSeconds: 5}}})
	if out.Problem != "" || len(out.Results) != 2 || out.Results[0].Detail != "the connection was refused" {
		t.Fatalf("the test answers %s", short(out))
	}
	ingest()
	entries, _, err := log.List(t.Context(), core.AuditQuery{})
	if err != nil {
		t.Fatal(err)
	}
	const input = `{"identity":"test of 127.0.0.1:1, 127.0.0.1:1"}`
	if len(entries) != 1 || entries[0].Actor != admin.Actor || entries[0].HostID != "web-1" || entries[0].Action != "monitors.check.try" ||
		entries[0].Source != p.Source || entries[0].Result != "ok" || string(entries[0].Input) != input {
		t.Errorf("a test left %s, want one entry with %s", short(entries), input)
	}
	if own, _, _ := e.audit.List(t.Context(), core.AuditQuery{}); len(own) != 0 {
		t.Errorf("a test left %s beside that", short(own))
	}
	if raw := short(entries) + short(out); strings.Contains(raw, "t0ken") || strings.Contains(raw, "w0rd") {
		t.Errorf("a test repeats what may be a token: %s", raw)
	}
}

// TestChecksLeaveNoRecord takes a thousand checks of the schedule through a real dispatcher and a real agent.
func TestChecksLeaveNoRecord(t *testing.T) {
	// The target stands outside the bubble, where waiting for a connection does not hold up its time.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	synctest.Test(t, func(t *testing.T) {
		w := &wall{}
		w.set(time.Until(t0))
		e := newEnvAt(t, w)
		d, log, ingest := e.real("web-1")
		for i := range 200 {
			e.sql(`INSERT INTO monitors_monitors (id, name, kind, target, server_name, expect_status, expect_text, no_redirects, accept_untrusted, interval_s,
				timeout_s, down_after, up_after, cert_days, severity, place_id, created_at, updated_at)
				VALUES (?1, ?1, 'tcp', ?2, '', '', '', 0, 0, 30, 10, 3, 2, 0, 'critical', 'web-1', ?3, ?3)`, "m"+short(i), l.Addr().String(), t0.Unix())
		}
		e.sql(`INSERT INTO monitors_state (monitor, state, since) SELECT n, 'waiting', created_at FROM monitors_monitors`)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			done <- controller.RunService(ctx, ext.Deps{DB: e.db, Clock: w, Log: slog.New(slog.DiscardHandler), Dispatch: d}, func() bool { return true })
		}()
		time.Sleep(3 * time.Minute)
		cancel()
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
		if n, up := e.number(`SELECT count(*) FROM monitors_results WHERE code = 0`), e.number(`SELECT count(*) FROM monitors_state WHERE state = 'up'`); n < 1000 || up != 200 {
			t.Fatalf("%d checks passed, and %d monitors are up", n, up)
		}
		ingest()
		entries, _, err := log.List(t.Context(), core.AuditQuery{})
		if err != nil || len(entries) != 0 {
			t.Errorf("the checks left the audit entries %s, %v", short(entries), err)
		}
		if n := e.number(`SELECT (SELECT count(*) FROM core_changes) + (SELECT count(*) FROM core_plans) + (SELECT count(*) FROM core_plan_index) + (SELECT count(*) FROM core_effects)`); n != 0 {
			t.Errorf("the checks left %d plans and changes", n)
		}
	})
}
