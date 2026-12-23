package controller

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

const (
	// A check is dated by its start and a change of state by the first check that led to it, so what is stored now can
	// belong to an hour or a day that was booked before. That many finished ones are booked again each time.
	openHours = 3
	openDays  = 2

	monthDays = 30 // of the uptime in a list, today included
	shownDays = 90 // of one monitor, today included
)

// tally is how many seconds a monitor was in each state. While it waits for its first verdict nothing is measured.
type tally struct{ up, down, unmeasured, paused int64 }

func (t *tally) add(o tally) {
	t.up, t.down, t.unmeasured, t.paused = t.up+o.up, t.down+o.down, t.unmeasured+o.unmeasured, t.paused+o.paused
}

// uptime is the percentage of the measured time in which the monitor was up, nil when nothing was measured.
func (t tally) uptime() *float64 { return percent(t.up, t.up+t.down) }

// measured is the percentage of the time that was measured, without the pauses, nil when that leaves none.
func (t tally) measured() *float64 { return percent(t.up+t.down, t.up+t.down+t.unmeasured) }

// percent rounds down, so that 100 means the whole.
func percent(part, whole int64) *float64 {
	if whole == 0 {
		return nil
	}
	p := float64(part*10000/whole) / 100
	return &p
}

func (t tally) over(name string) Uptime {
	return Uptime{Range: name, Percent: t.uptime(), MeasuredPercent: t.measured(), DownSeconds: int(t.down)}
}

// spent is how long a monitor was in each state from from until to. The changes come the oldest first, and before the
// first one there is nothing to count: the monitor did not exist.
func spent(changes []change, from, to int64) (t tally) {
	for i, c := range changes {
		end := to
		if i+1 < len(changes) {
			end = min(to, changes[i+1].at)
		}
		took := max(0, end-max(from, c.at))
		switch c.state {
		case stateUp:
			t.up += took
		case stateDown:
			t.down += took
		case statePaused:
			t.paused += took
		default:
			t.unmeasured += took
		}
	}
	return t
}

func keysOfAll(list []known) string {
	keys := make([]int64, len(list))
	for i, k := range list {
		keys[i] = k.n
	}
	all, _ := json.Marshal(keys) // numbers always marshal
	return string(all)
}

