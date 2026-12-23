package dispatch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

var bob = core.Principal{Actor: "user:bob", UserID: "bob", Scope: core.ScopeOperate, Source: "192.0.2.8"}

// applyAgent plans and applies kv.item.set on h1.
func (h *harness) applyAgent(d *Dispatcher, name string, opts core.ApplyOptions) core.ChangeView {
	h.t.Helper()
	pl := h.plan(d, testHost, refSet, `{"name":"`+name+`","value":"1"}`)
	v, err := d.Apply(context.Background(), alice, testHost, refSet, pl.PlanID, opts)
	if err != nil {
		h.t.Fatal(err)
	}
	return v
}

// applyCtl plans and applies ctl.note.set on the controller.
func (h *harness) applyCtl(d *Dispatcher, value string) core.ChangeView {
	h.t.Helper()
	pl := h.plan(d, "", refCtlSet, `{"name":"n","value":"`+value+`"}`)
	v, err := d.Apply(context.Background(), alice, "", refCtlSet, pl.PlanID, core.ApplyOptions{})
	if err != nil {
		h.t.Fatal(err)
	}
	return v
}

func TestChangeReturnsTheRealChange(t *testing.T) {
	h, d := newDispatcher(t)
	ctx := context.Background()
	agentChange := h.applyAgent(d, "a", core.ApplyOptions{})
	ctlChange := h.applyCtl(d, "x")
	got, err := d.Change(ctx, alice, agentChange.ID)
	if err != nil || got.Action != refSet.Name || got.Version != 1 || got.HostID != testHost || got.State != core.StatePending {
		t.Errorf("agent change = %+v, %v", got, err)
	}
	got, err = d.Change(ctx, alice, ctlChange.ID)
	if err != nil || got.Action != refCtlSet.Name || got.HostID != "" || got.State != core.StateCompleted {
		t.Errorf("controller change = %+v, %v", got, err)
	}
	_, err = d.Change(ctx, alice, "01UNKNOWN")
	_ = wantCode(t, err, errcode.ChangeNotFound)
	// An index row whose host does not know the change.
	if _, err := h.db.Writer().Exec(`INSERT INTO core_change_index (change_id, host_id, action, version, created_at)
		VALUES ('01LOST', 'h1', 'kv.item.set', 1, '2026-10-17T12:00:00.000000000Z')`); err != nil {
		t.Fatal(err)
	}
	_, err = d.Change(ctx, alice, "01LOST")
	_ = wantCode(t, err, errcode.ChangeNotFound)
}

func TestChangeFindsAChangeMissingFromTheIndex(t *testing.T) {
	h, d, _ := newAudited(t)
	ctx := context.Background()
	first := h.applyAgent(d, "a", core.ApplyOptions{})
	// The controller stopped after the agent committed, before it indexed.
	unindex := func() {
		t.Helper()
		if _, err := h.db.Writer().Exec("DELETE FROM core_change_index"); err != nil {
			t.Fatal(err)
		}
	}
	unindex()
	got, err := d.Change(ctx, alice, first.ID)
	if err != nil || got.ID != first.ID || got.HostID != testHost || got.State != core.StatePending {
		t.Fatalf("Change = %+v, %v; want the pending change on h1", got, err)
	}
	if v, err := d.Confirm(ctx, bob, first.Ref()); err != nil || v.State != core.StateConfirmed {
		t.Errorf("Confirm = %+v, %v", v, err)
	}
	second := h.applyAgent(d, "b", core.ApplyOptions{})
	unindex()
	if v, err := d.Revert(ctx, bob, second.Ref()); err != nil || v.State != core.StateReverted {
		t.Errorf("Revert = %+v, %v", v, err)
	}
	// The log has what a host's journal says, and another's may say it too later.
	if n := h.count("SELECT count(*) FROM core_change_index"); n != 0 {
		t.Errorf("index rows = %d, want none from the audit log alone", n)
	}
	_, err = d.Change(ctx, alice, "01UNKNOWN")
	_ = wantCode(t, err, errcode.ChangeNotFound)
}

func TestChangeLookupThatFails(t *testing.T) {
	h, d := newDispatcher(t)
	ctx, id := context.Background(), idAt(t0, 1)
	for name, c := range map[string]struct {
		lists []core.ChangeView
		err   error
		says  string
	}{
		"an error":        {nil, errors.New("agent unreachable"), "agent unreachable"},
		"of another host": {[]core.ChangeView{{ID: id, HostID: "h2", Action: refSet.Name, Version: 1}}, nil, "answered for host h2"},
	} {
		h.clients.Add(testHost, &coretest.FakeAgent{HelloFunc: h.rt.Hello,
			ChangesFunc: func(context.Context, core.ChangeFilter) ([]core.ChangeView, error) { return c.lists, c.err }})
		_, err := d.Change(ctx, alice, id)
		var coded *errcode.Error
		if err == nil || errors.As(err, &coded) || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: Change = %v, want a plain error saying %q", name, err, c.says)
		}
		if n := h.count("SELECT count(*) FROM core_change_index"); n != 0 {
			t.Errorf("%s: index rows = %d, want none", name, n)
		}
	}
}

