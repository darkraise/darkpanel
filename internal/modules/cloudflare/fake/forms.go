package fake

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	codeValidation = 1004 // the reason is in the chain
	codeReadOnly   = 1046
	codeContent    = 9005
	codeMXContent  = 9009
	codeTTL        = 9021
	codeProxied    = 9041
	codeTags       = 9300
	codeComment    = 9313
	codeQuota      = 81045
	codeHostTaken  = 81053
	codeCNAMETaken = 81054
	codeNSTaken    = 81056
	codeIdentical  = 81058
	// codeUnknown stands where nobody has recorded Cloudflare's code.
	codeUnknown = 1099
)

var errReadOnly = apiError{Code: codeReadOnly, Message: "This DNS record is managed by Email Routing."}

func writeRefusal(w http.ResponseWriter, e *apiError) {
	writeEnvelope(w, http.StatusBadRequest, envelope{Errors: []apiError{*e}, Messages: []string{}})
}

func refuse(code int, message string) *apiError { return &apiError{Code: code, Message: message} }

// invalid is the refusal of a value whose code Cloudflare gives in the chain.
func invalid(code int, message string) *apiError {
	return &apiError{Code: codeValidation, Message: "DNS Validation Error", Chain: []apiError{{Code: code, Message: message}}}
}

func (r Record) readOnly() bool {
	var meta struct {
		ReadOnly bool `json:"read_only"`
	}
	return r.Meta != "" && json.Unmarshal([]byte(r.Meta), &meta) == nil && meta.ReadOnly
}

// written applies the body of req to from and answers the record as Cloudflare stores it, or the refusal. self is
// the record that from belongs to, nil for a new one; the caller holds s.mu.
func (s *Server) written(req *http.Request, z *Zone, from Record, self *recordState) (Record, *apiError) {
	var body struct {
		Type           *string          `json:"type"`
		Name           *string          `json:"name"`
		Content        *string          `json:"content"`
		Data           json.RawMessage  `json:"data"`
		Priority       *int             `json:"priority"`
		TTL            *int             `json:"ttl"`
		Proxied        *bool            `json:"proxied"`
		Comment        *string          `json:"comment"`
		Tags           *[]string        `json:"tags"`
		Settings       *map[string]bool `json:"settings"`
		PrivateRouting *bool            `json:"private_routing"`
	}
	// Cloudflare ignores a member it does not know. The fake refuses it, so that a misspelled one shows.
	dec := json.NewDecoder(req.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		return Record{}, refuse(codeUnknown, "Invalid request: "+err.Error())
	}
	r := from
	if body.Type != nil {
		if self != nil && *body.Type != from.Type {
			return Record{}, refuse(codeUnknown, "The type of a record cannot be changed.")
		}
		r.Type = *body.Type
	}
	set(&r.Name, body.Name)
	set(&r.Content, body.Content)
	set(&r.Priority, body.Priority)
	set(&r.TTL, body.TTL)
	set(&r.Proxied, body.Proxied)
	set(&r.Comment, body.Comment)
	set(&r.PrivateRouting, body.PrivateRouting)
	if body.Tags != nil {
		r.Tags = strings.Join(slices.Sorted(slices.Values(*body.Tags)), ",")
	}
	if body.Settings != nil {
		on := strings.FieldsFunc(r.Settings, func(c rune) bool { return c == ',' })
		for name, v := range *body.Settings {
			on = slices.DeleteFunc(on, func(x string) bool { return x == name })
			if v {
				on = append(on, name)
			}
		}
		slices.Sort(on)
		r.Settings = strings.Join(on, ",")
	}
	if body.Data != nil {
		r.Data = string(body.Data)
	}
	if r.Name == "" {
		return Record{}, refuse(codeUnknown, "DNS name is invalid.")
	}
	r.Name = fullName(r.Name, z.Name)
	if (r.Type == "MX" || r.Type == "URI") && self == nil && body.Priority == nil {
		return Record{}, refuse(codeUnknown, "The priority is required.")
	}
	if self == nil || body.Content != nil || body.Data != nil {
		if refused := normalise(&r); refused != nil {
			return Record{}, refused
		}
	}
	switch {
	case r.Type == "CNAME" && r.Content == r.Name:
		return Record{}, invalid(codeUnknown, "A CNAME record cannot point to itself.")
	case r.TTL != 1 && (r.TTL < 60 || r.TTL > 86400):
		return Record{}, invalid(codeTTL, "Invalid TTL.")
	case r.Proxied && !proxiable(r):
		return Record{}, invalid(codeProxied, "This record type cannot be proxied.")
	case len(r.Comment) > 100:
		return Record{}, refuse(codeComment, "DNS record comment exceeds the maximum length of 100 characters.")
	case r.Tags != "" && strings.Count(r.Tags, ",")+1 > z.TagQuota:
		return Record{}, invalid(codeTags, fmt.Sprintf("DNS record has %d tags, exceeding the quota of %d.", strings.Count(r.Tags, ",")+1, z.TagQuota))
	}
	if r.Proxied {
		r.TTL = 1
	}
	return r, s.conflict(z, r, self)
}

