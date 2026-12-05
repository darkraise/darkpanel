package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/controller/audit"
	"github.com/darkraise/darkpanel/internal/controller/auth"
	"github.com/darkraise/darkpanel/internal/controller/coreactions"
	"github.com/darkraise/darkpanel/internal/controller/dispatch"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/core/schema"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/install"
	"github.com/darkraise/darkpanel/internal/modules"
	"github.com/darkraise/darkpanel/internal/registry"
	"github.com/darkraise/darkpanel/schemas"
)

// syncLog is a log buffer the server's goroutines may write together.
type syncLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *syncLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *syncLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// dbFiles returns the content of every file in db's directory, after a
// checkpoint, keyed by name.
func dbFiles(t *testing.T, db *store.DB) map[string][]byte {
	t.Helper()
	var seq int
	var name, path string
	if err := db.Read().QueryRow("PRAGMA database_list").Scan(&seq, &name, &path); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Writer().Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatal(err)
	}
	out := map[string][]byte{}
	err := filepath.WalkDir(filepath.Dir(path), func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p) //nolint:gosec // G304: a file below the test's temporary directory
		if err != nil {
			return err
		}
		out[p] = b
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestPasswordNeverOnController sets a password through the API with a real
// dispatcher, audit store and controller database in front of a fake agent,
// once applied and once with the plan left to expire: the password reaches
// the agent, and no API response, audit entry, log line or controller
// database file holds it.
func TestPasswordNeverOnController(t *testing.T) {
	const host = "h1"
	const marker = "PW-MARKER-7f3c1a"
	ctx := context.Background()
	db := controllerDB(t)
	clock := coretest.NewFakeClock(testStart)
	auditStore := audit.New(db, clock)
	authSvc := auth.New(db, coretest.Sealer{}, clock, auditStore, auth.Options{Params: testParams})
	at := testStart.UTC().Format("2006-01-02T15:04:05.000000000Z")
	for _, q := range []string{
		`INSERT INTO core_hosts (id, name, is_local, created_at) VALUES ('` + host + `', 'web', 0, '` + at + `')`,
		`INSERT INTO core_module_state (host_id, module_id, enabled, available, checked_at) VALUES ('` + host + `', 'users', 1, 1, '` + at + `')`,
	} {
		if _, err := db.Writer().Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}

	reg, err := registry.BuildWith(coreactions.Module(coreactions.Deps{Auth: authSvc, Audit: auditStore,
		Modules: modules.All(), Extra: registry.CoreActions(nil, ""), OwnedPaths: install.CoreOwnedPaths()}), nil)
	if err != nil {
		t.Fatal(err)
	}
	hashes, err := schemas.ActionHashes(reg, core.SideAgent)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var sent []string // the inputs the agent received
	plans := 0
	agent := &coretest.FakeAgent{
		HelloFunc: func(context.Context) (core.AgentHello, error) {
			return core.AgentHello{ProtocolVersion: 1, HostID: host, Modules: []core.ModuleStatus{{ID: "users", Version: 1, Available: true}},
				SchemaHashes: hashes}, nil
		},
		PlanFunc: func(_ context.Context, _ core.Principal, a core.ActionRef, input json.RawMessage, _ core.PlanOptions) (core.PlanView, error) {
			mu.Lock()
			defer mu.Unlock()
			sent = append(sent, string(input))
			plans++
			return core.PlanView{PlanID: fmt.Sprintf("plan%d", plans), HostID: host, Action: a.Name, Version: a.Version,
				InputHash: "hash", ExpiresAt: clock.Now().Add(15 * time.Minute)}, nil
		},
		ApplyFunc: func(_ context.Context, p core.Principal, planID string, _ core.ApplyOptions) (core.ChangeView, error) {
			if planID != "plan1" {
				return core.ChangeView{}, errcode.New(errcode.PlanExpired, "the plan expired; plan the change again")
			}
			return core.ChangeView{ID: "change1", HostID: host, Action: "users.password.set", Version: 1, Actor: p.Actor,
				Class: core.ClassCompensable, State: core.StateCompleted, CreatedAt: clock.Now(), UpdatedAt: clock.Now()}, nil
		},
	}
	clients := dispatch.NewStaticClients()
	clients.Add(host, agent)

	logs := &syncLog{}
	log := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	journal := &coretest.MemJournal{}
	agents := dispatch.NewHosts(dispatch.HostsConfig{DB: db, Registry: reg, Clients: clients, Clock: clock, Log: log})
	eng, err := lifecycle.New(lifecycle.Config{
		Side: core.SideController, Registry: reg, Validator: schema.NewValidator(), Journal: journal, Redact: schema.Redact,
		Base: core.Env{DB: db, Sealer: coretest.Sealer{}, Clock: clock, Log: log, Agents: agents},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(eng.Close)
	disp, err := dispatch.New(dispatch.Config{Registry: reg, Engine: eng, Hosts: agents, DB: db, Clock: clock, Log: log})
	if err != nil {
		t.Fatal(err)
	}
	srv, err := New(Config{Dispatcher: disp, Auth: authSvc, Registry: reg, WebCA: fakeWebCA{},
		SchemaVersion: func(context.Context) (int, error) { return 3, nil }, HostID: testHostID, UI: testUI,
		Log: log, Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	_, secret, err := authSvc.CreateUser(ctx, "admin", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	clock.Advance(auth.TOTPPeriod)
	code, err := auth.TOTPCode(secret, clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	admin, err := authSvc.ActivateUser(ctx, "admin", code)
	if err != nil {
		t.Fatal(err)
	}
	clock.Advance(auth.TOTPPeriod)
	if code, err = auth.TOTPCode(secret, clock.Now()); err != nil {
		t.Fatal(err)
	}
	login, err := authSvc.Login(ctx, auth.LoginRequest{Username: "admin", Password: testPassword, Code: code, Source: "192.0.2.10"})
	if err != nil {
		t.Fatal(err)
	}
	// stepUp opens the session's step-up window, which users.password.set
	// needs, with a fresh code.
	stepUp := func() {
		t.Helper()
		clock.Advance(auth.TOTPPeriod)
		code, err := auth.TOTPCode(secret, clock.Now())
		if err != nil {
			t.Fatal(err)
		}
		if err := authSvc.StepUp(ctx, core.Principal{Actor: "user:" + admin.ID, UserID: admin.ID}, login.SessionID, code); err != nil {
			t.Fatal(err)
		}
	}

	var bodies []string
	call := func(path, body string) {
		t.Helper()
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, withSession(request(http.MethodPost, path, body), login.SessionID, login.CSRFToken))
		bodies = append(bodies, rec.Body.String())
		if rec.Code != http.StatusOK && !strings.Contains(path, "apply") {
			t.Fatalf("POST %s: %d %s", path, rec.Code, rec.Body)
		}
	}
	plan := `{"input":{"name":"alice","password":"` + marker + `"}}`
	const base = "/api/v1/hosts/" + host + "/actions/users.password.set/v1/"
	stepUp()
	call(base+"plan", plan)
	call(base+"apply", `{"planId":"plan1"}`)
	call(base+"plan", plan)
	clock.Advance(time.Hour)
	stepUp()
	call(base+"apply", `{"planId":"plan2"}`)

	mu.Lock()
	if len(sent) != 2 || !strings.Contains(sent[0], marker) || !strings.Contains(sent[1], marker) {
		t.Fatalf("the agent received %q, want the password in both plans", sent)
	}
	mu.Unlock()
	for i, b := range bodies {
		if strings.Contains(b, marker) {
			t.Errorf("API response %d holds the password: %s", i, b)
		}
	}
	entries, err := json.Marshal(journal.Entries())
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(entries, []byte(marker)) {
		t.Errorf("the controller journal holds the password: %s", entries)
	}
	if strings.Contains(logs.String(), marker) {
		t.Errorf("the controller log holds the password:\n%s", logs.String())
	}
	// The fake agent journals nothing and no ingester runs, so these are only
	// the rows the controller writes itself; an agent's entry, which reaches
	// core_audit by ingestion of its journal, is not checked here.
	rows, err := db.Read().Query("SELECT action, COALESCE(input_json, '') FROM core_audit")
	if err != nil {
		t.Fatal(err)
	}
	audited := 0
	for rows.Next() {
		var action, input string
		if err := rows.Scan(&action, &input); err != nil {
			t.Fatal(err)
		}
		audited++
		if strings.Contains(input, marker) {
			t.Errorf("the audit entry of %s holds the password", action)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	_ = rows.Close()
	if audited == 0 {
		t.Error("the controller audited nothing, so the audit check proves nothing")
	}
	for name, b := range dbFiles(t, db) {
		if bytes.Contains(b, []byte(marker)) {
			t.Errorf("the controller database file %s holds the password", name)
		}
	}
}
