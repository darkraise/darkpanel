package backups

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
)

const (
	// snapshotReadTimeout bounds a snapshot read (spec 2.5): restic's call and,
	// when the pinned restic is not there yet, its download.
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

var snapshotIDPattern = lazyregexp.New(`^[0-9a-f]{8,64}$`)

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
	OtherHost    bool   `json:"otherHost,omitempty" jsonschema_description:"Taken by another host that uses the repository, or by this one before it was enrolled anew."`
	Incomplete   bool   `json:"incomplete,omitempty" jsonschema_description:"restic could not read every file when the snapshot was taken, so it lacks some, or a container used the volume meanwhile."`
	Unconfirmed  bool   `json:"unconfirmed,omitempty" jsonschema_description:"A database dump that no record of this host confirms as complete, such as one from before the host was rebuilt or put back to an older image: it is restored only as a copy or into a new database."`
	// SuperuserNeeded names tables and functions, so it is for admins.
	SuperuserNeeded string `json:"superuserNeeded,omitempty" jsonschema_description:"A dump of a PostgreSQL database: what PostgreSQL refused, for want of rights, in the newest restore of it that ran without superuser rights. Filled for admins of the host only."`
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
			Name: ID + ".snapshot.list", Version: 1, Class: core.ClassRead, Side: core.SideAgent, MinScope: core.ScopeRead, AnswerTimeout: snapshotReadTimeout,
			Summary: "List a repository's snapshots, newest first, 200 a page.",
		}, snapshotList{}),
		core.DefineRead[SnapshotLsInput, SnapshotLs](core.ActionSpec{
			Name: ID + ".snapshot.ls", Version: 1, Class: core.ClassRead, Side: core.SideAgent, MinScope: core.ScopeRead, AnswerTimeout: snapshotReadTimeout,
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

// readRestic runs Tools.Ensure and one restic read of repo with --no-lock
// within snapshotReadTimeout, handing restic's stdout to out. Its error
// carries no secret, and restic's own words, which may name the repository's
// location, only for an admin of the host, as backups.repo.list shows the
// location.
func readRestic(ctx context.Context, env core.Env, repo repoRow, out io.Writer, args ...string) error {
	password, secret, err := opened(env, repo)
	if err != nil {
		return err
	}
	rctx, cancel := context.WithTimeout(ctx, snapshotReadTimeout)
	defer cancel()
	rc, err := newResticCtx(rctx, env, repo.Target, repo.Location, password, secret)
	if err != nil {
		return err
	}
	admin := env.Principal.HostAccess().On(env.HostID).Allows(core.ScopeAdmin)
	if admin {
		rc.hides = nil
	}
	err = resticPipe(rctx, rc, nil, out, args...)
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return ctx.Err()
	case rctx.Err() != nil:
		return errcode.New(errcode.DeadlineExceeded, fmt.Sprintf("restic had no answer within %s", core.InWords(snapshotReadTimeout)))
	}
	code, cause := failure(err, []string{password, secret, rc.env["AWS_ACCESS_KEY_ID"]})
	if !admin {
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
	Host    string    `json:"hostname"` // the id of the host that took it
	Paths   []string  `json:"paths"`
	Tags    []string  `json:"tags"`
	Summary struct {
		TotalBytesProcessed int64 `json:"total_bytes_processed"`
	} `json:"summary"`
	// Unconfirmed, Incomplete and Unread, why it is incomplete, are set by
	// findSnapshot, not by restic.
	Unconfirmed bool   `json:"-"`
	Incomplete  bool   `json:"-"`
	Unread      string `json:"-"`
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

// snapshotRecords are what this host knows of the snapshots of its
// repositories.
type snapshotRecords struct {
	// runs are the snapshots the run records name, by id.
	runs map[string]SnapshotRun
	// complete are the database snapshots whose dump finished: those of the
	// runs, whose records may be gone or were never written, and the
	// restores' pre-restore dumps.
	complete map[string]bool
	// begun are the dumps of runs that are not known to have ended.
	begun []begunDump
}

// begunDump is a row of backups_dumps_begun.
type begunDump struct {
	id                       int64
	plan, repo, instance, db string
	began, windowEnd         time.Time
}

// wrote reports whether snapshot s can be the one that dump d left, a dump of
// the host with the id host.
func (d begunDump) wrote(host string, s resticSnapshot) bool {
	return s.Host == host && tagValue(s.Tags, "kind:") == "db" && tagValue(s.Tags, "plan:") == d.plan && tagValue(s.Tags, "instance:") == d.instance &&
		tagValue(s.Tags, "db:") == d.db && !s.Time.Before(d.began) && s.Time.Before(d.windowEnd)
}

// recorded reads the records of every repository.
func recorded(ctx context.Context, q querier) (snapshotRecords, error) {
	recs := snapshotRecords{runs: map[string]SnapshotRun{}, complete: map[string]bool{}}
	// The begun dumps are read first: one that a run ends between two of
	// these reads is then found in both places, and never in neither.
	var err error
	if recs.begun, err = begunDumps(ctx, q); err != nil {
		return snapshotRecords{}, fmt.Errorf("backups: read the dumps that have not ended: %w", err)
	}
	if err := eachText(ctx, q, `SELECT snapshots_json FROM backups_runs`, func(raw string) error {
		var snaps []SnapshotRun
		if err := json.Unmarshal([]byte(raw), &snaps); err != nil {
			return err
		}
		for _, s := range snaps {
			if s.ID != "" {
				recs.runs[s.ID] = s
			}
		}
		return nil
	}); err != nil {
		return snapshotRecords{}, fmt.Errorf("backups: read the runs' snapshots: %w", err)
	}
	if err := eachText(ctx, q, `SELECT snapshot FROM backups_dumps
		UNION SELECT pre_restore_snapshot FROM backups_restores WHERE pre_restore_snapshot != ''`, func(id string) error {
		recs.complete[id] = true
		return nil
	}); err != nil {
		return snapshotRecords{}, fmt.Errorf("backups: read the finished dumps: %w", err)
	}
	return recs, nil
}

// eachText hands the one column of each row that query answers to take.
func eachText(ctx context.Context, q querier, query string, take func(string) error) error {
	rows, err := q.QueryContext(ctx, query)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return err
		}
		if err := take(v); err != nil {
			return err
		}
	}
	return rows.Err()
}

func begunDumps(ctx context.Context, q querier) ([]begunDump, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, plan, repo, instance, db, began_at, window_end FROM backups_dumps_begun ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []begunDump
	for rows.Next() {
		var d begunDump
		var began, end string
		if err := rows.Scan(&d.id, &d.plan, &d.repo, &d.instance, &d.db, &began, &end); err != nil {
			return nil, err
		}
		if d.began, err = time.Parse(timeFormat, began); err == nil {
			d.windowEnd, err = time.Parse(timeFormat, end)
		}
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// named reports whether a record names snapshot id.
func (r snapshotRecords) named(id string) bool {
	_, ok := r.runs[id]
	return ok || r.complete[id]
}

// cut are the snapshots, by id, that dumps of this host, whose id is host, cut
// short left among all, a listing of the repository at destination repo. Each
// dump left at most one, the first in its window: when a record names that one
// the dump finished after all, and a later one is another dump's.
func (r snapshotRecords) cut(repo, host string, all []resticSnapshot) map[string]bool {
	out := map[string]bool{}
	for _, d := range r.begun {
		if d.repo != repo {
			continue
		}
		var first *resticSnapshot
		for i := range all {
			if d.wrote(host, all[i]) && (first == nil || all[i].Time.Before(first.Time)) {
				first = &all[i]
			}
		}
		if first != nil && !r.named(first.ID) {
			out[first.ID] = true
		}
	}
	return out
}

// offered reports whether lists and restores offer snapshot rs, and whether
// it is known to be complete; cut are the snapshots that dumps cut short
// left. A database snapshot that no record names can be good all the same:
// the host may have been rebuilt or put back to an older image since. Nothing
// tells whether such a dump finished, so it is offered unconfirmed.
func (r snapshotRecords) offered(rs resticSnapshot, cut map[string]bool) (ok, confirmed bool) {
	if tagValue(rs.Tags, "kind:") != "db" || r.complete[rs.ID] {
		return true, true
	}
	if run, named := r.runs[rs.ID]; named {
		return run.State == RunSucceeded, true
	}
	return !cut[rs.ID], false
}

// refusedLoads is what PostgreSQL refused, for want of rights, of each snapshot
// in the newest restore of it that ran without superuser rights.
func refusedLoads(ctx context.Context, q querier) (map[string]string, error) {
	// With max() SQLite takes the other columns from the row that has it; the
	// ids of changes, which are those of their restores, grow with time.
	rows, err := q.QueryContext(ctx, `SELECT snapshot, refused, max(id) FROM backups_restores
		WHERE kind = '`+restoreKindDatabase+`' AND superuser = 0 GROUP BY snapshot`)
	if err != nil {
		return nil, fmt.Errorf("backups: read what restores were refused: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]string{}
	for rows.Next() {
		var snapshot, refused, id string
		if err := rows.Scan(&snapshot, &refused, &id); err != nil {
			return nil, fmt.Errorf("backups: read what restores were refused: %w", err)
		}
		if refused != "" {
			out[snapshot] = refused
		}
	}
	return out, rows.Err()
}

// incomplete reports whether snapshot rs lacks files that restic could not
// read, and why when its run is on record here. The record tells it also when
// the run could not tag the snapshot.
func (r snapshotRecords) incomplete(rs resticSnapshot) (lacks bool, why string) {
	if run := r.runs[rs.ID]; run.Incomplete {
		return true, run.Cause
	}
	return slices.Contains(rs.Tags, tagIncomplete), ""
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
	repo, err := loadRepo(ctx, env.DB.Read(), in.Repo)
	if err != nil {
		return SnapshotList{}, err
	}
	out := &cappedOutput{limit: maxSnapshotsOutput}
	if err := readRestic(ctx, env, repo, out, "snapshots", "--json", "--no-lock", "--tag", "darkpanel"); err != nil {
		return SnapshotList{}, err
	}
	var all []resticSnapshot
	if err := json.Unmarshal(out.buf.Bytes(), &all); err != nil {
		return SnapshotList{}, errors.New("backups: restic's snapshot list is not understood")
	}
	recs, err := recorded(ctx, env.DB.Read())
	if err != nil {
		return SnapshotList{}, err
	}
	cut := recs.cut(repo.Destination, env.HostID, all)
	var refused map[string]string
	if env.Principal.HostAccess().On(env.HostID).Allows(core.ScopeAdmin) {
		if refused, err = refusedLoads(ctx, env.DB.Read()); err != nil {
			return SnapshotList{}, err
		}
	}
	list := make([]Snapshot, 0, len(all))
	for _, rs := range all {
		if !snapshotIDPattern.MatchString(rs.ID) {
			continue
		}
		s := Snapshot{ID: rs.ID, Time: rs.Time.UTC(), Plan: tagValue(rs.Tags, "plan:"), Kind: tagValue(rs.Tags, "kind:"),
			Size: rs.Summary.TotalBytesProcessed, OtherHost: rs.Host != env.HostID, SuperuserNeeded: refused[rs.ID]}
		if slices.Contains(rs.Tags, "pre-restore") {
			s.Plan, s.PreRestoreOf = "", tagValue(rs.Tags, "restore-of:")
		}
		ok, confirmed := recs.offered(rs, cut)
		if !ok {
			continue
		}
		s.Unconfirmed = !confirmed
		s.Incomplete, _ = recs.incomplete(rs)
		run, named := recs.runs[rs.ID]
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
	Name        string      `json:"name"`
	Type        string      `json:"type"`
	Path        string      `json:"path"`
	UID         int         `json:"uid"`
	GID         int         `json:"gid"`
	Mode        fs.FileMode `json:"mode"`
	Size        int64       `json:"size"`
	ModTime     time.Time   `json:"mtime"`
	Inode       uint64      `json:"inode"`
	StructType  string      `json:"struct_type"`
	MessageType string      `json:"message_type"`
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
	repo, err := loadRepo(ctx, env.DB.Read(), in.Repo)
	if err != nil {
		return SnapshotLs{}, err
	}
	if err := readRestic(ctx, env, repo, out, "ls", "--json", "--no-lock", in.Snapshot, dir); err != nil {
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
