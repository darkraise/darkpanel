package backups

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// The complaints of pg_restore 17 about statements that fail.
const (
	refusedC = `pg_restore: error: could not execute query: ERROR:  permission denied for language c
Command was: CREATE FUNCTION public.c(text) RETURNS integer
    LANGUAGE c
    AS '$libdir/citext', 'citext_hash';


`
	ownerOfC = `pg_restore: error: could not execute query: ERROR:  function public.c(text) does not exist
Command was: ALTER FUNCTION public.c(text) OWNER TO app;

`
	rowRefused = `pg_restore: error: COPY failed for table "aa_orders": ERROR:  new row for relation "aa_orders" violates check constraint "c"
DETAIL:  Failing row contains (hunter2).
CONTEXT:  COPY aa_orders, line 1: "hunter2"
`
	dependsOn = `pg_restore: error: could not execute query: ERROR:  cannot drop table public.a because other objects depend on it
DETAIL:  view public.newer depends on table public.a
view public."N ew" depends on view public.newer
HINT:  Use DROP ... CASCADE to drop the dependent objects too.
Command was: DROP TABLE IF EXISTS public.a;
`
)

func ignored(n int) string {
	return fmt.Sprintf("pg_restore: warning: errors ignored on restore: %d\n", n)
}

func readErrors(stderr string) *loadErrors {
	e := &loadErrors{keep: maxTold}
	_, _ = e.Write([]byte(stderr))
	e.end()
	return e
}

func TestLoadErrorsTell(t *testing.T) {
	for _, tt := range []struct{ name, stderr, said, of string }{
		{"a statement", refusedC, "permission denied for language c", "CREATE FUNCTION public.c(text) RETURNS integer"},
		{"rows", rowRefused, "new row for relation …", "the rows of table aa_orders"},
		{"rows of a table that is missing", "pg_restore: error: could not execute query: ERROR:  relation \"public.a\" does not exist\nCommand was: COPY public.a (id, \"it's\") FROM stdin;\n",
			"relation …", "the rows of table public.a"},
		{"rows of a table with a quote in its name", "pg_restore: error: COPY failed for table \"o'briens\": ERROR:  out of range\n", "out of range", "the rows of table o…"},
		{"a table", "pg_restore: error: could not execute query: ERROR:  type \"public.t\" does not exist\nCommand was: CREATE TABLE public.a (\n    t public.t\n);\n",
			"type …", "CREATE TABLE public.a"},
		{"a name that needs quotes", "pg_restore: error: could not execute query: ERROR:  relation \"x\" does not exist\nCommand was: CREATE INDEX i ON public.\"My T\" USING btree (a);\n\n",
			"relation …", `CREATE INDEX i ON public."My T" USING btree (a)`},
		{"a text in the statement", "pg_restore: error: could not execute query: ERROR:  syntax error\nCommand was: COMMENT ON TABLE public.a IS 'hunter2';\n",
			"syntax error", "COMMENT ON TABLE public.a IS …"},
		{"the connection", "pg_restore: error: connection to server on socket \"/var/run/postgresql/.s.PGSQL.5432\" failed: FATAL:  too many connections for database \"shop\"\n",
			"too many connections for database …", ""},
		{"the server is gone", "pg_restore: error: could not execute query: server closed the connection unexpectedly\n\tThis probably means the server terminated abnormally\n" +
			"\tbefore or while processing the request.\nCommand was: CREATE INDEX i ON public.t USING btree (a);\n", "server closed the connection unexpectedly", "CREATE INDEX i ON public.t USING btree (a)"},
		{"the server is gone while rows are sent", "pg_restore: error: error returned by PQputCopyData: server closed the connection unexpectedly\n", "server closed the connection unexpectedly", ""},
		{"a dump that ends", "pg_restore: error: could not read from input file: end of file\n", "could not read from input file: end of file", ""},
		{"long words", "pg_restore: error: " + strings.Repeat("ä", 5000) + "\n", strings.Repeat("ä", 100), ""},
		{"a statement in the message", "pg_restore: error: could not execute query: ERROR:  x\nCommand was: nothing;\nCONTEXT:  y\nCommand was: CREATE INDEX i ON a;\n", "x", "CREATE INDEX i ON a"},
		{"noise before it", "sh: locale\nCommand was: nothing\n" + refusedC, "permission denied for language c", "CREATE FUNCTION public.c(text) RETURNS integer"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := readErrors(tt.stderr)
			if len(e.failures) != 1 || e.count != 1 || e.failures[0].said() != tt.said || e.failures[0].of() != tt.of {
				t.Fatalf("read %+v, want one failure: %q of %q", e, tt.said, tt.of)
			}
		})
	}
	if e := readErrors("pg_restore: warning: something\n"); e.count != 0 || len(e.failures) != 0 {
		t.Errorf("a warning reads as %+v", e)
	}
	if f := readErrors(dependsOn).failures[0]; !slices.Equal(f.details, []string{"view public.newer depends on table public.a", `view public."N ew" depends on view public.newer`}) || f.of() != "DROP TABLE IF EXISTS public.a" {
		t.Errorf("the objects that depend on a table are %q of %q", f.details, f.of())
	}
	many := "pg_restore: error: could not execute query: ERROR:  cannot drop table public.a because other objects depend on it\nDETAIL:  view 0\n"
	for i := 1; i < 12; i++ {
		many += fmt.Sprintf("view %d\n", i)
	}
	if f := readErrors(many + "HINT:  x\nCommand was: DROP TABLE public.a;\n").failures[0]; len(f.details) != maxTold || f.more != 7 {
		t.Errorf("of 12 objects %q are kept and %d counted, want %d and 7", f.details, f.more, maxTold)
	}
}

