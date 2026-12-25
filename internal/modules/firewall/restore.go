package firewall

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/firewall/conf"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/modules/firewall/predict"
	"github.com/darkraise/darkpanel/internal/platform/netfilter"
)

// restoreReport is what a restore did besides restoring.
type restoreReport struct {
	Transition fwstate.Transition
	Vanished   []string   // sysctl keys not written back because they are not live: an interface that has gone, or a protocol the host booted without (spec 2.1)
	Excluded   []chainRef // before-image chains left as they are (spec 2.3)
	// Interleaved is the original order of foreign DOCKER-USER rules that
	// sat between the block's lines and were re-inserted before its first
	// line.
	Interleaved []string
}

// chooseTransition is the UFW transition that takes UFW from its current
// enabled state to the snapshot's (spec 2.5). "ufw reload" on an inactive
// UFW only prints that it skips, so the transition is chosen, never
// assumed.
func chooseTransition(snapEnabled, curEnabled bool) fwstate.Transition {
	switch {
	case snapEnabled && curEnabled:
		return fwstate.TransReload
	case snapEnabled:
		return fwstate.TransEnable
	case curEnabled:
		return fwstate.TransDisable
	}
	return fwstate.TransNone
}

// activeNow reports whether UFW is active, for choosing the transition of a
// restore that has no record yet. The configuration says so, unless a
// record of another snapshot's restore is still there: that restore was cut
// off, its files may be half written while UFW still runs as before, and
// the new restore replaces its record, which held the transition. Then the
// loaded chains say. A record or chains it cannot read are an error, never
// the configuration's word, because the caller records the transition it
// chooses and a retry reuses it.
func activeNow(ctx context.Context, env core.Env, d deps, cur fwstate.Config) (bool, error) {
	_, other, err := pendingRestore(ctx, env.DB)
	if err != nil {
		return false, err
	}
	if !other {
		return cur.Enabled, nil
	}
	st, err := d.readLoaded(ctx, env)
	if err != nil {
		return false, fmt.Errorf("firewall: restore: %w", err)
	}
	return ufwRunning(st), nil
}

// transitionArgs is the ufw vector of a transition; nil for none.
func transitionArgs(tr fwstate.Transition) []string {
	switch tr {
	case fwstate.TransReload:
		return []string{"reload"}
	case fwstate.TransEnable:
		return enableOp(true).Args
	case fwstate.TransDisable:
		return enableOp(false).Args
	}
	return nil
}

// restoreKeep selects the chains a restore verifies against the
// prediction: UFW's and Darkpanel's chains, and the filter table's built-in
// chains, which hold UFW's jumps and policies.
func restoreKeep(_ fwstate.Family, table, chain string) bool {
	return firewallChain(chain) || (table == "filter" && slices.Contains(builtinChains, chain))
}

// restore restores snapshot snap whole (spec 2.5). It records the restore
// with its UFW transition before the first write, chosen from the
// snapshot's ENABLED and the current one (when the current configuration
// cannot be read, an explicit enable or disable), so that a restore cut off
// by a crash, run again, finishes the same way. Then it writes every file
// with FileWriter.Restore and runs the transition, or, for a repair
// snapshot, loads its loaded-state before-image with *-restore -n instead
// (spec 2.3); writes the sysctl values back (spec 2.1); verifies ENABLED and
// the files, the loaded chains against d.predict of the restored
// configuration (or the before-image) and every sysctl value; and clears
// the record. Built-in chains the before-image had to leave as they are
// make it fail after the rest is restored and verified.
//
// Stopping UFW leaves the FORWARD policy at ACCEPT. The restore of a change sets it
// back to the DROP that Docker, for one, had set before.
//
// The gate of the snapshot is loaded before all that, and one the snapshot does
// not have goes after it, so that no port opens in between. A gate that does not
// load fails the restore only at its end: UFW's part may be what lets the admin in
// again.
func restore(ctx context.Context, env core.Env, d deps, snap snapshot) (restoreReport, error) {
	return restoreOver(ctx, env, d, snap, nil)
}

