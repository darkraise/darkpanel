package mesh

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
)

// The states of a host in a network.
const (
	MemberRevoked  = "revoked"
	MemberOffline  = "offline"  // its agent is not connected
	MemberSilent   = "silent"   // its agent is connected and does not answer
	MemberOld      = "old"      // its agent does not know this module
	MemberOff      = "off"      // the module is turned off there
	MemberKey      = "key"      // it uses a key that the others do not know
	MemberRefused  = "refused"  // it refused the change
	MemberFirewall = "firewall" // its firewall refused a rule
	MemberWorking  = "working"
	MemberCurrent  = "current"
)

// The states of the connection between two hosts.
const (
	PairConnected  = "connected"
	PairUnknown    = "unknown"    // one of them is not there
	PairWaiting    = "waiting"    // one of them is not set up as it should be
	PairImpossible = "impossible" // neither has an address
	PairConnecting = "connecting"
	PairDown       = "down"
)

// The states of a device at one of its hosts.
const (
	DeviceRemoved    = "removed" // the host still lets it in
	DeviceConnected  = "connected"
	DeviceOldKey     = "old-key" // it knows a key that the host does not use any more
	DeviceOldAddress = "old-address"
	DeviceBlocked    = "blocked" // the host is not there, or lets nobody in
	DeviceSeen       = "seen"    // it was connected before
	DeviceNever      = "never"
)

// The states of a network.
const (
	NetworkAttention = "attention"
	NetworkWorking   = "working"
	NetworkWaiting   = "waiting"
	NetworkOK        = "ok"
)

// Standing is the state of a host in a network.
type Standing struct {
	State   string
	Detail  string     // in words, and where the host refused something its own
	Since   *time.Time // when it went offline
	RetryAt *time.Time // when it is told again after it refused
}

// MemberState is how h stands in its network. The first state that holds
// counts.
func MemberState(h Host, now time.Time) Standing {
	switch {
	case h.Revoked:
		return Standing{State: MemberRevoked, Detail: "Revoked"}
	case !h.Online:
		return Standing{State: MemberOffline, Detail: "Offline", Since: orNil(h.LastSeen)}
	case h.Module == MemberOld:
		return Standing{State: MemberOld, Detail: "Update its agent"}
	case h.Module == MemberOff:
		return Standing{State: MemberOff, Detail: "Turned off on this host"}
	case now.Sub(later(h.ReadAt, h.Joined)) > fresh && h.Silent != "":
		// Only here, because a host without the module is not asked.
		return Standing{State: MemberSilent, Detail: "It does not say what it holds: " + h.Silent, Since: orNil(h.ReadAt)}
	case now.Sub(later(h.ReadAt, h.Joined)) > fresh: // it has just come back, or so has the controller
		return Standing{State: MemberOffline, Detail: "Offline", Since: orNil(h.ReadAt)}
	case h.Key != "" && h.Key == h.RetireKey && !h.RetryAt.IsZero():
		detail := h.Name + " uses a key it must not use"
		if h.PushError != "" {
			detail += ": " + h.PushError
		}
		return Standing{State: MemberKey, Detail: detail, RetryAt: orNil(h.RetryAt)}
	case h.usesUnknownKey():
		in := span(h.KeySince.Add(Takeover).Sub(now))
		return Standing{State: MemberKey, Detail: fmt.Sprintf("%s uses another key than Darkpanel knows. It is taken over in %s.", h.Name, in)}
	case h.PushError != "":
		return Standing{State: MemberRefused, Detail: h.PushError, RetryAt: orNil(h.RetryAt)}
	case h.RulesError != "":
		return Standing{State: MemberFirewall, Detail: h.RulesError, RetryAt: orNil(h.RulesRetryAt)}
	case h.Behind && later(h.RetryAt, h.RulesRetryAt).After(now): // it took the change, so nothing of it was refused
		return Standing{State: MemberWorking, Detail: "Something on " + h.Name + " undoes what Darkpanel sets up there", RetryAt: orNil(later(h.RetryAt, h.RulesRetryAt))}
	case h.Behind || h.ReadAt.IsZero():
		return Standing{State: MemberWorking, Detail: "Setting up"}
	}
	return Standing{State: MemberCurrent, Detail: "Up to date"}
}

// usesUnknownKey reports whether h answered another key than the one the others
// know, since that one was stored. A key to be retired gives way at once.
func (h Host) usesUnknownKey() bool {
	return h.Key != "" && h.PublicKey != "" && h.Key != h.PublicKey && h.Key != h.RetireKey &&
		h.PublicKey != h.RetireKey && h.ReadAt.After(h.KeySince)
}

