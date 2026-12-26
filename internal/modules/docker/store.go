package docker

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/modules/docker/autoupdate"
	"github.com/darkraise/darkpanel/internal/modules/docker/compose"
)

//go:embed migrations/agent/*.sql
var migrationsFS embed.FS

// agentMigrations returns the module's agent-side migrations, the value of
// Manifest.Migrations[core.SideAgent].
func agentMigrations() fs.FS {
	sub, err := fs.Sub(migrationsFS, "migrations/agent")
	if err != nil {
		// fs.Sub fails only for an invalid path, and this one is a constant.
		panic(err)
	}
	return sub
}

// projectTimeFormat is the fixed-width form of every stored time, so times
// compare as text.
const projectTimeFormat = "2006-01-02T15:04:05.000000000Z"

const (
	projectLabelName     = "com.docker.compose.project"
	projectLabelDir      = "com.docker.compose.project.working_dir"
	projectLabelFiles    = "com.docker.compose.project.config_files"
	projectLabelEnvFiles = "com.docker.compose.project.environment_file"
)

const projectColumns = "name, directory, files_json, env_files_json, profiles_json, run_hash, first_seen, last_run"

// projectRow is one docker_projects row.
type projectRow struct {
	Name, Directory           string
	Files, EnvFiles, Profiles []string
	RunHash                   string
	FirstSeen                 time.Time
	LastRun                   time.Time // zero before the first run
	// Made is when the container was made that the directory and files were read
	// from, in Unix seconds, 0 while all containers of the project agree on them.
	Made int64
	// Ran are the directory and files of the up that RunHash is of, nil when they
	// are the row's.
	Ran *projectPaths
}

// projectRun is what run_hash holds after the hash and a space, for the few rows
// that have it. A release that does not know it reads the whole as another hash,
// so to it the files changed since the last run, which holds.
type projectRun struct {
	Made int64         `json:"made,omitempty"`
	Ran  *projectPaths `json:"ran,omitempty"`
}

func (p projectRow) run() (string, error) {
	if p.Made == 0 && p.Ran == nil {
		return p.RunHash, nil
	}
	data, err := json.Marshal(projectRun{Made: p.Made, Ran: p.Ran})
	if err != nil {
		return "", fmt.Errorf("docker: encode the run of project %s: %w", p.Name, err)
	}
	return p.RunHash + " " + string(data), nil
}

// loadProject returns the row of project name; ok is false when there is none.
func loadProject(ctx context.Context, db *store.DB, name string) (projectRow, bool, error) {
	p, err := projectScan(db.Read().QueryRowContext(ctx, "SELECT "+projectColumns+" FROM docker_projects WHERE name = ?", name))
	if errors.Is(err, sql.ErrNoRows) {
		return projectRow{}, false, nil
	}
	if err != nil {
		return projectRow{}, false, fmt.Errorf("docker: read project %s: %w", name, err)
	}
	return p, true, nil
}

// ProjectDir returns the directory project name is recorded in; ok is false
// when it is not recorded, or its files are gone.
func ProjectDir(ctx context.Context, db *store.DB, name string) (dir string, ok bool, err error) {
	p, ok, err := loadProject(ctx, db, name)
	if ok && filesGone(os.Lstat, p) {
		return "", false, err
	}
	return p.Directory, ok, err
}

