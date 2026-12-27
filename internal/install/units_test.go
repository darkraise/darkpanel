package install

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/update"
)

// unitsByPath renders the units of role for the production layout.
func unitsByPath(t *testing.T, role Role, listen []string, advertise string, web ...string) map[string]string {
	t.Helper()
	files, err := Units(Production(), role, listen, advertise, nil, web)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, f := range files {
		out[f.Path] = string(f.Content)
	}
	return out
}

func wantLines(t *testing.T, unit, text string, lines ...string) {
	t.Helper()
	have := strings.Split(text, "\n")
	for _, l := range lines {
		found := false
		for _, h := range have {
			found = found || h == l
		}
		if !found {
			t.Errorf("%s lacks the line %q:\n%s", unit, l, text)
		}
	}
	if strings.Contains(text, "{{") || strings.Contains(text, "<no value>") {
		t.Errorf("%s is not fully rendered:\n%s", unit, text)
	}
}

// wdUnitLines are the lines that let a service restart after a revert
// watchdog exit without failing the unit, and that make OnFailure= wait for
// the start limit on systemd 254 and later.
func wdUnitLines() []string {
	code := strconv.Itoa(lifecycle.WatchdogExitCode)
	return []string{"SuccessExitStatus=" + code, "RestartForceExitStatus=" + code, "RestartMode=direct"}
}

// wdUnitValue returns the value of the one line key=value of a unit.
func wdUnitValue(t *testing.T, unit, text, key string) int {
	t.Helper()
	for _, l := range strings.Split(text, "\n") {
		if v, ok := strings.CutPrefix(l, key+"="); ok {
			n, err := strconv.Atoi(v)
			if err != nil {
				t.Fatalf("%s: %s=%q is not a number", unit, key, v)
			}
			return n
		}
	}
	t.Fatalf("%s has no %s line", unit, key)
	return 0
}

func TestControllerUnits(t *testing.T) {
	units := unitsByPath(t, RoleController, []string{"10.77.0.10:7443", "[fd7a::1]:7443"}, "10.77.0.10:7443")
	if len(units) != 6 {
		t.Fatalf("the controller role has %d unit files, want 6", len(units))
	}
	wantLines(t, "controller", units["/etc/systemd/system/darkpanel-controller.service"],
		"User=darkpanel", "ExecStart=/usr/local/lib/darkpanel/darkpanel serve", "RuntimeDirectory=darkpanel-controller",
		"Restart=on-failure", "RestartSec=2", "StartLimitIntervalSec=60", "StartLimitBurst=5", "TimeoutStartSec=30s",
		"TimeoutStopSec=10s", "OnFailure=darkpanel-rollback.service darkpanel-restart.service", "NoNewPrivileges=yes", "ProtectSystem=strict",
		"ReadWritePaths=/var/lib/darkpanel/controller", "PrivateTmp=yes", "WantedBy=multi-user.target")
	wantLines(t, "controller", units["/etc/systemd/system/darkpanel-controller.service"], wdUnitLines()...)
	wantLines(t, "agent", units["/etc/systemd/system/darkpanel-agent.service"], wdUnitLines()...)
	wantLines(t, "agent", units["/etc/systemd/system/darkpanel-agent.service"],
		"After=network-online.target ufw.service docker.service tailscaled.service",
		"ExecStart=/usr/local/lib/darkpanel/darkpanel agent run", "RuntimeDirectory=darkpanel-agent", "RuntimeDirectoryMode=0700",
		"Restart=on-failure", "RestartSec=2", "StartLimitIntervalSec=60", "StartLimitBurst=5", "TimeoutStartSec=30s",
		"TimeoutStopSec=10s", "OOMPolicy=continue", "OnFailure=darkpanel-rollback.service darkpanel-restart.service", "WantedBy=multi-user.target")
	if strings.Contains(units["/etc/systemd/system/darkpanel-agent.service"], "User=") {
		t.Error("the agent unit names a user; the agent runs as root")
	}
	wantLines(t, "rollback", units["/etc/systemd/system/darkpanel-rollback.service"],
		"Type=oneshot", "ExecStart=/usr/local/lib/darkpanel/darkpanel.recovery update recover", "TimeoutStartSec=30s",
		"ConditionPathExists=/usr/local/lib/darkpanel/darkpanel.recovery")
	if strings.Contains(units["/etc/systemd/system/darkpanel-rollback.service"], "[Install]") {
		t.Error("the rollback unit can be enabled; only OnFailure= may start it")
	}
	wantLines(t, "recover", units["/etc/systemd/system/darkpanel-update-recover.service"],
		"Type=oneshot", "ExecStart=/usr/local/lib/darkpanel/darkpanel.recovery update recover --boot", "TimeoutStartSec=30s",
		"ConditionPathExists=/usr/local/lib/darkpanel/darkpanel.recovery",
		"Before=darkpanel-controller.service darkpanel-agent.service", "WantedBy=multi-user.target")
	wantLines(t, "drop-in", units["/etc/systemd/system/darkpanel-controller.service.d/10-agent.conf"],
		"[Service]", "ExecStart=",
		"ExecStart=/usr/local/lib/darkpanel/darkpanel serve --agent-listen 10.77.0.10:7443 --agent-listen [fd7a::1]:7443 --agent-advertise 10.77.0.10:7443")
	web := unitsByPath(t, RoleController, []string{"10.77.0.10:7443"}, "10.77.0.10:7443", "http://203.0.113.7:8080")
	wantLines(t, "drop-in", web["/etc/systemd/system/darkpanel-controller.service.d/10-agent.conf"],
		"# Written by darkpanel system install from its --web-port, --web-listen,",
		"# --agent-listen and --agent-advertise flags; rerun it to change them.",
		"ExecStart=/usr/local/lib/darkpanel/darkpanel serve --listen loopback --listen tailscale --listen http://203.0.113.7:8080 --agent-listen 10.77.0.10:7443 --agent-advertise 10.77.0.10:7443")
	for _, bad := range [][]string{{"loopback"}, {"http://0.0.0.0:8080"}, {"https://127.0.0.1:8080"}} {
		if _, err := Units(Production(), RoleController, nil, "", nil, bad); err == nil {
			t.Errorf("Units with web %q succeeded, want the serve list refused", bad)
		}
	}
	if _, err := Units(Production(), RoleAgent, nil, "", nil, []string{"http://203.0.113.7:8080"}); err == nil {
		t.Error("Units rendered web listeners for the agent role")
	}
}

