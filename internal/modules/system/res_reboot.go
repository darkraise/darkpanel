package system

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/platform"
)

const (
	rebootRequired     = "/run/reboot-required"
	rebootRequiredPkgs = "/run/reboot-required.pkgs"
	procVersion        = "/proc/version"
	needrestartBin     = "/usr/sbin/needrestart"
	aptConfig          = "/usr/bin/apt-config"
	upgradeStamp       = "/var/lib/apt/periodic/upgrade-stamp" // apt's own, of a run of unattended-upgrades that succeeded
	distroAutoUpgrades = "/etc/apt/apt.conf.d/20auto-upgrades" // written when unattended-upgrades is installed or configured
)

// debianKernelVersion is the package version a Debian kernel prints in
// /proc/version: "... Debian 6.1.76-1 (2024-02-01)".
var debianKernelVersion = regexp.MustCompile(`\bDebian ([0-9]\S*)`)

// kernelImage is a versioned kernel image package (linux-image-6.8.0-48-generic,
// linux-image-unsigned-6.8.0-48-generic, linux-image-6.1.0-18-amd64), not a
// meta-package such as linux-image-generic, whose dotted version always
// compares newer than a kernel's.
var kernelImage = regexp.MustCompile(`^linux-image-(unsigned-)?[0-9]`)

// RebootState is the reboot resource.
type RebootState struct {
	Required bool         `json:"required"`
	Packages []string     `json:"packages"`
	Kernel   *KernelState `json:"kernel" jsonschema:"nullable"` // set only when the kernel check decides a reboot
	Services []string     `json:"services"`
}

// KernelState is the running kernel's package version and the newest one
// installed.
type KernelState struct {
	Running string `json:"running"`
	Newest  string `json:"newest"`
}

// AutoUpdates is the autoupdates resource.
type AutoUpdates struct {
	Installed    bool    `json:"installed"`
	Enabled      bool    `json:"enabled"`
	Timers       bool    `json:"timers" jsonschema_description:"systemd starts both of apt's daily timers, without which nothing runs."`
	IntervalDays int     `json:"intervalDays" jsonschema_description:"Days between two runs, rounded up; 0 while automatic updates are off."`
	LastRunAt    *string `json:"lastRunAt" jsonschema:"nullable" jsonschema_description:"When unattended-upgrades last ended without an error."`
	SetAt        *string `json:"setAt" jsonschema:"nullable" jsonschema_description:"When the setting was last written, by the distribution or by Darkpanel."`
}

func (m module) rebootResource() core.ResourceDef {
	return core.DefineResource(ID+".reboot", m.reboot)
}

func (m module) autoupdatesResource() core.ResourceDef {
	return core.DefineResource(ID+".autoupdates", m.autoupdates)
}

// reboot reports a pending reboot: /run/reboot-required when the host writes
// it, else a newer installed kernel than the running one.
func (m module) reboot(ctx context.Context, env core.Env) (RebootState, error) {
	out := RebootState{Packages: []string{}}
	_, err := m.d.readFile(rebootRequired)
	switch {
	case err == nil:
		out.Required = true
		pkgs, err := m.d.readFile(rebootRequiredPkgs)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return RebootState{}, fmt.Errorf("system: read %s: %w", rebootRequiredPkgs, err)
		}
		out.Packages = parseRebootPkgs(pkgs)
	case errors.Is(err, fs.ErrNotExist):
		k, err := m.kernelCheck(ctx, env)
		if err != nil {
			return RebootState{}, err
		}
		if k != nil {
			out.Required, out.Kernel = true, k
		}
	default:
		return RebootState{}, fmt.Errorf("system: read %s: %w", rebootRequired, err)
	}
	if out.Services, err = restartServices(ctx, env); err != nil {
		return RebootState{}, err
	}
	return out, nil
}

// parseRebootPkgs reads the package names of /run/reboot-required.pkgs,
// sorted and each once; [] when there are none.
func parseRebootPkgs(b []byte) []string {
	pkgs := []string{}
	for line := range strings.Lines(string(b)) {
		if p := strings.TrimSpace(line); p != "" && !slices.Contains(pkgs, p) {
			pkgs = append(pkgs, p)
		}
	}
	slices.Sort(pkgs)
	return pkgs
}

// debianRunningKernel reads the running kernel's package version from
// /proc/version; "" when it names none. The compiler's "(Debian 12.2.0-14)"
// comes first; the kernel's package version is the last "Debian <version>".
func debianRunningKernel(procVersion []byte) string {
	if mt := debianKernelVersion.FindAllSubmatch(procVersion, -1); len(mt) > 0 {
		return string(mt[len(mt)-1][1])
	}
	return ""
}

// kernelCheck compares the running kernel's package version with the newest
// installed linux-image-* version; nil when no newer one is installed or the
// running version is unknown.
func (m module) kernelCheck(ctx context.Context, env core.Env) (*KernelState, error) {
	info, err := readOSRelease(m.d.readFile)
	if err != nil {
		return nil, err
	}
	versions, err := installedVersions(ctx, env)
	if err != nil {
		return nil, err
	}
	var running string
	if info.ID == "debian" {
		b, err := m.d.readFile(procVersion)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("system: read %s: %w", procVersion, err)
		}
		running = debianRunningKernel(b)
	} else {
		release, err := m.d.kernelRelease()
		if err != nil {
			return nil, err
		}
		running = versions["linux-image-"+release]
		if running == "" {
			running = versions["linux-image-unsigned-"+release]
		}
	}
	if running == "" {
		return nil, nil
	}
	newest := running
	for name, v := range versions {
		if kernelImage.MatchString(name) && !strings.HasSuffix(name, "-dbg") && debVersionCompare(v, newest) > 0 {
			newest = v
		}
	}
	if newest == running {
		return nil, nil
	}
	return &KernelState{Running: running, Newest: newest}, nil
}

