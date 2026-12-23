package backups

import (
	"bytes"
	"slices"
	"strconv"
	"strings"
)

const (
	// maxTold is how many statements, and objects that depend on one, a
	// failed restore names.
	maxTold = 5
	// maxToldText is the longest text of each, and of an item of a refusal.
	maxToldText = 200
	// maxErrorLine is how much of a line of pg_restore's is read.
	maxErrorLine = 4096
)

// What begins the lines of pg_restore's own, and those of PostgreSQL's
// message and of the statement that belong to an error.
const (
	pgRestoreError   = "pg_restore: error: "
	pgRestoreIgnored = "pg_restore: warning: errors ignored on restore: "
	pgRefusedQuery   = "could not execute query: "
	pgRefusedRows    = `COPY failed for table "`
	pgStatement      = "Command was: "
	pgServerGone     = "server closed the connection unexpectedly"
)

// loadErrors reads what pg_restore writes to stderr, as it comes. It counts
// the failures and keeps the first ones: hundreds can follow from one that
// stands at the beginning.
type loadErrors struct {
	keep      int // how many failures are kept
	failures  []loadFailure
	forRights []loadFailure
	// count is how many failures there were, silent how many of them follow
	// from the one before and are not told, and ignored how many pg_restore
	// itself counted at the end of a dump it went on with, 0 before that.
	count, silent, ignored int
	// all are the causes that any failure tells of, and newest those of the
	// last one.
	all, newest loadCauses

	line []byte       // the line under way
	last *loadFailure // the failure under way
	in   bool         // its details are under way
}

// loadCauses is what ends a load that no statement is to blame for: full tells
// that there was no room on the disk, gone that the server closed the
// connection, and cut that the dump ended before its end.
type loadCauses struct{ full, gone, cut bool }

// loadFailure is one failure.
type loadFailure struct {
	line      string // what follows pgRestoreError
	statement string // the first line of the statement, "" for none
	// details are the objects that depend on one that was to be dropped, and
	// more how many are left out.
	details []string
	more    int
	// gone tells that the server closed the connection, and code that code of
	// the database was running, which can raise any words.
	gone, code bool
}

func (e *loadErrors) Write(p []byte) (int, error) {
	for rest := p; len(rest) > 0; {
		line, after, ended := bytes.Cut(rest, []byte("\n"))
		e.line = append(e.line, line[:min(len(line), maxErrorLine-len(e.line))]...)
		if ended {
			e.take(strings.ToValidUTF8(string(e.line), "�"))
			e.line = e.line[:0]
		}
		rest = after
	}
	return len(p), nil
}

// end takes what came last.
func (e *loadErrors) end() {
	_, _ = e.Write([]byte("\n"))
	e.close()
}

func (e *loadErrors) take(line string) {
	if line != "" {
		// It counts only as the last line. A message can hold one that reads
		// the same, and is followed by the statement.
		e.ignored = 0
	}
	if said, ok := strings.CutPrefix(line, pgRestoreError); ok {
		e.close()
		// What the server itself says begins with ERROR or FATAL.
		e.last = &loadFailure{line: said, gone: strings.HasSuffix(said, pgServerGone) && !strings.Contains(said, "ERROR:  ")}
		return
	}
	if n, ok := strings.CutPrefix(line, pgRestoreIgnored); ok {
		e.ignored, _ = strconv.Atoi(n)
		return
	}
	if e.last == nil {
		return
	}
	detail, begins := strings.CutPrefix(line, "DETAIL:  ")
	switch f := e.last; {
	case strings.HasPrefix(line, "CONTEXT:"):
		// A statement that stands before it is part of the message. A row has a
		// context too when no code is running.
		f.code = f.code || !strings.HasPrefix(line, "CONTEXT:  COPY ")
		f.statement, e.in = "", false
	case line == pgServerGone:
		f.gone = true
	case strings.HasPrefix(line, pgStatement):
		if f.statement == "" {
			f.statement = strings.TrimPrefix(line, pgStatement)
		}
		e.in = false
	case strings.HasPrefix(line, "HINT:"):
		e.in = false
	case f.depends() && begins, e.in:
		e.in = true
		if len(f.details) == maxTold {
			f.more++
			break
		}
		f.details = append(f.details, clipTo(detail, maxToldText))
	}
}

