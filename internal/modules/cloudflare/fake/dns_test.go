package fake

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

func fkRecordBody(name, content, comment string) string {
	b, _ := json.Marshal(map[string]any{"type": "CNAME", "name": name, "content": content, "comment": comment, "proxied": true, "ttl": 1})
	return string(b)
}

func fkIDs(t *testing.T, list []map[string]any) []string {
	t.Helper()
	var ids []string
	for _, m := range list {
		ids = append(ids, m["id"].(string))
	}
	return ids
}

// fkZone is a server with one zone, and the path of its records.
func fkZone(t *testing.T) (s *Server, zone, base string) {
	t.Helper()
	s = New(t)
	zone = s.AddZone("example.com")
	return s, zone, "/zones/" + zone + "/dns_records"
}

// fkSend writes a record and answers it; it fails when the write is refused.
func fkSend(t *testing.T, s *Server, method, path, body string) map[string]any {
	t.Helper()
	r := fkReq(t, s, method, path, Token, body)
	if r.Status != http.StatusOK {
		t.Fatalf("%s %s with %s: %d %s", method, path, body, r.Status, r.Body)
	}
	return fkObject(t, fkDecode(t, r).Result)
}

func TestFkZones(t *testing.T) {
	s := New(t)
	a, b := s.AddZone("example.com"), s.AddZone("example.org")
	if a == "" || a == b {
		t.Fatalf("zone ids %q %q", a, b)
	}
	s.EditZone(b, func(z *Zone) {
		z.Status, z.Type, z.Paused, z.AccountID, z.NameServers = "pending", "partial", true, "other", []string{"a.ns.example"}
	})
	all := fkList(t, fkDecode(t, fkReq(t, s, http.MethodGet, "/zones", Token, "")))
	if len(all) != 2 || all[0]["id"] != a || all[0]["name"] != "example.com" || all[0]["status"] != "active" || all[0]["type"] != "full" ||
		all[0]["paused"] != false || len(all[0]["name_servers"].([]any)) != 2 {
		t.Errorf("zones = %v", all)
	}
	for query, want := range map[string]string{"?name=Example.org": b, "?account.id=other": b, "?account.id=" + AccountID: a} {
		if got := fkIDs(t, fkList(t, fkDecode(t, fkReq(t, s, http.MethodGet, "/zones"+query, Token, "")))); !reflect.DeepEqual(got, []string{want}) {
			t.Errorf("zones%s = %v, want %s", query, got, want)
		}
	}
	one := fkObject(t, fkDecode(t, fkReq(t, s, http.MethodGet, "/zones/"+b, Token, "")).Result)
	if one["status"] != "pending" || one["type"] != "partial" || one["paused"] != true || one["account"].(map[string]any)["id"] != "other" ||
		!reflect.DeepEqual(one["name_servers"], []any{"a.ns.example"}) {
		t.Errorf("zone = %v", one)
	}
	s.EditZone(b, func(z *Zone) { z.Type = "internal" })
	if got := fkIDs(t, fkList(t, fkDecode(t, fkReq(t, s, http.MethodGet, "/zones", Token, "")))); !reflect.DeepEqual(got, []string{a}) {
		t.Errorf("zones %v, want an internal one left out", got)
	}
	if r := fkReq(t, s, http.MethodGet, "/zones/ffffffffffffffffffffffffffffffff", Token, ""); r.Status != http.StatusForbidden || fkCode(t, r) != 9109 {
		t.Errorf("an unknown zone: %d %s, want 403 with code 9109", r.Status, r.Body)
	}

	// An international domain has a Unicode name, and its records have the other.
	c := s.AddZone("xn--bcher-kva.example")
	s.EditZone(c, func(z *Zone) { z.Unicode = "bücher.example" })
	if one := fkObject(t, fkDecode(t, fkReq(t, s, http.MethodGet, "/zones/"+c, Token, "")).Result); one["name"] != "bücher.example" {
		t.Errorf("an international zone is named %v", one["name"])
	}
	for name, want := range map[string][]string{"b%C3%BCcher.example": {c}, "xn--bcher-kva.example": nil} {
		if got := fkIDs(t, fkList(t, fkDecode(t, fkReq(t, s, http.MethodGet, "/zones?name="+name, Token, "")))); !reflect.DeepEqual(got, want) {
			t.Errorf("zones named %s = %v, want %v", name, got, want)
		}
	}
	made := fkSend(t, s, http.MethodPost, "/zones/"+c+"/dns_records", `{"type":"A","name":"www.xn--bcher-kva.example","content":"203.0.113.10"}`)
	if made["name"] != "www.xn--bcher-kva.example" {
		t.Errorf("a record of an international zone is named %v", made["name"])
	}
}

