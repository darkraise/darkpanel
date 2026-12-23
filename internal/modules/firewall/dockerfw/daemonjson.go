package dockerfw

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"unicode/utf8"
)

// DaemonFile is where the Docker daemon reads its settings, unless its command
// line names another file.
const DaemonFile = "/etc/docker/daemon.json"

// Backend is what the Docker daemon keeps its firewall rules in.
type Backend string

// The backends that Docker has.
const (
	BackendIPTables Backend = "iptables"
	BackendNFTables Backend = "nftables"
)

// ParseBackend reads a value of Docker's option firewall-backend. "" is
// Docker's default.
func ParseBackend(value string) (Backend, error) {
	if b := Backend(value); b == "" || b == BackendIPTables || b == BackendNFTables {
		return b, nil
	}
	return "", UnknownValue(backendKey)
}

// UnknownValue is the error about an option whose value Docker does not take.
func UnknownValue(option string) error {
	return fmt.Errorf("%q has a value that Docker does not know", option)
}

// DaemonOptions are the settings of the Docker daemon that decide about its
// firewall rules, as its file or its command line gives them. The zero value is
// a source without any of them, and Docker's defaults.
type DaemonOptions struct {
	Backend            *Backend // firewall-backend, nil when it is not set
	ConfigFile         *string  // config-file, which only the command line can name
	NoIPTables         bool     // iptables is false: no rules at all, with either backend
	NoIP6Tables        bool     // ip6tables is false: none for IPv6
	NoIPForward        bool     // ip-forward is false: Docker does not look whether the host forwards
	AllowDirectRouting bool     // allow-direct-routing: no rule against direct access to containers
}

// ReadDaemon reads the daemon's file as Docker does, to which an empty one is
// one without settings. The errors of this function and the next two read
// behind the file's name; they repeat nothing of what stands in it, because it
// can hold passwords.
func ReadDaemon(data []byte) (DaemonOptions, error) {
	data = bytes.TrimPrefix(data, byteOrderMark)
	if blank(data) {
		return DaemonOptions{}, nil
	}
	file, err := jsonObject(data)
	if err != nil {
		return DaemonOptions{}, err
	}
	var backend *string
	iptables, ip6tables, forward, direct := true, true, true, false
	for _, option := range []struct {
		key  string
		into any
	}{
		{backendKey, &backend}, {"iptables", &iptables}, {"ip6tables", &ip6tables}, {"ip-forward", &forward}, {"allow-direct-routing", &direct},
	} {
		if value, ok := file[option.key]; ok && json.Unmarshal(value, option.into) != nil {
			return DaemonOptions{}, UnknownValue(option.key)
		}
	}
	o := DaemonOptions{NoIPTables: !iptables, NoIP6Tables: !ip6tables, NoIPForward: !forward, AllowDirectRouting: direct}
	if backend != nil {
		b, err := ParseBackend(*backend)
		if err != nil {
			return DaemonOptions{}, err
		}
		o.Backend = &b
	}
	return o, nil
}

const (
	backendKey = "firewall-backend"
	pinMember  = `"firewall-backend": "iptables"`
	// pinFile is the file that holds nothing else.
	pinFile = "{\n  " + pinMember + "\n}\n"
)

// PinBackend puts the setting that keeps Docker on iptables in front of the
// others and leaves every other byte of the daemon's file as it is. An empty
// file becomes one with this setting alone. It refuses a file that names a
// backend already, and any that is not plainly one JSON object in UTF-8.
func PinBackend(data []byte) ([]byte, error) {
	if blank(data) {
		return append([]byte(pinFile), data...), nil
	}
	open, members, err := jsonMembers(data)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, m := range members {
		if m.key == backendKey {
			return nil, errors.New(`it sets "firewall-backend" already`)
		}
		if seen[m.key] {
			return nil, fmt.Errorf("line %d repeats a key", lineAt(data, m.begin))
		}
		seen[m.key] = true
	}
	pin := []byte(pinMember)
	if len(members) > 0 {
		// It stands behind the brace as the first setting does, on the same
		// line or on one of its own.
		pin = slices.Concat(data[open:members[0].begin], pin, []byte(","))
	}
	return slices.Concat(data[:open], pin, data[open:]), nil
}

// UnpinBackend takes out what PinBackend has put in, with its comma, wherever
// it stands by now. A file that names another backend, or none, stays as it is.
func UnpinBackend(data []byte) ([]byte, error) {
	if rest, ok := bytes.CutPrefix(data, []byte(pinFile)); ok && blank(rest) {
		return rest, nil
	}
	if blank(data) {
		return data, nil
	}
	open, members, err := jsonMembers(data)
	if err != nil {
		return nil, err
	}
	named := func(m jsonMember) bool { return m.key == backendKey }
	at := slices.IndexFunc(members, named)
	if at < 0 || slices.ContainsFunc(members[at+1:], named) || members[at].value != `"iptables"` {
		return data, nil
	}
	from, to := open, members[at].end
	switch {
	case at > 0:
		from = members[at-1].end
	case len(members) > 1:
		to += bytes.IndexByte(data[to:], ',') + 1
	}
	return slices.Concat(data[:from], data[to:]), nil
}

var (
	byteOrderMark = []byte("\ufeff")
	errNoObject   = errors.New("it does not hold one JSON object")
)

// blank reports whether data holds nothing but what JSON takes for a blank.
func blank(data []byte) bool { return len(bytes.Trim(data, " \t\r\n")) == 0 }

func lineAt(data []byte, at int) int { return 1 + bytes.Count(data[:at], []byte("\n")) }

// jsonObject reads the one object that the daemon's file holds, nil for null.
func jsonObject(data []byte) (map[string]json.RawMessage, error) {
	if !utf8.Valid(data) {
		return nil, errors.New("it is not UTF-8")
	}
	var object map[string]json.RawMessage
	err := json.Unmarshal(data, &object)
	var syntax *json.SyntaxError
	if errors.As(err, &syntax) {
		// The offset is the one behind the byte in question.
		return nil, fmt.Errorf("line %d is not valid JSON", lineAt(data, max(0, int(syntax.Offset)-1)))
	}
	if err != nil {
		return nil, errNoObject
	}
	return object, nil
}

// jsonMember is a member of the object that a file holds: its key, its value
// as it is written, and the bytes from the key to behind the value.
type jsonMember struct {
	key, value string
	begin, end int
}

// jsonMembers lists the members of the one object in data; open is the place
// behind its first brace.
func jsonMembers(data []byte) (open int, members []jsonMember, err error) {
	if bytes.HasPrefix(data, byteOrderMark) {
		return 0, nil, errors.New("it starts with a byte order mark")
	}
	object, err := jsonObject(data)
	if err != nil {
		return 0, nil, err
	}
	if object == nil {
		return 0, nil, errNoObject
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if _, err := dec.Token(); err != nil {
		return 0, nil, err
	}
	open = int(dec.InputOffset())
	for at := open; dec.More(); {
		token, err := dec.Token()
		if err != nil {
			return 0, nil, err
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return 0, nil, err
		}
		key, _ := token.(string)
		m := jsonMember{key: key, value: string(value), begin: len(data) - len(bytes.TrimLeft(data[at:], " \t\r\n,")), end: int(dec.InputOffset())}
		members = append(members, m)
		at = m.end
	}
	return open, members, nil
}
