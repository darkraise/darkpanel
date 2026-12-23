package facts

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/users"
)

func (d *deps) readAccounts(_ context.Context, env core.Env, _ Input) (reading, error) {
	accounts, unread, err := d.accounts(env.Clock.Now())
	if err != nil {
		return reading{}, err
	}
	got := reading{cut: len(accounts) > MaxAccounts}
	if len(unread) > 0 {
		got.missed = []string{"these lines hold no account: " + strings.Join(unread, ", ")}
	}
	out := []Account{}
	for _, a := range accounts[:min(len(accounts), MaxAccounts)] {
		out = append(out, Account{Name: a.Name, UID: a.UID, Login: a.Login, Expired: a.Expired, Password: a.Password, Scheme: a.Scheme, Groups: a.Groups})
	}
	got.set = func(f *Facts) { f.Accounts = out }
	return got, nil
}

// owners names the accounts and the groups of files.
type owners struct {
	accounts []users.AccountFact
	homes    []string // where those of the accounts with a login shell are, links followed
	group    func(gid int) string
	groups   map[int]string // the names that group gave
}

func (d *deps) owners(env core.Env) (*owners, error) {
	accounts, _, err := d.accounts(env.Clock.Now())
	if err != nil {
		return nil, err
	}
	// A home that may not answer is no gap of the part that asks, so this look
	// is not one of its own.
	k, err := d.disk()
	if err != nil {
		return nil, err
	}
	o := &owners{accounts: accounts, group: d.group, groups: map[int]string{}}
	for _, a := range accounts {
		if !a.Login || !path.IsAbs(a.Home) {
			continue
		}
		home := path.Clean(a.Home)
		if at, _, err := k.follow(home, nobody); err == nil {
			home = at
		}
		if home != "/" { // no home that could be taken from the account
			o.homes = append(o.homes, home)
		}
	}
	return o, nil
}

// groupName is the name of the group gid, "" when none has it.
func (o *owners) groupName(gid int) string {
	name, ok := o.groups[gid]
	if !ok {
		name = o.group(gid)
		o.groups[gid] = name
	}
	return name
}

// file is what a File says of the inode n at name.
func (o *owners) file(name string, n inode) File {
	f := File{Path: name, Owner: strconv.Itoa(n.uid), Members: []string{}, Mode: fmt.Sprintf("%04o", n.mode&0o7777)}
	if i := slices.IndexFunc(o.accounts, func(a users.AccountFact) bool { return a.UID == n.uid }); i >= 0 {
		f.Owner = o.accounts[i].Name
	}
	group := o.groupName(n.gid)
	f.Group = cmp.Or(group, strconv.Itoa(n.gid))
	for _, a := range o.accounts {
		if group != "" && slices.Contains(a.Groups, group) {
			f.Members = append(f.Members, a.Name)
		}
	}
	f.Home = slices.ContainsFunc(o.homes, func(home string) bool { return below(home, name) || below(name, home) })
	return f
}

// maxPaths is how many files and folders readFiles looks at.
const (
	maxPaths = 5000
	tooMany  = "there are more than 5,000 such files and folders"
)

// rootFiles are the files that root runs, or that say what root's programs
// do, and the folders whose files are such.
func rootFiles() []string {
	return []string{"/etc/crontab", "/etc/cron.d", "/etc/cron.hourly", "/etc/cron.daily", "/etc/cron.weekly", "/etc/cron.monthly",
		"/etc/profile", "/etc/profile.d", "/etc/bash.bashrc", "/etc/environment", "/etc/ld.so.preload", "/etc/sudoers", "/etc/sudoers.d",
		localUnitDir, "/usr/local/bin", "/usr/local/sbin"}
}

// readFiles looks at the files that root runs and at every folder above them,
// links followed, and returns what is not simply root's.
func (d *deps) readFiles(_ context.Context, env core.Env, _ Input) (reading, error) {
	k, err := d.disk()
	if err != nil {
		return reading{}, err
	}
	who, err := d.owners(env)
	if err != nil {
		return reading{}, err
	}
	l := looker{k: k, who: who, seen: map[[2]string]bool{}}
	for _, name := range rootFiles() {
		l.check(name, "")
		for _, file := range l.folder(name) {
			l.check(file, "")
			if name == localUnitDir && strings.HasSuffix(file, ".d") { // drop-ins of a unit
				for _, dropIn := range l.folder(file) {
					l.check(dropIn, "")
				}
			}
		}
	}
	units, err := k.localUnits()
	l.got.miss(err)
	for _, unit := range units {
		lines, err := k.unit(unit)
		l.got.miss(err)
		for _, program := range k.rootPrograms(lines) {
			l.check(program, unit)
		}
	}
	slices.SortFunc(l.files, func(a, b File) int { return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Unit, b.Unit)) })
	if len(l.files) > MaxFiles {
		l.files, l.got.cut = l.files[:MaxFiles], true
	}
	l.got.set = func(f *Facts) { f.Files = append(f.Files, l.files...) }
	return k.with(l.got), nil
}

