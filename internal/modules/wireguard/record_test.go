package wireguard

import (
	"encoding/json"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
	"github.com/darkraise/darkpanel/internal/platform/wg"
)

const (
	testHost    = "01JFR9B3T5Y6K7M8N9P0QRSTVA"
	testNetwork = "01JFR9B3T5Y6K7M8N9P0QRSTVW"
)

func newKey(t *testing.T) (private wg.Key, public string) {
	t.Helper()
	k, err := wg.NewPrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	p, err := k.Public()
	if err != nil {
		t.Fatal(err)
	}
	return k, p.Text()
}

// office is the record of a network with a host that has an address and a
// device that has none.
func office(t *testing.T) (r record, private wg.Key) {
	t.Helper()
	private, public := newKey(t)
	sealed, err := sealKey(coretest.Sealer{}, testNetwork, private)
	if err != nil {
		t.Fatal(err)
	}
	_, web2 := newKey(t)
	_, phone := newKey(t)
	return record{Version: recordVersion, Host: testHost, Network: testNetwork, Name: "office", Revision: "5f1c", Address: netip.MustParsePrefix("10.83.7.1/24"),
		Port: 51820, MTU: 1420, PublicKey: public, PrivateKey: sealed, Peers: []mesh.InterfacePeer{
			{Name: "web-2", PublicKey: web2, Address: netip.MustParseAddr("10.83.7.2"), Endpoint: netip.MustParseAddrPort("203.0.113.9:51820"), Keepalive: 25},
			{Name: "phone", PublicKey: phone, Address: netip.MustParseAddr("10.83.7.130")},
		}}, private
}

