package databases

import (
	"slices"
	"strings"
	"testing"
)

// FuzzDumpList feeds a list and a user's name to the choice: it never panics,
// and every id it hands on is the id of a line of the list, once.
func FuzzDumpList(f *testing.F) {
	// The lists are long, and the fuzzer would spend its time on making them
	// shorter: a few lines of different kinds do.
	for _, major := range []string{"15", "19"} {
		entries, err := parseDumpList(recordedList(f, major), ordinaryUsers("zoo_app", "web", "zoo_reader"))
		if err != nil {
			f.Fatal(err)
		}
		var lines []string
		seen := map[string]bool{}
		for _, e := range entries {
			if !seen[e.kind.name] {
				seen[e.kind.name] = true
				lines = append(lines, e.kind.name+" "+e.path()+" "+e.owner)
			}
		}
		for some := range slices.Chunk(lines, 8) {
			f.Add(listOf(some...), "zoo_app", true, false)
		}
	}
	for _, line := range []string{"TABLE public a old web", "TABLE public a ", "TABLE  a app", "NEW KIND - x app", "ACL - SCHEMA \"\" app", "ACL - SCHEMA \" app",
		"CONSTRAINT public t t_pkey app\n2; 2606 5 CONSTRAINT public b b_pkey app", "BLOB METADATA - 9223372036854775807..9223372036854775807 app",
		"MATERIALIZED VIEW DATA public v app\n1; 0 0 TABLE public a app", "VIEW public a app\n2; 2618 5 RULE public a _RETURN app\n3; 2604 5 DEFAULT public b id app",
		"DEFAULT ACL - x " + testLoader + "\n2; 1259 5 TABLE public a " + testLoader + "-owners"} {
		f.Add(listOf(line), "old web", true, true)
		f.Add(listOf(line), "app", false, false)
	}
	f.Fuzz(func(t *testing.T, list []byte, user string, inPlace, superuser bool) {
		facts := shopFacts()
		facts.Users = append(facts.Users, LoadUser{Name: user, Plain: true})
		facts.Owners = append(facts.Owners, user)
		facts.Partitions = map[string][]string{"public a": {"public b", "public a"}, "public b": {"public a", user}}
		facts.Attached = map[string]string{"public b b_pkey": "public t t_pkey", "public t t_pkey": "public b b_pkey", user: "public a"}
		facts.Relations = map[string]LoadRelation{"public a": {Kind: "v", Columns: []string{"id integer"}}, "public b": {Kind: "r", Columns: []string{user}}, user: {Kind: "p"}}
		c, err := ChooseLoad(list, nil, facts, inPlace, superuser)
		if err != nil {
			return
		}
		ids, _ := entryLines(t, list)
		handed := slices.Sorted(slices.Values(slices.Concat(c.IDs, c.ViewIDs)))
		if len(slices.Compact(slices.Clone(handed))) != len(handed) {
			t.Errorf("an id of %q is handed on twice: %v", list, handed)
		}
		for _, id := range handed {
			if !slices.Contains(ids, id) {
				t.Errorf("the id %d is not in the list %q", id, list)
			}
		}
		for _, id := range c.NameIDs {
			if !slices.Contains(c.IDs, id) {
				t.Errorf("the id %d of an entry that names users is not among those to load: %v", id, c.IDs)
			}
		}
	})
}

// FuzzDumpNames writes a name into statements as pg_dump does and feeds
// them, and the bare text, to the scanner: it never panics, and the quoted
// name stays one name whatever it holds.
func FuzzDumpNames(f *testing.F) {
	for _, name := range []string{"app", "semi;colon", "-- TO x;", "line\nbreak", "TO", `quo"te`, `""`, "it's", "\\restrict x", "GRANT x TO y;", "WITH GRANT OPTION", "("} {
		f.Add(name)
	}
	f.Fuzz(func(t *testing.T, name string) {
		scanNames([]byte(name))
		quoted := `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
		text := "--\n-- Name: TABLE x; Type: ACL; Schema: public; Owner: app\n--\n\n" +
			"GRANT SELECT(" + quoted + ") ON TABLE public." + quoted + " TO " + quoted + ";\n" +
			"GRANT ALL ON TABLE public.x TO " + quoted + " WITH GRANT OPTION;\n" +
			"SET SESSION AUTHORIZATION " + quoted + ";\nREVOKE ALL ON TABLE public.x FROM " + quoted + ";\nRESET SESSION AUTHORIZATION;\n" +
			"CREATE POLICY " + quoted + " ON public." + quoted + " FOR SELECT TO " + quoted + ", other USING ((" + quoted + " = 'a;b'::text));\n" +
			"CREATE USER MAPPING FOR " + quoted + " SERVER far OPTIONS (\n    password 'a''b; TO c'\n);\n" +
			"ALTER DEFAULT PRIVILEGES FOR ROLE " + quoted + " GRANT SELECT ON TABLES TO " + quoted + ";\n" +
			"CREATE VIEW " + quoted + "." + quoted + " AS\nSELECT\n    NULL::numeric(10,2) AS " + quoted + ",\n    NULL::public." + quoted + " AS b;\n"
		n := scanNames([]byte(text))
		if want := []string{name, name, name, name, "other", name, name}; !slices.Equal(n.users, want) || !slices.Equal(n.grantors, []string{name}) {
			t.Errorf("the statements about %q name %q with the grantors %q", name, n.users, n.grantors)
		}
		if want := []string{name + " numeric ( 10 , 2 )", "b public. " + name}; len(n.views) != 1 || !slices.Equal(n.views[name+" "+name], want) {
			t.Errorf("the view %q reads as %q, want the columns %q", name, n.views, want)
		}
	})
}
