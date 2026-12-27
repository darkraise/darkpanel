package install

import (
	"context"
	"errors"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/platform"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
	"github.com/darkraise/darkpanel/internal/update"
)

const controllerPID = 77

// running makes the controller's unit run on h and hold addrs.
func (h *testHost) running(addrs ...string) {
	h.systemd.states[update.ControllerUnit] = platform.UnitState{LoadState: "loaded", ActiveState: "active", MainPID: controllerPID}
	for _, a := range addrs {
		h.addrs.listeners[a] = netstat.Process{PID: controllerPID, Comm: "darkpanel"}
	}
}

// dropIn writes a drop-in of the controller's unit made by hand.
func (h *testHost) dropIn(t *testing.T, name, text string) string {
	t.Helper()
	path := filepath.Join(h.layout.UnitDir, DropInDir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func (h *testHost) execStart(t *testing.T) string {
	t.Helper()
	return strings.TrimPrefix(acceptanceExecStart(t, h), "ExecStart="+h.layout.Paths.Binary()+" ")
}

func TestInstallRefusesATakenAddressBeforeItChangesAnything(t *testing.T) {
	const always = "the controller always serves there, so stop that program or move it to another port"
	docker := netstat.Process{PID: 812, Comm: "docker-proxy"}
	tests := []struct {
		name  string
		addrs fakeAddrs
		cfg   func(*Config)
		want  []string
	}{
		{"the web port, also when the program listens everywhere and on the port after it",
			fakeAddrs{listeners: map[string]netstat.Process{"0.0.0.0:8080": docker, "[::1]:8080": docker, "[::1]:8081": {}}}, nil,
			[]string{"127.0.0.1:8080 is in use by docker-proxy (process 812): choose another port for the web UI with --web-port 8082"}},
		{"the web port, with the ports after it asked for", fakeAddrs{listeners: map[string]netstat.Process{"127.0.0.1:8080": docker}},
			func(c *Config) {
				c.WebListen, c.AgentListen = []string{"https://127.0.0.1:8081", "http://203.0.113.7:8083"}, []string{"127.0.0.1:8082"}
			},
			[]string{"127.0.0.1:8080 is in use by docker-proxy (process 812): choose another port for the web UI with --web-port 8083"}},
		{"IPv6 loopback alone", fakeAddrs{listeners: map[string]netstat.Process{"[::1]:8080": docker}}, nil,
			[]string{"[::1]:8080 is in use by docker-proxy (process 812): choose another port for the web UI with --web-port 8081"}},
		{"the chosen web port", fakeAddrs{listeners: map[string]netstat.Process{"127.0.0.1:7442": {}}}, func(c *Config) { c.WebPort = 7442 },
			[]string{"127.0.0.1:7442 is in use by another program: choose another port for the web UI with --web-port 7444"}},
		{"the agent listener", fakeAddrs{listeners: map[string]netstat.Process{"127.0.0.1:7443": docker}}, nil,
			[]string{"127.0.0.1:7443 is in use by docker-proxy (process 812): " + always}},
		{"a Tailscale address", fakeAddrs{listeners: map[string]netstat.Process{"0.0.0.0:8443": docker}, tailscale: []netip.Addr{netip.MustParseAddr("100.64.0.7")}}, nil,
			[]string{"100.64.0.7:8443 is in use by docker-proxy (process 812): " + always}},
		{"each address asked for", fakeAddrs{listeners: map[string]netstat.Process{"203.0.113.7:9090": docker}, missing: []string{"10.77.0.10"}},
			func(c *Config) {
				c.WebListen, c.AgentListen = []string{"http://203.0.113.7:9090"}, []string{"10.77.0.10:7443"}
			}, []string{
				"203.0.113.7:9090 is in use by docker-proxy (process 812): choose another address or port in --web-listen",
				"10.77.0.10:7443 is not an address of this host: choose another address or port in --agent-listen",
			}},
		{"one address for both listeners", fakeAddrs{}, func(c *Config) { c.WebPort = 7443 },
			[]string{"127.0.0.1:7443 is the address of the agent listener: choose another one for the web UI"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newTestHost(t)
			*h.addrs = tt.addrs
			cfg := h.config(RoleController)
			if tt.cfg != nil {
				tt.cfg(&cfg)
			}
			want := "install: nothing was changed, because the controller could not listen here:\n" + strings.Join(tt.want, "\n")
			for name, run := range map[string]func(context.Context, Config) error{"Install": Install, "Check": Check} {
				if err := run(context.Background(), cfg); err == nil || err.Error() != want {
					t.Errorf("%s = %v\nwant %s", name, err, want)
				}
			}
			if _, err := os.Stat(h.layout.DataDir); !errors.Is(err, fs.ErrNotExist) || len(h.systemd.recorded()) != 0 || len(h.runner.commands()) != 0 {
				t.Errorf("the refused install changed the host: %v, %v, %v", err, h.systemd.recorded(), h.runner.commands())
			}
		})
	}
}

func TestInstallAgentIgnoresTheControllersAddresses(t *testing.T) {
	h := newTestHost(t)
	h.addrs.listeners["127.0.0.1:8080"] = netstat.Process{PID: 812, Comm: "docker-proxy"}
	cfg := h.config(RoleAgent)
	cfg.Token = "dpe1.agent"
	if err := Install(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
}

func TestInstallKeepsTheChosenWebPort(t *testing.T) {
	h := newTestHost(t)
	h.addrs.listeners["127.0.0.1:8080"] = netstat.Process{PID: 812, Comm: "docker-proxy"}
	cfg := h.config(RoleController)
	cfg.WebPort = 18080
	const command = "serve --listen http://127.0.0.1:18080 --listen http://[::1]:18080 --listen tailscale"
	ctx := context.Background()
	if err := Install(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if got := h.execStart(t); got != command {
		t.Errorf("ExecStart %q, want %q", got, command)
	}
	if want := "web listeners: http://127.0.0.1:18080, http://[::1]:18080, tailscale\n"; !strings.Contains(h.out.String(), want) {
		t.Errorf("output lacks %q:\n%s", want, h.out)
	}
	if u, err := LocalURL(h.layout); err != nil || u != "http://127.0.0.1:18080" {
		t.Errorf("LocalURL = %q, %v", u, err)
	}

	held := []string{"127.0.0.1:18080", "[::1]:18080", "127.0.0.1:7443"}
	h.running(held...)
	cfg.WebPort, cfg.WebListen = 0, []string{"http://127.0.0.1:9090"}
	if err := Install(ctx, cfg); err != nil {
		t.Fatalf("a rerun beside the running controller: %v", err)
	}
	if got := h.execStart(t); got != command+" --listen http://127.0.0.1:9090" {
		t.Errorf("after a rerun without --web-port ExecStart is %q", got)
	}
	h.running(held...)
	cfg.WebListen = []string{"https://127.0.0.1:18080"}
	if err := Install(ctx, cfg); err == nil || !strings.Contains(err.Error(), "127.0.0.1:18080 is listed as both HTTP and HTTPS") {
		t.Errorf("an HTTPS listener on the kept port: %v", err)
	}

	delete(h.addrs.listeners, "127.0.0.1:8080")
	cfg.WebListen, cfg.WebPort = nil, 8080
	if err := Install(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if got := h.execStart(t); got != "serve" {
		t.Errorf("after --web-port 8080 ExecStart is %q, want serve's defaults", got)
	}
}

// TestInstallWithoutIPv6: a version before --web-port takes a listed [::1] for
// one it must bind, so after a rollback it would not start.
func TestInstallWithoutIPv6(t *testing.T) {
	h := newTestHost(t)
	h.addrs.missing = []string{"::1"}
	cfg := h.config(RoleController)
	cfg.WebPort = 18080
	if err := Install(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	if got := h.execStart(t); got != "serve --listen http://127.0.0.1:18080 --listen tailscale" {
		t.Errorf("ExecStart %q lists the missing [::1]", got)
	}
}

func TestInstallBesideADropInMadeByHand(t *testing.T) {
	h := newTestHost(t)
	h.addrs.listeners["127.0.0.1:8080"] = netstat.Process{PID: 812, Comm: "docker-proxy"}
	path := h.dropIn(t, "override.conf", "[Service]\nExecStart=\nExecStart = /usr/local/lib/darkpanel/darkpanel serve \\\n"+
		"  --listen=http://127.0.0.1:18080 --listen \"tailscale\" --agent-listen 10.77.0.10:7443\n")
	cfg := h.config(RoleController)
	ctx := context.Background()
	if err := Install(ctx, cfg); err != nil {
		t.Fatalf("with 8080 taken and the drop-in on another port: %v", err)
	}
	if want := "web listeners: http://127.0.0.1:18080, tailscale (from " + path + ", which replaces"; !strings.Contains(h.out.String(), want) {
		t.Errorf("output lacks %q:\n%s", want, h.out)
	}
	if got := h.execStart(t); !strings.HasPrefix(got, "serve --listen http://127.0.0.1:18080 ") {
		t.Errorf("the installer's own drop-in says %q; without the other one the controller would go back to the taken port", got)
	}
	if u, err := LocalURL(h.layout); err != nil || u != "http://127.0.0.1:18080" {
		t.Errorf("LocalURL = %q, %v", u, err)
	}

	h.addrs.listeners["127.0.0.1:18080"] = netstat.Process{PID: 9, Comm: "nc"}
	want := "127.0.0.1:18080 is in use by nc (process 9): change it in " + path
	if err := Install(ctx, cfg); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("Install = %v, want %q", err, want)
	}
}

// TestInstallBesideACommandItCannotRead: systemd fills in a variable, and the
// installer does not control that command, so it goes on.
func TestInstallBesideACommandItCannotRead(t *testing.T) {
	h := newTestHost(t)
	h.addrs.listeners["127.0.0.1:8080"] = netstat.Process{PID: 812, Comm: "docker-proxy"}
	h.dropIn(t, DropInName, "[Service]\nExecStart=\nExecStart=/x serve --listen http://127.0.0.1:18080\n")
	path := h.dropIn(t, "override.conf", "[Service]\nEnvironment=WEB=http://127.0.0.1:18085\nExecStart=\nExecStart=/x serve --listen ${WEB}\n")
	cfg := h.config(RoleController)
	ctx := context.Background()
	if err := Install(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if out := h.out.String(); !strings.Contains(out, "web listeners: unknown, because they could not be read from "+path+` (listen: "${WEB}" is not `) {
		t.Errorf("output does not say that the listeners are unknown:\n%s", out)
	}
	if got := h.execStart(t); !strings.HasPrefix(got, "serve --listen http://127.0.0.1:18080 ") {
		t.Errorf("the installer's own drop-in lost its port: %q", got)
	}
	h.addrs.listeners["127.0.0.1:7443"] = netstat.Process{PID: 9, Comm: "nc"}
	if err := Install(ctx, cfg); err == nil || !strings.Contains(err.Error(), "127.0.0.1:7443 is in use by nc") {
		t.Errorf("with the agent listener's port taken: %v", err)
	}
}

func TestInstallAsksForThePortOfAnEditedDropIn(t *testing.T) {
	h := newTestHost(t)
	path := h.dropIn(t, DropInName, "[Service]\nExecStart=\nExecStart=/x serve --listen ${WEB}\n")
	cfg := h.config(RoleController)
	err := Install(context.Background(), cfg)
	if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "name the port of the web UI on loopback with --web-port") {
		t.Errorf("Install = %v, want it to ask for --web-port", err)
	}
	cfg.WebPort = 18080
	if err := Install(context.Background(), cfg); err != nil {
		t.Errorf("with --web-port: %v", err)
	}
}

func TestLocalURL(t *testing.T) {
	tests := []struct {
		name, file, text, want, err string
	}{
		{"no controller", "", "", "http://127.0.0.1:8080", ""},
		{"serve's defaults", DropInName, "[Service]\nExecStart=\nExecStart=/x serve\n", "http://127.0.0.1:8080", ""},
		{"a drop-in without a command", "limits.conf", "[Service]\nLimitNOFILE=4096\n", "http://127.0.0.1:8080", ""},
		{"the default beside a lower port", DropInName, "ExecStart=/x serve --listen loopback --listen http://127.0.0.1:5000\n", "http://127.0.0.1:8080", ""},
		{"not a drop-in", "override.conf.bak", "ExecStart=/x serve --listen http://127.0.0.1:5000\n", "http://127.0.0.1:8080", ""},
		{"no loopback listener", "override.conf", "ExecStart=/x serve --listen tailscale\n", "", "no plain-HTTP listener on loopback"},
		{"unreadable values", "override.conf", "ExecStart=/x serve --listen $WEB\n", "", "override.conf"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newTestHost(t)
			if tt.file != "" {
				h.dropIn(t, tt.file, tt.text)
			}
			got, err := LocalURL(h.layout)
			if got != tt.want || (err == nil) != (tt.err == "") || err != nil && !strings.Contains(err.Error(), tt.err) {
				t.Errorf("LocalURL = %q, %v; want %q and %q", got, err, tt.want, tt.err)
			}
		})
	}
}

func TestInstallShowsTheLogOfAControllerThatDoesNotStart(t *testing.T) {
	entry := func(unit, pid, message string) string {
		return `{"_SYSTEMD_UNIT":"` + unit + `","_PID":"` + pid + `","MESSAGE":"` + message + `"}` + "\n"
	}
	journal := entry(update.ControllerUnit, "41", "an earlier attempt") +
		entry(update.ControllerUnit, "42", "opening the database") +
		entry(update.ControllerUnit, "42", "darkpanel: the database is newer than this version") +
		entry("init.scope", "1", "Start request repeated too quickly.")
	const head = "\nThe end of its log (journalctl -u darkpanel-controller.service):\n"
	const tail = head + "opening the database\ndarkpanel: the database is newer than this version\nsystemd: Start request repeated too quickly."
	t.Run("failed", func(t *testing.T) {
		h := newTestHost(t)
		h.runner.journal, h.controller.unhealthy = journal, 1<<30
		cfg := h.config(RoleController)
		cfg.Systemd = failingController{h.systemd}
		err := Install(context.Background(), cfg)
		if want := "install: controller: the controller does not start" + tail; err == nil || err.Error() != want {
			t.Errorf("Install = %v\nwant %s", err, want)
		}
	})
	t.Run("the process that ran before is not the reason", func(t *testing.T) {
		h := newTestHost(t)
		h.running()
		h.runner.journal = entry("init.scope", "1", "Stopping darkpanel-controller.service...") +
			entry(update.ControllerUnit, "77", "listen: The listeners are shut down.") +
			entry("init.scope", "1", "Failed with result 'start-limit-hit'.")
		h.controller.unhealthy = 1 << 30
		cfg := h.config(RoleController)
		cfg.Systemd = failingController{h.systemd}
		err := Install(context.Background(), cfg)
		want := head + "systemd: Stopping darkpanel-controller.service...\nsystemd: Failed with result 'start-limit-hit'."
		if err == nil || !strings.HasSuffix(err.Error(), want) {
			t.Errorf("Install = %v\nwant it to end with %s", err, want)
		}
	})
	t.Run("never healthy", func(t *testing.T) {
		h := newTestHost(t)
		h.runner.journal, h.controller.unhealthy = journal, 1<<30
		cfg := h.config(RoleController)
		cfg.HealthTimeout = 1
		err := Install(context.Background(), cfg)
		if err == nil || !strings.Contains(err.Error(), "did not answer /healthz") || !strings.HasSuffix(err.Error(), tail) {
			t.Errorf("Install = %v\nwant it to end with %s", err, tail)
		}
	})
	t.Run("no log", func(t *testing.T) {
		h := newTestHost(t)
		h.controller.unhealthy = 1 << 30
		cfg := h.config(RoleController)
		cfg.HealthTimeout = 1
		if err := Install(context.Background(), cfg); err == nil || !strings.HasSuffix(err.Error(), "; see journalctl -u darkpanel-controller.service") {
			t.Errorf("Install = %v, want it to say where the log is", err)
		}
	})
}

// failingController is a systemd whose controller unit has failed once it was
// started, as after its start limit.
type failingController struct{ *fakeSystemd }

func (f failingController) State(ctx context.Context, unit string) (platform.UnitState, error) {
	st, err := f.fakeSystemd.State(ctx, unit)
	if unit == update.ControllerUnit && st.ActiveState == "active" {
		st.ActiveState = "failed"
	}
	return st, err
}
