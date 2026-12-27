package docker

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/modules/databases"
	"github.com/darkraise/darkpanel/internal/modules/docker/autoupdate"
	"github.com/darkraise/darkpanel/internal/modules/docker/compose"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine"
	"github.com/darkraise/darkpanel/internal/modules/docker/imagecheck"
	"github.com/darkraise/darkpanel/internal/modules/docker/registryauth"
	"github.com/darkraise/darkpanel/internal/modules/firewall"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// checkBudget is docker.images.check's budget, its ApplyTimeout.
const checkBudget = 5 * time.Minute

// databasesProjectPrefix starts the Compose project of every database
// instance the databases module runs.
const databasesProjectPrefix = "darkpanel-db-"

// The owners of a Compose project, as docker.images.updates reports them.
const (
	ownerDocker    = "docker"
	ownerStacks    = "stacks"
	ownerDatabases = "databases"
)

// ImagesCheckInput is docker.images.check's input.
type ImagesCheckInput struct {
	Force bool `json:"force,omitempty" jsonschema_description:"Ask the registry for every reference now, as Check now does; without it a reference asks at most once a day or when the sign-in to its registry changed, and a rate-limited one waits 6 hours, or 15 minutes when its registry has locked the host out after too many wrong sign-ins."`
}

// ImageUpdates is what docker.images.check and docker.images.updates answer.
type ImageUpdates struct {
	CheckedAt      string            `json:"checkedAt" jsonschema_description:"When the last check ended; empty before the first."`
	RetryDue       bool              `json:"retryDue,omitempty" jsonschema_description:"The wait of a rate-limited reference is over on the host's clock, or the sign-in to a reference's registry changed, so the next check asks that registry again."`
	RefusedSignIns []string          `json:"refusedSignIns" jsonschema_description:"The registries that refuse the sign-in stored on the host, sorted. Nothing uses such a sign-in until its registry takes it again."`
	References     []ImageReference  `json:"references" jsonschema_description:"Each image reference the last check found in use, ordered by reference."`
	Projects       []ProjectUpdate   `json:"projects" jsonschema_description:"Each recorded Compose project, ordered by name."`
	Containers     []ContainerUpdate `json:"containers" jsonschema_description:"Each container, running or stopped, ordered by name."`
}

// ImageReference is one reference's last check.
type ImageReference struct {
	Ref            string   `json:"ref" jsonschema_description:"The reference in Docker's familiar form, with its tag; the image ID for the containers Docker cannot read."`
	Registry       string   `json:"registry" jsonschema_description:"The registry of the reference, as docker.registry.list names it; empty for an image ID."`
	Status         string   `json:"status" jsonschema:"enum=current,enum=update_available,enum=pinned,enum=local,enum=unknown" jsonschema_description:"update_available when a container of the reference runs another image than the registry has; without a container, when the host's tag names another one."`
	Reason         string   `json:"reason,omitempty" jsonschema:"enum=,enum=needs registry sign-in,enum=registry sign-in refused,enum=registry sign-in lacks access,enum=not found,enum=rate limited,enum=unreachable,enum=Docker cannot read the image,enum=Docker cannot read the container" jsonschema_description:"Why the status is unknown."`
	LocalDigest    string   `json:"localDigest,omitempty" jsonschema_description:"The digest of the image that status describes: of the containers' images, an outdated one first."`
	RegistryDigest string   `json:"registryDigest,omitempty" jsonschema_description:"The digest the registry served for the reference."`
	CheckedAt      string   `json:"checkedAt" jsonschema_description:"When the registry was last asked, or a pinned or local image last checked; empty before the first time."`
	RetryAfter     string   `json:"retryAfter,omitempty" jsonschema_description:"When the reference is asked again ahead of its daily check: after a rate limit, or since the sign-in to its registry changed."`
	Due            bool     `json:"due,omitempty" jsonschema_description:"The time in retryAfter has come by the host's clock: the check that the controller starts within seconds asks about the reference."`
	Containers     []string `json:"containers" jsonschema_description:"The containers that use the reference."`
	Projects       []string `json:"projects" jsonschema_description:"The Compose projects whose services use the reference."`
}

