package headscale

import (
	"slices"

	"github.com/darkraise/darkpanel/internal/core"
)

// manageActions are about what the server holds: users, devices, keys and the access policy.
func (m module) manageActions() []core.ActionDef {
	return slices.Concat(m.userActions(), m.nodeActions(), m.keyActions(), m.policyActions())
}
