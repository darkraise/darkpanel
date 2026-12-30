package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/core/schema"
)

// render writes an output for people (spec section 15): a list of objects
// is a table, any other value is "key: value" lines with nested keys joined
// by dots. An object holding only a list is the list's table. Null prints
// nothing. Every string it writes is sanitized.
//
// columns, when given, are the members that the table of a single list shows,
// in this order; one that no row has is left out.
func render(w io.Writer, raw json.RawMessage, columns ...string) error {
	if !json.Valid(raw) {
		return fmt.Errorf("render: the output is not valid JSON")
	}
	raw = bytes.TrimSpace(raw)
	switch raw[0] {
	case '[':
		return renderList(w, raw)
	case '{':
		ms, err := members(raw)
		if err != nil {
			return err
		}
		if len(ms) == 1 && isList(ms[0].Value) {
			return renderList(w, ms[0].Value, columns...)
		}
		var lines []string
		for _, m := range ms {
			if rows := objectRows(m.Value); len(rows) > 0 {
				if err := writeLines(w, lines); err != nil {
					return err
				}
				lines = nil
				if _, err := fmt.Fprintf(w, "%s:\n", sanitize(m.Key)); err != nil {
					return err
				}
				if err := renderList(w, m.Value); err != nil {
					return err
				}
				continue
			}
			lines = flatten(lines, m.Key, m.Value)
		}
		return writeLines(w, lines)
	case 'n':
		return nil
	}
	_, err := fmt.Fprintln(w, sanitize(scalarText(raw)))
	return err
}

func writeLines(w io.Writer, lines []string) error {
	for _, l := range lines {
		if _, err := fmt.Fprintln(w, sanitizeLines(l)); err != nil {
			return err
		}
	}
	return nil
}

func isList(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	return len(raw) > 0 && raw[0] == '['
}

// objectRows returns the elements of raw when it is a non-empty list of
// objects only.
func objectRows(raw json.RawMessage) []json.RawMessage {
	var items []json.RawMessage
	if !isList(raw) || json.Unmarshal(raw, &items) != nil || len(items) == 0 {
		return nil
	}
	for _, it := range items {
		if t := bytes.TrimSpace(it); len(t) == 0 || t[0] != '{' {
			return nil
		}
	}
	return items
}

// listTable is a list of an output and the columns that a terminal shows of it.
type listTable struct {
	name    string
	columns []string
}

// listTables are the lists of the outputs that hold more than a terminal can
// show, by action, in the order in which they are shown. --json prints everything.
var listTables = map[string][]listTable{
	"core.host.list": {{"hosts", []string{"name", "state", "online", "agentVersion", "supported", "os", "controllerAddress", "id"}}},
	auditListAction:  {{"entries", []string{"at", "actor", "action", "object", "phase", "result", "errorCode", "hostId", "changeId", "input"}}},
	"jobs.job.list": {
		{"jobs", []string{"slug", "schedule", "lastResult", "lastStart", "nextRun", "enabled", "running", "user"}},
		{"timers", []string{"name", "nextRun", "lastRun", "unit", "source"}},
		{"cron", []string{"schedule", "user", "source", "command"}},
	},
}

const auditListAction = "core.audit.list"

// pickColumns puts the listTables of action first in raw, an output of it, and
// reduces their objects to the columns, in their order. A column that no object
// has is left out, and one that only some have is empty in the others.
func pickColumns(action string, raw json.RawMessage) (json.RawMessage, error) {
	tables := listTables[action]
	if tables == nil {
		return raw, nil
	}
	ms, err := members(raw)
	if err != nil {
		return nil, err
	}
	var first []member
	for _, t := range tables {
		i := slices.IndexFunc(ms, func(m member) bool { return m.Key == t.name })
		if i < 0 {
			continue
		}
		m := ms[i]
		ms = slices.Delete(ms, i, i+1)
		if rows := objectRows(m.Value); rows != nil {
			if m.Value, err = pickRows(action, rows, t.columns); err != nil {
				return nil, err
			}
		}
		first = append(first, m)
	}
	return object(append(first, ms...)), nil
}

func pickRows(action string, rows []json.RawMessage, columns []string) (json.RawMessage, error) {
	fields := make([]map[string]json.RawMessage, len(rows))
	some := map[string]bool{}
	for i, r := range rows {
		if err := json.Unmarshal(r, &fields[i]); err != nil {
			return nil, err
		}
		if object, ok := fields[i]["object"]; ok && action == auditListAction && string(object) == "null" {
			if about := lifecycle.ObjectOf(fields[i]["input"]); about != "" {
				fields[i]["object"], _ = json.Marshal(about)
			}
		}
		for key := range fields[i] {
			some[key] = true
		}
	}
	for i := range rows {
		var picked []member
		for _, c := range columns {
			value, ok := fields[i][c]
			switch {
			case ok:
				picked = append(picked, member{Key: c, Value: value})
			case some[c]:
				picked = append(picked, member{Key: c, Value: json.RawMessage(`""`)})
			}
		}
		rows[i] = object(picked)
	}
	return json.Marshal(rows)
}

// object is the JSON object of ms, in their order.
func object(ms []member) json.RawMessage {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, m := range ms {
		if i > 0 {
			b.WriteByte(',')
		}
		key, _ := json.Marshal(m.Key)
		b.Write(key)
		b.WriteByte(':')
		b.Write(m.Value)
	}
	b.WriteByte('}')
	return b.Bytes()
}

