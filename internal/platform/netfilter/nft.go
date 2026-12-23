package netfilter

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/darkraise/darkpanel/internal/lazyregexp"
)

// NFTHook is where a base chain of an nftables table stands in the way of
// packets, as its declaration says.
type NFTHook struct {
	Type, Hook string // "filter", "forward"
	Priority   int
}

// ParseNFT reads one table, as "nft list table" prints it or as a script
// writes it anew after deleting it, into the structure that Parse gives an
// iptables table, so that the evaluator can walk both. The hooks are those of
// its base chains, by name. v6 chooses the family: where a table holds rules of
// both, those of the other one are left out.
//
// A rule becomes the iptables rule of the same meaning, or several: one that
// marks or logs a packet before it goes on, and one that looks an interface up
// in a map, which gives one for each entry. Counters are dropped. A statement
// or a match without a counterpart makes its rule opaque: Unsupported names it,
// and the rule holds what was understood beside it. Text that is not one table
// is an error.
func ParseNFT(r io.Reader, v6 bool) (*Table, map[string]NFTHook, error) {
	p := nftParser{v6: v6}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), maxLine)
	for sc.Scan() {
		p.line++
		if err := p.parseLine(strings.TrimSpace(sc.Text())); err != nil {
			return nil, nil, fmt.Errorf("netfilter: nft line %d: %w", p.line, err)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, nil, fmt.Errorf("netfilter: nft: %w", err)
	}
	if p.table == nil || p.in != nftOutside {
		return nil, nil, errors.New("netfilter: nft: the table is missing or not closed")
	}
	return p.table, p.hooks, nil
}

// Where the next line stands.
const (
	nftOutside = iota
	nftInTable
	nftInChain
	nftInMap
	nftInOther // in a block, or in the rest of a statement, that is not read
)

type nftParser struct {
	v6    bool
	table *Table
	hooks map[string]NFTHook
	maps  map[string][]nftEntry // those from an interface to a jump
	line  int

	in    int
	back  int     // where the lines after nftInOther stand
	depth int     // the braces that are open in nftInMap and nftInOther
	name  string  // the map that is open
	body  []token // and its words so far
}

// nftEntry is an entry of a map: the packets of iface go to chain.
type nftEntry struct{ iface, chain string }

func (p *nftParser) parseLine(line string) error {
	toks, err := nftTokens(line)
	if err != nil || len(toks) == 0 {
		return err
	}
	word := nftWords(toks)
	open := 0
	for i := range toks {
		switch word(i) {
		case "{":
			open++
		case "}":
			open--
		}
	}
	closes, opens := len(toks) == 1 && word(0) == "}", open == 1 && word(len(toks)-1) == "{"
	switch p.in {
	case nftOutside:
		switch {
		case word(0) == "delete" && word(1) == "table":
			p.table = nil
		case word(0) == "table" && len(toks) == 4 && opens && p.table == nil:
			p.table, p.hooks, p.maps, p.in = &Table{Name: word(2)}, map[string]NFTHook{}, map[string][]nftEntry{}, nftInTable
		default:
			return fmt.Errorf("unexpected line %q", truncate(line))
		}
	case nftInTable:
		switch {
		case closes:
			p.in = nftOutside
		case word(0) == "chain" && len(toks) == 3 && opens:
			if p.table.Chain(word(1)) != nil {
				return fmt.Errorf("chain %s declared twice", truncate(word(1)))
			}
			p.table.Chains = append(p.table.Chains, Chain{Name: word(1)})
			p.in = nftInChain
		case word(0) == "map" && len(toks) == 3 && opens:
			p.in, p.depth, p.name, p.body = nftInMap, open, word(1), nil
		case opens:
			p.in, p.back, p.depth = nftInOther, nftInTable, open
		case word(0) == "flags" && strings.Contains(line, "dormant"):
			return errors.New("the table is dormant")
		case word(0) == "flags" || word(0) == "comment":
		default:
			return fmt.Errorf("unexpected line %q", truncate(line))
		}
	case nftInMap:
		if p.depth += open; p.depth > 0 {
			p.body = append(p.body, toks...)
			return nil
		}
		if entries, ok := nftEntries(p.body); ok {
			p.maps[p.name] = entries
		}
		p.in = nftInTable
	case nftInOther:
		if p.depth += open; p.depth <= 0 {
			p.in = p.back
		}
	case nftInChain:
		c := &p.table.Chains[len(p.table.Chains)-1]
		switch {
		case closes:
			p.in = nftInTable
		case word(0) == "type":
			return p.baseChain(c, line)
		case word(0) == "comment":
		case open < 0:
			return errors.New("unbalanced braces")
		default:
			rules := p.rule(toks, nftText(line))
			if open > 0 {
				p.in, p.back, p.depth = nftInOther, nftInChain, open
				if len(rules) > 0 && !rules[0].Opaque() {
					rules = rules[:1]
					rules[0].Unsupported = []string{"nft statement over several lines"}
				}
			}
			c.Rules = append(c.Rules, rules...)
		}
	}
	return nil
}

