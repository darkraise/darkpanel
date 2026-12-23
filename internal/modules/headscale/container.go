package headscale

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/backups"
	"github.com/darkraise/darkpanel/internal/modules/docker/registryauth"
	"github.com/darkraise/darkpanel/internal/modules/headscale/hsapi"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
	"github.com/darkraise/darkpanel/internal/platform"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
	"github.com/darkraise/darkpanel/internal/platform/subnets"
)

// said is what a person reads of an error.
func said(err error) string {
	e := errcode.From(err)
	if e.Detail == "" {
		return e.Code.Title()
	}
	return e.Detail
}

func refuse(code errcode.Code, format string, args ...any) error {
	return errcode.New(code, fmt.Sprintf(format, args...))
}

func invalid(field, message string) error {
	return &errcode.Error{Code: errcode.InvalidInput, Detail: message, Fields: []errcode.FieldError{{Path: field, Message: message}}}
}

// dockerError is a call that Docker did not do, as a person reads it.
func dockerError(what string, err error) error {
	switch {
	case errors.Is(err, dockerapi.ErrUnavailable):
		return errcode.Wrap(errcode.DockerEngineUnavailable, err, "the Docker Engine is not reachable")
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("headscale: %s: %w", what, err)
	}
	code, reason := errcode.Unavailable, err.Error()
	var refused *dockerapi.APIError
	if errors.As(err, &refused) {
		reason = refused.Message
	}
	if dockerapi.IsConflict(err) {
		code = errcode.DockerInUse
	}
	return errcode.Wrap(code, err, "Docker could not "+what+": "+hsapi.Line(strings.TrimPrefix(reason, "dockerapi: ")))
}

// objects are what has the module's names in Docker, nil where nothing has.
type objects struct {
	container *dockerapi.ContainerJSON
	network   *dockerapi.Network
	volume    *dockerapi.Volume
}

// identities tell objects apart from later ones of the same names, "" for one that is not there.
type identities struct{ container, network, volume string }

func (o objects) ids() (i identities) {
	if o.container != nil {
		i.container = o.container.ID
	}
	if o.network != nil {
		i.network = o.network.ID
	}
	if o.volume != nil {
		i.volume = "made " + o.volume.CreatedAt
	}
	return i
}

// objects refuses a container or a network that somebody else made. The volume needs no label, since one that was
// restored from a backup has none.
func (m module) objects(ctx context.Context) (objects, error) {
	var o objects
	foreign := func(kind, name string, labels map[string]string) error {
		if labels[core.LabelModule] == ID {
			return nil
		}
		return refuse(errcode.DockerInUse, "a Docker %s named %s exists that Darkpanel did not create; remove or rename it", kind, name)
	}
	if c, err := m.d.docker.InspectContainer(ctx, containerName); err == nil {
		if err := foreign("container", containerName, c.Config.Labels); err != nil {
			return o, err
		}
		o.container = &c
	} else if !dockerapi.IsNotFound(err) {
		return o, dockerError("look for the container "+containerName, err)
	}
	if n, err := m.d.docker.InspectNetwork(ctx, networkName); err == nil {
		if err := foreign("network", networkName, n.Labels); err != nil {
			return o, err
		}
		o.network = &n
	} else if !dockerapi.IsNotFound(err) {
		return o, dockerError("look for the network "+networkName, err)
	}
	if v, err := m.d.docker.InspectVolume(ctx, volumeName); err == nil {
		o.volume = &v
	} else if !dockerapi.IsNotFound(err) {
		return o, dockerError("look for the volume "+volumeName, err)
	}
	return o, nil
}

// subnetOf is the range of a network that the module made.
func subnetOf(n *dockerapi.Network) (netip.Prefix, bool) {
	for _, c := range n.IPAM.Config {
		if c.Subnet.IsValid() && c.Subnet.Addr().Is4() && c.Subnet.Bits() == networkBits {
			return c.Subnet, true
		}
	}
	return netip.Prefix{}, false
}