// TestFkPages: a list comes in pages, with the totals of all of them.
func TestFkPages(t *testing.T) {
	s, zone, base := fkZone(t)
	for i := range 7 {
		s.AddRecord(zone, Record{Type: "A", Name: fmt.Sprintf("%c.example.com", 'g'-i), Content: "203.0.113.1"})
		s.AddZone(fmt.Sprintf("z%d.example", i))
	}
	page := func(path string) (names []string, e fkEnvelope) {
		e = fkDecode(t, fkReq(t, s, http.MethodGet, path, Token, ""))
		var list []struct{ Name string }
		if err := json.Unmarshal(e.Result, &list); err != nil {
			t.Fatalf("%s: %v", e.Result, err)
		}
		for _, one := range list {
			names = append(names, one.Name)
		}
		return names, e
	}
	names, e := page(base + "?per_page=3&page=3&order=name")
	if !reflect.DeepEqual(names, []string{"g.example.com"}) || e.ResultInfo.TotalCount != 7 || e.ResultInfo.TotalPages != 3 ||
		e.ResultInfo.Page != 3 || e.ResultInfo.PerPage != 3 || e.ResultInfo.Count != 1 {
		t.Errorf("the last page holds %v, result_info %+v", names, e.ResultInfo)
	}
	if names, _ := page(base + "?per_page=3&page=4"); len(names) != 0 {
		t.Errorf("a page behind the last holds %v", names)
	}
	if names, e := page("/zones?per_page=5&page=2"); len(names) != 3 || e.ResultInfo.TotalCount != 8 || e.ResultInfo.TotalPages != 2 {
		t.Errorf("the second page of the zones holds %v, result_info %+v", names, e.ResultInfo)
	}
	for _, path := range []string{base + "?per_page=5001", base + "?per_page=0", base + "?page=0", "/zones?per_page=51", "/zones?per_page=4"} {
		if r := fkReq(t, s, http.MethodGet, path, Token, ""); r.Status != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", path, r.Status)
		}
	}
	if r := fkReq(t, s, http.MethodGet, base+"?per_page=5000", Token, ""); r.Status != http.StatusOK {
		t.Errorf("5,000 records a page: %d, want 200", r.Status)
	}
}

func TestFkDNSRecords(t *testing.T) {
	s, zone, base := fkZone(t)
	r := fkReq(t, s, http.MethodPost, base, Token, fkRecordBody("a.example.com", "t1.cfargotunnel.com", "darkpanel:01J0"))
	rec := fkObject(t, fkDecode(t, r).Result)
	id, _ := rec["id"].(string)
	if r.Status != http.StatusOK || id == "" || rec["proxied"] != true || rec["comment"] != "darkpanel:01J0" || rec["type"] != "CNAME" {
		t.Fatalf("create: %d %s", r.Status, r.Body)
	}
	want := []Record{{ID: id, Type: "CNAME", Name: "a.example.com", Content: "t1.cfargotunnel.com", Comment: "darkpanel:01J0", Proxied: true, TTL: 1}}
	if got := s.Records(zone); !reflect.DeepEqual(got, want) {
		t.Errorf("Records = %+v, want %+v", got, want)
	}
	if r := fkReq(t, s, http.MethodPost, "/zones/nozone/dns_records", Token, fkRecordBody("a", "b", "")); r.Status != http.StatusNotFound {
		t.Errorf("unknown zone: status %d, want 404", r.Status)
	}

	own := s.AddRecord(zone, Record{Type: "A", Name: "b.example.com", Content: "192.0.2.1", Comment: "mine"})
	if own == "" || own == id {
		t.Fatalf("AddRecord answered %q", own)
	}
	for name, tc := range map[string]struct {
		query string
		ids   []string
	}{
		"nothing":                    {"", []string{id, own}},
		"name":                       {"name=B.example.com", []string{own}},
		"exact comment without case": {"comment.exact=Darkpanel:01j0", []string{id}},
		"comment part":               {"comment.contains=panel", []string{id}},
		"type":                       {"type=A", []string{own}},
		"no match":                   {"name=" + url.QueryEscape("c.example.com"), nil},
	} {
		if got := fkIDs(t, fkList(t, fkDecode(t, fkReq(t, s, http.MethodGet, base+"?"+tc.query, Token, "")))); !reflect.DeepEqual(got, tc.ids) {
			t.Errorf("filter %s: ids %v, want %v", name, got, tc.ids)
		}
	}

	if one := fkObject(t, fkDecode(t, fkReq(t, s, http.MethodGet, base+"/"+own, Token, "")).Result); one["content"] != "192.0.2.1" ||
		one["comment"] != "mine" || one["ttl"] != 1.0 {
		t.Errorf("get = %v", one)
	}
	if one := fkObject(t, fkDecode(t, fkReq(t, s, http.MethodDelete, base+"/"+id, Token, "")).Result); one["id"] != id {
		t.Fatalf("delete answered %v", one)
	}
	for _, method := range []string{http.MethodGet, http.MethodDelete, http.MethodPatch} {
		if r := fkReq(t, s, method, base+"/"+id, Token, "{}"); r.Status != http.StatusNotFound || fkCode(t, r) != 81044 {
			t.Errorf("%s of a deleted record: %d %s, want 404 with code 81044", method, r.Status, r.Body)
		}
	}
	s.BareDeletes(true)
	if r := fkReq(t, s, http.MethodDelete, base+"/"+own, Token, ""); r.Status != http.StatusOK || strings.TrimSpace(r.Body) != `{"result":{"id":"`+own+`"}}` {
		t.Errorf("a bare delete: %d %s, want only the id", r.Status, r.Body)
	}
	if got := s.Records(zone); len(got) != 0 {
		t.Errorf("Records after the deletes = %+v, want none", got)
	}
}

