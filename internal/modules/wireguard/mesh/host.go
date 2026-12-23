package mesh

import (
	"net/netip"
	"slices"
	"time"
)

// fresh is how long an answer of a host counts. In an answer it is also how old
// a session may be: the kernel begins a new one every two minutes while packets
// go both ways.
const fresh = 3 * time.Minute

// unsharp is how much too early a session can seem to begin: its time is counted
// back in whole seconds from when the host was asked, which may answer some
// seconds later.
const unsharp = 5 * time.Second

// Takeover is how long the others keep to the key they know while a host uses
// another one that nobody asked for.
const Takeover = 24 * time.Hour

// Host is a host of a network, or one that shall join: what the controller
// keeps of it, and what it answered last. A caller fills in what the function
// it calls is about.
type Host struct {
	Name          string
	Port          uint16         // that its interface listens on
	Endpoint      netip.AddrPort // where the others reach it, with a port; not valid for one that only connects to them
	EndpointSince time.Time
	PublicKey     string // that the others know; empty until the host has made one
	KeySince      time.Time
	RetireKey     string   // that it must not use any more
	Rules         []string // the kinds of firewall rules that it should have
	Placed        []string // the kinds that have been in place there
	Joined        time.Time
	Behind        bool      // it is not as it should be
	PushedAt      time.Time // when it was last told
	PushError     string    // what it said when it refused that
	RetryAt       time.Time // when it is told again then
	RulesError    string    // what its firewall said when it refused a rule
	RulesRetryAt  time.Time // when that is told again

	Revoked    bool
	Online     bool   // its agent is connected
	Silent     string // why it does not say what it holds although it is
	LastSeen   time.Time
	Agent      netip.Addr // where the connection of its agent comes from
	Module     string     // MemberOld or MemberOff when the agent cannot be asked, else empty
	NoFirewall bool       // the firewall module is off there, or cannot change what it finds

	ReadAt    time.Time // when it answered last; zero before the first time, when the rest is empty
	Key       string    // the public key that it uses
	Addresses []HostAddress
	Families  []string
	Firewall  FirewallState
	PortOpen  string
	Held      RuleStates
	Peers     map[string]Peer // by public key
}

// Peer is what a host knows of another host or of a device. Both times are
// those of the controller's clock.
type Peer struct {
	Handshake time.Time // when their last session began
	Heard     time.Time // when the bytes received from it last became more
}

// near reports whether a is in the network of an interface of h.
func (h Host) near(a netip.Addr) bool {
	return slices.ContainsFunc(h.Addresses, func(own HostAddress) bool { return own.holds(a) })
}

// holds reports whether the network of a has another host at the address b.
func (a HostAddress) holds(b netip.Addr) bool {
	return a.Address.Contains(b) && a.Address.Addr() != b
}

// mtuTo is the MTU of the interface that packets of h to a leave through: the
// one whose network holds a, else the one with the default route. It is 0 when
// h has not said.
func (h Host) mtuTo(a netip.Addr) int {
	mtu := 0
	for _, own := range h.Addresses {
		if own.holds(a) {
			return own.MTU
		}
		if own.Default && (mtu == 0 || own.MTU < mtu) {
			mtu = own.MTU
		}
	}
	return mtu
}

// Connected reports whether h had a working session with the peer that has
// key when it last answered, begun after since. A session often begins in the
// very second in which the hosts got their keys.
func (h Host) Connected(key string, since, now time.Time) bool {
	began := h.Peers[key].Handshake
	return now.Sub(h.ReadAt) <= fresh && h.ReadAt.Sub(began) < fresh && began.After(since.Add(-unsharp))
}

// hears reports whether packets of o have lately come in at h.
func (h Host) hears(o Host) bool { return h.ReadAt.Sub(h.Peers[o.PublicKey].Heard) < fresh }

// later is the later one of two times.
func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// orNil is t, or nil when it is zero.
func orNil(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func orZero(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}