// RemovalState is how far h is with a network that it has to take down.
func RemovalState(h Host) (state, detail string) {
	switch {
	case h.Revoked:
		return MemberRevoked, "Revoked: it keeps the interface until Darkpanel is uninstalled there"
	case !h.Online:
		return MemberOffline, fmt.Sprintf("When %s is back", h.Name)
	case h.Module == MemberOld:
		return MemberOld, "Update its agent"
	case h.Module == MemberOff:
		return MemberOff, "Turned off on this host"
	case h.Silent != "":
		return MemberSilent, fmt.Sprintf("When %s answers again", h.Name)
	case h.PushError != "":
		return MemberRefused, h.PushError
	}
	return MemberWorking, "Being removed"
}

// Unread says why h, which did not answer just now, did not.
func Unread(h Host) string {
	switch {
	case !h.Online:
		return absent(h, MemberOffline)
	case h.Module != "":
		return absent(h, h.Module)
	}
	return absent(h, MemberSilent) + ": " + h.Silent
}

// absent says why nothing is known of h, whose state is that, or nothing.
func absent(h Host, state string) string {
	switch state {
	case MemberRevoked:
		return h.Name + " is revoked"
	case MemberOffline:
		return h.Name + " is offline"
	case MemberSilent:
		return h.Name + " does not answer"
	case MemberOld:
		return "The agent of " + h.Name + " is too old"
	case MemberOff:
		return "WireGuard is turned off on " + h.Name
	}
	return ""
}

// pending says why h, whose state is that, may not know what the others know,
// or nothing.
func pending(h Host, state string) string {
	switch state {
	case MemberKey:
		return h.Name + " uses a key the others do not know"
	case MemberRefused, MemberWorking:
		return h.Name + " has not taken the last change yet"
	}
	return ""
}

// Verdict is the state of a connection, why it is not connected, and what to
// do about it or what may be the cause.
type Verdict struct{ State, Why, Hint string }

// way is one of the two ways a connection can begin: from sends to the address
// of at.
type way struct{ at, from Host }

func waysOf(a, b Host) []way {
	return slices.DeleteFunc([]way{{at: a, from: b}, {at: b, from: a}}, func(w way) bool { return !w.at.Endpoint.IsValid() })
}

// PairState judges the connection between two hosts of a network. The first
// state that holds counts.
func PairState(a, b Host, now time.Time) Verdict {
	keys := later(a.KeySince, b.KeySince)
	if a.Connected(b.PublicKey, keys, now) || b.Connected(a.PublicKey, keys, now) {
		return Verdict{State: PairConnected}
	}
	ends := []Host{a, b}
	states := []string{MemberState(a, now).State, MemberState(b, now).State}
	for i, h := range ends {
		if why := absent(h, states[i]); why != "" {
			return Verdict{State: PairUnknown, Why: why}
		}
	}
	for i, h := range ends {
		if why := pending(h, states[i]); why != "" {
			return Verdict{State: PairWaiting, Why: why}
		}
	}
	ways := waysOf(a, b)
	if len(ways) == 0 {
		return Verdict{State: PairImpossible, Why: "Neither host has an address the other can reach",
			Hint: "Give one of them an address, or use Tailscale, which can relay."}
	}
	if now.Sub(later(a.PushedAt, b.PushedAt)) < 30*time.Second {
		return Verdict{State: PairConnecting}
	}
	why, hint := broken(ways)
	return Verdict{State: PairDown, Why: why, Hint: hint}
}

