package firewall

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/platform/netfilter"
)

// kfwPlan is how one restore or undo treats the foreign DOCKER-USER rules
// loaded before it.
type kfwPlan struct {
	// block are, per family, the DOCKER-USER rules of the Docker block of
	// that family's after file, as it stands now and afterwards.
	block map[fwstate.Family][]netfilter.Rule
	// known are the after files now and afterwards, IPv4 first, for
	// keepForeign.
	known [][]byte
	// loads reports that the block's chains are loaded afterwards, which the line
	// for the gate's mark does not have.
	loads bool
	// next are, per family, the DOCKER-USER lines of the block loaded
	// afterwards; a family without an entry loads -j RETURN only.
	next map[fwstate.Family][]string
	// keep reports that the transition flushes foreign rules that must be
	// loaded again.
	keep bool
	// cleanup reports that the block's chains are loaded and will not be
	// afterwards, so the owned-chain cleanup has to remove them.
	cleanup bool
	before  fwstate.Loaded
}

// kfwPlanOf plans a restore or undo that takes the after files from now to
// after (absent or missing entries are files without a block), leaves the block of
// the files loaded or not and IPv6 on or off, and, when flush, runs a transition
// that rewrites DOCKER-USER, over the loaded state before. The rules of the files
// in known are the block's as well.
func kfwPlanOf(now, after map[string]core.RestoreEntry, known [][]byte, loaded, ipv6, flush bool, before fwstate.Loaded) kfwPlan {
	p := kfwPlan{block: map[fwstate.Family][]netfilter.Rule{}, next: map[fwstate.Family][]string{}, known: slices.Clone(known), before: before}
	for _, file := range known {
		rules, _ := kfwBlockRules(file)
		for _, fam := range preserveFamilies {
			p.block[fam] = append(p.block[fam], rules...)
		}
	}
	afterBlock := map[fwstate.Family][]netfilter.Rule{}
	holds := map[fwstate.Family]bool{}
	for i, fam := range preserveFamilies {
		path := cleanupFiles[i]
		for _, file := range []core.RestoreEntry{now[path], after[path]} {
			if !file.Present {
				continue
			}
			rules, ok := kfwBlockRules(file.Data)
			if !ok {
				continue
			}
			p.known = append(p.known, file.Data)
			p.block[fam] = append(p.block[fam], rules...)
		}
		if file := after[path]; file.Present {
			afterBlock[fam], holds[fam] = kfwBlockRules(file.Data)
			holds[fam] = holds[fam] && !holdsMark(file.Data, fam)
		}
	}
	p.loads = loaded && (holds[fwstate.V4] || (ipv6 && holds[fwstate.V6]))
	if p.loads {
		for _, fam := range preserveFamilies {
			if !holds[fam] || (fam == fwstate.V6 && before.V6 == nil) {
				continue
			}
			var lines []string
			for _, r := range afterBlock[fam] {
				lines = append(lines, r.Text)
			}
			p.next[fam] = lines
		}
	}
	for _, fam := range preserveFamilies {
		if flush && p.loads && len(dockerfw.Foreign(cleanupUserChain(before, fam), p.block[fam], fam)) > 0 {
			p.keep = true
		}
	}
	p.cleanup = !p.loads && (len(cleanupOwned(before.V4)) > 0 || len(cleanupOwned(before.V6)) > 0)
	return p
}

// loadsBlock reports whether the kernel holds the Docker block of the files of s once s
// is back: UFW loads it, or UFW was off and the block still there.
func (s snapshot) loadsBlock() bool { return s.State.Enabled || !s.State.NoBlock }

// withBlock is the after file e of s, with the block that only the kernel held when s was
// taken in place of its content.
func (s snapshot) withBlock(e core.RestoreEntry) core.RestoreEntry {
	if block, ok := s.State.LeftBlock[e.Path]; ok {
		e.Data = block
	}
	return e
}

