package engine

import (
	"errors"
	"io/fs"
	"strings"
	"testing"
)

func TestCheckCompose(t *testing.T) {
	answer := func(err error) func(string) (fs.FileInfo, error) {
		return func(string) (fs.FileInfo, error) { return nil, err }
	}
	// Where the Docker CLI looks, of its own.
	for _, dir := range []string{"/usr/local/lib", "/usr/local/libexec", "/usr/lib", "/usr/libexec"} {
		if err := CheckCompose(func(path string) (fs.FileInfo, error) {
			if path == dir+"/docker/cli-plugins/docker-compose" {
				return nil, nil
			}
			return nil, fs.ErrNotExist
		}); err != nil {
			t.Errorf("with a plugin below %s: %v", dir, err)
		}
	}
	err := CheckCompose(answer(fs.ErrNotExist))
	if err == nil || !strings.HasPrefix(err.Error(), "docker: "+ComposePlugin+" does not exist") ||
		!strings.HasSuffix(err.Error(), "Run on the host: sudo apt-get install --reinstall docker-compose-plugin && sudo systemctl restart darkpanel-agent") {
		t.Errorf("with the plugin missing: %v, want what is missing and the command", err)
	}
	denied := errors.New("permission denied")
	if err := CheckCompose(answer(denied)); !errors.Is(err, denied) || !strings.Contains(err.Error(), ShadowPluginDirs[0]) {
		t.Errorf("with another error: %v, want it wrapped with the path", err)
	}
}
