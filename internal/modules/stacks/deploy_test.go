package stacks

import (
	"archive/tar"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine/enginetest"
	"github.com/darkraise/darkpanel/internal/modules/docker/update"
	"github.com/darkraise/darkpanel/internal/platform"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

var errNoSuchObject = &dockerapi.APIError{StatusCode: 404, Message: "no such object"}

// Commits of the deploy tests, oldest first.
var (
	c1 = strings.Repeat("c1", 20)
	c2 = strings.Repeat("c2", 20)
	c3 = strings.Repeat("c3", 20)
)

// world is the remote repository, the checkouts and the Compose projects of
// the deploy tests, as git, Compose and the daemon see them. Compose files
// may hold @DIR@, which config resolves to the project directory.
type world struct {
	t       *testing.T
	treeDir string
	mu      sync.Mutex
	// archives are each commit's files as git archive writes them, and
	// checkouts as git checkout writes them when they differ.
	archives, checkouts map[string]map[string]string
	// history is the branch's commits, oldest first.
	history []string
	head    string
	// heads are the heads of other branches than the stack's first.
	heads   map[string]string
	written map[string][]string // the files a checkout wrote, by checkout directory
	at      map[string]string   // the commit each checkout directory holds
	// tags names the image ID of each reference, next the ID a pull moves
	// a reference to, and unhealthy the images whose containers never get
	// healthy.
	tags, next       map[string]string
	known, unhealthy map[string]bool
	containers       map[string]dockerapi.ContainerJSON
	events           []string
	onPull           func()
	onCheckout       func()
	failCheckout     string
	configExit       int
	configCalls      []string
	// handed is each Compose verb with whether its files were as the policy
	// wrote them or as they were committed.
	handed []string
	// envHanded is each --env-file of a config.
	envHanded    []envHanded
	resolvedSeen [][]byte
	listCalls    int
	// checkoutLists is how many container lists came before each checkout.
	checkoutLists []int
	// failListAt, when set, fails that container list after an up, the
	// first being 1; archiveErr, when set, is how git archive fails.
	failListAt, listsSinceUp int
	archiveErr               error
	// onConfig and onArchive, when set, answer a config and a git archive.
	// onCompose sees each Compose call before it runs, and refused is what one
	// writes to stderr whose image a registry refuses, nil for another.
	onConfig  func(ctx context.Context) (core.CmdResult, error)
	onArchive func(ctx context.Context) error
	onCompose func(c composeCall)
	refused   func(c composeCall) []byte
	// realGit runs the machine's git on the checkouts, but for a clone and a
	// fetch, which would need a server.
	realGit bool
}

// envHanded is an env file as a Compose call finds it.
type envHanded struct {
	path          string
	mode, dirMode os.FileMode
}

func newWorld(t *testing.T, r *rig) *world {
	w := &world{
		t: t, treeDir: r.treeDir, archives: map[string]map[string]string{}, checkouts: map[string]map[string]string{},
		written: map[string][]string{}, at: map[string]string{}, tags: map[string]string{}, next: map[string]string{}, known: map[string]bool{},
		unhealthy: map[string]bool{}, containers: map[string]dockerapi.ContainerJSON{},
	}
	r.docker.w = w
	r.m.d.healthWait, r.m.d.healthPoll = 80*time.Millisecond, time.Millisecond
	r.m.d.planLock = 20 * time.Millisecond
	r.m.d.resolved = func(cfg []byte, repoDir, dataDir string) []Violation {
		w.mu.Lock()
		w.resolvedSeen = append(w.resolvedSeen, cfg)
		w.mu.Unlock()
		return CheckResolved(cfg, repoDir, dataDir)
	}
	return w
}

// commit adds a commit to the branch and makes it the head.
func (w *world) commit(sha string, files map[string]string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.archives[sha] = files
	w.history = append(w.history, sha)
	w.head = sha
}

func (w *world) event(e string) {
	w.events = append(w.events, e)
}

// since is the events from index i on.
func (w *world) since(i int) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.events[i:])
}

func (w *world) mark() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.events)
}

func (w *world) git(cmd core.Cmd) (core.CmdResult, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	a := cmd.Args
	if a[0] == "clone" {
		w.event("clone")
		return core.CmdResult{}, os.MkdirAll(filepath.Join(a[8], ".git"), 0o750)
	}
	dir := a[1]
	switch a[2] {
	case "fetch":
		w.event("fetch")
	case "rev-parse":
		if a[3] == "HEAD" {
			return core.CmdResult{Stdout: []byte(w.at[dir] + "\n")}, nil
		}
		return core.CmdResult{Stdout: []byte(cmp.Or(w.heads[strings.TrimPrefix(a[3], "refs/remotes/origin/")], w.head) + "\n")}, nil
	case "log":
		from, to, _ := strings.Cut(a[6], "..")
		i, j := slices.Index(w.history, from), slices.Index(w.history, to)
		var out strings.Builder
		for k := j; k > i && i >= 0; k-- {
			fmt.Fprintf(&out, "%s\x1fAda\x1f2026-12-01T10:00:00Z\x1fChange %s\n", w.history[k], w.history[k][:2])
		}
		return core.CmdResult{Stdout: []byte(out.String())}, nil
	case "checkout":
		sha := a[5]
		files, ok := w.checkouts[sha]
		if !ok {
			files, ok = w.archives[sha]
		}
		if !ok || sha == w.failCheckout {
			return core.CmdResult{ExitCode: 128, Stderr: []byte("fatal: reference is not a tree: " + sha)}, nil
		}
		for _, f := range w.written[dir] {
			_ = os.Remove(filepath.Join(dir, f))
		}
		w.written[dir] = nil
		for name, content := range files {
			p := filepath.Join(dir, name)
			if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
				return core.CmdResult{}, err
			}
			if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
				return core.CmdResult{}, err
			}
			w.written[dir] = append(w.written[dir], name)
		}
		w.at[dir] = sha
		w.event("checkout " + sha[:2])
		w.checkoutLists = append(w.checkoutLists, w.listCalls)
		if w.onCheckout != nil {
			w.onCheckout()
		}
	}
	return core.CmdResult{}, nil
}

// archive writes the tar git archive makes of a commit.
func (w *world) archive(cmd core.Cmd, out io.Writer) error {
	w.mu.Lock()
	files, ok := w.archives[cmd.Args[4]]
	w.mu.Unlock()
	if w.archiveErr != nil {
		return w.archiveErr
	}
	if !ok {
		return errors.New("platform: /usr/bin/git exited with status 128: fatal: not a valid object name " + cmd.Args[4])
	}
	tw := tar.NewWriter(out)
	dirs := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		for d := filepath.Dir(name); d != "." && !dirs[d]; d = filepath.Dir(d) {
			dirs[d] = true
			if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: d + "/", Mode: 0o755}); err != nil {
				return err
			}
		}
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o644, Size: int64(len(files[name]))}); err != nil {
			return err
		}
		if _, err := io.WriteString(tw, files[name]); err != nil {
			return err
		}
	}
	return tw.Close()
}

// noValue is a variable that no env file of the call has.
var noValue = regexp.MustCompile(`\$\{?([A-Za-z_][A-Za-z0-9_]*)`)

// composeCall is a docker compose vector read back.
type composeCall struct {
	dir, project    string
	files, envFiles []string
	verb            string
}

func readCompose(args []string) composeCall {
	c := composeCall{dir: args[2], project: args[4]}
	rest := args[5:]
	for len(rest) >= 2 && strings.HasPrefix(rest[0], "-") {
		switch rest[0] {
		case "-f":
			c.files = append(c.files, rest[1])
		case "--env-file":
			c.envFiles = append(c.envFiles, rest[1])
		}
		rest = rest[2:]
	}
	c.verb = strings.Join(rest, " ")
	return c
}

