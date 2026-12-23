package sysctlconf

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestAssignments(t *testing.T) {
	const file = "# vm.swappiness = 1\n; vm.swappiness = 2\n\n  vm.swappiness=10 \n-vm.dirty_ratio =  5\r\n- vm.dirty_bytes = 0\n" +
		"net/ipv4/ip_forward = 1\nnet/ipv4/conf/eth0.100/rp_filter = 2\nnet.ipv4.conf.eth0/200.rp_filter = 1\n" +
		"net.ipv4.ip_local_port_range = 30000\t \t40000\nkernel.core_pattern = |/usr/bin/x a=b\nkernel.domainname =\n" +
		"-net.ipv4.conf.all.rp_filter\nno value\n = 3\nvm.max_map_count = 65530"
	want := []Assignment{
		{Name: "vm.swappiness", Value: "10"}, {Name: "vm.dirty_ratio", Value: "5"}, {Name: "vm.dirty_bytes", Value: "0"},
		{Name: "net.ipv4.ip_forward", Value: "1"},
		{Name: "net.ipv4.conf.eth0/100.rp_filter", Value: "2"}, {Name: "net.ipv4.conf.eth0/200.rp_filter", Value: "1"},
		{Name: "net.ipv4.ip_local_port_range", Value: "30000 40000"}, {Name: "kernel.core_pattern", Value: "|/usr/bin/x a=b"},
		{Name: "kernel.domainname"}, {Name: "vm.max_map_count", Value: "65530"},
	}
	if got := Assignments([]byte(file)); !slices.Equal(got, want) {
		t.Errorf("Assignments:\n%+v\nwant\n%+v", got, want)
	}
	if got := Assignments(nil); len(got) != 0 {
		t.Errorf("an empty file has %+v", got)
	}
}

func TestSets(t *testing.T) {
	for _, tt := range []struct {
		line, name string
		want       bool
	}{
		{"vm.dirty_ratio", "vm.dirty_ratio", true},
		{"vm.dirty_ratio", "vm.dirty_bytes", false},
		{"vm.dirty_*ratio", "vm.dirty_background_ratio", true},
		{"net.ipv4.conf.*.rp_filter", "net.ipv4.conf.all.rp_filter", true},
		{"net/ipv4/conf/*/rp_filter", "net.ipv4.conf.eth0/100.rp_filter", true},
		{"net.ipv4.*.rp_filter", "net.ipv4.conf.all.rp_filter", false},
		{"net.ipv4.conf.[.rp_filter", "net.ipv4.conf.all.rp_filter", false},
	} {
		a := Assignments([]byte(tt.line + " = 1"))[0]
		if got := a.Sets(tt.name); got != tt.want {
			t.Errorf("a line for %s sets %s: %v, want %v", tt.line, tt.name, got, tt.want)
		}
	}
}

