package databases

import (
	"bytes"
	"errors"
	"iter"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/darkraise/darkpanel/internal/lazyregexp"
)

// MaxDumpText is the longest list of a dump, and the longest text of its
// rights and policies, that a restore reads.
const MaxDumpText = 8 << 20

// The errors of ChooseLoad.
var (
	errDumpListLong      = errors.New("the list of this dump is longer than Darkpanel reads")
	errDumpListUnread    = errors.New("the list of this dump cannot be read")
	errDumpListAmbiguous = errors.New("the list of this dump names an owner that two users fit")
)

// publicSchema is the schema every database has, unless somebody dropped it.
const publicSchema = "public"

// dumpKind is a kind of entry in a dump's list: about how many locks the
// transaction that replaces one takes, and whether only the superuser can
// create one.
type dumpKind struct {
	name  string
	locks int64
	super bool
}

// otherLocks is the count of the kinds that were not measured on their own.
const otherLocks = 3

// dumpKinds are the kinds that pg_dump of PostgreSQL 15 to 19 writes, each
// before those its own name begins with. BLOB METADATA stands for as many
// large objects as its name says.
var dumpKinds = []dumpKind{
	{"ACCESS METHOD", otherLocks, true},
	{"ACL", 0, false},
	{"AGGREGATE", otherLocks, false},
	{"BLOB METADATA", 0, false},
	{"BLOBS", 0, false},
	{"BLOB", 1, false},
	{"CAST", otherLocks, false},
	{"CHECK CONSTRAINT", otherLocks, false},
	{"COLLATION", otherLocks, false},
	{"COMMENT", 0, false},
	{"CONSTRAINT", 5, false},
	{"CONVERSION", otherLocks, false},
	{"DATABASE PROPERTIES", 0, false},
	{"DATABASE", 0, false},
	{"DEFAULT ACL", 0, false},
	{"DEFAULT", 0, false},
	{"DOMAIN", otherLocks, false},
	{"EVENT TRIGGER", otherLocks, true},
	{"EXTENDED STATISTICS DATA", 0, false},
	{"EXTENSION", 200, false},
	{"FK CONSTRAINT", 7, false},
	{"FOREIGN DATA WRAPPER", otherLocks, true},
	{"FOREIGN TABLE", 12, false},
	{"FUNCTION", otherLocks, false},
	{"INDEX ATTACH", 0, false},
	{"INDEX", otherLocks, false},
	{"MATERIALIZED VIEW DATA", 0, false},
	{"MATERIALIZED VIEW", 12, false},
	{"OPERATOR CLASS", otherLocks, true},
	{"OPERATOR FAMILY", otherLocks, true},
	{"OPERATOR", otherLocks, false},
	{"POLICY", otherLocks, false},
	{"PROCEDURAL LANGUAGE", otherLocks, true},
	{"PROCEDURE", otherLocks, false},
	{"PUBLICATION TABLES IN SCHEMA", otherLocks, true},
	{"PUBLICATION TABLE", 0, false},
	{"PUBLICATION", otherLocks, false},
	{"ROW SECURITY", 0, false},
	{"RULE", otherLocks, false},
	{"SCHEMA", otherLocks, false},
	{"SECURITY LABEL", 0, false},
	{"SEQUENCE OWNED BY", 0, false},
	{"SEQUENCE SET", 0, false},
	{"SEQUENCE", 7, false},
	{"SERVER", otherLocks, false},
	{"SHELL TYPE", otherLocks, true},
	{"STATISTICS DATA", 0, false},
	{"STATISTICS", otherLocks, false},
	{"SUBSCRIPTION TABLE", otherLocks, true},
	{"SUBSCRIPTION", otherLocks, true},
	{"TABLE ATTACH", 0, false},
	{"TABLE DATA", 0, false},
	{"TABLE", 12, false},
	{"TEXT SEARCH CONFIGURATION", otherLocks, false},
	{"TEXT SEARCH DICTIONARY", otherLocks, false},
	{"TEXT SEARCH PARSER", otherLocks, true},
	{"TEXT SEARCH TEMPLATE", otherLocks, true},
	{"TRANSFORM", otherLocks, false},
	{"TRIGGER", otherLocks, false},
	{"TYPE", otherLocks, false},
	{"USER MAPPING", otherLocks, false},
	{"VIEW", 7, false},
}

// number is the first number on the lines of a kind whose name begins with
// that of another, "" when no schema can make the two look alike. It is the
// catalog that the entry comes from, 0 for none: a table in the schema DATA
// has that of the tables, the rows of a table have none.
func (k dumpKind) number() string {
	switch k.name {
	case "INDEX ATTACH", "MATERIALIZED VIEW DATA", "SEQUENCE OWNED BY", "SEQUENCE SET", "STATISTICS DATA", "TABLE ATTACH", "TABLE DATA":
		return "0"
	case "DEFAULT ACL":
		return "826"
	case "OPERATOR CLASS":
		return "2616"
	case "OPERATOR FAMILY":
		return "2753"
	}
	return ""
}

