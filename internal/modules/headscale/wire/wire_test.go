package wire_test

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/darkraise/darkpanel/internal/cli"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/schema"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
	"github.com/darkraise/darkpanel/internal/modules/tailscale/control"
)

// typed is an action that has nothing but its types.
type typed[In, Out any] struct{}

func (typed[In, Out]) Read(context.Context, core.Env, In) (out Out, err error) { return out, nil }

func action[In, Out any](name string) core.ActionDef {
	return core.DefineRead[In, Out](core.ActionSpec{Name: "headscale." + name, Version: 1, Side: core.SideAgent, Summary: "."}, typed[In, Out]{})
}

// actions are the module's, each with its types.
type actions struct{}

func (actions) Manifest() core.Manifest {
	return core.Manifest{ID: "headscale", Version: 1, Actions: []core.ActionDef{
		action[wire.RunInput, wire.Run]("server.run"),
		action[wire.StatusInput, wire.Status]("server.status"),
		action[wire.RestartInput, wire.Status]("server.restart"),
		action[wire.RemoveInput, wire.Removed]("server.remove"),
		action[wire.DataDeleteInput, wire.DataDeleted]("data.delete"),
		action[wire.UpdateInput, wire.Updated]("server.update"),
		action[wire.RelaysInput, wire.Relays]("relays.apply"),
		action[wire.APIKeyInput, wire.APIKey]("apikey.renew"),
		action[wire.UserListInput, wire.Users]("user.list"),
		action[wire.UserCreateInput, wire.User]("user.create"),
		action[wire.UserInput, wire.User]("user.delete"),
		action[wire.NodeListInput, wire.Nodes]("node.list"),
		action[wire.NodeRegisterInput, wire.Registered]("node.register"),
		action[wire.NodeRenameInput, wire.Node]("node.rename"),
		action[wire.NodeTagsInput, wire.Node]("node.set-tags"),
		action[wire.NodeRoutesInput, wire.Node]("node.set-routes"),
		action[wire.NodeExpiryInput, wire.Node]("node.set-expiry"),
		action[wire.NodeInput, wire.Node]("node.expire"),
		action[wire.NodeInput, wire.Node]("node.delete"),
		action[wire.KeyListInput, wire.JoinKeys]("key.list"),
		action[wire.KeyCreateInput, wire.NewJoinKey]("key.create"),
		action[wire.KeyRevokeInput, wire.KeyRevoked]("key.revoke"),
		action[wire.PolicyInput, wire.Policy]("policy.get"),
		action[wire.PolicySetInput, wire.Policy]("policy.set"),
		action[wire.DeployInput, wire.Deployed]("server.deploy"),
		action[wire.HostInput, wire.Deployed]("server.publish"),
		action[wire.HostInput, wire.Unpublished]("server.unpublish"),
		action[wire.RelaysSetInput, wire.Relays]("relays.set"),
		action[wire.JoinInput, wire.Joined]("host.join"),
		action[wire.ServerListInput, wire.Servers]("server.list"),
		action[wire.HostInput, wire.Server]("server.check"),
		action[wire.HostInput, wire.Hosts]("host.list"),
	}}
}

