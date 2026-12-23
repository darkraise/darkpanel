package controller_test

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/darkraise/darkpanel/internal/modules/monitors/check"
	"github.com/darkraise/darkpanel/internal/modules/monitors/controller"
	"github.com/darkraise/darkpanel/internal/netguard"
)

// firstYear and lastYear are the first and the last moment that JSON can write, in a zone that is hours ahead of UTC: a
// time that is stored is written in UTC again.
func firstYear(hours int) time.Time {
	return time.Date(0, 1, 1, 0, 0, 0, 0, time.FixedZone("", hours*3600))
}
func lastYear(hours int) time.Time {
	return time.Date(9999, 12, 31, 23, 59, 59, 0, time.FixedZone("", hours*3600))
}

func TestAnswerIsNotTrusted(t *testing.T) {
	inFleet(t, func(f *fleet) {
		f.answers(func(_ string, c check.Check, _ time.Time) (check.Result, time.Duration) {
			r := passed()
			if c.Kind == check.KindTLS {
				r.Status = 0
				r.Certificate = &check.Certificate{NotBefore: t0.Add(-time.Hour), NotAfter: t0.Add(90 * 24 * time.Hour), Issuer: "Test CA", Faults: []string{}, Address: r.Address}
			}
			return r, time.Millisecond
		})
		f.pass(5*time.Minute + 500*time.Millisecond) // so that nothing falls on a tick
		mine := f.add(controller.Definition{Name: "mine", Kind: "tls", Target: "mail.example.com:993", PlaceID: "web-1"})
		port := f.add(controller.Definition{Name: "port", Kind: "tcp", Target: "db.lan:5432", PlaceID: "web-1"})
		theirs := f.at("theirs", "", "web-2")
		f.pass(time.Minute)

		about := func(id string) string {
			d := f.details(admin, id)
			d.Uptime, d.Days, d.Monitor.Measured30 = nil, nil, nil // they go on with the time
			return short(d) + short(f.number(`SELECT count(*) FROM monitors_results WHERE monitor = (SELECT n FROM monitors_monitors WHERE id = ?)`, id))
		}
		// lie lets web-1 change its results about the monitor id until it has answered about it once more.
		lie := func(id string, change func(r *check.Result, out *check.RunOutput)) {
			told := make(chan struct{}, 100)
			f.garbles("web-1", func(out check.RunOutput) json.RawMessage {
				for i := range out.Results {
					if out.Results[i].ID == id {
						told <- struct{}{}
						r := out.Results[i]
						change(&r, &out)
						out.Results[i] = r
						break
					}
				}
				raw, err := json.Marshal(out)
				if err != nil {
					t.Error(err)
				}
				return raw
			})
			f.until(func() bool { return len(told) > 0 })
			f.garbles("web-1", nil)
		}
		for name, change := range map[string]func(r *check.Result){
			"no outcome":                        func(r *check.Result) { r.Outcome = "" },
			"an unknown outcome":                func(r *check.Result) { r.Outcome = "bad" },
			"an unknown reason":                 func(r *check.Result) { r.Outcome, r.Reason = "failed", "bored" },
			"a reason with another outcome":     func(r *check.Result) { r.Outcome, r.Reason = "ok", "timeout" },
			"a failure without a reason":        func(r *check.Result) { r.Outcome = "failed" },
			"a reason of the controller":        func(r *check.Result) { r.Outcome, r.Reason = "unmeasured", "place_revoked" },
			"a reason of the controller alone":  func(r *check.Result) { r.Outcome, r.Reason = "", "stopped" },
			"a negative time":                   func(r *check.Result) { r.Ms = -1 },
			"a time beyond the batch":           func(r *check.Result) { r.Ms = 45_001 },
			"a negative start":                  func(r *check.Result) { r.StartedMs = -1 },
			"a start beyond the batch":          func(r *check.Result) { r.StartedMs = 45_001 },
			"a negative status":                 func(r *check.Result) { r.Status = -1 },
			"a status of four digits":           func(r *check.Result) { r.Status = 1000 },
			"no address":                        func(r *check.Result) { r.Address = "" },
			"no network":                        func(r *check.Result) { r.Network = "" },
			"an unknown network":                func(r *check.Result) { r.Network = "moon" },
			"no such address":                   func(r *check.Result) { r.Address = "192.0.2.256" },
			"an address with a zone":            func(r *check.Result) { r.Address, r.Network = "fe80::1%\x1b[31m", "private" },
			"an address in another form":        func(r *check.Result) { r.Address = "2001:DB8::1" },
			"public for a private address":      func(r *check.Result) { r.Address = "10.0.0.1" },
			"nearby for a private address":      func(r *check.Result) { r.Address, r.Network = "10.0.0.1", "nearby" },
			"tailnet for a public address":      func(r *check.Result) { r.Network = "tailnet" },
			"private for a public address":      func(r *check.Result) { r.Network = "private" },
			"control characters in a host":      func(r *check.Result) { r.FinalHost = "shop\x1b[31m" },
			"a host that is a sentence":         func(r *check.Result) { r.FinalHost = "call this number" },
			"a host that is too long":           func(r *check.Result) { r.FinalHost = strings.Repeat("a.", 127) },
			"an unknown fault":                  func(r *check.Result) { r.Faults = []string{"ugly"} },
			"a fault twice":                     func(r *check.Result) { r.Faults = []string{"expired", "expired"} },
			"an unknown fault of a certificate": func(r *check.Result) { r.Certificate.Faults = []string{"expired,ugly"} },
			"control characters in an issuer":   func(r *check.Result) { r.Certificate.Issuer = "Test\nCA" },
			"an issuer that is too long":        func(r *check.Result) { r.Certificate.Issuer = strings.Repeat("a", 65) },
			"a certificate from nowhere":        func(r *check.Result) { r.Certificate.Address = "there" },
			"an end after the year 9999":        func(r *check.Result) { r.Certificate.NotAfter = lastYear(-23) },
			"an end before the year 0":          func(r *check.Result) { r.Certificate.NotAfter = firstYear(23) },
			"a beginning after the year 9999":   func(r *check.Result) { r.Certificate.NotBefore = lastYear(-1) },
			"a beginning before the year 0":     func(r *check.Result) { r.Certificate.NotBefore = firstYear(1) },
		} {
			before := about(mine)
			lie(mine, func(r *check.Result, _ *check.RunOutput) { change(r) })
			if after := about(mine); after != before {
				t.Errorf("%s made of the monitor\n%s\nwhich was\n%s", name, after, before)
			}
			f.pass(time.Minute + 10*time.Second)
			if after := about(mine); after == before {
				t.Fatalf("after %s an honest answer is not taken either", name)
			}
		}
		// A port shows no certificate.
		before := about(port)
		lie(port, func(r *check.Result, _ *check.RunOutput) {
			r.Certificate = &check.Certificate{NotAfter: t0, Issuer: "Test CA", Address: "192.0.2.1"}
		})
		if after := about(port); after != before {
			t.Errorf("a port with a certificate is %s, which was %s", after, before)
		}

		// What nobody asked for, and a second opinion.
		before = about(theirs)
		bad := ended(check.ConnectionRefused)
		n := len(f.checks(theirs))
		for range 3 {
			lie(mine, func(_ *check.Result, out *check.RunOutput) {
				for _, id := range []string{theirs, "unknown", "", mine} {
					bad.ID = id
					out.Results = append(out.Results, bad)
				}
			})
		}
		if m := f.details(admin, mine).Monitor; m.State != "up" || m.Run != nil || !m.Last.Passed {
			t.Errorf("after a second result of the same check the monitor is %s", short(m))
		}
		if len(f.checks(theirs)) == n { // else its own host has said something new
			if after := about(theirs); after != before {
				t.Errorf("another host made of the monitor\n%s\nwhich was\n%s", after, before)
			}
		}
		if m := f.details(admin, theirs).Monitor; m.State != "up" || m.Run != nil {
			t.Errorf("another host made of the monitor %s", short(m))
		}

		// No check begins after its answer came.
		lie(mine, func(r *check.Result, _ *check.RunOutput) { r.StartedMs = 40_000 })
		if ahead := int64(f.number(`SELECT max(checked_at) FROM monitors_state`)) - f.wall.Now().Unix(); ahead > 0 {
			t.Errorf("the last check began %d s from now", ahead)
		}

		// A host that goes on like that is one that does not answer.
		f.garbles("web-1", func(out check.RunOutput) json.RawMessage {
			for i := range out.Results {
				out.Results[i].Ms = -1
			}
			raw, _ := json.Marshal(out)
			return raw
		})
		sent := len(f.checks(mine))
		f.pass(5 * time.Minute)
		if s := f.state(mine); !strings.HasPrefix(s, "unmeasured since ") || !strings.HasSuffix(s, ": web-1 did not answer") {
			t.Errorf("a monitor whose results cannot be used is %s", s)
		}
		if n := len(f.checks(mine)) - sent; n > 6 {
			t.Errorf("in 5 minutes it was checked %d times", n)
		}
		// Yet it did answer, so what a hostile target makes of one result does not keep the host from checking others.
		for _, p := range f.list(admin).Places {
			if p.Problem != "" {
				t.Errorf("a host whose results cannot be used is %s", short(p))
			}
		}
	})
}

