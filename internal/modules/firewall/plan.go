package firewall

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/firewall/eval"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/modules/firewall/guard"
	"github.com/darkraise/darkpanel/internal/platform/netfilter"
)

// buildFunc computes an action's change from its input and the current
// configured and loaded state.
type buildFunc func(cfg fwstate.Config, cur fwstate.Loaded) (change, error)

// planReq is one mutating action's plan request.
type planReq struct {
	input   any          // the action's decoded input, which the state hash covers
	guarded core.Guarded // the input's guard context and overrides
	manual  bool         // the input's manual: true
	build   buildFunc
}

// prepared is a change computed from the state it starts from.
type prepared struct {
	cfg0 fwstate.Config
	cur  fwstate.Loaded
	c    change
	tg   target
}

// prepare reads the configured and loaded state, refuses an unsupported
// configuration (spec 2.1: a hard refusal, firewall.unsupported_configuration,
// mangle and security rules the evaluator cannot model included), builds the
// change and predicts its target, whose configuration and loaded state must
// be supported too. Between the build and the prediction it refuses the
// change (firewall.docker_user_in_use) while the Docker integration is on
// before or after it and DOCKER-USER holds a foreign rule, unless the change
// discards those rules on purpose; where Docker uses nftables the plan only says
// what becomes of them. On a host without UFW the module is unavailable. A change that
// leaves UFW alone is refused for none of this. Plan and Apply both start here.
func (f fw) prepare(ctx context.Context, env core.Env, build buildFunc) (prepared, error) {
	cfg0, err := f.d.readConfig(f.d.root)
	if err != nil {
		return prepared{}, fmt.Errorf("firewall: read the configured state: %w", f.orGone(ctx, env, err))
	}
	cur, err := f.d.readLoaded(ctx, env)
	if err != nil {
		return prepared{}, fmt.Errorf("firewall: read the loaded state: %w", err)
	}
	c, err := build(cfg0, cur)
	if gone := f.orGone(ctx, env, nil); gone != nil && !c.apart() {
		return prepared{}, gone
	}
	if reasons := hostUnsupported(cfg0, cur); len(reasons) > 0 && !c.apart() {
		return prepared{}, errcode.New(errcode.FirewallUnsupportedConfiguration,
			"the host is an unsupported configuration: "+strings.Join(reasons, "; "))
	}
	if err != nil {
		return prepared{}, err
	}
	if c.apart() {
		pred := cur
		if c.gate != nil {
			pred.NFT = withGateText(cur.NFT, c.gate.text)
		}
		return prepared{cfg0: cfg0, cur: cur, c: c, tg: target{cfgN: cfg0, final: cfg0, tr: fwstate.TransNone, pred: pred}}, nil
	}
	// The stored flag is read only when DOCKER-USER holds something to
	// refuse, so a change on a host without the integration's state never
	// reads the Docker store.
	if !c.discardForeign {
		if dockerUserInUse(cur, cfg0, true) != nil || dockerOnNFT(cur) && len(statusForeignRules(cfg0, cur)) > 0 {
			stored, err := readDockerConfig(ctx, env.DB)
			if err != nil {
				return prepared{}, fmt.Errorf("firewall: read the Docker integration flag: %w", err)
			}
			if stored.Enabled || (c.flag != nil && *c.flag) {
				known := withLeftBlock(cfg0, cur, stored.Settings)
				if err := dockerUserInUse(cur, known, true); err != nil {
					return prepared{}, err
				}
				if foreign := statusForeignRules(known, cur); len(foreign) > 0 {
					c.notes = append(slices.Clone(c.notes), core.DiffLine{Op: " ", Text: "DOCKER-USER holds rules that stop working at the next start: " + strings.Join(foreign, "; ")})
				}
			}
		}
	}
	tg, err := f.predictTarget(cfg0, cur, c)
	if err != nil {
		return prepared{}, err
	}
	if err := refuseStaleBlock(ctx, env, cfg0, c, tg); err != nil {
		return prepared{}, err
	}
	if reasons := append(slices.Clone(tg.cfgN.Unsupported), unmodelledRules(tg.pred)...); len(reasons) > 0 {
		return prepared{}, errcode.New(errcode.FirewallUnsupportedConfiguration,
			"the configuration the change leads to is unsupported: "+strings.Join(reasons, "; "))
	}
	return prepared{cfg0: cfg0, cur: cur, c: c, tg: tg}, nil
}

