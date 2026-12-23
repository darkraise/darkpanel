package rules

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/modules/baseline/facts"
	"github.com/darkraise/darkpanel/internal/modules/baseline/report"
)

var fileChecks = []Check{
	{
		ID: "files.root-runs-writable", Title: "Files that root runs", Group: "Files and services", Since: 1,
		Expected: "Owner root, writable for root alone",
		Why:      "Whoever may change this file decides what root does next.",
		judge:    (*host).writable,
		remedies: []remedy{
			{cause: "etc_usr", scope: admin, text: "Give the file to root and let nobody else write it.",
				commands: []command{{label: "Give the file to root", line: "sudo chown root:root {path} && sudo chmod go-w {path}"}}},
			{cause: "unit", scope: admin, text: "Move the program to /usr/local/sbin, owned by root, or give the unit User={name}."},
			{cause: "elsewhere", scope: admin, text: "Move the program to /usr/local/sbin, owned by root."},
		},
	},
	{
		ID: "files.secret-modes", Title: "Password and key files", Group: "Files and services", Since: 1,
		Expected: "Root alone, and the group shadow for the password files",
		Why:      "With the password hashes or the host's key an ordinary user can become root or pose as this host.",
		judge:    (*host).secrets,
		remedies: []remedy{
			{cause: "passwords", scope: admin, text: "Give the file back to root and the group shadow, with mode 640.",
				commands: []command{{label: "Give the file to root", line: "sudo chown root:shadow {path} && sudo chmod 640 {path}"}}},
			{cause: "host_key", scope: admin, text: "Give the key back to root, with mode 600.",
				commands: []command{{label: "Give the key to root", line: "sudo chown root:root {path} && sudo chmod 600 {path}"}}},
			{cause: "sudoers", scope: admin, text: "Give the file back to root, with mode 440.",
				commands: []command{{label: "Give the file to root", line: "sudo chown root:root {path} && sudo chmod 440 {path}"}}},
		},
	},
	{
		ID: "files.setuid-unowned", Title: "Programs that start as root", Group: "Files and services", Since: 1,
		Expected: "Only programs that packages brought",
		Why:      "Everybody who starts this file acts as root. Intruders leave one behind as a way back.",
		judge:    (*host).setuid,
		remedies: []remedy{
			{cause: "unowned", scope: admin, text: "Find out where it came from. If nobody needs it, take the bit away.",
				commands: []command{{label: "Take the bit away", line: "sudo chmod u-s {path}"}}},
			{cause: "never", scope: admin, text: "This program lets everybody do as root whatever they like. Find out who set the bit, and take it away.",
				commands: []command{{label: "Take the bit away", line: "sudo chmod u-s {path}"}}},
		},
	},
	{
		ID: "services.legacy", Title: "Old unencrypted services", Group: "Files and services", Since: 1,
		Expected: "None of them",
		Why:      "Telnet, rsh and their kind send passwords readable through the network.",
		judge:    func(h *host) verdict { return h.installed(legacy, "%s is installed") },
		remedies: []remedy{
			{cause: "installed", page: "system/packages", scope: operate, text: "Press **Remove** beside {name}."},
		},
	},
	{
		ID: "apparmor.off", Title: "AppArmor", Group: "Files and services", Since: 1,
		Expected: "On, with profiles",
		Why:      "It limits what a hijacked service or container may do. Here it limits nothing.",
		judge:    (*host).appArmor,
		remedies: []remedy{
			{cause: "off", scope: admin, text: "Remove apparmor=0 from /etc/default/grub, write the boot menu anew and restart.",
				commands: []command{{label: "Write the boot menu", line: "sudo update-grub"}}},
			{cause: "no_profiles", scope: admin, text: "Install AppArmor's programs, which load the profiles.",
				commands: []command{{label: "Install AppArmor", line: "sudo apt install apparmor"}}},
		},
	},
	{
		ID: "time.unsynced", Title: "Clock", Group: "Files and services", Since: 1,
		Expected: "Set by chrony or systemd-timesyncd",
		Why:      "A wrong clock breaks certificates, one-time codes and the order of log entries.",
		judge:    (*host).clock,
		remedies: []remedy{
			{cause: "stopped", page: "services", scope: operate,
				text: "Choose **Start** for {unit}. If it runs already, it reaches no time server: **View logs** says why."},
			{cause: "missing", scope: admin, text: "Install a program that sets the clock.",
				commands: []command{{label: "Install systemd-timesyncd", line: "sudo apt install systemd-timesyncd"}}},
		},
	},
}

// access is who besides root could change or read a file.
type access struct {
	names []string // accounts
	ids   []string // of owners and groups that no account has
	all   bool     // everybody
}

