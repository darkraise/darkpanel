package docker

import (
	"context"

	"github.com/darkraise/darkpanel/internal/core"
)

// RegistryList is what docker.registry.list answers.
type RegistryList struct {
	Registries []RegistrySignIn `json:"registries" jsonschema_description:"The host's sign-ins, ordered by registry; at most 20."`
}

// RegistrySignIn is one stored sign-in, without its password.
type RegistrySignIn struct {
	Registry string `json:"registry" jsonschema_description:"The registry as its images name it; docker.io for Docker Hub."`
	User     string `json:"user"`
	SetAt    string `json:"setAt" jsonschema_description:"When the host was signed in."`
	State    string `json:"state" jsonschema:"enum=accepted,enum=unchecked,enum=refused,enum=unreadable" jsonschema_description:"accepted: the registry takes the sign-in. unchecked: the registry takes any password or did not say whether it looks at them, so a wrong one shows only at a pull. refused: the registry no longer takes it, and nothing uses it until it does again. unreadable: the agent cannot open the stored password, so nothing uses it."`
	StateAt  string `json:"stateAt" jsonschema_description:"When the registry last said so, or the sign-in was last used with success."`
}

func (k dk) registryList() core.ActionDef {
	return core.DefineRead[NoInput, RegistryList](core.ActionSpec{
		Name: ID + ".registry.list", Version: 1, Class: core.ClassRead, Side: core.SideAgent, MinScope: core.ScopeAdmin,
		Summary: "List the host's sign-ins to container registries, without their passwords. No registry is asked.",
	}, registryListHandler{k: k})
}

type registryListHandler struct{ k dk }

func (h registryListHandler) Read(ctx context.Context, env core.Env, _ NoInput) (RegistryList, error) {
	logins, err := h.k.signIns(env).List(ctx)
	if err != nil {
		return RegistryList{}, err
	}
	out := RegistryList{Registries: []RegistrySignIn{}}
	for _, l := range logins {
		out.Registries = append(out.Registries, RegistrySignIn{
			Registry: l.Registry, User: l.Username, SetAt: checkTime(l.SetAt), State: l.State, StateAt: checkTime(l.StateAt),
		})
	}
	return out, nil
}
