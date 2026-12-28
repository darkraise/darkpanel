package stacks

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/docker/autoupdate"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine"
	"github.com/darkraise/darkpanel/internal/modules/docker/update"
)

const updateEffectPrefix = ID + ".update:"

// UpdateInput names the stack to update.
type UpdateInput struct {
	Name       string `json:"name" jsonschema:"pattern=^[a-z0-9][a-z0-9-]{0\\,39}$" jsonschema_description:"The stack whose images to pull."`
	AutoDigest string `json:"autoDigest,omitempty" jsonschema_description:"Set by an automatic update: the registry digests it updates to, recorded with its attempt."`
}

// Updated is the output of stacks.stack.update.
type Updated struct {
	Name    string   `json:"name"`
	Commit  string   `json:"commit" jsonschema_description:"The deployed commit, which the update leaves as it is."`
	Changed []string `json:"changed" jsonschema_description:"The services that run another image now."`
}

func (m module) updateAction() core.ActionDef {
	return core.DefineTask[UpdateInput, Updated](core.ActionSpec{
		Name: ID + ".stack.update", Version: 1, Class: core.ClassCompensable, Side: core.SideAgent,
		Summary: "Pull the images of a stack's deployed commit and recreate the containers whose image changed; when they do not " +
			"run healthy, the images they ran are put back.",
		LockKeysFor: stackLockKeys, LockKeyPrefixes: []string{composeKeyPrefix, stackKeyPrefix},
		MinScope: core.ScopeOperate, ApplyTimeout: deployTimeout, AnswerTimeout: planTimeout,
	}, stackUpdate{m: m})
}

// stackUpdate runs the shared update routine on a stack's project at its
// deployed commit; the checkout is never moved. Its one effect is the image
// of each service, at that commit.
type stackUpdate struct{ m module }

// deployedHead is the commit stack st runs, refused when the stack was
// never deployed or its checkout holds another commit, as a deploy whose
// rollback failed can leave it: an up there would run what no deploy
// recorded.
func deployedHead(ctx context.Context, env core.Env, st stackCtx) (string, error) {
	commit, err := deployedCommit(ctx, env.DB.Read(), st.name)
	if err != nil {
		return "", core.Definite(err)
	}
	if commit == "" {
		return "", refuse(errcode.InvalidInput, "stack %s was never deployed; deploy a commit first", st.name)
	}
	out, err := gitRun(ctx, st, "-C", st.dir, "rev-parse", "HEAD")
	if err != nil {
		return "", core.Definite(err)
	}
	if head := strings.TrimSpace(string(out)); head != commit {
		return "", refuse(errcode.Unavailable, "the checkout of stack %s holds commit %s, not the deployed commit %s; deploy a commit to "+
			"set it again", st.name, short(head), short(commit))
	}
	return commit, nil
}

// Plan previews the policy on the checkout of an untrusted stack and names
// the services whose images are pulled, and those the up makes anew because an
// env value or a setting of the stack changed. An automatic update's refusal is
// recorded as its attempt, except a busy one and one that was cut short,
// which the service tries again.
func (h stackUpdate) Plan(ctx context.Context, env core.Env, in UpdateInput) (core.PlanOutcome, error) {
	out, err := h.m.inTime(ctx, in.Name, func(ctx context.Context) (core.PlanOutcome, error) { return h.plan(ctx, env, in) })
	refusedAttempt(ctx, env, in, err)
	return out, err
}

// refusedAttempt records an automatic update's plan when err is its
// refusal.
func refusedAttempt(ctx context.Context, env core.Env, in UpdateInput, err error) {
	if env.Principal.Actor == core.ActorAutoUpdate && refusal(ctx, err) && !errors.Is(err, errCutShort) {
		recordAttempt(ctx, env, in, autoupdate.Refused, errcode.From(err).Code, "")
	}
}