// fkRecorded is an answer of the real API and what it was sent, as the
// records package keeps them.
type fkRecorded struct {
	Sent, Answer map[string]any
}

// fkWire is the request body for the values of sent. A text goes out as one
// quoted string however long it is.
func fkWire(sent map[string]any) map[string]any {
	body := map[string]any{}
	for k, v := range sent {
		body[k] = v
	}
	data := map[string]any{}
	for _, k := range map[any][]string{"SRV": {"priority", "weight", "port", "target"}, "CAA": {"flags", "tag", "value"}}[sent["type"]] {
		data[k] = sent[k]
		delete(body, k)
	}
	if len(data) > 0 {
		body["data"] = data
	}
	if sent["type"] == "TXT" {
		body["content"] = `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(sent["content"].(string)) + `"`
	}
	return body
}

// TestFkNormalForms holds the fake to the recorded answers: it answers what
// Cloudflare did, both to what was sent and to the answer sent once more.
func TestFkNormalForms(t *testing.T) {
	b, err := os.ReadFile("../records/testdata/recorded.json")
	if err != nil {
		t.Fatal(err)
	}
	var list []fkRecorded
	if err := json.Unmarshal(b, &list); err != nil {
		t.Fatal(err)
	}
	s := New(t)
	base := "/zones/" + s.AddZone("dnscontroltest-cf.org") + "/dns_records"
	sent := 0
	for i, rec := range list {
		again := map[string]any{}
		for _, k := range []string{"type", "name", "ttl", "proxied", "comment", "data"} {
			if v, ok := rec.Answer[k]; ok {
				again[k] = v
			}
		}
		if _, ok := again["data"]; !ok {
			again["content"] = rec.Answer["content"]
			if p, ok := rec.Answer["priority"]; ok {
				again["priority"] = p
			}
		}
		bodies := []map[string]any{again}
		if rec.Sent != nil {
			sent++
			bodies = append(bodies, fkWire(rec.Sent))
		}
		for _, body := range bodies {
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			got := fkSend(t, s, http.MethodPost, base, string(raw))
			fkSend(t, s, http.MethodDelete, base+"/"+got["id"].(string), "")
			if tags, ok := got["tags"].([]any); !ok || len(tags) != 0 {
				t.Errorf("%d: tags %v, want an empty list", i+1, got["tags"])
			}
			// What the recording's client does not keep: null comments and tags.
			delete(got, "tags")
			if got["comment"] == nil {
				delete(got, "comment")
			}
			want := map[string]any{}
			for k, v := range rec.Answer {
				want[k] = v
			}
			for _, k := range []string{"id", "created_on", "modified_on"} {
				if got[k] == nil {
					t.Errorf("%d: the answer has no %s", i+1, k)
				}
				delete(got, k)
				delete(want, k)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("%d: %s is answered with\n%v\nCloudflare answered\n%v", i+1, raw, got, want)
			}
		}
	}
	if len(list) != 254 || sent != 202 {
		t.Errorf("%d answers, %d with what was sent; want 254 and 202", len(list), sent)
	}
}