// restoreOver is restore for the connectivity exception when emergency is
// not nil: the record of what the restore overwrites is kept with the
// restore record, from before the first write, so that finishing a cut-off
// restore still ends as an override. The record is written together with
// the snapshot's Docker flag, settings and container rules (spec 2.5).
func restoreOver(ctx context.Context, env core.Env, d deps, snap snapshot, emergency json.RawMessage) (restoreReport, error) {
	var rep restoreReport
	rec, recorded, err := restoreRecordOf(ctx, env.DB, snap.ID)
	if err != nil {
		return rep, err
	}
	now := env.Clock.Now()
	tr := rec.Transition
	switch {
	case recorded && emergency != nil:
		if err := markEmergency(ctx, env.DB, snap.ID, emergency); err != nil {
			return rep, err
		}
		if err := writeDockerState(ctx, env.DB, snap, now); err != nil {
			return rep, err
		}
	case recorded:
		if err := writeDockerState(ctx, env.DB, snap, now); err != nil {
			return rep, err
		}
	default:
		if tr, err = restoreTransition(ctx, env, d, snap); err != nil {
			return rep, err
		}
		logical := func(tx *sql.Tx) error { return restoreDockerState(ctx, tx, snap, now) }
		if err := beginRestoreWith(ctx, env.DB, snap.ID, restoreRecord{Transition: tr, Emergency: emergency}, now, logical); err != nil {
			return rep, err
		}
	}
	rep.Transition = tr
	f := fw{d: d}
	owner := "restore:" + snap.ID
	rep.Interleaved = f.finishRecordedLogged(ctx, env, owner)
	// A failed revert of the change leaves the foreign rules its body
	// flushed under its own owner; the restore that follows, the emergency
	// one, loads them with its own.
	held, err := f.adoptRevertRecord(ctx, env, owner)
	if err != nil {
		return rep, err
	}
	before, err := d.readLoaded(ctx, env)
	if err != nil {
		return rep, fmt.Errorf("firewall: restore: %w", err)
	}
	if recorded && tr == fwstate.TransEnable && ufwRunning(before) {
		// The attempt that was cut off has started UFW, and a second start would
		// load nothing.
		tr = fwstate.TransReload
	}
	if snap.State.Image == nil {
		cfgS, err := snapshotStart(snap)
		if err != nil {
			return rep, err
		}
		// An IPV6=no start replaces the whole IPv6 filter table, which no
		// snapshot can rebuild (spec 2.3); not even the connectivity
		// exception overrides this refusal. It is decided before the first
		// write, so a refused restore leaves no IPV6=no on disk for the next
		// reload or boot to start from.
		if err := predict.IPv6Refusal(cfgS, before, tr); err != nil {
			return rep, err
		}
	}
	gate := snap.State.Gate
	var gateErr error
	if gate != nil && gate.File != nil {
		if gateErr = f.settleGate(ctx, env, gate, before); gateErr != nil {
			env.Log.Warn("firewall: the restore goes on without Darkpanel's table for Docker", "snapshot", snap.ID, "error", gateErr)
		}
	}
	// A restore is how a configuration that no longer reads is repaired, so
	// it goes on without the block on disk. Only the snapshot's block then
	// counts as Darkpanel's, which keeps every other DOCKER-USER line,
	// never fewer.
	var onDisk map[string]core.RestoreEntry
	if cur, err := d.readConfig(d.root); err == nil {
		onDisk = cur.Files
	} else {
		env.Log.Warn("firewall: the restore cannot read the block on disk; DOCKER-USER lines outside the snapshot's block are kept as foreign rules",
			"snapshot", snap.ID, "error", err)
	}
	restored := map[string]core.RestoreEntry{}
	for _, e := range snap.Entries {
		if e.Present {
			restored[e.Path] = snap.withBlock(e)
		}
	}
	known, err := knownBlocks(ctx, env)
	if err != nil {
		return rep, err
	}
	cfgS, startErr := snapshotStart(snap)
	kp := kfwPlanOf(onDisk, restored, known, snap.loadsBlock(), startErr == nil && cfgS.IPv6, true, before)
	// A declaration of DOCKER-USER flushes the chain, and with no block loaded
	// afterwards nothing would load its foreign rules back.
	if snap.State.Live && !kp.loads {
		snap.State.Image = imageWithoutDockerUser(snap.State.Image)
	}
	kp.dropNextWithoutChains(snap.State.Image)
	if kp.cleanup {
		// The cleanup learns which DOCKER-USER rules are the block's from the
		// after files on disk. Run after the snapshot's block-free files are
		// written, it would keep the block's own lines as foreign rules and
		// reload jumps to the chains it has just deleted; run first, it also
		// leaves the snapshot's files, block or not, to the restore itself.
		// A revert settles only the effects it read before it began, so an
		// effect journaled here would stay made and leave the change needing
		// repair.
		cleanOwner := env.ChangeID
		if cleanOwner == "" {
			cleanOwner = "uninstall"
		}
		if d.cleanChains == nil {
			return rep, errors.New("firewall: restore: the loaded Docker chains need a cleanup, and none is configured")
		}
		clean := env
		clean.Effects = nil
		if err := d.cleanChains(ctx, clean, cleanOwner); err != nil {
			return rep, err
		}
		if before, err = d.readLoaded(ctx, env); err != nil {
			return rep, fmt.Errorf("firewall: restore: %w", err)
		}
	}
	for _, e := range snap.Entries {
		if err := env.Files.Restore(ctx, ID, e); err != nil {
			return rep, fmt.Errorf("firewall: restore %s: %w", e.Path, err)
		}
	}
	var plan imagePlan
	transition := func() error {
		if img := snap.State.Image; img != nil {
			var err error
			plan, err = loadImage(ctx, env, img, before)
			rep.Excluded = plan.Excluded
			return err
		}
		// The start of UFW does not bring back a block that its files did not have.
		if kp.loads && (!snap.State.Enabled || tr == fwstate.TransEnable && len(snap.State.LeftBlock) > 0) {
			if err := f.settleKeptBlock(ctx, env, snap); err != nil {
				return err
			}
			if before, err = d.readLoaded(ctx, env); err != nil {
				return fmt.Errorf("firewall: restore: %w", err)
			}
		}
		if args := transitionArgs(tr); args != nil {
			if res, err := env.Exec.Run(ctx, core.Cmd{Path: ufwPath, Args: args}); err != nil || res.ExitCode != 0 {
				return ufwFailure(args, res, err)
			}
		}
		return nil
	}
	if kp.keep || held {
		interleaved, err := f.keepForeign(ctx, env, owner, kp.known, kp.next, transition)
		if err != nil {
			return rep, err
		}
		if interleaved {
			rep.Interleaved = kp.order()
		}
	} else if err := transition(); err != nil {
		return rep, err
	}
	after, err := d.readLoaded(ctx, env)
	if err != nil {
		return rep, fmt.Errorf("firewall: restore: %w", err)
	}
	if rep.Vanished, err = writeBackSysctl(ctx, env, snap.State.Sysctl, after.Sysctl); err != nil {
		return rep, err
	}
	verified := snap
	verified.State.Image = kp.withoutImage(snap.State.Image)
	if err := verifyRestore(d, verified, tr, kp.without(before), kp.without(after), plan); err != nil {
		return rep, err
	}
	if env.ChangeID != "" && tr == fwstate.TransDisable {
		if err := putForwardDrop(ctx, env, snap.State.ForwardDrop, after); err != nil {
			return rep, err
		}
	}
	if gate == nil || gate.File == nil {
		gateErr = f.undoGate(ctx, env, snap, after, emergency != nil || rec.Emergency != nil)
	}
	if gateErr != nil {
		return rep, fmt.Errorf("firewall: restore Darkpanel's table for Docker: %w", gateErr)
	}
	if err := f.restorePin(ctx, env, snap); err != nil {
		return rep, err
	}
	if err := endRestore(ctx, env.DB, snap.ID); err != nil {
		return rep, err
	}
	if len(rep.Excluded) > 0 {
		if !snap.State.Live || !foreignDriftOnly(snap.State.Image, rep.Excluded, after) {
			return rep, excludedError(rep.Excluded)
		}
		env.Log.Warn("firewall: the restore left built-in chains as they are: another program changed their rules",
			"snapshot", snap.ID, "chains", joinRefs(rep.Excluded))
	}
	return rep, nil
}

