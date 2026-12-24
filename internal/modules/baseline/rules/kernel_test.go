package rules

import (
	"strings"

	"github.com/darkraise/darkpanel/internal/modules/baseline/facts"
	"github.com/darkraise/darkpanel/internal/modules/firewall/exposure"
)

func key(name, value string) func(*fixture) { return func(f *fixture) { f.set(name, value) } }

func keysLate(f *fixture) { f.fail(facts.PartSysctls, facts.ReasonLate) }

const noSuchKey = "The kernel of this host has no such setting."

// forwardsAll lets every forwarded packet of a family through.
func forwardsAll(ufw string, families ...string) func(*fixture) {
	return func(f *fixture) {
		f.Exposure.Answer.UFW = ufw
		for i, d := range f.Exposure.Answer.Defaults {
			for _, family := range families {
				if d.Family == family {
					f.Exposure.Answer.Defaults[i].Forward = "open"
				}
			}
		}
	}
}

// aKey are the cases of a check that looks at one key.
func aKey(check, severity, title, name, good, bad string) []testCase {
	contained := testCase{check: check, name: "in a container", change: both(key(name, bad), inContainer), outcome: spared, reason: isContainer}
	if strings.HasPrefix(name, "net.") {
		contained.outcome, contained.reason = finding, ""
		contained.found = []result{{severity: severity, cause: name, title: title, value: bad}}
	}
	return []testCase{
		{check: check, name: "good", change: key(name, good), outcome: pass, read: name + " " + good},
		{check: check, name: "bad", change: key(name, bad), outcome: finding, found: []result{{severity: severity, cause: name, title: title, value: bad, read: name + " " + bad}}},
		{check: check, name: "no such key", change: key(name, "null"), outcome: spared, reason: noSuchKey},
		contained,
		{check: check, name: "late", change: keysLate, outcome: unsure, reason: late},
	}
}

