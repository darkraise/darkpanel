package cloudflare

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/cloudflare/records"
)

const (
	// maxComment is how many characters a comment has at most, as on
	// Cloudflare's smallest plan.
	maxComment = 100
	// markerLength is that of every hostnameMarker, also where a plan has no
	// change id yet.
	markerLength = 36
)

// formOf lists the fields that the value of a record of the kind has here,
// beside the TTL and the comment, which every record has. A kind without a form
// is shown and can be deleted.
func formOf(kind string) []string {
	switch kind {
	case "A", "AAAA", "CNAME":
		return []string{"content", "proxied"}
	case "MX":
		return []string{"content", "priority"}
	case "TXT", "NS":
		return []string{"content"}
	case "SRV":
		return []string{"priority", "weight", "port", "target"}
	case "CAA":
		return []string{"flags", "tag", "value"}
	}
	return nil
}

// request asks for the new record of in. The change with the id changeID makes
// it.
func (in RecordCreateInput) request(changeID string) (recordRequest, error) {
	name, err := newName("/name", in.Name, in.Type)
	if err != nil {
		return recordRequest{}, err
	}
	r := records.Record{Type: in.Type, Name: name, TTL: 1}
	if err := in.fill(&r); err != nil {
		return recordRequest{}, err
	}
	r.Comment = marked(r.Comment, hostnameMarker(changeID))
	return recordRequest{
		zone: in.Zone, quota: true, overrides: in.Overrides,
		draft: func(domain) (records.Change, error) { return records.Change{After: &r}, nil },
	}, nil
}

func (in RecordUpdateInput) request() recordRequest {
	return recordRequest{zone: in.Zone, overrides: in.Overrides, draft: func(d domain) (records.Change, error) {
		from, err := d.find(in.Record)
		if err != nil {
			return records.Change{}, err
		}
		if formOf(from.Type) == nil {
			return records.Change{}, hostnameInvalid("/record", from.Type+" records can be deleted here, but not changed")
		}
		to := from
		if in.NewName != nil {
			if to.Name, err = newName("/newName", *in.NewName, from.Type); err != nil {
				return records.Change{}, err
			}
		}
		if err := in.fill(&to); err != nil {
			return records.Change{}, err
		}
		if in.Comment != nil {
			_, marker := d.comment(from)
			to.Comment = marked(to.Comment, marker)
		}
		return records.Change{Name: records.FoldName(in.Name), Before: &from, After: &to}, nil
	}}
}

func (in RecordDeleteInput) request() recordRequest {
	return recordRequest{zone: in.Zone, overrides: in.Overrides, draft: func(d domain) (records.Change, error) {
		from, err := d.find(in.Record)
		return records.Change{Name: records.FoldName(in.Name), Before: &from}, err
	}}
}

// find gives the record with the id. Of a domain that is shown only not every
// record may have been read, so it says that first.
func (d domain) find(id string) (records.Record, error) {
	if i := slices.IndexFunc(d.Records, func(r records.Record) bool { return r.ID == id }); i >= 0 {
		return d.Records[i], nil
	}
	if _, text := d.Closed(); text != "" {
		return records.Record{}, errcode.New(errcode.CloudflareRecordLocked, text)
	}
	return records.Record{}, errcode.New(noRecord.code, noRecord.text)
}

// newName checks the name that a record of the kind is to get.
func newName(path, typed, kind string) (string, error) {
	name, err := records.ParseName(path, typed)
	if err != nil {
		return "", err
	}
	if labels := strings.Split(name, "."); kind == "SRV" && (len(labels) < 2 || labels[0][0] != '_' || labels[1][0] != '_') {
		return "", hostnameInvalid(path, "the name of an SRV record begins with its service and its protocol, such as _sip._tcp.example.com")
	}
	return name, nil
}

// fill puts the fields of f into r. What r needs and neither has nor gets is
// refused, and so is what its kind does not have.
func (f RecordFields) fill(r *records.Record) error {
	form := formOf(r.Type)
	for _, x := range []struct {
		field string
		given bool
	}{
		{"content", f.Content != nil}, {"priority", f.Priority != nil}, {"weight", f.Weight != nil}, {"port", f.Port != nil},
		{"target", f.Target != nil}, {"flags", f.Flags != nil}, {"tag", f.Tag != nil}, {"value", f.Value != nil}, {"proxied", f.Proxied != nil},
	} {
		if x.given && !slices.Contains(form, x.field) {
			return hostnameInvalid("/"+x.field, r.Type+" records have no "+strings.Replace(x.field, "proxied", "proxy", 1))
		}
	}
	if err := f.fillValue(r); err != nil {
		return err
	}
	if f.Proxied != nil {
		r.Proxied = *f.Proxied
	}
	if f.TTL != nil {
		r.TTL = *f.TTL
		switch {
		case r.TTL != 1 && (r.TTL < 60 || r.TTL > 86400):
			return hostnameInvalid("/ttl", "the TTL is 60 to 86400 seconds, or 1 for automatic")
		case r.TTL != 1 && r.Proxied:
			return hostnameInvalid("/ttl", "the TTL of a proxied record is automatic")
		}
	}
	if f.Comment != nil {
		r.Comment = strings.TrimSpace(*f.Comment)
		switch {
		case utf8.RuneCountInString(r.Comment) > maxComment:
			return hostnameInvalid("/comment", fmt.Sprintf("the comment is at most %d characters", maxComment))
		case strings.ContainsFunc(r.Comment, unicode.IsControl):
			return hostnameInvalid("/comment", "the comment holds no control characters")
		}
	}
	return nil
}