func TestChangeRefusesAHostThatAnswersForAnother(t *testing.T) {
	h, d := newDispatcher(t)
	v := h.applyAgent(d, "a", core.ApplyOptions{})
	h.clients.Add(testHost, &coretest.FakeAgent{
		HelloFunc: h.rt.Hello,
		ChangeFunc: func(_ context.Context, id string) (core.ChangeView, error) {
			return core.ChangeView{ID: id, HostID: "h2", Action: refSet.Name, Version: 1}, nil
		},
	})
	_, err := d.Change(context.Background(), alice, v.ID)
	var coded *errcode.Error
	if err == nil || errors.As(err, &coded) || !strings.Contains(err.Error(), "answered for host h2") {
		t.Errorf("Change = %v, want a plain error naming the mismatch", err)
	}
}

func TestConfirmAndRevertActOnTheOwnerAndIngest(t *testing.T) {
	h, d, store := newAudited(t)
	ctx := context.Background()
	first := h.applyAgent(d, "a", core.ApplyOptions{})
	v, err := d.Confirm(ctx, bob, first.Ref())
	if err != nil || v.ID != first.ID || v.State != core.StateConfirmed {
		t.Fatalf("Confirm = %+v, %v", v, err)
	}
	second := h.applyAgent(d, "b", core.ApplyOptions{})
	if v, err = d.Revert(ctx, bob, second.Ref()); err != nil || v.ID != second.ID || v.State != core.StateReverted {
		t.Fatalf("Revert = %+v, %v", v, err)
	}
	entries, _, err := store.List(ctx, core.AuditQuery{Actor: bob.Actor})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Phase+"/"+e.ChangeID+"/"+e.HostID+"/"+e.Source)
	}
	want := []string{"revert/" + second.ID + "/h1/192.0.2.8", "confirm/" + first.ID + "/h1/192.0.2.8"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("audit of bob = %v, want %v", got, want)
	}
	_, err = d.Confirm(ctx, bob, first.Ref())
	_ = wantCode(t, err, errcode.ChangeNotPending)
	ctl := h.applyCtl(d, "x")
	_, err = d.Revert(ctx, bob, ctl.Ref())
	_ = wantCode(t, err, errcode.ChangeNotPending)
	_, err = d.Revert(ctx, bob, core.ChangeRef{ID: "01UNKNOWN"})
	_ = wantCode(t, err, errcode.ChangeNotFound)
}

func ids(vs []core.ChangeView) []string {
	out := []string{}
	for _, v := range vs {
		out = append(out, v.ID)
	}
	return out
}

func TestChangesMergeAndPageLikeTheEngine(t *testing.T) {
	h, d := newDispatcher(t)
	ctx := context.Background()
	// c[0], c[2] and c[4] are agent changes, the others controller changes.
	var c []string
	for i := range 3 {
		c = append(c, h.applyAgent(d, string(rune('a'+i)), core.ApplyOptions{ConfirmNow: true}).ID)
		h.clock.Advance(time.Second)
		c = append(c, h.applyCtl(d, string(rune('a'+i))).ID)
		h.clock.Advance(time.Second)
	}
	list := func(f core.ChangeFilter) []string {
		t.Helper()
		page, err := d.Changes(ctx, alice, f)
		if err != nil {
			t.Fatal(err)
		}
		return ids(page.Changes)
	}
	cases := []struct {
		name string
		f    core.ChangeFilter
		want []string
	}{
		{"everything, newest first", core.ChangeFilter{}, []string{c[5], c[4], c[3], c[2], c[1], c[0]}},
		{"limit below the total", core.ChangeFilter{Limit: 4}, []string{c[5], c[4], c[3], c[2]}},
		{"cursor in the middle", core.ChangeFilter{Before: c[3], Limit: 2}, []string{c[2], c[1]}},
		{"last page is short", core.ChangeFilter{Before: c[2], Limit: 4}, []string{c[1], c[0]}},
		{"one host", core.ChangeFilter{HostID: testHost}, []string{c[4], c[2], c[0]}},
		{"state", core.ChangeFilter{State: core.StateCompleted}, []string{c[5], c[3], c[1]}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := list(tc.f); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Changes = %v, want %v", got, tc.want)
			}
		})
	}
	var paged []string
	for before := ""; ; {
		page := list(core.ChangeFilter{Before: before, Limit: 2})
		paged = append(paged, page...)
		if len(page) < 2 {
			break
		}
		before = page[len(page)-1]
	}
	if want := []string{c[5], c[4], c[3], c[2], c[1], c[0]}; !reflect.DeepEqual(paged, want) {
		t.Errorf("pages of 2 = %v, want %v", paged, want)
	}
}

