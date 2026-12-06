package controller

import (
	"context"

	"github.com/darkraise/darkpanel/internal/core/ext"
)

// NewWatchTick is one tick of a backups.watch service built from deps, as
// a controller start builds it.
func NewWatchTick(deps ext.Deps) func(ctx context.Context) error {
	return newWatcher(deps).tick
}
