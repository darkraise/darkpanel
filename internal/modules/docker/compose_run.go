package docker

import (
	"cmp"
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
	"github.com/darkraise/darkpanel/internal/modules/docker/compose"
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
	r, err := v.k.prepareCompose(ctx, env, in, v.word == "up")
	if err != nil {
		return core.PlanOutcome{}, err
	}
	cs, err := v.k.composeContainersOf(ctx, r.Project.Name)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	users, err := v.k.networkUsers(ctx, cs...)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	fates := v.fates(r, cs)
	lines, again, err := v.k.mayReconnect(ctx, cs, users, fates)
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
		var kept bool
		var anew map[string]bool
		services, anew, kept = v.k.upLines(ctx, env, r, cs, users)
		for _, c := range cs {
			if anew[serviceOf(c.Config.Labels)] {
				fates[c.ID] = remade
			}
		}
		if lines, _, err = v.k.mayReconnect(ctx, cs, users, fates); err != nil {
			return core.PlanOutcome{}, err
		}
		effect := "containers are created or recreated; a recreated container loses its writable layer and the networks it was connected to by hand"
		switch {
		case kept && len(services) == 0:
			effect = "no service changes, so no container is recreated"
		case kept:
			effect = "no container is recreated"
		}
		services = append(services, lines...)
		for _, c := range undeclared(r, cs) {
			services = append(services, core.DiffLine{Op: " ", Text: staysLine(c)})
		}
		for _, c := range cs {
			// Docker itself refuses to start one again whose network is another's that is stopped.
			s := serviceOf(c.Config.Labels)
			declared, ok := r.Config.Services[s]
			if !ok || c.State.Running || anew[s] || update.Count(containersOf(cs, s)) > declared.Containers() {
				continue
			}
			if _, _, gone := v.k.networkOf(ctx, c); gone {
				continue
			}
			if err := v.k.refuseStart(ctx, c, idsOf(cs)...); err != nil {
				services = append(services, core.DiffLine{Op: "-", Text: errcode.From(err).Detail})
			}
		}
		diff = append(append(diff, services...), core.DiffLine{Op: " ", Text: effect})
	case "down":
		stay := undeclared(r, cs)
		for _, c := range notIn(stay, cs) {
			diff = append(diff, core.DiffLine{Op: "-", Text: "remove container " + containerName(c) + " and its writable layer"})
			for _, m := range c.Mounts {
				if m.Unnamed() {
					diff = append(diff, core.DiffLine{Op: " ", Text: "container " + containerName(c) + " keeps " + m.Destination + " in the unnamed volume " +
						m.Name + ": it stays on the host, but the next up starts with a new one, without these files"})
				}
			}
		}
		for _, c := range stay {
			diff = append(diff, core.DiffLine{Op: " ", Text: staysLine(c)})
		}
		if len(stay) > 0 {
			diff = append(diff, core.DiffLine{Op: " ", Text: "a network that one of them uses stays too; for one of a profile, " +
				"give the profile to take it down as well, and remove any other by itself"})
		}
		services = lines
		diff = append(diff, services...)
	case "pull":
		diff = append(diff, core.DiffLine{Op: " ", Text: "images are pulled; a tag that moved is not reverted by an undo"})
	case "restart":
		// Compose restart also starts stopped containers, which the undo leaves running.
		stay := undeclared(r, cs)
		its := notIn(stay, cs)
		for _, c := range its {
			if c.State.Running {
				diff = append(diff, core.DiffLine{Op: " ", Text: "restart container " + containerName(c)})
			} else {
				diff = append(diff, core.DiffLine{Op: " ", Text: "start container " + containerName(c) + ", which is stopped; an undo does not stop it again"})
			}
		}
		for _, c := range notIn(again, stay) {
			diff = append(diff, core.DiffLine{Op: " ", Text: staysLine(c)})
		}
		if len(cs) == 0 {
			diff = append(diff, core.DiffLine{Op: " ", Text: "the project has no container"})
		}
		services = lines
		for _, c := range its {
			if _, _, gone := v.k.networkOf(ctx, c); gone {
				services = append(services, core.DiffLine{Op: "-", Text: "container " + containerName(c) + usesGone + ", and stays stopped until an up makes it anew"})
			} else if err := v.k.refuseStart(ctx, c, idsOf(cs)...); err != nil {
				services = append(services, core.DiffLine{Op: "-", Text: errcode.From(err).Detail})
			}
		}
		diff = append(diff, services...)
	}
	out := core.PlanOutcome{Diff: diff, StateHash: composeStateHash(r, cs, services...)}
	if v.word == "up" || v.word == "down" {
		out.Confirmation = r.Project.Name
	}
	return out, nil
}

