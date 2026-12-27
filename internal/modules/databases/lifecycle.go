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
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/docker/compose"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

const (
	// stopTimeout is how long an engine gets to shut down before Docker
	// kills it.
	stopTimeout = 30 * time.Second
	// startWait is how long a start or restart waits for its instance to
	// report healthy. With stopTimeout it keeps a restart inside runTimeout.
	startWait     = 75 * time.Second
	runTimeout    = 2 * time.Minute
	removeTimeout = 10 * time.Minute
	volumeTimeout = 2 * time.Minute
	// projectLabel is the label Compose puts on what it makes for a project.
	projectLabel = "com.docker.compose.project"
)

// volumePattern is the name of an instance's data volume.
var volumePattern = regexp.MustCompile(`^darkpanel-db-([a-z0-9][a-z0-9-]{0,30})-data$`)

// volumeInstance is the instance a data volume belongs or belonged to.
func volumeInstance(volume string) (string, bool) {
	m := volumePattern.FindStringSubmatch(volume)
	if m == nil {
		return "", false
	}
	return m[1], true
}

const volumeHelp = "a data volume is named darkpanel-db-<instance>-data"

// volumeLockKeys is the LockKeysFor of databases.volume.delete: the Compose
// project of the instance the volume is named after, the key a create of
// that name takes.
func volumeLockKeys(input json.RawMessage) ([]string, error) {
	var in VolumeInput
	if err := json.Unmarshal(input, &in); err != nil {
		return nil, invalid("/volume", "the input names no volume")
	}
	name, ok := volumeInstance(in.Volume)
	if !ok {
		return nil, invalid("/volume", volumeHelp)
	}
	return []string{lockKeyPrefix + projectName(name)}, nil
}

// dockerFailure is a call the daemon refused or could not finish, as the
// operator reads it. The daemon's own words can quote a container's command, so
// they have a code that keeps them for admins.
func dockerFailure(verb, kind, name string, err error) error {
	what := "Docker could not " + verb + " " + kind + " " + name
	if dockerapi.IsConflict(err) {
		return errcode.New(errcode.DockerInUse, what+", because something else on the host uses it or changes it now")
	}
	return engine.Failed(what, err)
}

// NameInput names an instance.
type NameInput struct {
	Name string `json:"name" jsonschema:"pattern=^[a-z0-9][a-z0-9-]{0\\,30}$" jsonschema_description:"The instance's name."`
}

// RunState is an instance's container after a start, stop or restart.
type RunState struct {
	Name   string `json:"name"`
	State  string `json:"state" jsonschema_description:"The container's state, such as running or exited."`
	Health string `json:"health,omitempty" jsonschema_description:"The healthcheck's result: healthy, or starting when the instance was still starting when the action stopped waiting."`
}

// RemoveInput is the input of databases.instance.remove.
type RemoveInput struct {
	Name         string `json:"name" jsonschema:"pattern=^[a-z0-9][a-z0-9-]{0\\,30}$" jsonschema_description:"The instance's name."`
	DeleteVolume bool   `json:"deleteVolume,omitempty" jsonschema_description:"Also delete the data volume and every database in it. The volume is kept when omitted."`
}

// Removed is the output of databases.instance.remove.
type Removed struct {
	Name          string `json:"name"`
	VolumeDeleted bool   `json:"volumeDeleted"`
	KeptVolume    string `json:"keptVolume,omitempty" jsonschema_description:"The data volume the removal left in place."`
}

// VolumeInput names a kept data volume.
type VolumeInput struct {
	Volume string `json:"volume" jsonschema:"pattern=^darkpanel-db-[a-z0-9][a-z0-9-]{0\\,30}-data$" jsonschema_description:"The volume's name, as databases.instance.list gives it under keptVolumes."`
}

// VolumeDeleted is the output of databases.volume.delete.
type VolumeDeleted struct {
	Volume string `json:"volume"`
}

type runOp string

const (
	opStart   runOp = "start"
	opStop    runOp = "stop"
	opRestart runOp = "restart"
)

