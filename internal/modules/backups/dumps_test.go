package backups

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/databases"
)

// resticRepo is a repository behind a run rig's pipeFake: restic backup
// adds a snapshot, snapshots lists them by tag, and forget removes the ids
// it is given or applies --keep-last to each group of equal tags.
type resticRepo struct {
	r     *runRig
	taken int
	snaps []resticSnapshot
}

func (r *runRig) useRepository() *resticRepo {
	repo := &resticRepo{r: r}
	r.pipe.backup = func(cmd core.Cmd, stdout io.Writer) error {
		repo.taken++
		id := snapshotN(repo.taken)
		repo.add(id, r.clock.Now(), "/"+values(cmd.Args, "--stdin-filename")[0], strings.Split(values(cmd.Args, "--tag")[0], ",")...)
		_, err := fmt.Fprintf(stdout, `{"message_type":"summary","total_files_processed":1,"data_added":512,"snapshot_id":%q}`+"\n", id)
		return err
	}
	r.pipe.list = func(cmd core.Cmd) (string, error) {
		held := []resticSnapshot{}
		for _, s := range repo.snaps {
			if repo.tagged(s, values(cmd.Args, "--tag")[0]) {
				held = append(held, s)
			}
		}
		out, err := json.Marshal(held)
		return string(out), err
	}
	r.pipe.run = func(cmd core.Cmd) (core.CmdResult, error) {
		switch cmd.Args[0] {
		case "stats":
			return core.CmdResult{Stdout: []byte(`{"total_size":1}`)}, nil
		case "forget":
		default:
			return core.CmdResult{}, nil
		}
		ids := operands(cmd.Args)
		if len(ids) == 0 {
			ids = repo.beyondLast(cmd.Args)
		}
		repo.snaps = slices.DeleteFunc(repo.snaps, func(s resticSnapshot) bool { return slices.Contains(ids, s.ID) })
		return core.CmdResult{}, nil
	}
	return repo
}

func (p *resticRepo) add(id string, at time.Time, file string, tags ...string) {
	p.snaps = append(p.snaps, resticSnapshot{ID: id, Time: at, Paths: []string{file}, Tags: tags})
}

func (p *resticRepo) tagged(s resticSnapshot, tags string) bool {
	return !slices.ContainsFunc(strings.Split(tags, ","), func(t string) bool { return !slices.Contains(s.Tags, t) })
}

func (p *resticRepo) beyondLast(args []string) []string {
	keep, err := strconv.Atoi(values(args, "--keep-last")[0])
	if err != nil {
		p.r.t.Fatal(err)
	}
	groups := map[string][]resticSnapshot{}
	for _, s := range p.snaps {
		if p.tagged(s, values(args, "--tag")[0]) {
			key := strings.Join(s.Tags, ",")
			groups[key] = append(groups[key], s)
		}
	}
	var out []string
	for _, g := range groups {
		slices.SortFunc(g, func(a, b resticSnapshot) int { return b.Time.Compare(a.Time) })
		for _, s := range g[min(keep, len(g)):] {
			out = append(out, s.ID)
		}
	}
	return out
}

func (p *resticRepo) holds(id string) bool {
	return slices.ContainsFunc(p.snaps, func(s resticSnapshot) bool { return s.ID == id })
}

// offers is every snapshot backups.snapshot.list offers of the rig's
// repository, by id.
func (r *runRig) offers() map[string]Snapshot {
	r.t.Helper()
	env := r.env(viewer)
	env.Exec, env.Tools = r.pipe, r.tools
	out := map[string]Snapshot{}
	for cursor := ""; ; {
		page, err := snapshotList{}.Read(context.Background(), env, SnapshotListInput{Repo: "D1", Cursor: cursor})
		if err != nil {
			r.t.Fatal(err)
		}
		for _, s := range page.Snapshots {
			out[s.ID] = s
		}
		if cursor = page.Cursor; cursor == "" {
			return out
		}
	}
}

// attachedAt sets when the host attached repository D1.
func (r *runRig) attachedAt(at time.Time) {
	r.t.Helper()
	r.exec(`UPDATE backups_repos SET created_at = ? WHERE destination_id = 'D1'`, at.Format(timeFormat))
}

// dumpRows are the snapshots backups_dumps names, in order.
func (r *runRig) dumpRows() []string {
	r.t.Helper()
	recs, err := recorded(context.Background(), r.db.Read())
	if err != nil {
		r.t.Fatal(err)
	}
	return slices.Sorted(maps.Keys(recs.complete))
}

func lastPlan(slug string, last int, instances ...string) PlanInput {
	in := instancePlan(slug, instances...)
	in.Retention = &Retention{Last: last}
	return in
}