// upLines names what an up changes of each service, by the comparisons whose
// refusal sends an update here: never a value. users are the containers that use
// the network of one of cs. anew are the services whose containers are recreated. kept
// is true when there is none, for which each of the comparisons has to be made.
func (k dk) upLines(ctx context.Context, env core.Env, r composeRun, cs, users []dockerapi.ContainerJSON) (lines []core.DiffLine, anew map[string]bool, kept bool) {
	// The plan does without an answer that takes longer.
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cs = notIn(undeclared(r, cs), cs)
	stale, hashErr := staleServices(ctx, env, r, cs)
	included := k.includes(r.Project)
	why := "env values or files of the project"
	if hashErr != nil {
		why = "perhaps " + why
	}
	sure := hashErr == nil
	line := func(op, format string, a ...any) {
		lines = append(lines, core.DiffLine{Op: op, Text: fmt.Sprintf(format, a...)})
	}
	anew = map[string]bool{}
	recreated := func(s, format string, a ...any) {
		line("+", format, a...)
		anew[s] = true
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
			recreated(s, "service %s: configuration changed (%s)", s, why)
		}
		differs, err := k.drift(ctx, r, s, of)
		sure = sure && err == nil
		for _, d := range differs {
			recreated(s, "%s", d)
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
			recreated(s, "service %s: %s names another image now", s, ref)
		}
		if !anew[s] && slices.Contains(renewed(r, cs), s) {
			recreated(s, "service %s is recreated, because a value of its configs or secrets may have changed", s)
		}
		if has <= gets {
			lines = append(lines, startLines(of)...)
		}
	}
	lost, err := update.CutOff(ctx, k.d.docker, r.Resolved, cs, func(name string) bool { return starts(r, name) })
	sure = sure && err == nil
	for _, c := range lost {
		if s := serviceOf(c.Config.Labels); s != "" && !anew[s] && r.Config.Services[s].Containers() > 0 {
			recreated(s, "service %s%s", s, becauseGone)
		}
	}
	lines = append(lines, sharedLines(r.Config, cs, users, anew)...)
	given, err := compose.GivenOf(r.Resolved)
	sure = sure && err == nil
	for _, s := range slices.Sorted(maps.Keys(anew)) {
		if err != nil {
			break
		}
		of := containersOf(cs, s)
		if ref := of[0].Config.Image; compose.ImageName(r.Project.Name, s, r.Config.Services[s]) != ref {
			line("+", "service %s runs %s, and the project's files name another image now", s, ref)
		}
		lines = append(lines, takenLines(s, given[s], of)...)
		lost, err := k.lostNetworks(ctx, s, given[s], of)
		sure = sure && err == nil
		lines = append(lines, lost...)
	}
	return lines, anew, sure && len(anew) == 0
}

// undeclared are the containers of cs that no service of r is for, and those of
// docker compose run. Compose leaves them alone, a down included.
func undeclared(r composeRun, cs []dockerapi.ContainerJSON) []dockerapi.ContainerJSON {
	return slices.DeleteFunc(slices.Clone(cs), func(c dockerapi.ContainerJSON) bool {
		_, ok := r.Config.Services[c.Config.Labels[serviceLabel]]
		return ok && c.Config.Labels[configHashLabel] != "" && !isOneOff(c.Config.Labels)
	})
}

