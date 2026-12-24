package docker

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/docker/dstate"
	"github.com/darkraise/darkpanel/internal/modules/docker/update"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

func (k dk) composeUp() core.ActionDef {
	return core.DefineMutating[ComposeInput, ComposeResult](composeSpec(ID+".compose.up",
		"Create or recreate the containers of a Compose project.", core.ClassIrreversible, 15*time.Minute),
		composeVerb{k: k, word: "up", args: []string{"up", "-d", "--no-build"}})
}

func (k dk) composeDown() core.ActionDef {
	return core.DefineMutating[ComposeInput, ComposeResult](composeSpec(ID+".compose.down",
		"Stop and remove the containers of a Compose project.", core.ClassIrreversible, 10*time.Minute),
		composeVerb{k: k, word: "down", args: []string{"down"}})
}

func (k dk) composePull() core.ActionDef {
	return core.DefineMutating[ComposeInput, ComposeResult](composeSpec(ID+".compose.pull",
		"Pull the images of a Compose project.", core.ClassCompensable, 30*time.Minute),
		composeVerbUndo{composeVerb{k: k, word: "pull", args: []string{"pull"}}})
}

func (k dk) composeRestart() core.ActionDef {
	return core.DefineMutating[ComposeInput, ComposeResult](composeSpec(ID+".compose.restart",
		"Restart the containers of a Compose project.", core.ClassCompensable, 10*time.Minute),
		composeVerbUndo{composeVerb{k: k, word: "restart", args: []string{"restart"}}})
}

func composeSpec(name, summary string, class core.Class, timeout time.Duration) core.ActionSpec {
	return core.ActionSpec{
		Name: name, Summary: summary, Version: 1, Class: class, Side: core.SideAgent,
		LockKeys: []string{lockKey}, LockKeysFor: composeLockKeys, LockKeyPrefixes: []string{composeKeyPrefix},
		MinScope: core.ScopeAdmin, LongRunning: true, ApplyTimeout: timeout,
	}
}

// composeKeyPrefix starts the lock key every change to one Compose project
// holds, whichever module runs it, so a stack deploy, a database update and
// a docker Compose action on the same project never overlap.
const composeKeyPrefix = "compose:"

// composeLockKeys is compose:<project> of a Compose action's input.
func composeLockKeys(input json.RawMessage) ([]string, error) {
	var in struct {
		Project string `json:"project"`
	}
	if err := json.Unmarshal(input, &in); err != nil {
		return nil, composeInvalid("", "input is not a Compose project")
	}
	if !composeProjectPattern.MatchString(in.Project) {
		return nil, composeInvalid("/project", "project must be lowercase letters, digits, - and _, starting with a letter or digit")
	}
	return []string{composeKeyPrefix + in.Project}, nil
}

// composeVerb runs one Compose verb over a checked project. It has no undo
// handler, so it serves the irreversible verbs.
type composeVerb struct {
	k    dk
	word string   // up, down, pull or restart
	args []string // the verb's arguments to composeArgs
}

// composeVerbUndo is a composeVerb with the undo of pull and restart.
type composeVerbUndo struct {
	composeVerb
}

