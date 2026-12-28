package databases

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
	"github.com/darkraise/darkpanel/internal/modules/docker/autoupdate"
	"github.com/darkraise/darkpanel/internal/modules/docker/compose"
	"github.com/darkraise/darkpanel/internal/modules/docker/update"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

const (
	timeFormat     = "2006-01-02T15:04:05.000000000Z"
	createTimeout  = 15 * time.Minute
	effectPrefix   = ID + ".instance:"
	lockKeyPrefix  = "compose:"
	minPort        = 1024
	maxPort        = 65535
	minMemoryMiB   = 256
	maxMemoryMiB   = 64 * 1024
	mysqlUserChars = 32
	// maxSQLOutput bounds what a statement's output may hold in memory.
	maxSQLOutput = 1 << 20
)

var (
	namePattern  = lazyregexp.New(`^[a-z0-9][a-z0-9-]{0,30}$`)
	identPattern = lazyregexp.New(`^[a-z_][a-z0-9_]{0,62}$`)
)

// The names an engine keeps for itself: its superuser and system databases.
var (
	reservedOwners = map[string][]string{
		EnginePostgres: {"postgres", "public"},
		EngineMySQL:    {"root", "mysql", "sys"},
	}
	reservedDatabases = map[string][]string{
		EnginePostgres: {"postgres", "template0", "template1"},
		EngineMySQL:    {"mysql", "sys", "information_schema", "performance_schema"},
	}
)

// Instance is a managed database instance, as the backups module and the
// module's own actions use it. SuperPassword is set only by LoadInstance.
type Instance struct {
	Name, Engine, Major, Container, DataPath string
	SuperPassword                            string
	AutoUpdateStart, AutoUpdateEnd           string
}

// record is an instance's row without its sealed password.
type record struct {
	Name      string `json:"name"`
	Engine    string `json:"engine"`
	Major     string `json:"major"`
	Port      int    `json:"loopbackPort,omitempty"`
	MemoryMiB int    `json:"memoryMiB,omitempty"`
	CreatedAt string `json:"createdAt"`
}

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func superAD(name string) string { return "databases_instances.super_password_ct." + name }

func instanceOf(name, engine, major, start, end string) Instance {
	m, _ := majorOf(engine, major)
	return Instance{Name: name, Engine: engine, Major: major, Container: projectName(name), DataPath: m.DataPath,
		AutoUpdateStart: start, AutoUpdateEnd: end}
}

// LoadInstance returns instance name with its superuser password opened,
// or not_found.
func LoadInstance(ctx context.Context, db *store.DB, sealer core.Sealer, name string) (Instance, error) {
	var engine, major, start, end string
	var ct []byte
	err := db.Read().QueryRowContext(ctx, `SELECT engine, major, auto_update_start, auto_update_end, super_password_ct
		FROM databases_instances WHERE name = ?`, name).Scan(&engine, &major, &start, &end, &ct)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return Instance{}, errcode.New(errcode.NotFound, "no database instance "+name)
	case err != nil:
		return Instance{}, fmt.Errorf("databases: read instance %s: %w", name, err)
	}
	pw, err := sealer.Open(superAD(name), ct)
	if err != nil {
		return Instance{}, fmt.Errorf("databases: open the superuser password of %s: %w", name, err)
	}
	inst := instanceOf(name, engine, major, start, end)
	inst.SuperPassword = string(pw)
	return inst, nil
}

