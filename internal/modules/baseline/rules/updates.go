package rules

import (
	"cmp"
	"fmt"
	"maps"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/modules/baseline/facts"
	"github.com/darkraise/darkpanel/internal/modules/baseline/report"
)

// stuck are the remedies of packages that apt keeps back without a hold.
var stuck = []remedy{
	{cause: "blocked", scope: admin,
		text:     "Another package stands in the way of: {names}. The command names it and changes nothing.",
		commands: []command{{label: "Find what is in the way", line: "sudo apt-get -s install {names}"}}},
	{cause: "phased", scope: admin,
		text:     "These are handed out step by step, and they reach this host by themselves within days: {names}. The command does not wait.",
		commands: []command{{label: "Install them now", line: "sudo apt-get -o APT::Get::Always-Include-Phased-Updates=true install {names}"}}},
}

var unhold = command{label: "Release the packages", line: "sudo apt-mark unhold {names}"}

var updateChecks = []Check{
	{
		ID: "os.ended", Title: "End of support", Group: "Updates", Since: 1,
		Expected: "A release that gets security updates",
		Why:      "After this day new holes stay open while everybody can read about them.",
		judge:    (*host).ended,
		remedies: []remedy{
			{cause: "ubuntu", scope: admin, text: "Make a backup first. Then upgrade to the next release.",
				commands: []command{{label: "Upgrade the release", line: "sudo do-release-upgrade"}}},
			{cause: "debian", scope: admin,
				text: "Make a backup first. Then follow the chapter on upgrades in the release notes of the next Debian."},
		},
	},
	{
		ID: "updates.security", Title: "Security updates", Group: "Updates", Since: 1,
		Expected: "Installed within 2 days",
		Why:      "The holes these updates close are public. Attacks often begin within days.",
		judge:    (*host).securityUpdates,
		remedies: append([]remedy{
			{cause: "waiting", page: "system/updates", scope: operate, text: "The security updates are ticked. Press **Upgrade selected**."},
			{cause: "held", page: "system/updates", scope: admin,
				text:     "On hold at their version: {names}. Release them first; the security updates are then ticked. Press **Upgrade selected**.",
				commands: []command{unhold}},
		}, stuck...),
	},
	{
		ID: "updates.automatic", Title: "Automatic security updates", Group: "Updates", Since: 1,
		Expected: "On, with a good run at every interval",
		Why:      "Without them a fix waits until somebody thinks of it.",
		judge:    (*host).automaticUpdates,
		remedies: []remedy{
			{cause: "missing", page: "system", scope: operate, text: "Press **Install unattended-upgrades**."},
			{cause: "off", page: "system", scope: operate,
				text:     "Turn **Security updates** on. When Darkpanel answers that another file decides, change the setting in that file.",
				commands: []command{{label: "Find the setting", line: "grep -rsni periodic /etc/apt/apt.conf /etc/apt/apt.conf.d"}}},
			{cause: "timers", scope: admin, text: "apt runs them from two timers, and not both are on. Turn both on.",
				commands: []command{{label: "Turn the timers on",
					line: "sudo systemctl unmask apt-daily.timer apt-daily-upgrade.timer && sudo systemctl enable --now apt-daily.timer apt-daily-upgrade.timer"}}},
			{cause: "no_run", scope: admin, text: "They are on, but no run has ended well lately. The log says why.",
				commands: []command{{label: "Read the last runs", line: "sudo journalctl -u apt-daily-upgrade.service -n 50"}}},
		},
	},
	{
		ID: "updates.reboot", Title: "Restart due", Group: "Updates", Since: 1,
		Expected: "A restart after a new kernel or library",
		Why:      "The repaired version is installed, but the old one still runs.",
		judge:    (*host).restart,
		remedies: []remedy{
			{cause: "due", page: "system", scope: operate, text: "Press **Reboot** at a time that suits."},
		},
	},
	{
		ID: "apt.unsigned", Title: "Unsigned package sources", Group: "Updates", Since: 1,
		Expected: "Every source is signed",
		Why:      "apt installs whatever such a source sends, also when somebody on the way changed it.",
		judge:    (*host).unsigned,
		remedies: []remedy{
			{cause: "source", scope: admin,
				text: "Store the vendor's key in /etc/apt/keyrings, name it with signed-by in {file}, then remove trusted=yes or allow-insecure=yes."},
			{cause: "setting", scope: admin, text: "Find the line that sets {setting} and remove it.",
				commands: []command{{label: "Find the setting", line: "grep -rsniE 'AllowInsecureRepositories|AllowUnauthenticated' /etc/apt/apt.conf /etc/apt/apt.conf.d"}}},
		},
	},
	{
		ID: "apt.stale", Title: "Package lists", Group: "Updates", Since: 1,
		Expected: "Refreshed within 3 days, security archive included",
		Why:      "Without fresh lists nobody can see which updates wait. apt ends without an error when a source fails, so its own stamps prove nothing.",
		judge:    (*host).staleLists,
		remedies: []remedy{
			{cause: "refresh", page: "system", scope: operate, text: "Press **Refresh**. The tile then names a source that fails."},
			{cause: "no_debian_archive", page: "system", scope: admin, text: "Add Debian's security archive, then press **Refresh**.",
				commands: []command{{label: "Add the archive", line: "echo {line} | sudo tee /etc/apt/sources.list.d/security.list"}}},
			{cause: "no_ubuntu_archive", page: "system", scope: admin,
				text:     "Add Ubuntu's security archive, then press **Refresh**. On arm64 its address is http://ports.ubuntu.com/ubuntu-ports.",
				commands: []command{{label: "Add the archive", line: "echo {line} | sudo tee /etc/apt/sources.list.d/security.list"}}},
		},
	},
	{
		ID: "packages.unsupported", Title: "Packages without support", Group: "Updates", Since: 1,
		Expected: "Packages that still get fixes",
		Why:      "Holes found in it from now on stay open in this release.",
		judge:    (*host).unsupported,
		remedies: []remedy{
			{cause: "installed", page: "system/packages", scope: operate, text: "Replace {name} by another package, or take it from a newer release."},
		},
	},
	{
		ID: "packages.vendor-behind", Title: "Updates of other vendors", Group: "Updates", Since: 1,
		Expected: "Installed within 30 days",
		Why:      "These vendors do not mark security fixes, so an old version may hide one.",
		judge:    (*host).vendorBehind,
		remedies: append([]remedy{
			{cause: "waiting", page: "system/updates", scope: operate, text: "Tick them and press **Upgrade selected**. A new Docker restarts the containers."},
			{cause: "held", page: "system/updates", scope: admin,
				text:     "On hold at their version: {names}. Release them first, then tick them and press **Upgrade selected**. A new Docker restarts the containers.",
				commands: []command{unhold}},
		}, stuck...),
	},
}