func staysLine(c dockerapi.ContainerJSON) string {
	line := "container " + containerName(c) + " stays as it is: "
	if isOneOff(c.Config.Labels) {
		return line + "docker compose run made it"
	}
	if s := c.Config.Labels[serviceLabel]; s != "" {
		if c.Config.Labels[configHashLabel] == "" {
			return line + "Compose did not make it"
		}
		return line + "the project's files declare no service " + s + " with its profiles"
	}
	return line + "it is of no service of the project's files"
}

const becauseGone = " is recreated, because the container whose network, processes or IPC it uses is gone"

// starts reports whether container name is one that an up of r starts or makes.
func starts(r composeRun, name string) bool {
	for key, s := range r.Config.Services {
		if s.Containers() > 0 && name == cmp.Or(s.ContainerName, r.Project.Name+"-"+key+"-1") {
			return true
		}
	}
	return false
}

// sharedLines name what an up that makes the services in anew so takes along: the
// services that use the network, processes or IPC of one of them, which it makes
// anew too. users use the network of a container in cs. It adds to anew.
func sharedLines(cfg compose.Config, cs, users []dockerapi.ContainerJSON, anew map[string]bool) []core.DiffLine {
	// whose is the service in anew that s shares with, by its name in the files or
	// by the name of its container.
	whose := func(s string) string {
		if i := slices.IndexFunc(cfg.Services[s].Shares, func(o string) bool { return anew[o] }); i >= 0 {
			return cfg.Services[s].Shares[i]
		}
		for _, u := range containersOf(users, s) {
			if owner, _ := ownerIn(cs, u); anew[serviceOf(owner.Config.Labels)] && len(notIn(cs, []dockerapi.ContainerJSON{u})) == 0 {
				return serviceOf(owner.Config.Labels)
			}
		}
		return ""
	}
	var lines []core.DiffLine
	for more := true; more; {
		more = false
		for _, s := range slices.Sorted(maps.Keys(cfg.Services)) {
			// One that has the other by its name and does not run is only started.
			if of := containersOf(cs, s); anew[s] || !slices.ContainsFunc(of, func(c dockerapi.ContainerJSON) bool {
				owner, ok := ownerIn(cs, c)
				return c.State.Running || !ok || !byName(owner, c)
			}) {
				continue
			}
			if of := whose(s); of != "" {
				anew[s], more = true, true
				lines = append(lines, core.DiffLine{Op: "+", Text: fmt.Sprintf("service %s is recreated along with service %s, whose network, processes or IPC it uses", s, of)})
			}
		}
	}
	return lines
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
	r, err := v.k.prepareCompose(ctx, env, in, v.word == "up")
	if err != nil {
		return ComposeResult{}, err
	}
	name := r.Project.Name

	var cs, users []dockerapi.ContainerJSON
	if v.word == "up" || v.word == "restart" {
		if cs, err = v.k.composeContainersOf(ctx, name); err != nil {
			return ComposeResult{}, err
		}
		if users, err = v.k.networkUsers(ctx, cs...); err != nil {
			return ComposeResult{}, err
		}
	}
	// Those that it restarts after the ones that Compose does.
	_, again, err := v.k.mayReconnect(ctx, cs, users, v.fates(r, cs))
	if err != nil {
		return ComposeResult{}, err
	}
	var effects []restarted
	if v.word == "restart" {
		its := notIn(undeclared(r, cs), cs)
		if effects, err = v.k.intendRestarts(ctx, env, slices.Concat(its, notIn(its, again))); err != nil {
			return ComposeResult{}, err
		}
	}

	project := r.project()
	run := func() error { return update.Compose(ctx, v.k.updateDeps(env), project, v.args...) }
	if v.word == "up" {
		project.Anew = renewed(r, cs)
		run = func() error { return update.Up(ctx, v.k.updateDeps(env), project) }
	}
	// A run that failed is not Definite: Compose may have created, stopped or
	// removed containers before it failed.
	runErr := run()
	if runErr != nil {
		// The code says that Compose ended by itself, or never ran. Of one that was
		// cut off, restart's effects stay for the engine to settle as uncertain.
		if errcode.From(runErr).Code != errcode.DockerComposeUnavailable {
			return ComposeResult{}, runErr
		}
		if core.IsDefinite(runErr) {
			return ComposeResult{}, errors.Join(runErr, v.k.settleRestart(ctx, env, effects, true))
		}
		if v.word == "restart" {
			runErr = v.k.finishRestart(ctx, env, r, cs, runErr)
		}
	}
	done := "project " + name + " is up"
	if runErr != nil {
		done = "other containers of the project run"
	}
	cutErr := v.k.reconnect(ctx, done, cs, users, ownTimeout)
	if runErr != nil && cutErr == nil {
		runErr = withDetail(runErr, v.k.withoutNetwork(ctx, users))
	}
	if err := v.k.settleRestart(ctx, env, effects, runErr != nil || cutErr != nil); err != nil {
		return ComposeResult{}, errors.Join(runErr, cutErr, err)
	}
	if runErr != nil {
		return ComposeResult{}, notReconnectedEither(runErr, cutErr)
	}

	// Only an up gives the containers what the files declare.
	ran := r.Project
	if v.word == "up" {
		ran.RunHash, ran.Ran = r.Hash, nil
	}
	record, err := ran.run()
	if err != nil {
		return ComposeResult{}, err
	}
	err = env.DB.Write(ctx, func(tx *sql.Tx) error {
		return setProjectRun(ctx, tx, name, r.Profiles, record, env.Clock.Now())
	})
	if err != nil {
		return ComposeResult{}, fmt.Errorf("docker: compose %s: %w", v.word, err)
	}
	if cutErr != nil {
		return ComposeResult{}, cutErr
	}

	before := cs
	cs, err = v.k.composeContainersOf(ctx, name)
	if err != nil {
		return ComposeResult{}, err
	}
	var ended []string
	if v.word == "up" || v.word == "restart" {
		if cs, err = v.k.onceStarted(ctx, name, cs); err != nil {
			return ComposeResult{}, err
		}
		ended = endedLines(before, notIn(undeclared(r, cs), cs))
	}
	out := ComposeResult{Project: name, Containers: make([]ContainerState, 0, len(cs)), Ended: ended}
	for _, c := range cs {
		out.Containers = append(out.Containers, ContainerState{ID: c.ID, Name: containerName(c), Running: c.State.Running})
	}
	return out, nil
}

