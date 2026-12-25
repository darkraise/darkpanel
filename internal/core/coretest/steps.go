package coretest

import (
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
)

// StepsSay fails the test for a step of a composite that its plan cannot
// dry-run and that does not say in words what it does: the plan would show the
// template of its input. It fails too for a check that says nothing, since the
// summary of its action is not written for those who approve a plan. reads are
// the ids of the read steps whose summary is.
func StepsSay(t *testing.T, steps []core.Step, reads ...string) {
	t.Helper()
	for _, s := range steps {
		silent := s.DeferPlan || strings.HasSuffix(s.Action.Name, ".check") || strings.Contains(strings.ReplaceAll(string(s.Input), "$$", ""), "${steps.")
		for _, id := range reads {
			silent = silent && s.ID != id
		}
		if silent && s.Says == "" {
			t.Errorf("step %s has no dry run and says nothing: %s", s.ID, s.Input)
		}
		if strings.ContainsAny(s.Says, "${}") {
			t.Errorf("step %s says %q, which holds the syntax of a template", s.ID, s.Says)
		}
	}
}
