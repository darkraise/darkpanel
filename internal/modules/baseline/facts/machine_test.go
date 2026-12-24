package facts

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/platform"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
	"github.com/darkraise/darkpanel/internal/platform/sshdconf"
)

func TestOS(t *testing.T) {
	h := newHost(t)
	h.root("/usr/lib/os-release", "PRETTY_NAME=\"Ubuntu 24.04.5 LTS\"\n# VERSION_ID=9\nVERSION_ID=\"24.04\"\nVERSION_CODENAME=noble\nID=ubuntu\n")
	h.link("/etc/os-release", "../usr/lib/os-release")
	h.uptime = 350735
	f, _ := h.read(PartOS, testEnv(t), Input{})
	if want := (OS{ID: "ubuntu", Version: "24.04", Codename: "noble", UptimeSeconds: 350735}); *f.OS != want {
		t.Errorf("%+v, want %+v", *f.OS, want)
	}
	h.root("/run/systemd/container", "lxc\n")
	h.file("/var/lib/ubuntu-advantage/private/machine-token.json", 0, 0, 0o600, "the token")
	f, _ = h.read(PartOS, testEnv(t), Input{})
	if !f.OS.Pro || f.OS.Container != "lxc" {
		t.Errorf("%+v, want Pro in a container", *f.OS)
	}
	if slices.Contains(h.opened, "/var/lib/ubuntu-advantage/private/machine-token.json") {
		t.Error("the token of Ubuntu Pro was opened")
	}
	delete(h.nodes, "/usr/lib/os-release")
	if _, err := h.deps().readOS(context.Background(), testEnv(t), Input{}); err == nil {
		t.Error("a host without os-release has a system")
	}
}

func TestUptime(t *testing.T) {
	var info unix.Sysinfo_t
	if err := unix.Sysinfo(&info); err != nil {
		t.Fatal(err)
	}
	if got, err := uptime(); err != nil || got < info.Uptime-2 || got > info.Uptime+60 {
		t.Errorf("the kernel has run for %d s, %v; want %d", got, err, info.Uptime)
	}
}

func TestKernel(t *testing.T) {
	const enabled, profiles = "/sys/module/apparmor/parameters/enabled", "/sys/kernel/security/apparmor/profiles"
	for _, c := range []struct {
		what  string
		files map[string]string
		want  Kernel
	}{
		{"no AppArmor in the kernel", nil, Kernel{ClockSet: true}},
		{"AppArmor turned off", map[string]string{enabled: "N\n"}, Kernel{ClockSet: true}},
		{"no profile", map[string]string{enabled: "Y\n", profiles: ""}, Kernel{AppArmor: true, ClockSet: true}},
		{"profiles", map[string]string{enabled: "Y\n", profiles: "/usr/sbin/chronyd (enforce)\nlsb_release (enforce)\n"}, Kernel{AppArmor: true, Profiles: 2, ClockSet: true}},
	} {
		h := newHost(t)
		for name, text := range c.files {
			h.root(name, text)
		}
		if f, _ := h.read(PartKernel, testEnv(t), Input{}); *f.Kernel != c.want {
			t.Errorf("%s: %+v, want %+v", c.what, *f.Kernel, c.want)
		}
	}
	h := newHost(t)
	h.clockSet = false
	if f, _ := h.read(PartKernel, testEnv(t), Input{}); f.Kernel.ClockSet {
		t.Error("a clock that nothing sets reads as set")
	}
	h.root(enabled, "Y\n") // and no file with the profiles
	if _, err := h.deps().readKernel(context.Background(), testEnv(t), Input{}); err == nil {
		t.Error("AppArmor has no profile where they cannot be read")
	}
}

const procMount = "31 30 0:22 / /proc rw,nosuid,nodev,noexec,relatime shared:12 - proc proc rw\n"

func sysctlHost(t *testing.T) *fakeHost {
	h := newHost(t)
	h.mounts += procMount
	for key, value := range map[string]string{
		"kernel/randomize_va_space": "2\n", "net/ipv4/tcp_rmem": "4096\t131072\t6291456\n",
		"net/ipv4/conf/all/rp_filter": "0\n", "net/ipv4/conf/eth0.100/rp_filter": "2\n", "net/ipv4/conf/docker0/rp_filter": "1\n",
		"net/ipv6/conf/all/accept_redirects": "1\n", "net/ipv6/conf/eth1/accept_redirects": "0\n",
		"net/ipv4/tcp_fastopen_key": "secret", "net/ipv6/conf/all/stable_secret": "secret", "fs/binfmt_misc/status": "enabled",
	} {
		h.root("/proc/sys/"+key, value)
	}
	h.routes = []netstat.Route{route("0.0.0.0/0", "unicast", "eth0.100"), route("0.0.0.0/0", "unicast", "eth0.100"), route("172.17.0.0/16", "unicast", "docker0"),
		route("::/0", "unicast", "eth1"), route("::/0", "unreachable", "lo")}
	return h
}

func TestSysctls(t *testing.T) {
	h := sysctlHost(t)
	f, got := h.read(PartSysctls, testEnv(t), Input{Sysctls: []string{
		"kernel.randomize_va_space", "net.ipv4.tcp_rmem", "net.ipv4.conf.*.rp_filter", "net.ipv6.conf.*.accept_redirects", "kernel.apparmor_restrict_unprivileged_userns"}})
	var lines []string
	for _, s := range f.Sysctls {
		value := "null"
		if s.Value != nil {
			value = *s.Value
		}
		lines = append(lines, s.Key+" "+s.Interface+" = "+value)
	}
	want := []string{
		"kernel/randomize_va_space  = 2", "net/ipv4/tcp_rmem  = 4096\t131072\t6291456",
		"net/ipv4/conf/all/rp_filter all = 0", "net/ipv4/conf/eth0.100/rp_filter eth0.100 = 2",
		"net/ipv6/conf/all/accept_redirects all = 1", "net/ipv6/conf/eth1/accept_redirects eth1 = 0",
		"kernel/apparmor_restrict_unprivileged_userns  = null",
	}
	if !slices.Equal(lines, want) || len(got.missed) != 0 {
		t.Errorf("sysctls\n%s\nmissed %q, want\n%s", strings.Join(lines, "\n"), got.missed, strings.Join(want, "\n"))
	}
}