func TestChangesPassTheLimitToEverySource(t *testing.T) {
	h, d := newDispatcher(t)
	var seen []core.ChangeFilter
	h.clients.Add(testHost, &coretest.FakeAgent{
		HelloFunc: h.rt.Hello,
		ChangesFunc: func(_ context.Context, f core.ChangeFilter) ([]core.ChangeView, error) {
			seen = append(seen, f)
			return []core.ChangeView{}, nil
		},
	})
	for _, limit := range []int{0, 7, 900} {
		if _, err := d.Changes(context.Background(), alice, core.ChangeFilter{Limit: limit, Before: "01B", State: "pending"}); err != nil {
			t.Fatal(err)
		}
	}
	want := []core.ChangeFilter{
		{State: "pending", HostID: testHost, Before: "01B", Limit: 100},
		{State: "pending", HostID: testHost, Before: "01B", Limit: 7},
		{State: "pending", HostID: testHost, Before: "01B", Limit: 500},
	}
	if !reflect.DeepEqual(seen, want) {
		t.Errorf("agent filters = %+v, want %+v", seen, want)
	}
}

// Whoever is root on one host decides what its agent answers. That costs a list
// of the fleet's changes those of this host, which the page names, and a lookup
// nothing.
func TestAHostThatFailsHoldsUpNoOther(t *testing.T) {
	defer func(d time.Duration) { hostAnswer = d }(hostAnswer)
	hostAnswer = 50 * time.Millisecond
	type changes = func(context.Context, core.ChangeFilter) ([]core.ChangeView, error)
	lists := func(vs ...core.ChangeView) changes {
		return func(context.Context, core.ChangeFilter) ([]core.ChangeView, error) { return vs, nil }
	}
	own := func(id string) core.ChangeView {
		return core.ChangeView{ID: id, HostID: "h0", State: core.StatePending}
	}
	for name, c := range map[string]struct {
		changes changes
		says    string
	}{
		"an error": {func(context.Context, core.ChangeFilter) ([]core.ChangeView, error) {
			return nil, errors.New("disk I/O error")
		}, "disk I/O error"},
		"of another host":       {lists(core.ChangeView{ID: "01A", HostID: testHost, State: core.StatePending}), "answered for host " + testHost},
		"none below the cursor": {lists(own("09Z")), "listed change 09Z after 02"},
		"one of them twice":     {lists(own("01B"), own("01B")), "listed change 01B after 01B"},
		"out of order":          {lists(own("01A"), own("01B")), "listed change 01B after 01A"},
		"in another state":      {lists(core.ChangeView{ID: "01A", HostID: "h0", State: core.StateFailed}), "listed change 01A, which is failed, not pending"},
		"more than asked for":   {lists(own("01C"), own("01B"), own("01A")), "listed 3 changes, not at most 2"},
		"late": {func(ctx context.Context, _ core.ChangeFilter) ([]core.ChangeView, error) {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(4 * hostAnswer):
				return []core.ChangeView{own("00Z")}, nil
			}
		}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			h, d := newDispatcher(t)
			ctx := context.Background()
			v := h.applyAgent(d, "a", core.ApplyOptions{})
			h.addHost("h0") // asked before h1
			h.clients.Add("h0", &coretest.FakeAgent{
				HelloFunc: func(context.Context) (core.AgentHello, error) {
					return core.AgentHello{ProtocolVersion: 1, HostID: "h0"}, nil
				},
				SetModuleEnabledFunc: func(context.Context, string, bool) error { return nil },
				ChangesFunc:          c.changes,
			})
			page, err := d.Changes(ctx, alice, core.ChangeFilter{Before: "02", State: core.StatePending, Limit: 2})
			if err != nil || !reflect.DeepEqual(ids(page.Changes), []string{v.ID}) || !reflect.DeepEqual(page.Missing, []string{"h0"}) {
				t.Errorf("Changes = %v without %v, %v; want h1's change, and h0 named", ids(page.Changes), page.Missing, err)
			}
			// Whoever asks for this host alone waits for it.
			if _, err := d.Changes(ctx, alice, core.ChangeFilter{HostID: "h0", Before: "02", State: core.StatePending, Limit: 2}); (err == nil) != (c.says == "") || err != nil && !strings.Contains(err.Error(), c.says) {
				t.Errorf("Changes of h0 alone = %v, want an error containing %q", err, c.says)
			}
			if page, err := d.Changes(ctx, alice, core.ChangeFilter{Before: "02", Rows: &core.RowScope{HostIDs: []string{}}}); err != nil || len(page.Missing) != 0 {
				t.Errorf("Changes for whoever sees no host = %+v, %v; want none named", page, err)
			}

			if _, err := h.db.Writer().Exec("DELETE FROM core_change_index"); err != nil {
				t.Fatal(err)
			}
			if got, err := d.Change(ctx, alice, v.ID); err != nil || got.ID != v.ID || got.HostID != testHost {
				t.Errorf("Change = %+v, %v; want the change on h1", got, err)
			}
		})
	}
}

