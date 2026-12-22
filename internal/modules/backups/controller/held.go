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

// Which hosts have a repository at a destination, and which of the repository
// passwords the controller holds a host may still need. When a host is lost,
// only that copy and the recovery kit open its backups, so a password counts
// as forgotten only once its host says that it gave the repository up. That
// the host no longer has the repository is not enough: one that was rebuilt
// or put back to an older image lacks it too, and needs the password to
// attach it again.
//
// A held password also says that an admin wants the host at the destination,
// since only a setup and an adoption store one. Without it there is only the
// host's word, which is enough to show the host there, but not to send it the
// credentials, which every host at the destination shares.

// The states of a host's repository, as migration 0002 defines them.
const (
	repoAttached  = "attached"
	repoMissing   = "missing"
	repoForgotten = "forgotten"
)

// These bound what a host's answer makes the controller store.
const (
	maxAttachment = 64
	maxLocation   = 2048
)

// setupLock is the lock key the engine holds for backups.repo.init, the
// module's one composite, until it or its undo has ended.
const setupLock = "composite:" + moduleID

var refRepoList = core.ActionRef{Name: moduleID + ".repo.list", Version: 1}

// reposPrincipal reads the hosts' repositories as an admin, whom alone a host
// tells where they are.
var reposPrincipal = core.Principal{Actor: watchPrincipal.Actor, Scope: core.ScopeAdmin}

// holder is a host with a repository at a destination, or whose password for
// one the controller still holds; Name is its last one once its record is
// gone.
type holder struct {
	ID, Name string
	Revision int
	Password bool   // the controller holds the repository's password
	Location string // where the repository lies, "" when that is not known
}