func set[T any](to, from *T) {
	if from != nil {
		*to = *from
	}
}

// fullName is name as Cloudflare stores it: one that does not end in the zone's name goes below it.
func fullName(name, zone string) string {
	name = hostForm(name)
	switch {
	case name == "@" || name == zone:
		return zone
	case strings.HasSuffix(name, "."+zone):
		return name
	}
	return name + "." + zone
}

func hostForm(host string) string {
	if host == "." {
		return host
	}
	return strings.ToLower(strings.TrimSuffix(host, "."))
}

// dataForms are the kinds that are written through data: its members, with a "#" before those that are numbers and
// a "^" before those answered in capitals, and the text that Cloudflare builds of them.
var dataForms = map[string]struct{ members, text string }{
	"CAA":    {"#flags tag value", `%v %v "%v"`},
	"SRV":    {"#priority #weight #port target", "%[2]v %[3]v %[4]v"},
	"URI":    {"#weight target", `%v "%v"`},
	"HTTPS":  {"#priority target value", "%v %v %v"},
	"SVCB":   {"#priority target value", "%v %v %v"},
	"TLSA":   {"#usage #selector #matching_type ^certificate", "%v %v %v %v"},
	"SMIMEA": {"#usage #selector #matching_type ^certificate", "%v %v %v %v"},
	"DS":     {"#key_tag #algorithm #digest_type ^digest", "%v %v %v %v"},
	"DNSKEY": {"#flags #protocol #algorithm public_key", "%v %v %v %v"},
	"SSHFP":  {"#algorithm #type ^fingerprint", "%v %v %v"},
	"CERT":   {"#type #key_tag #algorithm certificate", "%v %v %v %v"},
	"NAPTR":  {"#order #preference flags service regex replacement", `%v %v "%v" "%v" "%v" %v`},
	"LOC": {"#lat_degrees #lat_minutes #lat_seconds lat_direction #long_degrees #long_minutes #long_seconds long_direction " +
		"#altitude #size #precision_horz #precision_vert", "%v %v %.3f %v %v %v %.3f %v %.2f %.2f %.2f %.2f"},
}

// normalise brings the value of r into the form that Cloudflare answers.
func normalise(r *Record) *apiError {
	if form, ok := dataForms[r.Type]; ok {
		return normaliseData(r, form.members, form.text)
	}
	if r.Data != "" {
		return refuse(codeUnknown, "This record type has no data.")
	}
	if r.Content == "" {
		return refuse(codeUnknown, "The content is required.")
	}
	addr, err := netip.ParseAddr(r.Content)
	switch r.Type {
	case "A", "AAAA":
		if err != nil || addr.Is4() != (r.Type == "A") {
			return refuse(codeContent, "Content for "+r.Type+" record must be a valid address.")
		}
		r.Content = addr.String()
	case "MX":
		if err == nil {
			return invalid(codeMXContent, "Content for MX record must be a hostname.")
		}
		r.Content = hostForm(r.Content)
	case "CNAME", "NS", "PTR":
		if err == nil {
			return invalid(codeUnknown, "Content for "+r.Type+" record is invalid.")
		}
		r.Content = hostForm(r.Content)
	case "TXT":
		content, ok := textForm(r.Content)
		if !ok {
			return invalid(codeUnknown, "The quotes of the TXT record do not match.")
		}
		r.Content = content
	case "OPENPGPKEY":
	default:
		return refuse(codeUnknown, "Invalid record type.")
	}
	return nil
}

// normaliseData checks and rewrites the data of r and builds its content.
func normaliseData(r *Record, members, text string) *apiError {
	var data map[string]any
	dec := json.NewDecoder(strings.NewReader(r.Data))
	dec.UseNumber() // as sent, whatever a float would make of it
	if err := dec.Decode(&data); err != nil || data == nil {
		return refuse(codeUnknown, "The data of the record are required.")
	}
	var values []any
	for _, member := range strings.Fields(members) {
		name := strings.TrimLeft(member, "#^")
		switch v := data[name].(type) {
		case json.Number:
			n, err := v.Float64()
			if err != nil || member[0] != '#' {
				return refuse(codeUnknown, "Invalid data: "+name)
			}
			values = append(values, n)
		case string:
			switch {
			case member[0] == '#':
				return refuse(codeUnknown, "Invalid data: "+name)
			case member[0] == '^':
				v = strings.ToUpper(v)
			case r.Type == "SRV":
				v = hostForm(v)
			}
			data[name] = v
			values = append(values, v)
		default:
			return refuse(codeUnknown, "Missing data: "+name)
		}
	}
	if r.Type == "SRV" {
		r.Priority = int(values[0].(float64))
	}
	// The value of an HTTPS or SVCB record can be empty.
	r.Content = strings.TrimSpace(fmt.Sprintf(text, values...))
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(data) // what was decoded can be encoded
	r.Data = strings.TrimSpace(b.String())
	return nil
}

