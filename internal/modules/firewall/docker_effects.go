package firewall

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/netip"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/platform/netfilter"
)

// The resource nouns of the Docker integration's logical state: a stored
// setting ("docker" for the flag, "sources" for the settings), a stored
// container rule by its id, Darkpanel's Docker chains ("docker"), and the
// rules a live load of the Docker block leaves in them ("block").
const (
	nounSetting   = "firewall.setting"
	nounContainer = "firewall.container"
	nounChains    = "firewall.chains"
)

const (
	deResourceFlag    = nounSetting + ":docker"
	deResourceSources = nounSetting + ":sources"
	deResourceChains  = nounChains + ":docker"

	blockChainsResource = nounChains + ":block"
)

// dockerOp is one change to the Docker integration's state that
// runDockerEffect journals as an effect. After is the resource's State once
// apply has run; nil is the JSON null.
type dockerOp struct {
	Kind     core.EffectKind
	Resource string // one of firewall.setting, firewall.container:<rule id>, firewall.chains:docker, firewall.chains:block or one of the gate's
	After    any
	apply    func(ctx context.Context, env core.Env) error
}

// flagOp stores the integration flag, keeping the stored settings.
func flagOp(on bool) dockerOp {
	return dockerOp{Kind: core.EffectModify, Resource: deResourceFlag, After: on,
		apply: func(ctx context.Context, env core.Env) error {
			return deEditConfig(ctx, env, func(c *dockerConfig) { c.Enabled = on })
		}}
}

// sourcesOp stores the integration's settings, keeping the stored flag.
func sourcesOp(s dockerfw.Settings) dockerOp {
	s = deNormalized(s)
	return dockerOp{Kind: core.EffectModify, Resource: deResourceSources, After: s,
		apply: func(ctx context.Context, env core.Env) error {
			return deEditConfig(ctx, env, func(c *dockerConfig) { c.Settings = s })
		}}
}

// rowCreateOp inserts the container rule r.
func rowCreateOp(r dockerfw.ContainerRule) dockerOp {
	return dockerOp{Kind: core.EffectCreate, Resource: nounContainer + ":" + r.ID, After: r,
		apply: func(ctx context.Context, env core.Env) error {
			return env.DB.Write(ctx, func(tx *sql.Tx) error { return insertContainerRule(ctx, tx, r, env.Clock.Now()) })
		}}
}

// rowDeleteOp deletes the container rule r.
func rowDeleteOp(r dockerfw.ContainerRule) dockerOp {
	return dockerOp{Kind: core.EffectDelete, Resource: nounContainer + ":" + r.ID,
		apply: func(ctx context.Context, env core.Env) error {
			return env.DB.Write(ctx, func(tx *sql.Tx) error { return deleteContainerRule(ctx, tx, r.ID) })
		}}
}

// chainsOp leaves Darkpanel's Docker chains in state, "loaded" or "absent",
// by running apply.
func chainsOp(state string, apply func(ctx context.Context, env core.Env) error) dockerOp {
	return dockerOp{Kind: core.EffectModify, Resource: deResourceChains, After: state, apply: apply}
}

// deEditConfig rewrites the stored Docker configuration with edit applied,
// reading it inside the write transaction so no other write falls between.
func deEditConfig(ctx context.Context, env core.Env, edit func(c *dockerConfig)) error {
	return env.DB.Write(ctx, func(tx *sql.Tx) error {
		c, err := readDockerConfig(ctx, env.DB)
		if err != nil {
			return err
		}
		edit(&c)
		return writeDockerConfig(ctx, tx, c)
	})
}

// deNormalized returns s with nil lists made empty, so that settings stored
// as null and as [] are one State.
func deNormalized(s dockerfw.Settings) dockerfw.Settings {
	if s.PrivateSources == nil {
		s.PrivateSources = []netip.Prefix{}
	}
	if s.ForwardExemptions == nil {
		s.ForwardExemptions = []dockerfw.Exemption{}
	}
	return s
}