// part reports whether an entry of the kind is part of what another entry
// makes, a table or a view, whose owner it has.
func (k dumpKind) part() bool {
	switch k.name {
	case "CHECK CONSTRAINT", "CONSTRAINT", "DEFAULT", "EXTENDED STATISTICS DATA", "FK CONSTRAINT", "INDEX", "INDEX ATTACH", "MATERIALIZED VIEW DATA",
		"POLICY", "PUBLICATION TABLE", "ROW SECURITY", "RULE", "SEQUENCE OWNED BY", "SEQUENCE SET", "STATISTICS DATA", "TABLE ATTACH", "TABLE DATA", "TRIGGER":
		return true
	}
	return false
}

// dumpEntry is one entry of a dump as its list prints it: nothing is quoted,
// a line break in a name is a space, and of a schema whose name holds a space
// only the first word is in schema.
type dumpEntry struct {
	id           int
	oid          int64 // of the object when the dump was taken
	kind         *dumpKind
	schema, name string // schema is - for none
	owner        string // "" for none
	lacks        bool   // the instance has no user owner
}

// path is the schema and the name in one text, by which an entry is compared
// with an object of the database.
func (e dumpEntry) path() string { return e.schema + " " + e.name }

func (e dumpEntry) String() string {
	if e.schema == "-" {
		return e.kind.name + " " + e.name
	}
	return e.kind.name + " " + e.schema + "." + e.name
}

// rights reports whether e says something about an object that another
// entry makes: who may use it, a comment or a security label.
func (e dumpEntry) rights() bool {
	return e.kind.name == "ACL" || e.kind.name == "COMMENT" || e.kind.name == "SECURITY LABEL"
}

// about is the name of the object of type typ that the rights or the comment
// e are for. Unlike the name of an object's own entry it is quoted where a
// statement has to quote it.
func (e dumpEntry) about(typ string) (string, bool) {
	name, ok := strings.CutPrefix(e.name, typ+" ")
	if !ok || !e.rights() {
		return "", false
	}
	if n := len(name); n > 1 && name[0] == '"' && name[n-1] == '"' {
		name = strings.ReplaceAll(name[1:n-1], `""`, `"`)
	}
	return name, true
}

// ofPublic reports whether e is the entry of the schema public, which only
// gives it an owner, or its rights or comment.
func (e dumpEntry) ofPublic() bool {
	name, ok := e.about("SCHEMA")
	return ok && name == publicSchema || e.kind.name == "SCHEMA" && e.name == publicSchema
}

// object reports whether e makes something, rather than say who may use what.
func (e dumpEntry) object() bool {
	return !e.rights() && !e.ofPublic() && e.kind.name != "DEFAULT ACL"
}

// lineBreaks are printed as spaces by a dump's list.
var lineBreaks = strings.NewReplacer("\n", " ", "\r", " ")

// flat is name as a dump's list prints it.
func flat(name string) string { return lineBreaks.Replace(name) }

// heads are the beginnings of path that a space ends, up to length longest,
// which bounds the work on a line that is long without need. One of them is
// the schema, and one the table, that the entry of path belongs to: a space
// in a name leaves open which.
func heads(path string, longest int) iter.Seq[string] {
	return func(yield func(string) bool) {
		for i := 0; i < len(path) && i <= longest; i++ {
			if path[i] == ' ' && !yield(path[:i]) {
				return
			}
		}
	}
}

// longestKey is the length of the longest key of m.
func longestKey[V any](m map[string]V) int {
	longest := 0
	for k := range m {
		longest = max(longest, len(k))
	}
	return longest
}

// dumpListLine is an entry's line: its id, the numbers of its catalog and of
// its object in the server it came from, and the kind, schema, name and owner.
var dumpListLine = lazyregexp.New(`^([0-9]+); ([0-9]+) ([0-9]+) (.+)$`)

// parseDumpList reads the list that DumpListCmd printed. users are those of
// the instance, by which an owner is told from the end of a name.
func parseDumpList(list []byte, users []LoadUser) ([]dumpEntry, error) {
	if len(list) > MaxDumpText {
		return nil, errDumpListLong
	}
	// An entry without an owner ends with the space before it.
	names, longest := map[string][]string{"": {""}}, 0
	for _, u := range users {
		names[flat(u.Name)] = append(names[flat(u.Name)], u.Name)
		longest = max(longest, len(u.Name))
	}
	out, seen := make([]dumpEntry, 0, bytes.Count(list, []byte("\n"))), map[int]bool{}
	for line := range strings.Lines(string(list)) {
		line = strings.TrimSuffix(line, "\n")
		if line == "" || line[0] == ';' {
			continue
		}
		m := dumpListLine.FindStringSubmatch(line)
		if m == nil {
			return nil, errDumpListUnread
		}
		id, err := strconv.Atoi(m[1])
		if err != nil || seen[id] {
			return nil, errDumpListUnread
		}
		seen[id] = true
		e := dumpEntry{id: id, kind: kindOf(m[2], m[4])}
		e.oid, _ = strconv.ParseInt(m[3], 10, 64)
		rest, ok := strings.CutPrefix(m[4], e.kind.name+" ")
		schema, tail, found := strings.Cut(rest, " ")
		last := strings.LastIndexByte(tail, ' ')
		if !ok || !found || last < 0 {
			return nil, errDumpListUnread
		}
		e.schema, e.name, e.owner, e.lacks = schema, tail[:last], tail[last+1:], true
		fits := 0
		for i := last; i >= 0 && len(tail)-i-1 <= longest; i = strings.LastIndexByte(tail[:i], ' ') {
			if owners := names[tail[i+1:]]; len(owners) > 0 {
				e.name, e.owner, e.lacks = tail[:i], owners[0], false
				fits += len(owners)
			}
		}
		if fits > 1 {
			return nil, errDumpListAmbiguous
		}
		out = append(out, e)
	}
	return out, nil
}

