//go:build harness

package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/baseline/report"
	"github.com/darkraise/darkpanel/internal/modules/baseline/rules"
	"github.com/darkraise/darkpanel/internal/modules/firewall"
	"github.com/darkraise/darkpanel/internal/modules/system"
	"github.com/darkraise/darkpanel/test/harness/vm"
)

// m13ProbeDeadline bounds TestM13BaselineProbe. The workflow step's -timeout
// keeps 10 minutes more for the cleanups that stop the VMs.
const m13ProbeDeadline = 20 * time.Minute

// m13FreshScript leaves an image as it comes. It only stops apt's daily work,
// which could read the package lists between two recordings.
const m13FreshScript = scriptHeader + m13StopApt + "\n"

// TestM13BaselineProbe records what a fresh machine of -os answers to the
// reads of a security check, before apt has read its lists and after. The log
// holds the recordings too, each line behind the name of its file. They belong
// to internal/modules/baseline/rules/testdata/fresh, where TestFreshSystems
// judges them.
func TestM13BaselineProbe(t *testing.T) {
	if *osFlag == "" || !*m13Flag {
		t.Skip("no -os or -m13 given: the VM tests run in .github/workflows/harness.yml")
	}
	ctx, cancel := context.WithTimeout(context.Background(), m13ProbeDeadline)
	t.Cleanup(cancel)
	out := *m13RecordFlag
	if out == "" {
		out = t.TempDir()
	}
	if err := os.MkdirAll(out, 0o755); err != nil { //nolint:gosec // G301: testdata directory committed to the repository
		t.Fatal(err)
	}
	lab := NewLab(t)
	o, img, _ := harnessImages(ctx, t)
	key, err := vm.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	cfgs := m7rConfigs(lab, o, img, key)[:2]
	for i := range cfgs {
		cfgs[i].Provision = m13FreshScript
	}
	vms := lab.Boot(ctx, t, cfgs)
	f := &fleet{os: o, controller: vms[0], agent: vms[1]}
	(&m7rRun{ctx: ctx, f: f}).installSource(t)
	r := &m13Run{m12Run: m12Run{m11Run: m11Run{ctx: ctx, f: f}}}
	t.Cleanup(func() {
		if t.Failed() {
			r.explain(t, "the probe")
		}
	})
	r.quiet(t)
	for _, module := range []string{"baseline", "system", "fail2ban"} {
		r.waitUsable(t, module)
	}
	t.Logf("the image: %s", r.root(t, m13ImageBrings))
	if err := eventually(ctx, 2*time.Minute, func(ctx context.Context) error {
		_, err := f.agent.Run(ctx, "timedatectl show -p NTPSynchronized --value | grep -x yes")
		return err
	}); err != nil {
		t.Logf("nothing has set the clock yet, so the check of the clock stays unknown: %v", err)
	}

	r.record(t, filepath.Join(out, o.ID+"-vm-no-lists.json"))
	r.eventually(t, 6*time.Minute, func(ctx context.Context) error {
		ch, err := m4ApplySettled(ctx, f.api, f.agentID, "system.index.refresh", system.RefreshInput{})
		if err != nil {
			return err
		}
		var done system.Refreshed
		if ch.State != core.StateCompleted {
			return fmt.Errorf("harness: the refresh ended %s: %s", ch.State, m3JSON(ch.Error))
		}
		if err := json.Unmarshal(ch.Output, &done); err != nil {
			return err
		}
		if len(done.FailedSources) > 0 {
			return fmt.Errorf("harness: the refresh missed %q", done.FailedSources)
		}
		return nil
	})
	r.record(t, filepath.Join(out, o.ID+"-vm.json"))
}

// m13ImageBrings tells what of the image the recordings hang on.
const m13ImageBrings = `. /etc/os-release && echo "$PRETTY_NAME, $(uname -r), up $(cut -d. -f1 /proc/uptime) s"
dpkg-query -W -f '${db:Status-Abbrev} ${Package} ${Version}\n' ufw nftables iptables docker.io chrony systemd-timesyncd systemd-resolved \
	unattended-upgrades openssh-server sudo sudo-rs 2>/dev/null
echo "apt's lists: $(find /var/lib/apt/lists -maxdepth 1 -type f | wc -l) files"
ls -l --time-style=full-iso /var/lib/apt/periodic
systemctl list-timers --all --no-pager 'apt-daily*'
ss -Hltunp`