func (w *world) compose(cmd core.Cmd) (core.CmdResult, error) {
	c := readCompose(cmd.Args)
	if w.onCompose != nil {
		w.onCompose(c)
	}
	if w.refused != nil {
		if stderr := w.refused(c); stderr != nil {
			return core.CmdResult{ExitCode: 18, Stderr: stderr}, nil
		}
	}
	for _, f := range c.envFiles {
		info, err := os.Stat(f)
		if err != nil {
			return core.CmdResult{ExitCode: 1, Stderr: []byte("couldn't find env file: " + f)}, nil
		}
		dir, err := os.Stat(filepath.Dir(f))
		if err != nil {
			return core.CmdResult{}, err
		}
		if strings.HasPrefix(c.verb, "config ") {
			w.mu.Lock()
			w.envHanded = append(w.envHanded, envHanded{f, info.Mode().Perm(), dir.Mode().Perm()})
			w.mu.Unlock()
		}
	}
	for _, f := range c.files {
		text, err := os.ReadFile(f) //nolint:gosec // G304: a test's own file
		if err != nil {
			return core.CmdResult{ExitCode: 1}, nil
		}
		if !strings.HasPrefix(f, w.treeDir) {
			continue // A configuration Compose resolved, not a file of the repository.
		}
		verb, _, _ := strings.Cut(c.verb, " ")
		how := " as committed"
		if strings.HasPrefix(string(text), checkedHeader) {
			how = " as checked"
		}
		w.mu.Lock()
		w.handed = append(w.handed, verb+how)
		w.mu.Unlock()
	}
	switch {
	case c.verb == "config --format json":
		w.mu.Lock()
		w.event("config " + c.dir)
		w.configCalls = append(w.configCalls, c.dir)
		exit := w.configExit
		w.mu.Unlock()
		if exit != 0 {
			return core.CmdResult{ExitCode: exit, Stderr: []byte("compose says SECRET=hunter2")}, nil
		}
		cfg, _, err := w.resolve(c)
		if err != nil {
			return core.CmdResult{ExitCode: 1, Stderr: []byte(err.Error())}, nil
		}
		// Stands for the files that the Compose files include.
		text := slices.Clone(cfg)
		included, _ := filepath.Glob(filepath.Join(c.dir, "included", "*.yaml"))
		for _, f := range included {
			b, _ := os.ReadFile(f) //nolint:gosec // G304: a test's own file
			text = append(text, b...)
		}
		var warned bytes.Buffer
		for _, m := range noValue.FindAllSubmatch(text, -1) {
			fmt.Fprintf(&warned, `time="2026-12-01T10:00:00Z" level=warning msg="The \"%s\" variable is not set. Defaulting to a blank string."`+"\n", m[1])
		}
		return core.CmdResult{Stdout: cfg, Stderr: warned.Bytes()}, nil
	case c.verb == "config --hash *":
		cfg, _, err := w.resolve(c)
		if err != nil {
			return core.CmdResult{ExitCode: 1}, nil
		}
		var out strings.Builder
		for name, hash := range serviceHashes(cfg) {
			fmt.Fprintf(&out, "%s %s\n", name, hash)
		}
		return core.CmdResult{Stdout: []byte(out.String())}, nil
	case strings.HasPrefix(c.verb, "pull"):
		w.mu.Lock()
		hook := w.onPull
		w.mu.Unlock()
		if hook != nil {
			hook()
		}
		_, images, err := w.resolve(c)
		if err != nil {
			return core.CmdResult{ExitCode: 1}, nil
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		w.event(c.verb)
		_, named, some := strings.Cut(c.verb, " -- ")
		for service, ref := range images {
			if id, ok := w.next[ref]; ok && (!some || slices.Contains(strings.Fields(named), service)) {
				w.tags[ref], w.known[id] = id, true
			}
		}
	case strings.HasPrefix(c.verb, "up "):
		cfg, images, err := w.resolve(c)
		if err != nil {
			return core.CmdResult{ExitCode: 1}, nil
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		w.event(c.verb)
		w.up(c.project, images, serviceHashes(cfg), mountsOf(cfg))
		w.listsSinceUp = 0
	case c.verb == "down":
		w.mu.Lock()
		defer w.mu.Unlock()
		w.event("down")
		for id, ct := range w.containers {
			if ct.Config.Labels[projectLabel] == c.project {
				delete(w.containers, id)
			}
		}
	}
	return core.CmdResult{}, nil
}

// serviceHashes is a hash of each service of a resolved configuration.
func serviceHashes(cfg []byte) map[string]string {
	svcs, _ := services(cfg)
	out := map[string]string{}
	for name, s := range svcs {
		b, _ := json.Marshal(s)
		out[name] = fmt.Sprintf("%x", sha256.Sum256(b))
	}
	return out
}

// mountsOf are what Docker says that the containers of each service of cfg mount.
func mountsOf(cfg []byte) map[string][]dockerapi.MountPoint {
	var doc struct {
		Services map[string]struct {
			Volumes []struct {
				Type, Source, Target string
				ReadOnly             bool `json:"read_only"`
			}
		}
		Volumes map[string]struct{ Name string }
	}
	_ = json.Unmarshal(cfg, &doc)
	out := map[string][]dockerapi.MountPoint{}
	for name, s := range doc.Services {
		for _, v := range s.Volumes {
			m := dockerapi.MountPoint{Type: v.Type, Source: v.Source, Destination: v.Target, RW: !v.ReadOnly}
			if v.Type == "volume" {
				m.Name = doc.Volumes[v.Source].Name
				m.Source = "/var/lib/docker/volumes/" + m.Name + "/_data"
			}
			out[name] = append(out[name], m)
		}
	}
	return out
}

// up makes one running container per service from the image its reference
// is tagged as, and removes the project's other containers.
func (w *world) up(project string, images, hashes map[string]string, mounts map[string][]dockerapi.MountPoint) {
	for id, ct := range w.containers {
		if ct.Config.Labels[projectLabel] == project {
			if _, ok := images[ct.Config.Labels["com.docker.compose.service"]]; !ok {
				delete(w.containers, id)
			}
		}
	}
	for svc, ref := range images {
		id, ok := w.tags[ref]
		if !ok {
			id = "sha256:" + strings.ReplaceAll(ref, ":", "-") + "-1"
			w.tags[ref] = id
		}
		w.known[id] = true
		cid := project + "-" + svc
		ct := dockerapi.ContainerJSON{
			ID: cid, Name: "/" + cid + "-1", Image: id,
			Config: dockerapi.ContainerConfig{Image: ref, Labels: map[string]string{projectLabel: project, "com.docker.compose.service": svc,
				"com.docker.compose.config-hash": hashes[svc]}},
			Mounts:     mounts[svc],
			State:      dockerapi.ContainerState{Status: "running", Running: true},
			HostConfig: dockerapi.HostConfig{RestartPolicy: dockerapi.RestartPolicy{Name: "unless-stopped"}},
		}
		if w.unhealthy[id] {
			ct.State.Health = &dockerapi.ContainerHealth{Status: "unhealthy"}
		}
		w.containers[cid] = ct
	}
}

// running is the image ID each service of project runs.
func (w *world) running(project string) map[string]string {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := map[string]string{}
	for _, ct := range w.containers {
		if ct.Config.Labels[projectLabel] == project {
			out[ct.Config.Labels["com.docker.compose.service"]] = ct.Image
		}
	}
	return out
}

// resolve is a small docker compose config: it merges the files' services
// and top-level objects, resolves @DIR@ and the ${NAME} of its env files, and
// writes paths absolute, mounts, env files and secret files long-form, and
// the JSON indented, as Compose does. images is the reference of each service.
func (w *world) resolve(c composeCall) ([]byte, map[string]string, error) {
	vars := []string{"@DIR@", c.dir}
	for _, f := range c.envFiles {
		raw, err := os.ReadFile(f) //nolint:gosec // G304: a test's own file
		if err != nil {
			return nil, nil, err
		}
		for line := range strings.Lines(string(raw)) {
			name, value, _ := strings.Cut(strings.TrimSpace(line), "=")
			vars = append(vars, "${"+name+"}", strings.Trim(value, "'"))
		}
	}
	repl := strings.NewReplacer(vars...)
	abs := func(p string) string {
		if filepath.IsAbs(p) {
			return filepath.Clean(p)
		}
		return filepath.Join(c.dir, p)
	}
	services := map[string]map[string]any{}
	tops := map[string]map[string]any{}
	for _, f := range c.files {
		raw, err := os.ReadFile(f) //nolint:gosec // G304: a test's own file
		if err != nil {
			return nil, nil, fmt.Errorf("open %s: no such file", f)
		}
		docs, err := decodeYAML([]byte(repl.Replace(string(raw))))
		if err != nil || len(docs) == 0 {
			return nil, nil, fmt.Errorf("%s: not valid YAML", f)
		}
		top, _ := asMap(docs[0])
		for k, v := range top {
			m, _ := asMap(v)
			for name, e := range m {
				if k == "services" {
					sv, _ := asMap(e)
					if services[name] == nil {
						services[name] = map[string]any{}
					}
					if was, ok := services[name]["volumes"].([]any); ok {
						sv["volumes"] = mergeVolumes(was, sv["volumes"])
					}
					maps.Copy(services[name], sv)
					continue
				}
				if tops[k] == nil {
					tops[k] = map[string]any{}
				}
				tops[k][name] = e
			}
		}
	}
	images := map[string]string{}
	for name, sv := range services {
		if fmt.Sprint(sv["scale"]) != "0" {
			images[name], _ = sv["image"].(string)
		}
		if vols, ok := sv["volumes"].([]any); ok {
			for i, v := range vols {
				s, ok := v.(string)
				if !ok {
					continue
				}
				parts := strings.Split(s, ":")
				if !strings.HasPrefix(parts[0], ".") && !strings.HasPrefix(parts[0], "/") {
					vols[i] = map[string]any{"type": "volume", "source": parts[0], "target": parts[1]}
					continue
				}
				m := map[string]any{"type": "bind", "source": abs(parts[0]), "target": parts[1], "bind": map[string]any{}}
				if len(parts) > 2 && parts[2] == "ro" {
					m["read_only"] = true
				}
				vols[i] = m
			}
		}
		if ef, ok := sv["env_file"].(string); ok {
			sv["env_file"] = []any{map[string]any{"path": abs(ef), "required": true}}
		}
	}
	for name, e := range tops["volumes"] {
		m, _ := asMap(e)
		if m == nil {
			m = map[string]any{}
		}
		if m["name"] == nil {
			m["name"] = c.project + "_" + name
		}
		tops["volumes"][name] = m
	}
	for _, kind := range []string{"secrets", "configs"} {
		for name, e := range tops[kind] {
			m, _ := asMap(e)
			if f, ok := m["file"].(string); ok {
				m["file"] = abs(f)
			}
			m["name"] = c.project + "_" + name
			tops[kind][name] = m
		}
	}
	doc := map[string]any{"name": c.project, "services": services}
	for k, v := range tops {
		doc[k] = v
	}
	cfg, err := json.MarshalIndent(doc, "", "  ")
	return cfg, images, err
}

// mergeVolumes is was, the volumes of a service, with those of a file after it: an
// entry takes the place of the one with its path in the container.
func mergeVolumes(was []any, more any) []any {
	target := func(v any) string {
		if s, ok := v.(string); ok {
			return strings.Split(s, ":")[1]
		}
		m, _ := asMap(v)
		s, _ := m["target"].(string)
		return s
	}
	next, _ := more.([]any)
	out := slices.DeleteFunc(slices.Clone(was), func(v any) bool {
		return slices.ContainsFunc(next, func(n any) bool { return target(n) == target(v) })
	})
	return append(out, next...)
}

func (w *world) container(id string) (dockerapi.ContainerJSON, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	ct, ok := w.containers[id]
	return ct, ok
}

// The daemon calls of the update routine, answered from the rig's world.

func (d *fakeDocker) InspectContainer(_ context.Context, id string) (dockerapi.ContainerJSON, error) {
	if d.w == nil {
		return dockerapi.ContainerJSON{}, errors.New("fakeDocker: this test has no containers to inspect")
	}
	ct, ok := d.w.container(id)
	if !ok {
		return dockerapi.ContainerJSON{}, errNoSuchObject
	}
	return ct, nil
}

func (d *fakeDocker) InspectImage(_ context.Context, ref string) (dockerapi.ImageInspect, error) {
	if d.w == nil {
		return dockerapi.ImageInspect{}, errors.New("fakeDocker: this test keeps no images")
	}
	d.w.mu.Lock()
	defer d.w.mu.Unlock()
	if !d.w.known[ref] {
		return dockerapi.ImageInspect{}, errNoSuchObject
	}
	return dockerapi.ImageInspect{ID: ref}, nil
}

func (d *fakeDocker) InspectImageIdentity(_ context.Context, ref string) (dockerapi.ImageInspect, error) {
	if d.w == nil {
		return dockerapi.ImageInspect{}, errors.New("fakeDocker: this test keeps no images")
	}
	d.w.mu.Lock()
	defer d.w.mu.Unlock()
	id, ok := d.w.tags[ref]
	if !ok {
		return dockerapi.ImageInspect{}, errNoSuchObject
	}
	return dockerapi.ImageInspect{ID: id, RepoDigests: []string{ref + "@" + id}}, nil
}

func (d *fakeDocker) TagImage(_ context.Context, id, repo, tag string) error {
	if d.w == nil {
		return errors.New("fakeDocker: this test keeps no images")
	}
	d.w.mu.Lock()
	defer d.w.mu.Unlock()
	d.w.event("tag " + id + " " + repo + ":" + tag)
	d.w.tags[repo+":"+tag] = id
	return nil
}

// worldContainers lists the world's containers for ListContainers.
func (d *fakeDocker) worldContainers(o dockerapi.ListContainersOptions) ([]dockerapi.ContainerSummary, error) {
	if d.w == nil {
		return nil, nil
	}
	d.w.mu.Lock()
	defer d.w.mu.Unlock()
	d.w.listCalls++
	d.w.listsSinceUp++
	if d.w.failListAt > 0 && d.w.listsSinceUp == d.w.failListAt {
		return nil, errors.New("fakeDocker: the daemon dropped the connection")
	}
	var out []dockerapi.ContainerSummary
	for _, id := range slices.Sorted(maps.Keys(d.w.containers)) {
		ct := d.w.containers[id]
		if d.matches(ct.Config.Labels, o.Filters) {
			out = append(out, dockerapi.ContainerSummary{ID: id, Labels: ct.Config.Labels, State: ct.State.Status})
		}
	}
	return out, nil
}

// deployRunner runs the deploy tests' commands against the world, and
// records them in the rig's runner.
type deployRunner struct {
	w *world
	f *fakeRunner
}

func (d deployRunner) record(cmd core.Cmd) {
	d.f.mu.Lock()
	defer d.f.mu.Unlock()
	d.f.calls = append(d.f.calls, cmd)
}

func (d deployRunner) Run(ctx context.Context, cmd core.Cmd) (core.CmdResult, error) {
	d.record(cmd)
	switch cmd.Path {
	case platform.GitPath:
		if d.w.realGit && cmd.Args[2] != "fetch" {
			var out bytes.Buffer
			err := runGit(ctx, cmd, &out)
			var x *platform.StreamExit
			if errors.As(err, &x) {
				return core.CmdResult{ExitCode: x.Code, Stderr: []byte(x.Stderr)}, nil
			}
			return core.CmdResult{Stdout: out.Bytes()}, err
		}
		return d.w.git(cmd)
	case update.DockerPath:
		if d.w.onConfig != nil && slices.Contains(cmd.Args, "config") {
			return d.w.onConfig(ctx)
		}
		return d.w.compose(cmd)
	}
	return core.CmdResult{}, nil
}

func (d deployRunner) Stream(context.Context, string, []string, func([]byte) error) error {
	return errors.New("deployRunner: Stream")
}

func (d deployRunner) Pipe(ctx context.Context, cmd core.Cmd, _ io.Reader, out io.Writer) error {
	d.record(cmd)
	switch {
	case d.w.realGit:
		return runGit(ctx, cmd, out)
	case cmd.Args[2] != "archive":
		return nil // The world's containers write nothing in a checkout.
	case d.w.onArchive != nil:
		return d.w.onArchive(ctx)
	}
	return d.w.archive(cmd, out)
}

// memEffects is the effect journal of change id in memory.
type memEffects struct {
	id   string
	mu   sync.Mutex
	list []core.Effect
}

func (j *memEffects) Intend(_ context.Context, e core.Effect, _ []byte) (int, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	e.ChangeID, e.Seq, e.State = j.id, len(j.list)+1, core.EffectIntended
	j.list = append(j.list, e)
	return e.Seq, nil
}

func (j *memEffects) set(seq int, from, to core.EffectState, post *core.StateDoc) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if seq < 1 || seq > len(j.list) || j.list[seq-1].State != from {
		return errors.New("memEffects: an illegal transition")
	}
	j.list[seq-1].State, j.list[seq-1].Post = to, post
	return nil
}

func (j *memEffects) Made(_ context.Context, seq int, _ string, post core.StateDoc) error {
	return j.set(seq, core.EffectIntended, core.EffectMade, &post)
}

func (j *memEffects) Skipped(_ context.Context, seq int) error {
	return j.set(seq, core.EffectIntended, core.EffectSkipped, nil)
}

func (j *memEffects) List(context.Context) ([]core.Effect, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return slices.Clone(j.list), nil
}

func (j *memEffects) Secret(context.Context, int) ([]byte, error) { return nil, nil }

// deployRig is a rig with stack shop created and a world with no commit
// yet.
type deployRig struct {
	*rig
	w *world
	n int
}

func newDeployRig(t *testing.T) *deployRig {
	t.Helper()
	r := newRig(t)
	r.done(refCreate, shopHTTPS)
	return &deployRig{rig: r, w: newWorld(t, r)}
}

func (r *deployRig) handler() deploy { return deploy{m: r.m} }

// changeEnv is the env of a deploy change's task, with a journal of its
// own, as principal p.
func (r *deployRig) changeEnv(p core.Principal) (core.Env, *memEffects) {
	r.n++
	j := &memEffects{id: fmt.Sprintf("c-deploy-%d", r.n)}
	env := r.env
	env.Exec, env.Effects, env.ChangeID, env.Principal = deployRunner{w: r.w, f: r.run}, j, j.id, p
	return env, j
}

func (r *deployRig) planEnv() core.Env {
	env := r.env
	env.Exec = deployRunner{w: r.w, f: r.run}
	return env
}

func (r *deployRig) planDeploy(name, commit string) (core.PlanOutcome, error) {
	return r.handler().Plan(context.Background(), r.planEnv(), DeployInput{Name: name, Commit: commit})
}

// deploy runs a deploy's task as rigAdmin and answers its error and its
// effect.
func (r *deployRig) deploy(name, commit string) (Deployed, core.Effect, error) {
	r.t.Helper()
	env, j := r.changeEnv(rigAdmin)
	out, err := r.handler().Task(context.Background(), env, DeployInput{Name: name, Commit: commit})
	list, _ := j.List(context.Background())
	var e core.Effect
	if len(list) == 1 {
		e = list[0]
	} else if len(list) > 1 {
		r.t.Fatalf("a deploy journaled %d effects, want at most 1", len(list))
	}
	return out, e, err
}

func (r *deployRig) mustDeploy(name, commit string) core.Effect {
	r.t.Helper()
	_, e, err := r.deploy(name, commit)
	if err != nil {
		r.t.Fatalf("deploy of %s: %v", commit[:2], err)
	}
	if e.State != core.EffectMade {
		r.t.Fatalf("the deploy's effect is %s, want made", e.State)
	}
	return e
}

// undo runs the undo of a deploy's effect, which goes under the deploy's
// change, as principal p.
func (r *deployRig) undo(e core.Effect, p core.Principal) error {
	env, _ := r.changeEnv(p)
	env.ChangeID, e.UndoTo = e.ChangeID, &e.Before
	_, err := r.handler().Inverse(context.Background(), env, e)
	return err
}

type deployRow struct {
	actor, from, to, result string
}

// deploys are stack name's deploy rows, newest first.
func (r *deployRig) deploys(name string) []deployRow {
	r.t.Helper()
	rows, err := r.db.Read().Query(`SELECT actor, from_commit, to_commit, result FROM stacks_deploys WHERE stack = ? ORDER BY id DESC`, name)
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []deployRow
	for rows.Next() {
		var d deployRow
		if err := rows.Scan(&d.actor, &d.from, &d.to, &d.result); err != nil {
			r.t.Fatal(err)
		}
		out = append(out, d)
	}
	return out
}

func (r *deployRig) deployedNow(name string) string {
	r.t.Helper()
	commit, err := deployedCommit(context.Background(), r.db.Read(), name)
	if err != nil {
		r.t.Fatal(err)
	}
	return commit
}

func (r *deployRig) repo(name string) string { return filepath.Join(r.treeDir, name, repoDir) }

// repoFile is a file of stack name's checkout, empty when missing.
func (r *deployRig) repoFile(name, rel string) string {
	b, err := os.ReadFile(filepath.Join(r.repo(name), rel)) //nolint:gosec // G304: a test's own file
	if err != nil {
		return ""
	}
	return string(b)
}

const webCompose = `services:
  web:
    image: nginx:1
    volumes:
      - ${DARKPANEL_STACK_DATA}/db:/var/lib/db
`

// compose is a Compose file of the given services, each with an image and
// a writable bind of data directory db.
func compose(images map[string]string) string {
	var b strings.Builder
	b.WriteString("services:\n")
	for _, name := range slices.Sorted(maps.Keys(images)) {
		fmt.Fprintf(&b, "  %s:\n    image: %s\n    volumes:\n      - ${DARKPANEL_STACK_DATA}/db:/var/lib/%s\n", name, images[name], name)
	}
	return b.String()
}

func wantCode(t *testing.T, err error, code errcode.Code) {
	t.Helper()
	if got := errcode.From(err).Code; err == nil || got != code {
		t.Fatalf("error = %v (%s), want %s", err, got, code)
	}
}

func hasEvent(events []string, prefix string) bool {
	return slices.ContainsFunc(events, func(e string) bool { return strings.HasPrefix(e, prefix) })
}

func TestDeploySpec(t *testing.T) {
	r := newRig(t)
	def, ok := r.reg.Action(core.ActionRef{Name: "stacks.stack.deploy", Version: 1})
	if !ok {
		t.Fatal("stacks.stack.deploy is not registered")
	}
	s := def.Spec
	// A Git server that hangs uses the fetch's whole time, and the plan then
	// still reads the commit with git and Compose.
	if took := planLockWait + planFetchTimeout; s.AnswerLimit() < took+30*time.Second {
		t.Errorf("the plan may take %s to answer, and its wait and its fetch alone can take %s", s.AnswerLimit(), took)
	}
	if s.Class != core.ClassCompensable || !s.Task || !s.LongRunning || s.ApplyTimeout != 30*time.Minute || s.MinScope != core.ScopeOperate ||
		s.Side != core.SideAgent || s.StepUp || s.UndoStepUp || s.TypedConfirmation {
		t.Errorf("spec = %+v, want a compensable operate task action of 30 minutes", s)
	}
	keys, err := s.LockKeysFor(json.RawMessage(`{"name":"shop"}`))
	if err != nil || !slices.Equal(keys, []string{"compose:shop", "stacks:shop"}) {
		t.Errorf("locks %q (%v), want compose:shop and stacks:shop", keys, err)
	}
}

// countedFiles records what is made and written through its trees, which sync
// it to the disk. What goes through a tree's Scratch is not recorded.
type countedFiles struct {
	core.FileWriter
	written *[]string
}

func (f countedFiles) Tree(root string) (core.TreeFiles, error) {
	tree, err := f.FileWriter.Tree(root)
	return countedTree{TreeFiles: tree, written: f.written}, err
}

type countedTree struct {
	core.TreeFiles
	written *[]string
}

func (c countedTree) MkdirAll(rel string, mode os.FileMode) error {
	*c.written = append(*c.written, rel)
	return c.TreeFiles.MkdirAll(rel, mode)
}

func (c countedTree) WriteFile(rel string, data []byte, mode os.FileMode) error {
	*c.written = append(*c.written, rel)
	return c.TreeFiles.WriteFile(rel, data, mode)
}

func TestDeployPlan(t *testing.T) {
	t.Run("previews the extract with its paths on the checkout", func(t *testing.T) {
		r := newDeployRig(t)
		r.w.commit(c1, map[string]string{
			"compose.yaml": `services:
  web:
    image: nginx:1
    environment:
      SIBLING: "@DIR@x/f"
      TOKEN: S3CRET-VALUE
    env_file: app.env
    volumes:
      - ./conf:/etc/conf:ro
      - ${DARKPANEL_STACK_DATA}/db:/var/lib/db
    secrets: [s]
secrets:
  s:
    file: ./s.txt
`, "conf/site.conf": "x", "app.env": "A=1\n", "s.txt": "s\n"})
		pv, err := r.planDeploy("shop", c1)
		if err != nil {
			t.Fatalf("plan: %v", err)
		}
		v := r.gitVectors()
		if !slices.ContainsFunc(v, func(s string) bool { return strings.HasPrefix(s, "clone ") }) {
			t.Errorf("the plan did not fetch: %q", v)
		}
		if len(r.w.configCalls) != 1 {
			t.Fatalf("config ran in %q, want once in the extract", r.w.configCalls)
		}
		extract := r.w.configCalls[0]
		id, ok := strings.CutPrefix(extract, filepath.Join(r.treeDir, "shop", planDirPrefix))
		if !ok || len(id) != 16 {
			t.Fatalf("config ran in %s, want %s<id>", extract, filepath.Join(r.treeDir, "shop", planDirPrefix))
		}
		if _, err := os.Lstat(extract); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the extract %s is still there after the plan: %v", extract, err)
		}
		if len(r.w.resolvedSeen) != 1 {
			t.Fatalf("CheckResolved ran %d times, want once", len(r.w.resolvedSeen))
		}
		seen := string(r.w.resolvedSeen[0])
		repo := r.repo("shop")
		for _, want := range []string{repo + "/conf", repo + "/app.env", repo + "/s.txt", extract + "x/f"} {
			if !strings.Contains(seen, `"`+want+`"`) {
				t.Errorf("CheckResolved was given no %s:\n%s", want, seen)
			}
		}
		if strings.Contains(seen, extract+"/") {
			t.Errorf("CheckResolved was given a path below the extract:\n%s", seen)
		}
		if !says(pv.Diff, "first deploy") || !says(pv.Diff, "service web is added") || !says(pv.Diff, "data/db") {
			t.Errorf("diff = %+v, want the first deploy, service web added and its data directory", pv.Diff)
		}
		r.leaks([]string{"S3CRET-VALUE", "hunter2"}, pv.Diff)
		pv2, err := r.planDeploy("shop", c1)
		if err != nil || pv2.StateHash != pv.StateHash {
			t.Errorf("a second plan of the same deploy = %v, hash %s; want hash %s", err, pv2.StateHash, pv.StateHash)
		}
	})

	t.Run("shows the commit range and the service diff", func(t *testing.T) {
		r := newDeployRig(t)
		r.w.commit(c1, map[string]string{"compose.yaml": compose(map[string]string{"web": "nginx:1", "old": "redis:7", "api": "app:1"})})
		r.mustDeploy("shop", c1)
		r.w.commit(c2, map[string]string{"compose.yaml": compose(map[string]string{"web": "nginx:2", "api": "app:1", "worker": "app:1"}) +
			"    environment:\n      MODE: S3CRET-MODE\n"})
		r.w.commit(c3, map[string]string{"compose.yaml": compose(map[string]string{"web": "nginx:2"})})
		pv, err := r.planDeploy("shop", c3)
		if err != nil {
			t.Fatalf("plan: %v", err)
		}
		for _, want := range []string{
			"commit " + c1[:7] + " → " + c3[:7] + ": 2 commits", c2[:7] + " Change c2", c3[:7] + " Change c3",
			"service api is removed", "service old is removed", "service web: image changed",
		} {
			if !says(pv.Diff, want) {
				t.Errorf("diff has no %q: %+v", want, pv.Diff)
			}
		}
		pv, err = r.planDeploy("shop", c2)
		if err != nil {
			t.Fatalf("plan: %v", err)
		}
		for _, want := range []string{"service worker is added", "service old is removed", "service web: image changed", "service api is unchanged"} {
			if !says(pv.Diff, want) {
				t.Errorf("diff has no %q: %+v", want, pv.Diff)
			}
		}
		r.w.commit(c3, map[string]string{"compose.yaml": compose(map[string]string{"web": "nginx:1", "old": "redis:7", "api": "app:1"}) +
			"    environment:\n      MODE: S3CRET-MODE\n"})
		pv, err = r.planDeploy("shop", c3)
		if err != nil {
			t.Fatalf("plan: %v", err)
		}
		if !says(pv.Diff, "service web: configuration changed (environment)") || says(pv.Diff, "service web: image changed") {
			t.Errorf("diff = %+v, want web's environment named as changed and its image not", pv.Diff)
		}
		r.leaks([]string{"S3CRET-MODE"}, pv.Diff)
	})

	t.Run("refusals", func(t *testing.T) {
		r := newDeployRig(t)
		r.w.commit(c1, map[string]string{"compose.yaml": "services:\n  web:\n    image: nginx:1\n    privileged: true\n"})
		_, err := r.planDeploy("shop", c1)
		wantCode(t, err, errcode.StacksRestricted)
		if !core.IsDefinite(err) || len(r.w.configCalls) != 0 {
			t.Errorf("a raw refusal = %v after config ran in %q; want Definite before config", err, r.w.configCalls)
		}
		_, err = r.planDeploy("shop", c3)
		wantCode(t, err, errcode.NotFound)
		r.w.archiveErr = errors.New("platform: /usr/bin/git exited with status 128: fatal: unable to read tree: Input/output error")
		_, err = r.planDeploy("shop", c1)
		wantCode(t, err, errcode.Unavailable)
		r.w.archiveErr = nil
		_, err = r.planDeploy("shop", "C1")
		wantCode(t, err, errcode.InvalidInput)
		_, err = r.planDeploy("nope", c1)
		wantCode(t, err, errcode.NotFound)
		r.w.commit(c2, map[string]string{"other.yaml": webCompose})
		_, err = r.planDeploy("shop", c2)
		wantCode(t, err, errcode.InvalidInput)

		r.w.commit(c3, map[string]string{"compose.yaml": webCompose})
		r.w.configExit = 1
		_, err = r.planDeploy("shop", c3)
		wantCode(t, err, errcode.DockerComposeUnavailable)
		r.leaks([]string{"hunter2"}, err.Error())
		r.w.configExit = 0

		unlock, ok, err := tryLockStack(filepath.Join(r.treeDir, "shop"))
		if err != nil || !ok {
			t.Fatal(err)
		}
		_, err = r.planDeploy("shop", c3)
		unlock()
		wantCode(t, err, errcode.ChangeBusy)
		if _, err := r.planDeploy("shop", c3); err != nil {
			t.Errorf("a plan once the mutex is free: %v", err)
		}
		entries, _ := os.ReadDir(filepath.Join(r.treeDir, "shop"))
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), planDirPrefix) {
				t.Errorf("plan directory %s is left behind", e.Name())
			}
		}
	})

	t.Run("the extract is not written through the tree", func(t *testing.T) {
		r := newDeployRig(t)
		var written []string
		r.env.Files = countedFiles{FileWriter: r.env.Files, written: &written}
		r.w.commit(c1, map[string]string{"compose.yaml": webCompose, "deep/er/file": "x"})
		if _, err := r.planDeploy("shop", c1); err != nil || len(r.w.configCalls) != 1 {
			t.Fatalf("plan: %v after config ran in %q", err, r.w.configCalls)
		}
		if len(written) != 0 {
			t.Errorf("the tree, which syncs each file to the disk, wrote %q", written)
		}
	})

	t.Run("a trusted stack is not checked", func(t *testing.T) {
		r := newDeployRig(t)
		r.exec("UPDATE stacks_stacks SET trusted = 1 WHERE name = 'shop'")
		r.w.commit(c1, map[string]string{"compose.yaml": "services:\n  web:\n    image: nginx:1\n    privileged: true\n"})
		pv, err := r.planDeploy("shop", c1)
		if err != nil || !says(pv.Diff, "trusted with root") || len(r.w.resolvedSeen) != 0 {
			t.Errorf("plan = %+v, %v after %d resolved checks; want it previewed unchecked", pv.Diff, err, len(r.w.resolvedSeen))
		}
	})

	t.Run("a trusted stack that would have to be built", func(t *testing.T) {
		r := newDeployRig(t)
		r.exec("UPDATE stacks_stacks SET trusted = 1 WHERE name = 'shop'")
		plan := func(service string) (core.PlanOutcome, error) {
			r.w.commit(c1, map[string]string{"compose.yaml": "services:\n  web:\n    build: {context: .}\n" + service})
			return r.planDeploy("shop", c1)
		}
		for _, service := range []string{"", "    image: S3CRET/web:1\n    pull_policy: never\n", "    image: S3CRET/web:1\n    pull_policy: build\n"} {
			_, err := plan(service)
			wantCode(t, err, errcode.DockerComposeUnavailable)
			if !strings.Contains(err.Error(), "service web has a build section") || !strings.Contains(err.Error(), noBuilds) || strings.Contains(err.Error(), "S3CRET") {
				t.Errorf("%q is refused with %v", service, err)
			}
		}
		pv, err := plan("    image: example/web:1\n")
		if err != nil || !says(pv.Diff, "the deploy fails unless a registry has the image") {
			t.Errorf("an image that a registry may have: %+v, %v", pv.Diff, err)
		}
		r.w.known["shop-web"] = true
		if pv, err = plan(""); err != nil || says(pv.Diff, "build") {
			t.Errorf("an image that somebody built on the host: %+v, %v", pv.Diff, err)
		}
	})
}

