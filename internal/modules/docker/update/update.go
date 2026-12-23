// Package update is the image update routine the docker, stacks and
// databases modules share (M12 spec section 5): record the image each
// service of a Compose project runs, pull, run up, wait for the containers,
// and re-tag the recorded images to roll back.
package update

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// DockerPath is the program the routine runs Compose with.
const DockerPath = "/usr/bin/docker"

// The labels Compose puts on a project's containers.
const (
	projectLabel = "com.docker.compose.project"
	serviceLabel = "com.docker.compose.service"
	oneOffLabel  = "com.docker.compose.oneoff"
)

// defaultPoll is how often a wait inspects the containers when Deps names
// no other interval.
const defaultPoll = 2 * time.Second

// imagesTimeout bounds the look at the images of a project whose run a registry
// refused.
const imagesTimeout = time.Minute

// settle is how long a container without a healthcheck has to have run
// before a wait counts it as running: one that crashes right after its start
// is seen running too. Docker, too, takes a start as successful after 10
// seconds.
const settle = 10 * time.Second

// API is the part of the Docker Engine API the routine calls;
// *dockerapi.Client has it.
type API interface {
	ListContainers(ctx context.Context, opts dockerapi.ListContainersOptions) ([]dockerapi.ContainerSummary, error)
	InspectContainer(ctx context.Context, id string) (dockerapi.ContainerJSON, error)
	InspectImage(ctx context.Context, ref string) (dockerapi.ImageInspect, error)
	TagImage(ctx context.Context, id, repo, tag string) error
}

// Registries are the host's sign-ins to its container registries, as a Compose
// run uses them; *registryauth.Host has them.
type Registries interface {
	// Sync brings the configuration that Compose reads in line with the sign-ins.
	Sync(ctx context.Context) error
	// Explain says why a registry refused an image of what, whose services have
	// these images, from what Compose wrote to stderr. again says that a second run
	// may go better.
	Explain(ctx context.Context, what string, images map[string]string, stderr []byte) (again bool, err error)
}

// Deps is what the routine reaches the host through. Poll is how often a
// wait inspects the containers; zero is every two seconds. Lstat and
// ReadFile are what engine.CheckComposeRun looks at the host with before
// each Compose run; a run without them, or without Registries, fails.
type Deps struct {
	Exec       core.Runner
	Docker     API
	Registries Registries
	Poll       time.Duration
	Lstat      func(string) (fs.FileInfo, error)
	ReadFile   func(string) ([]byte, error)
}

// Project is a Compose project as the exec allowlist takes it: every path
// absolute and clean. RemoveOrphans adds --remove-orphans to every up. Commit,
// when set, is the one the files are of, in whose place the caller puts another
// after a failure. Label is what a message calls the project, "project <Name>"
// when empty. MaxMemory bounds a look at its resolved configuration, which other
// people's files can make very large.
type Project struct {
	Name, Dir                 string
	Files, EnvFiles, Profiles []string
	RemoveOrphans             bool
	Commit                    string
	Label                     string
	MaxMemory                 core.Memory
}

func (p Project) label() string { return cmp.Or(p.Label, "project "+p.Name) }

// Image is the image one service ran: its ID, and the reference the
// service's container was made from.
type Image struct {
	ID  string `json:"id"`
	Ref string `json:"ref"`
}

// Record is the image of each service of a project, by service name.
type Record struct {
	Services map[string]Image `json:"services"`
}

// Args is the docker compose argument vector of verb on p, as the exec
// allowlist takes it.
func (p Project) Args(verb ...string) []string {
	args := []string{"compose", "--project-directory", p.Dir, "-p", p.Name}
	for _, f := range p.Files {
		args = append(args, "-f", f)
	}
	for _, f := range p.EnvFiles {
		args = append(args, "--env-file", f)
	}
	for _, f := range p.Profiles {
		args = append(args, "--profile", f)
	}
	return append(args, verb...)
}

func (p Project) up() []string {
	verb := []string{"up", "-d", "--no-build"}
	if p.RemoveOrphans {
		verb = append(verb, "--remove-orphans")
	}
	return verb
}

// SeeWhy comes before the HostCommand that shows why a run failed.
const SeeWhy = "; to see why, run this on the host: "

