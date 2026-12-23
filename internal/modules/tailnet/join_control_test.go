package tailnet

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

func TestJoinOtherControlServer(t *testing.T) {
	ctx := context.Background()
	const signedIn = `"self":{"id":"n1"}`
	for _, tc := range []struct {
		name, status string
		err          error
		refused      bool
	}{
		{"a Headscale network", `{"controlServer":"https://hs.example.com",` + signedIn + `}`, nil, true},
		{"Tailscale", `{"controlServer":"https://controlplane.tailscale.com","connected":true,` + signedIn + `}`, nil, false},
		{"an older agent", `{"controlServer":"https://controlplane.tailscale.com",` + signedIn + `}`, nil, false},
		{"a move to Tailscale that did not end", `{"controlServer":"https://controlplane.tailscale.com","connected":false,` + signedIn + `}`, nil, true},
		{"an agent that names no server", `{` + signedIn + `}`, nil, false},
		{"signed out, with a server left over", `{"controlServer":"https://hs.example.com","self":null}`, nil, false},
		{"no answer", ``, errors.New("offline"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := jeSetup(t)
			if err := e.h.db.Write(ctx, func(tx *sql.Tx) error {
				_, err := tx.ExecContext(ctx, `INSERT INTO core_hosts (id, name, is_local, created_at) VALUES ('local', 'panel', 1, '2026-10-30T12:00:00Z')`)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			agents := coretest.MapHosts{"local": &coretest.FakeAgent{ResourceFunc: func(_ context.Context, _ core.Principal, name string) (json.RawMessage, error) {
				if name != "tailscale.status" {
					t.Errorf("asked for %s", name)
				}
				return json.RawMessage(tc.status), tc.err
			}}}
			env := func(change string) core.Env {
				env := e.h.env(change)
				env.Agents = agents
				return env
			}
			_, _, planned := e.m.PlanJoin(ctx, env(""), core.JoinRequest{Tags: []string{"tag:ci"}})
			_, prepared := e.m.PrepareJoin(ctx, env(jeChange), e.request("tag:ci"))
			for what, err := range map[string]error{"plan": planned, "apply": prepared} {
				if !tc.refused {
					if err != nil {
						t.Errorf("%s: %v", what, err)
					}
					continue
				}
				c := jeCode(t, err)
				says := "signed in to hs.example.com, not to Tailscale"
				if strings.Contains(tc.status, `"connected":false`) {
					says = "not connected to Tailscale now, so it may be in another network"
				}
				if c.Code != errcode.InvalidInput || !jeHasField(c, "/tailnetJoin") || !core.IsDefinite(err) || !strings.Contains(c.Detail, says) {
					t.Errorf("%s: %v, want a definite refusal at /tailnetJoin that says %q", what, err, says)
				}
			}
			if n := jeCreates(e) + jeRows(t, e); tc.refused && n != 0 {
				t.Errorf("the refused join left %d keys and rows", n)
			}
		})
	}
}
