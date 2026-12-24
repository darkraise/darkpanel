package rules

import (
	"cmp"
	"maps"
	"slices"
	"strings"

	"github.com/darkraise/darkpanel/internal/modules/baseline/facts"
	"github.com/darkraise/darkpanel/internal/modules/baseline/report"
)

var kernelChecks = []Check{
	{
		ID: "net.forwarding", Title: "Forwarding without rules", Group: "Kernel", Since: 1,
		Expected: "Off, or refused by default",
		Why:      "A neighbour can send traffic through this host to the machines behind it.",
		judge:    (*host).forwarding,
		remedies: []remedy{
			{cause: ufwOpen.cause, page: "firewall", scope: operate,
				text: "Under **Default policy for** choose routed, under **Policy** deny. Then press **Set default policy**."},
			ufwOff, ufwNotLoaded, ufwMissing,
		},
	},
	{
		ID: "kernel.aslr", Title: "Random memory layout", Group: "Kernel", Since: 1,
		Expected: "2",
		Why:      "Attacks on programs work more often when memory always looks the same.",
		judge: single("kernel.randomize_va_space", report.SeverityMedium, "Programs get a predictable memory layout",
			func(v string) bool { return v == "2" }),
		remedies: []remedy{tuning("kernel.randomize_va_space", "2")},
	},
	{
		ID: "kernel.bpf", Title: "Kernel programs of ordinary users", Group: "Kernel", Since: 1,
		Expected: "1 or 2",
		Why:      "It is a common way to become root.",
		judge:    single("kernel.unprivileged_bpf_disabled", report.SeverityMedium, "Ordinary users can load programs into the kernel", on),
		remedies: []remedy{tuning("kernel.unprivileged_bpf_disabled", "2")},
	},
	{
		ID: "kernel.links", Title: "Traps in shared folders", Group: "Kernel", Since: 1,
		Expected: "1 or 2",
		Why:      "Users can place links or files in /tmp that trick programs of root.",
		judge:    (*host).links,
		remedies: []remedy{
			tuning("fs.protected_symlinks", "1"), tuning("fs.protected_hardlinks", "1"),
			tuning("fs.protected_fifos", "1"), tuning("fs.protected_regular", "1"),
		},
	},
	{
		ID: "kernel.suid-dumps", Title: "Memory dumps of root's programs", Group: "Kernel", Since: 1,
		Expected: "0 or 2",
		Why:      "When a program with root's rights crashes, its memory, passwords included, lands in a file others may read.",
		judge: single("fs.suid_dumpable", report.SeverityMedium, "Crashes of root's programs leave readable memory",
			func(v string) bool { return v != "1" }),
		remedies: []remedy{tuning("fs.suid_dumpable", "0")},
	},
	{
		ID: "net.redirects", Title: "Route changes from neighbours", Group: "Kernel", Since: 1,
		Expected: "Off",
		Why:      "A neighbour in the same network can send this host's traffic another way.",
		judge:    (*host).redirects,
		remedies: []remedy{
			{cause: "on", scope: admin, text: "Turn it off now, and at each start with the same lines in /etc/ufw/sysctl.conf, which UFW loads.",
				commands: []command{
					{label: "Turn it off now", line: "sudo sysctl -w {key}=0"},
					{label: "Turn it off at each start", line: `printf '%s\n' {key}=0 | sudo tee -a /etc/ufw/sysctl.conf`},
				}},
		},
	},
	{
		ID: "net.rp-filter", Title: "Check of sender addresses", Group: "Kernel", Since: 1,
		Expected: "1 or 2",
		Why:      "Packets with a forged sender address are accepted.",
		judge:    (*host).senders,
		remedies: []remedy{
			{cause: "off", scope: admin, text: "Turn the check on for every interface, now and at each start.",
				commands: []command{{label: "Turn the check on",
					line: "echo 'net.ipv4.conf.all.rp_filter = 2' | sudo tee /etc/sysctl.d/90-rp-filter.conf && sudo sysctl -p /etc/sysctl.d/90-rp-filter.conf"}}},
		},
	},
	{
		ID: "net.syncookies", Title: "Floods of half-open connections", Group: "Kernel", Since: 1,
		Expected: "1",
		Why:      "Such a flood can make services unreachable.",
		judge:    single("net.ipv4.tcp_syncookies", report.SeverityLow, "Nothing stops a flood of half-open connections", on),
		remedies: []remedy{tuning("net.ipv4.tcp_syncookies", "1")},
	},
	{
		ID: "kernel.log", Title: "Kernel messages for everybody", Group: "Kernel", Since: 1,
		Expected: "1",
		Why:      "They hold addresses that help an attack.",
		judge:    single("kernel.dmesg_restrict", report.SeverityLow, "Every user can read the kernel's messages", on),
		remedies: []remedy{tuning("kernel.dmesg_restrict", "1")},
	},
	{
		ID: "kernel.ptrace", Title: "Reading other programs' memory", Group: "Kernel", Since: 1,
		Expected: "1 or more",
		Why:      "A hijacked program can read passwords out of the same user's other programs.",
		judge:    single("kernel.yama.ptrace_scope", report.SeverityLow, "Programs can read each other's memory", on),
		remedies: []remedy{tuning("kernel.yama.ptrace_scope", "1")},
	},
	{
		ID: "kernel.pointers", Title: "Kernel addresses", Group: "Kernel", Since: 1,
		Expected: "1 or 2",
		Why:      "Knowing where the kernel's functions lie helps an attack.",
		judge:    (*host).pointers,
		remedies: []remedy{tuning("kernel.kptr_restrict", "1")},
	},
	{
		ID: "kernel.userns", Title: "User namespaces", Group: "Kernel", Since: 1,
		Expected: "1",
		Why:      "Many holes of the kernel are reached through them.",
		judge:    (*host).namespaces,
		remedies: []remedy{tuning("kernel.apparmor_restrict_unprivileged_userns", "1")},
	},
}

