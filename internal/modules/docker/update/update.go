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
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine"
	"github.com/darkraise/darkpanel/internal/modules/docker/imagecheck"
	"github.com/darkraise/darkpanel/internal/modules/docker/registryauth"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// DockerPath is the program the routine runs Compose with.
const DockerPath = "/usr/bin/docker"

// The labels Compose puts on a project's containers.
const (
	projectLabel = "com.docker.compose.project"
	serviceLabel = "com.docker.compose.service"
	oneOffLabel  = "com.docker.compose.oneoff"
	// dependsLabel is "<service>:<condition>:<restart>,...".
	dependsLabel = "com.docker.compose.depends_on"
	// NumberLabel tells the containers of a service apart, from 1 on.
	NumberLabel = "com.docker.compose.container-number"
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
	RemoveContainer(ctx context.Context, id string, opts dockerapi.RemoveContainerOptions) error
}

// Registries are the host's sign-ins to its container registries, as a Compose
// run uses them; *registryauth.Host has them.
type Registries interface {
	// Sync brings the configuration that Compose reads in line with the sign-ins.
	Sync(ctx context.Context) error
	// Explain says why a registry refused an image of what, whose services have
	// these images, from what Compose wrote to stderr. again says that a second run
	// may go better. The image of a service's volume or hook is there under the name
	// that Compose has for it, such as "web:volume 0".
	Explain(ctx context.Context, what string, images map[string]string, stderr []byte) (again bool, err error)
}

// Deps is what the routine reaches the host through. Poll is how often a
// wait inspects the containers; zero is every two seconds. Lstat and
// ReadFile are what engine.CheckComposeRun looks at the host with before
// each Compose run; a run without them, or without Registries, fails. LogTail
// is the last lines of a container's log, with the secrets that Darkpanel put
// into it masked; without it a failure keeps no log.
type Deps struct {
	Exec       core.Runner
	Docker     API
	Registries Registries
	Poll       time.Duration
	Lstat      func(string) (fs.FileInfo, error)
	ReadFile   func(string) ([]byte, error)
	LogTail    func(ctx context.Context, id string, lines int) ([]byte, error)
}

// Project is a Compose project as the exec allowlist takes it: every path
// absolute and clean. RemoveOrphans adds --remove-orphans to every up. Commit,
// when set, is the one the files are of, in whose place the caller puts another
// after a failure. Services, when set, are all the routine acts on, each with
// as many containers as it has, or one, whatever the files declare: another
// service stays as it is. Label is what a message calls the project, "project
// <Name>" when empty. Anew are services whose containers the next up makes anew
// though their configuration is the same: Compose does not when the value of a
// config or secret changed that it had copied into them. MaxMemory bounds a look
// at its resolved configuration, which other people's files can make very large.
type Project struct {
	Name, Dir                 string
	Files, EnvFiles, Profiles []string
	RemoveOrphans             bool
	Commit                    string
	Services                  []string
	Label                     string
	Anew                      []string
	MaxMemory                 core.Memory
}

func (p Project) label() string { return cmp.Or(p.Label, "project "+p.Name) }

// Image is the image one service ran: its ID, and the reference the
// service's container was made from.
type Image struct {
	ID  string `json:"id"`
	Ref string `json:"ref"`
}

// Record is the image of each service of a project, by service name. Mounts, which
// a Capture answers beside them, are those of the container that it took the image
// from; they are no part of the state that a caller journals.
type Record struct {
	Services map[string]Image                  `json:"services"`
	Mounts   map[string][]dockerapi.MountPoint `json:"-"`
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

// Count is how many containers a service has in cs, all of its own. An up that
// was cut off leaves one and the one to replace it, both with its number.
func Count(cs []dockerapi.ContainerJSON) int {
	numbers := map[string]bool{}
	for _, c := range cs {
		numbers[c.Config.Labels[NumberLabel]] = true
	}
	return len(numbers)
}

// made is when a container was created.
func made(c dockerapi.ContainerJSON) time.Time { return instant(c.Created) }

func instant(at string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, at)
	return t
}

// ClearCut removes from project, or from services alone when it is given some,
// each container that an up which was cut off only made to take the place of
// one that is still there. Compose may keep the wrong one of the two, or fail
// to make another of that name. It never started, and the volumes it took over
// stay with the one it was made for.
func ClearCut(ctx context.Context, api API, project string, services ...string) error {
	cs, err := containers(ctx, api, project, services...)
	if err != nil {
		return err
	}
	for _, c := range cs {
		l := c.Config.Labels
		if c.State.Status != "created" || !slices.ContainsFunc(cs, func(o dockerapi.ContainerJSON) bool {
			return o.Config.Labels[serviceLabel] == l[serviceLabel] && o.Config.Labels[NumberLabel] == l[NumberLabel] && made(o).Before(made(c))
		}) {
			continue
		}
		if err := api.RemoveContainer(ctx, c.ID, dockerapi.RemoveContainerOptions{}); err != nil && !dockerapi.IsNotFound(err) {
			return engine.Failed(fmt.Sprintf("Docker could not remove container %s, which an interrupted up of project %s left",
				strings.TrimPrefix(c.Name, "/"), project), err)
		}
	}
	return nil
}

// Up runs up on p, whose services Anew get containers made anew.
func Up(ctx context.Context, d Deps, p Project) error { return up(ctx, d, p, nil) }

