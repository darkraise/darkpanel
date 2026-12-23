package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/derp"
	"github.com/darkraise/darkpanel/internal/modules/derp/server"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
)

const actionRelays = moduleID + ".relays.set"

type relaysComposer struct{}

func (relaysComposer) Steps(ctx context.Context, env core.Env, in wire.RelaysSetInput) ([]core.Step, error) {
	h, err := loadHost(ctx, env.DB.Read(), in.HostID)
	if err != nil {
		return nil, err
	}
	st, err := serverOf(ctx, env, h)
	if err != nil {
		return nil, err
	}
	if st.Phase != wire.PhaseReady || !st.Healthy {
		return nil, refuse(errcode.HeadscaleNotReady, "%s on %s does not answer: %s", st.Domain, h.name, trouble(st))
	}
	n, err := networkOf(ctx, env, h, st)
	if err != nil {
		return nil, err
	}
	relays, errs := make([]wire.Relay, len(in.Relays)), make([]error, len(in.Relays))
	each(len(in.Relays), hostsAtOnce, func(i int) {
		relays[i], errs[i] = n.relay(ctx, env, in.Relays[i], fmt.Sprintf("/relays/%d/hostId", i))
	})
	if i := slices.IndexFunc(errs, func(err error) bool { return err != nil }); i >= 0 {
		return nil, errs[i]
	}
	return sequence(part{id: "relays", host: h.id, action: moduleID + ".relays.apply", input: map[string]any{"tailscale": in.Tailscale, "relays": relays}})
}

// literal is s in the input of a step, where the engine would take "${" for the beginning of a reference.
func literal(s string) string { return strings.ReplaceAll(s, "${", "$${") }

// relay is the DERP server of a choice as the devices of the network have to know it. at is where the choice names its
// host in the input: every refusal is about that, so that a person learns which one of many it is.
func (n network) relay(ctx context.Context, env core.Env, c wire.RelayChoice, at string) (wire.Relay, error) {
	h, err := loadHost(ctx, env.DB.Read(), c.HostID)
	if errcode.From(err).Code == errcode.NotFound {
		return wire.Relay{}, invalid(at, "%s", errcode.From(err).Detail)
	} else if err != nil {
		return wire.Relay{}, err
	}
	st, err := ask[derp.ServerStatus](ctx, env, h, askTime, derp.ID+".server.status", derp.ServerStatusInput{})
	switch {
	case errcode.From(err).Code == errcode.HostOffline:
		return wire.Relay{}, invalid(at, "%s is offline, so its relay cannot be checked", h.name)
	case err != nil:
		return wire.Relay{}, invalid(at, "the relay of %s cannot be checked: %s", h.name, reason(err))
	case !st.Installed:
		return wire.Relay{}, invalid(at, "%s runs no DERP server", h.name)
	}
	if st.VerifyClients {
		if node, err := nodeOf(ctx, env, h); err != nil && !withoutTailscale(err) {
			return wire.Relay{}, invalid(at, "the relay of %s cannot be checked: %s", h.name, reason(err))
		} else if err != nil || n.place(node) != wire.HostJoined {
			return wire.Relay{}, invalid(at, "the relay of %s admits only devices of the network that %s is in, which is not this one; add the host first", h.name, h.name)
		}
	}
	r := wire.Relay{HostID: h.id, RegionID: c.RegionID, Code: literal(c.Code), Name: literal(c.Name), HostName: literal(st.HostName), CertName: literal(st.CertName)}
	if a, err := netip.ParseAddr(st.HostName); err == nil && st.Mode == server.ModeIP {
		if a.Is4() {
			r.IPv4 = a.String()
		} else {
			r.IPv6 = a.String()
		}
	}
	return r, nil
}

func (relaysComposer) Output(_ context.Context, _ core.Env, _ wire.RelaysSetInput, steps map[string]json.RawMessage) (wire.Relays, error) {
	var out wire.Relays
	err := result(steps, "relays", &out)
	return out, err
}

// driftOf compares the relays in a server's list with the DERP servers that the fleet has now.
func driftOf(ctx context.Context, env core.Env, relays []wire.Relay) ([]wire.Drift, error) {
	if len(relays) == 0 {
		return nil, nil
	}
	now, err := derp.ListServers(ctx, env)
	if err != nil {
		return nil, err
	}
	var out []wire.Drift
	for _, r := range relays {
		i := slices.IndexFunc(now, func(s derp.ServerView) bool { return s.HostID == r.HostID })
		switch {
		case i < 0:
			out = append(out, wire.Drift{Name: r.Name, State: wire.DriftGone})
		case now[i].HostName != r.HostName || now[i].CertName != r.CertName:
			out = append(out, wire.Drift{Name: r.Name, State: wire.DriftChanged})
		}
	}
	return out, nil
}
