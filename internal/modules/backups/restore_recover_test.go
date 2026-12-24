package backups

import (
	"context"
	"errors"
	"io"
	goruntime "runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/modules/databases"
)

// cutOff applies in, whose task dies as soon as at runs the function that it
// is given, and returns the change once its recovery has ended.
func (r *inplaceRig) cutOff(in RestoreInplaceInput, at func(die func())) core.ChangeView {
	r.t.Helper()
	ctx := context.Background()
	pv, err := r.planRestore("inplace", in)
	if err != nil {
		r.t.Fatal(err)
	}
	var died atomic.Bool
	at(func() {
		// The recovery runs in this process too.
		if died.CompareAndSwap(false, true) {
			goruntime.Goexit()
		}
	})
	cv, err := r.eng.Apply(ctx, agentAdmin, pv.PlanID, core.ApplyOptions{Confirmation: pv.Confirmation})
	if err != nil {
		r.t.Fatal(err)
	}
	cv = r.until(cv.ID, ended)
	if !died.Load() || cv.State != core.StateFailed || cv.Error == nil {
		r.t.Fatalf("the task died: %t, and the change ended %s with %+v; want it failed", died.Load(), cv.State, cv.Error)
	}
	return cv
}

func TestRecoverDatabase(t *testing.T) {
	const dies = "the task ended without recording a result"
	const back = "; " + itsWayBack
	views := holding("1259 TABLE public orders app", "1259 TABLE public carts web", "1259 MATERIALIZED VIEW public mv app", "0 MATERIALIZED VIEW DATA public mv app")
	says := func(ends string) func(r *dbRig) {
		return onPG(func(p *pgFake) {
			p.ends = ends
			p.watch = func() (string, []databases.Blocker) { return "77", nil }
		})
	}
	unknown := onPG(func(p *pgFake) { p.ends = "unknown" })
	holds := func(objects int) func(r *dbRig) { return onPG(func(p *pgFake) { p.objects["shop_copy"] = objects }) }
	stays := "; the temporary user LOADER could not be removed: databases: run a statement in darkpanel-db-pg1: connection refused; the next restore into this instance tries again, and the user page shows how to do it by hand"
	for _, tt := range []struct {
		name string
		in   RestoreInplaceInput
		// at is the step at which the task dies, "" for the pre-restore dump,
		// and down whether the instance answers nobody after that.
		at     string
		down   bool
		change []func(r *dbRig)
		says   string
		row    string // the record, after "database pg1/"
	}{
		{"before its record", overShop, "", false, nil, dies + "; nothing was restored", ""},
		{"before the load", overShop, `user LOADER of ["app","web"]`, false, []func(*dbRig){says("committed")},
			"the restore was cut off before its load began: database shop is as it was before" + back, "shop [] " + preRestoreID + " failed"},
		{"before the load as the superuser", asSuperuser(overShop), "public shop", false, []func(*dbRig){onPG(func(p *pgFake) { p.facts.Schemas = p.facts.Schemas[1:] })},
			"the restore was cut off before its load began: database shop is as it was before" + back, "shop [] " + preRestoreID + " failed"},
		{"during the load", overShop, "load shop as LOADER in place", false, []func(*dbRig){says("aborted")},
			"the restore was cut off and its load was rolled back: database shop is as it was before" + back, "shop [] " + preRestoreID + " failed"},
		{"during the load as the superuser", asSuperuser(overShop), "load shop as postgres in place", false, []func(*dbRig){says("aborted")},
			"the restore was cut off and its load was rolled back: database shop is as it was before" + outsideIt + back, "shop [] " + preRestoreID + " failed"},
		{"at the commit", overShop, "load shop as LOADER in place", false, []func(*dbRig){says("committed")},
			"the restore was cut off after the load had ended: database shop holds the whole dump, but its materialized views may be empty" + back, "shop [] " + preRestoreID + " failed"},
		{"while the views are filled", overShop, "views shop", false, []func(*dbRig){views, unknown},
			"the restore was cut off after the load had ended: database shop holds the whole dump, but its materialized views may be empty" + back, "shop [] " + preRestoreID + " failed"},
		{"and nobody knows of the load", overShop, "load shop as LOADER in place", false, []func(*dbRig){unknown},
			"the restore was cut off, and it is not known whether the load ended: database shop is either as it was before or holds the whole dump" + back, "shop [] " + preRestoreID + " failed"},
		{"and the instance is gone", overShop, "load shop as LOADER in place", true, []func(*dbRig){says("aborted")},
			"the restore was cut off, and it is not known whether the load ended: database shop is either as it was before or holds the whole dump" +
				"; " + noRightsBack + ": databases: run a statement in darkpanel-db-pg1: connection refused" + giveAgain + stays + back, "shop [] " + preRestoreID + " failed"},
		{"and PostgreSQL keeps its user", overShop, "load shop as LOADER in place", false, []func(*dbRig){says("aborted"), onPG(func(p *pgFake) {
			p.fails["remove LOADER"] = &failing{-1, `ERROR:  role "x" cannot be dropped because some objects depend on it`}
		})}, "the restore was cut off and its load was rolled back: database shop is as it was before; the temporary user LOADER could not be removed; " +
			"the next restore into this instance tries again, and the user page shows how to do it by hand" + back, "shop [] " + preRestoreID + " failed"},
		{"before the database is made", intoCopy, `create shop_copy of app for ["web"]`, false, nil,
			"the restore was cut off before it made database shop_copy; nothing was restored", "shop_copy []  failed"},
		{"in a new database", intoCopy, "load shop_copy as LOADER", false, []func(*dbRig){holds(3), says("committed")},
			"the restore was cut off: database shop_copy, which it made, holds a part of the dump; drop it before you use that name again", "shop_copy []  failed"},
		{"in a new database that is still empty", intoCopy, "load shop_copy as LOADER", false, []func(*dbRig){holds(0)},
			"the restore was cut off: database shop_copy, which it made, was removed again, because nothing was in it", "shop_copy []  failed"},
		{"while the views of a new database are filled", intoCopy, "views shop_copy", false, []func(*dbRig){views, holds(3)},
			"the restore was cut off after the load had ended: database shop_copy holds the whole dump, but its materialized views may be empty", "shop_copy []  failed"},
		{"in a new database, and the instance is gone", intoCopy, "load shop_copy as LOADER", true, []func(*dbRig){holds(3)},
			"the restore was cut off: database shop_copy, if it made that yet, holds a part of the dump; drop it before you use that name again" + stays, "shop_copy []  failed"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newPGRig(t, append(tt.change, onPG(func(p *pgFake) {
				p.load = func(_ context.Context, c *pgCall) (int, string, error) { return 0, "", c.readErr }
			}))...)
			cv := r.cutOff(tt.in, func(die func()) {
				if tt.at == "" {
					r.fake.backup = func(core.Cmd, io.Writer) error { die(); return nil }
				}
				r.inst.pg.set(func(p *pgFake) {
					p.onDo = func(what string) {
						if unnamed(what) != tt.at {
							return
						}
						if strings.HasPrefix(what, "load ") && tt.in.NewName == "" && r.inst.pg.watch != nil {
							// The transaction is on record by then.
							_ = waitFor(context.Background(), func() bool {
								var xid string
								_ = r.db.Read().QueryRow(`SELECT load_xid FROM backups_restores`).Scan(&xid)
								return xid != ""
							})
						}
						r.inst.pg.set(func(p *pgFake) { p.facts.Left = []string{databases.LoaderName(r.lastChange()), oldLoader} })
						if tt.down {
							r.inst.mu.Lock()
							r.inst.down = errors.New("connection refused")
							r.inst.mu.Unlock()
						}
						die()
					}
				})
			})
			if got := unnamed(cv.Error.Message); got != tt.says {
				t.Errorf("the change says\n%s\nwant\n%s", got, tt.says)
			}
			if want := map[bool]string{false: "database pg1/" + tt.row}[tt.row == ""]; r.row(cv.ID) != want {
				t.Errorf("record %q, want %q", r.row(cv.ID), want)
			}
			if did := r.inst.pg.done(false); tt.row != "" && !tt.down && (!slices.Contains(did, "remove LOADER") || !slices.Contains(did, "remove "+oldLoader)) {
				t.Errorf("the restore did %q, want its user and that of the earlier restore removed", did)
			}
		})
	}
}

