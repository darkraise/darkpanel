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

	"github.com/coder/websocket"

	"github.com/darkraise/darkpanel/internal/agent/wire"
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

type arLogBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *arLogBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *arLogBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// arDBFileHolding returns the name of a file in the database's directory that
// holds needle, after a WAL checkpoint, or "".
func arDBFileHolding(t *testing.T, db *store.DB, needle string) (found string, files int) {
	t.Helper()
	var seq int
	var name, path string
	if err := db.Read().QueryRow("PRAGMA database_list").Scan(&seq, &name, &path); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Writer().Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatal(err)
	}
	err := filepath.WalkDir(filepath.Dir(path), func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p) //nolint:gosec // G304: a file in the test's temporary directory
		if err != nil {
			return err
		}
		files++
		if bytes.Contains(b, []byte(needle)) {
			found = p
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return found, files
}

func TestA5_TerminalTrafficLeavesNoTraceOnTheController(t *testing.T) {
	const typed = "QA-TYPED-MARKER-5d1e"
	const shown = "QA-OUTPUT-MARKER-8b42"
	r := newTermRig(t, false, 0)
	ws, agent, code := r.dial(r.admin, termHost, r.ticket(r.admin), nil)
	if code != "" {
		t.Fatalf("terminal refused: %s", code)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := ws.Write(ctx, websocket.MessageBinary, []byte(typed+"\n")); err != nil {
		t.Fatal(err)
	}
	_ = agent.SetReadDeadline(time.Now().Add(5 * time.Second))
	var got []byte
	for !bytes.Contains(got, []byte(typed)) {
		typ, p, err := wire.ReadFrame(agent)
		if err != nil {
			t.Fatalf("the agent never received the typed marker: %v", err)
		}
		if typ == wire.FrameData {
			got = append(got, p...)
		}
	}
	if err := wire.WriteFrame(agent, wire.FrameData, []byte(shown+"\r\n")); err != nil {
		t.Fatal(err)
	}
	var seen []byte
	for !bytes.Contains(seen, []byte(shown)) {
		_, p, err := ws.Read(ctx)
		if err != nil {
			t.Fatalf("the browser never received the output marker: %v", err)
		}
		seen = append(seen, p...)
	}
	_ = ws.Close(websocket.StatusNormalClosure, "")
	time.Sleep(300 * time.Millisecond)

	for _, marker := range []string{typed, shown} {
		if strings.Contains(r.h.log.String(), marker) {
			t.Errorf("the controller log holds %s:\n%s", marker, r.h.log.String())
		}
		entries, _, err := r.h.audit.List(context.Background(), core.AuditQuery{Limit: 1000})
		if err != nil {
			t.Fatal(err)
		}
		if b, _ := json.Marshal(entries); bytes.Contains(b, []byte(marker)) {
			t.Errorf("a controller audit entry holds %s", marker)
		}
		if f, n := arDBFileHolding(t, r.h.db, marker); f != "" {
			t.Errorf("the controller database file %s holds %s", f, marker)
		} else if n == 0 {
			t.Error("no controller database file found, so the check proves nothing")
		}
	}
}

func TestA6_PasswordSetLeavesNoTraceOnTheController(t *testing.T) {
	const host = "h1"
	const marker = "QA-PW-MARKER-3c9d1"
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
			t.Fatal(err)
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
	var received []string
	n := 0
	agent := &coretest.FakeAgent{
		HelloFunc: func(context.Context) (core.AgentHello, error) {
			return core.AgentHello{ProtocolVersion: 1, HostID: host, Modules: []core.ModuleStatus{{ID: "users", Version: 1, Available: true}},
				SchemaHashes: hashes}, nil
		},
		PlanFunc: func(_ context.Context, _ core.Principal, a core.ActionRef, input json.RawMessage, _ core.PlanOptions) (core.PlanView, error) {
			mu.Lock()
			defer mu.Unlock()
			received = append(received, string(input))
			n++
			return core.PlanView{PlanID: fmt.Sprintf("p%d", n), HostID: host, Action: a.Name, Version: a.Version,
				InputHash: "h", ExpiresAt: clock.Now().Add(15 * time.Minute)}, nil
		},
		ApplyFunc: func(_ context.Context, p core.Principal, planID string, _ core.ApplyOptions) (core.ChangeView, error) {
			if planID != "p1" {
				return core.ChangeView{}, errcode.New(errcode.PlanExpired, "the plan expired; plan the change again")
			}
			return core.ChangeView{ID: "c1", HostID: host, Action: "users.password.set", Version: 1, Actor: p.Actor,
				Class: core.ClassCompensable, State: core.StateCompleted, CreatedAt: clock.Now(), UpdatedAt: clock.Now()}, nil
		},
	}
	clients := dispatch.NewStaticClients()
	clients.Add(host, agent)
	logs := &arLogBuf{}
	log := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	agents := dispatch.NewHosts(dispatch.HostsConfig{DB: db, Registry: reg, Clients: clients, Clock: clock, Log: log})
	eng, err := lifecycle.New(lifecycle.Config{
		Side: core.SideController, Registry: reg, Validator: schema.NewValidator(), Journal: &coretest.MemJournal{}, Redact: schema.Redact,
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
		SchemaVersion: func(context.Context) (int, error) { return 3, nil }, HostID: testHostID, UI: testUI, Log: log, Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	totp := func(secret string) string {
		clock.Advance(auth.TOTPPeriod)
		c, err := auth.TOTPCode(secret, clock.Now())
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	_, secret, err := authSvc.CreateUser(ctx, "admin", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := authSvc.ActivateUser(ctx, "admin", totp(secret))
	if err != nil {
		t.Fatal(err)
	}
	login, err := authSvc.Login(ctx, auth.LoginRequest{Username: "admin", Password: testPassword, Code: totp(secret), Source: "192.0.2.10"})
	if err != nil {
		t.Fatal(err)
	}
	var bodies []string
	post := func(path, body string) {
		t.Helper()
		if err := authSvc.StepUp(ctx, core.Principal{Actor: "user:" + admin.ID, UserID: admin.ID}, login.SessionID, totp(secret)); err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, withSession(request(http.MethodPost, path, body), login.SessionID, login.CSRFToken))
		bodies = append(bodies, rec.Body.String())
		if rec.Code != http.StatusOK && !strings.HasSuffix(path, "/apply") {
			t.Fatalf("POST %s = %d %s", path, rec.Code, rec.Body)
		}
	}
	const base = "/api/v1/hosts/" + host + "/actions/users.password.set/v1/"
	body := `{"input":{"name":"alice","password":"` + marker + `"}}`
	post(base+"plan", body)
	post(base+"apply", `{"planId":"p1"}`)
	post(base+"plan", body)
	clock.Advance(time.Hour)
	post(base+"apply", `{"planId":"p2"}`)

	mu.Lock()
	if len(received) != 2 || !strings.Contains(received[0], marker) || !strings.Contains(received[1], marker) {
		t.Fatalf("the agent received %q; want the password in both plans", received)
	}
	mu.Unlock()
	for i, b := range bodies {
		if strings.Contains(b, marker) {
			t.Errorf("API response %d holds the password: %s", i, b)
		}
	}
	entries, _, err := auditStore.List(ctx, core.AuditQuery{Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) == 0 {
		t.Error("the controller audited nothing, so the audit check proves nothing")
	}
	if b, _ := json.Marshal(entries); bytes.Contains(b, []byte(marker)) {
		t.Errorf("a controller audit entry holds the password: %s", b)
	}
	if strings.Contains(logs.String(), marker) {
		t.Errorf("a controller log line holds the password:\n%s", logs.String())
	}
	if f, files := arDBFileHolding(t, db, marker); f != "" {
		t.Errorf("the controller database file %s holds the password", f)
	} else if files == 0 {
		t.Error("no controller database file found, so the check proves nothing")
	}
}

func TestA20_EveryRevocationTriggerSendsTheAgentAClose(t *testing.T) {
	for _, tc := range []struct {
		name    string
		proxied bool
		revoke  func(r *termRig, u termUser)
	}{
		{"sign-out", false, func(r *termRig, u termUser) {
			r.h.serve(withSession(request(http.MethodPost, "/api/v1/auth/logout", ""), u.session, u.csrf))
		}},
		{"user disabled", false, func(r *termRig, u termUser) {
			if _, err := r.h.auth.SetDisabled(context.Background(), u.name, true); err != nil {
				r.t.Fatal(err)
			}
		}},
		{"demoted to member", false, func(r *termRig, u termUser) {
			if _, err := r.h.auth.SetRole(context.Background(), u.name, auth.RoleMember); err != nil {
				r.t.Fatal(err)
			}
		}},
		{"console disabled", false, func(r *termRig, _ termUser) {
			r.h.disp.ModuleUsableFunc = func(context.Context, string, string) error {
				return errcode.New(errcode.ModuleUnavailable, "module console is disabled")
			}
		}},
		{"listener revoked", true, func(r *termRig, _ termUser) { close(r.revoke) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newTermRig(t, tc.proxied, 0)
			u := r.addUser("bob", auth.RoleAdmin)
			ws, agent, code := r.dial(u, termHost, r.ticket(u), nil)
			if code != "" {
				t.Fatal(code)
			}
			closed := make(chan error, 1)
			go func() {
				_ = agent.SetReadDeadline(time.Now().Add(10 * time.Second))
				for {
					typ, _, err := wire.ReadFrame(agent)
					if err != nil {
						closed <- err
						return
					}
					if typ == wire.FrameClose {
						closed <- nil
						return
					}
				}
			}()
			go func() { _, _, _ = ws.Read(context.Background()) }()
			tc.revoke(r, u)
			r.h.clock.Advance(SSERecheck)
			select {
			case err := <-closed:
				if err != nil {
					t.Errorf("the agent end got no close frame: %v", err)
				}
			case <-time.After(12 * time.Second):
				t.Error("the agent end got no close frame")
			}
		})
	}
}