// An apply writes the .env file from the stored values before its up. A plan
// shows what that up will run, so it takes the stored values too: it needs no
// file on the host, believes none and leaves none.
func TestPlansTakeTheStoredEnv(t *testing.T) {
	const tag, token, edited = "1.27", "t0k3n-S3CRET", "1.26"
	for name, plan := range map[string]func(*deployRig) (core.PlanOutcome, error){
		"deploy": func(r *deployRig) (core.PlanOutcome, error) { return r.planDeploy("shop", c2) },
		"update": func(r *deployRig) (core.PlanOutcome, error) { return r.planUpdate("shop") },
	} {
		for how, text := range map[string]string{"lost": "", "edited": "TAG='" + edited + "'\nTOKEN='other'\n"} {
			t.Run(name+" with the file "+how, func(t *testing.T) {
				r := newDeployRig(t)
				file := "services:\n  web:\n    image: nginx:${TAG}\n    environment:\n      TOKEN: ${TOKEN}\n    volumes:\n      - ${DARKPANEL_STACK_DATA}/db:/db\n"
				r.w.commit(c1, map[string]string{"compose.yaml": file})
				r.w.commit(c2, map[string]string{"compose.yaml": file + "    restart: always\n"})
				r.done(refSecrets, SecretsInput{Name: "shop", Env: map[string]string{"TAG": tag, "TOKEN": token}})
				r.mustDeploy("shop", c1)

				host := filepath.Join(r.treeDir, "shop", envFileName)
				if err := os.Remove(host); err != nil {
					t.Fatal(err)
				}
				if text != "" {
					if err := os.WriteFile(host, []byte(text), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				r.w.resolvedSeen, r.w.envHanded = nil, nil
				pv, err := plan(r)
				if err != nil {
					t.Fatalf("the plan: %v", err)
				}
				for _, cfg := range r.w.resolvedSeen {
					if !strings.Contains(string(cfg), `"nginx:`+tag+`"`) || !strings.Contains(string(cfg), token) {
						t.Errorf("the plan checked %s, want the stored values in it", cfg)
					}
				}
				if len(r.w.resolvedSeen) == 0 || says(pv.Diff, "service web: image changed") || says(pv.Diff, "is replaced by") {
					t.Errorf("the plan checked %d configurations and shows %+v; want web's image unchanged", len(r.w.resolvedSeen), pv.Diff)
				}
				r.leaks([]string{token}, pv)

				if b, err := os.ReadFile(host); string(b) != text || (err == nil) != (text != "") { //nolint:gosec // G304: a test's own file
					t.Errorf("after the plan the host's file holds %q (%v), want it left %s", b, err, how)
				}
				for _, e := range r.w.envHanded {
					if !strings.HasPrefix(e.path, r.m.d.runtime+"/") || e.mode != 0o600 || e.dirMode != 0o700 {
						t.Errorf("Compose read %s of mode %o in a directory of mode %o; want 600 in one of 700 in the runtime directory", e.path, e.mode, e.dirMode)
					}
				}
				for _, dir := range []string{r.treeDir, r.m.d.runtime} {
					if err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
						if err != nil || d.IsDir() {
							return err
						}
						b, err := os.ReadFile(p) //nolint:gosec // G304: a test's own tree
						if strings.Contains(string(b), token) {
							t.Errorf("the plan left the token in %s", p)
						}
						return err
					}); err != nil {
						t.Fatal(err)
					}
				}
			})
		}
	}
}

