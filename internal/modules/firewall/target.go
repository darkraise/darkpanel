package firewall

import (
	"bytes"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/platform/netfilter"
)

// change is what one mutating action asks of UFW, computed from its input
// and the configured state.
type change struct {
	ops        []ufwOp                  // rule, default and logging commands, in order
	enable     *bool                    // the UFW state the action sets; nil keeps it
	restore    *snapshot                // a snapshot whose files, UFW state and sysctl values the action brings back
	repair     bool                     // from the actual loaded state to the target (spec 2.3, the repair path)
	liveRepair bool                     // a repair whose differences all lie in Darkpanel's chains, loaded without a UFW restart
	files      map[string][]byte        // whole after.rules / after6.rules contents to write before the ufw commands
	flag       *bool                    // the Docker integration flag to store; nil keeps it
	sources    *dockerfw.Settings       // settings to store; nil keeps them
	rowsAdd    []dockerfw.ContainerRule // container rules to insert
	rowsDel    []string                 // container rule ids to delete
	cleanup    bool                     // run the owned-chain cleanup before the transition commands
	reload     bool                     // the Docker block's files changed, so its chains load, live or by UFW's restart
	notes      []core.DiffLine          // extra plan lines a builder adds
	held       []core.DiffLine          // what the plan says of the rules added: those a manual rule already holds, and those a rule before them defeats
	added      []string                 // ids of the rules added, for which the plan looks at the published ports
	// discardForeign is true only for a change that discards the foreign
	// DOCKER-USER rules on purpose (firewall.docker.repair with
	// DiscardForeign and Manual both set); prepare then skips
	// dockerUserInUse.
	discardForeign bool
	pin            *pinWish    // what becomes of the setting that keeps Docker on iptables; nil leaves it
	pinOnly        bool        // the change is that setting alone
	gate           *gateChange // what becomes of Darkpanel's nftables table for Docker; nil leaves it
	gateOnly       bool        // the change is that table alone
	routedBefore   *string     // the note of what UFW's default for routed traffic was before the integration changed it; nil leaves it
	forwarded      *forwarded  // set when Darkpanel itself turns that default to deny: the traffic that may stop with it
}

// apart reports whether c leaves UFW alone, so that nothing of UFW counts for it:
// neither that the host is out of sync or unsupported, nor a foreign rule.
func (c change) apart() bool { return c.pinOnly || c.gateOnly }

// load is the load of c's Docker block over a host with the configuration before,
// which c has brought to cfg.
func (c change) load(before, cfg fwstate.Config) blockLoad {
	return blockLoad{before: before, cfg: cfg, discard: c.discardForeign}
}

// target is where a change ends.
type target struct {
	cfgN  fwstate.Config     // after the change's own commands (a restore: the snapshot's configuration)
	final fwstate.Config     // after the transition commands too
	tr    fwstate.Transition // the transition the change causes
	cmds  [][]string         // the transition commands Apply runs after the change's own, in order
	pred  fwstate.Loaded     // the loaded state it predicts, with the sysctl values
}

// The transition commands.
var (
	enableArgs  = []string{"--force", "enable"}
	disableArgs = []string{"disable"}
	reloadArgs  = []string{"reload"}
)