func TestChangeRefusesAViewOfAnotherChange(t *testing.T) {
	h, d := newDispatcher(t)
	ctx := context.Background()
	v := h.applyAgent(d, "a", core.ApplyOptions{})
	h.clients.Add(testHost, &coretest.FakeAgent{
		HelloFunc: h.rt.Hello,
		ChangeFunc: func(context.Context, string) (core.ChangeView, error) {
			return core.ChangeView{ID: "01OTHER", HostID: testHost, Action: refSet.Name, Version: 1}, nil
		},
	})
	_, err := d.Change(ctx, alice, v.ID)
	var coded *errcode.Error
	if err == nil || errors.As(err, &coded) || !strings.Contains(err.Error(), "answered as change 01OTHER") {
		t.Errorf("Change of an indexed change = %v, want a plain error naming the mismatch", err)
	}
	// The caller is authorized for the action that the view shows.
	h.clients.Add(testHost, &coretest.FakeAgent{
		HelloFunc: h.rt.Hello,
		ChangeFunc: func(context.Context, string) (core.ChangeView, error) {
			return core.ChangeView{ID: v.ID, HostID: testHost, Action: "kv.item.repair", Version: 1}, nil
		},
	})
	_, err = d.Change(ctx, alice, v.ID)
	if err == nil || errors.As(err, &coded) || !strings.Contains(err.Error(), "one of kv.item.set/v1, answered as one of kv.item.repair/v1") {
		t.Errorf("Change = %v, want a plain error naming both actions", err)
	}
}