// ProjectUpdate is one recorded Compose project's update state.
type ProjectUpdate struct {
	Project         string              `json:"project"`
	Owner           string              `json:"owner" jsonschema:"enum=docker,enum=stacks,enum=databases" jsonschema_description:"The module whose action updates the project."`
	Target          string              `json:"target" jsonschema_description:"What the owner's update action names: the project, the stack or the database instance."`
	UpdateAvailable bool                `json:"updateAvailable" jsonschema_description:"A container of the project runs another image than the registry has for its reference; one that the owner's update leaves as it is does not count."`
	WindowStart     string              `json:"windowStart" jsonschema_description:"The start of the project's daily automatic update window, HH:MM on the host's clock; empty when off."`
	WindowEnd       string              `json:"windowEnd" jsonschema_description:"The end of that window, on the next day when before the start; empty when off."`
	WindowOpen      bool                `json:"windowOpen" jsonschema_description:"The project's automatic update window is open now on the host's clock."`
	Digest          string              `json:"digest" jsonschema_description:"The registry digests of the project's references with an update available, sorted and joined by commas; empty when none."`
	UpdateDue       bool                `json:"updateDue" jsonschema_description:"An automatic update is due: the window is open, an update is available that the last automatic attempt was not made for, the project runs, and no change or backup run holds it. An attempt that a registry refused no longer counts once a sign-in was made or accepted after it began."`
	LastAttempt     *autoupdate.Attempt `json:"lastAttempt" jsonschema:"nullable" jsonschema_description:"The project's last automatic update; null when none."`
}

// ContainerUpdate is one container's update state.
type ContainerUpdate struct {
	Name      string `json:"name"`
	Ref       string `json:"ref" jsonschema_description:"The container's image reference; empty when it names its image by ID only, and that ID when Docker cannot read the container."`
	Project   string `json:"project,omitempty" jsonschema_description:"The Compose project the container belongs to."`
	Status    string `json:"status" jsonschema:"enum=,enum=current,enum=update_available,enum=pinned,enum=local,enum=unknown" jsonschema_description:"Whether the container runs the image the registry has for its reference, whatever image the host's tag names now; empty when the last check did not see the reference."`
	Update    bool   `json:"update" jsonschema_description:"The container has an update available."`
	Updatable bool   `json:"updatable" jsonschema_description:"An action can update the container: it belongs to a Compose project its owner updates. A container started outside Compose or by docker compose run is reported only, and so is one of a service whose pull policy is never or build, and one of a service that does not run, which docker.compose.update leaves as it is."`
}

func (k dk) imagesCheck() core.ActionDef {
	return core.DefineRead[ImagesCheckInput, ImageUpdates](core.ActionSpec{
		Name: ID + ".images.check", Version: 1, Class: core.ClassRead, Side: core.SideAgent, MinScope: core.ScopeOperate,
		Refreshes: true, ApplyTimeout: checkBudget,
		Summary: "Check every image reference the host's containers and Compose projects use against its registry and cache the answers; creates no change.",
	}, imagesCheckHandler{k: k})
}

func (k dk) imagesUpdates() core.ActionDef {
	return core.DefineRead[NoInput, ImageUpdates](core.ActionSpec{
		Name: ID + ".images.updates", Version: 1, Class: core.ClassRead, Side: core.SideAgent,
		Summary: "Show the last image update check: each reference's status, digests and users, and each project's and container's update state.",
	}, imagesUpdatesHandler{k: k})
}

// NoInput is the input of a read that takes none.
type NoInput struct{}

// mayAsk refuses the two reads that the controller repeats by itself on a host
// whose Docker somebody has stopped, because a connection would start it again.
func mayAsk(ctx context.Context, env core.Env) error {
	if firewall.DockerStopped(ctx, env) {
		return errcode.New(errcode.DockerEngineUnavailable, "Docker is stopped on this host")
	}
	return nil
}

type imagesCheckHandler struct{ k dk }