func encode(t testing.TB, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRecordForm(t *testing.T) {
	r, private := office(t)
	b := encode(t, r)
	for _, form := range []string{private.Text(), strings.Trim(string(encode(t, private[:])), `"`)} {
		if strings.Contains(string(b), form) {
			t.Error("the record shows the private key")
		}
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(b, &fields); err != nil {
		t.Fatal(err)
	}
	if got, want := slices.Sorted(maps.Keys(fields)), []string{"address", "host", "mtu", "name", "network", "peers", "port", "privateKey", "publicKey", "revision", "v"}; !slices.Equal(got, want) {
		t.Errorf("the record has the fields %q, want %q", got, want)
	}
	back, err := readRecord("office", b)
	if err != nil {
		t.Fatal(err)
	}
	c, err := back.config(coretest.Sealer{})
	if err != nil {
		t.Fatal(err)
	}
	if c.Name != "wg-office" || c.Address != r.Address || c.Port != 51820 || c.MTU != 1420 || c.PrivateKey != private || len(c.Changed) != 0 || len(c.Peers) != 2 {
		t.Fatalf("configuration %+v of %s", c, b)
	}
	for i, want := range []wg.Peer{
		{Endpoint: netip.MustParseAddrPort("203.0.113.9:51820"), Keepalive: 25, Allowed: []netip.Prefix{netip.MustParsePrefix("10.83.7.2/32")}},
		{Allowed: []netip.Prefix{netip.MustParsePrefix("10.83.7.130/32")}},
	} {
		p := c.Peers[i]
		if p.PublicKey.Text() != r.Peers[i].PublicKey || p.Endpoint != want.Endpoint || p.Keepalive != want.Keepalive || !slices.Equal(p.Allowed, want.Allowed) {
			t.Errorf("peer %d = %+v, want %+v", i, p, want)
		}
	}
	// The sealed key opens for the network it was sealed for, and for no other.
	back.Network = "01JFR9B3T5Y6K7M8N9P0QRSTVZ"
	if _, err := back.config(coretest.Sealer{}); err == nil {
		t.Error("a key sealed for another network was opened")
	}
}

func TestReadRecordRefuses(t *testing.T) {
	for name, change := range map[string]func(r *record){
		"a later form":              func(r *record) { r.Version = 2 },
		"another name":              func(r *record) { r.Name = "lab" },
		"no host":                   func(r *record) { r.Host = "" },
		"no network":                func(r *record) { r.Network = "" },
		"no address":                func(r *record) { r.Address = netip.Prefix{} },
		"an IPv6 address":           func(r *record) { r.Address = netip.MustParsePrefix("fd12::1/64") },
		"no port":                   func(r *record) { r.Port = 0 },
		"no MTU":                    func(r *record) { r.MTU = 0 },
		"a peer without a key":      func(r *record) { r.Peers[1].PublicKey = "" },
		"a peer without an address": func(r *record) { r.Peers[1].Address = netip.Addr{} },
	} {
		r, _ := office(t)
		change(&r)
		if _, err := readRecord("office", encode(t, r)); err == nil {
			t.Errorf("%s: the record was taken", name)
		}
	}
	r, _ := office(t)
	whole := encode(t, r)
	for name, b := range map[string][]byte{"nothing": nil, "half of it": whole[:len(whole)/2], "null": []byte("null"), "two of them": append(whole, whole...)} {
		if _, err := readRecord("office", b); err == nil {
			t.Errorf("%s was taken for a record", name)
		}
	}
}

func TestSeen(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	at := netip.MustParseAddrPort("198.51.100.4:50497")
	b := encode(t, seen{At: now, Peers: map[string]netip.AddrPort{"k": at}})
	for age, want := range map[time.Duration]bool{0: true, 14 * time.Minute: true, 16 * time.Minute: false, -time.Minute: true, -time.Hour: false} {
		got := readSeen(b, now.Add(age))
		if want && got["k"] != at || !want && got != nil {
			t.Errorf("addresses saved %s ago: %v, want them used: %t", age, got, want)
		}
	}
	for _, b := range []string{"", "{", "null", `{"at":"yesterday"}`} {
		if got := readSeen([]byte(b), now); got != nil {
			t.Errorf("%q read as %v", b, got)
		}
	}
}

// FuzzRecord feeds a file to readRecord, readSeen and config: none may panic,
// and an accepted record has what an interface needs.
func FuzzRecord(f *testing.F) {
	sealed, err := sealKey(coretest.Sealer{}, testNetwork, wg.Key{8, 31: 64})
	if err != nil {
		f.Fatal(err)
	}
	f.Add(encode(f, record{Version: recordVersion, Host: testHost, Network: testNetwork, Name: "office", Revision: "5f1c",
		Address: netip.MustParsePrefix("10.83.7.1/24"), Port: 51820, MTU: 1420, PublicKey: wg.Key{1}.Text(), PrivateKey: sealed, Peers: []mesh.InterfacePeer{
			{Name: "web-2", PublicKey: wg.Key{2}.Text(), Address: netip.MustParseAddr("10.83.7.2"), Endpoint: netip.MustParseAddrPort("[2001:db8::3]:51820"), Keepalive: 25}}}))
	f.Add([]byte(`{"at":"2026-12-23T12:00:00Z","peers":{"k":"198.51.100.4:50497"}}`))
	f.Add([]byte(`{"v":1,"name":"office","address":"10.83.7.1/33"}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		for _, at := range readSeen(b, time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)) {
			_ = at.IsValid()
		}
		r, err := readRecord("office", b)
		if err != nil {
			return
		}
		if r.Name != "office" || !r.Address.Addr().Is4() || r.Port == 0 {
			t.Fatalf("taken: %+v", r)
		}
		if c, err := r.config(coretest.Sealer{}); err == nil && len(c.Peers) != len(r.Peers) {
			t.Fatalf("%d of %d peers", len(c.Peers), len(r.Peers))
		}
	})
}

// TestLockDir: whoever holds the directory keeps others waiting until it lets
// go, and they give up when their time is over.
func TestLockDir(t *testing.T) {
	dir := t.TempDir()
	release, err := lockDir(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan error)
	go func() {
		again, err := lockDir(t.Context(), dir)
		if err == nil {
			again()
		}
		got <- err
	}()
	select {
	case err := <-got:
		t.Fatalf("the directory was locked twice (%v)", err)
	case <-time.After(150 * time.Millisecond):
	}
	release()
	if err := <-got; err != nil {
		t.Errorf("after the release: %v", err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Errorf("the lock left %v, %v", entries, err)
	}
	if _, err := lockDir(t.Context(), filepath.Join(dir, "none")); err == nil {
		t.Error("a directory that is not there was locked")
	}
}
