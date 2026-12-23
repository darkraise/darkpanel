package wireguard

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
	"github.com/darkraise/darkpanel/internal/platform/wg"
)

// fakeKernel holds the interfaces of a host.
type fakeKernel struct {
	t         *testing.T
	dir       string // whoever asks for something holds its lock
	devices   map[string]wg.Device
	foreign   string // an interface of another kind
	taken     uint16 // a port that something else has
	applied   []wg.Config
	during    func() // runs within apply
	readErr   error
	applyErr  error
	removeErr error
	now       time.Time
}

// locked checks that the commands work under the lock of the directory.
func (k *fakeKernel) locked(what string) {
	k.t.Helper()
	// lockDir with its time over still takes a lock that is free.
	over, cancel := context.WithCancel(k.t.Context())
	cancel()
	if release, err := lockDir(over, k.dir); err == nil {
		release()
		k.t.Errorf("%s without the lock", what)
	}
}

func (k *fakeKernel) read(name string) (wg.Device, error) {
	if name == k.foreign {
		return wg.Device{}, wg.ErrForeign
	}
	if k.readErr != nil {
		return wg.Device{}, k.readErr
	}
	d, ok := k.devices[name]
	if !ok {
		return wg.Device{}, wg.ErrNotFound
	}
	return d, nil
}

// apply makes of the interface what the kernel would. When it is to fail it
// leaves it down, with the new key and peers.
func (k *fakeKernel) apply(c wg.Config) (bool, error) {
	k.locked("apply")
	k.applied = append(k.applied, c)
	if k.during != nil {
		k.during()
	}
	d, ok := k.devices[c.Name]
	if !ok {
		d = wg.Device{Name: c.Name}
	}
	var err error
	if d.PublicKey, err = c.PrivateKey.Public(); err != nil {
		k.t.Fatal(err)
	}
	peers := slices.Clone(c.Peers)
	for i, p := range peers {
		if j := slices.IndexFunc(d.Peers, func(o wg.Peer) bool { return o.PublicKey == p.PublicKey }); j >= 0 {
			have := d.Peers[j]
			peers[i].Handshake = have.Handshake
			if !p.Endpoint.IsValid() || !c.Changed[p.PublicKey] && !have.Silent(k.now) {
				peers[i].Endpoint = have.Endpoint
			}
		}
	}
	d.Peers = peers
	fail := k.applyErr
	if fail == nil && c.Port == k.taken {
		fail = unix.EADDRINUSE
	}
	d.Up = fail == nil
	if fail == nil {
		d.Port, d.MTU, d.Addresses = c.Port, c.MTU, []netip.Prefix{c.Address}
	}
	k.devices[c.Name] = d
	return true, fail
}

func (k *fakeKernel) cut(name string, gone []wg.Key) error {
	k.locked("cut")
	d, err := k.read(name)
	if err != nil {
		return err
	}
	d.Peers = slices.DeleteFunc(slices.Clone(d.Peers), func(p wg.Peer) bool { return slices.Contains(gone, p.PublicKey) })
	k.devices[name] = d
	return nil
}

func (k *fakeKernel) list() ([]string, error) { return slices.Sorted(maps.Keys(k.devices)), nil }

func (k *fakeKernel) remove(name string) error {
	k.locked("remove")
	if name == k.foreign {
		return wg.ErrForeign
	}
	if k.removeErr != nil {
		return k.removeErr
	}
	delete(k.devices, name)
	return nil
}

// bootHost is a host with the record r, and what its commands write to the
// journal.
func bootHost(t *testing.T, r record) (boot, *fakeKernel, Host, *strings.Builder) {
	t.Helper()
	k := &fakeKernel{t: t, dir: t.TempDir(), devices: map[string]wg.Device{}, now: time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)}
	b := boot{dir: k.dir, read: k.read, apply: k.apply, remove: k.remove, now: func() time.Time { return k.now }}
	if err := os.WriteFile(filepath.Join(b.dir, recordFile(r.Name)), encode(t, r), 0o600); err != nil {
		t.Fatal(err)
	}
	var journal strings.Builder
	return b, k, Host{ID: testHost, Sealer: coretest.Sealer{}, Log: slog.New(slog.NewTextHandler(&journal, nil))}, &journal
}

