package backups

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/modules/databases"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

const (
	// watchEvery is how often a load is looked after, after a first look soon
	// after it began, and roomEvery how often the room that it leaves is.
	watchEvery = 10 * time.Second
	watchFirst = time.Second
	roomEvery  = time.Second
	// tidyLimit bounds what a restore does in an instance whatever became of
	// it: ending its load, giving the rights back and removing its users. What
	// follows the load has this time, and so has what follows the filling of the
	// views. An engine that crashed needs time to come back, and an application
	// can hold a table, so it is tried every tidyEvery.
	tidyLimit = 3 * time.Minute
	tidyEvery = 3 * time.Second
	// leftLimit bounds removing the users of earlier restores.
	leftLimit = 30 * time.Second
	// logSegment is the room PostgreSQL needs to go on with its write-ahead
	// log. Without it the server stops, and the client reads of no disk.
	logSegment = 16 << 20
)

// postgres loads the snapshot's dump into its PostgreSQL database, after a
// dump of that database as it is now, or into a database that it creates.
func (r inplaceRun) postgres(ctx context.Context, docker *dockerapi.Client, api databases.Execer) (RestoredInplace, error) {
	t := r.t
	r.secrets = append(slices.Clone(r.secrets), t.inst.SuperPassword)
	target := t.inst.Name + "/" + t.db
	out := RestoredInplace{Snapshot: r.snap.ID, Kind: r.in.Kind, Targets: []string{target}}
	pre, begun, err := r.earlier(ctx, target)
	if err != nil {
		return RestoredInplace{}, core.Definite(err)
	}
	left, err := r.leftRights(ctx, target)
	if err != nil {
		return RestoredInplace{}, core.Definite(err)
	}
	load, err := readPGLoad(ctx, api, r.rc, r.secrets, r.snap.ID, t, r.in)
	if err != nil {
		return RestoredInplace{}, err
	}
	if err := r.asPlanned(ctx, load); err != nil {
		return RestoredInplace{}, core.Definite(err)
	}
	if err := load.refusal(t); err != nil {
		return RestoredInplace{}, err
	}
	r.removeLeft(ctx, api, load.facts.Left)
	dir, free, err := r.h.diskOf(ctx, docker, t.inst)
	if err != nil {
		return RestoredInplace{}, core.Definite(err)
	}
	if need, _ := load.room(r.snap.Summary.TotalBytesProcessed); free < need {
		return RestoredInplace{}, core.Definite(errcode.New(errcode.BackupsNoSpace, fmt.Sprintf(
			"the load needs about %s MiB on the file system of instance %s, which has %s MiB free, so nothing was restored", mib(need), t.inst.Name, mib(free))))
	}
	switch {
	case begun:
		// An earlier attempt's dump holds the database as it was; one taken
		// now would hold it half-loaded.
		out.PreRestoreSnapshot = pre
	case load.inPlace:
		if out.PreRestoreSnapshot, err = r.preDump(ctx, target, ",instance:"+t.inst.Name+",db:"+t.db, dumpFile(t.inst, t.db), dumpFeed(api, t.inst, t.db)); err != nil {
			return RestoredInplace{}, err
		}
	}
	rights := ""
	if load.inPlace {
		if err := asked(ctx, func(ctx context.Context) (err error) {
			rights, err = databases.TableRights(ctx, api, t.inst, t.db, left, load.choice)
			return err
		}); err != nil {
			code, cause := failure(err, r.secrets)
			return RestoredInplace{}, errcode.New(shown(errcode.Code(code)), fmt.Sprintf(
				"what the users of database %s may do with its tables could not be read, so nothing was restored: %s", t.db, cause))
		}
	}
	l := &pgRestore{inplaceRun: r, api: api, inst: t.inst, dir: dir, loader: databases.LoaderName(r.env.ChangeID), load: load, rights: rights}
	l.tidy = tidyUp{clock: r.env.Clock, api: api, inst: t.inst, loader: l.loader, secrets: r.secrets}
	err = r.restore(ctx, out, target, 0, l.run)
	out.ViewsNotFilled = l.emptyViews
	return out, err
}

// leftRights are those on the record of the last restore of the database target
// whose users have not got them back, "" for none: the tables have the owners
// and the rights of its dump, or are missing. It counts as long as the
// pre-restore dump is kept.
func (r inplaceRun) leftRights(ctx context.Context, target string) (rights string, err error) {
	err = r.env.DB.Read().QueryRowContext(ctx, `SELECT rights FROM backups_restores WHERE kind = '`+restoreKindDatabase+`' AND target = ? AND rights != ''
		AND created_at > ? ORDER BY created_at DESC, id DESC LIMIT 1`, target, r.env.Clock.Now().Add(-preRestoreKept).UTC().Format(timeFormat)).Scan(&rights)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("backups: read the last restore of %s: %w", target, err)
	}
	return rights, nil
}