// predictTarget predicts change c from the configuration cfg0 and the loaded
// state cur (spec 2.3), in the order in which Apply makes it: a restore's
// configuration, the after files, then the edit of each command; then the IPv6
// refusal and the prediction of the transition use the configuration from
// before the transition's own command, whose edit gives the final
// configuration. The transition follows UFW's state before and after: a start,
// a stop, a live apply when only ufw commands change a running UFW that stays
// active (UFW loads its user rules itself, without the stop of a reload that
// leaves the built-in policies at ACCEPT; a "default" command restarts UFW
// itself, with the files as they are by then, so it predicts a reload that
// Darkpanel does not run), the same live apply with the Docker block's chains
// loaded when its files change a running UFW, a reload when a restore or a
// repair changes an active UFW, or none. After "ufw --force enable", Apply also
// reloads when UFW never started or its user rules files are not as it writes
// them (a start loads the package's template files and rewrites them only
// afterwards), and when UFW's chains are loaded already (ufw-init then loads
// nothing). The sysctl values are the prediction
// of UFW's sysctl file for the transition, with a restore's values over them
// for every key that still exists.
//
// The after files a change writes replace the configured ones, also over a
// restore's configuration. Writing them changes nothing loaded until their
// chains load, so only reload, never files alone, makes a change to an active
// UFW load them. The owned-chain cleanup runs before the transition commands,
// so every prediction starts from the loaded state without Darkpanel's chains,
// which a reload alone leaves loaded. The gate is in the prediction as its text
// says, in both of Docker's strategies.
func (f fw) predictTarget(cfg0 fwstate.Config, cur fwstate.Loaded, c change) (target, error) {
	tg := target{cfgN: cfg0}
	want := cfg0.Enabled
	var restored map[string]string
	if c.restore != nil {
		cfgS, err := f.snapshotConfig(*c.restore)
		if err != nil {
			return target{}, err
		}
		tg.cfgN, want, restored = cfgS, c.restore.State.Enabled, c.restore.State.Sysctl
	}
	if len(c.files) > 0 {
		cfgF, err := overlayBlockFiles(tg.cfgN, c.files)
		if err != nil {
			return target{}, err
		}
		tg.cfgN = cfgF
	}
	if len(c.ops) > 0 {
		next, err := f.d.edit(tg.cfgN, vectors(c.ops)...)
		if err != nil {
			what := "the ufw commands"
			if len(c.ops) == 1 {
				what = "ufw " + strings.Join(c.ops[0].Args, " ")
			}
			return target{}, errcode.New(errcode.InvalidInput, fmt.Sprintf("Darkpanel cannot predict %s: %v", what, err))
		}
		tg.cfgN = next
	}
	if c.enable != nil {
		want = *c.enable
	}
	var err error
	if c.cleanup {
		if cur, err = predictChainCleanup(cfg0, cur); err != nil {
			return target{}, err
		}
	}
	sysctlTr := fwstate.TransNone
	switch running := ufwRunning(cur); {
	case want && !cfg0.Enabled:
		tg.tr, sysctlTr = fwstate.TransEnable, fwstate.TransEnable
		err = f.start(&tg, cur, running)
	case !want && (cfg0.Enabled || (c.repair && running)):
		tg.tr, sysctlTr = fwstate.TransDisable, fwstate.TransDisable
		err = f.transition(&tg, cur, fwstate.TransDisable, disableArgs)
	case want && cfg0.Enabled && running && (len(c.ops) > 0 || c.reload) && c.restore == nil && (!c.repair || c.liveRepair):
		tr := fwstate.TransLive
		if hasDefaultOp(c) {
			tr = fwstate.TransReload
		}
		tg.tr, sysctlTr = tr, tr
		err = f.selfTransition(&tg, cur, tr)
		if err == nil && c.reload && tr == fwstate.TransLive {
			err = f.predictBlockChains(&tg, c.load(cfg0, tg.cfgN), cur)
		}
	case want && (len(c.ops) > 0 || c.restore != nil || c.repair || c.reload):
		tg.tr, sysctlTr = fwstate.TransReload, fwstate.TransReload
		err = f.transition(&tg, cur, fwstate.TransReload, reloadArgs)
	default:
		tg.tr, tg.final = fwstate.TransNone, tg.cfgN
		tg.pred, err = f.d.predict(tg.cfgN, cur, fwstate.TransNone)
	}
	if err == nil && (tg.tr == fwstate.TransReload || tg.tr == fwstate.TransEnable) && chainsStay(tg.cfgN, tg.pred) {
		err = f.predictBlockChains(&tg, c.load(cfg0, tg.cfgN), tg.pred)
	}
	if err != nil {
		return target{}, err
	}
	if c.gate != nil {
		tg.pred.NFT = withGateText(cur.NFT, c.gate.text)
	}
	sysctl, err := f.d.sysctl(tg.final, cur.Sysctl, sysctlTr)
	if err != nil {
		return target{}, err
	}
	tg.pred.Sysctl = maps.Clone(sysctl)
	for k, v := range restored {
		if _, ok := tg.pred.Sysctl[k]; ok {
			tg.pred.Sysctl[k] = v
		}
	}
	return tg, nil
}

// transition predicts a reload or a stop: the IPv6 refusal, the predicted
// loaded state from the configuration before the command, and the command's
// edit.
func (f fw) transition(tg *target, cur fwstate.Loaded, tr fwstate.Transition, args []string) error {
	if err := f.ipv6Refusal(tg.cfgN, cur, tr); err != nil {
		return err
	}
	pred, err := f.d.predict(tg.cfgN, cur, tr)
	if err != nil {
		return fmt.Errorf("firewall: predict ufw %s: %w", strings.Join(args, " "), err)
	}
	final, err := f.edit(tg.cfgN, args)
	if err != nil {
		return err
	}
	tg.pred, tg.final, tg.cmds = pred, final, append(tg.cmds, args)
	return nil
}