// freeSubnet is a range for the server's network that this host uses for nothing else.
func (m module) freeSubnet(ctx context.Context) (netip.Prefix, error) {
	taken, err := subnets.Taken(ctx, m.d.docker, m.d.routes, m.d.interfaces)
	if err != nil {
		return netip.Prefix{}, errcode.Wrap(errcode.Unavailable, err, "the ranges of addresses that this host uses cannot be read")
	}
	subnet, ok := subnets.Free(networkPools, networkBits, taken)
	if !ok {
		return netip.Prefix{}, refuse(errcode.DockerInUse, "this host uses all of %s and %s, so there is no range for the server's network", networkPools[0], networkPools[1])
	}
	return subnet, nil
}

// others are the containers beside the server's that are on its network, by name. A stopped one counts: it would not
// start again without the network.
func (m module) others(ctx context.Context) ([]string, error) {
	list, err := m.d.docker.ListContainers(ctx, dockerapi.ListContainersOptions{All: true, Filters: dockerapi.Filters{"network": {networkName}}})
	if err != nil {
		return nil, dockerError("list the containers on the network "+networkName, err)
	}
	return slices.DeleteFunc(names(list), func(name string) bool { return name == containerName }), nil
}

// names are those of containers, in order.
func names(list []dockerapi.ContainerSummary) []string {
	out := make([]string, len(list))
	for i, c := range list {
		if out[i] = c.ID; len(c.Names) > 0 {
			out[i] = strings.TrimPrefix(c.Names[0], "/")
		}
	}
	slices.Sort(out)
	return out
}

// ensureImage pulls an image that the host does not have, with the host's sign-in to its registry if it has one.
func (m module) ensureImage(ctx context.Context, env core.Env, ref string) error {
	_, err := m.d.docker.InspectImage(ctx, ref)
	if err == nil {
		return nil
	}
	if !dockerapi.IsNotFound(err) {
		return dockerError("look for the image "+ref, err)
	}
	err = registryauth.New(env, m.d.docker, m.d.lstat, m.d.readFile).Ask(ctx, ref, func(auth dockerapi.RegistryAuth) error {
		return m.d.docker.Pull(ctx, ref, auth)
	})
	var answered *errcode.Error
	if err == nil || errors.As(err, &answered) {
		return err
	}
	return dockerError("pull the image "+ref, err)
}

// dropContainer stops the server's container, so that the server closes its database, and removes it.
func (m module) dropContainer(ctx context.Context) error {
	if _, err := m.d.docker.StopContainer(ctx, containerName, stopGrace); err != nil && !dockerapi.IsNotFound(err) {
		return dockerError("stop the container "+containerName, err)
	}
	if err := m.d.docker.RemoveContainer(ctx, containerName, dockerapi.RemoveContainerOptions{Force: true}); err != nil && !dockerapi.IsNotFound(err) {
		return dockerError("remove the container "+containerName, err)
	}
	return nil
}

func (m module) dropNetwork(ctx context.Context) error {
	if err := m.d.docker.RemoveNetwork(ctx, networkName); err != nil && !dockerapi.IsNotFound(err) {
		return dockerError("remove the network "+networkName, err)
	}
	return nil
}

func (m module) dropVolume(ctx context.Context) error {
	if err := m.d.docker.RemoveVolume(ctx, volumeName, false); err != nil && !dockerapi.IsNotFound(err) {
		return dockerError("remove the volume "+volumeName, err)
	}
	return nil
}

// noVolume says that the server's volume is gone, and how to get it back.
func noVolume() error {
	return refuse(errcode.HeadscaleDataMissing, "the volume %s does not exist; create it on the Docker tab, restore it in place on the Backups tab, "+
		"then press Start, or remove the server and deploy it again", volumeName)
}

// refuseHeld refuses while a backup run or a restore works on the server's volume. The key of the container, which these
// hold too, keeps nobody off while there is no container.
func (m module) refuseHeld(ctx context.Context) error { return m.d.held(ctx, "", volumeName) }

func (m module) volume(ctx context.Context) (*dockerapi.Volume, error) {
	v, err := m.d.docker.InspectVolume(ctx, volumeName)
	switch {
	case dockerapi.IsNotFound(err):
		return nil, noVolume()
	case err != nil:
		return nil, dockerError("look for the volume "+volumeName, err)
	}
	return &v, nil
}

// mounting are the containers beside the server's that have its volume, by name.
func (m module) mounting(ctx context.Context) ([]string, error) {
	list, err := m.d.docker.ListContainers(ctx, dockerapi.ListContainersOptions{All: true, Filters: dockerapi.Filters{"volume": {volumeName}}})
	if err != nil {
		return nil, dockerError("list the containers with the volume "+volumeName, err)
	}
	return slices.DeleteFunc(names(list), func(name string) bool { return name == containerName }), nil
}

