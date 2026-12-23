//go:build harness

package harness

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
)

// dnftUnitLog is the log of a watch from start on: every target tried each half
// second until the seconds are over, and answered where it should be. spoil may
// change what came of a try.
func dnftUnitLog(start time.Time, seconds int, spoil func(target int, after time.Duration, ok bool) bool) string {
	var b strings.Builder
	for n := range 2 * seconds {
		after := time.Duration(n) * 500 * time.Millisecond
		for i, g := range dnftTargets {
			result := "fail"
			if spoil(i, after, g.allowed) {
				result = "ok"
			}
			fmt.Fprintf(&b, "%d %s %d\n", i, result, start.Add(after).UnixNano())
		}
	}
	return b.String()
}

func TestM14DockerNFTUnitJudge(t *testing.T) {
	start := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	events := []dnftEvent{{at: start.Add(5 * time.Second), what: "Docker restarts"}, {at: start.Add(8 * time.Second), what: "Docker is back"}}
	asIs := func(_ int, _ time.Duration, ok bool) bool { return ok }
	for _, c := range []struct {
		name    string
		log     string
		silence time.Duration
		report  string
		want    string // in the error; "" accepts
	}{
		{"as it should be", dnftUnitLog(start, 30, asIs), 500 * time.Millisecond, "the port without a rule, IPv6: 0 of 60 tries answered", ""},
		{"a silence", dnftUnitLog(start, 30, func(_ int, after time.Duration, ok bool) bool {
			return ok && (after < 6*time.Second || after >= 16*time.Second)
		}), 10500 * time.Millisecond, `the port with a rule, IPv4: 40 of 60 tries answered, none for 10.5 s from 10:00:05.500, 0.5 s after "Docker restarts" on`, ""},
		{"a silence at the end", dnftUnitLog(start, 30, func(_ int, after time.Duration, ok bool) bool { return ok && after < 10*time.Second }), 20 * time.Second,
			`none for 20.0 s from 10:00:09.500, 1.5 s after "Docker is back" on`, ""},
		{"a leak", dnftUnitLog(start, 30, func(i int, after time.Duration, ok bool) bool {
			return ok || i == 2 && after >= 9*time.Second && after < 11*time.Second
		}), 500 * time.Millisecond, "", `open that should not be: the port with a rule from the denied source, IPv4: 4 of 60 tries answered, the first at 10:00:09.000, 1.0 s after "Docker is back", the last at 10:00:10.500, 2.5 s after "Docker is back"`},
		{"hardly tried", dnftUnitLog(start, 9, asIs), 500 * time.Millisecond, "", "the port without a rule, IPv4 was tried 18 times, want 20 at least"},
		{"never tried", "", 0, "", "the port with a rule from the denied source, IPv6 was tried 0 times"},
		{"half a line", dnftUnitLog(start, 30, asIs) + "3 o", 0, "", "malformed"},
	} {
		report, silence, err := dnftJudge(c.log, events)
		if silence != c.silence || !strings.Contains(report, c.report) || (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: silent for %s, error %v, report\n%s\nwant %s, %q and %q", c.name, silence, err, report, c.silence, c.want, c.report)
		}
	}
}