// forgetRights takes the rights off the records of the restores of the database
// target, whose users have them.
func forgetRights(ctx context.Context, env core.Env, target string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	if err := env.DB.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE backups_restores SET rights = '' WHERE kind = '`+restoreKindDatabase+`' AND target = ?`, target)
		return err
	}); err != nil {
		slog.Warn("backups: record that the users of a database have their rights back", "database", target, "error", err)
	}
}

// asPlanned refuses the load when its plan would be another one by now: the
// restore may have waited for a backup run, and nobody has confirmed what came
// since.
func (r inplaceRun) asPlanned(ctx context.Context, load pgLoad) error {
	planned, err := lifecycle.PlanStateHash(ctx, r.env.DB, r.env.ChangeID)
	if err != nil {
		return err
	}
	state, err := load.state()
	if err != nil {
		return err
	}
	if planned != stateHash(r.repo, r.snap, r.t, r.in, []string{composeKeyPrefix + r.t.inst.Container}, state) {
		return errcode.New(errcode.PlanStateChanged, fmt.Sprintf(
			"instance %s has changed since the plan was made, so nothing was restored; plan again", r.t.inst.Name))
	}
	return nil
}

// removeLeft removes the temporary users that earlier restores left in the
// instance, as far as that works in their time.
func (r inplaceRun) removeLeft(ctx context.Context, api databases.Execer, users []string) {
	ctx, cancel := context.WithTimeout(ctx, leftLimit)
	defer cancel()
	for _, u := range users {
		if ctx.Err() != nil {
			return
		}
		if err := databases.RemoveLoader(ctx, api, r.t.inst, u); err != nil {
			_, cause := failure(err, r.secrets)
			slog.Warn("backups: remove the temporary user of an earlier restore", "instance", r.t.inst.Name, "user", u, "cause", cause)
		}
	}
}

// tidyUp ends what a load runs in its instance and removes its user, also when
// the task's time is over.
type tidyUp struct {
	clock   core.Clock
	api     databases.Execer
	inst    databases.Instance
	loader  string
	secrets []string
	until   time.Time // set by the first try, and again by the first one after another command
}

// try calls do until it succeeds, or until the time for all of this is over.
func (u *tidyUp) try(ctx context.Context, do func(context.Context) error) error {
	ctx = context.WithoutCancel(ctx)
	if u.until.IsZero() {
		u.until = u.clock.Now().Add(tidyLimit)
	}
	for {
		err := asked(ctx, do)
		if err == nil || !u.clock.Now().Add(tidyEvery).Before(u.until) {
			return err
		}
		_ = sleep(ctx, u.clock, tidyEvery)
	}
}

// end ends what runs under the loader's name and answers what PostgreSQL says
// of the transaction xid of the load: committed, aborted, unknown, or "" when
// it did not answer.
func (u *tidyUp) end(ctx context.Context, xid string) (state string) {
	_ = u.try(ctx, func(ctx context.Context) (err error) {
		if xid == "" {
			// It broke off before anybody looked at it.
			if xid, _, err = databases.WatchLoad(ctx, u.api, u.inst, u.loader); err != nil {
				return err
			}
		}
		state, err = databases.EndLoad(ctx, u.api, u.inst, u.loader, xid)
		return err
	})
	return state
}

// remove removes loaders and tells of the first one that stays, under the code
// of what kept it there, "" when all are gone.
func (u *tidyUp) remove(ctx context.Context, loaders []string) (code errcode.Code, stays, cause string) {
	for _, loader := range loaders {
		err := u.try(ctx, func(ctx context.Context) error { return databases.RemoveLoader(ctx, u.api, u.inst, loader) })
		if err != nil && stays == "" {
			c, why := failure(err, u.secrets)
			code, stays, cause = errcode.Code(c), loader, why
		}
	}
	return code, stays, cause
}

// drop removes database db, which the restore made, when nothing is in it.
func (u *tidyUp) drop(ctx context.Context, db string) (dropped bool) {
	_ = asked(context.WithoutCancel(ctx), func(ctx context.Context) (err error) {
		dropped, err = databases.DropEmptyDatabase(ctx, u.api, u.inst, db)
		return err
	})
	return dropped
}

// giveBack gives the users of database db the rights that they had on its tables
// before a load made those anew.
func (u *tidyUp) giveBack(ctx context.Context, db, rights string, later []string) error {
	return u.try(ctx, func(ctx context.Context) error {
		return databases.RepeatRights(ctx, u.api, u.inst, db, u.loader, rights, later)
	})
}

// giveLater repeats the rights that some users give on what they make later in
// db, a database that the restore has made.
func (u *tidyUp) giveLater(ctx context.Context, db string, later []string) error {
	return u.try(ctx, func(ctx context.Context) error { return databases.RepeatLater(ctx, u.api, u.inst, db, u.loader, later) })
}

// noRightsBack begins what a restore says when it could not give the rights
// back, and giveAgain ends it.
const (
	noRightsBack = "its users did not get their rights on its tables back and have those of the dump"
	giveAgain    = "; restore it again to give them back"
)

// loaderStays says what becomes of a temporary user that could not be removed.
func loaderStays(loader, cause string) string {
	text := "the temporary user " + loader + " could not be removed"
	if cause != "" {
		text += ": " + cause
	}
	return text + "; the next restore into this instance tries again, and the user page shows how to do it by hand"
}

// pgRestore is a restore into a PostgreSQL database from its record on.
type pgRestore struct {
	inplaceRun
	api    databases.Execer
	inst   databases.Instance
	dir    string // which holds the instance's data
	loader string
	load   pgLoad
	tidy   tidyUp
	// rights are what the users of the database own and may do there, as it was
	// before the load. owed are the ones on record: rights, from the start of the
	// load until the users have them, and noRights is why they do not.
	rights, owed string
	noRights     error
	// noLater is why the rights that some users give on what they make later
	// could not be repeated in a new database.
	noLater error
	// emptyViews are the materialized views that could not be filled.
	emptyViews []string
}

// pgFailure is why a load failed.
type pgFailure struct {
	code errcode.Code
	// why is the reason alone, text the reason with what is left of the
	// database, and refused what PostgreSQL refused for want of rights.
	why, text, refused string
}

// run makes what the load needs, loads the dump, and leaves in the instance
// nothing that only the restore needed.
func (l *pgRestore) run(ctx context.Context) error {
	f := l.prepare(ctx)
	if f == nil {
		f = l.loadDump(ctx)
	}
	text, code, refused := "the dump was loaded into "+l.t.inst.Name+"/"+l.t.db, errcode.Unavailable, ""
	and, but := ", and ", ", but "
	if f != nil {
		text, code, refused, and, but = f.text, f.code, f.refused, "; ", "; "
	}
	var more []string
	if l.load.superuser {
		if gained := l.gained(ctx); gained != "" {
			more = append(more, and+gained)
		}
	}
	loaders := l.load.choice.Loaders
	if !l.load.superuser {
		loaders = append([]string{l.loader}, loaders...)
	}
	if c, stays, cause := l.tidy.remove(ctx, loaders); stays != "" {
		switch {
		case !c.AdminDetail() || code.AdminDetail():
		case code == errcode.Unavailable:
			code = c
		default:
			// PostgreSQL's words are for admins only.
			cause = ""
		}
		more = append(more, but+loaderStays(stays, cause))
	}
	if f != nil && !l.load.inPlace && l.tidy.drop(ctx, l.t.db) {
		text = f.why + "; database " + l.t.db + " was removed again"
	}
	if f == nil {
		if len(more) == 0 {
			return nil
		}
		more = append(more, l.withoutRows())
	}
	return &toldError{err: errcode.New(code, redact(text+strings.Join(more, ""), l.secrets)), refused: redact(refused, l.secrets), rights: l.owed}
}

// prepare makes the database that the instance lacks, the schema public when
// the database lacks it, and the users who load.
func (l *pgRestore) prepare(ctx context.Context) *pgFailure {
	t, c := l.t, l.load.choice
	failed := func(what string, err error, left string) *pgFailure {
		code, cause := failure(err, l.secrets)
		if heldUp(err) {
			code, cause = string(errcode.Unavailable), fmt.Sprintf("a session with an open transaction held that up for %d minutes; end it and restore again", int(heldUpLimit.Minutes()))
		}
		why := what + ": " + cause
		return &pgFailure{code: shown(errcode.Code(code)), why: why, text: why + left}
	}
	left := "; database " + t.db + " is as it was before"
	if !l.load.inPlace {
		if err := l.patiently(ctx, func(ctx context.Context) error {
			return databases.CreateDatabase(ctx, l.api, t.inst, t.db, c.Owner, l.load.others(), l.load.guests(t)...)
		}); err != nil {
			return failed(fmt.Sprintf("database %s could not be created in instance %s", t.db, t.inst.Name), err, "; nothing was restored")
		}
		left = "; database " + t.db + ", which was made for it, is empty"
		if err := asked(ctx, func(ctx context.Context) (err error) {
			l.rights, err = databases.NewTableRights(ctx, l.api, t.inst, t.db)
			return err
		}); err != nil {
			return failed("database "+t.db+" was made, but it could not be read", err, left)
		}
	}
	if c.MakePublic {
		if err := l.patiently(ctx, func(ctx context.Context) error { return databases.MakePublic(ctx, l.api, t.inst, t.db, l.loader) }); err != nil {
			return failed("schema public could not be made in database "+t.db, err, left)
		}
	}
	made := map[string][]string{}
	for _, loader := range c.Loaders {
		made[loader] = c.Users
	}
	order := slices.Clone(c.Loaders)
	if !l.load.superuser {
		made[l.loader] = slices.Concat(c.Users, c.Loaders)
		order = append(order, l.loader)
	}
	for _, loader := range order {
		if err := l.patiently(ctx, func(ctx context.Context) error {
			return databases.MakeLoader(ctx, l.api, t.inst, t.db, loader, made[loader])
		}); err != nil {
			return failed("the temporary user who loads the dump could not be made", err, left)
		}
	}
	return nil
}

// heldUp reports whether a statement gave up because of a lock that another
// session holds.
func heldUp(err error) bool { return strings.Contains(err.Error(), "due to lock timeout") }

// patiently asks the instance for something that another session can hold up,
// as long as one may hold the load up. Each try gives up by itself.
func (l *pgRestore) patiently(ctx context.Context, ask func(context.Context) error) error {
	for until := l.env.Clock.Now().Add(heldUpLimit); ; {
		err := asked(ctx, ask)
		if err == nil || !heldUp(err) || !l.env.Clock.Now().Before(until) {
			return err
		}
	}
}

// pgEnd is how a pg_restore ended.
type pgEnd struct {
	errs *loadErrors
	code int
	// exited tells that code is its own. When it is not, the restore gave it
	// up, because of the session held or because it left too little room, short,
	// or err is what broke the connection to it.
	exited bool
	held   *databases.Blocker
	short  bool
	err    error
	// whole tells that it went on to the end of the dump, whatever failed on
	// the way.
	whole bool
	// xid is the transaction of one that has only one, once that is known, and
	// state what PostgreSQL says of it when it did not end well, "" when it did
	// not answer.
	xid, state string
	// full tells that the instance's disk filled, and cut that the dump ended
	// before its end.
	full, cut bool
}

// command loads the entries ids of dump, in one transaction or each by
// itself, and keeps the first failures. One that did not get to the end of the
// dump is ended in the instance too, where it would go on without its client,
// and commit.
func (l *pgRestore) command(ctx context.Context, ids []int, dump io.Reader, oneTransaction bool, keep int) pgEnd {
	// It can take hours, which are not those of what is tidied up after it.
	l.tidy.until = time.Time{}
	e := pgEnd{errs: &loadErrors{keep: keep}}
	ec := databases.LoadDumpCmd(l.inst, l.t.db, l.loader, l.load.superuser, oneTransaction)
	ec.Stderr = e.errs

	lctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	var watching sync.WaitGroup
	watching.Go(func() {
		e.xid, e.held = l.watch(lctx, oneTransaction)
		stop(errLoadEnded)
	})
	watching.Go(func() {
		e.short = l.runsShort(lctx)
		stop(errLoadEnded)
	})
	e.code, _, e.err = l.api.ExecAttach(lctx, l.inst.Container, ec, databases.WithIDs(ids, failingReader{dump}), io.Discard)
	stop(errLoadEnded)
	watching.Wait()
	e.errs.end()

	said := e.errs.causes(oneTransaction)
	var input inputError
	if e.exited = e.err == nil || errors.Is(e.err, dockerapi.ErrInputLeft) || errors.As(e.err, &input); e.exited {
		e.held, e.short = nil, false
		e.whole = e.code == 0 || !oneTransaction && e.errs.ignored > 0 && !said.gone
	}
	e.full, e.cut = said.full || said.gone && l.diskIsFull(), said.cut
	if !e.whole {
		e.state = l.tidy.end(ctx, e.xid)
		e.full = e.full || e.state == "" && l.diskIsFull()
	}
	return e
}

// inputError is what reading a command's input failed with, beside which its
// exit code is known.
type inputError struct{ error }

type failingReader struct{ r io.Reader }

func (f failingReader) Read(p []byte) (int, error) {
	n, err := f.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		err = inputError{err}
	}
	return n, err
}

// loadDump loads the dump and then fills its materialized views, whose
// queries run with the rights of their owners and may fail by themselves.
func (l *pgRestore) loadDump(ctx context.Context) *pgFailure {
	// From here on nobody can tell without the instance how the restore ended.
	l.owed = l.rights
	if err := l.mark(ctx, restoreLoading, ""); err != nil {
		text := "the start of the load could not be recorded, so nothing was restored"
		slog.Error("backups: record a restore", "restore", l.env.ChangeID, "error", err)
		return &pgFailure{code: errcode.Unavailable, why: text, text: text}
	}
	if l.load.superuser && l.load.inPlace {
		if err := asked(ctx, func(ctx context.Context) error { return databases.SetRightsAside(ctx, l.api, l.inst, l.t.db) }); err != nil {
			code, cause := failure(err, l.secrets)
			why := "the rights that the superuser gives on later tables could not be set aside: " + cause
			return &pgFailure{code: shown(errcode.Code(code)), why: why, text: why + "; " + l.asItWas(ctx)}
		}
	}
	rctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	pr, pw := io.Pipe()
	dumped := make(chan error, 1)
	go func() {
		err := resticPipe(rctx, l.rc, nil, pw, "dump", l.snap.ID, l.t.file)
		_ = pw.CloseWithError(err)
		dumped <- err
	}()
	end := l.command(ctx, l.load.choice.IDs, pr, l.load.inPlace, maxTold)
	stop(errLoadEnded)
	_ = pr.CloseWithError(errLoadEnded)
	dumpErr := <-dumped
	if errors.Is(dumpErr, errLoadEnded) || ctx.Err() != nil {
		dumpErr = nil
	}
	if l.load.inPlace {
		return l.endInPlace(ctx, end, dumpErr)
	}
	return l.endNew(ctx, end, dumpErr)
}

// giveBack follows a load that is committed, or may be: the applications go on
// at once, so it comes before all else.
func (l *pgRestore) giveBack(ctx context.Context) {
	if l.noRights = l.tidy.giveBack(ctx, l.t.db, l.rights, l.load.choice.Later); l.noRights == nil {
		l.settled(ctx)
	}
}

// settled follows a load after which nobody is owed a right.
func (l *pgRestore) settled(ctx context.Context) {
	l.owed = ""
	forgetRights(ctx, l.env, l.inst.Name+"/"+l.t.db)
}

// asItWas says what is left of the database when a load over it was rolled
// back. A load as the superuser has set rights aside before, which its users get
// back here. What an earlier restore owes stays on the record of that one.
func (l *pgRestore) asItWas(ctx context.Context) string {
	left := "database " + l.t.db + " is as it was before"
	if !l.load.superuser {
		l.owed = ""
	} else if l.giveBack(ctx); l.noRights != nil {
		left += ", without the rights that its users had on later tables" + giveAgain
	}
	return left
}

// diskIsFull reports whether the instance's disk has no room for PostgreSQL to
// go on.
func (l *pgRestore) diskIsFull() bool { return l.leaves(logSegment) }

// leaves reports whether less than room is left on the instance's disk.
func (l *pgRestore) leaves(room uint64) bool {
	free, err := l.h.m.d.free(l.dir)
	return err == nil && free < room
}

// runsShort looks at the instance's disk while a load writes to it, until ctx
// ends or less than loadFloor is left there, which it reports.
func (l *pgRestore) runsShort(ctx context.Context) bool {
	for sleep(ctx, l.env.Clock, roomEvery) == nil {
		if l.leaves(loadFloor) {
			return true
		}
	}
	return false
}

// mark records how far the restore has come, the transaction of its load once
// that is known, and the rights that the users have not got back.
func (l *pgRestore) mark(ctx context.Context, outcome, xid string) error {
	return l.env.DB.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE backups_restores SET outcome = ?, load_xid = ?, rights = ? WHERE id = ?`, outcome, xid, l.owed, l.env.ChangeID)
		return err
	})
}

