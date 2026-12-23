package records

import (
	"fmt"
	"slices"
	"strings"

	"github.com/darkraise/darkpanel/internal/core/errcode"
)

func (e *examination) note(format string, args ...any) {
	e.report.Notes = append(e.report.Notes, fmt.Sprintf(format, args...))
}

// notes says what a person should know before the change and nothing has to
// stop for.
func (e *examination) notes() {
	z := e.zone
	if e.to != nil && e.changed() {
		e.noteProxy()
	}
	e.noteSilent()
	e.noteCaches()
	if e.externalDNS() {
		e.note("external-dns manages this name and can write its own record back")
	}
	r := e.to
	if r == nil {
		r = e.from
	}
	if id, ok := strings.CutSuffix(r.Content, ".cfargotunnel.com"); ok && !slices.Contains(z.Tunnels, id) {
		e.note("the target is a Cloudflare tunnel that Darkpanel does not manage")
	}
	if below(r.Content, "pages.dev") {
		e.note("the target is a Cloudflare Pages project, which has its own domain setting")
	}
	if e.to != nil {
		e.noteNeighbours()
	}
	e.notePointers()
	if e.arrives() && isWildcard(e.to.Name) {
		e.note("every name below %s without a record of its own answers with this record", parent(e.to.Name))
	}
	if wildcard := e.left(); wildcard != "" {
		e.note("names below %s are no longer answered by %s", e.to.Name, wildcard)
	}
	if e.from == nil && z.Quota != nil && z.Used*100 >= *z.Quota*85 {
		e.note("%s uses %d of %d records", z.Name, z.Used, *z.Quota)
	}
	e.noteUndo()
	e.note("a change made at Cloudflare between this check and the write is not detected")
}

// noteSilent names the hosts that may dial a name whose answer changes.
func (e *examination) noteSilent() {
	if hosts := e.zone.InUse.Silent; len(hosts) > 0 && e.moves() {
		e.note("%s", unsaid(hosts))
	}
}

// unsaid is what is known of hosts whose agents may dial any name.
func unsaid(hosts []string) string {
	return fmt.Sprintf("%s %s not say which address %s; if it is this name %s offline, so update %s first", some(hosts), plural(hosts, "does", "do"),
		plural(hosts, "it dials", "they dial"), plural(hosts, "it goes", "they go"), plural(hosts, "its agent", "their agents"))
}

// noteUndo says when an undo would not simply bring back what was there.
func (e *examination) noteUndo() {
	back := e.zone.Reverse(e.change)
	undo := &examination{zone: e.zone.With(e.change), change: back, from: back.Before, to: back.After, before: e.after, after: e.before}
	switch err := undo.refusal(); {
	case err == nil && e.to == nil:
		e.note("an undo creates the record again; Cloudflare gives it a new id")
	case err == nil:
	case errcode.From(err).Code == errcode.CloudflareRecordLocked:
		e.note("an undo would be refused while a name in use depends on this change")
	default:
		e.note("an undo would be refused: %s", errcode.From(err).Detail)
	}
}

func (e *examination) noteProxy() {
	to, z := e.to, e.zone
	if len(e.before.Answer(to.Name).Addresses) > 0 && getsProxied(e.before, e.after, to.Name) {
		e.note("Cloudflare's proxy passes HTTP and HTTPS only; SSH, mail and other services on this name stop")
	}
	if to.Proxied && strings.Count(to.Name, ".") > strings.Count(z.Name, ".")+1 {
		e.note("Cloudflare's included certificate covers one level below %s, so browsers warn on %s", z.Name, to.Name)
	}
	if to.Proxied && z.Paused {
		e.note("%s is paused at Cloudflare; until it is resumed this record answers as DNS only", z.Name)
	}
	if a := e.after.Answer(to.Name); e.from != nil && e.from.Proxied && !a.Proxied {
		shown := e.before.shown()
		for _, address := range a.Addresses {
			if names := shown[address]; len(names) > 0 {
				e.note("%s is public already through %s", address, some(names))
			}
		}
	}
}

