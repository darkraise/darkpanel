package controller

import (
	"context"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/ext"
	"github.com/darkraise/darkpanel/internal/modules/baseline/rules"
)

// Check makes one check of a host as the service does, without its schedule.
func Check(ctx context.Context, deps ext.Deps, host string) (why string, err error) {
	return newService(deps).check(ctx, host)
}

// Told is the message about a judgement of a host whose last report is by the
// rules of ruleSet and had no finding.
func Told(j rules.Judgement, ruleSet int) *core.NotifyFacts {
	now := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	var h history
	for _, o := range j.Outcomes {
		h.outcomes = append(h.outcomes, outcome{Outcome: rules.Outcome{ID: o.ID}, Rules: ruleSet})
	}
	return h.settle(j, stamp(now.Add(-day)), now).facts(false)
}

// Slot is the last moment up to now at which a host was due.
func Slot(host string, now time.Time) time.Time { return slot(host, now) }
