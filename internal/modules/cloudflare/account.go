package cloudflare

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/controller/cloud"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/store"
)

const (
	// The sealed token's associated data names this table and column.
	accountSealTable  = "cloudflare_accounts"
	accountSealColumn = "token_ct"

	accountResourcePrefix = "cloudflare.account:"
)

// The capabilities a connect reports. The reads are probed with a harmless
// read; the writes stay unverified until a write succeeds. The web account
// panel shows the names verbatim.
const (
	capTunnelsRead  = "tunnels.read"
	capZonesRead    = "zones.read"
	capTunnelsWrite = "tunnels.write"
	capDNSWrite     = "dns.write"
)

// connected loads the one account, opens its token and builds its api;
// cloud.not_connected when there is none.
func (c cf) connected(ctx context.Context, db *store.DB, s core.Sealer, clock core.Clock) (*api, account, error) {
	acct, ok, err := loadAccount(ctx, db.Read())
	if err != nil {
		return nil, account{}, err
	}
	if !ok {
		return nil, account{}, errcode.New(errcode.CloudNotConnected, "no Cloudflare account is connected")
	}
	token, err := cloud.OpenCredential(s, accountSealTable, accountSealColumn, acct.ID, acct.TokenCT)
	if err != nil {
		return nil, account{}, fmt.Errorf("cloudflare: open the account token: %w", err)
	}
	a, err := c.newAPI(acct.AccountID, token, clock)
	if err != nil {
		return nil, account{}, err
	}
	return a, acct, nil
}

// reader is connected for a read action: its requests count towards what the
// module's reads may send.
func (c cf) reader(ctx context.Context, env core.Env) (*api, error) {
	a, _, err := c.connected(ctx, env.DB, env.Sealer, env.Clock)
	if err != nil {
		return nil, err
	}
	a.reads = c.reads
	return a, nil
}

// cloudEffect is the effect of one provider write: not local, so it may
// still commit for cloud.CommitWait after the call. An empty before is the
// state of an absent resource.
func cloudEffect(kind core.EffectKind, resource string, before json.RawMessage) core.Effect {
	if len(before) == 0 {
		before = json.RawMessage("null")
	}
	return core.Effect{
		Kind: kind, Resource: resource, Local: false, InverseLocal: false,
		CommitWait: cloud.CommitWait, Before: core.StateDoc{State: before},
	}
}

// accountView is the client-facing form of a stored account, without its
// token.
func accountView(a account) AccountView {
	caps := a.Capabilities
	if caps == nil {
		caps = []cloud.Capability{}
	}
	return AccountView{AccountID: a.AccountID, Capabilities: caps, ConnectedAt: a.ConnectedAt}
}

// accountState is the state document of an account row. It holds no token
// and no capability: a second probe can change the capabilities between the
// connect and its undo, which the engine would read as a conflict.
func accountState(accountID string) json.RawMessage {
	// Marshalling a struct of one string cannot fail.
	b, _ := json.Marshal(struct {
		AccountID string `json:"accountId"`
	}{accountID})
	return b
}

// probeCapabilities proves the token's read capabilities with harmless reads
// and reports the write capabilities unverified; it never writes.
func probeCapabilities(ctx context.Context, a *api) []cloud.Capability {
	return cloud.ProbeReads(ctx, []cloud.Probe{
		{Name: capTunnelsRead, Read: func(ctx context.Context) error { _, err := a.Tunnels(ctx, ""); return err }},
		{Name: capZonesRead, Read: func(ctx context.Context) error { _, err := a.Zones(ctx); return err }},
	}, []string{capTunnelsWrite, capDNSWrite})
}

// noteTime bounds what noteCapability asks Cloudflare: the change that it is
// called from waits for it, and other changes wait for that one.
const noteTime = 3 * time.Second

// noteCapability stores what a write shows of the token: that it may do what
// name says, or that it may not, in zone or for the tunnels in the account.
// After a refusal in one zone only a write in that one proves the contrary.
// The write itself does not depend on it.
func (a *api) noteCapability(ctx context.Context, env core.Env, name string, zone Zone, err error) {
	code := cloud.ErrorCode(err)
	refused := cloud.Status(err) == http.StatusForbidden && (code == "10000" || code == "9109")
	if err != nil && !refused {
		return
	}
	detail := string(errcode.CloudPermissionMissing)
	if zone.ID != "" {
		if zone.Name == "" {
			// Who removes a record knows its zone by the id.
			brief, cancel := within(ctx, env.Clock, noteTime)
			zone, err = a.Zone(brief, zone.ID)
			cancel()
			if err != nil {
				return
			}
		}
		detail = "not for " + zone.Name
	}
	err = env.DB.Write(ctx, func(tx *sql.Tx) error {
		acct, _, err := loadAccount(ctx, tx)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(acct.Capabilities, func(c cloud.Capability) bool { return c.Name == name })
		if i < 0 {
			return nil
		}
		switch c := &acct.Capabilities[i]; {
		case refused:
			c.State, c.Detail = cloud.CapabilityMissing, detail
		case c.State != cloud.CapabilityMissing || c.Detail == detail:
			c.State, c.Detail = cloud.CapabilityOK, ""
		}
		return setCapabilities(ctx, tx, acct)
	})
	if err != nil {
		env.Log.Warn("cloudflare: store what the token may do", "capability", name, "error", err)
	}
}

// cleanupDetail names every pending cleanup item.
func cleanupDetail(pending []string) string {
	return "cleanup is pending: " + strings.Join(pending, "; ")
}

func (c cf) accountGet() core.ActionDef {
	return core.DefineRead[AccountGetInput, AccountStatus](core.ActionSpec{
		Name: ID + ".account.get", Summary: "Show the connected Cloudflare account.", Version: 1, Side: core.SideController,
		HostData: core.HostDataFleet,
	}, accountGetHandler{})
}

// accountGetHandler reads the stored account; it calls no provider.
type accountGetHandler struct{}

func (accountGetHandler) Read(ctx context.Context, env core.Env, _ AccountGetInput) (AccountStatus, error) {
	a, ok, err := loadAccount(ctx, env.DB.Read())
	if err != nil {
		return AccountStatus{}, err
	}
	if !ok {
		return AccountStatus{Connected: false}, nil
	}
	v := accountView(a)
	return AccountStatus{Connected: true, Account: &v}, nil
}
