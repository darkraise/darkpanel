package wireguard

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/platform/wg"
)

// fakeKernel holds the interfaces of a host.
type fakeKernel struct {
	devices  map[string]wg.Device
	foreign  string // an interface of another kind
	applied  []wg.Config
	applyErr error
	now      time.Time
}

func (k *fakeKernel) read(name string) (wg.Device, error) {
	if name == k.foreign {
		return wg.Device{}, wg.ErrForeign
	}
	d, ok := k.devices[name]
	if !ok {
		return wg.Device{}, wg.ErrNotFound
	}
	return d, nil
}

// apply makes the interface, down when it is to fail, and tells it where its
// new peers are.
func (k *fakeKernel) apply(c wg.Config) (bool, error) {
	k.applied = append(k.applied, c)
	d, ok := k.devices[c.Name]
	if !ok {
		d = wg.Device{Name: c.Name, Peers: slices.Clone(c.Peers)}
	}
	d.Up = k.applyErr == nil
	k.devices[c.Name] = d
	return true, k.applyErr
}

func (k *fakeKernel) remove(name string) error {
	if name == k.foreign {
		return wg.ErrForeign
	}
	delete(k.devices, name)
	return nil
}

// bootHost is a host with the record r, and what its commands write to the
// journal.
func bootHost(t *testing.T, r record) (boot, *fakeKernel, Host, *strings.Builder) {
	t.Helper()
	k := &fakeKernel{devices: map[string]wg.Device{}, now: time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)}
	b := boot{dir: t.TempDir(), read: k.read, apply: k.apply, remove: k.remove, now: func() time.Time { return k.now }}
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
		if k.devices["wg-office"].Up || (k.applyErr == nil && len(k.applied) != 0) {
			t.Errorf("%s: the interface was brought up", name)
		}
		if strings.Contains(err.Error()+journal.String(), private.Text()) {
			t.Errorf("%s: %v shows the key", name, err)
		}
	}
}

// TestForeignRecord: a copy of a host has the record of the host it was made
// from, and does not bring the network up beside it.
func TestForeignRecord(t *testing.T) {
	r, _ := office(t)
	b, k, h, _ := bootHost(t, r)
	h.ID = "01JFR9B3T5Y6K7M8N9P0QRSTVB"
	if err := b.up(t.Context(), "office", h); err == nil || !strings.Contains(err.Error(), "another host") || len(k.applied) != 0 {
		t.Errorf("up on a copy of the host: %v after %d changes, want it refused", err, len(k.applied))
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

// TestDown: a stop needs neither an interface nor a record, and leaves alone
// what is of another kind.
func TestDown(t *testing.T) {
	r, _ := office(t)
	b, k, h, journal := bootHost(t, r)
	if err := b.down(t.Context(), "office", h.Log); err != nil {
		t.Errorf("without an interface: %v", err)
	}
	if err := b.up(t.Context(), "office", h); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(b.dir, recordFile("office"))); err != nil {
		t.Fatal(err)
	}
	// Saving fails, and the interface goes all the same.
	if err := os.Mkdir(filepath.Join(b.dir, seenFile("office")), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := b.down(t.Context(), "office", h.Log); err != nil || len(k.devices) != 0 {
		t.Errorf("without a record: %v, interfaces %v", err, k.devices)
	}
	if !strings.Contains(journal.String(), "network=office") {
		t.Errorf("the journal does not say that the addresses were not saved: %q", journal)
	}
	k.foreign = "wg-office"
	if err := b.down(t.Context(), "office", h.Log); !errors.Is(err, wg.ErrForeign) {
		t.Errorf("an interface of another kind: %v", err)
	}
}

// TestUpWaitsForTheLock: up does not touch an interface while somebody else
// works on it, and ends with the unit.
func TestUpWaitsForTheLock(t *testing.T) {
	r, _ := office(t)
	b, k, h, _ := bootHost(t, r)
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
		if err := run(); !errors.Is(err, context.DeadlineExceeded) || len(k.applied) != 0 {
			t.Errorf("%s = %v with %d changes, want it to wait until its time is over", name, err, len(k.applied))
		}
	}
}
