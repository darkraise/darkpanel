package backups

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
	"github.com/darkraise/darkpanel/internal/modules/databases"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

const (
	restoreKindGlobals = "globals"
	// maxGlobalsFile bounds the globals file a restore reads into memory;
	// the databases module writes none larger.
	maxGlobalsFile = 16 << 20
	// instanceAskTimeout bounds the statement that lists an instance's
	// databases.
	instanceAskTimeout = time.Minute
)

// Seams for tests.
var (
	instanceExecer = func(d *dockerapi.Client) databases.Execer { return d }
	createDatabase = databases.CreateDatabase
)

// unconfirmedDump follows a snapshot's id in the refusals of one.
const unconfirmedDump = " is a database dump, and nothing here records that it finished"

var errLoadEnded = errors.New("the load command ended before the dump did")

// ofInstance reports whether a restore of kind writes into a database
// instance.
func ofInstance(kind string) bool { return kind == restoreKindDatabase || kind == restoreKindGlobals }

// database reads what a restore of the kind:db snapshot snap writes. Its
// tags come from the repository: the instance must be one this host has,
// the database's name one a dump command takes, and the snapshot's one path
// the file that instance's engine writes.
func (h restoreInplace) database(ctx context.Context, env core.Env, t inplaceTarget, snap resticSnapshot, in RestoreInplaceInput) (inplaceTarget, error) {
	short := shortID(snap.ID)
	name, db := tagValue(snap.Tags, "instance:"), tagValue(snap.Tags, "db:")
	switch {
	case in.Kind == restoreKindGlobals && db != "":
		return t, invalid("/kind", "snapshot "+short+" is the dump of a database, not of an instance's users and grants; choose database")
	case in.Kind == restoreKindDatabase && db == "":
		return t, invalid("/kind", "snapshot "+short+" holds an instance's users and grants, not a database; choose globals")
	// A MySQL dump that was cut short can load without an error, so one that
	// may be cut never runs over what the instance has.
	case snap.Unconfirmed && in.Kind == restoreKindGlobals:
		return t, invalid("/snapshot", "snapshot "+short+unconfirmedDump+"; restore a copy of it instead")
	case snap.Unconfirmed && in.NewName == "":
		return t, invalid("/newName", "snapshot "+short+unconfirmedDump+
			"; give the name of a database the instance does not have, or restore a copy of it")
	}
	inst, err := databases.LoadInstance(ctx, env.DB, env.Sealer, name)
	switch {
	case err != nil && errcode.From(err).Code == errcode.NotFound:
		return t, core.Definite(errcode.New(errcode.NotFound, fmt.Sprintf(
			"snapshot %s was taken of database instance %q, which this host does not have; create the instance first, or restore a copy of the dump", short, name)))
	case err != nil:
		return t, err
	}
	t.inst = inst
	file := globalsFile(inst)
	if in.Kind == restoreKindDatabase {
		if !databases.DumpableName(db) {
			return t, invalid("/snapshot", "snapshot "+short+" names a database whose name is not understood")
		}
		file = dumpFile(inst, db)
		t.source, t.db = db, db
		if in.NewName != "" {
			if in.NewName == db && !snap.Unconfirmed {
				return t, invalid("/newName", in.NewName+" is the database the snapshot was taken of; leave the new name out to restore it in place")
			}
			if err := databases.CheckDatabaseName(inst.Engine, "/newName", in.NewName); err != nil {
				return t, core.Definite(err)
			}
			t.db = in.NewName
		}
	}
	// A snapshot with another path is a dump of an instance of this name
	// that ran the other engine, or no dump at all.
	if len(snap.Paths) != 1 || snap.Paths[0] != "/"+file {
		return t, invalid("/snapshot", fmt.Sprintf("snapshot %s does not hold /%s, the dump %s instance %s loads; restore a copy of it instead",
			short, file, inst.Engine, inst.Name))
	}
	t.file = "/" + file
	return t, nil
}