// dockerDoc returns the State of a Docker resource; these resources carry
// no Version. A container rule's identity may carry the "?" of a creation
// not yet made.
func dockerDoc(ctx context.Context, env core.Env, d deps, resource string) (json.RawMessage, error) {
	noun, ident, err := splitResource(resource)
	if err != nil {
		return nil, err
	}
	switch {
	case noun == nounGate:
		s, err := fw{d: d}.gateDoc(ctx, env, resource)
		if err != nil {
			return nil, fmt.Errorf("firewall: %s: %w", resource, err)
		}
		return mustJSON(s), nil
	case resource == deResourcePin:
		s, err := fw{d: d}.pinNow(ctx, env)
		if err != nil {
			return nil, fmt.Errorf("firewall: %s: %w", resource, err)
		}
		return mustJSON(s), nil
	case resource == deResourceRouted:
		h, err := readDockerHost(ctx, env.DB)
		if err != nil {
			return nil, fmt.Errorf("firewall: %s: %w", resource, err)
		}
		return mustJSON(h.RoutedBefore), nil
	case resource == deResourceFlag || resource == deResourceSources:
		c, err := readDockerConfig(ctx, env.DB)
		if err != nil {
			return nil, fmt.Errorf("firewall: %s: %w", resource, err)
		}
		if resource == deResourceFlag {
			return mustJSON(c.Enabled), nil
		}
		return mustJSON(deNormalized(c.Settings)), nil
	case noun == nounContainer:
		r, ok, err := containerRule(ctx, env.DB, ident)
		switch {
		case err != nil:
			return nil, fmt.Errorf("firewall: %s: %w", resource, err)
		case !ok:
			return json.RawMessage("null"), nil
		}
		return mustJSON(r), nil
	case resource == deResourceChains:
		st, err := d.readLoaded(ctx, env)
		if err != nil {
			return nil, fmt.Errorf("firewall: %s: %w", resource, err)
		}
		if deChainsLoaded(st.V4) || deChainsLoaded(st.V6) {
			return mustJSON("loaded"), nil
		}
		return mustJSON("absent"), nil
	case resource == blockChainsResource:
		st, err := d.readLoaded(ctx, env)
		if err != nil {
			return nil, fmt.Errorf("firewall: %s: %w", resource, err)
		}
		return mustJSON(blockChainsState(st)), nil
	}
	return nil, fmt.Errorf("firewall: effect resource %q is not a Docker resource", resource)
}

// deChainsLoaded reports whether rs declares a darkpanel-* or dp-b-* chain
// in any table, or holds UFW's line for the gate's mark; DOCKER-USER is Docker's
// own and does not count.
func deChainsLoaded(rs *netfilter.Ruleset) bool {
	if rs == nil {
		return false
	}
	if dockerfw.HasMarkLine(rs, fwstate.V4) || dockerfw.HasMarkLine(rs, fwstate.V6) {
		return true
	}
	for _, t := range rs.Tables {
		for _, c := range t.Chains {
			if c.Name != dockerfw.ChainDockerUser && dockerfw.Owned(c.Name) {
				return true
			}
		}
	}
	return false
}

// runDockerEffect makes op as a journaled effect (spec 1.2, 2.5), as runUfw
// does for a ufw vector: Before is the resource now, the effect is intended
// before apply runs and, from the observation after it, recorded made
// (State-equal to After), skipped (equal to Before, whatever apply
// returned) or left intended for the engine's settle with an error.
func runDockerEffect(ctx context.Context, env core.Env, d deps, op dockerOp) error {
	if op.apply == nil {
		return fmt.Errorf("firewall: %s: the op has nothing to apply", op.Resource)
	}
	before, err := dockerDoc(ctx, env, d, op.Resource)
	if err != nil {
		return err
	}
	absent := jsonEqual(before, json.RawMessage("null"))
	switch {
	case op.Kind == core.EffectCreate && !absent:
		return fmt.Errorf("firewall: %s exists already", op.Resource)
	case op.Kind == core.EffectDelete && absent:
		return fmt.Errorf("firewall: %s does not exist", op.Resource)
	}
	after := core.StateDoc{State: mustJSON(op.After)}
	e := core.Effect{Kind: op.Kind, Resource: op.Resource, Local: true, InverseLocal: true,
		Before: core.StateDoc{State: before}, After: &after}
	if op.Kind == core.EffectCreate {
		_, id, _ := splitResource(op.Resource)
		e.Resource, e.Recovery = nounContainer+":?"+id, &core.RecoveryID{Kind: "marker", Value: id}
	}
	if _, err := runJournaled(ctx, env, d, e, op.Resource, func() (core.CmdResult, error) {
		return core.CmdResult{}, op.apply(ctx, env)
	}); err != nil {
		return fmt.Errorf("firewall: %s: %w", op.Resource, err)
	}
	return nil
}