// watch looks after a load until ctx ends. It records the transaction of one
// that has only one, of which PostgreSQL can say later what became of it, and
// answers who has held the load up for heldUpLimit. One in place has locked
// other tables by then, for which the applications wait, and the owners of a
// new database can open it as soon as it is there.
func (l *pgRestore) watch(ctx context.Context, oneTransaction bool) (xid string, held *databases.Blocker) {
	since := map[databases.Blocker]time.Time{}
	for wait := watchFirst; sleep(ctx, l.env.Clock, wait) == nil; wait = watchEvery {
		var seen string
		var blockers []databases.Blocker
		if err := asked(ctx, func(ctx context.Context) (err error) {
			seen, blockers, err = databases.WatchLoad(ctx, l.api, l.inst, l.loader)
			return err
		}); err != nil {
			continue // The load itself ends when the instance is gone.
		}
		if oneTransaction && xid == "" && seen != "" {
			xid = seen
			if err := l.mark(ctx, restoreLoading, xid); err != nil {
				slog.Warn("backups: record the transaction of a load", "restore", l.env.ChangeID, "error", err)
			}
		}
		now := l.env.Clock.Now()
		maps.DeleteFunc(since, func(b databases.Blocker, _ time.Time) bool { return !slices.Contains(blockers, b) })
		for _, b := range blockers {
			if _, known := since[b]; !known {
				since[b] = now
			}
			if now.Sub(since[b]) >= heldUpLimit {
				return xid, &b
			}
		}
	}
	return xid, nil
}

