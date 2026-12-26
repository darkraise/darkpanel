package stacks

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine"
	"github.com/darkraise/darkpanel/internal/modules/docker/registryauth"
	"github.com/darkraise/darkpanel/internal/modules/docker/update"
	"github.com/darkraise/darkpanel/internal/platform"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

const (
	deployTimeout = 30 * time.Minute
	// rollbackBudget bounds a rollback beyond the health wait. It runs on a
	// context of its own, so a deploy that failed because the change's
	// deadline passed still puts the previous commit back.
	rollbackBudget = 5 * time.Minute
	// planFetchTimeout bounds the fetch of a deploy's plan. The plan and the
	// apply's own plan share the caller's time, and one that a server which
	// hangs uses up would hold the stack's mutex and end without an answer.
	planFetchTimeout = time.Minute
	// planLockWait is how long a plan waits for the stack's mutex.
	planLockWait = 10 * time.Second
	// lockPoll is how often a plan, a deploy or an undo tries the stack's
	// mutex while a fetch holds it.
	lockPoll = 500 * time.Millisecond
	// keepDeploys is how many deploy rows a stack keeps.
	keepDeploys = 20

	deployEffectPrefix = ID + ".deploy:"
	planDirPrefix      = "plan-"

	// The results of a deploy row (stacks_deploys.result).
	deploySucceeded = "succeeded"
	deployFailed    = "failed"
	deployUndone    = "undone"

	// The results of an automatic deploy (stacks_auto.result). A row stays
	// started when its task was cut off; lastAuto then reads its end from the
	// change.
	autoStarted   = "started"
	autoSucceeded = "succeeded"
	autoFailed    = "failed"
	autoRefused   = "refused"
	// autoSeen is no attempt: it marks the head a person knew when they
	// deployed, so no automatic deploy tries it.
	autoSeen = "seen"
	// autoCutShort is none either: the plan of one was cut short, and is made
	// once more after the next fetch.
	autoCutShort = "cut_short"

	// unseenHead is the stacks_fetch.head_at of a head nobody was shown
	// before the last plan by a person. It is later than any plan.
	unseenHead = "9999-12-31T23:59:59.999999999Z"
)

// DeployInput names the stack and the commit to deploy.
type DeployInput struct {
	Name   string `json:"name" jsonschema:"pattern=^[a-z0-9][a-z0-9-]{0\\,39}$" jsonschema_description:"The stack to deploy."`
	Commit string `json:"commit" jsonschema:"pattern=^[0-9a-f]{40}([0-9a-f]{24})?$" jsonschema_description:"The full hash of the commit to deploy, such as the branch head the last fetch found."`
}

// Deployed is the output of stacks.stack.deploy.
type Deployed struct {
	Name string `json:"name"`
	From string `json:"from" jsonschema_description:"The commit the stack ran before, empty for its first deploy."`
	To   string `json:"to" jsonschema_description:"The commit the stack runs now."`
	// Replaced is set when a container of the stack, or somebody on the host,
	// wrote in the checkout.
	Replaced string `json:"replaced,omitempty" jsonschema_description:"The directory that holds what the deploy moved out of the way in the checkout, when there was anything."`
}

func (m module) deployAction() core.ActionDef {
	return core.DefineTask[DeployInput, Deployed](core.ActionSpec{
		Name: ID + ".stack.deploy", Version: 1, Class: core.ClassCompensable, Side: core.SideAgent,
		Summary: "Deploy a commit of a stack's branch: check it out, pull its images and recreate its containers; when they do " +
			"not run healthy, the previous commit and images are put back.",
		LockKeysFor: stackLockKeys, LockKeyPrefixes: []string{composeKeyPrefix, stackKeyPrefix},
		MinScope: core.ScopeOperate, ApplyTimeout: deployTimeout, AnswerTimeout: planTimeout,
	}, deploy{m: m})
}

// deploy deploys a commit of a stack. Its one effect is the commit the stack
// runs with the image of each service.
type deploy struct{ m module }

// deployState is the state of a deploy effect.
type deployState struct {
	Commit string        `json:"commit"`
	Images update.Record `json:"images"`
	// Mounts are what an undo starts the services on again, by service and path.
	// Only the state before a change has them.
	Mounts map[string]map[string]mount `json:"mounts,omitempty"`
	// CheckoutChanged says that a deploy that did not get to its end left the
	// checkout otherwise than it found it.
	CheckoutChanged bool `json:"checkoutChanged,omitempty"`
}

func (s deployState) doc() core.StateDoc {
	if s.Images.Services == nil {
		s.Images.Services = map[string]update.Image{}
	}
	b, _ := json.Marshal(s)
	return core.StateDoc{State: b}
}

func (m module) updateDeps(env core.Env) update.Deps {
	return update.Deps{Exec: env.Exec, Docker: m.d.docker, Registries: registryauth.New(env, m.d.docker, m.d.lstat, m.d.readFile),
		Poll: m.d.healthPoll, Lstat: m.d.lstat, ReadFile: m.d.readFile}
}

// healthWait is how long a deploy of stack r waits for its containers.
func (m module) healthWait(r row) time.Duration {
	if m.d.healthWait > 0 {
		return m.d.healthWait
	}
	return time.Duration(r.HealthWaitMinutes) * time.Minute
}

// lockStack takes the stack's mutex, waiting while another holder has it,
// until ctx ends.
func lockStack(ctx context.Context, dir string) (unlock func(), err error) {
	for {
		unlock, ok, err := tryLockStack(dir)
		if err != nil || ok {
			return unlock, err
		}
		t := time.NewTimer(lockPoll)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil, fmt.Errorf("stacks: wait for the lock of %s: %w", dir, ctx.Err())
		case <-t.C:
		}
	}
}

// lockRemoval takes the mutex of stack name before its directory goes: git
// would make the directory again under a fetch that still runs, and that holds
// the name. A directory that is gone already has no mutex.
func (m module) lockRemoval(ctx context.Context, name string) (unlock func(), err error) {
	unlock, err = lockStack(ctx, filepath.Join(m.d.treeDir, name))
	if errors.Is(err, fs.ErrNotExist) {
		return func() {}, nil
	}
	return unlock, err
}

// planLock takes the mutex of stack name for a plan: the controller fetches a
// stack by itself, and a plan made in that moment waits for the fetch. ok is
// false when the holder still has it after planLockWait.
func (m module) planLock(ctx context.Context, name string) (unlock func(), ok bool, err error) {
	wctx, cancel := context.WithTimeout(ctx, cmp.Or(m.d.planLock, planLockWait))
	defer cancel()
	unlock, err = lockStack(wctx, filepath.Join(m.d.treeDir, name))
	if err != nil && ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
		return nil, false, nil
	}
	return unlock, err == nil, err
}

// target is the stack in names and the commit it asks for, or the refusal.
func (h deploy) target(ctx context.Context, env core.Env, in DeployInput) (row, error) {
	r, err := h.m.recorded(ctx, env, in.Name)
	if err != nil {
		return row{}, err
	}
	if !commitPattern.MatchString(in.Commit) {
		return row{}, invalid("/commit", "the commit is a full hash of 40 or 64 lowercase hexadecimal digits")
	}
	return r, nil
}

func short(commit string) string {
	if len(commit) > 7 {
		return commit[:7]
	}
	return commit
}

// Plan fetches the stack's branch, extracts the commit into a directory of
// its own, previews the policy and compares the services with those the
// stack runs. The extract is removed when the plan ends: what deploys is
// the checkout, which the task checks again. An automatic deploy's refusal
// is recorded as its attempt, except a busy one, which the service tries
// again. A plan that was cut short counts as refused only when the one before
// it was cut short as well.
func (h deploy) Plan(ctx context.Context, env core.Env, in DeployInput) (core.PlanOutcome, error) {
	out, err := h.m.inTime(ctx, in.Name, func(ctx context.Context) (core.PlanOutcome, error) { return h.plan(ctx, env, in) })
	if env.Principal.Actor == core.ActorAutoDeploy && refusal(ctx, err) {
		result := autoRefused
		if errors.Is(err, errCutShort) && !wasCutShort(ctx, env, in) {
			result = autoCutShort
		}
		if aerr := recordAuto(ctx, env, in.Name, in.Commit, result, errcode.From(err).Code, ""); aerr != nil {
			env.Log.Error("stacks: record a refused automatic deploy", "stack", in.Name, "error", aerr)
		}
	}
	return out, err
}

// wasCutShort reports whether the automatic plan before that of in was one of
// the same commit and was cut short.
func wasCutShort(ctx context.Context, env core.Env, in DeployInput) bool {
	last, err := lastAuto(ctx, env.DB.Read(), in.Name)
	return err == nil && last != nil && last.Commit == in.Commit && last.Result == autoCutShort
}