// forwardDrops lists the families whose FORWARD policy is DROP in st.
func forwardDrops(st fwstate.Loaded) []fwstate.Family {
	var out []fwstate.Family
	for _, fam := range preserveFamilies {
		if c := chainOf(familyRules(st, fam), "filter", "FORWARD"); c != nil && c.Policy == "DROP" {
			out = append(out, fam)
		}
	}
	return out
}

// putForwardDrop sets the FORWARD policy of fams to DROP in the loaded state st.
func putForwardDrop(ctx context.Context, env core.Env, fams []fwstate.Family, st fwstate.Loaded) error {
	for _, fam := range fams {
		if familyRules(st, fam) == nil {
			continue
		}
		cmd := core.Cmd{Path: restoreProgram(fam, st.Variant), Args: []string{"-n"}, Stdin: []byte("*filter\n:FORWARD DROP [0:0]\nCOMMIT\n")}
		if res, err := env.Exec.Run(ctx, cmd); err != nil || res.ExitCode != 0 {
			return fmt.Errorf("firewall: restore the %s FORWARD policy: %w", fam, runFailure(cmd, res, err))
		}
	}
	return nil
}

// restorePin undoes what the change did to the setting that keeps Docker on
// iptables. A restore that undoes no change, or one that left the setting alone,
// leaves it alone too.
func (f fw) restorePin(ctx context.Context, env core.Env, snap snapshot) error {
	if env.Effects == nil {
		return nil
	}
	effects, err := env.Effects.List(ctx)
	if err != nil {
		return fmt.Errorf("firewall: restore: read the change's effects: %w", err)
	}
	if pin, _ := splitEffects(effects, isPin); len(pin) == 0 {
		return nil
	}
	return f.settlePin(ctx, env, snap.State.Pinned)
}

