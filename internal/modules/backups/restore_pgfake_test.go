package backups

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/darkraise/darkpanel/internal/modules/databases"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// pgFake is the PostgreSQL of a dumpFake as a restore uses it. It keeps what
// was done to it, in order, one text for each script or program: "facts
// <db>", "list", "names", "create <db> of <owner> for <others>", with ", open to <guests>", "public
// <db>", "user <loader> of <users>", "load <db> as <user> [in place]", "views
// <db>", "end <xid>", "remove <loader>", "empty <db>", "drop <db>" and, of what
// comes before the load, "dump <db>" and "rights <db>", with " after <rights>"
// when the restore starts from what an earlier one owes. "give back <rights> in
// <db>" is what follows the load, and "set aside in <db>" what comes before one
// as the superuser.
type pgFake struct {
	f *dumpFake

	mu  sync.Mutex
	did []string
	// facts are those of every database that there is; a new one has no owner.
	facts databases.LoadFacts
	// list is what pg_restore -l prints after it read reads bytes of the dump,
	// and listErr, when set, what it fails with instead, with the exit status
	// listExit. names are the statements of the rights and policies. breaks
	// are the commands, "list" and "names", whose connection breaks.
	list, listErr, names string
	reads, listExit      int
	breaks               map[string]error
	// load and views run in place of a load that succeeds; ran are the calls
	// of both.
	load, views func(ctx context.Context, c *pgCall) (code int, stderr string, err error)
	ran         []pgCall
	// leaves makes a load end before it has read any of the dump.
	leaves bool
	// watch answers who holds a load up, and ends what became of a
	// transaction, "aborted" when it is not set.
	watch func() (xid string, blockers []databases.Blocker)
	ends  string
	// objects are how many each database has, and templates the databases that
	// are marked as one.
	objects   map[string]int
	templates []string
	// rights are the record of what the users own and may do in every database.
	rights string
	// fails are the scripts and programs that fail, and budget how much time
	// each had, by the text that done has for them.
	fails  map[string]*failing
	budget map[string]time.Duration
	// said is what the scripts and programs printed on stderr.
	said []string
	// onDo runs before each script or program.
	onDo func(what string)
}

// failing is a script that fails times times, for good when that is -1, and
// what it prints then.
type failing struct {
	times int
	says  string
}

// pgCall is a pg_restore that loads something.
type pgCall struct {
	user, db, loader string
	inPlace          bool
	ids              []int
	dump             string
	readErr          error
}

const pgListOfShop = `;
; Archive created at 2026-12-06 11:00:00 UTC
;
3400; 1262 16385 DATABASE - shop app
217; 1259 16386 TABLE public orders app
218; 1259 16389 TABLE public carts web
3390; 0 16386 TABLE DATA public orders app
3391; 0 16389 TABLE DATA public carts web
3250; 2606 16390 CONSTRAINT public orders orders_pkey app
`

// noRightsAtAll is the record of a database in which nobody has any, and
// someRights that of one where somebody has.
const noRightsAtAll, someRights = "7.8\n", "7.8\nsome\t\t\t\t\t\t\t\n"

func newPGFake(f *dumpFake) *pgFake {
	return &pgFake{
		f: f, list: pgListOfShop, reads: 4, listExit: 1, breaks: map[string]error{}, ends: "aborted", rights: noRightsAtAll, objects: map[string]int{}, fails: map[string]*failing{}, budget: map[string]time.Duration{},
		facts: databases.LoadFacts{
			Owner: "app", Bytes: 50 << 20, Sessions: 100, LocksEach: 64,
			Users: []databases.LoadUser{{Name: "postgres", Opens: true}, {Name: "pg_monitor"}, {Name: "app", Plain: true, Opens: true},
				{Name: "web", Plain: true, Opens: true}, {Name: "reader", Plain: true, Opens: true}},
			Offered:    []databases.LoadName{{Name: "plpgsql", Plain: true}, {Name: "pgcrypto", Plain: true}},
			Owners:     []string{"app", "web"},
			Extensions: []string{"plpgsql"},
			Schemas:    []databases.LoadSchema{{Name: "public", Owner: "pg_database_owner"}, {Name: "pg_catalog", Owner: "postgres"}},
			Relations: map[string]databases.LoadRelation{
				"public orders": {Kind: "r", Owner: "app", Columns: []string{"id"}}, "public carts": {Kind: "r", Owner: "web", Columns: []string{"id"}},
			},
		},
	}
}

// set changes the fake while nothing else reads it.
func (p *pgFake) set(change func(p *pgFake)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	change(p)
}

