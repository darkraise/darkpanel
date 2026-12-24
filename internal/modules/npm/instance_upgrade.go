package npm

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine"
	"github.com/darkraise/darkpanel/internal/modules/docker/registryauth"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

const (
	// instanceUpgradeAPIWait is how long the new container may take to answer before the upgrade is rolled back.
	instanceUpgradeAPIWait = 120 * time.Second
	// instanceUpgradePoll is the wait between two looks at the new container's API.
	instanceUpgradePoll = time.Second
	// instanceUpgradeKeep is the number of archive sets that pruning keeps.
	instanceUpgradeKeep = 3

	// instanceUpgradeStop is the stop grace of the container the upgrade replaces.
	instanceUpgradeStop = 30 * time.Second
	// instanceUpgradeResultMax is the longest result a failed transaction records.
	instanceUpgradeResultMax = 200
)

// instanceUpgradeArchiveMax is the most bytes an upgrade reads for the archive of one volume. The archive is held in
// memory whole, because the managed file writer takes a byte slice; NPM's data apart from /data/logs is a few MB.
// It is a variable so that a test can lower it.
var instanceUpgradeArchiveMax int64 = 256 << 20

// instanceUpgradeVolumes are the archived volumes in archive order, each with the path its archive is read from and the
// directory it is copied back into: the archive of /data holds the entries under data/.
var instanceUpgradeVolumes = []struct{ volume, from, to string }{
	{dataVolume, "/data", "/"},
	{certVolume, "/etc/letsencrypt", "/etc"},
}

// instanceUpgrade is npm.instance.upgrade: it replaces the instance's container with one of the pinned image, keeping
// both volumes, after archiving them so that a new container whose API does not answer is rolled back.
func (n nm) instanceUpgrade() core.ActionDef {
	return core.DefineMutating[UpgradeInput, Upgraded](core.ActionSpec{
		Name:         ID + ".instance.upgrade",
		Summary:      "Recreate the Nginx Proxy Manager container from the pinned image, archiving its volumes first.",
		Version:      1,
		Class:        core.ClassCompensable,
		Side:         core.SideAgent,
		LockKeys:     []string{lockKey, containerLock},
		ApplyTimeout: 20 * time.Minute,
		LongRunning:  true,
	}, instanceUpgradeHandler{n: n})
}

// instanceUpgradeHandler is the handler of npm.instance.upgrade.
type instanceUpgradeHandler struct{ n nm }

// instanceUpgradeResource is the resource of the upgrade's one effect: the image the instance runs.
func instanceUpgradeResource() string { return resourceOf(nounInstance, "image") }

// instanceUpgradeImage is the state of the instance's image: {"image": ref}.
func instanceUpgradeImage(ref string) core.StateDoc {
	b, err := json.Marshal(struct {
		Image string `json:"image"`
	}{ref})
	if err != nil {
		// A struct of one string always encodes.
		panic(err)
	}
	return core.StateDoc{State: b}
}

// precheck returns the instance row and the container it names, refusing when no instance is recorded, a backup works
// on a volume of it or its container is missing.
func (h instanceUpgradeHandler) precheck(ctx context.Context, env core.Env) (instanceRow, dockerapi.ContainerJSON, error) {
	row, ok, err := loadInstance(ctx, env.DB.Read())
	if err != nil {
		return instanceRow{}, dockerapi.ContainerJSON{}, err
	}
	if !ok {
		return instanceRow{}, dockerapi.ContainerJSON{}, core.Definite(errcode.New(errcode.NotFound, "no Nginx Proxy Manager instance is deployed on this host"))
	}
	if err := h.n.refuseHeld(ctx); err != nil {
		return instanceRow{}, dockerapi.ContainerJSON{}, err
	}
	c, err := h.n.d.docker.InspectContainer(ctx, row.ContainerID)
	switch {
	case dockerapi.IsNotFound(err):
		return instanceRow{}, dockerapi.ContainerJSON{}, core.Definite(errcode.New(errcode.NPMUnhealthy, "the Nginx Proxy Manager container is missing"))
	case err != nil:
		return instanceRow{}, dockerapi.ContainerJSON{}, core.Definite(errcode.Wrap(errcode.DockerEngineUnavailable, err,
			"the Nginx Proxy Manager container cannot be inspected"))
	}
	return row, c, nil
}

// waitText is the API wait as the plan and the errors state it.
func waitText() string { return fmt.Sprintf("%d s", int(instanceUpgradeAPIWait/time.Second)) }

// forwardCheck refuses the upgrade while a proxy host forwards to an address the recreated container could take, and
// returns the targets it checked. Apply runs it once more after the pull, which narrows the window in which the
// holder of a forwarded address can let it go before the new container starts; it cannot close it, since the targets
// are read through NPM's API, which the stopped container no longer serves. The verification after every start
// closes it. Rollback and recovery do not run it: a rollback that refused would leave NPM down. It also refuses a
// custom location whose static forward name has no answer, because nginx resolves that name when it loads its
// configuration and the recreated container's nginx would not start.
func (h instanceUpgradeHandler) forwardCheck(ctx context.Context, env core.Env, c dockerapi.ContainerJSON) ([]forwardTarget, error) {
	targets, us, err := h.checkedTargets(ctx, env)
	if err != nil {
		return nil, err
	}
	if err := h.forwardCheckConfig(ctx, env, instanceUpgradeConfig(c), targets, c.ID); err != nil {
		return targets, err
	}
	return targets, unansweredRefusal(us)
}

