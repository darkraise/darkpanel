package backups

import (
	"strings"
	"testing"
)

func TestUnitText(t *testing.T) {
	const bin = "/usr/local/bin/darkpanel"
	u := renderUnits(bin, planRecord{Slug: "nightly", Repo: "D1", Schedule: "daily", RandomDelaySeconds: 3600, TimeoutSeconds: 6 * 3600,
		Sources: Sources{Paths: []string{"/srv"}}, Retention: defaultRetention()})
	for _, line := range []string{
		"Type=oneshot",
		"ExecStart=" + bin + " agent backup run nightly",
		"ExecStopPost=" + bin + " agent backup finish nightly",
		"RuntimeDirectory=darkpanel-backup-nightly",
		"RuntimeDirectoryMode=0700",
		"Nice=10",
		"IOSchedulingClass=idle",
		"OOMPolicy=continue",
		"TimeoutStartSec=25200",
		"After=network-online.target docker.service",
		"Wants=network-online.target",
	} {
		if !hasLine(u.Service, line) {
			t.Errorf("the service lacks %q:\n%s", line, u.Service)
		}
	}
	for _, line := range []string{"OnCalendar=daily", "Persistent=true", "RandomizedDelaySec=3600", "WantedBy=timers.target"} {
		if !hasLine(u.Timer, line) {
			t.Errorf("the timer lacks %q:\n%s", line, u.Timer)
		}
	}
	if strings.Contains(u.Service+u.Timer, "/srv") || strings.Contains(u.Service+u.Timer, "D1") {
		t.Errorf("the units name the plan's sources or repository:\n%s\n%s", u.Service, u.Timer)
	}
	// A tie to the agent's unit would end a run when the agent restarts, or
	// keep the timer from starting one while it is stopped.
	if strings.Contains(u.Service+u.Timer, "darkpanel-agent") {
		t.Errorf("the units depend on the agent's:\n%s\n%s", u.Service, u.Timer)
	}

	u = renderUnits(bin, planRecord{Slug: "a", Schedule: "*-*-* 03:00:00", TimeoutSeconds: 600})
	if !hasLine(u.Timer, "OnCalendar=*-*-* 03:00:00") || !hasLine(u.Timer, "RandomizedDelaySec=0") || !hasLine(u.Service, "TimeoutStartSec=4200") {
		t.Errorf("timer:\n%s\nservice:\n%s", u.Timer, u.Service)
	}
}

func hasLine(text, line string) bool {
	for l := range strings.Lines(text) {
		if strings.TrimSpace(l) == line {
			return true
		}
	}
	return false
}

func TestScheduleText(t *testing.T) {
	for _, c := range []struct {
		expr  string
		delay int
		want  string
	}{
		{"daily", 3600, "Every day at 00:00, up to 1 h later"},
		{"daily", 0, "Every day at 00:00"},
		{"*-*-* 03:30:00", 5400, "Every day at 03:30, up to 1 h 30 min later"},
		{"Sun *-*-* 02:00", 900, "Sundays at 02:00, up to 15 min later"},
		{"*-*-* *:20:00", 0, "Every hour at :20"},
		{"*-*-* *:05", 60, "Every hour at :05, up to 1 min later"},
		{"*-*-* *:00/15", 0, "*-*-* *:00/15"},
		{"Mon..Fri 01:00", 0, "Mon..Fri 01:00"},
	} {
		if got := scheduleText(c.expr, c.delay); got != c.want {
			t.Errorf("scheduleText(%q, %d) = %q, want %q", c.expr, c.delay, got, c.want)
		}
	}
}
