package records

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/platform/subnets"
)

const (
	// maxNameServers is how many NS records Cloudflare takes on one name.
	maxNameServers = 10
	// PanelModule is the source of the panel's own name among the names in use.
	PanelModule = "panel"
)

// The targets Cloudflare does not proxy: those that mail and certificate
// services look up.
var (
	notProxied      = []string{"dkim2.mcsv.net", "dkim3.mcsv.net", "zmverify.zoho.com", "dkim.infusionmail.com", "dkim.amazonses.com"}
	notProxiedBelow = []string{"dkim.amazonses.com", "onmicrosoft.com", "dkim.intercom.io", "acm-validations.aws"}
)

// The scopes of a Lock: all of the record, or its value, name, proxy and
// existence, which leaves its TTL and its comment free.
const (
	LockAll   = "all"
	LockValue = "value"
)

// Lock is why a record cannot be changed here.
type Lock struct {
	Scope           string
	Reason          string
	Page, PageTitle string // where it is managed instead, "" when no page does that
}

func (l Lock) refusal() error {
	if l.Page != "" {
		l.Reason += fmt.Sprintf("; managed on the page %q (%s)", l.PageTitle, l.Page)
	}
	return errcode.New(errcode.CloudflareRecordLocked, l.Reason)
}

// Locks are the locks of the records of z, by record id: of those that are
// managed elsewhere, and of those that a name somebody reaches now cannot do
// without.
func Locks(z Zone) map[string]Lock {
	before := NewResolver(z)
	before.asked = map[string]bool{}
	for _, n := range z.InUse.Names {
		before.Answer(n.Name)
	}
	for _, t := range z.TunnelNames {
		before.Answer(t.Name)
	}
	locks := map[string]Lock{}
	for _, r := range z.Records {
		l, ok := z.managed(r)
		// A record on a name that nobody asked for changes none of the answers.
		if c := (Change{Before: &r}); !ok && before.asked[r.Name] {
			l, ok = z.cutOff(before, NewResolver(z.With(c)), c)
		}
		if ok {
			locks[r.ID] = l
		}
	}
	return locks
}

// managed is the lock of a record that something else looks after, or would.
func (z Zone) managed(r Record) (Lock, bool) {
	bounce := "cf-bounce." + z.Name
	switch {
	case r.ReadOnly && r.EmailRouting:
		return Lock{Scope: LockAll, Reason: "Email Routing manages this record; change it at Cloudflare"}, true
	case r.ReadOnly:
		return Lock{Scope: LockAll, Reason: "Cloudflare manages this record"}, true
	case within(r.Name, bounce):
		return Lock{Scope: LockAll, Reason: "Cloudflare manages the names at and below " + bounce}, true
	}
	for _, t := range z.TunnelNames {
		if r.ID != "" && r.ID == t.RecordID || r.Name == t.Name && isAddress(r.Type) {
			return z.tunnelLock(t), true
		}
	}
	return Lock{}, false
}

// tunnelLock is the lock of the record of a tunnel host name.
func (z Zone) tunnelLock(t TunnelName) Lock {
	l := Lock{Scope: LockAll, Reason: t.Name + " is a tunnel host name", Page: "/cloudflare/hostnames", PageTitle: "Hostnames"}
	for _, n := range z.InUse.Names {
		if n.Source == PanelModule && n.Name == t.Name {
			l.Page, l.PageTitle = n.Page, n.PageTitle
		}
	}
	return l
}

// cutOff is the lock against c, which turns before into after, when a name that
// somebody reaches now would lose its address by it, or get behind a proxy that
// its users cannot pass.
func (z Zone) cutOff(before, after *Resolver, c Change) (Lock, bool) {
	const loss = ", and this change would take its address away"
	for _, n := range z.InUse.Names {
		if was := before.Answer(n.Name); !n.Idle && lost(was, after.Answer(n.Name)) {
			advice := n.Advice
			if advice == core.AdviceNewAddress {
				advice = before.newAddress(was, c)
			}
			return usedLock(n, loss, advice), true
		}
	}
	for _, t := range z.TunnelNames {
		// Only the record of this zone leads to the tunnel, whoever answers now.
		if gone(before.Answer(t.Name).Addresses, after.Answer(t.Name).Addresses) {
			l := z.tunnelLock(t)
			l.Scope, l.Reason = LockValue, l.Reason+loss
			return l, true
		}
	}
	for _, n := range z.InUse.Names {
		if n.Direct && !n.Idle && getsProxied(before, after, n.Name) {
			advice := n.Advice
			if advice == core.AdviceNewAddress {
				advice = "" // no address helps against the proxy
			}
			return usedLock(n, ", which cannot pass Cloudflare's proxy", advice), true
		}
	}
	return Lock{}, false
}

