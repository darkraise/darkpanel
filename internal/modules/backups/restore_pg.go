package backups

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/databases"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// A dump of a PostgreSQL database is loaded by a temporary user who is a
// member of the users whose data it touches: what an ordinary user planted in
// it gains nothing by being restored. Over a database that exists it is
// loaded in one transaction, into a new one statement by statement.

const (
	// dumpHeadTimeout bounds reading the start of a dump, which holds its
	// list.
	dumpHeadTimeout = 2 * time.Minute
	// maxDumpHead is the most of it that is read.
	maxDumpHead = 32 << 20
	// loadFloor is the room that a load leaves on the disk of its instance. A
	// PostgreSQL that cannot write its write-ahead log stops, and does not
	// start again while what the load has written fills the disk.
	loadFloor = 512 << 20
	// loadReserve is the room a load needs beside that for the data: loadFloor,
	// and about as much as PostgreSQL lets its log take.
	loadReserve = 1<<30 + loadFloor
	// roomyLoad is how many times the size of a dump, which is compressed,
	// the data surely fits into.
	roomyLoad = 5
	// maxItems is how many items a refusal lists, maxNames how many names a
	// line of a plan does.
	maxItems = 20
	maxNames = 10
	// heldUpLimit is how long one session may hold a load up.
	heldUpLimit = 2 * time.Minute
)

var errDumpHeadLong = errors.New("the list of this dump is longer than Darkpanel reads")

// byHand follows what is wrong with a dump's list.
const byHand = ": restore a copy and load it by hand, as the user page shows"

// pgLoad is what a restore loads of a dump into a PostgreSQL database.
type pgLoad struct {
	facts  databases.LoadFacts
	choice databases.LoadChoice
	// inPlace tells that the database exists, superuser that the dump is
	// loaded with that one's rights, and unneeded that its users could load
	// it too.
	inPlace, superuser, unneeded bool
	// head is the start of the dump. It holds everything but the rows.
	head []byte
}

// isPostgres reports whether a restore as in loads a dump into a PostgreSQL
// database of inst.
func isPostgres(in RestoreInplaceInput, inst databases.Instance) bool {
	return in.Kind == restoreKindDatabase && inst.Engine == databases.EnginePostgres
}

// readPGLoad asks the instance of t about its users and about the database,
// reads the list of the dump in snapshot id and chooses what is loaded.
func readPGLoad(ctx context.Context, api databases.Execer, rc resticCtx, secrets []string, id string, t inplaceTarget, in RestoreInplaceInput) (pgLoad, error) {
	l := pgLoad{superuser: in.Superuser}
	secrets = append(slices.Clone(secrets), t.inst.SuperPassword)
	err := asked(ctx, func(ctx context.Context) (err error) {
		l.facts, err = databases.ReadLoadFacts(ctx, api, t.inst, t.db, t.source)
		return err
	})
	if err != nil {
		return l, notAnswering(t.inst, "database "+t.db, err, secrets)
	}
	l.inPlace = l.facts.Owner != ""
	switch {
	case in.NewName != "" && l.inPlace:
		return l, invalid("/newName", fmt.Sprintf("instance %s already has a database %s; choose a name no database has", t.inst.Name, t.db))
	case !l.inPlace:
		if err := databases.CheckDatabaseName(t.inst.Engine, "/snapshot", t.db); err != nil {
			return l, core.Definite(err)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, dumpHeadTimeout)
	defer cancel()
	list, head, err := dumpHead(ctx, api, rc, secrets, id, t)
	if err != nil {
		return l, core.Definite(err)
	}
	l.head = head
	ids, err := databases.RightsIDs(list)
	if err != nil {
		return l, loadRefused(err.Error() + byHand)
	}
	rights, err := dumpNames(ctx, api, secrets, t, ids, head)
	if err != nil {
		return l, core.Definite(err)
	}
	l.facts.Newer = t.newer
	if l.choice, err = databases.ChooseLoad(list, rights, l.facts, l.inPlace, l.superuser); err != nil {
		return l, loadRefused(err.Error() + byHand)
	}
	names, err := dumpNames(ctx, api, secrets, t, l.choice.NameIDs, head)
	if err != nil {
		return l, core.Definite(err)
	}
	l.choice.ReadNames(names, l.facts, l.superuser)
	if l.superuser {
		theirs, err := databases.ChooseLoad(list, rights, l.facts, l.inPlace, false)
		theirs.ReadNames(names, l.facts, false)
		l.unneeded = err == nil && len(theirs.Users) > 0 && len(theirs.NeedSuperuser)+len(theirs.First) == 0
	}
	return l, nil
}

// asked runs one question to an instance within its time.
func asked(ctx context.Context, ask func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, instanceAskTimeout)
	defer cancel()
	return ask(ctx)
}

