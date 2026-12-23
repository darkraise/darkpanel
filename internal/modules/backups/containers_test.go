package backups

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// sharing is c with a mode of another container: "network:c1", "processes:c1"
// or "IPC:c1".
func sharing(c dockerapi.ContainerJSON, with string) dockerapi.ContainerJSON {
	what, id, _ := strings.Cut(with, ":")
	*map[string]*string{"network": &c.HostConfig.NetworkMode, "processes": &c.HostConfig.PidMode, "IPC": &c.HostConfig.IpcMode}[what] = "container:" + id
	return c
}

// linked is c with a link to container to.
func linked(c dockerapi.ContainerJSON, to string) dockerapi.ContainerJSON {
	c.HostConfig.Links = []string{"/" + to + ":" + c.Name + "/db"}
	return c
}

// A container that uses the network, processes or IPC of another has none of
// them any more once that one was stopped, and does not start before it runs.
func TestContainersThatShareStopAndStartTogether(t *testing.T) {
	for name, tt := range map[string]struct {
		containers []dockerapi.ContainerJSON
		// stops and starts are their orders; keys are the projects held.
		stops, starts, keys []string
	}{
		// As a VPN container with its clients, of which none has the volume.
		"clients of the one that has the volume": {[]dockerapi.ContainerJSON{
			sharing(dockerContainer("net", "clients"), "network:c1"), sharing(dockerContainer("pid", ""), "processes:c1"),
			sharing(dockerContainer("ipc", "shop"), "IPC:c1"), dockerContainer("c1", "shop", "pgdata"),
		}, []string{"net", "pid", "ipc", "c1"}, []string{"c1", "net", "pid", "ipc"}, []string{"compose:clients", "compose:shop"}},
		// Docker lists the newest first, and a client is made after its owner.
		"both have the volume": {[]dockerapi.ContainerJSON{
			sharing(dockerContainer("c2", "shop", "pgdata"), "network:c1"), dockerContainer("c1", "shop", "pgdata"),
		}, []string{"c2", "c1"}, []string{"c1", "c2"}, []string{"compose:shop"}},
		"a client of a client": {[]dockerapi.ContainerJSON{
			dockerContainer("c1", "shop", "pgdata"), sharing(dockerContainer("last", "shop"), "processes:next"), sharing(dockerContainer("next", "shop"), "network:c1"),
		}, []string{"last", "next", "c1"}, []string{"c1", "next", "last"}, []string{"compose:shop"}},
		// A link holds back only the start.
		"linked ones": {[]dockerapi.ContainerJSON{
			linked(dockerContainer("goes-on", "web"), "c1"), linked(dockerContainer("c2", "shop", "pgdata"), "c1"), dockerContainer("c1", "shop", "pgdata"),
		}, []string{"c2", "c1"}, []string{"c1", "c2"}, []string{"compose:shop"}},
		// Its owner goes on, and so do that one's other clients.
		"only a client has the volume": {[]dockerapi.ContainerJSON{
			sharing(dockerContainer("c1", "shop", "pgdata"), "network:vpn"), sharing(dockerContainer("other", "web"), "network:vpn"), dockerContainer("vpn", "web"),
		}, []string{"c1"}, []string{"c1"}, []string{"compose:shop"}},
		"a client that does not run": {[]dockerapi.ContainerJSON{
			sharing(dockerContainer("c3", "web"), "network:c1"), dockerContainer("c1", "shop", "pgdata"),
		}, []string{"c1"}, []string{"c1"}, []string{"compose:shop"}},
	} {
		var want []string
		for _, id := range tt.stops {
			want = append(want, "stop "+id+" t=60")
		}
		started := make([]string, len(tt.starts))
		for i, id := range tt.starts {
			started[i] = "start " + id
		}
		// check looks at the file and the keys while a container stops.
		check := func(t *testing.T, r *planRig, file string, owner string) {
			t.Helper()
			if st, _ := r.stopFile(file); !slices.Equal(st.Containers, tt.starts) {
				t.Errorf("the stop-state file lists %q, want them in the order they start in: %q", st.Containers, tt.starts)
			}
			for _, key := range tt.keys {
				if rows := r.lockRows(); !slices.Contains(rows, key+" "+owner) {
					t.Errorf("lock rows %q while a container stops, want %s held", rows, key)
				}
			}
		}
		t.Run("a run: "+name, func(t *testing.T) {
			r := newRunRig(t)
			d := r.useStopDocker()
			d.has(tt.containers...)
			d.onStop = func(string) { check(t, r.planRig, "a.stopped", "backup-run:a") }
			r.apply("create", stopPlan("a"))
			rec := r.mustRun("a")
			if got := d.take(); !slices.Equal(got, slices.Concat(want, []string{"restic darkpanel,plan:a,run,kind:volume,volume:pgdata"}, started)) {
				t.Errorf("events %q, want %q, the snapshot and %q", got, want, started)
			}
			if rec.State != RunSucceeded || len(r.lockRows()) != 0 {
				t.Errorf("record %+v and lock rows %q, want succeeded and none", rec, r.lockRows())
			}
		})
		t.Run("a restore: "+name, func(t *testing.T) {
			r := newInplaceRig(t)
			r.volumeSnapshot(pgdataPath)
			r.docker.has(tt.containers...)
			r.docker.onStop = func(string) {
				if files := r.stopFiles(); len(files) == 1 {
					check(t, r.planRig, files[0], strings.TrimSuffix(strings.TrimPrefix(files[0], "restore-"), ".restore-stopped"))
				}
			}
			in := RestoreInplaceInput{Repo: "D1", Snapshot: snapID(0), Kind: "volume"}
			pv, err := r.planRestore("inplace", in)
			if err != nil {
				t.Fatal(err)
			}
			for _, c := range tt.containers {
				if named := strings.Contains(planText(pv), c.ID); named != slices.Contains(tt.stops, c.ID) {
					t.Errorf("the plan names %s: %t; want those that stop and no other:%s", c.ID, named, planText(pv))
				}
			}
			r.restored(in)
			if got := r.docker.take(); !slices.Equal(got, slices.Concat(want, []string{"restic backup", "restic restore"}, started)) {
				t.Errorf("events %q, want %q, the restore and %q", got, want, started)
			}
		})
	}
}

