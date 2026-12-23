package rules

import (
	"slices"
	"testing"
	"time"
)

// word is the severity of a check's first finding, or its outcome without one.
func (f *fixture) word(t *testing.T, id string) string {
	t.Helper()
	o := f.outcome(t, id)
	if o.Outcome == finding {
		return o.Findings[0].Severity
	}
	return o.Outcome
}

// Each number of days counts from the minute it is reached, or passed where
// something may be that old.
func TestThresholds(t *testing.T) {
	since := func(change func(f *fixture, days float64)) func(float64) func(*fixture) {
		return func(days float64) func(*fixture) { return func(f *fixture) { change(f, days) } }
	}
	ranDays := func(interval int) func(float64) func(*fixture) {
		return since(func(f *fixture, days float64) {
			f.AutoUpdates.Answer.IntervalDays, f.AutoUpdates.Answer.LastRunAt = interval, f.ago(days)
		})
	}
	for _, c := range []struct {
		name, check   string
		days          float64
		at            func(days float64) func(*fixture)
		before, after string
	}{
		{"a security update is medium", "updates.security", 2, func(d float64) func(*fixture) { return waiting("openssl", d) }, low, medium},
		{"a security update is high", "updates.security", 7, func(d float64) func(*fixture) { return waiting("openssl", d) }, medium, high},
		{"a held one ages as well", "updates.security", 7, func(d float64) func(*fixture) { return keptBack("openssl", "held", d) }, medium, high},
		{"the package lists", "apt.stale", 3, since(func(f *fixture, d float64) { f.Updates.Answer.RefreshedAt = f.ago(d) }), pass, medium},
		{"the security archive", "apt.stale", 7, since(func(f *fixture, d float64) { f.Updates.Answer.SecurityArchiveAt = f.ago(d) }), pass, high},
		{"what an old archive proves", "updates.security", 7, since(func(f *fixture, d float64) { f.Updates.Answer.SecurityArchiveAt = f.ago(d) }), pass, unsure},
		{"daily automatic updates", "updates.automatic", 3, ranDays(1), pass, medium},
		{"weekly automatic updates", "updates.automatic", 9, ranDays(7), pass, medium},
		{"a restart is high", "updates.reboot", 14, func(d float64) func(*fixture) { return restartDue(d, 100) }, medium, high},
		{"updates of another vendor", "packages.vendor-behind", 30, func(d float64) func(*fixture) { return vendor("docker-ce", "Docker CE:trixie", d) }, pass, medium},
		{"the end of a release is near", "os.ended", -180, since(func(f *fixture, d float64) {
			f.now = time.Date(2030, 6, 30, 0, 0, 0, 0, time.UTC).Add(time.Duration(d * float64(day)))
		}), pass, low},
		{"a release has ended", "os.ended", 1, since(func(f *fixture, d float64) {
			f.now = time.Date(2030, 6, 30, 0, 0, 0, 0, time.UTC).Add(time.Duration(d * float64(day)))
		}), low, critical},
	} {
		const minute = 1.0 / (24 * 60)
		for days, want := range map[float64]string{c.days - minute: c.before, c.days + minute: c.after} {
			f := healthy(t)
			c.at(days)(f)
			if got := f.word(t, c.check); got != want {
				t.Errorf("%s: %s after %.4f days, want %s", c.name, got, days, want)
			}
		}
	}

	// Automatic updates get as long after they were turned on, and after the
	// host joined, as after a good run.
	for _, c := range []struct {
		ran, set *float64
		joined   float64
		want     string
	}{
		{nil, ptr(0.0), 30, pass}, {ptr(60.0), ptr(0.1), 30, pass}, {nil, ptr(2.9), 30, pass}, {nil, ptr(3.1), 30, medium},
		{nil, ptr(300.0), 2.9, pass}, {ptr(20.0), ptr(300.0), 3.1, medium}, {nil, nil, 1, pass}, {nil, nil, 4, medium},
	} {
		f := healthy(t)
		f.joined = f.now.Add(-time.Duration(c.joined * float64(day)))
		f.AutoUpdates.Answer.LastRunAt, f.AutoUpdates.Answer.SetAt = nil, nil
		if c.ran != nil {
			f.AutoUpdates.Answer.LastRunAt = f.ago(*c.ran)
		}
		if c.set != nil {
			f.AutoUpdates.Answer.SetAt = f.ago(*c.set)
		}
		if got := f.word(t, "updates.automatic"); got != c.want {
			t.Errorf("last run %v, set %v, joined %v days ago: %s, want %s", c.ran, c.set, c.joined, got, c.want)
		}
	}
}

// A finding that time alone makes more severe says when, and it is as severe
// from that moment on.
func TestRises(t *testing.T) {
	seen := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	fix := func(at time.Time) func(*fixture) {
		return func(f *fixture) {
			f.now = at
			waiting("openssl", at.Sub(seen).Hours()/24)(f)
			f.rows.Updates[0].FirstSeen = seen
		}
	}
	ends := func(at time.Time) func(*fixture) { return func(f *fixture) { f.now = at } } // Debian 13
	for _, c := range []struct {
		check string
		on    func(time.Time) func(*fixture)
		at    string
		want  []string // the severity, and when it becomes which
	}{
		{"updates.security", fix, "2026-12-20T10:00:00Z", []string{low, medium, "2026-12-22T09:00:00Z"}},
		{"updates.security", fix, "2026-12-22T09:00:00Z", []string{medium, high, "2026-12-27T09:00:00Z"}},
		{"updates.security", fix, "2026-12-27T09:00:00Z", []string{high}},
		{"os.ended", ends, "2030-06-30T23:59:59Z", []string{low, critical, "2030-07-01T00:00:00Z"}},
		{"os.ended", ends, "2030-07-01T00:00:00Z", []string{critical}},
	} {
		at, err := time.Parse(time.RFC3339, c.at)
		if err != nil {
			t.Fatal(err)
		}
		f := healthy(t)
		c.on(at)(f)
		g := f.outcome(t, c.check).Findings[0]
		got := []string{g.Severity}
		if r := g.Data.Rises; r != nil {
			got = append(got, r.Severity, r.At)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s at %s: %q, want %q", c.check, c.at, got, c.want)
		}
	}
}