// The days after which something counts.
const (
	endsSoon         = 180 * day // before the last day of a release
	securityMedium   = 2 * day   // a security update that waits
	securityHigh     = 7 * day
	automaticSlack   = 2 // days that automatic updates may be behind their interval
	restartHigh      = 14 * day
	listsOld         = 3 * day
	archiveOld       = 7 * day // Debian's archive expires then
	vendorOld        = 30 * day
	assumedAge       = securityMedium // of an update that waited before anybody looked
	assumedNeglected = securityHigh   // the same where no automatic updates run
)

// lifetime is until when a release gets security updates: its last day, and
// that with Ubuntu Pro.
type lifetime struct{ id, version, last, pro string }

// lifetimes hold Debian's LTS as support.
var lifetimes = []lifetime{
	{"debian", "12", "2028-06-30", ""},
	{"debian", "13", "2030-06-30", ""},
	{"ubuntu", "22.04", "2027-06-01", "2032-04-21"},
	{"ubuntu", "24.04", "2029-05-31", "2034-04-25"},
	{"ubuntu", "26.04", "2031-05-29", "2036-04-23"},
}

// release is the host's system as people call it.
func (h *host) release() string {
	name := h.Facts.OS.ID
	switch name {
	case "debian":
		name = "Debian"
	case "ubuntu":
		name = "Ubuntu"
	}
	return squeeze(name+" "+h.Facts.OS.Version, maxName)
}

