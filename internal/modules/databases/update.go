package databases

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/docker/autoupdate"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine"
	"github.com/darkraise/darkpanel/internal/modules/docker/registryauth"
	"github.com/darkraise/darkpanel/internal/modules/docker/update"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

const (
	updateTimeout     = 30 * time.Minute
	autoUpdateTimeout = 30 * time.Second
	// rollbackBudget bounds a rollback beyond the health wait. It runs on a
	// context of its own: an update that failed because the change's
	// deadline passed would otherwise leave the new image running.
	rollbackBudget = 5 * time.Minute
	// dumpFresh is how old an instance's last dump may be before an
	// update's plan warns.
	dumpFresh = 24 * time.Hour
	// minWindow is the shortest automatic update window.
	minWindow = time.Hour

	// The engine takes an effect's resource only as <module>.<noun>:<identity>.
	imageEffectPrefix  = ID + ".image:"
	windowEffectPrefix = ID + ".window:"
)

// UpdateInput is the input of databases.instance.update.
type UpdateInput struct {
	Name       string `json:"name" jsonschema:"pattern=^[a-z0-9][a-z0-9-]{0\\,30}$" jsonschema_description:"The instance's name."`
	AutoDigest string `json:"autoDigest,omitempty" jsonschema_description:"Set by an automatic update: the registry digests it updates to, recorded with its attempt."`
}

// Updated is the output of databases.instance.update.
type Updated struct {
	Name  string `json:"name"`
	Image string `json:"image" jsonschema_description:"The image reference that was pulled, such as postgres:17."`
	From  string `json:"from" jsonschema_description:"The ID of the image the container ran before."`
	To    string `json:"to" jsonschema_description:"The ID of the image the container runs now; the same as from when the pull brought nothing newer."`
}

// AutoUpdateInput is the input of databases.instance.autoupdate.
type AutoUpdateInput struct {
	Name  string `json:"name" jsonschema:"pattern=^[a-z0-9][a-z0-9-]{0\\,30}$" jsonschema_description:"The instance's name."`
	Start string `json:"start,omitempty" jsonschema:"pattern=^(([01][0-9]|2[0-3]):[0-5][0-9])?$" jsonschema_description:"The start of the daily window, HH:MM on the host's clock. Leave out start and end to turn automatic updates off."`
	End   string `json:"end,omitempty" jsonschema:"pattern=^(([01][0-9]|2[0-3]):[0-5][0-9])?$" jsonschema_description:"The end of the daily window, at least one hour after the start; an end before the start is on the next day."`
}

// AutoUpdate is the output of databases.instance.autoupdate: the window
// the instance has now, both times empty when off.
type AutoUpdate struct {
	Name  string `json:"name"`
	Start string `json:"start"`
	End   string `json:"end"`
}

func (m module) updateActions() []core.ActionDef {
	return []core.ActionDef{
		core.DefineTask[UpdateInput, Updated](core.ActionSpec{
			Name: ID + ".instance.update", Version: 1, Class: core.ClassCompensable, Side: core.SideAgent,
			Summary: "Pull a database instance's image and recreate its container from it; when the new container is not healthy, " +
				"the previous image is restored.",
			LockKeysFor: instanceLockKeys, LockKeyPrefixes: []string{lockKeyPrefix},
			MinScope: core.ScopeOperate, ApplyTimeout: updateTimeout,
		}, updateHandler{m: m}),
		core.DefineMutating[AutoUpdateInput, AutoUpdate](core.ActionSpec{
			Name: ID + ".instance.autoupdate", Version: 1, Class: core.ClassCompensable, Side: core.SideAgent,
			Summary:     "Set or turn off the daily window in which a database instance's image is updated automatically.",
			LockKeysFor: instanceLockKeys, LockKeyPrefixes: []string{lockKeyPrefix},
			MinScope: core.ScopeAdmin, ApplyTimeout: autoUpdateTimeout,
		}, autoUpdateHandler{m: m}),
	}
}

