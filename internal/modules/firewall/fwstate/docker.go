package fwstate

import (
	"slices"
	"strings"

	"github.com/darkraise/darkpanel/internal/platform/netfilter"
)

// The nftables tables that decide about containers on a host whose Docker keeps
// its rules in nftables.
const (
	DockerTable = "docker-bridges"   // Docker's own, one in the family ip and one in ip6
	GateTable   = "darkpanel_docker" // Darkpanel's, in the family inet
)

// UnknownChain starts the name of a chain that stands in DockerNFT's tables for
// Docker's base chains at one hook that Darkpanel does not know. The name goes on
// with the hook in capitals, and the chain holds one opaque rule for each.
const UnknownChain = "unknown-"

// DockerNFT is what those tables hold. A table that is there and could not be
// read has no chains, and its Incompatible says why.
type DockerNFT struct {
	Docker4, Docker6 *netfilter.Table  // ip and ip6 docker-bridges, nil when absent
	Gate4, Gate6     *netfilter.Table  // inet darkpanel_docker, the rules of each family; nil when absent
	GateHook         netfilter.NFTHook // where the gate's base chain stands
	Unknown          []string          // Docker's base chains Darkpanel does not know, or why the listing of a table cannot be followed
	Unlisted         []string          // the tables of Docker's that nft did not list, each with the reason
	Missing          []string          // known base chains and chains of a bridge that are not there
}

// Evaluated returns the rules of a family as the evaluator walks them: the tables
// of iptables and, where they are loaded, Docker's and Darkpanel's own in
// nftables. It is nil when the family's iptables tables were not read. What
// Darkpanel cannot read of Docker's table is in it with unread, and then nothing
// that it may decide is certain; without, a packet is judged by the rest.
func (l Loaded) Evaluated(f Family, unread bool) *netfilter.Ruleset {
	rs := l.V4
	if f == V6 {
		rs = l.V6
	}
	if rs == nil || l.NFT == nil {
		return rs
	}
	docker, gate := l.NFT.Docker4, l.NFT.Gate4
	if f == V6 {
		docker, gate = l.NFT.Docker6, l.NFT.Gate6
	}
	out := *rs
	out.Tables = slices.Clone(rs.Tables)
	if docker != nil && (unread || docker.Incompatible == "") {
		t := *docker
		t.Chains = walked(docker)
		for i := range t.Chains {
			if rules := t.Chains[i].Rules; !unread && slices.ContainsFunc(rules, netfilter.Rule.Opaque) {
				t.Chains[i].Rules = slices.DeleteFunc(slices.Clone(rules), netfilter.Rule.Opaque)
			}
		}
		out.Tables = append(out.Tables, t)
	}
	if gate != nil {
		out.Tables = append(out.Tables, *gate)
	}
	return &out
}

// walked returns the chains of one of Docker's tables but for those that only
// give a packet another source as it leaves.
func walked(t *netfilter.Table) []netfilter.Chain {
	return slices.DeleteFunc(slices.Clone(t.Chains), func(c netfilter.Chain) bool {
		return strings.HasPrefix(strings.ToLower(c.Name), "nat-postrouting")
	})
}

// Unread names what may decide about a packet and could not be read of Docker's
// tables: unknown is what Darkpanel does not know, each kind once however many
// bridges have it, and unlisted the tables that nft did not list.
func (d *DockerNFT) Unread() (unknown, unlisted []string) {
	if d == nil {
		return nil, nil
	}
	out := slices.Clone(d.Unknown)
	for _, t := range []struct {
		family string
		table  *netfilter.Table
	}{{"ip", d.Docker4}, {"ip6", d.Docker6}} {
		if t.table == nil {
			continue
		}
		for _, c := range walked(t.table) {
			chain, _, _ := strings.Cut(c.Name, "__")
			for _, r := range c.Rules {
				if !r.Opaque() || strings.HasPrefix(c.Name, UnknownChain) {
					continue
				}
				name := t.family + " " + DockerTable + " " + chain + ": " + strings.Join(r.Unsupported, ", ")
				if !slices.Contains(out, name) {
					out = append(out, name)
				}
			}
		}
	}
	return out, d.Unlisted
}