// A load that was cut off may be committed all the same. The users get their
// rights back then from the record, but not twice.
func TestRecoverGivesRightsBack(t *testing.T) {
	const load, given = "load shop as LOADER in place", "give back some in shop"
	const asPostgres = "load shop as postgres in place"
	views := holding("1259 TABLE public orders app", "1259 TABLE public carts web", "1259 MATERIALIZED VIEW public mv app", "0 MATERIALIZED VIEW DATA public mv app")
	refused := onPG(func(p *pgFake) { p.fails[given] = &failing{-1, "ERROR:  boom"} })
	// PostgreSQL refuses until the task dies, when heals is set.
	heals := false
	const many = -1
	for _, tt := range []struct {
		name, at, ends string
		change         []func(r *dbRig)
		given          int
		owed           string // what stays on record
		says           string // in the change's text
	}{
		{"committed", load, "committed", nil, 1, "", "the restore was cut off after the load had ended: database shop holds the whole dump, but its materialized views may be empty; " + itsWayBack},
		{"committed, and PostgreSQL refuses", load, "committed", []func(*dbRig){refused}, many, someRights, "; " + noRightsBack + giveAgain + "; " + itsWayBack},
		{"unknown", load, "unknown", nil, 1, "", "holds the whole dump; " + itsWayBack},
		{"rolled back", load, "aborted", nil, 0, "", "its load was rolled back: database shop is as it was before; " + itsWayBack},
		{"rolled back, as the superuser", asPostgres, "aborted", nil, 1, "", "its load was rolled back: database shop is as it was before; statements of the dump ran as the superuser"},
		{"rolled back, as the superuser, and PostgreSQL refuses", asPostgres, "aborted", []func(*dbRig){refused}, many, someRights, "; " + noRightsBack + giveAgain + "; "},
		{"before the load", `user LOADER of ["app","web"]`, "unknown", nil, 0, "", "before its load began: database shop is as it was before; " + itsWayBack},
		{"when they have them", "views shop", "committed", []func(*dbRig){views}, 1, "", "but its materialized views may be empty; " + itsWayBack},
		{"when they did not get them", "views shop", "committed", []func(*dbRig){views, refused, func(*dbRig) { heals = true }}, many, "",
			"but its materialized views may be empty; " + itsWayBack},
	} {
		t.Run(tt.name, func(t *testing.T) {
			heals = false
			r := newPGRig(t, append(tt.change, onPG(func(p *pgFake) {
				p.rights, p.ends = someRights, tt.ends
				p.watch = func() (string, []databases.Blocker) { return "77", nil }
				p.load = func(_ context.Context, c *pgCall) (int, string, error) { return 0, "", c.readErr }
			}))...)
			in := overShop
			in.Superuser = tt.at == asPostgres
			cv := r.cutOff(in, func(die func()) {
				r.inst.pg.set(func(p *pgFake) {
					p.onDo = func(what string) {
						if unnamed(what) == tt.at {
							if heals {
								r.inst.pg.set(func(p *pgFake) { delete(p.fails, given) })
							}
							die()
						}
					}
				})
			})
			if !strings.Contains(cv.Error.Message, tt.says) {
				t.Errorf("the change says\n%s\nwant\n%s", cv.Error.Message, tt.says)
			}
			did := r.inst.pg.done(false)
			if n := len(slices.DeleteFunc(slices.Clone(did), func(what string) bool { return what != given })); n != tt.given && (tt.given != many || n < 2) {
				t.Errorf("the restore did %q and gave the rights back %d times, want %d", did, n, tt.given)
			}
			if owed := r.tableRights(); owed != tt.owed {
				t.Errorf("the record holds the rights %q, want %q", owed, tt.owed)
			}
		})
	}
}

