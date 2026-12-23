package wireguard

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
	"github.com/darkraise/darkpanel/internal/platform/wg"
)

// TestApplyCutOff: whatever a change had done when the agent was killed, the
// host says what is missing, and the next change completes it.
func TestApplyCutOff(t *testing.T) {
	for name, tt := range map[string]struct {
		member bool
		change func(m *machine, in *mesh.InterfaceApplyInput)
	}{
		"a new network": {false, func(*machine, *mesh.InterfaceApplyInput) {}},
		"another key, port and peer": {true, func(m *machine, in *mesh.InterfaceApplyInput) {
			_, key := newKey(m.t)
			in.Revision, in.RetireKey, in.Port, in.MTU = "77aa", m.record().PublicKey, 51821, 1380
			in.Peers = []mesh.InterfacePeer{in.Peers[0], {Name: "laptop", PublicKey: key, Address: netip.MustParseAddr("10.83.7.131")}}
		}},
		"an interface that is gone": {true, func(m *machine, _ *mesh.InterfaceApplyInput) {
			if err := m.Stop(m.t.Context(), unitName("office")); err != nil {
				m.t.Fatal(err)
			}
		}},
	} {
		for n := 1; ; n++ {
			m, in := newMachine(t), wantedOffice(t)
			if tt.member {
				if _, err := m.set(in); err != nil {
					t.Fatal(err)
				}
			}
			tt.change(m, &in)
			m.rules[mesh.RuleID(testNetwork, mesh.KindPort)] = mesh.RuleHeld
			if !killedAt(m, interfaceApply{m.h}, in, n) {
				if n < 3 {
					t.Errorf("%s: only %d steps", name, n-1)
				}
				break
			}
			s := m.status().Networks
			complete := len(s) == 1 && s[0].State == mesh.InterfaceUp && s[0].BootUnit && s[0].Revision == in.Revision
			diff, err := m.set(in)
			if err != nil {
				t.Errorf("%s, killed after step %d: the next change: %v", name, n, err)
				continue
			}
			if complete != (diff == "") {
				t.Errorf("%s, killed after step %d: the host says %+v, and the next change does\n%s", name, n, s, diff)
			}
			if again, err := m.set(in); err != nil || again != "" {
				t.Errorf("%s, killed after step %d: the change after that does %q, %v", name, n, again, err)
			}
			r, age := m.record(), (*int64)(nil)
			want := mesh.HostStatus{
				Addresses: []mesh.HostAddress{{Interface: "eth0", Address: netip.MustParsePrefix("203.0.113.7/24"), MTU: 1500, Default: true}}, Families: []string{"ipv4"},
				Docker: mesh.DockerAbsent, Firewall: mesh.FirewallState{Installed: true, Active: true}, StrayRules: []mesh.StrayRule{}, Unmanaged: []mesh.Unmanaged{},
				Networks: []mesh.NetworkStatus{{Network: testNetwork, Name: "office", Revision: in.Revision, PublicKey: r.PublicKey, Address: in.Address, Port: in.Port, MTU: in.MTU,
					State: mesh.InterfaceUp, BootUnit: true, HasUnit: true, PathMTU: 1500, PortOpen: mesh.PortYes, Rules: mesh.RuleStates{Port: mesh.RuleHeld, Hosts: mesh.RuleMissing, Devices: mesh.RuleMissing},
					Peers: []mesh.PeerStatus{{PublicKey: in.Peers[0].PublicKey, Endpoint: in.Peers[0].Endpoint, HandshakeAge: age}, {PublicKey: in.Peers[1].PublicKey, HandshakeAge: age}}}},
			}
			if got := m.status(); !reflect.DeepEqual(got, want) || r.PublicKey == in.RetireKey {
				t.Errorf("%s, killed after step %d: at last the host says\n%s\nwant\n%s", name, n, asJSON(t, got), asJSON(t, want))
			}
		}
	}
}

type brokenSealer struct{ core.Sealer }

func (brokenSealer) Seal(string, []byte) ([]byte, error) { return nil, errors.New("fake: no seal") }

