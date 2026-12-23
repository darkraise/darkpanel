package controller_test

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/modules/monitors/check"
	"github.com/darkraise/darkpanel/internal/modules/monitors/controller"
)

// heard are the messages since the last call, each as "firing critical web-1 | title | body".
func (f *fleet) heard() (out []string) {
	f.Helper()
	synctest.Wait()
	rows, err := f.db.Read().Query(`SELECT substr(kind, 7), severity, host_id, title, body, rowid FROM notify_events WHERE rowid > ? ORDER BY rowid`, f.seen)
	if err != nil {
		f.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var kind, severity, host, title, body string
		if err := rows.Scan(&kind, &severity, &host, &title, &body, &f.seen); err != nil {
			f.Fatal(err)
		}
		out = append(out, fmt.Sprintf("%s %s %s | %s | %s", kind, severity, cmp.Or(host, "-"), title, body))
	}
	return out
}

// wantHeard wants exactly these messages since the last call, in any order.
func (f *fleet) wantHeard(what string, want ...string) {
	f.Helper()
	if got := f.heard(); !same(got, want) {
		f.Errorf("%s, at %s, the messages are\n%s\nwant\n%s", what, clock(f.wall.Now()), strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// alerts is what monitors.alert.list shows, each as "firing critical web-1 (1): title | detail".
func (f *fleet) alerts() (out []string) {
	f.Helper()
	for _, a := range get[controller.AlertList](f.env, admin, "alert.list", controller.NoInput{}).Alerts {
		out = append(out, fmt.Sprintf("%s %s %s (%d): %s | %s", a.State, a.Severity, cmp.Or(a.HostName, "-"), a.Monitors, a.Title, a.Detail))
	}
	return out
}

// wantAlerts wants the list to show exactly these, in any order.
func (f *fleet) wantAlerts(what string, want ...string) {
	f.Helper()
	if got := f.alerts(); !same(got, want) {
		f.Errorf("%s, at %s, the alerts are\n%s\nwant\n%s", what, clock(f.wall.Now()), strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// same reports whether a and b hold the same, in any order.
func same(a, b []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}

// date is a time as a message names it.
func date(t time.Time) string { return t.UTC().Format("2006-01-02 15:04") + " UTC" }

// hook is a webhook, which keeps what it got.
type hook struct {
	url string
	mu  sync.Mutex
	got []string
}

func newHook(t *testing.T) *hook {
	h := &hook{}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var e struct{ Kind, Severity, HostID, Title string }
		if err := json.Unmarshal(raw, &e); err != nil {
			t.Error(err)
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		h.got = append(h.got, strings.Join([]string{e.Kind, e.Severity, cmp.Or(e.HostID, "-"), e.Title}, " "))
	}))
	srv.Config.SetKeepAlivesEnabled(false) // a connection that stays open would hold up the time of the bubble
	srv.Start()
	t.Cleanup(srv.Close)
	h.url = srv.URL
	return h
}

func (h *hook) all() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.got)
}

func TestAlertPair(t *testing.T) {
	ops := newHook(t) // outside the bubble, like every real connection
	inFleet(t, func(f *fleet) {
		secret, err := coretest.Sealer{}.Seal("notify_channels.secret_ct.ops", []byte(`{"url": "`+ops.url+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		f.sql(`INSERT INTO notify_channels (id, kind, name, config_json, secret_ct, min_severity, kinds_json, group_ids_json, enabled, created_at)
			VALUES ('ops', 'webhook', 'ops', '{}', ?, 'info', '[]', '[]', 1, '2026-12-22T14:00:00.000000000Z')`, secret)
		f.stop()
		f.sends = true
		f.begin()
		l := f.apart()
		shop, _ := f.add(website("shop")), f.add(website("blog"))
		f.pass(5 * time.Minute)
		l.fail(check.ConnectionRefused, shop)
		f.pass(5 * time.Minute)
		first, down := f.details(admin, shop).Monitor.Since, "alert.firing critical - shop is down"
		if got := ops.all(); !slices.Equal(got, []string{down}) {
			t.Fatalf("the channel got %q", got)
		}
		f.wantHeard("once it is down", "firing critical - | shop is down | shop has not passed a check since "+date(first)+": the connection was refused.")
		f.wantAlerts("once it is down", "firing critical - (1): shop is down | The connection was refused")
		f.stop()
		f.pass(30 * time.Second)
		f.begin()
		f.pass(10 * time.Minute)
		f.stop()
		f.pass(20 * time.Minute)
		f.begin()
		f.pass(10 * time.Minute)
		if got := ops.all(); len(got) != 1 {
			t.Errorf("after two restarts the channel got %q", got)
		}
		f.stop()
		l.fail("", shop)
		f.begin()
		f.pass(5 * time.Minute)
		up := f.details(admin, shop).Monitor.Since
		if got := ops.all(); !slices.Equal(got, []string{down, "alert.resolved critical - shop is up again"}) {
			t.Errorf("the channel got %q", got)
		}
		lasted := fmt.Sprintf("%d minutes", int(up.Sub(first).Minutes()))
		f.wantHeard("once it is up again", "resolved critical - | shop is up again | shop passed again at "+up.Format("15:04")+" UTC, after "+lasted+".")
		f.wantAlerts("once it is up again", "resolved critical - (1): shop is up again | Lasted "+lasted)
		f.stop()
		f.begin()
		f.pass(10 * time.Minute)
		if got := ops.all(); len(got) != 2 {
			t.Errorf("in the end the channel got %q", got)
		}
	})
}

func TestCutOffAlert(t *testing.T) {
	const after = " Their monitors count as not measured until one answers."
	for _, tt := range []struct {
		network, reason, title, body, detail string
	}{
		{"public", check.Timeout, "ctl reaches no address on the internet", "None of the 3 internet addresses checked from ctl answers, so its internet connection is the likely cause.",
			"Its internet connection is the likely cause"},
		{"public", check.DNSFailed, "ctl cannot look up names", "None of the 3 internet names checked from ctl can be looked up, so its internet connection, its resolver or their domain is the likely cause.",
			"Its internet connection or its resolver is the likely cause"},
		{"tailnet", check.Timeout, "ctl reaches nothing on its tailnet", "None of the 3 tailnet addresses checked from ctl answers, so its Tailscale connection is the likely cause.",
			"Its Tailscale connection is the likely cause"},
		{"tailnet", check.DNSFailed, "ctl cannot look up tailnet names", "None of the 3 tailnet names checked from ctl can be looked up, so its Tailscale connection is the likely cause.",
			"Its Tailscale connection is the likely cause"},
		{"private", check.Timeout, "ctl reaches none of the addresses it checks", "None of the 3 addresses checked from ctl answers, so its network connection is the likely cause.",
			"Its network connection is the likely cause"},
		{"private", check.DNSFailed, "ctl cannot look up any name", "None of the 3 names checked from ctl can be looked up, so its resolver is the likely cause.",
			"Its resolver is the likely cause"},
	} {
		t.Run(tt.title, func(t *testing.T) {
			inFleet(t, func(f *fleet) {
				l := f.apart()
				var behind []string
				l.in(strings.TrimPrefix(tt.network, "public"))
				for _, name := range []string{"a", "b", "c"} {
					d := website(name)
					d.Severity = "warning"
					behind = append(behind, f.add(d))
				}
				near, was := "", ""
				if tt.network == "public" {
					l.in("nearby") // which answers without the internet
					near = f.add(website("near"))
				}
				f.pass(5 * time.Minute)
				if near != "" {
					was = f.state(near)
				}
				l.fail(tt.reason, behind...)
				f.soon("the host is cut off", func() bool { return f.problem() != "" })
				f.wantHeard("once it is found", "firing warning ctl | "+tt.title+" | "+tt.body+after)
				checked := len(f.list(admin).Monitors)
				f.wantAlerts("once it is found", fmt.Sprintf("firing warning ctl (%d): %s | %s", checked, tt.title, tt.detail))
				f.pass(20 * time.Minute)
				f.wantHeard("while it lasts")
				if near != "" && (f.state(near) != was || !strings.HasPrefix(was, "up since 14:00:")) {
					t.Errorf("a monitor that answers without the internet is %s, which was %s", f.state(near), was)
				}
				since := f.list(admin).Places[0].Since
				l.fail("", behind...)
				f.soon("the host is back", func() bool { return f.problem() == "" })
				lasted := fmt.Sprintf("%d minutes", int(f.wall.Now().Sub(*since).Minutes()))
				f.wantHeard("once it is over", "resolved warning ctl | ctl reaches its monitors again | The gap in the measurements lasted "+lasted+".")
				over := func() time.Time {
					return get[controller.AlertList](f.env, admin, "alert.list", controller.NoInput{}).Alerts[0].Since
				}
				f.wantAlerts("once it is over", fmt.Sprintf("resolved warning ctl (%d): ctl reaches its monitors again | Lasted %s", checked, lasted))
				at := over()
				f.pass(10 * time.Minute)
				f.wantHeard("later")
				if !over().Equal(at) || f.wall.Now().Sub(at) > 11*time.Minute {
					t.Errorf("what is over since %v is over since %v later", at, over())
				}
			})
		})
	}
	// Two scopes go one after the other. The first is told, the widest is shown, and all is over with both.
	inFleet(t, func(f *fleet) {
		l := f.apart()
		public := []string{f.add(website("a")), f.add(website("b"))}
		l.in("private")
		lan := []string{f.add(website("c")), f.add(website("d"))}
		f.pass(5 * time.Minute)
		l.fail(check.Timeout, public...)
		f.pass(5 * time.Minute)
		l.fail(check.Timeout, lan...)
		f.pass(5 * time.Minute)
		if got := f.heard(); len(got) != 1 || !strings.Contains(got[0], " | ctl reaches no address on the internet | None of the 2 internet addresses ") {
			t.Errorf("once two scopes are cut off the messages are %q", got)
		}
		f.wantAlerts("once two scopes are cut off", "firing critical ctl (4): ctl reaches none of the addresses it checks | Its network connection is the likely cause")
		l.fail("", lan...)
		f.pass(5 * time.Minute)
		f.wantHeard("while one of them lasts")
		f.wantAlerts("while one of them lasts", "firing critical ctl (4): ctl reaches no address on the internet | Its internet connection is the likely cause")
		l.fail("", public...)
		f.pass(5 * time.Minute)
		if got := f.heard(); len(got) != 1 || !strings.HasPrefix(got[0], "resolved critical ctl | ctl reaches its monitors again | ") {
			t.Errorf("once both are over the messages are %q", got)
		}
	})
	inFleet(t, func(f *fleet) {
		l := f.apart()
		d := website("a")
		d.Severity = "warning"
		ids := []string{f.add(d), f.add(website("b"))}
		f.pass(5 * time.Minute)
		l.fail(check.Timeout, ids...)
		f.soon("the host is cut off", func() bool { return f.problem() != "" })
		if got := f.heard(); len(got) != 1 || !strings.HasPrefix(got[0], "firing critical ctl | ") {
			t.Errorf("with one critical monitor among those behind it the messages are %q", got)
		}
		// Of what was cut off nothing is left, so nobody knows whether it answers again.
		f.run("monitor.pause", controller.PauseInput{IDs: ids})
		f.pass(time.Minute)
		f.wantHeard("once all of them are paused")
		f.wantAlerts("once all of them are paused")
	})
}

// TestCertificateSteps has certificates of several lifetimes come to their end, one of which is renewed in time. The clock
// jumps from one step to the next.
func TestCertificateSteps(t *testing.T) {
	const day = 24 * time.Hour
	for _, tt := range []struct {
		life, warning, last time.Duration // before the end
		title               [2]string     // what is left, in words
	}{
		{160 * time.Hour, 24 * time.Hour, 8 * time.Hour, [2]string{"24 hours", "8 hours"}},
		{45 * day, 162 * time.Hour, 54 * time.Hour, [2]string{"7 days", "2 days"}},
		{90 * day, 324 * time.Hour, 108 * time.Hour, [2]string{"13 days", "4 days"}},
		{398 * day, 21 * day, 7 * day, [2]string{"21 days", "7 days"}},
	} {
		t.Run(tt.life.String(), func(t *testing.T) {
			inFleet(t, func(f *fleet) {
				var mu sync.Mutex
				ends := map[string]time.Time{} // of the certificate that each monitor sees
				issue := func(id string) time.Time {
					mu.Lock()
					defer mu.Unlock()
					ends[id] = f.wall.Now().UTC().Truncate(time.Second).Add(tt.life)
					return ends[id]
				}
				f.answers(func(_ string, c check.Check, _ time.Time) (check.Result, time.Duration) {
					mu.Lock()
					defer mu.Unlock()
					r := passed()
					if end, ok := ends[c.ID]; ok {
						r.Certificate = &check.Certificate{NotBefore: end.Add(-tt.life), NotAfter: end, Issuer: "Test CA", Faults: []string{}, Address: r.Address}
					}
					return r, time.Millisecond
				})
				late, timely := f.add(website("late")), f.add(website("timely"))
				end := issue(late)
				issue(timely)
				f.pass(5 * time.Minute)
				// until sets the clock to d before the end of the first certificate, and lets it pass that moment.
				until := func(d time.Duration) {
					f.wall.set(end.Add(-d).Add(-2 * time.Minute).Sub(f.wall.Now()))
					f.pass(119 * time.Second)
					f.wantHeard(fmt.Sprintf("just before %v are left", d))
					f.pass(15 * time.Second)
				}
				title := "The certificate of late ends in "
				until(tt.life / 3)
				issue(timely)
				f.wantHeard("while a third is left")
				until(tt.warning)
				f.wantHeard("with the warning", "firing warning - | "+title+tt.title[0]+" | It is valid until "+date(end)+".")
				until(tt.last)
				f.wantHeard("with the last step", "firing critical - | "+title+tt.title[1]+" | It is valid until "+date(end)+".")
				f.wantAlerts("with the last step", "firing critical - (1): "+title+tt.title[1]+" | Valid until "+date(end))
				f.pass(10 * time.Minute)
				f.wantHeard("later")
				renewed := issue(late)
				f.pass(3 * time.Minute)
				f.wantHeard("once it is renewed", "resolved critical - | The certificate of late was renewed | It is valid until "+date(renewed)+".")
				f.wantAlerts("once it is renewed", "resolved critical - (1): The certificate of late was renewed | Valid until "+date(renewed))
			})
		})
	}
}

// shows lets the checks of each monitor see one of its certificates in turn, and end as these make them.
type shows struct {
	mu        sync.Mutex
	certs     map[string][]check.Certificate // by the id of the monitor
	addresses map[string]string              // of the first server of each
	turns     map[string]int
	orders    map[string]*rand.Rand // of the monitors whose servers answer in any order
}

func (f *fleet) shows() *shows {
	s := &shows{certs: map[string][]check.Certificate{}, addresses: map[string]string{}, turns: map[string]int{}, orders: map[string]*rand.Rand{}}
	f.answers(func(_ string, c check.Check, at time.Time) (check.Result, time.Duration) {
		s.mu.Lock()
		defer s.mu.Unlock()
		r := passed()
		if list := s.certs[c.ID]; len(list) > 0 {
			s.turns[c.ID]++
			cert := list[s.turns[c.ID]%len(list)]
			if order := s.orders[c.ID]; order != nil {
				cert = list[order.IntN(len(list))]
			}
			if at.After(cert.NotAfter) {
				cert.Faults = append([]string{check.Expired}, cert.Faults...)
			}
			if len(cert.Faults) > 0 && !c.AcceptUntrusted {
				r = ended(check.BadCertificate)
				r.Faults = cert.Faults
			}
			r.Certificate, r.Address = &cert, cert.Address
		}
		return r, time.Millisecond
	})
	return s
}

// set gives monitor id one certificate for each server behind its name, which end at ends.
func (s *shows) set(id string, life time.Duration, faults []string, ends ...time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.certs[id] = nil
	s.addresses[id] = cmp.Or(s.addresses[id], fmt.Sprintf("203.0.113.%d", len(s.addresses)+1))
	for i, end := range ends {
		s.certs[id] = append(s.certs[id], check.Certificate{NotBefore: end.Add(-life), NotAfter: end, Issuer: "Test CA", Faults: append([]string{}, faults...),
			Address: s.addresses[id] + strings.Repeat("0", i)})
	}
}

// shuffle lets the servers of monitor id answer in any order.
func (s *shows) shuffle(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.orders[id] = rand.New(rand.NewPCG(1, uint64(len(s.orders)))) //nolint:gosec // G404: a play that can be repeated
}

// TestTwoServersOneName renews one of the two servers behind each name, and later the other one.
func TestTwoServersOneName(t *testing.T) {
	inFleet(t, func(f *fleet) {
		s := f.shows()
		ids := map[string]string{}
		for _, interval := range []int{300, 900, 3600} {
			for _, order := range []string{"turn", "any"} {
				d := website(fmt.Sprintf("%s-%d", order, interval))
				d.IntervalSeconds = interval
				ids[d.Name] = f.add(d)
				if order == "any" {
					s.shuffle(ids[d.Name])
				}
			}
		}
		now := f.wall.Now().UTC().Truncate(time.Second)
		old, renewed := now.Add(10*24*time.Hour), now.Add(80*24*time.Hour)
		play := func(what string, first, second time.Time, d time.Duration, want string) {
			t.Helper()
			var each []string
			for name, id := range ids {
				if s.set(id, 90*24*time.Hour, nil, first, second); want != "" {
					each = append(each, strings.ReplaceAll(want, "NAME", name))
				}
			}
			f.pass(d)
			f.wantHeard(what, each...)
		}
		play("before a renewal", old, old, 6*time.Hour, "firing warning - | The certificate of NAME ends in 10 days | It is valid until "+date(old)+".")
		play("beside a server that was not renewed", old, renewed, 16*time.Hour, "")
		play("once both were renewed", renewed, renewed, 10*time.Hour, "resolved warning - | The certificate of NAME was renewed | It is valid until "+date(renewed)+".")
	})
}

// TestOneOfTwoHasEnded lets the certificate of one of two servers behind a name end. In turn they never fail three
// checks in a row, and in any order they do so again and again: either way one message says what is wrong.
func TestOneOfTwoHasEnded(t *testing.T) {
	for _, inTurn := range []bool{true, false} {
		t.Run(fmt.Sprintf("in turn %t", inTurn), func(t *testing.T) {
			inFleet(t, func(f *fleet) {
				s := f.shows()
				id := f.add(website("shop"))
				if !inTurn {
					s.shuffle(id)
				}
				const life = 90 * 24 * time.Hour
				end, renewed := f.wall.Now().UTC().Truncate(time.Second).Add(2*time.Hour), f.wall.Now().UTC().Truncate(time.Second).Add(80*24*time.Hour)
				s.set(id, life, nil, end, renewed)
				f.pass(110 * time.Minute)
				f.wantHeard("before it ends", "firing critical - | The certificate of shop ends in 2 hours | It is valid until "+date(end)+".")
				f.pass(4 * time.Hour)
				f.wantHeard("once it has ended", "firing critical - | The certificate of shop has ended | It was valid until "+date(end)+".")
				if h := f.history(id); inTurn != (len(h) == 2) {
					t.Errorf("the history is %q", h)
				}
				s.set(id, life, nil, renewed, renewed)
				f.pass(15 * time.Minute)
				f.wantHeard("once both were renewed", "resolved critical - | The certificate of shop was renewed | It is valid until "+date(renewed)+".")
			})
		})
	}

	// A server that was taken out of the name instead has not ended for anybody.
	inFleet(t, func(f *fleet) {
		s := f.shows()
		id := f.add(website("shop"))
		const life = 90 * 24 * time.Hour
		end, renewed := f.wall.Now().UTC().Truncate(time.Second).Add(2*time.Hour), f.wall.Now().UTC().Truncate(time.Second).Add(80*24*time.Hour)
		s.set(id, life, nil, end, renewed)
		f.pass(90 * time.Minute)
		f.heard()
		s.mu.Lock()
		s.certs[id] = s.certs[id][1:]
		s.mu.Unlock()
		f.pass(2 * time.Hour)
		f.wantHeard("once it is gone", "resolved critical - | The certificate of shop was renewed | It is valid until "+date(renewed)+".")
	})
}

func TestInvalidCertificateAlert(t *testing.T) {
	inFleet(t, func(f *fleet) {
		s := f.shows()
		in := func(d time.Duration) time.Time { return f.wall.Now().UTC().Truncate(time.Second).Add(d) }
		const life = 90 * 24 * time.Hour
		accepts := website("accepts")
		accepts.AcceptUntrusted = true
		shop, home, chain, router := f.add(website("shop")), f.add(accepts), f.add(website("chain")), f.add(website("router"))
		for _, id := range []string{shop, home, chain} {
			s.set(id, life, nil, in(60*24*time.Hour))
		}
		// All that was ever seen of this one is a stranger's certificate.
		s.set(router, life, []string{check.WrongName, check.SelfSigned}, in(30*time.Hour))
		f.pass(10 * time.Minute)
		since := func(id string) string { return date(f.details(admin, id).Monitor.Since) }
		f.wantHeard("with a stranger's certificate", "firing critical - | router has no valid certificate | router has not passed a check since "+since(router)+": the certificate is for another name.")
		f.run("monitor.delete", controller.IDInput{ID: router})

		s.set(chain, life, []string{check.IncompleteChain}, in(60*24*time.Hour))
		f.pass(5 * time.Minute)
		f.wantHeard("without its intermediate", "firing warning - | chain has no valid certificate | chain has not passed a check since "+since(chain)+
			": the certificate came without its intermediate certificate. If it is chain's own certificate, most browsers still accept it, while other programs do not.")
		s.set(chain, life, nil, in(60*24*time.Hour))
		f.pass(5 * time.Minute)
		if got := f.heard(); len(got) != 1 || !strings.HasPrefix(got[0], "resolved warning - | chain is up again | ") {
			t.Errorf("with its intermediate again the messages are %q", got)
		}
		f.run("monitor.delete", controller.IDInput{ID: chain})

		// Two certificates come to their end, one of which is accepted then.
		end := in(20 * time.Hour)
		s.set(shop, life, nil, end)
		s.set(home, life, nil, end)
		f.pass(10 * time.Minute)
		text := " ends in 20 hours | It is valid until " + date(end) + "."
		f.wantHeard("in the last step", "firing critical - | The certificate of accepts"+text, "firing critical - | The certificate of shop"+text)
		f.wall.set(end.Add(-10 * time.Minute).Sub(f.wall.Now()))
		f.pass(599 * time.Second)
		f.wantHeard("before they end")
		f.pass(10 * time.Minute)
		f.wantHeard("once they have ended", "firing critical - | The certificate of accepts has ended | It was valid until "+date(end)+".",
			"firing critical - | The certificate of shop has ended | It was valid until "+date(end)+".")
		f.wantAlerts("once they have ended", "firing critical - (1): shop has no valid certificate | The certificate has expired",
			"firing critical - (1): The certificate of accepts has ended | Valid until "+date(end), "firing critical - (1): The certificate of shop has ended | Valid until "+date(end))
		renewed := in(life)
		s.set(shop, life, nil, renewed)
		s.set(home, life, nil, renewed)
		f.pass(5 * time.Minute)
		got := slices.Sorted(slices.Values(f.heard()))
		valid := " was renewed | It is valid until " + date(renewed) + "."
		if len(got) != 2 || got[0] != "resolved critical - | The certificate of accepts"+valid || got[1] != "resolved critical - | The certificate of shop"+valid {
			t.Errorf("once they are renewed the messages are %q", got)
		}
	})

	// The days of the warning are no news about the certificate.
	inFleet(t, func(f *fleet) {
		s := f.shows()
		d := website("shop")
		d.CertDays = 30
		id := f.add(d)
		s.set(id, 90*24*time.Hour, nil, f.wall.Now().UTC().Truncate(time.Second).Add(25*24*time.Hour))
		f.pass(5 * time.Minute)
		if got := f.heard(); len(got) != 1 {
			t.Fatalf("with 25 days left the messages are %q", got)
		}
		d.CertDays = 20
		f.run("monitor.update", controller.UpdateInput{ID: id, Definition: d})
		f.pass(5 * time.Minute)
		f.wantHeard("with a later warning")
		f.wantAlerts("with a later warning")
		d.CertDays = 30
		f.run("monitor.update", controller.UpdateInput{ID: id, Definition: d})
		f.pass(5 * time.Minute)
		if got := f.heard(); len(got) != 1 || !strings.Contains(got[0], " ends in 25 days | ") {
			t.Errorf("with the earlier warning again the messages are %q", got)
		}
	})
}

func TestNoResultAlert(t *testing.T) {
	const enabled = `UPDATE metrics_alert_rules SET enabled = `
	unable := func(reason string) func(f *fleet) {
		return func(f *fleet) {
			f.answers(func(host string, _ check.Check, _ time.Time) (check.Result, time.Duration) {
				if host == "web-1" && reason != "" {
					return ended(reason), 0
				}
				return passed(), time.Millisecond
			})
		}
	}
	sql := func(query string, err error) func(f *fleet) {
		return func(f *fleet) {
			f.sql(query)
			f.fail("web-1", err)
		}
	}
	version(t, "1.4.0")
	for _, tt := range []struct {
		name        string
		cause, cure func(f *fleet)
		why         string // "" when nothing is told
	}{
		{"module off", sql(`UPDATE core_module_state SET enabled = 0 WHERE host_id = 'web-1'`, unavailable), sql(`UPDATE core_module_state SET enabled = 1`, nil), "the monitors module is off on web-1"},
		{"revoked", sql(`UPDATE core_hosts SET state = 'revoked' WHERE id = 'web-1'`, offline), sql(`UPDATE core_hosts SET state = 'enrolled'`, nil), "web-1 was revoked"},
		{"no right to ping", unable(check.CannotPing), unable(""), "web-1 may not send pings"},
		{"no trust store", unable(check.NoTrustStore), unable(""), "web-1 has no list of trusted authorities"},
		{"offline without a rule", sql(enabled+`0 WHERE metric = 'offline'`, offline), sql(enabled+`1`, nil), "web-1 is offline"},
		{"offline with one", sql(enabled+`1`, offline), sql(enabled+`1`, nil), ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inFleet(t, func(f *fleet) {
				first, second, near := f.at("first", "", "web-1"), f.at("second", "web-2", "web-1"), f.add(website("near"))
				f.pass(5*time.Minute + 3*time.Second) // so that no check is on its way
				tt.cause(f)
				last := f.details(admin, second).Monitor.Last.At
				if at := f.details(admin, first).Monitor.Last.At; at.Before(last) {
					last = at
				}
				f.pass(last.Add(11*time.Minute - time.Second).Sub(f.wall.Now()))
				f.wantHeard("until 10 minutes after the check that is due")
				f.pass(11 * time.Second)
				var fires []string
				if tt.why != "" {
					fires = []string{"firing critical web-1 | Monitors checked from web-1 get no result | 2 monitors have had none for 10 minutes: " + tt.why + "."}
				}
				f.wantHeard("10 minutes after it", fires...)
				if tt.why != "" {
					f.wantAlerts("while it lasts", "firing critical web-1 (2): Monitors checked from web-1 get no result | "+strings.Replace(tt.why, "the ", "The ", 1))
				}
				f.pass(30 * time.Minute)
				f.stop()
				f.begin()
				f.pass(30 * time.Minute)
				f.wantHeard("while it lasts, over a restart")
				tt.cure(f)
				f.pass(2 * time.Minute)
				if got := f.heard(); len(got) != len(fires) || len(got) > 0 && !strings.HasPrefix(got[0], "resolved critical web-1 | The monitors checked from web-1 get results again | The gap in the measurements lasted 1 hour ") {
					t.Errorf("once there are results again the messages are %q", got)
				}
				if s := f.state(near); !strings.HasPrefix(s, "up since 14:00:") {
					t.Errorf("a monitor of another host is %s", s)
				}
			})
		})
	}

	t.Run("deleted", func(t *testing.T) {
		inFleet(t, func(f *fleet) {
			f.env.host("web-3")
			ids := []string{f.at("a", "", "web-1"), f.at("b", "", "web-1"), f.at("c", "", "web-3")}
			f.pass(5 * time.Minute)
			f.sql(`DELETE FROM core_hosts WHERE id IN ('web-1', 'web-3')`)
			f.pass(15 * time.Minute)
			const title = " | Monitors have no host that checks them | "
			f.wantHeard("once their hosts were deleted", "firing critical -"+title+"3 monitors have lost the host that checked them. Choose another one for each.")
			f.wantAlerts("once their hosts were deleted", "firing critical - (3): Monitors have no host that checks them | Each has lost the host that checked it")
			for _, id := range ids {
				f.wantHeard("while one is left without a host")
				d := f.details(admin, id).Definition
				d.PlaceID = "web-2"
				f.run("monitor.update", controller.UpdateInput{ID: id, Definition: d})
				f.pass(time.Minute)
			}
			if got := f.heard(); len(got) != 1 || !strings.HasPrefix(got[0], "resolved critical - | Every monitor has a host that checks it again | The gap in the measurements lasted ") {
				t.Errorf("once each has another host the messages are %q", got)
			}
			// One that is paused has none all the same.
			f.sql(`DELETE FROM core_hosts WHERE id = 'web-2'`)
			f.pass(15 * time.Minute)
			if got := f.heard(); len(got) != 1 {
				t.Errorf("once that host was deleted too the messages are %q", got)
			}
			f.run("monitor.pause", controller.PauseInput{IDs: ids})
			f.pass(time.Minute)
			f.wantHeard("once they are paused")
			f.wantAlerts("once they are paused")
		})
	})

	// A host that was offline, which a rule tells, answers about its quick monitor first. The slow one has had no result for
	// long then, but that is no news yet.
	t.Run("back in parts", func(t *testing.T) {
		inFleet(t, func(f *fleet) {
			d := website("slow")
			d.PlaceID, d.TimeoutSeconds = "web-1", 30
			f.at("quick", "", "web-1")
			slow, busy := f.add(d), false
			f.answers(func(_ string, c check.Check, _ time.Time) (check.Result, time.Duration) {
				switch {
				case c.ID == slow && busy:
					return ended(check.PlaceBusy), 0
				case c.ID == slow:
					return passed(), 25 * time.Second
				}
				return passed(), time.Millisecond
			})
			f.pass(5 * time.Minute)
			f.fail("web-1", offline)
			f.pass(30 * time.Minute)
			f.fail("web-1", nil)
			f.pass(2 * time.Minute)
			f.wantHeard("after 30 minutes")
			f.fail("web-1", offline)
			f.pass(30 * time.Minute)
			busy = true
			f.fail("web-1", nil)
			f.pass(10 * time.Minute)
			f.wantHeard("10 minutes after its return")
			f.pass(2 * time.Minute)
			f.wantHeard("12 minutes after its return", "firing critical web-1 | Monitors checked from web-1 get no result | 1 monitor has had none for 10 minutes: web-1 was too busy for the check, or its clock jumped.")
		})
	})

	// Whoever pauses the monitors gets no message that all is well, and is not told again before 10 minutes are over.
	t.Run("paused", func(t *testing.T) {
		inFleet(t, func(f *fleet) {
			d := website("shop")
			d.PlaceID, d.Severity = "web-1", "warning"
			id := f.add(d)
			f.pass(5 * time.Minute)
			unable(check.CannotPing)(f)
			f.pass(15 * time.Minute)
			f.wantHeard("after 10 minutes without a result", "firing warning web-1 | Monitors checked from web-1 get no result | 1 monitor has had none for 10 minutes: web-1 may not send pings.")
			f.run("monitor.pause", controller.PauseInput{IDs: []string{id}})
			f.pass(time.Hour)
			f.wantHeard("while it is paused")
			f.wantAlerts("while it is paused")
			f.run("monitor.resume", controller.ResumeInput{IDs: []string{id}})
			f.pass(10 * time.Minute)
			f.wantHeard("10 minutes after its pause")
			// A controller that was away starts to count anew.
			f.stop()
			f.pass(time.Hour)
			f.begin()
			f.pass(10 * time.Minute)
			f.wantHeard("10 minutes after a start")
			f.pass(2 * time.Minute)
			if got := f.heard(); len(got) != 1 {
				t.Errorf("12 minutes after a start the messages are %q", got)
			}
			// Nor does an edit of what is checked bring results.
			d.Target = "https://shop.example.org"
			f.run("monitor.update", controller.UpdateInput{ID: id, Definition: d})
			f.pass(10 * time.Minute)
			f.wantHeard("10 minutes after an edit")
			f.wantAlerts("10 minutes after an edit")
		})
	})
}

// perHour is the most messages of any hour.
func (f *fleet) perHour() (most int) {
	f.Helper()
	return f.number(`SELECT coalesce(max((SELECT count(*) FROM notify_events o WHERE unixepoch(substr(o.created_at, 1, 19)) BETWEEN
		unixepoch(substr(e.created_at, 1, 19)) AND unixepoch(substr(e.created_at, 1, 19)) + 3599)), 0) FROM notify_events e`)
}

func TestMessageLimits(t *testing.T) {
	// A server with many sites dies and returns.
	inFleet(t, func(f *fleet) {
		l := f.apart()
		dying, living := append(f.websites("s", "ctl", 100), f.websites("t", "ctl", 30)...), f.websites("a", "ctl", 5)
		f.pass(10 * time.Minute)
		for _, what := range []struct{ reason, title string }{{check.ConnectionRefused, " monitors are down"}, {"", " monitors are up again"}} {
			l.fail(what.reason, dying...)
			f.pass(10 * time.Minute)
			got, total := f.heard(), 0
			for _, m := range got {
				parts := strings.Split(m, " | ")
				var n int
				if _, err := fmt.Sscanf(parts[1], "%d"+what.title, &n); err != nil {
					n = 1 // it is about one alone
				} else if names := strings.Split(strings.ReplaceAll(strings.TrimSuffix(parts[2], "."), " and ", ", "), ", "); len(names) != min(n, 21) ||
					n > 20 && names[20] != fmt.Sprintf("%d more", n-20) || !strings.HasPrefix(names[0], "s-") && !strings.HasPrefix(names[0], "t-") {
					t.Errorf("a message about %d monitors names %q", n, names)
				}
				total += n
			}
			if len(got) > 3 || total != 130 {
				t.Errorf("130 changes take %d messages about %d monitors: %q", len(got), total, got)
			}
		}
		f.pass(time.Hour)
		f.wantHeard("later")
		for _, id := range append(dying, living...) {
			if s := f.state(id); !strings.HasPrefix(s, "up since ") {
				t.Fatalf("at the end a monitor is %s", s)
			}
		}
	})

	// One goes up and down for hours, and then stays down.
	inFleet(t, func(f *fleet) {
		script := f.plays()
		d := website("shop")
		d.IntervalSeconds, d.DownAfter, d.UpAfter = 30, 1, 1
		id := f.add(d)
		f.pass(5 * time.Minute)
		script.set(id, strings.Repeat("sp", 200)+"s")
		f.pass(3*time.Hour + 20*time.Minute + 10*time.Second)
		f.pass(time.Hour)
		got := f.heard()
		if n := f.perHour(); n != 10 || len(got) < 30 || len(got) > 44 {
			t.Errorf("one alert takes %d messages in an hour, %d in all", n, len(got))
		}
		for i, m := range got {
			if strings.HasPrefix(m, "firing") != (i%2 == 0) {
				t.Fatalf("message %d is %q, and the one before it %q", i, m, got[max(0, i-1)])
			}
		}
		if last := got[len(got)-1]; !strings.HasPrefix(last, "firing critical - | shop is down | shop has not passed a check since "+date(f.details(admin, id).Monitor.Since)) {
			t.Errorf("the last message is %q", last)
		}
		f.pass(time.Hour)
		f.wantHeard("later")
	})

	// Forty do so for two hours, and a target of the same host dies beside them.
	inFleet(t, func(f *fleet) {
		var mu sync.Mutex
		falls := map[string]bool{}
		flapping := map[string]bool{}
		f.answers(func(_ string, c check.Check, at time.Time) (check.Result, time.Duration) {
			mu.Lock()
			defer mu.Unlock()
			if falls[c.ID] || flapping[c.ID] && (at.Unix()+int64(len(c.Target))*17+int64(controller.Turn(c.ID, 200)))%200 < 100 {
				return ended(check.WrongStatus), time.Millisecond
			}
			return passed(), time.Millisecond
		})
		ids := f.websites("f", "ctl", 40)
		dies, other := f.add(website("dies")), f.at("other", "", "web-1")
		f.pass(5 * time.Minute)
		mu.Lock()
		for _, id := range ids {
			flapping[id] = true
		}
		mu.Unlock()
		f.pass(90 * time.Minute)
		if n := len(f.heard()); n < 50 {
			t.Fatalf("40 monitors that flap take %d messages, so this shows nothing", n)
		}
		mu.Lock()
		falls[dies], falls[other] = true, true
		mu.Unlock()
		// told is how long it takes from the time when monitor id is down until that is told.
		told := func(id string) time.Duration {
			f.until(func() bool { return strings.HasPrefix(f.state(id), "down since ") })
			down := f.wall.Now()
			f.until(func() bool {
				return f.number(`SELECT count(*) FROM monitors_alerts WHERE ref = ? AND told = 'firing'`, id) == 1
			})
			return f.wall.Now().Sub(down)
		}
		if d := told(other); d > time.Second {
			t.Errorf("that a target of another host is down was told after %v", d)
		}
		if d := told(dies); d > 10*time.Minute {
			t.Errorf("that a target of the same host is down was told after %v", d)
		}
		f.pass(30 * time.Minute)
		if n := f.perHour(); n > 67 || n < 60 { // of which one is about the other host
			t.Errorf("40 monitors that flap take %d messages in an hour", n)
		}
		t.Logf("the busiest hour has %d messages", f.perHour())
	})
}

// deliveries are the events since the last call with the channels that take them, as "firing shop is down: ops web-team".
func (f *fleet) deliveries() (out []string) {
	f.Helper()
	synctest.Wait()
	rows, err := f.db.Read().Query(`SELECT e.rowid, substr(e.kind, 7) || ' ' || e.title || ': ' || coalesce((SELECT group_concat(channel_id, ' ' ORDER BY channel_id)
		FROM notify_deliveries WHERE event_id = e.id), '') FROM notify_events e WHERE e.rowid > ? ORDER BY e.rowid`, f.seen)
	if err != nil {
		f.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var line string
		if err := rows.Scan(&f.seen, &line); err != nil {
			f.Fatal(err)
		}
		out = append(out, line)
	}
	return out
}

func TestAlertReceivers(t *testing.T) {
	inFleet(t, func(f *fleet) {
		f.sql(`INSERT INTO core_host_groups (id, name, created_at) VALUES ('web', 'web', '2026-12-22T14:00:00Z')`)
		f.sql(`INSERT INTO core_host_group_members (group_id, host_id) VALUES ('web', 'web-1')`)
		f.channel("web-team", "web")
		planned := func(d controller.Definition) string {
			p, err := f.plan("monitor.create", d)
			if err != nil {
				t.Fatal(err)
			}
			return lines(p)[2]
		}
		of := func(name, host string) controller.Definition {
			d := website(name)
			d.Kind, d.Target, d.HostID = "tcp", name+".example.com:22", host
			return d
		}
		if got := planned(of("nobodys", "")); got != "  no notification channel takes its alerts" {
			t.Errorf("without a channel for all hosts the plan says %q", got)
		}
		nobodys, webs := f.add(of("nobodys", "")), f.add(of("webs", "web-1"))
		if n := f.list(admin).Untold; n == nil || *n != 1 {
			t.Errorf("the alerts of %s monitors reach nobody, want 1", short(n))
		}
		l := f.apart()
		f.add(of("lives", "web-1"))
		f.pass(5 * time.Minute)
		change := func(reason string, want ...string) {
			t.Helper()
			l.fail(reason, nobodys, webs)
			f.pass(5 * time.Minute)
			if got := f.deliveries(); !same(got, want) {
				t.Errorf("the deliveries are %q, want %q", got, want)
			}
		}
		change(check.WrongStatus, "firing nobodys is down: ", "firing webs is down: web-team")
		change("", "resolved nobodys is up again: ", "resolved webs is up again: web-team")
		f.channel("ops", "")
		if got := planned(of("new", "web-1")); got != "  its alerts go to ops and web-team" {
			t.Errorf("with both channels the plan says %q", got)
		}
		if n := f.list(admin).Untold; n == nil || *n != 0 {
			t.Errorf("the alerts of %s monitors reach nobody, want 0", short(n))
		}
		change(check.WrongStatus, "firing nobodys is down: ops", "firing webs is down: ops web-team")
	})
}

func TestEditAndAlert(t *testing.T) {
	inFleet(t, func(f *fleet) {
		f.sql(`INSERT INTO core_host_groups (id, name, created_at) VALUES ('web', 'web', '2026-12-22T14:00:00Z')`)
		f.sql(`INSERT INTO core_host_group_members (group_id, host_id) VALUES ('web', 'web-1')`)
		f.channel("web-team", "web")
		f.sql(`UPDATE notify_channels SET min_severity = 'critical'`)
		l := f.apart()
		d := website("shop")
		d.HostID = "web-1"
		id := f.add(d)
		f.pass(5 * time.Minute)
		l.fail(check.WrongStatus, id)
		f.pass(5 * time.Minute)
		if got := f.deliveries(); !same(got, []string{"firing shop is down: web-team"}) {
			t.Fatalf("the deliveries are %q", got)
		}
		d.Name, d.Severity, d.HostID = "store", "warning", ""
		f.run("monitor.update", controller.UpdateInput{ID: id, Definition: d})
		f.pass(5 * time.Minute)
		if got := f.deliveries(); len(got) != 0 {
			t.Errorf("after an edit of the name, the severity and the host the deliveries are %q", got)
		}
		f.wantAlerts("after that edit", "firing critical - (1): store is down | The server answered 0")
		l.fail("", id)
		f.pass(5 * time.Minute)
		if got := f.deliveries(); !same(got, []string{"resolved store is up again: web-team"}) {
			t.Errorf("once it is up again the deliveries are %q", got)
		}
		// The next one goes by the new settings.
		l.fail(check.WrongStatus, id)
		f.pass(5 * time.Minute)
		f.wantAlerts("the next time", "firing warning - (1): store is down | The server answered 0")
		f.deliveries()
		d.Target = "https://store.example.org"
		l.fail("", id)
		f.run("monitor.update", controller.UpdateInput{ID: id, Definition: d})
		f.pass(5 * time.Minute)
		if got := f.deliveries(); len(got) != 0 {
			t.Errorf("after an edit of the address the deliveries are %q", got)
		}
		f.wantAlerts("after an edit of the address")
	})
}

// TestAddressStaysInside gives a monitor every end that a check and its host can have, and looks for what may be a token.
func TestAddressStaysInside(t *testing.T) {
	inFleet(t, func(f *fleet) {
		var log strings.Builder
		var mu sync.Mutex
		f.stop()
		f.log = slog.New(slog.NewTextHandler(writer(func(b []byte) (int, error) {
			mu.Lock()
			defer mu.Unlock()
			return log.Write(b)
		}), &slog.HandlerOptions{Level: slog.LevelDebug}))
		f.begin()
		d := website("shop") // whose query holds t0ken
		d.ExpectText, d.HostID, d.PlaceID, d.DownAfter = "w0rd", "web-2", "web-1", 1
		id, _ := f.add(d), f.at("neighbour", "web-1", "web-1")
		f.pass(5 * time.Minute)
		l := f.apart()
		for n := 1; check.Reason(n) != ""; n++ {
			if reason := check.Reason(n); check.Outcome(reason) != "" {
				l.fail(reason, id)
				f.pass(12 * time.Minute)
				l.fail("", id)
				f.pass(5 * time.Minute)
			}
		}
		for _, err := range []error{offline, unavailable, unsupported, errors.New("api: POST actions/monitors.check.run/v1/read: EOF")} {
			f.fail("web-1", err)
			f.pass(15 * time.Minute)
			f.fail("web-1", nil)
			f.pass(5 * time.Minute)
		}
		l.fail(check.Timeout, id)
		f.pass(5 * time.Minute)
		if n := f.number(`SELECT count(DISTINCT substr(body, 40)) FROM notify_events`); n < 15 {
			t.Errorf("only %d different messages were sent, so this shows little", n)
		}
		var all strings.Builder
		for _, table := range []string{"notify_events", "monitors_alerts", "monitors_places", "monitors_changes", "monitors_state"} {
			rows, err := f.db.Read().Query(`SELECT * FROM ` + table)
			if err != nil {
				t.Fatal(err)
			}
			columns, _ := rows.Columns()
			for rows.Next() {
				row := make([]any, len(columns))
				for i := range row {
					row[i] = new(any)
				}
				if err := rows.Scan(row...); err != nil {
					t.Fatal(err)
				}
				for _, v := range row {
					fmt.Fprintln(&all, *v.(*any))
				}
			}
			_ = rows.Close()
		}
		all.WriteString(short(get[controller.AlertList](f.env, admin, "alert.list", controller.NoInput{})))
		for _, ids := range [][]string{{id}, {id, "nope"}} {
			raw, err := f.env.read(operator, "monitor.check", controller.CheckInput{IDs: ids})
			fmt.Fprintln(&all, string(raw), err)
		}
		f.stop()
		all.WriteString(log.String())
		if text := all.String(); !strings.Contains(text, "a host cannot check") || strings.Contains(text, "t0ken") || strings.Contains(text, "w0rd") || strings.Contains(text, "/health") {
			t.Errorf("what may be a token stands in %s", text)
		}
	})
}

type writer func(b []byte) (int, error)

func (w writer) Write(b []byte) (int, error) { return w(b) }