// up runs up with flags on p, or, when it is given some, on services alone,
// which leaves out those they depend on.
//
// The containers of Anew that this leaves running as they were follow in a run
// of their own, since Compose makes either all that it is given anew or those
// alone whose configuration changed. It comes second, because a new container may
// need what the first run frees, such as a port that another service had. When
// the first run fails they keep running, unless it waited for one of them, or for
// one that depends on them. Last come those that use the network, processes, IPC
// or volumes of a container that another one took the place of, now or before.
func up(ctx context.Context, d Deps, p Project, services []string, flags ...string) error {
	if err := ClearCut(ctx, d.Docker, p.Name, services...); err != nil {
		return err
	}
	was, err := containers(ctx, d.Docker, p.Name)
	if err != nil {
		return err
	}
	run := func(flags ...string) error {
		verb := append([]string{"up", "-d", "--no-build"}, flags...)
		if p.RemoveOrphans {
			verb = append(verb, "--remove-orphans")
		}
		if len(services) == 0 {
			return Compose(ctx, d, p, verb...)
		}
		return p.upAlone(ctx, d, services, verb...)
	}
	in := func(c dockerapi.ContainerJSON) bool {
		return len(services) == 0 || slices.Contains(services, c.Config.Labels[serviceLabel])
	}
	declared := sync.OnceValues(func() (map[string]service, error) { return p.declared(ctx, d.Exec) })
	lostIn := func(cs []dockerapi.ContainerJSON) (cut, error) {
		cs = slices.DeleteFunc(slices.Clone(cs), func(c dockerapi.ContainerJSON) bool { return !in(c) })
		return cutOff(ctx, d.Docker, cs, declared, func(string) bool { return false })
	}
	// The images are those that the first run used.
	again := func(cs []dockerapi.ContainerJSON, flags ...string) error {
		verb := append([]string{"up", "-d", "--no-build", "--pull", "missing"}, flags...)
		return p.upAlone(ctx, d, servicesOf(cs), append(verb, "--force-recreate")...)
	}
	const after = "after the one whose network, processes, IPC or volumes it uses"
	// Compose starts a container that does not run, such as a job that has ended,
	// and Docker does not when the one whose network it uses is gone. The next run
	// starts such a one after what it waits for, and a job only once. Compose knows
	// no order between a container and one that names it, so the others come first:
	// the new one, whose start the failure may have cut off, unless it waits for
	// something itself, and those that ran.
	joining := func(err error) error {
		if err == nil || errcode.From(err).Code != errcode.DockerComposeUnavailable {
			return err
		}
		var now []dockerapi.ContainerJSON
		var found cut
		look := func() (err error) {
			if now, err = containers(ctx, d.Docker, p.Name); err == nil {
				found, err = lostIn(now)
			}
			return err
		}
		var unready waitedFor
		if look() != nil {
			return err
		}
		stopped := func(c dockerapi.ContainerJSON) bool { return !c.State.Running }
		awaited := errors.As(err, &unready) && unready.needs(now, servicesOf(found.lost))
		if !awaited && !slices.ContainsFunc(found.lost, stopped) {
			return err
		}
		first := slices.DeleteFunc(slices.Clone(now), func(c dockerapi.ContainerJSON) bool {
			return !in(c) || !slices.Contains(found.down, c.ID) || c.Config.Labels[dependsLabel] != "" ||
				slices.ContainsFunc(found.lost, func(l dockerapi.ContainerJSON) bool { return l.ID == c.ID })
		})
		if len(first) > 0 {
			if err := p.upAlone(ctx, d, servicesOf(first), "up", "-d", "--no-build", "--pull", "missing"); err != nil {
				return err
			}
			if err := look(); err != nil {
				return err
			}
		}
		// Another one may use the network of one that this makes anew.
		var joined []string
		for len(found.lost) > 0 {
			joined = append(joined, servicesOf(found.lost)...)
			idle := slices.DeleteFunc(slices.Clone(found.lost), func(c dockerapi.ContainerJSON) bool {
				return !stopped(c) && len(without([]dockerapi.ContainerJSON{c}, found.waiting)) > 0
			})
			for _, some := range []struct {
				cs    []dockerapi.ContainerJSON
				flags []string
			}{{idle, []string{"--no-start"}}, {without(found.lost, idle), nil}} {
				if len(some.cs) == 0 {
					continue
				}
				if err := again(some.cs, some.flags...); err != nil {
					return led("service "+strings.Join(servicesOf(some.cs), ", ")+" could not be made anew "+after, err)
				}
			}
			if err := look(); err != nil {
				return err
			}
		}
		// Compose would start those of a chain side by side, and Docker starts one only
		// while the one before it runs. A job that had ended is left to the last run,
		// which would start it a second time.
		var failed error
		for {
			next := slices.DeleteFunc(slices.Clone(now), func(c dockerapi.ContainerJSON) bool {
				s := c.Config.Labels[serviceLabel]
				return !slices.Contains(joined, s) || !stopped(c) || c.Config.Labels[dependsLabel] != "" || !joinsRunning(c, now) ||
					!slices.ContainsFunc(was, func(o dockerapi.ContainerJSON) bool { return o.Config.Labels[serviceLabel] == s && o.State.Running })
			})
			if len(next) == 0 {
				break
			}
			some := servicesOf(next)
			joined = slices.DeleteFunc(joined, func(s string) bool { return slices.Contains(some, s) })
			if failed = p.upAlone(ctx, d, some, "up", "-d", "--no-build", "--pull", "missing"); failed != nil {
				break
			}
			if err := look(); err != nil {
				return err
			}
		}
		// This also starts the services that have no part in the chain. When one of the
		// chain failed, it may name only the next one, which cannot start without it.
		if err := run("--pull", "missing"); err != nil {
			return cmp.Or(failed, err)
		}
		return nil
	}
	err = joining(run(flags...))
	var unready waitedFor
	waited := errors.As(err, &unready)
	if len(was) == 0 || err != nil && !waited {
		return err
	}
	now, lerr := containers(ctx, d.Docker, p.Name)
	if lerr != nil {
		return cmp.Or(err, lerr)
	}
	stays := func(o dockerapi.ContainerJSON) bool {
		return slices.ContainsFunc(now, func(c dockerapi.ContainerJSON) bool { return c.ID == o.ID })
	}
	// Compose gives a container the values that the files have now whenever it
	// starts it, so one that did not run has them, and a job must not run twice.
	old := slices.DeleteFunc(slices.Clone(was), func(o dockerapi.ContainerJSON) bool {
		s := o.Config.Labels[serviceLabel]
		return !slices.Contains(p.Anew, s) || !in(o) || !o.State.Running || !stays(o)
	})
	if waited && (len(old) == 0 || !unready.needs(now, servicesOf(old))) {
		return err
	}
	remake := func(cs []dockerapi.ContainerJSON, why string) error {
		err := again(cs)
		if err == nil {
			return nil
		}
		lead := "service " + strings.Join(servicesOf(cs), ", ") + " could not be made anew " + why
		if !waited {
			lead = "the project is up, but " + lead
		}
		return led(lead, err)
	}
	if len(old) > 0 {
		if err := remake(old, "to get its new value"); err != nil {
			return err
		}
	}
	if waited {
		if err := joining(run("--pull", "missing")); err != nil {
			return err
		}
		waited = false
	}
	// What uses the network, processes, IPC or volumes of a container that is gone
	// is of no use. A whole run would start each job again, and leaves one alone
	// that names the container and not the service. With no other of that name in
	// its place, there is nothing to make it anew for.
	gone := slices.DeleteFunc(was, func(o dockerapi.ContainerJSON) bool {
		return stays(o) || !slices.ContainsFunc(now, func(c dockerapi.ContainerJSON) bool { return c.Name == o.Name })
	})
	// The first look at the containers is good for this until one was remade.
	fresh := len(old) == 0
	for gone = append(gone, old...); ; fresh = false {
		if !fresh {
			if now, err = containers(ctx, d.Docker, p.Name); err != nil {
				return err
			}
		}
		found, err := lostIn(now)
		if err != nil {
			return err
		}
		users := slices.DeleteFunc(now, func(c dockerapi.ContainerJSON) bool {
			return !in(c) || !slices.ContainsFunc(gone, func(o dockerapi.ContainerJSON) bool { return uses(c, o, now) })
		})
		if len(users) > 0 {
			all, err := declared()
			if err != nil {
				return err
			}
			users = slices.DeleteFunc(users, func(c dockerapi.ContainerJSON) bool {
				_, ok := all[c.Config.Labels[serviceLabel]]
				return !ok
			})
		}
		if gone = append(users, without(found.lost, found.waiting)...); len(gone) == 0 {
			return nil
		}
		if err := remake(gone, after); err != nil {
			return err
		}
	}
}