func (h stackUpdate) plan(ctx context.Context, env core.Env, in UpdateInput) (core.PlanOutcome, error) {
	r, err := h.m.recorded(ctx, env, in.Name)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	unlock, ok, err := h.m.planLock(ctx, r.Name)
	if err != nil {
		return core.PlanOutcome{}, core.Definite(err)
	}
	if !ok {
		return core.PlanOutcome{}, refuse(errcode.ChangeBusy, "a fetch, a deploy or an update of stack %s is running; plan again when it ends", r.Name)
	}
	defer unlock()
	st, err := h.m.planCtx(ctx, env, r)
	if err != nil {
		return core.PlanOutcome{}, core.Definite(err)
	}
	commit, err := deployedHead(ctx, env, st)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	var unset unsetVariables
	looked := st
	looked.unset = &unset
	cfg, err := composeConfig(ctx, looked)
	if err != nil {
		return core.PlanOutcome{}, core.Definite(err)
	}
	if !st.trusted {
		if vs := st.checkResolved(cfg, st.dir, st.dataDir); len(vs) > 0 {
			return core.PlanOutcome{}, restricted(vs)
		}
	}
	svcs, err := services(cfg)
	if err != nil {
		return core.PlanOutcome{}, core.Definite(err)
	}
	images, err := update.ImagesOf(ctx, h.m.d.docker, cfg)
	if err != nil {
		return core.PlanOutcome{}, core.Definite(err)
	}
	runs, err := update.Capture(ctx, h.m.updateDeps(env), st.project)
	if err != nil {
		env.Log.Debug("stacks: the images a stack runs are unknown", "stack", r.Name, "error", err)
	}
	moved, err := onOtherData(st, cfg, runs)
	if err != nil {
		return core.PlanOutcome{}, core.Definite(err)
	}
	if env.Principal.Actor == core.ActorAutoUpdate {
		names, err := imageNames(r.Name, cfg)
		if err != nil {
			return core.PlanOutcome{}, core.Definite(err)
		}
		for _, s := range slices.Sorted(maps.Keys(names)) {
			if ran, ok := runs.Services[s]; ok && ran.Ref != names[s] {
				return core.PlanOutcome{}, refuse(errcode.DockerComposeConfigChanged, "service %s of stack %s runs another image than its "+
					"configuration names now, as after an undo or a changed env value; an automatic update only brings a newer image of the same "+
					"name, so deploy or update the stack yourself", cut(s), r.Name)
			}
		}
		if len(moved) > 0 {
			return core.PlanOutcome{}, refuse(errcode.DockerComposeConfigChanged, "service %s of stack %s writes to another directory or volume than "+
				"its configuration names now, as after an undo or a changed env value; an automatic update only brings a newer image, so deploy or "+
				"update the stack yourself", cut(moved[0]), r.Name)
		}
	}
	stale := make(map[string]map[string]json.RawMessage, len(svcs))
	for name := range svcs {
		stale[name] = map[string]json.RawMessage{}
	}
	h.m.markStale(ctx, st, cfg, stale)
	if err := markGiven(ctx, env, r.Name, cfg, stale); err != nil {
		return core.PlanOutcome{}, core.Definite(err)
	}
	diff := []core.DiffLine{{Op: " ", Text: "stack " + r.Name + " stays at commit " + short(commit)}}
	var lines []core.DiffLine
	for _, name := range slices.Sorted(maps.Keys(svcs)) {
		lines = append(lines, core.DiffLine{Op: "+", Text: "service " + cut(name) + ": " + imageLine(runs.Services[name].Ref, svcs[name]["image"], images.Says(name))})
		if len(stale[name]) > 0 {
			lines = append(lines, changedLine(name, slices.Collect(maps.Keys(stale[name]))))
		}
	}
	diff = append(diff, firstLines(lines, "lines about services")...)
	diff = append(diff, otherDataLines(moved)...)
	diff = append(diff, unset.lines()...)
	if st.trusted {
		diff = append(diff, core.DiffLine{Op: " ", Text: "stack " + r.Name + " is trusted with root: the untrusted stack policy is not checked"})
	}
	diff = append(diff, core.DiffLine{Op: " ", Text: fmt.Sprintf("when the containers do not run healthy within %s, the images they ran "+
		"are put back; an undo does the same", core.InWords(h.m.healthWait(r)))}, core.DiffLine{Op: " ", Text: dataStays})
	fields, _ := json.Marshal(r.fields)
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%s\x00%t\x00%s\x00%s", r.Name, commit, r.Trusted, fields, r.SecretsTag))
	return core.PlanOutcome{Diff: diff, StateHash: hex.EncodeToString(sum[:])}, nil
}

// imageLine says what an update does to a service whose container was made
// from the reference runs, "" when it has none, and whose configuration
// names the image next, about which it says. Only the reference in use is
// named, which the Docker reads show already: the configuration's can hold a
// value of the stack's environment that nothing has shown.
func imageLine(runs string, next json.RawMessage, says string) string {
	var ref string
	switch {
	case runs == "" || json.Unmarshal(next, &ref) != nil:
		return "its image " + says
	case ref != runs:
		return runs + " is replaced by the image its configuration names now"
	}
	return runs + " " + says
}

