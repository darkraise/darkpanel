package engine

import (
	"errors"
	"io/fs"
	"strings"
	"testing"
)

func TestCheckCompose(t *testing.T) {
	asked := ""
	answer := func(err error) func(string) (fs.FileInfo, error) {
		return func(path string) (fs.FileInfo, error) {
			asked = path
			return nil, err
		}
	}
	if err := CheckCompose(answer(nil)); err != nil {
		t.Errorf("with the plugin present: %v", err)
	}
	if want := "/usr/libexec/docker/cli-plugins/docker-compose"; asked != want {
		t.Errorf("the check looked at %q, want the system plugin %s", asked, want)
	}
	if asked != PluginDir+"/docker-compose" {
		t.Errorf("the check looked at %q, which is not in PluginDir %s", asked, PluginDir)
	}
	err := CheckCompose(answer(fs.ErrNotExist))
	if err == nil || !strings.HasPrefix(err.Error(), "docker: the Docker Compose plugin "+ComposePlugin+" is missing") ||
		!strings.Contains(err.Error(), "install the Docker Compose plugin") {
		t.Errorf("with the plugin missing: %v, want what is missing and what to install", err)
	}
	denied := errors.New("permission denied")
	if err := CheckCompose(answer(denied)); !errors.Is(err, denied) || !strings.Contains(err.Error(), ComposePlugin) {
		t.Errorf("with another error: %v, want it wrapped with the path", err)
	}
}