// without are the containers of cs of services that have none in others.
func without(cs, others []dockerapi.ContainerJSON) []dockerapi.ContainerJSON {
	names := servicesOf(others)
	return slices.DeleteFunc(slices.Clone(cs), func(c dockerapi.ContainerJSON) bool { return slices.Contains(names, c.Config.Labels[serviceLabel]) })
}

// servicesOf are the services of cs, sorted.
func servicesOf(cs []dockerapi.ContainerJSON) []string {
	var out []string
	for _, c := range cs {
		out = append(out, c.Config.Labels[serviceLabel])
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// led is err with lead before what it says.
func led(lead string, err error) error {
	var e *errcode.Error
	if !errors.As(err, &e) {
		return fmt.Errorf("%s: %w", lead, err)
	}
	with := *e
	with.Detail = lead + ": " + e.Detail
	return &with
}

// upAlone runs verb, an up, on services without those they depend on.
func (p Project) upAlone(ctx context.Context, d Deps, services []string, verb ...string) error {
	verb = append(verb, "--no-deps")
	if len(p.Services) > 0 {
		cs, err := containers(ctx, d.Docker, p.Name, services...)
		if err != nil {
			return err
		}
		for _, s := range services {
			of := slices.DeleteFunc(slices.Clone(cs), func(c dockerapi.ContainerJSON) bool { return c.Config.Labels[serviceLabel] != s })
			verb = append(verb, "--scale="+s+"="+strconv.Itoa(max(1, Count(of))))
		}
	}
	return Compose(ctx, d, p, slices.Concat(verb, []string{"--"}, services)...)
}

// joinsRunning reports whether each container whose network, processes or IPC c uses
// is one of cs that runs.
func joinsRunning(c dockerapi.ContainerJSON, cs []dockerapi.ContainerJSON) bool {
	return !slices.ContainsFunc([]string{c.HostConfig.NetworkMode, c.HostConfig.PidMode, c.HostConfig.IpcMode}, func(mode string) bool {
		ref, ok := strings.CutPrefix(mode, "container:")
		return ok && !slices.ContainsFunc(cs, func(o dockerapi.ContainerJSON) bool { return o.Is(ref) && o.State.Running })
	})
}

// uses reports whether c has the network, processes, IPC or volumes of o, which is
// gone, by its ID, or runs with what was o's when it has it by the name: the one of
// now that has the name started after c.
func uses(c, o dockerapi.ContainerJSON, now []dockerapi.ContainerJSON) bool {
	h := c.HostConfig
	for _, mode := range []string{h.NetworkMode, h.PidMode, h.IpcMode} {
		ref, ok := strings.CutPrefix(mode, "container:")
		if ok && o.Is(ref) && (o.HasID(ref) || c.State.Running && slices.ContainsFunc(now, func(n dockerapi.ContainerJSON) bool {
			return n.Name == o.Name && instant(c.State.StartedAt).Before(instant(n.State.StartedAt))
		})) {
			return true
		}
	}
	return slices.ContainsFunc(h.VolumesFrom, func(v string) bool { id, _, _ := strings.Cut(v, ":"); return id == o.ID })
}

// CutOff are those of cs that use the network, processes or IPC of a container
// that Docker has no more, and whose service in resolved, the output of docker
// compose config --format json, names one that runs in its place, or that made says
// an up starts. One that runs has no network, one that does not cannot
// start, and Compose makes neither anew: the name in the files is the same.
func CutOff(ctx context.Context, api API, resolved []byte, cs []dockerapi.ContainerJSON, made func(name string) bool) ([]dockerapi.ContainerJSON, error) {
	found, err := cutOff(ctx, api, cs, func() (map[string]service, error) { return servicesIn(resolved) }, made)
	return without(found.lost, found.waiting), err
}

// cut is what CutOff finds. For those of lost that are waiting, the one that took
// the place of the one they use does not run: down has it by its ID.
type cut struct {
	lost, waiting []dockerapi.ContainerJSON
	down          []string
}

func cutOff(ctx context.Context, api API, cs []dockerapi.ContainerJSON, declared func() (map[string]service, error), made func(string) bool) (found cut, err error) {
	// look answers no ID when Docker has no such container.
	look := func(container string) (dockerapi.ContainerJSON, error) {
		c, err := api.InspectContainer(ctx, container)
		if dockerapi.IsNotFound(err) {
			return dockerapi.ContainerJSON{}, nil
		}
		if err != nil {
			return c, engine.Failed("Docker could not inspect container "+container, err)
		}
		return c, nil
	}
	var services map[string]service
	for _, c := range cs {
		gone, back := false, true
		var down []string
		for i, mode := range []string{c.HostConfig.NetworkMode, c.HostConfig.PidMode, c.HostConfig.IpcMode} {
			id, ok := strings.CutPrefix(mode, "container:")
			if !ok {
				continue
			}
			o, err := look(id)
			if err != nil {
				return cut{}, err
			}
			if o.ID != "" {
				continue
			}
			gone = true
			if services == nil {
				if services, err = declared(); err != nil {
					return cut{}, err
				}
			}
			s := services[c.Config.Labels[serviceLabel]]
			name, ok := strings.CutPrefix([]string{s.NetworkMode, s.Pid, s.Ipc}[i], "container:")
			if !ok {
				back = false
				continue
			}
			if o, err = look(name); err != nil {
				return cut{}, err
			}
			switch {
			case made(name):
			case o.ID == "":
				back = false
			case !o.State.Running:
				down = append(down, o.ID)
			}
		}
		if !gone || !back {
			continue
		}
		found.lost = append(found.lost, c)
		found.down = append(found.down, down...)
		if len(down) > 0 {
			found.waiting = append(found.waiting, c)
		}
	}
	return found, nil
}

// SeeWhy comes before the HostCommand that shows why a run failed.
const SeeWhy = "; to see why, run this on the host: "

// HostCommand is the docker command of args for the operator to run on the
// host, with the environment the agent gives it: root's own home and sign-ins
// would show something else. It is quoted for a shell, because its paths may hold
// what one expands, and comes last in a message with no surrounding ", so neither
// pasting it nor pasting the whole message expands them.
func HostCommand(args []string) string {
	return "HOME= DOCKER_CONFIG=" + engine.DockerConfigDir + " docker " + ShellWords(args)
}

// ShellWords is args as the words of one POSIX shell command.
func ShellWords(args []string) string {
	words := make([]string, len(args))
	for i, a := range args {
		words[i] = shellWord(a)
	}
	return strings.Join(words, " ")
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
// services, or a reason that cause knows, or else how to see it, and leaves out
// what Compose printed, which may hold values of the project's environment.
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
		if !pulls || !says(res.Stderr, dockerapi.RegistryDenied) {
			if pulls && says(res.Stderr, dockerapi.RegistryMissing) {
				if images := p.images(ctx, d.Exec, named(verb)); len(images) > 0 {
					return errcode.New(errcode.DockerComposeUnavailable, "the docker compose "+verb[0]+" command of "+p.label()+" failed: "+registryauth.Missing(images, res.Stderr))
				}
			}
			return failure(p, args, verb[0], res)
		}
		images := p.images(ctx, d.Exec, named(verb))
		if len(images) == 0 {
			return failure(p, args, verb[0], res)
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

// says reports whether what is true of a line that Compose wrote.
func says(stderr []byte, what func(line string) bool) bool {
	for line := range strings.Lines(string(stderr)) {
		if what(strings.TrimRight(line, "\r\n")) {
			return true
		}
	}
	return false
}

// named are the services that verb names, none when it is for all of a project.
func named(verb []string) []string {
	if i := slices.Index(verb, "--"); i >= 0 {
		return verb[i+1:]
	}
	return nil
}

// service is what the routine reads of a service in p's resolved configuration.
type service struct {
	Image    string                          `json:"image"`
	Volumes  []struct{ Type, Source string } `json:"volumes"`
	PreStart []struct{ Image string }        `json:"pre_start"`

	NetworkMode string `json:"network_mode"`
	Pid         string `json:"pid"`
	Ipc         string `json:"ipc"`
}

// servicesIn are the services of resolved, the output of docker compose config
// --format json.
func servicesIn(resolved []byte) (map[string]service, error) {
	var cfg struct {
		Services map[string]service `json:"services"`
	}
	if json.Unmarshal(resolved, &cfg) != nil {
		return nil, errors.New("update: docker compose config answered no JSON")
	}
	return cfg.Services, nil
}

// declared are the services that p's files have with its profiles. The error
// leaves out what Compose printed.
func (p Project) declared(ctx context.Context, x core.Runner) (map[string]service, error) {
	ctx, cancel := context.WithTimeout(ctx, imagesTimeout)
	defer cancel()
	args := p.Args("config", "--format", "json")
	res, err := x.Run(ctx, core.Cmd{Path: DockerPath, Args: args, MaxMemory: p.MaxMemory})
	if err != nil {
		return nil, fmt.Errorf("update: docker compose config for %s: %w", p.label(), err)
	}
	if res.ExitCode != 0 {
		return nil, failure(p, args, "config", res)
	}
	return servicesIn(res.Stdout)
}

// images are the references that the services of p name, or services alone when
// it is given some, as Registries.Explain takes them; none when Compose does not
// tell.
func (p Project) images(ctx context.Context, x core.Runner, services []string) map[string]string {
	all, err := p.declared(ctx, x)
	if err != nil {
		return nil
	}
	images := map[string]string{}
	add := func(name, image string) {
		if image != "" {
			images[name] = image
		}
	}
	for name, s := range all {
		if len(services) > 0 && !slices.Contains(services, name) {
			continue
		}
		add(name, s.Image)
		for i, v := range s.Volumes {
			if v.Type == "image" {
				add(fmt.Sprintf("%s:volume %d", name, i), v.Source)
			}
		}
		for i, h := range s.PreStart {
			add(fmt.Sprintf("%s:pre_start %d", name, i), h.Image)
		}
	}
	return images
}

var (
	// notStarted is the line of Compose, or a part of it, about a container that
	// another one waits for.
	notStarted = lazyregexp.New(`dependency failed to start: container ([a-zA-Z0-9][a-zA-Z0-9_.-]*) (is unhealthy|exited \(\d+\))`)
	// notCompleted is that line about a service that has to end first.
	notCompleted = lazyregexp.New(`service "([a-zA-Z0-9._-]+)" didn't complete successfully: (exit \d+)`)
)

// waitedFor is the cause of a failure that ended a wait for another container,
// of which Compose named either the container or the service.
type waitedFor struct{ container, service string }

func (waitedFor) Error() string { return "a container that another one waits for did not get ready" }

// needs reports whether what w waited for is of one of services, or depends on
// one, directly or not, as the labels of the project's containers cs say.
func (w waitedFor) needs(cs []dockerapi.ContainerJSON, services []string) bool {
	next := []string{w.service}
	for _, c := range cs {
		if w.container != "" && c.Name == "/"+w.container {
			next = append(next, c.Config.Labels[serviceLabel])
		}
	}
	for i := 0; i < len(next); i++ {
		if slices.Contains(services, next[i]) {
			return true
		}
		for _, c := range cs {
			if c.Config.Labels[serviceLabel] != next[i] {
				continue
			}
			for on := range strings.SplitSeq(c.Config.Labels[dependsLabel], ",") {
				if s, _, _ := strings.Cut(on, ":"); !slices.Contains(next, s) {
					next = append(next, s)
				}
			}
		}
	}
	return false
}

// cause names, of the common reasons of a failed run, the one that Compose
// wrote to stderr, "" when it is none of them. It repeats a port and the name of
// a container or a service and nothing else. is is a waitedFor for a wait that
// ended.
func cause(stderr string) (why string, is error) {
	if m := notStarted.FindStringSubmatch(stderr); m != nil {
		return "container " + m[1] + ", which another one waits for, " + m[2] + "; its log may say why", waitedFor{container: m[1]}
	}
	if m := notCompleted.FindStringSubmatch(stderr); m != nil {
		return "service " + m[1] + ", which another one waits for, ended with " + m[2] + "; its log may say why", waitedFor{service: m[1]}
	}
	for line := range strings.Lines(stderr) {
		if _, answer, ok := strings.Cut(line, "Error response from daemon: "); ok {
			if why := dockerapi.Cause(answer); why != "" {
				return why, nil
			}
		}
	}
	return "", nil
}

// failure is the error of a run of verb on p that ended with res.
func failure(p Project, args []string, verb string, res core.CmdResult) error {
	text := fmt.Sprintf("the docker compose %s command of %s failed", verb, p.label())
	if why, is := cause(string(res.Stderr)); why != "" {
		return errcode.Wrap(errcode.DockerComposeUnavailable, is, text+": "+why)
	}
	look := SeeWhy + HostCommand(args)
	switch {
	case p.Commit == "":
	case verb == "pull":
		look = "; to see why, run docker compose pull in a clone of the repository at commit " + p.Commit
	default:
		look = "; what it printed is not shown, because it can hold env values"
	}
	return errcode.New(errcode.DockerComposeUnavailable, fmt.Sprintf("%s with exit status %d%s", text, res.ExitCode, look))
}

// containers returns the containers of project's services, or of services
// alone when it is given some, sorted by name: stopped ones included, one-off
// runs left out.
func containers(ctx context.Context, api API, project string, services ...string) ([]dockerapi.ContainerJSON, error) {
	list, err := api.ListContainers(ctx, dockerapi.ListContainersOptions{
		All: true, Filters: dockerapi.Filters{"label": {projectLabel + "=" + project}},
	})
	if err != nil {
		return nil, engine.Failed("Docker could not list the containers of project "+project, err)
	}
	var out []dockerapi.ContainerJSON
	for _, s := range list {
		c, err := api.InspectContainer(ctx, s.ID)
		if dockerapi.IsNotFound(err) {
			// Removed since it was listed, so it is no longer the project's.
			continue
		}
		if err != nil {
			return nil, engine.Failed(fmt.Sprintf("Docker could not inspect container %s of project %s", s.ID, project), err)
		}
		// The daemon's filter is not relied on.
		l := c.Config.Labels
		if l[projectLabel] != project || l[serviceLabel] == "" || strings.EqualFold(l[oneOffLabel], "true") ||
			len(services) > 0 && !slices.Contains(services, l[serviceLabel]) {
			continue
		}
		out = append(out, c)
	}
	slices.SortFunc(out, func(a, b dockerapi.ContainerJSON) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// Capture records the image of each service of p from its containers. A
// stopped service is recorded too, because up starts it from the same tag;
// of several containers of one service a running one is taken, or else the one
// made last: an up that was cut off stops a container before it starts the one
// it made in its place. A project without containers has an empty record.
func Capture(ctx context.Context, d Deps, p Project) (Record, error) {
	cs, err := containers(ctx, d.Docker, p.Name, p.Services...)
	if err != nil {
		return Record{}, err
	}
	slices.SortStableFunc(cs, func(a, b dockerapi.ContainerJSON) int { return made(b).Compare(made(a)) })
	rec := Record{Services: map[string]Image{}, Mounts: map[string][]dockerapi.MountPoint{}}
	running := map[string]bool{}
	for _, c := range cs {
		service := c.Config.Labels[serviceLabel]
		if _, seen := rec.Services[service]; seen && (running[service] || !c.State.Running) {
			continue
		}
		rec.Services[service], rec.Mounts[service], running[service] = Image{ID: c.Image, Ref: c.Config.Image}, c.Mounts, c.State.Running
	}
	return rec, nil
}

// Images says of the services of a project what an update does about the image
// of each. It pulls those of Pull. Those of Try the project can build too, so
// that a pull which fails, as where no registry has the image, is none of the
// update. Those of Keep stay what the host has under their name, for a reason.
type Images struct {
	Pull, Try []string
	Keep      map[string]string
}

// identityAPI tells where an image came from; *dockerapi.Client has it.
type identityAPI interface {
	InspectImageIdentity(ctx context.Context, ref string) (dockerapi.ImageInspect, error)
}

// ImagesOf reads Images from resolved, the output of docker compose config
// --format json, for all its services or, when it is given some, for services
// alone. An image that no registry has fails the pull of every other one.
func ImagesOf(ctx context.Context, api identityAPI, resolved []byte, services ...string) (Images, error) {
	var cfg struct {
		Services map[string]struct {
			Image  string    `json:"image"`
			Build  *struct{} `json:"build"`
			Policy string    `json:"pull_policy"`
		} `json:"services"`
	}
	if err := json.Unmarshal(resolved, &cfg); err != nil {
		return Images{}, fmt.Errorf("update: read the images of the resolved configuration: %w", err)
	}
	out := Images{Keep: map[string]string{}}
	for _, name := range slices.Sorted(maps.Keys(cfg.Services)) {
		s := cfg.Services[name]
		switch {
		case len(services) > 0 && !slices.Contains(services, name):
			continue
		case s.Image == "":
			out.Keep[name] = "the project builds it"
			continue
		case s.Policy == "never", s.Policy == "build":
			out.Keep[name] = "the service's pull policy is " + s.Policy
			continue
		}
		img, err := api.InspectImageIdentity(ctx, s.Image)
		switch {
		case err != nil && !dockerapi.IsNotFound(err):
			return Images{}, engine.Failed("Docker could not look up the image of service "+name, err)
		case err == nil && imagecheck.IsLocal(img):
			out.Keep[name] = "it came from no registry"
		case s.Build != nil:
			out.Try = append(out.Try, name)
		default:
			out.Pull = append(out.Pull, name)
		}
	}
	return out, nil
}

// Says is what an update does about the image of service, as a plan has it after
// the image's name.
func (i Images) Says(service string) string {
	const anew = ", and its container recreated when the image changed"
	if why, ok := i.Keep[service]; ok {
		return "is not pulled, because " + why + "; its container is recreated only when another image on this host has that name now"
	}
	if slices.Contains(i.Try, service) {
		return "is pulled if a registry has it, since the project can build it too" + anew
	}
	return "is pulled" + anew
}

// Update pulls the images of p as images has it, one that is on the host too,
// whatever the pull policy of its service says, runs up and waits as PullUp does.
func Update(ctx context.Context, d Deps, p Project, images Images, wait time.Duration) error {
	pull := []string{"pull", "--policy", "always"}
	if len(images.Pull) > 0 {
		if err := Compose(ctx, d, p, slices.Concat(pull, []string{"--"}, images.Pull)...); err != nil {
			return pullError{err}
		}
	}
	if len(images.Try) > 0 {
		if err := Compose(ctx, d, p, slices.Concat(pull, []string{"--ignore-pull-failures", "--"}, images.Try)...); err != nil {
			return pullError{err}
		}
	}
	return upHealthy(ctx, d, p, wait)
}

// PullUp pulls p's images, as the pull policies of its services say, runs up and
// waits up to wait for the project's containers (WaitHealthy).
func PullUp(ctx context.Context, d Deps, p Project, wait time.Duration) error {
	pull := []string{"pull"}
	if len(p.Services) > 0 {
		pull = append(append(pull, "--"), p.Services...)
	}
	if err := Compose(ctx, d, p, pull...); err != nil {
		return pullError{err}
	}
	return upHealthy(ctx, d, p, wait)
}

func upHealthy(ctx context.Context, d Deps, p Project, wait time.Duration) error {
	err := up(ctx, d, p, p.Services)
	if err == nil {
		err = waitHealthy(ctx, d.Docker, p.Name, wait, d.poll(), p.Services...)
	}
	if err != nil {
		return keepLog(ctx, d, p, err)
	}
	return nil
}

// pullError is the failure of the pull that comes before the up.
type pullError struct{ error }

func (e pullError) Unwrap() error { return e.error }

// OnlyPulled reports whether err, that of a PullUp or an Update, came before its
// up: no container was touched, and Retag puts back all that changed.
func OnlyPulled(err error) bool {
	var pull pullError
	return errors.As(err, &pull)
}

// Down stops and removes p's containers and networks. Volumes stay: the
// exec allowlist has no down -v.
func Down(ctx context.Context, d Deps, p Project) error {
	return Compose(ctx, d, p, "down")
}

// Run is Capture, then PullUp. When PullUp fails the record is returned
// with the error, for the caller's Rollback or Retag.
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
	_, err := checkRollback(ctx, d, p, r)
	return err
}

// checkRollback is CheckRollback, which also answers the services of r in the
// order in which their images go back.
func checkRollback(ctx context.Context, d Deps, p Project, r Record) ([]string, error) {
	if err := engine.CheckComposeRun(d.Lstat, d.ReadFile); err != nil {
		return nil, core.Definite(err)
	}
	return oldestFirst(ctx, d, p, r)
}

// oldestFirst are the services of r by the age of their images, which are all on
// the host. The newest image comes last, which leaves its reference where a pull
// had moved it.
func oldestFirst(ctx context.Context, d Deps, p Project, r Record) ([]string, error) {
	built := map[string]string{}
	for _, s := range slices.Sorted(maps.Keys(r.Services)) {
		img := r.Services[s]
		switch i, err := d.Docker.InspectImage(ctx, img.ID); {
		case dockerapi.IsNotFound(err):
			return nil, core.Definite(errcode.New(errcode.DockerImageGone, fmt.Sprintf(
				"the image %s that service %s of project %s ran is no longer on this host, so it cannot be restored; nothing was changed",
				img.ID, s, p.Name)))
		case err != nil:
			return nil, core.Definite(engine.Failed(fmt.Sprintf(
				"nothing was changed, because Docker could not look up image %s of service %s in project %s", img.ID, s, p.Name), err))
		default:
			built[s] = i.Created
		}
	}
	return slices.SortedFunc(maps.Keys(r.Services), func(a, b string) int {
		return cmp.Or(strings.Compare(built[a], built[b]), strings.Compare(a, b))
	}), nil
}

// tag gives img, which service ran, its reference back.
func (d Deps) tag(ctx context.Context, p Project, service string, img Image, repo, tag string) error {
	if err := d.Docker.TagImage(ctx, img.ID, repo, tag); err != nil {
		return engine.Failed(fmt.Sprintf("Docker could not tag image %s as %s for service %s of project %s", img.ID, img.Ref, service, p.Name), err)
	}
	return nil
}

// Retag is the Rollback of a PullUp that failed before its up: it gives each
// recorded image its reference back, which the pull may have moved, and runs
// nothing. An up would start what did not run before, and for a service that is
// always pulled it would ask the registry that has just refused.
func Retag(ctx context.Context, d Deps, p Project, r Record) error {
	services, err := oldestFirst(ctx, d, p, r)
	if err != nil {
		return err
	}
	for _, s := range services {
		if repo, tag, ok := splitRef(r.Services[s].Ref); ok {
			if err := d.tag(ctx, p, s, r.Services[s], repo, tag); err != nil {
				return err
			}
		}
	}
	return nil
}

// Rollback tags each recorded image as the reference its service names
// again and runs up, which recreates the containers a pull had moved to
// another image. When services ran two images of one reference it does so for
// each image in turn, with the services alone whose reference names theirs. Its
// up pulls nothing that is there, or a service that is always pulled would get
// the other image back. It changes nothing when CheckRollback refuses it, and
// fails when a service then runs another image than the recorded one. It does
// not wait: the caller decides with WaitHealthy whether the result runs.
func Rollback(ctx context.Context, d Deps, p Project, r Record) error {
	rest, err := checkRollback(ctx, d, p, r)
	if err != nil {
		return err
	}
	// Ahead of the first tag, so that its refusal is right to say that nothing
	// changed.
	if err := d.ready(ctx, true); err != nil {
		return err
	}
	var back []string
	for first := true; first || len(rest) > 0; first = false {
		var now, later []string
		tagged := map[string]string{} // image ID by reference
		for i, s := range slices.Concat(rest, back) {
			img := r.Services[s]
			if repo, tag, ok := splitRef(img.Ref); ok {
				familiar, _ := imagecheck.Normalize(img.Ref)
				ref := cmp.Or(familiar, img.Ref)
				if tagged[ref] == "" {
					if err := d.tag(ctx, p, s, img, repo, tag); err != nil {
						return err
					}
					tagged[ref] = img.ID
				}
				if tagged[ref] != img.ID {
					if i < len(rest) {
						later = append(later, s)
					}
					continue
				}
			}
			now = append(now, s)
		}
		back = slices.DeleteFunc(slices.Concat(rest, back), func(s string) bool { return slices.Contains(later, s) })
		rest = later
		if slices.Sort(now); len(now) == len(r.Services) {
			now = p.Services
		}
		if err := up(ctx, d, p, now, "--pull", "missing"); err != nil {
			return err
		}
		if len(now) == 0 {
			p.Anew = nil
		}
		p.Anew = slices.DeleteFunc(slices.Clone(p.Anew), func(s string) bool { return slices.Contains(now, s) })
	}
	return restored(ctx, d, p, r)
}

// restored fails when a service of p runs another image than r has. A
// reference is the host's, so a pull for another project may move it while p is
// put back.
func restored(ctx context.Context, d Deps, p Project, r Record) error {
	now, err := Capture(ctx, d, p)
	if err != nil {
		return err
	}
	for _, s := range slices.Sorted(maps.Keys(r.Services)) {
		if got, ok := now.Services[s]; ok && got.ID != r.Services[s].ID {
			return errcode.New(errcode.Unavailable, fmt.Sprintf("service %s of project %s did not get image %s back and runs %s",
				s, p.Name, r.Services[s].ID, got.ID))
		}
	}
	return nil
}

func (d Deps) poll() time.Duration {
	if d.Poll > 0 {
		return d.Poll
	}
	return defaultPoll
}

// WaitHealthy waits up to wait until every service container of project, or
// of services alone when it is given some, reports healthy or, when it has no
// healthcheck, has run for settle; with no wait one that runs now is enough. A
// container that exited 0 under restart policy no or on-failure counts as done.
// Any other stopped container is an error at once, and so is a project that has
// no container, or one not ready, when the wait ends.
func WaitHealthy(ctx context.Context, api API, project string, wait time.Duration, services ...string) error {
	return waitHealthy(ctx, api, project, wait, defaultPoll, services...)
}

func waitHealthy(ctx context.Context, api API, project string, wait, poll time.Duration, services ...string) error {
	deadline := time.Now().Add(wait)
	for {
		pending, err := notReady(ctx, api, project, wait > 0, services)
		if err != nil {
			return err
		}
		if pending == nil {
			return nil
		}
		left := time.Until(deadline)
		if left <= 0 {
			return unready{errcode.New(errcode.Unavailable, fmt.Sprintf("after %s, %s", core.InWords(wait), pending.text)), pending.id}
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

// pending is a container that a wait goes on for, or a project without one.
type pending struct{ text, id string }

// notReady describes the first container of project, or of services alone when
// it is given some, that is not yet running and healthy, nil when all are; with
// settled set, one without a healthcheck has to have run for settle. A
// container that will not get there by waiting is an error.
func notReady(ctx context.Context, api API, project string, settled bool, services []string) (*pending, error) {
	cs, err := containers(ctx, api, project, services...)
	if err != nil {
		return nil, err
	}
	if len(cs) == 0 {
		return &pending{text: "project " + project + " has no container"}, nil
	}
	for _, c := range cs {
		name := strings.TrimPrefix(c.Name, "/")
		what := "service " + c.Config.Labels[serviceLabel] + " of project " + project
		logs := "; its log says why: docker logs " + name
		wait := func(text string) (*pending, error) { return &pending{what + text + logs, c.ID}, nil }
		st := c.State
		switch {
		case st.Restarting:
			return wait(" keeps restarting")
		case st.Running && st.Health == nil && settled && justStarted(st):
			return wait(fmt.Sprintf(" has run for less than %s", core.InWords(settle)))
		case st.Running && (st.Health == nil || st.Health.Status == "healthy"):
		case st.Running:
			return wait(" is " + st.Health.Status + ", not healthy")
		case st.Status == "created":
			return wait(" was not started")
		case st.ExitCode == 0 && slices.Contains([]string{"", "no", "on-failure"}, c.HostConfig.RestartPolicy.Name):
		default:
			return nil, unready{errcode.New(errcode.Unavailable, fmt.Sprintf("%s stopped with exit status %d%s", what, st.ExitCode, logs)), c.ID}
		}
	}
	return nil, nil
}

// justStarted reports whether a running container started less than settle
// ago. A start in the future is a clock set back, which says nothing.
func justStarted(st dockerapi.ContainerState) bool {
	at, err := time.Parse(time.RFC3339Nano, st.StartedAt)
	ago := time.Since(at)
	return err == nil && ago >= 0 && ago < settle
}
