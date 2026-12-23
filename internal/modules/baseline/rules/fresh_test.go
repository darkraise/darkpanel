package rules

import (
	"encoding/json"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/baseline/facts"
	"github.com/darkraise/darkpanel/internal/modules/baseline/report"
	"github.com/darkraise/darkpanel/internal/modules/firewall"
)

// recorded is a fresh host as one of the files in testdata/fresh holds it:
// what it answered to the six reads of a check, or why it did not. Containers
// of the five systems answered the files that are named after a system alone,
// machines the others, which TestM13BaselineProbe in test/harness writes.
func recorded(t *testing.T, file string) *fixture {
	t.Helper()
	raw, err := fs.ReadFile(os.DirFS("testdata/fresh"), file)
	if err != nil {
		t.Fatal(err)
	}
	var head struct {
		RecordedAt time.Time                                `json:"recordedAt"`
		Failed     map[string]struct{ Code, Detail string } `json:"failed"`
	}
	var answers map[string]json.RawMessage
	for _, into := range []any{&head, &answers} {
		if err := json.Unmarshal(raw, into); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
	}
	answer := func(read string) (json.RawMessage, error) {
		if why, ok := head.Failed[read]; ok {
			return nil, errcode.New(errcode.Code(why.Code), why.Detail)
		}
		if answers[read] == nil {
			t.Fatalf("%s holds neither an answer of %s nor why there is none", file, read)
		}
		return answers[read], nil
	}
	f := &fixture{joined: head.RecordedAt, now: head.RecordedAt}
	seen, err := answer("baseline.host.facts")
	if err == nil {
		f.Facts, err = DecodeFacts(seen)
	}
	if err != nil {
		t.Fatalf("%s: the facts: %v", file, err)
	}
	f.Exposure = Answer[firewall.ExposureView](answer("firewall.exposure"))
	f.Updates = Answer[Updates](answer("system.updates"))
	f.AutoUpdates = Answer[AutoUpdates](answer("system.autoupdates"))
	f.Reboot = Answer[Reboot](answer("system.reboot"))
	f.Fail2ban = Answer[Fail2ban](answer("fail2ban.status.get"))
	Clean(&f.Answers)
	return f
}

// shows holds what f is judged by against want, the severity of each check
// that has a finding and "unknown" for each that could not be made. Every
// other check passed or does not apply.
func (f *fixture) shows(t *testing.T, want map[string]string) {
	t.Helper()
	got := map[string]string{}
	about := map[string][]string{}
	for _, o := range f.judge().Outcomes {
		var words []string
		for _, one := range o.Findings {
			words = append(words, one.Severity)
			about[o.ID] = append(about[o.ID], one.Data.Title+" ("+one.Data.Read+")")
		}
		if o.Reason != "" && o.Outcome != report.OutcomeNotApplicable {
			words = append(words, report.OutcomeUnknown)
			about[o.ID] = append(about[o.ID], o.Reason)
		}
		if words != nil {
			got[o.ID] = strings.Join(words, ", ")
		}
	}
	both := maps.Clone(got)
	maps.Copy(both, want)
	for _, id := range slices.Sorted(maps.Keys(both)) {
		if got[id] != want[id] {
			t.Errorf("%s is %q, want %q: %s", id, got[id], want[id], strings.Join(about[id], "; "))
		}
	}
}

// TestFreshSystems holds the rules to what fresh hosts answered: a host that
// nobody touched shows what its owner has to do, and nothing else.
func TestFreshSystems(t *testing.T) {
	files, err := fs.Glob(os.DirFS("testdata/fresh"), "*.json")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, file := range files {
		t.Run(strings.TrimSuffix(file, ".json"), func(t *testing.T) {
			f := recorded(t, file)
			host, updates, automatic := f.Facts.OS, f.Updates.Answer, f.AutoUpdates.Answer
			if host == nil || updates == nil || automatic == nil {
				t.Fatalf("no answer about the system, the updates or automatic updates: %v, %v", f.Updates.Err, f.AutoUpdates.Err)
			}
			system := host.ID + " " + host.Version
			seen[system] = true

			want := map[string]string{"firewall.off": report.SeverityMedium}
			if system == "ubuntu 22.04" {
				want["os.ended"] = report.SeverityLow
			}
			if host.Container == "" { // a container has the kernel of another machine
				if host.ID == "debian" {
					want["kernel.ptrace"] = report.SeverityLow
				}
				if system == "debian 12" {
					want["net.rp-filter"] = report.SeverityLow
				}
				if k := f.Facts.Kernel; k != nil && !k.ClockSet && host.UptimeSeconds < 900 {
					want["time.unsynced"] = report.OutcomeUnknown
				}
			}
			fixes := slices.ContainsFunc(updates.Upgradable, func(u Upgradable) bool { return u.Security && u.From != "" }) ||
				slices.ContainsFunc(updates.HeldBack, func(h Held) bool { return h.Security })
			archive, dated := moment(updates.SecurityArchiveAt)
			setUp := func(installed bool) map[string]string {
				out := maps.Clone(want)
				neglected := report.SeverityMedium
				switch {
				case !dated || f.now.Sub(archive) > archiveOld: // apt has not run yet, and the image may hold old lists
					out["apt.stale"], out["updates.security"] = report.SeverityMedium, report.OutcomeUnknown
				case fixes && installed:
					out["updates.security"] = report.SeverityMedium
				case fixes:
					out["updates.security"], neglected = report.SeverityHigh, report.SeverityHigh
				}
				if !installed {
					out["updates.automatic"] = neglected
				}
				return out
			}
			f.shows(t, setUp(automatic.Installed))

			// An installer asks for an account with a password, which opens SSH too,
			// and Debian's leaves unattended-upgrades out.
			*automatic = AutoUpdates{Timers: true}
			f.Facts.Accounts = append(f.Facts.Accounts, facts.Account{Name: "anna", UID: 4242, Login: true, Password: "set", Scheme: "yescrypt", Groups: []string{"anna", "sudo"}})
			f.Facts.SSH.Settings["passwordauthentication"] = []string{"yes"}
			f.Facts.SSH.Passwords = []facts.Password{{Account: "anna", Ways: []string{"password"}}}
			want["ssh.password"] = report.SeverityHigh
			if system != "debian 13" && system != "ubuntu 26.04" { // their sshd slows guessing down by itself
				want["ssh.guessing"] = report.SeverityMedium
			}
			f.shows(t, setUp(false))
		})
	}
	for _, system := range []string{"debian 12", "debian 13", "ubuntu 22.04", "ubuntu 24.04", "ubuntu 26.04"} {
		if !seen[system] {
			t.Errorf("no recording of %s", system)
		}
	}
}