// TestControllerMayAskForTheClock: the monitors module asks the kernel whether the clock is synchronised and takes a
// refusal for a no, so nobody would notice a unit that forbids the question.
func TestControllerMayAskForTheClock(t *testing.T) {
	text := unitsByPath(t, RoleController, nil, "")["/etc/systemd/system/darkpanel-controller.service"]
	for _, key := range []string{"ProtectClock=", "SystemCallFilter="} {
		if strings.Contains(text, key) {
			t.Errorf("the controller unit sets %s, which can forbid adjtimex:\n%s", key, text)
		}
	}
}

func TestControllerDropInWithoutFlags(t *testing.T) {
	units := unitsByPath(t, RoleController, nil, "")
	wantLines(t, "drop-in", units["/etc/systemd/system/darkpanel-controller.service.d/10-agent.conf"],
		"ExecStart=", "ExecStart=/usr/local/lib/darkpanel/darkpanel serve")
	if strings.Contains(units["/etc/systemd/system/darkpanel-controller.service.d/10-agent.conf"], "--listen") {
		t.Error("the drop-in without web values names --listen")
	}
}

func TestAgentRoleUnits(t *testing.T) {
	units := unitsByPath(t, RoleAgent, nil, "")
	var got []string
	for p := range units {
		got = append(got, filepath.Base(p))
	}
	for _, name := range []string{"darkpanel-agent.service", "darkpanel-rollback.service", "darkpanel-update-recover.service", RestartUnit} {
		if _, ok := units["/etc/systemd/system/"+name]; !ok {
			t.Errorf("the agent role lacks %s (has %v)", name, got)
		}
	}
	if len(units) != 4 {
		t.Errorf("the agent role writes %v, want four units", got)
	}
	wantLines(t, "agent", units["/etc/systemd/system/darkpanel-agent.service"], wdUnitLines()...)
	if _, err := Units(Production(), RoleAgent, []string{"10.0.0.1:7443"}, "", nil, nil); err == nil {
		t.Error("the agent role accepted --agent-listen")
	}
	if _, err := Units(Production(), RoleAgent, nil, "10.0.0.1:7443", nil, nil); err == nil {
		t.Error("the agent role accepted --agent-advertise")
	}
}

