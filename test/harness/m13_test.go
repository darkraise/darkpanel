//go:build harness

package harness

import (
	"context"
	"flag"
	"fmt"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/modules/baseline/report"
	"github.com/darkraise/darkpanel/internal/modules/baseline/rules"
)

var (
	m13Flag       = flag.Bool("m13", false, "run TestM13 or TestM13BaselineProbe; needs -os, TestM13 also -m2, and each is a go test run of its own")
	m13RecordFlag = flag.String("m13-record", "", "directory TestM13BaselineProbe writes its recordings to; empty uses a test temporary directory")
)

// m13Deadline bounds TestM13. The workflow step's -timeout keeps 10 minutes
// more for the cleanups that stop the VMs.
const m13Deadline = 60 * time.Minute

// TestM13 is the harness job of the security check: what it reads of a real
// host of -os, what it finds there and what its remedies do, through the API.
// The workflow selects it with -run, -os, -m2 and -m13.
func TestM13(t *testing.T) {
	if *osFlag == "" || *m2Flag == "" || !*m13Flag {
		t.Skip("no -os, -m2 or -m13 given: the VM tests run in .github/workflows/harness.yml")
	}
	ctx, cancel := context.WithTimeout(context.Background(), m13Deadline)
	t.Cleanup(cancel)
	f := m5dLab(ctx, t)
	r := &m13Run{m12Run: m12Run{m11Run: m11Run{ctx: ctx, f: f}}, host: &m9VM{ctx: ctx, f: f, os: f.os.ID, hostID: f.agentID}}
	for _, s := range []m12Step{
		{"first-check", true, r.firstCheck},
		{"facts-match", false, r.factsMatch},
		{"sshd-stopped", false, r.sshdStopped},
		{"security-updates", false, r.securityUpdates},
		{"message", false, r.message},
		{"break-and-repair", false, r.breakAndRepair},
		{"writes-nothing", false, r.writesNothing},
		{"missed-minute", false, r.missedMinute},
		{"cost", false, r.cost},
		// Last: it takes the agent's host apart.
		{"from-nothing", false, r.fromNothing},
	} {
		if t.Run(s.name, s.run) {
			continue
		}
		r.explain(t, s.name)
		if s.gate || ctx.Err() != nil {
			return
		}
	}
}

// firstCheck: a host that was just enrolled is checked by itself, without a
// word from anybody.
func (r *m13Run) firstCheck(t *testing.T) {
	r.quiet(t)
	r.waitUsable(t, "baseline")
	var rep report.Report
	r.eventually(t, m13CheckWithin, func(ctx context.Context) error {
		var err error
		if rep, err = r.load(ctx); err == nil && (rep.State != report.StateChecked || rep.Checking != "") {
			err = fmt.Errorf("harness: the host is %s, its check %q, the last one failed: %s", rep.State, rep.Checking, m3JSON(rep.Failed))
		}
		return err
	})
	t.Logf("the first check: %snext one at %s", m13xText(rep), rep.NextAt)
	if n, all := len(rep.Checks), len(rules.Checks()); n != all {
		t.Errorf("the report has %d checks, want %d", n, all)
	}
}