// holders are the hosts whose repository passwords for destination id the
// controller holds, those that no longer use it included, and those that have
// a repository there whose password it lacks.
func holders(ctx context.Context, q querier, id string) ([]holder, error) {
	rows, err := q.QueryContext(ctx, `SELECT p.host_id, coalesce(h.name, nullif(p.host_name, ''), p.host_id), p.revision,
			p.password_ct IS NOT NULL, p.location
		FROM backups_repo_passwords p LEFT JOIN core_hosts h ON h.id = p.host_id
		WHERE p.destination_id = ? AND (p.password_ct IS NOT NULL OR h.id IS NOT NULL) ORDER BY 2 COLLATE NOCASE, 1`, id)
	if err != nil {
		return nil, fmt.Errorf("backups: read the passwords held for destination %s: %w", id, err)
	}
	defer func() { _ = rows.Close() }()
	var out []holder
	for rows.Next() {
		var h holder
		if err := rows.Scan(&h.ID, &h.Name, &h.Revision, &h.Password, &h.Location); err != nil {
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

// setRepo records the repository at location that the password held for hostID
// at destination destID opens, and the attachment as which the host has it.
// Without one the host has yet to attach it, and a forget of an earlier
// attachment says nothing of that.
func setRepo(ctx context.Context, tx *sql.Tx, hostID, destID, location, attachment string) error {
	state := repoAttached
	if attachment == "" {
		state = repoMissing
	}
	_, err := tx.ExecContext(ctx, `UPDATE backups_repo_passwords SET state = ?, attachment = ?, location = ?, revision = revision + 1
		WHERE host_id = ? AND destination_id = ?`, state, attachment, location, hostID, destID)
	if err != nil {
		return fmt.Errorf("backups: record the repository of %s at %s: %w", hostID, destID, err)
	}
	return nil
}

// knownRepo is what the controller knew of a host's repository at a
// destination before it asked the host for its list; state is "" when it knew
// of none.
type knownRepo struct {
	destination       string
	target            Target
	attachment, state string
	location          string // where it lies, "" when that is not known
	undone            bool   // the setup that attached it failed and was undone
	pushed, version   int    // the credentials version delivered, and the one the host lists
	revision          int
	password          bool // the controller holds its password
}

func (k knownRepo) elsewhere() bool { return k.target.elsewhere(k.password, k.location) }

// knownRepos has one entry for each destination.
func knownRepos(ctx context.Context, q querier, hostID string) ([]knownRepo, error) {
	rows, err := q.QueryContext(ctx, `SELECT d.id, d.kind, d.fields_json, coalesce(p.attachment, ''), coalesce(p.state, ''), coalesce(p.location, ''),
			EXISTS (SELECT 1 FROM core_composite_steps s JOIN core_changes c ON c.id = s.change_id
				WHERE s.child_change_id = p.attachment AND c.state = 'reverted' AND c.output_json IS NULL),
			coalesce(p.pushed_version, 0), coalesce(p.host_version, 0), coalesce(p.revision, 0), p.password_ct IS NOT NULL
		FROM backups_destinations d LEFT JOIN backups_repo_passwords p ON p.destination_id = d.id AND p.host_id = ?`, hostID)
	if err != nil {
		return nil, fmt.Errorf("backups: read the known repositories of %s: %w", hostID, err)
	}
	defer func() { _ = rows.Close() }()
	var out []knownRepo
	for rows.Next() {
		var k knownRepo
		var d row
		var f string
		if err := rows.Scan(&d.ID, &d.Kind, &f, &k.attachment, &k.state, &k.location, &k.undone, &k.pushed, &k.version, &k.revision, &k.password); err != nil {
			return nil, fmt.Errorf("backups: read the known repositories of %s: %w", hostID, err)
		}
		if err := json.Unmarshal([]byte(f), &d.Fields); err != nil {
			return nil, fmt.Errorf("backups: destination %s fields: %w", d.ID, err)
		}
		k.destination, k.target = d.ID, d.target()
		out = append(out, k)
	}
	return out, rows.Err()
}

// repoList is the part of a host's backups.repo.list the controller reads.
type repoList struct {
	Repos []struct {
		Destination        string `json:"destination"`
		Location           string `json:"location"`
		Attachment         string `json:"attachment"`
		CredentialsVersion int    `json:"credentialsVersion"`
	} `json:"repos"`
	Forgotten []string `json:"forgotten"`
}

func readRepoList(raw json.RawMessage) (repoList, error) {
	var l repoList
	bad := errors.New("the answer is no repository list")
	if err := json.Unmarshal(raw, &l); err != nil || l.Repos == nil {
		return repoList{}, bad
	}
	named := map[string]bool{}
	for _, r := range l.Repos {
		if r.Destination == "" || named[r.Destination] || len(r.Attachment) > maxAttachment || len(r.Location) > maxLocation {
			return repoList{}, bad
		}
		named[r.Destination] = true
	}
	return l, nil
}

// holds reports whether location is a host's repository at t. An sftp location
// names the user it was made with, who may be another one by now.
func (t Target) holds(location string) bool {
	if t.Kind == KindSFTP {
		t.User, _, _ = strings.Cut(strings.TrimPrefix(strings.TrimPrefix(location, "sftp:"), "//"), "@")
	}
	host, ok := strings.CutPrefix(location, t.Base()+"/")
	return ok && repoHostPattern().MatchString(host)
}

// elsewhere reports whether a repository a host lists for the destination t
// lies at another place, as after the controller was restored from a backup
// older than the destination's move. What a held password opens lies at t.
func (t Target) elsewhere(password bool, location string) bool {
	return !password && location != "" && !t.holds(location)
}

// after is k once its host answered l. A repository the host neither has nor
// gave up as the attachment the controller knows is missing: what the host
// says it forgot may be an earlier attachment, when it was put back to an
// image from before it attached the repository again. The undo of a setup that
// failed gives up an attachment too, but nobody gave up the repository then.
// Without a password there is nothing to keep of one the host does not have.
// An image also brings back the credentials of its time, so these are pushed
// again.
func (k knownRepo) after(l repoList) knownRepo {
	for _, r := range l.Repos {
		if r.Destination != k.destination {
			continue
		}
		k.state, k.attachment, k.version = repoAttached, r.Attachment, r.CredentialsVersion
		k.pushed = min(k.pushed, k.version)
		if !k.password || k.target.holds(r.Location) {
			k.location = r.Location
		}
		return k
	}
	switch {
	case !k.password:
		k.state, k.attachment, k.location = "", "", ""
	case k.attachment != "" && !k.undone && slices.Contains(l.Forgotten, k.attachment):
		k.state = repoForgotten
	case k.state == repoAttached:
		k.state = repoMissing
	}
	return k
}

// checkRepos asks hostID for its repositories and records those it has and
// which of the held passwords it may still need. All of a host whose list
// cannot be read stay as they are. What a setup changed since the list was
// asked for, or is still changing, is left for the next tick: a setup that
// fails takes the repository from the host again, which is no forget.
func (w *watcher) checkRepos(ctx context.Context, hostID string) error {
	before, err := unfinished(ctx, w.deps.DB.Read())
	if err != nil {
		return err
	}
	known, err := knownRepos(ctx, w.deps.DB.Read(), hostID)
	if err != nil {
		return err
	}
	raw, err := w.deps.Dispatch.Read(ctx, reposPrincipal, hostID, refRepoList, json.RawMessage(`{}`))
	if err != nil {
		return err
	}
	list, err := readRepoList(raw)
	if err != nil {
		return err
	}
	if err := w.tellUnknown(ctx, hostID, list); err != nil {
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
			if err := k.record(ctx, tx, hostID, next); err != nil {
				return fmt.Errorf("backups: record the repositories of %s: %w", hostID, err)
			}
			if next.elsewhere() && !k.elsewhere() {
				w.log.Warn("backups: a host's repository is not where its destination is, as after a restore of the controller to before the destination was moved",
					"host", hostID, "destination", k.destination)
			}
		}
		return nil
	})
}

// tellUnknown logs, whenever it changes, how many repositories of hostID are at
// destinations the controller does not have: nothing else shows them.
func (w *watcher) tellUnknown(ctx context.Context, hostID string, l repoList) error {
	ids := make([]string, len(l.Repos))
	for i, r := range l.Repos {
		ids[i] = r.Destination
	}
	raw, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	var n int
	if err := w.deps.DB.Read().QueryRowContext(ctx, `SELECT count(*) FROM json_each(?) WHERE value NOT IN (SELECT id FROM backups_destinations)`,
		string(raw)).Scan(&n); err != nil {
		return fmt.Errorf("backups: look for the destinations of %s: %w", hostID, err)
	}
	if was, _ := w.unknown.Swap(hostID, n); n > 0 && was != n {
		w.log.Warn("backups: a host has repositories at destinations the controller does not have, as after a restore of the controller to before they were added",
			"host", hostID, "repositories", n)
	}
	return nil
}

// record stores next in place of k, unless k has changed since it was read.
// A repository seen for the first time starts with no pushed version: which
// credentials its host holds is not known, not even from their number, since
// a controller restored from a backup gives its numbers a second time.
func (k knownRepo) record(ctx context.Context, tx *sql.Tx, hostID string, next knownRepo) error {
	var err error
	switch {
	case next.state == "":
		_, err = tx.ExecContext(ctx, `DELETE FROM backups_repo_passwords
			WHERE host_id = ? AND destination_id = ? AND revision = ? AND password_ct IS NULL`, hostID, k.destination, k.revision)
	case k.state == "":
		_, err = tx.ExecContext(ctx, `INSERT INTO backups_repo_passwords (host_id, destination_id, host_name, host_version, location, attachment, state)
			SELECT h.id, d.id, h.name, ?, ?, ?, ? FROM core_hosts h, backups_destinations d WHERE h.id = ? AND d.id = ?
			ON CONFLICT DO NOTHING`, next.version, next.location, next.attachment, next.state, hostID, k.destination)
	default:
		_, err = tx.ExecContext(ctx, `UPDATE backups_repo_passwords SET state = ?, attachment = ?, location = ?,
			pushed_version = min(pushed_version, ?), host_version = ?, revision = revision + 1
			WHERE host_id = ? AND destination_id = ? AND revision = ?`,
			next.state, next.attachment, next.location, next.pushed, next.version, hostID, k.destination, k.revision)
	}
	return err
}

// AfterRestore makes every held password of a restored controller database
// count as needed: the host may have attached a repository again that it had
// forgotten when the backup was taken. Its next list says whether the forget
// still stands. The hosts may also hold newer credentials than those of the
// backup, so it records the version of these and forgets the hosts'. A
// database without the module's schema, because its migrations failed, has
// nothing to change.
func AfterRestore(ctx context.Context, tx *sql.Tx) error {
	var states int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('backups_repo_passwords') WHERE name = 'state'`).Scan(&states); err != nil {
		return fmt.Errorf("backups: look up the held passwords: %w", err)
	}
	if states == 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE backups_repo_passwords SET state = ?, revision = revision + 1 WHERE state = ?`,
		repoMissing, repoForgotten); err != nil {
		return fmt.Errorf("backups: record the held passwords as needed: %w", err)
	}
	for _, q := range []string{
		`UPDATE backups_destinations SET restored_version = credentials_version WHERE restored_version = 0`,
		`UPDATE backups_repo_passwords SET host_version = 0`,
	} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("backups: record the credentials versions of the backup: %w", err)
		}
	}
	return nil
}
