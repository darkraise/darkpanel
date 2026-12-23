package cloudflare

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/controller/cloud"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/cloudflare/ingress"
	"github.com/darkraise/darkpanel/internal/modules/cloudflare/records"
	"github.com/darkraise/darkpanel/internal/modules/headscale/known"
)

// panelNetwork is the address range of the panel network (spec 8). Only the
// panel's own exposure may route a hostname into it.
var panelNetwork = netip.MustParsePrefix("172.31.255.0/24")

// The resource nouns of the hostname effects: a tunnel's ingress rule for one
// hostname, and one DNS record of a zone.
const (
	ingressNoun   = "cloudflare.ingress:"
	dnsRecordNoun = "cloudflare.dnsrecord:"
)

// lookupTimeout bounds the name lookup of serviceAddrs, which runs under the
// cloudflare lock.
const lookupTimeout = 5 * time.Second

// serviceHost reads the host of service, without one trailing dot; host is ""
// when service is not a URL with a host. When the host is an address, in
// canonical form (unmapped from IPv4-in-IPv6) or in a legacy numeric form,
// literal is true and addr is that address.
func serviceHost(service string) (host string, addr netip.Addr, literal bool) {
	u, err := url.Parse(service)
	if err != nil || u.Host == "" {
		return "", netip.Addr{}, false
	}
	host = strings.TrimSuffix(u.Hostname(), ".")
	if a, err := netip.ParseAddr(host); err == nil {
		return host, a.Unmap(), true
	}
	if a, ok := legacyIPv4(host); ok {
		return host, a, true
	}
	return host, netip.Addr{}, false
}

// reservedLiteral reports whether the host of service is an address of the
// panel network spelled as an address. It resolves no name.
func reservedLiteral(service string) bool {
	_, addr, literal := serviceHost(service)
	return literal && panelNetwork.Contains(addr)
}

// serviceAddrs answers the addresses that service leads to: its host is one
// in canonical or legacy numeric form, or a name that the controller resolves.
// A name the resolver answers as not found, such as a container name only
// Docker's resolver knows, leads nowhere; any other lookup error is returned,
// because only a not-found answer is evidence that the name does not reach a
// reserved address. The answer stays best effort, because cloudflared resolves
// names on its own host.
func (c cf) serviceAddrs(ctx context.Context, service string) ([]netip.Addr, error) {
	host, addr, literal := serviceHost(service)
	if literal {
		return []netip.Addr{addr}, nil
	}
	if host == "" {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	addrs, err := c.lookup(ctx, host)
	var dnsErr *net.DNSError
	switch {
	case errors.As(err, &dnsErr) && dnsErr.IsNotFound:
		return nil, nil
	case err != nil:
		return nil, err
	}
	out := make([]netip.Addr, len(addrs))
	for i, a := range addrs {
		out[i] = a.Unmap()
	}
	return out, nil
}

// headscaleRefused refuses to route a hostname to a Headscale server of the
// fleet: a tunnel drops the upgrade that a device signs in with. leads says that
// the target is one, in case it does not show; it is "" otherwise.
func headscaleRefused(leads string) error {
	return core.Definite(errcode.New(errcode.CloudflareUnsupportedTarget,
		leads+"a Cloudflare tunnel removes the upgrade a device signs in with, so nothing could join; publish Headscale through Nginx Proxy Manager"))
}

// headscaleName reports whether a container's or a service's host name is that
// of a Headscale server's container, alone or with its network as Docker's
// resolver also takes it.
func headscaleName(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	return host == known.Container || host == known.Container+"."+known.Container
}

// refuseHeadscale refuses a service that leads to a Headscale server, by the
// name of its container or by addrs, the addresses that the service leads to.
func refuseHeadscale(ctx context.Context, env core.Env, service string, addrs []netip.Addr) error {
	if host, _, _ := serviceHost(service); headscaleName(host) {
		return headscaleRefused("")
	}
	servers, err := known.Servers(ctx, env.DB)
	if err != nil {
		return err
	}
	for _, s := range servers {
		if s.Address.IsValid() && slices.Contains(addrs, s.Address) {
			return headscaleRefused(fmt.Sprintf("%s says that its Headscale server listens at %s; ", s.Host, s.Address))
		}
	}
	return nil
}

// lookup resolves host to its addresses.
func (c cf) lookup(ctx context.Context, host string) ([]netip.Addr, error) {
	if c.d.lookup != nil {
		return c.d.lookup(ctx, host)
	}
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

// legacyIPv4 reads host as inet_aton does, which many resolvers still apply:
// one to four parts, each decimal, 0-prefixed octal or 0x-prefixed
// hexadecimal, the last filling the bytes the others leave.
func legacyIPv4(host string) (netip.Addr, bool) {
	parts := strings.Split(host, ".")
	if len(parts) > 4 {
		return netip.Addr{}, false
	}
	var v uint32
	for i, p := range parts {
		base, digits := 10, p
		switch {
		case len(p) > 1 && (p[1] == 'x' || p[1] == 'X') && p[0] == '0':
			base, digits = 16, p[2:]
		case len(p) > 1 && p[0] == '0':
			base, digits = 8, p[1:]
		}
		bits := 8
		if i == len(parts)-1 {
			bits = 8 * (5 - len(parts))
		}
		n, err := strconv.ParseUint(digits, base, bits)
		if err != nil {
			return netip.Addr{}, false
		}
		v = v<<bits | uint32(n) //nolint:gosec // G115: ParseUint bounds n to bits, at most 32
	}
	return netip.AddrFrom4([4]byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)}), true
}

