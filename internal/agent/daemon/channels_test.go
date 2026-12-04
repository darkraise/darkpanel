package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/agent/api"
	"github.com/darkraise/darkpanel/internal/agent/runtime"
	"github.com/darkraise/darkpanel/internal/agent/wire"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/console"
	"github.com/darkraise/darkpanel/internal/platform"
)

type dlkChParams struct{}

// dlkChModule's channel runs until its context ends.
type dlkChModule struct{}

func (dlkChModule) Manifest() core.Manifest {
	return core.Manifest{ID: "dlkch", Version: 1, DefaultEnabled: true}
}

func (dlkChModule) Channels() []core.ChannelDef {
	return []core.ChannelDef{core.DefineChannel("hold", func(ctx context.Context, _ core.Env, _ dlkChParams, _ core.ChannelConn) error {
		<-ctx.Done()
		return nil
	})}
}

// TestReopenDoesNotWaitForChannels opens a channel through the session's
// guard: a read still answers while it is open, and replacing the runtime
// closes the channel with "agent restarted" without waiting for it.
func TestReopenDoesNotWaitForChannels(t *testing.T) {
	h := newAgentHost(t)
	cfg := h.config()
	reg, err := core.NewRegistry(probeModule{}, dlkChModule{})
	if err != nil {
		t.Fatal(err)
	}
	cfg.Runtime.Registry = reg
	d := &daemon{cfg: cfg, log: cfg.Runtime.Log, clock: cfg.Runtime.Clock}
	ctx := context.Background()
	id := identity{hostID: "01HOST", enrolled: true}
	if err := d.open(ctx, id); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.rt.Close() })
	srv := httptest.NewServer(d.guard(api.NewHandler(api.Config{Agent: d.rt, Log: d.log})))
	t.Cleanup(srv.Close)
	c := api.NewClient(api.ClientConfig{Dial: func(ctx context.Context) (net.Conn, error) {
		var dl net.Dialer
		return dl.DialContext(ctx, "tcp", srv.Listener.Addr().String())
	}})
	rw, err := c.OpenChannel(ctx, core.Principal{Actor: "user:u1", Scope: core.ScopeAdmin}, "dlkch", "hold", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rw.Close() })
	hctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := c.Read(hctx, core.Principal{Actor: "user:u1", Scope: core.ScopeRead}, refProbe, json.RawMessage(`{"name":"a"}`)); err != nil {
		t.Fatalf("a read while a channel is open: %v", err)
	}
	reopened := make(chan error, 1)
	go func() { reopened <- d.reopen(ctx, id) }()
	select {
	case err := <-reopened:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("replacing the runtime waited for the open channel")
	}
	typ, p, err := wire.ReadFrame(rw)
	var closed struct {
		Reason string `json:"reason"`
	}
	_ = json.Unmarshal(p, &closed)
	if err != nil || typ != wire.FrameClose || closed.Reason != "agent restarted" {
		t.Errorf("after the replacement: type %d %s, %v; want the close frame with reason agent restarted", typ, p, err)
	}
}

// endChModule's channel sends on opened as its handler starts and on
// returned as it returns, once its context ended.
type endChModule struct{ opened, returned chan struct{} }

func (endChModule) Manifest() core.Manifest {
	return core.Manifest{ID: "endch", Version: 1, DefaultEnabled: true}
}

func (m endChModule) Channels() []core.ChannelDef {
	return []core.ChannelDef{core.DefineChannel("hold", func(ctx context.Context, _ core.Env, _ dlkChParams, _ core.ChannelConn) error {
		m.opened <- struct{}{}
		<-ctx.Done()
		m.returned <- struct{}{}
		return nil
	})}
}

// sessionUpload posts an upload of size bytes to path over the controller
// session s, reading body; the returned channel gets the answer's status, 0
// when the request failed.
func sessionUpload(t *testing.T, s *agentSession, path string, body io.Reader, size int64) <-chan int {
	t.Helper()
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return s.sess.Open(ctx) }}
	t.Cleanup(tr.CloseIdleConnections)
	req, err := http.NewRequest(http.MethodPost, "http://agent/agent/v1/files/upload?"+url.Values{"path": {path}}.Encode(), body)
	if err != nil {
		t.Fatal(err)
	}
	req.ContentLength = size
	req.Header.Set("Content-Type", "application/octet-stream")
	p, err := json.Marshal(wire.FromPrincipal(core.Principal{Actor: "user:u1", Scope: core.ScopeAdmin, Source: "192.0.2.7"}))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(wire.HeaderPrincipal, string(p))
	answered := make(chan int, 1)
	go func() {
		resp, err := (&http.Client{Transport: tr}).Do(req)
		if err != nil {
			answered <- 0
			return
		}
		_ = resp.Body.Close()
		answered <- resp.StatusCode
	}()
	return answered
}

