package wireguard

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/agent/daemon"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/secret"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
	"github.com/darkraise/darkpanel/internal/paths"
	"github.com/darkraise/darkpanel/internal/platform/wg"
)

// TestLiveRecord gives an enrolled host the record and the unit of a network,
// from an input of wireguard.interface.apply in the file that
// DARKPANEL_WIREGUARD_INPUT names, and prints the host's public key. It is
// built with go test -c and run as root on the harness's hosts, where the unit
// is then started.
func TestLiveRecord(t *testing.T) {
	path := os.Getenv("DARKPANEL_WIREGUARD_INPUT")
	if path == "" {
		t.Skip("set DARKPANEL_WIREGUARD_INPUT to give this host the record of a network")
	}
	b, err := os.ReadFile(path) //nolint:gosec // G304: a file the harness names
	if err != nil {
		t.Fatal(err)
	}
	var in mesh.InterfaceApplyInput
	if err := json.Unmarshal(b, &in); err != nil {
		t.Fatal(err)
	}
	p := paths.Production()
	creds, err := daemon.LoadCredentials(p.AgentTLSDir)
	if err != nil {
		t.Fatal(err)
	}
	r := record{Version: recordVersion, Host: creds.HostID(), Network: in.Network, Name: in.Name, Revision: in.Revision,
		Address: in.Address, Port: in.Port, MTU: in.MTU, Peers: in.Peers}
	file := filepath.Join(recordDir, recordFile(in.Name))
	switch b, err := os.ReadFile(file); { //nolint:gosec // G304: a file of the module's own directory
	case err == nil:
		old, err := readRecord(in.Name, b)
		if err != nil {
			t.Fatal(err)
		}
		if old.PublicKey != in.RetireKey {
			r.PublicKey, r.PrivateKey = old.PublicKey, old.PrivateKey
		}
	case !errors.Is(err, fs.ErrNotExist):
		t.Fatal(err)
	}
	if r.PrivateKey == nil {
		agentKey, err := secret.LoadKey(p.AgentKey)
		if err != nil {
			t.Fatal(err)
		}
		sealer, err := secret.NewSealer(agentKey)
		if err != nil {
			t.Fatal(err)
		}
		private, public := newKey(t)
		if r.PrivateKey, err = sealKey(sealer, in.Network, private); err != nil {
			t.Fatal(err)
		}
		r.PublicKey = public
	}
	if err := os.MkdirAll(recordDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, encode(t, r), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(core.UnitSetDir, unitName(in.Name)), []byte(unitText(in.Name)), 0o644); err != nil { //nolint:gosec // G306: a unit file is readable by all
		t.Fatal(err)
	}
	fmt.Println("public key " + r.PublicKey)
}

// TestLiveStatus prints what the kernel has of the network that
// DARKPANEL_WIREGUARD_NETWORK names, as wireguard.host.status shows it.
func TestLiveStatus(t *testing.T) {
	name := os.Getenv("DARKPANEL_WIREGUARD_NETWORK")
	if name == "" {
		t.Skip("set DARKPANEL_WIREGUARD_NETWORK to print a network of this host")
	}
	s := mesh.NetworkStatus{Name: name, State: mesh.InterfaceMissing}
	all, err := wg.List()
	if err != nil {
		t.Fatal(err)
	}
	d, err := wg.Read(mesh.Interface(name))
	if err != nil && !errors.Is(err, wg.ErrNotFound) {
		t.Fatal(err)
	}
	if slices.Contains(all, mesh.Interface(name)) != (err == nil) {
		t.Fatalf("the kernel lists %q, and reading %s answers %v", all, mesh.Interface(name), err)
	}
	if err == nil {
		s.State, s.PublicKey, s.Port, s.MTU = mesh.InterfaceDifferent, d.PublicKey.Text(), d.Port, d.MTU
		if d.Up {
			s.State = mesh.InterfaceUp
		}
		for _, a := range d.Addresses {
			s.Address = a
		}
		for _, p := range d.Peers {
			peer := mesh.PeerStatus{PublicKey: p.PublicKey.Text(), Endpoint: p.Endpoint, RX: p.RX, TX: p.TX}
			if !p.Handshake.IsZero() {
				age := int64(time.Since(p.Handshake) / time.Second)
				peer.HandshakeAge = &age
			}
			s.Peers = append(s.Peers, peer)
		}
	}
	fmt.Println("status " + string(encode(t, s)))
}
