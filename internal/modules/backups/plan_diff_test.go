package backups

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/databases"
)

// asked plans backups.plan.<verb> with the JSON input, as the CLI and the API
// send it, and answers the lines of the plan. U/ is the unit directory.
func (r *runRig) asked(verb, input string) (string, error) {
	r.t.Helper()
	pv, err := r.engine.Plan(context.Background(), agentAdmin, core.ActionRef{Name: ID + ".plan." + verb, Version: 1}, json.RawMessage(input), core.PlanOptions{})
	var lines []string
	for _, l := range pv.Diff {
		lines = append(lines, l.Op+" "+strings.ReplaceAll(l.Text, r.unitDir, "U"))
	}
	return strings.Join(lines, "\n"), err
}

// fullPlan is a rig with a plan that sets everything.
func fullPlan(t *testing.T) *runRig {
	r := newRunRig(t)
	r.addRepo("nas")
	r.useDumps("pg1", databases.EnginePostgres)
	rigVolumes["pgdata"] = true
	t.Cleanup(func() { delete(rigVolumes, "pgdata") })
	delay := 1800
	r.apply("create", PlanInput{Slug: "nightly", Repo: "D1", Schedule: "*-*-* 02:30", RandomDelaySeconds: &delay, TimeoutSeconds: 7200,
		Sources: Sources{Paths: []string{"/srv/accounts", "/srv/photos"}, Instances: []string{"pg1"},
			Volumes: []VolumeSource{{Name: "appdata"}, {Name: "pgdata", StopContainers: true}}},
		Excludes: []string{"*.tmp", "/srv/photos/raw"}, Retention: &Retention{Daily: 60, Yearly: 10}})
	return r
}

// The plan of a change says which settings differ, as they were and as they
// will be, and what becomes of the snapshots there are.
func TestPlanOfAChangeSaysWhatChanges(t *testing.T) {
	const change = "  Change backup plan nightly\n"
	for name, c := range map[string]struct{ input, want string }{
		"fewer snapshots": {`"retention":{"last":1}`, change +
			"- keeps: daily 60, yearly 10\n+ keeps: last 1\n" +
			"- the next run removes the snapshots that the new rules do not keep; an undo of this change does not bring them back"},
		"more snapshots": {`"retention":{"daily":90,"yearly":10}`, change +
			"- keeps: daily 60, yearly 10\n+ keeps: daily 90, yearly 10"},
		"a path less": {`"sources":{"paths":["/srv/photos"],"volumes":[{"name":"appdata"},{"name":"pgdata","stopContainers":true}],"instances":["pg1"]}`, change +
			"- source: /srv/accounts\n" +
			"  the snapshots so far of /srv/accounts, /srv/photos, volume appdata stay in the repository: no run removes them any more"},
		"another volume stopped, no instance, and fewer snapshots": {
			`"retention":{"daily":7},"sources":{"paths":["/srv/accounts","/srv/photos"],"volumes":[{"name":"appdata"}]}`, change +
				"- keeps: daily 60, yearly 10\n+ keeps: daily 7\n" +
				"- the next run removes the snapshots that the new rules do not keep; an undo of this change does not bring them back\n" +
				"- source: volume pgdata, its containers stopped meanwhile\n- source: database instance pg1\n" +
				"  the snapshots so far of volume pgdata; database instance pg1 stay in the repository: no run removes them any more"},
		"nothing that was there before, and fewer snapshots": {`"retention":{"daily":7},"sources":{"paths":["/etc"]}`, change +
			"- keeps: daily 60, yearly 10\n+ keeps: daily 7\n" +
			"- source: /srv/accounts\n- source: /srv/photos\n- source: volume appdata\n- source: volume pgdata, its containers stopped meanwhile\n" +
			"- source: database instance pg1\n+ source: /etc\n" +
			"  the snapshots so far of /srv/accounts, /srv/photos, volume appdata; volume pgdata; database instance pg1 stay in the repository: no run removes them any more"},
		"excludes": {`"excludes":["/srv/photos/raw","*.sql"]`, change +
			"- exclude: *.tmp\n+ exclude: *.sql\n" +
			"  what a new exclude leaves out stays in the snapshots so far, until the rules no longer keep those"},
		"an exclude less": {`"excludes":["*.tmp"]`, change + "- exclude: /srv/photos/raw"},
		"the excludes in another order": {`"excludes":["/srv/photos/raw","*.tmp"]`, change +
			"- exclude: *.tmp\n- exclude: /srv/photos/raw\n+ exclude: /srv/photos/raw\n+ exclude: *.tmp"},
		"the schedule and its delay": {`"schedule":"weekly","randomDelaySeconds":0`, change +
			"- schedule: Every day at 02:30, up to 30 min later (*-*-* 02:30)\n+ schedule: Mondays at 00:00 (weekly)\n~ U/darkpanel-backup-nightly.timer"},
		"the timeout": {`"timeoutSeconds":600`, change + "- timeout: 2 h\n+ timeout: 10 min\n~ U/darkpanel-backup-nightly.service"},
		"the repository, and fewer snapshots": {`"repo":"nas","retention":{"daily":7}`, change +
			"- keeps: daily 60, yearly 10\n+ keeps: daily 7\n- repository: offsite\n+ repository: nas\n" +
			"  the snapshots so far stay in the repository at offsite: no run removes them any more"},
	} {
		t.Run(name, func(t *testing.T) {
			r := fullPlan(t)
			got, err := r.asked("update", `{"slug":"nightly",`+c.input+`}`)
			if err != nil || got != c.want {
				t.Errorf("%v, the plan says\n%s\nwant\n%s", err, got, c.want)
			}
		})
	}
}