var (
	// textStrings matches a whole text of quoted strings, textString one string of it, and textEscape an escape in
	// a string.
	textStrings = regexp.MustCompile(`(?s)^"([^"\\]|\\.)*"([ \t]+"([^"\\]|\\.)*")*$`)
	textString  = regexp.MustCompile(`(?s)"((?:[^"\\]|\\.)*)"`)
	textEscape  = regexp.MustCompile(`(?s)\\(?:[0-9][0-9][0-9]|.)`)
)

// textForm is a text as Cloudflare answers it. One that is not in quotes stays as it was sent. Quoted strings are
// split at 255 bytes, and their escapes are written anew.
func textForm(content string) (string, bool) {
	if !strings.HasPrefix(content, `"`) || !strings.HasSuffix(content, `"`) {
		return content, true
	}
	if !textStrings.MatchString(content) {
		return "", false
	}
	valid := true
	var out []string
	for _, m := range textString.FindAllStringSubmatch(content, -1) {
		raw := textEscape.ReplaceAllStringFunc(m[1], func(escape string) string {
			if len(escape) == 4 && escape[1] >= '0' && escape[1] <= '9' {
				n, err := strconv.ParseUint(escape[1:], 10, 8)
				valid = valid && err == nil
				return string([]byte{byte(n)})
			}
			return escape[1:]
		})
		for len(raw) > 255 {
			out, raw = append(out, quoted(raw[:255])), raw[255:]
		}
		out = append(out, quoted(raw))
	}
	return strings.Join(out, " "), valid
}

// quoted is one string of a text in quotes, with escapes for a quote, a backslash and every byte that is no printable
// ASCII character.
func quoted(raw string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, c := range []byte(raw) {
		switch {
		case c == '"' || c == '\\':
			b.WriteString(`\` + string(rune(c)))
		case c < ' ' || c > '~':
			fmt.Fprintf(&b, `\%03d`, c)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// proxiable reports whether Cloudflare proxies the value of r. It refuses private addresses, some of its own, and
// the targets that mail and certificate services check.
func proxiable(r Record) bool {
	switch r.Type {
	case "A", "AAAA":
		a, err := netip.ParseAddr(r.Content)
		return err == nil && a.IsGlobalUnicast() && !a.IsPrivate() && !netip.MustParsePrefix("1.1.1.0/24").Contains(a) &&
			!netip.MustParsePrefix("100.64.0.0/10").Contains(a)
	case "CNAME":
		for _, refused := range []string{"dkim2.mcsv.net", "dkim3.mcsv.net", "zmverify.zoho.com", "dkim.infusionmail.com", "dkim.amazonses.com"} {
			if r.Content == refused {
				return false
			}
		}
		for _, below := range []string{"dkim.amazonses.com", "onmicrosoft.com", "dkim.intercom.io", "acm-validations.aws"} {
			if strings.HasSuffix(r.Content, "."+below) {
				return false
			}
		}
		return true
	}
	return false
}

// conflict is the refusal of r beside the zone's other records, nil when it fits; the caller holds s.mu.
func (s *Server) conflict(z *Zone, r Record, self *recordState) *apiError {
	address := func(x Record) bool { return x.Type == "A" || x.Type == "AAAA" }
	// NS records on the domain's own name are ignored, and exclude nothing.
	delegation := func(x Record) bool { return x.Type == "NS" && x.Name != z.Name }
	for _, other := range s.records[z.ID] {
		if other == self || other.Name != r.Name {
			continue
		}
		host := address(other.Record) || other.Type == "CNAME"
		switch {
		case host && (r.Type == "CNAME" || delegation(r)):
			return refuse(codeHostTaken, "An A, AAAA, or CNAME record with that host already exists.")
		case other.Type == "CNAME" && address(r):
			return refuse(codeCNAMETaken, "A CNAME record with that host already exists.")
		case delegation(other.Record) != delegation(r) && other.Type != "DS" && r.Type != "DS":
			return refuse(codeNSTaken, "NS records with that host already exist.")
		case other.Type == r.Type && other.Content == r.Content && other.Priority == r.Priority:
			return refuse(codeIdentical, "An identical record already exists.")
		}
	}
	return nil
}
