// Package report is what the security check says of a host: the types of its
// reports, which the rules fill and the reads answer.
package report

import "slices"

// The severities of a finding, the most severe first.
const (
	SeverityCritical = "critical"
	SeverityHigh     = "high"
	SeverityMedium   = "medium"
	SeverityLow      = "low"
)

// Rank orders the severities: the more severe, the higher. It is 0 for any
// other word.
func Rank(severity string) int {
	return 1 + slices.Index([]string{SeverityLow, SeverityMedium, SeverityHigh, SeverityCritical}, severity)
}

// The outcomes of a check.
const (
	OutcomePassed        = "passed"
	OutcomeFinding       = "finding"
	OutcomeUnknown       = "unknown"
	OutcomeNotApplicable = "not_applicable"
)

// The states of a host's report.
const (
	StateChecked  = "checked"
	StateNever    = "never"     // not checked yet
	StateFailed   = "failed"    // its first check failed
	StateOff      = "off"       // the module is off there
	StateOldAgent = "old_agent" // its agent reported modules, but not this one
	StatePending  = "pending"   // not enrolled yet
	StateRevoked  = "revoked"
)

// What a host's check does now; "" for a host whose check neither waits nor
// runs.
const (
	CheckingWaiting = "waiting"
	CheckingRunning = "running"
)

// Why an acceptance ended; "" while it holds.
const (
	EndedChanged   = "changed"   // the finding's value changed
	EndedWorse     = "worse"     // the finding became more severe
	EndedExpired   = "expired"   // its last day passed
	EndedWithdrawn = "withdrawn" // somebody took it back
)

// MaxFindings is how many open findings of one check a report lists. Those that
// are accepted stand beside them.
const MaxFindings = 50

// Report is the output of baseline.report.get: the last check of a host.
type Report struct {
	HostID    string   `json:"hostId"`
	State     string   `json:"state" jsonschema:"enum=checked,enum=never,enum=failed,enum=off,enum=old_agent,enum=pending,enum=revoked" jsonschema_description:"never: not checked yet; failed: the first check failed; off: the module is turned off on the host; old_agent: its agent does not know the module; pending: not enrolled yet. A revoked host keeps its last report."`
	Checking  string   `json:"checking" jsonschema:"enum=,enum=waiting,enum=running" jsonschema_description:"waiting: a check was asked for and waits for those of other hosts."`
	CheckedAt string   `json:"checkedAt" jsonschema_description:"When the last check that succeeded was made; empty before the first."`
	NextAt    string   `json:"nextAt" jsonschema_description:"When the next daily check is due; empty when none is."`
	RuleSet   int      `json:"ruleSet" jsonschema_description:"The number of the rules the last check used; 0 before the first."`
	Failed    *Attempt `json:"failed" jsonschema:"nullable" jsonschema_description:"The last check, when it failed as a whole. The report is then that of the check before."`
	Counts    Counts   `json:"counts"`
	Checks    []Check  `json:"checks"`
}

// Attempt is a check that failed as a whole.
type Attempt struct {
	At     string `json:"at"`
	Reason string `json:"reason"`
	NextAt string `json:"nextAt" jsonschema_description:"When it is tried again; empty when that is as soon as the host is connected, and for a host that is not checked any more."`
}

// Counts are how many findings of a host are open, by severity, how many are
// accepted, and how many checks came to the other outcomes.
type Counts struct {
	Critical      int `json:"critical"`
	High          int `json:"high"`
	Medium        int `json:"medium"`
	Low           int `json:"low"`
	Accepted      int `json:"accepted"`
	Unknown       int `json:"unknown" jsonschema_description:"Checks that could not be made, or only in part. They have not passed."`
	Passed        int `json:"passed"`
	NotApplicable int `json:"notApplicable"`
}

// Check is one question and its answer.
type Check struct {
	ID       string      `json:"id" jsonschema_description:"Such as ssh.root-password."`
	Title    string      `json:"title"`
	Group    string      `json:"group" jsonschema_description:"Such as SSH or Accounts."`
	Outcome  string      `json:"outcome" jsonschema:"enum=passed,enum=finding,enum=unknown,enum=not_applicable"`
	Reason   string      `json:"reason" jsonschema_description:"Why it is unknown or does not apply. Beside findings, why there may be more."`
	Read     string      `json:"read" jsonschema_description:"What was read."`
	Expected string      `json:"expected"`
	Why      string      `json:"why" jsonschema_description:"Why it matters."`
	Findings []Finding   `json:"findings" jsonschema_description:"At most 50 that are open, and every one that is accepted, the most severe first."`
	More     *Severities `json:"more" jsonschema:"nullable" jsonschema_description:"How many more are open than those listed; null for none."`
}