// TestFkWrites: what else a write does, beyond the recorded answers.
func TestFkWrites(t *testing.T) {
	s, zone, base := fkZone(t)
	for name, tc := range map[string]struct{ body, member, want string }{
		"short strings stay apart":       {`{"type":"TXT","name":"t.example.com","content":"\"a\" \"b\""}`, "content", `"a" "b"`},
		"other spaces between strings":   {`{"type":"TXT","name":"t.example.com","content":"\"a\"\t \"b\""}`, "content", `"a" "b"`},
		"a long string is split":         {`{"type":"TXT","name":"t.example.com","content":"\"` + strings.Repeat("a", 256) + `\" \"b\""}`, "content", `"` + strings.Repeat("a", 255) + `" "a" "b"`},
		"a text without quotes stays so": {`{"type":"TXT","name":"t.example.com","content":"v=spf1 -all"}`, "content", `v=spf1 -all`},
		"a long one too":                 {`{"type":"TXT","name":"t.example.com","content":"` + strings.Repeat("a", 256) + `"}`, "content", strings.Repeat("a", 256)},
		"and one with a quote inside":    {`{"type":"TXT","name":"t.example.com","content":"\"a\" b"}`, "content", `"a" b`},
		"escapes are written anew":       {`{"type":"TXT","name":"t.example.com","content":"\"\\097\\;\\\"\\\\\" \"é\\010\""}`, "content", `"a;\"\\" "\195\169\010"`},
		"an escaped byte counts once":    {`{"type":"TXT","name":"t.example.com","content":"\"` + strings.Repeat("a", 254) + `éb\""}`, "content", `"` + strings.Repeat("a", 254) + `\195" "\169b"`},
		"short IPv6":                     {`{"type":"AAAA","name":"t.example.com","content":"2001:DB8:0::1"}`, "content", "2001:db8::1"},
		"no final dot":                   {`{"type":"CNAME","name":"T.example.com.","content":"Example.net."}`, "content", "example.net"},
		"the name without a final dot":   {`{"type":"CNAME","name":"T.example.com.","content":"Example.net."}`, "name", "t.example.com"},
		"the domain itself":              {`{"type":"A","name":"@","content":"203.0.113.1"}`, "name", "example.com"},
		"a name outside goes below":      {`{"type":"A","name":"www.example.org","content":"203.0.113.1"}`, "name", "www.example.org.example.com"},
		"a key record":                   {`{"type":"DNSKEY","name":"t.example.com","data":{"flags":257,"protocol":3,"algorithm":13,"public_key":"fRnj="}}`, "content", "257 3 13 fRnj="},
		"a certificate":                  {`{"type":"CERT","name":"t.example.com","data":{"type":1,"key_tag":2,"algorithm":3,"certificate":"TUl"}}`, "content", "1 2 3 TUl"},
		"a mail certificate":             {`{"type":"SMIMEA","name":"t.example.com","data":{"usage":3,"selector":1,"matching_type":1,"certificate":"ab"}}`, "content", "3 1 1 AB"},
		"an address of a service":        {`{"type":"URI","name":"t.example.com","priority":10,"data":{"weight":1,"target":"ftp://a"}}`, "content", `1 "ftp://a"`},
		"a PGP key":                      {`{"type":"OPENPGPKEY","name":"t.example.com","content":"mDME"}`, "content", "mDME"},
	} {
		got := fkSend(t, s, http.MethodPost, base, tc.body)
		if got[tc.member] != tc.want {
			t.Errorf("%s: %s = %q, want %q", name, tc.member, got[tc.member], tc.want)
		}
		fkSend(t, s, http.MethodDelete, base+"/"+got["id"].(string), "")
	}

	s.EditZone(zone, func(z *Zone) { z.TagQuota = 20 })
	made := fkSend(t, s, http.MethodPost, base, `{"type":"CNAME","name":"c.example.com","content":"example.net","ttl":300,"comment":"mine",`+
		`"tags":["b:2","a:1"],"settings":{"flatten_cname":true},"private_routing":true}`)
	if !reflect.DeepEqual(made["tags"], []any{"a:1", "b:2"}) || !reflect.DeepEqual(made["settings"], map[string]any{"flatten_cname": true}) ||
		made["private_routing"] != true {
		t.Errorf("created %v", made)
	}
	want := Record{ID: made["id"].(string), Type: "CNAME", Name: "c.example.com", Content: "example.net", Comment: "mine", TTL: 300,
		Tags: "a:1,b:2", Settings: "flatten_cname", PrivateRouting: true}
	if got := s.Records(zone); len(got) != 1 || got[0] != want {
		t.Errorf("Records = %+v, want %+v", got, want)
	}

	path := base + "/" + made["id"].(string)
	patched := fkSend(t, s, http.MethodPatch, path, `{"proxied":true}`)
	if patched["ttl"] != 1.0 || patched["proxied"] != true || patched["comment"] != "mine" || patched["content"] != "example.net" {
		t.Errorf("patched %v, want only the proxy and the TTL changed", patched)
	}
	if patched["created_on"] != made["created_on"] || !fkTime(t, patched["modified_on"]).After(fkTime(t, made["modified_on"])) {
		t.Errorf("created %v and modified %v, before %v", patched["created_on"], patched["modified_on"], made["modified_on"])
	}
	patched = fkSend(t, s, http.MethodPatch, path, `{"proxied":false,"comment":"","tags":[],"settings":{"flatten_cname":false},"private_routing":false,"name":"d.example.com"}`)
	if patched["comment"] != nil || len(patched["tags"].([]any)) != 0 || !reflect.DeepEqual(patched["settings"], map[string]any{"flatten_cname": false}) ||
		patched["private_routing"] != nil || patched["name"] != "d.example.com" {
		t.Errorf("patched %v, want the comment, the tags and the settings gone", patched)
	}
	if patched = fkSend(t, s, http.MethodPatch, path, `{"content":"Example.org."}`); patched["content"] != "example.org" {
		t.Errorf("a new target is stored as %q, want example.org", patched["content"])
	}

	srv := fkSend(t, s, http.MethodPost, base, `{"type":"SRV","name":"_sip._tcp.example.com","data":{"priority":5,"weight":6,"port":7,"target":"Sip.example.com."}}`)
	if srv["content"] != "6 7 sip.example.com" || srv["priority"] != 5.0 {
		t.Errorf("SRV record %v", srv)
	}
	if r := fkReq(t, s, http.MethodPatch, base+"/"+srv["id"].(string), Token, `{"data":{"port":8}}`); r.Status != http.StatusBadRequest {
		t.Errorf("a patch with a part of data: %d %s, want 400, since data is replaced and not merged", r.Status, r.Body)
	}
}