// settleKeptBlock makes the Docker block in the kernel, for a UFW that goes off again,
// what it was when s was taken: there, although UFW was off, or not. It comes before
// "ufw disable", which leaves the block alone and with it the chain of UFW's that the
// block leads to. An attempt that was cut off may have run that already; the block then
// comes with the chain, which is empty.
func (f fw) settleKeptBlock(ctx context.Context, env core.Env, s snapshot) error {
	cfg, err := f.snapshotConfig(s)
	if err != nil {
		return err
	}
	for _, p := range cleanupFiles {
		cfg.Files[p] = s.withBlock(cfg.Files[p])
	}
	st, err := f.d.readLoaded(ctx, env)
	if err != nil {
		return fmt.Errorf("firewall: read the loaded state to settle the Docker block: %w", err)
	}
	inputs := map[fwstate.Family][]byte{}
	for i, fam := range preserveFamilies {
		rs := familyRules(st, fam)
		_, holds, err := dockerfw.BlockOf(cfg.Files[cleanupFiles[i]].Data)
		if err != nil {
			return fmt.Errorf("firewall: read the Docker block of %s: %w", cleanupFiles[i], err)
		}
		if (!holds || !s.loadsBlock()) && len(cleanupOwned(rs)) > 0 {
			inputs[fam] = dockerfw.CleanupInput(rs)
		}
	}
	if s.loadsBlock() && !marksIn(cfg) {
		loads, err := f.blockChainInputs(blockLoad{before: cfg, cfg: cfg}, st)
		if err != nil {
			return err
		}
		for fam, input := range loads {
			user := map[fwstate.Family]string{fwstate.V4: "ufw-user-forward", fwstate.V6: "ufw6-user-forward"}[fam]
			if chainOf(familyRules(st, fam), "filter", user) == nil && bytes.Contains(input, []byte("-j "+user+"\n")) {
				input = bytes.Replace(input, []byte("*filter\n"), []byte("*filter\n:"+user+" - [0:0]\n"), 1)
			}
			inputs[fam] = input
		}
	}
	return runChainInputs(ctx, env, st.Variant, inputs)
}

// dropNextWithoutChains removes the block's DOCKER-USER lines of each family
// whose image holds no bindings chain: the image load removes the chains
// those lines jump to, and iptables-restore refuses a jump to a missing
// chain, so such a family reloads Docker's -j RETURN with its foreign rules.
func (p kfwPlan) dropNextWithoutChains(img *beforeImage) {
	if img == nil {
		return
	}
	for fam, tables := range map[fwstate.Family][]imageTable{fwstate.V4: img.V4, fwstate.V6: img.V6} {
		holds := slices.ContainsFunc(tables, func(t imageTable) bool {
			return t.Name == "filter" && slices.ContainsFunc(t.Chains, func(c imageChain) bool { return c.Name == dockerfw.ChainBindings })
		})
		if !holds {
			delete(p.next, fam)
		}
	}
}

// kfwBlockRules returns the DOCKER-USER rules of file's Docker block; ok is
// false when file holds no block or one that does not parse.
func kfwBlockRules(file []byte) (rules []netfilter.Rule, ok bool) {
	block, found, err := dockerfw.BlockOf(file)
	if err != nil || !found {
		return nil, false
	}
	rs, err := dockerfw.BlockRules(block)
	if err != nil {
		return nil, false
	}
	if c := chainOf(rs, "filter", dockerfw.ChainDockerUser); c != nil {
		rules = c.Rules
	}
	return rules, true
}

// without returns st with the foreign rules of each family's DOCKER-USER
// removed; st's rulesets are left as they are.
func (p kfwPlan) without(st fwstate.Loaded) fwstate.Loaded {
	st.V4 = p.withoutIn(st.V4, fwstate.V4)
	st.V6 = p.withoutIn(st.V6, fwstate.V6)
	return st
}

func (p kfwPlan) withoutIn(rs *netfilter.Ruleset, fam fwstate.Family) *netfilter.Ruleset {
	foreign := dockerfw.Foreign(chainOf(rs, "filter", dockerfw.ChainDockerUser), p.block[fam], fam)
	if len(foreign) == 0 {
		return rs
	}
	lines := map[int]bool{}
	for _, r := range foreign {
		lines[r.Line] = true
	}
	out := *rs
	out.Tables = slices.Clone(rs.Tables)
	for i := range out.Tables {
		if out.Tables[i].Name != "filter" {
			continue
		}
		out.Tables[i].Chains = slices.Clone(out.Tables[i].Chains)
		for j := range out.Tables[i].Chains {
			if c := &out.Tables[i].Chains[j]; c.Name == dockerfw.ChainDockerUser {
				c.Rules = slices.DeleteFunc(slices.Clone(c.Rules), func(r netfilter.Rule) bool { return lines[r.Line] })
			}
		}
	}
	return &out
}

