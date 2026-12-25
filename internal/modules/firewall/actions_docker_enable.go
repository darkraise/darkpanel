package firewall

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/platform/netfilter"
)

// DockerEnableInput is the input of firewall.docker.enable (v1).
type DockerEnableInput struct {
	core.Guarded
	PinBackend bool `json:"pinBackend,omitempty" jsonschema_description:"Keeps Docker on its iptables backend with one line in /etc/docker/daemon.json, where that can be done; Docker is not restarted."`
	Manual     bool `json:"manual,omitempty" jsonschema_description:"Confirms that other traffic the host forwards stops, because UFW's default for routed traffic becomes deny where Docker uses its nftables backend."`
}

// DockerDisableInput is the input of firewall.docker.disable (v1).
type DockerDisableInput struct{ core.Guarded }

// dockerEnable is firewall.docker.enable: turn the Docker integration on,
// writing the block and the stored rows' container rules in one change, and the
// gate where Docker uses nftables now or next; a no-op when it is on. Where Docker
// uses nftables now, UFW's default for routed traffic goes from allow to deny.
func (f fw) dockerEnable() core.ActionDef {
	return defineMutation(core.ActionSpec{Name: "firewall.docker.enable", Summary: "Enable the Docker integration."}, mutation[DockerEnableInput]{
		f:       f,
		guarded: func(in DockerEnableInput) core.Guarded { return in.Guarded },
		manual:  func(in DockerEnableInput) bool { return in.Manual },
		build: func(ctx context.Context, env core.Env, in DockerEnableInput) buildFunc {
			return func(cfg fwstate.Config, cur fwstate.Loaded) (change, error) {
				st, err := f.dockerState(ctx, env, cur)
				if err != nil {
					return change{}, err
				}
				if st.cfg.Enabled {
					if err := refuseLostBlock(cfg); err != nil {
						return change{}, err
					}
				}
				open := exposureInput{cfg: cfg, cur: cur, st: st}
				if st.onNFT() && ufwAlone(cur) {
					if _, err := f.exposureNet(&open); err != nil {
						return change{}, fmt.Errorf("firewall: %w", err)
					}
					st.seen.open = openings(open)
				}
				c, err := dockerEnableChange(env, cfg, cur, st)
				if err != nil {
					return change{}, err
				}
				if c.flag != nil {
					next, err := f.edit(cfg, vectors(c.ops)...)
					if err != nil {
						return change{}, err
					}
					for _, text := range exposureManualNotes(next, cur, st) {
						c.notes = append(c.notes, core.DiffLine{Op: " ", Text: "manual route rule " + text})
					}
					// A note from before belongs to a default that is gone.
					c = c.noted(st.host, "")
					if st.onNFT() {
						if c, err = f.closeRouted(c, cfg, st); err != nil {
							return change{}, err
						}
					}
					if c, err = f.withGate(c, cfg, cur, st); err != nil {
						return change{}, err
					}
					if c.gate != nil {
						c.notes = append(c.notes, closedPorts(open, st.seen.open, c.gate.text)...)
					}
				}
				if !in.PinBackend {
					return c, nil
				}
				c = withPin(c, f.pinReason(ctx, env, st))
				if c.pin != nil {
					c.pinOnly, c.pin.spare = c.flag == nil, c.flag != nil
				}
				return c, nil
			}
		},
		check: func(ctx context.Context, env core.Env, _ DockerEnableInput, cfg fwstate.Config) error {
			host, err := readDockerHost(ctx, env.DB)
			if err != nil {
				return fmt.Errorf("firewall: verify: %w", err)
			}
			if host.RoutedBefore == routedAllow && cfg.DefaultForward == "ACCEPT" {
				return mismatch("UFW's default for routed traffic is still allow after the change")
			}
			return dockerFlagCheck(ctx, env, cfg, true)
		},
	})
}

// dockerDisable is firewall.docker.disable: turn the Docker integration off,
// removing the block, the container rules, the owned chains and the gate, and
// putting UFW's default for routed traffic back, while keeping the stored rows and
// settings; a no-op when it is off.
func (f fw) dockerDisable() core.ActionDef {
	return defineMutation(core.ActionSpec{Name: "firewall.docker.disable", Summary: "Disable the Docker integration."}, mutation[DockerDisableInput]{
		f:       f,
		guarded: func(in DockerDisableInput) core.Guarded { return in.Guarded },
		build: func(ctx context.Context, env core.Env, _ DockerDisableInput) buildFunc {
			return func(cfg fwstate.Config, cur fwstate.Loaded) (change, error) {
				// Removing the block needs no facts, and turning the integration
				// off must not depend on the daemon answering.
				st, err := f.dockerStored(ctx, env, cur)
				if err != nil {
					return change{}, err
				}
				c, err := dockerDisableChange(env, cfg, st)
				if err != nil || c.flag == nil {
					return c, err
				}
				if c, err = reopenRouted(c, cfg, cur, st); err != nil {
					return change{}, err
				}
				if st.onNFT() && !opensWhenOff(cfg, cur, st) {
					after, err := f.turnedOff(env, cfg, cur, st)
					if err != nil {
						return change{}, err
					}
					open, partly, err := f.openAfterwards(cfg, after, st)
					if err != nil {
						return change{}, err
					}
					c.notes = append(c.notes, openThen(open, partly)...)
				}
				if c, err = f.withGate(c, cfg, cur, st); err != nil {
					return change{}, err
				}
				return f.withoutPin(ctx, env, c)
			}
		},
		check: func(ctx context.Context, env core.Env, _ DockerDisableInput, cfg fwstate.Config) error {
			return dockerFlagCheck(ctx, env, cfg, false)
		},
	})
}

