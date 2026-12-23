package controller_test

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/baseline/controller"
	"github.com/darkraise/darkpanel/internal/modules/baseline/facts"
	"github.com/darkraise/darkpanel/internal/modules/baseline/report"
	"github.com/darkraise/darkpanel/internal/modules/baseline/rules"
	"github.com/darkraise/darkpanel/internal/modules/firewall"
)

// step is what happens on a day before the host is checked.
type step func(r *rig, host string)

func is(changes ...func(*world)) step {
	return func(r *rig, host string) { r.change(host, changes...) }
}

func accepts(check, object, until string) step {
	return func(r *rig, host string) {
		r.accept(host, check, object, func(in *controller.AcceptInput) { in.Until = until })
	}
}

func withdraws(check, object string) step {
	return func(r *rig, host string) {
		r.decide("baseline.finding.reopen", controller.FindingInput{HostID: host, Check: check, Object: object})
	}
}

// days checks a host once a day, n times, after the steps of each day, and
// returns the day and the title of each message.
func (r *rig) days(host string, n int, steps map[int]step) (told []string) {
	r.t.Helper()
	for d := range n {
		if s := steps[d]; s != nil {
			s(r, host)
		}
		before := len(r.titles(host))
		r.check(host)
		for _, title := range r.titles(host)[before:] {
			told = append(told, fmt.Sprintf("%d: %s", d, title))
		}
		r.fake.Advance(day)
	}
	return told
}

// rootSignsIn lets root in with a password: critical where SSH is open, else
// high.
func rootSignsIn(stranger string) func(*world) {
	return func(w *world) {
		w.facts.SSH.Passwords = []facts.Password{{Account: "root", Ways: []string{"password"}}}
		for _, row := range w.exposure.Rows {
			if row.Port == 22 && row.Family == "v4" {
				row.Classes[0].Stranger = stranger
			}
		}
	}
}

// A host without a firewall. firewall.off is high while app listens at a port
// that no rule names, and medium without it.
func noFirewall(w *world) { w.firewall("off", "open", "refused") }
func app(w *world)        { w.listens(8080, "python3", "open", "policy") }
func noApp(w *world)      { w.closes(8080) }

// jailed keeps the brake on password guessing out of the way.
func jailed(w *world) { w.fail2ban.Installed, w.fail2ban.Jails = true, []rules.Jail{{Name: "sshd"}} }