// Read checks each reference in use, writes the answers to
// docker_image_checks and answers what docker.images.updates would. The refused
// sign-ins come first: a registry that takes its one again is asked about each
// of its images. A reference whose image the Engine cannot show is unknown for
// that reason, one the Engine refuses gets no row, and what a container it
// cannot show was made from is not checked. When the Engine or the time is gone,
// the check fails, and what it did not get to keeps its last row. A failed check
// stores its answers too, so the next one asks no registry again.
func (h imagesCheckHandler) Read(ctx context.Context, env core.Env, in ImagesCheckInput) (ImageUpdates, error) {
	k := h.k
	if err := mayAsk(ctx, env); err != nil {
		return ImageUpdates{}, err
	}
	info, err := k.d.docker.Info(ctx)
	if err != nil {
		return ImageUpdates{}, engineError("engine", "", err)
	}
	signIns := k.signIns(env)
	if err := signIns.Recheck(ctx, in.Force); err != nil {
		return ImageUpdates{}, err
	}
	st := imagecheck.Store(info)
	containers, err := k.d.docker.ListContainers(ctx, dockerapi.ListContainersOptions{All: true})
	if err != nil {
		return ImageUpdates{}, engineError("containers", "", err)
	}
	now := env.Clock.Now()
	if err := k.recordProjects(ctx, env.DB, now, containers); err != nil {
		return ImageUpdates{}, err
	}
	users, err := k.referenceUsers(ctx, env, containers)
	if err != nil {
		return ImageUpdates{}, err
	}
	// Before the rows: a sign-in that is stored in between makes them due.
	versions, err := registryauth.Versions(ctx, env.DB.Read())
	if err != nil {
		return ImageUpdates{}, err
	}
	prev, err := loadChecks(ctx, env.DB)
	if err != nil {
		return ImageUpdates{}, err
	}
	var (
		results []imagecheck.Result
		failed  error
	)
	for _, ref := range slices.Sorted(maps.Keys(users)) {
		if users[ref].built {
			results = append(results, imagecheck.Result{Ref: ref, Status: imagecheck.Local, CheckedAt: now})
			continue
		}
		p, ok := prev[ref]
		r, present, err := imagecheck.Check(ctx, checkEngine{k.d.docker, signIns}, ref, users[ref].images, st, p.Result, ok, now, in.Force)
		switch {
		case refusedReference(err):
			env.Log.Warn("docker: the Engine refuses an image reference", "reference", ref, "error", err)
		case unreadable(err):
			env.Log.Warn("docker: the Engine cannot show an image", "reference", ref, "error", err)
			results = append(results, imagecheck.Result{Ref: ref, Status: imagecheck.Unknown, Reason: imagecheck.ReasonUnreadable,
				Images: p.Images, CheckedAt: p.CheckedAt})
		case err != nil:
			if ok {
				results = append(results, p.Result)
			}
			if failed == nil {
				failed = engineError("image", ref, err)
			}
		case present:
			// A registry refuses what it does not have like what it keeps back.
			if users[ref].named && r.Status == imagecheck.Unknown && (r.Reason == imagecheck.ReasonSignIn || r.Reason == imagecheck.ReasonNotFound) {
				r = imagecheck.Result{Ref: ref, Status: imagecheck.Local, CheckedAt: now}
			}
			results = append(results, r)
		}
	}
	ended := now
	if failed != nil {
		ended = time.Time{}
	}
	if err := storeChecks(context.WithoutCancel(ctx), env, results, users, versions, ended); err != nil {
		return ImageUpdates{}, err
	}
	if failed != nil {
		return ImageUpdates{}, failed
	}
	return k.updates(context.WithoutCancel(ctx), env)
}

// checkEngine is the Engine as an image check asks it, with the host's sign-ins,
// which a read that asks no registry leaves out.
type checkEngine struct {
	dockerAPI
	signIns *registryauth.Host
}

func (e checkEngine) DistributionInspect(ctx context.Context, ref string) (dockerapi.Descriptor, error) {
	var d dockerapi.Descriptor
	err := e.signIns.Ask(ctx, ref, func(auth dockerapi.RegistryAuth) (err error) {
		d, err = e.dockerAPI.DistributionInspect(ctx, ref, auth)
		return err
	})
	return d, err
}

// refusedReference reports whether err refuses the image reference itself.
func refusedReference(err error) bool {
	var ae *dockerapi.APIError
	return errors.Is(err, dockerapi.ErrInvalidReference) || errors.As(err, &ae) && ae.StatusCode == http.StatusBadRequest
}

// unreadable reports whether err is the Engine's answer that it cannot show one
// image or container. Without an answer the Engine shows none.
func unreadable(err error) bool {
	var ae *dockerapi.APIError
	return errors.As(err, &ae)
}

// refUsers is who uses a reference: the projects, and the IDs of the images
// its containers run.
type refUsers struct {
	projects map[string]bool
	images   []string
	// built says that each container of it is of a service that its project
	// builds under a name of Compose's own.
	built bool
	// named says that a container of it is of a service that its project builds
	// under a name which the files give.
	named bool
}

