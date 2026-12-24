package firewall

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerread"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/modules/firewall/model"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
)

const (
	dfUnreachable = "the Docker daemon is not reachable"
	dfUnlisted    = "Docker's containers and networks could not be read; the agent's log says why"
)

// gatePath is Darkpanel's nftables table as text, which a unit loads at boot.
const gatePath = "/etc/ufw/darkpanel-docker.nft"

const (
	// DockerSocket waits at Docker's socket while dockerService does not run.
	DockerSocket  = "docker.socket"
	dockerService = "docker.service"
)

// DockerUnits are the units whose state MayAskDocker reads: the manifest of a module
// that calls it declares them.
func DockerUnits() []core.ExternalUnit {
	return []core.ExternalUnit{{Name: DockerSocket, Ops: []string{core.UnitOpState}}, {Name: dockerService, Ops: []string{core.UnitOpState}}}
}

// ErrDockerStopped is MayAskDocker's error for a Docker that somebody has stopped.
var ErrDockerStopped = errors.New("Docker is stopped") //nolint:staticcheck // ST1005: a name, in a text that the pages show

// errDockerHangs is the error for a Docker that has not answered within exposureDaemon.
var errDockerHangs = errors.New("Docker did not answer in time") //nolint:staticcheck // ST1005: a name, in a text that the pages show

// MayAskDocker returns why Docker is to be left alone. While it is stopped and
// systemd waits at its socket, a connection would start it, and one that comes
// while Docker stops stays in line there and starts it again right afterwards.
func MayAskDocker(ctx context.Context, units core.Units) error {
	if units == nil {
		return nil
	}
	socket, err := units.State(ctx, DockerSocket)
	if errors.Is(err, core.ErrNoUnits) {
		return nil
	}
	if err != nil {
		return err
	}
	service, err := units.State(ctx, dockerService)
	if err == nil && (socket.SubState == "listening" || service.ActiveState == "deactivating") {
		err = ErrDockerStopped
	}
	return err
}

// DockerStopped reports whether somebody has stopped Docker, so that any question
// to it would start it again.
func DockerStopped(ctx context.Context, env core.Env) bool {
	return errors.Is(MayAskDocker(ctx, env.Units), ErrDockerStopped)
}

// awaitDockerEvery is how often AwaitDocker looks whether Docker runs again.
const awaitDockerEvery = 10 * time.Second

// AwaitDocker returns once Docker may be asked, and whether that took a while, in
// which case the caller has missed events. A watch that failed on a stopped Docker
// instead would be tried again ever more seldom, and miss its start by minutes.
func AwaitDocker(ctx context.Context, env core.Env) (waited bool, err error) {
	for {
		if err = MayAskDocker(ctx, env.Units); !errors.Is(err, ErrDockerStopped) {
			return waited, err
		}
		waited = true
		look := make(chan struct{})
		timer := env.Clock.AfterFunc(awaitDockerEvery, func() { close(look) })
		select {
		case <-ctx.Done():
			timer.Stop()
			return waited, ctx.Err()
		case <-look:
		}
	}
}

// dockerState is everything the Docker integration reads before it decides
// or changes anything: the daemon's detection and facts, the stored
// configuration and container rules, the block those realize and the host's
// interfaces. With the daemon unreachable, available is false, reason says
// why, det and facts are empty, and the stored parts are still filled.
type dockerState struct {
	available  bool
	reason     string // why Docker is unavailable
	det        dockerfw.Detection
	facts      dockerfw.Facts
	cfg        dockerConfig
	rows       []dockerfw.ContainerRule
	realized   dockerfw.Realized
	interfaces []netstat.Interface

	// The rest is known without the daemon too, but for nftMissing. The zero
	// values are those of a host whose Docker uses iptables.
	backend    dockerfw.Backend // the one in use, "" for iptables
	start      dockerread.Start // Docker's next start
	startErr   error            // why not all of start could be read
	host       dockerHost
	gateFile   []byte   // the content of gatePath, nil without the file
	gateLoaded bool     // Darkpanel's nftables table is there
	markLine   bool     // UFW holds the line for that table's mark
	chains     bool     // the kernel holds chains of the block for a Docker on iptables
	nftMissing []string // what Docker's nftables tables lack
	seen       dockerSeen
}

// onNFT reports whether Docker keeps its rules in nftables now, and nftNext
// whether it does after its next start.
func (st dockerState) onNFT() bool { return st.backend == dockerfw.BackendNFTables }
func (st dockerState) nftNext() bool {
	return cmp.Or(st.start.Backend, st.backend) == dockerfw.BackendNFTables
}

// gateAlone reports whether nothing but the gate is Darkpanel's to settle: Docker
// uses nftables, and it does not answer or the integration cannot manage the host.
func (st dockerState) gateAlone() bool {
	return st.onNFT() && (!st.available || len(dockerUnsupported(st)) > 0)
}

// stray reports whether the kernel still holds rules of Darkpanel's that are for
// Docker's other backend.
func (st dockerState) stray() bool {
	if st.onNFT() {
		return st.chains
	}
	return st.markLine
}

