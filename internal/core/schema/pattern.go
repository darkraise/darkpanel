package schema

import (
	"fmt"
	"regexp/syntax"
	"slices"
	"strings"
)

// punctuation names the marks a pattern allows beside letters and digits.
var punctuation = map[rune]string{
	' ': "space", '.': "dot", '-': "hyphen", '_': "underscore", ':': "colon", '/': "slash", '+': "plus", '~': "tilde",
}

// formatWords say what a value of each format that Darkpanel's schemas use looks like.
var formatWords = map[string]string{
	formatAddr:     "must be an IP address such as 192.0.2.7 or 2001:db8::7",
	formatAddrPort: "must be an IP address with a port such as 192.0.2.7:443 or [2001:db8::7]:443",
	formatPrefix:   "must be an address range such as 192.0.2.0/24; a single address is 192.0.2.7/32 or 2001:db8::7/128",
	"date-time":    "must be a time such as 2026-01-31T12:00:00Z",
}

// patternWords says in words what a pattern of the form ^[first][rest]{n,m}$,
// or of one class alone, asks for; most names and ids have one. It reports
// false for any other pattern.
func patternWords(pattern string) (string, bool) {
	re, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil || re.Op != syntax.OpConcat || len(re.Sub) < 3 || len(re.Sub) > 4 ||
		re.Sub[0].Op != syntax.OpBeginText || re.Sub[len(re.Sub)-1].Op != syntax.OpEndText {
		return "", false
	}
	parts := re.Sub[1 : len(re.Sub)-1]
	last, lo, hi := counted(parts[len(parts)-1])
	each, ok := classWords(last)
	if !ok {
		return "", false
	}
	start := ""
	if len(parts) == 2 {
		first, ok := classWords(parts[0])
		if !ok {
			return "", false
		}
		lo++
		if hi >= 0 {
			hi++
		}
		if !slices.Equal(first, each) {
			start = ", and start with " + orList(first)
		}
	}
	var count string
	switch {
	case hi < 0:
		count = fmt.Sprintf("at least %d", lo)
	case lo == hi:
		count = fmt.Sprint(lo)
	default:
		count = fmt.Sprintf("%d to %d", lo, hi)
	}
	plural := "s"
	if lo == 1 && hi <= 1 {
		plural = ""
	}
	if slices.Equal(each, []string{"0-9"}) {
		return fmt.Sprintf("must have %s digit%s and nothing else%s", count, plural, start), true
	}
	return fmt.Sprintf("must have %s character%s, each %s%s", count, plural, orList(each), start), true
}

// counted is what re repeats, and how often; -1 is without a limit.
func counted(re *syntax.Regexp) (*syntax.Regexp, int, int) {
	switch re.Op {
	case syntax.OpRepeat:
		return re.Sub[0], re.Min, re.Max
	case syntax.OpStar:
		return re.Sub[0], 0, -1
	case syntax.OpPlus:
		return re.Sub[0], 1, -1
	}
	return re, 1, 1
}

// classWords names what the character class re holds: letters and digits as
// ranges, then the marks.
func classWords(re *syntax.Regexp) ([]string, bool) {
	if re.Op != syntax.OpCharClass || len(re.Rune) == 0 || re.Rune[len(re.Rune)-1] > '~' {
		return nil, false
	}
	has := func(r rune) bool {
		for i := 0; i < len(re.Rune); i += 2 {
			if re.Rune[i] <= r && r <= re.Rune[i+1] {
				return true
			}
		}
		return false
	}
	var ranges, marks []string
	for _, span := range [][2]rune{{'a', 'z'}, {'A', 'Z'}, {'0', '9'}} {
		for r := span[0]; r <= span[1]; r++ {
			from := r
			for r <= span[1] && has(r) {
				r++
			}
			switch r - from {
			case 0:
			case 1:
				ranges = append(ranges, string(from))
			default:
				ranges = append(ranges, string(from)+"-"+string(r-1))
			}
		}
	}
	for r := rune(0); r <= '~'; r++ {
		if !has(r) || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			continue
		}
		name, ok := punctuation[r]
		if !ok {
			return nil, false
		}
		marks = append(marks, name)
	}
	return append(ranges, marks...), true
}

func orList(words []string) string {
	if len(words) == 1 {
		return words[0]
	}
	return strings.Join(words[:len(words)-1], ", ") + " or " + words[len(words)-1]
}