// usedLock is the lock of a record that the users of n need: what a change
// would do to them, and what helps.
func usedLock(n core.UsedName, harm, advice string) Lock {
	l := Lock{Scope: LockValue, Reason: n.Name + " is in use by " + n.User + harm, Page: n.Page, PageTitle: n.PageTitle}
	if advice != "" {
		l.Reason += "; " + advice
	}
	return l
}

// newAddress says how a name gets another address while it keeps the one of
// answer, which c would take away, and "" when it cannot.
func (r *Resolver) newAddress(answer Answer, c Change) string {
	copied := func(wildcard string) string {
		return "it comes from " + wildcard + ", so add the same record for the name itself first"
	}
	from, to := c.Before, c.After
	if from == nil || to != nil && to.Name != from.Name && !slices.Contains(answer.IDs, from.ID) {
		// The record that arrives takes the address away, and no copy can stand
		// beside every kind.
		if wildcard, _ := r.source(to.Name); isWildcard(wildcard) && to.Type != "NS" && to.Type != "CNAME" {
			return copied(wildcard)
		}
		return ""
	}
	switch {
	case isWildcard(from.Name):
		return copied(from.Name)
	case from.Type == "CNAME" || from.Type == "NS":
		return "no address can stand beside " + withArticle(from.Type) + " record, so change it at Cloudflare"
	}
	return core.AdviceNewAddress
}

// lost reports whether a name keeps nothing of the answer it has: none of its
// addresses, or none of the name servers that answer in place of the zone's.
func lost(before, after Answer) bool {
	return gone(before.Addresses, after.Addresses) || gone(before.Servers, after.Servers)
}

// gone reports whether nothing is left of what was there. A name server that
// comes out of the proxy is.
func gone(was, is []string) bool {
	return len(was) > 0 && !slices.ContainsFunc(was, func(x string) bool {
		return slices.Contains(is, x) || slices.Contains(is, strings.ReplaceAll(x, behindProxy, ""))
	})
}

// getsProxied reports whether name answers with the proxy after and not
// before. A paused zone makes no difference, since it is resumed one day.
func getsProxied(before, after *Resolver, name string) bool {
	return !before.Answer(name).Proxied && after.Answer(name).Proxied
}

// Report is what a change that is not refused would do besides.
type Report struct {
	Findings []Finding // each fails its guard
	Notes    []string  // lines of the plan
}

// Examine compares what the names of z answer before and after c. It refuses a
// change that must not be made here, and otherwise reports what it hits.
func Examine(z Zone, c Change) (Report, error) {
	e := newExamination(z, c)
	if err := e.refusal(); err != nil {
		return Report{}, err
	}
	e.guards()
	e.notes()
	return e.report, nil
}

// ExamineNames asks the rules on names in use alone about c, which adds a
// record: it refuses c for them, and otherwise gives the sentences of their
// guard and the note on hosts that have not said which name they dial.
func ExamineNames(z Zone, c Change) ([]string, error) {
	if len(z.InUse.Unread) > 0 {
		return nil, Lock{Reason: z.unread()}.refusal()
	}
	var said []string
	if z.Total > MaxRecords {
		// Not all of its records are known, so only the name itself is compared.
		for _, n := range z.InUse.Names {
			switch {
			case n.Name != c.After.Name:
			case n.Idle:
				said = append(said, whyIdle(n))
			default:
				harm := fmt.Sprintf(", and %s holds %d records, too many to see what this change would do to it", z.Name, z.Total)
				return nil, usedLock(n, harm, "").refusal()
			}
		}
		if hosts := z.InUse.Silent; len(hosts) > 0 {
			said = append(said, unsaid(hosts))
		}
		return said, nil
	}
	e := newExamination(z, c)
	if l, ok := z.cutOff(e.before, e.after, c); ok {
		return nil, l.refusal()
	}
	e.usedNames()
	e.noteSilent()
	for _, f := range e.report.Findings {
		said = append(said, f.Message)
	}
	return append(said, e.report.Notes...), nil
}

