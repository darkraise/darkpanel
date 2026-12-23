package platform

import (
	"bytes"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// fz5Head returns at most the first 64 bytes of b, for a failure message.
func fz5Head(b []byte) []byte { return b[:min(len(b), 64)] }

// FuzzMarkedBlocks feeds arbitrary file content and block bodies to
// scanMarkers, replaceBlock, removeBlock and splitLines: joining the lines of
// a file gives the file back; a file scanMarkers refuses is refused by both
// edits; replaceBlock's output passes scanMarkers and holds the block, and
// replacing again with the same body changes nothing; removing a block that
// replaceBlock just added to a file without one gives the file back, with the
// final newline replaceBlock supplies (R74).
func FuzzMarkedBlocks(f *testing.F) {
	const module, blockID = "fw", "rules"
	f.Add([]byte(""), []byte("allow 22\n"), uint8(0))
	f.Add([]byte("a"), []byte("x"), uint8(0))
	f.Add([]byte("a\n# BEGIN DARKPANEL fw/rules\nold\n# END DARKPANEL fw/rules\nb\n"), []byte("new\n"), uint8(0))
	f.Add([]byte("# BEGIN DARKPANEL fw/other\nkeep\n# END DARKPANEL fw/other\n"), []byte("x\n"), uint8(1))
	f.Add([]byte("// BEGIN DARKPANEL fw/rules\n// END DARKPANEL fw/rules"), []byte(""), uint8(1))
	f.Add([]byte("# BEGIN DARKPANEL fw/rules\n"), []byte("x\n"), uint8(0))
	f.Add([]byte("# BEGIN DARKPANEL fw/rules \n# END DARKPANEL fw/rules\n"), []byte(nil), uint8(0))
	f.Add([]byte("a\n"), []byte("# END DARKPANEL fw/rules\n"), uint8(0))
	f.Fuzz(func(t *testing.T, content, body []byte, which uint8) {
		prefix := []string{"#", "//", ";"}[int(which)%3]
		id := module + "/" + blockID
		lines := splitLines(content)
		if !bytes.Equal(bytes.Join(lines, nil), content) {
			t.Fatalf("splitLines does not join back to %q", fz5Head(content))
		}
		spans, scanErr := scanMarkers(lines, prefix)
		_, had := spans[id]
		added, addErr := replaceBlock(content, prefix, module, blockID, body)
		removed, rmErr := removeBlock(content, prefix, module, blockID)
		if scanErr != nil {
			if addErr == nil || rmErr == nil {
				t.Fatalf("a file scanMarkers refuses was edited: %q", fz5Head(content))
			}
			return
		}
		if rmErr != nil {
			t.Fatalf("removeBlock refused a file scanMarkers accepts: %q: %v", fz5Head(content), rmErr)
		}
		if rs, err := scanMarkers(splitLines(removed), prefix); err != nil {
			t.Fatalf("removeBlock left markers scanMarkers refuses: %q", fz5Head(content))
		} else if _, ok := rs[id]; ok {
			t.Fatalf("removeBlock left the block in %q", fz5Head(content))
		}
		if addErr != nil {
			return
		}
		if as, err := scanMarkers(splitLines(added), prefix); err != nil {
			t.Fatalf("replaceBlock output is refused by scanMarkers: %q", fz5Head(content))
		} else if _, ok := as[id]; !ok {
			t.Fatalf("replaceBlock output lacks the block: %q", fz5Head(content))
		}
		again, err := replaceBlock(added, prefix, module, blockID, body)
		if err != nil || !bytes.Equal(again, added) {
			t.Fatalf("replaceBlock is not idempotent for %q: %v", fz5Head(content), err)
		}
		if had {
			return
		}
		if !bytes.HasPrefix(added, content) {
			t.Fatalf("replaceBlock changed the file it appended to: %q", fz5Head(content))
		}
		want := content
		if len(content) > 0 && content[len(content)-1] != '\n' {
			want = append(bytes.Clone(content), '\n')
		}
		if back, err := removeBlock(added, prefix, module, blockID); err != nil || !bytes.Equal(back, want) {
			t.Fatalf("removing the added block does not give %q back: %v", fz5Head(content), err)
		}
	})
}

// FuzzSshdConn feeds arbitrary text to sshd's exec rule as the argument of
// -C: what the rule takes names one user, one client address twice, one
// address and one port of the host, each in its canonical form, and nothing
// more.
func FuzzSshdConn(f *testing.F) {
	const spec = "user=root,host=203.0.113.1,addr=203.0.113.1,laddr=10.0.0.5,lport=22"
	f.Add(spec)
	f.Add("user=a.b-c_D,host=2001:db8::1,addr=2001:db8::1,laddr=::ffff:10.0.0.5,lport=65535")
	f.Add(spec + ",rdomain=x")
	f.Add("user=root,host=fe80::1%eth0,addr=fe80::1%eth0,laddr=10.0.0.5,lport=22")
	f.Add("user=root,host=203.0.113.1,addr=203.0.113.1,laddr=10.0.0.5,lport=0")
	f.Fuzz(func(t *testing.T, arg string) {
		ok := execMatchSshd([]string{"-T", "-C", arg}) == nil
		if parsed := execMatchSshd([]string{"-G", "-T", "-C", arg}) == nil; parsed != ok {
			t.Fatalf("%q: -T takes it %v, -G -T takes it %v", arg, ok, parsed)
		}
		if !ok {
			return
		}
		var values []string
		for part := range strings.SplitSeq(arg, ",") {
			key, value, _ := strings.Cut(part, "=")
			if i := len(values); i > 4 || key != []string{"user", "host", "addr", "laddr", "lport"}[i] {
				t.Fatalf("%q accepted: %q is not a key sshd is given there", arg, key)
			}
			values = append(values, value)
		}
		if len(values) != 5 || values[0] == "" || values[0][0] == '-' || values[1] != values[2] {
			t.Fatalf("%q accepted", arg)
		}
		for _, v := range values[1:4] {
			if a, err := netip.ParseAddr(v); err != nil || a.Zone() != "" || a.String() != v {
				t.Fatalf("%q accepted: %q is not a canonical address", arg, v)
			}
		}
		if n, err := strconv.ParseUint(values[4], 10, 16); err != nil || n == 0 || strconv.FormatUint(n, 10) != values[4] {
			t.Fatalf("%q accepted: %q is not a port", arg, values[4])
		}
	})
}

// FuzzGateScript feeds arbitrary text to the check of what nft may read, whole
// and as a line among the rules of Darkpanel's table for Docker. What passes is
// read once more here, the way nft's scanner does it: a comment goes up to the
// end of its line, a string is one word whatever it holds, and a statement ends
// at a line break, a semicolon or a brace. Each statement has to be one of that
// table, in the place it has there, so none is a flush and none names another.
func FuzzGateScript(f *testing.F) {
	f.Add([]byte(gateScript), "accept")
	f.Add([]byte(gateHead), `limit rate 3/minute burst 10 packets log prefix "[DARKPANEL DOCKER DENY] "`)
	f.Add([]byte("table inet darkpanel_docker {\n}\nflush ruleset\n"), "drop; flush ruleset")
	f.Add([]byte(gateScript+"flush ruleset\n"), "drop\n\t}\n}\nflush ruleset\ntable inet darkpanel_docker {\n\tchain b {\n\t\tdrop")
	f.Add([]byte(strings.Replace(gateScript, "darkpanel_docker", "filter", 3)), "iifname \"x\n\t}\n}\n\" accept")
	f.Add([]byte(nil), "drop # }")
	f.Add([]byte(nil), "drop \\")
	f.Fuzz(func(t *testing.T, script []byte, rule string) {
		gateStatements(t, script)
		gateStatements(t, []byte(gateHead+"table inet darkpanel_docker {\n\tchain a {\n\t\t"+rule+"\n\t}\n}\n"))
	})
}

// gateStatements fails when execGateScript lets script pass and nft reads a
// statement in it that is none of Darkpanel's table for Docker.
func gateStatements(t *testing.T, script []byte) {
	if execGateScript(script) != nil {
		return
	}
	depth, tables, deleted := 0, 0, 0
	var statement []byte
	end := func() {
		s := strings.TrimSpace(string(statement))
		statement = statement[:0]
		word, _, _ := strings.Cut(s, " ")
		switch {
		case s == "":
		case depth == 0 && s == "table inet darkpanel_docker":
			tables++
		case depth == 0 && s == "delete table inet darkpanel_docker":
			deleted++
		case depth == 1 && word == "chain":
		case depth == 2 && (s == "type filter hook forward priority filter - 10" || s == "policy accept"):
		case depth == 2 && slices.Contains(execGateWords, word):
		default:
			t.Fatalf("%q passes with %q at depth %d", script, s, depth)
		}
	}
	comment, quoted := false, false
	for _, c := range script {
		switch {
		case c == '\n' && !quoted:
			end()
			comment = false
		case comment:
		case c == '"':
			quoted = !quoted
			statement = append(statement, c)
		case quoted:
			statement = append(statement, c)
		case c == '#':
			comment = true
		case c == ';':
			end()
		case c == '{':
			end()
			depth++
		case c == '}':
			end()
			depth--
		case c == '\\':
			t.Fatalf("%q passes with a backslash outside a comment", script)
		default:
			statement = append(statement, c)
		}
	}
	end()
	if depth != 0 || quoted || tables > 2 || deleted != 1 {
		t.Fatalf("%q passes with %d tables, %d deleted, depth %d at its end", script, tables, deleted, depth)
	}
}
