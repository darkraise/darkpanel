package controller

import (
	"fmt"

	"github.com/darkraise/darkpanel/internal/modules/monitors/check"
)

// The kinds of an alert. The first two are about a monitor, the others about a host that checks.
const (
	alertDown        = "down"
	alertCertificate = "certificate"
	alertCutOff      = "cut_off"
	alertNoResult    = "no_result"
)

// The states of an alert.
const (
	alertFiring   = "firing"
	alertResolved = "resolved"
)

// title is the heading of an alert of kind about name, a monitor or a host that checks, which is "" for the monitors
// that none checks. level is the alert's, and left are the seconds until the monitor's certificate ends.
func title(kind, level, name string, firing bool, left int64) string {
	switch {
	case kind == alertDown && firing && level == check.BadCertificate:
		return name + " has no valid certificate"
	case kind == alertDown && firing:
		return name + " is down"
	case kind == alertDown:
		return name + " is up again"
	case kind == alertCertificate && !firing:
		return "The certificate of " + name + " was renewed"
	case kind == alertCertificate && (level == levelEnded || left <= 0):
		return "The certificate of " + name + " has ended"
	case kind == alertCertificate && left < day:
		return fmt.Sprintf("The certificate of %s ends in %s", name, count(int((left+hour-1)/hour), "hour"))
	case kind == alertCertificate:
		return fmt.Sprintf("The certificate of %s ends in %s", name, count(int(left/day), "day"))
	case kind == alertCutOff && firing:
		return check.Sentence(level, check.Words{Place: name})
	case kind == alertCutOff:
		return name + " reaches its monitors again"
	case name == "" && firing:
		return "Monitors have no host that checks them"
	case name == "":
		return "Every monitor has a host that checks it again"
	case firing:
		return "Monitors checked from " + name + " get no result"
	}
	return "The monitors checked from " + name + " get results again"
}
