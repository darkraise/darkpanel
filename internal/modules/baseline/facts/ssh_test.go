package facts

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/sys/unix"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/users"
	"github.com/darkraise/darkpanel/internal/platform"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
)

// sshdPrints is part of what sshd -T prints on Debian 13.
const sshdPrints = `port 22
listenaddress [::]:22
listenaddress 0.0.0.0:22
usepam yes
permitrootlogin without-password
passwordauthentication yes
kbdinteractiveauthentication no
pubkeyauthentication yes
permitemptypasswords no
forcecommand echo s3cret
setenv TOKEN=s3cret
kexalgorithms curve25519-sha256,ecdh-sha2-nistp256
authorizedkeysfile .ssh/authorized_keys .ssh/authorized_keys2
hostkey /etc/ssh/ssh_host_rsa_key
hostkey /etc/ssh/ssh_host_ed25519_key
hostkey /etc/ssh/ssh_host_ecdsa_key
authenticationmethods any
`

const (
	daemonPID  = 612 // the sshd that waits for connections
	sessionPID = 700 // one that serves a connection
	// ed25519Public and dsaPublic are the public halves of keys made for these
	// tests.
	ed25519Public = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIKxsoCqBq0bVXgqxZrZXq0mC1kB1w0yfVYkzS0rZ1n9E root@web-1\n"
	dsaPublic     = "ssh-dss AAAAB3NzaC1kc3MAAACBALL8c+3AFY+Vh/mPdAsrz1KWm4VF4K8r/1sAuCiWVHt2BHhNlGlLj91vqBk7J4rxAQ+b/tEalFKWmtXUXJnoQWlPLAPH6E78D6YWnZ" +
		"brNXJlkIPRVkCSMSqqvo//l+GDZ0gR9AsftfJDlgc/0pYipbai4R1a3d31xxugkjTh6jvTAAAAFQD2FW8hWRHNIBz4tTaZNjidfviLoQAAAIEAhsTo/IRMavhwr//O2LrsnLaU" +
		"UUv7taS45JjpkD6285L8hw8WD5tUvUWg9wByTUWewJFPJIXzaiqyH0Pu0wUf/GnLHNWY8fd7kzqPEQJoYGf0Wiykt0/xkT7ZTz/QZNkAnjq6ePB4sekaBbObdBLjEBes4WaVI" +
		"qlyUOqF9oFiRSAAAACAR+qBQMmxvisOcpj78iZ1juHZdfTQORQEYfoNOMjjPp9Hb7lJVxjfQGckGAEwgRgJWp+JK3ovH38WN9jR/8ZtWuSrkBbIlpqA7TFXzkhVusGz8N6TbZP" +
		"oyOcXHVT1OAmqgEZUHotxp1x/b5XpICS1PJa2CF8KCbKXbkmu1vBGBBg= deploy@web-1\n"
)

// rsaPublic is the public half of a new RSA key.
func rsaPublic(t *testing.T, bits int) string {
	t.Helper()
	t.Setenv("GODEBUG", "rsa1024min=0")
	key, err := rsa.GenerateKey(rand.Reader, bits)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := ssh.NewPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return string(ssh.MarshalAuthorizedKey(pub))
}

