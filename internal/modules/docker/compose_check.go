package docker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/docker/compose"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine"
	"github.com/darkraise/darkpanel/internal/modules/docker/update"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

const (
	// dockerConfigDir is the DOCKER_CONFIG every Compose run uses.
	dockerConfigDir = engine.DockerConfigDir
	// pluginDir is the system directory of the Docker CLI plugins.
	pluginDir = engine.PluginDir
)

const composeDockerPath = "/usr/bin/docker"

var (
	composeProjectPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
	composeProfilePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)
)

// ownedPaths are the host paths the module creates.
func ownedPaths() []core.OwnedPath {
	return []core.OwnedPath{{Path: dockerConfigDir, Kind: core.OwnedManagedDir, Pattern: `^config\.json$`}}
}

// composeRun is a checked project ready for a Compose run.
type composeRun struct {
	Project  projectRow
	EnvFiles []string // envFiles now
	Profiles []string // the input's, else the stored list
	Hash     string   // configHash now
	Changed  bool     // filesChanged now
	Config   compose.Config
	Resolved []byte          // what Config was read from, with the values of env files
	Notes    []core.DiffLine // pathNotes now
}

// composeArgs builds the allowlisted argument vector: compose
// --project-directory, -p, every -f, every --env-file, every --profile, then
// verb.
func composeArgs(p projectRow, profiles []string, verb ...string) []string {
	args := []string{"compose", "--project-directory", p.Directory, "-p", p.Name}
	for _, f := range p.Files {
		args = append(args, "-f", f)
	}
	for _, f := range p.EnvFiles {
		args = append(args, "--env-file", f)
	}
	for _, name := range profiles {
		args = append(args, "--profile", name)
	}
	return append(args, verb...)
}

// refuse is a refusal that committed nothing.
func refuse(code errcode.Code, format string, args ...any) error {
	return core.Definite(errcode.New(code, fmt.Sprintf(format, args...)))
}

func composeUnavailable(format string, args ...any) error {
	return refuse(errcode.DockerComposeUnavailable, format, args...)
}

func composeInvalid(path, msg string) error {
	return core.Definite(&errcode.Error{Code: errcode.InvalidInput, Detail: msg,
		Fields: []errcode.FieldError{{Path: path, Message: msg}}})
}

// prepareCompose runs every check of spec 3 "Validation" for a plan and again
// at apply: the project as its containers have it now, absolute existing paths owned by root or the
// directory's owner with no symlink in any component and, except for
// root-owned sticky ancestors, none writable by group or others, the docker-config
// directory (absent, or holding at most a config.json without credsStore or
// credHelpers and no cli-plugins entry), the plugin directory and
// docker-compose root-owned and not group- or other-writable, current
// containers of the project not owned, `config --format json` run through
// env.Exec and parsed, and compose.Validate, with built for what makes containers and
// so needs the image of a service with a build section. Failures are
// docker.compose_unavailable or docker.owned with the reason.
func (k dk) prepareCompose(ctx context.Context, env core.Env, in ComposeInput, built bool) (composeRun, error) {
	if !composeProjectPattern.MatchString(in.Project) {
		return composeRun{}, composeInvalid("/project", "project must be lowercase letters, digits, - and _, starting with a letter or digit")
	}
	if in.Profiles != nil {
		for i, name := range *in.Profiles {
			if !composeProfilePattern.MatchString(name) {
				return composeRun{}, composeInvalid("/profiles/"+strconv.Itoa(i), "profile must be letters, digits, ., - and _, starting with a letter or digit")
			}
		}
	}
	if strings.HasPrefix(in.Project, "darkpanel") {
		return composeRun{}, refuse(errcode.DockerOwned, "project %s is reserved for Darkpanel", in.Project)
	}

	row, ok, err := k.findProject(ctx, env, in.Project)
	if err != nil {
		return composeRun{}, err
	}
	if !ok {
		return composeRun{}, composeUnavailable("project %s is not known on this host, and no container on it belongs to one of that name", in.Project)
	}
	if owner := projectOwner(row.Directory); owner != "" {
		return composeRun{}, refuse(errcode.DockerOwned, "project %s belongs to module %s", row.Name, owner)
	}

	if err := k.checkProjectPaths(row); err != nil {
		return composeRun{}, err
	}
	hash := k.configHash(row)
	if hash == "" {
		return composeRun{}, composeUnavailable("the files of project %s cannot be read", row.Name)
	}
	if err := engine.CheckComposeRun(k.d.lstat, k.d.readFile); err != nil {
		return composeRun{}, err
	}
	containers, err := k.checkProjectContainers(ctx, row.Name)
	if err != nil {
		return composeRun{}, err
	}

	profiles := row.Profiles
	if in.Profiles != nil {
		profiles = *in.Profiles
	}
	profiles = slices.Clone(profiles)
	if profiles == nil {
		profiles = []string{}
	}

	res, err := env.Exec.Run(ctx, core.Cmd{Path: composeDockerPath, Args: composeArgs(row, profiles, "config", "--format", "json")})
	if err != nil {
		return composeRun{}, fmt.Errorf("docker: run compose config: %w", err)
	}
	if res.ExitCode != 0 {
		if err := k.checkServiceEnvFiles(ctx, env, row, profiles); err != nil {
			return composeRun{}, err
		}
		return composeRun{}, composeUnavailable("%s", composeFailureDetail("config", composeArgs(row, profiles, "config"), res.ExitCode))
	}
	cfg, err := compose.Parse(res.Stdout)
	if err != nil {
		return composeRun{}, core.Definite(errcode.Wrap(errcode.DockerComposeUnavailable, err,
			"the resolved configuration of project "+row.Name+" could not be read"))
	}

	if err := k.validateConfig(ctx, row.Name, cfg, built); err != nil {
		return composeRun{}, err
	}
	notes, err := k.pathNotes(ctx, row, containers)
	if err != nil {
		return composeRun{}, err
	}
	return composeRun{Project: row, EnvFiles: k.envFiles(row), Profiles: profiles, Hash: hash, Changed: k.filesChanged(row, hash), Config: cfg, Resolved: res.Stdout, Notes: notes}, nil
}

