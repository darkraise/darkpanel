package firewall

import (
	"context"
	"fmt"
	"slices"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
)

// dockerRestoreSide is the Docker integration's logical state on one side of
// a restore: its flag and settings, and its container rules.
type dockerRestoreSide struct {
	cfg  dockerConfig
	rows []dockerfw.ContainerRule
}

// readDockerRestoreSide reads the stored Docker state, rows in id order.
func readDockerRestoreSide(ctx context.Context, db *store.DB) (dockerRestoreSide, error) {
	cfg, err := readDockerConfig(ctx, db)
	if err != nil {
		return dockerRestoreSide{}, fmt.Errorf("firewall: read the Docker state: %w", err)
	}
	rows, err := listContainerRules(ctx, db)
	if err != nil {
		return dockerRestoreSide{}, fmt.Errorf("firewall: read the Docker state: %w", err)
	}
	return dockerRestoreSide{cfg: cfg, rows: rows}, nil
}

// snapshotDockerSide is the Docker state snapshot s records. A snapshot
// taken before the integration existed holds no settings and restores the
// default ones.
func snapshotDockerSide(s snapshot) dockerRestoreSide {
	cfg := dockerConfig{Enabled: s.State.Docker, Settings: dockerfw.DefaultSettings()}
	if p := s.State.DockerSettings; p != nil {
		cfg.Settings = *p
	}
	return dockerRestoreSide{cfg: cfg, rows: s.State.ContainerRules}
}

// withDockerRestore returns c with the flag, settings and container-row
// changes that bring the Docker state from now to want, and every other
// field of c as it was. Rows are told apart by id alone, since a row is
// never edited. It writes no block file and asks for no reload: the
// snapshot's own files carry the block or lack it, and a restore of an
// active UFW reloads anyway.
func withDockerRestore(c change, now, want dockerRestoreSide) change {
	if now.cfg.Enabled != want.cfg.Enabled {
		flag := want.cfg.Enabled
		c.flag = &flag
	}
	if !slices.Equal(now.cfg.Settings.PrivateSources, want.cfg.Settings.PrivateSources) ||
		!slices.Equal(now.cfg.Settings.ForwardExemptions, want.cfg.Settings.ForwardExemptions) {
		s := want.cfg.Settings
		c.sources = &s
	}
	nowIDs := make(map[string]bool, len(now.rows))
	for _, r := range now.rows {
		nowIDs[r.ID] = true
	}
	wantIDs := make(map[string]bool, len(want.rows))
	for _, r := range want.rows {
		wantIDs[r.ID] = true
		if !nowIDs[r.ID] {
			c.rowsAdd = append(c.rowsAdd, r)
		}
	}
	for _, r := range now.rows {
		if !wantIDs[r.ID] {
			c.rowsDel = append(c.rowsDel, r.ID)
		}
	}
	// Only an integration that is on has chains loaded; cleaning up while it
	// stays off would refuse a host whose DOCKER-USER holds the operator's
	// own rules.
	c.cleanup = now.cfg.Enabled && !want.cfg.Enabled
	return c
}

// dockerRestoreChange returns c, a restore of snapshot s, with the changes that
// bring the stored Docker state to the snapshot's. It refuses a restore after which
// the integration, which is then the snapshot's flag, is on with an incoming
// policy of ACCEPT.
func (f fw) dockerRestoreChange(ctx context.Context, env core.Env, c change, s snapshot) (change, error) {
	want := snapshotDockerSide(s)
	final, err := f.snapshotConfig(s)
	if err != nil {
		return change{}, err
	}
	if err := refuseOpenIncoming(want.cfg.Enabled, final); err != nil {
		return change{}, err
	}
	now, err := readDockerRestoreSide(ctx, env.DB)
	if err != nil {
		return change{}, err
	}
	return withDockerRestore(c, now, want), nil
}

// repairRestoreChange is the change that repairs another one by bringing back its
// snapshot s: everything as it was before, but with the rules and the gate that
// belong to the backend Docker uses by now. With them come the note about UFW's
// default for routed traffic and, where nothing speaks against it, the setting that
// keeps Docker on iptables.
func (f fw) repairRestoreChange(ctx context.Context, env core.Env, s snapshot, cfg fwstate.Config, cur fwstate.Loaded) (change, error) {
	c, err := f.restoreChange(ctx, env, change{repair: true}, s, cfg, cur)
	if err != nil {
		return change{}, err
	}
	if !s.State.Docker || !s.State.Pinned {
		return f.withoutPin(ctx, env, c)
	}
	pin, err := f.pinNow(ctx, env)
	if err != nil || pin.Darkpanel {
		return c, err
	}
	return withPin(c, f.repinReason(ctx, env)), nil
}

// snapshotRestoreChange is the change that restores snapshot s. The setting that
// keeps Docker on iptables goes when the integration ends off and is left alone
// otherwise: a snapshot of last month does not write into Docker's file.
func (f fw) snapshotRestoreChange(ctx context.Context, env core.Env, s snapshot, cfg fwstate.Config, cur fwstate.Loaded) (change, error) {
	c, err := f.restoreChange(ctx, env, change{}, s, cfg, cur)
	if err != nil || s.State.Docker {
		return c, err
	}
	return f.withoutPin(ctx, env, c)
}

