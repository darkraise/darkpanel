// Package rules judges what the security check read of a host. It holds the
// checks with their texts, what makes each fail, and what to do about it. It
// runs on the controller, and its functions are pure: they see the answers,
// what earlier checks of the host left and the time, and neither the host nor
// the database.
package rules

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/modules/baseline/report"
)

// RuleSet is the number of the rules. Whoever changes what a check finds
// raises it, and makes it the Since of that check.
const RuleSet = 1

// Check is one question about a host.
type Check struct {
	ID, Title, Group, Expected, Why string

	Since int // the rule set that last changed what it finds

	judge    func(*host) verdict
	remedies []remedy
}

// groups are the checks in the order the report shows them.
var groups = [...][]Check{sshChecks, accountChecks, updateChecks, portChecks, dockerChecks, fileChecks, kernelChecks}

// Checks lists the checks in the order the report shows them.
func Checks() []Check { return slices.Concat(groups[:]...) }

// find returns the check id, or false when this rule set has none.
func find(id string) (Check, bool) {
	for _, group := range groups {
		if i := slices.IndexFunc(group, func(c Check) bool { return c.ID == id }); i >= 0 {
			return group[i], true
		}
	}
	return Check{}, false
}

// verdict is what a rule makes of a host. A check without a finding does not
// apply when skip says why, is unknown when something is missing or nothing
// was read, and has passed otherwise.
type verdict struct {
	skip    string
	missing missing // beside findings, where there may be more
	private string  // for admins, in place of missing.why
	read    string  // what was looked at when it passed
	found   []Finding
}

func skipped(why string) verdict { return verdict{skip: why} }

func unknown(why string) verdict {
	var v verdict
	v.missing.add(why, "")
	return v
}

func passed(values ...string) verdict { return verdict{read: read(values...)} }

func found(f Finding) verdict { return verdict{found: []Finding{f}} }

// missing is what a rule could not look at.
type missing struct {
	why     string          // of the first thing
	objects map[string]bool // see add
	looked  map[string]bool // what was looked at, although others of its kind were not
}

// add notes an object that could not be looked at, or not at all of it. One
// that ends in a colon, a slash or a space stands for all that begin so, such
// as "account:", and "" for every one.
func (m *missing) add(why, object string) {
	if m.objects == nil {
		m.objects = map[string]bool{}
	}
	m.why = cmp.Or(m.why, why)
	m.objects[object] = true
}

func (m *missing) look(object string) {
	if m.looked == nil {
		m.looked = map[string]bool{}
	}
	m.looked[object] = true
}

// holds reports whether the finding about an object could be among it.
func (m missing) holds(object string) bool {
	if m.objects[object] || m.looked[object] {
		return m.objects[object]
	}
	for start := range m.objects {
		if strings.HasPrefix(object, start) && (start == "" || strings.ContainsAny(start[len(start)-1:], ":/ ")) {
			return true
		}
	}
	return false
}

// Rows are what earlier checks of a host left.
type Rows struct {
	Findings  []Known // without those that are gone
	Updates   []Update
	UpdatesAt time.Time // when the waiting updates were last read, zero for never
}

// Known is a finding of an earlier check.
type Known struct {
	Check, Object, Severity string

	Value     string // as in its Data
	FirstSeen time.Time
}

// Judgement is what a check of a host comes to.
type Judgement struct {
	Outcomes []Outcome // of every check, in the order of Checks
	// Updates are the updates that wait now, to be kept in place of
	// Rows.Updates. UpdatesRead is false when they could not be read, and
	// what was kept stays then.
	Updates     []Update
	UpdatesRead bool
}

// Outcome is what one check came to.
type Outcome struct {
	ID      string             `json:"id"`
	Since   int                `json:"-"` // as in Check
	Outcome string             `json:"outcome"`
	Reason  string             `json:"reason,omitempty"`
	Private string             `json:"private,omitempty"` // for admins, in place of Reason
	Read    string             `json:"read,omitempty"`
	More    *report.Severities `json:"more,omitempty"` // the findings beyond Findings

	Findings []Finding `json:"-"` // at most report.MaxFindings, the most severe first, each object once
	// Unconfirmed are the objects of the earlier findings that could not be
	// looked at again, or not at all of them. They stand as they were. Any other
	// one that is not in Findings is gone.
	Unconfirmed []string `json:"-"`
}

// Finding is an object that fails a check.
type Finding struct {
	Object, Severity, Fingerprint string

	// Sure is the severity without what is only feared, because the read that
	// would have told failed. It alone is news and ends an acceptance.
	Sure string

	Data Data

	guess bool // its value is a name that could not be looked up
}

// Data is what else belongs to a finding, as it is stored.
type Data struct {
	Title    string       `json:"title"`
	Value    string       `json:"value"`
	Read     string       `json:"read"`
	Private  string       `json:"private,omitempty"`  // for admins, and read before Read
	Expected string       `json:"expected,omitempty"` // where it is not that of the check
	Cause    string       `json:"cause"`              // which remedy it is
	Args     args         `json:"args,omitempty"`     // the names in the remedy
	Rises    *report.Rise `json:"rises,omitempty"`
}

