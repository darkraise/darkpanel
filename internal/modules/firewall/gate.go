package firewall

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/modules/firewall/loaded"
	"github.com/darkraise/darkpanel/internal/platform/netfilter"
)

// The gate is Darkpanel's own nftables table for Docker, the file that holds it
// and the unit that loads this file at boot. Each is one journaled effect.
const (
	nounGate    = "firewall.gate"
	deGateFile  = nounGate + ":file"
	deGateUnit  = nounGate + ":unit"
	deGateTable = nounGate + ":table"
)

const (
	nftPath = "/usr/sbin/nft"
	// gateMode keeps the ranges in the file from other users, as UFW's rule files do.
	gateMode = 0o640
	// maxGateText is far above what a host with some hundred bindings has.
	maxGateText = 2 << 20
	gateAbsent  = "absent"
	// gateName is what plans and errors call the gate.
	gateName = "Darkpanel's table for Docker"
	// undoAsksDocker is how long an undo waits for Docker's answer.
	undoAsksDocker = 5 * time.Second
	// gateBase is the chain of the gate that every forwarded packet enters.
	gateBase = "gate"
	// gateRemoval is how the text of every gate begins. By itself it removes the
	// table, also one that is not there.
	gateRemoval = "table inet " + fwstate.GateTable + " {\n}\ndelete table inet " + fwstate.GateTable + "\n"
)

// gateUnitText has no ExecStop, so that stopping the unit opens and closes
// nothing. When it fails, Docker starts all the same: without the table UFW lets
// nothing through to a container.
const gateUnitText = `# Written by Darkpanel (firewall.docker); Darkpanel rewrites this file.
[Unit]
Description=Darkpanel table for Docker's published ports
DefaultDependencies=no
After=local-fs.target ufw.service nftables.service
Before=docker.service shutdown.target
Conflicts=shutdown.target

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=` + nftPath + ` -f ` + gatePath + `

[Install]
WantedBy=multi-user.target
`

// gateChange is what a change does to the gate.
type gateChange struct {
	text  []byte          // the file, which is loaded, too; nil removes table, unit and file
	lines []core.DiffLine // what the plan says about it
}

// diff is what the plan says about g, which may be nil.
func (g *gateChange) diff() []core.DiffLine {
	if g == nil {
		return nil
	}
	return slices.Clone(g.lines)
}

// hostGate is the gate's file and unit as they are on the host.
type hostGate struct {
	file, unit core.RestoreEntry
	on         bool // systemd starts the unit at boot
}

func (f fw) hostGate() (hostGate, error) {
	var g hostGate
	for _, e := range []struct {
		path string
		into *core.RestoreEntry
	}{{gatePath, &g.file}, {gateUnit, &g.unit}} {
		data, err := os.ReadFile(f.hostPath(e.path))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return hostGate{}, fmt.Errorf("firewall: read %s: %w", e.path, err)
		}
		*e.into = core.RestoreEntry{Path: e.path, Data: data, Present: err == nil}
	}
	g.on = f.regular(gateWants) == nil
	return g, nil
}

// with adds the hashes of g's files to those of UFW's.
func (g hostGate) with(hashes map[string]string) map[string]string {
	hashes[gatePath], hashes[gateUnit] = fileHash(g.file), fileHash(g.unit)
	return hashes
}

// withUnit reports whether the boot loads the file as it should.
func (g hostGate) withUnit() bool { return g.on && string(g.unit.Data) == gateUnitText }

func gateIsLoaded(n *fwstate.DockerNFT) bool { return n != nil && n.Gate4 != nil }