func TestTelling(t *testing.T) {
	late := errcode.New(errcode.DeadlineExceeded, "x")
	const fresh, again = "New security findings on web-h: ", "Accepted findings on web-h are open again: "
	const uid0, empty, privileged, root = "accounts.uid0", "accounts.empty-password", "docker.privileged", "ssh.root-password"
	for _, c := range []struct {
		name  string
		days  int
		steps map[int]step
		told  []string
	}{
		{"nothing is wrong", 9, nil, nil},
		{"the first report", 2, map[int]step{0: is(redis, unlocked("guest"), outdated("old"))}, []string{"0: Security check of web-h: 1 critical, 1 high"}},
		{"the first report, with nothing severe", 2, map[int]step{0: is(outdated("old"))}, nil},
		{"one that is new", 4, map[int]step{1: is(toor)}, []string{"1: " + fresh + "1 critical"}},
		{"several that are new", 3, map[int]step{1: is(redis, toor, unlocked("a"), unlocked("b"), outdated("c"))}, []string{"1: " + fresh + "2 critical, 2 high"}},
		{"new ones that are not severe", 3, map[int]step{1: is(outdated("old"))}, nil},
		{"one is new beside one that is known", 4, map[int]step{1: is(toor), 2: is(unlocked("a"))}, []string{"1: " + fresh + "1 critical", "2: " + fresh + "1 high"}},
		{"an update waits, is installed, and another waits", 20, map[int]step{1: is(waits("openssl")), 10: is(waits()), 11: is(waits("curl"))},
			[]string{"8: " + fresh + "1 high", "18: " + fresh + "1 high"}},
		{"a setting is repaired and broken again", 5, map[int]step{1: is(toor), 2: is(noToor), 3: is(toor)}, []string{"1: " + fresh + "1 critical", "3: " + fresh + "1 critical"}},
		{"a container is away for two days", 8, map[int]step{1: is(runs("vpn")), 3: is(stops("vpn")), 5: is(runs("vpn"))}, []string{"1: " + fresh + "1 high"}},
		{"a container is away for nine days", 15, map[int]step{1: is(runs("vpn")), 3: is(stops("vpn")), 12: is(runs("vpn"))},
			[]string{"1: " + fresh + "1 high", "12: " + fresh + "1 high"}},
		{"a check is unknown for four days", 8, map[int]step{1: is(toor), 2: is(loses(facts.PartAccounts)), 6: is(finds(facts.PartAccounts))}, []string{"1: " + fresh + "1 critical"}},
		{"it is gone when the check works again, and comes back", 9, map[int]step{1: is(toor), 2: is(loses(facts.PartAccounts)), 4: is(finds(facts.PartAccounts), noToor), 6: is(toor)},
			[]string{"1: " + fresh + "1 critical", "6: " + fresh + "1 critical"}},
		{"nobody can look for eight days", 12, map[int]step{1: is(toor), 2: is(loses(facts.PartAccounts)), 10: is(finds(facts.PartAccounts))},
			[]string{"1: " + fresh + "1 critical", "10: " + fresh + "1 critical"}},
		{"nobody can look at an accepted one for eight days", 12, map[int]step{1: is(toor), 2: both(accepts(uid0, "account:toor", ""), is(loses(facts.PartAccounts))), 10: is(finds(facts.PartAccounts))},
			[]string{"1: " + fresh + "1 critical"}},
		{"a port comes and goes without a firewall", 8, map[int]step{1: is(noFirewall, app), 2: is(noApp), 3: is(app), 5: is(noApp), 6: is(app)}, []string{"1: " + fresh + "1 high"}},
		{"a port opens for the first time in days without a firewall", 12, map[int]step{1: is(noFirewall, app), 2: is(noApp), 10: is(app)},
			[]string{"1: " + fresh + "1 high", "10: " + fresh + "1 high"}},
		{"it becomes critical", 5, map[int]step{1: is(jailed, rootSignsIn("refused")), 3: is(rootSignsIn("open"))}, []string{"1: " + fresh + "1 high", "3: " + fresh + "1 critical"}},
		{"it becomes less severe and critical again", 6, map[int]step{1: is(jailed, rootSignsIn("open")), 3: is(rootSignsIn("refused")), 4: is(rootSignsIn("open"))},
			[]string{"1: " + fresh + "1 critical", "4: " + fresh + "1 critical"}},

		// What a failed read makes more severe is no news, and neither is the
		// answer when it is what was known before.
		{"the read that sets the severity fails", 6, map[int]step{1: is(jailed, rootSignsIn("refused")), 2: is(fails("firewall.exposure", late)), 4: is(fails("firewall.exposure", nil))},
			[]string{"1: " + fresh + "1 high"}},
		{"it fails while it is critical", 7, map[int]step{1: is(jailed, rootSignsIn("open")), 2: is(fails("firewall.exposure", late)), 4: is(fails("firewall.exposure", nil))},
			[]string{"1: " + fresh + "1 critical"}},
		{"it is critical when the read works again", 7, map[int]step{1: is(jailed, rootSignsIn("refused")), 2: is(fails("firewall.exposure", late)), 4: is(fails("firewall.exposure", nil), rootSignsIn("open"))},
			[]string{"1: " + fresh + "1 high", "4: " + fresh + "1 critical"}},
		{"it is new, and the read fails", 5, map[int]step{1: is(jailed, rootSignsIn("open"), fails("firewall.exposure", late)), 3: is(fails("firewall.exposure", nil))},
			[]string{"1: " + fresh + "1 high", "3: " + fresh + "1 critical"}},
		{"it was less severe when the read failed", 7, map[int]step{1: is(jailed, rootSignsIn("open")), 2: is(rootSignsIn("refused")), 3: is(fails("firewall.exposure", late)),
			5: is(fails("firewall.exposure", nil), rootSignsIn("open"))}, []string{"1: " + fresh + "1 critical", "5: " + fresh + "1 critical"}},
		{"the read fails at the first check", 4, map[int]step{0: is(jailed, rootSignsIn("open"), fails("firewall.exposure", late)), 2: is(fails("firewall.exposure", nil))},
			[]string{"0: Security check of web-h: 1 high", "2: " + fresh + "1 critical"}},
		{"it would be medium", 5, map[int]step{1: is(func(w *world) { w.auto.Enabled = false }, fails("system.updates", late)), 3: is(fails("system.updates", nil))}, nil},

		// An acceptance keeps a finding quiet until it ends, which is told once.
		{"accepted", 12, map[int]step{1: is(toor), 2: accepts(uid0, "account:toor", "")}, []string{"1: " + fresh + "1 critical"}},
		{"accepted, repaired and broken again", 9, map[int]step{1: is(toor), 2: accepts(uid0, "account:toor", ""), 4: is(noToor), 6: is(toor)}, []string{"1: " + fresh + "1 critical"}},
		{"its last day passes", 9, map[int]step{1: is(toor), 2: accepts(uid0, "account:toor", "2026-12-26")}, []string{"1: " + fresh + "1 critical", "5: " + again + "1 critical"}},
		{"it is withdrawn", 7, map[int]step{1: is(toor), 2: accepts(uid0, "account:toor", ""), 4: withdraws(uid0, "account:toor")},
			[]string{"1: " + fresh + "1 critical", "4: " + again + "1 critical"}},
		{"it is withdrawn and accepted again", 7, map[int]step{1: is(toor), 2: accepts(uid0, "account:toor", ""), 4: both(withdraws(uid0, "account:toor"), accepts(uid0, "account:toor", ""))},
			[]string{"1: " + fresh + "1 critical"}},
		{"its value changes", 6, map[int]step{1: is(runs("vpn")), 2: accepts(privileged, "container:vpn", ""), 4: is(sharesProcesses("vpn"))},
			[]string{"1: " + fresh + "1 high", "4: " + again + "1 high"}},
		{"the value of a medium one changes", 6, map[int]step{1: is(waits("openssl")), 4: accepts("updates.security", "", ""), 5: is(waits("openssl", "curl"))}, nil},
		{"the severity of an accepted one rises", 12, map[int]step{1: is(waits("openssl")), 4: accepts("updates.security", "", "")}, []string{"8: " + again + "1 high"}},
		{"it rises to medium, and later to high", 12, map[int]step{1: is(waits("openssl")), 2: accepts("updates.security", "", "")}, []string{"8: " + fresh + "1 high"}},
		{"an accepted one of medium severity ends", 7, map[int]step{1: is(outdated("old")), 2: accepts("accounts.weak-hash", "account:old", "2026-12-26")}, nil},
		{"the last day passes while the check is unknown", 9, map[int]step{1: is(toor), 2: accepts(uid0, "account:toor", "2026-12-25"), 3: is(loses(facts.PartAccounts)), 6: is(finds(facts.PartAccounts))},
			[]string{"1: " + fresh + "1 critical", "6: " + again + "1 critical"}},
		{"it is withdrawn while the container is away", 9, map[int]step{1: is(runs("vpn")), 2: accepts(privileged, "container:vpn", ""), 3: is(stops("vpn")), 4: withdraws(privileged, "container:vpn"), 6: is(runs("vpn"))},
			[]string{"1: " + fresh + "1 high", "6: " + again + "1 high"}},
		{"a failed read ends no acceptance", 8, map[int]step{1: is(jailed, rootSignsIn("refused")), 2: accepts(root, "", ""), 3: is(fails("firewall.exposure", late)), 5: is(fails("firewall.exposure", nil))},
			[]string{"1: " + fresh + "1 high"}},
		{"it is really critical after that", 8, map[int]step{1: is(jailed, rootSignsIn("refused")), 2: accepts(root, "", ""), 3: is(fails("firewall.exposure", late)), 5: is(fails("firewall.exposure", nil), rootSignsIn("open"))},
			[]string{"1: " + fresh + "1 high", "5: " + again + "1 critical"}},
		{"its last day passes while the severity is only feared", 9, map[int]step{1: is(noFirewall, app), 2: both(accepts("firewall.off", "", "2026-12-25"), is(noApp, runs("vpn"), silent)), 5: is(app, talks)},
			[]string{"1: " + fresh + "1 high", "2: " + fresh + "1 high", "5: " + again + "1 high"}},
		{"an acceptance ends and another one is new", 8, map[int]step{1: is(toor), 2: accepts(uid0, "account:toor", "2026-12-25"), 4: is(unlocked("a"), unlocked("b"))},
			[]string{"1: " + fresh + "1 critical", "4: Security findings on web-h: 1 critical, 2 high"}},
		{"two that are new, one of them accepted at once", 5, map[int]step{1: is(unlocked("a")), 2: both(accepts(empty, "account:a", ""), is(unlocked("b")))},
			[]string{"1: " + fresh + "1 high", "2: " + fresh + "1 high"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			r.world("h")
			if told := r.days("h", c.days, c.steps); !slices.Equal(told, c.told) {
				t.Errorf("told\n%s\nwant\n%s", strings.Join(told, "\n"), strings.Join(c.told, "\n"))
			}
		})
	}
}