// TestTypesServe: the registry, the published schemas and the command line take every type, so that no field has the
// name of a flag the command line defines itself.
func TestTypesServe(t *testing.T) {
	reg, err := core.NewRegistry(actions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := schema.Snapshots(reg); err != nil {
		t.Error(err)
	}
	if _, err := cli.NewRoot(cli.Options{Registry: reg, Commands: []*cobra.Command{{Use: "serve"}, {Use: "version"}}}); err != nil {
		t.Error(err)
	}
}

// TestFields: every field says what it is, and one that can be null says so. The one secret is the text of a new key.
func TestFields(t *testing.T) {
	var secrets []string
	seen := map[reflect.Type]bool{}
	var look func(reflect.Type)
	look = func(typ reflect.Type) {
		for typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Slice {
			typ = typ.Elem()
		}
		if typ.Kind() != reflect.Struct || seen[typ] || typ == reflect.TypeFor[time.Time]() {
			return
		}
		seen[typ] = true
		for i := range typ.NumField() {
			f := typ.Field(i)
			look(f.Type)
			if f.Anonymous {
				continue
			}
			where := typ.Name() + "." + f.Name
			if f.Tag.Get("json") == "" || f.Tag.Get("jsonschema_description") == "" {
				t.Errorf("%s lacks a name or a description", where)
			}
			if nullable := slices.Contains(strings.Split(f.Tag.Get("jsonschema"), ","), "nullable"); nullable != (f.Type.Kind() == reflect.Pointer) {
				t.Errorf("%s: %s with nullable %v", where, f.Type, nullable)
			}
			if core.IsSecretTag(f.Tag) {
				secrets = append(secrets, where)
			}
		}
	}
	for _, a := range (actions{}).Manifest().Actions {
		look(a.InputType)
		look(a.OutputType)
	}
	if !slices.Equal(secrets, []string{"NewJoinKey.Key"}) {
		t.Errorf("secret fields %q, want the text of a new key alone", secrets)
	}
}

// TestPublicStates: the state of a public name can be each state of a probe.
func TestPublicStates(t *testing.T) {
	f, _ := reflect.TypeFor[wire.Public]().FieldByName("State")
	states := strings.Split(f.Tag.Get("jsonschema"), ",")
	for _, s := range []string{wire.PublicUnknown, string(control.OK), string(control.DNS), string(control.Unreachable), string(control.Certificate),
		string(control.Upgrade), string(control.Proxy), string(control.Other), wire.PublicCloudflare, wire.PublicUnpublished} {
		if i := slices.Index(states, "enum="+s); i < 0 {
			t.Errorf("%s is no state of a public name", s)
		} else {
			states = slices.Delete(states, i, i+1)
		}
	}
	if len(states) != 0 {
		t.Errorf("nobody sets %q", states)
	}
}

func TestJSON(t *testing.T) {
	at := time.Date(2026, 12, 23, 14, 7, 0, 0, time.UTC)
	two, one, yes := 2, 1, true
	facts := wire.Facts{Deployed: true, Phase: wire.PhaseReady, URL: "https://hs.example.com", Domain: "hs.example.com", BaseDomain: "tailnet.internal",
		Address: "172.31.254.242", Proxy: wire.ProxyNPM, Container: wire.ContainerRunning, Healthy: true, ServerKey: "mkey:84", Version: "0.29.9",
		Key: wire.KeyOK, KeyExpires: &at, Nodes: &two, NodesOnline: &one, CacheLine: &yes, Relays: []wire.Relay{{HostID: "h3", RegionID: 900, Code: "home",
			Name: "Home", HostName: "203.0.113.9", IPv4: "203.0.113.9", CertName: "sha256-raw:ab"}}}
	const factsJSON = `"deployed":true,"phase":"ready","url":"https://hs.example.com","domain":"hs.example.com","baseDomain":"tailnet.internal",` +
		`"address":"172.31.254.242","proxy":"npm","container":"running","busy":"","healthy":true,"serverKey":"mkey:84","version":"0.29.9","key":"ok",` +
		`"keyExpires":"2026-12-23T14:07:00Z","nodes":2,"nodesOnline":1,"cacheLine":true,"relays":[{"hostId":"h3","regionId":900,"code":"home",` +
		`"name":"Home","hostName":"203.0.113.9","ipv4":"203.0.113.9","certName":"sha256-raw:ab"}]`
	node := wire.Node{ID: "5", Name: "laptop", Hostname: "alices-laptop", User: "alice", Tags: []string{}, Addresses: []string{"100.64.0.5"}, NodeKey: "nodekey:5e",
		Online: true, LastSeen: &at, Routes: []wire.Route{{Prefix: "10.0.0.0/24", Approved: true, Serving: true}}, ExitNode: wire.ExitNode{Offered: true}, CreatedAt: at}
	const nodeJSON = `"id":"5","name":"laptop","hostname":"alices-laptop","user":"alice","tags":[],"addresses":["100.64.0.5"],"nodeKey":"nodekey:5e",` +
		`"online":true,"lastSeen":"2026-12-23T14:07:00Z","expires":null,"routes":[{"prefix":"10.0.0.0/24","approved":true,"serving":true}],` +
		`"exitNode":{"offered":true,"approved":false},"createdAt":"2026-12-23T14:07:00Z"`
	for _, tt := range []struct {
		v    any
		want string
	}{
		{wire.Status{Facts: facts, Network: "darkpanel-headscale", Image: "i1", PinnedImage: "i2", Users: &one, RelaysFrom: &at},
			`{` + factsJSON + `,"network":"darkpanel-headscale","image":"i1","pinnedImage":"i2","users":1,"relaysFrom":"2026-12-23T14:07:00Z","lastError":"","dataMissing":false,"otherConfig":false,"keptData":null}`},
		{wire.Status{Facts: wire.Facts{Relays: []wire.Relay{}}, KeptData: &wire.KeptData{Domain: "hs.example.com", Version: "0.31.0", Reason: "r"}},
			`{"deployed":false,"phase":"","url":"","domain":"","baseDomain":"","address":"","proxy":"","container":"","busy":"","healthy":false,"serverKey":"",` +
				`"version":"","key":"","keyExpires":null,"nodes":null,"nodesOnline":null,"cacheLine":null,"relays":[],"network":"","image":"","pinnedImage":"",` +
				`"users":null,"relaysFrom":null,"lastError":"","dataMissing":false,"otherConfig":false,"keptData":{"domain":"hs.example.com","version":"0.31.0","usable":false,"reason":"r"}}`},
		{wire.Server{HostID: "h1", Host: "web-1", Online: true, Recorded: true, Facts: facts, RelayDrift: []wire.Drift{{Name: "Home", State: wire.DriftChanged}},
			Public: wire.Public{State: wire.PublicUnknown}, CheckedAt: &at},
			`{"hostId":"h1","host":"web-1","online":true,"off":false,"recorded":true,` + factsJSON + `,"updateAvailable":"","keptDomain":"",` +
				`"relayDrift":[{"name":"Home","state":"changed"}],"public":{"state":"unknown","detail":"","checkedAt":null},"checkedAt":"2026-12-23T14:07:00Z","error":""}`},
		{wire.Registered{Node: node, Again: true}, `{` + nodeJSON + `,"again":true}`},
		{wire.NewJoinKey{JoinKey: wire.JoinKey{ID: "3", Prefix: "hskey-auth-ab", Tags: []string{"tag:server"}, Expires: at, CreatedAt: at}, Key: "k"},
			`{"id":"3","prefix":"hskey-auth-ab","user":"","tags":["tag:server"],"reusable":false,"ephemeral":false,"used":false,"expires":"2026-12-23T14:07:00Z",` +
				`"createdAt":"2026-12-23T14:07:00Z","key":"k"}`},
		{wire.Host{HostID: "h2", Name: "web-2", State: wire.HostElsewhere, Server: "https://hs.other.com", Notes: []string{wire.NoteSSH}},
			`{"hostId":"h2","name":"web-2","state":"elsewhere","server":"https://hs.other.com","node":"","notes":["ssh"]}`},
	} {
		got, err := json.Marshal(tt.v)
		if err != nil || string(got) != tt.want {
			t.Errorf("%T, %v:\n%s\nwant\n%s", tt.v, err, got, tt.want)
		}
	}
}
