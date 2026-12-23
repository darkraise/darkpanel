package dockerread

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
)

const (
	daemonJSON = dockerfw.DaemonFile
	unitFile   = "/usr/lib/systemd/system/docker.service"
	etcUnit    = "/etc/systemd/system/docker.service"
	override   = "/etc/systemd/system/docker.service.d/override.conf"
	cmdline    = "/proc/42/cmdline"

	nftables = dockerfw.BackendNFTables
	iptables = dockerfw.BackendIPTables
)

// unit is docker-ce's unit file with options behind its own.
func unit(options string) string {
	return "[Unit]\nDescription=Docker Application Container Engine\nAfter=network-online.target\n\n[Service]\nType=notify\n" +
		"# the default is not to use systemd for cgroups\nExecStart=/usr/bin/dockerd -H fd:// --containerd=/run/containerd/containerd.sock" + options +
		"\nExecReload=/bin/kill -s HUP $MAINPID\nRestart=always\n\n[Install]\nWantedBy=multi-user.target\n"
}

func dropIn(lines ...string) string { return "[Service]\n" + strings.Join(lines, "\n") + "\n" }

func running(words ...string) string { return strings.Join(words, "\x00") + "\x00" }

// write makes the files of a host below root; a content of "-> x" is a link.
func write(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, content := range files {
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
}

func TestNextStart(t *testing.T) {
	const (
		option = "--firewall-backend=nftables"
		empty  = "ExecStart="
		start  = "ExecStart=/usr/bin/dockerd -H fd:// "
		// Debian's docker.io.
		debian = "[Service]\nEnvironmentFile=-/etc/default/docker\nExecStart=/usr/sbin/dockerd -H fd:// $DOCKER_OPTS\n"
		runDir = "/run/systemd/system/docker.service.d/"
	)
	for _, tt := range []struct {
		name  string
		files map[string]string
		want  Start // ConfigFile is DaemonFile where the case names none
		err   string
	}{
		{"no Docker", nil, Start{}, ""},
		{"nothing named", map[string]string{unitFile: unit(""), daemonJSON: `{"debug": true}`}, Start{}, ""},
		{"in daemon.json", map[string]string{unitFile: unit(""), daemonJSON: `{"firewall-backend": "nftables"}`}, Start{Backend: nftables, SetIn: daemonJSON}, ""},
		{"in the unit file", map[string]string{unitFile: unit(" " + option)}, Start{Backend: nftables, SetIn: unitFile}, ""},
		{"as two words", map[string]string{unitFile: unit(" --firewall-backend iptables --debug")}, Start{Backend: iptables, SetIn: unitFile}, ""},
		{"the last of two", map[string]string{unitFile: unit(" " + option + " --firewall-backend=iptables")}, Start{Backend: iptables, SetIn: unitFile}, ""},
		{"in quotes", map[string]string{unitFile: unit(` --label "a b=--iptables=false" '` + option + `'`)}, Start{Backend: nftables, SetIn: unitFile}, ""},
		{"as the value of another option", map[string]string{unitFile: unit(" --label iptables=false --label firewall-backend=nftables")}, Start{}, ""},
		{"with a value in quotes", map[string]string{unitFile: unit(` --firewall-backend="nftables"`)}, Start{Backend: nftables, SetIn: unitFile}, ""},
		{"behind an escaped quote", map[string]string{unitFile: unit(` --label a=\" ` + option)}, Start{Backend: nftables, SetIn: unitFile}, ""},
		{"on a line of its own", map[string]string{unitFile: unit(" \\\n  # why\n  --debug \\\n  " + option)}, Start{Backend: nftables, SetIn: unitFile}, ""},
		{"an empty value", map[string]string{unitFile: unit(" --firewall-backend=")}, Start{SetIn: unitFile}, ""},
		{"an empty value in daemon.json", map[string]string{daemonJSON: `{"firewall-backend": ""}`}, Start{SetIn: daemonJSON}, ""},
		{"in other commands and sections", map[string]string{unitFile: "[X-Old]\n" + start + option + "\n[Service]\nExecStartPre=/usr/bin/dockerd --validate " + option + "\n" +
			start + "\n#" + start + option + "\n[Install]\n" + start + option + "\n"}, Start{}, ""},

		{"in a drop-in, after an empty ExecStart=", map[string]string{unitFile: unit(""), override: dropIn(empty, start+option)}, Start{Backend: nftables, SetIn: override}, ""},
		{"a drop-in takes it away", map[string]string{unitFile: unit(" " + option), override: dropIn(empty, start)}, Start{}, ""},
		{"a drop-in for something else", map[string]string{unitFile: unit(" " + option), override: dropIn("Environment=HTTP_PROXY=http://u:p@192.0.2.1")}, Start{Backend: nftables, SetIn: unitFile}, ""},
		{"the last drop-in by its name", map[string]string{unitFile: unit(""), override: dropIn(empty, start+option),
			runDir + "z.conf": dropIn(empty, start+"--firewall-backend=iptables"), runDir + "a.conf": dropIn(empty, start)}, Start{Backend: iptables, SetIn: runDir + "z.conf"}, ""},
		{"a drop-in hides one of its name", map[string]string{unitFile: unit(""), override: dropIn("Restart=no"), runDir + "override.conf": dropIn(empty, start+option)}, Start{}, ""},
		{"so does a link to /dev/null", map[string]string{unitFile: unit(""), override: "-> /dev/null", runDir + "override.conf": dropIn(empty, start+option)}, Start{}, ""},
		{"and one that leads nowhere", map[string]string{unitFile: unit(""), override: "-> gone", runDir + "override.conf": dropIn(empty, start+option)}, Start{}, ""},
		{"files systemd leaves out", map[string]string{unitFile: unit(""), override + ".bak": dropIn(empty, start+option), runDir + ".#a.conf": dropIn(empty, start+option)}, Start{}, ""},
		{"the admin's unit file hides the package's", map[string]string{unitFile: unit(" " + option), etcUnit: unit(" --firewall-backend=iptables")}, Start{Backend: iptables, SetIn: etcUnit}, ""},
		{"a masked unit", map[string]string{unitFile: unit(" " + option), etcUnit: "-> /dev/null", override: dropIn(empty, start+option)}, Start{}, ""},

		{"through a variable", map[string]string{unitFile: debian, cmdline: running("/usr/sbin/dockerd", "-H", "fd://", option)}, Start{Backend: nftables, SetIn: unitFile}, ""},
		{"through a variable in its value", map[string]string{unitFile: unit(" --firewall-backend ${BACKEND}"), cmdline: running("/usr/bin/dockerd", "--firewall-backend", "nftables")},
			Start{Backend: nftables, SetIn: unitFile}, ""},
		{"through systemd's %", map[string]string{unitFile: unit(" --config-file=%E/docker/other.json"), cmdline: running("dockerd", "--config-file=/etc/docker/other.json"),
			"/etc/docker/other.json": "{}"}, Start{ConfigFile: "/etc/docker/other.json"}, ""},
		{"through a script", map[string]string{unitFile: "[Service]\nExecStart=/usr/local/bin/start-docker\n", cmdline: running("/usr/bin/dockerd", option)}, Start{Backend: nftables, SetIn: unitFile}, ""},
		{"beside a variable, changed since Docker's start", map[string]string{unitFile: debian, override: dropIn(empty, start+option+" $DOCKER_OPTS"),
			cmdline: running("/usr/sbin/dockerd", "-H", "fd://", "--firewall-backend=iptables", "--ip6tables=false")}, Start{Backend: nftables, SetIn: override, NoIP6Tables: true}, ""},
		{"no variable: the running daemon does not count", map[string]string{unitFile: unit(" --label a=$$b%%"), cmdline: running("/usr/bin/dockerd", option)}, Start{}, ""},
		{"a variable, and Docker does not run", map[string]string{unitFile: debian, daemonJSON: `{"firewall-backend": "nftables"}`}, Start{Backend: nftables, SetIn: daemonJSON},
			unitFile + ": the start command takes options from elsewhere, which only a running Docker shows"},
		{"a variable, and another program has the number", map[string]string{unitFile: debian, cmdline: running("/usr/bin/s3cret", option)}, Start{},
			unitFile + ": the start command takes options from elsewhere, which only a running Docker shows"},

		{"in another file", map[string]string{unitFile: unit(" --config-file=/etc/docker/other.json"), daemonJSON: `{"iptables": false}`, "/etc/docker/other.json": `{"firewall-backend": "nftables"}`},
			Start{Backend: nftables, SetIn: "/etc/docker/other.json", ConfigFile: "/etc/docker/other.json"}, ""},
		{"another file that is missing", map[string]string{unitFile: unit(" --config-file /etc/docker/other.json " + option)},
			Start{Backend: nftables, SetIn: unitFile, ConfigFile: "/etc/docker/other.json"}, "/etc/docker/other.json: the file is missing, and Docker does not start without it"},

		{"in two places at once", map[string]string{unitFile: unit(" " + option), daemonJSON: `{"firewall-backend": "nftables"}`}, Start{Backend: nftables, SetIn: daemonJSON, AlsoIn: unitFile}, ""},
		{"in two places, which differ", map[string]string{unitFile: unit(" " + option), daemonJSON: `{"firewall-backend": "iptables"}`}, Start{Backend: nftables, SetIn: daemonJSON, AlsoIn: unitFile}, ""},
		{"and the other way round", map[string]string{unitFile: unit(" --firewall-backend=iptables"), daemonJSON: `{"firewall-backend": "nftables"}`}, Start{Backend: nftables, SetIn: daemonJSON, AlsoIn: unitFile}, ""},
		{"in two places, one of them empty", map[string]string{unitFile: unit(" --firewall-backend=iptables"), daemonJSON: `{"firewall-backend": ""}`}, Start{Backend: iptables, SetIn: daemonJSON, AlsoIn: unitFile}, ""},

		{"the other settings in daemon.json", map[string]string{daemonJSON: `{"iptables": false, "ip6tables": false, "ip-forward": false, "allow-direct-routing": true}`},
			Start{RulesOff: daemonJSON, NoIP6Tables: true, NoIPForward: true, AllowDirectRouting: true}, ""},
		{"the other settings in a drop-in", map[string]string{unitFile: unit(""), override: dropIn(empty, start+"--iptables=false --ip6tables=0 --ip-forward=F --allow-direct-routing")},
			Start{RulesOff: override, NoIP6Tables: true, NoIPForward: true, AllowDirectRouting: true}, ""},
		{"the other settings as Docker has them", map[string]string{unitFile: unit(" --iptables --ip6tables=true --ip-forward=1 --allow-direct-routing=false")}, Start{}, ""},

		{"a fault in daemon.json", map[string]string{unitFile: unit(" " + option), daemonJSON: "{\n  s3cret\n}"}, Start{Backend: nftables, SetIn: unitFile}, daemonJSON + ": line 2 is not valid JSON"},
		{"a backend Docker does not know", map[string]string{unitFile: unit(" --firewall-backend=s3cret")}, Start{}, unitFile + `: "firewall-backend" has a value that Docker does not know`},
		{"a switch that is neither on nor off", map[string]string{unitFile: unit(""), override: dropIn(empty, start+"--iptables=s3cret")}, Start{}, override + `: "iptables" has a value that Docker does not know`},
		{"a file that is too long", map[string]string{daemonJSON: strings.Repeat(" ", maxFile+1)}, Start{}, daemonJSON + ": it is longer than 1 MiB"},
		{"a unit that is too long", map[string]string{unitFile: unit(" "+option) + strings.Repeat("#", maxFile)}, Start{}, unitFile + ": it is longer than 1 MiB"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			write(t, root, tt.files)
			want := tt.want
			if want.ConfigFile == "" {
				want.ConfigFile = daemonJSON
			}
			got, err := NextStart(root, 42)
			if got != want {
				t.Errorf("NextStart:\n%+v\nwant\n%+v", got, want)
			}
			if (err == nil) != (tt.err == "") || err != nil && err.Error() != tt.err {
				t.Errorf("error %v, want %q", err, tt.err)
			}
		})
	}
}