func (v composeVerb) Plan(ctx context.Context, env core.Env, in ComposeInput) (core.PlanOutcome, error) {
	r, err := v.k.prepareCompose(ctx, env, in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	cs, err := v.k.composeContainersOf(ctx, r.Project.Name)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	diff := planCompose(r, strings.Join(v.args, " "))
	if v.word != "up" {
		diff = planKept(r, strings.Join(v.args, " "), "a "+v.word)
	}
	var services []core.DiffLine
	switch v.word {
	case "up":
		var sure bool
		services, sure = v.k.upLines(ctx, env, r, cs)
		effect := "containers are created or recreated; a recreated container loses its writable layer"
		if sure && len(services) == 0 {
			effect = "no service changes, so no container is recreated"
		}
		diff = append(append(diff, services...), core.DiffLine{Op: " ", Text: effect})
	case "down":
		for _, c := range cs {
			diff = append(diff, core.DiffLine{Op: "-", Text: "remove container " + containerName(c) + " and its writable layer"})
		}
	case "pull":
		diff = append(diff, core.DiffLine{Op: " ", Text: "images are pulled; a tag that moved is not reverted by an undo"})
	case "restart":
		// Compose restart also starts stopped containers, which the undo leaves running.
		for _, c := range cs {
			if c.State.Running {
				diff = append(diff, core.DiffLine{Op: " ", Text: "restart container " + containerName(c)})
			} else {
				diff = append(diff, core.DiffLine{Op: " ", Text: "start container " + containerName(c) + ", which is stopped; an undo does not stop it again"})
			}
		}
		if len(cs) == 0 {
			diff = append(diff, core.DiffLine{Op: " ", Text: "the project has no container"})
		}
	}
	out := core.PlanOutcome{Diff: diff, StateHash: composeStateHash(r, cs, services...)}
	if v.word == "up" || v.word == "down" {
		out.Confirmation = r.Project.Name
	}
	return out, nil
}

// upLines names what an up changes of each service, by the comparisons whose
// refusal sends an update here: never a value. sure is false when one of them
// could not be made.
func (k dk) upLines(ctx context.Context, env core.Env, r composeRun, cs []dockerapi.ContainerJSON) (lines []core.DiffLine, sure bool) {
	// The plan does without an answer that takes longer.
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	stale, hashErr := staleServices(ctx, env, r, cs)
	included := k.includes(r.Project)
	why := "env values or files of the project"
	if hashErr != nil {
		why = "perhaps " + why
	}
	sure = hashErr == nil
	line := func(op, format string, a ...any) {
		lines = append(lines, core.DiffLine{Op: op, Text: fmt.Sprintf(format, a...)})
	}
	for _, s := range slices.Sorted(maps.Keys(r.Config.Services)) {
		of := containersOf(cs, s)
		has, gets := update.Count(of), r.Config.Services[s].Containers()
		const number = "service %s: the number of its containers changes from %d to %d"
		switch {
		case has == 0 && gets > 0:
			line("+", "service %s has no container", s)
		case has < gets:
			line("+", number, s, has, gets)
		case has > gets:
			line("-", number, s, has, gets)
		}
		if has == 0 || gets == 0 {
			continue
		}
		if hashErr != nil || stale[s] {
			line("+", "service %s: configuration changed (%s)", s, why)
		}
		differs, err := k.drift(ctx, r, s, of)
		sure = sure && err == nil
		for _, d := range differs {
			line("+", "%s", d)
		}
		if slices.Contains(renewed(r, cs), s) {
			line("+", "service %s is made anew, so that it gets the value that %s has now", s, r.Config.GivenByValue(s))
		}
		if given := r.Config.GivenByValue(s); given != "" && included {
			line("+", "service %s is given %s by its value, and the project's files include others, which Darkpanel does not compare: "+
				"a container that is made anew gets the value they have now", s, given)
		}
		if declared := r.Config.Services[s]; declared.MayPull() {
			sure = false
			line(" ", "service %s has the pull policy %s: its image may be pulled, and its containers are recreated when the registry has another one", s, declared.PullPolicy)
		}
		ref := of[0].Config.Image
		img, err := k.d.docker.InspectImage(ctx, ref)
		sure = sure && err == nil
		if err == nil && !stale[s] && slices.ContainsFunc(of, func(c dockerapi.ContainerJSON) bool { return c.Image != img.ID }) {
			line("+", "service %s: %s names another image now", s, ref)
		}
		if has <= gets {
			lines = append(lines, startLines(of)...)
		}
	}
	return lines, sure
}

// renewed are the services with running containers in cs that an up of r has to
// make anew: they are given a config or secret by its value, which Compose does
// not compare, and the project's files are not those that Darkpanel last ran. A
// container that does not run gets the value when it is started.
func renewed(r composeRun, cs []dockerapi.ContainerJSON) []string {
	if r.Project.RunHash == r.Hash {
		return nil
	}
	var out []string
	for _, s := range slices.Sorted(maps.Keys(r.Config.Services)) {
		if r.Config.GivenByValue(s) != "" && r.Config.Services[s].Containers() > 0 &&
			slices.ContainsFunc(containersOf(cs, s), func(c dockerapi.ContainerJSON) bool { return c.State.Running }) {
			out = append(out, s)
		}
	}
	return out
}

func (v composeVerb) Apply(ctx context.Context, env core.Env, in ComposeInput) (ComposeResult, error) {
	r, err := v.k.prepareCompose(ctx, env, in)
	if err != nil {
		return ComposeResult{}, err
	}
	name := r.Project.Name

	var effects []restarted
	if v.word == "restart" {
		cs, err := v.k.composeContainersOf(ctx, name)
		if err != nil {
			return ComposeResult{}, err
		}
		for _, c := range cs {
			if !c.State.Running {
				continue
			}
			before, err := dstate.ContainerRunning(c.ID, c.Created, true)
			if err != nil {
				return ComposeResult{}, fmt.Errorf("docker: render container %s: %w", c.ID, err)
			}
			seq, err := env.Effects.Intend(ctx, dockerEffect(core.EffectModify, containerResource(c.ID), before), nil)
			if err != nil {
				return ComposeResult{}, fmt.Errorf("docker: journal %s: %w", containerResource(c.ID), err)
			}
			effects = append(effects, restarted{seq: seq, was: c})
		}
	}

	project := r.project()
	run := func() error { return update.Compose(ctx, v.k.updateDeps(env), project, v.args...) }
	if v.word == "up" {
		cs, err := v.k.composeContainersOf(ctx, name)
		if err != nil {
			return ComposeResult{}, err
		}
		project.Anew = renewed(r, cs)
		run = func() error { return update.Up(ctx, v.k.updateDeps(env), project) }
	}
	// A run that failed is not Definite: Compose may have created, stopped or
	// removed containers before it failed.
	if err := run(); err != nil {
		// The code says that Compose ended by itself, or never ran. Of one that was
		// cut off, restart's effects stay for the engine to settle as uncertain.
		if errcode.From(err).Code == errcode.DockerComposeUnavailable {
			err = errors.Join(err, v.k.settleRestart(ctx, env, effects, true))
		}
		return ComposeResult{}, err
	}
	if err := v.k.settleRestart(ctx, env, effects, false); err != nil {
		return ComposeResult{}, err
	}

	// Only an up gives the containers what the files declare.
	hash := r.Project.RunHash
	if v.word == "up" {
		hash = r.Hash
	}
	err = env.DB.Write(ctx, func(tx *sql.Tx) error {
		return setProjectRun(ctx, tx, name, r.Profiles, hash, env.Clock.Now())
	})
	if err != nil {
		return ComposeResult{}, fmt.Errorf("docker: compose %s: %w", v.word, err)
	}

	cs, err := v.k.composeContainersOf(ctx, name)
	if err != nil {
		return ComposeResult{}, err
	}
	out := ComposeResult{Project: name, Containers: make([]ContainerState, 0, len(cs))}
	for _, c := range cs {
		out.Containers = append(out.Containers, ContainerState{ID: c.ID, Name: containerName(c), Running: c.State.Running})
	}
	return out, nil
}

// restarted is the effect of a restart on one container, as it was before.
type restarted struct {
	seq int
	was dockerapi.ContainerJSON
}

// settleRestart journals what became of the containers that a restart set out
// to restart. After one that failed, those that run on as before are skipped.
func (k dk) settleRestart(ctx context.Context, env core.Env, effects []restarted, failed bool) error {
	for _, e := range effects {
		resource := containerResource(e.was.ID)
		obs, err := k.observeContainer(ctx, e.was.ID, dstate.Recorded)
		if err != nil {
			return err
		}
		before, err := dstate.ContainerRun(e.was, dstate.Recorded)
		if err != nil {
			return fmt.Errorf("docker: render container %s: %w", e.was.ID, err)
		}
		if failed && dstate.SameState(obs.Current.State, before) {
			err = env.Effects.Skipped(ctx, e.seq)
		} else {
			err = env.Effects.Made(ctx, e.seq, resource, obs.Current)
		}
		if err != nil {
			return fmt.Errorf("docker: journal %s: %w", resource, err)
		}
	}
	return nil
}

// Verify checks the project from in alone, because recovery passes the zero
// output.
func (v composeVerb) Verify(ctx context.Context, _ core.Env, in ComposeInput, _ ComposeResult) error {
	if v.word != "up" && v.word != "down" {
		return nil
	}
	cs, err := v.k.composeContainersOf(ctx, in.Project)
	if err != nil {
		return err
	}
	switch {
	case v.word == "up" && len(cs) == 0:
		return fmt.Errorf("docker: project %s has no container after up", in.Project)
	case v.word == "down" && len(cs) > 0:
		return fmt.Errorf("docker: project %s still has %d containers after down", in.Project, len(cs))
	}
	return nil
}

func (v composeVerbUndo) Observe(ctx context.Context, env core.Env, e core.Effect) (core.Observation, error) {
	return v.k.observe(ctx, env, e)
}

// Inverse of a pull changes nothing: a pulled tag is not reverted. Inverse
// of a restart starts the effect's container again when it is stopped and
// touches no other container.
func (v composeVerbUndo) Inverse(ctx context.Context, env core.Env, e core.Effect) (core.InverseResult, error) {
	if v.word == "pull" {
		return core.InverseResult{}, nil
	}
	id, ok := strings.CutPrefix(e.Resource, containerResource(""))
	if !ok || id == "" {
		return core.InverseResult{}, fmt.Errorf("docker: %q is not a container", e.Resource)
	}
	c, err := v.k.d.docker.InspectContainer(ctx, id)
	if err != nil {
		return core.InverseResult{}, core.Definite(engineError("container", id, err))
	}
	if c.State.Running {
		return core.InverseResult{}, nil
	}
	if _, err := v.k.d.docker.StartContainer(ctx, id); err != nil {
		return core.InverseResult{}, v.k.notUndone(ctx, env, e, engineError("container", id, err))
	}
	return core.InverseResult{}, nil
}

// composeContainersOf returns the containers of project name, sorted by name.
func (k dk) composeContainersOf(ctx context.Context, name string) ([]dockerapi.ContainerJSON, error) {
	list, err := k.d.docker.ListContainers(ctx, dockerapi.ListContainersOptions{
		All:     true,
		Filters: dockerapi.Filters{"label": {projectLabelName + "=" + name}},
	})
	if err != nil {
		return nil, engineError("container", name, err)
	}
	var cs []dockerapi.ContainerJSON
	for _, s := range list {
		c, err := k.d.docker.InspectContainer(ctx, s.ID)
		if dockerapi.IsNotFound(err) {
			// Removed since it was listed, so it is no longer the project's.
			continue
		}
		if err != nil {
			return nil, engineError("container", s.ID, err)
		}
		// The daemon's filter is not relied on.
		if c.Config.Labels[projectLabelName] == name {
			cs = append(cs, c)
		}
	}
	slices.SortFunc(cs, func(a, b dockerapi.ContainerJSON) int { return strings.Compare(containerName(a), containerName(b)) })
	return cs, nil
}

// composeStateHash is the hex SHA-256 of what a run acts on: the project, the
// hash of its files, its profiles, the running flag of each container and what
// the plan says of its services.
func composeStateHash(r composeRun, cs []dockerapi.ContainerJSON, services ...core.DiffLine) string {
	lines := []string{"project=" + r.Project.Name, "hash=" + r.Hash, "profiles=" + strings.Join(r.Profiles, ",")}
	for _, c := range cs {
		lines = append(lines, "container="+c.ID+":"+strconv.FormatBool(c.State.Running))
	}
	for _, l := range services {
		lines = append(lines, l.Text)
	}
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:])
}
