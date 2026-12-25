package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
	"github.com/darkraise/darkpanel/internal/modules/tailscale"
	"github.com/darkraise/darkpanel/internal/modules/tailscale/control"
)

// joinKeySeconds is how long the key of a join works, within which its host signs in once.
const joinKeySeconds = 3600

// network is that of a server, as far as it is known who is in it.
type network struct {
	origin string // its control server
	nodes  []wire.Node
	whole  bool   // nodes are all there are
	unread string // why nodes could not be listed
}

// networkOf lists the devices of the server st of h. While that cannot be read, who is in the network is not known.
func networkOf(ctx context.Context, env core.Env, h host, st wire.Status) (network, error) {
	origin, err := originOf(st.Domain)
	if err != nil {
		return network{}, err
	}
	n := network{origin: origin}
	if !st.Healthy {
		n.unread = trouble(st)
		return n, nil
	}
	list, err := ask[wire.Nodes](ctx, env, h, askTime, moduleID+".node.list", wire.NodeListInput{})
	if err != nil {
		env.Log.Warn("headscale: the devices of a server could not be listed", "host", h.id, "error", err)
		n.unread = reason(err)
		return n, nil
	}
	n.nodes, n.whole = list.Nodes, !list.Truncated
	return n, nil
}

// device finds the device with a public key.
func (n network) device(key string) (wire.Node, bool) {
	i := slices.IndexFunc(n.nodes, func(d wire.Node) bool { return key != "" && d.NodeKey == key })
	if i < 0 {
		return wire.Node{}, false
	}
	return n.nodes[i], true
}

// place says where a host with this node stands towards the network: one of wire's states.
func (n network) place(node tailscale.Status) string {
	switch {
	case node.ControlServer == "":
		return wire.HostOld
	case node.BackendState == "NoState":
		return wire.HostStarting
	case node.BackendState == "NeedsLogin":
		return wire.HostReady
	case node.ControlServer != n.origin:
		return wire.HostElsewhere
	}
	if node.Self != nil {
		if _, found := n.device(node.Self.NodeKey); found || !n.whole {
			return wire.HostJoined
		}
	}
	return wire.HostElsewhere
}

// withoutTailscale reports whether tailscaled did not answer on its host, which is how a host without it looks.
func withoutTailscale(err error) bool { return errcode.From(err).Code == errcode.TailscaleUnavailable }

type joinComposer struct{}

func (joinComposer) Steps(ctx context.Context, env core.Env, in wire.JoinInput) ([]core.Step, error) {
	server, err := loadHost(ctx, env.DB.Read(), in.ServerHostID)
	if err != nil {
		return nil, err
	}
	h, err := loadHost(ctx, env.DB.Read(), in.HostID)
	if err != nil {
		return nil, err
	}
	st, err := serverOf(ctx, env, server)
	if err != nil {
		return nil, err
	}
	if _, err := originOf(st.Domain); err != nil {
		return nil, err
	}
	if ours, err := vouched(ctx, env.DB.Read(), server.id, st.Domain); err != nil {
		return nil, err
	} else if !ours {
		return nil, invalid("/serverHostId", "only %s says that it runs %s: this controller neither deployed nor published that server; "+
			"publish it from here first, or remove it without its data and deploy it again with them", server.name, st.Domain)
	}
	if st.Phase != wire.PhaseReady || !answers(st) {
		return nil, refuse(errcode.HeadscaleNotReady, "%s on %s does not answer: %s", st.Domain, server.name, trouble(st))
	}
	n, err := networkOf(ctx, env, server, st)
	if err != nil {
		return nil, err
	}
	if err := n.admits(ctx, env, h, in.Install, st); err != nil {
		return nil, err
	}
	if err := n.reachable(ctx, env, h, st); err != nil {
		return nil, err
	}
	var parts []part
	if in.Install {
		parts = append(parts, part{id: "install", host: h.id, action: tailscale.ID + ".package.install", input: map[string]any{}})
	}
	return sequence(append(parts,
		part{id: "key", host: server.id, action: moduleID + ".key.create",
			input: map[string]any{"tags": "${input.tags}", "expiresInSeconds": joinKeySeconds, "forHost": "${input.hostId}"}},
		part{id: "login", host: h.id, action: tailscale.ID + ".node.login",
			input: map[string]any{"authKey": "${steps.key.output.key}", "loginServer": n.origin},
			says:  "logs " + h.name + " in at " + n.origin + " with that key"},
	)...)
}

