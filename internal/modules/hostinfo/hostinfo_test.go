package hostinfo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/darkraise/darkpanel/internal/buildinfo"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/schema"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
)

var testNow = time.Date(2026, 10, 17, 12, 0, 0, 0, time.UTC)

func fixtureFS(t *testing.T, osName, arch string) fstest.MapFS {
	t.Helper()
	return fstest.MapFS{
		"etc/os-release":            {Data: readFixture(t, "os-release", osName)},
		"proc/cpuinfo":              {Data: readFixture(t, "proc-"+arch, "cpuinfo")},
		"proc/meminfo":              {Data: readFixture(t, "proc-"+arch, "meminfo")},
		"proc/loadavg":              {Data: []byte("0.08 0.03 0.01 1/123 4567\n")},
		"proc/uptime":               {Data: []byte("3600.50 7000.00\n")},
		"proc/sys/kernel/osrelease": {Data: []byte("6.8.0-45-generic\n")},
	}
}

func fixtureSource(fsys fstest.MapFS) Source {
	return Source{
		FS:       fsys,
		Hostname: func() (string, error) { return "vps-1", nil },
		Statfs: func(path string) (uint64, uint64, error) {
			if path != "/" {
				return 0, 0, errors.New("statfs: unexpected path " + path)
			}
			return 50 << 30, 20 << 30, nil
		},
		Version:    func() string { return "v0.1.0" },
		KernelLoad: func() (loadAvg, error) { return loadAvg{0.08, 0.03, 0.01}, nil },
		Interfaces: func() ([]net.Interface, error) { return []net.Interface{{Name: "eth0", Flags: net.FlagUp}}, nil },
		Addresses: func() ([]netstat.Address, error) {
			return []netstat.Address{{Iface: "eth0", Prefix: netip.MustParsePrefix("203.0.113.10/24")}}, nil
		},
		RouteGet: func(netstat.RouteQuery) (netstat.Route, error) { return netstat.Route{}, netstat.ErrNoRoute },
	}
}

func readSummary(t *testing.T, m core.Module) (json.RawMessage, error) {
	t.Helper()
	res := m.Manifest().Resources
	if len(res) != 1 {
		t.Fatalf("resources = %d, want 1", len(res))
	}
	return res[0].Read(context.Background(), core.Env{Clock: coretest.NewFakeClock(testNow), Log: slog.New(slog.DiscardHandler)})
}

func TestSummaryPerOSAndArch(t *testing.T) {
	oses := map[string]OS{
		"ubuntu-22.04": {ID: "ubuntu", VersionID: "22.04", PrettyName: "Ubuntu 22.04.5 LTS"},
		"ubuntu-24.04": {ID: "ubuntu", VersionID: "24.04", PrettyName: "Ubuntu 24.04.3 LTS"},
		"ubuntu-26.04": {ID: "ubuntu", VersionID: "26.04", PrettyName: "Ubuntu 26.04.1 LTS"},
		"debian-12":    {ID: "debian", VersionID: "12", PrettyName: "Debian GNU/Linux 12 (bookworm)"},
		"debian-13":    {ID: "debian", VersionID: "13", PrettyName: "Debian GNU/Linux 13 (trixie)"},
	}
	type archWant struct {
		cpu  CPU
		mem  Memory
		swap Swap
	}
	arches := map[string]archWant{
		"amd64": {
			CPU{Model: "Intel(R) Xeon(R) Platinum 8259CL CPU @ 2.50GHz", LogicalCount: 2},
			Memory{TotalBytes: 8007412 << 10, AvailableBytes: 7421576 << 10},
			Swap{TotalBytes: 2097148 << 10, FreeBytes: 2097148 << 10},
		},
		"arm64": {
			CPU{Model: "0x41/0xd0c", LogicalCount: 2},
			Memory{TotalBytes: 3924604 << 10, AvailableBytes: 3512876 << 10},
			Swap{},
		},
	}
	for osName, wantOS := range oses {
		for arch, w := range arches {
			t.Run(osName+"-"+arch, func(t *testing.T) {
				raw, err := readSummary(t, New(fixtureSource(fixtureFS(t, osName, arch))))
				if err != nil {
					t.Fatalf("Read: %v", err)
				}
				var got Summary
				if err := json.Unmarshal(raw, &got); err != nil {
					t.Fatal(err)
				}
				want := Summary{
					Hostname: "vps-1", OS: wantOS, Kernel: "6.8.0-45-generic", Arch: runtime.GOARCH,
					UptimeSeconds: 3600, BootTime: testNow.Add(-time.Hour),
					CPU: w.cpu, Memory: w.mem, Swap: w.swap,
					Load:   Load{One: 0.08, Five: 0.03, Fifteen: 0.01},
					RootFS: RootFS{TotalBytes: 50 << 30, AvailableBytes: 20 << 30}, DarkpanelVersion: "v0.1.0",
					PublicAddresses: &[]string{"203.0.113.10"},
				}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("summary =\n%+v\nwant\n%+v", got, want)
				}
			})
		}
	}
}

