package controller

import (
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/darkraise/darkpanel/internal/modules/monitors/check"
)

// What a message says reaches third parties, and what an alert says everybody who may read its host or its monitor. So
// neither holds an address or an expected text, and one about a monitor does not name the host that checks it.

const (
	maxName   = 64 // characters of the name of a host
	maxDetail = 90 // characters of an alert's detail
	maxListed = 20 // names in a message about many monitors
)

// title is the heading of an alert of kind about name, a monitor or a host that checks, which is "" for the monitors
// that none checks. level is the alert's, and left are the seconds until the monitor's certificate ends.
func title(kind, level, name string, firing bool, left int64) string {
	switch {
	case kind == alertDown && firing && level != "":
		return name + " has no valid certificate"
	case kind == alertDown && firing:
		return name + " is down"
	case kind == alertDown:
		return name + " is up again"
	case kind == alertCertificate && !firing:
		return "The certificate of " + name + " was renewed"
	case kind == alertCertificate && (level == levelEnded || left <= 0):
		return "The certificate of " + name + " has ended"
	case kind == alertCertificate && left < day:
		return fmt.Sprintf("The certificate of %s ends in %s", name, count(int((left+hour-1)/hour), "hour"))
	case kind == alertCertificate:
		return fmt.Sprintf("The certificate of %s ends in %s", name, count(int((left+day/2)/day), "day"))
	case kind == alertCutOff && firing:
		return check.Sentence(level, check.Words{Place: name})
	case kind == alertCutOff:
		return name + " reaches its monitors again"
	case name == "" && firing:
		return "Monitors have no host that checks them"
	case name == "":
		return "Every monitor has a host that checks it again"
	case firing:
		return "Monitors checked from " + name + " get no result"
	}
	return "The monitors checked from " + name + " get results again"
}

// failure is why k went down, as its alert says it.
func (k *known) failure() string {
	return check.Sentence(check.Reason(k.reason), check.Words{TimeoutSeconds: k.detailStatus, Status: k.detailStatus, Fault: k.detailFault})
}

// downBody says what is wrong with k, whose alert is a.
func (a *alert) downBody(k *known) string {
	body := fmt.Sprintf("%s has not passed a check since %s: %s.", k.Name, utc(a.since), a.detail)
	if a.level == check.IncompleteChain {
		body += fmt.Sprintf(" If it is %s's own certificate, most browsers still accept it, while other programs do not.", k.Name)
	}
	if k.alone {
		body += " The connection of the host that checks it can also be the cause: no other monitor there can tell."
	}
	return body
}

// cutTexts say, for each scope that a host can be cut off from, what does not answer there and why that is likely.
var cutTexts = map[string]struct{ targets, fail, cause, detail string }{
	check.CutAll:          {"addresses", "answers", "its network connection", "Its network connection is the likely cause"},
	check.CutPublic:       {"internet addresses", "answers", "its internet connection", "Its internet connection is the likely cause"},
	check.CutAllIPv4:      {"IPv4 addresses", "answers", "its IPv4 connection", "Its IPv4 connection is the likely cause"},
	check.CutAllIPv6:      {"IPv6 addresses", "answers", "its IPv6 connection", "Its IPv6 connection is the likely cause"},
	check.CutPublicIPv4:   {"internet addresses of IPv4", "answers", "its IPv4 connection to the internet", "Its IPv4 connection to the internet is the likely cause"},
	check.CutPublicIPv6:   {"internet addresses of IPv6", "answers", "its IPv6 connection to the internet", "Its IPv6 connection to the internet is the likely cause"},
	check.CutTailnet:      {"tailnet addresses", "answers", "its Tailscale connection", "Its Tailscale connection is the likely cause"},
	check.CutNames:        {"names", "can be looked up", "its resolver", "Its resolver is the likely cause"},
	check.CutPublicNames:  {"internet names", "can be looked up", "its internet connection, its resolver or their domain", "Its internet connection or its resolver is the likely cause"},
	check.CutTailnetNames: {"tailnet names", "can be looked up", "its Tailscale connection", "Its Tailscale connection is the likely cause"},
}