func (h *host) ended() verdict {
	if g := h.gap(facts.PartOS); g.all {
		return unknown(g.why)
	}
	host := h.Facts.OS
	i := slices.IndexFunc(lifetimes, func(l lifetime) bool { return l.id == host.ID && l.version == host.Version })
	if i < 0 {
		return unknown("Darkpanel does not know until when " + h.release() + " gets security updates.")
	}
	last := lifetimes[i].last
	looked := []string{h.release(), "last day " + last}
	if host.ID == "ubuntu" {
		pro := "not attached"
		if host.Pro {
			last, pro = lifetimes[i].pro, "attached"
		}
		looked = []string{h.release(), "last day " + last, "Ubuntu Pro " + pro}
	}
	end, _ := time.Parse(time.DateOnly, last)
	over := end.AddDate(0, 0, 1) // the first moment without support
	d := Data{Value: h.release(), Read: read(looked...), Cause: host.ID}
	switch {
	case !h.now.Before(over):
		d.Title = h.release() + " got its last security updates on " + longDate(end)
		return found(Finding{Severity: report.SeverityCritical, Data: d})
	case !h.now.Before(end.Add(-endsSoon)):
		d.Title = h.release() + " gets security updates until " + longDate(end)
		d.Rises = rise(report.SeverityCritical, over)
		return found(Finding{Severity: report.SeverityLow, Data: d})
	}
	return passed(looked...)
}

func rise(severity string, at time.Time) *report.Rise {
	return &report.Rise{Severity: severity, At: at.UTC().Format(time.RFC3339)}
}

// Update is a package that waits for a security fix or for an update of
// another vendor than the distribution.
type Update struct {
	Package   string
	Installed string // the version that waits; "" when apt did not say, as for a package it keeps back
	FirstSeen time.Time
	Assumed   bool // it waited when nobody had looked before, so FirstSeen is a guess
}

// wait is an Update with why apt keeps it back, "" for one it would install.
type wait struct {
	Update
	kept string
}

// maxUpdates is how many waiting updates are kept.
const maxUpdates = 1000

// readWaits lists the updates that wait, each with the day it was first seen.
func (h *host) readWaits() {
	u := h.Updates.Answer
	if u == nil || u.DpkgInterrupted {
		return
	}
	known := map[string]Update{}
	for _, r := range h.rows.Updates {
		known[r.Package] = r
	}
	first := Update{FirstSeen: h.now}
	if h.rows.UpdatesAt.IsZero() {
		first = Update{FirstSeen: h.now.Add(-assumedAge), Assumed: true}
		if _, cause := h.neglected(); cause != "" {
			first.FirstSeen = h.now.Add(-assumedNeglected)
		}
	}
	h.waits = map[string][]wait{}
	seen := map[string]bool{}
	add := func(w wait, origin string, fix bool) {
		vendor := ""
		if !fix {
			vendor = vendorOf(origin)
		}
		if seen[w.Package] || !fix && vendor == "" {
			return
		}
		seen[w.Package] = true
		before, ok := known[w.Package]
		switch {
		case ok && (before.Installed == w.Installed || before.Installed == "" || w.Installed == ""):
			w.FirstSeen, w.Assumed = before.FirstSeen, before.Assumed
			w.Installed = cmp.Or(w.Installed, before.Installed)
		case fix:
			w.FirstSeen, w.Assumed = first.FirstSeen, first.Assumed
		default:
			w.FirstSeen = h.now
		}
		h.waits[vendor] = append(h.waits[vendor], w)
	}
	for _, p := range u.Upgradable {
		if p.From != "" {
			add(wait{Update: Update{Package: p.Name, Installed: p.From}}, p.Origin, p.Security)
		}
	}
	for _, p := range u.HeldBack {
		add(wait{Update: Update{Package: p.Name}, kept: p.Reason}, p.Origin, p.Security)
	}
	for _, waits := range h.waits {
		slices.SortFunc(waits, func(a, b wait) int { return strings.Compare(a.Package, b.Package) })
	}
}

