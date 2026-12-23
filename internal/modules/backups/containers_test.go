package backups

import (
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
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

// planText are a plan's lines, each with its sign.
func planText(pv core.PlanView) string {
	var b strings.Builder
	for _, l := range pv.Diff {
		b.WriteString("\n" + l.Op + " " + l.Text)
	}
	return b.String()
}
