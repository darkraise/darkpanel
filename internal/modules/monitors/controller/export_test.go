package controller

import "testing"

// SetRunning says for the rest of the test whether the checks run, as far as the actions and reads can tell.
func SetRunning(t *testing.T, on bool) {
	running.Store(on)
	t.Cleanup(func() { running.Store(false) })
}