// kindOf is the kind that text, the part of an entry's line after its
// numbers, begins with, of which number is the first: the longest known one,
// else the leading words in capitals, of which the engine will say what it
// thinks.
func kindOf(number, text string) *dumpKind {
	for i := range dumpKinds {
		k := &dumpKinds[i]
		if n := k.number(); strings.HasPrefix(text, k.name) && strings.HasPrefix(text[len(k.name):], " ") && (n == "" || n == number) {
			return k
		}
	}
	end := 0
	for word := range strings.FieldsSeq(text) {
		if strings.Trim(word, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") != "" || !strings.HasPrefix(text[end:], word+" ") {
			break
		}
		end += len(word) + 1
	}
	return &dumpKind{name: strings.TrimSuffix(text[:end], " "), locks: otherLocks}
}

// LoadChoice is what a restore loads of a dump and who loads it.
type LoadChoice struct {
	// Owner is the owner of a database that the restore makes, "" for the
	// superuser.
	Owner string
	// Users are the ones whose data the dump touches, the database's owner
	// first and then by name.
	Users []string
	// Makers are the other users who could create in the database that was
	// dumped. They are to create in a new one too, but none of them loads: the
	// owner of a database gives that right to whom he likes, and code in a dump
	// can act as each of Users. Later are the statements that repeat, after the
	// load into one that a restore has made, the rights that they give on what
	// they make later.
	Makers, Later []string
	// Guests are the other users of whom the dump tells that they could open its
	// database. They may not open the one it is loaded into: the one that is
	// there does not let them in, or the restore makes it.
	Guests []string
	// Loaders are the loaders of earlier restores that the dump names, because
	// one was still there when it was taken, or that own something in the
	// database now. A restore makes them again for as long as its load takes.
	Loaders []string
	// NoInherit are the ones of Users whose objects PostgreSQL 15 may leave
	// with the database's owner: it does not let them create where the others
	// may.
	NoInherit []string
	// IDs are the entries to load, in order, and ViewIDs those that fill
	// materialized views afterwards. NameIDs are the ones of IDs whose text
	// ReadNames reads.
	IDs, ViewIDs, NameIDs []int
	// First says what has to be done before a load in place can succeed. The
	// database has changed since the dump in ways that pg_restore's statements
	// cannot replace, or its connection limit keeps the loader out.
	First []string
	// Stays is what the database has and keeps, such as "extension pgcrypto",
	// and Gone the partitions that go with their table and that the dump does
	// not hold.
	Stays, Gone []string
	// Back are the tables and views, each with its owner in the dump, that go to
	// that one because their owners now, BackFrom, are no ordinary users: code in
	// the dump would run with their rights.
	Back, BackFrom []string
	// Known are the users whom the dump names. Remade are the tables and views
	// that were made again since it was taken, and Again the numbers of these
	// and of such sequences: a right that every new table gives is nobody's
	// decision there.
	Known, Remade []string
	Again         []int64
	// Left counts the rights and comments left out, because their object is
	// none of the users'.
	Left int
	// MakePublic tells that the schema public has to be made first, and
	// Nothing that only rights and comments are left to load.
	MakePublic, Nothing bool
	// Missing are the users the instance lacks, and Absent the extensions its
	// image lacks.
	Missing, Absent []string
	// NeedSuperuser says of each entry that only the superuser can load why.
	NeedSuperuser []string
	// Locks is about how many locks the load takes at once.
	Locks int64
}

// RightsIDs are the entries of list, which DumpListCmd printed, that say who may
// use what. ChooseLoad reads their text.
func RightsIDs(list []byte) ([]int, error) {
	entries, err := parseDumpList(list, nil)
	if err != nil {
		return nil, err
	}
	var ids []int
	for _, e := range entries {
		if e.kind.name == "ACL" || e.kind.name == "DEFAULT ACL" {
			ids = append(ids, e.id)
		}
	}
	return ids, nil
}

