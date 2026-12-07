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
	"syscall"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/docker/compose"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

const (
	// dockerConfigDir is the DOCKER_CONFIG every Compose run uses, so no
	// user's credential helpers or CLI plugins take part in a root run.
	dockerConfigDir = "/var/lib/darkpanel/agent/docker-config"
	// pluginDir is the system directory of the Docker CLI plugins.
	pluginDir = engine.PluginDir
)

const composeDockerPath = "/usr/bin/docker"

var (
	composeProjectPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
	composeProfilePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)
	// composeConfigMembers are the config.json members that make the Docker
	// CLI run a program of the file's choosing.
	composeConfigMembers = []string{"credsStore", "credHelpers", "cliPluginsExtraDirs"}
)

// ownedPaths are the host paths the module creates.
func ownedPaths() []core.OwnedPath {
	return []core.OwnedPath{{Path: dockerConfigDir, Kind: core.OwnedManagedDir, Pattern: `^config\.json$`}}
}

// composeRun is a checked project ready for a Compose run.
type composeRun struct {
	Project  projectRow
	Profiles []string // the input's, else the stored list
	Hash     string   // configHash now
	Config   compose.Config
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
// at apply: the stored project, absolute existing paths owned by root or the
// directory's owner with no symlink in any component and, except for
// root-owned sticky ancestors, none writable by group or others, the docker-config
// directory (absent, or holding at most a config.json without credsStore or
// credHelpers and no cli-plugins entry), the plugin directory and
// docker-compose root-owned and not group- or other-writable, current
// containers of the project not owned, `config --format json` run through
// env.Exec and parsed, and compose.Validate. Failures are
// docker.compose_unavailable or docker.owned with the reason.
func (k dk) prepareCompose(ctx context.Context, env core.Env, in ComposeInput) (composeRun, error) {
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

	row, ok, err := loadProject(ctx, env.DB, in.Project)
	if err != nil {
		return composeRun{}, err
	}
	if !ok {
		return composeRun{}, composeUnavailable("project %s is not known on this host; start it once so that discovery records it", in.Project)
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
	if err := k.checkDockerConfig(); err != nil {
		return composeRun{}, err
	}
	if err := k.checkPlugins(); err != nil {
		return composeRun{}, err
	}
	if err := k.checkProjectContainers(ctx, row.Name); err != nil {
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
		return composeRun{}, composeUnavailable("%s", composeFailureDetail("config", composeArgs(row, profiles, "config"), res.ExitCode))
	}
	cfg, err := compose.Parse(res.Stdout)
	if err != nil {
		return composeRun{}, core.Definite(errcode.Wrap(errcode.DockerComposeUnavailable, err,
			"the resolved configuration of project "+row.Name+" could not be read"))
	}

	if err := k.validateConfig(ctx, row.Name, cfg); err != nil {
		return composeRun{}, err
	}
	return composeRun{Project: row, Profiles: profiles, Hash: hash, Config: cfg}, nil
}

// checkProjectPaths checks the project's directory, Compose files and env
// files. Compose runs as root and reads these files, so a path through a
// symlink, or a file another user can replace, would let that user choose
// what root runs. The owner of an ancestor directory can rename what it
// holds and put their own in its place, so every ancestor is owned by root
// or by the project directory's owner, whose files are trusted already.
func (k dk) checkProjectPaths(p projectRow) error {
	if len(p.Files) == 0 {
		return composeUnavailable("project %s records no Compose file", p.Name)
	}
	dir, ancestors, err := k.composeLstatPath(p.Directory)
	if err != nil {
		return err
	}
	if !dir.IsDir() {
		return composeUnavailable("%s is not a directory", p.Directory)
	}
	dirOwner, err := composeOwner(p.Directory, dir)
	if err != nil {
		return err
	}
	trusted := func(ancestors []composeAncestor) error {
		for _, a := range ancestors {
			if a.uid != 0 && a.uid != dirOwner {
				return composeUnavailable("%s is owned by uid %d, not root or the project directory's owner", a.path, a.uid)
			}
		}
		return nil
	}
	if err := trusted(ancestors); err != nil {
		return err
	}
	for _, path := range append(slices.Clone(p.Files), p.EnvFiles...) {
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
		uid, err := composeOwner(path, info)
		if err != nil {
			return err
		}
		if uid != 0 && uid != dirOwner {
			return composeUnavailable("%s is owned by uid %d, not root or the directory's owner", path, uid)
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
	prefixes := []string{"/"}
	if path != "/" {
		prefixes = nil
		for i := 1; i <= len(path); i++ {
			if i == len(path) || path[i] == '/' {
				prefixes = append(prefixes, path[:i])
			}
		}
	}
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
			return nil, nil, composeUnavailable("%s is a symlink", prefix)
		}
		last := i == len(prefixes)-1
		var uid uint32
		if !last {
			if uid, err = composeOwner(prefix, info); err != nil {
				return nil, nil, err
			}
			ancestors = append(ancestors, composeAncestor{path: prefix, uid: uid})
		}
		if info.Mode().Perm()&0o022 == 0 || !last && info.Mode()&fs.ModeSticky != 0 && uid == 0 {
			continue
		}
		return nil, nil, composeUnavailable("%s is writable by its group or others", prefix)
	}
	return info, ancestors, nil
}

// composeOwner is the uid that owns path.
func composeOwner(path string, info fs.FileInfo) (uint32, error) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, composeUnavailable("%s has no readable owner", path)
	}
	return st.Uid, nil
}

