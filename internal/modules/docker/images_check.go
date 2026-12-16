package docker

import (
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
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/modules/databases"
	"github.com/darkraise/darkpanel/internal/modules/docker/autoupdate"
	"github.com/darkraise/darkpanel/internal/modules/docker/compose"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine"
	"github.com/darkraise/darkpanel/internal/modules/docker/imagecheck"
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
	Force bool `json:"force,omitempty" jsonschema_description:"Ask the registry for every reference now, as Check now does; without it a reference asks at most once a day, and a rate-limited one waits 6 hours."`
}

// ImageUpdates is what docker.images.check and docker.images.updates answer.
type ImageUpdates struct {
	CheckedAt  string            `json:"checkedAt" jsonschema_description:"When the last check ended; empty before the first."`
	References []ImageReference  `json:"references" jsonschema_description:"Each image reference the last check found in use, ordered by reference."`
	Projects   []ProjectUpdate   `json:"projects" jsonschema_description:"Each recorded Compose project, ordered by name."`
	Containers []ContainerUpdate `json:"containers" jsonschema_description:"Each container, running or stopped, ordered by name."`
}

// ImageReference is one reference's last check.
type ImageReference struct {
	Ref            string   `json:"ref" jsonschema_description:"The reference in Docker's familiar form, with its tag."`
	Status         string   `json:"status" jsonschema:"enum=current,enum=update_available,enum=pinned,enum=local,enum=unknown"`
	Reason         string   `json:"reason,omitempty" jsonschema:"enum=,enum=needs registry sign-in,enum=not found,enum=rate limited,enum=unreachable" jsonschema_description:"Why the status is unknown."`
	LocalDigest    string   `json:"localDigest,omitempty" jsonschema_description:"The local image's digest that the check compares."`
	RegistryDigest string   `json:"registryDigest,omitempty" jsonschema_description:"The digest the registry served for the reference."`
	CheckedAt      string   `json:"checkedAt" jsonschema_description:"When the registry was last asked, or a pinned or local image last checked."`
	RetryAfter     string   `json:"retryAfter,omitempty" jsonschema_description:"When a rate-limited reference is asked again."`
	Containers     []string `json:"containers" jsonschema_description:"The containers that use the reference."`
	Projects       []string `json:"projects" jsonschema_description:"The Compose projects whose services use the reference."`
}

// ProjectUpdate is one recorded Compose project's update state.
type ProjectUpdate struct {
	Project         string              `json:"project"`
	Owner           string              `json:"owner" jsonschema:"enum=docker,enum=stacks,enum=databases" jsonschema_description:"The module whose action updates the project."`
	Target          string              `json:"target" jsonschema_description:"What the owner's update action names: the project, the stack or the database instance."`
	UpdateAvailable bool                `json:"updateAvailable" jsonschema_description:"A reference one of the project's services uses has an update available."`
	WindowStart     string              `json:"windowStart" jsonschema_description:"The start of the project's daily automatic update window, HH:MM on the host's clock; empty when off."`
	WindowEnd       string              `json:"windowEnd" jsonschema_description:"The end of that window, on the next day when before the start; empty when off."`
	WindowOpen      bool                `json:"windowOpen" jsonschema_description:"The project's automatic update window is open now on the host's clock."`
	Digest          string              `json:"digest" jsonschema_description:"The registry digests of the project's references with an update available, sorted and joined by commas; empty when none."`
	UpdateDue       bool                `json:"updateDue" jsonschema_description:"An automatic update is due: the window is open, an update is available and no automatic attempt was made for these digests."`
	LastAttempt     *autoupdate.Attempt `json:"lastAttempt" jsonschema:"nullable" jsonschema_description:"The project's last automatic update; null when none."`
}

