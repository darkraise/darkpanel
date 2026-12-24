package install

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/controller/listen"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/platform"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
	"github.com/darkraise/darkpanel/internal/transport"
)

// fakeSystemd is a platform.Systemd that records every call except State and
// List as "<Method> <units...>" and keeps unit states. A unit it was never
// told about is loaded and inactive; one in missing is not-found.
type fakeSystemd struct {
	mu      sync.Mutex
	calls   []string
	states  map[string]platform.UnitState
	missing map[string]bool
	stuck   map[string]bool  // units that stay active when stopped
	fail    map[string]error // by method name, or by "<Method> <unit>" for one unit
	// patterns is the pattern of every List call, in order; List records
	// nothing in calls, so tests that compare calls exactly are unaffected.
	patterns []string
}

var _ platform.Systemd = (*fakeSystemd)(nil)

func newFakeSystemd() *fakeSystemd {
	return &fakeSystemd{states: map[string]platform.UnitState{}, missing: map[string]bool{}, stuck: map[string]bool{},
		fail: map[string]error{}}
}

func (f *fakeSystemd) record(method string, units []string, active string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, strings.TrimSpace(method+" "+strings.Join(units, " ")))
	if err := f.fail[method]; err != nil {
		return err
	}
	for _, u := range units {
		if err := f.fail[method+" "+u]; err != nil {
			return err
		}
	}
	if active != "" {
		for _, u := range units {
			if active != "inactive" || !f.stuck[u] {
				f.states[u] = platform.UnitState{LoadState: "loaded", ActiveState: active}
			}
		}
	}
	return nil
}

func (f *fakeSystemd) setState(unit, active string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.states[unit] = platform.UnitState{LoadState: "loaded", ActiveState: active}
}

func (f *fakeSystemd) failOn(method string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err == nil {
		delete(f.fail, method)
		return
	}
	f.fail[method] = err
}

func (f *fakeSystemd) recorded() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

func (f *fakeSystemd) StartTransientService(_ context.Context, name string, _ platform.TransientService) error {
	return f.record("StartTransientService", []string{name}, "active")
}

func (f *fakeSystemd) StartTransientTimer(_ context.Context, name string, _ platform.TransientTimer) error {
	return f.record("StartTransientTimer", []string{name}, "active")
}

func (f *fakeSystemd) Start(_ context.Context, unit string) error {
	return f.record("Start", []string{unit}, "active")
}

// Stop leaves a failed unit failed, as systemd does.
func (f *fakeSystemd) Stop(ctx context.Context, unit string) error {
	if st, err := f.State(ctx, unit); err == nil && st.ActiveState == "failed" {
		return f.record("Stop", []string{unit}, "")
	}
	return f.record("Stop", []string{unit}, "inactive")
}

func (f *fakeSystemd) Restart(_ context.Context, unit string) error {
	return f.record("Restart", []string{unit}, "active")
}

func (f *fakeSystemd) Kill(_ context.Context, unit string, _ syscall.Signal) error {
	return f.record("Kill", []string{unit}, "")
}

// ResetFailed leaves a unit that has not failed as it is, as systemd does.
func (f *fakeSystemd) ResetFailed(ctx context.Context, unit string) error {
	st, err := f.State(ctx, unit)
	if err == nil && st.ActiveState == "failed" {
		return f.record("ResetFailed", []string{unit}, "inactive")
	}
	return f.record("ResetFailed", []string{unit}, "")
}

func (f *fakeSystemd) Enable(_ context.Context, unitFiles ...string) error {
	return f.record("Enable", unitFiles, "")
}

func (f *fakeSystemd) Disable(_ context.Context, unitFiles ...string) error {
	return f.record("Disable", unitFiles, "")
}

func (f *fakeSystemd) Reload(context.Context) error { return f.record("Reload", nil, "") }

func (f *fakeSystemd) State(_ context.Context, unit string) (platform.UnitState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.fail["State"]; err != nil {
		return platform.UnitState{}, err
	}
	if f.missing[unit] {
		return platform.UnitState{LoadState: "not-found", ActiveState: "inactive", SubState: "dead"}, nil
	}
	if st, ok := f.states[unit]; ok {
		return st, nil
	}
	return platform.UnitState{LoadState: "loaded", ActiveState: "inactive", SubState: "dead"}, nil
}