func TestUp(t *testing.T) {
	r, private := office(t)
	b, k, h, _ := bootHost(t, r)
	if err := b.up(t.Context(), "office", h); err != nil {
		t.Fatal(err)
	}
	if len(k.applied) != 1 || k.applied[0].Name != "wg-office" || k.applied[0].PrivateKey != private || !k.devices["wg-office"].Up {
		t.Errorf("applied %+v", k.applied)
	}
	// Again, as after a change of the agent: the interface is there.
	if err := b.up(t.Context(), "office", h); err != nil || len(k.applied) != 2 {
		t.Errorf("up again: %v after %d", err, len(k.applied))
	}
}

// TestUpRefuses: without its own record a host brings nothing up, and what it
// says of a failure tells the reason but no key.
func TestUpRefuses(t *testing.T) {
	r, private := office(t)
	for name, tt := range map[string]struct {
		network string
		change  func(b boot, k *fakeKernel) error
		want    string
	}{
		"no record": {"lab", func(boot, *fakeKernel) error { return nil }, "no such network"},
		"a damaged record": {"office", func(b boot, _ *fakeKernel) error {
			return os.WriteFile(filepath.Join(b.dir, "office.json"), []byte("{"), 0o600)
		}, "damaged"},
		"another key of the agent": {"office", func(b boot, _ *fakeKernel) error {
			other := r
			other.PrivateKey = slices.Clone(r.PrivateKey)
			other.PrivateKey[len(other.PrivateKey)-1] ^= 1
			return os.WriteFile(filepath.Join(b.dir, "office.json"), encode(t, other), 0o600)
		}, "private key"},
		"another interface of the name": {"office", func(_ boot, k *fakeKernel) error { k.foreign = "wg-office"; return nil }, wg.ErrForeign.Error()},
		"a kernel without WireGuard":    {"office", func(_ boot, k *fakeKernel) error { k.applyErr = wg.ErrUnsupported; return nil }, wg.ErrUnsupported.Error()},
		"a taken port":                  {"office", func(_ boot, k *fakeKernel) error { k.applyErr = unix.EADDRINUSE; return nil }, "51820/udp is in use"},
	} {
		b, k, h, journal := bootHost(t, r)
		if err := tt.change(b, k); err != nil {
			t.Fatal(err)
		}
		err := b.up(t.Context(), tt.network, h)
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: %v, want an error that says %q", name, err, tt.want)
			continue
		}
		if len(k.devices) != 0 || (k.applyErr == nil && len(k.applied) != 0) {
			t.Errorf("%s: the interface was brought up, or left behind", name)
		}
		if strings.Contains(err.Error()+journal.String(), private.Text()) {
			t.Errorf("%s: %v shows the key", name, err)
		}
	}
}

// TestForeignRecord: a copy of a host has the record of the host it was made
// from. It does not bring the network up beside it, says whose the record is,
// and gets a key of its own when it is given the network itself.
func TestForeignRecord(t *testing.T) {
	r, _ := office(t)
	b, k, h, _ := bootHost(t, r)
	h.ID = "01JFR9B3T5Y6K7M8N9P0QRSTVB"
	if err := b.up(t.Context(), "office", h); err == nil || !strings.Contains(err.Error(), "another host") || len(k.applied) != 0 {
		t.Errorf("up on a copy of the host: %v after %d changes, want it refused", err, len(k.applied))
	}

	m, in := member(t)
	copied := m.record().PublicKey
	if err := m.Stop(t.Context(), unitName("office")); err != nil {
		t.Fatal(err)
	}
	m.env.HostID = h.ID
	if s := m.status().Networks; len(s) != 1 || !s[0].Foreign || s[0].State != mesh.InterfaceMissing || s[0].PublicKey != copied {
		t.Errorf("the copy says %+v, want the record of another host without its interface", s)
	}
	if diff, err := m.set(in); err != nil || !strings.Contains(diff, "+ a new key\n") {
		t.Errorf("the network on the copy: %q, %v; want a new key", diff, err)
	}
	if s := m.status().Networks[0]; s.Foreign || s.State != mesh.InterfaceUp || s.PublicKey == copied || m.record().Host != h.ID {
		t.Errorf("the copy says %+v at last, want a network of its own", s)
	}
}

