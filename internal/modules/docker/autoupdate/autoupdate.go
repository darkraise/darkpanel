// Package autoupdate holds the automatic update state of Compose projects
// (M12 spec 5, "Auto-update"): each project's daily window and its last
// automatic attempt. It imports only the store, so the databases and stacks
// modules use it without importing the docker module.
package autoupdate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core/store"
)

// MinWindow is the shortest window.
const MinWindow = time.Hour

// The results of an attempt. A change is Started until its end is recorded;
// one that was cut off before it could record it stays so.
const (
	Started   = "started"
	Succeeded = "succeeded"
	Failed    = "failed"
	Refused   = "refused"
)

const timeFormat = "2006-01-02T15:04:05Z"

// Window is a daily window, HH:MM on the host clock; both times empty is
// off. An end at or before the start is on the next day.
type Window struct {
	Start string `json:"start"`
	End   string `json:"end"`
}

// Off reports whether w is no window.
func (w Window) Off() bool { return w.Start == "" && w.End == "" }

func (w Window) String() string {
	if w.Off() {
		return "off"
	}
	return "daily between " + w.Start + " and " + w.End + " on the host's clock"
}

// FieldError is a refusal of one field of a window: Field is "start" or
// "end".
type FieldError struct{ Field, Message string }

func (e *FieldError) Error() string { return e.Field + ": " + e.Message }

// Check refuses a window that is half given, malformed or shorter than
// MinWindow, with a *FieldError.
func Check(w Window) error {
	switch {
	case w.Off():
		return nil
	case w.Start == "":
		return &FieldError{"start", "give a start and an end, or neither to turn automatic updates off"}
	case w.End == "":
		return &FieldError{"end", "give a start and an end, or neither to turn automatic updates off"}
	}
	start, ok := minutes(w.Start)
	if !ok {
		return &FieldError{"start", "the start is a time of day as HH:MM, such as 02:00"}
	}
	end, ok := minutes(w.End)
	if !ok {
		return &FieldError{"end", "the end is a time of day as HH:MM, such as 04:00"}
	}
	length := (end - start + 24*60) % (24 * 60)
	if time.Duration(length)*time.Minute < MinWindow {
		return &FieldError{"end", fmt.Sprintf("the window is at least 1 hour; %s to %s is %d minutes", w.Start, w.End, length)}
	}
	return nil
}

// minutes is HH:MM as minutes of the day.
func minutes(s string) (int, bool) {
	t, err := time.Parse("15:04", s)
	if err != nil || len(s) != 5 {
		return 0, false
	}
	return t.Hour()*60 + t.Minute(), true
}

// Open reports whether now, read in its own location, is inside w: from
// the start, up to but not including the end.
func Open(w Window, now time.Time) bool {
	start, ok1 := minutes(w.Start)
	end, ok2 := minutes(w.End)
	if w.Off() || !ok1 || !ok2 {
		return false
	}
	m := now.Hour()*60 + now.Minute()
	if start < end {
		return m >= start && m < end
	}
	return m >= start || m < end
}