// List appends pattern to patterns and lists, sorted by name, every unit a
// job or setState made known whose name matches pattern; it records no call.
func (f *fakeSystemd) List(_ context.Context, pattern string) ([]platform.UnitStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.patterns = append(f.patterns, pattern)
	var out []platform.UnitStatus
	for name, st := range f.states {
		if ok, err := path.Match(pattern, name); err != nil {
			return nil, err
		} else if ok && !f.missing[name] {
			out = append(out, platform.UnitStatus{Name: name, UnitState: st})
		}
	}
	slices.SortFunc(out, func(a, b platform.UnitStatus) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// fakeUsers is a user database in memory.
type fakeUsers struct {
	mu    sync.Mutex
	users map[string][2]int
}

func (u *fakeUsers) Lookup(name string) (int, int, bool, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	ids, ok := u.users[name]
	return ids[0], ids[1], ok, nil
}

// fakeRunner records every command, runs useradd and userdel against users
// and answers journalctl with journal. exit makes every command exit with
// that status.
type fakeRunner struct {
	mu    sync.Mutex
	users *fakeUsers
	cmds  []string
	exit  int
	// journal is what journalctl prints; it is not recorded in cmds.
	journal string
	onRun   func(cmd string) // called with each command before it is recorded
}

func (r *fakeRunner) Run(_ context.Context, cmd core.Cmd) (core.CmdResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if cmd.Path == platform.JournalctlPath {
		return core.CmdResult{Stdout: []byte(r.journal)}, nil
	}
	line := strings.Join(append([]string{cmd.Path}, cmd.Args...), " ")
	if r.onRun != nil {
		r.onRun(line)
	}
	r.cmds = append(r.cmds, line)
	if r.exit != 0 {
		return core.CmdResult{ExitCode: r.exit, Stderr: []byte("refused\n")}, nil
	}
	name := cmd.Args[len(cmd.Args)-1]
	r.users.mu.Lock()
	defer r.users.mu.Unlock()
	switch cmd.Path {
	case "/usr/sbin/useradd":
		r.users.users[name] = [2]int{990, 990}
	case "/usr/sbin/userdel":
		delete(r.users.users, name)
	}
	return core.CmdResult{}, nil
}

func (r *fakeRunner) commands() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.cmds)
}

// fakeController is the local controller: healthy from its unhealthy-th
// call to Healthy on, and issuing token on EnrollLocal.
type fakeController struct {
	mu        sync.Mutex
	unhealthy int
	health    int
	enrolls   int
}

func (c *fakeController) Healthy(context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.health++
	if c.health <= c.unhealthy {
		return os.ErrDeadlineExceeded
	}
	return nil
}

func (c *fakeController) EnrollLocal(context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.enrolls++
	return "dpe1.local", nil
}

// fakeAgent answers Check with check and, on Enroll, saves a credential
// generation the way the agent does: gen-1 and the current symlink.
type fakeAgent struct {
	mu        sync.Mutex
	layout    Layout
	check     CheckResult
	enrollErr error
	tokens    []string
}

func (a *fakeAgent) Check(context.Context) (CheckResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.check, nil
}

func (a *fakeAgent) Enroll(_ context.Context, token string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.tokens = append(a.tokens, token)
	if a.enrollErr != nil {
		return a.enrollErr
	}
	dir := a.layout.Paths.AgentTLSDir
	if err := os.MkdirAll(filepath.Join(dir, "gen-1"), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "gen-1", "agent.crt"), []byte("cert\n"), 0o600); err != nil {
		return err
	}
	_ = os.Remove(a.layout.Paths.AgentTLSCurrent())
	return os.Symlink("gen-1", a.layout.Paths.AgentTLSCurrent())
}

// chowns records every Chown call; the tests run without root.
type chowns struct {
	mu     sync.Mutex
	owners map[string][2]int
}

func (c *chowns) chown(path string, uid, gid int) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.owners[path] = [2]int{uid, gid}
	return nil
}

func (c *chowns) of(path string) ([2]int, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ids, ok := c.owners[path]
	return ids, ok
}

// testHost is one fake host with every dependency of Install and
// PlanUninstall.
type testHost struct {
	layout     Layout
	systemd    *fakeSystemd
	users      *fakeUsers
	runner     *fakeRunner
	controller *fakeController
	agent      *fakeAgent
	tailnet    *ijTailnet
	chowns     *chowns
	clock      *coretest.FakeClock
	out        *bytes.Buffer
	addrs      *fakeAddrs
}

// fakeAddrs are the addresses of a host: who listens where, the ones it
// lacks, and those of its Tailscale interface.
type fakeAddrs struct {
	listeners map[string]netstat.Process // by address, such as 127.0.0.1:8080
	missing   []string
	tailscale []netip.Addr
}

type closedListener struct{ net.Listener }

