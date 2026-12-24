package facts

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"path"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/crypto/ssh"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
	"github.com/darkraise/darkpanel/internal/modules/users"
	"github.com/darkraise/darkpanel/internal/platform"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
	"github.com/darkraise/darkpanel/internal/platform/sshdconf"
)

// sshKeywords are the settings of sshd that leave the host. Others may hold
// free text.
func sshKeywords() []string {
	return []string{"port", "permitrootlogin", "passwordauthentication", "kbdinteractiveauthentication", "pubkeyauthentication", "usepam",
		"authenticationmethods", "authorizedkeysfile", "permitemptypasswords", "hostbasedauthentication", "ignorerhosts", "strictmodes",
		"gatewayports", "permittunnel", "permituserenvironment", "loglevel", "logingracetime", "maxauthtries", "x11forwarding",
		"persourcepenalties", "requiredrsasize", "kexalgorithms", "ciphers", "macs", "hostkeyalgorithms", "pubkeyacceptedalgorithms"}
}

var errNoSSHD = errors.New("no SSH server is installed")

// sshdSettings asks sshd for the settings that hold for every connection.
func (d *deps) sshdSettings(ctx context.Context, env core.Env, k *disk) (sshdconf.Settings, error) {
	switch _, _, err := k.follow(platform.SshdPath, nobody); {
	case errors.Is(err, fs.ErrNotExist):
		return nil, errNoSSHD
	case err != nil:
		return nil, err
	}
	s, _, err := sshdconf.Read(ctx, env.Exec, nil)
	if err == nil {
		return s, nil
	}
	// Without a connection sshd refuses files with a Match block for a local
	// port. This one fits no block that is for some connections only.
	strange := platform.SshdConn{User: "nobody", Client: sshdconf.Internet, Local: netip.AddrFrom4([4]byte{127, 0, 0, 1}), Port: 1}
	if s, _, serr := sshdconf.Read(ctx, env.Exec, &strange); serr == nil {
		return s, nil
	}
	return nil, refused(env, err)
}

// refused is why sshd did not print its settings, for a report that others than
// admins read too. sshd's own words can quote its files and go to the agent's
// log alone.
func refused(env core.Env, err error) error {
	env.Log.Warn("baseline: sshd did not print its settings", "error", err)
	return sshdconf.Refusal(err)
}

func (d *deps) readSSH(ctx context.Context, env core.Env, _ Input) (reading, error) {
	k, err := d.disk()
	if err != nil {
		return reading{}, err
	}
	out := &SSH{Ports: []int{}, Settings: map[string][]string{}, Passwords: []Password{}, HostKeys: []HostKey{}}
	got := reading{set: func(f *Facts) { f.SSH = out }}
	settings, err := d.sshdSettings(ctx, env, k)
	switch {
	case errors.Is(err, errNoSSHD):
		return k.with(got), nil
	case ctx.Err() != nil:
		return reading{}, ctx.Err()
	case err != nil:
		out.Refused = reason(err)
	}
	out.Installed = true
	for _, keyword := range sshKeywords() {
		if values, ok := settings[keyword]; ok {
			out.Settings[keyword] = values
		}
	}
	if err := d.listening(ctx, env, k, settings, out); err != nil {
		return reading{}, err
	}
	if out.Refused != "" {
		return k.with(got), nil
	}
	k.hostKeys(settings, out)
	err = d.passwords(ctx, env, settings, out, &got)
	return k.with(got), err
}

