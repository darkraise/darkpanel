package dockerfw

import (
	"strings"

	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
)

// What has become of the gate's table.
const (
	TableLoaded    = "loaded"
	TableMissing   = "missing"
	TableDifferent = "different"
)

// Forwarding says whether the kernel forwards packets, which Docker needs before
// it starts with nftables and does not turn on by itself there.
type Forwarding struct {
	IPv4     Forwards  `json:"ipv4"`
	IPv6     *Forwards `json:"ipv6,omitempty" jsonschema:"nullable" jsonschema_description:"Only while a Docker network has IPv6."`
	AcceptRA []string  `json:"acceptRa,omitempty" jsonschema_description:"The interfaces that lose their IPv6 route when forwarding is turned on."`
}

// Forwards is one family of Forwarding.
type Forwards struct {
	Now    bool   `json:"now"`
	AtBoot bool   `json:"atBoot"`
	OffIn  string `json:"offIn,omitempty" jsonschema_description:"The file that turns it off at boot, after every file in which the command of the health issues could turn it on."`
}

// lacks reports whether Forwarding.Command has something to do for the family.
func (f Forwards) lacks() bool { return !f.Now || !f.AtBoot && f.OffIn == "" }

const (
	// ForwardingFile is where Forwarding.Command writes.
	ForwardingFile = "/etc/sysctl.d/60-docker-forwarding.conf"
	// ForwardingLines are what turns forwarding on in it.
	ForwardingLines = forwards4 + "\n" + forwardsDefault6 + "\n" + forwards6 + "\n"

	forwards4        = "net.ipv4.ip_forward = 1"
	forwardsDefault6 = "net.ipv6.conf.default.forwarding = 1"
	forwards6        = "net.ipv6.conf.all.forwarding = 1"
)

// Command turns on, now and at boot, what a Docker on nftables needs and f
// lacks, "" for nothing. It adds to its file, which can hold lines of an earlier
// call. What a later file turns off again it does not write in vain.
func (f Forwarding) Command() string {
	var lines []string
	// The kernel drops the learned route at the moment forwarding goes on.
	for _, name := range f.AcceptRA {
		key := "net.ipv6.conf." + name + ".accept_ra"
		if strings.Contains(name, ".") {
			key = "net/ipv6/conf/" + name + "/accept_ra"
		}
		lines = append(lines, key+" = 2")
	}
	if f.IPv4.lacks() {
		lines = append(lines, forwards4)
	}
	if f.IPv6 != nil && f.IPv6.lacks() {
		lines = append(lines, forwardsDefault6, forwards6)
	}
	if len(lines) == 0 {
		return ""
	}
	return "printf '%s\\n' '" + strings.Join(lines, "' '") + "' | sudo tee -a " + ForwardingFile + " && sudo sysctl -p " + ForwardingFile
}

// offAgain is the sentence that names the file to change by hand.
func (f Forwards) offAgain() string {
	if f.OffIn == "" {
		return ""
	}
	return " " + f.OffIn + " turns it off: change it there."
}

// HealthNFTInput is everything HealthNFT and HealthNext read, filled by the
// caller as HealthInput is.
type HealthNFTInput struct {
	HealthInput
	// Table is what has become of the gate's table, "" where none is wanted, and
	// Chain the first chain in which it differs.
	Table, Chain string
	// Unit is true when the unit that loads the table at boot is there and on.
	Unit bool
	// Routed is true while UFW lets routed traffic pass by default, and Opens while
	// rules of its own open published ports without Darkpanel's table. Unsure is true
	// when nobody can tell whether they do.
	Routed, Opens, Unsure bool
	// NoMarkLine are the families in which UFW lacks the line for the gate's
	// mark, and NoReplies those in which it does not let a packet of an open
	// connection through to a container.
	NoMarkLine, NoReplies []fwstate.Family
	// ForeignRules are the rules of others in DOCKER-USER.
	ForeignRules []string
	// Missing is what Docker's tables lack, Unread what Darkpanel does not know of
	// them, and Unlisted those that nft did not list.
	Missing, Unread, Unlisted []string
	Forwarding                Forwarding
	// NoIPForward is true when Docker is told not to look at forwarding.
	NoIPForward bool
	// NFTables is true while nftables.service runs and starts at boot.
	NFTables bool
}

const hlNoUnit = "Darkpanel's table is not loaded at boot: its unit is missing or off."

