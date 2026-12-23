package headscale

import "github.com/darkraise/darkpanel/internal/core"

// careActions keep the server going: its updates, its API key and its relays.
func (m module) careActions() []core.ActionDef {
	return []core.ActionDef{m.serverUpdate(), m.keyRenew(), m.relaysApply()}
}
