package controller

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/ext"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
	"github.com/darkraise/darkpanel/internal/modules/npm"
	"github.com/darkraise/darkpanel/internal/modules/tailscale/control"
)

// ServiceName is the name of the service that watches the servers; their hosts know it as system:headscale.servers.
const ServiceName = moduleID + ".servers"

const (
	period = time.Minute // between the end of a pass and the next one

	namesAtOnce = 2
	nameTime    = 15 * time.Second
	nameEvery   = 10 * time.Minute // how often a name that works is checked,
	repairEvery = 2 * time.Minute  // and one that does not, which somebody may be repairing
)

// Services returns the service that keeps headscale_servers.
func Services(deps ext.Deps) []ext.Service { return production().services(deps) }

func (c ctl) services(deps ext.Deps) []ext.Service {
	env := core.Env{Principal: core.Principal{Actor: "system:" + ServiceName, Scope: core.ScopeAdmin}, DB: deps.DB, Clock: deps.Clock, Log: deps.Log, Agents: deps.Hosts}
	return []ext.Service{{Name: ServiceName, Run: func(ctx context.Context) error { return c.run(ctx, env) }}}
}

// run makes a pass at once and one each period after the one before has ended, until ctx ends.
func (c ctl) run(ctx context.Context, env core.Env) error {
	for {
		if err := c.pass(ctx, env); ctx.Err() != nil {
			return nil
		} else if err != nil {
			return err
		}
		due := make(chan struct{})
		timer := env.Clock.AfterFunc(period, func() { close(due) })
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-due:
		}
	}
}

// pass reads every enrolled host with the module on, then checks the names that are due, and stores all of it at its
// end. One that is cut off stores nothing. A host where the module cannot be used, as without Docker, is left alone unless
// it had a server: it would log a failed read each minute.
func (c ctl) pass(ctx context.Context, env core.Env) error {
	hosts, err := loadHosts(ctx, env.DB.Read())
	if err != nil {
		return err
	}
	known, err := loadRecords(ctx, env.DB.Read())
	if err != nil {
		return err
	}
	hosts = slices.DeleteFunc(hosts, func(h host) bool {
		_, had := known[h.id]
		return !h.enrolled || h.off || h.unavailable && !had
	})
	readings := make([]reading, len(hosts))
	each(len(hosts), hostsAtOnce, func(i int) { readings[i] = look(ctx, env, hosts[i]) })
	var due []int
	for i, r := range readings {
		if r.err == nil && answers(r.status) && nameDue(known[hosts[i].id], r.status, env.Clock.Now()) {
			due = append(due, i)
		}
	}
	each(len(due), namesAtOnce, func(n int) {
		i := due[n]
		p := c.checkName(ctx, env, hosts[i], readings[i].status)
		readings[i].public = &p
	})
	if err := ctx.Err(); err != nil {
		return err
	}
	for i, h := range hosts {
		if err := keep(ctx, env, h.id, readings[i]); err != nil {
			return err
		}
	}
	return nil
}

func look(ctx context.Context, env core.Env, h host) reading {
	r := reading{began: env.Clock.Now()}
	r.status, r.err = statusOf(ctx, env, h)
	return r
}

// answers reports whether a server can be told apart from others, so that its name can be checked.
func answers(st wire.Status) bool { return st.Healthy && st.ServerKey != "" }

// nameDue reports whether the name of a server that answers now is to be checked. A server with another name or key than
// before is another one.
func nameDue(old record, st wire.Status, now time.Time) bool {
	last := old.public.CheckedAt
	if last == nil || old.Domain != st.Domain || old.ServerKey != st.ServerKey {
		return true
	}
	every := repairEvery
	if old.public.State == string(control.OK) {
		every = nameEvery
	}
	age := now.Sub(*last)
	return age < 0 || age >= every
}

// checkName asks what the name of the server st of h leads to.
func (c ctl) checkName(ctx context.Context, env core.Env, h host, st wire.Status) wire.Public {
	at := env.Clock.Now()
	p := wire.Public{State: wire.PublicUnknown, CheckedAt: &at}
	origin, err := originOf(st.Domain)
	if err != nil {
		p.Detail = errcode.From(err).Detail
		return p
	}
	asking, cancel := context.WithTimeout(ctx, nameTime)
	defer cancel()
	r := c.probe(asking, origin)
	if p.State, p.Detail = nameState(r, st.ServerKey); p.State == string(control.OK) || st.Proxy != wire.ProxyNPM {
		return p
	}
	// While Nginx Proxy Manager does not answer, what the name itself says stands.
	if _, found, err := proxyHost(ctx, env, h, st.Domain); err == nil && !found {
		p.State, p.Detail = wire.PublicUnpublished, "Nginx Proxy Manager has no proxy host for it"
	}
	return p
}

// nameState is what a probe says about the name of the server with a public key. A name counts as this server's only
// when it shows that key: every Headscale looks the same otherwise.
func nameState(r control.Result, serverKey string) (state, detail string) {
	switch {
	case r.State == control.OK && r.ServerKey == serverKey:
		return string(control.OK), ""
	case r.State == control.OK:
		return string(control.Other), "another Headscale server answers there"
	case r.Cloudflare:
		return wire.PublicCloudflare, "Cloudflare's proxy is in between"
	}
	return string(r.State), r.Detail
}

// proxyHost finds the proxy host that serves name in the Nginx Proxy Manager of h.
func proxyHost(ctx context.Context, env core.Env, h host, name string) (p npm.ProxyHostView, found bool, err error) {
	list, err := ask[npm.ProxyHostList](ctx, env, h, askTime, npm.ID+".proxyhost.list", npm.ProxyHostListInput{})
	for _, p := range list.Items {
		if slices.ContainsFunc(p.Domains, func(d string) bool { return strings.EqualFold(d, name) }) {
			return p, true, nil
		}
	}
	return npm.ProxyHostView{}, false, err
}