// TestNextStartWithoutFile: --config-file= has Docker read no file at all.
func TestNextStartWithoutFile(t *testing.T) {
	root := t.TempDir()
	write(t, root, map[string]string{unitFile: unit(" --config-file="), daemonJSON: `{"firewall-backend": "nftables"}`})
	if got, err := NextStart(root, 0); err != nil || got != (Start{}) {
		t.Errorf("NextStart: %+v, %v; want nothing", got, err)
	}
}

func TestDaemonPID(t *testing.T) {
	for content, want := range map[string]int{"1234": 1234, "1234\n": 1234, "": 0, "x": 0} {
		root := t.TempDir()
		write(t, root, map[string]string{"/run/docker.pid": content})
		if got := DaemonPID(root); got != want {
			t.Errorf("DaemonPID with %q: %d, want %d", content, got, want)
		}
	}
	if got := DaemonPID(t.TempDir()); got != 0 {
		t.Errorf("DaemonPID without the file: %d, want 0", got)
	}
}

// reasons are all that NextStart says about a file, beside what the system does.
var reasons = regexp.MustCompile(`^(the start command takes options from elsewhere, which only a running Docker shows|it is longer than 1 MiB` +
	`|the file is missing, and Docker does not start without it|line [0-9]+ is not valid JSON|it is not UTF-8|it does not hold one JSON object` +
	`|"(firewall-backend|iptables|ip6tables|ip-forward|allow-direct-routing)" has a value that Docker does not know` +
	`|is a directory|not a directory|invalid argument|file name too long)$`)

