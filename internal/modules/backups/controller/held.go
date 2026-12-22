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
// backups, so a password counts as forgotten only once its host says that it
// gave the repository up. That the host no longer has the repository is not
// enough: one that was rebuilt or put back to an older image lacks it too, and
// needs the password to attach it again.

// The states of the repository of a held password on its host.
const (
	repoAttached  = "attached"
	repoMissing   = "missing"
	repoForgotten = "forgotten"
)

// maxAttachment bounds what a host's answer makes the controller store.
const maxAttachment = 64

// setupLock is the lock key the engine holds for backups.repo.init, the
// module's one composite, until it or its undo has ended.
const setupLock = "composite:" + moduleID

var refRepoList = core.ActionRef{Name: moduleID + ".repo.list", Version: 1}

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

func (s setup) at(hostID, destID string) bool { return s.Host == hostID && s.Destination == destID }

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

// attached records that hostID has the repository at destination destID, as
// attachment.
func attached(ctx context.Context, tx *sql.Tx, hostID, destID, attachment string) error {
	_, err := tx.ExecContext(ctx, `UPDATE backups_repo_passwords SET state = ?, attachment = ?, revision = revision + 1
		WHERE host_id = ? AND destination_id = ?`, repoAttached, attachment, hostID, destID)
	if err != nil {
		return fmt.Errorf("backups: record the repository of %s at %s: %w", hostID, destID, err)
	}
	return nil
}

// knownRepo is what the controller knew of a host's repository before it
// asked the host for its list.
type knownRepo struct {
	destination, attachment, state string
	undone                         bool // the setup that attached it failed and was undone
	revision                       int
}

func knownRepos(ctx context.Context, q querier, hostID string) ([]knownRepo, error) {
	rows, err := q.QueryContext(ctx, `SELECT p.destination_id, p.attachment, p.state, p.revision,
			EXISTS (SELECT 1 FROM core_composite_steps s JOIN core_changes c ON c.id = s.change_id
				WHERE s.child_change_id = p.attachment AND c.state = 'reverted' AND c.output_json IS NULL)
		FROM backups_repo_passwords p WHERE p.host_id = ?`, hostID)
	if err != nil {
		return nil, fmt.Errorf("backups: read the passwords held for %s: %w", hostID, err)
	}
	defer func() { _ = rows.Close() }()
	var out []knownRepo
	for rows.Next() {
		var k knownRepo
		if err := rows.Scan(&k.destination, &k.attachment, &k.state, &k.revision, &k.undone); err != nil {
			return nil, fmt.Errorf("backups: read the passwords held for %s: %w", hostID, err)
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// repoList is the part of a host's backups.repo.list the controller reads.
type repoList struct {
	Repos []struct {
		Destination string `json:"destination"`
		Attachment  string `json:"attachment"`
	} `json:"repos"`
	Forgotten []string `json:"forgotten"`
}

func readRepoList(raw json.RawMessage) (repoList, error) {
	var l repoList
	bad := errors.New("the answer is no repository list")
	if err := json.Unmarshal(raw, &l); err != nil || l.Repos == nil {
		return repoList{}, bad
	}
	for _, r := range l.Repos {
		if r.Destination == "" || len(r.Attachment) > maxAttachment {
			return repoList{}, bad
		}
	}
	return l, nil
}

// after is k once its host answered l. A repository the host neither has nor
// gave up as the attachment the controller knows is missing: what the host
// says it forgot may be an earlier attachment, when it was put back to an
// image from before it attached the repository again. The undo of a setup that
// failed gives up an attachment too, but nobody gave up the repository then.
func (k knownRepo) after(l repoList) knownRepo {
	for _, r := range l.Repos {
		if r.Destination == k.destination {
			k.state, k.attachment = repoAttached, r.Attachment
			return k
		}
	}
	switch {
	case k.attachment != "" && !k.undone && slices.Contains(l.Forgotten, k.attachment):
		k.state = repoForgotten
	case k.state == repoAttached:
		k.state = repoMissing
	}
	return k
}

// checkRepos asks hostID for its repositories and records which of the held
// passwords it may still need. All of a host whose list cannot be read stay
// as they are. What a setup changed since the list was asked for, or is still
// changing, is left for the next tick: a setup that fails takes the
// repository from the host again, which is no forget.
func (w *watcher) checkRepos(ctx context.Context, hostID string) error {
	before, err := unfinished(ctx, w.deps.DB.Read())
	if err != nil {
		return err
	}
	known, err := knownRepos(ctx, w.deps.DB.Read(), hostID)
	if err != nil || len(known) == 0 {
		return err
	}
	raw, err := w.deps.Dispatch.Read(ctx, watchPrincipal, hostID, refRepoList, json.RawMessage(`{}`))
	if err != nil {
		return err
	}
	list, err := readRepoList(raw)
	if err != nil {
		return err
	}
	known = slices.DeleteFunc(known, func(k knownRepo) bool { return k.after(list) == k })
	if len(known) == 0 {
		return nil
	}
	return w.deps.DB.Write(ctx, func(tx *sql.Tx) error {
		now, err := unfinished(ctx, tx)
		if err != nil {
			return err
		}
		for _, k := range known {
			if before.at(hostID, k.destination) || now.at(hostID, k.destination) {
				continue
			}
			next := k.after(list)
			if _, err := tx.ExecContext(ctx, `UPDATE backups_repo_passwords SET state = ?, attachment = ?, revision = revision + 1
				WHERE host_id = ? AND destination_id = ? AND revision = ?`,
				next.state, next.attachment, hostID, k.destination, k.revision); err != nil {
				return fmt.Errorf("backups: record the repositories of %s: %w", hostID, err)
			}
		}
		return nil
	})
}
