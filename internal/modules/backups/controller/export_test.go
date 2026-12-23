package controller

import (
	"context"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/ext"
)

// NewWatchTick is one tick of a backups.watch service built from deps, as
// a controller start builds it.
func NewWatchTick(deps ext.Deps) func(ctx context.Context) error {
	return newWatcher(deps).tick
}

// Secrets opens destination id's sealed secrets, keyed by the Secret
// constants.
func Secrets(ctx context.Context, q querier, sealer core.Sealer, id string) (map[string]string, error) {
	r, err := load(ctx, q, id)
	if err != nil {
		return nil, err
	}
	return open(sealer, r)
}

// SetPushTimeout makes a host's credentials push take at most d until
// restore is called.
func SetPushTimeout(d time.Duration) (restore func()) {
	old := pushTimeout
	pushTimeout = d
	return func() { pushTimeout = old }
}