// onceStarted are the containers cs of project name once the last one started has had
// startGap to end: Compose is done as soon as it has started them.
func (k dk) onceStarted(ctx context.Context, name string, cs []dockerapi.ContainerJSON) ([]dockerapi.ContainerJSON, error) {
	var wait time.Duration
	for _, c := range cs {
		at, err := time.Parse(time.RFC3339Nano, c.State.StartedAt)
		// A start in the future is a clock set back, which says nothing.
		if ago := time.Since(at); err == nil && ago >= 0 {
			wait = max(wait, k.d.startGap-ago)
		}
	}
	if wait <= 0 {
		return cs, nil
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-t.C:
	}
	return k.composeContainersOf(ctx, name)
}

// endedLines say which of the containers cs did not go on running after they were
// started. One that ends without an error is a job that is done, unless it ran before.
func endedLines(before, cs []dockerapi.ContainerJSON) []string {
	var lines []string
	for _, c := range cs {
		var was dockerapi.ContainerJSON
		if i := slices.IndexFunc(before, func(o dockerapi.ContainerJSON) bool { return o.ID == c.ID }); i >= 0 {
			was = before[i]
		}
		switch line := "container " + containerName(c); {
		case c.State.Restarting || c.RestartCount > 0 && c.RestartCount != was.RestartCount:
			lines = append(lines, line+" keeps restarting")
		case c.State.Running || c.State.Status == "created":
		case c.State.ExitCode != 0:
			lines = append(lines, line+" has ended with exit status "+strconv.Itoa(c.State.ExitCode))
		case was.State.Running:
			lines = append(lines, line+" ran before and has ended")
		}
	}
	return lines
}