// TestRestartUnit runs the loop of the restart unit with stand-ins for sleep
// and systemctl: it leaves an update alone, starts what failed, and ends once
// nothing has.
func TestRestartUnit(t *testing.T) {
	text := unitsByPath(t, RoleController, nil, "")["/etc/systemd/system/"+RestartUnit]
	wantLines(t, "restart", text, "Type=oneshot", "TimeoutStartSec=infinity", "StartLimitIntervalSec=0")
	if strings.Contains(text, "PartOf=") {
		// systemd 252 and 255 pass on each automatic restart of a service.
		t.Error("a service that restarts would begin the pauses again")
	}
	if strings.Contains(text, "[Install]") {
		t.Error("the restart unit can be enabled; only OnFailure= may start it")
	}
	_, script, ok := strings.Cut(text, "ExecStart=/bin/sh -c '")
	if !ok {
		t.Fatalf("no shell command in\n%s", text)
	}
	dir := t.TempDir()
	recovery, log := filepath.Join(dir, "recovery"), filepath.Join(dir, "log")
	script = strings.NewReplacer("$$", "$", "\\\n", "", "/usr/local/lib/darkpanel/darkpanel.recovery", recovery).
		Replace(script[:strings.LastIndex(script, "'")])
	// The third pause ends the update and the fifth finds the agent running.
	fakes := map[string]string{
		"sleep": `echo "sleep $1" >> "$LOG"; n=$(grep -c sleep "$LOG"); [ "$n" -lt 3 ] || rm -f "$RECOVERY"; [ "$n" -lt 9 ]`,
		"systemctl": `case "$*" in
"-q is-failed darkpanel-agent.service") [ "$(grep -c sleep "$LOG")" -lt 5 ];;
"-q is-enabled darkpanel-agent.service") ;;
"-q is-failed darkpanel-controller.service") exit 1;;
*) echo "$*" >> "$LOG";;
esac`,
	}
	for name, body := range fakes {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil { //nolint:gosec // G306: a program
			t.Fatal(err)
		}
	}
	for _, f := range []string{recovery, log} {
		if err := os.WriteFile(f, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("/bin/sh", "-c", script) //nolint:gosec // G204: the unit's own command
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "LOG="+log, "RECOVERY="+recovery)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the loop ended with %v:\n%s", err, out)
	}
	const start = "--no-block start darkpanel-agent.service\n"
	if got, want := string(readBytes(t, log)), "sleep 60\nsleep 120\nsleep 240\n"+start+"sleep 480\n"+start+"sleep 480\n"; got != want {
		t.Errorf("the loop did\n%swant\n%s", got, want)
	}
}

// TestWatchdogExitsStayInsideTheStartLimit checks that revert watchdog exits
// alone never exhaust a service's start limit: each one needs a new
// revertible change whose deadline is at least MinConfirmTimeout after its
// apply, and then RestartSec, so burst of them take at least the interval,
// and more, since starting and applying take time too.
func TestWatchdogExitsStayInsideTheStartLimit(t *testing.T) {
	units := unitsByPath(t, RoleController, nil, "")
	for _, name := range []string{"darkpanel-controller.service", "darkpanel-agent.service"} {
		text := units["/etc/systemd/system/"+name]
		interval := time.Duration(wdUnitValue(t, name, text, "StartLimitIntervalSec")) * time.Second
		burst := wdUnitValue(t, name, text, "StartLimitBurst")
		cycle := lifecycle.MinConfirmTimeout + time.Duration(wdUnitValue(t, name, text, "RestartSec"))*time.Second
		if time.Duration(burst)*cycle < interval {
			t.Errorf("%s: %d watchdog exits %v apart fit into the start limit's %v", name, burst, cycle, interval)
		}
	}
}

func TestRootedUnitsUseRootedPaths(t *testing.T) {
	root := t.TempDir()
	files, err := Units(Rooted(root), RoleController, nil, "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if !strings.HasPrefix(f.Path, root+"/") {
			t.Errorf("unit %s is outside %s", f.Path, root)
		}
		if strings.Contains(string(f.Content), "/usr/local/lib/darkpanel/darkpanel") && !strings.Contains(string(f.Content), root) {
			t.Errorf("%s runs the production binary under a rooted layout", f.Path)
		}
	}
}