func namesOf(waits []wait) []string {
	var out []string
	for _, w := range waits {
		out = append(out, w.Package)
	}
	return out
}

func oldestOf(waits []wait) wait {
	return slices.MinFunc(waits, func(a, b wait) int { return a.FirstSeen.Compare(b.FirstSeen) })
}

// keptBy makes the remedy that of the packages on hold if there are any, and
// else that of those apt would install, or of what keeps them all.
func (d *Data) keptBy(waits []wait) {
	for _, why := range []string{"held", "", "blocked", "phased"} {
		of := slices.DeleteFunc(slices.Clone(waits), func(w wait) bool { return w.kept != why })
		switch {
		case len(of) == 0:
			continue
		case why != "":
			d.Cause, d.Args = why, args{"names": first(namesOf(of), maxValues)}
		}
		return
	}
}

// kept are the updates to remember, the security fixes first; ok is false when
// they could not be read.
func (h *host) kept() (out []Update, ok bool) {
	if h.waits == nil {
		return nil, false
	}
	for _, vendor := range slices.Sorted(maps.Keys(h.waits)) {
		for _, w := range h.waits[vendor] {
			out = append(out, w.Update)
		}
	}
	return first(out, maxUpdates), true
}

// vendorOf is the name of another vendor's archive, "" for one of the
// distribution. apt writes "<label>:<version>/<suite>", and of an archive
// without a Release file the name of its host.
func vendorOf(origin string) string {
	label := origin
	if i := strings.LastIndex(origin, ":"); i >= 0 {
		label = origin[:i]
	}
	if strings.HasPrefix(label, "Debian") || strings.HasPrefix(label, "Ubuntu") {
		return ""
	}
	return label
}

const interrupted = "A package installation was interrupted. The waiting updates cannot be read before the packages are repaired."

// updates says that the waiting updates can be judged.
func (h *host) updates() (verdict, bool) {
	switch u := h.Updates.Answer; {
	case u == nil:
		return unknown(Reason("system", h.Updates.Err)), false
	case u.DpkgInterrupted:
		return unknown(interrupted), false
	}
	return verdict{}, true
}

func (h *host) securityUpdates() verdict {
	if v, ok := h.updates(); !ok {
		return v
	}
	fixes := h.waits[""]
	names := namesOf(fixes)
	at, dated := moment(h.Updates.Answer.SecurityArchiveAt)
	if names == nil {
		if !dated || h.now.Sub(at) > archiveOld {
			return unknown("The package lists hold no security archive of the last 7 days, so nobody can see whether a security update waits.")
		}
		return passed("no security update waits", "security archive of "+date(at))
	}
	oldest := oldestOf(fixes)
	severity, rises := report.SeverityLow, rise(report.SeverityMedium, oldest.FirstSeen.Add(securityMedium))
	switch age := h.now.Sub(oldest.FirstSeen); {
	case age >= securityHigh:
		severity, rises = report.SeverityHigh, nil
	case age >= securityMedium:
		severity, rises = report.SeverityMedium, rise(report.SeverityHigh, oldest.FirstSeen.Add(securityHigh))
	}
	text, the := "1 security update waits", " for "
	if len(names) > 1 {
		text, the = count(len(names), "security update")+" wait", ", the oldest for "
	}
	since := oldest.Package + " waits since " + date(oldest.FirstSeen)
	if oldest.Assumed {
		since = oldest.Package + " waited before Darkpanel first looked"
	} else if n := days(h.now, oldest.FirstSeen); n > 0 {
		text += the + count(n, "day")
	}
	all := len(h.Updates.Answer.Upgradable) + len(h.Updates.Answer.HeldBack)
	d := Data{Title: text, Value: list(names), Cause: "waiting", Rises: rises,
		Read: read(fmt.Sprintf("%d of %d waiting updates hold a security fix", len(names), all), since)}
	d.keptBy(fixes)
	return found(Finding{Severity: severity, Data: d})
}