func both(steps ...step) step {
	return func(r *rig, host string) {
		for _, s := range steps {
			s(r, host)
		}
	}
}

// silent is a host whose Docker does not list its ports, and talks one that
// does again.
func silent(w *world) { w.exposure.DockerUnavailable = "Docker did not answer in time" }
func talks(w *world)  { w.exposure.DockerUnavailable = "" }

// While a check cannot be made its findings stand, marked as unconfirmed, for
// a week. What is forgotten is seen for the first time when it returns.
func TestWhatIsKept(t *testing.T) {
	r := newRig(t)
	r.world("h")
	start := r.clock.Now()
	on := func(d int) string { return stamped(start.Add(time.Duration(d) * day)) }
	r.days("h", 1, nil)
	r.days("h", 1, map[int]step{0: is(toor, runs("vpn"), unlocked("guest"))})
	type kept struct {
		first, seen string
		unconfirmed bool
	}
	want := func(d int, wanted map[string]*kept) {
		t.Helper()
		rep, got := r.report(admin, "h"), map[string]*kept{}
		for _, c := range rep.Checks {
			for _, f := range c.Findings {
				got[f.Object] = &kept{f.FirstSeen, f.SeenAt, f.Unconfirmed}
			}
		}
		if !maps.EqualFunc(got, wanted, func(a, b *kept) bool { return *a == *b }) {
			t.Errorf("on day %d the report has %s", d, mustJSON(t, got))
			for o, k := range got {
				t.Logf("%s: %+v, want %+v", o, *k, wanted[o])
			}
		}
		if open := rep.Counts.Critical + rep.Counts.High; open != len(wanted) {
			t.Errorf("on day %d %d count as open, want %d", d, open, len(wanted))
		}
	}
	want(1, map[string]*kept{"account:toor": {on(1), on(1), false}, "account:guest": {on(1), on(1), false}, "container:vpn": {on(1), on(1), false}})
	r.days("h", 6, map[int]step{0: is(loses(facts.PartAccounts), stops("vpn"))})
	want(7, map[string]*kept{"account:toor": {on(1), on(1), true}, "account:guest": {on(1), on(1), true}})
	if o := r.outcome("h", "accounts.uid0"); o.Outcome != report.OutcomeUnknown || o.Reason != facts.ReasonLate {
		t.Errorf("the check that cannot be made is %s, %q", o.Outcome, o.Reason)
	}
	// It is back on the sixth day after it was last there, and one of the
	// accounts is not.
	r.days("h", 1, map[int]step{0: is(finds(facts.PartAccounts), runs("vpn"), func(w *world) { w.without("guest") })})
	want(8, map[string]*kept{"account:toor": {on(1), on(8), false}, "container:vpn": {on(1), on(8), false}})
	// An account that was repaired is not remembered.
	r.days("h", 1, map[int]step{0: is(unlocked("guest"))})
	want(9, map[string]*kept{"account:toor": {on(1), on(9), false}, "account:guest": {on(9), on(9), false}, "container:vpn": {on(1), on(9), false}})
	// A week without the container, and nobody can look at the accounts either.
	r.days("h", 7, map[int]step{0: is(loses(facts.PartAccounts), stops("vpn"))})
	want(16, map[string]*kept{})
	r.days("h", 1, nil)
	if n := r.number(`SELECT count(*) FROM baseline_findings`); n != 0 {
		t.Errorf("after eight days %d findings are remembered", n)
	}
	r.days("h", 1, map[int]step{0: is(finds(facts.PartAccounts), runs("vpn"), func(w *world) { w.without("guest") })})
	want(18, map[string]*kept{"account:toor": {on(18), on(18), false}, "container:vpn": {on(18), on(18), false}})
}

