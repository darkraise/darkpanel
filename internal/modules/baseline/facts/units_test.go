package facts

import (
	"slices"
	"strings"
	"testing"
)

func TestParseUnit(t *testing.T) {
	got := parseUnit([]byte("Alias=a\n# comment\n[Unit]\nDescription=A \\\n  long \\\n# comment\n; comment\n one\n\n[Service]\n ExecStart = /bin/a b=c  \nExecStart=\nbroken\n\n[ X ]\nUser=root\\"))
	want := []unitLine{{key: "Alias", value: "a"}, {section: "Unit", key: "Description", value: "A    long   one"}, {section: "Service", key: "ExecStart", value: "/bin/a b=c"},
		{section: "Service", key: "ExecStart"}, {section: " X ", key: "User", value: "root"}}
	if len(got) != len(want) {
		t.Fatalf("%d lines %+v, want %+v", len(got), got, want)
	}
	for i := range want {
		got[i].value = strings.Join(strings.Fields(got[i].value), " ")
		want[i].value = strings.Join(strings.Fields(want[i].value), " ")
		if got[i] != want[i] {
			t.Errorf("line %d: %+v, want %+v", i, got[i], want[i])
		}
	}
}

// systemd reads no further than a broken section.
func TestABrokenSectionEndsAFile(t *testing.T) {
	if got := parseUnit([]byte("[Service]\nUser=a\n[Install\nUser=b\n[Service]\nUser=c\n")); len(got) != 1 || got[0].value != "a" {
		t.Errorf("%+v, want the first user alone", got)
	}
}

func TestALineGoesOn(t *testing.T) {
	for text, lines := range map[string]int{"A=1\nB=2\n": 2, "A=1\\\nB=2\n": 1, "A=1\\\\\nB=2\n": 2, "A=1\\\\\\\nB=2\n": 1} {
		if got := parseUnit([]byte(text)); len(got) != lines {
			t.Errorf("%q: %+v, want %d settings", text, got, lines)
		}
	}
}