// referenceUsers returns each normalised reference the containers and the
// container-less recorded projects use, with its users.
func (k dk) referenceUsers(ctx context.Context, env core.Env, containers []dockerapi.ContainerSummary) (map[string]*refUsers, error) {
	users := map[string]*refUsers{}
	add := func(ref, project string, images ...string) {
		if users[ref] == nil {
			users[ref] = &refUsers{projects: map[string]bool{}}
		}
		if project != "" {
			users[ref].projects[project] = true
		}
		users[ref].images = append(users[ref].images, images...)
	}
	withContainers := map[string]bool{}
	built, named := map[string]map[string]bool{}, map[string]map[string]bool{}
	for _, c := range containers {
		project := c.Labels[projectLabelName]
		withContainers[project] = true
		ref, err := k.containerRef(ctx, c)
		switch {
		case unreadable(err):
			env.Log.Warn("docker: the Engine cannot show a container", "container", c.ID, "error", err)
		case err != nil:
			return nil, err
		case ref != "":
			files := c.Labels[projectLabelFiles]
			if _, read := built[files]; !read {
				built[files] = nil
				if texts, all := k.composeFiles(files); all {
					built[files], named[files] = compose.BuiltHere(texts...)
				}
			}
			// The files are those of now, and the container can be older.
			service := c.Labels[serviceLabel]
			here := built[files][service] && builtName(ref, project, service) && (users[ref] == nil || users[ref].built)
			add(ref, project, c.ImageID)
			users[ref].built, users[ref].named = here, users[ref].named || named[files][service]
		}
	}
	rows, err := listProjects(ctx, env.DB)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if withContainers[row.Name] {
			continue
		}
		for _, image := range k.projectImages(ctx, env, row) {
			if ref, ok := imagecheck.Normalize(image); ok {
				add(ref, row.Name)
				users[ref].built = false
			}
		}
	}
	return users, nil
}

// containerRef is c's normalised reference. The Engine lists a container by
// its image ID once its tag moved to another image, so the reference it was
// created from is read from its configuration; "" when that is an ID too.
func (k dk) containerRef(ctx context.Context, c dockerapi.ContainerSummary) (string, error) {
	if ref, ok := imagecheck.Normalize(c.Image); ok {
		return ref, nil
	}
	cj, err := k.d.docker.InspectContainer(ctx, c.ID)
	if err != nil {
		var ae *dockerapi.APIError
		if errors.As(err, &ae) && ae.StatusCode == 404 {
			return "", nil
		}
		return "", engineError("container", c.ID, err)
	}
	ref, _ := imagecheck.Normalize(cj.Config.Image)
	return ref, nil
}

// projectImages returns the images a docker-owned recorded project's
// services name, from `config --format json` after the checks a Compose run
// of the project takes; none when a check or the run fails, since a project
// whose files are gone has nothing to update.
func (k dk) projectImages(ctx context.Context, env core.Env, row projectRow) []string {
	if projectOwnerOf(row.Name, row.Directory) != ownerDocker || strings.HasPrefix(row.Name, "darkpanel") {
		return nil
	}
	if k.checkProjectPaths(row) != nil || k.configHash(row) == "" || engine.CheckComposeRun(k.d.lstat, k.d.readFile) != nil {
		return nil
	}
	res, err := env.Exec.Run(ctx, core.Cmd{Path: composeDockerPath, Args: composeArgs(row, row.Profiles, "config", "--format", "json")})
	if err != nil || res.ExitCode != 0 {
		env.Log.Debug("docker: a project's images could not be listed", "project", row.Name, "error", err, "exit", res.ExitCode)
		return nil
	}
	cfg, err := compose.Parse(res.Stdout)
	if err != nil {
		return nil
	}
	var out []string
	for _, name := range slices.Sorted(maps.Keys(cfg.Services)) {
		if image := cfg.Services[name].Image; image != "" {
			out = append(out, image)
		}
	}
	return out
}

// projectOwnerOf names the module whose action updates the Compose project
// name recorded in dir.
func projectOwnerOf(name, dir string) string {
	switch {
	case strings.HasPrefix(name, databasesProjectPrefix):
		return ownerDatabases
	case projectOwner(dir) == ownerStacks:
		return ownerStacks
	default:
		return ownerDocker
	}
}

// projectUpdatable reports whether the owner of project name updates it:
// every databases and stacks project, and every docker project except
// Darkpanel's own.
func projectUpdatable(name, dir string) bool {
	return projectOwnerOf(name, dir) != ownerDocker || !strings.HasPrefix(name, "darkpanel")
}

