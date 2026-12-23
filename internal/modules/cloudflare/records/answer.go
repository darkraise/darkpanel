package records

import (
	"slices"
	"strings"
)

// maxHops is how many CNAME records within a zone are followed one after the
// other.
const maxHops = 8

// behindProxy follows the address of a name server that is proxied. The proxy
// answers no DNS question, so that is not the same as the bare address.
const behindProxy = " behind the proxy"

// Answer is what the name servers of a zone answer to a name.
type Answer struct {
	// Addresses are in order. The last target of a CNAME that leaves the zone
	// stands for the addresses it has.
	Addresses []string
	// Servers are the name servers that answer in place of the zone's, for the
	// name or for the last target of its CNAME, which they then name, in order.
	// What they answer is not known here, so they stand for it: each by the
	// addresses it has in this zone, or else by its name.
	Servers []string
	// Proxied is true when a record on the way is, or one beside it on the same
	// name: Cloudflare then treats all of them so. ThroughProxy says whether
	// visitors pass the proxy now, which nobody does in a zone that is paused or
	// not active.
	Proxied, ThroughProxy bool
	// IDs are the records the answer comes from, those included that leave it to
	// other name servers and say where these are.
	IDs []string
	// HiddenBy is the delegated name, this one or one above it, whose name
	// servers answer instead.
	HiddenBy string
}

// given reports whether the name has an answer, from here or from others.
func (a Answer) given() bool { return len(a.Addresses) > 0 || len(a.Servers) > 0 }

// same reports whether both answers come to the same, the proxy left aside.
func (a Answer) same(b Answer) bool {
	return slices.Equal(a.Addresses, b.Addresses) && slices.Equal(a.Servers, b.Servers)
}

// Resolver answers the names of a zone from its records, as Cloudflare's
// standard name servers do.
type Resolver struct {
	zone  string
	bare  bool // nobody passes the proxy now
	names map[string][]*Record
	asked map[string]bool // gets the names whose records were looked at, unless it is nil
}

// NewResolver makes the resolver of z.
func NewResolver(z Zone) *Resolver {
	r := &Resolver{zone: z.Name, bare: z.Paused || z.Status != "active", names: map[string][]*Record{}}
	for i := range z.Records {
		rec := &z.Records[i]
		r.names[rec.Name] = append(r.names[rec.Name], rec)
	}
	return r
}

// Answer follows name to its addresses.
func (r *Resolver) Answer(name string) Answer {
	a := Answer{HiddenBy: r.delegated(name)}
	if a.HiddenBy != "" {
		a.Servers, a.IDs = r.servers(a.HiddenBy)
		return a
	}
	for range maxHops + 1 {
		next := ""
		_, list := r.source(name)
		for _, rec := range list {
			if !isAddress(rec.Type) {
				continue
			}
			a.Proxied = a.Proxied || rec.Proxied
			a.IDs = append(a.IDs, rec.ID)
			if rec.Type == "CNAME" {
				next = rec.Content
			} else {
				a.Addresses = append(a.Addresses, rec.Content)
			}
		}
		if by := r.delegated(next); by != "" || next != "" && !within(next, r.zone) {
			servers, ids := r.servers(by)
			for _, s := range servers {
				a.Servers = append(a.Servers, s+" for "+next)
			}
			if by == "" || len(servers) > 0 {
				a.Addresses, a.IDs = append(a.Addresses, next), append(a.IDs, ids...)
			}
			next = ""
		}
		if name = next; name == "" {
			break
		}
	}
	if len(a.Addresses) == 0 {
		a.IDs = nil
	}
	slices.Sort(a.Addresses)
	a.ThroughProxy = a.Proxied && !r.bare
	return a
}