// changesSince reads which states the monitors in list were in from from until now, by the key of the monitor: the
// change that led to the first of them, and all that followed, the oldest first.
func changesSince(ctx context.Context, q querier, list []known, from, now int64) (map[int64][]change, error) {
	rows, err := q.QueryContext(ctx, `SELECT c.monitor, c.at, c.state FROM json_each(?1) k JOIN monitors_changes c ON c.monitor = k.value
		WHERE c.at >= coalesce((SELECT max(at) FROM monitors_changes WHERE monitor = k.value AND at <= ?2), 0) AND c.at <= ?3
		ORDER BY c.monitor, c.at`, keysOfAll(list), from, now)
	if err != nil {
		return nil, fmt.Errorf("monitors: read the changes of state: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[int64][]change{}
	for rows.Next() {
		var n int64
		var c change
		if err := rows.Scan(&n, &c.at, &c.state); err != nil {
			return nil, fmt.Errorf("monitors: read the changes of state: %w", err)
		}
		out[n] = append(out[n], c)
	}
	return out, rows.Err()
}

// unbooked is the first hour, or day, whose figures are not in their table for good: those of the open ones before now
// can change, and those after the newest that is booked are missing, because the service did not run.
func unbooked(ctx context.Context, q querier, unit string, now, open int64) (first int64, err error) {
	err = q.QueryRowContext(ctx, `SELECT min(?1 - ?2, 1 + coalesce(max(last), 0)) FROM (SELECT (SELECT max(`+unit+`) FROM monitors_`+unit+`s
		WHERE monitor = m.n AND `+unit+` < ?1) AS last FROM monitors_monitors m)`, now, open).Scan(&first)
	if err != nil {
		return 0, fmt.Errorf("monitors: read which %ss are booked: %w", unit, err)
	}
	return first, nil
}

// booked adds up the days from first until before last of the monitors in list, by monitor or by day.
func booked(ctx context.Context, q querier, by string, list []known, first, last int64) (map[int64]tally, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+by+`, sum(up_s), sum(down_s), sum(unmeasured_s), sum(paused_s) FROM monitors_days
		WHERE monitor IN (SELECT value FROM json_each(?)) AND day >= ? AND day < ? GROUP BY 1`, keysOfAll(list), first, last)
	if err != nil {
		return nil, fmt.Errorf("monitors: read the days: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[int64]tally{}
	for rows.Next() {
		var key int64
		var t tally
		if err := rows.Scan(&key, &t.up, &t.down, &t.unmeasured, &t.paused); err != nil {
			return nil, fmt.Errorf("monitors: read the days: %w", err)
		}
		out[key] = t
	}
	return out, rows.Err()
}

// book stores what the finished hours and days of the monitors in list, which are all there are, came to: the hours by
// the results and the days by the changes of state.
func book(ctx context.Context, tx *sql.Tx, list []known, now int64) error {
	first, err := unbooked(ctx, tx, "hour", now/hour, openHours)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO monitors_hours (monitor, hour, checks, failed, ms_avg, ms_min, ms_max)
		SELECT monitor, at / 3600, count(*), sum(code <> 0), CAST(round(avg(ms) FILTER (WHERE code = 0)) AS INTEGER),
			min(ms) FILTER (WHERE code = 0), max(ms) FILTER (WHERE code = 0)
		FROM monitors_results WHERE at >= ? AND at < ? AND monitor IN (SELECT n FROM monitors_monitors) GROUP BY 1, 2`,
		first*hour, now/hour*hour); err != nil {
		return fmt.Errorf("monitors: book the hours: %w", err)
	}
	today := now / day
	if first, err = unbooked(ctx, tx, "day", today, openDays); err != nil {
		return err
	}
	first = max(first, today-keepDays/day)
	changes, err := changesSince(ctx, tx, list, first*day, now)
	if err != nil {
		return err
	}
	insert, err := tx.PrepareContext(ctx, `INSERT OR REPLACE INTO monitors_days (monitor, day, up_s, down_s, unmeasured_s, paused_s)
		VALUES (?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("monitors: book the days: %w", err)
	}
	defer func() { _ = insert.Close() }()
	for n, list := range changes {
		for d := first; d < today; d++ {
			t := spent(list, d*day, (d+1)*day)
			if t == (tally{}) { // before its creation
				continue
			}
			if _, err := insert.ExecContext(ctx, n, d, t.up, t.down, t.unmeasured, t.paused); err != nil {
				return fmt.Errorf("monitors: book the days: %w", err)
			}
		}
	}
	return nil
}

// views shows the monitors in list to r, and brings list to the time of r.
func (r reader) views(ctx context.Context, q querier, list []known) ([]Monitor, error) {
	today := r.now / day
	first := today - monthDays + 1
	open, err := unbooked(ctx, q, "day", today, openDays)
	if err != nil {
		return nil, err
	}
	month, err := booked(ctx, q, "monitor", list, first, open)
	if err != nil {
		return nil, err
	}
	changes, err := changesSince(ctx, q, list, open*day, r.now)
	if err != nil {
		return nil, err
	}
	out := make([]Monitor, len(list))
	for i := range list {
		k := &list[i]
		t := month[k.n]
		t.add(spent(append(changes[k.n], r.catchUp(k)...), max(first, open)*day, r.now))
		out[i] = r.view(*k)
		if out[i].Uptime30 = t.uptime(); out[i].Uptime30 != nil {
			out[i].Measured30 = t.measured()
		}
	}
	return out, nil
}

// days is how much of the time k was up, over the last 24 hours and over whole days until now, and how each of its days
// went. k has been brought to the time of r.
func (r reader) days(ctx context.Context, q querier, k known) ([]Uptime, []Day, error) {
	today, list := r.now/day, []known{k}
	first := today - shownDays + 1
	open, err := unbooked(ctx, q, "day", today, openDays)
	if err != nil {
		return nil, nil, err
	}
	past, err := booked(ctx, q, "day", list, first, open)
	if err != nil {
		return nil, nil, err
	}
	changes, err := changesSince(ctx, q, list, open*day, r.now)
	if err != nil {
		return nil, nil, err
	}
	states := append(changes[k.n], k.changes...)
	var week, month, all tally
	var days []Day
	for d := first; d <= today; d++ {
		t := past[d]
		if d >= open {
			t = spent(states, d*day, min((d+1)*day, r.now))
		}
		if all.add(t); d > today-monthDays {
			month.add(t)
		}
		if d > today-7 {
			week.add(t)
		}
		if d >= min(k.createdAt, r.now)/day {
			days = append(days, Day{Day: time.Unix(d*day, 0).UTC().Format(time.DateOnly), Up: int(t.up), Down: int(t.down),
				Unmeasured: int(t.unmeasured), Paused: int(t.paused)})
		}
	}
	return []Uptime{spent(states, r.now-day, r.now).over("24h"), week.over("7d"), month.over("30d"), all.over("90d")}, days, nil
}
