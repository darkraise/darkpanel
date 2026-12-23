package controller

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// Which hosts have a repository at a destination, which of the repository
// passwords the controller holds a host may still need, and which hosts are
// sent the destination's credentials.
//
// When a host is lost, only the controller's copy of the password and the
// recovery kit open its backups, so a password counts as forgotten only once
// its host says that it gave the repository up. That the host no longer has
// the repository is not enough: one that was rebuilt or put back to an older
// image lacks it too, and needs the password to attach it again.
//
// Every host at the destination shares its credentials, so these go only to a
// host an admin of the fleet put there, as long as its repository was not given
// up since. Only such a host holds up a change of the destination, too: whoever
// controls a host can make it say that it has a repository, or still has one,
// wherever and with whatever credentials. That is shown, and a delete of the
// destination asks about the host.

// setupOver is the SQL condition that the change by which an admin set the
// repository of p up has not completed, or was undone.
const setupOver = `EXISTS (SELECT 1 FROM core_changes c WHERE c.id = p.set_up_by AND c.state != 'completed')`

// stands is the SQL condition that an admin's setup of the repository of p, or
// the adoption of its password, stands. The host's word can end it too, but
// nothing waits for that. The ids of the controller's changes rise, so they
// tell whether the host was told to give the repository up before the setup
// began: a setup that was running then is over as well.
const stands = `(p.set_up_by != '' AND NOT ` + setupOver + `
	AND NOT EXISTS (SELECT 1 FROM backups_given_up g
		WHERE g.host_id = p.host_id AND g.destination_id = p.destination_id AND g.at >= p.set_up_by))`

// newestChange is the SQL value that backups_given_up.at takes.
const newestChange = `(SELECT max(id) FROM core_changes)`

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
	// maxVersionsBehind is how many credentials versions a controller restored
	// from a backup may be behind its hosts.
	maxVersionsBehind = 1000
)

// setupLock is the lock key the engine holds for backups.repo.init, the
// module's one composite, until it or its undo has ended or was given up.
const setupLock = "composite:" + moduleID

var refRepoList = core.ActionRef{Name: moduleID + ".repo.list", Version: 1}

// reposPrincipal reads the hosts' repositories as an admin, whom alone a host
// tells where they are.
var reposPrincipal = core.Principal{Actor: watchPrincipal.Actor, Scope: core.ScopeAdmin}

// holder is a host for whose repository at a destination the controller keeps
// passwords; Name is its last one once its record is gone.
type holder struct {
	ID, Name string
	// Held says that the controller holds the repository's password. Without it
	// there is only the one made for a setup that did not complete.
	Held bool
	Mark string // changes with the passwords, and only with them
}

