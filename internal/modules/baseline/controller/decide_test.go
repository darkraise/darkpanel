package controller_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/baseline/controller"
	"github.com/darkraise/darkpanel/internal/modules/baseline/facts"
	"github.com/darkraise/darkpanel/internal/modules/baseline/report"
)

const accept, reopen = "baseline.finding.accept", "baseline.finding.reopen"

// lines are those of a plan, each after its sign.
func lines(p core.PlanView) string {
	var out []string
	for _, l := range p.Diff {
		out = append(out, l.Op+" "+l.Text)
	}
	return strings.Join(out, "\n")
}

// planned is the plan of a decision that has to be possible.
func (r *rig) planned(name string, in any) string {
	r.t.Helper()
	p, err := r.plan(admin, name, in)
	if err != nil {
		r.t.Fatalf("plan %s: %v, %+v", name, err, errcode.From(err).Fields)
	}
	return lines(p)
}

func (r *rig) row(host string) report.Row {
	r.t.Helper()
	var list report.List
	if err := r.read(admin, "baseline.report.list", nil, &list); err != nil {
		r.t.Fatal(err)
	}
	i := slices.IndexFunc(list.Hosts, func(h report.Row) bool { return h.HostID == host })
	return list.Hosts[i]
}

func TestAcceptanceLife(t *testing.T) {
	const check, object = "accounts.uid0", "account:toor"
	r := newRig(t)
	r.world("h")
	r.days("h", 1, map[int]step{0: is(toor, unlocked("guest"))})
	counts := func(critical, accepted int, worst string) {
		t.Helper()
		row, c := r.row("h"), r.report(admin, "h").Counts
		if c.Critical != critical || c.High != 1 || c.Accepted != accepted || c != row.Counts || row.Worst == nil || row.Worst.Title != worst {
			t.Errorf("the report counts %+v, the list %+v with %+v first; want %d critical and %d accepted, %q first", c, row.Counts, row.Worst, critical, accepted, worst)
		}
	}
	const open = "toor is a second root account"
	counts(1, 0, open)

	// While it holds it counts apart.
	in := r.shown("h", check, object)
	in.Reason, in.Until = "  Our old admin's\r\naccount,\ngone in January ", "2027-01-31"
	if got, want := r.planned(accept, in), `+ Accept "toor is a second root account" on web-h (critical)
  value: user id 0
  until the end of 31 January 2027 (UTC)
  ends earlier when this changes or becomes more severe
  reason: Our old admin's account, gone in January`; got != want {
		t.Errorf("the plan says\n%s\nwant\n%s", got, want)
	}
	at := stamped(r.clock.Now())
	held := report.Acceptance{Reason: "Our old admin's account, gone in January", Value: "user id 0", Until: "2027-01-31", By: "mia", At: at}
	want := controller.Decision{HostID: "h", Check: check, Object: object, Fingerprint: in.Fingerprint, Severity: "critical", Acceptance: held}
	if got := r.decide(accept, in); got != want {
		t.Errorf("accepting answers %+v, want %+v", got, want)
	}
	if got := r.accepted("h", check); got == nil || *got != held {
		t.Errorf("the report has %+v, want %+v", got, held)
	}
	counts(0, 1, "guest has no password")
	if n := r.number(`SELECT count(*) FROM baseline_acceptances WHERE by_actor = 'user:u1' AND by_user = 'mia'`); n != 1 {
		t.Error("who accepted is not stored")
	}

	// Accepting again replaces the reason and the day.
	in.Reason, in.Until = held.Reason, "2027-02-28"
	if got, want := r.planned(accept, in), `+ Accept "toor is a second root account" on web-h (critical)
  value: user id 0
- until the end of 31 January 2027 (UTC)
+ until the end of 28 February 2027 (UTC)
  ends earlier when this changes or becomes more severe
  reason: Our old admin's account, gone in January`; got != want {
		t.Errorf("the plan of another day says\n%s\nwant\n%s", got, want)
	}
	in.Reason, in.Until = "Nobody else has its key", ""
	if got, want := r.planned(accept, in), `+ Accept "toor is a second root account" on web-h (critical)
  value: user id 0
- until the end of 31 January 2027 (UTC)
+ without an end date
  ends earlier when this changes or becomes more severe
- reason: Our old admin's account, gone in January
+ reason: Nobody else has its key`; got != want {
		t.Errorf("the plan without a day says\n%s\nwant\n%s", got, want)
	}
	r.fake.Advance(time.Hour)
	r.decide(accept, in)
	if got := r.accepted("h", check); got.Reason != in.Reason || got.Until != "" || got.At != stamped(r.clock.Now()) {
		t.Errorf("after accepting again the report has %+v", got)
	}

	// Withdrawn: open at once.
	of := controller.FindingInput{HostID: "h", Check: check, Object: object}
	if got, want := r.planned(reopen, of), `- Accept "toor is a second root account" on web-h (critical)
  value: user id 0
  without an end date
  reason: Nobody else has its key`; got != want {
		t.Errorf("the plan of the withdrawal says\n%s\nwant\n%s", got, want)
	}
	r.fake.Advance(time.Hour)
	if got := r.decide(reopen, of); got.Acceptance.Ended != report.EndedWithdrawn || got.Acceptance.EndedAt != stamped(r.clock.Now()) || got.Fingerprint != in.Fingerprint || got.Severity != "critical" {
		t.Errorf("withdrawing answers %+v", got)
	}
	counts(1, 0, open)

	// The last day passes by the clock, before any check.
	in.Until = "2026-12-24"
	r.decide(accept, in)
	counts(0, 1, "guest has no password")
	r.fake.Advance(time.Date(2026, 12, 24, 23, 59, 59, 0, time.UTC).Sub(r.clock.Now()))
	counts(0, 1, "guest has no password")
	r.fake.Advance(time.Second)
	counts(1, 0, open)
	if got := r.accepted("h", check); got.Ended != report.EndedExpired || got.EndedAt != "2026-12-25T00:00:00Z" {
		t.Errorf("after the last day the report has %+v", got)
	}
	// So it does where the check could not be made meanwhile.
	r.check("h")
	in.Until = "2026-12-26"
	r.decide(accept, in)
	r.days("h", 3, map[int]step{0: is(loses(facts.PartAccounts))})
	if got := r.only("h", check); !got.Unconfirmed || got.Acceptance.Ended != report.EndedExpired || got.Acceptance.EndedAt != "2026-12-27T00:00:00Z" {
		t.Errorf("of a check that cannot be made the report has %+v, %+v", got, got.Acceptance)
	}
	if n := r.number(`SELECT count(*) FROM baseline_acceptances WHERE ended_reason = 'expired' AND end_told = 0`); n != 1 {
		t.Error("the end is not stored, or stored as told before anybody could look")
	}

	// Another value, and a higher severity.
	r.change("h", finds(facts.PartAccounts), noToor, runs("vpn"), waits("openssl"))
	r.check("h")
	in = r.shown("h", "updates.security", "")
	if got, want := r.planned(accept, in), `+ Accept "1 security update waits" on web-h (low)
  value: openssl
  without an end date
  ends earlier when this changes or becomes more severe
  becomes medium on 30 December 2026, which ends it
  reason: It is fine here`; got != want {
		t.Errorf("the plan of a finding that rises says\n%s\nwant\n%s", got, want)
	}
	in.Until = "2026-12-29"
	if got := r.planned(accept, in); strings.Contains(got, "becomes medium") {
		t.Errorf("an acceptance that ends before the severity rises says\n%s", got)
	}
	in.Until = ""
	r.decide(accept, in)
	r.accept("h", "docker.privileged", "container:vpn", nil)
	r.fake.Advance(day)
	r.days("h", 2, map[int]step{1: is(sharesProcesses("vpn"))})
	for check, why := range map[string]string{"updates.security": report.EndedWorse, "docker.privileged": report.EndedChanged} {
		if got := r.accepted("h", check); got.Ended != why || got.EndedAt != stamped(r.clock.Now().Add(-day)) {
			t.Errorf("the acceptance of %s is %+v, want it ended as %s", check, got, why)
		}
	}
}

