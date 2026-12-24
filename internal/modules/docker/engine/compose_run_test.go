package engine

import (
	"io/fs"
	"path/filepath"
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
	gid  uint32
}

func (f runFile) Name() string       { return "" }
func (f runFile) Size() int64        { return 0 }
func (f runFile) Mode() fs.FileMode  { return f.mode }
func (f runFile) ModTime() time.Time { return time.Time{} }
func (f runFile) IsDir() bool        { return f.mode.IsDir() }
func (f runFile) Sys() any           { return &syscall.Stat_t{Uid: f.uid, Gid: f.gid} }

// runHost is a host with the system plugin directory, the Compose plugin and
// the DOCKER_CONFIG directory, all root-owned and closed to group and others.
type runHost struct {
	files map[string]runFile
	data  map[string]string
}

func cleanHost() *runHost {
	return &runHost{
		files: map[string]runFile{
			"/":                   {mode: fs.ModeDir | 0o755},
			"/usr":                {mode: fs.ModeDir | 0o755},
			"/usr/libexec":        {mode: fs.ModeDir | 0o755},
			"/usr/libexec/docker": {mode: fs.ModeDir | 0o755},
			PluginDir:             {mode: fs.ModeDir | 0o755},
			ComposePlugin:         {mode: 0o755},
			DockerConfigDir:       {mode: fs.ModeDir | 0o700},
		},
		data: map[string]string{DockerConfigDir + "/config.json": "{}\n"},
	}
}

// install puts a root-owned docker-compose into dir, with the directories on
// its path.
func (h *runHost) install(dir string) {
	for path := dir; path != "/"; path = filepath.Dir(path) {
		h.files[path] = runFile{mode: fs.ModeDir | 0o755}
	}
	h.files[dir+"/docker-compose"] = runFile{mode: 0o755}
}