// TestSeenAddresses: a stop saves where the peers were that it still heard
// from, and a start within a quarter of an hour looks for them there.
func TestSeenAddresses(t *testing.T) {
	const learnt = "198.51.100.4:50497"
	r, _ := office(t)
	wanted := r.Peers[0].Endpoint.String()
	for _, tt := range []struct {
		name      string
		heard     time.Duration // before the stop
		later     time.Duration // the start after the stop
		want      string        // where web-2 is looked for
		failsOnce bool          // the start fails at first, because the port is taken
	}{
		{"at once", time.Minute, 5 * time.Second, learnt, false},
		{"after 14 minutes", time.Minute, 14 * time.Minute, learnt, false},
		{"after 16 minutes", time.Minute, 16 * time.Minute, wanted, false},
		{"a peer that was silent", 4 * time.Minute, 5 * time.Second, wanted, false},
		{"a start that goes through at the second try", time.Minute, 5 * time.Second, learnt, true},
	} {
		b, k, h, journal := bootHost(t, r)
		if err := b.up(t.Context(), "office", h); err != nil {
			t.Fatal(err)
		}
		d := k.devices["wg-office"]
		d.Peers = slices.Clone(d.Peers)
		d.Peers[0].Endpoint, d.Peers[0].Handshake = netip.MustParseAddrPort(learnt), k.now.Add(-tt.heard)
		k.devices["wg-office"] = d
		if err := b.down(t.Context(), "office", h.Log); err != nil {
			t.Fatal(err)
		}
		if _, ok := k.devices["wg-office"]; ok {
			t.Fatalf("%s: the interface is still there", tt.name)
		}
		saved := filepath.Join(b.dir, seenFile("office"))
		if info, err := os.Stat(saved); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("%s: the saved addresses: %v, %v", tt.name, info, err)
		}
		k.now = k.now.Add(tt.later)
		if tt.failsOnce {
			k.applyErr = unix.EADDRINUSE
			if err := b.up(t.Context(), "office", h); err == nil {
				t.Fatalf("%s: up with a taken port", tt.name)
			}
			k.applyErr = nil
		}
		if err := b.up(t.Context(), "office", h); err != nil {
			t.Fatal(err)
		}
		c := k.applied[len(k.applied)-1]
		if got := c.Peers[0].Endpoint.String(); got != tt.want {
			t.Errorf("%s: web-2 is looked for at %s, want %s", tt.name, got, tt.want)
		}
		if c.Peers[1].Endpoint.IsValid() {
			t.Errorf("%s: the device is looked for at %s", tt.name, c.Peers[1].Endpoint)
		}
		// The addresses count for one start only.
		if _, err := os.Stat(saved); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s: the saved addresses are still there: %v", tt.name, err)
		}
		if journal.Len() > 0 {
			t.Errorf("%s: %s", tt.name, journal)
		}
	}
}