// besidesRoot tells who besides root has one of the bits of a file: as its
// owner, who can set them for himself, as a member of its group, or like
// everybody.
func besidesRoot(f facts.File, bits uint64) access {
	var out access
	mode, _ := strconv.ParseUint(f.Mode, 8, 32)
	if mode&bits&0o007 != 0 {
		return access{all: true}
	}
	if f.Owner != "root" {
		if numeric(f.Owner) {
			out.ids = append(out.ids, "user id "+f.Owner)
		} else {
			out.names = append(out.names, f.Owner)
		}
	}
	if mode&bits&0o070 != 0 {
		for _, name := range f.Members {
			if name != "root" {
				out.names = append(out.names, name)
			}
		}
		if numeric(f.Group) {
			out.ids = append(out.ids, "group id "+f.Group)
		}
	}
	out.names = sorted(out.names)
	return out
}

func numeric(name string) bool {
	return name != "" && strings.Trim(name, "0123456789") == ""
}

func (a access) none() bool { return !a.all && len(a.names) == 0 && len(a.ids) == 0 }

// value is a as the value of a finding.
func (a access) value() string {
	if a.all {
		return "everybody"
	}
	return list(append(slices.Clone(a.names), a.ids...))
}

// subject is a at the start of a title.
func (a access) subject() string {
	switch {
	case a.none():
		return "Nobody"
	case a.all:
		return "Everybody"
	case len(a.names) == 1:
		return a.names[0]
	case len(a.names) > 1:
		return count(len(a.names), "account")
	}
	return "The " + a.ids[0]
}

// owned is what was read of a file: who owns it and its mode.
func owned(f facts.File) []string {
	members := ""
	if len(f.Members) > 0 {
		members = "members " + list(f.Members)
	}
	return []string{"owner " + f.Owner, "group " + f.Group, "mode " + f.Mode, members}
}

func (h *host) writable() verdict {
	g := h.gap(facts.PartFiles)
	private := ""
	if strings.HasPrefix(g.why, unreadable) { // it can say where the program of a unit lies
		private, g.why = g.why, "The host could not look at every file that root runs. An admin can see why."
	}
	if g.all {
		v := unknown(g.why)
		v.private = private
		return v
	}
	v := passed("no file or folder that others could change")
	v.private = private
	for _, f := range h.Facts.Files {
		a := besidesRoot(f, 0o022)
		if a.none() {
			continue
		}
		out := Finding{Object: "file:" + f.Path, Severity: report.SeverityHigh,
			Data: Data{Title: title("%s can change %s", a.subject(), f.Path), Value: a.value(), Read: read(owned(f)...), Cause: "elsewhere"}}
		if !a.all && len(a.names) == 0 {
			out.Severity = report.SeverityLow // nobody has the id now
		}
		if f.Unit != "" {
			sum := sha256.Sum256([]byte(f.Path))
			out.Object = "unit:" + f.Unit + "#" + hex.EncodeToString(sum[:4])
			out.Data.Title = title("%s can change a program that %s starts", a.subject(), f.Unit)
			out.Data.Private = "path " + f.Path
			if len(a.names) == 1 {
				out.Data.Cause, out.Data.Args = "unit", args{"name": a.names}
			}
		}
		if p := systemPath(cmp.Or(f.Target, f.Path)); p != nil && systemPath(f.Path) != nil && !f.Home {
			out.Data.Cause, out.Data.Args = "etc_usr", args{"path": p}
		}
		v.found = append(v.found, out)
	}
	if g.why != "" {
		v.missing.add(g.why, "")
	}
	return v
}

func (h *host) secrets() verdict {
	g := h.gap(facts.PartSecrets)
	if g.all {
		return unknown(g.why)
	}
	var v verdict
	var looked []string
	for _, f := range h.Facts.Secrets {
		v.missing.look("file:" + f.Path)
		looked = append(looked, strings.Join([]string{f.Path, f.Mode, f.Owner, f.Group}, " "))
		cause, bits := "host_key", uint64(0o044)
		switch strings.TrimSuffix(path.Base(f.Path), "-") {
		case "shadow", "gshadow":
			cause = "passwords"
			if f.Group == "shadow" {
				bits = 0o004
			}
		case "sudoers", "sudoers-rs":
			cause = "sudoers"
		}
		change, see := besidesRoot(f, 0o022), besidesRoot(f, bits)
		if change.none() && see.none() {
			continue
		}
		d := Data{Title: title("%s can read %s", see.subject(), f.Path), Value: see.value() + " can read", Read: read(owned(f)...), Cause: cause}
		if !change.none() {
			d.Title = title("%s can change %s", change.subject(), f.Path)
			can := []string{change.value() + " can change"}
			if !see.none() {
				can = append(can, d.Value)
			}
			d.Value = strings.Join(can, ", ")
		}
		if !f.Home {
			d.Args = args{"path": systemPath(cmp.Or(f.Target, f.Path))}
		}
		v.found = append(v.found, Finding{Object: "file:" + f.Path, Severity: report.SeverityHigh, Data: d})
	}
	if g.why != "" {
		v.missing.add(g.why, "")
	}
	v.read = read(looked...)
	return v
}

