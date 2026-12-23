package npm

import (
	"context"
	"database/sql"
	"encoding/json"
	"io/fs"
	"path/filepath"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/store"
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