// ListInstances returns every instance by name, without passwords.
func ListInstances(ctx context.Context, db *store.DB) ([]Instance, error) {
	rows, err := db.Read().QueryContext(ctx,
		"SELECT name, engine, major, auto_update_start, auto_update_end FROM databases_instances ORDER BY name")
	if err != nil {
		return nil, fmt.Errorf("databases: list instances: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Instance
	for rows.Next() {
		var name, engine, major, start, end string
		if err := rows.Scan(&name, &engine, &major, &start, &end); err != nil {
			return nil, fmt.Errorf("databases: list instances: %w", err)
		}
		out = append(out, instanceOf(name, engine, major, start, end))
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("databases: list instances: %w", err)
	}
	return out, nil
}

// VolumeInstance is the instance whose data volume is volume and when it was
// created; name is "" for any other volume, one a removed instance left
// included.
func VolumeInstance(ctx context.Context, db *store.DB, volume string) (name string, created time.Time, err error) {
	name, ok := volumeInstance(volume)
	if !ok {
		return "", time.Time{}, nil
	}
	r, err := loadRecord(ctx, db.Read(), name)
	if err != nil || r == nil {
		return "", time.Time{}, err
	}
	if created, err = time.Parse(timeFormat, r.CreatedAt); err != nil {
		return "", time.Time{}, fmt.Errorf("databases: read when instance %s was created: %w", name, err)
	}
	return name, created, nil
}

// RecordDump records that a backup run dumped instance whole at at.
func RecordDump(ctx context.Context, tx *sql.Tx, instance string, at time.Time) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO databases_dumps (instance, at) VALUES (?, ?)
		ON CONFLICT (instance) DO UPDATE SET at = excluded.at`, instance, at.UTC().Format(timeFormat)); err != nil {
		return fmt.Errorf("databases: record the dump of %s: %w", instance, err)
	}
	return nil
}

func loadRecord(ctx context.Context, q querier, name string) (*record, error) {
	r := record{Name: name}
	err := q.QueryRowContext(ctx, `SELECT engine, major, loopback_port, memory_mib, created_at
		FROM databases_instances WHERE name = ?`, name).Scan(&r.Engine, &r.Major, &r.Port, &r.MemoryMiB, &r.CreatedAt)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("databases: read instance %s: %w", name, err)
	}
	return &r, nil
}

// portOwner is the instance that publishes port, "" when none does.
func portOwner(ctx context.Context, q querier, port int) (string, error) {
	var name string
	err := q.QueryRowContext(ctx, "SELECT name FROM databases_instances WHERE loopback_port = ? ORDER BY name LIMIT 1", port).Scan(&name)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("databases: read the instance of port %d: %w", port, err)
	}
	return name, nil
}

// doc is the state document of an instance's effect: its record, or null
// for no instance.
func doc(r *record) core.StateDoc {
	if r == nil {
		return core.StateDoc{State: json.RawMessage("null")}
	}
	b, _ := json.Marshal(r)
	return core.StateDoc{State: b}
}

func resource(name string) string { return effectPrefix + name }

func fieldRefusal(code errcode.Code, path, msg string) error {
	return core.Definite(&errcode.Error{Code: code, Detail: msg, Fields: []errcode.FieldError{{Path: path, Message: msg}}})
}

func invalid(path, msg string) error { return fieldRefusal(errcode.InvalidInput, path, msg) }

func refuse(code errcode.Code, format string, args ...any) error {
	return core.Definite(errcode.New(code, fmt.Sprintf(format, args...)))
}

// instanceLockKeys is the LockKeysFor of every instance action: the
// instance's Compose project.
func instanceLockKeys(input json.RawMessage) ([]string, error) {
	var in struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(input, &in); err != nil {
		return nil, invalid("/name", "the input names no instance")
	}
	if !namePattern.MatchString(in.Name) {
		return nil, invalid("/name", "an instance name is 1 to 31 lower case letters, digits and hyphens, and starts with a letter or digit")
	}
	return []string{lockKeyPrefix + projectName(in.Name)}, nil
}

const passwordAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

// newPassword is 32 random letters and digits: about 190 bits, and safe to
// write unquoted into an environment file, a URL and a SQL string.
func newPassword() (string, error) {
	n := big.NewInt(int64(len(passwordAlphabet)))
	out := make([]byte, 32)
	for i := range out {
		k, err := rand.Int(rand.Reader, n)
		if err != nil {
			return "", fmt.Errorf("databases: generate a password: %w", err)
		}
		out[i] = passwordAlphabet[k.Int64()]
	}
	return string(out), nil
}

// sqlSecret is pw as a SQL string literal. The module's passwords are
// letters and digits, so the literal needs no escaping; anything else is
// refused, never quoted.
func sqlSecret(pw string) (string, error) {
	if pw == "" || strings.Trim(pw, passwordAlphabet) != "" {
		return "", errors.New("databases: a password to write into a statement is not letters and digits")
	}
	return "'" + pw + "'", nil
}

// limitedBuffer keeps the first max bytes written to it.
type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := b.max - b.buf.Len(); room > 0 {
		b.buf.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

// pgUnlogged goes before a PostgreSQL script that holds a secret. The server
// writes a failing statement's text to its log, which is the container's
// log and readable through the docker module; with these settings it writes
// none of the session's statements.
const pgUnlogged = "SET log_statement = 'none'; SET log_min_duration_statement = -1; SET log_min_error_statement = 'panic';\n"

// execSQL runs stmt in inst's container as the engine's superuser and
// returns what it printed. PostgreSQL reads it with psql, which stops at the
// first error and takes vars as its variables, so a statement names an
// identifier as :"name" and never by pasting it. MySQL takes no variables:
// its statements quote identifiers that match identPattern, and the
// superuser password travels in the exec's environment.
func execSQL(ctx context.Context, api Execer, inst Instance, db, stmt string, vars map[string]string) ([]byte, error) {
	return execScript(ctx, api, inst, db, stmt, vars)
}

// execScript is execSQL for a statement that holds secrets, which are
// taken out of the error of a statement that fails: both clients print the
// failing statement.
func execScript(ctx context.Context, api Execer, inst Instance, db, stmt string, vars map[string]string, secrets ...string) ([]byte, error) {
	return execUpTo(ctx, api, inst, maxSQLOutput, db, stmt, vars, secrets...)
}

// notReady is what the clients print when the engine let them in to run nothing,
// since it starts, stops or recovers.
var notReady = lazyregexp.New(`(?m)^psql: error: connection to server .* failed: (?:FATAL:\s+the database system is |No such file or directory|Connection refused)|` +
	`^ERROR 2002 \(HY000\)`)

// whyNoExec says why Docker runs nothing in an instance's container, from the
// conflict it answered.
func whyNoExec(err error) string {
	switch text := err.Error(); {
	case strings.Contains(text, "is paused"):
		return "is paused; resume its container with docker unpause on the host"
	case strings.Contains(text, "is restarting"):
		return "takes no connections now, as its container restarts; try again in a moment"
	}
	return "is not running; start it"
}

// execUpTo is execScript with a limit of its own: an answer is cut after
// limit bytes.
func execUpTo(ctx context.Context, api Execer, inst Instance, limit int, db, stmt string, vars map[string]string, secrets ...string) ([]byte, error) {
	var ec dockerapi.ExecCreate
	switch inst.Engine {
	case EnginePostgres:
		if db == "" {
			db = "postgres"
		}
		cmd := []string{"psql", "-X", "-q", "-A", "-t", "-v", "ON_ERROR_STOP=1", "-U", "postgres", "-d", db}
		for _, k := range slices.Sorted(maps.Keys(vars)) {
			cmd = append(cmd, "-v", k+"="+vars[k])
		}
		ec = dockerapi.ExecCreate{Cmd: cmd, User: "postgres", Env: pgSession(inst), AttachStdin: true}
		if len(secrets) > 0 {
			stmt = pgUnlogged + stmt
		}
	case EngineMySQL:
		if len(vars) > 0 {
			return nil, errors.New("databases: a MySQL statement takes no variables")
		}
		cmd := []string{"mysql", "--batch", "--skip-column-names", "-u", "root"}
		if db != "" {
			cmd = append(cmd, db)
		}
		ec = dockerapi.ExecCreate{Cmd: cmd, Env: []string{"MYSQL_PWD=" + inst.SuperPassword}, AttachStdin: true}
		secrets = append(secrets, inst.SuperPassword)
	default:
		return nil, fmt.Errorf("databases: instance %s has the unknown engine %q", inst.Name, inst.Engine)
	}
	out := limitedBuffer{max: limit}
	code, tail, err := attach(ctx, api, inst, ec, strings.NewReader(stmt), &out)
	if dockerapi.IsConflict(err) {
		return nil, errcode.New(errcode.DatabasesNotReady, "instance "+inst.Name+" "+whyNoExec(err))
	}
	if code != 0 && notReady.MatchString(string(tail)) {
		return nil, errcode.New(errcode.DatabasesNotReady, "instance "+inst.Name+" takes no connections now, as while it starts or stops; try again in a moment")
	}
	if err != nil {
		return nil, fmt.Errorf("databases: run a statement in %s: %w", inst.Container, err)
	}
	if code != 0 {
		return nil, errcode.New(errcode.DatabasesEngineRefused,
			fmt.Sprintf("a statement in %s failed with exit status %d: %s", inst.Container, code, redact(tail, secrets)))
	}
	return out.buf.Bytes(), nil
}

// attach runs ec in inst's container. A command that ended before its input
// did, as one that cannot sign in does, is told by its exit code alone.
func attach(ctx context.Context, api Execer, inst Instance, ec dockerapi.ExecCreate, stdin io.Reader, stdout io.Writer) (exitCode int, stderrTail []byte, err error) {
	code, tail, err := api.ExecAttach(ctx, inst.Container, ec, stdin, stdout)
	if errors.Is(err, dockerapi.ErrInputLeft) {
		err = nil
	}
	return code, tail, err
}

func redact(text []byte, secrets []string) string {
	s := strings.TrimSpace(string(text))
	for _, secret := range secrets {
		if secret != "" {
			s = strings.ReplaceAll(s, secret, "[redacted]")
		}
	}
	return s
}

// CreateInput is the input of databases.instance.create.
type CreateInput struct {
	Name         string `json:"name" jsonschema:"pattern=^[a-z0-9][a-z0-9-]{0\\,30}$" jsonschema_description:"The instance's name: lower case letters, digits and hyphens."`
	Engine       string `json:"engine" jsonschema:"enum=postgres,enum=mysql" jsonschema_description:"The database engine."`
	Major        string `json:"major" jsonschema:"minLength=1,maxLength=8" jsonschema_description:"The engine's release series, such as 17 or 8.4."`
	Database     string `json:"database" jsonschema:"pattern=^[a-z_][a-z0-9_]{0\\,62}$" jsonschema_description:"The first database."`
	Owner        string `json:"owner" jsonschema:"pattern=^[a-z_][a-z0-9_]{0\\,62}$" jsonschema_description:"The user that owns the first database; its password is generated."`
	LoopbackPort int    `json:"loopbackPort,omitempty" jsonschema:"minimum=1024,maximum=65535" jsonschema_description:"Publish the instance on this port of 127.0.0.1; not published when omitted."`
	MemoryMiB    int    `json:"memoryMiB,omitempty" jsonschema:"minimum=256,maximum=65536" jsonschema_description:"The container's memory limit in MiB, 256 to 65536; unlimited when omitted."`
}

// CreateOutput is the output of databases.instance.create: the owner's
// credentials, which are stored nowhere and reach the caller once.
type CreateOutput struct {
	ConnectionString string `json:"connectionString" secret:"true" jsonschema_description:"How a container on the darkpanel-data network connects as the owner."`
	Password         string `json:"password" secret:"true" jsonschema_description:"The owner's generated password."`
}

func (m module) instanceActions() []core.ActionDef {
	return []core.ActionDef{
		core.DefineMutating[CreateInput, CreateOutput](core.ActionSpec{
			Name: ID + ".instance.create", Version: 1, Class: core.ClassCompensable, Side: core.SideAgent,
			Summary: "Create a database instance with its first database and owner; the owner's password is in the " +
				"completed change's output, taken once.",
			LockKeysFor: instanceLockKeys, LockKeyPrefixes: []string{lockKeyPrefix},
			MinScope: core.ScopeAdmin, UndoStepUp: true, ApplyTimeout: createTimeout, LongRunning: true,
		}, create{m: m}),
	}
}

type create struct{ m module }

// check validates in against the engines and the host, and returns the
// record the instance would have.
func (h create) check(ctx context.Context, env core.Env, in CreateInput) (record, error) {
	if err := h.m.available(ctx, env); err != nil {
		return record{}, err
	}
	if err := h.m.composeRuns(); err != nil {
		return record{}, err
	}
	if !namePattern.MatchString(in.Name) {
		return record{}, invalid("/name", "an instance name is 1 to 31 lower case letters, digits and hyphens, and starts with a letter or digit")
	}
	if _, ok := engineOf(in.Engine); !ok {
		return record{}, invalid("/engine", "the engine is postgres or mysql")
	}
	if _, ok := majorOf(in.Engine, in.Major); !ok {
		return record{}, invalid("/major", fmt.Sprintf("%s %q is not offered; choose one of %s", in.Engine, in.Major, offeredMajors(in.Engine)))
	}
	for _, f := range []struct {
		path, value string
		reserved    []string
	}{{"/database", in.Database, reservedDatabases[in.Engine]}, {"/owner", in.Owner, reservedOwners[in.Engine]}} {
		switch {
		case !identPattern.MatchString(f.value):
			return record{}, invalid(f.path, "1 to 63 lower case letters, digits and underscores, starting with a letter or underscore")
		case slices.Contains(f.reserved, f.value), in.Engine == EnginePostgres && strings.HasPrefix(f.value, "pg_"):
			return record{}, invalid(f.path, f.value+" is a name "+in.Engine+" keeps for itself")
		}
	}
	if in.Engine == EngineMySQL && len(in.Owner) > mysqlUserChars {
		return record{}, invalid("/owner", "a MySQL user name is at most "+strconv.Itoa(mysqlUserChars)+" characters")
	}
	if in.MemoryMiB != 0 && (in.MemoryMiB < minMemoryMiB || in.MemoryMiB > maxMemoryMiB) {
		return record{}, invalid("/memoryMiB", "the memory limit is 256 MiB to 64 GiB")
	}
	if in.LoopbackPort != 0 && (in.LoopbackPort < minPort || in.LoopbackPort > maxPort) {
		return record{}, invalid("/loopbackPort", "the loopback port is 1024 to 65535")
	}

	q := env.DB.Read()
	now, err := loadRecord(ctx, q, in.Name)
	if err != nil {
		return record{}, err
	}
	if now != nil {
		return record{}, invalid("/name", "database instance "+in.Name+" already exists")
	}
	d := h.m.d.docker
	switch _, err := d.InspectVolume(ctx, volumeName(in.Name)); {
	case err == nil:
		return record{}, refuse(errcode.DatabasesVolumeExists,
			"the volume %s exists: a new instance would start on its data without knowing its superuser password; "+
				"delete the volume or choose another name", volumeName(in.Name))
	case !dockerapi.IsNotFound(err):
		return record{}, fmt.Errorf("databases: look for volume %s: %w", volumeName(in.Name), err)
	}
	switch _, err := d.InspectContainer(ctx, projectName(in.Name)); {
	case err == nil:
		return record{}, invalid("/name", "a container named "+projectName(in.Name)+" already exists")
	case !dockerapi.IsNotFound(err):
		return record{}, fmt.Errorf("databases: look for container %s: %w", projectName(in.Name), err)
	}
	switch n, err := d.InspectNetwork(ctx, compose.DataNetwork); {
	case err == nil && n.Labels[core.LabelModule] != ID:
		return record{}, refuse(errcode.DockerOwned,
			"a network named %s exists that Darkpanel did not create; remove or rename it", compose.DataNetwork)
	case err != nil && !dockerapi.IsNotFound(err):
		return record{}, fmt.Errorf("databases: look for network %s: %w", compose.DataNetwork, err)
	}
	if in.LoopbackPort != 0 {
		owner, err := portOwner(ctx, q, in.LoopbackPort)
		switch {
		case err != nil:
			return record{}, err
		case owner != "":
			return record{}, invalid("/loopbackPort", fmt.Sprintf("port %d is instance %s's", in.LoopbackPort, owner))
		case !h.m.d.portFree(in.LoopbackPort):
			return record{}, invalid("/loopbackPort", fmt.Sprintf("port %d is in use on this host", in.LoopbackPort))
		}
	}
	return record{Name: in.Name, Engine: in.Engine, Major: in.Major, Port: in.LoopbackPort, MemoryMiB: in.MemoryMiB}, nil
}

func (h create) Plan(ctx context.Context, env core.Env, in CreateInput) (core.PlanOutcome, error) {
	r, err := h.check(ctx, env, in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	m, _ := majorOf(r.Engine, r.Major)
	dir := h.m.d.treeDir + "/" + r.Name
	container := "container " + projectName(r.Name) + " from " + m.Image() + " on network " + compose.DataNetwork
	if r.Port != 0 {
		container += ", published on 127.0.0.1:" + strconv.Itoa(r.Port)
	}
	if r.MemoryMiB != 0 {
		container += ", limited to " + strconv.Itoa(r.MemoryMiB) + " MiB"
	}
	diff := []core.DiffLine{
		{Op: "+", Text: dir + "/" + composeFileName},
		{Op: "+", Text: dir + "/" + envFileName + ", holding the generated superuser password"},
		{Op: "+", Text: container},
		{Op: "+", Text: "volume " + volumeName(r.Name) + " at " + m.DataPath},
		{Op: "+", Text: "database " + in.Database + " owned by the new user " + in.Owner +
			"; its generated password is shown once, when the change completes"},
		{Op: " ", Text: "an undo removes the container and these files and keeps the data volume " + volumeName(r.Name)},
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%s\x00%s\x00%d\x00%d\x00%s\x00%s", r.Name, r.Engine, r.Major, r.Port, r.MemoryMiB, in.Database, in.Owner))
	return core.PlanOutcome{Diff: diff, StateHash: hex.EncodeToString(sum[:])}, nil
}

func (h create) Apply(ctx context.Context, env core.Env, in CreateInput) (CreateOutput, error) {
	work, cancel := context.WithTimeout(ctx, h.m.d.createWait)
	defer cancel()
	r, err := h.check(ctx, env, in)
	if err != nil {
		return CreateOutput{}, err
	}
	r.CreatedAt = env.Clock.Now().UTC().Format(timeFormat)
	super, err := h.m.d.password()
	if err != nil {
		return CreateOutput{}, core.Definite(err)
	}
	ownerPassword, err := h.m.d.password()
	if err != nil {
		return CreateOutput{}, core.Definite(err)
	}
	ct, err := env.Sealer.Seal(superAD(r.Name), []byte(super))
	if err != nil {
		return CreateOutput{}, core.Definite(fmt.Errorf("databases: seal the superuser password of %s: %w", r.Name, err))
	}
	after := doc(&r)
	seq, err := env.Effects.Intend(ctx, core.Effect{
		Kind: core.EffectModify, Resource: resource(r.Name), Local: true, InverseLocal: true, Before: doc(nil), After: &after,
	}, nil)
	if err != nil {
		return CreateOutput{}, err
	}
	// The record goes first: from here on an instance with this name exists,
	// so a create that is cut off can be undone or removed by name.
	if err := env.DB.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO databases_instances (name, engine, major, loopback_port, memory_mib,
			super_password_ct, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`, r.Name, r.Engine, r.Major, r.Port, r.MemoryMiB, ct, r.CreatedAt)
		return err
	}); err != nil {
		return CreateOutput{}, fmt.Errorf("databases: record instance %s: %w", r.Name, err)
	}
	inst := instanceOf(r.Name, r.Engine, r.Major, "", "")
	inst.SuperPassword = super
	if err := h.m.start(work, env, r, inst, in, ownerPassword); err != nil {
		return CreateOutput{}, h.m.abandon(work, env, r, err)
	}
	if err := env.Effects.Made(ctx, seq, resource(r.Name), after); err != nil {
		return CreateOutput{}, err
	}
	e, _ := engineOf(r.Engine)
	scheme := "postgresql"
	if r.Engine == EngineMySQL {
		scheme = "mysql"
	}
	return CreateOutput{
		ConnectionString: fmt.Sprintf("%s://%s:%s@%s:%d/%s", scheme, in.Owner, ownerPassword, inst.Container, e.port, in.Database),
		Password:         ownerPassword,
	}, nil
}

