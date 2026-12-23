package firewall

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"syscall"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerread"
)

// deResourcePin is the setting in Docker's own file that keeps Docker on
// iptables: the pin.
const deResourcePin = nounSetting + ":docker-backend"

// pinState is the State of deResourcePin. Another edit of the file does not
// change it.
type pinState struct {
	Value     string `json:"value"`     // what the file sets: "" for nothing, and pinUnreadable
	Darkpanel bool   `json:"darkpanel"` // and Darkpanel wrote it
}

// pinUnreadable stands for a file from which the setting cannot be told.
const pinUnreadable = "unreadable"

const (
	pinCheck  = `"sudo dockerd --validate --config-file=` + dockerfw.DaemonFile + `"`
	pinFailed = "Docker's backend cannot be kept in " + dockerfw.DaemonFile + ": "
	pinLine   = dockerfw.DaemonFile + ": firewall-backend = iptables"
	pinGone   = dockerfw.DaemonFile + ": firewall-backend removed"
)

// daemonFile reads Docker's file as a restore entry, which is not present when
// there is none, nor a directory for it. A link or anything else that is no file is
// not read, and regular is false.
func (f fw) daemonFile() (e core.RestoreEntry, regular bool, err error) {
	e = core.RestoreEntry{Path: dockerfw.DaemonFile, Mode: 0o644}
	info, err := os.Lstat(f.hostPath(dockerfw.DaemonFile))
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return e, true, nil
	}
	if err != nil {
		return e, false, fmt.Errorf("firewall: %w", err)
	}
	if !info.Mode().IsRegular() {
		return e, false, nil
	}
	if e.Data, err = dockerread.ReadFile(f.d.root, dockerfw.DaemonFile); err != nil {
		return e, false, fmt.Errorf("firewall: read %s: %w", dockerfw.DaemonFile, err)
	}
	e.Present, e.Mode = true, info.Mode().Perm()
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		e.UID, e.GID = int(st.Uid), int(st.Gid)
	}
	return e, true, nil
}

// pinNow reads the pin as it is. A file that cannot be read is an error only while
// the pin in it is Darkpanel's: no other change of the firewall depends on it.
func (f fw) pinNow(ctx context.Context, env core.Env) (pinState, error) {
	host, err := readDockerHost(ctx, env.DB)
	if err != nil {
		return pinState{}, err
	}
	file, regular, err := f.daemonFile()
	if err != nil && host.Pinned {
		return pinState{}, err
	}
	var s pinState
	if o, err := dockerfw.ReadDaemon(file.Data); err != nil || !regular {
		s.Value = pinUnreadable
	} else if o.Backend != nil {
		s.Value = string(*o.Backend)
	}
	s.Darkpanel = host.Pinned && s.Value == string(dockerfw.BackendIPTables)
	return s, nil
}

// pinBlocked says why Darkpanel cannot write the pin, "" when it can. It asks
// Docker nothing, so Docker may still refuse the file (daemonRefuses). The text
// reads behind pinFailed.
func (f fw) pinBlocked(env core.Env, st dockerState) string {
	switch {
	case !st.available:
		return st.reason
	case st.det.Driver != string(dockerfw.BackendIPTables):
		return fmt.Sprintf("Docker's firewall backend is %q", st.det.Driver)
	case !dockerfw.PinnedFrom(st.det.Version):
		return "Docker knows this setting from 29.0 on, and this host has " + st.det.Version
	}
	return f.pinObstacle(env, st.start, st.startErr)
}

// pinObstacle is the part of pinBlocked that needs no running Docker: its
// settings and its file.
func (f fw) pinObstacle(env core.Env, start dockerread.Start, startErr error) string {
	switch {
	case startErr != nil:
		return strings.TrimPrefix(startErr.Error(), dockerfw.DaemonFile+": ")
	case start.Backend != "":
		return fmt.Sprintf(`"firewall-backend" is set to %q already in %s`, start.Backend, start.SetIn)
	case start.SetIn != "":
		return `"firewall-backend" has an empty value in ` + start.SetIn
	case start.ConfigFile == "":
		return "Docker is told to read no file"
	case start.ConfigFile != dockerfw.DaemonFile:
		return "Docker reads " + start.ConfigFile + " instead"
	}
	file, regular, err := f.daemonFile()
	switch {
	case err != nil:
		return "it cannot be read"
	case !regular:
		return "it is not a regular file"
	}
	if _, err := dockerfw.PinBackend(file.Data); err != nil {
		return err.Error()
	}
	if w, ok := env.Files.(core.RestoreChecker); ok {
		switch err := w.MayRestore(ID, dockerfw.DaemonFile); {
		case errors.Is(err, syscall.ELOOP):
			return "its directory is a link"
		case err != nil && !errors.Is(err, fs.ErrNotExist):
			return strings.TrimPrefix(err.Error(), "platform: ")
		}
	}
	if f.dockerd() == "" {
		return "dockerd is neither in /usr/bin nor in /usr/sbin, so nothing can check the file with " + pinCheck
	}
	return ""
}

