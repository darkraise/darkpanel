package rules

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"github.com/darkraise/darkpanel/internal/modules/baseline/facts"
	"github.com/darkraise/darkpanel/internal/modules/firewall"
)

// host is a host as the rules see it. No part of its facts is nil.
type host struct {
	Answers
	rows        Rows
	joined, now time.Time

	view  *firewall.ExposureView // of the firewall module, else of the facts; nil when neither answered
	blind string                 // why nothing is known of the ports
	ports []port                 // what listens
	ssh   map[int]bool           // the TCP ports that SSH listens on
	own   map[socket]bool        // whether Darkpanel alone listens there, for each listener of the facts
	api   []apiPort              // where Docker's API answers
	waits map[string][]wait      // the updates that wait by their vendor, the security fixes under ""; nil when they could not be read
}

func newHost(a Answers, rows Rows, joined, now time.Time) *host {
	h := &host{Answers: a, rows: rows, joined: joined, now: now}
	f := &h.Facts
	f.Failed = slices.Clone(f.Failed)
	for _, part := range []struct {
		name string
		read bool
	}{
		{facts.PartOS, f.OS != nil}, {facts.PartSSH, f.SSH != nil}, {facts.PartAccounts, f.Accounts != nil}, {facts.PartKeys, f.Keys != nil},
		{facts.PartSudo, f.Sudo != nil}, {facts.PartApt, f.Apt != nil}, {facts.PartPackages, f.Packages != nil}, {facts.PartListeners, f.Listeners != nil},
		{facts.PartDocker, f.Docker != nil}, {facts.PartFiles, f.Files != nil}, {facts.PartSecrets, f.Secrets != nil}, {facts.PartSetuid, f.Setuid != nil},
		{facts.PartKernel, f.Kernel != nil}, {facts.PartSysctls, f.Sysctls != nil},
	} {
		if !part.read && !h.gap(part.name).all {
			f.Failed = append(f.Failed, facts.Gap{Part: part.name})
		}
	}
	f.OS, f.SSH, f.Keys, f.Apt = cmp.Or(f.OS, &facts.OS{}), cmp.Or(f.SSH, &facts.SSH{}), cmp.Or(f.Keys, &facts.Keys{}), cmp.Or(f.Apt, &facts.Apt{})
	f.Docker, f.Setuid, f.Kernel = cmp.Or(f.Docker, &facts.Docker{}), cmp.Or(f.Setuid, &facts.Setuid{}), cmp.Or(f.Kernel, &facts.Kernel{})
	h.readPorts()
	h.readHolders()
	h.readAPI()
	h.readWaits()
	return h
}

// gap is why a part of the facts is missing, or some of it.
type gap struct {
	why string // "" when the part is whole
	all bool   // nothing of it was read
	cut bool   // it is whole up to a limit
}

func (h *host) gap(part string) gap {
	var some string
	for _, g := range h.Facts.Failed {
		switch {
		case g.Part != part:
		case !g.Partly:
			return gap{why: unread(g.Reason), all: true}
		default:
			some = unread(g.Reason)
		}
	}
	if some == "" && slices.Contains(h.Facts.Cut, part) {
		return gap{why: h.rest(part), cut: true}
	}
	return gap{why: some}
}

// rest says of which things the host has more than are looked at.
func (h *host) rest(part string) string {
	n, things := 0, ""
	switch part {
	case facts.PartSSH:
		n, things = facts.MaxPasswords, "accounts with a password"
	case facts.PartAccounts:
		n, things = facts.MaxAccounts, "accounts"
	case facts.PartKeys:
		n, things = facts.MaxKeys, "SSH keys"
	case facts.PartListeners:
		n, things = facts.MaxListeners, "listening ports"
	case facts.PartDocker:
		if len(h.Facts.Docker.Containers) < facts.MaxContainers {
			return fmt.Sprintf("A container has more than %d mounts; the rest was not looked at.", facts.MaxMounts)
		}
		n, things = facts.MaxContainers, "containers"
	case facts.PartFiles, facts.PartSecrets:
		n, things = facts.MaxFiles, "such files"
	case facts.PartSetuid:
		n, things = facts.MaxSetuid, "such files"
	default:
		return "The host has more of these than are looked at."
	}
	return fmt.Sprintf("The host has more than %d %s; the rest was not looked at.", n, things)
}

// ownKernel says that a check of the kernel can be made. A container has the
// kernel of the machine around it.
func (h *host) ownKernel() (verdict, bool) {
	if g := h.gap(facts.PartOS); g.all {
		return unknown(g.why), false
	}
	if h.Facts.OS.Container != "" {
		return skipped("This host is a container. Its kernel belongs to the machine around it."), false
	}
	return verdict{}, true
}
