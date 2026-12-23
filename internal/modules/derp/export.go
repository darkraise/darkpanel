package derp

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/headscale/known"
	"github.com/darkraise/darkpanel/schemas"
)

// ListServers answers what derp.server.list does, for another module of the controller.
func ListServers(ctx context.Context, env core.Env) ([]ServerView, error) {
	list, err := serverListReader{}.Read(ctx, env, ServerListInput{})
	return list.Servers, err
}

// headscaleUsers are the Headscale servers whose devices use the DERP server of a host.
func headscaleUsers(ctx context.Context, env core.Env, hostID string) ([]known.Server, error) {
	servers, err := known.Servers(ctx, env.DB)
	if err != nil {
		return nil, fmt.Errorf("derp: %w", err)
	}
	return slices.DeleteFunc(servers, func(s known.Server) bool { return !slices.Contains(s.Relays, hostID) }), nil
}

// unusedByHeadscale refuses to take the DERP server of a host from the devices of a Headscale server, which would go on
// trying it.
func unusedByHeadscale(ctx context.Context, env core.Env, hostID string) error {
	servers, err := headscaleUsers(ctx, env, hostID)
	if err != nil || len(servers) == 0 {
		return err
	}
	hosts, err := probeHosts(ctx, env)
	if err != nil {
		return err
	}
	on := servers[0].HostID
	if i := slices.IndexFunc(hosts, func(h probeHost) bool { return h.ID == on }); i >= 0 {
		on = hosts[i].Name
	}
	return core.Definite(errcode.New(errcode.HeadscaleInUse, fmt.Sprintf(
		"%s on %s uses this relay; take it out of its list first, or remove %s from the fleet if it no longer exists", servers[0].Domain, on, on)))
}

// usedBy are the names of those servers for the input of derp.cert.renew, where the engine would take "${" for the
// beginning of a reference: an agent told them. It names none to an agent that does not know the field, which came
// together with the headscale module: the step would be refused there.
func usedBy(ctx context.Context, env core.Env, hostID string) ([]string, error) {
	servers, err := headscaleUsers(ctx, env, hostID)
	if err != nil || len(servers) == 0 {
		return nil, err
	}
	agent, err := env.Agents.Agent(ctx, hostID)
	if err != nil {
		return nil, err
	}
	hello, err := agent.Hello(ctx)
	if err != nil {
		return nil, err
	}
	if _, knows := hello.SchemaHashes[schemas.HashKey(core.ActionRef{Name: "headscale.server.status", Version: 1})]; !knows {
		return nil, nil
	}
	names := make([]string, len(servers))
	for i, s := range servers {
		names[i] = strings.ReplaceAll(s.Domain, "${", "$${")
	}
	return names, nil
}
