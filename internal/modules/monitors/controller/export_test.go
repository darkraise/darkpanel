package controller

import (
	"context"
	"testing"

	"github.com/darkraise/darkpanel/internal/core/ext"
	"github.com/darkraise/darkpanel/internal/modules/monitors/check"
)

// SetRunning says for the rest of the test whether the checks run, as far as the actions and reads can tell.
func SetRunning(t *testing.T, on bool) {
	running.Store(on)
	t.Cleanup(func() { running.Store(false) })
}

// RunService runs the service until ctx ends, with a kernel that says what synced does about the clock.
func RunService(ctx context.Context, deps ext.Deps, synced func() bool) error {
	Services(deps)
	return newService(deps, synced).run(ctx)
}

// Accepted is accepted.
func Accepted(raw []byte, kinds map[string]string) (map[string]check.Result, error) {
	return accepted(raw, kinds)
}
