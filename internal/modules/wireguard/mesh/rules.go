package mesh

import (
	"crypto/sha256"
	"encoding/base32"
	"net/netip"
	"slices"
	"strconv"

	"github.com/darkraise/darkpanel/internal/modules/firewall/model"
)

// The kinds of firewall rules that a network has on a host.
const (
	KindPort    = "port"    // lets anybody in to the UDP port
	KindHosts   = "hosts"   // lets the other hosts in to every port
	KindDevices = "devices" // lets the devices in to every port
)

// Kinds are all kinds of rules.
var Kinds = [...]string{KindPort, KindHosts, KindDevices}

// RulePrefix is how the id of every rule of a WireGuard network begins.
const RulePrefix = "0WG0"

// RuleID is the id of the rule of a kind on every host of the network with the
// id network.
func RuleID(network, kind string) string {
	sum := sha256.Sum256([]byte("darkpanel/wireguard/" + network + "/" + kind))
	crockford := base32.NewEncoding("0123456789ABCDEFGHJKMNPQRSTVWXYZ")
	return RulePrefix + crockford.EncodeToString(sum[:])[:22]
}

// RuleLabel is what the rules of the network name are called on the Firewall
// page. It also tells those apart that a network of the same name left behind.
func RuleLabel(name string) string { return "WireGuard " + name }

// Rule is the rule of a kind for a host of the network with that id, name and
// range, whose interface listens on port. It has no comment, because
// firewall.rules.apply gives it the label.
func Rule(kind, network, name string, r netip.Prefix, port uint16) model.Rule {
	rule := model.Rule{
		ID: RuleID(network, kind), Action: model.ActionAllow, Direction: model.DirIn, Proto: model.ProtoAny,
		From: model.Any, To: model.Any, InIface: Interface(name), Family: model.FamilyV4,
	}
	switch kind {
	case KindPort:
		rule.Proto, rule.ToPort, rule.InIface, rule.Family = model.ProtoUDP, strconv.Itoa(int(port)), "", model.FamilyBoth
	case KindHosts:
		rule.From = HostHalf(r).String()
	case KindDevices:
		rule.From = DeviceHalf(r).String()
	}
	return rule
}

// WantedRules are the kinds of rules that a host with this endpoint and so many
// devices should have. A host without an address needs no open port.
func WantedRules(endpoint netip.AddrPort, hostsOpen, devicesOpen bool, devices int) []string {
	var kinds []string
	if endpoint.IsValid() {
		kinds = append(kinds, KindPort)
	}
	if hostsOpen {
		kinds = append(kinds, KindHosts)
	}
	if devicesOpen && devices > 0 {
		kinds = append(kinds, KindDevices)
	}
	return kinds
}

// Of is how the host holds the rule of a kind.
func (r RuleStates) Of(kind string) string {
	switch kind {
	case KindPort:
		return r.Port
	case KindHosts:
		return r.Hosts
	}
	return r.Devices
}

// There reports whether the host has a rule under the id of a kind, whatever it
// says.
func (r RuleStates) There(kind string) bool {
	is := r.Of(kind)
	return is == RuleHeld || is == RulePart || is == RuleChanged
}

// Outdated reports whether the rule that h has of a kind is to be replaced. When
// one that was in place covers a single address family, a person has deleted the
// other half of it, and that stays so.
func (h Host) Outdated(kind string) bool {
	is := h.Held.Of(kind)
	return is == RuleChanged || is == RulePart && !slices.Contains(h.Placed, kind)
}

// RulesToAdd are the kinds that h should have and lacks. One that has been in
// place was deleted by a person and stays so, and nothing is added where
// another rule says the same or where UFW is not installed.
func (h Host) RulesToAdd() []string {
	var kinds []string
	for _, kind := range h.Rules {
		if h.Firewall.Installed && h.Held.Of(kind) == RuleMissing && !slices.Contains(h.Placed, kind) {
			kinds = append(kinds, kind)
		}
	}
	return kinds
}
