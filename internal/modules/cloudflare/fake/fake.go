// Package fake is an in-process stand-in for the Cloudflare API: the token verification, tunnel, tunnel
// configuration, zone and DNS record endpoints the cloudflare module calls, with Cloudflare's answer envelope.
// What it does with DNS records is held to recorded answers of the real API; it has its own reading of them and
// shares none with the module.
package fake

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/controller/cloud/cloudfake"
)

const (
	// Token is the API token the fake accepts.
	Token = "fake-token"
	// AccountID is the only account whose tunnels the fake serves, and the one a zone belongs to until EditZone
	// gives it another.
	AccountID = "0123456789abcdef0123456789abcdef"
	// APIVersion is the release every request to a zone has to name; a test in which one does not fails.
	APIVersion = "2026-12-01.epoch"
)

const (
	// PermTunnelWrite is the permission every tunnel endpoint needs.
	PermTunnelWrite = "Cloudflare Tunnel Write"
	// PermZoneRead is the permission to read zones.
	PermZoneRead = "Zone Read"
	// PermDNSRead is the permission to read what a zone's DNS holds.
	PermDNSRead = "DNS Read"
	// PermDNSWrite is the permission to read and write DNS records.
	PermDNSWrite = "DNS Write"
)

const (
	apiPrefix  = "/client/v4"
	perPageMin = 100
	// oldestVersion serves a request that names no release, or none there is.
	oldestVersion = "2026-10-01.epoch"

	codeThrottled = 971
	codeInvalid   = 1000
	codeBadInput  = 1001
	codeNoAccess  = 9109
	codeForbidden = 10000
)

// Server is the fake Cloudflare API. It is safe for concurrent use.
type Server struct {
	tb    testing.TB
	cloud *cloudfake.Server

	mu          sync.Mutex
	perms       []string
	zonePerms   map[string][]string // by zone id: what the token may there instead
	throttled   bool
	bareDeletes bool
	seq         int
	changedAt   time.Time
	zones       []*Zone
	tunnels     []*tunnelState
	records     map[string][]*recordState // by zone id
}

// New starts a fake whose token may read zones and write tunnels and DNS records. It holds no zones, tunnels or
// records, and is closed by tb.Cleanup.
func New(tb testing.TB) *Server {
	tb.Helper()
	s := &Server{
		tb:        tb,
		cloud:     cloudfake.New(tb),
		perms:     []string{PermTunnelWrite, PermZoneRead, PermDNSWrite},
		zonePerms: map[string][]string{},
		records:   map[string][]*recordState{},
	}
	s.route(http.MethodGet, "/accounts/{a}/tokens/verify", s.verifyToken)
	s.route(http.MethodGet, "/user/tokens/verify", s.verifyToken)
	s.registerZones()
	s.registerTunnels()
	s.registerRecords()
	return s
}

// URL is the base URL of the fake, without a trailing slash; the API answers there with and without the
// "/client/v4" prefix.
func (s *Server) URL() string { return s.cloud.URL() }

// Client is an HTTP client for the fake.
func (s *Server) Client() *http.Client { return s.cloud.Client() }

// Cloud is the shared scaffolding underneath: the request log and the fault queue.
func (s *Server) Cloud() *cloudfake.Server { return s.cloud }

// SetPermissions replaces the permissions the token holds; requests that need others answer 403.
func (s *Server) SetPermissions(perms ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.perms = slices.Clone(perms)
}

// SetZonePermissions sets what the token may do in one zone, as a token that is limited to single zones.
func (s *Server) SetZonePermissions(zoneID string, perms ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.zonePerms[zoneID] = slices.Clone(perms)
}

// Throttle makes the fake refuse every request, or stop to, as Cloudflare does above its limit: with status 200.
func (s *Server) Throttle(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.throttled = on
}

// allowed reports whether the token holds one of perms, or none is asked for, in the zone with the id when it is
// not ""; the caller holds s.mu.
func (s *Server) allowed(zoneID string, perms ...string) bool {
	held := s.perms
	if own, ok := s.zonePerms[zoneID]; ok {
		held = own
	}
	return len(perms) == 0 || slices.ContainsFunc(perms, func(p string) bool { return slices.Contains(held, p) })
}

// route registers h behind the guard at path and at the same path under the API prefix; any of perms is enough.
func (s *Server) route(method, path string, h http.HandlerFunc, perms ...string) {
	guarded := func(w http.ResponseWriter, r *http.Request) {
		s.answerVersion(w, r)
		if status, code, message := s.guard(r, path, perms); status != 0 {
			writeError(w, status, code, message)
			return
		}
		h(w, r)
	}
	s.cloud.Handle(method, path, guarded)
	s.cloud.Handle(method, apiPrefix+path, guarded)
}