// listProjects returns every recorded project ordered by name.
func listProjects(ctx context.Context, db *store.DB) ([]projectRow, error) {
	rows, err := db.Read().QueryContext(ctx, "SELECT "+projectColumns+" FROM docker_projects ORDER BY name")
	if err != nil {
		return nil, fmt.Errorf("docker: list projects: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []projectRow
	for rows.Next() {
		p, err := projectScan(rows)
		if err != nil {
			return nil, fmt.Errorf("docker: list projects: %w", err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("docker: list projects: %w", err)
	}
	return out, nil
}

// setProjectRun records a run of project name: its profiles, projectRow.run of the
// files that its containers were given last, and the time of the run.
func setProjectRun(ctx context.Context, tx *sql.Tx, name string, profiles []string, run string, at time.Time) error {
	if profiles == nil {
		profiles = []string{}
	}
	stored, err := projectJSON(profiles)
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, "UPDATE docker_projects SET profiles_json = ?, run_hash = ?, last_run = ? WHERE name = ?",
		stored, run, at.UTC().Format(projectTimeFormat), name)
	if err != nil {
		return fmt.Errorf("docker: record run of project %s: %w", name, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("docker: record run of project %s: %w", name, err)
	}
	if n == 0 {
		return fmt.Errorf("docker: record run of project %s: no such project", name)
	}
	return nil
}

// ForgetProject deletes the record of project name, its window for automatic
// updates and its last attempt in the caller's transaction, for the module that
// removed the project or takes its name; nil when there is none. Discovery records the project again while containers of it are left.
func ForgetProject(ctx context.Context, tx *sql.Tx, name string) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM docker_projects WHERE name = ?", name); err != nil {
		return fmt.Errorf("docker: forget project %s: %w", name, err)
	}
	return autoupdate.Forget(ctx, tx, name)
}

// envFiles are the env files that Compose reads for p: those its label names,
// or else the .env in its directory if there is one, which no label names.
func (k dk) envFiles(p projectRow) []string {
	if len(p.EnvFiles) > 0 || p.Directory == "" {
		return p.EnvFiles
	}
	path := filepath.Join(p.Directory, ".env")
	if info, err := k.d.lstat(path); errors.Is(err, fs.ErrNotExist) || err == nil && info.IsDir() {
		return p.EnvFiles
	}
	return []string{path}
}

// configHash is hashFiles over p's files and env files, "" when one cannot be
// read. It says so when there is no env file, so that one which is added later
// shows (see filesChanged).
func (k dk) configHash(p projectRow) string {
	env := k.envFiles(p)
	if len(env) == 0 {
		return k.hashFiles(p.Files, "no env file")
	}
	return k.hashFiles(slices.Concat(p.Files, env), "")
}

// filesChanged reports whether the files of p, of which hash is the configHash
// now, changed since Darkpanel last ran an up of them. Up to v1.0.0-rc.5 a run was
// recorded without the .env that no label names. Whether that one changed since
// is not known then, and it counts as unchanged here.
func (k dk) filesChanged(p projectRow, hash string) bool {
	return p.RunHash != "" && hash != "" && p.RunHash != hash && p.RunHash != k.hashFiles(slices.Concat(p.Files, p.EnvFiles), "")
}

// hashFiles is the hex SHA-256 over the path and the bytes of each of paths, in
// order, and over note; "" when one cannot be read.
func (k dk) hashFiles(paths []string, note string) string {
	h := sha256.New()
	for _, path := range paths {
		// The paths come from container labels, so a FIFO, a device or a
		// huge file there must not stall or exhaust the read.
		if !filepath.IsAbs(path) || filepath.Clean(path) != path {
			return ""
		}
		data, err := k.d.readRegular(path, compose.MaxConfigBytes)
		if err != nil {
			return ""
		}
		// Each length prefix ends one field, so a byte moved from one file
		// to the next changes the hash.
		_, _ = h.Write(binary.BigEndian.AppendUint64(nil, uint64(len(path))))
		_, _ = h.Write([]byte(path))
		_, _ = h.Write(binary.BigEndian.AppendUint64(nil, uint64(len(data))))
		_, _ = h.Write(data)
	}
	_, _ = h.Write([]byte(note))
	return hex.EncodeToString(h.Sum(nil))
}

func projectScan(row interface{ Scan(dest ...any) error }) (projectRow, error) {
	var (
		p                         projectRow
		files, envFiles, profiles string
		firstSeen                 string
		lastRun                   sql.NullString
	)
	if err := row.Scan(&p.Name, &p.Directory, &files, &envFiles, &profiles, &p.RunHash, &firstSeen, &lastRun); err != nil {
		return p, err
	}
	var err error
	hash, run, ok := strings.Cut(p.RunHash, " ")
	if ok {
		var r projectRun
		if err := json.Unmarshal([]byte(run), &r); err != nil {
			return p, fmt.Errorf("project %s: last run: %w", p.Name, err)
		}
		p.RunHash, p.Made, p.Ran = hash, r.Made, r.Ran
	}
	if p.Files, err = projectStrings(files); err != nil {
		return p, fmt.Errorf("project %s: files: %w", p.Name, err)
	}
	if p.EnvFiles, err = projectStrings(envFiles); err != nil {
		return p, fmt.Errorf("project %s: env files: %w", p.Name, err)
	}
	if p.Profiles, err = projectStrings(profiles); err != nil {
		return p, fmt.Errorf("project %s: profiles: %w", p.Name, err)
	}
	if p.FirstSeen, err = time.Parse(projectTimeFormat, firstSeen); err != nil {
		return p, fmt.Errorf("project %s: first seen: %w", p.Name, err)
	}
	if lastRun.Valid {
		if p.LastRun, err = time.Parse(projectTimeFormat, lastRun.String); err != nil {
			return p, fmt.Errorf("project %s: last run: %w", p.Name, err)
		}
	}
	return p, nil
}

// projectStrings decodes a stored JSON array; it is never nil.
func projectStrings(stored string) ([]string, error) {
	out := []string{}
	if err := json.Unmarshal([]byte(stored), &out); err != nil {
		return nil, err
	}
	if out == nil {
		out = []string{}
	}
	return out, nil
}

func projectJSON(values []string) (string, error) {
	data, err := json.Marshal(values)
	if err != nil {
		return "", fmt.Errorf("docker: encode project list: %w", err)
	}
	return string(data), nil
}

// projectSplit splits a comma-separated label value, dropping empty parts;
// it is never nil, so the list is stored as [].
func projectSplit(label string) []string {
	out := []string{}
	for part := range strings.SplitSeq(label, ",") {
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}