// A full disk, a server that is gone and a dump that ends early count when
// PostgreSQL or pg_restore says so. Code in the database can raise any words,
// lines that look like pg_restore's among them, and a row or a name can hold
// them.
func TestLoadErrorsCauses(t *testing.T) {
	const (
		query    = "pg_restore: error: could not execute query: "
		inRows   = `pg_restore: error: COPY failed for table "big": ERROR:  `
		noRoom   = `could not extend file "base/5/20305": No space left on device`
		lost     = "server closed the connection unexpectedly"
		cutShort = "pg_restore: error: could not read from input file: end of file"
		another  = "\npg_restore: error: y"
		raised   = "\nCONTEXT:  PL/pgSQL function public.f(integer) line 1 at RAISE"
		command  = "\nCommand was: CREATE INDEX i;\n"
		ofRows   = "\nCONTEXT:  COPY big, line 1234"
	)
	full, gone, cut := loadCauses{full: true}, loadCauses{gone: true}, loadCauses{cut: true}
	for _, tt := range []struct {
		name, stderr string
		// had is how many failures pg_restore had, 0 when the first one that it
		// cannot go on after ended it.
		had  int
		want loadCauses
	}{
		{"no room for a statement", query + "ERROR:  " + noRoom + "\nHINT:  Check free disk space." + command, 1, full},
		{"no room for rows", inRows + noRoom + "\nHINT:  Check free disk space." + ofRows + "\n", 1, full},
		{"no room to sign in", "pg_restore: error: connection to server on socket \"x\" failed: FATAL:  could not write init file: No space left on device\n", 0, full},
		{"no room in a detail", query + "ERROR:  x\nDETAIL:  y: No space left on device" + command, 1, loadCauses{}},
		{"no room in a value", inRows + `invalid input value for enum public.e: "a: No space left on device"` + ofRows + "\n", 1, loadCauses{}},
		{"no room in a statement", query + "ERROR:  x\nCommand was: COMMENT ON TABLE a IS 'b: No space left on device\n", 1, loadCauses{}},
		{"no room, raised", query + "ERROR:  x: No space left on device" + raised + command, 1, loadCauses{}},
		{"no room, raised for a row", inRows + "x: No space left on device" + raised + "\nCOPY big, line 1\n", 1, loadCauses{}},
		{"no room, raised with a context", query + "ERROR:  x: No space left on device" + ofRows + raised + command, 1, loadCauses{}},
		{"no room, raised by a function with a context in its name", query + "ERROR:  x: No space left on device\nCONTEXT:  PL/pgSQL function \"a" + ofRows + "\"() line 1 at RAISE" + command, 1, loadCauses{}},
		{"no room, raised as pg_restore's", query + "ERROR:  x\npg_restore: error: y: No space left on device" + raised + command, 1, loadCauses{}},
		{"no room, raised before one of pg_restore's", query + "ERROR:  x: No space left on device" + another + raised + command, 1, loadCauses{}},
		{"no room, raised as a whole failure", query + "ERROR:  x: No space left on device" + ofRows + another + raised + command, 1, loadCauses{}},
		{"the server is gone", query + lost + "\n\tThis probably means the server terminated abnormally" + command, 1, gone},
		{"the server is gone while rows come", "pg_restore: error: error returned by PQputCopyData: " + lost + "\n", 0, gone},
		{"the server says why it goes", query + "FATAL:  terminating connection due to administrator command\n" + lost + command, 1, gone},
		{"another server is gone", query + "ERROR:  " + lost + command, 1, loadCauses{}},
		{"the server is gone, raised", query + "ERROR:  " + lost + raised + command, 1, loadCauses{}},
		{"the server is gone, raised below", query + "ERROR:  x\n" + lost + raised + command, 1, loadCauses{}},
		{"the server is gone, raised before one of pg_restore's", query + "ERROR:  x\n" + lost + another + raised + command, 1, loadCauses{}},
		{"the dump ends", cutShort + "\n", 0, cut},
		{"the dump ends, raised", query + "ERROR:  x\n" + cutShort + raised + command, 1, loadCauses{}},
		{"the dump ends, raised before one of pg_restore's", query + "ERROR:  x\n" + cutShort + another + raised + command, 1, loadCauses{}},
		{"none of a failure", noRoom + "\n" + lost + "\n" + query + "ERROR:  x" + command, 1, loadCauses{}},
	} {
		for _, oneTransaction := range []bool{true, false} {
			stderr := tt.stderr
			if !oneTransaction && tt.had > 0 {
				stderr += ignored(tt.had)
			}
			if got := readErrors(stderr).causes(oneTransaction); got != tt.want {
				t.Errorf("%s, in one transaction %t: %+v, want %+v of\n%s", tt.name, oneTransaction, got, tt.want, stderr)
			}
		}
	}

	// A load that goes on tells of each, also after a failure that code made
	// two of when it is the last.
	made := query + "ERROR:  x" + another + raised + command
	room := query + "ERROR:  " + noRoom + command
	for stderr, want := range map[string]loadCauses{
		room + query + "ERROR:  x" + command + ignored(2):                                     full,
		query + lost + command + query + "no connection to the server" + command + ignored(2): gone,
		made + room + ignored(2): full,
		room + made + ignored(2): {},
	} {
		if got := readErrors(stderr).causes(false); got != want {
			t.Errorf("%+v, want %+v of\n%s", got, want, stderr)
		}
	}
}