// heldUpBy says who held what up, and what to do about it.
func heldUpBy(b databases.Blocker, what string) (why, do string) {
	long := fmt.Sprintf(" held %s up for %d minutes", what, int(heldUpLimit.Minutes()))
	if b.PID == 0 {
		return "a prepared transaction" + long, "commit it or roll it back"
	}
	return fmt.Sprintf("session %d of user %s", b.PID, b.User) + long, "stop that application, or end its transaction"
}

// brokeOff says why a load, called what, did not get to its end, "" when a
// statement of the dump is to blame, and what to do about it before another
// try, "" when there is nothing.
func (l *pgRestore) brokeOff(end pgEnd, dumpErr error, what string) (code errcode.Code, why, do string) {
	disk := "the disk of instance " + l.inst.Name
	switch {
	case end.held != nil:
		why, do = heldUpBy(*end.held, what)
		return errcode.Unavailable, why, do
	case end.full:
		why = disk + " filled"
		if !end.whole && end.state == "" {
			why += ", and the instance answers nobody until there is room"
		}
		return errcode.BackupsNoSpace, why, "make room there"
	case end.short:
		return errcode.BackupsNoSpace, "the restore stopped when less than " + mib(loadFloor) + " MiB were left on " + disk, "make room there"
	case dumpErr != nil:
		e := errcode.From(resticFailure("read the dump out of the snapshot", dumpErr, l.secrets))
		return shown(e.Code), e.Detail, ""
	case !end.exited:
		c, cause := failure(end.err, l.secrets)
		return shown(errcode.Code(c)), fmt.Sprintf("pg_restore in %s did not take the dump: %s", l.inst.Container, cause), ""
	}
	return "", "", ""
}