// ChooseLoad chooses from list, which DumpListCmd printed, what is loaded
// into the database that f describes: over what it holds when inPlace, else
// into one that the restore makes. rights is what DumpNamesCmd printed of the
// entries RightsIDs. With superuser all is loaded but what the database has;
// without it, what the users who own the entries can load. An error says what
// is wrong with the list.
func ChooseLoad(list, rights []byte, f LoadFacts, inPlace, superuser bool) (LoadChoice, error) {
	all, err := parseDumpList(list, f.Users)
	if err != nil {
		return LoadChoice{}, err
	}
	extensions, schemas, trusted := map[string]bool{}, map[string]string{}, map[string]bool{}
	for _, name := range f.Extensions {
		extensions[flat(name)] = true
	}
	for _, s := range f.Schemas {
		schemas[flat(s.Name)] = s.Owner
	}
	for _, e := range f.Offered {
		trusted[flat(e.Name)] = e.Plain
	}

	var c LoadChoice
	named, opened := scanNames(rights), scanOpeners(rights)
	c.Known = slices.Concat(named.users, named.grantors)
	for _, e := range all {
		if e.owner != "" {
			c.Known = append(c.Known, e.owner)
		}
	}
	c.Known = sortedOnce(c.Known)

	// Lists are long, so what is left out leaves the one slice that there is.
	entries := all[:0]
	dumpOwner := ""
	for _, e := range all {
		extension, ofExtension := e.about("EXTENSION")
		_, ofDatabase := e.about("DATABASE")
		_, has := schemas[e.name]
		switch {
		case e.kind.name == "DATABASE":
			dumpOwner = e.owner
		case ofDatabase, e.kind.name == "DATABASE PROPERTIES", ofExtension && extensions[extension]:
		case e.kind.name == "EXTENSION" && extensions[e.name]:
			c.Stays = append(c.Stays, "extension "+e.name)
		case e.kind.name == "SCHEMA" && has && e.name != publicSchema:
			c.Stays = append(c.Stays, "schema "+e.name)
		default:
			entries = append(entries, e)
		}
	}
	slices.Sort(c.Stays)

	ordinary := map[string]bool{}
	for _, u := range f.Users {
		ordinary[u.Name] = u.Plain
	}
	owner := c.chooseUsers(entries, f, ordinary, dumpOwner, inPlace)
	for _, u := range f.Users {
		creates, could := opened.by[u.Name]
		if u.Name == dumpOwner {
			creates, could = true, true
		}
		loads := slices.Contains(c.Users, u.Name)
		switch {
		case serverRole(u.Name), !u.Plain && u.Opens, !could && (!opened.all || !slices.Contains(c.Known, u.Name)):
			continue
		case creates && !loads:
			c.Makers = append(c.Makers, u.Name)
		}
		if inPlace && !u.Opens || !inPlace && !creates && !loads {
			c.Guests = append(c.Guests, u.Name)
		}
	}
	slices.Sort(c.Makers)
	slices.Sort(c.Guests)
	if !superuser {
		c.Later = laterRights(rights, c.Makers, ordinary)
	}
	ours := func(user string) bool {
		if user == "pg_database_owner" {
			user = owner
		}
		return slices.Contains(c.Users, user)
	}
	_, hasPublic := schemas[publicSchema]
	if !hasPublic {
		schemas[publicSchema] = "pg_database_owner"
	}
	// A sequence that belongs to a column has the owner of the table.
	owned := map[string]bool{}
	for _, e := range entries {
		if e.kind.name == "SEQUENCE OWNED BY" {
			owned[e.path()] = true
		}
	}
	chosen := entries[:0]
	var parts []string
	for _, e := range entries {
		schema, ofSchema := e.about("SCHEMA")
		schemaOwner, stays := schemas[schema]
		trust, offered := trusted[e.name]
		foreign := e.owner != "" && !ours(e.owner)
		loader, ofLoader := loaderOf(e.owner)
		ofLoader = ofLoader && e.lacks
		left, need := false, ""
		switch {
		case e.kind.name == "DEFAULT ACL" && (ofLoader || !inPlace && !superuser && slices.Contains(c.Makers, e.owner) && (e.schema == "-" || e.schema == publicSchema)):
			continue
		case ofLoader:
			c.Loaders = append(c.Loaders, loader)
		case e.lacks && !serverRole(e.owner):
			c.Missing = append(c.Missing, e.owner)
		case superuser:
		case e.kind.name == "SCHEMA" && e.name == publicSchema:
			left = foreign || !ours(schemas[publicSchema])
		case ofSchema && stays:
			left = !ours(schemaOwner)
		case foreign && (e.rights() || e.kind.name == "DEFAULT ACL"):
			left = true
		case e.kind.super, e.kind.name == "EXTENSION" && offered && !trust:
			need = "only the superuser can create it"
		case foreign:
			need = "belongs to " + e.owner
		}
		if e.kind.name == "EXTENSION" && !offered {
			c.Absent = append(c.Absent, e.name)
		}
		switch {
		case left:
			c.Left++
		case need != "" && (e.kind.part() || e.kind.name == "SEQUENCE" && owned[e.path()]):
			parts = append(parts, e.String()+": "+need)
		case need != "":
			c.NeedSuperuser = append(c.NeedSuperuser, e.String()+": "+need)
		default:
			chosen = append(chosen, e)
		}
	}
	if len(c.NeedSuperuser) == 0 {
		c.NeedSuperuser = parts
	}
	c.Missing = sortedOnce(c.Missing)
	switch {
	case len(c.NeedSuperuser) == 0 && !slices.ContainsFunc(chosen, dumpEntry.object):
		c.Nothing = true
	case !superuser && len(c.Users) == 0:
		c.NeedSuperuser = append(c.NeedSuperuser, "nothing in it belongs to a user of the instance")
	}

	if inPlace {
		c.Gone = partitionsGone(chosen, f.Partitions)
		chosen = c.attachedFirst(chosen, f.Attached)
		now := map[string]LoadRelation{}
		for name, r := range f.Relations {
			now[flat(name)] = r
		}
		c.needFirst(chosen, now)
		c.whatBecameOf(chosen, now, f.Newer, ordinary)
		if f.Full && !superuser {
			c.First = append(c.First, "raise the connection limit of the database, which lets in nobody else")
		}
	}
	for _, e := range chosen {
		if !hasPublic && (e.schema == publicSchema || e.ofPublic()) {
			c.MakePublic = true
		}
		switch e.kind.name {
		case "MATERIALIZED VIEW DATA":
			c.ViewIDs = append(c.ViewIDs, e.id)
			continue
		case "ACL", "DEFAULT ACL", "POLICY", "USER MAPPING":
			c.NameIDs = append(c.NameIDs, e.id)
		}
		c.IDs = append(c.IDs, e.id)
		if inPlace {
			c.Locks += e.locks()
		}
	}
	c.Loaders = sortedOnce(c.Loaders)
	for _, u := range c.Users {
		if slices.Contains(f.NoInherit, u) {
			c.NoInherit = append(c.NoInherit, u)
		}
	}
	return c, nil
}