// loadRefused is the refusal of a dump that cannot be loaded as asked,
// whoever would load it.
func loadRefused(why string) error {
	return core.Definite(errcode.New(errcode.BackupsLoadRefused, why))
}

// refusal says why the dump cannot be loaded, or not without the superuser's
// rights; nil when it can.
func (l pgLoad) refusal(t inplaceTarget) error {
	c, inst := l.choice, "instance "+t.inst.Name
	if c.Nothing {
		return loadRefused("the dump holds no tables or other objects, so there is nothing to restore")
	}
	var why []string
	if n := len(c.Missing); n > 0 {
		why = append(why, fmt.Sprintf("%s has no user %s, to whom the dump gives objects or rights: create %s, or restore the instance's users and grants first",
			inst, someOf(c.Missing, maxNames), plural(n, "it", "them")))
	}
	if n := len(c.Absent); n > 0 && l.inPlace {
		why = append(why, fmt.Sprintf("the image of %s does not offer extension %s, which the dump needs: restore it into a new database, which then lacks only what needs the extension",
			inst, someOf(c.Absent, maxNames)))
	}
	switch {
	case len(why) > 0:
		return loadRefused(strings.Join(why, "; "))
	case len(c.First) > 0:
		return loadRefused(fmt.Sprintf("database %s has to be changed before this dump can be loaded over it: %s. A restore into a new database needs none of this",
			t.db, strings.Join(items(c.First), "; ")))
	case len(c.NeedSuperuser) > 0:
		n := len(c.NeedSuperuser)
		e := errcode.New(errcode.BackupsSuperuserNeeded, fmt.Sprintf("%d %s the superuser's rights, so nothing was changed",
			n, plural(n, "object of this dump needs", "objects of this dump need")))
		for _, item := range items(c.NeedSuperuser) {
			e.Fields = append(e.Fields, errcode.FieldError{Path: "/superuser", Message: item})
		}
		return core.Definite(e)
	}
	return nil
}

// state is what the plan of a load depends on. Sizes, locks, open
// transactions and the temporary users of other restores change by
// themselves, so they are no part of it.
func (l pgLoad) state() (string, error) {
	c := l.choice
	b, err := json.Marshal([]any{l.inPlace, l.superuser, l.facts.Owner, c.Owner, c.Users, c.Makers, c.Guests, c.IDs, c.ViewIDs, c.Stays, c.Gone, c.Back, c.Left, c.MakePublic})
	return string(b), err
}

// room is what the load needs on the disk of the instance. That is a guess
// when the database that was dumped is gone, or smaller than its dump.
func (l pgLoad) room(dump int64) (need uint64, guess bool) {
	return uint64(max(l.facts.Bytes, dump)) + loadReserve, l.facts.Bytes < dump //nolint:gosec // G115: no size is negative
}

// diskOf is the directory that holds the data of inst, and the room left on
// its disk.
func (h restoreInplace) diskOf(ctx context.Context, docker *dockerapi.Client, inst databases.Instance) (dir string, free uint64, err error) {
	if dir, err = (&runner{d: RunDeps{Docker: docker}}).mountpoint(ctx, inst.Volume()); err != nil {
		return "", 0, err
	}
	free, err = h.m.d.free(dir)
	return dir, free, err
}