// A check that a newer rule set changed says nothing at its first run, since
// what it finds need not be new on the host. The other checks do.
func TestNewRuleSetIsSilent(t *testing.T) {
	r := newRig(t)
	r.world("h")
	r.days("h", 1, nil)
	r.exec(`UPDATE baseline_reports SET rule_set = 0`)
	if told := r.days("h", 3, map[int]step{0: is(toor, redis)}); told != nil {
		t.Errorf("the first run of new rules tells %q", told)
	}
	if n := r.number(`SELECT rule_set FROM baseline_reports`); n != 1 {
		t.Errorf("the report is one of rule set %d", n)
	}
	if told := r.days("h", 1, map[int]step{0: is(unlocked("a"))}); len(told) != 1 {
		t.Errorf("after that a new finding tells %q", told)
	}
	// An acceptance that new rules ended is not told either.
	r.accept("h", "accounts.uid0", "account:toor", nil)
	r.exec(`UPDATE baseline_reports SET rule_set = 0`)
	r.exec(`UPDATE baseline_acceptances SET fingerprint = 'of the old rules'`)
	if told := r.days("h", 3, nil); told != nil {
		t.Errorf("the end of an acceptance by new rules tells %q", told)
	}
	if a := r.accepted("h", "accounts.uid0"); a == nil || a.Ended != report.EndedChanged {
		t.Errorf("the acceptance is %+v, want it ended", a)
	}

	// Of two checks only the older one tells.
	outcome := func(check, severity string, since int) rules.Outcome {
		return rules.Outcome{ID: check, Since: since, Outcome: report.OutcomeFinding, Findings: []rules.Finding{{Severity: severity, Sure: severity}}}
	}
	j := rules.Judgement{Outcomes: []rules.Outcome{outcome("accounts.uid0", report.SeverityCritical, 4), outcome("sudo.passwordless", report.SeverityHigh, 3)}}
	for ruleSet, want := range map[int]string{2: "", 3: "1 high", 4: "1 critical, 1 high"} {
		if got := controller.Told(j, ruleSet).Subject; got != want {
			t.Errorf("after a report of rule set %d the message counts %q, want %q", ruleSet, got, want)
		}
	}
}