// sortedOnce is names in order, each once.
func sortedOnce(names []string) []string { return slices.Compact(slices.Sorted(slices.Values(names))) }

// serverRole reports whether a role is one that PostgreSQL itself makes.
func serverRole(name string) bool { return strings.HasPrefix(name, "pg_") }

// chooseUsers sets the ordinary users whose data entries touch and the owner
// of a database that the restore makes, and answers who the database's owner
// is then. An entry of default rights makes nobody a user: it is about
// objects that somebody may make some day.
func (c *LoadChoice) chooseUsers(entries []dumpEntry, f LoadFacts, ordinary map[string]bool, dumpOwner string, inPlace bool) string {
	owns := map[string]int{}
	for _, e := range entries {
		if ordinary[e.owner] && e.kind.name != "DEFAULT ACL" {
			owns[e.owner]++
		}
	}
	owner := dumpOwner
	switch {
	case inPlace:
		owner = f.Owner
		for _, u := range f.Owners {
			loader, ofLoader := loaderOf(u)
			switch plain, known := ordinary[u]; {
			case plain:
				owns[u]++
			case ofLoader && !known:
				c.Loaders = append(c.Loaders, loader)
			}
		}
	case !ordinary[owner]:
		owner = ""
		for _, u := range slices.Sorted(maps.Keys(owns)) {
			if owns[u] > owns[owner] {
				owner = u
			}
		}
	}
	if !inPlace {
		c.Owner = owner
	}
	if ordinary[owner] {
		c.Users = append(c.Users, owner)
		delete(owns, owner)
	}
	c.Users = append(c.Users, slices.Sorted(maps.Keys(owns))...)
	return owner
}

// maxLevels bounds the way from a partition up to the table that is none.
// Nobody has as many levels, but two names that differ in a line break alone
// can make a circle of it.
const maxLevels = 100

// attachedFirst moves the keys and indexes that are attached to those of a
// partitioned table now before the first of their kind; nothing else moves.
// pg_restore drops in the reverse order, and PostgreSQL drops none of them on
// its own, only with the topmost one that it is attached to. That one cannot
// move back instead: a view, a function or a comment that needs it stands
// somewhere behind it. When the dump does not hold it either, somebody else
// has to drop it first.
func (c *LoadChoice) attachedFirst(entries []dumpEntry, attached map[string]string) []dumpEntry {
	to := map[string]string{}
	for part, whole := range attached {
		to[flat(part)] = flat(whole)
	}
	tops := map[string]string{} // with the kind of what is attached to them
	for _, kind := range []string{"CONSTRAINT", "INDEX", "FK CONSTRAINT"} {
		first := slices.IndexFunc(entries, func(e dumpEntry) bool { return e.kind.name == kind })
		if first < 0 {
			continue
		}
		var parts, others []dumpEntry
		for _, e := range entries[first:] {
			top := to[e.path()]
			if e.kind.name != kind || top == "" {
				others = append(others, e)
				continue
			}
			for level := 0; to[top] != "" && level < maxLevels; level++ {
				top = to[top]
			}
			tops[top] = kind
			parts = append(parts, e)
		}
		entries = slices.Concat(entries[:first], parts, others)
	}
	for _, e := range entries {
		delete(tops, e.path())
	}
	for top, kind := range tops {
		c.First = append(c.First, "drop "+strings.ToLower(strings.TrimPrefix(kind, "FK "))+" "+dotted(top)+", which has taken in one that the dump replaces")
	}
	return entries
}

