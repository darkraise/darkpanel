package wireguard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/firewall"
	"github.com/darkraise/darkpanel/internal/modules/firewall/model"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
	"github.com/darkraise/darkpanel/internal/platform/wg"
)

const agentPID, controllerPID = 100, 200

// machine is a host with a public address on eth0. Its agent is connected to a
// controller elsewhere, somebody has an SSH session to it, and systemd runs the
// module's own commands for its units.
type machine struct {
	core.Units
	core.FileWriter
	*fakeKernel
	h       host
	env     core.Env
	journal strings.Builder

	sockets  []netstat.Socket
	ifaces   []netstat.Interface
	extra    []netstat.Route // IPv4 routes beside those of eth0
	docker   []dockerapi.Network
	noDocker bool
	rules    map[string]string // what UFW has, by id

	units      map[string]core.UnitState
	loaded     map[string]bool // the units whose files systemd has read
	broken     bool            // a unit does not start
	controller core.UnitState
	failWrite  error

	steps, dieAt int // the agent is killed after so many steps
}

type killed struct{}

func newMachine(t *testing.T) *machine {
	t.Helper()
	root := t.TempDir()
	m := &machine{units: map[string]core.UnitState{}, loaded: map[string]bool{}, rules: map[string]string{}, noDocker: true,
		controller: core.UnitState{LoadState: "not-found", ActiveState: "inactive"}}
	m.fakeKernel = &fakeKernel{t: t, dir: filepath.Join(root, recordDir), devices: map[string]wg.Device{}, now: time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)}
	for _, dir := range []string{core.UnitSetDir + "/multi-user.target.wants", filepath.Dir(recordDir), "sys/module/wireguard", "run/systemd/resolve", "proc/sys/kernel", "lib/modules/7.0.14"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	m.h = host{
		boot: boot{dir: m.dir, read: m.read, apply: m.apply, remove: m.remove, now: func() time.Time { return m.now }},
		root: root, list: m.list, cut: m.cut,
		sockets:    func() ([]netstat.Socket, error) { return m.sockets, nil },
		interfaces: func() ([]netstat.Interface, error) { return m.interfaces(), nil },
		addresses:  m.addresses, routes: m.routes, route: m.route, docker: m,
		held: m.held, admits: m.admits, pid: agentPID,
		controller: func() (string, error) { return "panel.example.net:8443", nil },
	}
	m.file("proc/sys/kernel/osrelease", "7.0.14\n")
	m.env = core.Env{HostID: testHost, Sealer: coretest.Sealer{}, Units: m, Files: m, Log: slog.New(slog.NewTextHandler(&m.journal, nil)), ControllerAddrs: []string{"198.51.100.10"}}
	m.ifaces = []netstat.Interface{
		{Name: "lo", MTU: 65536, Up: true, Loopback: true, Addrs: prefixes("127.0.0.1/8")},
		{Name: "eth0", MTU: 1500, Up: true, Addrs: prefixes("203.0.113.7/24")},
		{Name: "docker0", MTU: 1500, Up: true, Addrs: prefixes("172.17.0.1/16")},
	}
	m.sockets = []netstat.Socket{
		socket("tcp", "0.0.0.0:22", "", 1, "systemd"),
		socket("tcp", "203.0.113.7:22", "192.0.2.50:51000", 300, "sshd-session"),
		socket("tcp", "203.0.113.7:40000", "198.51.100.10:8443", agentPID, "darkpanel"),
	}
	return m
}

func prefixes(s ...string) []netip.Prefix {
	var out []netip.Prefix
	for _, p := range s {
		out = append(out, netip.MustParsePrefix(p))
	}
	return out
}

// socket is one of a process; without a far end it listens.
func socket(proto netstat.Proto, local, remote string, pid int, comm string) netstat.Socket {
	s := netstat.Socket{Proto: proto, Local: netip.MustParseAddrPort(local), State: netstat.StateListen}
	if proto == netstat.ProtoUDP {
		s.State = netstat.StateClose
	}
	if remote != "" {
		s.Remote, s.State = netip.MustParseAddrPort(remote), netstat.StateEstablished
	}
	if comm != "" {
		s.Processes = []netstat.Process{{PID: pid, Comm: comm}}
	}
	return s
}

