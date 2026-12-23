package controller

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
)

// maxRetired is how many of its former keys are kept of a host.
const maxRetired = 16

type hostAdd struct{}

// begin is the network with the host that in adds, as far as that needs no
// answer of it.
func (hostAdd) begin(in mesh.HostAddInput) func(context.Context, querier) (*addition, error) {
	return func(ctx context.Context, q querier) (*addition, error) {
		f, err := read(ctx, q, everything)
		if err != nil {
			return nil, err
		}
		n := f.network(in.Network)
		if n == nil {
			return nil, errcode.New(errcode.NotFound, "there is no network "+in.Network)
		}
		a := &addition{network: n, fleet: f, mtuBefore: n.mtu}
		var no refusals
		a.join(&no, "/hostId", "/endpoint", in.HostID, in.Endpoint)
		if err := no.err(); err != nil {
			return nil, err
		}
		return a, a.protect(ctx, in.Guarded)
	}
}

func (h hostAdd) Plan(ctx context.Context, env core.Env, in mesh.HostAddInput) (core.PlanOutcome, error) {
	a, err := planAddition(ctx, env, h.begin(in))
	if err != nil {
		return core.PlanOutcome{}, err
	}
	lines := a.lines()
	if a.mtu != a.mtuBefore {
		lines = append(lines, line("-", "MTU %d", a.mtuBefore), line("+", "MTU %d, for %s", a.mtu, a.narrow))
	}
	return outcome(a.hash(), lines), nil
}

func (h hostAdd) Apply(ctx context.Context, env core.Env, in mesh.HostAddInput) (mesh.Member, error) {
	err := applyAddition(ctx, env, h.begin(in), func(ctx context.Context, tx *sql.Tx, a *addition) error {
		for _, r := range a.fleet.removals {
			if r.id == in.HostID && r.network == a.id {
				a.joiners[0].retired = r.keys
			}
		}
		if err := exec(ctx, tx, "change the network", `UPDATE wireguard_networks SET mtu = ?, last_host = ?, updated_at = ? WHERE id = ?`,
			a.mtu, a.lastHost.String(), a.now.Unix(), a.id); err != nil {
			return err
		}
		return exec(ctx, tx, "forget a removal", `DELETE FROM wireguard_removals WHERE host_id = ? AND network_id = ?`, in.HostID, a.id)
	})
	if err != nil {
		return mesh.Member{}, err
	}
	return shownMember(ctx, env, in.Network, in.HostID)
}

func (hostAdd) Verify(ctx context.Context, env core.Env, in mesh.HostAddInput, _ mesh.Member) error {
	_, _, err := findMember(ctx, env.DB.Read(), in.Network, in.HostID)
	return err
}

// findMember reads the network with that name and its host with that id.
func findMember(ctx context.Context, q querier, name, hostID string) (*network, *member, error) {
	f, n, err := find(ctx, q, name)
	if err != nil {
		return nil, nil, err
	}
	m, err := n.findMember(f, hostID)
	return n, m, err
}

// shownMember is a host as wireguard.network.get has it.
func shownMember(ctx context.Context, env core.Env, name, hostID string) (mesh.Member, error) {
	n, m, err := findMember(ctx, env.DB.Read(), name, hostID)
	if err != nil {
		return mesh.Member{}, err
	}
	return n.show(m, env.Clock.Now()), nil
}

type hostUpdate struct{ undoEndpoint }

// moves refuses to have m reached at another address when agents need the one
// it has to reach the controller, which runs on m.
func (n *network) moves(m *member, to netip.AddrPort) error {
	if !m.local || to == m.endpoint {
		return nil
	}
	var stranded []string
	for _, o := range n.members {
		if o.id != m.id && o.throughHere() && (!to.IsValid() || o.observed.peer(m.publicKey).Endpoint != to) {
			stranded = append(stranded, o.name)
		}
	}
	return n.cutOff(stranded)
}