// needFirst finds what the drop statements for entries stop at although they
// say IF EXISTS. That covers no column whose default is dropped, no relation
// that has become one of another kind, and no view that is grouped by a key:
// such a view is first emptied, by CREATE OR REPLACE VIEW, which takes no
// other columns and needs the schema. The columns are compared by ReadNames,
// because the list does not hold those of the dump. now are the relations of
// the database.
func (c *LoadChoice) needFirst(entries []dumpEntry, now map[string]LoadRelation) {
	longest := longestKey(now)
	emptied, made := map[string]bool{}, map[string]string{}
	for _, e := range entries {
		switch view, ok := strings.CutSuffix(e.path(), " _RETURN"); {
		case e.kind.name == "RULE" && ok:
			emptied[view] = true
		case e.kind.name == "SCHEMA" && e.name != publicSchema:
			made[e.name] = e.owner
		}
	}
	longestMade := longestKey(made)
	for _, e := range entries {
		switch e.kind.name {
		case "TABLE", "FOREIGN TABLE", "VIEW", "MATERIALIZED VIEW":
			r, exists := now[e.path()]
			switch {
			case exists && r.entryKind() != e.kind.name:
				c.First = append(c.First, "rename or drop "+strings.ToLower(r.entryKind())+" "+dotted(e.path())+", which the dump holds as a "+strings.ToLower(e.kind.name))
			case exists && emptied[e.path()]:
				c.NameIDs = append(c.NameIDs, e.id)
			case emptied[e.path()]:
				for schema := range heads(e.path(), longestMade) {
					if owner, ok := made[schema]; ok {
						c.First = append(c.First, "create schema "+schema+", owned by "+owner)
					}
				}
			}
		case "DEFAULT":
			if what := lackingColumn(e.path(), now, longest); what != "" {
				c.First = append(c.First, what)
			}
		}
	}
	c.First = sortedOnce(c.First)
}

// whatBecameOf finds the relations among entries that the database has as
// others by now: of a user who is not ordinary, or made again since the dump.
// Without a new number a table is the one that was dumped, unless the whole
// instance is newer: that hands out the same numbers again.
func (c *LoadChoice) whatBecameOf(entries []dumpEntry, now map[string]LoadRelation, newer bool, ordinary map[string]bool) {
	for _, e := range entries {
		r, exists := now[e.path()]
		if !exists || r.entryKind() != e.kind.name {
			continue
		}
		table := r.Kind != "S"
		if table && !ordinary[r.Owner] && r.Owner != e.owner {
			c.Back = append(c.Back, dotted(e.path())+" ("+e.owner+")")
			c.BackFrom = append(c.BackFrom, r.Owner)
		}
		if newer || r.OID != e.oid {
			c.Again = append(c.Again, r.OID)
			if table && e.schema == publicSchema {
				c.Remade = append(c.Remade, dotted(e.path()))
			}
		}
	}
	slices.Sort(c.Back)
	slices.Sort(c.Remade)
	c.BackFrom = sortedOnce(c.BackFrom)
}

// entryKind is the kind of entry that a dump has for r.
func (r LoadRelation) entryKind() string {
	switch r.Kind {
	case "f":
		return "FOREIGN TABLE"
	case "v":
		return "VIEW"
	case "m":
		return "MATERIALIZED VIEW"
	case "S":
		return "SEQUENCE"
	}
	return "TABLE"
}

// lackingColumn says what keeps the default of the column that path names
// from being dropped, "" when nothing does. now are the relations of the
// database, the longest name of which has longest bytes.
func lackingColumn(path string, now map[string]LoadRelation, longest int) (what string) {
	for table := range heads(path, longest) {
		r, ok := now[table]
		column := path[len(table)+1:]
		is := func(name string) bool {
			return flat(name) == column || r.Kind == "v" && strings.HasPrefix(flat(name), column+" ")
		}
		name := strings.ToLower(r.entryKind()) + " " + dotted(table)
		switch {
		case !ok, r.Kind == "S":
		case slices.ContainsFunc(r.Fixed, is):
			what = "make column " + column + " of " + name + " a plain one again, which is an identity or a generated column now"
		case slices.ContainsFunc(r.Columns, is):
			return ""
		default:
			what = "give " + name + " its column " + column + " back"
		}
	}
	return what
}

// dotted is path with its schema and name as a person writes them.
func dotted(path string) string { return strings.Replace(path, " ", ".", 1) }

// partitionsGone are the partitions, at any depth, of tables among entries
// that no entry makes again. partitions has those of each table now.
func partitionsGone(entries []dumpEntry, partitions map[string][]string) []string {
	of := map[string][]string{}
	for parent, parts := range partitions {
		for _, p := range parts {
			of[flat(parent)] = append(of[flat(parent)], flat(p))
		}
	}
	replaced := map[string]bool{}
	var tables []string
	for _, e := range entries {
		if e.kind.name == "TABLE" || e.kind.name == "FOREIGN TABLE" {
			replaced[e.path()] = true
			tables = append(tables, e.path())
		}
	}
	var gone []string
	for len(tables) > 0 {
		parts := of[tables[0]]
		tables = tables[1:]
		for _, p := range parts {
			if !replaced[p] {
				replaced[p] = true
				tables = append(tables, p)
				gone = append(gone, dotted(p))
			}
		}
	}
	slices.Sort(gone)
	return gone
}

// locks is about how many locks replacing e takes in one transaction.
func (e dumpEntry) locks() int64 {
	if e.kind.name != "BLOB METADATA" {
		return e.kind.locks
	}
	// pg_dump writes at most 1,000 large objects into an entry. Its name has
	// the first and the last id, between which others may be missing.
	first, last, several := strings.Cut(e.name, "..")
	a, _ := strconv.ParseInt(first, 10, 64)
	b, _ := strconv.ParseInt(last, 10, 64)
	if !several || b < a {
		return 1
	}
	return min(b-a+1, 1000)
}