// TestApplyPutsBack: a change that fails before the unit's turn leaves record
// and interface as they were, also when its time was over.
func TestApplyPutsBack(t *testing.T) {
	for name, fail := range map[string]func(m *machine, stop func()){
		"no key can be made":        func(m *machine, _ func()) { m.env.Sealer = brokenSealer{m.env.Sealer} },
		"no record can be written":  func(m *machine, _ func()) { m.failWrite = unix.ENOSPC },
		"the port is taken":         func(m *machine, _ func()) { m.taken = 51821 },
		"the time is over":          func(m *machine, stop func()) { m.during = stop },
		"the time was over earlier": func(_ *machine, stop func()) { stop() },
	} {
		for _, there := range []bool{false, true} {
			m, in := newMachine(t), wantedOffice(t)
			var before wg.Device
			var file []byte
			if there {
				if _, err := m.set(in); err != nil {
					t.Fatal(err)
				}
				file, before = encode(t, m.record()), m.devices["wg-office"]
				in.RetireKey = m.record().PublicKey
			}
			in.Revision, in.Port = "77aa", 51821
			in.Peers = slices.Clone(in.Peers)
			in.Peers[0].Endpoint = netip.MustParseAddrPort("203.0.113.99:51820")
			units := asJSON(t, m.units)
			ctx, stop := context.WithCancel(t.Context())
			fail(m, stop)
			if _, err := (interfaceApply{m.h}).Apply(ctx, m.env, in); err == nil {
				t.Errorf("%s: the change went through", name)
			}
			stop()
			if !there {
				if left := m.left(); len(left) != 0 {
					t.Errorf("%s: a network that was not there leaves %q", name, left)
				}
				continue
			}
			if got := encode(t, m.record()); string(got) != string(file) {
				t.Errorf("%s: the record is\n%s\nand was\n%s", name, got, file)
			}
			if got := m.devices["wg-office"]; !reflect.DeepEqual(got, before) || asJSON(t, m.units) != units {
				t.Errorf("%s: the interface is\n%+v\nand was\n%+v", name, got, before)
			}
		}
	}
}

// TestUnitFails: the interface is what was asked for, so it stays when only its
// unit does not start.
func TestUnitFails(t *testing.T) {
	m, in := newMachine(t), wantedOffice(t)
	m.broken = true
	_, err := m.set(in)
	refusal(t, "a unit that does not start", err, errcode.Unavailable, "darkpanel-wg-office.service did not start and is activating (auto-restart)")
	if s := m.status().Networks; len(s) != 1 || s[0].State != mesh.InterfaceUp || s[0].BootUnit || !s[0].HasUnit {
		t.Errorf("the host says %+v, want the interface up and a unit that does not run", s)
	}
	m.broken = false
	if diff, err := m.set(in); err != nil || diff != "+ darkpanel-wg-office.service, which brings wg-office up at boot\n" || !m.status().Networks[0].BootUnit {
		t.Errorf("the next change does %q, %v", diff, err)
	}
}

// TestPortInUse: a port that somebody has is refused with his name. When it is
// taken after the plan the change fails and leaves nothing.
func TestPortInUse(t *testing.T) {
	dnsmasq, kernel := socket("udp", "0.0.0.0:51820", "", 400, "dnsmasq"), socket("udp", "0.0.0.0:51820", "", 0, "")
	wg0 := wg.Device{Name: "wg0", Port: 51820, Up: true, Addresses: prefixes("10.9.0.1/24")}
	for _, tt := range []struct {
		name   string
		socket netstat.Socket
		byHand bool // wg0 is there
		want   string
	}{
		{"a program", dnsmasq, false, "51820/udp is in use by dnsmasq"},
		{"an interface made by hand", kernel, true, "51820/udp is in use by the WireGuard interface wg0"},
		{"nobody knows what", kernel, false, "51820/udp is in use"},
	} {
		m, in := newMachine(t), wantedOffice(t)
		take := func() {
			m.sockets = append(m.sockets, tt.socket)
			if tt.byHand {
				m.devices["wg0"] = wg0
			}
		}
		take()
		_, err := interfaceApply{m.h}.Plan(t.Context(), m.env, in)
		refusal(t, tt.name, err, errcode.WireGuardPortInUse, tt.want)
		// The controller gives the host the next port, and says who has this one.
		problem := []mesh.Problem{{Code: "wireguard.port_in_use", Detail: tt.want}}
		if c := m.check(mesh.HostCheckInput{Name: "office", Port: 51820}); !slices.Equal(c.UDPPorts, []uint16{51820}) || !slices.Equal(c.Problems, problem) {
			t.Errorf("%s: the check says %+v, want the port and who has it", tt.name, c)
		}
		if c := m.check(mesh.HostCheckInput{Port: 51821}); len(c.UDPPorts) != 0 || len(c.Problems) != 0 {
			t.Errorf("%s: the check for another port says %+v", tt.name, c)
		}

		m = newMachine(t)
		m.taken, m.during = 51820, take
		_, err = interfaceApply{m.h}.Apply(t.Context(), m.env, in)
		refusal(t, tt.name+" after the plan", err, errcode.WireGuardPortInUse, tt.want)
		if left := slices.DeleteFunc(m.left(), func(s string) bool { return s == "wg0" }); len(left) != 0 {
			t.Errorf("%s after the plan: %q is left", tt.name, left)
		}
	}
	// The port of the network's own interface is not taken.
	m, in := member(t)
	m.sockets = append(m.sockets, kernel)
	in.Revision = "77aa"
	if _, err := m.set(in); err != nil {
		t.Errorf("a change of a network that has the port: %v", err)
	}
	if c := m.check(mesh.HostCheckInput{Name: "office", Port: 51820, Range: in.Address.Masked()}); len(c.UDPPorts) != 0 || len(c.Problems) != 0 {
		t.Errorf("a check for the network the host is in: %+v, want its own port and range free", c)
	}
}