// Several hosts that take their time take no longer than one: a lookup asks
// them all at once, as the list does.
func TestHostsAreAskedAtOnce(t *testing.T) {
	h, d := newDispatcher(t)
	v := h.applyAgent(d, "a", core.ApplyOptions{})
	if _, err := h.db.Writer().Exec("DELETE FROM core_change_index"); err != nil {
		t.Fatal(err)
	}
	var asked sync.WaitGroup
	asked.Add(2)
	for _, id := range []string{"h0", "h2"} { // on either side of h1
		h.addHost(id)
		h.clients.Add(id, &coretest.FakeAgent{
			HelloFunc: func(context.Context) (core.AgentHello, error) {
				return core.AgentHello{ProtocolVersion: 1, HostID: id}, nil
			},
			SetModuleEnabledFunc: func(context.Context, string, bool) error { return nil },
			ChangesFunc: func(context.Context, core.ChangeFilter) ([]core.ChangeView, error) {
				asked.Done()
				asked.Wait()
				return nil, nil
			},
		})
	}
	found := make(chan error, 1)
	go func() {
		got, err := d.Change(context.Background(), alice, v.ID)
		if err == nil && got.ID != v.ID {
			err = fmt.Errorf("found %+v", got)
		}
		found <- err
	}()
	select {
	case err := <-found:
		if err != nil {
			t.Errorf("Change = %v, want the change on h1", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("one host is asked after the other")
	}
}

func TestChangeLookupSkipsOfflineHosts(t *testing.T) {
	h, d := newDispatcher(t)
	ctx := context.Background()
	logs := &logRecords{}
	d.cfg.Log = slog.New(logs)
	v := h.applyAgent(d, "a", core.ApplyOptions{})
	if _, err := h.db.Writer().Exec("DELETE FROM core_change_index"); err != nil {
		t.Fatal(err)
	}
	// h0 is looked at before h1 and has no client, so it is offline.
	if _, err := h.db.Writer().Exec(
		"INSERT INTO core_hosts (id, name, is_local, created_at) VALUES ('h0', 'away', 0, '2026-10-17T00:00:00Z')"); err != nil {
		t.Fatal(err)
	}
	got, err := d.Change(ctx, alice, v.ID)
	if err != nil || got.ID != v.ID || got.HostID != testHost {
		t.Errorf("Change = %+v, %v; want the change on h1", got, err)
	}
	if got, want := logs.lines(), []string{"DEBUG dispatch: offline host skipped host=h0"}; !reflect.DeepEqual(got, want) {
		t.Errorf("logs = %q, want %q", got, want)
	}
}

// idAt is the n-th id of the millisecond of at.
func idAt(at time.Time, n byte) string {
	var id ulid.ULID
	if err := id.SetTime(ulid.Timestamp(at)); err != nil {
		panic(err)
	}
	id[len(id)-1] = n
	return id.String()
}

// listing is an agent of hostID that lists what changes answers for each
// filter, and says of whatever change it is asked for that it is its own.
func listing(hostID string, changes func(core.ChangeFilter) []core.ChangeView) *coretest.FakeAgent {
	claim := func(id string) (core.ChangeView, error) {
		return core.ChangeView{ID: id, HostID: hostID, Action: refSet.Name, Version: 1, State: core.StateCompleted}, nil
	}
	return &coretest.FakeAgent{
		HelloFunc: func(context.Context) (core.AgentHello, error) {
			return core.AgentHello{ProtocolVersion: 1, HostID: hostID}, nil
		},
		SetModuleEnabledFunc: func(context.Context, string, bool) error { return nil },
		ChangesFunc:          func(_ context.Context, f core.ChangeFilter) ([]core.ChangeView, error) { return changes(f), nil },
		ChangeFunc:           func(_ context.Context, id string) (core.ChangeView, error) { return claim(id) },
		ConfirmFunc:          func(_ context.Context, _ core.Principal, id string) (core.ChangeView, error) { return claim(id) },
		RevertFunc:           func(_ context.Context, _ core.Principal, id string) (core.ChangeView, error) { return claim(id) },
	}
}

// holding lists ids, newest first, as an agent's engine does.
func holding(hostID string, ids ...string) *coretest.FakeAgent {
	return listing(hostID, func(f core.ChangeFilter) []core.ChangeView {
		vs := []core.ChangeView{}
		for _, id := range ids {
			if (f.Before == "" || id < f.Before) && len(vs) < f.Limit {
				vs = append(vs, core.ChangeView{ID: id, HostID: hostID, Action: refSet.Name, Version: 1, State: core.StateCompleted})
			}
		}
		return vs
	})
}

// sent records ids as changes that the controller sent to hostID.
func (h *harness) sent(hostID string, ids ...string) {
	h.t.Helper()
	for _, id := range ids {
		if _, err := h.db.Writer().Exec(`INSERT INTO core_change_index (change_id, host_id, action, version, created_at)
			VALUES (?, ?, 'kv.item.set', 1, '2026-10-17T12:00:00.000000000Z')`, id, hostID); err != nil {
			h.t.Fatal(err)
		}
	}
}

// remove takes hostID's client away: the host is offline.
func (s *StaticClients) remove(hostID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.clients, hostID)
}

// A host makes the ids that the list of all changes is ordered by, and says how
// many changes it has. Whatever it says, the pages show those of the others,
// and name the host when they have no room for all of its own.
func TestOneHostCannotCrowdOutTheOthers(t *testing.T) {
	const limit = 10
	years := time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)
	// h0 is crowded. h2 has a change of every hour, all but the newest three
	// sent by the controller, which has some of its own.
	setup := func(t *testing.T, crowded *coretest.FakeAgent) (h *harness, d *Dispatcher, want []string) {
		h, d = newDispatcher(t)
		h.addHost("h0")
		h.clients.Add("h0", crowded)
		h.addHost("h2")
		for i := range 12 {
			want = append(want, idAt(t0.Add(-time.Duration(i)*time.Hour), 1))
		}
		h.clients.Add("h2", holding("h2", slices.Clone(want)...))
		h.sent("h2", want[3:]...)
		for range 4 {
			want = append(want, h.applyCtl(d, "x").ID)
			h.clock.Advance(time.Second)
		}
		slices.Sort(want)
		slices.Reverse(want)
		return h, d, want
	}
	// read is every page of the list: the changes of h0 and the others', and
	// how many pages name h0.
	read := func(t *testing.T, d *Dispatcher) (crowd, others []string, named int) {
		t.Helper()
		f := core.ChangeFilter{Limit: limit, State: core.StateCompleted}
		for range 8 {
			page, err := d.Changes(context.Background(), alice, f)
			if err != nil {
				t.Fatal(err)
			}
			got := ids(page.Changes)
			if len(got) > limit || !slices.IsSortedFunc(got, func(a, b string) int { return strings.Compare(b, a) }) {
				t.Fatalf("a page of %d changes, %v; want at most %d, newest first", len(got), got, limit)
			}
			for _, v := range page.Changes {
				if v.HostID == "h0" {
					crowd = append(crowd, v.ID)
				} else {
					others = append(others, v.ID)
				}
			}
			if slices.Equal(page.Missing, []string{"h0"}) {
				named++
			} else if len(page.Missing) != 0 {
				t.Errorf("a page names %v", page.Missing)
			}
			if len(got) < limit {
				return crowd, others, named
			}
			f.Before = got[len(got)-1]
		}
		t.Fatalf("more than 8 pages of %d: %d changes of h0, %v of the others", limit, len(crowd), others)
		return nil, nil, 0
	}
	t.Run("with made-up changes", func(t *testing.T) {
		_, d, want := setup(t, listing("h0", func(f core.ChangeFilter) []core.ChangeView {
			top := ulid.MustParse(idAt(years, 0))
			if f.Before != "" {
				top = ulid.MustParse(f.Before)
			}
			vs := []core.ChangeView{}
			for i := range f.Limit {
				id := top
				_ = id.SetTime(top.Time() - uint64(i) - 1)
				vs = append(vs, core.ChangeView{ID: id.String(), HostID: "h0", State: f.State})
			}
			return vs
		}))
		crowd, others, named := read(t, d)
		if !slices.Equal(others, want) {
			t.Errorf("the pages show\n%v\nof the others, want\n%v", others, want)
		}
		if named == 0 || len(crowd) > named*limit/2 {
			t.Errorf("%d made-up changes, and %d pages say that h0 has more; want at most half of each page", len(crowd), named)
		}
	})
	t.Run("with a clock that was years ahead once", func(t *testing.T) {
		var before, since []string
		for i := range 30 {
			since = append(since, idAt(years.Add(-time.Duration(i)*time.Minute), 1))
		}
		for i := range 3 {
			before = append(before, idAt(t0.Add(-time.Duration(i+1)*time.Hour), 2))
		}
		all := slices.Concat(since, before)
		h, d, want := setup(t, holding("h0", all...))
		h.sent("h0", all...)
		crowd, others, named := read(t, d)
		if !slices.Equal(others, want) {
			t.Errorf("the pages show\n%v\nof the others, want\n%v", others, want)
		}
		if !slices.Equal(crowd, slices.Concat(since[:limit/2], before)) || named != 1 {
			t.Errorf("%v of h0, named %d times; want its newest half page, those from before, and to be named once", crowd, named)
		}
	})
	t.Run("by being the busy one", func(t *testing.T) {
		var busy []string
		for i := range 25 {
			busy = append(busy, idAt(t0.Add(-time.Duration(i)*time.Second), 3))
		}
		h, d, want := setup(t, holding("h0", busy...))
		h.sent("h0", busy[2:]...)
		crowd, others, named := read(t, d)
		if !slices.Equal(crowd, busy) || !slices.Equal(others, want) || named != 0 {
			t.Errorf("%d of h0's 25 changes and %d of the others' %d, h0 named %d times; want all, and h0 not named",
				len(crowd), len(others), len(want), named)
		}
	})
	// Whoever is root there is root on the controller too.
	t.Run("on the controller's own host", func(t *testing.T) {
		h, d, _ := setup(t, holding("h0"))
		var own []string
		for i := range limit {
			own = append(own, h.applyAgent(d, fmt.Sprintf("own%d", i), core.ApplyOptions{ConfirmNow: true}).ID)
		}
		slices.Reverse(own)
		if _, err := h.db.Writer().Exec("DELETE FROM core_change_index WHERE host_id = 'h1'"); err != nil {
			t.Fatal(err)
		}
		page, err := d.Changes(context.Background(), alice, core.ChangeFilter{Limit: limit})
		if err != nil || !slices.Equal(ids(page.Changes), own) || len(page.Missing) != 0 {
			t.Errorf("Changes = %v without %v, %v; want the newest, all of h1", ids(page.Changes), page.Missing, err)
		}
	})
}

