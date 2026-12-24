package databases

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// What a user may do in a database, as databases.instance.get reports it.
const (
	AccessOwner    = "owner"
	AccessReadOnly = "read-only"
)

const (
	// sizeTimeout bounds one instance's size statement, so an engine that
	// hangs costs the list this long and no more.
	sizeTimeout   = 10 * time.Second
	detailTimeout = 20 * time.Second
	// stateMissing is the state of an instance whose container is gone.
	stateMissing = "missing"
)

// The statements that add up an engine's databases. MySQL caches the table
// sizes for a day unless the session asks for fresh ones.
var sizeStatements = map[string]string{
	EnginePostgres: "SELECT COALESCE(sum(pg_database_size(oid)), 0)::bigint FROM pg_database;\n",
	EngineMySQL: "SET SESSION information_schema_stats_expiry = 0;\n" +
		"SELECT CAST(COALESCE(SUM(data_length + index_length), 0) AS UNSIGNED) FROM information_schema.tables;\n",
}

// The statements behind databases.instance.get. Each answers one JSON
// document, so a name with any character in it cannot be read as a
// separator. A user is an owner of a database it owns or may create schemas
// in (PostgreSQL) or may write to (MySQL), and read-only where it may only
// connect or select. PostgreSQL's own superuser, whose password the module
// keeps, is left out, and every other one is marked. MySQL prints the document
// in hexadecimal: its client escapes backslashes in what it prints, which
// would break the JSON.
var detailStatements = map[string]string{
	EnginePostgres: `SELECT json_build_object(
  'databases', COALESCE((SELECT json_agg(json_build_object('name', d.datname, 'bytes', pg_database_size(d.oid)))
    FROM pg_database d WHERE NOT d.datistemplate AND d.datname <> 'postgres'), '[]'::json),
  'users', COALESCE((SELECT json_agg(json_build_object('name', r.rolname,
      'role', CASE WHEN r.rolsuper THEN 'superuser' WHEN ` + pgIsLoader + ` THEN 'temporary' END, 'grants',
      COALESCE((SELECT json_agg(json_build_object('database', d.datname, 'access',
          CASE WHEN d.datdba = r.oid OR has_database_privilege(r.oid, d.oid, 'CREATE') THEN 'owner' ELSE 'read-only' END))
        FROM pg_database d WHERE NOT d.datistemplate AND d.datname <> 'postgres'
          AND (d.datdba = r.oid OR has_database_privilege(r.oid, d.oid, 'CONNECT'))), '[]'::json)))
    FROM pg_roles r WHERE r.rolcanlogin AND r.rolname <> 'postgres' AND r.rolname !~ '^pg_'), '[]'::json));
`,
	EngineMySQL: `SET SESSION information_schema_stats_expiry = 0;
SELECT HEX(CAST(JSON_OBJECT(
  'databases', (SELECT COALESCE(JSON_ARRAYAGG(JSON_OBJECT('name', s.schema_name, 'bytes',
      (SELECT CAST(COALESCE(SUM(t.data_length + t.index_length), 0) AS UNSIGNED) FROM information_schema.tables t
        WHERE t.table_schema = s.schema_name))), JSON_ARRAY())
    FROM information_schema.schemata s
    WHERE s.schema_name NOT IN ('mysql', 'sys', 'information_schema', 'performance_schema')),
  'users', (SELECT COALESCE(JSON_ARRAYAGG(JSON_OBJECT('name', u.user, 'grants',
      (SELECT COALESCE(JSON_ARRAYAGG(JSON_OBJECT('database', REPLACE(REPLACE(d.db, '\\_', '_'), '\\%', '%'), 'access',
          IF(d.insert_priv = 'Y', 'owner', 'read-only'))), JSON_ARRAY())
        FROM mysql.db d WHERE d.user = u.user AND d.host = '%' AND d.select_priv = 'Y'))), JSON_ARRAY())
    FROM mysql.user u WHERE u.host = '%')) AS CHAR));
`,
}

// NoInput is the input of a read that takes none.
type NoInput struct{}

