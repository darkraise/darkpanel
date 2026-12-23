package headscale

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/tailscale/hujson"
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
