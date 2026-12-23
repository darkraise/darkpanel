package headscale

import "github.com/darkraise/darkpanel/internal/core"

// serverActions set the server up, read it, start it again and take it away.
func (m module) serverActions() []core.ActionDef {
	return []core.ActionDef{m.serverRun(), m.serverStatus(), m.serverRestart(), m.serverRemove(), m.dataDelete()}
}
