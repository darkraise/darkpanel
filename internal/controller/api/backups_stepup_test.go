package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/backups"
)

// TestBackupsRepoAdoptStepUp checks the registered backups.repo.adopt
// through the action routes: a paste is planned and applied only inside a
// session's step-up window, and never with an API token.
func TestBackupsRepoAdoptStepUp(t *testing.T) {
	h := newHarnessWith(t, backups.Module())
	var plans, applies int
	h.disp.PlanFunc = func(context.Context, core.Principal, string, core.ActionRef, json.RawMessage, core.PlanOptions) (core.PlanView, error) {
		plans++
		return core.PlanView{}, nil
	}
	h.disp.ApplyFunc = func(context.Context, core.Principal, string, core.ActionRef, string, core.ApplyOptions) (core.ChangeView, error) {
		applies++
		return core.ChangeView{}, nil
	}
	const (
		planPath  = "/api/v1/actions/backups.repo.adopt/v1/plan"
		applyPath = "/api/v1/actions/backups.repo.adopt/v1/apply"
		input     = `{"input":{"hostId":"h1","destination":"d1","password":"pasted-kit-password"}}`
	)
	session, csrf := h.login()
	tok := h.token(core.ScopeAdmin)
	plan := func() *http.Request { return withSession(request("POST", planPath, input), session, csrf) }
	apply := func() *http.Request { return withSession(request("POST", applyPath, `{"planId":"p1"}`), session, csrf) }

	wantProblem(t, "plan before step-up", h.serve(plan()), http.StatusForbidden, errcode.StepUpRequired)
	wantProblem(t, "apply before step-up", h.serve(apply()), http.StatusForbidden, errcode.StepUpRequired)
	wantProblem(t, "plan with a token", h.serve(withToken(request("POST", planPath, input), tok)),
		http.StatusForbidden, errcode.StepUpUnavailable)
	if plans != 0 || applies != 0 {
		t.Fatalf("the dispatcher planned %d and applied %d times outside the window, want 0", plans, applies)
	}

	h.stepUp(session, csrf)
	if rec := h.serve(plan()); rec.Code != http.StatusOK {
		t.Fatalf("plan inside the window: %d %s", rec.Code, rec.Body)
	}
	if rec := h.serve(apply()); rec.Code != http.StatusOK && rec.Code != http.StatusAccepted {
		t.Fatalf("apply inside the window: %d %s", rec.Code, rec.Body)
	}
	if plans != 1 || applies != 1 {
		t.Errorf("the dispatcher planned %d and applied %d times inside the window, want 1 each", plans, applies)
	}

	h.clock.Advance(15*time.Minute + time.Second)
	wantProblem(t, "plan after the window", h.serve(plan()), http.StatusForbidden, errcode.StepUpRequired)
}

// TestBackupsRestoreInplaceStepUp checks the registered
// backups.restore.inplace through the host action routes: outside a
// session's step-up window, and with an API token, neither its plan nor its
// apply reaches the host, so nothing there changes.
func TestBackupsRestoreInplaceStepUp(t *testing.T) {
	h := newHarnessWith(t, backups.Module())
	var plans, applies int
	h.disp.PlanFunc = func(context.Context, core.Principal, string, core.ActionRef, json.RawMessage, core.PlanOptions) (core.PlanView, error) {
		plans++
		return core.PlanView{}, nil
	}
	h.disp.ApplyFunc = func(context.Context, core.Principal, string, core.ActionRef, string, core.ApplyOptions) (core.ChangeView, error) {
		applies++
		return core.ChangeView{}, nil
	}
	const (
		planPath  = "/api/v1/hosts/" + testHostID + "/actions/backups.restore.inplace/v1/plan"
		applyPath = "/api/v1/hosts/" + testHostID + "/actions/backups.restore.inplace/v1/apply"
		input     = `{"input":{"repo":"d1","snapshot":"0123abcd","kind":"volume"}}`
		applyBody = `{"planId":"p1","confirmation":"nightly"}`
	)
	session, csrf := h.login()
	tok := h.token(core.ScopeAdmin)
	plan := func() *http.Request { return withSession(request("POST", planPath, input), session, csrf) }
	apply := func() *http.Request { return withSession(request("POST", applyPath, applyBody), session, csrf) }

	wantProblem(t, "plan before step-up", h.serve(plan()), http.StatusForbidden, errcode.StepUpRequired)
	wantProblem(t, "apply before step-up", h.serve(apply()), http.StatusForbidden, errcode.StepUpRequired)
	wantProblem(t, "plan with a token", h.serve(withToken(request("POST", planPath, input), tok)),
		http.StatusForbidden, errcode.StepUpUnavailable)
	wantProblem(t, "apply with a token", h.serve(withToken(request("POST", applyPath, applyBody), tok)),
		http.StatusForbidden, errcode.StepUpUnavailable)
	if plans != 0 || applies != 0 {
		t.Fatalf("the dispatcher planned %d and applied %d times outside the window, want 0", plans, applies)
	}

	h.stepUp(session, csrf)
	if rec := h.serve(plan()); rec.Code != http.StatusOK {
		t.Fatalf("plan inside the window: %d %s", rec.Code, rec.Body)
	}
	if rec := h.serve(apply()); rec.Code != http.StatusOK && rec.Code != http.StatusAccepted {
		t.Fatalf("apply inside the window: %d %s", rec.Code, rec.Body)
	}
	if plans != 1 || applies != 1 {
		t.Errorf("the dispatcher planned %d and applied %d times inside the window, want 1 each", plans, applies)
	}

	h.clock.Advance(15*time.Minute + time.Second)
	wantProblem(t, "plan after the window", h.serve(plan()), http.StatusForbidden, errcode.StepUpRequired)
	wantProblem(t, "apply after the window", h.serve(apply()), http.StatusForbidden, errcode.StepUpRequired)
	if plans != 1 || applies != 1 {
		t.Errorf("the dispatcher planned %d and applied %d times, want no call after the window", plans, applies)
	}
}
