package docker

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/docker/dstate"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

const (
	nfWeb    = "shop-web-1"
	nfHelper = "helper:1"
)

// nfForm is one way in which container side uses the network of web, and chain that of
// side.
type nfForm struct {
	mode    func(service, container string) string // in the Compose file, nil when both are outside the project
	ref     func(container string) string          // how Docker has it
	ordered bool                                   // Compose knows which one starts first
	state   []func(*dockerapi.ContainerJSON)       // of side and chain
	held    bool                                   // a backup holds side
}

func (f nfForm) names() (side, chain string) {
	if f.mode == nil {
		return "side", "chain"
	}
	return "shop-side-1", "shop-chain-1"
}

func nfByName(container string) string { return container }

var nfForms = func() map[string]nfForm {
	service := func(service, _ string) string { return "service:" + service }
	container := func(_, container string) string { return "container:" + container }
	short := func(name string) string { return dkID(name)[:12] }
	running := []func(*dockerapi.ContainerJSON){dkRunning}
	return map[string]nfForm{
		"by its service":             {mode: service, ref: dkID, ordered: true, state: running},
		"by its ID":                  {mode: container, ref: dkID, ordered: true, state: running},
		"by its short ID":            {mode: container, ref: short, state: running},
		"by its name":                {mode: container, ref: nfByName, state: running},
		"by its name, stopped":       {mode: container, ref: nfByName},
		"by its ID, stopped":         {mode: container, ref: dkID},
		"by its name, held":          {mode: container, ref: nfByName, state: running, held: true},
		"outside, by its ID":         {ref: dkID, state: running},
		"outside, by its name":       {ref: nfByName, state: running},
		"outside, by name, stopped":  {ref: nfByName},
		"outside, by its name, held": {ref: nfByName, state: running, held: true},
		"outside, by name, paused":   {ref: nfByName, state: []func(*dockerapi.ContainerJSON){dkRunning, nuPaused}},
	}
}()

// nfWorld is project shop with web, and side and chain in the form, on a Docker that
// starts no container before the one whose network it uses.
type nfWorld struct {
	*upWorld
	f     nfForm
	d     *nuDocker
	stale bool   // an up makes web anew
	order string // of a restart by Compose: "", "users first" or "race"
	made  int
}

func newNFWorld(t *testing.T, f nfForm, web ...func(*dockerapi.ContainerJSON)) *nfWorld {
	t.Helper()
	w := &nfWorld{upWorld: newUpWorld(t), f: f}
	w.d = &nuDocker{fakeDocker: w.h.docker}
	w.h.docker.putImage(dockerapi.ImageSummary{ID: "sha256:" + dkID("image:"+nfHelper), RepoTags: []string{nfHelper}, RepoDigests: []string{"helper@sha256:" + dkID("image:"+nfHelper)}, Created: 1790812800, Containers: -1, SharedSize: -1})
	w.add("web", 1, web...)
	side, chain := f.names()
	uses := func(owner string) func(*dockerapi.ContainerJSON) {
		return func(c *dockerapi.ContainerJSON) {
			c.HostConfig.NetworkMode, c.NetworkSettings.Networks = "container:"+f.ref(owner), nil
			c.Config.Image, c.Image = nfHelper, "sha256:"+dkID("image:"+nfHelper)
		}
	}
	files := `{"web": ` + csNginx
	for _, u := range [][3]string{{side, nfWeb, "web"}, {chain, side, "side"}} {
		opts := append([]func(*dockerapi.ContainerJSON){uses(u[1])}, f.state...)
		if f.mode == nil {
			w.h.docker.put(dkContainer(u[0], opts...))
			continue
		}
		name := strings.Split(u[0], "-")[1]
		w.add(name, 1, opts...)
		files += fmt.Sprintf(`, %q: {"image": %q, "network_mode": %q}`, name, nfHelper, f.mode(u[2], u[1]))
	}
	w.declare(files+"}", "")
	// The users have the network of the ones that they started after.
	for i, name := range []string{nfWeb, side, chain} {
		c, _ := w.d.container(name)
		if c.State.Running {
			c.State.StartedAt = fmt.Sprintf("2026-10-01T00:00:0%dZ", i+1)
			w.h.docker.put(c)
		}
	}
	return w
}

