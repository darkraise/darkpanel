package docker

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	"github.com/darkraise/darkpanel/internal/modules/docker/compose"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine"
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
	dependsLabel    = "com.docker.compose.depends_on"
)

// ComposeUpdateInput names the project to update.
type ComposeUpdateInput struct {
	Project    string `json:"project" jsonschema:"pattern=^[a-z0-9][a-z0-9_-]*$" jsonschema_description:"A recorded Compose project."`
	AutoDigest string `json:"autoDigest,omitempty" jsonschema_description:"Set by an automatic update: the registry digests it updates to, recorded with its attempt."`
}

// ComposeUpdated is the output of docker.compose.update.
type ComposeUpdated struct {
	Project  string   `json:"project"`
	Services []string `json:"services" jsonschema_description:"The services the update acted on: those that ran, and the jobs whose end one of them waits for."`
	Changed  []string `json:"changed" jsonschema_description:"The services that run another image now."`
}

func (k dk) composeUpdate() core.ActionDef {
	return core.DefineTask[ComposeUpdateInput, ComposeUpdated](core.ActionSpec{
		Name: ID + ".compose.update", Version: 1, Class: core.ClassCompensable, Side: core.SideAgent,
		Summary: "Pull the images of the services of a Compose project that run and recreate the containers whose image changed; when " +
			"they do not run healthy, the images they ran are put back.",
		LockKeys: []string{lockKey}, LockKeysFor: composeLockKeys, LockKeyPrefixes: []string{composeKeyPrefix},
		MinScope: core.ScopeOperate, ApplyTimeout: 30 * time.Minute,
	}, composeUpdateHandler{k: k})
}

// composeUpdateHandler runs the shared update routine on a recorded
// project. Its one effect is the image of each service.
type composeUpdateHandler struct{ k dk }

// updateState is the state of the services that were updated: the image of each,
// and those with a container that ran before and does not now, which an update
// that was cut off leaves.
type updateState struct {
	update.Record
	Stopped []string `json:"stopped,omitempty"`
}

func (s updateState) doc() core.StateDoc {
	b, _ := json.Marshal(s)
	return core.StateDoc{State: b}
}

// updateVersion is what an update records beside the images before it starts:
// what the project's files declared then, as one hash, and how many containers
// of each service ran.
type updateVersion struct {
	Declared string         `json:"declared"`
	Running  map[string]int `json:"running"`
}

func (k dk) updateDeps(env core.Env) update.Deps {
	return update.Deps{Exec: env.Exec, Docker: k.d.docker, Registries: k.signIns(env), Lstat: k.d.lstat, ReadFile: k.d.readFile,
		LogTail: func(ctx context.Context, id string, lines int) ([]byte, error) { return k.logTail(ctx, env, id, lines) }}
}

// updateRun is a checked project with the services that an update, or its undo,
// acts on, sorted, what an update does about their images, and the containers of
// the whole project, sorted by name.
type updateRun struct {
	composeRun
	Services   []string
	Images     update.Images
	Containers []dockerapi.ContainerJSON
}

func (r composeRun) project() update.Project {
	p := r.Project
	return update.Project{Name: p.Name, Dir: p.Directory, Files: p.Files, EnvFiles: p.EnvFiles, Profiles: r.Profiles}
}

func (r updateRun) project() update.Project {
	p := r.composeRun.project()
	p.Services = r.Services
	return p
}

// running is how many containers of each service in cs run.
func running(cs []dockerapi.ContainerJSON) map[string]int {
	n := map[string]int{}
	for _, c := range cs {
		if s := serviceOf(c.Config.Labels); s != "" && c.State.Running {
			n[s]++
		}
	}
	return n
}

// declared is one hash of all that the project's files declare.
func (r composeRun) declared() string {
	sum := sha256.Sum256(append([]byte(r.Hash+"\n"), r.Resolved...))
	return hex.EncodeToString(sum[:])
}

func (k dk) prepareRun(ctx context.Context, env core.Env, project string) (updateRun, error) {
	r, err := k.prepareCompose(ctx, env, ComposeInput{Project: project}, true)
	if err != nil {
		return updateRun{}, err
	}
	cs, err := k.composeContainersOf(ctx, project)
	return updateRun{composeRun: r, Containers: cs}, err
}