func TestLoadOfTheMachineAroundAContainer(t *testing.T) {
	for _, c := range []struct {
		name      string
		container bool
		kernel    []loadAvg // at each look, the last one for good
		want      bool
	}{
		{"a machine of its own", false, []loadAvg{{0.08, 0.03, 0.01}}, false},
		{"a container that shows the machine's", true, []loadAvg{{0.0781, 0.0349, 0.0061}}, true},
		{"one whose machine counted between the two reads", true, []loadAvg{{0.15, 0.05, 0.02}, {0.08, 0.03, 0.01}}, true},
		{"a container with a load of its own", true, []loadAvg{{7.5, 7.5, 7.5}}, false},
		{"one with a load of its own beside an idle machine", true, []loadAvg{{0.02, 0.05, 0.06}}, false},
	} {
		fsys := fixtureFS(t, "debian-12", "amd64")
		if c.container {
			fsys["run/systemd/container"] = &fstest.MapFile{Data: []byte("lxc")}
		}
		src := fixtureSource(fsys)
		looks := c.kernel
		src.KernelLoad = func() (loadAvg, error) {
			now := looks[0]
			if len(looks) > 1 {
				looks = looks[1:]
			}
			return now, nil
		}
		raw, err := readSummary(t, New(src))
		if err != nil {
			t.Fatal(err)
		}
		var got Summary
		if err := json.Unmarshal(raw, &got); err != nil || got.Load.OfMachine != c.want {
			t.Errorf("%s: load %+v, %v; want ofMachine %v", c.name, got.Load, err, c.want)
		}
	}
}

func TestSummaryJSONFieldNames(t *testing.T) {
	raw, err := readSummary(t, New(fixtureSource(fixtureFS(t, "debian-13", "arm64"))))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"hostname":"vps-1","os":{"id":"debian","versionId":"13","prettyName":"Debian GNU/Linux 13 (trixie)"},` +
		`"kernel":"6.8.0-45-generic","arch":"` + runtime.GOARCH + `","uptimeSeconds":3600,"bootTime":"2026-10-17T11:00:00Z",` +
		`"cpu":{"model":"0x41/0xd0c","logicalCount":2},"memory":{"totalBytes":4018794496,"availableBytes":3597185024},` +
		`"swap":{"totalBytes":0,"freeBytes":0},"load":{"one":0.08,"five":0.03,"fifteen":0.01},` +
		`"rootFs":{"totalBytes":53687091200,"availableBytes":21474836480},"darkpanelVersion":"v0.1.0",` +
		`"publicAddresses":["203.0.113.10"]}`
	if string(raw) != want {
		t.Errorf("summary JSON =\n%s\nwant\n%s", raw, want)
	}
}

// TestSummaryOfAnOlderAgent: an agent of a version before the public
// addresses leaves them out, so the schema may not require them.
func TestSummaryOfAnOlderAgent(t *testing.T) {
	raw, err := schema.Output(reflect.TypeFor[Summary]())
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Defs map[string]struct {
			Required []string `json:"required"`
		} `json:"$defs"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	want := []string{"hostname", "os", "kernel", "arch", "uptimeSeconds", "bootTime", "cpu", "memory", "swap", "load", "rootFs", "darkpanelVersion"}
	if got := doc.Defs["Summary"].Required; !slices.Equal(got, want) {
		t.Errorf("the schema requires %q, want %q", got, want)
	}
}

func TestSummaryFailsOnMissingSource(t *testing.T) {
	for _, name := range []string{"etc/os-release", "proc/cpuinfo", "proc/meminfo", "proc/loadavg", "proc/uptime", "proc/sys/kernel/osrelease"} {
		fsys := fixtureFS(t, "debian-12", "amd64")
		delete(fsys, name)
		if _, err := readSummary(t, New(fixtureSource(fsys))); err == nil {
			t.Errorf("Read without %s succeeded, want an error", name)
		}
	}
	src := fixtureSource(fixtureFS(t, "debian-12", "amd64"))
	src.Statfs = func(string) (uint64, uint64, error) { return 0, 0, errors.New("statfs failed") }
	if _, err := readSummary(t, New(src)); err == nil {
		t.Error("Read with a failing statfs succeeded, want an error")
	}
}