// dockerd is the daemon's program, "" when it is not where the packages put it.
func (f fw) dockerd() string {
	for _, p := range []string{"/usr/bin/dockerd", "/usr/sbin/dockerd"} {
		if f.regular(p) == nil {
			return p
		}
	}
	return ""
}

// daemonRefuses has Docker check its file and says why it would not start with
// it, "" when it would. What Docker says itself is left out, because it can
// repeat values of the file.
func (f fw) daemonRefuses(ctx context.Context, env core.Env) string {
	res, err := env.Exec.Run(ctx, core.Cmd{Path: f.dockerd(), Args: []string{"--validate", "--config-file=" + dockerfw.DaemonFile}})
	switch {
	case err != nil:
		return "the file could not be checked with " + pinCheck
	case res.ExitCode != 0:
		return "Docker refuses the file; " + pinCheck + " says why"
	}
	return ""
}

// pinReason is pinBlocked with Docker's judgement of the file as it is.
func (f fw) pinReason(ctx context.Context, env core.Env, st dockerState) string {
	return f.withJudgement(ctx, env, f.pinBlocked(env, st))
}

// repinReason is pinReason for a pin that was there before: whether Docker
// answers now does not matter.
func (f fw) repinReason(ctx context.Context, env core.Env) string {
	start, err := dockerread.NextStart(f.d.root, dockerread.DaemonPID(f.d.root))
	return f.withJudgement(ctx, env, f.pinObstacle(env, start, err))
}

func (f fw) withJudgement(ctx context.Context, env core.Env, reason string) string {
	if file, _, err := f.daemonFile(); reason != "" || err != nil || !file.Present {
		return reason
	}
	return f.daemonRefuses(ctx, env)
}

// pinWish is what a change does to the pin: it writes it (on) or takes it out. With
// spare the change goes on where the file cannot be written after all.
type pinWish struct{ on, spare bool }

// withPin is c with the pin, or with a line that gives the reason against it.
func withPin(c change, reason string) change {
	if reason != "" {
		c.notes = append(slices.Clone(c.notes), core.DiffLine{Op: " ", Text: pinFailed + reason})
		return c
	}
	return c.pinned(true)
}

// withoutPin is c with the pin taken out, when it is Darkpanel's. Once somebody
// else has changed the setting, only the note goes that it was.
func (f fw) withoutPin(ctx context.Context, env core.Env, c change) (change, error) {
	host, err := readDockerHost(ctx, env.DB)
	if err != nil || !host.Pinned {
		return c, err
	}
	now, err := f.pinNow(ctx, env)
	if err != nil {
		return c, err
	}
	if !now.Darkpanel {
		c.pin = &pinWish{}
		return c, nil
	}
	return c.pinned(false), nil
}

func (c change) pinned(on bool) change {
	line := core.DiffLine{Op: "-", Text: pinGone}
	if on {
		line = core.DiffLine{Op: "+", Text: pinLine}
	}
	c.pin, c.notes = &pinWish{on: on}, append(slices.Clone(c.notes), line)
	return c
}

// pinChange is the change that writes the pin and nothing else.
func (f fw) pinChange(ctx context.Context, env core.Env, st dockerState) (change, error) {
	c := change{pinOnly: true}
	if reason := f.pinReason(ctx, env, st); reason != "" {
		return c, errcode.New(errcode.FirewallUnsupportedIntegration, pinFailed+reason)
	}
	return c.pinned(true), nil
}

// pinOp does what w says.
func (f fw) pinOp(w pinWish) dockerOp {
	op := dockerOp{Kind: core.EffectModify, Resource: deResourcePin, After: pinState{}, apply: f.unpin}
	if w.on {
		op.After, op.apply = pinState{Value: string(dockerfw.BackendIPTables), Darkpanel: true}, f.pin
	}
	if w.spare {
		op.apply = f.pinOrNot
	}
	return op
}

// errPinWrite is in the errors of pin that say that the host did not take a file.
var errPinWrite = errors.New("firewall: a file for Docker was not written")

