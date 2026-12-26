package backups

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/platform"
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
		// stops and starts are their orders; keys are the lock keys held.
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
		// Docker keeps a name when the client was made before its owner.
		"a client that has the name": {[]dockerapi.ContainerJSON{
			sharing(dockerContainer("last", "shop"), "network:next"), sharing(dockerContainer("next", "shop"), "network:the-c1"),
			changed(dockerContainer("c1", "shop", "pgdata"), func(c *dockerapi.ContainerJSON) { c.Name = "/the-c1" }),
		}, []string{"last", "next", "c1"}, []string{"c1", "next", "last"}, []string{"compose:shop"}},
		// A link holds back only the start.
		"linked ones": {[]dockerapi.ContainerJSON{
			linked(dockerContainer("goes-on", "web"), "c1"), linked(dockerContainer("c2", "shop", "pgdata"), "c1"), dockerContainer("c1", "shop", "pgdata"),
		}, []string{"c2", "c1"}, []string{"c1", "c2"}, []string{"compose:shop"}},
		// Its owner goes on, and so do that one's other clients.
		"only a client has the volume": {[]dockerapi.ContainerJSON{
			sharing(dockerContainer("c1", "shop", "pgdata"), "network:vpn"), sharing(dockerContainer("other", "web"), "network:vpn"), dockerContainer("vpn", "web"),
		}, []string{"c1"}, []string{"c1"}, []string{"compose:shop"}},
		"a module's own is a client": {[]dockerapi.ContainerJSON{
			changed(sharing(dockerContainer("net", ""), "network:c1"), func(c *dockerapi.ContainerJSON) {
				c.Config.Labels = map[string]string{core.LabelModule: "headscale"}
			}), dockerContainer("c1", "shop", "pgdata"),
		}, []string{"net", "c1"}, []string{"c1", "net"}, []string{"compose:shop", "container:net"}},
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
				files := r.stopFiles()
				if len(files) != 1 {
					t.Errorf("stop-state files %q while a container stops, want the restore's", files)
					return
				}
				check(t, r.planRig, files[0], strings.TrimSuffix(strings.TrimPrefix(files[0], "restore-"), ".restore-stopped"))
				if waits := r.fake.ran("cat"); len(waits) != 1 || !slices.Equal(values(waits[0].Args, "--retry-lock"), []string{"30m"}) {
					t.Errorf("restic %+v before a container stops, want the wait for the repository", waits)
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
			if wait := values(r.fake.ran("backup")[0].Args, "--retry-lock"); !slices.Equal(wait, []string{"1m"}) {
				t.Errorf("the pre-restore snapshot waits %q for a lock while the containers are down, want 1m", wait)
			}
		})
	}
}

// changed is c as change leaves it.
func changed(c dockerapi.ContainerJSON, change func(*dockerapi.ContainerJSON)) dockerapi.ContainerJSON {
	change(&c)
	return c
}