// The first of hundreds of failures is why the others happen.
func TestLoadErrorsKeepTheFirst(t *testing.T) {
	stderr := refusedC + ownerOfC
	for i := range 2000 {
		stderr += fmt.Sprintf("pg_restore: error: could not execute query: ERROR:  relation \"public.t%d\" does not exist\nCommand was: CREATE INDEX i%d ON public.t%d USING btree (a);\n\n\n", i, i, i)
	}
	e := readErrors(stderr + ignored(2002))
	if e.count != 2002 || e.silent != 1 || len(e.failures) != maxTold || e.failures[0].of() != "CREATE FUNCTION public.c(text) RETURNS integer" || e.failures[1].of() != "CREATE INDEX i0 ON public.t0 USING btree (a)" {
		t.Errorf("counted %d, left out %d, kept %+v; want 2002, the owner of the function that was not made, and the first %d others", e.count, e.silent, e.failures, maxTold)
	}
	if got := e.refusals(false); len(got) != 1 || got[0].of() != "CREATE FUNCTION public.c(text) RETURNS integer" {
		t.Errorf("refused for want of rights: %+v, want the function in C", got)
	}
	// Any other statement about what is missing is told.
	const gone = "pg_restore: error: could not execute query: ERROR:  relation \"public.t\" does not exist\nCommand was: "
	if e := readErrors(gone + "ALTER TABLE ONLY public.t ADD CONSTRAINT k UNIQUE (a);\n" + gone + "COMMENT ON TABLE public.t IS 'x OWNER TO y';\n"); e.silent != 0 || len(e.failures) != 2 {
		t.Errorf("of a key and a comment %d are left out, want both told", e.silent)
	}
	if got := readErrors(strings.Repeat(refusedC, 7) + ignored(7)).refusals(false); len(got) != maxTold {
		t.Errorf("of 7 refusals %d are kept, want %d", len(got), maxTold)
	}
	// One whose object is there is told.
	if e := readErrors("pg_restore: error: could not execute query: ERROR:  permission denied for schema s\nCommand was: ALTER TABLE s.t OWNER TO web;\n" + ignored(1)); e.silent != 0 || len(e.refusals(false)) != 1 {
		t.Errorf("an owner who cannot be set reads as %+v, want it told", e)
	}
}

