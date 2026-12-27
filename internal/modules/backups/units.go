package backups

import (
	"regexp"
	"strconv"
	"strings"
)

const unitPrefix = "darkpanel-backup-"

// UnitPattern names the unit set of every plan's service and timer.
const UnitPattern = `^darkpanel-backup-[a-z0-9][a-z0-9-]{0,39}\.(service|timer)$`

func serviceName(slug string) string { return unitPrefix + slug + ".service" }
func timerName(slug string) string   { return unitPrefix + slug + ".timer" }

// planUnits are the texts of a plan's service and timer.
type planUnits struct {
	Service, Timer string
}

// lockWaitSeconds is how long a run may wait for the host's backup lock,
// on top of the plan's timeout.
const lockWaitSeconds = 3600

// escapeUnit keeps a value literal in a unit file: % starts a specifier.
func escapeUnit(s string) string { return strings.ReplaceAll(s, "%", "%%") }

// renderUnits writes plan p's units, which run binary. They name the plan's
// slug and schedule only: the run reads the rest from the agent database.
func renderUnits(binary string, p planRecord) planUnits {
	var svc strings.Builder
	svc.WriteString("# Written by Darkpanel; change the plan in Darkpanel.\n[Unit]\n")
	svc.WriteString("Description=Darkpanel backup plan " + p.Slug + "\n")
	// A Persistent=true catch-up at boot waits for the network and Docker.
	svc.WriteString("After=network-online.target docker.service\nWants=network-online.target\n\n[Service]\nType=oneshot\n")
	svc.WriteString("ExecStart=" + binary + " agent backup run " + p.Slug + "\n")
	svc.WriteString("ExecStopPost=" + binary + " agent backup finish " + p.Slug + "\n")
	svc.WriteString("RuntimeDirectory=" + unitPrefix + p.Slug + "\nRuntimeDirectoryMode=0700\n")
	svc.WriteString("Nice=10\nIOSchedulingClass=idle\n")
	// A restic killed for memory fails its source; by default it ends the run.
	svc.WriteString("OOMPolicy=continue\n")
	svc.WriteString("TimeoutStartSec=" + strconv.Itoa(p.TimeoutSeconds+lockWaitSeconds) + "\n")
	var tmr strings.Builder
	tmr.WriteString("# Written by Darkpanel; change the plan in Darkpanel.\n[Unit]\n")
	tmr.WriteString("Description=Schedule of Darkpanel backup plan " + p.Slug + "\n\n[Timer]\n")
	tmr.WriteString("OnCalendar=" + escapeUnit(p.Schedule) + "\nPersistent=true\n")
	tmr.WriteString("RandomizedDelaySec=" + strconv.Itoa(p.RandomDelaySeconds) + "\n\n[Install]\nWantedBy=timers.target\n")
	return planUnits{Service: svc.String(), Timer: tmr.String()}
}

var (
	namedSchedules = map[string]string{"minutely": "Every minute", "hourly": "Every hour", "daily": "Every day at 00:00",
		"weekly": "Mondays at 00:00", "monthly": "On the 1st at 00:00"}
	dailySchedule  = regexp.MustCompile(`^(?:(Mon|Tue|Wed|Thu|Fri|Sat|Sun) )?\*-\*-\* (\d{2}):(\d{2})(?::00)?$`)
	hourlySchedule = regexp.MustCompile(`^\*-\*-\* \*:(\d{2})(?::00)?$`)
	weekdayNames   = map[string]string{"Mon": "Mondays", "Tue": "Tuesdays", "Wed": "Wednesdays", "Thu": "Thursdays",
		"Fri": "Fridays", "Sat": "Saturdays", "Sun": "Sundays"}
)

// scheduleText says a schedule in words for the shapes most plans use, as
// the jobs page does, and the expression itself for any other, followed by
// the random delay.
func scheduleText(expr string, delaySeconds int) string {
	e := strings.TrimSpace(expr)
	text, ok := namedSchedules[e]
	if !ok {
		text = e
		if m := dailySchedule.FindStringSubmatch(e); m != nil {
			at := m[2] + ":" + m[3]
			text = "Every day at " + at
			if m[1] != "" {
				text = weekdayNames[m[1]] + " at " + at
			}
		} else if m := hourlySchedule.FindStringSubmatch(e); m != nil {
			text = "Every hour at :" + m[1]
		}
	}
	if delaySeconds > 0 {
		text += ", up to " + spanText(delaySeconds) + " later"
	}
	return text
}

// spanText says a number of seconds in hours, minutes and seconds.
func spanText(s int) string {
	var parts []string
	for _, u := range []struct {
		n    int
		name string
	}{{3600, "h"}, {60, "min"}, {1, "s"}} {
		if s >= u.n {
			parts = append(parts, strconv.Itoa(s/u.n)+" "+u.name)
			s %= u.n
		}
	}
	return strings.Join(parts, " ")
}
