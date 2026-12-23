package docker

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/docker/autoupdate"
	"github.com/darkraise/darkpanel/internal/modules/docker/update"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

const (
	// updateEffectPrefix starts the resource of a project's image effect.
	updateEffectPrefix = ID + ".update:"
	// composeHealthWait is how long an update waits for the containers, as
	// a stack deploy does by default.
	composeHealthWait     = 3 * time.Minute
	composeRollbackBudget = 5 * time.Minute

	configHashLabel = "com.docker.compose.config-hash"
	serviceLabel    = "com.docker.compose.service"
	oneOffLabel     = "com.docker.compose.oneoff"
)

// ComposeUpdateInput names the project to update.
type ComposeUpdateInput struct {
	Project    string `json:"project" jsonschema:"pattern=^[a-z0-9][a-z0-9_-]*$" jsonschema_description:"A recorded Compose project."`
	AutoDigest string `json:"autoDigest,omitempty" jsonschema_description:"Set by an automatic update: the registry digests it updates to, recorded with its attempt."`
}

// ComposeUpdated is the output of docker.compose.update.
type ComposeUpdated struct {
	Project string   `json:"project"`
	Changed []string `json:"changed" jsonschema_description:"The services that run another image now."`
}

func (k dk) composeUpdate() core.ActionDef {
	return core.DefineTask[ComposeUpdateInput, ComposeUpdated](core.ActionSpec{
		Name: ID + ".compose.update", Version: 1, Class: core.ClassCompensable, Side: core.SideAgent,
		Summary: "Pull the images of a Compose project and recreate the containers whose image changed; when they do not run " +
			"healthy, the images they ran are put back.",
		LockKeys: []string{lockKey}, LockKeysFor: composeLockKeys, LockKeyPrefixes: []string{composeKeyPrefix},
		MinScope: core.ScopeOperate, ApplyTimeout: 30 * time.Minute,
	}, composeUpdateHandler{k: k})
}

// composeUpdateHandler runs the shared update routine on a recorded
// project. Its one effect is the image of each service.
type composeUpdateHandler struct{ k dk }

func imageDoc(r update.Record) core.StateDoc {
	if r.Services == nil {
		r.Services = map[string]update.Image{}
	}
	b, _ := json.Marshal(r)
	return core.StateDoc{State: b}
}

func updateProject(r composeRun) update.Project {
	p := r.Project
	return update.Project{Name: p.Name, Dir: p.Directory, Files: p.Files, EnvFiles: p.EnvFiles, Profiles: r.Profiles}
}

func (k dk) updateDeps(env core.Env) update.Deps {
	return update.Deps{Exec: env.Exec, Docker: k.d.docker, Lstat: k.d.lstat, ReadFile: k.d.readFile}
}

// prepareUpdate runs every check of a Compose run on project, with its
// stored profiles, then refuses a project whose configuration changed. It
// returns the project's containers and its services, sorted.
func (k dk) prepareUpdate(ctx context.Context, env core.Env, project string) (composeRun, []dockerapi.ContainerJSON, []string, error) {
	r, err := k.prepareCompose(ctx, env, ComposeInput{Project: project})
	if err != nil {
		return composeRun{}, nil, nil, err
	}
	cs, err := k.composeContainersOf(ctx, project)
	if err != nil {
		return composeRun{}, nil, nil, err
	}
	services, err := k.checkConfigHash(ctx, env, r, cs)
	if err != nil {
		return composeRun{}, nil, nil, err
	}
	return r, cs, services, nil
}

// checkConfigHash refuses a project whose containers do not run what its
// recorded files declare now, and answers its services, sorted. A container of
// a service the files no longer declare, a service without a container, or one
// whose container runs another configuration answers
// docker.compose_config_changed: up would apply configuration nobody reviewed
// with docker.compose.up.
func (k dk) checkConfigHash(ctx context.Context, env core.Env, r composeRun, cs []dockerapi.ContainerJSON) ([]string, error) {
	stale, err := staleServices(ctx, env, r, cs)
	if err != nil {
		return nil, err
	}
	changed := func(format string, a ...any) error {
		return refuse(errcode.DockerComposeConfigChanged, "%s; apply the configuration of project %s with docker.compose.up first, so an "+
			"update never applies configuration nobody reviewed", fmt.Sprintf(format, a...), r.Project.Name)
	}
	seen := map[string]bool{}
	for _, c := range cs {
		labels := c.Config.Labels
		if labels[oneOffLabel] == "True" {
			continue
		}
		service := labels[serviceLabel]
		if _, ok := stale[service]; !ok {
			return nil, changed("container %s belongs to service %s, which the project's files no longer declare", containerName(c), service)
		}
		seen[service] = true
	}
	services := slices.Sorted(maps.Keys(stale))
	for _, s := range services {
		if !seen[s] {
			return nil, changed("service %s has no container", s)
		}
	}
	for _, s := range services {
		if stale[s] {
			return nil, changed("service %s runs a configuration other than the one the project's files declare now", s)
		}
	}
	return services, nil
}

