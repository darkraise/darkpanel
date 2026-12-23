package controller

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/darkraise/darkpanel/internal/buildinfo"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/monitors/check"
	"github.com/darkraise/darkpanel/internal/update"
)

// accepted reads the answer of a host that was asked for the checks in kinds, which maps the id of each to its kind. It
// leaves out every result that was not asked for, stands there again or cannot be one. An answer without any result
// that was asked for is an error.
func accepted(raw []byte, kinds map[string]string) (map[string]check.Result, error) {
	var out check.RunOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("monitors: read the answer of a host: %w", err)
	}
	seen, found := map[string]bool{}, map[string]check.Result{}
	for _, r := range out.Results {
		kind, asked := kinds[r.ID]
		if !asked || seen[r.ID] {
			continue
		}
		seen[r.ID] = true
		if r.Valid(kind) {
			found[r.ID] = r
		}
	}
	if len(seen) == 0 {
		return nil, errors.New("monitors: a host answered without a result")
	}
	return found, nil
}

// problem names what keeps p from checking, by the error a read of it ended with.
func (p place) problem(err error) string {
	code := errcode.From(err).Code
	switch {
	case p.state != core.HostEnrolled:
		return check.PlaceRevoked
	case code == errcode.HostOffline:
		return check.PlaceOffline
	case code == errcode.ModuleUnavailable && p.enabled.Valid && !p.enabled.Bool:
		return check.ModuleOff
	case code == errcode.ModuleUnavailable || code == errcode.HostVersionUnsupported:
		ours, ourErr := update.ParseVersion(buildinfo.Version)
		theirs, theirErr := update.ParseVersion(p.version)
		if ourErr != nil || theirErr != nil {
			break
		}
		switch theirs.Compare(ours) {
		case -1:
			return check.AgentOld
		case 1:
			return check.AgentNew
		}
	}
	return check.PlaceFailed
}

// answer is what became of a batch.
type answer struct {
	batch   *batch
	results map[string]check.Result // by the id of the monitor
	err     error                   // of the read; there are no results then
	at      time.Time
}

// take notes what a brought: a result for each monitor that is still the one it was asked for, or why there is none.
func (s *service) take(ctx context.Context, tx *sql.Tx, a answer, list []known, hosts map[string]place, at time.Time) error {
	b := a.batch
	if !s.open[b] {
		return nil // it was sent before the last start
	}
	s.land(b)
	reason := ""
	if p, ok := hosts[b.place]; ok { // else no monitor is checked from there any more
		if a.err != nil {
			reason = p.problem(a.err)
		}
		if err := s.noteProblem(ctx, tx, list, p, reason, a.err, at.Unix()); err != nil {
			return err
		}
	}
	for i := range list {
		k := &list[i]
		rev, asked := b.revs[k.id]
		if !asked || rev != k.rev || k.PlaceID != b.place || k.pausedAt != 0 {
			continue
		}
		if a.err != nil {
			s.told[k.n] = reason
			continue
		}
		r, ok := a.results[k.id]
		if !ok {
			r.Reason = check.PlaceFailed
		}
		if r.Outcome != check.OK && r.Outcome != check.Failed {
			k.miss, s.told[k.n] = check.Number(r.Reason), r.Reason
			continue
		}
		began := b.sent.Add(time.Duration(r.StartedMs) * time.Millisecond)
		if began.After(a.at) {
			began = a.at
		}
		k.hear(r, began, at)
		s.told[k.n] = ""
		if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO monitors_results (at, monitor, code, ms) VALUES (?, ?, ?, ?)`,
			k.checkedAt, k.n, k.code, k.ms); err != nil {
			return fmt.Errorf("monitors: store a result of monitor %s: %w", k.id, err)
		}
	}
	return nil
}

// noteProblem notes what keeps p from checking, "" for nothing, and since when. After any problem but that p is offline,
// which costs nothing to find out, p is left alone for a while.
func (s *service) noteProblem(ctx context.Context, tx *sql.Tx, list []known, p place, reason string, cause error, now int64) error {
	delete(s.held, p.id)
	if reason != "" && reason != check.PlaceOffline {
		s.held[p.id] = hold{until: now + askAgain, as: p}
	}
	was := reason
	for i := range list {
		if k := &list[i]; k.PlaceID == p.id {
			was, k.problem = k.problem, reason
		}
	}
	if was == reason {
		return nil
	}
	if reason == "" {
		s.past[p.id] = past{problem: was, until: now}
	}
	if s.held[p.id].until != 0 {
		s.log.Warn("monitors: a host cannot check", "host", p.id, "reason", reason, "error", cause)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO monitors_places (host_id, problem, problem_since) VALUES (?, ?, ?)
		ON CONFLICT DO UPDATE SET problem = excluded.problem, problem_since = excluded.problem_since`,
		p.id, check.Number(reason), now); err != nil {
		return fmt.Errorf("monitors: store the problem of host %s: %w", p.id, err)
	}
	return nil
}