// withoutImage returns img with the foreign rules of each family's
// DOCKER-USER removed, as without does for a loaded state, so that an image
// that captured a foreign rule compares with a loaded state whose foreign
// rules are set aside. img is left as it is; nil stays nil.
func (p kfwPlan) withoutImage(img *beforeImage) *beforeImage {
	if img == nil {
		return nil
	}
	return &beforeImage{V4: p.withoutImageIn(img.V4, fwstate.V4), V6: p.withoutImageIn(img.V6, fwstate.V6)}
}

// withLoadedRules returns img for a host on which no block is loaded afterwards, so that
// nothing else brings back the foreign rules that loading a DOCKER-USER flushes. Where the
// kernel still holds those of img and leave allows it, that chain is left out and stays as
// it is. Otherwise it gets the ones added since, each on the side of Docker's -j RETURN on
// which it stands. img is left as it is; nil stays nil.
func (p kfwPlan) withLoadedRules(img *beforeImage, leave bool) *beforeImage {
	if img == nil {
		return nil
	}
	user := func(tables []imageTable) (table, chain int) {
		for i, t := range tables {
			for j, c := range t.Chains {
				if t.Name == "filter" && c.Name == dockerfw.ChainDockerUser {
					return i, j
				}
			}
		}
		return -1, -1
	}
	in := func(tables []imageTable, fam fwstate.Family) []imageTable {
		i, j := user(tables)
		if i < 0 {
			return tables
		}
		out := slices.Clone(tables)
		out[i].Chains = slices.Clone(out[i].Chains)
		own := map[string]bool{"-j RETURN": true}
		for _, r := range p.block[fam] {
			own[netfilter.Key(r, fam == fwstate.V6)] = true
		}
		missing := func(rules, from []imageRule) []imageRule {
			return slices.DeleteFunc(slices.Clone(rules), func(r imageRule) bool {
				return own[r.Key] || slices.ContainsFunc(from, func(o imageRule) bool { return o.Key == r.Key })
			})
		}
		var now []imageRule
		loaded := imageTables(familyRules(p.before, fam), fam == fwstate.V6)
		if k, l := user(loaded); k >= 0 {
			now = loaded[k].Chains[l].Rules
		}
		was := out[i].Chains[j].Rules
		if leave && len(missing(was, now)) == 0 {
			out[i].Chains = slices.Delete(out[i].Chains, j, j+1)
			return out
		}
		ends := slices.IndexFunc(now, func(r imageRule) bool { return r.Key == "-j RETURN" })
		if ends < 0 {
			ends = len(now)
		}
		behind := missing(now[ends:], was)
		if len(behind) > 0 && !slices.ContainsFunc(was, func(r imageRule) bool { return r.Key == "-j RETURN" }) {
			behind = append([]imageRule{now[ends]}, behind...)
		}
		out[i].Chains[j].Rules = slices.Concat(missing(now[:ends], was), was, behind)
		return out
	}
	return &beforeImage{V4: in(img.V4, fwstate.V4), V6: in(img.V6, fwstate.V6)}
}

func (p kfwPlan) withoutImageIn(tables []imageTable, fam fwstate.Family) []imageTable {
	v6 := fam == fwstate.V6
	known := map[string]bool{"-j RETURN": true}
	for _, r := range p.block[fam] {
		known[netfilter.Key(r, v6)] = true
	}
	out := slices.Clone(tables)
	for i := range out {
		if out[i].Name != "filter" {
			continue
		}
		out[i].Chains = slices.Clone(out[i].Chains)
		for j := range out[i].Chains {
			if c := &out[i].Chains[j]; c.Name == dockerfw.ChainDockerUser {
				c.Rules = slices.DeleteFunc(slices.Clone(c.Rules), func(r imageRule) bool { return !known[r.Key] })
			}
		}
	}
	return out
}

// recordImageRules records for owner, before keepForeign, the foreign rules that a
// repair has discarded, so that they come back beside those added since.
func (f fw) recordImageRules(ctx context.Context, env core.Env, owner string, p kfwPlan, snap snapshot) error {
	if snap.State.Image == nil || !p.loads {
		return nil
	}
	return putForeign(ctx, env.DB, owner, foreignRecord{Layouts: p.imageLayouts(snap.State.Image), Block: p.next, Known: p.known}, env.Clock.Now())
}

