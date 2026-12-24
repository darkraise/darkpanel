package hostinfo

import (
	"context"
	"fmt"
	"io/fs"
	"math"
	"net"
	"os"
	"runtime"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/darkraise/darkpanel/internal/buildinfo"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/platform"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
)

// ID is the module id.
const ID = "hostinfo"

// Summary is the output of resource hostinfo.summary (v1).
type Summary struct {
	Hostname         string    `json:"hostname"`
	OS               OS        `json:"os"`
	Kernel           string    `json:"kernel"`
	Arch             string    `json:"arch"`
	UptimeSeconds    int64     `json:"uptimeSeconds"`
	BootTime         time.Time `json:"bootTime"`
	CPU              CPU       `json:"cpu"`
	Memory           Memory    `json:"memory"`
	Swap             Swap      `json:"swap"`
	Load             Load      `json:"load"`
	RootFS           RootFS    `json:"rootFs"`
	DarkpanelVersion string    `json:"darkpanelVersion"`
	// PublicAddresses is optional: an older agent leaves it out.
	PublicAddresses *[]string `json:"publicAddresses,omitempty" jsonschema:"nullable" jsonschema_description:"The host's own public addresses, at most 8, with those its default routes send from first; null when they could not be read, left out by an older agent."`
}

// OS is the distribution from /etc/os-release.
type OS struct {
	ID         string `json:"id"`
	VersionID  string `json:"versionId"`
	PrettyName string `json:"prettyName"`
}

// CPU describes the processors.
type CPU struct {
	Model        string `json:"model"`
	LogicalCount int    `json:"logicalCount"`
}

// Memory is physical memory in bytes.
type Memory struct {
	TotalBytes     uint64 `json:"totalBytes"`
	AvailableBytes uint64 `json:"availableBytes"`
}

// Swap is swap space in bytes.
type Swap struct {
	TotalBytes uint64 `json:"totalBytes"`
	FreeBytes  uint64 `json:"freeBytes"`
}

// Load is the 1, 5 and 15 minute load averages.
type Load struct {
	One     float64 `json:"one"`
	Five    float64 `json:"five"`
	Fifteen float64 `json:"fifteen"`
	// OfMachine is optional: an older agent leaves it out.
	OfMachine bool `json:"ofMachine,omitempty" jsonschema_description:"The host is a container and these are the load averages of the whole machine around it, its other guests included."`
}

// RootFS is what the filesystem mounted at / can hold for ordinary users, in
// bytes: without what it keeps for root.
type RootFS struct {
	TotalBytes     uint64 `json:"totalBytes"`
	AvailableBytes uint64 `json:"availableBytes"`
}

// Source is where the module reads the host from; tests pass fixtures. FS is
// rooted at /, so paths read from it have no leading slash.
type Source struct {
	FS       fs.FS
	Hostname func() (string, error)
	Statfs   func(path string) (totalBytes, availableBytes uint64, err error)
	// KernelLoad are the load averages of all that the kernel runs,
	// whatever container asks.
	KernelLoad func() (loadAvg, error)
	Version    func() string

	Interfaces func() ([]net.Interface, error)
	Addresses  func() ([]netstat.Address, error)
	RouteGet   func(netstat.RouteQuery) (netstat.Route, error)
}

// New returns the module reading from src.
func New(src Source) core.Module { return module{src: src} }

// Module returns the module reading from this host.
func Module() core.Module {
	return New(Source{
		FS:       os.DirFS("/"),
		Hostname: os.Hostname,
		Statfs:   statfs,
		Version:  func() string { return buildinfo.Version },

		KernelLoad: kernelLoad,
		Interfaces: net.Interfaces,
		Addresses:  netstat.Addresses,
		RouteGet:   netstat.RouteGet,
	})
}

func statfs(path string) (uint64, uint64, error) {
	used, available, err := platform.DiskUse(path)
	return used + available, available, err
}

func kernelLoad() (loadAvg, error) {
	var si unix.Sysinfo_t
	if err := unix.Sysinfo(&si); err != nil {
		return loadAvg{}, fmt.Errorf("sysinfo: %w", err)
	}
	of := func(i int) float64 { return float64(si.Loads[i]) / (1 << 16) }
	return loadAvg{One: of(0), Five: of(1), Fifteen: of(2)}, nil
}

type module struct {
	src Source
}