// sshHost runs sshd at port 22 as Debian does, and has the accounts root,
// www-data and deploy, whose password is set.
func sshHost(t *testing.T) (*fakeHost, core.Env) {
	h := newHost(t)
	h.file(platform.SshdPath, 0, 0, 0o755, "")
	h.root("/etc/default/ssh", "# Default settings for openssh-server.\n\n# Options to pass to sshd\nSSHD_OPTS=\n")
	h.file("/etc/ssh/ssh_host_ed25519_key", 0, 0, 0o600, "the private key")
	h.root("/etc/ssh/ssh_host_ed25519_key.pub", ed25519Public)
	h.file("/etc/ssh/ssh_host_rsa_key", 0, 0, 0o600, "the private key")
	h.root("/etc/ssh/ssh_host_rsa_key.pub", rsaPublic(t, 1024))
	h.accounts = []users.AccountFact{
		{Name: "root", Home: "/root", Login: true, Password: users.PasswordSet, Scheme: "yescrypt", Groups: []string{"root"}},
		{Name: "www-data", UID: 33, Home: "/var/www", Password: users.PasswordLocked, Groups: []string{"www-data"}},
		{Name: "deploy", UID: 1000, Home: "/home/deploy", Login: true, Password: users.PasswordSet, Scheme: "yescrypt", Groups: []string{"deploy"}},
	}
	h.ifaces = []netstat.Interface{{Name: "docker0", Addrs: []netip.Prefix{netip.MustParsePrefix("172.17.0.1/16")}},
		{Name: "eth0", Addrs: []netip.Prefix{netip.MustParsePrefix("fe80::1/64"), netip.MustParsePrefix("192.0.2.10/24"), netip.MustParsePrefix("192.0.2.11/24")}}}
	h.routes = []netstat.Route{route("0.0.0.0/0", "unicast", "eth0")}
	h.procs[1] = process{comm: "systemd", program: "/usr/lib/systemd/systemd"}
	h.procs[daemonPID] = process{comm: "sshd", program: platform.SshdPath}
	h.procs[sessionPID] = h.procs[daemonPID]
	h.listen(netstat.ProtoTCP, "0.0.0.0:22", 0, daemonPID)
	h.listen(netstat.ProtoTCP, "[::]:22", 0, daemonPID)
	env := testEnv(t)
	env.Exec = programs{}
	env.Units = units{}
	return h, env
}

// asSshd lets sshd answer: text for its files, and for a connection of an
// account at port text with the lines of its own in front, since sshd takes
// the first.
func asSshd(env *core.Env, text string, port int, own map[string]string) {
	p := programs{platform.SshdPath + " -T": {Stdout: []byte(text)}}
	for _, name := range []string{"root", "deploy", "anna"} {
		conn := platform.SshdConn{User: name, Client: netip.MustParseAddr("203.0.113.1"), Local: netip.MustParseAddr("192.0.2.10"), Port: uint16(port)} //nolint:gosec // G115: a port
		p[platform.SshdPath+" "+strings.Join(platform.SshdEffectiveFor(conn), " ")] = core.CmdResult{Stdout: []byte(own[name] + text)}
	}
	env.Exec = p
}

func TestSSH(t *testing.T) {
	h, env := sshHost(t)
	asSshd(&env, sshdPrints, 22, nil)
	f, got := h.read(PartSSH, env, Input{})
	want := &SSH{
		Installed: true, Ports: []int{22},
		Settings: map[string][]string{
			"port": {"22"}, "usepam": {"yes"}, "permitrootlogin": {"without-password"}, "passwordauthentication": {"yes"},
			"kbdinteractiveauthentication": {"no"}, "pubkeyauthentication": {"yes"}, "permitemptypasswords": {"no"},
			"kexalgorithms": {"curve25519-sha256,ecdh-sha2-nistp256"}, "authorizedkeysfile": {".ssh/authorized_keys .ssh/authorized_keys2"},
			"authenticationmethods": {"any"},
			// The third key that sshd names has no file.
			"hostkey": {"/etc/ssh/ssh_host_rsa_key", "/etc/ssh/ssh_host_ed25519_key"},
		},
		Passwords: []Password{{Account: "deploy", Ways: []string{"password"}}},
		HostKeys:  []HostKey{{File: "/etc/ssh/ssh_host_rsa_key", Type: "ssh-rsa", Bits: 1024}, {File: "/etc/ssh/ssh_host_ed25519_key", Type: "ssh-ed25519", Bits: 256}},
	}
	if !reflect.DeepEqual(f.SSH, want) || len(got.missed) != 0 || got.cut {
		t.Errorf("%+v, missed %q, want %+v", f.SSH, got.missed, want)
	}
	for _, name := range h.opened {
		if strings.HasSuffix(name, "_key") {
			t.Errorf("the private key %s was opened", name)
		}
	}
}