// selfTransition predicts a transition that no Darkpanel command runs: UFW
// applying its own rule and logging commands live, or the restart that
// "ufw default" makes itself on an active UFW. It adds no command.
func (f fw) selfTransition(tg *target, cur fwstate.Loaded, tr fwstate.Transition) error {
	if err := f.ipv6Refusal(tg.cfgN, cur, tr); err != nil {
		return err
	}
	pred, err := f.d.predict(tg.cfgN, cur, tr)
	if err != nil {
		return fmt.Errorf("firewall: predict UFW's own %s transition: %w", tr, err)
	}
	tg.pred, tg.final = pred, tg.cfgN
	return nil
}

// vectors are the argument vectors of ops.
func vectors(ops []ufwOp) [][]string {
	out := make([][]string, len(ops))
	for i, op := range ops {
		out[i] = op.Args
	}
	return out
}

// hasDefaultOp reports whether some command of c is "ufw default …".
func hasDefaultOp(c change) bool {
	return slices.ContainsFunc(c.ops, func(op ufwOp) bool {
		return len(op.Args) > 0 && op.Args[0] == "default"
	})
}

// start predicts "ufw --force enable" and the reload that may follow it.
func (f fw) start(tg *target, cur fwstate.Loaded, running bool) error {
	enabled, err := f.edit(tg.cfgN, enableArgs)
	if err != nil {
		return err
	}
	if running {
		cfgN := tg.cfgN
		tg.cfgN = enabled
		err := f.transition(tg, cur, fwstate.TransReload, reloadArgs)
		tg.cfgN, tg.cmds = cfgN, append([][]string{enableArgs}, tg.cmds...)
		return err
	}
	if err := f.ipv6Refusal(tg.cfgN, cur, fwstate.TransEnable); err != nil {
		return err
	}
	pred, err := f.d.predict(tg.cfgN, cur, fwstate.TransEnable)
	if err != nil {
		return fmt.Errorf("firewall: predict ufw --force enable: %w", err)
	}
	tg.pred, tg.final, tg.cmds = pred, enabled, [][]string{enableArgs}
	if !ufwNeverStarted(cur) && !rewritesUserRules(tg.cfgN, enabled) {
		return nil
	}
	if tg.pred, err = f.d.predict(enabled, pred, fwstate.TransReload); err != nil {
		return fmt.Errorf("firewall: predict ufw reload: %w", err)
	}
	if tg.final, err = f.edit(enabled, reloadArgs); err != nil {
		return err
	}
	tg.cmds = append(tg.cmds, reloadArgs)
	return nil
}

// rewritesUserRules reports whether the start that leads from cfg to enabled
// writes another user rules file than the one it has loaded before: the package's
// template, which a revert of the first enable puts back while UFW's chains stay.
func rewritesUserRules(cfg, enabled fwstate.Config) bool {
	return slices.ContainsFunc([]string{"/etc/ufw/user.rules", "/etc/ufw/user6.rules"}, func(p string) bool {
		return !bytes.Equal(cfg.Files[p].Data, enabled.Files[p].Data)
	})
}

// edit predicts what ufw commands make of the configuration.
func (f fw) edit(cfg fwstate.Config, vectors ...[]string) (fwstate.Config, error) {
	next, err := f.d.edit(cfg, vectors...)
	if err != nil {
		what := "the ufw commands"
		if len(vectors) == 1 {
			what = "ufw " + strings.Join(vectors[0], " ")
		}
		return fwstate.Config{}, fmt.Errorf("firewall: predict %s: %w", what, err)
	}
	return next, nil
}

// overlayBlockFiles returns cfg with the after files a Docker change writes
// in place of the configured ones, each keeping its mode and owner as
// predict.Edit's own writes do. cfg itself is left unchanged.
func overlayBlockFiles(cfg fwstate.Config, files map[string][]byte) (fwstate.Config, error) {
	out := cfg
	out.Files = maps.Clone(cfg.Files)
	for _, p := range slices.Sorted(maps.Keys(files)) {
		if p != "/etc/ufw/after.rules" && p != "/etc/ufw/after6.rules" {
			return fwstate.Config{}, fmt.Errorf("firewall: %s is not a file a Docker change writes", p)
		}
		e, ok := out.Files[p]
		if !ok || !e.Present {
			return fwstate.Config{}, fmt.Errorf("firewall: %s is missing", p)
		}
		e.Data = files[p]
		out.Files[p] = e
	}
	return out, nil
}

