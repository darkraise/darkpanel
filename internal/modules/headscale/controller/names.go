package controller

import (
	"context"
	"fmt"
	"slices"

	"github.com/darkraise/darkpanel/internal/controller/coreactions"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
	"github.com/darkraise/darkpanel/internal/modules/tailscale/control"
)

// elsewhere are the states of a name that does not lead to its server, so that its record can be changed at once.
var elsewhere = []string{string(control.DNS), string(control.Unreachable), string(control.Other), wire.PublicCloudflare}

// NamesInUse answers the names of the servers by host, but not one that only its host tells, which could so keep the
// records of any name from being changed. Devices sign in with an upgrade that Cloudflare's proxy drops, so they need the
// direct way.
func NamesInUse(ctx context.Context, db *store.DB) ([]core.UsedName, error) {
	hosts, err := loadHosts(ctx, db.Read())
	if err != nil {
		return nil, err
	}
	known, err := loadRecords(ctx, db.Read())
	if err != nil {
		return nil, err
	}
	var out []core.UsedName
	for _, h := range hosts {
		if r := known[h.id]; r.Deployed && r.recorded {
			out = append(out, core.UsedName{Name: r.Domain, User: "the Headscale server of " + h.name, Direct: true,
				Idle: !h.enrolled || slices.Contains(elsewhere, r.public.State), Page: "/headscale/" + h.id, PageTitle: "Headscale", Advice: core.AdviceNewAddress})
		}
	}
	return out, nil
}

// hostGoes says what becomes of the server of a host that is revoked or deleted.
func hostGoes(ctx context.Context, q coreactions.GroupQuerier, hostID string, deleted bool) ([]string, error) {
	r, _, err := loadRecord(ctx, q, hostID)
	switch {
	case err != nil:
		return nil, err
	case !r.Deployed:
		return nil, nil
	case deleted:
		return []string{fmt.Sprintf("Darkpanel forgets the Headscale server %s, which runs on", r.Domain)}, nil
	}
	return []string{fmt.Sprintf("the Headscale server %s on it runs on, but Darkpanel no longer looks after it", r.Domain)}, nil
}
