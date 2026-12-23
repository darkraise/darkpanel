package dispatch

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// Changes returns DefaultChangeLimit changes unless asked for fewer, and
// never more than MaxChangeLimit, as lifecycle.Engine.Changes does.
const (
	DefaultChangeLimit = 100
	MaxChangeLimit     = 500
)

var _ core.Dispatcher = (*Dispatcher)(nil)

func isChangeNotFound(err error) bool {
	var e *errcode.Error
	return errors.As(err, &e) && e.Code == errcode.ChangeNotFound
}

func isHostOffline(err error) bool {
	var e *errcode.Error
	return errors.As(err, &e) && e.Code == errcode.HostOffline
}

// owner returns the agent change changeID as core_change_index has it, or as
// find finds one that it does not hold: the agent commits a change before the
// controller indexes it, and makes some that the controller did not send it. A
// change no host holds is change.not_found.
func (d *Dispatcher) owner(ctx context.Context, changeID string) (core.ChangeRef, error) {
	ch := core.ChangeRef{ID: changeID}
	err := d.cfg.DB.Read().QueryRowContext(ctx, "SELECT host_id, action, version FROM core_change_index WHERE change_id = ?", changeID).
		Scan(&ch.HostID, &ch.Action.Name, &ch.Action.Version)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return d.find(ctx, changeID)
	case err != nil:
		return core.ChangeRef{}, fmt.Errorf("dispatch: read change index: %w", err)
	}
	return ch, nil
}

// find returns changeID as the host has it whose journal had an entry of it, or
// else the one that lists it among its changes of that time. Both are the word
// of that host alone, and another one may have the change too and not have said
// so yet: nothing is indexed, and each lookup asks again. No host is told the
// id. One that lies would say of any that it is its own, and get the confirm or
// the undo that was meant for another host. A change that more than one host
// names is change.ambiguous. An offline host is skipped, and any other failure
// is the answer only when no host has the change.
func (d *Dispatcher) find(ctx context.Context, changeID string) (core.ChangeRef, error) {
	if _, err := ulid.ParseStrict(changeID); err != nil {
		return core.ChangeRef{}, noSuchChange(changeID)
	}
	found, err := d.journaled(ctx, changeID)
	if err != nil {
		return core.ChangeRef{}, err
	}
	var failed error
	if len(found) == 0 {
		hosts, err := d.hostIDs(ctx)
		if err != nil {
			return core.ChangeRef{}, err
		}
		lists := make([][]core.ChangeView, len(hosts))
		errs := d.askAll(ctx, hosts, func(ctx context.Context, i int, c core.AgentClient) (err error) {
			lists[i], err = changesOf(ctx, hosts[i], c, core.ChangeFilter{Before: msEnd(changeID), Limit: maxPerMs})
			return err
		})
		for i, hostID := range hosts {
			if isHostOffline(errs[i]) {
				d.cfg.Log.Debug("dispatch: offline host skipped", "host", hostID, "change", changeID)
			} else if errs[i] != nil && failed == nil {
				failed = fmt.Errorf("dispatch: find change %s on host %s: %w", changeID, hostID, errs[i])
			}
			for _, v := range lists[i] {
				if v.ID == changeID {
					found = append(found, v.Ref())
				}
			}
		}
	}
	switch {
	case len(found) == 0 && failed != nil:
		return core.ChangeRef{}, failed
	case len(found) == 0:
		return core.ChangeRef{}, noSuchChange(changeID)
	case len(found) > 1:
		var hosts []string
		for _, ch := range found {
			hosts = append(hosts, ch.HostID)
		}
		d.cfg.Log.Warn("dispatch: several hosts have the same change; one lies, or is a copy of another", "change", changeID, "hosts", hosts)
		return core.ChangeRef{}, errcode.New(errcode.ChangeAmbiguous, fmt.Sprintf(
			"more than one host says that change %s is its own; the controller's log names them: revoke the one you do not trust", changeID))
	}
	return found[0], nil
}

