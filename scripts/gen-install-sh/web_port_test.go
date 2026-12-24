package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/update/trustedkeys"
)

// The local addresses of sockets, as the kernel prints them.
const (
	any4       = "00000000"
	loopback4  = "0100007F"
	route4     = "057100CB" // 203.0.113.5
	any6       = "00000000000000000000000000000000"
	loopback6  = "00000000000000000000000001000000"
	mapped4    = "0000000000000000FFFF0000"
	port8080   = ":1F90"
	port8081   = ":1F91"
	port8082   = ":1F92"
	connection = " 0100007F:01BB 01 "
)

// sockets writes the socket tables of a server with a listener on each of
// locals, or the state given after its address.
func (f *fixture) sockets(t *testing.T, locals ...string) {
	t.Helper()
	const header = "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"
	tables := map[string]string{"tcp": header, "tcp6": header}
	for _, local := range locals {
		table := "tcp"
		if strings.Index(local, ":") > 8 {
			table = "tcp6"
		}
		if !strings.Contains(local, " ") {
			local += " 00000000:0000 0A "
		}
		tables[table] += "   0: " + local + "00000000:00000000 00:00000000 00000000     0        0 1 1 0 100 0 0 10 0\n"
	}
	for name, text := range tables {
		writeFile(t, filepath.Join(f.root, "proc/net", name), text)
	}
}

// listening is a server with a listener on 0.0.0.0:8080 and [::]:8081, and a
// connection from port 8082.
func (f *fixture) listening(t *testing.T) {
	t.Helper()
	f.sockets(t, any4+port8080, any6+port8081, loopback4+port8082+connection)
}

func (f *fixture) dropIn(t *testing.T, name, text string) {
	t.Helper()
	writeFile(t, filepath.Join(f.root, "etc/systemd/system/darkpanel-controller.service.d", name), text)
}

func TestInstallWebPort(t *testing.T) {
	f := newFixture(t)
	if out, err := f.run("--role", "controller", "--web-port", "18080", "--agent-listen", "203.0.113.5:7443"); err != nil {
		t.Fatalf("install.sh: %v\n%s", err, out)
	}
	const options = "\n--agent-listen\n203.0.113.5:7443\n--web-port\n18080\n"
	if got := readFile(t, f.logBase+".args"); got != "system\ninstall\n--role\ncontroller"+options {
		t.Errorf("darkpanel ran with %q", got)
	}
	if got := readFile(t, f.logBase+".check"); !strings.Contains(got, "--check\n") || !strings.Contains(got, "--web-port\n18080\n") {
		t.Errorf("darkpanel checked %q, want the same options", got)
	}
}

func TestInstallWebPortRefusals(t *testing.T) {
	f := newFixture(t)
	for _, bad := range []string{"", "0", "80", "1023", "65536", "080", "18080 --x", "1e4", "http://127.0.0.1:18080", "18080\n1"} {
		out, err := f.run("--role", "controller", "--web-port", bad)
		if err == nil || !strings.Contains(string(out), "--web-port "+bad+" is not a port from 1024 to 65535") {
			t.Errorf("--web-port %q: err %v, output %q", bad, err, out)
		}
	}
	if out, err := f.run("--role", "agent", "--web-port", "18080"); err == nil || !strings.Contains(string(out), "--web-port is for --role controller") {
		t.Errorf("--role agent: err %v, output %q", err, out)
	}
	if got := f.tarballRequests.Load(); got != 0 {
		t.Errorf("refused options fetched %d tarballs, want none", got)
	}
}

// TestInstallChecksBeforeItChangesAnything: a binary that says the controller
// could not listen leaves the host as it was.
func TestInstallChecksBeforeItChangesAnything(t *testing.T) {
	f := newFixture(t)
	writeFile(t, f.logBase+".refuse", "")
	refused := func() {
		t.Helper()
		out, err := f.run("--role", "controller")
		if err == nil || !strings.Contains(string(out), "the controller could not listen here") || strings.Contains(string(out), "Installed darkpanel") {
			t.Fatalf("err %v, output %s", err, out)
		}
		if _, err := os.Stat(f.logBase + ".args"); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("system install ran: %v", err)
		}
	}
	refused()
	if _, err := os.Stat(filepath.Dir(f.bin())); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the binary directory is left behind: %v", err)
	}
	writeFile(t, f.bin(), "the installed version")
	refused()
	files, err := os.ReadDir(filepath.Dir(f.bin()))
	if err != nil || len(files) != 1 || readFile(t, f.bin()) != "the installed version" {
		t.Errorf("the installed binary changed: %v, %v", files, err)
	}
	if out, err := f.run("--role", "agent", "--token-file", f.tokenFile(t, "dpe1.x\n")); err != nil {
		t.Errorf("the agent role checks the controller's addresses: %v\n%s", err, out)
	}
}

