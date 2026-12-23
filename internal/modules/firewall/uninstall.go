package firewall

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/modules/firewall/model"
)

// The values of the uninstall option rules (spec 2.9).
const (
	rulesRemove   = "remove"
	rulesKeep     = "keep"
	rulesBaseline = "baseline"
)

// UninstallOptions declares the option rules (spec 1.11, 2.9).
func (module) UninstallOptions() []core.UninstallOption {
	return []core.UninstallOption{{
		Key: "rules", Values: []string{rulesRemove, rulesKeep, rulesBaseline}, Default: rulesRemove,
		Help: "remove deletes Darkpanel's rules and keeps manual ones; keep leaves every rule; baseline restores the firewall as it was before Darkpanel's first change",
	}}
}

// Uninstall applies the option rules (spec 2.9), which leave the rules of a
// host without UFW as they are, and then, for every value of rules and with or
// without UFW, finishes the Docker cleanups an earlier change left and removes
// what the Docker integration left: the block in the after files, its chains or
// UFW's line for the gate's mark, its change of UFW's default for routed
// traffic, the gate and the setting that keeps Docker on iptables. Each step is
// attempted whatever the earlier ones returned. It succeeds again on a host
// where it already ran: remove finds no Darkpanel rule left, baseline restores
// the same snapshot again, and the Docker integration has left nothing.
// keepData does not change it: rules are the host's firewall, not Darkpanel's
// data.
func (m module) Uninstall(ctx context.Context, env core.Env, _ bool, opts map[string]string) error {
	defer m.f.lockWrite()()
	v := opts["rules"]
	if v != rulesRemove && v != rulesKeep && v != rulesBaseline {
		return fmt.Errorf("firewall: uninstall option rules=%q is not remove, keep or baseline", v)
	}
	hasUFW, err := m.f.has(ufwPath)
	if err != nil {
		return fmt.Errorf("firewall: uninstall: %w", err)
	}
	// A gate that cannot be read is one to remove, which then says why it fails.
	gate, gateErr := m.f.hasGate(ctx, env)
	onNFT := m.f.dockerUsesNFT(ctx, env)
	err = errors.Join(
		m.f.finishCleanups(ctx, env),
		m.f.uninstallRules(ctx, env, v, hasUFW),
		m.f.uninstallDocker(ctx, env, hasUFW),
		m.f.uninstallRouted(ctx, env, hasUFW),
	)
	if gate || gateErr != nil {
		err = errors.Join(err, m.f.uninstallGate(ctx, env, onNFT, hasUFW))
	}
	return errors.Join(err, m.f.uninstallPin(ctx, env))
}

// has reports whether the program at path is on the host.
func (f fw) has(path string) (bool, error) {
	err := f.regular(path)
	var missing missingFile
	if errors.As(err, &missing) {
		return false, nil
	}
	return err == nil, err
}

// hasGate reports whether anything of the gate is on the host.
func (f fw) hasGate(ctx context.Context, env core.Env) (bool, error) {
	now, err := f.hostGate()
	if err != nil || now.file.Present || now.unit.Present || now.on {
		return err == nil, err
	}
	if ok, err := f.has("/usr/sbin/iptables"); !ok {
		return false, err
	}
	cur, err := f.d.readLoaded(ctx, env)
	return gateIsLoaded(cur.NFT), err
}

// dockerUsesNFT reports whether Docker's rules are in nftables, where UFW decides about
// published ports once the gate has gone. When that cannot be told they are not, because
// the report then says that the ports are open.
func (f fw) dockerUsesNFT(ctx context.Context, env core.Env) bool {
	cur, err := f.d.readLoaded(ctx, env)
	if err != nil {
		return false
	}
	st, err := f.dockerStored(ctx, env, cur)
	return err == nil && st.onNFT()
}

// uninstallRouted puts UFW's default for routed traffic back when the Docker
// integration had changed it and nobody has since. Without ufw's program only its
// files are left to change.
func (f fw) uninstallRouted(ctx context.Context, env core.Env, hasUFW bool) error {
	host, err := readDockerHost(ctx, env.DB)
	if err != nil || host.RoutedBefore == "" {
		return err
	}
	cfg, err := f.d.readConfig(f.d.root)
	if err != nil && hasUFW {
		return fmt.Errorf("firewall: uninstall: %w", err)
	}
	if err == nil && goesBack(cfg, host) {
		op, err := defaultOp("routed", "ACCEPT")
		if err != nil {
			return err
		}
		if hasUFW {
			err = ufw(ctx, env, op.Args)
		} else {
			err = f.editFiles(ctx, env, cfg, op.Args)
		}
		if err != nil {
			return fmt.Errorf("firewall: uninstall: %w", err)
		}
		env.Log.Info("firewall: the uninstall set UFW's default for routed traffic back to allow")
	}
	return routedOp("").apply(ctx, env)
}