// checkDockerConfig checks the DOCKER_CONFIG of the runs. It may be absent,
// because the first run creates it; a credential helper, a plugin directory
// or a cli-plugins entry there would make the root CLI run another program.
func (k dk) checkDockerConfig() error {
	info, err := k.d.lstat(dockerConfigDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("docker: check %s: %w", dockerConfigDir, err)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return composeUnavailable("%s is a symlink", dockerConfigDir)
	}
	if !info.IsDir() {
		return composeUnavailable("%s is not a directory", dockerConfigDir)
	}
	uid, err := composeOwner(dockerConfigDir, info)
	if err != nil {
		return err
	}
	if uid != 0 {
		return composeUnavailable("%s is owned by uid %d, not root", dockerConfigDir, uid)
	}

	plugins := dockerConfigDir + "/cli-plugins"
	_, err = k.d.lstat(plugins)
	if err == nil {
		return composeUnavailable("%s must not exist", plugins)
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("docker: check %s: %w", plugins, err)
	}

	cfgPath := dockerConfigDir + "/config.json"
	data, err := k.d.readFile(cfgPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return core.Definite(errcode.Wrap(errcode.DockerComposeUnavailable, err, cfgPath+" cannot be read"))
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(data, &members); err != nil || members == nil {
		return composeUnavailable("%s is not a JSON object", cfgPath)
	}
	for _, name := range composeConfigMembers {
		for key := range members {
			// The Docker CLI decodes config.json with encoding/json, which
			// matches member names without regard to case.
			if strings.EqualFold(key, name) {
				return composeUnavailable("%s must not set %s", cfgPath, name)
			}
		}
	}
	return nil
}

// shadowPluginDirs are the system plugin directories the Docker CLI searches
// before pluginDir; it runs the first docker-compose it finds.
var shadowPluginDirs = []string{"/usr/local/lib/docker/cli-plugins", "/usr/local/libexec/docker/cli-plugins", "/usr/lib/docker/cli-plugins"}

// checkPlugins checks the plugin directory and the Compose plugin, which the
// root CLI runs: only root may be able to replace either. Every system plugin
// directory the CLI searches first must hold no docker-compose and, when it
// exists, be root-owned and closed to its group and others, so that no other
// user can place a docker-compose there that the CLI would run first.
func (k dk) checkPlugins() error {
	for _, dir := range shadowPluginDirs {
		_, err := k.d.lstat(dir + "/docker-compose")
		if err == nil {
			return composeUnavailable("%s/docker-compose exists; the Docker CLI would run it instead of %s/docker-compose", dir, pluginDir)
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("docker: check %s/docker-compose: %w", dir, err)
		}
		_, err = k.d.lstat(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("docker: check %s: %w", dir, err)
		}
		if err = k.composeSystemPath(dir, true, ""); err != nil {
			return err
		}
	}
	if err := k.composeSystemPath(pluginDir, true, ""); err != nil {
		return err
	}
	return k.composeSystemPath(pluginDir+"/docker-compose", false, "; install the Docker Compose plugin")
}

func (k dk) composeSystemPath(path string, dir bool, missingHint string) error {
	info, err := k.d.lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return composeUnavailable("%s does not exist%s", path, missingHint)
	}
	if err != nil {
		return fmt.Errorf("docker: check %s: %w", path, err)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return composeUnavailable("%s is a symlink", path)
	}
	if dir && !info.IsDir() {
		return composeUnavailable("%s is not a directory", path)
	}
	if !dir && !info.Mode().IsRegular() {
		return composeUnavailable("%s is not a regular file", path)
	}
	uid, err := composeOwner(path, info)
	if err != nil {
		return err
	}
	if uid != 0 {
		return composeUnavailable("%s is owned by uid %d, not root", path, uid)
	}
	if info.Mode().Perm()&0o022 != 0 {
		return composeUnavailable("%s is writable by its group or others", path)
	}
	return nil
}

