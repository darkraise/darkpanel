package controller

import (
	"cmp"
	"context"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
)

type serverList struct{}

func (serverList) Read(ctx context.Context, env core.Env, _ wire.ServerListInput) (wire.Servers, error) {
	hosts, err := loadHosts(ctx, env.DB.Read())
	if err != nil {
		return wire.Servers{}, err
	}
	known, err := loadRecords(ctx, env.DB.Read())
	if err != nil {
		return wire.Servers{}, err
	}
	out := wire.Servers{Servers: []wire.Server{}}
	for _, h := range hosts {
		if r, ok := known[h.id]; ok {
			out.Servers = append(out.Servers, r.view(h))
		}
	}
	each(len(out.Servers), hostsAtOnce, func(i int) { out.Servers[i].Online = online(ctx, env, out.Servers[i].HostID) })
	return out, ctx.Err()
}

type serverCheck struct{ c ctl }

// Read does for one host what the service does in a pass, and answers what is known then. A host that cannot be read is
// an answer too.
func (r serverCheck) Read(ctx context.Context, env core.Env, in wire.HostInput) (wire.Server, error) {
	h, err := loadHost(ctx, env.DB.Read(), in.HostID)
	if err != nil {
		return wire.Server{}, err
	}
	var now reading
	if !h.off {
		if now = look(ctx, env, h); now.err == nil && answers(now.status) {
			p := r.c.checkName(ctx, env, h, now.status)
			now.public = &p
		}
		if err := ctx.Err(); err != nil {
			return wire.Server{}, err
		}
		if err := keep(ctx, env, h.id, now); err != nil {
			return wire.Server{}, err
		}
	}
	known, had, err := loadRecord(ctx, env.DB.Read(), h.id)
	if err != nil {
		return wire.Server{}, err
	}
	out := known.view(h)
	if !had && now.err != nil {
		out.Error = cmp.Or(errcode.From(now.err).Detail, "the host could not be read")
	}
	out.Online = online(ctx, env, h.id)
	return out, nil
}