// checkServiceEnvFiles names an env_file that a failed `config` needs for a
// service and that is gone or cannot be read, and is nil when it finds none. It
// has the project's files read without interpolation, so a path is only what
// they write: one that holds a variable is not named.
func (k dk) checkServiceEnvFiles(ctx context.Context, env core.Env, p projectRow, profiles []string) error {
	res, err := env.Exec.Run(ctx, core.Cmd{Path: composeDockerPath, Args: composeArgs(p, profiles, "config", "--format", "json", "--no-interpolate")})
	var cfg struct {
		Services map[string]struct {
			Profiles []string `json:"profiles"`
			EnvFile  []struct {
				Path     string `json:"path"`
				Required bool   `json:"required"`
			} `json:"env_file"`
		} `json:"services"`
	}
	if err != nil || json.Unmarshal(res.Stdout, &cfg) != nil {
		return nil
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.Services)) {
		s := cfg.Services[name]
		if len(s.Profiles) > 0 && !slices.ContainsFunc(s.Profiles, func(p string) bool { return slices.Contains(profiles, p) }) {
			continue
		}
		for _, f := range s.EnvFile {
			if !filepath.IsAbs(f.Path) || strings.Contains(f.Path, "$") {
				continue
			}
			err := k.d.tryOpen(f.Path)
			switch missing := errors.Is(err, fs.ErrNotExist); {
			case err == nil, missing && !f.Required:
			case missing:
				return composeUnavailable("env file %s of service %s does not exist", f.Path, name)
			default:
				return core.Definite(errcode.Wrap(errcode.DockerComposeUnavailable, err, "env file "+f.Path+" of service "+name+" cannot be read"))
			}
		}
	}
	return nil
}