func (m module) lifecycleActions() []core.ActionDef {
	spec := func(name, summary string, s core.ActionSpec) core.ActionSpec {
		s.Name, s.Summary, s.Version, s.Side = ID+name, summary, 1, core.SideAgent
		s.LockKeysFor, s.LockKeyPrefixes, s.LongRunning = instanceLockKeys, []string{lockKeyPrefix}, true
		return s
	}
	run := func(op runOp, summary string, s core.ActionSpec) core.ActionDef {
		s.Class, s.MinScope, s.ApplyTimeout = core.ClassCompensable, core.ScopeOperate, runTimeout
		return core.DefineMutating[NameInput, RunState](spec(".instance."+string(op), summary, s), runHandler{m: m, op: op})
	}
	remove := spec(".instance.remove", "Remove a database instance: its container, files and record. The data volume is kept unless "+
		"deleteVolume is set.", core.ActionSpec{Class: core.ClassIrreversible, MinScope: core.ScopeAdmin, ApplyTimeout: removeTimeout})
	volume := spec(".volume.delete", "Delete the data volume a removed database instance left behind, with every database in it.",
		core.ActionSpec{Class: core.ClassIrreversible, MinScope: core.ScopeAdmin, ApplyTimeout: volumeTimeout})
	volume.LockKeysFor = volumeLockKeys
	return []core.ActionDef{
		run(opStart, "Start a database instance.", core.ActionSpec{CompensatedBy: ID + ".instance.stop"}),
		run(opStop, "Stop a database instance.", core.ActionSpec{CompensatedBy: ID + ".instance.start"}),
		run(opRestart, "Restart a database instance.", core.ActionSpec{ForwardOnly: true, Converges: true}),
		core.DefineMutating[RemoveInput, Removed](remove, removeHandler{m: m}),
		core.DefineMutating[VolumeInput, VolumeDeleted](volume, volumeDelete{m: m}),
	}
}

// recorded returns instance name's record, or the refusal for a name that
// is malformed or has none. It only reads, so its refusals are Definite.
func (m module) recorded(ctx context.Context, env core.Env, name string) (*record, error) {
	if err := m.available(ctx, env); err != nil {
		return nil, err
	}
	if !namePattern.MatchString(name) {
		return nil, invalid("/name", "an instance name is 1 to 31 lower case letters, digits and hyphens, and starts with a letter or digit")
	}
	r, err := loadRecord(ctx, env.DB.Read(), name)
	if err != nil {
		return nil, core.Definite(err)
	}
	if r == nil {
		return nil, refuse(errcode.NotFound, "no database instance %s", name)
	}
	return r, nil
}

// runHandler starts, stops or restarts an instance's container. Start and
// stop compensate each other, so each refuses an instance already in the
// state it leads to: its compensation would otherwise change one that was
// left alone.
type runHandler struct {
	m  module
	op runOp
}

// runTarget is the instance's container as an action finds it.
type runTarget struct {
	exists, running bool
}

func (h runHandler) target(ctx context.Context, env core.Env, in NameInput) (runTarget, error) {
	if _, err := h.m.recorded(ctx, env, in.Name); err != nil {
		return runTarget{}, err
	}
	container := projectName(in.Name)
	c, err := h.m.d.docker.InspectContainer(ctx, container)
	switch {
	case err == nil:
		t := runTarget{exists: true, running: c.State.Running}
		if h.op == opStart && t.running {
			return runTarget{}, invalid("/name", "instance "+in.Name+" is already running")
		}
		if h.op == opStop && !t.running {
			return runTarget{}, invalid("/name", "instance "+in.Name+" is already stopped")
		}
		return t, nil
	case !dockerapi.IsNotFound(err):
		return runTarget{}, core.Definite(dockerFailure("look for", "container", container, err))
	case h.op == opStop:
		return runTarget{}, invalid("/name", "instance "+in.Name+" has no container, so it is already stopped")
	}
	// A start or restart makes a missing container again from the
	// instance's Compose file.
	tree, err := env.Files.Tree(h.m.d.treeDir)
	if err != nil {
		return runTarget{}, core.Definite(fmt.Errorf("databases: open %s: %w", h.m.d.treeDir, err))
	}
	switch _, err := tree.Stat(in.Name + "/" + composeFileName); {
	case errors.Is(err, fs.ErrNotExist):
		return runTarget{}, refuse(errcode.NotFound, "instance %s has neither its container %s nor its %s to make it from; "+
			"remove the instance, which keeps its data volume", in.Name, container, composeFileName)
	case err != nil:
		return runTarget{}, core.Definite(fmt.Errorf("databases: look for %s of %s: %w", composeFileName, in.Name, err))
	}
	return runTarget{}, nil
}