// A check with more findings than are stored cannot tell which of them are
// new. Its first report counts them all.
func TestMoreFindingsThanAreStored(t *testing.T) {
	r := newRig(t)
	r.world("h")
	var all []func(*world)
	for i := range 60 {
		all = append(all, runs(fmt.Sprintf("c%02d", i)))
	}
	told := r.days("h", 4, map[int]step{0: is(all...), 1: is(stops("c03"), stops("c07"))})
	if want := []string{"0: Security check of web-h: 60 high"}; !slices.Equal(told, want) {
		t.Errorf("told %q, want %q", told, want)
	}
	rep, o := r.report(admin, "h"), r.outcome("h", "docker.privileged")
	if rep.Counts.High != 58 || len(o.Findings) != report.MaxFindings || o.More == nil || o.More.High != 8 || o.Findings[49].Object != "container:c51" {
		t.Errorf("the report counts %d high and lists %d, then %+v", rep.Counts.High, len(o.Findings), o.More)
	}
	// Those that are gone are remembered by the same limit.
	for d := range 3 {
		r.days("h", 1, map[int]step{0: func(r *rig, host string) {
			r.change(host, func(w *world) {
				w.facts.Docker.Containers = nil
				for i := range 60 {
					runs(fmt.Sprintf("d%d-%02d", d, i))(w)
				}
			})
		}})
	}
	if open, gone := r.number(`SELECT count(*) FROM baseline_findings WHERE gone_at = ''`), r.number(`SELECT count(*) FROM baseline_findings WHERE gone_at <> ''`); open != 50 || gone != 50 {
		t.Errorf("%d findings are open and %d remembered, want 50 of each", open, gone)
	}
	if n := r.number(`SELECT count(*) FROM baseline_findings WHERE object LIKE 'container:d1-%'`); n != 50 {
		t.Errorf("%d of those that went last are remembered", n)
	}
}