// TestSessionEndClosesChannels ends the controller session as a revoke
// does while a channel and an upload run over it: the channel's handler
// returns and the upload's request ends. A new enrollment of the same host
// then serves a new session on the same runtime, where a channel and an
// upload open again.
func TestSessionEndClosesChannels(t *testing.T) {
	ctrl := newTestController(t, time.Now().UTC().Truncate(time.Second))
	ctrl.addHost("H1", "pending")
	h := newAgentHost(t)
	ctx := context.Background()
	if _, err := Enroll(ctx, h.layout.Paths.AgentTLSDir, ctrl.token("H1")); err != nil {
		t.Fatal(err)
	}
	ch := endChModule{opened: make(chan struct{}, 2), returned: make(chan struct{}, 2)}
	cfg := h.config()
	reg, err := core.NewRegistry(probeModule{}, ch, console.Module())
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	cfg.Runtime.Registry = reg
	cfg.Runtime.ConsoleFS = platform.NewConsoleFiles(platform.ConsoleFilesConfig{Root: root})
	h.start(cfg)
	if _, err := h.db.Writer().ExecContext(ctx, `INSERT INTO core_meta (key, value) VALUES (?, '1')`,
		runtime.MetaModuleEnabledPrefix+console.ID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "a session", func() bool { return len(ctrl.agentSessions()) == 1 })
	s := ctrl.agentSessions()[0]
	admin := core.Principal{Actor: "user:u1", Scope: core.ScopeAdmin}
	open := func(s *agentSession) io.ReadWriteCloser {
		t.Helper()
		rw, err := sessionClient(ctrl, s).OpenChannel(ctx, admin, "endch", "hold", nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = rw.Close() })
		select {
		case <-ch.opened:
		case <-time.After(5 * time.Second):
			t.Fatal("the channel handler never started")
		}
		return rw
	}
	open(s)
	pr, pw := io.Pipe()
	t.Cleanup(func() { _ = pw.Close() })
	answered := sessionUpload(t, s, "/up", pr, 1<<20)
	go func() { _, _ = pw.Write(make([]byte, 64<<10)) }()
	deadline := time.Now().Add(5 * time.Second)
	for !hasTemp(t, root) {
		if time.Now().After(deadline) {
			t.Fatal("the upload wrote no temporary file")
		}
		time.Sleep(10 * time.Millisecond)
	}

	ctrl.revoke("H1")
	_ = s.sess.Close()
	select {
	case <-ch.returned:
	case <-time.After(5 * time.Second):
		t.Fatal("the channel handler did not return when the session ended")
	}
	deadline = time.Now().Add(5 * time.Second)
	for hasTemp(t, root) {
		if time.Now().After(deadline) {
			t.Fatal("the upload did not end with the session")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// The client's transport waits for its body writer; let it end.
	_ = pw.Close()
	select {
	case status := <-answered:
		if status == http.StatusOK {
			t.Error("the upload the session end cut short answered 200")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the upload's request did not end")
	}

	if _, err := Enroll(ctx, h.layout.Paths.AgentTLSDir, ctrl.token("H1")); err != nil {
		t.Fatal(err)
	}
	h.waitClock("a session after the new enrollment", func() bool { return len(ctrl.agentSessions()) == 2 })
	s = ctrl.agentSessions()[1]
	open(s)
	body := []byte("after the new enrollment")
	select {
	case status := <-sessionUpload(t, s, "/again", bytes.NewReader(body), int64(len(body))):
		if status != http.StatusOK {
			t.Errorf("an upload over the new session answered %d, want 200", status)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("an upload over the new session did not end")
	}
	got, err := os.ReadFile(filepath.Join(root, "again")) //nolint:gosec // G304: a path below the test's temporary root
	if err != nil || !bytes.Equal(got, body) {
		t.Errorf("the uploaded file = %q, %v; want %q", got, err, body)
	}
}