// fillValue puts the fields of the value of r into it.
func (f RecordFields) fillValue(r *records.Record) error {
	if r.Type == "MX" || r.Type == "SRV" {
		if err := number("priority", f.Priority, &r.Priority, 65535); err != nil {
			return err
		}
	}
	switch r.Type {
	case "SRV":
		return f.fillSRV(r)
	case "CAA":
		return f.fillCAA(r)
	}
	if f.Content != nil || r.Content == "" {
		content, err := parseContent(r.Type, deref(f.Content))
		if err != nil {
			return err
		}
		// An old text without quotes reads like the same one in quotes, and to
		// type it again changes nothing.
		if r.Type != "TXT" || records.ShowText(content) != records.ShowText(r.Content) {
			r.Content = content
		}
	}
	if r.Type == "MX" && r.Content == "." && *r.Priority != 0 && (f.Content != nil || f.Priority != nil) {
		return hostnameInvalid("/priority", `the mail server "." says that the domain takes no mail, and its priority is 0`)
	}
	return nil
}

// parseContent gives the content that is sent for what a person typed.
func parseContent(kind, typed string) (string, error) {
	switch kind {
	case "A", "AAAA":
		return records.ParseAddress(kind, typed)
	case "TXT":
		return records.ParseText(typed)
	case "MX":
		return hostOrRoot("/content", typed)
	}
	return records.ParseHost("/content", typed)
}

func (f RecordFields) fillSRV(r *records.Record) error {
	var weight, port *int
	var srv records.SRV
	if r.SRV != nil {
		srv = *r.SRV
		weight, port = &srv.Weight, &srv.Port
	}
	if err := number("weight", f.Weight, &weight, 65535); err != nil {
		return err
	}
	if err := number("port", f.Port, &port, 65535); err != nil {
		return err
	}
	if f.Target != nil || r.SRV == nil {
		var err error
		if srv.Target, err = hostOrRoot("/target", deref(f.Target)); err != nil {
			return err
		}
	}
	r.SRV = &records.SRV{Weight: *weight, Port: *port, Target: srv.Target}
	return nil
}

func (f RecordFields) fillCAA(r *records.Record) error {
	var caa records.CAA
	if r.CAA != nil {
		caa = *r.CAA
	}
	flags := &caa.Flags
	if err := number("flags", f.Flags, &flags, 255); err != nil {
		return err
	}
	if f.Tag != nil {
		caa.Tag = *f.Tag
	}
	if f.Value != nil {
		caa.Value = *f.Value
	}
	if r.CAA == nil || f.Tag != nil || f.Value != nil {
		if err := checkCAA(caa); err != nil {
			return err
		}
	}
	r.CAA = &records.CAA{Flags: *flags, Tag: caa.Tag, Value: caa.Value}
	return nil
}

func checkCAA(c records.CAA) error {
	hidden := func(r rune) bool { return r < ' ' || r > '~' }
	switch {
	case c.Tag == "":
		return hostnameInvalid("/tag", "the tag is required: issue, issuewild or iodef")
	case c.Value == "":
		return hostnameInvalid("/value", "the value is required")
	case len(c.Value) > 255:
		return hostnameInvalid("/value", "the value is at most 255 characters")
	case strings.ContainsFunc(c.Value, hidden) || strings.ContainsAny(c.Value, `"\`):
		return hostnameInvalid("/value", `the value holds printable ASCII characters only, and neither " nor \`)
	case c.Tag == "iodef" && !strings.HasPrefix(c.Value, "mailto:") && !strings.HasPrefix(c.Value, "http:") && !strings.HasPrefix(c.Value, "https:"):
		return hostnameInvalid("/value", "reports go to an address that begins with mailto:, http: or https:")
	}
	return nil
}

// number puts a number that was given into to, which has to hold one then.
func number(field string, given *int, to **int, most int) error {
	if given != nil {
		*to = given
	}
	switch {
	case *to == nil:
		return hostnameInvalid("/"+field, "the "+field+" is required")
	case given != nil && (*given < 0 || *given > most):
		return hostnameInvalid("/"+field, fmt.Sprintf("a number from 0 to %d is expected here", most))
	}
	return nil
}

// hostOrRoot is records.ParseHost where the root, ".", stands for no host.
func hostOrRoot(path, typed string) (string, error) {
	if typed == "." {
		return typed, nil
	}
	return records.ParseHost(path, typed)
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// marked puts marker behind a comment, and leaves it out where Cloudflare
// would not take both.
func marked(comment, marker string) string {
	switch {
	case comment == "" || marker == "":
		return comment + marker
	case utf8.RuneCountInString(comment)+1+markerLength > maxComment:
		return comment
	}
	return comment + " " + marker
}

// hasMarker reports whether the comment of r ends with marker.
func hasMarker(r records.Record, marker string) bool {
	return r.Comment == marker || strings.HasSuffix(r.Comment, " "+marker)
}