// A server whose data is broken is what a backup is restored for. Docker starts
// it again and again, so it has to be stopped like one that runs, and its module
// kept off.
func TestCrashingContainerIsStopped(t *testing.T) {
	broken := changed(dockerContainer("hs", "", "pgdata"), func(c *dockerapi.ContainerJSON) {
		c.Config.Labels = map[string]string{core.LabelModule: "headscale"}
	})
	check := func(t *testing.T, d *stopDocker, rows func() []string, restic string) {
		t.Helper()
		if got, want := d.take(), []string{"stop hs t=60", restic}; len(got) < 3 || !slices.Equal(got[:2], want) || got[len(got)-1] != "start hs" {
			t.Errorf("events %q, want %q first and a start at the end", got, want)
		}
		if left := rows(); len(left) != 0 {
			t.Errorf("lock rows %q are left", left)
		}
	}
	held := func(t *testing.T, rows func() []string) func(string) {
		return func(string) {
			if got := rows(); !slices.ContainsFunc(got, func(row string) bool { return strings.HasPrefix(row, "container:hs ") }) {
				t.Errorf("lock rows %q while the container stops, want its key held", got)
			}
		}
	}
	t.Run("a run", func(t *testing.T) {
		r := newRunRig(t)
		d := r.useStopDocker()
		d.has(broken)
		d.crashing, d.onStop = "hs", held(t, r.lockRows)
		r.apply("create", stopPlan("a"))
		if rec := r.mustRun("a"); rec.State != RunSucceeded {
			t.Errorf("record %+v", rec)
		}
		check(t, d, r.lockRows, "restic darkpanel,plan:a,run,kind:volume,volume:pgdata")
	})
	t.Run("a restore", func(t *testing.T) {
		r := newInplaceRig(t)
		r.volumeSnapshot(pgdataPath)
		r.docker.has(broken)
		r.docker.crashing, r.docker.onStop = "hs", held(t, r.lockRows)
		r.restored(RestoreInplaceInput{Repo: "D1", Snapshot: snapID(0), Kind: "volume"})
		check(t, r.docker, r.lockRows, "restic backup")
	})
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

// meddling is what somebody else does to the containers of volume pgdata
// while they are down, and what a run or a restore says of it, "" for nothing.
var meddling = map[string]struct {
	does func(d *stopDocker)
	says string
}{
	"starts one":                         {func(d *stopDocker) { d.start("c1") }, "containers that use it ran meanwhile: c1"},
	"starts one and stops it again":      {func(d *stopDocker) { d.start("c1"); d.stop("c1") }, "containers that use it ran meanwhile: c1"},
	"starts one that did not run":        {func(d *stopDocker) { d.start("c3") }, "containers that use it ran meanwhile: c3"},
	"makes and starts one":               {func(d *stopDocker) { d.create(dockerContainer("c9", "blog", "pgdata"), true) }, "containers that use it ran meanwhile: c9"},
	"makes one and does not start it":    {func(d *stopDocker) { d.create(dockerContainer("c9", "blog", "pgdata"), false) }, ""},
	"starts one that uses other volumes": {func(d *stopDocker) { d.stop("c5"); d.start("c5") }, ""},
	"removes one":                        {func(d *stopDocker) { d.remove("c2") }, "container c2 no longer exists"},
	"removes one that did not run":       {func(d *stopDocker) { d.remove("c3") }, ""},
	"leaves Docker without an answer":    {func(d *stopDocker) { d.mu.Lock(); d.silent = true; d.mu.Unlock() }, "Docker did not say which containers ran meanwhile"},
}

// A run does not call a snapshot succeeded that a container may have written
// under, and puts the containers it stopped back all the same.
func TestRunWhileSomebodyMeddles(t *testing.T) {
	for name, m := range meddling {
		t.Run(name, func(t *testing.T) {
			r := newRunRig(t)
			d := r.useStopDocker()
			r.apply("create", stopPlan("a"))
			backup := r.pipe.backup
			r.pipe.backup = func(cmd core.Cmd, stdout io.Writer) error {
				m.does(d)
				return backup(cmd, stdout)
			}
			rec := r.mustRun("a")
			want := RunSucceeded
			if m.says != "" {
				want = RunPartial
			}
			if s := rec.Snapshots; rec.State != want || len(s) != 1 || s[0].State != want || s[0].ID == "" || !strings.Contains(s[0].Cause, m.says) || (s[0].Cause == "") != (m.says == "") {
				t.Errorf("record %+v, want %s and the cause %q", rec, want, m.says)
			}
			if used := strings.Contains(m.says, "ran meanwhile"); len(rec.Snapshots) == 1 && rec.Snapshots[0].Incomplete != used {
				t.Errorf("record %+v, want it incomplete: %t, so that it takes the place of no whole one", rec, used)
			}
			if !d.runs("c1") || !d.gone["c2"] && !d.runs("c2") {
				t.Errorf("c1 runs: %t, c2 runs: %t; want them started again", d.runs("c1"), d.runs("c2"))
			}
			if rows, files := r.lockRows(), r.stopFiles(); len(rows) != 0 || len(files) != 0 {
				t.Errorf("lock rows %q and stop-state files %q left behind", rows, files)
			}
		})
	}

	// The mark is set once the containers run again, since it can wait for
	// another host, and before the dumps, which can take hours.
	for name, spoil := range map[string]func(d *stopDocker, repo *resticRepo){
		"a container that used the volume": func(d *stopDocker, _ *resticRepo) { d.start("c1") },
		"a file that restic cannot read":   func(_ *stopDocker, repo *resticRepo) { repo.unread[pgdataPath] = true },
	} {
		t.Run("the mark for "+name, func(t *testing.T) {
			r := newRunRig(t)
			d := r.useStopDocker()
			r.useDumps("pg1", "postgres").names["darkpanel-db-pg1"] = []string{"shop"}
			repo := r.useRepository()
			in := stopPlan("a")
			in.Sources.Instances = []string{"pg1"}
			r.apply("create", in)
			backup, run := r.pipe.backup, r.pipe.run
			r.pipe.backup = func(cmd core.Cmd, stdout io.Writer) error {
				if strings.Contains(strings.Join(cmd.Args, " "), "kind:db") {
					panic(errKilled)
				}
				spoil(d, repo)
				return backup(cmd, stdout)
			}
			r.pipe.run = func(cmd core.Cmd) (core.CmdResult, error) {
				if cmd.Args[0] == "tag" && (!d.runs("c1") || !d.runs("c2") || len(r.lockRows()) != 0) {
					t.Errorf("marked while c1 runs: %t, c2 runs: %t, with the lock rows %q", d.runs("c1"), d.runs("c2"), r.lockRows())
				}
				return run(cmd)
			}
			r.dies("a")
			if len(repo.snaps) != 1 || !slices.Contains(repo.snaps[0].Tags, tagIncomplete) {
				t.Errorf("a run that was killed in the dump after it left %+v, want the volume's snapshot marked", repo.snaps)
			}
		})
	}

	// Before restic has read anything there is nothing to keep.
	t.Run("while the containers stop", func(t *testing.T) {
		r := newRunRig(t)
		d := r.useStopDocker()
		r.apply("create", stopPlan("a"))
		d.onStop = func(id string) {
			if id == "c2" {
				d.start("c1")
			}
		}
		rec := r.mustRun("a")
		if s := rec.Snapshots; len(s) != 1 || s[0].State != RunFailed || s[0].ErrorCode != string(errcode.DockerInUse) ||
			s[0].Cause != "volume pgdata was not read: containers that use it ran meanwhile: c1" {
			t.Errorf("record %+v, want the volume not read for container c1", rec)
		}
		if got := d.take(); !slices.Equal(got, []string{"stop c1 t=60", "stop c2 t=60", "start c1", "start c2"}) {
			t.Errorf("events %q, want no snapshot and both containers started again", got)
		}
	})
}

// Another host has the repository to itself while it prunes or checks it. The
// containers run meanwhile, and are down for a minute at most when it takes the
// repository in the moment after the wait.
func TestStoppedVolumeWaitsForTheRepositoryFirst(t *testing.T) {
	locked := &platform.StreamExit{Code: resticLocked, Stderr: "repository is already locked exclusively by PID 7 on web-2\n"}
	for name, tt := range map[string]struct {
		busy  int // how many backups find the repository locked
		never bool
		want  []string
	}{
		"free":            {0, false, []string{"wait 30m", "stop c1 t=60", "stop c2 t=60", "backup 1m", "start c1", "start c2"}},
		"taken once more": {1, false, []string{"wait 30m", "stop c1 t=60", "stop c2 t=60", "backup 1m", "start c1", "start c2", "wait 30m", "stop c1 t=60", "stop c2 t=60", "backup 1m", "start c1", "start c2"}},
		"taken twice":     {2, false, []string{"wait 30m", "stop c1 t=60", "stop c2 t=60", "backup 1m", "start c1", "start c2", "wait 30m", "stop c1 t=60", "stop c2 t=60", "backup 1m", "start c1", "start c2"}},
		"never free":      {0, true, []string{"wait 30m"}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRunRig(t)
			d := r.useStopDocker()
			r.apply("create", stopPlan("a"))
			backup, busy := r.pipe.backup, tt.busy
			r.pipe.backup = func(cmd core.Cmd, stdout io.Writer) error {
				d.add("backup " + values(cmd.Args, "--retry-lock")[0])
				if busy--; busy >= 0 {
					return locked
				}
				return backup(cmd, stdout)
			}
			r.pipe.run = func(cmd core.Cmd) (core.CmdResult, error) {
				if wait := values(cmd.Args, "--retry-lock"); cmd.Args[0] == "cat" && len(wait) == 1 {
					d.add("wait " + wait[0])
					if tt.never {
						return core.CmdResult{ExitCode: locked.Code, Stderr: []byte(locked.Stderr)}, nil
					}
				}
				return core.CmdResult{}, nil
			}
			d.take()
			rec := r.mustRun("a")
			if got := slices.DeleteFunc(d.take(), func(e string) bool { return strings.HasPrefix(e, "restic") }); !slices.Equal(got, tt.want) {
				t.Errorf("events %q, want %q", got, tt.want)
			}
			if fails := tt.never || tt.busy == 2; len(rec.Snapshots) != 1 || (rec.State == RunFailed) != fails || fails && !strings.Contains(rec.Cause, "locked") {
				t.Errorf("record %+v, want one snapshot that failed for the lock: %t", rec, fails)
			}
		})
	}
}