// TestUpLeavesARunningInterface: saved addresses are for an interface that
// comes up. On one that runs, a change of the agent may have told the kernel
// better since.
func TestUpLeavesARunningInterface(t *testing.T) {
	r, _ := office(t)
	b, k, h, _ := bootHost(t, r)
	if err := b.up(t.Context(), "office", h); err != nil {
		t.Fatal(err)
	}
	file := encode(t, seen{At: k.now, Peers: map[string]netip.AddrPort{r.Peers[0].PublicKey: netip.MustParseAddrPort("198.51.100.4:50497")}})
	if err := os.WriteFile(filepath.Join(b.dir, seenFile("office")), file, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := b.up(t.Context(), "office", h); err != nil {
		t.Fatal(err)
	}
	if got := k.applied[1].Peers[0].Endpoint; got != r.Peers[0].Endpoint {
		t.Errorf("a running interface was told %s", got)
	}
}

// TestFailedStart: systemd runs no stop after a start that failed or that it
// ended, so up takes away what it has not brought up. An interface that runs is
// left as it is.
func TestFailedStart(t *testing.T) {
	r, _ := office(t)
	stuck := errors.New("fake: device or resource busy")
	for _, tt := range []struct {
		name    string
		before  *wg.Device // the interface before the start
		fail    func(k *fakeKernel, stop func())
		want    error
		remains bool
	}{
		{"a taken port", nil, func(k *fakeKernel, _ func()) { k.applyErr = unix.EADDRINUSE }, unix.EADDRINUSE, false},
		{"after a start that was killed", &wg.Device{Name: "wg-office"}, func(k *fakeKernel, _ func()) { k.applyErr = unix.EADDRINUSE }, unix.EADDRINUSE, false},
		{"a stop meanwhile", nil, func(k *fakeKernel, stop func()) { k.during = stop }, context.Canceled, false},
		{"it cannot be taken away", nil, func(k *fakeKernel, _ func()) { k.applyErr, k.removeErr = unix.EADDRINUSE, stuck }, stuck, true},
		{"an interface that runs", &wg.Device{Name: "wg-office", Up: true}, func(k *fakeKernel, _ func()) { k.applyErr = unix.EINVAL }, unix.EINVAL, true},
	} {
		b, k, h, _ := bootHost(t, r)
		if tt.before != nil {
			k.devices["wg-office"] = *tt.before
		}
		saved := filepath.Join(b.dir, seenFile("office"))
		if err := os.WriteFile(saved, encode(t, seen{At: k.now}), 0o600); err != nil {
			t.Fatal(err)
		}
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		tt.fail(k, stop)
		if err := b.up(ctx, "office", h); !errors.Is(err, tt.want) {
			t.Errorf("%s: up = %v, want %v", tt.name, err, tt.want)
		}
		if _, ok := k.devices["wg-office"]; ok != tt.remains {
			t.Errorf("%s: the interface is there afterwards: %t, want %t", tt.name, ok, tt.remains)
		}
		if _, err := os.Stat(saved); err != nil {
			t.Errorf("%s: the saved addresses are lost to the next start: %v", tt.name, err)
		}
	}
}

// TestDown: a stop takes the interface away whatever else fails, and tells the
// journal what it could not do.
func TestDown(t *testing.T) {
	r, _ := office(t)
	for _, tt := range []struct {
		name    string
		change  func(b boot, k *fakeKernel) error
		journal string // "" is nothing
	}{
		{"a network that is up", func(boot, *fakeKernel) error { return nil }, ""},
		{"no interface", func(_ boot, k *fakeKernel) error { return k.remove("wg-office") }, ""},
		{"no record", func(b boot, _ *fakeKernel) error { return os.Remove(filepath.Join(b.dir, recordFile("office"))) }, ""},
		{"nothing can be saved", func(b boot, _ *fakeKernel) error {
			return os.Mkdir(filepath.Join(b.dir, seenFile("office")), 0o700)
		}, "is a directory"},
		{"no directory", func(b boot, _ *fakeKernel) error { return os.RemoveAll(b.dir) }, "no such file or directory"},
		{"it cannot be read", func(_ boot, k *fakeKernel) error { k.readErr = errors.New("fake: dump interrupted"); return nil }, "dump interrupted"},
	} {
		b, k, h, journal := bootHost(t, r)
		if err := b.up(t.Context(), "office", h); err != nil {
			t.Fatal(err)
		}
		if err := locked(t, b, func() error { return tt.change(b, k) }); err != nil {
			t.Fatal(err)
		}
		if err := b.down(t.Context(), "office", h.Log); err != nil || len(k.devices) != 0 {
			t.Errorf("%s: down = %v, interfaces %v; want none left", tt.name, err, k.devices)
		}
		if got := journal.String(); (tt.journal == "") != (got == "") || !strings.Contains(got, tt.journal) || (got != "" && !strings.Contains(got, "network=office")) {
			t.Errorf("%s: the journal says %q, want %q of the network", tt.name, got, tt.journal)
		}
	}
	b, k, h, _ := bootHost(t, r)
	k.foreign = "wg-office"
	if err := b.down(t.Context(), "office", h.Log); !errors.Is(err, wg.ErrForeign) {
		t.Errorf("an interface of another kind: %v", err)
	}
}

// locked runs f with the lock of b.
func locked(t *testing.T, b boot, f func() error) error {
	t.Helper()
	release, err := lockDir(t.Context(), b.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	return f()
}

// TestUpWaitsForTheLock: neither command touches an interface while somebody
// else works on it, and both end with the unit.
func TestUpWaitsForTheLock(t *testing.T) {
	r, _ := office(t)
	b, k, h, _ := bootHost(t, r)
	k.devices["wg-office"] = wg.Device{Name: "wg-office", Up: true}
	release, err := lockDir(t.Context(), b.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Millisecond)
	defer cancel()
	for name, run := range map[string]func() error{
		"up": func() error { return b.up(ctx, "office", h) }, "down": func() error { return b.down(ctx, "office", h.Log) },
	} {
		if err := run(); !errors.Is(err, context.DeadlineExceeded) || len(k.applied) != 0 || len(k.devices) != 1 {
			t.Errorf("%s = %v with %d changes, interfaces %v; want it to wait until its time is over", name, err, len(k.applied), k.devices)
		}
	}
}