// instanceDatabases lists the databases of inst, which also tells that the
// instance answers.
func instanceDatabases(ctx context.Context, api databases.Execer, inst databases.Instance, secrets []string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, instanceAskTimeout)
	defer cancel()
	names, err := databases.DatabaseNames(ctx, api, inst)
	if err != nil {
		as := errcode.Unavailable
		code, cause := failure(err, append(slices.Clone(secrets), inst.SuperPassword))
		if c := errcode.Code(code); c.AdminDetail() {
			as = c
		}
		return nil, core.Definite(errcode.New(as, fmt.Sprintf(
			"database instance %s does not answer, so nothing was restored; start it and try again: %s", inst.Name, cause)))
	}
	return names, nil
}

// planDatabase is the diff of a restore into an instance, whether it takes
// a pre-restore dump, and the state of the instance its plan depends on.
func planDatabase(ctx context.Context, api databases.Execer, t inplaceTarget, in RestoreInplaceInput, snap resticSnapshot, from string, secrets []string) (
	diff []core.DiffLine, pre bool, state string, err error) {
	names, err := instanceDatabases(ctx, api, t.inst, secrets)
	if err != nil {
		return nil, false, "", err
	}
	n := t.inst.Name
	line := func(op, format string, args ...any) {
		diff = append(diff, core.DiffLine{Op: op, Text: fmt.Sprintf(format, args...)})
	}
	if in.Kind == restoreKindGlobals {
		if t.inst.Engine == databases.EnginePostgres {
			line("~", "the roles of %s are made in instance %s where it lacks them, and each gets its attributes, memberships and password from the snapshot", from, n)
		} else {
			line("~", "the accounts of %s are made in instance %s where it lacks them, and each gets the snapshot's grants; an account that exists keeps its password", from, n)
		}
		line(" ", "users and grants that the snapshot does not hold stay as they are")
		line(" ", "the statements run in the instance with its superuser's rights, and the superuser keeps the password Darkpanel holds")
		return diff, true, "globals", nil
	}
	line(" ", "the statements of the dump run in instance %s with its superuser's rights", n)
	exists := slices.Contains(names, t.db)
	switch {
	case in.NewName != "" && exists:
		return nil, false, "", invalid("/newName", fmt.Sprintf("instance %s already has a database %s; choose a name no database has", n, t.db))
	case in.NewName != "":
		line("+", "database %s is created in instance %s and loaded from the dump of %s in %s", t.db, n, t.source, from)
		if t.db != t.source {
			line(" ", "database %s is not touched", t.source)
		}
		if snap.Unconfirmed {
			line(" ", "this host has no record that the dump finished, so the new database may lack data; check it before you use it")
		}
	case exists:
		line("~", "database %s of instance %s is overwritten with its state in %s", t.db, n, from)
		line(" ", "tables and other objects that the dump does not hold stay as they are")
		if t.inst.Engine == databases.EnginePostgres {
			line(" ", "the users database %s has now keep their rights on the tables of its schema public, and get none back that they do not have now", t.db)
		}
		return diff, true, "exists", nil
	default:
		if err := databases.CheckDatabaseName(t.inst.Engine, "/snapshot", t.db); err != nil {
			return nil, false, "", core.Definite(err)
		}
		line("+", "database %s, which instance %s does not have, is created and loaded from %s", t.db, n, from)
	}
	if t.inst.Engine == databases.EnginePostgres {
		line(" ", "the database it creates is closed to every user until you grant it")
	} else {
		line(" ", "MySQL users whose grants name database %s or match its name have access to it at once; check its grants afterwards", t.db)
	}
	return diff, false, "missing", nil
}

// heldKeys refuses the restore unless the change holds exactly the compose:
// keys want, which its plan resolved.
func (r inplaceRun) heldKeys(ctx context.Context, want []string, changed string) error {
	stored, err := lifecycle.ChangeLockKeys(ctx, r.env.DB, r.env.ChangeID)
	if err != nil {
		return err
	}
	stored = slices.DeleteFunc(stored, func(k string) bool { return !strings.HasPrefix(k, composeKeyPrefix) })
	if !slices.Equal(stored, want) {
		return errcode.New(errcode.PlanStateChanged, fmt.Sprintf("%s than when the plan was made (then %s, now %s); plan again",
			changed, projectNames(stored), projectNames(want)))
	}
	return nil
}