// planPostgres is planDatabase for a PostgreSQL database.
func (h restoreInplace) planPostgres(ctx context.Context, env core.Env, docker *dockerapi.Client, api databases.Execer, rc resticCtx, secrets []string,
	snap resticSnapshot, t inplaceTarget, in RestoreInplaceInput, from string) (diff []core.DiffLine, pre bool, state string, err error) {
	l, err := readPGLoad(ctx, api, rc, secrets, snap.ID, t, in)
	if err != nil {
		return nil, false, "", err
	}
	if err := l.refusal(t); err != nil {
		return nil, false, "", err
	}
	if state, err = l.state(); err != nil {
		return nil, false, "", err
	}
	_, free, err := h.diskOf(ctx, docker, t.inst)
	if err != nil {
		return nil, false, "", err
	}
	var names []string
	if l.superuser {
		if names, err = instanceDatabases(ctx, api, t.inst, secrets); err != nil {
			return nil, false, "", err
		}
		refused, err := refusedLoads(ctx, env.DB.Read())
		if err != nil {
			return nil, false, "", err
		}
		l.unneeded = l.unneeded && refused[snap.ID] == ""
	}
	return l.lines(t, in, snap, from, free, names), l.inPlace, state, nil
}

// lines are those of the plan. free is the room on the instance's disk, and
// names are its databases, for a load as the superuser.
func (l pgLoad) lines(t inplaceTarget, in RestoreInplaceInput, snap resticSnapshot, from string, free uint64, names []string) []core.DiffLine {
	var diff []core.DiffLine
	line := func(op, format string, args ...any) {
		diff = append(diff, core.DiffLine{Op: op, Text: fmt.Sprintf(format, args...)})
	}
	c, f, n := l.choice, l.facts, t.inst.Name
	switch {
	case l.inPlace:
		line("~", "database %s of instance %s is overwritten with its state in %s", t.db, n, from)
	case in.NewName == "":
		line("+", "database %s, which instance %s does not have, is created and loaded from %s", t.db, n, from)
	default:
		line("+", "database %s is created in instance %s and loaded from the dump of %s in %s", t.db, n, t.source, from)
		if t.db != t.source {
			line(" ", "database %s is not touched", t.source)
		}
	}

	who, fails := plural(len(c.Users), "user ", "users ")+together(c.Users)+plural(len(c.Users), " loads", " load"), "nothing is changed"
	if l.superuser {
		// Its statements can act outside the transaction.
		who, fails = "the superuser loads", "database "+t.db+" is not changed"
	}
	if l.inPlace {
		line(" ", "%s the dump, in one transaction: when a statement fails, %s", who, fails)
	} else {
		line(" ", "%s the dump, statement by statement: what fails is named, and the rest stays", who)
	}
	switch {
	case l.superuser:
		others := len(slices.DeleteFunc(names, func(db string) bool { return db == "postgres" }))
		line("~", "every statement of the dump runs as the superuser of instance %s: whoever made the dump, or owned something in the database, can take over "+
			"the instance with its %d %s and run programs in its container", n, others, plural(others, "database", "databases"))
		if l.unneeded {
			line(" ", "%s %s could load this dump without these rights", plural(len(c.Users), "user", "users"), together(c.Users))
		}
	case len(c.Users) > 1:
		line(" ", "while it loads, code in the dump can use the rights of each of them: %s", someOf(c.Users, maxNames))
	}

	if l.inPlace {
		except := ""
		if len(c.Gone) > 0 {
			line("-", "partitions that the dump does not hold are deleted with their rows, because it holds their table: %s", someOf(c.Gone, maxNames))
			except = ", except these partitions"
		}
		line(" ", "tables that the dump holds get its indexes, triggers, policies and other parts, and lose those made since; "+
			"tables, functions and other objects that it does not hold stay as they are%s", except)
		line(" ", "the users database %s has now keep their rights on the tables of its schema public, and get none back that they do not have now", t.db)
		if len(c.Remade) > 0 {
			line(" ", "tables that were made again since the dump are closed again to the users to whom it closes them: %s", someOf(c.Remade, maxNames))
		}
	}
	if len(c.Back) > 0 {
		line("~", "tables that belong to %s now go to their owner in the dump: %s", together(c.BackFrom), someOf(c.Back, maxNames))
	}
	if len(c.Stays) > 0 {
		line(" ", "the database keeps what it has of these: %s", someOf(c.Stays, maxNames))
	}
	if c.MakePublic {
		line("+", "schema public, which database %s lacks, is made first and stays", t.db)
	}
	if c.Left > 0 {
		line(" ", "%d %s left out: %s to the superuser, or to users who own nothing here", c.Left,
			plural(c.Left, "right or comment is", "rights and comments are"), plural(c.Left, "it belongs", "they belong"))
	}
	if others := l.superusersOwn(); len(others) > 0 {
		line(" ", "database %s holds objects of %s now, so going back to its present state will need superuser rights", t.db, together(others))
	}
	if len(c.NoInherit) > 0 {
		line(" ", "PostgreSQL 15 lets %s not create where the others may, so the load can fail, or leave objects of %s with the database's owner: "+
			"to rule that out, run ALTER ROLE … INHERIT for %s first", together(c.NoInherit), plural(len(c.NoInherit), "that user", "these users"),
			plural(len(c.NoInherit), "it", "each"))
	}

	if !l.inPlace {
		owner, access, rest := c.Owner, "", "; nobody else can open it"
		if owner == "" {
			owner = "the superuser"
		}
		if others := l.others(); len(others) > 0 {
			access, rest = ", and "+together(others)+" may open it and create in it", "; nobody else can"
		}
		if guests := l.guests(t); len(guests) > 0 {
			access, rest = access+", and "+together(guests)+" may open it as before", "; nobody else can"
		}
		line(" ", "it belongs to %s%s%s: add a new user for it on the Databases tab", owner, access, rest)
		if t.db == t.source {
			line(" ", "applications that use database %s can open it before its data is there; stop them first: the load is given up when one of them "+
				"holds it up for %d minutes", t.db, int(heldUpLimit.Minutes()))
		}
		if snap.Unconfirmed {
			line(" ", "this host has no record that the dump finished; if it was cut short, the new database holds only a part, and the change says so")
		}
		if len(c.Absent) > 0 {
			line(" ", "the image of instance %s does not offer extension %s; what needs it will be missing", n, someOf(c.Absent, maxNames))
		}
	} else {
		line(" ", "applications that use database %s wait until the load ends; stop them first: the load is given up when one of them holds it up for %d minutes, "+
			"or when both wait for each other", t.db, int(heldUpLimit.Minutes()))
		if f.Open > 0 {
			line(" ", "%d %s open in database %s now", f.Open, plural(f.Open, "transaction is", "transactions are"), t.db)
		}
		if sure := f.Sessions * f.LocksEach; c.Locks > sure {
			line(" ", "the load takes about %s locks and the instance is sure of %s; when they run out, nothing is changed. To be sure, raise "+
				`max_locks_per_transaction to %d first, as the user page shows under "Restoring large databases"`,
				thousands((c.Locks+99)/100*100), thousands(sure), locksFor(c.Locks, f))
		}
	}
	if len(c.Guests) > 0 && len(l.guests(t)) == 0 {
		may := "may not open database " + t.db
		if l.inPlace {
			may += " now"
		}
		line(" ", `%s could open the database that was dumped and %s: to let %s in, run GRANT CONNECT, as the user page shows under "Letting users into a restored database"`,
			together(c.Guests), may, plural(len(c.Guests), "that user", "them"))
	}
	dump := snap.Summary.TotalBytesProcessed
	switch need, guess := l.room(dump); {
	case free < need:
		line(" ", "the load needs about %s MiB on the instance's disk, which has %s MiB free; it is refused unless there is room by then", mib(need), mib(free))
	case guess && free < uint64(dump)*roomyLoad+loadReserve: //nolint:gosec // G115: no size is negative
		line(" ", "the dump has %s MiB and may need five times that on the instance's disk, which has %s MiB free; the restore stops when less than %s MiB are left there",
			mib(uint64(dump)), mib(free), mib(loadFloor)) //nolint:gosec // G115: no size is negative
	}
	if len(f.Left) > 0 {
		line(" ", "%s %s of %s removed first, if that works", plural(len(f.Left), "the temporary user", "the temporary users"), someOf(f.Left, maxNames),
			plural(len(f.Left), "an earlier restore is", "earlier restores are"))
	}
	return diff
}

