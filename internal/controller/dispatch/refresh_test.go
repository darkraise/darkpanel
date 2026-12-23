package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	agentapi "github.com/darkraise/darkpanel/internal/agent/api"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

var refSlowFetch = core.ActionRef{Name: "slow.cache.fetch", Version: 1}

// slowModule has a refreshing read that works until its time is over and then
// records that, as a fetch from a server that never answers does. For a caller
// that went away it records nothing.
type slowModule struct {
	hang     chan struct{} // when set, the read does not end before it closes
	noResult bool          // the read only fails with its context's error
}

type slowOut struct {
	Ended string `json:"ended"`
}

func (m slowModule) Read(ctx context.Context, env core.Env, _ struct{}) (slowOut, error) {
	<-ctx.Done()
	if m.hang != nil {
		<-m.hang
	}
	if m.noResult || !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return slowOut{}, ctx.Err()
	}
	_, err := env.DB.Writer().ExecContext(context.WithoutCancel(ctx), "INSERT INTO slow_cache (ended) VALUES ('timeout')")
	return slowOut{Ended: "timeout"}, err
}

func (m slowModule) Manifest() core.Manifest {
	return core.Manifest{ID: "slow", Version: 1, DefaultEnabled: true,
		Actions: []core.ActionDef{core.DefineRead(core.ActionSpec{Name: refSlowFetch.Name, Version: 1, Side: core.SideAgent,
			MinScope: core.ScopeOperate, Refreshes: true, ApplyTimeout: 200 * time.Millisecond}, m)},
		Migrations: map[core.Side]fs.FS{core.SideAgent: fstest.MapFS{
			"0001_slow.sql": {Data: []byte("CREATE TABLE slow_cache (ended TEXT NOT NULL) STRICT;")},
		}},
	}
}

// slowHost is a dispatcher whose host serves m over the agent API, where the
// host cannot tell a caller that gave up from one that went away.
func slowHost(t *testing.T, m slowModule) (*harness, *Dispatcher) {
	t.Helper()
	h := newHarnessWith(t, m)
	srv := httptest.NewServer(agentapi.NewHandler(agentapi.Config{Agent: h.rt, Log: slog.New(slog.DiscardHandler)}))
	t.Cleanup(srv.Close)
	dial := func(ctx context.Context) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", srv.Listener.Addr().String())
	}
	h.clients.Add(testHost, agentapi.NewClient(agentapi.ClientConfig{Dial: dial,
		Controller: &agentapi.ControllerHello{Version: "test", ControllerID: "c1"}}))
	d, err := New(h.config(&coretest.MemAudit{}))
	if err != nil {
		t.Fatal(err)
	}
	return h, d
}

// A host that ends a refreshing read because its time is over says so, and is
// still heard.
func TestRefreshingReadThatRunsOutOfTimeIsAnswered(t *testing.T) {
	h, d := slowHost(t, slowModule{})
	operator := core.Principal{Actor: "user:olga", UserID: "olga", Scope: core.ScopeOperate}
	out, err := d.Read(context.Background(), operator, testHost, refSlowFetch, json.RawMessage(`{}`))
	if err != nil || string(out) != `{"ended":"timeout"}` {
		t.Errorf("read = %s, %v; want the host's own answer that its time was over", out, err)
	}
	var n int
	if err := h.agentDB.Read().QueryRow("SELECT count(*) FROM slow_cache").Scan(&n); err != nil || n != 1 {
		t.Errorf("the host recorded %d reads that ran out of time (%v), want 1", n, err)
	}
}

// A read that has no result of its own for that fails for that reason.
func TestRefreshingReadThatFailsAtItsLimit(t *testing.T) {
	_, d := slowHost(t, slowModule{noResult: true})
	operator := core.Principal{Actor: "user:olga", UserID: "olga", Scope: core.ScopeOperate}
	_, err := d.Read(context.Background(), operator, testHost, refSlowFetch, json.RawMessage(`{}`))
	_ = wantCode(t, err, errcode.DeadlineExceeded)
}

// A host that does not end the read itself is given up a little later.
func TestRefreshingReadOfAHostThatNeverAnswers(t *testing.T) {
	defer func(d time.Duration) { refreshMargin = d }(refreshMargin)
	refreshMargin = 100 * time.Millisecond
	m := slowModule{hang: make(chan struct{})}
	_, d := slowHost(t, m)
	t.Cleanup(func() { close(m.hang) })
	operator := core.Principal{Actor: "user:olga", UserID: "olga", Scope: core.ScopeOperate}
	_, err := d.Read(context.Background(), operator, testHost, refSlowFetch, json.RawMessage(`{}`))
	if e := wantCode(t, err, errcode.DeadlineExceeded); !strings.Contains(e.Detail, "host h1 did not answer within 300ms") {
		t.Errorf("detail %q does not say which host did not answer, and for how long", e.Detail)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := d.Read(ctx, operator, testHost, refSlowFetch, json.RawMessage(`{}`)); errcode.From(err).Code == errcode.DeadlineExceeded {
		t.Errorf("a caller that left is told %v, as if the host had been slow", err)
	}
}
