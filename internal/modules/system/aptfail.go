package system

import (
	"regexp"
	"strings"
)

// aptFailedPackage matches the lines that name the package an error is about.
var aptFailedPackage = []*regexp.Regexp{
	regexp.MustCompile(`^dpkg: error processing package (\S+) `),
	regexp.MustCompile(`^E: Unable to locate package (\S+)$`),
	regexp.MustCompile(`^E: Package '([^']+)' has no installation candidate`),
}

// failureDetail returns the package a failed run names last, "" when none,
// and the last 40 lines of its output. dpkg lists the failed packages
// indented under "Errors were encountered while processing:".
func failureDetail(out []byte) (pkg string, tail []string) {
	lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	if len(lines) == 1 && lines[0] == "" {
		lines = nil
	}
	under := false
	for _, l := range lines {
		switch {
		case strings.HasPrefix(l, "Errors were encountered while processing:"):
			under = true
			continue
		case under && strings.HasPrefix(l, " "):
			pkg = strings.TrimSpace(l)
			continue
		}
		under = false
		for _, re := range aptFailedPackage {
			if m := re.FindStringSubmatch(l); m != nil {
				pkg = m[1]
			}
		}
	}
	return pkg, lines[max(0, len(lines)-40):]
}