// Docker's answer to a start says "not found" of a network that was removed,
// too. The container is still there, and is started once it can be.
func TestContainerWhoseNetworkIsGone(t *testing.T) {
	r := newRunRig(t)
	d := r.useStopDocker()
	d.netless = "c1"
	r.apply("create", stopPlan("a"))
	rec := r.mustRun("a")
	if s := rec.Snapshots; len(s) != 1 || s[0].State != RunPartial || !strings.Contains(s[0].Cause, "keeps trying: container c1: ") || strings.Contains(s[0].Cause, "no longer exists") {
		t.Errorf("record %+v, want partial for container c1, which did not start", rec)
	}
	if st, ok := r.stopFile("a.stopped"); !ok || !slices.Equal(st.Containers, []string{"c1"}) {
		t.Errorf("the stop-state file is %+v (%t), want c1 kept in it", st, ok)
	}
	d.netless = ""
	if err := Finish(t.Context(), r.deps, "a"); err != nil || !d.runs("c1") || len(r.stopFiles()) != 0 || len(r.lockRows()) != 0 {
		t.Errorf("once the network is back: %v; c1 runs: %t, files %q, lock rows %q", err, d.runs("c1"), r.stopFiles(), r.lockRows())
	}
}

// Docker does not answer for a container it has lost hold of. That neither
// holds a run nor keeps down what it stopped.
func TestContainerDockerIsStuckOn(t *testing.T) {
	t.Run("before the stops", func(t *testing.T) {
		shorten(t, &lookLimit, 100*time.Millisecond)
		r := newRunRig(t)
		d := r.useStopDocker()
		d.create(dockerContainer("other", "web"), true)
		d.stuck = "other"
		r.apply("create", stopPlan("a", "/srv"))
		rec := r.mustRun("a")
		if s := rec.Snapshots; rec.State != RunPartial || len(s) != 2 || s[0].State != RunSucceeded || s[1].State != RunFailed || s[1].ErrorCode != string(errcode.DeadlineExceeded) {
			t.Errorf("record %+v, want the path read and the volume failed with %s", rec, errcode.DeadlineExceeded)
		}
		if got, rows := d.take(), r.lockRows(); !slices.Equal(got, []string{"restic darkpanel,plan:a,run,kind:files"}) || len(rows) != 0 {
			t.Errorf("events %q and lock rows %q, want no container stopped and no row", got, rows)
		}
	})
	t.Run("while the volume was read", func(t *testing.T) {
		shorten(t, &lookLimit, 2*time.Second) // enough for the first look on a busy machine
		r := newRunRig(t)
		d := r.useStopDocker()
		r.apply("create", stopPlan("a"))
		r.pipe.backup = func(cmd core.Cmd, stdout io.Writer) error {
			d.mu.Lock()
			d.stuck = "c3"
			d.mu.Unlock()
			return summaryOK(cmd, stdout)
		}
		rec := r.mustRun("a")
		if s := rec.Snapshots; len(s) != 1 || s[0].State != RunPartial || !strings.Contains(s[0].Cause, "Docker did not say which containers ran meanwhile") {
			t.Errorf("record %+v, want the volume partial", rec)
		}
		if !d.runs("c1") || !d.runs("c2") {
			t.Errorf("c1 runs: %t, c2 runs: %t; want both started again", d.runs("c1"), d.runs("c2"))
		}
	})
	t.Run("at the plan of a plan", func(t *testing.T) {
		shorten(t, &planLookLimit, 100*time.Millisecond)
		r := newPlansOnDocker(t)
		r.docker.create(dockerContainer("other", "web"), true)
		r.docker.stuck = "other"
		pv, err := r.planAs(agentAdmin, "create", stopPlan("a"))
		if err != nil {
			t.Fatal(err)
		}
		if want := "Docker did not say which containers a run would stop while it reads volume pgdata"; !strings.Contains(planText(pv), want) {
			t.Errorf("the plan does not say %q:%s", want, planText(pv))
		}
	})
}