func TestInstallOfAVersionWithoutWebPort(t *testing.T) {
	const refusal = "darkpanel 1.10.0 serves the web UI on port 8080 only, and this server uses port 18080; choose a newer version"
	const own = "[Service]\nExecStart=\nExecStart=/x serve --listen http://127.0.0.1:18080 --listen http://[::1]:18080 --listen tailscale\n"
	t.Run("asked for", func(t *testing.T) {
		f := newFixtureStub(t, oldStub)
		out, err := f.run("--role", "controller", "--web-port", "18080")
		if err == nil || !strings.Contains(string(out), refusal) {
			t.Errorf("err %v, output %s", err, out)
		}
		if _, err := os.Stat(f.bin()); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the binary was installed: %v", err)
		}
	})
	t.Run("in use", func(t *testing.T) {
		f := newFixtureStub(t, oldStub)
		f.dropIn(t, "10-agent.conf", own)
		if out, err := f.run("--role", "controller"); err == nil || !strings.Contains(string(out), refusal) {
			t.Errorf("err %v, output %s", err, out)
		}
	})
	t.Run("set by hand, which an old version keeps", func(t *testing.T) {
		f := newFixtureStub(t, oldStub)
		f.dropIn(t, "10-agent.conf", "[Service]\nExecStart=\nExecStart=/x serve\n")
		f.dropIn(t, "override.conf", own)
		if out, err := f.run("--role", "controller"); err != nil {
			t.Errorf("install.sh: %v\n%s", err, out)
		}
	})
}

func TestCurrentPort(t *testing.T) {
	needTools(t, "sh", "sed", "grep")
	p := script(t, []trustedkeys.Key{newSigner(t).key}, "https://example.com")
	const own = "[Service]\nExecStart=\nExecStart=/x serve"
	for _, tt := range []struct {
		name       string
		files      map[string]string
		port       string
		overridden bool
	}{
		{"no controller", nil, "8080", false},
		{"defaults", map[string]string{"10-agent.conf": own + "\n"}, "8080", false},
		{"loopback beside another loopback listener", map[string]string{"10-agent.conf": own + " --listen loopback --listen http://127.0.0.1:9090\n"}, "8080", false},
		{"another port", map[string]string{"10-agent.conf": own + " --listen http://127.0.0.1:18080 --listen tailscale\n"}, "18080", false},
		{"by hand, over several lines, without a last newline", map[string]string{
			"10-agent.conf": own + "\n", "override.conf": "[Service]\nExecStart=\nExecStart = /x serve \\\n  --listen=\"http://[::1]:19090\" \\\n --listen tailscale"}, "19090", true},
		{"a drop-in without a command", map[string]string{"10-agent.conf": own + "\n", "limits.conf": "[Service]\nExecStart=\nLimitNOFILE=4096\n"}, "8080", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := &fixture{root: t.TempDir()}
			for name, text := range tt.files {
				f.dropIn(t, name, text)
			}
			want := tt.port + "\nno\n"
			if tt.overridden {
				want = tt.port + "\nyes\n"
			}
			if got := libCall(t, p, []string{"DARKPANEL_INSTALL_ROOT=" + f.root}, "current_port; if overridden; then echo yes; else echo no; fi"); got != want {
				t.Errorf("current_port and overridden = %q, want %q", got, want)
			}
		})
	}
}