func TestFirstDumpOfferedAfter201Runs(t *testing.T) {
	r := newRunRig(t)
	d := r.useDumps("pg1", databases.EnginePostgres)
	d.names["darkpanel-db-pg1"] = []string{"shop"}
	repo := r.useRepository()
	r.apply("create", lastPlan("a", 500, "pg1"))
	for range 202 {
		r.clock.Advance(time.Hour)
		if rec := r.mustRun("a"); rec.State != RunSucceeded {
			t.Fatalf("record %+v, want succeeded", rec)
		}
	}
	if runs := r.runs("a"); len(runs) != keepRuns {
		t.Fatalf("%d run records, want the first two trimmed to %d", len(runs), keepRuns)
	}
	offers := r.offers()
	for n, source := range map[int]string{1: "pg1/shop", 2: "pg1 globals"} {
		id := snapshotN(n)
		if !repo.holds(id) {
			t.Fatalf("the repository lost snapshot %d, which its keep rules keep", n)
		}
		if s, ok := offers[id]; !ok || s.Source != source {
			t.Errorf("the first run's dump %d is %+v, offered %v; want %s offered", n, s, ok, source)
		}
	}
}

// A dump cut short by a run that was killed is never offered, and gives its
// place in the keep rules to the good dump before it.
func TestCutDumpTakesNoKeepSlot(t *testing.T) {
	r := newRunRig(t)
	d := r.useDumps("pg1", databases.EnginePostgres)
	d.names["darkpanel-db-pg1"] = []string{"shop"}
	repo := r.useRepository()
	r.apply("create", lastPlan("a", 1, "pg1"))
	r.clock.Advance(time.Hour)
	r.mustRun("a")
	good, cut := snapshotN(1), snapshotN(900)
	r.clock.Advance(time.Hour)
	repo.add(cut, r.clock.Now(), "/pg1/shop.pgdump", "darkpanel", "plan:a", "kind:db", "instance:pg1", "db:shop")
	if offers := r.offers(); offers[good].ID != good || offers[cut].ID != "" {
		t.Fatalf("offered %+v, want the good dump and not the cut one", offers)
	}
	r.clock.Advance(time.Hour)
	d.fail["shop"] = 1
	if rec := r.mustRun("a"); rec.State != RunPartial {
		t.Fatalf("record %+v, want partial for the dump that failed", rec)
	}
	if repo.holds(cut) || !repo.holds(good) {
		t.Errorf("cut dump held %v, good dump held %v; want only the good one", repo.holds(cut), repo.holds(good))
	}
	if offers := r.offers(); offers[good].ID != good || offers[good].Unconfirmed {
		t.Errorf("offered %+v, want the good dump, confirmed", offers)
	}
}

func TestDumpRowsFollowTheRepository(t *testing.T) {
	r := newRunRig(t)
	d := r.useDumps("pg1", databases.EnginePostgres)
	d.names["darkpanel-db-pg1"] = []string{"shop"}
	repo := r.useRepository()
	r.apply("create", lastPlan("a", 1, "pg1"))
	r.exec(`INSERT INTO backups_dumps (snapshot, repo) VALUES (?, 'D2')`, snapshotN(800))
	run := func(want ...int) {
		t.Helper()
		r.clock.Advance(time.Hour)
		r.mustRun("a")
		ids := make([]string, len(want))
		for i, n := range want {
			ids[i] = snapshotN(n)
		}
		if got := r.dumpRows(); !slices.Equal(got, ids) {
			t.Errorf("recorded dumps %q, want %q", got, ids)
		}
	}
	run(1, 2, 800)
	// The keep rules forget 1 and 2; another repository's row stays.
	run(3, 4, 800)

	// A listing that fails tells nothing of what the repository holds.
	list := r.pipe.list
	r.pipe.list = func(cmd core.Cmd) (string, error) {
		if values(cmd.Args, "--tag")[0] == "darkpanel" {
			return "", errors.New("restic exited 1")
		}
		return list(cmd)
	}
	run(3, 4, 5, 6, 800)
	r.pipe.list = list
	run(7, 8, 800)

	// Forgetting the repository and attaching it again loses no dump.
	r.exec(`DELETE FROM backups_runs`)
	r.clock.Advance(time.Hour)
	r.attachedAt(r.clock.Now())
	if s := r.offers()[snapshotN(7)]; s.ID == "" || s.Unconfirmed {
		t.Errorf("after attaching again dump 7 is %+v, want it confirmed", s)
	}
	if !repo.holds(snapshotN(7)) {
		t.Error("the repository lost dump 7")
	}
}

