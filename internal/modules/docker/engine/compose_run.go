package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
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

// checkPlugins checks the plugin directory and the Compose plugin, which the
// root CLI runs: only root may be able to replace either. Every system plugin
// directory the CLI searches first must hold no docker-compose and, when it
// exists, be root-owned and closed to its group and others, so that no other
// user can place a docker-compose there that the CLI would run first.
func checkPlugins(lstat func(string) (fs.FileInfo, error)) error {
	for _, dir := range ShadowPluginDirs {
		_, err := lstat(dir + "/docker-compose")
		if err == nil {
			return unavailable("%s/docker-compose exists; the Docker CLI would run it instead of %s/docker-compose", dir, PluginDir)
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("docker: check %s/docker-compose: %w", dir, err)
		}
		_, err = lstat(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("docker: check %s: %w", dir, err)
		}
		if err = systemPath(lstat, dir, true, ""); err != nil {
			return err
		}
	}
	if err := systemPath(lstat, PluginDir, true, ""); err != nil {
		return err
	}
	return systemPath(lstat, ComposePlugin, false, "; install the Docker Compose plugin")
}

func systemPath(lstat func(string) (fs.FileInfo, error), path string, dir bool, missingHint string) error {
	info, err := lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return unavailable("%s does not exist%s", path, missingHint)
	}
	if err != nil {
		return fmt.Errorf("docker: check %s: %w", path, err)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return unavailable("%s is a symlink", path)
	}
	if dir && !info.IsDir() {
		return unavailable("%s is not a directory", path)
	}
	if !dir && !info.Mode().IsRegular() {
		return unavailable("%s is not a regular file", path)
	}
	uid, err := FileOwner(path, info)
	if err != nil {
		return err
	}
	if uid != 0 {
		return unavailable("%s is owned by uid %d, not root", path, uid)
	}
	if info.Mode().Perm()&0o022 != 0 {
		return unavailable("%s is writable by its group or others", path)
	}
	return nil
}
