package databases

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

var (
	refList   = core.ActionRef{Name: "databases.instance.list", Version: 1}
	refGet    = core.ActionRef{Name: "databases.instance.get", Version: 1}
	rigViewer = core.Principal{Actor: "user:u3", UserID: "u3", Scope: core.ScopeRead, Source: "test"}
)

var my1 = CreateInput{Name: "my1", Engine: EngineMySQL, Major: "8.4", Database: "shop", Owner: "shop_owner"}

func (r *rig) list(p core.Principal) (InstanceList, string, error) {
	r.t.Helper()
	raw, err := r.engine.Read(context.Background(), p, refList, json.RawMessage(`{}`))
	if err != nil {
		return InstanceList{}, "", err
	}
	var out InstanceList
	if err := json.Unmarshal(raw, &out); err != nil {
		r.t.Fatal(err)
	}
	return out, string(raw), nil
}

func (r *rig) get(name string) (InstanceDetail, string, error) {
	r.t.Helper()
	in, _ := json.Marshal(NameInput{Name: name})
	raw, err := r.engine.Read(context.Background(), rigViewer, refGet, in)
	if err != nil {
		return InstanceDetail{}, "", err
	}
	var out InstanceDetail
	if err := json.Unmarshal(raw, &out); err != nil {
		r.t.Fatal(err)
	}
	return out, string(raw), nil
}

// setImage gives an instance's fake container the image reference and
// environment the official images give theirs.
func (r *rig) setImage(container, image string, env ...string) {
	r.docker.edit(func() {
		c := r.docker.containers[container]
		c.Config.Image, c.Config.Env = image, env
		r.docker.containers[container] = c
	})
}

func int64p(n int64) *int64 { return &n }

func TestVolumeInstance(t *testing.T) {
	r := newRig(t)
	if done := r.create(pg1); done.State != core.StateCompleted {
		t.Fatalf("create ended %s: %+v", done.State, done.Error)
	}
	list, _, err := r.list(rigViewer)
	if err != nil {
		t.Fatal(err)
	}
	for volume, want := range map[string]string{
		"darkpanel-db-pg1-data": "pg1", "darkpanel-db-old-data": "", "darkpanel-db-pg1": "", "darkpanel-db-pg1-data-data": "", "appdata": "",
	} {
		name, created, err := VolumeInstance(context.Background(), r.db, volume)
		if err != nil || name != want {
			t.Errorf("volume %s is %q's (%v), want %q's", volume, name, err, want)
		}
		if want != "" && created.Format(timeFormat) != list.Instances[0].CreatedAt {
			t.Errorf("instance %s was created at %s, want %s", name, created, list.Instances[0].CreatedAt)
		}
	}
}