// answerVersion names the release that serves r, as every answer does.
func (s *Server) answerVersion(w http.ResponseWriter, r *http.Request) {
	served, asked := oldestVersion, r.Header.Get("api-version")
	if asked == APIVersion {
		served = APIVersion
	} else if strings.HasPrefix(strings.TrimPrefix(r.URL.Path, apiPrefix), "/zones") {
		s.tb.Errorf("%s %s asks for the API version %q, want %q", r.Method, r.URL.Path, asked, APIVersion)
	}
	w.Header().Set("api-version", served)
}

// guard answers the refusal for r at the route path, or a zero status when r may proceed. How Cloudflare refuses a
// token it does not know depends on the route.
func (s *Server) guard(r *http.Request, path string, perms []string) (status, code int, message string) {
	if r.Header.Get("Authorization") != "Bearer "+Token {
		switch {
		case strings.HasSuffix(path, "/tokens/verify"):
			return http.StatusUnauthorized, codeInvalid, "Invalid API Token"
		case path == "/zones" || path == "/zones/{z}":
			return http.StatusForbidden, codeNoAccess, "Invalid access token"
		}
		return http.StatusUnauthorized, codeForbidden, "Authentication error"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.throttled {
		return http.StatusOK, codeThrottled, "Please wait and consider throttling your request speed"
	}
	if a := r.PathValue("a"); a != "" && a != AccountID {
		return http.StatusForbidden, codeForbidden, "Authentication error"
	}
	if !s.allowed(r.PathValue("z"), perms...) {
		return http.StatusForbidden, codeForbidden, "Authentication error"
	}
	return 0, 0, ""
}

func (s *Server) verifyToken(w http.ResponseWriter, _ *http.Request) {
	writeResult(w, map[string]any{"id": "fake-token-id", "status": "active"})
}

type apiError struct {
	Code    int        `json:"code"`
	Message string     `json:"message"`
	Chain   []apiError `json:"error_chain,omitempty"`
}

type resultInfo struct {
	Page       int `json:"page"`
	PerPage    int `json:"per_page"`
	Count      int `json:"count"`
	TotalCount int `json:"total_count"`
	TotalPages int `json:"total_pages"`
}

type envelope struct {
	Success    bool        `json:"success"`
	Errors     []apiError  `json:"errors"`
	Messages   []string    `json:"messages"`
	Result     any         `json:"result"`
	ResultInfo *resultInfo `json:"result_info,omitempty"`
}

func writeEnvelope(w http.ResponseWriter, status int, e envelope) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(e)
}

func writeResult(w http.ResponseWriter, result any) {
	writeEnvelope(w, http.StatusOK, envelope{Success: true, Errors: []apiError{}, Messages: []string{}, Result: result})
}

// writeList answers items, which must be non-nil so the result renders as an array.
func writeList(w http.ResponseWriter, items []any) {
	writePage(w, items, 1, max(len(items), perPageMin))
}

// writePage answers one page of items, with the totals of all of them.
func writePage(w http.ResponseWriter, items []any, page, perPage int) {
	from := min((page-1)*perPage, len(items))
	part := items[from:min(from+perPage, len(items))]
	writeEnvelope(w, http.StatusOK, envelope{Success: true, Errors: []apiError{}, Messages: []string{}, Result: part, ResultInfo: &resultInfo{
		Page: page, PerPage: perPage, Count: len(part), TotalCount: len(items), TotalPages: (len(items) + perPage - 1) / perPage,
	}})
}

// paging reads the page r asks for. It writes the refusal and answers false when a number is not one Cloudflare
// takes.
func paging(w http.ResponseWriter, r *http.Request, standard, least, most int) (page, perPage int, ok bool) {
	number := func(name string, standard, least, most int) int {
		v := r.URL.Query().Get(name)
		if v == "" {
			return standard
		}
		if n, err := strconv.Atoi(v); err == nil && n >= least && n <= most {
			return n
		}
		return 0
	}
	page, perPage = number("page", 1, 1, 1<<30), number("per_page", standard, least, most)
	if page == 0 || perPage == 0 {
		writeError(w, http.StatusBadRequest, codeBadInput, "Invalid page or per_page")
		return 0, 0, false
	}
	return page, perPage, true
}

func writeError(w http.ResponseWriter, status, code int, message string) {
	writeEnvelope(w, status, envelope{Errors: []apiError{{Code: code, Message: message}}, Messages: []string{}})
}

// decodeBody reads the whole request body as one JSON document into v.
func decodeBody(r *http.Request, v any) error {
	b, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}