// record writes what the agent's host answers to the reads of a check to file
// and to the log, and says there what the rules make of it.
func (r *m13Run) record(t *testing.T, file string) {
	t.Helper()
	answers, failed := map[string]json.RawMessage{}, map[string]m13Refusal{}
	keep := func(read string, raw json.RawMessage, err error) error {
		var refused *APIError
		switch {
		case err == nil:
			answers[read] = raw
		case errors.As(err, &refused):
			failed[read] = m13Refusal{Code: refused.Code, Detail: refused.Detail}
		default:
			t.Fatalf("%s: %v", read, err)
		}
		return err
	}
	resource := func(name string) error {
		var raw json.RawMessage
		err := r.f.api.Resource(r.ctx, r.f.agentID, name, &raw)
		return keep(name, raw, err)
	}
	read := func(name string, input any) error {
		var raw json.RawMessage
		err := r.f.api.Read(r.ctx, r.f.agentID, name+"/v1", input, &raw)
		return keep(name, raw, err)
	}

	at := time.Unix(vmNow(r.ctx, t, r.f.agent), 0)
	exposure := resource("firewall.exposure")
	bare := exposure != nil && failed["firewall.exposure"].Code == string(errcode.ModuleUnavailable)
	start := time.Now()
	errs := []error{read("baseline.host.facts", rules.Input(bare))}
	t.Logf("the facts took %s", time.Since(start).Round(time.Millisecond))
	errs = append(errs, resource("system.updates"), resource("system.autoupdates"), resource("system.reboot"), read("fail2ban.status.get", struct{}{}))
	if !bare {
		errs = append(errs, exposure)
	}

	recording, err := m13xRecording(at, answers, failed)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, recording, 0o644); err != nil { //nolint:gosec // G306: testdata committed to the repository
		t.Fatal(err)
	}
	t.Logf("the recording %s:\n%s", filepath.Base(file), m13xPrinted(file, recording))
	if err := errors.Join(errs...); err != nil {
		t.Fatalf("the recording lacks an answer: %v", err)
	}
	said, err := m13xJudged(at, answers, failed)
	t.Logf("the rules say of it:\n%s", said)
	if err != nil {
		t.Error(err)
	}
}

// m13xJudged is what the rules make of a recording besides the checks that
// passed or do not apply. Facts that are not whole are an error: a fresh host
// has to be readable.
func m13xJudged(at time.Time, answers map[string]json.RawMessage, failed map[string]m13Refusal) (string, error) {
	answer := func(read string) (json.RawMessage, error) {
		if why, ok := failed[read]; ok {
			return nil, errcode.New(errcode.Code(why.Code), why.Detail)
		}
		return answers[read], nil
	}
	seen, err := rules.DecodeFacts(answers["baseline.host.facts"])
	if err != nil {
		return "", err
	}
	a := rules.Answers{Facts: seen, Exposure: rules.Answer[firewall.ExposureView](answer("firewall.exposure")),
		Updates: rules.Answer[rules.Updates](answer("system.updates")), AutoUpdates: rules.Answer[rules.AutoUpdates](answer("system.autoupdates")),
		Reboot: rules.Answer[rules.Reboot](answer("system.reboot")), Fail2ban: rules.Answer[rules.Fail2ban](answer("fail2ban.status.get"))}
	var b strings.Builder
	reader := rules.Host{Admin: true}
	for _, o := range rules.Judge(a, rules.Rows{}, at, at).Outcomes {
		c, _ := o.Show(reader)
		for _, f := range o.Findings {
			c.Findings = append(c.Findings, f.Show(o.ID, reader))
		}
		if c.Outcome == report.OutcomeFinding || c.Outcome == report.OutcomeUnknown {
			b.WriteString(m13xSaid(c))
		}
	}
	if len(seen.Failed) > 0 || len(seen.Cut) > 0 {
		return b.String(), fmt.Errorf("harness: the facts are not whole: failed %s, cut %q", m3JSON(seen.Failed), seen.Cut)
	}
	return b.String(), nil
}
