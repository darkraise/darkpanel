package firewall

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/modules/firewall/model"
)

// publishedLines names, for each incoming rule that p adds, the published ports that it
// fits and does not decide about. Without an answer of Docker there are none, nor for
// Darkpanel's own services, whose plans nobody reads.
func (f fw) publishedLines(ctx context.Context, env core.Env, p prepared) ([]core.DiffLine, error) {
	var rules []model.Rule
	for _, g := range ruleGroups(p.tg.final) {
		if slices.Contains(p.c.added, g.Rule.ID) && g.Rule.Direction == model.DirIn {
			rules = append(rules, g.Rule)
		}
	}
	if len(rules) == 0 || strings.HasPrefix(env.Principal.Actor, "system:") {
		return nil, nil
	}
	docker, err := readDockerConfig(ctx, env.DB)
	if err != nil {
		return nil, fmt.Errorf("firewall: read the Docker configuration: %w", err)
	}
	return publishedNotes(rules, len(p.c.added) > 1, p.cur, f.exposureDocker(ctx, env, docker)), nil
}

// publishedNotes is publishedLines of rules on a host with the loaded state cur and the
// Docker st. With named each note has the id of its rule.
func publishedNotes(rules []model.Rule, named bool, cur fwstate.Loaded, st dockerState) []core.DiffLine {
	why := "Docker lets everyone in to published ports before UFW's rules are asked. Turn on the Docker integration to filter them"
	switch {
	case st.cfg.Enabled:
		why = "the container rules and private sources of the Docker integration do. " +
			"Use Allow or Deny on the container's page, or firewall.container.allow and firewall.container.deny"
	case dockerOnNFT(cur):
		why = "UFW's rules for routed traffic do. Turn on the Docker integration to open and close published ports one by one"
	}
	var out []core.DiffLine
	for _, r := range rules {
		if st.cfg.Enabled && r.Action == model.ActionAllow && fromPrivate(r, st.cfg.Settings) {
			continue // the integration lets them in already
		}
		ports := portsBesides(r, cur, st.facts)
		if len(ports) == 0 {
			continue
		}
		if n := len(ports) - maxPortLines; n > 0 {
			ports = append(ports[:maxPortLines], fmt.Sprintf("and %d more", n))
		}
		name := "this rule"
		if named {
			name = "rule " + r.ID
		}
		out = append(out, core.DiffLine{Op: " ", Text: name + " does not decide about " + strings.Join(ports, ", ") + ": " + why})
	}
	return out
}

func fromPrivate(r model.Rule, s dockerfw.Settings) bool {
	from, ok := xvPrefix(r.From)
	return ok && slices.ContainsFunc(s.PrivateSources, func(p netip.Prefix) bool {
		return p.Bits() <= from.Bits() && p.Contains(from.Addr())
	})
}

// portsBesides names the published ports that the incoming rule r fits but whose packets
// Docker sends on to a container, so that UFW's incoming rules never see them. They do
// see those of a port that docker-proxy serves.
func portsBesides(r model.Rule, cur fwstate.Loaded, facts dockerfw.Facts) []string {
	type port struct {
		name     string
		past, at [2]bool // by family: past UFW, and at docker-proxy
	}
	var ports []port
	for _, c := range facts.Containers {
		for _, p := range c.Ports {
			addr := p.HostAddr.Unmap()
			if addr.IsLoopback() || !fitsPublished(r, p) {
				continue
			}
			name := strconv.Itoa(int(p.HostPort)) + "/" + p.Proto + " (" + c.Name + ")"
			i := slices.IndexFunc(ports, func(o port) bool { return o.name == name })
			if i < 0 {
				i, ports = len(ports), append(ports, port{name: name})
			}
			at := familyIndex(addr.Is4())
			past := xvHasAddress(c, addr.Is4()) && dockerTranslates(cur, addr.Is4())
			ports[i].past[at] = ports[i].past[at] || past
			ports[i].at[at] = ports[i].at[at] || !past
		}
	}
	var out []string
	for _, p := range ports {
		switch {
		case p.past[0] && p.at[1]:
			out = append(out, p.name+" over IPv4")
		case p.past[1] && p.at[0]:
			out = append(out, p.name+" over IPv6")
		case p.past[0] || p.past[1]:
			out = append(out, p.name)
		}
	}
	return out
}

// fitsPublished reports whether the incoming rule r names the published port p, as it
// would a port of the host itself.
func fitsPublished(r model.Rule, p dockerfw.Published) bool {
	addr := p.HostAddr.Unmap()
	if r.Proto != model.ProtoAny && string(r.Proto) != p.Proto || !xvPortIn(r.ToPort, p.HostPort) ||
		r.Family != model.FamilyBoth && addr.Is4() != (r.Family == model.FamilyV4) {
		return false
	}
	to, ok := xvPrefix(r.To)
	return !ok || addr.IsUnspecified() || to.Contains(addr)
}

// dockerTranslates reports whether Docker sends published ports of the family on to
// their containers by firewall rules, which its options "iptables" and "ip6tables" can
// turn off.
func dockerTranslates(cur fwstate.Loaded, v4 bool) bool {
	if dockerOnNFT(cur) {
		return true
	}
	rs := cur.V6
	if v4 {
		rs = cur.V4
	}
	if rs == nil {
		return false
	}
	nat := rs.Table("nat")
	return nat != nil && (nat.Incompatible != "" || nat.Chain("DOCKER") != nil)
}
