package system

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/modules/docker/registryauth"
)

// dockerPurgePaths are the only paths the purge deletes, in this order.
var dockerPurgePaths = []string{"/var/lib/docker", "/var/lib/containerd"}

const dockerDaemonConfig = "/etc/docker/daemon.json"

// DockerUninstallInput is the input of system.docker.uninstall.
type DockerUninstallInput struct {
	Purge bool `json:"purge,omitempty" jsonschema_description:"Also delete every container, image and volume: /var/lib/docker and /var/lib/containerd."`
}

// DockerUninstalled is the output of system.docker.uninstall.
type DockerUninstalled struct {
	Removed []string `json:"removed" jsonschema_description:"The packages removed."`
	Files   []string `json:"files" jsonschema_description:"The repository files Darkpanel wrote and removed."`
	Purged  []string `json:"purged" jsonschema_description:"The data directories deleted."`
}

func (m module) dockerUninstallAction() core.ActionDef {
	return core.DefineTask[DockerUninstallInput, DockerUninstalled](core.ActionSpec{
		Name: ID + ".docker.uninstall", Version: 1,
		Summary:      "Remove Docker Engine, the repository files Darkpanel wrote and the host's sign-ins to registries; optionally delete all containers, images and volumes.",
		Class:        core.ClassIrreversible,
		Side:         core.SideAgent,
		LockKeys:     []string{aptLockKey},
		ApplyTimeout: 30 * time.Minute,
		Rechecks:     dockerModules,
	}, dockerUninstallHandler{m: m})
}

type dockerUninstallHandler struct{ m module }

// dockerInventory is what the uninstall found on the host after its refusals passed.
type dockerInventory struct {
	// unchecked says why the labelled-container check could not run; "" when it ran.
	unchecked                  string
	containers, images, volume int
	owned                      []string // the repository files the ownership store records as the module's
	dataRoot                   string   // a data-root daemon.json sets, "" when none
}

// inventory refuses, in this order, while the firewall's Docker integration is on, while something on the host has
// not ended, when Docker Engine is not installed, while a container belongs to a Darkpanel module, and for a
// purge the daemon cannot inventory or a data path the purge would refuse.
func (h dockerUninstallHandler) inventory(ctx context.Context, env core.Env, in DockerUninstallInput) (dockerInventory, error) {
	var inv dockerInventory
	if err := h.m.dockerHeld(ctx, env); err != nil {
		return inv, err
	}
	versions, err := installedVersions(ctx, env)
	if err != nil {
		return inv, err
	}
	if _, ok := versions["docker-ce"]; !ok {
		return inv, errcode.New(errcode.SystemNameInvalid, "Docker Engine (docker-ce) is not installed")
	}
	if info, err := h.m.d.docker.Info(ctx); err != nil {
		inv.unchecked = "the Docker daemon does not answer (" + err.Error() + ")"
	} else {
		inv.containers, inv.images = info.Containers, info.Images
		if inv.unchecked, err = h.m.refuseLabelled(ctx); err != nil {
			return inv, err
		}
		if vols, err := h.m.d.docker.ListVolumes(ctx, nil); err != nil {
			inv.unchecked = "the Docker daemon could not list its volumes (" + err.Error() + ")"
		} else {
			inv.volume = len(vols)
		}
	}
	if in.Purge {
		if inv.unchecked != "" {
			return inv, errcode.New(errcode.SystemPurgeRefused,
				"deleting the data needs the Docker daemon to count and check the containers, but "+inv.unchecked+
					"; start the daemon, or uninstall without deleting the data")
		}
		for _, p := range dockerPurgePaths {
			if err := h.m.d.purge.CheckPurgeable(p); err != nil {
				return inv, errcode.New(errcode.SystemPurgeRefused, "cannot delete "+p+": "+err.Error())
			}
		}
		if inv.dataRoot, err = h.m.dockerDataRoot(); err != nil {
			return inv, err
		}
	}
	for _, p := range []string{dockerListPath, dockerKeyringPath} {
		owned, err := env.Files.Owns(ctx, ID, p)
		if err != nil {
			return inv, fmt.Errorf("system: read the ownership of %s: %w", p, err)
		}
		if owned {
			inv.owned = append(inv.owned, p)
		}
	}
	return inv, nil
}

