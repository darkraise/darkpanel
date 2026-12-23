package records

import (
	"encoding/json"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// recorded is an answer of Cloudflare and, for the kinds a person can write,
// the values it was sent (testdata/recorded.LICENSE says where they are from).
type recorded struct {
	Sent *struct {
		Type, Name, Content, Target, Tag, Value, Comment string
		Priority, Weight, Port, Flags                    *int
		TTL                                              int
		Proxied                                          bool
	}
	Answer json.RawMessage
}

func readRecorded(t *testing.T) []recorded {
	t.Helper()
	b, err := os.ReadFile("testdata/recorded.json")
	if err != nil {
		t.Fatal(err)
	}
	var list []recorded
	if err := json.Unmarshal(b, &list); err != nil {
		t.Fatal(err)
	}
	return list
}

// typed makes the record Darkpanel would send for the values of r.
func (r recorded) typed(t *testing.T) Record {
	t.Helper()
	s := r.Sent
	out := Record{Type: s.Type, Priority: s.Priority, TTL: s.TTL, Proxied: s.Proxied, Comment: s.Comment}
	must := func(v string, err error) string {
		if err != nil {
			t.Fatalf("%s %s: %v", s.Type, s.Name, err)
		}
		return v
	}
	host := func(path, v string) string {
		if v == "." {
			return v
		}
		return must(ParseHost(path, v))
	}
	out.Name = must(ParseName("/name", s.Name))
	switch s.Type {
	case "A", "AAAA":
		out.Content = must(ParseAddress(s.Type, s.Content))
	case "TXT":
		if strings.HasPrefix(s.Content, `"`) {
			s.Content = `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s.Content) + `"`
		}
		out.Content = must(ParseText(s.Content))
	case "SRV":
		out.SRV = &SRV{Weight: *s.Weight, Port: *s.Port, Target: host("/target", s.Target)}
	case "CAA":
		out.CAA = &CAA{Flags: *s.Flags, Tag: s.Tag, Value: s.Value}
	default:
		out.Content = host("/content", s.Content)
	}
	return out
}

func parse(t *testing.T, raw string) Record {
	t.Helper()
	r, err := Parse([]byte(raw))
	if err != nil {
		t.Fatalf("Parse(%s): %v", raw, err)
	}
	return r
}

func object(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("%s is not an object: %v", raw, err)
	}
	return m
}

// TestRecordedAnswers holds the normal form to what Cloudflare really
// answered: written back, each answer gives its own text or data, and what
// was sent has the state of the answer.
func TestRecordedAnswers(t *testing.T) {
	list, sent := readRecorded(t), 0
	for i, rec := range list {
		answer, got := object(t, rec.Answer), parse(t, string(rec.Answer))
		if got.Value() != answer["content"] {
			t.Errorf("%d: the value of %s is %q", i+1, rec.Answer, got.Value())
		}
		body := object(t, Create(got))
		part := "content"
		if _, ok := answer["data"]; ok {
			part = "data"
		}
		if !reflect.DeepEqual(body[part], answer[part]) {
			t.Errorf("%d: %s is written back as %v", i+1, rec.Answer, body)
		}
		if rec.Sent == nil {
			continue
		}
		sent++
		want := rec.typed(t)
		if !want.Same(got) {
			t.Errorf("%d: sent %s\nanswered %s", i+1, want.State(), got.State())
		}
		if wire := object(t, Create(want)); !reflect.DeepEqual(wire[part], answer[part]) {
			t.Errorf("%d: %s is sent for the answer %s", i+1, wire, rec.Answer)
		}
	}
	if len(list) != 254 || sent != 202 {
		t.Errorf("%d answers, %d with what was sent; want 254 and 202", len(list), sent)
	}
}

