package derp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/tailscale"
)

const (
	probeController     = "controller"
	probeAgentNoAnswer  = "the agent did not answer"
	probeTailscaleState = "tailscale.status"
)

const (
	// serverProbeReadWait is the bound of each read of an agent during a probe.
	serverProbeReadWait = 30 * time.Second
	// serverProbeParallel is the most reads of agents a probe has in flight at once.
	serverProbeParallel = 8
)

// serverProbeEach runs f(0) to f(n-1), at most serverProbeParallel at once, and answers their results in input
// order once all have ended.
func serverProbeEach[T any](n int, f func(i int) T) []T {
	results := make([]T, n)
	slots := make(chan struct{}, serverProbeParallel)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			results[i] = f(i)
		}()
	}
	wg.Wait()
	return results
}

// serverProbeBounded is a child of ctx that is cancelled once serverProbeReadWait has passed on env.Clock, so a test
// drives the bound, and the function that stops the timer and cancels the child.
func serverProbeBounded(ctx context.Context, env core.Env) (context.Context, func()) {
	clock := env.Clock
	if clock == nil {
		clock = core.SystemClock{}
	}
	bounded, cancel := context.WithCancel(ctx)
	timer := clock.AfterFunc(serverProbeReadWait, cancel)
	return bounded, func() {
		timer.Stop()
		cancel()
	}
}

// serverProbe declares derp.server.probe: the controller and chosen agents probe one DERP server, and the read
// shows which nodes see and use its region.
func (d dp) serverProbe() core.ActionDef {
	return core.DefineRead[ServerProbeInput, ServerProbe](core.ActionSpec{
		Name:     ID + ".server.probe",
		HostData: core.HostDataInput, HostPointers: []string{"/hostId", "/agents"},
		Summary: "Probe a DERP server's TLS and STUN reachability from the controller and chosen agents, and show which nodes use its region.",
		Version: 1,
		Side:    core.SideController,
	}, probeReader{d: d})
}

// probeReader is derp.server.probe's handler.
type probeReader struct{ d dp }

// Read probes the server; a failed measurement is part of the answer, not an error.
func (r probeReader) Read(ctx context.Context, env core.Env, in ServerProbeInput) (ServerProbe, error) {
	return r.d.probeServer(ctx, env, in)
}

// probeHost is one core_hosts row.
type probeHost struct{ ID, Name, State string }

// probeServer is derp.server.probe's whole read: the server's status, the nodes that see and use its region, and one
// TLS and STUN measurement from the controller and from each chosen agent.
func (d dp) probeServer(ctx context.Context, env core.Env, in ServerProbeInput) (ServerProbe, error) {
	hosts, err := probeHosts(ctx, env)
	if err != nil {
		return ServerProbe{}, err
	}
	// A principal without fleet access probes from, and sees, only its hosts.
	access := env.Principal.HostAccess()
	hosts = slices.DeleteFunc(hosts, func(h probeHost) bool { return !access.Sees(h.ID) })
	i := slices.IndexFunc(hosts, func(h probeHost) bool { return h.ID == in.HostID })
	if i < 0 {
		return ServerProbe{}, core.Definite(errcode.New(errcode.NotFound, "host "+in.HostID+" not found"))
	}
	hostName := hosts[i].Name
	agents, err := probeAgents(hosts, in)
	if err != nil {
		return ServerProbe{}, err
	}
	selves, unreadable, err := probeSelves(ctx, env, hosts)
	if err != nil {
		return ServerProbe{}, err
	}
	nodes, capWarnings, err := d.probeNodes(ctx, env, access, hosts, selves)
	if err != nil {
		return ServerProbe{}, err
	}
	whois := make([]string, 0, len(nodes))
	for _, n := range nodes {
		whois = append(whois, n.Address)
	}
	status, err := readStatus(ctx, env, in.HostID, whois)
	if err != nil {
		return ServerProbe{}, err
	}
	if !status.Installed {
		return ServerProbe{}, core.Definite(errcode.New(errcode.DERPNotReady, "no DERP server is installed on "+hostName))
	}
	rec, _, err := loadServerRecord(ctx, env.DB.Read(), in.HostID)
	if err != nil {
		return ServerProbe{}, err
	}
	probeFillNodes(nodes, status, selves, rec.RegionCode)
	out := ServerProbe{HostID: in.HostID, RegionID: rec.RegionID, RegionCode: rec.RegionCode, Server: status, Nodes: nodes}
	ctl, err := d.probeFromController(ctx, env, status)
	if err != nil {
		return ServerProbe{}, err
	}
	out.Sources = []ProbeSource{ctl}
	nodeIn := NodeProbeInput{HostName: status.HostName, CertName: status.CertName, RegionID: rec.RegionID}
	type agentResult struct {
		src ProbeSource
		err error
	}
	results := serverProbeEach(len(agents), func(i int) agentResult {
		src, err := probeFromAgent(ctx, env, agents[i], nodeIn)
		return agentResult{src: src, err: err}
	})
	for _, r := range results {
		if r.err != nil {
			return ServerProbe{}, r.err
		}
		out.Sources = append(out.Sources, r.src)
	}
	ready, _, warnings := probeReady(out)
	warnings = append(warnings, capWarnings...)
	for _, h := range unreadable {
		warnings = append(warnings, probeUnreadableWarning(h))
	}
	out.Ready, out.Warnings = ready, warnings
	return out, nil
}