// close ends the failure under way.
func (e *loadErrors) close() {
	f := e.last
	if f == nil {
		return
	}
	e.last, e.in = nil, false
	e.count++
	e.newest = loadCauses{}
	if !f.code {
		e.newest = loadCauses{
			full: strings.HasSuffix(f.line, ": No space left on device"),
			gone: f.gone,
			cut:  strings.HasPrefix(f.line, "could not read from input file"),
		}
	}
	e.all.full, e.all.gone, e.all.cut = e.all.full || e.newest.full, e.all.gone || e.newest.gone, e.all.cut || e.newest.cut
	if strings.HasPrefix(f.statement, "ALTER ") && strings.Contains(f.statement, " OWNER TO ") && strings.Contains(f.line, "does not exist") {
		e.silent++
		return
	}
	if len(e.failures) < e.keep {
		e.failures = append(e.failures, *f)
	}
	if len(e.forRights) < maxTold && f.refusedRight() {
		e.forRights = append(e.forRights, *f)
	}
}

// allReal reports whether each failure is one that pg_restore had. A load in
// one transaction ends with its first, and one that went on to the end of the
// dump says how many there were. When there are more, code in the database has
// made some up.
func (e *loadErrors) allReal(oneTransaction bool) bool {
	if oneTransaction {
		return e.count == 1
	}
	return e.count == e.ignored
}

// causes are those that the failures tell of. Of the ones that code may have
// made up only the last can be believed: what pg_restore cannot go on after
// ends its output, and what code raises has a context behind it.
func (e *loadErrors) causes(oneTransaction bool) loadCauses {
	if e.allReal(oneTransaction) {
		return e.all
	}
	return e.newest
}

// refusals are the first statements that PostgreSQL refused for want of
// rights, none when code may have made one up.
func (e *loadErrors) refusals(oneTransaction bool) []loadFailure {
	if !e.allReal(oneTransaction) {
		return nil
	}
	return e.forRights
}

// refusedRight reports whether PostgreSQL itself refused the statement for
// want of rights. A materialized view is filled with the rights of its owner,
// whoever asks.
func (f loadFailure) refusedRight() bool {
	words, ok := strings.CutPrefix(f.line, pgRefusedQuery+"ERROR:  ")
	words = upToQuote(words)
	return ok && !f.code && !strings.HasPrefix(f.statement, "REFRESH ") && slices.ContainsFunc([]string{
		"permission denied", "must be owner of", "must be member of role", "must be able to SET ROLE", "superuser", "cannot be internal",
	}, func(w string) bool { return strings.Contains(words, w) })
}

// depends reports whether an object was not dropped because others need it.
func (f loadFailure) depends() bool {
	return strings.Contains(f.line, "because other objects depend on it")
}

// upToQuote is s up to its first quote of any kind. What a message quotes can
// be a row.
func upToQuote(s string) string {
	if i := strings.IndexAny(s, "'\"`"); i >= 0 {
		return s[:i] + "…"
	}
	return s
}

// said is what went wrong, in the words of PostgreSQL or of pg_restore.
func (f loadFailure) said() string {
	line := f.line
	if strings.HasPrefix(line, pgRefusedRows) {
		_, line, _ = strings.Cut(line, `": `)
	}
	if strings.HasPrefix(line, "connection to server ") {
		_, line, _ = strings.Cut(line, " failed: ")
	}
	for _, p := range []string{pgRefusedQuery, "error returned by PQputCopyData: ", "error returned by PQputCopyEnd: ", "ERROR:  ", "FATAL:  ", "PANIC:  "} {
		line = strings.TrimPrefix(line, p)
	}
	return clipTo(upToQuote(line), maxToldText)
}

// of is the statement that failed, up to the first text in it, "" when it was
// none.
func (f loadFailure) of() string {
	statement := f.statement
	table, rows := strings.CutPrefix(f.line, pgRefusedRows)
	if rows {
		table, _, _ = strings.Cut(table, `": `)
	} else if table, rows = strings.CutPrefix(statement, "COPY "); rows {
		// The table itself is missing.
		table, _, _ = strings.Cut(table, " (")
	}
	if rows {
		statement = "the rows of table " + table
	}
	statement, _, cut := strings.Cut(statement, "'")
	if cut {
		statement += "…"
	}
	return clipTo(strings.TrimRight(statement, " (;"), maxToldText)
}