// looker collects the files and folders that others than root may change.
type looker struct {
	k     *disk
	who   *owners
	files []File
	seen  map[[2]string]bool // the path and the unit of each file
	got   reading
}

// folder lists the paths of what is in a folder, none for a file.
func (l *looker) folder(name string) []string {
	if _, n, err := l.k.follow(name, nobody); err != nil || !n.isDir() {
		return nil
	}
	_, names, err := l.k.list(name)
	l.got.miss(err)
	for i := range names {
		names[i] = path.Join(name, names[i])
	}
	return names
}

// check looks at name, which unit starts when it is not empty, and at the
// folders that lead there. Of those behind a link and above a unit's program
// it takes the ones that let in somebody new alone: who owns a program mostly
// owns the folders around it too.
func (l *looker) check(name, unit string) {
	if len(l.k.inodes) >= maxPaths {
		if !slices.Contains(l.got.missed, tooMany) {
			l.got.missed = append(l.got.missed, tooMany)
		}
		return
	}
	type step struct {
		at string
		n  inode
	}
	var way []step
	end, _, err := l.k.follow(name, func(at string, n inode) { way = append(way, step{at, n}) })
	l.got.miss(err)
	known := map[string]bool{}
	for _, s := range slices.Backward(way) {
		if !s.n.isFile() && !s.n.isDir() {
			continue
		}
		others := l.who.changers(s.n)
		above := unit == "" && below(s.at, name)
		if !above && !slices.ContainsFunc(others, func(who string) bool { return !known[who] }) || len(others) == 0 {
			continue
		}
		for _, who := range others {
			known[who] = true
		}
		f := l.who.file(s.at, s.n)
		if f.Unit = unit; s.at == end && end != name {
			f.Path, f.Target = name, end
		}
		if l.seen[[2]string{f.Path, ""}] || l.seen[[2]string{f.Path, unit}] {
			continue
		}
		l.seen[[2]string{f.Path, unit}] = true
		l.files = append(l.files, f)
	}
}

// changers names those besides root who may change a file or folder: an
// owner, a group and everybody. The group root counts when somebody else is
// in it.
func (o *owners) changers(n inode) []string {
	var out []string
	if n.uid != 0 {
		out = append(out, "user "+strconv.Itoa(n.uid))
	}
	joined := func(a users.AccountFact) bool { return a.UID != 0 && slices.Contains(a.Groups, o.groupName(0)) }
	if n.mode&0o020 != 0 && (n.gid != 0 || slices.ContainsFunc(o.accounts, joined)) {
		out = append(out, "group "+strconv.Itoa(n.gid))
	}
	if n.mode&0o002 != 0 {
		out = append(out, "everybody")
	}
	return out
}

// readSecrets looks at who can read or change the files with password hashes,
// sudo's rules and SSH's host keys.
func (d *deps) readSecrets(ctx context.Context, env core.Env, _ Input) (reading, error) {
	k, err := d.disk()
	if err != nil {
		return reading{}, err
	}
	who, err := d.owners(env)
	if err != nil {
		return reading{}, err
	}
	l := looker{k: k, who: who}
	names := []string{"/etc/shadow", "/etc/shadow-", "/etc/gshadow", "/etc/gshadow-", "/etc/sudoers", "/etc/sudoers-rs"}
	switch settings, err := d.sshdSettings(ctx, env, k); {
	case err == nil:
		names = append(names, settings["hostkey"]...)
	case ctx.Err() != nil:
		return reading{}, ctx.Err()
	case !errors.Is(err, errNoSSHD):
		// sshd names no keys while it refuses its settings: these are its own.
		for _, file := range l.folder("/etc/ssh") {
			if strings.HasPrefix(file, "/etc/ssh/ssh_host_") && strings.HasSuffix(file, "_key") {
				names = append(names, file)
			}
		}
	}
	out := []File{}
	for _, name := range names {
		end, n, err := k.follow(name, nobody)
		if err != nil {
			l.got.miss(err)
			continue
		}
		f := who.file(end, n)
		if end != name {
			f.Path, f.Target = name, end
		}
		out = append(out, f)
	}
	l.got.set = func(f *Facts) { f.Secrets = out }
	return k.with(l.got), nil
}