// A restore looks at the containers right before it replaces the volume's
// files and once it has, and never completes over one that may have written.
func TestRestoreWhileSomebodyMeddles(t *testing.T) {
	in := RestoreInplaceInput{Repo: "D1", Snapshot: snapID(0), Kind: "volume"}
	for name, m := range meddling {
		for _, during := range []string{"the pre-restore snapshot", "the restore"} {
			t.Run(name+" during "+during, func(t *testing.T) {
				r := newInplaceRig(t)
				r.volumeSnapshot(pgdataPath)
				before := during == "the pre-restore snapshot"
				r.fake.backup = func(cmd core.Cmd, stdout io.Writer) error {
					if before {
						m.does(r.docker)
					}
					return preRestoreSummary(cmd, stdout)
				}
				r.fake.restore = func(core.Cmd) error {
					if !before {
						m.does(r.docker)
					}
					return nil
				}
				cv, err := r.act("inplace", in)
				says := fmt.Sprint(err)
				switch {
				case m.says == "":
					if cv.State != core.StateCompleted || err != nil {
						t.Errorf("the restore ends %s, %v; want it completed", cv.State, err)
					}
				case cv.State != core.StateFailed || !strings.Contains(says, m.says):
					t.Errorf("the restore ends %s, %v; want it failed and %q", cv.State, err, m.says)
				case before && !strings.Contains(m.says, "no longer exists"):
					if len(r.fake.ran("restore")) != 0 || !strings.Contains(says, "volume pgdata was not restored") {
						t.Errorf("restic restored %d times and the restore says %q; want nothing replaced", len(r.fake.ran("restore")), says)
					}
				case !strings.Contains(says, preRestoreID):
					t.Errorf("the restore says %q, want it to name snapshot %s", says, preRestoreID)
				}
				if !r.docker.runs("c1") || !r.docker.gone["c2"] && !r.docker.runs("c2") || len(r.stopFiles()) != 0 {
					t.Errorf("c1 runs: %t, c2 runs: %t, stop-state files %q; want both started again", r.docker.runs("c1"), r.docker.runs("c2"), r.stopFiles())
				}
			})
		}
	}
}