// unwritten is that error with what err says for the one who asked.
func unwritten(err error) error {
	return fmt.Errorf("%w: %w", errPinWrite, errcode.New(errcode.FirewallUnsupportedIntegration, pinFailed+strings.TrimPrefix(err.Error(), "platform: ")))
}

// pinOrNot is pin for a change that goes on without it where the host does not take
// the file. The effect is then as before, and the status goes on to offer the pin.
func (f fw) pinOrNot(ctx context.Context, env core.Env) error {
	err := f.pin(ctx, env)
	if !errors.Is(err, errPinWrite) {
		return err
	}
	if now, nowErr := f.pinNow(ctx, env); nowErr != nil || now.Darkpanel {
		return err
	}
	env.Log.Warn("firewall: the Docker integration is on, but nothing keeps Docker on iptables", "error", err)
	return nil
}

// pin puts the setting into Docker's file and has Docker check the result. When
// Docker refuses it, the file and the row are as before.
func (f fw) pin(ctx context.Context, env core.Env) error {
	old, regular, err := f.daemonFile()
	if err != nil {
		return err
	}
	if !regular {
		return errcode.New(errcode.FirewallUnsupportedIntegration, pinFailed+"it is not a regular file")
	}
	file := old
	file.Present = true
	if file.Data, err = dockerfw.PinBackend(old.Data); err != nil {
		return errcode.New(errcode.FirewallUnsupportedIntegration, pinFailed+err.Error())
	}
	before, err := readDockerHost(ctx, env.DB)
	if err != nil {
		return err
	}
	if dir := path.Dir(dockerfw.DaemonFile); !old.Present {
		maker, ok := env.Files.(core.DirMaker)
		if !ok {
			return errors.New("firewall: the file writer cannot make " + dir)
		}
		if err := maker.MakeDir(ctx, ID, dir); err != nil {
			return unwritten(err)
		}
	}
	after := before
	after.Pinned, after.PinCreated = true, !old.Present
	if err := writeDockerHost(ctx, env.DB, after); err != nil {
		return err
	}
	if err = env.Files.Restore(ctx, ID, file); err != nil {
		err = unwritten(err)
	} else if f.daemonRefuses(ctx, env) != "" {
		err = errcode.New(errcode.FirewallUnsupportedIntegration, pinFailed+"Docker does not accept the file with this setting in it. The file is as it was")
	}
	if err == nil {
		return nil
	}
	ctx = context.WithoutCancel(ctx)
	if undo := env.Files.Restore(ctx, ID, old); undo != nil {
		err = errors.Join(err, fmt.Errorf("firewall: write %s back: %w", dockerfw.DaemonFile, undo))
		// The row stays with a line that stands in the file, so that the undo takes it out.
		if now, nowErr := f.pinNow(ctx, env); nowErr != nil || now.Darkpanel {
			return errors.Join(err, nowErr)
		}
	}
	return errors.Join(err, writeDockerHost(ctx, env.DB, before))
}

// forgetPin drops the row of a pin whose line is not in Docker's file: an agent that
// was killed right before the write leaves one, and so does an admin who takes the
// line out. Whoever writes that line himself later would lose it with the integration.
func (f fw) forgetPin(ctx context.Context, env core.Env) error {
	host, err := readDockerHost(ctx, env.DB)
	if err != nil || !host.Pinned {
		return err
	}
	now, err := f.pinNow(ctx, env)
	if err != nil || now.Darkpanel || now.Value == pinUnreadable {
		return err
	}
	host.Pinned, host.PinCreated = false, false
	return writeDockerHost(ctx, env.DB, host)
}

// unpin takes the setting out again, and the file with it when Darkpanel made it
// and nobody has put anything else in. A file that says something else by now is
// left alone. The row goes last, so that a crash in between leaves no line that
// nobody would take out.
func (f fw) unpin(ctx context.Context, env core.Env) error {
	host, err := readDockerHost(ctx, env.DB)
	if err != nil || !host.Pinned {
		return err
	}
	file, regular, err := f.daemonFile()
	if err != nil {
		return err
	}
	if rest, err := dockerfw.UnpinBackend(file.Data); err != nil || !regular {
		env.Log.Warn("firewall: the setting that keeps Docker on iptables stays, because its file is not as Darkpanel wrote it", "file", dockerfw.DaemonFile)
	} else if !bytes.Equal(rest, file.Data) {
		file.Data = rest
		if empty := strings.Join(strings.Fields(string(rest)), ""); host.PinCreated && (empty == "" || empty == "{}") {
			file = core.RestoreEntry{Path: file.Path}
		}
		if err := env.Files.Restore(ctx, ID, file); err != nil {
			return errcode.New(errcode.FirewallUnsupportedIntegration, "Darkpanel's line cannot be taken out of "+dockerfw.DaemonFile+": "+strings.TrimPrefix(err.Error(), "platform: "))
		}
	}
	host.Pinned, host.PinCreated = false, false
	return writeDockerHost(ctx, env.DB, host)
}