// editFiles writes what a ufw command would write into the files of cfg.
func (f fw) editFiles(ctx context.Context, env core.Env, cfg fwstate.Config, args []string) error {
	next, err := f.edit(cfg, args)
	if err != nil {
		return err
	}
	for _, p := range slices.Sorted(maps.Keys(next.Files)) {
		if sameFile(next.Files[p], cfg.Files[p]) {
			continue
		}
		if err := env.Files.Restore(ctx, ID, next.Files[p]); err != nil {
			return fmt.Errorf("write %s: %w", p, err)
		}
	}
	return nil
}

// uninstallGate takes the gate away, but for its unit, which the uninstall removes
// with every other one of Darkpanel's, and says what that leaves of the published
// ports of a Docker that uses nftables (onNFT) or iptables.
func (f fw) uninstallGate(ctx context.Context, env core.Env, onNFT, hasUFW bool) error {
	cur, err := f.d.readLoaded(ctx, env)
	if err == nil {
		err = f.settleGate(ctx, env, nil, cur)
	}
	if err != nil {
		return fmt.Errorf("firewall: uninstall: remove %s: %w", gateName, err)
	}
	switch {
	case !onNFT:
		env.Log.Info("firewall: " + portsDockerOpens)
		return nil
	case routedPasses(cur):
		env.Log.Info("firewall: " + portsOpenAgain)
		return nil
	}
	text := portsUFWCloses
	if !hasUFW {
		text = portsClosedYet
	}
	open, partly, err := f.openAfterwards(fwstate.Config{}, cur, dockerState{})
	if err != nil {
		env.Log.Warn("firewall: cannot tell which published ports UFW's own rules open", "error", err)
		partly = true
	}
	env.Log.Info("firewall: " + fmt.Sprintf(text, butFor(open, partly)))
	return nil
}

// uninstallPin takes Darkpanel's line out of Docker's own file.
func (f fw) uninstallPin(ctx context.Context, env core.Env) error {
	if err := f.unpin(ctx, env); err != nil {
		return fmt.Errorf("firewall: uninstall: %w", err)
	}
	return nil
}

// uninstallRules applies the option rules with value v.
func (f fw) uninstallRules(ctx context.Context, env core.Env, v string, hasUFW bool) error {
	if v == rulesKeep {
		return nil
	}
	if !hasUFW {
		env.Log.Info("firewall: UFW is not installed; the uninstall leaves the firewall as it is")
		return nil
	}
	if v == rulesBaseline {
		return f.restoreBaseline(ctx, env)
	}
	return f.removeRules(ctx, env)
}

// uninstallDocker runs the owned-chain cleanup when the Docker integration
// left something on the host. It runs after the rules work, so a refusal for
// a foreign DOCKER-USER rule fails the uninstall only once the rules are
// done; the operator removes that rule and runs the uninstall again.
func (f fw) uninstallDocker(ctx context.Context, env core.Env, hasUFW bool) error {
	left, err := f.dockerLeft(ctx, env, hasUFW)
	if err != nil {
		return fmt.Errorf("firewall: uninstall: %w", err)
	}
	if !left {
		return nil
	}
	return f.cleanupChains(ctx, env, "uninstall", cleanupRefuse)
}