func TestAcceptRefusals(t *testing.T) {
	r := newRig(t)
	r.world("h")
	r.days("h", 2, map[int]step{1: is(runs("vpn"), waits("openssl"))})
	const check, object = "docker.privileged", "container:vpn"
	good := r.shown("h", check, object)
	try := func(name string, change func(in *controller.AcceptInput), code errcode.Code, detail string, fields ...errcode.FieldError) {
		t.Helper()
		in := good
		change(&in)
		_, err := r.plan(admin, accept, in)
		wantCode(t, err, code, detail)
		if got := errcode.From(err).Fields; !slices.Equal(got, fields) {
			t.Errorf("%s: fields %+v, want %+v", name, got, fields)
		}
	}
	const changed = "The finding has changed since you opened it. Look at it again before you accept it."
	try("an old fingerprint", func(in *controller.AcceptInput) { in.Fingerprint = "0123456789abcdef" }, errcode.BaselineFindingChanged, changed)
	try("a lower severity", func(in *controller.AcceptInput) { in.Severity = "medium" }, errcode.BaselineFindingChanged, changed)
	try("another object", func(in *controller.AcceptInput) { in.Object = "container:web" }, errcode.NotFound, "No open finding docker.privileged on web-h")
	try("a check that passed", func(in *controller.AcceptInput) { in.Check, in.Object = "accounts.uid0", "" }, errcode.NotFound, "No open finding accounts.uid0 on web-h")
	try("no such host", func(in *controller.AcceptInput) { in.HostID = "h9" }, errcode.NotFound, "no host h9")
	for reason, why := range map[string]string{" \n\t ": "the reason must not be empty", "fine\there": "the reason must not hold control characters", "fine\x1b[0m": "the reason must not hold control characters"} {
		try(reason, func(in *controller.AcceptInput) { in.Reason = reason }, errcode.InvalidInput, why, errcode.FieldError{Path: "/reason", Message: why})
	}
	// Today is 24 December.
	const span, form = "the last day must be from 2026-12-25 to 2031-12-24", "the last day must be a date such as 2027-01-31"
	for until, why := range map[string]string{"2026-12-24": span, "2020-01-01": span, "2031-12-25": span, "2027-02-30": form, "31 January": form, "2027-1-31": form} {
		try(until, func(in *controller.AcceptInput) { in.Until = until }, errcode.InvalidInput, why, errcode.FieldError{Path: "/until", Message: why})
	}
	for _, until := range []string{"2026-12-25", "2031-12-24", ""} {
		in := good
		in.Until = until
		r.planned(accept, in)
	}

	// The same thing twice.
	first, err1 := r.plan(admin, accept, good)
	second, err2 := r.plan(admin, accept, good)
	if err1 != nil || err2 != nil {
		t.Fatal(err1, err2)
	}
	ctx := context.Background()
	if v, err := r.engine.Apply(ctx, admin, first.PlanID, core.ApplyOptions{}); err != nil || v.State != core.StateCompleted {
		t.Fatal(v.State, err)
	}
	if _, err := r.engine.Apply(ctx, admin, second.PlanID, core.ApplyOptions{}); errcode.From(err).Code != errcode.PlanStateChanged {
		t.Errorf("the second of two plans answers %v", err)
	}
	r.decide(reopen, good.FindingInput)
	_, err := r.plan(admin, reopen, good.FindingInput)
	wantCode(t, err, errcode.NotFound, "No accepted finding docker.privileged on web-h")
	// What has ended is not replaced.
	again := good
	again.Reason = "Another reason"
	if got := r.planned(accept, again); strings.Contains(got, "\n- ") {
		t.Errorf("after the end of an acceptance the plan of the next one says\n%s", got)
	}

	// A check takes no lock: it can store another value after the plan, and
	// even after the apply has looked at the plan again.
	p, err := r.plan(admin, accept, good)
	if err != nil {
		t.Fatal(err)
	}
	r.change("h", sharesProcesses("vpn"))
	r.check("h")
	_, err = r.engine.Apply(ctx, admin, p.PlanID, core.ApplyOptions{})
	wantCode(t, err, errcode.BaselineFindingChanged, changed)
	raw, err := json.Marshal(good)
	if err != nil {
		t.Fatal(err)
	}
	_, err = action(t, accept).Handler.Apply(ctx, r.env(admin), raw)
	wantCode(t, err, errcode.BaselineFindingChanged, changed)
	if a := r.accepted("h", check); a.Ended != report.EndedWithdrawn {
		t.Errorf("a refused acceptance left %+v", a)
	}

	// Nor is one accepted as critical that is only high by then.
	r.world("root")
	r.days("root", 1, map[int]step{0: is(jailed, rootSignsIn("open"))})
	seen := r.shown("root", "ssh.root-password", "")
	if p, err = r.plan(admin, accept, seen); err != nil {
		t.Fatal(err)
	}
	r.change("root", rootSignsIn("refused"))
	r.check("root")
	if _, err = r.engine.Apply(ctx, admin, p.PlanID, core.ApplyOptions{}); errcode.From(err).Code != errcode.PlanStateChanged {
		t.Errorf("a plan about a more severe finding answers %v", err)
	}
	// Whoever still sees it as critical accepts what it is now, high, and so
	// not that it becomes critical again.
	if got, want := r.planned(accept, seen), `+ Accept "Root can sign in over SSH with a password" on web-root (high)
  value: password
  without an end date
  ends earlier when this changes or becomes more severe
  reason: It is fine here`; seen.Severity != "critical" || got != want {
		t.Errorf("the plan of one that was %s says\n%s\nwant\n%s", seen.Severity, got, want)
	}
	if got, stored := r.decide(accept, seen), r.number(`SELECT count(*) FROM baseline_acceptances WHERE host_id = 'root' AND severity = 'high'`); got.Severity != "high" || stored != 1 {
		t.Errorf("a high finding is accepted as %s, and %d rows say high", got.Severity, stored)
	}
	r.fake.Advance(day)
	if told, want := r.days("root", 2, map[int]step{1: is(rootSignsIn("open"))}), []string{"1: Accepted findings on web-root are open again: 1 critical"}; !slices.Equal(told, want) {
		t.Errorf("when it is critical again it told %q, want %q", told, want)
	}
	if a := r.accepted("root", "ssh.root-password"); a.Ended != report.EndedWorse {
		t.Errorf("a finding accepted as high is critical, and its acceptance %+v", a)
	}

	// One that is gone and only remembered cannot be accepted, but an
	// acceptance of it can be withdrawn.
	good = r.acceptedAsShown("h", check, object)
	r.days("h", 1, map[int]step{0: is(stops("vpn"))})
	_, err = r.plan(admin, accept, good)
	wantCode(t, err, errcode.NotFound, "No open finding docker.privileged on web-h")
	if got, want := r.planned(reopen, good.FindingInput), `- Accept "docker.privileged, container:vpn" on web-h (high)
  value: pid: host, privileged
  without an end date
  reason: It is fine here`; got != want {
		t.Errorf("the plan says\n%s\nwant\n%s", got, want)
	}
	r.decide(reopen, good.FindingInput)
}