// imageLayouts are the foreign rules of each family's DOCKER-USER in img.
func (p kfwPlan) imageLayouts(img *beforeImage) map[fwstate.Family]dockerfw.Layout {
	out := map[fwstate.Family]dockerfw.Layout{}
	for _, fam := range preserveFamilies {
		block, ok := imageBlock(img, fam)
		if !ok {
			continue
		}
		if rs, err := dockerfw.BlockRules(block); err == nil {
			if c := chainOf(rs, "filter", dockerfw.ChainDockerUser); c != nil {
				out[fam] = dockerfw.LayoutOf(c, p.block[fam], fam)
			}
		}
	}
	return out
}

// order returns the original order of the DOCKER-USER chain of each family
// in which a foreign rule sits between the block's lines.
func (p kfwPlan) order() []string {
	layouts := map[fwstate.Family]dockerfw.Layout{}
	for _, fam := range preserveFamilies {
		layouts[fam] = dockerfw.LayoutOf(cleanupUserChain(p.before, fam), p.block[fam], fam)
	}
	return kfwOrderOf(layouts)
}

// kfwOrderOf lists the Order entries of the interleaved layouts, each behind
// its family, IPv4 first.
func kfwOrderOf(layouts map[fwstate.Family]dockerfw.Layout) []string {
	var out []string
	for _, fam := range preserveFamilies {
		if l := layouts[fam]; l.Interleaved {
			for _, line := range l.Order {
				out = append(out, string(fam)+" "+line)
			}
		}
	}
	return out
}

// interleavedError reports foreign DOCKER-USER rules that were moved ahead
// of the block, with the order they had.
func interleavedError(order []string) error {
	return fmt.Errorf("firewall: foreign DOCKER-USER rules sat between the block's lines and were re-inserted before its first line; their original order was: %s",
		strings.Join(order, "; "))
}

// finishRecorded completes owner's reload of DOCKER-USER when a cut-off
// attempt left its record, and returns the original order of the
// interleaved chains the record held. A record that fails to load stays
// for the caller's own keepForeign, which merges it.
func (f fw) finishRecorded(ctx context.Context, env core.Env, owner string) ([]string, error) {
	rec, ok, err := foreignOf(ctx, env.DB, owner)
	if err != nil || !ok {
		return nil, err
	}
	if _, err := f.finishForeign(ctx, env, owner, false); err != nil {
		return kfwOrderOf(rec.Layouts), fmt.Errorf("firewall: the foreign DOCKER-USER rules recorded for %s are not loaded: %w", owner, err)
	}
	return kfwOrderOf(rec.Layouts), nil
}

// adoptRevertRecord moves the foreign DOCKER-USER rules a failed revert of
// env's change left recorded into owner's record, and reports whether owner
// holds a record afterwards, whose rules its keepForeign then loads.
func (f fw) adoptRevertRecord(ctx context.Context, env core.Env, owner string) (bool, error) {
	if env.ChangeID == "" {
		_, held, err := foreignOf(ctx, env.DB, owner)
		return held, err
	}
	return adoptForeign(ctx, env.DB, "revert:"+env.ChangeID, owner, env.Clock.Now())
}

// finishRecordedLogged is finishRecorded for a caller that goes on to its
// own keepForeign, which merges a record that failed to load: the failure
// is only logged.
func (f fw) finishRecordedLogged(ctx context.Context, env core.Env, owner string) []string {
	order, err := f.finishRecorded(ctx, env, owner)
	if err != nil {
		env.Log.Warn("firewall: cannot load the foreign DOCKER-USER rules left by an earlier attempt", "owner", owner, "error", err)
	}
	return order
}