// checkProjectPaths checks the project's directory, Compose files and env
// files (envFiles). Compose runs as root and reads these files, so a path through a
// symlink, or a file another user can replace, would let that user choose
// what root runs. The owner of an ancestor directory can rename what it
// holds and put their own in its place, so every ancestor is owned by root
// or by the project directory's owner, whose files are trusted already.
func (k dk) checkProjectPaths(p projectRow) error {
	err := k.checkPaths(p)
	if len(p.Files) == 0 {
		return err
	}
	for _, path := range append([]string{p.Directory}, p.Files...) {
		if _, gone := k.d.lstat(path); err != nil && errors.Is(gone, fs.ErrNotExist) {
			return composeUnavailable("%s; when the project was moved or this file was taken away, run docker compose -p %s up -d --force-recreate once in the project's directory, with each -f it was started with", errcode.From(err).Detail, update.ShellWords([]string{p.Name}))
		}
	}
	var first writableError
	if !errors.As(err, &first) {
		return err
	}
	var all []string
	for _, path := range slices.Concat([]string{p.Directory}, p.Files, k.envFiles(p)) {
		for _, at := range pathsTo(path) {
			if info, err := k.d.lstat(at); err == nil && info.Mode()&fs.ModeSymlink == 0 && othersWrite(at, info, at == path) && !slices.Contains(all, at) {
				all = append(all, at)
			}
		}
	}
	return composeUnavailable("%s is writable by its group or others; run chmod go-w %s to take that away", first.path, update.ShellWords(all))
}

// writableError is of a path that its group or others can write.
type writableError struct{ path string }

func (e writableError) Error() string { return e.path + " is writable by its group or others" }

// othersWrite reports whether the group or others can write path, or, when it is
// not the last of a checked one, can put another in the place of what it holds.
func othersWrite(path string, info fs.FileInfo, last bool) bool {
	uid, err := engine.FileOwner(path, info)
	return info.Mode().Perm()&0o022 != 0 && (last || info.Mode()&fs.ModeSticky == 0 || err != nil || uid != 0)
}

// pathsTo are the paths on the way to path, itself the last, without the root.
func pathsTo(path string) []string {
	var paths []string
	for i := 1; i <= len(path); i++ {
		if i == len(path) || path[i] == '/' {
			paths = append(paths, path[:i])
		}
	}
	return paths
}

func (k dk) checkPaths(p projectRow) error {
	if len(p.Files) == 0 {
		return composeUnavailable("project %s records no Compose file; start it on the host once with docker compose up -d in the directory of its file", p.Name)
	}
	dir, ancestors, err := k.composeLstatPath(p.Directory)
	if err != nil {
		return err
	}
	if !dir.IsDir() {
		return composeUnavailable("%s is not a directory", p.Directory)
	}
	dirOwner, err := engine.FileOwner(p.Directory, dir)
	if err != nil {
		return err
	}
	trusted := func(ancestors []composeAncestor) error {
		for _, a := range ancestors {
			if a.uid != 0 && a.uid != dirOwner {
				return composeUnavailable("%s is owned by uid %d, not root or the project directory's owner; give it to one of them with chown", a.path, a.uid)
			}
		}
		return nil
	}
	if err := trusted(ancestors); err != nil {
		return err
	}
	for _, path := range slices.Concat(p.Files, k.envFiles(p)) {
		info, ancestors, err := k.composeLstatPath(path)
		if err != nil {
			return err
		}
		if err := trusted(ancestors); err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return composeUnavailable("%s is not a regular file", path)
		}
		uid, err := engine.FileOwner(path, info)
		if err != nil {
			return err
		}
		if uid != 0 && uid != dirOwner {
			return composeUnavailable("%s is owned by uid %d, not root or the directory's owner; give it to one of them with chown", path, uid)
		}
	}
	return nil
}

// composeAncestor is a directory above a checked path and its owner.
type composeAncestor struct {
	path string
	uid  uint32
}

// composeLstatPath refuses a path that is not absolute and clean, has a
// missing or symlinked component, or has a component its group or others can
// write, and returns the path's own information and its ancestors' owners. A
// writable ancestor would let another user rename the project away and put
// their own in its place; only a root-owned sticky ancestor, such as /tmp,
// prevents that.
func (k dk) composeLstatPath(path string) (fs.FileInfo, []composeAncestor, error) {
	if !filepath.IsAbs(path) {
		return nil, nil, composeUnavailable("%s is not absolute", path)
	}
	if filepath.Clean(path) != path {
		return nil, nil, composeUnavailable("%s is not a clean path", path)
	}
	prefixes := pathsTo(path)
	var info fs.FileInfo
	var ancestors []composeAncestor
	for i, prefix := range prefixes {
		var err error
		info, err = k.d.lstat(prefix)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil, composeUnavailable("%s does not exist", prefix)
		}
		if err != nil {
			return nil, nil, fmt.Errorf("docker: check %s: %w", prefix, err)
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return nil, nil, composeUnavailable("%s is a symlink; put what it leads to in its place", prefix)
		}
		last := i == len(prefixes)-1
		if !last {
			uid, err := engine.FileOwner(prefix, info)
			if err != nil {
				return nil, nil, err
			}
			ancestors = append(ancestors, composeAncestor{path: prefix, uid: uid})
		}
		if othersWrite(prefix, info, last) {
			return nil, nil, writableError{prefix}
		}
	}
	return info, ancestors, nil
}