// loadOfMachine reports whether load is the machine's around this container.
// A container may have a load average of its own, where the machine provides
// one; the kernel's own then differs from it.
func (m module) loadOfMachine(load loadAvg) bool {
	if _, err := fs.Stat(m.src.FS, "run/systemd/container"); err != nil {
		return false
	}
	// The kernel counts anew every five seconds, perhaps between the two reads,
	// but not at once again.
	for range 2 {
		kernel, err := m.src.KernelLoad()
		if err != nil || load.same(kernel) {
			return true
		}
		b, err := m.read("proc/loadavg")
		if err != nil {
			return true
		}
		if load, err = parseLoadAvg(b); err != nil {
			return true
		}
	}
	return false
}

// same reports whether a and b differ by no more than the two digits that
// /proc/loadavg gives.
func (a loadAvg) same(b loadAvg) bool {
	near := func(x, y float64) bool { return math.Abs(x-y) < 0.011 }
	return near(a.One, b.One) && near(a.Five, b.Five) && near(a.Fifteen, b.Fifteen)
}

// Manifest declares the module: one resource, no actions, no migrations.
func (m module) Manifest() core.Manifest {
	return core.Manifest{
		ID:             ID,
		Version:        1,
		DefaultEnabled: true,
		Resources:      []core.ResourceDef{core.DefineResource(ID+".summary", m.summary)},
		Preflight:      []core.PreflightCheck{{ID: "meminfo", Run: m.checkMeminfo}},
	}
}

func (m module) checkMeminfo(context.Context, core.Env) error {
	if _, err := fs.ReadFile(m.src.FS, "proc/meminfo"); err != nil {
		return fmt.Errorf("cannot read /proc/meminfo: %w", err)
	}
	return nil
}

func (m module) read(name string) ([]byte, error) {
	b, err := fs.ReadFile(m.src.FS, name)
	if err != nil {
		return nil, fmt.Errorf("hostinfo: read /%s: %w", name, err)
	}
	return b, nil
}

func (m module) summary(_ context.Context, env core.Env) (Summary, error) {
	var s Summary
	var err error
	if s.Hostname, err = m.src.Hostname(); err != nil {
		return Summary{}, fmt.Errorf("hostinfo: hostname: %w", err)
	}
	files := map[string][]byte{}
	for _, name := range []string{"etc/os-release", "proc/sys/kernel/osrelease", "proc/uptime", "proc/cpuinfo", "proc/meminfo", "proc/loadavg"} {
		if files[name], err = m.read(name); err != nil {
			return Summary{}, err
		}
	}
	s.OS = OS(parseOSRelease(files["etc/os-release"]))
	s.Kernel = strings.TrimSpace(string(files["proc/sys/kernel/osrelease"]))
	s.Arch = runtime.GOARCH
	if s.UptimeSeconds, err = parseUptime(files["proc/uptime"]); err != nil {
		return Summary{}, fmt.Errorf("hostinfo: %w", err)
	}
	s.BootTime = env.Clock.Now().UTC().Add(-time.Duration(s.UptimeSeconds) * time.Second).Truncate(time.Second)
	s.CPU = CPU(parseCPUInfo(files["proc/cpuinfo"]))
	mem, err := parseMemInfo(files["proc/meminfo"])
	if err != nil {
		return Summary{}, fmt.Errorf("hostinfo: %w", err)
	}
	s.Memory = Memory{TotalBytes: mem.TotalBytes, AvailableBytes: mem.AvailableBytes}
	s.Swap = Swap{TotalBytes: mem.SwapTotalBytes, FreeBytes: mem.SwapFreeBytes}
	load, err := parseLoadAvg(files["proc/loadavg"])
	if err != nil {
		return Summary{}, fmt.Errorf("hostinfo: %w", err)
	}
	s.Load = Load{One: load.One, Five: load.Five, Fifteen: load.Fifteen, OfMachine: m.loadOfMachine(load)}
	if s.RootFS.TotalBytes, s.RootFS.AvailableBytes, err = m.src.Statfs("/"); err != nil {
		return Summary{}, fmt.Errorf("hostinfo: %w", err)
	}
	s.DarkpanelVersion = m.src.Version()
	addresses, err := m.publicAddresses()
	if err != nil {
		env.Log.Warn("hostinfo: the addresses could not be read", "error", err)
	}
	s.PublicAddresses = &addresses
	return s, nil
}