// withGate is c with what it does to the gate, so that the host ends with the one
// that gateText asks for. cfg is UFW's configuration, st Docker's state before c.
// A repair loads the gate also when nothing differs. While the integration is on
// and Docker does not answer, a gate stays, because nobody knows then that none is
// needed.
func (f fw) withGate(c change, cfg fwstate.Config, cur fwstate.Loaded, st dockerState) (change, error) {
	st = st.after(c)
	text := gateText(cfg, st)
	switch {
	case text == nil && st.cfg.Enabled && !st.available:
		return c, nil
	case len(text) > maxGateText:
		return change{}, errcode.New(errcode.FirewallUnsupportedIntegration, fmt.Sprintf("%s would be larger than %d MiB", gateName, maxGateText>>20))
	}
	return f.toGate(c, text, cur)
}

// toGate is c with what it does to the gate, so that the host ends with that of
// text, or without one for nil.
func (f fw) toGate(c change, text []byte, cur fwstate.Loaded) (change, error) {
	now, err := f.hostGate()
	if err != nil {
		return change{}, err
	}
	g := &gateChange{text: text}
	line := func(op, what string) { g.lines = append(g.lines, core.DiffLine{Op: op, Text: what}) }
	table, unit := gateIsLoaded(cur.NFT), now.unit.Present || now.on
	if text == nil {
		if table || now.file.Present {
			line("-", gateName+": removed")
		}
		if unit {
			line("-", gateUnitName+": removed")
		}
	} else {
		if !table || !bytes.Equal(now.file.Data, text) || gateDiffers(text, cur.NFT) != "" {
			line("+", gateName+": written and loaded")
		}
		if !now.withUnit() {
			line("+", gateUnitName+": enabled")
		}
	}
	if len(g.lines) > 0 || text != nil && (c.repair || c.gateOnly) {
		c.gate = g
	}
	return c, nil
}

// withGateFile is c, a repair of UFW's loaded state, with the gate that belongs to
// the host where the one that is loaded is not the one of the file: that of the
// file, a new one where the file is missing, and none with the integration off.
func (f fw) withGateFile(ctx context.Context, env core.Env, c change, cfg fwstate.Config, cur fwstate.Loaded) (change, error) {
	diffs, err := f.gateDiffs(cur)
	if err != nil || len(diffs) == 0 {
		return c, err
	}
	dc, err := readDockerConfig(ctx, env.DB)
	if err != nil {
		return change{}, err
	}
	now, err := f.hostGate()
	if err != nil {
		return change{}, err
	}
	if dc.Enabled && now.file.Present {
		c.gate = &gateChange{text: now.file.Data, lines: []core.DiffLine{{Op: "+", Text: gateName + ": written and loaded"}}}
		return c, nil
	}
	st := dockerState{cfg: dc}
	if dc.Enabled {
		if st, err = f.dockerState(ctx, env, cur); err != nil || !st.available {
			return c, err
		}
	}
	return f.withGate(c, cfg, cur, st)
}

// gateDiffers names the first chain in which the gate that n has loaded is not
// the one of text, "" when both are the same.
func gateDiffers(text []byte, n *fwstate.DockerNFT) string {
	want := withGateText(nil, text)
	return cmp.Or(dockerfw.GateDiff(want.Gate4, n.Gate4), dockerfw.GateDiff(want.Gate6, n.Gate6))
}

// withGateText is n with the gate of text in place of its own, or without one.
func withGateText(n *fwstate.DockerNFT, text []byte) *fwstate.DockerNFT {
	out := &fwstate.DockerNFT{}
	if n != nil {
		*out = *n
	}
	out.Gate4, out.Gate6, out.GateHook = nil, nil, netfilter.NFTHook{}
	if text != nil {
		loaded.SetGate(out, text, nil)
	}
	return out
}