// network reports whether container name runs and has a network.
func (w *nfWorld) network(name string) bool {
	c, ok := w.d.container(name)
	if !ok || !c.State.Running {
		return false
	}
	ref, shares := sharedNetwork(c.HostConfig.NetworkMode)
	if !shares {
		return true
	}
	owner, ok := w.d.container(ref)
	return ok && startedBefore(owner, c) && w.network(containerName(owner))
}

// remake is what Compose does to make a container anew.
func (w *nfWorld) remake(name string) {
	ctx := context.Background()
	c, _ := w.d.container(name)
	_ = w.d.RemoveContainer(ctx, name, dockerapi.RemoveContainerOptions{Force: true})
	w.made++
	c.ID = dkID(fmt.Sprintf("%s %d", name, w.made))
	c.State = dockerapi.ContainerState{Status: "created"}
	// Docker puts the ID of a container that exists in place of its name.
	if owner, ok := ownerIn([]dockerapi.ContainerJSON{w.now(nfWeb), w.now("shop-side-1")}, c); ok {
		c.HostConfig.NetworkMode = "container:" + owner.ID
	} else if name == "shop-side-1" {
		c.HostConfig.NetworkMode = "container:" + w.now(nfWeb).ID
	} else if name == "shop-chain-1" {
		c.HostConfig.NetworkMode = "container:" + w.now("shop-side-1").ID
	}
	if id, ok := w.h.docker.findImage(c.Config.Image); ok {
		c.Image = id
	}
	w.h.docker.put(c)
	w.h.clock.Advance(time.Second)
	_, _ = w.d.StartContainer(ctx, name)
}

func (w *nfWorld) now(name string) dockerapi.ContainerJSON { c, _ := w.d.container(name); return c }

// compose is what Compose does for cmd.
func (w *nfWorld) compose(cmd core.Cmd) {
	ctx := context.Background()
	var in []string // of the project, the owner of a network first
	for _, name := range []string{nfWeb, "shop-side-1", "shop-chain-1"} {
		if _, ok := w.d.container(name); ok {
			in = append(in, name)
		}
	}
	failed := false
	start := func(name string) {
		w.h.clock.Advance(time.Second)
		if w.now(name).State.Running {
			return
		}
		if _, err := w.d.StartContainer(ctx, name); err != nil {
			failed = true
		}
	}
	switch at := slices.Index(cmd.Args, "--"); {
	case slices.Contains(cmd.Args, "pull"):
		w.before(cmd)
		w.stale = true
	case slices.Contains(cmd.Args, "restart"):
		if w.order == "users first" && !w.f.ordered {
			slices.Reverse(in)
		}
		if w.order == "race" && !w.f.ordered {
			_, _ = w.d.StopContainer(ctx, nfWeb, 0)
		}
		if w.order == "race" && !w.f.ordered && len(in) > 1 {
			slices.Reverse(in)
		}
		for _, name := range in {
			if w.d.RestartContainer(ctx, name, 0) != nil {
				failed = true
			}
		}
	case slices.Contains(cmd.Args, "--force-recreate"):
		for _, name := range in {
			if slices.Contains(cmd.Args[at:], serviceOf(w.now(name).Config.Labels)) {
				w.remake(name)
			}
		}
	case slices.Contains(cmd.Args, "up"):
		if img, _ := w.h.docker.findImage("nginx:1.27"); w.stale || w.now(nfWeb).Image != img {
			w.remake(nfWeb)
			w.stale = false
			if w.f.mode != nil && w.f.mode("web", nfWeb) == "service:web" {
				w.remake("shop-side-1")
				w.remake("shop-chain-1")
			}
		}
		for _, name := range in {
			if at < 0 || slices.Contains(cmd.Args[at:], serviceOf(w.now(name).Config.Labels)) {
				start(name)
			}
		}
	case slices.Contains(cmd.Args, "down"):
		for _, name := range in {
			_ = w.d.RemoveContainer(ctx, name, dockerapi.RemoveContainerOptions{Force: true})
		}
	default:
		return
	}
	w.h.clock.Advance(time.Second)
	res := core.CmdResult{}
	if failed {
		res = core.CmdResult{ExitCode: 1, Stderr: []byte("Error response from daemon: cannot join network namespace of a non running container: container shop-web-1 is exited")}
	}
	w.h.results[cuKey(cmd.Args)] = res
}