func noSuchChange(changeID string) error {
	return errcode.New(errcode.ChangeNotFound, fmt.Sprintf("no change %s", changeID))
}

// journaled returns changeID as the audit log has it from each host whose
// journal had an entry of it. Of several, the ones that are revoked do not
// count.
func (d *Dispatcher) journaled(ctx context.Context, changeID string) ([]core.ChangeRef, error) {
	rows, err := d.cfg.DB.Read().QueryContext(ctx,
		`SELECT a.host_id, a.action, a.version, h.state = ?, min(a.id) FROM core_audit a JOIN core_hosts h ON h.id = a.host_id
		 WHERE a.change_id = ? GROUP BY a.host_id`, core.HostEnrolled, changeID)
	if err != nil {
		return nil, fmt.Errorf("dispatch: look for change %s in the audit log: %w", changeID, err)
	}
	defer func() { _ = rows.Close() }()
	var all, enrolled []core.ChangeRef
	for rows.Next() {
		ch := core.ChangeRef{ID: changeID}
		var isEnrolled bool
		var entry string
		if err := rows.Scan(&ch.HostID, &ch.Action.Name, &ch.Action.Version, &isEnrolled, &entry); err != nil {
			return nil, fmt.Errorf("dispatch: look for change %s in the audit log: %w", changeID, err)
		}
		all = append(all, ch)
		if isEnrolled {
			enrolled = append(enrolled, ch)
		}
	}
	if len(all) > 1 && len(enrolled) > 0 {
		all = enrolled
	}
	return all, rows.Err()
}

// hostAnswer is how long one host may keep whoever does not wait for it alone:
// the reader of every host's changes, and the caller of a change that is done.
// Tests shorten it.
var hostAnswer = 5 * time.Second

// askAll runs ask with the client of each of hosts, all at once and each within
// hostAnswer, and returns how each ended.
func (d *Dispatcher) askAll(ctx context.Context, hosts []string, ask func(ctx context.Context, i int, c core.AgentClient) error) []error {
	errs := make([]error, len(hosts))
	var wg sync.WaitGroup
	for i, hostID := range hosts {
		wg.Go(func() {
			cut, cancel := context.WithTimeout(ctx, hostAnswer)
			defer cancel()
			c, err := d.cfg.Hosts.Agent(cut, hostID)
			if err == nil {
				err = ask(cut, i, c)
			}
			errs[i] = noAnswer(ctx, cut, err, hostID, hostAnswer)
		})
	}
	wg.Wait()
	return errs
}

// checkChange refuses a view of another change than changeID, or of another
// host (checkHost): the API authorizes from the view Change returns and then
// acts on that change (register row 69, obligation 2).
func checkChange(v core.ChangeView, hostID, changeID string) (core.ChangeView, error) {
	if v.ID != changeID {
		return core.ChangeView{}, fmt.Errorf("dispatch: change %s of host %s answered as change %s", changeID, hostID, v.ID)
	}
	return checkHost(v, hostID)
}

// checkHost refuses a view whose host is not the one asked, so the caller
// always authorizes and acts on the same change (register row 69,
// obligation 2).
func checkHost(v core.ChangeView, hostID string) (core.ChangeView, error) {
	if v.HostID != hostID {
		return core.ChangeView{}, fmt.Errorf("dispatch: change %s of host %s answered for host %s", v.ID, hostID, v.HostID)
	}
	return v, nil
}

// Change returns a change as its engine stores it, with its real action,
// version and host (empty for a controller-side change): the controller
// engine's first, else the agent's that core_change_index names or, without
// a row, the agent's that holds it.
func (d *Dispatcher) Change(ctx context.Context, _ core.Principal, changeID string) (core.ChangeView, error) {
	v, err := d.cfg.Engine.Change(ctx, changeID)
	if !isChangeNotFound(err) {
		return v, err
	}
	ch, err := d.owner(ctx, changeID)
	if err != nil {
		return core.ChangeView{}, err
	}
	c, err := d.cfg.Hosts.Agent(ctx, ch.HostID)
	if err != nil {
		return core.ChangeView{}, err
	}
	if v, err = c.Change(ctx, changeID); err != nil {
		return v, err
	}
	if v, err = checkChange(v, ch.HostID, changeID); err == nil && v.Ref() != ch {
		return core.ChangeView{}, fmt.Errorf("dispatch: change %s of host %s, one of %s, answered as one of %s", changeID, ch.HostID, ch.Action, v.Ref().Action)
	}
	return v, err
}