// Severities are how many findings there are of each severity.
type Severities struct {
	Critical int `json:"critical"`
	High     int `json:"high"`
	Medium   int `json:"medium"`
	Low      int `json:"low"`
}

// Of is the number for a severity.
func (s *Severities) Of(severity string) *int {
	switch severity {
	case SeverityCritical:
		return &s.Critical
	case SeverityHigh:
		return &s.High
	case SeverityMedium:
		return &s.Medium
	}
	return &s.Low
}

// Finding is one object that fails a check.
type Finding struct {
	Object      string      `json:"object" jsonschema_description:"What it is about, such as port:tcp/6379 or account:deploy; empty for the host as a whole."`
	Title       string      `json:"title"`
	Severity    string      `json:"severity" jsonschema:"enum=critical,enum=high,enum=medium,enum=low"`
	Value       string      `json:"value" jsonschema_description:"What was found. An acceptance ends when it changes."`
	Read        string      `json:"read" jsonschema_description:"What was read."`
	FirstSeen   string      `json:"firstSeen"`
	SeenAt      string      `json:"seenAt" jsonschema_description:"When a check last saw it."`
	Fingerprint string      `json:"fingerprint" jsonschema_description:"Stands for the value; baseline.finding.accept takes it."`
	Expected    string      `json:"expected,omitempty" jsonschema_description:"Given where it is not what the check expects."`
	Unconfirmed bool        `json:"unconfirmed" jsonschema_description:"The last check could not look again."`
	Remedy      Remedy      `json:"remedy"`
	Rises       *Rise       `json:"rises" jsonschema:"nullable" jsonschema_description:"When it becomes more severe by time alone; null when it does not."`
	Acceptance  *Acceptance `json:"acceptance" jsonschema:"nullable" jsonschema_description:"The last acceptance, also when it ended; null when it was never accepted."`
}

// Remedy says what to do about a finding.
type Remedy struct {
	Cause    string    `json:"cause" jsonschema_description:"Which of the check's remedies it is."`
	Text     string    `json:"text"`
	Page     string    `json:"page" jsonschema_description:"The page that carries it out, below the host's address; empty for none."`
	Scope    string    `json:"scope" jsonschema:"enum=operate,enum=admin" jsonschema_description:"The scope on the host that it needs."`
	Commands []Command `json:"commands" jsonschema_description:"For a root shell on the host. Empty for callers below admin."`
}

// Command is one command line of a remedy.
type Command struct {
	Label string `json:"label" jsonschema_description:"What it does."`
	Text  string `json:"text"`
}

// Rise is the day a finding becomes more severe by time alone.
type Rise struct {
	Severity string `json:"severity" jsonschema:"enum=critical,enum=high,enum=medium,enum=low"`
	At       string `json:"at"`
}

// Acceptance is an admin's decision to live with a finding.
type Acceptance struct {
	Reason  string `json:"reason"`
	Value   string `json:"value" jsonschema_description:"The finding's value when it was accepted."`
	Until   string `json:"until" jsonschema_description:"Its last day in UTC, such as 2027-01-31; empty for no end."`
	By      string `json:"by" jsonschema_description:"Who accepted the finding."`
	At      string `json:"at"`
	Ended   string `json:"ended" jsonschema:"enum=,enum=changed,enum=worse,enum=expired,enum=withdrawn" jsonschema_description:"Why it ended: the value changed, the finding became more severe, its last day passed or somebody withdrew it. Empty while it holds."`
	EndedAt string `json:"endedAt"`
}

// List is the output of baseline.report.list.
type List struct {
	Hosts []Row `json:"hosts" jsonschema_description:"Every host the caller may read, by name."`
}

// Row is one host's report in short.
type Row struct {
	HostID     string   `json:"hostId"`
	HostName   string   `json:"hostName"`
	State      string   `json:"state" jsonschema:"enum=checked,enum=never,enum=failed,enum=off,enum=old_agent,enum=pending,enum=revoked" jsonschema_description:"As in baseline.report.get."`
	Checking   string   `json:"checking" jsonschema:"enum=,enum=waiting,enum=running"`
	CheckedAt  string   `json:"checkedAt"`
	LastSeenAt string   `json:"lastSeenAt" jsonschema_description:"When the host was last seen; empty when it never was."`
	Failed     *Attempt `json:"failed" jsonschema:"nullable"`
	Counts     Counts   `json:"counts" jsonschema_description:"Of the last report of a host in the state checked; zero in any other."`
	Worst      *Worst   `json:"worst" jsonschema:"nullable" jsonschema_description:"The most severe open finding; null when none is open."`
}

// Worst is the most severe open finding of a host.
type Worst struct {
	Title       string `json:"title"`
	Severity    string `json:"severity" jsonschema:"enum=critical,enum=high,enum=medium,enum=low"`
	Unconfirmed bool   `json:"unconfirmed"`
}
