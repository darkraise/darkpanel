package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/agent/wire"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/console"
	"github.com/darkraise/darkpanel/internal/platform"
)

// arChModule has one channel whose handler signals when it starts and when
// it returns.
type arChModule struct{ opened, returned chan struct{} }

func (arChModule) Manifest() core.Manifest {
	return core.Manifest{ID: "arch", Version: 1, DefaultEnabled: true}
}

func (m arChModule) Channels() []core.ChannelDef {
	return []core.ChannelDef{core.DefineChannel("hold", func(ctx context.Context, _ core.Env, _ struct{}, _ core.ChannelConn) error {
		m.opened <- struct{}{}
		<-ctx.Done()
		m.returned <- struct{}{}
		return nil
	})}
}

func arUpload(t *testing.T, s *agentSession, dest string, body io.Reader, size int64) <-chan int {
	t.Helper()
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return s.sess.Open(ctx) }}
	t.Cleanup(tr.CloseIdleConnections)
	req, err := http.NewRequest(http.MethodPost, "http://agent/agent/v1/files/upload?"+url.Values{"path": {dest}}.Encode(), body)
	if err != nil {
		t.Fatal(err)
	}
	req.ContentLength = size
	req.Header.Set("Content-Type", "application/octet-stream")
	p, _ := json.Marshal(wire.FromPrincipal(core.Principal{Actor: "user:u1", Scope: core.ScopeAdmin, Source: "192.0.2.7"}))
	req.Header.Set(wire.HeaderPrincipal, string(p))
	status := make(chan int, 1)
	go func() {
		resp, err := (&http.Client{Transport: tr}).Do(req)
		if err != nil {
			status <- 0
			return
		}
		_ = resp.Body.Close()
		status <- resp.StatusCode
	}()
	return status
}

func arHasTemp(t *testing.T, dir string) bool {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), platform.TempPrefix) {
			return true
		}
	}
	return false
}

func TestA24_ASessionEndClosesItsChannelsAndUploadsAndTheNextEnrollmentWorks(t *testing.T) {
	ctrl := newTestController(t, time.Now().UTC().Truncate(time.Second))
	ctrl.addHost("H1", "pending")
	h := newAgentHost(t)
	ctx := context.Background()
	if _, err := Enroll(ctx, h.layout.Paths.AgentTLSDir, ctrl.token("H1")); err != nil {
		t.Fatal(err)
	}
	mod := arChModule{opened: make(chan struct{}, 4), returned: make(chan struct{}, 4)}
	cfg := h.config()
	reg, err := core.NewRegistry(probeModule{}, mod, console.Module())
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	cfg.Runtime.Registry = reg
	cfg.Runtime.ConsoleFS = platform.NewConsoleFiles(platform.ConsoleFilesConfig{Root: root})
	h.start(cfg)
	waitFor(t, "a session", func() bool { return len(ctrl.agentSessions()) == 1 })
	first := ctrl.agentSessions()[0]
	if err := sessionClient(ctrl, first).SetModuleEnabled(ctx, console.ID, true); err != nil {
		t.Fatal(err)
	}
	admin := core.Principal{Actor: "user:u1", Scope: core.ScopeAdmin}
	openChannel := func(s *agentSession) {
		t.Helper()
		rw, err := sessionClient(ctrl, s).OpenChannel(ctx, admin, "arch", "hold", nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = rw.Close() })
		select {
		case <-mod.opened:
		case <-time.After(5 * time.Second):
			t.Fatal("the channel handler never started")
		}
	}
	openChannel(first)
	pr, pw := io.Pipe()
	t.Cleanup(func() { _ = pw.Close() })
	status := arUpload(t, first, "/held", pr, 1<<20)
	go func() { _, _ = pw.Write(make([]byte, 64<<10)) }()
	waitFor(t, "the upload's temporary file", func() bool { return arHasTemp(t, root) })

	ctrl.revoke("H1")
	_ = first.sess.Close()
	select {
	case <-mod.returned:
	case <-time.After(5 * time.Second):
		t.Fatal("the channel's handler did not return within 5 s of the session's end")
	}
	deadline := time.Now().Add(5 * time.Second)
	for arHasTemp(t, root) {
		if time.Now().After(deadline) {
			t.Fatal("the upload was still running 5 s after the session's end")
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = pw.Close()
	select {
	case st := <-status:
		if st == http.StatusOK {
			t.Error("the upload the session's end cut short answered 200")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the upload's request did not end")
	}
	if entries, _ := os.ReadDir(root); len(entries) != 0 {
		t.Errorf("the cut-short upload left %d entries in its destination", len(entries))
	}

	if _, err := Enroll(ctx, h.layout.Paths.AgentTLSDir, ctrl.token("H1")); err != nil {
		t.Fatal(err)
	}
	h.waitClock("a session after the new enrollment", func() bool { return len(ctrl.agentSessions()) == 2 })
	second := ctrl.agentSessions()[1]
	openChannel(second)
	body := []byte("after the new enrollment")
	select {
	case st := <-arUpload(t, second, "/again", bytes.NewReader(body), int64(len(body))):
		if st != http.StatusOK {
			t.Errorf("an upload over the new session answered %d, want 200", st)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("an upload over the new session did not end")
	}
	if got, err := os.ReadFile(filepath.Join(root, "again")); err != nil || !bytes.Equal(got, body) { //nolint:gosec // G304: below the test's temporary root
		t.Errorf("the uploaded file = %q, %v; want %q", got, err, body)
	}
	if hello := h.hello(); hello.HostID != "H1" {
		t.Errorf("the runtime serves host %q after the re-enrolment, want H1", hello.HostID)
	}
}
