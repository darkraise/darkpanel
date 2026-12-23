// Package registryauthtest is a host with registry sign-ins, for the tests of
// the modules that pull images with them.
package registryauthtest

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine/enginetest"
	"github.com/darkraise/darkpanel/internal/modules/docker/registryauth"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// Registries answers what the Engine asks about sign-ins, with Answer, or that
// each is taken.
type Registries struct {
	Answer func(dockerapi.RegistryAuth) error

	mu    sync.Mutex
	asked []dockerapi.RegistryAuth
}

// CheckAuth is that of dockerapi.Client.
func (r *Registries) CheckAuth(_ context.Context, auth dockerapi.RegistryAuth) error {
	r.mu.Lock()
	r.asked = append(r.asked, auth)
	answer := r.Answer
	r.mu.Unlock()
	if answer == nil {
		return nil
	}
	return answer(auth)
}

// Asked counts the questions so far.
func (r *Registries) Asked() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.asked)
}

// Refusal is how a registry refuses auth, whose password it repeats.
func Refusal(auth dockerapi.RegistryAuth) error {
	return &dockerapi.APIError{StatusCode: 500, Message: fmt.Sprintf(`Get "https://%s/v2/": unauthorized: incorrect username or password %s`, auth.ServerAddress, auth.Password)}
}

// Serve has the registries take password alone and returns how they answer a
// request for an image, which they give without a sign-in too unless it is
// private. sent are the passwords that they were sent with one, "" for none.
func (r *Registries) Serve(password string, private bool) (request func(dockerapi.RegistryAuth) error, sent func() []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Answer = func(auth dockerapi.RegistryAuth) error {
		if auth.Password == password || auth.Password == "" && !private {
			return nil
		}
		return Refusal(auth)
	}
	var passwords []string
	return func(auth dockerapi.RegistryAuth) error {
			r.mu.Lock()
			passwords = append(passwords, auth.Password)
			r.mu.Unlock()
			return r.Answer(auth)
		}, func() []string {
			r.mu.Lock()
			defer r.mu.Unlock()
			return slices.Clone(passwords)
		}
}

// Denied is what Compose 5.6 writes when the registry of the image ref gives it
// to nobody without a sign-in.
func Denied(ref string) []byte {
	return composeError(ref, fmt.Sprintf("failed to resolve reference %q: pull access denied, repository does not exist or may require authorization: "+
		"authorization failed: no basic auth credentials", ref))
}

// WrongPassword is what Compose 5.6 writes when the registry of the image ref
// does not take the sign-in in the file.
func WrongPassword(ref string) []byte {
	return composeError(ref, "error from registry: incorrect username or password")
}

func composeError(ref, answer string) []byte {
	return []byte(" Image " + ref + " Pulling \n Image " + ref + " Error " + answer + "\nError response from daemon: " + answer + "\n")
}

// Dir is the directory of the sign-ins' file in memory. A new host has none.
type Dir struct {
	mu   sync.Mutex
	made bool
	file []byte
}

// Lstat is lstat with the directory.
func (d *Dir) Lstat(lstat func(string) (fs.FileInfo, error)) func(string) (fs.FileInfo, error) {
	return func(path string) (fs.FileInfo, error) {
		d.mu.Lock()
		defer d.mu.Unlock()
		if path == engine.DockerConfigDir && d.made {
			return enginetest.File{Perm: fs.ModeDir | 0o700}, nil
		}
		return lstat(path)
	}
}

// ReadFile is read with the file.
func (d *Dir) ReadFile(read func(string) ([]byte, error)) func(string) ([]byte, error) {
	return func(path string) ([]byte, error) {
		d.mu.Lock()
		defer d.mu.Unlock()
		if path == engine.DockerConfigDir+"/config.json" && d.file != nil {
			return bytes.Clone(d.file), nil
		}
		return read(path)
	}
}

// Files is w with the directory.
func (d *Dir) Files(w core.FileWriter) core.FileWriter { return files{w, d} }

type files struct {
	core.FileWriter
	d *Dir
}

func (f files) MakeDir(_ context.Context, module, dir string) error {
	if module != "docker" || dir != engine.DockerConfigDir {
		return fmt.Errorf("registryauthtest: %s makes %s", module, dir)
	}
	f.d.mu.Lock()
	defer f.d.mu.Unlock()
	f.d.made = true
	return nil
}

func (f files) Owns(ctx context.Context, module, path string) (bool, error) {
	if path != engine.DockerConfigDir {
		return f.FileWriter.Owns(ctx, module, path)
	}
	f.d.mu.Lock()
	defer f.d.mu.Unlock()
	return module == "docker" && f.d.made, nil
}

func (f files) WriteManaged(ctx context.Context, module, dir, name string, data []byte, mode fs.FileMode, uid, gid int) error {
	if dir != engine.DockerConfigDir {
		return f.FileWriter.WriteManaged(ctx, module, dir, name, data, mode, uid, gid)
	}
	f.d.mu.Lock()
	defer f.d.mu.Unlock()
	if module != "docker" || name != "config.json" || !f.d.made || mode != 0o600 || uid != 0 || gid != 0 {
		return fmt.Errorf("registryauthtest: %s writes %s with mode %v for %d:%d", module, name, mode, uid, gid)
	}
	f.d.file = bytes.Clone(data)
	return nil
}

// Entries are the passwords in the file by the key of their registry.
func (d *Dir) Entries() map[string]string {
	out := map[string]string{}
	for key, auth := range d.auths() {
		if _, password, ok := strings.Cut(auth, ":"); ok {
			out[key] = password
		}
	}
	return out
}

// RunsHelper reports whether the Docker CLI would look for a credential helper on
// the host: the file names no registry.
func (d *Dir) RunsHelper() bool { return len(d.auths()) == 0 }

func (d *Dir) auths() map[string]string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.file == nil {
		return nil
	}
	var config struct {
		Auths map[string]struct{ Auth []byte }
	}
	if err := json.Unmarshal(d.file, &config); err != nil {
		panic(err)
	}
	out := map[string]string{}
	for key, e := range config.Auths {
		out[key] = string(e.Auth)
	}
	return out
}

// SignIn stores a sign-in of the user acme in env's database as an agent leaves
// it that stopped before it wrote the file.
func SignIn(t testing.TB, env core.Env, registry, password string) {
	t.Helper()
	now := env.Clock.Now()
	l := registryauth.Login{Registry: registry, Username: "acme", Password: password, Tag: rand.Text(), State: registryauth.Accepted,
		SetAt: now, StateAt: now, AskedAt: now, UsableSince: now}
	if err := registryauth.New(env, nil, nil, nil).Put(context.Background(), l); err != nil {
		t.Fatal(err)
	}
}

// State is that of the sign-in to registry.
func State(t testing.TB, env core.Env, registry string) string {
	t.Helper()
	l, err := registryauth.New(env, nil, nil, nil).Get(context.Background(), registry)
	if err != nil {
		t.Fatal(err)
	}
	if l == nil {
		return ""
	}
	return l.State
}

// Forms are the ways in which password may stand in what a person or a log
// gets.
func Forms(password string) []string {
	return []string{password, base64.StdEncoding.EncodeToString([]byte("acme:" + password)), base64.RawURLEncoding.EncodeToString([]byte("acme:" + password))}
}