// nftTokens splits a line into its words and strings, up to a comment. A string
// of nft stands in double quotes and has no escapes.
func nftTokens(line string) ([]token, error) {
	var out []token
	for line = strings.TrimLeft(line, " \t"); line != "" && line[0] != '#'; line = strings.TrimLeft(line, " \t") {
		if line[0] == '"' {
			s, rest, ok := strings.Cut(line[1:], `"`)
			if !ok {
				return nil, errors.New("unterminated string")
			}
			out, line = append(out, token{text: s, quoted: true}), rest
			continue
		}
		n := strings.IndexAny(line, " \t\"")
		if n < 0 {
			n = len(line)
		}
		out, line = append(out, token{text: line[:n]}), line[n:]
	}
	return out, nil
}

// nftWords returns the word at a place of toks, "" for a string and past the
// end.
func nftWords(toks []token) func(int) string {
	return func(i int) string {
		if i >= len(toks) || toks[i].quoted {
			return ""
		}
		return toks[i].text
	}
}

var (
	nftCounter = lazyregexp.New(`counter packets [0-9]+ bytes [0-9]+ ?`)
	nftBase    = lazyregexp.New(`^type ([a-z]+) hook ([a-z]+) priority (-?[0-9]{1,9}|([a-z]+)(?: ([+-]) ([0-9]{1,9}))?); policy (accept|drop);$`)
	nftNumber  = lazyregexp.New(`^[0-9]+$`)
	nftRate    = lazyregexp.New(`^[0-9]+/(?:second|minute|hour|day|week)$`)
)

// nftText is a rule as it is shown.
func nftText(line string) string {
	return strings.TrimSpace(nftCounter.ReplaceAllString(line, ""))
}

// nftPriorities are the names that nft has for priorities in the families ip,
// ip6 and inet.
var nftPriorities = map[string]int{"raw": -300, "mangle": -150, "dstnat": -100, "filter": 0, "security": 50, "srcnat": 100}

// baseChain reads "type filter hook forward priority filter - 10; policy
// accept;".
func (p *nftParser) baseChain(c *Chain, line string) error {
	m := nftBase.FindStringSubmatch(line)
	if m == nil {
		return fmt.Errorf("base chain %q", truncate(line))
	}
	h := NFTHook{Type: m[1], Hook: m[2]}
	if m[4] == "" {
		h.Priority, _ = strconv.Atoi(m[3])
	} else {
		at, ok := nftPriorities[m[4]]
		if !ok {
			return fmt.Errorf("priority %q", m[4])
		}
		by, _ := strconv.Atoi(m[5] + m[6]) // 0 without either
		h.Priority = at + by
	}
	c.Builtin, c.Policy = true, strings.ToUpper(m[7])
	p.hooks[c.Name] = h
	return nil
}

// nftEntries reads the body of a map: "type ifname : verdict" and, unless it is
// empty, "elements = { "eth0" : jump one, "eth1" : jump two }". ok is false for
// every other map.
func nftEntries(toks []token) (entries []nftEntry, ok bool) {
	word := nftWords(toks)
	if len(toks) < 4 || word(0)+word(1)+word(2)+word(3) != "typeifname:verdict" {
		return nil, false
	}
	if len(toks) == 4 {
		return nil, true
	}
	last := len(toks) - 1
	if word(4)+word(5)+word(6) != "elements={" || last < 7 || word(last) != "}" {
		return nil, false
	}
	for i := 7; i < last; i += 4 {
		chain, more := strings.CutSuffix(word(i+3), ",")
		name, plain := nftIface(toks[i])
		if !plain || strings.HasSuffix(name, "+") || word(i+1) != ":" || word(i+2) != "jump" || chain == "" || more != (i+4 < last) {
			return nil, false
		}
		entries = append(entries, nftEntry{iface: name, chain: chain})
	}
	return entries, true
}