// changed is c as change leaves it.
func changed(c dockerapi.ContainerJSON, change func(*dockerapi.ContainerJSON)) dockerapi.ContainerJSON {
	change(&c)
	return c
}

// A container that a stop and a start would not leave as it was is not
// stopped: the volume is not read or restored, and its plan says so.
func TestContainersThatCannotStop(t *testing.T) {
	remove := func(c *dockerapi.ContainerJSON) { c.HostConfig.AutoRemove = true }
	c1 := dockerContainer("c1", "shop", "pgdata")
	for name, tt := range map[string]struct {
		containers []dockerapi.ContainerJSON
		paused     string
		says       string
	}{
		"started with --rm": {[]dockerapi.ContainerJSON{changed(dockerContainer("job", "shop", "pgdata"), remove), c1}, "",
			"container job was started with --rm, so stopping it would remove it"},
		"a client started with --rm": {[]dockerapi.ContainerJSON{changed(sharing(dockerContainer("job", ""), "network:c1"), remove), c1}, "",
			"container job was started with --rm, so stopping it would remove it"},
		"a paused one": {[]dockerapi.ContainerJSON{dockerContainer("c2", "shop", "pgdata"), c1}, "c2",
			"container c2 is paused, and would no longer be once it was started again"},
		"one of a Swarm service": {[]dockerapi.ContainerJSON{
			changed(c1, func(c *dockerapi.ContainerJSON) {
				c.Config.Labels = map[string]string{"com.docker.swarm.task.id": "t1"}
			}),
		}, "", "container c1 belongs to a Swarm service, which would start another in its place"},
		"a client of one that is gone": {[]dockerapi.ContainerJSON{sharing(c1, "network:vpn")}, "",
			"container c1 uses the network of a container that does not run, so it would not start again"},
		"linked to one that does not run": {[]dockerapi.ContainerJSON{linked(c1, "c3"), dockerContainer("c3", "web")}, "",
			"container c1 is linked to a container that does not run, so it would not start again"},
		"two of them": {[]dockerapi.ContainerJSON{changed(dockerContainer("job", "shop", "pgdata"), remove), sharing(c1, "IPC:vpn")}, "",
			"container job was started with --rm, so stopping it would remove it; " +
				"container c1 uses the IPC of a container that does not run, so it would not start again"},
	} {
		has := func(d *stopDocker) {
			d.has(tt.containers...)
			d.paused[tt.paused] = true
		}
		t.Run("a run: "+name, func(t *testing.T) {
			r := newRunRig(t)
			d := r.useStopDocker()
			has(d)
			r.apply("create", stopPlan("a", "/srv"))
			rec := r.mustRun("a")
			if len(rec.Snapshots) != 2 || rec.State != RunPartial || rec.Snapshots[0].State != RunSucceeded || rec.Snapshots[1].State != RunFailed ||
				rec.Snapshots[1].ErrorCode != string(errcode.DockerInUse) || rec.Snapshots[1].Cause != "volume pgdata was not read: "+tt.says {
				t.Errorf("record %+v, want the volume failed with %s and %q, and the path read", rec, errcode.DockerInUse, tt.says)
			}
			if got := d.take(); !slices.Equal(got, []string{"restic darkpanel,plan:a,run,kind:files"}) {
				t.Errorf("events %q, want no container stopped and the volume not read", got)
			}
			if rows, files := r.lockRows(), r.stopFiles(); len(rows) != 0 || len(files) != 0 {
				t.Errorf("lock rows %q and stop-state files %q left behind", rows, files)
			}
		})
		in := RestoreInplaceInput{Repo: "D1", Snapshot: snapID(0), Kind: "volume"}
		refused := func(t *testing.T, r *inplaceRig, err error) {
			t.Helper()
			if errcode.From(err).Code != errcode.DockerInUse || !strings.Contains(fmt.Sprint(err), "volume pgdata was not restored: "+tt.says) {
				t.Errorf("the restore: %v, want %s and %q", err, errcode.DockerInUse, tt.says)
			}
			if got, ran, files := r.docker.take(), r.changing(), r.stopFiles(); len(got) != 0 || len(ran) != 0 || len(files) != 0 {
				t.Errorf("events %q, restic calls %q and stop-state files %q, want none", got, ran, files)
			}
		}
		t.Run("a restore's plan: "+name, func(t *testing.T) {
			r := newInplaceRig(t)
			r.volumeSnapshot(pgdataPath)
			has(r.docker)
			_, err := r.planRestore("inplace", in)
			refused(t, r, err)
		})
		t.Run("a restore since its plan: "+name, func(t *testing.T) {
			r := newInplaceRig(t)
			r.volumeSnapshot(pgdataPath)
			// The task alone asks restic what the snapshot holds.
			r.fake.onList = func() { has(r.docker) }
			cv, err := r.act("inplace", in)
			if cv.State != core.StateFailed {
				t.Errorf("the restore ends %s", cv.State)
			}
			refused(t, r, err)
		})
		t.Run("a backup plan: "+name, func(t *testing.T) {
			r := newPlansOnDocker(t)
			has(r.docker)
			pv, err := r.planAs(agentAdmin, "create", stopPlan("a"))
			if err != nil {
				t.Fatal(err)
			}
			if want := "a run now would not read volume pgdata: " + tt.says; !strings.Contains(planText(pv), want) {
				t.Errorf("the plan does not say %q:%s", want, planText(pv))
			}
		})
	}
}

