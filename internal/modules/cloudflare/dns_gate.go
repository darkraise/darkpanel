package cloudflare

import (
	"context"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// gateWait is how long a change of a record waits for the one before it.
const gateWait = 10 * time.Second

// gate lets one change of a DNS record at a time check and write, whatever its
// domain is. Two changes that are harmless alone can together take a name in
// use its address, and their locks are on different names.
type gate chan struct{}

// enter waits for the gate and gives what leaves it. Its error is definite:
// whoever does not get in has written nothing.
func (g gate) enter(ctx context.Context, clock core.Clock) (leave func(), err error) {
	ctx, cancel := within(ctx, clock, gateWait)
	defer cancel()
	select {
	case g <- struct{}{}:
		return func() { <-g }, nil
	case <-ctx.Done():
		return nil, core.Definite(errcode.New(errcode.LockHeld, "another record change is still being written at Cloudflare"))
	}
}