// complaint is what the first failure says, with its statement.
func (l *pgRestore) complaint(end pgEnd) string {
	if len(end.errs.failures) == 0 {
		return fmt.Sprintf("pg_restore in %s exited %d", l.inst.Container, end.code)
	}
	f := end.errs.failures[0]
	if f.of() == "" {
		return f.said()
	}
	return f.said() + " (" + f.of() + ")"
}

// afterWhole is the end of a load that brought the whole dump: it fills the
// views and tells what went wrong beside it.
func (l *pgRestore) afterWhole(ctx context.Context, end pgEnd, dumpErr error) *pgFailure {
	// Views can take long, and only this tells what a restore that is cut off
	// meanwhile leaves.
	if err := l.mark(ctx, restoreLoaded, end.xid); err != nil {
		slog.Warn("backups: record the end of a load", "restore", l.env.ChangeID, "error", err)
	}
	code, why := l.fillViews(ctx)
	if why != "" {
		why = "its materialized views could not be filled: " + why
	}
	beside := func(what string, err error) {
		c, cause := failure(err, l.secrets)
		if why != "" {
			cause += "; " + why
		}
		why = what + cause
		// What PostgreSQL said of the views is for admins only.
		if !code.AdminDetail() {
			code = shown(errcode.Code(c))
		}
	}
	switch {
	case dumpErr != nil:
		beside("restic reported: ", dumpErr)
	case !end.exited && end.held == nil && !end.short:
		beside("the connection to the load broke: ", end.err)
	}
	if l.noRights != nil {
		beside(noRightsBack+": ", l.noRights)
	}
	if l.noLater != nil {
		beside(l.laterClosed()+": ", l.noLater)
	}
	if why == "" {
		return nil
	}
	text := "database " + l.t.db + " holds the whole dump, but " + why + l.withoutRows()
	switch {
	case l.noRights != nil:
		text += giveAgain
	case l.noLater != nil:
		text += openLater
	}
	return &pgFailure{code: code, why: why, text: text}
}