func TestPublicAddresses(t *testing.T) {
	up := func(names ...string) []net.Interface {
		out := []net.Interface{{Name: "lo", Flags: net.FlagUp | net.FlagLoopback}}
		for _, n := range names {
			out = append(out, net.Interface{Name: n, Flags: net.FlagUp | net.FlagBroadcast})
		}
		return out
	}
	addr := func(iface, prefix string) netstat.Address {
		return netstat.Address{Iface: iface, Prefix: netip.MustParsePrefix(prefix)}
	}
	marked := func(iface, prefix string, mark func(*netstat.Address)) netstat.Address {
		a := addr(iface, prefix)
		mark(&a)
		return a
	}
	var many []netstat.Address
	for i := range 12 {
		many = append(many, addr("eth0", fmt.Sprintf("203.0.113.%d/24", 10+i)))
	}
	for _, tt := range []struct {
		name    string
		ifaces  []net.Interface
		addrs   []netstat.Address
		sources []string // where the default routes send from
		want    []string
	}{
		{name: "none", ifaces: up("eth0"), addrs: []netstat.Address{addr("lo", "127.0.0.1/8"), addr("eth0", "192.168.1.5/24"), addr("eth0", "fe80::1/64")},
			sources: []string{"192.168.1.5"}, want: []string{}},
		{name: "public ones only", ifaces: up("eth0", "eth1", "tailscale0"), addrs: []netstat.Address{
			addr("eth0", "203.0.113.10/24"), addr("eth0", "2001:db8::10/64"), addr("eth0", "fe80::1/64"),
			addr("eth1", "10.0.0.5/24"), addr("eth1", "fd12:3456::5/64"),
			addr("tailscale0", "100.64.0.1/32"), addr("tailscale0", "fd7a:115c:a1e0::1/128"),
		}, want: []string{"203.0.113.10", "2001:db8::10"}},
		{name: "none of a translation, though IPv4 leaves through it", ifaces: up("eth0", "clat"), addrs: []netstat.Address{
			addr("clat", "192.0.0.4/32"), addr("eth0", "2001:db8::10/64"),
		}, sources: []string{"192.0.0.4"}, want: []string{"2001:db8::10"}},
		{name: "none that goes away", ifaces: up("eth0"), addrs: []netstat.Address{
			marked("eth0", "2001:db8::11/64", func(a *netstat.Address) { a.Temporary = true }),
			marked("eth0", "2001:db8::12/64", func(a *netstat.Address) { a.Deprecated = true }),
			marked("eth0", "2001:db8::13/64", func(a *netstat.Address) { a.Tentative = true }),
			addr("eth0", "2001:db8::10/64"),
		}, sources: []string{"2001:db8::11"}, want: []string{"2001:db8::10"}},
		{name: "none of an interface that is down, gone or the loopback", ifaces: append(up("eth0"), net.Interface{Name: "eth1", Flags: net.FlagBroadcast}),
			addrs: []netstat.Address{addr("lo", "203.0.113.7/32"), addr("eth1", "203.0.113.8/24"), addr("", "203.0.113.9/24"), addr("eth0", "203.0.113.10/24")},
			want:  []string{"203.0.113.10"}},
		{name: "none of Docker's bridges", ifaces: up("docker0", "br-0123456789ab", "br-lan", "br-0123456789abc", "br-0123456789ax"), addrs: []netstat.Address{
			addr("docker0", "2001:db8:d::1/64"), addr("br-0123456789ab", "203.0.113.1/28"),
			addr("br-lan", "203.0.113.10/24"), addr("br-0123456789abc", "203.0.113.11/24"), addr("br-0123456789ax", "203.0.113.12/24"),
		}, want: []string{"203.0.113.10", "203.0.113.11", "203.0.113.12"}},
		{name: "one that several interfaces have", ifaces: up("eth0", "vmbr0"),
			addrs: []netstat.Address{addr("eth0", "203.0.113.10/32"), addr("vmbr0", "203.0.113.10/32")}, want: []string{"203.0.113.10"}},
		{name: "the default routes' first, then IPv4", ifaces: up("eth0"), addrs: []netstat.Address{
			addr("eth0", "2001:db8::10/64"), addr("eth0", "2001:db8::20/64"), addr("eth0", "203.0.113.10/24"),
			addr("eth0", "203.0.113.20/24"), addr("eth0", "203.0.113.30/24"),
		}, sources: []string{"203.0.113.20", "2001:db8::20"}, want: []string{"203.0.113.20", "2001:db8::20", "203.0.113.10", "203.0.113.30", "2001:db8::10"}},
		{name: "eight at most", ifaces: up("eth0"), addrs: many, sources: []string{"203.0.113.21"}, want: []string{"203.0.113.21", "203.0.113.10",
			"203.0.113.11", "203.0.113.12", "203.0.113.13", "203.0.113.14", "203.0.113.15", "203.0.113.16"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			src := fixtureSource(fixtureFS(t, "debian-12", "amd64"))
			src.Interfaces = func() ([]net.Interface, error) { return tt.ifaces, nil }
			src.Addresses = func() ([]netstat.Address, error) { return tt.addrs, nil }
			src.RouteGet = func(q netstat.RouteQuery) (netstat.Route, error) {
				for _, s := range tt.sources {
					if a := netip.MustParseAddr(s); a.Is4() == q.Dst.Is4() {
						return netstat.Route{Type: "unicast", PrefSrc: a}, nil
					}
				}
				return netstat.Route{}, netstat.ErrNoRoute
			}
			raw, err := readSummary(t, New(src))
			if err != nil {
				t.Fatal(err)
			}
			var got Summary
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			if got.PublicAddresses == nil || !reflect.DeepEqual(*got.PublicAddresses, tt.want) {
				t.Errorf("summary = %s, want the public addresses %q", raw, tt.want)
			}
		})
	}
}