// While a run or a restore works on a volume, Darkpanel's own actions on its
// containers, on what went down with them and on the volume are refused.
func TestHeld(t *testing.T) {
	says := func(container string, volumes ...string) string {
		err := Held(t.Context(), container, volumes...)
		if err != nil && errcode.From(err).Code != errcode.BackupsBusy {
			t.Errorf("%v, want the code %s", err, errcode.BackupsBusy)
		}
		if err == nil {
			return ""
		}
		if by := errcode.From(err).Detail; errors.Is(err, ErrRestoring) != strings.HasPrefix(by, "the restore") {
			t.Errorf("%q is marked as a restore: %v", by, errors.Is(err, ErrRestoring))
		}
		return errcode.From(err).Detail
	}
	check := func(t *testing.T, by string) {
		t.Helper()
		want := ""
		if by != "" {
			want = by + " keeps the containers of volume pgdata stopped until it ends"
		}
		for what, got := range map[string]string{
			"a container it stopped":     says("c1", "logs", "pgdata"),
			"one that went down as well": says("net"),
			"one that did not run":       says("c3", "pgdata"),
			"the volume":                 says("", "pgdata"),
		} {
			if got != want {
				t.Errorf("%s: %q, want %q", what, got, want)
			}
		}
		if got := says("c5", "cache") + says("", "cache"); got != "" {
			t.Errorf("a container and a volume it does not touch: %q", got)
		}
	}
	setup := func(t *testing.T) *inplaceRig {
		r := newInplaceRig(t)
		r.deps.Lock = HostLock
		r.volumeSnapshot(pgdataPath)
		r.docker.has(append(r.docker.containers, sharing(dockerContainer("net", ""), "network:c1"))...)
		r.apply("create", stopPlan("a"))
		return r
	}
	restic := func(r *inplaceRig, during func()) {
		r.pipe.backup = func(cmd core.Cmd, stdout io.Writer) error { during(); return summaryOK(cmd, stdout) }
		r.fake.restore = func(core.Cmd) error { during(); return nil }
	}

	t.Run("a run", func(t *testing.T) {
		r := setup(t)
		restic(r, func() { check(t, "the run of backup plan a") })
		if rec := r.mustRun("a"); rec.State != RunSucceeded {
			t.Errorf("record %+v", rec)
		}
		check(t, "")
	})
	t.Run("a run that stops none", func(t *testing.T) {
		r := setup(t)
		r.docker.has(dockerContainer("c3", "shop", "pgdata"))
		restic(r, func() {
			if want := "the run of backup plan a keeps the containers of volume pgdata stopped until it ends"; says("c3", "pgdata") != want || says("", "pgdata") != want {
				t.Errorf("container c3: %q, the volume: %q; want %q", says("c3", "pgdata"), says("", "pgdata"), want)
			}
		})
		r.mustRun("a")
		if files := r.stopFiles(); len(files) != 0 {
			t.Errorf("stop-state files %q left behind", files)
		}
	})
	t.Run("a restore", func(t *testing.T) {
		r := setup(t)
		restic(r, func() {
			files := r.stopFiles()
			if len(files) != 1 {
				t.Fatalf("stop-state files %q", files)
			}
			check(t, "the restore of change "+strings.TrimSuffix(strings.TrimPrefix(files[0], "restore-"), ".restore-stopped"))
		})
		r.restored(RestoreInplaceInput{Repo: "D1", Snapshot: snapID(0), Kind: "volume"})
		check(t, "")
	})
	t.Run("one that was killed", func(t *testing.T) {
		r := setup(t)
		r.putStopFile("a.stopped", `{"unit":"darkpanel-backup-a.service","volume":"pgdata","containers":["c1","net"]}`)
		check(t, "")
	})
	// They stay listed for the agent, which must not keep a person from
	// starting or removing them while other plans run.
	t.Run("containers that did not start again", func(t *testing.T) {
		r := setup(t)
		r.docker.failStart["c1"] = true
		r.mustRun("a")
		if files := r.stopFiles(); len(files) != 1 {
			t.Fatalf("stop-state files %q, want the run's", files)
		}
		release, err := HostLock(t.Context(), 0)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		check(t, "")
	})
}

// A volume that Compose made belongs to its project, whose actions remove it:
// a run and a restore hold that key as well, with or without a container.
func TestVolumeOfAProject(t *testing.T) {
	for name, containers := range map[string][]dockerapi.ContainerJSON{
		"no container uses it":       {},
		"another project's does":     {dockerContainer("c4", "blog", "pgdata")},
		"one that does not run does": {dockerContainer("c3", "shop", "pgdata")},
	} {
		t.Run(name, func(t *testing.T) {
			r := newInplaceRig(t)
			r.volumeSnapshot(pgdataPath)
			r.docker.volumes["pgdata"] = `{"Name":"pgdata","Driver":"local","Mountpoint":"` + pgdataPath + `","Labels":{"com.docker.compose.project":"data"}}`
			r.docker.has(containers...)
			r.apply("create", stopPlan("a"))
			held := func(by string) {
				t.Helper()
				if rows := r.lockRows(); !slices.ContainsFunc(rows, func(row string) bool { return strings.HasPrefix(row, "compose:data "+by) }) {
					t.Errorf("lock rows %q while restic works, want compose:data held", rows)
				}
			}
			r.pipe.backup = func(cmd core.Cmd, stdout io.Writer) error { held("backup-run:a"); return summaryOK(cmd, stdout) }
			r.fake.restore = func(core.Cmd) error { held(""); return nil }
			if rec := r.mustRun("a"); rec.State != RunSucceeded || len(r.lockRows()) != 0 {
				t.Errorf("record %+v, lock rows %q", rec, r.lockRows())
			}
			r.restored(RestoreInplaceInput{Repo: "D1", Snapshot: snapID(0), Kind: "volume"})
		})
	}
}