// TestM14DockerNFTUnitWatchScript runs the script of a watch on this machine:
// its log has to tell a port that answers from one that does not, and a source
// address that is not there from both.
func TestM14DockerNFTUnitWatchScript(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("no python3")
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	shut, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_ = shut.Close()
	port := func(l net.Listener) string { return strconv.Itoa(l.Addr().(*net.TCPAddr).Port) }
	log := filepath.Join(t.TempDir(), "log")
	ctx, cancel := context.WithCancel(t.Context())
	cmd := exec.CommandContext(ctx, python, "-c", dnftWatchScript, log, "127.0.0.1,127.0.0.1,"+port(l), "127.0.0.2,127.0.0.1,"+port(shut), "192.0.2.1,127.0.0.1,"+port(l)) //nolint:gosec // G204: the test's own script
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); _ = cmd.Wait() }()
	err = eventually(t.Context(), 20*time.Second, func(context.Context) error {
		out, err := os.ReadFile(log) //nolint:gosec // G304: a file of the test
		if err != nil {
			return err
		}
		if err := m3dxTrafficProbed(string(out), []uint16{0, 1}, 5); err != nil {
			return err
		}
		tries, err := m3dxTrafficParse(string(out))
		if err != nil {
			return err
		}
		count, answered := m3dxTrafficCount(tries)
		if answered[0] != count[0] || answered[1] != 0 || count[2] != 0 {
			t.Errorf("%d of %d tries at an open port answered, %d of %d at a closed one, and %d made from an address that is not there", answered[0], count[0], answered[1], count[1], count[2])
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestM14DockerNFTUnitUFW: what docker-proxy serves may be reached while UFW is away,
// has to be while it is off, and is a leak at any other time. What is forwarded is a
// leak even then.
func TestM14DockerNFTUnitUFW(t *testing.T) {
	start := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return start.Add(time.Duration(s) * time.Second) }
	events := []dnftEvent{{at(5), "ufw reload", dnftUFWLoads}, {at(6), "it is over", dnftUFWOn}, {at(10), "UFW is off", dnftUFWIsOff}, {at(15), "UFW is on", dnftUFWOn}}
	forwarded, served := len(dnftTargets)-2, len(dnftTargets)-1
	in := func(target, from, to int) func(int, time.Duration, bool) bool {
		return func(i int, after time.Duration, ok bool) bool {
			return ok || i == target && after >= time.Duration(from)*time.Second && after < time.Duration(to)*time.Second
		}
	}
	for _, c := range []struct {
		name  string
		spoil func(int, time.Duration, bool) bool
		want  string
	}{
		{"served while UFW is off", in(served, 10, 15), ""},
		{"served from the reload on", in(served, 5, 15), "0 s after \"it is over\""},
		{"served after UFW is on", in(served, 10, 16), "0.0 s after \"UFW is on\""},
		{"never reached", in(served, 0, 0), "not reached while UFW was off"},
		{"forwarded while UFW is off", func(i int, after time.Duration, ok bool) bool {
			return in(served, 10, 15)(i, after, ok) || in(forwarded, 11, 12)(i, after, ok)
		}, "the port on a network without IPv6, IPv4: 2 of 60 tries answered"},
	} {
		report, _, err := dnftJudge(dnftUnitLog(start, 30, c.spoil), events)
		if (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q, report\n%s", c.name, err, c.want, report)
		}
	}
}

func TestM14DockerNFTUnitUnguarded(t *testing.T) {
	status := func(published string, protected bool) (st dnftStatus) {
		st.Available, st.Backend.Published = true, published
		st.Networks = append(st.Networks, m3dDockNetwork{Name: "bridge", Protected: protected})
		return st
	}
	if err := dnftUnguarded(status("open", false)); err != nil {
		t.Error(err)
	}
	for name, st := range map[string]dnftStatus{"Darkpanel decides": status("darkpanel", false), "a protected network": status("open", true), "nothing is known": {}} {
		if dnftUnguarded(st) == nil {
			t.Errorf("%s: passed", name)
		}
	}
}

func TestM14DockerNFTUnitHolds(t *testing.T) {
	rule := func(f fwstate.Family) string { return strings.Split(string(dockerfw.MarkBlock(f)), "\n")[1] }
	state := func(backend string) string {
		lines := []string{`/etc/default/ufw: DEFAULT_FORWARD_POLICY="DROP"`, "/etc/ufw/after.rules: *filter", "unit: not-found"}
		for _, p := range dnftAllParts {
			if p.of(backend) {
				lines = append(lines, p.line+"and more")
			}
		}
		return strings.Join(lines, "\n")
	}
	for _, c := range []struct {
		name, state, routed string
		backends            []string
		want                string // in the error; "" accepts
	}{
		{"nftables", state(dnftNFT), "DROP", []string{dnftNFT}, ""},
		{"iptables", state(dnftIPT), "DROP", []string{dnftIPT}, ""},
		{"neither", state(""), "DROP", nil, ""},
		{"prepared", state(dnftIPT) + "\n" + state(dnftNext), "DROP", []string{dnftIPT, dnftNext}, ""},
		{"prepared, and UFW lets the mark pass already", state(dnftIPT) + "\n" + state(dnftNFT), "DROP", []string{dnftIPT, dnftNext}, `lacks [], and it has ["the mark line in after.rules"`},
		{"no mark line", strings.Replace(state(dnftNFT), "ip6tables: "+rule(fwstate.V6), "ip6tables: -A ufw6-after-forward -j RETURN", 1), "DROP", []string{dnftNFT}, `lacks ["the loaded mark line for IPv6"], and it has [] beside it`},
		{"the unit is left", strings.Replace(state(""), "unit: not-found", "unit: enabled", 1), "DROP", nil, `lacks [], and it has ["the unit's link"] beside it`},
		{"the block is left", state(dnftNFT) + "\niptables: -A darkpanel-docker-deny -j DROP", "DROP", []string{dnftNFT}, `it has ["the loaded block for IPv4"] beside it`},
		{"another default", state(dnftNFT), "ACCEPT", []string{dnftNFT}, "DEFAULT_FORWARD_POLICY"},
	} {
		if err := dnftHolds(c.state, c.routed, c.backends...); (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
	for _, line := range []string{"/etc/ufw/after.rules: -A ufw-after-forward -m mark --mark 0x1000000/0x1000000 -j ACCEPT", "ip6tables: -A ufw6-after-forward -m mark --mark 0x1000000/0x1000000 -j ACCEPT"} {
		if !slices.ContainsFunc(dnftAllParts, func(p dnftPart) bool { return p.line == line }) {
			t.Errorf("no part is told by %q", line)
		}
	}
}

func TestM14DockerNFTUnitHealthy(t *testing.T) {
	good := func(backend string) dnftStatus {
		var st dnftStatus
		st.Enabled, st.Health, st.Backend.Strategy, st.Backend.Next = true, "ok", backend, backend
		if backend == dnftNFT {
			st.Backend.Table, st.Backend.Published = "loaded", "darkpanel"
		}
		return st
	}
	for _, backend := range []string{dnftIPT, dnftNFT} {
		if err := dnftHealthy(backend)(good(backend)); err != nil {
			t.Errorf("healthy on %s: %v", backend, err)
		}
	}
	for name, spoil := range map[string]func(st *dnftStatus){
		"off":                  func(st *dnftStatus) { st.Enabled = false },
		"degraded":             func(st *dnftStatus) { st.Health = "degraded" },
		"on the other backend": func(st *dnftStatus) { st.Backend.Strategy = dnftIPT },
		"the other one next":   func(st *dnftStatus) { st.Backend.Next = dnftIPT },
		"without the table":    func(st *dnftStatus) { st.Backend.Table = "missing" },
		"open":                 func(st *dnftStatus) { st.Backend.Published = "open" },
	} {
		st := good(dnftNFT)
		spoil(&st)
		if dnftHealthy(dnftNFT)(st) == nil {
			t.Errorf("%s: passed", name)
		}
	}
	if st := good(dnftNFT); dnftHealthy(dnftIPT)(st) == nil {
		t.Error("a host on nftables passed for one on iptables")
	}
}

// TestM14DockerNFTUnitScripts has bash read the scripts that run on the hosts.
func TestM14DockerNFTUnitScripts(t *testing.T) {
	for name, script := range map[string]string{"state": dnftState, "look": dnftLook, "journal": fmt.Sprintf(dnftJournal, 60)} {
		if out, err := exec.Command("bash", "-n", "-c", script).CombinedOutput(); err != nil { //nolint:gosec // G204: the test's own scripts
			t.Errorf("%s: %v\n%s", name, err, out)
		}
	}
}