// FuzzNextStart feeds arbitrary files to the reader of Docker's start: the
// result names a backend that Docker has and files that were there to read, and
// the error a file and a reason, so nothing else that stands in them gets out.
func FuzzNextStart(f *testing.F) {
	f.Add(unit(" --firewall-backend=nftables"), dropIn("ExecStart="), `{"iptables": false}`, "")
	f.Add("[Service]\nExecStart=dockerd $A", dropIn("ExecStart=", `ExecStart="dockerd" '--iptables=false' \`, "--config-file /etc/docker/other.json"),
		"{", running("dockerd", "--firewall-backend", "nftables"))
	f.Add("[Service]\nExecStart=-@/usr/bin/dockerd x --firewall-backend=a \\\n;\n--ip-forward", "\\\n[Service]\nExecStart=%", "", "\x00")
	f.Add(unit(" --config-file=../../etc"), "", "[]", "")
	root := f.TempDir()
	f.Fuzz(func(t *testing.T, unit, dropIn, file, line string) {
		files := map[string]string{unitFile: unit, override: dropIn, daemonJSON: file, cmdline: line}
		for name, content := range files {
			at := filepath.Join(root, name)
			if err := errors.Join(os.MkdirAll(filepath.Dir(at), 0o750), os.WriteFile(at, []byte(content), 0o600)); err != nil {
				t.Fatal(err)
			}
		}
		got, err := NextStart(root, 42)
		if got.Backend != "" && got.Backend != iptables && got.Backend != nftables {
			t.Fatalf("%q: the backend %q", files, got.Backend)
		}
		read := []string{unitFile, override, daemonJSON, got.ConfigFile}
		for _, name := range []string{got.SetIn, got.AlsoIn, got.RulesOff} {
			if name != "" && !slices.Contains(read, name) {
				t.Fatalf("%q: a setting in %q", files, name)
			}
		}
		if err != nil && !slices.ContainsFunc(read, func(name string) bool {
			reason, ok := strings.CutPrefix(err.Error(), name+": ")
			return ok && reasons.MatchString(reason)
		}) {
			t.Fatalf("%q: the error %q", files, err)
		}
	})
}