// checkProjectContainers refuses a project one of whose current containers
// another module manages, and returns them.
func (k dk) checkProjectContainers(ctx context.Context, project string) ([]dockerapi.ContainerSummary, error) {
	cs, err := k.d.docker.ListContainers(ctx, dockerapi.ListContainersOptions{
		All:     true,
		Filters: dockerapi.Filters{"label": {projectLabelName + "=" + project}},
	})
	if err != nil {
		return nil, engineError("project", project, err)
	}
	for _, c := range cs {
		// The daemon's filter is not relied on.
		if c.Labels[projectLabelName] != project {
			continue
		}
		name := c.ID
		if len(c.Names) > 0 {
			name = strings.TrimPrefix(c.Names[0], "/")
		}
		if err := refuseOwned("container", name, c.Labels); err != nil {
			return nil, err
		}
	}
	return cs, nil
}

// validateConfig applies compose.Validate with the Engine's answers. An
// Engine error is answered as absent and returned afterwards in preference to
// Validate's result, so an outage neither passes nor fails a project. Without built,
// the image of a service that is built may be missing.
func (k dk) validateConfig(ctx context.Context, project string, cfg compose.Config, built bool) error {
	var (
		engineErr        error
		errKind, errName string
	)
	remember := func(kind, name string, err error) {
		if engineErr == nil {
			engineErr, errKind, errName = err, kind, name
		}
	}
	facts := compose.Facts{
		ImagePresent: func(ref string) bool {
			if !built {
				return true
			}
			_, err := k.d.docker.InspectImage(ctx, ref)
			if err != nil && !dockerapi.IsNotFound(err) {
				remember("image", ref, err)
			}
			return err == nil
		},
		Owner: func(kind, name string) string {
			labels, err := k.composeObjectLabels(ctx, kind, name)
			if err != nil {
				remember(kind, name, err)
				return ""
			}
			return ownerOf(labels)
		},
	}
	err := compose.Validate(project, cfg, facts)
	if engineErr != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	if engineErr != nil {
		return validationEngineError(errKind, composeKey(project, cfg, errKind, errName), engineErr)
	}
	return core.Definite(err)
}

// validationEngineError keeps no cause: the Engine's errors quote the image
// reference or object name, which Compose may have interpolated from the
// project's environment.
func validationEngineError(kind, key string, err error) error {
	checking := "an object of kind " + kind
	if key != "" {
		checking = "the " + kind + " of " + key
	}
	var (
		ae *dockerapi.APIError
		se *json.SyntaxError
		te *json.UnmarshalTypeError
		ue *url.Error
	)
	switch {
	case errors.Is(err, dockerapi.ErrUnavailable), errors.As(err, &ue):
	case errors.As(err, &ae):
		return errcode.New(errcode.Unavailable, fmt.Sprintf("the Docker Engine answered HTTP %d while checking %s", ae.StatusCode, checking))
	case errors.As(err, &se), errors.As(err, &te), errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return errcode.New(errcode.Unavailable, "the Docker Engine gave an answer that did not decode while checking "+checking)
	}
	return errcode.New(errcode.DockerEngineUnavailable, "the Docker Engine is not reachable")
}

// composeKey returns the key in cfg of the object of kind that compose.Validate
// asked the Engine about by name, "" when none matches.
func composeKey(project string, cfg compose.Config, kind, name string) string {
	services := slices.Sorted(maps.Keys(cfg.Services))
	switch kind {
	case "image":
		for _, key := range services {
			s := cfg.Services[key]
			if s.Build && compose.ImageName(project, key, s) == name {
				return key
			}
		}
	case "container":
		for _, key := range services {
			s := cfg.Services[key]
			if s.ContainerName == name || slices.Contains(s.ContainerRefs, name) {
				return key
			}
		}
	case "network", "volume":
		objects := cfg.Networks
		if kind == "volume" {
			objects = cfg.Volumes
		}
		for _, key := range slices.Sorted(maps.Keys(objects)) {
			resolved := objects[key].Name
			if resolved == "" {
				resolved = project + "_" + key
			}
			if resolved == name {
				return key
			}
		}
	}
	return ""
}