// start writes the instance's files, starts its project, waits for it to
// be healthy and creates the first database and its owner.
func (m module) start(ctx context.Context, env core.Env, r record, inst Instance, in CreateInput, ownerPassword string) error {
	file, err := renderCompose(r)
	if err != nil {
		return err
	}
	tree, err := env.Files.Tree(m.d.treeDir)
	if err != nil {
		return fmt.Errorf("databases: open %s: %w", m.d.treeDir, err)
	}
	if err := tree.MkdirAll(r.Name, instanceDirMode); err != nil {
		return fmt.Errorf("databases: create the directory of %s: %w", r.Name, err)
	}
	if err := tree.WriteFile(r.Name+"/"+envFileName, renderEnv(r.Engine, inst.SuperPassword), envMode); err != nil {
		return fmt.Errorf("databases: write %s of %s: %w", envFileName, r.Name, err)
	}
	if err := tree.WriteFile(r.Name+"/"+composeFileName, file, composeMode); err != nil {
		return fmt.Errorf("databases: write %s of %s: %w", composeFileName, r.Name, err)
	}
	if err := m.ensureNetwork(ctx); err != nil {
		return err
	}
	if err := m.compose(ctx, env, r.Name, "up", "-d", "--no-build"); err != nil {
		return err
	}
	if err := m.waitHealthy(ctx, inst.Container); err != nil {
		return err
	}
	return createFirst(ctx, m.d.docker, inst, in.Database, in.Owner, ownerPassword)
}

