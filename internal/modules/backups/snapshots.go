package backups

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

const (
	// snapshotReadTimeout bounds the restic call of a snapshot read (spec 2.5).
	snapshotReadTimeout = 2 * time.Minute
	snapshotPage        = 200
	lsPage              = 2000
	// maxSnapshotsOutput is the most restic's snapshot list may hold: it is
	// one JSON value, read whole.
	maxSnapshotsOutput = 32 << 20
	// maxLsLine is the longest line of restic ls --json.
	maxLsLine = 1 << 20
	maxLsPath = 4096
)

var snapshotIDPattern = regexp.MustCompile(`^[0-9a-f]{8,64}$`)

// SnapshotListInput is the input of backups.snapshot.list/v1.
type SnapshotListInput struct {
	Repo   string `json:"repo" jsonschema:"minLength=1" jsonschema_description:"The destination id of the host's repository."`
	Cursor string `json:"cursor,omitempty" jsonschema:"maxLength=256" jsonschema_description:"The cursor of the page before; empty for the newest snapshots."`
}

// Snapshot is one snapshot of a repository.
type Snapshot struct {
	ID   string    `json:"id"`
	Time time.Time `json:"time"`
	// Plan is the plan that took the snapshot; empty for a pre-restore one.
	Plan   string `json:"plan,omitempty"`
	Kind   string `json:"kind" jsonschema:"enum=files,enum=volume,enum=db"`
	Source string `json:"source" jsonschema_description:"What was backed up: paths and volumes, a volume, or instance/database."`
	Size   int64  `json:"size" jsonschema_description:"The bytes the snapshot holds."`
	// PreRestoreOf is the plan whose restore took this snapshot of the
	// target before overwriting it.
	PreRestoreOf string `json:"preRestoreOf,omitempty"`
}

// SnapshotList is the output of backups.snapshot.list/v1: at most 200
// snapshots, newest first.
type SnapshotList struct {
	Snapshots []Snapshot `json:"snapshots"`
	Cursor    string     `json:"cursor,omitempty" jsonschema_description:"Pass it to read the next page; absent on the last one."`
}

// SnapshotLsInput is the input of backups.snapshot.ls/v1.
type SnapshotLsInput struct {
	Repo     string `json:"repo" jsonschema:"minLength=1" jsonschema_description:"The destination id of the host's repository."`
	Snapshot string `json:"snapshot" jsonschema:"pattern=^[0-9a-f]{8\\,64}$" jsonschema_description:"The snapshot's id."`
	Path     string `json:"path,omitempty" jsonschema:"maxLength=4096" jsonschema_description:"The directory to list, absolute; / when empty."`
	Cursor   string `json:"cursor,omitempty" jsonschema:"maxLength=8192" jsonschema_description:"The cursor of the page before."`
}