// Compose makes a container anew when an env value it uses changed since the last
// deploy, though the commit says the same of its service.
func TestDeployPlanNamesServicesWithAnotherEnv(t *testing.T) {
	const old, now = "0ld-S3CRET", "n3w-S3CRET"
	const anew, same = "service web: configuration changed (env values or settings of the stack)", "service web is unchanged"
	file := "services:\n  web:\n    image: nginx:1\n    environment:\n      TOKEN: ${TOKEN}\n  db:\n    image: redis:7\n"
	r := newDeployRig(t)
	r.w.commit(c1, map[string]string{"compose.yaml": file})
	r.w.commit(c2, map[string]string{"compose.yaml": file + "    restart: always\n"})
	env := func(token string) core.ChangeView {
		return r.done(refSecrets, SecretsInput{Name: "shop", Env: map[string]string{"TOKEN": token}})
	}
	plan := func(when, commit, want, not string) core.PlanOutcome {
		t.Helper()
		pv, err := r.planDeploy("shop", commit)
		if err != nil || !says(pv.Diff, want) || not != "" && says(pv.Diff, not) {
			t.Errorf("%s the plan says %+v (%v), want %q and not %q", when, pv.Diff, err, want, not)
		}
		r.leaks([]string{old, now}, pv)
		return pv
	}
	env(old)
	r.mustDeploy("shop", c1)
	before := plan("after a deploy", c1, same, anew)
	set := env(now)
	if pv := plan("after an env value changed", c1, anew, same); pv.StateHash == before.StateHash {
		t.Error("a plan made before an env value changed can still be applied, though it does not name web")
	}
	if pv := plan("with a commit that changes db", c2, anew, same); !says(pv.Diff, "service db: configuration changed (restart)") {
		t.Errorf("the plan of c2 says %+v, want db changed by the commit alone", pv.Diff)
	}
	host := filepath.Join(r.treeDir, "shop", envFileName)
	for how, change := range map[string]func() error{
		"lost":   func() error { return os.Remove(host) },
		"edited": func() error { return os.WriteFile(host, []byte("TOKEN='"+old+"'\n"), 0o600) },
	} {
		if err := change(); err != nil {
			t.Fatal(err)
		}
		plan("with the host's file "+how, c1, anew, same)
	}
	r.rig.undo(set.ID)
	plan("after the value was put back", c1, same, anew)

	// Compose hashes the ID of web's container with the service that uses its network.
	const perhaps = ": configuration changed (perhaps env values or settings of the stack)"
	r.exec("UPDATE stacks_stacks SET trusted = 1 WHERE name = 'shop'")
	r.w.commit(c3, map[string]string{"compose.yaml": file + "  vpn:\n    image: app:1\n    network_mode: service:web\n"})
	r.mustDeploy("shop", c3)
	r.w.containers["shop-vpn"].Config.Labels[configHashLabel] = "of more than the file says"
	if pv := plan("with a shared network", c3, "service vpn"+perhaps, "service vpn is unchanged"); !says(pv.Diff, same) {
		t.Errorf("the plan of c3 says %+v, want %q", pv.Diff, same)
	}
	r.w.failListAt = r.w.listsSinceUp + 1
	plan("without an answer of Docker", c3, "service web"+perhaps, same)
}