// gateDiffs says where the gate that is loaded is not the one of its file, which
// makes a host out of sync as a chain of UFW does. A gate that has neither yet is
// none.
func (f fw) gateDiffs(cur fwstate.Loaded) ([]fwstate.ChainDiff, error) {
	now, err := f.hostGate()
	if err != nil {
		return nil, err
	}
	d := fwstate.ChainDiff{Family: "inet", Table: fwstate.GateTable, Chain: gateBase}
	if table := gateIsLoaded(cur.NFT); !table || !now.file.Present {
		if table == now.file.Present {
			return nil, nil
		}
		return []fwstate.ChainDiff{d}, nil
	}
	if d.Chain = gateDiffers(now.file.Data, cur.NFT); d.Chain == "" {
		return nil, nil
	}
	of := func(n *fwstate.DockerNFT) fwstate.Loaded {
		return fwstate.Loaded{V4: &netfilter.Ruleset{Tables: []netfilter.Table{*n.Gate4}}, V6: &netfilter.Ruleset{Tables: []netfilter.Table{*n.Gate6}}}
	}
	if c := loaded.Compare(of(withGateText(nil, now.file.Data)), of(cur.NFT), func(_ fwstate.Family, _, chain string) bool { return chain == d.Chain }); len(c) > 0 {
		c[0].Family = d.Family
		d = c[0]
	}
	return []fwstate.ChainDiff{d}, nil
}

// outOfSync is syncDiffs with what differs of the gate.
func (f fw) outOfSync(cfg fwstate.Config, cur fwstate.Loaded) ([]fwstate.ChainDiff, error) {
	diffs, err := f.syncDiffs(cfg, cur)
	if err != nil {
		return nil, err
	}
	gate, err := f.gateDiffs(cur)
	return append(diffs, gate...), err
}

// nftKeys lists the nftables tables of n, each with its chains, their policies
// and their rules' keys.
func nftKeys(n *fwstate.DockerNFT) []string {
	if n == nil {
		return nil
	}
	var out []string
	for _, t := range []struct {
		name  string
		table *netfilter.Table
		v6    bool
	}{{"docker v4", n.Docker4, false}, {"docker v6", n.Docker6, true}, {"gate v4", n.Gate4, false}, {"gate v6", n.Gate6, true}} {
		if t.table == nil {
			continue
		}
		out = append(out, t.name+" "+t.table.Incompatible)
		for _, c := range slices.SortedFunc(slices.Values(t.table.Chains), func(a, b netfilter.Chain) int { return cmp.Compare(a.Name, b.Name) }) {
			out = append(out, " "+c.Name+" "+c.Policy)
			for _, r := range c.Rules {
				out = append(out, "  "+netfilter.Key(r, t.v6))
			}
		}
	}
	return out
}