// hostnameLockKeys lock the name against the changes of its DNS records.
func hostnameLockKeys(input json.RawMessage) ([]string, error) {
	var in struct {
		Hostname string `json:"hostname"`
	}
	if err := json.Unmarshal(input, &in); err != nil {
		return nil, err
	}
	return []string{nameLockPrefix + records.FoldName(in.Hostname)}, nil
}

// ingressResource names the ingress rule of hostname in a tunnel's
// configuration.
func ingressResource(tunnelID, hostname string) string {
	return ingressNoun + tunnelID + "/" + hostname
}

// dnsRecordResource names one DNS record of a zone.
func dnsRecordResource(zoneID, recordID string) string {
	return dnsRecordNoun + zoneID + "/" + recordID
}

// hostnameMarker is the comment of the DNS record a change creates, which
// also finds the record when the answer to its creation was lost.
func hostnameMarker(changeID string) string { return "darkpanel:" + changeID }

// hostnameTarget is the CNAME content that routes a hostname to a tunnel.
func hostnameTarget(tunnelID string) string { return tunnelID + ".cfargotunnel.com" }

// matches reports whether rec is still the record that the add of h made, the
// proxy left aside.
func (h hostnameRow) matches(rec DNSRecord) bool {
	return rec.Type == "CNAME" && records.FoldName(rec.Name) == h.Hostname && rec.Content == hostnameTarget(h.TunnelID) &&
		rec.Comment == hostnameMarker(h.ChangeID)
}

// hostnameViewOf is the client-facing form of a hostname row.
func hostnameViewOf(h hostnameRow) HostnameView {
	v := HostnameView{
		Hostname: h.Hostname, Tunnel: h.TunnelID, Service: h.Service, RecordID: h.RecordID, Phase: h.Phase, Health: h.Health,
	}
	if !h.CheckedAt.IsZero() {
		at := h.CheckedAt
		v.CheckedAt = &at
	}
	return v
}

// checkDrift reads a tunnel's configuration and refuses it with
// cloud.conflict when it no longer hashes to the stored hash; a tunnel with
// no stored hash has not drifted. The refusal is not marked Definite: a
// caller that has intended an effect decides that.
func (c cf) checkDrift(ctx context.Context, a *api, t tunnelRow) (ingress.Config, error) {
	cfg, err := a.Configuration(ctx, t.ID)
	if err != nil {
		return ingress.Config{}, err
	}
	if t.ConfigHash != "" && t.ConfigHash != ingress.Hash(cfg) {
		return ingress.Config{}, errcode.New(errcode.CloudConflict, fmt.Sprintf(
			"the configuration of tunnel %s changed outside Darkpanel; accept the current configuration with cloudflare.tunnel.adopt",
			t.Name))
	}
	return cfg, nil
}