// binding is container id with the host directory source mounted.
func binding(id, source string, writable bool) dockerapi.ContainerJSON {
	c := dockerContainer(id, "")
	c.Mounts = []dockerapi.MountPoint{{Type: "bind", Source: source, RW: writable}}
	return c
}

// A restore of files stops no container, and one of a volume only those that
// mount it: the plan names the others that can write to what is overwritten.
func TestRestoreNamesTheContainersThatGoOn(t *testing.T) {
	const goOn = " can write there and go on during the restore: "
	files := func(paths ...string) RestoreInplaceInput {
		return RestoreInplaceInput{Repo: "D1", Snapshot: snapID(0), Kind: "files", Paths: paths}
	}
	rig := func(t *testing.T, containers ...dockerapi.ContainerJSON) *inplaceRig {
		r := newInplaceRig(t)
		r.fake.snap["paths"] = []string{"/srv/a"}
		r.docker.has(containers...)
		r.links["/link"] = "/srv/a"
		return r
	}
	plan := func(t *testing.T, r *inplaceRig, in RestoreInplaceInput) string {
		t.Helper()
		pv, err := r.planRestore("inplace", in)
		if err != nil {
			t.Fatal(err)
		}
		return planText(pv)
	}
	for name, tt := range map[string]struct {
		in         RestoreInplaceInput
		containers []dockerapi.ContainerJSON
		names      string
	}{
		"at, below and above the path": {files(), []dockerapi.ContainerJSON{
			binding("db", "/srv/a", true), binding("web", "/srv/a/web/html", true), binding("agent", "/", true), binding("all", "/srv", true),
		}, "db, web, agent, all"},
		"at a chosen path": {files("/srv/a/one"), []dockerapi.ContainerJSON{binding("db", "/srv/a/one", true), binding("web", "/srv/a/two", true)}, "db"},
		"beside the path":  {files(), []dockerapi.ContainerJSON{binding("web", "/srv/ab", true), binding("etc", "/etc", true)}, ""},
		"that only read":   {files(), []dockerapi.ContainerJSON{binding("web", "/srv/a", false)}, ""},
		"that do not run":  {files(), []dockerapi.ContainerJSON{binding("c3", "/srv/a", true)}, ""},
		"through a link":   {files(), []dockerapi.ContainerJSON{binding("db", "/link/data", true)}, "db"},
		"with a volume that binds the path": {files(), []dockerapi.ContainerJSON{
			dockerContainer("db", "", "bound"), dockerContainer("other", "", "cache")}, "db"},
	} {
		t.Run(name, func(t *testing.T) {
			r := rig(t, tt.containers...)
			r.docker.volumes["bound"] = `{"Name":"bound","Driver":"local","Mountpoint":"/var/lib/docker/volumes/bound/_data","Options":{"type":"none","o":"bind","device":"/srv/a/bound"}}`
			text := plan(t, r, tt.in)
			if tt.names == "" {
				if strings.Contains(text, goOn) {
					t.Errorf("the plan names containers:%s", text)
				}
			} else if !strings.Contains(text, goOn+tt.names+";") {
				t.Errorf("the plan does not name %q:%s", tt.names, text)
			}
		})
	}

	t.Run("a paused one", func(t *testing.T) {
		r := rig(t, binding("db", "/srv/a", true))
		r.docker.paused["db"] = true
		if text := plan(t, r, files()); !strings.Contains(text, goOn+"db;") {
			t.Errorf("the plan does not name it:%s", text)
		}
	})
	t.Run("one that started since the plan", func(t *testing.T) {
		r := rig(t)
		pv, err := r.planRestore("inplace", files())
		if err != nil {
			t.Fatal(err)
		}
		r.docker.has(binding("db", "/srv/a", true))
		if _, err := r.eng.Apply(t.Context(), agentAdmin, pv.PlanID, core.ApplyOptions{Confirmation: pv.Confirmation}); errcode.From(err).Code != errcode.PlanStateChanged {
			t.Errorf("the apply: %v, want %s", err, errcode.PlanStateChanged)
		}
	})
	t.Run("Docker does not answer", func(t *testing.T) {
		r := rig(t, binding("db", "/srv/a", true))
		r.docker.silent = true
		if text := plan(t, r, files()); !strings.Contains(text, "Docker did not say which running containers can write there") {
			t.Errorf("the plan does not say so:%s", text)
		}
		r.restored(files())
	})
	t.Run("a host without Docker", func(t *testing.T) {
		r := rig(t)
		newDocker = func() *dockerapi.Client { return dockerapi.New("/nonexistent/docker.sock") }
		if text := plan(t, r, files()); strings.Contains(text, "Docker") {
			t.Errorf("the plan speaks of Docker:%s", text)
		}
		r.restored(files())
	})
	t.Run("a volume", func(t *testing.T) {
		r := rig(t, dockerContainer("c1", "shop", "pgdata"), binding("agent", "/var/lib/docker/volumes", true), binding("reader", "/var/lib/docker", false))
		r.volumeSnapshot(pgdataPath)
		in := RestoreInplaceInput{Repo: "D1", Snapshot: snapID(0), Kind: "volume"}
		if text := plan(t, r, in); !strings.Contains(text, goOn+"agent;") {
			t.Errorf("the plan does not name the one that is not stopped:%s", text)
		}
		r.restored(in)
		if got := r.docker.take(); !slices.Equal(got, []string{"stop c1 t=60", "restic backup", "restic restore", "start c1"}) {
			t.Errorf("events %q, want only c1 stopped", got)
		}
	})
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
	says := func(verb string, in any) core.PlanView {
		t.Helper()
		pv, err := r.planAs(agentAdmin, verb, in)
		if err != nil {
			t.Fatal(err)
		}
		text := planText(pv)
		if want := "a run now would stop these running containers while it reads volume pgdata, then start them again: c1, c2, net (uses the network of c1)"; !strings.Contains(text, want) {
			t.Errorf("the plan to %s does not say %q:%s", verb, want, text)
		}
		for line := range strings.Lines(text) {
			if strings.Contains(line, "would stop") && (strings.Contains(line, "cache") || strings.Contains(line, "appdata")) {
				t.Errorf("the plan to %s names a volume whose containers no run stops: %s", verb, line)
			}
		}
		return pv
	}
	created, containers := says("create", in), r.docker.containers
	r.docker.has()
	if cv, err := r.engine.Apply(t.Context(), agentAdmin, created.PlanID, core.ApplyOptions{Confirmation: created.Confirmation}); err != nil || cv.State != core.StateCompleted {
		t.Errorf("the plan's apply once the containers were gone: %s, %v", cv.State, err)
	}
	r.docker.has(containers...)
	says("run", SlugInput{Slug: "a"})

	delete(rigVolumes, "cache")
	if pv, err := r.planAs(agentAdmin, "run", SlugInput{Slug: "a"}); err != nil || !strings.Contains(planText(pv), "there is no Docker volume cache now, and a run fails for it") {
		t.Errorf("the plan does not say that the volume is gone (%v):%s", err, planText(pv))
	}

	r.m.d.users = func(context.Context, string) (volumeUse, error) { return volumeUse{}, errors.New("no answer") }
	r.engine = r.newEngine()
	pv, err := r.planAs(agentAdmin, "create", stopPlan("b"))
	if err != nil {
		t.Fatal(err)
	}
	if want := "Docker did not say which containers a run would stop while it reads volume pgdata"; !strings.Contains(planText(pv), want) {
		t.Errorf("the plan does not say %q:%s", want, planText(pv))
	}
}