func FuzzAnswer(f *testing.F) {
	honest := passed()
	honest.ID, honest.FinalHost = "web", "login.example.com"
	honest.Certificate = &check.Certificate{NotBefore: t0, NotAfter: t0.Add(time.Hour), Issuer: "Test CA", Faults: []string{check.Expired}, Address: "2001:db8::1"}
	refused := ended(check.BadCertificate)
	refused.ID, refused.Faults, refused.Address, refused.Network = "mail", []string{check.WrongName, check.SelfSigned}, "10.0.0.1", "local"
	unable := check.Result{ID: "port", Outcome: check.Unmeasured, Reason: check.PlaceRefused}
	for _, r := range [][]check.Result{{honest}, {refused, unable}, {honest, refused, unable, honest}, {}} {
		raw, err := json.Marshal(check.RunOutput{Results: r})
		if err != nil {
			f.Fatal(err)
		}
		f.Add(raw)
	}
	f.Add([]byte(`{"results":[{"id":"web","outcome":"failed","reason":"status","status":503,"address":"fe80::1%eth0\u001b","network":"private"}]}`))
	f.Add([]byte(`{"results":[{"id":"ping","outcome":"ok","certificate":{"issuer":"\u202e"}}]}`))
	f.Add([]byte(`{"results":[{"id":"web","outcome":"ok","certificate":{"address":"192.0.2.1","notBefore":"0000-01-01T00:00:00+23:00"}},` +
		`{"id":"mail","outcome":"ok","certificate":{"address":"192.0.2.1","notAfter":"9999-12-31T23:59:59-23:00"}}]}`))
	f.Add([]byte(`[1`))
	kinds := map[string]string{"web": check.KindHTTP, "mail": check.KindTLS, "port": check.KindTCP, "ping": check.KindPing}
	plain := func(s string, most int) bool {
		return utf8.RuneCountInString(s) <= most && !strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsPrint(r) })
	}
	known := func(faults []string) bool {
		return !slices.ContainsFunc(faults, func(name string) bool {
			return !slices.Contains([]string{"expired", "not_yet_valid", "wrong_name", "self_signed", "unknown_authority", "incomplete_chain",
				"expired_intermediate", "invalid_chain"}, name)
		})
	}
	writable := func(at time.Time) bool {
		_, err := at.UTC().MarshalJSON()
		return err == nil
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		found, err := controller.Accepted(raw, kinds)
		if err != nil && len(found) > 0 {
			t.Errorf("beside %v there are results", err)
		}
		for id, r := range found {
			kind, asked := kinds[id]
			switch {
			case !asked || r.ID != id:
				t.Errorf("a result for %q, which nobody asked for", id)
			case check.Outcome(r.Reason) != r.Outcome || !slices.Contains([]string{"ok", "failed", "unmeasured", "skipped"}, r.Outcome):
				t.Errorf("the outcome %q with the reason %q", r.Outcome, r.Reason)
			case min(r.StartedMs, r.Ms, r.Status) < 0 || max(r.StartedMs, r.Ms) > 45_000 || r.Status > 999:
				t.Errorf("the numbers %d, %d, %d", r.StartedMs, r.Ms, r.Status)
			case !plain(r.FinalHost, 253) || strings.Contains(r.FinalHost, " "):
				t.Errorf("the host %q", r.FinalHost)
			case !known(r.Faults):
				t.Errorf("the faults %q", r.Faults)
			}
			if r.Address != "" || r.Network != "" {
				a, err := netip.ParseAddr(r.Address)
				if err != nil || a.Zone() != "" || !plain(r.Address, 45) || (r.Network == "public" || r.Network == "nearby") && netguard.Network(a) != "public" ||
					r.Network == "tailnet" && netguard.Network(a) != "tailnet" || !slices.Contains([]string{"public", "nearby", "tailnet", "private", "local"}, r.Network) {
					t.Errorf("the address %q in the network %q", r.Address, r.Network)
				}
			}
			if c := r.Certificate; c != nil && (kind != "http" && kind != "tls" || !plain(c.Issuer, 64) || !known(c.Faults) || !plain(c.Address, 45) ||
				!writable(c.NotBefore) || !writable(c.NotAfter)) {
				t.Errorf("for a %s the certificate %s", kind, fmt.Sprintf("%+v", *c))
			}
		}
	})
}
