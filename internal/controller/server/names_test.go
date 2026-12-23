package server

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/controller/dispatch"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/modules"
)

// nmOnline is a core.HostDirectory: a host it holds has a live session, whose
// agent answers with the host's error, and every other host is offline.
type nmOnline map[string]error

func (o nmOnline) Agent(_ context.Context, hostID string) (core.AgentClient, error) {
	err, ok := o[hostID]
	if !ok {
		err = errcode.New(errcode.HostOffline, "host "+hostID+" is offline")
	}
	return nil, err
}

// nmModule is a module that uses names.
type nmModule struct {
	id    string
	names []core.UsedName
	err   error
}

func (m nmModule) Manifest() core.Manifest { return core.Manifest{ID: m.id, Version: 1} }

func (m nmModule) NamesInUse(context.Context, *store.DB) ([]core.UsedName, error) {
	return m.names, m.err
}

// nmDB is the controller database of a server that has stopped, so that no
// service of a module changes a test's rows.
func nmDB(t *testing.T) *store.DB {
	t.Helper()
	opts := testOptions(t)
	s, err := Start(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	return openDB(t, opts.Paths.ControllerDB())
}

// nmExec changes a controller database.
func nmExec(t *testing.T, db *store.DB, query string, args ...any) {
	t.Helper()
	err := db.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(query, args...)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// nmHost adds a host in state whose agent last said that it dials address,
// "" when it said nothing.
func nmHost(t *testing.T, db *store.DB, name, state, address string) {
	t.Helper()
	nmExec(t, db, `INSERT INTO core_hosts (id, name, is_local, state, controller_address, created_at) VALUES (?, ?, 0, ?, nullif(?, ''), ?)`,
		"id-"+name, name, state, address, t0.Format(timeFormat))
}

// nmPanelRow stores a live exposure of the panel on host 01J.
const nmPanelRow = `INSERT INTO panel_exposures
	(id, via, hostname, host_id, subnet, gateway, proxy, port, listener_id, rule_id, state, created_at, updated_at) VALUES
	('c1', 'npm', 'panel.example.com', '01J', '172.31.255.248/29', '172.31.255.249', '172.31.255.250', 9443, 'l1', 'r1', 'open',
	 '2026-10-18T12:00:00.000000000Z', '2026-10-18T12:00:00.000000000Z')`

const (
	nmDialAdvice  = "enroll them again with another controller address first; to move the controller, change the record on the restored one or at Cloudflare"
	nmDialAdvice1 = "enroll it again with another controller address first; to move the controller, change the record on the restored one or at Cloudflare"
)

func TestNamesInUse(t *testing.T) {
	const enrolled, name = core.HostEnrolled, "agents.example.com"
	type host struct{ name, state, address string }
	agents := func(user, advice string, idle bool) core.UsedName {
		return core.UsedName{Name: name, User: user, Direct: true, Idle: idle, Advice: advice, Source: "core"}
	}
	newAgents := func(user, advice string) core.UsedName {
		return core.UsedName{Name: "new.example.com", User: user, Direct: true, Idle: advice == "", Advice: advice, Source: "core"}
	}
	headscale := func(label, host string, idle bool) core.UsedName {
		return core.UsedName{Name: label + ".example.com", User: "the Headscale server of " + host, Direct: true, Idle: idle, Page: "/headscale/id-" + host,
			PageTitle: "Headscale", Advice: core.AdviceNewAddress, Source: "headscale"}
	}
	tests := []struct {
		name      string
		hosts     []host
		online    nmOnline
		advertise string
		modules   []core.Module
		rows      []string // statements that fill the modules' tables
		want      core.UsedNames
	}{
		{name: "nothing", want: core.UsedNames{}},
		{
			name:   "one agent",
			hosts:  []host{{"vps-1", enrolled, name + ":7443"}},
			online: nmOnline{"id-vps-1": nil},
			want:   core.UsedNames{Names: []core.UsedName{agents("the agent of vps-1", nmDialAdvice1, false)}},
		},
		{
			name:   "two agents, one offline, spelled in two ways",
			hosts:  []host{{"vps-1", enrolled, name + ":7443"}, {"db-1", enrolled, "Agents.Example.COM.:8443"}},
			online: nmOnline{"id-vps-1": nil},
			want:   core.UsedNames{Names: []core.UsedName{agents("the agents of db-1 and vps-1", nmDialAdvice, false)}},
		},
		{
			name: "seven agents",
			hosts: []host{{"a", enrolled, name + ":7443"}, {"b", enrolled, name + ":7443"}, {"c", enrolled, name + ":7443"},
				{"d", enrolled, name + ":7443"}, {"e", enrolled, name + ":7443"}, {"f", enrolled, name + ":7443"}, {"g", enrolled, name + ":7443"}},
			online: nmOnline{"id-g": nil},
			want:   core.UsedNames{Names: []core.UsedName{agents("the agents of a, b, c and 4 more", nmDialAdvice, false)}},
		},
		{
			name:  "offline agents only",
			hosts: []host{{"a", enrolled, name + ":7443"}, {"b", enrolled, name + ":7443"}, {"c", enrolled, name + ":7443"}},
			want:  core.UsedNames{Names: []core.UsedName{agents("the agents of a, b and c", nmDialAdvice, true)}},
		},
		{
			name:   "an agent with a session that does not answer",
			hosts:  []host{{"vps-1", enrolled, name + ":7443"}},
			online: nmOnline{"id-vps-1": errors.New("no answer")},
			want:   core.UsedNames{Names: []core.UsedName{agents("the agent of vps-1", nmDialAdvice1, false)}},
		},
		{
			name: "no names",
			hosts: []host{{"v4", enrolled, "203.0.113.10:7443"}, {"v6", enrolled, "[2001:db8::1]:7443"}, {"spaces", enrolled, "www example.com:7443"},
				{"wildcard", enrolled, "*.example.com:7443"}, {"portless", enrolled, "www.example.com"},
				{"pending", core.HostPending, "www.example.com:7443"}, {"revoked", core.HostRevoked, "www.example.com:7443"}},
			advertise: "198.51.100.7:7443",
			want:      core.UsedNames{},
		},
		{
			name:      "the advertised name",
			advertise: "New.Example.com:7443",
			want:      core.UsedNames{Names: []core.UsedName{newAgents("new agents", "")}},
		},
		{
			name:      "silent hosts that are offline",
			hosts:     []host{{"vps-1", enrolled, ""}, {"new-1", core.HostPending, ""}},
			advertise: "new.example.com:7443",
			want:      core.UsedNames{Names: []core.UsedName{newAgents("new agents", "")}, Silent: []string{"vps-1"}},
		},
		{
			name:      "one silent host is connected",
			hosts:     []host{{"vps-1", enrolled, ""}, {"db-1", enrolled, ""}},
			online:    nmOnline{"id-vps-1": nil},
			advertise: "new.example.com:7443",
			want: core.UsedNames{Silent: []string{"db-1", "vps-1"}, Names: []core.UsedName{
				newAgents("new agents and perhaps vps-1", "update its agent first, so that it says which address it dials")}},
		},
		{
			name:      "several silent hosts are connected",
			hosts:     []host{{"vps-1", enrolled, ""}, {"db-1", enrolled, ""}},
			online:    nmOnline{"id-vps-1": nil, "id-db-1": nil},
			advertise: "new.example.com:7443",
			want: core.UsedNames{Silent: []string{"db-1", "vps-1"}, Names: []core.UsedName{
				newAgents("new agents and perhaps db-1 and vps-1", "update their agents first, so that they say which address they dial")}},
		},
		{
			name: "modules",
			modules: []core.Module{
				nmModule{id: "one", names: []core.UsedName{
					{Name: "One.example.com.", User: "one", Direct: true, Idle: true, Page: "/one", PageTitle: "One", Advice: "wait"},
					{Name: "203.0.113.10", User: "one"}, {Name: "not a name", User: "one"},
				}},
				nmModule{id: "two", names: []core.UsedName{{Name: "two.example.com", User: "two", Source: "one"}}},
			},
			want: core.UsedNames{Names: []core.UsedName{
				{Name: "one.example.com", User: "one", Direct: true, Idle: true, Page: "/one", PageTitle: "One", Advice: "wait", Source: "one"},
				{Name: "two.example.com", User: "two", Source: "two"},
			}},
		},
		{
			name:    "DERP and the panel",
			hosts:   []host{{"vps-1", enrolled, "203.0.113.10:7443"}, {"db-1", enrolled, "203.0.113.10:7443"}},
			modules: modules.All(),
			rows: []string{
				`INSERT INTO derp_servers (host_id, mode, host_name, derper_version, unit_active, checked_at) VALUES
				 ('id-vps-1', 'letsencrypt', 'derp.example.com', 'v1', 1, '2026-10-18T12:00:00.000000000Z'),
				 ('id-db-1', 'ip', '203.0.113.20', 'v1', 1, '2026-10-18T12:00:00.000000000Z')`,
				nmPanelRow,
			},
			want: core.UsedNames{Names: []core.UsedName{
				{Name: "derp.example.com", User: "the DERP server of vps-1", Direct: true, Page: "/derp", PageTitle: "DERP",
					Advice: core.AdviceNewAddress, Source: "derp"},
				{Name: "panel.example.com", User: "the panel", Page: "/hosts/01J/panel", PageTitle: "Panel exposure",
					Advice: core.AdviceNewAddress, Source: "panel"},
			}},
		},
		{
			name: "Headscale",
			hosts: []host{{"vps-1", enrolled, "203.0.113.10:7443"}, {"vps-2", enrolled, "203.0.113.10:7443"}, {"vps-3", enrolled, "203.0.113.10:7443"},
				{"vps-4", enrolled, "203.0.113.10:7443"}, {"vps-5", enrolled, "203.0.113.10:7443"}, {"vps-6", enrolled, "203.0.113.10:7443"},
				{"vps-7", core.HostRevoked, ""}, {"vps-8", enrolled, "203.0.113.10:7443"}, {"vps-9", enrolled, "203.0.113.10:7443"}},
			modules: modules.All(),
			rows: []string{
				`INSERT INTO headscale_servers (host_id, domain, public_state, kept_domain, checked_at, recorded) VALUES
				 ('id-vps-1', 'ok.example.com', 'ok', '', '2026-12-23T12:00:00.000000000Z', 1),
				 ('id-vps-2', 'dns.example.com', 'dns', '', '2026-12-23T12:00:00.000000000Z', 1),
				 ('id-vps-3', 'unreachable.example.com', 'unreachable', '', '2026-12-23T12:00:00.000000000Z', 1),
				 ('id-vps-4', 'other.example.com', 'other', '', '2026-12-23T12:00:00.000000000Z', 1),
				 ('id-vps-5', 'cloudflare.example.com', 'cloudflare', '', '2026-12-23T12:00:00.000000000Z', 1),
				 ('id-vps-6', 'upgrade.example.com', 'upgrade', '', '2026-12-23T12:00:00.000000000Z', 1),
				 ('id-vps-7', 'revoked.example.com', 'ok', '', '2026-12-23T12:00:00.000000000Z', 1),
				 ('id-vps-8', '', 'unknown', 'kept.example.com', '2026-12-23T12:00:00.000000000Z', 0),
				 ('id-vps-9', 'www.example.com', 'ok', '', '2026-12-23T12:00:00.000000000Z', 0)`, // which only its host tells of
			},
			want: core.UsedNames{Names: []core.UsedName{
				headscale("ok", "vps-1", false), headscale("dns", "vps-2", true), headscale("unreachable", "vps-3", true), headscale("other", "vps-4", true),
				headscale("cloudflare", "vps-5", true), headscale("upgrade", "vps-6", false), headscale("revoked", "vps-7", true),
			}},
		},
		{
			name: "modules that cannot be read",
			modules: []core.Module{
				nmModule{id: "derp", err: errors.New("no such table")},
				nmModule{id: "broken", names: []core.UsedName{{Name: "broken.example.com", User: "broken"}}},
				nmModule{id: "two", names: []core.UsedName{{Name: "two.example.com", User: "two"}}},
			},
			want: core.UsedNames{Names: []core.UsedName{{Name: "two.example.com", User: "two", Source: "two"}},
				Unread: []string{"the DERP module", "the broken module"}},
		},
	}
	db := nmDB(t)
	nmExec(t, db, `UPDATE core_hosts SET state = 'enrolled' WHERE is_local = 1`)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, table := range []string{"core_hosts WHERE is_local = 0", "derp_servers", "panel_exposures"} {
				nmExec(t, db, "DELETE FROM "+table)
			}
			for _, h := range tt.hosts {
				nmHost(t, db, h.name, h.state, h.address)
			}
			for _, row := range tt.rows {
				nmExec(t, db, row)
			}
			var log strings.Builder
			u := &usedNames{db: db, advertise: tt.advertise, modules: tt.modules, unmigrated: map[string]bool{"broken": true},
				hosts: tt.online, log: slog.New(slog.NewTextHandler(&log, nil))}
			if got := u.InUse(context.Background()); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("InUse =\n%+v\nwant\n%+v", got, tt.want)
			}
			if n := strings.Count(log.String(), "\n"); n != len(tt.want.Unread) {
				t.Errorf("%d lines in the log for %d sources that could not be read:\n%s", n, len(tt.want.Unread), log.String())
			}
		})
	}
}