// Confirm confirms ch, then ingests its host's journal.
func (d *Dispatcher) Confirm(ctx context.Context, p core.Principal, ch core.ChangeRef) (core.ChangeView, error) {
	if _, err := d.changeSide(ctx, ch); err != nil {
		return core.ChangeView{}, err
	}
	return d.settle(ctx, p, ch.HostID, ch.ID, settler.Confirm)
}

// Revert reverts ch, then ingests its host's journal.
func (d *Dispatcher) Revert(ctx context.Context, p core.Principal, ch core.ChangeRef) (core.ChangeView, error) {
	if _, err := d.changeSide(ctx, ch); err != nil {
		return core.ChangeView{}, err
	}
	return d.settle(ctx, p, ch.HostID, ch.ID, settler.Revert)
}

// settler is what has a pending change: the controller engine or an agent.
type settler interface {
	Confirm(ctx context.Context, p core.Principal, changeID string) (core.ChangeView, error)
	Revert(ctx context.Context, p core.Principal, changeID string) (core.ChangeView, error)
}

// settle runs act, a confirm or revert, on the controller engine for hostID "",
// else on hostID's agent. Neither refuses an unusable module: a pending change
// must stay confirmable and revertible.
func (d *Dispatcher) settle(ctx context.Context, p core.Principal, hostID, changeID string,
	act func(settler, context.Context, core.Principal, string) (core.ChangeView, error)) (core.ChangeView, error) {
	if hostID == "" {
		return act(d.cfg.Engine, ctx, p, changeID)
	}
	c, err := d.cfg.Hosts.Agent(ctx, hostID)
	if err != nil {
		return core.ChangeView{}, err
	}
	v, err := act(c, ctx, p, changeID)
	if err != nil {
		return v, err
	}
	d.ingest(ctx, hostID)
	return checkChange(v, hostID, changeID)
}

// Changes lists changes newest first and pages exactly like
// lifecycle.Engine.Changes: only changes with an id below f.Before, at most
// f.Limit (100 when 0 or less, 500 at most), and fewer than the limit only
// when nothing more matches. Without f.HostID it merges the controller
// engine's changes with those of every host in core_hosts, all asked at once. A
// host that answers host.offline is skipped and logged at debug level, so one
// stopped agent does not hide every other change. One that fails otherwise, does
// not answer in time, lists what it was not asked for or takes too much room
// (see fill) hides none either, but the page names it: its changes may be
// missing, and a silently short page would end a caller's paging early. With
// f.HostID only that host's agent is listed, and any failure of it fails the
// call. With f.Rows only its hosts' agents are listed, and a f.HostID outside it
// lists nothing.
func (d *Dispatcher) Changes(ctx context.Context, _ core.Principal, f core.ChangeFilter) (core.ChangePage, error) {
	if f.Limit <= 0 {
		f.Limit = DefaultChangeLimit
	}
	f.Limit = min(f.Limit, MaxChangeLimit)
	page := core.ChangePage{Changes: []core.ChangeView{}}
	if f.HostID != "" {
		if !f.Rows.Shows(f.HostID) {
			return page, nil
		}
		c, err := d.cfg.Hosts.Agent(ctx, f.HostID)
		if err != nil {
			return core.ChangePage{}, err
		}
		vs, err := changesOf(ctx, f.HostID, c, f)
		if err != nil {
			return core.ChangePage{}, err
		}
		page.Changes = append(page.Changes, vs...)
		return page, nil
	}
	vs, err := d.cfg.Engine.Changes(ctx, f)
	if err != nil {
		return core.ChangePage{}, err
	}
	page.Changes = append(page.Changes, vs...)
	hosts, err := d.hostIDs(ctx)
	if err != nil {
		return core.ChangePage{}, err
	}
	hosts = slices.DeleteFunc(hosts, func(id string) bool { return !f.Rows.Shows(id) })
	lists := make([][]core.ChangeView, len(hosts))
	errs := d.askAll(ctx, hosts, func(ctx context.Context, i int, c core.AgentClient) (err error) {
		lists[i], err = changesOf(ctx, hosts[i], c, f)
		return err
	})
	if ctx.Err() != nil {
		return core.ChangePage{}, ctx.Err()
	}
	for i, hostID := range hosts {
		switch err := errs[i]; {
		case isHostOffline(err):
			d.cfg.Log.Debug("dispatch: offline host skipped", "host", hostID)
		case err != nil:
			d.cfg.Log.Warn("dispatch: a host's changes are missing from a list", "host", hostID, "error", err)
			page.Missing = append(page.Missing, hostID)
		default:
			page.Changes = append(page.Changes, lists[i]...)
		}
	}
	if err := d.fill(ctx, &page, f.Limit); err != nil {
		return core.ChangePage{}, err
	}
	return page, nil
}

