package databases

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// recordedList is the list of the live test's database zoo, as pg_restore of
// a series printed it.
func recordedList(t testing.TB, major string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "lists", "pg"+major+".list")) //nolint:gosec // G304: a fixture under testdata
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// entryLines are the lines of a list that stand for entries, as id and text.
func entryLines(t testing.TB, list []byte) (ids []int, texts []string) {
	t.Helper()
	for _, m := range regexp.MustCompile(`(?m)^(\d+); \d+ \d+ (.*)$`).FindAllStringSubmatch(string(list), -1) {
		id, err := strconv.Atoi(m[1])
		if err != nil {
			t.Fatal(err)
		}
		ids, texts = append(ids, id), append(texts, m[2])
	}
	return ids, texts
}

// listOf is the list of a dump whose entries, with the ids 1, 2 and so on,
// are lines: each a kind, schema, name and owner. A line that could be of two
// kinds is of the one with the longer name.
func listOf(lines ...string) []byte {
	var b strings.Builder
	b.WriteString(";\n; Selected TOC Entries:\n;\n")
	for i, l := range lines {
		number := "1259"
		if k := slices.IndexFunc(dumpKinds, func(k dumpKind) bool { return strings.HasPrefix(l, k.name+" ") }); k >= 0 && dumpKinds[k].number() != "" {
			number = dumpKinds[k].number()
		}
		fmt.Fprintf(&b, "%d; %s 16385 %s\n", i+1, number, l)
	}
	return []byte(b.String())
}

func ordinaryUsers(names ...string) []LoadUser {
	out := []LoadUser{{Name: "postgres", Opens: true}, {Name: "pg_monitor"}, {Name: "pg_database_owner"}}
	for _, n := range names {
		out = append(out, LoadUser{Name: n, Plain: true})
	}
	return out
}

// shopFacts is a database of app with the schema public, in an instance whose
// ordinary users are app, web and reader.
func shopFacts() LoadFacts {
	return LoadFacts{
		Owner: "app", Users: ordinaryUsers("app", "web", "reader"), Owners: []string{"app"}, Extensions: []string{"plpgsql"},
		Schemas: []LoadSchema{{"public", "pg_database_owner"}, {"pg_catalog", "postgres"}, {"information_schema", "postgres"}},
		Offered: []LoadName{{"plpgsql", true}, {"hstore", true}, {"pgcrypto", true}, {"pg_stat_statements", false}},
	}
}