// putBack runs the services of was again: the policy check before the up, the
// re-tag and up, and the wait. After an update that failed with cause before its
// up it is the re-tag alone.
func (m module) putBack(ctx context.Context, env core.Env, st stackCtx, r row, was deployState, cause error) error {
	if update.OnlyPulled(cause) {
		return update.Retag(ctx, m.updateDeps(env), st.project, was.Images)
	}
	return m.rollback(ctx, env, st, r, was)
}

// Task records the images, checks the checkout before the up, pulls, runs
// up and waits. A failure after the check puts the recorded images back
// here, before the error is returned. An automatic update records its
// attempt before anything else, so one that is cut off leaves it, and again
// once the outcome is known.
func (h stackUpdate) Task(ctx context.Context, env core.Env, in UpdateInput) (Updated, error) {
	if env.Principal.Actor != core.ActorAutoUpdate {
		return h.task(ctx, env, in)
	}
	recordAttempt(ctx, env, in, autoupdate.Started, "", env.ChangeID)
	out, err := h.task(ctx, env, in)
	if err != nil {
		recordAttempt(ctx, env, in, autoupdate.Failed, errcode.From(err).Code, env.ChangeID)
	} else {
		recordAttempt(ctx, env, in, autoupdate.Succeeded, "", env.ChangeID)
	}
	return out, err
}

// recordAttempt records an automatic update of the stack in its own write;
// a failed record is logged and never changes the outcome.
func recordAttempt(ctx context.Context, env core.Env, in UpdateInput, result string, code errcode.Code, changeID string) {
	a := autoupdate.Attempt{Project: in.Name, Digest: in.AutoDigest, ChangeID: changeID, Result: result,
		Code: string(code), At: autoupdate.Stamp(env.Clock.Now())}
	if err := autoupdate.RecordAttempt(context.WithoutCancel(ctx), env.DB, a); err != nil {
		env.Log.Error("stacks: record an automatic update", "stack", in.Name, "error", err)
	}
}

func (h stackUpdate) task(ctx context.Context, env core.Env, in UpdateInput) (Updated, error) {
	r, err := h.m.recorded(ctx, env, in.Name)
	if err != nil {
		return Updated{}, err
	}
	unlock, err := lockStack(ctx, filepath.Join(h.m.d.treeDir, r.Name))
	if err != nil {
		return Updated{}, core.Definite(err)
	}
	defer unlock()
	st, err := h.m.stackCtx(ctx, env, r)
	if err != nil {
		return Updated{}, core.Definite(err)
	}
	commit, err := deployedHead(ctx, env, st)
	if err != nil {
		return Updated{}, err
	}
	d := h.m.updateDeps(env)
	rec, err := update.Capture(ctx, d, st.project)
	if err != nil {
		return Updated{}, core.Definite(err)
	}
	before := deployState{Commit: commit, Images: rec, Mounts: writableMounts(rec)}
	resource := updateEffectPrefix + r.Name
	seq, err := env.Effects.Intend(ctx, core.Effect{
		Kind: core.EffectModify, Resource: resource, Local: true, InverseLocal: true, Before: before.doc(),
	}, nil)
	if err != nil {
		return Updated{}, err
	}
	images, again, err := h.ready(ctx, env, st)
	if err != nil {
		return Updated{}, h.refused(ctx, env, r, seq, err)
	}
	p := st.project
	p.Anew = again.Anew
	if err := update.Update(ctx, d, p, images, h.m.healthWait(r)); err != nil {
		return Updated{}, h.failed(ctx, env, st, r, seq, before, err)
	}
	if err := again.done(ctx, env, st); err != nil {
		return Updated{}, err
	}
	now, err := update.Capture(ctx, d, st.project)
	if err != nil {
		return Updated{}, err
	}
	if err := env.Effects.Made(ctx, seq, resource, deployState{Commit: commit, Images: now}.doc()); err != nil {
		return Updated{}, err
	}
	changed := []string{}
	for _, s := range slices.Sorted(maps.Keys(now.Services)) {
		if now.Services[s].ID != rec.Services[s].ID {
			changed = append(changed, s)
		}
	}
	return Updated{Name: r.Name, Commit: commit, Changed: changed}, nil
}