// A deploy's plan compares with what the containers run, which is not what the
// deployed commit names after an undo or with a new env value, and says what an
// undo does not put back.
func TestPlansNameWhatRuns(t *testing.T) {
	const file = "services:\n  web:\n    image: nginx:1\n  db:\n    image: db:${TAG}\n"
	const (
		moved   = "service db: image changed"
		another = "service db runs another image than commit "
	)
	r := newDeployRig(t)
	tag := func(v string) {
		r.done(refSecrets, SecretsInput{Name: "shop", Env: map[string]string{"TAG": v}})
	}
	plan := func(when string, want, not []string) {
		t.Helper()
		pv, err := r.planDeploy("shop", c1)
		if err != nil {
			t.Fatal(when, err)
		}
		for _, text := range want {
			if !says(pv.Diff, text) {
				t.Errorf("%s the plan says %+v, want %q", when, pv.Diff, text)
			}
		}
		for _, text := range not {
			if says(pv.Diff, text) {
				t.Errorf("%s the plan says %+v, not wanted: %q", when, pv.Diff, text)
			}
		}
		r.leaks([]string{"8-S3CRET", "9-S3CRET"}, pv)
	}
	tag("8-S3CRET")
	r.w.commit(c1, map[string]string{"compose.yaml": file})
	plan("of a first deploy", nil, []string{pullsMoved, dataStays, "no container"})
	r.mustDeploy("shop", c1)
	plan("after a deploy", []string{"service web is unchanged", "service db is unchanged", pullsMoved, dataStays}, []string{moved, another})
	tag("9-S3CRET")
	plan("with a new tag", []string{moved, another, dataStays}, nil)

	tag("8-S3CRET")
	delete(r.w.containers, "shop-web")
	plan("without a container", []string{"service web has no container and gets one", "service db is unchanged"}, []string{"service web is unchanged"})
	scaled := file + "  job:\n    image: job:1\n    scale: 0\n  off:\n    image: off:1\n    deploy:\n      replicas: 0\n"
	r.w.archives[c1] = map[string]string{"compose.yaml": scaled}
	r.mustDeploy("shop", c1)
	delete(r.w.containers, "shop-job")
	delete(r.w.containers, "shop-off")
	plan("of services that want none", []string{"service job is unchanged", "service off is unchanged"}, []string{"no container"})

	pv, err := r.planUpdate("shop")
	if err != nil || !says(pv.Diff, dataStays) {
		t.Errorf("the plan of an update says %+v (%v), want %q", pv.Diff, err, dataStays)
	}
}

// Compose fills a variable without a value with an empty text and only warns.
func TestPlansNameVariablesWithoutAValue(t *testing.T) {
	r := newDeployRig(t)
	r.done(refSecrets, SecretsInput{Name: "shop", Env: map[string]string{"DB_NAME": "S3CRET"}})
	r.w.commit(c1, map[string]string{"compose.yaml": "services:\n  db:\n    image: db:1\n    environment:\n" +
		"      A: ${DB_PASWORD}\n      B: ${DB_NAME}\n      C: ${DB_USER}\n      D: x${DB_USER}\n"})
	named := func(diff []core.DiffLine) (names []string) {
		for _, l := range diff {
			if rest, ok := strings.CutPrefix(l.Text, "variable "); ok {
				names = append(names, strings.Fields(rest)[0])
			}
		}
		return names
	}
	check := func(want ...string) {
		t.Helper()
		pv, err := r.planDeploy("shop", c1)
		if err != nil || !slices.Equal(named(pv.Diff), want) {
			t.Errorf("the plan of a deploy says %+v (%v), want the variables %q", pv.Diff, err, want)
		}
		r.leaks([]string{"S3CRET"}, pv)
	}
	check("DB_PASWORD", "DB_USER")
	r.mustDeploy("shop", c1)
	if pv, err := r.planUpdate("shop"); err != nil || !slices.Equal(named(pv.Diff), []string{"DB_PASWORD", "DB_USER"}) {
		t.Errorf("the plan of an update says %+v (%v), want both variables", pv.Diff, err)
	}
	r.done(refSecrets, SecretsInput{Name: "shop", Env: map[string]string{"DB_PASWORD": "S3CRET", "DB_USER": "S3CRET"}})
	check()

	const (
		inWord  = "write $$ for a $"
		further = "a file that the Compose files read"
	)
	for value, want := range map[string]struct {
		names []string
		says  string
	}{
		"A: $PLAIN": {[]string{"PLAIN"}, ""}, `A: "$PLAIN"`: {[]string{"PLAIN"}, ""}, "- A=$PLAIN": {[]string{"PLAIN"}, ""},
		"A: x${PLAIN}y": {[]string{"PLAIN"}, ""}, "A: pa$FRAGMENT": {nil, inWord}, `A: "ab-$FRAGMENT"`: {nil, inWord},
		"A: db://shop:$FRAGMENT@db/shop": {nil, inWord}, `A: "$FRAGMENT@x"`: {nil, inWord}, "- A=x?password=$FRAGMENT": {nil, inWord},
	} {
		r.w.commit(c2, map[string]string{"compose.yaml": "services:\n  db:\n    image: db:1\n    environment:\n      " + value + "\n"})
		pv, err := r.planDeploy("shop", c2)
		if err != nil || !slices.Equal(named(pv.Diff), want.names) || says(pv.Diff, inWord) != (want.says != "") || says(pv.Diff, further) {
			t.Errorf("%s: the plan says %+v (%v), want %q named and %q", value, pv.Diff, err, want.names, want.says)
		}
		r.leaks([]string{"FRAGMENT"}, pv)
	}
	r.w.commit(c3, map[string]string{"compose.yaml": "services:\n  db:\n    image: db:1\n", "included/db.yaml": "A: ${FRAGMENT}\n"})
	pv, err := r.planDeploy("shop", c3)
	if err != nil || len(named(pv.Diff)) != 0 || !says(pv.Diff, further) || says(pv.Diff, inWord) {
		t.Errorf("the plan says %+v (%v), want that another file uses a variable", pv.Diff, err)
	}
	r.leaks([]string{"FRAGMENT"}, pv)
}

// The hash Compose writes on a container covers what the service's env_file
// holds, as if the Compose file did.
func TestConfigHashesCoverAnEnvFile(t *testing.T) {
	run, dir := machineCompose(t), t.TempDir()
	hashes := func(env string) []string {
		file := filepath.Join(dir, "compose.yaml")
		for path, text := range map[string]string{file: "services:\n  web:\n    image: nginx:1\n" + env, filepath.Join(dir, "app.env"): "A=1\n"} {
			if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		st := stackCtx{exec: run, name: "shop", runtime: dir, trusted: true, lstat: enginetest.Lstat, readFile: enginetest.ReadFile,
			project: update.Project{Name: "shop", Dir: dir, Files: []string{file}}}
		cfg, err := composeConfig(context.Background(), st)
		if err != nil {
			t.Fatal(err)
		}
		got, err := configHashes(context.Background(), st, cfg)
		if err != nil || len(got["web"]) != 2 {
			t.Fatalf("hashes %q (%v), want two of web", got, err)
		}
		return got["web"]
	}
	if want, got := hashes("    environment: {A: \"1\"}\n"), hashes("    env_file: app.env\n"); !slices.Contains(got, want[0]) {
		t.Errorf("the hashes of a service with an env_file are %q, want %s among them", got, want[0])
	}
}

// What a failed docker compose config tells the operator to run has to show them
// the failure. The files of a commit whose deploy was refused are gone: the plan
// removed them, or the previous commit is checked out again.
func TestConfigFailureSaysWhereToLook(t *testing.T) {
	const inClone, onHost = "to see why, run docker compose config in a clone of the repository at commit ", "to see why, run this on the host: "
	start := func(t *testing.T) *deployRig {
		t.Helper()
		r := newDeployRig(t)
		r.done(refEdit, EditInput{Name: "shop", Subdirectory: ptr("my app")})
		r.w.commit(c1, map[string]string{"my app/compose.yaml": webCompose})
		r.w.commit(c2, map[string]string{"my app/compose.yaml": webCompose + "    restart: always\n"})
		return r
	}
	for name, c := range map[string]struct {
		run    func(r *deployRig) error
		commit string
	}{
		"the plan of a deploy":  {func(r *deployRig) error { _, err := r.planDeploy("shop", c2); return err }, c2},
		"a deploy":              {func(r *deployRig) error { _, _, err := r.deploy("shop", c2); return err }, c2},
		"the plan of an update": {func(r *deployRig) error { _, err := r.planUpdate("shop"); return err }, ""},
		"an update":             {func(r *deployRig) error { _, _, err := r.update("shop"); return err }, ""},
		"an undo to the commit of c1": {func(r *deployRig) error {
			return r.undo(core.Effect{Resource: deployEffectPrefix + "shop", Before: deployState{Commit: c1}.doc()}, rigAdmin)
		}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := start(t)
			r.mustDeploy("shop", c1)
			r.w.configExit = 15
			err := c.run(r)
			wantCode(t, err, errcode.DockerComposeUnavailable)
			detail := errcode.From(err).Detail
			if c.commit != "" {
				if !strings.Contains(detail, inClone+c.commit[:7]) || strings.Contains(detail, r.treeDir) {
					t.Errorf("error %q; want it to name commit %s and no path of the host", detail, c.commit[:7])
				}
				return
			}
			_, command, _ := strings.Cut(detail, onHost)
			command, _, _ = strings.Cut(command, "; nothing was")
			out, err := exec.Command("/bin/sh", "-c", "printf '%s\\n' "+command).Output() //nolint:gosec // G204: the shell reads it as the operator's would
			words := strings.Split(strings.TrimSpace(string(out)), "\n")
			if want := append([]string{"HOME=", "DOCKER_CONFIG=" + engine.DockerConfigDir, "docker"}, r.m.project(*r.row("shop")).Args("config", "--format", "json")...); err != nil || !slices.Equal(words, want) {
				t.Fatalf("error %q: a shell reads the command as %q (%v), want %q", detail, words, err, want)
			}
			for _, w := range words {
				if strings.HasPrefix(w, "/") {
					if _, err := os.Stat(w); err != nil {
						t.Errorf("the command names %s, which is not there: %v", w, err)
					}
				}
			}
			if got := r.repoFile("shop", "my app/compose.yaml"); strings.Contains(got, "always") {
				t.Errorf("the checkout holds\n%s\nwant commit c1, which failed", got)
			}
		})
	}
}

