// Package records is the normal form of DNS records at Cloudflare. It reads
// Cloudflare's answers, writes the bodies of requests and compares records. It
// also finds out what the names of a zone answer and what a change of a record
// would do to them. It calls nothing.
package records

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Record is one DNS record. Its names and addresses are in the normal form. A
// text and Data stand as Cloudflare answered them, so that a record can be
// put back as it was.
type Record struct {
	ID       string
	Type     string
	Name     string
	Content  string          // the value of every kind but SRV and CAA; that of TXT is quoted strings
	SRV      *SRV            // the value of an SRV record
	CAA      *CAA            // the value of a CAA record
	Data     json.RawMessage // for the other kinds that have it: what Cloudflare builds Content from
	Priority *int            // of MX, SRV and URI
	TTL      int             // 1 is automatic, and a proxied record has no other
	Proxied  bool
	Comment  string
	Tags     []string // sorted
	Settings []string // the names of the settings that are on, sorted

	PrivateRouting bool

	// What Cloudflare says about a record and nobody can send.

	Proxiable    bool // whether the value the record has now can be proxied
	ReadOnly     bool // another product of Cloudflare manages the record
	EmailRouting bool // Email Routing made the record
	CreatedOn    time.Time
	ModifiedOn   time.Time
	Raw          json.RawMessage // the whole answer
}

// SRV is the value of an SRV record; its priority is that of the Record.
type SRV struct {
	Weight, Port int
	Target       string
}

// CAA is the value of a CAA record.
type CAA struct {
	Flags      int
	Tag, Value string
}

