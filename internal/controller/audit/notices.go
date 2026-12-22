package audit

import (
	"context"
	"database/sql"
	"maps"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
)

const (
	maxNotices   = 200
	noticeWindow = 24 * time.Hour
)

// hostNotices is what is left of the notifications a host's journal may send:
// maxNotices of each kind in a noticeWindow, which begins with the first. The
// host writes that journal, and every notification is stored and reaches
// people. Each kind has its own, so that a host whose automatic updates all
// fail still says that a change was reverted.
type hostNotices struct {
	core.Notifier
	start time.Time
	sent  map[string]int
}

// notices is a copy of what hostID has left, to emit one page of its journal
// with; keep stores it once the page is.
func (in *Ingester) notices(hostID string) *hostNotices {
	now, h := in.cfg.Clock.Now(), in.sent[hostID]
	n := &hostNotices{Notifier: core.NotifierOrNop(in.cfg.Notifier), start: now, sent: map[string]int{}}
	if !h.start.IsZero() && now.Sub(h.start) < noticeWindow {
		n.start, n.sent = h.start, maps.Clone(h.sent)
	}
	return n
}

func (in *Ingester) keep(hostID string, n *hostNotices) {
	for kind, count := range n.sent {
		if count == maxNotices && in.sent[hostID].sent[kind] < count {
			in.cfg.Log.Warn("audit: a host's journal used up its notifications of a kind; the change history has the rest",
				"host", hostID, "kind", kind, "limit", maxNotices, "until", n.start.Add(noticeWindow))
		}
	}
	in.sent[hostID] = *n
}

// Emit sends e, or nothing once its kind is used up, which is no error: the
// journal must still be stored.
func (n *hostNotices) Emit(ctx context.Context, tx *sql.Tx, e core.NotifyEvent) error {
	left := maxNotices - n.sent[e.Kind]
	if left <= 0 {
		return nil
	}
	if left == 1 {
		facts := *e.Facts
		facts.LastUntil = n.start.Add(noticeWindow)
		e.Facts = &facts
	}
	if err := n.Notifier.Emit(ctx, tx, e); err != nil {
		return err
	}
	n.sent[e.Kind]++
	return nil
}