// after is st with what change c stores: the flag, the settings and the container
// rules, and what they come to.
func (st dockerState) after(c change) dockerState {
	if c.flag != nil {
		st.cfg.Enabled = *c.flag
	}
	if c.sources != nil {
		st.cfg.Settings = *c.sources
	}
	st.rows = append(slices.DeleteFunc(slices.Clone(st.rows), func(r dockerfw.ContainerRule) bool { return slices.Contains(c.rowsDel, r.ID) }), c.rowsAdd...)
	st.realized = dockerfw.Realize(st.rows, st.facts, st.cfg.Settings)
	return st
}

// dockerOnNFT tells from the loaded tables alone whether Docker keeps its rules in
// nftables: a change that is not about Docker does not ask the daemon.
func dockerOnNFT(cur fwstate.Loaded) bool {
	return cur.NFT != nil && (cur.NFT.Docker4 != nil || cur.NFT.Docker6 != nil)
}

// dockerStored is what is known of Docker without its daemon's answer on the host
// whose loaded firewall is cur: what Darkpanel stores, what is loaded and the
// daemon's settings.
func (f fw) dockerStored(ctx context.Context, env core.Env, cur fwstate.Loaded) (dockerState, error) {
	cfg, err := readDockerConfig(ctx, env.DB)
	if err != nil {
		return dockerState{}, err
	}
	rows, err := listContainerRules(ctx, env.DB)
	if err != nil {
		return dockerState{}, err
	}
	host, err := readDockerHost(ctx, env.DB)
	if err != nil {
		return dockerState{}, err
	}
	st := dockerState{cfg: cfg, rows: rows, host: host,
		gateLoaded: cur.NFT != nil && cur.NFT.Gate4 != nil,
		markLine:   dockerfw.HasMarkLine(cur.V4, fwstate.V4) || dockerfw.HasMarkLine(cur.V6, fwstate.V6),
		chains:     blockChainsLeft(cur),
	}
	st.start, st.startErr = dockerread.NextStart(f.d.root, dockerread.DaemonPID(f.d.root))
	if st.gateFile, err = os.ReadFile(f.hostPath(gatePath)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return dockerState{}, fmt.Errorf("firewall: read %s: %w", gatePath, err)
	}
	st.backend = backendInUse(cur, st)
	return st, nil
}

// dockerState reads the Docker state of the host whose loaded firewall is
// cur. An unreachable daemon is not an error, so the integration can still be
// turned off, and one that somebody has stopped is not started; every other
// failure is an error. The interfaces are read before the networks, so that a
// network made in between is not taken for a bridge of somebody else's.
func (f fw) dockerState(ctx context.Context, env core.Env, cur fwstate.Loaded) (dockerState, error) {
	st, err := f.dockerStored(ctx, env, cur)
	if err != nil {
		return dockerState{}, err
	}
	if st.interfaces, err = f.d.interfaces(); err != nil {
		return dockerState{}, fmt.Errorf("firewall: list the interfaces: %w", err)
	}

	if err := MayAskDocker(ctx, env.Units); err != nil {
		return dfUnavailable(st, err.Error()), nil
	}
	info, facts, internal, err := f.askDocker(ctx)
	if err != nil {
		return dfDaemonFailed(st, err)
	}
	st.det, st.backend = f.dfDetection(cur, st, info), dockerfw.BackendIPTables
	if dockerread.OnNFTables(st.det.Driver) {
		st.backend = dockerfw.BackendNFTables
		st.nftMissing, st.det.RawProtection = dockerread.NFTables(cur.NFT, facts, internal, st.start)
		if len(st.nftMissing) > 0 {
			// cur is older than the facts. What a container started in between lacks
			// there is no fault of Docker's tables.
			now, err := f.d.readLoaded(ctx, env)
			if err != nil {
				return dockerState{}, fmt.Errorf("firewall: read Docker's tables again: %w", err)
			}
			missing, protected := dockerread.NFTables(now.NFT, facts, internal, st.start)
			st.nftMissing = slices.DeleteFunc(st.nftMissing, func(part string) bool { return !slices.Contains(missing, part) })
			st.det.RawProtection = st.det.RawProtection || protected
		}
	} else if st.det.DockerVariant, st.det.RawProtection, err = dockerread.IPTables(ctx, env, f.d.readVariant, facts, internal); err != nil {
		return dockerState{}, err
	}
	st.available, st.facts = true, facts
	st.realized = dockerfw.Realize(st.rows, facts, st.cfg.Settings)
	return st, nil
}

// askDocker asks the daemon for what dockerState needs of it. The caller holds the
// firewall's lock, for which the undo of a change waits, so a daemon that hangs is
// given up.
func (f fw) askDocker(ctx context.Context) (info dockerapi.SystemInfo, facts dockerfw.Facts, internal map[string]bool, err error) {
	asked, cancel := context.WithTimeout(ctx, exposureDaemon)
	defer cancel()
	if info, err = f.d.docker.Info(asked); err == nil {
		facts, internal, err = dockerread.Facts(asked, f.d.docker)
	}
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		err = errDockerHangs
	}
	return info, facts, internal, err
}