// TestForeignInterface: an interface that Darkpanel did not make is refused and
// not touched, and so is the network of another id.
func TestForeignInterface(t *testing.T) {
	const theirs = "this host has an interface wg-office that Darkpanel did not make"
	for name, tt := range map[string]struct {
		make func(m *machine)
		want string
	}{
		"made by hand":    {func(m *machine) { m.devices["wg-office"] = wg.Device{Name: "wg-office", Port: 40000, Up: true} }, theirs},
		"of another kind": {func(m *machine) { m.foreign = "wg-office" }, theirs},
		"a network of another controller": {func(m *machine) {
			r, _ := office(m.t)
			r.Network = "01JFR9B3T5Y6K7M8N9P0QRSTVZ"
			if err := os.MkdirAll(m.dir, 0o700); err != nil {
				m.t.Fatal(err)
			}
			m.file(filepath.Join(recordDir, "office.json"), string(encode(m.t, r)))
		}, "wg-office belongs to a network this controller does not know: remove it on the host's WireGuard tab"},
	} {
		m, in := newMachine(t), wantedOffice(t)
		tt.make(m)
		devices, left := fmt.Sprintf("%+v", m.devices), m.left()
		_, planned := interfaceApply{m.h}.Plan(t.Context(), m.env, in)
		refusal(t, name, planned, errcode.WireGuardNameInUse, tt.want)
		_, applied := interfaceApply{m.h}.Apply(t.Context(), m.env, in)
		refusal(t, name, applied, errcode.WireGuardNameInUse, tt.want)
		if got := m.check(mesh.HostCheckInput{Name: "office"}); (len(got.Problems) == 1) != (tt.want == theirs) || (len(got.Networks) == 1) == (tt.want == theirs) {
			t.Errorf("%s: the check says %+v and %+v", name, got.Problems, got.Networks)
		}
		if diff, err := m.drop(); err != nil || diff != "" {
			t.Errorf("%s: a removal of the network does %q, %v", name, diff, err)
		}
		if now := fmt.Sprintf("%+v", m.devices); now != devices || !slices.Equal(m.left(), left) {
			t.Errorf("%s: the host has %s and %q, and had %s and %q", name, now, m.left(), devices, left)
		}
	}
}

// TestCut: a cut takes the peers away that are not in the list, also where the
// whole change would be refused, and changes nothing else.
func TestCut(t *testing.T) {
	m, in := member(t)
	_, kept := newKey(t)
	in.Peers = append(in.Peers, mesh.InterfacePeer{Name: "web-3", PublicKey: kept, Address: netip.MustParseAddr("10.83.7.3")})
	if _, err := m.set(in); err != nil {
		t.Fatal(err)
	}
	// Somebody changed the interface, and the port it should have is taken now.
	d := m.devices["wg-office"]
	d.Port, d.MTU = 40000, 1300
	d.Peers = slices.Clone(d.Peers)
	d.Peers[0].Endpoint, d.Peers[0].Handshake = netip.MustParseAddrPort("198.51.100.4:50497"), m.now
	_, stranger := newKey(t)
	key, err := wg.ParseKey(stranger)
	if err != nil {
		t.Fatal(err)
	}
	d.Peers = append(d.Peers, wg.Peer{PublicKey: key, Allowed: prefixes("10.83.7.9/32")})
	m.devices["wg-office"] = d
	m.sockets = append(m.sockets, socket("udp", "0.0.0.0:51820", "", 400, "dnsmasq"))
	in.Revision, in.Peers = "77aa", []mesh.InterfacePeer{in.Peers[0], in.Peers[2]}
	_, err = m.set(in)
	refusal(t, "the whole change", err, errcode.WireGuardPortInUse, "dnsmasq")

	in.Cut = true
	before := m.record()
	diff, out, err := change(m, interfaceApply{m.h}, in)
	if err != nil || diff != "- peer phone, 10.83.7.130\n- peer of unknown origin, 10.83.7.9\n" || out.Revision != "" || out.PublicKey != before.PublicKey {
		t.Errorf("the cut does\n%sand answers %+v, %v", diff, out, err)
	}
	want := before
	want.Revision, want.Peers = "", []mesh.InterfacePeer{before.Peers[0], before.Peers[1]}
	if got := m.record(); !got.same(want) {
		t.Errorf("the record is %s, want %s", encode(t, got), encode(t, want))
	}
	d.Peers = d.Peers[:2] // web-2 and web-3
	if got := m.devices["wg-office"]; !reflect.DeepEqual(got, d) || got.Peers[1].PublicKey.Text() != kept {
		t.Errorf("the interface is\n%+v\nwant it as it was without the two peers\n%+v", got, d)
	}
	if again, err := m.set(in); err != nil || again != "" {
		t.Errorf("the same cut again does %q, %v", again, err)
	}
	// A record that nobody can read lets no one stay in.
	m.file(filepath.Join(recordDir, "office.json"), "{")
	in.Peers = in.Peers[:1]
	if _, err := m.set(in); err != nil || len(m.devices["wg-office"].Peers) != 1 {
		t.Errorf("with a damaged record: %v, and the interface has %+v", err, m.devices["wg-office"].Peers)
	}
}

