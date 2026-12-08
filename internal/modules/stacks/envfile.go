package stacks

import (
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/darkraise/darkpanel/internal/core/errcode"
)

const (
	// maxEnvPairs and maxEnvBytes bound a stack's env values: the pairs, and
	// the bytes of their names and values together.
	maxEnvPairs = 200
	maxEnvBytes = 64 << 10
	// envReservedPrefix starts the names Darkpanel writes itself.
	envReservedPrefix = "DARKPANEL_"
)

var envNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// unencodable reports whether a single-quoted .env line cannot carry value.
// Compose reads such a value as it is written, up to the next quote that no
// backslash precedes: a quote would end it early, a trailing backslash would
// take the closing quote for part of it, and a newline or a NUL byte would
// break the line.
func unencodable(value string) bool {
	return strings.ContainsAny(value, "'\n\x00") || strings.HasSuffix(value, `\`)
}

func envUnencodable(name string) error {
	return fieldRefusal(errcode.StacksEnvUnencodable, "/env/"+name, "the value of "+name+" holds a single quote, a newline or a NUL "+
		"byte, or ends in a backslash, and a .env file cannot carry it")
}

// EncodeEnv encodes values as a Compose .env file: one NAME='value' line per
// value, in the order of the names. The single quotes make Compose take each
// value as it is written, with no interpolation and no escape. A value the
// quotes cannot carry is refused with stacks.env_unencodable, which names its
// key and never the value.
func EncodeEnv(values map[string]string) ([]byte, error) {
	var b strings.Builder
	for _, name := range slices.Sorted(maps.Keys(values)) {
		value := values[name]
		switch {
		case !envNamePattern.MatchString(name):
			return nil, invalid("/env", "an env name is letters, digits and underscores, and starts with a letter or an underscore")
		case unencodable(value):
			return nil, envUnencodable(name)
		}
		b.WriteString(name + "='" + value + "'\n")
	}
	return []byte(b.String()), nil
}

// checkEnv refuses env values an operator may not give a stack: too many or
// too large, a name that is no env name or that is Darkpanel's own, and a
// value EncodeEnv cannot write.
func checkEnv(values map[string]string) error {
	if len(values) > maxEnvPairs {
		return invalid("/env", "a stack has at most "+strconv.Itoa(maxEnvPairs)+" env values")
	}
	size := 0
	for name, value := range values {
		size += len(name) + len(value)
	}
	if size > maxEnvBytes {
		return invalid("/env", "a stack's env names and values are at most 64 KiB together")
	}
	for _, name := range slices.Sorted(maps.Keys(values)) {
		switch {
		case !envNamePattern.MatchString(name):
			return invalid("/env", "an env name is letters, digits and underscores, and starts with a letter or an underscore")
		case strings.HasPrefix(name, envReservedPrefix):
			return invalid("/env/"+name, "names that start with "+envReservedPrefix+" are Darkpanel's own")
		case unencodable(values[name]):
			return envUnencodable(name)
		}
	}
	return nil
}

// envFile is stack name's .env file: values, and the data directory the
// stack's Compose files mount below.
func (m module) envFile(name string, values map[string]string) ([]byte, error) {
	all := maps.Clone(values)
	if all == nil {
		all = map[string]string{}
	}
	all[dataEnv] = m.d.treeDir + "/" + name + "/" + dataDir
	return EncodeEnv(all)
}