// TestFkTimes: no two changes have the same time, however fast they follow,
// so a record's modified_on tells whether it was changed.
func TestFkTimes(t *testing.T) {
	s, zone, base := fkZone(t)
	for range 200 {
		s.AddRecord(zone, Record{Type: "A", Name: "a.example.com", Content: "203.0.113.1"})
	}
	var last time.Time
	for i, r := range fkList(t, fkDecode(t, fkReq(t, s, http.MethodGet, base+"?per_page=5000", Token, ""))) {
		if at := fkTime(t, r["modified_on"]); !at.After(last) {
			t.Fatalf("record %d is of %v, the one before of %v", i, at, last)
		} else {
			last = at
		}
	}
}

// TestFkPatchKeepsTheRest: a change that does not name the value leaves it as
// it is stored, in whatever form.
func TestFkPatchKeepsTheRest(t *testing.T) {
	s, zone, base := fkZone(t)
	for _, r := range []Record{
		{Type: "TXT", Name: "example.com", Content: "v=spf1 -all"},
		{Type: "LOC", Name: "example.com", Content: "1 2 3"},
		{Type: "CNAME", Name: "sub.*.example.com", Content: "Example.net."},
	} {
		r.ID = s.AddRecord(zone, r)
		fkSend(t, s, http.MethodPatch, base+"/"+r.ID, `{"ttl":60}`)
		list := s.Records(zone)
		if r.TTL = 60; list[len(list)-1] != r {
			t.Errorf("a new TTL makes it %+v, want %+v", list[len(list)-1], r)
		}
	}
	id := s.AddRecord(zone, Record{Type: "CNAME", Name: "a.example.com", Content: "b.example.com"})
	if r := fkReq(t, s, http.MethodPatch, base+"/"+id, Token, `{"name":"b.example.com"}`); r.Status != http.StatusBadRequest {
		t.Errorf("a CNAME renamed to its own target: %d %s, want 400", r.Status, r.Body)
	}
}

func fkTime(t *testing.T, v any) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339Nano, v.(string))
	if err != nil {
		t.Fatal(err)
	}
	return at
}

