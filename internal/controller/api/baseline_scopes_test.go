package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/core/schema"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/modules/baseline"
)

// Whoever may read a host reads its security report, an operator of it may ask
// for a check, and only admins decide on a finding. Nobody learns of a host
// outside their grants.
func TestBaselineScopes(t *testing.T) {
	ctx := context.Background()
	h := accHarness(t, baseline.Module())
	coreSet, err := store.CoreMigrations(store.SideController)
	if err != nil {
		t.Fatal(err)
	}
	opts := store.MigrateOptions{Side: store.SideController, BinaryVersion: "test", BackupRoot: filepath.Join(t.TempDir(), "backups"), Keep: 5, Now: testStart}
	sets := []store.MigrationSet{{Module: baseline.ID, FS: baseline.Module().Manifest().Migrations[core.SideController]}}
	if res, err := store.Migrate(ctx, h.db, opts, coreSet, sets); err != nil || len(res.Failed) != 0 {
		t.Fatalf("migrate: %+v, %v", res, err)
	}
	accExec(t, h, `UPDATE core_hosts SET state = 'enrolled'`)
	accExec(t, h, `INSERT INTO baseline_reports (host_id, rule_set, checked_at, outcomes_json) SELECT id, 1, '2026-12-22T04:12:00Z', '[{"id":"accounts.uid0","outcome":"finding"}]' FROM core_hosts`)
	accExec(t, h, `INSERT INTO baseline_findings (host_id, check_id, object, severity, fingerprint, data_json, first_seen, seen_at) SELECT id, 'accounts.uid0', 'account:toor',
		'critical', '0123456789abcdef', '{"title":"toor is a second root account","value":"user id 0","cause":"uid0"}', '2026-12-22T04:12:00Z', '2026-12-22T04:12:00Z' FROM core_hosts`)
	eng, err := lifecycle.New(lifecycle.Config{Side: core.SideController, Registry: h.cfg.Registry, Validator: schema.NewValidator(), Journal: &coretest.MemJournal{},
		Redact: schema.Redact, Base: core.Env{DB: h.db, Sealer: coretest.Sealer{}, Clock: h.clock, Log: slog.New(slog.DiscardHandler)}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(eng.Close)
	h.disp.PlanFunc = func(ctx context.Context, p core.Principal, _ string, a core.ActionRef, in json.RawMessage, opts core.PlanOptions) (core.PlanView, error) {
		return eng.Plan(ctx, p, a, in, opts)
	}
	h.cfg.Dispatcher = engineDispatcher{h.disp, eng}
	if h.srv, err = New(h.cfg); err != nil {
		t.Fatal(err)
	}

	member := func(name string, grants ...string) func(*http.Request) *http.Request {
		_, secret := accMember(t, h, name, grants...)
		return accSession(t, h, name, secret)
	}
	const (
		get, list, check = "baseline.report.get", "baseline.report.list", "baseline.report.check"
		accept, reopen   = "baseline.finding.accept", "baseline.finding.reopen"
	)
	inputs := map[string]string{
		accept: `, "check": "accounts.uid0", "object": "account:toor", "reason": "Known", "fingerprint": "0123456789abcdef", "severity": "critical"`,
		reopen: `, "check": "accounts.uid0", "object": "account:toor"`,
	}
	const forbidden, unknown = errcode.Forbidden, errcode.NotFound
	statuses := map[errcode.Code]int{forbidden: http.StatusForbidden, unknown: http.StatusNotFound, errcode.BaselineNotRunning: http.StatusConflict}
	// What each may do on the host of its grant, on another one and on the
	// controller's own, "" for all is well. A check that passes the scopes finds
	// no service here.
	type answers struct{ own, other, local errcode.Code }
	const idle = errcode.BaselineNotRunning
	for _, who := range []struct {
		name string
		cred func(*http.Request) *http.Request
		want map[string]answers
	}{
		{"viewer", member("viewer", "G=viewer"), map[string]answers{get: {"", unknown, unknown}, check: {forbidden, unknown, unknown},
			accept: {forbidden, forbidden, forbidden}, reopen: {forbidden, forbidden, forbidden}}},
		{"operator", member("operator", "G=operator", "L=operator"), map[string]answers{get: {"", unknown, ""}, check: {idle, unknown, forbidden},
			accept: {forbidden, forbidden, forbidden}, reopen: {forbidden, forbidden, forbidden}}},
		{"operator of all", member("everywhere", "*=operator"), map[string]answers{get: {"", "", ""}, check: {idle, idle, forbidden},
			accept: {forbidden, forbidden, forbidden}, reopen: {forbidden, forbidden, forbidden}}},
		{"admin", accSession(t, h, "admin", h.secret), map[string]answers{get: {"", "", ""}, check: {idle, idle, idle},
			accept: {"", "", ""}, reopen: {unknown, unknown, unknown}}},
	} {
		for action, want := range who.want {
			op := "read"
			if inputs[action] != "" {
				op = "plan"
			}
			for host, code := range map[string]errcode.Code{accHostG: want.own, accHostX: want.other, accHostLocal: want.local} {
				rec := h.serve(who.cred(request("POST", "/api/v1/actions/"+action+"/v1/"+op, `{"input": {"hostId": "`+host+`"`+inputs[action]+`}}`)))
				what := who.name + ", " + action + " on " + host
				if code != "" {
					wantProblem(t, what, rec, statuses[code], code)
				} else if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "toor is a second root account") {
					t.Errorf("%s: %d %s, want the finding", what, rec.Code, rec.Body)
				}
			}
			if op == "plan" && who.name != "admin" {
				rec := h.serve(who.cred(request("POST", "/api/v1/actions/"+action+"/v1/apply", `{"planId": "p"}`)))
				wantProblem(t, who.name+", the apply of "+action, rec, http.StatusForbidden, forbidden)
			}
		}
		rec := h.serve(who.cred(request("POST", "/api/v1/actions/"+list+"/v1/read", `{"input": {}}`)))
		for host, code := range map[string]errcode.Code{accHostG: who.want[get].own, accHostX: who.want[get].other, accHostLocal: who.want[get].local} {
			if got := strings.Contains(rec.Body.String(), `"hostId":"`+host+`"`); rec.Code != http.StatusOK || got != (code == "") {
				t.Errorf("%s: the list has %s: %t, %d %s", who.name, host, got, rec.Code, rec.Body)
			}
		}
	}
	// A member without a grant is refused the list as well.
	rec := h.serve(member("nobody")(request("POST", "/api/v1/actions/"+list+"/v1/read", `{"input": {}}`)))
	wantProblem(t, "a member without a grant, the list", rec, http.StatusForbidden, forbidden)
}
