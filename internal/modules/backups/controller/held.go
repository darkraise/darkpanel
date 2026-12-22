package controller

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// Which of the repository passwords the controller holds a host may still
// need. When a host is lost, only that copy and the recovery kit open its
// backups, so a password counts as forgotten only once the agent database
// that had the repository no longer lists it.

// setupLock is the lock key the engine holds for backups.repo.init, the
// module's one composite, until it or its undo has ended.
const setupLock = "composite:" + moduleID

var refRepoList = core.ActionRef{Name: moduleID + ".repo.list", Version: 1}

// epochs tells one agent database of a host from the next by its journal
// epoch; *dispatch.Hosts implements it.
type epochs interface {
	JournalEpoch(hostID string) string
}

// agentEpoch is the journal epoch of the agent database that hostID last
// answered from, "" when hosts cannot tell.
func agentEpoch(hosts core.HostDirectory, hostID string) string {
	if e, ok := hosts.(epochs); ok {
		return e.JournalEpoch(hostID)
	}
	return ""
}

// holder is a host the controller holds a repository password for; Name is
// its last one once its record is gone.
type holder struct {
	ID, Name string
	Revision int
}

// holders are the hosts whose repository passwords for destination id the
// controller holds, those that no longer use it included.
func holders(ctx context.Context, q querier, id string) ([]holder, error) {
	rows, err := q.QueryContext(ctx, `SELECT p.host_id, coalesce(h.name, nullif(p.host_name, ''), p.host_id), p.revision
		FROM backups_repo_passwords p LEFT JOIN core_hosts h ON h.id = p.host_id
		WHERE p.destination_id = ? ORDER BY 2 COLLATE NOCASE, 1`, id)
	if err != nil {
		return nil, fmt.Errorf("backups: read the passwords held for destination %s: %w", id, err)
	}
	defer func() { _ = rows.Close() }()
	var out []holder
	for rows.Next() {
		var h holder
		if err := rows.Scan(&h.ID, &h.Name, &h.Revision); err != nil {
			return nil, fmt.Errorf("backups: read the passwords held for destination %s: %w", id, err)
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// holderNames lists held's names; a host deleted and created anew under its
// name is named once.
func holderNames(held []holder) string {
	names := make([]string, len(held))
	for i, h := range held {
		names[i] = h.Name
	}
	return strings.Join(slices.Compact(names), ", ")
}

// setup is a backups.repo.init, or its undo, that has not ended.
type setup struct{ Change, Host, Destination string }

// unfinished is the setup in progress, its fields empty when there is none:
// the engine runs one at a time.
func unfinished(ctx context.Context, q querier) (setup, error) {
	var s setup
	var raw string
	err := q.QueryRowContext(ctx, `SELECT c.id, c.input_json FROM core_locks l JOIN core_changes c ON c.id = l.owner
		WHERE l.key = ?`, setupLock).Scan(&s.Change, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return setup{}, nil
	}
	if err != nil {
		return setup{}, fmt.Errorf("backups: read the setup in progress: %w", err)
	}
	var in InitInput
	if err := json.Unmarshal([]byte(raw), &in); err != nil {
		return setup{}, fmt.Errorf("backups: read the setup %s: %w", s.Change, err)
	}
	s.Host, s.Destination = in.HostID, in.Destination
	return s, nil
}

// notInSetup refuses while a setup at destination r is unfinished: its host
// may have the repository already, with a password the controller still
// counts as forgotten or does not hold yet.
func notInSetup(ctx context.Context, q querier, r row) error {
	s, err := unfinished(ctx, q)
	if err != nil || s.Destination != r.ID {
		return err
	}
	name := s.Host
	if err := q.QueryRowContext(ctx, `SELECT name FROM core_hosts WHERE id = ?`, s.Host).Scan(&name); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("backups: read host %s: %w", s.Host, err)
	}
	return errcode.New(errcode.BackupsDestinationInUse,
		fmt.Sprintf("change %s is still setting up the repository of %s at destination %s; let it end or settle it first", s.Change, name, r.Name))
}

// attached records that hostID has the repository at destination destID, in
// the agent database that epoch names.
func attached(ctx context.Context, tx *sql.Tx, hostID, destID, epoch string) error {
	_, err := tx.ExecContext(ctx, `UPDATE backups_repo_passwords SET forgotten = 0, agent_epoch = ?, revision = revision + 1
		WHERE host_id = ? AND destination_id = ?`, epoch, hostID, destID)
	if err != nil {
		return fmt.Errorf("backups: record the repository of %s at %s: %w", hostID, destID, err)
	}
	return nil
}

// heldRepo is a held password of one host as it was before the host was
// asked for its repositories.
type heldRepo struct {
	destination, epoch string
	forgotten          bool
	revision           int
}

func heldRepos(ctx context.Context, q querier, hostID string) ([]heldRepo, error) {
	rows, err := q.QueryContext(ctx, `SELECT destination_id, agent_epoch, forgotten, revision FROM backups_repo_passwords
		WHERE host_id = ?`, hostID)
	if err != nil {
		return nil, fmt.Errorf("backups: read the passwords held for %s: %w", hostID, err)
	}
	defer func() { _ = rows.Close() }()
	var out []heldRepo
	for rows.Next() {
		var h heldRepo
		if err := rows.Scan(&h.destination, &h.epoch, &h.forgotten, &h.revision); err != nil {
			return nil, fmt.Errorf("backups: read the passwords held for %s: %w", hostID, err)
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// checkHeld asks hostID for its repositories and marks the held passwords
// of those it has forgotten, or has again. A password whose repository was
// not known to be in the agent database that answered stays in use, and so
// do all of a host whose list cannot be read. What a setup changed since
// the list was asked for, or is still changing, is left for the next tick.
func (w *watcher) checkHeld(ctx context.Context, hostID string) error {
	held, err := heldRepos(ctx, w.deps.DB.Read(), hostID)
	if err != nil || len(held) == 0 {
		return err
	}
	epoch := agentEpoch(w.deps.Hosts, hostID)
	raw, err := w.deps.Dispatch.Read(ctx, watchPrincipal, hostID, refRepoList, json.RawMessage(`{}`))
	if err != nil {
		return err
	}
	var list struct {
		Repos []struct {
			Destination string `json:"destination"`
		} `json:"repos"`
	}
	err = json.Unmarshal(raw, &list)
	has := map[string]bool{}
	for _, r := range list.Repos {
		has[r.Destination] = true
	}
	if err != nil || list.Repos == nil || has[""] {
		return errors.New("the answer is no repository list")
	}
	if epoch == "" || agentEpoch(w.deps.Hosts, hostID) != epoch {
		return nil
	}
	held = slices.DeleteFunc(held, func(h heldRepo) bool {
		if has[h.destination] {
			return !h.forgotten && h.epoch == epoch
		}
		return h.forgotten || h.epoch != epoch
	})
	if len(held) == 0 {
		return nil
	}
	return w.deps.DB.Write(ctx, func(tx *sql.Tx) error {
		s, err := unfinished(ctx, tx)
		if err != nil {
			return err
		}
		for _, h := range held {
			if s.Host == hostID && s.Destination == h.destination {
				continue
			}
			if _, err := tx.ExecContext(ctx, `UPDATE backups_repo_passwords SET forgotten = ?, agent_epoch = ?, revision = revision + 1
				WHERE host_id = ? AND destination_id = ? AND revision = ?`,
				!has[h.destination], epoch, hostID, h.destination, h.revision); err != nil {
				return fmt.Errorf("backups: record the repositories of %s: %w", hostID, err)
			}
		}
		return nil
	})
}
