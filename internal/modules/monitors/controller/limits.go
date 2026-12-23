package controller

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
)

// A server with a hundred sites that dies, or monitors that flap, would fill the channels with messages. Services such as
// ntfy.sh take a few hundred a day, and what is refused then can be the one that matters. So many changes at once are
// told in one message, and an alert and a host have only so many in an hour.
const (
	maxSingly  = 10               // messages in a minute to the same receivers, each about one alert
	maxOfAlert = 10               // messages in an hour
	maxOfPlace = 60               // likewise, about all monitors that a host checks and about itself
	overTime   = 10 * time.Minute // from one message to the next of a host that has more to tell than that
)

// receivers are who gets the messages about one kind of change: routing looks at the host, at the severity and at
// whether something begins or ends.
type receivers struct {
	place, kind, host, severity string
	firing                      bool
}

// What messages count for, beside the alert, the receivers and the place that they are about.
type (
	joined receivers // that got one message about all that was due
	over   string    // a place with more to tell than maxOfPlace
)

// sent are the times of the messages of the last hour, by what they count for.
type sent map[any][]time.Time

// within counts the messages of the time d before at that count for what.
func (s sent) within(d time.Duration, what any, at time.Time) (n int) {
	s[what] = slices.DeleteFunc(s[what], func(t time.Time) bool { return at.Sub(t) >= time.Hour })
	for _, t := range s[what] {
		if at.Sub(t) < d {
			n++
		}
	}
	return n
}

func (s sent) note(at time.Time, whats ...any) {
	for _, what := range whats {
		s[what] = append(s[what], at)
	}
}

// admit answers the messages that go out now; those in one slice go as one. The others wait, and what they are about is
// told as it stands when their turn comes.
func (s sent) admit(due []message, at time.Time) (out [][]message) {
	groups := map[receivers][]message{}
	for _, m := range due {
		if s.within(time.Hour, m.alertKey, at) < maxOfAlert {
			groups[m.to] = append(groups[m.to], m)
		}
	}
	for _, to := range slices.SortedFunc(maps.Keys(groups), func(a, b receivers) int {
		return cmp.Or(slices.Compare(urgency(groups[a]), urgency(groups[b])), strings.Compare(a.place+" "+a.host, b.place+" "+b.host))
	}) {
		list := groups[to]
		if s.within(time.Minute, joined(to), at) > 0 {
			continue
		}
		together, messages := false, len(list)
		if messages+s.within(time.Minute, to, at) > maxSingly {
			together, messages = true, 1
		}
		if s.within(time.Hour, to.place, at)+messages > maxOfPlace {
			if s.within(overTime, over(to.place), at) > 0 {
				continue
			}
			s.note(at, over(to.place))
			together = true
		}
		if together {
			s.note(at, joined(to), to.place)
			out = append(out, list)
		} else {
			for one := range slices.Chunk(list, 1) {
				s.note(at, to, to.place)
				out = append(out, one)
			}
		}
		for _, m := range list {
			s.note(at, m.alertKey)
		}
	}
	return out
}

// urgency orders lists of messages, each to the same receivers, the smallest first: what begins, what is critical, what
// is about a host itself, and what has waited for longest.
func urgency(list []message) []int64 {
	to := list[0].to
	oldest := slices.MinFunc(list, func(a, b message) int { return cmp.Compare(a.since, b.since) })
	return []int64{int64(slices.Index([]bool{true, false}, to.firing)), int64(slices.Index([]string{core.SeverityCritical, core.SeverityWarning}, to.severity)),
		int64(slices.Index([]string{alertCutOff, alertNoResult, alertDown, alertCertificate}, to.kind)), oldest.since}
}