func (m *machine) file(name, text string) {
	m.t.Helper()
	path := filepath.Join(m.h.root, name)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		m.t.Fatal(err)
	}
}

func (m *machine) interfaces() []netstat.Interface {
	out := slices.Clone(m.ifaces)
	for name, d := range m.devices {
		out = append(out, netstat.Interface{Name: name, MTU: d.MTU, Up: d.Up, Addrs: d.Addresses})
	}
	return out
}

func (m *machine) addresses() ([]netstat.Address, error) {
	var out []netstat.Address
	for _, i := range m.interfaces() {
		for _, a := range i.Addrs {
			out = append(out, netstat.Address{Iface: i.Name, Prefix: a})
		}
	}
	return out, nil
}

func (m *machine) routes(f netstat.Family) ([]netstat.Route, error) {
	if f != netstat.IPv4 {
		return nil, nil
	}
	out := []netstat.Route{{Type: "unicast", Dst: netip.MustParsePrefix("0.0.0.0/0"), Gateway: netip.MustParseAddr("203.0.113.1"), OutIface: "eth0"}}
	for _, i := range m.interfaces() {
		for _, a := range i.Addrs {
			out = append(out, netstat.Route{Type: "unicast", Dst: a.Masked(), OutIface: i.Name}, netstat.Route{Type: "local", Dst: netip.PrefixFrom(a.Addr(), 32), OutIface: i.Name})
		}
	}
	return append(out, m.extra...), nil
}

func (m *machine) route(q netstat.RouteQuery) (netstat.Route, error) {
	if q.Dst.Is6() {
		return netstat.Route{}, netstat.ErrNoRoute
	}
	for _, i := range m.interfaces() {
		for _, a := range i.Addrs {
			switch {
			case a.Addr() == q.Dst:
				return netstat.Route{Type: "local", OutIface: "lo"}, nil
			case a.Contains(q.Dst):
				return netstat.Route{OutIface: i.Name}, nil
			}
		}
	}
	return netstat.Route{OutIface: "eth0"}, nil
}

func (m *machine) ListNetworks(context.Context, dockerapi.Filters) ([]dockerapi.Network, error) {
	if m.noDocker {
		return nil, fmt.Errorf("%w: %w", dockerapi.ErrUnavailable, fs.ErrNotExist)
	}
	return m.docker, nil
}

func (m *machine) held(rules []model.Rule, _ string) (firewall.Held, error) {
	out := firewall.Held{Installed: true, Active: true, Rules: map[string]string{}}
	for _, r := range rules {
		out.Rules[r.ID] = firewall.RuleMissing
		if s, ok := m.rules[r.ID]; ok {
			out.Rules[r.ID] = s
		}
	}
	return out, nil
}

func (m *machine) admits(_ context.Context, _ core.Env, proto string, from netip.Addr, port uint16) (bool, error) {
	return proto == "udp" && from.IsValid() && port != 0, nil
}

// step counts what a change does to the host. The agent may be killed after it.
func (m *machine) step(err error) error {
	if m.steps++; err == nil && m.steps == m.dieAt {
		panic(killed{})
	}
	return err
}

func (m *machine) apply(c wg.Config) (bool, error) {
	changed, err := m.fakeKernel.apply(c)
	return changed, m.step(err)
}

func (m *machine) remove(name string) error { return m.step(m.fakeKernel.remove(name)) }

func (m *machine) WriteManaged(ctx context.Context, module, dir, name string, data []byte, mode fs.FileMode, uid, gid int) error {
	if module != ID || dir != recordDir || mode != 0o600 || uid != 0 || gid != 0 {
		m.t.Errorf("%s/%s is written for %s with mode %o of %d:%d", dir, name, module, mode, uid, gid)
	}
	if err := errors.Join(ctx.Err(), m.failWrite); err != nil {
		return err
	}
	return m.step(errors.Join(os.MkdirAll(m.dir, 0o700), os.WriteFile(filepath.Join(m.dir, name), data, mode)))
}