// The same goes for a pull or an up that failed, when the deploy has put another
// commit back by then: a pull shows the failure in a clone too, and nothing
// on the host shows that of the up.
func TestPullFailureSaysWhereToLook(t *testing.T) {
	const failed, onHost = " command of project shop failed with exit status 1; ", "to see why, run this on the host: HOME= DOCKER_CONFIG=/var/lib/darkpanel/agent/docker-config docker compose --project-directory "
	for name, c := range map[string]struct {
		verb, runs, deploys, want string
	}{
		"a pull":                         {"pull", c1, c2, "to see why, run docker compose pull in a clone of the repository at commit " + c2[:7] + "; commit " + c1[:7]},
		"an up":                          {"up", c1, c2, "what it printed is not shown, because it can hold env values; commit " + c1[:7]},
		"a pull of the commit that runs": {"pull", c1, c1, onHost},
		"a pull of a first deploy":       {"pull", "", c1, onHost},
	} {
		t.Run(name, func(t *testing.T) {
			r := newDeployRig(t)
			r.w.commit(c1, map[string]string{"compose.yaml": webCompose})
			r.w.commit(c2, map[string]string{"compose.yaml": webCompose + "    restart: always\n"})
			if c.runs != "" {
				r.mustDeploy("shop", c.runs)
			}
			r.w.onCompose = func(call composeCall) {
				if verb, _, _ := strings.Cut(call.verb, " "); verb == c.verb {
					r.w.onCompose = nil
					_ = os.Remove(call.files[0])
				}
			}
			_, _, err := r.deploy("shop", c.deploys)
			wantCode(t, err, errcode.DockerComposeUnavailable)
			if detail := errcode.From(err).Detail; !strings.HasPrefix(detail, "the docker compose "+c.verb+failed+c.want) {
				t.Errorf("error %q, want it to go on with %q", detail, c.want)
			}
		})
	}
}

// A deploy and an update wait as long as the stack says, 3 minutes unless it
// says otherwise. The other tests replace the wait.
func TestHealthWaitIsTheStacksOwn(t *testing.T) {
	r, _ := deployed(t)
	r.m.d.healthWait = 0
	for _, c := range []struct {
		edit *int
		want string
	}{{nil, "within 3 minutes"}, {ptr(7), "within 7 minutes"}} {
		if c.edit != nil {
			r.done(refEdit, EditInput{Name: "shop", HealthWaitMinutes: c.edit})
		}
		pv, err := r.planDeploy("shop", c1)
		if err != nil || !says(pv.Diff, c.want) {
			t.Errorf("the deploy's plan = %+v (%v), want it to wait %q", pv.Diff, err, c.want)
		}
		if pv, err = r.planUpdate("shop"); err != nil || !says(pv.Diff, c.want) {
			t.Errorf("the update's plan = %+v (%v), want it to wait %q", pv.Diff, err, c.want)
		}
	}
}

func TestDeployApply(t *testing.T) {
	r := newDeployRig(t)
	r.w.commit(c1, map[string]string{"compose.yaml": webCompose})
	if err := os.Remove(filepath.Join(r.treeDir, "shop", envFileName)); err != nil {
		t.Fatal(err)
	}
	dataSub := filepath.Join(r.treeDir, "shop", dataDir, "db")
	r.w.onPull = func() {
		info, err := os.Lstat(dataSub)
		ok := err == nil && info.IsDir() && info.Mode().Perm() == 0o755
		r.w.mu.Lock()
		r.w.event(fmt.Sprintf("data dir ready %t", ok))
		r.w.mu.Unlock()
	}
	out, e, err := r.deploy("shop", c1)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.w.checkoutLists) == 0 || r.w.checkoutLists[0] == 0 {
		t.Errorf("container lists before the checkout = %v, want the images recorded first", r.w.checkoutLists)
	}
	if out != (Deployed{Name: "shop", From: "", To: c1}) {
		t.Errorf("output = %+v", out)
	}
	repo := r.repo("shop")
	want := []string{"checkout c1", "config " + repo, "data dir ready true", "pull", "up -d --no-build --remove-orphans"}
	if got := r.w.since(0); !slices.Equal(got, want) {
		t.Errorf("events = %q, want %q", got, want)
	}
	var before deployState
	if err := json.Unmarshal(e.Before.State, &before); err != nil || before.Commit != "" || before.Images.Services == nil {
		t.Errorf("the effect's before state = %s, want no commit and the (empty) image record", e.Before.State)
	}
	var after deployState
	if err := json.Unmarshal(e.Post.State, &after); err != nil || after.Commit != c1 || after.Images.Services["web"].Ref != "nginx:1" {
		t.Errorf("the effect's post state = %s, want commit c1 running nginx:1", e.Post.State)
	}
	var upDir string
	for _, v := range r.run.vectors() {
		if strings.HasSuffix(v, " up -d --no-build --remove-orphans") {
			upDir = readCompose(strings.Fields(strings.TrimPrefix(v, update.DockerPath+" "))).dir
		}
	}
	if upDir != repo {
		t.Errorf("up ran in %q, want the checked directory %s", upDir, repo)
	}
	if got := r.deploys("shop"); !slices.Equal(got, []deployRow{{rigAdmin.Actor, "", c1, deploySucceeded}}) {
		t.Errorf("deploy rows = %+v", got)
	}
	if !strings.Contains(r.envFile("shop"), dataEnv+"=") {
		t.Errorf(".env was not written again before the up: %q", r.envFile("shop"))
	}
	if err := r.handler().Verify(context.Background(), r.planEnv(), DeployInput{Name: "shop", Commit: c1}, out); err != nil {
		t.Errorf("Verify: %v", err)
	}

	t.Run("observe", func(t *testing.T) {
		obs, err := r.handler().Observe(context.Background(), r.planEnv(), e)
		if err != nil || obs.Matches != 1 || !obs.Exclusive || string(obs.Current.State) != string(e.Post.State) {
			t.Errorf("observation = %+v, %v; want the effect's post state", obs, err)
		}
	})
}

// wantKeptLog fails when err sends its reader to the log of a container that was
// replaced, or does not have the end of that log.
func wantKeptLog(t *testing.T, err error) {
	t.Helper()
	if s := errcode.From(err).Detail; strings.Contains(s, "docker logs") || !strings.HasSuffix(s, errcode.AdminsOnly+"\nwhat the container wrote") {
		t.Errorf("error = %q, want the end of the container's log at its end and no advice to read it", s)
	}
}

func TestDeployRollback(t *testing.T) {
	t.Run("a wait failure puts the previous commit and images back", func(t *testing.T) {
		r := newDeployRig(t)
		r.w.commit(c1, map[string]string{"compose.yaml": webCompose})
		r.mustDeploy("shop", c1)
		first := r.w.running("shop")["web"]
		r.w.commit(c2, map[string]string{"compose.yaml": webCompose + "    environment:\n      A: \"2\"\n"})
		r.w.next["nginx:1"], r.w.unhealthy["sha256:next"] = "sha256:next", true
		at := r.w.mark()
		_, e, err := r.deploy("shop", c2)
		wantCode(t, err, errcode.Unavailable)
		if core.IsDefinite(err) || !strings.Contains(err.Error(), "were put back") {
			t.Errorf("error = %v, want a non-Definite failure saying the previous commit was put back", err)
		}
		wantKeptLog(t, err)
		want := []string{"checkout c2", "config " + r.repo("shop"), "pull", "up -d --no-build --remove-orphans",
			"checkout c1", "config " + r.repo("shop"), "tag " + first + " nginx:1", "up -d --no-build --pull missing --remove-orphans"}
		if got := r.w.since(at); !slices.Equal(got, want) {
			t.Errorf("events = %q, want %q", got, want)
		}
		if got := r.w.running("shop")["web"]; got != first {
			t.Errorf("web runs %s after the rollback, want %s", got, first)
		}
		if e.State != core.EffectSkipped {
			t.Errorf("effect is %s, want skipped", e.State)
		}
		if got := r.deploys("shop")[0]; got != (deployRow{rigAdmin.Actor, c1, c2, deployFailed}) || r.deployedNow("shop") != c1 {
			t.Errorf("newest row = %+v, deployed %s; want failed c1→c2 and c1", got, r.deployedNow("shop"))
		}
		if strings.Contains(r.repoFile("shop", "compose.yaml"), "environment") {
			t.Error("the checkout still holds commit c2")
		}
	})

	t.Run("a failed first deploy runs down", func(t *testing.T) {
		r := newDeployRig(t)
		r.w.commit(c1, map[string]string{"compose.yaml": webCompose})
		r.w.unhealthy["sha256:nginx-1-1"] = true
		r.vols("shop-db")
		data := filepath.Join(r.treeDir, "shop", dataDir, "db", "keep.txt")
		r.w.onPull = func() { _ = os.WriteFile(data, []byte("x"), 0o600) }
		at := r.w.mark()
		_, e, err := r.deploy("shop", c1)
		if err == nil || !strings.Contains(err.Error(), "keeping its volumes and data") {
			t.Fatalf("error = %v, want the failure and the down", err)
		}
		wantKeptLog(t, err)
		got := r.w.since(at)
		if got[len(got)-1] != "down" || hasEvent(got, "tag ") {
			t.Errorf("events = %q, want down at the end and no tag", got)
		}
		if len(r.w.running("shop")) != 0 || e.State != core.EffectSkipped {
			t.Errorf("containers %v, effect %s; want none and skipped", r.w.running("shop"), e.State)
		}
		if _, err := os.Stat(data); err != nil {
			t.Errorf("the data file is gone: %v", err)
		}
		for _, v := range r.run.vectors() {
			if strings.Contains(v, "down -v") || strings.Contains(v, "--volumes") {
				t.Errorf("a down removed volumes: %s", v)
			}
		}
		if got := r.deploys("shop"); !slices.Equal(got, []deployRow{{rigAdmin.Actor, "", c1, deployFailed}}) {
			t.Errorf("rows = %+v", got)
		}
	})

	t.Run("the undo does what the rollback does", func(t *testing.T) {
		r := newDeployRig(t)
		r.w.commit(c1, map[string]string{"compose.yaml": webCompose})
		first := r.mustDeploy("shop", c1)
		was := r.w.running("shop")["web"]
		r.w.commit(c2, map[string]string{"compose.yaml": webCompose + "    environment:\n      A: \"2\"\n"})
		r.w.next["nginx:1"] = "sha256:next"
		e := r.mustDeploy("shop", c2)
		if r.w.running("shop")["web"] != "sha256:next" {
			t.Fatal("the second deploy did not move web to the pulled image")
		}
		at := r.w.mark()
		if err := r.undo(e, rigAdmin); err != nil {
			t.Fatal(err)
		}
		want := []string{"checkout c1", "config " + r.repo("shop"), "tag " + was + " nginx:1", "up -d --no-build --pull missing --remove-orphans"}
		if got := r.w.since(at); !slices.Equal(got, want) {
			t.Errorf("events = %q, want %q", got, want)
		}
		if r.w.running("shop")["web"] != was {
			t.Errorf("web runs %s after the undo, want %s", r.w.running("shop")["web"], was)
		}
		at = r.w.mark()
		if err := r.undo(first, rigAdmin); err != nil {
			t.Fatal(err)
		}
		if got := r.w.since(at); !slices.Equal(got, []string{"config " + r.repo("shop"), "down"}) || len(r.w.running("shop")) != 0 {
			t.Errorf("the undo of a first deploy ran %q and left %v, want the policy's check and the down", got, r.w.running("shop"))
		}
	})
}

// Compose leaves a network that a container outside the project is attached
// to, such as the reverse proxy's, and calls the down a success.
func TestFirstDeployGoesBackWithANetworkInUse(t *testing.T) {
	inUse := func(r *deployRig) {
		r.docker.nets = []dockerapi.Network{{ID: "n-shop", Labels: map[string]string{projectLabel: "shop"}}}
		r.docker.failRemove = "n-shop"
	}
	t.Run("undo", func(t *testing.T) {
		r := newDeployRig(t)
		r.w.commit(c1, map[string]string{"compose.yaml": webCompose})
		first := r.mustDeploy("shop", c1)
		inUse(r)
		if err := r.undo(first, rigAdmin); err != nil {
			t.Errorf("the undo: %v", err)
		}
		if len(r.w.running("shop")) != 0 || r.deployedNow("shop") != "" {
			t.Errorf("after the undo shop runs %v at %q, want nothing", r.w.running("shop"), r.deployedNow("shop"))
		}
	})
	t.Run("failed deploy", func(t *testing.T) {
		r := newDeployRig(t)
		r.w.commit(c1, map[string]string{"compose.yaml": webCompose})
		r.w.unhealthy["sha256:nginx-1-1"] = true
		inUse(r)
		_, e, err := r.deploy("shop", c1)
		if err == nil || !strings.Contains(err.Error(), "keeping its volumes and data") || e.State != core.EffectSkipped {
			t.Errorf("the deploy ended with %v, its effect %s; want it rolled back", err, e.State)
		}
	})
}

