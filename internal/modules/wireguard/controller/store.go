package controller

import (
	"context"
	"database/sql"
	"encoding"
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"time"

	"github.com/darkraise/darkpanel/internal/controller/coreactions"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
)

// querier reads, in a transaction or outside of one.
type querier = coreactions.GroupQuerier

// host is a host of the fleet, as far as its networks are concerned.
type host struct {
	id, name   string
	local      bool // the controller runs on it
	state      string
	enrolledAt time.Time
	lastSeen   time.Time
	module     string // mesh.MemberOld or mesh.MemberOff when it cannot be asked, else empty
	noFirewall bool   // the firewall module is off there
	agent      netip.Addr
	online     bool
	silence    error // why it did not say what it holds when it was asked last, though it is online
}

// needs is mesh.MemberOld or mesh.MemberOff for a host that knows or runs no
// networks, else empty.
func (h host) needs() string {
	if tooOld(h.silence) {
		return mesh.MemberOld
	}
	return h.module
}

// tooOld reports whether err is that of an agent which has to be updated. The
// module of a host that is asked was on, so its agent lacks the question when
// that is unavailable.
func tooOld(err error) bool {
	code := errcode.From(err).Code
	return code == errcode.HostVersionUnsupported || code == errcode.ModuleUnavailable
}

// silent is why h, which is connected, does not say what it holds.
func (h host) silent() string {
	if h.silence == nil || h.needs() != "" {
		return ""
	}
	why := failureOf(h.silence)
	if why.Code == errcode.Internal { // an agent sends no more than that
		return why.Detail + "; the log of its agent says more"
	}
	return why.Detail
}

// revoked reports whether the networks drop h. The controller's own host is
// only revoked until its agent is enrolled again, and other agents may need its
// networks meanwhile.
func (h host) revoked() bool { return h.state == core.HostRevoked && !h.local }

// network is a private network with all that belongs to it.
type network struct {
	id, name               string
	addresses              netip.Prefix // its range
	port                   uint16
	mtu                    int
	hostsOpen, devicesOpen bool
	lastHost, lastDevice   netip.Addr
	createdAt              time.Time

	members []*member // by the name of the host
	devices []*device // by name
}

// member is a host in a network: what is wanted, how far that went, and what
// the host said last.
type member struct {
	host
	address       netip.Addr
	port          uint16
	endpoint      netip.AddrPort // not valid for a host that only connects to the others
	endpointSince time.Time
	publicKey     string
	keySince      time.Time
	renewFrom     string // the key that it has to replace
	retired       []string
	confirmed     string
	tried         string
	rulesPlaced   []string
	pushError     failure // of its interface
	rulesError    failure // of its firewall rules
	keyError      failure // counts the keys that it had to make although the others knew a good one
	cutError      failure // counts how often it had a peer again that it had let go of
	pushedAt      time.Time
	observed      observation
	observedAt    time.Time
	createdAt     time.Time
}

// failure is why a host did not take a change, how often in a row, and when it
// is told again. Without a code it took the change and had to be told again all
// the same.
type failure struct {
	Code    errcode.Code `json:"code"`
	Detail  string       `json:"detail"`
	Count   int          `json:"count"`
	RetryAt time.Time    `json:"retryAt,omitzero"`
}

// observation is what a host said about a network, with the times of the
// controller's clock.
type observation struct {
	Addresses []mesh.HostAddress `json:"addresses"`
	Families  []string           `json:"families"`
	Docker    string             `json:"docker"`
	Firewall  mesh.FirewallState `json:"firewall"`
	// Status is without its peers, which are in Peers; nil when the host does
	// not hold the network.
	Status *mesh.NetworkStatus `json:"status"`
	Peers  []observedPeer      `json:"peers"`
	// Strays are the ids of the firewall rules that an earlier network of the
	// same name left behind.
	Strays         []string `json:"strays"`
	ControllerPath bool     `json:"controllerPath"` // its agent reached the controller through the network
}

// observedPeer is a peer of an observation.
type observedPeer struct {
	PublicKey string         `json:"publicKey"`
	Endpoint  netip.AddrPort `json:"endpoint"`
	Handshake int64          `json:"handshake"` // Unix seconds, 0 for none
	Heard     int64          `json:"heard"`     // when the bytes received from it last became more
	RX        uint64         `json:"rx"`
	TX        uint64         `json:"tx"`
}

// status is what the host said about the network itself.
func (o observation) status() mesh.NetworkStatus {
	if o.Status == nil {
		return mesh.NetworkStatus{}
	}
	return *o.Status
}