// neverSetuid are programs that run commands or change files for whoever
// starts them: as root they open the host to everybody.
var neverSetuid = []string{
	"bash", "dash", "sh", "zsh", "ksh*", "mksh", "fish", "busybox", "python*", "perl*", "ruby*", "node", "php*", "lua*", "env",
	"find", "vim*", "nano", "less", "more", "cp", "mv", "dd", "tar", "gawk", "mawk", "sed", "tee", "nmap", "gdb", "strace", "openssl",
	"curl", "wget", "docker", "systemctl",
}

func (h *host) setuid() verdict {
	g := h.gap(facts.PartSetuid)
	if g.all {
		return unknown(g.why)
	}
	v := passed(count(len(h.Facts.Setuid.Files), "file")+", all of packages", "searched "+facts.Searched)
	for _, f := range h.Facts.Setuid.Files {
		v.missing.look("file:" + f.Path)
		never := matches(neverSetuid, path.Base(f.Path))
		d := Data{Title: title("%s starts as root and belongs to no package", f.Path), Value: "no package", Cause: "unowned"}
		switch {
		case never:
			d.Title, d.Value, d.Cause = title("%s starts as root, which it never needs", f.Path), "package "+f.Package, "never"
			if f.Package == "" {
				d.Value = "no package"
			}
		case f.Package != "":
			continue
		}
		d.Read, d.Args = read("setuid root", d.Value), args{"path": absolute(f.Path)}
		v.found = append(v.found, Finding{Object: "file:" + f.Path, Severity: report.SeverityHigh, Data: d})
	}
	for _, folder := range h.Facts.Setuid.Unfinished {
		v.missing.add(unsearched(h.Facts.Setuid.Unfinished), "file:"+strings.TrimSuffix(folder, "/")+"/")
	}
	if g.why != "" {
		v.missing.add(g.why, "")
	}
	return v
}

// unsearched says which folders the search for setuid files did not finish.
func unsearched(folders []string) string {
	names := folders[0]
	if last := len(folders) - 1; last > 0 {
		names = strings.Join(folders[:last], ", ") + " and " + folders[last]
	}
	return "The search did not end in " + shorten(names, maxRead) + "."
}

// legacy are the packages of services that send passwords as they are.
var legacy = []string{
	"telnetd", "inetutils-telnetd", "telnetd-ssl", "rsh-server", "rsh-redone-server", "tftpd-hpa", "atftpd", "xinetd", "openbsd-inetd",
	"inetutils-inetd", "nis", "ypserv", "ypbind-mt", "talkd", "inetutils-talkd", "fingerd", "cfingerd", "efingerd", "ftpd", "inetutils-ftpd",
}

func (h *host) appArmor() verdict {
	if v, ok := h.ownKernel(); !ok {
		return v
	}
	if g := h.gap(facts.PartKernel); g.all {
		return unknown(g.why)
	}
	d := Data{Title: "AppArmor is off", Value: "off", Read: "off in the kernel", Cause: "off"}
	if k := h.Facts.Kernel; k.AppArmor {
		if k.Profiles > 0 {
			return passed("on", count(k.Profiles, "profile"))
		}
		d = Data{Title: "AppArmor is on, but has no profile", Value: "no profile", Read: read("on", "0 profiles"), Cause: "no_profiles"}
	}
	return found(Finding{Severity: report.SeverityMedium, Data: d})
}

// settling is how long a clock may take after a start before somebody set it.
const settling = 15 * time.Minute

// clockUnits are the units that set the clock, by their packages.
var clockUnits = []struct{ pkg, unit string }{
	{"chrony", "chrony.service"},
	{"systemd-timesyncd", "systemd-timesyncd.service"},
}

func (h *host) clock() verdict {
	if v, ok := h.ownKernel(); !ok {
		return v
	}
	if g := h.gap(facts.PartKernel); g.all {
		return unknown(g.why)
	}
	if h.Facts.Kernel.ClockSet {
		return passed("the kernel's clock is set")
	}
	if up := time.Duration(h.Facts.OS.UptimeSeconds) * time.Second; up < settling {
		return unknown(fmt.Sprintf("The host started less than %d minutes ago, and its clock may still be set.", int(settling.Minutes())))
	}
	var units []string
	for _, c := range clockUnits {
		if slices.ContainsFunc(h.Facts.Packages, func(p facts.Package) bool { return p.Name == c.pkg }) {
			units = append(units, c.unit)
		}
	}
	d := Data{Title: "Nothing sets this host's clock", Value: "not set", Read: "the kernel's clock is not set", Cause: "missing"}
	if h.gap(facts.PartPackages).why != "" {
		units = []string{clockUnits[0].unit + " or " + clockUnits[1].unit}
	}
	if units != nil {
		d.Cause, d.Args = "stopped", args{"unit": units[:1]}
	}
	return found(Finding{Severity: report.SeverityMedium, Data: d})
}