// TestNetworkUsersOfEveryForm holds every change that stops, starts, makes anew or
// removes a container against every form in which others use its network: each one that
// ran runs after it and has a network, or the change fails and names it. Where nothing
// but a person can bring that back, the plan has named it. No undo ends halfway, where
// it would keep the lock of the host's Docker.
func TestNetworkUsersOfEveryForm(t *testing.T) {
	ctx := context.Background()
	stopped := []func(*dockerapi.ContainerJSON){}
	for name, verb := range map[string]struct {
		def   func(dk) core.ActionDef
		on    string // the container, "" for the project
		web   []func(*dockerapi.ContainerJSON)
		stale bool
		order string
		taken bool // web cannot start until the undo
		undo  bool
		ends  bool // a person brings the network back
		waits bool // for a backup that holds one outside the project
	}{
		"restart of the owner":                  {def: dk.containerRestart, on: nfWeb},
		"restart of the stopped owner":          {def: dk.containerRestart, on: nfWeb, web: stopped},
		"start of the owner":                    {def: dk.containerStart, on: nfWeb, web: stopped},
		"stop of the owner":                     {def: dk.containerStop, on: nfWeb, ends: true},
		"undo of a stop of the owner":           {def: dk.containerStop, on: nfWeb, undo: true},
		"restart of the owner that fails":       {def: dk.containerRestart, on: nfWeb, taken: true},
		"undo of a restart of the owner":        {def: dk.containerRestart, on: nfWeb, taken: true, undo: true},
		"restart of a user":                     {def: dk.containerRestart, on: "side"},
		"restart of a user of a stopped one":    {def: dk.containerRestart, on: "side", web: stopped},
		"stop of a user of a stopped one":       {def: dk.containerStop, on: "side", web: stopped, undo: true},
		"undo of a stop of a user":              {def: dk.containerStop, on: "side", undo: true},
		"removal of the owner":                  {def: dk.containerRemove, on: nfWeb, ends: true},
		"project restart":                       {def: dk.composeRestart, waits: true},
		"project restart, users first":          {def: dk.composeRestart, order: "users first"},
		"project restart, side by side":         {def: dk.composeRestart, order: "race"},
		"restart of a stopped project":          {def: dk.composeRestart, web: stopped, order: "race"},
		"project restart that fails":            {def: dk.composeRestart, order: "race", taken: true},
		"undo of a project restart that failed": {def: dk.composeRestart, order: "race", taken: true, undo: true},
		"up that changes nothing":               {def: dk.composeUp},
		"up that starts the owner":              {def: dk.composeUp, web: stopped},
		"up that makes the owner anew":          {def: dk.composeUp, stale: true, waits: true},
		"down":                                  {def: dk.composeDown, ends: true},
		"update":                                {def: dk.composeUpdate, waits: true},
		"undo of an update":                     {def: dk.composeUpdate, undo: true},
	} {
		for form, f := range nfForms {
			t.Run(name+"/"+form, func(t *testing.T) {
				web := verb.web
				if web == nil {
					web = append(web, dkRunning)
				}
				w := newNFWorld(t, f, web...)
				w.order, w.stale = verb.order, verb.stale
				side, chain := f.names()
				names := []string{nfWeb, side, chain}
				if verb.stale {
					w.hashes("chain " + uwHash + "\nside " + uwHash + "\nweb another\n")
				}
				k := w.h.dk()
				k.d.docker = w.d
				k.d.held = func(_ context.Context, id string, _ ...string) error {
					if f.held && id == dkID(side) {
						return errcode.New(errcode.BackupsBusy, "a backup holds container "+side)
					}
					return nil
				}
				var ran, connected []string
				for _, name := range names {
					if w.now(name).State.Running && !w.now(name).State.Paused {
						ran = append(ran, name)
					}
					if w.network(name) && !w.now(name).State.Paused {
						connected = append(connected, name)
					}
				}
				in := cuInput
				if verb.on != "" {
					in = fmt.Sprintf(`{"container":%q,"force":true}`, map[bool]string{true: side, false: verb.on}[verb.on == "side"])
				}
				if verb.on != "" && verb.def(k).Spec.Name != "docker.container.remove" {
					in = strings.Replace(in, `,"force":true`, "", 1)
				}
				def := verb.def(k)
				plan, err := def.Handler.Plan(ctx, w.h.env(""), json.RawMessage(in))
				env := w.h.env("chg1")
				env.Exec = cuExec{Runner: w.h, before: w.compose}
				refused := err != nil
				if f.held && f.mode == nil && verb.waits && errcode.From(err).Code != errcode.BackupsBusy {
					t.Errorf("the plan answers %v while a backup holds %s", err, side)
				}
				lines := nuLines(plan)
				cut := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, "-container "+side+" uses the network of container ") })
				if further := "-container " + chain + " uses the network of container " + side + nuFurther; cut >= 0 && w.now(chain).State.Running &&
					!strings.HasSuffix(lines[cut], "until both have started again") && !slices.Contains(lines, further) {
					t.Errorf("the plan says %q, want also %q", lines, further)
				}
				if !refused {
					w.h.clock.Advance(time.Minute)
					if verb.taken {
						w.d.taken = nfWeb
					}
					if def.Spec.Task {
						_, err = def.Handler.Task(ctx, env, json.RawMessage(in))
					} else {
						_, err = def.Handler.Apply(ctx, env, json.RawMessage(in))
					}
				}
				says := errcode.From(err).Detail
				w.d.taken = ""
				w.h.clock.Advance(time.Minute)
				undone := verb.undo && !refused
				if undone {
					effects := w.h.journal.effects()
					undoErr := def.Handler.UndoCheck(ctx, env, effects)
					if undoErr != nil {
						if !core.IsDefinite(undoErr) || errcode.From(undoErr).Detail == "" {
							t.Errorf("the check before the undo: %v", undoErr)
						}
						return
					}
					for _, e := range slices.Backward(effects) {
						if e.State != core.EffectMade {
							continue
						}
						if obs, err := def.Handler.Observe(ctx, env, e); err != nil || !dstate.SameState(obs.Current.State, e.Post.State) {
							t.Fatalf("the undo stops at %s: it is %s now (%v), and was %s", e.Resource, obs.Current.State, err, e.Post.State)
						}
						if _, err := def.Handler.Inverse(ctx, env, e); err != nil {
							t.Fatalf("the undo stops at %s: %v", e.Resource, err)
						}
					}
				}
				if refused && len(w.h.journal.effects()) > 0 {
					t.Error("the plan was refused and something journaled")
				}

				whole := true
				for _, name := range names {
					c, ok := w.d.container(name)
					// One that ran without a network is to have it once web runs.
					due := slices.Contains(connected, name) || slices.Contains(ran, name) && c.State.Running && w.now(nfWeb).State.Running
					if !ok || w.network(name) || !due {
						whole = whole && (ok || verb.ends) && (!slices.Contains(ran, name) || !ok || c.State.Running)
						continue
					}
					whole = false
					// The agent's log has what an undo could not restart.
					if strings.Contains(says, name) && (!undone || f.held) {
						continue
					}
					planned := slices.ContainsFunc(plan.Diff, func(l core.DiffLine) bool {
						final := verb.ends || strings.Contains(l.Text, "until it is made anew") || (strings.Contains(l.Text, "until you restart it") || strings.HasSuffix(l.Text, nuFurther)) && (f.held || f.ref(nfWeb) != nfWeb || len(f.state) > 1)
						return l.Op == "-" && strings.HasPrefix(l.Text, "container "+name+" ") && final
					})
					target := verb.ends && name == cmp.Or(verb.on, nfWeb)
					if !planned && !target {
						t.Errorf("%s runs: %v, without a network, and neither the plan %q nor the error %q names it", name, c.State.Running, nuLines(plan), says)
					}
				}
				if err != nil && !refused && !verb.taken && !f.held && whole {
					t.Errorf("all is well, and the change fails: %v", err)
				}
			})
		}
	}
}