// forwardOpens is what the plan of turning UFW off says on a host that forwards.
const forwardOpens = "traffic that this host forwards for others passes from then on (FORWARD policy ACCEPT)"

// plan is the plan of every mutating firewall action (spec 2.1-2.3). After
// prepare it refuses a change of manual rules, and one that stops traffic the
// host forwards, without manual: true (firewall.manual_required); lists every
// change of the logical state (R39) and, on a host out of sync with its
// configuration, each differing chain, the gate's included; says that a host which
// forwards does so for everybody once UFW is off, and which ports close or open when
// UFW or the Docker integration goes on or off; names the published ports that a new
// rule does not decide about; reports the lockout guard; and hashes the input with the state it read. On an out-of-sync host
// the guard fails as a hard refusal, which overrides cannot pass, except for a
// repair whose difference lies in UFW's and Darkpanel's own chains: its guard
// runs on the target as usual. Otherwise the guard runs on the predicted loaded
// state with the plan's guard context, the apply's refresh, the retired
// exposures and the real evaluator, and a failing guard listed in overrides
// passes as overridden.
func (f fw) plan(ctx context.Context, env core.Env, req planReq) (core.PlanOutcome, error) {
	p, err := f.prepare(ctx, env, req.build)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	var diffs []fwstate.ChainDiff
	if !p.c.apart() {
		if diffs, err = f.outOfSync(p.cfg0, p.cur); err != nil {
			return core.PlanOutcome{}, err
		}
	}
	from, to := logical{cfg: p.cfg0, sysctl: p.cur.Sysctl}, logical{cfg: p.tg.final, sysctl: p.tg.pred.Sysctl}
	ids := manualChanges(from, to)
	why, stops, stopLines, err := f.forwardedStops(p)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	if !req.manual && len(ids)+len(stops) > 0 {
		return core.PlanOutcome{}, manualRequired(ids, why, stops)
	}
	out := core.PlanOutcome{Diff: append(stateDiff(from, to), p.c.held...)}
	docker, err := dockerLines(ctx, env, p.cfg0, p.c)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	out.Diff = slices.Concat(out.Diff, docker, stopLines)
	if p.tg.tr == fwstate.TransDisable && len(forwardDrops(p.cur)) > 0 && p.cur.Sysctl["net/ipv4/ip_forward"] == "1" {
		out.Diff = append(out.Diff, core.DiffLine{Op: " ", Text: forwardOpens})
	}
	for _, d := range diffs {
		out.Diff = append(out.Diff, core.DiffLine{Op: " ", Text: "out of sync: " + chainDiffText(d)})
	}
	if len(diffs) == 0 && !p.c.apart() {
		ports, err := f.portLines(ctx, env, p)
		if err != nil {
			env.Log.Warn("firewall: the plan cannot name the ports that close or open", "error", err)
			ports = []core.DiffLine{{Op: " ", Text: "Darkpanel could not find out which ports close or open"}}
		}
		out.Diff = append(out.Diff, ports...)
	}
	published, err := f.publishedLines(ctx, env, p)
	if err != nil {
		env.Log.Warn("firewall: the plan cannot name the published ports that a rule does not decide about", "error", err)
	}
	out.Diff = append(out.Diff, published...)
	g, err := f.planGuard(ctx, env, req.guarded, p, diffs)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	out.Guards = []core.Guard{g}
	settings, err := f.dockerHash()
	if err != nil {
		return core.PlanOutcome{}, err
	}
	if out.StateHash, err = stateHash(req.input, p.cfg0, p.cur, settings, env.Call.RepairOf); err != nil {
		return core.PlanOutcome{}, err
	}
	return out, nil
}

// manualRequired is the refusal of a change that nobody has confirmed: it changes
// the manual rules ids, or for the reason why the forwarded traffic of stops stops.
func manualRequired(ids []string, why string, stops []string) error {
	var what []string
	confirm := "change them"
	if len(ids) > 0 {
		what = append(what, "the change removes or adds manual rules "+strings.Join(ids, ", "))
	}
	if len(stops) > 0 {
		what = append(what, why+": "+strings.Join(stops, ", "))
		confirm = "go on"
	}
	return errcode.New(errcode.FirewallManualRequired, strings.Join(what, "; ")+"; set manual: true to "+confirm)
}

