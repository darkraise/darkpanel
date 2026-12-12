package engine

import (
	"io/fs"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// runFile is one path of a fake host: its mode and owner.
type runFile struct {
	mode fs.FileMode
	uid  uint32
}

func (f runFile) Name() string       { return "" }
func (f runFile) Size() int64        { return 0 }
func (f runFile) Mode() fs.FileMode  { return f.mode }
func (f runFile) ModTime() time.Time { return time.Time{} }
func (f runFile) IsDir() bool        { return f.mode.IsDir() }
func (f runFile) Sys() any           { return &syscall.Stat_t{Uid: f.uid} }

// runHost is a host with the system plugin directory, the Compose plugin and
// the DOCKER_CONFIG directory, all root-owned and closed to group and others.
type runHost struct {
	files map[string]runFile
	data  map[string]string
}

func cleanHost() *runHost {
	return &runHost{
		files: map[string]runFile{
			PluginDir:       {mode: fs.ModeDir | 0o755},
			ComposePlugin:   {mode: 0o755},
			DockerConfigDir: {mode: fs.ModeDir | 0o700},
		},
		data: map[string]string{DockerConfigDir + "/config.json": "{}\n"},
	}
}

func (h *runHost) lstat(path string) (fs.FileInfo, error) {
	if f, ok := h.files[path]; ok {
		return f, nil
	}
	return nil, fs.ErrNotExist
}

func (h *runHost) readFile(path string) ([]byte, error) {
	if d, ok := h.data[path]; ok {
		return []byte(d), nil
	}
	return nil, fs.ErrNotExist
}

func TestCheckComposeRun(t *testing.T) {
	h := cleanHost()
	if err := CheckComposeRun(h.lstat, h.readFile); err != nil {
		t.Fatalf("a clean host: %v", err)
	}
	cases := []struct {
		name  string
		host  func(h *runHost)
		wants []string
	}{
		{"a shadowing docker-compose", func(h *runHost) {
			h.files[ShadowPluginDirs[0]] = runFile{mode: fs.ModeDir | 0o755}
			h.files[ShadowPluginDirs[0]+"/docker-compose"] = runFile{mode: 0o755}
		}, []string{ShadowPluginDirs[0] + "/docker-compose", "instead of"}},
		{"a group-writable plugin directory", func(h *runHost) {
			h.files[PluginDir] = runFile{mode: fs.ModeDir | 0o775}
		}, []string{PluginDir, "writable by its group or others"}},
		{"a shadow directory another user owns", func(h *runHost) {
			h.files[ShadowPluginDirs[1]] = runFile{mode: fs.ModeDir | 0o755, uid: 1000}
		}, []string{ShadowPluginDirs[1], "owned by uid 1000"}},
		{"a plugin another user owns", func(h *runHost) {
			h.files[ComposePlugin] = runFile{mode: 0o755, uid: 1000}
		}, []string{ComposePlugin, "owned by uid 1000"}},
		{"a symlinked plugin", func(h *runHost) {
			h.files[ComposePlugin] = runFile{mode: fs.ModeSymlink | 0o777}
		}, []string{ComposePlugin, "symlink"}},
		{"no plugin", func(h *runHost) {
			delete(h.files, ComposePlugin)
		}, []string{ComposePlugin, "install the Docker Compose plugin"}},
		{"a credsStore in config.json", func(h *runHost) {
			h.data[DockerConfigDir+"/config.json"] = `{"CredsStore":"pass"}`
		}, []string{"config.json", "credsStore"}},
		{"a cli-plugins entry", func(h *runHost) {
			h.files[DockerConfigDir+"/cli-plugins"] = runFile{mode: fs.ModeDir | 0o700}
		}, []string{DockerConfigDir + "/cli-plugins", "must not exist"}},
		{"a DOCKER_CONFIG another user owns", func(h *runHost) {
			h.files[DockerConfigDir] = runFile{mode: fs.ModeDir | 0o700, uid: 1000}
		}, []string{DockerConfigDir, "owned by"}},
		{"a config.json that is no object", func(h *runHost) {
			h.data[DockerConfigDir+"/config.json"] = `[]`
		}, []string{"config.json", "not a JSON object"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := cleanHost()
			c.host(h)
			err := CheckComposeRun(h.lstat, h.readFile)
			if e := errcode.From(err); e.Code != errcode.DockerComposeUnavailable || !core.IsDefinite(err) {
				t.Fatalf("error = %v, want a Definite %s", err, errcode.DockerComposeUnavailable)
			}
			for _, want := range c.wants {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not name %q", err, want)
				}
			}
		})
	}
	t.Run("no DOCKER_CONFIG yet", func(t *testing.T) {
		h := cleanHost()
		delete(h.files, DockerConfigDir)
		if err := CheckComposeRun(h.lstat, h.readFile); err != nil {
			t.Errorf("before the first run: %v", err)
		}
	})
	t.Run("no file access", func(t *testing.T) {
		h := cleanHost()
		if CheckComposeRun(nil, h.readFile) == nil || CheckComposeRun(h.lstat, nil) == nil {
			t.Error("a check without lstat or readFile passed")
		}
	})
}
