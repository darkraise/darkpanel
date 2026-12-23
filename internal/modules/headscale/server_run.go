package headscale

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/headscale/hsapi"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

const (
	// lockKey is held by whatever stops the server's container, a backup run too.
	lockKey      = "container:" + containerName
	runTime      = 10 * time.Minute
	resourceNoun = ID + ".server:"
)

func (m module) serverRun() core.ActionDef {
	return core.DefineMutating[wire.RunInput, wire.Run](core.ActionSpec{
		Name: ID + ".server.run", Summary: "Run a Headscale server in a container on this host.", Version: 1, Class: core.ClassCompensable, Side: core.SideAgent,
		LockKeys: []string{lockKey}, MinScope: core.ScopeAdmin, AdminRecord: true, ApplyTimeout: runTime, LongRunning: true,
		// The relay list, the name's lookup and the question who answers there have 20 seconds together.
		AnswerTimeout: 25 * time.Second,
	}, runHandler{m: m})
}

type runHandler struct{ m module }

func stateHash(parts ...any) string {
	sum := sha256.Sum256(fmt.Appendf(nil, strings.Repeat("%v\x00", len(parts)), parts...))
	return hex.EncodeToString(sum[:])
}

func line(op, format string, args ...any) core.DiffLine {
	return core.DiffLine{Op: op, Text: fmt.Sprintf(format, args...)}
}

// deployment is what a new server would be made of.
type deployment struct {
	domain, baseDomain string
	subnet             netip.Prefix
	found              objects          // what an earlier installation left
	marker             marker           // of the data to go on with; empty for a new volume
	relays             wire.RelaysInput // that its devices use
}

// prepare looks at this host alone, and refuses what cannot be deployed on it.
func (h runHandler) prepare(ctx context.Context, env core.Env, in wire.RunInput) (deployment, error) {
	d := deployment{domain: in.Domain, baseDomain: in.BaseDomain, relays: wire.RelaysInput{Tailscale: true}}
	if d.baseDomain == "" {
		d.baseDomain = defaultBase
	}
	r, err := loadRow(ctx, env.DB)
	switch {
	case err != nil:
		return d, err
	case r != nil && r.Phase == wire.PhaseCreating:
		return d, refuse(errcode.HeadscaleAlreadyDeployed, "the deployment of %s on this host is under way or was cut off; wait for it, or remove the server", r.Domain)
	case r != nil:
		return d, refuse(errcode.HeadscaleAlreadyDeployed, "this host already runs the Headscale server %s", r.Domain)
	case !serverName(d.domain):
		return d, invalid("/domain", "the server's name must be a lower-case DNS name, such as hs.example.com")
	case !serverName(d.baseDomain):
		return d, invalid("/baseDomain", "device names must end in a lower-case DNS name, such as "+defaultBase)
	case d.domain == d.baseDomain || strings.HasSuffix(d.domain, "."+d.baseDomain):
		return d, invalid("/domain", "the server's name must not be what device names end in, nor lie below it")
	}
	if d.found, err = h.m.objects(ctx); err != nil {
		return d, err
	}
	if err := h.m.refuseHeld(ctx); err != nil {
		return d, err
	}
	if d.found.network != nil {
		var ok bool
		if d.subnet, ok = subnetOf(d.found.network); !ok {
			return d, refuse(errcode.DockerInUse, "the Docker network %s has another range than Darkpanel gives it; remove it", networkName)
		}
	} else if d.subnet, err = h.m.freeSubnet(ctx); err != nil {
		return d, err
	}
	switch v := d.found.volume; {
	case v == nil && in.UseExisting:
		return d, invalid("/useExisting", "this host has no volume "+volumeName+" to go on with")
	case v != nil:
		k, fault := keptOn(v)
		switch {
		case fault != "":
			return d, refuse(errcode.HeadscaleDataExists, "the volume %s cannot be used and has to be deleted first: %s", volumeName, fault)
		case k.Domain != d.domain:
			return d, refuse(errcode.HeadscaleDataExists, "the volume %s holds the data of %s; deploy that server, or delete the data first", volumeName, k.Domain)
		case !in.UseExisting:
			return d, refuse(errcode.HeadscaleDataExists, "the volume %s holds the data of %s; use it, or delete it first", volumeName, k.Domain)
		case in.BaseDomain != "" && in.BaseDomain != k.BaseDomain:
			return d, invalid("/baseDomain", "the names of the devices in this data end in "+k.BaseDomain)
		}
		d.marker, d.baseDomain, d.relays = k, k.BaseDomain, k.Relays
	}
	return d, nil
}