// openLater is what to do about laterClosed.
const openLater = "; to open them, drop the database and restore again"

// laterClosed says what is missing while noLater is set.
func (l *pgRestore) laterClosed() string {
	makers := l.load.choice.Makers
	return "tables that " + together(makers) + plural(len(makers), " makes", " make") + " there later are closed to its other users"
}

// withoutRows names the views that were not filled, for the text of a failure.
func (l *pgRestore) withoutRows() string {
	if len(l.emptyViews) == 0 {
		return ""
	}
	return "; without rows are the materialized views " + someOf(l.emptyViews, maxNames)
}

// fillViews fills the materialized views, one by one, from the start of the
// dump, which holds all that this needs. It keeps those that failed, and
// answers why it could not go on to the last one.
func (l *pgRestore) fillViews(ctx context.Context) (code errcode.Code, why string) {
	const refresh = "REFRESH MATERIALIZED VIEW "
	ids := l.load.choice.ViewIDs
	if len(ids) == 0 {
		return "", ""
	}
	end := l.command(ctx, ids, bytes.NewReader(l.load.head), false, len(ids))
	for _, f := range end.errs.failures {
		view, ok := strings.CutPrefix(strings.TrimSuffix(f.statement, ";"), refresh)
		// One that is not there is named by the failure to make it.
		if ok && !strings.Contains(f.line, `relation "`+strings.ReplaceAll(view, `"`, "")+`" does not exist`) {
			l.emptyViews = append(l.emptyViews, clipTo(view, maxToldText))
		}
	}
	if end.whole {
		return "", ""
	}
	if code, why, _ = l.brokeOff(end, nil, "them"); why == "" {
		code, why = errcode.DatabasesEngineRefused, l.complaint(end)
	}
	return code, why
}

