package system

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// autoUpgradesFile sets the periodic apt values unattended-upgrades needs; it
// sorts after the distribution's 20auto-upgrades, so it wins.
const autoUpgradesFile = "/etc/apt/apt.conf.d/52darkpanel-auto-upgrades"

// AutoupdatesInput is the input of system.autoupdates.set.
type AutoupdatesInput struct {
	Enabled bool `json:"enabled" jsonschema_description:"Turn automatic security updates on or off."`
}

// AutoupdatesSet is the output of system.autoupdates.set.
type AutoupdatesSet struct {
	Installed bool `json:"installed"`
	Enabled   bool `json:"enabled"`
}

func (m module) autoupdatesSetAction() core.ActionDef {
	return core.DefineTask[AutoupdatesInput, AutoupdatesSet](core.ActionSpec{
		Name: ID + ".autoupdates.set", Version: 1,
		Summary:      "Turn unattended-upgrades' automatic updates on or off.",
		Class:        core.ClassCompensable,
		Side:         core.SideAgent,
		LockKeys:     []string{aptLockKey},
		ApplyTimeout: 2 * time.Minute,
	}, autoupdatesHandler{m: m})
}

type autoupdatesHandler struct{ m module }

// autoUpgradesContent turns on all that automatic updates need. Off leaves
// APT::Periodic::Enable alone, which stops the rest of apt's daily work too.
func autoUpgradesContent(on bool) []byte {
	if !on {
		return []byte(periodicLists + " \"0\";\n" + periodicUpgrade + " \"0\";\n")
	}
	return []byte(periodicEnable + " \"1\";\n" + periodicLists + " \"1\";\n" + periodicUpgrade + " \"1\";\n")
}

// takesEffect refuses when apt's settings say something else than on although
// autoUpgradesFile asks for it: apt reads other files after it.
func takesEffect(ctx context.Context, env core.Env, on bool) error {
	conf, err := aptSettings(ctx, env)
	if err != nil {
		return err
	}
	days, name := conf.upgradeInterval()
	if (days > 0) == on {
		return nil
	}
	if !on {
		name = periodicUpgrade
	}
	return errcode.New(errcode.SystemSettingOverridden, fmt.Sprintf("apt still has %s %q: /etc/apt/apt.conf, or a file in /etc/apt/apt.conf.d that sorts after %s, sets it; change it there, then try again",
		name, conf.get(name), path.Base(autoUpgradesFile)))
}

// requireUnattended refuses when unattended-upgrades is not installed.
func requireUnattended(ctx context.Context, env core.Env) error {
	versions, err := installedVersions(ctx, env)
	if err != nil {
		return err
	}
	if _, ok := versions["unattended-upgrades"]; !ok {
		return errcode.New(errcode.SystemUnattendedAbsent, "Install unattended-upgrades first.")
	}
	return nil
}

// fileState is the content of autoUpgradesFile as a JSON string, with its
// mode and owner as Version, or null when the file does not exist.
func (m module) fileState() (core.StateDoc, error) {
	b, err := m.d.readFile(autoUpgradesFile)
	if errors.Is(err, fs.ErrNotExist) {
		return core.StateDoc{State: json.RawMessage("null")}, nil
	}
	if err != nil {
		return core.StateDoc{}, fmt.Errorf("system: read %s: %w", autoUpgradesFile, err)
	}
	// Version carries the mode and owner the undo restores. Observe reports
	// it too, so a settlement that finds the file unchanged sees exactly
	// Before; undo compares State only.
	owner, err := m.fileOwner(autoUpgradesFile)
	if err != nil {
		return core.StateDoc{}, err
	}
	doc := contentState(b)
	if doc.Version, err = json.Marshal(owner); err != nil {
		return core.StateDoc{}, err
	}
	return doc, nil
}

func contentState(b []byte) core.StateDoc {
	s, _ := json.Marshal(string(b))
	return core.StateDoc{State: s}
}