// A Match block that lets an account in is told apart from the settings for
// everybody.
func TestPasswordsOfMatchBlocks(t *testing.T) {
	h, env := sshHost(t)
	asSshd(&env, strings.Replace(sshdPrints, "passwordauthentication yes", "passwordauthentication no", 1), 22,
		map[string]string{"root": "passwordauthentication yes\npermitrootlogin yes\nkbdinteractiveauthentication yes\n"})
	f, _ := h.read(PartSSH, env, Input{})
	if want := []Password{{Account: "root", Ways: []string{"password", "keyboard-interactive"}, Match: true}}; !reflect.DeepEqual(f.SSH.Passwords, want) {
		t.Errorf("passwords %+v, want %+v", f.SSH.Passwords, want)
	}
	if got := f.SSH.Settings["passwordauthentication"]; !slices.Equal(got, []string{"no"}) {
		t.Errorf("passwordauthentication %q, want what holds outside the Match block", got)
	}
	// sshd answers for no connection only where no block asks for the port.
	p := maps.Clone(env.Exec.(programs))
	p[platform.SshdPath+" -T"] = core.CmdResult{ExitCode: 255, Stderr: []byte("'Match LocalPort' in configuration but 'lport' not in connection test specification.\r\n")}
	nobody := platform.SshdConn{User: "nobody", Client: netip.MustParseAddr("203.0.113.1"), Local: netip.MustParseAddr("127.0.0.1"), Port: 1}
	p[platform.SshdPath+" "+strings.Join(platform.SshdEffectiveFor(nobody), " ")] = env.Exec.(programs)[platform.SshdPath+" -T"]
	env.Exec = p
	again, _ := h.read(PartSSH, env, Input{})
	if !reflect.DeepEqual(again.SSH, f.SSH) {
		t.Errorf("with a block for a port: %+v, want %+v", again.SSH, f.SSH)
	}
}

func TestWhoIsAskedAbout(t *testing.T) {
	h, env := sshHost(t)
	asSshd(&env, sshdPrints, 22, nil)
	h.accounts = append(h.accounts, users.AccountFact{Name: "off", UID: 1002, Login: true, Expired: true, Password: users.PasswordSet},
		users.AccountFact{Name: "key-only", UID: 1003, Login: true, Password: users.PasswordLocked},
		users.AccountFact{Name: "with,comma", UID: 1004, Login: true, Password: users.PasswordSet})
	f, got := h.read(PartSSH, env, Input{})
	if len(f.SSH.Passwords) != 1 || !slices.Equal(got.missed, []string{`sshd cannot be asked about the account "with,comma"`}) || got.cut {
		t.Errorf("passwords %+v, missed %q, cut %t", f.SSH.Passwords, got.missed, got.cut)
	}
	h.accounts = h.accounts[:1]
	for i := range MaxPasswords {
		h.accounts = append(h.accounts, users.AccountFact{Name: "deploy", UID: 1000 + i, Login: true, Password: users.PasswordSet})
	}
	if f, got = h.read(PartSSH, env, Input{}); len(f.SSH.Passwords) != MaxPasswords-1 || !got.cut {
		t.Errorf("%d accounts and root: %d passwords, cut %t", MaxPasswords, len(f.SSH.Passwords), got.cut)
	}
	// An answer that sshd does not give is missed, not a refusal.
	h.accounts = h.accounts[:2]
	h.accounts[1].Name = "new"
	if f, got = h.read(PartSSH, env, Input{}); f.SSH.Refused != "" || len(got.missed) != 1 || len(f.SSH.Settings) == 0 {
		t.Errorf("refused %q, missed %q", f.SSH.Refused, got.missed)
	}
	// Without PAM sshd goes by another password than the host does, so it is
	// asked about an account that is locked too.
	h.accounts[1].Password = users.PasswordLocked
	for usePAM, missed := range map[string]int{"yes": 0, "no": 1} {
		asSshd(&env, strings.Replace(sshdPrints, "usepam yes", "usepam "+usePAM, 1), 22, nil)
		if _, got = h.read(PartSSH, env, Input{}); len(got.missed) != missed {
			t.Errorf("UsePAM %s: missed %q, want sshd asked about the locked account: %t", usePAM, got.missed, missed == 1)
		}
	}
}