// staleServices has each service the recorded files of r declare now, and
// whether one of its containers cs, sorted by name, runs another configuration:
// the hash Compose wrote on it is another one.
func staleServices(ctx context.Context, env core.Env, r composeRun, cs []dockerapi.ContainerJSON) (map[string]bool, error) {
	declared, err := composeHashes(ctx, env, r.Project, r.Profiles, nil)
	if err != nil {
		return nil, err
	}
	ids, labels := map[string]string{}, map[string][]string{}
	for _, c := range cs {
		l := c.Config.Labels
		if service := l[serviceLabel]; l[oneOffLabel] != "True" {
			ids[service] = cmp.Or(ids[service], c.ID)
			labels[service] = append(labels[service], l[configHashLabel])
		}
	}
	stale, differ := make(map[string]bool, len(declared)), false
	for s, hash := range declared {
		stale[s] = slices.ContainsFunc(labels[s], func(l string) bool { return l != hash })
		differ = differ || stale[s]
	}
	if !differ {
		return stale, nil
	}
	// Compose labels a container by the values its env files held and by the
	// container whose network or volumes it uses, and config --hash takes both
	// by the name in the files.
	made, err := asMade(r.Resolved, ids)
	if err != nil {
		return nil, err
	}
	hashes, err := composeHashes(ctx, env, r.Project, r.Profiles, made)
	if err != nil {
		return nil, err
	}
	for s, hash := range declared {
		stale[s] = slices.ContainsFunc(labels[s], func(l string) bool { return l == "" || l != hash && l != hashes[s] })
	}
	return stale, nil
}

// asMade is the resolved configuration as Compose makes containers from it: the
// ID that ids has for a service stands in its place wherever another service
// uses its network, processes, IPC or volumes.
func asMade(resolved []byte, ids map[string]string) ([]byte, error) {
	var cfg map[string]any
	dec := json.NewDecoder(bytes.NewReader(resolved))
	dec.UseNumber()
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("docker: read the resolved configuration: %w", err)
	}
	services, _ := cfg["services"].(map[string]any)
	var from []string
	for _, v := range services {
		s, _ := v.(map[string]any)
		for _, key := range []string{"network_mode", "pid", "ipc"} {
			mode, _ := s[key].(string)
			if name, ok := strings.CutPrefix(mode, "service:"); ok && ids[name] != "" {
				s[key] = "container:" + ids[name]
			}
		}
		volumes, _ := s["volumes_from"].([]any)
		for i, v := range volumes {
			ref, _ := v.(string)
			name, rest, _ := strings.Cut(ref, ":")
			id := ids[name]
			if name == "container" {
				id, _, _ = strings.Cut(rest, ":")
			}
			if id != "" {
				volumes[i], from = id, append(from, id)
			}
		}
	}
	// Compose reads a bare name in volumes_from as a service, which has to be
	// there.
	for _, id := range from {
		if _, ok := services[id]; !ok {
			services[id] = map[string]any{"image": "scratch"}
		}
	}
	return json.Marshal(cfg)
}

// composeHashes is what `config --hash *` computes for each service from the
// files of p, or from resolved in their place. It holds the values of env
// files, so Compose reads it from its stdin and it is written nowhere.
func composeHashes(ctx context.Context, env core.Env, p projectRow, profiles []string, resolved []byte) (map[string]string, error) {
	if resolved != nil {
		p.Files = []string{"/dev/stdin"}
	}
	args := composeArgs(p, profiles, "config", "--hash", "*")
	res, err := env.Exec.Run(ctx, core.Cmd{Path: composeDockerPath, Args: args, Stdin: resolved})
	if err != nil {
		return nil, fmt.Errorf("docker: run compose config --hash: %w", err)
	}
	if res.ExitCode != 0 && resolved == nil {
		return nil, composeUnavailable("%s", composeFailureDetail("config", args, res.ExitCode))
	}
	unreadable := composeUnavailable("the configuration hashes of project %s could not be read", p.Name)
	if res.ExitCode != 0 {
		return nil, unreadable
	}
	hashes := map[string]string{}
	for line := range strings.Lines(string(res.Stdout)) {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		service, hash, ok := strings.Cut(line, " ")
		if !ok || service == "" || strings.TrimSpace(hash) == "" {
			return nil, unreadable
		}
		hashes[service] = strings.TrimSpace(hash)
	}
	return hashes, nil
}