func (h dockerUninstallHandler) Plan(ctx context.Context, env core.Env, in DockerUninstallInput) (core.PlanOutcome, error) {
	inv, err := h.inventory(ctx, env, in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	names, err := installedDockerPackages(ctx, env, sortedDockerPackages)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	out, _, err := h.m.planSet(ctx, env, "remove", names, dockerPackages)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	state := []string{out.StateHash, "purge=" + strconv.FormatBool(in.Purge), "unchecked=" + strconv.FormatBool(inv.unchecked != "")}
	for _, p := range inv.owned {
		out.Diff = append(out.Diff, core.DiffLine{Op: "-", Text: "file " + p + " (Darkpanel wrote it)"})
		state = append(state, "owned="+p)
	}
	signIns, err := h.m.signIns(env).List(ctx)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	if len(signIns) > 0 {
		var registries []string
		for _, l := range signIns {
			registries = append(registries, registryauth.Name(l.Registry))
		}
		// The users are for admins, and an operator can read this plan.
		text := "the sign-in to " + registries[0] + ", with its password"
		if last := len(registries) - 1; last > 0 {
			text = "the sign-ins to " + strings.Join(registries[:last], ", ") + " and " + registries[last] + ", with their passwords"
		}
		out.Diff = append(out.Diff, core.DiffLine{Op: "-", Text: text})
		state = append(state, "sign-ins="+strings.Join(registries, ","))
	}
	out.Diff = append(out.Diff, core.DiffLine{Op: " ", Text: "Docker's configuration in /etc/docker stays: the packages are removed, not purged."})
	host, err := h.m.hostname()
	if err != nil {
		return core.PlanOutcome{}, err
	}
	out.Confirmation = host
	switch {
	case in.Purge:
		counts := plural(inv.containers, "container") + ", " + plural(inv.images, "image") + ", " + plural(inv.volume, "volume")
		state = append(state, "counts="+counts)
		if inv.dataRoot == "" {
			out.Diff = append(out.Diff, core.DiffLine{Op: "-", Text: "Delete " + counts + ": " + strings.Join(dockerPurgePaths, " and ") + " are deleted"})
		} else {
			// The daemon's counts are of the data under data-root, which the
			// purge leaves; only the two default directories go.
			out.Diff = append(out.Diff,
				core.DiffLine{Op: "-", Text: "Delete " + strings.Join(dockerPurgePaths, " and ")},
				core.DiffLine{Op: " ", Text: dockerDaemonConfig + " sets data-root " + inv.dataRoot + ": its " + counts + " are left alone"})
			state = append(state, "data-root="+inv.dataRoot)
		}
		out.Confirmation = "purge docker on " + host
	case inv.unchecked != "":
		out.Diff = append(out.Diff, core.DiffLine{Op: " ", Text: "The labelled-container check could not run: " + inv.unchecked +
			"; containers Darkpanel modules created are not checked"})
	default:
		out.Diff = append(out.Diff, core.DiffLine{Op: " ", Text: "Containers, images and volumes stay in " + strings.Join(dockerPurgePaths, " and ")})
	}
	sum := sha256.Sum256([]byte(strings.Join(state, "\n")))
	out.StateHash = hex.EncodeToString(sum[:])
	return out, nil
}

// signIns are the host's sign-ins to container registries. They go with Docker: without it nothing uses them and
// nobody can remove them. Whatever takes Docker off the host removes them before its packages, so that a removal which
// fails half-way leaves no password behind, and once more after them, because Docker takes sign-ins until it stops.
func (m module) signIns(env core.Env) *registryauth.Host {
	return registryauth.New(env, nil, m.d.lstat, m.d.readFile)
}

// Task re-runs the refusals and the plan's simulation, removes the registry sign-ins and the packages, then the
// repository files the ownership store records as the module's, then, with purge, the two data directories.
func (h dockerUninstallHandler) Task(ctx context.Context, env core.Env, in DockerUninstallInput) (DockerUninstalled, error) {
	out := DockerUninstalled{Removed: []string{}, Files: []string{}, Purged: []string{}}
	inv, err := h.inventory(ctx, env, in)
	if err != nil {
		return out, core.Definite(err)
	}
	names, err := installedDockerPackages(ctx, env, sortedDockerPackages)
	if err != nil {
		return out, core.Definite(err)
	}
	planned, err := h.m.simulateSet(ctx, env, "remove", names, dockerPackages)
	if err != nil {
		return out, core.Definite(err)
	}
	if err := h.m.signIns(env).RemoveAll(ctx); err != nil {
		return out, err
	}
	applied, err := runSet(ctx, env, "remove", names, planned)
	if len(applied.Removed) > 0 {
		out.Removed = applied.Removed
	}
	if err == nil {
		err = h.m.signIns(env).RemoveAll(ctx)
	}
	if err != nil {
		return out, err
	}
	for _, p := range inv.owned {
		if err := env.Files.Remove(ctx, ID, p); err != nil {
			return out, fmt.Errorf("system: remove %s: %w", p, err)
		}
		out.Files = append(out.Files, p)
	}
	if !in.Purge {
		return out, nil
	}
	for _, p := range dockerPurgePaths {
		// The plan checked both paths; this refusal means the host changed since.
		if err := h.m.d.purge.PurgeDir(p); err != nil {
			return out, errcode.Wrap(errcode.SystemPurgeRefused, err, "Docker was removed, but "+p+" was not deleted: "+err.Error())
		}
		out.Purged = append(out.Purged, p)
	}
	return out, nil
}

// Verify checks the five packages, the removed repository files and the registry sign-ins are gone.
func (h dockerUninstallHandler) Verify(ctx context.Context, env core.Env, _ DockerUninstallInput, out DockerUninstalled) error {
	versions, err := installedVersions(ctx, env)
	if err != nil {
		return err
	}
	for _, n := range dockerPackages {
		if _, ok := versions[n]; ok {
			return fmt.Errorf("system: %s is still installed", n)
		}
	}
	for _, p := range out.Files {
		if _, err := h.m.d.readFile(p); !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("system: %s is still present", p)
		}
	}
	left, err := h.m.signIns(env).List(ctx)
	if err == nil && len(left) > 0 {
		name := registryauth.Name(left[0].Registry)
		err = errcode.New(errcode.PlanStateChanged, "Docker is removed, but somebody signed the host in to "+name+
			" meanwhile, and the password is still stored; revoke it at "+name)
	}
	return err
}

