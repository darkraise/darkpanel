package records

import (
	"fmt"

	"github.com/darkraise/darkpanel/internal/core"
)

// MaxRecords is how many records a zone may hold to be changed here. Checks
// that see only some of them could allow what they should refuse.
const MaxRecords = 5000

// Zone is a zone with its records, and what in Darkpanel depends on them.
type Zone struct {
	Name, Status, Type string // as Cloudflare answers them
	Paused             bool   // Cloudflare answers for the zone, but proxies nothing
	Records            []Record
	Total              int  // how many records it holds, which can be more than Records has
	Used               int  // how many of them count towards Quota
	Quota              *int // nil when it is not known
	InUse              core.UsedNames
	TunnelNames        []TunnelName
	Tunnels            []string // the ids of the tunnels Darkpanel manages
}

// TunnelName is a host name that Darkpanel routes through a tunnel.
type TunnelName struct {
	Name     string
	RecordID string // "" while its record is being made
}

// Change is a change of one record. A creation has no Before, a deletion no
// After. After is otherwise Before with other fields; what only Cloudflare can
// say, such as Proxiable, counts in Before alone.
type Change struct {
	Name          string // the name that Before has according to whoever asks for the change
	Before, After *Record
	// Undo says that After is put back as it stood before another change. Beside
	// are then the ids of the records that shared its name there: kinds that
	// exclude each other and stood together may do so again.
	Undo   bool
	Beside []string
}

// Reverse is the change that takes c back once it is made in z.
func (z Zone) Reverse(c Change) Change {
	r := Change{Before: c.After, After: c.Before, Undo: true}
	if r.Before != nil {
		r.Name = r.Before.Name
	}
	if r.After == nil {
		return r
	}
	for _, other := range z.Records {
		if other.Name == r.After.Name && other.ID != r.After.ID {
			r.Beside = append(r.Beside, other.ID)
		}
	}
	return r
}

// With is z once c is made.
func (z Zone) With(c Change) Zone {
	list, after := make([]Record, 0, len(z.Records)+1), c.After
	for _, r := range z.Records {
		switch {
		case c.Before == nil || r.ID != c.Before.ID:
			list = append(list, r)
		case after != nil:
			list, after = append(list, *after), nil
		}
	}
	if after != nil {
		list = append(list, *after)
	}
	more := len(list) - len(z.Records)
	z.Records, z.Total, z.Used = list, z.Total+more, z.Used+more
	return z
}

// Closed says in a word and in a sentence why no record of z can be changed
// here: "status", the type of a zone that is not full, "large", or "names" when
// it is not known which names are in use. Both are "" when they can.
func (z Zone) Closed() (reason, text string) {
	switch {
	case z.Status != "active":
		return "status", fmt.Sprintf("%s is not active at Cloudflare (%s); its records are shown only", z.Name, z.Status)
	case z.Type == "partial":
		return z.Type, "another provider answers for " + z.Name + "; change its records there"
	case z.Type == "secondary":
		return z.Type, z.Name + " is copied from another server; change its records there"
	case z.Type != "full":
		return z.Type, fmt.Sprintf("%s is a domain of the type %s; its records are shown only", z.Name, z.Type)
	case z.Total > MaxRecords:
		return "large", fmt.Sprintf("%s holds %d records; a domain with more than %d is shown only", z.Name, z.Total, MaxRecords)
	case len(z.InUse.Unread) > 0:
		return "names", z.unread()
	}
	return "", ""
}

func (z Zone) unread() string {
	return fmt.Sprintf("Darkpanel cannot read which names %s %s, so it changes no record; the controller's log says why",
		some(z.InUse.Unread), plural(z.InUse.Unread, "uses", "use"))
}