func TestInstanceList(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	for _, ref := range []core.ActionRef{refList, refGet} {
		if s := r.spec(ref); s.Class != core.ClassRead || s.Side != core.SideAgent || s.MinScope != core.ScopeRead || s.Refreshes {
			t.Errorf("%s declares %+v", ref.Name, s)
		}
	}
	if out, _, err := r.list(rigViewer); err != nil || out.Instances == nil || len(out.Instances) != 0 || out.KeptVolumes == nil || len(out.KeptVolumes) != 0 {
		t.Errorf("an empty host lists %+v, %v, want two empty lists", out, err)
	}

	port := freePort(t)
	pg := pg1
	pg.LoopbackPort = port
	for _, in := range []CreateInput{pg, my1} {
		if done := r.create(in); done.State != core.StateCompleted {
			t.Fatalf("create ended %s: %+v", done.State, done.Error)
		}
	}
	r.setImage("darkpanel-db-pg1", "postgres:16", "PATH=/usr/bin", "PG_MAJOR=16", "PG_VERSION=16.6-1.pgdg120+1")
	r.setImage("darkpanel-db-my1", "mysql:8.4", "MYSQL_MAJOR=8.4", "MYSQL_VERSION=8.4.3-1.el9")
	if err := r.db.Write(ctx, func(tx *sql.Tx) error {
		if err := RecordDump(ctx, tx, "pg1", rigT0.Add(-2*time.Hour)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "UPDATE databases_instances SET auto_update_start = '02:00', auto_update_end = '04:00' WHERE name = 'my1'")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	r.docker.edit(func() {
		// Volumes that belong to no instance, one of them outside the
		// module's names, and one whose name only looks like an instance's.
		for _, v := range []string{"darkpanel-db-old-data", "darkpanel-db-a-data-data", "other-data", "darkpanel-db-Old-data"} {
			r.docker.volumes[v] = true
		}
		r.docker.execs = nil
		r.docker.execOut = func(c execCall) string {
			if c.Cmd[0] == "psql" {
				return "7654321\n"
			}
			return "1048576\n"
		}
	})

	out, raw, err := r.list(rigViewer)
	if err != nil {
		t.Fatal(err)
	}
	want := InstanceList{
		Instances: []InstanceView{
			{Name: "my1", Engine: EngineMySQL, Major: "8.4", Image: "mysql:8.4", Version: "8.4.3-1.el9", State: "running", Health: "healthy",
				DataBytes: int64p(1048576), CreatedAt: out.Instances[0].CreatedAt,
				Update: UpdateState{AutoUpdateStart: "02:00", AutoUpdateEnd: "04:00"}},
			{Name: "pg1", Engine: EnginePostgres, Major: "16", Image: "postgres:16", Version: "16.6-1.pgdg120+1", State: "running", Health: "healthy",
				DataBytes: int64p(7654321), LoopbackPort: port, LastDump: "2026-12-07T10:00:00.000000000Z", CreatedAt: out.Instances[1].CreatedAt},
		},
		KeptVolumes: []KeptVolume{
			{Name: "darkpanel-db-a-data-data", Instance: "a-data", CreatedAt: "2026-12-01T08:00:00Z"},
			{Name: "darkpanel-db-old-data", Instance: "old", CreatedAt: "2026-12-01T08:00:00Z"},
		},
		Offered: []OfferedMajor{{EnginePostgres, "15"}, {EnginePostgres, "16"}, {EnginePostgres, "17"}, {EnginePostgres, "18"}, {EnginePostgres, "19"},
			{EngineMySQL, "8.4"}, {EngineMySQL, "9.7"}},
	}
	if !reflect.DeepEqual(out, want) {
		t.Errorf("list =\n%+v\nwant\n%+v\n%s", out, want, raw)
	}
	for _, i := range out.Instances {
		if i.CreatedAt == "" {
			t.Errorf("instance %s has no creation time", i.Name)
		}
	}
	// The passwords the rig issued: my1's superuser password is the third.
	for _, secret := range []string{rigSuper, rigOwner, "Pw000000000000000000000000000003", "Pw000000000000000000000000000004"} {
		if strings.Contains(raw, secret) {
			t.Errorf("the list holds the password %s: %s", secret, raw)
		}
	}
	if strings.Contains(strings.ToLower(raw), "password") {
		t.Errorf("the list has a password field: %s", raw)
	}
	execs := r.docker.execs
	if len(execs) != 2 || !strings.Contains(execs[0].Stdin, "information_schema") || !strings.Contains(execs[1].Stdin, "pg_database_size") ||
		!slices.Contains(execs[0].Env, "MYSQL_PWD=Pw000000000000000000000000000003") {
		t.Errorf("size statements = %+v", execs)
	}

	// A stopped instance and one without a container have no size, and say
	// why; the list still answers.
	r.completed(refStop, NameInput{Name: "my1"}, "")
	r.docker.down("darkpanel-db-pg1")
	out, _, err = r.list(rigViewer)
	if err != nil {
		t.Fatal(err)
	}
	if i := out.Instances[0]; i.State != "exited" || i.Health != "" || i.DataBytes != nil || i.DataBytesNote != "the instance is not running" || i.Image != "mysql:8.4" {
		t.Errorf("a stopped instance lists as %+v", i)
	}
	if i := out.Instances[1]; i.State != "missing" || i.DataBytes != nil || i.DataBytesNote != "the instance has no container" || i.Version != "" {
		t.Errorf("an instance without a container lists as %+v", i)
	}

	r.docker.edit(func() { r.docker.versionErr = errors.New("dial unix: no such file") })
	if _, _, err := r.list(rigViewer); errcode.From(err).Code != errcode.ModuleUnavailable {
		t.Errorf("list without Docker: %v, want %s", err, errcode.ModuleUnavailable)
	}
}

// TestInstanceListSizeFailure asserts a size the engine does not give is
// reported as unknown with its reason, never as a number.
func TestInstanceListSizeFailure(t *testing.T) {
	r := newRig(t)
	if done := r.create(pg1); done.State != core.StateCompleted {
		t.Fatalf("create ended %s: %+v", done.State, done.Error)
	}
	for _, tt := range []struct {
		name          string
		exit          int
		out           string
		admin, viewer string
	}{
		{"statement fails", 2, "", "the size could not be read: a statement in darkpanel-db-pg1 failed with exit status 2: FATAL: the database system is starting up",
			"the size could not be read"},
		{"not a number", 0, "many\n", `the size could not be read: the engine answered "many"`, "the size could not be read"},
		{"negative", 0, "-5\n", `the size could not be read: the engine answered "-5"`, "the size could not be read"},
		{"empty", 0, "", `the size could not be read: the engine answered ""`, "the size could not be read"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r.docker.edit(func() {
				r.docker.execExit, r.docker.execStderr = tt.exit, "FATAL: the database system is starting up"
				r.docker.execOut = func(execCall) string { return tt.out }
			})
			for p, want := range map[*core.Principal]string{&rigAdmin: tt.admin, &rigViewer: tt.viewer} {
				out, _, err := r.list(*p)
				if err != nil {
					t.Fatal(err)
				}
				if i := out.Instances[0]; i.DataBytes != nil || i.DataBytesNote != want || i.State != "running" {
					t.Errorf("%s sees %+v, want no size and the note %q", p.Actor, i, want)
				}
			}
		})
	}
}

func TestInstanceGet(t *testing.T) {
	r := newRig(t)
	if _, _, err := r.get("pg1"); errcode.From(err).Code != errcode.NotFound {
		t.Errorf("get of an unknown instance: %v, want %s", err, errcode.NotFound)
	}
	if _, _, err := r.get("../x"); errcode.From(err).Code != errcode.InvalidInput {
		t.Errorf("get of a bad name: %v, want %s", err, errcode.InvalidInput)
	}
	for _, in := range []CreateInput{pg1, my1} {
		if done := r.create(in); done.State != core.StateCompleted {
			t.Fatalf("create ended %s: %+v", done.State, done.Error)
		}
	}
	const answer = `{"databases":[{"name":"app","bytes":7500000},{"name":"reports","bytes":120}],` +
		`"users":[{"name":"reader","role":null,"grants":[{"database":"reports","access":"read-only"},{"database":"app","access":"read-only"}]},` +
		`{"name":"dba","role":"superuser","grants":[{"database":"app","access":"owner"}]},{"name":"` + testLoader + `","role":"temporary","grants":[]},` +
		`{"name":"app_owner","role":null,"grants":[{"database":"app","access":"owner"}]},{"name":"idle","grants":[]}]}`
	want := InstanceDetail{
		Name: "pg1", Engine: EnginePostgres, Host: "darkpanel-db-pg1", Port: 5432,
		Databases: []DatabaseView{{Name: "app", Bytes: 7500000}, {Name: "reports", Bytes: 120}},
		Users: []UserView{
			{Name: "app_owner", Grants: []GrantView{{Database: "app", Access: AccessOwner}}},
			{Name: testLoader, Role: RoleTemporary, Grants: []GrantView{}},
			{Name: "dba", Role: RoleSuperuser, Grants: []GrantView{{Database: "app", Access: AccessOwner}}},
			{Name: "idle", Grants: []GrantView{}},
			{Name: "reader", Grants: []GrantView{{Database: "app", Access: AccessReadOnly}, {Database: "reports", Access: AccessReadOnly}}},
		},
	}
	r.docker.edit(func() {
		r.docker.execs = nil
		r.docker.execOut = func(c execCall) string {
			if c.Cmd[0] == "psql" {
				return answer + "\n"
			}
			return strings.ToUpper(hex.EncodeToString([]byte(answer))) + "\n"
		}
	})
	out, raw, err := r.get("pg1")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(out, want) {
		t.Errorf("get pg1 =\n%+v\nwant\n%+v", out, want)
	}
	if strings.Count(raw, `"role"`) != 2 {
		t.Errorf("an ordinary user has a role in the answer: %s", raw)
	}
	want.Name, want.Engine, want.Host, want.Port = "my1", EngineMySQL, "darkpanel-db-my1", 3306
	out, rawMy, err := r.get("my1")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(out, want) {
		t.Errorf("get my1 =\n%+v\nwant\n%+v", out, want)
	}
	for _, secret := range []string{rigSuper, rigOwner, "Pw000000000000000000000000000003", "password"} {
		if strings.Contains(raw+rawMy, secret) {
			t.Errorf("the detail holds %s: %s %s", secret, raw, rawMy)
		}
	}
	execs := r.docker.execs
	if len(execs) != 2 || execs[0].Container != "darkpanel-db-pg1" || execs[0].Cmd[0] != "psql" ||
		!strings.Contains(execs[0].Stdin, "pg_database_size") || !strings.Contains(execs[0].Stdin, "has_database_privilege") {
		t.Errorf("the PostgreSQL detail statement = %+v", execs)
	}
	// The name alone does not make a user one of a restore, whose expiry date
	// nobody else gives.
	const temporary = `WHEN rolname ~ '^darkpanel-restore-[0-9A-Z]{26}$' AND rolvaliduntil = to_timestamp(0) THEN 'temporary'`
	if len(execs) > 0 && !strings.Contains(execs[0].Stdin, temporary) {
		t.Errorf("the detail statement does not hold %s:\n%s", temporary, execs[0].Stdin)
	}
	if len(execs) == 2 && (execs[1].Container != "darkpanel-db-my1" || execs[1].Cmd[0] != "mysql" ||
		!strings.Contains(execs[1].Stdin, "information_schema") || !strings.Contains(execs[1].Stdin, "mysql.db")) {
		t.Errorf("the MySQL detail statement = %+v", execs[1])
	}

	// An answer the module cannot read, and a statement that fails, are
	// errors: never an empty list.
	for _, bad := range []string{"", "not json\n", `{"databases":[{"name":"app","bytes":-1}],"users":[]}`,
		`{"databases":[],"users":[{"name":"u","grants":[{"database":"app","access":"superuser"}]}]}`,
		`{"databases":[],"users":[{"name":"u","role":"admin","grants":[]}]}`, `{"users":[]}`} {
		r.docker.edit(func() { r.docker.execOut = func(execCall) string { return bad } })
		if _, raw, err := r.get("pg1"); errcode.From(err).Code != errcode.Unavailable {
			t.Errorf("get with the answer %q: %s, %v, want %s", bad, raw, err, errcode.Unavailable)
		}
	}
	r.docker.edit(func() { r.docker.execExit, r.docker.execStderr = 1, "ERROR: boom" })
	if _, _, err := r.get("pg1"); errcode.From(err).Code != errcode.Unavailable {
		t.Errorf("get with a failing statement: %v, want %s", err, errcode.Unavailable)
	}
	r.docker.edit(func() { r.docker.execExit = 0 })

	r.completed(refStop, NameInput{Name: "pg1"}, "")
	_, _, err = r.get("pg1")
	if e := errcode.From(err); e.Code != errcode.Unavailable || !strings.Contains(e.Detail, "not running") {
		t.Errorf("get of a stopped instance: %v, want %s saying it is not running", err, errcode.Unavailable)
	}
}

// The engine's own words reach a host admin and nobody else.
func TestInstanceGetHidesEngineWords(t *testing.T) {
	r := newRig(t)
	if done := r.create(pg1); done.State != core.StateCompleted {
		t.Fatalf("create ended %s: %+v", done.State, done.Error)
	}
	r.docker.edit(func() { r.docker.execExit, r.docker.execStderr = 1, "ERROR: relation boom" })
	in, _ := json.Marshal(NameInput{Name: "pg1"})
	for _, c := range []struct {
		p    core.Principal
		told bool
	}{{rigViewer, false}, {core.Principal{Actor: "user:u4", UserID: "u4", Scope: core.ScopeOperate, Source: "test"}, false}, {rigAdmin, true}} {
		_, err := r.engine.Read(context.Background(), c.p, refGet, in)
		e := errcode.From(err)
		if err == nil || e.Code != errcode.Unavailable || !strings.Contains(e.Detail, "did not answer") {
			t.Fatalf("get as %s: %v, want %s", c.p.Scope, err, errcode.Unavailable)
		}
		if got := strings.Contains(e.Detail, "boom") || strings.Contains(e.Detail, "exit status"); got != c.told {
			t.Errorf("get as %s told the engine's words is %t, want %t: %s", c.p.Scope, got, c.told, e.Detail)
		}
	}
}