// Those that are not listed count as severe as they surely are, and those that
// are listed can become more severe like any other.
func TestManyFindingsBecomeMoreSevere(t *testing.T) {
	r := newRig(t)
	r.world("h")
	all := []func(*world){loses(facts.PartSSH)}
	for i := range 60 {
		all = append(all, unlocked(fmt.Sprintf("u%02d", i)))
	}
	emptyAllowed := func(w *world) { w.facts.SSH.Settings["permitemptypasswords"] = []string{"yes"} }
	told := r.days("h", 4, map[int]step{0: is(all...), 1: is(finds(facts.PartSSH)), 2: is(emptyAllowed)})
	if want := []string{"0: Security check of web-h: 50 high", "2: New security findings on web-h: 50 critical"}; !slices.Equal(told, want) {
		t.Errorf("told %q, want %q", told, want)
	}
}

func TestMessages(t *testing.T) {
	r := newRig(t)
	r.world("h")
	r.exec(`UPDATE core_hosts SET name = 'web-1'`)
	r.days("h", 4, map[int]step{
		0: is(redis, unlocked("guest"), unlocked("test")),
		1: is(unlocked("third")),
		2: is(toor, unlocked("fourth")),
		3: both(withdrawAll("accounts.empty-password", "account:guest"), withdrawAll("accounts.empty-password", "account:third")),
	})
	r.accept("h", "accounts.empty-password", "account:guest", nil)
	r.days("h", 1, map[int]step{0: both(withdraws("accounts.empty-password", "account:guest"), is(runs("vpn")))})
	want := []message{
		{"h", "critical", "Security check of web-1: 1 critical, 2 high",
			"The first security check of web-1 found 1 critical, 2 high. The host's Security tab says what to do."},
		{"h", "warning", "New security findings on web-1: 1 high",
			"The security check of web-1 found 1 high that was not there, or less severe, before. The host's Security tab says what to do."},
		{"h", "critical", "New security findings on web-1: 1 critical, 1 high",
			"The security check of web-1 found 1 critical, 1 high that were not there, or less severe, before. The host's Security tab says what to do."},
		{"h", "warning", "Accepted findings on web-1 are open again: 2 high",
			"The acceptance of 2 high on web-1 ended. The host's Security tab says why."},
		{"h", "warning", "Security findings on web-1: 2 high",
			"The security check of web-1 found 2 high that are new or no longer accepted. The host's Security tab says what to do."},
	}
	got := r.messages("")
	if !slices.Equal(got, want) {
		t.Errorf("messages\n%s\nwant\n%s", mustJSON(t, texts(got)), mustJSON(t, texts(want)))
	}
	if keys := r.number(`SELECT count(DISTINCT dedupe_key) FROM notify_events WHERE dedupe_key LIKE 'baseline:h:2026-12-2_T11:59:30Z'`); keys != len(want) {
		t.Errorf("%d messages have a key of their own by host and time", keys)
	}

	// The end of a medium acceptance is no message, and the report is stored.
	r.days("h", 1, map[int]step{0: is(outdated("old"))})
	r.accept("h", "accounts.weak-hash", "account:old", nil)
	r.days("h", 1, map[int]step{0: withdraws("accounts.weak-hash", "account:old")})
	if n := len(r.messages("")); n != len(want) {
		t.Errorf("the end of a medium acceptance brought %d messages", n-len(want))
	}
	if at := r.report(admin, "h").CheckedAt; at != stamped(r.clock.Now().Add(-day)) {
		t.Errorf("the report is of %s", at)
	}
}