func TestPlanOfACreateAndADelete(t *testing.T) {
	r := newRunRig(t)
	got, err := r.asked("create", `{"slug":"nightly","repo":"D1","sources":{"paths":["/srv"]}}`)
	if want := "+ Create backup plan nightly\n+ keeps: daily 7, weekly 4, monthly 6\n+ source: /srv\n+ schedule: Every day at 00:00, up to 1 h later (daily)\n" +
		"+ timeout: 6 h\n+ repository: offsite\n+ U/darkpanel-backup-nightly.service\n+ U/darkpanel-backup-nightly.timer\n" +
		"  the snapshots of an earlier plan of this name stay in the repository: no run of this one removes them"; err != nil || got != want {
		t.Errorf("%v, the plan of a create says\n%s\nwant\n%s", err, got, want)
	}
	r.apply("create", validPlan("nightly"))
	got, err = r.asked("delete", `{"slug":"nightly"}`)
	if want := "- Delete backup plan nightly and its units; its snapshots stay in the repository, and no run removes them any more"; err != nil || got != want {
		t.Errorf("%v, the plan of a delete says\n%s\nwant\n%s", err, got, want)
	}
}

// An update changes what it names and nothing else.
func TestUpdateKeepsWhatIsLeftOut(t *testing.T) {
	r := fullPlan(t)
	update := func(input string) {
		t.Helper()
		var in map[string]any
		if err := json.Unmarshal([]byte(input), &in); err != nil {
			t.Fatal(err)
		}
		r.apply("update", in)
	}
	want := *r.row("nightly")
	check := func(what string) {
		t.Helper()
		got := *r.row("nightly")
		want.ScheduledAt = got.ScheduledAt
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: the plan is\n%+v\nwant\n%+v", what, got, want)
		}
	}
	update(`{"slug":"nightly","schedule":"weekly"}`)
	want.Schedule = "weekly"
	check("another schedule")
	update(`{"slug":"nightly","excludes":[]}`)
	want.Excludes = []string{}
	check("no excludes")
	update(`{"slug":"nightly","randomDelaySeconds":0,"timeoutSeconds":600,"retention":{"last":3},"repo":"nas","sources":{"paths":["/etc"]}}`)
	want.RandomDelaySeconds, want.TimeoutSeconds, want.Retention, want.Repo, want.Sources = 0, 600, Retention{Last: 3}, "nas", Sources{Paths: []string{"/etc"}}
	check("all the others")

	for input, field := range map[string]string{
		`{"slug":"nightly"}`: "",
		`{"slug":"nightly","schedule":"weekly","excludes":[]}`:     "",
		`{"slug":"nobody","schedule":"weekly"}`:                    "/slug",
		`{"slug":"nightly","schedule":""}`:                         "/schedule",
		`{"slug":"nightly","retention":{}}`:                        "/retention",
		`{"slug":"nightly","sources":{}}`:                          "/sources",
		`{"slug":"nightly","excludes":["` + "/etc" + `"]}`:         "/excludes/0",
		`{"slug":"nightly","timeoutSeconds":0,"schedule":"daily"}`: "/timeoutSeconds",
	} {
		_, err := r.asked("update", input)
		if e := errcode.From(err); e.Code != errcode.InvalidInput || len(e.Fields) != 1 || e.Fields[0].Path != field {
			t.Errorf("update %s: %v, want it refused at %q", input, err, field)
		}
	}
	check("after updates that were refused")
}
