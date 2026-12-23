package headscale

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/tailscale/hujson"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/headscale/hsapi"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
	"github.com/darkraise/darkpanel/internal/modules/tailnet/policy"
)

const (
	policyResource = ID + ".policy:stored"
	// maxPolicy is how long a policy may be, in bytes.
	maxPolicy = 256 << 10
)

// firstPolicy is what a new server starts with.
const firstPolicy = `// Written by Darkpanel when the server was deployed.
{
	// Tags a device may carry. Only an admin of this server gives them out.
	"tagOwners": {"tag:server": []},
	"grants": [
		// People's devices reach everything.
		{"src": ["autogroup:member"], "dst": ["*"], "ip": ["*"]},
		// Servers reach each other, not people's devices.
		{"src": ["autogroup:tagged"], "dst": ["autogroup:tagged"], "ip": ["*"]},
	],
	// Keep a device's addresses when it restarts while this server is down.
	"nodeAttrs": [{"target": ["autogroup:member", "autogroup:tagged"], "attr": ["cache-network-maps"]}],
}
`

// policyFacts reads from a policy the tags a device can have, by name, and whether a device of either kind, a person's
// or one with tags, keeps its addresses when it restarts while the server is down.
func policyFacts(text string) (tags []string, cacheLine bool, err error) {
	plain, err := hujson.Standardize([]byte(text))
	if err != nil {
		return nil, false, fmt.Errorf("headscale: read the policy: %w", err)
	}
	var doc struct {
		TagOwners map[string]json.RawMessage `json:"tagOwners"`
		NodeAttrs []struct {
			Target []string `json:"target"`
			Attr   []string `json:"attr"`
		} `json:"nodeAttrs"`
	}
	if err := json.Unmarshal(plain, &doc); err != nil {
		return nil, false, fmt.Errorf("headscale: read the policy: %w", err)
	}
	caching := map[string]bool{}
	for _, a := range doc.NodeAttrs {
		for _, target := range a.Target {
			caching[target] = caching[target] || slices.Contains(a.Attr, "cache-network-maps")
		}
	}
	return slices.Sorted(maps.Keys(doc.TagOwners)), caching["*"] || caching["autogroup:member"] && caching["autogroup:tagged"], nil
}

func (m module) policyActions() []core.ActionDef {
	return []core.ActionDef{
		core.DefineRead[wire.PolicyInput, wire.Policy](reading("policy.get", "Show the access policy of the Headscale server of this host."), policyReader{m}),
		core.DefineMutating[wire.PolicySetInput, wire.Policy](
			changing("policy.set", "Replace the access policy of the Headscale server of this host, or add the line that lets devices keep their addresses while it is down.",
				core.ClassCompensable, core.ActionSpec{LockKeys: []string{policyLock}}), policySet{m}),
	}
}

func storedPolicy(ctx context.Context, api hsapi.API) (hsapi.Policy, error) { return api.Policy(ctx) }

func wirePolicy(p hsapi.Policy) (wire.Policy, error) {
	tags, cacheLine, err := policyFacts(p.Text)
	return wire.Policy{Text: p.Text, Hash: hashOf(p.Text), UpdatedAt: p.UpdatedAt, Tags: append([]string{}, tags...), CacheLine: cacheLine}, err
}

// ownedTags refuses tags that the access policy does not name as ones that a device can have.
func (m module) ownedTags(ctx context.Context, env core.Env, t tailnet, tags []string) error {
	p, err := t.api.Policy(ctx)
	if err != nil {
		return m.answer(ctx, env, t.r, err)
	}
	owned, _, err := policyFacts(p.Text)
	if err != nil {
		return err
	}
	for _, tag := range tags {
		if !slices.Contains(owned, tag) {
			return invalid("/tags", tag+" is not among the tagOwners of the access policy; add it there first")
		}
	}
	return nil
}

type policyReader struct{ m module }

func (h policyReader) Read(ctx context.Context, env core.Env, _ wire.PolicyInput) (wire.Policy, error) {
	p, err := ask(ctx, env, h.m, storedPolicy)
	if err != nil {
		return wire.Policy{}, err
	}
	return wirePolicy(p)
}

// addCacheLine adds to a policy what lets each device keep its addresses when it restarts while the server is down. The
// text around it stays byte for byte, since a person keeps it.
func addCacheLine(text string) (string, error) {
	const each = `{"target": ["autogroup:member", "autogroup:tagged"], "attr": ["cache-network-maps"]},`
	doc, err := hujson.Parse([]byte(text))
	if err != nil {
		return "", fmt.Errorf("headscale: read the policy: %w", err)
	}
	at, added := doc.StartOffset+1, "\n\t// Keep a device's addresses when it restarts while this server is down.\n\t\"nodeAttrs\": ["+each+"],"
	if !strings.HasPrefix(text[at:], "\n") {
		added += "\n"
	}
	if root, ok := doc.Value.(*hujson.Object); ok {
		for _, m := range root.Members {
			if name, ok := m.Name.Value.(hujson.Literal); !ok || name.String() != "nodeAttrs" {
				continue
			}
			if at, added = m.Value.StartOffset+1, each+" "; strings.HasPrefix(text[at:], "\n") {
				added = "\n\t\t" + each
			}
		}
	}
	out := text[:at] + added + text[at:]
	if _, there, err := policyFacts(out); err != nil || !there {
		return "", errcode.Wrap(errcode.HeadscalePolicyInvalid, err, "the policy has nodeAttrs of a form that nothing can be added to; add this by hand: "+strings.TrimSuffix(each, ","))
	}
	return out, nil
}

type policySet struct{ m module }

// policyChange is a new text for the policy, checked by the server.
type policyChange struct {
	r             *row
	api           hsapi.API
	before, after string
	cacheLine     bool // of after
}