// broken is the first cause that explains why a session begins on none of
// ways.
func broken(ways []way) (why, hint string) {
	first := ways[0]
	if len(ways) == 1 && !first.routed() {
		return fmt.Sprintf("%s has no %s, and %s is reached at an %[2]s address", first.from.Name, first.family(), first.at.Name), ""
	}
	for _, w := range ways {
		if w.at.PortOpen == PortNo {
			return w.at.closed()
		}
	}
	if apart(ways) {
		return fmt.Sprintf("%s is a private address of %s", first.at.Endpoint.Addr(), first.at.Name),
			fmt.Sprintf("%s is not in that network. Choose an address of %s that %[1]s can reach.", first.from.Name, first.at.Name)
	}
	silent := slices.DeleteFunc(slices.Clone(ways), func(w way) bool { return w.at.hears(w.from) })
	if len(silent) == 0 {
		return fmt.Sprintf("%s hears %s, but its answers do not arrive", first.at.Name, first.from.Name),
			fmt.Sprintf("A firewall in front of %s may hold them back.", first.from.Name)
	}
	for _, w := range silent {
		if w.at.FirewallMode() == FirewallUnmanaged {
			return w.nothing(), fmt.Sprintf("Darkpanel cannot see whether %s lets %d/udp in.", w.at.Name, w.at.Port)
		}
	}
	for _, w := range silent {
		if w.at.endpointKind() == EndpointSeen {
			return w.nothing(), w.at.passedOn()
		}
	}
	w := silent[0]
	return w.nothing(), fmt.Sprintf("A firewall in front of %s, such as its provider's, may block %d/udp, its address may be wrong, or the clock of %s went back.",
		w.at.Name, w.at.Endpoint.Port(), w.from.Name)
}

func (w way) nothing() string {
	return fmt.Sprintf("Nothing from %s arrives at %s", w.from.Name, w.at.Name)
}

func (w way) family() string {
	if w.at.Endpoint.Addr().Is4() {
		return "IPv4"
	}
	return "IPv6"
}

// routed reports whether from has a route to the address of at, as far as a
// default route and the networks of its interfaces tell.
func (w way) routed() bool {
	return slices.Contains(w.from.Families, strings.ToLower(w.family())) || w.from.near(w.at.Endpoint.Addr())
}

// apart reports whether every address of ways is private and in no network of
// the other host.
func apart(ways []way) bool {
	return !slices.ContainsFunc(ways, func(w way) bool {
		a := w.at.Endpoint.Addr()
		return !a.IsPrivate() || w.from.near(a)
	})
}

// Apart reports whether two hosts may not reach each other because the
// addresses they have are private, and the other one is not in that network.
func Apart(a, b Host) bool {
	ways := waysOf(a, b)
	return len(ways) > 0 && apart(ways)
}

func (h Host) endpointKind() string { return EndpointKind(h.Endpoint.Addr(), h.Addresses) }

// closed says that the firewall of h is in the way.
func (h Host) closed() (why, hint string) {
	return fmt.Sprintf("The firewall of %s does not let %d/udp in", h.Name, h.Port), "Put the rule back, or allow the port yourself."
}

// passedOn says what the address of h needs, which is on none of its
// interfaces.
func (h Host) passedOn() string {
	return fmt.Sprintf("%s belongs to its router or provider, which must pass %d/udp on.", h.Endpoint.Addr(), h.Endpoint.Port())
}

// Attached is a device as the controller keeps it for one of its hosts.
type Attached struct {
	PublicKey string
	Created   time.Time
	Removed   bool      // it is asked about only at hosts that may still let it in
	SeenAt    time.Time // when its last session with the host began, also if that was before a restart of the host
}

// DeviceState judges what a device is at the host h. The first state that
// holds counts.
func DeviceState(h Host, d Attached, now time.Time) Verdict {
	state := MemberState(h, now).State
	missing := cmp.Or(absent(h, state), pending(h, state))
	seen := later(d.SeenAt, h.Peers[d.PublicKey].Handshake)
	known := later(d.Created, seen) // when the device last had the key and the address right
	switch {
	case d.Removed:
		return Verdict{DeviceRemoved, stillIn(h.Name), missing}
	case h.Connected(d.PublicKey, time.Time{}, now):
		return Verdict{State: DeviceConnected, Why: "Connected"}
	case h.KeySince.After(known):
		return Verdict{State: DeviceOldKey, Why: "Needs the new key of " + h.Name}
	case h.EndpointSince.After(known) && !h.Endpoint.IsValid():
		return Verdict{State: DeviceOldAddress, Why: h.Name + " has no address a device can reach"}
	case h.EndpointSince.After(known):
		return Verdict{State: DeviceOldAddress, Why: "Needs the new address of " + h.Name}
	case missing != "":
		return Verdict{State: DeviceBlocked, Why: missing}
	case h.PortOpen == PortNo:
		why, hint := h.closed()
		return Verdict{DeviceBlocked, why, hint}
	case !seen.IsZero():
		return Verdict{State: DeviceSeen, Why: "Last seen " + span(now.Sub(seen)) + " ago"}
	}
	hint := fmt.Sprintf("Nothing from it has arrived at %s.", h.Name)
	switch h.endpointKind() {
	case EndpointPrivate:
		hint = fmt.Sprintf("It reaches %s only in the same network.", h.Endpoint.Addr())
	case EndpointSeen:
		hint = h.passedOn()
	}
	return Verdict{DeviceNever, "Never connected", hint}
}