// Plan names the services whose images are pulled. An automatic update's
// refusal is recorded as its attempt, except a busy one, which the service
// tries again, and a plan whose caller went away, which refused nothing.
func (h composeUpdateHandler) Plan(ctx context.Context, env core.Env, in ComposeUpdateInput) (core.PlanOutcome, error) {
	out, err := h.plan(ctx, env, in)
	if err != nil {
		if code := errcode.From(err).Code; env.Principal.Actor == core.ActorAutoUpdate && ctx.Err() == nil && code != errcode.ChangeBusy {
			recordComposeAttempt(ctx, env, in, autoupdate.Refused, code, "")
		}
	}
	return out, err
}

func (h composeUpdateHandler) plan(ctx context.Context, env core.Env, in ComposeUpdateInput) (core.PlanOutcome, error) {
	if env.Principal.Actor == core.ActorAutoUpdate {
		if err := updateFree(ctx, env, in.Project); err != nil {
			return core.PlanOutcome{}, err
		}
	}
	r, cs, services, err := h.k.prepareUpdate(ctx, env, in.Project)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	// The containers run the configuration the files declare, or
	// prepareUpdate had refused, so their references are the ones pulled.
	images := map[string]string{}
	for _, c := range cs {
		if c.Config.Labels[oneOffLabel] != "True" {
			images[c.Config.Labels[serviceLabel]] = c.Config.Image
		}
	}
	diff := planCompose(r, "pull, then up -d --no-build")
	for _, s := range services {
		diff = append(diff, core.DiffLine{Op: "+", Text: "service " + s + ": " + images[s] + " is pulled, and its container recreated when the image changed"})
	}
	diff = append(diff,
		core.DiffLine{Op: " ", Text: "a recreated container loses its writable layer"},
		core.DiffLine{Op: " ", Text: fmt.Sprintf("when the containers do not run healthy within %s, the images they ran are tagged again "+
			"and up runs again", composeHealthWait)},
		core.DiffLine{Op: " ", Text: "the undo restores the images, not data the new version wrote"},
	)
	return core.PlanOutcome{Diff: diff, StateHash: composeStateHash(r, cs)}, nil
}

// updateFree refuses an automatic update of project name as busy while a lock
// it needs is held. The updates of a host's projects all take one lock, so of
// those due at once each but the first would be planned and then refused at
// its apply, and the controller counts a plan that passed.
func updateFree(ctx context.Context, env core.Env, name string) error {
	held, err := heldLocks(ctx, env.DB)
	if err != nil {
		return core.Definite(err)
	}
	if slices.ContainsFunc(updateLocks(ownerDocker, name), func(key string) bool { return held[key] }) {
		return refuse(errcode.ChangeBusy, "another change or a backup holds project %s or Docker on this host; the automatic update waits", name)
	}
	return nil
}

// Task records the images, pulls, runs up and waits. A failure after the
// record puts the recorded images back here, before the error is returned.
// An automatic update records its attempt before it starts, so that one cut
// off is not tried again for the same digests, and again at its end.
func (h composeUpdateHandler) Task(ctx context.Context, env core.Env, in ComposeUpdateInput) (ComposeUpdated, error) {
	automatic := env.Principal.Actor == core.ActorAutoUpdate
	if automatic {
		recordComposeAttempt(ctx, env, in, autoupdate.Started, "", env.ChangeID)
	}
	out, err := h.task(ctx, env, in)
	if automatic {
		if err != nil {
			recordComposeAttempt(ctx, env, in, autoupdate.Failed, errcode.From(err).Code, env.ChangeID)
		} else {
			recordComposeAttempt(ctx, env, in, autoupdate.Succeeded, "", env.ChangeID)
		}
	}
	return out, err
}

