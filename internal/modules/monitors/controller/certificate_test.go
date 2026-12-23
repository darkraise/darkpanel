package controller

import (
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/modules/monitors/check"
)

// behind is a server behind a name, whose certificate ends so many days after the start.
type behind struct {
	address string
	ends    int64
}

// sees lets a check at at, seconds after the start, reach s, whose certificate ends after ends days.
func (k *known) sees(s behind, ends, at int64) {
	start := moment(0).Unix()
	k.show(check.Certificate{NotBefore: time.Unix(start, 0), NotAfter: time.Unix(start+ends*day, 0), Address: s.address}, start+at)
}

// counts is after how many days from the start the certificate of k that counts ends, and so the later one last seen.
func (k *known) counts() string {
	days := func(at int64) int64 { return (at - moment(0).Unix()) / day }
	if k.certNewer == 0 {
		return fmt.Sprint(days(k.certUntil))
	}
	return fmt.Sprintf("%d, newer %d", days(k.certUntil), days(k.certNewer))
}

// TestServerThatWasForgotten renews all servers behind a name but the first. That one goes on counting, whichever of
// them answers a check, and also after the host that checks was away.
func TestServerThatWasForgotten(t *testing.T) {
	const renewed = 80
	for _, tt := range []struct {
		name    string
		servers []behind
		falsely int // how often a later certificate can count for a moment
	}{
		{"two with one certificate", []behind{{"192.0.2.1", 12}, {"192.0.2.2", 12}}, 0},
		{"two with their own", []behind{{"192.0.2.1", 13}, {"192.0.2.2", 12}}, 0},
		{"three with their own", []behind{{"192.0.2.1", 12}, {"192.0.2.2", 13}, {"192.0.2.3", 11}}, 0},
		// Nothing tells such an address from a single server before it goes back to the earlier certificate.
		{"two at one address", []behind{{"192.0.2.1", 12}, {"192.0.2.1", 12}}, 1},
		{"two at one address, and one at another", []behind{{"192.0.2.1", 12}, {"192.0.2.1", 12}, {"192.0.2.2", 12}}, 1},
	} {
		for _, interval := range []int64{60, 900, 3600} {
			for seed := range uint64(100) {
				r := rand.New(rand.NewPCG(seed, uint64(interval))) //nolint:gosec // G404: a play that can be repeated
				k, forgotten := &known{}, moment(0).Unix()+tt.servers[0].ends*day
				later, falsely := false, 0
				for n := range int64(300) {
					s := r.IntN(len(tt.servers))
					ends, at := tt.servers[s].ends, n*interval
					if s > 0 && n >= 100 {
						ends = renewed
					}
					if n >= 200 {
						at += day
					}
					if k.sees(tt.servers[s], ends, at); k.certUntil > forgotten && !later && n > 50 {
						falsely++
					}
					later = k.certUntil > forgotten
				}
				if falsely > tt.falsely {
					t.Errorf("%s, every %d s, seed %d: %d times the certificate that was not renewed does not count, want %d at most", tt.name, interval, seed, falsely, tt.falsely)
					break
				}
			}
		}
	}
}

// TestWhenARenewalCounts shows how many checks it takes until a later certificate counts.
func TestWhenARenewalCounts(t *testing.T) {
	const minute = 60
	a, b := behind{"192.0.2.1", 12}, behind{"192.0.2.2", 13}
	type seen struct {
		by   behind
		ends int64
		want string
	}
	for _, tt := range []struct {
		name  string
		every int64
		seen  []seen
	}{
		{"a single server", 60 * minute, []seen{{a, 12, "12"}, {a, 80, "12, newer 80"}, {a, 80, "80"}}},
		{"one that got another certificate before", 60 * minute, []seen{{a, 300, "300"}, {a, 12, "12"}, {a, 80, "12, newer 80"}, {a, 80, "80"}}},
		{"two, one after the other", 60 * minute, []seen{{a, 12, "12"}, {b, 13, "12, newer 13"}, {a, 80, "12, newer 80"}, {b, 13, "12, newer 13"}, {a, 80, "13, newer 80"},
			{b, 13, "13"}, {b, 90, "13, newer 90"}, {a, 80, "13, newer 80"}, {b, 90, "80, newer 90"}}},
		{"an address that goes back", 60 * minute, []seen{{a, 12, "12"}, {a, 80, "12, newer 80"}, {a, 12, "12"}, {a, 80, "12, newer 80"}, {a, 80, "12, newer 80"}, {a, 80, "12, newer 80"}}},
		{"one that goes back once the later one counts", 60 * minute, []seen{{a, 12, "12"}, {a, 80, "12, newer 80"}, {a, 80, "80"}, {a, 12, "12"}, {a, 80, "12, newer 80"}, {a, 80, "12, newer 80"}}},
	} {
		k := &known{}
		for i, s := range tt.seen {
			if k.sees(s.by, s.ends, int64(i)*tt.every); k.counts() != s.want {
				t.Errorf("%s: after check %d the certificate ends after %s days, want %s", tt.name, i+1, k.counts(), s.want)
				break
			}
		}
	}

	// A server that nobody reaches any more, and an address behind which all servers were renewed: an hour and 60 checks.
	for _, every := range []int64{30, minute, 60 * minute} {
		for what, left := range map[string][]seen{"a server that left the name": {{by: a, ends: 12}}, "an address of several servers": {{by: b, ends: 12}, {by: b, ends: 80}, {by: b, ends: 12}}} {
			k, at := &known{}, int64(0)
			for _, s := range left {
				k.sees(s.by, s.ends, at)
				at += every
			}
			n := 0
			for ; k.counts() != "80" && n < 1000; n++ {
				k.sees(b, 80, at)
				at += every
			}
			if want := max(60, int(3600/every)); n != want {
				t.Errorf("%s, every %d s: its certificate counts for %d checks more, want %d", what, every, n, want)
			}
		}
	}

	// Of a network with many addresses a few are remembered.
	k := &known{}
	for n := range int64(1000) {
		k.sees(behind{address: fmt.Sprintf("192.0.2.%d", n%200)}, 12, n*minute)
	}
	if len(k.certServers) > 1000 {
		t.Errorf("of 200 addresses this is kept: %s", k.certServers)
	}
	for n := range int64(61) {
		k.sees(behind{address: fmt.Sprintf("192.0.2.%d", n)}, 80, (1000+n)*minute)
	}
	if k.counts() != "80" {
		t.Errorf("an hour after all of 200 addresses were renewed the certificate ends after %s days", k.counts())
	}
}