// withdrawAll accepts a finding as it stands and takes that back.
func withdrawAll(check, object string) step {
	return both(accepts(check, object, ""), withdraws(check, object))
}

func texts(list []message) (out [][]string) {
	for _, m := range list {
		out = append(out, []string{m.severity, m.title, m.body})
	}
	return out
}

// A host that invents findings gets its report, and a message with a number
// that a message may hold.
func TestAHostThatInventsFindings(t *testing.T) {
	r := newRig(t)
	r.world("h")
	r.change("h", func(w *world) {
		w.facts.Apt = &facts.Apt{}
		for i := range 6000 { // of each list a check takes 5,000
			w.facts.Apt.Unsigned = append(w.facts.Apt.Unsigned, fmt.Sprintf("/etc/apt/%d.list", i))
			w.facts.Apt.Settings = append(w.facts.Apt.Settings, fmt.Sprintf("Acquire::X%d", i))
		}
		for i := range 2000 {
			w.updates.Upgradable = append(w.updates.Upgradable, rules.Upgradable{Name: fmt.Sprintf("p%04d", i), From: "1.0", Security: true})
		}
	})
	r.days("h", 1, nil)
	if got := r.titles("h"); !slices.Equal(got, []string{"Security check of web-h: 9999 high"}) {
		t.Errorf("told %q", got)
	}
	if rep := r.report(admin, "h"); rep.Counts.High != 10000 {
		t.Errorf("the report counts %d high", rep.Counts.High)
	}
	if stored, waiting := r.number(`SELECT count(*) FROM baseline_findings WHERE check_id = 'apt.unsigned'`), r.number(`SELECT count(*) FROM baseline_updates`); stored != 50 || waiting != 1000 {
		t.Errorf("%d findings and %d updates are stored, want 50 and 1000", stored, waiting)
	}
}

// The day from which on an update waits outlives a check that could not read
// the updates, and ends when the package is upgraded.
func TestSinceWhenUpdatesWait(t *testing.T) {
	r := newRig(t)
	r.world("h")
	r.days("h", 6, map[int]step{0: is(waits("openssl")), 2: is(waits("openssl", "curl")), 3: is(fails("system.updates", errcode.New(errcode.Internal, "x"))), 5: is(fails("system.updates", nil))})
	list := func() string {
		rows, err := r.db.Read().Query(`SELECT package || ' ' || installed || ' ' || substr(first_seen, 1, 10) || ' ' || assumed FROM baseline_updates ORDER BY package`)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		var out []string
		for rows.Next() {
			var one string
			if err := rows.Scan(&one); err != nil {
				t.Fatal(err)
			}
			out = append(out, one)
		}
		return strings.Join(out, ", ")
	}
	// Whoever waited when Darkpanel first looked counts as two days old.
	if got := list(); got != "curl 1.0 2026-12-24 0, openssl 1.0 2026-12-20 1" {
		t.Errorf("waiting are %s", got)
	}
	r.days("h", 1, map[int]step{0: is(func(w *world) { w.updates.Upgradable = w.updates.Upgradable[1:]; w.updates.Upgradable[0].From = "1.1" })})
	if got := list(); got != "curl 1.1 2026-12-28 0" {
		t.Errorf("after an upgrade of both waiting are %s", got)
	}
}