// prepareUpdate runs every check of a Compose run on project, with its stored
// profiles, and picks the services to update. An update is another image for
// what runs: an up that changed more would apply configuration nobody reviewed
// with docker.compose.up, and one of another service would start it.
func (k dk) prepareUpdate(ctx context.Context, env core.Env, project string) (updateRun, error) {
	r, err := k.prepareRun(ctx, env, project)
	if err != nil {
		return updateRun{}, err
	}
	var cs []serviceContainer
	for _, c := range r.Containers {
		if _, ok := r.Config.Services[serviceOf(c.Config.Labels)]; ok {
			cs = append(cs, serviceContainer{c.Config.Labels, c.State.Running && !c.State.Paused})
		}
	}
	acts := updatedServices(cs)
	for _, s := range slices.Sorted(maps.Keys(r.Config.Services)) {
		if acts[s] {
			r.Services = append(r.Services, s)
		}
	}
	if len(r.Services) == 0 {
		return updateRun{}, composeUnavailable("no service of project %s runs, and an update leaves those that do not as they are; start the project with docker.compose.up first", project)
	}
	if err := k.checkServices(ctx, env, r, "run docker.compose.up on project "+project+" first, whose plan names what it changes: an update changes images alone"); err != nil {
		return updateRun{}, err
	}
	if r.Images, err = update.ImagesOf(ctx, k.d.docker, r.Resolved, r.Services...); err != nil {
		return updateRun{}, core.Definite(err)
	}
	if len(r.Images.Keep) == len(r.Services) {
		var why []string
		for _, s := range r.Services {
			why = append(why, "service "+s+": "+r.Images.Keep[s])
		}
		return updateRun{}, composeUnavailable("an update would pull no image of project %s, because of %s", project, strings.Join(why, "; "))
	}
	return r, nil
}

// joined is the one of services whose container the container c, of a service
// that is not among them, uses the network, processes or IPC of, "" when there
// is none. When Docker has it by the ID, c does not run again once that one is
// recreated.
func (r updateRun) joined(c dockerapi.ContainerJSON) string {
	for _, o := range r.Containers {
		if s := serviceOf(o.Config.Labels); slices.Contains(r.Services, s) &&
			slices.Contains([]string{c.HostConfig.NetworkMode, c.HostConfig.PidMode, c.HostConfig.IpcMode}, "container:"+o.ID) {
			return s
		}
	}
	return ""
}

// checkServices refuses a run of r's services when an up would change more of
// them than their images, or start one without another that it needs. instead
// says what to do about it.
func (k dk) checkServices(ctx context.Context, env core.Env, r updateRun, instead string) error {
	refused := func(format string, a ...any) error {
		return refuse(errcode.DockerComposeConfigChanged, "%s; %s", fmt.Sprintf(format, a...), instead)
	}
	for _, s := range r.Services {
		declared, ok := r.Config.Services[s]
		if !ok {
			return refused("the project's files declare no service %s with its profiles", s)
		}
		cs := containersOf(r.Containers, s)
		if len(cs) == 0 {
			return refused("service %s has no container", s)
		}
		needs := slices.Clone(declared.Shares)
		for _, c := range cs {
			needs = append(needs, waitsFor(c.Config.Labels, waitHealthy)...)
		}
		for _, n := range needs {
			if other, ok := r.Config.Services[n]; ok && other.Containers() > 0 && !slices.Contains(r.Services, n) {
				return refused("service %s does not run, and service %s needs it", n, s)
			}
		}
	}
	stale, err := staleServices(ctx, env, r.composeRun, r.Containers)
	if err != nil {
		return err
	}
	for _, s := range r.Services {
		if stale[s] && slices.Contains(r.Config.Services[s].Keys, "use_api_socket") {
			return composeUnavailable("service %s has use_api_socket, for which Compose gives a container more than the project's files say, so nothing "+
				"tells whether it runs what they declare; %s", s, byHand(r.composeRun))
		}
		if stale[s] {
			return refused("service %s runs a configuration other than the one the project's files declare now", s)
		}
		if given := r.Config.GivenByValue(s); given != "" && k.includes(r.Project) {
			return composeUnavailable("service %s is given %s by its value, and the project's files include others, which Darkpanel does not compare, so nothing "+
				"tells whether the value is still the same; %s", s, given, byHand(r.composeRun))
		}
		cs := containersOf(r.Containers, s)
		differs, err := k.drift(ctx, r.composeRun, s, cs)
		if err != nil {
			return err
		}
		if len(differs) > 0 {
			return refused("%s", differs[0])
		}
		// Docker keeps nothing of a value that a container was given.
		if given := r.Config.GivenByValue(s); given != "" && r.Project.RunHash != r.Hash {
			return refused("service %s is given %s by the project's files, and Darkpanel has no record of running them as they are now", s, given)
		}
		// The record has one image of each service to put back.
		images := map[string]bool{}
		for _, c := range cs {
			if c.State.Running {
				images[c.Image] = true
			}
		}
		if len(images) > 1 {
			return refused("service %s runs two images", s)
		}
	}
	return nil
}