// dockerLeft reports whether the Docker integration left its block in an after
// file, a darkpanel-* or dp-b-* chain loaded or UFW's line for the gate's mark.
// Foreign DOCKER-USER rules alone do not count: the cleanup would refuse them on
// a host that never enabled the integration.
func (f fw) dockerLeft(ctx context.Context, env core.Env, hasUFW bool) (bool, error) {
	cfg, err := f.d.readConfig(f.d.root)
	switch {
	case err != nil && hasUFW:
		return false, err
	case err == nil:
		for _, p := range cleanupFiles {
			e := cfg.Files[p]
			if !e.Present {
				continue
			}
			// A malformed block counts as a block, so the cleanup reports it.
			if _, ok, err := dockerfw.BlockOf(e.Data); ok || err != nil {
				return true, nil
			}
		}
	}
	if ok, err := f.has("/usr/sbin/iptables"); !ok {
		return false, err
	}
	cur, err := f.d.readLoaded(ctx, env)
	if err != nil {
		return false, fmt.Errorf("read the loaded state: %w", err)
	}
	return blockChainsLeft(cur) || dockerfw.HasMarkLine(cur.V4, fwstate.V4) || dockerfw.HasMarkLine(cur.V6, fwstate.V6), nil
}

// removeRules deletes every Darkpanel rule, then reloads an active UFW. A
// tagged rule the model cannot express cannot be deleted by its arguments:
// it is left, and the uninstall fails naming it once the rest is done.
func (f fw) removeRules(ctx context.Context, env core.Env) error {
	cfg, err := f.d.readConfig(f.d.root)
	if err != nil {
		return fmt.Errorf("firewall: uninstall: %w", err)
	}
	deleted := 0
	var left []string
	for _, r := range model.Merge(cfg.Rules4, cfg.Rules6) {
		switch {
		case r.Origin != model.OriginDarkpanel:
			continue
		case r.Raw != "":
			env.Log.Warn("firewall: the uninstall leaves a Darkpanel rule it cannot express", "rule", r.ID, "tuple", r.Raw)
			left = append(left, r.ID)
			continue
		}
		if err := ufw(ctx, env, model.DeleteArgs(r)); err != nil {
			return fmt.Errorf("firewall: uninstall: delete rule %s: %w", r.ID, err)
		}
		env.Log.Info("firewall: the uninstall deleted a Darkpanel rule", "rule", ruleText(r))
		deleted++
	}
	if deleted > 0 && cfg.Enabled {
		if err := ufw(ctx, env, reloadArgs); err != nil {
			return err
		}
	}
	if len(left) > 0 {
		return fmt.Errorf("firewall: uninstall: Darkpanel rules %s cannot be written as ufw arguments, so they stay; delete them by number with ufw",
			strings.Join(left, ", "))
	}
	return nil
}

// restoreBaseline restores the baseline snapshot, the host's first, taken
// before Darkpanel's first change, after logging every manual rule the
// restore adds or removes. Without a baseline there is nothing to restore.
func (f fw) restoreBaseline(ctx context.Context, env core.Env) error {
	list, err := listSnapshots(ctx, env.DB, snapshotFilter{})
	if err != nil {
		return fmt.Errorf("firewall: uninstall: %w", err)
	}
	var id string
	for _, s := range list {
		if s.Baseline {
			id = s.ID
		}
	}
	if id == "" {
		env.Log.Info("firewall: no baseline snapshot; the uninstall leaves the firewall as it is")
		return nil
	}
	snap, err := getSnapshot(ctx, env.DB, id)
	if err != nil {
		return fmt.Errorf("firewall: uninstall: %w", err)
	}
	if snap.State.Live {
		snap.State.Image = nil
	}
	cfgB, err := f.snapshotConfig(snap)
	if err != nil {
		return fmt.Errorf("firewall: uninstall: %w", err)
	}
	cur, err := f.d.readConfig(f.d.root)
	if err != nil {
		return fmt.Errorf("firewall: uninstall: %w", err)
	}
	from, to := model.Merge(cur.Rules4, cur.Rules6), model.Merge(cfgB.Rules4, cfgB.Rules6)
	inFrom, inTo := ruleTexts(from), ruleTexts(to)
	for _, r := range from {
		if r.Origin == model.OriginManual && !inTo[ruleText(r)] {
			env.Log.Info("firewall: restoring the baseline removes the manual rule", "rule", ruleText(r))
		}
	}
	for _, r := range to {
		if r.Origin == model.OriginManual && !inFrom[ruleText(r)] {
			env.Log.Info("firewall: restoring the baseline adds the manual rule", "rule", ruleText(r))
		}
	}
	rep, err := restore(ctx, env, f.d, snap)
	if err != nil {
		return fmt.Errorf("firewall: uninstall: restore the baseline snapshot %s: %w", id, err)
	}
	logVanished(env, rep.Vanished)
	return nil
}
