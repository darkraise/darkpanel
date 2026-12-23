package loaded

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/darkraise/darkpanel/internal/lazyregexp"
)

// maxNFTLine bounds one line of nft output; nft prints far shorter ones.
const maxNFTLine = 1 << 20

// nftTable is one "table <family> <name>" line of `nft list tables`.
type nftTable struct{ Family, Name string }

// nftChain is one chain of `nft list table <family> <name>`.
type nftChain struct {
	Name   string
	Base   bool   // declared with "type ... hook ..."
	Hook   string // the hook of a base chain: "input", "forward", "ingress", ...
	Policy string // a base chain's policy as printed ("accept", "drop"); "" when none is printed
	Rules  int    // statements in the chain; a statement nft prints over several lines counts once
	// Trusts are the interfaces, "wg0", "wg*" or "*" for all, from which the
	// chain, or one that it jumps to, may let in what it does not name, as
	// nftFrom defines it.
	Trusts []string
	jumps  []nftJump
}

// nftJump hands what a statement applies to over to another chain.
type nftJump struct {
	from []string // as nftFrom returns them
	to   string
}

// parseNFTTables reads `nft list tables`. A line that is not exactly
// "table <family> <name>" is returned in bad, so the caller can report what
// it could not read instead of skipping a table.
func parseNFTTables(out []byte) (tables []nftTable, bad []string) {
	for line := range strings.Lines(string(out)) {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		f := strings.Fields(line)
		if len(f) != 3 || f[0] != "table" {
			bad = append(bad, line)
			continue
		}
		tables = append(tables, nftTable{Family: f[1], Name: f[2]})
	}
	return tables, bad
}

// parseNFTTable reads the chains of one table from `nft list table`
// output, and whether the table is dormant: it is at no hook then. It reads
// only what deciding a foreign hook needs: each chain's name, whether it is a
// base chain with its hook and policy, how many statements it holds and whom
// they let in. Sets, maps, flowtables and other objects are skipped. Output it
// cannot follow (unbalanced braces, an unterminated string, text outside the
// table block) is an error; no input panics.
func parseNFTTable(out []byte) (chains []nftChain, dormant bool, err error) {
	var (
		cur    *nftChain // the chain whose block is open
		depth  int       // braces open before the current line
		seen   bool      // the table block has been opened
		lineNo int
	)
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 0, 64<<10), maxNFTLine)
	for sc.Scan() {
		lineNo++
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		opens, closes, err := nftBraces(line)
		if err != nil {
			return nil, false, fmt.Errorf("loaded: nft line %d: %w", lineNo, err)
		}
		switch {
		case depth == 0:
			if seen || !strings.HasPrefix(line, "table ") || opens != 1 || closes != 0 {
				return nil, false, fmt.Errorf("loaded: nft line %d: want one table block, got %q", lineNo, truncate(line))
			}
			seen = true
		case depth == 1 && strings.HasPrefix(line, "flags "):
			dormant = slices.Contains(strings.Split(strings.TrimPrefix(line, "flags "), ","), "dormant")
		case depth == 1 && strings.HasPrefix(line, "chain ") && opens == 1 && closes == 0:
			name := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(line, "chain "), "{"))
			chains = append(chains, nftChain{Name: strings.Trim(name, `"`)})
			cur = &chains[len(chains)-1]
		case depth == 2 && cur != nil && line != "}":
			nftStatement(cur, line)
		}
		depth += opens - closes
		if depth < 0 {
			return nil, false, fmt.Errorf("loaded: nft line %d: unbalanced braces", lineNo)
		}
		if depth <= 1 {
			cur = nil
		}
	}
	if err := sc.Err(); err != nil {
		return nil, false, fmt.Errorf("loaded: nft output: %w", err)
	}
	if !seen || depth != 0 {
		return nil, false, errors.New("loaded: nft output: the table block is missing or not closed")
	}
	nftFollowJumps(chains)
	return chains, dormant, nil
}

// nftStatement reads one line at the top level of a chain block.
func nftStatement(c *nftChain, line string) {
	switch {
	case strings.HasPrefix(line, "type ") && strings.Contains(line, " hook "):
		c.Base = true
		c.Hook = nftWordAfter(line, "hook")
		if p := nftWordAfter(line, "policy"); p != "" {
			c.Policy = p
		}
	case strings.HasPrefix(line, "policy ") && c.Base:
		c.Policy = nftWordAfter(line, "policy")
	case strings.HasPrefix(line, "comment "), strings.HasPrefix(line, "devices "):
		// A chain's comment and a netdev chain's device list declare the
		// chain; they are not statements.
	default:
		c.Rules++
		line = nftCloseStrings(line)
		passes, jumps := nftPasses.MatchString(line), nftJumps.FindAllStringSubmatch(line, -1)
		if !passes && jumps == nil {
			return
		}
		from := nftFrom(line)
		if passes {
			c.Trusts = append(c.Trusts, from...)
		}
		for _, m := range jumps {
			if from != nil {
				c.jumps = append(c.jumps, nftJump{from: from, to: m[1]})
			}
		}
	}
}

