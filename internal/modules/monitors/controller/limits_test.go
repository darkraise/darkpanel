package controller

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
)

// TestAdmit shows which messages go out one by one, which as one, and which wait.
func TestAdmit(t *testing.T) {
	var s sent
	number := 0
	// news are messages about n alerts that nobody heard of yet, which began at since.
	news := func(to receivers, n int, since int64) (out []message) {
		for range n {
			number++
			out = append(out, message{alert: &alert{alertKey: alertKey{to.kind, fmt.Sprint(number)}, alertRow: alertRow{since: since}}, to: to})
		}
		return out
	}
	step := func(at float64, want string, due ...message) {
		t.Helper()
		var got []string
		for _, list := range s.admit(due, moment(at)) {
			got = append(got, fmt.Sprintf("%d %s", len(list), list[0].to.kind))
		}
		if strings.Join(got, ", ") != want {
			t.Errorf("after %.0f s %q go out, want %q", at, strings.Join(got, ", "), want)
		}
	}
	singly := func(n int) string { return strings.TrimSuffix(strings.Repeat("1 down, ", n), ", ") }
	to := receivers{"h1", alertDown, "", core.SeverityCritical, true}

	s = sent{}
	step(0, singly(4), news(to, 4, 0)...)
	step(10, singly(6), news(to, 6, 0)...)
	step(20, "1 down", news(to, 1, 0)...) // is one too many, so the next ones wait
	step(30, "", news(to, 3, 0)...)
	step(79, "", news(to, 3, 0)...)
	step(80, singly(10), news(to, 10, 0)...)
	step(81, "2 down", news(to, 2, 0)...)

	// Nobody waits because of messages to others.
	s = sent{}
	step(0, "11 down", news(to, 11, 0)...)
	for i, change := range []func(r *receivers){func(r *receivers) { r.host = "h2" }, func(r *receivers) { r.severity = core.SeverityWarning },
		func(r *receivers) { r.firing = false }, func(r *receivers) { r.place = "h2" }} {
		other := to
		change(&other)
		step(float64(i+1), "11 down", news(other, 11, 0)...)
	}

	// One alert has ten messages in an hour, alone or with others.
	s = sent{}
	one := news(to, 1, 0)
	for i := range 9 {
		step(float64(i*120), "1 down", one...)
	}
	step(9*120, "12 down", append(news(to, 11, 0), one...)...)
	step(10*120, "", one...)
	step(3599, "", one...)
	step(3600, "1 down", one...)
	step(3601, "", one...)

	// A place has sixty, and then one each ten minutes: the most urgent.
	s = sent{}
	for i := range 6 {
		other := to
		other.host = fmt.Sprint(i)
		step(float64(i), singly(10), news(other, 10, 0)...)
	}
	// of are two of which the second is the more recent, the more so the longer the first has waited.
	of := func(kind, severity string, firing bool, host string, since int64) []message {
		to := receivers{"h1", kind, host, severity, firing}
		return append(news(to, 1, since), news(to, 1, 100-since)...)
	}
	waiting := [][]message{of(alertDown, core.SeverityCritical, false, "", 1), of(alertDown, core.SeverityWarning, true, "", 2),
		of(alertCertificate, core.SeverityCritical, true, "", 3), of(alertDown, core.SeverityCritical, true, "a", 5), of(alertDown, core.SeverityCritical, true, "b", 4),
		of(alertNoResult, core.SeverityCritical, true, "", 6), of(alertCutOff, core.SeverityCritical, true, "", 7)}
	for i, n := range []int{6, 5, 4, 3, 2, 1, 0} {
		at := float64(100 + i*600)
		if i > 0 {
			step(at-1, "", slices.Concat(waiting...)...)
		}
		list := waiting[n]
		step(at, "2 "+list[0].to.kind, slices.Concat(waiting...)...)
		if s.within(1, list[0].alertKey, moment(at)) != 1 {
			t.Errorf("after %.0f s others were told than %+v", at, list[0].to)
		}
		waiting = slices.Delete(waiting, n, n+1)
		if i == 0 {
			elsewhere := to
			elsewhere.place = "h2"
			step(at, singly(3), news(elsewhere, 3, 0)...)
		}
		if at+600 >= 3600 { // the first sixty are over an hour old then
			break
		}
	}
}