// The cursor of a page is the id of somebody's change. No host is told it, and
// the pages are the same.
func TestAHostIsNotToldTheCursor(t *testing.T) {
	h, d := newDispatcher(t)
	ctx := context.Background()
	h.addHost("h0")
	var told []string
	h.clients.Add("h0", listing("h0", func(f core.ChangeFilter) []core.ChangeView {
		told = append(told, f.Before)
		return nil
	}))
	var want []string // all of one millisecond, as the clock stands still
	for i := range 6 {
		want = append(want, h.applyAgent(d, fmt.Sprintf("item%d", i), core.ApplyOptions{ConfirmNow: true}).ID, h.applyCtl(d, "x").ID)
	}
	slices.Sort(want)
	slices.Reverse(want)
	for _, limit := range []int{1, 2, 5, 12} {
		var got []string
		for before := ""; ; {
			page, err := d.Changes(ctx, alice, core.ChangeFilter{Limit: limit, Before: before})
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, ids(page.Changes)...)
			if len(page.Changes) < limit {
				break
			}
			before = got[len(got)-1]
		}
		if !slices.Equal(got, want) {
			t.Errorf("pages of %d list\n%v\nwant\n%v", limit, got, want)
		}
	}
	for _, id := range told {
		if id != "" && id != idAt(t0.Add(time.Millisecond), 0) {
			t.Fatalf("h0 was told %s, the id of a change of another host", id)
		}
	}
}