// foreignDriftOnly reports whether every excluded chain is a built-in chain
// of img that differs from the loaded state st only in other programs'
// rules. A live change does not alter a built-in chain's rules, so such a
// chain has nothing to bring back.
func foreignDriftOnly(img *beforeImage, excluded []chainRef, st fwstate.Loaded) bool {
	for _, ref := range excluded {
		tables := img.V4
		if ref.Family == fwstate.V6 {
			tables = img.V6
		}
		ipv6 := ref.Family == fwstate.V6
		var ic *imageChain
		for i := range tables {
			if tables[i].Name != ref.Table {
				continue
			}
			for j := range tables[i].Chains {
				if tables[i].Chains[j].Name == ref.Chain {
					ic = &tables[i].Chains[j]
				}
			}
		}
		cur := chainOf(familyRules(st, ref.Family), ref.Table, ref.Chain)
		if ic == nil || !ic.Builtin || cur == nil || cur.Policy != ic.Policy {
			return false
		}
		var want, got []string
		for _, r := range ic.Rules {
			if r.Own {
				want = append(want, r.Key)
			}
		}
		for _, r := range cur.Rules {
			if ownJump(r, ipv6) {
				got = append(got, netfilter.Key(r, ipv6))
			}
		}
		if !slices.Equal(want, got) {
			return false
		}
	}
	return true
}

// restoreTransition chooses the transition of a restore of snap that no
// record holds yet: none for a before-image, which loads the chains
// itself; otherwise from the snapshot's ENABLED and the current state, or
// an explicit enable or disable when the configuration cannot be read.
func restoreTransition(ctx context.Context, env core.Env, d deps, snap snapshot) (fwstate.Transition, error) {
	if snap.State.Image != nil {
		return fwstate.TransNone, nil
	}
	cur, err := d.readConfig(d.root)
	switch {
	case err != nil && snap.State.Enabled:
		return fwstate.TransEnable, nil
	case err != nil:
		return fwstate.TransDisable, nil
	}
	active, err := activeNow(ctx, env, d, cur)
	if err != nil {
		return "", err
	}
	return chooseTransition(snap.State.Enabled, active), nil
}