// endChangeCleanup ends the cleanup intent of the change being reverted. The
// revert takes the host back to before the change, so finishCleanups
// repeating that cleanup would strip the block the revert puts back. The
// foreign DOCKER-USER rules a failed attempt of the cleanup flushed are
// loaded back first, where the revert keeps them. A record that fails to
// load is handed to the revert's own keepForeign, which loads its rules with
// the revert's; when it cannot be handed over, the intent keeps owning it. A
// cleanup the revert runs itself records its own intent again.
//
// What the record says of the block's rules stays until the revert has ended
// (knownBlocks): the cleanup may have taken the block out of the files and not yet
// out of the kernel, and its lines there are nobody else's.
func (f fw) endChangeCleanup(ctx context.Context, env core.Env) error {
	if env.ChangeID == "" {
		return nil
	}
	if _, err := f.finishForeign(ctx, env, env.ChangeID, true); err != nil {
		env.Log.Warn("firewall: cannot load the foreign DOCKER-USER rules the change's cleanup flushed; the revert loads them",
			"change", env.ChangeID, "error", err)
		if _, aerr := adoptForeign(ctx, env.DB, env.ChangeID, "revert:"+env.ChangeID, env.Clock.Now()); aerr != nil {
			return errors.Join(fmt.Errorf("load the foreign DOCKER-USER rules the change's cleanup flushed: %w", err), aerr)
		}
	}
	return endCleanup(ctx, env.DB, env.ChangeID)
}

// knownBlocks are the after files whose block an attempt to undo the change, or its
// cleanup, may have left in the kernel although the files on disk no longer have it.
func knownBlocks(ctx context.Context, env core.Env) ([][]byte, error) {
	if env.ChangeID == "" {
		return nil, nil
	}
	rec, _, err := foreignOf(ctx, env.DB, env.ChangeID)
	return rec.Known, err
}

// recordBlocks adds the after files on disk to knownBlocks before the undo writes them:
// the next attempt after one that was cut off finds others there, and their lines still
// in the kernel.
func (f fw) recordBlocks(ctx context.Context, env core.Env) error {
	cfg, err := f.d.readConfig(f.d.root)
	if err != nil || env.ChangeID == "" {
		return nil //nolint:nilerr // the undo itself says what it cannot read
	}
	rec, _, err := foreignOf(ctx, env.DB, env.ChangeID)
	if err != nil {
		return err
	}
	have := len(rec.Known)
	for _, path := range cleanupFiles {
		data := cfg.Files[path].Data
		if _, ok := kfwBlockRules(data); ok && !slices.ContainsFunc(rec.Known, func(k []byte) bool { return bytes.Equal(k, data) }) {
			rec.Known = append(rec.Known, data)
		}
	}
	if len(rec.Known) == have {
		return nil
	}
	return putForeign(ctx, env.DB, env.ChangeID, rec, env.Clock.Now())
}

// kfwUndoOrder returns made with each Docker chains effect that found the
// chains loaded moved ahead of the after-file effects directly before it.
//
// A cleanup journals its file writes before its chains effect, so undone in
// plain reverse order the chains effect's reload runs while the files still
// lack the block, and the inverse's own check of the loaded chains fails. A
// chains effect that loaded the block keeps its place because its inverse,
// the cleanup, reads the block from the files.
func kfwUndoOrder(made []core.Effect) []core.Effect {
	out := make([]core.Effect, 0, len(made))
	run := -1
	for _, e := range made {
		var state string
		switch {
		case e.Resource == deResourceChains && beforeValue(e, &state) == nil && state == "loaded":
			if run >= 0 {
				out = slices.Insert(out, run, e)
			} else {
				out = append(out, e)
			}
			run = -1
		case slices.ContainsFunc(cleanupFiles, func(path string) bool { return e.Resource == nounFile+":"+path }):
			if run < 0 {
				run = len(out)
			}
			out = append(out, e)
		default:
			out = append(out, e)
			run = -1
		}
	}
	return out
}

