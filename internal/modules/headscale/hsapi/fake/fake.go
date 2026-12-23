// Package fake is a Headscale server inside a test. It answers as release 0.29.9 does, as far as the headscale module
// asks; hsapitest holds it to that.
package fake

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tailscale/hujson"
)

// timeFormat is how the server writes a time.
const timeFormat = "2006-01-02T15:04:05.000000000Z"

type apiKey struct {
	prefix, secret string
	expires        time.Time
}

type user struct {
	id      int
	name    string
	created time.Time
}

type node struct {
	id                int
	name, given, key  string
	user              *user // nil for a device with tags
	tags, addresses   []string
	offered, approved []string
	online, ephemeral bool
	expires           *time.Time
	created, seen     time.Time
}

type joinKey struct {
	id                        int
	prefix                    string
	user                      *user
	tags                      []string
	reusable, ephemeral, used bool
	expires, created          time.Time
}

// Server is an http.Handler with the state of one Headscale server.
type Server struct {
	mux       *http.ServeMux
	publicKey string

	mu      sync.Mutex
	version string
	apiKeys []*apiKey
	users   []*user
	nodes   []*node
	keys    []*joinKey
	waiting map[string]*node // by the code that the device shows
	policy  string           // "" for none
	stored  time.Time        // when the policy was
	inUse   string           // the policy that devices go by
	refusal string           // why the next policy is refused once it is in use
	disk    *Server          // what is stored while nothing more can be, nil while there is room
	made    map[string]int   // the last id of each kind
	signed  int              // how many requests carried an accepted key
}

// New returns a server that nobody has used yet.
func New() *Server {
	s := &Server{publicKey: "mkey:" + random(32), version: "v0.29.9", waiting: map[string]*node{}, made: map[string]int{}}
	s.mux = http.NewServeMux()
	for pattern, h := range map[string]http.HandlerFunc{
		"GET /health":  s.health,
		"GET /key":     s.key,
		"GET /version": func(w http.ResponseWriter, _ *http.Request) { answer(w, http.StatusOK, object{"version": s.version}) },
		"GET /api/v1/health": func(w http.ResponseWriter, _ *http.Request) {
			answer(w, http.StatusOK, object{"databaseConnectivity": true})
		},
		"GET /api/v1/apikey":                    s.listAPIKeys,
		"DELETE /api/v1/apikey/{prefix}":        s.deleteAPIKey,
		"GET /api/v1/user":                      s.listUsers,
		"POST /api/v1/user":                     s.createUser,
		"DELETE /api/v1/user/{id}":              s.deleteUser,
		"GET /api/v1/node":                      s.listNodes,
		"DELETE /api/v1/node/{id}":              s.deleteNode,
		"POST /api/v1/node/{id}/rename/{name}":  s.renameNode,
		"POST /api/v1/node/{id}/tags":           s.setTags,
		"POST /api/v1/node/{id}/approve_routes": s.setRoutes,
		"POST /api/v1/node/{id}/expire":         s.expire,
		"POST /api/v1/debug/node":               s.wait,
		"POST /api/v1/auth/register":            s.register,
		"GET /api/v1/preauthkey":                s.listKeys,
		"POST /api/v1/preauthkey":               s.createKey,
		"DELETE /api/v1/preauthkey":             s.deleteKey,
		"GET /api/v1/policy":                    s.getPolicy,
		"POST /api/v1/policy/check":             s.checkPolicy,
		"PUT /api/v1/policy":                    s.setPolicy,
	} {
		s.mux.HandleFunc(pattern, h)
	}
	return s
}

// ServeHTTP answers one request at a time.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.HasPrefix(r.URL.Path, "/api/") {
		if !s.accepts(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")) {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		s.signed++
	}
	s.mux.ServeHTTP(w, r)
}

func (s *Server) accepts(key string) bool {
	return slices.ContainsFunc(s.apiKeys, func(k *apiKey) bool {
		return key == "hskey-api-"+k.prefix+"-"+k.secret && time.Now().Before(k.expires)
	})
}