// loadImage loads before-image img over the loaded state before with
// *-restore -n, as planImage decides. It returns the plan even when a
// program fails.
func loadImage(ctx context.Context, env core.Env, img *beforeImage, before fwstate.Loaded) (imagePlan, error) {
	if err := img.check(); err != nil {
		return imagePlan{}, err
	}
	plan := planImage(img, before)
	for _, f := range []struct {
		fam   fwstate.Family
		input []byte
	}{{fwstate.V4, plan.Restore4}, {fwstate.V6, plan.Restore6}} {
		if f.input == nil {
			continue
		}
		cmd := core.Cmd{Path: restoreProgram(f.fam, before.Variant), Args: []string{"-n"}, Stdin: f.input}
		if res, err := env.Exec.Run(ctx, cmd); err != nil || res.ExitCode != 0 {
			return plan, fmt.Errorf("firewall: load the %s before-image: %w", f.fam, runFailure(cmd, res, err))
		}
	}
	return plan, nil
}

// loadVerifiedImage loads and verifies snap's before-image over the loaded
// state, as the end of a whole restore does. A revert by inverses ends with
// it, because the inverses of a repair's effects cannot take back what its
// reload did to the loaded chains: only the image holds that state.
func loadVerifiedImage(ctx context.Context, env core.Env, d deps, snap snapshot) error {
	before, err := d.readLoaded(ctx, env)
	if err != nil {
		return fmt.Errorf("firewall: load the before-image: %w", err)
	}
	plan, err := loadImage(ctx, env, snap.State.Image, before)
	if err != nil {
		return err
	}
	after, err := d.readLoaded(ctx, env)
	if err != nil {
		return fmt.Errorf("firewall: load the before-image: %w", err)
	}
	if bad := imageMismatch(snap.State.Image, after, plan.Excluded); len(bad) > 0 {
		return fmt.Errorf("firewall: verify the before-image: %s differ from it", joinRefs(bad))
	}
	if len(plan.Excluded) > 0 {
		return excludedError(plan.Excluded)
	}
	return nil
}

func excludedError(excluded []chainRef) error {
	return fmt.Errorf("firewall: the before-image left %s as they are: their rules other than UFW's and Darkpanel's changed since the snapshot, or they jump to a chain that no longer exists",
		joinRefs(excluded))
}

// snapshotStart is what IPv6Refusal reads of the configuration snap
// restores, taken from its entries before anything is written.
func snapshotStart(snap snapshot) (fwstate.Config, error) {
	var defaults, ufwconf []byte
	found := false
	for _, e := range snap.Entries {
		switch {
		case e.Path == "/etc/default/ufw" && e.Present:
			defaults, found = e.Data, true
		case e.Path == "/etc/ufw/ufw.conf" && e.Present:
			ufwconf = e.Data
		}
	}
	if !found {
		return fwstate.Config{}, fmt.Errorf("firewall: restore: snapshot %s holds no /etc/default/ufw", snap.ID)
	}
	return fwstate.Config{Enabled: snap.State.Enabled, IPv6: conf.ConfiguredIPv6(defaults, ufwconf)}, nil
}

func joinRefs(refs []chainRef) string {
	s := make([]string, len(refs))
	for i, r := range refs {
		s[i] = r.String()
	}
	return strings.Join(s, ", ")
}

// runFailure describes a program run that failed.
func runFailure(cmd core.Cmd, res core.CmdResult, err error) error {
	if err != nil {
		return fmt.Errorf("%s: %w", cmd.Path, err)
	}
	return fmt.Errorf("%s exited %d: %s", cmd.Path, res.ExitCode, strings.TrimSpace(string(res.Stderr)))
}