// peer is the peer that has key, empty when the host has none.
func (o observation) peer(key string) observedPeer {
	i := slices.IndexFunc(o.Peers, func(p observedPeer) bool { return p.PublicKey == key })
	if i < 0 || key == "" {
		return observedPeer{}
	}
	return o.Peers[i]
}

// device is a phone or another machine without an agent.
type device struct {
	name      string
	address   netip.Addr
	publicKey string
	removedAt time.Time // set while a host may still let it in
	createdAt time.Time
	hosts     map[string]time.Time // by the id of the host, when their last session began
}

func (d *device) removed() bool { return !d.removedAt.IsZero() }

// removal is a network that a host still has to take down.
type removal struct {
	host
	network   string // its id
	name      string
	keys      []string // that the host had there
	failure   failure
	createdAt time.Time
}

// fleet is what the database holds of the hosts, of the networks that were
// asked for, and of the removals.
type fleet struct {
	hosts    []host     // by name
	networks []*network // by name
	removals []removal  // by the name of the network, then of the host
}

// everything is the condition of read for all networks.
const everything = "TRUE"

// read loads the hosts, the removals and the networks n that condition
// selects.
func read(ctx context.Context, q querier, condition string, args ...any) (*fleet, error) {
	f := &fleet{}
	chosen := ` IN (SELECT n.id FROM wireguard_networks n WHERE ` + condition + `)`
	byID := map[string]*network{}
	for _, part := range []struct {
		what, query string
		args        []any
		scan        func(row *sql.Rows) error
	}{
		{"the hosts", `SELECT h.id, h.name, h.is_local, h.state, h.enrolled_at, h.last_seen_at,
				w.host_id IS NULL OR w.reason IS ?, coalesce(w.enabled AND w.available, 0), coalesce(f.enabled AND f.available, 0)
			FROM core_hosts h
			LEFT JOIN core_module_state w ON w.host_id = h.id AND w.module_id = ?
			LEFT JOIN core_module_state f ON f.host_id = h.id AND f.module_id = 'firewall'
			ORDER BY h.name`, []any{coreactions.ReasonNotReported, moduleID}, func(row *sql.Rows) error {
			var h host
			var unknown, on, firewall bool
			err := row.Scan(&h.id, &h.name, &h.local, &h.state, stamp{&h.enrolledAt}, stamp{&h.lastSeen}, &unknown, &on, &firewall)
			switch {
			case unknown:
				h.module = mesh.MemberOld
			case !on:
				h.module = mesh.MemberOff
			}
			h.noFirewall = !firewall
			h.agent, h.online, h.silence = sessionOf(h.id)
			f.hosts = append(f.hosts, h)
			return err
		}},
		{"the networks", `SELECT n.id, n.name, n.range, n.port, n.mtu, n.hosts_open, n.devices_open, n.last_host, n.last_device, n.created_at
			FROM wireguard_networks n WHERE ` + condition + ` ORDER BY n.name`, args, func(row *sql.Rows) error {
			n := &network{}
			err := row.Scan(&n.id, &n.name, text{&n.addresses}, &n.port, &n.mtu, &n.hostsOpen, &n.devicesOpen, text{&n.lastHost}, text{&n.lastDevice}, seconds{&n.createdAt})
			f.networks, byID[n.id] = append(f.networks, n), n
			return err
		}},
		{"the hosts of the networks", `SELECT m.network_id, m.host_id, m.address, m.port, m.endpoint, m.endpoint_since, coalesce(m.public_key, ''), m.key_since,
				coalesce(m.renew_from, ''), m.retired, m.confirmed, m.tried, m.rules_placed, m.push_error, m.rules_error, m.key_error, m.cut_error,
				m.pushed_at, m.observed, m.observed_at, m.created_at
			FROM wireguard_members m JOIN core_hosts h ON h.id = m.host_id WHERE m.network_id` + chosen + ` ORDER BY h.name`, args, func(row *sql.Rows) error {
			m := &member{}
			var in, id string
			err := row.Scan(&in, &id, text{&m.address}, &m.port, text{&m.endpoint}, seconds{&m.endpointSince}, &m.publicKey, seconds{&m.keySince},
				&m.renewFrom, document{&m.retired}, &m.confirmed, &m.tried, document{&m.rulesPlaced}, document{&m.pushError}, document{&m.rulesError},
				document{&m.keyError}, document{&m.cutError}, seconds{&m.pushedAt}, document{&m.observed}, seconds{&m.observedAt}, seconds{&m.createdAt})
			// A network or host that was added between two of these reads is left out.
			h, known := f.host(id)
			if n := byID[in]; n != nil && known {
				m.host = h
				n.members = append(n.members, m)
			}
			return err
		}},
		{"the devices", `SELECT d.network_id, d.name, d.address, d.public_key, d.removed_at, d.created_at
			FROM wireguard_devices d WHERE d.network_id` + chosen + ` ORDER BY d.name`, args, func(row *sql.Rows) error {
			d := &device{hosts: map[string]time.Time{}}
			var in string
			err := row.Scan(&in, &d.name, text{&d.address}, &d.publicKey, seconds{&d.removedAt}, seconds{&d.createdAt})
			if n := byID[in]; n != nil {
				n.devices = append(n.devices, d)
			}
			return err
		}},
		{"the hosts of the devices", `SELECT a.network_id, a.name, a.host_id, a.seen_at FROM wireguard_device_hosts a WHERE a.network_id` + chosen, args, func(row *sql.Rows) error {
			var in, name, id string
			var seen time.Time
			err := row.Scan(&in, &name, &id, seconds{&seen})
			if n := byID[in]; n != nil {
				if d := n.device(name); d != nil {
					d.hosts[id] = seen
				}
			}
			return err
		}},
		{"what hosts still have to take down", `SELECT r.host_id, r.network_id, r.name, r.keys, r.error, r.created_at
			FROM wireguard_removals r JOIN core_hosts h ON h.id = r.host_id ORDER BY r.name, h.name`, nil, func(row *sql.Rows) error {
			var r removal
			var id string
			err := row.Scan(&id, &r.network, &r.name, document{&r.keys}, document{&r.failure}, seconds{&r.createdAt})
			if h, ok := f.host(id); ok {
				r.host = h
				f.removals = append(f.removals, r)
			}
			return err
		}},
	} {
		if err := each(ctx, q, part.query, part.args, part.scan); err != nil {
			return nil, fmt.Errorf("wireguard: read %s: %w", part.what, err)
		}
	}
	return f, nil
}