// keptOn is what a volume says of the server whose data it holds, and why that data cannot be used, "" when it can.
func keptOn(v *dockerapi.Volume) (m marker, fault string) {
	text, err := kept(v, markerFile, maxMarker)
	if err == nil {
		m, err = readMarker(text)
	}
	switch {
	case err != nil:
		return marker{}, "it does not say whose data it holds"
	case !runs(m.Version):
		return m, fmt.Sprintf("Headscale %s wrote it, and this release of Darkpanel runs %s", m.Version, releaseOf(Image))
	}
	return m, ""
}

// leads says where the server's name leads, which a certificate depends on, and refuses a name that Cloudflare answers for.
func (h runHandler) leads(ctx context.Context, name string) (core.DiffLine, error) {
	addrs, cloudflare, err := h.m.d.look(ctx, name)
	var dns *net.DNSError
	switch {
	case cloudflare:
		return core.DiffLine{}, refuse(errcode.HeadscaleNameProxied,
			"%s answers through Cloudflare's proxy, which removes the upgrade a device signs in with; set its DNS record to DNS only", name)
	case errors.As(err, &dns) && dns.IsNotFound:
		return line(" ", "%s does not resolve yet; until its DNS record exists no certificate is issued", name), nil
	case err != nil:
		return line(" ", "%s could not be looked up; without its DNS record no certificate is issued", name), nil
	}
	ifaces, err := h.m.d.interfaces()
	if err != nil {
		return core.DiffLine{}, err
	}
	mine := func(a netip.Addr) bool {
		for _, i := range ifaces {
			if slices.ContainsFunc(i.Addrs, func(p netip.Prefix) bool { return p.Addr() == a }) {
				return true
			}
		}
		return false
	}
	if foreign := slices.DeleteFunc(slices.Clone(addrs), mine); len(foreign) > 0 {
		has := "no address towards the internet"
		if own := h.m.d.sources(); len(own) > 0 {
			has = list(own)
		}
		return line(" ", "%s leads to %s, and this host has %s; that is right only if a router passes ports 80 and 443 on to it", name, list(foreign), has), nil
	}
	return line(" ", "%s leads to %s, which is this host", name, list(addrs)), nil
}

func list(addrs []netip.Addr) string {
	texts := make([]string, len(addrs))
	for i, a := range addrs {
		texts[i] = a.String()
	}
	return strings.Join(texts, ", ")
}