// unansweredRefusal refuses, Definite, while us lists a custom location whose static forward name has no answer.
func unansweredRefusal(us []unansweredForward) error {
	if len(us) == 0 {
		return nil
	}
	return core.Definite(errcode.New(errcode.NPMForwardUnanswered, unansweredDetail(us)))
}

// checkedTargets lists the forward targets and the unanswered static forwards for a check that refuses the upgrade or
// its undo; every failure is Definite, and an NPM that does not answer says how to get out.
func (h instanceUpgradeHandler) checkedTargets(ctx context.Context, env core.Env) ([]forwardTarget, []unansweredForward, error) {
	targets, us, err := h.n.forwardsAndUnanswered(ctx, env)
	if err != nil {
		if coded := errcode.From(err); coded.Code == errcode.NPMUnhealthy {
			err = errcode.Wrap(errcode.NPMUnhealthy, err, coded.Detail+"; start Nginx Proxy Manager and retry, or remove and redeploy the instance")
		}
		return nil, nil, core.Definite(err)
	}
	return targets, us, nil
}

// forwardCheckConfig refuses, Definite, while one of targets is an address a container created from cfg could take on
// darkpanel-npm, which it joins even when the original had left it, or on one of cfg's networks. The addresses of
// container freeID count as free, because that container releases them. On darkpanel-npm the whole pool is counted,
// so a static address there needs no check of its own; off it, a static IPv4 address is checked alone.
func (h instanceUpgradeHandler) forwardCheckConfig(ctx context.Context, _ core.Env, cfg containerConfig, targets []forwardTarget, freeID string) error {
	names := []string{networkName}
	for name := range cfg.Networks {
		if name != networkName {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	for _, name := range names {
		nw, err := h.n.d.docker.InspectNetwork(ctx, name)
		switch {
		case name == networkName && dockerapi.IsNotFound(err):
			return core.Definite(errcode.New(errcode.NotFound, "network "+networkName+" is missing"))
		case dockerapi.IsNotFound(err):
			return core.Definite(errcode.New(errcode.NotFound, "network "+name+" of the original container no longer exists"))
		case err != nil:
			return core.Definite(fmt.Errorf("npm: inspect network %s: %w", name, engineCoded(err)))
		}
		delete(nw.Containers, freeID)
		var static []netip.Addr
		if ep := cfg.Networks[name]; name != networkName && ep != nil && ep.IPAMConfig != nil && ep.IPAMConfig.IPv4Address.IsValid() {
			static = []netip.Addr{ep.IPAMConfig.IPv4Address}
		}
		if err := forwardTaken(targets, nw, static); err != nil {
			return err
		}
	}
	return nil
}

// Plan checks the instance and lists the image change. It changes nothing.
func (h instanceUpgradeHandler) Plan(ctx context.Context, env core.Env, _ UpgradeInput) (core.PlanOutcome, error) {
	row, c, err := h.precheck(ctx, env)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	if _, err := h.forwardCheck(ctx, env, c); err != nil {
		return core.PlanOutcome{}, err
	}
	sum := sha256.Sum256([]byte(c.ID + "\n" + row.Image + "\n" + Image))
	return core.PlanOutcome{
		Diff: []core.DiffLine{
			{Op: "-", Text: "image " + row.Image},
			{Op: "+", Text: "image " + Image},
			{Op: " ", Text: "both volumes (" + dataVolume + ", " + certVolume + ") are archived to " + backupDir + " first"},
			{Op: " ", Text: "the original container and volumes are restored if the new container's API does not answer within " + waitText()},
		},
		StateHash: hex.EncodeToString(sum[:]),
	}, nil
}

// endpointOf keeps only the static addresses of an endpoint: Docker assigns every other field again.
func endpointOf(e *dockerapi.EndpointSettings) *dockerapi.EndpointSettings {
	out := &dockerapi.EndpointSettings{}
	if e != nil && e.IPAMConfig != nil {
		ipam := *e.IPAMConfig
		out.IPAMConfig = &ipam
	}
	return out
}

// instanceUpgradeConfig is what recreates the container c: its name, configuration and host configuration, its
// darkpanel-npm endpoint and every other network it is on.
func instanceUpgradeConfig(c dockerapi.ContainerJSON) containerConfig {
	name := strings.TrimPrefix(c.Name, "/")
	if name == "" {
		name = containerName
	}
	config := c.Config
	// Docker sets the hostname to the container's short id; a recreated container keeps its own.
	config.Hostname = ""
	host := c.HostConfig
	host.LogConfig = nil // Docker's own settings of the day the container was made
	networks := map[string]*dockerapi.EndpointSettings{}
	for network, e := range c.NetworkSettings.Networks {
		if network != networkName {
			networks[network] = endpointOf(e)
		}
	}
	return containerConfig{
		Create: dockerapi.ContainerCreate{
			Name:            name,
			ContainerConfig: config,
			HostConfig:      &host,
			NetworkingConfig: &dockerapi.NetworkingConfig{EndpointsConfig: map[string]*dockerapi.EndpointSettings{
				networkName: endpointOf(c.NetworkSettings.Networks[networkName]),
			}},
		},
		Name:     name,
		Networks: networks,
	}
}

// Apply upgrades the instance. Each phase is recorded before the host change it covers, so the transaction row always
// names the last phase that may be half done.
func (h instanceUpgradeHandler) Apply(ctx context.Context, env core.Env, _ UpgradeInput) (Upgraded, error) {
	row, c, err := h.precheck(ctx, env)
	if err != nil {
		return Upgraded{}, err
	}
	if _, err := h.forwardCheck(ctx, env, c); err != nil {
		return Upgraded{}, err
	}
	if err := h.pull(ctx, env, Image); err != nil {
		return Upgraded{}, core.Definite(err)
	}
	targets, err := h.forwardCheck(ctx, env, c)
	if err != nil {
		return Upgraded{}, err
	}
	config := instanceUpgradeConfig(c)
	config.Targets = recordTargets(targets)

	after := instanceUpgradeImage(Image)
	e := core.Effect{Kind: core.EffectModify, Resource: instanceUpgradeResource(), Local: true, Before: instanceUpgradeImage(row.Image), After: &after}
	seq, err := env.Effects.Intend(ctx, e, nil)
	if err != nil {
		return Upgraded{}, fmt.Errorf("npm: journal %s: %w", e.Resource, err)
	}
	err = insertUpgrade(ctx, env.DB, upgradeRow{ChangeID: env.ChangeID, FromImage: row.Image, ToImage: Image, Config: config, UpdatedAt: env.Clock.Now()})
	if err != nil {
		if skipErr := env.Effects.Skipped(ctx, seq); skipErr != nil {
			return Upgraded{}, errors.Join(err, fmt.Errorf("npm: journal %s: %w", e.Resource, skipErr))
		}
		return Upgraded{}, core.Definite(err)
	}

	step, err := h.steps(ctx, env, row, config, seq)
	if err != nil {
		return Upgraded{}, h.fail(ctx, env, step, err)
	}
	if err := h.prune(ctx, env); err != nil && env.Log != nil {
		env.Log.Warn("npm: prune the upgrade archives", "error", err)
	}
	return Upgraded{FromImage: row.Image, ToImage: Image}, nil
}

// fail rolls back the transaction a failed step left and returns the step's failure, saying whether the original was
// restored and, for the wait for the new container, whether the wait ran out or was interrupted. Nothing it returns
// is definite, because the step had already changed the host, whatever its cause.
func (h instanceUpgradeHandler) fail(ctx context.Context, env core.Env, step string, cause error) error {
	if errcode.From(cause).Code == errcode.NPMReserved {
		cause = withoutDefiniteMark(cause)
	} else {
		cause = notDefinite(cause)
	}
	interrupted := ctx.Err() != nil
	ctx = context.WithoutCancel(ctx)
	u, ok, rbErr := loadUpgrade(ctx, env.DB.Read(), env.ChangeID)
	if rbErr == nil && !ok {
		rbErr = fmt.Errorf("npm: upgrade %s is not recorded", env.ChangeID)
	}
	var held heldCheck
	if rbErr == nil {
		held, rbErr = h.rollback(ctx, env, u)
	}
	rbErr = notDefinite(rbErr)
	without := ""
	if len(held.Dropped) > 0 {
		without = " without network " + strings.Join(held.Dropped, ", ")
	}
	if held.Unverified != nil {
		without += "; " + unverifiedText(held.Unverified)
	}
	if step == "wait" {
		lead := "the new Nginx Proxy Manager container did not answer within " + waitText()
		if interrupted {
			lead = "the upgrade was interrupted while waiting for the new Nginx Proxy Manager container"
		}
		if rbErr != nil {
			return errcode.Wrap(errcode.NPMUnhealthy, errors.Join(cause, fmt.Errorf("npm: roll back the upgrade: %w", rbErr)),
				lead+"; restoring the original failed and the instance needs repair")
		}
		return errcode.Wrap(errcode.NPMUnhealthy, cause, lead+"; the original container and volumes were restored"+without)
	}
	if rbErr != nil {
		return fmt.Errorf("npm: upgrade step %s failed: %w; the rollback failed and the instance needs repair: %w", step, cause, rbErr)
	}
	return fmt.Errorf("npm: upgrade step %s failed: %w; the original instance was restored%s", step, cause, without)
}

// notDefinite returns err with its text but without the definite mark anywhere in its chain; an error that carries
// no mark is returned as it is, and nil stays nil.
func notDefinite(err error) error {
	if err == nil || !core.IsDefinite(err) {
		return err
	}
	return errors.New(err.Error())
}

// steps runs the upgrade from the stop of the original container to the bookkeeping of the new one. It returns the
// step that failed with its error.
func (h instanceUpgradeHandler) steps(ctx context.Context, env core.Env, row instanceRow, config containerConfig, seq int) (string, error) {
	docker := h.n.d.docker
	var archives []archiveRef
	phase := func(p string) error {
		return setUpgradePhase(ctx, env.DB, env.ChangeID, p, "", archives, env.Clock.Now())
	}

	if err := phase("stopped"); err != nil {
		return "stop", err
	}
	if _, err := docker.StopContainer(ctx, row.ContainerID, instanceUpgradeStop); err != nil {
		return "stop", fmt.Errorf("npm: stop container %s: %w", containerName, engineCoded(err))
	}

	for _, v := range instanceUpgradeVolumes {
		archives = append(archives, archiveRef{Volume: v.volume, File: archiveName(env.ChangeID, v.volume)})
	}
	if err := phase("archiving"); err != nil {
		return "archive", err
	}
	for i, v := range instanceUpgradeVolumes {
		sum, err := h.archive(ctx, env, row.ContainerID, v.from, archives[i].File)
		if err != nil {
			return "archive", err
		}
		archives[i].SHA256 = sum
	}
	if err := phase("archived"); err != nil {
		return "archive", err
	}

	if err := phase("recreating"); err != nil {
		return "recreate", err
	}
	if err := docker.RemoveContainer(ctx, row.ContainerID, dockerapi.RemoveContainerOptions{}); err != nil {
		return "recreate", fmt.Errorf("npm: remove container %s: %w", containerName, engineCoded(err))
	}
	id, err := docker.CreateContainer(ctx, instanceCreate(Image))
	if err != nil {
		return "recreate", fmt.Errorf("npm: create container %s: %w", containerName, engineCoded(err))
	}
	if err := h.connect(ctx, id, config.Networks); err != nil {
		return "recreate", err
	}
	if _, err := docker.StartContainer(ctx, id); err != nil {
		return "recreate", fmt.Errorf("npm: start container %s: %w", containerName, engineCoded(err))
	}
	var targets []forwardTarget
	if config.Targets != nil {
		for _, r := range *config.Targets {
			targets = append(targets, r.target())
		}
	}
	held, err := h.verifyHeld(ctx, env, id, targets)
	if err == nil {
		err = held.Unverified
	}
	if err == nil {
		err = held.Hit
	}
	if err != nil {
		return "verify", err
	}

	if err := phase("waiting"); err != nil {
		return "wait", err
	}
	if err := h.await(ctx, env); err != nil {
		return "wait", err
	}

	row.ContainerID, row.Image, row.UpdatedAt = id, Image, env.Clock.Now()
	if err := env.DB.Write(ctx, func(tx *sql.Tx) error { return saveInstance(ctx, tx, row) }); err != nil {
		return "finish", err
	}
	if err := phase("done"); err != nil {
		return "finish", err
	}
	if err := env.Effects.Made(ctx, seq, instanceUpgradeResource(), instanceUpgradeImage(Image)); err != nil {
		return "finish", fmt.Errorf("npm: journal %s: %w", instanceUpgradeResource(), err)
	}
	return "", nil
}

// archive copies the directory path of the container into the managed file name and proves the file reads back as
// written. It returns the archive's hex SHA-256.
func (h instanceUpgradeHandler) archive(ctx context.Context, env core.Env, containerID, path, name string) (string, error) {
	rc, err := h.n.d.docker.CopyFromContainer(ctx, containerID, path)
	if err != nil {
		return "", fmt.Errorf("npm: copy %s from container %s: %w", path, containerName, engineCoded(err))
	}
	data, err := io.ReadAll(io.LimitReader(rc, instanceUpgradeArchiveMax+1))
	_ = rc.Close()
	if err != nil {
		return "", fmt.Errorf("npm: copy %s from container %s: %w", path, containerName, err)
	}
	if int64(len(data)) > instanceUpgradeArchiveMax {
		return "", fmt.Errorf("npm: the archive of %s in container %s is larger than %d MiB, the most an upgrade archives; remove old logs from /data/logs and upgrade again",
			path, containerName, instanceUpgradeArchiveMax>>20)
	}
	if err := env.Files.WriteManaged(ctx, ID, backupDir, name, data, 0o600, 0, 0); err != nil {
		return "", fmt.Errorf("npm: write the archive %s: %w", name, err)
	}
	// Hashing here makes this the last use of data, so the collector may free it while the file is read back and only
	// one full copy of the archive is held at a time.
	want := sha256.Sum256(data)
	back, err := h.n.d.readFile(backupDir + "/" + name)
	if err != nil {
		return "", fmt.Errorf("npm: read the archive %s back: %w", name, err)
	}
	if got := sha256.Sum256(back); want != got {
		return "", fmt.Errorf("npm: the archive %s does not read back as written", name)
	}
	return hex.EncodeToString(want[:]), nil
}

// connect attaches the container id to every network of networks, in name order.
func (h instanceUpgradeHandler) connect(ctx context.Context, id string, networks map[string]*dockerapi.EndpointSettings) error {
	for _, network := range slices.Sorted(maps.Keys(networks)) {
		if err := h.n.d.docker.ConnectNetwork(ctx, network, id, networks[network]); err != nil {
			return fmt.Errorf("npm: connect container %s to network %s: %w", containerName, network, engineCoded(err))
		}
	}
	return nil
}

// heldCheck is what verifyHeld found in a started NPM container.
type heldCheck struct {
	Dropped    []string // networks the container was disconnected from, in name order
	Hit        error    // the first hit, every hit disconnected; nil when the container held no target
	Unverified error    // the inspection or a name lookup failed; nothing after it was compared or disconnected
}

// verifyHeld compares the addresses the started container containerID holds on each network with targets, and takes
// the container off every network other than darkpanel-npm where it holds one. Literal addresses are compared first,
// since they need no lookup; the forwarded names are then resolved again, because the nginx that just started resolved
// them now, not when targets were read. A failed lookup leaves the disconnects of the literal hits in Dropped. The
// error is set only for a hit that cannot be dropped: a hit on darkpanel-npm, the network NPM must not leave, and a
// hit whose disconnect fails, after which the container is stopped. It runs under WithoutCancel: a container left
// running at a forwarded address publishes NPM's API there.
func (h instanceUpgradeHandler) verifyHeld(ctx context.Context, env core.Env, containerID string, targets []forwardTarget) (heldCheck, error) {
	ctx = context.WithoutCancel(ctx)
	docker := h.n.d.docker
	var res heldCheck
	result := func(err error) (heldCheck, error) {
		slices.Sort(res.Dropped)
		return res, err
	}
	c, err := docker.InspectContainer(ctx, containerID)
	if err != nil {
		res.Unverified = fmt.Errorf("npm: inspect the started container %s: %w", containerName, engineCoded(err))
		return result(nil)
	}
	held := heldAddresses(c)
	check := func(where string, addr netip.Addr) error {
		for _, network := range slices.Sorted(maps.Keys(held)) {
			if !slices.Contains(held[network], addr.Unmap()) {
				continue
			}
			text := fmt.Sprintf("%s forwards to %s, which %s took on network %s when it started", where, addr, containerName, network)
			if network == networkName {
				return errcode.New(errcode.NPMReserved, text+"; it stays on "+networkName)
			}
			if err := h.dropOrStop(ctx, env, containerID, network, text); err != nil {
				return err
			}
			delete(held, network)
			res.Dropped = append(res.Dropped, network)
			if res.Hit == nil {
				res.Hit = errcode.New(errcode.NPMReserved, text+"; it was disconnected from "+network)
			}
		}
		return nil
	}
	var names []string
	for _, t := range targets {
		if t.name {
			if !slices.Contains(names, t.host) {
				names = append(names, t.host)
			}
			continue
		}
		if err := check(t.where, t.addr); err != nil {
			return result(err)
		}
	}
	answers, err := h.n.forwardAnswers(ctx, names)
	if err != nil {
		res.Unverified = fmt.Errorf("npm: resolve the forward hosts again after the start: %w", err)
		return result(nil)
	}
	seen := map[string]bool{}
	for _, t := range targets {
		if !t.name || seen[t.where] {
			continue
		}
		seen[t.where] = true
		for _, a := range answers[t.host] {
			if err := check(t.where, a); err != nil {
				return result(err)
			}
		}
	}
	return result(nil)
}

// heldAddresses lists the addresses the container c holds on each of its networks.
func heldAddresses(c dockerapi.ContainerJSON) map[string][]netip.Addr {
	held := map[string][]netip.Addr{}
	for network, ep := range c.NetworkSettings.Networks {
		if ep == nil {
			continue
		}
		for _, a := range []netip.Addr{ep.IPAddress, ep.GlobalIPv6Address} {
			if a.IsValid() {
				held[network] = append(held[network], a.Unmap())
			}
		}
	}
	return held
}

// dropOrStop takes the container containerID off network, where it holds a forwarded address as text says; when the
// disconnect fails it stops the container, because one left running at a forwarded address publishes NPM's API there.
// It runs under WithoutCancel for the same reason.
func (h instanceUpgradeHandler) dropOrStop(ctx context.Context, env core.Env, containerID, network, text string) error {
	ctx = context.WithoutCancel(ctx)
	err := h.dropNetwork(ctx, containerID, network)
	if err == nil {
		return nil
	}
	failed := func(what string, err error) error {
		if env.Log != nil {
			env.Log.Warn("npm: "+what+" failed", "error", err)
		}
		return errors.New("npm: " + what + ": " + engine.ForEveryone(err))
	}
	errs := []error{errors.New(text), failed("disconnect it from network "+network, err)}
	if _, stopErr := h.n.d.docker.StopContainer(ctx, containerID, instanceUpgradeStop); stopErr != nil {
		errs = append(errs, failed("stop container "+containerName, stopErr))
	}
	return errors.Join(errs...)
}

// dropNetwork takes the container id off network; a container no longer on it counts as done.
func (h instanceUpgradeHandler) dropNetwork(ctx context.Context, id, network string) error {
	ctx, cancel := context.WithTimeout(ctx, nginxDisconnectWait)
	defer cancel()
	docker := h.n.d.docker
	err := docker.DisconnectNetwork(ctx, network, id, false)
	switch {
	case err == nil, dockerapi.IsNotFound(err):
		return nil
	case refused(err):
		if c, inspectErr := docker.InspectContainer(ctx, id); inspectErr == nil && c.NetworkSettings.Networks[network] == nil {
			return nil
		}
	}
	return err
}

// pull makes the image ref available: it pulls it unless the Engine already has it.
func (h instanceUpgradeHandler) pull(ctx context.Context, env core.Env, ref string) error {
	docker := h.n.d.docker
	if _, err := docker.InspectImage(ctx, ref); err == nil {
		return nil
	}
	if err := h.n.pullImage(ctx, env, ref); err != nil {
		return err
	}
	if _, err := docker.InspectImage(ctx, ref); err != nil {
		return fmt.Errorf("npm: pull %s: %w", ref, engineCoded(err))
	}
	return nil
}

// pullImage pulls ref with the host's sign-in to its registry, if it has one.
func (n nm) pullImage(ctx context.Context, env core.Env, ref string) error {
	docker := n.d.docker
	err := registryauth.New(env, docker, n.d.lstat, n.d.readFile).Ask(ctx, ref, func(auth dockerapi.RegistryAuth) error {
		s, err := docker.PullImage(ctx, ref, auth)
		if err != nil {
			return err
		}
		err = drainPull(s)
		if closeErr := s.Close(); err == nil && closeErr != nil {
			err = closeErr
		}
		return err
	})
	if err != nil {
		return fmt.Errorf("npm: pull %s: %w", ref, engineCoded(err))
	}
	return nil
}

// drainPull reads a pull's progress to its end; a message that reports an error fails it.
func drainPull(s pullStream) error {
	for {
		m, err := s.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err == nil {
			err = m.Err()
		}
		if err != nil {
			return err
		}
	}
}

// probe reports whether the instance's API is ready: NPM has its administrator and lists its proxy hosts for the
// stored administrator.
func (h instanceUpgradeHandler) probe(ctx context.Context, env core.Env) error {
	health, err := h.n.d.anon().Health(ctx)
	if err != nil {
		return err
	}
	if !health.Setup {
		return errors.New("npm: Nginx Proxy Manager reports no administrator")
	}
	api, err := h.n.d.api(ctx, env)
	if err != nil {
		return err
	}
	if _, err := api.ProxyHosts(ctx); err != nil {
		return fmt.Errorf("npm: list the proxy hosts: %w", err)
	}
	return nil
}

// await probes the API at once and then every instanceUpgradePoll until it is ready or instanceUpgradeAPIWait has
// passed since the first probe, when it returns the last probe's error.
func (h instanceUpgradeHandler) await(ctx context.Context, env core.Env) error {
	start := env.Clock.Now()
	for {
		left := max(instanceUpgradeAPIWait-env.Clock.Now().Sub(start), instanceUpgradePoll)
		pctx, cancel := context.WithTimeout(ctx, left)
		err := h.probe(pctx, env)
		cancel()
		if err == nil {
			return nil
		}
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		if env.Clock.Now().Sub(start) >= instanceUpgradeAPIWait {
			return err
		}
		tick := make(chan struct{})
		timer := env.Clock.AfterFunc(instanceUpgradePoll, func() { close(tick) })
		select {
		case <-tick:
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		}
	}
}

// prune removes the archive sets that are neither among the instanceUpgradeKeep newest nor referred to by a
// transaction that is not finished. A set is the archives of one change, named after its change id, so a larger name
// is a newer set.
func (h instanceUpgradeHandler) prune(ctx context.Context, env core.Env) error {
	entries, err := h.n.d.readDir(backupDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("npm: list %s: %w", backupDir, err)
	}
	sets := map[string][]string{}
	for _, e := range entries {
		name := e.Name()
		i := strings.LastIndexByte(name, '-')
		if e.IsDir() || !strings.HasSuffix(name, ".tar") || i < 0 {
			continue
		}
		sets[name[:i]] = append(sets[name[:i]], name)
	}
	inUse, err := upgradeArchivesInUse(ctx, env.DB.Read())
	if err != nil {
		return err
	}
	keys := slices.Sorted(maps.Keys(sets))
	slices.Reverse(keys)
	var errs []error
	for i, key := range keys {
		if i < instanceUpgradeKeep || slices.ContainsFunc(sets[key], func(name string) bool { return inUse[name] }) {
			continue
		}
		for _, name := range sets[key] {
			if err := env.Files.RemoveManaged(ctx, ID, backupDir, name); err != nil {
				errs = append(errs, fmt.Errorf("npm: remove the archive %s: %w", name, err))
			}
		}
	}
	return errors.Join(errs...)
}

// rollback ends the transaction u: before the original container is removed it starts it again, and afterwards it
// restores the original from u's configuration and verified archives. A failed u takes the branch of the phase its
// rollback failed in; one that failed before that phase was recorded is restored. It works from u alone and records
// no phase while it runs, so it can run again; it ends in phase rolled_back, or failed with the error returned and
// the phase it failed in. held is what the verification of the started original found.
func (h instanceUpgradeHandler) rollback(ctx context.Context, env core.Env, u upgradeRow) (held heldCheck, err error) {
	from := u.Phase
	if u.Phase == "failed" {
		if from, err = loadUpgradeFailedFrom(ctx, env.DB.Read(), u.ChangeID); err != nil {
			return heldCheck{}, err
		}
	}
	switch from {
	case "rolled_back":
		return heldCheck{}, nil
	case "recorded", "stopped", "archiving", "archived":
		resumed := u
		resumed.Phase = from
		held, err = h.resume(ctx, env, resumed)
	case "recreating", "waiting", "done", "":
		held, err = h.restore(ctx, env, u)
	default:
		err = fmt.Errorf("npm: upgrade %s is in the unknown phase %q", u.ChangeID, from)
	}
	if err == nil {
		err = setUpgradePhase(ctx, env.DB, u.ChangeID, "rolled_back", startedResult(held), nil, env.Clock.Now())
	}
	if err == nil {
		err = h.skipIntended(ctx, env)
	}
	if err != nil {
		if env.Log != nil {
			env.Log.Error("npm: the rollback of an upgrade failed", "change", u.ChangeID, "error", err)
		}
		if phaseErr := setUpgradeFailed(ctx, env.DB, u.ChangeID, from, upgradeResult(err), env.Clock.Now()); phaseErr != nil {
			return held, errors.Join(err, phaseErr)
		}
		return held, err
	}
	return held, nil
}

// startedResult is the result of phase rolled_back: "" when the started original held no forwarded address and its
// addresses were verified.
func startedResult(held heldCheck) string {
	var parts []string
	if len(held.Dropped) > 0 {
		parts = append(parts, "the started container held a forwarded address and left network "+strings.Join(held.Dropped, ", "))
	}
	if held.Unverified != nil {
		parts = append(parts, upgradeResult(errors.New(unverifiedText(held.Unverified))))
	}
	return strings.Join(parts, "; ")
}

func unverifiedText(err error) string {
	return "the started container's addresses were unverified: " + engine.ForEveryone(err)
}

// unverifiedStart is verifyStart's failure for a started original whose targets could not be read. It is its own type
// so that recovery can tell it from a hit, and carries no errcode cause, so the step stays not definite.
type unverifiedStart string

func (e unverifiedStart) Error() string { return string(e) }

// verifyStart verifies the original container id that a rollback or a recovery of u has started, against the targets u
// records. A row written before the list was kept reads them through NPM's API once it answers; when it does not, the
// container is left running and the start is reported unverified, since stopping it would leave NPM down. An
// unverified inspection or lookup is returned in Unverified and NPM stays up, for the same reason; its caller writes it
// to the upgrade's row and does not fail on it.
// npm.reconcile verifies the running container at its next pass.
func (h instanceUpgradeHandler) verifyStart(ctx context.Context, env core.Env, u upgradeRow, id string) (heldCheck, error) {
	var targets []forwardTarget
	if u.Config.Targets != nil {
		for _, r := range *u.Config.Targets {
			targets = append(targets, r.target())
		}
	} else {
		err := h.await(ctx, env)
		if err == nil {
			targets, err = h.n.forwardTargets(ctx, env)
		}
		if err != nil {
			if env.Log != nil {
				env.Log.Warn("npm: the started original's addresses are unverified", "error", err)
			}
			return heldCheck{}, unverifiedStart("the original Nginx Proxy Manager container was started but its addresses are unverified: " + engine.ForEveryone(err))
		}
	}
	held, err := h.verifyHeld(ctx, env, id, targets)
	if held.Unverified != nil && env.Log != nil {
		env.Log.Warn("npm: the started original's addresses are unverified", "error", held.Unverified)
	}
	return held, err
}

// upgradeResult is the result a failed transaction records: the first line of what err says to everybody, at most
// instanceUpgradeResultMax characters.
func upgradeResult(err error) string {
	line, _, _ := strings.Cut(engine.ForEveryone(err), "\n")
	if r := []rune(line); len(r) > instanceUpgradeResultMax {
		line = string(r[:instanceUpgradeResultMax])
	}
	return line
}

// skipIntended records the change's effect on the instance's image as skipped while it is still intended.
func (h instanceUpgradeHandler) skipIntended(ctx context.Context, env core.Env) error {
	effects, err := env.Effects.List(ctx)
	if err != nil {
		return fmt.Errorf("npm: read the journal: %w", err)
	}
	for _, e := range effects {
		if e.Resource == instanceUpgradeResource() && e.State == core.EffectIntended {
			if err := env.Effects.Skipped(ctx, e.Seq); err != nil {
				return fmt.Errorf("npm: journal %s: %w", e.Resource, err)
			}
		}
	}
	return nil
}

// resume takes back an upgrade that has not removed the original container: it deletes the archives a cut-off
// archiving may have left half written and starts the original container again.
func (h instanceUpgradeHandler) resume(ctx context.Context, env core.Env, u upgradeRow) (heldCheck, error) {
	if u.Phase == "archiving" {
		if err := h.dropPartialArchives(ctx, env, u.ChangeID); err != nil {
			return heldCheck{}, err
		}
	}
	row, ok, err := loadInstance(ctx, env.DB.Read())
	if err != nil {
		return heldCheck{}, err
	}
	if !ok {
		return heldCheck{}, errors.New("npm: no Nginx Proxy Manager instance is recorded")
	}
	if _, err := h.n.d.docker.StartContainer(ctx, row.ContainerID); err != nil {
		return heldCheck{}, fmt.Errorf("npm: start container %s: %w", containerName, engineCoded(err))
	}
	return h.verifyStart(ctx, env, u, row.ContainerID)
}

// dropPartialArchives removes every archive the upgrade of changeID may have written, so that none a cut-off
// archiving left half written stays behind; an archive that was never written is not an error.
func (h instanceUpgradeHandler) dropPartialArchives(ctx context.Context, env core.Env, changeID string) error {
	for _, v := range instanceUpgradeVolumes {
		name := archiveName(changeID, v.volume)
		if err := env.Files.RemoveManaged(ctx, ID, backupDir, name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("npm: remove the archive %s: %w", name, err)
		}
	}
	return nil
}

// restoreArchives reads both archives of u and checks each against its checksum. It returns their contents in the
// order of instanceUpgradeVolumes; an archive that no longer exists is a NotFound error.
func (h instanceUpgradeHandler) restoreArchives(u upgradeRow) ([][]byte, error) {
	if len(u.Archives) != len(instanceUpgradeVolumes) {
		return nil, fmt.Errorf("npm: upgrade %s records %d archives, want %d", u.ChangeID, len(u.Archives), len(instanceUpgradeVolumes))
	}
	out := make([][]byte, len(instanceUpgradeVolumes))
	for i, v := range instanceUpgradeVolumes {
		j := slices.IndexFunc(u.Archives, func(a archiveRef) bool { return a.Volume == v.volume })
		if j < 0 || u.Archives[j].SHA256 == "" {
			return nil, fmt.Errorf("npm: upgrade %s has no verified archive of volume %s", u.ChangeID, v.volume)
		}
		a := u.Archives[j]
		data, err := h.n.d.readFile(backupDir + "/" + a.File)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil, errcode.New(errcode.NotFound, "the backup archive "+a.File+" of the upgrade no longer exists")
		case err != nil:
			return nil, fmt.Errorf("npm: read the archive %s: %w", a.File, err)
		}
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != a.SHA256 {
			return nil, fmt.Errorf("npm: the archive %s does not match its checksum", a.File)
		}
		out[i] = data
	}
	return out, nil
}

// restore puts the original instance back after its container was removed: it verifies the archives and makes the
// original image available before touching anything, removes the instance's container, recreates both volumes from
// the archives and recreates and starts the original container from u's configuration.
func (h instanceUpgradeHandler) restore(ctx context.Context, env core.Env, u upgradeRow) (held heldCheck, err error) {
	data, err := h.restoreArchives(u)
	if err != nil {
		return heldCheck{}, err
	}
	// Once the original container is gone its image is unused and may have been pruned since.
	if err := h.pull(ctx, env, u.Config.Create.Image); err != nil {
		return heldCheck{}, err
	}
	docker := h.n.d.docker
	err = docker.RemoveContainer(ctx, containerName, dockerapi.RemoveContainerOptions{Force: true})
	if err != nil && !dockerapi.IsNotFound(err) {
		return heldCheck{}, fmt.Errorf("npm: remove container %s: %w", containerName, engineCoded(err))
	}
	for _, v := range instanceUpgradeVolumes {
		if err := docker.RemoveVolume(ctx, v.volume, true); err != nil && !dockerapi.IsNotFound(err) {
			return heldCheck{}, fmt.Errorf("npm: remove volume %s: %w", v.volume, engineCoded(err))
		}
		if _, err := docker.CreateVolume(ctx, dockerapi.VolumeCreate{Name: v.volume, Labels: map[string]string{core.LabelModule: ID}}); err != nil {
			return heldCheck{}, fmt.Errorf("npm: create volume %s: %w", v.volume, engineCoded(err))
		}
	}
	create := u.Config.Create
	create.Name = u.Config.Name
	id, err := docker.CreateContainer(ctx, create)
	if err != nil {
		return heldCheck{}, fmt.Errorf("npm: create container %s: %w", u.Config.Name, engineCoded(err))
	}
	if err := h.connect(ctx, id, u.Config.Networks); err != nil {
		return heldCheck{}, err
	}
	for i, v := range instanceUpgradeVolumes {
		if err := docker.CopyToContainer(ctx, id, v.to, bytes.NewReader(data[i])); err != nil {
			return heldCheck{}, fmt.Errorf("npm: copy the archive of %s into container %s: %w", v.volume, u.Config.Name, engineCoded(err))
		}
	}
	if _, err := docker.StartContainer(ctx, id); err != nil {
		return heldCheck{}, fmt.Errorf("npm: start container %s: %w", u.Config.Name, engineCoded(err))
	}
	// The row is saved before the verification, which can fail with the original left running: a row still naming the
	// removed container reports NPM as down and refuses every later upgrade, while the failed transaction has nothing
	// left to undo.
	saveErr := env.DB.Write(ctx, func(tx *sql.Tx) error {
		row, ok, err := loadInstance(ctx, tx)
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("npm: no Nginx Proxy Manager instance is recorded")
		}
		row.ContainerID, row.Image, row.UpdatedAt = id, u.FromImage, env.Clock.Now()
		return saveInstance(ctx, tx, row)
	})
	held, err = h.verifyStart(ctx, env, u, id)
	if saveErr != nil {
		return held, errors.Join(err, saveErr)
	}
	return held, err
}