// refusal reports whether err, how an automatic plan ended, is its answer: a
// busy one is tried again unless it was cut short, and a plan whose caller went
// away, as when the connection to the controller is lost, refused nothing.
func refusal(ctx context.Context, err error) bool {
	return err != nil && ctx.Err() == nil && (errcode.From(err).Code != errcode.ChangeBusy || errors.Is(err, errCutShort))
}

func (h deploy) plan(ctx context.Context, env core.Env, in DeployInput) (core.PlanOutcome, error) {
	r, err := h.target(ctx, env, in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	auto := env.Principal.Actor == core.ActorAutoDeploy
	if auto {
		if err := locksFree(ctx, env.DB.Read(), r.Name); err != nil {
			return core.PlanOutcome{}, err
		}
	}
	// Read before the wait: a fetch that holds the lock may find a new head.
	shown, err := cachedFetch(ctx, env.DB.Read(), r.Name)
	if err != nil {
		return core.PlanOutcome{}, core.Definite(err)
	}
	unlock, ok, err := h.m.planLock(ctx, r.Name)
	if err != nil {
		return core.PlanOutcome{}, core.Definite(err)
	}
	if !ok {
		return core.PlanOutcome{}, refuse(errcode.ChangeBusy, "a fetch or a deploy of stack %s is running; plan again when it ends", r.Name)
	}
	defer unlock()
	st, err := h.m.planCtx(ctx, env, r)
	if err != nil {
		return core.PlanOutcome{}, core.Definite(err)
	}
	fctx, cancel := context.WithTimeout(ctx, cmp.Or(h.m.d.planFetch, planFetchTimeout))
	code, err := h.m.refresh(fctx, env, st, r)
	cancel()
	if err != nil {
		return core.PlanOutcome{}, core.Definite(err)
	}
	from, err := deployedCommit(ctx, env.DB.Read(), r.Name)
	if err != nil {
		return core.PlanOutcome{}, core.Definite(err)
	}
	if auto {
		if err := stillDue(ctx, env.DB.Read(), r, shown.FetchedAt, from, in.Commit); err != nil {
			return core.PlanOutcome{}, err
		}
	} else if err := dateHead(ctx, env, r.Name, shown.Head); err != nil {
		return core.PlanOutcome{}, core.Definite(err)
	}
	var diff []core.DiffLine
	if code != fetchOK {
		diff = append(diff, core.DiffLine{Op: " ", Text: "the fetch of branch " + r.Branch + " ended " + code +
			"; the commit is deployed from what earlier fetches brought"})
	}
	commits, err := h.commitLines(ctx, st, from, in.Commit)
	if err != nil {
		return core.PlanOutcome{}, core.Definite(err)
	}
	diff = append(diff, commits...)
	if err := st.gitFree(); err != nil {
		return core.PlanOutcome{}, err
	}
	last, left, err := st.lastCheckout(ctx, env.DB.Read())
	if err != nil {
		return core.PlanOutcome{}, core.Definite(err)
	}
	preview, err := h.preview(ctx, env, st, r, from, in.Commit, last)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	diff = append(diff, preview...)
	for _, l := range left {
		if len(l.paths) > 0 {
			diff = append(diff, core.DiffLine{Op: " ", Text: "deploy " + l.id + " did not bring back what it had moved out of the checkout: " +
				firstNames(plainNames(l.paths)) + " in " + st.replacedPath(l.id)})
		}
	}
	fields, _ := json.Marshal(r.fields)
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%s\x00%s\x00%t\x00%s\x00%s", r.Name, from, in.Commit, r.Trusted, fields, r.SecretsTag))
	return core.PlanOutcome{Diff: diff, StateHash: hex.EncodeToString(sum[:])}, nil
}

// locksFree refuses an automatic deploy as busy while a change, a backup run
// or an update of the agent holds stack name's lock keys, which can take
// hours. The controller asks again at every tick and keeps a row for each
// plan it is given, though the apply would be refused every time.
func locksFree(ctx context.Context, q querier, name string) error {
	var held bool
	err := q.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM core_locks WHERE key IN (?, ?, ?))",
		lifecycle.ReserveAll, composeKeyPrefix+name, stackKeyPrefix+name).Scan(&held)
	switch {
	case err != nil:
		return core.Definite(fmt.Errorf("stacks: read the locks of %s: %w", name, err))
	case held:
		return refuse(errcode.ChangeBusy, "stack %s is held by another change or a backup; its automatic deploy waits", name)
	}
	return nil
}

// stillDue refuses an automatic deploy of a commit that is no longer due.
// The controller asked for it from an earlier read, since when auto-deploy
// may have been turned off, a person may have deployed, or the branch may
// have moved, as the plan's own fetch can find. That fetch is not the one a
// commit waits for whose plan was cut short, so fetchedAt is the time of the
// one before. The refusal is a busy one, so it is no attempt and the next read
// decides.
func stillDue(ctx context.Context, q querier, r row, fetchedAt, deployed, commit string) error {
	f, err := cachedFetch(ctx, q, r.Name)
	if err != nil {
		return core.Definite(err)
	}
	f.FetchedAt = fetchedAt
	last, err := lastAuto(ctx, q, r.Name)
	if err != nil {
		return core.Definite(err)
	}
	due, err := autoDue(ctx, q, r, f, deployed, last)
	if err != nil {
		return core.Definite(err)
	}
	if commit != f.Head || !due {
		return refuse(errcode.ChangeBusy, "commit %s is no longer due for an automatic deploy of stack %s", short(commit), r.Name)
	}
	return nil
}

// dateHead settles whether the branch head of stack name counts as found
// before the plan a person is making. The head the stack showed when they
// asked for the plan, shown, does. Any other was found since, by the plan's
// own fetch or one it waited for, and the plan does not name it, so nobody
// was shown it. A person's next plan finds it shown.
func dateHead(ctx context.Context, env core.Env, name, shown string) error {
	now := env.Clock.Now().UTC().Format(headTimeFormat)
	if err := env.DB.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE stacks_fetch SET head_at = CASE WHEN head = ? THEN min(head_at, ?) ELSE ? END WHERE stack = ?",
			shown, now, unseenHead, name)
		return err
	}); err != nil {
		return fmt.Errorf("stacks: date the branch head of %s: %w", name, err)
	}
	return nil
}

// commitLines are the plan's lines for the range from..to.
func (h deploy) commitLines(ctx context.Context, st stackCtx, from, to string) ([]core.DiffLine, error) {
	switch from {
	case "":
		return []core.DiffLine{{Op: "+", Text: "first deploy of stack " + st.name + ": commit " + short(to)}}, nil
	case to:
		return []core.DiffLine{{Op: " ", Text: "commit " + short(to) + " is deployed again"}}, nil
	}
	out, err := gitRun(ctx, st, "-C", st.dir, "log", platform.GitLogFormat, "-n", maxCommits, from+".."+to)
	if err != nil {
		return nil, err
	}
	commits := parseLog(out)
	if len(commits) == 0 {
		return []core.DiffLine{{Op: "+", Text: "commit " + short(from) + " → " + short(to) + ": " + short(to) +
			" is not after the deployed commit, so the stack goes back"}}, nil
	}
	lines := []core.DiffLine{{Op: "+", Text: fmt.Sprintf("commit %s → %s: %d %s", short(from), short(to), len(commits), plural(len(commits), "commit"))}}
	for _, c := range commits {
		lines = append(lines, core.DiffLine{Op: " ", Text: short(c.Hash) + " " + c.Subject})
	}
	return lines, nil
}