// ReadNames adds what text, the statements of NameIDs that DumpNamesCmd
// printed, says: users it names that the instance lacks, loaders of earlier
// restores, views that have to go first because their columns have changed,
// and without superuser those who passed on a right that somebody else gave
// them.
func (c *LoadChoice) ReadNames(text []byte, f LoadFacts, superuser bool) {
	n := scanNames(text)
	known := map[string]bool{}
	for _, u := range f.Users {
		known[u.Name] = true
	}
	for _, name := range slices.Concat(n.users, n.grantors) {
		loader, ofLoader := loaderOf(name)
		switch {
		case known[name], serverRole(name):
		case ofLoader:
			c.Loaders = append(c.Loaders, loader)
		default:
			c.Missing = append(c.Missing, flat(name))
		}
	}
	c.Missing, c.Loaders = sortedOnce(c.Missing), sortedOnce(c.Loaders)
	for _, view := range slices.Sorted(maps.Keys(n.views)) {
		// CREATE OR REPLACE VIEW keeps the columns a view has and can only add
		// more behind them.
		now, then := f.Relations[view].Columns, n.views[view]
		if len(now) > len(then) || !slices.EqualFunc(now, then[:len(now)], sameColumn) {
			c.First = append(c.First, "drop view "+dotted(flat(view))+", whose columns have changed")
		}
	}
	if superuser {
		return
	}
	for _, name := range sortedOnce(n.grantors) {
		c.NeedSuperuser = append(c.NeedSuperuser, "rights that "+flat(name)+" passed on")
	}
}

// columnMarks are what the texts of a column that are to be compared may
// differ in.
var columnMarks = strings.NewReplacer(" ", "", `"`, "")

// sameColumn reports whether two texts name the same column and type, as the
// server prints the type and as the words of a statement do.
func sameColumn(a, b string) bool { return columnMarks.Replace(a) == columnMarks.Replace(b) }

// sqlWord is a word of a statement: a name or a keyword, or one of ;,().
type sqlWord struct {
	text   string
	quoted bool
}

func (w sqlWord) is(keyword string) bool { return !w.quoted && w.text == keyword }

// begins reports whether statement begins with keywords.
func begins(statement []sqlWord, keywords ...string) bool {
	if len(statement) < len(keywords) {
		return false
	}
	for i, k := range keywords {
		if !statement[i].is(k) {
			return false
		}
	}
	return true
}

// dumpNames is what scanNames reads: the users that the rights, policies and
// user mappings of a dump name, the grantors, for whom a right is given in a
// session of theirs, and the columns with their types of the views that hold
// no more than these, by "schema name".
type dumpNames struct {
	users, grantors []string
	views           map[string][]string
}

// scanNames reads the statements of a dump that ChooseLoad asks for. text may
// hold the password of a user mapping.
func scanNames(text []byte) dumpNames {
	n := dumpNames{views: map[string][]string{}}
	user := func(to *[]string, w sqlWord) {
		// PUBLIC is no user; a user mapping writes it in small letters.
		if w.quoted || !strings.EqualFold(w.text, "PUBLIC") {
			*to = append(*to, w.text)
		}
	}
	for statement := range sqlStatements(string(text)) {
		switch end := len(statement); {
		case begins(statement, "SET", "SESSION", "AUTHORIZATION") && end > 3:
			user(&n.grantors, statement[3])
		case begins(statement, "CREATE", "USER", "MAPPING", "FOR") && end > 4:
			user(&n.users, statement[4])
		case begins(statement, "CREATE", "VIEW"):
			view, columns := emptyView(statement[2:])
			n.views[view] = columns
		case begins(statement, "CREATE", "POLICY"):
			roles := false
			for _, w := range statement {
				if w.is("(") || roles && (w.is("USING") || w.is("WITH")) {
					break
				}
				if roles && !w.is(",") {
					user(&n.users, w)
				}
				roles = roles || w.is("TO")
			}
		case begins(statement, "GRANT"), begins(statement, "REVOKE"), begins(statement, "ALTER", "DEFAULT", "PRIVILEGES"):
			if end > 3 && begins(statement[end-3:], "WITH", "GRANT", "OPTION") {
				end -= 3
			}
			if end > 1 && (statement[end-2].is("TO") || statement[end-2].is("FROM")) {
				user(&n.users, statement[end-1])
			}
		}
	}
	return n
}

// dumpOpeners are who could open the database that was dumped: the users with
// a right of their own, true for those who could create in it too, and all when
// nobody has taken from everybody what PostgreSQL gives.
type dumpOpeners struct {
	by  map[string]bool
	all bool
}

// scanOpeners reads them from the rights of a dump.
func scanOpeners(text []byte) dumpOpeners {
	o := dumpOpeners{by: map[string]bool{}, all: true}
	for statement := range sqlStatements(string(text)) {
		end := len(statement)
		if end > 3 && begins(statement[end-3:], "WITH", "GRANT", "OPTION") {
			end -= 3
		}
		on := slices.IndexFunc(statement[:end], func(w sqlWord) bool { return w.is("ON") })
		gives := begins(statement, "GRANT")
		if !gives && !begins(statement, "REVOKE") || on < 0 || on+2 >= end || !statement[on+1].is("DATABASE") {
			continue
		}
		of := func(right string) bool {
			return slices.ContainsFunc(statement[1:on], func(w sqlWord) bool { return w.is(right) || w.is("ALL") })
		}
		switch who := statement[end-1]; {
		case who.is("PUBLIC"):
			if of("CONNECT") {
				o.all = gives
			}
		case gives && (of("CONNECT") || of("CREATE")):
			o.by[who.text] = o.by[who.text] || of("CREATE")
		}
	}
	return o
}