var kernelCases = append([]testCase{
	{check: "net.forwarding", name: "refused by default", outcome: pass, read: "net.ipv4.ip_forward 1; forwarded IPv4 refused; net.ipv6.conf.all.forwarding 0"},
	{check: "net.forwarding", name: "off", change: both(key("net.ipv4.ip_forward", "0"), forwardsAll("off", "v4", "v6")), outcome: pass, read: "net.ipv4.ip_forward 0; net.ipv6.conf.all.forwarding 0"},
	{check: "net.forwarding", name: "UFW lets it through", change: forwardsAll("on", "v4"), outcome: finding,
		found: []result{{severity: medium, cause: "open_by_default", title: "This host forwards traffic without rules", value: "IPv4", read: "net.ipv4.ip_forward 1; forwarded IPv4 open; net.ipv6.conf.all.forwarding 0"}}},
	{check: "net.forwarding", name: "UFW is off", change: both(key("net.ipv6.conf.all.forwarding", "1"), forwardsAll("off", "v4", "v6")), outcome: finding,
		found: []result{{severity: medium, cause: "off", title: "This host forwards traffic without rules", value: "IPv4, IPv6"}}},
	{check: "net.forwarding", name: "UFW is not loaded", change: forwardsAll("not loaded", "v4"), outcome: finding,
		found: []result{{severity: medium, cause: "not_loaded", title: "This host forwards traffic without rules", value: "IPv4"}}},
	{check: "net.forwarding", name: "UFW is missing", change: forwardsAll("missing", "v4"), outcome: finding,
		found: []result{{severity: medium, cause: "missing", title: "This host forwards traffic without rules", value: "IPv4"}}},
	{check: "net.forwarding", name: "rules nobody can read", change: unsupported("unknown"), outcome: unsure, reason: unreadRules},
	{check: "net.forwarding", name: "IPv4 is open, and nobody knows of IPv6", change: both(key("net.ipv6.conf.all.forwarding", "1"), forwardsAll("off", "v4"), func(f *fixture) {
		f.Exposure.Answer.Defaults[1] = exposure.Default{Family: "v6", In: "unknown", Forward: "unknown"}
	}), outcome: finding, reason: "The firewall of this host has a rule Darkpanel cannot judge.",
		found: []result{{severity: medium, cause: "off", title: "This host forwards traffic without rules", value: "IPv4"}}},
	{check: "net.forwarding", name: "the firewall is late", change: noExposure, outcome: unsure, reason: late},
	{check: "net.forwarding", name: "a kernel without IPv6", change: key("net.ipv6.conf.all.forwarding", "null"), outcome: pass, read: "net.ipv4.ip_forward 1; forwarded IPv4 refused"},
	{check: "net.forwarding", name: "no such keys", change: both(key("net.ipv4.ip_forward", "null"), key("net.ipv6.conf.all.forwarding", "null")), outcome: spared, reason: noSuchKey},
	{check: "net.forwarding", name: "in a container", change: both(forwardsAll("off", "v4"), inContainer), outcome: finding,
		found: []result{{severity: medium, cause: "off", title: "This host forwards traffic without rules", value: "IPv4"}}},

	{check: "kernel.links", name: "on", outcome: pass, read: "fs.protected_symlinks 1; fs.protected_hardlinks 1; fs.protected_fifos 1; fs.protected_regular 2"},
	{check: "kernel.links", name: "each of them", change: both(key("fs.protected_symlinks", "0"), key("fs.protected_hardlinks", "0"), key("fs.protected_fifos", "0"), key("fs.protected_regular", "0")), outcome: finding, found: []result{
		{severity: medium, cause: "fs.protected_fifos", object: "key:fs.protected_fifos", title: "Pipes in /tmp can trick root's programs", value: "0"},
		{severity: medium, cause: "fs.protected_hardlinks", object: "key:fs.protected_hardlinks", title: "Hard links in /tmp can trick root's programs", value: "0"},
		{severity: medium, cause: "fs.protected_regular", object: "key:fs.protected_regular", title: "Files in /tmp can trick root's programs", value: "0"},
		{severity: medium, cause: "fs.protected_symlinks", object: "key:fs.protected_symlinks", title: "Links in /tmp can trick root's programs", value: "0"},
	}},
	{check: "kernel.links", name: "one was not read", change: func(f *fixture) {
		f.Facts.Sysctls = f.Facts.Sysctls[:7]
		f.set("fs.protected_fifos", "0")
	}, outcome: finding, reason: unexplained, found: []result{{severity: medium, cause: "fs.protected_fifos", object: "key:fs.protected_fifos", title: "Pipes in /tmp can trick root's programs", value: "0"}}},
	{check: "kernel.links", name: "one is not there, and the others were not read", change: func(f *fixture) {
		f.Facts.Sysctls = f.Facts.Sysctls[:4]
		f.set("fs.protected_symlinks", "null")
	}, outcome: unsure, reason: unexplained},
	{check: "kernel.links", name: "late", change: keysLate, outcome: unsure, reason: late},
	{check: "kernel.links", name: "in a container", change: inContainer, outcome: spared, reason: isContainer},

	{check: "net.redirects", name: "off for all", outcome: pass, read: "net.ipv4.conf.all.accept_redirects 0; net.ipv4.conf.all.accept_source_route 0; net.ipv4.conf.all.forwarding 1; " +
		"net.ipv4.conf.eth0.accept_redirects 1; net.ipv4.conf.eth0.accept_source_route 1; net.ipv4.conf.eth0.forwarding 1"},
	{check: "net.redirects", name: "both keys", change: both(key("net.ipv4.conf.all.accept_redirects", "1"), key("net.ipv4.conf.all.accept_source_route", "1")), outcome: finding,
		found: []result{{severity: low, cause: "on", object: "interface:eth0", title: "eth0 accepts route changes", value: "redirects, source routing"}}},
	{check: "net.redirects", name: "one key where nothing is forwarded", change: key("net.ipv4.conf.eth0.forwarding", "0"), outcome: finding,
		found: []result{{severity: low, cause: "on", object: "interface:eth0", title: "eth0 accepts route changes", value: "redirects",
			read: "net.ipv4.conf.all.accept_redirects 0; net.ipv4.conf.eth0.accept_redirects 1; net.ipv4.conf.eth0.forwarding 0"}}},
	{check: "net.redirects", name: "an interface with a dot", change: both(key("net.ipv4.conf.eth0.100.accept_redirects", "1"), key("net.ipv4.conf.eth0.100.accept_source_route", "0"),
		key("net.ipv4.conf.eth0.100.forwarding", "0"), key("net.ipv4.conf.eth0.accept_redirects", "0")), outcome: finding,
		found: []result{{severity: low, cause: "on", object: "interface:eth0.100", title: "eth0.100 accepts route changes", value: "redirects",
			read: "net.ipv4.conf.all.accept_redirects 0; net.ipv4.conf.eth0/100.accept_redirects 1; net.ipv4.conf.eth0/100.forwarding 0"}}},
	{check: "net.redirects", name: "UFW is off", change: both(key("net.ipv4.conf.all.accept_redirects", "1"), withoutFirewall("off", "open")), outcome: spared, reason: "UFW is off on this host."},
	{check: "net.redirects", name: "UFW is missing", change: withoutFirewall("missing", "open"), outcome: spared, reason: "UFW is not installed on this host."},
	{check: "net.redirects", name: "in a container", change: both(key("net.ipv4.conf.eth0.forwarding", "0"), inContainer), outcome: finding,
		found: []result{{severity: low, cause: "on", object: "interface:eth0", title: "eth0 accepts route changes", value: "redirects"}}},
	{check: "net.redirects", name: "the firewall is late", change: noExposure, outcome: unsure, reason: late},
	{check: "net.redirects", name: "a key was not read", change: key("net.ipv4.conf.eth0.forwarding", "null"), outcome: unsure, reason: unexplained},

	{check: "net.rp-filter", name: "on for all", outcome: pass, read: "net.ipv4.conf.all.rp_filter 2; net.ipv4.conf.eth0.rp_filter 0"},
	{check: "net.rp-filter", name: "on for the interface", change: both(key("net.ipv4.conf.all.rp_filter", "0"), key("net.ipv4.conf.eth0.rp_filter", "1")), outcome: pass, read: "net.ipv4.conf.all.rp_filter 0; net.ipv4.conf.eth0.rp_filter 1"},
	{check: "net.rp-filter", name: "off", change: key("net.ipv4.conf.all.rp_filter", "0"), outcome: finding,
		found: []result{{severity: low, cause: "off", object: "interface:eth0", title: "eth0 accepts forged sender addresses", value: "0", read: "net.ipv4.conf.all.rp_filter 0; net.ipv4.conf.eth0.rp_filter 0"}}},
	{check: "net.rp-filter", name: "no interface leads outside", change: func(f *fixture) {
		f.Facts.Sysctls = keys("net.ipv4.conf.all.rp_filter 0")
	}, outcome: pass, read: "no interface with a default route"},
	{check: "net.rp-filter", name: "late", change: keysLate, outcome: unsure, reason: late},
	{check: "net.rp-filter", name: "nor is a key of all there", change: func(f *fixture) { f.Facts.Sysctls = keys("kernel.randomize_va_space 2") }, outcome: unsure, reason: unexplained},
	{check: "net.rp-filter", name: "one that leads outside may not show", change: func(f *fixture) {
		f.Facts.Sysctls = keys("net.ipv4.conf.all.rp_filter 0")
		f.partly(facts.PartSysctls, facts.ReasonLate)
	}, outcome: unsure, reason: late},
	{check: "net.redirects", name: "no key was read", change: func(f *fixture) {
		f.Facts.Sysctls = []facts.Sysctl{}
		f.partly(facts.PartSysctls, facts.ReasonLate)
	}, outcome: unsure, reason: late},
	{check: "net.rp-filter", name: "in a container", change: both(key("net.ipv4.conf.all.rp_filter", "0"), inContainer), outcome: finding,
		found: []result{{severity: low, cause: "off", object: "interface:eth0", title: "eth0 accepts forged sender addresses", value: "0"}}},

	{check: "kernel.userns", name: "Debian", outcome: spared, reason: noSuchKey},
	{check: "kernel.userns", name: "Debian with Ubuntu's kernel", change: key("kernel.apparmor_restrict_unprivileged_userns", "0"), outcome: spared, reason: "Only Ubuntu turns this limit on."},
	{check: "kernel.userns", name: "on", change: both(release("ubuntu", "24.04", "noble"), key("kernel.apparmor_restrict_unprivileged_userns", "1")), outcome: pass,
		read: "kernel.apparmor_restrict_unprivileged_userns 1"},
	{check: "kernel.userns", name: "off", change: both(release("ubuntu", "24.04", "noble"), key("kernel.apparmor_restrict_unprivileged_userns", "0")), outcome: finding,
		found: []result{{severity: low, cause: "kernel.apparmor_restrict_unprivileged_userns", title: "Ubuntu's limit on user namespaces is off", value: "0"}}},
	{check: "kernel.userns", name: "late", change: keysLate, outcome: unsure, reason: late},

	{check: "kernel.pointers", name: "Debian ships 0", outcome: pass, read: "kernel.kptr_restrict 0, with hashed addresses"},
	{check: "kernel.pointers", name: "Ubuntu", change: both(release("ubuntu", "24.04", "noble"), key("kernel.kptr_restrict", "1")), outcome: pass, read: "kernel.kptr_restrict 1"},
	{check: "kernel.pointers", name: "off on Ubuntu", change: release("ubuntu", "24.04", "noble"), outcome: finding,
		found: []result{{severity: low, cause: "kernel.kptr_restrict", title: "Every user can read the kernel's addresses", value: "0"}}},
	{check: "kernel.pointers", name: "late", change: keysLate, outcome: unsure, reason: late},
	{check: "kernel.pointers", name: "in a container", change: inContainer, outcome: spared, reason: isContainer},
}, concat(
	aKey("kernel.aslr", medium, "Programs get a predictable memory layout", "kernel.randomize_va_space", "2", "1"),
	aKey("kernel.bpf", medium, "Ordinary users can load programs into the kernel", "kernel.unprivileged_bpf_disabled", "1", "0"),
	aKey("kernel.suid-dumps", medium, "Crashes of root's programs leave readable memory", "fs.suid_dumpable", "2", "1"),
	aKey("net.syncookies", low, "Nothing stops a flood of half-open connections", "net.ipv4.tcp_syncookies", "1", "0"),
	aKey("kernel.log", low, "Every user can read the kernel's messages", "kernel.dmesg_restrict", "1", "0"),
	aKey("kernel.ptrace", low, "Programs can read each other's memory", "kernel.yama.ptrace_scope", "3", "0"),
)...)

func concat(lists ...[]testCase) []testCase {
	var out []testCase
	for _, l := range lists {
		out = append(out, l...)
	}
	return out
}