// settlePin brings the pin back to what it was before the change that is undone.
// What somebody else has written there since stays, and it goes in again only
// when nothing speaks against it by now: an undo of firewall rules must not fail
// for it. It can run twice.
func (f fw) settlePin(ctx context.Context, env core.Env, was bool) error {
	if !was {
		return f.unpin(ctx, env)
	}
	now, err := f.pinNow(ctx, env)
	if err != nil || now.Darkpanel {
		return err
	}
	reason := f.repinReason(ctx, env)
	if reason == "" {
		if err = f.pin(ctx, env); err == nil {
			return nil
		}
		reason = err.Error()
	}
	env.Log.Warn("firewall: the undo does not keep Docker on iptables again", "reason", reason)
	return nil
}

// splitEffects splits the effects that a change made, or may have made, into
// those whose resource is one of these and the others.
func splitEffects(effects []core.Effect, these func(resource string) bool) (of, others []core.Effect) {
	for _, e := range effects {
		switch {
		case e.State == core.EffectSkipped:
		case these(e.Resource):
			of = append(of, e)
		default:
			others = append(others, e)
		}
	}
	return of, others
}

func isPin(resource string) bool { return resource == deResourcePin }

// apartAlone reports whether the effects of a change concern nothing but the pin
// and the gate. Its undo and its check then leave UFW alone, on a host whose rules
// may not be Darkpanel's to settle.
func apartAlone(effects []core.Effect) bool {
	of, others := splitEffects(effects, func(r string) bool { return isPin(r) || isGate(r) })
	return len(of) > 0 && len(others) == 0
}

// verifyPin checks that the pin is as the change left it.
func (f fw) verifyPin(ctx context.Context, env core.Env, effects []core.Effect) error {
	pin, _ := splitEffects(effects, isPin)
	for _, e := range pin {
		now, err := f.pinNow(ctx, env)
		if err != nil {
			return fmt.Errorf("firewall: verify: %w", err)
		}
		if e.Post != nil && !jsonEqual(mustJSON(now), e.Post.State) {
			return mismatch("%s is not as the change left it", dockerfw.DaemonFile)
		}
	}
	return nil
}

// dockerHash stands, in the hash of a plan, for what decides about the pin and the
// gate beside the loaded rules: Docker's settings, and the gate's file and unit. A
// file of Docker's that cannot be read keeps no other change from being planned.
func (f fw) dockerHash() (string, error) {
	file, _, unread := f.daemonFile()
	start, _ := dockerread.NextStart(f.d.root, dockerread.DaemonPID(f.d.root))
	gate, err := f.hostGate()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "%s %v %+v %s %s %t", fileHash(file), unread, start, fileHash(gate.file), fileHash(gate.unit), gate.on))
	return hex.EncodeToString(sum[:]), nil
}

// UpdateNotice is what the plan of an update of Docker says when the update may
// change Docker's firewall backend: the Docker integration is on, Docker uses
// iptables, and nothing names a backend. It names the way to prevent that on the
// Firewall page, or what is in its way, and is "" elsewhere.
func UpdateNotice(ctx context.Context, env core.Env) (string, error) {
	return productionFW().updateNotice(ctx, env)
}

func (f fw) updateNotice(ctx context.Context, env core.Env) (string, error) {
	cfg, err := readDockerConfig(ctx, env.DB)
	if err != nil || !cfg.Enabled {
		return "", err
	}
	start, startErr := dockerread.NextStart(f.d.root, dockerread.DaemonPID(f.d.root))
	if start.Backend != "" {
		return "", nil
	}
	// Without an answer nobody knows better than that Docker uses iptables.
	if MayAskDocker(ctx, env.Units) == nil {
		info, err := f.d.docker.Info(ctx)
		if err == nil && (dockerread.Driver(info) != string(dockerfw.BackendIPTables) || !dockerfw.PinnedFrom(info.ServerVersion)) {
			return "", nil
		}
	}
	const notice = "Docker may change its firewall backend with this update. "
	if reason := f.pinObstacle(env, start, startErr); reason != "" {
		return notice + pinFailed + reason, nil
	}
	return notice + `To stay on iptables, choose "Keep iptables" on the Firewall page first`, nil
}