// HostCommand is the docker command of args for the operator to run on the
// host, with the environment the agent gives it: root's own home and sign-ins
// would show something else. It is quoted for a shell, because its paths may hold
// what one expands, and comes last in a message with no surrounding ", so neither
// pasting it nor pasting the whole message expands them.
func HostCommand(args []string) string {
	words := make([]string, len(args))
	for i, a := range args {
		words[i] = shellWord(a)
	}
	return "HOME= DOCKER_CONFIG=" + engine.DockerConfigDir + " docker " + strings.Join(words, " ")
}

// shellWord is s as one POSIX shell word: unchanged when it is non-empty and
// made only of A-Za-z0-9/._+-, else in single quotes.
func shellWord(s string) string {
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

// Compose runs one Compose verb on p, once engine.CheckComposeRun passed. An up
// and a pull get the host's registry sign-ins, and one that a registry refused is
// run once more when that changed them. A failure names the registry and the
// services, or else a command that shows it, if there is one, and leaves out what
// Compose printed, which may hold values of the project's environment.
func Compose(ctx context.Context, d Deps, p Project, verb ...string) error {
	pulls := verb[0] == "up" || verb[0] == "pull"
	if err := d.ready(ctx, pulls); err != nil {
		return err
	}
	args := p.Args(verb...)
	for repeated := false; ; repeated = true {
		res, err := d.Exec.Run(ctx, core.Cmd{Path: DockerPath, Args: args})
		if err != nil {
			return fmt.Errorf("update: docker compose %s for %s: %w", verb[0], p.label(), err)
		}
		if res.ExitCode == 0 {
			return nil
		}
		if !pulls || !refused(res.Stderr) {
			return failure(p, args, verb[0], res.ExitCode)
		}
		images := p.images(ctx, d.Exec)
		if len(images) == 0 {
			return failure(p, args, verb[0], res.ExitCode)
		}
		again, why := d.Registries.Explain(ctx, p.label(), images, res.Stderr)
		if !again || repeated || d.ready(ctx, pulls) != nil {
			return why
		}
	}
}

// ready is what comes before a run of Compose. One that pulls nothing asks no
// registry, so nothing about the sign-ins can stop it.
func (d Deps) ready(ctx context.Context, pulls bool) error {
	if d.Lstat == nil || d.ReadFile == nil {
		return errors.New("update: the Compose run check has no file access")
	}
	if d.Registries == nil {
		return errors.New("update: a Compose run has no registry sign-ins")
	}
	if err := engine.CheckComposeRun(d.Lstat, d.ReadFile); err != nil || !pulls {
		return err
	}
	return d.Registries.Sync(ctx)
}

// refused reports whether a line that Compose wrote says that a registry refused
// an image.
func refused(stderr []byte) bool {
	for line := range strings.Lines(string(stderr)) {
		if dockerapi.RegistryDenied(strings.TrimRight(line, "\r\n")) {
			return true
		}
	}
	return false
}

// images are the references that the services of p name, none when Compose does
// not tell.
func (p Project) images(ctx context.Context, x core.Runner) map[string]string {
	ctx, cancel := context.WithTimeout(ctx, imagesTimeout)
	defer cancel()
	res, err := x.Run(ctx, core.Cmd{Path: DockerPath, Args: p.Args("config", "--format", "json"), MaxMemory: p.MaxMemory})
	var cfg struct {
		Services map[string]struct {
			Image string `json:"image"`
		} `json:"services"`
	}
	if err != nil || res.ExitCode != 0 || json.Unmarshal(res.Stdout, &cfg) != nil {
		return nil
	}
	images := map[string]string{}
	for name, s := range cfg.Services {
		if s.Image != "" {
			images[name] = s.Image
		}
	}
	return images
}

// failure is the error of a run of verb on p that ended with exit.
func failure(p Project, args []string, verb string, exit int) error {
	look := SeeWhy + HostCommand(args)
	switch {
	case p.Commit == "":
	case verb == "pull":
		look = "; to see why, run docker compose pull in a clone of the repository at commit " + p.Commit
	default:
		look = ""
	}
	return errcode.New(errcode.DockerComposeUnavailable, fmt.Sprintf("the docker compose %s command of %s failed with exit status %d%s",
		verb, p.label(), exit, look))
}

// containers returns the service containers of project, sorted by name:
// stopped ones included, one-off runs left out.
func containers(ctx context.Context, api API, project string) ([]dockerapi.ContainerJSON, error) {
	list, err := api.ListContainers(ctx, dockerapi.ListContainersOptions{
		All: true, Filters: dockerapi.Filters{"label": {projectLabel + "=" + project}},
	})
	if err != nil {
		return nil, errcode.New(errcode.Unavailable, fmt.Sprintf("Docker could not list the containers of project %s: %v", project, err))
	}
	var out []dockerapi.ContainerJSON
	for _, s := range list {
		c, err := api.InspectContainer(ctx, s.ID)
		if dockerapi.IsNotFound(err) {
			// Removed since it was listed, so it is no longer the project's.
			continue
		}
		if err != nil {
			return nil, errcode.New(errcode.Unavailable, fmt.Sprintf("Docker could not inspect container %s of project %s: %v", s.ID, project, err))
		}
		// The daemon's filter is not relied on.
		l := c.Config.Labels
		if l[projectLabel] != project || l[serviceLabel] == "" || strings.EqualFold(l[oneOffLabel], "true") {
			continue
		}
		out = append(out, c)
	}
	slices.SortFunc(out, func(a, b dockerapi.ContainerJSON) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// Capture records the image of each service of p from its containers. A
// stopped service is recorded too, because up starts it from the same tag;
// of several containers of one service a running one is taken. A project
// without containers has an empty record.
func Capture(ctx context.Context, d Deps, p Project) (Record, error) {
	cs, err := containers(ctx, d.Docker, p.Name)
	if err != nil {
		return Record{}, err
	}
	rec := Record{Services: map[string]Image{}}
	running := map[string]bool{}
	for _, c := range cs {
		service := c.Config.Labels[serviceLabel]
		if _, seen := rec.Services[service]; seen && (running[service] || !c.State.Running) {
			continue
		}
		rec.Services[service], running[service] = Image{ID: c.Image, Ref: c.Config.Image}, c.State.Running
	}
	return rec, nil
}

// PullUp pulls p's images, runs up and waits up to wait for the project's
// containers (WaitHealthy).
func PullUp(ctx context.Context, d Deps, p Project, wait time.Duration) error {
	if err := Compose(ctx, d, p, "pull"); err != nil {
		return err
	}
	if err := Compose(ctx, d, p, p.up()...); err != nil {
		return err
	}
	return waitHealthy(ctx, d.Docker, p.Name, wait, d.poll())
}

// Down stops and removes p's containers and networks. Volumes stay: the
// exec allowlist has no down -v.
func Down(ctx context.Context, d Deps, p Project) error {
	return Compose(ctx, d, p, "down")
}

// Run is Capture, then PullUp. When PullUp fails the record is returned
// with the error, for the caller's Rollback.
func Run(ctx context.Context, d Deps, p Project, wait time.Duration) (Record, error) {
	rec, err := Capture(ctx, d, p)
	if err != nil {
		return Record{}, err
	}
	return rec, PullUp(ctx, d, p, wait)
}

// splitRef is the repository and tag an image reference names, ok false
// for one a tag cannot be moved for: an image ID, or a reference with a
// digest, which a pull never changes.
func splitRef(ref string) (repo, tag string, ok bool) {
	if ref == "" || strings.Contains(ref, "@") || strings.HasPrefix(ref, "sha256:") || strings.HasSuffix(ref, ":") {
		return "", "", false
	}
	// A colon before the last slash is a registry's port.
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		return ref[:i], ref[i+1:], true
	}
	return ref, "latest", true
}

// CheckRollback reports why Rollback of p to r would be refused: Compose
// must not run, or a recorded image is no longer on the host, which answers
// docker.image_gone. It only reads, so its errors are Definite.
func CheckRollback(ctx context.Context, d Deps, p Project, r Record) error {
	if err := engine.CheckComposeRun(d.Lstat, d.ReadFile); err != nil {
		return core.Definite(err)
	}
	for _, s := range slices.Sorted(maps.Keys(r.Services)) {
		img := r.Services[s]
		switch _, err := d.Docker.InspectImage(ctx, img.ID); {
		case dockerapi.IsNotFound(err):
			return core.Definite(errcode.New(errcode.DockerImageGone, fmt.Sprintf(
				"the image %s that service %s of project %s ran is no longer on this host, so it cannot be restored; nothing was changed",
				img.ID, s, p.Name)))
		case err != nil:
			return core.Definite(errcode.New(errcode.Unavailable, fmt.Sprintf(
				"Docker could not look up image %s of service %s in project %s: %v; nothing was changed", img.ID, s, p.Name, err)))
		}
	}
	return nil
}

// Rollback tags each recorded image as the reference its service names
// again and runs up, which recreates the containers a pull had moved to
// another image. It changes nothing when CheckRollback refuses it. It does
// not wait: the caller decides with WaitHealthy whether the result runs.
func Rollback(ctx context.Context, d Deps, p Project, r Record) error {
	if err := CheckRollback(ctx, d, p, r); err != nil {
		return err
	}
	// Ahead of the first tag, so that its refusal is right to say that nothing
	// changed.
	if err := d.ready(ctx, true); err != nil {
		return err
	}
	services := slices.Sorted(maps.Keys(r.Services))
	for _, s := range services {
		img := r.Services[s]
		repo, tag, ok := splitRef(img.Ref)
		if !ok {
			continue
		}
		if err := d.Docker.TagImage(ctx, img.ID, repo, tag); err != nil {
			return errcode.New(errcode.Unavailable, fmt.Sprintf("Docker could not tag image %s as %s for service %s of project %s: %v",
				img.ID, img.Ref, s, p.Name, err))
		}
	}
	return Compose(ctx, d, p, p.up()...)
}

func (d Deps) poll() time.Duration {
	if d.Poll > 0 {
		return d.Poll
	}
	return defaultPoll
}

// WaitHealthy waits up to wait until every service container of project
// reports healthy or, when it has no healthcheck, has run for settle; with
// no wait one that runs now is enough. A container that
// exited 0 under restart policy no or on-failure counts as done. Any other
// stopped container is an error at once, and so is a project that has no
// container, or one not ready, when the wait ends.
func WaitHealthy(ctx context.Context, api API, project string, wait time.Duration) error {
	return waitHealthy(ctx, api, project, wait, defaultPoll)
}

func waitHealthy(ctx context.Context, api API, project string, wait, poll time.Duration) error {
	deadline := time.Now().Add(wait)
	for {
		pending, err := notReady(ctx, api, project, wait > 0)
		if err != nil {
			return err
		}
		if pending == "" {
			return nil
		}
		left := time.Until(deadline)
		if left <= 0 {
			return errcode.New(errcode.Unavailable, fmt.Sprintf("after %s, %s", wait, pending))
		}
		t := time.NewTimer(min(poll, left))
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
}

// notReady describes the first container of project that is not yet
// running and healthy, "" when all are; with settled set, one without a
// healthcheck has to have run for settle. A container that will not get
// there by waiting is an error.
func notReady(ctx context.Context, api API, project string, settled bool) (string, error) {
	cs, err := containers(ctx, api, project)
	if err != nil {
		return "", err
	}
	if len(cs) == 0 {
		return "project " + project + " has no container", nil
	}
	for _, c := range cs {
		name := strings.TrimPrefix(c.Name, "/")
		what := "service " + c.Config.Labels[serviceLabel] + " of project " + project
		logs := "; its log says why: docker logs " + name
		st := c.State
		switch {
		case st.Restarting:
			return what + " keeps restarting" + logs, nil
		case st.Running && st.Health == nil && settled && justStarted(st):
			return fmt.Sprintf("%s has run for less than %s%s", what, settle, logs), nil
		case st.Running && (st.Health == nil || st.Health.Status == "healthy"):
		case st.Running:
			return what + " is " + st.Health.Status + ", not healthy" + logs, nil
		case st.Status == "created":
			return what + " was not started" + logs, nil
		case st.ExitCode == 0 && slices.Contains([]string{"", "no", "on-failure"}, c.HostConfig.RestartPolicy.Name):
		default:
			return "", errcode.New(errcode.Unavailable, fmt.Sprintf("%s stopped with exit status %d%s", what, st.ExitCode, logs))
		}
	}
	return "", nil
}

// justStarted reports whether a running container started less than settle
// ago. A start in the future is a clock set back, which says nothing.
func justStarted(st dockerapi.ContainerState) bool {
	at, err := time.Parse(time.RFC3339Nano, st.StartedAt)
	ago := time.Since(at)
	return err == nil && ago >= 0 && ago < settle
}
