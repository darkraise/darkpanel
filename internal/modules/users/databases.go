package users

import (
	"bytes"
	"iter"
	"math"
	"strconv"
	"strings"
)

// This file reads the lines of /etc/passwd, /etc/shadow and /etc/group as the
// C library does, which sshd, su and sudo ask. It takes more than useradd
// writes, lines with fields missing or with blanks in them, and an account on
// such a line works like any other.

// blanks may stand in front of a line and of a number.
const blanks = " \t\v\f\r"

// records yields the lines of a database with their numbers, comments
// included, but no empty line. A NUL ends a line.
func records(b []byte) iter.Seq2[int, string] {
	return func(yield func(int, string) bool) {
		n := 0
		for line := range bytes.Lines(b) {
			n++
			line, _, _ = bytes.Cut(bytes.TrimSuffix(line, []byte("\n")), []byte{0})
			line = bytes.TrimLeft(line, blanks)
			if len(line) > 0 && !yield(n, string(line)) {
				return
			}
		}
	}
}

func comment(line string) bool { return strings.HasPrefix(line, "#") }

// number reads a number of 32 bits. A minus wraps around as in C, so that -0
// is 0.
func number(field string) (int, bool) {
	field = strings.TrimLeft(field, blanks)
	digits, minus := strings.CutPrefix(field, "-")
	if !minus {
		digits = strings.TrimPrefix(field, "+")
	}
	n, err := strconv.ParseUint(digits, 10, 64)
	if minus {
		n = -n
	}
	return int(n), err == nil && n <= math.MaxUint32 //nolint:gosec // G115: a larger one is refused
}

// elsewhere reports whether name, which has a + or - in front, stands for
// accounts or groups of another source. The C library finds none under it.
func elsewhere(name string) bool { return strings.HasPrefix(name, "+") || strings.HasPrefix(name, "-") }

// passwdLine reads a line of /etc/passwd. Both ids must be there, and the
// shell is all that follows the home.
func passwdLine(line string) (*entry, bool) {
	var f [7]string
	copy(f[:], strings.SplitN(line, ":", len(f)))
	uid, ok1 := number(f[2])
	gid, ok2 := number(f[3])
	return &entry{name: f[0], password: f[1], uid: uid, gid: gid, home: f[5], shell: f[6], passwdLine: line},
		ok1 && ok2 && !elsewhere(f[0])
}

// shadowLine reads a line of /etc/shadow. A number may be empty, but the line
// must not end before it: it goes on to the greatest age of the password, or
// else to the expiry of the account.
func shadowLine(line string) (name, hash, expiry string, ok bool) {
	name, line, _ = strings.Cut(line, ":")
	hash, line, _ = strings.Cut(line, ":")
	ok = true
	days := func() string {
		ok = ok && line != ""
		var field string
		if field, line, _ = strings.Cut(line, ":"); field == "" {
			return ""
		}
		n, isNumber := number(field)
		ok = ok && isNumber
		return strconv.Itoa(n)
	}
	_, _, _ = days(), days(), days() // the last change, the least and the greatest age
	if line = strings.TrimLeft(line, blanks); line == "" {
		return name, hash, "", ok
	}
	_, _ = days(), days() // the warning and the days of grace
	expiry = days()
	if line != "" {
		_, isNumber := number(line)
		ok = ok && isNumber
	}
	return name, hash, expiry, ok
}

// groupLine reads a line of /etc/group, which may end after the id.
func groupLine(line string) (name string, gid int, members []string, ok bool) {
	var f [4]string
	copy(f[:], strings.SplitN(line, ":", len(f)))
	gid, ok = number(f[2])
	for member := range strings.SplitSeq(f[3], ",") {
		if member = strings.TrimLeft(member, blanks); member != "" {
			members = append(members, member)
		}
	}
	return f[0], gid, members, ok
}