// plansOnDocker is a plan rig whose host has the containers of a stopDocker.
type plansOnDocker struct {
	*planRig
	docker *stopDocker
}

func newPlansOnDocker(t *testing.T) *plansOnDocker {
	t.Helper()
	r := newRunRig(t)
	d := r.useStopDocker()
	oldDocker := newDocker
	newDocker = func() *dockerapi.Client { return dockerapi.New(d.sock) }
	t.Cleanup(func() { newDocker = oldDocker })
	r.m.d.users = volumeUsers
	r.engine = r.newEngine()
	return &plansOnDocker{r.planRig, d}
}

// A backup plan says which containers its runs stop, or that Docker did not
// tell, and its apply does not depend on them.
func TestPlanNamesTheContainersRunsStop(t *testing.T) {
	r := newPlansOnDocker(t)
	in := stopPlan("a")
	in.Sources.Volumes = append(in.Sources.Volumes, VolumeSource{Name: "appdata"}, VolumeSource{Name: "cache", StopContainers: true})
	rigVolumes["cache"] = true
	defer delete(rigVolumes, "cache")
	r.docker.stop("c5")
	r.docker.has(append(r.docker.containers, sharing(dockerContainer("net", "web"), "network:c1"), dockerContainer("app", "web", "appdata"))...)
	pv, err := r.planAs(agentAdmin, "create", in)
	if err != nil {
		t.Fatal(err)
	}
	text := planText(pv)
	if want := "a run now would stop these running containers while it reads volume pgdata, then start them again: c1, c2, net (uses the network of c1)"; !strings.Contains(text, want) {
		t.Errorf("the plan does not say %q:%s", want, text)
	}
	if strings.Contains(text, "cache") || strings.Contains(text, "appdata") {
		t.Errorf("the plan names a volume whose containers no run stops:%s", text)
	}
	r.docker.has()
	if cv, err := r.engine.Apply(t.Context(), agentAdmin, pv.PlanID, core.ApplyOptions{Confirmation: pv.Confirmation}); err != nil || cv.State != core.StateCompleted {
		t.Errorf("the plan's apply once the containers were gone: %s, %v", cv.State, err)
	}

	r.m.d.users = func(context.Context, string) (volumeUse, error) { return volumeUse{}, errors.New("no answer") }
	r.engine = r.newEngine()
	if pv, err = r.planAs(agentAdmin, "create", stopPlan("b")); err != nil {
		t.Fatal(err)
	}
	if want := "Docker did not say which containers a run would stop while it reads volume pgdata"; !strings.Contains(planText(pv), want) {
		t.Errorf("the plan does not say %q:%s", want, planText(pv))
	}
}

// planText are a plan's lines, each with its sign.
func planText(pv core.PlanView) string {
	var b strings.Builder
	for _, l := range pv.Diff {
		b.WriteString("\n" + l.Op + " " + l.Text)
	}
	return b.String()
}
