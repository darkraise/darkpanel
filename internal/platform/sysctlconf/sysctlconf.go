// Package sysctlconf reads the files that set kernel parameters when the host
// starts, as systemd-sysctl does (sysctl.d(5)).
package sysctlconf

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// dirs are where the files are: one in an earlier directory hides those of its
// name in the later ones.
var dirs = []string{"/etc/sysctl.d", "/run/sysctl.d", "/usr/local/lib/sysctl.d", "/usr/lib/sysctl.d", "/lib/sysctl.d"}

// Assignment is a line that gives a value to a parameter, or to every one that
// a pattern matches. Name is dotted, with a slash for a dot that belongs to a
// part of it: net.ipv4.conf.eth0/100.rp_filter. The blanks in Value are single.
type Assignment struct {
	Name, Value string
	except      bool // the line has no value: it keeps the parameter out of the patterns
}

// Sets reports whether the line is for the parameter name.
func (a Assignment) Sets(name string) bool {
	if a.Name == name {
		return true
	}
	ok, err := path.Match(separators.Replace(a.Name), separators.Replace(name))
	return err == nil && ok
}

// separators turns a dotted name into its path below /proc/sys and back.
var separators = strings.NewReplacer(".", "/", "/", ".")

// dotted is name with dots between its parts. The first separator in it says
// which of the two forms it has.
func dotted(name string) string {
	if i := strings.IndexAny(name, "./"); i >= 0 && name[i] == '/' {
		return separators.Replace(name)
	}
	return name
}

// Assignments are the lines of a file that set parameters.
func Assignments(data []byte) []Assignment {
	return slices.DeleteFunc(parse(data), func(a Assignment) bool { return a.except })
}

func parse(data []byte) []Assignment {
	var out []Assignment
	for line := range strings.Lines(string(data)) {
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		name, value, sets := strings.Cut(line, "=")
		name, minus := strings.CutPrefix(name, "-") // with a value: a failure does not count
		if name = strings.TrimSpace(name); name != "" && (sets || minus) {
			out = append(out, Assignment{Name: dotted(name), Value: strings.Join(strings.Fields(value), " "), except: !sets})
		}
	}
	return out
}

// Files are the files that count, in the order in which they are applied. glob
// is filepath.Glob or stands for it.
func Files(glob func(pattern string) ([]string, error)) ([]string, error) {
	byName := map[string]string{}
	for _, dir := range dirs {
		files, err := glob(dir + "/*.conf")
		if err != nil {
			return nil, fmt.Errorf("sysctlconf: list %s: %w", dir, err)
		}
		for _, file := range files {
			if name := path.Base(file); byName[name] == "" && name[0] != '.' {
				byName[name] = file
			}
		}
	}
	files := make([]string, 0, len(byName))
	for _, name := range slices.Sorted(maps.Keys(byName)) {
		files = append(files, byName[name])
	}
	return files, nil
}

// AtBoot is the value that the files below root give a parameter when the host
// starts, as it stands there; ok is false when none does. Of a value like
// "1 # on" the kernel takes the number. root is "/" but in tests.
func AtBoot(root, key string) (value string, ok bool, err error) {
	value, file, err := AtBootWith(root, key, "", "")
	return value, file != "", err
}

// AtBootWith is AtBoot once text has been added to the end of the file added,
// which need not be there yet, and names the file that has the last word: "" when
// none sets the parameter.
func AtBootWith(root, key, added, text string) (value, file string, err error) {
	files, err := Files(func(pattern string) ([]string, error) {
		found, err := filepath.Glob(filepath.Join(root, pattern))
		if mine, _ := path.Match(pattern, added); mine && !slices.Contains(found, filepath.Join(root, added)) {
			found = append(found, filepath.Join(root, added))
		}
		return found, err
	})
	if err != nil {
		return "", "", err
	}
	// The lines in the order in which they are applied, one for each name: a
	// line that repeats an earlier one stays where that was.
	var lines []Assignment
	from := map[string]string{} // the file of the line for a name
	for _, file := range files {
		data, err := os.ReadFile(file) //nolint:gosec // G304: a file of sysctl.d
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", "", fmt.Errorf("sysctlconf: %w", err)
		}
		if file == filepath.Join(root, added) {
			data = append(data, "\n"+text...)
		}
		for _, a := range parse(data) { // none for a link that leads nowhere
			if !slices.Contains(lines, a) {
				lines = append(slices.DeleteFunc(lines, func(l Assignment) bool { return l.Name == a.Name }), a)
				from[a.Name] = "/" + strings.TrimPrefix(strings.TrimPrefix(file, root), "/")
			}
		}
	}
	key = dotted(key)
	last := lineFor(lines, key)
	switch key {
	case "net.ipv4.ip_forward":
		// The kernel has a second name for it.
		last = max(last, lineFor(lines, "net.ipv4.conf.all.forwarding"))
	case "net.ipv6.conf.default.forwarding":
		// The kernel hands on to default what is written to all. A 0, which all
		// has at the start, is not written by systemd 252 and later.
		if all := lineFor(lines, "net.ipv6.conf.all.forwarding"); all > last && lines[all].Value != "0" {
			last = all
		}
	}
	if last < 0 {
		return "", "", nil
	}
	return lines[last].Value, from[lines[last].Name], nil
}

// lineFor is the index of the line that sets the parameter name, or -1: the one
// for this name, wherever it stands, or else the last pattern that matches it.
func lineFor(lines []Assignment, name string) int {
	if i := slices.IndexFunc(lines, func(l Assignment) bool { return l.Name == name }); i >= 0 {
		if lines[i].except {
			return -1
		}
		return i
	}
	for i, l := range slices.Backward(lines) {
		if !l.except && l.Sets(name) {
			return i
		}
	}
	return -1
}