// resolve extracts commit into the stack's plan directory and answers its
// configuration as docker compose config resolves it, with the paths it has
// in the checkout. The policy of an untrusted stack has passed it. missing are
// the Compose files the archive lacks, which it leaves out.
func (h deploy) resolve(ctx context.Context, st stackCtx, r row, commit string) (cfg []byte, missing []string, err error) {
	id, err := planID()
	if err != nil {
		return nil, nil, core.Definite(err)
	}
	rel := r.Name + "/" + planDirPrefix + id
	abs := h.m.d.treeDir + "/" + rel
	defer func() { _ = st.tree.RemoveAll(rel) }()
	// The extract stands in for the checkout.
	ex := st
	ex.tree = st.tree.Scratch()
	if err := extract(ctx, ex, rel, commit); err != nil {
		return nil, nil, err
	}
	work := abs
	if r.Subdirectory != "" {
		work += "/" + r.Subdirectory
	}
	ex.dir, ex.files, ex.commit = abs, nil, commit
	ex.project = update.Project{Name: r.Name, Dir: work, EnvFiles: st.project.EnvFiles, Profiles: r.Profiles}
	for i, f := range st.files {
		switch info, err := st.tree.Stat(rel + "/" + f); {
		case err == nil && info.Mode().IsRegular():
			ex.files = append(ex.files, f)
			ex.project.Files = append(ex.project.Files, work+"/"+r.ComposeFiles[i])
		case err == nil || errors.Is(err, fs.ErrNotExist):
			missing = append(missing, f)
		default:
			return nil, nil, core.Definite(fmt.Errorf("stacks: look for %s in the archive of %s: %w", f, short(commit), err))
		}
	}
	if len(ex.files) == 0 {
		return nil, nil, refuse(errcode.InvalidInput, "commit %s holds none of stack %s's Compose files (%s)", short(commit), r.Name, strings.Join(st.files, ", "))
	}
	cfg, err = composeConfig(ctx, ex)
	if err != nil {
		return nil, nil, core.Definite(err)
	}
	cfg, err = rebase(cfg, abs, st.dir)
	if err != nil {
		return nil, nil, core.Definite(errcode.New(errcode.DockerComposeUnavailable, "docker compose config printed no JSON object for commit "+short(commit)))
	}
	if !st.trusted {
		if vs := st.checkResolved(cfg, st.dir, st.dataDir); len(vs) > 0 {
			return nil, nil, restricted(vs)
		}
	}
	return cfg, missing, nil
}

// preview answers the plan's lines for a deploy of commit: the Compose files
// its archive lacks, the policy preview of an untrusted stack, the data
// directories and the service diff.
func (h deploy) preview(ctx context.Context, env core.Env, st stackCtx, r row, from, commit, last string) ([]core.DiffLine, error) {
	var unset unsetVariables
	looked := st
	looked.unset = &unset
	cfg, missing, err := h.resolve(ctx, looked, r, commit)
	if err != nil {
		return nil, err
	}
	var diff []core.DiffLine
	for _, f := range missing {
		diff = append(diff, core.DiffLine{Op: " ", Text: "Compose file " + f + " is not in the archive of commit " + short(commit) +
			", so this preview leaves it out; the deploy checks the checkout, which may hold it"})
	}
	lost, err := st.inTheWay(ctx, commit, last)
	if err != nil {
		return nil, core.Definite(err)
	}
	if len(lost) > 0 {
		text := "commit " + short(commit) + " takes the place of what a container or somebody on the host wrote in the checkout: " +
			firstNames(plainNames(lost)) + "; it is moved to " + st.replacedPath("") + " first"
		if from != "" {
			text += ", and back by a rollback or an undo"
		}
		diff = append(diff, core.DiffLine{Op: "~", Text: text})
	}
	if st.trusted {
		diff = append(diff, core.DiffLine{Op: " ", Text: "stack " + r.Name + " is trusted with root: the untrusted stack policy is not checked"})
		builds, err := h.m.builds(ctx, r.Name, cfg)
		if err != nil {
			return nil, core.Definite(err)
		}
		diff = append(diff, firstLines(builds, "lines about images")...)
	} else {
		subs, err := dataSubs(cfg, st.dataDir)
		if err != nil {
			return nil, core.Definite(err)
		}
		var dirs []core.DiffLine
		for _, sub := range subs {
			dirs = append(dirs, core.DiffLine{Op: " ", Text: "data directory " + st.dataDir + "/" + sub + " is created when missing"})
		}
		diff = append(diff, firstLines(dirs, "data directories")...)
	}
	next, err := services(cfg)
	if err != nil {
		return nil, core.Definite(err)
	}
	old, known := h.running(ctx, st, from)
	if !known && from != "" {
		diff = append(diff, core.DiffLine{Op: " ", Text: "the configuration of the deployed commit could not be read, so every service is listed as new"})
	}
	if err := markGiven(ctx, env, r.Name, cfg, old); err != nil {
		return nil, core.Definite(err)
	}
	var without map[string]bool
	var moved []string
	if known {
		runs, err := update.Capture(ctx, h.m.updateDeps(env), st.project)
		if err != nil {
			env.Log.Debug("stacks: the images a stack runs are unknown", "stack", r.Name, "error", err)
		} else {
			var other []core.DiffLine
			if other, without = asRun(r.Name, from, old, runs); len(other) > 0 {
				diff = append(diff, firstLines(other, "lines about images")...)
			}
			if moved, err = onOtherData(st, cfg, runs); err != nil {
				return nil, core.Definite(err)
			}
		}
	}
	diff = append(diff, firstLines(serviceDiff(old, next, without), "lines about services")...)
	diff = append(diff, otherDataLines(moved)...)
	diff = append(diff, unset.lines()...)
	wait := h.m.healthWait(r)
	if from == "" {
		diff = append(diff, core.DiffLine{Op: " ", Text: fmt.Sprintf("when the containers do not run healthy within %s, "+
			"docker compose down removes them again; volumes and data are kept", wait)})
	} else {
		diff = append(diff, core.DiffLine{Op: " ", Text: fmt.Sprintf("when the containers do not run healthy within %s, commit %s "+
			"and the images the services ran are put back; an undo does the same", wait, short(from))})
		diff = append(diff, core.DiffLine{Op: " ", Text: pullsMoved}, core.DiffLine{Op: " ", Text: dataStays})
	}
	return diff, nil
}

// pullsMoved is why the plan of a deploy cannot tell that no image changes.
const pullsMoved = "the deploy pulls the images, so one whose tag moved in its registry changes too"

// dataStays is what the plan of a deploy or an update says of the data.
const dataStays = "an undo puts the images back, not the data: a database that a newer version converted may not start with the old image, " +
	"so take a backup first"

// asRun gives the services of old, those of the deployed commit from of stack
// name, the image names that their containers in runs have, with a line for each
// that had another one. without are the services that should have a container and
// have none.
func asRun(name, from string, old map[string]map[string]json.RawMessage, runs update.Record) (lines []core.DiffLine, without map[string]bool) {
	without = map[string]bool{}
	for _, service := range slices.Sorted(maps.Keys(old)) {
		s := old[service]
		ran, ok := runs.Services[service]
		if !ok {
			without[service] = !scaledToNone(s)
			continue
		}
		var image string
		_ = json.Unmarshal(s["image"], &image)
		if cmp.Or(image, name+"-"+service) == ran.Ref {
			continue
		}
		s["image"], _ = json.Marshal(ran.Ref)
		lines = append(lines, core.DiffLine{Op: " ", Text: "service " + cut(service) + " runs another image than commit " + short(from) +
			" names now, as after an undo or a changed env value"})
	}
	return lines, without
}

// scaledToNone reports whether the files ask for no container of service s.
func scaledToNone(s map[string]json.RawMessage) bool {
	var deploy struct {
		Replicas *int `json:"replicas"`
	}
	_ = json.Unmarshal(s["deploy"], &deploy)
	return string(s["scale"]) == "0" || deploy.Replicas != nil && *deploy.Replicas == 0
}

// unsetVariable is Compose's warning about a variable without a value, whose
// quotes its log format escapes.
var unsetVariable = regexp.MustCompile(`The \\?"([A-Za-z_][A-Za-z0-9_]{0,99})\\?" variable is not set`)

// unsetVariables are the variables without a value of a configuration: the names
// that the Compose files write as whole variables, whether one is a part of a word,
// and whether one is in a file that those files read.
type unsetVariables struct {
	names           []string
	inWord, further bool
}

// composeText is what the Compose files of st say, one after the other.
func composeText(st stackCtx) (text []byte) {
	for _, f := range st.files {
		b, _ := st.tree.ReadFile(path.Join(st.name, path.Base(st.dir), f))
		text = append(append(text, '\n'), b...)
	}
	return text
}

// noEnvFile is what Compose says of an env_file that is not there.
var noEnvFile = regexp.MustCompile(`(?m)\benv file (/\S+) not found\b`)

// missingEnvFile is the env_file that a docker compose config of st, which ended with
// stderr, did not find, by its path in the repository. It is "" for one that no
// service has in just these words, whose path can hold an env value.
func missingEnvFile(st stackCtx, stderr []byte) string {
	m := noEnvFile.FindSubmatch(stderr)
	if m == nil {
		return ""
	}
	file, err := filepath.Rel(st.dir, string(m[1]))
	if err != nil {
		return ""
	}
	for _, f := range st.files {
		b, _ := st.tree.ReadFile(path.Join(st.name, path.Base(st.dir), f))
		var doc struct {
			Services map[string]struct {
				EnvFile any `yaml:"env_file"`
			} `yaml:"services"`
		}
		if yaml.Unmarshal(b, &doc) != nil {
			continue
		}
		for _, s := range doc.Services {
			list, ok := s.EnvFile.([]any)
			if !ok {
				list = []any{s.EnvFile}
			}
			for _, e := range list {
				if m, ok := e.(map[string]any); ok {
					e = m["path"]
				}
				if p, ok := e.(string); ok && !strings.Contains(p, "$") && path.Clean(p) == file {
					return file
				}
			}
		}
	}
	return ""
}