type imagesUpdatesHandler struct{ k dk }

func (h imagesUpdatesHandler) Read(ctx context.Context, env core.Env, _ NoInput) (ImageUpdates, error) {
	return h.k.updates(ctx, env)
}

// refState is what the users of a checked reference make of it now.
type refState struct {
	status, digest string
	containers     []string
	projects       map[string]bool
}

// see adds a user's image to s, an outdated one before any other and an unknown
// one before a current one.
func (s *refState) see(status, digest string) {
	if s.status == "" || status == imagecheck.UpdateAvailable && s.status != imagecheck.UpdateAvailable ||
		status == imagecheck.Unknown && s.status == imagecheck.Current {
		s.status, s.digest = status, digest
	}
}

// neverPulled is compose.NeverPulled of the files that a container's label
// names.
func (k dk) neverPulled(label string) map[string]bool {
	files, _ := k.composeFiles(label)
	return compose.NeverPulled(files...)
}

// withoutProfile are the services of p that a run by Darkpanel leaves out: each of
// their profiles is written in the files as it is, and p has none of them.
func (k dk) withoutProfile(p projectRow) map[string]bool {
	for _, path := range k.envFiles(p) {
		if env, err := k.d.readRegular(path, compose.MaxConfigBytes); err != nil || bytes.Contains(env, []byte("COMPOSE_PROFILES")) {
			return nil
		}
	}
	files, _ := k.composeFiles(strings.Join(p.Files, ","))
	out := map[string]bool{}
	for service, profiles := range compose.Profiles(files...) {
		out[service] = !slices.ContainsFunc(profiles, func(name string) bool { return strings.Contains(name, "$") || slices.Contains(p.Profiles, name) })
	}
	return out
}

// composeFiles are the files that a container's label names, without those that
// cannot be read; all is false when there is one.
func (k dk) composeFiles(label string) (files [][]byte, all bool) {
	all = true
	for _, path := range projectSplit(label) {
		if !filepath.IsAbs(path) {
			all = false
			continue
		}
		file, err := k.d.readRegular(path, compose.MaxConfigBytes)
		if err != nil {
			all = false
			continue
		}
		files = append(files, file)
	}
	return files, all
}

// builtName reports whether ref, a normalised reference, is the name that
// Compose gives the image it builds for service of project; releases before 2
// joined the two with _.
func builtName(ref, project, service string) bool {
	return slices.ContainsFunc([]string{"-", "_"}, func(sep string) bool {
		name, ok := imagecheck.Normalize(project + sep + service)
		return ok && name == ref
	})
}

