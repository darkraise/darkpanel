package core

import (
	"context"

	"github.com/darkraise/darkpanel/internal/core/store"
)

// UsedName is one public name that something in Darkpanel depends on.
type UsedName struct {
	Name      string // lower-case ASCII, no final dot
	User      string // "the panel", "the DERP server of vps-1", "the agents of vps-1, db-1, web-2 and 4 more"
	Direct    bool   // its users cannot pass Cloudflare's proxy
	Idle      bool   // nothing here needs it now: no host that dials it is connected, the host it belongs to is revoked, or its source found that it does not lead to its server
	Page      string // the web path where it is managed, such as "/derp"; "" when no page manages it
	PageTitle string // "DERP"
	Advice    string // what helps, such as AdviceNewAddress; a refusal says it before the page
	Source    string // the module's id, or "core"; the collector sets it
}

// AdviceNewAddress is the Advice for a name whose DNS record somebody keeps by
// hand: the page that manages the name changes no record. Where no address can
// stand beside the old one, the check of a record says something else instead.
const AdviceNewAddress = "add the new address beside the old one first, then delete the old record"

// NewAgents is the User of the name that new agents are told to dial.
const NewAgents = "new agents"

// UsedNames is what the collector of the names in use found, and what it
// could not find out.
type UsedNames struct {
	Names  []UsedName
	Silent []string // the names of enrolled hosts that have not said which address they dial
	Unread []string // the sources that could not be read, such as "the DERP module"
}

// NameUser is optional on a module: the public names it depends on, read from
// its own controller tables. It asks no host and no provider.
type NameUser interface {
	NamesInUse(ctx context.Context, db *store.DB) ([]UsedName, error)
}

// Names lists every public name in use.
type Names interface {
	InUse(ctx context.Context) UsedNames
}