// project is instance name's Compose project as the shared update routine
// takes it.
func (m module) project(name string) update.Project {
	dir := m.d.treeDir + "/" + name
	return update.Project{Name: projectName(name), Dir: dir, Files: []string{dir + "/" + composeFileName}, Label: "instance " + name}
}

func (m module) updateDeps(env core.Env) update.Deps {
	return update.Deps{Exec: env.Exec, Docker: m.d.docker, Registries: registryauth.New(env, m.d.docker, m.d.lstat, m.d.readFile),
		Poll: m.d.healthPoll, Lstat: m.d.lstat, ReadFile: m.d.readFile, LogTail: m.d.logTail}
}

// updateHandler updates an instance's image through the shared update
// routine. Its one effect is the image the instance's container runs.
type updateHandler struct{ m module }

func imageDoc(r update.Record) core.StateDoc {
	if r.Services == nil {
		r.Services = map[string]update.Image{}
	}
	b, _ := json.Marshal(r)
	return core.StateDoc{State: b}
}

// target returns the instance's record and its running container, or the
// refusal for an instance an update cannot recreate. It only reads, so its
// refusals are Definite.
func (h updateHandler) target(ctx context.Context, env core.Env, name string) (*record, dockerapi.ContainerJSON, error) {
	r, err := h.m.recorded(ctx, env, name)
	if err != nil {
		return nil, dockerapi.ContainerJSON{}, err
	}
	container := projectName(name)
	c, err := h.m.d.docker.InspectContainer(ctx, container)
	switch {
	case dockerapi.IsNotFound(err):
		return nil, c, invalid("/name", "instance "+name+" has no container; start it before updating it")
	case err != nil:
		return nil, c, core.Definite(dockerFailure("look for", "container", container, err))
	case !c.State.Running:
		return nil, c, invalid("/name", "instance "+name+" is not running; start it before updating it")
	}
	return r, c, h.composeFile(env, name)
}

// composeFile refuses instance name when the file its container is
// recreated from is gone. Its errors are Definite.
func (h updateHandler) composeFile(env core.Env, name string) error {
	tree, err := env.Files.Tree(h.m.d.treeDir)
	if err != nil {
		return core.Definite(fmt.Errorf("databases: open %s: %w", h.m.d.treeDir, err))
	}
	switch _, err := tree.Stat(name + "/" + composeFileName); {
	case errors.Is(err, fs.ErrNotExist):
		return refuse(errcode.NotFound, "instance %s has no %s to recreate its container from", name, composeFileName)
	case err != nil:
		return core.Definite(fmt.Errorf("databases: look for %s of %s: %w", composeFileName, name, err))
	}
	return nil
}

// Plan previews the update; an automatic update's refusal is recorded as
// its attempt, except a busy one, which the service tries again.
func (h updateHandler) Plan(ctx context.Context, env core.Env, in UpdateInput) (core.PlanOutcome, error) {
	out, err := h.plan(ctx, env, in)
	if err != nil {
		refusedAttempt(ctx, env, in, err)
	}
	return out, err
}

// refusedAttempt records an automatic update's refused plan, except a
// busy one, which the service tries again at its next tick, and one whose
// caller went away, which refused nothing.
func refusedAttempt(ctx context.Context, env core.Env, in UpdateInput, err error) {
	if code := errcode.From(err).Code; env.Principal.Actor == core.ActorAutoUpdate && ctx.Err() == nil && code != errcode.ChangeBusy {
		recordAttempt(ctx, env, in, autoupdate.Refused, code, "")
	}
}

