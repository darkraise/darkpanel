package cloudflare

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// After 1,200 requests in five minutes Cloudflare refuses the user of a token
// everything, the dashboard included. The module's reads leave half of them to
// changes and to that person.
const (
	maxReadRequests = 600
	readWindow      = 5 * time.Minute
)

var errReadsSpent = errcode.New(errcode.CloudRateLimited,
	"Darkpanel has read from Cloudflare 600 times in 5 minutes and leaves the rest of Cloudflare's limit to you; try again in a few minutes")

// readLimit counts the requests of the module's reads.
type readLimit struct {
	mu   sync.Mutex
	sent []time.Time // those of the last readWindow, oldest first
}

// take counts a request at now, or refuses it.
func (l *readLimit) take(now time.Time) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sent = slices.DeleteFunc(l.sent, func(at time.Time) bool { return now.Sub(at) >= readWindow })
	if len(l.sent) >= maxReadRequests {
		return errReadsSpent
	}
	l.sent = append(l.sent, now)
	return nil
}

// within is ctx for at most d on clock.
func within(ctx context.Context, clock core.Clock, d time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(ctx)
	timer := clock.AfterFunc(d, func() { cancel(context.DeadlineExceeded) })
	return ctx, func() {
		timer.Stop()
		cancel(nil)
	}
}

// pause waits d. Its error says that ctx ended first.
func (c cf) pause(ctx context.Context, clock core.Clock, d time.Duration) error {
	if c.d.sleep != nil {
		return c.d.sleep(ctx, d)
	}
	wait, cancel := within(ctx, clock, d)
	defer cancel()
	<-wait.Done()
	return ctx.Err()
}
