// Package dockerread reads what the firewall has to know about the Docker
// daemon of this host.
package dockerread

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
)

// unitDirs are where systemd looks for unit files: one in an earlier directory
// hides those of its name in the later ones, and so does a drop-in.
var unitDirs = []string{"/etc/systemd/system", "/run/systemd/system", "/usr/local/lib/systemd/system", "/usr/lib/systemd/system"}

const (
	dockerUnit = "docker.service"
	// maxFile is how much of a file is read.
	maxFile = 1 << 20
)

// Start is what Docker takes from its settings at its next start.
type Start struct {
	// Backend is the firewall backend that is named, "" for none and for an
	// empty value, and SetIn the file that names it: the daemon's own, or the
	// unit file or drop-in with the start command.
	Backend dockerfw.Backend
	SetIn   string
	// AlsoIn is the unit file or drop-in that names a backend beside the
	// daemon's file. Docker does not start then, not even if both are the same.
	// Backend is nftables if one of them is, for which a host has to be prepared.
	AlsoIn string
	// ConfigFile is the daemon's file, "" when the start command turns it off.
	ConfigFile string
	// RulesOff is the file that has Docker write no rules ("iptables": false).
	RulesOff    string
	NoIP6Tables bool
	// NoIPForward says that Docker does not look whether the host forwards.
	NoIPForward        bool
	AllowDirectRouting bool
}

// NextStart reads the settings of Docker's next start below root, which is "/"
// but in tests. pid is the running daemon's process (DaemonPID), 0 without one:
// it shows what the start command takes from elsewhere. The error is a file and
// a reason and repeats nothing else that stands in the files, which can hold
// passwords; Start then has what could be told.
func NextStart(root string, pid int) (Start, error) {
	start, err := startCommand(root)
	var line, file dockerfw.DaemonOptions
	if err == nil {
		line, err = start.options(root, pid)
	}
	s := Start{ConfigFile: dockerfw.DaemonFile}
	if line.ConfigFile != nil {
		s.ConfigFile = *line.ConfigFile
	}
	if s.ConfigFile != "" {
		data, ferr := ReadFile(root, s.ConfigFile)
		switch {
		case ferr == nil:
			file, ferr = dockerfw.ReadDaemon(data)
		case errors.Is(ferr, fs.ErrNotExist) && line.ConfigFile != nil:
			ferr = errors.New("the file is missing, and Docker does not start without it")
		case errors.Is(ferr, fs.ErrNotExist):
			ferr = nil
		}
		err = cmp.Or(err, about(s.ConfigFile, ferr))
	}

	switch {
	case file.Backend != nil && line.Backend != nil:
		s.Backend, s.SetIn, s.AlsoIn = cmp.Or(*file.Backend, *line.Backend), s.ConfigFile, start.file
		if *line.Backend == dockerfw.BackendNFTables {
			s.Backend = dockerfw.BackendNFTables
		}
	case file.Backend != nil:
		s.Backend, s.SetIn = *file.Backend, s.ConfigFile
	case line.Backend != nil:
		s.Backend, s.SetIn = *line.Backend, start.file
	}
	switch {
	case file.NoIPTables:
		s.RulesOff = s.ConfigFile
	case line.NoIPTables:
		s.RulesOff = start.file
	}
	s.NoIP6Tables = file.NoIP6Tables || line.NoIP6Tables
	s.NoIPForward = file.NoIPForward || line.NoIPForward
	s.AllowDirectRouting = file.AllowDirectRouting || line.AllowDirectRouting
	return s, err
}

// DaemonPID is the process of the running Docker daemon, 0 when there is none.
func DaemonPID(root string) int {
	data, err := ReadFile(root, "/run/docker.pid")
	pid, notNumber := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || notNumber != nil {
		return 0
	}
	return pid
}

// command is a value of ExecStart and the file it stands in.
type command struct{ file, text string }