// soleUser refuses while another container has the server's volume, which could then not be taken away.
func (m module) soleUser(ctx context.Context) error {
	names, err := m.mounting(ctx)
	if err == nil && len(names) > 0 {
		err = refuse(errcode.HeadscaleInUse, "the volume %s is also used by %s; take that off it first", volumeName, strings.Join(names, ", "))
	}
	return err
}

// remake puts the container that r describes in the place of the one that is there, and files into the volume. data is
// an archive of the data directory that goes there too; nil leaves the data as it is.
func (m module) remake(ctx context.Context, env core.Env, r *row, files []file, data []byte) error {
	if err := m.dropContainer(ctx); err != nil {
		return err
	}
	id, err := m.d.docker.CreateContainer(ctx, containerOf(r))
	if err != nil {
		return dockerError("create the container "+containerName, err)
	}
	r.ContainerID = id
	if err := m.put(ctx, env, files); err != nil || data == nil {
		return err
	}
	if err := m.d.docker.CopyToContainer(ctx, containerName, volumePath, bytes.NewReader(data)); err != nil {
		return dockerError("write the server's data", err)
	}
	return nil
}

// begin starts the server of r, or starts it again, and waits until it answers.
func (m module) begin(ctx context.Context, r *row) error {
	if err := m.d.docker.RestartContainer(ctx, containerName, stopGrace); err != nil {
		return dockerError("start the container "+containerName, err)
	}
	return m.awaitHealthy(ctx, r)
}

// explain records why a change of the server failed for Recover, which ends the change. An agent that is stopped says
// nothing; late is what a change says that ran out of time.
func (m module) explain(ctx context.Context, env core.Env, cause error, late string) {
	text := said(cause)
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		text = late
	case ctx.Err() != nil:
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := saveFailure(ctx, env.DB, text); err != nil {
		env.Log.Warn("headscale: a change of the server failed", "cause", cause, "error", err)
	}
}

// put writes files into the volume through the server's container, which may be stopped.
func (m module) put(ctx context.Context, env core.Env, files []file) error {
	packed, err := archive(files, env.Clock.Now())
	if err != nil {
		return err
	}
	if err := m.d.docker.CopyToContainer(ctx, containerName, volumePath, packed); err != nil {
		return dockerError("write the server's configuration", err)
	}
	return nil
}

// kept reads a file of the volume v, which may hold what anybody put into a backup: a link or a pipe in its place is
// refused.
func kept(v *dockerapi.Volume, name string, most int64) ([]byte, error) {
	return platform.ReadRegularFileBeneath(v.Mountpoint, name, most)
}

// keptRelays reports whether the volume v has a file with Tailscale's relays, and when that was written.
func keptRelays(v *dockerapi.Volume) (written time.Time, ok bool) {
	text, err := kept(v, relaysFile, maxRelayFile)
	if err != nil || len(text) <= len(noRelays) {
		return time.Time{}, false
	}
	info, err := os.Stat(filepath.Join(v.Mountpoint, relaysFile))
	if err != nil {
		return time.Time{}, false
	}
	return info.ModTime(), true
}

// relays returns the file with Tailscale's relays, read anew, and when. When the list cannot be read and the volume v
// has a file from before, it returns "" and that file's time, and the server goes on with it.
func (m module) relays(ctx context.Context, env core.Env, v *dockerapi.Volume) (text string, from time.Time, err error) {
	list, err := m.d.relayList(ctx)
	var regions []region
	if err == nil {
		regions, err = relayRegions(list)
	}
	if err == nil {
		if text, err = relayFile(regions); err == nil {
			return text, env.Clock.Now(), nil
		}
	}
	if v != nil {
		if written, ok := keptRelays(v); ok {
			return "", written, nil
		}
	}
	return "", time.Time{}, errcode.Wrap(errcode.HeadscaleRelaysUnreachable, err,
		"this host cannot read "+relayList+", and Headscale does not start without a relay")
}

// errUnsent marks a call that never left for the server.
var errUnsent = errors.New("headscale: nothing was sent to the server")

