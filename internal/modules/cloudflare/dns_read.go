package cloudflare

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/cloudflare/records"
)

// recordNoun is the resource noun of the effects of record changes. The
// records of tunnel host names have dnsRecordNoun.
const recordNoun = "cloudflare.record:"

// readTime bounds a read of the domains at Cloudflare.
const readTime = 20 * time.Second

// recentChangesMax is how many changes a domain names.
const recentChangesMax = 10

// domainRead is the handler of a read of the domains at Cloudflare. Nothing of
// it is kept: every read asks Cloudflare.
type domainRead[In, Out any] struct {
	c    cf
	read func(ctx context.Context, env core.Env, a *api, in In) (Out, error)
}

func (h domainRead[In, Out]) Read(ctx context.Context, env core.Env, in In) (Out, error) {
	ctx, cancel := within(ctx, env.Clock, readTime)
	defer cancel()
	a, err := h.c.reader(ctx, env)
	if err != nil {
		var none Out
		return none, err
	}
	return h.read(ctx, env, a, in)
}

// defineDomainRead declares a read of the domains. They belong to no host, so
// only callers with access to the whole fleet read them.
func defineDomainRead[In, Out any](c cf, name, summary string, read func(context.Context, core.Env, *api, In) (Out, error)) core.ActionDef {
	return core.DefineRead[In, Out](core.ActionSpec{
		Name: ID + "." + name, Summary: summary, Version: 1, Side: core.SideController, HostData: core.HostDataFleet,
	}, domainRead[In, Out]{c, read})
}

func (c cf) zoneList() core.ActionDef {
	return defineDomainRead(c, "zone.list", "List the domains of the connected Cloudflare account.", c.listZones)
}

func (c cf) zoneGet() core.ActionDef {
	return defineDomainRead(c, "zone.get", "Show a domain of the connected Cloudflare account and the last changes of its records.", c.getZone)
}

func (c cf) recordList() core.ActionDef {
	return defineDomainRead(c, "record.list", "List the DNS records of a domain.", c.listRecords)
}

func (c cf) zoneExport() core.ActionDef {
	return defineDomainRead(c, "zone.export", "Export the DNS records of a domain as a BIND zone file.", c.exportZone)
}

func (c cf) listZones(ctx context.Context, env core.Env, a *api, _ ZoneListInput) (ZoneList, error) {
	zones, err := a.Zones(ctx)
	if err != nil {
		return ZoneList{}, dnsError(err, asked{zone: "the connected account", permission: needsZoneRead})
	}
	out := ZoneList{Zones: make([]ZoneView, len(zones)), ReadAt: env.Clock.Now().UTC()}
	for i, z := range zones {
		out.Zones[i] = zoneView(z.ID, z.bare())
	}
	slices.SortFunc(out.Zones, func(x, y ZoneView) int { return strings.Compare(x.Name, y.Name) })
	return out, nil
}

// getZone answers what it could read of the domain: neither the usage nor the
// state of DNSSEC is worth failing for, so they come last.
func (c cf) getZone(ctx context.Context, env core.Env, a *api, in ZoneInput) (ZoneDetails, error) {
	z, err := a.Zone(ctx, in.Zone)
	if err != nil {
		return ZoneDetails{}, err
	}
	out := ZoneDetails{Zone: zoneView(z.ID, z.bare()), NameServers: append([]string{}, z.NameServers...), DNSSEC: "unknown"}
	if out.Changes, err = recentChanges(ctx, env.DB.Read(), z.ID); err != nil {
		return ZoneDetails{}, err
	}
	if used, quota, err := a.Usage(ctx, z); err == nil {
		out.Records, out.Quota = &used, quota
	}
	if state, err := a.DNSSEC(ctx, z); err == nil {
		out.DNSSEC = state
	}
	out.ReadAt = env.Clock.Now().UTC()
	return out, nil
}

// listRecords answers the records that match. What locks or hides one can be
// any other of the domain, so all of them are read whatever is asked for.
func (c cf) listRecords(ctx context.Context, env core.Env, a *api, in RecordListInput) (RecordList, error) {
	d, err := readDomain(ctx, env, a, in.Zone, false)
	if err != nil {
		return RecordList{}, err
	}
	name, kind := records.FoldName(in.Name), strings.ToUpper(in.Type)
	views := d.views(func(r records.Record) bool { return (name == "" || r.Name == name) && (kind == "" || r.Type == kind) })
	return RecordList{Zone: d.view(), Records: views, Total: d.Total, Truncated: d.Total > len(d.Records), ReadAt: env.Clock.Now().UTC()}, nil
}