// TestFkRefusals: each refusal carries Cloudflare's code, at the top or in
// the chain of 1004, and changes nothing.
func TestFkRefusals(t *testing.T) {
	s, zone, base := fkZone(t)
	for _, r := range []Record{
		{Type: "A", Name: "a.example.com", Content: "203.0.113.1"},
		{Type: "CNAME", Name: "c.example.com", Content: "example.net"},
		{Type: "NS", Name: "sub.example.com", Content: "ns1.example.net"},
		{Type: "MX", Name: "example.com", Content: "mx.example.com", Priority: 10},
		{Type: "TXT", Name: "example.com", Content: `"a"`},
		{Type: "NS", Name: "example.com", Content: "ns9.example.net"},
	} {
		s.AddRecord(zone, r)
	}
	managed := s.AddRecord(zone, Record{Type: "MX", Name: "example.com", Content: "route1.mx.cloudflare.net", Priority: 5, Meta: `{"email_routing":true,"read_only":true}`})
	before := s.Records(zone)
	address := s.Records(zone)[0].ID
	for name, tc := range map[string]struct {
		method, path, body string
		code               int
		chained            bool
	}{
		"an address beside a CNAME":        {http.MethodPost, "", `{"type":"A","name":"c.example.com","content":"203.0.113.2"}`, 81054, false},
		"a CNAME beside an address":        {http.MethodPost, "", `{"type":"CNAME","name":"a.example.com","content":"example.net"}`, 81053, false},
		"the same CNAME":                   {http.MethodPost, "", `{"type":"CNAME","name":"c.example.com","content":"example.net"}`, 81053, false},
		"a text at a delegation":           {http.MethodPost, "", `{"type":"TXT","name":"sub.example.com","content":"\"a\""}`, 81056, false},
		"a delegation over an address":     {http.MethodPost, "", `{"type":"NS","name":"a.example.com","content":"ns1.example.net"}`, 81053, false},
		"the same record":                  {http.MethodPost, "", `{"type":"A","name":"A.example.com","content":"203.0.113.1","ttl":60}`, 81058, false},
		"the same text":                    {http.MethodPost, "", `{"type":"TXT","name":"example.com","content":"\"\\097\""}`, 81058, false},
		"an address of the wrong kind":     {http.MethodPost, "", `{"type":"A","name":"x.example.com","content":"2001:db8::1"}`, 9005, false},
		"an address for mail":              {http.MethodPost, "", `{"type":"MX","name":"x.example.com","content":"203.0.113.1","priority":1}`, 9009, true},
		"a TTL of 59":                      {http.MethodPost, "", `{"type":"A","name":"x.example.com","content":"203.0.113.1","ttl":59}`, 9021, true},
		"a TTL above a day":                {http.MethodPost, "", `{"type":"A","name":"x.example.com","content":"203.0.113.1","ttl":86401}`, 9021, true},
		"the proxy for a private address":  {http.MethodPost, "", `{"type":"A","name":"x.example.com","content":"10.0.0.1","proxied":true}`, 9041, true},
		"the proxy for a text":             {http.MethodPost, "", `{"type":"TXT","name":"x.example.com","content":"a","proxied":true}`, 9041, true},
		"the proxy for a refused target":   {http.MethodPost, "", `{"type":"CNAME","name":"x.example.com","content":"a.onmicrosoft.com","proxied":true}`, 9041, true},
		"a comment of 101 characters":      {http.MethodPost, "", `{"type":"A","name":"x.example.com","content":"203.0.113.1","comment":"` + strings.Repeat("a", 101) + `"}`, 9313, false},
		"a tag on the Free plan":           {http.MethodPost, "", `{"type":"A","name":"x.example.com","content":"203.0.113.1","tags":["a:1"]}`, 9300, true},
		"a change into the same record":    {http.MethodPatch, "/" + address, `{"name":"c.example.com"}`, 81054, false},
		"a change with a wrong TTL":        {http.MethodPatch, "/" + address, `{"ttl":2}`, 9021, true},
		"a change of a managed record":     {http.MethodPatch, "/" + managed, `{"ttl":60}`, 1046, false},
		"the deletion of a managed record": {http.MethodDelete, "/" + managed, ``, 1046, false},
	} {
		r := fkReq(t, s, tc.method, base+tc.path, Token, tc.body)
		if e := fkDecode(t, r); r.Status != http.StatusBadRequest || fkCode(t, r) != tc.code || (len(e.Errors[0].Chain) > 0) != tc.chained ||
			(tc.chained && e.Errors[0].Code != 1004) {
			t.Errorf("%s: %d %s, want 400 with code %d (in a chain: %t)", name, r.Status, r.Body, tc.code, tc.chained)
		}
	}
	for name, body := range map[string]string{
		"no name":                    `{"type":"A","content":"203.0.113.1"}`,
		"no value":                   `{"type":"A","name":"x.example.com"}`,
		"an unknown kind":            `{"type":"SPF","name":"x.example.com","content":"a"}`,
		"a member Cloudflare lacks":  `{"type":"A","name":"x.example.com","content":"203.0.113.1","ttk":60}`,
		"mail without a priority":    `{"type":"MX","name":"x.example.com","content":"mx.example.com"}`,
		"a service without its data": `{"type":"SRV","name":"_a._b.example.com","content":"1 2 a"}`,
		"data without a part":        `{"type":"CAA","name":"x.example.com","data":{"flags":0,"tag":"issue"}}`,
		"quotes that do not match":   `{"type":"TXT","name":"x.example.com","content":"\"these\" ones\""}`,
		"an escape above a byte":     `{"type":"TXT","name":"x.example.com","content":"\"\\256\""}`,
		"a CNAME to itself":          `{"type":"CNAME","name":"x.example.com","content":"x.example.com"}`,
	} {
		if r := fkReq(t, s, http.MethodPost, base, Token, body); r.Status != http.StatusBadRequest {
			t.Errorf("%s: %d %s, want 400", name, r.Status, r.Body)
		}
	}
	if r := fkReq(t, s, http.MethodPatch, base+"/"+address, Token, `{"type":"AAAA","content":"2001:db8::1"}`); r.Status != http.StatusBadRequest {
		t.Errorf("a change of the type: %d %s, want 400", r.Status, r.Body)
	}
	if after := s.Records(zone); !reflect.DeepEqual(after, before) {
		t.Errorf("refused requests changed the zone:\n%+v\nwas\n%+v", after, before)
	}

	for name, body := range map[string]string{
		"a DS record beside the NS": `{"type":"DS","name":"sub.example.com","data":{"key_tag":1,"algorithm":13,"digest_type":2,"digest":"ab"}}`,
		"a second NS":               `{"type":"NS","name":"sub.example.com","content":"ns2.example.net"}`,
		"another MX priority":       `{"type":"MX","name":"example.com","content":"mx.example.com","priority":20}`,
		"an address at the domain":  `{"type":"A","name":"example.com","content":"203.0.113.1"}`,
	} {
		if r := fkReq(t, s, http.MethodPost, base, Token, body); r.Status != http.StatusOK {
			t.Errorf("%s: %d %s, want it made", name, r.Status, r.Body)
		}
	}
	s.EditZone(zone, func(z *Zone) { z.Quota = len(s.records[zone]) })
	if r := fkReq(t, s, http.MethodPost, base, Token, `{"type":"A","name":"x.example.com","content":"203.0.113.1"}`); fkCode(t, r) != 81045 {
		t.Errorf("above the quota: %d %s, want code 81045", r.Status, r.Body)
	}
}