// renderList writes a list of objects as a table, an empty list as
// "(none)", and anything else one element per line.
func renderList(w io.Writer, raw json.RawMessage, columns ...string) error {
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return err
	}
	if len(items) == 0 {
		_, err := fmt.Fprintln(w, "(none)")
		return err
	}
	rows := objectRows(raw)
	if rows == nil {
		for _, it := range items {
			if _, err := fmt.Fprintln(w, sanitize(cellText(it))); err != nil {
				return err
			}
		}
		return nil
	}
	var header []string
	cells := make([]map[string]string, 0, len(rows))
	for _, r := range rows {
		ms, err := members(r)
		if err != nil {
			return err
		}
		row := map[string]string{}
		for _, m := range ms {
			if !slices.Contains(header, m.Key) {
				header = append(header, m.Key)
			}
			row[m.Key] = cellText(m.Value)
		}
		cells = append(cells, row)
	}
	if len(columns) > 0 {
		header = slices.DeleteFunc(slices.Clone(columns), func(c string) bool { return !slices.Contains(header, c) })
		for _, row := range cells {
			row["id"] = shortID(row["id"])
		}
	}
	table := make([][]string, 0, len(cells))
	for _, row := range cells {
		line := make([]string, len(header))
		for i, h := range header {
			line[i] = row[h]
		}
		table = append(table, line)
	}
	return writeTable(w, header, table)
}

var dockerID = regexp.MustCompile(`^(?:sha256:)?([0-9a-f]{12})[0-9a-f]{52}$`)

// shortID is a Docker ID as Docker's own command line shows it, which every
// action takes too, and any other id as it is.
func shortID(id string) string {
	if m := dockerID.FindStringSubmatch(id); m != nil {
		return m[1]
	}
	return id
}

// writeTable writes header and rows, sanitized, as columns separated by
// two spaces. Sanitizing also escapes tabs and newlines, which would break
// the columns.
func writeTable(w io.Writer, header []string, rows [][]string) error {
	tw := tabwriter.NewWriter(w, 0, 8, 2, ' ', 0)
	for _, r := range append([][]string{header}, rows...) {
		cells := make([]string, len(r))
		for i, c := range r {
			cells[i] = sanitize(c)
		}
		if _, err := fmt.Fprintln(tw, strings.Join(cells, "\t")); err != nil {
			return err
		}
	}
	return tw.Flush()
}

// flatten appends "key: value" lines for raw under key: objects recurse
// with dotted keys, lists of scalars are comma-separated, and anything
// else nested is compact JSON.
func flatten(lines []string, key string, raw json.RawMessage) []string {
	raw = bytes.TrimSpace(raw)
	if len(raw) > 0 && raw[0] == '{' {
		ms, err := members(raw)
		if err == nil && len(ms) > 0 {
			for _, m := range ms {
				lines = flatten(lines, key+"."+m.Key, m.Value)
			}
			return lines
		}
	}
	return append(lines, key+": "+cellText(raw))
}

// cellText is a value as one line: a scalar's text, "-" for null, a list
// of scalars comma-separated, anything else compact JSON.
func cellText(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	var items []json.RawMessage
	if isList(raw) && json.Unmarshal(raw, &items) == nil {
		texts := make([]string, 0, len(items))
		for _, it := range items {
			if t := bytes.TrimSpace(it); len(t) > 0 && (t[0] == '{' || t[0] == '[') {
				return compact(raw)
			}
			texts = append(texts, scalarText(it))
		}
		if len(items) > 0 {
			return strings.Join(texts, ", ")
		}
	}
	if len(raw) > 0 && (raw[0] == '{' || raw[0] == '[') {
		return compact(raw)
	}
	return scalarText(raw)
}

func scalarText(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	var s string
	switch {
	case string(raw) == "null": // checked first: null unmarshals into a string as ""
		return "-"
	case json.Unmarshal(raw, &s) == nil:
		return s
	}
	return string(raw)
}

func compact(raw json.RawMessage) string {
	var b bytes.Buffer
	if json.Compact(&b, raw) != nil {
		return string(raw)
	}
	return b.String()
}

// secretOutputs are the top-level properties of t's output schema
// (schema.Output) marked secret, in schema order.
func secretOutputs(t reflect.Type) ([]string, error) {
	raw, err := schema.Output(t)
	if err != nil {
		return nil, err
	}
	var doc struct {
		propSchema
		Defs map[string]*propSchema `json:"$defs"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("output schema of %s: %w", t, err)
	}
	root := &doc.propSchema
	if name, ok := strings.CutPrefix(root.Ref, "#/$defs/"); ok && doc.Defs[name] != nil {
		root = doc.Defs[name]
	}
	props, err := members(root.Properties)
	if err != nil {
		return nil, fmt.Errorf("output schema of %s: %w", t, err)
	}
	var names []string
	for _, m := range props {
		var p propSchema
		if json.Unmarshal(m.Value, &p) == nil && p.Secret {
			names = append(names, m.Key)
		}
	}
	return names, nil
}

// noteSecrets tells the operator that the secret outputs shown are shown
// only once (spec section 5): the API never returns them again.
func noteSecrets(w io.Writer, names []string, raw json.RawMessage) {
	ms, _ := members(raw)
	var shown []string
	for _, m := range ms {
		if slices.Contains(names, m.Key) && scalarText(m.Value) != "-" && scalarText(m.Value) != "" {
			shown = append(shown, m.Key)
		}
	}
	switch len(shown) {
	case 0:
	case 1:
		_, _ = fmt.Fprintf(w, "\nThe %s above will not be shown again; store it now.\n", shown[0])
	default:
		_, _ = fmt.Fprintf(w, "\nThe %s above will not be shown again; store them now.\n", strings.Join(shown, " and "))
	}
}