// Only what PostgreSQL itself refuses for want of rights may lead to the offer
// of superuser rights. Code in the database can raise the same words, with
// lines of its own that look like pg_restore's.
func TestLoadErrorsRefusals(t *testing.T) {
	stmt := func(words, statement string) string {
		return "pg_restore: error: could not execute query: ERROR:  " + words + "\nCommand was: " + statement + ";\n"
	}
	const raised = "\nCONTEXT:  PL/pgSQL function public.f(integer) line 1 at RAISE"
	for _, tt := range []struct {
		name, stderr string
		refused      bool
	}{
		{"a language", stmt("permission denied for language c", "CREATE FUNCTION f()"), true},
		{"an owner", stmt("must be owner of table a", "DROP TABLE a"), true},
		{"a member", stmt(`must be able to SET ROLE "x"`, "ALTER TABLE a OWNER TO x"), true},
		{"a member of 15", stmt(`must be member of role "x"`, "ALTER TABLE a OWNER TO x"), true},
		{"a leakproof function", stmt("only superuser can define a leakproof function", "CREATE FUNCTION f()"), true},
		{"an aggregate", stmt("aggregate transition data type cannot be internal", "CREATE AGGREGATE a"), true},
		{"other words", stmt("syntax error", "CREATE"), false},
		{"a name that holds the words", stmt(`relation "permission denied" does not exist`, "CREATE INDEX i"), false},
		{"a view, whose owner lacks the right", stmt("permission denied for table a", "REFRESH MATERIALIZED VIEW v"), false},
		{"rows", "pg_restore: error: COPY failed for table \"a\": ERROR:  permission denied for language c\n", false},
		{"code that raises them", stmt("permission denied for language c"+raised, "CREATE INDEX i"), false},
		{"code that ends the command", stmt("permission denied for language c\nCommand was: CREATE FUNCTION f()"+raised, "CREATE INDEX i"), false},
		{"code that begins an error", stmt("x\n"+strings.TrimSuffix(stmt("permission denied for language c", "CREATE FUNCTION f()"), "\n")+raised, "CREATE INDEX i"), false},
		{"code that begins two", stmt("x\n"+stmt("permission denied for language c", "CREATE FUNCTION f()")+"pg_restore: error: y"+raised, "CREATE INDEX i"), false},
		{"code that ends the output", stmt("permission denied for language c\n"+ignored(1)+raised, "CREATE INDEX i"), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for _, inPlace := range []bool{true, false} {
				stderr := tt.stderr
				if !inPlace {
					stderr += ignored(1)
				}
				if got := len(readErrors(stderr).refusals(inPlace)) > 0; got != tt.refused {
					t.Errorf("in place %t: refused for want of rights is %t, want %t:\n%s", inPlace, got, tt.refused, stderr)
				}
			}
		})
	}
	// The last line of pg_restore's counts, not one that a message holds.
	if e := readErrors(stmt("x\n"+ignored(3), "CREATE INDEX i")); e.ignored != 0 {
		t.Errorf("a line of a message says that %d errors were ignored", e.ignored)
	}
	// Without it nobody knows how many of the errors are real.
	if got := readErrors(refusedC + rowRefused).refusals(false); len(got) != 0 {
		t.Errorf("a load that did not run to its end was refused %+v, want nothing", got)
	}
}

func FuzzLoadErrors(f *testing.F) {
	for _, s := range []string{refusedC + ownerOfC + ignored(2), rowRefused, dependsOn, "pg_restore: error: \nDETAIL: x\nCommand was: ", "\n\n", strings.Repeat("x", 9000),
		`pg_restore: error: COPY failed for table "'`} {
		f.Add(s, 7)
	}
	f.Fuzz(func(t *testing.T, stderr string, n int) {
		whole := readErrors(stderr)
		pieces := &loadErrors{keep: maxTold}
		for rest := []byte(stderr); len(rest) > 0; {
			cut := min(max(n, 1), len(rest))
			_, _ = pieces.Write(rest[:cut])
			rest = rest[cut:]
		}
		pieces.end()
		if fmt.Sprintf("%+v", whole) != fmt.Sprintf("%+v", pieces) {
			t.Errorf("in pieces of %d bytes %+v, whole %+v", n, pieces, whole)
		}
		if len(whole.failures) > maxTold || len(whole.failures)+whole.silent > whole.count {
			t.Errorf("%d kept and %d left out of %d", len(whole.failures), whole.silent, whole.count)
		}
		for _, f := range whole.failures {
			if len(f.said()) > maxToldText || len(f.of()) > maxToldText || strings.ContainsAny(f.said(), "'\"`\n") || strings.ContainsAny(f.of(), "'\n") {
				t.Errorf("tells %q of %q", f.said(), f.of())
			}
		}
	})
}