// InstanceList is the output of databases.instance.list.
type InstanceList struct {
	Instances   []InstanceView `json:"instances"`
	KeptVolumes []KeptVolume   `json:"keptVolumes" jsonschema_description:"Data volumes whose instance is gone. Each blocks a new instance of its name until databases.volume.delete deletes it."`
	Offered     []OfferedMajor `json:"offered" jsonschema_description:"The engines and majors databases.instance.create accepts, oldest first for each engine."`

	ComposeIssue *engine.ComposeIssue `json:"composeIssue,omitempty" jsonschema:"nullable" jsonschema_description:"Why no instance can be created, updated or removed on this host; absent when they can."`
}

// OfferedMajor is an engine release series a new instance can run.
type OfferedMajor struct {
	Engine string `json:"engine"`
	Major  string `json:"major"`
}

// InstanceView is one instance in databases.instance.list.
type InstanceView struct {
	Name          string      `json:"name"`
	Engine        string      `json:"engine"`
	Major         string      `json:"major"`
	Image         string      `json:"image" jsonschema_description:"The image reference the container was made from; empty without a container."`
	Version       string      `json:"version" jsonschema_description:"The engine version of the image the container runs; empty when the image names none."`
	State         string      `json:"state" jsonschema_description:"The container's state, such as running or exited, or missing without a container."`
	Health        string      `json:"health" jsonschema_description:"The healthcheck's result: starting, healthy or unhealthy; empty while the instance is not running."`
	DataBytes     *int64      `json:"dataBytes" jsonschema:"nullable" jsonschema_description:"The size of the instance's databases as the engine adds them up; null when it could not be read."`
	DataBytesNote string      `json:"dataBytesNote,omitempty" jsonschema_description:"Why dataBytes is null."`
	LoopbackPort  int         `json:"loopbackPort,omitempty" jsonschema_description:"The port of 127.0.0.1 the instance is published on."`
	LastDump      string      `json:"lastDump" jsonschema_description:"When a backup run last dumped the whole instance; empty for never."`
	Update        UpdateState `json:"update"`
	CreatedAt     string      `json:"createdAt"`
}

// UpdateState is what is known about an instance's image updates.
type UpdateState struct {
	AutoUpdateStart string `json:"autoUpdateStart" jsonschema_description:"The start of the daily automatic update window, HH:MM on the host's clock; empty when off."`
	AutoUpdateEnd   string `json:"autoUpdateEnd"`
}

// KeptVolume is a data volume without an instance.
type KeptVolume struct {
	Name      string `json:"name"`
	Instance  string `json:"instance" jsonschema_description:"The instance name the volume blocks."`
	CreatedAt string `json:"createdAt"`
}

// InstanceDetail is the output of databases.instance.get.
type InstanceDetail struct {
	Name      string         `json:"name"`
	Engine    string         `json:"engine"`
	Host      string         `json:"host" jsonschema_description:"The instance's host name on the darkpanel-data network."`
	Port      int            `json:"port" jsonschema_description:"The engine's port on that network."`
	Databases []DatabaseView `json:"databases"`
	Users     []UserView     `json:"users"`
}

// DatabaseView is a database with its size.
type DatabaseView struct {
	Name  string `json:"name"`
	Bytes int64  `json:"bytes"`
}

// The roles that set a user apart from the ones an application has.
const (
	RoleSuperuser = "superuser"
	RoleTemporary = "temporary"
)

// UserView is a user with what it may do in each database it reaches.
type UserView struct {
	Name   string      `json:"name"`
	Role   string      `json:"role,omitempty" jsonschema:"enum=superuser,enum=temporary" jsonschema_description:"What sets the user apart: superuser, or temporary for one that a restore made and that the next restore into the instance removes. Absent for an ordinary user."`
	Grants []GrantView `json:"grants"`
}

// GrantView is one user's access to one database.
type GrantView struct {
	Database string `json:"database"`
	Access   string `json:"access" jsonschema:"enum=owner,enum=read-only"`
}