// ensureNetwork creates the shared network when it is missing, labelled as
// the module's so the docker module shows and protects it as owned.
func (m module) ensureNetwork(ctx context.Context) error {
	d := m.d.docker
	_, err := d.InspectNetwork(ctx, compose.DataNetwork)
	if err == nil {
		return nil
	}
	if !dockerapi.IsNotFound(err) {
		return fmt.Errorf("databases: look for network %s: %w", compose.DataNetwork, err)
	}
	_, err = d.CreateNetwork(ctx, dockerapi.NetworkCreate{
		Name: compose.DataNetwork, Driver: "bridge", Labels: map[string]string{core.LabelModule: ID},
	})
	if err != nil {
		// Another instance's create may have made it meanwhile.
		if _, again := d.InspectNetwork(ctx, compose.DataNetwork); again == nil {
			return nil
		}
		return fmt.Errorf("databases: create network %s: %w", compose.DataNetwork, err)
	}
	return nil
}

// compose runs a Compose verb on instance name's project.
func (m module) compose(ctx context.Context, env core.Env, name string, verb ...string) error {
	return update.Compose(ctx, m.updateDeps(env), m.project(name), verb...)
}

// waitHealthy waits until the container's healthcheck passes.
func (m module) waitHealthy(ctx context.Context, container string) error {
	deadline := time.Now().Add(m.d.healthWait)
	for {
		c, err := m.d.docker.InspectContainer(ctx, container)
		switch {
		case err != nil:
			return fmt.Errorf("databases: inspect container %s: %w", container, err)
		case c.State.Health != nil && c.State.Health.Status == "healthy":
			return nil
		case !c.State.Running && !c.State.Restarting:
			return errcode.New(errcode.Unavailable, fmt.Sprintf("container %s stopped with exit status %d before it was healthy; "+
				"its log says why: docker logs %s", container, c.State.ExitCode, container))
		}
		if !time.Now().Before(deadline) {
			return errcode.New(errcode.Unavailable, fmt.Sprintf("container %s was not healthy within %s; its log says why: docker logs %s",
				container, core.InWords(m.d.healthWait), container))
		}
		t := time.NewTimer(m.d.healthPoll)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
}

// createFirst creates the instance's first database and the user that owns
// it. The names match identPattern.
func createFirst(ctx context.Context, api Execer, inst Instance, db, owner, password string) error {
	lit, err := sqlSecret(password)
	if err != nil {
		return err
	}
	var stmt string
	var vars map[string]string
	if inst.Engine == EnginePostgres {
		vars = map[string]string{"db": db, "owner": owner}
		stmt = `CREATE ROLE :"owner" LOGIN PASSWORD ` + lit + `;
CREATE DATABASE :"db";
REVOKE CONNECT, TEMPORARY ON DATABASE :"db" FROM PUBLIC;
ALTER DATABASE :"db" OWNER TO :"owner";
REVOKE CONNECT, TEMPORARY ON DATABASE postgres, template1 FROM PUBLIC;
`
	} else {
		stmt = "CREATE DATABASE `" + db + "`;\n" +
			"CREATE USER '" + owner + "'@'%' IDENTIFIED BY " + lit + ";\n" +
			mysqlGrant(AccessOwner, db, owner)
	}
	_, err = execScript(ctx, api, inst, "", stmt, vars, password)
	return err
}

// abandon ends a create that failed after its record was written. Before
// the data volume exists nothing of the instance is worth keeping, so its
// files, container and record go and the name is free again. Once the
// volume exists the instance stays as it is: the volume's superuser
// password is only in the record, and the operator undoes the change or
// removes the instance.
func (m module) abandon(ctx context.Context, env core.Env, r record, cause error) error {
	kept := "instance " + r.Name + " is kept: undo this change or remove the instance"
	if ctx.Err() != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return errcode.Wrap(errcode.DeadlineExceeded, cause, fmt.Sprintf("the create did not finish within %s; %s", core.InWords(m.d.createWait), kept))
		}
		return cause
	}
	if _, err := m.d.docker.InspectVolume(ctx, volumeName(r.Name)); !dockerapi.IsNotFound(err) {
		return explained(env, cause, "instance "+r.Name+" is kept with its data volume: undo this change or remove the instance")
	}
	if err := m.remove(ctx, env, r.Name); err != nil {
		env.Log.Error("databases: remove what a failed create left", "instance", r.Name, "error", err)
		return explained(env, cause, "what it left could not be removed, so "+kept)
	}
	// The Compose command of cause reads files that are gone now. Compose pulls
	// the image before it makes the volume, which is what fails most often.
	e := errcode.From(cause)
	what, _, ok := strings.Cut(e.Detail, update.SeeWhy)
	if !ok {
		return cause
	}
	major, _ := majorOf(r.Engine, r.Major)
	if _, err := m.d.docker.InspectImage(ctx, major.Image()); dockerapi.IsNotFound(err) {
		what += " and its image was not pulled" + update.SeeWhy + update.HostCommand([]string{"pull", major.Image()})
	}
	return errcode.New(e.Code, what)
}