func TestSplitWords(t *testing.T) {
	for line, want := range map[string][]string{
		`/bin/sh -c 'exec "$1"' x`:    {"/bin/sh", "-c", `exec "$1"`, "x"},
		`"/opt/my app/run" --a="b c"`: {"/opt/my app/run", "--a=b c"},
		`/opt/my\x20app/run a\sb \"c`: {"/opt/my app/run", "a b", `"c`},
		"  /bin/a\t ;  /bin/b \\; ":   {"/bin/a", ";", "/bin/b", `;`},
		`'unfinished word`:            {"unfinished word"},
		`""`:                          {""},
		``:                            nil,
		`/bin/x \`:                    {"/bin/x", `\`},
	} {
		var got []string
		for _, w := range splitWords(line) {
			got = append(got, w.text)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", line, got, want)
		}
	}
	if w := splitWords(`a ; b \; ";"`); !w[1].bare || w[3].bare || w[4].bare {
		t.Errorf("%+v: only the first semicolon ends a command", w)
	}
}

// The programs that a unit starts as root count, with a script behind an
// interpreter, and no other argument does.
func TestUnitPrograms(t *testing.T) {
	h := newHost(t)
	for _, name := range []string{"/usr/bin/python3", "/usr/bin/bash", "/usr/bin/env", "/usr/local/bin/tool", "/usr/bin/tool", "/opt/app/run.sh", "/opt/app/x y.sh", "/etc/app.conf",
		"/opt/app/bin/job", "/root/run.sh"} {
		h.root(name, "")
	}
	for _, c := range []struct {
		what, unit string
		want       []string
	}{
		{"the program of root", "[Service]\nExecStart=/opt/app/run.sh --token s3cret\n", []string{"/opt/app/run.sh"}},
		{"every line that starts one", "[Service]\nExecCondition=/a\nExecStartPre=-/b\nExecStart=/c\nExecStartPost=/d\nExecReload=/e\nExecStop=/f\nExecStopPost=/g\nExecSearchPath=/h\nExecPaths=/i\n",
			[]string{"/a", "/b", "/c", "/d", "/e", "/f", "/g"}},
		{"two lines of one kind", "[Service]\nExecStartPre=/a\nExecStartPre=/b\n", []string{"/a", "/b"}},
		{"another user", "[Service]\nUser=deploy\nExecStart=/opt/app/run.sh\n", nil},
		{"another user, but + and !", "[Service]\nExecStartPre=+/a\nExecStart=!/b\nExecStop=-!!/c\nExecStopPost=!-!/d\nExecReload=/e\nUser=deploy\n", []string{"/a", "/b"}},
		{"another user for the start alone", "[Service]\nUser=deploy\nPermissionsStartOnly=yes\nExecStartPre=/a\nExecStart=/b\nExecStop=/c\n", []string{"/a", "/c"}},
		{"a user in another section", "[Unit]\nUser=deploy\n[Service]\nExecStart=/a\n[Install]\nWantedBy=multi-user.target\nUser=deploy\n", []string{"/a"}},
		{"a user in no section", "User=deploy\n[Service]\nExecStart=/a\n", []string{"/a"}},
		{"a user behind another section", "[Service]\nExecStart=/a\n[Unit]\nDescription=x\n[Service]\nUser=deploy\n", nil},
		{"a program in another section", "[Service]\nExecStart=/a\n[X-Mine]\nExecStart=/b\n[Socket]\nExecStartPre=/c\n", []string{"/a"}},
		{"a user of the unit's own", "[Service]\nDynamicUser=yes\nExecStart=/opt/app/run.sh\nExecStartPre=+/a\n", []string{"/a"}},
		{"such a user taken back", "[Service]\nDynamicUser=yes\nDynamicUser=no\nExecStart=/a\n", []string{"/a"}},
		{"such a user and a word that is no switch", "[Service]\nDynamicUser=yes\nDynamicUser=\nExecStart=/a\n", nil},
		{"root by name and by id", "[Service]\nUser=deploy\nUser=root\nExecStart=/a\n", []string{"/a"}},
		{"the user taken back", "[Service]\nUser=deploy\nUser=\nExecStart=/a\n", []string{"/a"}},
		{"lines of one kind taken back", "[Service]\nExecStartPre=/a\nExecStart=/b\nExecStart=\nExecStart=/c\n", []string{"/a", "/c"}},
		{"lines taken back", "[Service]\nExecStart=/a\nExecStart=\nExecStart=/b\n", []string{"/b"}},
		{"all prefixes and quotes", "[Service]\nExecStart=-@:\"/opt/app/x y.sh\" name\n", []string{"/opt/app/x y.sh"}},
		{"two commands", "[Service]\nExecStart=/a x ; /b ';' /c\n", []string{"/a", "/b"}},
		{"a name without a slash", "[Service]\nExecStart=tool\nExecStartPre=nothing\n", []string{"/usr/local/bin/tool"}},
		{"a name that systemd fills in", "[Service]\nExecStart=/opt/%i/run\n", nil},
		{"a script behind python3", "[Service]\nExecStart=/usr/bin/python3 -u /opt/app/run.sh /etc/app.conf\n", []string{"/usr/bin/python3", "/opt/app/run.sh"}},
		{"a script behind bash -c", "[Service]\nExecStart=/usr/bin/bash -c 'cd /opt && exec /opt/app/run.sh; true'\n", []string{"/usr/bin/bash", "/opt/app/run.sh"}},
		{"a script behind env", "[Service]\nExecStart=/usr/bin/env A=/etc/app.conf python3 /opt/app/run.sh\n", []string{"/usr/bin/env", "/opt/app/run.sh"}},
		{"a script behind a name of its own", "[Service]\nExecStart=@/usr/bin/python3 /etc/app.conf /opt/app/run.sh\n", []string{"/usr/bin/python3", "/opt/app/run.sh"}},
		{"a script in the unit's folder", "[Service]\nWorkingDirectory=/opt/app\nExecStart=/usr/bin/python3 -u run.sh /etc/app.conf\n", []string{"/usr/bin/python3", "/opt/app/run.sh"}},
		{"such a script behind bash -c", "[Service]\nWorkingDirectory=-/opt/app\nExecStart=/usr/bin/bash -c 'exec ./bin/job; true'\n", []string{"/usr/bin/bash", "/opt/app/bin/job"}},
		{"such a script behind env", "[Service]\nWorkingDirectory=/opt/app\nExecStart=/usr/bin/env A=1 bash run.sh\n", []string{"/usr/bin/env", "/opt/app/run.sh"}},
		{"such a script in root's home", "[Service]\nWorkingDirectory=~\nExecStart=/usr/bin/bash run.sh\n", []string{"/usr/bin/bash", "/root/run.sh"}},
		{"such a script, but the folder is taken back", "[Service]\nWorkingDirectory=/opt/app\nWorkingDirectory=\nExecStart=/usr/bin/bash run.sh\n", []string{"/usr/bin/bash"}},
		{"such a script of a program", "[Service]\nWorkingDirectory=/opt/app\nExecStart=/a run.sh\n", []string{"/a"}},
		{"a script with a blank in its name", "[Service]\nExecStart=/usr/bin/bash \"/opt/app/x y.sh\" /etc/app.conf\n", []string{"/usr/bin/bash", "/opt/app/x y.sh"}},
		{"an argument that is no file", "[Service]\nExecStart=/usr/bin/bash -c /opt/app/gone.sh /opt\n", []string{"/usr/bin/bash"}},
		{"an argument of a program", "[Service]\nExecStart=/opt/app/run.sh /etc/app.conf\n", []string{"/opt/app/run.sh"}},
	} {
		h.root("/etc/systemd/system/app.service", c.unit)
		k, err := h.deps().disk()
		if err != nil {
			t.Fatal(err)
		}
		lines, err := k.unit("app.service")
		if err != nil {
			t.Fatal(err)
		}
		if got := k.rootPrograms(lines); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", c.what, got, c.want)
		}
	}
}

// Only what a file in /etc/systemd/system says counts, on top of what the
// unit's own file and the other drop-ins say.
func TestLocalUnits(t *testing.T) {
	h := newHost(t)
	h.root("/usr/lib/systemd/system/a.service", "[Service]\nUser=a\nExecStart=/vendor/a\n")
	h.root("/etc/systemd/system/a.service.d/20-x.conf", "[Service]\nExecStartPre=/local/pre\n")
	h.root("/run/systemd/system/a.service.d/30-x.conf", "[Service]\nUser=root\n")
	h.root("/etc/systemd/system/a.service.d/note.txt", "[Service]\nExecStop=/note\n")
	h.root("/usr/lib/systemd/system/b.service", "[Service]\nExecStart=/vendor/b\n")
	h.root("/usr/lib/systemd/system/b.service.d/10-x.conf", "[Service]\nExecStartPre=/vendor/pre\n")
	h.root("/etc/systemd/system/b.service.d/10-x.conf", "[Service]\nExecStop=/local/stop\n")
	h.link("/etc/systemd/system/c.service", "/opt/c/c.service")
	h.root("/opt/c/c.service", "[Service]\nExecStart=/opt/c/run\n")
	h.link("/etc/systemd/system/masked.service", "/dev/null")
	h.root("/usr/lib/systemd/system/masked.service", "[Service]\nExecStart=/vendor/masked\n")
	h.root("/etc/systemd/system/masked.service.d/x.conf", "[Service]\nExecStart=/local/masked\n")
	h.root("/etc/systemd/system/t@.service", "[Service]\nUser=deploy\nExecStart=/local/t\n")
	h.root("/etc/systemd/system/t@one.service.d/x.conf", "[Service]\nExecStartPre=/local/one\nUser=\n")
	h.link("/etc/systemd/system/multi-user.target.wants/a.service", "/usr/lib/systemd/system/a.service")
	h.root("/etc/systemd/system/e.mount", "[Mount]\nWhat=/dev/sdb1\n")
	h.root("/etc/systemd/system/f.socket", "[Socket]\nExecStartPre=/local/f\nExecStopPre=/local/g\nExecStart=/local/h\n[Service]\nExecStartPre=/local/i\nUser=deploy\n")
	k, err := h.deps().disk()
	if err != nil {
		t.Fatal(err)
	}
	names, err := k.localUnits()
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a.service", "b.service", "f.socket", "masked.service", "t@.service", "t@one.service"}; !slices.Equal(names, want) {
		t.Errorf("local units %q, want %q", names, want)
	}
	for name, want := range map[string][]string{
		"a.service": {"/local/pre"}, "b.service": {"/local/stop"}, "masked.service": nil, "c.service": nil,
		"t@.service": nil, "t@one.service": {"/local/one", "/local/t"}, "f.socket": {"/local/f", "/local/g"},
	} {
		lines, err := k.unit(name)
		if err != nil {
			t.Fatal(err)
		}
		got := k.rootPrograms(lines)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s starts %q as root, want %q", name, got, want)
		}
	}
}

func FuzzUnit(f *testing.F) {
	f.Add([]byte("[Service]\nUser=deploy\nExecStart=-+@/usr/bin/env python3 \"/opt/a b\" ; /bin/b\\\n c\n"))
	f.Add([]byte("[Service]\nWorkingDirectory=/x\nExecStart=0/0"))
	f.Add([]byte("[Socket]\nListenStream=[::]:22\nListenStream=\nListenStream=2222\n"))
	f.Fuzz(func(t *testing.T, text []byte) {
		h := newHost(t)
		h.root("/usr/bin/python3", "")
		k, err := h.deps().disk()
		if err != nil {
			t.Fatal(err)
		}
		lines := parseUnit(text)
		for i := range lines {
			lines[i].local = true
			if strings.ContainsAny(lines[i].key, "\n=") || strings.Contains(lines[i].value, "\n") {
				t.Errorf("the line %+v", lines[i])
			}
		}
		for _, p := range k.rootPrograms(lines) {
			if !strings.HasPrefix(p, "/") || strings.Contains(p, "%") {
				t.Errorf("the program %q", p)
			}
		}
		for _, port := range streamPorts(lines) {
			if port < 1 || port > 65535 {
				t.Errorf("the port %d", port)
			}
		}
	})
}