// hostnameAbsent reports whether err says the object asked for does not
// exist at Cloudflare.
func hostnameAbsent(err error) bool {
	var coded *errcode.Error
	return (errors.As(err, &coded) && coded.Code == errcode.NotFound) || cloud.Status(err) == http.StatusNotFound
}

// hostnameConflict is the Definite refusal of an inverse that found the
// object it would undo changed, and changed nothing.
func hostnameConflict(format string, args ...any) error {
	return core.Definite(errcode.New(errcode.CloudConflict, fmt.Sprintf(format, args...)))
}

// hostnameRuleDoc is the state document of hostname's rule in cfg:
// {"rule": <the rule, or null>}.
func hostnameRuleDoc(cfg ingress.Config, hostname string) (json.RawMessage, error) {
	var doc struct {
		Rule *ingress.Rule `json:"rule"`
	}
	if r, ok := ingress.Lookup(cfg, hostname); ok {
		doc.Rule = &r
	}
	b, err := json.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("cloudflare: encode the rule of %s: %w", hostname, err)
	}
	return b, nil
}

// hostnameRecordDoc is the state document of a DNS record, null when r is
// nil.
func hostnameRecordDoc(r *DNSRecord) json.RawMessage {
	if r == nil {
		return json.RawMessage("null")
	}
	// Marshalling a struct of strings and a boolean cannot fail.
	b, _ := json.Marshal(struct {
		Name    string `json:"name"`
		Content string `json:"content"`
		Proxied bool   `json:"proxied"`
		Comment string `json:"comment"`
	}{r.Name, r.Content, r.Proxied, r.Comment})
	return b
}

// hostnameOfChange finds the hostname row a change added; ok is false when
// there is none.
func hostnameOfChange(ctx context.Context, q queryer, changeID string) (hostnameRow, bool, error) {
	rows, err := listHostnames(ctx, q)
	if err != nil {
		return hostnameRow{}, false, err
	}
	for _, r := range rows {
		if r.ChangeID == changeID {
			return r, true, nil
		}
	}
	return hostnameRow{}, false, nil
}

// hostnameHandler observes, undoes and recovers the effects of a hostname
// add: the ingress rule cloudflare.ingress:<tunnel id>/<hostname> and the
// DNS record cloudflare.dnsrecord:<zone id>/<record id>.
type hostnameHandler struct{ c cf }

// Observe reads the rule or the DNS record an effect names. A record not
// yet named is found by its marker comment.
func (h hostnameHandler) Observe(ctx context.Context, env core.Env, e core.Effect) (core.Observation, error) {
	if rest, ok := strings.CutPrefix(e.Resource, ingressNoun); ok {
		tunnelID, hostname, ok := strings.Cut(rest, "/")
		if !ok || tunnelID == "" || hostname == "" {
			return core.Observation{}, fmt.Errorf("cloudflare: %q is not an ingress rule effect", e.Resource)
		}
		a, _, err := h.c.connected(ctx, env.DB, env.Sealer, env.Clock)
		if err != nil {
			return core.Observation{}, err
		}
		cfg, err := a.Configuration(ctx, tunnelID)
		if err != nil && !hostnameAbsent(err) {
			return core.Observation{}, err
		}
		doc, err := hostnameRuleDoc(cfg, hostname)
		if err != nil {
			return core.Observation{}, err
		}
		return core.Observation{Current: core.StateDoc{State: doc}, Resource: e.Resource, Matches: 1, Exclusive: true}, nil
	}
	rest, ok := strings.CutPrefix(e.Resource, dnsRecordNoun)
	if !ok {
		return core.Observation{}, fmt.Errorf("cloudflare: %q is not a hostname effect", e.Resource)
	}
	if marker, ok := strings.CutPrefix(rest, "?"); ok {
		return h.observeCreation(ctx, env, e, marker)
	}
	zoneID, id, ok := strings.Cut(rest, "/")
	if !ok || zoneID == "" || id == "" {
		return core.Observation{}, fmt.Errorf("cloudflare: %q is not a DNS record effect", e.Resource)
	}
	a, _, err := h.c.connected(ctx, env.DB, env.Sealer, env.Clock)
	if err != nil {
		return core.Observation{}, err
	}
	rec, err := a.DNSRecord(ctx, zoneID, id)
	doc := hostnameRecordDoc(&rec)
	switch {
	case hostnameAbsent(err):
		doc = hostnameRecordDoc(nil)
	case err != nil:
		return core.Observation{}, err
	}
	return core.Observation{Current: core.StateDoc{State: doc}, Resource: e.Resource, Matches: 1, Exclusive: true}, nil
}