// Judge makes of a's answers what each check comes to. rows are what earlier
// checks of the host left, joined is when it was enrolled.
func Judge(a Answers, rows Rows, joined, now time.Time) Judgement {
	h := newHost(a, rows, joined, now)
	var out Judgement
	for _, c := range Checks() {
		out.Outcomes = append(out.Outcomes, c.outcome(c.judge(h), rows.Findings))
	}
	out.Updates, out.UpdatesRead = h.kept()
	return out
}

// outcome is v as the outcome of c.
func (c Check) outcome(v verdict, earlier []Known) Outcome {
	if v.found == nil && v.missing.objects == nil && v.skip == "" && v.read == "" {
		v.missing.add(unread(""), "")
	}
	known := map[string]Known{}
	for _, k := range earlier {
		if k.Check == c.ID {
			known[k.Object] = k
		}
	}
	out := Outcome{ID: c.ID, Since: c.Since, Outcome: report.OutcomePassed, Reason: v.missing.why, Private: v.private, Read: v.read}
	slices.SortStableFunc(v.found, func(a, b Finding) int {
		return cmp.Or(report.Rank(b.Severity)-report.Rank(a.Severity), strings.Compare(a.Object, b.Object))
	})
	seen := map[string]bool{}
	for _, f := range v.found {
		if seen[f.Object] {
			continue
		}
		f.Sure = cmp.Or(f.Sure, f.Severity)
		f.Fingerprint = fingerprint(c.ID, f.Data.Value, f.Data.Private)
		f.Data.Value = shorten(f.Data.Value, maxRead)
		if k, ok := known[f.Object]; ok && v.missing.objects[f.Object] && f.Data.Value != k.Value && !f.worse(k) {
			continue // what is missing can be all the difference
		}
		seen[f.Object] = true
		if len(out.Findings) == report.MaxFindings {
			out.more(f.Severity)
			continue
		}
		out.Findings = append(out.Findings, f)
	}
	switch {
	case out.Findings != nil:
		out.Outcome, out.Read = report.OutcomeFinding, ""
	case v.skip != "":
		out.Outcome, out.Reason, out.Read = report.OutcomeNotApplicable, v.skip, ""
	case v.missing.objects != nil:
		out.Outcome, out.Read = report.OutcomeUnknown, ""
	}
	for _, k := range earlier {
		if k.Check == c.ID && !seen[k.Object] && v.missing.holds(k.Object) {
			out.Unconfirmed = append(out.Unconfirmed, k.Object)
		}
	}
	return out
}

// worse reports whether f, of which some could not be read, is more than the
// earlier finding k all the same: more severe, or with something in its value
// that was not there.
func (f Finding) worse(k Known) bool {
	before := strings.Split(k.Value, ", ")
	return report.Rank(f.Severity) > report.Rank(k.Severity) ||
		!f.guess && slices.ContainsFunc(strings.Split(f.Data.Value, ", "), func(one string) bool { return !slices.Contains(before, one) })
}

// more counts a finding that is not listed.
func (o *Outcome) more(severity string) {
	if o.More == nil {
		o.More = &report.Severities{}
	}
	switch severity {
	case report.SeverityCritical:
		o.More.Critical++
	case report.SeverityHigh:
		o.More.High++
	case report.SeverityMedium:
		o.More.Medium++
	default:
		o.More.Low++
	}
}

// Host is what the texts of a report depend on besides its findings: the
// host, and who reads them.
type Host struct {
	ID    string
	Off   []string // the modules that are turned off there
	Admin bool     // the reader is an admin there
}

// Show is o as the report shows it, without findings, or false for a check
// that this rule set does not have.
func (o Outcome) Show(on Host) (report.Check, bool) {
	reason := o.Reason
	if on.Admin {
		reason = cmp.Or(o.Private, reason)
	}
	c, ok := find(o.ID)
	return report.Check{ID: o.ID, Title: c.Title, Group: c.Group, Outcome: o.Outcome, Reason: reason, Read: o.Read,
		Expected: c.Expected, Why: c.Why, Findings: []report.Finding{}, More: o.More}, ok
}

// Show is a finding of the check id as the report shows it. When it was seen,
// whether it is confirmed and its acceptance are not the rules' to say.
func (f Finding) Show(id string, on Host) report.Finding {
	d := f.Data
	out := report.Finding{Object: f.Object, Title: d.Title, Severity: f.Severity, Value: d.Value, Read: d.Read, Fingerprint: f.Fingerprint,
		Expected: d.Expected, Rises: d.Rises, Remedy: report.Remedy{Cause: d.Cause, Scope: admin, Commands: []report.Command{}}}
	if on.Admin && d.Private != "" {
		out.Read = shorten(d.Private+"; "+d.Read, maxRead)
	}
	c, _ := find(id)
	if i := slices.IndexFunc(c.remedies, func(r remedy) bool { return r.cause == d.Cause }); i >= 0 {
		out.Remedy = c.remedies[i].show(d.Args, on)
	}
	return out
}