// updates joins the last check with the containers, their images and the
// recorded projects as they are now. It writes nothing and asks no
// registry.
func (k dk) updates(ctx context.Context, env core.Env) (ImageUpdates, error) {
	if err := mayAsk(ctx, env); err != nil {
		return ImageUpdates{}, err
	}
	info, err := k.d.docker.Info(ctx)
	if err != nil {
		return ImageUpdates{}, engineError("engine", "", err)
	}
	st := imagecheck.Store(info)
	containers, err := k.d.docker.ListContainers(ctx, dockerapi.ListContainersOptions{All: true})
	if err != nil {
		return ImageUpdates{}, engineError("containers", "", err)
	}
	slices.SortFunc(containers, func(a, b dockerapi.ContainerSummary) int {
		return strings.Compare(projectContainerName(a.Names), projectContainerName(b.Names))
	})
	checks, err := loadChecks(ctx, env.DB)
	if err != nil {
		return ImageUpdates{}, err
	}
	at, err := lastPass(ctx, env.DB)
	if err != nil {
		return ImageUpdates{}, err
	}
	rows, err := listProjects(ctx, env.DB)
	if err != nil {
		return ImageUpdates{}, err
	}
	out := ImageUpdates{CheckedAt: at, RefusedSignIns: []string{}, References: []ImageReference{}, Projects: []ProjectUpdate{}, Containers: []ContainerUpdate{}}
	signIns, err := k.signIns(env).List(ctx)
	if err != nil {
		return ImageUpdates{}, err
	}
	for _, l := range signIns {
		if l.State == registryauth.Refused {
			out.RefusedSignIns = append(out.RefusedSignIns, l.Registry)
		}
	}
	states := map[string]*refState{}
	for ref := range checks {
		states[ref] = &refState{containers: []string{}, projects: map[string]bool{}}
	}
	projectDigests := map[string]map[string]bool{}
	outdated := func(project, digest string) {
		if projectDigests[project] == nil {
			projectDigests[project] = map[string]bool{}
		}
		projectDigests[project][digest] = true
	}
	made := map[string][]serviceContainer{}
	for _, c := range containers {
		made[c.Labels[projectLabelName]] = append(made[c.Labels[projectLabelName]], serviceContainer{c.Labels, c.State == "running" || c.State == "restarting"})
	}
	left := map[string]map[string]bool{}
	for _, row := range rows {
		if projectOwnerOf(row.Name, row.Directory) == ownerDocker {
			left[row.Name] = k.withoutProfile(row)
		}
	}
	acts, never := map[string]map[string]bool{}, map[string]map[string]bool{}
	for project, cs := range made {
		acts[project] = updatedServices(cs)
	}
	for _, c := range containers {
		name := projectContainerName(c.Names)
		project := c.Labels[projectLabelName]
		files := c.Labels[projectLabelFiles]
		if never[files] == nil {
			never[files] = k.neverPulled(files)
		}
		// No update recreates a container of docker compose run or pulls the image
		// of a service whose files say so or whose profile the project does not have in
		// Darkpanel, and only the owner of a stack or a
		// database recreates one of a service that does not run.
		service := serviceOf(c.Labels)
		updated := project != "" && !strings.EqualFold(c.Labels[oneOffLabel], "true") && !never[files][service] && !left[project][service] &&
			(acts[project][service] || projectOwnerOf(project, c.Labels[projectLabelDir]) != ownerDocker)
		ref, err := k.containerRef(ctx, c)
		switch {
		case unreadable(err):
			// The image ID stands in for the reference, which is not known.
			if ref = c.ImageID; states[ref] == nil {
				checks[ref] = storedCheck{Result: imagecheck.Result{Ref: ref, Status: imagecheck.Unknown, Reason: imagecheck.ReasonUnreadableContainer}}
				states[ref] = &refState{containers: []string{}, projects: map[string]bool{}}
			}
		case err != nil:
			return ImageUpdates{}, err
		}
		cu := ContainerUpdate{Name: name, Ref: ref, Project: project, Updatable: updated && projectUpdatable(project, c.Labels[projectLabelDir])}
		if chk, ok := checks[ref]; ok {
			status, digest, err := chk.Image(ctx, checkEngine{dockerAPI: k.d.docker}, c.ImageID, st)
			switch {
			case unreadable(err):
				status = imagecheck.Unknown
			case err != nil:
				return ImageUpdates{}, engineError("image", c.ImageID, err)
			}
			cu.Status, cu.Update = status, status == imagecheck.UpdateAvailable
			s := states[ref]
			s.see(status, digest)
			s.containers = append(s.containers, name)
			if project != "" {
				s.projects[project] = true
			}
			if cu.Update && updated {
				outdated(project, chk.RegistryDigest)
			}
		}
		out.Containers = append(out.Containers, cu)
	}
	now := k.hostTime(env)
	for _, ref := range slices.Sorted(maps.Keys(checks)) {
		c, s := checks[ref], states[ref]
		// A project without containers starts from the image the tag names.
		idle := slices.DeleteFunc(slices.Clone(c.Projects), func(p string) bool { return len(made[p]) > 0 })
		if len(idle) > 0 || len(s.containers) == 0 {
			status, digest, err := k.taggedImage(ctx, c, st)
			if err != nil {
				return ImageUpdates{}, err
			}
			s.see(status, digest)
			for _, p := range idle {
				s.projects[p] = true
				if status == imagecheck.UpdateAvailable {
					outdated(p, c.RegistryDigest)
				}
			}
		}
		if s.status == imagecheck.Unknown {
			c.Reason = cmp.Or(c.Reason, imagecheck.ReasonUnreadable)
		}
		due := !c.RetryAfter.IsZero() && !now.Before(c.RetryAfter)
		out.RetryDue = out.RetryDue || due
		out.References = append(out.References, ImageReference{
			Ref: ref, Registry: registryauth.Of(ref), Status: s.status, Reason: c.Reason, LocalDigest: s.digest, RegistryDigest: c.RegistryDigest,
			CheckedAt: checkTime(c.CheckedAt), RetryAfter: checkTime(c.RetryAfter), Due: due, Containers: s.containers,
			Projects: append([]string{}, slices.Sorted(maps.Keys(s.projects))...),
		})
	}
	windows, err := projectWindows(ctx, env.DB)
	if err != nil {
		return ImageUpdates{}, err
	}
	locks, err := heldLocks(ctx, env.DB)
	if err != nil {
		return ImageUpdates{}, err
	}
	for _, row := range rows {
		owner, window := projectOwnerOf(row.Name, row.Directory), windows[row.Name]
		pu := ProjectUpdate{
			Project: row.Name, Owner: owner, Target: row.Name, UpdateAvailable: len(projectDigests[row.Name]) > 0,
			WindowStart: window.Start, WindowEnd: window.End, WindowOpen: autoupdate.Open(window, now),
			Digest: strings.Join(slices.Sorted(maps.Keys(projectDigests[row.Name])), ","),
		}
		if owner == ownerDatabases {
			pu.Target = strings.TrimPrefix(row.Name, databasesProjectPrefix)
		}
		a, ok, err := autoupdate.LastAttempt(ctx, env.DB, row.Name)
		if err != nil {
			return ImageUpdates{}, err
		}
		if ok {
			pu.LastAttempt = &a
		}
		held := slices.ContainsFunc(updateLocks(owner, row.Name), func(key string) bool { return locks[key] })
		again, err := registryauth.TryAgain(ctx, env.DB.Read(), a.Code, a.ChangeID)
		if err != nil {
			return ImageUpdates{}, err
		}
		tried := a.Covers(pu.Digest) && !again
		pu.UpdateDue = pu.WindowOpen && pu.Digest != "" && projectUpdatable(row.Name, row.Directory) && !tried && !held &&
			(owner != ownerDocker || len(acts[row.Name]) > 0)
		out.Projects = append(out.Projects, pu)
	}
	return out, nil
}

