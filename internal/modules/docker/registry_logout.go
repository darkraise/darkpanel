package docker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/docker/imagecheck"
	"github.com/darkraise/darkpanel/internal/modules/docker/registryauth"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// maxNamed is how many containers the plan of a sign-out names.
const maxNamed = 10

// RegistryLogoutInput is docker.registry.logout's input.
type RegistryLogoutInput struct {
	Registry string `json:"registry" jsonschema_description:"The registry of a stored sign-in, as docker.registry.list names it."`
}

// RegistryLogout is docker.registry.logout's output.
type RegistryLogout struct {
	Registry string `json:"registry"`
	User     string `json:"user" jsonschema_description:"Whose sign-in was deleted."`
}

func (k dk) registryLogout() core.ActionDef {
	return core.DefineMutating[RegistryLogoutInput, RegistryLogout](core.ActionSpec{
		Name: ID + ".registry.logout", Version: 1, Class: core.ClassIrreversible, Side: core.SideAgent,
		Summary:     "Sign the host out of a container registry for good: the stored user and password are deleted. Containers and images stay.",
		LockKeysFor: registryLockKeys, LockKeyPrefixes: []string{registryauth.LockPrefix},
		MinScope: core.ScopeAdmin, AdminRecord: true, ApplyTimeout: 30 * time.Second,
	}, registryLogoutHandler{k: k})
}

type registryLogoutHandler struct{ k dk }

// find is the sign-in that in names.
func (h registryLogoutHandler) find(ctx context.Context, env core.Env, in RegistryLogoutInput) (*registryauth.Login, error) {
	registry, problem := registryauth.Normalize(in.Registry)
	if problem != "" {
		return nil, composeInvalid("/registry", problem)
	}
	l, err := h.k.signIns(env).Get(ctx, registry)
	if err == nil && l == nil {
		err = refuse(errcode.NotFound, "this host has no sign-in to %s", registryauth.Name(registry))
	}
	return l, err
}

func (h registryLogoutHandler) Plan(ctx context.Context, env core.Env, in RegistryLogoutInput) (core.PlanOutcome, error) {
	l, err := h.find(ctx, env, in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	name := registryauth.Name(l.Registry)
	diff := []core.DiffLine{{Op: "-", Text: "the sign-in of " + l.Username + " to " + name}}
	containers, err := h.k.containersOf(ctx, env, l.Registry)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	if n := len(containers) - maxNamed; n > 0 {
		containers = append(containers[:maxNamed-1], fmt.Sprintf("%s and %d more", containers[maxNamed-1], n))
	}
	if len(containers) > 0 {
		diff = append(diff, core.DiffLine{Op: " ", Text: "containers made from images of " + name + ": " + strings.Join(containers, ", ")})
	}
	diff = append(diff,
		core.DiffLine{Op: " ", Text: "running containers keep running; private images of " + name + " can then not be pulled, checked or updated"},
		core.DiffLine{Op: " ", Text: "older copies of the agent's database keep the sealed password: revoke the token at " + name + " to end its use"})
	if l.Registry == registryauth.Hub {
		diff = append(diff, core.DiffLine{Op: " ", Text: "public images are pulled without an account again, under the limit for this host's address"})
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%s\x00%s", l.Registry, l.Tag, l.Username))
	return core.PlanOutcome{Diff: diff, StateHash: hex.EncodeToString(sum[:]), Confirmation: l.Registry}, nil
}

// containersOf are the names of the containers that were made from an image of
// registry, sorted. One whose image the host built itself, by the last check,
// is left out: a name without a registry reads like one of Docker Hub's. So is
// one that the Engine cannot show, which keeps nobody from signing out.
func (k dk) containersOf(ctx context.Context, env core.Env, registry string) ([]string, error) {
	containers, err := k.d.docker.ListContainers(ctx, dockerapi.ListContainersOptions{All: true})
	if err != nil {
		return nil, engineError("containers", "", err)
	}
	checks, err := loadChecks(ctx, env.DB)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, c := range containers {
		if ref, err := k.containerRef(ctx, c); err == nil && registryauth.Of(ref) == registry && checks[ref].Status != imagecheck.Local {
			names = append(names, projectContainerName(c.Names))
		}
	}
	slices.Sort(names)
	return names, nil
}

func (h registryLogoutHandler) Apply(ctx context.Context, env core.Env, in RegistryLogoutInput) (RegistryLogout, error) {
	l, err := h.find(ctx, env, in)
	if err != nil {
		return RegistryLogout{}, err
	}
	if err := h.k.signIns(env).Remove(ctx, l.Registry); err != nil {
		return RegistryLogout{}, err
	}
	return RegistryLogout{Registry: l.Registry, User: l.Username}, nil
}

func (h registryLogoutHandler) Verify(ctx context.Context, env core.Env, in RegistryLogoutInput, _ RegistryLogout) error {
	registry, _ := registryauth.Normalize(in.Registry)
	host := h.k.signIns(env)
	l, err := host.Get(ctx, registry)
	if err != nil {
		return err
	}
	if l != nil {
		return fmt.Errorf("docker: the sign-in to %s is still stored", registry)
	}
	// Without a row the file's own entries count as made by hand.
	left, _, err := host.ByHand(ctx)
	if err == nil && slices.Contains(left, registry) {
		err = fmt.Errorf("docker: %s/config.json still has an entry for %s", dockerConfigDir, registry)
	}
	return err
}
