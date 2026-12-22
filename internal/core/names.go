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
	Idle      bool   // nobody reaches it now: no host that dials it is connected; only the collector sets it
	Page      string // the web path where it is managed, such as "/derp"; "" when no page manages it
	PageTitle string // "DERP"
	Advice    string // without a page: what helps, as the end of a refusal
	Source    string // the module's id, or "core"; the collector sets it
}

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
