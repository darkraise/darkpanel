package firewall

import (
	"context"
	"fmt"
	"maps"
	"strconv"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/platform/netfilter"
)

// dockerUserInUse refuses, while the Docker integration is on (flag), a
// loaded DOCKER-USER chain holding a rule that is neither Docker's own
// -j RETURN nor one of the block's rules in the family's after file (spec
// 2.6, "Adoption of DOCKER-USER"). A family whose DOCKER-USER chain is not
// loaded has nothing to refuse. A damaged block fails with a plain error:
// it cannot say which rules are Darkpanel's, and no override must clear
// that. Where Docker uses nftables nothing is refused: the chain decides nothing
// any more after the next start of the host.
func dockerUserInUse(cur fwstate.Loaded, cfg fwstate.Config, flag bool) error {
	if !flag || dockerOnNFT(cur) {
		return nil
	}
	var listed []string
	for _, fam := range []struct {
		family fwstate.Family
		loaded *netfilter.Ruleset
		path   string
	}{
		{fwstate.V4, cur.V4, "/etc/ufw/after.rules"},
		{fwstate.V6, cur.V6, "/etc/ufw/after6.rules"},
	} {
		if fam.loaded == nil {
			continue
		}
		filter := fam.loaded.Table("filter")
		if filter == nil {
			continue
		}
		chain := filter.Chain(dockerfw.ChainDockerUser)
		if chain == nil {
			continue
		}
		known, err := drefKnownRules(cfg.Files[fam.path])
		if err != nil {
			return fmt.Errorf("firewall: %s: %w", fam.path, err)
		}
		for _, r := range dockerfw.Foreign(chain, known, fam.family) {
			listed = append(listed, string(fam.family)+" "+r.Text)
		}
	}
	if len(listed) == 0 {
		return nil
	}
	return errcode.New(errcode.FirewallDockerUserInUse,
		"DOCKER-USER holds "+strconv.Itoa(len(listed))+" rule(s) the Docker integration does not own: "+
			strings.Join(listed, "; ")+
			"; remove them, or run firewall.docker.repair with discardForeign: true and manual: true")
}

// refuseStaleBlock refuses a change that writes a block with other DOCKER-USER lines than
// the kernel holds and leaves UFW off: nothing loads them then, and the loaded ones would
// count as somebody else's, which refuses every later change, turning UFW on included.
// The repair of another change goes on: its lock refuses whatever else could be done first.
func refuseStaleBlock(ctx context.Context, env core.Env, cfg0 fwstate.Config, c change, tg target) error {
	if tg.final.Enabled || c.discardForeign || c.repair && c.restore != nil || len(c.files) == 0 && c.restore == nil || dockerOnNFT(tg.pred) || !blockChainsLeft(tg.pred) {
		return nil
	}
	dc, err := readDockerConfig(ctx, env.DB)
	if err != nil {
		return err
	}
	if c.sources != nil {
		dc.Settings = *c.sources
	}
	if dockerUserInUse(tg.pred, withLeftBlock(tg.final, tg.pred, dc.Settings), true) == nil {
		return nil
	}
	// Turning UFW on loads the lines of today, and turning it off in Darkpanel takes them away.
	first := "on"
	switch {
	case cfg0.Enabled:
		first = "off"
	case c.restore != nil:
		first = "on and off again"
	}
	return errcode.New(errcode.FirewallUnsupportedIntegration,
		"this leaves UFW off, and the kernel would keep Darkpanel's present rules for Docker, which have other networks or sources. Turn UFW "+first+" in Darkpanel first, then do this again")
}

// withLeftBlock is cfg with nothing but the block that the kernel still holds
// (dockerfw.LeftBlock) in each after file that has lost it. It serves to tell whose a
// loaded rule is, and to an undo, which has to bring those chains back:
// without it Darkpanel's own rules would count as somebody else's after "ufw reset" and
// after a new installation of UFW.
func withLeftBlock(cfg fwstate.Config, cur fwstate.Loaded, s dockerfw.Settings) fwstate.Config {
	out := cfg
	for _, after := range statusAfterFiles {
		e := cfg.Files[after.path]
		if _, ok, err := dockerfw.BlockOf(e.Data); ok || err != nil {
			continue
		}
		block := dockerfw.LeftBlock(familyRules(cur, after.family), s, after.family)
		if block == nil {
			continue
		}
		data, err := dockerfw.WithBlock(nil, block)
		if err != nil {
			continue
		}
		if out.Files = maps.Clone(out.Files); out.Files == nil {
			out.Files = map[string]core.RestoreEntry{}
		}
		e.Present, e.Data = true, data
		out.Files[after.path] = e
	}
	return out
}

// drefKnownRules returns the DOCKER-USER rules of the block in the after
// file e; an absent file, a file without the block or a block without the
// chain gives none.
func drefKnownRules(e core.RestoreEntry) ([]netfilter.Rule, error) {
	if !e.Present {
		return nil, nil
	}
	block, ok, err := dockerfw.BlockOf(e.Data)
	if err != nil || !ok {
		return nil, err
	}
	rs, err := dockerfw.BlockRules(block)
	if err != nil {
		return nil, err
	}
	filter := rs.Table("filter")
	if filter == nil {
		return nil, nil
	}
	chain := filter.Chain(dockerfw.ChainDockerUser)
	if chain == nil {
		return nil, nil
	}
	return chain.Rules, nil
}

// refuseOpenIncoming refuses a change after which the Docker integration is
// on (flagAfter) and the incoming policy of the final configuration is
// ACCEPT: docker-proxy serves a proxied family's published ports through
// INPUT, so the policy must keep them closed (spec 2.6, "Proxied
// families").
func refuseOpenIncoming(flagAfter bool, final fwstate.Config) error {
	if !flagAfter || final.DefaultInput != "ACCEPT" {
		return nil
	}
	return errcode.New(errcode.FirewallUnsupportedIntegration,
		"the Docker integration needs DEFAULT_INPUT_POLICY DROP or REJECT: an ACCEPT policy leaves every proxied published port open")
}
