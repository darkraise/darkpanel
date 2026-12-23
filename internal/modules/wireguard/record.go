package wireguard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
	"github.com/darkraise/darkpanel/internal/platform/wg"
)

// recordDir holds two files for each network of this host: its record, and
// while its interface is down where its peers were.
const recordDir = "/var/lib/darkpanel/agent/wireguard"

const recordPattern = `^[a-z][a-z0-9-]{0,11}\.(seen\.)?json$`

func recordFile(name string) string { return name + ".json" }
func seenFile(name string) string   { return name + ".seen.json" }

// recordVersion is the form of the record that this version of Darkpanel
// writes and reads.
const recordVersion = 1

// record is a network as this host shall hold it. It is written before the
// interface is made, so an interface always has a record that claims it.
type record struct {
	Version    int                  `json:"v"`
	Host       string               `json:"host"` // the host it was made for, which a copy of that host is not
	Network    string               `json:"network"`
	Name       string               `json:"name"`
	Revision   string               `json:"revision"`
	Address    netip.Prefix         `json:"address"`
	Port       uint16               `json:"port"`
	MTU        int                  `json:"mtu"`
	PublicKey  string               `json:"publicKey"`
	PrivateKey []byte               `json:"privateKey"` // sealed with the agent's key
	Peers      []mesh.InterfacePeer `json:"peers"`
}

// readRecord decodes the record of the network name.
func readRecord(name string, b []byte) (record, error) {
	var r record
	if err := json.Unmarshal(b, &r); err != nil {
		return record{}, fmt.Errorf("wireguard: the record of the network %s is damaged: %w", name, err)
	}
	if r.Version != recordVersion {
		return record{}, fmt.Errorf("wireguard: the record of the network %s has the form %d, this version of Darkpanel reads %d", name, r.Version, recordVersion)
	}
	whole := r.Name == name && r.Host != "" && r.Network != "" && r.Address.IsValid() && r.Address.Addr().Is4() && r.Port != 0 && r.MTU > 0
	for _, p := range r.Peers {
		_, err := wg.ParseKey(p.PublicKey)
		whole = whole && err == nil && p.Address.IsValid()
	}
	if !whole {
		return record{}, fmt.Errorf("wireguard: the record of the network %s is damaged", name)
	}
	return r, nil
}

// records are the networks this host holds, by name. One that is damaged or
// cannot be read is left out: nobody can tell whose it is, and the next change of
// the network of that name writes it anew.
func (h host) records(env core.Env) ([]record, error) {
	names, err := h.names()
	var out []record
	for _, name := range names {
		var r record
		file, err := os.ReadFile(filepath.Join(h.dir, recordFile(name)))
		if err == nil {
			r, err = readRecord(name, file)
		}
		switch {
		case err == nil:
			out = append(out, r)
		case !errors.Is(err, fs.ErrNotExist): // a removal may have come between
			env.Log.Warn("wireguard: a network is left out", "network", name, "error", err)
		}
	}
	return out, err
}

// names are those of all records of this host.
func (h host) names() ([]string, error) {
	entries, err := os.ReadDir(h.dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("wireguard: %w", err)
	}
	var out []string
	for _, e := range entries {
		if name, ok := strings.CutSuffix(e.Name(), ".json"); ok && mesh.ValidName(name) { // the saved addresses have a second dot
			out = append(out, name)
		}
	}
	return out, nil
}

// keyAD binds a sealed private key to its network.
func keyAD(network string) string { return "wireguard_networks.private_key." + network }

// sealKey is the private key as the record of network holds it.
func sealKey(s core.Sealer, network string, private wg.Key) ([]byte, error) {
	return s.Seal(keyAD(network), private[:])
}

// config is the interface that r stands for.
func (r record) config(s core.Sealer) (wg.Config, error) {
	private, err := s.Open(keyAD(r.Network), r.PrivateKey)
	if err != nil {
		return wg.Config{}, fmt.Errorf("wireguard: open the private key of the network %s: %w", r.Name, err)
	}
	if len(private) != len(wg.Key{}) {
		return wg.Config{}, fmt.Errorf("wireguard: the private key of the network %s has %d bytes", r.Name, len(private))
	}
	c := wg.Config{Name: mesh.Interface(r.Name), Address: r.Address, MTU: r.MTU, Port: r.Port, PrivateKey: wg.Key(private)}
	for _, p := range r.Peers {
		public, err := wg.ParseKey(p.PublicKey)
		if err != nil {
			return wg.Config{}, err
		}
		c.Peers = append(c.Peers, wg.Peer{PublicKey: public, Endpoint: p.Endpoint, Keepalive: p.Keepalive,
			Allowed: []netip.Prefix{netip.PrefixFrom(p.Address, p.Address.BitLen())}})
	}
	return c, nil
}

// seen says where the peers of a network were when its interface went down. A
// host that nobody has an address for comes back at once when it is looked for
// there, and else only when it begins a new session itself, minutes later.
type seen struct {
	At    time.Time                 `json:"at"`
	Peers map[string]netip.AddrPort `json:"peers"` // by public key
}

// seenFor is how long the saved addresses are worth a try. What a router keeps
// open for a host is closed within minutes.
const seenFor = 15 * time.Minute

// readSeen decodes saved addresses. Old or damaged ones are none, because the
// network comes up without them.
func readSeen(b []byte, now time.Time) map[string]netip.AddrPort {
	var s seen
	if json.Unmarshal(b, &s) != nil || now.Sub(s.At).Abs() > seenFor {
		return nil
	}
	return s.Peers
}

// lockDir keeps the commands of the boot units and the changes of the agent
// from working on records and interfaces at the same time. It waits until ctx
// ends. A change releases the lock before it starts or stops a unit, whose
// command needs it.
func lockDir(ctx context.Context, dir string) (release func(), err error) {
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("wireguard: open %s: %w", dir, err)
	}
	for {
		err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			return func() { _ = unix.Close(fd) }, nil
		}
		if !errors.Is(err, unix.EWOULDBLOCK) {
			_ = unix.Close(fd)
			return nil, fmt.Errorf("wireguard: lock %s: %w", dir, err)
		}
		select {
		case <-ctx.Done():
			_ = unix.Close(fd)
			return nil, fmt.Errorf("wireguard: wait for the lock of %s: %w", dir, ctx.Err())
		case <-time.After(50 * time.Millisecond):
		}
	}
}