// TestNamesUnread: a collector whose database does not answer knows no name,
// and says so for each source, so that nobody takes the names for unused.
func TestNamesUnread(t *testing.T) {
	s := start(t, testOptions(t))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got := s.engineConfig(s.registry).Base.Names.InUse(ctx)
	want := core.UsedNames{Unread: []string{"the fleet", "the DERP module", "the Headscale module", "the panel module"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("InUse = %+v, want %+v", got, want)
	}
}

// nmGreets is an agent that answers its greeting with the address it dials.
func nmGreets(host, address string) core.AgentClient {
	return &coretest.FakeAgent{HelloFunc: func(context.Context) (core.AgentHello, error) {
		return core.AgentHello{HostID: "id-" + host, ProtocolVersion: 1, ControllerAddress: address}, nil
	}}
}

// nmHangs is an agent that has a session and never answers its greeting.
func nmHangs() core.AgentClient {
	return &coretest.FakeAgent{HelloFunc: func(ctx context.Context) (core.AgentHello, error) {
		<-ctx.Done()
		return core.AgentHello{}, ctx.Err()
	}}
}

// nmCollector is the collector of a controller over its real host directory,
// in which the hosts of agents are connected and not greeted yet.
func nmCollector(t *testing.T, db *store.DB, agents map[string]core.AgentClient) *usedNames {
	t.Helper()
	reg, err := core.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	clients := dispatch.NewStaticClients()
	for host, agent := range agents {
		clients.Add("id-"+host, agent)
	}
	log := slog.New(slog.DiscardHandler)
	return &usedNames{db: db, advertise: "new.example.com:7443", modules: modules.All(), log: log,
		hosts: dispatch.NewHosts(dispatch.HostsConfig{DB: db, Registry: reg, Clients: clients, Clock: core.SystemClock{}, Log: log})}
}

// TestNamesOfAgentsJustConnected: what an agent says as it connects is in the
// first answer already, not what the controller knew of it before.
func TestNamesOfAgentsJustConnected(t *testing.T) {
	db := nmDB(t)
	nmHost(t, db, "vps-1", core.HostEnrolled, "old.example.com:7443")
	nmHost(t, db, "vps-2", core.HostEnrolled, "")
	nmHost(t, db, "vps-3", core.HostEnrolled, "third.example.com:7443")
	u := nmCollector(t, db, map[string]core.AgentClient{
		"vps-1": nmGreets("vps-1", "first.example.com:7443"),
		"vps-2": nmGreets("vps-2", "second.example.com:7443"),
		"vps-3": nmGreets("vps-3", ""),
	})
	name := func(name, user, advice string) core.UsedName {
		return core.UsedName{Name: name, User: user, Direct: true, Advice: advice, Source: "core"}
	}
	want := core.UsedNames{Silent: []string{"vps-3"}, Names: []core.UsedName{
		name("first.example.com", "the agent of vps-1", nmDialAdvice1),
		name("second.example.com", "the agent of vps-2", nmDialAdvice1),
		name("new.example.com", "new agents and perhaps vps-3", "update its agent first, so that it says which address it dials"),
	}}
	if got := u.InUse(context.Background()); !reflect.DeepEqual(got, want) {
		t.Errorf("InUse =\n%+v\nwant\n%+v", got, want)
	}
}

// TestNamesDespiteHungAgents: agents that do not answer their greeting are
// connected all the same, and together they leave a plan the time to read the
// rest.
func TestNamesDespiteHungAgents(t *testing.T) {
	db := nmDB(t)
	nmExec(t, db, nmPanelRow)
	agents := map[string]core.AgentClient{}
	for _, host := range []string{"a", "b", "c", "d", "e"} {
		nmHost(t, db, host, core.HostEnrolled, host+".example.com:7443")
		agents[host] = nmHangs()
	}
	nmHost(t, db, "f", core.HostEnrolled, "")
	agents["f"] = nmHangs()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second) // what a plan has
	defer cancel()
	got := nmCollector(t, db, agents).InUse(ctx)
	idle := map[string]bool{}
	for _, n := range got.Names {
		idle[n.Name] = n.Idle
	}
	want := map[string]bool{"a.example.com": false, "b.example.com": false, "c.example.com": false, "d.example.com": false,
		"e.example.com": false, "new.example.com": false, "panel.example.com": false}
	if !maps.Equal(idle, want) || len(got.Unread) != 0 || !slices.Equal(got.Silent, []string{"f"}) {
		t.Errorf("InUse = %+v, want the names %v in use, f silent and nothing unread", got, slices.Sorted(maps.Keys(want)))
	}
}

