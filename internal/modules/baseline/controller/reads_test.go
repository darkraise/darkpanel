package controller_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/baseline/controller"
	"github.com/darkraise/darkpanel/internal/modules/baseline/facts"
	"github.com/darkraise/darkpanel/internal/modules/baseline/report"
	"github.com/darkraise/darkpanel/internal/modules/baseline/rules"
)

// Both reads say why a host has no report, and when it was checked last.
func TestReportStates(t *testing.T) {
	r := newRig(t)
	r.host("a-new", "enrolled")
	r.host("b-never", "enrolled", "hostinfo", "baseline")
	r.host("c-old", "enrolled", "hostinfo")
	r.host("d-off", "enrolled", "hostinfo", "baseline")
	r.turnOff("d-off", "baseline")
	r.host("e-pending", "pending")
	r.host("f-revoked", "revoked", "baseline")
	r.host("g-checked", "enrolled", "baseline")
	r.host("h-failed", "enrolled", "baseline")
	r.host("h-waited", "enrolled", "baseline")
	r.host("i-offline", "enrolled", "baseline")
	// The agent was put back to a version without the module.
	r.host("j-back", "enrolled", "hostinfo", "baseline")
	r.hello("j-back", "hostinfo")
	// Another module and this one, each turned off before the agent reported
	// any, and this one turned off where the agent lacks it.
	r.host("k-new", "enrolled")
	r.turnOff("k-new", "docker")
	r.host("l-new-off", "enrolled")
	r.turnOff("l-new-off", "baseline")
	r.host("m-old-off", "enrolled", "hostinfo")
	r.turnOff("m-old-off", "baseline")
	r.exec(`INSERT INTO baseline_reports (host_id, rule_set, checked_at) VALUES ('g-checked', 1, '2026-12-22T04:12:00Z')`)
	r.exec(`INSERT INTO baseline_reports (host_id, attempt_at, attempt_code, attempt_text) VALUES
		('h-failed', '2026-12-22T11:12:00Z', 'internal', 'The host did not answer in time.'),
		('h-waited', '2026-12-22T04:12:00Z', 'internal', 'The host did not answer in time.')`)
	r.exec(`INSERT INTO baseline_reports (host_id, rule_set, checked_at, attempt_at, attempt_code, attempt_text) VALUES
		('d-off', 1, '2026-12-21T04:12:00Z', '2026-12-22T04:12:00Z', 'internal', 'The host did not answer in time.'),
		('f-revoked', 1, '2026-12-21T04:12:00Z', '2026-12-22T04:12:00Z', 'internal', 'The host did not answer in time.'),
		('i-offline', 1, '2026-12-21T04:12:00Z', '2026-12-22T04:12:00Z', 'host.offline', 'The host is offline.'),
		('j-back', 1, '2026-12-21T04:12:00Z', '2026-12-22T04:12:00Z', 'internal', 'The host did not answer in time.')`)

	const seen, before, last = "2026-12-22T11:59:30Z", "2026-12-21T04:12:00Z", "2026-12-22T04:12:00Z"
	late := func(at, nextAt string) *report.Attempt {
		return &report.Attempt{At: at, Reason: "The host did not answer in time.", NextAt: nextAt}
	}
	want := []report.Row{
		{HostID: "a-new", State: report.StateNever},
		{HostID: "b-never", State: report.StateNever, LastSeenAt: seen},
		{HostID: "c-old", State: report.StateOldAgent, LastSeenAt: seen},
		{HostID: "d-off", State: report.StateOff, LastSeenAt: seen, CheckedAt: before, Failed: late(last, "")},
		{HostID: "e-pending", State: report.StatePending},
		{HostID: "f-revoked", State: report.StateRevoked, LastSeenAt: seen, CheckedAt: before, Failed: late(last, "")},
		{HostID: "g-checked", State: report.StateChecked, LastSeenAt: seen, CheckedAt: last},
		{HostID: "h-failed", State: report.StateFailed, LastSeenAt: seen, Failed: late("2026-12-22T11:12:00Z", "2026-12-22T12:12:00Z")},
		// The next try was due hours ago, so the host has not been there since.
		{HostID: "h-waited", State: report.StateFailed, LastSeenAt: seen, Failed: late(last, "")},
		{HostID: "i-offline", State: report.StateChecked, LastSeenAt: seen, CheckedAt: before,
			Failed: &report.Attempt{At: last, Reason: "The host is offline."}},
		{HostID: "j-back", State: report.StateOldAgent, LastSeenAt: seen, CheckedAt: before, Failed: late(last, "")},
		{HostID: "k-new", State: report.StateNever},
		{HostID: "l-new-off", State: report.StateOff},
		{HostID: "m-old-off", State: report.StateOff, LastSeenAt: seen},
	}
	var list report.List
	if err := r.read(admin, "baseline.report.list", nil, &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Hosts) != len(want) {
		t.Fatalf("%d hosts, want %d: %+v", len(list.Hosts), len(want), list.Hosts)
	}
	for i, w := range want {
		w.HostName = "web-" + w.HostID
		if got, want := mustJSON(t, list.Hosts[i]), mustJSON(t, w); got != want {
			t.Errorf("row %d\n%s\nwant\n%s", i, got, want)
		}
		var rep report.Report
		if err := r.read(admin, "baseline.report.get", map[string]any{"hostId": w.HostID}, &rep); err != nil {
			t.Fatalf("%s: %v", w.HostID, err)
		}
		ruleSet, next := 0, ""
		if w.CheckedAt != "" {
			ruleSet = 1
		}
		if slices.Contains([]string{report.StateNever, report.StateChecked, report.StateFailed}, w.State) {
			next = controller.Slot(w.HostID, r.clock.Now()).Add(day).Format(time.RFC3339)
		}
		if got, want := mustJSON(t, rep), mustJSON(t, report.Report{HostID: w.HostID, State: w.State, CheckedAt: w.CheckedAt, NextAt: next, RuleSet: ruleSet,
			Failed: w.Failed, Checks: []report.Check{}}); got != want {
			t.Errorf("report of %s\n%s\nwant\n%s", w.HostID, got, want)
		}
	}
}