var (
	// nftPasses finds a verdict that may let a packet through. A map by its
	// name, which is not read, may hold one, and so may the next line of a
	// statement that goes on.
	nftPasses = lazyregexp.New(`(?:^| )(?:accept|queue|synproxy|xt)(?:[ ,]|$)|vmap @|\{$`)
	nftJumps  = lazyregexp.New(`(?:^| )(?:jump|goto) ([^ ,]+)`)
	// nftMatches finds what a statement asks of a packet, an interface or
	// something else, with the value or the set it wants. A negation and a set
	// by its name are not found.
	nftMatches = lazyregexp.New(`(?:^| )(?:([io]if(?:name)?)|(ct state|(?:ct (?:original|reply) )?ip6? saddr|dport|l4proto|ip protocol|ip6 nexthdr|(?:icmp|icmpv6|igmp) type))` +
		` (?:vmap )?(\{[^}]*\}|[\w":][^ ]*)`)
)

// nftFrom returns the interfaces, "*" for all, by which a packet can come in
// or leave that a statement applies to without naming it: the first packet of
// a TCP or UDP connection whose source and port the statement leaves open. It
// is nil when there is none.
func nftFrom(stmt string) []string {
	from := []string{"*"}
	for _, m := range nftMatches.FindAllStringSubmatch(stmt, -1) {
		iface, key := m[1] != "", m[2]
		var values []string
		for v := range strings.SplitSeq(strings.Trim(m[3], "{} "), ",") {
			v, _, _ = strings.Cut(strings.TrimSpace(v), " ")
			values = append(values, v)
		}
		switch {
		case iface && from[0] == "*" && !slices.ContainsFunc(values, func(v string) bool { return !strings.HasPrefix(v, `"`) }):
			for i, v := range values {
				values[i] = strings.Trim(v, `"`)
			}
			from = values
		case !iface && !slices.ContainsFunc(values, func(v string) bool { return !nftNames(key, v) }):
			return nil
		}
	}
	return from
}

// nftNames reports whether a match on key with the value v keeps out a packet
// that nothing names: v is a state that no first packet is in, a network of at
// most the size of fc00::/7, less than half of all ports, or a protocol other
// than TCP and UDP.
func nftNames(key, v string) bool {
	switch key {
	case "ct state":
		return slices.Contains([]string{"established", "related", "invalid"}, v)
	case "ip saddr", "ip6 saddr":
		if _, err := netip.ParseAddr(v); err == nil {
			return true
		}
		p, err := netip.ParsePrefix(v)
		return err == nil && p.Bits() >= 7
	case "dport":
		first, last, isRange := strings.Cut(v, "-")
		if !isRange {
			last = first
		}
		lo, errLo := strconv.Atoi(first)
		hi, errHi := strconv.Atoi(last)
		return errLo == nil && errHi == nil && hi-lo < 1<<15
	case "l4proto", "ip protocol", "ip6 nexthdr":
		return slices.Contains([]string{"icmp", "ipv6-icmp", "igmp", "esp", "ah", "gre", "sctp", "vrrp"}, v)
	case "icmp type", "icmpv6 type", "igmp type":
		return true
	}
	return false
}

// nftFollowJumps adds to each chain what the chains that it jumps to let in.
func nftFollowJumps(chains []nftChain) {
	byName := map[string]*nftChain{}
	for i := range chains {
		byName[chains[i].Name] = &chains[i]
	}
	for changed := true; changed; {
		changed = false
		for i := range chains {
			c := &chains[i]
			for _, j := range c.jumps {
				from := []string{"*"}
				if to := byName[j.to]; to != nil {
					from = to.Trusts
				}
				if len(from) > 0 && j.from[0] != "*" {
					from = j.from
				}
				for _, f := range from {
					if !slices.Contains(c.Trusts, f) {
						c.Trusts, changed = append(c.Trusts, f), true
					}
				}
			}
		}
	}
}

// nftCloseStrings takes the spaces out of the strings of line, so that no word
// of a comment or a log prefix stands alone.
func nftCloseStrings(line string) string {
	quoted := false
	return strings.Map(func(r rune) rune {
		if r == '"' {
			quoted = !quoted
		}
		if r == ' ' && quoted {
			return -1
		}
		return r
	}, line)
}

// nftWordAfter returns the word after the first word key of line, without
// a trailing semicolon; "" when key is not followed by a word.
func nftWordAfter(line, key string) string {
	f := strings.Fields(line)
	for i := 0; i+1 < len(f); i++ {
		if f[i] == key {
			return strings.TrimSuffix(f[i+1], ";")
		}
	}
	return ""
}

// nftBraces counts the braces of line outside double-quoted strings.
func nftBraces(line string) (opens, closes int, err error) {
	quoted := false
	for i := 0; i < len(line); i++ {
		switch c := line[i]; {
		case c == '\\' && quoted:
			i++
		case c == '"':
			quoted = !quoted
		case c == '{' && !quoted:
			opens++
		case c == '}' && !quoted:
			closes++
		}
	}
	if quoted {
		return 0, 0, errors.New("unterminated string")
	}
	return opens, closes, nil
}
