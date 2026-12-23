package records

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
)

// The guards of a change, in the order a plan names them. An admin may
// override each.
const (
	GuardMail         = "cloudflare.mail"
	GuardNames        = "cloudflare.names"
	GuardCertificates = "cloudflare.certificates"
	GuardOrigin       = "cloudflare.origin"
)

// letsEncrypt is the authority that Nginx Proxy Manager and DERP servers get
// their certificates from.
const letsEncrypt = "letsencrypt.org"

// Finding is something else that a change hits.
type Finding struct {
	Guard string
	// Keys name the guard, the kind of the finding and what is hit. They are
	// stored with a change, and its undo may hit nothing else. So two harms that
	// a person weighs differently have different keys, and one that is written
	// differently in a later version makes older undos fail.
	Keys    []string
	Message string // one or more sentences
}

// Guards are the guards that fail, each with the messages of all its findings,
// which stand together.
func (r Report) Guards() []core.Guard {
	var list []core.Guard
	for _, f := range r.Findings {
		if last := len(list) - 1; last >= 0 && list[last].ID == f.Guard {
			list[last].Message += " " + f.Message
			continue
		}
		list = append(list, core.Guard{ID: f.Guard, Message: f.Message})
	}
	return list
}

func (e *examination) find(guard, kind, message string, hit ...string) {
	f := Finding{Guard: guard, Message: message}
	for _, h := range hit {
		f.Keys = append(f.Keys, guard+"/"+kind+"/"+h)
	}
	e.report.Findings = append(e.report.Findings, f)
}

// silences reports whether name has an answer now and none afterwards.
func (e *examination) silences(name string) bool {
	return e.before.Answer(name).given() && !e.after.Answer(name).given()
}

func (e *examination) mail() {
	from, to := e.visible()
	// The host "." says that the domain takes no mail.
	if from != nil && from.Type == "MX" && from.Content != "." && !e.after.has(from.Name, "MX") {
		e.find(GuardMail, "last", "After this "+from.Name+" has no MX record, so mail to it can be refused.", from.Name)
	}
	e.targets()
	if from != nil && e.changed() {
		if domain := senderOf(*from); domain != "" {
			e.find(GuardMail, "sender", "This record tells receivers who may send mail for "+domain+".", from.Name)
		}
	}
	if to != nil && isSPF(*to) {
		if n := e.after.countSPF(to.Name); n > 1 && n > e.before.countSPF(to.Name) {
			e.find(GuardMail, "spf", fmt.Sprintf("%s would have %d SPF records, and receivers then treat SPF as failed. Put them into one.", to.Name, n), to.Name)
		}
	}
	if from != nil && to != nil && e.changed() && from.Type == "MX" && below(from.Content, "mx.cloudflare.net") {
		e.find(GuardMail, "routing",
			"This record belongs to Email Routing, which is unlocked. Cloudflare deletes it when Email Routing is switched off.", from.Name)
	}
}

// targets finds the hosts that MX and SRV records point to and that would
// answer something else.
func (e *examination) targets() {
	type host struct{ kind, name string }
	users := map[host][]string{}
	for _, r := range e.others {
		if t := r.target(); t != "" && e.before.HiddenBy(r) == "" {
			users[host{r.Type, t}] = append(users[host{r.Type, t}], r.Name)
		}
	}
	byKind := func(a, b host) int { return cmp.Or(cmp.Compare(a.kind, b.kind), cmp.Compare(a.name, b.name)) }
	for _, h := range slices.SortedFunc(maps.Keys(users), byKind) {
		names := sorted(users[h])
		role, through := " receives the mail of ", "no mail"
		if h.kind == "SRV" {
			role, through = " serves ", "HTTP and HTTPS only"
		}
		before, after := e.before.Answer(h.name), e.after.Answer(h.name)
		kind, harm := "target-moved", ""
		switch {
		case e.silences(h.name):
			kind, harm = "target-gone", "would have no address"
		case getsProxied(e.before, e.after, h.name):
			kind, harm = "target-proxied", "would be behind Cloudflare's proxy, which passes "+through
		case !before.given() || before.same(after):
			continue
		case len(after.Servers) > 0:
			harm = "would be left to the name " + plural(after.Servers, "server ", "servers ") + some(after.Servers)
		case len(before.Servers) > 0:
			harm = "would no longer be answered by " + some(before.Servers)
		default:
			harm = "would answer another address"
		}
		var hit []string
		for _, name := range names {
			hit = append(hit, name+"/"+h.name)
		}
		e.find(GuardMail, kind, h.name+role+some(names)+" and "+harm+".", hit...)
	}
}

