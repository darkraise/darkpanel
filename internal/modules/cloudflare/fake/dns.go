package fake

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
)

const (
	codeZoneNotFound   = 7003
	codeRecordNotFound = 81044
)

// Record is one DNS record as Cloudflare holds it. It is comparable.
type Record struct {
	ID, Type, Name, Content, Comment string
	Proxied                          bool
	TTL                              int    // 0 in AddRecord stands for 1, automatic
	Priority                         int    // of MX, SRV and URI
	Data                             string // JSON, of the kinds that are written through data
	Tags                             string // in order, with commas between them
	Settings                         string // the names of those that are on, in order, with commas between them
	PrivateRouting                   bool
	Meta                             string // JSON; "" is answered as {}
}

type recordState struct {
	Record
	createdOn, modifiedOn time.Time
}

// AddRecord appends a copy of r to the zone's records, as it is and without any check, and answers its id,
// assigning one when r.ID is empty.
func (s *Server) AddRecord(zoneID string, r Record) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.TTL == 0 {
		r.TTL = 1
	}
	return s.addRecord(zoneID, r).ID
}

// addRecord appends r; the caller holds s.mu.
func (s *Server) addRecord(zoneID string, r Record) *recordState {
	s.seq++
	if r.ID == "" {
		r.ID = fmt.Sprintf("rec%029x", s.seq)
	}
	at := s.now()
	rec := &recordState{Record: r, createdOn: at, modifiedOn: at}
	s.records[zoneID] = append(s.records[zoneID], rec)
	return rec
}

// now is the time of a change, in microseconds as Cloudflare gives it and later than that of every change before;
// the caller holds s.mu.
func (s *Server) now() time.Time {
	at := time.Now().UTC().Truncate(time.Microsecond)
	if !at.After(s.changedAt) {
		at = s.changedAt.Add(time.Microsecond)
	}
	s.changedAt = at
	return at
}

// Records answers copies of the zone's records in creation order.
func (s *Server) Records(zoneID string) []Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Record, len(s.records[zoneID]))
	for i, r := range s.records[zoneID] {
		out[i] = r.Record
	}
	return out
}

// BareDeletes makes the deletion of a record answer {"result":{"id":...}} alone, as Cloudflare documents it, or
// in its envelope again.
func (s *Server) BareDeletes(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bareDeletes = on
}

func (s *Server) registerRecords() {
	const base = "/zones/{z}/dns_records"
	s.route(http.MethodGet, base, s.listRecords, PermDNSRead, PermDNSWrite)
	s.route(http.MethodPost, base, s.createRecord, PermDNSWrite)
	s.route(http.MethodGet, base+"/usage", s.getUsage, PermDNSRead, PermDNSWrite)
	s.route(http.MethodGet, base+"/export", s.exportRecords, PermDNSRead, PermDNSWrite)
	s.route(http.MethodGet, base+"/{id}", s.getRecord, PermDNSRead, PermDNSWrite)
	s.route(http.MethodPatch, base+"/{id}", s.patchRecord, PermDNSWrite)
	s.route(http.MethodDelete, base+"/{id}", s.deleteRecord, PermDNSWrite)
}

func renderRecord(r *recordState) map[string]any {
	m := map[string]any{
		"id": r.ID, "type": r.Type, "name": r.Name, "content": r.Content, "proxied": r.Proxied, "ttl": r.TTL,
		"comment": nil, "tags": []string{}, "settings": map[string]bool{}, "meta": map[string]any{},
		"created_on": stamp(r.createdOn), "modified_on": stamp(r.modifiedOn),
	}
	if r.Type == "CNAME" {
		m["settings"] = map[string]bool{"flatten_cname": false}
	}
	if r.Settings != "" {
		on := map[string]bool{}
		for _, name := range strings.Split(r.Settings, ",") {
			on[name] = true
		}
		m["settings"] = on
	}
	if r.Comment != "" {
		m["comment"] = r.Comment
	}
	if r.Tags != "" {
		m["tags"] = strings.Split(r.Tags, ",")
	}
	if r.Meta != "" {
		m["meta"] = json.RawMessage(r.Meta)
	}
	if r.Data != "" {
		m["data"] = json.RawMessage(r.Data)
	}
	if r.Type == "MX" || r.Type == "SRV" || r.Type == "URI" {
		m["priority"] = r.Priority
	}
	if r.PrivateRouting {
		m["private_routing"] = true
	}
	if proxiable(r.Record) {
		m["proxiable"] = true
	}
	return m
}

func writeRecordNotFound(w http.ResponseWriter) {
	writeError(w, http.StatusNotFound, codeRecordNotFound, "Record does not exist.")
}

// knownZone answers the zone r names, or writes the 404 for one that was not added and answers nil; the caller
// holds s.mu.
func (s *Server) knownZone(w http.ResponseWriter, r *http.Request) *Zone {
	z := s.zone(r.PathValue("z"))
	if z == nil {
		writeError(w, http.StatusNotFound, codeZoneNotFound, "Zone not found")
	}
	return z
}

