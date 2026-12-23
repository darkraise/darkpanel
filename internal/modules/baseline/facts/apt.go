package facts

import (
	"context"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
	"github.com/darkraise/darkpanel/internal/platform"
)

// aptFile is the name of a file of sources that apt reads.
var aptFile = lazyregexp.New(`^[A-Za-z0-9_:-][A-Za-z0-9_:.-]*\.(list|sources)$`)

// readApt finds the package sources whose signature apt does not check.
// Their addresses can hold a password and stay here.
func (d *deps) readApt(ctx context.Context, env core.Env, _ Input) (reading, error) {
	k, err := d.disk()
	if err != nil {
		return reading{}, err
	}
	out := &Apt{Unsigned: []string{}, Settings: []string{}}
	got := reading{set: func(f *Facts) { f.Apt = out }}
	const main, dir = "/etc/apt/sources.list", "/etc/apt/sources.list.d"
	files := []string{main}
	_, names, err := k.list(dir)
	got.miss(err)
	for _, name := range names {
		if aptFile.MatchString(name) {
			files = append(files, path.Join(dir, name))
		}
	}
	for _, file := range files {
		text, err := k.read(file, maxSmall)
		got.miss(err)
		unsigned := unsignedLines
		if path.Ext(file) == ".sources" {
			unsigned = unsignedEntries
		}
		if unsigned(text) {
			out.Unsigned = append(out.Unsigned, file)
		}
	}
	if dump, err := run(ctx, env, "/usr/bin/apt-config", platform.SystemAptConfigDump()); err != nil {
		got.missed = append(got.missed, reason(err))
	} else {
		out.Settings = append(out.Settings, uncheckedSettings(dump)...)
	}
	return k.with(got), nil
}

// aptYes and aptNo read a switch as apt does; other words are neither.
func aptYes(value string) bool {
	n, err := strconv.ParseInt(value, 0, 64)
	return err == nil && n == 1 || slices.Contains([]string{"yes", "true", "with", "on", "enable"}, strings.ToLower(value))
}

func aptNo(value string) bool {
	n, err := strconv.ParseInt(value, 0, 64)
	return err == nil && n == 0 || slices.Contains([]string{"no", "false", "without", "off", "disable"}, strings.ToLower(value))
}

// fromNetwork reports whether a source is no folder or medium of the host's
// own.
func fromNetwork(uri string) bool {
	scheme, _, _ := strings.Cut(uri, ":")
	return !slices.Contains([]string{"file", "copy", "cdrom"}, strings.ToLower(scheme))
}

// aptTrusts reports whether options have apt use a source without a
// signature. They go by their names in a *.list file.
func aptTrusts(options map[string]string) bool {
	return aptYes(options["trusted"]) || aptYes(options["allow-insecure"])
}

// unsignedLines reports whether a *.list file has a source that apt trusts
// without a signature: deb [trusted=yes] https://host/ suite component.
func unsignedLines(text []byte) bool {
	for line := range strings.Lines(string(text)) {
		kind, rest, _ := strings.Cut(strings.TrimLeft(strings.ReplaceAll(line, "\t", " "), " "), " ")
		inside, uri, ok := strings.Cut(strings.TrimLeft(rest, " "), "]")
		inside, open := strings.CutPrefix(inside, "[")
		if kind != "deb" && kind != "deb-src" || !ok || !open || !fromNetwork(strings.TrimSpace(uri)) {
			continue
		}
		options := map[string]string{}
		for _, option := range strings.Fields(inside) {
			name, value, _ := strings.Cut(option, "=")
			options[name] = strings.Trim(value, `"`)
		}
		if aptTrusts(options) {
			return true
		}
	}
	return false
}

// unsignedEntries is unsignedLines for a *.sources file, whose entries are
// fields with an empty line between them.
func unsignedEntries(text []byte) bool {
	entry := map[string]string{}
	last := ""
	unsigned := func() bool {
		return !aptNo(entry["enabled"]) && aptTrusts(entry) && slices.ContainsFunc(strings.Fields(entry["uris"]), fromNetwork)
	}
	for line := range strings.Lines(string(text)) {
		line = strings.TrimRight(line, "\r\n")
		switch {
		case strings.HasPrefix(line, "#"):
		case line == "":
			if unsigned() {
				return true
			}
			clear(entry)
		case line[0] == ' ' || line[0] == '\t':
			entry[last] = strings.TrimSpace(entry[last] + " " + strings.TrimSpace(line))
		default:
			name, value, _ := strings.Cut(line, ":")
			last = strings.ToLower(strings.TrimSpace(name))
			entry[last] = strings.TrimSpace(value)
		}
	}
	return unsigned()
}

// uncheckedNames are the settings that turn the check of signatures off for
// every source.
var uncheckedNames = []string{"Acquire::AllowInsecureRepositories", "APT::Get::AllowUnauthenticated"}

// uncheckedSettings lists those of uncheckedNames that are on in what
// apt-config dump prints. apt does not tell large letters from small ones in
// the name of a setting.
func uncheckedSettings(dump []byte) []string {
	var out []string
	for line := range strings.Lines(string(dump)) {
		key, value, _ := strings.Cut(strings.TrimSpace(line), " ")
		value = strings.Trim(strings.TrimSuffix(value, ";"), `"`)
		for _, name := range uncheckedNames {
			if strings.EqualFold(key, name) && aptYes(value) {
				out = append(out, name)
			}
		}
	}
	return out
}