// target is the host an MX or SRV record points to, "" for another kind.
func (r Record) target() string {
	switch {
	case r.Type == "MX":
		return r.Content
	case r.SRV != nil:
		return r.SRV.Target
	}
	return ""
}

// senderOf is the domain whose senders a record is about, "" when it is no
// SPF, DMARC or DKIM record. The last two go by their names, whatever their
// kind: a mail provider can hold them behind a CNAME or an NS record.
func senderOf(r Record) string {
	if isSPF(r) {
		return r.Name
	}
	if domain, ok := strings.CutPrefix(r.Name, "_dmarc."); ok {
		return domain
	}
	_, domain, _ := strings.Cut("."+r.Name, "._domainkey.")
	return domain
}

func isSPF(r Record) bool {
	version, _, _ := strings.Cut(r.text(), " ")
	return strings.EqualFold(version, "v=spf1")
}

func (r *Resolver) countSPF(name string) int {
	n := 0
	for _, rec := range r.names[name] {
		if isSPF(*rec) {
			n++
		}
	}
	return n
}

// text is the text of a TXT record as its readers take it, the strings joined.
func (r Record) text() string {
	if list, ok := readStrings(r.Content); ok {
		return strings.Join(list, "")
	}
	return r.Content
}

func (e *examination) names() {
	for _, name := range []string{e.zone.Name, "www." + e.zone.Name} {
		if e.silences(name) {
			e.find(GuardNames, "visitors", "Visitors of "+name+" get no answer after this.", name)
		}
	}
	if from, _ := e.visible(); from != nil && e.changed() && isWildcard(from.Name) {
		e.find(GuardNames, "wildcard", "Every name below "+parent(from.Name)+" without a record of its own is affected.", from.Name)
	}
	e.delegations()
	var silent []string
	for _, r := range e.others {
		if r.Type == "CNAME" && e.answersHere(r) && e.silences(r.Name) {
			silent = append(silent, r.Name)
		}
	}
	if silent = sorted(silent); len(silent) > 0 {
		e.find(GuardNames, "pointer", some(silent)+plural(silent, " points", " point")+" to this name and would stop answering.", silent...)
	}
	if e.to != nil && e.before.delegated(e.to.Name) == "" && e.silences(e.to.Name) {
		if wildcard, _ := e.before.source(e.to.Name); wildcard != e.to.Name {
			e.find(GuardNames, "leaves", fmt.Sprintf("%s is answered by %s today. With this record it has no address.", e.to.Name, wildcard), e.to.Name)
		}
	}
}

// delegations finds the names whose records a delegation takes away, and those
// whose records come back when it goes.
func (e *examination) delegations() {
	// The names, by the delegated name at or above them.
	gone, back := map[string][]string{}, map[string][]string{}
	for _, r := range e.others {
		if e.before.delegated(r.Name) == e.after.delegated(r.Name) {
			continue
		}
		switch was, is := e.before.HiddenBy(r), e.after.HiddenBy(r); {
		case was == "" && is != "":
			gone[is] = append(gone[is], r.Name)
		case was != "" && is == "":
			back[was] = append(back[was], r.Name)
		}
	}
	find := func(names map[string][]string, one, more, how string) {
		for _, by := range slices.Sorted(maps.Keys(names)) {
			list := sorted(names[by])
			e.find(GuardNames, "delegation", fmt.Sprintf("%d %s at or below %s %s from here%s: %s.",
				len(list), plural(list, "name", "names"), by, plural(list, one, more), how, some(list)), list...)
		}
	}
	find(gone, "stops answering", "stop answering", "")
	find(back, "answers", "answer", " again")
}