// knownRecord answers the zone and the record r names, or writes the 404 and answers nil for the record; the
// caller holds s.mu.
func (s *Server) knownRecord(w http.ResponseWriter, r *http.Request) (*Zone, *recordState) {
	z := s.knownZone(w, r)
	if z == nil {
		return nil, nil
	}
	i := slices.IndexFunc(s.records[z.ID], func(rec *recordState) bool { return rec.ID == r.PathValue("id") })
	if i < 0 {
		writeRecordNotFound(w)
		return z, nil
	}
	return z, s.records[z.ID][i]
}

func (s *Server) listRecords(w http.ResponseWriter, r *http.Request) {
	page, perPage, ok := paging(w, r, 100, 1, 5000)
	if !ok {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	z := s.knownZone(w, r)
	if z == nil {
		return
	}
	q := r.URL.Query()
	fold := func(name string) string { return strings.ToLower(q.Get(name)) }
	list := slices.DeleteFunc(slices.Clone(s.records[z.ID]), func(rec *recordState) bool {
		comment := strings.ToLower(rec.Comment)
		return q.Get("name") != "" && rec.Name != fold("name") ||
			q.Get("type") != "" && rec.Type != q.Get("type") ||
			q.Get("comment.exact") != "" && comment != fold("comment.exact") ||
			!strings.Contains(comment, fold("comment.contains"))
	})
	if q.Get("order") == "name" {
		slices.SortStableFunc(list, func(a, b *recordState) int { return cmp.Compare(a.Name, b.Name) })
	}
	out := make([]any, len(list))
	for i, rec := range list {
		out[i] = renderRecord(rec)
	}
	writePage(w, out, page, perPage)
}

func (s *Server) createRecord(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	z := s.knownZone(w, r)
	if z == nil {
		return
	}
	rec, refused := s.written(r, z, Record{TTL: 1}, nil)
	if refused == nil && z.Quota > 0 && len(s.records[z.ID]) >= z.Quota {
		refused = &apiError{Code: codeQuota, Message: "Record quota exceeded."}
	}
	if refused != nil {
		writeRefusal(w, refused)
		return
	}
	writeResult(w, renderRecord(s.addRecord(z.ID, rec)))
}

func (s *Server) getRecord(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, rec := s.knownRecord(w, r); rec != nil {
		writeResult(w, renderRecord(rec))
	}
}

// patchRecord changes what the body names and keeps the rest.
func (s *Server) patchRecord(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	z, rec := s.knownRecord(w, r)
	if rec == nil {
		return
	}
	if rec.readOnly() {
		writeRefusal(w, &errReadOnly)
		return
	}
	changed, refused := s.written(r, z, rec.Record, rec)
	if refused != nil {
		writeRefusal(w, refused)
		return
	}
	rec.Record, rec.modifiedOn = changed, s.now()
	writeResult(w, renderRecord(rec))
}

func (s *Server) deleteRecord(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	z, rec := s.knownRecord(w, r)
	if rec == nil {
		return
	}
	if rec.readOnly() {
		writeRefusal(w, &errReadOnly)
		return
	}
	s.records[z.ID] = slices.DeleteFunc(s.records[z.ID], func(x *recordState) bool { return x == rec })
	id := map[string]any{"id": rec.ID}
	if s.bareDeletes {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"result": id})
		return
	}
	writeResult(w, id)
}

func (s *Server) getUsage(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	z := s.knownZone(w, r)
	if z == nil {
		return
	}
	usage := map[string]any{"record_usage": len(s.records[z.ID]), "record_quota": nil}
	if z.Quota > 0 {
		usage["record_quota"] = z.Quota
	}
	writeResult(w, usage)
}

// exportRecords answers a zone file; the SOA and NS records that Cloudflare makes are left out when the request
// says so.
func (s *Server) exportRecords(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	z := s.knownZone(w, r)
	if z == nil {
		return
	}
	var b strings.Builder
	fmt.Fprintf(&b, ";; Domain:     %s.\n", z.Name)
	if r.URL.Query().Get("include_generated_records") != "false" {
		fmt.Fprintf(&b, "%s.\t3600\tIN\tSOA\t%s. dns.cloudflare.com. 1 10000 2400 604800 3600\n", z.Name, z.NameServers[0])
		for _, ns := range z.NameServers {
			fmt.Fprintf(&b, "%s.\t86400\tIN\tNS\t%s.\n", z.Name, ns)
		}
	}
	for _, rec := range s.records[z.ID] {
		content := rec.Content
		switch rec.Type {
		case "CNAME", "NS", "PTR":
			content += "."
		case "MX", "SRV":
			content = fmt.Sprintf("%d %s.", rec.Priority, content)
		}
		fmt.Fprintf(&b, "%s.\t%d\tIN\t%s\t%s", rec.Name, rec.TTL, rec.Type, content)
		if rec.Comment != "" {
			b.WriteString(" ; " + rec.Comment)
		}
		b.WriteByte('\n')
	}
	w.Header().Set("Content-Type", "text/plain")
	_, _ = w.Write([]byte(b.String()))
}