// recordComposeAttempt records an automatic update of the project in its
// own write; a failed record is logged and never changes the outcome.
func recordComposeAttempt(ctx context.Context, env core.Env, in ComposeUpdateInput, result string, code errcode.Code, changeID string) {
	a := autoupdate.Attempt{Project: in.Project, Digest: in.AutoDigest, ChangeID: changeID, Result: result,
		Code: string(code), At: autoupdate.Stamp(env.Clock.Now())}
	if err := autoupdate.RecordAttempt(context.WithoutCancel(ctx), env.DB, a); err != nil {
		env.Log.Error("docker: record an automatic update", "project", in.Project, "error", err)
	}
}

func (h composeUpdateHandler) task(ctx context.Context, env core.Env, in ComposeUpdateInput) (ComposeUpdated, error) {
	r, _, _, err := h.k.prepareUpdate(ctx, env, in.Project)
	if err != nil {
		return ComposeUpdated{}, core.Definite(err)
	}
	if err := env.Files.WriteManaged(ctx, "docker", dockerConfigDir, "config.json", []byte("{}\n"), 0o600, 0, 0); err != nil {
		return ComposeUpdated{}, core.Definite(fmt.Errorf("docker: write %s/config.json: %w", dockerConfigDir, err))
	}
	d, p := h.k.updateDeps(env), updateProject(r)
	rec, err := update.Capture(ctx, d, p)
	if err != nil {
		return ComposeUpdated{}, core.Definite(err)
	}
	resource := updateEffectPrefix + p.Name
	seq, err := env.Effects.Intend(ctx, core.Effect{
		Kind: core.EffectModify, Resource: resource, Local: true, InverseLocal: true, Before: imageDoc(rec),
	}, nil)
	if err != nil {
		return ComposeUpdated{}, err
	}
	if err := update.PullUp(ctx, d, p, composeHealthWait); err != nil {
		return ComposeUpdated{}, h.failed(ctx, env, p, seq, rec, err)
	}
	now, err := update.Capture(ctx, d, p)
	if err != nil {
		return ComposeUpdated{}, err
	}
	if err := env.Effects.Made(ctx, seq, resource, imageDoc(now)); err != nil {
		return ComposeUpdated{}, err
	}
	if err := env.DB.Write(ctx, func(tx *sql.Tx) error {
		return setProjectRun(ctx, tx, p.Name, r.Profiles, r.Hash, env.Clock.Now())
	}); err != nil {
		return ComposeUpdated{}, fmt.Errorf("docker: record the update of %s: %w", p.Name, err)
	}
	changed := []string{}
	for _, s := range slices.Sorted(maps.Keys(now.Services)) {
		if now.Services[s].ID != rec.Services[s].ID {
			changed = append(changed, s)
		}
	}
	return ComposeUpdated{Project: p.Name, Changed: changed}, nil
}

// composeUpdateDetail is err as the operator reads it: its code and
// client-safe detail, or for an error without one what happened.
func composeUpdateDetail(project string, err error) (errcode.Code, string) {
	switch e := errcode.From(err); {
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return errcode.Unavailable, "the update of project " + project + " did not finish before its deadline"
	case e.Code == errcode.Internal:
		return errcode.Unavailable, "the update of project " + project + " failed"
	default:
		return e.Code, e.Detail
	}
}

// putBack tags the images of rec again, runs up and waits.
func (h composeUpdateHandler) putBack(ctx context.Context, env core.Env, p update.Project, rec update.Record) error {
	d := h.k.updateDeps(env)
	if err := update.Rollback(ctx, d, p, rec); err != nil {
		return err
	}
	return update.WaitHealthy(ctx, d.Docker, p.Name, composeHealthWait)
}

// failed puts the recorded images back after a failed pull, up or wait,
// and returns the task's error, built from the causes' codes and details
// and never wrapping them: the update changed the host.
func (h composeUpdateHandler) failed(ctx context.Context, env core.Env, p update.Project, seq int, rec update.Record, cause error) error {
	code, detail := composeUpdateDetail(p.Name, cause)
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), composeHealthWait+composeRollbackBudget)
	defer cancel()
	if rerr := h.putBack(rctx, env, p, rec); rerr != nil {
		_, why := composeUpdateDetail(p.Name, rerr)
		env.Log.Error("docker: an update failed and putting its images back failed", "project", p.Name, "update", cause, "rollback", rerr)
		return errcode.New(code, detail+"; putting the images back failed too: "+why+"; undo this change, or check the project on the host")
	}
	env.Log.Warn("docker: an update failed and was rolled back", "project", p.Name, "update", cause)
	if err := env.Effects.Skipped(rctx, seq); err != nil {
		return fmt.Errorf("docker: journal the rolled back update of %s: %w", p.Name, err)
	}
	return errcode.New(code, detail+"; the images the services ran were put back")
}

