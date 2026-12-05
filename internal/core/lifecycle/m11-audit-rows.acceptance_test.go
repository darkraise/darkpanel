package lifecycle

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/schema"
	"github.com/darkraise/darkpanel/internal/core/store"
)

// arSealer fails its next Seal once armed.
type arSealer struct {
	coretest.Sealer
	armed *atomic.Bool
}

func (s arSealer) Seal(ad string, plain []byte) ([]byte, error) {
	if s.armed.CompareAndSwap(true, false) {
		return nil, errors.New("seal failed on purpose")
	}
	return s.Sealer.Seal(ad, plain)
}

type arLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *arLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *arLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

func TestA8_ASealFailureWhileErasingIsLoggedAtErrorAndThePurgeGoesOn(t *testing.T) {
	ctx := context.Background()
	db := openDB(t, store.SideAgent)
	logs := &arLog{}
	reg, err := core.NewRegistry(eraModule{})
	if err != nil {
		t.Fatal(err)
	}
	clock := coretest.NewFakeClock(time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC))
	armed := &atomic.Bool{}
	eng, err := New(Config{
		Side: core.SideAgent, Registry: reg, Validator: coretest.Validator{}, Redact: schema.Redact,
		Journal: NewAgentJournal(db),
		Base: core.Env{DB: db, Sealer: arSealer{armed: armed}, Clock: clock, HostID: testHost,
			Log: slog.New(slog.NewTextHandler(logs, nil))},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(eng.Close)
	alice := core.Principal{Actor: "user:alice", UserID: "alice", Scope: core.ScopeAdmin, Source: "test"}

	var ids []string
	for _, name := range []string{"one", "two", "three"} {
		in := `{"name":"` + name + `","password":"hunter2","token":"tok-1"}`
		v, err := eng.Plan(ctx, alice, core.ActionRef{Name: "era.pass.set", Version: 1}, json.RawMessage(in), core.PlanOptions{})
		if err != nil {
			t.Fatal(err)
		}
		now := formatTime(clock.Now())
		if _, err := db.Writer().Exec(`INSERT INTO core_changes (id, plan_id, host_id, action, version, class,
			compensated_by, actor, state, input_json, created_at, updated_at)
			VALUES (?, ?, ?, 'era.pass.set', 1, 'compensable', '', 'user:alice', ?, '{}', ?, ?)`,
			"C-"+name, v.PlanID, testHost, core.StateNeedsRepair, now, now); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, v.PlanID)
	}
	clock.Advance(PlanTTL + time.Second)
	armed.Store(true)
	_ = eng.Purge(ctx)

	if !strings.Contains(logs.String(), "level=ERROR") {
		t.Errorf("no Error line after a seal failure:\n%s", logs.String())
	}
	kept, erased := 0, 0
	for _, id := range ids {
		var ct []byte
		if err := db.Read().QueryRow("SELECT input_ct FROM core_plans WHERE id = ?", id).Scan(&ct); err != nil {
			t.Fatalf("plan %s: %v", id, err)
		}
		plain, err := coretest.Sealer{}.Open(planInputAD(id), ct)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(plain), "hunter2") {
			kept++
		} else {
			erased++
		}
	}
	if kept != 1 || erased != 2 {
		t.Errorf("after one seal failure %d plans kept their password and %d lost it; want 1 and 2", kept, erased)
	}
}
