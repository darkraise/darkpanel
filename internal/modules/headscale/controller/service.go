package controller

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/controller/coreactions"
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

	renewEvery = 6 * time.Hour // how often a host is asked for another API key, at most,
	renewTime  = time.Minute   // and what it has for that
)

var renewal = core.ActionRef{Name: moduleID + ".apikey.renew", Version: 1}

// Services returns the service that keeps headscale_servers. It also registers what the plans of the hosts' actions say
// about a server.
func Services(deps ext.Deps) []ext.Service {
	coreactions.RegisterHostReferrer(ServiceName, hostGoes)
	return production().services(deps)
}

func (c ctl) services(deps ext.Deps) []ext.Service {
	env := core.Env{Principal: core.Principal{Actor: "system:" + ServiceName, Scope: core.ScopeAdmin}, DB: deps.DB, Clock: deps.Clock, Log: deps.Log, Agents: deps.Hosts}
	c.dispatch = deps.Dispatch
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

// pass reads every enrolled host with the module on, then checks the names that are due, and stores all of it. One that is
// cut off by then stores nothing. At its end it has the API keys renewed that need it. A host where the module cannot be
// used, as without Docker, is left alone unless it had a server: it would log a failed read each minute.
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
	var worn []host
	errs := make([]error, len(hosts))
	for i, h := range hosts {
		// What of one host cannot be stored holds up no other.
		if errs[i] = keep(ctx, env, h.id, readings[i]); errs[i] == nil && readings[i].err == nil && renewalDue(known[h.id], readings[i].status, env.Clock.Now()) {
			worn = append(worn, h)
		}
	}
	renewed := make([]error, len(worn))
	each(len(worn), hostsAtOnce, func(i int) { renewed[i] = c.renew(ctx, env, worn[i]) })
	return errors.Join(append(errs, renewed...)...)
}

func look(ctx context.Context, env core.Env, h host) reading {
	r := reading{began: env.Clock.Now()}
	if r.status, r.err = statusOf(ctx, env, h); r.err == nil {
		r.err = storable(h, &r.status)
	}
	if r.err != nil {
		return r
	}
	if r.drift, r.driftErr = driftOf(ctx, env, r.status.Relays); r.driftErr != nil && ctx.Err() == nil {
		env.Log.Warn("headscale: the relays of a server were not compared with the DERP servers", "host", h.id, "error", r.driftErr)
	}
	return r
}

// maxStatus is far more than the status of a server with a hundred relays takes.
const maxStatus = 256 << 10

// storable refuses an answer that nobody could read back, or that would only fill the table. A time is stored in UTC,
// where it can lie in another year than in its own zone.
func storable(h host, st *wire.Status) error {
	if st.KeyExpires != nil {
		at := st.KeyExpires.UTC()
		st.KeyExpires = &at
	}
	if raw, err := json.Marshal(st); err != nil {
		return errcode.Wrap(errcode.ModuleUnavailable, err, h.name+" names a time that no calendar has")
	} else if len(raw) > maxStatus {
		return refuse(errcode.ModuleUnavailable, "%s answers more about its server than there is to say", h.name)
	}
	return nil
}

// renewalDue reports whether the API key of a server that runs has to be replaced and nobody tried that lately.
func renewalDue(old record, st wire.Status, now time.Time) bool {
	if !st.Healthy || st.Key != wire.KeyExpiring && st.Key != wire.KeyRefused {
		return false
	}
	if old.renewTriedAt == nil || old.Domain != st.Domain {
		return true
	}
	age := now.Sub(*old.renewTriedAt)
	return age < 0 || age >= renewEvery
}

// renew has h make another API key for its server. The try is on record before it is made, so that no fault repeats it
// each minute. Why it did not succeed, or left an older key there, stays beside the key: no change says so when the host
// refused to begin one.
func (c ctl) renew(ctx context.Context, env core.Env, h host) error {
	at := env.Clock.Now()
	if err := keepRenewal(ctx, env, h.id, at, ""); err != nil {
		return err
	}
	asking, cancel := context.WithTimeout(ctx, renewTime)
	defer cancel()
	var change core.ChangeView
	plan, err := c.dispatch.Plan(asking, env.Principal, h.id, renewal, json.RawMessage(`{}`), core.PlanOptions{})
	if err == nil {
		change, err = c.dispatch.Apply(asking, env.Principal, h.id, renewal, plan.PlanID, core.ApplyOptions{})
	}
	switch {
	case ctx.Err() != nil:
		return nil
	case err != nil:
		err = unread(h, renewal.Name, err)
	case change.Error != nil:
		err = errcode.Received(errcode.Code(change.Error.Code), change.Error.Message, nil)
	default:
		return nil
	}
	env.Log.Warn("headscale: the renewal of a server's API key failed", "host", h.id, "error", err)
	why := "the API key was not renewed: " + reason(err)
	if cause, left := strings.CutPrefix(reason(err), wire.OlderKeyLeft); left {
		why = "an older API key could not be deleted: " + cause
	}
	return keepRenewal(ctx, env, h.id, at, why)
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
	switch proxy, found, err := proxyHost(ctx, env, h, st.Domain); {
	case err != nil: // what the name itself says stands
	case !found:
		p.State, p.Detail = wire.PublicUnpublished, "Nginx Proxy Manager has no proxy host for it"
	case !proxy.Enabled:
		p.State, p.Detail = wire.PublicUnpublished, "its proxy host is turned off in Nginx Proxy Manager"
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
