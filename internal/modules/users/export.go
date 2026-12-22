package users

import (
	"cmp"
	"encoding/binary"
	"net/netip"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/lazyregexp"
	"github.com/darkraise/darkpanel/internal/platform/sshdconf"
)

// What a password does for an account.
const (
	PasswordNone   = "none"   // the account opens without one
	PasswordLocked = "locked" // no password opens it
	PasswordSet    = "set"
)

// AccountFact is one account of the host, managed by the module or not. The
// hash of its password stays in this package.
type AccountFact struct {
	Name, Home string
	UID        int
	Login      bool // it has a login shell
	Expired    bool
	Password   string       // PasswordNone, PasswordLocked or PasswordSet
	Scheme     string       // how a set password is stored, "" without one
	Groups     []string     // the primary one among them
	withoutPAM *AccountFact // as sshd sees the account without PAM; nil when that is the same
}

// AccountFacts lists every account of the host by user id. unread names the
// lines of the account databases that hold no account, such as
// "/etc/passwd line 12".
func AccountFacts(now time.Time) (accounts []AccountFact, unread []string, err error) {
	return hostModule().accountFacts(now)
}

func (m module) accountFacts(now time.Time) (accounts []AccountFact, unread []string, err error) {
	h, err := m.readHost()
	if err != nil {
		return nil, nil, err
	}
	for _, name := range h.order {
		e := h.entries[name]
		// What PAM takes for "look in /etc/shadow". Without PAM sshd looks there
		// in any case.
		inShadow := slices.Contains([]string{"x", "##" + name, "*NP*"}, e.password)
		a, b := e.fact(now, inShadow), e.fact(now, true)
		if a.Password != b.Password || a.Expired != b.Expired {
			a.withoutPAM = &b
		}
		accounts = append(accounts, a)
	}
	slices.SortStableFunc(accounts, func(a, b AccountFact) int { return cmp.Compare(a.UID, b.UID) })
	return accounts, h.unread, nil
}

// fact is e with the password and the expiry of its line in /etc/shadow, when
// it has one and that counts, else with the password of /etc/passwd.
func (e *entry) fact(now time.Time, inShadow bool) AccountFact {
	a := AccountFact{Name: e.name, Home: e.home, UID: e.uid, Login: loginShell(e.shell), Groups: append([]string{}, e.groups...)}
	field := e.password
	if e.shadowed && inShadow {
		field, a.Expired = e.hash, e.locked(now)
	}
	a.Password, a.Scheme = passwordField(field)
	return a
}

// loginShell reports whether shell lets somebody work on the host. An empty
// one is /bin/sh; /bin/sync is that of Debian's account sync.
func loginShell(shell string) bool {
	return !slices.Contains([]string{"nologin", "false", "sync"}, path.Base(shell))
}

// schemes are the ways crypt(5) stores a password, by how the hash begins.
var schemes = []struct{ prefix, name string }{
	{"$y$", "yescrypt"}, {"$gy$", "gost-yescrypt"}, {"$7$", "scrypt"},
	{"$2a$", "bcrypt"}, {"$2b$", "bcrypt"}, {"$2x$", "bcrypt"}, {"$2y$", "bcrypt"},
	{"$6$", "sha512"}, {"$5$", "sha256"}, {"$1$", "md5"}, {"$md5", "md5"}, {"$3$", "nt"},
}

// desHash is a hash of crypt's oldest ways, DES, bigcrypt and BSDi's, which
// begin with the salt. Any other text without a $ in front is no hash.
var desHash = lazyregexp.New(`^([./0-9A-Za-z]{2}([./0-9A-Za-z]{11})+|_[./0-9A-Za-z]{19})$`)

// passwordField reads the password field of /etc/shadow or /etc/passwd.
func passwordField(field string) (password, scheme string) {
	if field == "" {
		return PasswordNone, ""
	}
	for _, s := range schemes {
		if strings.HasPrefix(field, s.prefix) {
			return PasswordSet, s.name
		}
	}
	switch {
	case strings.HasPrefix(field, "$"):
		return PasswordSet, "other"
	case desHash.MatchString(field):
		return PasswordSet, "des"
	}
	return PasswordLocked, ""
}