// lacksThis is what a load into a new database makes of a statement at which
// one in place has ended. Nobody knows yet what fails after it.
const lacksThis = "lacks this and whatever depends on it, and names what fails"

// endInPlace is the end of a load over the database, which commits all of it
// or nothing.
func (l *pgRestore) endInPlace(ctx context.Context, end pgEnd, dumpErr error) *pgFailure {
	if end.whole || end.state == "committed" {
		l.giveBack(ctx)
		return l.afterWhole(ctx, end, dumpErr)
	}
	db := "database " + l.t.db
	var left string
	// Whoever is held up has not committed, and nor has one that failed.
	known := end.exited || end.state == "aborted" || end.held != nil && end.state != ""
	if known {
		left = l.asItWas(ctx)
	} else {
		left = "it is not known whether the load ended: " + db + " is either as it was before or holds the whole dump"
		if l.giveBack(ctx); l.noRights != nil {
			left += ", without the rights that its users had on its tables" + giveAgain
		}
	}
	outside := ""
	if l.load.superuser {
		outside = "; statements of the dump ran as the superuser and may have changed something outside it"
	}
	// Two forms: the reason with a consequence and what to do, and the reason
	// with what more there is to say.
	so := func(code errcode.Code, why, do string) *pgFailure {
		text := why + ", so " + left
		if !known {
			text, do = why+"; "+left, ""
		}
		if do != "" {
			text += ": " + do
		}
		return &pgFailure{code: code, why: why, text: text + outside}
	}
	failed := func(code errcode.Code, why, more string) *pgFailure {
		if !known {
			more = ""
		}
		return &pgFailure{code: code, why: why, text: why + "; " + left + more + outside}
	}

	inst, errs := "instance "+l.inst.Name, end.errs
	var first loadFailure
	if len(errs.failures) > 0 {
		first = errs.failures[0]
	}
	refusals := errs.refusals(true)
	switch code, why, do := l.brokeOff(end, dumpErr, "the load"); {
	case do != "":
		return so(code, why, do+", and restore again")
	case why != "":
		return failed(code, why, "")
	case end.cut:
		return failed(errcode.DatabasesEngineRefused, "the dump was cut short", "")
	case strings.Contains(first.line, "out of shared memory"):
		return so(errcode.Unavailable, inst+" ran out of locks", fmt.Sprintf(`raise max_locks_per_transaction to %d, as the user page shows under "Restoring large databases", `+
			"or restore into a new database, which needs none of them", locksFor(l.load.choice.Locks, l.load.facts)))
	case strings.Contains(first.line, "deadlock detected"):
		return so(errcode.Unavailable, "an application and the load waited for each other", "stop the applications that use it and restore again")
	case len(refusals) > 0 && !l.load.superuser:
		users := l.load.choice.Users
		f := failed(errcode.BackupsSuperuserNeeded, plural(len(users), "user ", "users ")+together(users)+" may not load this dump: "+l.complaint(end),
			". To load it, restore it again with superuser rights. A restore into a new database needs none; it "+lacksThis)
		f.refused = l.complaint(end)
		return f
	case first.depends():
		why := clipTo(strings.TrimPrefix(first.line, pgRefusedQuery+"ERROR:  "), maxToldText) + ": " + strings.Join(first.details, "; ")
		if first.more > 0 {
			why += " and " + thousands(int64(first.more)) + " more"
		}
		return failed(errcode.DatabasesEngineRefused, why, "; drop them first, or restore into a new database")
	case strings.Contains(first.line, "ERROR:  "):
		return failed(errcode.DatabasesEngineRefused, l.complaint(end), "; a restore into a new database "+lacksThis)
	}
	return failed(errcode.DatabasesEngineRefused, l.complaint(end), "")
}