// laterRights are the statements of a dump that give those of users, or
// everybody, rights on what makers will make in the schema public or in any. The
// superuser runs them, so each is put together anew: what is no keyword or comma
// becomes a quoted name.
func laterRights(text []byte, makers []string, users map[string]bool) []string {
	var out []string
	for statement := range sqlStatements(string(text)) {
		end := len(statement)
		if end < 10 || !begins(statement, "ALTER", "DEFAULT", "PRIVILEGES", "FOR", "ROLE") || !slices.Contains(makers, statement[5].text) ||
			statement[6].is("IN") && statement[8].text != publicSchema {
			continue
		}
		if begins(statement[end-3:], "WITH", "GRANT", "OPTION") {
			end -= 3
		}
		if _, there := users[statement[end-1].text]; !there && !statement[end-1].is("PUBLIC") {
			continue
		}
		words := make([]string, len(statement))
		for i, w := range statement {
			if words[i] = w.text; w.quoted || strings.Trim(w.text, "ABCDEFGHIJKLMNOPQRSTUVWXYZ,") != "" {
				words[i] = `"` + strings.ReplaceAll(w.text, `"`, `""`) + `"`
			}
		}
		out = append(out, strings.Join(words, " "))
	}
	return out
}

// emptyView reads the view that pg_dump makes in place of one grouped by a
// key, until the key is there: schema.name AS SELECT NULL::type AS column, and
// so on.
func emptyView(statement []sqlWord) (view string, columns []string) {
	i := 0
	for ; i < len(statement) && !statement[i].is("AS"); i++ {
		if w := statement[i]; w.quoted {
			view += w.text
		} else {
			view += strings.Replace(w.text, ".", " ", 1)
		}
	}
	for ; i < len(statement); i++ {
		typ, begins := strings.CutPrefix(statement[i].text, "NULL::")
		if !begins || statement[i].quoted {
			continue
		}
		collated := false
		for i++; i < len(statement) && !statement[i].is("AS"); i++ {
			if collated = collated || statement[i].is("COLLATE"); !collated {
				typ += " " + statement[i].text
			}
		}
		if i++; i < len(statement) {
			columns = append(columns, statement[i].text+" "+typ)
		}
	}
	return view, columns
}

const (
	// maxInBrackets is how many words of what stands in brackets are kept:
	// enough for a type such as numeric(10,2). A policy can compare with a
	// list of a million values there.
	maxInBrackets = 8
	// maxStatement is how many words of a statement are kept.
	maxStatement = 1 << 16
)

// sqlStatements cuts what pg_restore prints into the words of each statement
// that a semicolon ends, which are good until the next one. Strings in single
// quotes, comments and the lines meant for psql, which begin with a backslash,
// are left out, and so are the words above the two limits.
func sqlStatements(text string) func(yield func([]sqlWord) bool) {
	return func(yield func([]sqlWord) bool) {
		var statement []sqlWord
		depth, inside := 0, 0
		add := func(w sqlWord) {
			if depth > 0 {
				inside++
			}
			if inside <= maxInBrackets && len(statement) < maxStatement {
				statement = append(statement, w)
			}
		}
		word := -1 // where the unquoted word under way begins
		end := func(i int) {
			if word >= 0 {
				add(sqlWord{text: text[word:i]})
				word = -1
			}
		}
		for i := 0; i < len(text); i++ {
			c := text[i]
			switch {
			case c == '-' && strings.HasPrefix(text[i:], "--"), c == '\\' && (i == 0 || text[i-1] == '\n'):
				end(i)
				line := strings.IndexByte(text[i:], '\n')
				if line < 0 {
					return
				}
				i += line
			case c == '"' || c == '\'':
				end(i)
				quoted, next := quotedSQL(text, i)
				if next < 0 {
					return
				}
				if c == '"' {
					add(sqlWord{text: quoted, quoted: true})
				}
				i = next - 1
			case c == ';':
				end(i)
				if !yield(statement) {
					return
				}
				statement, depth, inside = statement[:0], 0, 0
			case c == '(':
				end(i)
				add(sqlWord{text: "("})
				depth++
			case c == ')':
				end(i)
				if depth = max(depth-1, 0); depth == 0 {
					inside = 0
				}
				add(sqlWord{text: ")"})
			case c == ',':
				end(i)
				add(sqlWord{text: ","})
			case strings.IndexByte(" \t\r\n", c) >= 0:
				end(i)
			case word < 0:
				word = i
			}
		}
	}
}

// quotedSQL reads the name or string whose opening quote is at text[i], and
// answers where the text goes on after it, -1 when it does not end. A quote
// inside is written twice.
func quotedSQL(text string, i int) (string, int) {
	quote := text[i : i+1]
	for at := i + 1; ; at += 2 {
		n := strings.Index(text[at:], quote)
		if n < 0 {
			return "", -1
		}
		at += n
		if !strings.HasPrefix(text[at+1:], quote) {
			return strings.ReplaceAll(text[i+1:at], quote+quote, quote), at + 1
		}
	}
}