// HealthNFT is Health for a host whose Docker keeps its rules in nftables: the
// gate, UFW's line for its mark, Docker's own tables and what they need take the
// place of the block, its chains and FORWARD.
func HealthNFT(in HealthNFTInput) []Issue {
	var out []Issue
	add := func(level Level, reason, detail string, repairable bool) {
		out = append(out, Issue{Level: level, Reason: reason, Detail: detail, Repairable: repairable})
	}
	switch in.Table {
	case TableMissing:
		detail := "Published ports are closed, and containers have no connections."
		switch {
		case in.Routed || in.UFWOff:
			detail = "UFW lets routed traffic pass, so published ports are open."
		case in.Unsure:
			detail = "Published ports may be open: who reaches them cannot be told. Containers have no connections."
		case in.Opens:
			detail = "Published ports are closed but for those that rules of UFW open, and containers have no connections."
		}
		add(Broken, "Darkpanel's table for Docker is not loaded.", detail, true)
	case TableDifferent:
		add(Broken, "Darkpanel's table for Docker differs from the stored rules.", "Chain "+in.Chain+".", true)
	}
	if in.Want {
		for _, f := range in.NoMarkLine {
			add(Broken, "UFW lacks the rule for traffic that Darkpanel's table allows ("+hlFamilyName(f)+").", "Containers have no connections.", true)
		}
		for _, f := range in.NoReplies {
			before := "/etc/ufw/before.rules"
			if f == fwstate.V6 {
				before = "/etc/ufw/before6.rules"
			}
			add(Broken, "UFW lacks the rule for replies to containers ("+hlFamilyName(f)+").", before+" does not accept established forwarded traffic.", false)
		}
	}
	if len(in.Missing) > 0 {
		out = append(out, Issue{Level: Broken, Reason: "Docker's nftables rules are incomplete.", Detail: "Missing: " + strings.Join(in.Missing, ", ") + ".",
			Command: "sudo systemctl restart docker"})
	}
	out = append(out, hlForwardingNow(in)...)
	out = append(out, hlIncoming(in.HealthInput)...)
	if in.Want && in.Routed {
		add(Degraded, "UFW lets routed traffic pass by default.", "If Darkpanel's table fails to load, published ports are open.", true)
	}
	if in.Table != "" && !in.Unit {
		detail := "After the next start published ports stay closed until the agent runs."
		switch {
		case in.Routed || in.UFWOff:
			detail = "After the next start published ports are open until the agent runs."
		case in.Unsure:
			detail = "After the next start published ports may be open until the agent runs."
		case in.Opens:
			detail = "After the next start published ports that rules of UFW open are open until the agent runs."
		}
		add(Degraded, hlNoUnit, detail, true)
	}
	out = append(out, hlNextStart(in)...)
	out = append(out, hlSettings(in.HealthInput)...)
	if len(in.ForeignRules) > 0 {
		add(Degraded, "DOCKER-USER holds rules that stop working at the next start.", strings.Join(in.ForeignRules, "; "), false)
	}
	if len(in.Unread) > 0 {
		add(Degraded, "Docker's tables have parts that Darkpanel does not know.",
			strings.Join(in.Unread, ", ")+". Who reaches published ports cannot be told until Darkpanel is updated.", false)
	}
	if len(in.Unlisted) > 0 {
		add(Degraded, "Docker's tables could not be read.",
			strings.Join(in.Unlisted, ", ")+". Who reaches published ports cannot be told until nft lists them.", false)
	}
	out = append(out, hlUnprotected(in.HealthInput)...)
	if !in.IPv6 {
		for _, n := range in.Facts.Networks {
			if n.IPv6 {
				add(Degraded, "IPV6=no in /etc/default/ufw: UFW drops the IPv6 traffic of Docker network "+n.Name, "", false)
			}
		}
	}
	return append(out, hlUFWOff(in.HealthInput)...)
}

// HealthNext reports what a host whose Docker still uses iptables lacks for its
// next start, which will use nftables, beside what Health says.
func HealthNext(in HealthNFTInput) []Issue {
	var out []Issue
	reason := ""
	switch {
	case in.Table == TableMissing || in.Table == TableDifferent:
		reason = "Docker starts with nftables next, and Darkpanel's table is not loaded."
	case in.Table != "" && !in.Unit:
		reason = hlNoUnit
	}
	if reason != "" {
		out = append(out, Issue{Level: Degraded, Reason: reason, Detail: "Do not restart the host yet.", Repairable: true})
	}
	return append(append(out, hlForwardingNow(in)...), hlNextStart(in)...)
}

func hlForwardingNow(in HealthNFTInput) []Issue {
	var out []Issue
	if !in.Forwarding.IPv4.Now {
		detail := "Containers have no connections, and Docker does not start again."
		if in.NoIPForward {
			detail = "Containers have no connections."
		}
		out = append(out, Issue{Level: Broken, Reason: "IPv4 forwarding is off.", Detail: detail, Command: "sudo sysctl -w net.ipv4.ip_forward=1"})
	}
	if f := in.Forwarding.IPv6; f != nil && !f.Now {
		detail := "Containers have no IPv6 connections, and Docker loses its networks with IPv6 at its next start."
		if in.NoIPForward {
			detail = "Containers have no IPv6 connections."
		}
		out = append(out, Issue{Level: Broken, Reason: "IPv6 forwarding is off.", Detail: detail, Command: in.Forwarding.Command()})
	}
	return out
}

// hlNextStart is what goes wrong when the host or Docker starts again.
func hlNextStart(in HealthNFTInput) []Issue {
	var out []Issue
	add := func(reason, detail, command string) {
		out = append(out, Issue{Level: Degraded, Reason: reason, Detail: detail, Command: command})
	}
	if !in.Forwarding.IPv4.AtBoot {
		detail := "After the next start Docker does not start."
		if in.NoIPForward {
			detail = "After the next start containers have no connections."
		}
		add("IPv4 forwarding is not turned on at boot.", detail+in.Forwarding.IPv4.offAgain(), in.Forwarding.Command())
	}
	if f := in.Forwarding.IPv6; f != nil && !f.AtBoot {
		detail := "After the next start Docker loses its networks with IPv6."
		if in.NoIPForward {
			detail = "After the next start containers have no IPv6 connections."
		}
		add("IPv6 forwarding is not turned on at boot.", detail+f.offAgain(), in.Forwarding.Command())
	}
	for _, name := range in.Forwarding.AcceptRA {
		add(name+" loses its IPv6 route when forwarding is turned on.", "The kernel then drops the route it learned from the router.", in.Forwarding.Command())
	}
	if in.NFTables {
		add("nftables.service is running.", "Stopping or restarting it clears every firewall rule of this host.", "sudo systemctl disable nftables")
	}
	return out
}