// vols gives the rig's project volumes; a down that removed volumes would
// show in the runner's vectors, which the tests read.
func (r *deployRig) vols(names ...string) {
	for _, n := range names {
		r.docker.vols = append(r.docker.vols, dockerapi.Volume{Name: n, Labels: map[string]string{projectLabel: "shop"}})
	}
}

func TestApplyCheckUsesCheckout(t *testing.T) {
	refused := "services:\n  web:\n    image: nginx:1\n    privileged: true\n"
	cases := []struct {
		name     string
		files    []string
		archive  map[string]string
		checkout map[string]string
		rawOnly  bool
	}{
		{"export-ignore", []string{"compose.yaml", "compose.override.yaml"},
			map[string]string{"compose.yaml": webCompose},
			map[string]string{"compose.yaml": webCompose, "compose.override.yaml": refused}, true},
		{"export-subst", []string{"compose.yaml"},
			map[string]string{"compose.yaml": webCompose},
			map[string]string{"compose.yaml": webCompose + "    $Format:%H$: x\n"}, true},
		{"resolved only", []string{"compose.yaml"},
			map[string]string{"compose.yaml": webCompose},
			map[string]string{"compose.yaml": webCompose + "      - ${DARKPANEL_STACK_DATA}/../escape:/x\n"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newDeployRig(t)
			if len(c.files) > 1 {
				r.done(refEdit, EditInput{Name: "shop", ComposeFiles: &c.files})
			}
			first := map[string]string{"compose.yaml": webCompose}
			if len(c.files) > 1 {
				first["compose.override.yaml"] = "services:\n  web:\n    restart: always\n"
			}
			r.w.commit(c1, first)
			r.mustDeploy("shop", c1)
			r.w.commit(c2, c.archive)
			r.w.checkouts[c2] = c.checkout
			pv, err := r.planDeploy("shop", c2)
			if err != nil {
				t.Fatalf("the preview refused the archive: %v", err)
			}
			if len(c.files) > 1 && !says(pv.Diff, "compose.override.yaml is not in the archive") {
				t.Errorf("diff = %+v, want the missing file named", pv.Diff)
			}
			at := r.w.mark()
			_, e, err := r.deploy("shop", c2)
			wantCode(t, err, errcode.StacksRestricted)
			got := r.w.since(at)
			if hasEvent(got, "pull") || hasEvent(got, "up ") {
				t.Errorf("events = %q, want no pull and no up", got)
			}
			if c.rawOnly && hasEvent(got, "config ") {
				t.Errorf("events = %q, want the raw check to refuse before config", got)
			}
			if got[len(got)-1] != "checkout c1" || r.repoFile("shop", "compose.yaml") != webCompose {
				t.Errorf("events = %q, want the previous checkout restored", got)
			}
			if e.State != core.EffectSkipped || r.deployedNow("shop") != c1 || r.deploys("shop")[0].result != deployFailed {
				t.Errorf("effect %s, deployed %s, rows %+v; want skipped, c1 and a failed row", e.State, r.deployedNow("shop"), r.deploys("shop"))
			}
		})
	}
}

// Compose may read a committed file otherwise than the policy did, so it never
// gets one of an untrusted stack: not for a plan, a pull, an up or a down.
func TestComposeGetsCheckedFiles(t *testing.T) {
	for how, trusted := range map[string]bool{" as checked": false, " as committed": true} {
		t.Run("trusted "+strconv.FormatBool(trusted), func(t *testing.T) {
			r := newDeployRig(t)
			const more = "  web:\n    env_file: app.env\n"
			r.done(refEdit, EditInput{Name: "shop", ComposeFiles: &[]string{"compose.yaml", "deploy/more.yaml"}})
			if trusted {
				r.exec("UPDATE stacks_stacks SET trusted = 1 WHERE name = 'shop'")
			}
			r.w.commit(c1, map[string]string{"compose.yaml": webCompose, "deploy/more.yaml": "services:\n" + more})
			r.w.commit(c2, map[string]string{"compose.yaml": webCompose, "deploy/more.yaml": "services:\n" + more + "    restart: always\n"})
			if _, err := r.planDeploy("shop", c1); err != nil {
				t.Fatal(err)
			}
			first := r.mustDeploy("shop", c1)
			if _, err := r.planDeploy("shop", c2); err != nil {
				t.Fatal(err)
			}
			r.w.failListAt = 1
			if _, _, err := r.deploy("shop", c2); err == nil {
				t.Fatal("the deploy of c2 passed, want it rolled back")
			}
			r.w.failListAt = 0
			if _, err := r.planUpdate("shop"); err != nil {
				t.Fatal(err)
			}
			if _, _, err := r.update("shop"); err != nil {
				t.Fatal(err)
			}
			if err := r.undo(first, rigAdmin); err != nil {
				t.Fatal(err)
			}
			for _, verb := range []string{"config", "pull", "up", "down"} {
				if !slices.Contains(r.w.handed, verb+how) {
					t.Errorf("no %s ran on files%s", verb, how)
				}
			}
			if i := slices.IndexFunc(r.w.handed, func(s string) bool { return !strings.HasSuffix(s, how) }); i >= 0 {
				t.Errorf("Compose was handed %q, want every file%s", r.w.handed, how)
			}
			if trusted && r.repoFile("shop", "compose.yaml") != webCompose {
				t.Errorf("the checkout of a trusted stack was written over:\n%s", r.repoFile("shop", "compose.yaml"))
			}
		})
	}
}

// What two YAML readers may read differently is refused like any other key.
func TestDeployRefusesTags(t *testing.T) {
	r := newDeployRig(t)
	tagged := map[string]string{"app.env": "A=1\n", "compose.yaml": webCompose + "    <<: {env_file: ../../other/.env}\n    env_file: !reset app.env\n"}
	r.w.commit(c1, tagged)
	_, err := r.planDeploy("shop", c1)
	wantCode(t, err, errcode.StacksRestricted)
	_, _, err = r.deploy("shop", c1)
	wantCode(t, err, errcode.StacksRestricted)
	if !strings.Contains(err.Error(), "compose.yaml: YAML tag !reset") {
		t.Errorf("error %q does not name the file and the tag", err)
	}
	if len(r.w.handed) > 0 || r.repoFile("shop", "compose.yaml") != tagged["compose.yaml"] {
		t.Errorf("Compose was handed %q, the checkout holds\n%s\nwant nothing run and the file left as committed", r.w.handed, r.repoFile("shop", "compose.yaml"))
	}
}

func TestPlantedSymlinkIgnored(t *testing.T) {
	r := newDeployRig(t)
	r.w.commit(c1, map[string]string{"compose.yaml": webCompose})
	r.mustDeploy("shop", c1)
	db := filepath.Join(r.treeDir, "shop", dataDir, "db")
	if err := os.RemoveAll(db); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc", db); err != nil {
		t.Fatal(err)
	}
	r.w.commit(c2, map[string]string{"compose.yaml": webCompose + "    restart: always\n"})
	at := r.w.mark()
	_, _, err := r.deploy("shop", c2)
	wantCode(t, err, errcode.StacksRestricted)
	if !strings.Contains(err.Error(), "data/db") {
		t.Errorf("error %q does not name the data directory", err)
	}
	if got := r.w.since(at); hasEvent(got, "pull") || hasEvent(got, "up ") {
		t.Errorf("events = %q, want nothing pulled or mounted", got)
	}
	if target, err := os.Readlink(db); err != nil || target != "/etc" {
		t.Errorf("the planted link = %q, %v; want it left alone", target, err)
	}
}

// A container can plant a link inside its own data subdirectory, where another
// service of the same or a later commit could mount what the link leads to.
func TestSymlinkPlantedInsideTheData(t *testing.T) {
	for name, c := range map[string]struct {
		target func(r *deployRig) string
		mode   string
	}{
		"to the host, writable":      {func(*deployRig) string { return "/etc" }, ""},
		"to the host, read-only":     {func(*deployRig) string { return "/etc" }, ":ro"},
		"to the checkout, writable":  {func(r *deployRig) string { return r.repo("shop") + "/conf" }, ""},
		"to the checkout, read-only": {func(r *deployRig) string { return r.repo("shop") + "/conf" }, ":ro"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newDeployRig(t)
			r.w.commit(c1, map[string]string{"compose.yaml": webCompose, "conf/a": "a"})
			r.mustDeploy("shop", c1)
			if err := os.Symlink(c.target(r), filepath.Join(r.treeDir, "shop", dataDir, "db", "x")); err != nil {
				t.Fatal(err)
			}
			r.w.commit(c2, map[string]string{"conf/a": "a", "compose.yaml": webCompose +
				"  second:\n    image: nginx:1\n    volumes:\n      - ${DARKPANEL_STACK_DATA}/db/x:/x" + c.mode + "\n"})
			_, err := r.planDeploy("shop", c2)
			wantCode(t, err, errcode.StacksRestricted)
			at := r.w.mark()
			_, _, err = r.deploy("shop", c2)
			wantCode(t, err, errcode.StacksRestricted)
			if !strings.Contains(err.Error(), "service second: volumes[0]") {
				t.Errorf("error %q does not name the mount", err)
			}
			if got := r.w.since(at); hasEvent(got, "pull") || hasEvent(got, "up ") {
				t.Errorf("events = %q, want nothing pulled or mounted", got)
			}
		})
	}
}

func TestDataSurvives(t *testing.T) {
	r := newDeployRig(t)
	r.w.commit(c1, map[string]string{"compose.yaml": webCompose})
	r.mustDeploy("shop", c1)
	keep := filepath.Join(r.treeDir, "shop", dataDir, "db", "keep.txt")
	if err := os.WriteFile(keep, []byte("rows"), 0o600); err != nil {
		t.Fatal(err)
	}
	survives := func(after string) {
		t.Helper()
		if b, err := os.ReadFile(keep); err != nil || string(b) != "rows" { //nolint:gosec // G304: a test's own file
			t.Errorf("after %s the data file = %q, %v", after, b, err)
		}
	}
	r.w.commit(c2, map[string]string{"compose.yaml": webCompose + "    restart: always\n"})
	e := r.mustDeploy("shop", c2)
	survives("a deploy")
	r.w.commit(c3, map[string]string{"compose.yaml": webCompose + "    restart: on-failure\n"})
	r.w.next["nginx:1"], r.w.unhealthy["sha256:bad"] = "sha256:bad", true
	if _, _, err := r.deploy("shop", c3); err == nil {
		t.Fatal("the deploy of c3 passed")
	}
	survives("a rollback")
	if err := r.undo(e, rigAdmin); err != nil {
		t.Fatal(err)
	}
	survives("an undo")
}