// ready is module.ready for an update, and what that does about the images and
// the values the services are given. It reads both from the configuration that
// was checked: Compose runs nothing more between the check and the pull.
func (h stackUpdate) ready(ctx context.Context, env core.Env, st stackCtx) (update.Images, renewal, error) {
	cfg, err := h.m.ready(ctx, env, st)
	if err != nil {
		return update.Images{}, renewal{}, err
	}
	images, err := update.ImagesOf(ctx, h.m.d.docker, cfg)
	if err != nil {
		return update.Images{}, renewal{}, err
	}
	again, err := h.m.renew(ctx, env, st, cfg)
	return images, again, err
}

func updateDetail(name string, err error) (errcode.Code, string) {
	code, detail := deployDetail(name, err)
	return code, strings.Replace(detail, "the deploy of", "the update of", 1)
}

// refused ends an update whose checkout the policy or a data directory
// refused: nothing was pulled or started.
func (h stackUpdate) refused(ctx context.Context, env core.Env, r row, seq int, cause error) error {
	if err := env.Effects.Skipped(context.WithoutCancel(ctx), seq); err != nil {
		return fmt.Errorf("stacks: journal the refused update of %s: %w", r.Name, err)
	}
	code, detail := updateDetail(r.Name, cause)
	return errcode.New(code, detail+"; nothing was pulled or started")
}

// failed puts the recorded images back after a failed pull, up or wait,
// and returns the task's error, built from the causes' codes and details:
// the update changed the host.
func (h stackUpdate) failed(ctx context.Context, env core.Env, st stackCtx, r row, seq int, before deployState, cause error) error {
	code, detail := updateDetail(r.Name, cause)
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), h.m.healthWait(r)+rollbackBudget)
	defer cancel()
	if rerr := h.m.putBack(rctx, env, st, r, before, cause); rerr != nil {
		its, why := updateDetail(r.Name, rerr)
		env.Log.Error("stacks: an update failed and putting its images back failed", "stack", r.Name, "update", cause, "rollback", rerr)
		return errcode.New(code, update.WithLog(cause, detail+"; putting the images back failed too: "+engine.Beside(code, its, why)+
			"; repair this change on its page, or check the stack on the host"))
	}
	env.Log.Warn("stacks: an update failed and was rolled back", "stack", r.Name, "update", cause)
	if err := env.Effects.Skipped(rctx, seq); err != nil {
		return fmt.Errorf("stacks: journal the rolled back update of %s: %w", r.Name, err)
	}
	return errcode.New(code, update.WithLog(cause, detail+"; the images the services ran were put back"))
}

// Verify checks that the stack's containers run healthy. A failure is the
// automatic update's too, whose task had recorded a success. A cancelled ctx
// is the engine closing: Verify runs again at the next start.
func (h stackUpdate) Verify(ctx context.Context, env core.Env, in UpdateInput, _ Updated) error {
	err := update.WaitHealthy(ctx, h.m.d.docker, in.Name, 0)
	if err != nil && !errors.Is(ctx.Err(), context.Canceled) {
		if aerr := autoupdate.FailAttempt(context.WithoutCancel(ctx), env.DB, in.Name, env.ChangeID, string(errcode.From(err).Code),
			autoupdate.Stamp(env.Clock.Now())); aerr != nil {
			env.Log.Error("stacks: record an automatic update", "stack", in.Name, "error", aerr)
		}
	}
	return err
}

func (h stackUpdate) stackOf(e core.Effect) (string, error) {
	name, ok := strings.CutPrefix(e.Resource, updateEffectPrefix)
	if !ok || checkName(name) != nil {
		return "", fmt.Errorf("stacks: %q is not a stack's update", e.Resource)
	}
	return name, nil
}

func (h stackUpdate) Observe(ctx context.Context, env core.Env, e core.Effect) (core.Observation, error) {
	name, err := h.stackOf(e)
	if err != nil {
		return core.Observation{}, err
	}
	commit, err := deployedCommit(ctx, env.DB.Read(), name)
	if err != nil {
		return core.Observation{}, err
	}
	rec, err := update.Capture(ctx, h.m.updateDeps(env), h.m.project(row{record: record{Name: name}}))
	if err != nil {
		return core.Observation{}, err
	}
	return core.Observation{Current: deployState{Commit: commit, Images: rec}.asRecorded(e), Resource: e.Resource, Matches: 1, Exclusive: true}, nil
}