// explained is cause with what became of the instance added to its detail,
// which is all that a change's error shows.
func explained(env core.Env, cause error, what string) error {
	e := errcode.From(cause)
	if e.Code == errcode.Internal {
		// The detail of an internal error is never shown.
		env.Log.Error("databases: a create failed", "error", cause)
		return errcode.Wrap(errcode.Unavailable, cause, "the create failed, and the agent's log on the host says why; "+what)
	}
	return errcode.Wrap(e.Code, cause, e.Detail+"; "+what)
}

// remove takes instance name off the host except for its data volume:
// the project's containers, its files and its record.
func (m module) remove(ctx context.Context, env core.Env, name string) error {
	if err := m.down(ctx, env, name); err != nil {
		return err
	}
	return m.forget(ctx, env, name)
}

// composed reports whether instance name has its Compose file.
func (m module) composed(env core.Env, name string) (bool, error) {
	tree, err := env.Files.Tree(m.d.treeDir)
	if err != nil {
		return false, fmt.Errorf("databases: open %s: %w", m.d.treeDir, err)
	}
	switch _, err := tree.Stat(name + "/" + composeFileName); {
	case err == nil:
		return true, nil
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	default:
		return false, fmt.Errorf("databases: look for %s of %s: %w", composeFileName, name, err)
	}
}

