package cloudflare

import (
	"net/http"
	"slices"
	"strings"

	"github.com/darkraise/darkpanel/internal/controller/cloud"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// What errorCode puts behind a number that stands for several things.
const (
	badToken = " invalid token"
	badZone  = " invalid zone"
)

// refusal is what an answer of Cloudflare says about a request for a zone or
// one of its records. Each of them means that nothing was changed.
type refusal struct {
	code errcode.Code
	path string // the input field at fault, "" when there is none
	text string // {zone} is the domain, {name} the record's name, {permission} what the token lacks
}

var (
	noRecord = refusal{errcode.NotFound, "", "there is no such record any more"}
	noDomain = refusal{errcode.NotFound, "", "Cloudflare has no such domain any more"}
)

// refusalOf is the meaning of an answer with Cloudflare's error code and
// status; ok is false when it has no known one.
func refusalOf(code string, status int) (r refusal, ok bool) {
	switch code {
	case "81053", "81054", "81056":
		return refusal{errcode.CloudConflict, "", "another record on {name} excludes this one; it came after the plan"}, true
	case "81057", "81058":
		return refusal{errcode.CloudConflict, "", "the same record exists already"}, true
	case "81044":
		return noRecord, true
	case "81045":
		return refusal{errcode.CloudflareRecordQuota, "", "{zone} holds as many records as its Cloudflare plan allows"}, true
	case "1043", "1046", "1053":
		return refusal{errcode.CloudflareRecordLocked, "", "Cloudflare manages this record and refuses the change"}, true
	case "9005", "9009":
		return refusal{errcode.InvalidInput, "/content", "Cloudflare refused the value"}, true
	case "9021":
		return refusal{errcode.InvalidInput, "/ttl", "Cloudflare refused this TTL"}, true
	case "9041":
		return refusal{errcode.InvalidInput, "/proxied", "Cloudflare refused to proxy this record"}, true
	case "9313":
		return refusal{errcode.InvalidInput, "/comment", "Cloudflare refused this comment as too long for the plan"}, true
	case "9300":
		return refusal{errcode.InvalidInput, "", "the record had tags, which the present Cloudflare plan does not allow"}, true
	}
	// All of Cloudflare's products share the other codes, and use some for
	// internal errors as well: 1000 is one on every route but the check of a
	// token. Except for the rate limit they need a status that refuses.
	refusing := status >= 400 && status < 500
	switch {
	case code == "971" || status == http.StatusTooManyRequests:
		r = refusal{errcode.CloudRateLimited, "", "Cloudflare was asked too often; try again in 5 minutes"}
	case refusing && (code == "9106" || strings.HasSuffix(code, badToken)),
		status == http.StatusUnauthorized && (code == "" || code == "1000" || code == "10000"):
		r = refusal{errcode.CloudAuthFailed, "", "Cloudflare rejected the stored token; connect the account again"}
	case refusing && strings.HasSuffix(code, badZone):
		r = noDomain
	case status == http.StatusForbidden && (code == "" || code == "9109" || code == "10000"):
		r = refusal{errcode.CloudPermissionMissing, "", "the stored token may not do this for {zone}; it needs {permission}"}
	default:
		return refusal{}, false
	}
	return r, true
}

// attemptRefused reports whether err, the answer to one attempt of a request
// for path, says that Cloudflare did not carry it out. Where the status does
// not tell, the error code does: the rate limit, for one, often comes with
// 200. Outside of /zones the codes for records mean something else.
func attemptRefused(path string, err error) bool {
	code, status := cloud.ErrorCode(err), cloud.Status(err)
	if status >= 400 && status < 500 || code == "971" {
		return true
	}
	_, known := refusalOf(code, status)
	return known && inZones(path)
}

// judge is err, the last answer to a request, with the meaning of its error
// code where the status alone misleads. A write that was refused is definite.
// The client sends a deletion again by itself, so that is definite only when
// the attempts in earlier were refused as well: one without an answer may have
// been carried out.
func judge(method, path string, err error, earlier []error) error {
	if !attemptRefused(path, err) {
		return err
	}
	code, status := cloud.ErrorCode(err), cloud.Status(err)
	if status < 400 || status > 499 || strings.HasSuffix(code, badToken) {
		r, _ := refusalOf(code, status)
		err = errcode.Wrap(r.code, err, "cloudflare refused the request ("+code+")")
	}
	if method == http.MethodGet || slices.ContainsFunc(earlier, func(e error) bool { return !attemptRefused(path, e) }) {
		return err
	}
	return core.Definite(err)
}

// The permissions a refusal names, as the token page of Cloudflare's dashboard
// calls them.
const (
	needsZoneRead = "Zone Read"
	needsDNSEdit  = "DNS: Edit"
)

// asked is what a request was for, as far as the words of a refusal name it.
type asked struct {
	zone       string // the domain
	record     bool   // one record of it, by its id
	name       string // the name a record is to get
	permission string
}

// dnsError puts what Cloudflare says to a request for a zone, or for one of
// its records, into words a person can act on. It goes by the error code
// first and then by the status; the error of an answer that got lost stays as
// it is.
func dnsError(err error, req asked) error {
	code, status := cloud.ErrorCode(err), cloud.Status(err)
	r, known := refusalOf(code, status)
	switch {
	case known:
	case status == http.StatusNotFound && req.record:
		r = noRecord
	case status == http.StatusNotFound:
		r = noDomain
	case status >= 400 && status < 500:
		r = refusal{errcode.InvalidInput, "", "Cloudflare refused the request"}
		if code != "" {
			r.text += " (code " + code + ")"
		}
	case code == "" && errcode.From(err).Code == errcode.CloudUnavailable:
		r = refusal{errcode.CloudUnavailable, "", "Cloudflare did not answer in time"}
	default:
		return err
	}
	e := errcode.Wrap(r.code, err, strings.NewReplacer("{zone}", req.zone, "{name}", req.name, "{permission}", req.permission).Replace(r.text))
	if r.path != "" {
		e.Fields = []errcode.FieldError{{Path: r.path, Message: e.Detail}}
	}
	return e
}

// recordGone reports whether err, the answer to a request about one record,
// says that the record is not there. That its domain is not known says nothing
// about the record.
func recordGone(err error) bool {
	return hostnameAbsent(err) && !strings.HasSuffix(cloud.ErrorCode(err), badZone)
}