// itsLog is the advice to read the log of a container that a down then removes.
var itsLog = regexp.MustCompile(`; its log says why: docker logs (\S+)`)

// unsetIn reads them from what Compose wrote on stderr about st. A password with a
// $ in it is a word with a variable to Compose, so the name of such a one is not
// for everybody who may see a plan.
func unsetIn(st stackCtx, stderr []byte) (out unsetVariables) {
	found := unsetVariable.FindAllSubmatch(stderr, -1)
	if len(found) == 0 {
		return out
	}
	text := bytes.ReplaceAll(composeText(st), []byte("$$"), nil)
	for _, m := range found {
		name := string(m[1])
		switch {
		case regexp.MustCompile(`\$\{` + name + `\b|[\s"'](?:[A-Za-z_][\w.-]*=)?\$` + name + `(?:[\s"']|$)`).Match(text):
			out.names = append(out.names, name)
		case regexp.MustCompile(`\$` + name + `\b`).Match(text):
			out.inWord = true
		default:
			out.further = true
		}
	}
	slices.Sort(out.names)
	out.names = slices.Compact(out.names)
	return out
}

// lines are the plan's lines about them.
func (u unsetVariables) lines() []core.DiffLine {
	var lines []core.DiffLine
	if u.inWord {
		lines = append(lines, core.DiffLine{Op: "~", Text: "a Compose file has a $ that Compose takes for a variable without a value, and leaves out with " +
			"the name after it; write $$ for a $ in a text such as a password"})
	}
	if u.further {
		lines = append(lines, core.DiffLine{Op: "~", Text: "a file that the Compose files read, as by include, extends or env_file, uses a variable without a " +
			"value; docker compose config in a clone of the repository names it"})
	}
	for _, name := range u.names {
		lines = append(lines, core.DiffLine{Op: "~", Text: "variable " + name + " has no value, so the containers get an empty text where the Compose files " +
			"use it without a default; set it with Edit secrets first"})
	}
	return firstLines(lines, "variables without a value")
}

// noBuilds is why a service with a build section needs an image from elsewhere:
// every up runs with --no-build.
const noBuilds = "Darkpanel builds no images"

// builds refuses the resolved configuration cfg of stack name when a service
// has a build section, no pull brings its image and the host has none. For a
// service whose image a registry may have it answers a line for the plan.
func (m module) builds(ctx context.Context, name string, cfg []byte) ([]core.DiffLine, error) {
	var doc struct {
		Services map[string]struct {
			Image  string    `json:"image"`
			Build  *struct{} `json:"build"`
			Policy string    `json:"pull_policy"`
		} `json:"services"`
	}
	if err := json.Unmarshal(cfg, &doc); err != nil {
		return nil, fmt.Errorf("stacks: read the images of the configuration: %w", err)
	}
	var lines []core.DiffLine
	for _, service := range slices.Sorted(maps.Keys(doc.Services)) {
		s := doc.Services[service]
		if s.Build == nil {
			continue
		}
		_, err := m.d.docker.InspectImage(ctx, cmp.Or(s.Image, name+"-"+service))
		switch {
		case err == nil:
		case !dockerapi.IsAnswer(err) && !errors.Is(err, dockerapi.ErrInvalidReference):
			// err holds the image's name, in which a variable of the stack can put a secret.
			return nil, errcode.New(errcode.Unavailable, "Docker did not say whether it has the image of service "+cut(service)+"; try again when it runs")
		case dockerapi.IsAnswer(err) && !dockerapi.IsNotFound(err) && !dockerapi.IsInvalid(err):
			return nil, engine.Failed("Docker could not look up the image of service "+cut(service), err)
		case s.Image != "" && s.Policy != "never" && s.Policy != "build":
			lines = append(lines, core.DiffLine{Op: " ", Text: "service " + cut(service) + " has a build section, and " + noBuilds +
				": the deploy fails unless a registry has the image that its image: names"})
		default:
			return nil, refuse(errcode.DockerComposeUnavailable, "service %s has a build section and its image is not on the host, but %s; "+
				"publish the image to a registry and name it with image: in place of build:", cut(service), noBuilds)
		}
	}
	return lines, nil
}

// running is the services of the deployed commit, read from the checkout and
// marked by markStale, known false when they cannot be read.
func (h deploy) running(ctx context.Context, st stackCtx, from string) (map[string]map[string]json.RawMessage, bool) {
	if from == "" {
		return nil, false
	}
	if ok, err := checkedOut(st.tree, h.m.d.treeDir, st.project); err != nil || !ok {
		return nil, false
	}
	cfg, err := composeConfig(ctx, st)
	if err != nil {
		return nil, false
	}
	old, err := services(cfg)
	if err == nil {
		h.m.markStale(ctx, st, cfg, old)
	}
	return old, err == nil
}

// hashesMore finds what makes Compose hash more of a service than its
// configuration: the container whose network, processes or volumes it uses, or
// what a provider or a model runner answered. Only a trusted stack can have it.
var hashesMore = regexp.MustCompile(`"(network_mode|pid|ipc)": *"service:|"(volumes_from|provider|models)": *[\[{]`)

// markStale adds a key to each service of old, the services of cfg, that has a
// container Compose made from another configuration, by the hash it wrote on
// it: neither commit shows that an env value changed since. The .env file on the
// host does not tell, since set-secrets writes it at once.
func (m module) markStale(ctx context.Context, st stackCtx, cfg []byte, old map[string]map[string]json.RawMessage) {
	key := "env values or settings of the stack"
	hashes, err := configHashes(ctx, st, cfg)
	list, lerr := m.d.docker.ListContainers(ctx, dockerapi.ListContainersOptions{All: true, Filters: projectFilter(st.name)})
	if err != nil || lerr != nil {
		for _, s := range old {
			s["perhaps "+key] = nil
		}
		return
	}
	if hashesMore.Match(cfg) {
		key = "perhaps " + key
	}
	for _, c := range list {
		name := c.Labels[serviceLabel]
		if s, ok := old[name]; ok && c.Labels[projectLabel] == st.name && !strings.EqualFold(c.Labels[oneOffLabel], "true") &&
			!slices.Contains(hashes[name], c.Labels[configHashLabel]) {
			s[key] = nil
		}
	}
}

// configHashes are the hashes that Compose can have written on a container of
// each service of cfg, which composeConfig just answered for st. It hashes what
// an env_file holds and a label_file by its name; config --hash takes both by
// name from the files, and what both hold from cfg.
func configHashes(ctx context.Context, st stackCtx, cfg []byte) (map[string][]string, error) {
	dir, err := st.callDir("config")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	file := filepath.Join(dir, "compose.json")
	if err := os.WriteFile(file, cfg, 0o600); err != nil {
		return nil, fmt.Errorf("stacks: write the configuration of %s for a plan: %w", st.name, err)
	}
	// The plan does without an answer that takes longer.
	st.trusted, st.configTimeout = true, 10*time.Second
	resolved := st
	resolved.project.Files = []string{file}
	hashes := map[string][]string{}
	for _, from := range []stackCtx{st, resolved} {
		out, err := runConfig(ctx, from, "--hash", "*")
		if err != nil {
			return nil, err
		}
		for line := range strings.Lines(string(out)) {
			if name, hash, ok := strings.Cut(strings.TrimSpace(line), " "); ok {
				hashes[name] = append(hashes[name], hash)
			}
		}
	}
	return hashes, nil
}