// usedNames finds what the change does to names in use without a refusal:
// those that keep an address, those that nobody reaches now, and the panel's
// behind the proxy.
func (e *examination) usedNames() {
	found := map[string]bool{}
	for _, n := range e.zone.InUse.Names {
		// One name can be in the list for several users of the same source.
		find := func(kind, message string) {
			if who := n.Name + "/" + n.Source; !found[kind+who] {
				found[kind+who] = true
				e.find(GuardNames, kind, message, who)
			}
		}
		before, after := e.before.Answer(n.Name), e.after.Answer(n.Name)
		if n.Idle && (lost(before, after) || n.Direct && getsProxied(e.before, e.after, n.Name)) {
			find("idle", whyIdle(n))
		}
		if harm := parted(before, after); harm != "" && !n.Idle {
			find("used", n.Name+" is in use by "+n.User+". "+harm)
		}
		if n.Source == PanelModule && getsProxied(e.before, e.after, n.Name) {
			find("proxied", "The panel would see Cloudflare's addresses instead of its visitors', and its sign-in limit counts by address.")
		}
	}
}

// parted says what changes for a name that keeps a part of its answer, "" when
// it keeps all of it and gets nothing more.
func parted(before, after Answer) string {
	switch gone, away := without(before.Addresses, after.Addresses), without(before.Servers, after.Servers); {
	case len(before.Addresses) > 0 && len(without(after.Addresses, before.Addresses)) > 0:
		return "Part of its visitors would go to the new address."
	case len(before.Servers) > 0 && len(without(after.Servers, before.Servers)) > 0:
		return "Part of its visitors would be answered by the new name server."
	case len(gone) > 0:
		return "It would no longer answer " + some(gone) + "."
	case len(away) > 0:
		return "It would no longer be answered by " + some(away) + "."
	}
	return ""
}

// whyIdle says what still counts on a name that nobody reaches now.
func whyIdle(n core.UsedName) string {
	switch {
	case n.User == core.NewAgents:
		return "New agents are told to dial " + n.Name + " (--agent-advertise)."
	case n.Source == core.ModuleIDCore:
		return n.Name + " is in use by " + n.User + ", now offline. An agent comes back only when this name leads to this controller."
	}
	return n.Name + " belongs to " + n.User + ", which Darkpanel does not reach there now."
}

func (e *examination) certificates() {
	from, to := e.visible()
	var names []string
	for _, r := range []*Record{from, to} {
		if r != nil && r.Type == "CAA" {
			names = append(names, r.Name)
		}
	}
	for _, name := range sorted(names) {
		barred := func(wildcard bool) bool {
			return permits(e.before.authorities(name), wildcard) && !permits(e.after.authorities(name), wildcard)
		}
		switch {
		case barred(false):
			e.find(GuardCertificates, "issue", "No CAA record for "+name+" would allow "+letsEncrypt+
				". Certificates that Nginx Proxy Manager and DERP servers renew can then fail."+
				" Cloudflare adds it by itself only while its Universal SSL is on.", name)
		case barred(true):
			e.find(GuardCertificates, "issuewild", "Wildcard certificates of "+name+" from "+letsEncrypt+" can then no longer be renewed.", name)
		}
	}
}

// authorities are the CAA records that count for name: its own, or else those
// of the nearest name above it that has some.
func (r *Resolver) authorities(name string) []*Record {
	list := r.of(name, "CAA")
	for len(list) == 0 && below(name, r.zone) {
		name = parent(name)
		list = r.of(name, "CAA")
	}
	return list
}

