package headscale

import (
	"context"
	"errors"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/modules/firewall"
	"github.com/darkraise/darkpanel/internal/modules/headscale/controller"
	"github.com/darkraise/darkpanel/internal/modules/headscale/hsapi"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
	"github.com/darkraise/darkpanel/internal/modules/npm"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

const statusTime = 10 * time.Second

func (m module) serverStatus() core.ActionDef {
	return core.DefineRead[wire.StatusInput, wire.Status](core.ActionSpec{
		Name: ID + ".server.status", Summary: "Show the Headscale server of this host, and what it says of itself.", Version: 1, Side: core.SideAgent,
		MinScope: core.ScopeAdmin,
	}, statusReader{m: m})
}

type statusReader struct{ m module }

// Read asks nothing of a Docker that somebody has stopped: the controller reads
// every host each minute, and a connection would start it.
func (h statusReader) Read(ctx context.Context, env core.Env, _ wire.StatusInput) (wire.Status, error) {
	if firewall.DockerStopped(ctx, env) {
		return wire.Status{}, errcode.New(errcode.DockerEngineUnavailable, "Docker is stopped on this host")
	}
	r, err := loadRow(ctx, env.DB)
	switch {
	case err != nil:
		return wire.Status{}, err
	case r == nil:
		return h.m.keptStatus(ctx)
	}
	return h.m.status(ctx, env, r)
}

// keptStatus is that of a host without a server, which may have the data of one.
func (m module) keptStatus(ctx context.Context) (wire.Status, error) {
	out := wire.Status{Facts: wire.Facts{Relays: []wire.Relay{}}, PinnedImage: Image}
	v, err := m.d.docker.InspectVolume(ctx, volumeName)
	switch {
	case dockerapi.IsNotFound(err):
		names, err := m.copies()
		if len(names) > 0 {
			out.KeptData = &wire.KeptData{Reason: "only the copy from before the last update is left of it"}
		}
		return out, err
	case err != nil:
		return wire.Status{}, dockerError("look for the volume "+volumeName, err)
	}
	k, fault := keptOn(&v)
	out.KeptData = &wire.KeptData{Domain: k.Domain, Version: k.Version, Usable: fault == "", Reason: fault}
	return out, nil
}

// proxyOf is how devices reach the server. What Darkpanel reserved in Nginx Proxy Manager says so, also while that is
// stopped or after somebody deleted the proxy host there.
func proxyOf(ctx context.Context, db *store.DB) (string, error) {
	name, err := npm.ReservedFor(ctx, db, controller.ActionPublish)
	if err != nil || name == "" {
		return wire.ProxyOwn, err
	}
	return wire.ProxyNPM, nil
}

// status asks the server of r for what it can say within statusTime.
func (m module) status(ctx context.Context, env core.Env, r *row) (wire.Status, error) {
	ctx, cancel := context.WithTimeout(ctx, statusTime)
	defer cancel()
	out := wire.Status{
		Facts: wire.Facts{Deployed: true, Phase: r.Phase, URL: serverURL(r.Domain), Domain: r.Domain, BaseDomain: r.BaseDomain, Address: r.Address.String(),
			Version: releaseOf(r.Image), Key: wire.KeyUnknown, Relays: append([]wire.Relay{}, r.Relays...)},
		Network: networkName, Image: r.Image, PinnedImage: Image,
	}
	if !r.APIKeyExpires.IsZero() {
		out.KeyExpires = &r.APIKeyExpires
	}
	if !r.RelaysFrom.IsZero() {
		out.RelaysFrom = &r.RelaysFrom
	}
	var err error
	if out.Proxy, err = proxyOf(ctx, env.DB); err != nil {
		return wire.Status{}, err
	}
	s, err := m.standing(ctx, env)
	if err != nil {
		return wire.Status{}, err
	}
	out.Container, out.Busy, out.LastError, out.DataMissing = s.container, s.busy, s.line, s.dataMissing
	if r.Phase != wire.PhaseReady {
		out.LastError = r.Failure
		return out, nil
	}
	if s.container != wire.ContainerRunning {
		return out, nil
	}
	v, err := m.volume(ctx)
	if err == nil {
		out.OtherConfig, err = strayed(v, r)
	}
	if err != nil {
		return wire.Status{}, err
	}
	api, err := m.client(env, r)
	if err != nil {
		// A key that cannot be opened is as good as a refused one: only another one helps.
		out.Key, api = wire.KeyRefused, hsapi.New(m.d.base(r.Address), "", m.toServer(r))
	}
	if err := healthy(ctx, api); err != nil {
		if out.LastError = m.trouble(ctx, env, r); s.crashes > 0 {
			out.Container, out.LastError = wire.ContainerRestarting, m.lastLine(ctx)
		}
		return out, nil
	}
	out.Healthy = true
	if id, err := api.Identity(ctx); err == nil {
		out.Version, out.ServerKey = id.Version, id.PublicKey
	} else {
		out.LastError = said(m.answer(ctx, env, r, err))
	}
	if out.Key == wire.KeyRefused {
		return out, nil
	}
	if err := count(ctx, api, &out); errors.Is(err, hsapi.ErrKeyRefused) {
		out.Key = wire.KeyRefused
	} else if err != nil {
		out.LastError = said(m.answer(ctx, env, r, err))
	} else if out.Key = wire.KeyOK; r.OldKeyPrefix != "" || r.APIKeyExpires.Sub(env.Clock.Now()) < keySpare {
		out.Key = wire.KeyExpiring
	}
	return out, nil
}

// count fills in what only a call with the key tells.
func count(ctx context.Context, api hsapi.API, out *wire.Status) error {
	nodes, err := api.Nodes(ctx)
	if err != nil {
		return err
	}
	users, err := api.Users(ctx)
	if err != nil {
		return err
	}
	known, online, people, caching := len(nodes), 0, len(users), false
	for _, n := range nodes {
		if n.Online {
			online++
		}
	}
	policy, err := api.Policy(ctx)
	if err == nil {
		// The server accepted the policy, so it can be read; one that cannot has no line either.
		_, caching, _ = policyFacts(policy.Text)
	} else if !errors.Is(err, hsapi.ErrNoPolicy) {
		return err
	}
	out.Nodes, out.NodesOnline, out.Users, out.CacheLine = &known, &online, &people, &caching
	return nil
}
