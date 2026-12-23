package controller_test

import (
	"fmt"
	"maps"
	"math/rand/v2"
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

func noRedis(w *world) { w.closes(6379) }

// jailed keeps the brake on password guessing out of the way.
func jailed(w *world) { w.fail2ban.Installed, w.fail2ban.Jails = true, []rules.Jail{{Name: "sshd"}} }

func TestTelling(t *testing.T) {
	late := errcode.New(errcode.DeadlineExceeded, "x")
	const fresh, again = "New security findings on web-h: ", "Accepted findings on web-h are open again: "
	const uid0, empty, privileged, root = "accounts.uid0", "accounts.empty-password", "docker.privileged", "ssh.root-password"
	many := []func(*world){stops("vpn")}
	for i := range 50 {
		many = append(many, runs(fmt.Sprintf("a%02d", i)))
	}
	many = append(many, runs("vpn"))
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
		{"a container that others push out of the list is away for a day", 6, map[int]step{1: is(runs("vpn")), 2: is(many...), 3: is(stops("vpn"), func(w *world) { w.facts.Docker.Containers = w.facts.Docker.Containers[:5] }), 4: is(runs("vpn"))},
			[]string{"1: " + fresh + "1 high", "2: " + fresh + "50 high"}},
		{"a check is unknown for four days", 8, map[int]step{1: is(toor), 2: is(loses(facts.PartAccounts)), 6: is(finds(facts.PartAccounts))}, []string{"1: " + fresh + "1 critical"}},
		{"nobody can look at the first check", 5, map[int]step{0: is(toor, loses(facts.PartAccounts)), 2: is(finds(facts.PartAccounts))}, []string{"2: " + fresh + "1 critical"}},
		{"it is gone when the check works again, and comes back", 9, map[int]step{1: is(toor), 2: is(loses(facts.PartAccounts)), 4: is(finds(facts.PartAccounts), noToor), 6: is(toor)},
			[]string{"1: " + fresh + "1 critical", "6: " + fresh + "1 critical"}},
		{"nobody can look for eight days", 12, map[int]step{1: is(toor), 2: is(loses(facts.PartAccounts)), 10: is(finds(facts.PartAccounts))},
			[]string{"1: " + fresh + "1 critical", "10: " + fresh + "1 critical"}},
		{"nobody can look at an accepted one for eight days", 12, map[int]step{1: is(toor), 2: both(accepts(uid0, "account:toor", ""), is(loses(facts.PartAccounts))), 10: is(finds(facts.PartAccounts))},
			[]string{"1: " + fresh + "1 critical"}},
		{"a port comes and goes without a firewall", 8, map[int]step{1: is(noFirewall, app), 2: is(noApp), 3: is(app), 5: is(noApp), 6: is(app)}, []string{"1: " + fresh + "1 high"}},
		{"a port opens for the first time in days without a firewall", 12, map[int]step{1: is(noFirewall, app), 2: is(noApp), 10: is(app)},
			[]string{"1: " + fresh + "1 high", "10: " + fresh + "1 high"}},
		{"a service that anybody can use comes and goes", 15, map[int]step{1: is(redis), 2: is(noRedis), 4: is(redis), 5: is(noRedis), 13: is(redis)},
			[]string{"1: " + fresh + "1 critical", "13: " + fresh + "1 critical"}},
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
		{"the last day passes, and nobody can look for months", 112, map[int]step{1: is(toor), 2: accepts(uid0, "account:toor", "2026-12-25"), 3: is(loses(facts.PartAccounts)), 110: is(finds(facts.PartAccounts))},
			[]string{"1: " + fresh + "1 critical", "110: " + again + "1 critical"}},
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
	r.byOlderRules()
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
	r.byOlderRules()
	r.exec(`UPDATE baseline_acceptances SET fingerprint = 'of the old rules'`)
	if told := r.days("h", 3, nil); told != nil {
		t.Errorf("the end of an acceptance by new rules tells %q", told)
	}
	if a := r.accepted("h", "accounts.uid0"); a == nil || a.Ended != report.EndedChanged {
		t.Errorf("the acceptance is %+v, want it ended", a)
	}

	// New rules can need what the host's agent learns to read only with its own
	// update. The first run is then the first that could make the check.
	r.world("late")
	r.days("late", 1, nil)
	r.byOlderRules()
	told := r.days("late", 5, map[int]step{0: is(toor, loses(facts.PartAccounts)), 2: is(finds(facts.PartAccounts)), 3: is(unlocked("a"))})
	if want := []string{"3: New security findings on web-late: 1 high"}; !slices.Equal(told, want) {
		t.Errorf("where the agent was updated after the controller it told %q, want %q", told, want)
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

// byOlderRules makes every report one of the rules before.
func (r *rig) byOlderRules() {
	r.t.Helper()
	r.exec(`UPDATE baseline_reports SET rule_set = 0, outcomes_json = replace(outcomes_json, '"rules":1', '"rules":0')`)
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

// What an admin accepted takes no place among those that are listed. It stands
// beside them, counts apart and can be withdrawn there, however many others are
// worse or come first by their names.
func TestAcceptedBesideMoreThanAreListed(t *testing.T) {
	r := newRig(t)
	r.world("h")
	const check, object = "docker.privileged", "container:zz"
	var others []func(*world)
	for i := range 60 {
		others = append(others, runs(fmt.Sprintf("c%02d", i)))
	}
	hidden := func(w *world) {
		w.facts.Docker.Containers = slices.DeleteFunc(w.facts.Docker.Containers, func(c facts.Container) bool { return c.Name >= "c50" && c.Name < "d" })
		w.facts.Failed = append(w.facts.Failed, facts.Gap{Part: facts.PartDocker, Reason: "x", Partly: true})
	}
	r.days("h", 1, map[int]step{0: is(runs("zz"))})
	r.accept("h", check, object, nil)
	for _, c := range []struct {
		name                         string
		step                         step
		high, accepted, listed, more int
		told                         string
	}{
		{"60 others appear", is(others...), 60, 1, 51, 10, "New security findings on web-h: 60 high"},
		{"nobody can look", is(loses(facts.PartDocker)), 60, 1, 51, 10, ""},
		{"it is away", is(finds(facts.PartDocker), stops("zz")), 60, 0, 50, 10, ""},
		// It is none of the ten that were not listed, whom nobody saw this time.
		{"it is back beside those that are listed", is(runs("zz"), hidden), 60, 1, 51, 10, ""},
		{"everything was seen", is(append(others[50:], finds(facts.PartDocker))...), 60, 1, 51, 10, ""},
		{"it is withdrawn", withdraws(check, object), 61, 0, 50, 11, "Accepted findings on web-h are open again: 1 high"},
	} {
		told := r.days("h", 1, map[int]step{0: c.step})
		if got := strings.TrimPrefix(strings.Join(told, "\n"), "0: "); got != c.told {
			t.Errorf("%s: it told %q, want %q", c.name, got, c.told)
		}
		counts, o := r.report(admin, "h").Counts, r.outcome("h", check)
		if counts.High != c.high || counts.Accepted != c.accepted || counts != r.row("h").Counts || len(o.Findings) != c.listed || o.More == nil || *o.More != (report.Severities{High: c.more}) {
			t.Errorf("%s: %d high and %d accepted, %d listed and %+v more; want %d, %d, %d and %d", c.name, counts.High, counts.Accepted, len(o.Findings), o.More, c.high, c.accepted, c.listed, c.more)
		}
	}
}

// While nobody can look again, those that are not listed stay counted, also
// once every one that is listed was accepted.
func TestEveryListedFindingIsAccepted(t *testing.T) {
	r := newRig(t)
	r.world("h")
	r.days("h", 1, map[int]step{0: accountsWithoutPassword("u", 52)})
	for _, f := range r.outcome("h", "accounts.empty-password").Findings {
		r.accept("h", "accounts.empty-password", f.Object, nil)
	}
	for d, s := range []step{is(loses(facts.PartAccounts)), is(finds(facts.PartAccounts))} {
		told := r.days("h", 1, map[int]step{0: s})
		if c := r.report(admin, "h").Counts; c.High != 2 || c.Accepted != 50 || told != nil {
			t.Errorf("on day %d %d are high and %d accepted, told %q; want 2 and 50, and no message", d+1, c.High, c.Accepted, told)
		}
	}
}

// accountsWithoutPassword adds n accounts whose names begin with prefix.
func accountsWithoutPassword(prefix string, n int) step {
	return is(func(w *world) {
		for i := range n {
			unlocked(fmt.Sprintf("%s%02d", prefix, i))(w)
		}
	})
}

// A message counts every finding that is new, also those that the report does
// not list, and none that is only pushed out of the list by others.
func TestManyNewFindings(t *testing.T) {
	r := newRig(t)
	for host, c := range map[string]struct {
		steps map[int]step
		told  []string
	}{
		"at once":     {map[int]step{1: accountsWithoutPassword("u", 60)}, []string{"1: New security findings on web-at once: 60 high"}},
		"beside some": {map[int]step{1: accountsWithoutPassword("u", 45), 2: accountsWithoutPassword("a", 30), 4: accountsWithoutPassword("b", 5)}, []string{"1: New security findings on web-beside some: 45 high", "2: New security findings on web-beside some: 30 high"}},
	} {
		r.world(host)
		if told := r.days(host, 6, c.steps); !slices.Equal(told, c.told) {
			t.Errorf("told\n%s\nwant\n%s", strings.Join(told, "\n"), strings.Join(c.told, "\n"))
		}
	}
}

// Findings beyond those that are listed stay open and counted as well while
// nobody can look again, for a week, and are no news when the check works
// again.
func TestNobodyCanLookAtManyFindings(t *testing.T) {
	r := newRig(t)
	r.world("h")
	const check = "accounts.empty-password"
	// secured locks those accounts whose names lie between two. partly lets the
	// host say that it did not read every account.
	secured := func(from, to string) func(*world) {
		return func(w *world) {
			for i, a := range w.facts.Accounts {
				if a.Password == "none" && a.Name >= from && a.Name < to {
					w.facts.Accounts[i].Password = "locked"
				}
			}
		}
	}
	partly := func(w *world) {
		w.facts.Failed = append(w.facts.Failed, facts.Gap{Part: facts.PartAccounts, Reason: "/etc/passwd line 90", Partly: true})
	}
	for d, c := range []struct {
		step         step
		high, listed int
		told         string
	}{
		{accountsWithoutPassword("u", 70), 70, 50, "Security check of web-h: 70 high"},
		{is(loses(facts.PartAccounts)), 70, 50, ""},
		{nil, 70, 50, ""},
		{is(finds(facts.PartAccounts), secured("u00", "u05")), 65, 50, ""},
		// Those that move up into the list do not count twice.
		{is(partly, secured("u05", "u15")), 55, 50, ""},
		{is(secured("u15", "u40")), 30, 30, ""},
		{is(finds(facts.PartAccounts), secured("u40", "u41")), 29, 29, ""},
		{accountsWithoutPassword("v", 41), 70, 50, "New security findings on web-h: 41 high"},
		{is(loses(facts.PartAccounts)), 70, 50, ""},
		{nil, 70, 50, ""}, {nil, 70, 50, ""}, {nil, 70, 50, ""}, {nil, 70, 50, ""}, {nil, 70, 50, ""},
		{nil, 0, 0, ""},
		{is(finds(facts.PartAccounts)), 70, 50, "New security findings on web-h: 70 high"},
		// Nothing is left of what could be looked at.
		{is(partly, secured("a", "z")), 0, 0, ""},
	} {
		told := r.days("h", 1, map[int]step{0: c.step})
		if got := strings.TrimPrefix(strings.Join(told, "\n"), "0: "); got != c.told {
			t.Errorf("on day %d it told %q, want %q", d, got, c.told)
		}
		high, row, listed := r.report(admin, "h").Counts.High, r.row("h"), len(r.outcome("h", check).Findings)
		if high != c.high || high != row.Counts.High || listed != c.listed {
			t.Errorf("on day %d the report counts %d high and lists %d, the list counts %d; want %d and %d", d, high, listed, row.Counts.High, c.high, c.listed)
		}
	}
}

// The week counts from the last check that found as many. After it, findings
// that are not listed are forgotten like any other.
func TestHowLongFindingsBeyondTheListCount(t *testing.T) {
	r := newRig(t)
	r.world("h")
	// Of 60 files the last ten are in /srv, and not listed.
	search := func(srv bool, unfinished ...string) step {
		return is(func(w *world) {
			w.facts.Setuid = &facts.Setuid{Unfinished: unfinished}
			for i := range 50 {
				w.facts.Setuid.Files = append(w.facts.Setuid.Files, facts.SetuidFile{Path: fmt.Sprintf("/opt/%02d", i)})
			}
			for i := 0; srv && i < 10; i++ {
				w.facts.Setuid.Files = append(w.facts.Setuid.Files, facts.SetuidFile{Path: fmt.Sprintf("/srv/%02d", i)})
			}
		})
	}
	told := map[int]string{0: "0: Security check of web-h: 60 high", 13: "0: New security findings on web-h: 10 high"}
	for d := range 14 {
		see, want := search(false, "/srv"), 60
		switch d {
		case 0, 13:
			see = search(true)
		case 5:
			see = search(true, "/home")
		case 12:
			want = 50
		}
		if got := strings.Join(r.days("h", 1, map[int]step{0: see}), ", "); got != told[d] {
			t.Errorf("on day %d it told %q, want %q", d, got, told[d])
		}
		if high := r.report(admin, "h").Counts.High; high != want {
			t.Errorf("on day %d the report counts %d high, want %d", d, high, want)
		}
	}
}

// The worst findings are listed, also when the last check could not look at
// them again.
func TestTheWorstFindingsAreListed(t *testing.T) {
	r := newRig(t)
	r.world("h")
	owned := func(path, by string) facts.File {
		return facts.File{Path: path, Owner: by, Group: "root", Mode: "0644"}
	}
	r.days("h", 2, map[int]step{
		0: is(func(w *world) { w.facts.Files = []facts.File{owned("/opt/z", "deploy")} }),
		1: is(func(w *world) {
			w.facts.Files, w.facts.Failed = nil, []facts.Gap{{Part: facts.PartFiles, Reason: "x", Partly: true}}
			for i := range 55 {
				w.facts.Files = append(w.facts.Files, owned(fmt.Sprintf("/opt/a%02d", i), "4711")) // an id that no account has: low
			}
		}),
	})
	o := r.outcome("h", "files.root-runs-writable")
	if len(o.Findings) != 50 || o.Findings[0].Object != "file:/opt/z" || o.Findings[0].Severity != "high" || o.Findings[1].Object != "file:/opt/a00" || o.More == nil || *o.More != (report.Severities{Low: 6}) {
		t.Errorf("%d findings are listed, and %+v more: %+v", len(o.Findings), o.More, o.Findings)
	}
}

// Whatever part of a host the checks can see from day to day, and whichever of
// its findings an admin accepts, one that stays as it is keeps its number of
// findings, stores no more open ones than a report lists, and brings no message
// after the first.
func TestAHostThatStaysAsItIs(t *testing.T) {
	random := rand.New(rand.NewPCG(7, 2026)) //nolint:gosec // G404: the same histories at every run
	r := newRig(t)
	for i := range 12 {
		host := fmt.Sprintf("h%02d", i)
		r.world(host)
		n := 1 + random.IntN(90)
		var all []facts.Account
		var running []facts.Container
		r.change(host, func(w *world) {
			for i := range n {
				unlocked(fmt.Sprintf("u%02d", i))(w)
				runs(fmt.Sprintf("c%02d", i))(w)
			}
			all, running = w.facts.Accounts, w.facts.Docker.Containers
		})
		sights := []string{"all"}
		accepted := 0
		for d := range 14 {
			sight := []string{"all", "nothing", "a part", "a part"}[random.IntN(4)]
			if d == 0 || !slices.Contains(sights[max(0, d-5):], "all") {
				sight = "all" // what nobody can look at for a week is forgotten
			}
			sights = append(sights, sight)
			share := random.Float64()
			told := r.days(host, 1, map[int]step{0: is(func(w *world) {
				w.facts.Failed, w.facts.Accounts, w.facts.Docker.Containers = nil, all, running
				if sight == "all" {
					return
				}
				for _, part := range []string{facts.PartAccounts, facts.PartDocker} {
					w.facts.Failed = append(w.facts.Failed, facts.Gap{Part: part, Reason: "x", Partly: sight == "a part"})
				}
				w.facts.Accounts = slices.DeleteFunc(slices.Clone(all), func(facts.Account) bool { return random.Float64() < share })
				w.facts.Docker.Containers = slices.DeleteFunc(slices.Clone(running), func(facts.Container) bool { return random.Float64() < share })
			})})
			if c := r.report(admin, host).Counts; c.High != 2*n-accepted || c.Accepted != accepted || (len(told) > 0) != (d == 0) {
				t.Fatalf("a host with %d accounts and containers, of which the checks saw %q and %d were accepted: %+v, told %q", n, sights[1:], accepted, c, told)
			}
			if most := r.number(`SELECT coalesce(max(n), 0) FROM (SELECT count(*) AS n FROM baseline_findings f WHERE NOT EXISTS
				(SELECT 1 FROM baseline_acceptances a WHERE a.host_id = f.host_id AND a.check_id = f.check_id AND a.object = f.object)
				GROUP BY host_id, check_id, gone_at <> '')`); most > report.MaxFindings {
				t.Fatalf("%d open findings of one check are stored", most)
			}
			for _, check := range []string{"accounts.empty-password", "docker.privileged"} {
				listed := slices.DeleteFunc(r.outcome(host, check).Findings, func(f report.Finding) bool { return f.Acceptance != nil })
				if len(listed) > 0 && random.IntN(2) == 0 {
					r.accept(host, check, listed[random.IntN(len(listed))].Object, nil)
					accepted++
				}
			}
		}
	}
}

// What nobody could look at again takes its places among the same number of
// findings. A host that has other names at every check, and says each time that
// there are more, does not fill the database.
func TestAHostWithOtherNamesEveryDay(t *testing.T) {
	r := newRig(t)
	r.world("h")
	r.change("h", func(w *world) {
		w.facts.Failed = append(w.facts.Failed, facts.Gap{Part: facts.PartDocker, Reason: "x", Partly: true})
	})
	for d := range 10 {
		r.days("h", 1, map[int]step{0: is(func(w *world) {
			w.facts.Docker = nil
			for i := range 60 {
				runs(fmt.Sprintf("d%d-%02d", d, i))(w)
			}
		})})
		open, gone := r.number(`SELECT count(*) FROM baseline_findings WHERE gone_at = ''`), r.number(`SELECT count(*) FROM baseline_findings WHERE gone_at <> ''`)
		if o, first := r.outcome("h", "docker.privileged"), fmt.Sprintf("container:d%d-00", d/7*7); open != 50 || gone > 50 || len(o.Findings) != 50 || o.Findings[0].Object != first {
			t.Errorf("on day %d %d findings are open, %d remembered and %d listed, %s first; want 50, 50 at most and 50, %s first", d, open, gone, len(o.Findings), o.Findings[0].Object, first)
		}
		// Those of the day, and the ones that were listed before, for a week.
		want := 110
		if d%7 == 0 {
			want = 60
		}
		if high := r.report(admin, "h").Counts.High; high != want {
			t.Errorf("on day %d the report counts %d high, want %d", d, high, want)
		}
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
	if want := []string{"0: Security check of web-h: 60 high", "2: New security findings on web-h: 50 critical"}; !slices.Equal(told, want) {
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
	if o := r.outcome("h", "apt.unsigned"); len(o.Findings) != 50 || o.More == nil || *o.More != (report.Severities{High: 9950}) {
		t.Errorf("%d findings are listed, and %+v more", len(o.Findings), o.More)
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

// An acceptance outlives the check that told its end by 90 days, and its
// finding too, unless nobody could look.
func TestHowLongAcceptancesAreKept(t *testing.T) {
	for _, c := range []struct {
		name  string
		steps map[int]step // from the day after they were accepted
		gone  map[string]int
	}{
		// toor is seen for the last time on day 0 and late on day 20. The one of b
		// ends at midnight after day 2, which day 3 tells.
		{"every check is made", map[int]step{1: is(noToor), 21: is(func(w *world) { w.without("late") })}, map[string]int{"toor": 91, "late": 111, "b": 94}},
		{"nobody can look for some days", map[int]step{1: is(noToor), 21: is(func(w *world) { w.without("late") }), 85: is(loses(facts.PartAccounts)), 115: is(finds(facts.PartAccounts))},
			map[string]int{"toor": 115, "late": 115, "b": 94}},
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

// An end that is told late can be read in the report for as long as any other.
func TestAnEndThatIsToldLate(t *testing.T) {
	r := newRig(t)
	r.world("h")
	r.days("h", 1, map[int]step{0: is(toor)})
	r.accept("h", "accounts.uid0", "account:toor", func(in *controller.AcceptInput) { in.Until = "2026-12-28" })
	r.fake.Advance(100 * day) // the host is offline
	if told, want := r.days("h", 1, nil), []string{"0: Accepted findings on web-h are open again: 1 critical"}; !slices.Equal(told, want) {
		t.Errorf("told %q, want %q", told, want)
	}
	for d := 1; d <= 91; d++ {
		if a := r.accepted("h", "accounts.uid0"); a == nil || a.Ended != report.EndedExpired || a.EndedAt != "2026-12-29T00:00:00Z" {
			t.Fatalf("%d days after its end was told the acceptance is %+v", d-1, a)
		}
		r.days("h", 1, nil)
	}
	if a := r.accepted("h", "accounts.uid0"); a != nil {
		t.Errorf("91 days after its end was told the acceptance is %+v", a)
	}
}