// restartServices lists the services needrestart says run outdated code; []
// when needrestart is not installed.
func restartServices(ctx context.Context, env core.Env) ([]string, error) {
	res, err := env.Exec.Run(ctx, core.Cmd{Path: needrestartBin, Args: platform.SystemNeedrestart()})
	if errors.Is(err, fs.ErrNotExist) {
		return []string{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("system: run needrestart: %w", err)
	}
	if res.ExitCode != 0 {
		return nil, fmt.Errorf("system: needrestart exited %d: %s", res.ExitCode, strings.TrimSpace(string(res.Stderr)))
	}
	return parseNeedrestart(res.Stdout), nil
}

// parseNeedrestart reads the NEEDRESTART-SVC lines of needrestart -b, sorted
// and each once; [] when there are none.
func parseNeedrestart(out []byte) []string {
	services := []string{}
	for line := range strings.Lines(string(out)) {
		if s, ok := strings.CutPrefix(strings.TrimSpace(line), "NEEDRESTART-SVC:"); ok {
			if s = strings.TrimSpace(s); s != "" {
				services = append(services, s)
			}
		}
	}
	slices.Sort(services)
	return slices.Compact(services)
}

// autoupdates reports whether unattended-upgrades is installed, whether apt
// is set to refresh its lists and run it, and what says that it does run.
func (m module) autoupdates(ctx context.Context, env core.Env) (AutoUpdates, error) {
	versions, err := installedVersions(ctx, env)
	if err != nil {
		return AutoUpdates{}, err
	}
	conf, err := aptSettings(ctx, env)
	if err != nil {
		return AutoUpdates{}, err
	}
	var out AutoUpdates
	_, out.Installed = versions["unattended-upgrades"]
	out.IntervalDays, _ = conf.upgradeInterval()
	out.Enabled = out.IntervalDays > 0
	if out.Timers, err = m.aptTimers(); err != nil {
		return AutoUpdates{}, err
	}
	if out.LastRunAt, err = newestOf(m.d.modTime, upgradeStamp); err != nil {
		return AutoUpdates{}, err
	}
	if out.SetAt, err = newestOf(m.d.changeTime, distroAutoUpgrades, autoUpgradesFile); err != nil {
		return AutoUpdates{}, err
	}
	return out, nil
}

// The settings of apt.systemd.daily that decide about automatic updates.
const (
	periodicEnable  = "APT::Periodic::Enable"
	periodicLists   = "APT::Periodic::Update-Package-Lists"
	periodicUpgrade = "APT::Periodic::Unattended-Upgrade"
)

// aptConf holds apt's settings by their name in small letters: apt takes a
// name in any case and prints that of its first mention.
type aptConf map[string]string

func (c aptConf) get(name string) string { return c[strings.ToLower(name)] }

// aptSettings are the settings apt makes of all its files.
func aptSettings(ctx context.Context, env core.Env) (aptConf, error) {
	dump, err := runOK(ctx, env, aptConfig, platform.SystemAptConfigDump())
	if err != nil {
		return nil, err
	}
	return parseAptConfigDump(dump), nil
}

// upgradeInterval is how many days lie between two automatic updates; 0 is
// never, and off is then the setting that says so.
func (c aptConf) upgradeInterval() (days int, off string) {
	if c.get(periodicEnable) == "0" {
		return 0, periodicEnable
	}
	for _, name := range []string{periodicLists, periodicUpgrade} {
		if days = periodicDays(c.get(name)); days == 0 {
			return 0, name
		}
	}
	return days, ""
}

// periodicDays is an interval of APT::Periodic in days, rounded up, as
// apt.systemd.daily reads it: a number of days, or of seconds, minutes or
// hours with their letter. 0 is never, and always each time apt's timers
// elapse, which is once a day.
func periodicDays(v string) int {
	if v == "always" {
		return 1
	}
	unit := uint64(86400)
	for letter, seconds := range map[string]uint64{"s": 1, "m": 60, "h": 3600, "d": 86400} {
		if n, ok := strings.CutSuffix(v, letter); ok {
			v, unit = n, seconds
			break
		}
	}
	n, err := strconv.ParseUint(v, 10, 32)
	if err != nil {
		return 0
	}
	return int((n*unit + 86399) / 86400) //nolint:gosec // G115: at most 2^32 days
}

// aptTimers reports whether systemd starts both of apt's timers: each is
// linked in timers.target.wants, and none is masked, which leaves an empty
// file or a link to /dev/null under its name.
func (m module) aptTimers() (bool, error) {
	for _, timer := range []string{"apt-daily.timer", "apt-daily-upgrade.timer"} {
		_, err := m.d.readFile("/etc/systemd/system/timers.target.wants/" + timer)
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("system: %w", err)
		}
		for _, dir := range []string{"/etc/systemd/system/", "/run/systemd/system/"} {
			b, err := m.d.readFile(dir + timer)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return false, fmt.Errorf("system: %w", err)
			}
			if err == nil && len(b) == 0 {
				return false, nil
			}
		}
	}
	return true, nil
}

// parseAptConfigDump reads the `Key "value";` lines of apt-config dump.
func parseAptConfigDump(dump []byte) aptConf {
	conf := aptConf{}
	for line := range strings.Lines(string(dump)) {
		key, value, ok := strings.Cut(strings.TrimSpace(line), " ")
		if ok {
			conf[strings.ToLower(key)] = strings.Trim(strings.TrimSuffix(value, ";"), `"`)
		}
	}
	return conf
}
