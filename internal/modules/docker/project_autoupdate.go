package docker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/docker/autoupdate"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// windowEffectPrefix starts the resource of a project's window effect.
const windowEffectPrefix = ID + ".window:"

// ProjectAutoUpdateInput is docker.project.autoupdate's input.
type ProjectAutoUpdateInput struct {
	Project string `json:"project" jsonschema:"pattern=^[a-z0-9][a-z0-9_-]*$" jsonschema_description:"A recorded Compose project, or a stack's project."`
	Start   string `json:"start,omitempty" jsonschema:"pattern=^(([01][0-9]|2[0-3]):[0-5][0-9])?$" jsonschema_description:"The start of the daily window, HH:MM on the host's clock. Leave out start and end to turn automatic updates off."`
	End     string `json:"end,omitempty" jsonschema:"pattern=^(([01][0-9]|2[0-3]):[0-5][0-9])?$" jsonschema_description:"The end of the daily window, at least one hour after the start; an end before the start is on the next day."`
}

// ProjectAutoUpdate is docker.project.autoupdate's output: the window the
// project has now, both times empty when off.
type ProjectAutoUpdate struct {
	Project string `json:"project"`
	Start   string `json:"start"`
	End     string `json:"end"`
}

func (k dk) projectAutoUpdate() core.ActionDef {
	return core.DefineMutating[ProjectAutoUpdateInput, ProjectAutoUpdate](core.ActionSpec{
		Name: ID + ".project.autoupdate", Version: 1, Class: core.ClassCompensable, Side: core.SideAgent,
		Summary:  "Set or turn off the daily window in which a Compose project's images are updated automatically when an update is available.",
		LockKeys: []string{lockKey}, LockKeysFor: composeLockKeys, LockKeyPrefixes: []string{composeKeyPrefix},
		MinScope: core.ScopeAdmin, ApplyTimeout: 30 * time.Second,
	}, projectAutoUpdateHandler{k: k})
}

type projectAutoUpdateHandler struct{ k dk }

func windowDoc(w autoupdate.Window) core.StateDoc {
	b, _ := json.Marshal(w)
	return core.StateDoc{State: b}
}

// outsideLines name the containers outside a project that use the network of one in
// it, which an update may make anew. Nobody reads the plan of an automatic one.
func (h projectAutoUpdateHandler) outsideLines(ctx context.Context, project projectRow) []core.DiffLine {
	var users []dockerapi.ContainerJSON
	cs, err := h.k.composeContainersOf(ctx, project.Name)
	if err == nil {
		users, err = h.k.networkUsers(ctx, cs...)
	}
	if err != nil {
		return []core.DiffLine{{Op: " ", Text: "Docker did not say which containers outside the project use the network of one in it; an update can leave those without one"}}
	}
	fates := map[string]fate{}
	for _, c := range cs {
		fates[c.ID] = remade
	}
	outside := notIn(cs, users)
	if projectOwnerOf(project.Name, project.Directory) == ownerStacks {
		// The update of a stack restarts none of them, as that of a project does no paused one.
		for i := range outside {
			outside[i].State.Paused = true
		}
	}
	lines, _ := networkLines(cs, outside, fates)
	return lines
}

// check returns the project, its window now and the one in asks for, or the
// refusal. Only a docker project or a stack's project takes a window here:
// a database instance's is its own setting, and Darkpanel's other projects
// are updated by nobody. It sets nothing, so its refusals are Definite.
func (h projectAutoUpdateHandler) check(ctx context.Context, env core.Env, in ProjectAutoUpdateInput) (row projectRow, now, want autoupdate.Window, err error) {
	if !composeProjectPattern.MatchString(in.Project) {
		return row, now, want, composeInvalid("/project", "project must be lowercase letters, digits, - and _, starting with a letter or digit")
	}
	want = autoupdate.Window{Start: in.Start, End: in.End}
	var fe *autoupdate.FieldError
	if err := autoupdate.Check(want); errors.As(err, &fe) {
		return row, now, want, composeInvalid("/"+fe.Field, fe.Message)
	}
	// A window needs the name alone, so it can be set while Docker does not run.
	row, ok, err := loadProject(ctx, env.DB, in.Project)
	if err == nil && !ok {
		row, ok, err = h.k.findProject(ctx, env, in.Project)
	}
	if err != nil {
		return row, now, want, core.Definite(err)
	}
	if !ok {
		return row, now, want, refuse(errcode.NotFound, "project %s is not known on this host, and no container on it belongs to one of that name", in.Project)
	}
	switch owner := projectOwnerOf(row.Name, row.Directory); {
	case owner == ownerDatabases:
		return row, now, want, refuse(errcode.DockerOwned, "project %s belongs to module databases; set its window on the database instance", row.Name)
	case !projectUpdatable(row.Name, row.Directory):
		return row, now, want, refuse(errcode.DockerOwned, "project %s is reserved for Darkpanel", row.Name)
	}
	if now, err = autoupdate.GetWindow(ctx, env.DB, in.Project); err != nil {
		return row, now, want, core.Definite(err)
	}
	if now == want {
		return row, now, want, composeInvalid("/start", "automatic updates of project "+in.Project+" are already "+want.String())
	}
	return row, now, want, nil
}

