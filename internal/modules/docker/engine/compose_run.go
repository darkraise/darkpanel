package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// DockerConfigDir is the DOCKER_CONFIG every Compose run uses, so no user's
// credential helpers or CLI plugins take part in a root run; the exec rule
// of /usr/bin/docker sets it. The CLI would still run a helper that it finds on
// the PATH while the configuration there names no registry: registryauth.Sync
// sees to it before each run that pulls.
const DockerConfigDir = "/var/lib/darkpanel/agent/docker-config"

// ShadowPluginDirs are the system plugin directories the Docker CLI searches
// before PluginDir; it runs the first docker-compose it finds.
var ShadowPluginDirs = []string{"/usr/local/lib/docker/cli-plugins", "/usr/local/libexec/docker/cli-plugins", "/usr/lib/docker/cli-plugins"}

const (
	// installPlugin also puts the file back when somebody deleted it and left
	// the package installed; apt-get then does nothing without --reinstall.
	installPlugin = "sudo apt-get install --reinstall docker-compose-plugin"
	// installFirstPlugin is for a host without any plugin, where the databases
	// and stacks modules are unavailable: the controller asks for that again
	// only when the agent connects.
	installFirstPlugin = installPlugin + " && sudo systemctl restart darkpanel-agent"
	// commandMark stands in a refusal before the command that puts it right.
	commandMark = ". Run on the host: "

	onlyRoot  = ". Compose runs as root, so only root may be able to change the program that the Docker CLI runs for it"
	noCompose = ", so the Docker CLI has no compose command"
)

// composeConfigMembers are the config.json members that make the Docker CLI
// run a program of the file's choosing.
var composeConfigMembers = []string{"credsStore", "credHelpers", "cliPluginsExtraDirs"}

func unavailable(format string, args ...any) error {
	return core.Definite(errcode.New(errcode.DockerComposeUnavailable, fmt.Sprintf(format, args...)))
}

// CheckComposeRun reports why a Compose run as root must not start, or nil:
// the DOCKER_CONFIG directory and the plugin directories must let no other
// user make the root CLI run their program. Every module that runs Compose
// calls it before each run. Its refusals are a Definite
// docker.compose_unavailable.
func CheckComposeRun(lstat func(string) (fs.FileInfo, error), readFile func(string) ([]byte, error)) error {
	if lstat == nil || readFile == nil {
		return errors.New("docker: the Compose run check has no file access")
	}
	if err := checkDockerConfig(lstat, readFile); err != nil {
		return err
	}
	return checkPlugins(lstat)
}

// ComposeIssue is why no Compose action can run on a host. The reads of the
// modules that run Compose carry it, so that it is known before a plan.
type ComposeIssue struct {
	Reason  string `json:"reason" jsonschema_description:"What keeps Compose from running as root on this host."`
	Command string `json:"command,omitempty" jsonschema_description:"The command that puts it right, for a shell on the host."`
}

// FindComposeIssue is the refusal of CheckComposeRun as an issue, or nil when
// Compose can run.
func FindComposeIssue(lstat func(string) (fs.FileInfo, error), readFile func(string) ([]byte, error)) *ComposeIssue {
	err := CheckComposeRun(lstat, readFile)
	if err == nil {
		return nil
	}
	text := err.Error()
	if coded, ok := errors.AsType[*errcode.Error](err); ok {
		text = coded.Detail
	}
	reason, command, _ := strings.Cut(text, commandMark)
	return &ComposeIssue{Reason: reason, Command: command}
}

// FileOwner is the uid that owns path.
func FileOwner(path string, info fs.FileInfo) (uint32, error) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, unavailable("%s has no readable owner", path)
	}
	return st.Uid, nil
}