// Parse reads a record as Cloudflare answers it, and keeps raw. Members that
// say nothing, such as a null comment or a setting that is off, are the same
// as absent ones.
func Parse(raw []byte) (Record, error) {
	var a struct {
		ID             string           `json:"id"`
		Type           string           `json:"type"`
		Name           string           `json:"name"`
		Content        string           `json:"content"`
		Data           *json.RawMessage `json:"data"`
		Priority       *int             `json:"priority"`
		TTL            int              `json:"ttl"`
		Proxied        bool             `json:"proxied"`
		Proxiable      bool             `json:"proxiable"`
		Comment        string           `json:"comment"`
		Tags           []string         `json:"tags"`
		Settings       map[string]any   `json:"settings"`
		PrivateRouting bool             `json:"private_routing"`
		Meta           struct {
			ReadOnly     bool `json:"read_only"`
			EmailRouting bool `json:"email_routing"`
		} `json:"meta"`
		CreatedOn  time.Time `json:"created_on"`
		ModifiedOn time.Time `json:"modified_on"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return Record{}, fmt.Errorf("records: %w", err)
	}
	if a.Type == "" {
		return Record{}, errors.New("records: the answer holds no record")
	}
	r := Record{
		ID: a.ID, Type: a.Type, Name: FoldName(a.Name), Content: a.Content, Priority: a.Priority, TTL: a.TTL,
		Proxied: a.Proxied, Comment: a.Comment, Tags: slices.Sorted(slices.Values(a.Tags)), PrivateRouting: a.PrivateRouting,
		Proxiable: a.Proxiable, ReadOnly: a.Meta.ReadOnly, EmailRouting: a.Meta.EmailRouting, CreatedOn: a.CreatedOn, ModifiedOn: a.ModifiedOn,
		Raw: raw,
	}
	if a.Data != nil {
		r.Data = *a.Data
	}
	for name, on := range a.Settings {
		if on == true {
			r.Settings = append(r.Settings, name)
		}
	}
	slices.Sort(r.Settings)
	switch r.Type {
	case "A", "AAAA":
		if ip, err := netip.ParseAddr(a.Content); err == nil {
			r.Content = ip.String()
		}
	case "CNAME", "MX", "NS", "PTR":
		r.Content = FoldName(a.Content)
	case "SRV":
		var d struct {
			Priority, Weight, Port *int
			Target                 *string
		}
		if json.Unmarshal(r.Data, &d) == nil && d.Priority != nil && d.Weight != nil && d.Port != nil && d.Target != nil {
			r.SRV, r.Priority = &SRV{Weight: *d.Weight, Port: *d.Port, Target: FoldName(*d.Target)}, d.Priority
			r.Content, r.Data = "", nil
		}
	case "CAA":
		var d struct {
			Flags      *int
			Tag, Value *string
		}
		if json.Unmarshal(r.Data, &d) == nil && d.Flags != nil && d.Tag != nil && d.Value != nil {
			r.CAA = &CAA{Flags: *d.Flags, Tag: *d.Tag, Value: *d.Value}
			r.Content, r.Data = "", nil
		}
	}
	return r, nil
}

// Value is the record's value as text in the normal form.
func (r Record) Value() string {
	switch {
	case r.SRV != nil:
		return fmt.Sprintf("%d %d %s", r.SRV.Weight, r.SRV.Port, r.SRV.Target)
	case r.CAA != nil:
		return fmt.Sprintf(`%d %s "%s"`, r.CAA.Flags, r.CAA.Tag, r.CAA.Value)
	case r.Type == "TXT":
		if list, ok := readStrings(r.Content); ok {
			return writeStrings(list)
		}
	}
	return r.Content
}

// state is the normal form of a record.
type state struct {
	Type           string   `json:"type"`
	Name           string   `json:"name"`
	Content        string   `json:"content"`
	Priority       *int     `json:"priority,omitempty"`
	TTL            int      `json:"ttl"`
	Proxied        bool     `json:"proxied"`
	Comment        string   `json:"comment,omitempty"`
	Tags           []string `json:"tags,omitempty"`
	Settings       []string `json:"settings,omitempty"`
	PrivateRouting bool     `json:"privateRouting,omitempty"`
}

// State is the record in the normal form: what somebody configured, and
// nothing of what Cloudflare adds.
func (r Record) State() json.RawMessage {
	// Marshalling a struct of strings, numbers and booleans cannot fail.
	b, _ := json.Marshal(state{r.Type, r.Name, r.Value(), r.Priority, r.ttl(), r.Proxied, r.Comment, r.Tags, r.Settings, r.PrivateRouting})
	return b
}

// Difference is a field that differs between two records, with both values as
// a person reads them; one that a record does not have is "".
type Difference struct{ Field, From, To string }

// Differences compares two states that State gave.
func Differences(from, to json.RawMessage) []Difference {
	var a, b state
	// What State gave can be read, and null stands for no record.
	_, _ = json.Unmarshal(from, &a), json.Unmarshal(to, &b)
	was, is := a.fields(), b.fields()
	var list []Difference
	for i, f := range was {
		if f.text != is[i].text {
			list = append(list, Difference{f.name, f.text, is[i].text})
		}
	}
	return list
}

type field struct{ name, text string }

// fields are the fields of s, always the same ones in the same order.
func (s state) fields() []field {
	ttl, priority := strconv.Itoa(s.TTL), ""
	if s.TTL == 1 {
		ttl = "automatic"
	}
	if s.Priority != nil {
		priority = strconv.Itoa(*s.Priority)
	}
	onOff := func(on bool) string {
		if on {
			return "on"
		}
		return "off"
	}
	value := s.Content
	if s.Type == "TXT" {
		value = ShowText(value)
	}
	return []field{
		{"type", s.Type}, {"name", s.Name}, {"value", value}, {"priority", priority}, {"TTL", ttl}, {"proxy", onOff(s.Proxied)},
		{"comment", s.Comment}, {"tags", strings.Join(s.Tags, ", ")}, {"settings", strings.Join(s.Settings, ", ")},
		{"private routing", onOff(s.PrivateRouting)},
	}
}

// Same reports whether both records have the same normal form.
func (r Record) Same(other Record) bool { return bytes.Equal(r.State(), other.State()) }

// sameValue reports whether both records have the same value, the priority
// included.
func (r Record) sameValue(other Record) bool {
	return r.Value() == other.Value() && samePriority(r, other)
}

func samePriority(a, b Record) bool {
	return a.Priority == b.Priority || a.Priority != nil && b.Priority != nil && *a.Priority == *b.Priority
}

func (r Record) ttl() int {
	if r.Proxied {
		return 1
	}
	return r.TTL
}

// value is the part of a request that holds the record's value.
func (r Record) value() map[string]any {
	switch {
	case r.SRV != nil:
		return map[string]any{"data": map[string]any{
			"priority": r.Priority, "weight": r.SRV.Weight, "port": r.SRV.Port, "target": r.SRV.Target,
		}}
	case r.CAA != nil:
		return map[string]any{"data": map[string]any{"flags": r.CAA.Flags, "tag": r.CAA.Tag, "value": r.CAA.Value}}
	}
	m := map[string]any{"content": r.Content}
	if len(r.Data) > 0 {
		m = map[string]any{"data": r.Data}
	}
	if r.Priority != nil {
		m["priority"] = r.Priority
	}
	return m
}

// Create is the body of the request that makes r.
func Create(r Record) []byte {
	m := r.value()
	m["type"], m["name"], m["ttl"] = r.Type, r.Name, r.ttl()
	switch r.Type {
	case "A", "AAAA", "CNAME":
		m["proxied"] = r.Proxied
	}
	if r.Comment != "" {
		m["comment"] = r.Comment
	}
	if len(r.Tags) > 0 {
		m["tags"] = r.Tags
	}
	if len(r.Settings) > 0 {
		m["settings"] = settings(nil, r.Settings)
	}
	if r.PrivateRouting {
		m["private_routing"] = true
	}
	return encode(m)
}

// Patch is the body of the request that turns from into to: only the members
// that differ, and nil when none does. The parts of a value built from data go
// together. The type of a record cannot be changed.
func Patch(from, to Record) []byte {
	m := map[string]any{}
	if from.Name != to.Name {
		m["name"] = to.Name
	}
	value, priority := from.Value() != to.Value(), !samePriority(from, to)
	for k, v := range to.value() {
		// The priority of an SRV record is one of its data.
		changed := value || priority && to.SRV != nil
		if k == "priority" {
			changed = priority
		}
		if changed {
			m[k] = v
		}
	}
	if from.ttl() != to.ttl() {
		m["ttl"] = to.ttl()
	}
	if from.Proxied != to.Proxied {
		m["proxied"] = to.Proxied
	}
	if from.Comment != to.Comment {
		m["comment"] = to.Comment
	}
	if !slices.Equal(from.Tags, to.Tags) {
		m["tags"] = append([]string{}, to.Tags...)
	}
	if !slices.Equal(from.Settings, to.Settings) {
		m["settings"] = settings(from.Settings, to.Settings)
	}
	if from.PrivateRouting != to.PrivateRouting {
		m["private_routing"] = to.PrivateRouting
	}
	if len(m) == 0 {
		return nil
	}
	return encode(m)
}

// settings switches the settings named in on on and the others of was off.
func settings(was, on []string) map[string]bool {
	m := map[string]bool{}
	for _, name := range was {
		m[name] = false
	}
	for _, name := range on {
		m[name] = true
	}
	return m
}

// encode marshals a body, which holds only what json.Marshal takes: Data is
// a member of an answer that was read.
func encode(m map[string]any) []byte {
	b, _ := json.Marshal(m)
	return b
}