// ContainerUpdate is one container's update state.
type ContainerUpdate struct {
	Name      string `json:"name"`
	Ref       string `json:"ref" jsonschema_description:"The container's image reference; empty when it names its image by ID only."`
	Project   string `json:"project,omitempty" jsonschema_description:"The Compose project the container belongs to."`
	Status    string `json:"status" jsonschema:"enum=,enum=current,enum=update_available,enum=pinned,enum=local,enum=unknown" jsonschema_description:"The reference's status; empty when the last check did not see it."`
	Update    bool   `json:"update" jsonschema_description:"The container's reference has an update available."`
	Updatable bool   `json:"updatable" jsonschema_description:"An action can update the container: it belongs to a Compose project its owner updates. A container started outside Compose is reported only."`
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

type imagesCheckHandler struct{ k dk }

// Read checks each reference in use, writes the answers to
// docker_image_checks and answers what docker.images.updates would. A
// reference that ran out of time keeps its last row.
func (h imagesCheckHandler) Read(ctx context.Context, env core.Env, in ImagesCheckInput) (ImageUpdates, error) {
	k := h.k
	info, err := k.d.docker.Info(ctx)
	if err != nil {
		return ImageUpdates{}, engineError("engine", "", err)
	}
	st := imagecheck.Store(info)
	containers, err := k.d.docker.ListContainers(ctx, dockerapi.ListContainersOptions{All: true})
	if err != nil {
		return ImageUpdates{}, engineError("containers", "", err)
	}
	now := env.Clock.Now()
	if err := discoverProjects(ctx, env.DB, now, containers); err != nil {
		return ImageUpdates{}, err
	}
	users, err := k.referenceUsers(ctx, env, containers)
	if err != nil {
		return ImageUpdates{}, err
	}
	prev, err := loadChecks(ctx, env.DB)
	if err != nil {
		return ImageUpdates{}, err
	}
	var results []imagecheck.Result
	for _, ref := range slices.Sorted(maps.Keys(users)) {
		p, ok := prev[ref]
		r, present, err := imagecheck.Check(ctx, k.d.docker, ref, st, p.Result, ok, now, in.Force)
		if err != nil {
			if ctx.Err() != nil {
				if ok {
					results = append(results, p.Result)
				}
				continue
			}
			return ImageUpdates{}, engineError("image", ref, err)
		}
		if present {
			results = append(results, r)
		}
	}
	if err := storeChecks(context.WithoutCancel(ctx), env.DB, results, users, now); err != nil {
		return ImageUpdates{}, err
	}
	return k.updates(context.WithoutCancel(ctx), env)
}

// referenceUsers returns each normalised reference the containers and the
// container-less recorded projects use, with the projects that use it.
func (k dk) referenceUsers(ctx context.Context, env core.Env, containers []dockerapi.ContainerSummary) (map[string]map[string]bool, error) {
	users := map[string]map[string]bool{}
	add := func(ref, project string) {
		if users[ref] == nil {
			users[ref] = map[string]bool{}
		}
		if project != "" {
			users[ref][project] = true
		}
	}
	withContainers := map[string]bool{}
	for _, c := range containers {
		project := c.Labels[projectLabelName]
		withContainers[project] = true
		ref, err := k.containerRef(ctx, c)
		if err != nil {
			return nil, err
		}
		if ref != "" {
			add(ref, project)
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

// updates joins the last check with the containers and recorded projects
// as they are now. It writes nothing and asks no registry.
func (k dk) updates(ctx context.Context, env core.Env) (ImageUpdates, error) {
	containers, err := k.d.docker.ListContainers(ctx, dockerapi.ListContainersOptions{All: true})
	if err != nil {
		return ImageUpdates{}, engineError("containers", "", err)
	}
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
	out := ImageUpdates{CheckedAt: at, References: []ImageReference{}, Projects: []ProjectUpdate{}, Containers: []ContainerUpdate{}}
	refContainers := map[string][]string{}
	refProjects := map[string]map[string]bool{}
	for ref, c := range checks {
		refProjects[ref] = map[string]bool{}
		for _, p := range c.Projects {
			refProjects[ref][p] = true
		}
	}
	projectDigests := map[string]map[string]bool{}
	for _, c := range containers {
		name := projectContainerName(c.Names)
		project := c.Labels[projectLabelName]
		ref, err := k.containerRef(ctx, c)
		if err != nil {
			return ImageUpdates{}, err
		}
		cu := ContainerUpdate{Name: name, Ref: ref, Project: project,
			Updatable: project != "" && projectUpdatable(project, c.Labels[projectLabelDir])}
		if chk, ok := checks[ref]; ok {
			cu.Status = chk.Status
			cu.Update = chk.Status == imagecheck.UpdateAvailable
			refContainers[ref] = append(refContainers[ref], name)
			if project != "" {
				refProjects[ref][project] = true
			}
		}
		out.Containers = append(out.Containers, cu)
	}
	slices.SortFunc(out.Containers, func(a, b ContainerUpdate) int { return strings.Compare(a.Name, b.Name) })
	for _, ref := range slices.Sorted(maps.Keys(checks)) {
		c := checks[ref]
		names := refContainers[ref]
		slices.Sort(names)
		if names == nil {
			names = []string{}
		}
		projects := slices.Sorted(maps.Keys(refProjects[ref]))
		if projects == nil {
			projects = []string{}
		}
		if c.Status == imagecheck.UpdateAvailable {
			for _, p := range projects {
				if projectDigests[p] == nil {
					projectDigests[p] = map[string]bool{}
				}
				projectDigests[p][c.RegistryDigest] = true
			}
		}
		out.References = append(out.References, ImageReference{
			Ref: ref, Status: c.Status, Reason: c.Reason, LocalDigest: c.LocalDigest, RegistryDigest: c.RegistryDigest,
			CheckedAt: checkTime(c.CheckedAt), RetryAfter: checkTime(c.RetryAfter), Containers: names, Projects: projects,
		})
	}
	windows, err := projectWindows(ctx, env.DB)
	if err != nil {
		return ImageUpdates{}, err
	}
	now := env.Clock.Now()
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
		pu.UpdateDue = pu.WindowOpen && pu.Digest != "" && projectUpdatable(row.Name, row.Directory) && (!ok || a.Digest != pu.Digest)
		out.Projects = append(out.Projects, pu)
	}
	return out, nil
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
	rows, err := db.Read().QueryContext(ctx, `SELECT ref, status, reason, local_digest, registry_digest, checked_at, retry_after, projects_json
		FROM docker_image_checks`)
	if err != nil {
		return nil, fmt.Errorf("docker: read image checks: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]storedCheck{}
	for rows.Next() {
		var (
			c                 storedCheck
			checked, retry, p string
		)
		if err := rows.Scan(&c.Ref, &c.Status, &c.Reason, &c.LocalDigest, &c.RegistryDigest, &checked, &retry, &p); err != nil {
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
		out[c.Ref] = c
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("docker: read image checks: %w", err)
	}
	return out, nil
}

// storeChecks replaces docker_image_checks with results, so a reference no
// longer in use leaves the table, and records the pass's time.
func storeChecks(ctx context.Context, db *store.DB, results []imagecheck.Result, users map[string]map[string]bool, at time.Time) error {
	err := db.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM docker_image_checks`); err != nil {
			return err
		}
		for _, r := range results {
			projects, err := json.Marshal(slices.Sorted(maps.Keys(users[r.Ref])))
			if err != nil {
				return err
			}
			if string(projects) == "null" {
				projects = []byte("[]")
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO docker_image_checks
				(ref, status, reason, local_digest, registry_digest, checked_at, retry_after, projects_json) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
				r.Ref, r.Status, r.Reason, r.LocalDigest, r.RegistryDigest, checkTime(r.CheckedAt), checkTime(r.RetryAfter), string(projects)); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO docker_image_check_pass (id, at) VALUES (1, ?)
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