// acceptedAsShown accepts a finding as it is and returns the input.
func (r *rig) acceptedAsShown(host, check, object string) controller.AcceptInput {
	r.t.Helper()
	in := r.shown(host, check, object)
	r.decide(accept, in)
	return in
}

// The report names the user, also where a token of hers decided.
func TestWhoAccepted(t *testing.T) {
	r := newRig(t)
	r.world("h")
	r.days("h", 1, map[int]step{0: is(unlocked("guest"))})
	in := r.shown("h", "accounts.empty-password", "account:guest")
	token := r.env(core.Principal{Actor: "token:t1", UserID: "u1", TokenID: "t1", Scope: core.ScopeAdmin})
	apply := func() {
		t.Helper()
		if _, err := action(t, accept).Handler.Apply(context.Background(), token, json.RawMessage(mustJSON(t, in))); err != nil {
			t.Fatal(err)
		}
	}
	verify := func(name string, in any) error {
		return action(t, name).Handler.Verify(context.Background(), token, json.RawMessage(mustJSON(t, in)), json.RawMessage(`null`))
	}
	apply()
	if got := r.accepted("h", "accounts.empty-password"); got.By != "mia" {
		t.Errorf("what mia accepted with a token is accepted by %q", got.By)
	}
	// After a restart in the middle of a change its own input is all that is
	// left to tell whether it was made.
	if err := verify(accept, in); err != nil {
		t.Error(err)
	}
	if err := verify(reopen, in.FindingInput); err == nil || !strings.HasSuffix(err.Error(), "is still accepted") {
		t.Errorf("an acceptance that holds is taken for a withdrawn one: %v", err)
	}
	r.exec(`UPDATE baseline_acceptances SET severity = 'medium'`) // which the finding was by then
	if err := verify(accept, in); err != nil {
		t.Error(err)
	}
	for _, other := range []string{"reason = 'x'", "until = '2027-01-31'", "severity = 'critical'", "fingerprint = 'x'"} {
		apply()
		r.exec(`UPDATE baseline_acceptances SET ` + other)
		if err := verify(accept, in); err == nil || !strings.HasSuffix(err.Error(), "was not accepted as the change says") {
			t.Errorf("an acceptance with %s is taken for this one: %v", other, err)
		}
	}
}
