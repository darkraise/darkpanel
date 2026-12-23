package backups

import (
	"path/filepath"
	"slices"
	"strings"
)

// place is a path a run reads: as the plan or Docker names it, and where it
// is with its symbolic links and binds resolved, which restic is given.
type place struct{ named, real string }

// planExcludeArgs are the restic options for the plan's own excludes, in
// their order, since a later pattern overrides an earlier one. restic walks
// the real paths of the sources, so a pattern for something in a source that
// a link or bind leads elsewhere is given a second time as where that is.
func planExcludeArgs(patterns []string, sources []place) []string {
	var args []string
	for _, x := range patterns {
		args = append(args, "--exclude", x)
		for _, there := range realPatterns(x, sources) {
			args = append(args, "--exclude", there)
		}
	}
	return args
}

// realPatterns are exclude pattern x with the real path of a source in place
// of the parts that match its written one, for each source x names something
// in. A link inside a source is not followed: restic stores it as one, and
// whoever may write there could aim the exclude at any file of the backup.
// For the same reason a pattern is left out that would take from another
// source what x does not take by that source's own name.
func realPatterns(x string, sources []place) []string {
	p, negated := strings.CutPrefix(x, "!")
	if !filepath.IsAbs(p) {
		return nil
	}
	var out []string
	for _, s := range sources {
		written, typed := rests(p, s.named), rests(p, s.real)
		if slices.Contains(written, "") && !negated {
			// The plan names the source, so it is not left out as a whole; one
			// with ! brings it back.
			continue
		}
		for _, rest := range written {
			// Without the ** before it a rest matches nothing more.
			if slices.Contains(typed, rest) || slices.Contains(written, "**/"+rest) {
				continue
			}
			there := filepath.Join(literalPattern.Replace(s.real), rest)
			switch {
			case negated:
				there = "!" + there
			case slices.ContainsFunc(sources, func(o place) bool { return takesMore(there, p, o) }):
				continue
			}
			if !slices.Contains(out, there) {
				out = append(out, there)
			}
		}
	}
	return out
}

// takesMore reports whether the pattern there takes something of source o
// that pattern p takes neither by o's written path nor by its real one.
func takesMore(there, p string, o place) bool {
	taken := append(rests(p, o.named), rests(p, o.real)...)
	return !slices.Contains(taken, "") &&
		slices.ContainsFunc(rests(there, o.real), func(rest string) bool { return !slices.Contains(taken, rest) })
}

// emptiedBy is the index in patterns of the one that takes all that is in the
// directory s, by either of its paths, so that nothing of s but the directory
// itself is backed up; -1 when none does. restic 0.20.0 stores each source
// itself whatever the patterns say. A later pattern with ! brings back what it
// names right in s, but nothing deeper, since restic does not walk down to it.
func emptiedBy(patterns []string, s place) int {
	by := -1
	for i, x := range patterns {
		p, negated := strings.CutPrefix(x, "!")
		for _, rest := range restsAt(p, s) {
			names := slices.DeleteFunc(strings.Split(rest, "/"), func(part string) bool { return part == "" || part == "**" })
			switch {
			case negated && len(names) <= 1:
				by = -1
			case !negated && (len(names) == 0 || len(names) == 1 && names[0] == "*"):
				by = i
			}
		}
	}
	return by
}

// takes reports whether patterns leave out the directory s itself, by either of
// its paths, which a later pattern with ! brings back.
func takes(patterns []string, s place) bool {
	taken := false
	for _, x := range patterns {
		p, negated := strings.CutPrefix(x, "!")
		if slices.Contains(restsAt(p, s), "") {
			taken = !negated
		}
	}
	return taken
}

// restsAt are the rests of the pattern below s, by either of its paths.
func restsAt(pattern string, s place) []string {
	left := rests(pattern, s.real)
	if filepath.IsAbs(pattern) {
		left = append(left, rests(pattern, s.named)...)
	}
	return left
}

// rests are what is left of the pattern to match below the directory dir, one
// for each way its first parts match dir's own names: every part matches one
// name and ** any number of them, which a relative pattern begins with. "" is
// among them when the pattern matches dir or a directory above it, and so
// takes all that is in dir.
func rests(pattern, dir string) []string {
	parts := strings.Split(strings.TrimSuffix(filepath.Clean(pattern), "/"), "/")
	switch parts[0] {
	case "":
	case ".", "..":
		return nil // which are no names
	default:
		parts = append([]string{"", "**"}, parts...)
	}
	// at[i] tells whether the first i parts match the names so far.
	at := make([]bool, len(parts)+1)
	at[0] = true
	for name := range strings.SplitSeq(strings.TrimSuffix(dir, "/"), "/") {
		next := make([]bool, len(at))
		next[len(parts)] = at[len(parts)]
		for i, part := range parts {
			ok := at[i]
			if part == "**" {
				next[i] = next[i] || ok
				ok = next[i]
			} else if ok {
				ok, _ = filepath.Match(part, name)
			}
			next[i+1] = next[i+1] || ok
		}
		at = next
	}
	var out []string
	for i, ok := range at {
		if ok {
			out = append(out, strings.Join(parts[i:], "/"))
		}
	}
	return out
}