// observeCreation finds the records of a creation whose answer was lost:
// those of the change's hostname in its zone that carry the marker comment.
func (h hostnameHandler) observeCreation(ctx context.Context, env core.Env, e core.Effect, marker string) (core.Observation, error) {
	if e.Recovery != nil {
		marker = e.Recovery.Value
	}
	row, found, err := hostnameOfChange(ctx, env.DB.Read(), e.ChangeID)
	if err != nil {
		return core.Observation{}, err
	}
	if !found {
		return core.Observation{}, fmt.Errorf("cloudflare: change %s has no hostname row to find its DNS record by", e.ChangeID)
	}
	a, _, err := h.c.connected(ctx, env.DB, env.Sealer, env.Clock)
	if err != nil {
		return core.Observation{}, err
	}
	listed, err := a.DNSRecords(ctx, row.ZoneID, row.Hostname, marker)
	if err != nil {
		return core.Observation{}, err
	}
	var kept []DNSRecord
	for _, r := range listed {
		if r.Comment == marker {
			kept = append(kept, r)
		}
	}
	obs := core.Observation{Current: core.StateDoc{State: hostnameRecordDoc(nil)}, Matches: len(kept), Exclusive: true}
	switch len(kept) {
	case 0:
	case 1:
		obs.Current = core.StateDoc{State: hostnameRecordDoc(&kept[0])}
		obs.Resource = dnsRecordResource(row.ZoneID, kept[0].ID)
	default:
		for i := range kept {
			obs.Candidates = append(obs.Candidates, core.Candidate{
				Resource: dnsRecordResource(row.ZoneID, kept[i].ID), State: core.StateDoc{State: hostnameRecordDoc(&kept[i])},
			})
		}
	}
	return obs, nil
}

// Inverse removes the DNS record or the ingress rule one made effect added,
// and refuses, changing nothing, when the object is no longer what the add
// left.
func (h hostnameHandler) Inverse(ctx context.Context, env core.Env, e core.Effect) (core.InverseResult, error) {
	a, _, err := h.c.connected(ctx, env.DB, env.Sealer, env.Clock)
	if err != nil {
		// Nothing was sent to Cloudflare.
		return core.InverseResult{}, core.Definite(err)
	}
	if rest, ok := strings.CutPrefix(e.Resource, dnsRecordNoun); ok {
		zoneID, id, ok := strings.Cut(rest, "/")
		if !ok || zoneID == "" || id == "" || strings.HasPrefix(rest, "?") {
			return core.InverseResult{}, fmt.Errorf("cloudflare: %q is not a DNS record effect", e.Resource)
		}
		return core.InverseResult{}, h.removeRecord(ctx, env, a, e, zoneID, id)
	}
	rest, ok := strings.CutPrefix(e.Resource, ingressNoun)
	tunnelID, hostname, cut := strings.Cut(rest, "/")
	if !ok || !cut || tunnelID == "" || hostname == "" {
		return core.InverseResult{}, fmt.Errorf("cloudflare: %q is not a hostname effect", e.Resource)
	}
	return core.InverseResult{}, h.removeRule(ctx, env, a, e, tunnelID, hostname)
}

// removeRecord deletes the record the change created, once it is still the
// change's proxied CNAME to a tunnel, and moves the change's hostname row on
// to removing its rule. A record already gone counts as removed.
func (h hostnameHandler) removeRecord(ctx context.Context, env core.Env, a *api, e core.Effect, zoneID, id string) error {
	leave, err := h.c.gate.enter(ctx, env.Clock)
	if err != nil {
		return err
	}
	defer leave()
	rec, err := a.DNSRecord(ctx, zoneID, id)
	switch {
	case hostnameAbsent(err):
	case err != nil:
		// Nothing was written yet.
		return core.Definite(err)
	case rec.Type != "CNAME" || !strings.HasSuffix(rec.Content, ".cfargotunnel.com") || rec.Comment != hostnameMarker(e.ChangeID):
		return hostnameConflict("DNS record %s (%s) is no longer the CNAME change %s created; it was left in place", rec.Name, id, e.ChangeID)
	default:
		err := a.DeleteDNSRecord(ctx, zoneID, id)
		defer func() { a.noteCapability(ctx, env, capDNSWrite, Zone{ID: zoneID}, err) }()
		if err != nil && !hostnameAbsent(err) {
			if tunnelRefused(err) {
				return core.Definite(err)
			}
			return err
		}
	}
	row, found, err := hostnameOfChange(ctx, env.DB.Read(), e.ChangeID)
	if err != nil || !found {
		return err
	}
	return env.DB.Write(ctx, func(tx *sql.Tx) error {
		return setHostnamePhase(ctx, tx, row.Hostname, "removing_rule", "", "", env.Clock.Now())
	})
}