func (h runHandler) Plan(ctx context.Context, env core.Env, in wire.RunInput) (core.PlanOutcome, error) {
	d, err := h.prepare(ctx, env, in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	var text string
	var from time.Time
	if d.relays.Tailscale {
		if text, from, err = h.m.relays(ctx, env, d.found.volume); err != nil {
			return core.PlanOutcome{}, err
		}
	}
	leads, err := h.leads(ctx, d.domain)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	diff := []core.DiffLine{
		line("+", "Headscale server %s", d.domain), leads,
		line(" ", "the names of its devices end in %s", d.baseDomain),
	}
	if d.found.container != nil {
		diff = append(diff, line("-", "container %s of an earlier installation", containerName))
	}
	diff = append(diff, line("+", "container %s from %s", containerName, Image))
	where := fmt.Sprintf("network %s, %s, with the server at %s:%d and no port of this host", networkName, d.subnet, addressIn(d.subnet), serverPort)
	if d.found.network == nil {
		diff = append(diff, line("+", "%s", where))
	} else {
		diff = append(diff, line(" ", "%s, as it is", where))
	}
	if d.found.volume == nil {
		diff = append(diff, line("+", "volume %s", volumeName),
			line("+", "access policy: people's devices reach everything, and servers reach each other but not people's devices"))
	} else {
		diff = append(diff, line(" ", "volume %s with the data of %s, written by Headscale %s", volumeName, d.marker.Domain, d.marker.Version),
			line(" ", "its devices, join keys and access policy come back as they were when it was kept or backed up, those deleted since included"),
			line(" ", "its devices use the relays that it had: %s", d.relayNames()),
			line("-", "every other API key of the server"))
	}
	diff = append(diff, line("+", "API key, sealed on this host and renewed before it ends"))
	if d.relays.Tailscale && text == "" {
		diff = append(diff, line(" ", "Tailscale's relay list cannot be read now, so the one of %s stays", from.UTC().Format("2 Jan 2006")))
	}
	return core.PlanOutcome{Diff: diff, StateHash: d.hash()}, nil
}

func (d deployment) relayNames() string {
	var names []string
	if d.relays.Tailscale {
		names = append(names, "Tailscale's")
	}
	for _, r := range d.relays.Relays {
		names = append(names, r.Name)
	}
	return strings.Join(names, ", ")
}

// hash covers what is made and what it is made from. The relay list and where the name leads change by themselves.
func (d deployment) hash() string {
	return stateHash(Image, d.domain, d.baseDomain, d.subnet, d.found.ids(), d.marker)
}

func (h runHandler) Apply(ctx context.Context, env core.Env, in wire.RunInput) (wire.Run, error) {
	d, err := h.prepare(ctx, env, in)
	if err != nil {
		return wire.Run{}, err
	}
	seq, err := env.Effects.Intend(ctx, core.Effect{
		Kind: core.EffectCreate, Resource: resourceNoun + "?" + d.domain, Recovery: &core.RecoveryID{Kind: "name", Value: d.domain},
		Local: true, InverseLocal: true, Before: absent(),
	}, nil)
	if err != nil {
		return wire.Run{}, err
	}
	now := env.Clock.Now()
	r := &row{Domain: d.domain, BaseDomain: d.baseDomain, Subnet: d.subnet, Address: addressIn(d.subnet), Image: Image, ContainerID: d.found.ids().container,
		Phase: wire.PhaseCreating, ChangeID: env.ChangeID, CreatedAt: now}
	if err := saveRow(ctx, env.DB, now, r); err != nil {
		return wire.Run{}, err
	}
	if err := h.deploy(ctx, env, r, d); err != nil {
		h.m.explain(ctx, env, err, "the server was not ready within "+strconv.Itoa(int(runTime.Minutes()))+" minutes")
		return wire.Run{}, err
	}
	obs, err := h.Observe(ctx, env, core.Effect{ChangeID: env.ChangeID, State: core.EffectIntended})
	if err != nil {
		return wire.Run{}, err
	}
	return runOf(r), env.Effects.Made(ctx, seq, obs.Resource, obs.Current)
}

// deploy makes the server of r out of nothing or out of what an earlier installation left, and records it as ready at
// its end.
func (h runHandler) deploy(ctx context.Context, env core.Env, r *row, d deployment) error {
	docker := h.m.d.docker
	if r.Relays = d.relays.Relays; d.relays.Tailscale {
		r.RelaysFrom = env.Clock.Now()
	}
	files, err := h.m.config(ctx, env, r, d.found.volume)
	if err != nil {
		return err
	}
	if err := h.m.ensureImage(ctx, env, r.Image); err != nil {
		return err
	}
	// The pull can take minutes. What somebody else gave these names meanwhile must not be taken away with the server.
	now, err := h.m.objects(ctx)
	if err != nil {
		return err
	}
	if now.ids() != d.found.ids() {
		return refuse(errcode.DockerInUse, "the container, the network or the volume named %s changed while the image was pulled; plan the deployment again", containerName)
	}
	if err := h.m.refuseHeld(ctx); err != nil {
		return err
	}
	r.MadeNetwork, r.MadeVolume = d.found.network == nil, d.found.volume == nil
	r.FoundRan = now.container != nil && now.container.State.Running
	if err := saveRow(ctx, env.DB, env.Clock.Now(), r); err != nil {
		return err
	}
	if d.found.container != nil {
		if err := h.m.dropContainer(ctx); err != nil {
			return err
		}
	}
	if d.found.network == nil {
		if _, err := docker.CreateNetwork(ctx, networkOf(r.Subnet)); err != nil {
			return dockerError("create the network "+networkName, err)
		}
	}
	if d.found.volume == nil {
		if _, err := docker.CreateVolume(ctx, dockerapi.VolumeCreate{Name: volumeName, Labels: labels()}); err != nil {
			return dockerError("create the volume "+volumeName, err)
		}
	}
	id, err := docker.CreateContainer(ctx, containerOf(r))
	if err != nil {
		return dockerError("create the container "+containerName, err)
	}
	if d.found.volume == nil {
		files = append(files, file{name: dataDir, mode: 0o700, owner: serverUser})
	}
	if err := h.m.put(ctx, env, files); err != nil {
		return err
	}
	if _, err := docker.StartContainer(ctx, containerName); err != nil {
		return dockerError("start the container "+containerName, err)
	}
	if err := h.m.awaitHealthy(ctx, r); err != nil {
		return err
	}
	if err := h.m.makeKey(ctx, env, r); err != nil {
		return err
	}
	if err := h.m.soleKey(ctx, env, r); err != nil {
		return err
	}
	if err := h.ensurePolicy(ctx, env, r); err != nil {
		return err
	}
	r.Phase, r.ContainerID = wire.PhaseReady, id
	return saveRow(ctx, env.DB, env.Clock.Now(), r)
}

// ensurePolicy gives a server without an access policy the first one. Without any, every device would reach every other.
func (h runHandler) ensurePolicy(ctx context.Context, env core.Env, r *row) error {
	api, err := h.m.client(env, r)
	if err != nil {
		return err
	}
	if _, err = api.Policy(ctx); errors.Is(err, hsapi.ErrNoPolicy) {
		if err = api.CheckPolicy(ctx, firstPolicy); err == nil {
			_, err = api.SetPolicy(ctx, firstPolicy)
		}
	}
	return h.m.answer(ctx, env, r, err)
}

func (h runHandler) Verify(ctx context.Context, env core.Env, in wire.RunInput, _ wire.Run) error {
	r, api, err := h.m.open(ctx, env)
	if err != nil {
		return err
	}
	c, err := h.m.d.docker.InspectContainer(ctx, containerName)
	switch {
	case err != nil:
		return dockerError("look for the container "+containerName, err)
	case !c.State.Running || c.Config.Image != Image || r.Domain != in.Domain:
		return refuse(errcode.HeadscaleNotReady, "the container %s does not run Headscale %s for %s", containerName, releaseOf(Image), in.Domain)
	}
	if err = api.Health(ctx); err == nil {
		if err = api.Check(ctx); err == nil {
			_, err = api.Policy(ctx)
		}
	}
	return h.m.answer(ctx, env, r, err)
}

func absent() core.StateDoc { return core.StateDoc{State: json.RawMessage("null")} }

// newest are the highest ids that the server has given to a user and to a device. Ids only grow, so a later one shows
// that somebody was added.
type newest struct {
	User uint64 `json:"user"`
	Node uint64 `json:"node"`
}

func newestOf(ctx context.Context, api hsapi.API) (n newest, users []hsapi.User, nodes []hsapi.Node, err error) {
	if users, err = api.Users(ctx); err != nil {
		return n, nil, nil, err
	}
	if nodes, err = api.Nodes(ctx); err != nil {
		return n, nil, nil, err
	}
	for _, u := range users {
		n.User = max(n.User, number(u.ID))
	}
	for _, d := range nodes {
		n.Node = max(n.Node, number(d.ID))
	}
	return n, users, nodes, nil
}

// number is an id, which the server writes as text. What is none is higher than each, so that it counts as added.
func number(id string) uint64 {
	n, err := strconv.ParseUint(id, 10, 64)
	if err != nil {
		return ^uint64(0)
	}
	return n
}

// Observe finds the server that the change made. It counts as made once it is ready: what is less, Recover takes away.
// With a server that has just been made goes who is in it, for the undo.
func (h runHandler) Observe(ctx context.Context, env core.Env, e core.Effect) (core.Observation, error) {
	r, err := loadRow(ctx, env.DB)
	if err != nil {
		return core.Observation{}, err
	}
	first := e.State == core.EffectIntended
	if r == nil || r.ChangeID != e.ChangeID || first && r.Phase != wire.PhaseReady {
		return core.Observation{Current: absent()}, nil
	}
	state, err := json.Marshal(map[string]string{"domain": r.Domain, "baseDomain": r.BaseDomain, "address": r.Address.String()})
	if err != nil {
		return core.Observation{}, err
	}
	doc := core.StateDoc{State: state}
	if first {
		var n newest
		api, err := h.m.client(env, r)
		if err == nil {
			n, _, _, err = newestOf(ctx, api)
		}
		if err != nil {
			// The undo then takes everybody who is in the network for added since, and refuses.
			env.Log.Warn("headscale: read who is in the new network", "error", err)
		}
		if doc.Version, err = json.Marshal(n); err != nil {
			return core.Observation{}, err
		}
	}
	return core.Observation{Current: doc, Resource: resourceNoun + r.Domain, Matches: 1, Exclusive: true}, nil
}

// Recover ends a deployment that failed or was cut off: one that got as far as a server that is ready is complete, and
// of any other nothing stays that it made.
func (h runHandler) Recover(ctx context.Context, env core.Env) (core.RecoveryOutcome, error) {
	r, err := loadRow(ctx, env.DB)
	if err != nil {
		return core.RecoveryOutcome{}, err
	}
	if r == nil || r.ChangeID != env.ChangeID {
		return core.RecoveryOutcome{State: core.RecoveryFailed, Reason: "this host changed since the plan was made; plan it again"}, nil
	}
	if r.Phase == wire.PhaseReady {
		out, err := json.Marshal(runOf(r))
		return core.RecoveryOutcome{State: core.RecoveryCompleted, Output: out}, err
	}
	reason := r.Failure
	if reason == "" {
		reason = "the agent stopped while the server was being deployed"
	}
	if err := h.m.takeBack(ctx, env, r); err != nil {
		return core.RecoveryOutcome{}, err
	}
	return core.RecoveryOutcome{State: core.RecoveryFailed, Reason: reason}, nil
}

// takeBack removes what the deployment of r made. A network or a volume that was there before stays, and so does the
// server of an earlier installation while the deployment has not replaced it: the record names its container until then.
// When the deployment had begun to take that away, it is started again, once a stop that Docker still works on is over.
func (m module) takeBack(ctx context.Context, env core.Env, r *row) error {
	c, err := m.d.docker.InspectContainer(ctx, containerName)
	switch {
	case dockerapi.IsNotFound(err):
		err = nil
	case err != nil:
		return dockerError("look for the container "+containerName, err)
	case c.ID != r.ContainerID && c.Config.Labels[core.LabelModule] == ID:
		err = m.dropContainer(ctx)
	case c.ID == r.ContainerID && r.FoundRan:
		if err = m.d.docker.RestartContainer(ctx, containerName, stopGrace); err != nil {
			err = dockerError("start the container "+containerName, err)
		}
	}
	if err == nil && r.MadeNetwork {
		err = m.dropNetwork(ctx)
	}
	if err == nil && r.MadeVolume {
		err = m.dropVolume(ctx)
	}
	if err != nil {
		return err
	}
	return forget(ctx, env.DB)
}

// UndoCheck refuses once somebody was added to the network since, who would lose it, or while another container is in it.
func (h runHandler) UndoCheck(ctx context.Context, env core.Env, effects []core.Effect) error {
	r, err := h.m.deployed(ctx, env)
	if err != nil {
		return err
	}
	if r.ChangeID != env.ChangeID {
		return nil // another server runs since, and the engine refuses for that
	}
	for _, e := range effects {
		if e.State == core.EffectMade && e.Post != nil {
			if err := h.undoable(ctx, env, r, e.Post.Version); err != nil {
				return err
			}
		}
	}
	return nil
}

func (h runHandler) undoable(ctx context.Context, env core.Env, r *row, version json.RawMessage) error {
	if err := unpublished(ctx, env, r); err != nil {
		return err
	}
	if r.MadeNetwork {
		if err := h.m.alone(ctx, r); err != nil {
			return err
		}
	}
	var then newest
	if len(version) > 0 {
		if err := json.Unmarshal(version, &then); err != nil {
			return fmt.Errorf("headscale: read who was in the network when it was deployed: %w", err)
		}
	}
	api, err := h.m.client(env, r)
	if err != nil {
		return err
	}
	_, users, nodes, err := newestOf(ctx, api)
	if err != nil {
		return h.m.answer(ctx, env, r, err)
	}
	var added []string
	for _, u := range users {
		if number(u.ID) > then.User {
			added = append(added, "the user "+u.Name)
		}
	}
	for _, d := range nodes {
		if number(d.ID) > then.Node {
			added = append(added, "the device "+d.Name)
		}
	}
	if len(added) > 0 {
		return refuse(errcode.HeadscaleInUse, "%s was added to %s since it was deployed; remove the server instead, which names what that costs", some(added, 3), r.Domain)
	}
	return nil
}

// unpublished refuses to take a server away that is still published: nobody could remove what Nginx Proxy Manager keeps
// for it then.
func unpublished(ctx context.Context, env core.Env, r *row) error {
	proxy, err := proxyOf(ctx, env.DB)
	if err == nil && proxy == wire.ProxyNPM {
		err = refuse(errcode.HeadscaleInUse, "%s is still published through Nginx Proxy Manager; stop publishing it first", r.Domain)
	}
	return err
}

// alone refuses to remove the server's network from under other containers.
func (m module) alone(ctx context.Context, r *row) error {
	names, err := m.others(ctx)
	if err == nil && len(names) > 0 {
		err = refuse(errcode.HeadscaleInUse, "the Docker network of %s is still used by %s; take that off it first", r.Domain, strings.Join(names, ", "))
	}
	return err
}

// some names the first of many and counts the rest.
func some(names []string, most int) string {
	if len(names) <= most {
		return strings.Join(names, ", ")
	}
	return strings.Join(names[:most], ", ") + " and " + strconv.Itoa(len(names)-most) + " more"
}

// Inverse takes the server away again. The row is back in the phase of a server that is being made while that lasts, so
// that an undo that was cut off goes on where it stopped instead of asking a server that is gone.
func (h runHandler) Inverse(ctx context.Context, env core.Env, e core.Effect) (core.InverseResult, error) {
	r, err := h.m.deployed(ctx, env)
	if err != nil {
		return core.InverseResult{}, core.Definite(err)
	}
	if r.Phase != wire.PhaseCreating {
		var version json.RawMessage
		if e.Post != nil {
			version = e.Post.Version
		}
		if err := h.undoable(ctx, env, r, version); err != nil {
			return core.InverseResult{}, core.Definite(err)
		}
		r.Phase, r.ContainerID = wire.PhaseCreating, ""
		if err := saveRow(ctx, env.DB, env.Clock.Now(), r); err != nil {
			return core.InverseResult{}, core.Definite(err)
		}
	}
	return core.InverseResult{}, h.m.takeBack(ctx, env, r)
}
