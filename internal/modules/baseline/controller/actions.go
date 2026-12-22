// Package controller is the security check's controller half: the reads of
// the reports, "check now" and the acceptance of findings.
package controller

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/baseline/report"
)

const (
	moduleID = "baseline"
	// lockPrefix starts the lock key of a host's findings.
	lockPrefix = moduleID + ":"
	// decideTimeout is the budget of accepting or reopening a finding.
	decideTimeout = 30 * time.Second
)

// NoInput is the input of a read that takes none.
type NoInput struct{}

// HostInput is the input of a read about one host.
type HostInput struct {
	HostID string `json:"hostId" jsonschema:"minLength=1" jsonschema_description:"Id of the host."`
}

// Actions are the module's controller-side actions and reads.
func Actions() []core.ActionDef {
	return []core.ActionDef{
		core.DefineRead[NoInput, report.List](core.ActionSpec{
			Name: moduleID + ".report.list", Version: 1, Side: core.SideController, HostData: core.HostDataFiltered,
			Summary: "List what the last security check of each host found, in numbers and with the worst finding.",
		}, reportList{}),
		core.DefineRead[HostInput, report.Report](core.ActionSpec{
			Name: moduleID + ".report.get", Version: 1, Side: core.SideController,
			HostData: core.HostDataInput, HostPointers: []string{"/hostId"},
			Summary: "Show the last security check of a host: each check with what was read, its findings and what to do.",
		}, reportGet{}),
		core.DefineRead[HostInput, CheckResult](core.ActionSpec{
			Name: moduleID + ".report.check", Version: 1, Side: core.SideController,
			HostData: core.HostDataInput, HostPointers: []string{"/hostId"},
			Summary: "Check a host now, which needs the operate scope on it. It answers at once; baseline.report.get says when the check is done.",
		}, checkNow{}),
		core.DefineMutating[AcceptInput, Decision](findingSpec("accept", "reopen",
			"Accept a finding with a reason: it no longer counts as open until it changes, becomes more severe or its last day passes."), accept{}),
		core.DefineMutating[FindingInput, Decision](findingSpec("reopen", "accept",
			"Withdraw the acceptance of a finding, which counts as open again."), reopen{}),
	}
}

// findingSpec declares one of the two actions on a finding, each of which
// takes back what the other did.
func findingSpec(verb, undoneBy, summary string) core.ActionSpec {
	return core.ActionSpec{
		Name: moduleID + ".finding." + verb, Version: 1, Class: core.ClassCompensable, Side: core.SideController,
		MinScope: core.ScopeAdmin, CompensatedBy: moduleID + ".finding." + undoneBy, ApplyTimeout: decideTimeout,
		LockKeysFor: findingLocks, LockKeyPrefixes: []string{lockPrefix}, Summary: summary,
	}
}

// findingLocks is the lock of the findings of the host that input names.
func findingLocks(input json.RawMessage) ([]string, error) {
	var in HostInput
	if err := json.Unmarshal(input, &in); err != nil {
		return nil, fmt.Errorf("baseline: read the host of the input: %w", err)
	}
	return []string{lockPrefix + in.HostID}, nil
}