// checkDockerConfig checks the DOCKER_CONFIG of the runs. It may be absent,
// because the first registry sign-in creates it; a credential helper, a plugin
// directory or a cli-plugins entry there would make the root CLI run another
// program.
func checkDockerConfig(lstat func(string) (fs.FileInfo, error), readFile func(string) ([]byte, error)) error {
	info, err := lstat(DockerConfigDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("docker: check %s: %w", DockerConfigDir, err)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return unavailable("%s is a symlink", DockerConfigDir)
	}
	if !info.IsDir() {
		return unavailable("%s is not a directory", DockerConfigDir)
	}
	uid, err := FileOwner(DockerConfigDir, info)
	if err != nil {
		return err
	}
	if uid != 0 {
		return unavailable("%s is owned by uid %d, not root", DockerConfigDir, uid)
	}

	plugins := DockerConfigDir + "/cli-plugins"
	_, err = lstat(plugins)
	if err == nil {
		return unavailable("%s must not exist", plugins)
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("docker: check %s: %w", plugins, err)
	}

	cfgPath := DockerConfigDir + "/config.json"
	data, err := readFile(cfgPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return core.Definite(errcode.Wrap(errcode.DockerComposeUnavailable, err, cfgPath+" cannot be read"))
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(data, &members); err != nil || members == nil {
		return unavailable("%s is not a JSON object", cfgPath)
	}
	for _, name := range composeConfigMembers {
		for key := range members {
			// The Docker CLI decodes config.json with encoding/json, which
			// matches member names without regard to case.
			if strings.EqualFold(key, name) {
				return unavailable("%s must not set %s", cfgPath, name)
			}
		}
	}
	return nil
}

// missing reports that nothing is at a path; ENOTDIR says that a file stands
// where one of the path's directories would be.
func missing(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// composeDir is the plugin directory whose docker-compose the Docker CLI runs,
// the first that has one, or "" when none has.
func composeDir(lstat func(string) (fs.FileInfo, error)) (string, error) {
	for _, dir := range append(slices.Clone(ShadowPluginDirs), PluginDir) {
		_, err := lstat(dir + "/docker-compose")
		if err == nil {
			return dir, nil
		}
		if !missing(err) {
			return "", fmt.Errorf("docker: check %s/docker-compose: %w", dir, err)
		}
	}
	return "", nil
}

// checkPlugins checks the docker-compose that the root CLI runs, whether
// Docker's package or an administrator put it there: only root may be able to
// replace it, so it and every directory on its path must be root-owned, closed
// to group and others, and no symlink. A plugin directory the CLI searches
// before that one must, when it exists, be root-owned and closed too, so that
// no other user can place a docker-compose there that the CLI would run first.
// A file in place of such a directory, or of one above it, is refused too: the
// CLI stops at it and has no compose command.
func checkPlugins(lstat func(string) (fs.FileInfo, error)) error {
	found, err := composeDir(lstat)
	if err != nil {
		return err
	}
	if found != "" {
		if err := checkPlugin(lstat, found); err != nil {
			return err
		}
	}
	for _, dir := range append(slices.Clone(ShadowPluginDirs), PluginDir) {
		if dir == found {
			return nil
		}
		if err := checkEmpty(lstat, dir); err != nil {
			return err
		}
	}
	return unavailable("%s does not exist; install the Docker Compose plugin%s%s", ComposePlugin, commandMark, installFirstPlugin)
}

// removal is the command that takes path away, and installs Docker's package
// when its plugin is missing.
func removal(lstat func(string) (fs.FileInfo, error), path string) string {
	command := "sudo rm "
	if info, err := lstat(path); err == nil && info.IsDir() {
		command = "sudo rm -r "
	}
	command += path
	if _, err := lstat(ComposePlugin); missing(err) {
		command += " && " + installPlugin
	}
	return command
}

// checkEmpty checks a plugin directory that has no docker-compose, or does not
// exist: nobody but root may be able to place one there before the CLI looks.
func checkEmpty(lstat func(string) (fs.FileInfo, error), dir string) error {
	for _, path := range upTo(dir) {
		info, err := lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		replace := ""
		if path == dir || err == nil && info.Mode().IsRegular() {
			replace = removal(lstat, path)
		}
		if err := systemPath(lstat, path, true, replace); err != nil {
			return err
		}
	}
	return nil
}

// upTo lists / and every directory on the way to path, and path itself.
func upTo(path string) []string {
	paths := []string{path}
	for path != "/" {
		path = filepath.Dir(path)
		paths = append(paths, path)
	}
	slices.Reverse(paths)
	return paths
}

func checkPlugin(lstat func(string) (fs.FileInfo, error), dir string) error {
	plugin := dir + "/docker-compose"
	for _, path := range upTo(dir) {
		replace := ""
		switch {
		case dir == PluginDir:
			// No one command puts a directory of Docker's package back.
		case path == dir:
			replace = removal(lstat, dir)
		default:
			// A link further up can lead to more than the plugin, so it stays.
			replace = removal(lstat, plugin)
		}
		if err := systemPath(lstat, path, true, replace); err != nil {
			return err
		}
	}
	replace := installPlugin
	if dir != PluginDir {
		replace = removal(lstat, plugin)
	}
	return systemPath(lstat, plugin, false, replace)
}

// staffs reports whether path is a directory that Debian, up to release 11, gave
// to the group staff to write in. Its members can become root there anyway, by
// /usr/local/sbin, which comes first on root's PATH.
func staffs(path string, info fs.FileInfo) bool {
	const staff = 50 // the same on every Debian and Ubuntu
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && st.Gid == staff && (path == "/usr/local" || path == "/usr/local/lib")
}

// systemPath checks that only root can change path, a directory or a program,
// which exists. replace is the command that puts another in its place, "" when
// there is none.
func systemPath(lstat func(string) (fs.FileInfo, error), path string, dir bool, replace string) error {
	info, err := lstat(path)
	if err != nil {
		return fmt.Errorf("docker: check %s: %w", path, err)
	}
	refused := func(command, why, format string, args ...any) error {
		text := path + " " + fmt.Sprintf(format, args...) + why
		if command != "" {
			text += commandMark + command
		}
		return unavailable("%s", text)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return refused(replace, onlyRoot, "is a symlink")
	}
	if dir && !info.IsDir() {
		return refused(replace, noCompose, "is not a directory")
	}
	if !dir && !info.Mode().IsRegular() {
		return refused(replace, noCompose, "is not a regular file")
	}
	uid, err := FileOwner(path, info)
	if err != nil {
		return err
	}
	// Whoever could write a program may have changed it already, so it is
	// replaced, while the programs in a directory are checked on their own.
	owner, mode := replace, replace
	if dir {
		owner, mode = "sudo chown root "+path, "sudo chmod go-w "+path
	}
	if uid != 0 {
		return refused(owner, onlyRoot, "is owned by uid %d, not root", uid)
	}
	if writable := info.Mode().Perm() & 0o022; writable != 0 && (!dir || writable != 0o020 || !staffs(path, info)) {
		return refused(mode, onlyRoot, "is writable by its group or others")
	}
	if !dir && info.Mode().Perm()&0o111 == 0 {
		return refused("sudo chmod 755 "+path, noCompose, "is not executable")
	}
	return nil
}