func stillIn(hosts ...string) string {
	verb := " still lets it in"
	if len(hosts) > 1 {
		verb = " still let it in"
	}
	return "Removed; " + List(hosts) + verb
}

// DeviceSummary is the state of a device with these hosts: the first of theirs
// in the order of the constants. The second result gives the reasons at the
// hosts that it cannot reach, else the state in words.
func DeviceSummary(hosts []DeviceMember) (state, detail string) {
	if len(hosts) == 0 {
		return DeviceRemoved, "Removed"
	}
	order := []string{DeviceRemoved, DeviceConnected, DeviceOldKey, DeviceOldAddress, DeviceBlocked, DeviceSeen, DeviceNever}
	hosts = slices.SortedStableFunc(slices.Values(hosts), func(a, b DeviceMember) int {
		return cmp.Or(cmp.Compare(slices.Index(order, a.State), slices.Index(order, b.State)), orZero(b.SeenAt).Compare(orZero(a.SeenAt)))
	})
	var names, reasons []string
	for _, h := range hosts {
		names = append(names, h.Host)
		if h.State == DeviceOldKey || h.State == DeviceOldAddress || h.State == DeviceBlocked {
			reasons = append(reasons, h.Why)
		}
	}
	switch first := hosts[0]; {
	case first.State == DeviceRemoved:
		return DeviceRemoved, stillIn(names...)
	case len(reasons) > 0:
		return first.State, strings.Join(reasons, "; ")
	default:
		return first.State, first.Why
	}
}

// Summary is the state of a network.
type Summary struct {
	State            string
	Detail           string // what the state is about; empty when there is nothing to add
	Connected, Pairs int    // the pairs of hosts, without those that cannot reach each other
}

// NetworkState sums up a network of these hosts, whose devices have these
// states of their own. The first state that holds counts.
func NetworkState(hosts []Host, devices []string, now time.Time) Summary {
	var s Summary
	var trouble, away, never []string
	ready, busy := 0, false
	for _, h := range hosts {
		switch state := MemberState(h, now).State; state {
		case MemberKey:
			trouble = append(trouble, h.Name+" uses another key")
		case MemberRefused:
			trouble = append(trouble, h.Name+" refused the change")
		case MemberFirewall:
			trouble = append(trouble, h.refusal())
		case MemberWorking:
			busy = true
		case MemberCurrent:
			ready++
		default:
			away = append(away, absent(h, state))
		}
	}
	for i, a := range hosts {
		for _, b := range hosts[i+1:] {
			s.Pairs++
			switch PairState(a, b, now).State {
			case PairConnected:
				s.Connected++
			case PairWaiting, PairConnecting:
				busy = true
			case PairDown:
				trouble = append(trouble, fmt.Sprintf("%s and %s are not connected", a.Name, b.Name))
			case PairImpossible:
				s.Pairs--
				never = append(never, fmt.Sprintf("%s and %s cannot reach each other", a.Name, b.Name))
			}
		}
	}
	devices = slices.DeleteFunc(slices.Clone(devices), func(state string) bool { return state == DeviceRemoved })
	switch {
	case len(trouble) > 0:
		s.State, s.Detail = NetworkAttention, trouble[0]
	case busy:
		s.State, s.Detail = NetworkWorking, fmt.Sprintf("%d of %s ready", ready, Count(len(hosts), "host"))
	case len(away) == 1:
		s.State, s.Detail = NetworkWaiting, away[0]
	case len(away) > 1:
		more := "1 more host is"
		if len(away) > 2 {
			more = fmt.Sprintf("%d more hosts are", len(away)-1)
		}
		s.State, s.Detail = NetworkWaiting, fmt.Sprintf("%s, and %s not there", away[0], more)
	case len(hosts) == 1 && len(devices) > 0:
		connected := len(slices.DeleteFunc(slices.Clone(devices), func(state string) bool { return state != DeviceConnected }))
		s.State, s.Detail = NetworkOK, fmt.Sprintf("%s, %d connected", Count(len(devices), "device"), connected)
	case len(hosts) == 1:
		s.State, s.Detail = NetworkOK, "No other host yet"
	case len(never) > 0:
		s.State, s.Detail = NetworkOK, never[0]
	default:
		s.State = NetworkOK
	}
	return s
}