// begin finds the host and the address that in gives it.
func (hostUpdate) begin(ctx context.Context, q querier, in mesh.HostUpdateInput) (*network, *member, netip.AddrPort, error) {
	none := netip.AddrPort{}
	n, m, err := findMember(ctx, q, in.Network, in.HostID)
	if err != nil {
		return nil, nil, none, err
	}
	all, err := read(ctx, q, everything)
	if err != nil {
		return nil, nil, none, err
	}
	var no refusals
	to, wrong := mesh.ParseEndpoint(in.Endpoint, all.ranges())
	if to.IsValid() && to.Port() == 0 {
		to = netip.AddrPortFrom(to.Addr(), m.port)
	}
	if other := n.holder(to, m.id); other != "" {
		wrong = other + " has this address and port."
	}
	if wrong != "" {
		no.add("/endpoint", errcode.InvalidInput, "%s", wrong)
		return nil, nil, none, no.err()
	}
	return n, m, to, n.moves(m, to)
}

func (h hostUpdate) Plan(ctx context.Context, env core.Env, in mesh.HostUpdateInput) (core.PlanOutcome, error) {
	n, m, to, err := h.begin(ctx, env.DB.Read(), in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	hash := moveHash(n, m, to)
	if to == m.endpoint {
		return outcome(hash, nil), nil
	}
	lines := []core.DiffLine{line("-", "%s in %s: %s", m.name, n.name, where(m.endpoint)), line("+", "%s in %s: %s", m.name, n.name, where(to))}
	switch had := m.endpoint.IsValid(); {
	case had && !to.IsValid():
		lines = append(lines, n.ruleLines("-", mesh.KindPort, []*member{m})...)
	case !had && to.IsValid():
		lines = append(lines, n.ruleLines("+", mesh.KindPort, []*member{m})...)
	}
	if devices, _ := n.devicesOf(m.id); len(devices) > 0 {
		verb := "need"
		if len(devices) == 1 {
			verb = "needs"
		}
		text := fmt.Sprintf("%s %s the new address of %s afterwards", mesh.List(devices), verb, m.name)
		if !to.IsValid() {
			text = fmt.Sprintf("%s can reach %s no more afterwards", mesh.List(devices), m.name)
		}
		lines = append(lines, line(" ", "%s", text))
	}
	m.endpoint = to
	return outcome(hash, append(lines, passedOn(m)...)), nil
}

func moveHash(n *network, m *member, to netip.AddrPort) string {
	return fingerprint(n.id, m.id, m.place(), addressText(to))
}

func (h hostUpdate) Apply(ctx context.Context, env core.Env, in mesh.HostUpdateInput) (mesh.Member, error) {
	n, m, to, err := h.begin(ctx, env.DB.Read(), in)
	if err != nil {
		return mesh.Member{}, err
	}
	if to != m.endpoint {
		is := place{addressText(to), env.Clock.Now().Unix()}
		err = record(ctx, env, hostKey+n.id+"/"+m.id, state(m.place()), state(is), func(tx *sql.Tx) error {
			n, m, to, err := h.begin(ctx, tx, in)
			if err == nil {
				err = unchanged(ctx, tx, env, moveHash(n, m, to))
			}
			if err != nil {
				return core.Definite(err)
			}
			return is.write(ctx, tx, n.id, m.id)
		})
	}
	if err != nil {
		return mesh.Member{}, err
	}
	return shownMember(ctx, env, in.Network, in.HostID)
}

func (h hostUpdate) Verify(ctx context.Context, env core.Env, in mesh.HostUpdateInput, _ mesh.Member) error {
	_, m, to, err := h.begin(ctx, env.DB.Read(), in)
	if err == nil && to != m.endpoint {
		err = fmt.Errorf("wireguard: the others do not reach %s at the address of the change", m.name)
	}
	return err
}

type hostRemove struct{}

func (hostRemove) begin(ctx context.Context, q querier, in mesh.HostRemoveInput) (*network, *member, error) {
	n, m, err := findMember(ctx, q, in.Network, in.HostID)
	if err != nil {
		return nil, nil, err
	}
	var stranded []string
	if m.throughHere() {
		stranded = append(stranded, m.name)
	}
	if m.local {
		stranded = append(stranded, n.dependents(m.id)...)
	}
	return n, m, n.cutOff(stranded)
}

func (h hostRemove) Plan(ctx context.Context, env core.Env, in mesh.HostRemoveInput) (core.PlanOutcome, error) {
	n, m, err := h.begin(ctx, env.DB.Read(), in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	devices, last := n.devicesOf(m.id)
	lines := []core.DiffLine{line("-", "%s in %s: %s, %s and the network's firewall rules", m.name, n.name, m.address, mesh.Interface(n.name))}
	for _, d := range last {
		lines = append(lines, line("-", "device %s: it has no other host", d))
	}
	if rest := slices.DeleteFunc(devices, func(d string) bool { return slices.Contains(last, d) }); len(rest) > 0 {
		lines = append(lines, line(" ", "%s can reach %s no more", mesh.List(rest), m.name))
	}
	if why := m.keeps(keepsInterface); why != "" {
		lines = append(lines, line(" ", "%s; the others stop talking to it now", why))
	}
	return outcome(fingerprint(n.id, m.id, last), lines, panelGuard(ctx, in.Guarded, n, func(client netip.Addr) bool {
		return m.local || client == m.address
	})), nil
}

func (h hostRemove) Apply(ctx context.Context, env core.Env, in mesh.HostRemoveInput) (mesh.Member, error) {
	gone, err := shownMember(ctx, env, in.Network, in.HostID)
	if err != nil {
		return mesh.Member{}, err
	}
	defer wake()
	return gone, env.DB.Write(ctx, func(tx *sql.Tx) error {
		n, m, err := h.begin(ctx, tx, in)
		if err != nil {
			return err
		}
		_, last := n.devicesOf(m.id)
		if err := unchanged(ctx, tx, env, fingerprint(n.id, m.id, last)); err != nil {
			return err
		}
		if err := insertRemoval(ctx, tx, m.id, n.id, n.name, m.keys(), env.Clock.Now()); err != nil {
			return err
		}
		return exec(ctx, tx, "remove the host", `DELETE FROM wireguard_members WHERE network_id = ? AND host_id = ?`, n.id, m.id)
	})
}

func (hostRemove) Verify(ctx context.Context, env core.Env, in mesh.HostRemoveInput, _ mesh.Member) error {
	_, n, err := find(ctx, env.DB.Read(), in.Network)
	switch {
	case err != nil && errcode.From(err).Code == errcode.NotFound:
		return nil
	case err == nil && n.member(in.HostID) != nil:
		return fmt.Errorf("wireguard: the host is still in the network %s", in.Network)
	}
	return err
}

type hostSync struct{}

// again is what wireguard.host.sync does for a host.
type again struct {
	wait  bool     // ends the wait after a refusal
	rules []string // puts back the kinds of rules that a person deleted
	key   string   // takes over this key, which the host uses unasked
}

func (hostSync) begin(ctx context.Context, q querier, in mesh.HostSyncInput) (*network, *member, again, error) {
	n, m, err := findMember(ctx, q, in.Network, in.HostID)
	if err != nil {
		return nil, nil, again{}, err
	}
	h := n.view(m)
	do := again{wait: h.Behind && !later(later(m.pushError.RetryAt, m.rulesError.RetryAt), m.keyError.RetryAt).IsZero()}
	for _, kind := range mesh.Kinds {
		if h.RuleState(kind) == mesh.RuleDeleted {
			do.rules = append(do.rules, kind)
		}
	}
	if m.usableKey() && h.Key != "" && h.Key != m.publicKey && n.hadKey(h.Key) == "" {
		do.key = h.Key
	}
	return n, m, do, nil
}

func (a again) hash(m *member) string {
	return fingerprint(m.id, a.wait, a.rules, a.key)
}

func (h hostSync) Plan(ctx context.Context, env core.Env, in mesh.HostSyncInput) (core.PlanOutcome, error) {
	n, m, do, err := h.begin(ctx, env.DB.Read(), in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	var lines []core.DiffLine
	if do.wait {
		lines = append(lines, line("+", "%s is told its part of %s again now, not only at the next try", m.name, n.name))
	}
	for _, kind := range do.rules {
		lines = append(lines, n.ruleLines("+", kind, []*member{m})...)
	}
	if do.key != "" {
		lines = append(lines, line("-", "public key of %s: %s", m.name, m.publicKey), line("+", "public key of %s: %s, which it uses", m.name, do.key))
		if devices, _ := n.devicesOf(m.id); len(devices) > 0 {
			lines = append(lines, line(" ", "the configurations of %s need it too", mesh.List(devices)))
		}
	}
	return outcome(do.hash(m), lines), nil
}

func (h hostSync) Apply(ctx context.Context, env core.Env, in mesh.HostSyncInput) (mesh.Member, error) {
	defer wake()
	err := env.DB.Write(ctx, func(tx *sql.Tx) error {
		n, m, do, err := h.begin(ctx, tx, in)
		if err != nil {
			return err
		}
		if err := unchanged(ctx, tx, env, do.hash(m)); err != nil {
			return err
		}
		if len(do.rules) > 0 {
			m.rulesPlaced = nil
		}
		if do.key != "" {
			m.takeKey(do.key, env.Clock.Now())
		}
		m.forgive()
		return m.write(ctx, tx, n.id)
	})
	if err != nil {
		return mesh.Member{}, err
	}
	return shownMember(ctx, env, in.Network, in.HostID)
}

// Verify has nothing to look at but the host: the service may have told it
// already, and it may have refused again.
func (hostSync) Verify(ctx context.Context, env core.Env, in mesh.HostSyncInput, _ mesh.Member) error {
	_, _, err := findMember(ctx, env.DB.Read(), in.Network, in.HostID)
	return err
}

// takeKey makes key the one that the others know m by. The former one is never
// taken again, nor is one that m had to replace.
func (m *member) takeKey(key string, now time.Time) {
	m.retired = withKeys(m.retired, m.publicKey, m.renewFrom)
	m.publicKey, m.keySince, m.renewFrom = key, now, ""
}

// keys are all that m has had, with the one that it uses.
func (m *member) keys() []string {
	return withKeys(m.retired, m.publicKey, m.renewFrom, m.observed.status().PublicKey)
}

// withKeys is known with the other keys, each once, and the oldest left out
// when they are too many.
func withKeys(known []string, others ...string) []string {
	out := slices.Clone(known)
	for _, key := range others {
		if key != "" && !slices.Contains(out, key) {
			out = append(out, key)
		}
	}
	return out[max(0, len(out)-maxRetired):]
}

// write stores what is known of m but not chosen by a person.
func (m *member) write(ctx context.Context, tx *sql.Tx, networkID string) error {
	observed, err := json.Marshal(m.observed)
	if err != nil {
		return fmt.Errorf("wireguard: store what %s said: %w", m.name, err)
	}
	return exec(ctx, tx, "store the state of "+m.name, `UPDATE wireguard_members SET public_key = nullif(?, ''), key_since = ?, renew_from = nullif(?, ''), retired = ?,
		confirmed = ?, tried = ?, rules_placed = ?, push_error = ?, rules_error = ?, key_error = ?, cut_error = ?, pushed_at = ?, observed = ?, observed_at = ?
		WHERE network_id = ? AND host_id = ?`, m.publicKey, unix(m.keySince), m.renewFrom, list(m.retired), m.confirmed, m.tried, list(m.rulesPlaced),
		m.pushError.text(), m.rulesError.text(), m.keyError.text(), m.cutError.text(), unix(m.pushedAt), string(observed), unix(m.observedAt), networkID, m.id)
}

func list(texts []string) string {
	raw, _ := json.Marshal(append([]string{}, texts...)) // texts always marshal
	return string(raw)
}

// text is f as the tables have it.
func (f failure) text() string {
	if f == (failure{}) {
		return ""
	}
	raw, _ := json.Marshal(f) // texts, numbers and times always marshal
	return string(raw)
}

type hostClear struct{}

// begin is the removal that in asks for: one that is there, or a new one for a
// network that the host holds.
func (hostClear) begin(ctx context.Context, q querier, in mesh.HostClearInput) (r removal, isNew bool, err error) {
	f, err := read(ctx, q, "n.id = ?", in.Network)
	if err != nil {
		return removal{}, false, err
	}
	h, ok := f.host(in.HostID)
	if !ok {
		return removal{}, false, errcode.New(errcode.NotFound, "no host "+in.HostID)
	}
	if i := slices.IndexFunc(f.removals, func(r removal) bool { return r.id == h.id && r.network == in.Network }); i >= 0 {
		return f.removals[i], false, nil
	}
	var no refusals
	if len(f.networks) > 0 && f.networks[0].member(h.id) != nil {
		no.add("/network", errcode.InvalidInput, "%s is in the network %s: remove it there", h.name, f.networks[0].name)
		return removal{}, false, no.err()
	}
	return removal{host: h, network: in.Network}, true, nil
}

// heldName asks the host of r what the network of r is called there.
func heldName(ctx context.Context, env core.Env, r removal) (string, error) {
	answer := ask(ctx, env, []host{r.host}, func(host) mesh.HostCheckInput { return mesh.HostCheckInput{} })[r.id]
	var no refusals
	if answer.state != hostReady && len(answer.Networks) == 0 {
		no.add("/hostId", answer.code, "%s", answer.refusal(r.host.name))
		return "", no.err()
	}
	for _, held := range answer.Networks {
		if held.Network == r.network && mesh.ValidName(held.Name) {
			return held.Name, nil
		}
	}
	return "", errcode.New(errcode.NotFound, r.host.name+" does not hold this network")
}

// settle is begin, with the name that a new removal gets.
func (h hostClear) settle(ctx context.Context, env core.Env, in mesh.HostClearInput) (r removal, isNew bool, err error) {
	r, isNew, err = h.begin(ctx, env.DB.Read(), in)
	if err == nil && isNew {
		r.name, err = heldName(ctx, env, r)
	}
	return r, isNew, err
}

func (h hostClear) Plan(ctx context.Context, env core.Env, in mesh.HostClearInput) (core.PlanOutcome, error) {
	r, isNew, err := h.settle(ctx, env, in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	var lines []core.DiffLine
	switch {
	case isNew:
		lines = append(lines, line("-", "%s: %s of the network %s, which is no part of this fleet, and its firewall rules", r.host.name, mesh.Interface(r.name), r.name))
		if why := r.keeps(keepsInterface); why != "" {
			lines = append(lines, line(" ", "%s", why))
		}
	case !r.failure.RetryAt.IsZero():
		lines = append(lines, line("+", "%s is told to drop the network %s again now, not only at the next try", r.host.name, r.name))
	}
	return outcome(r.hash(isNew), lines), nil
}

func (r removal) hash(isNew bool) string {
	return fingerprint(r.id, r.network, isNew, !r.failure.RetryAt.IsZero())
}

func (h hostClear) Apply(ctx context.Context, env core.Env, in mesh.HostClearInput) (mesh.Removal, error) {
	planned, _, err := h.settle(ctx, env, in)
	if err != nil {
		return mesh.Removal{}, err
	}
	planned.failure = failure{}
	defer wake()
	return planned.show(), env.DB.Write(ctx, func(tx *sql.Tx) error {
		r, isNew, err := h.begin(ctx, tx, in)
		if err != nil {
			return err
		}
		if err := unchanged(ctx, tx, env, r.hash(isNew)); err != nil {
			return err
		}
		if isNew {
			return insertRemoval(ctx, tx, r.id, r.network, planned.name, nil, env.Clock.Now())
		}
		return exec(ctx, tx, "end the wait of a removal", `UPDATE wireguard_removals SET error = '' WHERE host_id = ? AND network_id = ?`, r.id, r.network)
	})
}

// Verify has nothing to look at: the service may have taken the network down
// already, and the removal is gone then.
func (hostClear) Verify(context.Context, core.Env, mesh.HostClearInput, mesh.Removal) error {
	return nil
}