// TestNormalForm: answers that mean the same have one state, and any other
// difference shows in it.
func TestNormalForm(t *testing.T) {
	const a = `"type":"A","name":"www.example.com","content":"203.0.113.10","ttl":300`
	for name, tc := range map[string]struct {
		a, b string
		same bool
	}{
		"case and final dot of a name": {a, strings.Replace(a, "www.example.com", "WWW.example.com.", 1), true},
		"members nothing is said by": {a, a + `,"proxied":false,"comment":null,"tags":[],"settings":{},"private_routing":false,` +
			`"proxiable":true,"meta":{"auto_added":false},"id":"r1","created_on":"2026-08-08T12:56:45.24591Z","modified_on":"2026-08-08T12:56:47Z"`, true},
		"an empty comment":         {a, a + `,"comment":""`, true},
		"a setting that is off":    {a, a + `,"settings":{"ipv4_only":false}`, true},
		"the order of the tags":    {a + `,"tags":["b:2","a:1"]`, a + `,"tags":["a:1","b:2"]`, true},
		"the TTL of a proxied one": {a + `,"proxied":true`, strings.Replace(a, "300", "1", 1) + `,"proxied":true`, true},
		"the form of an address":   {`"type":"AAAA","content":"2001:DB8:0:0::1"`, `"type":"AAAA","content":"2001:db8::1"`, true},
		"case and dot of a target": {`"type":"CNAME","content":"Shop.example.net."`, `"type":"CNAME","content":"shop.example.net"`, true},
		"those of a mail server":   {`"type":"MX","content":"Mx.example.net.","priority":1`, `"type":"MX","content":"mx.example.net","priority":1`, true},
		"those of a name server":   {`"type":"NS","content":"Ns1.example.net."`, `"type":"NS","content":"ns1.example.net"`, true},
		"those of a pointer":       {`"type":"PTR","content":"Host.example.net."`, `"type":"PTR","content":"host.example.net"`, true},
		"the split of a long text": {`"type":"TXT","content":"\"` + strings.Repeat("a", 300) + `\""`, `"type":"TXT","content":"\"` + strings.Repeat("a", 255) + `\" \"` + strings.Repeat("a", 45) + `\""`, true},
		"the escapes of a text":    {`"type":"TXT","content":"\"\\097\\;\""`, `"type":"TXT","content":"\"a;\""`, true},
		"the priority beside data": {srvAnswer(5), strings.Replace(strings.Replace(srvAnswer(5), `"priority":5,"data"`, `"data"`, 1),
			`"target":"sip.`, `"target":"SIP.`, 1), true},
		"data beside the text of it": {`"type":"LOC","content":"1 2 3","data":{"altitude":-24.05}`, `"type":"LOC","content":"1 2 3","data":{"altitude":-24.05000000000291}`, true},

		"the value":              {a, strings.Replace(a, "113.10", "113.11", 1), false},
		"the TTL":                {a, strings.Replace(a, "300", "60", 1), false},
		"the proxy":              {strings.Replace(a, "300", "1", 1), strings.Replace(a, "300", "1", 1) + `,"proxied":true`, false},
		"a comment":              {a, a + `,"comment":"x"`, false},
		"a tag":                  {a, a + `,"tags":["a:1"]`, false},
		"a setting that is on":   {a, a + `,"settings":{"ipv4_only":true}`, false},
		"private routing":        {a, a + `,"private_routing":true`, false},
		"the priority":           {`"type":"MX","content":"mx.example.com","priority":10`, `"type":"MX","content":"mx.example.com","priority":20`, false},
		"a border in a text":     {`"type":"TXT","content":"\"ab\""`, `"type":"TXT","content":"\"a\" \"b\""`, false},
		"no text at all":         {`"type":"TXT","content":""`, `"type":"TXT","content":"\"\""`, false},
		"a text without quotes":  {`"type":"TXT","content":"ab"`, `"type":"TXT","content":"\"ab\""`, false},
		"the root as a target":   {`"type":"MX","content":".","priority":0`, `"type":"MX","content":"","priority":0`, false},
		"the priority of an SRV": {srvAnswer(5), srvAnswer(6), false},
	} {
		x, y := parse(t, "{"+tc.a+"}"), parse(t, "{"+tc.b+"}")
		if x.Same(y) != tc.same || y.Same(x) != tc.same {
			t.Errorf("%s: same = %t for\n%s\n%s", name, x.Same(y), x.State(), y.State())
		}
	}
}