func TestPortUsed(t *testing.T) {
	needTools(t, "sh", "awk")
	p := script(t, []trustedkeys.Key{newSigner(t).key}, "https://example.com")
	for _, tt := range []struct {
		name, socket string
		want         string // for 127.0.0.1 and for 203.0.113.5
	}{
		{"every address", any4 + port8080, "yes yes "},
		{"every address, IPv6 too", any6 + port8080, "yes yes "},
		{"loopback", loopback4 + port8080, "yes no "},
		{"IPv6 loopback", loopback6 + port8080, "yes no "},
		{"IPv4 loopback of an IPv6 socket", mapped4 + loopback4 + port8080, "yes no "},
		{"another address", route4 + port8080, "no yes "},
		{"another address of an IPv6 socket", mapped4 + route4 + port8080, "no yes "},
		{"another port", any4 + port8081, "no no "},
		{"a connection", loopback4 + port8080 + connection, "no no "},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := &fixture{root: t.TempDir()}
			f.sockets(t, tt.socket)
			const call = `for ip in 127.0.0.1 203.0.113.5; do if port_used $ip 8080; then printf 'yes '; else printf 'no '; fi; done`
			if got := libCall(t, p, []string{"DARKPANEL_INSTALL_ROOT=" + f.root}, call); got != tt.want {
				t.Errorf("port_used = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestWizardPublicAddress: the public address that the wizard offers is one
// the controller can have, and it refuses one that another program holds.
func TestWizardPublicAddress(t *testing.T) {
	const own = "ExecStart=/x serve --listen loopback --listen tailscale --listen http://203.0.113.5:"
	stopped, active := noTool, "exit 0\n"
	for _, tt := range []struct {
		name, dropIn string
		sockets      []string
		systemctl    string
		askPort      bool
		choice       string // the default, 1 for the server's address on port, 2 for another one
		port, custom string
	}{
		{"both are taken", own + "8080\n", []string{any4 + port8080}, stopped, true, "1", "8081", ""},
		{"only the public one is", own + "8080\n", []string{route4 + port8080}, stopped, false, "1", "8081", ""},
		{"only loopback is", own + "8080\n", []string{loopback4 + port8080}, stopped, true, "2", "8081", "203.0.113.5:8080"},
		{"the running controller holds it", own + "8080\n", []string{loopback4 + port8080, route4 + port8080}, active, false, "1", "8080", ""},
		{"the running controller holds another", own + "8082\n", []string{loopback4 + port8080, route4 + port8080, route4 + port8082}, active, false, "2", "8081", "203.0.113.5:8082"},
		{"a first install", "", []string{route4 + port8080}, stopped, false, "1", "8081", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			f.sockets(t, tt.sockets...)
			if tt.dropIn != "" {
				f.dropIn(t, "10-agent.conf", tt.dropIn)
			}
			tm := f.wizard(t, map[string]string{"ip": fakeIPAddrs, "systemctl": tt.systemctl}, "TERM=dumb")
			for _, a := range []string{"", "", "4"} {
				tm.expect("]: ")
				tm.send(a)
			}
			if tt.askPort {
				tm.expect("Port for the web UI [8081]: ")
				tm.send("")
			}
			tm.expect("1) This server's address http://203.0.113.5:" + tt.port + " (port " + tt.port + " must be open)")
			tm.expect("Choice [" + tt.choice + ", q to quit]: ")
			tm.send("")
			want := "203.0.113.5:" + tt.port
			if tt.custom != "" {
				want = tt.custom
				tm.expect("[" + want + "]: ")
				tm.send("")
			}
			tm.expect("--web-listen http://" + want)
			tm.expect("Install now? [Y/n]: ")
			tm.send("n")
			_, _ = tm.wait()
		})
	}
	t.Run("a typed one", func(t *testing.T) {
		f := newFixture(t)
		f.sockets(t, route4+port8081)
		tm := f.wizard(t, map[string]string{"ip": fakeIPAddrs, "systemctl": stopped}, "TERM=dumb")
		for _, a := range []string{"", "", "2"} {
			tm.expect("]: ")
			tm.send(a)
		}
		tm.expect("Open the web UI on a public address?")
		tm.expect("Choice [1, q to quit]: ")
		tm.send("2")
		for _, port := range []string{"8081", "7443"} {
			tm.expect("[203.0.113.5:8080]: ")
			tm.send("203.0.113.5:" + port)
			tm.expect("port " + port + " is taken on this server")
		}
		tm.expect("[203.0.113.5:8080]: ")
		tm.send("203.0.113.5:8082")
		tm.expect("--web-listen http://203.0.113.5:8082")
		tm.expect("Install now? [Y/n]: ")
		tm.send("n")
		_, _ = tm.wait()
	})
}

func TestWizardOffersAFreeWebPort(t *testing.T) {
	const prompt = "Port 8080 of this server is in use by another program. Port for the web UI [8082]: "
	f := newFixture(t)
	f.listening(t)
	tm := f.wizard(t, map[string]string{"ip": fakeIPAddrs, "systemctl": noTool}, "TERM=dumb")
	for _, a := range []string{"", "", "4"} {
		tm.expect("]: ")
		tm.send(a)
	}
	for _, bad := range []struct{ answer, reason string }{
		{"8081", "port 8081 is taken on this server"}, {"7443", "port 7443 is taken on this server"}, {"80", "80 is not a port from 1024 to 65535"},
	} {
		tm.expect(prompt)
		tm.send(bad.answer)
		tm.expect(bad.reason)
	}
	tm.expect(prompt)
	tm.send("")
	tm.expect("1) This server's address http://203.0.113.5:8082 (port 8082 must be open)")
	tm.expect("Choice [1, q to quit]: ")
	tm.send("3")
	tm.expect("Web UI on this server: http://127.0.0.1:8082")
	tm.expect("sudo sh install.sh --role controller --version 1.10.0 --web-port 8082")
	tm.expect("Install now? [Y/n]: ")
	tm.send("")
	out, err := tm.wait()
	if err != nil {
		t.Fatalf("install.sh: %v\n%s", err, out)
	}
	if got := readFile(t, f.logBase+".args"); got != "system\ninstall\n--role\ncontroller\n--web-port\n8082\n" {
		t.Errorf("darkpanel ran with %q", got)
	}
	if !strings.Contains(out, "ssh -L 8082:127.0.0.1:8082 <this server>") || !strings.Contains(out, "browse to http://127.0.0.1:8082") {
		t.Errorf("the closing steps name another port:\n%s", out)
	}
}

func TestWizardOffersAFreeWebPortWithWhiptail(t *testing.T) {
	f := newFixture(t)
	f.listening(t)
	tools, log := fakeWhiptail(t, "0 controller", "0 1.10.0", "0 later", "0 18080", "0 no", "0 ")
	tools["systemctl"] = noTool
	if out, err := f.wizard(t, tools, "TERM=xterm").wait(); err != nil {
		t.Fatalf("install.sh: %v\n%s", err, out)
	}
	if calls := readFile(t, log); !strings.Contains(calls, "--inputbox|Port 8080 of this server is in use by another program. Port for the web UI|10|76|8082") {
		t.Errorf("whiptail calls:\n%s", calls)
	}
	if got := readFile(t, f.logBase+".args"); got != "system\ninstall\n--role\ncontroller\n--web-port\n18080\n" {
		t.Errorf("darkpanel ran with %q", got)
	}
}

// TestWizardKeepsTheWebPort: the port that the controller here has, chosen
// earlier or set by hand, is neither asked for nor taken for a public address.
func TestWizardKeepsTheWebPort(t *testing.T) {
	const own = "[Service]\nExecStart=\nExecStart=/x serve --listen http://127.0.0.1:18080 --listen http://[::1]:18080 --listen tailscale\n"
	for _, tt := range []struct {
		name  string
		setup func(*fixture)
		tools map[string]string
		port  string
	}{
		{"chosen earlier", func(f *fixture) { f.dropIn(t, "10-agent.conf", own) }, map[string]string{"systemctl": noTool}, "18080"},
		{"a running controller holds it", func(f *fixture) {
			f.sockets(t, loopback4+port8080, loopback6+port8080)
			f.dropIn(t, "10-agent.conf", "ExecStart=/x serve\n")
		}, map[string]string{"systemctl": "exit 0\n"}, "8080"},
		{"set by hand", func(f *fixture) {
			f.dropIn(t, "10-agent.conf", "ExecStart=/x serve\n")
			f.dropIn(t, "override.conf", own)
		}, map[string]string{"systemctl": noTool}, "18080"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			f.listening(t)
			tt.setup(f)
			tt.tools["ip"] = fakeIPAddrs
			tm := f.wizard(t, tt.tools, "TERM=dumb")
			for _, a := range []string{"", "", "4"} {
				tm.expect("]: ")
				tm.send(a)
			}
			tm.expect("1) This server's address http://203.0.113.5:" + tt.port)
			tm.expect("Choice [3, q to quit]: ")
			tm.send("")
			tm.expect("Install now? [Y/n]: ")
			tm.send("")
			out, err := tm.wait()
			if err != nil || strings.Contains(out, "is in use by another program") || !strings.Contains(out, "ssh -L "+tt.port+":127.0.0.1:"+tt.port) {
				t.Errorf("err %v, output:\n%s", err, out)
			}
			if got := readFile(t, f.logBase+".args"); got != "system\ninstall\n--role\ncontroller\n" {
				t.Errorf("darkpanel ran with %q", got)
			}
		})
	}
}