// moves reports whether a name that answers now would answer something else,
// or with the proxy.
func (e *examination) moves() bool {
	moved := func(name string) bool {
		before := e.before.Answer(name)
		return before.given() && (!before.same(e.after.Answer(name)) || getsProxied(e.before, e.after, name))
	}
	return e.left() != "" || e.to != nil && moved(e.to.Name) ||
		slices.ContainsFunc(e.zone.Records, func(r Record) bool { return moved(r.Name) })
}

// left is the wildcard that would no longer answer the names below the new
// record's, "" when there is none.
func (e *examination) left() string {
	if !e.arrives() || isWildcard(e.to.Name) || e.before.delegated(e.to.Name) != "" {
		return ""
	}
	name := "?." + e.to.Name // no record can have it
	was, _ := e.before.source(name)
	if is, _ := e.after.source(name); is == was {
		return ""
	}
	return was
}

// noteCaches says how long resolvers keep what they were told before.
func (e *examination) noteCaches() {
	from, to := e.visible()
	old := 0
	if from != nil && e.changed() {
		old = from.seconds()
	}
	if to != nil && e.arrives() {
		known, kind := false, to.Type
		_, list := e.before.source(to.Name)
		for _, r := range list {
			// Whoever asks for an address is answered with a CNAME as well.
			if r.Type == kind || isAddress(r.Type) && isAddress(kind) && (r.Type == "CNAME" || kind == "CNAME") {
				known, old = true, max(old, r.seconds())
			}
		}
		if !known {
			e.note(`resolvers that asked for the name before can keep "no such name" for up to 30 minutes`)
		}
	}
	if old > 0 {
		e.note("resolvers can keep the old answer for up to %s", span(old))
	}
}

// seconds is how long a resolver keeps the record.
func (r Record) seconds() int {
	if r.ttl() == 1 {
		return 300
	}
	return r.TTL
}

// span writes seconds in the largest unit that they fill.
func span(seconds int) string {
	for _, unit := range []struct {
		size int
		name string
	}{{24 * 60 * 60, "day"}, {60 * 60, "hour"}, {60, "minute"}} {
		switch n := seconds / unit.size; {
		case seconds%unit.size != 0:
		case n == 1:
			return "1 " + unit.name
		default:
			return fmt.Sprintf("%d %ss", n, unit.name)
		}
	}
	return fmt.Sprintf("%d seconds", seconds)
}

// externalDNS reports whether external-dns keeps a record that the change
// touches. It marks one with a text on its name, or on that name with the kind
// before it, such as a-www.example.com.
func (e *examination) externalDNS() bool {
	for _, r := range []*Record{e.from, e.to} {
		if r == nil {
			continue
		}
		for _, name := range []string{r.Name, strings.ToLower(r.Type) + "-" + r.Name} {
			for _, mark := range e.before.names[name] {
				if strings.Contains(mark.text(), "heritage=external-dns") {
					return true
				}
			}
		}
	}
	return false
}

// noteNeighbours says what the record meets on its name and above it.
func (e *examination) noteNeighbours() {
	proxied, bare, cname, others := false, false, false, false
	for _, r := range e.after.names[e.to.Name] {
		switch {
		case r.Type == "CNAME":
			cname = !r.Proxied
		case isAddress(r.Type):
			proxied, bare = proxied || r.Proxied, bare || !r.Proxied
		default:
			others = true
		}
	}
	if e.changed() && isAddress(e.to.Type) && proxied && bare {
		e.note("Cloudflare treats all addresses of this name as proxied when one is")
	}
	if e.changed() && cname && others && e.to.Name != e.zone.Name {
		e.note("resolvers follow the CNAME and never see the other records of this name")
	}
	if by := e.after.HiddenBy(*e.to); by != "" {
		e.note("%s is delegated to other name servers, so this record does not answer", by)
	}
}

// notePointers names the CNAME records whose answer changes with this name.
// Those that would stop answering fail a guard.
func (e *examination) notePointers() {
	var names []string
	for _, r := range e.others {
		if r.Type != "CNAME" || !e.answersHere(r) {
			continue
		}
		before, after := e.before.Answer(r.Name), e.after.Answer(r.Name)
		if after.given() && (before.Proxied != after.Proxied || !before.same(after)) {
			names = append(names, r.Name)
		}
	}
	if names = sorted(names); len(names) > 0 {
		e.note("%s %s to this name and %s with it", some(names), plural(names, "points", "point"), plural(names, "changes", "change"))
	}
}