// TestHostKeyNeverLeaves: the private key is in the sealed record and in the
// kernel, and in nothing that the host says or writes down, also when a change
// fails.
func TestHostKeyNeverLeaves(t *testing.T) {
	m, in := newMachine(t), wantedOffice(t)
	var said strings.Builder
	var private []wg.Key
	tell := func(what any, err error) {
		fmt.Fprintf(&said, "%+v %v\n", what, err)
		if err != nil {
			fmt.Fprintf(&said, "%+v\n", errcode.From(err))
		}
		said.WriteString(asJSON(t, what))
	}
	run := func(in mesh.InterfaceApplyInput) {
		h := interfaceApply{m.h}
		plan, err := h.Plan(t.Context(), m.env, in)
		tell(plan, err)
		out, err := h.Apply(t.Context(), m.env, in)
		tell(out, err)
		tell(nil, h.Verify(t.Context(), m.env, in, out))
		tell(m.status(), nil)
		tell(m.check(mesh.HostCheckInput{Name: "office"}), nil)
		for _, c := range m.applied {
			private = append(private, c.PrivateKey)
		}
	}
	run(in)
	in.Revision, in.RetireKey = "77aa", m.record().PublicKey
	run(in)
	for _, err := range []error{unix.EINVAL, wg.ErrUnsupported, fmt.Errorf("wg: set key, port and peers of wg-office: %w", unix.EPERM)} {
		m.applyErr, in.RetireKey = err, m.record().PublicKey
		run(in)
	}
	m.applyErr = nil
	plan, err := interfaceRemove{m.h}.Plan(t.Context(), m.env, mesh.InterfaceRemoveInput{Network: testNetwork})
	tell(plan, err)
	said.WriteString(m.journal.String())
	said.Write(encode(t, m.record()))
	if len(private) < 5 {
		t.Fatalf("only %d keys were in use", len(private))
	}
	for _, k := range private {
		numbers := strings.Trim(fmt.Sprintf("%d", k[:]), "[]")
		for _, form := range []string{k.Text(), base64.RawStdEncoding.EncodeToString(k[:]), fmt.Sprintf("%x", k[:]), numbers, strings.ReplaceAll(numbers, " ", ",")} {
			if strings.Contains(said.String(), form) {
				t.Fatalf("a private key is in what the host says:\n%s", said.String())
			}
		}
	}
}

// TestStaleAddress: a peer that is silent and looked for elsewhere is something
// to do, so that the pair comes back. A connected one is left alone.
func TestStaleAddress(t *testing.T) {
	elsewhere := netip.MustParseAddrPort("198.51.100.4:50497")
	for name, tt := range map[string]struct {
		heard time.Duration
		want  string
		at    netip.AddrPort
	}{
		"connected": {time.Minute, "", elsewhere},
		"silent": {4 * time.Minute, "- peer web-2, 10.83.7.2, at 203.0.113.9:51820\n+ peer web-2, 10.83.7.2, at 203.0.113.9:51820\n",
			netip.MustParseAddrPort("203.0.113.9:51820")},
	} {
		m, in := member(t)
		d := m.devices["wg-office"]
		d.Peers = slices.Clone(d.Peers)
		d.Peers[0].Endpoint, d.Peers[0].Handshake = elsewhere, m.now.Add(-tt.heard)
		m.devices["wg-office"] = d
		if diff, err := m.set(in); err != nil || diff != tt.want || m.devices["wg-office"].Peers[0].Endpoint != tt.at {
			t.Errorf("%s: the change does %q, %v, and looks for web-2 at %s", name, diff, err, m.devices["wg-office"].Peers[0].Endpoint)
		}
	}
}