// A key outside the kernel's switches, one that holds a secret and one whose
// folder is mounted at a touch are not read; the others are.
func TestSysctlInput(t *testing.T) {
	h := sysctlHost(t)
	h.mounts += "35 31 0:31 / /proc/sys/fs/binfmt_misc rw,relatime shared:18 - autofs systemd-1 rw\n"
	bad := []string{"kernel/../x", "kernel..x", "../etc/shadow", "vm.swappiness", "kernel", "net.ipv4.conf.eth0/../all.rp_filter",
		"net.ipv4.tcp_fastopen_key", "net.ipv6.conf.all.stable_secret", "fs.binfmt_misc.status", "Kernel.x", ""}
	for _, key := range bad {
		h.touched = nil
		f, got := h.read(PartSysctls, testEnv(t), Input{Sysctls: []string{key, "kernel.randomize_va_space"}})
		if len(f.Sysctls) != 1 || *f.Sysctls[0].Value != "2" {
			t.Errorf("%q: %+v, want the other key alone", key, f.Sysctls)
		}
		if len(got.missed) != 1 || !strings.Contains(got.missed[0], key) {
			t.Errorf("%q: missed %q, want the key", key, got.missed)
		}
		if want := []string{"/proc/sys/kernel/randomize_va_space"}; !slices.Equal(h.touched, want) {
			t.Errorf("%q: %q were touched, want %q", key, h.touched, want)
		}
	}
}

func TestPackages(t *testing.T) {
	line := func(name, version, status string) string {
		return strings.Join([]string{name, version, "amd64", status, "no", "optional", "a program"}, "\t") + "\n"
	}
	env := testEnv(t)
	env.Exec = programs{"/usr/bin/dpkg-query " + strings.Join(platform.SystemDpkgQuery(), " "): {Stdout: []byte(
		line("libc6", "2.41-12", "install ok installed") + line("libc6", "2.41-12", "install ok installed") +
			line("php-horde-core", "2.31", "hold ok installed") + line("telnetd", "0.17", "deinstall ok config-files") +
			line("telnetd-ssl", "0.18", "install ok installed"))}}
	h := newHost(t)
	f, _ := h.read(PartPackages, env, Input{Packages: []string{"telnetd", "telnetd-ssl", "php-horde*", "libc6", "libc"}})
	want := []Package{{"libc6", "2.41-12"}, {"php-horde-core", "2.31"}, {"telnetd-ssl", "0.18"}}
	if !slices.Equal(f.Packages, want) {
		t.Errorf("%+v, want %+v", f.Packages, want)
	}
	// Without a question nothing has to run.
	if f, _ := h.read(PartPackages, testEnv(t), Input{}); len(f.Packages) != 0 {
		t.Errorf("%+v, want none", f.Packages)
	}
	for what, result := range map[string]core.CmdResult{"an error": {ExitCode: 2, Stderr: []byte("dpkg-query: error: the database is locked")}, "other lines": {Stdout: []byte("telnetd 0.17\n")}} {
		env.Exec = programs{"/usr/bin/dpkg-query " + strings.Join(platform.SystemDpkgQuery(), " "): result}
		if _, err := h.deps().readPackages(context.Background(), env, Input{Packages: []string{"telnetd"}}); err == nil || errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "locked") {
			t.Errorf("%s: %v, want an error without the program's words", what, err)
		}
	}
}

func FuzzHostFiles(f *testing.F) {
	f.Add([]byte("ID=debian\nVERSION_ID=\"13\"\n"))
	f.Add([]byte("SSHD_OPTS='-p 2222'\n"))
	f.Add([]byte("Acquire::AllowInsecureRepositories \"true\";\n"))
	f.Add([]byte("telnetd\t0.17\tamd64\tinstall ok installed\tno\toptional\tx\n"))
	f.Add([]byte("port 22\nlistenaddress [::]:22\nlistenaddress 0.0.0.0:2222 rdomain x\n"))
	f.Add([]byte("Include /etc/ssh/sshd_config.d/*.conf\n  match User deploy\n"))
	f.Fuzz(func(t *testing.T, text []byte) {
		for _, port := range namedPorts(sshdconf.Parse(text)) {
			if port < 1 || port > 65535 {
				t.Errorf("the port %d", port)
			}
		}
		small := strings.ToLower(string(text))
		if mayMatch(text) && !strings.Contains(small, "match") && !strings.Contains(small, "include") {
			t.Errorf("%q holds a block", text)
		}
		for key := range assignments(text) {
			if key == "" || strings.ContainsAny(key, "=\n") {
				t.Errorf("the key %q", key)
			}
		}
		for _, name := range uncheckedSettings(text) {
			if !slices.Contains(uncheckedNames, name) {
				t.Errorf("the setting %q", name)
			}
		}
		if installed, err := installedPackages(text, []string{"*"}); err == nil {
			for _, p := range installed {
				if strings.ContainsAny(p.Name+p.Version, "\t\n") {
					t.Errorf("the package %+v", p)
				}
			}
		}
	})
}