func (joinComposer) Output(_ context.Context, _ core.Env, _ wire.JoinInput, steps map[string]json.RawMessage) (wire.Joined, error) {
	var login tailscale.LoginResult
	err := result(steps, "login", &login)
	return wire.Joined{DNSName: login.DNSName, Addresses: present(login.Addresses)}, err
}

// admits refuses a host that is in a network already, and one whose Tailscale cannot sign in to this one.
func (n network) admits(ctx context.Context, env core.Env, h host, install bool, st wire.Status) error {
	if h.tailscaleOff {
		return refuse(errcode.ModuleUnavailable, "Tailscale is turned off on %s", h.name)
	}
	node, err := nodeOf(ctx, env, h)
	switch {
	case withoutTailscale(err) && install:
		return nil
	case withoutTailscale(err):
		return invalid("/install", "%s has no Tailscale, or it does not answer there; let the join install it first", h.name)
	case err != nil:
		return err
	}
	switch n.place(node) {
	case wire.HostOld:
		return refuse(errcode.ModuleUnavailable, "the agent of %s is too old for this; update it first", h.name)
	case wire.HostStarting:
		return refuse(errcode.TailscaleUnavailable, "Tailscale is still starting on %s; try again in a moment", h.name)
	case wire.HostJoined:
		return invalid("/hostId", "%s is in this network already", h.name)
	case wire.HostElsewhere:
		at := node.ControlServer
		if at == n.origin {
			at = "an earlier server of this name"
		}
		return refuse(errcode.TailscaleOtherNetwork, "%s is signed in to %s; log it out first", h.name, at)
	}
	if tailscale.ClientTooOld(node.Version) {
		return tailscale.ClientTooOldError(st.Version, node.Version)
	}
	return nil
}

// reachable refuses a host from which the server's name does not work, or leads to another server.
func (n network) reachable(ctx context.Context, env core.Env, h host, st wire.Status) error {
	c, err := ask[tailscale.ControlCheck](ctx, env, h, readTime, tailscale.ID+".control.check", tailscale.ControlCheckInput{LoginServer: n.origin})
	if err != nil {
		return err
	}
	state, detail := nameState(control.Result{State: control.State(c.State), Detail: c.Detail, ServerKey: c.ServerKey, Cloudflare: c.Cloudflare}, st.ServerKey)
	switch {
	case state == string(control.OK):
		return nil
	case state == string(control.Upgrade) && st.Proxy == wire.ProxyNPM:
		detail = "WebSockets are off on its proxy host"
	case state == wire.PublicCloudflare:
		detail += "; set its DNS record to DNS only"
	}
	return refuse(errcode.TailscaleControlUnreachable, "%s cannot sign in at %s: %s", h.name, n.origin, detail)
}

type hostList struct{}

func (hostList) Read(ctx context.Context, env core.Env, in wire.HostInput) (wire.Hosts, error) {
	server, err := loadHost(ctx, env.DB.Read(), in.HostID)
	if err != nil {
		return wire.Hosts{}, err
	}
	hosts, err := loadHosts(ctx, env.DB.Read())
	if err != nil {
		return wire.Hosts{}, err
	}
	hosts = slices.DeleteFunc(hosts, func(h host) bool { return !h.enrolled })
	linked, err := agentAddresses(ctx, env.DB.Read())
	if err != nil {
		return wire.Hosts{}, err
	}
	var n network
	var nerr error
	var wg sync.WaitGroup
	wg.Go(func() { n, nerr = knownNetwork(ctx, env, server) })
	nodes, errs := make([]tailscale.Status, len(hosts)), make([]error, len(hosts))
	each(len(hosts), hostsAtOnce, func(i int) {
		if !hosts[i].tailscaleOff {
			nodes[i], errs[i] = nodeOf(ctx, env, hosts[i])
		}
	})
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return wire.Hosts{}, err
	}
	if nerr != nil {
		return wire.Hosts{}, nerr
	}
	out := wire.Hosts{Hosts: make([]wire.Host, len(hosts)), Unread: n.unread}
	for i, h := range hosts {
		out.Hosts[i] = n.view(h, server, nodes[i], errs[i], linked[h.id])
	}
	return out, nil
}

