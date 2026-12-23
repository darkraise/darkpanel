package cloudflare

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/controller/cloud"
	"github.com/darkraise/darkpanel/internal/controller/cloud/cloudfake"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/cloudflare/fake"
	"github.com/darkraise/darkpanel/internal/modules/cloudflare/records"
)

// dnFixture is the fake with the zone example.com and an api over it.
func dnFixture(t *testing.T) (*fake.Server, *api, Zone) {
	t.Helper()
	srv := fake.New(t)
	a, err := cfWith(srv).newAPI(fake.AccountID, []byte(fake.Token), apClock)
	if err != nil {
		t.Fatal(err)
	}
	return srv, a, Zone{ID: srv.AddZone("example.com"), Name: "example.com"}
}

func dnAddress(name, address string) records.Record {
	return records.Record{Type: "A", Name: name, Content: address, TTL: 300}
}

// TestDNSVersionHeader: every request to a zone names the API release the
// module was written against, and no other request does.
func TestDNSVersionHeader(t *testing.T) {
	ctx := context.Background()
	srv, a, z := dnFixture(t)
	made, err := a.CreateRecord(ctx, z, dnAddress("www.example.com", "203.0.113.10"))
	if err != nil {
		t.Fatal(err)
	}
	changed := made
	changed.TTL = 60
	old, err := a.CreateDNSRecord(ctx, z.ID, DNSRecord{Type: "CNAME", Name: "app.example.com", Content: "t1.cfargotunnel.com"})
	if err != nil {
		t.Fatal(err)
	}
	for name, call := range map[string]func() error{
		"zones":          func() error { _, err := a.Zones(ctx); return err },
		"zone":           func() error { _, err := a.Zone(ctx, z.ID); return err },
		"zone by name":   func() error { _, err := a.Zone(ctx, z.Name); return err },
		"records":        func() error { _, _, err := a.Records(ctx, z); return err },
		"records named":  func() error { _, err := a.RecordsNamed(ctx, z, "www.example.com", "A"); return err },
		"record":         func() error { _, err := a.Record(ctx, z, made.ID); return err },
		"patch":          func() error { _, err := a.PatchRecord(ctx, z, made, changed); return err },
		"usage":          func() error { _, _, err := a.Usage(ctx, z); return err },
		"DNSSEC":         func() error { _, err := a.DNSSEC(ctx, z); return err },
		"export":         func() error { _, err := a.Export(ctx, z); return err },
		"tunnel records": func() error { _, err := a.DNSRecords(ctx, z.ID, "", ""); return err },
		"tunnel record":  func() error { _, err := a.DNSRecord(ctx, z.ID, old.ID); return err },
		"tunnels":        func() error { _, err := a.Tunnels(ctx, ""); return err },
		"verify":         func() error { return a.VerifyToken(ctx) },
	} {
		if err := call(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := a.DeleteRecord(ctx, z, made); err != nil {
		t.Error(err)
	}
	if err := a.DeleteDNSRecord(ctx, z.ID, old.ID); err != nil {
		t.Error(err)
	}
	reqs := srv.Cloud().Requests()
	if len(reqs) < 18 {
		t.Fatalf("%d requests, want one for each call", len(reqs))
	}
	for _, r := range reqs {
		want := ""
		if strings.HasPrefix(r.Path, "/zones") {
			want = "2026-12-01.epoch"
		}
		if got := strings.Join(r.Header.Values("api-version"), ","); got != want {
			t.Errorf("%s %s: api-version %q, want %q", r.Method, r.Path, got, want)
		}
	}
}

// TestDNSBareDeleteAnswer: Cloudflare documents the answer to a deletion as
// the id alone. That counts as done, for the records of tunnel host names
// too, and nothing less does.
func TestDNSBareDeleteAnswer(t *testing.T) {
	ctx := context.Background()
	srv, a, z := dnFixture(t)
	srv.BareDeletes(true)
	made, err := a.CreateRecord(ctx, z, dnAddress("www.example.com", "203.0.113.10"))
	if err != nil {
		t.Fatal(err)
	}
	if err := a.DeleteRecord(ctx, z, made); err != nil || len(srv.Records(z.ID)) != 0 {
		t.Errorf("a record: %v, the fake holds %d", err, len(srv.Records(z.ID)))
	}

	w := hrNew(t)
	w.srv.BareDeletes(true)
	if _, err := w.def.Handler.Apply(ctx, w.h.env("01J00000000000000000000002"), hrIn); err != nil || len(w.records(t)) != 0 {
		t.Errorf("a tunnel host name: %v, the fake holds %d records", err, len(w.records(t)))
	}

	for name, body := range map[string]string{
		"no id":               `{"result":{}}`,
		"no result":           `{}`,
		"a failure beside it": `{"success":false,"errors":[{"code":1234,"message":"x"}],"result":{"id":"r1"}}`,
	} {
		raw, a := apRaw(t)
		raw.Fail(http.MethodDelete, "/zones/z1/dns_records/r1", cloudfake.Fault{Status: 200, Body: body})
		if err := a.DeleteRecord(ctx, Zone{ID: "z1", Name: "example.com"}, records.Record{ID: "r1"}); err == nil {
			t.Errorf("%s: %s counts as done", name, body)
		}
	}
	raw, a := apRaw(t)
	raw.Fail(http.MethodPost, "/accounts/"+apAccount+"/cfd_tunnel", cloudfake.Fault{Status: 200, Body: `{"result":{"id":"t1"}}`})
	_, err = a.CreateTunnel(ctx, "n")
	_ = apWantCode(t, err, errcode.CloudUncertainOutcome)
}

// dnRequest is one of the module's requests about the domain example.com.
type dnRequest struct {
	method, path string
	send         func(context.Context, *api) error
}

func (r dnRequest) String() string { return r.method + " " + r.path }

// The requests whose refusals the tests read. The change gives a record a new
// name.
var (
	dnZone = Zone{ID: "z1", Name: "example.com"}
	dnWas  = records.Record{ID: "r1", Type: "A", Name: "old.example.com", Content: "203.0.113.10", TTL: 300}
	dnIs   = records.Record{ID: "r1", Type: "A", Name: "www.example.com", Content: "203.0.113.10", TTL: 300}
	dnFind = dnRequest{http.MethodGet, "/zones", func(ctx context.Context, a *api) error { _, err := a.Zone(ctx, "example.com"); return err }}
	dnList = dnRequest{http.MethodGet, "/zones/z1/dns_records", func(ctx context.Context, a *api) error { _, _, err := a.Records(ctx, dnZone); return err }}
	dnRead = dnRequest{http.MethodGet, "/zones/z1/dns_records/r1", func(ctx context.Context, a *api) error { _, err := a.Record(ctx, dnZone, "r1"); return err }}
	dnMake = dnRequest{http.MethodPost, "/zones/z1/dns_records", func(ctx context.Context, a *api) error { _, err := a.CreateRecord(ctx, dnZone, dnIs); return err }}
	dnEdit = dnRequest{http.MethodPatch, "/zones/z1/dns_records/r1", func(ctx context.Context, a *api) error {
		_, err := a.PatchRecord(ctx, dnZone, dnWas, dnIs)
		return err
	}}
	dnErase = dnRequest{http.MethodDelete, "/zones/z1/dns_records/r1", func(ctx context.Context, a *api) error { return a.DeleteRecord(ctx, dnZone, dnIs) }}
)

const dnTheirs = "Cloudflare's own words"

// dnFailure is Cloudflare's answer with an error; code 0 leaves it out.
func dnFailure(status, code int, message string) cloudfake.Fault {
	errs := ""
	if code != 0 {
		errs = fmt.Sprintf(`{"code":%d,"message":%q}`, code, message)
	}
	return cloudfake.Fault{Status: status, Body: `{"success":false,"errors":[` + errs + `],"messages":[],"result":null}`}
}

// TestDNSErrorTexts: what Cloudflare refuses is said in Darkpanel's words. A
// refusal of a write is definite whatever its status is, and nothing of
// Cloudflare's own text is in the error.
func TestDNSErrorTexts(t *testing.T) {
	const (
		rejected   = "Cloudflare rejected the stored token; connect the account again"
		permission = "the stored token may not do this for example.com; it needs DNS: Edit"
		zoneRead   = "the stored token may not do this for example.com; it needs Zone Read"
		recordGone = "there is no such record any more"
		domainGone = "Cloudflare has no such domain any more"
		tooOften   = "Cloudflare was asked too often; try again in 5 minutes"
	)
	writes, onRecords := []dnRequest{dnMake, dnEdit}, []dnRequest{dnList, dnRead, dnMake, dnEdit, dnErase}
	every := append([]dnRequest{dnFind}, onRecords...)
	anyStatus := []int{400, 200, 500}
	for _, tc := range []struct {
		requests        []dnRequest
		statuses, codes []int
		message         string // dnTheirs when it is empty
		want            errcode.Code
		field, text     string // %d in text stands for the code
	}{
		{writes, anyStatus, []int{81053, 81054, 81056}, "", errcode.CloudConflict, "", "another record on www.example.com excludes this one; it came after the plan"},
		{writes, anyStatus, []int{81057, 81058}, "", errcode.CloudConflict, "", "the same record exists already"},
		{[]dnRequest{dnRead, dnEdit, dnErase}, append([]int{404}, anyStatus...), []int{81044}, "", errcode.NotFound, "", recordGone},
		{writes[:1], anyStatus, []int{81045}, "", errcode.CloudflareRecordQuota, "", "example.com holds as many records as its Cloudflare plan allows"},
		{[]dnRequest{dnMake, dnEdit, dnErase}, anyStatus, []int{1043, 1046, 1053}, "", errcode.CloudflareRecordLocked, "", "Cloudflare manages this record and refuses the change"},
		{writes, anyStatus, []int{9005, 9009}, "", errcode.InvalidInput, "/content", "Cloudflare refused the value"},
		{writes, anyStatus, []int{9021}, "", errcode.InvalidInput, "/ttl", "Cloudflare refused this TTL"},
		{writes, anyStatus, []int{9041}, "", errcode.InvalidInput, "/proxied", "Cloudflare refused to proxy this record"},
		{writes, anyStatus, []int{9313}, "", errcode.InvalidInput, "/comment", "Cloudflare refused this comment as too long for the plan"},
		{writes, anyStatus, []int{9300}, "", errcode.InvalidInput, "", "the record had tags, which the present Cloudflare plan does not allow"},
		{every, append([]int{429}, anyStatus...), []int{971}, "", errcode.CloudRateLimited, "", tooOften},
		{every, []int{429}, []int{0, 1234}, "", errcode.CloudRateLimited, "", tooOften},

		{every, []int{401}, []int{0, 1000, 10000}, "", errcode.CloudAuthFailed, "", rejected},
		{every, []int{400, 403}, []int{9106}, "", errcode.CloudAuthFailed, "", rejected},
		{every, []int{403}, []int{9109}, "Invalid access token", errcode.CloudAuthFailed, "", rejected},
		{onRecords, []int{403}, []int{0, 9109, 10000}, "", errcode.CloudPermissionMissing, "", permission},
		{every[:1], []int{403}, []int{0, 9109, 10000}, "", errcode.CloudPermissionMissing, "", zoneRead},
		{every, []int{400, 403}, []int{1001, 9109}, "Invalid zone identifier", errcode.NotFound, "", domainGone},

		// A request that names a record misses the record, any other one the domain.
		{[]dnRequest{dnRead, dnEdit, dnErase}, []int{404}, []int{0, 7003}, "", errcode.NotFound, "", recordGone},
		{[]dnRequest{dnFind, dnList, dnMake}, []int{404}, []int{0, 7003}, "", errcode.NotFound, "", domainGone},

		{every, []int{400, 401, 403, 409}, []int{1234, 10001}, "", errcode.InvalidInput, "", "Cloudflare refused the request (code %d)"},
		{every, []int{400, 403}, []int{1000, 1001}, "", errcode.InvalidInput, "", "Cloudflare refused the request (code %d)"},
		{every, []int{400, 405}, []int{0}, "", errcode.InvalidInput, "", "Cloudflare refused the request"},
	} {
		for _, r := range tc.requests {
			for _, status := range tc.statuses {
				for _, code := range tc.codes {
					message, text := cmp.Or(tc.message, dnTheirs), strings.ReplaceAll(tc.text, "%d", strconv.Itoa(code))
					t.Run(fmt.Sprintf("%s %d with %d %s", r, status, code, tc.message), func(t *testing.T) {
						srv, a := apRaw(t)
						f := dnFailure(status, code, message)
						f.Times = 4
						srv.Fail(r.method, r.path, f)
						err := r.send(t.Context(), a)
						e := apWantCode(t, err, tc.want)
						if e.Detail != text {
							t.Errorf("text %q, want %q", e.Detail, text)
						}
						var fields []errcode.FieldError
						if tc.field != "" {
							fields = []errcode.FieldError{{Path: tc.field, Message: text}}
						}
						if !reflect.DeepEqual(e.Fields, fields) {
							t.Errorf("fields %v, want %v", e.Fields, fields)
						}
						if definite := r.method != http.MethodGet; core.IsDefinite(err) != definite {
							t.Errorf("definite = %t, want %t", core.IsDefinite(err), definite)
						}
						if strings.Contains(err.Error(), message) {
							t.Errorf("the error carries Cloudflare's text: %v", err)
						}
						if status != 200 && cloud.Status(err) != status {
							t.Errorf("cloud.Status = %d, want %d", cloud.Status(err), status)
						}
					})
				}
			}
		}
	}

	t.Run("in the chain of 1004", func(t *testing.T) {
		srv, a := apRaw(t)
		srv.Fail(dnMake.method, dnMake.path, cloudfake.Fault{Status: 400, Body: `{"success":false,"errors":[{"code":1004,"message":"` + dnTheirs +
			`","error_chain":[{"code":9041,"message":"` + dnTheirs + `"}]}]}`})
		if e := apWantCode(t, dnMake.send(t.Context(), a), errcode.InvalidInput); e.Detail != "Cloudflare refused to proxy this record" || e.Fields[0].Path != "/proxied" {
			t.Errorf("error %+v", e)
		}
	})
	t.Run("a deadline", func(t *testing.T) {
		srv, a := apRaw(t)
		srv.Hold(dnList.method, dnList.path)
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		if e := apWantCode(t, dnList.send(ctx, a), errcode.CloudUnavailable); e.Detail != "Cloudflare did not answer in time" {
			t.Errorf("error %+v", e)
		}
	})
}

// TestDNSFailuresThatTellNothing: no answer, one with an error nobody knows
// and one with Cloudflare's code for an internal error leave open whether a
// write was carried out, and a read says no more than that. The codes for the
// token and the domain say nothing when the status is that of an outage.
func TestDNSFailuresThatTellNothing(t *testing.T) {
	const inTime, outage = "Cloudflare did not answer in time", "Internal Server Error"
	type failure struct {
		text  string // that of a read or a deletion
		fault cloudfake.Fault
	}
	failures := map[string]failure{
		"no answer":                      {inTime, cloudfake.Fault{LoseResponse: true}},
		"503 without a code":             {inTime, dnFailure(503, 0, "")},
		"500 with 1001 about the domain": {"cloudflare answered 500 (1001 invalid zone)", dnFailure(500, 1001, "Invalid zone identifier")},
	}
	for _, code := range []int{1000, 1001, 1234, 9106, 9109, 10000, 10001} {
		failures[fmt.Sprintf("200 with %d", code)] = failure{fmt.Sprintf("cloudflare reported a failure (%d)", code), dnFailure(200, code, outage)}
		failures[fmt.Sprintf("500 with %d", code)] = failure{fmt.Sprintf("cloudflare answered 500 (%d)", code), dnFailure(500, code, outage)}
	}
	for name, f := range failures {
		f.fault.Times = 4
		for _, r := range []dnRequest{dnFind, dnList, dnRead, dnMake, dnEdit, dnErase} {
			t.Run(r.String()+" "+name, func(t *testing.T) {
				srv, a := apRaw(t)
				srv.Fail(r.method, r.path, f.fault)
				err := r.send(t.Context(), a)
				if r.method == http.MethodPost || r.method == http.MethodPatch {
					if e := apWantCode(t, err, errcode.CloudUncertainOutcome); !strings.Contains(e.Detail, "may") {
						t.Errorf("%q does not say that the write may have been carried out", e.Detail)
					}
				} else if e := apWantCode(t, err, errcode.CloudUnavailable); e.Detail != f.text {
					t.Errorf("text %q, want %q", e.Detail, f.text)
				}
				if core.IsDefinite(err) || strings.Contains(err.Error(), outage) {
					t.Errorf("%v, want it neither definite nor in Cloudflare's words", err)
				}
			})
		}
	}
}

// TestDNSDeletionSentBefore: the client sends a deletion again by itself, so
// a refusal settles it only when no attempt before may have been carried out.
func TestDNSDeletionSentBefore(t *testing.T) {
	lost, down := cloudfake.Fault{LoseResponse: true}, dnFailure(500, 1000, dnTheirs)
	limited, busy := dnFailure(200, 971, dnTheirs), dnFailure(429, 0, "")
	refused := dnFailure(500, 971, dnTheirs)
	for name, tc := range map[string]struct {
		faults   []cloudfake.Fault
		want     errcode.Code
		definite bool
	}{
		"refused at once":                   {[]cloudfake.Fault{limited}, errcode.CloudRateLimited, true},
		"refused each time":                 {[]cloudfake.Fault{busy, refused, limited}, errcode.CloudRateLimited, true},
		"lost and then refused":             {[]cloudfake.Fault{lost, limited}, errcode.CloudRateLimited, false},
		"an outage and then refused":        {[]cloudfake.Fault{down, limited}, errcode.CloudRateLimited, false},
		"lost, and refused with a 4xx":      {[]cloudfake.Fault{busy, lost, dnFailure(403, 10000, dnTheirs)}, errcode.CloudPermissionMissing, false},
		"lost, and then there is no record": {[]cloudfake.Fault{lost, dnFailure(404, 81044, dnTheirs)}, errcode.NotFound, false},
	} {
		t.Run(name, func(t *testing.T) {
			srv, a := apRaw(t)
			for _, f := range tc.faults {
				srv.Fail(dnErase.method, dnErase.path, f)
			}
			err := dnErase.send(t.Context(), a)
			if _ = apWantCode(t, err, tc.want); core.IsDefinite(err) != tc.definite {
				t.Errorf("%v: definite = %t, want %t", err, core.IsDefinite(err), tc.definite)
			}
			if n := len(srv.Requests()); n != len(tc.faults) {
				t.Errorf("%d requests, want %d", n, len(tc.faults))
			}
		})
	}
}

func TestDNSZone(t *testing.T) {
	ctx := context.Background()
	srv, a, z := dnFixture(t)
	foreign := srv.AddZone("example.org")
	srv.EditZone(foreign, func(z *fake.Zone) { z.AccountID = "ffffffffffffffffffffffffffffffff" })
	want := Zone{ID: z.ID, Name: "example.com", Status: "active", Type: "full", NameServers: []string{"ada.ns.cloudflare.com", "bob.ns.cloudflare.com"}}
	for _, ask := range []string{z.ID, strings.ToUpper(z.ID), "example.com", "Example.COM."} {
		if got, err := a.Zone(ctx, ask); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("Zone(%q) = %+v, %v; want %+v", ask, got, err, want)
		}
	}
	for _, ask := range []string{foreign, "example.org", "www.example.com", "example.net", "contains:example"} {
		_, err := a.Zone(ctx, ask)
		if e := apWantCode(t, err, errcode.NotFound); e.Detail != "the connected Cloudflare account has no domain "+ask {
			t.Errorf("Zone(%q): %q", ask, e.Detail)
		}
	}
	const unknown = "00000000000000000000000000000000"
	_, err := a.Zone(ctx, unknown)
	if e := apWantCode(t, err, errcode.NotFound); e.Detail != "Cloudflare has no such domain any more" {
		t.Errorf("Zone(%q): %q", unknown, e.Detail)
	}
	srv.SetZonePermissions(z.ID, fake.PermDNSWrite)
	_, err = a.Zone(ctx, z.ID)
	if e := apWantCode(t, err, errcode.CloudPermissionMissing); e.Detail != "the stored token may not do this for "+z.ID+"; it needs Zone Read" {
		t.Errorf("a zone the token may not read: %q", e.Detail)
	}

	// Cloudflare reads "contains:" and the like before a name as an operator.
	raw, b := apRaw(t)
	raw.Handle(http.MethodGet, "/zones", apOK([]any{map[string]any{"id": "z1", "name": "example.com", "account": map[string]any{"id": apAccount}}}))
	if got, err := b.Zone(ctx, "example.com"); err != nil || got.ID != "z1" {
		t.Errorf("Zone(example.com) = %+v, %v", got, err)
	}
	_, err = b.Zone(ctx, "contains:example")
	_ = apWantCode(t, err, errcode.NotFound)
}

// TestDNSInternationalZone: the API can name an international domain in Unicode, while its records are in Punycode. Here
// the domain has the name that its records have, and it is found by both.
func TestDNSInternationalZone(t *testing.T) {
	ctx := context.Background()
	const name = "xn--bcher-kva.example"
	for _, answered := range []string{"bücher.example", name} {
		srv, a, _ := dnFixture(t)
		for i := range 50 {
			srv.AddZone(fmt.Sprintf("z%02d.example", i))
		}
		id := srv.AddZone(name)
		srv.EditZone(id, func(z *fake.Zone) { z.Unicode = answered })
		for _, ask := range []string{id, name, "XN--Bcher-KVA.Example.", "bücher.example", "Bücher.example."} {
			if z, err := a.Zone(ctx, ask); err != nil || z.ID != id || z.Name != name {
				t.Errorf("answered as %s: Zone(%q) = %+v, %v; want %s", answered, ask, z, err, name)
			}
		}
		_, err := a.Zone(ctx, "möbel.example")
		if e := apWantCode(t, err, errcode.NotFound); e.Detail != "the connected Cloudflare account has no domain möbel.example" {
			t.Errorf("another international name: %q", e.Detail)
		}
		zones, err := a.Zones(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if z, ok := zoneFor(zones, "app."+name); !ok || z.ID != id {
			t.Errorf("answered as %s: app.%s belongs to %+v", answered, name, z)
		}
	}
}

// TestDNSRecordsInOneRequest: the whole zone is one request of up to 5,000
// records, and a larger zone says how many it holds.
func TestDNSRecordsInOneRequest(t *testing.T) {
	ctx := context.Background()
	srv, a, z := dnFixture(t)
	for i := range 5001 {
		srv.AddRecord(z.ID, fake.Record{Type: "A", Name: fmt.Sprintf("h%04d.example.com", 5000-i), Content: "203.0.113.10"})
	}
	list, total, err := a.Records(ctx, z)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 5000 || total != 5001 || list[0].Name != "h0000.example.com" || list[4999].Name != "h4999.example.com" {
		t.Errorf("%d of %d records, from %s to %s; want the first 5,000 of 5,001 by name", len(list), total, list[0].Name, list[len(list)-1].Name)
	}
	if n := len(srv.Cloud().Requests()); n != 1 {
		t.Errorf("%d requests, want 1", n)
	}
	some, err := a.RecordsNamed(ctx, z, "h0007.example.com", "A")
	if err != nil || len(some) != 1 || some[0].Name != "h0007.example.com" {
		t.Errorf("by name and kind: %+v, %v", some, err)
	}
	if none, err := a.RecordsNamed(ctx, z, "h0007.example.com", "AAAA"); err != nil || len(none) != 0 {
		t.Errorf("of another kind: %+v, %v", none, err)
	}
}

// TestDNSWrites: a write answers the record as Cloudflare stored it, and a
// change sends only what differs.
func TestDNSWrites(t *testing.T) {
	ctx := context.Background()
	srv, a, z := dnFixture(t)
	want := dnAddress("www.example.com", "203.0.113.10")
	want.Comment = "mine"
	made, err := a.CreateRecord(ctx, z, want)
	if err != nil || made.ID == "" || !made.Same(want) || len(made.Raw) == 0 {
		t.Fatalf("created %+v, %v; want %s", made, err, want.State())
	}
	to := made
	to.Proxied = true
	changed, err := a.PatchRecord(ctx, z, made, to)
	if err != nil || changed.ID != made.ID || !changed.Same(to) || changed.TTL != 1 || !changed.ModifiedOn.After(made.ModifiedOn) {
		t.Fatalf("changed to %+v, %v; want %s", changed, err, to.State())
	}
	reqs := srv.Cloud().Requests()
	if last := reqs[len(reqs)-1]; last.Method != http.MethodPatch || string(last.Body) != `{"proxied":true,"ttl":1}` {
		t.Errorf("%s with %s, want a PATCH of the proxy and the TTL alone", last.Method, last.Body)
	}
	if same, err := a.PatchRecord(ctx, z, changed, changed); err != nil || !same.Same(changed) || len(srv.Cloud().Requests()) != len(reqs) {
		t.Errorf("no difference: %+v, %v after %d requests, want none sent", same, err, len(srv.Cloud().Requests()))
	}
	if read, err := a.Record(ctx, z, made.ID); err != nil || !read.Same(changed) {
		t.Errorf("read %+v, %v; want %s", read, err, changed.State())
	}
	if err := a.DeleteRecord(ctx, z, changed); err != nil || len(srv.Records(z.ID)) != 0 {
		t.Errorf("deleted with %v, the fake holds %d records", err, len(srv.Records(z.ID)))
	}
	_, err = a.Record(ctx, z, made.ID)
	_ = apWantCode(t, err, errcode.NotFound)
	if err := a.DeleteRecord(ctx, z, changed); !hostnameAbsent(err) {
		t.Errorf("deleted again: %v, want not_found", err)
	}
	if again, err := a.CreateRecord(ctx, z, changed); err != nil || !again.Same(changed) || again.ID == changed.ID {
		t.Errorf("made again: %+v, %v; want the same record under a new id", again, err)
	}

	for name, body := range map[string]string{"no record": `{"success":true,"result":null}`, "no id": `{"success":true,"result":{"type":"A"}}`,
		"a record that cannot be read": `{"success":true,"result":{"type":"A","id":"r1","ttl":"x"}}`} {
		raw, a := apRaw(t)
		raw.Fail(http.MethodPost, "/zones/z1/dns_records", cloudfake.Fault{Status: 200, Body: body})
		_, err := a.CreateRecord(ctx, Zone{ID: "z1", Name: "example.com"}, want)
		if e := apWantCode(t, err, errcode.CloudUncertainOutcome); core.IsDefinite(err) {
			t.Errorf("%s: %v is definite, though the record may have been made", name, e)
		}
	}
	raw, b := apRaw(t)
	raw.Fail(http.MethodGet, "/zones/z1/dns_records", cloudfake.Fault{Status: 200, Body: `{"success":true,"result":[{"type":"A","ttl":"x"}]}`})
	_, _, err = b.Records(ctx, Zone{ID: "z1", Name: "example.com"})
	_ = apWantCode(t, err, errcode.CloudUnavailable)
}

// TestDNSEveryKindComesBack: a record of any kind that Cloudflare once
// answered can be made again, and be turned into another of its kind, though
// Darkpanel has a form for some of the kinds only.
func TestDNSEveryKindComesBack(t *testing.T) {
	ctx := context.Background()
	b, err := os.ReadFile("records/testdata/recorded.json")
	if err != nil {
		t.Fatal(err)
	}
	var list []struct{ Answer json.RawMessage }
	if err := json.Unmarshal(b, &list); err != nil {
		t.Fatal(err)
	}
	// The recording has no text without quotes, which Cloudflare keeps as it is.
	list = append(list, struct{ Answer json.RawMessage }{json.RawMessage(
		`{"type":"TXT","name":"old.dnscontroltest-cf.org","content":"v=spf1 -all","ttl":1}`)})
	srv, a, _ := dnFixture(t)
	z := Zone{ID: srv.AddZone("dnscontroltest-cf.org"), Name: "dnscontroltest-cf.org"}
	before := map[string]records.Record{}
	changes := 0
	for i, l := range list {
		want, err := records.Parse(l.Answer)
		if err != nil {
			t.Fatal(err)
		}
		made, err := a.CreateRecord(ctx, z, want)
		if err != nil || !made.Same(want) {
			t.Errorf("answer %d is made again as %s, %v; want %s", i+1, made.State(), err, want.State())
			continue
		}
		if to, ok := before[want.Type]; ok && !to.Same(made) {
			changes++
			changed, err := a.PatchRecord(ctx, z, made, to)
			if err != nil || !changed.Same(to) {
				t.Errorf("answer %d is changed into %s, %v; want %s", i+1, changed.State(), err, to.State())
			}
		}
		before[want.Type] = want
		if err := a.DeleteRecord(ctx, z, made); err != nil {
			t.Fatal(err)
		}
	}
	if len(before) != 16 || changes < 200 {
		t.Errorf("%d kinds and %d changes, want 16 and more than 200", len(before), changes)
	}
}

func TestDNSUsageDNSSECAndExport(t *testing.T) {
	ctx := context.Background()
	srv, a, z := dnFixture(t)
	srv.AddRecord(z.ID, fake.Record{Type: "A", Name: "www.example.com", Content: "203.0.113.10"})
	if used, quota, err := a.Usage(ctx, z); err != nil || used != 1 || quota != nil {
		t.Errorf("usage %d of %v, %v; want 1 of an account's quota", used, quota, err)
	}
	srv.EditZone(z.ID, func(z *fake.Zone) { z.Quota, z.DNSSEC = 200, "active" })
	if used, quota, err := a.Usage(ctx, z); err != nil || used != 1 || quota == nil || *quota != 200 {
		t.Errorf("usage %d of %v, %v; want 1 of 200", used, quota, err)
	}
	if state, err := a.DNSSEC(ctx, z); err != nil || state != "active" {
		t.Errorf("DNSSEC %q, %v", state, err)
	}
	text, err := a.Export(ctx, z)
	if err != nil || !strings.Contains(text, "www.example.com.\t1\tIN\tA\t203.0.113.10\n") || strings.Contains(text, "SOA") {
		t.Errorf("export %q, %v; want the stored records alone", text, err)
	}
	srv.Throttle(true)
	if text, err := a.Export(ctx, z); text != "" || errcode.From(err).Code != errcode.CloudRateLimited {
		t.Errorf("a refused export with status 200 gives %q, %v", text, err)
	}
	srv.Throttle(false)
	srv.SetZonePermissions(z.ID, fake.PermZoneRead)
	_, _, uerr := a.Usage(ctx, z)
	_, derr := a.DNSSEC(ctx, z)
	_, eerr := a.Export(ctx, z)
	for name, err := range map[string]error{"usage": uerr, "DNSSEC": derr, "export": eerr} {
		if e := apWantCode(t, err, errcode.CloudPermissionMissing); !strings.HasSuffix(e.Detail, "it needs DNS: Edit") {
			t.Errorf("%s without the permission: %q", name, e.Detail)
		}
	}
}