// undoTarget is the stack effect e updated and the state its undo puts back.
func (h stackUpdate) undoTarget(ctx context.Context, env core.Env, e core.Effect) (r row, back deployState, err error) {
	name, err := h.stackOf(e)
	if err != nil {
		return r, back, core.Definite(err)
	}
	to := e.Before
	if e.UndoTo != nil {
		to = *e.UndoTo
	}
	if err := json.Unmarshal(to.State, &back); err != nil {
		return r, back, core.Definite(fmt.Errorf("stacks: the recorded update of %s cannot be read: %w", name, err))
	}
	r, err = h.m.recorded(ctx, env, name)
	return r, back, err
}

// sameCommit refuses the undo of an update that ran at commit once the stack
// runs another one.
func sameCommit(ctx context.Context, env core.Env, st stackCtx, commit string) error {
	now, err := deployedHead(ctx, env, st)
	if err != nil {
		return err
	}
	if now != commit {
		return refuse(errcode.StacksUndoRefused, "stack %s runs commit %s now, not %s that the update ran; deploy "+
			"instead", st.name, short(now), short(commit))
	}
	return nil
}

// UndoCheck refuses an undo that Inverse would refuse, before the engine
// claims it: the stack runs another commit, an image the services ran was
// pruned, or an untrusted stack may not run its checkout. It reads the checkout
// under the stack's mutex, as a plan does: a deploy that started meanwhile would
// change the files between their check and Compose. A stack that stays busy is
// left to Inverse, which waits for it.
func (h stackUpdate) UndoCheck(ctx context.Context, env core.Env, effects []core.Effect) error {
	for _, e := range effects {
		if strings.HasPrefix(e.Resource, updateEffectPrefix) && e.State != core.EffectSkipped && e.State != core.EffectUndone {
			if err := h.undoCheck(ctx, env, e); err != nil {
				return err
			}
		}
	}
	return nil
}

func (h stackUpdate) undoCheck(ctx context.Context, env core.Env, e core.Effect) error {
	r, back, err := h.undoTarget(ctx, env, e)
	if err != nil {
		return err
	}
	st, err := h.m.stackCtx(ctx, env, r)
	if err != nil {
		return err
	}
	if err := sameCommit(ctx, env, st, back.Commit); err != nil {
		return err
	}
	if err := update.CheckRollback(ctx, h.m.updateDeps(env), st.project, back.Images); err != nil || st.trusted {
		return err
	}
	unlock, ok, err := h.m.planLock(ctx, r.Name)
	if err != nil || !ok {
		return err
	}
	defer unlock()
	if st, err = h.m.planCtx(ctx, env, r); err != nil {
		return err
	}
	st.tree = asChecked{st.tree}
	cfg, err := checkFiles(ctx, st)
	switch {
	case errors.Is(err, errNotAsChecked), errors.Is(err, errCutShort):
		return nil
	case err != nil:
		return err
	}
	if err := dataDirs(st, cfg, false); err != nil {
		return err
	}
	_, err = asItRan(st, cfg, back)
	return err
}

// asChecked is the module's tree for the check before an undo, which may not
// write: a file that composeConfig would write back has to hold that already,
// as the update left it.
type asChecked struct{ core.TreeFiles }

// errNotAsChecked is the cause when it does not, which leaves the check
// undecided.
var errNotAsChecked = errors.New("changed since the policy wrote it")

func (t asChecked) WriteFile(rel string, data []byte, _ fs.FileMode) error {
	if now, err := t.ReadFile(rel); err != nil || !bytes.Equal(now, data) {
		return errNotAsChecked
	}
	return nil
}

// Inverse puts back the images the update found, at the same commit,
// which the stack must still run.
func (h stackUpdate) Inverse(ctx context.Context, env core.Env, e core.Effect) (core.InverseResult, error) {
	r, back, err := h.undoTarget(ctx, env, e)
	if err != nil {
		return core.InverseResult{}, err
	}
	unlock, err := lockStack(ctx, filepath.Join(h.m.d.treeDir, r.Name))
	if err != nil {
		return core.InverseResult{}, core.Definite(err)
	}
	defer unlock()
	st, err := h.m.stackCtx(ctx, env, r)
	if err != nil {
		return core.InverseResult{}, core.Definite(err)
	}
	if err := sameCommit(ctx, env, st, back.Commit); err != nil {
		return core.InverseResult{}, err
	}
	return core.InverseResult{}, h.m.putBack(ctx, env, st, r, back, nil)
}