// An edit can move a plan to a repository attached after the plan was
// created, which holds an earlier enrolment's dumps of the same plan name.
func TestForgetLeavesEarlierEnrolmentDumps(t *testing.T) {
	r := newRunRig(t)
	d := r.useDumps("pg1", databases.EnginePostgres)
	d.names["darkpanel-db-pg1"] = []string{"shop"}
	repo := r.useRepository()
	r.apply("create", lastPlan("a", 10, "pg1"))
	old, cut := snapshotN(900), snapshotN(901)
	tags := []string{"darkpanel", "plan:a", "kind:db", "instance:pg1", "db:shop"}
	repo.add(old, agentT0.Add(time.Hour), "/pg1/shop.pgdump", tags...)
	r.attachedAt(agentT0.Add(2 * time.Hour))
	repo.add(cut, agentT0.Add(3*time.Hour), "/pg1/shop.pgdump", tags...)
	r.clock.Advance(4 * time.Hour)
	r.mustRun("a")
	if !repo.holds(old) || repo.holds(cut) {
		t.Errorf("the earlier enrolment's dump held %v, the cut one of this enrolment held %v; want only the first", repo.holds(old), repo.holds(cut))
	}
	if s := r.offers()[old]; s.Source != "pg1/shop" || !s.Unconfirmed {
		t.Errorf("the earlier enrolment's dump is %+v, want it offered unconfirmed", s)
	}
}

// A rebuilt host has no record of the dumps its repository holds: they are
// offered unconfirmed and never restored over what an instance has.
func TestUnconfirmedDumps(t *testing.T) {
	id := snapID(0)
	for _, c := range engineCases {
		t.Run(c.instance, func(t *testing.T) {
			rig := func(t *testing.T, db string, names ...string) *dbRig {
				r := newDBRig(t)
				file := "/" + c.instance + "/globals.sql"
				if db != "" {
					file = "/" + c.instance + "/" + db + "." + c.ext
				}
				r.dumpSnapshot(c.instance, db, file, false)
				r.inst.names[c.container] = names
				return r
			}
			refused := func(t *testing.T, r *dbRig, in RestoreInplaceInput, field, says string) {
				t.Helper()
				in.Repo, in.Snapshot = "D1", id
				_, err := r.planRestore("inplace", in)
				e := errcode.From(err)
				if err == nil || e.Code != errcode.InvalidInput || len(e.Fields) != 1 || e.Fields[0].Path != field || !strings.Contains(e.Detail+e.Fields[0].Message, says) {
					t.Errorf("plan of %+v: %v, want invalid_input at %s that says %q", in, err, field, says)
				}
				if got := append(r.changing(), r.programs()...); len(got) != 0 {
					t.Errorf("the refused plan ran %q", got)
				}
			}

			t.Run("over a database", func(t *testing.T) {
				r := rig(t, "shop", "other", "shop")
				refused(t, r, RestoreInplaceInput{Kind: "database"}, "/newName", "nothing here records that it finished")
				refused(t, r, RestoreInplaceInput{Kind: "database", NewName: "shop"}, "/newName", "already has")
				refused(t, r, RestoreInplaceInput{Kind: "database", NewName: "other"}, "/newName", "already has")
			})
			t.Run("without a name for a database that is gone", func(t *testing.T) {
				refused(t, rig(t, "shop", "other"), RestoreInplaceInput{Kind: "database"}, "/newName", "nothing here records that it finished")
			})
			t.Run("users and grants", func(t *testing.T) {
				r := rig(t, "", "other")
				refused(t, r, RestoreInplaceInput{Kind: "globals"}, "/snapshot", "restore a copy")
				if _, out := r.copied(RestoreCopyInput{Repo: "D1", Snapshot: id}); !strings.HasSuffix(out.Path, "/globals.sql") {
					t.Errorf("the copy is %+v, want the globals file", out)
				}
			})
			t.Run("a copy", func(t *testing.T) {
				r := rig(t, "shop", "shop")
				if _, out := r.copied(RestoreCopyInput{Repo: "D1", Snapshot: id}); !strings.HasSuffix(out.Path, "shop."+c.ext) {
					t.Errorf("the copy is %+v, want the dump file", out)
				}
			})
			for _, name := range []string{"shop", "shop_copy"} {
				t.Run("into "+name+", which the instance lacks", func(t *testing.T) {
					r := rig(t, "shop", "other")
					in := RestoreInplaceInput{Repo: "D1", Snapshot: id, Kind: "database", NewName: name}
					pv, err := r.planRestore("inplace", in)
					if err != nil {
						t.Fatal(err)
					}
					says := func(text string) bool {
						return slices.ContainsFunc(pv.Diff, func(l core.DiffLine) bool { return strings.Contains(l.Text, text) })
					}
					if !says("no record that the dump finished") || says("shop is not touched") != (name != "shop") {
						t.Errorf("the plan %+v does not warn of the dump, or names the wrong database as left alone", pv.Diff)
					}
					_, out := r.restored(in)
					if got, want := r.programs(), []string{"create-database", c.load}; !slices.Equal(got, want) {
						t.Errorf("the instance ran %q, want %q", got, want)
					}
					if !slices.Equal(out.Targets, []string{c.instance + "/" + name}) || out.PreRestoreSnapshot != "" {
						t.Errorf("output %+v, want the new database %s and no pre-restore dump", out, name)
					}
				})
			}
		})
	}
}