// others are the users beside the owner who may create in a database that the
// restore makes.
func (l pgLoad) others() []string {
	others := slices.DeleteFunc(slices.Concat(l.choice.Users, l.choice.Makers), func(u string) bool { return u == l.choice.Owner })
	slices.Sort(others)
	return others
}

// guests are the users beside those that a database which the restore makes is
// open to. The one that was dumped comes back with them, a copy under another
// name does not.
func (l pgLoad) guests(t inplaceTarget) []string {
	if l.inPlace || t.db != t.source {
		return nil
	}
	return l.choice.Guests
}

// superusersOwn are those who own something in the database now and are no
// ordinary users.
func (l pgLoad) superusersOwn() []string {
	var out []string
	for _, u := range l.facts.Users {
		if !u.Plain && slices.Contains(l.facts.Owners, u.Name) {
			out = append(out, u.Name)
		}
	}
	slices.Sort(out)
	return out
}

// locksFor is the value of max_locks_per_transaction, a power of two above the
// present one, with which the instance is sure of locks.
func locksFor(locks int64, f databases.LoadFacts) int64 {
	each := int64(1)
	for each <= f.LocksEach || each*f.Sessions < locks {
		each *= 2
	}
	return each
}

// firstBytes keeps the first max bytes written to it.
type firstBytes struct {
	buf bytes.Buffer
	max int
}