// takesDown reports whether Compose has to take instance name's project down:
// it can read its file, and there is a container. Without one nothing of the
// project is left that down removes, and it goes also where Compose cannot run.
func (m module) takesDown(ctx context.Context, env core.Env, name string) (bool, error) {
	composed, err := m.composed(env, name)
	if err != nil || !composed {
		return false, err
	}
	project := projectName(name)
	list, err := m.d.docker.ListContainers(ctx, dockerapi.ListContainersOptions{
		All: true, Filters: dockerapi.Filters{"label": {projectLabel + "=" + project}},
	})
	if err != nil {
		return false, dockerFailure("list", "the containers of project", project, err)
	}
	return len(list) > 0, nil
}

// down stops and removes instance name's container and keeps everything
// else. Compose does it while the instance's Compose file is there. Without
// the file Compose has nothing to read, so the container is stopped and
// removed through the Docker API, and only when its project label says it is
// the instance's.
func (m module) down(ctx context.Context, env core.Env, name string) error {
	container := projectName(name)
	composed, err := m.takesDown(ctx, env, name)
	if err != nil {
		return err
	}
	if composed {
		if err := m.compose(ctx, env, name, "down"); err != nil {
			return err
		}
	}
	c, err := m.d.docker.InspectContainer(ctx, container)
	switch {
	case dockerapi.IsNotFound(err):
		return nil
	case err != nil:
		return dockerFailure("look for", "container", container, err)
	case composed:
		return errcode.New(errcode.Unavailable, "container "+container+" is still there after docker compose down")
	case c.Config.Labels[projectLabel] != container:
		return errcode.New(errcode.Unavailable, fmt.Sprintf("the container named %s is not labelled as that of instance %s, "+
			"so it is left alone; remove that container on the host, then run this again", container, name))
	}
	if _, err := m.d.docker.StopContainer(ctx, container, stopTimeout); err != nil && !dockerapi.IsNotFound(err) {
		return dockerFailure("stop", "container", container, err)
	}
	if err := m.d.docker.RemoveContainer(ctx, container, dockerapi.RemoveContainerOptions{}); err != nil && !dockerapi.IsNotFound(err) {
		return dockerFailure("remove", "container", container, err)
	}
	return nil
}