// A backup plan names the running containers that write to its paths, as a
// database does in a directory of the host.
func TestPlanNamesTheContainersThatWriteToPaths(t *testing.T) {
	const line = "running containers can write to the paths while a run reads them: "
	r := newPlansOnDocker(t)
	r.m.d.writers = pathWriters
	r.engine = r.newEngine()
	text := func(verb string, in any) string {
		t.Helper()
		pv, err := r.planAs(agentAdmin, verb, in)
		if err != nil {
			t.Fatal(err)
		}
		return planText(pv)
	}
	in := validPlan("a")
	in.Sources = Sources{Paths: []string{"/srv/app"}}
	r.docker.has(binding("web", "/srv/app/html", false), binding("other", "/srv/apple", true))
	if got := text("create", in); strings.Contains(got, line) {
		t.Errorf("the plan names a container that writes nothing there:%s", got)
	}
	r.apply("create", in)
	r.docker.has(binding("db", "/srv/app/data", true), binding("web", "/srv/app/html", false))
	in.Excludes = []string{"*.tmp"}
	for verb, in := range map[string]any{"update": PlanUpdateInput{Slug: "a", Excludes: &in.Excludes}, "run": SlugInput{Slug: "a"}} {
		if got := text(verb, in); !strings.Contains(got, line+"db;") {
			t.Errorf("the plan to %s does not name the database:%s", verb, got)
		}
	}
	r.docker.silent = true
	if got := text("run", SlugInput{Slug: "a"}); !strings.Contains(got, "Docker did not say which running containers can write to the paths") {
		t.Errorf("the plan does not say that Docker is silent:%s", got)
	}
	newDocker = func() *dockerapi.Client { return dockerapi.New("/nonexistent/docker.sock") }
	if got := text("run", SlugInput{Slug: "a"}); strings.Contains(got, "Docker") {
		t.Errorf("the plan speaks of a Docker that is not there:%s", got)
	}
}