// Verify checks that the project's containers run healthy. A failure fails
// the attempt of an automatic update too, unless the engine is closing: it
// runs Verify again at its next start.
func (h composeUpdateHandler) Verify(ctx context.Context, env core.Env, in ComposeUpdateInput, _ ComposeUpdated) error {
	err := update.WaitHealthy(ctx, h.k.d.docker, in.Project, 0)
	if err != nil && !errors.Is(ctx.Err(), context.Canceled) {
		code, at := string(errcode.From(err).Code), autoupdate.Stamp(env.Clock.Now())
		if err := autoupdate.FailAttempt(context.WithoutCancel(ctx), env.DB, in.Project, env.ChangeID, code, at); err != nil {
			env.Log.Error("docker: record a failed automatic update", "project", in.Project, "error", err)
		}
	}
	return err
}

func updatedProject(e core.Effect) (string, error) {
	name, ok := strings.CutPrefix(e.Resource, updateEffectPrefix)
	if !ok || !composeProjectPattern.MatchString(name) {
		return "", fmt.Errorf("docker: %q is not a project's update", e.Resource)
	}
	return name, nil
}

func (h composeUpdateHandler) Observe(ctx context.Context, env core.Env, e core.Effect) (core.Observation, error) {
	name, err := updatedProject(e)
	if err != nil {
		return core.Observation{}, err
	}
	rec, err := update.Capture(ctx, h.k.updateDeps(env), update.Project{Name: name})
	if err != nil {
		return core.Observation{}, err
	}
	return core.Observation{Current: imageDoc(rec), Resource: e.Resource, Matches: 1, Exclusive: true}, nil
}

// undoRefusal returns the project and the record an undo of e puts back,
// or the refusal: the checks of an update, and docker.image_gone when a
// recorded image was pruned. It only reads, so its refusals are Definite.
func (h composeUpdateHandler) undoRefusal(ctx context.Context, env core.Env, e core.Effect) (composeRun, update.Record, error) {
	name, err := updatedProject(e)
	if err != nil {
		return composeRun{}, update.Record{}, core.Definite(err)
	}
	to := e.Before
	if e.UndoTo != nil {
		to = *e.UndoTo
	}
	var rec update.Record
	if err := json.Unmarshal(to.State, &rec); err != nil || len(rec.Services) == 0 {
		return composeRun{}, update.Record{}, core.Definite(fmt.Errorf("docker: the recorded images of project %s cannot be read", name))
	}
	r, _, _, err := h.k.prepareUpdate(ctx, env, name)
	if err != nil {
		return composeRun{}, update.Record{}, core.Definite(err)
	}
	if err := update.CheckRollback(ctx, h.k.updateDeps(env), updateProject(r), rec); err != nil {
		return composeRun{}, update.Record{}, err
	}
	return r, rec, nil
}

// UndoCheck refuses an undo the Inverse would refuse, before the engine
// claims it.
func (h composeUpdateHandler) UndoCheck(ctx context.Context, env core.Env, effects []core.Effect) error {
	for _, e := range effects {
		if !strings.HasPrefix(e.Resource, updateEffectPrefix) || e.State == core.EffectSkipped || e.State == core.EffectUndone {
			continue
		}
		if _, _, err := h.undoRefusal(ctx, env, e); err != nil {
			return err
		}
	}
	return nil
}

// Inverse tags the recorded images again, runs up and waits, after the
// checks of UndoCheck again.
func (h composeUpdateHandler) Inverse(ctx context.Context, env core.Env, e core.Effect) (core.InverseResult, error) {
	r, rec, err := h.undoRefusal(ctx, env, e)
	if err != nil {
		return core.InverseResult{}, err
	}
	if err := env.Files.WriteManaged(ctx, "docker", dockerConfigDir, "config.json", []byte("{}\n"), 0o600, 0, 0); err != nil {
		return core.InverseResult{}, core.Definite(fmt.Errorf("docker: write %s/config.json: %w", dockerConfigDir, err))
	}
	return core.InverseResult{}, h.putBack(ctx, env, updateProject(r), rec)
}