// on reports whether a key is there and not 0.
func on(value string) bool { return value != "" && value != "0" }

// tuning is the remedy that sets a kernel key on the page Tuning. The key is
// its cause too.
func tuning(key, value string) remedy {
	return remedy{cause: key, page: "tuning", scope: admin, text: "Set **" + key + "** to " + value + " and press **Review changes**."}
}

// conf stands before the last word of a key that each interface has. For its *
// a host answers with all and with the interfaces that have a default route,
// which is where strangers sit.
const conf = "net.ipv4.conf.*."

// Input is what the read baseline.host.facts has to look for. bare is set when
// the host's firewall module does not answer.
func Input(bare bool) facts.Input {
	in := facts.Input{Exposure: bare, Packages: slices.Clone(legacy), Sysctls: []string{
		"net.ipv4.ip_forward", "net.ipv6.conf.all.forwarding", "kernel.randomize_va_space", "kernel.unprivileged_bpf_disabled",
		"fs.protected_symlinks", "fs.protected_hardlinks", "fs.protected_fifos", "fs.protected_regular", "fs.suid_dumpable",
		"net.ipv4.tcp_syncookies", "kernel.dmesg_restrict", "kernel.yama.ptrace_scope", "kernel.kptr_restrict",
		"kernel.apparmor_restrict_unprivileged_userns",
		conf + "accept_redirects", conf + "accept_source_route", conf + "forwarding", conf + "rp_filter",
	}}
	for _, a := range abandonedPackages {
		in.Packages = append(in.Packages, a.packages...)
	}
	for _, c := range clockUnits {
		in.Packages = append(in.Packages, c.pkg)
	}
	return in
}

// unasked is why a kernel key was not read.
func (h *host) unasked() string { return cmp.Or(h.gap(facts.PartSysctls).why, unread("")) }

const noKey = "The kernel of this host has no such setting."