// updateLocks is every lock key that can keep owner's update of project name
// from starting.
func updateLocks(owner, name string) []string {
	keys := []string{lifecycle.ReserveAll, composeKeyPrefix + name}
	switch owner {
	case ownerDocker:
		keys = append(keys, lockKey)
	case ownerStacks:
		keys = append(keys, "stacks:"+name)
	}
	return keys
}

// heldLocks is every lock key held on the host. A backup run or a change that
// needs a repair holds one for hours, and the controller, which asks for each
// update that is due at every tick, keeps a row for each plan it is given.
func heldLocks(ctx context.Context, db *store.DB) (map[string]bool, error) {
	rows, err := db.Read().QueryContext(ctx, `SELECT key FROM core_locks`)
	if err != nil {
		return nil, fmt.Errorf("docker: read the locks: %w", err)
	}
	defer func() { _ = rows.Close() }()
	held := map[string]bool{}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, fmt.Errorf("docker: read the locks: %w", err)
		}
		held[key] = true
	}
	return held, rows.Err()
}

// taggedImage holds the image c's reference tags now against c. A tag that
// is gone leaves what the check found.
func (k dk) taggedImage(ctx context.Context, c storedCheck, st string) (status, digest string, err error) {
	if c.Status != imagecheck.Current && c.Status != imagecheck.UpdateAvailable {
		return c.Status, c.LocalDigest, nil
	}
	img, err := k.d.docker.InspectImage(ctx, c.Ref)
	if dockerapi.IsNotFound(err) {
		return c.Status, c.LocalDigest, nil
	}
	if err == nil {
		status, digest, err = c.Image(ctx, checkEngine{dockerAPI: k.d.docker}, img.ID, st)
	}
	switch {
	case unreadable(err):
		return imagecheck.Unknown, "", nil
	case err != nil:
		return "", "", engineError("image", c.Ref, err)
	}
	return status, digest, nil
}

// localtimePath names the host's time zone; without it the host is on UTC
// (localtime(5)).
const localtimePath = "/etc/localtime"

// hostTime is the time now on the host's clock. The zone is read each time,
// because Go loads the local one once and the agent outlives a change of it.
func (k dk) hostTime(env core.Env) time.Time {
	now := env.Clock.Now()
	data, err := k.d.readFile(localtimePath)
	if errors.Is(err, fs.ErrNotExist) {
		return now.UTC()
	}
	var zone *time.Location
	if err == nil {
		zone, err = time.LoadLocationFromTZData("Local", data)
	}
	if err != nil {
		env.Log.Warn("docker: the host's time zone cannot be read", "path", localtimePath, "error", err)
		return now
	}
	return now.In(zone)
}