func planID() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("stacks: make a plan directory name: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// errNotExtracted is the cause of extract's refusal of a commit that is there.
var errNotExtracted = errors.New("not extracted")

// notExtracted is refuse for a commit that extract cannot take.
func notExtracted(format string, args ...any) error {
	return core.Definite(errcode.Wrap(errcode.InvalidInput, errNotExtracted, fmt.Sprintf(format, args...)))
}

// extract writes the archive git makes of commit into rel below st's tree.
func extract(ctx context.Context, st stackCtx, rel, commit string) error {
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := ExtractArchive(pr, st.tree, rel)
		if err == nil {
			// git may write padding after the archive's end.
			_, err = io.Copy(io.Discard, pr)
		}
		if err != nil {
			_ = pr.CloseWithError(err)
		} else {
			_ = pr.Close()
		}
		done <- err
	}()
	args := []string{"-C", st.dir, "archive", "--format=tar", commit}
	cmd := core.Cmd{Path: platform.GitPath, Args: args, Env: gitEnv(st), MaxMemory: gitMemory(args)}
	perr := st.exec.Pipe(ctx, cmd, nil, pw)
	if perr != nil {
		_ = pw.CloseWithError(perr)
	} else {
		_ = pw.Close()
	}
	xerr := <-done
	switch {
	case perr != nil && (xerr == nil || errors.Is(xerr, perr)):
		if ctx.Err() != nil {
			return perr
		}
		if outOfMemory(perr) {
			return notExtracted("commit %s of stack %s holds too many files: git needs more than %s of memory for it",
				short(commit), st.name, maxRunMemory)
		}
		if !strings.Contains(perr.Error(), "not a valid object name") && !strings.Contains(perr.Error(), "not a tree object") {
			return cutShort(errcode.Unavailable, "git archive of commit %s of stack %s failed: %s", short(commit), st.name, lastLines(perr.Error(), 2))
		}
		return refuse(errcode.NotFound, "commit %s is not in what stack %s fetched from branch %s; fetch the stack, or name a commit of its branch",
			short(commit), st.name, st.branch)
	case xerr != nil:
		return notExtracted("commit %s cannot be previewed: %s", short(commit), strings.TrimPrefix(xerr.Error(), "stacks: "))
	}
	return nil
}

// writeChecked checks the Compose files of the untrusted stack st and writes
// them back as CheckRaw read them.
func writeChecked(ctx context.Context, st stackCtx) error {
	checked, vs, err := CheckRaw(ctx, st.dir, st.project.Dir, st.files, st.dataDir)
	switch {
	case err != nil:
		return fmt.Errorf("stacks: check the Compose files of %s: %w", st.name, err)
	case len(vs) > 0:
		return restricted(vs)
	}
	for file, text := range checked {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("stacks: write back the checked files of %s: %w", st.name, err)
		}
		rel := path.Join(st.name, path.Base(st.dir), file)
		info, err := st.tree.Stat(rel)
		if err == nil {
			err = st.tree.WriteFile(rel, text, info.Mode().Perm())
		}
		if err != nil {
			return fmt.Errorf("stacks: write back the checked file %s of %s: %w", file, st.name, err)
		}
	}
	return nil
}

// composeConfig is the configuration of st's project as docker compose config
// resolves it.
func composeConfig(ctx context.Context, st stackCtx) ([]byte, error) {
	return runConfig(ctx, st, "--format", "json")
}

// runConfig is what docker compose config prints of st's project in the given
// format, once engine.CheckComposeRun passed. The Compose files of an
// untrusted stack are checked before and written back as CheckRaw read them:
// this run, and an up or a down after it, read nothing that was not checked. So
// whoever has it read the checkout holds the stack's mutex until the last of
// those runs has ended. A failure leaves out what Compose printed, which may
// hold values of the stack's environment.
func runConfig(ctx context.Context, st stackCtx, format ...string) ([]byte, error) {
	limit := cmp.Or(st.configTimeout, configTimeout)
	cctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	if !st.trusted {
		err := writeChecked(cctx, st)
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			return nil, cutShort(errcode.DockerComposeUnavailable, "the check of the Compose files of stack %s did not end within %s; "+
				"very large files, or very many, can take it that long", st.name, limit)
		}
		if err != nil {
			return nil, err
		}
	}
	if err := engine.CheckComposeRun(st.lstat, st.readFile); err != nil {
		return nil, err
	}
	verb, project := append([]string{"config"}, format...), st.project
	if st.env != nil {
		dir, err := st.callDir("env")
		if err != nil {
			return nil, err
		}
		defer func() { _ = os.RemoveAll(dir) }()
		file := filepath.Join(dir, envFileName)
		if err := os.WriteFile(file, st.env, 0o600); err != nil {
			return nil, fmt.Errorf("stacks: write the env values of %s for a plan: %w", st.name, err)
		}
		project.EnvFiles = []string{file}
	}
	res, err := st.exec.Run(cctx, core.Cmd{Path: update.DockerPath, Args: project.Args(verb...), MaxMemory: maxRunMemory})
	if gerr := greedy(st, limit, err != nil && cctx.Err() != nil && ctx.Err() == nil, res, err); gerr != nil {
		return nil, gerr
	}
	if err != nil {
		return nil, fmt.Errorf("stacks: docker compose config for %s: %w", st.name, err)
	}
	if res.ExitCode != 0 {
		if file := missingEnvFile(st, res.Stderr); file != "" {
			return nil, errcode.New(errcode.DockerComposeUnavailable, fmt.Sprintf("a service of stack %s has %s as its env_file, which is not in the "+
				"repository; the values under Edit secrets reach a container only through its environment, as in environment: NAME: ${NAME}", st.name, file))
		}
		look := "run this on the host: " + update.HostCommand(st.project.Args(verb...))
		if st.commit != "" {
			look = "run docker compose config in a clone of the repository at commit " + short(st.commit)
		}
		return nil, errcode.New(errcode.DockerComposeUnavailable, fmt.Sprintf(
			"docker compose config of stack %s failed with exit status %d; to see why, %s", st.name, res.ExitCode, look))
	}
	if st.unset != nil {
		*st.unset = unsetIn(st, res.Stderr)
	}
	return res.Stdout, nil
}

// rebase replaces every string of the JSON document cfg that is from, or
// starts with from and a slash, with the same path below to.
func rebase(cfg []byte, from, to string) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(cfg))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return nil, err
	}
	var walk func(v any) any
	walk = func(v any) any {
		switch x := v.(type) {
		case string:
			if x == from {
				return to
			}
			if rest, ok := strings.CutPrefix(x, from+"/"); ok {
				return to + "/" + rest
			}
		case []any:
			for i := range x {
				x[i] = walk(x[i])
			}
		case map[string]any:
			for k, e := range x {
				x[k] = walk(e)
			}
		}
		return v
	}
	return json.Marshal(walk(doc))
}

// services are the resolved services of cfg, each as its keys.
func services(cfg []byte) (map[string]map[string]json.RawMessage, error) {
	var doc struct {
		Services map[string]map[string]json.RawMessage `json:"services"`
	}
	if err := json.Unmarshal(cfg, &doc); err != nil {
		return nil, fmt.Errorf("stacks: read the services of the configuration: %w", err)
	}
	return doc.Services, nil
}

func changedLine(service string, keys []string) core.DiffLine {
	return core.DiffLine{Op: "+", Text: "service " + cut(service) + ": configuration changed (" + firstNames(keys) + ")"}
}

// sameValue reports whether a and b are the same value. Compose indents its
// JSON and orders keys in its own way, and rebase does neither.
func sameValue(a, b json.RawMessage) bool {
	var x, y any
	return bytes.Equal(a, b) || json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && reflect.DeepEqual(x, y)
}

// serviceDiff names the services added, removed and changed between old
// and next, and the keys that changed: never a value. without are those of old
// that lack a container.
func serviceDiff(old, next map[string]map[string]json.RawMessage, without map[string]bool) []core.DiffLine {
	var diff []core.DiffLine
	for _, name := range slices.Sorted(maps.Keys(next)) {
		was, ok := old[name]
		if !ok {
			diff = append(diff, core.DiffLine{Op: "+", Text: "service " + cut(name) + " is added"})
			continue
		}
		now := next[name]
		var changed []string
		for _, k := range slices.Sorted(maps.Keys(now)) {
			if k != "image" && !sameValue(was[k], now[k]) {
				changed = append(changed, k)
			}
		}
		for _, k := range slices.Sorted(maps.Keys(was)) {
			if _, ok := now[k]; !ok && k != "image" {
				changed = append(changed, k)
			}
		}
		if !sameValue(was["image"], now["image"]) {
			diff = append(diff, core.DiffLine{Op: "+", Text: "service " + cut(name) + ": image changed"})
		}
		if len(changed) > 0 {
			slices.Sort(changed)
			diff = append(diff, changedLine(name, changed))
		}
		switch {
		case !sameValue(was["image"], now["image"]) || len(changed) > 0:
		case without[name] && !scaledToNone(now):
			diff = append(diff, core.DiffLine{Op: "+", Text: "service " + cut(name) + " has no container and gets one"})
		default:
			diff = append(diff, core.DiffLine{Op: " ", Text: "service " + cut(name) + " is unchanged"})
		}
	}
	for _, name := range slices.Sorted(maps.Keys(old)) {
		if _, ok := next[name]; !ok {
			diff = append(diff, core.DiffLine{Op: "-", Text: "service " + cut(name) + " is removed with its containers"})
		}
	}
	return diff
}