// listening finds the ports of SSH, and whether the running sshd may go by
// other settings than its files hold.
func (d *deps) listening(ctx context.Context, env core.Env, k *disk, settings sshdconf.Settings, out *SSH) error {
	options, err := k.read("/etc/default/ssh", maxSmall)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if strings.TrimSpace(assignments(options)["SSHD_OPTS"]) != "" {
		out.Differs = "sshd is started with options of its own"
	}
	differs := func(why string) {
		if out.Differs == "" && settings != nil {
			out.Differs = why
		}
	}
	sockets, err := d.sockets()
	if err != nil {
		return err
	}
	systemd, sshd := d.waiting(sockets)
	out.Ports = append(out.Ports, sshd...)
	named := namedPorts(settings)
	if len(out.Ports) > 0 {
		if i := slices.IndexFunc(out.Ports, func(port int) bool { return !slices.Contains(named, port) }); i >= 0 {
			differs(fmt.Sprintf("sshd listens on port %d, which its files do not name", out.Ports[i]))
		}
		return nil
	}
	// No sshd runs until systemd hands it the first connection.
	held := func(ports []int) []int {
		return slices.DeleteFunc(slices.Clone(ports), func(port int) bool { return !slices.Contains(systemd, port) })
	}
	if ports := held(named); len(ports) > 0 {
		out.Ports = ports
		return nil
	}
	if env.Units == nil {
		return nil
	}
	state, err := env.Units.State(ctx, SSHSocket)
	if err != nil || state.ActiveState != "active" {
		return err
	}
	socket, err := k.unit(SSHSocket)
	if err != nil {
		return err
	}
	out.Ports = append(out.Ports, held(streamPorts(socket))...)
	differs("ssh.socket listens on other ports than sshd's files name")
	return nil
}

// waiting finds the TCP ports at which systemd and at which the host's sshd
// wait for connections. An ordinary user can start sshd too, but root's
// sockets are not theirs.
func (d *deps) waiting(sockets []netstat.Socket) (systemd, sshd []int) {
	byPID := map[int][]int{}
	for _, s := range sockets {
		if s.Proto != netstat.ProtoTCP || !s.Listening() {
			continue
		}
		port := int(s.Local.Port())
		for _, p := range s.Processes {
			if p.PID == 1 {
				systemd = append(systemd, port)
			} else if s.UID == 0 && d.process(p.PID).program == platform.SshdPath {
				byPID[p.PID] = append(byPID[p.PID], port)
			}
		}
	}
	// An sshd that serves a client holds the connection to a port at which it
	// does not wait itself. Those at which it does are ports that the client
	// had forwarded.
	for _, s := range sockets {
		for _, p := range s.Processes {
			if s.Proto == netstat.ProtoTCP && !slices.Contains(byPID[p.PID], int(s.Local.Port())) {
				delete(byPID, p.PID)
			}
		}
	}
	for _, ports := range byPID {
		sshd = append(sshd, ports...)
	}
	slices.Sort(sshd)
	return systemd, slices.Compact(sshd)
}

// namedPorts are the ports that sshd's files give it. sshd prints every
// address with its port, also one that has it from a line Port.
func namedPorts(settings sshdconf.Settings) []int {
	var out []int
	for _, value := range settings["listenaddress"] {
		address, _, _ := strings.Cut(value, " ") // a routing domain can follow
		port := address[strings.LastIndexByte(address, ':')+1:]
		if n, err := strconv.ParseUint(port, 10, 16); err == nil && n > 0 && !slices.Contains(out, int(n)) {
			out = append(out, int(n))
		}
	}
	return out
}

// hostKeys reads the public halves of sshd's host keys, never a private one.
// sshd passes over a key whose file does not exist.
func (k *disk) hostKeys(settings sshdconf.Settings, out *SSH) {
	for _, file := range settings["hostkey"] {
		if _, _, err := k.follow(file, nobody); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		out.Settings["hostkey"] = append(out.Settings["hostkey"], file)
		h := HostKey{File: file}
		if public, err := k.read(file+".pub", maxSmall); err == nil {
			if key, _, _, _, err := ssh.ParseAuthorizedKey(public); err == nil {
				h.Type, h.Bits = key.Type(), users.KeyBits(key)
			}
		}
		out.HostKeys = append(out.HostKeys, h)
	}
}

