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
	"time"

	"golang.org/x/sys/unix"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
	"github.com/darkraise/darkpanel/internal/platform/wg"
)

// Host is what Up has to know of the host it runs on.
type Host struct {
	ID     string      // the host that the agent's certificate names
	Sealer core.Sealer // with the agent's key
	Log    *slog.Logger
}

// boot is what the commands of a unit work on; tests replace it.
type boot struct {
	dir    string
	read   func(name string) (wg.Device, error)
	apply  func(c wg.Config) (changed bool, err error)
	remove func(name string) error
	now    func() time.Time
}

var onHost = boot{dir: recordDir, read: wg.Read, apply: wg.Apply, remove: wg.Remove, now: time.Now}

// Up brings the interface of the network name to what its record says, and
// makes it when it is not there. It works from files and without a network, so
// that it can run early at boot.
func Up(ctx context.Context, name string, h Host) error { return onHost.up(ctx, name, h) }

// Down saves where the peers of the network name are and deletes its
// interface.
func Down(ctx context.Context, name string, log *slog.Logger) error {
	return onHost.down(ctx, name, log)
}

func (b boot) up(ctx context.Context, name string, h Host) error {
	release, err := lockDir(ctx, b.dir)
	if err != nil {
		return err
	}
	defer release()
	file, err := os.ReadFile(filepath.Join(b.dir, recordFile(name)))
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("wireguard: this host has no such network: %s", name)
	}
	if err != nil {
		return fmt.Errorf("wireguard: %w", err)
	}
	r, err := readRecord(name, file)
	if err != nil {
		return err
	}
	if r.Host != h.ID {
		return fmt.Errorf("wireguard: the network %s was set up for another host, of which this one is a copy", name)
	}
	c, err := r.config(h.Sealer)
	if err != nil {
		return err
	}
	d, err := b.read(c.Name)
	if err != nil && !errors.Is(err, wg.ErrNotFound) {
		return err
	}
	saved := filepath.Join(b.dir, seenFile(name))
	if !d.Up {
		// A failed start leaves its interface down, and the next one looks for
		// the peers at the same places.
		file, _ := os.ReadFile(saved) //nolint:gosec // G304: a file of the module's own directory
		at := readSeen(file, b.now())
		for i, p := range c.Peers {
			if place := at[p.PublicKey.Text()]; place.IsValid() {
				c.Peers[i].Endpoint = place
			}
		}
	}
	if _, err := b.apply(c); err != nil {
		if errors.Is(err, unix.EADDRINUSE) {
			return fmt.Errorf("wireguard: %d/udp is in use, which the network %s needs: %w", c.Port, name, err)
		}
		return err
	}
	if err := os.Remove(saved); err != nil && !errors.Is(err, fs.ErrNotExist) {
		h.Log.Warn("wireguard: remove the saved addresses", "network", name, "error", err)
	}
	return nil
}

// down needs no record, so that a stop works in any case: the unit exists only
// for an interface that Darkpanel made.
func (b boot) down(ctx context.Context, name string, log *slog.Logger) error {
	release, err := lockDir(ctx, b.dir)
	if err != nil {
		return err
	}
	defer release()
	d, err := b.read(mesh.Interface(name))
	if errors.Is(err, wg.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	s := seen{At: b.now(), Peers: map[string]netip.AddrPort{}}
	for _, p := range d.Peers {
		if p.Endpoint.IsValid() && !p.Silent(s.At) {
			s.Peers[p.PublicKey.Text()] = p.Endpoint
		}
	}
	file, err := json.Marshal(s)
	if err == nil {
		err = os.WriteFile(filepath.Join(b.dir, seenFile(name)), file, 0o600)
	}
	if err != nil {
		log.Warn("wireguard: save where the peers are", "network", name, "error", err)
	}
	return b.remove(d.Name)
}