func (m module) readActions() []core.ActionDef {
	spec := func(name, summary string) core.ActionSpec {
		return core.ActionSpec{Name: ID + ".instance." + name, Summary: summary, Version: 1, Class: core.ClassRead,
			Side: core.SideAgent, MinScope: core.ScopeRead}
	}
	return []core.ActionDef{
		core.DefineRead[NoInput, InstanceList](spec("list", "List this host's database instances with their state, size, last dump "+
			"and update setting, and the data volumes removed instances left behind."), instanceList{m: m}),
		core.DefineRead[NameInput, InstanceDetail](spec("get", "Read a running instance's databases with their sizes, its users with "+
			"their grants, and the host name and port other containers connect to."), instanceGet{m: m}),
	}
}

// instanceRow is an instance's record as the reads use it.
type instanceRow struct {
	record
	start, end, dumped string
	superCT            []byte
}

// instance is row as execSQL takes it. Only MySQL statements need the
// superuser password, so only then is it opened.
func (row instanceRow) instance(env core.Env) (Instance, error) {
	inst := instanceOf(row.Name, row.Engine, row.Major, row.start, row.end)
	if row.Engine != EngineMySQL {
		return inst, nil
	}
	pw, err := env.Sealer.Open(superAD(row.Name), row.superCT)
	if err != nil {
		return Instance{}, fmt.Errorf("the superuser password of %s could not be opened: %w", row.Name, err)
	}
	inst.SuperPassword = string(pw)
	return inst, nil
}

const rowColumns = `i.name, i.engine, i.major, i.loopback_port, i.memory_mib, i.created_at, i.auto_update_start, i.auto_update_end,
	i.super_password_ct, COALESCE(d.at, '') FROM databases_instances i LEFT JOIN databases_dumps d ON d.instance = i.name`

func (row *instanceRow) dest() []any {
	return []any{&row.Name, &row.Engine, &row.Major, &row.Port, &row.MemoryMiB, &row.CreatedAt, &row.start, &row.end, &row.superCT, &row.dumped}
}

