package cloudflare

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/cloudflare/records"
)

func zonePath(zoneID string) string { return "/zones/" + url.PathEscape(zoneID) }

// isZoneID tells a zone's id from its name, which has a dot.
func isZoneID(s string) bool { return len(s) == 32 && strings.Trim(s, "0123456789abcdef") == "" }

// Zone reads the zone of the account with the id or the name idOrName. A zone
// of another account that the token can read is not found.
func (a *api) Zone(ctx context.Context, idOrName string) (Zone, error) {
	want := records.DomainName(idOrName)
	inAccount := url.Values{"account.id": {a.account}}
	var found []zoneJSON
	var err error
	switch {
	case isZoneID(want):
		found = make([]zoneJSON, 1)
		_, err = a.call(ctx, http.MethodGet, zonePath(want), nil, nil, &found[0])
	case strings.Contains("."+want, ".xn--"):
		// It is not known which form of an international name the filter takes.
		err = list(ctx, a, "/zones", inAccount, zonesPerPage, &found)
	default:
		inAccount.Set("name", want)
		_, err = a.call(ctx, http.MethodGet, "/zones", inAccount, nil, &found)
	}
	if err != nil {
		return Zone{}, dnsError(err, asked{zone: idOrName, permission: needsZoneRead})
	}
	for _, one := range found {
		if z := one.zone(); one.Account.ID == a.account && (z.ID == want || z.Name == want) {
			return z, nil
		}
	}
	return Zone{}, errcode.New(errcode.NotFound, "the connected Cloudflare account has no domain "+idOrName)
}

// Records reads the records of a zone by name, at most records.MaxRecords of
// them, all in one request; total is how many it holds.
func (a *api) Records(ctx context.Context, z Zone) (list []records.Record, total int, err error) {
	return a.listRecords(ctx, z, url.Values{"order": {"name"}})
}

// RecordsNamed reads the records of one name and kind.
func (a *api) RecordsNamed(ctx context.Context, z Zone, name, kind string) ([]records.Record, error) {
	list, _, err := a.listRecords(ctx, z, url.Values{"name": {name}, "type": {kind}})
	return list, err
}

func (a *api) listRecords(ctx context.Context, z Zone, query url.Values) (list []records.Record, total int, err error) {
	query.Set("per_page", strconv.Itoa(records.MaxRecords))
	var raw []json.RawMessage
	info, err := a.call(ctx, http.MethodGet, recordsPath(z.ID), query, nil, &raw)
	if err != nil {
		return nil, 0, dnsError(err, asked{zone: z.Name, permission: needsDNSEdit})
	}
	list = make([]records.Record, len(raw))
	for i := range raw {
		if list[i], err = readRecord(http.MethodGet, raw[i]); err != nil {
			return nil, 0, err
		}
	}
	total = len(list)
	if info != nil {
		total = max(total, info.TotalCount)
	}
	return list, total, nil
}

// Record reads one record.
func (a *api) Record(ctx context.Context, z Zone, id string) (records.Record, error) {
	return a.oneRecord(ctx, http.MethodGet, recordPath(z.ID, id), nil, asked{zone: z.Name, record: true, permission: needsDNSEdit})
}

// CreateRecord creates r and answers it as Cloudflare stored it.
func (a *api) CreateRecord(ctx context.Context, z Zone, r records.Record) (records.Record, error) {
	return a.oneRecord(ctx, http.MethodPost, recordsPath(z.ID), records.Create(r), asked{zone: z.Name, name: r.Name, permission: needsDNSEdit})
}

// PatchRecord sends what to has other than from, the record as it is now, and
// answers it as Cloudflare stored it. Two that do not differ send nothing.
func (a *api) PatchRecord(ctx context.Context, z Zone, from, to records.Record) (records.Record, error) {
	body := records.Patch(from, to)
	if body == nil {
		return from, nil
	}
	return a.oneRecord(ctx, http.MethodPatch, recordPath(z.ID, from.ID), body, asked{zone: z.Name, record: true, name: to.Name, permission: needsDNSEdit})
}

func (a *api) oneRecord(ctx context.Context, method, path string, body []byte, req asked) (records.Record, error) {
	var raw json.RawMessage
	if _, err := a.call(ctx, method, path, nil, body, &raw); err != nil {
		return records.Record{}, dnsError(err, req)
	}
	return readRecord(method, raw)
}

// readRecord reads a record that answers a request of method.
func readRecord(method string, raw json.RawMessage) (records.Record, error) {
	r, err := records.Parse(raw)
	if err != nil || r.ID == "" {
		return records.Record{}, answerError(method, err, "cloudflare answered a record that could not be read")
	}
	return r, nil
}

// DeleteRecord deletes r. One that is gone already is not found. An error that
// is not definite leaves open whether r is still there.
func (a *api) DeleteRecord(ctx context.Context, z Zone, r records.Record) error {
	if _, err := a.call(ctx, http.MethodDelete, recordPath(z.ID, r.ID), nil, nil, nil); err != nil {
		return dnsError(err, asked{zone: z.Name, record: true, permission: needsDNSEdit})
	}
	return nil
}

// Usage reads how many records a zone holds and how many it may hold; quota
// is nil where the quota of the account counts instead.
func (a *api) Usage(ctx context.Context, z Zone) (used int, quota *int, err error) {
	var u struct {
		Usage int  `json:"record_usage"`
		Quota *int `json:"record_quota"`
	}
	if _, err := a.call(ctx, http.MethodGet, recordsPath(z.ID)+"/usage", nil, nil, &u); err != nil {
		return 0, nil, dnsError(err, asked{zone: z.Name, permission: needsDNSEdit})
	}
	return u.Usage, u.Quota, nil
}

// DNSSEC reads the state of a zone's DNSSEC: active, pending,
// pending-disabled, disabled or error.
func (a *api) DNSSEC(ctx context.Context, z Zone) (string, error) {
	var d struct {
		Status string `json:"status"`
	}
	if _, err := a.call(ctx, http.MethodGet, zonePath(z.ID)+"/dnssec", nil, nil, &d); err != nil {
		return "", dnsError(err, asked{zone: z.Name, permission: needsDNSEdit})
	}
	return d.Status, nil
}

// Export reads a zone as BIND text, without the SOA and NS records that
// Cloudflare makes for it.
func (a *api) Export(ctx context.Context, z Zone) (string, error) {
	path := recordsPath(z.ID) + "/export"
	res, err := a.send(ctx, http.MethodGet, path, url.Values{"include_generated_records": {"false"}}, nil, "text/plain")
	// The text of a zone is no JSON, but a failure with status 200 is.
	if err == nil && json.Valid(res.Body) {
		err = reportedFailure(http.MethodGet, path, res)
	}
	if err != nil {
		return "", dnsError(err, asked{zone: z.Name, permission: needsDNSEdit})
	}
	return string(res.Body), nil
}
