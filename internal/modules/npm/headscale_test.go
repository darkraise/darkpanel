package npm

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"testing/fstest"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/core/schema"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/modules/npm/fake"
)

const (
	hsDomain  = "hs.example.com"
	hsNetwork = "darkpanel-headscale"
	hsAddress = "172.31.254.242"
)

// hsApply runs an action as a step of parent and returns its output.
func hsApply(t *testing.T, h *thHost, def core.ActionDef, change, parent string, in any) json.RawMessage {
	t.Helper()
	h.addChange(change, def.Spec.Name)
	raw := puJSON(t, in)
	if _, err := def.Handler.Plan(context.Background(), h.child("", parent), raw); err != nil {
		t.Fatalf("plan %s under %q: %v", def.Spec.Name, parent, err)
	}
	out, err := def.Handler.Apply(context.Background(), h.child(change, parent), raw)
	if err != nil {
		t.Fatalf("apply %s under %q: %v", def.Spec.Name, parent, err)
	}
	return out
}

func hsClaimed(t *testing.T, h *thHost) bool {
	t.Helper()
	_, ok, err := claimFind(context.Background(), h.db.Read(), hsNetwork, headscaleClaimant)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

func TestHeadscaleReserved(t *testing.T) {
	ctx := context.Background()
	for _, publisher := range []string{headscaleDeploy, headscaleOwner} {
		t.Run(publisher, func(t *testing.T) {
			h := newTHHost(t)
			h.deployed()
			h.docker.putNetwork(thNetwork(hsNetwork, thSubnet("172.31.254.240/28", "172.31.254.241")))
			h.docker.putContainer(thContainer(hsNetwork, thRunning, thEndpoint(hsNetwork, hsAddress)))
			n := h.nm()
			if name, err := ReservedFor(ctx, h.db, headscaleOwner); err != nil || name != "" {
				t.Fatalf("reserved before the publication: %q, %v", name, err)
			}

			attach := AttachInput{Network: hsNetwork, Claimant: headscaleClaimant, Target: hsNetwork}
			hsApply(t, h, n.networkAttach(), "c1", publisher, attach)
			var cert CertificateView
			if err := json.Unmarshal(hsApply(t, h, n.certificateRequest(), "c2", publisher, CertificateInput{Domains: []string{hsDomain}}), &cert); err != nil {
				t.Fatal(err)
			}
			host := ProxyHostInput{Domains: []string{hsDomain}, ForwardScheme: "http", ForwardHost: hsAddress, ForwardPort: 8080,
				CertificateID: cert.ID, SSLForced: true, HSTS: true}
			var view ProxyHostView
			if err := json.Unmarshal(hsApply(t, h, n.proxyhostAdd(), "c3", publisher, host), &view); err != nil {
				t.Fatal(err)
			}
			if view.Reserved != headscaleOwner {
				t.Errorf("the proxy host is reserved for %q, want %s", view.Reserved, headscaleOwner)
			}
			if name, err := ReservedFor(ctx, h.db, headscaleOwner); err != nil || name != hsDomain {
				t.Errorf("reserved for the server: %q, %v; want %s", name, err, hsDomain)
			}

			update := host
			update.ForwardHost = "198.51.100.66"
			h.addChange("c4", "npm.proxyhost.update")
			before := puHosts(t, h)
			for _, tc := range []struct {
				name string
				def  core.ActionDef
				in   any
			}{
				{"point the name at another server", n.proxyhostUpdate(), ProxyHostUpdateInput{ID: view.ID, ProxyHostInput: update}},
				{"remove the proxy host by its id", n.proxyhostRemove(), ProxyHostRemoveInput{ID: view.ID}},
				{"remove the proxy host by its name", n.proxyhostRemove(), ProxyHostRemoveInput{Domain: hsDomain}},
				{"remove the certificate", n.certificateRemove(), CertificateRemoveInput{ID: cert.ID}},
				{"release the claim", n.networkDetach(), DetachInput{Network: hsNetwork, Claimant: headscaleClaimant}},
				{"release every claim of the server", n.networkDetach(), DetachInput{Claimant: headscaleClaimant}},
				{"claim another network for the server", n.networkAttach(), AttachInput{Network: networkName, Claimant: headscaleClaimant}},
				{"turn WebSockets off", n.proxyhostWebsockets(), ProxyHostWebsocketsInput{Domain: hsDomain}},
				{"remove Nginx Proxy Manager", n.instanceRemove(), RemoveInput{}},
			} {
				for _, parent := range []string{"", "panel.exposure.remove", "npm.admin.unexpose"} {
					raw := puJSON(t, tc.in)
					_, planned := tc.def.Handler.Plan(ctx, h.child("", parent), raw)
					_, applied := tc.def.Handler.Apply(ctx, h.child("c4", parent), raw)
					for phase, err := range map[string]error{"plan": planned, "apply": applied} {
						if !core.IsDefinite(err) || errcode.From(err).Code != errcode.NPMReserved {
							t.Errorf("%s under %q, %s: %v, want a definite npm.reserved", tc.name, parent, phase, err)
						}
					}
				}
			}
			if after := puHosts(t, h); len(after) != 1 || !slices.Equal(after[0].DomainNames, before[0].DomainNames) || after[0].ForwardHost != hsAddress ||
				len(ceCerts(t, n, h.env(""))) != 1 || !hsClaimed(t, h) {
				t.Errorf("the refusals changed something: %+v", after)
			}

			websockets := n.proxyhostWebsockets()
			if core.RequiredScope(websockets.Spec) != core.ScopeAdmin {
				t.Errorf("WebSockets need the scope %s, want admin", core.RequiredScope(websockets.Spec))
			}
			hsApply(t, h, websockets, "c5", "", ProxyHostWebsocketsInput{Domain: hsDomain, Websockets: true})
			if !puHosts(t, h)[0].AllowWebsocketUpgrade {
				t.Error("an admin could not turn WebSockets on")
			}
			effects := puEffects(t, h)
			e := effects[len(effects)-1]
			e.UndoTo = &core.StateDoc{State: e.Before.State}
			if _, err := websockets.Handler.Inverse(ctx, h.env("c5"), e); err != nil || puHosts(t, h)[0].AllowWebsocketUpgrade {
				t.Errorf("the undo of turning WebSockets on: %v", err)
			}

			hsApply(t, h, n.proxyhostRemove(), "c6", headscaleRemoval, ProxyHostRemoveInput{Domain: hsDomain})
			hsApply(t, h, n.networkDetach(), "c7", headscaleRemoval, DetachInput{Claimant: headscaleClaimant})
			if name, err := ReservedFor(ctx, h.db, headscaleOwner); err != nil || name != "" || len(puHosts(t, h)) != 0 || hsClaimed(t, h) {
				t.Errorf("after the removal: reserved for %q (%v), %d proxy hosts, claimed %v; want nothing", name, err, len(puHosts(t, h)), hsClaimed(t, h))
			}
			// The certificate stays for the next time and is free.
			if len(ceCerts(t, n, h.env(""))) != 1 || puReserved(t, h, "certificate", cert.ID) {
				t.Error("want the certificate kept and no longer reserved")
			}
			if err := (instanceRemoveHandler{n: n}).checkReserved(ctx, h.env("")); err != nil {
				t.Errorf("Nginx Proxy Manager is still held: %v", err)
			}
		})
	}
}

// TestHeadscaleUnwinds: when a step of a deployment or a publication fails, what the steps before it made is taken back by
// their own undos, the last one first, and Nginx Proxy Manager is as it was. So it is when the last step was done as well.
func TestHeadscaleUnwinds(t *testing.T) {
	const attach, request, add = "npm.network.attach", "npm.certificate.request", "npm.proxyhost.add"
	for _, publisher := range []string{headscaleDeploy, headscaleOwner} {
		for _, fails := range []string{request, add, "nothing"} {
			t.Run(publisher+" where "+fails+" fails", func(t *testing.T) {
				ctx := t.Context()
				h := newTHHost(t)
				h.deployed()
				network := thNetwork(hsNetwork, thSubnet("172.31.254.240/28", "172.31.254.241"))
				h.docker.putNetwork(network)
				h.docker.putContainer(thContainer(hsNetwork, thRunning, thEndpoint(hsNetwork, hsAddress)))
				h.npm.SetClock(h.clock.Now)
				switch fails {
				case request:
					h.npm.Fail(http.MethodPost, "/api/nginx/certificates", fake.Fault{Status: 500, Body: `{"error":{"code":500,"message":"Internal Error"}}`})
				case add:
					h.npm.Fail(http.MethodPost, "/api/nginx/proxy-hosts", fake.Fault{Status: 400, Body: `{"error":{"code":400,"message":"no"}}`})
				}
				n := h.nm()
				reg, err := core.NewRegistry(module{n: n})
				if err != nil {
					t.Fatal(err)
				}
				eng, err := lifecycle.New(lifecycle.Config{Side: core.SideAgent, Registry: reg, Validator: schema.NewValidator(),
					Journal: &coretest.MemJournal{}, Redact: schema.Redact, Base: h.env("")})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(eng.Close)
				settled := func(v core.ChangeView, err error) core.ChangeView {
					t.Helper()
					for deadline := time.Now().Add(10 * time.Second); err == nil && (v.State == core.StateApplying || v.State == core.StateUndoing); v, err = eng.Change(ctx, v.ID) {
						if time.Now().After(deadline) {
							t.Fatalf("%s is still %s", v.Action, v.State)
						}
						time.Sleep(time.Millisecond)
					}
					if err != nil {
						t.Fatal(err)
					}
					return v
				}
				// made is what stands for the server: NPM's place in its network and the claim, the certificate, the proxy host,
				// the reservations of both, and the locks.
				made := func() []int {
					t.Helper()
					var reserved, locks int
					if err := errors.Join(h.db.Read().QueryRow("SELECT count(*) FROM npm_reserved").Scan(&reserved),
						h.db.Read().QueryRow("SELECT count(*) FROM core_locks").Scan(&locks)); err != nil {
						t.Fatal(err)
					}
					joined := 0
					if nwEndpoint(t, h, network.ID) != nil {
						joined = 1
					}
					return []int{joined, len(nwClaims(t, h, hsNetwork)), len(ceCerts(t, n, h.env(""))), len(puHosts(t, h)), reserved, locks}
				}

				cert := 0
				var done []core.ChangeView
				for i, step := range []struct {
					action string
					input  func() any
				}{
					{attach, func() any { return AttachInput{Network: hsNetwork, Claimant: headscaleClaimant, Target: hsNetwork} }},
					{request, func() any { return CertificateInput{Domains: []string{hsDomain}} }},
					{add, func() any {
						return ProxyHostInput{Domains: []string{hsDomain}, ForwardScheme: "http", ForwardHost: hsAddress, ForwardPort: 8080, CertificateID: cert,
							SSLForced: true, HSTS: true, Websockets: true}
					}},
				} {
					call := &core.CallContext{ParentChangeID: "deployment", ParentAction: publisher, StepID: strconv.Itoa(i)}
					p, err := eng.Plan(ctx, thPrincipal, core.ActionRef{Name: step.action, Version: 1}, puJSON(t, step.input()), core.PlanOptions{Call: call})
					if err != nil {
						t.Fatalf("plan %s: %v", step.action, err)
					}
					v := settled(eng.Apply(ctx, thPrincipal, p.PlanID, core.ApplyOptions{Call: call}))
					if step.action == fails {
						if v.State != core.StateFailed {
							t.Fatalf("%s ended %s: %+v", step.action, v.State, v.Error)
						}
						break
					}
					if v.State != core.StateCompleted {
						t.Fatalf("%s ended %s: %+v", step.action, v.State, v.Error)
					}
					if step.action == request {
						var view CertificateView
						if err := json.Unmarshal(v.Output, &view); err != nil {
							t.Fatal(err)
						}
						cert = view.ID
					}
					done = append(done, v)
				}
				want := map[string][]int{request: {1, 1, 0, 0, 0, 0}, add: {1, 1, 1, 0, 0, 0}, "nothing": {1, 1, 1, 1, 2, 0}}[fails]
				if got := made(); !slices.Equal(got, want) {
					t.Fatalf("before the undo there are %v, want %v", got, want)
				}
				for _, v := range slices.Backward(done) {
					call := &core.CallContext{ParentChangeID: "deployment", ParentAction: publisher}
					if v := settled(eng.Undo(ctx, thPrincipal, v.ID, call)); v.State != core.StateReverted {
						t.Fatalf("the undo of %s ended %s: %+v", v.Action, v.State, v.Error)
					}
				}
				if got := made(); !slices.Equal(got, make([]int, 6)) {
					t.Errorf("left are %v: a place in the network, claims, certificates, proxy hosts, reservations and locks; want nothing", got)
				}
			})
		}
	}
}

// Rows from before the migration are still there after it, and it lets in no owner but the new one.
func TestReservedMigration(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, err := store.Open(ctx, filepath.Join(dir, "agent.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	coreSet, err := store.CoreMigrations(store.SideAgent)
	if err != nil {
		t.Fatal(err)
	}
	migrate := func(set fs.FS) {
		t.Helper()
		res, err := store.Migrate(ctx, db, store.MigrateOptions{Side: store.SideAgent, BinaryVersion: "test", BackupRoot: filepath.Join(dir, "backups"),
			Keep: 5, Now: thStart}, coreSet, []store.MigrationSet{{Module: ID, FS: set}})
		if err != nil || len(res.Failed) > 0 {
			t.Fatalf("migrate: %+v, %v", res.Failed, err)
		}
	}
	insert := func(kind string, id int, owner string) error {
		return db.Write(ctx, func(tx *sql.Tx) error {
			return addReserved(ctx, tx, reservedRow{Kind: kind, ObjectID: id, Owner: owner, Exposure: "x.example.com", ChangeID: "c0"})
		})
	}

	old := fstest.MapFS{}
	for _, name := range []string{"0001_npm.sql", "0002_npm_upgrade_failed_from.sql"} {
		b, err := fs.ReadFile(agentMigrations(), name)
		if err != nil {
			t.Fatal(err)
		}
		old[name] = &fstest.MapFile{Data: b}
	}
	migrate(old)
	for kind, owner := range map[string]string{"proxy_host": proxyhostAddPanelOwner, "certificate": proxyhostAddPanelOwner, "access_list": proxyhostAddAdminOwner} {
		if err := insert(kind, 7, owner); err != nil {
			t.Fatal(err)
		}
	}
	if err := insert("proxy_host", 8, headscaleOwner); err == nil {
		t.Fatal("the old table takes the new owner, so this test shows nothing")
	}

	migrate(agentMigrations())
	for kind, owner := range map[string]string{"proxy_host": proxyhostAddPanelOwner, "certificate": proxyhostAddPanelOwner, "access_list": proxyhostAddAdminOwner} {
		want := reservedRow{Kind: kind, ObjectID: 7, Owner: owner, Exposure: "x.example.com", ChangeID: "c0"}
		if got, ok, err := reservedOf(ctx, db.Read(), kind, 7); err != nil || !ok || got != want {
			t.Errorf("%s after the migration: %+v, %v, %v; want %+v", kind, got, ok, err, want)
		}
	}
	if err := insert("proxy_host", 8, headscaleOwner); err != nil {
		t.Errorf("the new owner: %v", err)
	}
	if err := insert("proxy_host", 9, "someone"); err == nil {
		t.Error("an unknown owner was accepted")
	}
	if err := insert("proxy_host", 7, headscaleOwner); err == nil {
		t.Error("an object was reserved twice")
	}
}