func (b *firstBytes) Write(p []byte) (int, error) {
	b.buf.Write(p[:min(len(p), b.max-b.buf.Len())])
	return len(p), nil
}

// keptReader keeps what is read through it, at most maxDumpHead bytes. A
// command that ended may still be read for once more.
type keptReader struct {
	r io.Reader

	mu   sync.Mutex
	kept []byte
}

func (k *keptReader) Read(p []byte) (int, error) {
	n, err := k.r.Read(p)
	k.mu.Lock()
	defer k.mu.Unlock()
	if len(k.kept)+n > maxDumpHead {
		return 0, errDumpHeadLong
	}
	k.kept = append(k.kept, p[:n]...)
	return n, err
}

func (k *keptReader) read() []byte {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.kept
}

// dumpHead reads the dump of t in snapshot id until the instance's own
// pg_restore has printed its list, and answers the list and what was read.
func dumpHead(ctx context.Context, api databases.Execer, rc resticCtx, secrets []string, id string, t inplaceTarget) (list, head []byte, err error) {
	rctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	pr, pw := io.Pipe()
	dumped := make(chan error, 1)
	go func() {
		err := resticPipe(rctx, rc, nil, pw, "dump", "--no-lock", id, t.file)
		_ = pw.CloseWithError(err)
		dumped <- err
	}()
	in, out := &keptReader{r: pr}, &firstBytes{max: databases.MaxDumpText + 1}
	code, tail, err := api.ExecAttach(ctx, t.inst.Container, databases.DumpListCmd(t.inst), in, out)
	stop(errLoadEnded)
	_ = pr.CloseWithError(errLoadEnded)
	dumpErr := <-dumped

	said := &loadErrors{keep: 1}
	_, _ = said.Write(tail)
	said.end()
	switch {
	case (err == nil || errors.Is(err, dockerapi.ErrInputLeft)) && code == 0:
		return out.buf.Bytes(), in.read(), nil
	case errors.Is(err, errDumpHeadLong):
		return nil, nil, loadRefused(errDumpHeadLong.Error() + byHand)
	case errors.Is(dumpErr, context.DeadlineExceeded):
		// The code of a time that ran out has no words for whoever plans.
		return nil, nil, loadRefused(fmt.Sprintf("the start of this dump, which holds its list, did not arrive from the destination within %d minutes",
			int(dumpHeadTimeout.Minutes())) + byHand)
	case dumpErr != nil && !errors.Is(dumpErr, errLoadEnded):
		return nil, nil, resticFailure("read the start of the dump", dumpErr, secrets)
	case err != nil && !errors.Is(err, dockerapi.ErrInputLeft):
		return nil, nil, notAnswering(t.inst, "the dump", err, secrets)
	case code != 1:
		return nil, nil, errcode.New(errcode.Unavailable, fmt.Sprintf("pg_restore in %s exited %d", t.inst.Container, code))
	case len(said.failures) > 0 && strings.Contains(said.failures[0].line, "unsupported version"):
		return nil, nil, loadRefused(fmt.Sprintf("the dump was written by a newer PostgreSQL than instance %s runs (%s): restore a copy and load it into an instance of that release, "+
			`as the user page shows under "Loading a dump by hand"`, t.inst.Name, t.inst.Major))
	}
	return nil, nil, loadRefused("the dump cannot be read: it was cut short or is no dump of PostgreSQL; choose the snapshot before it")
}

