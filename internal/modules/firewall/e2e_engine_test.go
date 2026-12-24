package firewall

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/core/schema"
	"github.com/darkraise/darkpanel/internal/modules/firewall/loaded"
	"github.com/darkraise/darkpanel/internal/platform/netfilter"
)

var eeUser = core.Principal{Actor: "user:u1", UserID: "u1", Scope: core.ScopeOperate, Source: "203.0.113.7"}

// eeEngine is the agent's lifecycle engine over the host, serving the
// firewall module.
func eeEngine(t *testing.T, h *e2eHost) *lifecycle.Engine { return eeEngineRunning(t, h, h) }

// eeEngineRunning is eeEngine with exec running the host's programs.
func eeEngineRunning(t *testing.T, h *e2eHost, exec core.Runner) *lifecycle.Engine {
	t.Helper()
	reg, err := core.NewRegistry(module{f: h.fw()})
	if err != nil {
		t.Fatal(err)
	}
	eng, err := lifecycle.New(lifecycle.Config{
		Side: core.SideAgent, Registry: reg, Validator: schema.NewValidator(), Journal: &coretest.MemJournal{}, Redact: schema.Redact,
		Base: core.Env{HostID: "h1", DB: h.db, Exec: exec, Files: h, Sealer: coretest.Sealer{}, Clock: h.clock,
			Log: slog.New(slog.NewTextHandler(io.Discard, nil))},
		ModuleUnits: func(string) core.Units { return e2eUnits{} },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(eng.Close)
	return eng
}

// eePlanApply plans and applies action name with input raw.
func eePlanApply(t *testing.T, eng *lifecycle.Engine, name, raw string) (core.PlanView, core.ChangeView, error) {
	t.Helper()
	ctx := context.Background()
	pv, err := eng.Plan(ctx, eeUser, core.ActionRef{Name: name, Version: 1}, json.RawMessage(raw), core.PlanOptions{})
	if err != nil {
		t.Fatalf("plan %s: %v", name, err)
	}
	cv, err := eng.Apply(ctx, eeUser, pv.PlanID, core.ApplyOptions{})
	return pv, cv, err
}

// eeUserChain returns the keys of the kernel's IPv4 ufw-user-input chain.
func eeUserChain(h *e2eHost) []string {
	var keys []string
	if c := chainOf(h.loaded.V4, "filter", "ufw-user-input"); c != nil {
		for _, r := range c.Rules {
			keys = append(keys, netfilter.Key(r, false))
		}
	}
	return keys
}

// TestE2EApplyVerifyRevert: through the engine, a rule is added as
// journaled effects with the live apply, verify finds the kernel as the
// prediction said, and the revert restores the snapshot whole: UFW's files
// and the kernel's tables are as before.
func TestE2EApplyVerifyRevert(t *testing.T) {
	ctx := context.Background()
	h := newE2EHost(t, "rules", "rules")
	eng := eeEngine(t, h)
	before, beforeLoaded := h.config(), h.loaded

	pv, cv, err := eePlanApply(t, eng, "firewall.rule.add",
		`{"rule":{"action":"allow","direction":"in","proto":"tcp","from":"any","to":"any","toPort":"8080","family":"both","comment":"web"}}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(pv.Diff) != 1 || !strings.HasPrefix(pv.Diff[0].Text, "rule new: allow in proto tcp from any to any port 8080") || !pv.Guards[0].OK {
		t.Errorf("plan %+v, want the new rule and a passing guard", pv)
	}
	if cv.State != core.StatePending || cv.Error != nil {
		t.Fatalf("change %+v, want pending after verify", cv)
	}
	want := []string{"allow in proto tcp from any to any port 8080 comment darkpanel:" + cv.ID + " web"}
	if !reflect.DeepEqual(h.ran, want) {
		t.Errorf("ufw ran %q, want %q", h.ran, want)
	}
	var out ChangeOutput
	if err := json.Unmarshal(cv.Output, &out); err != nil || !reflect.DeepEqual(out.Rules, []string{cv.ID}) {
		t.Errorf("output %s (%v), want the rule tagged with the change id", cv.Output, err)
	}
	if keys := eeUserChain(h); !strings.Contains(strings.Join(keys, "\n"), "--dport 8080") {
		t.Errorf("the kernel's user chain %q lacks the new rule", keys)
	}

	cv, err = eng.Revert(ctx, eeUser, cv.ID)
	if err != nil || cv.State != core.StateReverted {
		t.Fatalf("revert %+v (%v), want reverted", cv, err)
	}
	after := h.config()
	for _, p := range []string{"/etc/ufw/user.rules", "/etc/ufw/user6.rules", "/etc/ufw/ufw.conf"} {
		if !bytes.Equal(after.Files[p].Data, before.Files[p].Data) {
			t.Errorf("%s differs from before the change", p)
		}
	}
	if diffs := loaded.Compare(beforeLoaded, h.loaded, restoreKeep); len(diffs) != 0 {
		t.Errorf("the kernel's tables differ from before the change: %+v", diffs)
	}
	if slices.Contains(h.ran, "reload") {
		t.Errorf("ufw ran %q, want no reload: the revert loads the before-image", h.ran)
	}
}

// TestE2EEnableAfterARevertedEnable: the revert of the first enable puts the
// package's template of the user rules back while UFW's chains stay, and the
// next enable applies all the same.
func TestE2EEnableAfterARevertedEnable(t *testing.T) {
	ctx := context.Background()
	h := newE2EHost(t, "fresh", "fresh")
	eng := eeEngine(t, h)
	template := h.config().Files["/etc/ufw/user6.rules"].Data

	_, cv, err := eePlanApply(t, eng, "firewall.rule.add",
		`{"rule":{"action":"allow","direction":"in","proto":"tcp","from":"203.0.113.0/24","to":"any","toPort":"22","family":"v4"}}`)
	if err == nil {
		_, err = eng.Confirm(ctx, eeUser, cv.ID)
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, turn := range []string{"first", "second"} {
		h.ran = nil
		_, cv, err := eePlanApply(t, eng, "firewall.state.enable", `{}`)
		if err != nil || cv.State != core.StatePending || cv.Error != nil {
			t.Fatalf("%s enable = %+v (%v), want pending after verify", turn, cv, err)
		}
		if want := []string{"--force enable", "reload"}; !slices.Equal(h.ran, want) {
			t.Errorf("%s enable ran %q, want %q", turn, h.ran, want)
		}
		if cv, err = eng.Revert(ctx, eeUser, cv.ID); err != nil || cv.State != core.StateReverted {
			t.Fatalf("revert of the %s enable = %+v (%v), want reverted", turn, cv, err)
		}
		if !bytes.Equal(h.config().Files["/etc/ufw/user6.rules"].Data, template) || ufwNeverStarted(h.loaded) {
			t.Fatalf("after the revert of the %s enable the template is not back beside UFW's chains", turn)
		}
	}
}

// TestE2ERevertedEnableKeepsForwardDrop: UFW leaves the FORWARD policy at ACCEPT
// when it stops, and the revert of an enable sets back the DROP that was there. A
// policy of ACCEPT stays, and so do the other policies.
func TestE2ERevertedEnableKeepsForwardDrop(t *testing.T) {
	for _, before := range []string{"DROP", "ACCEPT"} {
		ctx := context.Background()
		h := newE2EHost(t, "fresh", "fresh")
		h.loaded.V4 = fhParse(t, "*filter\n:INPUT ACCEPT [0:0]\n:FORWARD "+before+" [0:0]\n:OUTPUT ACCEPT [0:0]\nCOMMIT\n")
		eng := eeEngine(t, h)
		_, cv, err := eePlanApply(t, eng, "firewall.state.enable", `{"overrides":["firewall.lockout"]}`)
		if err != nil || cv.State != core.StatePending {
			t.Fatalf("enable = %+v (%v), want pending", cv, err)
		}
		if cv, err = eng.Revert(ctx, eeUser, cv.ID); err != nil || cv.State != core.StateReverted {
			t.Fatalf("revert = %+v (%v), want reverted", cv, err)
		}
		for rs, want := range map[*netfilter.Ruleset]string{h.loaded.V4: before, h.loaded.V6: "ACCEPT"} {
			if got := chainOf(rs, "filter", "FORWARD").Policy; got != want {
				t.Errorf("FORWARD policy after the revert %s, want %s", got, want)
			}
			if got := chainOf(rs, "filter", "INPUT").Policy; got != "ACCEPT" {
				t.Errorf("INPUT policy after the revert %s, want ACCEPT", got)
			}
		}
	}
}

// TestE2EApplyGuard: through the engine, a change that would cut the SSH
// session is planned with the failing guard and refused at apply; planned
// with the guard overridden it applies, and confirming keeps it.
func TestE2EApplyGuard(t *testing.T) {
	ctx := context.Background()
	h := newE2EHost(t, "rules", "rules")
	eng := eeEngine(t, h)
	pv, _, err := eePlanApply(t, eng, "firewall.rule.delete", `{"id":"`+e2eSSHRule+`"}`)
	if e := errcode.From(err); e.Code != errcode.PlanGuardFailed || !strings.Contains(e.Detail, "ssh from 203.0.113.7") {
		t.Errorf("apply = %v, want the guard's refusal naming the session", err)
	}
	if pv.Guards[0].OK || len(h.ran) != 0 {
		t.Errorf("plan guards %+v, ufw ran %q; want a failing guard and nothing run", pv.Guards, h.ran)
	}

	pv, cv, err := eePlanApply(t, eng, "firewall.rule.delete", `{"id":"`+e2eSSHRule+`","overrides":["firewall.lockout"]}`)
	if err != nil || cv.State != core.StatePending {
		t.Fatalf("apply overridden = %+v, %v; want pending", cv, err)
	}
	if !pv.Guards[0].Overridden || !strings.Contains(pv.Diff[len(pv.Diff)-1].Text, "guard firewall.lockout overridden") {
		t.Errorf("plan %+v, want the override recorded in the diff", pv)
	}
	if cv, err = eng.Confirm(ctx, eeUser, cv.ID); err != nil || cv.State != core.StateConfirmed {
		t.Fatalf("confirm = %+v, %v", cv, err)
	}
	if len(findRules(h.config(), e2eSSHRule)) != 0 || strings.Contains(strings.Join(eeUserChain(h), "\n"), "--dport 22 ") {
		t.Error("the SSH rule is still there")
	}
	list, err := listSnapshots(ctx, h.db, snapshotFilter{})
	if err != nil || len(list) != 1 || !list[0].Baseline || list[0].ChangeID != cv.ID {
		t.Errorf("snapshots %+v (%v), want one, the confirmed change's, the host's baseline (the refused apply took none)", list, err)
	}
}

// TestE2ETimerReverts: a change nobody confirms reverts on the agent when
// its confirm timeout (the apply request's, owner ruling R2) passes.
func TestE2ETimerReverts(t *testing.T) {
	ctx := context.Background()
	h := newE2EHost(t, "rules", "rules")
	eng := eeEngine(t, h)
	before := h.config()
	pv, err := eng.Plan(ctx, eeUser, core.ActionRef{Name: "firewall.logging.set", Version: 1}, json.RawMessage(`{"level":"high"}`), core.PlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cv, err := eng.Apply(ctx, eeUser, pv.PlanID, core.ApplyOptions{ConfirmTimeout: 10 * time.Second})
	if err != nil || cv.State != core.StatePending || cv.RevertDeadline == nil || !cv.RevertDeadline.Equal(h.clock.Now().Add(10*time.Second)) {
		t.Fatalf("apply = %+v, %v; want pending with a 10 s deadline", cv, err)
	}
	if h.config().LogLevel != "high" {
		t.Fatalf("logging %s after apply, want high", h.config().LogLevel)
	}
	h.clock.Advance(11 * time.Second)
	if cv, err = eng.Change(ctx, cv.ID); err != nil || cv.State != core.StateReverted {
		t.Fatalf("change after the deadline = %+v, %v; want reverted", cv, err)
	}
	if got := h.config(); got.LogLevel != before.LogLevel || !bytes.Equal(got.Files["/etc/ufw/user.rules"].Data, before.Files["/etc/ufw/user.rules"].Data) {
		t.Errorf("logging %s after the timer, want %s and the files as before", got.LogLevel, before.LogLevel)
	}
}

// eeSkewed is a host whose kernel does not apply UFW's sysctl file when
// defaults.set restarts UFW: the key keeps value.
type eeSkewed struct {
	*e2eHost
	key, value string
}

// eeRestartsUFW reports whether cmd restarts an active UFW: "ufw reload",
// or "ufw default …", which restarts it without a reload.
func eeRestartsUFW(cmd core.Cmd) bool {
	return cmd.Path == ufwPath && len(cmd.Args) > 0 &&
		((len(cmd.Args) == 1 && cmd.Args[0] == "reload") || cmd.Args[0] == "default")
}

func (s eeSkewed) Run(ctx context.Context, cmd core.Cmd) (core.CmdResult, error) {
	res, err := s.e2eHost.Run(ctx, cmd)
	if eeRestartsUFW(cmd) {
		s.sysctl[s.key] = s.value
	}
	return res, err
}

// TestE2EVerifySysctl: UFW's sysctl file of the golden "sysctl" scenario
// sets ip_forward and IPv6's default forwarding to 1 while the kernel holds
// 0. A defaults.set restart that applies the file passes verify; one the
// kernel does not apply fails it with the key, the predicted and the live
// value, and the engine reverts the change.
func TestE2EVerifySysctl(t *testing.T) {
	const key = "net/ipv4/ip_forward"
	for _, applied := range []bool{true, false} {
		h := newE2EHost(t, "sysctl", "sysctl")
		h.sysctl[key], h.sysctl["net/ipv6/conf/default/forwarding"] = "0", "0"
		var exec core.Runner = h
		if !applied {
			exec = eeSkewed{e2eHost: h, key: key, value: "0"}
		}
		eng := eeEngineRunning(t, h, exec)
		pv, cv, err := eePlanApply(t, eng, "firewall.defaults.set", `{"incoming":"REJECT"}`)
		if !slices.Contains(pv.Diff, core.DiffLine{Op: "+", Text: "sysctl " + key + "=1"}) {
			t.Errorf("applied %v: plan diff %+v, want the sysctl change", applied, pv.Diff)
		}
		if applied {
			if err != nil || cv.State != core.StatePending || h.sysctl[key] != "1" {
				t.Errorf("applied: change %+v, %v, %s = %s; want pending with the file applied", cv, err, key, h.sysctl[key])
			}
			continue
		}
		if cv.State != core.StateReverted || cv.Error == nil || cv.Error.Code != string(errcode.FirewallPredictionMismatch) ||
			!strings.Contains(cv.Error.Message, key+`: live "0", predicted "1"`) {
			t.Errorf("not applied: change %+v, %v; want reverted by the prediction mismatch", cv, err)
		}
	}
}

// ayNoNat is a host whose kernel does not apply the nat rules of
// before.rules when ufw restarts.
type ayNoNat struct{ *e2eHost }

func (s ayNoNat) Run(ctx context.Context, cmd core.Cmd) (core.CmdResult, error) {
	res, err := s.e2eHost.Run(ctx, cmd)
	if eeRestartsUFW(cmd) {
		if c := chainOf(s.loaded.V4, "nat", "POSTROUTING"); c != nil {
			c.Rules = nil
		}
	}
	return res, err
}

// TestE2EVerifyNatRule: UFW's before.rules appends a nat rule to
// POSTROUTING on every start. A defaults.set restart that applies it passes
// verify, also when an earlier defaults.set appended it already; one the
// kernel does not apply fails it with the chain named, and the engine
// reverts the change.
func TestE2EVerifyNatRule(t *testing.T) {
	const masq = "-A POSTROUTING -s 10.8.0.0/24 -o eth0 -j MASQUERADE"
	natRules := func(h *e2eHost) int {
		if c := chainOf(h.loaded.V4, "nat", "POSTROUTING"); c != nil {
			return len(c.Rules)
		}
		return 0
	}
	for _, applied := range []bool{true, false} {
		h := newE2EHost(t, "rules", "rules")
		before := h.config().Files["/etc/ufw/before.rules"].Data
		h.write("/etc/ufw/before.rules", append(append([]byte{}, before...), "\n*nat\n:POSTROUTING ACCEPT [0:0]\n"+masq+"\nCOMMIT\n"...))
		var exec core.Runner = h
		if !applied {
			exec = ayNoNat{h}
		}
		eng := eeEngineRunning(t, h, exec)
		_, cv, err := eePlanApply(t, eng, "firewall.defaults.set", `{"incoming":"REJECT"}`)
		if applied {
			if err != nil || cv.State != core.StatePending || natRules(h) != 1 {
				t.Fatalf("applied: change %+v, %v, %d nat rules; want pending with the rule loaded once", cv, err, natRules(h))
			}
			if cv, err = eng.Confirm(context.Background(), eeUser, cv.ID); err != nil || cv.State != core.StateConfirmed {
				t.Fatalf("confirm = %+v, %v", cv, err)
			}
			if _, cv, err = eePlanApply(t, eng, "firewall.defaults.set", `{"incoming":"DROP"}`); err != nil || cv.State != core.StatePending || natRules(h) != 2 {
				t.Errorf("second restart: change %+v, %v, %d nat rules; want pending with the rule loaded twice", cv, err, natRules(h))
			}
			continue
		}
		if cv.State != core.StateReverted || cv.Error == nil || cv.Error.Code != string(errcode.FirewallPredictionMismatch) ||
			!strings.Contains(cv.Error.Message, "v4 nat/POSTROUTING: 1 rule only predicted") {
			t.Errorf("not applied: change %+v, %v; want reverted by the prediction mismatch naming nat/POSTROUTING", cv, err)
		}
	}
}

// TestW11a07ManualRuleAfterALiveChangeRevertsByInverses: a rule added by
// hand after a live change sends its revert by inverses: the change's rule
// is deleted live, the manual one stays, and UFW is never reloaded.
func TestW11a07ManualRuleAfterALiveChangeRevertsByInverses(t *testing.T) {
	ctx := context.Background()
	h := newE2EHost(t, "rules", "rules")
	eng := eeEngine(t, h)
	_, cv, err := eePlanApply(t, eng, "firewall.rule.add",
		`{"rule":{"action":"allow","direction":"in","proto":"tcp","from":"any","to":"any","toPort":"8097","family":"both","comment":"w11a"}}`)
	if err != nil || cv.State != core.StatePending {
		t.Fatalf("rule.add = %+v, %v; want pending", cv, err)
	}
	if res := h.ufw(strings.Fields("allow in proto tcp from any to any port 8098")); res.ExitCode != 0 {
		t.Fatalf("the manual ufw allow failed: %s", res.Stderr)
	}
	h.ran = nil
	cv, err = eng.Revert(ctx, eeUser, cv.ID)
	if err != nil || cv.State != core.StateReverted {
		t.Fatalf("revert = %+v, %v; want reverted", cv, err)
	}
	if slices.Contains(h.ran, "reload") {
		t.Errorf("ufw commands of the revert %q include a reload", h.ran)
	}
	keys := strings.Join(eeUserChain(h), "\n")
	if strings.Contains(keys, "--dport 8097") || !strings.Contains(keys, "--dport 8098") {
		t.Errorf("the kernel's user chain after the revert:\n%s\nwant the 8098 rule kept and the 8097 rule gone", keys)
	}
}