// forget removes instance name's files and its record, the sealed superuser
// password included.
func (m module) forget(ctx context.Context, env core.Env, name string) error {
	tree, err := env.Files.Tree(m.d.treeDir)
	if err != nil {
		return fmt.Errorf("databases: open %s: %w", m.d.treeDir, err)
	}
	if err := tree.RemoveAll(name); err != nil {
		return fmt.Errorf("databases: remove the files of %s: %w", name, err)
	}
	if err := env.DB.Write(ctx, func(tx *sql.Tx) error {
		if err := autoupdate.Forget(ctx, tx, projectName(name)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM databases_dumps WHERE instance = ?", name); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM databases_instances WHERE name = ?", name)
		return err
	}); err != nil {
		return fmt.Errorf("databases: delete the record of %s: %w", name, err)
	}
	return nil
}

func (h create) Verify(ctx context.Context, env core.Env, in CreateInput, _ CreateOutput) error {
	r, err := loadRecord(ctx, env.DB.Read(), in.Name)
	if err != nil {
		return err
	}
	if r == nil {
		return fmt.Errorf("databases: instance %s is not recorded", in.Name)
	}
	c, err := h.m.d.docker.InspectContainer(ctx, projectName(in.Name))
	if err != nil {
		return fmt.Errorf("databases: inspect container %s: %w", projectName(in.Name), err)
	}
	if !c.State.Running || c.State.Health == nil || c.State.Health.Status != "healthy" {
		return fmt.Errorf("databases: container %s is not running healthy", projectName(in.Name))
	}
	return nil
}

func (h create) Observe(ctx context.Context, env core.Env, e core.Effect) (core.Observation, error) {
	r, err := loadRecord(ctx, env.DB.Read(), strings.TrimPrefix(e.Resource, effectPrefix))
	if err != nil {
		return core.Observation{}, err
	}
	return core.Observation{Current: doc(r), Resource: e.Resource, Matches: 1, Exclusive: true}, nil
}

// Inverse undoes a create: the container, files and record go, the data
// volume stays.
func (h create) Inverse(ctx context.Context, env core.Env, e core.Effect) (core.InverseResult, error) {
	return core.InverseResult{}, h.m.remove(ctx, env, strings.TrimPrefix(e.Resource, effectPrefix))
}