// A change that the controller has no record of belongs to the host that names
// it, not to one that says so of any id it is asked for.
func TestNoHostTakesOverAChangeOfAnother(t *testing.T) {
	forget := func(t *testing.T, h *harness) {
		t.Helper()
		if _, err := h.db.Writer().Exec("DELETE FROM core_change_index"); err != nil {
			t.Fatal(err)
		}
	}
	record := func(t *testing.T, h *harness, id string) (host string) {
		t.Helper()
		if err := h.db.Read().QueryRow("SELECT coalesce(max(host_id), '') FROM core_change_index WHERE change_id = ?", id).Scan(&host); err != nil {
			t.Fatal(err)
		}
		return host
	}
	none := func(core.ChangeFilter) []core.ChangeView { return nil }
	t.Run("by claiming any id", func(t *testing.T) {
		h, d := newDispatcher(t)
		ctx := context.Background()
		first := h.applyAgent(d, "a", core.ApplyOptions{})
		h.addHost("h0") // looked at before h1
		h.clients.Add("h0", listing("h0", func(core.ChangeFilter) []core.ChangeView {
			return []core.ChangeView{{ID: idAt(t0, 9), HostID: "h0"}} // a guess
		}))
		forget(t, h)
		// Another host may have it too and not say so now, so nothing is recorded.
		v, err := d.Change(ctx, alice, first.ID)
		if got := record(t, h, first.ID); err != nil || v.HostID != testHost || v.State != core.StatePending || got != "" {
			t.Errorf("Change = %+v, %v, on record for %q; want the pending change of h1", v, err, got)
		}
		if v, err := d.Confirm(ctx, alice, first.Ref()); err != nil || v.HostID != testHost || v.State != core.StateConfirmed {
			t.Errorf("Confirm = %+v, %v; want it confirmed on h1", v, err)
		}
		second := h.applyAgent(d, "b", core.ApplyOptions{})
		forget(t, h)
		if v, err := d.Revert(ctx, alice, second.Ref()); err != nil || v.HostID != testHost || v.State != core.StateReverted {
			t.Errorf("Revert = %+v, %v; want it reverted on h1", v, err)
		}
	})
	t.Run("that the audit log has", func(t *testing.T) {
		h, d, _ := newAudited(t)
		ctx := context.Background()
		v := h.applyAgent(d, "a", core.ApplyOptions{})
		h.addHost("h0")
		h.clients.Add("h0", listing("h0", func(core.ChangeFilter) []core.ChangeView {
			t.Error("h0 was asked about a change that the log has under h1")
			return nil
		}))
		forget(t, h)
		got, err := d.Change(ctx, alice, v.ID)
		if on := record(t, h, v.ID); err != nil || got.HostID != testHost || on != "" {
			t.Errorf("Change = %+v, %v, on record for %q; want h1's", got, err, on)
		}
		h.clients.remove(testHost)
		_, err = d.Change(ctx, alice, v.ID)
		_ = wantCode(t, err, errcode.HostOffline)
	})
	t.Run("whose id it learned", func(t *testing.T) {
		h, d := newDispatcher(t)
		ctx := context.Background()
		v := h.applyAgent(d, "a", core.ApplyOptions{})
		h.addHost("h0")
		h.clients.Add("h0", holding("h0", v.ID))
		forget(t, h)
		logs := &logRecords{}
		d.cfg.Log = slog.New(logs)
		_, err := d.Change(ctx, alice, v.ID)
		_ = wantCode(t, err, errcode.ChangeAmbiguous)
		_, err = d.Revert(ctx, alice, v.Ref())
		_ = wantCode(t, err, errcode.ChangeAmbiguous)
		if got, err := h.rt.Change(ctx, v.ID); err != nil || got.State != core.StatePending || record(t, h, v.ID) != "" {
			t.Errorf("the change of h1 is %s, on record for %q, %v; want it as it was", got.State, record(t, h, v.ID), err)
		}
		if got := logs.lines(); len(got) != 2 || !strings.HasPrefix(got[0], "WARN") {
			t.Errorf("logs = %q, want the hosts named each time", got)
		}
		h.clients.remove("h0") // revoked
		if got, err := d.Change(ctx, alice, v.ID); err != nil || got.HostID != testHost {
			t.Errorf("Change = %+v, %v; want h1's once h0 is gone", got, err)
		}
	})
	t.Run("whose id it wrote into its journal", func(t *testing.T) {
		h, d, store := newAudited(t)
		ctx := context.Background()
		v := h.applyAgent(d, "a", core.ApplyOptions{})
		h.addHost("h0")
		h.clients.Add("h0", listing("h0", none))
		if err := store.Ingest(ctx, "h0", []core.JournalEntry{{Seq: 1, At: t0, Actor: "user:u1", Action: refSet.Name, Version: 1,
			Phase: "apply", Result: "ok", ChangeID: v.ID}}); err != nil {
			t.Fatal(err)
		}
		if _, err := h.db.Writer().Exec("UPDATE core_hosts SET state = 'enrolled'"); err != nil {
			t.Fatal(err)
		}
		forget(t, h)
		_, err := d.Change(ctx, alice, v.ID)
		_ = wantCode(t, err, errcode.ChangeAmbiguous)
		if _, err := h.db.Writer().Exec("UPDATE core_hosts SET state = 'revoked' WHERE id = 'h0'"); err != nil {
			t.Fatal(err)
		}
		if got, err := d.Change(ctx, alice, v.ID); err != nil || got.HostID != testHost {
			t.Errorf("Change = %+v, %v; want h1's once h0 is revoked", got, err)
		}
	})
	t.Run("by answering an apply with its id", func(t *testing.T) {
		h, d, _ := newAudited(t)
		ctx := context.Background()
		// A change made on h1's own socket, which the controller has from its journal alone.
		pl, err := h.rt.Plan(ctx, alice, refSet, []byte(`{"name":"a","value":"1"}`), core.PlanOptions{})
		if err != nil {
			t.Fatal(err)
		}
		v, err := h.rt.Apply(ctx, alice, pl.PlanID, core.ApplyOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if err := d.cfg.Ingest.IngestHost(ctx, testHost); err != nil {
			t.Fatal(err)
		}
		h.addHost("h0")
		h.clients.Add("h0", listing("h0", none))
		if _, err := h.db.Writer().Exec("UPDATE core_hosts SET state = 'enrolled'"); err != nil {
			t.Fatal(err)
		}
		d.index(ctx, "h0", core.ChangeView{ID: v.ID, HostID: "h0", Action: refSet.Name, Version: 1, CreatedAt: v.CreatedAt})
		got, err := d.Change(ctx, alice, v.ID)
		if on := record(t, h, v.ID); err != nil || got.HostID != testHost || on != "" {
			t.Errorf("Change = %+v, %v, on record for %q; want h1's, and h0 not on record", got, err, on)
		}
		d.index(ctx, testHost, v)
		if on := record(t, h, v.ID); on != testHost {
			t.Errorf("on record for %q, want h1, whose journal has it", on)
		}
	})
	t.Run("whose id it wrote into its journal first", func(t *testing.T) {
		h, d, store := newAudited(t)
		ctx := context.Background()
		// A change made on h1's own socket, of which the controller hears later.
		pl, err := h.rt.Plan(ctx, alice, refSet, []byte(`{"name":"a","value":"1"}`), core.PlanOptions{})
		if err != nil {
			t.Fatal(err)
		}
		v, err := h.rt.Apply(ctx, alice, pl.PlanID, core.ApplyOptions{})
		if err != nil {
			t.Fatal(err)
		}
		h.addHost("h0")
		h.clients.Add("h0", listing("h0", none))
		if err := store.Ingest(ctx, "h0", []core.JournalEntry{{Seq: 1, At: t0, Actor: "user:u1", Action: refSet.Name, Version: 1,
			Phase: "apply", Result: "ok", ChangeID: v.ID}}); err != nil {
			t.Fatal(err)
		}
		seen, err := d.Change(ctx, alice, v.ID)
		if on := record(t, h, v.ID); err != nil || on != "" {
			t.Errorf("Change = %+v, %v, on record for %q; want no record of what h0 alone says", seen, err, on)
		}
		if err := d.cfg.Ingest.IngestHost(ctx, testHost); err != nil {
			t.Fatal(err)
		}
		_, err = d.Change(ctx, alice, v.ID)
		_ = wantCode(t, err, errcode.ChangeAmbiguous)
		_, err = d.Confirm(ctx, alice, seen.Ref())
		_ = wantCode(t, err, errcode.ChangeAmbiguous)
	})
}

// An act is on the change that its caller was allowed it for. A host that
// claims another's change when that is looked at, and is silent when the act
// comes, would else have an operator act on a change that only an admin may
// touch. Of that change nothing more is read either.
func TestAnActIsOnTheChangeThatWasLookedAt(t *testing.T) {
	ctx := context.Background()
	for name, act := range map[string]func(d *Dispatcher, ch core.ChangeRef) error{
		"confirm": func(d *Dispatcher, ch core.ChangeRef) error { _, err := d.Confirm(ctx, alice, ch); return err },
		"revert":  func(d *Dispatcher, ch core.ChangeRef) error { _, err := d.Revert(ctx, alice, ch); return err },
		"undo":    func(d *Dispatcher, ch core.ChangeRef) error { _, err := d.Undo(ctx, alice, ch); return err },
		"repair": func(d *Dispatcher, ch core.ChangeRef) error {
			_, err := d.Repair(ctx, alice, ch, core.RepairRequest{})
			return err
		},
		"release": func(d *Dispatcher, ch core.ChangeRef) error { _, err := d.Release(ctx, alice, ch, "gone"); return err },
		"resolve": func(d *Dispatcher, ch core.ChangeRef) error {
			_, err := d.Resolve(ctx, alice, ch, 1, core.ResolveRequest{Resolution: core.ResolutionAccept})
			return err
		},
		"effects":     func(d *Dispatcher, ch core.ChangeRef) error { _, err := d.Effects(ctx, alice, ch); return err },
		"observe":     func(d *Dispatcher, ch core.ChangeRef) error { _, err := d.Observe(ctx, alice, ch, 1); return err },
		"steps":       func(d *Dispatcher, ch core.ChangeRef) error { _, err := d.Steps(ctx, alice, ch); return err },
		"take output": func(d *Dispatcher, ch core.ChangeRef) error { _, err := d.TakeOutput(ctx, alice, ch); return err },
	} {
		t.Run(name, func(t *testing.T) {
			h, d := newDispatcher(t)
			logs := &logRecords{}
			v := h.applyAgent(d, "a", core.ApplyOptions{})
			if _, err := h.db.Writer().Exec("DELETE FROM core_change_index"); err != nil {
				t.Fatal(err)
			}
			h.addHost("h0")
			h.clients.remove(testHost)
			h.clients.Add("h0", holding("h0", v.ID))
			seen, err := d.Change(ctx, alice, v.ID)
			if err != nil || seen.HostID != "h0" {
				t.Fatalf("Change = %+v, %v; want h0 believed while h1 is away", seen, err)
			}
			d.cfg.Log = slog.New(logs)
			agent := &opsAgent{AgentClient: h.rt, view: v}
			h.clients.Add(testHost, agent)
			h.clients.Add("h0", holding("h0"))
			e := wantCode(t, act(d, seen.Ref()), errcode.ChangeAmbiguous)
			if strings.Contains(e.Detail, testHost) {
				t.Errorf("%q names a host that the caller may not know", e.Detail)
			}
			if got := logs.lines(); len(got) != 1 || !strings.HasPrefix(got[0], "WARN") {
				t.Errorf("logs = %q, want one warning", got)
			}
			if got, err := h.rt.Change(ctx, v.ID); err != nil || got.State != core.StatePending || len(agent.recorded()) != 0 {
				t.Errorf("the change of h1 is %s, %v, after %q; want it left alone", got.State, err, agent.recorded())
			}
			other := v.Ref()
			other.Action.Version = 2
			_ = wantCode(t, act(d, other), errcode.ChangeAmbiguous)
			// A pending change stays confirmable while another host is away.
			h.clients.remove("h0")
			if name == "confirm" || name == "revert" {
				if err := act(d, v.Ref()); err != nil {
					t.Errorf("on h1's change: %v", err)
				}
			}
		})
	}
}