// fill sorts page, which holds the newest limit changes of every source, and
// cuts it to its newest limit. Hosts make the ids that this goes by, and say how
// many changes they have, so what stands on the word of one host alone takes at
// most half of the page: changes that the controller did not send it, and those
// whose id lies ahead of the controller's clock, as every id does of a host
// whose own clock was ahead once. Page names a host that has more. The
// controller's own host may fill a page: whoever is root there is root here.
func (d *Dispatcher) fill(ctx context.Context, page *core.ChangePage, limit int) error {
	all := page.Changes
	slices.SortFunc(all, func(a, b core.ChangeView) int { return cmp.Compare(b.ID, a.ID) })
	if len(all) <= limit {
		return nil
	}
	sentTo, err := d.sentTo(ctx, all)
	if err != nil {
		return err
	}
	var own string
	if err := d.cfg.DB.Read().QueryRowContext(ctx, "SELECT coalesce(max(id), '') FROM core_hosts WHERE is_local = 1").Scan(&own); err != nil {
		return fmt.Errorf("dispatch: read the controller's host: %w", err)
	}
	now := ulid.Timestamp(d.cfg.Clock.Now())
	page.Changes = make([]core.ChangeView, 0, limit)
	taken := map[string]int{}
	for _, v := range all {
		if len(page.Changes) == limit {
			break
		}
		id, err := ulid.ParseStrict(v.ID)
		vouched := v.HostID == "" || v.HostID == own || sentTo[v.ID] == v.HostID && err == nil && id.Time() <= now
		switch {
		case vouched:
		case taken[v.HostID] < (limit+1)/2:
			taken[v.HostID]++
		default:
			if !slices.Contains(page.Missing, v.HostID) {
				page.Missing = append(page.Missing, v.HostID)
			}
			continue
		}
		page.Changes = append(page.Changes, v)
	}
	return nil
}

// sentTo is the host of each of vs that core_change_index holds.
func (d *Dispatcher) sentTo(ctx context.Context, vs []core.ChangeView) (map[string]string, error) {
	ids := make([]string, len(vs))
	for i, v := range vs {
		ids[i] = v.ID
	}
	list, err := json.Marshal(ids)
	if err != nil {
		return nil, fmt.Errorf("dispatch: encode change ids: %w", err)
	}
	rows, err := d.cfg.DB.Read().QueryContext(ctx,
		"SELECT change_id, host_id FROM core_change_index WHERE change_id IN (SELECT value FROM json_each(?))", string(list))
	if err != nil {
		return nil, fmt.Errorf("dispatch: read change index: %w", err)
	}
	defer func() { _ = rows.Close() }()
	hosts := map[string]string{}
	for rows.Next() {
		var id, host string
		if err := rows.Scan(&id, &host); err != nil {
			return nil, fmt.Errorf("dispatch: read change index: %w", err)
		}
		hosts[id] = host
	}
	return hosts, rows.Err()
}

