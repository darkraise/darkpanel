package derp

import (
	"context"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/modules/derp/server"
)

var _ core.NameUser = module{}

// NamesInUse answers the names of the servers that hold a Let's Encrypt certificate, by host id. An IP certificate
// needs no name, and nodes reach a server directly, never through a proxy. Once a host is revoked, nothing here can
// tell whether its server is still there or remove it, so its name is idle.
func (module) NamesInUse(ctx context.Context, db *store.DB) ([]core.UsedName, error) {
	records, err := loadServerRecords(ctx, db.Read())
	if err != nil {
		return nil, err
	}
	hosts, err := probeHosts(ctx, core.Env{DB: db})
	if err != nil {
		return nil, err
	}
	byID := make(map[string]probeHost, len(hosts))
	for _, h := range hosts {
		byID[h.ID] = h
	}
	var out []core.UsedName
	for _, r := range records {
		if h, ok := byID[r.HostID]; ok && r.Mode == server.ModeLetsEncrypt {
			out = append(out, core.UsedName{Name: r.HostName, User: "the DERP server of " + h.Name, Direct: true,
				Idle: h.State == core.HostRevoked, Page: "/derp", PageTitle: "DERP", Advice: core.AdviceNewAddress})
		}
	}
	return out, nil
}