func TestFkUsageDNSSECAndExport(t *testing.T) {
	s, zone, base := fkZone(t)
	s.AddRecord(zone, Record{Type: "A", Name: "www.example.com", Content: "203.0.113.1", Comment: "mine"})
	s.AddRecord(zone, Record{Type: "MX", Name: "example.com", Content: "mx.example.com", Priority: 10, TTL: 300})
	usage := func() map[string]any { return fkSend(t, s, http.MethodGet, base+"/usage", "") }
	if u := usage(); u["record_usage"] != 2.0 || u["record_quota"] != nil {
		t.Errorf("usage %v, want 2 of null", u)
	}
	s.EditZone(zone, func(z *Zone) { z.Quota, z.DNSSEC = 200, "pending-disabled" })
	if u := usage(); u["record_quota"] != 200.0 {
		t.Errorf("usage %v, want a quota of 200", u)
	}
	if d := fkSend(t, s, http.MethodGet, "/zones/"+zone+"/dnssec", ""); d["status"] != "pending-disabled" {
		t.Errorf("DNSSEC %v", d)
	}
	stored := fkReq(t, s, http.MethodGet, base+"/export?include_generated_records=false", Token, "")
	for _, line := range []string{"www.example.com.\t1\tIN\tA\t203.0.113.1 ; mine\n", "example.com.\t300\tIN\tMX\t10 mx.example.com.\n"} {
		if stored.Status != http.StatusOK || !strings.Contains(stored.Body, line) {
			t.Errorf("export %d\n%s\nlacks %q", stored.Status, stored.Body, line)
		}
	}
	if strings.Contains(stored.Body, "SOA") {
		t.Errorf("the export of stored records holds an SOA record:\n%s", stored.Body)
	}
	if all := fkReq(t, s, http.MethodGet, base+"/export", Token, ""); !strings.Contains(all.Body, "SOA") || !strings.Contains(all.Body, "\tNS\t") {
		t.Errorf("the whole export lacks the generated records:\n%s", all.Body)
	}
}