// dataSubs are the data subdirectories the writable binds of cfg mount:
// sources exactly one level below dataDir.
func dataSubs(cfg []byte, dataDir string) ([]string, error) {
	var doc struct {
		Services map[string]struct {
			Volumes []json.RawMessage `json:"volumes"`
		} `json:"services"`
	}
	if err := json.Unmarshal(cfg, &doc); err != nil {
		return nil, fmt.Errorf("stacks: read the volumes of the configuration: %w", err)
	}
	seen := map[string]bool{}
	for _, s := range doc.Services {
		for _, raw := range s.Volumes {
			var kind, source string
			var readOnly bool
			var short string
			if json.Unmarshal(raw, &short) == nil {
				kind, source, readOnly = shortMount(short)
			} else {
				var m struct {
					Type     string `json:"type"`
					Source   string `json:"source"`
					ReadOnly bool   `json:"read_only"`
				}
				if err := json.Unmarshal(raw, &m); err != nil {
					return nil, fmt.Errorf("stacks: read a volume of the configuration: %w", err)
				}
				kind, source, readOnly = m.Type, m.Source, m.ReadOnly
			}
			if kind != "bind" || readOnly {
				continue
			}
			rel, err := filepath.Rel(dataDir, filepath.Clean(source))
			if err == nil && dataSubPattern.MatchString(rel) {
				seen[rel] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(seen)), nil
}

// checkFiles runs the untrusted stack policy on the checkout: the raw Compose
// files, then docker compose config in the directory the run that follows
// uses, then the resolved configuration, which it answers. It comes before
// every up and every down, which both run the program a service names as its
// provider, on the host and as root.
func checkFiles(ctx context.Context, st stackCtx) ([]byte, error) {
	cfg, err := composeConfig(ctx, st)
	if err != nil {
		return nil, err
	}
	if vs := st.checkResolved(cfg, st.dir, st.dataDir); len(vs) > 0 {
		return nil, restricted(vs)
	}
	return cfg, nil
}

// checkBeforeUp runs checkFiles before an up, whose configuration it answers,
// and readies the data directories. A trusted stack passes unchecked, without
// one.
func checkBeforeUp(ctx context.Context, st stackCtx) ([]byte, error) {
	if st.trusted {
		return nil, nil
	}
	cfg, err := checkFiles(ctx, st)
	if err != nil {
		return nil, err
	}
	return cfg, dataDirs(st, cfg, true)
}

// dataDirs checks that each data subdirectory a writable bind of cfg mounts
// is a directory, so no symlink planted there becomes a mount. A missing one
// is created, through the tree, or passed over when create is false.
func dataDirs(st stackCtx, cfg []byte, create bool) error {
	subs, err := dataSubs(cfg, st.dataDir)
	if err != nil {
		return err
	}
	for _, sub := range subs {
		rel := st.name + "/" + dataDir + "/" + sub
		var err error
		if create {
			err = st.tree.MkdirAll(rel, 0o755)
		}
		if err == nil {
			var info fs.FileInfo
			if info, err = st.tree.Stat(rel); err == nil && !info.IsDir() {
				err = errors.New("it is not a directory")
			}
		}
		if err != nil && (create || !errors.Is(err, fs.ErrNotExist)) {
			return refuse(errcode.StacksRestricted, "the data directory %s/%s of stack %s cannot be mounted: %s; move what is there away",
				st.dataDir, sub, st.name, strings.TrimPrefix(err.Error(), "platform: "))
		}
	}
	return nil
}

// freshEnv writes the stack's .env file from its sealed values before an
// up, so a file edited or lost on the host never outlives the record.
func (m module) freshEnv(ctx context.Context, env core.Env, st stackCtx) error {
	values, err := storedEnv(ctx, env, st.name)
	if err != nil {
		return err
	}
	return m.writeEnv(st.tree, st.name, values)
}

func checkout(ctx context.Context, st stackCtx, commit string) error {
	_, err := gitRun(ctx, st, "-C", st.dir, "checkout", "--force", "--detach", commit)
	return err
}

// ready makes the commit that is checked out ready for an up, the .env file,
// then checkBeforeUp, and answers its configuration.
func (m module) ready(ctx context.Context, env core.Env, st stackCtx) ([]byte, error) {
	if err := m.freshEnv(ctx, env, st); err != nil {
		return nil, err
	}
	cfg, err := checkBeforeUp(ctx, st)
	if err == nil && st.trusted {
		cfg, err = composeConfig(ctx, st)
	}
	return cfg, err
}

// imageNames is the image that Compose runs for each service of cfg, the
// configuration of stack name.
func imageNames(name string, cfg []byte) (map[string]string, error) {
	var doc struct {
		Services map[string]struct {
			Image string `json:"image"`
		} `json:"services"`
	}
	if err := json.Unmarshal(cfg, &doc); err != nil {
		return nil, fmt.Errorf("stacks: read the images of the configuration: %w", err)
	}
	names := map[string]string{}
	for service, s := range doc.Services {
		names[service] = cmp.Or(s.Image, name+"-"+service)
	}
	return names, nil
}

// rollback runs the services of was again as asItRan has them, with the
// configuration that is checked out, and waits for the containers.
func (m module) rollback(ctx context.Context, env core.Env, st stackCtx, r row, was deployState) error {
	cfg, err := m.ready(ctx, env, st)
	if err != nil {
		return err
	}
	other, err := asItRan(st, cfg, was)
	if err != nil {
		return err
	}
	again, err := m.renew(ctx, env, st, cfg)
	if err != nil {
		return err
	}
	p := st.project
	p.Anew = again.Anew
	if other != nil {
		dir, err := st.callDir("images")
		if err != nil {
			return err
		}
		defer func() { _ = os.RemoveAll(dir) }()
		file := filepath.Join(dir, "images.json")
		if err := os.WriteFile(file, other, 0o600); err != nil {
			return fmt.Errorf("stacks: write what %s ran: %w", st.name, err)
		}
		p.Files = append(slices.Clone(p.Files), file)
		// A failure of a commit names no command to run on the host: the file is
		// gone by then.
		p.Commit = "that ran before"
	}
	if err := update.Rollback(ctx, m.updateDeps(env), p, was.Images); err != nil {
		return err
	}
	if err := again.done(ctx, env, st); err != nil {
		return err
	}
	if len(was.Images.Services) == 0 {
		return nil
	}
	return update.WaitHealthy(ctx, m.d.docker, r.Name, m.healthWait(r))
}

// restore puts stack r back to s, from before the deploy that is env's
// change and checked to out: its commit, then its images, and waits for the
// containers. A state without a commit is a stack never deployed, whose
// containers are taken down; volumes and data stay. After a deploy that failed
// with cause before its up the containers are as they were, and nothing is
// started.
func (m module) restore(ctx context.Context, env core.Env, st stackCtx, r row, s deployState, to string, cause error) error {
	if s.Commit == "" {
		if _, err := m.takeDown(ctx, env, st); err != nil {
			return err
		}
		// Compose leaves a network that a container outside the project is
		// attached to, and so does this.
		if err := m.removeNetworks(ctx, st.name); err != nil {
			env.Log.Warn("stacks: a network of the project is left", "stack", st.name, "error", err)
		}
		return nil
	}
	if err := st.goBack(ctx, s.Commit, to, env.ChangeID, env.ChangeID+undoneSuffix, false); err != nil {
		return err
	}
	if update.OnlyPulled(cause) {
		return update.Retag(ctx, m.updateDeps(env), st.project, s.Images)
	}
	return m.rollback(ctx, env, st, r, s)
}

// recordDeploy writes one row of stack name's deploy history and keeps the
// newest keepDeploys. It writes on a context of its own: a deploy that ran
// out of time still records how it ended.
func recordDeploy(ctx context.Context, env core.Env, name, actor, from, to, result string) error {
	ctx = context.WithoutCancel(ctx)
	at := env.Clock.Now().UTC().Format(timeFormat)
	if err := env.DB.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO stacks_deploys (stack, change_id, actor, from_commit, to_commit, result, at)
			VALUES (?, ?, ?, ?, ?, ?, ?)`, name, env.ChangeID, actor, from, to, result, at); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM stacks_deploys WHERE stack = ? AND id NOT IN
			(SELECT id FROM stacks_deploys WHERE stack = ? ORDER BY id DESC LIMIT ?)`, name, name, keepDeploys)
		return err
	}); err != nil {
		return fmt.Errorf("stacks: record the deploy of %s: %w", name, err)
	}
	return nil
}

// deployDetail is err as the operator reads it: its code and client-safe
// detail, or for an error without one what happened to the deploy.
func deployDetail(name string, err error) (errcode.Code, string) {
	switch e := errcode.From(err); {
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return errcode.Unavailable, "the deploy of stack " + name + " did not finish before its deadline"
	case e.Code == errcode.Internal:
		return errcode.Unavailable, "the deploy of stack " + name + " failed"
	default:
		return e.Code, e.Detail
	}
}