// lastChange is the id of the newest change.
func (r *inplaceRig) lastChange() (id string) {
	r.t.Helper()
	if err := r.db.Read().QueryRow(`SELECT max(id) FROM core_changes`).Scan(&id); err != nil {
		r.t.Error(err)
	}
	return id
}

func TestRecoverPassesOn(t *testing.T) {
	boom := func(core.Cmd) error { return errors.New("platform: restic: boom") }
	files := RestoreInplaceInput{Repo: "D1", Snapshot: snapID(0), Kind: "files", Paths: []string{"/etc/app"}}
	volume := RestoreInplaceInput{Repo: "D1", Snapshot: snapID(0), Kind: "volume"}
	onFiles := func(r *dbRig) {
		r.fake.snap = resticSnap(0, agentT0, "darkpanel", "plan:nightly", "kind:files")
		r.fake.snap["paths"] = []string{"/etc/app"}
		r.fake.listing, r.on["/etc/app"] = inplaceListing, "file"
	}
	onVolume := func(r *dbRig) { r.volumeSnapshot(pgdataPath) }
	onMySQL := func(r *dbRig) { r.dumpSnapshot("my1", "shop", "/my1/shop.sql", true) }
	onGlobals := func(r *dbRig) { r.dumpSnapshot("pg1", "", "/pg1/globals.sql", true) }
	mysql := RestoreInplaceInput{Repo: "D1", Snapshot: snapID(0), Kind: "database"}
	globals := RestoreInplaceInput{Repo: "D1", Snapshot: snapID(0), Kind: "globals"}

	for _, tt := range []struct {
		name  string
		in    RestoreInplaceInput
		setup func(r *dbRig)
	}{
		{"files", files, func(r *dbRig) { onFiles(r); r.fake.restore = boom }},
		{"a volume", volume, func(r *dbRig) { onVolume(r); r.fake.restore = boom }},
		{"a volume whose container does not start again", volume, func(r *dbRig) { onVolume(r); r.docker.failStart["c1"] = true }},
		{"a MySQL database", mysql, func(r *dbRig) { onMySQL(r); r.inst.fail["load"] = 3 }},
		{"a PostgreSQL database", overShop, func(r *dbRig) {
			r.dumpSnapshot("pg1", "shop", "/pg1/shop.pgdump", true)
			r.inst.pg.set(stderr(refusedC))
		}},
		{"globals", globals, func(r *dbRig) { onGlobals(r); r.inst.failOn = "globals"; r.inst.loadTail = "" }},
	} {
		t.Run(tt.name+" that failed", func(t *testing.T) {
			r := newDBRig(t)
			tt.setup(r)
			cv, _ := r.failed(tt.in)
			said, cut, err := lifecycle.TaskFailure(context.Background(), r.db, cv.ID)
			if err != nil || cut || said == nil {
				t.Fatalf("the task's own failure is %+v, cut off %t, %v", said, cut, err)
			}
			if cv.Error.Code != said.Code || cv.Error.Message != said.Message || said.Message == "" {
				t.Errorf("the change failed with %+v, want the task's own %+v", cv.Error, said)
			}
		})
	}

	// at makes the task die in the restic command that writes the target, in
	// the one that takes the pre-restore snapshot, or in the load of a dump.
	at := func(r *dbRig, step string) func(die func()) {
		return func(die func()) {
			switch step {
			case "restore":
				r.fake.restore = func(core.Cmd) error { die(); return nil }
			case "backup":
				r.fake.backup = func(cmd core.Cmd, stdout io.Writer) error { die(); return preRestoreSummary(cmd, stdout) }
			case "load":
				r.inst.onLoad = func() {
					// restic runs beside the load.
					_ = waitFor(context.Background(), func() bool { return len(r.fake.ran("dump")) > 0 })
					die()
				}
			}
		}
	}
	for _, tt := range []struct {
		name  string
		in    RestoreInplaceInput
		setup func(r *dbRig)
		at    string
		says  string
		// started are the containers that run again.
		started []string
	}{
		{"files", files, onFiles, "restore", "the restore was cut off: /etc/app may be partly restored, and " + itsWayBack, nil},
		{"a volume", volume, onVolume, "restore", "the restore was cut off: " + pgdataPath + " may be partly restored, and " + itsWayBack, []string{"start c1", "start c2"}},
		{"a volume before its record", volume, onVolume, "backup", "the task ended without recording a result; nothing was restored", []string{"start c1", "start c2"}},
		{"a volume whose container does not start again", volume, func(r *dbRig) { onVolume(r); r.docker.failStart["c1"] = true }, "restore",
			"the restore was cut off: " + pgdataPath + " may be partly restored, and " + itsWayBack + "; the containers that it stopped did not start again: Refused by Docker, and the agent's log on the host says why", []string{"start c1", "start c2"}},
		{"a MySQL database", mysql, onMySQL, "load", "the restore was cut off: my1/shop may be partly restored, and " + itsWayBack, nil},
	} {
		t.Run(tt.name+" that was cut off", func(t *testing.T) {
			r := newDBRig(t)
			tt.setup(r)
			cv := r.cutOff(tt.in, at(r, tt.at))
			if msg := cv.Error.Message; msg != tt.says && (!strings.HasSuffix(tt.says, ": ") || !strings.HasPrefix(msg, tt.says)) {
				t.Errorf("the change says\n%s\nwant\n%s", msg, tt.says)
			}
			started := slices.DeleteFunc(r.docker.take(), func(e string) bool { return !strings.HasPrefix(e, "start ") })
			if !slices.Equal(started, tt.started) {
				t.Errorf("containers started: %q, want %q", started, tt.started)
			}
			if row := r.row(cv.ID); tt.at != "backup" && !strings.HasSuffix(row, " failed") || tt.at == "backup" && row != "" {
				t.Errorf("record %q, want one that says failed, and none before the pre-restore snapshot was there", row)
			}
		})
	}

	// atLoad cuts a restore off as its load begins.
	atLoad := func(r *dbRig, then func()) core.ChangeView {
		return r.cutOff(overShop, func(die func()) {
			r.inst.pg.set(func(p *pgFake) {
				p.onDo = func(what string) {
					if strings.HasPrefix(what, "load ") {
						then()
						die()
					}
				}
			})
		})
	}
	t.Run("a success that was recorded", func(t *testing.T) {
		r := newPGRig(t)
		r.exec(`CREATE TRIGGER done AFTER UPDATE OF outcome ON backups_restores WHEN NEW.outcome = 'loading'
			BEGIN UPDATE backups_restores SET outcome = 'succeeded' WHERE id = NEW.id; END`)
		cv := atLoad(r, func() {})
		if want := "the restore had ended well when its task was cut off"; cv.Error.Message != want || !strings.HasSuffix(r.row(cv.ID), " succeeded") {
			t.Errorf("the change says %q and the record %q, want %q and a success", cv.Error.Message, r.row(cv.ID), want)
		}
	})
	t.Run("a record it cannot read", func(t *testing.T) {
		r := newPGRig(t)
		cv := atLoad(r, func() { r.exec(`ALTER TABLE backups_restores RENAME TO elsewhere`) })
		if want := "the task ended without recording a result, and read restore " + cv.ID + ": "; !strings.HasPrefix(cv.Error.Message, want) {
			t.Errorf("the change says %q, want %q and why", cv.Error.Message, want)
		}
	})
	t.Run("what the check finds", func(t *testing.T) {
		r := newPGRig(t)
		r.exec(`CREATE TRIGGER unfinished AFTER UPDATE OF outcome ON backups_restores WHEN NEW.outcome = 'succeeded'
			BEGIN UPDATE backups_restores SET outcome = 'loading' WHERE id = NEW.id; END`)
		cv, err := r.failed(overShop)
		if want := "restore " + cv.ID + " is recorded as loading"; cv.Error.Message != want {
			t.Errorf("the change says %q (%v), want %q", cv.Error.Message, err, want)
		}
	})
	t.Run("nothing it can read", func(t *testing.T) {
		env := newPGRig(t).env(agentAdmin)
		env.ChangeID = "C0"
		if out, err := (restoreInplace{}).Recover(context.Background(), env); err != nil || out.State != core.RecoveryFailed ||
			!strings.HasPrefix(out.Reason, "it could not be read how the restore ended: ") {
			t.Errorf("Recover answers %+v, %v; want failed and why", out, err)
		}
	})
}