// nftIface is the name of an interface as iptables writes it, with "+" in place
// of a last "*". ok is false for one that would mean something else there.
func nftIface(t token) (name string, ok bool) {
	if !t.quoted || t.text == "" || strings.Contains(t.text, `\`) || strings.HasSuffix(t.text, "+") {
		return "", false
	}
	if prefix, wild := strings.CutSuffix(t.text, "*"); wild {
		return prefix + "+", true
	}
	return t.text, true
}

// nftIfaces reads the names in a set of interfaces, of which what asks. iptables
// has no such match, so it stands in the rule as a module of nft's name.
func nftIfaces(what string, toks []token) (names []string, ok bool) {
	if what != "iifname" && what != "oifname" || len(toks)%2 == 0 {
		return nil, false
	}
	for i, t := range toks {
		if i%2 == 1 {
			if t.quoted || t.text != "," {
				return nil, false
			}
			continue
		}
		name, ok := nftIface(t)
		if !ok {
			return nil, false
		}
		names = append(names, name)
	}
	return names, true
}

// rule translates the rule of the words toks. It is one opaque rule when a part
// of it is not understood, and none when it is of the other family.
func (p *nftParser) rule(toks []token, text string) []Rule {
	r := Rule{Line: p.line, Text: text}
	word := nftWords(toks)
	var out []Rule
	// goesOn puts what the rule does before its next statement into a rule of
	// its own.
	goesOn := func(t Target) {
		first := r
		first.Matches, first.Target = slices.Clip(r.Matches), t
		out = append(out, first)
	}
	unread := func(what string) []Rule {
		r.Unsupported = append(r.Unsupported, what)
		return []Rule{r}
	}
	match := func(module string, opts ...Option) {
		r.Matches = append(r.Matches, Match{Module: module, Options: opts})
	}

	for i := 0; i < len(toks); {
		key := word(i)
		if r.Target.Name != "" && key != "comment" {
			return unread(nftStatement(word, i))
		}
		switch key {
		case "counter":
			i++
			if word(i) == "packets" {
				if !nftNumber.MatchString(word(i+1)) || word(i+2) != "bytes" || !nftNumber.MatchString(word(i+3)) {
					return unread(nftStatement(word, i-1))
				}
				i += 4
			}
			continue
		case "comment":
			if i+1 >= len(toks) || !toks[i+1].quoted {
				return unread(nftStatement(word, i))
			}
			match("comment", Option{Name: "comment", Values: []string{toks[i+1].text}})
			i += 2
			continue
		case "limit":
			if word(i+1) != "rate" || !nftRate.MatchString(word(i+2)) {
				return unread(nftStatement(word, i))
			}
			opts := []Option{{Name: "limit", Values: []string{word(i + 2)}}}
			i += 3
			if word(i) == "burst" && nftNumber.MatchString(word(i+1)) && word(i+2) == "packets" {
				opts = append(opts, Option{Name: "limit-burst", Values: []string{word(i + 1)}})
				i += 3
			}
			match("limit", opts...)
			continue
		case "log":
			t := Target{Name: "LOG"}
			i++
			if word(i) == "prefix" && i+1 < len(toks) && toks[i+1].quoted {
				t.Options = []Option{{Name: "log-prefix", Values: []string{toks[i+1].text}}}
				i += 2
			}
			goesOn(t)
			continue
		case "accept", "drop", "return", "masquerade":
			r.Target = Target{Name: strings.ToUpper(key)}
			i++
			continue
		case "jump":
			if word(i+1) == "" {
				return unread(nftStatement(word, i))
			}
			r.Target = Target{Name: word(i + 1), Chain: true}
			i += 2
			continue
		case "snat", "dnat":
			if word(i+1) != "to" || word(i+2) == "" {
				return unread(nftStatement(word, i))
			}
			r.Target = Target{Name: strings.ToUpper(key), Options: []Option{{Name: map[string]string{"snat": "to-source", "dnat": "to-destination"}[key], Values: []string{word(i + 2)}}}}
			i += 3
			continue
		case "iifname", "oifname":
			if word(i+1) != "vmap" {
				break
			}
			name, _ := strings.CutPrefix(word(i+2), "@")
			entries, ok := p.maps[name]
			if !ok || i+3 != len(toks) {
				return unread("nft map " + strconv.Quote(truncate(word(i+2))))
			}
			for _, e := range entries {
				one := r
				if !one.nftMatch(key, token{text: e.iface, quoted: true}, false) {
					return unread(nftStatement(word, i))
				}
				one.Target = Target{Name: e.chain, Chain: true}
				out = append(out, one)
			}
			return out
		case "meta":
			if word(i+1) != "mark" {
				break
			}
			n, ok := r.nftMark(word, i+2, goesOn)
			if !ok {
				return unread(nftStatement(word, i))
			}
			i += 2 + n
			continue
		}

		words := nftKey(word, i)
		if other := map[bool]string{false: "ip6", true: "ip"}[p.v6]; key == other || words == 4 && word(i+2) == other {
			return nil
		}
		what := word(i)
		for n := 1; n < words; n++ {
			what += " " + word(i+n)
		}
		i += words
		neg := word(i) == "!="
		if neg || word(i) == "==" {
			i++
		}
		var value token
		if i < len(toks) {
			value = toks[i]
		}
		if word(i) == "{" {
			end := slices.IndexFunc(toks[i:], func(t token) bool { return !t.quoted && t.text == "}" })
			if end < 0 {
				return unread("nft set of " + strconv.Quote(what))
			}
			if names, ok := nftIfaces(what, toks[i+1:i+end]); ok {
				match(what, Option{Name: what, Neg: neg, Values: names})
				i += end + 1
				continue
			}
			if what != "icmp type" && what != "icmpv6 type" {
				r.Unsupported = append(r.Unsupported, "nft set of "+strconv.Quote(what))
				i += end + 1
				continue
			}
			var types strings.Builder
			for _, t := range toks[i+1 : i+end] {
				types.WriteString(t.text)
			}
			value = token{text: types.String()}
			i += end
		}
		if value.text == "" || !r.nftMatch(what, value, neg) {
			return unread("nft statement " + strconv.Quote(truncate(strings.TrimSpace(what))))
		}
		i++
	}
	if r.Opaque() {
		return []Rule{r}
	}
	if r.Target.Name != "" || len(out) == 0 {
		out = append(out, r)
	}
	return out
}

// nftStatement names what is not understood at a place by its first two words.
func nftStatement(word func(int) string, i int) string {
	return "nft statement " + strconv.Quote(truncate(strings.TrimSpace(word(i)+" "+word(i+1))))
}

// nftKey is how many words name what the match at a place looks at: "ip daddr",
// "ct original ip daddr".
func nftKey(word func(int) string, i int) int {
	switch word(i) {
	case "iifname", "oifname":
		return 1
	case "fib":
		return 3
	case "ct":
		switch {
		case word(i+1) != "original":
		case word(i+2) == "ip" || word(i+2) == "ip6":
			return 4
		default:
			return 3
		}
	}
	return 2
}

// nftMark reads what follows "meta mark" at a place, "0x2", "& 0x2 == 0x2" or
// "set meta mark | 0x2", and returns how many words that were. A rule that asks
// for the mark and sets it is not understood, because its second part would ask
// again.
func (r *Rule) nftMark(word func(int) string, i int, goesOn func(Target)) (words int, ok bool) {
	number := func(n int) (uint32, bool) {
		v, err := strconv.ParseUint(word(i+n), 0, 32)
		return uint32(v), err == nil
	}
	asks := func(val, mask uint32, neg bool) {
		r.Matches = append(r.Matches, Match{Module: "mark", Options: []Option{
			{Name: "mark", Neg: neg, Values: []string{fmt.Sprintf("%#x/%#x", val, mask)}}}})
	}
	asked := slices.ContainsFunc(r.Matches, func(m Match) bool { return m.Module == "mark" })
	if val, plain := number(0); plain {
		asks(val, ^uint32(0), false)
		return 1, true
	}
	op := word(i + 2)
	switch {
	case word(i) == "&" && (op == "==" || op == "!="):
		mask, okMask := number(1)
		val, okVal := number(3)
		if !okMask || !okVal {
			return 0, false
		}
		asks(val, mask, op == "!=")
		return 4, true
	case word(i) == "set" && word(i+1) == "meta" && op == "mark" && !asked:
		v, okVal := number(4)
		spec := fmt.Sprintf("%#x/%#x", v, v)
		switch word(i + 3) {
		case "|":
		case "&":
			spec = fmt.Sprintf("0x0/%#x", ^v)
		default:
			return 0, false
		}
		goesOn(Target{Name: "MARK", Options: []Option{{Name: "set-xmark", Values: []string{spec}}}})
		return 5, okVal
	}
	return 0, false
}

// nftMatch adds the match on what with the value v to r. It leaves r as it is,
// and ok is false, when the match has no counterpart or r asks for the same
// thing already: what an opaque rule holds is relied on.
func (r *Rule) nftMatch(what string, v token, neg bool) (ok bool) {
	option := func(module, name, value string) {
		r.Matches = append(r.Matches, Match{Module: module, Options: []Option{{Name: name, Neg: neg, Values: []string{value}}}})
	}
	if (what == "iifname" || what == "oifname") != v.quoted {
		return false
	}
	switch what {
	case "iifname", "oifname":
		at := &r.In
		if what == "oifname" {
			at = &r.Out
		}
		name, ok := nftIface(v)
		if !ok || at.Name != "" {
			return false
		}
		*at = NameMatch{Name: name, Neg: neg}
	case "ip saddr", "ip6 saddr", "ip daddr", "ip6 daddr":
		at := &r.Source
		if strings.HasSuffix(what, "daddr") {
			at = &r.Dest
		}
		pfx, ok := nftPrefix(v.text, strings.HasPrefix(what, "ip6"))
		if !ok || at.Prefix.IsValid() {
			return false
		}
		*at = AddrMatch{Prefix: pfx, Neg: neg}
	case "ip protocol", "meta l4proto":
		return r.nftProto(v.text, neg)
	case "tcp dport", "udp dport", "sctp dport":
		proto, _, _ := strings.Cut(what, " ")
		if !nftPort(v.text) || !r.nftProto(proto, false) {
			return false
		}
		option("multiport", "dports", v.text)
	case "ct state":
		for s := range strings.SplitSeq(v.text, ",") {
			if neg || !slices.Contains([]string{"new", "established", "related", "invalid", "untracked"}, s) {
				return false
			}
		}
		option("conntrack", "ctstate", strings.ToUpper(v.text))
	case "ct status":
		if neg || v.text != "dnat" {
			return false
		}
		option("conntrack", "ctstate", "DNAT")
	case "ct original daddr", "ct original ip daddr", "ct original ip6 daddr":
		if _, ok := nftPrefix(v.text, strings.Contains(v.text, ":")); !ok {
			return false
		}
		option("conntrack", "ctorigdst", v.text)
	case "ct original proto-dst":
		if !nftPort(v.text) {
			return false
		}
		option("conntrack", "ctorigdstport", v.text)
	case "icmp type", "icmpv6 type":
		// The evaluator tells no types apart, so those named here only have to
		// keep every other protocol out.
		proto, module := "icmp", "icmp"
		if what == "icmpv6 type" {
			proto, module = "ipv6-icmp", "icmp6"
		}
		if !r.nftProto(proto, false) {
			return false
		}
		option(module, strings.Replace(what, " ", "-", 1), v.text)
	case "fib daddr type", "fib saddr type":
		if v.text != "local" {
			return false
		}
		option("addrtype", map[string]string{"fib daddr type": "dst-type", "fib saddr type": "src-type"}[what], "LOCAL")
	default:
		return false
	}
	return true
}

func (r *Rule) nftProto(name string, neg bool) bool {
	want := NameMatch{Name: canonicalProto(name), Neg: neg}
	if want.Name == "" || r.Proto.Name != "" && r.Proto != want {
		return false
	}
	r.Proto = want
	return true
}

// nftPrefix reads an address or a network of one family.
func nftPrefix(s string, v6 bool) (netip.Prefix, bool) {
	pfx, err := netip.ParsePrefix(s)
	if err != nil {
		a, err := netip.ParseAddr(s)
		if err != nil || a.Zone() != "" {
			return netip.Prefix{}, false
		}
		pfx = netip.PrefixFrom(a, a.BitLen())
	}
	return pfx, pfx.Addr().Is6() == v6
}

func nftPort(s string) bool {
	_, err := strconv.ParseUint(s, 10, 16)
	return err == nil
}
