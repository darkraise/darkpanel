package facts

import (
	"bytes"
	"slices"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
)

func aptConfig(dump string) programs {
	return programs{"/usr/bin/apt-config dump": core.CmdResult{Stdout: []byte(dump)}}
}

func TestAptSources(t *testing.T) {
	for _, c := range []struct {
		what, name, text string
		unsigned         bool
	}{
		{"a signed line", "a.list", "deb [arch=amd64 signed-by=/etc/apt/keyrings/x.gpg] https://download.docker.com/linux/debian trixie stable\n", false},
		{"a trusted line", "a.list", "deb [ arch=amd64 trusted=yes ] http://user:s3cret@vendor.example/ stable main\n", true},
		{"a trusted line for sources", "a.list", "  deb-src\t[trusted=true] https://vendor.example/ stable main\n", true},
		{"an insecure line", "a.list", "deb [allow-insecure=yes] https://vendor.example/ stable main\n", true},
		{"a line that is not trusted", "a.list", "deb [trusted=no] https://vendor.example/ stable main\n", false},
		{"a comment", "a.list", "# deb [trusted=yes] https://vendor.example/ stable main\n", false},
		{"the word behind the line", "a.list", "deb https://vendor.example/ stable main # [trusted=yes]\n", false},
		{"a folder of the host", "a.list", "deb [trusted=yes] file:/srv/repo ./\ndeb [trusted=yes] copy:/srv/repo ./\ndeb [trusted=yes] cdrom:[Debian 13]/ trixie main\n", false},
		{"a second line", "a.list", "deb https://a.example/ stable main\ndeb [trusted=yes] https://b.example/ stable main\n", true},
		{"the last of two words", "a.list", "deb [trusted=yes trusted=no] https://b.example/ stable main\n", false},
		{"a hash in the options", "a.list", "deb [signed-by=/etc/x#y.gpg trusted=yes] https://b.example/ stable main\n", true},
		{"a signed entry", "a.sources", "Types: deb\nURIs: https://vendor.example/\nSuites: stable\nSigned-By: /etc/apt/keyrings/x.gpg\n", false},
		{"a trusted entry", "a.sources", "Types: deb\nURIs: https://vendor.example/\nSuites: stable\nTrusted: yes\n", true},
		{"an insecure entry in other letters", "a.sources", "types: deb\nuris:\n https://vendor.example/\nallow-insecure: TRUE\n", true},
		{"an entry that is off", "a.sources", "Enabled: no\nTypes: deb\nURIs: https://vendor.example/\nTrusted: yes\n", false},
		{"an entry that is on", "a.sources", "Enabled: yes\nTypes: deb\nURIs: https://vendor.example/\nTrusted: yes\n", true},
		{"one entry off, one on", "a.sources", "Enabled: no\nURIs: https://a.example/\nTrusted: yes\n\n\nURIs: https://b.example/\nTrusted: yes\n", true},
		{"an entry of the host", "a.sources", "Types: deb\nURIs: file:/srv/repo\nTrusted: yes\n", false},
		{"an entry of the host and another", "a.sources", "Types: deb\nURIs: file:/srv/repo https://vendor.example/\nTrusted: yes\n", true},
		{"a comment in an entry", "a.sources", "Types: deb\n#Trusted: yes\nURIs: https://vendor.example/\n", false},
		{"a blank that does not end an entry", "a.sources", "URIs: https://vendor.example/\n \nTrusted: yes\n", true},
		{"line ends of Windows", "a.sources", "URIs: https://vendor.example/\r\nTrusted: yes\r\n", true},
		{"a comment that would end an entry", "a.sources", "URIs: https://vendor.example/\n#\nTrusted: yes\n", true},
		{"the other form", "a.sources", "deb [trusted=yes] https://vendor.example/ stable main\n", false},
		{"a file apt passes over", "vendor.list.save", "deb [trusted=yes] https://vendor.example/ stable main\n", false},
		{"a file name apt refuses", "ven dor.list", "deb [trusted=yes] https://vendor.example/ stable main\n", false},
		{"a hidden file", ".a.list", "deb [trusted=yes] https://vendor.example/ stable main\n", false},
	} {
		h := newHost(t)
		h.dir("/etc/apt/sources.list.d", 0, 0, 0o755)
		h.root("/etc/apt/sources.list", "deb http://deb.debian.org/debian trixie main\n")
		h.root("/etc/apt/sources.list.d/"+c.name, c.text)
		env := testEnv(t)
		env.Exec = aptConfig("APT \"\";\n")
		f, got := h.read(PartApt, env, Input{})
		var want []string
		if c.unsigned {
			want = []string{"/etc/apt/sources.list.d/" + c.name}
		}
		if !slices.Equal(f.Apt.Unsigned, want) || len(got.missed) != 0 {
			t.Errorf("%s: unsigned %q, missed %q, want %q", c.what, f.Apt.Unsigned, got.missed, want)
		}
	}
}

func TestAptSettings(t *testing.T) {
	h := newHost(t)
	h.root("/etc/apt/sources.list", "deb [trusted=yes] http://deb.debian.org/debian trixie main\n")
	env := testEnv(t)
	env.Exec = aptConfig("Acquire::AllowInsecureRepositories \"0\";\nAPT::Get::AllowUnauthenticated \"false\";\nAcquire::http::Proxy \"http://u:s3cret@proxy/\";\n")
	f, _ := h.read(PartApt, env, Input{})
	if !slices.Equal(f.Apt.Unsigned, []string{"/etc/apt/sources.list"}) || len(f.Apt.Settings) != 0 {
		t.Errorf("%+v, want the main file and no setting", *f.Apt)
	}
	env.Exec = aptConfig("acquire::allowinsecurerepositories \"1\";\nAPT::Get::AllowUnauthenticated \"yes\";\n")
	f, _ = h.read(PartApt, env, Input{})
	if want := []string{"Acquire::AllowInsecureRepositories", "APT::Get::AllowUnauthenticated"}; !slices.Equal(f.Apt.Settings, want) {
		t.Errorf("settings %q, want %q", f.Apt.Settings, want)
	}
	// The files count when the settings cannot be read.
	env.Exec = programs{}
	f, got := h.read(PartApt, env, Input{})
	if len(f.Apt.Unsigned) != 1 || len(got.missed) != 1 {
		t.Errorf("without apt-config: %+v, missed %q", *f.Apt, got.missed)
	}
	h.root("/etc/apt/sources.list.d/large.list", string(make([]byte, maxSmall+1)))
	if _, got := h.read(PartApt, env, Input{}); len(got.missed) != 2 {
		t.Errorf("a file that is too large: missed %q", got.missed)
	}
}

func FuzzSources(f *testing.F) {
	f.Add([]byte("deb [ arch=amd64 trusted=yes signed-by=\"/a b\" ] cdrom:[Debian 13]/ trixie main # x\n"))
	f.Add([]byte("Enabled: no\nURIs:\n https://a/\n file:/b\nTrusted: yes\n\nTypes: deb\n"))
	f.Fuzz(func(t *testing.T, text []byte) {
		// Without one of the words that turn the check off, no source is
		// unsigned.
		off := bytes.Contains(bytes.ToLower(text), []byte("trusted")) || bytes.Contains(bytes.ToLower(text), []byte("allow-insecure"))
		if (unsignedLines(text) || unsignedEntries(text)) && !off {
			t.Errorf("%q has an unsigned source", text)
		}
	})
}