// projectWindows is each project's automatic update window: a database
// instance's from its own setting, every other project's from
// docker.project.autoupdate.
func projectWindows(ctx context.Context, db *store.DB) (map[string]autoupdate.Window, error) {
	windows, err := autoupdate.Windows(ctx, db)
	if err != nil {
		return nil, err
	}
	instances, err := databases.ListInstances(ctx, db)
	if err != nil {
		return nil, err
	}
	for _, inst := range instances {
		windows[databasesProjectPrefix+inst.Name] = autoupdate.Window{Start: inst.AutoUpdateStart, End: inst.AutoUpdateEnd}
	}
	return windows, nil
}

// storedCheck is one docker_image_checks row.
type storedCheck struct {
	imagecheck.Result
	Projects []string
}

func checkTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(projectTimeFormat)
}

func parseCheckTime(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	return time.Parse(projectTimeFormat, s)
}

// loadChecks returns every docker_image_checks row by reference.
func loadChecks(ctx context.Context, db *store.DB) (map[string]storedCheck, error) {
	rows, err := db.Read().QueryContext(ctx, `SELECT ref, status, reason, local_digest, registry_digest, checked_at, retry_after, projects_json, images_json
		FROM docker_image_checks`)
	if err != nil {
		return nil, fmt.Errorf("docker: read image checks: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]storedCheck{}
	for rows.Next() {
		var (
			c                         storedCheck
			checked, retry, p, images string
		)
		if err := rows.Scan(&c.Ref, &c.Status, &c.Reason, &c.LocalDigest, &c.RegistryDigest, &checked, &retry, &p, &images); err != nil {
			return nil, fmt.Errorf("docker: read image checks: %w", err)
		}
		if c.CheckedAt, err = parseCheckTime(checked); err != nil {
			return nil, fmt.Errorf("docker: read image checks: %w", err)
		}
		if c.RetryAfter, err = parseCheckTime(retry); err != nil {
			return nil, fmt.Errorf("docker: read image checks: %w", err)
		}
		if c.Projects, err = projectStrings(p); err != nil {
			return nil, fmt.Errorf("docker: read image checks: %w", err)
		}
		if c.Images, err = projectStrings(images); err != nil {
			return nil, fmt.Errorf("docker: read image checks: %w", err)
		}
		out[c.Ref] = c
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("docker: read image checks: %w", err)
	}
	return out, nil
}

// storeChecks replaces docker_image_checks with results, so a reference no
// longer in use leaves the table, and records when the pass ended, unless
// at is zero. versions are those of the sign-ins at the start of the pass: a
// sign-in that changed since has made the rows of its registry due, and so they
// stay.
func storeChecks(ctx context.Context, env core.Env, results []imagecheck.Result, users map[string]*refUsers, versions map[string]string, at time.Time) error {
	err := env.DB.Write(ctx, func(tx *sql.Tx) error {
		now, err := registryauth.Versions(ctx, tx)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM docker_image_checks`); err != nil {
			return err
		}
		for _, r := range results {
			if registry := registryauth.Of(r.Ref); versions[registry] != now[registry] && r.Status != imagecheck.Pinned && r.Status != imagecheck.Local {
				r.RetryAfter = env.Clock.Now()
			}
			projects, err := projectJSON(append([]string{}, slices.Sorted(maps.Keys(users[r.Ref].projects))...))
			if err != nil {
				return err
			}
			images, err := projectJSON(append([]string{}, r.Images...))
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO docker_image_checks
				(ref, status, reason, local_digest, registry_digest, checked_at, retry_after, projects_json, images_json) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				r.Ref, r.Status, r.Reason, r.LocalDigest, r.RegistryDigest, checkTime(r.CheckedAt), checkTime(r.RetryAfter), projects, images); err != nil {
				return err
			}
		}
		if at.IsZero() {
			return nil
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO docker_image_check_pass (id, at) VALUES (1, ?)
			ON CONFLICT (id) DO UPDATE SET at = excluded.at`, checkTime(at))
		return err
	})
	if err != nil {
		return fmt.Errorf("docker: store image checks: %w", err)
	}
	return nil
}

// lastPass is when the last check ended, "" before the first.
func lastPass(ctx context.Context, db *store.DB) (string, error) {
	var at string
	err := db.Read().QueryRowContext(ctx, `SELECT at FROM docker_image_check_pass WHERE id = 1`).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("docker: read the last image check: %w", err)
	}
	return at, nil
}