// Task records the images the stack runs, checks the commit out, checks it,
// pulls and runs up, and waits for the containers. A failure after the
// checkout puts the previous commit and images back here, before the error
// is returned; the deploy's row records how it ended. The automatic deploy
// state is written before anything else, so a task that is cut off leaves it.
func (h deploy) Task(ctx context.Context, env core.Env, in DeployInput) (Deployed, error) {
	record := func(err error) {
		if err != nil {
			env.Log.Error("stacks: record the automatic deploy state", "stack", in.Name, "error", err)
		}
	}
	if env.Principal.Actor != core.ActorAutoDeploy {
		record(seenByPerson(ctx, env, in.Name, in.Commit))
		return h.task(ctx, env, in)
	}
	record(recordAuto(ctx, env, in.Name, in.Commit, autoStarted, "", env.ChangeID))
	out, err := h.task(ctx, env, in)
	if err != nil {
		record(recordAuto(ctx, env, in.Name, in.Commit, autoFailed, errcode.From(err).Code, env.ChangeID))
	} else {
		record(recordAuto(ctx, env, in.Name, in.Commit, autoSucceeded, "", env.ChangeID))
	}
	return out, err
}

// recordAuto writes stack name's last automatic deploy, which
// stacks.stack.list reports as auto and the stacks service reads to stop
// retrying a commit. A stack deleted meanwhile gets no row.
func recordAuto(ctx context.Context, env core.Env, name, commit, result string, code errcode.Code, changeID string) error {
	ctx = context.WithoutCancel(ctx)
	at := env.Clock.Now().UTC().Format(timeFormat)
	return env.DB.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO stacks_auto (stack, commit_hash, result, code, change_id, at)
			SELECT name, ?, ?, ?, ?, ? FROM stacks_stacks WHERE name = ?
			ON CONFLICT (stack) DO UPDATE SET commit_hash = excluded.commit_hash, result = excluded.result, code = excluded.code,
				change_id = excluded.change_id, at = excluded.at`, commit, result, string(code), changeID, at, name)
		return err
	})
}

// seenByPerson makes stack name's automatic deploy row a seen one: a deploy
// by a person lifts the stop a failed or refused automatic one left, and the
// branch head stays as it is until it moves. A head found after the person's
// plan was made is left due, unless it is commit, which they deploy. The
// first deploy leaves a row in any case, with no commit when it saw no head:
// autoDue waits for one.
func seenByPerson(ctx context.Context, env core.Env, name, commit string) error {
	ctx = context.WithoutCancel(ctx)
	at := env.Clock.Now().UTC().Format(timeFormat)
	return env.DB.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO stacks_auto (stack, commit_hash, result, at)
			SELECT name, '', ?, ? FROM stacks_stacks WHERE name = ?
			ON CONFLICT (stack) DO UPDATE SET result = excluded.result, code = '', change_id = '', at = excluded.at`,
			autoSeen, at, name); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE stacks_auto SET commit_hash = f.head FROM stacks_fetch f
			WHERE stacks_auto.stack = ? AND f.stack = stacks_auto.stack AND f.head != '' AND (f.head = ? OR NOT EXISTS (
				SELECT 1 FROM core_changes c JOIN core_plans p ON p.id = c.plan_id WHERE c.id = ? AND p.created_at < f.head_at))`,
			name, commit, env.ChangeID)
		return err
	})
}

// failAuto turns stack name's automatic deploy into a failed one when it is
// the attempt of env's change, which a Verify of any deploy calls.
func failAuto(ctx context.Context, env core.Env, name string, code errcode.Code) error {
	ctx = context.WithoutCancel(ctx)
	at := env.Clock.Now().UTC().Format(timeFormat)
	return env.DB.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE stacks_auto SET result = ?, code = ?, at = ? WHERE stack = ? AND change_id = ? AND change_id != ''`,
			autoFailed, string(code), at, name, env.ChangeID)
		return err
	})
}

func (h deploy) task(ctx context.Context, env core.Env, in DeployInput) (Deployed, error) {
	r, err := h.target(ctx, env, in)
	if err != nil {
		return Deployed{}, err
	}
	unlock, err := lockStack(ctx, filepath.Join(h.m.d.treeDir, r.Name))
	if err != nil {
		return Deployed{}, core.Definite(err)
	}
	defer unlock()
	st, err := h.m.stackCtx(ctx, env, r)
	if err != nil {
		return Deployed{}, core.Definite(err)
	}
	from, err := deployedCommit(ctx, env.DB.Read(), r.Name)
	if err != nil {
		return Deployed{}, core.Definite(err)
	}
	if err := st.gitFree(); err != nil {
		return Deployed{}, err
	}
	last, _, err := st.lastCheckout(ctx, env.DB.Read())
	if err != nil {
		return Deployed{}, core.Definite(err)
	}
	d := h.m.updateDeps(env)
	rec, err := update.Capture(ctx, d, st.project)
	if err != nil {
		return Deployed{}, core.Definite(err)
	}
	before := deployState{Commit: from, Images: rec, Mounts: writableMounts(rec)}
	resource := deployEffectPrefix + r.Name
	seq, err := env.Effects.Intend(ctx, core.Effect{
		Kind: core.EffectModify, Resource: resource, Local: true, InverseLocal: true, Before: before.doc(),
	}, nil)
	if err != nil {
		return Deployed{}, err
	}
	next := st
	next.commit = in.Commit
	broken := false
	if err = next.setAside(ctx, in.Commit, last, env.ChangeID); err == nil {
		err = checkout(ctx, next, in.Commit)
		broken = err != nil
	}
	var again renewal
	if err == nil {
		var cfg []byte
		if cfg, err = h.m.ready(ctx, env, next); err == nil {
			again, err = h.m.renew(ctx, env, next, cfg)
		}
	}
	if err != nil {
		return Deployed{}, h.refused(ctx, env, st, r, seq, from, in.Commit, broken, err)
	}
	p := st.project
	p.Anew = again.Anew
	if from != "" && from != in.Commit {
		p.Commit = short(in.Commit)
	}
	if err := update.PullUp(ctx, d, p, h.m.healthWait(r)); err != nil {
		return Deployed{}, h.failed(ctx, env, st, r, seq, before, in.Commit, err)
	}
	// The stack runs the commit now: the row says so before anything else
	// can fail, so the deployed commit never names the one it replaced.
	if err := recordDeploy(ctx, env, r.Name, env.Principal.Actor, from, in.Commit, deploySucceeded); err != nil {
		return Deployed{}, err
	}
	if err := again.done(ctx, env, st); err != nil {
		return Deployed{}, err
	}
	if err := st.ended(env.ChangeID); err != nil {
		return Deployed{}, err
	}
	now, err := update.Capture(ctx, d, st.project)
	if err != nil {
		return Deployed{}, err
	}
	if err := env.Effects.Made(ctx, seq, resource, deployState{Commit: in.Commit, Images: now}.doc()); err != nil {
		return Deployed{}, err
	}
	return Deployed{Name: r.Name, From: from, To: in.Commit, Replaced: st.replaced(env.ChangeID)}, nil
}

// refused ends a deploy whose commit could not be readied for an up: the
// checkout failed, or the policy or a data directory refused it. Nothing
// was pulled or started; the previous commit is checked out again. broken says
// that the checkout failed half way.
func (h deploy) refused(ctx context.Context, env core.Env, st stackCtx, r row, seq int, from, to string, broken bool, cause error) error {
	code, detail := deployDetail(r.Name, cause)
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackBudget)
	defer cancel()
	if from != "" {
		if err := st.goBack(rctx, from, to, env.ChangeID, env.ChangeID+undoneSuffix, broken); err != nil {
			env.Log.Error("stacks: a deploy was refused and the previous checkout was not restored", "stack", r.Name, "error", err)
			_ = recordDeploy(ctx, env, r.Name, env.Principal.Actor, from, to, deployFailed)
			return errcode.New(code, detail+"; commit "+short(from)+" could not be checked out again, so the checkout may hold commit "+
				short(to)+"; nothing was started"+st.replacedNote(env.ChangeID))
		}
	}
	if err := st.ended(env.ChangeID); err != nil {
		return err
	}
	if err := env.Effects.Skipped(rctx, seq); err != nil {
		return fmt.Errorf("stacks: journal the refused deploy of %s: %w", r.Name, err)
	}
	if err := recordDeploy(ctx, env, r.Name, env.Principal.Actor, from, to, deployFailed); err != nil {
		return err
	}
	return errcode.New(code, detail+"; nothing was pulled or started"+st.replacedNote(env.ChangeID))
}