// sshdRefuses answers what programs does not with refusal.
type sshdRefuses struct {
	programs
	refusal core.CmdResult
}

func (s sshdRefuses) Run(ctx context.Context, cmd core.Cmd) (core.CmdResult, error) {
	if res, err := s.programs.Run(ctx, cmd); err == nil {
		return res, nil
	}
	return s.refusal, nil
}

// Everybody who reads the host reads the report, and sshd quotes its files.
func TestSshdsWordsStayInTheLog(t *testing.T) {
	h, env := sshHost(t)
	h.root("/etc/ssh/sshd_config", "Match Group sftp\n")
	refusal := core.CmdResult{ExitCode: 255, Stderr: []byte("/etc/ssh/sshd_config: line 125: Bad configuration option: hunter2\r\n")}
	for name, answers := range map[string]programs{"for its files": {}, "for an account": {platform.SshdPath + " -T": {Stdout: []byte(sshdPrints)}}} {
		for _, part := range []string{PartSSH, PartKeys} {
			var log bytes.Buffer
			env.Log, env.Exec = slog.New(slog.NewTextHandler(&log, nil)), sshdRefuses{answers, refusal}
			f, _ := h.read(part, env, Input{})
			raw, err := json.Marshal(f)
			if err != nil || strings.Contains(string(raw), "hunter2") || !strings.Contains(string(raw), "Refused by sshd") {
				t.Errorf("sshd refuses %s, %s: %s, %v; want the refusal without sshd's words", name, part, raw, err)
			}
			if !strings.Contains(log.String(), "hunter2") {
				t.Errorf("sshd refuses %s, %s: its words are not in the log: %s", name, part, &log)
			}
		}
	}
}