// maxPerMs is more changes than a host makes within one millisecond.
const maxPerMs = 20

// msEnd is the lowest id after id's millisecond, which tells a host when that
// change was made but not its id. An id that is such an end stays as it is, and
// so does what is no id.
func msEnd(id string) string {
	u, err := ulid.ParseStrict(id)
	if err != nil {
		return id
	}
	var start, end ulid.ULID
	if start.SetTime(u.Time()) != nil || u == start || end.SetTime(u.Time()+1) != nil {
		return id
	}
	return end.String()
}

// dayBefore is the lowest id a day before id was made: the audit log, whose ids
// tell when an entry arrived, can have nothing of that change under a lower one,
// unless the clock of its host is a day ahead. Of what is no id it is the lowest.
func dayBefore(id string) string {
	u, err := ulid.ParseStrict(id)
	if err != nil {
		return ""
	}
	var first ulid.ULID
	if day := uint64(24 * time.Hour / time.Millisecond); u.Time() > day {
		_ = first.SetTime(u.Time() - day)
	}
	return first.String()
}

// changesOf lists, through c, the changes of hostID that f asks for. f.Before
// can be the id of another host's change, and a host that learned it could claim
// that change (see find). So the host is asked for all up to the end of that
// millisecond, and what is not below f.Before is left out here.
func changesOf(ctx context.Context, hostID string, c core.AgentClient, f core.ChangeFilter) ([]core.ChangeView, error) {
	ask := core.ChangeFilter{State: f.State, HostID: hostID, Before: msEnd(f.Before), Limit: f.Limit}
	out, above := []core.ChangeView{}, 0
	for {
		vs, err := c.Changes(ctx, ask)
		if err != nil {
			return nil, err
		}
		if err := checkList(vs, ask); err != nil {
			return nil, err
		}
		for _, v := range vs {
			if f.Before == "" || v.ID < f.Before {
				out = append(out, v)
			} else if above++; above > maxPerMs {
				return nil, fmt.Errorf("dispatch: host %s listed more than %d changes of one millisecond", hostID, maxPerMs)
			}
		}
		if len(vs) < ask.Limit || len(out) == f.Limit {
			return out, nil
		}
		ask.Before, ask.Limit = vs[len(vs)-1].ID, f.Limit-len(out)
	}
}

// checkList refuses vs when it is no answer to f: changes of f.HostID, in
// f.State if that is set, newest first, below f.Before, at most f.Limit.
func checkList(vs []core.ChangeView, f core.ChangeFilter) error {
	if len(vs) > f.Limit {
		return fmt.Errorf("dispatch: host %s listed %d changes, not at most %d", f.HostID, len(vs), f.Limit)
	}
	for _, v := range vs {
		if _, err := checkHost(v, f.HostID); err != nil {
			return err
		}
		if f.Before != "" && v.ID >= f.Before {
			return fmt.Errorf("dispatch: host %s listed change %s after %s", f.HostID, v.ID, f.Before)
		}
		if f.State != "" && v.State != f.State {
			return fmt.Errorf("dispatch: host %s listed change %s, which is %s, not %s", f.HostID, v.ID, v.State, f.State)
		}
		f.Before = v.ID
	}
	return nil
}

func (d *Dispatcher) hostIDs(ctx context.Context) ([]string, error) {
	rows, err := d.cfg.DB.Read().QueryContext(ctx, "SELECT id FROM core_hosts ORDER BY id")
	if err != nil {
		return nil, fmt.Errorf("dispatch: list hosts: %w", err)
	}
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("dispatch: list hosts: %w", err)
		}
		out = append(out, id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, fmt.Errorf("dispatch: list hosts: %w", err)
	}
	return out, nil
}