// dockerDataRoot returns the data-root daemon.json sets, "" when it sets none or names /var/lib/docker.
func (m module) dockerDataRoot() (string, error) {
	b, err := m.d.readFile(dockerDaemonConfig)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("system: read %s: %w", dockerDaemonConfig, err)
	}
	var cfg struct {
		DataRoot string `json:"data-root"`
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		return "", errcode.New(errcode.SystemPurgeRefused, dockerDaemonConfig+" is not valid JSON, so the data-root it may set cannot be told: "+err.Error())
	}
	if root := strings.TrimRight(cfg.DataRoot, "/"); root != "" && root != dockerPurgePaths[0] {
		return root, nil
	}
	return "", nil
}

// dockerHeld refuses to take Docker away while the firewall's Docker integration is on, and while something on
// the host has not ended.
func (m module) dockerHeld(ctx context.Context, env core.Env) error {
	on, err := m.d.firewallIntegration(ctx, env)
	if err != nil {
		return err
	}
	if !on {
		return unfinished(ctx, env)
	}
	detail := "the firewall's Docker integration is on; turn it off first with firewall.docker.disable"
	enabled, err := moduleEnabled(ctx, env, "firewall")
	if err != nil {
		return err
	}
	if !enabled {
		detail += ", which needs you to enable the firewall module"
	}
	return errcode.New(errcode.SystemFirewallIntegrationOn, detail)
}

// refuseLabelled refuses to take Docker away while a container belongs to a Darkpanel module. unchecked says why
// the daemon does not tell, "" when it does.
func (m module) refuseLabelled(ctx context.Context) (unchecked string, err error) {
	labelled, err := m.labelledContainers(ctx)
	if err != nil {
		return "the Docker daemon could not list its containers (" + err.Error() + ")", nil
	}
	if len(labelled) == 0 {
		return "", nil
	}
	names := make([]string, len(labelled))
	for i, l := range labelled {
		names[i] = l.String()
	}
	return "", errcode.New(errcode.SystemDockerLabelled,
		"remove these containers through their Darkpanel pages first: "+strings.Join(names, ", "))
}

// unfinished refuses while something on the host has not ended, since what uses Docker then fails and can be
// neither undone nor repaired without it. The revert of a firewall change could turn the Docker integration back
// on for a host without Docker.
func unfinished(ctx context.Context, env core.Env) error {
	open, err := lifecycle.Holders(ctx, env.DB, env.ChangeID)
	if err != nil {
		return fmt.Errorf("system: %w", err)
	}
	firewall := slices.DeleteFunc(slices.Clone(open), func(h lifecycle.Holder) bool { return !strings.HasPrefix(h.Action, "firewall.") })
	if err := refuseOpen(errcode.SystemFirewallPending,
		"keep, revert or repair these firewall changes first; a revert could turn the Docker integration back on: ", firewall); err != nil {
		return err
	}
	return refuseOpen(errcode.SystemChangePending, "finish or settle these before removing Docker: ", open)
}

// firewallDockerFlag reads the firewall module's stored Docker integration flag from the agent DB; no row is
// off. The flag counts whether or not the module is enabled, because disabling it leaves the integration's rules.
func firewallDockerFlag(ctx context.Context, env core.Env) (bool, error) {
	var on bool
	err := env.DB.Read().QueryRowContext(ctx, "SELECT docker FROM firewall_settings WHERE id = 1").Scan(&on)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("system: read the firewall's Docker integration: %w", err)
	}
	return on, nil
}

// moduleEnabled reads the enabled flag the controller last pushed to the agent (core_meta
// module_enabled.<id>); with no row it reports enabled, so a message never claims a module is off unread.
func moduleEnabled(ctx context.Context, env core.Env, id string) (bool, error) {
	var v string
	err := env.DB.Read().QueryRowContext(ctx, "SELECT value FROM core_meta WHERE key = ?", "module_enabled."+id).Scan(&v)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return true, nil
	case err != nil:
		return false, fmt.Errorf("system: read whether the %s module is enabled: %w", id, err)
	}
	return v != "0", nil
}

func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return strconv.Itoa(n) + " " + noun + "s"
}