// TestPublicAddressesUnread: a summary whose addresses cannot be read says so
// with null, which is not the empty list of a host without one, and still
// holds the rest.
func TestPublicAddressesUnread(t *testing.T) {
	for name, fail := range map[string]func(*Source){
		"interfaces": func(s *Source) {
			s.Interfaces = func() ([]net.Interface, error) { return nil, errors.New("no answer") }
		},
		"addresses": func(s *Source) {
			s.Addresses = func() ([]netstat.Address, error) { return nil, errors.New("no answer") }
		},
	} {
		src := fixtureSource(fixtureFS(t, "debian-12", "amd64"))
		fail(&src)
		raw, err := readSummary(t, New(src))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), `"hostname":"vps-1"`) || !strings.HasSuffix(string(raw), `"publicAddresses":null}`) {
			t.Errorf("%s: summary = %s, want null for the addresses beside the rest", name, raw)
		}
	}
}

func TestManifest(t *testing.T) {
	m := Module().Manifest()
	if m.ID != ID || m.Version != 1 || !m.DefaultEnabled || len(m.Actions) != 0 || len(m.Migrations) != 0 {
		t.Errorf("manifest = %+v, want id hostinfo, version 1, enabled by default, no actions or migrations", m)
	}
	if len(m.Resources) != 1 || m.Resources[0].Name != "hostinfo.summary" || m.Resources[0].OutputType != reflect.TypeFor[Summary]() {
		t.Errorf("resources = %+v, want hostinfo.summary returning Summary", m.Resources)
	}
	if _, err := core.NewRegistry(Module()); err != nil {
		t.Errorf("NewRegistry: %v", err)
	}
}

func TestPreflightReadsMeminfo(t *testing.T) {
	fsys := fixtureFS(t, "ubuntu-24.04", "amd64")
	checks := New(fixtureSource(fsys)).Manifest().Preflight
	if len(checks) != 1 || checks[0].ID != "meminfo" {
		t.Fatalf("preflight = %+v, want one check meminfo", checks)
	}
	if err := checks[0].Run(context.Background(), core.Env{}); err != nil {
		t.Errorf("preflight with meminfo: %v", err)
	}
	delete(fsys, "proc/meminfo")
	if err := checks[0].Run(context.Background(), core.Env{}); err == nil {
		t.Error("preflight without meminfo succeeded, want an error")
	}
}

func TestProductionModuleReadsThisHost(t *testing.T) {
	m := Module()
	raw, err := m.Manifest().Resources[0].Read(context.Background(), core.Env{Clock: core.SystemClock{}, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatalf("Read on this host: %v", err)
	}
	var s Summary
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	if s.Hostname == "" || s.Kernel == "" || s.CPU.LogicalCount < 1 || s.Memory.TotalBytes == 0 ||
		s.RootFS.TotalBytes == 0 || s.DarkpanelVersion != buildinfo.Version || s.PublicAddresses == nil {
		t.Errorf("summary of this host = %+v, want every field filled", s)
	}
	if err := m.Manifest().Preflight[0].Run(context.Background(), core.Env{}); err != nil {
		t.Errorf("preflight on this host: %v", err)
	}
}