// passwords asks sshd about each account that a password may open, for a
// client on the internet.
func (d *deps) passwords(ctx context.Context, env core.Env, settings sshdconf.Settings, out *SSH, got *reading) error {
	accounts, _, err := d.accounts(env.Clock.Now())
	if err != nil {
		got.missed = append(got.missed, "the accounts: "+reason(err))
		return nil
	}
	conn, err := d.connection(slices.Concat(out.Ports, namedPorts(settings)))
	if err != nil {
		return err
	}
	asked := 0
	for _, a := range accounts {
		// Without PAM sshd looks into /etc/shadow for every account, which may
		// then have another password.
		if locked := a.Expired || a.Password == users.PasswordLocked; !a.Login || locked && settings.First("usepam") == "yes" {
			continue
		}
		if !platform.SshdUserPattern.MatchString(a.Name) {
			got.missed = append(got.missed, fmt.Sprintf("sshd cannot be asked about the account %q", a.Name))
			continue
		}
		if asked == MaxPasswords {
			got.cut = true
			return nil
		}
		asked++
		conn.User = a.Name
		theirs, _, err := sshdconf.Read(ctx, env.Exec, &conn)
		if err != nil {
			got.missed = append(got.missed, "sshd does not say who gets in: "+reason(refused(env, err)))
			return ctx.Err()
		}
		if ways := users.SSHPassword(theirs, a); len(ways) > 0 {
			out.Passwords = append(out.Passwords, Password{Account: a.Name, Ways: ways, Match: len(users.SSHPassword(settings, a)) == 0})
		}
	}
	return nil
}

// connection is the one that sshd is asked about: a client on the internet
// comes to the first of ports.
func (d *deps) connection(ports []int) (platform.SshdConn, error) {
	local, err := d.localAddress()
	conn := platform.SshdConn{Client: sshdconf.Internet, Local: local, Port: 22}
	if len(ports) > 0 {
		conn.Port = uint16(ports[0]) //nolint:gosec // G115: read as 16 bits
	}
	return conn, err
}

// localAddress is where a client on the internet finds the host: the first
// address of an interface with a default route.
func (d *deps) localAddress() (netip.Addr, error) {
	interfaces, err := d.interfaces()
	if err != nil {
		return netip.Addr{}, err
	}
	for _, family := range []netstat.Family{netstat.IPv4, netstat.IPv6} {
		outside, err := d.outside(family)
		if err != nil {
			return netip.Addr{}, err
		}
		for _, i := range interfaces {
			if !slices.Contains(outside, i.Name) {
				continue
			}
			for _, p := range i.Addrs {
				if a := p.Addr(); a.Is4() == (family == netstat.IPv4) && !a.IsLinkLocalUnicast() {
					return a, nil
				}
			}
		}
	}
	return netip.AddrFrom4([4]byte{127, 0, 0, 1}), nil
}

// The files with an account's keys where sshd looks by default.
const (
	firstKeys  = ".ssh/authorized_keys"
	secondKeys = ".ssh/authorized_keys2"
)

// keyFiles is where sshd looks for the keys of an account.
type keyFiles struct {
	first, second bool // firstKeys and secondKeys of its home
	elsewhere     []string
}

func keyFilesOf(settings sshdconf.Settings) keyFiles {
	var out keyFiles
	for _, file := range strings.Fields(settings.First("authorizedkeysfile")) {
		switch strings.TrimPrefix(file, "%h/") {
		case firstKeys:
			out.first = true
		case secondKeys:
			out.second = true
		case "none":
		default:
			out.elsewhere = append(out.elsewhere, file)
		}
	}
	return out
}

// sshdDir is the folder whose files Debian and Ubuntu have sshd's own include.
const sshdDir = "/etc/ssh/sshd_config.d"

var sshdBlock = lazyregexp.New(`(?im)^[ \t"]*(match|include)[ \t"=]`)

// mayMatch reports whether a file of sshd's holds a Match block, or includes
// another file that may hold one.
func mayMatch(text []byte) bool {
	return sshdBlock.MatchString(strings.ReplaceAll(string(text), "Include "+sshdDir+"/*.conf", ""))
}