// done is what was done, without the questions about a load and its loader
// and, unless all, those before it. The loader of a restore is LOADER.
func (p *pgFake) done(all bool) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for _, what := range p.did {
		if what == "watch" || strings.HasPrefix(what, "held by ") || !all && (strings.HasPrefix(what, "exists ") || strings.HasPrefix(what, "facts ") ||
			strings.HasPrefix(what, "rights ") || what == "list" || what == "names") {
			continue
		}
		out = append(out, unnamed(what))
	}
	return out
}

// oldLoader is the user of an earlier restore, which no test makes.
var oldLoader = databases.LoaderName(strings.Repeat("0", 26))

var aLoader = regexp.MustCompile(`darkpanel-restore-[0-9A-Z]{26}`)

// unnamed is text with LOADER for the user of the restore that a test makes,
// whose name ends in the id of the change.
func unnamed(text string) string {
	return aLoader.ReplaceAllStringFunc(text, func(name string) string {
		if name == oldLoader {
			return name
		}
		return "LOADER"
	})
}

func (p *pgFake) calls() []pgCall {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.ran)
}

// words are what PostgreSQL said and the statements that it spoke of.
func (p *pgFake) words() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for _, stderr := range p.said {
		for _, f := range readErrors(stderr).failures {
			out = append(out, f.said(), f.of())
		}
		for line := range strings.Lines(stderr) {
			for _, begins := range []string{"ERROR:  ", "FATAL:  "} {
				if _, words, ok := strings.Cut(line, begins); ok {
					out = append(out, strings.TrimSpace(words))
				}
			}
		}
	}
	return slices.DeleteFunc(out, func(words string) bool { return words == "" })
}

// option is what follows name in cmd.
func option(cmd []string, name string) string {
	if i := slices.Index(cmd, name); i >= 0 && i+1 < len(cmd) {
		return cmd[i+1]
	}
	return ""
}

// variable is the variable name of a psql.
func variable(cmd []string, name string) string {
	for _, a := range cmd {
		if v, ok := strings.CutPrefix(a, name+"="); ok {
			return v
		}
	}
	return ""
}

// recordIn is the first column of each row of the record that the script in
// reads, "none" without a row.
func recordIn(in string) string {
	_, rows, _ := strings.Cut(in, "FROM stdin;\n")
	rows, _, _ = strings.Cut(rows, "\\.\n")
	var keys []string
	for row := range strings.Lines(rows) {
		key, _, _ := strings.Cut(row, "\t")
		keys = append(keys, key)
	}
	return cmp.Or(strings.Join(keys, ","), "none")
}

// do records what, with the time ctx leaves for it, and answers what it fails
// with.
func (p *pgFake) do(ctx context.Context, what string) (stderr string, fails bool) {
	name := unnamed(what)
	p.mu.Lock()
	p.did = append(p.did, what)
	if end, ok := ctx.Deadline(); ok {
		p.budget[name] = time.Until(end)
	}
	on := p.onDo
	if f := p.fails[name]; f != nil && f.times != 0 {
		stderr, fails = f.says, true
		f.times--
	}
	p.mu.Unlock()
	if on != nil {
		on(what)
	}
	return stderr, fails
}

// pgAnswer is what ExecAttach answers.
type pgAnswer struct {
	code int
	tail []byte
	err  error
}