func (closedListener) Close() error { return nil }

func (a *fakeAddrs) bind(_ context.Context, e listen.Endpoint) (net.Listener, error) {
	any4 := netip.AddrPortFrom(netip.IPv4Unspecified(), e.Addr.Port())
	for _, addr := range []netip.AddrPort{e.Addr, any4} {
		if _, taken := a.listeners[addr.String()]; taken {
			return nil, fmt.Errorf("listen: bind %s: %w", e.URL(), syscall.EADDRINUSE)
		}
	}
	if slices.Contains(a.missing, e.Addr.Addr().String()) {
		return nil, fmt.Errorf("listen: bind %s: %w", e.URL(), syscall.EADDRNOTAVAIL)
	}
	return closedListener{}, nil
}

func (a *fakeAddrs) sockets() ([]netstat.Socket, error) {
	var out []netstat.Socket
	for addr, p := range a.listeners {
		s := netstat.Socket{Proto: netstat.ProtoTCP, State: netstat.StateListen, Local: netip.MustParseAddrPort(addr)}
		if p.PID != 0 {
			s.Processes = []netstat.Process{p}
		}
		out = append(out, s)
	}
	return out, nil
}

func (a *fakeAddrs) interfaces(string) ([]netip.Addr, bool, error) {
	return a.tailscale, len(a.tailscale) > 0, nil
}

var installTime = time.Date(2026, 10, 20, 9, 0, 0, 0, time.UTC)

func newTestHost(t *testing.T) *testHost {
	t.Helper()
	l := Rooted(t.TempDir())
	users := &fakeUsers{users: map[string][2]int{}}
	agent := &fakeAgent{layout: l, check: CheckAccepted}
	return &testHost{
		layout:     l,
		systemd:    newFakeSystemd(),
		users:      users,
		runner:     &fakeRunner{users: users},
		controller: &fakeController{},
		agent:      agent,
		tailnet:    &ijTailnet{agent: agent},
		chowns:     &chowns{owners: map[string][2]int{}},
		clock:      coretest.NewFakeClock(installTime),
		out:        &bytes.Buffer{},
		addrs:      &fakeAddrs{listeners: map[string]netstat.Process{}},
	}
}

// config is an install of role on h.
func (h *testHost) config(role Role) Config {
	return Config{
		Layout: h.layout, Role: role, BinaryVersion: "0.2.0", Systemd: h.systemd, Exec: h.runner, Users: h.users,
		Controller: h.controller, Agent: h.agent, Tailnet: h.tailnet, Clock: h.clock, Out: h.out, Chown: h.chowns.chown,
		PollInterval: time.Millisecond, HealthTimeout: time.Second,
		Bind: h.addrs.bind, Interfaces: h.addrs.interfaces, Sockets: h.addrs.sockets,
	}
}

// ijKey is the tailnet auth key the bundles of these tests carry.
const ijKey = "tskey-auth-kIjTest1CNTRL-0123456789abcdefghij"

// ijToken is a well-formed enrollment token whose address is a tailnet address.
func ijToken() transport.Token {
	return transport.Token{
		Address:       "100.64.0.9:7443",
		Fingerprint:   strings.Repeat("ab", 32),
		ControllerSAN: transport.ControllerURI("01J0IJCONTROLLER"),
		HostID:        "01J0IJHOST",
		Secret:        base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{7}, 16)),
	}
}

// ijBundle is the dpb2 bootstrap bundle of ijToken and the auth key key.
func ijBundle(key string) string {
	return transport.Bundle{Token: ijToken(), TailnetKey: key, ControllerTailnetAddr: "100.64.0.9:7443"}.String()
}

var _ TailnetJoiner = (*ijTailnet)(nil)

// ijTailnet is the tailnet joiner: it records the auth keys it is given and how many enrollments the agent had
// made when each join ran, and fails with err when that is set.
type ijTailnet struct {
	mu       sync.Mutex
	agent    *fakeAgent
	err      error
	keys     []string
	enrolled []int
}

func (j *ijTailnet) Join(_ context.Context, authKey string) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.keys = append(j.keys, authKey)
	j.agent.mu.Lock()
	j.enrolled = append(j.enrolled, len(j.agent.tokens))
	j.agent.mu.Unlock()
	return j.err
}

func (*fakeRunner) Stream(context.Context, string, []string, func([]byte) error) error {
	return errors.New("fakeRunner: Stream is not faked")
}

func (*fakeRunner) Pipe(context.Context, core.Cmd, io.Reader, io.Writer) error {
	return errors.New("fakeRunner: Pipe is not faked")
}