// preDump stores what feed writes as the pre-restore dump file of the
// instance: a kind:db snapshot tagged as a restore's, with no plan: tag.
func (r inplaceRun) preDump(ctx context.Context, what, tags, file string, feed func(context.Context, io.Writer) error) (string, error) {
	s, _ := stdinSnapshot(ctx, r.rc, r.env.HostID, "darkpanel,pre-restore,restore-of:"+r.t.slug+",kind:db"+tags, what, file,
		append(slices.Clone(r.secrets), r.t.inst.SuperPassword), feed)
	if s.State != RunSucceeded || !snapshotIDPattern.MatchString(s.ID) {
		return "", errcode.New(shown(errcode.Code(s.ErrorCode)), "the pre-restore dump of "+what+" failed, so nothing was restored: "+s.Cause)
	}
	return s.ID, nil
}

// database loads the snapshot's dump into its database, after a dump of
// that database as it is now, or into a database it creates: one with a new
// name, or the one the instance no longer has.
func (r inplaceRun) database(ctx context.Context, api databases.Execer) (RestoredInplace, error) {
	t := r.t
	if err := r.heldKeys(ctx, []string{composeKeyPrefix + t.inst.Container}, "instance "+t.inst.Name+" is another Compose project"); err != nil {
		return RestoredInplace{}, core.Definite(err)
	}
	names, err := instanceDatabases(ctx, api, t.inst, r.secrets)
	if err != nil {
		return RestoredInplace{}, err
	}
	target := t.inst.Name + "/" + t.db
	out := RestoredInplace{Snapshot: r.snap.ID, Kind: r.in.Kind, Targets: []string{target}}
	pre, begun, err := r.earlier(ctx, target)
	if err != nil {
		return RestoredInplace{}, core.Definite(err)
	}
	exists := slices.Contains(names, t.db)
	switch {
	case begun:
		// An earlier attempt's dump holds the database as it was; one taken
		// now would hold it half-loaded.
		out.PreRestoreSnapshot = pre
	case r.in.NewName != "" && exists:
		return RestoredInplace{}, invalid("/newName", fmt.Sprintf("instance %s already has a database %s; choose a name no database has", t.inst.Name, t.db))
	case r.in.NewName == "" && exists:
		if out.PreRestoreSnapshot, err = r.preDump(ctx, target, ",instance:"+t.inst.Name+",db:"+t.db, dumpFile(t.inst, t.db), dumpFeed(api, t.inst, t.db)); err != nil {
			return RestoredInplace{}, err
		}
	case r.in.NewName == "":
		if err := databases.CheckDatabaseName(t.inst.Engine, "/snapshot", t.db); err != nil {
			return RestoredInplace{}, core.Definite(err)
		}
	}
	failed := func(err error, format string, args ...any) error {
		code, cause := failure(err, append(slices.Clone(r.secrets), t.inst.SuperPassword))
		return errcode.New(shown(errcode.Code(code)), fmt.Sprintf(format, args...)+": "+cause)
	}
	rights := ""
	if exists {
		left, err := r.leftRights(ctx, target)
		if err != nil {
			return RestoredInplace{}, core.Definite(err)
		}
		if rights, err = databases.TableRights(ctx, api, t.inst, t.db, left); err != nil {
			return RestoredInplace{}, failed(err, "what the users of database %s may do with its tables could not be read, so nothing was restored", t.db)
		}
	}
	return out, r.restore(ctx, out, target, 0, func(ctx context.Context) error {
		if !exists {
			if err := createDatabase(ctx, r.env, t.inst, t.db); err != nil {
				return failed(err, "database %s could not be created in instance %s", t.db, t.inst.Name)
			}
			if rights, err = databases.NewTableRights(ctx, api, t.inst, t.db); err != nil {
				return failed(err, "database %s was created, but it could not be read, so nothing was loaded", t.db)
			}
		}
		if err := r.keepRights(ctx, target, rights); err != nil {
			return err
		}
		lerr := r.load(ctx, api)
		// A load that failed has made tables too.
		if err := databases.RepeatRights(ctx, api, t.inst, t.db, rights); err != nil {
			if lerr == nil {
				lerr = failed(err, "the dump was loaded, but the users of database %s did not get their rights on its tables back", t.db)
			}
			return lerr
		}
		left := ""
		if lerr != nil {
			// It may have dropped tables and not made them again.
			if left, err = databases.TableRights(ctx, api, t.inst, t.db, rights); err != nil {
				return lerr
			}
		}
		return cmp.Or(lerr, r.keepRights(ctx, target, left))
	})
}