// removeRule drops hostname's rule from the tunnel's configuration, once it
// still routes where the change's row says, then stores the hash of the
// configuration read back and deletes the row. A rule already gone counts as
// removed.
func (h hostnameHandler) removeRule(ctx context.Context, env core.Env, a *api, e core.Effect, tunnelID, hostname string) error {
	tunnel, found, err := loadTunnel(ctx, env.DB.Read(), tunnelID)
	if err != nil {
		return core.Definite(err)
	}
	// loadTunnel also matches a name; only the row with this id is the
	// effect's.
	if !found || tunnel.ID != tunnelID {
		return hostnameConflict("tunnel %s is no longer managed; the rule for %s was left in place", tunnelID, hostname)
	}
	row, rowFound, err := loadHostname(ctx, env.DB.Read(), hostname)
	if err != nil {
		return core.Definite(err)
	}
	ours := rowFound && row.ChangeID == e.ChangeID
	cfg, err := h.c.checkDrift(ctx, a, tunnel)
	if hostnameAbsent(err) {
		// The tunnel is gone at Cloudflare, and its rule with it.
		if !ours {
			return nil
		}
		return env.DB.Write(ctx, func(tx *sql.Tx) error { return deleteHostname(ctx, tx, hostname) })
	}
	var drift *errcode.Error
	switch {
	case errors.As(err, &drift) && drift.Code == errcode.CloudConflict:
		// The stored hash may lag the add's own rule write: its answer was
		// lost, its read-back failed, or the add stopped before storing it.
		if cfg, err = a.Configuration(ctx, tunnel.ID); err != nil {
			return core.Definite(err)
		}
		rule, present := ingress.Lookup(cfg, hostname)
		without, _ := ingress.Remove(cfg, hostname)
		if !present || !ours || rule.Service != row.Service || rule.NoTLSVerify != row.NoTLSVerify ||
			ingress.Hash(without) != tunnel.ConfigHash {
			return core.Definite(drift)
		}
	case err != nil:
		// Nothing was written yet.
		return core.Definite(err)
	}
	readBack := cfg
	if rule, present := ingress.Lookup(cfg, hostname); present {
		if !ours || rule.Service != row.Service || rule.NoTLSVerify != row.NoTLSVerify {
			return hostnameConflict("the rule for %s in tunnel %s is no longer the one change %s added; it was left in place",
				hostname, tunnel.Name, e.ChangeID)
		}
		out, _ := ingress.Remove(cfg, hostname)
		if err := writeConfiguration(ctx, env, a, tunnel, out); err != nil {
			return err
		}
		if readBack, err = h.c.readBack(ctx, a, tunnel, out); err != nil {
			return err
		}
	}
	return env.DB.Write(ctx, func(tx *sql.Tx) error {
		if err := setTunnelHash(ctx, tx, tunnel.ID, ingress.Hash(readBack)); err != nil {
			return err
		}
		if !ours {
			return nil
		}
		return deleteHostname(ctx, tx, hostname)
	})
}

// writeConfiguration writes cfg as the tunnel's configuration. Only a
// Definite error guarantees that nothing was written.
func writeConfiguration(ctx context.Context, env core.Env, a *api, t tunnelRow, cfg ingress.Config) error {
	err := a.PutConfiguration(ctx, t.ID, cfg)
	a.noteCapability(ctx, env, capTunnelsWrite, Zone{}, err)
	if err != nil {
		return fmt.Errorf("cloudflare: write the configuration of tunnel %s: %w", t.Name, err)
	}
	return nil
}