// cutBody says that the host name reaches none of n targets of scope.
func cutBody(scope, name string, n int) string {
	t, number := cutTexts[scope], ""
	if n > 1 {
		number = fmt.Sprintf("%d ", n)
	}
	return fmt.Sprintf("None of the %s%s checked from %s %s, so %s is the likely cause. Their monitors count as not measured until one answers.",
		number, t.targets, name, t.fail, t.cause)
}

// cause says why the monitors that the host name checks have no result, or those that lost such a host, of which there
// can be several. A long name is cut so that it fits in a detail.
func cause(reason, name string) string {
	if reason == check.PlaceGone {
		return "each has lost the host that checked it"
	}
	text := check.Sentence(reason, check.Words{Place: name})
	if over := utf8.RuneCountInString(text) - maxDetail; over > 0 {
		short := []rune(name)
		text = check.Sentence(reason, check.Words{Place: string(short[:len(short)-over])})
	}
	return text
}

// silentBody says that n monitors of the host name, "" for those that lost theirs, have had no result for long, and why.
func silentBody(name, why string, n int) string {
	switch {
	case name != "" && n == 1:
		return fmt.Sprintf("1 monitor has had none for %s: %s.", span(noResultAfter), why)
	case name != "":
		return fmt.Sprintf("%d monitors have had none for %s: %s.", n, span(noResultAfter), why)
	case n == 1:
		return "1 monitor has lost the host that checked it. Choose another one for it."
	}
	return fmt.Sprintf("%d monitors have lost the host that checked them. Choose another one for each.", n)
}

// upBody says since when a monitor passes again.
func (a *alert) upBody() string {
	return fmt.Sprintf("%s passed again at %s UTC, after %s.", a.name, time.Unix(a.since, 0).UTC().Format("15:04"), span(a.since-a.fired))
}

// gapBody says how long an alert about a host fired.
func (a *alert) gapBody() string {
	return fmt.Sprintf("The gap in the measurements lasted %s.", span(a.since-a.fired))
}

// manyTitle is the heading of a message about n monitors, the certificates of ended of which have ended.
func manyTitle(kind string, firing bool, n, ended int) string {
	switch {
	case kind == alertDown && firing:
		return fmt.Sprintf("%d monitors are down", n)
	case kind == alertDown:
		return fmt.Sprintf("%d monitors are up again", n)
	case !firing:
		return fmt.Sprintf("The certificates of %d monitors were renewed", n)
	case ended == n:
		return fmt.Sprintf("The certificates of %d monitors have ended", n)
	case ended > 0:
		return fmt.Sprintf("The certificates of %d monitors end soon or have ended", n)
	}
	return fmt.Sprintf("The certificates of %d monitors end soon", n)
}

// sentence lets text, a detail, begin with a capital letter, unless it begins with host, which can have been cut.
func sentence(text, host string) string {
	if first, _, _ := strings.Cut(text, " "); text == "" || strings.HasPrefix(host, first) {
		return text
	}
	r, size := utf8.DecodeRuneInString(text)
	return string(unicode.ToUpper(r)) + text[size:]
}

// utc is a stored time as a message names it.
func utc(at int64) string { return time.Unix(at, 0).UTC().Format("2006-01-02 15:04") + " UTC" }

// span is a time in words, to the minute and in two units at most.
func span(seconds int64) string {
	var parts []string
	for _, unit := range []struct {
		seconds int64
		noun    string
	}{{day, "day"}, {hour, "hour"}, {60, "minute"}} {
		if n := seconds / unit.seconds; n > 0 && len(parts) < 2 {
			parts, seconds = append(parts, count(int(n), unit.noun)), seconds%unit.seconds
		}
	}
	if parts == nil {
		return "less than a minute"
	}
	return strings.Join(parts, " ")
}

// plain is the name of a host on one line, cut to maxName characters.
func plain(name string) string {
	runes := []rune(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, name))
	return string(runes[:min(len(runes), maxName)])
}