func TestAtBoot(t *testing.T) {
	const forward, all6, default6 = "net.ipv4.ip_forward", "net.ipv6.conf.all.forwarding", "net.ipv6.conf.default.forwarding"
	for _, tt := range []struct {
		name  string
		files map[string]string // a content of "-> x" makes a link to x
		key   string
		want  string // "" when no file sets the key
	}{
		{"no file", nil, forward, ""},
		{"another key", map[string]string{"etc/sysctl.d/a.conf": "net.ipv4.tcp_syncookies = 1\n"}, forward, ""},
		{"the last file by its name, wherever it is", map[string]string{
			"etc/sysctl.d/10-a.conf": forward + " = 0\n", "usr/lib/sysctl.d/50-b.conf": forward + " = 1\n", "run/sysctl.d/20-c.conf": forward + " = 0\n",
		}, forward, "1"},
		{"the last line of a file", map[string]string{"etc/sysctl.d/a.conf": forward + " = 1\n" + forward + " = 0\n"}, forward, "0"},
		{"a file hides one of its name", map[string]string{
			"etc/sysctl.d/50-a.conf": forward + " = 0\n", "usr/lib/sysctl.d/50-a.conf": forward + " = 1\n",
		}, forward, "0"},
		{"so does a link to /dev/null", map[string]string{
			"etc/sysctl.d/50-a.conf": "-> /dev/null", "usr/lib/sysctl.d/50-a.conf": forward + " = 1\n",
		}, forward, ""},
		{"and one that leads nowhere", map[string]string{
			"etc/sysctl.d/50-a.conf": "-> gone", "usr/lib/sysctl.d/50-a.conf": forward + " = 1\n", "usr/lib/sysctl.d/40-b.conf": forward + " = 0\n",
		}, forward, "0"},
		{"a file through a link", map[string]string{
			"etc/sysctl.d/99-sysctl.conf": "-> ../sysctl.conf", "etc/sysctl.conf": forward + "=1\n", "etc/sysctl.d/50-a.conf": forward + " = 0\n",
		}, forward, "1"},
		{"no file of sysctl.d", map[string]string{
			"etc/sysctl.conf": forward + " = 1\n", "etc/sysctl.d/a.conf.bak": forward + " = 1\n", "etc/sysctl.d/.a.conf": forward + " = 1\n",
		}, forward, ""},
		{"a key with slashes", map[string]string{"etc/sysctl.d/a.conf": "net.ipv6.conf.eth0/100.accept_ra = 2\n"}, "net/ipv6/conf/eth0.100/accept_ra", "2"},

		{"a pattern", map[string]string{"etc/sysctl.d/a.conf": "net.ipv6.conf.*.forwarding = 1\n"}, all6, "1"},
		{"the last of two patterns", map[string]string{"etc/sysctl.d/a.conf": "net.ipv6.conf.*.forwarding = 1\nnet.ipv6.*.*.forwarding = 0\n"}, all6, "0"},
		{"a line for the key itself wins over a later pattern", map[string]string{
			"etc/sysctl.d/a.conf": all6 + " = 0\n", "etc/sysctl.d/b.conf": "net.ipv6.conf.*.forwarding = 1\n",
		}, all6, "0"},
		{"a key kept out of a pattern", map[string]string{
			"etc/sysctl.d/a.conf": "-net.ipv6.conf.all.forwarding\nnet.ipv6.conf.*.forwarding = 1\n",
		}, all6, ""},

		{"ip_forward by its other name", map[string]string{"etc/sysctl.d/a.conf": "net.ipv4.conf.all.forwarding = 1\n"}, forward, "1"},
		{"the later of the two names", map[string]string{"etc/sysctl.d/a.conf": forward + " = 1\nnet.ipv4.conf.all.forwarding = 0\n"}, forward, "0"},
		{"and the other way round", map[string]string{"etc/sysctl.d/a.conf": "net.ipv4.conf.all.forwarding = 0\n" + forward + " = 1\n"}, forward, "1"},
		{"all hands IPv6 forwarding on to default", map[string]string{"etc/sysctl.d/a.conf": default6 + " = 0\n" + all6 + " = 1\n"}, default6, "1"},
		{"a later line for default takes it back", map[string]string{"etc/sysctl.d/a.conf": all6 + " = 1\n", "etc/sysctl.d/b.conf": default6 + " = 0\n"}, default6, "0"},
		{"which leaves all as it is", map[string]string{"etc/sysctl.d/a.conf": all6 + " = 1\n", "etc/sysctl.d/b.conf": default6 + " = 0\n"}, all6, "1"},
		{"all off, as it is at the start, changes nothing", map[string]string{"etc/sysctl.d/a.conf": default6 + " = 1\n" + all6 + " = 0\n"}, default6, "1"},
		{"a repeated line counts where it stood first", map[string]string{
			"etc/sysctl.d/a.conf": forward + " = 1\nnet.ipv4.conf.all.forwarding = 0\n", "etc/sysctl.d/b.conf": forward + "=1\n",
		}, forward, "0"},
		{"one with another value where it stands last", map[string]string{
			"etc/sysctl.d/a.conf": forward + " = 0\nnet.ipv4.conf.all.forwarding = 0\n", "etc/sysctl.d/b.conf": forward + "=1\n",
		}, forward, "1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			for name, content := range tt.files {
				file := filepath.Join(root, name)
				if err := os.MkdirAll(filepath.Dir(file), 0o750); err != nil {
					t.Fatal(err)
				}
				var err error
				if to, ok := strings.CutPrefix(content, "-> "); ok {
					err = os.Symlink(to, file)
				} else {
					err = os.WriteFile(file, []byte(content), 0o600)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			got, ok, err := AtBoot(root, tt.key)
			if err != nil || got != tt.want || ok != (tt.want != "") {
				t.Errorf("AtBoot = %q, %v, %v; want %q", got, ok, err, tt.want)
			}
		})
	}
}

func TestAtBootUnreadable(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "etc/sysctl.d/a.conf"), 0o750); err != nil {
		t.Fatal(err)
	}
	if v, ok, err := AtBoot(root, "net.ipv4.ip_forward"); err == nil || ok || v != "" {
		t.Errorf("AtBoot with a file that cannot be read = %q, %v, %v; want an error", v, ok, err)
	}
}

// TestAtBootWith: the file that has the last word is named, and a line that is
// added to a file counts where that file comes in the order.
func TestAtBootWith(t *testing.T) {
	const forward, ours = "net.ipv4.ip_forward", "/etc/sysctl.d/60-ours.conf"
	for _, tt := range []struct {
		name        string
		files       map[string]string
		value, file string
	}{
		{"no file yet", nil, "1", ours},
		{"an earlier file", map[string]string{"etc/sysctl.d/10-a.conf": forward + " = 0\n"}, "1", ours},
		{"a line that stands there already", map[string]string{"etc/sysctl.d/60-ours.conf": "# no end" + "\n" + forward + " = 0"}, "1", ours},
		{"a later file", map[string]string{"usr/lib/sysctl.d/99-z.conf": forward + " = 0\n"}, "0", "/usr/lib/sysctl.d/99-z.conf"},
		{"the other name in a later file", map[string]string{"etc/sysctl.d/99-z.conf": "net.ipv4.conf.all.forwarding = 0\n"}, "0", "/etc/sysctl.d/99-z.conf"},
	} {
		root := t.TempDir()
		for name, content := range tt.files {
			file := filepath.Join(root, name)
			if err := os.MkdirAll(filepath.Dir(file), 0o750); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		value, file, err := AtBootWith(root, forward, ours, forward+" = 1\n")
		if err != nil || value != tt.value || file != tt.file {
			t.Errorf("%s: %q by %s, %v; want %q by %s", tt.name, value, file, err, tt.value, tt.file)
		}
	}
}