// Hits are the keys of what c would hit in z, also when it is refused.
func Hits(z Zone, c Change) []string {
	e := newExamination(z, c)
	e.guards()
	keys := []string{}
	for _, f := range e.report.Findings {
		keys = append(keys, f.Keys...)
	}
	return keys
}

// examination is one change on its way through the checks.
type examination struct {
	zone          Zone
	change        Change
	from, to      *Record // the record before and after; nil when there is none
	others        []Record
	before, after *Resolver
	report        Report
}

func newExamination(z Zone, c Change) *examination {
	e := &examination{zone: z, change: c, from: c.Before, to: c.After, before: NewResolver(z), after: NewResolver(z.With(c))}
	for _, r := range z.Records {
		if e.from == nil || r.ID != e.from.ID {
			e.others = append(e.others, r)
		}
	}
	return e
}

// guards finds what fails a guard, in the order of the guards.
func (e *examination) guards() {
	e.mail()
	e.names()
	e.usedNames()
	e.certificates()
	e.origin()
}

// changed reports whether more changes than the TTL and the comment.
func (e *examination) changed() bool {
	return e.from == nil || e.to == nil || e.from.Name != e.to.Name || e.from.Proxied != e.to.Proxied || !e.from.sameValue(*e.to)
}

// visible gives the record before and after, and nil for one that nobody sees
// because other name servers answer for its name.
func (e *examination) visible() (from, to *Record) {
	if e.from != nil && e.before.HiddenBy(*e.from) == "" {
		from = e.from
	}
	if e.to != nil && e.after.HiddenBy(*e.to) == "" {
		to = e.to
	}
	return from, to
}

// answersHere reports whether no other name servers answer for the name of r,
// before the change and after it.
func (e *examination) answersHere(r Record) bool {
	return e.before.HiddenBy(r) == "" && e.after.HiddenBy(r) == ""
}

// arrives reports whether the record is new on its name.
func (e *examination) arrives() bool {
	return e.to != nil && (e.from == nil || e.from.Name != e.to.Name)
}

// refusal is the first reason against the change, nil when there is none.
func (e *examination) refusal() error {
	if _, text := e.zone.Closed(); text != "" {
		return Lock{Reason: text}.refusal()
	}
	if z := e.zone; e.from == nil && z.Total == MaxRecords {
		return Lock{Reason: fmt.Sprintf("%s holds %d records; with one more it would be shown only", z.Name, z.Total)}.refusal()
	}
	for _, r := range []*Record{e.from, e.to} {
		if r == nil {
			continue
		}
		if l, ok := e.zone.managed(*r); ok {
			return l.refusal()
		}
	}
	if l, ok := e.zone.cutOff(e.before, e.after, e.change); ok {
		return l.refusal()
	}
	if q := e.zone.Quota; e.from == nil && q != nil && e.zone.Used >= *q {
		return errcode.New(errcode.CloudflareRecordQuota, fmt.Sprintf("%s holds %d of %d records", e.zone.Name, e.zone.Used, *q))
	}
	if e.from != nil && e.from.Name != e.change.Name {
		return invalid("/name", "the record is named "+e.from.Name+" now")
	}
	if e.to != nil && e.changed() {
		return e.misfit()
	}
	return nil
}

