package controller

import (
	"context"
	"time"

	"github.com/darkraise/darkpanel/internal/core/ext"
)

// NewWatchTick is one tick of a backups.watch service built from deps, as
// a controller start builds it.
func NewWatchTick(deps ext.Deps) func(ctx context.Context) error {
	return newWatcher(deps).tick
}

// Epochs is what the host directory needs for a forgotten repository to
// count as one.
type Epochs = epochs

// SetPushTimeout makes a host's credentials push take at most d until
// restore is called.
func SetPushTimeout(d time.Duration) (restore func()) {
	old := pushTimeout
	pushTimeout = d
	return func() { pushTimeout = old }
}