func TestReportListShowsTheCallersHosts(t *testing.T) {
	r := newRig(t)
	var list report.List
	if err := r.read(admin, "baseline.report.list", nil, &list); err != nil || len(list.Hosts) != 0 {
		t.Errorf("without a host: %+v, %v", list, err)
	}
	r.host("h1", "enrolled", "baseline")
	r.host("h2", "enrolled", "baseline")
	if err := r.read(member(core.ScopeRead, "h2"), "baseline.report.list", nil, &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Hosts) != 1 || list.Hosts[0].HostID != "h2" {
		t.Errorf("a viewer of h2 sees %+v, want h2 alone", list.Hosts)
	}
	wantCode(t, r.read(admin, "baseline.report.get", map[string]any{"hostId": "h3"}, &report.Report{}), errcode.NotFound, "no host h3")
}

// Asking for a check needs operate on the host and a module that is on there.
// Nothing runs the checks here, as while the controller restores a backup.
func TestCheckNowSaysWhyNot(t *testing.T) {
	r := newRig(t)
	r.host("h1", "enrolled", "baseline")
	r.host("off", "enrolled", "baseline")
	r.turnOff("off", "baseline")
	r.host("old", "enrolled", "hostinfo")
	r.host("back", "enrolled", "hostinfo", "baseline")
	r.hello("back", "hostinfo")
	r.host("pending", "pending")
	r.host("revoked", "revoked", "baseline")
	for _, c := range []struct {
		p      core.Principal
		host   string
		code   errcode.Code
		detail string
	}{
		{member(core.ScopeRead, "h1"), "h1", errcode.Forbidden, "you need the role operator on this host"},
		{member(core.ScopeOperate, "off"), "h1", errcode.Forbidden, "this request needs the operate scope"},
		{member(core.ScopeOperate, "h1"), "h1", errcode.BaselineNotRunning,
			"The controller is starting or restoring a backup. Try again in a minute."},
		{admin, "off", errcode.ModuleUnavailable, "The Security module is turned off on this host."},
		{admin, "old", errcode.ModuleUnavailable, "This host's agent is too old for the security check. Update it."},
		{admin, "back", errcode.ModuleUnavailable, "This host's agent is too old for the security check. Update it."},
		{admin, "pending", errcode.ModuleUnavailable, "This host is not enrolled yet."},
		{admin, "revoked", errcode.ModuleUnavailable, "This host is revoked. It is not checked any more."},
		{admin, "h9", errcode.NotFound, "no host h9"},
	} {
		wantCode(t, r.read(c.p, "baseline.report.check", map[string]any{"hostId": c.host}, &controller.CheckResult{}), c.code, c.detail)
	}
}