// byHand says how to update the project of r without Darkpanel.
func byHand(r composeRun) string {
	p := r.project()
	return "to update it all the same, run this on the host: " + update.HostCommand(p.Args("pull")) + " && " + update.HostCommand(p.Args("up", "-d"))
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
		if service := serviceOf(l); service != "" {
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

// asMade is what Compose hashes of the services when it makes their containers
// and not in config --hash, as an override of their files: the environment with
// the values of env files, and the ID that ids has for a service in its place
// wherever another one uses its network, processes, IPC or volumes.
func asMade(resolved []byte, ids map[string]string) ([]byte, error) {
	var cfg struct {
		Services map[string]map[string]any `json:"services"`
	}
	dec := json.NewDecoder(bytes.NewReader(resolved))
	dec.UseNumber()
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("docker: read the resolved configuration: %w", err)
	}
	quote := func(v any) string {
		b, _ := json.Marshal(v)
		return string(b)
	}
	var services, from []string
	for name, s := range cfg.Services {
		environment := s["environment"]
		if environment == nil {
			environment = map[string]any{}
		}
		over := []string{`"env_file": !reset []`, `"environment": ` + quote(environment)}
		for _, key := range []string{"network_mode", "pid", "ipc"} {
			mode, _ := s[key].(string)
			if owner, ok := strings.CutPrefix(mode, "service:"); ok && ids[owner] != "" {
				over = append(over, quote(key)+": "+quote("container:"+ids[owner]))
			}
		}
		if volumes, _ := s["volumes_from"].([]any); len(volumes) > 0 {
			for i, v := range volumes {
				ref, _ := v.(string)
				owner, rest, _ := strings.Cut(ref, ":")
				id := ids[owner]
				if owner == "container" {
					id, _, _ = strings.Cut(rest, ":")
				}
				if id != "" {
					volumes[i], from = id, append(from, id)
				}
			}
			over = append(over, `"volumes_from": !override `+quote(volumes))
		}
		services = append(services, quote(name)+": {"+strings.Join(over, ", ")+"}")
	}
	// Compose reads a bare name in volumes_from as a service, which has to be
	// there.
	slices.Sort(from)
	for _, id := range slices.Compact(from) {
		if _, ok := cfg.Services[id]; !ok {
			services = append(services, quote(id)+`: {"image": "scratch"}`)
		}
	}
	return []byte(`{"services": {` + strings.Join(services, ", ") + `}}`), nil
}

// composeHashes is what `config --hash *` computes for each service from the
// files of p and an override of them, if any. It holds the values of env files,
// so Compose reads it from its stdin and it is written nowhere.
func composeHashes(ctx context.Context, env core.Env, p projectRow, profiles []string, override []byte) (map[string]string, error) {
	if override != nil {
		p.Files = append(slices.Clone(p.Files), "/dev/stdin")
	}
	args := composeArgs(p, profiles, "config", "--hash", "*")
	res, err := env.Exec.Run(ctx, core.Cmd{Path: composeDockerPath, Args: args, Stdin: override})
	if err != nil {
		return nil, fmt.Errorf("docker: run compose config --hash: %w", err)
	}
	if res.ExitCode != 0 && override == nil {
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
	r, err := h.k.prepareUpdate(ctx, env, in.Project)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	updated := slices.DeleteFunc(slices.Clone(r.Containers), func(c dockerapi.ContainerJSON) bool {
		return !slices.Contains(r.Services, serviceOf(c.Config.Labels))
	})
	users, err := h.k.networkUsers(ctx, updated...)
	if err != nil {
		return core.PlanOutcome{}, core.Definite(err)
	}
	lost, err := update.CutOff(ctx, h.k.d.docker, r.Resolved, updated, func(string) bool { return false })
	if err != nil {
		return core.PlanOutcome{}, core.Definite(err)
	}
	diff := planKept(r.composeRun, "pull, then up -d --no-build of "+strings.Join(r.Services, ", "), "an update")
	for _, s := range r.Services {
		// The containers run the configuration the files declare, or
		// prepareUpdate had refused, so their reference is the one pulled.
		cs := containersOf(r.Containers, s)
		diff = append(diff, core.DiffLine{Op: "+", Text: "service " + s + ": " + cs[0].Config.Image + " " + r.Images.Says(s)})
		diff = append(diff, startLines(cs)...)
	}
	for _, s := range slices.Sorted(maps.Keys(r.Config.Services)) {
		if !slices.Contains(r.Services, s) {
			diff = append(diff, core.DiffLine{Op: " ", Text: "service " + s + " does not run and stays as it is"})
		}
	}
	for _, c := range r.Containers {
		s := serviceOf(c.Config.Labels)
		if s == "" || slices.Contains(r.Services, s) {
			continue
		}
		if _, ok := r.Config.Services[s]; !ok {
			diff = append(diff, core.DiffLine{Op: " ", Text: staysLine(c)})
		}
		if other := r.joined(c); other != "" {
			diff = append(diff, core.DiffLine{Op: "-", Text: "container " + containerName(c) + " uses the network, processes or IPC of service " + other +
				": once that one is recreated, it does not work again until it is made anew too, as docker.compose.up does"})
		}
	}
	for _, s := range r.Services {
		if len(containersOf(lost, s)) > 0 {
			diff = append(diff, core.DiffLine{Op: "+", Text: "service " + s + becauseGone})
		}
	}
	given, err := compose.GivenOf(r.Resolved)
	if err != nil {
		return core.PlanOutcome{}, core.Definite(err)
	}
	for _, s := range r.Services {
		lost, err := h.k.lostNetworks(ctx, s, given[s], containersOf(r.Containers, s))
		if err != nil {
			return core.PlanOutcome{}, err
		}
		for _, l := range lost {
			l.Text = "when its container is made anew, " + l.Text
			diff = append(diff, l)
		}
	}
	fates := map[string]fate{}
	for _, c := range updated {
		fates[c.ID] = remade
	}
	users = slices.DeleteFunc(users, func(c dockerapi.ContainerJSON) bool {
		return r.joined(c) != "" && len(notIn(r.Containers, []dockerapi.ContainerJSON{c})) == 0
	})
	cut, _, err := h.k.mayReconnect(ctx, updated, users, fates)
	if env.Principal.Actor == core.ActorAutoUpdate && errcode.From(err).Code == errcode.BackupsBusy {
		return core.PlanOutcome{}, refuse(errcode.ChangeBusy, "%s; the automatic update waits", errcode.From(err).Detail)
	}
	if err != nil {
		return core.PlanOutcome{}, err
	}
	diff = append(diff, cut...)
	diff = append(diff,
		core.DiffLine{Op: " ", Text: "a recreated container loses its writable layer and the networks it was connected to by hand"},
		core.DiffLine{Op: " ", Text: fmt.Sprintf("when the containers do not run healthy within %s, the images they ran are tagged again "+
			"and up runs again", core.InWords(composeHealthWait))},
		core.DiffLine{Op: " ", Text: "the undo restores the images, not data the new version wrote"},
	)
	return core.PlanOutcome{Diff: diff, StateHash: composeStateHash(r.composeRun, r.Containers, cut...)}, nil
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
	r, err := h.k.prepareUpdate(ctx, env, in.Project)
	if err != nil {
		return ComposeUpdated{}, core.Definite(err)
	}
	d, p := h.k.updateDeps(env), r.project()
	rec, err := update.Capture(ctx, d, p)
	if err != nil {
		return ComposeUpdated{}, core.Definite(err)
	}
	users, err := h.k.networkUsers(ctx, r.Containers...)
	if err != nil {
		return ComposeUpdated{}, core.Definite(err)
	}
	resource, before := updateEffectPrefix+p.Name, updateState{Record: rec}.doc()
	before.Version, _ = json.Marshal(updateVersion{Declared: r.declared(), Running: running(r.Containers)})
	seq, err := env.Effects.Intend(ctx, core.Effect{
		Kind: core.EffectModify, Resource: resource, Local: true, InverseLocal: true, Before: before,
	}, nil)
	if err != nil {
		return ComposeUpdated{}, err
	}
	if err := update.Update(ctx, d, p, r.Images, composeHealthWait); err != nil {
		err = h.failed(ctx, env, p, seq, rec, err)
		return ComposeUpdated{}, notReconnectedEither(err, h.k.reconnect(ctx, "other containers of the project run", r.Containers, users, ownTimeout))
	}
	now, err := update.Capture(ctx, d, p)
	if err != nil {
		return ComposeUpdated{}, err
	}
	if err := env.Effects.Made(ctx, seq, resource, updateState{Record: now}.doc()); err != nil {
		return ComposeUpdated{}, err
	}
	if err := h.k.reconnect(ctx, "project "+p.Name+" is updated", r.Containers, users, ownTimeout); err != nil {
		return ComposeUpdated{}, err
	}
	changed := []string{}
	for _, s := range slices.Sorted(maps.Keys(now.Services)) {
		if now.Services[s].ID != rec.Services[s].ID {
			changed = append(changed, s)
		}
	}
	return ComposeUpdated{Project: p.Name, Services: p.Services, Changed: changed}, nil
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

// putBack tags the images of rec again, runs up and waits, unless the update
// that failed with cause did not come to its up.
func (h composeUpdateHandler) putBack(ctx context.Context, env core.Env, p update.Project, rec update.Record, cause error) error {
	d := h.k.updateDeps(env)
	if update.OnlyPulled(cause) {
		return update.Retag(ctx, d, p, rec)
	}
	if err := update.Rollback(ctx, d, p, rec); err != nil {
		return err
	}
	return update.WaitHealthy(ctx, d.Docker, p.Name, composeHealthWait, p.Services...)
}

// failed puts the recorded images back after a failed pull, up or wait,
// and returns the task's error, built from the causes' codes and details
// and never wrapping them: the update changed the host.
func (h composeUpdateHandler) failed(ctx context.Context, env core.Env, p update.Project, seq int, rec update.Record, cause error) error {
	code, detail := composeUpdateDetail(p.Name, cause)
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), composeHealthWait+composeRollbackBudget)
	defer cancel()
	if rerr := h.putBack(rctx, env, p, rec, cause); rerr != nil {
		its, why := composeUpdateDetail(p.Name, rerr)
		env.Log.Error("docker: an update failed and putting its images back failed", "project", p.Name, "update", cause, "rollback", rerr)
		return errcode.New(code, update.WithLog(cause, detail+"; putting the images back failed too: "+engine.Beside(code, its, why)+
			"; repair this change on its page, or check the project on the host"))
	}
	env.Log.Warn("docker: an update failed and was rolled back", "project", p.Name, "update", cause)
	if err := env.Effects.Skipped(rctx, seq); err != nil {
		return fmt.Errorf("docker: journal the rolled back update of %s: %w", p.Name, err)
	}
	return errcode.New(code, update.WithLog(cause, detail+"; the images the services ran were put back"))
}

// Verify checks that the containers of what was updated run healthy. A
// failure fails the attempt of an automatic update too, unless the engine is
// closing: it runs Verify again at its next start.
func (h composeUpdateHandler) Verify(ctx context.Context, env core.Env, in ComposeUpdateInput, out ComposeUpdated) error {
	err := update.WaitHealthy(ctx, h.k.d.docker, in.Project, 0, out.Services...)
	if err != nil && !errors.Is(ctx.Err(), context.Canceled) {
		code, at := string(errcode.From(err).Code), autoupdate.Stamp(env.Clock.Now())
		if err := autoupdate.FailAttempt(context.WithoutCancel(ctx), env.DB, in.Project, env.ChangeID, code, at); err != nil {
			env.Log.Error("docker: record a failed automatic update", "project", in.Project, "error", err)
		}
	}
	return err
}

// updatedImages is the project of e and the images that doc has of its
// services.
func updatedImages(e core.Effect, doc core.StateDoc) (string, update.Record, error) {
	name, ok := strings.CutPrefix(e.Resource, updateEffectPrefix)
	if !ok || !composeProjectPattern.MatchString(name) {
		return "", update.Record{}, fmt.Errorf("docker: %q is not a project's update", e.Resource)
	}
	var rec update.Record
	if err := json.Unmarshal(doc.State, &rec); err != nil || len(rec.Services) == 0 {
		return "", update.Record{}, fmt.Errorf("docker: the recorded images of project %s cannot be read", name)
	}
	return name, rec, nil
}

// Observe reads the images of the services that were updated, and whether they
// run. One of several containers that has another image than before tells that
// its service is no longer as it was. Once an update has ended, a service that
// was stopped since does not stand in the way of its undo. The version, which no
// inverse restores, is that of e.
func (h composeUpdateHandler) Observe(ctx context.Context, env core.Env, e core.Effect) (core.Observation, error) {
	name, before, err := updatedImages(e, e.Before)
	if err != nil {
		return core.Observation{}, err
	}
	var now updateState
	now.Record, err = update.Capture(ctx, h.k.updateDeps(env), update.Project{Name: name, Services: slices.Sorted(maps.Keys(before.Services))})
	if err != nil {
		return core.Observation{}, err
	}
	cs, err := h.k.composeContainersOf(ctx, name)
	if err != nil {
		return core.Observation{}, err
	}
	var then updateVersion
	_ = json.Unmarshal(e.Before.Version, &then)
	run := running(cs)
	for _, s := range slices.Sorted(maps.Keys(before.Services)) {
		of := containersOf(cs, s)
		for _, c := range standing(of) {
			if now.Services[s].ID == before.Services[s].ID {
				now.Services[s] = update.Image{ID: c.Image, Ref: c.Config.Image}
			}
		}
		if run[s] < min(then.Running[s], update.Count(of)) {
			now.Stopped = append(now.Stopped, s)
		}
	}
	if e.State == core.EffectMade {
		var post updateState
		if e.Post != nil {
			_ = json.Unmarshal(e.Post.State, &post)
		}
		now.Stopped = post.Stopped
	}
	current := now.doc()
	current.Version = e.Before.Version
	return core.Observation{Current: current, Resource: e.Resource, Matches: 1, Exclusive: true}, nil
}

// undoRefusal returns the project and the record an undo of e puts back, or the
// refusal: the checks of an update, and docker.image_gone when a recorded image
// was pruned. An update that was cut off leaves containers that match neither
// side, so files that declare what they did when it began are taken as they are.
// It only reads, so its refusals are Definite.
func (h composeUpdateHandler) undoRefusal(ctx context.Context, env core.Env, e core.Effect) (updateRun, update.Record, error) {
	to := e.Before
	if e.UndoTo != nil {
		to = *e.UndoTo
	}
	name, rec, err := updatedImages(e, to)
	if err != nil {
		return updateRun{}, update.Record{}, core.Definite(err)
	}
	r, err := h.k.prepareRun(ctx, env, name)
	if err != nil {
		return updateRun{}, update.Record{}, core.Definite(err)
	}
	r.Services = slices.Sorted(maps.Keys(rec.Services))
	var then updateVersion
	if json.Unmarshal(e.Before.Version, &then) != nil || then.Declared != r.declared() {
		if err := h.k.checkServices(ctx, env, r, "put the project's files back as they were when it was updated: an undo changes images alone"); err != nil {
			return updateRun{}, update.Record{}, core.Definite(err)
		}
	}
	if err := update.CheckRollback(ctx, h.k.updateDeps(env), r.project(), rec); err != nil {
		return updateRun{}, update.Record{}, err
	}
	return r, rec, nil
}

// UndoCheck refuses an undo the Inverse would refuse, and one that finds other
// images than the update left, before the engine claims it.
func (h composeUpdateHandler) UndoCheck(ctx context.Context, env core.Env, effects []core.Effect) error {
	for _, e := range effects {
		if !strings.HasPrefix(e.Resource, updateEffectPrefix) || e.State == core.EffectSkipped || e.State == core.EffectUndone {
			continue
		}
		if e.Post != nil {
			name, left, err := updatedImages(e, *e.Post)
			if err != nil {
				return core.Definite(err)
			}
			obs, err := h.Observe(ctx, env, e)
			if err != nil {
				return err
			}
			var now update.Record
			if err := json.Unmarshal(obs.Current.State, &now); err != nil {
				return core.Definite(fmt.Errorf("docker: read the images of project %s: %w", name, err))
			}
			for _, s := range slices.Sorted(maps.Keys(left.Services)) {
				if now.Services[s] != left.Services[s] {
					return refuse(errcode.UndoConflict, "service %s of project %s no longer has the image that the update gave it, so there is nothing to undo", s, name)
				}
			}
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
	users, usersErr := h.k.networkUsers(ctx, r.Containers...)
	if err := h.putBack(ctx, env, r.project(), rec, nil); err != nil {
		return core.InverseResult{}, err
	}
	if usersErr == nil {
		usersErr = h.k.reconnect(ctx, "project "+r.Project.Name+" is as it was", r.Containers, users, ownTimeout)
	}
	if usersErr != nil {
		env.Log.Error("docker: restart the containers that use the network of ones that an undo made anew", "project", r.Project.Name, "error", usersErr)
	}
	return core.InverseResult{}, nil
}