func TestSSHRefusesOrIsMissing(t *testing.T) {
	h, env := sshHost(t)
	refusal := core.CmdResult{ExitCode: 255, Stderr: []byte("Missing privilege separation directory: /run/sshd\r\n")}
	env.Exec = programs{platform.SshdPath + " -T": refusal}
	f, got := h.read(PartSSH, env, Input{})
	if want := "sshd cannot read its settings: /run/sshd is missing, as while SSH is stopped; start SSH and try again"; f.SSH.Refused != want || !f.SSH.Installed || len(f.SSH.Passwords) != 0 || !slices.Equal(f.SSH.Ports, []int{22}) || len(got.missed) != 0 {
		t.Errorf("%+v, missed %q; want %q", f.SSH, got.missed, want)
	}
	if keys, got := h.read(PartKeys, env, Input{}); len(keys.Keys.Unread) != 0 || len(got.missed) != 1 {
		t.Errorf("keys: %+v, missed %q; want that nobody knows where sshd looks", keys.Keys, got.missed)
	}
	delete(h.nodes, platform.SshdPath)
	f, _ = h.read(PartSSH, env, Input{})
	if !reflect.DeepEqual(f.SSH, &SSH{Ports: []int{}, Settings: map[string][]string{}, Passwords: []Password{}, HostKeys: []HostKey{}}) {
		t.Errorf("without a server: %+v", f.SSH)
	}
	// A late answer is no refusal.
	h, env = sshHost(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := h.deps().readSSH(ctx, env, Input{}); !errors.Is(err, context.Canceled) {
		t.Errorf("%v, want the end of the context", err)
	}
}

// The ports are those that SSH listens on, and differs says why the running
// sshd may have other settings than those that it prints.
func TestTheDaemonDiffers(t *testing.T) {
	socket := func(h *fakeHost, ports ...string) {
		h.sockets = nil
		for _, port := range ports {
			h.listen(netstat.ProtoTCP, "[::]:"+port, 0, 1)
		}
	}
	const (
		options = "sshd is started with options of its own"
		port    = "sshd listens on port 2222, which its files do not name"
		unit    = "ssh.socket listens on other ports than sshd's files name"
	)
	active := units{active: map[string]string{SSHSocket: "active"}}
	for _, c := range []struct {
		what    string
		change  func(h *fakeHost, env *core.Env)
		ports   []int
		differs string
	}{
		{"as shipped", func(*fakeHost, *core.Env) {}, []int{22}, ""},
		{"options", func(h *fakeHost, _ *core.Env) {
			h.root("/etc/default/ssh", "SSHD_OPTS=\"-p 2222 -o PermitRootLogin=yes\"\n")
		}, []int{22}, options},
		{"quotes around nothing", func(h *fakeHost, _ *core.Env) { h.root("/etc/default/ssh", "SSHD_OPTS=\"\"\n") }, []int{22}, ""},
		{"no such file", func(h *fakeHost, _ *core.Env) { delete(h.nodes, "/etc/default/ssh") }, []int{22}, ""},
		{"another port", func(h *fakeHost, _ *core.Env) { h.listen(netstat.ProtoTCP, "0.0.0.0:2222", 0, daemonPID) }, []int{22, 2222}, port},
		{"a port that a client had forwarded", func(h *fakeHost, _ *core.Env) {
			h.connect("192.0.2.10:22", sessionPID)
			h.listen(netstat.ProtoTCP, "127.0.0.1:2222", 1000, sessionPID)
		}, []int{22}, ""},
		{"a port that a client signed in as root had forwarded", func(h *fakeHost, _ *core.Env) {
			h.listen(netstat.ProtoTCP, "127.0.0.1:2222", 0, sessionPID)
			h.connect("192.0.2.10:22", sessionPID)
		}, []int{22}, ""},
		{"such a session, and SSH stopped", func(h *fakeHost, _ *core.Env) {
			h.sockets = nil
			h.listen(netstat.ProtoTCP, "127.0.0.1:2222", 0, sessionPID)
			h.connect("192.0.2.10:22", sessionPID)
		}, []int{}, ""},
		{"a connection that sshd has just taken", func(h *fakeHost, _ *core.Env) { h.connect("192.0.2.10:22", daemonPID) }, []int{22}, ""},
		{"an sshd that an ordinary user started", func(h *fakeHost, _ *core.Env) {
			h.procs[5] = process{comm: "sshd", program: platform.SshdPath}
			h.listen(netstat.ProtoTCP, "0.0.0.0:2222", 1000, 5)
		}, []int{22}, ""},
		{"a second SSH server", func(h *fakeHost, _ *core.Env) {
			h.procs[5] = process{comm: "sshd", program: platform.SshdPath}
			h.listen(netstat.ProtoTCP, "0.0.0.0:2222", 0, 5)
		}, []int{22, 2222}, port},
		{"a port of an address", func(h *fakeHost, env *core.Env) {
			asSshd(env, strings.ReplaceAll(sshdPrints, "listenaddress [::]:22", "listenaddress [2001:db8::1]:2222 rdomain blue"), 22, nil)
			h.listen(netstat.ProtoTCP, "[2001:db8::1]:2222", 0, daemonPID)
		}, []int{22, 2222}, ""},
		{"another program", func(h *fakeHost, _ *core.Env) {
			h.procs[5] = process{comm: "sshd", program: "/opt/dropbear"}
			h.listen(netstat.ProtoTCP, "0.0.0.0:2222", 0, 5)
		}, []int{22}, ""},
		{"UDP", func(h *fakeHost, _ *core.Env) { h.listen(netstat.ProtoUDP, "0.0.0.0:2222", 0, daemonPID) }, []int{22}, ""},
		{"SSH stopped", func(h *fakeHost, _ *core.Env) { h.sockets = nil }, []int{}, ""},
		{"systemd waits for the first connection", func(h *fakeHost, env *core.Env) { socket(h, "22", "111"); env.Units = active }, []int{22}, ""},
		{"systemd waits at a port of its own", func(h *fakeHost, env *core.Env) {
			socket(h, "2222", "111")
			env.Units = active
			h.root("/usr/lib/systemd/system/ssh.socket", "[Socket]\nListenStream=0.0.0.0:22\nListenStream=[::]:22\nAccept=no\n")
			h.root("/run/systemd/generator/ssh.socket.d/addresses.conf", "[Socket]\nListenStream=\nListenStream=22\n")
			h.root("/etc/systemd/system/ssh.socket.d/listen.conf", "[Socket]\nListenStream=\nListenStream=2222\n[Install]\nListenStream=111\n")
		}, []int{2222}, unit},
		{"sshd took over a port of the socket", func(h *fakeHost, env *core.Env) {
			h.sockets = nil
			h.listen(netstat.ProtoTCP, "[::]:2222", 0, 1, daemonPID)
			env.Units = active
		}, []int{2222}, port},
		{"systemd holds another port, and the socket is off", func(h *fakeHost, _ *core.Env) {
			socket(h, "2222")
			h.root("/usr/lib/systemd/system/ssh.socket", "[Socket]\nListenStream=2222\n")
		}, []int{}, ""},
	} {
		h, env := sshHost(t)
		asSshd(&env, sshdPrints, 22, nil)
		c.change(h, &env)
		out := SSH{Ports: []int{}}
		k, err := h.deps().disk()
		if err != nil {
			t.Fatal(err)
		}
		settings, err := h.deps().sshdSettings(t.Context(), env, k)
		if err != nil {
			t.Fatal(err)
		}
		if err := h.deps().listening(t.Context(), env, k, settings, &out); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(out.Ports, c.ports) || out.Differs != c.differs {
			t.Errorf("%s: ports %v, differs %q; want %v, %q", c.what, out.Ports, out.Differs, c.ports, c.differs)
		}
	}
	// sshd is asked about the port it listens on, not about that of its files.
	h, env := sshHost(t)
	h.sockets = nil
	h.listen(netstat.ProtoTCP, "0.0.0.0:2222", 0, daemonPID)
	asSshd(&env, sshdPrints, 2222, nil)
	if f, got := h.read(PartSSH, env, Input{}); len(f.SSH.Passwords) != 1 || len(got.missed) != 0 {
		t.Errorf("sshd at port 2222: %+v, missed %q", f.SSH, got.missed)
	}
}

// Nothing but its own type and size hangs on the public half of a host key.
func TestHostKeysWithoutPublicHalf(t *testing.T) {
	h, env := sshHost(t)
	asSshd(&env, sshdPrints, 22, nil)
	delete(h.nodes, "/etc/ssh/ssh_host_rsa_key.pub")
	h.root("/etc/ssh/ssh_host_ed25519_key.pub", "no key\n")
	f, got := h.read(PartSSH, env, Input{})
	want := []HostKey{{File: "/etc/ssh/ssh_host_rsa_key"}, {File: "/etc/ssh/ssh_host_ed25519_key"}}
	if !slices.Equal(f.SSH.HostKeys, want) || len(f.SSH.Settings["hostkey"]) != 2 {
		t.Errorf("host keys %+v of %q, want %+v", f.SSH.HostKeys, f.SSH.Settings["hostkey"], want)
	}
	if len(got.missed) != 0 || len(f.SSH.Passwords) != 1 {
		t.Errorf("missed %q, passwords %+v; want the rest of the part whole", got.missed, f.SSH.Passwords)
	}
}

func TestLocalAddress(t *testing.T) {
	h := newHost(t)
	at := func(want string) {
		t.Helper()
		if got, err := h.deps().localAddress(); err != nil || got.String() != want {
			t.Errorf("the address %s, %v; want %s", got, err, want)
		}
	}
	at("127.0.0.1")
	h.ifaces = []netstat.Interface{{Name: "eth0", Addrs: []netip.Prefix{netip.MustParsePrefix("fe80::1/64"), netip.MustParsePrefix("2001:db8::5/64")}},
		{Name: "eth1", Addrs: []netip.Prefix{netip.MustParsePrefix("192.0.2.10/24")}}}
	h.routes = []netstat.Route{route("::/0", "unicast", "eth0")}
	at("2001:db8::5")
	h.routes = append(h.routes, route("0.0.0.0/0", "unicast", "eth1"))
	at("192.0.2.10")
}

func TestKeys(t *testing.T) {
	h, env := sshHost(t)
	asSshd(&env, sshdPrints, 22, nil)
	h.mounts += "40 30 0:40 / /home/nas rw,relatime - nfs4 nas:/ rw\n"
	weak, strong := rsaPublic(t, 1024), rsaPublic(t, 2048)
	person := func(name, home string) users.AccountFact {
		return users.AccountFact{Name: name, UID: 1000 + len(h.accounts), Home: home, Login: true, Groups: []string{}}
	}
	h.accounts = append(h.accounts, person("anna", "/home/anna"), person("remote", "/home/nas/remote"), person("linked", "/home/linked"),
		person("homeless", "/home/gone"), person("two", "/home/two"), person("moved", "/home/moved"))
	h.link("/home/moved", "/home/nas/moved")
	h.keys["deploy"] = "# a comment\n" + ed25519Public + "command=\"/bin/x\",no-pty " + weak + "\nnot a key\n" + dsaPublic + strong
	h.keys["www-data"] = weak
	h.keys["two"] = weak
	h.refused["linked"] = errors.New("platform: /home/linked/.ssh is a symbolic link")
	h.refused["homeless"] = fmt.Errorf("platform: open the home /home/gone: %w", unix.ENOENT)
	h.refused["remote"], h.refused["moved"] = errors.New("the drive was touched"), errors.New("the drive was touched")
	h.file("/home/two/.ssh/authorized_keys2", 1007, 1007, 0o600, "")
	f, got := h.read(PartKeys, env, Input{})
	fingerprint := func(line string) string {
		key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		return ssh.FingerprintSHA256(key)
	}
	want := &Keys{
		Keys: []Key{{"deploy", "ssh-rsa", fingerprint(weak), 1024}, {"deploy", "ssh-dss", fingerprint(dsaPublic), 1024},
			{"deploy", "ssh-rsa", fingerprint(strong), 2048}, {"two", "ssh-rsa", fingerprint(weak), 1024}},
		Unread: []Unread{{"remote", "/home/nas (nfs4) may not answer"}, {"linked", "/home/linked/.ssh is a symbolic link"},
			{"two", "it has a second file, .ssh/authorized_keys2"}, {"moved", "/home/nas (nfs4) may not answer"}},
	}
	if !reflect.DeepEqual(f.Keys, want) || len(got.missed) != 0 {
		t.Errorf("%+v, missed %q\nwant %+v", f.Keys, got.missed, want)
	}
	for setting, unread := range map[string]int{
		".ssh/authorized_keys": 3, "%h/.ssh/authorized_keys %h/.ssh/authorized_keys2": 4, "none": 0, "/etc/ssh/keys/%u": 8, ".ssh/authorized_keys /etc/ssh/keys/%u": 8,
	} {
		asSshd(&env, strings.Replace(sshdPrints, ".ssh/authorized_keys .ssh/authorized_keys2", setting, 1), 22, nil)
		f, _ := h.read(PartKeys, env, Input{})
		read := unread > 0 && unread < 8
		if len(f.Keys.Unread) != unread || read != (len(f.Keys.Keys) == 4) {
			t.Errorf("authorizedkeysfile %s: %d keys, unread %+v, want %d unread", setting, len(f.Keys.Keys), f.Keys.Unread, unread)
		}
	}
}

// A Match block can send sshd elsewhere for the keys of some accounts, so it is
// asked about each account where its files may hold one.
func TestKeysOfMatchBlocks(t *testing.T) {
	const debian = "# a comment\nInclude /etc/ssh/sshd_config.d/*.conf\nX11Forwarding yes\n#Match User anoncvs\n#\tAuthorizedKeysFile none\n"
	weak := rsaPublic(t, 1024)
	for _, c := range []struct {
		what  string
		files map[string]string // of /etc/ssh
		asked bool
	}{
		{"as shipped", map[string]string{"sshd_config": debian, "sshd_config.d/50-cloud-init.conf": "PasswordAuthentication no\n"}, false},
		{"no files", nil, false},
		{"a block", map[string]string{"sshd_config": debian + "Match User deploy\n"}, true},
		{"a block in small letters in another file", map[string]string{"sshd_config": debian, "sshd_config.d/10.conf": "\n \tmatch\tgroup sftp\n"}, true},
		{"a file that may hold one", map[string]string{"sshd_config": debian + "Include /etc/ssh/more\n"}, true},
		{"a file that is too large", map[string]string{"sshd_config": strings.Repeat("#\n", maxSmall)}, true},
	} {
		h, env := sshHost(t)
		h.accounts = append(h.accounts, users.AccountFact{Name: "anna", UID: 1001, Home: "/home/anna", Login: true, Groups: []string{}})
		for _, name := range []string{"root", "deploy", "anna"} {
			h.keys[name] = weak
		}
		for name, text := range c.files {
			h.root("/etc/ssh/"+name, text)
		}
		asSshd(&env, sshdPrints, 22, map[string]string{"deploy": "authorizedkeysfile /etc/ssh/keys/%u\n"})
		f, got := h.read(PartKeys, env, Input{})
		keys, unread := 3, []Unread{}
		if c.asked {
			keys, unread = 2, []Unread{{"deploy", "sshd reads keys from /etc/ssh/keys/%u"}}
		}
		if len(f.Keys.Keys) != keys || !slices.Equal(f.Keys.Unread, unread) || len(got.missed) != 0 {
			t.Errorf("%s: %d keys, unread %+v, missed %q; want %d and %+v", c.what, len(f.Keys.Keys), f.Keys.Unread, got.missed, keys, unread)
		}
	}
}

// An account that sshd was not asked about, or that it gives no answer for, is
// one whose keys are not known, and the others count.
func TestKeysWithoutAnAnswer(t *testing.T) {
	h, env := sshHost(t)
	h.root("/etc/ssh/sshd_config", "Match Group sftp\n")
	asSshd(&env, sshdPrints, 22, nil)
	h.keys["root"] = rsaPublic(t, 1024)
	h.accounts = append(h.accounts, users.AccountFact{Name: "with,comma", UID: 1001, Login: true}, users.AccountFact{Name: "new", UID: 1002, Login: true})
	for i := range MaxPasswords {
		h.accounts = append(h.accounts, users.AccountFact{Name: "deploy", UID: 2000 + i, Home: "/home/deploy", Login: true})
	}
	f, _ := h.read(PartKeys, env, Input{})
	// root, deploy and new take three of the questions.
	want := []Unread{{"with,comma", "sshd cannot be asked about this name"}, {"new", "Refused by sshd"}}
	for range 3 {
		want = append(want, Unread{"deploy", "sshd is asked about 32 accounts at most"})
	}
	if len(f.Keys.Keys) != 1 || !slices.Equal(f.Keys.Unread, want) {
		t.Errorf("%d keys, unread %+v; want root's key and %+v", len(f.Keys.Keys), f.Keys.Unread, want)
	}
	// The time can end with the first question or with the one about an account.
	for _, args := range []int{1, 3} {
		ctx, cancel := context.WithCancel(context.Background())
		env.Exec = lateAt{env.Exec.(programs), args, cancel}
		if _, err := h.deps().readKeys(ctx, env, Input{}); !errors.Is(err, context.Canceled) {
			t.Errorf("%v, want the end of the context", err)
		}
		env.Exec = env.Exec.(lateAt).programs
	}
}

// lateAt ends the time when a program with so many arguments runs.
type lateAt struct {
	programs
	args int
	end  func()
}

func (l lateAt) Run(ctx context.Context, cmd core.Cmd) (core.CmdResult, error) {
	if len(cmd.Args) == l.args {
		l.end()
	}
	return l.programs.Run(ctx, cmd)
}

func TestKeysAreCut(t *testing.T) {
	h, env := sshHost(t)
	asSshd(&env, sshdPrints, 22, nil)
	h.keys["deploy"] = strings.Repeat(rsaPublic(t, 1024), MaxKeys+1)
	if f, got := h.read(PartKeys, env, Input{}); len(f.Keys.Keys) != MaxKeys || !got.cut {
		t.Errorf("%d keys, cut %t", len(f.Keys.Keys), got.cut)
	}
	h.keys = map[string]string{}
	h.accounts = slices.Repeat(h.accounts[2:3], MaxAccounts+1)
	if _, got := h.read(PartKeys, env, Input{}); !got.cut {
		t.Error("the keys of more accounts than are read are not cut")
	}
}