// SnapshotEntry is one entry of a directory in a snapshot.
type SnapshotEntry struct {
	Name    string    `json:"name"`
	Type    string    `json:"type" jsonschema_description:"file, dir, symlink or another of restic's node types."`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"mtime"`
}

// SnapshotLs is the output of backups.snapshot.ls/v1: at most 2000 entries
// of one directory, in name order.
type SnapshotLs struct {
	Path    string          `json:"path"`
	Entries []SnapshotEntry `json:"entries"`
	Cursor  string          `json:"cursor,omitempty" jsonschema_description:"Pass it to read the next page; absent on the last one."`
}

func snapshotActions() []core.ActionDef {
	return []core.ActionDef{
		core.DefineRead[SnapshotListInput, SnapshotList](core.ActionSpec{
			Name: ID + ".snapshot.list", Version: 1, Class: core.ClassRead, Side: core.SideAgent, MinScope: core.ScopeRead,
			Summary: "List a repository's snapshots, newest first, 200 a page.",
		}, snapshotList{}),
		core.DefineRead[SnapshotLsInput, SnapshotLs](core.ActionSpec{
			Name: ID + ".snapshot.ls", Version: 1, Class: core.ClassRead, Side: core.SideAgent, MinScope: core.ScopeRead,
			Summary: "List one directory of a snapshot, 2000 entries a page.",
		}, snapshotLs{}),
	}
}

func encodeCursor(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }

func decodeCursor(s string) (string, error) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return "", errcode.New(errcode.InvalidInput, "the cursor is not one this read returned")
	}
	return string(b), nil
}

// readRestic runs one restic read of the repository at destination dest
// with --no-lock, after Tools.Ensure and within snapshotReadTimeout,
// handing restic's stdout to out. Its error carries no secret, and
// restic's own words, which may name the repository's location, only for
// an admin of the host, as backups.repo.list shows the location.
func readRestic(ctx context.Context, env core.Env, dest string, out io.Writer, args ...string) error {
	repo, err := loadRepo(ctx, env.DB.Read(), dest)
	if err != nil {
		return err
	}
	password, secret, err := opened(env, repo)
	if err != nil {
		return err
	}
	rc, err := newResticCtx(ctx, env, repo.Target, repo.Location, password, secret)
	if err != nil {
		return err
	}
	rctx, cancel := context.WithTimeout(ctx, snapshotReadTimeout)
	defer cancel()
	err = resticPipe(rctx, rc, nil, out, args...)
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return ctx.Err()
	case rctx.Err() != nil:
		return errcode.New(errcode.DeadlineExceeded, fmt.Sprintf("restic had no answer within %s", snapshotReadTimeout))
	}
	code, cause := failure(err, []string{password, secret, rc.env["AWS_ACCESS_KEY_ID"]})
	if !env.Principal.HostAccess().On(env.HostID).Allows(core.ScopeAdmin) {
		return errcode.New(errcode.Code(code), "restic could not read the repository")
	}
	return errcode.New(errcode.Code(code), "restic could not read the repository: "+cause)
}

// cappedOutput holds restic's stdout up to limit bytes; more fails the call.
type cappedOutput struct {
	buf   bytes.Buffer
	limit int
}

func (w *cappedOutput) Write(p []byte) (int, error) {
	if w.buf.Len()+len(p) > w.limit {
		return 0, errcode.New(errcode.ExecOutputTooLarge, fmt.Sprintf("restic wrote more than %d MiB", w.limit>>20))
	}
	return w.buf.Write(p)
}

// lineOutput hands each line of restic's stdout to line.
type lineOutput struct {
	buf  []byte
	line func([]byte) error
}

func (w *lineOutput) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexByte(w.buf, '\n')
		if i < 0 {
			break
		}
		if err := w.line(w.buf[:i]); err != nil {
			return 0, err
		}
		w.buf = w.buf[i+1:]
	}
	if len(w.buf) > maxLsLine {
		return 0, errcode.New(errcode.ExecOutputTooLarge, "restic wrote a line longer than 1 MiB")
	}
	return len(p), nil
}

// end hands over a last line that had no newline.
func (w *lineOutput) end() error {
	if len(bytes.TrimSpace(w.buf)) == 0 {
		return nil
	}
	return w.line(w.buf)
}

// resticSnapshot is one entry of restic snapshots --json.
type resticSnapshot struct {
	ID      string    `json:"id"`
	Time    time.Time `json:"time"`
	Paths   []string  `json:"paths"`
	Tags    []string  `json:"tags"`
	Summary struct {
		TotalBytesProcessed int64 `json:"total_bytes_processed"`
	} `json:"summary"`
}

// tagValue is the value of the first tag of tags that starts with prefix.
func tagValue(tags []string, prefix string) string {
	for _, t := range tags {
		if v, ok := strings.CutPrefix(t, prefix); ok {
			return v
		}
	}
	return ""
}

// recorded are the snapshots this host's run records name, by id, and the
// ids its restores took as pre-restore snapshots.
func recorded(ctx context.Context, q querier) (runs map[string]SnapshotRun, preRestore map[string]bool, err error) {
	runs, preRestore = map[string]SnapshotRun{}, map[string]bool{}
	rows, err := q.QueryContext(ctx, `SELECT snapshots_json FROM backups_runs`)
	if err != nil {
		return nil, nil, fmt.Errorf("backups: read the runs' snapshots: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var raw string
		var snaps []SnapshotRun
		if err := rows.Scan(&raw); err != nil {
			return nil, nil, fmt.Errorf("backups: read the runs' snapshots: %w", err)
		}
		if err := json.Unmarshal([]byte(raw), &snaps); err != nil {
			return nil, nil, fmt.Errorf("backups: read the runs' snapshots: %w", err)
		}
		for _, s := range snaps {
			if s.ID != "" {
				runs[s.ID] = s
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("backups: read the runs' snapshots: %w", err)
	}
	pre, err := q.QueryContext(ctx, `SELECT pre_restore_snapshot FROM backups_restores WHERE pre_restore_snapshot != ''`)
	if err != nil {
		return nil, nil, fmt.Errorf("backups: read the restores' snapshots: %w", err)
	}
	defer func() { _ = pre.Close() }()
	for pre.Next() {
		var id string
		if err := pre.Scan(&id); err != nil {
			return nil, nil, fmt.Errorf("backups: read the restores' snapshots: %w", err)
		}
		preRestore[id] = true
	}
	return runs, preRestore, pre.Err()
}

// offered reports whether lists and restores offer snapshot rs. restic also
// keeps the snapshot of a dump that was cut short until a run forgets it,
// so a database snapshot is offered only when a run record names it as
// succeeded or a restore took it as its pre-restore dump (spec 2.4 step 5).
func offered(rs resticSnapshot, runs map[string]SnapshotRun, preRestore map[string]bool) bool {
	if tagValue(rs.Tags, "kind:") != "db" {
		return true
	}
	run, named := runs[rs.ID]
	return (named && run.State == RunSucceeded) || preRestore[rs.ID]
}

type snapshotList struct{}

// Read lists the repository's Darkpanel snapshots that are offered.
func (snapshotList) Read(ctx context.Context, env core.Env, in SnapshotListInput) (SnapshotList, error) {
	var afterTime time.Time
	var afterID string
	if in.Cursor != "" {
		c, err := decodeCursor(in.Cursor)
		if err != nil {
			return SnapshotList{}, err
		}
		at, id, _ := strings.Cut(c, " ")
		if afterTime, err = time.Parse(time.RFC3339Nano, at); err != nil || !snapshotIDPattern.MatchString(id) {
			return SnapshotList{}, errcode.New(errcode.InvalidInput, "the cursor is not one this read returned")
		}
		afterID = id
	}
	out := &cappedOutput{limit: maxSnapshotsOutput}
	if err := readRestic(ctx, env, in.Repo, out, "snapshots", "--json", "--no-lock", "--tag", "darkpanel"); err != nil {
		return SnapshotList{}, err
	}
	var all []resticSnapshot
	if err := json.Unmarshal(out.buf.Bytes(), &all); err != nil {
		return SnapshotList{}, errors.New("backups: restic's snapshot list is not understood")
	}
	runs, preRestore, err := recorded(ctx, env.DB.Read())
	if err != nil {
		return SnapshotList{}, err
	}
	list := make([]Snapshot, 0, len(all))
	for _, rs := range all {
		if !snapshotIDPattern.MatchString(rs.ID) {
			continue
		}
		s := Snapshot{ID: rs.ID, Time: rs.Time.UTC(), Plan: tagValue(rs.Tags, "plan:"), Kind: tagValue(rs.Tags, "kind:"),
			Size: rs.Summary.TotalBytesProcessed}
		if slices.Contains(rs.Tags, "pre-restore") {
			s.Plan, s.PreRestoreOf = "", tagValue(rs.Tags, "restore-of:")
		}
		if !offered(rs, runs, preRestore) {
			continue
		}
		run, named := runs[rs.ID]
		switch s.Kind {
		case "db":
			s.Source = tagValue(rs.Tags, "instance:") + "/" + tagValue(rs.Tags, "db:")
			if tagValue(rs.Tags, "db:") == "" {
				// An instance's users and grants, as a run record names them.
				s.Source = tagValue(rs.Tags, "instance:") + " globals"
			}
		case "volume":
			s.Source = "volume " + tagValue(rs.Tags, "volume:")
		default:
			s.Kind = "files"
			s.Source = strings.Join(rs.Paths, ", ")
		}
		if named && run.Source != "" {
			s.Source = run.Source
		}
		older := s.Time.Before(afterTime) || (s.Time.Equal(afterTime) && s.ID < afterID)
		if in.Cursor != "" && !older {
			continue
		}
		list = append(list, s)
	}
	slices.SortFunc(list, func(a, b Snapshot) int {
		if c := b.Time.Compare(a.Time); c != 0 {
			return c
		}
		return strings.Compare(b.ID, a.ID)
	})
	res := SnapshotList{Snapshots: list}
	if len(list) > snapshotPage {
		res.Snapshots = list[:snapshotPage]
		last := res.Snapshots[snapshotPage-1]
		res.Cursor = encodeCursor(last.Time.Format(time.RFC3339Nano) + " " + last.ID)
	}
	return res, nil
}

// resticNode is one line of restic ls --json that describes a node.
type resticNode struct {
	Name        string    `json:"name"`
	Type        string    `json:"type"`
	Path        string    `json:"path"`
	Size        int64     `json:"size"`
	ModTime     time.Time `json:"mtime"`
	StructType  string    `json:"struct_type"`
	MessageType string    `json:"message_type"`
}

type snapshotLs struct{}

// Read lists one directory level of a snapshot. restic's output is read
// line by line and only the page's entries are kept, so a directory of
// any size costs the page's memory.
func (snapshotLs) Read(ctx context.Context, env core.Env, in SnapshotLsInput) (SnapshotLs, error) {
	dir := in.Path
	if dir == "" {
		dir = "/"
	}
	switch {
	case !snapshotIDPattern.MatchString(in.Snapshot):
		return SnapshotLs{}, errcode.New(errcode.InvalidInput, "the snapshot id is not one restic gives")
	case !strings.HasPrefix(dir, "/") || path.Clean(dir) != dir || len(dir) > maxLsPath || strings.ContainsFunc(dir, unicode.IsControl):
		return SnapshotLs{}, errcode.New(errcode.InvalidInput, "the path must be absolute, with no . or .. segment")
	}
	var after string
	if in.Cursor != "" {
		var err error
		if after, err = decodeCursor(in.Cursor); err != nil {
			return SnapshotLs{}, err
		}
		if path.Dir(after) != dir {
			return SnapshotLs{}, errcode.New(errcode.InvalidInput, "the cursor is not one this read returned for the path")
		}
	}
	// The lowest lsPage+1 paths after the cursor, whatever order restic
	// writes them in: the extra one tells whether a page follows.
	var kept []resticNode
	trim := func() {
		slices.SortFunc(kept, func(a, b resticNode) int { return strings.Compare(a.Path, b.Path) })
		if len(kept) > lsPage+1 {
			kept = kept[:lsPage+1]
		}
	}
	out := &lineOutput{line: func(line []byte) error {
		if len(bytes.TrimSpace(line)) == 0 {
			return nil
		}
		var n resticNode
		if err := json.Unmarshal(line, &n); err != nil {
			return errors.New("backups: restic's listing is not understood")
		}
		if (n.StructType != "node" && n.MessageType != "node") || n.Path == dir || path.Dir(n.Path) != dir || n.Path <= after {
			return nil
		}
		kept = append(kept, n)
		if len(kept) > 2*(lsPage+1) {
			trim()
		}
		return nil
	}}
	if err := readRestic(ctx, env, in.Repo, out, "ls", "--json", "--no-lock", in.Snapshot, dir); err != nil {
		return SnapshotLs{}, err
	}
	if err := out.end(); err != nil {
		return SnapshotLs{}, err
	}
	trim()
	res := SnapshotLs{Path: dir, Entries: []SnapshotEntry{}}
	if len(kept) > lsPage {
		kept = kept[:lsPage]
		res.Cursor = encodeCursor(kept[lsPage-1].Path)
	}
	for _, n := range kept {
		res.Entries = append(res.Entries, SnapshotEntry{Name: path.Base(n.Path), Type: n.Type, Size: n.Size, ModTime: n.ModTime.UTC()})
	}
	return res, nil
}