// exec runs ec and answers nil when it is none of a restore's commands.
func (p *pgFake) exec(ctx context.Context, ec dockerapi.ExecCreate, stdin io.Reader, stdout io.Writer) *pgAnswer {
	complain := func(code int, stderr string, err error) *pgAnswer {
		p.set(func(p *pgFake) { p.said = append(p.said, stderr) })
		if ec.Stderr != nil {
			_, _ = io.WriteString(ec.Stderr, stderr)
		}
		return &pgAnswer{code, []byte(stderr[max(0, len(stderr)-64<<10):]), err}
	}
	switch {
	case ec.Cmd[0] == "pg_restore":
		_, failed := p.do(ctx, "list")
		p.mu.Lock()
		reads, list, listErr, exit, breaks := p.reads, p.list, p.listErr, p.listExit, p.breaks["list"]
		p.mu.Unlock()
		n, err := io.ReadFull(stdin, make([]byte, reads))
		left := fmt.Errorf("dockerapi: exec attach: stdin: %w", dockerapi.ErrInputLeft)
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			left = nil
		}
		switch {
		case breaks != nil:
			_, _ = io.WriteString(stdout, list[:len(list)/2])
			return complain(0, "", breaks)
		case failed || listErr != "":
			return complain(exit, listErr, left)
		case err != nil && left != nil:
			return complain(1, "pg_restore: error: could not read from input file: end of file\n", fmt.Errorf("dockerapi: exec attach: stdin: %w", err))
		case n == 0:
			return complain(1, "pg_restore: error: input file is too short (read 0, expected 5)\n", nil)
		}
		_, _ = io.WriteString(stdout, list)
		return complain(0, "", left)
	case ec.Cmd[0] == "sh":
		return p.restore(ctx, ec, stdin, stdout, complain)
	case ec.Cmd[0] == "pg_dump":
		p.do(ctx, "dump "+strings.TrimPrefix(ec.Cmd[len(ec.Cmd)-1], "--dbname="))
		return nil
	case ec.Cmd[0] != "psql":
		return nil
	}

	raw, _ := io.ReadAll(stdin)
	in, db := string(raw), variable(ec.Cmd, "db")
	loader := variable(ec.Cmd, "loader")
	run := func(what, answer string) *pgAnswer {
		if stderr, failed := p.do(ctx, what); failed {
			return complain(3, stderr, nil)
		}
		_, _ = io.WriteString(stdout, answer+"\n")
		return complain(0, "", nil)
	}
	switch {
	case strings.Contains(in, "SELECT count(*) FROM pg_database WHERE datname"):
		return run("exists "+db, map[bool]string{true: "1", false: "0"}[slices.Contains(p.databases(), db)])
	case strings.Contains(in, "'locksEach'"):
		p.mu.Lock()
		facts, list := p.facts, p.list
		p.mu.Unlock()
		// One without a number is the table that was dumped.
		facts.Relations = maps.Clone(facts.Relations)
		for name, r := range facts.Relations {
			if m := regexp.MustCompile(`(?m)^[0-9]+; 1259 ([0-9]+) [A-Z ]+ ` + regexp.QuoteMeta(name) + " ").FindStringSubmatch(list); r.OID == 0 && m != nil {
				r.OID, _ = strconv.ParseInt(m[1], 10, 64)
				facts.Relations[name] = r
			}
		}
		if !slices.Contains(p.databases(), db) {
			facts.Owner, facts.Owners, facts.Relations, facts.Partitions, facts.Open = "", nil, nil, nil, 0
			facts.Users = slices.Clone(facts.Users)
			for i, u := range facts.Users {
				facts.Users[i].Opens = u.Name == "postgres"
			}
		}
		if !slices.Contains(p.databases(), variable(ec.Cmd, "of")) {
			facts.Bytes = 0
		}
		answer, err := json.Marshal(facts)
		if err != nil {
			return complain(3, err.Error(), nil)
		}
		return run("facts "+db, string(answer))
	case strings.Contains(in, "CREATE DATABASE %I"):
		what := "create " + db + " of " + variable(ec.Cmd, "owner") + " for " + variable(ec.Cmd, "others")
		if guests := variable(ec.Cmd, "guests"); guests != "[]" {
			what += ", open to " + guests
		}
		stderr, failed := p.do(ctx, what)
		if failed {
			return complain(3, stderr, nil)
		}
		p.f.addDatabase(db)
		return complain(0, "", nil)
	case strings.Contains(in, "pg_control_system()"):
		p.mu.Lock()
		rights := p.rights
		p.mu.Unlock()
		what := "rights " + option(ec.Cmd, "-d")
		if _, of, _ := strings.Cut(in, `\set of '`); of[0] != '\'' {
			what += " after " + of[:strings.Index(of, "'")] + ": " + recordIn(in)
		}
		return run(what, strings.TrimSuffix(rights, "\n"))
	case strings.Contains(in, "'ALTER DEFAULT PRIVILEGES %sREVOKE"):
		return run("set aside in "+option(ec.Cmd, "-d"), "")
	case strings.Contains(in, "REVOKE ALL ON %s FROM %s CASCADE"):
		return run("give back "+recordIn(in)+" in "+option(ec.Cmd, "-d"), "")
	case strings.Contains(in, "BEGIN;\nALTER DEFAULT PRIVILEGES FOR ROLE \""):
		_, later, _ := strings.Cut(in, "BEGIN;\n")
		return run("later in "+option(ec.Cmd, "-d")+": "+strings.TrimSuffix(later, ";\nCOMMIT;\n"), "")
	case strings.Contains(in, "CREATE SCHEMA public"):
		return run("public "+option(ec.Cmd, "-d"), "")
	case strings.Contains(in, "CREATE ROLE %I %s VALID UNTIL"):
		return run("user "+loader+" of "+variable(ec.Cmd, "users"), "")
	case strings.Contains(in, "pg_blocking_pids"):
		p.mu.Lock()
		watch := p.watch
		p.mu.Unlock()
		var answer struct {
			XID      string              `json:"xid"`
			Blockers []databases.Blocker `json:"blockers"`
		}
		if watch != nil {
			answer.XID, answer.Blockers = watch()
		}
		b, err := json.Marshal(answer)
		if err != nil {
			return complain(3, err.Error(), nil)
		}
		return run("watch", string(b))
	case strings.Contains(in, "pg_xact_status"):
		p.mu.Lock()
		ends, xid := p.ends, variable(ec.Cmd, "xid")
		p.mu.Unlock()
		if xid == "" {
			ends = "unknown"
		}
		return run("end "+xid, ends)
	case strings.Contains(in, "CREATE TEMP TABLE held"):
		return run("held by "+loader, "[]")
	case strings.Contains(in, "SELECT 'DROP ROLE '"):
		return run("remove "+loader, "")
	case strings.Contains(in, "SELECT relnamespace FROM pg_class"):
		db := option(ec.Cmd, "-d")
		if !slices.Contains(p.databases(), db) {
			return complain(2, "psql: error: connection to server failed: FATAL:  database \""+db+"\" does not exist\n", nil)
		}
		p.mu.Lock()
		n := p.objects[db]
		p.mu.Unlock()
		return run("empty "+db, strconv.Itoa(n))
	case strings.Contains(in, `DROP DATABASE :"db"`):
		return run("drop "+db, "")
	}
	return nil
}

