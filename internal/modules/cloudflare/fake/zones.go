package fake

import (
	"cmp"
	"fmt"
	"net/http"
	"strings"
)

// Zone is one domain; AddZone makes an ordinary one, which EditZone changes.
type Zone struct {
	ID, Name    string
	Unicode     string // what the API calls an international domain, whose Name and records are in Punycode; "" is Name
	AccountID   string // the account it belongs to
	Status      string // "initializing", "pending", "active" or "moved"
	Type        string // "full", "partial", "secondary" or "internal"
	Paused      bool
	NameServers []string
	Quota       int    // how many records it may hold; 0 is answered as null, which leaves it to the account's quota
	TagQuota    int    // how many tags a record may have, 0 as on the Free plan
	DNSSEC      string // "active", "pending", "disabled", "pending-disabled" or "error"
}

// AddZone stores an active zone that Cloudflare answers alone for, and answers its id.
func (s *Server) AddZone(name string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	z := &Zone{
		ID: fmt.Sprintf("%032x", s.seq), Name: name, AccountID: AccountID, Status: "active", Type: "full",
		NameServers: []string{"ada.ns.cloudflare.com", "bob.ns.cloudflare.com"}, DNSSEC: "disabled",
	}
	s.zones = append(s.zones, z)
	return z.ID
}

// EditZone changes a stored zone.
func (s *Server) EditZone(id string, edit func(*Zone)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if z := s.zone(id); z != nil {
		edit(z)
	}
}

// zone finds a stored zone, nil when there is none; the caller holds s.mu.
func (s *Server) zone(id string) *Zone {
	for _, z := range s.zones {
		if z.ID == id {
			return z
		}
	}
	return nil
}

func (s *Server) registerZones() {
	s.route(http.MethodGet, "/zones", s.listZones)
	s.route(http.MethodGet, "/zones/{z}", s.getZone)
	s.route(http.MethodGet, "/zones/{z}/dnssec", s.getDNSSEC, PermDNSRead, PermDNSWrite)
}

func (z *Zone) shownName() string { return cmp.Or(z.Unicode, z.Name) }

func renderZone(z *Zone) map[string]any {
	return map[string]any{
		"id": z.ID, "name": z.shownName(), "status": z.Status, "type": z.Type, "paused": z.Paused, "name_servers": z.NameServers,
		"account": map[string]any{"id": z.AccountID, "name": "Fake Account"},
	}
}

// listZones lists the zones the token may read. A token that may read none is refused. The filter compares a name with
// the one that is answered: whether Cloudflare takes both forms of an international one is not known.
func (s *Server) listZones(w http.ResponseWriter, r *http.Request) {
	page, perPage, ok := paging(w, r, 20, 5, 50)
	if !ok {
		return
	}
	name, account := r.URL.Query().Get("name"), r.URL.Query().Get("account.id")
	s.mu.Lock()
	defer s.mu.Unlock()
	out, readable := []any{}, s.allowed("", PermZoneRead)
	for _, z := range s.zones {
		if !s.allowed(z.ID, PermZoneRead) {
			continue
		}
		readable = true
		if (name == "" || strings.EqualFold(z.shownName(), name)) && (account == "" || z.AccountID == account) && z.Type != "internal" {
			out = append(out, renderZone(z))
		}
	}
	if !readable {
		writeError(w, http.StatusForbidden, codeForbidden, "Authentication error")
		return
	}
	writePage(w, out, page, perPage)
}

func (s *Server) getZone(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	z := s.zone(r.PathValue("z"))
	switch {
	case z == nil:
		writeError(w, http.StatusForbidden, codeNoAccess, "Invalid zone identifier")
	case !s.allowed(z.ID, PermZoneRead):
		writeError(w, http.StatusForbidden, codeNoAccess, "Unauthorized to access requested resource")
	default:
		writeResult(w, renderZone(z))
	}
}

func (s *Server) getDNSSEC(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if z := s.knownZone(w, r); z != nil {
		writeResult(w, map[string]any{"status": z.DNSSEC})
	}
}