func TestDeployedCommit(t *testing.T) {
	alice := core.Principal{Actor: "user:alice", UserID: "alice", Scope: core.ScopeAdmin, Source: "test"}
	r := newDeployRig(t)
	r.w.commit(c1, map[string]string{"compose.yaml": webCompose})
	r.w.commit(c2, map[string]string{"compose.yaml": webCompose + "    restart: always\n"})
	r.w.commit(c3, map[string]string{"compose.yaml": webCompose + "    restart: on-failure\n"})
	r.mustDeploy("shop", c1)
	e := r.mustDeploy("shop", c2)
	if got := r.deployedNow("shop"); got != c2 || r.deploys("shop")[0] != (deployRow{rigAdmin.Actor, c1, c2, deploySucceeded}) {
		t.Errorf("after c1, c2: deployed %s, newest row %+v", got, r.deploys("shop")[0])
	}
	if err := r.undo(e, alice); err != nil {
		t.Fatal(err)
	}
	if got := r.deployedNow("shop"); got != c1 || r.deploys("shop")[0] != (deployRow{alice.Actor, c1, c2, deployUndone}) {
		t.Errorf("after the undo: deployed %s, newest row %+v; want c1 and an undone row naming the undoer", got, r.deploys("shop")[0])
	}
	r.mustDeploy("shop", c2)
	if got := r.deployedNow("shop"); got != c2 {
		t.Errorf("after a fresh deploy of c2: deployed %s", got)
	}
	r.w.next["nginx:1"], r.w.unhealthy["sha256:bad"] = "sha256:bad", true
	if _, _, err := r.deploy("shop", c3); err == nil {
		t.Fatal("the deploy of c3 passed")
	}
	if got := r.deployedNow("shop"); got != c2 || r.deploys("shop")[0] != (deployRow{rigAdmin.Actor, c2, c3, deployFailed}) {
		t.Errorf("after a failed c3: deployed %s, newest row %+v", got, r.deploys("shop")[0])
	}
	for range 20 {
		if _, _, err := r.deploy("shop", c3); err == nil {
			t.Fatal("a deploy of c3 passed")
		}
	}
	if n := len(r.deploys("shop")); n != keepDeploys || r.deployedNow("shop") != c2 {
		t.Errorf("after 20 more failures: %d rows, deployed %s; want %d and c2", n, r.deployedNow("shop"), keepDeploys)
	}

	r.done(refCreate, CreateInput{Name: "blog", URL: "https://git.example.com/a/blog.git"})
	r.w.unhealthy["sha256:nginx-1-1"] = true
	r.w.tags = map[string]string{}
	if _, _, err := r.deploy("blog", c1); err == nil {
		t.Fatal("the first deploy of blog passed")
	}
	if got := r.deploys("blog"); !slices.Equal(got, []deployRow{{rigAdmin.Actor, "", c1, deployFailed}}) || r.deployedNow("blog") != "" {
		t.Errorf("blog: rows %+v, deployed %q; want one failed row from nothing and no deployed commit", got, r.deployedNow("blog"))
	}
}

// TestDeployVectorsPassTheExecRule checks the commands a deploy builds, in
// the production tree, against the production exec rules.
func TestDeployVectorsPassTheExecRule(t *testing.T) {
	m := module{d: deps{treeDir: TreeDir}}
	r := row{record: record{Name: "shop", fields: fields{Subdirectory: "deploy", ComposeFiles: []string{"compose.yaml", "prod.yaml"},
		Profiles: []string{"web"}}}}
	p := m.project(r)
	extract := p
	extract.Dir = TreeDir + "/shop/" + planDirPrefix + "0123456789abcdef/deploy"
	extract.Files = []string{extract.Dir + "/compose.yaml"}
	extract.EnvFiles = []string{agentRuntimeDir + "/stacks-env-1234567890/" + envFileName}
	resolved := extract
	resolved.Files = []string{agentRuntimeDir + "/stacks-config-1234567890/compose.json"}
	repo := TreeDir + "/shop/" + repoDir
	back := p
	back.Files = append(slices.Clone(p.Files), agentRuntimeDir+"/stacks-images-1234567890/images.json")
	cmds := []core.Cmd{
		{Path: update.DockerPath, Args: back.Args("up", "-d", "--no-build", "--pull", "missing", "--remove-orphans")},
		{Path: update.DockerPath, Args: p.Args("config", "--format", "json")},
		{Path: update.DockerPath, Args: extract.Args("config", "--format", "json")},
		{Path: update.DockerPath, Args: resolved.Args("config", "--hash", "*")},
		{Path: update.DockerPath, Args: p.Args("up", "-d", "--no-build", "--remove-orphans")},
		{Path: platform.GitPath, Args: []string{"-C", repo, "archive", "--format=tar", c1}},
		{Path: platform.GitPath, Args: []string{"-C", repo, "checkout", "--force", "--detach", c1}},
		{Path: platform.GitPath, Args: []string{"-C", repo, "log", platform.GitLogFormat, "-n", maxCommits, c1 + ".." + c2}},
	}
	for _, c := range cmds {
		matched := false
		for _, rule := range platform.ProductionRules() {
			if rule.Path == c.Path && rule.Match(c.Args) == nil {
				matched = true
			}
		}
		if !matched {
			t.Errorf("no production exec rule allows %s %q", c.Path, c.Args)
		}
	}
}

// TestDeployRecordedAfterUp pins that a deploy whose containers run healthy
// records its row before anything else can fail: a daemon error while
// recording the new images leaves the history naming the commit that runs.
func TestDeployRecordedAfterUp(t *testing.T) {
	r := newDeployRig(t)
	r.w.commit(c1, map[string]string{"compose.yaml": webCompose})
	r.mustDeploy("shop", c1)
	r.w.commit(c2, map[string]string{"compose.yaml": webCompose + "    restart: always\n"})
	// Those before the up go on from the last one, so none of them fails.
	r.w.failListAt, r.w.listsSinceUp = 3, 3
	if _, _, err := r.deploy("shop", c2); err == nil {
		t.Fatal("the deploy passed though recording its images failed")
	}
	if got := r.deploys("shop")[0]; got != (deployRow{rigAdmin.Actor, c1, c2, deploySucceeded}) || r.deployedNow("shop") != c2 {
		t.Errorf("newest row %+v, deployed %s; want succeeded c1→c2 and c2", got, r.deployedNow("shop"))
	}
}

var autoDeployer = core.Principal{Actor: core.ActorAutoDeploy, Scope: core.ScopeOperate, Source: "test"}

func TestAutoAttemptRecorded(t *testing.T) {
	r := newDeployRig(t)
	auto := func() *AutoAttempt {
		t.Helper()
		return r.list()[0].Auto
	}
	deployAs := func(p core.Principal, commit string) (core.Env, error) {
		env, _ := r.changeEnv(p)
		_, err := r.handler().Task(context.Background(), env, DeployInput{Name: "shop", Commit: commit})
		return env, err
	}
	r.w.commit(c1, map[string]string{"compose.yaml": webCompose})
	env, err := deployAs(autoDeployer, c1)
	if a := auto(); err != nil || a == nil || *a != (AutoAttempt{Commit: c1, Result: autoSucceeded, ChangeID: env.ChangeID, At: "2026-12-08T12:00:00Z"}) {
		t.Errorf("after a successful automatic deploy (%v) auto = %+v", err, a)
	}

	r.w.commit(c2, map[string]string{"compose.yaml": webCompose + "    environment:\n      A: \"2\"\n"})
	r.w.next["nginx:1"], r.w.unhealthy["sha256:bad"] = "sha256:bad", true
	env, err = deployAs(autoDeployer, c2)
	a := auto()
	if err == nil || a == nil || a.Commit != c2 || a.Result != autoFailed || a.Code != string(errcode.From(err).Code) || a.Code == "" ||
		a.ChangeID != env.ChangeID {
		t.Errorf("after a failed automatic deploy (%v) auto = %+v", err, a)
	}
	if rows := r.list(); rows[0].Auto == nil || *rows[0].Auto != *a {
		t.Errorf("the list reports auto %+v, want %+v", rows[0].Auto, a)
	}

	r.w.commit(c3, map[string]string{"compose.yaml": privilegedCompose})
	r.exec("UPDATE stacks_stacks SET auto_deploy = 1")
	planEnv := r.planEnv()
	planEnv.Principal = autoDeployer
	// As when the connection to the controller is lost during the plan.
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := r.handler().Plan(gone, planEnv, DeployInput{Name: "shop", Commit: c3}); err == nil {
		t.Fatal("a plan whose caller is gone passed")
	}
	if got := auto(); got == nil || *got != *a {
		t.Errorf("a plan whose caller is gone wrote auto %+v", got)
	}
	_, err = r.handler().Plan(context.Background(), planEnv, DeployInput{Name: "shop", Commit: c3})
	wantCode(t, err, errcode.StacksRestricted)
	if a := auto(); a == nil || a.Commit != c3 || a.Result != autoRefused || a.Code != string(errcode.StacksRestricted) || a.ChangeID != "" {
		t.Errorf("after a refused automatic plan auto = %+v", a)
	}
	unlock, ok, err := tryLockStack(filepath.Join(r.treeDir, "shop"))
	if err != nil || !ok {
		t.Fatal(err)
	}
	r.exec("DELETE FROM stacks_auto")
	_, err = r.handler().Plan(context.Background(), planEnv, DeployInput{Name: "shop", Commit: c1})
	unlock()
	wantCode(t, err, errcode.ChangeBusy)
	if a := auto(); a != nil {
		t.Errorf("a busy plan wrote auto %+v", a)
	}

	r.exec(`INSERT INTO stacks_auto (stack, commit_hash, result, code, change_id, at) VALUES ('shop', ?, 'failed', 'x', 'c', 't')`, c2)
	delete(r.w.next, "nginx:1")
	if _, err := deployAs(rigAdmin, c1); err != nil {
		t.Fatal(err)
	}
	if a := auto(); a != nil {
		t.Errorf("a deploy by a person left auto %+v", a)
	}
}

// A plan made while the controller fetches the stack waits for the fetch and
// is refused only when the holder keeps the stack longer than that.
func TestPlansWaitForAFetch(t *testing.T) {
	for name, plan := range map[string]func(*deployRig) error{
		"deploy": func(r *deployRig) error { _, err := r.planDeploy("shop", c1); return err },
		"update": func(r *deployRig) error { _, err := r.planUpdate("shop"); return err },
	} {
		t.Run(name, func(t *testing.T) {
			r, _ := deployed(t)
			hold := func() (unlock func()) {
				unlock, ok, err := tryLockStack(filepath.Join(r.treeDir, "shop"))
				if err != nil || !ok {
					t.Fatalf("hold the stack: %v, %v", ok, err)
				}
				return unlock
			}
			unlock := hold()
			err := plan(r)
			unlock()
			wantCode(t, err, errcode.ChangeBusy)

			r.m.d.planLock = time.Minute
			time.AfterFunc(100*time.Millisecond, hold())
			if err := plan(r); err != nil {
				t.Errorf("a plan while a short fetch held the stack: %v", err)
			}

			gone, cancel := context.WithCancel(context.Background())
			unlock = hold()
			defer unlock()
			time.AfterFunc(50*time.Millisecond, cancel)
			if _, _, err := r.m.planLock(gone, "shop"); !errors.Is(err, context.Canceled) {
				t.Errorf("a plan whose caller went away while it waited: %v, want its cancellation", err)
			}
		})
	}
}

// rootFiles are the files below dir as a tree of which a test only reads.
type rootFiles struct {
	core.TreeFiles
	dir string
}

func (f rootFiles) ReadFile(name string) ([]byte, error) {
	return fs.ReadFile(os.DirFS(f.dir), name)
}

func TestAMissingEnvFileIsNamed(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "shop", "repo", "db"), 0o750); err != nil {
		t.Fatal(err)
	}
	text := "services:\n  web: {image: nginx, env_file: .env}\n  db: {image: mysql, env_file: [db/my.env, \"${KIND}.env\", \"${DIR}/my.env\", \"${NAME}\", {path: ./long.env}]}\n"
	if err := os.WriteFile(filepath.Join(dir, "shop", "repo", "compose.yaml"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	st := stackCtx{name: "shop", dir: filepath.Join(dir, "shop", "repo"), files: []string{"compose.yaml"}, tree: rootFiles{dir: dir}}
	for stderr, want := range map[string]string{
		"env file " + st.dir + "/.env not found: stat " + st.dir + "/.env: no such file or directory\n": ".env",
		"env file " + st.dir + "/db/my.env not found: stat x":                                           "db/my.env",
		"env file " + st.dir + "/hidden.env not found: stat x":                                          "",
		"env file " + st.dir + "/s3cret/my.env not found: stat x":                                       "",
		"env file " + st.dir + "/nginx not found: stat x":                                               "",
		"env file " + st.dir + "/long.env not found: stat x":                                            "long.env",
		"env file /etc/other.env not found: stat x":                                                     "",
		"services.web.image must be a string":                                                           "",
	} {
		if got := missingEnvFile(st, []byte(stderr)); got != want {
			t.Errorf("%q names %q, want %q", stderr, got, want)
		}
	}
}
