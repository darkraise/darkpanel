package system

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/firewall"
)

// dockerInstallIn is the input of system.docker.install.
type dockerInstallIn struct {
	HostID              string `json:"hostId" jsonschema:"minLength=1"`
	FirewallIntegration bool   `json:"firewallIntegration" jsonschema_description:"Turn on the firewall's Docker integration after the install."`
	PinBackend          bool   `json:"pinBackend,omitempty" jsonschema_description:"Keep Docker on its iptables backend with one line in /etc/docker/daemon.json; needs firewallIntegration."`
	Manual              bool   `json:"manual,omitempty" jsonschema_description:"Confirms that other traffic the host forwards stops, where the firewall refuses its integration without that; needs firewallIntegration."`
}

func (m module) dockerInstallAction() core.ActionDef {
	return core.DefineComposite[dockerInstallIn, Applied](core.ActionSpec{
		Name: ID + ".docker.install", Version: 1, Unwind: core.UnwindReverse,
		Summary:  "Install Docker Engine on a host and, with the flag, turn on the firewall's Docker integration; a failed or reverted step undoes the install.",
		Rechecks: dockerModules,
	}, dockerInstallComposer{})
}

// dockerInstallComposer checks the flag, installs the engine, then turns the integration on. The firewall
// step plans only once the engine is installed: its plan asks the Docker daemon.
type dockerInstallComposer struct{}

func (dockerInstallComposer) Steps(_ context.Context, _ core.Env, in dockerInstallIn) ([]core.Step, error) {
	enable, err := json.Marshal(firewall.DockerEnableInput{PinBackend: in.PinBackend, Manual: in.Manual})
	if err != nil {
		return nil, fmt.Errorf("system: %w", err)
	}
	for _, f := range []struct {
		name string
		set  bool
	}{{"pinBackend", in.PinBackend}, {"manual", in.Manual}} {
		if f.set && !in.FirewallIntegration {
			msg := f.name + " needs firewallIntegration: only the firewall's Docker integration uses it"
			return nil, &errcode.Error{Code: errcode.InvalidInput, Detail: msg, Fields: []errcode.FieldError{{Path: "/" + f.name, Message: msg}}}
		}
	}
	check, err := json.Marshal(map[string]any{"hostId": "${input.hostId}", "firewallIntegration": in.FirewallIntegration})
	if err != nil {
		return nil, fmt.Errorf("system: %w", err)
	}
	checks := "checks that Darkpanel manages no active firewall on the host"
	if in.FirewallIntegration {
		checks = "checks that Darkpanel manages an active firewall on the host"
	}
	steps := []core.Step{
		{ID: "check", Action: core.ActionRef{Name: ID + ".docker.check", Version: 1}, Input: check, Says: checks},
		{
			ID: "engine", Host: in.HostID, Action: core.ActionRef{Name: ID + ".docker.engine-install", Version: 1},
			Input: json.RawMessage(`{}`), After: []string{"check"},
		},
	}
	if in.FirewallIntegration {
		// firewall.docker.enable is revertible, and the engine accepts a revertible step only as a composite's last.
		says := "turns on the firewall's Docker integration, so that the published ports of containers admit only what the firewall allows"
		if in.PinBackend {
			says += "; keeps Docker on its iptables backend with a line in /etc/docker/daemon.json, where that can be done"
		}
		if in.Manual {
			says += "; other traffic that the host forwards stops where Docker uses its nftables backend"
		}
		steps = append(steps, core.Step{
			ID: "firewall", Host: in.HostID, Action: core.ActionRef{Name: "firewall.docker.enable", Version: 1},
			Input: enable, After: []string{"engine"}, DeferPlan: true, Says: says,
		})
	}
	return steps, nil
}

// Output is what the engine step installed.
func (dockerInstallComposer) Output(_ context.Context, _ core.Env, _ dockerInstallIn, steps map[string]json.RawMessage) (Applied, error) {
	raw, ok := steps["engine"]
	if !ok {
		return Applied{}, errors.New("system: the Docker install has no output of its engine step")
	}
	var out Applied
	if err := json.Unmarshal(raw, &out); err != nil {
		return Applied{}, fmt.Errorf("system: the Docker install's engine output: %w", err)
	}
	return out, nil
}