// predictChainCleanup predicts the owned-chain cleanup on cur, whose files are
// cfg's: in each family's filter table every darkpanel-* and dp-b-* chain is gone
// and DOCKER-USER holds only -j RETURN, declared when it was not loaded, as the
// cleanup's restore input declares it. Where Docker uses nftables, foreign rules
// stay in DOCKER-USER and UFW's line for the gate's mark goes. Nothing cur holds
// is modified.
func predictChainCleanup(cfg fwstate.Config, cur fwstate.Loaded) (fwstate.Loaded, error) {
	if dockerOnNFT(cur) {
		inputs := map[fwstate.Family][]byte{}
		users := map[fwstate.Family][]byte{}
		for i, fam := range preserveFamilies {
			rs := familyRules(cur, fam)
			left := len(cleanupOwned(rs)) > 0
			if left || dockerfw.HasMarkLine(rs, fam) {
				inputs[fam] = dockerfw.CleanupInput(rs)
			}
			if left {
				known, _ := kfwBlockRules(cfg.Files[cleanupFiles[i]].Data)
				users[fam] = dockerfw.DockerUserInput(nil, dockerfw.LayoutOf(cleanupUserChain(cur, fam), known, fam))
			}
		}
		err := applyBlockInputs(&cur, inputs)
		if err == nil {
			err = applyBlockInputs(&cur, users)
		}
		return cur, err
	}
	parsed, err := netfilter.ParseRestore(strings.NewReader("*filter\n:DOCKER-USER - [0:0]\n-A DOCKER-USER -j RETURN\nCOMMIT\n"))
	if err != nil {
		panic(fmt.Sprintf("firewall: parse the cleanup's DOCKER-USER rule: %v", err))
	}
	ret := chainOf(parsed, "filter", "DOCKER-USER").Rules[0]
	clean := func(rs *netfilter.Ruleset) *netfilter.Ruleset {
		if rs == nil || rs.Table("filter") == nil {
			return rs
		}
		out := *rs
		out.Tables = slices.Clone(rs.Tables)
		filter := out.Table("filter")
		chains := make([]netfilter.Chain, 0, len(filter.Chains)+1)
		declared := false
		for _, c := range filter.Chains {
			switch {
			case strings.HasPrefix(c.Name, "darkpanel-"), strings.HasPrefix(c.Name, "dp-b-"):
				continue
			case c.Name == "DOCKER-USER":
				c.Rules, declared = []netfilter.Rule{ret}, true
			}
			chains = append(chains, c)
		}
		if !declared {
			chains = append(chains, netfilter.Chain{Name: "DOCKER-USER", Rules: []netfilter.Rule{ret}})
		}
		filter.Chains = chains
		return &out
	}
	cur.V4, cur.V6 = clean(cur.V4), clean(cur.V6)
	return cur, nil
}

// snapshotConfig reads a snapshot's configuration: its files, written
// under a temporary root, read as the host's are.
func (f fw) snapshotConfig(s snapshot) (fwstate.Config, error) {
	root, err := os.MkdirTemp("", "dp-fw-snapshot")
	if err != nil {
		return fwstate.Config{}, fmt.Errorf("firewall: snapshot %s: %w", s.ID, err)
	}
	defer func() { _ = os.RemoveAll(root) }()
	for _, e := range s.Entries {
		if e.Path != ufwSysctlFile && !slices.Contains(fwstate.StateFiles, e.Path) {
			return fwstate.Config{}, fmt.Errorf("firewall: snapshot %s holds %q, which is not a UFW state file", s.ID, e.Path)
		}
		if !e.Present {
			continue
		}
		full := filepath.Join(root, e.Path)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			return fwstate.Config{}, fmt.Errorf("firewall: snapshot %s: %w", s.ID, err)
		}
		if err := os.WriteFile(full, e.Data, 0o600); err != nil {
			return fwstate.Config{}, fmt.Errorf("firewall: snapshot %s: %w", s.ID, err)
		}
	}
	cfg, err := f.d.readConfig(root)
	if err != nil {
		return fwstate.Config{}, fmt.Errorf("firewall: snapshot %s: %w", s.ID, err)
	}
	cfg.Files = maps.Clone(cfg.Files)
	for _, e := range s.Entries {
		cfg.Files[e.Path] = e
	}
	return cfg, nil
}