func choose(t *testing.T, f LoadFacts, inPlace, superuser bool, lines ...string) LoadChoice {
	t.Helper()
	c, err := ChooseLoad(listOf(lines...), nil, f, inPlace, superuser)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestDumpKinds(t *testing.T) {
	// What has no schema has a hyphen behind its kind.
	noSchema := []string{"BLOB", "DATABASE", "PUBLICATION", "SUBSCRIPTION"}
	for i, k := range dumpKinds {
		for _, later := range dumpKinds[i+1:] {
			if strings.HasPrefix(later.name, k.name) {
				t.Errorf("%s stands before %s, whose entries it would take", k.name, later.name)
			}
			if strings.HasPrefix(k.name, later.name+" ") && !slices.Contains(noSchema, later.name) && k.number() == "" {
				t.Errorf("a %s in a schema named like the end of %s reads as one, because that kind has no number", later.name, k.name)
			}
		}
	}
}

// The words of a kind can be the name of a schema. The catalog that an entry
// comes from tells what it is.
func TestParseDumpListTellsKindsFromSchemas(t *testing.T) {
	const list = `218; 1259 16385 TABLE DATA customers web
219; 0 16385 TABLE DATA DATA customers web
220; 1259 16386 TABLE ATTACH customers web
221; 0 0 TABLE ATTACH ATTACH customers web
222; 1259 16387 SEQUENCE SET s web
223; 0 0 SEQUENCE SET SET s web
224; 1259 16388 SEQUENCE OWNED BY web
225; 0 0 SEQUENCE OWNED BY OWNED BY web
226; 1259 16389 INDEX ATTACH i web
227; 0 0 INDEX ATTACH ATTACH i web
228; 1259 16390 MATERIALIZED VIEW DATA v web
229; 0 16390 MATERIALIZED VIEW DATA DATA v web
230; 3381 16391 STATISTICS DATA s web
231; 0 0 STATISTICS DATA DATA customers web
232; 2604 16392 DEFAULT ACL t id web
233; 826 16393 DEFAULT ACL ACL DEFAULT PRIVILEGES FOR TABLES web
234; 2617 16394 OPERATOR CLASS <<< web
235; 2616 16395 OPERATOR CLASS CLASS c web
236; 2617 16396 OPERATOR FAMILY <<< web
237; 2753 16397 OPERATOR FAMILY FAMILY f web
`
	entries, err := parseDumpList([]byte(list), ordinaryUsers("web"))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, strings.Join([]string{e.kind.name, e.schema, e.name, e.owner}, "|"))
	}
	want := []string{
		"TABLE|DATA|customers|web", "TABLE DATA|DATA|customers|web", "TABLE|ATTACH|customers|web", "TABLE ATTACH|ATTACH|customers|web",
		"SEQUENCE|SET|s|web", "SEQUENCE SET|SET|s|web", "SEQUENCE|OWNED|BY|web", "SEQUENCE OWNED BY|OWNED|BY|web",
		"INDEX|ATTACH|i|web", "INDEX ATTACH|ATTACH|i|web", "MATERIALIZED VIEW|DATA|v|web", "MATERIALIZED VIEW DATA|DATA|v|web",
		"STATISTICS|DATA|s|web", "STATISTICS DATA|DATA|customers|web", "DEFAULT|ACL|t id|web", "DEFAULT ACL|ACL|DEFAULT PRIVILEGES FOR TABLES|web",
		"OPERATOR|CLASS|<<<|web", "OPERATOR CLASS|CLASS|c|web", "OPERATOR|FAMILY|<<<|web", "OPERATOR FAMILY|FAMILY|f|web",
	}
	if !slices.Equal(got, want) {
		t.Errorf("the entries read\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestParseDumpList(t *testing.T) {
	users := ordinaryUsers("zoo_app", "web", "zoo_reader")
	for _, m := range Majors {
		if m.Engine != EnginePostgres {
			continue
		}
		t.Run(m.Version, func(t *testing.T) {
			list := recordedList(t, m.Version)
			entries, err := parseDumpList(list, users)
			if err != nil {
				t.Fatal(err)
			}
			ids, texts := entryLines(t, list)
			if len(entries) != len(ids) || len(ids) < 170 {
				t.Fatalf("%d entries of %d lines", len(entries), len(ids))
			}
			read := map[string]bool{}
			for i, e := range entries {
				if text := e.kind.name + " " + e.schema + " " + e.name + " " + e.owner; e.id != ids[i] || text != texts[i] || e.lacks {
					t.Errorf("entry %d is %q (lacks %t), want %d %q with an owner the instance has", e.id, text, e.lacks, ids[i], texts[i])
				}
				if !slices.Contains(dumpKinds, *e.kind) {
					t.Errorf("the kind of %q is not known", texts[i])
				}
				read[strings.Join([]string{e.kind.name, e.schema, e.name, e.owner}, "|")] = true
			}
			for _, want := range []string{
				"DATABASE|-|zoo|zoo_app",
				"DATABASE PROPERTIES|-|zoo|zoo_app",
				"COMMENT|-|SCHEMA \"My Schema\"|zoo_app",
				"ACL|-|SCHEMA public|pg_database_owner",
				"EXTENSION|-|uuid-ossp|",
				"COMMENT|-|EXTENSION \"uuid-ossp\"|",
				"CAST|-|CAST (z.comp AS text)|",
				"FUNCTION|z|sfunc(integer, integer)|zoo_app",
				"TEXT SEARCH CONFIGURATION|z|sc|zoo_app",
				"TABLE|public|line break;--TO|zoo_app",
				"TABLE|My|Schema My Table|zoo_app",
				"MATERIALIZED VIEW|z|mv|zoo_app",
				"MATERIALIZED VIEW DATA|z|mv|zoo_app",
				"TABLE|w|x|web",
				"SEQUENCE OWNED BY|public|visits_id_seq|web",
				"CONSTRAINT|public|p2a p2a_pkey|zoo_app",
				"CHECK CONSTRAINT|z|t nn|zoo_app",
				"DEFAULT ACL|-|DEFAULT PRIVILEGES FOR FUNCTIONS|zoo_app",
			} {
				if !read[want] {
					t.Errorf("no entry reads %s", want)
				}
			}
		})
	}

	odd := listOf("TABLE public a old web", "TABLE public b web", "TABLE public c line  break", "TABLE public d stranger", "PROPERTY GRAPH public g web", "TABLE public e two words")
	entries, err := parseDumpList(odd, ordinaryUsers("web", "line\r\nbreak"))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, fmt.Sprintf("%s: %q, lacks %t, %d locks", e, e.owner, e.lacks, e.kind.locks))
	}
	want := []string{
		`TABLE public.a old: "web", lacks false, 12 locks`, `TABLE public.b: "web", lacks false, 12 locks`,
		`TABLE public.c: "line\r\nbreak", lacks false, 12 locks`, `TABLE public.d: "stranger", lacks true, 12 locks`,
		`PROPERTY GRAPH public.g: "web", lacks false, 3 locks`, `TABLE public.e two: "words", lacks true, 12 locks`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("the entries read\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestParseDumpListRefuses(t *testing.T) {
	users := ordinaryUsers("web", "old web", "line\nbreak", "line break", "tail ")
	for name, tt := range map[string]struct {
		list string
		want error
	}{
		"no id":                               {"x; 1 2 TABLE public a web\n", errDumpListUnread},
		"a number missing":                    {"5; 1 TABLE public a web\n", errDumpListUnread},
		"text before the list":                {"pg_restore: error\n5; 1 2 TABLE public a web\n", errDumpListUnread},
		"no kind":                             {"5; 1 2 table public a web\n", errDumpListUnread},
		"a kind alone":                        {"5; 1 2 TABLE\n", errDumpListUnread},
		"no owner":                            {"5; 1 2 TABLE public web\n", errDumpListUnread},
		"an id twice":                         {"5; 1 2 TABLE public a web\n5; 1 2 TABLE public b web\n", errDumpListUnread},
		"an id too large":                     {"99999999999999999999; 1 2 TABLE public a web\n", errDumpListUnread},
		"an owner two users fit":              {"5; 1 2 TABLE public a old web\n", errDumpListAmbiguous},
		"two users who read alike":            {"5; 1 2 TABLE public a line break\n", errDumpListAmbiguous},
		"a user whose name ends with a space": {"5; 1 2 TABLE public a tail \n", errDumpListAmbiguous},
		"8 MiB and a byte":                    {strings.Repeat(";", MaxDumpText+1), errDumpListLong},
	} {
		t.Run(name, func(t *testing.T) {
			if entries, err := parseDumpList([]byte(tt.list), users); !errors.Is(err, tt.want) {
				t.Errorf("%d entries and %v, want %v", len(entries), err, tt.want)
			}
			if _, err := ChooseLoad([]byte(tt.list), nil, LoadFacts{Users: users}, true, true); !errors.Is(err, tt.want) {
				t.Errorf("the choice answers %v, want %v", err, tt.want)
			}
		})
	}
	if entries, err := parseDumpList([]byte(strings.Repeat(";", MaxDumpText)), users); err != nil || len(entries) != 0 {
		t.Errorf("a list of 8 MiB answers %d entries and %v", len(entries), err)
	}
}

// zooFacts is the database the lists were recorded from, as it was then.
func zooFacts() LoadFacts {
	f := shopFacts()
	f.Owner, f.Users, f.Owners = "zoo_app", ordinaryUsers("zoo_app", "web", "zoo_reader"), []string{"zoo_app", "web"}
	f.Extensions = []string{"plpgsql", "btree_gist", "citext", "hstore", "uuid-ossp"}
	f.Schemas = append(f.Schemas, LoadSchema{"z", "zoo_app"}, LoadSchema{"w", "web"})
	for _, name := range []string{"My Schema", "DATA", "SET", "ATTACH"} {
		f.Schemas = append(f.Schemas, LoadSchema{name, "zoo_app"})
	}
	for _, e := range f.Extensions {
		f.Offered = append(f.Offered, LoadName{e, true})
	}
	f.Partitions = map[string][]string{"public p": {"public p0", "public p1", "public p2"}, "public p2": {"public p2a", "public p2b"},
		"My Schema By Day": {"My Schema By Day 1"}}
	f.Attached = map[string]string{"My Schema By Day 1 By Day 1_pkey": "My Schema By Day By Day_pkey"}
	for part, whole := range map[string]string{"p0": "p", "p1": "p", "p2": "p", "p2a": "p2", "p2b": "p2"} {
		for _, key := range []string{"_pkey", "_d_t_id_key"} {
			f.Attached["public "+part+" "+part+key] = "public " + whole + " " + whole + key
		}
		f.Attached["public "+part+"_t_idx"] = "public " + whole + "_t_idx"
	}
	f.Relations = map[string]LoadRelation{
		"public visits": {Kind: "r", Columns: []string{"id", "at"}}, "DATA customers": {Kind: "r", Columns: []string{"id"}},
		"public by_customer": {Kind: "v", Columns: []string{"id integer", "name character varying(20)", "count bigint"}},
	}
	return f
}

// attached matches the lines of the keys and indexes of partitions in the zoo.
var attached = regexp.MustCompile(`^(CONSTRAINT public p[0-9]\w* |CONSTRAINT My Schema By Day 1 |INDEX public p[0-9]\w*_t_idx )`)

func TestChooseInPlace(t *testing.T) {
	for _, m := range Majors {
		if m.Engine != EnginePostgres {
			continue
		}
		t.Run(m.Version, func(t *testing.T) {
			list := recordedList(t, m.Version)
			c, err := ChooseLoad(list, nil, zooFacts(), true, false)
			if err != nil {
				t.Fatal(err)
			}
			// TestChooseKeyOrder is about where the keys and indexes of partitions go.
			var want, views, named []int
			ids, texts := entryLines(t, list)
			for i, text := range texts {
				switch {
				case attached.MatchString(text),
					regexp.MustCompile(`^(DATABASE|(ACL|COMMENT) - DATABASE|EXTENSION|COMMENT - EXTENSION) |^SCHEMA - (z|w|My Schema|DATA|SET|ATTACH) `).MatchString(text):
					continue
				case strings.HasPrefix(text, "MATERIALIZED VIEW DATA "):
					views = append(views, ids[i])
					continue
				case regexp.MustCompile(`^(ACL|DEFAULT ACL|POLICY|VIEW public by_customer) `).MatchString(text):
					named = append(named, ids[i])
				}
				want = append(want, ids[i])
			}
			got := slices.DeleteFunc(slices.Clone(c.IDs), func(id int) bool { return attached.MatchString(texts[slices.Index(ids, id)]) })
			if !slices.Equal(got, want) || len(c.IDs) != len(want)+16 {
				for i := range min(len(got), len(want)) {
					if got[i] != want[i] {
						t.Fatalf("%d ids, want %d and the 16 keys and indexes of partitions; the first other one that differs is %d, want %d", len(c.IDs), len(want), got[i], want[i])
					}
				}
				t.Fatalf("%d ids, want %d and the 16 keys and indexes of partitions", len(c.IDs), len(want))
			}
			if !slices.Equal(c.ViewIDs, views) || len(views) != 2 || !slices.Equal(slices.Sorted(slices.Values(c.NameIDs)), slices.Sorted(slices.Values(named))) || len(named) < 20 {
				t.Errorf("the views are %v and the entries whose text is read %v, want %v and %v", c.ViewIDs, c.NameIDs, views, named)
			}
			wantStays := []string{"extension btree_gist", "extension citext", "extension hstore", "extension uuid-ossp",
				"schema ATTACH", "schema DATA", "schema My Schema", "schema SET", "schema w", "schema z"}
			if !slices.Equal(c.Stays, wantStays) || c.Left != 0 || len(c.NeedSuperuser)+len(c.Missing)+len(c.Absent)+len(c.First) != 0 || c.MakePublic || c.Nothing {
				t.Errorf("the choice is %+v, want %q to stay and nothing refused or left out", c, wantStays)
			}
		})
	}

	// What is left out, and only then. The entries of tables stay with their
	// owners, whatever becomes of the schema they are in.
	f := shopFacts()
	f.Schemas = append(f.Schemas, LoadSchema{"sales", "postgres"}, LoadSchema{`Shop "2"`, "app"})
	lines := []string{
		"SCHEMA - sales app",
		"COMMENT - SCHEMA sales app",         // 2: of a schema that stays and is not theirs now
		"ACL - SCHEMA sales app",             // 3
		`ACL - SCHEMA "Shop ""2""" postgres`, // of a schema that is theirs now, whoever had it
		"TABLE sales orders app",             //
		"ACL sales TABLE orders app",         //
		"ACL public TABLE audit postgres",    // 7: of an object of the superuser
		"COMMENT - EXTENSION pgcrypto ",      // of an extension the database lacks
		"SECURITY LABEL - ROLE x postgres",   // 9
		"DEFAULT ACL public DEFAULT x app",   //
		"DEFAULT ACL public DEFAULT x web",   // 11: of somebody who owns nothing here
		"DEFAULT ACL - DEFAULT x postgres",   // 12
		"MATERIALIZED VIEW DATA sales v app", // a list of its own
		"USER MAPPING - USER MAPPING app SERVER far app",
		"SCHEMA - DATABASE x app", // no rights of a database, whatever it is called
		"ACL - SCHEMA fresh app",  // of a schema that the load makes
	}
	if c := choose(t, f, true, false, lines...); !slices.Equal(c.IDs, []int{4, 5, 6, 8, 10, 14, 15, 16}) || c.Left != 6 || !slices.Equal(c.ViewIDs, []int{13}) ||
		!slices.Equal(c.NameIDs, []int{4, 6, 10, 14, 16}) {
		t.Errorf("without superuser rights the choice is %+v, want 4, 5, 6, 8, 10 and 14 to 16 with 6 left out", c)
	}
	if c := choose(t, f, true, true, lines...); !slices.Equal(c.IDs, []int{2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 14, 15, 16}) || c.Left != 0 || !slices.Equal(c.Stays, []string{"schema sales"}) {
		t.Errorf("with superuser rights the choice is %+v, want all but the schema that stays", c)
	}
}

func TestChooseUsers(t *testing.T) {
	base := []string{"DATABASE - shop web", "TABLE public a app", "TABLE public b web", "TABLE public c app", "DEFAULT ACL public DEFAULT x reader"}
	for name, tt := range map[string]struct {
		change  func(f *LoadFacts)
		inPlace bool
		lines   []string
		owner   string
		users   []string
	}{
		"a new database gets the dump's owner":         {lines: base, owner: "web", users: []string{"web", "app"}},
		"of a dump of the superuser, who has the most": {lines: append([]string{"DATABASE - shop postgres"}, base[1:]...), owner: "app", users: []string{"app", "web"}},
		"the first by name when equal":                 {lines: []string{"DATABASE - shop postgres", "TABLE public a web", "TABLE public b app"}, owner: "app", users: []string{"app", "web"}},
		"default rights do not count":                  {lines: []string{"DATABASE - shop postgres", "TABLE public a web", "DEFAULT ACL - DEFAULT x app", "DEFAULT ACL - DEFAULT y app"}, owner: "web", users: []string{"web"}},
		"an owner the instance lacks":                  {lines: append([]string{"DATABASE - shop gone"}, base[1:]...), owner: "app", users: []string{"app", "web"}},
		"nobody ordinary":                              {lines: []string{"DATABASE - shop postgres", "TABLE public a postgres"}, owner: ""},
		"the owner of the dump owns nothing in it":     {lines: []string{"DATABASE - shop reader", "TABLE public a app"}, owner: "reader", users: []string{"reader", "app"}},
		"in place the present owner comes first":       {inPlace: true, lines: base, users: []string{"app", "web"}},
		"in place with those who own something now": {inPlace: true, lines: base[:2], users: []string{"app", "reader", "web"},
			change: func(f *LoadFacts) { f.Owners = []string{"web", "postgres", "reader"} }},
		"in place in a database of the superuser": {inPlace: true, lines: base, users: []string{"app", "web"},
			change: func(f *LoadFacts) { f.Owner, f.Owners = "postgres", []string{"postgres"} }},
	} {
		t.Run(name, func(t *testing.T) {
			f := shopFacts()
			if tt.change != nil {
				tt.change(&f)
			}
			if c := choose(t, f, tt.inPlace, false, tt.lines...); c.Owner != tt.owner || !slices.Equal(c.Users, tt.users) {
				t.Errorf("the database gets the owner %q and is loaded by %q, want %q and %q", c.Owner, c.Users, tt.owner, tt.users)
			}
		})
	}
}

func TestChooseNeedsSuperuser(t *testing.T) {
	const only = ": only the superuser can create it"
	for _, tt := range []struct{ line, item string }{
		{"TABLE public audit postgres", "TABLE public.audit: belongs to postgres"},
		{"SCHEMA - audit postgres", "SCHEMA audit: belongs to postgres"},
		{"ACCESS METHOD - am ", "ACCESS METHOD am" + only},
		{"EVENT TRIGGER - audit_ddl postgres", "EVENT TRIGGER audit_ddl" + only},
		{"FOREIGN DATA WRAPPER - w app", "FOREIGN DATA WRAPPER w" + only},
		{"OPERATOR CLASS public oc app", "OPERATOR CLASS public.oc" + only},
		{"OPERATOR FAMILY public of app", "OPERATOR FAMILY public.of" + only},
		{"PROCEDURAL LANGUAGE - l app", "PROCEDURAL LANGUAGE l" + only},
		{"PUBLICATION TABLES IN SCHEMA public p public app", "PUBLICATION TABLES IN SCHEMA public.p public" + only},
		{"SHELL TYPE public s app", "SHELL TYPE public.s" + only},
		{"SUBSCRIPTION - s app", "SUBSCRIPTION s" + only},
		{"SUBSCRIPTION TABLE public s t app", "SUBSCRIPTION TABLE public.s t" + only},
		{"TEXT SEARCH PARSER public p ", "TEXT SEARCH PARSER public.p" + only},
		{"TEXT SEARCH TEMPLATE public t ", "TEXT SEARCH TEMPLATE public.t" + only},
		{"EXTENSION - pg_stat_statements ", "EXTENSION pg_stat_statements" + only},
		{"TABLE public orders web", ""},
		{"TABLE other_schema orders web", ""},
		{"EXTENSION - hstore ", ""},
		{"FUNCTION public f(integer, text) pg_database_owner", ""},
	} {
		t.Run(tt.line, func(t *testing.T) {
			lines := []string{"DATABASE - shop app", "SCHEMA - other_schema app", "TABLE public a app", tt.line}
			var want []string
			if tt.item != "" {
				want = []string{tt.item}
			}
			for _, inPlace := range []bool{true, false} {
				c := choose(t, shopFacts(), inPlace, false, lines...)
				if !slices.Equal(c.NeedSuperuser, want) || slices.Contains(c.IDs, 4) != (want == nil) || c.Nothing {
					t.Errorf("in place %t: the superuser is needed for %q and the ids are %v, want %q", inPlace, c.NeedSuperuser, c.IDs, want)
				}
				if c := choose(t, shopFacts(), inPlace, true, lines...); len(c.NeedSuperuser) != 0 || !slices.Equal(c.IDs, []int{2, 3, 4}) {
					t.Errorf("in place %t: with superuser rights the choice is %+v, want everything loaded", inPlace, c)
				}
			}
		})
	}

	// A table counts once, whatever belongs to it.
	t.Run("a table with all that belongs to it", func(t *testing.T) {
		lines := []string{"TABLE public a app", "TABLE public audit postgres", "SEQUENCE public audit_id_seq postgres", "SEQUENCE OWNED BY public audit_id_seq postgres",
			"DEFAULT public audit id postgres", "TABLE DATA public audit postgres", "SEQUENCE SET public audit_id_seq postgres", "CONSTRAINT public audit audit_pkey postgres",
			"INDEX public audit_at postgres", "TRIGGER public audit t postgres", "RULE public audit r postgres", "FK CONSTRAINT public audit audit_fkey postgres",
			"POLICY public audit p postgres", "ROW SECURITY public audit postgres", "EVENT TRIGGER - audit_ddl postgres"}
		want := []string{"TABLE public.audit: belongs to postgres", "EVENT TRIGGER audit_ddl" + only}
		if c := choose(t, shopFacts(), true, false, lines...); !slices.Equal(c.NeedSuperuser, want) || !slices.Equal(c.IDs, []int{1}) {
			t.Errorf("the superuser is needed for %q and the ids are %v, want %q and the other table", c.NeedSuperuser, c.IDs, want)
		}
		if c := choose(t, shopFacts(), true, false, "SEQUENCE public numbers postgres"); !slices.Equal(c.NeedSuperuser, []string{"SEQUENCE public.numbers: belongs to postgres"}) {
			t.Errorf("for a sequence of its own the superuser is needed for %q", c.NeedSuperuser)
		}
		// Rows without the table that they belong to are still refused.
		if c := choose(t, shopFacts(), true, false, "TABLE public a app", "TABLE DATA public audit postgres"); !slices.Equal(c.NeedSuperuser, []string{"TABLE DATA public.audit: belongs to postgres"}) {
			t.Errorf("for rows alone the superuser is needed for %q", c.NeedSuperuser)
		}
	})
	t.Run("nobody ordinary owns anything", func(t *testing.T) {
		f := shopFacts()
		f.Owner, f.Owners = "postgres", nil
		const none = "nothing in it belongs to a user of the instance"
		if c := choose(t, f, true, false, "EXTENSION - hstore "); !slices.Equal(c.NeedSuperuser, []string{none}) {
			t.Errorf("the superuser is needed for %q, want %q", c.NeedSuperuser, none)
		}
		if c := choose(t, f, false, true, "EXTENSION - hstore "); len(c.NeedSuperuser) != 0 {
			t.Errorf("with superuser rights they are needed for %q", c.NeedSuperuser)
		}
	})
	t.Run("rights passed on", func(t *testing.T) {
		text := []byte("SET SESSION AUTHORIZATION reader;\nGRANT SELECT ON TABLE public.a TO web;\nRESET SESSION AUTHORIZATION;\n" +
			"SET SESSION AUTHORIZATION reader;\nGRANT SELECT ON TABLE public.b TO web;\nRESET SESSION AUTHORIZATION;\n")
		c := choose(t, shopFacts(), true, false, "TABLE public a app")
		c.ReadNames(text, shopFacts(), false)
		if !slices.Equal(c.NeedSuperuser, []string{"rights that reader passed on"}) || len(c.Missing) != 0 {
			t.Errorf("the superuser is needed for %q and %q are missing, want the rights that reader passed on, once", c.NeedSuperuser, c.Missing)
		}
		c = choose(t, shopFacts(), true, true, "TABLE public a app")
		if c.ReadNames(text, shopFacts(), true); len(c.NeedSuperuser) != 0 {
			t.Errorf("with superuser rights they are needed for %q", c.NeedSuperuser)
		}
	})
}

func TestChooseMissing(t *testing.T) {
	lines := []string{"DATABASE - shop gone", "TABLE public a bi", "TABLE public b app", "DEFAULT ACL - DEFAULT x tenant", "ACL public TABLE b app",
		"EXTENSION - adminpack ", "TABLE public c pg_newer_role", "TABLE public d bi"}
	for _, superuser := range []bool{false, true} {
		c := choose(t, shopFacts(), true, superuser, lines...)
		if !slices.Equal(c.Missing, []string{"bi", "tenant"}) || !slices.Equal(c.Absent, []string{"adminpack"}) || c.Nothing {
			t.Errorf("superuser %t: %q are missing and %q absent, want bi and tenant, and adminpack", superuser, c.Missing, c.Absent)
		}
		c.ReadNames([]byte("GRANT SELECT ON TABLE public.b TO zoe;\nGRANT SELECT ON TABLE public.b TO bi;\nGRANT SELECT ON TABLE public.b TO PUBLIC;\n"+
			"GRANT SELECT ON TABLE public.b TO pg_monitor;\nGRANT SELECT ON TABLE public.b TO pg_newer_role;\nSET SESSION AUTHORIZATION \"amy\nlee\";\n"), shopFacts(), superuser)
		if !slices.Equal(c.Missing, []string{"amy lee", "bi", "tenant", "zoe"}) || !superuser && !slices.Contains(c.NeedSuperuser, "rights that amy lee passed on") {
			t.Errorf("superuser %t: with the text of the rights %q are missing, want amy lee and zoe too, on one line, and neither PUBLIC nor a role of the server", superuser, c.Missing)
		}
	}
	// Statement by statement the extension alone fails, and is named.
	if c := choose(t, shopFacts(), false, false, lines[2], lines[5]); !slices.Equal(c.Absent, []string{"adminpack"}) || !slices.Equal(c.IDs, []int{1, 2}) {
		t.Errorf("for a new database the choice is %+v, want the absent extension named and tried", c)
	}
}

func TestChoosePublic(t *testing.T) {
	entries := []string{"SCHEMA - public postgres", "COMMENT - SCHEMA public postgres", "ACL - SCHEMA public postgres", "TABLE public a app"}
	owned := func(owner string) LoadFacts {
		f := shopFacts()
		f.Schemas[0].Owner = owner
		return f
	}
	for name, tt := range map[string]struct {
		facts LoadFacts
		lines []string
		ids   []int
		left  int
	}{
		"it belongs to the superuser in the dump and now": {facts: owned("postgres"), lines: entries, ids: []int{4}, left: 3},
		"only in the dump": {facts: owned("app"), lines: entries, ids: []int{2, 3, 4}, left: 1},
		"only now":         {facts: owned("postgres"), lines: []string{"SCHEMA - public app", "ACL - SCHEMA public app", "TABLE public a app"}, ids: []int{3}, left: 2},
		"it is the database owner's in both": {facts: owned("pg_database_owner"), lines: []string{"SCHEMA - public app", "ACL - SCHEMA public pg_database_owner", "TABLE public a app"},
			ids: []int{1, 2, 3}},
	} {
		t.Run(name, func(t *testing.T) {
			c := choose(t, tt.facts, true, false, tt.lines...)
			if !slices.Equal(c.IDs, tt.ids) || c.Left != tt.left || c.MakePublic || len(c.NeedSuperuser) != 0 || len(c.Stays) != 0 {
				t.Errorf("the choice is %+v, want %v with %d left out and no superuser rights needed", c, tt.ids, tt.left)
			}
		})
	}
	if c := choose(t, owned("postgres"), true, true, entries...); !slices.Equal(c.IDs, []int{1, 2, 3, 4}) || c.Left != 0 {
		t.Errorf("with superuser rights the choice is %+v, want the entry of public loaded too", c)
	}

	lacks := shopFacts()
	lacks.Schemas = lacks.Schemas[1:]
	for _, tt := range []struct {
		line  string
		makes bool
	}{
		{"TABLE public a app", true}, {"ACL - SCHEMA public pg_database_owner", true}, {"SCHEMA - public app", true}, {"TABLE other a app", false},
	} {
		for _, superuser := range []bool{false, true} {
			if c := choose(t, lacks, true, superuser, "TABLE other b app", tt.line); c.MakePublic != tt.makes || !slices.Equal(c.IDs, []int{1, 2}) {
				t.Errorf("a database without public and the entry %s: %+v, want it made %t", tt.line, c, tt.makes)
			}
		}
	}
}

func TestChooseKeyOrder(t *testing.T) {
	for _, m := range Majors {
		if m.Engine != EnginePostgres {
			continue
		}
		t.Run(m.Version, func(t *testing.T) {
			list := recordedList(t, m.Version)
			c, err := ChooseLoad(list, nil, zooFacts(), true, false)
			if err != nil {
				t.Fatal(err)
			}
			ids, texts := entryLines(t, list)
			var order []string
			for _, id := range c.IDs {
				order = append(order, texts[slices.Index(ids, id)])
			}
			first := slices.IndexFunc(order, func(text string) bool { return strings.HasPrefix(text, "CONSTRAINT ") })
			index := slices.IndexFunc(order, func(text string) bool { return strings.HasPrefix(text, "INDEX ") })
			keys, indexes := order[first:first+11], order[index:index+5]
			if slices.ContainsFunc(slices.Concat(keys, indexes), func(text string) bool { return !attached.MatchString(text) }) {
				t.Errorf("the first keys and indexes are\n%s\n%s\nwant the 11 and the 5 of partitions", strings.Join(keys, "\n"), strings.Join(indexes, "\n"))
			}

			// The rows come before every key, and what needs a key behind it.
			if rows := slices.IndexFunc(order[first:], func(text string) bool { return strings.HasPrefix(text, "TABLE DATA ") }); rows >= 0 {
				t.Errorf("the keys of partitions stand before %q", order[first+rows])
			}
			key := slices.Index(order, "CONSTRAINT public customers customers_pkey zoo_app")
			for _, needs := range []string{"MATERIALIZED VIEW public per_customer zoo_app", "FUNCTION public customers_from(integer) zoo_app",
				"COMMENT public CONSTRAINT customers_pkey ON customers zoo_app", "RULE public by_customer _RETURN zoo_app"} {
				if at := slices.Index(order, needs); key < first+11 || at < key {
					t.Errorf("%q is at %d and the key it needs at %d", needs, at, key)
				}
			}

			// Nothing is dropped in a new database, so nothing has to move.
			if c, err = ChooseLoad(list, nil, zooFacts(), false, false); err != nil {
				t.Fatal(err)
			}
			if of := slices.DeleteFunc(slices.Clone(ids), func(id int) bool { return !slices.Contains(c.IDs, id) }); !slices.Equal(c.IDs, of) {
				t.Errorf("for a new database the order is\n%v, want that of the list\n%v", c.IDs, of)
			}
		})
	}

	// What is attached now decides, whatever the dump says of it: a partition
	// that was detached, one that was attached since, and names with a space.
	f := shopFacts()
	f.Attached = map[string]string{"public old old_pkey": "public ev ev_pkey", "public t 1 t 1_pkey": "public ev ev_pkey", "public ev_2 a ev_2 a_pkey": "public ev_2 ev_2_pkey",
		"My Schema t\n1 t\n1_pkey": "public ev ev_pkey", "public t_i": "public ev_i", "public t f": "public ev f"}
	lines := []string{"TABLE DATA public ev app", "CONSTRAINT public aa aa_pkey app", "MATERIALIZED VIEW public by_aa app", "CONSTRAINT public ev ev_pkey app",
		"CONSTRAINT public ev_2 ev_2_pkey app", "CONSTRAINT public ev_2 a ev_2 a_pkey app", "CONSTRAINT public old old_pkey app", "CONSTRAINT public t t_pkey app",
		"CONSTRAINT public t 1 t 1_pkey app", "CONSTRAINT My Schema t 1 t 1_pkey app", "CONSTRAINT other old old_pkey app", "INDEX public a_i app", "INDEX public ev_i app",
		"INDEX public t_i app", "INDEX ATTACH public ev_2_pkey app", "FK CONSTRAINT public a f app", "FK CONSTRAINT public ev f app", "FK CONSTRAINT public t f app"}
	want := []int{1, 6, 7, 9, 10, 2, 3, 4, 5, 8, 11, 14, 12, 13, 15, 18, 16, 17}
	if c := choose(t, f, true, false, lines...); !slices.Equal(c.IDs, want) || len(c.First) != 0 {
		t.Errorf("the order is %v and first %q, want %v and nothing", c.IDs, c.First, want)
	}
	if got := choose(t, f, false, false, lines...).IDs; !slices.IsSorted(got) {
		t.Errorf("for a new database the order is %v, want that of the list", got)
	}
}

func TestChoosePartitionsThatGo(t *testing.T) {
	f := shopFacts()
	f.Partitions = map[string][]string{
		"public ev":       {"public ev_dec21", "public ev_dec22", "public ev_2025"},
		"public ev_dec22": {"public ev_dec22_a"},
		"public ev_2025":  {"public ev_2025_q1", "other ev_2025\nq2"},
		"public new":      {"public new_1"},
		"public far":      {"public far_1"},
	}
	lines := []string{"TABLE public ev app", "TABLE public ev_dec21 app", "TABLE public ev_2025 app", "TABLE public ev_2025_q1 app",
		"FOREIGN TABLE public far app", "TABLE DATA public new app", "TABLE public plain app"}
	want := []string{"other.ev_2025 q2", "public.ev_dec22", "public.ev_dec22_a", "public.far_1"}
	if c := choose(t, f, true, false, lines...); !slices.Equal(c.Gone, want) {
		t.Errorf("the partitions %q go, want %q", c.Gone, want)
	}
	if c := choose(t, f, false, false, lines...); len(c.Gone) != 0 {
		t.Errorf("a restore into a new database deletes %q", c.Gone)
	}
}

// A table of a user with rights over the instance goes to its owner in the dump,
// which the plan says. One that belongs to an ordinary user stays his.
func TestChooseTablesThatGoBack(t *testing.T) {
	f := shopFacts()
	f.Users = append(f.Users, LoadUser{Name: "dba"})
	f.Relations = map[string]LoadRelation{
		"public a": {Kind: "r", Owner: "app"}, "public b": {Kind: "r", Owner: "web"}, "public of\npostgres": {Kind: "p", Owner: "postgres"}, "public v": {Kind: "v", Owner: "dba"},
		"s m": {Kind: "m", Owner: testLoader}, "public other": {Kind: "r", Owner: "postgres"}, "public k": {Kind: "v", Owner: "postgres"},
	}
	lines := []string{"TABLE public a app", "TABLE public b app", "TABLE public of postgres app", "VIEW public v web", "MATERIALIZED VIEW s m app", "TABLE public new app",
		"SEQUENCE public other app", "TABLE public k app", "TABLE DATA public b app"}
	c := choose(t, f, true, false, lines...)
	if want := []string{"public.of postgres (app)", "public.v (web)", "s.m (app)"}; !slices.Equal(c.Back, want) || !slices.Equal(c.BackFrom, []string{testLoader, "dba", "postgres"}) {
		t.Errorf("the tables %q go back from %q, want %q", c.Back, c.BackFrom, want)
	}
	// The superuser's rights bring back what the dump has of him.
	c = choose(t, f, true, true, "TABLE public a postgres", "TABLE public of postgres postgres", "VIEW public v postgres")
	if want := []string{"public.v (postgres)"}; !slices.Equal(c.Back, want) || !slices.Equal(c.BackFrom, []string{"dba"}) {
		t.Errorf("with the superuser's rights the tables %q go back from %q, want %q", c.Back, c.BackFrom, want)
	}
	if c := choose(t, f, false, false, lines...); len(c.Back) != 0 {
		t.Errorf("into a new database the tables %q go back", c.Back)
	}
}

// Whoever the dump names was a user when it was taken, also when a right of his
// is left out, or that of the database, which no restore repeats. A table with
// another number than in the dump was made again since, and so was every one of
// an instance that is newer.
func TestChooseWhatTheDumpKnows(t *testing.T) {
	list := []byte("9; 1262 16384 DATABASE - shop app\n8; 0 0 ACL - DATABASE shop app\n7; 826 16400 DEFAULT ACL public DEFAULT PRIVILEGES FOR TABLES postgres\n" +
		"1; 1259 17 TABLE public a app\n2; 1259 18 TABLE public b web\n3; 1259 19 SEQUENCE public c app\n4; 1259 20 VIEW s d app\n5; 0 17 TABLE DATA public a app\n6; 0 0 ACL public TABLE a app\n")
	ids, err := RightsIDs(list)
	if err != nil || !slices.Equal(ids, []int{8, 7, 6}) {
		t.Errorf("the rights are the entries %v (%v), want 8, 7 and 6", ids, err)
	}
	if _, err := RightsIDs([]byte("no list\n")); !errors.Is(err, errDumpListUnread) {
		t.Errorf("the rights of what is no list answer %v", err)
	}
	const rights = `GRANT CONNECT ON DATABASE shop TO guest;
ALTER DEFAULT PRIVILEGES FOR ROLE postgres IN SCHEMA public GRANT SELECT ON TABLES TO "The Viewer";
GRANT SELECT ON TABLE public.a TO reader; GRANT SELECT(i) ON TABLE public.a TO clerk;
`
	f := shopFacts()
	f.Relations = map[string]LoadRelation{"public a": {Kind: "r", Owner: "app", OID: 17}, "public b": {Kind: "r", Owner: "web", OID: 99},
		"public c": {Kind: "S", Owner: "app", OID: 98}, "s d": {Kind: "v", Owner: "app", OID: 97}, "public e": {Kind: "r", Owner: "app", OID: 96}}
	for _, newer := range []bool{false, true} {
		f.Newer = newer
		again, remade := []int64{99, 98, 97}, []string{"public.b"}
		if newer {
			again, remade = []int64{17, 99, 98, 97}, []string{"public.a", "public.b"}
		}
		c, err := ChooseLoad(list, []byte(rights), f, true, false)
		if err != nil || !slices.Equal(c.Known, []string{"The Viewer", "app", "clerk", "guest", "postgres", "reader", "web"}) {
			t.Errorf("the dump knows %q (%v)", c.Known, err)
		}
		if !slices.Equal(c.Again, again) || !slices.Equal(c.Remade, remade) {
			t.Errorf("newer %t: made again are %v and %q, want %v and %q", newer, c.Again, c.Remade, again, remade)
		}
	}
}

// Whoever could create in the database that was dumped may in a new one, as an
// owner who works with the tables of another, but he loads nothing: its owner
// gives that right to whom he likes. The other ones who could open it are
// guests: with a right of their own, or everybody whom the dump names when it
// was open to all.
func TestChooseWhoMayOpen(t *testing.T) {
	const closed = "REVOKE CONNECT,TEMPORARY ON DATABASE shop FROM PUBLIC;\n"
	const later = "ALTER DEFAULT PRIVILEGES FOR ROLE worker IN SCHEMA public GRANT SELECT ON TABLES TO app;"
	const repeats = `ALTER DEFAULT PRIVILEGES FOR ROLE "worker" IN SCHEMA "public" GRANT SELECT ON TABLES TO "app"`
	lines := []string{"DATABASE - shop app", "ACL - DATABASE shop app", "TABLE public a app", "ACL public TABLE a app", "DEFAULT ACL public DEFAULT PRIVILEGES FOR TABLES worker"}
	for _, tt := range []struct {
		name, rights          string
		inPlace, superuser    bool
		makers, later, guests []string
		left                  int
	}{
		{"closed to others", closed + `GRANT ALL ON DATABASE shop TO worker; GRANT CONNECT ON DATABASE shop TO reader; GRANT CONNECT ON DATABASE shop TO "The ON Viewer" WITH GRANT OPTION;
GRANT CREATE,CONNECT ON DATABASE shop TO dba; GRANT SELECT ON TABLE public.a TO clerk; GRANT CONNECT ON DATABASE shop TO gone;` + later, false, false,
			[]string{"dba", "worker"}, []string{repeats}, []string{"The ON Viewer", "reader"}, 0},
		{"open to everybody", `GRANT SELECT ON TABLE public.a TO clerk; GRANT SELECT ON TABLE public.a TO pg_monitor; GRANT SELECT ON TABLE public.a TO PUBLIC; GRANT CREATE ON DATABASE shop TO worker;`,
			false, false, []string{"worker"}, nil, []string{"clerk"}, 0},
		{"open, but for temporary tables", "REVOKE TEMPORARY ON DATABASE shop FROM PUBLIC; GRANT SELECT ON TABLE public.a TO clerk;" + later, false, false, nil, nil, []string{"clerk", "worker"}, 1},
		{"open again", closed + `GRANT CONNECT ON DATABASE shop TO PUBLIC; GRANT CONNECT ON DATABASE shop TO "PUBLIC"; GRANT SELECT ON TABLE public.a TO clerk;`, false, false,
			nil, nil, []string{"clerk", "worker"}, 1},
		{"in place", closed + "GRANT ALL ON DATABASE shop TO worker; GRANT CONNECT ON DATABASE shop TO reader; GRANT CONNECT ON DATABASE shop TO boss;" + later, true, false,
			[]string{"worker"}, []string{repeats}, []string{"worker"}, 1},
		{"as the superuser", closed + "GRANT ALL ON DATABASE shop TO worker; GRANT CONNECT ON DATABASE shop TO reader;" + later, false, true, []string{"worker"}, nil, []string{"reader"}, 0},
	} {
		f := shopFacts()
		f.Users = append(ordinaryUsers("app", "web", "reader", "worker", "clerk", "The ON Viewer"), LoadUser{Name: "dba"}, LoadUser{Name: "boss", Opens: true})
		if !tt.inPlace {
			f.Owner, f.Owners = "", nil
		}
		for i, u := range f.Users {
			f.Users[i].Opens = u.Opens || tt.inPlace && (u.Name == "app" || u.Name == "reader")
		}
		c, err := ChooseLoad(listOf(lines...), []byte(tt.rights), f, tt.inPlace, tt.superuser)
		if err != nil || !slices.Equal(c.Users, []string{"app"}) || !slices.Equal(c.Makers, tt.makers) || !slices.Equal(c.Later, tt.later) || !slices.Equal(c.Guests, tt.guests) || c.Left != tt.left {
			t.Errorf("%s: %q load, %q may create and give %q, the guests are %q, and %d are left out (%v); want app, %q, %q, %q and %d",
				tt.name, c.Users, c.Makers, c.Later, c.Guests, c.Left, err, tt.makers, tt.later, tt.guests, tt.left)
		}
		if loaded := slices.Contains(c.IDs, 5); loaded != tt.superuser {
			t.Errorf("%s: the rights that worker gives on later tables are loaded with the dump: %t", tt.name, loaded)
		}
	}
}

// The superuser runs what a dump says about later rights, so nothing gets into
// that but the names and keywords of such a statement.
func TestLaterRights(t *testing.T) {
	users := map[string]bool{"app": true, "worker": true, `W "x"; DROP`: true, "public": true}
	const about = "ALTER DEFAULT PRIVILEGES FOR ROLE worker "
	for text, want := range map[string][]string{
		about + "GRANT SELECT,INSERT ON TABLES TO app WITH GRANT OPTION;":        {`ALTER DEFAULT PRIVILEGES FOR ROLE "worker" GRANT SELECT , INSERT ON TABLES TO "app" WITH GRANT OPTION`},
		about + "IN SCHEMA public REVOKE ALL ON SEQUENCES FROM PUBLIC;":          {`ALTER DEFAULT PRIVILEGES FOR ROLE "worker" IN SCHEMA "public" REVOKE ALL ON SEQUENCES FROM PUBLIC`},
		about + `IN SCHEMA public GRANT ALL ON TABLES TO "public";`:              {`ALTER DEFAULT PRIVILEGES FOR ROLE "worker" IN SCHEMA "public" GRANT ALL ON TABLES TO "public"`},
		about + `IN SCHEMA public GRANT ALL ON TABLES TO "W ""x""; DROP";`:       {`ALTER DEFAULT PRIVILEGES FOR ROLE "worker" IN SCHEMA "public" GRANT ALL ON TABLES TO "W ""x""; DROP"`},
		about + "IN SCHEMA public GRANT ALL ON \\! TO app;":                      {`ALTER DEFAULT PRIVILEGES FOR ROLE "worker" IN SCHEMA "public" GRANT ALL ON "\!" TO "app"`},
		about + "IN SCHEMA other GRANT ALL ON TABLES TO app;":                    nil,
		about + "IN SCHEMA public GRANT ALL ON TABLES TO gone;":                  nil,
		"ALTER DEFAULT PRIVILEGES FOR ROLE app GRANT ALL ON TABLES TO worker;":   nil,
		"ALTER ROLE worker SUPERUSER; SELECT a, b, c, d, e, f FROM app TO app; ": nil,
		about + ";": nil,
	} {
		if got := laterRights([]byte(text), []string{"worker"}, users); !slices.Equal(got, want) {
			t.Errorf("%s becomes %q, want %q", text, got, want)
		}
	}
}

func TestChooseNothing(t *testing.T) {
	fresh := []string{"DATABASE - shop postgres", "ACL - DATABASE shop postgres", "ACL - SCHEMA public pg_database_owner",
		"DEFAULT ACL public DEFAULT x postgres", "DEFAULT ACL public DEFAULT x app", "SCHEMA - public app", "ACL - LANGUAGE sql app"}
	f := shopFacts()
	f.Owner, f.Owners = "postgres", nil
	for _, inPlace := range []bool{true, false} {
		for _, superuser := range []bool{true, false} {
			if c := choose(t, f, inPlace, superuser, fresh...); !c.Nothing || len(c.NeedSuperuser) != 0 {
				t.Errorf("in place %t, superuser %t: %+v, want a dump that holds nothing and needs no rights", inPlace, superuser, c)
			}
			if c := choose(t, shopFacts(), inPlace, superuser, append(fresh, "TABLE public a app")...); c.Nothing {
				t.Errorf("in place %t, superuser %t: a dump with a table holds nothing", inPlace, superuser)
			}
		}
	}
	if c := choose(t, f, true, false, "TABLE public a postgres"); c.Nothing || len(c.NeedSuperuser) == 0 {
		t.Errorf("a table of the superuser alone gives %+v, want the need for superuser rights", c)
	}
}

// What the database has now can be such that no statement of pg_restore
// replaces it.
func TestChooseWhatHasToBeDoneFirst(t *testing.T) {
	f := shopFacts()
	f.Schemas = append(f.Schemas, LoadSchema{"My Schema", "app"})
	f.Attached = map[string]string{"public jobs_1_i": "public new_1_i", "public new_1_i": "public new_i", "public jobs_2_i": "public new_i",
		"public jobs jobs_pkey": "public new new_pkey", "public jobs jobs_f": "public new new_f"}
	f.Relations = map[string]LoadRelation{
		"public jobs":     {Kind: "r", Columns: []string{"id", "title"}},
		"public renamed":  {Kind: "r", Columns: []string{"job_id"}},
		"public identity": {Kind: "p", Columns: []string{"id", "a"}, Fixed: []string{"id"}},
		"public was_view": {Kind: "r", Columns: []string{"id"}},
		"public was_mv":   {Kind: "v", Columns: []string{"id integer"}},
		"public filled":   {Kind: "m", Columns: []string{"id"}},
		"public far":      {Kind: "f", Columns: []string{"id"}},
		"public grouped":  {Kind: "v", Columns: []string{"id integer"}},
		"My Schema t":     {Kind: "r", Columns: []string{"a"}},
		"My Schema t 1":   {Kind: "r", Columns: []string{"b\nc"}},
	}
	for name, tt := range map[string]struct {
		lines []string
		first []string
		names []int
	}{
		"a default that can be dropped":       {lines: []string{"TABLE public jobs app", "DEFAULT public jobs id app"}},
		"of a table that is gone":             {lines: []string{"TABLE public gone app", "DEFAULT public gone id app"}},
		"of a column of two words":            {lines: []string{"TABLE My Schema t 1 app", "DEFAULT My Schema t 1 b c app"}},
		"of a column of a view":               {lines: []string{"DEFAULT public grouped id app"}},
		"of a column that a view has lost":    {lines: []string{"DEFAULT public grouped i app"}, first: []string{"give view public.grouped its column i back"}},
		"of a column that is gone":            {lines: []string{"DEFAULT public renamed id app"}, first: []string{"give table public.renamed its column id back"}},
		"of a column that is an identity now": {lines: []string{"DEFAULT public identity id app"}, first: []string{"make column id of table public.identity a plain one again, which is an identity or a generated column now"}},
		"a table in place of a view":          {lines: []string{"VIEW public was_view app"}, first: []string{"rename or drop table public.was_view, which the dump holds as a view"}},
		"a view in place of a materialized one": {lines: []string{"MATERIALIZED VIEW public was_mv app"},
			first: []string{"rename or drop view public.was_mv, which the dump holds as a materialized view"}},
		"a foreign table in place of a table": {lines: []string{"TABLE public far app"}, first: []string{"rename or drop foreign table public.far, which the dump holds as a table"}},
		"the same kinds":                      {lines: []string{"TABLE public identity app", "FOREIGN TABLE public far app", "MATERIALIZED VIEW public filled app", "VIEW public was_mv app"}},
		// The columns of a view that stays are in the text of its statement.
		"a view grouped by a key":               {lines: []string{"VIEW public grouped app", "RULE public grouped _RETURN app"}, names: []int{1}},
		"a rule of another name":                {lines: []string{"VIEW public grouped app", "RULE public grouped other app"}},
		"a grouped view that is gone":           {lines: []string{"VIEW public gone app", "RULE public gone _RETURN app"}},
		"with its schema":                       {lines: []string{"SCHEMA - sales app", "VIEW sales v app", "VIEW sales w app", "RULE sales v _RETURN app", "RULE sales w _RETURN app"}, first: []string{"create schema sales, owned by app"}},
		"in a schema that stays":                {lines: []string{"SCHEMA - My Schema app", "VIEW My Schema v app", "RULE My Schema v _RETURN app"}},
		"another view in a schema that is gone": {lines: []string{"SCHEMA - sales app", "VIEW sales v app"}},
		// What they are attached to is not in the dump, by which it would go.
		"indexes that belong to a new one now": {lines: []string{"INDEX public jobs_1_i app", "INDEX public jobs_2_i app"}, first: []string{"drop index public.new_i, which has taken in one that the dump replaces"}},
		"keys that belong to new ones now": {lines: []string{"CONSTRAINT public jobs jobs_pkey app", "FK CONSTRAINT public jobs jobs_f app"},
			first: []string{"drop constraint public.new new_f, which has taken in one that the dump replaces", "drop constraint public.new new_pkey, which has taken in one that the dump replaces"}},
		"indexes that belong to an old one now": {lines: []string{"INDEX public new_i app", "INDEX public jobs_1_i app"}},
	} {
		t.Run(name, func(t *testing.T) {
			for _, superuser := range []bool{false, true} {
				if c := choose(t, f, true, superuser, append(tt.lines, "TABLE public other app")...); !slices.Equal(c.First, tt.first) || !slices.Equal(c.NameIDs, tt.names) {
					t.Errorf("superuser %t: first %q, and the text of %v is read; want %q and %v", superuser, c.First, c.NameIDs, tt.first, tt.names)
				}
				if c := choose(t, f, false, superuser, tt.lines...); len(c.First)+len(c.NameIDs) != 0 {
					t.Errorf("superuser %t: a new database needs %q first and the text of %v", superuser, c.First, c.NameIDs)
				}
			}
		})
	}

	t.Run("the columns of a view", func(t *testing.T) {
		const text = "CREATE VIEW public.grouped AS\nSELECT\n    NULL::integer AS id,\n    NULL::character varying(20) COLLATE pg_catalog.\"C\" AS \"the name\",\n    NULL::numeric(10,2) AS sum;\n\n\nALTER VIEW public.grouped OWNER TO app;\n"
		full := []string{"id integer", "the name character varying(20)", "sum numeric(10,2)"}
		for name, tt := range map[string]struct {
			now    []string
			change bool
		}{
			"the same": {full, false}, "fewer": {full[:2], false}, "none": {nil, false}, "more": {append(slices.Clone(full), "at date"), true}, "another name": {[]string{"no integer"}, true},
			"another type": {[]string{"id bigint"}, true}, "another length": {[]string{full[0], "the name character varying(30)"}, true}, "another order": {[]string{full[1], full[0]}, true},
		} {
			f.Relations["public grouped"] = LoadRelation{Kind: "v", Columns: tt.now}
			c := choose(t, f, true, false, "VIEW public grouped app", "RULE public grouped _RETURN app")
			c.ReadNames([]byte(text), f, false)
			var want []string
			if tt.change {
				want = []string{"drop view public.grouped, whose columns have changed"}
			}
			if !slices.Equal(c.First, want) || len(c.Missing)+len(c.Loaders) != 0 {
				t.Errorf("%s: first %q, want %q", name, c.First, want)
			}
		}
	})

	t.Run("the limit of connections", func(t *testing.T) {
		f := shopFacts()
		f.Full = true
		want := []string{"raise the connection limit of the database, which lets in nobody else"}
		if c := choose(t, f, true, false, "TABLE public a app"); !slices.Equal(c.First, want) {
			t.Errorf("first %q, want %q", c.First, want)
		}
		// It does not hold the superuser, and a new database has none.
		for _, inPlace := range []bool{true, false} {
			if c := choose(t, f, inPlace, inPlace, "TABLE public a app"); len(c.First) != 0 {
				t.Errorf("in place %t, superuser %t: first %q, want nothing", inPlace, inPlace, c.First)
			}
		}
	})
}

// A dump that was taken while a loader of an earlier restore was still there
// names it. That one is nobody the instance has to have.
func TestChooseLoadersOfTheDump(t *testing.T) {
	const other = "darkpanel-restore-01KD4Z0000000000000000000B"
	lines := []string{
		"DATABASE - shop app",
		"DEFAULT ACL - DEFAULT PRIVILEGES FOR SCHEMAS " + testLoader, // its own rights, which nobody needs again
		"ACL - SCHEMA public pg_database_owner",
		"TABLE public a app",
		"TABLE public b " + other, // what it could not hand over
		"ACL public TABLE b " + other,
	}
	text := []byte("GRANT ALL ON SCHEMA public TO \"" + testLoader + "-owners\";\nGRANT SELECT ON TABLE public.b TO web;\n")
	for _, inPlace := range []bool{true, false} {
		for _, superuser := range []bool{true, false} {
			c := choose(t, shopFacts(), inPlace, superuser, lines...)
			c.ReadNames(text, shopFacts(), superuser)
			if !slices.Equal(c.Loaders, []string{testLoader, other}) || !slices.Equal(c.IDs, []int{3, 4, 5, 6}) || !slices.Equal(c.Users, []string{"app"}) ||
				len(c.Missing)+len(c.NeedSuperuser)+c.Left != 0 {
				t.Errorf("in place %t, superuser %t: %+v, want both loaders named, and all but the first one's rights loaded by app", inPlace, superuser, c)
			}
		}
	}
	f := shopFacts()
	f.Owners = append(f.Owners, testLoader, other+"-owners")
	if c := choose(t, f, true, false, "TABLE public a app"); !slices.Equal(c.Loaders, []string{testLoader, other}) || !slices.Equal(c.Users, []string{"app"}) {
		t.Errorf("with objects of two loaders in the database the choice is %+v, want them named and no user", c)
	}
	if c := choose(t, f, false, false, "TABLE public a app"); len(c.Loaders) != 0 {
		t.Errorf("a new database needs the loaders %q", c.Loaders)
	}
	// Somebody else's names are missing like any other.
	c := choose(t, shopFacts(), true, false, "TABLE public a darkpanel-restore-me", "TABLE public b "+strings.ToLower(testLoader))
	if len(c.Loaders) != 0 || len(c.Missing) != 2 {
		t.Errorf("the choice is %+v, want two missing users and no loader", c)
	}
}

// A user of the instance that has the name of a loader is none: a restore
// that took it for one would have its rights.
func TestChooseUserNamedLikeALoader(t *testing.T) {
	for _, name := range []string{testLoader, testLoader + "-owners"} {
		for _, plain := range []bool{true, false} {
			f := shopFacts()
			f.Users, f.Owners = append(f.Users, LoadUser{Name: name, Plain: plain}), append(f.Owners, name)
			c := choose(t, f, true, false, "TABLE public a app", "TABLE public b "+name)
			c.ReadNames([]byte("GRANT SELECT ON TABLE public.a TO \""+name+"\";\n"), f, false)
			users, need := []string{"app", name}, []string(nil)
			if !plain {
				users, need = users[:1], []string{"TABLE public.b: belongs to " + name}
			}
			if len(c.Loaders)+len(c.Missing) != 0 || !slices.Equal(c.Users, users) || !slices.Equal(c.NeedSuperuser, need) {
				t.Errorf("with the user %s, ordinary %t, the choice is %+v, want no loader, the users %q and to need the superuser for %q", name, plain, c, users, need)
			}
		}
	}
}

func TestChooseUsersWhoInheritNothing(t *testing.T) {
	f := shopFacts()
	f.NoInherit = []string{"reader", "web"}
	if c := choose(t, f, true, false, "TABLE public a app", "TABLE public b web"); !slices.Equal(c.NoInherit, []string{"web"}) {
		t.Errorf("%q inherit nothing, want web, who owns something", c.NoInherit)
	}
}

// What a dump holds costs the agent no more than it is long, though a policy
// lists a million values, or a forged list has a line without an end.
func TestReadersCostLittle(t *testing.T) {
	cost := func(what string, limit uint64, read func()) {
		t.Helper()
		done := make(chan uint64, 1)
		go func() {
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			read()
			runtime.ReadMemStats(&after)
			done <- after.TotalAlloc - before.TotalAlloc
		}()
		select {
		case took := <-done:
			if took > limit {
				t.Errorf("%s takes %d MiB of memory, want at most %d", what, took>>20, limit>>20)
			}
		case <-time.After(30 * time.Second):
			t.Fatalf("%s takes longer than 30 seconds", what)
		}
	}
	var numbers strings.Builder
	for i := range 700_000 {
		fmt.Fprintf(&numbers, "%d, ", i)
	}
	policy := []byte("CREATE POLICY p ON public.t TO web, app USING ((id = ANY (ARRAY[" + numbers.String() + "1])));\nGRANT SELECT ON TABLE public.t TO reader;\n")
	cost("a policy with 700,000 numbers", 16<<20, func() {
		if n := scanNames(policy); !slices.Equal(n.users, []string{"web", "app", "reader"}) {
			t.Errorf("the policy names %q, want web, app and then reader", n.users)
		}
	})
	words := []byte(strings.Repeat("a ", MaxDumpText/2-10) + "TO x;\nGRANT a TO y;\n")
	cost("a statement of four million words", 32<<20, func() {
		if n := scanNames(words); !slices.Equal(n.users, []string{"y"}) {
			t.Errorf("the statements name %q, want y", n.users)
		}
	})
	f := shopFacts()
	f.Relations = map[string]LoadRelation{}
	var lines []string
	for i := range 20 {
		name := fmt.Sprintf("public p%d", i)
		f.Users = append(f.Users, LoadUser{Name: name, Plain: true})
		f.Relations[name] = LoadRelation{Kind: "r"}
		lines = append(lines, fmt.Sprintf("SCHEMA - s%d app", i))
	}
	spaces := strings.Repeat(" ", MaxDumpText/4-1000)
	list := listOf(append(lines, "CONSTRAINT public a"+spaces+"app", "DEFAULT public a"+spaces+"app", "VIEW public"+spaces+"app", "RULE public"+spaces+"_RETURN app")...)
	cost("a list with four lines of 2 MiB", 128<<20, func() {
		if _, err := ChooseLoad(list, nil, f, true, false); err != nil {
			t.Error(err)
		}
	})
	// The names of two indexes that differ in a line break make a circle.
	f.Attached = map[string]string{"public a b": "public c", "public c": "public a\nb"}
	lines = nil
	for i := range 100_000 {
		f.Attached[fmt.Sprintf("public i%d", i)] = "public c"
		lines = append(lines, fmt.Sprintf("INDEX public i%d app", i))
	}
	list = listOf(lines...)
	cost("a list of 100,000 indexes in a circle", 256<<20, func() {
		if _, err := ChooseLoad(list, nil, f, true, false); err != nil {
			t.Error(err)
		}
	})
}

func TestChooseLocks(t *testing.T) {
	for line, want := range map[string]int64{
		"TABLE public a app": 12, "MATERIALIZED VIEW public a app": 12, "FOREIGN TABLE public a app": 12, "SEQUENCE public a app": 7, "VIEW public a app": 7,
		"FK CONSTRAINT public a b app": 7, "CONSTRAINT public a b app": 5, "EXTENSION - hstore ": 200, "BLOB - 5 app": 1, "BLOB METADATA - 5 app": 1,
		"BLOB METADATA - 5..14 app": 10, "BLOB METADATA - 5..90000 app": 1000, "BLOB METADATA - 9..5 app": 1, "BLOB METADATA - x..y app": 1,
		"INDEX public a app": 3, "FUNCTION public f() app": 3, "CHECK CONSTRAINT public a b app": 3, "TRIGGER public a t app": 3, "NEW KIND public x app": 3,
		"ACL public TABLE a app": 0, "BLOBS - BLOBS ": 0, "COMMENT public TABLE a app": 0, "DEFAULT public a b app": 0, "DEFAULT ACL - x app": 0,
		"EXTENDED STATISTICS DATA public a app": 0, "INDEX ATTACH public a app": 0, "PUBLICATION TABLE public p a app": 0, "ROW SECURITY public a app": 0,
		"SECURITY LABEL public TABLE a app": 0, "SEQUENCE OWNED BY public a app": 0, "SEQUENCE SET public a app": 0, "STATISTICS DATA public a app": 0,
		"TABLE ATTACH public a app": 0, "TABLE DATA public a app": 0, "MATERIALIZED VIEW DATA public a app": 0,
	} {
		if c := choose(t, shopFacts(), true, true, line); c.Locks != want {
			t.Errorf("%s counts %d locks, want %d", line, c.Locks, want)
		}
		if c := choose(t, shopFacts(), false, true, line); c.Locks != 0 {
			t.Errorf("%s counts %d locks in a new database, where each statement stands alone", line, c.Locks)
		}
	}
	var many []string
	for i := range 20_000 {
		many = append(many, fmt.Sprintf("TABLE public t%d app", i))
	}
	if c := choose(t, shopFacts(), true, false, many...); c.Locks != 240_000 || len(c.IDs) != 20_000 || c.Nothing || len(c.NeedSuperuser)+len(c.Missing)+len(c.Absent) != 0 {
		t.Errorf("20,000 tables count %d locks, want 240,000 and nothing refused", c.Locks)
	}
}

func TestScanNames(t *testing.T) {
	// As pg_restore prints rights, policies and user mappings, comments and
	// the lines for psql included.
	const text = `--
-- PostgreSQL database dump
--

\restrict 4vAMHhWLosySiXkRejfWNzkhg7sBelPXXN0RUfZUhiYHGHeMaOKcPOhVLtIP8DE

SET statement_timeout = 0;
SELECT pg_catalog.set_config('search_path', '', false);

--
-- Name: it's "a;b" TO x; Type: ACL; Schema: public; Owner: app
--

GRANT SELECT("a b"),UPDATE(n) ON TABLE public."it's ""a;b"" TO x" TO plain;
REVOKE ALL ON FUNCTION public.f(a integer, b text) FROM PUBLIC;
GRANT ALL ON FUNCTION public.f(a integer, b text) TO pg_monitor;
REVOKE GRANT OPTION FOR ALL ON TABLE public.t FROM revoked;
GRANT SELECT ON TABLE public.t TO "semi;colon" WITH GRANT OPTION;
SET SESSION AUTHORIZATION "semi;colon";
GRANT SELECT ON TABLE public.t TO "line
break";
RESET SESSION AUTHORIZATION;
GRANT SELECT ON TABLE public.t TO "PUBLIC";
GRANT SELECT ON TABLE public.t TO "TO";
GRANT SELECT ON TABLE public.t TO "dash--ed ""quoted""";
CREATE USER MAPPING FOR mapped SERVER far OPTIONS (
    password 'a;b''c -- " TO nobody;',
    "user" 'u'
);
CREATE USER MAPPING FOR public SERVER far;
CREATE POLICY "TO" ON public.t AS RESTRICTIVE FOR SELECT TO "FROM", second USING (((a > 1) AND (b <> ' TO x;'::text))) WITH CHECK ((true));
CREATE POLICY p ON public."TO" TO checked WITH CHECK (true);
CREATE POLICY everybody ON public.t USING ((c = ANY (ARRAY['x TO y'::text])));
CREATE POLICY anybody ON public.t USING ((a SIMILAR TO b));
ALTER TABLE public.t ENABLE ROW LEVEL SECURITY;
ALTER DEFAULT PRIVILEGES FOR ROLE app IN SCHEMA public REVOKE ALL ON FUNCTIONS FROM PUBLIC;
ALTER DEFAULT PRIVILEGES FOR ROLE app GRANT SELECT ON TABLES TO defaults;
CREATE VIEW public.plain AS
SELECT
    NULL::integer AS id,
    NULL::numeric(10,2) AS "AS",
    NULL::timestamp(3) without time zone AS at,
    NULL::text[] COLLATE pg_catalog."C" AS "a, b",
    NULL::public."My, Type" AS "NULL::text";
CREATE VIEW "My Schema"."The View" AS
SELECT
    NULL::"My Schema".mood AS m;
ALTER VIEW public.plain OWNER TO app;

\unrestrict 4vAMHhWLosySiXkRejfWNzkhg7sBelPXXN0RUfZUhiYHGHeMaOKcPOhVLtIP8DE
`
	n := scanNames([]byte(text))
	want := []string{"plain", "pg_monitor", "revoked", "semi;colon", "line\nbreak", "PUBLIC", "TO", `dash--ed "quoted"`, "mapped", "FROM", "second", "checked", "defaults"}
	if !slices.Equal(n.users, want) || !slices.Equal(n.grantors, []string{"semi;colon"}) {
		t.Errorf("the text names %q with the grantors %q\nwant %q and semi;colon", n.users, n.grantors, want)
	}
	wantViews := map[string][]string{
		"public plain":       {"id integer", "AS numeric ( 10 , 2 )", "at timestamp ( 3 ) without time zone", "a, b text[]", "NULL::text public. My, Type"},
		"My Schema The View": {"m  My Schema .mood"},
	}
	if !maps.EqualFunc(n.views, wantViews, slices.Equal[[]string]) {
		t.Errorf("the text holds the views\n%q\nwant\n%q", n.views, wantViews)
	}
	// What ends in the middle of something is no statement.
	for _, cut := range []string{"", ";", "GRANT", "GRANT;", "TO x;", "GRANT x TO y", `GRANT x TO "y`, "GRANT x TO 'y", "GRANT x TO -- y;", "\\GRANT x TO y;", "GRANT x TO 'y';",
		"CREATE POLICY;", "CREATE USER MAPPING FOR;", "CREATE VIEW v AS SELECT NULL::int AS a", "GRANT x TO (y);", "GRANT x TO y)"} {
		if n := scanNames([]byte(cut)); len(n.users)+len(n.grantors)+len(n.views) != 0 {
			t.Errorf("%q reads as %+v, want nothing", cut, n)
		}
	}
	for _, odd := range []string{"\\restrict a\nGRANT x TO y;", "GRANT x) TO y;", "GRANT ((a b c d e f g h i j k) TO z;GRANT a TO y;"} {
		if n := scanNames([]byte(odd)); !slices.Equal(n.users, []string{"y"}) {
			t.Errorf("%q names %q, want y", odd, n.users)
		}
	}
}

func TestLoadChoiceHoldsNoText(t *testing.T) {
	c := choose(t, shopFacts(), true, false, "TABLE public a app")
	before := c
	c.ReadNames([]byte("CREATE USER MAPPING FOR app SERVER far OPTIONS (password 'hunter2');\n"), shopFacts(), false)
	if !reflect.DeepEqual(c, before) || strings.Contains(fmt.Sprintf("%+v", c), "hunter2") {
		t.Errorf("the choice changed to %+v by the mapping of a user the instance has", c)
	}
}