// fates are what this verb does to the containers cs of r's project itself, but for
// those that an up makes anew.
func (v composeVerb) fates(r composeRun, cs []dockerapi.ContainerJSON) map[string]fate {
	fates := map[string]fate{}
	for _, c := range notIn(undeclared(r, cs), cs) {
		switch {
		case v.word == "down":
			fates[c.ID] = removed
		case v.word == "restart", v.word == "up" && !c.State.Running && r.Config.Services[serviceOf(c.Config.Labels)].Containers() > 0:
			fates[c.ID] = restarts
		}
	}
	return fates
}

func idsOf(cs []dockerapi.ContainerJSON) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = c.ID
	}
	return out
}

// notIn are those of list that are not in cs.
func notIn(cs, list []dockerapi.ContainerJSON) []dockerapi.ContainerJSON {
	return slices.DeleteFunc(slices.Clone(list), func(c dockerapi.ContainerJSON) bool {
		return slices.ContainsFunc(cs, func(o dockerapi.ContainerJSON) bool { return o.ID == c.ID })
	})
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
func (v composeVerb) Verify(ctx context.Context, env core.Env, in ComposeInput, _ ComposeResult) error {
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
	case v.word == "up" || len(cs) == 0:
		return nil
	}
	r, err := v.k.prepareCompose(ctx, env, in, false)
	if err != nil {
		return err
	}
	if left := notIn(undeclared(r, cs), cs); len(left) > 0 {
		names := make([]string, len(left))
		for i, c := range left {
			names[i] = containerName(c)
		}
		return errcode.New(errcode.DockerComposeUnavailable, "docker compose down left container "+strings.Join(names, ", ")+" of project "+in.Project)
	}
	return nil
}

// Observe takes a restarted container that still runs for unchanged, whenever it
// started: the undo starts only stopped ones, and then restarts those that use the
// network of one, whose own effects it may not have come to yet.
func (v composeVerbUndo) Observe(ctx context.Context, env core.Env, e core.Effect) (core.Observation, error) {
	obs, err := v.k.observe(ctx, env, e)
	if err == nil && e.State == core.EffectMade && e.Post != nil && runs(obs.Current.State) && runs(e.Post.State) {
		obs.Current = *e.Post
	}
	return obs, err
}

func (v composeVerbUndo) UndoCheck(ctx context.Context, env core.Env, effects []core.Effect) error {
	if v.word == "pull" {
		return nil
	}
	return v.k.checkUndo(ctx, env, effects)
}

// Inverse of a pull changes nothing: a pulled tag is not reverted. Inverse
// of a restart starts the effect's container again when it is stopped, and with it
// those that use its network, and touches no other container.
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
	if err := v.k.refuseHeld(ctx, c); err != nil {
		return core.InverseResult{}, err
	}
	if err := v.k.startAgain(ctx, env, id, ownTimeout); err != nil {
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

// composeStateHash is the hex SHA-256 of what a run acts on: the project, its
// directory, the hash of its files, its profiles, the running flag of each container and what
// the plan says of its services.
func composeStateHash(r composeRun, cs []dockerapi.ContainerJSON, services ...core.DiffLine) string {
	lines := []string{"project=" + r.Project.Name, "directory=" + r.Project.Directory, "hash=" + r.Hash, "profiles=" + strings.Join(r.Profiles, ",")}
	for _, c := range cs {
		lines = append(lines, "container="+c.ID+":"+strconv.FormatBool(c.State.Running))
	}
	for _, l := range slices.Concat(r.Notes, services) {
		lines = append(lines, l.Text)
	}
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:])
}