func (h runHandler) Plan(ctx context.Context, env core.Env, in NameInput) (core.PlanOutcome, error) {
	t, err := h.target(ctx, env, in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	container := projectName(in.Name)
	diff := []core.DiffLine{{Op: " ", Text: "container " + container}}
	switch {
	case !t.exists:
		if err := h.m.composeRuns(); err != nil {
			return core.PlanOutcome{}, err
		}
		diff = []core.DiffLine{{Op: "+", Text: "container " + container + ", made again from the instance's " + composeFileName},
			{Op: "+", Text: "state: running"}}
	case h.op == opStop:
		diff = append(diff, core.DiffLine{Op: "-", Text: "state: running"}, core.DiffLine{Op: "+", Text: "state: stopped"})
		diff = append(diff, h.m.neighborLines(ctx)...)
	case !t.running:
		diff = append(diff, core.DiffLine{Op: "-", Text: "state: stopped"}, core.DiffLine{Op: "+", Text: "state: running"})
	default:
		diff = append(diff, core.DiffLine{Op: " ", Text: "state: running"},
			core.DiffLine{Op: "+", Text: fmt.Sprintf("restart: stop with a %d s timeout, then start", int(stopTimeout.Seconds()))})
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%s\x00%t\x00%t", in.Name, h.op, t.exists, t.running))
	return core.PlanOutcome{Diff: diff, StateHash: hex.EncodeToString(sum[:])}, nil
}

func (h runHandler) Apply(ctx context.Context, env core.Env, in NameInput) (RunState, error) {
	t, err := h.target(ctx, env, in)
	if err != nil {
		return RunState{}, err
	}
	container := projectName(in.Name)
	d := h.m.d.docker
	switch {
	case !t.exists:
		if err := h.m.ensureNetwork(ctx); err != nil {
			return RunState{}, err
		}
		err = h.m.compose(ctx, env, in.Name, "up", "-d", "--no-build")
	case h.op == opStart:
		_, err = d.StartContainer(ctx, container)
	case h.op == opStop:
		_, err = d.StopContainer(ctx, container, stopTimeout)
	default:
		err = d.RestartContainer(ctx, container, stopTimeout)
	}
	if err != nil {
		if !t.exists {
			return RunState{}, err
		}
		failure := dockerFailure(string(h.op), "container", container, err)
		if dockerapi.IsClientError(err) {
			return RunState{}, core.Definite(failure)
		}
		return RunState{}, failure
	}
	var c dockerapi.ContainerJSON
	if h.op == opStop {
		if c, err = d.InspectContainer(ctx, container); err != nil {
			return RunState{}, dockerFailure("inspect", "container", container, err)
		}
	} else if c, err = h.m.waitStarted(ctx, container); err != nil {
		return RunState{}, err
	}
	out := RunState{Name: in.Name, State: c.State.Status}
	if c.State.Health != nil {
		out.Health = c.State.Health.Status
	}
	return out, nil
}

// waitStarted waits for a started container to report healthy and returns
// it. A container that stops, turns unhealthy or keeps restarting is an
// error. One that is still starting when the wait ends is returned as it
// is: an engine recovering after a crash may need longer than an action's
// budget, and the caller's output says so.
func (m module) waitStarted(ctx context.Context, container string) (dockerapi.ContainerJSON, error) {
	deadline := time.Now().Add(m.d.startWait)
	logs := "; its log says why: docker logs " + container
	for {
		c, err := m.d.docker.InspectContainer(ctx, container)
		switch {
		case err != nil:
			return dockerapi.ContainerJSON{}, dockerFailure("inspect", "container", container, err)
		case !c.State.Running && !c.State.Restarting:
			return dockerapi.ContainerJSON{}, errcode.New(errcode.Unavailable,
				fmt.Sprintf("container %s stopped with exit status %d before it was healthy%s", container, c.State.ExitCode, logs))
		case c.State.Restarting:
		case c.State.Health == nil || c.State.Health.Status == "healthy":
			return c, nil
		case c.State.Health.Status == "unhealthy":
			return dockerapi.ContainerJSON{}, errcode.New(errcode.Unavailable, "container "+container+" is unhealthy"+logs)
		}
		if !time.Now().Before(deadline) {
			if c.State.Restarting {
				return dockerapi.ContainerJSON{}, errcode.New(errcode.Unavailable, "container "+container+" keeps restarting"+logs)
			}
			return c, nil
		}
		t := time.NewTimer(m.d.healthPoll)
		select {
		case <-ctx.Done():
			t.Stop()
			return dockerapi.ContainerJSON{}, ctx.Err()
		case <-t.C:
		}
	}
}

// Verify checks the container from in alone, because recovery passes the
// zero output.
func (h runHandler) Verify(ctx context.Context, _ core.Env, in NameInput, _ RunState) error {
	container := projectName(in.Name)
	c, err := h.m.d.docker.InspectContainer(ctx, container)
	if err != nil {
		return fmt.Errorf("databases: inspect container %s: %w", container, err)
	}
	if want := h.op != opStop; c.State.Running != want {
		return fmt.Errorf("databases: container %s running is %t, want %t", container, c.State.Running, want)
	}
	return nil
}

// lastDump is when a backup run last dumped instance name whole, "" for
// never.
func lastDump(ctx context.Context, q querier, name string) (string, error) {
	var at string
	err := q.QueryRowContext(ctx, "SELECT at FROM databases_dumps WHERE instance = ?", name).Scan(&at)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("databases: read the last dump of %s: %w", name, err)
	}
	return at, nil
}

// dumpLine is the plan line that tells what a deletion would lose.
func dumpLine(at string) core.DiffLine {
	if at == "" {
		return core.DiffLine{Op: core.DiffWarning, Text: "last successful dump: never backed up"}
	}
	text := at
	if t, err := time.Parse(timeFormat, at); err == nil {
		text = t.UTC().Format("2006-01-02 15:04 UTC") + "; what it holds can be restored on the Backups tab while its snapshot is kept"
	}
	return core.DiffLine{Op: " ", Text: "last successful dump: " + text}
}

// neighborLines name the running containers but the instances on their shared
// network, one of which may be the application that uses what a change takes
// away. One that comes in by the loopback port is not among them.
func (m module) neighborLines(ctx context.Context) []core.DiffLine {
	n, err := m.d.docker.InspectNetwork(ctx, compose.DataNetwork)
	switch {
	case dockerapi.IsNotFound(err):
		return nil
	case err != nil:
		slog.Warn("databases: look for the containers on the instances' network", "error", err)
		return []core.DiffLine{{Op: " ", Text: "Docker did not say which containers are on network " + compose.DataNetwork + ": " + engine.ForEveryone(err)}}
	}
	var names []string
	for _, c := range n.Containers {
		if !strings.HasPrefix(c.Name, projectName("")) {
			names = append(names, c.Name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	slices.Sort(names)
	return []core.DiffLine{{Op: " ", Text: "running containers on network " + compose.DataNetwork + ", which may use this instance: " + strings.Join(names, ", ")}}
}

// removeHandler removes an instance. It cannot be undone: the record holds
// the only copy of the superuser password.
type removeHandler struct{ m module }

func (h removeHandler) Plan(ctx context.Context, env core.Env, in RemoveInput) (core.PlanOutcome, error) {
	r, err := h.m.recorded(ctx, env, in.Name)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	composed, err := h.m.takesDown(ctx, env, in.Name)
	if err != nil {
		return core.PlanOutcome{}, core.Definite(err)
	}
	if composed {
		if err := h.m.composeRuns(); err != nil {
			return core.PlanOutcome{}, err
		}
	}
	volume := volumeName(in.Name)
	diff := []core.DiffLine{
		{Op: "-", Text: "container " + projectName(in.Name) + " (" + r.Engine + " " + r.Major + ")"},
		{Op: "-", Text: h.m.d.treeDir + "/" + in.Name + " with " + composeFileName + " and " + envFileName},
		{Op: "-", Text: "Darkpanel's record of the instance and its copy of the superuser password"},
	}
	dumped := ""
	if in.DeleteVolume {
		if dumped, err = lastDump(ctx, env.DB.Read(), in.Name); err != nil {
			return core.PlanOutcome{}, core.Definite(err)
		}
		diff = append(diff, core.DiffLine{Op: "-", Text: "volume " + volume + " and every database in it; this change cannot be undone"}, dumpLine(dumped))
	} else {
		diff = append(diff, core.DiffLine{Op: " ", Text: "the data volume " + volume + " is kept; " + ID + ".volume.delete deletes it later"})
	}
	plans, err := h.m.d.plansOf(ctx, env.DB, in.Name)
	if err != nil {
		return core.PlanOutcome{}, core.Definite(err)
	}
	for _, plan := range plans {
		diff = append(diff, core.DiffLine{Op: " ", Text: "backup plan " + plan + " dumps this instance: its runs do not succeed until you take the instance out of the plan"})
	}
	diff = append(diff, h.m.neighborLines(ctx)...)
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%t\x00%s\x00%s", in.Name, in.DeleteVolume, r.CreatedAt, dumped))
	return core.PlanOutcome{Diff: diff, StateHash: hex.EncodeToString(sum[:]), Confirmation: in.Name}, nil
}

// Apply takes the container down, then the volume when asked, and forgets
// the instance last: while any of its data may be left, the record with its
// superuser password is too, and the removal can be run again.
func (h removeHandler) Apply(ctx context.Context, env core.Env, in RemoveInput) (Removed, error) {
	if _, err := h.m.recorded(ctx, env, in.Name); err != nil {
		return Removed{}, err
	}
	if err := h.m.down(ctx, env, in.Name); err != nil {
		return Removed{}, err
	}
	out := Removed{Name: in.Name}
	volume := volumeName(in.Name)
	if in.DeleteVolume {
		if err := h.m.deleteVolumes(ctx, in.Name); err != nil {
			e := errcode.From(err)
			return Removed{}, errcode.New(e.Code, e.Detail+"; instance "+in.Name+" is kept without its container: "+
				"run the removal again, or start the instance to go on using it")
		}
		out.VolumeDeleted = true
	} else {
		switch _, err := h.m.d.docker.InspectVolume(ctx, volume); {
		case err == nil:
			out.KeptVolume = volume
		case !dockerapi.IsNotFound(err):
			return Removed{}, dockerFailure("look for", "volume", volume, err)
		}
	}
	if err := h.m.forget(ctx, env, in.Name); err != nil {
		return Removed{}, err
	}
	return out, nil
}

// deleteVolumes removes the volumes Compose made for instance name's
// project, found by the project label, and fails when the instance's data
// volume is still there afterwards.
func (m module) deleteVolumes(ctx context.Context, name string) error {
	project := projectName(name)
	d := m.d.docker
	volumes, err := d.ListVolumes(ctx, dockerapi.Filters{"label": {projectLabel + "=" + project}})
	if err != nil {
		return dockerFailure("list", "the volumes of project", project, err)
	}
	for _, v := range volumes {
		// The label is checked again here: a daemon that ignored the filter
		// would hand over every volume on the host.
		if v.Labels[projectLabel] != project {
			continue
		}
		if err := d.RemoveVolume(ctx, v.Name, false); err != nil && !dockerapi.IsNotFound(err) {
			return dockerFailure("remove", "volume", v.Name, err)
		}
	}
	volume := volumeName(name)
	switch _, err := d.InspectVolume(ctx, volume); {
	case err == nil:
		return errcode.New(errcode.Unavailable, "volume "+volume+" does not carry the project label of instance "+name+
			" and was left in place; remove the instance without its data volume, then delete the volume with "+ID+".volume.delete")
	case !dockerapi.IsNotFound(err):
		return dockerFailure("look for", "volume", volume, err)
	}
	return nil
}

func (h removeHandler) Verify(ctx context.Context, env core.Env, in RemoveInput, _ Removed) error {
	r, err := loadRecord(ctx, env.DB.Read(), in.Name)
	if err != nil {
		return err
	}
	if r != nil {
		return fmt.Errorf("databases: instance %s is still recorded", in.Name)
	}
	d := h.m.d.docker
	_, err = d.InspectContainer(ctx, projectName(in.Name))
	if err := gone("container", projectName(in.Name), err); err != nil || !in.DeleteVolume {
		return err
	}
	_, err = d.InspectVolume(ctx, volumeName(in.Name))
	return gone("volume", volumeName(in.Name), err)
}

// gone reads the answer of an inspection of an object that must not exist.
func gone(kind, name string, err error) error {
	switch {
	case dockerapi.IsNotFound(err):
		return nil
	case err == nil:
		return fmt.Errorf("databases: %s %s is still there", kind, name)
	default:
		return fmt.Errorf("databases: look for %s %s: %w", kind, name, err)
	}
}

// volumeDelete deletes a data volume whose instance is gone. The docker
// module refuses the volume as another module's, so this is the one action
// that frees an instance name a kept volume blocks.
type volumeDelete struct{ m module }

// target reads the volume and refuses one that is an instance's. It only
// reads, so its refusals are Definite.
func (h volumeDelete) target(ctx context.Context, env core.Env, in VolumeInput) (dockerapi.Volume, error) {
	if err := h.m.available(ctx, env); err != nil {
		return dockerapi.Volume{}, err
	}
	name, ok := volumeInstance(in.Volume)
	if !ok {
		return dockerapi.Volume{}, invalid("/volume", volumeHelp)
	}
	r, err := loadRecord(ctx, env.DB.Read(), name)
	if err != nil {
		return dockerapi.Volume{}, core.Definite(err)
	}
	if r != nil {
		return dockerapi.Volume{}, invalid("/volume", "volume "+in.Volume+" holds the data of instance "+name+
			"; remove the instance with its data volume instead")
	}
	v, err := h.m.d.docker.InspectVolume(ctx, in.Volume)
	switch {
	case dockerapi.IsNotFound(err):
		return dockerapi.Volume{}, refuse(errcode.NotFound, "no volume %s", in.Volume)
	case err != nil:
		return dockerapi.Volume{}, core.Definite(dockerFailure("look for", "volume", in.Volume, err))
	}
	return v, nil
}

func (h volumeDelete) Plan(ctx context.Context, env core.Env, in VolumeInput) (core.PlanOutcome, error) {
	v, err := h.target(ctx, env, in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	diff := []core.DiffLine{
		{Op: "-", Text: "volume " + in.Volume},
		{Op: " ", Text: "every database in the volume is deleted; this change cannot be undone"},
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%s", in.Volume, v.CreatedAt))
	return core.PlanOutcome{Diff: diff, StateHash: hex.EncodeToString(sum[:]), Confirmation: in.Volume}, nil
}

// Apply never forces the removal: a forced removal ignores a missing volume
// and hides a conflict.
func (h volumeDelete) Apply(ctx context.Context, env core.Env, in VolumeInput) (VolumeDeleted, error) {
	if _, err := h.target(ctx, env, in); err != nil {
		return VolumeDeleted{}, err
	}
	if err := h.m.d.docker.RemoveVolume(ctx, in.Volume, false); err != nil {
		failure := dockerFailure("remove", "volume", in.Volume, err)
		if dockerapi.IsClientError(err) {
			return VolumeDeleted{}, core.Definite(failure)
		}
		return VolumeDeleted{}, failure
	}
	return VolumeDeleted(in), nil
}

func (h volumeDelete) Verify(ctx context.Context, _ core.Env, in VolumeInput, _ VolumeDeleted) error {
	_, err := h.m.d.docker.InspectVolume(ctx, in.Volume)
	return gone("volume", in.Volume, err)
}