// gateHash stands for the gate that n has loaded.
func gateHash(n *fwstate.DockerNFT) string {
	if !gateIsLoaded(n) {
		return gateAbsent
	}
	sum := sha256.Sum256([]byte(strings.Join(nftKeys(&fwstate.DockerNFT{Gate4: n.Gate4, Gate6: n.Gate6}), "\n")))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// gateUnitState is the State of deGateUnit.
type gateUnitState struct {
	File string `json:"file"`
	On   bool   `json:"on"`
}

// gateDoc is the State of one of the gate's three effects as it is now.
func (f fw) gateDoc(ctx context.Context, env core.Env, resource string) (any, error) {
	if resource == deGateTable {
		cur, err := f.d.readLoaded(ctx, env)
		return gateHash(cur.NFT), err
	}
	now, err := f.hostGate()
	if resource == deGateFile {
		return fileHash(now.file), err
	}
	return gateUnitState{File: fileHash(now.unit), On: now.on}, err
}

// setGate writes and loads the gate text, after nft has said that it takes it. The
// unit stays the same from one gate to the next, and making systemd read its files
// again for every container that starts would be a burden on the host.
func (f fw) setGate(ctx context.Context, env core.Env, text []byte) error {
	if err := nftGate(ctx, env, text, "-c"); err != nil {
		return err
	}
	old, err := f.hostGate()
	if err != nil {
		return err
	}
	ops := []dockerOp{gateFileOp(text)}
	if !old.withUnit() {
		ops = append(ops, f.gateUnitOp(true))
	}
	for _, op := range append(ops, f.gateTableOp(text, old.file.Data)) {
		if err := runDockerEffect(ctx, env, f.d, op); err != nil {
			return err
		}
	}
	return nil
}

// removeGate takes the gate away once UFW's part is loaded as its files say:
// until then the gate is what keeps ports closed.
func (f fw) removeGate(ctx context.Context, env core.Env) error {
	cfg, err := f.d.readConfig(f.d.root)
	if err != nil {
		return fmt.Errorf("firewall: remove the table for Docker: %w", err)
	}
	cur, err := f.d.readLoaded(ctx, env)
	if err != nil {
		return fmt.Errorf("firewall: remove the table for Docker: %w", err)
	}
	if err := f.asPredicted(cfg, cur); err != nil {
		return err
	}
	now, err := f.hostGate()
	if err != nil {
		return err
	}
	var ops []dockerOp
	if gateIsLoaded(cur.NFT) {
		ops = append(ops, f.gateTableOp(nil, nil))
	}
	if now.unit.Present || now.on {
		ops = append(ops, f.gateUnitOp(false))
	}
	if now.file.Present {
		ops = append(ops, gateFileOp(nil))
	}
	for _, op := range ops {
		if err := runDockerEffect(ctx, env, f.d, op); err != nil {
			return err
		}
	}
	return nil
}

func gateFileOp(text []byte) dockerOp {
	return dockerOp{Kind: core.EffectModify, Resource: deGateFile, After: fileHash(core.RestoreEntry{Data: text, Present: text != nil}),
		apply: func(ctx context.Context, env core.Env) error { return writeGate(ctx, env, text) }}
}

func (f fw) gateUnitOp(on bool) dockerOp {
	after := gateUnitState{File: gateAbsent}
	if on {
		after = gateUnitState{File: fileHash(core.RestoreEntry{Data: []byte(gateUnitText), Present: true}), On: true}
	}
	return dockerOp{Kind: core.EffectModify, Resource: deGateUnit, After: after,
		apply: func(ctx context.Context, env core.Env) error { return setGateUnit(ctx, env, on) }}
}

// gateTableOp loads the gate text, or removes the table for nil. When something
// else is loaded afterwards, the table goes back to old, the file's text before,
// so that the change can be undone as a whole.
func (f fw) gateTableOp(text, old []byte) dockerOp {
	return dockerOp{Kind: core.EffectModify, Resource: deGateTable, After: gateHash(withGateText(nil, text)),
		apply: func(ctx context.Context, env core.Env) error {
			if err := nftGate(ctx, env, text); err != nil || text == nil {
				return err
			}
			cur, err := f.d.readLoaded(ctx, env)
			if err == nil {
				err = gateMismatch(text, cur.NFT)
			}
			if err == nil {
				return nil
			}
			return errors.Join(err, nftGate(context.WithoutCancel(ctx), env, old))
		}}
}

// gateMismatch fails when n has not loaded the gate of text, or has one for nil.
func gateMismatch(text []byte, n *fwstate.DockerNFT) error {
	chain := gateBase
	switch there := gateIsLoaded(n); {
	case text == nil && there:
		return mismatch("%s is still loaded after the change", gateName)
	case text == nil:
		return nil
	case there:
		if chain = gateDiffers(text, n); chain == "" {
			return nil
		}
	}
	return mismatch("%s differs after the change: chain %s", gateName, chain)
}

// nftGate has nft load the gate text, or remove the table for nil. With the
// option -c nft only says whether it would.
func nftGate(ctx context.Context, env core.Env, text []byte, options ...string) error {
	if text == nil {
		text = []byte(gateRemoval)
	}
	res, err := env.Exec.Run(ctx, core.Cmd{Path: nftPath, Args: append(options, "-f", "-"), Stdin: text})
	failed := "load " + gateName + ": "
	switch {
	case err != nil:
		return errcode.Wrap(errcode.FirewallUnsupportedIntegration, err, failed+"the program nft could not be run")
	case res.ExitCode != 0:
		line, _, _ := strings.Cut(strings.TrimSpace(string(res.Stderr)), "\n")
		return errcode.New(errcode.FirewallUnsupportedIntegration, failed+cmp.Or(line, fmt.Sprintf("nft exited %d", res.ExitCode)))
	}
	return nil
}

// writeGate writes the gate's file, or removes it for nil.
func writeGate(ctx context.Context, env core.Env, text []byte) error {
	if text == nil {
		return env.Files.Remove(ctx, ID, gatePath)
	}
	return env.Files.WriteFile(ctx, ID, gatePath, text, gateMode)
}

// setGateUnit makes systemd load the gate's file at boot, or takes the unit away.
// The uninstall gives a module no units and takes away every one that Darkpanel
// has written by itself.
func setGateUnit(ctx context.Context, env core.Env, on bool) error {
	if env.Units == nil {
		return nil
	}
	if on {
		if err := env.Files.WriteFile(ctx, ID, gateUnit, []byte(gateUnitText), 0o644); err != nil {
			return err
		}
		if err := env.Units.Reload(ctx); err != nil {
			return err
		}
		return env.Units.Enable(ctx, gateUnitName)
	}
	// systemd refuses to stop or disable a unit whose file it does not know.
	st, err := env.Units.State(ctx, gateUnitName)
	if err == nil && st.LoadState == "loaded" {
		err = errors.Join(env.Units.Stop(ctx, gateUnitName), env.Units.Disable(ctx, gateUnitName))
	}
	if err != nil {
		return err
	}
	if err := env.Files.Remove(ctx, ID, gateUnit); err != nil {
		return err
	}
	return env.Units.Reload(ctx)
}

// verifyGate checks that the gate is as the change left it.
func (f fw) verifyGate(ctx context.Context, env core.Env, effects []core.Effect) error {
	gate, _ := splitEffects(effects, isGate)
	for _, e := range gate {
		now, err := f.gateDoc(ctx, env, e.Resource)
		if err != nil {
			return fmt.Errorf("firewall: verify: %w", err)
		}
		if e.Post == nil || jsonEqual(mustJSON(now), e.Post.State) {
			continue
		}
		if e.Resource != deGateTable {
			return mismatch("%s is not as the change left it", map[string]string{deGateFile: gatePath, deGateUnit: gateUnitName}[e.Resource])
		}
		host, err := f.hostGate()
		if err != nil {
			return fmt.Errorf("firewall: verify: %w", err)
		}
		cur, err := f.d.readLoaded(ctx, env)
		if err != nil {
			return fmt.Errorf("firewall: verify: %w", err)
		}
		if err := gateMismatch(host.file.Data, cur.NFT); err != nil {
			return err
		}
	}
	return nil
}

func isGate(resource string) bool { return strings.HasPrefix(resource, nounGate+":") }

// snapshotGate is what a snapshot holds of the gate.
type snapshotGate struct {
	File []byte `json:"file,omitempty"` // the file's bytes; none when only the table was there
	Unit bool   `json:"unit,omitempty"` // the boot loaded it
}

// takeGate is the gate of a host whose loaded state is cur, nil without one.
func (f fw) takeGate(cur fwstate.Loaded) (*snapshotGate, error) {
	now, err := f.hostGate()
	if err != nil || !now.file.Present && !gateIsLoaded(cur.NFT) {
		return nil, err
	}
	return &snapshotGate{File: now.file.Data, Unit: now.on}, nil
}

// settleGate brings the gate to what a snapshot holds of it, the table with it.
// cur is the loaded state. A table whose file was missing stays as it is, because
// nobody has its text. It can run twice.
func (f fw) settleGate(ctx context.Context, env core.Env, was *snapshotGate, cur fwstate.Loaded) error {
	now, err := f.hostGate()
	if err != nil {
		return err
	}
	unit := func(on bool) error {
		if on && now.withUnit() || !on && !now.unit.Present && !now.on {
			return nil
		}
		return setGateUnit(ctx, env, on)
	}
	if was != nil && was.File != nil {
		if err := writeGate(ctx, env, was.File); err != nil {
			return err
		}
		if err := unit(was.Unit); err != nil {
			return err
		}
		return nftGate(ctx, env, was.File)
	}
	if was == nil && gateIsLoaded(cur.NFT) {
		if err := nftGate(ctx, env, nil); err != nil {
			return err
		}
	}
	if err := unit(was != nil && was.Unit); err != nil {
		return err
	}
	if now.file.Present {
		return writeGate(ctx, env, nil)
	}
	return nil
}

// undoGate is settleGate at the end of the undo of a change whose snapshot is s, but
// for a gate that would go although the host needs it by now (gateAfterUndo).
func (f fw) undoGate(ctx context.Context, env core.Env, s snapshot, cur fwstate.Loaded, emergency bool) error {
	if g := f.gateAfterUndo(ctx, env, s, cur, emergency); g != nil {
		err := f.settleGate(ctx, env, g, cur)
		if err == nil {
			return nil
		}
		env.Log.Warn("firewall: the undo cannot leave Darkpanel's table for Docker loaded", "snapshot", s.ID, "error", err)
	}
	return f.settleGate(ctx, env, s.State.Gate, cur)
}

// gateAfterUndo is the gate that a host has after an undo although the snapshot s has
// none, nil for that of the snapshot: with the integration on and Docker's rules in
// nftables, nothing but the gate keeps a denied source out once the host has started
// anew. It has the rules that the undo has brought back, and the background pass does
// the rest. While Docker does not answer it is the one that is there, which may know a
// rule of the change, so an emergency, which is to let the admin in, takes it away.
func (f fw) gateAfterUndo(ctx context.Context, env core.Env, s snapshot, cur fwstate.Loaded, emergency bool) *snapshotGate {
	if !s.State.Docker || !s.State.Enabled || s.State.Gate != nil && s.State.Gate.File != nil || !dockerOnNFT(cur) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, undoAsksDocker)
	defer cancel()
	cfg, err := f.d.readConfig(f.d.root)
	var st dockerState
	if err == nil {
		st, err = f.dockerState(ctx, env, cur)
	}
	switch {
	case err != nil:
		env.Log.Warn("firewall: the undo cannot tell what Darkpanel's table for Docker should hold", "snapshot", s.ID, "error", err)
		now, err := f.hostGate()
		if err != nil || !now.file.Present || emergency {
			return nil
		}
		return &snapshotGate{File: now.file.Data, Unit: true}
	case !st.available && emergency:
		return nil
	}
	if text := gateText(cfg, st); text != nil {
		return &snapshotGate{File: text, Unit: true}
	}
	return nil
}

// repairGate is the change of a repair that only writes and loads the gate.
func (f fw) repairGate(cfg fwstate.Config, cur fwstate.Loaded, st dockerState) (change, error) {
	c := change{gateOnly: true}
	if !st.cfg.Enabled {
		return c, errcode.New(errcode.InvalidInput, "the Docker integration is off, so there is nothing to repair")
	}
	if gateText(cfg, st) == nil {
		why := "there is nothing to prepare: UFW is off"
		switch {
		case !st.available:
			why = "Docker is unavailable: " + st.reason
		case !st.onNFT() && !st.nftNext():
			why = "there is nothing to prepare: Docker uses iptables, and its next start does not use nftables"
		case st.det.NoNFT:
			why = "install the nftables package: without the program nft neither Docker nor Darkpanel can use nftables"
		}
		return c, errcode.New(errcode.FirewallUnsupportedIntegration, why)
	}
	out, err := f.withGate(c, cfg, cur, st)
	if err != nil {
		return c, err
	}
	return out, nil
}