// blocks reports whether sshd's files may hold a Match block, which gives some
// accounts settings of their own.
func (k *disk) blocks() bool {
	files := []string{"/etc/ssh/sshd_config"}
	_, names, err := k.list(sshdDir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return true
	}
	for _, name := range names {
		files = append(files, path.Join(sshdDir, name))
	}
	return slices.ContainsFunc(files, func(file string) bool {
		text, err := k.read(file, maxSmall)
		return err != nil && !errors.Is(err, fs.ErrNotExist) || mayMatch(text)
	})
}

// readKeys reads the keys that sign in to the accounts with a login shell.
func (d *deps) readKeys(ctx context.Context, env core.Env, _ Input) (reading, error) {
	k, err := d.disk()
	if err != nil {
		return reading{}, err
	}
	accounts, _, err := d.accounts(env.Clock.Now())
	if err != nil {
		return reading{}, err
	}
	out := &Keys{Keys: []Key{}, Unread: []Unread{}}
	got := reading{set: func(f *Facts) { f.Keys = out }, missed: slices.Clone(k.unknown)}
	everybody := keyFiles{first: true, second: true}
	settings, err := d.sshdSettings(ctx, env, k)
	switch {
	case ctx.Err() != nil:
		return reading{}, ctx.Err()
	case errors.Is(err, errNoSSHD):
	case err != nil:
		got.missed = append(got.missed, "where sshd looks for keys: "+reason(err))
	default:
		everybody = keyFilesOf(settings)
	}
	each := err == nil && k.blocks() // sshd has to be asked about each account
	var conn platform.SshdConn
	if each {
		if conn, err = d.connection(namedPorts(settings)); err != nil {
			return reading{}, err
		}
	}
	accounts = slices.DeleteFunc(accounts, func(a users.AccountFact) bool { return !a.Login })
	if len(accounts) > MaxAccounts {
		accounts, got.cut = accounts[:MaxAccounts], true
	}
	asked := 0
	for _, a := range accounts {
		unread := func(why string) { out.Unread = append(out.Unread, Unread{Account: a.Name, Reason: why}) }
		where := everybody
		if each {
			if !platform.SshdUserPattern.MatchString(a.Name) {
				unread("sshd cannot be asked about this name")
				continue
			}
			if asked == MaxPasswords {
				unread(fmt.Sprintf("sshd is asked about %d accounts at most", MaxPasswords))
				continue
			}
			asked++
			conn.User = a.Name
			theirs, _, err := sshdconf.Read(ctx, env.Exec, &conn)
			if ctx.Err() != nil {
				return reading{}, ctx.Err()
			}
			if err != nil {
				unread(reason(refused(env, err)))
				continue
			}
			where = keyFilesOf(theirs)
		}
		if len(where.elsewhere) > 0 {
			unread("sshd reads keys from " + strings.Join(where.elsewhere, " "))
			continue
		}
		if !where.first && !where.second {
			continue
		}
		if _, _, err := k.follow(a.Home+"/"+firstKeys, nobody); errors.Is(err, errAway) {
			unread(reason(err))
			continue
		}
		if where.first {
			text, err := d.keys(ctx, a.Name)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				unread(reason(err))
				continue
			}
			for line := range bytes.Lines(text) {
				key, _, _, _, err := ssh.ParseAuthorizedKey(line)
				if err != nil || key.Type() != "ssh-rsa" && key.Type() != "ssh-dss" {
					continue
				}
				if len(out.Keys) == MaxKeys {
					got.cut = true
					return got, nil
				}
				out.Keys = append(out.Keys, Key{Account: a.Name, Type: key.Type(), Fingerprint: ssh.FingerprintSHA256(key), Bits: users.KeyBits(key)})
			}
		}
		if _, _, err := k.follow(a.Home+"/"+secondKeys, nobody); where.second && err == nil {
			unread("it has a second file, " + secondKeys)
		}
	}
	return got, nil
}
