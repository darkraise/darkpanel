package records

import (
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// line reads a record as a zone file has it, such as "www A 203.0.113.10" or "@ MX 10 mail". A name without a final
// dot is below example.com, and @ is that domain. Words may follow the value: proxied, unproxiable, readonly, routing
// for a record of Email Routing, private for one with private routing, and ttl=60. What stands before them is the
// record's id.
func line(t *testing.T, s string) Record {
	t.Helper()
	r := Record{TTL: 1}
	for end := false; !end; {
		i := strings.LastIndexByte(s, ' ')
		switch word := s[i+1:]; {
		case word == "proxied":
			r.Proxied = true
		case word == "unproxiable":
			r.ID = word
		case word == "readonly":
			r.ReadOnly = true
		case word == "routing":
			r.EmailRouting = true
		case word == "private":
			r.PrivateRouting = true
		case strings.HasPrefix(word, "ttl="):
			r.TTL = number(t, word[len("ttl="):])
		default:
			end = true
			continue
		}
		s = s[:i]
	}
	word := strings.SplitN(s, " ", 3)
	if len(word) != 3 {
		t.Fatalf("%q is no record", s)
	}
	proxiable := r.ID == ""
	r.ID, r.Name, r.Type = s, full(word[0]), word[1]
	value := strings.Fields(word[2])
	switch r.Type {
	case "A", "AAAA":
		r.Content, r.Proxiable = word[2], proxiable
	case "CNAME":
		r.Content, r.Proxiable = full(word[2]), proxiable
	case "NS":
		r.Content = full(word[2])
	case "MX":
		p := number(t, value[0])
		r.Priority, r.Content = &p, full(value[1])
	case "SRV":
		p := number(t, value[0])
		r.Priority, r.SRV = &p, &SRV{Weight: number(t, value[1]), Port: number(t, value[2]), Target: full(value[3])}
	case "CAA":
		r.CAA = &CAA{Flags: number(t, value[0]), Tag: value[1], Value: strings.Trim(strings.SplitN(word[2], " ", 3)[2], `"`)}
	default:
		r.Content = word[2]
	}
	return r
}

func number(t *testing.T, s string) int {
	t.Helper()
	n, err := strconv.Atoi(s)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func full(name string) string {
	switch {
	case name == "@":
		return "example.com"
	case name == ".":
		return name
	case strings.HasSuffix(name, "."):
		return name[:len(name)-1]
	}
	return name + ".example.com"
}

// zone is example.com with a record for each line.
func zone(t *testing.T, lines string) Zone {
	t.Helper()
	z := Zone{Name: "example.com", Status: "active", Type: "full"}
	for l := range strings.Lines(lines) {
		if l = strings.Join(strings.Fields(l), " "); l != "" {
			z.Records = append(z.Records, line(t, l))
		}
	}
	z.Total = len(z.Records)
	return z
}

// TestAnswer holds what a name answers to the examples of Cloudflare's documentation, of wildcards, delegations, glue
// and the proxy, and to what follows from them.
func TestAnswer(t *testing.T) {
	const (
		wildcard = "* A 192.0.2.1\nabc TXT \"text\""
		implicit = "* A 192.0.2.1\n123.abc TXT \"text\""
		chain    = "c1 CNAME c2\nc2 CNAME c3\nc3 CNAME c4\nc4 CNAME c5\nc5 CNAME c6\nc6 CNAME c7\nc7 CNAME c8\nc8 CNAME c9\n" +
			"c9 A 192.0.2.1\nc0 CNAME c1\nloop CNAME pool\npool CNAME loop"
	)
	one := func(id string) Answer { return Answer{Addresses: []string{"192.0.2.1"}, IDs: []string{id}} }
	through := func(a Answer) Answer { a.Proxied, a.ThroughProxy = true, true; return a }
	others := func(server string, ids ...string) Answer {
		return Answer{HiddenBy: "sub.example.com", Servers: []string{server}, IDs: ids}
	}
	for name, tc := range map[string]struct {
		zone, name string
		want       Answer
	}{
		"a name below a wildcard":                      {wildcard, "xyz", one("* A 192.0.2.1")},
		"a wildcard covers every level":                {wildcard, "deeper.label.xyz", one("* A 192.0.2.1")},
		"a name with a record of its own":              {wildcard, "abc", Answer{}},
		"a name below one with a record":               {wildcard, "123.abc", Answer{}},
		"a name far below one with a record":           {wildcard, "deeper.label.abc", Answer{}},
		"a name that exists through one below it":      {implicit, "abc", one("* A 192.0.2.1")},
		"a name beside a deep one":                     {implicit, "124.abc", one("* A 192.0.2.1")},
		"a deep name with a record":                    {implicit, "123.abc", Answer{}},
		"the wildcard itself":                          {wildcard, "*", one("* A 192.0.2.1")},
		"a wildcard does not cover the domain":         {wildcard, "@", Answer{}},
		"the nearest wildcard":                         {"* A 192.0.2.9\n*.www A 192.0.2.1", "a.www", one("*.www A 192.0.2.1")},
		"the nearest wildcard without an address":      {"* A 192.0.2.9\n*.www TXT \"text\"", "a.www", Answer{}},
		"* that is not the first label":                {"sub.* A 192.0.2.1", "sub.xyz", Answer{}},
		"* that is not the first label, by its name":   {"* A 192.0.2.9\nsub.* A 192.0.2.1", "sub.*", one("sub.* A 192.0.2.1")},
		"no record at all":                             {"abc A 192.0.2.1", "xyz", Answer{}},
		"a name of another domain":                     {"* A 192.0.2.1", "www.example.org.", Answer{}},
		"a domain whose name ends alike":               {"* A 192.0.2.1", "badexample.com.", Answer{}},
		"several addresses, in order":                  {"abc A 192.0.2.2\nabc AAAA 2001:db8::1\nabc A 192.0.2.1", "abc", Answer{Addresses: []string{"192.0.2.1", "192.0.2.2", "2001:db8::1"}, IDs: []string{"abc A 192.0.2.2", "abc AAAA 2001:db8::1", "abc A 192.0.2.1"}}},
		"a delegated name":                             {"sub NS ns1.example.org.\nwww.sub A 192.0.2.1", "sub", others("ns1.example.org", "sub NS ns1.example.org.")},
		"a name below a delegated one":                 {"sub NS ns1.example.org.\nwww.sub A 192.0.2.1", "www.sub", others("ns1.example.org", "sub NS ns1.example.org.")},
		"a delegated name below a wildcard":            {"* A 192.0.2.1\nsub NS ns1.example.org.", "www.sub", others("ns1.example.org", "sub NS ns1.example.org.")},
		"two delegations, of which the upper counts":   {"a.sub NS ns1.example.org.\nsub NS ns2.example.org.", "www.a.sub", others("ns2.example.org", "sub NS ns2.example.org.")},
		"two name servers":                             {"sub NS ns2.example.org.\nsub NS ns1.example.org.", "sub", Answer{HiddenBy: "sub.example.com", Servers: []string{"ns1.example.org", "ns2.example.org"}, IDs: []string{"sub NS ns2.example.org.", "sub NS ns1.example.org."}}},
		"a name server with glue":                      {"sub NS ns1.sub\nns1.sub A 192.0.2.5\nns1.sub TXT \"text\"", "www.sub", others("192.0.2.5", "sub NS ns1.sub", "ns1.sub A 192.0.2.5")},
		"a name server without its glue":               {"sub NS ns1.sub\nns1.sub CNAME ns1.example.org.\n* A 192.0.2.1\n*.sub A 192.0.2.1", "www.sub", Answer{HiddenBy: "sub.example.com"}},
		"a name server beside the delegated name":      {"sub NS ns1\nns1 A 192.0.2.5", "www.sub", others("192.0.2.5", "sub NS ns1", "ns1 A 192.0.2.5")},
		"one that a wildcard answers":                  {"sub NS ns1\n* A 192.0.2.5", "www.sub", others("192.0.2.5", "sub NS ns1", "* A 192.0.2.5")},
		"one that is a CNAME":                          {"sub NS ns1\nns1 CNAME ns1.example.org.", "www.sub", others("ns1.example.org", "sub NS ns1", "ns1 CNAME ns1.example.org.")},
		"one without an address":                       {"sub NS ns1", "www.sub", Answer{HiddenBy: "sub.example.com"}},
		"one behind the proxy":                         {"sub NS ns1\nns1 A 192.0.2.5 proxied", "www.sub", others("192.0.2.5 behind the proxy", "sub NS ns1", "ns1 A 192.0.2.5")},
		"one that is delegated itself":                 {"sub NS ns1.b\nb NS ns2.example.org.\nns1.b A 192.0.2.5", "www.sub", others("ns1.b.example.com at ns2.example.org", "sub NS ns1.b", "b NS ns2.example.org.")},
		"one at a name server with glue":               {"sub NS ns1.b\nb NS ns2.b\nns2.b A 192.0.2.5", "www.sub", others("ns1.b.example.com at 192.0.2.5", "sub NS ns1.b", "b NS ns2.b", "ns2.b A 192.0.2.5")},
		"one at a name server without glue":            {"sub NS ns1.b\nb NS ns2.b", "www.sub", Answer{HiddenBy: "sub.example.com"}},
		"one at a name server that is delegated too":   {"sub NS ns1.b\nb NS ns2.c\nc NS ns3.example.org.", "www.sub", others("ns1.b.example.com at ns2.c.example.com", "sub NS ns1.b", "b NS ns2.c")},
		"two delegations with one name server":         {"sub NS ns1.b\nb NS ns1.b\nns1.b A 192.0.2.5", "www.sub", others("192.0.2.5", "sub NS ns1.b", "ns1.b A 192.0.2.5")},
		"NS records of the domain itself":              {"@ NS ns1.example.org.\nwww A 192.0.2.1", "www", one("www A 192.0.2.1")},
		"a CNAME in the zone":                          {"www CNAME @\n@ A 192.0.2.1", "www", Answer{Addresses: []string{"192.0.2.1"}, IDs: []string{"www CNAME @", "@ A 192.0.2.1"}}},
		"a CNAME that leaves the zone":                 {"www CNAME web\nweb CNAME shop.example.net.", "www", Answer{Addresses: []string{"shop.example.net"}, IDs: []string{"www CNAME web", "web CNAME shop.example.net."}}},
		"a CNAME of the domain itself":                 {"@ CNAME shop.example.net.", "@", Answer{Addresses: []string{"shop.example.net"}, IDs: []string{"@ CNAME shop.example.net."}}},
		"a CNAME to a name below a wildcard":           {"www CNAME xyz\n" + wildcard, "www", Answer{Addresses: []string{"192.0.2.1"}, IDs: []string{"www CNAME xyz", "* A 192.0.2.1"}}},
		"a CNAME to a delegated name":                  {"www CNAME a.sub\nsub NS ns1.example.org.\na.sub A 192.0.2.1", "www", Answer{Addresses: []string{"a.sub.example.com"}, Servers: []string{"ns1.example.org for a.sub.example.com"}, IDs: []string{"www CNAME a.sub", "sub NS ns1.example.org."}}},
		"a CNAME to one whose name server has no glue": {"www CNAME a.sub\nsub NS ns1.sub", "www", Answer{}},
		"a CNAME to a name without an address":         {"www CNAME abc\n" + wildcard, "www", Answer{}},
		"eight CNAMEs":                                 {chain, "c1", Answer{Addresses: []string{"192.0.2.1"}, IDs: []string{"c1 CNAME c2", "c2 CNAME c3", "c3 CNAME c4", "c4 CNAME c5", "c5 CNAME c6", "c6 CNAME c7", "c7 CNAME c8", "c8 CNAME c9", "c9 A 192.0.2.1"}}},
		"nine CNAMEs":                                  {chain, "c0", Answer{}},
		"CNAMEs in a circle":                           {chain, "loop", Answer{}},
		"a CNAME to itself through a wildcard":         {"* CNAME www", "abc", Answer{}},
		"a proxied address":                            {"blog A 192.0.2.1 proxied", "blog", through(one("blog A 192.0.2.1"))},
		"an address beside a proxied one":              {"blog A 192.0.2.1\nblog A 192.0.2.5 proxied", "blog", through(Answer{Addresses: []string{"192.0.2.1", "192.0.2.5"}, IDs: []string{"blog A 192.0.2.1", "blog A 192.0.2.5"}})},
		"a CNAME to a proxied name":                    {"www CNAME blog\nblog A 192.0.2.1 proxied", "www", through(Answer{Addresses: []string{"192.0.2.1"}, IDs: []string{"www CNAME blog", "blog A 192.0.2.1"}})},
		"a proxied CNAME to a name that is not":        {"www CNAME blog proxied\nblog A 192.0.2.1", "www", through(Answer{Addresses: []string{"192.0.2.1"}, IDs: []string{"www CNAME blog", "blog A 192.0.2.1"}})},
		"a proxied CNAME to a name without an address": {"www CNAME blog proxied", "www", Answer{Proxied: true, ThroughProxy: true}},
		"a name below a proxied wildcard":              {"* A 192.0.2.1 proxied", "www", through(one("* A 192.0.2.1"))},
	} {
		z := zone(t, tc.zone)
		if got := NewResolver(z).Answer(full(tc.name)); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %s answers %+v\nwant %+v", name, tc.name, got, tc.want)
		}
		tc.want.ThroughProxy = false
		paused, pending := z, z
		paused.Paused, pending.Status = true, "pending"
		for state, z := range map[string]Zone{"paused": paused, "pending": pending} {
			if got := NewResolver(z).Answer(full(tc.name)); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("%s: in a %s zone %s answers %+v\nwant %+v", name, state, tc.name, got, tc.want)
			}
		}
	}
}