func (h policySet) prepare(ctx context.Context, env core.Env, in wire.PolicySetInput) (c policyChange, err error) {
	switch {
	case in.AddCacheLine == (in.Text != ""):
		return c, invalid("/text", "give the new policy, or addCacheLine")
	case len(in.Text) > maxPolicy:
		return c, invalid("/text", fmt.Sprintf("a policy is at most %d KiB long", maxPolicy>>10))
	}
	if c.r, c.api, err = h.m.open(ctx, env); err != nil {
		return c, err
	}
	stored, err := c.api.Policy(ctx)
	if err != nil {
		return c, h.m.answer(ctx, env, c.r, err)
	}
	c.before, c.after = stored.Text, in.Text
	if in.AddCacheLine {
		if _, there, err := policyFacts(c.before); err != nil {
			return c, err
		} else if there {
			c.after = c.before
		}
	}
	if c.after == c.before {
		return c, nil
	}
	if in.Base != hashOf(c.before) {
		return c, refuse(errcode.HeadscalePolicyChanged, "somebody changed the policy since you opened it")
	}
	if in.AddCacheLine {
		if c.after, err = addCacheLine(c.before); err != nil {
			return c, err
		}
	}
	if err := c.api.CheckPolicy(ctx, c.after); err != nil {
		return c, h.m.answer(ctx, env, c.r, err)
	}
	_, c.cacheLine, err = policyFacts(c.after)
	return c, err
}

func (h policySet) Plan(ctx context.Context, env core.Env, in wire.PolicySetInput) (core.PlanOutcome, error) {
	c, err := h.prepare(ctx, env, in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	out := core.PlanOutcome{Diff: policy.Diff([]byte(c.before), []byte(c.after)), StateHash: stateHash(c.r.ChangeID, hashOf(c.before))}
	if c.after == c.before {
		return out, nil
	}
	if !c.cacheLine {
		out.Diff = append(out.Diff, line(" ", "it does not give every device the attribute cache-network-maps; one without it loses its addresses when it restarts while the server is down"))
	}
	via, err := h.m.d.linkViaTailnet()
	if err != nil {
		return core.PlanOutcome{}, err
	}
	if via {
		out.Diff = append(out.Diff, line(" ", "this host reaches the controller through a tailnet; a policy that blocks it can only be undone on the host itself"))
	}
	return out, nil
}

func policyState(text string) core.StateDoc { return doc(map[string]any{"hash": hashOf(text)}) }

// putPolicy stores text in place of present. The server uses a policy before it stores it, and goes on using one that it
// then refuses, so it is given the present one again.
func putPolicy(ctx context.Context, api hsapi.API, text, present string) error {
	_, err := api.SetPolicy(ctx, text)
	if !hsapi.Answered(err) || errors.Is(err, hsapi.ErrKeyRefused) {
		return err
	}
	if _, back := api.SetPolicy(ctx, present); back != nil {
		return errcode.Wrap(errcode.From(err).Code, err, errcode.From(err).Detail+"; it may use this policy all the same: restart the server, which then uses the stored one again")
	}
	return err
}

func (h policySet) Apply(ctx context.Context, env core.Env, in wire.PolicySetInput) (wire.Policy, error) {
	c, err := h.prepare(ctx, env, in)
	if err != nil {
		return wire.Policy{}, err
	}
	if c.after != c.before {
		if err := keepReplaced(ctx, env.DB, env.ChangeID, c.before); err != nil {
			return wire.Policy{}, err
		}
		after := policyState(c.after)
		e := core.Effect{Kind: core.EffectModify, Resource: policyResource, Before: policyState(c.before), After: &after}
		if _, err := h.m.perform(ctx, env, c.r, h, e, []byte(c.before), func() (entry, error) {
			return entry{resource: policyResource, state: after}, putPolicy(ctx, c.api, c.after, c.before)
		}); err != nil {
			return wire.Policy{}, err
		}
	}
	stored, err := ask(ctx, env, h.m, storedPolicy)
	if err != nil {
		return wire.Policy{}, err
	}
	return wirePolicy(stored)
}

func (h policySet) Verify(ctx context.Context, env core.Env, _ wire.PolicySetInput, _ wire.Policy) error {
	return h.m.verify(ctx, env, h)
}

func (h policySet) Observe(ctx context.Context, env core.Env, e core.Effect) (core.Observation, error) {
	all, err := held(ctx, env, h.m, func(ctx context.Context, api hsapi.API) ([]hsapi.Policy, error) {
		p, err := api.Policy(ctx)
		return []hsapi.Policy{p}, err
	})
	return observation(e, all, func(hsapi.Policy) bool { return true },
		func(p hsapi.Policy) entry { return entry{resource: policyResource, state: policyState(p.Text)} }), err
}

func (h policySet) UndoCheck(ctx context.Context, env core.Env, effects []core.Effect) error {
	return h.m.undoable(ctx, env, h, effects, "the server holds no policy", "somebody changed the policy since")
}

func (h policySet) Inverse(ctx context.Context, env core.Env, e core.Effect) (core.InverseResult, error) {
	r, api, err := h.m.open(ctx, env)
	if err != nil {
		return core.InverseResult{}, core.Definite(err)
	}
	before, err := replacedBy(ctx, env.DB, env.ChangeID)
	if err != nil {
		return core.InverseResult{}, core.Definite(err)
	}
	present, err := api.Policy(ctx)
	if err != nil {
		return core.InverseResult{}, core.Definite(h.m.answer(ctx, env, r, err))
	}
	return h.m.inverse(ctx, env, r, h, e, putPolicy(ctx, api, string(before), present.Text))
}