// leftRights is what the last restore of the database target went by that did
// not get to its end, "" when there is none: it took tables along, or their
// rights, that the next one has to give back. It counts as long as its
// pre-restore dump is kept.
func (r inplaceRun) leftRights(ctx context.Context, target string) (string, error) {
	var rights string
	err := r.env.DB.Read().QueryRowContext(ctx, `SELECT rights FROM backups_restores WHERE kind = '`+restoreKindDatabase+`' AND target = ? AND rights != ''
		AND created_at > ? ORDER BY created_at DESC, id DESC LIMIT 1`, target, r.env.Clock.Now().Add(-preRestoreKept).UTC().Format(timeFormat)).Scan(&rights)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("backups: read the last restore of %s: %w", target, err)
	}
	return rights, nil
}

// keepRights records what this restore of the database target goes by, and "" at
// its end, in the place of what an earlier one left.
func (r inplaceRun) keepRights(ctx context.Context, target, rights string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	if err := r.env.DB.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE backups_restores SET rights = CASE id WHEN ? THEN ? ELSE '' END WHERE kind = '`+restoreKindDatabase+`' AND target = ?`,
			r.env.ChangeID, rights, target)
		return err
	}); err != nil {
		return fmt.Errorf("backups: record the rights on the tables of %s: %w", target, err)
	}
	return nil
}

// load streams the dump out of the snapshot into the load command. Both
// must succeed: a command whose input ends early cannot tell a cut dump from
// a whole one, and may exit 0 on half of it.
func (r inplaceRun) load(ctx context.Context, api databases.Execer) error {
	t := r.t
	secrets := append(slices.Clone(r.secrets), t.inst.SuperPassword)
	pr, pw := io.Pipe()
	dumped := make(chan error, 1)
	go func() {
		err := resticPipe(ctx, r.rc, nil, pw, "dump", r.snap.ID, t.file)
		_ = pw.CloseWithError(err)
		dumped <- err
	}()
	cmd := databases.LoadCmd(t.inst, t.db)
	code, tail, loadErr := api.ExecAttach(ctx, t.inst.Container, cmd, pr, io.Discard)
	// restic still writing after the command ended has nowhere to write to.
	_ = pr.CloseWithError(errLoadEnded)
	dumpErr := <-dumped

	out, parts := errcode.Unavailable, []string(nil)
	if dumpErr != nil && !errors.Is(dumpErr, errLoadEnded) {
		e := errcode.From(resticFailure("read the dump out of the snapshot", dumpErr, secrets))
		out, parts = shown(e.Code), append(parts, e.Detail)
	}
	said, named := engineError(tail, secrets)
	switch {
	case code != 0 && named:
		parts = append(parts, fmt.Sprintf("%s in %s exited %d: %s", cmd.Cmd[0], t.inst.Container, code, said))
	case code != 0:
		parts = append(parts, fmt.Sprintf("%s in %s exited %d", cmd.Cmd[0], t.inst.Container, code))
	case loadErr != nil && len(parts) == 0 && named:
		// A command that ends before its input does breaks the stream; what
		// it printed says why.
		parts = append(parts, fmt.Sprintf("%s in %s ended before it took the whole dump: %s", cmd.Cmd[0], t.inst.Container, said))
	case loadErr != nil && len(parts) == 0:
		// A dump that failed also ends the command's input with an error,
		// which says nothing more.
		_, cause := failure(loadErr, secrets)
		parts = append(parts, fmt.Sprintf("%s in %s did not take the dump: %s", cmd.Cmd[0], t.inst.Container, cause))
	}
	if roles := missingRoles(tail); code != 0 && len(roles) > 0 {
		parts = append(parts, fmt.Sprintf("instance %s has no role %s, which the dump gives objects or rights to: create them, then restore again",
			t.inst.Name, strings.Join(roles, ", ")))
	}
	if len(parts) == 0 {
		return nil
	}
	return errcode.New(out, strings.Join(parts, "; "))
}

// maxMissingRoles is how many roles a restore's error names.
const maxMissingRoles = 10

// missingRole is what pg_restore prints for a statement that names a role
// the instance lacks. The name is one of a plain identifier's characters, so
// an error text the dump made up shows no row through it.
var missingRole = lazyregexp.New(`^pg_restore: error: could not execute query: ERROR:\s+role "([A-Za-z0-9_.-]{1,63})" does not exist$`)

// missingRoles are the roles pg_restore found missing, each once, in the
// order it named them.
func missingRoles(stderr []byte) []string {
	var out []string
	for line := range strings.Lines(string(stderr)) {
		m := missingRole.FindStringSubmatch(strings.TrimSpace(line))
		if m != nil && !slices.Contains(out, m[1]) && len(out) < maxMissingRoles {
			out = append(out, m[1])
		}
	}
	return out
}

// engineError is the first line of a load command's stderr that names an
// error, up to the first quote character of any kind. What an engine quotes,
// and the lines around it (CONTEXT, "Command was:"), can hold rows of the
// dump, and every role that reads the host reads a change's error. An
// excerpt may itself hold quotes, escaped or not, so no closing quote is
// looked for.
func engineError(stderr []byte, secrets []string) (string, bool) {
	for line := range strings.Lines(string(stderr)) {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "ERROR") && !strings.HasPrefix(line, "pg_restore: error:") {
			continue
		}
		// Redacted before the cut: half a secret no longer matches it.
		line = redact(line, secrets)
		if i := strings.IndexAny(line, "'\"`"); i >= 0 {
			line = line[:i] + "…"
		}
		return clip(line), true
	}
	return "", false
}