// knownNetwork is the network of the server of h. While its host does not answer it is known by its name alone.
func knownNetwork(ctx context.Context, env core.Env, h host) (network, error) {
	st, err := serverOf(ctx, env, h)
	if err == nil {
		return networkOf(ctx, env, h, st)
	}
	r, _, rerr := loadRecord(ctx, env.DB.Read(), h.id)
	if rerr != nil || !r.Deployed || errcode.From(err).Code == errcode.HeadscaleNotDeployed {
		return network{}, err
	}
	n, nerr := networkOf(ctx, env, h, wire.Status{Facts: wire.Facts{Domain: r.Domain}})
	n.unread = reason(err)
	return n, nerr
}

// view is a host as it stands towards the network, with what its Tailscale said and the addresses in a tailnet from
// which its agent last reached the controller.
func (n network) view(h, server host, node tailscale.Status, err error, linked []string) wire.Host {
	v := wire.Host{HostID: h.id, Name: h.name, Notes: []string{}}
	switch {
	case h.tailscaleOff:
		v.State = wire.HostOff
	case err == nil:
		v.State = n.place(node)
	case !withoutTailscale(err):
		v.State = wire.HostOffline
	case h.old:
		v.State = wire.HostOld
	default:
		v.State = wire.HostMissing
	}
	asked := err == nil && !h.tailscaleOff
	if asked && (node.Expired || node.BackendState != "NeedsLogin" && node.BackendState != "NoState") {
		v.Server = node.ControlServer
	}
	var addresses []string
	if asked {
		if v.State == wire.HostJoined && node.Self != nil {
			d, _ := n.device(node.Self.NodeKey)
			v.Node, addresses = d.ID, node.Self.Addresses
		}
	} else if i := slices.IndexFunc(n.nodes, func(d wire.Node) bool { return overlap(d.Addresses, linked) }); i >= 0 {
		// What does not answer may still come back through this network, and only through it.
		v.Node, addresses = n.nodes[i].ID, n.nodes[i].Addresses
	}
	for _, note := range []struct {
		applies bool
		id      string
	}{
		{asked && node.RunSSH, wire.NoteSSH},
		{h.local, wire.NoteController},
		{h.id == server.id, wire.NoteServerHost},
		{asked && tailscale.ClientForgets(node.Version), wire.NoteClient},
		{asked && node.Expired && node.ControlServer != n.origin, wire.NoteExpired},
		{overlap(addresses, linked), wire.NoteAgentOverTailnet},
	} {
		if note.applies {
			v.Notes = append(v.Notes, note.id)
		}
	}
	return v
}

func overlap(a, b []string) bool {
	return slices.ContainsFunc(a, func(x string) bool { return slices.Contains(b, x) })
}

// agentAddresses are the addresses in a tailnet from which the agents last reached the controller, by host.
func agentAddresses(ctx context.Context, q querier) (map[string][]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT host_id, addr FROM core_host_tailnet`)
	if err != nil {
		return nil, fmt.Errorf("headscale: read where the agents came from: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string][]string{}
	for rows.Next() {
		var id, addr string
		if err := rows.Scan(&id, &addr); err != nil {
			return nil, fmt.Errorf("headscale: read where the agents came from: %w", err)
		}
		out[id] = append(out[id], addr)
	}
	return out, rows.Err()
}