// judgeKey is the verdict on a key: a finding about object when fine says that
// the value is not.
func (h *host) judgeKey(key, object, severity, text string, fine func(value string) bool) verdict {
	// A container has a network of its own, with its own values of these keys.
	if !strings.HasPrefix(key, "net.") {
		if v, ok := h.ownKernel(); !ok {
			return v
		}
	}
	i := slices.IndexFunc(h.Facts.Sysctls, func(s facts.Sysctl) bool { return s.Key == strings.ReplaceAll(key, ".", "/") })
	if i < 0 {
		var v verdict
		v.missing.add(h.unasked(), object)
		return v
	}
	value := h.Facts.Sysctls[i].Value
	switch {
	case value == nil:
		return skipped(noKey)
	case fine(*value):
		return passed(key + " " + *value)
	}
	return found(Finding{Object: object, Severity: severity, Data: Data{Title: text, Value: *value, Read: read(key + " " + *value), Cause: key}})
}

// single is the rule of a check that looks at one key.
func single(key, severity, text string, fine func(value string) bool) func(*host) verdict {
	return func(h *host) verdict { return h.judgeKey(key, "", severity, text, fine) }
}

// join makes one verdict of those on several keys. It applies when one of them
// does.
func join(all ...verdict) verdict {
	var v verdict
	var looked []string
	for _, one := range all {
		v.found = append(v.found, one.found...)
		for object := range one.missing.objects {
			v.missing.add(one.missing.why, object)
		}
		if one.read != "" {
			looked = append(looked, strings.Split(one.read, "; ")...)
		}
	}
	if v.read = read(looked...); v.read == "" && v.missing.objects == nil {
		v.skip = all[0].skip
	}
	return v
}

func (h *host) links() verdict {
	link := func(key, text string) verdict { return h.judgeKey(key, "key:"+key, report.SeverityMedium, text, on) }
	return join(
		link("fs.protected_symlinks", "Links in /tmp can trick root's programs"),
		link("fs.protected_hardlinks", "Hard links in /tmp can trick root's programs"),
		link("fs.protected_fifos", "Pipes in /tmp can trick root's programs"),
		link("fs.protected_regular", "Files in /tmp can trick root's programs"),
	)
}

func (h *host) namespaces() verdict {
	v := h.judgeKey("kernel.apparmor_restrict_unprivileged_userns", "", report.SeverityLow, "Ubuntu's limit on user namespaces is off", on)
	if v.found != nil && h.Facts.OS.ID != "ubuntu" {
		return skipped("Only Ubuntu turns this limit on.") // Proxmox VE is Debian with Ubuntu's kernel
	}
	return v
}

func (h *host) pointers() verdict {
	const key = "kernel.kptr_restrict"
	if h.Facts.OS.ID != "debian" {
		return h.judgeKey(key, "", report.SeverityLow, "Every user can read the kernel's addresses", on)
	}
	v := h.judgeKey(key, "", "", "", func(string) bool { return true })
	if v.read == key+" 0" {
		v.read += ", with hashed addresses" // Debian ships 0
	}
	return v
}

func (h *host) forwarding() verdict {
	var open []string
	through := func(name, family, key string) verdict {
		v := h.judgeKey(key, "", "", "", func(value string) bool { return value == "0" })
		switch {
		case v.found == nil:
			return v
		case h.view == nil:
			return unknown(h.blind)
		}
		_, forward := h.byDefault(family)
		switch forward {
		case reachUnknown:
			return unknown(cmp.Or(h.blind, unjudged("")))
		case reachOpen:
			open = append(open, name)
		}
		return passed(v.found[0].Data.Read, "forwarded "+name+" "+forward)
	}
	v := join(through("IPv4", "v4", "net.ipv4.ip_forward"), through("IPv6", "v6", "net.ipv6.conf.all.forwarding"))
	if open != nil {
		v.found = []Finding{{Severity: report.SeverityMedium, Data: Data{Title: "This host forwards traffic without rules", Value: list(open),
			Read: v.read, Cause: h.firewallCause()}}}
	}
	return v
}

