package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/controller/auth"
	"github.com/darkraise/darkpanel/internal/controller/coreactions"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/core/schema"
	"github.com/darkraise/darkpanel/internal/install"
	"github.com/darkraise/darkpanel/internal/modules"
	"github.com/darkraise/darkpanel/internal/modules/derp"
	"github.com/darkraise/darkpanel/internal/modules/monitors/check"
	"github.com/darkraise/darkpanel/internal/modules/tailscale"
	"github.com/darkraise/darkpanel/internal/registry"
)

// engineDispatcher serves reads through a real controller-side engine and
// everything else as the fake does.
type engineDispatcher struct {
	*coretest.FakeDispatcher
	eng *lifecycle.Engine
}

func (d engineDispatcher) Read(ctx context.Context, p core.Principal, _ string, a core.ActionRef, input json.RawMessage) (json.RawMessage, error) {
	return d.eng.Read(ctx, p, a, input)
}

func TestNoControllerReadLeaksAnotherHost(t *testing.T) {
	ctx := context.Background()
	db := controllerDB(t)
	clock := coretest.NewFakeClock(testStart)
	audit := &coretest.MemAudit{}
	authSvc := auth.New(db, coretest.Sealer{}, clock, audit, auth.Options{Params: testParams})

	at := testStart.UTC().Format("2006-01-02T15:04:05.000000000Z")
	placeOffline := strconv.Itoa(check.Number(check.PlaceOffline))
	for _, q := range []string{
		`INSERT INTO core_hosts (id, name, is_local, created_at, state) VALUES ('h-in', 'inside-host', 0, '` + at + `', 'enrolled')`,
		`INSERT INTO core_hosts (id, name, is_local, created_at, state) VALUES ('h-out', 'outside-host', 0, '` + at + `', 'enrolled')`,
		`INSERT INTO core_host_groups (id, name, created_at) VALUES ('G', 'inside', '` + at + `')`,
		`INSERT INTO core_host_group_members (group_id, host_id) VALUES ('G', 'h-in')`,
		// A rollout over both hosts that failed on h-out, whose error names
		// h-out, and one over h-out alone.
		`INSERT INTO core_rollouts (id, version, channel, state, outcome, error_code, error_message, created_at, updated_at)
			VALUES ('r-both', '1.2.0', 'stable', 'failed', 'failed', 'update.interrupted', 'host h-out: it broke', '` + at + `', '` + at + `')`,
		`INSERT INTO core_rollout_hosts (rollout_id, host_id, position, state) VALUES ('r-both', 'h-in', 0, 'committed')`,
		`INSERT INTO core_rollout_hosts (rollout_id, host_id, position, state, error_code, error_message)
			VALUES ('r-both', 'h-out', 1, 'failed', 'update.interrupted', 'it broke')`,
		`INSERT INTO core_rollouts (id, version, channel, state, created_at, updated_at)
			VALUES ('r-out', '1.2.0', 'stable', 'succeeded', '` + at + `', '` + at + `')`,
		`INSERT INTO core_rollout_hosts (rollout_id, host_id, position, state) VALUES ('r-out', 'h-out', 0, 'committed')`,
		`INSERT INTO derp_servers (host_id, mode, host_name, derper_version, unit_active, checked_at)
			VALUES ('h-in', 'ip', '192.0.2.1', 'v1.104.1', 1, '` + at + `')`,
		`INSERT INTO derp_servers (host_id, mode, host_name, derper_version, unit_active, checked_at)
			VALUES ('h-out', 'ip', '100.64.0.2', 'v1.104.1', 1, '` + at + `')`,
		// A firing alert of the seeded disk rule on each host.
		`INSERT INTO metrics_alerts (rule_id, host_id, subject, state, since, value)
			VALUES ('disk-almost-full', 'h-in', '/', 'firing', '2026-11-24T00:00:00Z', 93)`,
		`INSERT INTO metrics_alerts (rule_id, host_id, subject, state, since, value)
			VALUES ('disk-almost-full', 'h-out', '/', 'firing', '2026-11-24T00:00:00Z', 93)`,
		// Monitors of h-in, one checked from h-out, of h-out and of no host, whose state names the host that checks. Each
		// has an alert, and so has h-out itself.
		`INSERT INTO monitors_monitors (id, name, kind, target, server_name, expect_status, expect_text, no_redirects, accept_untrusted,
				interval_s, timeout_s, down_after, up_after, cert_days, severity, host_id, place_id, created_at, updated_at) VALUES
			('m-in', 'a', 'http', 'https://a.example.com/t0ken', '', '200-299', 'w0rd', 0, 0, 60, 10, 3, 2, 0, 'critical', 'h-in', 'h-in', 0, 0),
			('m-away', 'b', 'http', 'https://b.example.com/t0ken', '', '200-299', 'w0rd', 0, 0, 60, 10, 3, 2, 0, 'critical', 'h-in', 'h-out', 0, 0),
			('m-out', 'c', 'http', 'https://c.example.com/t0ken', '', '200-299', 'w0rd', 0, 0, 60, 10, 3, 2, 0, 'critical', 'h-out', 'h-in', 0, 0),
			('m-none', 'd', 'http', 'https://d.example.com/t0ken', '', '200-299', 'w0rd', 0, 0, 60, 10, 3, 2, 0, 'critical', NULL, 'h-in', 0, 0)`,
		`INSERT INTO monitors_state (monitor, state, reason, since) SELECT n, 'unmeasured', ` + placeOffline + `, 0 FROM monitors_monitors`,
		`INSERT INTO monitors_changes (monitor, at, state, reason) SELECT n, 0, 'unmeasured', ` + placeOffline + ` FROM monitors_monitors`,
		`INSERT INTO monitors_places (host_id, problem) VALUES ('h-out', ` + placeOffline + `)`,
		`INSERT INTO monitors_alerts (kind, ref, monitor, state, told, severity, level, detail, since, fired_at)
			SELECT 'down', id, n, 'firing', 'firing', 'critical', '', 'why', 0, 0 FROM monitors_monitors`,
		`INSERT INTO monitors_alerts (kind, ref, place_id, state, told, severity, level, detail, since, fired_at)
			VALUES ('cut_off', 'h-out', 'h-out', 'firing', 'firing', 'critical', 'cut_all', 'why', 0, 0)`,
		// A tunnel and a hostname, tied to no host, that only fleet principals see.
		`INSERT INTO cloudflare_tunnels (id, name, change_id, created_at) VALUES ('t-out', 'tunnel-outside-host', 'c-t', '` + at + `')`,
		`INSERT INTO cloudflare_hostnames (hostname, tunnel_id, service, phase, change_id, updated_at)
			VALUES ('outside-host.example.com', 't-out', 'http://192.0.2.9:80', 'active', 'c-h', '` + at + `')`,
		// A security check of each host, which has the module on: a finding of
		// h-in, and one of h-out that names it, with an acceptance and a check
		// that failed since.
		`INSERT INTO core_module_state (host_id, module_id, enabled, available, checked_at)
			VALUES ('h-in', 'baseline', 1, 1, '` + at + `'), ('h-out', 'baseline', 1, 1, '` + at + `')`,
		`INSERT INTO baseline_reports (host_id, rule_set, checked_at, outcomes_json) VALUES ('h-in', 1, '2026-11-24T00:00:00Z',
			'[{"id": "accounts.uid0", "outcome": "passed", "read": "user id 0: root"}, {"id": "ports.no-login-service", "outcome": "finding"}]')`,
		`INSERT INTO baseline_reports (host_id, rule_set, checked_at, outcomes_json, attempt_at, attempt_code, attempt_text) VALUES ('h-out', 1, '2026-11-23T00:00:00Z',
			'[{"id": "accounts.uid0", "outcome": "unknown", "reason": "outside-host did not say."}, {"id": "docker.privileged", "outcome": "finding"}]',
			'2026-11-24T00:00:00Z', 'internal', 'outside-host did not answer in time.')`,
		`INSERT INTO baseline_findings (host_id, check_id, object, severity, fingerprint, data_json, first_seen, seen_at)
			VALUES ('h-in', 'ports.no-login-service', 'port:tcp/6379', 'critical', '0123456789abcdef',
			'{"title": "Redis (6379/tcp) is open to everybody", "value": "process redis-server", "read": "address 0.0.0.0; process redis-server", "cause": "ufw"}',
			'2026-11-24T00:00:00Z', '2026-11-24T00:00:00Z')`,
		`INSERT INTO baseline_findings (host_id, check_id, object, severity, fingerprint, data_json, first_seen, seen_at)
			VALUES ('h-out', 'docker.privileged', 'container:outside-host', 'high', '0123456789abcdef',
			'{"title": "Container outside-host has the rights of the host", "value": "privileged", "read": "rights privileged", "cause": "privileged", "args": {"where": ["outside-host"]}}',
			'2026-11-23T00:00:00Z', '2026-11-23T00:00:00Z')`,
		`INSERT INTO baseline_acceptances (host_id, check_id, object, fingerprint, severity, value, reason, by_actor, at, seen_at)
			VALUES ('h-out', 'docker.privileged', 'container:outside-host', '0123456789abcdef', 'high', 'privileged', 'outside-host needs it', 'user:x',
			'2026-11-23T00:00:00Z', '2026-11-23T00:00:00Z')`,
	} {
		if _, err := db.Writer().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	for _, host := range []string{"h-in", "h-out"} {
		e := core.AuditEntry{ID: "a-" + host, Actor: "user:x", HostID: host, Action: "demo.write", Version: 1,
			Phase: "apply", Result: "ok", At: testStart, Input: json.RawMessage(`{}`)}
		if err := audit.Record(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	agents := coretest.MapHosts{"h-in": leakAgent("100.64.0.1"), "h-out": leakAgent("100.64.0.2")}

	_, secret, err := authSvc.CreateUser(ctx, "member", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	code, err := auth.TOTPCode(secret, clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	member, err := authSvc.ActivateUser(ctx, "member", code)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`UPDATE core_users SET role = 'member' WHERE id = '` + member.ID + `'`,
		`INSERT INTO core_user_grants (user_id, target, role) VALUES ('` + member.ID + `', 'G', 'viewer')`,
	} {
		if _, err := db.Writer().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	_, token, err := authSvc.CreateToken(ctx, member.ID, "leak", core.ScopeRead, 0)
	if err != nil {
		t.Fatal(err)
	}
	clock.Advance(auth.TOTPPeriod)
	code, err = auth.TOTPCode(secret, clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	login, err := authSvc.Login(ctx, auth.LoginRequest{Username: "member", Password: testPassword, Code: code, Source: "192.0.2.10"})
	if err != nil {
		t.Fatal(err)
	}
	creds := map[string]func(*http.Request) *http.Request{
		"session": func(r *http.Request) *http.Request { return withSession(r, login.SessionID, login.CSRFToken) },
		"token":   func(r *http.Request) *http.Request { return withToken(r, token) },
	}

	reg, err := registry.BuildWith(coreactions.Module(coreactions.Deps{Auth: authSvc, Audit: audit,
		Modules: modules.All(), Extra: registry.CoreActions(nil, ""), OwnedPaths: install.CoreOwnedPaths()}), nil)
	if err != nil {
		t.Fatal(err)
	}
	eng, err := lifecycle.New(lifecycle.Config{
		Side: core.SideController, Registry: reg, Validator: schema.NewValidator(), Journal: &coretest.MemJournal{},
		Redact: schema.Redact,
		Base: core.Env{DB: db, Sealer: coretest.Sealer{}, Clock: clock, Log: slog.New(slog.DiscardHandler),
			Agents: agents},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(eng.Close)
	log, _ := testLog()
	srv, err := New(Config{Dispatcher: engineDispatcher{&coretest.FakeDispatcher{}, eng}, Auth: authSvc, Registry: reg,
		WebCA: fakeWebCA{}, SchemaVersion: func(context.Context) (int, error) { return 3, nil },
		HostID: testHostID, UI: testUI, Log: log})
	if err != nil {
		t.Fatal(err)
	}

	// Reads whose fixture holds an h-in row. The device, tunnel and hostname
	// rows are tied to no host and are hidden from members whole; the module
	// and token lists answer about the named host or the caller alone.
	wantIn := map[string]bool{"core.host.list": true, "core.audit.list": true, "core.update.rollouts": true,
		"npm.instance.list": true, "derp.server.list": true, "derp.server.probe": true, "metrics.alert.list": true,
		"monitors.monitor.list": true, "monitors.monitor.get": true, "monitors.alert.list": true,
		"baseline.report.list": true, "baseline.report.get": true}
	// Reads whose handler asks for more than read on the host they name, where
	// the member is a viewer.
	aboveRead := map[string]bool{"baseline.report.check": true}
	leaks := []string{"h-out", "outside-host", "100.64.0.2", "m-out", "m-none", "t0ken", "w0rd"}
	// The inputs of the reads of one monitor.
	ofMonitor := map[string]string{"monitors.monitor.get": `{"id": "m-away"}`, "monitors.monitor.events": `{"id": "m-away"}`,
		"monitors.monitor.history": `{"id": "m-away", "range": "24h"}`}
	ask := func(credential func(*http.Request) *http.Request, action, input string) (int, string) {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/actions/"+action+"/v1/read", strings.NewReader(`{"input": `+input+`}`))
		r.Header.Set("Content-Type", "application/json")
		r.RemoteAddr = "192.0.2.10:1234"
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, credential(r))
		return rec.Code, rec.Body.String()
	}
	for how, credential := range creds {
		served := map[string]bool{}
		for _, def := range reg.Actions() {
			s := def.Spec
			if s.Class != core.ClassRead || s.Side != core.SideController || s.Internal || s.BreakGlass || s.Reveal {
				continue
			}
			read := func(input string) (int, string) { return ask(credential, s.Name, input) }
			input := `{}`
			if s.HostData == core.HostDataInput {
				input = `{"hostId": "h-in"}`
				// A read naming a host outside the member's grants is not
				// found, as an unknown host is.
				if code, body := read(`{"hostId": "h-out"}`); code != http.StatusNotFound ||
					!strings.Contains(body, `"code":"`+string(errcode.NotFound)+`"`) || strings.Contains(body, "outside-host") {
					t.Errorf("%s, %s naming h-out: %d %s, want 404 %s", how, s.Name, code, body, errcode.NotFound)
				}
			}
			if in, ok := ofMonitor[s.Name]; ok {
				input = in
				for _, other := range []string{"m-out", "m-none", "unknown"} {
					code, body := read(strings.Replace(in, "m-away", other, 1))
					if code != http.StatusNotFound || !strings.Contains(body, `"detail":"no monitor `+other+`"`) {
						t.Errorf("%s, %s naming %s: %d %s, want 404", how, s.Name, other, code, body)
					}
				}
			}
			code, body := read(input)
			if s.HostData == core.HostDataFleet || !core.ScopeRead.Allows(core.RequiredScope(s)) || aboveRead[s.Name] {
				if code != http.StatusForbidden || !strings.Contains(body, "auth.forbidden") {
					t.Errorf("%s, %s (fleet or above read): %d %s, want 403 auth.forbidden", how, s.Name, code, body)
				}
				continue
			}
			if code != http.StatusOK {
				t.Errorf("%s, %s (%s): %d %s, want 200", how, s.Name, s.HostData, code, body)
				continue
			}
			served[s.Name] = true
			if wantIn[s.Name] && !strings.Contains(body, "h-in") {
				t.Errorf("%s, %s: body %s holds no h-in row", how, s.Name, body)
			}
			if strings.HasPrefix(s.Name, "baseline.") && !strings.Contains(body, "Redis (6379/tcp) is open to everybody") {
				t.Errorf("%s, %s: body %s holds no finding of h-in", how, s.Name, body)
			}
			for _, leak := range leaks {
				if strings.Contains(body, leak) {
					t.Errorf("%s, %s: body leaks %q: %s", how, s.Name, leak, body)
				}
			}
		}
		for name := range wantIn {
			if !served[name] {
				t.Errorf("%s: %s was not served to the member", how, name)
			}
		}
	}

	// No grant makes up for the access to the whole fleet, which is an admin's.
	if _, err := db.Writer().Exec(`UPDATE core_user_grants SET target = '*', role = 'operator'`); err != nil {
		t.Fatal(err)
	}
	for how, credential := range creds {
		if code, body := ask(credential, "core.host.list", `{}`); code != http.StatusOK || !strings.Contains(body, "h-out") {
			t.Fatalf("%s, core.host.list as an operator of every host: %d %s, want h-out in it", how, code, body)
		}
		refused := map[string]bool{}
		for _, def := range reg.Actions() {
			if def.Spec.HostData != core.HostDataFleet {
				continue
			}
			if code, body := ask(credential, def.Spec.Name, `{}`); code != http.StatusForbidden || !strings.Contains(body, "auth.forbidden") {
				t.Errorf("%s, %s as an operator of every host: %d %s, want 403 auth.forbidden", how, def.Spec.Name, code, body)
			}
			refused[def.Spec.Name] = true
		}
		for _, name := range []string{"cloudflare.zone.list", "cloudflare.zone.get", "cloudflare.record.list", "cloudflare.zone.export"} {
			if !refused[name] {
				t.Errorf("%s: %s is open to members", how, name)
			}
		}
	}
}

// leakAgent answers a host's tailscale.status with a node at addr and its
// derp.server.status as an installed server with no probe target, so the
// probe measures nothing over the network; every other read fails.
func leakAgent(addr string) *coretest.FakeAgent {
	return &coretest.FakeAgent{
		ResourceFunc: func(_ context.Context, _ core.Principal, name string) (json.RawMessage, error) {
			if name != "tailscale.status" {
				return nil, errcode.New(errcode.NotFound, "no resource "+name)
			}
			return json.Marshal(tailscale.Status{BackendState: "Running", Self: &tailscale.Node{Addresses: []string{addr}}})
		},
		ReadFunc: func(_ context.Context, _ core.Principal, a core.ActionRef, input json.RawMessage) (json.RawMessage, error) {
			if a.Name != "derp.server.status" {
				return nil, errcode.New(errcode.NotFound, "no read "+a.Name)
			}
			var in derp.ServerStatusInput
			if err := json.Unmarshal(input, &in); err != nil {
				return nil, err
			}
			st := derp.ServerStatus{Installed: true, Tags: []string{}, Addresses: []string{addr}, Visible: []derp.Visibility{}}
			for _, w := range in.Whois {
				st.Visible = append(st.Visible, derp.Visibility{Address: w, Visible: true, Node: "node-" + w})
			}
			return json.Marshal(st)
		},
	}
}