// TestHiddenBy: a delegation takes away every record at and below its name, but not itself: its NS and DS records and
// the address of a name server below it.
func TestHiddenBy(t *testing.T) {
	const sub = "sub.example.com"
	for name, tc := range map[string]struct {
		zone string
		want map[string]string // the records that are hidden, and by what
	}{
		"a delegation": {"sub NS ns1.example.org.\nwww.sub A 192.0.2.1\nwww A 192.0.2.1\n@ A 192.0.2.1", map[string]string{"www.sub A 192.0.2.1": sub}},
		"glue": {"sub NS ns1.sub\nns1.sub A 192.0.2.1\nns1.sub AAAA 2001:db8::1\nns1.sub TXT \"text\"\nwww.sub A 192.0.2.2",
			map[string]string{"ns1.sub TXT \"text\"": sub, "www.sub A 192.0.2.2": sub}},
		"glue that no name server hands out": {"sub NS ns1.sub\na.sub NS ns1.a.sub\nns1.a.sub A 192.0.2.1",
			map[string]string{"a.sub NS ns1.a.sub": sub, "ns1.a.sub A 192.0.2.1": sub}},
		"a CNAME is no glue":           {"sub NS ns1.sub\nns1.sub CNAME ns1.example.org.", map[string]string{"ns1.sub CNAME ns1.example.org.": sub}},
		"DS records of the delegation": {"sub NS ns1.example.org.\nsub DS 2371 13 2 AB\nsub TXT \"text\"\na.sub DS 1 13 2 CD", map[string]string{"sub TXT \"text\"": sub, "a.sub DS 1 13 2 CD": sub}},
		"NS records of the domain":     {"@ NS ns1.example.org.\n@ A 192.0.2.1\nwww A 192.0.2.1", nil},
	} {
		z := zone(t, tc.zone)
		r := NewResolver(z)
		for _, rec := range z.Records {
			if got := r.HiddenBy(rec); got != tc.want[rec.ID] {
				t.Errorf("%s: %s is hidden by %q, want %q", name, rec.ID, got, tc.want[rec.ID])
			}
		}
		for id := range tc.want {
			if !slices.ContainsFunc(z.Records, func(r Record) bool { return r.ID == id }) {
				t.Errorf("%s: the zone has no %s", name, id)
			}
		}
	}
	if got := NewResolver(zone(t, "sub NS ns1.example.org.")).HiddenBy(Record{Type: "A", Name: "www.sub.example.org"}); got != "" {
		t.Errorf("a record of another domain is hidden by %q", got)
	}
}