func (c cf) exportZone(ctx context.Context, env core.Env, a *api, in ZoneInput) (ZoneExport, error) {
	z, err := a.Zone(ctx, in.Zone)
	if err != nil {
		return ZoneExport{}, err
	}
	text, err := a.Export(ctx, z)
	return ZoneExport{Zone: zoneView(z.ID, z.bare()), Text: text, ReadAt: env.Clock.Now().UTC()}, err
}

// bare is z without its records.
func (z Zone) bare() records.Zone {
	return records.Zone{Name: z.Name, Status: z.Status, Type: z.Type, Paused: z.Paused}
}

func zoneView(id string, z records.Zone) ZoneView {
	reason, _ := z.Closed()
	return ZoneView{ID: id, Name: z.Name, Status: z.Status, Type: z.Type, Paused: z.Paused, Editable: reason == "", Reason: reason}
}

// domain is a zone with its records and all that decides what may be done to
// them.
type domain struct {
	records.Zone
	id     string
	origin map[string]string // the change that made a record, by the record's id
}

// readDomain reads the domain with the id or the name zone. quota is for a new
// record: it asks how many the domain may hold.
func readDomain(ctx context.Context, env core.Env, a *api, zone string, quota bool) (domain, error) {
	z, err := a.Zone(ctx, zone)
	if err != nil {
		return domain{}, err
	}
	d := domain{Zone: z.bare(), id: z.ID}
	if d.Records, d.Total, err = a.Records(ctx, z); err != nil {
		return domain{}, err
	}
	if quota {
		if d.Used, d.Quota, err = a.Usage(ctx, z); err != nil {
			return domain{}, err
		}
	}
	d.InUse = env.Names.InUse(ctx)
	if err := ctx.Err(); err != nil {
		// The sources of the names in use then count as unread, but nothing is
		// wrong with them.
		return domain{}, errcode.Wrap(errcode.CloudUnavailable, err, "the checks of "+z.Name+" took too long")
	}
	hostnames, err := listHostnames(ctx, env.DB.Read())
	if err != nil {
		return domain{}, err
	}
	for _, h := range hostnames {
		d.TunnelNames = append(d.TunnelNames, records.TunnelName{Name: h.Hostname, RecordID: h.RecordID})
	}
	tunnels, err := listTunnels(ctx, env.DB.Read())
	if err != nil {
		return domain{}, err
	}
	for _, t := range tunnels {
		d.Tunnels = append(d.Tunnels, t.ID)
	}
	d.origin, err = recordOrigins(ctx, env.DB.Read(), z.ID)
	return d, err
}

func (d domain) view() ZoneView { return zoneView(d.id, d.Zone) }

// views are the records of d that want picks, as clients get them.
func (d domain) views(want func(records.Record) bool) []RecordView {
	answers, locks := records.NewResolver(d.Zone), records.Locks(d.Zone)
	out := []RecordView{}
	for _, r := range d.Records {
		if !want(r) {
			continue
		}
		v := RecordView{
			ID: r.ID, Type: r.Type, Name: r.Name, Content: r.Content, Priority: r.Priority, TTL: r.TTL,
			Proxied: r.Proxied, ThroughProxy: answers.Answer(r.Name).ThroughProxy, Proxiable: r.Proxiable,
			ChangeID: d.origin[r.ID], HiddenBy: answers.HiddenBy(r), CreatedOn: r.CreatedOn, ModifiedOn: r.ModifiedOn,
		}
		v.Comment, _ = d.comment(r)
		if s := r.SRV; s != nil {
			v.Content, v.Weight, v.Port, v.Target = r.Value(), &s.Weight, &s.Port, s.Target
		}
		if c := r.CAA; c != nil {
			v.Content, v.Flags, v.Tag, v.Value = r.Value(), &c.Flags, c.Tag, c.Value
		}
		if l, ok := locks[r.ID]; ok {
			v.Lock = &RecordLock{Scope: l.Scope, Reason: l.Reason, Page: l.Page, PageTitle: l.PageTitle}
		}
		out = append(out, v)
	}
	return out
}