// endNew is the end of a load into a database that the restore made, in which
// what could be loaded stays.
func (l *pgRestore) endNew(ctx context.Context, end pgEnd, dumpErr error) *pgFailure {
	// The rights come last in a dump, so a load that broke off leaves tables
	// without them, and the next one over this database takes them from its dump.
	if end.whole {
		if l.noLater = l.tidy.giveLater(ctx, l.t.db, l.load.choice.Later); l.noLater == nil {
			l.settled(ctx)
		}
	}
	if end.whole && end.code == 0 {
		return l.afterWhole(ctx, end, dumpErr)
	}
	const cutShort = " holds what could be read before the dump ended"
	db, errs := "database "+l.t.db, end.errs
	code, why, do := l.brokeOff(end, dumpErr, "the load")
	if do != "" {
		do = ": " + do + ", drop the database and restore again"
	}
	if !end.whole {
		holds := " holds what was loaded until then"
		switch {
		case dumpErr != nil:
			holds = cutShort
		case why != "":
		case end.cut:
			code, why, holds = errcode.DatabasesEngineRefused, "the dump was cut short", cutShort
		default:
			code, why = errcode.DatabasesEngineRefused, l.complaint(end)
		}
		return &pgFailure{code: code, why: why, text: why + "; " + db + holds + do}
	}

	_, views := l.fillViews(ctx)
	refusals := errs.refusals(false)
	if l.load.superuser {
		refusals = nil
	}
	told := make([]string, 0, maxTold)
	tell := func(list []loadFailure) {
		for _, x := range list {
			text := x.said()
			if of := x.of(); of != "" {
				text = of + ": " + text
			}
			if len(told) < maxTold && !slices.Contains(told, text) {
				told = append(told, text)
			}
		}
	}
	tell(refusals)
	refused := strings.Join(told, "; ")
	tell(errs.failures)
	if end.full {
		// Everybody who reads the host reads the text of this code, so it says
		// nothing in PostgreSQL's words.
		n := errs.count - errs.silent
		text := why + "; " + db + " holds the dump except for " + thousands(int64(n)) + plural(n, " statement", " statements")
		if views != "" {
			text += ", and its materialized views could not be filled"
		}
		if l.noLater != nil {
			text += "; " + l.laterClosed()
		}
		return &pgFailure{code: code, why: why, text: text + do + l.withoutRows(), refused: refused}
	}
	text := db + " holds the dump except for: " + strings.Join(told, "; ")
	if more := errs.count - errs.silent - len(told); more > 0 {
		text += " and " + thousands(int64(more)) + " more"
	}
	if views != "" {
		text += "; its materialized views could not be filled: " + views
	}
	if l.noLater != nil {
		_, cause := failure(l.noLater, l.secrets)
		text += "; " + l.laterClosed() + ": " + cause + openLater
	}
	text += l.withoutRows()
	code = errcode.DatabasesEngineRefused
	if len(refusals) > 0 {
		code = errcode.BackupsSuperuserNeeded
		text += ". To load that too, drop the database and restore it again with superuser rights"
	}
	return &pgFailure{code: code, why: l.complaint(end), text: text, refused: refused}
}

// gained tells which users have rights beyond the instance's databases now
// that they did not have before statements of the dump ran as the superuser,
// "" for none. One who hid better is not found.
func (l *pgRestore) gained(ctx context.Context) string {
	had := map[string]bool{}
	for _, u := range l.load.facts.Users {
		had[u.Name] = !u.Plain
	}
	var now databases.LoadFacts
	if err := l.tidy.try(ctx, func(ctx context.Context) (err error) {
		now, err = databases.ReadLoadFacts(ctx, l.api, l.inst, "postgres", "postgres")
		return err
	}); err != nil {
		return "whether a user gained rights meanwhile is not known, because the instance did not answer: look at its users on the Databases tab"
	}
	var names []string
	for _, u := range now.Users {
		if !u.Plain && !had[u.Name] {
			names = append(names, u.Name)
		}
	}
	if len(names) == 0 {
		return ""
	}
	slices.Sort(names)
	return fmt.Sprintf("%s %s gained rights over the whole instance meanwhile, such as a superuser's. Unless you wanted that, treat the instance as taken over: "+
		"make a new one and restore into it", plural(len(names), "user", "users"), together(names))
}
