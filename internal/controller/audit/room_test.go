package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

// fill gives m count entries more, each with an input of size bytes.
func (m *memJournal) fill(count, size int) {
	first := len(m.entries)
	m.add(count)
	for i := range m.entries[first:] {
		m.entries[first+i].Input = json.RawMessage(`"` + strings.Repeat("x", size-2) + `"`)
	}
}

func TestAHostCannotFillTheLog(t *testing.T) {
	ctx := context.Background()
	e := newIngestEnv(t)
	const size = 1024
	loud, quiet := e.host(t, "h1"), e.host(t, "h2")
	loud.fill(3*journalPage, size)
	row := sizeOf(loud.entries[:1])
	e.ingester.room = roomLimit{full: 700 * row, hourly: 200 * row}
	quiet.fill(10, size)
	rows := func(host string) int {
		return count(t, e.db, fmt.Sprintf("SELECT count(*) FROM core_audit WHERE host_id = '%s'", host))
	}
	pass := func() {
		t.Helper()
		if err := e.ingester.IngestAll(ctx); err != nil {
			t.Fatal(err)
		}
	}

	pass()
	if got := rows("h1"); got != 2*journalPage {
		t.Errorf("%d entries of h1 at once, want the two pages that begin while there is room", got)
	}
	if got := rows("h2"); got != 10 {
		t.Errorf("%d entries of h2, want all 10", got)
	}
	if acks, _ := loud.state(); !reflect.DeepEqual(acks, []int64{2 * journalPage}) {
		t.Errorf("acks of h1 %v, want what the log has, so that the host keeps the rest", acks)
	}
	if got := ingestionOf(t, e, "h1"); !strings.Contains(got, "more than the audit log takes from one host at once") {
		t.Errorf("the state of h1 is %q, want why its log lags behind", got)
	}
	if got := ingestionOf(t, e, "h2"); got != "" {
		t.Errorf("the state of h2 is %q, want none", got)
	}

	// 300 rows more than the room were taken, which is an hour and a half.
	_, before := loud.state()
	e.clock.Advance(89 * time.Minute)
	pass()
	if _, reads := loud.state(); len(reads) != len(before) {
		t.Errorf("h1 was asked again before there was room: %v", reads)
	}
	quiet.fill(1, size)
	e.clock.Advance(2 * time.Minute)
	pass()
	if got := rows("h1"); got != 3*journalPage {
		t.Errorf("%d entries of h1 once there is room, want every one", got)
	}
	if got := rows("h2"); got != 11 {
		t.Errorf("%d entries of h2, want 11", got)
	}

	// A long rest gives no more room than there was at first.
	e.clock.Advance(365 * 24 * time.Hour)
	pass()
	if got := ingestionOf(t, e, "h1"); got != "" {
		t.Errorf("the state of h1 is %q after it caught up, want none", got)
	}
	loud.fill(3*journalPage, size)
	pass()
	if got := rows("h1"); got != 5*journalPage {
		t.Errorf("%d entries of h1 after a year, want two pages more", got)
	}
}