// readBack reads the tunnel's configuration after a write of sent and
// requires it to hash as sent does. Its errors are never Definite: the
// write before it may have committed.
func (c cf) readBack(ctx context.Context, a *api, t tunnelRow, sent ingress.Config) (ingress.Config, error) {
	readBack, err := a.Configuration(ctx, t.ID)
	if err != nil {
		return ingress.Config{}, fmt.Errorf("cloudflare: read back the configuration of tunnel %s: %w", t.Name, err)
	}
	if ingress.Hash(readBack) != ingress.Hash(sent) {
		return ingress.Config{}, fmt.Errorf("cloudflare: tunnel %s answered a configuration other than the one written", t.Name)
	}
	return readBack, nil
}

// Recover settles an add change after a crash or a live failure, from its
// hostname row and its effects alone: it completes a change whose rule and
// record were both made, rolls back a rule whose record was not made, and
// fails a change whose rule was never written. Every branch is safe to run
// twice.
func (h hostnameHandler) Recover(ctx context.Context, env core.Env) (core.RecoveryOutcome, error) {
	row, found, err := hostnameOfChange(ctx, env.DB.Read(), env.ChangeID)
	if err != nil {
		return core.RecoveryOutcome{}, err
	}
	effs, err := env.Effects.List(ctx)
	if err != nil {
		return core.RecoveryOutcome{}, err
	}
	var rule, record *core.Effect
	for i := range effs {
		e := &effs[i]
		switch {
		case strings.HasPrefix(e.Resource, ingressNoun) && rule == nil:
			rule = e
		case strings.HasPrefix(e.Resource, dnsRecordNoun) && record == nil:
			record = e
		default:
			continue
		}
		if e.State != core.EffectMade && e.State != core.EffectSkipped {
			return core.RecoveryOutcome{State: core.RecoveryNeedsRepair,
				Reason: fmt.Sprintf("effect %d on %s is %s", e.Seq, e.Resource, e.State)}, nil
		}
	}
	switch {
	case !found || rule == nil || rule.State == core.EffectSkipped:
		if found {
			if err := env.DB.Write(ctx, func(tx *sql.Tx) error { return deleteHostname(ctx, tx, row.Hostname) }); err != nil {
				return core.RecoveryOutcome{}, err
			}
		}
		return core.RecoveryOutcome{State: core.RecoveryFailed, Reason: "the ingress rule was not written"}, nil
	case record != nil && record.State == core.EffectMade:
		// Also for a row already active: the journal, not the row, names the
		// record the change created.
		rest, _ := strings.CutPrefix(record.Resource, dnsRecordNoun)
		_, recordID, ok := strings.Cut(rest, "/")
		if !ok || recordID == "" {
			return core.RecoveryOutcome{}, fmt.Errorf("cloudflare: effect %d names no DNS record: %s", record.Seq, record.Resource)
		}
		now := env.Clock.Now()
		err := env.DB.Write(ctx, func(tx *sql.Tx) error {
			if err := setHostnamePhase(ctx, tx, row.Hostname, "active", "", recordID, now); err != nil {
				return err
			}
			return setHostnameHealth(ctx, tx, row.Hostname, "ok", now)
		})
		if err != nil {
			return core.RecoveryOutcome{}, err
		}
		row.Phase, row.RecordID, row.Health, row.CheckedAt, row.UpdatedAt = "active", recordID, "ok", now, now
		return hostnameCompleted(row)
	case row.Phase == "active":
		return hostnameCompleted(row)
	default:
		if _, err := h.Inverse(ctx, env, *rule); err != nil {
			return core.RecoveryOutcome{}, err
		}
		return core.RecoveryOutcome{State: core.RecoveryRolledBack}, nil
	}
}

// hostnameCompleted is the outcome of a recovery that finds the hostname
// active, with its view as the action's output.
func hostnameCompleted(row hostnameRow) (core.RecoveryOutcome, error) {
	out, err := json.Marshal(hostnameViewOf(row))
	if err != nil {
		return core.RecoveryOutcome{}, fmt.Errorf("cloudflare: encode hostname %s: %w", row.Hostname, err)
	}
	return core.RecoveryOutcome{State: core.RecoveryCompleted, Output: out}, nil
}