func each(ctx context.Context, q querier, query string, args []any, scan func(row *sql.Rows) error) error {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

// Columns of a type that database/sql does not read by itself. An empty one
// leaves its value as it is.
type (
	stamp    struct{ into *time.Time } // RFC 3339, as the core tables have it
	seconds  struct{ into *time.Time } // Unix seconds
	text     struct{ into encoding.TextUnmarshaler }
	document struct{ into any } // JSON
)

func (c stamp) Scan(v any) (err error) {
	if s, _ := v.(string); s != "" {
		*c.into, err = time.Parse(time.RFC3339, s)
	}
	return err
}

func (c seconds) Scan(v any) error {
	if n, _ := v.(int64); n != 0 {
		*c.into = time.Unix(n, 0).UTC()
	}
	return nil
}

func (c text) Scan(v any) error {
	s, _ := v.(string)
	return c.into.UnmarshalText([]byte(s))
}

func (c document) Scan(v any) error {
	if s, _ := v.(string); s != "" {
		return json.Unmarshal([]byte(s), c.into)
	}
	return nil
}

// unix is t as the tables have it.
func unix(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

// addressText is an address as the tables have it, empty for none.
func addressText(a netip.AddrPort) string {
	if !a.IsValid() {
		return ""
	}
	return a.String()
}

func (f *fleet) host(id string) (host, bool) {
	i := slices.IndexFunc(f.hosts, func(h host) bool { return h.id == id })
	if i < 0 {
		return host{}, false
	}
	return f.hosts[i], true
}

// network is the one with that name, or nil.
func (f *fleet) network(name string) *network {
	i := slices.IndexFunc(f.networks, func(n *network) bool { return n.name == name })
	if i < 0 {
		return nil
	}
	return f.networks[i]
}

// of are the networks that the host with that id is in.
func (f *fleet) of(hostID string) []*network {
	return slices.DeleteFunc(slices.Clone(f.networks), func(n *network) bool { return n.member(hostID) == nil })
}

// stillDrops reports whether the host with that id has yet to drop another
// network of the name of n, which was deleted.
func (f *fleet) stillDrops(hostID string, n *network) bool {
	return slices.ContainsFunc(f.removals, func(r removal) bool { return r.id == hostID && r.name == n.name && r.network != n.id })
}

// ranges are those of all networks, by name.
func (f *fleet) ranges() map[string]netip.Prefix {
	out := map[string]netip.Prefix{}
	for _, n := range f.networks {
		out[n.name] = n.addresses
	}
	return out
}

// find reads the hosts and the network with that name.
func find(ctx context.Context, q querier, name string) (*fleet, *network, error) {
	f, err := read(ctx, q, "n.name = ?", name)
	if err != nil {
		return nil, nil, err
	}
	if len(f.networks) == 0 {
		return nil, nil, errcode.New(errcode.NotFound, fmt.Sprintf("there is no network %s", name))
	}
	return f, f.networks[0], nil
}

// member is the host with that id, or nil when it is not in n.
func (n *network) member(id string) *member {
	i := slices.IndexFunc(n.members, func(m *member) bool { return m.id == id })
	if i < 0 {
		return nil
	}
	return n.members[i]
}

// findMember is member for one that has to be there.
func (n *network) findMember(f *fleet, id string) (*member, error) {
	if m := n.member(id); m != nil {
		return m, nil
	}
	if h, ok := f.host(id); ok {
		return nil, errcode.New(errcode.NotFound, fmt.Sprintf("%s is not in the network %s", h.name, n.name))
	}
	return nil, errcode.New(errcode.NotFound, "no host "+id)
}

// local is the controller's own host, or nil when it is not in n.
func (n *network) local() *member {
	i := slices.IndexFunc(n.members, func(m *member) bool { return m.local })
	if i < 0 {
		return nil
	}
	return n.members[i]
}

// device is the one with that name, or nil.
func (n *network) device(name string) *device {
	i := slices.IndexFunc(n.devices, func(d *device) bool { return d.name == name })
	if i < 0 {
		return nil
	}
	return n.devices[i]
}

// devicesOf are the names of the devices that are attached to the host with
// that id, and of those among them that have no other.
func (n *network) devicesOf(id string) (all, last []string) {
	for _, d := range n.devices {
		if _, ok := d.hosts[id]; ok && !d.removed() {
			all = append(all, d.name)
			if len(d.hosts) == 1 {
				last = append(last, d.name)
			}
		}
	}
	return all, last
}

// hadKey names the host or device of n that has key or had it, and is empty for
// none. A key that anybody else has used is never taken again.
func (n *network) hadKey(key string) string {
	for _, m := range n.members {
		if m.publicKey == key || m.renewFrom == key || slices.Contains(m.retired, key) {
			return m.name
		}
	}
	for _, d := range n.devices {
		if d.publicKey == key {
			return d.name
		}
	}
	return ""
}

// names are those of hosts, in their order.
func names[H interface{ title() string }](hosts []H) []string {
	out := make([]string, len(hosts))
	for i, h := range hosts {
		out[i] = h.title()
	}
	return out
}

func (h host) title() string { return h.name }

func insertMember(ctx context.Context, tx *sql.Tx, networkID string, m *member, now time.Time) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO wireguard_members (network_id, host_id, address, port, endpoint, endpoint_since, retired, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, networkID, m.id, m.address.String(), m.port, addressText(m.endpoint), now.Unix(), list(m.retired), now.Unix())
	if err != nil {
		return fmt.Errorf("wireguard: add %s: %w", m.name, err)
	}
	return nil
}

// insertRemoval notes that a host has to take a network down, in which it had
// these keys, unless that is noted already.
func insertRemoval(ctx context.Context, tx *sql.Tx, hostID, networkID, name string, keys []string, now time.Time) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO wireguard_removals (host_id, network_id, name, keys, created_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT DO NOTHING`, hostID, networkID, name, list(keys), now.Unix())
	if err != nil {
		return fmt.Errorf("wireguard: note a removal: %w", err)
	}
	return nil
}

func insertDevice(ctx context.Context, tx *sql.Tx, networkID string, d *device) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO wireguard_devices (network_id, name, address, public_key, created_at) VALUES (?, ?, ?, ?, ?)`,
		networkID, d.name, d.address.String(), d.publicKey, unix(d.createdAt))
	for id, seen := range d.hosts {
		if err == nil {
			_, err = tx.ExecContext(ctx, `INSERT INTO wireguard_device_hosts (network_id, name, host_id, seen_at) VALUES (?, ?, ?, ?)`,
				networkID, d.name, id, unix(seen))
		}
	}
	if err != nil {
		return fmt.Errorf("wireguard: add the device %s: %w", d.name, err)
	}
	return nil
}