// verifyRestore checks a restore's result: ENABLED and every file as the
// snapshot holds them, and the loaded chains as d.predict says the
// restored configuration loads with transition tr from before (or, for a
// before-image, as the image holds them, except the chains it left).
func verifyRestore(d deps, snap snapshot, tr fwstate.Transition, before, after fwstate.Loaded, plan imagePlan) error {
	cfg, err := d.readConfig(d.root)
	if err != nil {
		return fmt.Errorf("firewall: verify the restore: %w", err)
	}
	if cfg.Enabled != snap.State.Enabled {
		return fmt.Errorf("firewall: verify the restore: ENABLED is %v, the snapshot's is %v", cfg.Enabled, snap.State.Enabled)
	}
	for _, e := range snap.Entries {
		if got := cfg.Files[e.Path]; !sameFile(got, e) {
			return fmt.Errorf("firewall: verify the restore: %s is %s (mode %v, owner %d:%d), the snapshot's is %s (mode %v, owner %d:%d)",
				e.Path, fileHash(got), got.Mode, got.UID, got.GID, fileHash(e), e.Mode, e.UID, e.GID)
		}
	}
	if snap.State.Image != nil {
		if bad := imageMismatch(snap.State.Image, after, plan.Excluded); len(bad) > 0 {
			return fmt.Errorf("firewall: verify the restore: %s differ from the before-image", joinRefs(bad))
		}
		return nil
	}
	want, err := d.predict(cfg, before, tr)
	if err != nil {
		return fmt.Errorf("firewall: verify the restore: %w", err)
	}
	if diffs := d.compare(want, after, restoreKeep); len(diffs) > 0 {
		refs := make([]chainRef, len(diffs))
		for i, df := range diffs {
			refs[i] = chainRef{df.Family, df.Table, df.Chain}
		}
		return fmt.Errorf("firewall: verify the restore: %s differ from the prediction", joinRefs(refs))
	}
	return nil
}

// sysctlRank orders sysctl keys for writing back (spec 2.1): writing
// net.ipv4.ip_forward resets IPv4's per-interface values and the all keys
// change every interface, so the global keys go first, then all, then
// default, then each interface's.
func sysctlRank(key string) int {
	switch iface := sysctlIface(key); {
	case key == "net/ipv4/ip_forward":
		return 0
	case iface == "all":
		return 1
	case iface == "default":
		return 2
	}
	return 3
}

// sysctlIface returns the <iface> component of net/ipv4/conf/<iface>/...
// and net/ipv6/conf/<iface>/..., or "".
func sysctlIface(key string) string {
	parts := strings.Split(key, "/")
	if len(parts) == 5 && parts[0] == "net" && (parts[1] == "ipv4" || parts[1] == "ipv6") && parts[2] == "conf" {
		return parts[3]
	}
	return ""
}

// writeBackSysctl writes want's values in sysctlRank order and reads each
// back. A key absent from present (the live keys) cannot be written: a
// per-interface key belongs to an interface that has gone, and an all,
// default or global key is gone when the host booted without that
// protocol (ipv6.disable=1). It is not written and is returned instead, so
// that no restore, the emergency one included, fails on it every time.
func writeBackSysctl(ctx context.Context, env core.Env, want, present map[string]string) ([]string, error) {
	keys := make([]string, 0, len(want))
	for k := range want {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b string) int {
		if ra, rb := sysctlRank(a), sysctlRank(b); ra != rb {
			return ra - rb
		}
		return strings.Compare(a, b)
	})
	var vanished, written []string
	for _, k := range keys {
		if _, ok := present[k]; !ok {
			vanished = append(vanished, k)
			continue
		}
		if err := env.Files.WriteSysctl(ctx, ID, k, want[k]); err != nil {
			return vanished, fmt.Errorf("firewall: write sysctl %s back: %w", k, err)
		}
		written = append(written, k)
	}
	for _, k := range written {
		got, err := env.Files.ReadSysctl(ctx, ID, k)
		if err != nil {
			return vanished, fmt.Errorf("firewall: read sysctl %s back: %w", k, err)
		}
		if got != want[k] {
			return vanished, fmt.Errorf("firewall: sysctl %s reads back %q, the snapshot's value is %q", k, got, want[k])
		}
	}
	return vanished, nil
}