// servers lists the name servers of a delegated name as Answer.Servers does,
// and the ids of the records they come from.
func (r *Resolver) servers(delegated string) (list, ids []string) {
	for _, ns := range r.of(delegated, "NS") {
		at, known := r.reach(ns.Content, delegated)
		if by := r.delegated(ns.Content); by != "" && by != delegated && len(known) == 0 {
			// Other name servers have its address, so it matters where they are.
			at = nil
			for _, other := range r.of(by, "NS") {
				servers, more := r.reach(other.Content, by)
				for _, s := range servers {
					at = append(at, ns.Content+" at "+s)
				}
				known = append(append(known, other.ID), more...)
			}
		}
		if len(at) > 0 {
			list, ids = append(list, at...), append(append(ids, ns.ID), known...)
		}
	}
	slices.Sort(list)
	return slices.Compact(list), ids
}

// reach is where a name server of a delegated name is: the addresses it has in
// this zone, with the ids of their records, or its name when others have them.
// Nothing means that nobody can ask it.
func (r *Resolver) reach(host, delegated string) (at, ids []string) {
	_, list := r.source(host)
	mark := ""
	for _, rec := range list {
		if isAddress(rec.Type) && r.HiddenBy(*rec) == "" {
			at, ids = append(at, rec.Content), append(ids, rec.ID)
			if rec.Proxied {
				mark = behindProxy
			}
		}
	}
	for i := range at {
		at[i] += mark
	}
	if by := r.delegated(host); len(at) == 0 && (by != "" && by != delegated || !within(host, r.zone)) {
		return []string{host}, nil
	}
	return at, ids
}

// HiddenBy is the delegated name that takes rec away from the zone's answers,
// "" when none does. The NS and DS records of a delegation are what hands the
// name over, and the address of a name server below it is handed out with
// them.
func (r *Resolver) HiddenBy(rec Record) string {
	by := r.delegated(rec.Name)
	switch rec.Type {
	case "NS", "DS":
		if rec.Name == by {
			return ""
		}
	case "A", "AAAA":
		if slices.ContainsFunc(r.of(by, "NS"), func(ns *Record) bool { return ns.Content == rec.Name }) {
			return ""
		}
	}
	return by
}

// delegated is the name, this one or one above it, that NS records hand to
// other name servers, "" when there is none. Of several the one nearest to the
// zone's name counts. NS records of that name itself delegate nothing.
func (r *Resolver) delegated(name string) string {
	found := ""
	for ; below(name, r.zone); name = parent(name) {
		if len(r.of(name, "NS")) > 0 {
			found = name
		}
	}
	return found
}

// at gives the records on name itself.
func (r *Resolver) at(name string) []*Record {
	if r.asked != nil {
		r.asked[name] = true
	}
	return r.names[name]
}

// source gives the records that answer name and the name they are on: its own,
// or the wildcard that covers it. A name above it that has records of its own
// ends the search for a wildcard; one that is there only because of names below
// it does not.
func (r *Resolver) source(name string) (string, []*Record) {
	if own := r.at(name); len(own) > 0 {
		return name, own
	}
	for below(name, r.zone) {
		name = parent(name)
		wildcard := "*." + name
		if list := r.at(wildcard); len(list) > 0 {
			return wildcard, list
		}
		if len(r.at(name)) > 0 {
			break
		}
	}
	return "", nil
}

// has reports whether name answers with a record of kind, its own or that of a
// wildcard.
func (r *Resolver) has(name, kind string) bool {
	_, list := r.source(name)
	return slices.ContainsFunc(list, func(rec *Record) bool { return rec.Type == kind })
}

// of lists the records of one kind that are on name itself.
func (r *Resolver) of(name, kind string) []*Record {
	var list []*Record
	for _, rec := range r.at(name) {
		if rec.Type == kind {
			list = append(list, rec)
		}
	}
	return list
}

// isAddress reports whether records of kind lead to an address. Only these can
// be proxied.
func isAddress(kind string) bool { return kind == "A" || kind == "AAAA" || kind == "CNAME" }

func parent(name string) string {
	_, rest, _ := strings.Cut(name, ".")
	return rest
}

func below(name, zone string) bool { return strings.HasSuffix(name, "."+zone) }

func within(name, zone string) bool { return name == zone || below(name, zone) }