// NewAPIKey makes a key to the interface, as the command headscale apikeys create does.
func (s *Server) NewAPIKey(life time.Duration) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := &apiKey{prefix: random(6), secret: random(32), expires: time.Now().Add(life)}
	s.apiKeys = append(s.apiKeys, k)
	return "hskey-api-" + k.prefix + "-" + k.secret
}

// Signed is how many requests carried a key that the server accepted.
func (s *Server) Signed() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.signed
}

// Join adds a device as a key with these tags does; without tags it belongs to a new user of the device's name.
func (s *Server) Join(name string, online bool, tags ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := &node{name: name, online: online, tags: tags}
	if len(tags) == 0 {
		n.user = &user{id: s.next("user"), name: name, created: time.Now()}
		s.users = append(s.users, n.user)
	}
	s.admit(n)
}

// Wait has a device wait for its admission, one of this name that the server knows or else a new one, and returns the
// code that it shows.
func (s *Server) Wait(name string) (code string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	code = "hskey-authreq-" + random(12)
	s.waiting[code] = s.named(name)
	if s.waiting[code] == nil {
		s.waiting[code] = &node{name: name}
	}
	return code
}

// SetOnline connects a device or takes it off the network, as it does itself.
func (s *Server) SetOnline(name string, online bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := s.named(name)
	n.online, n.seen = online, time.Now()
}

// SetEphemeral has a device be one that signed in with an ephemeral key.
func (s *Server) SetEphemeral(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.named(name).ephemeral = true
}

// Lose has the server forget a device.
func (s *Server) Lose(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nodes = slices.DeleteFunc(s.nodes, func(n *node) bool { return n.given == name })
}

// SetRelease has the server be of a release, such as "0.29.8".
func (s *Server) SetRelease(release string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.version = "v" + release
}

// Copy is another server on a copy of the data of s.
func (s *Server) Copy() *Server {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.copy()
}

func (s *Server) copy() *Server {
	c := New()
	c.publicKey, c.version, c.policy, c.stored, c.inUse, c.made = s.publicKey, s.version, s.policy, s.stored, s.policy, maps.Clone(s.made)
	owners := map[*user]*user{nil: nil}
	for _, u := range s.users {
		mine := *u
		owners[u] = &mine
		c.users = append(c.users, &mine)
	}
	for _, n := range s.nodes {
		mine := *n
		mine.user = owners[n.user]
		c.nodes = append(c.nodes, &mine)
	}
	for _, k := range s.keys {
		mine := *k
		mine.user = owners[k.user]
		c.keys = append(c.keys, &mine)
	}
	for _, k := range s.apiKeys {
		mine := *k
		c.apiKeys = append(c.apiKeys, &mine)
	}
	return c
}

// Offer has a device offer a way to these networks.
func (s *Server) Offer(name string, routes ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.named(name).offered = routes
}

// UseKeys has a device sign in with every key.
func (s *Server) UseKeys() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, k := range s.keys {
		k.used = true
	}
}

// RefusePolicy has the server refuse the next policy for this reason after it took effect, as one whose SSH rules it
// cannot resolve.
func (s *Server) RefusePolicy(reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refusal = reason
}

// FillDisk has the server refuse whatever it would have to store. It goes by a change of a device or of the policy all
// the same.
func (s *Server) FillDisk() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.disk = s.copy()
}

// ClearDisk has the server store changes again.
func (s *Server) ClearDisk() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.disk = nil
}

// Restart has the server go by what it has stored.
func (s *Server) Restart() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if d := s.disk; d != nil {
		s.users, s.nodes, s.keys, s.apiKeys, s.policy, s.stored = d.users, d.nodes, d.keys, d.apiKeys, d.policy, d.stored
		s.disk = s.copy()
	}
	s.inUse = s.policy
}

const noRoom = "database or disk is full (13)"

// full refuses a call that the server cannot store and has not begun with.
func (s *Server) full(w http.ResponseWriter) bool {
	if s.disk != nil {
		internal(w, noRoom)
	}
	return s.disk != nil
}

// PolicyInUse is the policy that devices go by.
func (s *Server) PolicyInUse() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inUse
}

func (s *Server) named(name string) *node {
	if i := slices.IndexFunc(s.nodes, func(n *node) bool { return n.given == name }); i >= 0 {
		return s.nodes[i]
	}
	return nil
}

