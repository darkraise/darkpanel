package audit

import (
	"time"

	"github.com/darkraise/darkpanel/internal/core"
)

// What the journal of one host may add to the log, which nothing deletes: so
// much at once, and so much an hour from then on. The host keeps the rest until
// its turn comes. A host in use comes near neither; one that was broken into can
// write entries without end.
const (
	roomFull   = 64 << 20
	roomHourly = 4 << 20
	// entryRoom is about what an entry takes in the database beside its texts.
	entryRoom = 512
)

type roomLimit struct{ full, hourly int64 }

// hostRoom is the room that a host's journal has left, as of at: less than none
// after a page that was larger. The zero value has all of it.
type hostRoom struct {
	left int64
	at   time.Time
}

func (r hostRoom) now(l roomLimit, now time.Time) hostRoom {
	if r.at.IsZero() {
		return hostRoom{left: l.full, at: now}
	}
	more := max(0, now.Sub(r.at)).Hours() * float64(l.hourly)
	return hostRoom{left: min(l.full, r.left+int64(min(more, float64(l.full-r.left)))), at: now}
}

func sizeOf(entries []core.JournalEntry) (n int64) {
	for _, e := range entries {
		n += int64(entryRoom + len(e.Actor) + len(e.Action) + len(e.Phase) + len(e.ChangeID) + len(e.Input) + len(e.Result) + len(e.ErrorCode) + len(e.Source) + len(e.Object))
	}
	return n
}