// SSHPassword says how sshd with settings s lets a in with a password alone
// from the internet: "password", "keyboard-interactive", both or neither.
// sshd takes the password of an account without a login shell too; such an
// account counts as kept out.
func SSHPassword(s sshdconf.Settings, a AccountFact) []string {
	if a.withoutPAM != nil && s.First("usepam") != "yes" {
		a = *a.withoutPAM
	}
	v := viewOf(s)
	c := candidate{name: a.Name, root: a.UID == 0, groups: a.Groups, locked: a.Expired, open: a.Password == PasswordNone,
		password: a.Password == PasswordSet || a.Password == PasswordNone && s.First("permitemptypasswords") == "yes"}
	if !a.Login || s.First("refuseconnection") == "yes" || !v.admittedFrom(c, sshdconf.Internet) {
		return nil
	}
	// The guard's own reading of the lists asks for any address, not this one.
	v.allowUsers, v.allowGroups, v.denyUsers, v.denyGroups = nil, nil, nil, nil
	// Only PAM asks for a password over keyboard-interactive.
	v.kbd = v.kbd && s.First("usepam") == "yes"
	opens := func(password, kbd bool) bool {
		w := v
		w.password, w.kbd = v.password && password, v.kbd && kbd
		ok, _ := w.ways(c)
		return ok
	}
	var ways []string
	if opens(true, false) {
		ways = append(ways, "password")
	}
	if opens(false, true) {
		ways = append(ways, "keyboard-interactive")
	}
	if ways == nil && opens(true, true) {
		return []string{"password", "keyboard-interactive"}
	}
	return ways
}

// admittedFrom applies sshd's lists as admitted does, for a client at addr:
// the host part of USER@HOST counts as sshd reads it.
func (v sshView) admittedFrom(c candidate, addr netip.Addr) bool {
	listed := func(patterns []string) bool {
		return slices.ContainsFunc(patterns, func(p string) bool {
			if i := strings.LastIndexByte(p, '@'); i >= 0 {
				return wildmatch(p[:i], c.name) && hostListed(p[i+1:], addr)
			}
			return wildmatch(p, c.name)
		})
	}
	switch {
	case listed(v.denyUsers), groupMatches(v.denyGroups, c.groups):
		return false
	case len(v.allowUsers) > 0 && !listed(v.allowUsers), len(v.allowGroups) > 0 && !groupMatches(v.allowGroups, c.groups):
		return false
	case len(v.denyGroups) > 0 && len(c.groups) == 0: // sshd wants to know a group then
		return false
	}
	return true
}

// hostListed reports whether list, addresses, networks and patterns with
// commas between them, names addr; one with a ! in front that fits addr
// rules out the rest.
func hostListed(list string, addr netip.Addr) bool {
	found := false
	for p := range strings.SplitSeq(list, ",") {
		p, not := strings.CutPrefix(p, "!")
		network, ok := ipv4Network(p)
		if !ok {
			network, _ = netip.ParsePrefix(p)
		}
		switch fits := network.Contains(addr) || wildmatch(p, addr.String()); {
		case fits && not:
			return false
		case fits:
			found = true
		}
	}
	return found
}

// ipv4Network reads an IPv4 address or network as sshd does, which leaves the
// address to the C library: one to four parts, of which the last fills what is
// left, decimal, octal after a 0 or hexadecimal after a 0x.
func ipv4Network(p string) (netip.Prefix, bool) {
	addr, size, sized := strings.Cut(p, "/")
	bits := 32
	if sized {
		var err error
		if bits, err = strconv.Atoi(size); err != nil {
			return netip.Prefix{}, false
		}
	}
	parts := strings.Split(addr, ".")
	if len(parts) > 4 {
		return netip.Prefix{}, false
	}
	var ip uint32
	for i, part := range parts {
		digits, base, room := part, 10, 8
		if i == len(parts)-1 {
			room = 8 * (5 - len(parts))
		}
		switch {
		case strings.HasPrefix(part, "0x"), strings.HasPrefix(part, "0X"):
			digits, base = part[2:], 16
		case strings.HasPrefix(part, "0"):
			base = 8
		}
		n, err := strconv.ParseUint(digits, base, room)
		if err != nil {
			return netip.Prefix{}, false
		}
		ip = ip<<room | uint32(n) //nolint:gosec // G115: ParseUint bounds n to room, at most 32
	}
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], ip)
	return netip.PrefixFrom(netip.AddrFrom4(b), bits), true
}