// restoreChange is c as the change that restores snapshot s on a host whose Docker
// may use another backend by now. With the integration on afterwards, the host gets
// the rules and the gate that belong to the backend in use.
func (f fw) restoreChange(ctx context.Context, env core.Env, c change, s snapshot, cfg fwstate.Config, cur fwstate.Loaded) (change, error) {
	c.restore = &s
	c, err := f.dockerRestoreChange(ctx, env, c, s)
	if err != nil {
		return change{}, err
	}
	if !s.State.Docker {
		host, err := readDockerHost(ctx, env.DB)
		if err != nil {
			return change{}, err
		}
		return f.toGate(c.noted(host, s.State.RoutedBefore), nil, cur)
	}
	st, err := f.dockerState(ctx, env, cur)
	if err != nil {
		return change{}, err
	}
	next, err := f.snapshotConfig(s)
	if err != nil {
		return change{}, err
	}
	if c.files, next, err = f.forBackend(next, cur, st.after(c), newULID(env)); err != nil {
		return change{}, err
	}
	was := s.State.RoutedBefore
	if st.onNFT() && next.DefaultForward == "ACCEPT" {
		op, err := defaultOp("routed", "DROP")
		if err != nil {
			return change{}, err
		}
		if next, err = f.edit(next, op.Args); err != nil {
			return change{}, err
		}
		was = routedAllow
		c.notes = append(c.notes, core.DiffLine{Op: " ", Text: "the snapshot's default for routed traffic is allow, and becomes deny, which the Docker integration needs while Docker uses its nftables backend"})
	}
	if was == routedAllow && (cfg.DefaultForward == "ACCEPT" || !cfg.Enabled) {
		if c.forwarded, err = f.forwardedOn(st); err != nil {
			return change{}, err
		}
	}
	c = c.noted(st.host, was)
	c.restore = &s
	s.Entries = slices.Clone(s.Entries)
	for i, e := range s.Entries {
		s.Entries[i] = next.Files[e.Path]
	}
	if cfg.Enabled && !next.Enabled {
		return f.toGate(c, nil, cur)
	}
	if st, err = withSnapshotGate(&c, s, cur, st); err != nil {
		return change{}, err
	}
	return f.withGate(c, next, cur, st)
}

// withSnapshotGate is st with the gate of snapshot s when c brings other container rules
// back while Docker does not answer: nobody can tell then what the rules come to, and
// the gate that is loaded has those of today. Without a gate in the snapshot the restore
// is refused, because UFW's part of it has no line for the mark either and containers
// would lose their connections. A repair has to end also then, and keeps today's gate.
func withSnapshotGate(c *change, s snapshot, cur fwstate.Loaded, st dockerState) (dockerState, error) {
	if st.available || !st.onNFT() && !st.nftNext() && !st.gateLoaded && st.gateFile == nil {
		return st, nil
	}
	has := s.State.Gate != nil && s.State.Gate.File != nil
	same := c.flag == nil && c.sources == nil && len(c.rowsAdd)+len(c.rowsDel) == 0
	switch {
	case has && same, !has && c.repair:
		return st, nil
	case has && !markTaken(cur):
		st.gateFile = s.State.Gate.File
		c.notes = append(c.notes, core.DiffLine{Op: " ", Text: gateName + " is that of the snapshot, and follows the containers of today once Docker answers: " + st.reason})
		return st, nil
	}
	return st, errcode.New(errcode.FirewallUnsupportedIntegration, "the snapshot cannot come back while the integration is on and Docker is unavailable: "+st.reason)
}

// forBackend is the configuration cfg of a snapshot with Darkpanel's rules for
// Docker as the backend in use needs them, for the state st that the restore leads
// to. files are the after files that change with that. A snapshot whose rules
// belong to that backend already is left alone on iptables, where the background
// pass brings them in step with the containers of today.
func (f fw) forBackend(cfg fwstate.Config, cur fwstate.Loaded, st dockerState, newID func() string) (files map[string][]byte, next fwstate.Config, err error) {
	if st.onNFT() {
		if files, err = withoutTakenMark(cfg, cur); err != nil {
			return nil, cfg, err
		}
	}
	switch {
	case files != nil:
		next, err = overlayBlockFiles(cfg, files)
		return files, next, err
	case !cfg.Enabled || st.gateAlone() || !st.onNFT() && !marksIn(cfg):
		return nil, cfg, nil
	}
	if files, err = blockFiles(cfg, st, true); err != nil {
		return nil, cfg, err
	}
	rules, held, _ := besideOthers(cfg, realizedRules(st), nil)
	ops, err := containerRuleOps(cfg, rules, held, newID)
	if err != nil {
		return nil, cfg, err
	}
	if next, err = overlayBlockFiles(cfg, files); err != nil {
		return nil, cfg, err
	}
	if next, err = f.edit(next, vectors(ops)...); err != nil {
		return nil, cfg, err
	}
	return files, next, nil
}

// markTaken reports whether a rule of another program uses the gate's mark on a host
// whose UFW does not go by it.
func markTaken(cur fwstate.Loaded) bool {
	return dockerfw.MarkInUse(cur) != "" && !dockerfw.HasMarkLine(cur.V4, fwstate.V4) && !dockerfw.HasMarkLine(cur.V6, fwstate.V6)
}

// withoutTakenMark are the after files of cfg without UFW's line for that mark, nil
// where they can stay: the line would let the other program's packets pass, and once
// UFW goes by the mark the gate takes it off them.
func withoutTakenMark(cfg fwstate.Config, cur fwstate.Loaded) (map[string][]byte, error) {
	if !marksIn(cfg) || !markTaken(cur) {
		return nil, nil
	}
	return blockFiles(cfg, dockerState{}, false)
}