// deObserve is observe for a Docker resource: a container rule's creation
// matches the rule once it is stored, every other effect matches 1.
func deObserve(ctx context.Context, env core.Env, d deps, e core.Effect, noun, ident string) (core.Observation, error) {
	state, err := dockerDoc(ctx, env, d, e.Resource)
	if err != nil {
		return core.Observation{}, err
	}
	obs := core.Observation{Current: core.StateDoc{State: state}, Matches: 1, Exclusive: true}
	if noun == nounContainer && e.Kind == core.EffectCreate {
		if jsonEqual(state, json.RawMessage("null")) {
			obs.Matches = 0
		} else {
			obs.Resource = nounContainer + ":" + ident
		}
	}
	return obs, nil
}

// blockChainsState is the State of blockChainsResource: per loaded family,
// the rule keys of every Darkpanel chain of the filter table, and of UFW's chain
// the line for the gate's mark alone. DOCKER-USER is left out because another
// program may append to it after the apply, and a State that held its rule would
// make the effect a revert conflict; verify checks that chain after the apply.
// Keys, not rule text, compare a prediction with the kernel's save output, which
// normalizes what a block spells differently.
func blockChainsState(st fwstate.Loaded) map[fwstate.Family]map[string][]string {
	out := map[fwstate.Family]map[string][]string{}
	for _, fam := range preserveFamilies {
		rs := familyRules(st, fam)
		if rs == nil {
			continue
		}
		chains := map[string][]string{}
		if t := rs.Table("filter"); t != nil {
			for _, c := range t.Chains {
				if c.Name == dockerfw.ChainDockerUser || !dockerfw.Owned(c.Name) {
					continue
				}
				keys := make([]string, 0, len(c.Rules))
				for _, r := range c.Rules {
					keys = append(keys, netfilter.Key(r, fam == fwstate.V6))
				}
				chains[c.Name] = keys
			}
		}
		if dockerfw.HasMarkLine(rs, fam) {
			chain, key := dockerfw.MarkLine(fam)
			chains[chain] = []string{key}
		}
		out[fam] = chains
	}
	return out
}

// blockLoad is a load of the Docker block of cfg into a running firewall.
type blockLoad struct {
	before fwstate.Config // the configuration before the change, whose block may be loaded
	cfg    fwstate.Config
	// discard drops the foreign rules of DOCKER-USER, which otherwise stay where
	// Docker uses nftables. Elsewhere a change has refused them before.
	discard bool
}

// blockChainInputs returns the iptables-restore -n input of each family whose
// after file holds the Docker block that l loads and whose rules st has loaded.
// IPv6 also needs IPv6 to be on. A family without a block gets no input:
// firewall.docker.disable's cleanup removes its chains instead. Where the block is
// the line for the gate's mark, the line goes where a reload of UFW would put it.
func (f fw) blockChainInputs(l blockLoad, st fwstate.Loaded) (map[fwstate.Family][]byte, error) {
	inputs := map[fwstate.Family][]byte{}
	var reloaded *fwstate.Loaded
	for _, after := range statusAfterFiles {
		fam := after.family
		rs := familyRules(st, fam)
		if rs == nil || (fam == fwstate.V6 && !l.cfg.IPv6) {
			continue
		}
		block, ok, err := dockerfw.BlockOf(l.cfg.Files[after.path].Data)
		if err != nil {
			return nil, fmt.Errorf("firewall: read the Docker block of %s: %w", after.path, err)
		}
		if !ok {
			continue
		}
		if dockerfw.IsMarkBlock(block, fam) {
			if reloaded == nil {
				next, err := f.d.predict(l.cfg, st, fwstate.TransReload)
				if err != nil {
					return nil, fmt.Errorf("firewall: predict the loaded state of the configuration: %w", err)
				}
				reloaded = &next
			}
			user := cleanupUserChain(st, fam)
			var known []netfilter.Rule
			for _, cfg := range []fwstate.Config{l.before, l.cfg} {
				rules, _ := kfwBlockRules(cfg.Files[after.path].Data)
				known = append(known, rules...)
			}
			if l.discard && user != nil {
				known = user.Rules
			}
			block = dockerfw.MarkBlockAmong(familyRules(*reloaded, fam), user, known, fam)
		}
		inputs[fam] = dockerfw.ChainsInput(block, rs)
	}
	return inputs, nil
}

// predictBlockChains makes tg's prediction the loaded state after l has loaded
// over cur.
func (f fw) predictBlockChains(tg *target, l blockLoad, cur fwstate.Loaded) error {
	inputs, err := f.blockChainInputs(l, cur)
	if err != nil {
		return err
	}
	return applyBlockInputs(&tg.pred, inputs)
}

