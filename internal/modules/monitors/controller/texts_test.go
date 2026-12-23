package controller

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/monitors/check"
)

// TestTexts makes every message there is. None holds the address or the expected text of a monitor, and one about a
// monitor does not name the host that checks it.
func TestTexts(t *testing.T) {
	const host, address, text = "checker-with-a-name-of-sixty-three-characters-0123456789-abcdef", "s3cret.example.com", "w0rd"
	now := moment(0).Unix()
	watched := func(name, state string) known {
		return known{place: host, monitor: monitor{n: 1, id: name, Definition: Definition{Name: name, Kind: check.KindHTTP, Target: "https://" + address + "/p4th?t0ken",
			ExpectText: text, Severity: core.SeverityCritical, PlaceID: "h1", IntervalSeconds: 60, TimeoutSeconds: 10}}, trace: &trace{},
			standing: standing{state: state, since: now - 1000, checkedAt: now - 2000, countsUntil: now - 1000, address: "203.0.113.7", network: "public"}}
	}
	secrets := []string{address, "p4th", "t0ken", text, "203.0.113.7", "https:"}
	messages, details := 0, map[string]bool{}
	// told follows the alerts of list twice, for what fires and once cured has changed it for what ends, and holds the texts
	// to the rules. It answers those of the first time.
	told := func(what string, names bool, list []known, cuts map[string]cut, cured func(k *known)) (first []message) {
		t.Helper()
		b := &board{alerts: map[alertKey]*alert{}}
		s := &service{}
		s.begin(now - 10000)
		for _, firing := range []bool{true, false} {
			p := &peers{cuts: cuts, back: !firing}
			for i := range list {
				if k := &list[i]; k.pausedAt == 0 {
					p.list = append(p.list, k)
				}
			}
			if err := s.follow(b, list, map[string]*peers{list[0].PlaceID: p}, func() (map[string]bool, error) { return nil, nil }, now); err != nil {
				t.Fatal(err)
			}
			if len(b.due) == 0 {
				t.Fatalf("%s makes no message, firing %t", what, firing)
			}
			all := [][]message{b.due}
			for _, m := range b.due {
				all = append(all, []message{m})
			}
			for _, group := range all {
				e := tell(group, now)
				messages++
				for _, secret := range secrets {
					if strings.Contains(e.Title+e.Body+e.DedupeKey, secret) {
						t.Errorf("%s says %q, %q", what, e.Title, e.Body)
					}
				}
				if strings.Contains(e.Title+e.Body, host[:20]) != names {
					t.Errorf("%s names its host: %t, %q, %q", what, !names, e.Title, e.Body)
				}
				if e.Title == "" || strings.Contains(e.Title+" "+e.Body, "  ") || !strings.HasSuffix(e.Body, ".") || strings.Contains(e.Body, "..") || strings.Contains(e.Title+e.Body, "%!") {
					t.Errorf("%s reads %q, %q", what, e.Title, e.Body)
				}
			}
			for _, a := range b.alerts {
				if n := utf8.RuneCountInString(a.detail); n == 0 || n > 90 {
					t.Errorf("%s has a detail of %d characters: %q", what, n, a.detail)
				}
				details[a.detail] = true
			}
			if firing {
				first = slices.Clone(b.due)
			}
			b.due, cuts = nil, nil
			for i := range list {
				list[i].checkedAt, list[i].countsUntil = now, now+180
				cured(&list[i])
			}
		}
		return first
	}
	up := func(k *known) { k.state, k.settled, k.since = stateUp, stateUp, now }

	down := func(reason, fault string, alone bool) known {
		k := watched("shop", stateDown)
		k.settled, k.reason, k.detailStatus, k.detailFault, k.alone = stateDown, check.Number(reason), 503, fault, alone
		return k
	}
	for n := 1; check.Reason(n) != ""; n++ {
		reason := check.Reason(n)
		switch check.Outcome(reason) {
		case check.Failed:
			told(reason, false, []known{down(reason, "", false)}, nil, up)
			told(reason+" alone", false, []known{down(reason, "", true)}, nil, up)
		default:
			if strings.HasPrefix(reason, "cut_") {
				break
			}
			k := watched("shop", stateUnmeasured)
			if k.reason = n; reason != check.PlaceGone {
				told(reason, true, []known{k}, nil, up)
				break
			}
			k.PlaceID, k.place = "", ""
			moved := func(k *known) { up(k); k.PlaceID = "h2" }
			told(reason, false, []known{k}, nil, moved)
			told(reason+" for two", false, []known{k, k}, nil, moved)
		}
	}
	for _, fault := range []string{check.Expired, check.NotYetValid, check.WrongName, check.SelfSigned, check.UnknownAuthority, check.IncompleteChain, check.ExpiredIntermediate, check.InvalidChain} {
		m := told(fault, false, []known{down(check.BadCertificate, fault, false)}, nil, up)[0]
		if want := map[bool]string{true: core.SeverityWarning, false: core.SeverityCritical}[fault == check.IncompleteChain]; m.title != "shop has no valid certificate" || m.to.severity != want {
			t.Errorf("%s is told as %s: %q", fault, m.to.severity, m.title)
		}
	}
	for _, scope := range cutOrder {
		hidden := func(name string) known {
			k := watched(name, stateUnmeasured)
			k.reason, k.code, k.looksUp = check.Number(scope), check.Number(check.Timeout), name
			k.network = map[string]string{check.CutAll: netPrivate, check.CutNames: netPrivate, check.CutTailnet: netTailnet, check.CutTailnetNames: netTailnet}[scope]
			_, k.ways, _ = oneWay(scope)
			if isOfNames(scope) {
				k.code = check.Number(check.DNSFailed)
			}
			return k
		}
		for _, list := range [][]known{{hidden("a")}, {hidden("a"), hidden("b")}} {
			m := told(scope, true, list, map[string]cut{scope: {Since: now - 700, Found: now - 600}}, up)
			if counted := strings.Contains(m[0].body, "None of the 2 "); len(m) != 1 || m[0].kind != alertCutOff || counted != (len(list) == 2) {
				t.Errorf("a cut-off from %s with %d monitors behind it is told by %d messages, %q", scope, len(list), len(m), m[0].body)
			}
		}
	}
	// Of two scopes the first that was found is told, also when the message had to wait for the second.
	far, near := watched("far", stateUnmeasured), watched("near", stateUnmeasured)
	far.code, near.code, near.network = check.Number(check.Timeout), check.Number(check.Timeout), netPrivate
	both := map[string]cut{check.CutAll: {Since: now - 600, Found: now - 500}, check.CutPublic: {Since: now - 700, Found: now - 600}}
	if m := told("two scopes", true, []known{far, near}, both, up); len(m) != 1 || !strings.Contains(m[0].title, " reaches no address on the internet") {
		t.Errorf("of two scopes the messages are %+v", m)
	}
	for range 10 { // since the causes are counted in a map, whose order changes
		var several []known
		for _, reason := range []string{check.NoTrustStore, check.CannotPing, check.CannotPing, check.PlaceRefused, check.PlaceBusy} {
			k := watched("shop", stateUnmeasured)
			k.reason = check.Number(reason)
			several = append(several, k)
		}
		if m := told("several causes", true, several, nil, up)[0]; !strings.HasPrefix(m.body, "5 monitors have had none for 10 minutes: ") || !strings.HasSuffix(m.body, " may not send pings.") {
			t.Errorf("of several causes the message is %q", m.body)
		}
	}
	for level, left := range map[string]int64{levelWarning: 13 * day, levelCritical: 5 * hour, levelEnded: -day} {
		k := watched("shop", stateUp)
		k.settled, k.AcceptUntrusted, k.certLevel, k.certUntil = stateUp, true, level, now+left
		if level == levelEnded {
			k.certFaults = check.Expired
		}
		other := k
		other.id, other.Name = "other", "other"
		told("a certificate that is "+level, false, []known{k, other}, nil, func(k *known) { k.certLevel, k.certUntil, k.certFaults = levelFine, now+80*day, "" })
	}
	if messages < 200 || len(details) < 40 {
		t.Errorf("only %d messages with %d details were made", messages, len(details))
	}
}

