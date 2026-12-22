package controller

import (
	"context"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/baseline/report"
)

// FindingInput names a finding.
type FindingInput struct {
	HostID string `json:"hostId" jsonschema:"minLength=1" jsonschema_description:"Id of the host."`
	Check  string `json:"check" jsonschema:"minLength=1" jsonschema_description:"The id of its check, such as ssh.password."`
	Object string `json:"object,omitempty" jsonschema_description:"What it is about, as the report names it, such as port:tcp/6379; left out for the host as a whole."`
}

// AcceptInput is the input of baseline.finding.accept. It repeats what the
// report shows of the finding, so that nobody accepts what they have not seen.
type AcceptInput struct {
	FindingInput
	Reason      string `json:"reason" jsonschema:"minLength=1,maxLength=500" jsonschema_description:"Why it is fine there. Everybody who may read the host can read it."`
	Until       string `json:"until,omitempty" jsonschema_description:"The last day it is accepted, such as 2027-01-31, in UTC: from tomorrow to five years ahead. Left out for no end."`
	Fingerprint string `json:"fingerprint" jsonschema:"minLength=1" jsonschema_description:"The finding's fingerprint in the report."`
	Severity    string `json:"severity" jsonschema:"enum=critical,enum=high,enum=medium,enum=low" jsonschema_description:"The finding's severity in the report."`
}

// Decision is the output of baseline.finding.accept and
// baseline.finding.reopen: the acceptance after the change, with all that
// accepting the finding again takes.
type Decision struct {
	HostID      string            `json:"hostId"`
	Check       string            `json:"check"`
	Object      string            `json:"object"`
	Fingerprint string            `json:"fingerprint"`
	Severity    string            `json:"severity" jsonschema:"enum=critical,enum=high,enum=medium,enum=low"`
	Acceptance  report.Acceptance `json:"acceptance"`
}

// noFinding refuses a decision on a finding the host does not have.
func noFinding(ctx context.Context, env core.Env, in FindingInput) error {
	h, err := loadHost(ctx, env.DB.Read(), in.HostID)
	if err != nil {
		return err
	}
	return core.Definite(errcode.New(errcode.NotFound, "No open finding "+in.Check+" on "+h.name))
}

// accept and reopen know no finding, because no check stores one.
type accept struct{}

func (accept) Plan(ctx context.Context, env core.Env, in AcceptInput) (core.PlanOutcome, error) {
	return core.PlanOutcome{}, noFinding(ctx, env, in.FindingInput)
}

func (accept) Apply(ctx context.Context, env core.Env, in AcceptInput) (Decision, error) {
	return Decision{}, noFinding(ctx, env, in.FindingInput)
}

func (accept) Verify(ctx context.Context, env core.Env, in AcceptInput, _ Decision) error {
	return noFinding(ctx, env, in.FindingInput)
}

type reopen struct{}

func (reopen) Plan(ctx context.Context, env core.Env, in FindingInput) (core.PlanOutcome, error) {
	return core.PlanOutcome{}, noFinding(ctx, env, in)
}

func (reopen) Apply(ctx context.Context, env core.Env, in FindingInput) (Decision, error) {
	return Decision{}, noFinding(ctx, env, in)
}

func (reopen) Verify(ctx context.Context, env core.Env, in FindingInput, _ Decision) error {
	return noFinding(ctx, env, in)
}