func (s *Server) next(kind string) int {
	s.made[kind]++
	return s.made[kind]
}

// admit gives a device its id, its addresses and a name of its own.
func (s *Server) admit(n *node) {
	n.id, n.key, n.given, n.created, n.seen = s.next("node"), "nodekey:"+random(32), n.name, time.Now(), time.Now()
	for i := 1; slices.ContainsFunc(s.nodes, func(o *node) bool { return o.given == n.given }); i++ {
		n.given = n.name + "-" + strconv.Itoa(i)
	}
	n.addresses = []string{fmt.Sprintf("100.64.0.%d", n.id), fmt.Sprintf("fd7a:115c:a1e0::%x", n.id)}
	s.nodes = append(s.nodes, n)
}

func random(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

type object map[string]any

func answer(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// refuse answers as the server's gateway does; code is that of gRPC.
func refuse(w http.ResponseWriter, status, code int, text string) {
	answer(w, status, object{"code": code, "message": text, "details": []any{}})
}

func internal(w http.ResponseWriter, text string) { refuse(w, http.StatusInternalServerError, 2, text) }

func read(w http.ResponseWriter, r *http.Request, in any) bool {
	if err := json.NewDecoder(r.Body).Decode(in); err != nil {
		refuse(w, http.StatusBadRequest, 3, err.Error())
		return false
	}
	return true
}

func stamp(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UTC().Format(timeFormat)
}

func (u *user) object() any {
	if u == nil {
		return nil
	}
	return object{"id": strconv.Itoa(u.id), "name": u.name, "createdAt": stamp(&u.created), "displayName": "", "email": "", "providerId": "", "provider": "",
		"profilePicUrl": ""}
}

func list(s []string) []string { return append([]string{}, s...) }

// object is the device as a change answers it, or, listed, as one of the list.
func (n *node) object(listed bool) object {
	owner := n.user.object()
	var serving []string
	if listed {
		if len(n.tags) > 0 {
			owner = (&user{id: 2147455555, name: "tagged-devices"}).object()
		}
		for _, r := range n.approved {
			if slices.Contains(n.offered, r) {
				serving = append(serving, r)
			}
		}
	}
	var key any
	if n.ephemeral {
		key = object{"id": "1", "ephemeral": true}
	}
	return object{"id": strconv.Itoa(n.id), "nodeKey": n.key, "ipAddresses": list(n.addresses), "name": n.name, "user": owner, "lastSeen": stamp(&n.seen),
		"expiry": stamp(n.expires), "preAuthKey": key, "createdAt": stamp(&n.created), "givenName": n.given, "online": n.online,
		"approvedRoutes": list(n.approved), "availableRoutes": list(n.offered), "subnetRoutes": list(serving), "tags": list(n.tags)}
}

func (k *joinKey) object(text string) object {
	return object{"user": k.user.object(), "id": strconv.Itoa(k.id), "key": "hskey-auth-" + k.prefix + "-" + text, "reusable": k.reusable,
		"ephemeral": k.ephemeral, "used": k.used, "expiration": stamp(&k.expires), "createdAt": stamp(&k.created), "aclTags": list(k.tags)}
}

func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	answer(w, http.StatusOK, object{"status": "pass"})
}

func (s *Server) key(w http.ResponseWriter, r *http.Request) {
	if v, err := strconv.Atoi(r.URL.Query().Get("v")); err != nil || v < 113 {
		http.Error(w, "unsupported client version", http.StatusBadRequest)
		return
	}
	answer(w, http.StatusOK, object{"legacyPublicKey": "mkey:" + strings.Repeat("0", 64), "publicKey": s.publicKey})
}

func (s *Server) listAPIKeys(w http.ResponseWriter, _ *http.Request) {
	out := []object{}
	for i, k := range s.apiKeys {
		out = append(out, object{"id": strconv.Itoa(i + 1), "prefix": "hskey-api-" + k.prefix + "-***", "expiration": stamp(&k.expires)})
	}
	answer(w, http.StatusOK, object{"apiKeys": out})
}

func (s *Server) deleteAPIKey(w http.ResponseWriter, r *http.Request) {
	i := slices.IndexFunc(s.apiKeys, func(k *apiKey) bool { return k.prefix == r.PathValue("prefix") })
	if i < 0 {
		internal(w, "record not found")
		return
	}
	if s.full(w) {
		return
	}
	s.apiKeys = slices.Delete(s.apiKeys, i, i+1)
	answer(w, http.StatusOK, object{})
}

func (s *Server) listUsers(w http.ResponseWriter, _ *http.Request) {
	out := []any{}
	for _, u := range s.users {
		out = append(out, u.object())
	}
	answer(w, http.StatusOK, object{"users": out})
}

func (s *Server) userNamed(name string) *user {
	if i := slices.IndexFunc(s.users, func(u *user) bool { return u.name == name }); i >= 0 {
		return s.users[i]
	}
	return nil
}

func (s *Server) userWith(id string) (int, *user) {
	i := slices.IndexFunc(s.users, func(u *user) bool { return strconv.Itoa(u.id) == id })
	if i < 0 {
		return i, nil
	}
	return i, s.users[i]
}

func (s *Server) createUser(w http.ResponseWriter, r *http.Request) {
	var in struct{ Name string }
	if !read(w, r, &in) {
		return
	}
	if s.userNamed(in.Name) != nil {
		refuse(w, http.StatusInternalServerError, 13, "creating user: creating user: constraint failed: UNIQUE constraint failed: users.name (2067)")
		return
	}
	if s.full(w) {
		return
	}
	u := &user{id: s.next("user"), name: in.Name, created: time.Now()}
	s.users = append(s.users, u)
	answer(w, http.StatusOK, object{"user": u.object()})
}

func (s *Server) deleteUser(w http.ResponseWriter, r *http.Request) {
	i, u := s.userWith(r.PathValue("id"))
	switch {
	case u == nil:
		internal(w, "user not found")
	case slices.ContainsFunc(s.nodes, func(n *node) bool { return n.user == u }):
		internal(w, "user not empty: node(s) found")
	case s.full(w):
	default:
		s.users = slices.Delete(s.users, i, i+1)
		s.keys = slices.DeleteFunc(s.keys, func(k *joinKey) bool { return k.user == u })
		answer(w, http.StatusOK, object{})
	}
}

func (s *Server) listNodes(w http.ResponseWriter, _ *http.Request) {
	out := []object{}
	for _, n := range s.nodes {
		out = append(out, n.object(true))
	}
	answer(w, http.StatusOK, object{"nodes": out})
}

// node finds the device of a request, or refuses with status and text.
func (s *Server) node(w http.ResponseWriter, r *http.Request, status, code int, text string) *node {
	id := r.PathValue("id")
	if i := slices.IndexFunc(s.nodes, func(n *node) bool { return strconv.Itoa(n.id) == id }); i >= 0 {
		return s.nodes[i]
	}
	refuse(w, status, code, strings.ReplaceAll(text, "%s", id))
	return nil
}

const gone = "node no longer exists in NodeStore: %s"

func changed(w http.ResponseWriter, n *node) {
	answer(w, http.StatusOK, object{"node": n.object(false)})
}

// keep answers a device that was changed. When the server cannot store it, it refuses the change with status and code,
// and goes by it.
func (s *Server) keep(w http.ResponseWriter, n *node, status, code int, doing string) {
	if s.disk != nil {
		refuse(w, status, code, doing+": "+noRoom)
		return
	}
	changed(w, n)
}

func (s *Server) deleteNode(w http.ResponseWriter, r *http.Request) {
	if n := s.node(w, r, http.StatusNotFound, 5, "node not found"); n != nil && !s.full(w) {
		s.nodes = slices.DeleteFunc(s.nodes, func(o *node) bool { return o == n })
		answer(w, http.StatusOK, object{})
	}
}

func (s *Server) renameNode(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	switch n := s.node(w, r, http.StatusInternalServerError, 2, gone); {
	case n == nil:
	case strings.Trim(name, "abcdefghijklmnopqrstuvwxyz0123456789-") != "":
		internal(w, fmt.Sprintf("renaming node: %q is not a valid DNS label", name))
	case slices.ContainsFunc(s.nodes, func(o *node) bool { return o != n && o.given == name }):
		internal(w, "node name is not unique: "+name)
	default:
		n.given = name
		s.keep(w, n, http.StatusInternalServerError, 2, "saving node")
	}
}

func (s *Server) setTags(w http.ResponseWriter, r *http.Request) {
	var in struct{ Tags []string }
	if !read(w, r, &in) {
		return
	}
	var policy struct{ TagOwners map[string]any }
	if plain, err := hujson.Standardize([]byte(s.policy)); err == nil {
		_ = json.Unmarshal(plain, &policy)
	}
	bad := slices.DeleteFunc(slices.Clone(in.Tags), func(tag string) bool { return policy.TagOwners[tag] != nil })
	switch n := s.node(w, r, http.StatusNotFound, 5, "node not found"); {
	case n == nil:
	case len(in.Tags) == 0:
		refuse(w, http.StatusBadRequest, 3, "cannot remove all tags from a node - tagged nodes must have at least one tag")
	case len(bad) > 0:
		refuse(w, http.StatusBadRequest, 3, fmt.Sprintf("requested tags %v are invalid or not permitted", bad))
	default:
		n.tags, n.user = slices.Compact(slices.Sorted(slices.Values(in.Tags))), nil
		s.keep(w, n, http.StatusBadRequest, 3, "saving node")
	}
}

func (s *Server) setRoutes(w http.ResponseWriter, r *http.Request) {
	var in struct{ Routes []string }
	if !read(w, r, &in) {
		return
	}
	var approved []netip.Prefix
	for _, route := range in.Routes {
		p, err := netip.ParsePrefix(route)
		switch {
		case err != nil:
			internal(w, "parsing route: "+err.Error())
			return
		case p.Bits() == 0:
			approved = append(approved, netip.MustParsePrefix("0.0.0.0/0"), netip.MustParsePrefix("::/0"))
		default:
			approved = append(approved, p)
		}
	}
	if n := s.node(w, r, http.StatusBadRequest, 3, gone); n != nil {
		slices.SortFunc(approved, netip.Prefix.Compare)
		n.approved = nil
		for _, p := range slices.Compact(approved) {
			n.approved = append(n.approved, p.String())
		}
		s.keep(w, n, http.StatusBadRequest, 3, "saving node")
	}
}

// expire reads the address alone, as the server does: what a body says is ignored, and the device expires now.
func (s *Server) expire(w http.ResponseWriter, r *http.Request) {
	never, at := r.URL.Query().Get("disableExpiry") == "true", time.Now()
	if v := r.URL.Query().Get("expiry"); v != "" {
		t, err := time.Parse(time.RFC3339Nano, v)
		if err != nil || never {
			refuse(w, http.StatusBadRequest, 3, "cannot set both disable_expiry and expiry")
			return
		}
		at = t
	}
	if n := s.node(w, r, http.StatusInternalServerError, 2, gone); n != nil {
		n.expires = &at
		if never {
			n.expires = nil
		}
		s.keep(w, n, http.StatusInternalServerError, 2, "setting node expiry in database")
	}
}

// wait has a device wait for its admission, as one does that signs in without a key.
func (s *Server) wait(w http.ResponseWriter, r *http.Request) {
	var in struct {
		User, Key, Name string
		Routes          []string
	}
	if !read(w, r, &in) {
		return
	}
	if s.userNamed(in.User) == nil {
		internal(w, "user not found")
		return
	}
	n := &node{name: in.Name}
	s.waiting[in.Key] = n
	changed(w, n)
}

func (s *Server) register(w http.ResponseWriter, r *http.Request) {
	var in struct{ AuthID, User string }
	if !read(w, r, &in) {
		return
	}
	u, n := s.userNamed(in.User), s.waiting[in.AuthID]
	switch {
	case !strings.HasPrefix(in.AuthID, "hskey-authreq-"):
		internal(w, `auth ID has invalid prefix: expected prefix "hskey-authreq-"`)
	case u == nil:
		internal(w, "looking up user: user not found")
	case n == nil:
		internal(w, "node not found in registration cache")
	case n.id != 0 && (n.user == u || len(n.tags) > 0) && s.disk != nil:
		n.key, n.expires, n.tags, n.user = "nodekey:"+random(32), nil, nil, u
		internal(w, "saving node: "+noRoom)
	case s.full(w):
	default:
		delete(s.waiting, in.AuthID)
		switch {
		case n.id != 0 && (n.user == u || len(n.tags) > 0):
			n.key, n.expires, n.tags, n.user = "nodekey:"+random(32), nil, nil, u
		case n.id != 0: // a device of somebody else is there twice from now on
			n = &node{name: n.name, user: u}
			s.admit(n)
		default:
			n.user = u
			s.admit(n)
		}
		changed(w, n)
	}
}

func (s *Server) listKeys(w http.ResponseWriter, _ *http.Request) {
	out := []object{}
	for _, k := range s.keys {
		out = append(out, k.object("***"))
	}
	answer(w, http.StatusOK, object{"preAuthKeys": out})
}

func (s *Server) createKey(w http.ResponseWriter, r *http.Request) {
	var in struct {
		User                string
		Reusable, Ephemeral bool
		Expiration          time.Time
		ACLTags             []string
	}
	if !read(w, r, &in) {
		return
	}
	_, u := s.userWith(in.User)
	switch {
	case in.User != "" && u == nil:
		internal(w, "user not found")
	case u == nil && len(in.ACLTags) == 0:
		internal(w, "auth-key must be either tagged or owned by user")
	case s.full(w):
	default:
		k := &joinKey{id: s.next("key"), prefix: random(6), user: u, tags: in.ACLTags, reusable: in.Reusable, ephemeral: in.Ephemeral,
			expires: in.Expiration, created: time.Now()}
		s.keys = append(s.keys, k)
		answer(w, http.StatusOK, object{"preAuthKey": k.object(random(32))})
	}
}

func (s *Server) deleteKey(w http.ResponseWriter, r *http.Request) {
	if s.full(w) {
		return
	}
	id := r.URL.Query().Get("id")
	s.keys = slices.DeleteFunc(s.keys, func(k *joinKey) bool { return strconv.Itoa(k.id) == id })
	answer(w, http.StatusOK, object{})
}

func (s *Server) policyObject() object {
	return object{"policy": s.policy, "updatedAt": stamp(&s.stored)}
}

func (s *Server) getPolicy(w http.ResponseWriter, _ *http.Request) {
	if s.policy == "" {
		internal(w, "loading ACL from database: acl policy not found")
		return
	}
	answer(w, http.StatusOK, s.policyObject())
}

// sections are those of a policy that the server knows.
var sections = []string{"groups", "hosts", "tagOwners", "acls", "grants", "nodeAttrs", "autoApprovers", "ssh", "tests", "sshTests", "randomizeClientPort"}

// fault says what is wrong with a policy, as far as this server judges one.
func fault(text string) string {
	plain, err := hujson.Standardize([]byte(text))
	if err != nil {
		return "parsing policy: " + err.Error()
	}
	var doc map[string]any
	if err := json.Unmarshal(plain, &doc); err != nil {
		return "parsing policy: " + err.Error()
	}
	for name := range doc {
		if !slices.Contains(sections, name) {
			return fmt.Sprintf("parsing policy: unknown field: %q", name)
		}
	}
	return ""
}

func (s *Server) checkPolicy(w http.ResponseWriter, r *http.Request) {
	var in struct{ Policy string }
	if !read(w, r, &in) {
		return
	}
	if f := fault(in.Policy); f != "" {
		refuse(w, http.StatusBadRequest, 3, f)
		return
	}
	answer(w, http.StatusOK, object{})
}

func (s *Server) setPolicy(w http.ResponseWriter, r *http.Request) {
	var in struct{ Policy string }
	if !read(w, r, &in) {
		return
	}
	if f := fault(in.Policy); f != "" {
		internal(w, "setting policy: "+f)
		return
	}
	s.inUse = in.Policy
	if s.refusal != "" {
		internal(w, "verifying SSH rules: "+s.refusal)
		s.refusal = ""
		return
	}
	if s.full(w) {
		return
	}
	s.policy, s.stored = in.Policy, time.Now()
	answer(w, http.StatusOK, s.policyObject())
}
