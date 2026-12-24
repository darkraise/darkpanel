package facts

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
	"github.com/darkraise/darkpanel/internal/platform"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
)

// maxSmall bounds a file of settings, in bytes.
const maxSmall = 256 << 10

func (d *deps) readOS(context.Context, core.Env, Input) (reading, error) {
	k, err := d.disk()
	if err != nil {
		return reading{}, err
	}
	release, err := k.read("/etc/os-release", maxSmall)
	if err != nil {
		return reading{}, err
	}
	v := assignments(release)
	out := &OS{ID: v["ID"], Version: v["VERSION_ID"], Codename: v["VERSION_CODENAME"]}
	switch kind, err := k.read("/run/systemd/container", maxSmall); {
	case err == nil:
		out.Container = strings.TrimSpace(string(kind))
	case !errors.Is(err, fs.ErrNotExist):
		return reading{}, err
	}
	switch _, _, err := k.follow("/var/lib/ubuntu-advantage/private/machine-token.json", nobody); {
	case err == nil:
		out.Pro = true
	case !errors.Is(err, fs.ErrNotExist):
		return reading{}, err
	}
	if out.UptimeSeconds, err = d.uptime(); err != nil {
		return reading{}, err
	}
	return k.with(reading{set: func(f *Facts) { f.OS = out }}), nil
}

// uptime is how long the kernel has run. It does not ask /proc/uptime, which
// in an LXC container is a file that a program serves and that may not answer.
func uptime() (int64, error) {
	var t unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_BOOTTIME, &t); err != nil {
		return 0, fmt.Errorf("read the time since the start: %w", err)
	}
	return t.Sec, nil
}

// assignments reads the lines NAME=value of a file such as /etc/os-release
// or one below /etc/default.
func assignments(text []byte) map[string]string {
	out := map[string]string{}
	for line := range strings.Lines(string(text)) {
		name, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok || name == "" || name[0] == '#' {
			continue
		}
		if n := len(value); n >= 2 && (value[0] == '"' || value[0] == '\'') && value[n-1] == value[0] {
			value = value[1 : n-1]
		}
		out[name] = value
	}
	return out
}

func (d *deps) readKernel(context.Context, core.Env, Input) (reading, error) {
	out := &Kernel{}
	switch on, err := d.read("/sys/module/apparmor/parameters/enabled", maxSmall); {
	case err == nil:
		out.AppArmor = strings.TrimSpace(string(on)) == "Y"
	case !errors.Is(err, fs.ErrNotExist):
		return reading{}, err
	}
	if out.AppArmor {
		profiles, err := d.read("/sys/kernel/security/apparmor/profiles", 4<<20)
		if err != nil {
			return reading{}, err
		}
		out.Profiles = strings.Count(string(profiles), "\n")
	}
	var err error
	if out.ClockSet, err = d.clockSet(); err != nil {
		return reading{}, err
	}
	return reading{set: func(f *Facts) { f.Kernel = out }}, nil
}

// clockSet asks the kernel, as timedatectl does, whether something keeps the
// clock set: without that the error it counts with grows to its most, 16
// seconds, within nine hours, and it starts there.
func clockSet() (bool, error) {
	var t unix.Timex
	if _, err := unix.Adjtimex(&t); err != nil {
		return false, fmt.Errorf("read the state of the clock: %w", err)
	}
	return t.Maxerror < 16_000_000, nil
}

var (
	sysctlKey = lazyregexp.New(`^(kernel|fs|net\.ipv4|net\.ipv6)(\.[a-z0-9_]+|\.\*)+$`)
	// sysctlSecret is a key that holds one, such as net.ipv4.tcp_fastopen_key.
	sysctlSecret = lazyregexp.New(`(key|secret)[^.]*$`)
)