// probeUnreadableWarning is the warning for host h, whose tailscale.status could not be read.
func probeUnreadableWarning(h probeHost) string {
	return "the tailscale status of host " + h.Name + " could not be read, so its node use is not reported"
}

// probeHosts lists the core_hosts rows by id.
func probeHosts(ctx context.Context, env core.Env) ([]probeHost, error) {
	rows, err := env.DB.Read().QueryContext(ctx, `SELECT id, name, state FROM core_hosts ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("derp: read the hosts: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var hosts []probeHost
	for rows.Next() {
		var h probeHost
		if err := rows.Scan(&h.ID, &h.Name, &h.State); err != nil {
			return nil, fmt.Errorf("derp: read the hosts: %w", err)
		}
		hosts = append(hosts, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("derp: read the hosts: %w", err)
	}
	return hosts, nil
}

// probeAgents are the hosts that probe the server: the given list in its order, else every other host by id, at
// most maxProbeAgents.
func probeAgents(hosts []probeHost, in ServerProbeInput) ([]probeHost, error) {
	if len(in.Agents) == 0 {
		var agents []probeHost
		for _, h := range hosts {
			if h.ID != in.HostID && len(agents) < maxProbeAgents {
				agents = append(agents, h)
			}
		}
		return agents, nil
	}
	if len(in.Agents) > maxProbeAgents {
		msg := "at most " + strconv.Itoa(maxProbeAgents) + " agents probe a server at once"
		return nil, core.Definite(&errcode.Error{Code: errcode.InvalidInput, Detail: msg,
			Fields: []errcode.FieldError{{Path: "/agents", Message: msg}}})
	}
	agents := make([]probeHost, 0, len(in.Agents))
	for i, id := range in.Agents {
		j := slices.IndexFunc(hosts, func(h probeHost) bool { return h.ID == id })
		if j < 0 {
			return nil, core.Definite(&errcode.Error{Code: errcode.InvalidInput, Detail: "unknown host " + id,
				Fields: []errcode.FieldError{{Path: "/agents/" + strconv.Itoa(i), Message: "unknown host"}}})
		}
		agents = append(agents, hosts[j])
	}
	return agents, nil
}

// probeTailscaleOff returns the ids of the hosts whose tailscale module the controller records as disabled or
// unavailable. The agent does not refuse a disabled module's resource, so core_module_state is the authority on
// enablement; a host with no row is not in the map.
func probeTailscaleOff(ctx context.Context, env core.Env) (map[string]bool, error) {
	rows, err := env.DB.Read().QueryContext(ctx,
		`SELECT host_id FROM core_module_state WHERE module_id = ? AND (enabled = 0 OR available = 0)`, tailscale.ID)
	if err != nil {
		return nil, fmt.Errorf("derp: read the tailscale module state: %w", err)
	}
	defer func() { _ = rows.Close() }()
	off := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("derp: read the tailscale module state: %w", err)
		}
		off[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("derp: read the tailscale module state: %w", err)
	}
	return off, nil
}

// probeSelves reads the tailscale.status of every host whose tailscale module is not disabled or unavailable, at
// most serverProbeParallel at once and each within serverProbeReadWait. selves holds the hosts whose node has an
// address; a host whose node has none is in neither result, nor is a host whose read is refused as not_found or
// module.unavailable (its agent lacks or refuses the module), and one whose status cannot be read otherwise is in
// unreadable, in host order. Only a failed read of the module state, or the caller's own cancellation, fails the
// read.
func probeSelves(ctx context.Context, env core.Env, hosts []probeHost) (selves map[string]tailscale.Status, unreadable []probeHost, err error) {
	off, err := probeTailscaleOff(ctx, env)
	if err != nil {
		return nil, nil, err
	}
	var running []probeHost
	for _, h := range hosts {
		if !off[h.ID] {
			running = append(running, h)
		}
	}
	type result struct {
		st  tailscale.Status
		err error
	}
	results := serverProbeEach(len(running), func(i int) result {
		st, err := probeSelf(ctx, env, running[i].ID)
		return result{st: st, err: err}
	})
	if cerr := ctx.Err(); cerr != nil {
		return nil, nil, cerr
	}
	selves = map[string]tailscale.Status{}
	for i, h := range running {
		r := results[i]
		if r.err != nil {
			if code := errcode.From(r.err).Code; code != errcode.NotFound && code != errcode.ModuleUnavailable {
				unreadable = append(unreadable, h)
			}
			continue
		}
		if r.st.Self != nil && len(r.st.Self.Addresses) > 0 {
			selves[h.ID] = r.st
		}
	}
	return selves, unreadable, nil
}

// probeSelf reads host hostID's tailscale.status resource through its agent; the agent lookup and the read share
// one serverProbeReadWait bound.
func probeSelf(ctx context.Context, env core.Env, hostID string) (tailscale.Status, error) {
	bounded, cancel := serverProbeBounded(ctx, env)
	defer cancel()
	agent, err := env.Agents.Agent(bounded, hostID)
	if err != nil {
		return tailscale.Status{}, err
	}
	raw, err := agent.Resource(bounded, env.Principal, probeTailscaleState)
	if err != nil {
		return tailscale.Status{}, err
	}
	var st tailscale.Status
	if err := json.Unmarshal(raw, &st); err != nil {
		return tailscale.Status{}, fmt.Errorf("derp: decode the tailscale status of host %s: %w", hostID, err)
	}
	return st, nil
}

// probeNodes are the nodes whose visibility and use the probe reports: the tailnet's devices when an account is
// connected, else the hosts' own nodes; at most serverStatusMaxWhois, since one status read looks up no more. The
// warnings say when nodes were cut. Only nodes access sees are kept, before the whois list and the cap are built from
// them, so neither the status's visibility answers nor the warning reveal other devices.
func (d dp) probeNodes(ctx context.Context, env core.Env, access core.Access, hosts []probeHost, selves map[string]tailscale.Status) ([]NodeUse, []string, error) {
	connected, err := d.d.connected(ctx, env.DB)
	if err != nil {
		return nil, nil, err
	}
	nodes := []NodeUse{}
	if connected {
		devices, err := d.d.devices(ctx, env)
		if err != nil {
			return nil, nil, err
		}
		for _, dev := range devices {
			if len(dev.Addresses) == 0 {
				continue
			}
			addr := dev.Addresses[0]
			nodes = append(nodes, NodeUse{Name: dev.Name, Address: addr, HostID: probeHostOf(hosts, selves, addr)})
		}
	} else {
		for _, h := range hosts {
			if st, ok := selves[h.ID]; ok {
				nodes = append(nodes, NodeUse{Name: h.Name, Address: st.Self.Addresses[0], HostID: h.ID})
			}
		}
	}
	nodes = slices.DeleteFunc(nodes, func(n NodeUse) bool { return !access.Sees(n.HostID) })
	warnings := []string{}
	if len(nodes) > serverStatusMaxWhois {
		warnings = append(warnings, fmt.Sprintf("the tailnet has %d devices; only the first %d were checked for visibility",
			len(nodes), serverStatusMaxWhois))
		nodes = nodes[:serverStatusMaxWhois]
	}
	return nodes, warnings, nil
}

// probeHostOf is the id of the host whose node holds addr, or "" when no host's does.
func probeHostOf(hosts []probeHost, selves map[string]tailscale.Status, addr string) string {
	for _, h := range hosts {
		if st, ok := selves[h.ID]; ok && slices.Contains(st.Self.Addresses, addr) {
			return h.ID
		}
	}
	return ""
}

// probeFillNodes sets each node's visibility from the DERP host's whois answer, and its home region and observed use
// of regionCode from its host's tailscale.status.
func probeFillNodes(nodes []NodeUse, status ServerStatus, selves map[string]tailscale.Status, regionCode string) {
	visible := make(map[string]bool, len(status.Visible))
	for _, v := range status.Visible {
		visible[v.Address] = v.Visible
	}
	for i := range nodes {
		n := &nodes[i]
		n.Visible = visible[n.Address]
		st, ok := selves[n.HostID]
		if n.HostID == "" || !ok {
			continue
		}
		n.Preferred = st.PreferredDERP
		n.Observed = regionCode != "" && slices.ContainsFunc(st.Peers, func(p tailscale.Peer) bool {
			return p.Connection == "derp" && p.Region == regionCode
		})
	}
}

// probeFromController is the controller's own measurement of the server. A server it cannot reach is a failed
// source, whose raw errors go to env's debug log only; only the caller's own cancellation is an error.
func (d dp) probeFromController(ctx context.Context, env core.Env, status ServerStatus) (ProbeSource, error) {
	src := ProbeSource{Source: probeController, Name: probeController}
	t, stunAddr, err := d.target(ctx, status)
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return ProbeSource{}, cerr
		}
		src.Error = err.Error()
		src.TLS, src.STUN = ProbeResult{Error: "failed"}, ProbeResult{Error: "failed"}
		return src, nil
	}
	src.TLS, src.STUN = d.probeOnceLogged(ctx, env.Log, t, stunAddr)
	if cerr := ctx.Err(); cerr != nil {
		return ProbeSource{}, cerr
	}
	return src, nil
}

// probeFromAgent is agent a's measurement of the server, read within serverProbeReadWait. An agent that does not
// answer in time is a failed source carrying its client-safe detail; only the caller's own cancellation is an error.
func probeFromAgent(ctx context.Context, env core.Env, a probeHost, in NodeProbeInput) (ProbeSource, error) {
	src := ProbeSource{Source: a.ID, Name: a.Name}
	bounded, cancel := serverProbeBounded(ctx, env)
	defer cancel()
	p, err := readNodeProbe(bounded, env, a.ID, in)
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return ProbeSource{}, cerr
		}
		src.Error = probeAgentNoAnswer
		var coded *errcode.Error
		if errors.As(err, &coded) && coded.Code != errcode.Internal && coded.Detail != "" {
			src.Error = coded.ForEveryone()
		}
		src.TLS, src.STUN = ProbeResult{Error: "failed"}, ProbeResult{Error: "failed"}
		return src, nil
	}
	src.TLS, src.STUN, src.Region = p.TLS, p.STUN, p.Region
	return src, nil
}

// probeReady reports whether the probe backs publishing the server's region: the controller's TLS and STUN pass, and
// at least one agent other than the DERP host passes both. With no such agent at all the controller alone decides,
// with a warning; when not ready, reason names the first failing check.
func probeReady(p ServerProbe) (ready bool, reason string, warnings []string) {
	warnings = []string{}
	i := slices.IndexFunc(p.Sources, func(s ProbeSource) bool { return s.Source == probeController })
	if i < 0 {
		return false, probeController + ": not probed", warnings
	}
	if reason, ok := probePasses(p.Sources[i]); !ok {
		return false, reason, warnings
	}
	agents := 0
	for _, s := range p.Sources {
		// The DERP host's probe of itself proves nothing about reaching it from elsewhere.
		if s.Source == probeController || s.Source == p.HostID {
			continue
		}
		agents++
		why, ok := probePasses(s)
		if ok {
			return true, "", warnings
		}
		if agents == 1 {
			reason = why
		}
	}
	if agents == 0 {
		return true, "", []string{"no agent other than the DERP host probed " + p.Server.HostName +
			"; only the controller's probe backs the region"}
	}
	return false, reason, warnings
}

// probePasses reports whether a source's TLS and STUN both passed, else the failing check as "<name>: tls: <error>"
// or "<name>: stun: <error>".
func probePasses(s ProbeSource) (reason string, ok bool) {
	switch {
	case !s.TLS.OK:
		return s.Name + ": tls: " + s.TLS.Error, false
	case !s.STUN.OK:
		return s.Name + ": stun: " + s.STUN.Error, false
	}
	return "", true
}