// backendInUse is what Docker uses, as far as it can be told without its answer:
// by the rules that are loaded, else by what its settings name, else by
// Darkpanel's own file for it.
func backendInUse(cur fwstate.Loaded, st dockerState) dockerfw.Backend {
	docker := func(table string) bool {
		return chainOf(cur.V4, table, "DOCKER") != nil || chainOf(cur.V6, table, "DOCKER") != nil
	}
	switch {
	case dockerOnNFT(cur):
		return dockerfw.BackendNFTables
	case docker("filter") || docker("nat"):
		return dockerfw.BackendIPTables
	case st.start.Backend != "":
		return st.start.Backend
	case st.gateFile != nil:
		return dockerfw.BackendNFTables
	}
	return dockerfw.BackendIPTables
}

// dfDaemonFailed turns a daemon that is unreachable or hangs into an unavailable state and
// wraps any other daemon failure.
func dfDaemonFailed(st dockerState, err error) (dockerState, error) {
	if errors.Is(err, errDockerHangs) {
		return dfUnavailable(st, err.Error()), nil
	}
	if !errors.Is(err, dockerapi.ErrUnavailable) {
		return dockerState{}, fmt.Errorf("firewall: docker: %w", err)
	}
	return dfUnavailable(st, dfUnreachable), nil
}

func dfUnavailable(st dockerState, reason string) dockerState {
	st.reason = reason
	st.realized = dockerfw.Realize(st.rows, dockerfw.Facts{}, st.cfg.Settings)
	return st
}

// dfDetection is the detection but for Docker's own rules.
func (f fw) dfDetection(cur fwstate.Loaded, st dockerState, info dockerapi.SystemInfo) dockerfw.Detection {
	det := dockerfw.Detection{Version: info.ServerVersion, Driver: dockerread.Driver(info), UFWVariant: cur.Variant, MarkInUse: dockerfw.MarkInUse(cur)}
	// The settings are those of the next start. A Docker that has its table by now
	// still goes by the former ones.
	if !dockerread.OnNFTables(det.Driver) || cur.NFT == nil || cur.NFT.Docker4 == nil {
		det.RulesOff = st.start.RulesOff
	}
	if st.start.Backend != "" {
		det.SetIn = st.start.SetIn
	}
	if s := info.Swarm.LocalNodeState; s != "" && s != "inactive" {
		det.Swarm = true
	}
	var missing missingFile
	det.NoNFT = errors.As(f.regular("/usr/sbin/nft"), &missing)
	return det
}

// dockerUnsupported returns the reasons the integration cannot manage the
// host of st: those of its detection, then each bridge whose name the block or
// the gate cannot carry.
func dockerUnsupported(st dockerState) []string {
	out := append(dockerfw.Unsupported(st.det), dockerfw.BadBridges(st.facts.Networks)...)
	if st.onNFT() {
		out = append(out, dockerfw.BadForeignBridges(interfaceNames(st), st.facts.Networks)...)
	}
	return out
}

// realizedRules are the rules of UFW's that the container rules need. Where
// Docker uses nftables these are only the incoming ones, for what docker-proxy
// serves: a routed rule cannot name the host's port there, and it would open the
// port when the gate is missing.
func realizedRules(st dockerState) []model.Rule {
	if !st.onNFT() {
		return st.realized.Rules
	}
	return slices.DeleteFunc(slices.Clone(st.realized.Rules), func(r model.Rule) bool { return r.Direction == model.DirRoute })
}

// blockFiles returns the contents of /etc/ufw/after.rules and
// /etc/ufw/after6.rules with the Docker block of their family (enabled) or
// without any block: the realized one, or the line for the gate's mark where
// Docker uses nftables. It writes nothing, and refuses to write a block over a
// bridge name the block cannot carry.
func blockFiles(cfg fwstate.Config, st dockerState, enabled bool) (map[string][]byte, error) {
	if bad := dockerfw.BadBridges(st.facts.Networks); enabled && len(bad) > 0 {
		return nil, errcode.New(errcode.FirewallUnsupportedIntegration, strings.Join(bad, "; "))
	}
	out := map[string][]byte{}
	for _, p := range []struct {
		path   string
		family fwstate.Family
	}{{"/etc/ufw/after.rules", fwstate.V4}, {"/etc/ufw/after6.rules", fwstate.V6}} {
		e, ok := cfg.Files[p.path]
		if !ok || !e.Present {
			return nil, fmt.Errorf("firewall: %s is missing", p.path)
		}
		if _, _, err := dockerfw.BlockOf(e.Data); err != nil {
			return nil, fmt.Errorf("firewall: %s: %w", p.path, err)
		}
		var data []byte
		var err error
		if enabled {
			block := dockerfw.MarkBlock(p.family)
			if !st.onNFT() {
				block = dockerfw.Render(st.realized.Block, p.family)
			}
			data, err = dockerfw.WithBlock(e.Data, block)
		} else {
			data, err = dockerfw.WithoutBlock(e.Data)
		}
		if err != nil {
			return nil, fmt.Errorf("firewall: %s: %w", p.path, err)
		}
		out[p.path] = data
	}
	return out, nil
}