// What the last check left tells the rules what the answers of a host do not.
func TestTheRulesKnowTheLastCheck(t *testing.T) {
	r := newRig(t)

	// Since when a restart is due.
	r.world("restart")
	told := r.days("restart", 16, map[int]step{0: is(func(w *world) {
		w.facts.OS.Container, w.facts.OS.UptimeSeconds, w.reboot.Required = "", int64((100 * day).Seconds()), true
	})})
	if want := []string{"14: New security findings on web-restart: 1 high"}; !slices.Equal(told, want) {
		t.Errorf("of a restart it told %q, want %q", told, want)
	}

	// Who could sign in when sshd was asked about everybody.
	r.world("names")
	r.days("names", 1, map[int]step{0: is(func(w *world) {
		w.facts.SSH.Passwords = []facts.Password{{Account: "anna", Ways: []string{"password"}}, {Account: "deploy", Ways: []string{"password"}}}
	})})
	r.accept("names", "ssh.password", "", nil)
	r.days("names", 1, map[int]step{0: is(func(w *world) {
		w.facts.SSH.Passwords = w.facts.SSH.Passwords[:1]
		w.facts.Failed = append(w.facts.Failed, facts.Gap{Part: facts.PartSSH, Reason: "x", Partly: true})
	})})
	if f := r.only("names", "ssh.password"); f.Value != "anna, deploy" || !f.Unconfirmed || f.Acceptance == nil || f.Acceptance.Ended != "" {
		t.Errorf("once sshd was asked about one of two accounts, the finding is %+v, %+v", f, f.Acceptance)
	}

	// That the port of a container was closed. Open again, it is a finding, also
	// while Docker does not say whose it is.
	r.world("port")
	published := func(w *world) {
		w.listens(6379, "docker-proxy", "open", "docker")
		w.exposure.Rows[len(w.exposure.Rows)-1].Container = &firewall.ExposureContainer{Name: "cache"}
	}
	unnamed := func(w *world) {
		w.listens(6379, "docker-proxy", "open", "docker")
		w.exposure.DockerUnavailable = "x"
	}
	r.days("port", 3, map[int]step{0: is(runs("cache"), published), 1: is(func(w *world) { w.closes(6379) }), 2: is(unnamed, loses(facts.PartDocker))})
	if f := r.only("port", "ports.no-login-service"); f.Unconfirmed || f.Value != "process docker-proxy" {
		t.Errorf("a port that is open again is %+v", f)
	}

	// When the host joined. From then on automatic updates have to run.
	for host, c := range map[string]struct{ set, want string }{"old": {"last_seen_at", report.OutcomeFinding}, "enrolled": {"enrolled_at", report.OutcomePassed}, "added": {"created_at", report.OutcomePassed}} {
		r.world(host)
		r.exec(`UPDATE core_hosts SET `+c.set+` = ? WHERE id = ?`, stamped(r.fake.Now()), host)
		r.days(host, 1, map[int]step{0: is(func(w *world) { w.stale = true })})
		if got := r.outcome(host, "updates.automatic"); got.Outcome != c.want {
			t.Errorf("automatic updates that never ran are %s on the host %s, want %s", got.Outcome, host, c.want)
		}
	}
}

// An acceptance outlives its end by 90 days, and its finding too, unless
// nobody could look.
func TestHowLongAcceptancesAreKept(t *testing.T) {
	for _, c := range []struct {
		name  string
		steps map[int]step // from the day after they were accepted
		gone  map[string]int
	}{
		// toor is seen for the last time on day 0 and late on day 20. The one of b
		// ends at midnight after day 2.
		{"every check is made", map[int]step{1: is(noToor), 21: is(func(w *world) { w.without("late") })}, map[string]int{"toor": 91, "late": 111, "b": 93}},
		{"nobody can look for some days", map[int]step{1: is(noToor), 21: is(func(w *world) { w.without("late") }), 85: is(loses(facts.PartAccounts)), 115: is(finds(facts.PartAccounts))},
			map[string]int{"toor": 115, "late": 115, "b": 93}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			r.world("h")
			r.days("h", 1, map[int]step{0: is(toor, unlocked("late"), unlocked("b"))})
			r.accept("h", "accounts.uid0", "account:toor", nil)
			r.accept("h", "accounts.empty-password", "account:late", nil)
			r.accept("h", "accounts.empty-password", "account:b", func(in *controller.AcceptInput) { in.Until = "2026-12-24" })
			gone := map[string]int{}
			for d := 1; d < 120; d++ {
				r.days("h", 1, map[int]step{0: c.steps[d]})
				for name := range c.gone {
					if gone[name] == 0 && r.number(`SELECT count(*) FROM baseline_acceptances WHERE object = ?`, "account:"+name) == 0 {
						gone[name] = d
					}
				}
			}
			if !maps.Equal(gone, c.gone) {
				t.Errorf("the acceptances went on the days %v, want %v", gone, c.gone)
			}
		})
	}
}