// misfit refuses a record that Cloudflare would not take or that would do
// nothing.
func (e *examination) misfit() error {
	to, name := e.to, "/name"
	if e.from != nil {
		name = "/newName"
	}
	if !within(to.Name, e.zone.Name) {
		return invalid(name, to.Name+" is not in "+e.zone.Name)
	}
	if err := e.excluded(name); err != nil {
		return err
	}
	if to.Type == "CNAME" && to.Content == to.Name {
		return invalid("/content", "a CNAME record cannot point to its own name")
	}
	if e.change.Undo {
		return nil // it stood there as it is
	}
	if to.Type == "NS" && to.Name == e.zone.Name && e.arrives() {
		return invalid(name, "Cloudflare ignores NS records on the domain itself")
	}
	if e.unproxiable() {
		return invalid("/proxied", "Cloudflare cannot proxy "+to.Content)
	}
	return nil
}

// unproxiable reports whether the proxy is asked for where Cloudflare refuses
// it. For the value the record has now that is what it answered, for another
// one it follows from the value. Private routing reaches private addresses.
func (e *examination) unproxiable() bool {
	switch {
	case !e.to.Proxied || e.to.PrivateRouting:
		return false
	case e.from != nil && e.from.sameValue(*e.to):
		return !e.from.Proxied && !e.from.Proxiable
	}
	return !proxiable(e.to.Content)
}

// excluded refuses a record that another one keeps off its name, which the
// input field at path holds.
func (e *examination) excluded(path string) error {
	nameServers := 0
	for _, r := range e.after.names[e.to.Name] {
		stood := slices.Contains(e.change.Beside, r.ID)
		switch {
		case r.ID == e.to.ID:
		// An NS record can come over what stands there, but no address beside it.
		case e.arrives() && (!stood || isAddress(e.to.Type)) && excludes(r.Type, e.to.Type, e.to.Name == e.zone.Name):
			return invalid(path, fmt.Sprintf("%s has %s record; delete it or change it first", e.to.Name, withArticle(r.Type)))
		case r.Type == e.to.Type && r.sameValue(*e.to):
			if !e.arrives() {
				path = changedField(*e.from, *e.to)
			}
			return invalid(path, "the same record exists already")
		case r.Type == "NS":
			nameServers++
		}
	}
	if e.arrives() && e.to.Type == "NS" && nameServers >= maxNameServers {
		return invalid(path, fmt.Sprintf("%s has %d NS records already, and Cloudflare takes no more", e.to.Name, nameServers))
	}
	return nil
}

// changedField is the input field of the first part of the value in which the
// records differ. The members of a request have the names of the input fields.
func changedField(from, to Record) string {
	was, is := from.value(), to.value()
	if data, ok := is["data"].(map[string]any); ok {
		is = data
		was, _ = was["data"].(map[string]any)
	}
	for _, field := range []string{"content", "target", "port", "weight", "value", "tag", "flags"} {
		if was[field] != is[field] {
			return "/" + field
		}
	}
	return "/priority"
}

// excludes reports whether records of the kinds a and b cannot share a name.
// NS records on the domain itself are ignored and exclude nothing.
func excludes(a, b string, domain bool) bool {
	either := func(kind string) bool { return a == kind || b == kind }
	if either("NS") {
		return a != b && !either("DS") && !domain
	}
	return either("CNAME") && isAddress(a) && isAddress(b)
}

// proxiable reports whether Cloudflare proxies an address or a target.
func proxiable(value string) bool {
	if a, err := netip.ParseAddr(value); err == nil {
		return subnets.Public(a)
	}
	return !slices.Contains(notProxied, value) &&
		!slices.ContainsFunc(notProxiedBelow, func(name string) bool { return below(value, name) })
}

// withArticle puts "a" or "an" before the name of a kind, as it is spoken.
func withArticle(kind string) string {
	if kind == "NS" || strings.ContainsAny(kind[:1], "AHMOS") {
		return "an " + kind
	}
	return "a " + kind
}

// some names the first three of list in a sentence and counts the others.
func some(list []string) string {
	const most = 3
	if n := len(list) - most; n > 0 {
		return fmt.Sprintf("%s and %d more", strings.Join(list[:most], ", "), n)
	}
	last := len(list) - 1
	if last == 0 {
		return list[0]
	}
	return strings.Join(list[:last], ", ") + " and " + list[last]
}

// plural is the word that goes with the names of list.
func plural(list []string, one, more string) string {
	if len(list) == 1 {
		return one
	}
	return more
}