// toServer opens connections to the server of r and to nobody else who has its address: before each one Docker says
// that the module's own container runs and holds it. So the API key reaches no other program, and a call answers at once
// while the container is stopped.
func (m module) toServer(r *row) hsapi.Dial {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		c, err := m.d.docker.InspectContainer(ctx, containerName)
		if err == nil && (!c.State.Running || c.State.Restarting || c.Config.Labels[core.LabelModule] != ID || holds(&c) != r.Address) {
			err = errors.New("its container does not run, or another one has its place")
		}
		var conn net.Conn
		if err == nil {
			conn, err = m.d.dial(ctx, network, address)
		}
		if err != nil {
			return nil, fmt.Errorf("%w: %w", errUnsent, err)
		}
		return conn, nil
	}
}

// holds is the address of a container in the server's network, the zero one when it has none.
func holds(c *dockerapi.ContainerJSON) netip.Addr {
	if e := c.NetworkSettings.Networks[networkName]; e != nil {
		return e.IPAddress.Unmap()
	}
	return netip.Addr{}
}

// deployed returns the server of this host, and refuses when it has none.
func (m module) deployed(ctx context.Context, env core.Env) (*row, error) {
	r, err := loadRow(ctx, env.DB)
	if err == nil && r == nil {
		err = refuse(errcode.HeadscaleNotDeployed, "this host runs no Headscale server")
	}
	return r, err
}

// client asks the server of r with the API key that Darkpanel holds.
func (m module) client(env core.Env, r *row) (hsapi.API, error) {
	key, err := env.Sealer.Open(keyAD, r.APIKeyCT)
	if err != nil {
		return nil, errcode.Wrap(errcode.HeadscaleNotReady, err, "the API key that Darkpanel holds cannot be opened; renew it")
	}
	return hsapi.New(m.d.base(r.Address), string(key), m.toServer(r)), nil
}

// open returns the server and what asks it, for an action that needs it ready.
func (m module) open(ctx context.Context, env core.Env) (*row, hsapi.API, error) {
	r, err := m.deployed(ctx, env)
	if err != nil {
		return nil, nil, err
	}
	if r.Phase != wire.PhaseReady {
		return nil, nil, refuse(errcode.HeadscaleNotReady, "%s", m.trouble(ctx, env, r))
	}
	api, err := m.client(env, r)
	return r, api, err
}

// answer is a failed call of the server as a person reads it: the server's own refusal, or what keeps it from answering.
func (m module) answer(ctx context.Context, env core.Env, r *row, err error) error {
	switch {
	case err == nil, hsapi.Answered(err), errors.Is(ctx.Err(), context.Canceled):
		return err
	case ctx.Err() != nil:
		return errcode.Wrap(errcode.HeadscaleNotReady, err, "the server did not answer in time")
	}
	return errcode.Wrap(errcode.HeadscaleNotReady, err, m.trouble(ctx, env, r))
}

// standing is what the server's container does, and why it does not run.
type standing struct {
	container   string // one of wire's
	busy        string // one of wire's
	line        string // the end of its log, or what is missing
	dataMissing bool
	crashes     int // how often Docker started it again, after which it may run well
}

func (m module) standing(ctx context.Context, env core.Env) (standing, error) {
	c, err := m.d.docker.InspectContainer(ctx, containerName)
	if dockerapi.IsNotFound(err) {
		s := standing{container: wire.ContainerMissing}
		if s.busy, err = m.busy(ctx, env); err != nil || s.busy != "" {
			return s, err
		}
		s.line = "the container is gone; the data is still there"
		if _, err := m.d.docker.InspectVolume(ctx, volumeName); dockerapi.IsNotFound(err) {
			s.dataMissing, s.line = true, "the data is gone"
		} else if err != nil {
			return s, dockerError("look for the volume "+volumeName, err)
		}
		return s, nil
	}
	if err != nil {
		return standing{}, dockerError("look for the container "+containerName, err)
	}
	s := standing{container: wire.ContainerStopped, crashes: c.RestartCount}
	switch {
	case c.State.Restarting:
		s.container = wire.ContainerRestarting
	case c.State.Running:
		s.container = wire.ContainerRunning
		return s, nil
	}
	if s.busy, err = m.busy(ctx, env); err != nil || s.busy != "" {
		return s, err
	}
	s.line = m.lastLine(ctx)
	return s, nil
}