// TestFkZonePermissions: a token can be limited to single zones, reads need
// less than writes, and the permission is asked before the record.
func TestFkZonePermissions(t *testing.T) {
	s, zone, base := fkZone(t)
	other := s.AddZone("example.org")
	s.SetZonePermissions(zone, PermZoneRead, PermDNSRead)
	s.SetZonePermissions(other)
	if got := fkIDs(t, fkList(t, fkDecode(t, fkReq(t, s, http.MethodGet, "/zones", Token, "")))); !reflect.DeepEqual(got, []string{zone}) {
		t.Errorf("zones %v, want only the one the token may read", got)
	}
	if r := fkReq(t, s, http.MethodGet, "/zones/"+other, Token, ""); r.Status != http.StatusForbidden || fkCode(t, r) != 9109 {
		t.Errorf("a zone the token does not cover: %d %s, want 403 with code 9109", r.Status, r.Body)
	}
	const gone = "/00000000000000000000000000000000"
	for path, want := range map[string]int{base: 200, base + "/usage": 200, "/zones/" + zone + "/dnssec": 200, base + "/export": 200,
		"/zones/" + other + "/dns_records": 403} {
		if r := fkReq(t, s, http.MethodGet, path, Token, ""); r.Status != want {
			t.Errorf("GET %s with DNS Read: %d, want %d", path, r.Status, want)
		}
	}
	for _, method := range []string{http.MethodPost, http.MethodPatch, http.MethodDelete} {
		path := base + gone
		if method == http.MethodPost {
			path = base
		}
		if r := fkReq(t, s, method, path, Token, `{"type":"A","name":"a.example.com","content":"203.0.113.1"}`); r.Status != http.StatusForbidden || fkCode(t, r) != 10000 {
			t.Errorf("%s with DNS Read: %d %s, want 403 with code 10000", method, r.Status, r.Body)
		}
	}
	s.SetZonePermissions(zone, PermDNSWrite)
	if r := fkReq(t, s, http.MethodDelete, base+gone, Token, ""); r.Status != http.StatusNotFound || fkCode(t, r) != 81044 {
		t.Errorf("DELETE of no record with DNS Write: %d %s, want 404 with code 81044", r.Status, r.Body)
	}
}

func TestFkThrottled(t *testing.T) {
	s, zone, base := fkZone(t)
	s.Throttle(true)
	for _, r := range []fkResult{
		fkReq(t, s, http.MethodGet, base, Token, ""),
		fkReq(t, s, http.MethodPost, base, Token, `{"type":"A","name":"a.example.com","content":"203.0.113.1"}`),
		fkReq(t, s, http.MethodGet, fkAccount("/cfd_tunnel"), Token, ""),
	} {
		if r.Status != http.StatusOK || fkCode(t, r) != 971 {
			t.Errorf("throttled: %d %s, want 200 with code 971", r.Status, r.Body)
		}
	}
	s.Throttle(false)
	if got := s.Records(zone); len(got) != 0 {
		t.Errorf("a throttled write made %+v", got)
	}
	if r := fkReq(t, s, http.MethodGet, base, Token, ""); fkCode(t, r) != 0 {
		t.Errorf("no longer throttled: %d %s", r.Status, r.Body)
	}
}

// fkFailures is a test that only notes its failures.
type fkFailures struct {
	testing.TB
	list []string
}

func (f *fkFailures) Errorf(format string, args ...any) {
	f.list = append(f.list, fmt.Sprintf(format, args...))
}

// TestFkVersion: every answer names the release that served it, and a request
// to a zone without the module's version fails the test it came from.
func TestFkVersion(t *testing.T) {
	failures := &fkFailures{TB: t}
	s := New(failures)
	ask := func(path, version string) string {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, s.URL()+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+Token)
		if version != "" {
			req.Header.Set("api-version", version)
		}
		res, err := s.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		return res.Header.Get("api-version")
	}
	if got := ask("/zones", APIVersion); got != APIVersion || len(failures.list) != 0 {
		t.Errorf("served by %q with the failures %q, want %s and none", got, failures.list, APIVersion)
	}
	if got := ask(fkAccount("/cfd_tunnel"), ""); got == "" || got == APIVersion || len(failures.list) != 0 {
		t.Errorf("a tunnel call without a version is served by %q with the failures %q, want the oldest release and none", got, failures.list)
	}
	for i, path := range []string{"/zones", "/client/v4/zones/x/dns_records"} {
		for j, version := range []string{"", "2025-01-01.epoch"} {
			if got := ask(path, version); got == APIVersion || len(failures.list) != 2*i+j+1 {
				t.Errorf("GET %s with version %q is served by %q with %d failures, want the oldest release and one more", path, version, got, len(failures.list))
			}
		}
	}
}