func (h autoupdatesHandler) Plan(ctx context.Context, env core.Env, in AutoupdatesInput) (core.PlanOutcome, error) {
	if err := requireUnattended(ctx, env); err != nil {
		return core.PlanOutcome{}, err
	}
	cur, err := h.m.fileState()
	if err != nil {
		return core.PlanOutcome{}, err
	}
	sum := sha256.Sum256(cur.State)
	out := core.PlanOutcome{StateHash: hex.EncodeToString(sum[:])}
	if bytes.Equal(cur.State, contentState(autoUpgradesContent(in.Enabled)).State) {
		return out, takesEffect(ctx, env, in.Enabled)
	}
	word := "off"
	if in.Enabled {
		word = "on"
	}
	out.Diff = []core.DiffLine{{Op: "+", Text: "Turn automatic updates " + word + " (" + autoUpgradesFile + ")"}}
	return out, nil
}

func (h autoupdatesHandler) Task(ctx context.Context, env core.Env, in AutoupdatesInput) (AutoupdatesSet, error) {
	if err := requireUnattended(ctx, env); err != nil {
		return AutoupdatesSet{}, core.Definite(err)
	}
	before, err := h.m.fileState()
	if err != nil {
		return AutoupdatesSet{}, core.Definite(err)
	}
	data := autoUpgradesContent(in.Enabled)
	after := contentState(data)
	seq, err := env.Effects.Intend(ctx, core.Effect{
		Kind: core.EffectModify, Resource: ID + ".autoupdates:" + autoUpgradesFile, Local: true, InverseLocal: true,
		Before: before, After: &after,
	}, nil)
	if err != nil {
		return AutoupdatesSet{}, err
	}
	if err := env.Files.Restore(ctx, ID, core.RestoreEntry{Path: autoUpgradesFile, Present: true, Mode: 0o644, Data: data}); err != nil {
		return AutoupdatesSet{}, err
	}
	if err := env.Effects.Made(ctx, seq, ID+".autoupdates:"+autoUpgradesFile, after); err != nil {
		return AutoupdatesSet{}, err
	}
	return AutoupdatesSet{Installed: true, Enabled: in.Enabled}, nil
}

// Verify checks that the file holds the requested values and that apt goes by
// them.
func (h autoupdatesHandler) Verify(ctx context.Context, env core.Env, in AutoupdatesInput, _ AutoupdatesSet) error {
	cur, err := h.m.fileState()
	if err != nil {
		return err
	}
	if !bytes.Equal(cur.State, contentState(autoUpgradesContent(in.Enabled)).State) {
		return fmt.Errorf("system: %s does not hold the requested values", autoUpgradesFile)
	}
	return takesEffect(ctx, env, in.Enabled)
}

func (h autoupdatesHandler) Observe(_ context.Context, _ core.Env, e core.Effect) (core.Observation, error) {
	cur, err := h.m.fileState()
	if err != nil {
		return core.Observation{}, err
	}
	return core.Observation{Current: cur, Resource: e.Resource, Matches: 1, Exclusive: true}, nil
}

// Inverse puts back the file the change found, with its mode and owner, or
// removes it, through the platform's managed-file restore.
func (h autoupdatesHandler) Inverse(ctx context.Context, env core.Env, e core.Effect) (core.InverseResult, error) {
	var prior *string
	if err := json.Unmarshal(e.Before.State, &prior); err != nil {
		return core.InverseResult{}, core.Definite(fmt.Errorf("system: read the effect's prior state: %w", err))
	}
	entry := core.RestoreEntry{Path: autoUpgradesFile}
	if prior != nil {
		owner := fileOwner{Mode: 0o644}
		if len(e.Before.Version) > 0 {
			if err := json.Unmarshal(e.Before.Version, &owner); err != nil {
				return core.InverseResult{}, core.Definite(fmt.Errorf("system: read the effect's prior mode: %w", err))
			}
		}
		entry.Present, entry.Data, entry.Mode, entry.UID, entry.GID = true, []byte(*prior), owner.Mode, owner.UID, owner.GID
	}
	return core.InverseResult{}, env.Files.Restore(ctx, ID, entry)
}

// fileOwner is a file's permission bits and owner.
type fileOwner struct {
	Mode fs.FileMode `json:"mode"`
	UID  int         `json:"uid"`
	GID  int         `json:"gid"`
}

func (m module) fileOwner(name string) (fileOwner, error) {
	mode, uid, gid, err := m.d.stat(name)
	if err != nil {
		return fileOwner{}, fmt.Errorf("system: stat %s: %w", name, err)
	}
	return fileOwner{Mode: mode.Perm(), UID: uid, GID: gid}, nil
}