// nmCrowd is a core.HostDirectory that lets nobody go before release. It
// passes on until when each question may wait.
type nmCrowd struct {
	asked   chan time.Time
	release chan struct{}
}

func (c nmCrowd) Agent(ctx context.Context, hostID string) (core.AgentClient, error) {
	deadline, _ := ctx.Deadline()
	c.asked <- deadline
	select {
	case <-c.release:
	case <-ctx.Done():
	}
	return nil, errcode.New(errcode.HostOffline, "host "+hostID+" is offline")
}

// TestNamesAskHostsSideBySide: the hosts share one wait, and no more of them
// are asked at once than connectedParallel.
func TestNamesAskHostsSideBySide(t *testing.T) {
	hosts := make([]enrolledHost, connectedParallel+3)
	for i := range hosts {
		hosts[i].id = strconv.Itoa(i)
	}
	c := nmCrowd{asked: make(chan time.Time, len(hosts)), release: make(chan struct{})}
	offline := make(chan map[string]bool)
	go func() { offline <- (&usedNames{hosts: c}).offline(context.Background(), hosts) }()
	until := <-c.asked
	for range connectedParallel - 1 {
		if other := <-c.asked; !other.Equal(until) {
			t.Fatalf("one host may answer until %v and another until %v, want one wait for all", until, other)
		}
	}
	select {
	case <-c.asked:
		t.Errorf("more than %d hosts are asked at once", connectedParallel)
	case <-time.After(50 * time.Millisecond):
	}
	close(c.release)
	if got := <-offline; len(got) != len(hosts) {
		t.Errorf("%d of %d offline hosts are known to be offline: %v", len(got), len(hosts), got)
	}
}

// TestNamesOfAHostEnrolledAgain: what an agent dialled before says nothing of
// the address its host was enrolled with again. Until the agent has said that
// one, the host counts as one that has not.
func TestNamesOfAHostEnrolledAgain(t *testing.T) {
	opts := testOptions(t)
	opts.Clock = coretest.NewFakeClock(time.Now().UTC()) // certificates are checked against the real time
	s := start(t, opts)
	const id = "01J" // an id a certificate can carry
	nmHost(t, s.controllerDB, "vps-1", core.HostRevoked, "old.example.com:7443")
	nmExec(t, s.controllerDB, `UPDATE core_hosts SET id = ? WHERE name = 'vps-1'`, id)
	var token string
	err := s.controllerDB.Write(context.Background(), func(tx *sql.Tx) (err error) {
		token, _, err = s.authority.IssueToken(context.Background(), tx, id, s.AgentListeners()[0].Addr.String())
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	newFleetAgent(t, "0.2.0").enroll(token)
	got := s.engineConfig(s.registry).Base.Names.InUse(context.Background())
	if want := (core.UsedNames{Silent: []string{"vps-1"}}); !reflect.DeepEqual(got, want) {
		t.Errorf("InUse = %+v, want %+v", got, want)
	}
}