// startCommand finds the command that systemd starts Docker with: the last one
// in the unit file and its drop-ins, which come in the order of their names. It
// is empty when there is none.
func startCommand(root string) (command, error) {
	var start command
	take := func(file string, text []byte) {
		for _, value := range execStarts(text) {
			start = command{file: file, text: value}
		}
	}
	file, text, err := firstUnit(root)
	if err != nil || len(text) == 0 { // an empty file masks the unit, as a link to /dev/null does
		return start, err
	}
	take(file, text)
	dropIns := map[string]string{}
	for _, dir := range slices.Backward(unitDirs) {
		dir = path.Join(dir, dockerUnit+".d")
		entries, err := os.ReadDir(filepath.Join(root, dir))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return start, about(dir, err)
		}
		for _, e := range entries {
			if name := e.Name(); strings.HasSuffix(name, ".conf") && name[0] != '.' {
				dropIns[name] = path.Join(dir, name)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(dropIns)) {
		text, err := ReadFile(root, dropIns[name])
		if err != nil && !errors.Is(err, fs.ErrNotExist) { // a link that leads nowhere
			return start, about(dropIns[name], err)
		}
		take(dropIns[name], text)
	}
	return start, nil
}

// firstUnit is Docker's unit file, with an empty text when there is none.
func firstUnit(root string) (file string, text []byte, err error) {
	for _, dir := range unitDirs {
		file = path.Join(dir, dockerUnit)
		if text, err = ReadFile(root, file); !errors.Is(err, fs.ErrNotExist) {
			return file, text, about(file, err)
		}
	}
	return "", nil, nil
}

// execStarts are the values that a unit file or a drop-in gives to ExecStart
// (systemd.syntax(7)). An empty one takes back those before it.
func execStarts(text []byte) []string {
	var out []string
	service, before := false, ""
	// The blank line ends one that goes on at the end of the file.
	for line := range strings.Lines(string(text) + "\n\n") {
		line = strings.TrimRight(line, "\r\n")
		if t := strings.TrimSpace(line); strings.HasPrefix(t, "#") || strings.HasPrefix(t, ";") {
			continue // also between the lines of one that goes on
		}
		line = before + line
		if before = ""; (len(line)-len(strings.TrimRight(line, `\`)))%2 == 1 {
			before = line[:len(line)-1] + " "
			continue
		}
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			service = line == "[Service]"
			continue
		}
		if key, value, ok := strings.Cut(line, "="); ok && service && strings.TrimSpace(key) == "ExecStart" {
			out = append(out, strings.TrimSpace(value))
		}
	}
	return out
}

// options reads the options of the start command. It takes some from elsewhere
// when it holds a variable or one of systemd's names with a %, or starts a
// program other than dockerd: there the running daemon's command line counts.
func (c command) options(root string, pid int) (dockerfw.DaemonOptions, error) {
	var o dockerfw.DaemonOptions
	words := splitWords(c.text)
	if len(words) == 0 {
		return o, nil
	}
	var err error
	if path.Base(words[0]) != "dockerd" || completed(strings.NewReplacer("$$", "", "%%", "").Replace(c.text)) {
		data, _ := ReadFile(root, fmt.Sprintf("/proc/%d/cmdline", pid))
		running := strings.Split(string(data), "\x00")
		if path.Base(running[0]) == "dockerd" {
			err = parseOptions(running, &o)
		} else {
			err = errors.New("the start command takes options from elsewhere, which only a running Docker shows")
		}
	}
	// The command itself comes last, because it may have changed since.
	return o, about(c.file, cmp.Or(parseOptions(words, &o), err))
}

// completed reports whether systemd puts something else into text.
func completed(text string) bool { return strings.ContainsAny(text, "$%") }

// parseOptions reads Docker's options among words into o. One that comes twice
// counts as it stands last.
func parseOptions(words []string, o *dockerfw.DaemonOptions) error {
	for i, word := range words {
		word, ok := strings.CutPrefix(word, "--")
		if !ok {
			continue
		}
		name, value, given := strings.Cut(word, "=")
		switch name {
		case "firewall-backend", "config-file":
			if !given && i+1 < len(words) {
				value = words[i+1]
			}
		case "iptables", "ip6tables", "ip-forward", "allow-direct-routing":
			if !given {
				value = "true"
			}
		default:
			continue
		}
		if completed(value) {
			continue
		}
		switch name {
		case "firewall-backend":
			b, err := dockerfw.ParseBackend(value)
			if err != nil {
				return err
			}
			o.Backend = &b
			continue
		case "config-file":
			o.ConfigFile = &value
			continue
		}
		on, err := strconv.ParseBool(value)
		if err != nil {
			return dockerfw.UnknownValue(name)
		}
		switch name {
		case "iptables":
			o.NoIPTables = !on
		case "ip6tables":
			o.NoIP6Tables = !on
		case "ip-forward":
			o.NoIPForward = !on
		case "allow-direct-routing":
			o.AllowDirectRouting = on
		}
	}
	return nil
}

// splitWords splits a command as systemd does: at blanks that are not in
// quotes. A backslash takes the character behind it as it is; the escapes that
// stand for another one occur in none of Docker's options that are read here.
func splitWords(text string) []string {
	var words []string
	var word []byte
	open, quote := false, byte(0)
	for i := 0; i < len(text); i++ {
		c := text[i]
		switch {
		case c == '\\' && i+1 < len(text):
			i++
			word, open = append(word, text[i]), true
		case quote != 0 && c == quote:
			quote = 0
		case quote == 0 && (c == '"' || c == '\''):
			quote, open = c, true
		case quote == 0 && (c == ' ' || c == '\t'):
			if open {
				words = append(words, string(word))
			}
			word, open = nil, false
		default:
			word, open = append(word, c), true
		}
	}
	if open {
		words = append(words, string(word))
	}
	return words
}

// ReadFile is the content of a file of the host below root, of at most maxFile bytes.
func ReadFile(root, name string) ([]byte, error) {
	// O_NONBLOCK keeps a FIFO from blocking the open.
	f, err := os.OpenFile(filepath.Join(root, path.Join("/", name)), os.O_RDONLY|syscall.O_NONBLOCK, 0) //nolint:gosec // G304: a file that systemd or Docker reads, too
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err == nil && len(data) > maxFile {
		err = errors.New("it is longer than 1 MiB")
	}
	if err != nil {
		return nil, err
	}
	return data, nil
}

// about is err behind the name of the file that it is about, nil for none. An
// error of the system names the file by itself, with root in front of it.
func about(file string, err error) error {
	if err == nil {
		return nil
	}
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		err = pathErr.Err
	}
	return fmt.Errorf("%s: %w", file, err)
}