// Before the first check a host has no finding to accept or to reopen.
func TestNoFindingToDecideOn(t *testing.T) {
	r := newRig(t)
	r.host("h1", "enrolled", "baseline")
	for name, in := range map[string]map[string]any{
		"baseline.finding.accept": {"hostId": "h1", "check": "ssh.password", "reason": "behind a VPN", "fingerprint": "0123456789abcdef", "severity": "high"},
		"baseline.finding.reopen": {"hostId": "h1", "check": "ssh.password"},
	} {
		kind := map[string]string{"baseline.finding.accept": "open", "baseline.finding.reopen": "accepted"}[name]
		def := action(t, name)
		plan := func() error {
			raw, err := json.Marshal(in)
			if err != nil {
				t.Fatal(err)
			}
			_, err = def.Handler.Plan(context.Background(), r.env(admin), raw)
			return err
		}
		wantCode(t, plan(), errcode.NotFound, "No "+kind+" finding ssh.password on web-h1")
		in["hostId"] = "h9"
		wantCode(t, plan(), errcode.NotFound, "no host h9")

		keys, err := def.Spec.LockKeysFor(json.RawMessage(`{"hostId":"h1","check":"ssh.password"}`))
		if err != nil || !slices.Equal(keys, []string{"baseline:h1"}) {
			t.Errorf("%s locks %v, %v; want the findings of its host", name, keys, err)
		}
	}
}

// Commands, and where the program of a unit lies, are for admins of the host.
// So is the reason that names such a program.
func TestCommandsAreForAdmins(t *testing.T) {
	r := newRig(t)
	r.world("h")
	r.world("other")
	r.change("h", unlocked("guest"), func(w *world) {
		w.facts.Files = []facts.File{{Path: "/opt/backup/run.sh", Unit: "backup.service", Owner: "deploy", Group: "deploy", Members: []string{"deploy"}, Mode: "0755"}}
		w.facts.Apt = &facts.Apt{Settings: []string{"APT::Get::AllowUnauthenticated"}}
		w.facts.Failed = append(w.facts.Failed, facts.Gap{Part: facts.PartFiles, Reason: "lstat /opt/hidden/run.sh: permission denied", Partly: true})
	})
	r.check("h")
	r.turnOff("h", "users")
	everyone := core.Principal{Actor: "user:u3", UserID: "u3", Access: core.Access{All: core.ScopeOperate, Hosts: map[string]core.Scope{"other": core.ScopeAdmin}}}
	for name, who := range map[string]core.Principal{"a viewer": member(core.ScopeRead, "h"), "an operator": member(core.ScopeOperate, "h"),
		"an operator of all who is an admin elsewhere": everyone, "a token that may only read": {Actor: "token:t1", UserID: "u1", TokenID: "t1", Access: core.Access{Fleet: true, All: core.ScopeRead}}} {
		text := mustJSON(t, r.report(who, "h"))
		for _, secret := range []string{"/opt/", "grep -rsniE", "darkpanel module enable", `"commands":[{`} {
			if strings.Contains(text, secret) {
				t.Errorf("%s reads %q", name, secret)
			}
		}
		for _, open := range []string{"deploy can change a program that backup.service starts", "owner deploy", "An admin can see why.", "guest has no password",
			"The Users and SSH module is turned off on this host. Turn it on first."} {
			if !strings.Contains(text, open) {
				t.Errorf("%s does not read %q", name, open)
			}
		}
	}
	for name, who := range map[string]core.Principal{"an admin": admin, "an admin of the host": member(core.ScopeAdmin, "h")} {
		text := mustJSON(t, r.report(who, "h"))
		for _, want := range []string{"path /opt/backup/run.sh", "lstat /opt/hidden/run.sh", "grep -rsniE", "darkpanel module enable --host-id h --module-id users"} {
			if !strings.Contains(text, want) {
				t.Errorf("%s does not read %q", name, want)
			}
		}
	}
}

