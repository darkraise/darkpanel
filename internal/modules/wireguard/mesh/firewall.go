package mesh

import (
	"fmt"
	"slices"
)

// What the firewall of a host is.
const (
	FirewallOn        = "on"
	FirewallOff       = "off"       // UFW is there and not active
	FirewallUnmanaged = "unmanaged" // it is none that Darkpanel can change
)

// Whether a host lets the others in to its UDP port, beside PortUnknown,
// FirewallOff and FirewallUnmanaged.
const (
	PortOpened  = "open"
	PortByOther = "other" // by another rule than the network's
	PortClosed  = "closed"
	PortNone    = "none" // it has no address, so nobody has to get in
)

// What is said of a firewall rule, beside RuleOther.
const (
	RulePlaced  = "placed"
	RuleDeleted = "deleted" // by a person
	RuleRefused = "refused" // the firewall did not take it, or keeps it
	RuleNone    = "none"
)

// FirewallMode is what the firewall of h is, and empty until h has answered.
func (h Host) FirewallMode() string {
	switch {
	case h.ReadAt.IsZero():
		return ""
	case h.NoFirewall || !h.Firewall.Installed:
		return FirewallUnmanaged
	case !h.Firewall.Active:
		return FirewallOff
	}
	return FirewallOn
}

// PortState is whether h lets the others in to its UDP port. The first that
// holds counts.
func (h Host) PortState() string {
	mode := h.FirewallMode()
	switch {
	case !h.Endpoint.IsValid():
		return PortNone
	case mode == FirewallUnmanaged || mode == FirewallOff:
		return mode
	case h.PortOpen == PortNo:
		return PortClosed
	case h.PortOpen == PortYes && h.Held.Port != RuleHeld && h.Held.Port != RulePart:
		return PortByOther
	case h.PortOpen == PortYes:
		return PortOpened
	}
	return PortUnknown
}

// RuleState is what is said of the rule of a kind on h.
func (h Host) RuleState(kind string) string {
	held, wanted, placed := h.Held.Of(kind), slices.Contains(h.Rules, kind), slices.Contains(h.Placed, kind)
	switch {
	case h.FirewallMode() == FirewallUnmanaged:
		return RuleNone
	case h.RulesError != "" && (wanted && held == RuleMissing && !placed || wanted && h.Outdated(kind) || !wanted && h.Held.There(kind)):
		return RuleRefused
	case wanted && placed && (held == RuleMissing || held == RulePart):
		return RuleDeleted
	case held == RuleOther:
		return RuleOther
	case h.Held.There(kind):
		return RulePlaced
	}
	return RuleNone
}

// refusal says which rule the firewall of h refused.
func (h Host) refusal() string {
	rules := map[string]string{
		KindPort:    fmt.Sprintf("the rule for %d/udp", h.Port),
		KindHosts:   "the rule that lets hosts in",
		KindDevices: "the rule that lets devices in",
	}
	for _, kind := range Kinds {
		if h.RuleState(kind) != RuleRefused {
			continue
		}
		if slices.Contains(h.Rules, kind) {
			return fmt.Sprintf("The firewall of %s refused %s", h.Name, rules[kind])
		}
		return fmt.Sprintf("The firewall of %s keeps %s", h.Name, rules[kind])
	}
	return fmt.Sprintf("The firewall of %s refused a rule", h.Name)
}
