package notify

import (
	"context"
	"database/sql"
	"os"
	"regexp"
	"slices"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
)

// The message of a security check says how many critical and high findings
// it is about and, by its state, what they were before. It names none.
func TestFindingsTemplates(t *testing.T) {
	x := newOutboxEnv(t)
	x.exec(`INSERT INTO core_hosts (id, name, created_at) VALUES ('h1', 'web-1', ?)`, t0.Format(timeFormat))
	emit := func(severity, state, subject string) error {
		ctx := context.Background()
		return x.db.Write(ctx, func(tx *sql.Tx) error {
			return x.n.Emit(ctx, tx, core.NotifyEvent{Kind: core.NotifyBaselineFindings, Severity: severity, HostID: "h1",
				DedupeKey: "baseline:h1:" + state + subject, Facts: &core.NotifyFacts{State: state, Subject: subject}})
		})
	}
	for _, c := range []struct{ state, subject, title, body string }{
		{core.FindingsFirst, "1 critical, 2 high", "Security check of web-1: 1 critical, 2 high",
			"The first security check of web-1 found 1 critical, 2 high. The host's Security tab says what to do."},
		{core.FindingsNew, "1 high", "New security findings on web-1: 1 high",
			"The security check of web-1 found 1 high that was not there, or less severe, before. The host's Security tab says what to do."},
		{core.FindingsNew, "1 critical", "New security findings on web-1: 1 critical",
			"The security check of web-1 found 1 critical that was not there, or less severe, before. The host's Security tab says what to do."},
		{core.FindingsNew, "12 high", "New security findings on web-1: 12 high",
			"The security check of web-1 found 12 high that were not there, or less severe, before. The host's Security tab says what to do."},
		{core.FindingsNew, "1 critical, 1 high", "New security findings on web-1: 1 critical, 1 high",
			"The security check of web-1 found 1 critical, 1 high that were not there, or less severe, before. The host's Security tab says what to do."},
		{core.FindingsReopened, "1 high", "Accepted findings on web-1 are open again: 1 high",
			"The acceptance of 1 high on web-1 ended. The host's Security tab says why."},
		{core.FindingsMixed, "1 critical, 9999 high", "Security findings on web-1: 1 critical, 9999 high",
			"The security check of web-1 found 1 critical, 9999 high that are new or no longer accepted. The host's Security tab says what to do."},
	} {
		if err := emit("", c.state, c.subject); err != nil {
			t.Errorf("%s, %s: %v", c.state, c.subject, err)
			continue
		}
		events := x.events()
		if got := events[len(events)-1]; got.Severity != core.SeverityWarning || got.Title != c.title || got.Body != c.body {
			t.Errorf("%s, %s: %q / %q / %q, want %q / %q / %q", c.state, c.subject, got.Severity, got.Title, got.Body,
				core.SeverityWarning, c.title, c.body)
		}
	}
	if err := emit(core.SeverityCritical, core.FindingsFirst, "2 critical"); err != nil {
		t.Fatal(err)
	}
	stored := x.events()
	if got := stored[len(stored)-1].Severity; got != core.SeverityCritical {
		t.Errorf("severity %q, want the caller's", got)
	}
	for _, c := range []struct{ state, subject string }{
		{core.FindingsNew, ""}, {core.FindingsNew, "0 critical"}, {core.FindingsNew, "1 critical, 0 high"}, {core.FindingsNew, "2 high, 1 critical"},
		{core.FindingsNew, "1 critical,2 high"}, {core.FindingsNew, "10000 high"}, {core.FindingsNew, "1 medium"}, {core.FindingsNew, "1 high\n"},
		{core.FindingsNew, "ssh.password"}, {"", "1 high"}, {"other", "1 high"},
	} {
		if err := emit("", c.state, c.subject); err == nil {
			t.Errorf("state %q with subject %q was not refused", c.state, c.subject)
		}
	}
	if n := x.count("notify_events"); n != len(stored) {
		t.Errorf("the refused events left %d stored, want %d", n, len(stored))
	}
}

// A channel that picks its events can only pick those the form groups, so
// every kind but the test message stands in one of them.
func TestEventGroupsCoverEveryKind(t *testing.T) {
	src, err := os.ReadFile("../../../web/src/lib/notify.ts")
	if err != nil {
		t.Fatal(err)
	}
	groups := regexp.MustCompile(`(?s)EVENT_GROUPS[^=]*= \[\n(.*?)\n\]`).FindSubmatch(src)
	if groups == nil {
		t.Fatal("web/src/lib/notify.ts has no list EVENT_GROUPS")
	}
	var offered []string
	for _, kinds := range regexp.MustCompile(`kinds: \[([^\]]*)\]`).FindAllSubmatch(groups[1], -1) {
		for _, kind := range regexp.MustCompile(`"([^"]*)"`).FindAllSubmatch(kinds[1], -1) {
			offered = append(offered, string(kind[1]))
		}
	}
	want := slices.DeleteFunc(core.NotifyKinds(), func(k string) bool { return k == core.NotifyTest })
	slices.Sort(offered)
	slices.Sort(want)
	if !slices.Equal(offered, want) {
		t.Errorf("the channel form offers the kinds %q, want %q", offered, want)
	}
}