func TestCheckAgentAddress(t *testing.T) {
	for _, ok := range []string{"10.77.0.10:7443", "[fd7a:115c::1]:7443", "controller.example.com:443", "h:1", "h:65535"} {
		if err := CheckAgentAddress(ok); err != nil {
			t.Errorf("CheckAgentAddress(%q) = %v", ok, err)
		}
	}
	for _, bad := range []string{"", "10.0.0.1", ":7443", "h:0", "h:65536", "h:port", "a b:1", "h:1;rm", "h:1\n", "$(id):1", "[::1]"} {
		if err := CheckAgentAddress(bad); err == nil {
			t.Errorf("CheckAgentAddress(%q) succeeded", bad)
		}
	}
	if _, err := Units(Production(), RoleController, []string{"h:1 --dev"}, "", nil, nil); err == nil {
		t.Error("Units accepted a listen address carrying a flag")
	}
}

func TestEnabledUnits(t *testing.T) {
	if got, want := EnabledUnits(RoleController), []string{"darkpanel-controller.service", "darkpanel-agent.service", "darkpanel-update-recover.service"}; !reflect.DeepEqual(got, want) {
		t.Errorf("controller role enables %v, want %v", got, want)
	}
	if got, want := EnabledUnits(RoleAgent), []string{"darkpanel-agent.service", "darkpanel-update-recover.service"}; !reflect.DeepEqual(got, want) {
		t.Errorf("agent role enables %v, want %v", got, want)
	}
}

func TestWriteIfChanged(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "sub", "unit.service")
	for i, tt := range []struct {
		data  string
		wrote bool
	}{{"one\n", true}, {"one\n", false}, {"two\n", true}} {
		wrote, err := writeIfChanged(p, []byte(tt.data))
		if err != nil || wrote != tt.wrote {
			t.Fatalf("write %d: wrote %v, %v; want %v", i, wrote, err, tt.wrote)
		}
		if b, err := os.ReadFile(p); err != nil || string(b) != tt.data { //nolint:gosec // G304: a test's temporary path
			t.Fatalf("write %d: file holds %q, %v", i, b, err)
		}
	}
	info, err := os.Stat(p)
	if err != nil || info.Mode().Perm() != 0o644 {
		t.Errorf("mode %v, %v; want 0644", info.Mode().Perm(), err)
	}
	entries, err := os.ReadDir(filepath.Dir(p))
	if err != nil || len(entries) != 1 {
		t.Errorf("directory holds %v, %v; want only the unit, no temporary file", entries, err)
	}
}

// TestRuControllerUnitRecoversBeforeStart: the controller unit runs the
// restore recovery as root, with the unit's own binary, directly before it
// starts the controller.
func TestRuControllerUnitRecoversBeforeStart(t *testing.T) {
	for name, l := range map[string]Layout{"production": Production(), "rooted": Rooted(t.TempDir())} {
		files, err := Units(l, RoleController, nil, "", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		var text string
		for _, f := range files {
			if f.Path == l.UnitPath(update.ControllerUnit) {
				text = string(f.Content)
			}
		}
		lines := strings.Split(text, "\n")
		pre := slices.Index(lines, "ExecStartPre=+"+l.Paths.Binary()+" controller restore --recover")
		start := slices.Index(lines, "ExecStart="+l.Paths.Binary()+" serve")
		if pre < 0 || start != pre+1 {
			t.Errorf("%s: ExecStartPre is at line %d and ExecStart at %d; want the recovery line directly above ExecStart:\n%s", name, pre, start, text)
		}
		n := 0
		for _, line := range lines {
			if strings.HasPrefix(line, "ExecStartPre=") {
				n++
			}
		}
		if n != 1 {
			t.Errorf("%s: the controller unit has %d ExecStartPre lines, want 1", name, n)
		}
		if !slices.Contains(lines, "User=darkpanel") || !slices.Contains(lines, "TimeoutStartSec=30s") {
			t.Errorf("%s: the controller unit lost User=darkpanel or TimeoutStartSec=30s:\n%s", name, text)
		}
	}
}

// TestRuOnlyTheControllerUnitRecovers: the agent does not read the
// controller's files, and a drop-in that reset ExecStartPre= would silence
// the recovery.
func TestRuOnlyTheControllerUnitRecovers(t *testing.T) {
	for _, units := range []map[string]string{
		unitsByPath(t, RoleController, []string{"10.77.0.10:7443"}, "10.77.0.10:7443"),
		unitsByPath(t, RoleController, nil, ""),
		unitsByPath(t, RoleAgent, nil, ""),
	} {
		for path, text := range units {
			has := strings.Contains(text, "ExecStartPre")
			if want := path == "/etc/systemd/system/darkpanel-controller.service"; has != want {
				t.Errorf("%s: mentions ExecStartPre = %v, want %v", path, has, want)
			}
		}
	}
}