// restore is a pg_restore that takes ids: it prints statements, or loads.
func (p *pgFake) restore(ctx context.Context, ec dockerapi.ExecCreate, stdin io.Reader, stdout io.Writer,
	complain func(code int, stderr string, err error) *pgAnswer) *pgAnswer {
	p.mu.Lock()
	leaves, breaks := p.leaves, p.breaks["names"]
	p.mu.Unlock()
	prints := option(ec.Cmd, "-f") == "-"
	var in []byte
	var err error
	if leaves && !prints {
		for ids := bufio.NewReader(stdin); err == nil && !bytes.HasSuffix(in, []byte("\n.\n")); {
			var line []byte
			line, err = ids.ReadBytes('\n')
			in = append(in, line...)
		}
	} else {
		in, err = io.ReadAll(stdin)
	}
	head, dump, _ := bytes.Cut(in, []byte("\n.\n"))
	c := pgCall{user: option(ec.Cmd, "-U"), db: option(ec.Cmd, "-d"), loader: variable(ec.Env, "PGAPPNAME"), inPlace: slices.Contains(ec.Cmd, "--single-transaction"),
		dump: string(dump), readErr: err}
	for line := range strings.FieldsSeq(string(head)) {
		id, _ := strconv.Atoi(line)
		c.ids = append(c.ids, id)
	}
	if prints {
		stderr, failed := p.do(ctx, "names")
		switch {
		case breaks != nil:
			return complain(0, "", breaks)
		case failed:
			return complain(1, stderr, nil)
		}
		p.mu.Lock()
		names := p.names
		p.mu.Unlock()
		_, _ = io.WriteString(stdout, names)
		return complain(0, "", fmt.Errorf("dockerapi: exec attach: stdin: %w", dockerapi.ErrInputLeft))
	}
	p.mu.Lock()
	what, run := "load "+c.db+" as "+c.user, p.load
	switch {
	case slices.ContainsFunc(p.ran, func(before pgCall) bool { return before.loader == c.loader }):
		what, run = "views "+c.db, p.views
	case c.inPlace:
		what += " in place"
	}
	p.ran = append(p.ran, c)
	p.mu.Unlock()
	p.do(ctx, what)
	if run != nil {
		code, stderr, err := run(ctx, &c)
		if leaves && err == nil {
			err = fmt.Errorf("dockerapi: exec attach: stdin: %w", dockerapi.ErrInputLeft)
		}
		return complain(code, stderr, err)
	}
	if err != nil {
		return complain(1, "pg_restore: error: could not read from input file: end of file\n", fmt.Errorf("dockerapi: exec attach: stdin: %w", err))
	}
	return complain(0, "", nil)
}

// databases are those of the instance pg1.
func (p *pgFake) databases() []string {
	p.f.mu.Lock()
	defer p.f.mu.Unlock()
	return slices.Concat([]string{"postgres"}, p.f.names["darkpanel-db-pg1"], p.templates)
}

func (f *dumpFake) addDatabase(db string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.names["darkpanel-db-pg1"] = append(slices.Clone(f.names["darkpanel-db-pg1"]), db)
}