// busy says whether a backup or a restore has the server stopped. It holds the container's lock key then, or works on the
// data of a server whose container is gone.
func (m module) busy(ctx context.Context, env core.Env) (string, error) {
	var owner, action string
	err := env.DB.Read().QueryRowContext(ctx,
		"SELECT l.owner, coalesce(c.action, '') FROM core_locks l LEFT JOIN core_changes c ON c.id = l.owner WHERE l.key = ?", lockKey).Scan(&owner, &action)
	switch {
	case err != nil && !errors.Is(err, sql.ErrNoRows):
		return "", fmt.Errorf("headscale: read the lock of the container: %w", err)
	case strings.HasPrefix(owner, "backup-run:"):
		return wire.BusyBackup, nil
	case action == "backups.restore.inplace":
		return wire.BusyRestore, nil
	}
	switch err := m.refuseHeld(ctx); {
	case err == nil:
		return "", nil
	case errors.Is(err, backups.ErrRestoring):
		return wire.BusyRestore, nil
	case errcode.From(err).Code == errcode.BackupsBusy:
		return wire.BusyBackup, nil
	default:
		return "", err
	}
}

// lastLine is the end of the log of the server's container, "" when there is none.
func (m module) lastLine(ctx context.Context) string {
	log, err := m.d.docker.LogTail(ctx, containerName)
	if err != nil {
		return ""
	}
	return lastErrorLine(log)
}

// lastErrorLine is what the server wrote last, as one line for a person. It writes JSON while it runs and plain text
// when it gives up.
func lastErrorLine(log []byte) string {
	for _, line := range slices.Backward(strings.Split(string(log), "\n")) {
		var entry struct{ Message, Error string }
		if json.Unmarshal([]byte(line), &entry) == nil && entry.Message+entry.Error != "" {
			line = strings.Trim(entry.Message+": "+entry.Error, ": ")
		}
		if line = hsapi.Line(line); line != "" {
			return line
		}
	}
	return ""
}

// trouble is why the server cannot be asked.
func (m module) trouble(ctx context.Context, env core.Env, r *row) string {
	switch r.Phase {
	case wire.PhaseCreating:
		return "the server is being set up"
	case wire.PhaseUpdating:
		return "the server is being updated"
	}
	s, err := m.standing(ctx, env)
	switch {
	case err != nil:
		return said(err)
	case s.busy != "":
		return "the container is stopped for a " + s.busy
	case s.container == wire.ContainerRestarting:
		return "the container fails to start: " + s.line
	case s.container == wire.ContainerRunning && s.crashes > 0:
		return "the container fails to start: " + m.lastLine(ctx)
	case s.container == wire.ContainerStopped:
		return "the container is stopped"
	case s.container == wire.ContainerMissing:
		return s.line
	}
	return fmt.Sprintf("the container runs, but does not answer at %s:%d", r.Address, serverPort)
}

// healthy asks a server on this host, which answers at once or not at all.
func healthy(ctx context.Context, api hsapi.API) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return api.Health(ctx)
}

// awaitHealthy waits until the server of r answers in its container.
func (m module) awaitHealthy(ctx context.Context, r *row) error {
	api := hsapi.New(m.d.base(r.Address), "", m.toServer(r))
	deadline, crashes := time.Now().Add(m.d.healthWait), -1
	for {
		err := healthy(ctx, api)
		if err == nil || ctx.Err() != nil {
			return errors.Join(err, ctx.Err())
		}
		c, ierr := m.d.docker.InspectContainer(ctx, containerName)
		if ierr != nil {
			return dockerError("look for the container "+containerName, ierr)
		}
		if crashes < 0 {
			crashes = c.RestartCount
		}
		late := time.Now().After(deadline)
		switch {
		case !c.State.Running && !c.State.Restarting, c.RestartCount > crashes+1, late && c.State.Restarting:
			return refuse(errcode.HeadscaleNotReady, "the container fails to start: %s", m.lastLine(ctx))
		case late && hsapi.Answered(err):
			return refuse(errcode.HeadscaleNotReady, "the server runs, but says that it is not healthy: %s", m.lastLine(ctx))
		case late:
			return refuse(errcode.HeadscaleNotReady, "the server runs, but this host cannot reach it at %s:%d; does its firewall block outgoing connections?",
				r.Address, serverPort)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(m.d.healthPoll):
		}
	}
}