// comment is the comment of r without the marker of the change that made it,
// and that marker, "" when the comment has none. Any other comment that looks
// like a marker is only a text: another controller can have made it.
func (d domain) comment(r records.Record) (text, marker string) {
	if made, ok := d.origin[r.ID]; ok {
		if text, ok := strings.CutSuffix(r.Comment, hostnameMarker(made)); ok {
			return strings.TrimSuffix(text, " "), hostnameMarker(made)
		}
	}
	return r.Comment, ""
}

// recordResource names a record of a zone.
func recordResource(zoneID, id string) string { return recordNoun + zoneID + "/" + id }

// recordOrigins finds the change that made each record of a zone, by record
// id, for the tunnel host names too. A deletion that was undone left the record
// under a new id.
func recordOrigins(ctx context.Context, q queryer, zoneID string) (map[string]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT change_id, kind, resource, undo_resource FROM core_effects
		WHERE kind IN ('create', 'delete') AND (substr(resource, 1, length(?1)) = ?1 OR substr(resource, 1, length(?2)) = ?2)
		ORDER BY change_id, seq`, recordResource(zoneID, ""), dnsRecordResource(zoneID, ""))
	if err != nil {
		return nil, fmt.Errorf("cloudflare: list who made records: %w", err)
	}
	defer func() { _ = rows.Close() }()
	id := func(resource string) string { return resource[strings.LastIndexByte(resource, '/')+1:] }
	origin := map[string]string{}
	for rows.Next() {
		var change, kind, resource, undo string
		if err := rows.Scan(&change, &kind, &resource, &undo); err != nil {
			return nil, fmt.Errorf("cloudflare: list who made records: %w", err)
		}
		if kind == string(core.EffectCreate) {
			origin[id(resource)] = change
		} else if made, ok := origin[id(resource)]; ok && undo != "" {
			origin[id(undo)] = made
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("cloudflare: list who made records: %w", err)
	}
	return origin, nil
}

// recentChanges lists the newest changes of a zone's records that got as far
// as a write, those of tunnel host names included. Such a creation without an
// answer does not name its zone; the host name does.
func recentChanges(ctx context.Context, q queryer, zoneID string) ([]RecordChange, error) {
	// A repaired removal has several effects. SQLite answers the last one, that
	// of the max.
	rows, err := q.QueryContext(ctx, `SELECT c.id, c.state, c.created_at, e.kind, e.before_json, coalesce(e.post_json, e.after_json), max(e.seq)
		FROM core_effects e JOIN core_changes c ON c.id = e.change_id
		WHERE substr(e.resource, 1, length(?1)) = ?1 OR substr(e.resource, 1, length(?2)) = ?2 OR substr(e.resource, 1, length(?3)) = ?3
			OR substr(e.resource, 1, length(?4)) = ?4 AND c.id IN (SELECT change_id FROM cloudflare_hostnames WHERE zone_id = ?5)
		GROUP BY c.id ORDER BY c.id DESC LIMIT ?6`,
		recordResource(zoneID, ""), recordResource("?"+zoneID, ""), dnsRecordResource(zoneID, ""), dnsRecordNoun+"?", zoneID, recentChangesMax)
	if err != nil {
		return nil, fmt.Errorf("cloudflare: list record changes: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []RecordChange{}
	for rows.Next() {
		var c RecordChange
		var at, before string
		var after sql.NullString
		var seq int
		if err := rows.Scan(&c.ChangeID, &c.State, &at, &c.Kind, &before, &after, &seq); err != nil {
			return nil, fmt.Errorf("cloudflare: list record changes: %w", err)
		}
		if c.At, err = storeParseTime(at); err != nil {
			return nil, err
		}
		// Where there is no record, before a creation or after a deletion, the
		// state is null, which leaves what the other one says.
		var doc struct{ State struct{ Type, Name string } }
		for _, raw := range []string{before, cmp.Or(after.String, "null")} {
			if err := json.Unmarshal([]byte(raw), &doc); err != nil {
				return nil, fmt.Errorf("cloudflare: read what change %s did: %w", c.ChangeID, err)
			}
		}
		if c.Kind == string(core.EffectModify) {
			c.Kind = "update"
		}
		// The states of tunnel host names say no kind: they are all CNAME records.
		c.Type, c.Name = cmp.Or(doc.State.Type, "CNAME"), doc.State.Name
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("cloudflare: list record changes: %w", err)
	}
	return out, nil
}