// dumpNames answers the statements of the entries ids, which stand in the
// start of the dump. They can hold a password.
func dumpNames(ctx context.Context, api databases.Execer, secrets []string, t inplaceTarget, ids []int, head []byte) ([]byte, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	out, said := &firstBytes{max: databases.MaxDumpText + 1}, &loadErrors{keep: 1}
	code, tail, err := api.ExecAttach(ctx, t.inst.Container, databases.DumpNamesCmd(t.inst), databases.WithIDs(ids, bytes.NewReader(head)), out)
	_, _ = said.Write(tail)
	said.end()
	switch {
	case err != nil && !errors.Is(err, dockerapi.ErrInputLeft):
		return nil, notAnswering(t.inst, "the dump", err, secrets)
	case out.buf.Len() > databases.MaxDumpText:
		return nil, loadRefused(errDumpHeadLong.Error() + byHand)
	case code != 0:
		why := "exit status " + strconv.Itoa(code)
		if len(said.failures) > 0 {
			why = said.failures[0].said()
		}
		return nil, loadRefused(fmt.Sprintf("the instance's pg_restore cannot read the rights that the dump gives: %s", why))
	}
	return out.buf.Bytes(), nil
}

// plural is one for a single thing and else many.
func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// someOf is names in one line, at most most of them.
func someOf(names []string, most int) string {
	if more := len(names) - most; more > 0 {
		return strings.Join(names[:most], ", ") + " and " + thousands(int64(more)) + " more"
	}
	return strings.Join(names, ", ")
}

// together is names as a sentence has them, at most maxNames.
func together(names []string) string {
	if n := len(names); n > 1 && n <= maxNames {
		return strings.Join(names[:n-1], ", ") + " and " + names[n-1]
	}
	return someOf(names, maxNames)
}

// items is list for a refusal: at most maxItems of its texts, each cut to
// maxToldText.
func items(list []string) []string {
	out := make([]string, 0, min(len(list), maxItems+1))
	for i, item := range list {
		if i == maxItems {
			return append(out, "and "+thousands(int64(len(list)-i))+" more")
		}
		out = append(out, clipTo(item, maxToldText))
	}
	return out
}

// thousands is n as people write it, such as 13,000.
func thousands(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// mib is bytes in MiB.
func mib(bytes uint64) string { return thousands(int64(bytes >> 20)) } //nolint:gosec // G115: a shifted number fits