// neglected says what keeps automatic updates from running: a value and a
// cause of the check, both "" when nothing does.
func (h *host) neglected() (value, cause string) {
	a := h.AutoUpdates.Answer
	if a == nil {
		return "", ""
	}
	switch {
	case !a.Installed:
		return "missing", "missing"
	case !a.Enabled:
		return "off", "off"
	case !a.Timers:
		return "timer off", "timers"
	case h.now.Sub(h.counted()) > time.Duration(a.IntervalDays+automaticSlack)*day:
		return "no good run", "no_run"
	}
	return "", ""
}

// counted is when the days of automatic updates begin: at the last run that
// ended well, at the setting or when the host joined, whichever came last.
func (h *host) counted() time.Time {
	from := h.joined
	for _, s := range []*string{h.AutoUpdates.Answer.LastRunAt, h.AutoUpdates.Answer.SetAt} {
		if t, ok := moment(s); ok && t.After(from) {
			from = t
		}
	}
	return from
}

func (h *host) automaticUpdates() verdict {
	a := h.AutoUpdates.Answer
	if a == nil {
		return unknown(Reason("system", h.AutoUpdates.Err))
	}
	value, cause := h.neglected()
	looked := []string{"unattended-upgrades not installed"}
	if a.Installed {
		looked = []string{"unattended-upgrades " + onOff(a.Enabled), "apt's timers " + onOff(a.Timers)}
	}
	if a.Enabled {
		looked = append(looked, "interval "+count(a.IntervalDays, "day"))
	}
	if t, ok := moment(a.LastRunAt); ok {
		looked = append(looked, "last good run "+date(t))
	}
	if cause == "" {
		return passed(looked...)
	}
	f := Finding{Severity: report.SeverityMedium}
	if _, ok := h.updates(); !ok {
		f.Severity, f.Sure = report.SeverityHigh, report.SeverityMedium
		looked = append(looked, "whether security updates wait could not be read")
	} else if waiting := h.securityUpdates().found; waiting != nil && waiting[0].Severity == report.SeverityHigh {
		f.Severity = report.SeverityHigh
		since := "security updates wait for 7 days or more"
		if oldestOf(h.waits[""]).Assumed {
			since = "security updates waited before Darkpanel first looked"
		}
		looked = append(looked, since)
	}
	f.Data = Data{Title: "Automatic security updates do not run", Value: value, Read: read(looked...), Cause: cause}
	return found(f)
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

func (h *host) restart() verdict {
	if v, ok := h.ownKernel(); !ok {
		return v
	}
	r := h.Reboot.Answer
	if r == nil {
		return unknown(Reason("system", h.Reboot.Err))
	}
	if !r.Required {
		return passed("no restart required")
	}
	started, _ := h.started()
	since := h.now
	for _, k := range h.rows.Findings {
		if k.Check == "updates.reboot" {
			since = k.FirstSeen
		}
	}
	if started.After(since) {
		since = started
	}
	value, looked := "restart required", "restart required"
	switch {
	case r.Kernel != nil:
		value, looked = r.Kernel.Newest, "kernel running "+r.Kernel.Running+", installed "+r.Kernel.Newest
	case len(r.Packages) > 0:
		value = list(r.Packages)
		looked = "packages " + value
	}
	f := Finding{Severity: report.SeverityMedium, Data: Data{Title: "A restart is due", Value: value,
		Read: read(looked, "last start "+date(started)), Cause: "due", Rises: rise(report.SeverityHigh, since.Add(restartHigh))}}
	if n := days(h.now, since); n > 0 {
		f.Data.Title = "A restart has been due for " + count(n, "day")
	}
	if h.now.Sub(since) >= restartHigh {
		f.Severity, f.Data.Rises = report.SeverityHigh, nil
	}
	return found(f)
}

func (h *host) unsigned() verdict {
	g := h.gap(facts.PartApt)
	if g.all {
		return unknown(g.why)
	}
	var v verdict
	for _, file := range h.Facts.Apt.Unsigned {
		v.found = append(v.found, Finding{Object: "file:" + file, Severity: report.SeverityHigh, Data: Data{
			Title: title("apt trusts %s without a signature", path.Base(file)), Value: "signature not checked", Read: read("file "+file, "signature not checked"),
			Cause: "source", Args: args{"file": {file}}}})
	}
	for _, setting := range h.Facts.Apt.Settings {
		v.found = append(v.found, Finding{Object: "option:" + setting, Severity: report.SeverityHigh, Data: Data{
			Title: title("apt takes packages without a signature: %s", setting), Value: "true", Read: read(setting + " true"),
			Cause: "setting", Args: args{"setting": {setting}}}})
	}
	if g.why != "" {
		v.missing.add(g.why, "")
	}
	v.read = read("no source without a signature", "no setting that turns the check off")
	return v
}

func (h *host) staleLists() verdict {
	u := h.Updates.Answer
	if u == nil {
		return unknown(Reason("system", h.Updates.Err))
	}
	refreshed, ever := moment(u.RefreshedAt)
	archive, dated := moment(u.SecurityArchiveAt)
	lists := ever && u.SecurityArchiveAt != nil
	looked := []string{"no lists"}
	switch {
	case lists && dated:
		looked = []string{"refreshed " + date(refreshed), "security archive of " + date(archive)}
	case lists:
		looked = []string{"refreshed " + date(refreshed), "no list of the security archive"}
	}
	var failed []string
	for _, source := range u.FailedSources {
		failed = append(failed, sourceHost(source))
	}
	if failed != nil {
		looked = append(looked, "failed "+list(failed))
	}
	d := Data{Read: read(looked...), Cause: "refresh"}
	severity, sure := report.SeverityMedium, ""
	switch {
	case !lists:
		d.Title, d.Value = "The package lists were never read", "never"
	case !dated:
		severity, d.Title, d.Value = report.SeverityHigh, "The package lists hold no security archive", "no security archive"
		d.Cause, d.Args = h.archiveLine()
	case h.now.Sub(archive) > archiveOld:
		d.Title, d.Value = "The security archive was last read on "+h.dayOf(archive)+" (UTC)", "security archive old"
		switch started, known := h.started(); {
		case !known:
			severity, sure = report.SeverityHigh, report.SeverityMedium
		case h.now.Sub(started) < day && refreshed.Before(started):
			// apt reads the lists once a day and has not had its turn: a new host
			// starts with those of the image it was made from.
			d.Title = "apt has not read the package lists since this host started"
		default:
			severity = report.SeverityHigh
		}
	case h.now.Sub(refreshed) > listsOld:
		d.Title, d.Value = "The package lists are "+count(days(h.now, refreshed), "day")+" old", "old"
	case failed != nil:
		d.Title, d.Value = count(len(failed), "package source")+" failed at the last refresh", list(failed)
	default:
		return passed(looked...)
	}
	return found(Finding{Severity: severity, Sure: sure, Data: d})
}

// started is when the host's kernel began to run.
func (h *host) started() (at time.Time, known bool) {
	if h.gap(facts.PartOS).all {
		return time.Time{}, false
	}
	return h.now.Add(-time.Duration(h.Facts.OS.UptimeSeconds) * time.Second), true
}

// dayOf is a day of a sentence, without the year when it is this one.
func (h *host) dayOf(t time.Time) string {
	if t.UTC().Year() == h.now.UTC().Year() {
		return t.UTC().Format("2 January")
	}
	return longDate(t)
}

// archiveLine is the cause of a missing security archive, with the line of
// apt's sources that brings it.
func (h *host) archiveLine() (string, args) {
	switch host := h.Facts.OS; {
	case host.Codename == "":
		return "refresh", nil
	case host.ID == "ubuntu":
		return "no_ubuntu_archive", args{"line": {"deb http://security.ubuntu.com/ubuntu " + host.Codename + "-security main universe"}}
	default:
		return "no_debian_archive", args{"line": {"deb http://security.debian.org/debian-security " + host.Codename + "-security main"}}
	}
}

// sourceHost is the host name of a source that failed. The rest of its address
// can hold a password.
func sourceHost(source string) string {
	uri, _, _ := strings.Cut(source, " ")
	if u, err := url.Parse(uri); err == nil && u.Hostname() != "" {
		return u.Hostname()
	}
	return "a source without a host name"
}

// abandoned are the packages that Debian no longer repairs in a release.
type abandoned struct {
	version  string
	packages []string
}

var abandonedPackages = []abandoned{
	{"12", []string{"dnsdist", "pdns-server", "pdns-recursor", "suricata", "lxd", "mimetex", "opennds-daemon", "smb4k", "php-horde*"}},
	{"13", []string{"isc-dhcp-server", "isc-dhcp-relay", "isc-dhcp-client", "consul"}},
}

func (h *host) unsupported() verdict {
	if g := h.gap(facts.PartOS); g.all {
		return unknown(g.why)
	}
	if h.Facts.OS.ID == "ubuntu" {
		return skipped("On Ubuntu the command pro security-status lists such packages.")
	}
	i := slices.IndexFunc(abandonedPackages, func(a abandoned) bool { return a.version == h.Facts.OS.Version })
	if i < 0 {
		return unknown("Darkpanel does not know which packages " + h.release() + " no longer repairs.")
	}
	return h.installed(abandonedPackages[i].packages, "Debian no longer repairs %s")
}

// installed is a finding for each package that one of names stands for.
func (h *host) installed(names []string, text string) verdict {
	g := h.gap(facts.PartPackages)
	if g.all {
		return unknown(g.why)
	}
	var v verdict
	for _, p := range h.Facts.Packages {
		if !matches(names, p.Name) {
			continue
		}
		v.found = append(v.found, Finding{Object: "package:" + p.Name, Severity: report.SeverityMedium, Data: Data{
			Title: title(text, p.Name), Value: "installed", Read: read(p.Name + " " + p.Version), Cause: "installed", Args: args{"name": {p.Name}}}})
	}
	if g.why != "" {
		v.missing.add(g.why, "")
	}
	v.read = read(fmt.Sprintf("none of %d packages is installed", len(names)))
	return v
}

func (h *host) vendorBehind() verdict {
	if v, ok := h.updates(); !ok {
		return v
	}
	var v verdict
	var looked []string
	for _, vendor := range slices.Sorted(maps.Keys(h.waits)) {
		if vendor == "" {
			continue
		}
		waits := h.waits[vendor]
		oldest := oldestOf(waits).FirstSeen
		since := vendor + " waits since " + date(oldest)
		looked = append(looked, since)
		waits = slices.DeleteFunc(slices.Clone(waits), func(w wait) bool { return h.now.Sub(w.FirstSeen) < vendorOld })
		if len(waits) == 0 {
			continue
		}
		have := " have waited "
		if len(waits) == 1 {
			have = " has waited "
		}
		names := list(namesOf(waits))
		d := Data{Title: title(count(len(waits), "update")+" of %s"+have+count(days(h.now, oldest), "day"), vendor), Value: names,
			Read: read(since, "packages "+names), Cause: "waiting"}
		d.keptBy(waits)
		v.found = append(v.found, Finding{Object: "archive:" + vendor, Severity: report.SeverityMedium, Data: d})
	}
	if looked == nil {
		looked = []string{"no update of another vendor waits"}
	}
	v.read = read(looked...)
	return v
}