func (h projectAutoUpdateHandler) Plan(ctx context.Context, env core.Env, in ProjectAutoUpdateInput) (core.PlanOutcome, error) {
	row, now, want, err := h.check(ctx, env, in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	diff := []core.DiffLine{
		{Op: "-", Text: "automatic updates of project " + in.Project + ": " + now.String()},
		{Op: "+", Text: "automatic updates of project " + in.Project + ": " + want.String()},
	}
	if !want.Off() {
		diff = append(diff, core.DiffLine{Op: " ", Text: "inside the window, an image update the daily check finds pulls the project's images " +
			"and recreates its containers; a failed update is rolled back and not tried again for the same images"})
		diff = append(diff, h.outsideLines(ctx, row)...)
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%s\x00%s\x00%s\x00%s", in.Project, now.Start, now.End, want.Start, want.End))
	return core.PlanOutcome{Diff: diff, StateHash: hex.EncodeToString(sum[:])}, nil
}

func (h projectAutoUpdateHandler) Apply(ctx context.Context, env core.Env, in ProjectAutoUpdateInput) (ProjectAutoUpdate, error) {
	_, now, want, err := h.check(ctx, env, in)
	if err != nil {
		return ProjectAutoUpdate{}, err
	}
	after := windowDoc(want)
	seq, err := env.Effects.Intend(ctx, core.Effect{
		Kind: core.EffectModify, Resource: windowEffectPrefix + in.Project, Local: true, InverseLocal: true, Before: windowDoc(now), After: &after,
	}, nil)
	if err != nil {
		return ProjectAutoUpdate{}, err
	}
	if err := autoupdate.SetWindow(ctx, env.DB, in.Project, want); err != nil {
		return ProjectAutoUpdate{}, err
	}
	if err := env.Effects.Made(ctx, seq, windowEffectPrefix+in.Project, after); err != nil {
		return ProjectAutoUpdate{}, err
	}
	return ProjectAutoUpdate{Project: in.Project, Start: want.Start, End: want.End}, nil
}

func (h projectAutoUpdateHandler) Verify(ctx context.Context, env core.Env, in ProjectAutoUpdateInput, _ ProjectAutoUpdate) error {
	w, err := autoupdate.GetWindow(ctx, env.DB, in.Project)
	if err != nil {
		return err
	}
	if want := (autoupdate.Window{Start: in.Start, End: in.End}); w != want {
		return fmt.Errorf("docker: the update window of %s is %v, want %v", in.Project, w, want)
	}
	return nil
}

func (h projectAutoUpdateHandler) Observe(ctx context.Context, env core.Env, e core.Effect) (core.Observation, error) {
	w, err := autoupdate.GetWindow(ctx, env.DB, strings.TrimPrefix(e.Resource, windowEffectPrefix))
	if err != nil {
		return core.Observation{}, err
	}
	return core.Observation{Current: windowDoc(w), Resource: e.Resource, Matches: 1, Exclusive: true}, nil
}

// Inverse writes the window the project had before.
func (h projectAutoUpdateHandler) Inverse(ctx context.Context, env core.Env, e core.Effect) (core.InverseResult, error) {
	project := strings.TrimPrefix(e.Resource, windowEffectPrefix)
	to := e.Before
	if e.UndoTo != nil {
		to = *e.UndoTo
	}
	var w autoupdate.Window
	if err := json.Unmarshal(to.State, &w); err != nil {
		return core.InverseResult{}, core.Definite(fmt.Errorf("docker: the recorded update window of %s cannot be read: %w", project, err))
	}
	if err := autoupdate.Check(w); err != nil {
		return core.InverseResult{}, core.Definite(fmt.Errorf("docker: the recorded update window of %s is not valid: %w", project, err))
	}
	return core.InverseResult{}, autoupdate.SetWindow(ctx, env.DB, project, w)
}
