package dispatch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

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
	indexed := func(id string) {
		t.Helper()
		if n := h.count("SELECT count(*) FROM core_change_index WHERE change_id = ? AND host_id = ?", id, testHost); n != 1 {
			t.Errorf("index rows of %s on h1 = %d, want 1", id, n)
		}
	}
	unindex()
	got, err := d.Change(ctx, alice, first.ID)
	if err != nil || got.ID != first.ID || got.HostID != testHost || got.State != core.StatePending {
		t.Fatalf("Change = %+v, %v; want the pending change on h1", got, err)
	}
	indexed(first.ID)
	unindex()
	if v, err := d.Confirm(ctx, bob, first.ID); err != nil || v.State != core.StateConfirmed {
		t.Errorf("Confirm = %+v, %v", v, err)
	}
	indexed(first.ID)
	second := h.applyAgent(d, "b", core.ApplyOptions{})
	unindex()
	if v, err := d.Revert(ctx, bob, second.ID); err != nil || v.State != core.StateReverted {
		t.Errorf("Revert = %+v, %v", v, err)
	}
	indexed(second.ID)
	_, err = d.Change(ctx, alice, "01UNKNOWN")
	_ = wantCode(t, err, errcode.ChangeNotFound)
}

func TestChangeLookupAcceptsOnlyTheHostAsked(t *testing.T) {
	h, d := newDispatcher(t)
	ctx := context.Background()
	answer := func(_ context.Context, id string) (core.ChangeView, error) {
		return core.ChangeView{ID: id, HostID: "h2", Action: refSet.Name, Version: 1}, nil
	}
	h.clients.Add(testHost, &coretest.FakeAgent{HelloFunc: h.rt.Hello,
		ChangeFunc: func(ctx context.Context, id string) (core.ChangeView, error) { return answer(ctx, id) }})
	_, err := d.Change(ctx, alice, "01OTHER")
	_ = wantCode(t, err, errcode.ChangeNotFound)
	if n := h.count("SELECT count(*) FROM core_change_index"); n != 0 {
		t.Errorf("index rows = %d, want none for a view of another host", n)
	}
	answer = func(context.Context, string) (core.ChangeView, error) {
		return core.ChangeView{}, errors.New("agent unreachable")
	}
	_, err = d.Change(ctx, alice, "01OTHER")
	var coded *errcode.Error
	if err == nil || errors.As(err, &coded) || !strings.Contains(err.Error(), "agent unreachable") {
		t.Errorf("Change = %v, want the host's plain error", err)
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
	v, err := d.Confirm(ctx, bob, first.ID)
	if err != nil || v.ID != first.ID || v.State != core.StateConfirmed {
		t.Fatalf("Confirm = %+v, %v", v, err)
	}
	second := h.applyAgent(d, "b", core.ApplyOptions{})
	if v, err = d.Revert(ctx, bob, second.ID); err != nil || v.ID != second.ID || v.State != core.StateReverted {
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
	_, err = d.Confirm(ctx, bob, first.ID)
	_ = wantCode(t, err, errcode.ChangeNotPending)
	ctl := h.applyCtl(d, "x")
	_, err = d.Revert(ctx, bob, ctl.ID)
	_ = wantCode(t, err, errcode.ChangeNotPending)
	_, err = d.Revert(ctx, bob, "01UNKNOWN")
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
	lists := func(v core.ChangeView) changes {
		return func(context.Context, core.ChangeFilter) ([]core.ChangeView, error) { return []core.ChangeView{v}, nil }
	}
	for name, c := range map[string]struct {
		changes changes
		says    string
	}{
		"an error": {func(context.Context, core.ChangeFilter) ([]core.ChangeView, error) {
			return nil, errors.New("disk I/O error")
		}, "disk I/O error"},
		"of another host":       {lists(core.ChangeView{ID: "01A", HostID: testHost}), "answered for host " + testHost},
		"none below the cursor": {lists(core.ChangeView{ID: "09Z", HostID: "h0"}), "at or above cursor 02"},
		"late": {func(ctx context.Context, _ core.ChangeFilter) ([]core.ChangeView, error) {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(4 * hostAnswer):
				return []core.ChangeView{{ID: "00Z", HostID: "h0"}}, nil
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
				ChangeFunc: func(ctx context.Context, _ string) (core.ChangeView, error) {
					vs, err := c.changes(ctx, core.ChangeFilter{})
					return append(vs, core.ChangeView{})[0], err
				},
			})
			page, err := d.Changes(ctx, alice, core.ChangeFilter{Before: "02"})
			if err != nil || !reflect.DeepEqual(ids(page.Changes), []string{v.ID}) || !reflect.DeepEqual(page.Missing, []string{"h0"}) {
				t.Errorf("Changes = %v without %v, %v; want h1's change, and h0 named", ids(page.Changes), page.Missing, err)
			}
			// Whoever asks for this host alone waits for it.
			if _, err := d.Changes(ctx, alice, core.ChangeFilter{HostID: "h0", Before: "02"}); (err == nil) != (c.says == "") || err != nil && !strings.Contains(err.Error(), c.says) {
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
	if _, err := h.db.Writer().Exec("DELETE FROM core_change_index"); err != nil {
		t.Fatal(err)
	}
	_, err = d.Change(ctx, alice, v.ID)
	_ = wantCode(t, err, errcode.ChangeNotFound)
	if n := h.count("SELECT count(*) FROM core_change_index"); n != 0 {
		t.Errorf("index rows = %d, want none for a view of another change", n)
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
			ChangeFunc: func(context.Context, string) (core.ChangeView, error) {
				asked.Done()
				asked.Wait()
				return core.ChangeView{}, errcode.New(errcode.ChangeNotFound, "none")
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