// failed rolls back a deploy whose pull, up or wait failed with cause, and
// returns the task's error. The error is built from the causes' codes and
// details and never wraps them: the deploy changed the host.
func (h deploy) failed(ctx context.Context, env core.Env, st stackCtx, r row, seq int, before deployState, to string, cause error) error {
	code, detail := deployDetail(r.Name, cause)
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), h.m.healthWait(r)+rollbackBudget)
	defer cancel()
	if rerr := h.m.restore(rctx, env, st, r, before, to, cause); rerr != nil {
		// A failed row says the stack went back; with the rollback failed
		// what runs is unknown, and the change, left with its intended
		// effect, is what records that.
		its, why := deployDetail(r.Name, rerr)
		env.Log.Error("stacks: a deploy failed and its rollback failed", "stack", r.Name, "deploy", cause, "rollback", rerr)
		return errcode.New(code, detail+"; the rollback failed too: "+engine.Beside(code, its, why)+"; repair this change on its page, or check the stack on the host"+
			st.replacedNote(env.ChangeID))
	}
	if err := recordDeploy(ctx, env, r.Name, env.Principal.Actor, before.Commit, to, deployFailed); err != nil {
		return err
	}
	if err := st.ended(env.ChangeID); err != nil {
		return err
	}
	env.Log.Warn("stacks: a deploy failed and was rolled back", "stack", r.Name, "deploy", cause)
	if err := env.Effects.Skipped(rctx, seq); err != nil {
		return fmt.Errorf("stacks: journal the rolled back deploy of %s: %w", r.Name, err)
	}
	if before.Commit == "" {
		detail = itsLog.ReplaceAllString(detail, "; to read its log, deploy again and run docker logs $1 meanwhile")
		return errcode.New(code, detail+"; docker compose down removed the stack's containers again, keeping its volumes and data"+
			st.replacedNote(env.ChangeID))
	}
	return errcode.New(code, detail+"; commit "+short(before.Commit)+" and the images the services ran were put back"+
		st.replacedNote(env.ChangeID+undoneSuffix))
}

// Verify checks that the stack's newest deploy row names the commit and
// that its containers run healthy. A failure is the automatic deploy's too,
// whose task had recorded a success. A cancelled ctx is the engine closing:
// Verify runs again at the next start.
func (h deploy) Verify(ctx context.Context, env core.Env, in DeployInput, _ Deployed) error {
	err := h.verify(ctx, env, in)
	if err != nil && !errors.Is(ctx.Err(), context.Canceled) {
		if aerr := failAuto(ctx, env, in.Name, errcode.From(err).Code); aerr != nil {
			env.Log.Error("stacks: record the automatic deploy state", "stack", in.Name, "error", aerr)
		}
	}
	return err
}

func (h deploy) verify(ctx context.Context, env core.Env, in DeployInput) error {
	commit, err := deployedCommit(ctx, env.DB.Read(), in.Name)
	if err != nil {
		return err
	}
	if commit != in.Commit {
		return fmt.Errorf("stacks: stack %s runs commit %q, not %s", in.Name, commit, in.Commit)
	}
	return update.WaitHealthy(ctx, h.m.d.docker, in.Name, 0)
}

func (h deploy) stackOf(e core.Effect) (string, error) {
	name, ok := strings.CutPrefix(e.Resource, deployEffectPrefix)
	if !ok || checkName(name) != nil {
		return "", fmt.Errorf("stacks: %q is not a stack's deploy", e.Resource)
	}
	return name, nil
}

// Observe reads the commit the stack runs, its images and whether the deploy of e
// changed the checkout and did not get to its end: the containers start on what is
// checked out. A deploy that got there keeps the list of what it moved, which says
// nothing then.
func (h deploy) Observe(ctx context.Context, env core.Env, e core.Effect) (core.Observation, error) {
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
	now := deployState{Commit: commit, Images: rec}
	var before, post deployState
	_ = json.Unmarshal(e.Before.State, &before)
	if e.Post != nil {
		_ = json.Unmarshal(e.Post.State, &post)
	}
	if before.Commit != "" && commit == before.Commit && (e.Post == nil || post.CheckoutChanged) {
		st, err := h.m.checkoutCtx(env, row{record: record{Name: name}})
		if err != nil {
			return core.Observation{}, err
		}
		if _, _, now.CheckoutChanged, err = st.readList(e.ChangeID); err != nil {
			return core.Observation{}, err
		}
	}
	return core.Observation{Current: now.asRecorded(e), Resource: e.Resource, Matches: 1, Exclusive: true}, nil
}

// undoTarget is the stack effect e deployed, the state its undo puts back
// and the one it undoes.
func (h deploy) undoTarget(ctx context.Context, env core.Env, e core.Effect) (r row, back, undone deployState, err error) {
	name, err := h.stackOf(e)
	if err != nil {
		return r, back, undone, core.Definite(err)
	}
	to := e.Before
	if e.UndoTo != nil {
		to = *e.UndoTo
	}
	if err := json.Unmarshal(to.State, &back); err != nil {
		return r, back, undone, core.Definite(fmt.Errorf("stacks: the recorded deploy of %s cannot be read: %w", name, err))
	}
	if e.Post != nil {
		if err := json.Unmarshal(e.Post.State, &undone); err != nil {
			return r, back, undone, core.Definite(fmt.Errorf("stacks: the deploy of %s cannot be read: %w", name, err))
		}
	}
	r, err = h.m.recorded(ctx, env, name)
	return r, back, undone, err
}

// checkImages refuses to put stack st back to s when an image s names is
// gone. A state without a commit is put back with down, which needs none.
func (h deploy) checkImages(ctx context.Context, env core.Env, st stackCtx, s deployState) error {
	if s.Commit == "" {
		s.Images = update.Record{}
	}
	return update.CheckRollback(ctx, h.m.updateDeps(env), st.project, s.Images)
}

// UndoCheck refuses an undo that Inverse would refuse, before the engine
// claims it: an image the services ran was pruned, or an untrusted stack may
// not run its previous commit. It takes no lock: a fetch only adds to what git
// archive reads, and what else holds the stack Inverse waits for.
func (h deploy) UndoCheck(ctx context.Context, env core.Env, effects []core.Effect) error {
	for _, e := range effects {
		if strings.HasPrefix(e.Resource, deployEffectPrefix) && e.State != core.EffectSkipped && e.State != core.EffectUndone {
			if err := h.undoCheck(ctx, env, e); err != nil {
				return err
			}
		}
	}
	return nil
}

func (h deploy) undoCheck(ctx context.Context, env core.Env, e core.Effect) error {
	r, back, _, err := h.undoTarget(ctx, env, e)
	if err != nil {
		return err
	}
	st, err := h.m.stackCtx(ctx, env, r)
	if err != nil {
		return err
	}
	if err := h.checkImages(ctx, env, st, back); err != nil || back.Commit == "" || st.trusted {
		return err
	}
	if st, err = h.m.planCtx(ctx, env, r); err != nil {
		return err
	}
	cfg, _, err := h.resolve(ctx, st, r, back.Commit)
	switch {
	case errors.Is(err, errNotExtracted), errors.Is(err, errCutShort):
		// Inverse checks the commit out and extracts nothing, and a busy host
		// cuts a run short too.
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

// Inverse undoes a deploy as its rollback does: the previous commit, its
// check and the recorded images, or down for a first deploy. It records an
// undone row naming the undoer.
func (h deploy) Inverse(ctx context.Context, env core.Env, e core.Effect) (core.InverseResult, error) {
	r, back, undone, err := h.undoTarget(ctx, env, e)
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
	if err := h.checkImages(ctx, env, st, back); err != nil {
		return core.InverseResult{}, err
	}
	if err := h.m.restore(ctx, env, st, r, back, undone.Commit, nil); err != nil {
		if core.IsDefinite(err) && back.Commit != "" && undone.Commit != "" && !undone.CheckoutChanged {
			// Nothing was started, but the previous commit is checked out.
			if cerr := st.goBack(ctx, undone.Commit, back.Commit, env.ChangeID+undoneSuffix, env.ChangeID, false); cerr != nil {
				return core.InverseResult{}, fmt.Errorf("stacks: the undo of %s was refused (%s) and commit %s was not checked out again: %w",
					r.Name, err.Error(), short(undone.Commit), cerr)
			}
		}
		return core.InverseResult{}, err
	}
	if dir := st.replaced(env.ChangeID + undoneSuffix); dir != "" {
		env.Log.Info("stacks: the undo of a deploy moved what was written in the checkout since", "stack", r.Name, "directory", dir)
	}
	return core.InverseResult{}, recordDeploy(ctx, env, r.Name, env.Principal.Actor, back.Commit, undone.Commit, deployUndone)
}