// The list says of each host in short what its report says at length.
func TestTheListAgreesWithTheReports(t *testing.T) {
	r := newRig(t)
	for _, h := range []string{"a", "b", "c", "d", "e", "f"} {
		r.world(h)
	}
	r.change("a", redis, toor, unlocked("guest"), outdated("old"), waits("openssl"), func(w *world) {
		w.facts.Failed = append(w.facts.Failed, facts.Gap{Part: facts.PartAccounts, Reason: "/etc/passwd line 12", Partly: true})
	}, loses(facts.PartSecrets))
	r.change("b", loses(facts.PartSetuid))
	var many []func(*world)
	for i := range 52 {
		many = append(many, runs(fmt.Sprintf("c%02d", i)))
	}
	r.change("c", many...)
	r.change("e", redis)
	for _, h := range []string{"a", "b", "c", "d", "e", "f"} {
		r.check(h)
	}
	r.exec(`UPDATE baseline_reports SET outcomes_json = replace(outcomes_json, '{"id":"accounts.weak-hash","outcome":"passed"',
		'{"id":"accounts.weak-hash","outcome":"finding","more":{"critical":0,"high":0,"medium":3,"low":4}') WHERE host_id = 'f'`)
	r.accept("a", "ports.no-login-service", "port:tcp/6379", nil)
	for _, f := range r.outcome("c", "docker.privileged").Findings {
		r.accept("c", "docker.privileged", f.Object, nil)
	}
	r.turnOff("e", "baseline")

	want := map[string]report.Row{
		"a": {Counts: report.Counts{Critical: 1, High: 1, Medium: 2, Accepted: 1, Unknown: 5}, Worst: &report.Worst{Title: "toor is a second root account", Severity: "critical"}},
		"b": {Counts: report.Counts{Unknown: 1}},
		// Only the number is known of those that are not listed.
		"c": {Counts: report.Counts{High: 2, Accepted: 50}, Worst: &report.Worst{Title: "Containers with the host's rights", Severity: "high"}},
		"d": {},
		// What was found on a host that is not checked any more counts nowhere.
		"e": {},
		"f": {Counts: report.Counts{Medium: 3, Low: 4}, Worst: &report.Worst{Title: "Old password storage", Severity: "medium"}},
	}
	for h, w := range want {
		row, rep := r.row(h), r.report(admin, h)
		w.Counts.Passed, w.Counts.NotApplicable = row.Counts.Passed, row.Counts.NotApplicable
		if row.Counts != w.Counts || mustJSON(t, row.Worst) != mustJSON(t, w.Worst) {
			t.Errorf("the list has of %s %+v, %+v; want %+v, %+v", h, row.Counts, row.Worst, w.Counts, w.Worst)
		}
		if h == "e" {
			if rep.State != report.StateOff || rep.Counts.Critical != 1 || len(rep.Checks) == 0 {
				t.Errorf("the last report of a host that is turned off is %s with %+v", rep.State, rep.Counts)
			}
			continue
		}
		if rep.Counts != row.Counts || len(rep.Checks) != len(rules.Checks()) {
			t.Errorf("the report of %s counts %+v in %d checks, the list %+v", h, rep.Counts, len(rep.Checks), row.Counts)
		}
		if c := rep.Counts; h == "d" && c.Passed+c.NotApplicable != len(rules.Checks()) || c.Passed == 0 || c.NotApplicable == 0 {
			t.Errorf("of %s %d checks passed and %d do not apply", h, c.Passed, c.NotApplicable)
		}
	}
	// The worst one can be one that the last check could not look at again.
	r.change("a", loses(facts.PartAccounts))
	r.change("c", loses(facts.PartDocker))
	r.fake.Advance(time.Hour)
	r.check("a")
	r.check("c")
	if w := r.row("a").Worst; w == nil || !w.Unconfirmed || w.Severity != "critical" {
		t.Errorf("the worst finding is %+v, want an unconfirmed one", w)
	}
	if w := r.row("c").Worst; w == nil || !w.Unconfirmed || w.Title != "Containers with the host's rights" {
		t.Errorf("the worst finding is %+v, want one that is not listed and unconfirmed", w)
	}
	// Of each check the worst findings come first, and of the worst ones the
	// list names that of the first check.
	r.change("d", redis, toor, func(w *world) { w.listens(11211, "memcached", "inside", "ufw") })
	r.check("d")
	if w := r.row("d").Worst; w == nil || w.Title != "toor is a second root account" {
		t.Errorf("the worst finding is %+v", w)
	}
	var order []string
	for _, f := range r.outcome("d", "ports.no-login-service").Findings {
		order = append(order, f.Severity+" "+f.Object)
	}
	if want := []string{"critical port:tcp/6379", "high port:tcp/11211"}; !slices.Equal(order, want) {
		t.Errorf("the open ports are %q, want %q", order, want)
	}
}