// undoKeepingForeign runs the inverses of the made effects not in
// conflicts or back, newest first, and for a repair's snapshot then loads its
// before-image, keeping the foreign DOCKER-USER rules that a reload or the
// image flushes. When the change or an earlier undo of it was cut off, which may have
// been in the middle of a ufw command, UFW is reloaded unless it is in step.
func (f fw) undoKeepingForeign(ctx context.Context, env core.Env, snap snapshot, made []core.Effect, conflicts map[int]core.EffectOutcome, back map[int]bool) error {
	cut := len(back) > 0 || snap.PostHashes == nil
	// The kernel held a block that UFW does not load.
	stays := snap.loadsBlock() && (!snap.State.Enabled || len(snap.State.LeftBlock) > 0)
	var undone []core.Effect
	for _, e := range made {
		if _, ok := conflicts[e.Seq]; !ok {
			undone = append(undone, e)
		}
	}
	body := func() error {
		if err := f.undoNewestFirst(ctx, env, snap, kfwUndoOrder(made), conflicts, back); err != nil {
			return err
		}
		if snap.State.Image == nil || snap.State.Live {
			if !cut {
				return nil
			}
			// A cleanup that was cut off between the families has no effect to undo, and
			// no reload loads what UFW does not have.
			if stays {
				if err := f.settleKeptBlock(ctx, env, snap); err != nil {
					return err
				}
			}
			return f.reloadUnlessInSync(ctx, env)
		}
		switch changed, err := imageFilesChanged(f.d, snap); {
		case err != nil:
			return fmt.Errorf("firewall: load the before-image: %w", err)
		case len(changed) > 0:
			return fmt.Errorf("firewall: the before-image was not loaded: %s changed since the snapshot, and loading it would drop their rules from the loaded chains",
				strings.Join(changed, ", "))
		}
		return loadVerifiedImage(ctx, env, f.d, snap)
	}

	// Without the configuration and the loaded state the foreign rules
	// cannot be told from the block's, and the inverses' reload would flush
	// them, so nothing is undone.
	cfg, err := f.d.readConfig(f.d.root)
	if err != nil {
		return fmt.Errorf("firewall: read the configuration to keep foreign DOCKER-USER rules: %w", err)
	}
	cur, err := f.d.readLoaded(ctx, env)
	if err != nil {
		return fmt.Errorf("firewall: read the loaded state to keep foreign DOCKER-USER rules: %w", err)
	}
	known, err := knownBlocks(ctx, env)
	if err != nil {
		return err
	}
	after := maps.Clone(cfg.Files)
	enabled, flush := cfg.Enabled, cut
	for _, e := range undone {
		noun, ident, err := splitResource(e.Resource)
		if err != nil {
			continue
		}
		switch noun {
		case nounFile:
			if i := slices.IndexFunc(snap.Entries, func(s core.RestoreEntry) bool { return s.Path == ident }); i >= 0 && slices.Contains(cleanupFiles, ident) {
				after[ident] = snap.withBlock(snap.Entries[i])
			}
		case nounState:
			if e.Resource == resourceEnabled {
				enabled = snap.loadsBlock()
			}
		}
		switch noun {
		case nounRule, nounRealized, nounDefault, nounLogging, nounState, nounChains:
			flush = true
		}
	}
	for path := range snap.State.LeftBlock {
		if _, ok := kfwBlockRules(after[path].Data); !ok {
			after[path] = snap.withBlock(after[path])
		}
	}
	enabled = enabled || stays
	p := kfwPlanOf(cfg.Files, after, known, enabled, cfg.IPv6, flush, cur)
	if slices.ContainsFunc(undone, func(e core.Effect) bool { return e.Resource == blockChainsResource }) {
		p.dropNextWithoutChains(snap.State.Image)
	}
	if !p.loads {
		// The inverse of a cleanup loads that chain with the block's.
		snap.State.Image = p.withLoadedRules(snap.State.Image, !snap.State.Live)
	}
	undo := func() error {
		if err := body(); err != nil {
			return err
		}
		return f.dropStayed(ctx, env, cfg)
	}
	owner := "revert:" + env.ChangeID
	// A record an earlier attempt left that failed to load holds rules no
	// longer in the chain, so only keepForeign's merge loads them again.
	_, held, err := foreignOf(ctx, env.DB, owner)
	if err != nil {
		return err
	}
	if p.cleanup && (snap.State.Image == nil || snap.State.Live) {
		// So does taking the block away, for a UFW that goes off again.
		for _, fam := range preserveFamilies {
			p.keep = p.keep || len(dockerfw.Foreign(cleanupUserChain(cur, fam), p.block[fam], fam)) > 0
		}
	}
	if !p.keep && !held {
		return undo()
	}
	if !held {
		if err := f.recordImageRules(ctx, env, owner, p, snap); err != nil {
			return err
		}
	}
	interleaved, err := f.keepForeign(ctx, env, owner, p.known, p.next, undo)
	if err != nil {
		// A failed body leaves the flushed foreign rules in this owner's
		// record. A restore of the change's snapshot adopts the record; when
		// none follows, the error says that the rules are not loaded.
		if _, ferr := f.finishRecorded(ctx, env, owner); ferr != nil {
			return errors.Join(err, ferr)
		}
		return err
	}
	if interleaved {
		return interleavedError(p.order())
	}
	return nil
}