// checkProjectContainers refuses a project one of whose current containers
// another module manages.
func (k dk) checkProjectContainers(ctx context.Context, project string) error {
	cs, err := k.d.docker.ListContainers(ctx, dockerapi.ListContainersOptions{
		All:     true,
		Filters: dockerapi.Filters{"label": {projectLabelName + "=" + project}},
	})
	if err != nil {
		return engineError("project", project, err)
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
			return err
		}
	}
	return nil
}

// validateConfig applies compose.Validate with the Engine's answers. An
// Engine error is answered as absent and returned afterwards in preference to
// Validate's result, so an outage neither passes nor fails a project.
func (k dk) validateConfig(ctx context.Context, project string, cfg compose.Config) error {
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
// output is ever reported. The command is shell-quoted because its paths come
// from container labels, and it comes last with no surrounding ", so neither
// pasting it nor pasting the whole message expands them.
func composeFailureDetail(verb string, args []string, exit int) string {
	words := make([]string, len(args))
	for i, a := range args {
		words[i] = composeShellWord(a)
	}
	return "the docker compose " + verb + " command failed with exit status " + strconv.Itoa(exit) +
		"; to see why, run this on the host: docker " + strings.Join(words, " ")
}

// composeShellWord is s as one POSIX shell word: unchanged when it is
// non-empty and made only of A-Za-z0-9/._+-, else in single quotes.
func composeShellWord(s string) string {
	safe := s != ""
	for i := 0; i < len(s) && safe; i++ {
		c := s[i]
		safe = c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			c == '/' || c == '.' || c == '_' || c == '+' || c == '-'
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// planCompose renders the diff every Compose action shows: "runs the
// project's Compose file as root", the verb, the files, the profiles, and the
// hash change when HashChanged.
func planCompose(r composeRun, verb string) []core.DiffLine {
	p := r.Project
	lines := []core.DiffLine{
		{Op: " ", Text: "runs the project's Compose file as root"},
		{Op: "+", Text: "docker compose " + verb + " for project " + p.Name},
		{Op: " ", Text: "directory " + p.Directory},
	}
	for _, f := range p.Files {
		lines = append(lines, core.DiffLine{Op: " ", Text: "file " + f})
	}
	for _, f := range p.EnvFiles {
		lines = append(lines, core.DiffLine{Op: " ", Text: "env file " + f})
	}
	for _, name := range r.Profiles {
		lines = append(lines, core.DiffLine{Op: " ", Text: "profile " + name})
	}
	if p.RunHash != "" && p.RunHash != r.Hash {
		lines = append(lines,
			core.DiffLine{Op: "-", Text: "config hash " + composeShortHash(p.RunHash)},
			core.DiffLine{Op: "+", Text: "config hash " + composeShortHash(r.Hash)})
	}
	return lines
}

func composeShortHash(h string) string { return h[:min(12, len(h))] }