func (m *machine) RemoveManaged(ctx context.Context, _, _, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return m.step(gone(os.Remove(filepath.Join(m.dir, name))))
}

func gone(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

func (m *machine) unitFile(name string) string { return filepath.Join(m.h.root, core.UnitSetDir, name) }
func (m *machine) unitLink(name string) string {
	return filepath.Join(m.h.root, core.UnitSetDir, "multi-user.target.wants", name)
}

func (m *machine) WriteUnitInSet(_ context.Context, _, name string, data []byte) error {
	return m.step(os.WriteFile(m.unitFile(name), data, 0o600))
}

func (m *machine) RemoveUnitInSet(_ context.Context, _, name string) error {
	return m.step(gone(os.Remove(m.unitFile(name))))
}

func (m *machine) WriteDirFile(context.Context, string, string, string, []byte, fs.FileMode, int) error {
	return errors.ErrUnsupported
}
func (m *machine) RemoveDirFile(context.Context, string, string, string) error {
	return errors.ErrUnsupported
}

func (m *machine) State(_ context.Context, name string) (core.UnitState, error) {
	if name == controllerUnit {
		return m.controller, nil
	}
	if st, ok := m.units[name]; ok {
		return st, nil
	}
	return core.UnitState{LoadState: "not-found", ActiveState: "inactive", SubState: "dead"}, nil
}

func (m *machine) Reload(context.Context) error {
	files, err := os.ReadDir(filepath.Join(m.h.root, core.UnitSetDir))
	m.loaded = map[string]bool{}
	for _, f := range files {
		m.loaded[f.Name()] = true
	}
	return m.step(err)
}

func (m *machine) Enable(_ context.Context, names ...string) error {
	if !m.loaded[names[0]] {
		return errors.New("Unit file " + names[0] + " does not exist.")
	}
	return m.step(os.Symlink(m.unitFile(names[0]), m.unitLink(names[0])))
}

func (m *machine) Disable(_ context.Context, names ...string) error {
	if _, err := os.Stat(m.unitFile(names[0])); err != nil {
		return errors.New("Unit file " + names[0] + " does not exist.")
	}
	return m.step(gone(os.Remove(m.unitLink(names[0]))))
}

func (m *machine) network(unit string) string {
	return strings.TrimSuffix(strings.TrimPrefix(unit, unitPrefix), ".service")
}

func (m *machine) Start(ctx context.Context, name string) error {
	if !m.loaded[name] {
		return errors.New("Unit " + name + " not found.")
	}
	m.units[name] = core.UnitState{LoadState: "loaded", ActiveState: "active", SubState: "exited"}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	b := m.h.boot
	b.apply, b.remove = m.fakeKernel.apply, m.fakeKernel.remove
	if err := b.up(ctx, m.network(name), Host{ID: m.env.HostID, Sealer: m.env.Sealer, Log: m.env.Log}); err != nil || m.broken {
		m.units[name] = core.UnitState{LoadState: "loaded", ActiveState: "activating", SubState: "auto-restart"}
	}
	return m.step(nil)
}

func (m *machine) Stop(ctx context.Context, name string) error {
	if m.units[name].ActiveState == "active" {
		ctx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		b := m.h.boot
		b.remove = m.fakeKernel.remove
		if err := b.down(ctx, m.network(name), m.env.Log); err != nil {
			m.t.Errorf("the unit does not stop: %v", err)
		}
	}
	delete(m.units, name)
	return m.step(nil)
}

func (m *machine) ResetFailed(context.Context, string) error { return nil }

// change plans an input, applies it and verifies it, as the engine does. It
// reports whether the plan had anything to do.
func change[In, Out any](m *machine, h core.Mutator[In, Out], in In) (diff string, out Out, err error) {
	plan, err := h.Plan(m.t.Context(), m.env, in)
	if err != nil {
		return "", out, err
	}
	for _, l := range plan.Diff {
		diff += l.Op + " " + l.Text + "\n"
	}
	if again, err := h.Plan(m.t.Context(), m.env, in); err != nil || again.StateHash != plan.StateHash {
		m.t.Errorf("the plan does not hold: %v", err)
	}
	if out, err = h.Apply(m.t.Context(), m.env, in); err == nil {
		err = h.Verify(m.t.Context(), m.env, in, out)
	}
	return diff, out, err
}

// killedAt runs the change with an agent that is killed after its nth step, and
// reports whether it came to that.
func killedAt[In, Out any](m *machine, h core.Mutator[In, Out], in In, n int) (killedThere bool) {
	m.steps, m.dieAt = 0, n
	defer func() {
		m.dieAt = 0
		if r := recover(); r != nil {
			if _, ok := r.(killed); !ok {
				panic(r)
			}
			killedThere = true
		}
	}()
	if _, _, err := change(m, h, in); err != nil {
		m.t.Fatalf("a change that nobody killed: %v", err)
	}
	return false
}

func (m *machine) set(in mesh.InterfaceApplyInput) (string, error) {
	diff, _, err := change(m, interfaceApply{m.h}, in)
	return diff, err
}

func (m *machine) drop() (string, error) {
	diff, _, err := change(m, interfaceRemove{m.h}, mesh.InterfaceRemoveInput{Network: testNetwork, Name: "office"})
	return diff, err
}

func (m *machine) status() mesh.HostStatus {
	m.t.Helper()
	s, err := hostStatus{m.h}.Read(m.t.Context(), m.env, mesh.NoInput{})
	if err != nil {
		m.t.Fatal(err)
	}
	return s
}

func (m *machine) check(in mesh.HostCheckInput) mesh.HostCheck {
	m.t.Helper()
	c, err := hostCheck{m.h}.Read(m.t.Context(), m.env, in)
	if err != nil {
		m.t.Fatal(err)
	}
	return c
}

// record is what the host has written down of the network office.
func (m *machine) record() record {
	m.t.Helper()
	b, err := os.ReadFile(filepath.Join(m.dir, recordFile("office")))
	if err != nil {
		m.t.Fatal(err)
	}
	r, err := readRecord("office", b)
	if err != nil {
		m.t.Fatal(err)
	}
	return r
}

// left names what the host still has of networks.
func (m *machine) left() []string {
	var out []string
	for _, pattern := range []string{filepath.Join(m.dir, "*"), m.unitFile(unitPrefix + "*"), m.unitLink("*")} {
		found, err := filepath.Glob(pattern)
		if err != nil {
			m.t.Fatal(err)
		}
		out = append(out, found...)
	}
	names, _ := m.list()
	return append(out, names...)
}

// wantedOffice is the input for a network with a host that has an address and a
// device.
func wantedOffice(t *testing.T) mesh.InterfaceApplyInput {
	t.Helper()
	r, _ := office(t)
	return mesh.InterfaceApplyInput{Network: r.Network, Name: r.Name, Revision: r.Revision, Address: r.Address, Port: r.Port, MTU: r.MTU, Peers: r.Peers}
}

// member is a machine in the network office.
func member(t *testing.T) (*machine, mesh.InterfaceApplyInput) {
	t.Helper()
	m, in := newMachine(t), wantedOffice(t)
	if _, err := m.set(in); err != nil {
		t.Fatal(err)
	}
	return m, in
}

// refusal checks the code and the text of an error for people.
func refusal(t *testing.T, what string, err error, code errcode.Code, text string) {
	t.Helper()
	if e := errcode.From(err); err == nil || e.Code != code || !strings.Contains(e.Detail, text) {
		t.Errorf("%s: %v, want %s with %q", what, err, code, text)
	}
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
