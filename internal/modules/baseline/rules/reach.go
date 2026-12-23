package rules

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/darkraise/darkpanel/internal/modules/baseline/facts"
	"github.com/darkraise/darkpanel/internal/modules/firewall"
	"github.com/darkraise/darkpanel/internal/modules/firewall/exposure"
)

// How far a stranger gets with a connection to a port, the furthest first. The
// first three are the exposure's own words.
const (
	reachOpen    = "open"    // in, at a public address
	reachInside  = "inside"  // in, at a private address: a router or the provider decides who gets that far
	reachUnknown = "unknown" // nobody can tell
	reachLimited = "limited" // not in
	reachNone    = "not listening"
)

var reaches = []string{reachOpen, reachInside, reachUnknown, reachLimited, reachNone}

// port is a port that something listens on.
type port struct {
	proto  string
	number int
	reach  string
	why    string // why the reach is unknown
	origin string // whose rule lets a stranger in, in the exposure's words
	row    firewall.ExposureRow
}

func (p port) String() string { return fmt.Sprintf("%d/%s", p.number, p.proto) }

// socket is a port by its protocol and number.
type socket struct {
	proto  string
	number int
}

// readPorts takes the ports from the firewall module, or from the facts where
// that module does not answer.
func (h *host) readPorts() {
	switch {
	case h.Exposure.Answer != nil:
		h.view = h.Exposure.Answer
	case h.Facts.Exposure != nil:
		h.view = h.Facts.Exposure
	default:
		h.blind = h.gap(facts.PartExposure).why
		if h.blind == "" {
			h.blind = Reason("firewall", h.Exposure.Err)
		}
		return
	}
	if len(h.view.Unsupported) > 0 {
		h.blind = "The firewall of this host has rules Darkpanel cannot read: " + quoted(h.view.Unsupported[0])
		return
	}
	at := map[socket]int{}
	for _, row := range h.view.Rows {
		p := port{proto: row.Proto, number: int(row.Port), row: row}
		p.reach, p.why, p.origin = stranger(row)
		i, seen := at[socket{p.proto, p.number}]
		switch {
		case !seen:
			at[socket{p.proto, p.number}] = len(h.ports)
			h.ports = append(h.ports, p)
		case further(p.reach, h.ports[i].reach):
			h.ports[i] = p
		}
	}
	slices.SortFunc(h.ports, func(a, b port) int { return cmp.Or(a.number-b.number, strings.Compare(a.proto, b.proto)) })
}

func further(a, b string) bool { return slices.Index(reaches, a) < slices.Index(reaches, b) }

// stranger is how far a stranger gets at one address of a port, and whose rule
// lets him.
func stranger(row firewall.ExposureRow) (reach, why, origin string) {
	i := slices.IndexFunc(row.Classes, func(v exposure.Verdict) bool { return v.Class == "internet" })
	if i < 0 {
		return reachUnknown, unread(""), ""
	}
	switch v := row.Classes[i]; v.Stranger {
	case reachOpen, reachInside:
		return v.Stranger, "", v.Origin
	case "refused", "unreachable":
		return reachLimited, "", ""
	default:
		return reachUnknown, unjudged(v.Note), ""
	}
}

// unjudged says that a rule of the firewall cannot be evaluated.
func unjudged(note string) string {
	if note == "" {
		return "The firewall of this host has a rule Darkpanel cannot judge."
	}
	return "The firewall of this host has a rule Darkpanel cannot judge: " + quoted(note)
}

// unlisted is why ports that containers publish may be missing among the
// ports, "" when none is. Without Docker's socket there are none.
func (h *host) unlisted() string {
	if h.view == nil || h.view.DockerUnavailable == "" || !h.gap(facts.PartDocker).all && !h.Facts.Docker.Present {
		return ""
	}
	return "The ports that containers publish could not be read: " + quoted(h.view.DockerUnavailable)
}

// reach is how far a stranger gets with a connection to a port, and why
// nobody can tell.
func (h *host) reach(proto string, number int) (reach, why string) {
	if h.blind != "" {
		return reachUnknown, h.blind
	}
	if i := slices.IndexFunc(h.ports, func(p port) bool { return p.proto == proto && p.number == number }); i >= 0 {
		return h.ports[i].reach, h.ports[i].why
	}
	if why := h.unlisted(); why != "" {
		return reachUnknown, why
	}
	return reachNone, ""
}

// sshReach is how far a stranger gets with a connection to SSH.
func (h *host) sshReach() (reach, why string) {
	reach = reachNone
	for _, number := range h.Facts.SSH.Ports {
		if r, w := h.reach("tcp", number); further(r, reach) {
			reach, why = r, w
		}
	}
	return reach, why
}

// readHolders notes which ports are SSH's, when that could not be read those of
// a program named sshd, and which are Darkpanel's.
func (h *host) readHolders() {
	h.ssh, h.own = map[int]bool{}, map[socket]bool{}
	for _, number := range h.Facts.SSH.Ports {
		h.ssh[number] = true
	}
	if h.gap(facts.PartSSH).all {
		for _, p := range h.ports {
			if p.proto == "tcp" && p.heldBy("sshd") {
				h.ssh[p.number] = true
			}
		}
	}
	for _, l := range h.Facts.Listeners {
		at := socket{l.Proto, l.Port}
		before, seen := h.own[at]
		h.own[at] = l.Own && (before || !seen)
	}
}

// heldBy reports whether a program of that name is behind a port.
func (p port) heldBy(name string) bool {
	return slices.Contains(strings.Split(p.row.Process, ", "), name)
}

// everyday reports whether a port is one that nobody holds against a host:
// SSH's, the web's, those every DHCP client listens on, the one at which
// systemd's resolver tells neighbours the host's name, as on Debian's images,
// the UDP ports that programs take at random, and Darkpanel's own. why is why it
// could be one all the same.
func (h *host) everyday(p port) (yes bool, why string) {
	switch {
	case p.proto == "tcp" && h.ssh[p.number], p.number == 80, p.number == 443:
		return true, ""
	case p.proto == "udp" && (p.number == 68 || p.number == 546 || p.number >= firstRandom):
		return true, ""
	case p.number == 5355 && p.heldBy("systemd-resolve"):
		return true, ""
	case p.row.Container != nil:
		return false, ""
	}
	if ssh := h.gap(facts.PartSSH); ssh.all && p.proto == "tcp" && p.heldBy("systemd") {
		return false, ssh.why // systemd holds SSH's port until somebody signs in
	}
	own, seen := h.own[socket{p.proto, p.number}]
	if why = h.gap(facts.PartListeners).why; seen && !own {
		why = ""
	}
	return own && why == "", why
}

// firstRandom is the first of the ports that a kernel hands out by itself.
const firstRandom = 32768

// processes are the names of the programs behind a socket. Where systemd holds
// one too, it alone counts, because the other comes and goes.
func processes(text string) []string {
	names := sorted(strings.Split(text, ", "))
	if slices.Contains(names, "systemd") {
		return []string{"systemd"}
	}
	return names
}