// marksIn reports whether the Docker block of cfg is the line for the gate's mark.
func marksIn(cfg fwstate.Config) bool {
	for _, after := range statusAfterFiles {
		if holdsMark(cfg.Files[after.path].Data, after.family) {
			return true
		}
	}
	return false
}

// holdsMark says that of the after file of one family.
func holdsMark(file []byte, family fwstate.Family) bool {
	block, ok, err := dockerfw.BlockOf(file)
	return err == nil && ok && dockerfw.IsMarkBlock(block, family)
}

// chainsStay reports whether st, the state after UFW has restarted with cfg, holds
// chains of the block for a Docker on iptables that nothing loads any more. UFW
// does not know them, so its restart leaves them there, and they would go on
// refusing traffic until the host starts again.
func chainsStay(cfg fwstate.Config, st fwstate.Loaded) bool {
	return marksIn(cfg) && blockChainsLeft(st)
}

// dropStayed removes such chains after the undo of a change. was is the
// configuration before it, whose block they are.
func (f fw) dropStayed(ctx context.Context, env core.Env, was fwstate.Config) error {
	cfg, err := f.d.readConfig(f.d.root)
	if err != nil {
		return fmt.Errorf("firewall: read the configured state after the undo: %w", err)
	}
	st, err := f.d.readLoaded(ctx, env)
	if err != nil {
		return fmt.Errorf("firewall: read the loaded state after the undo: %w", err)
	}
	if !cfg.Enabled || !chainsStay(cfg, st) {
		return nil
	}
	inputs, err := f.blockChainInputs(blockLoad{before: was, cfg: cfg}, st)
	if err != nil {
		return err
	}
	return runChainInputs(ctx, env, st.Variant, inputs)
}

// applyBlockInputs replaces each family of st that inputs names with the
// ruleset its input leaves.
func applyBlockInputs(st *fwstate.Loaded, inputs map[fwstate.Family][]byte) error {
	for _, fam := range preserveFamilies {
		input, ok := inputs[fam]
		if !ok {
			continue
		}
		rs := &st.V4
		if fam == fwstate.V6 {
			rs = &st.V6
		}
		next, err := dockerfw.ApplyChains(*rs, input)
		if err != nil {
			return fmt.Errorf("firewall: predict the %s Docker chains: %w", fam, err)
		}
		*rs = next
	}
	return nil
}

// loadChains makes the load l over the state loaded now, as an effect when nothing
// but its inverse would take it back. Beside a restart of UFW it is none: the undo
// restarts UFW from the files as they were, which say all that was loaded.
func (f fw) loadChains(ctx context.Context, env core.Env, l blockLoad, journaled bool) error {
	st, err := f.d.readLoaded(ctx, env)
	if err != nil {
		return fmt.Errorf("firewall: %s: %w", blockChainsResource, err)
	}
	inputs, err := f.blockChainInputs(l, st)
	if err != nil {
		return err
	}
	switch {
	case len(inputs) == 0:
		return nil
	case !journaled:
		return runChainInputs(ctx, env, st.Variant, inputs)
	}
	return loadBlockChains(ctx, env, f.d, st, inputs)
}

// loadBlockChains runs each family's input through iptables-restore -n,
// IPv4 first, as one journaled effect on blockChainsResource.
func loadBlockChains(ctx context.Context, env core.Env, d deps, st fwstate.Loaded, inputs map[fwstate.Family][]byte) error {
	after := st
	if err := applyBlockInputs(&after, inputs); err != nil {
		return err
	}
	return runDockerEffect(ctx, env, d, dockerOp{
		Kind:     core.EffectModify,
		Resource: blockChainsResource,
		After:    blockChainsState(after),
		apply:    func(ctx context.Context, env core.Env) error { return runChainInputs(ctx, env, st.Variant, inputs) },
	})
}

func runChainInputs(ctx context.Context, env core.Env, variant string, inputs map[fwstate.Family][]byte) error {
	for _, fam := range preserveFamilies {
		input, ok := inputs[fam]
		if !ok {
			continue
		}
		cmd := core.Cmd{Path: restoreProgram(fam, variant), Args: []string{"-n"}, Stdin: input}
		res, err := env.Exec.Run(ctx, cmd)
		if err != nil || res.ExitCode != 0 {
			return fmt.Errorf("firewall: load the %s Docker chains: %w", fam, runFailure(cmd, res, err))
		}
	}
	return nil
}