// dockerEnableChange is the change that turns the integration on, or a
// refusal (firewall.unsupported_integration) when the host cannot carry it
// (spec 2.6).
func dockerEnableChange(env core.Env, cfg fwstate.Config, cur fwstate.Loaded, st dockerState) (change, error) {
	if st.cfg.Enabled {
		return change{}, nil
	}
	if !st.available {
		return change{}, errcode.New(errcode.FirewallUnsupportedIntegration, "the Docker integration needs Docker: "+st.reason)
	}
	if reasons := dockerUnsupported(st); len(reasons) > 0 {
		return change{}, errcode.New(errcode.FirewallUnsupportedIntegration,
			"the Docker integration is not supported on this host: "+strings.Join(reasons, "; "))
	}
	if err := refuseOpenIncoming(true, cfg); err != nil {
		return change{}, err
	}
	if conflicts := dockerfw.ExemptionConflicts(st.cfg.Settings.ForwardExemptions, st.facts.Networks); len(conflicts) > 0 {
		return change{}, errcode.New(errcode.FirewallUnsupportedIntegration,
			"a forward exemption points into a Docker network: "+strings.Join(conflicts, "; "))
	}
	uncovered, err := denUncoveredForwards(cur, st.cfg.Settings.ForwardExemptions)
	if err != nil {
		return change{}, err
	}
	if len(uncovered) > 0 {
		return change{}, errcode.New(errcode.FirewallUnsupportedIntegration,
			"foreign port forwards need an entry in forwardExemptions before the integration is enabled: "+strings.Join(uncovered, "; "))
	}

	files, err := blockFiles(cfg, st, true)
	if err != nil {
		return change{}, err
	}
	ops, err := containerRuleOps(cfg, realizedRules(st), nil, newULID(env))
	if err != nil {
		return change{}, err
	}
	on := true
	return change{flag: &on, files: files, reload: true, ops: ops}, nil
}

// denUncoveredForwards describes each foreign nat PREROUTING DNAT rule of
// both families that no exemption covers, with the exemption proposed for
// it.
func denUncoveredForwards(cur fwstate.Loaded, ex []dockerfw.Exemption) ([]string, error) {
	var out []string
	for _, fam := range []struct {
		family fwstate.Family
		rs     *netfilter.Ruleset
	}{{fwstate.V4, cur.V4}, {fwstate.V6, cur.V6}} {
		if fam.rs == nil {
			continue
		}
		nat := fam.rs.Table("nat")
		if nat == nil {
			continue
		}
		for _, r := range dockerfw.ForeignDNAT(nat) {
			if dockerfw.Covered(r, ex) {
				continue
			}
			proposed, ok := dockerfw.Propose(r, fam.family)
			if !ok {
				out = append(out, r.Text+" -> no exemption can name it")
				continue
			}
			b, err := json.Marshal(proposed)
			if err != nil {
				return nil, fmt.Errorf("firewall: propose an exemption: %w", err)
			}
			out = append(out, r.Text+" -> propose "+string(b))
		}
	}
	return out, nil
}

// dockerDisableChange is the change that turns the integration off. It reads
// none of Docker's facts, so it works with the daemon unreachable, and it
// keeps the stored rows and settings, so a later enable restores the same
// policy. The owned-chain cleanup removes the loaded chains itself.
func dockerDisableChange(env core.Env, cfg fwstate.Config, st dockerState) (change, error) {
	if !st.cfg.Enabled {
		return change{}, nil
	}
	files, err := blockFiles(cfg, st, false)
	if err != nil {
		return change{}, err
	}
	ops, err := containerRuleOps(cfg, nil, nil, newULID(env))
	if err != nil {
		return change{}, err
	}
	off := false
	return change{flag: &off, files: files, cleanup: true, ops: ops}, nil
}

// refuseLostBlock refuses to turn on an integration that is on and whose block is gone
// from UFW's files, as after "ufw reset": only the repair writes it again.
func refuseLostBlock(cfg fwstate.Config) error {
	for _, after := range statusAfterFiles {
		if _, ok, err := dockerfw.BlockOf(cfg.Files[after.path].Data); err == nil && !ok {
			return errcode.New(errcode.InvalidInput,
				"the Docker integration is on already, but its block is gone from "+after.path+"; run firewall.docker.repair")
		}
	}
	return nil
}

// dockerFlagCheck is the verify of firewall.docker.enable (on) and
// firewall.docker.disable: the stored flag is on, and both after files hold
// the Docker block, exactly when the change turned the integration on.
func dockerFlagCheck(ctx context.Context, env core.Env, cfg fwstate.Config, on bool) error {
	dc, err := readDockerConfig(ctx, env.DB)
	if err != nil {
		return fmt.Errorf("firewall: verify: %w", err)
	}
	if dc.Enabled != on {
		return mismatch("the stored Docker integration flag is %t after the change", dc.Enabled)
	}
	for _, p := range []string{"/etc/ufw/after.rules", "/etc/ufw/after6.rules"} {
		_, ok, err := dockerfw.BlockOf(cfg.Files[p].Data)
		if err != nil {
			return fmt.Errorf("firewall: verify: %s: %w", p, err)
		}
		switch {
		case ok && !on:
			return mismatch("%s holds the Docker block after the change", p)
		case !ok && on:
			return mismatch("%s holds no Docker block after the change", p)
		}
	}
	return nil
}