// permits reports whether CAA records let Let's Encrypt issue a certificate by
// the method that Nginx Proxy Manager uses: http-01, or dns-01 for a wildcard.
// For that the entries for wildcards count, if there are any, and not the
// others. Without an entry every authority may issue.
func permits(list []*Record, wildcard bool) bool {
	method, values := "http-01", entries(list, "issue")
	if wildcard {
		method = "dns-01"
		if own := entries(list, "issuewild"); len(own) > 0 {
			values = own
		}
	}
	return len(values) == 0 || slices.ContainsFunc(values, func(v string) bool { return allows(v, method) })
}

func entries(list []*Record, tag string) []string {
	var values []string
	for _, r := range list {
		if r.CAA != nil && strings.EqualFold(r.CAA.Tag, tag) {
			values = append(values, r.CAA.Value)
		}
	}
	return values
}

// allows reports whether a CAA entry lets Let's Encrypt issue by method. One
// for a certain account does not count, since nobody here knows whose it is.
func allows(value, method string) bool {
	part := strings.Split(value, ";")
	if !strings.EqualFold(strings.TrimSpace(part[0]), letsEncrypt) {
		return false
	}
	for _, p := range part[1:] {
		name, v, _ := strings.Cut(p, "=")
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "accounturi":
			return false
		case "validationmethods":
			methods := strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' })
			if !slices.Contains(methods, method) {
				return false
			}
		}
	}
	return true
}

// origin finds the addresses that stand behind the proxy now, and nowhere
// else, and would be shown.
func (e *examination) origin() {
	before, after := e.before.shown(), e.after.shown()
	var bare, hit []string
	for _, address := range slices.Sorted(maps.Keys(after)) {
		if len(before[address]) > 0 {
			continue
		}
		var holders []string
		for _, r := range e.zone.Records {
			if isAddress(r.Type) && r.Content == address && e.before.Answer(r.Name).ThroughProxy {
				holders = append(holders, address+"/"+r.Name)
			}
		}
		if len(holders) > 0 {
			bare, hit = append(bare, address), append(hit, sorted(holders)...)
		}
	}
	if len(bare) == 0 {
		return
	}
	f := Finding{Guard: GuardOrigin, Message: fmt.Sprintf("%s %s public. An undo cannot hide %s again.",
		some(bare), plural(bare, "becomes", "become"), plural(bare, "it", "them"))}
	for _, h := range hit {
		f.Keys = append(f.Keys, GuardOrigin+"/"+h)
	}
	e.report.Findings = append(e.report.Findings, f)
}

// shown lists the addresses, and the targets outside the zone, that anybody
// can look up, each with what gives it away.
func (r *Resolver) shown() map[string][]string {
	list := map[string][]string{}
	for name, records := range r.names {
		for _, rec := range records {
			var a Answer
			by := name
			switch {
			case r.HiddenBy(*rec) != "":
			case isAddress(rec.Type):
				if a = r.Answer(name); a.HiddenBy != "" {
					// The address of a name server, handed out with the delegation.
					a.Addresses = []string{rec.Content}
				} else if a.Proxied {
					continue
				}
			case rec.target() != "":
				// Mail and other services do not pass the proxy. For their host
				// Cloudflare answers a name of its own, such as
				// _dc-mx.1a2b.example.com, which has the address.
				if a = r.Answer(rec.target()); !a.Proxied {
					continue
				}
				by = "the " + rec.Type + " record of " + name
			}
			for _, address := range a.Addresses {
				list[address] = append(list[address], by)
			}
		}
	}
	for address, names := range list {
		list[address] = sorted(names)
	}
	return list
}

// without lists what of a is not in b.
func without(a, b []string) []string {
	var list []string
	for _, x := range a {
		if !slices.Contains(b, x) {
			list = append(list, x)
		}
	}
	return list
}

func isWildcard(name string) bool { return strings.HasPrefix(name, "*.") }

// sorted is list in order and without repetitions.
func sorted(list []string) []string {
	slices.Sort(list)
	return slices.Compact(list)
}
