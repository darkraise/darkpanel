package guard

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/platform/netfilter"
)

// GuardID is the id of the firewall's lockout guard.
const GuardID = "firewall.lockout"

// FlowResult is one protected flow on one in-interface and its verdict.
type FlowResult struct {
	Flow   string // human-readable: "ssh from 203.0.113.7 to 192.0.2.1:22 on eth0"
	Result fwstate.Result
	// home says that the in-interface has the address the flow goes to.
	home bool
}

// Checker runs the lockout guard against a host.
type Checker struct {
	Host Host // nil: LiveHost{}
}

// Check runs the lockout guard against this host; see Checker.Check.
func Check(ctx context.Context, env core.Env, st fwstate.Loaded, in Input) (core.Guard, []FlowResult, error) {
	return Checker{}.Check(ctx, env, st, in)
}

// Check gathers the host's live facts, builds every protected flow from
// them and from in, evaluates each flow with in.Eval against st on every
// eligible in-interface, and returns the firewall.lockout guard with one
// FlowResult per flow and interface. The guard fails when any flow is not
// accepted, except that a flow from any internet address, given in.Before,
// fails only on a cell that in.Before neither drops nor rejects. A session that
// is dead is left out, and so is a listener of the controller that a client does
// not use. Given in.Before the packets below a flow that a WireGuard interface
// carries are protected too. A change of IPv6 forwarding that stops router
// advertisements adds one unknown flow (raFlows). in.Compare can have every flow
// compared with in.Before. What Darkpanel cannot read of Docker's nftables rules
// decides nothing, before the change or after it, and the guard's message names
// it; a port that Docker publishes is still followed to its container
// (facts.translated). Check never decides overridability or hard refusals; a fact it
// cannot read is an error.
func (c Checker) Check(ctx context.Context, env core.Env, st fwstate.Loaded, in Input) (core.Guard, []FlowResult, error) {
	if in.Eval == nil {
		return core.Guard{}, nil, errors.New("firewall: the guard has no evaluator")
	}
	h := c.Host
	if h == nil {
		h = LiveHost{}
	}
	f, err := gatherFacts(ctx, env, h)
	if err != nil {
		return core.Guard{}, nil, err
	}
	unknown, unlisted := st.NFT.Unread()
	st, in.Before = f.translated(st, in.Before)
	flows := buildFlows(in, f)
	for i := range flows {
		flows[i].compared = flows[i].compared || in.Compare != ""
	}
	ra, err := raFlows(ctx, env, h, st)
	if err != nil {
		return core.Guard{}, nil, err
	}
	r := newRouter(h, f, st)
	flows = r.used(slices.DeleteFunc(flows, func(fl flow) bool { return fl.session && r.dead(fl.pkt) }))
	if in.Before != nil {
		flows = append(flows, r.wireguardFlows(flows)...)
	}
	var results []FlowResult
	skipped := 0
	for _, fl := range append(flows, ra...) {
		res, n := r.checkFlow(fl, in)
		results = append(results, res...)
		skipped += n
	}
	g := verdict(results, skipped)
	if len(unknown) > 0 {
		g.Message += "; rules of Docker's that Darkpanel does not know were left out: " + strings.Join(unknown, ", ")
	}
	if len(unlisted) > 0 {
		g.Message += "; Docker's tables could not be read and were left out: " + strings.Join(unlisted, ", ")
	}
	return g, results, nil
}

// evaluate walks one probe through the ruleset of its family in r's state.
func evaluate(r *router, p probe, eval func(*netfilter.Ruleset, fwstate.Packet, fwstate.Router) fwstate.Result) fwstate.Result {
	if p.unknown != "" {
		return fwstate.Result{Verdict: fwstate.Unknown, Reason: p.unknown}
	}
	rs := r.rules[p.pkt.Family]
	if rs == nil {
		return fwstate.Result{Verdict: fwstate.Unknown, Reason: "no " + string(p.pkt.Family) + " ruleset was read"}
	}
	return eval(rs, p.pkt, r.route)
}

// verdict is the guard for the results: OK only when every flow is
// accepted, so a drop, a reject, an unknown and any verdict the guard does
// not know all fail it. skipped counts the probes left out because the
// before-state already blocked them; the message reports them, since a pass
// that left probes out says less than one that checked every probe. A flow that
// fails alike on several interfaces, such as every bridge of Docker's, is named
// once, with the one that has the address it goes to, or else the first of them.
func verdict(results []FlowResult, skipped int) core.Guard {
	type cut struct {
		flow, iface, why string
		more             int
	}
	var cuts []cut
	advice := ""
	for _, fr := range results {
		if fr.Result.Verdict == fwstate.Accept {
			continue
		}
		v := string(fr.Result.Verdict)
		if v == "" {
			v = "no verdict"
		}
		if fr.Result.Reason != "" {
			v += " (" + fr.Result.Reason + ")"
		}
		if fr.Result.Verdict == fwstate.Drop || fr.Result.Verdict == fwstate.Reject {
			advice = "; first add a rule that allows this traffic"
		}
		c := cut{flow: fr.Flow, why: v}
		if i := strings.LastIndex(c.flow, " on "); i >= 0 && !strings.Contains(c.flow[i+4:], " ") {
			c.flow, c.iface = c.flow[:i], c.flow[i:]
		}
		at := slices.IndexFunc(cuts, func(o cut) bool { return c.iface != "" && o.iface != "" && o.flow == c.flow && o.why == c.why })
		if at >= 0 {
			cuts[at].more++
			if fr.home {
				cuts[at].iface = c.iface
			}
			continue
		}
		cuts = append(cuts, c)
	}
	failed := make([]string, len(cuts))
	for i, c := range cuts {
		failed[i] = c.flow + c.iface + ": " + c.why
		switch {
		case c.more == 1:
			failed[i] += ", and on 1 more interface"
		case c.more > 1:
			failed[i] += fmt.Sprintf(", and on %d more interfaces", c.more)
		}
	}
	switch {
	case len(failed) > 0:
		return core.Guard{ID: GuardID, Message: "the change would cut " + strings.Join(failed, "; ") + advice}
	case len(results) == 0 && skipped == 0:
		return core.Guard{ID: GuardID, OK: true, Message: "no protected flow to check"}
	case skipped > 0:
		return core.Guard{ID: GuardID, OK: true, Message: fmt.Sprintf("every protected flow passes (%d checked, %d already blocked before the change)", len(results), skipped)}
	}
	return core.Guard{ID: GuardID, OK: true, Message: fmt.Sprintf("every protected flow passes (%d checked)", len(results))}
}