// eachInterface lets judge look at the keys of every interface that strangers
// come in by: words are their last words, all and own the values of all and
// of the interface.
func (h *host) eachInterface(words []string, judge func(name string, all, own map[string]string) (Finding, bool)) verdict {
	if g := h.gap(facts.PartSysctls); g.all {
		return unknown(g.why)
	}
	values := map[string]map[string]string{"all": {}}
	for _, s := range h.Facts.Sysctls {
		if s.Interface == "" || s.Value == nil {
			continue
		}
		if values[s.Interface] == nil {
			values[s.Interface] = map[string]string{}
		}
		values[s.Interface][s.Key[strings.LastIndex(s.Key, "/")+1:]] = *s.Value
	}
	v := passed("no interface with a default route")
	if h.gap(facts.PartSysctls).why != "" || slices.ContainsFunc(words, func(word string) bool { return values["all"][word] == "" }) {
		v.missing.add(h.unasked(), "interface:") // one that is there may not show
	}
	var looked []string
	for _, name := range slices.Sorted(maps.Keys(values)) {
		if name == "all" {
			continue
		}
		object := "interface:" + name
		for _, word := range words {
			if values["all"][word] == "" || values[name][word] == "" {
				v.missing.add(h.unasked(), object)
			}
			looked = append(looked, shownKey(word, "all", values["all"]), shownKey(word, name, values[name]))
		}
		if v.missing.objects[object] {
			continue
		}
		v.missing.look(object)
		if f, bad := judge(name, values["all"], values[name]); bad {
			f.Object = object
			v.found = append(v.found, f)
		}
	}
	if looked != nil {
		v.read = read(sorted(looked)...)
	}
	return v
}

// shownKey is a key of an interface with its value, written as sysctl does:
// with a slash for a dot in the interface's name.
func shownKey(word, name string, values map[string]string) string {
	return strings.Replace(conf, "*", strings.ReplaceAll(name, ".", "/"), 1) + word + " " + values[word]
}

func (h *host) redirects() verdict {
	switch {
	case h.view == nil:
		return unknown(h.blind)
	case h.view.UFW == "off":
		return skipped("UFW is off on this host.")
	case h.view.UFW == "missing":
		return skipped("UFW is not installed on this host.")
	}
	const redirects, routes, forwards = "accept_redirects", "accept_source_route", "forwarding"
	return h.eachInterface([]string{redirects, routes, forwards}, func(name string, all, own map[string]string) (Finding, bool) {
		both := func(word string) bool { return on(all[word]) && on(own[word]) }
		either := on(all[redirects]) || on(own[redirects])
		var ways, keys, looked []string
		note := func(way, word string) {
			ways = append(ways, way)
			looked = append(looked, shownKey(word, "all", all), shownKey(word, name, own))
			for _, k := range []struct{ name, value string }{{"all", all[word]}, {name, own[word]}} {
				if on(k.value) && !strings.Contains(k.name, "/") {
					keys = append(keys, "net/ipv4/conf/"+k.name+"/"+word)
				}
			}
		}
		// A host that forwards takes a redirect only when both keys are set.
		if both(redirects) || either && !on(own[forwards]) {
			note("redirects", redirects)
		}
		if both(routes) {
			note("source routing", routes)
		}
		return Finding{Severity: report.SeverityLow, Data: Data{Title: title("%s accepts route changes", name), Value: list(ways),
			Read: read(append(looked, shownKey(forwards, name, own))...), Cause: "on", Args: args{"key": keys}}}, ways != nil
	})
}

func (h *host) senders() verdict {
	const word = "rp_filter"
	return h.eachInterface([]string{word}, func(name string, all, own map[string]string) (Finding, bool) {
		return Finding{Severity: report.SeverityLow, Data: Data{Title: title("%s accepts forged sender addresses", name), Value: "0",
			Read: read(shownKey(word, "all", all), shownKey(word, name, own)), Cause: "off"}}, !on(all[word]) && !on(own[word])
	})
}