func instanceRows(ctx context.Context, q querier) ([]instanceRow, error) {
	rows, err := q.QueryContext(ctx, "SELECT "+rowColumns+" ORDER BY i.name")
	if err != nil {
		return nil, fmt.Errorf("databases: list instances: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []instanceRow
	for rows.Next() {
		var row instanceRow
		if err := rows.Scan(row.dest()...); err != nil {
			return nil, fmt.Errorf("databases: list instances: %w", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("databases: list instances: %w", err)
	}
	return out, nil
}

type instanceList struct{ m module }

func (h instanceList) Read(ctx context.Context, env core.Env, _ NoInput) (InstanceList, error) {
	if err := h.m.available(ctx, env); err != nil {
		return InstanceList{}, err
	}
	rows, err := instanceRows(ctx, env.DB.Read())
	if err != nil {
		return InstanceList{}, err
	}
	out := InstanceList{Instances: make([]InstanceView, 0, len(rows)), KeptVolumes: []KeptVolume{}, Offered: make([]OfferedMajor, 0, len(Majors)),
		ComposeIssue: engine.FindComposeIssue(h.m.d.lstat, h.m.d.readFile)}
	for _, m := range Majors {
		out.Offered = append(out.Offered, OfferedMajor{Engine: m.Engine, Major: m.Version})
	}
	recorded := map[string]bool{}
	for _, row := range rows {
		recorded[row.Name] = true
		v, err := h.view(ctx, env, row)
		if err != nil {
			return InstanceList{}, err
		}
		out.Instances = append(out.Instances, v)
	}
	volumes, err := h.m.d.docker.ListVolumes(ctx, dockerapi.Filters{"name": {"darkpanel-db-"}})
	if err != nil {
		return InstanceList{}, dockerFailure("list", "the volumes named", "darkpanel-db-*", err)
	}
	for _, v := range volumes {
		if name, ok := volumeInstance(v.Name); ok && !recorded[name] {
			out.KeptVolumes = append(out.KeptVolumes, KeptVolume{Name: v.Name, Instance: name, CreatedAt: inUTC(v.CreatedAt)})
		}
	}
	slices.SortFunc(out.KeptVolumes, func(a, b KeptVolume) int { return cmp.Compare(a.Name, b.Name) })
	return out, nil
}

// inUTC is a time of Docker's, which has the host's zone, as every other time of
// the list.
func inUTC(at string) string {
	t, err := time.Parse(time.RFC3339, at)
	if err != nil {
		return at
	}
	return t.UTC().Format(time.RFC3339)
}

// view is row with what the daemon and the engine say about it. A size the
// engine does not give leaves DataBytes null with the reason beside it, and
// never fails the list: the other instances are still worth reading.
func (h instanceList) view(ctx context.Context, env core.Env, row instanceRow) (InstanceView, error) {
	v := InstanceView{
		Name: row.Name, Engine: row.Engine, Major: row.Major, LoopbackPort: row.Port, LastDump: row.dumped, CreatedAt: row.CreatedAt,
		Update: UpdateState{AutoUpdateStart: row.start, AutoUpdateEnd: row.end},
	}
	container := projectName(row.Name)
	c, err := h.m.d.docker.InspectContainer(ctx, container)
	switch {
	case dockerapi.IsNotFound(err):
		v.State, v.DataBytesNote = stateMissing, "the instance has no container"
		return v, nil
	case err != nil:
		return InstanceView{}, dockerFailure("inspect", "container", container, err)
	}
	v.State, v.Image, v.Version = c.State.Status, c.Config.Image, imageVersion(row.Engine, c.Config.Env)
	if !c.State.Running {
		v.DataBytesNote = "the instance is not running"
		return v, nil
	}
	if c.State.Health != nil {
		v.Health = c.State.Health.Status
	}
	n, err := h.dataBytes(ctx, env, row)
	if err != nil {
		v.DataBytesNote = "the size could not be read"
		// The engine's own words go to the host's admins only.
		if core.RequireScope(env, core.ScopeAdmin) == nil {
			v.DataBytesNote += ": " + detailOf(err)
		}
		return v, nil
	}
	v.DataBytes = &n
	return v, nil
}

func detailOf(err error) string {
	var e *errcode.Error
	if errors.As(err, &e) {
		return e.Detail
	}
	return err.Error()
}

func (h instanceList) dataBytes(ctx context.Context, env core.Env, row instanceRow) (int64, error) {
	inst, err := row.instance(env)
	if err != nil {
		return 0, err
	}
	ctx, cancel := context.WithTimeout(ctx, sizeTimeout)
	defer cancel()
	out, err := execSQL(ctx, h.m.d.docker, inst, "", sizeStatements[row.Engine], nil)
	if err != nil {
		return 0, err
	}
	answer := strings.TrimSpace(string(out))
	n, err := strconv.ParseInt(answer, 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("the engine answered %q", answer[:min(len(answer), 80)])
	}
	return n, nil
}

// imageVersion is the engine version the official image declares in the
// container's environment.
func imageVersion(engine string, env []string) string {
	key := "PG_VERSION="
	if engine == EngineMySQL {
		key = "MYSQL_VERSION="
	}
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, key); ok {
			return v
		}
	}
	return ""
}

type instanceGet struct{ m module }

func (h instanceGet) Read(ctx context.Context, env core.Env, in NameInput) (InstanceDetail, error) {
	if err := h.m.available(ctx, env); err != nil {
		return InstanceDetail{}, err
	}
	if !namePattern.MatchString(in.Name) {
		return InstanceDetail{}, invalid("/name", "an instance name is 1 to 31 lower case letters, digits and hyphens, and starts with a letter or digit")
	}
	var row instanceRow
	err := env.DB.Read().QueryRowContext(ctx, "SELECT "+rowColumns+" WHERE i.name = ?", in.Name).Scan(row.dest()...)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return InstanceDetail{}, errcode.New(errcode.NotFound, "no database instance "+in.Name)
	case err != nil:
		return InstanceDetail{}, fmt.Errorf("databases: read instance %s: %w", in.Name, err)
	}
	container := projectName(in.Name)
	c, err := h.m.d.docker.InspectContainer(ctx, container)
	switch {
	case err != nil && !dockerapi.IsNotFound(err):
		return InstanceDetail{}, dockerFailure("inspect", "container", container, err)
	case err != nil, !c.State.Running:
		return InstanceDetail{}, errcode.New(errcode.Unavailable, "instance "+in.Name+" is not running; start it to read its databases and users")
	}
	inst, err := row.instance(env)
	if err != nil {
		return InstanceDetail{}, unanswered(env, in.Name, err)
	}
	ctx, cancel := context.WithTimeout(ctx, detailTimeout)
	defer cancel()
	answer, err := execSQL(ctx, h.m.d.docker, inst, "", detailStatements[row.Engine], nil)
	if err != nil {
		return InstanceDetail{}, unanswered(env, in.Name, err)
	}
	e, _ := engineOf(row.Engine)
	out := InstanceDetail{Name: in.Name, Engine: row.Engine, Host: container, Port: e.port}
	if out.Databases, out.Users, err = parseDetail(row.Engine, answer); err != nil {
		return InstanceDetail{}, errcode.New(errcode.Unavailable,
			fmt.Sprintf("instance %s did not answer the list of its databases and users: %v", in.Name, err))
	}
	return out, nil
}

// unanswered is why instance name gave no detail. The engine's own words,
// and why a password could not be opened, go to the host's admins only.
func unanswered(env core.Env, name string, err error) error {
	detail := "instance " + name + " did not answer the list of its databases and users"
	if core.RequireScope(env, core.ScopeAdmin) == nil {
		detail += ": " + detailOf(err)
	}
	return errcode.New(errcode.Unavailable, detail)
}

// parseDetail reads a detail statement's answer and refuses one that is cut
// short or says something the statement cannot say, so a broken answer is
// an error and never an empty list.
func parseDetail(engine string, answer []byte) ([]DatabaseView, []UserView, error) {
	text := strings.TrimSpace(string(answer))
	if engine == EngineMySQL {
		raw, err := hex.DecodeString(text)
		if err != nil {
			return nil, nil, errors.New("the answer is not hexadecimal")
		}
		text = string(raw)
	}
	var doc struct {
		Databases *[]DatabaseView `json:"databases"`
		Users     *[]UserView     `json:"users"`
	}
	if err := json.Unmarshal([]byte(text), &doc); err != nil {
		return nil, nil, errors.New("the answer is not the JSON document asked for")
	}
	if doc.Databases == nil || doc.Users == nil {
		return nil, nil, errors.New("the answer lacks its databases or its users")
	}
	databases, users := *doc.Databases, *doc.Users
	for _, d := range databases {
		if d.Name == "" || d.Bytes < 0 {
			return nil, nil, errors.New("the answer names a database without a name or with a negative size")
		}
	}
	for i, u := range users {
		if u.Name == "" {
			return nil, nil, errors.New("the answer names a user without a name")
		}
		if u.Role != "" && u.Role != RoleSuperuser && u.Role != RoleTemporary {
			return nil, nil, fmt.Errorf("the answer gives user %s the role %q", u.Name, u.Role)
		}
		if u.Grants == nil {
			users[i].Grants = []GrantView{}
		}
		for _, g := range u.Grants {
			if g.Database == "" || (g.Access != AccessOwner && g.Access != AccessReadOnly) {
				return nil, nil, fmt.Errorf("the answer gives user %s the access %q", u.Name, g.Access)
			}
		}
		slices.SortFunc(users[i].Grants, func(a, b GrantView) int { return cmp.Compare(a.Database, b.Database) })
	}
	slices.SortFunc(databases, func(a, b DatabaseView) int { return cmp.Compare(a.Name, b.Name) })
	slices.SortFunc(users, func(a, b UserView) int { return cmp.Compare(a.Name, b.Name) })
	return databases, users, nil
}
