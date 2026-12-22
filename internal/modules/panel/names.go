package panel

import (
	"context"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/store"
)

var _ core.NameUser = module{}

// NamesInUse answers the name of the live exposure. The panel may stand behind Cloudflare's proxy, so its users need
// not reach it directly.
func (module) NamesInUse(ctx context.Context, db *store.DB) ([]core.UsedName, error) {
	row, ok, err := liveExposure(ctx, db.Read())
	if err != nil || !ok {
		return nil, err
	}
	return []core.UsedName{{Name: row.Hostname, User: "the panel", Page: "/hosts/" + row.HostID + "/panel",
		PageTitle: "Panel exposure", Advice: core.AdviceNewAddress}}, nil
}