// A volume without the stop setting is read while its containers write to it, as
// a path is, and a plan says so.
func TestPlanNamesTheContainersThatWriteToVolumes(t *testing.T) {
	const line, advice = "running containers can write to volume ", "turn on Stop containers while reading"
	r := newPlansOnDocker(t)
	r.m.d.writers = pathWriters
	r.engine = r.newEngine()
	for _, v := range []string{"cache", "idle"} {
		rigVolumes[v] = true
		defer delete(rigVolumes, v)
	}
	text := func(verb string, in any) string {
		t.Helper()
		pv, err := r.planAs(agentAdmin, verb, in)
		if err != nil {
			t.Fatal(err)
		}
		return planText(pv)
	}
	in := validPlan("a")
	in.Sources = Sources{Volumes: []VolumeSource{{Name: "pgdata"}, {Name: "cache", StopContainers: true}, {Name: "idle"}}}
	readonly := dockerContainer("report", "shop", "pgdata")
	readonly.Mounts[0].RW = false
	r.docker.has(dockerContainer("web", "shop", "cache"), readonly)
	if got := text("create", in); strings.Contains(got, line) || strings.Contains(got, advice) {
		t.Errorf("the plan names a container that writes to no volume read meanwhile:%s", got)
	}
	r.apply("create", in)
	r.docker.has(dockerContainer("db", "shop", "pgdata"), binding("agent", "/var/lib/docker/volumes/pgdata", true), dockerContainer("web", "shop", "cache"), readonly)
	in.Excludes = []string{"*.tmp"}
	for verb, in := range map[string]any{"update": PlanUpdateInput{Slug: "a", Excludes: &in.Excludes}, "run": SlugInput{Slug: "a"}} {
		got := text(verb, in)
		if !strings.Contains(got, line+"pgdata while a run reads it: db, agent\n") || strings.Count(got, line) != 1 || strings.Count(got, advice) != 1 {
			t.Errorf("the plan to %s does not name the containers of pgdata alone:%s", verb, got)
		}
	}
	r.docker.silent = true
	if got := text("run", SlugInput{Slug: "a"}); !strings.Contains(got, "Docker did not say which running containers can write to volume pgdata") {
		t.Errorf("the plan does not say that Docker is silent:%s", got)
	}
}

// A connection would start a Docker that somebody has stopped, for a quiet copy
// of its files perhaps, so a plan leaves it alone.
func TestPlanLeavesAStoppedDockerAlone(t *testing.T) {
	r := newPlansOnDocker(t)
	asked := false
	r.m.d.writers = func(context.Context, []string) ([]container, error) { asked = true; return nil, nil }
	r.m.d.users = func(context.Context, string) (volumeUse, error) { asked = true; return volumeUse{}, nil }
	r.engine = r.newEngine()
	in, volume := validPlan("a"), stopPlan("b", "/srv/app")
	in.Sources = Sources{Paths: []string{"/srv/app"}}
	r.apply("create", in)
	r.apply("create", volume)
	if !asked {
		t.Fatal("no plan asked a Docker that runs")
	}
	asked, r.units.noDocker = false, true
	for slug, says := range map[string]bool{"a": false, "b": true} {
		pv, err := r.planAs(agentAdmin, "run", SlugInput{Slug: slug})
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(planText(pv), "Docker is stopped, and a run starts it"); got != says || asked {
			t.Errorf("%s: says that the run starts Docker: %t, want %t; asked Docker: %t:%s", slug, got, says, asked, planText(pv))
		}
	}
	if lines, ids := goingOn(t.Context(), core.Env{Units: r.units}, nil, []string{"/srv/app"}, nil); lines != nil || ids != nil {
		t.Errorf("a restore's plan names %v, %v", lines, ids)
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

// Whoever may start a plan reads its lines, so they have none of Docker's words.
func TestPlansKeepDockersWordsOut(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"message":"run --password hunter2"}`)
	})
	docker := dockerapi.New(serveDocker(t, mux))
	m := module{d: deps{
		writers: func(ctx context.Context, paths []string) ([]container, error) {
			return writers(ctx, docker, paths, nil)
		},
		users: func(ctx context.Context, name string) (volumeUse, error) { return usersOf(ctx, docker, name) },
		volume: func(ctx context.Context, name string) (place, bool, error) {
			_, err := docker.InspectVolume(ctx, name)
			return place{}, false, err
		},
	}}
	env := core.Env{Units: &stateUnits{}}
	lines := m.containerLines(t.Context(), env, Sources{Paths: []string{"/srv"}, Volumes: []VolumeSource{{Name: "pgdata", StopContainers: true}, {Name: "cache"}}})
	more, _ := goingOn(t.Context(), env, docker, []string{"/srv"}, nil)
	if lines = append(lines, more...); len(lines) != 4 {
		t.Errorf("the lines are %+v, want four", lines)
	}
	for _, l := range lines {
		if strings.Contains(l.Text, "hunter2") || !strings.Contains(l.Text, "did not say which") || !strings.Contains(l.Text, "the agent's log on the host says why") {
			t.Errorf("a plan says %q", l.Text)
		}
	}
}