// TestDifferences: what differs between two states is said in the words and
// values that a person types.
func TestDifferences(t *testing.T) {
	const a = `"type":"A","name":"www.example.com","content":"203.0.113.10","ttl":300`
	for name, tc := range map[string]struct {
		from, to string
		want     []string
	}{
		"nothing": {a, a + `,"id":"r1","proxiable":true`, nil},
		"all of an address": {a, `"type":"A","name":"web.example.com","content":"203.0.113.11","ttl":1,"proxied":true,"comment":"moved"`,
			[]string{"name www.example.com > web.example.com", "value 203.0.113.10 > 203.0.113.11", "TTL 300 > automatic", "proxy off > on", "comment  > moved"}},
		"a comment goes": {a + `,"comment":"x"`, a, []string{"comment x > "}},
		"a priority":     {`"type":"MX","content":"mx.example.net","priority":10`, `"type":"MX","content":"mx.example.net","priority":0`, []string{"priority 10 > 0"}},
		"an SRV record": {srvAnswer(5), strings.Replace(srvAnswer(5), `"weight":6`, `"weight":8`, 1),
			[]string{"value 6 7 sip.example.com > 8 7 sip.example.com"}},
		"a text of one string": {`"type":"TXT","content":"\"v=spf1 -all\""`, `"type":"TXT","content":"\"v=spf1\" \" -all\""`,
			[]string{`value v=spf1 -all > "v=spf1" " -all"`}},
		"what nobody sets here": {a + `,"tags":["a:1"],"settings":{"ipv4_only":true}`, a + `,"tags":["a:1","b:2"],"private_routing":true`,
			[]string{"tags a:1 > a:1, b:2", "settings ipv4_only > ", "private routing off > on"}},
		"the kind": {`"type":"A","content":"x"`, `"type":"AAAA","content":"x"`, []string{"type A > AAAA"}},
	} {
		var got []string
		for _, d := range Differences(parse(t, "{"+tc.from+"}").State(), parse(t, "{"+tc.to+"}").State()) {
			got = append(got, d.Field+" "+d.From+" > "+d.To)
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
	if got := Differences(json.RawMessage("null"), json.RawMessage("null")); got != nil {
		t.Errorf("no record and no record: %+v", got)
	}
}

func srvAnswer(priority int) string {
	p := strconv.Itoa(priority)
	return `"type":"SRV","name":"_sip._tcp.example.com","content":"6 7 sip.example.com","priority":` + p +
		`,"data":{"port":7,"priority":` + p + `,"target":"sip.example.com","weight":6}`
}

func TestParse(t *testing.T) {
	const raw = `{"id":"r1","type":"MX","name":"Example.com","content":"route1.mx.cloudflare.net","priority":71,"proxiable":false,"proxied":false,` +
		`"ttl":1,"settings":{},"meta":{"email_routing":true,"read_only":true},"comment":null,"tags":[],` +
		`"created_on":"2024-11-12T22:00:34.677492Z","modified_on":"2024-11-13T22:00:34.677492Z","later":{"a":1}}`
	r := parse(t, raw)
	if r.ID != "r1" || r.Name != "example.com" || r.Priority == nil || *r.Priority != 71 || !r.ReadOnly || !r.EmailRouting || r.Proxiable {
		t.Errorf("parsed as %+v", r)
	}
	if r.CreatedOn.Day() != 12 || r.ModifiedOn.Day() != 13 {
		t.Errorf("created %v, modified %v", r.CreatedOn, r.ModifiedOn)
	}
	if string(r.Raw) != raw {
		t.Errorf("Raw = %s, want the answer with its unknown member", r.Raw)
	}
	if r := parse(t, "{"+srvAnswer(5)+"}"); r.SRV == nil || *r.SRV != (SRV{Weight: 6, Port: 7, Target: "sip.example.com"}) ||
		*r.Priority != 5 || r.Content != "" || r.Data != nil {
		t.Errorf("SRV record parsed as %+v, %+v", r, r.SRV)
	}
	if r := parse(t, `{"type":"CAA","content":"0 issue \"a\"","data":{"flags":128,"tag":"issue","value":"letsencrypt.org"}}`); r.CAA == nil ||
		*r.CAA != (CAA{Flags: 128, Tag: "issue", Value: "letsencrypt.org"}) || r.Value() != `128 issue "letsencrypt.org"` {
		t.Errorf("CAA record parsed as %+v, %+v", r, r.CAA)
	}
	all := parse(t, `{"type":"CNAME","settings":{"h":true,"b":true,"g":true,"a":false,"f":true,"c":true,"e":true,"d":true,"text":"on"}}`)
	if want := []string{"b", "c", "d", "e", "f", "g", "h"}; !reflect.DeepEqual(all.Settings, want) {
		t.Errorf("settings %v, want those that are on, in order: %v", all.Settings, want)
	}
	for _, raw := range []string{
		`{"type":"SRV","content":"as answered"}`,
		`{"type":"SRV","content":"as answered","data":{"priority":1,"weight":"6","port":7,"target":"a"}}`,
		`{"type":"SRV","content":"as answered","data":{"weight":6,"port":7,"target":"a"}}`,
		`{"type":"SRV","content":"as answered","data":{"priority":1,"port":7,"target":"a"}}`,
		`{"type":"SRV","content":"as answered","data":{"priority":1,"weight":6,"target":"a"}}`,
		`{"type":"SRV","content":"as answered","data":{"priority":1,"weight":6,"port":7}}`,
		`{"type":"CAA","content":"as answered","data":{"tag":"issue","value":"a"}}`,
		`{"type":"CAA","content":"as answered","data":{"flags":0,"value":"a"}}`,
		`{"type":"CAA","content":"as answered","data":{"flags":0,"tag":"issue"}}`,
	} {
		if r := parse(t, raw); r.Value() != "as answered" {
			t.Errorf("%s, whose data are not whole, has the value %q", raw, r.Value())
		}
	}
	for _, bad := range []string{``, `null`, `[]`, `"x"`, `{"ttl":"300"}`} {
		if r, err := Parse([]byte(bad)); err == nil {
			t.Errorf("Parse(%s) = %+v, want an error", bad, r)
		}
	}
}

func TestCreate(t *testing.T) {
	prio := func(n int) *int { return &n }
	for name, tc := range map[string]struct {
		r    Record
		want string
	}{
		"address": {Record{Type: "A", Name: "www.example.com", Content: "203.0.113.10", TTL: 300},
			`{"type":"A","name":"www.example.com","content":"203.0.113.10","ttl":300,"proxied":false}`},
		"proxied, whose TTL is automatic": {Record{Type: "CNAME", Name: "www.example.com", Content: "example.com", TTL: 300, Proxied: true, Comment: "mine"},
			`{"type":"CNAME","name":"www.example.com","content":"example.com","ttl":1,"proxied":true,"comment":"mine"}`},
		"mail": {Record{Type: "MX", Name: "example.com", Content: ".", TTL: 1, Priority: prio(0)},
			`{"type":"MX","name":"example.com","content":".","priority":0,"ttl":1}`},
		"service": {Record{Type: "SRV", Name: "_sip._tcp.example.com", TTL: 1, Priority: prio(5), SRV: &SRV{Weight: 6, Port: 7, Target: "sip.example.com"}},
			`{"type":"SRV","name":"_sip._tcp.example.com","data":{"priority":5,"weight":6,"port":7,"target":"sip.example.com"},"ttl":1}`},
		"authority": {Record{Type: "CAA", Name: "example.com", TTL: 1, CAA: &CAA{Tag: "issue", Value: "letsencrypt.org"}},
			`{"type":"CAA","name":"example.com","data":{"flags":0,"tag":"issue","value":"letsencrypt.org"},"ttl":1}`},
		"an answer with all it can hold": {parse(t, `{"id":"r1","type":"URI","name":"_ftp._tcp.example.com","content":"1 \"ftp://a\"","priority":10,`+
			`"data":{"target":"ftp://a","weight":1,"later":[1.50]},"ttl":60,"proxied":false,"proxiable":false,"comment":"c","tags":["b","a"],`+
			`"settings":{"ipv4_only":true,"ipv6_only":false},"private_routing":true,"meta":{},"created_on":"2026-08-08T12:56:45Z"}`),
			`{"type":"URI","name":"_ftp._tcp.example.com","priority":10,"data":{"target":"ftp://a","weight":1,"later":[1.5]},"ttl":60,"comment":"c",` +
				`"tags":["a","b"],"settings":{"ipv4_only":true},"private_routing":true}`},
		"an answer whose data say nothing": {parse(t, `{"type":"A","name":"www.example.com","content":"203.0.113.10","data":null,"ttl":1}`),
			`{"type":"A","name":"www.example.com","content":"203.0.113.10","ttl":1,"proxied":false}`},
		"a text as it was answered": {parse(t, `{"type":"TXT","name":"example.com","content":"\"\\195\\188\" \"b\"","ttl":1}`),
			`{"type":"TXT","name":"example.com","content":"\"\\195\\188\" \"b\"","ttl":1}`},
		"a text without quotes": {parse(t, `{"type":"TXT","name":"example.com","content":"v=spf1 -all","ttl":1}`),
			`{"type":"TXT","name":"example.com","content":"v=spf1 -all","ttl":1}`},
	} {
		if got := object(t, Create(tc.r)); !reflect.DeepEqual(got, object(t, []byte(tc.want))) {
			t.Errorf("%s: body %v\nwant %s", name, got, tc.want)
		}
	}
}

func TestPatch(t *testing.T) {
	const a = `{"type":"A","name":"www.example.com","content":"203.0.113.10","ttl":300,"proxied":false,"comment":"mine","tags":["a:1"],"settings":{"ipv4_only":true}}`
	const srv = `{"type":"SRV","name":"_sip._tcp.example.com","ttl":1,"priority":5,"data":{"priority":5,"weight":6,"port":7,"target":"sip.example.com"}}`
	edit := func(raw string, change func(*Record)) [2]Record {
		from := parse(t, raw)
		to := from
		change(&to)
		return [2]Record{from, to}
	}
	prio := 20
	for name, tc := range map[string]struct {
		records [2]Record
		want    string
	}{
		"nothing":         {edit(a, func(*Record) {}), ""},
		"the same value":  {edit(a, func(r *Record) { r.TTL, r.Tags = 300, []string{"a:1"} }), ""},
		"name and value":  {edit(a, func(r *Record) { r.Name, r.Content = "w.example.com", "203.0.113.11" }), `{"name":"w.example.com","content":"203.0.113.11"}`},
		"the TTL":         {edit(a, func(r *Record) { r.TTL = 60 }), `{"ttl":60}`},
		"the proxy on":    {edit(a, func(r *Record) { r.Proxied = true }), `{"proxied":true,"ttl":1}`},
		"no comment":      {edit(a, func(r *Record) { r.Comment = "" }), `{"comment":""}`},
		"tags back":       {edit(a, func(r *Record) { r.Tags = nil }), `{"tags":[]}`},
		"settings back":   {edit(a, func(r *Record) { r.Settings = []string{"ipv6_only"} }), `{"settings":{"ipv4_only":false,"ipv6_only":true}}`},
		"private routing": {edit(a, func(r *Record) { r.PrivateRouting = true }), `{"private_routing":true}`},
		"a mail server only": {edit(`{"type":"MX","name":"example.com","content":"mx.example.com","priority":10,"ttl":1}`,
			func(r *Record) { r.Content = "mx2.example.com" }), `{"content":"mx2.example.com"}`},
		"a priority only": {edit(`{"type":"MX","name":"example.com","content":"mx.example.com","priority":10,"ttl":1}`,
			func(r *Record) { r.Priority = &prio }), `{"priority":20}`},
		"one part of a service": {edit(srv, func(r *Record) { r.SRV = &SRV{Weight: 6, Port: 8, Target: "sip.example.com"} }),
			`{"data":{"priority":5,"weight":6,"port":8,"target":"sip.example.com"}}`},
		"the priority of a service": {edit(srv, func(r *Record) { r.Priority = &prio }),
			`{"data":{"priority":20,"weight":6,"port":7,"target":"sip.example.com"}}`},
		"a text": {edit(`{"type":"TXT","name":"example.com","content":"\"a\" \"b\"","ttl":1}`, func(r *Record) { r.Content = `"ab"` }), `{"content":"\"ab\""}`},
	} {
		got := Patch(tc.records[0], tc.records[1])
		switch {
		case tc.want == "" && got != nil:
			t.Errorf("%s: body %s, want none", name, got)
		case tc.want != "" && (got == nil || !reflect.DeepEqual(object(t, got), object(t, []byte(tc.want)))):
			t.Errorf("%s: body %s, want %s", name, got, tc.want)
		}
	}
}