// TestWhatWaits shows that what could not be told at once is told as it stands when its turn comes.
func TestWhatWaits(t *testing.T) {
	now := moment(0).Unix()
	list := []known{{monitor: monitor{n: 1, id: "shop", Definition: Definition{Name: "shop", AcceptUntrusted: true, Severity: core.SeverityCritical, PlaceID: "h1"}},
		standing: standing{state: stateUp, settled: stateUp, certUntil: now + 100*day}, trace: &trace{}, place: "web-1"}}
	k, cuts := &list[0], map[string]cut{}
	b, s := &board{alerts: map[alertKey]*alert{}}, &service{}
	s.begin(now)
	// step makes a pass a minute after the last one and wants the titles to be due. They are told, or have to wait.
	step := func(heard bool, want ...string) {
		t.Helper()
		if now += 60; k.state != stateUnmeasured {
			k.since = now
		}
		b.due = nil
		if err := s.follow(b, list, map[string]*peers{"h1": {list: []*known{k}, cuts: cuts, back: true}}, nil, now); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, m := range b.due {
			if got = append(got, m.title); heard {
				tell([]message{m}, now)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("due is %q, want %q", got, want)
		}
	}
	const down, up = "shop is down", "shop is up again"
	turn := func(state string) { k.state, k.settled = state, state }
	turn(stateDown)
	step(false, down)
	turn(stateUp)
	step(false)
	turn(stateDown)
	step(true, down)
	step(true)
	turn(stateUp)
	step(false, up)
	step(false, up)
	turn(stateDown)
	step(false)
	turn(stateUp)
	step(true, up)
	over := b.alerts[alertKey{alertDown, "shop"}].since
	step(true)
	if a := b.alerts[alertKey{alertDown, "shop"}]; a.since != over || a.state != alertResolved {
		t.Errorf("an alert that is over since %d is %+v later", over, a.alertRow)
	}

	certificate := func(level string, days int64) {
		if k.certLevel, k.certUntil, k.certFaults = level, now+days*day, ""; level == levelEnded {
			k.certFaults = check.Expired
		}
	}
	const ends = "The certificate of shop ends in "
	certificate(levelWarning, 13)
	step(true, ends+"13 days")
	certificate(levelCritical, 4)
	step(false, ends+"4 days")
	step(false, ends+"4 days")
	certificate(levelEnded, -1)
	k.certFaults = ""
	step(true) // nobody has seen it since
	certificate(levelEnded, -1)
	step(true, "The certificate of shop has ended")
	step(true)
	// A new one that is due as well is no news before it comes closer to its end.
	certificate(levelWarning, 12)
	step(true)
	certificate(levelCritical, 3)
	step(true, ends+"3 days")
	certificate(levelFine, 80)
	step(true, "The certificate of shop was renewed")
	step(true)
	certificate(levelWarning, 13)
	step(true, ends+"13 days")
	// Another server may have the later one that the last check has shown, or the same one, which was renewed.
	k.certNewer = now + 80*day
	certificate(levelCritical, 4)
	step(true)
	k.certNewer = 0
	step(true, ends+"4 days")
	// What was never told needs no end.
	certificate(levelFine, 80)
	step(true, "The certificate of shop was renewed")
	certificate(levelWarning, 13)
	step(false, ends+"13 days")
	certificate(levelFine, 80)
	step(true)

	// The host lacks one address family, and then loses the other one.
	const nothing = "web-1 reaches no address on the internet"
	k.code, k.network, k.ways = check.Number(check.Timeout), netPublic, "6"
	cuts[check.CutPublicIPv6] = cut{Since: now, Found: now}
	step(true, "web-1 reaches no IPv6 address on the internet")
	step(true)
	delete(cuts, check.CutPublicIPv6)
	cuts[check.CutPublic] = cut{Since: now, Found: now}
	step(false, nothing)
	step(true, nothing)
	step(true)
	clear(cuts)
	step(true, "web-1 reaches its monitors again")
}

func TestManyInOne(t *testing.T) {
	of := func(n, ended int, kind string, firing bool) core.NotifyEvent {
		var list []message
		for i := range n {
			m := message{alert: &alert{alertKey: alertKey{kind, fmt.Sprint(i)}, name: fmt.Sprintf("m%02d", i)}, to: receivers{"h1", kind, "h2", core.SeverityCritical, firing}}
			if kind == alertCertificate && firing {
				if m.step = levelWarning; i < ended {
					m.step = levelEnded
				}
			}
			list = append(list, m)
		}
		return tell(list, 1000)
	}
	names := func(n int) string {
		var out []string
		for i := range n {
			out = append(out, fmt.Sprintf("m%02d", i))
		}
		return strings.Join(out, ", ")
	}
	for _, tt := range []struct {
		n, ended           int
		kind               string
		firing             bool
		title, body, about string
	}{
		{2, 0, alertDown, true, "2 monitors are down", "m00 and m01.", "alert.firing:place:h1:many:down:h2:critical:1000"},
		{20, 0, alertDown, false, "20 monitors are up again", names(19) + " and m19.", "alert.resolved:place:h1:many:down:h2:critical:1000"},
		{37, 0, alertCertificate, true, "The certificates of 37 monitors end soon", names(20) + " and 17 more.", "alert.firing:place:h1:many:certificate:h2:critical:1000"},
		{37, 1, alertCertificate, true, "The certificates of 37 monitors end soon or have ended", names(20) + " and 17 more.", "alert.firing:place:h1:many:certificate:h2:critical:1000"},
		{3, 3, alertCertificate, true, "The certificates of 3 monitors have ended", "m00, m01 and m02.", "alert.firing:place:h1:many:certificate:h2:critical:1000"},
		{37, 0, alertCertificate, false, "The certificates of 37 monitors were renewed", names(20) + " and 17 more.", "alert.resolved:place:h1:many:certificate:h2:critical:1000"},
	} {
		if e := of(tt.n, tt.ended, tt.kind, tt.firing); e.Title != tt.title || e.Body != tt.body || e.DedupeKey != tt.about || e.HostID != "h2" || e.Severity != core.SeverityCritical {
			t.Errorf("%d monitors are told as %+v", tt.n, e)
		}
	}
}

// TestKeys shows by what the outbox tells the messages about one alert from all others.
func TestKeys(t *testing.T) {
	for _, tt := range []struct {
		kind, ref string
		firing    bool
		want      string
	}{
		{alertDown, "01M", true, "alert.firing:monitor:01M:down:1000"},
		{alertDown, "01M", false, "alert.resolved:monitor:01M:down:1000"},
		{alertCertificate, "01M", true, "alert.firing:monitor:01M:certificate:1000"},
		{alertCutOff, "h1", true, "alert.firing:place:h1:cut-off:1000"},
		{alertNoResult, "h1", false, "alert.resolved:place:h1:no-result:1000"},
		{alertNoResult, "", true, "alert.firing:place:-:no-result:1000"},
	} {
		m := message{alert: &alert{alertKey: alertKey{tt.kind, tt.ref}}, to: receivers{"h1", tt.kind, "h2", core.SeverityWarning, tt.firing}, title: "title", body: "body"}
		if e := tell([]message{m}, 1000); e.DedupeKey != tt.want || e.Title != "title" || e.Body != "body" || e.HostID != "h2" || e.Severity != core.SeverityWarning {
			t.Errorf("a message about %s of %q is %+v, want the key %s", tt.kind, tt.ref, e, tt.want)
		}
	}
}

func TestSpan(t *testing.T) {
	for seconds, want := range map[int64]string{0: "less than a minute", 59: "less than a minute", 60: "1 minute", 12*60 + 59: "12 minutes", hour: "1 hour", hour + 12*60: "1 hour 12 minutes",
		day: "1 day", 2*day + 3*hour + 60: "2 days 3 hours", 2*day + 5*60: "2 days 5 minutes"} {
		if got := span(seconds); got != want {
			t.Errorf("%d seconds are %q, want %q", seconds, got, want)
		}
	}
}