// SetWindow writes project's window; the off window deletes its row.
func SetWindow(ctx context.Context, db *store.DB, project string, w Window) error {
	err := db.Write(ctx, func(tx *sql.Tx) error {
		if w.Off() {
			_, err := tx.ExecContext(ctx, `DELETE FROM docker_autoupdate WHERE project = ?`, project)
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO docker_autoupdate (project, start, end) VALUES (?, ?, ?)
			ON CONFLICT (project) DO UPDATE SET start = excluded.start, end = excluded.end`, project, w.Start, w.End)
		return err
	})
	if err != nil {
		return fmt.Errorf("autoupdate: write the window of %s: %w", project, err)
	}
	return nil
}

// GetWindow is project's window, off when it has none.
func GetWindow(ctx context.Context, db *store.DB, project string) (Window, error) {
	var w Window
	err := db.Read().QueryRowContext(ctx, `SELECT start, end FROM docker_autoupdate WHERE project = ?`, project).Scan(&w.Start, &w.End)
	if errors.Is(err, sql.ErrNoRows) {
		return Window{}, nil
	}
	if err != nil {
		return Window{}, fmt.Errorf("autoupdate: read the window of %s: %w", project, err)
	}
	return w, nil
}

// Windows is every project's window that is not off, by project.
func Windows(ctx context.Context, db *store.DB) (map[string]Window, error) {
	rows, err := db.Read().QueryContext(ctx, `SELECT project, start, end FROM docker_autoupdate`)
	if err != nil {
		return nil, fmt.Errorf("autoupdate: read the windows: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]Window{}
	for rows.Next() {
		var (
			p string
			w Window
		)
		if err := rows.Scan(&p, &w.Start, &w.End); err != nil {
			return nil, fmt.Errorf("autoupdate: read the windows: %w", err)
		}
		out[p] = w
	}
	return out, rows.Err()
}

// Attempt is a project's last automatic update.
type Attempt struct {
	Project  string `json:"project"`
	Digest   string `json:"digest"`
	ChangeID string `json:"changeId"`
	Result   string `json:"result" jsonschema:"enum=started,enum=succeeded,enum=failed,enum=refused" jsonschema_description:"How the attempt ended. started: its change is still running, or was cut off before it recorded its end; the change says which."`
	Code     string `json:"code"`
	At       string `json:"at"` // RFC 3339 UTC to the second; RecordAttempt stamps the system clock when empty
}

// Covers reports whether a was made for every one of digests, joined by
// commas as a.Digest is.
func (a Attempt) Covers(digests string) bool {
	made := strings.Split(a.Digest, ",")
	for d := range strings.SplitSeq(digests, ",") {
		if d != "" && !slices.Contains(made, d) {
			return false
		}
	}
	return true
}

// RecordAttempt replaces the project's attempt with a.
func RecordAttempt(ctx context.Context, db *store.DB, a Attempt) error {
	at := a.At
	if at == "" {
		at = Stamp(time.Now())
	}
	err := db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO docker_auto_attempts (project, digest, change_id, result, code, at) VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT (project) DO UPDATE SET digest = excluded.digest, change_id = excluded.change_id, result = excluded.result,
				code = excluded.code, at = excluded.at`, a.Project, a.Digest, a.ChangeID, a.Result, a.Code, at)
		return err
	})
	if err != nil {
		return fmt.Errorf("autoupdate: record the attempt of %s: %w", a.Project, err)
	}
	return nil
}

// FailAttempt turns project's attempt into a failed one when it is the
// attempt of change changeID, and changes nothing otherwise, so that a
// change by a person has none to fail.
func FailAttempt(ctx context.Context, db *store.DB, project, changeID, code, at string) error {
	if changeID == "" {
		return nil
	}
	err := db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE docker_auto_attempts SET result = ?, code = ?, at = ? WHERE project = ? AND change_id = ?`,
			Failed, code, at, project, changeID)
		return err
	})
	if err != nil {
		return fmt.Errorf("autoupdate: record the failed attempt of %s: %w", project, err)
	}
	return nil
}

// Stamp is t as an attempt's At.
func Stamp(t time.Time) string { return t.UTC().Format(timeFormat) }

// LastAttempt is project's attempt; ok is false when it has none.
func LastAttempt(ctx context.Context, db *store.DB, project string) (Attempt, bool, error) {
	a := Attempt{Project: project}
	err := db.Read().QueryRowContext(ctx, `SELECT digest, change_id, result, code, at FROM docker_auto_attempts WHERE project = ?`, project).
		Scan(&a.Digest, &a.ChangeID, &a.Result, &a.Code, &a.At)
	if errors.Is(err, sql.ErrNoRows) {
		return Attempt{}, false, nil
	}
	if err != nil {
		return Attempt{}, false, fmt.Errorf("autoupdate: read the attempt of %s: %w", project, err)
	}
	return a, true, nil
}

// Attempted reports whether project's last attempt was for digest.
func Attempted(ctx context.Context, db *store.DB, project, digest string) (bool, error) {
	a, ok, err := LastAttempt(ctx, db, project)
	return ok && a.Digest == digest, err
}

// Forget deletes project's window and attempt in one write, so a later
// project of the same name inherits neither; nil when it has none.
func Forget(ctx context.Context, db *store.DB, project string) error {
	err := db.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM docker_autoupdate WHERE project = ?`, project); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM docker_auto_attempts WHERE project = ?`, project)
		return err
	})
	if err != nil {
		return fmt.Errorf("autoupdate: forget %s: %w", project, err)
	}
	return nil
}
