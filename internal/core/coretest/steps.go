package coretest

import (
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
)

// StepsSay fails the test for a step of a composite that its plan cannot
// dry-run and that does not say in words what it does: the plan would show the
// template of its input. reads are the ids of its read steps, for which the plan
// has the summary of their action.
func StepsSay(t *testing.T, steps []core.Step, reads ...string) {
	t.Helper()
	for _, s := range steps {
		later := s.DeferPlan || strings.Contains(strings.ReplaceAll(string(s.Input), "$$", ""), "${steps.")
		for _, id := range reads {
			later = later && s.ID != id
		}
		if later && s.Says == "" {
			t.Errorf("step %s is planned only later and says nothing: %s", s.ID, s.Input)
		}
		if strings.ContainsAny(s.Says, "${}") {
			t.Errorf("step %s says %q, which holds the syntax of a template", s.ID, s.Says)
		}
	}
}
