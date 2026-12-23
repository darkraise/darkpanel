package mesh

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/netip"
	"slices"
	"strings"
)

// Keepalive is after how many seconds of silence a host sends a packet to
// another one. It keeps the firewalls between them open, and makes a session
// that is older than three minutes a broken one. A device gets none, because it
// would only cost its battery.
const Keepalive = 25

// Revision stands for the settings of in and for the kinds of rules that go
// with them. The names of the peers and their order do not count, so a host
// that is renamed changes nothing.
func Revision(in InterfaceApplyInput, rules []string) string {
	var b strings.Builder
	fmt.Fprintln(&b, in.Address, in.Port, in.MTU, slices.Sorted(slices.Values(rules)))
	peers := slices.SortedFunc(slices.Values(in.Peers), func(p, q InterfacePeer) int { return cmp.Compare(p.PublicKey, q.PublicKey) })
	for _, p := range peers {
		fmt.Fprintln(&b, p.PublicKey, p.Address, p.Endpoint, p.Keepalive)
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

// OwnDeviceKey stands in a configuration for the private key of a device that
// made its pair itself.
const OwnDeviceKey = "the private key of this device"

// DeviceConfig is the configuration of a device for its WireGuard app, which
// refuses keys it does not know. A device needs no forwarding to reach several
// hosts, because each is a peer with its own address alone.
func DeviceConfig(privateKey string, address netip.Addr, mtu int, hosts []InterfacePeer) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[Interface]\nPrivateKey = %s\nAddress = %s/32\n", privateKey, address)
	if mtu < MaxMTU {
		fmt.Fprintf(&b, "MTU = %d\n", mtu)
	}
	for _, h := range hosts {
		fmt.Fprintf(&b, "\n[Peer]\nPublicKey = %s\nAllowedIPs = %s/32\nEndpoint = %s\n", h.PublicKey, h.Address, h.Endpoint)
	}
	return b.String()
}