// planGuard is the lockout guard of a plan. The background pass and a change of
// the gate alone carry out rules that are stored already, so a flow that was closed
// before must not keep them from putting the rest right.
func (f fw) planGuard(ctx context.Context, env core.Env, gd core.Guarded, p prepared, diffs []fwstate.ChainDiff) (core.Guard, error) {
	if p.c.pinOnly {
		return core.Guard{ID: guard.GuardID, OK: true, Message: "no firewall rule changes"}, nil
	}
	if len(diffs) > 0 {
		repairable := false
		if p.c.repair {
			var err error
			if repairable, err = f.confinedDiffs(p.cfg0, p.cur, diffs); err != nil {
				return core.Guard{}, err
			}
		}
		if !repairable {
			return core.Guard{ID: guard.GuardID, Message: outOfSyncMessage(diffs, p.c.repair)}, nil
		}
	}
	in := guard.Input{Plan: gd.Guard, Refresh: env.Call.GuardRefresh, Retired: env.Call.Retired, Before: &p.cur, Eval: eval.Evaluate}
	switch {
	case p.c.gateOnly:
		in.Compare = guard.CompareSame
	case systemActor(env.Principal.Actor):
		in.Compare = guard.CompareClosed
	}
	g, _, err := f.check(ctx, env, p.tg.pred, in)
	if err != nil {
		return core.Guard{}, fmt.Errorf("firewall: the lockout guard: %w", err)
	}
	if !g.OK && slices.Contains(gd.Overrides, guard.GuardID) {
		g.OK, g.Overridden = true, true
	}
	return g, nil
}

// confinedDiffs reports whether the differences between the loaded state
// and the configuration's prediction lie in UFW's and Darkpanel's own
// chains.
func (f fw) confinedDiffs(cfg fwstate.Config, cur fwstate.Loaded, diffs []fwstate.ChainDiff) (bool, error) {
	tr := fwstate.TransReload
	if !cfg.Enabled {
		tr = fwstate.TransDisable
	}
	pred, err := f.d.predict(cfg, cur, tr)
	if err != nil {
		return false, fmt.Errorf("firewall: predict the loaded state of the configuration: %w", err)
	}
	return confined(diffs, pred, cur), nil
}

func outOfSyncMessage(diffs []fwstate.ChainDiff, repair bool) string {
	chains := make([]string, len(diffs))
	for i, d := range diffs {
		chains[i] = fmt.Sprintf("%s %s/%s", d.Family, d.Table, d.Chain)
	}
	if repair {
		return "the loaded state differs from UFW's configuration outside UFW's and Darkpanel's chains (" +
			strings.Join(chains, ", ") + "), which a repair does not change; every protected flow is unknown"
	}
	return "the host is out of sync with UFW's configuration (" + strings.Join(chains, ", ") +
		"); every protected flow is unknown until firewall.state.repair brings it back"
}

// stateHash hashes what a plan depends on: the input, every file of the
// configured state, every loaded chain with its policy and rule keys, those of the
// nftables tables for Docker, the sysctl values, docker, which is dockerHash, and
// the change a repair repairs. Apply re-plans and refuses when it differs
// (plan.state_changed).
func stateHash(input any, cfg fwstate.Config, cur fwstate.Loaded, docker, repairOf string) (string, error) {
	doc := struct {
		Input    any               `json:"input"`
		Files    map[string]string `json:"files"`
		Variant  string            `json:"variant"`
		Loaded   []string          `json:"loaded"`
		Sysctl   map[string]string `json:"sysctl"`
		NFT      []string          `json:"nft,omitempty"`
		Docker   string            `json:"docker"`
		RepairOf string            `json:"repairOf,omitempty"`
	}{input, fileHashes(cfg.Files), cur.Variant, loadedKeys(cur), cur.Sysctl, nftKeys(cur.NFT), docker, repairOf}
	b, err := json.Marshal(doc)
	if err != nil {
		return "", fmt.Errorf("firewall: state hash: %w", err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// loadedKeys lists every chain of both families with its policy, each
// followed by its rules' keys.
func loadedKeys(st fwstate.Loaded) []string {
	var out []string
	for _, f := range []struct {
		fam fwstate.Family
		rs  *netfilter.Ruleset
	}{{fwstate.V4, st.V4}, {fwstate.V6, st.V6}} {
		if f.rs == nil {
			continue
		}
		for _, t := range f.rs.Tables {
			for _, c := range t.Chains {
				out = append(out, fmt.Sprintf("%s %s %s %s", f.fam, t.Name, c.Name, c.Policy))
				for _, r := range c.Rules {
					out = append(out, "  "+netfilter.Key(r, f.fam == fwstate.V6))
				}
			}
		}
	}
	return out
}