func (h *runHost) lstat(path string) (fs.FileInfo, error) {
	for dir := filepath.Dir(path); dir != "/"; dir = filepath.Dir(dir) {
		if f, ok := h.files[dir]; ok && f.mode.IsRegular() {
			return nil, &fs.PathError{Op: "lstat", Path: path, Err: syscall.ENOTDIR}
		}
	}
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
		{"a plugin below a directory another user owns", func(h *runHost) {
			h.files["/usr/libexec/docker"] = runFile{mode: fs.ModeDir | 0o755, uid: 1000}
		}, []string{"/usr/libexec/docker is owned by uid 1000", "Run on the host: sudo chown root /usr/libexec/docker"}},
		{"a missing plugin directory below one that a group may write", func(h *runHost) {
			h.files["/usr/local"] = runFile{mode: fs.ModeDir | 0o755}
			h.files["/usr/local/lib"] = runFile{mode: fs.ModeDir | 0o775, gid: 1000}
		}, []string{"/usr/local/lib is writable by its group or others", "Run on the host: sudo chmod go-w /usr/local/lib"}},
		{"an empty plugin directory below one another user owns", func(h *runHost) {
			h.install(ShadowPluginDirs[0])
			delete(h.files, ShadowPluginDirs[0]+"/docker-compose")
			h.files["/usr/local/lib/docker"] = runFile{mode: fs.ModeDir | 0o755, uid: 1000}
		}, []string{"/usr/local/lib/docker is owned by uid 1000", "sudo chown root /usr/local/lib/docker"}},
		{"a directory of the group staff that all may write", func(h *runHost) {
			h.files["/usr/local"] = runFile{mode: fs.ModeDir | 0o777, gid: 50}
		}, []string{"/usr/local is writable by its group or others"}},
		{"a plugin directory of the group staff", func(h *runHost) {
			h.install(ShadowPluginDirs[0])
			h.files[ShadowPluginDirs[0]] = runFile{mode: fs.ModeDir | 0o775, gid: 50}
		}, []string{ShadowPluginDirs[0] + " is writable by its group or others"}},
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
	t.Run("a linked directory above a missing plugin directory", func(t *testing.T) {
		h := cleanHost()
		h.files["/usr/local"] = runFile{mode: fs.ModeSymlink | 0o777}
		err := CheckComposeRun(h.lstat, h.readFile)
		if err == nil || !strings.Contains(err.Error(), "/usr/local is a symlink") || strings.Contains(err.Error(), "sudo rm") {
			t.Errorf("error = %v, want the link named and no command that removes it", err)
		}
	})
	t.Run("the directories Debian gave to the group staff", func(t *testing.T) {
		for _, second := range []bool{false, true} {
			h := cleanHost()
			if second {
				h.install(ShadowPluginDirs[0])
			}
			for _, dir := range []string{"/usr/local", "/usr/local/lib"} {
				h.files[dir] = runFile{mode: fs.ModeDir | fs.ModeSetgid | 0o775, gid: 50}
			}
			if err := CheckComposeRun(h.lstat, h.readFile); err != nil {
				t.Errorf("a second plugin: %t: %v", second, err)
			}
		}
	})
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

// An administrator's copy that the Docker CLI runs first is held to what
// Docker's package is held to, wherever the package's copy stands.
func TestCheckComposeRunOfASecondPlugin(t *testing.T) {
	const user = 1000
	for _, dir := range ShadowPluginDirs {
		plugin := dir + "/docker-compose"
		cases := []struct {
			name    string
			host    func(h *runHost)
			reason  string // "" when the copy is accepted
			command string
		}{
			{"root's and closed", func(*runHost) {}, "", ""},
			{"without the package's", func(h *runHost) { delete(h.files, ComposePlugin) }, "", ""},
			{"without the package's directory", func(h *runHost) {
				delete(h.files, ComposePlugin)
				delete(h.files, PluginDir)
			}, "", ""},
			{"beside a package's that is another user's and never runs", func(h *runHost) {
				h.files[ComposePlugin] = runFile{mode: 0o755, uid: user}
			}, "", ""},
			{"another user's", func(h *runHost) { h.files[plugin] = runFile{mode: 0o755, uid: user} },
				plugin + " is owned by uid 1000, not root", "sudo rm " + plugin},
			{"another user's without the package's", func(h *runHost) {
				h.files[plugin] = runFile{mode: 0o755, uid: user}
				delete(h.files, ComposePlugin)
			}, plugin + " is owned by uid 1000, not root", "sudo rm " + plugin + " && sudo apt-get install --reinstall docker-compose-plugin"},
			{"writable by others", func(h *runHost) { h.files[plugin] = runFile{mode: 0o757} },
				plugin + " is writable by its group or others", "sudo rm " + plugin},
			{"a link", func(h *runHost) { h.files[plugin] = runFile{mode: fs.ModeSymlink | 0o777} },
				plugin + " is a symlink", "sudo rm " + plugin},
			{"a directory", func(h *runHost) { h.files[plugin] = runFile{mode: fs.ModeDir | 0o755} },
				plugin + " is not a regular file", "sudo rm -r " + plugin},
			{"not executable", func(h *runHost) { h.files[plugin] = runFile{mode: 0o644} },
				plugin + " is not executable", "sudo chmod 755 " + plugin},
			{"in another user's directory", func(h *runHost) { h.files[dir] = runFile{mode: fs.ModeDir | 0o755, uid: user} },
				dir + " is owned by uid 1000, not root", "sudo chown root " + dir},
			{"in a linked directory", func(h *runHost) { h.files[dir] = runFile{mode: fs.ModeSymlink | 0o777} },
				dir + " is a symlink", "sudo rm " + dir},
			{"below a directory its group can write", func(h *runHost) {
				h.files[filepath.Dir(dir)] = runFile{mode: fs.ModeDir | 0o775}
			}, filepath.Dir(dir) + " is writable by its group or others", "sudo chmod go-w " + filepath.Dir(dir)},
			{"below a link", func(h *runHost) { h.files["/usr"] = runFile{mode: fs.ModeSymlink | 0o777} },
				"/usr is a symlink", "sudo rm " + plugin},
		}
		for _, c := range cases {
			t.Run(dir+" "+c.name, func(t *testing.T) {
				h := cleanHost()
				h.install(dir)
				c.host(h)
				issue, err := FindComposeIssue(h.lstat, h.readFile), CheckComposeRun(h.lstat, h.readFile)
				if c.reason == "" {
					if issue != nil || err != nil {
						t.Fatalf("refused: %v, %+v", err, issue)
					}
					return
				}
				if e := errcode.From(err); e.Code != errcode.DockerComposeUnavailable || !core.IsDefinite(err) {
					t.Fatalf("error = %v, want a Definite %s", err, errcode.DockerComposeUnavailable)
				}
				if issue == nil || !strings.HasPrefix(issue.Reason, c.reason) || issue.Command != c.command {
					t.Errorf("issue = %+v, want %q and the command %q", issue, c.reason, c.command)
				}
				if !strings.HasSuffix(err.Error(), "Run on the host: "+c.command) {
					t.Errorf("the refusal %q does not end with the command", err)
				}
			})
		}
	}
}

// The Docker CLI has no compose command while a file stands where one of its
// plugin directories would be, or above it, whatever the package installed.
// The preflight passes all the same: the reads and most actions do without.
func TestFindComposeIssueOfAFileInPlaceOfAPluginDirectory(t *testing.T) {
	for _, dir := range ShadowPluginDirs {
		for _, file := range []string{dir, filepath.Dir(dir)} {
			h := cleanHost()
			h.files[file] = runFile{mode: 0o755}
			if err := CheckCompose(h.lstat); err != nil {
				t.Errorf("%s: the preflight failed: %v", file, err)
			}
			want := ComposeIssue{Reason: file + " is not a directory, so the Docker CLI has no compose command", Command: "sudo rm " + file}
			if got := FindComposeIssue(h.lstat, h.readFile); got == nil || *got != want {
				t.Errorf("%s: %+v, want %+v", file, got, want)
			}
			delete(h.files, ComposePlugin)
			want.Command += " && sudo apt-get install --reinstall docker-compose-plugin"
			if got := FindComposeIssue(h.lstat, h.readFile); got == nil || *got != want {
				t.Errorf("%s without the package's plugin: %+v, want %+v", file, got, want)
			}
		}
	}
}

func TestFindComposeIssue(t *testing.T) {
	h := cleanHost()
	delete(h.files, ComposePlugin)
	want := ComposeIssue{Reason: ComposePlugin + " does not exist; install the Docker Compose plugin", Command: "sudo apt-get install --reinstall docker-compose-plugin && sudo systemctl restart darkpanel-agent"}
	if got := FindComposeIssue(h.lstat, h.readFile); got == nil || *got != want {
		t.Errorf("without a plugin: %+v, want %+v", got, want)
	}
	h = cleanHost()
	h.files[DockerConfigDir+"/cli-plugins"] = runFile{mode: fs.ModeDir | 0o700}
	want = ComposeIssue{Reason: DockerConfigDir + "/cli-plugins must not exist"}
	if got := FindComposeIssue(h.lstat, h.readFile); got == nil || *got != want {
		t.Errorf("with a refused DOCKER_CONFIG: %+v, want %+v", got, want)
	}
}