// Observe reads the image of the running instance container; a missing container is the null state.
func (h instanceUpgradeHandler) Observe(ctx context.Context, _ core.Env, e core.Effect) (core.Observation, error) {
	if e.Resource != instanceUpgradeResource() {
		return core.Observation{}, fmt.Errorf("npm: %s is not the upgrade's effect", e.Resource)
	}
	c, err := h.n.d.docker.InspectContainer(ctx, containerName)
	switch {
	case dockerapi.IsNotFound(err):
		return named(nullState().State), nil
	case err != nil:
		return core.Observation{}, fmt.Errorf("npm: inspect container %s: %w", containerName, engineCoded(err))
	}
	return named(instanceUpgradeImage(c.Config.Image).State), nil
}

// Verify checks from the host alone that the instance runs the pinned image in the container its row names and that
// its API is ready. It does not read the output, which recovery does not have.
func (h instanceUpgradeHandler) Verify(ctx context.Context, env core.Env, _ UpgradeInput, _ Upgraded) error {
	row, ok, err := loadInstance(ctx, env.DB.Read())
	if err != nil {
		return err
	}
	if !ok {
		return errcode.New(errcode.NPMUnhealthy, "no Nginx Proxy Manager instance is recorded on this host")
	}
	if row.Image != Image {
		return errcode.New(errcode.NPMUnhealthy, "the instance is recorded with image "+row.Image+", not "+Image)
	}
	c, err := h.n.d.docker.InspectContainer(ctx, containerName)
	switch {
	case dockerapi.IsNotFound(err):
		return errcode.Wrap(errcode.NPMUnhealthy, err, "the Nginx Proxy Manager container does not exist")
	case err != nil:
		return fmt.Errorf("npm: inspect container %s: %w", containerName, engineCoded(err))
	case c.ID != row.ContainerID:
		return errcode.New(errcode.NPMUnhealthy, "the container named "+containerName+" is not the one the instance records")
	case !c.State.Running:
		return errcode.New(errcode.NPMUnhealthy, "the Nginx Proxy Manager container is not running")
	case c.Config.Image != Image:
		return errcode.New(errcode.NPMUnhealthy, "the Nginx Proxy Manager container runs "+c.Config.Image+", not "+Image)
	}
	if err := h.probe(ctx, env); err != nil {
		return errcode.Wrap(errcode.NPMUnhealthy, err, "the Nginx Proxy Manager API is not ready")
	}
	return nil
}