func (d *deps) readSysctls(_ context.Context, _ core.Env, in Input) (reading, error) {
	k, err := d.disk()
	if err != nil {
		return reading{}, err
	}
	got := reading{}
	out := []Sysctl{}
	ask := func(key, name string) error {
		// Below /proc/sys some folders are mounted when they are touched, which
		// makes the kernel load a module.
		if at := "/proc/sys/" + key; k.mounts.of(at).kind == "proc" {
			value, err := d.read(at, maxSmall)
			switch {
			case err == nil:
				text := strings.TrimSuffix(string(value), "\n")
				out = append(out, Sysctl{Key: key, Interface: name, Value: &text})
				return nil
			case errors.Is(err, fs.ErrNotExist):
				out = append(out, Sysctl{Key: key, Interface: name})
				return nil
			}
			return err
		}
		return errors.New("it lies on a mount of its own")
	}
	for _, key := range in.Sysctls {
		if !sysctlKey.MatchString(key) || sysctlSecret.MatchString(key) {
			got.missed = append(got.missed, key+" is not a key that is read")
			continue
		}
		names := []string{""}
		if strings.Contains(key, "*") {
			family := netstat.IPv4
			if strings.HasPrefix(key, "net.ipv6.") {
				family = netstat.IPv6
			}
			outside, err := d.outside(family)
			if err != nil {
				return reading{}, err
			}
			names = append([]string{"all"}, outside...)
		}
		for _, name := range names {
			if err := ask(strings.ReplaceAll(strings.ReplaceAll(key, ".", "/"), "*", name), name); err != nil {
				got.missed = append(got.missed, key+": "+reason(err))
			}
		}
	}
	got.set = func(f *Facts) { f.Sysctls = out }
	return k.with(got), nil
}

// outside lists the interfaces that a default route leaves through.
func (d *deps) outside(family netstat.Family) ([]string, error) {
	routes, err := d.routes(family)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range routes {
		if r.Type == "unicast" && r.Dst.Bits() == 0 && r.OutIface != "" && !slices.Contains(out, r.OutIface) {
			out = append(out, r.OutIface)
		}
	}
	return out, nil
}

func (d *deps) readPackages(ctx context.Context, env core.Env, in Input) (reading, error) {
	out := []Package{}
	if len(in.Packages) > 0 {
		all, err := run(ctx, env, "/usr/bin/dpkg-query", platform.SystemDpkgQuery())
		if err != nil {
			return reading{}, err
		}
		if out, err = installedPackages(all, in.Packages); err != nil {
			return reading{}, err
		}
	}
	return reading{set: func(f *Facts) { f.Packages = out }}, nil
}

// installedPackages reads what dpkg-query prints in platform.DpkgQueryFormat,
// and keeps the installed packages with one of names. A package that is
// installed for several architectures appears once.
func installedPackages(all []byte, names []string) ([]Package, error) {
	out := []Package{}
	for line := range strings.Lines(string(all)) {
		f := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
		if len(f) < 4 {
			return nil, errors.New("dpkg-query printed a line of an unknown form")
		}
		p := Package{Name: f[0], Version: f[1]}
		asked := slices.ContainsFunc(names, func(name string) bool {
			start, open := strings.CutSuffix(name, "*")
			return p.Name == name || open && strings.HasPrefix(p.Name, start)
		})
		if asked && strings.HasSuffix(f[3], " installed") && !slices.ContainsFunc(out, func(o Package) bool { return o.Name == p.Name }) {
			out = append(out, p)
		}
	}
	return out, nil
}

// run is what a program of the host prints. What it says when it fails can quote
// a file, and goes to the agent's log alone.
func run(ctx context.Context, env core.Env, program string, args []string) ([]byte, error) {
	res, err := env.Exec.Run(ctx, core.Cmd{Path: program, Args: args})
	if err != nil {
		return nil, err
	}
	if res.ExitCode != 0 {
		env.Log.Warn("baseline: a program of the host failed", "program", program, "status", res.ExitCode, "stderr", string(res.Stderr))
		return nil, fmt.Errorf("%s ended with %d", program, res.ExitCode)
	}
	return res.Stdout, nil
}