// composeObjectLabels returns the labels of the Engine object of kind named
// name, nil when there is none.
func (k dk) composeObjectLabels(ctx context.Context, kind, name string) (map[string]string, error) {
	switch kind {
	case "container":
		cs, err := k.d.docker.ListContainers(ctx, dockerapi.ListContainersOptions{All: true})
		if err != nil {
			return nil, err
		}
		var prefixed []map[string]string
		for _, c := range cs {
			if c.ID == name || slices.Contains(c.Names, "/"+name) {
				return c.Labels, nil
			}
			if strings.HasPrefix(c.ID, name) {
				prefixed = append(prefixed, c.Labels)
			}
		}
		// The Engine also takes a prefix of an id; of several containers
		// it could name, an owned one decides.
		for _, labels := range prefixed {
			if ownerOf(labels) != "" {
				return labels, nil
			}
		}
		if len(prefixed) > 0 {
			return prefixed[0], nil
		}
		return nil, nil
	case "network":
		ns, err := k.d.docker.ListNetworks(ctx, dockerapi.Filters{"name": {name}})
		if err != nil {
			return nil, err
		}
		for _, n := range ns {
			if n.Name == name {
				return n.Labels, nil
			}
		}
		return nil, nil
	case "volume":
		v, err := k.d.docker.InspectVolume(ctx, name)
		if dockerapi.IsNotFound(err) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		return v.Labels, nil
	default:
		return nil, fmt.Errorf("docker: no owner lookup for %s %s", kind, name)
	}
}

// composeFailureDetail describes a Compose command that exited non-zero by
// its verb and exit status, and names the exact command, args without the
// program path, that the operator can run on the host to see why. Compose's
// diagnostics can quote values it resolved from env files, so none of its
// output is ever reported.
func composeFailureDetail(verb string, args []string, exit int) string {
	return "the docker compose " + verb + " command failed with exit status " + strconv.Itoa(exit) + update.SeeWhy + update.HostCommand(args)
}

// planCompose is planFiles with the hash change of the files, when they changed
// since the last run, which the action records anew.
func planCompose(r composeRun, verb string) []core.DiffLine {
	lines := planFiles(r, verb)
	if r.Changed {
		lines = append(lines,
			core.DiffLine{Op: "-", Text: "config hash " + composeShortHash(r.Project.RunHash)},
			core.DiffLine{Op: "+", Text: "config hash " + composeShortHash(r.Hash)})
	}
	return lines
}

// planKept is planFiles of a run that does not give the containers what the
// project's files declare, with what does when those changed since.
func planKept(r composeRun, verb, run string) []core.DiffLine {
	lines := planFiles(r, verb)
	if r.Changed {
		lines = append(lines, core.DiffLine{Op: " ", Text: "the project's files changed since Darkpanel last ran them: docker.compose.up applies them, not " + run})
	}
	return lines
}

// planFiles renders the diff every Compose action shows: "runs the project's
// Compose file as root", the verb, the files and the profiles.
func planFiles(r composeRun, verb string) []core.DiffLine {
	p := r.Project
	lines := []core.DiffLine{
		{Op: " ", Text: "runs the project's Compose file as root"},
		{Op: "+", Text: "docker compose " + verb + " for project " + p.Name},
		{Op: " ", Text: "directory " + p.Directory},
	}
	for _, f := range p.Files {
		lines = append(lines, core.DiffLine{Op: " ", Text: "file " + f})
	}
	for _, f := range r.EnvFiles {
		lines = append(lines, core.DiffLine{Op: " ", Text: "env file " + f})
	}
	lines = append(lines, r.Notes...)
	for _, name := range r.Profiles {
		lines = append(lines, core.DiffLine{Op: " ", Text: "profile " + name})
	}
	return lines
}

func composeShortHash(h string) string { return h[:min(12, len(h))] }