// globals runs the snapshot's users and grants in the instance, after a
// dump of those it has now. The file is read whole before a statement of it
// runs: half of one would make some accounts and not others without a sign.
func (r inplaceRun) globals(ctx context.Context, api databases.Execer) (RestoredInplace, error) {
	t := r.t
	secrets := append(slices.Clone(r.secrets), t.inst.SuperPassword)
	if err := r.heldKeys(ctx, []string{composeKeyPrefix + t.inst.Container}, "instance "+t.inst.Name+" is another Compose project"); err != nil {
		return RestoredInplace{}, core.Definite(err)
	}
	if _, err := instanceDatabases(ctx, api, t.inst, r.secrets); err != nil {
		return RestoredInplace{}, err
	}
	file := &cappedOutput{limit: maxGlobalsFile}
	if err := resticPipe(ctx, r.rc, nil, file, "dump", r.snap.ID, t.file); err != nil {
		e := errcode.From(resticFailure("read the users and grants out of the snapshot, so nothing was restored", err, secrets))
		return RestoredInplace{}, core.Definite(errcode.New(shown(e.Code), e.Detail))
	}
	target := t.inst.Name + " globals"
	out := RestoredInplace{Snapshot: r.snap.ID, Kind: r.in.Kind, Targets: []string{target}}
	pre, begun, err := r.earlier(ctx, target)
	switch {
	case err != nil:
		return RestoredInplace{}, core.Definite(err)
	case begun:
		out.PreRestoreSnapshot = pre
	default:
		now, err := databases.GlobalsDump(ctx, api, t.inst)
		if err != nil {
			code, cause := failure(err, secrets)
			return RestoredInplace{}, core.Definite(errcode.New(shown(errcode.Code(code)),
				"the users and grants of instance "+t.inst.Name+" could not be dumped first, so nothing was restored: "+cause))
		}
		if out.PreRestoreSnapshot, err = r.preDump(ctx, target, ",instance:"+t.inst.Name, globalsFile(t.inst), bytesFeed(now)); err != nil {
			return RestoredInplace{}, err
		}
	}
	return out, r.restore(ctx, out, target, 0, func(ctx context.Context) error {
		if err := databases.RestoreGlobals(ctx, api, t.inst, file.buf.Bytes()); err != nil {
			code, cause := failure(err, secrets)
			return errcode.New(shown(errcode.Code(code)), cause)
		}
		return nil
	})
}
