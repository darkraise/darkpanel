package controller

import (
	"context"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/baseline/report"
)

// What becomes of a check that somebody asks for.
const (
	resultStarted = "started"
	resultRunning = "running"
	resultRecent  = "recent"
)

// CheckResult is the output of baseline.report.check.
type CheckResult struct {
	State string `json:"state" jsonschema:"enum=started,enum=running,enum=recent" jsonschema_description:"started: the host is checked as soon as there is room; running: a check of it runs already; recent: one has just ended well."`
}

// notChecked says why a host in a state is not checked.
var notChecked = map[string]string{
	report.StateOff:      "The Security module is turned off on this host.",
	report.StateOldAgent: "This host's agent is too old for the security check. Update it.",
	report.StatePending:  "This host is not enrolled yet.",
	report.StateRevoked:  "This host is revoked. It is not checked any more.",
}

type checkNow struct{}

// Read asks for a check of one host. The action is a read of the scope read,
// because a change on the controller needs the whole fleet and a member's
// grant is for single hosts; so the handler asks for operate itself.
func (checkNow) Read(ctx context.Context, env core.Env, in HostInput) (CheckResult, error) {
	env.HostID = in.HostID
	if err := core.RequireScope(env, core.ScopeOperate); err != nil {
		return CheckResult{}, err
	}
	h, err := loadHost(ctx, env.DB.Read(), in.HostID, env.Clock.Now())
	if err != nil {
		return CheckResult{}, err
	}
	if why, ok := notChecked[h.state()]; ok {
		return CheckResult{}, errcode.New(errcode.ModuleUnavailable, why)
	}
	s := current.Load()
	if s == nil {
		return CheckResult{}, errcode.New(errcode.BaselineNotRunning, "The controller is starting or restoring a backup. Try again in a minute.")
	}
	return CheckResult{State: s.ask(h.id)}, nil
}