// holders are the hosts for whose repositories at destination id the controller
// keeps passwords, those that no longer use it included.
func holders(ctx context.Context, q querier, id string) ([]holder, error) {
	rows, err := q.QueryContext(ctx, `SELECT p.host_id, coalesce(h.name, nullif(p.host_name, ''), p.host_id), max(p.held), group_concat(p.mark, ',' ORDER BY p.mark)
		FROM (SELECT host_id, host_name, 1 AS held, hex(password_ct) AS mark FROM backups_repo_passwords
				WHERE destination_id = ?1 AND password_ct IS NOT NULL
			UNION ALL SELECT host_id, host_name, 0, hex(password_ct) FROM backups_spare_passwords WHERE destination_id = ?1) p
		LEFT JOIN core_hosts h ON h.id = p.host_id
		GROUP BY p.host_id ORDER BY 2 COLLATE NOCASE, 1`, id)
	if err != nil {
		return nil, fmt.Errorf("backups: read the passwords held for destination %s: %w", id, err)
	}
	defer func() { _ = rows.Close() }()
	var out []holder
	for rows.Next() {
		var h holder
		if err := rows.Scan(&h.ID, &h.Name, &h.Held, &h.Mark); err != nil {
			return nil, fmt.Errorf("backups: read the passwords held for destination %s: %w", id, err)
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// PasswordsOf are the names of the hosts for whose repositories the controller
// with the database q keeps the password, those that gave theirs up included.
func PasswordsOf(ctx context.Context, q querier) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT DISTINCT coalesce(h.name, nullif(p.host_name, ''), p.host_id) COLLATE NOCASE AS name
		FROM backups_repo_passwords p LEFT JOIN core_hosts h ON h.id = p.host_id WHERE p.password_ct IS NOT NULL ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("backups: read whose passwords the controller keeps: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("backups: read whose passwords the controller keeps: %w", err)
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

// othersAt are the names of the hosts besides hostID that have the repository at
// location, at destination destID: one that an admin set up there, or that says
// so itself, and has not given it up.
func othersAt(ctx context.Context, q querier, hostID, destID, location string) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT h.name, p.location, p.host_location FROM backups_repo_passwords p JOIN core_hosts h ON h.id = p.host_id
		WHERE p.destination_id = ? AND p.host_id != ? AND p.state != '`+repoForgotten+`' ORDER BY h.name COLLATE NOCASE`, destID, hostID)
	if err != nil {
		return nil, fmt.Errorf("backups: read the hosts at destination %s: %w", destID, err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var name, recorded, said string
		if err := rows.Scan(&name, &recorded, &said); err != nil {
			return nil, fmt.Errorf("backups: read the hosts at destination %s: %w", destID, err)
		}
		// A destination that moved since has the repository under the same name.
		if at := path.Base(location); path.Base(recorded) == at || path.Base(said) == at {
			out = append(out, name)
		}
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
type setup struct{ Change, State, Host, Destination string }

func (s setup) at(hostID, destID string) bool { return s.Host == hostID && s.Destination == destID }

// unfinished is the setup in progress, its fields empty when there is none:
// the engine runs one at a time.
func unfinished(ctx context.Context, q querier) (setup, error) {
	var s setup
	var raw string
	err := q.QueryRowContext(ctx, `SELECT c.id, c.state, c.input_json FROM core_locks l JOIN core_changes c ON c.id = l.owner
		WHERE l.key = ?`, setupLock).Scan(&s.Change, &s.State, &raw)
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

// refusal says that s is in the way and how to end it: a host can leave it
// waiting for good.
func (s setup) refusal(ctx context.Context, q querier, code errcode.Code, destination string) error {
	name := s.Host
	if err := q.QueryRowContext(ctx, `SELECT name FROM core_hosts WHERE id = ?`, s.Host).Scan(&name); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("backups: read host %s: %w", s.Host, err)
	}
	first := "let it end, or"
	if s.State == core.StateQuarantined {
		first = "it ran when the backup was taken that the controller was restored from: settle it with darkpanel controller quarantine resolve " +
			s.Change + " repair, then"
	}
	return errcode.New(code, fmt.Sprintf("change %s is still setting up the repository of %s at destination %s; %s "+
		"give it up with darkpanel change release %s --reason <why>", s.Change, name, destination, first, s.Change))
}

// notInSetup refuses while a setup at destination r is unfinished: its host
// may have the repository already, with a password the controller still
// counts as forgotten or does not hold yet.
func notInSetup(ctx context.Context, q querier, r row) error {
	s, err := unfinished(ctx, q)
	if err != nil || s.Destination != r.ID {
		return err
	}
	return s.refusal(ctx, q, errcode.BackupsDestinationInUse, r.Name)
}

// setRepo records that change set up the repository at location that the
// password held for hostID at destination destID opens, and the attachment as
// which the host has it. Without one the host has yet to attach it, and a
// forget of an earlier attachment says nothing of that.
func setRepo(ctx context.Context, tx *sql.Tx, hostID, destID, location, attachment, change string) error {
	state := repoAttached
	if attachment == "" {
		state = repoMissing
	}
	_, err := tx.ExecContext(ctx, `UPDATE backups_repo_passwords SET state = ?, attachment = ?, location = ?, set_up_by = ?, from_backup = 0,
		revision = revision + 1 WHERE host_id = ? AND destination_id = ?`, state, attachment, location, change, hostID, destID)
	if err == nil {
		_, err = tx.ExecContext(ctx, `DELETE FROM backups_given_up WHERE host_id = ? AND destination_id = ? AND at != '' AND at < ?`,
			hostID, destID, change)
	}
	if err != nil {
		return fmt.Errorf("backups: record the repository of %s at %s: %w", hostID, destID, err)
	}
	return nil
}

// givenUp is "" as long as nothing in force takes the credentials of destination
// destID from host hostID, and changes with whatever does. That is hashed, since
// a host chooses the ids of its plans.
func givenUp(ctx context.Context, q querier, hostID, destID string) (string, error) {
	var by string
	if err := q.QueryRowContext(ctx, `SELECT coalesce(group_concat(origin || ' ' || at, ', ' ORDER BY at, origin), '') FROM backups_given_up
		WHERE host_id = ? AND destination_id = ? AND at != ''`, hostID, destID).Scan(&by); err != nil {
		return "", fmt.Errorf("backups: read whether %s gave its repository up: %w", hostID, err)
	}
	if by == "" {
		return "", nil
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(by))), nil
}

// undone reports whether the newest setup of the repository of host hostID at
// destination destID that had completed was undone since. A setup that failed is
// undone too, without an output.
func undone(ctx context.Context, q querier, hostID, destID string) (bool, error) {
	var state string
	err := q.QueryRowContext(ctx, `SELECT state FROM core_changes WHERE action IN (?, ?) AND output_json IS NOT NULL
		AND input_json ->> '$.hostId' = ? AND input_json ->> '$.destination' = ? ORDER BY id DESC LIMIT 1`,
		refInit.Name, refAdopt.Name, hostID, destID).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("backups: read the setups of %s: %w", hostID, err)
	}
	return state != core.StateCompleted, nil
}

// ForgetPlanned records that plan planID asks host hostID to forget its
// repository.
func ForgetPlanned(ctx context.Context, tx *sql.Tx, hostID, planID string, input json.RawMessage) error {
	var in struct {
		Destination string `json:"destination"`
	}
	if err := json.Unmarshal(input, &in); err != nil {
		return fmt.Errorf("backups: read what plan %s forgets: %w", planID, err)
	}
	// A plan that was not applied in time leaves the index.
	_, err := tx.ExecContext(ctx, `DELETE FROM backups_given_up WHERE at = '' AND origin NOT IN (SELECT plan_id FROM core_plan_index)`)
	if err == nil {
		_, err = tx.ExecContext(ctx, `INSERT INTO backups_given_up (origin, host_id, destination_id) VALUES (?, ?, ?)`,
			planID, hostID, in.Destination)
	}
	if err != nil {
		return fmt.Errorf("backups: record what plan %s forgets: %w", planID, err)
	}
	return nil
}

// ForgetSent ends the setup of the repository that plan planID asks host hostID
// to forget, from before the host is asked: whatever it answers, it is sent no
// credentials. Only a refusal, which leaves no change, has the setup stand as
// before. The host chooses when it refuses, so that comes too late once the
// credentials changed: whoever changed them was told that the host is not sent
// them. It stays too late when the plan is sent once more. The host counts as
// without the repository until it lists it again, since what it said of it was
// before it was asked.
func ForgetSent(ctx context.Context, tx *sql.Tx, hostID, planID string, sent bool) error {
	const version = `(SELECT credentials_version FROM backups_destinations WHERE id = destination_id)`
	if !sent {
		if _, err := tx.ExecContext(ctx, `UPDATE backups_given_up SET at = '' WHERE origin = ? AND host_id = ? AND version = `+version,
			planID, hostID); err != nil {
			return fmt.Errorf("backups: record that plan %s forgot nothing: %w", planID, err)
		}
		return nil
	}
	res, err := tx.ExecContext(ctx, `UPDATE backups_given_up SET at = `+newestChange+`, version = iif(at = '', coalesce(`+version+`, 0), version)
		WHERE origin = ? AND host_id = ?`, planID, hostID)
	var n int64
	if err == nil {
		n, err = res.RowsAffected()
	}
	if err == nil && n == 0 {
		return errcode.New(errcode.PlanNotFound, "the controller has no record of what plan "+planID+" forgets; plan again")
	}
	if err == nil {
		_, err = tx.ExecContext(ctx, `UPDATE backups_repo_passwords SET state = ?, revision = revision + 1
			WHERE state = ? AND password_ct IS NOT NULL AND host_id = ?
				AND destination_id = (SELECT destination_id FROM backups_given_up WHERE origin = ? AND host_id = ?)`,
			repoMissing, repoAttached, hostID, planID, hostID)
	}
	if err != nil {
		return fmt.Errorf("backups: record that plan %s was sent: %w", planID, err)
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
	location, claimed string // where an admin set it up, and where the host says it is; "" for neither
	undone            bool   // the setup that attached it failed and was undone
	setUp, stands     bool   // an admin's setup of it is recorded, and stands
	over              bool   // the setup recorded was undone or failed; one that is about to complete is not over
	pushed, version   int    // the credentials version delivered, and the one the host lists
	current           int    // the destination's own
	revision          int
	password          bool // the controller holds its password
}

// withheld reports whether the host has the repository although no setup of it
// stands, and so is sent no credentials.
func (k knownRepo) withheld() bool { return k.state == repoAttached && !k.stands }

func (k knownRepo) elsewhere() bool { return k.target.elsewhere(k.location, k.claimed) }

// knownRepos has one entry for each destination.
func knownRepos(ctx context.Context, q querier, hostID string) ([]knownRepo, error) {
	rows, err := q.QueryContext(ctx, `SELECT d.id, d.kind, d.fields_json, coalesce(p.attachment, ''), coalesce(p.state, ''),
			coalesce(p.location, ''), coalesce(p.host_location, ''), EXISTS (SELECT 1 FROM core_composite_steps s JOIN core_changes c ON c.id = s.change_id
				WHERE s.child_change_id = p.attachment AND s.host_id = p.host_id AND c.state = 'reverted' AND c.output_json IS NULL),
			coalesce(p.set_up_by != '', 0), coalesce(`+stands+`, 0),
			EXISTS (SELECT 1 FROM core_changes c WHERE c.id = p.set_up_by AND c.state NOT IN ('completed', 'applying')),
			coalesce(p.pushed_version, 0), coalesce(p.host_version, 0), d.credentials_version, coalesce(p.revision, 0), p.password_ct IS NOT NULL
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
		if err := rows.Scan(&d.ID, &d.Kind, &f, &k.attachment, &k.state, &k.location, &k.claimed, &k.undone, &k.setUp, &k.stands, &k.over,
			&k.pushed, &k.version, &k.current, &k.revision, &k.password); err != nil {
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
		if r.Destination == "" || named[r.Destination] || len(r.Attachment) > maxAttachment || len(r.Location) > maxLocation || r.CredentialsVersion < 0 {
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

// elsewhere reports whether a host says that its repository lies at another
// place than the controller has it, claimed "" when the host names none: not at
// t, as after the controller was restored from a backup older than a move of
// the destination, or not at the place recorded, "" when no admin set it up.
func (t Target) elsewhere(recorded, claimed string) bool {
	return claimed != "" && (!t.holds(claimed) || recorded != "" && path.Base(claimed) != path.Base(recorded))
}

// after is k once its host answered l. A repository the host neither has nor
// gave up as the attachment the controller knows is missing: what the host
// says it forgot may be an earlier attachment, when it was put back to an
// image from before it attached the repository again. The undo of a setup that
// failed gives up an attachment too, but nobody gave up the repository then.
// Without a password there is nothing to keep of one the host does not have.
// An image also brings back the credentials of its time, so these are pushed
// again. An admin's setup ends with the attachment that was given up, whatever
// the host has instead by now, and nothing in l brings it back.
func (k knownRepo) after(l repoList) knownRepo {
	forgot := k.attachment != "" && !k.undone && slices.Contains(l.Forgotten, k.attachment)
	k.stands = k.stands && !forgot
	k.setUp = k.setUp && !k.over && !forgot
	for _, r := range l.Repos {
		if r.Destination != k.destination {
			continue
		}
		k.state, k.attachment, k.version, k.claimed = repoAttached, r.Attachment, r.CredentialsVersion, r.Location
		k.pushed = min(k.pushed, k.version)
		return k
	}
	k.claimed = ""
	switch {
	case !k.password:
		k.state, k.attachment = "", ""
	case forgot:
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
	for _, k := range known {
		if v := k.after(list).version; v > k.current+maxVersionsBehind {
			return fmt.Errorf("the answer claims credentials version %d of destination %s, which has version %d", v, k.destination, k.current)
		}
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
			if next.withheld() && !k.withheld() {
				w.log.Warn("backups: a host has a repository at a destination where no setup by an admin stands; it is sent no credentials",
					"host", hostID, "destination", k.destination)
			}
			if next.elsewhere() && !k.elsewhere() {
				w.log.Warn("backups: a host says that its repository is not where its destination is, or not where an admin set it up",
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
		_, err = tx.ExecContext(ctx, `INSERT INTO backups_repo_passwords (host_id, destination_id, host_name, offered_version, host_version, host_location, attachment, state)
			SELECT h.id, d.id, h.name, coalesce((SELECT max(s.offered_version) FROM backups_spare_passwords s WHERE s.host_id = h.id AND s.destination_id = d.id), 0),
				?, ?, ?, ? FROM core_hosts h, backups_destinations d WHERE h.id = ? AND d.id = ?
			ON CONFLICT DO NOTHING`, next.version, next.claimed, next.attachment, next.state, hostID, k.destination)
	default:
		_, err = tx.ExecContext(ctx, `UPDATE backups_repo_passwords SET state = ?, attachment = ?, host_location = ?, set_up_by = iif(?, set_up_by, ''),
			pushed_version = min(pushed_version, ?), host_version = ?, revision = revision + 1
			WHERE host_id = ? AND destination_id = ? AND revision = ?`,
			next.state, next.attachment, next.claimed, next.setUp, next.pushed, next.version, hostID, k.destination, k.revision)
	}
	return err
}

// AfterRestore makes every held password of a restored controller database
// count as needed: the host may have attached a repository again that it had
// forgotten when the backup was taken. Its next list says whether the forget
// still stands. Nor does the backup say what was given up after it was taken,
// so no host is sent credentials before an admin says so, not even one whose
// setup it has. The hosts may also hold newer credentials than those of the
// backup, so it records the version of these and forgets the hosts'. A database
// without the module's schema, because its migrations failed, has nothing to
// change.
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
		`UPDATE backups_repo_passwords SET host_version = 0, from_backup = set_up_by != ''`,
	} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("backups: record what the backup says of the hosts: %w", err)
		}
	}
	return nil
}