func (h updateHandler) plan(ctx context.Context, env core.Env, in UpdateInput) (core.PlanOutcome, error) {
	r, c, err := h.target(ctx, env, in.Name)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	if err := h.m.composeRuns(); err != nil {
		return core.PlanOutcome{}, err
	}
	m, ok := majorOf(r.Engine, r.Major)
	if !ok {
		return core.PlanOutcome{}, refuse(errcode.InvalidInput, "%s %s of instance %s is not offered any more", r.Engine, r.Major, in.Name)
	}
	container := projectName(in.Name)
	diff := []core.DiffLine{
		{Op: " ", Text: "container " + container + " runs image " + c.Image},
		{Op: "+", Text: "pull " + m.Image() + " and recreate the container from it when it is newer; the database restarts and its connections drop"},
		{Op: " ", Text: "the data volume " + volumeName(in.Name) + " is kept"},
		{Op: " ", Text: fmt.Sprintf("when the new container is not healthy within %s, the previous image is tagged %s again and the "+
			"container is recreated from it; an undo does the same, and restores the image, not data the new version wrote",
			core.InWords(h.m.d.healthWait), m.Image())},
	}
	others, err := h.sharing(ctx, m.Image(), container)
	if err != nil {
		return core.PlanOutcome{}, core.Definite(err)
	}
	if len(others) > 0 {
		diff = append(diff, core.DiffLine{Op: " ", Text: "the tag " + m.Image() + " is the whole host's: these containers of it run on, and get the " +
			"new image when they are next made again: " + strings.Join(others, ", ")})
	}
	dumped, err := lastDump(ctx, env.DB.Read(), in.Name)
	if err != nil {
		return core.PlanOutcome{}, core.Definite(err)
	}
	if at, err := time.Parse(timeFormat, dumped); err != nil || env.Clock.Now().Sub(at) >= dumpFresh {
		line := dumpLine(dumped)
		line.Op = core.DiffWarning
		line.Text = "no successful dump of this instance is younger than 24 h (" + line.Text + "); back it up before updating"
		diff = append(diff, line)
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%s\x00%s\x00%s", in.Name, r.Engine, r.Major, c.Image))
	return core.PlanOutcome{Diff: diff, StateHash: hex.EncodeToString(sum[:])}, nil
}

// sharing are the containers but own that were made from the tag image, sorted
// by name.
func (h updateHandler) sharing(ctx context.Context, image, own string) ([]string, error) {
	list, err := h.m.d.docker.ListContainers(ctx, dockerapi.ListContainersOptions{All: true})
	if err != nil {
		return nil, dockerFailure("list", "the containers of image", image, err)
	}
	var out []string
	for _, c := range list {
		if c.Image != image || len(c.Names) == 0 {
			continue
		}
		if name := strings.TrimPrefix(c.Names[0], "/"); name != own {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out, nil
}

// restore rolls instance name back to rec after an update that failed with
// cause and waits for its container, on a context detached from ctx. When the
// update did not come to its up, the container is the one it was.
func (h updateHandler) restore(ctx context.Context, env core.Env, name string, rec update.Record, cause error) error {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), h.m.d.healthWait+rollbackBudget)
	defer cancel()
	d, p := h.m.updateDeps(env), h.m.project(name)
	if update.OnlyPulled(cause) {
		return update.Retag(rctx, d, p, rec)
	}
	if err := update.Rollback(rctx, d, p, rec); err != nil {
		return err
	}
	return h.m.waitHealthy(rctx, projectName(name))
}

// updateDetail is err as the operator reads it: its code and client-safe
// detail, or for an error without one what happened to the update.
func updateDetail(name string, err error) (errcode.Code, string) {
	switch e := errcode.From(err); {
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return errcode.Unavailable, "the update of instance " + name + " did not finish before its deadline"
	case e.Code == errcode.Internal:
		return errcode.Unavailable, "the update of instance " + name + " failed"
	default:
		return e.Code, e.Detail
	}
}

// failed rolls back an update that failed with cause after the container
// may have been recreated, and returns the task's error. The error is built
// from the causes' codes and details and never wraps them: a rollback that
// could not start is Definite for itself, having changed nothing, while the
// update it follows did change the host.
func (h updateHandler) failed(ctx context.Context, env core.Env, name string, seq int, rec update.Record, cause error) error {
	code, detail := updateDetail(name, cause)
	if rerr := h.restore(ctx, env, name, rec, cause); rerr != nil {
		its, why := updateDetail(name, rerr)
		env.Log.Error("databases: an update failed and its rollback failed", "instance", name, "update", cause, "rollback", rerr)
		return errcode.New(code, update.WithLog(cause, detail+"; the rollback failed too, so the instance may still run the new image: "+engine.Beside(code, its, why)+
			"; repair this change on its page, or check the instance on the host"))
	}
	env.Log.Warn("databases: an update failed and was rolled back", "instance", name, "update", cause)
	if serr := env.Effects.Skipped(context.WithoutCancel(ctx), seq); serr != nil {
		return fmt.Errorf("databases: journal the rolled back update of %s: %w", name, serr)
	}
	return errcode.New(code, update.WithLog(cause, detail+"; the previous image was restored and the instance runs it again"))
}

// Task records the image the container runs, pulls the major tag, recreates
// the container and waits for it. A failure after the record is rolled
// back here, before the error is returned: the effect is skipped only when
// the previous image runs healthy again, and is left for the engine to
// settle otherwise. An automatic update records its attempt before it
// starts, so that one cut off is not tried again for the same digest, and
// again at its end.
func (h updateHandler) Task(ctx context.Context, env core.Env, in UpdateInput) (Updated, error) {
	automatic := env.Principal.Actor == core.ActorAutoUpdate
	if automatic {
		recordAttempt(ctx, env, in, autoupdate.Started, "", env.ChangeID)
	}
	out, err := h.task(ctx, env, in)
	if automatic {
		if err != nil {
			recordAttempt(ctx, env, in, autoupdate.Failed, errcode.From(err).Code, env.ChangeID)
		} else {
			recordAttempt(ctx, env, in, autoupdate.Succeeded, "", env.ChangeID)
		}
	}
	return out, err
}

// recordAttempt records an automatic update of the instance in its own
// write; a failed record is logged and never changes the outcome.
func recordAttempt(ctx context.Context, env core.Env, in UpdateInput, result string, code errcode.Code, changeID string) {
	a := autoupdate.Attempt{Project: projectName(in.Name), Digest: in.AutoDigest, ChangeID: changeID, Result: result,
		Code: string(code), At: autoupdate.Stamp(env.Clock.Now())}
	if err := autoupdate.RecordAttempt(context.WithoutCancel(ctx), env.DB, a); err != nil {
		env.Log.Error("databases: record an automatic update", "instance", in.Name, "error", err)
	}
}

func (h updateHandler) task(ctx context.Context, env core.Env, in UpdateInput) (Updated, error) {
	if _, _, err := h.target(ctx, env, in.Name); err != nil {
		return Updated{}, err
	}
	d, p := h.m.updateDeps(env), h.m.project(in.Name)
	rec, err := update.Capture(ctx, d, p)
	if err != nil {
		return Updated{}, core.Definite(err)
	}
	was, ok := rec.Services[serviceName]
	if !ok || len(rec.Services) != 1 {
		return Updated{}, refuse(errcode.Unavailable, "project %s does not have exactly its service %s, so instance %s is not updated",
			p.Name, serviceName, in.Name)
	}
	seq, err := env.Effects.Intend(ctx, core.Effect{
		Kind: core.EffectModify, Resource: imageEffectPrefix + in.Name, Local: true, InverseLocal: true, Before: imageDoc(rec),
	}, nil)
	if err != nil {
		return Updated{}, err
	}
	if err := update.PullUp(ctx, d, p, h.m.d.healthWait); err != nil {
		return Updated{}, h.failed(ctx, env, in.Name, seq, rec, err)
	}
	now, err := update.Capture(ctx, d, p)
	if err != nil {
		return Updated{}, err
	}
	if err := env.Effects.Made(ctx, seq, imageEffectPrefix+in.Name, imageDoc(now)); err != nil {
		return Updated{}, err
	}
	return Updated{Name: in.Name, Image: was.Ref, From: was.ID, To: now.Services[serviceName].ID}, nil
}

// Verify checks that the container runs the update's image healthy. A
// failure fails the attempt of an automatic update too, unless the engine
// is closing: it runs Verify again at its next start.
func (h updateHandler) Verify(ctx context.Context, env core.Env, in UpdateInput, out Updated) error {
	err := h.verify(ctx, in, out)
	if err != nil && !errors.Is(ctx.Err(), context.Canceled) {
		code, at := string(errcode.From(err).Code), autoupdate.Stamp(env.Clock.Now())
		if err := autoupdate.FailAttempt(context.WithoutCancel(ctx), env.DB, projectName(in.Name), env.ChangeID, code, at); err != nil {
			env.Log.Error("databases: record a failed automatic update", "instance", in.Name, "error", err)
		}
	}
	return err
}

// verify checks the container from in alone when out is recovery's zero
// value.
func (h updateHandler) verify(ctx context.Context, in UpdateInput, out Updated) error {
	container := projectName(in.Name)
	c, err := h.m.d.docker.InspectContainer(ctx, container)
	if err != nil {
		return fmt.Errorf("databases: inspect container %s: %w", container, err)
	}
	if !c.State.Running || c.State.Health == nil || c.State.Health.Status != "healthy" {
		return fmt.Errorf("databases: container %s is not running healthy", container)
	}
	if out.To != "" && c.Image != out.To {
		return fmt.Errorf("databases: container %s runs image %s, not %s", container, c.Image, out.To)
	}
	return nil
}

func (h updateHandler) Observe(ctx context.Context, env core.Env, e core.Effect) (core.Observation, error) {
	name, ok := strings.CutPrefix(e.Resource, imageEffectPrefix)
	if !ok || !namePattern.MatchString(name) {
		return core.Observation{}, fmt.Errorf("databases: %q is not an instance's image", e.Resource)
	}
	rec, err := update.Capture(ctx, h.m.updateDeps(env), h.m.project(name))
	if err != nil {
		return core.Observation{}, err
	}
	return core.Observation{Current: imageDoc(rec), Resource: e.Resource, Matches: 1, Exclusive: true}, nil
}

// undoTarget is the instance an undo of e acts on and the image it puts
// back, or the refusal for an instance that is gone or cannot be recreated.
// It only reads, so its refusals are Definite.
func (h updateHandler) undoTarget(ctx context.Context, env core.Env, e core.Effect) (string, update.Record, error) {
	name, ok := strings.CutPrefix(e.Resource, imageEffectPrefix)
	if !ok || !namePattern.MatchString(name) {
		return "", update.Record{}, core.Definite(fmt.Errorf("databases: %q is not an instance's image", e.Resource))
	}
	to := e.Before
	if e.UndoTo != nil {
		to = *e.UndoTo
	}
	var rec update.Record
	if err := json.Unmarshal(to.State, &rec); err != nil {
		return "", update.Record{}, core.Definite(fmt.Errorf("databases: the recorded image of instance %s cannot be read: %w", name, err))
	}
	if len(rec.Services) == 0 {
		return "", update.Record{}, core.Definite(fmt.Errorf("databases: the effect of instance %s records no image", name))
	}
	if _, err := h.m.recorded(ctx, env, name); err != nil {
		return "", update.Record{}, err
	}
	return name, rec, h.composeFile(env, name)
}

// UndoCheck refuses an undo that Inverse would refuse, before the engine
// claims it.
func (h updateHandler) UndoCheck(ctx context.Context, env core.Env, effects []core.Effect) error {
	for _, e := range effects {
		if !strings.HasPrefix(e.Resource, imageEffectPrefix) || e.State == core.EffectSkipped || e.State == core.EffectUndone {
			continue
		}
		name, rec, err := h.undoTarget(ctx, env, e)
		if err == nil {
			err = update.CheckRollback(ctx, h.m.updateDeps(env), h.m.project(name), rec)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// Inverse undoes an update: it tags the recorded image as the major tag
// again, recreates the container from it and waits for it.
func (h updateHandler) Inverse(ctx context.Context, env core.Env, e core.Effect) (core.InverseResult, error) {
	name, rec, err := h.undoTarget(ctx, env, e)
	if err != nil {
		return core.InverseResult{}, err
	}
	if err := update.Rollback(ctx, h.m.updateDeps(env), h.m.project(name), rec); err != nil {
		return core.InverseResult{}, err
	}
	return core.InverseResult{}, h.m.waitHealthy(ctx, projectName(name))
}

// window is a daily automatic update window, both times empty when off.
type window struct {
	Start string `json:"start"`
	End   string `json:"end"`
}

func (w window) off() bool { return w.Start == "" && w.End == "" }

func (w window) String() string {
	if w.off() {
		return "off"
	}
	return "daily between " + w.Start + " and " + w.End + " on the host's clock"
}

func windowDoc(w *window) core.StateDoc {
	if w == nil {
		return core.StateDoc{State: json.RawMessage("null")}
	}
	b, _ := json.Marshal(w)
	return core.StateDoc{State: b}
}

// checkWindow refuses a window that is half given, malformed or shorter
// than minWindow. An end at or before the start is on the next day.
func checkWindow(w window) error {
	switch {
	case w.off():
		return nil
	case w.Start == "":
		return invalid("/start", "give a start and an end, or neither to turn automatic updates off")
	case w.End == "":
		return invalid("/end", "give a start and an end, or neither to turn automatic updates off")
	}
	start, err := time.Parse("15:04", w.Start)
	if err != nil || len(w.Start) != 5 {
		return invalid("/start", "the start is a time of day as HH:MM, such as 02:00")
	}
	end, err := time.Parse("15:04", w.End)
	if err != nil || len(w.End) != 5 {
		return invalid("/end", "the end is a time of day as HH:MM, such as 04:00")
	}
	length := end.Sub(start)
	if length < 0 {
		length += 24 * time.Hour
	}
	if length < minWindow {
		return invalid("/end", fmt.Sprintf("the window is at least 1 hour; %s to %s is %d minutes", w.Start, w.End, int(length.Minutes())))
	}
	return nil
}

// loadWindow is instance name's window, nil for no instance.
func loadWindow(ctx context.Context, q querier, name string) (*window, error) {
	var w window
	err := q.QueryRowContext(ctx, "SELECT auto_update_start, auto_update_end FROM databases_instances WHERE name = ?", name).Scan(&w.Start, &w.End)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("databases: read the update window of %s: %w", name, err)
	}
	return &w, nil
}

// storeWindow writes instance name's window, and fails when the instance
// is gone.
func storeWindow(ctx context.Context, env core.Env, name string, w window) error {
	return env.DB.Write(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "UPDATE databases_instances SET auto_update_start = ?, auto_update_end = ? WHERE name = ?", w.Start, w.End, name)
		if err != nil {
			return fmt.Errorf("databases: write the update window of %s: %w", name, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("databases: write the update window of %s: %w", name, err)
		}
		if n != 1 {
			return fmt.Errorf("databases: write the update window of %s: %d rows changed", name, n)
		}
		return nil
	})
}

// autoUpdateHandler sets an instance's automatic update window. Its one
// effect is the window in the instance's record.
type autoUpdateHandler struct{ m module }

// check returns the instance's record, its window now and the window in
// asks for, or the refusal. It only reads, so its refusals are Definite.
func (h autoUpdateHandler) check(ctx context.Context, env core.Env, in AutoUpdateInput) (r *record, now, want window, err error) {
	if r, err = h.m.recorded(ctx, env, in.Name); err != nil {
		return nil, window{}, window{}, err
	}
	want = window{Start: in.Start, End: in.End}
	if err := checkWindow(want); err != nil {
		return nil, window{}, window{}, err
	}
	cur, err := loadWindow(ctx, env.DB.Read(), in.Name)
	if err != nil {
		return nil, window{}, window{}, core.Definite(err)
	}
	if cur == nil {
		return nil, window{}, window{}, refuse(errcode.NotFound, "no database instance %s", in.Name)
	}
	if *cur == want {
		return nil, window{}, window{}, invalid("/start", "automatic updates of instance "+in.Name+" are already "+want.String())
	}
	return r, *cur, want, nil
}

func (h autoUpdateHandler) Plan(ctx context.Context, env core.Env, in AutoUpdateInput) (core.PlanOutcome, error) {
	r, now, want, err := h.check(ctx, env, in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	diff := []core.DiffLine{
		{Op: " ", Text: "instance " + in.Name + " (" + r.Engine + " " + r.Major + ")"},
		{Op: "-", Text: "automatic updates: " + now.String()},
		{Op: "+", Text: "automatic updates: " + want.String()},
	}
	if !want.off() {
		diff = append(diff, core.DiffLine{Op: " ", Text: "an automatic update pulls the instance's image and recreates its container, " +
			"which restarts the database and drops its connections"})
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%s\x00%s\x00%s\x00%s", in.Name, now.Start, now.End, want.Start, want.End))
	return core.PlanOutcome{Diff: diff, StateHash: hex.EncodeToString(sum[:])}, nil
}

func (h autoUpdateHandler) Apply(ctx context.Context, env core.Env, in AutoUpdateInput) (AutoUpdate, error) {
	_, now, want, err := h.check(ctx, env, in)
	if err != nil {
		return AutoUpdate{}, err
	}
	after := windowDoc(&want)
	seq, err := env.Effects.Intend(ctx, core.Effect{
		Kind: core.EffectModify, Resource: windowEffectPrefix + in.Name, Local: true, InverseLocal: true, Before: windowDoc(&now), After: &after,
	}, nil)
	if err != nil {
		return AutoUpdate{}, err
	}
	if err := storeWindow(ctx, env, in.Name, want); err != nil {
		return AutoUpdate{}, err
	}
	if err := env.Effects.Made(ctx, seq, windowEffectPrefix+in.Name, after); err != nil {
		return AutoUpdate{}, err
	}
	return AutoUpdate{Name: in.Name, Start: want.Start, End: want.End}, nil
}

func (h autoUpdateHandler) Verify(ctx context.Context, env core.Env, in AutoUpdateInput, _ AutoUpdate) error {
	w, err := loadWindow(ctx, env.DB.Read(), in.Name)
	if err != nil {
		return err
	}
	if want := (window{Start: in.Start, End: in.End}); w == nil || *w != want {
		return fmt.Errorf("databases: the update window of %s is %v, want %v", in.Name, w, want)
	}
	return nil
}

func (h autoUpdateHandler) Observe(ctx context.Context, env core.Env, e core.Effect) (core.Observation, error) {
	w, err := loadWindow(ctx, env.DB.Read(), strings.TrimPrefix(e.Resource, windowEffectPrefix))
	if err != nil {
		return core.Observation{}, err
	}
	return core.Observation{Current: windowDoc(w), Resource: e.Resource, Matches: 1, Exclusive: true}, nil
}

// Inverse writes the window the instance had before.
func (h autoUpdateHandler) Inverse(ctx context.Context, env core.Env, e core.Effect) (core.InverseResult, error) {
	name := strings.TrimPrefix(e.Resource, windowEffectPrefix)
	to := e.Before
	if e.UndoTo != nil {
		to = *e.UndoTo
	}
	var w *window
	if err := json.Unmarshal(to.State, &w); err != nil {
		return core.InverseResult{}, core.Definite(fmt.Errorf("databases: the recorded update window of %s cannot be read: %w", name, err))
	}
	if w == nil {
		return core.InverseResult{}, core.Definite(fmt.Errorf("databases: the effect of instance %s records no update window", name))
	}
	cur, err := loadWindow(ctx, env.DB.Read(), name)
	if err != nil {
		return core.InverseResult{}, core.Definite(err)
	}
	if cur == nil {
		return core.InverseResult{}, refuse(errcode.NotFound, "no database instance %s", name)
	}
	return core.InverseResult{}, storeWindow(ctx, env, name, *w)
}
