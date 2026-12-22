package monitors

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/agent/api"
	"github.com/darkraise/darkpanel/internal/modules/monitors/check"
	"github.com/darkraise/darkpanel/internal/transport"
)

const (
	loadEnv     = "DARKPANEL_MONITOR_LOAD"
	loadServers = "DARKPANEL_MONITOR_LOAD_SERVERS"

	loadMonitors = 200
	loadSilent   = 20 // of them
	loadInterval = 30 // seconds
	loadTimeout  = 10
	loadTick     = 10
	loadTicks    = 4
	loadLook     = 20 // seconds from a failure to the second look
	loadDown     = 3  // failures in a row, after which there is none
	loadBatches  = 3  // in flight at once
)

// TestLoadServers is the other process of TestTwoHundredMonitors: a website that answers and a port that does not.
func TestLoadServers(t *testing.T) {
	if os.Getenv(loadServers) == "" {
		t.Skip("TestTwoHundredMonitors starts it")
	}
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }))
	s.TLS = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{publicSized(t)}}
	s.StartTLS()
	defer s.Close()
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := silent.Accept()
			if err != nil {
				return
			}
			go func() {
				_, _ = io.Copy(io.Discard, c)
				_ = c.Close()
			}()
		}
	}()
	fmt.Println("servers", s.URL, "https://"+silent.Addr().String())
	_, _ = io.Copy(io.Discard, os.Stdin) // until the test ends
}

// publicSized is a certificate with an intermediate one, of the kinds and sizes that public servers show.
func publicSized(t *testing.T) tls.Certificate {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	tpl := func(n int64, name string, ca bool) *x509.Certificate {
		c := &x509.Certificate{SerialNumber: big.NewInt(n), Subject: pkix.Name{CommonName: name}, NotBefore: time.Now().Add(-time.Hour),
			NotAfter: time.Now().Add(90 * 24 * time.Hour), IsCA: ca, BasicConstraintsValid: true}
		if ca {
			c.KeyUsage = x509.KeyUsageCertSign
		} else {
			c.IPAddresses = []net.IP{net.IPv4(127, 0, 0, 1)}
		}
		return c
	}
	rootKey, err := rsa.GenerateKey(rand.Reader, 2048)
	must(err)
	subKey, err := rsa.GenerateKey(rand.Reader, 2048)
	must(err)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(err)
	root, sub := tpl(1, "root", true), tpl(2, "sub", true)
	subDER, err := x509.CreateCertificate(rand.Reader, sub, root, &subKey.PublicKey, rootKey)
	must(err)
	leafDER, err := x509.CreateCertificate(rand.Reader, tpl(3, "leaf", false), sub, &key.PublicKey, subKey)
	must(err)
	return tls.Certificate{Certificate: [][]byte{leafDER, subDER}, PrivateKey: key}
}

func startLoadServers(t *testing.T) (website, silent string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestLoadServers$") //nolint:gosec // G204: this test binary
	cmd.Env = append(os.Environ(), loadServers+"=1")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Wait()
	})
	lines := bufio.NewScanner(stdout)
	for lines.Scan() {
		if f := strings.Fields(lines.Text()); len(f) == 3 && f[0] == "servers" {
			go func() { _, _ = io.Copy(io.Discard, stdout) }()
			return f[1], f[2]
		}
	}
	t.Fatal("the servers did not start")
	return "", ""
}

// heldStream tells when the caller is done with a stream.
type heldStream struct {
	net.Conn
	done func()
}

func (s heldStream) Close() error {
	s.done()
	return s.Conn.Close()
}

// watched is one of the monitors, as the schedule of the controller keeps it.
type watched struct {
	target   string
	turn     int       // the second of the interval
	due      time.Time // of the check in flight
	sent     int       // the second the last batch with it was sent
	checked  time.Time // when its last check began
	inFlight bool
	failures int
}

// TestTwoHundredMonitors sends the batches that 200 monitors at 30 seconds make due, 20 of them silent, over a real
// session to a real agent: whether one ordinary read for each tick can carry the checks of a host.
func TestTwoHundredMonitors(t *testing.T) {
	if os.Getenv(loadEnv) == "" {
		t.Skipf("set %s=1; it takes 40 s, and its limits mean nothing on a busy machine", loadEnv)
	}
	website, silent := startLoadServers(t)

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	dialled, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	agentEnd, err := transport.AgentSession(dialled)
	if err != nil {
		t.Fatal(err)
	}
	controllerEnd, err := transport.ControllerSession(accepted)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{ReadHeaderTimeout: 10 * time.Second,
		Handler: api.NewHandler(api.Config{Agent: newAgent(t), Log: slog.New(slog.DiscardHandler)})}
	go func() { _ = server.Serve(agentEnd) }()
	defer func() {
		_ = server.Close()
		_ = controllerEnd.Close()
	}()
	var held atomic.Int64
	var streams, streamWait, readWait, live, anon peak
	client := api.NewClient(api.ClientConfig{HostID: "h1", Controller: &api.ControllerHello{Version: "test", ControllerID: "c1"},
		Dial: func(ctx context.Context) (net.Conn, error) {
			asked := time.Now()
			conn, err := controllerEnd.Open(ctx)
			if err != nil {
				return nil, err
			}
			streamWait.see(int64(time.Since(asked)))
			streams.see(held.Add(1))
			return heldStream{conn, sync.OnceFunc(func() { held.Add(-1) })}, nil
		}})

	send := func(list []*watched, at time.Time) ([]check.Result, error) {
		in := check.RunInput{At: at}
		for i, m := range list {
			in.Checks = append(in.Checks, check.Check{ID: fmt.Sprint(i), Kind: check.KindHTTP, Target: m.target, AcceptUntrusted: true, TimeoutSeconds: loadTimeout})
		}
		raw, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		answer, err := client.Read(t.Context(), system, runRef, raw)
		if err != nil {
			return nil, err
		}
		var out check.RunOutput
		return out.Results, json.Unmarshal(answer, &out)
	}
	if _, err := send([]*watched{{target: website}}, time.Now()); err != nil { // what the first check loads once stays
		t.Fatal(err)
	}

	monitors := make([]*watched, loadMonitors)
	for i := range monitors {
		monitors[i] = &watched{target: website + "/", turn: i * 7919 % loadInterval}
		if i < loadSilent {
			monitors[i].target = silent + "/"
		}
	}
	runtime.GC()
	debug.FreeOSMemory()
	time.Sleep(time.Second)
	liveBefore, anonBefore := liveHeap(), anonymous()

	// Meanwhile somebody opens the host's pages, and the memory is looked at.
	stop := make(chan struct{})
	var beside sync.WaitGroup
	beside.Go(func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(100 * time.Millisecond):
				live.see(liveHeap())
				anon.see(anonymous())
			}
		}
	})
	beside.Go(func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(500 * time.Millisecond):
				asked := time.Now()
				if _, err := client.Hello(t.Context()); err != nil {
					t.Errorf("a second reader: %v", err)
				}
				readWait.see(int64(time.Since(asked)))
			}
		}
	})

	type answer struct {
		batch   []*watched
		sent    time.Time
		results []check.Result
		err     error
	}
	answers := make(chan answer)
	start := time.Now()
	second := func(s int) time.Time { return start.Add(time.Duration(s) * time.Second) }
	var late []float64
	var spans [][2]time.Time
	inFlight, mostInFlight := 0, 0
	outcomes := map[string]int{}
	take := func(a answer) {
		inFlight--
		if a.err != nil || len(a.results) != len(a.batch) {
			t.Fatalf("a batch of %d answered %d results and %v", len(a.batch), len(a.results), a.err)
		}
		for i, r := range a.results {
			m := a.batch[i]
			m.inFlight = false
			outcomes[r.Outcome+" "+r.Reason]++
			if r.Outcome == check.Skipped {
				continue
			}
			began := a.sent.Add(time.Duration(r.StartedMs) * time.Millisecond)
			m.checked = began
			late = append(late, began.Sub(m.due).Seconds())
			spans = append(spans, [2]time.Time{began, began.Add(time.Duration(r.Ms) * time.Millisecond)})
			if r.Outcome == check.OK {
				m.failures = 0
			} else {
				m.failures++
			}
		}
	}
	for tick := range loadTicks {
		now := tick * loadTick
		for wake := time.After(time.Until(second(now))); wake != nil; {
			select {
			case a := <-answers:
				take(a)
			case <-wake:
				wake = nil
			}
		}
		var turns, looks []*watched
		for _, m := range monitors {
			turn := m.turn + (now-m.turn)/loadInterval*loadInterval
			switch {
			case m.inFlight:
			case turn <= now && second(turn).After(m.checked):
				m.due, turns = second(turn), append(turns, m)
			case m.failures > 0 && m.failures < loadDown && now >= m.sent+loadLook:
				m.due, looks = second(m.sent+loadLook), append(looks, m)
			}
		}
		for batch := range slices.Chunk(append(turns, looks...), 100) {
			if inFlight == loadBatches {
				break
			}
			inFlight++
			mostInFlight = max(mostInFlight, inFlight)
			for _, m := range batch {
				m.inFlight, m.sent = true, now
			}
			go func() {
				sent := time.Now()
				results, err := send(batch, sent)
				answers <- answer{batch, sent, results, err}
			}()
		}
	}
	for inFlight > 0 {
		take(<-answers)
	}
	close(stop)
	beside.Wait()

	slices.Sort(late)
	quantile := func(q float64) float64 { return late[int(q*float64(len(late)-1))] }
	grown := float64(live.n-liveBefore) / 1e6
	t.Logf("%d monitors at %d s, %d silent: %d checks (%v); late by %.1f s in the median, %.1f s for 95 %%, %.1f s at most; "+
		"%d open and %d batches at once; %d streams held; a second reader waited %v for its stream and %v for its answer at most; "+
		"live heap %.1f MB before and %.1f MB more at most; anonymous memory %.1f MB before and %.1f MB more at most, both ends of the session in one process",
		loadMonitors, loadInterval, loadSilent, len(late), outcomes, quantile(0.5), quantile(0.95), quantile(1),
		mostOpen(spans), mostInFlight, streams.n, time.Duration(streamWait.n).Round(time.Millisecond), time.Duration(readWait.n).Round(time.Millisecond),
		float64(liveBefore)/1e6, grown, float64(anonBefore)/1e6, float64(anon.n-anonBefore)/1e6)
	if quantile(1) > 20 {
		t.Errorf("a check started %.1f s after its second, want 20 s at most", quantile(1))
	}
	if streams.n > 4 {
		t.Errorf("%d streams were held, want 4 at most", streams.n)
	}
	if w := time.Duration(streamWait.n); w > time.Second {
		t.Errorf("a reader waited %v for a stream, want 1 s at most", w)
	}
	if grown > 4 {
		t.Errorf("the live heap grew by %.1f MB, want 4 MB at most", grown)
	}
	if n := outcomes[check.OK+" "] + outcomes[check.Failed+" "+check.Timeout]; n != len(late) || outcomes[check.OK+" "] < loadMonitors-loadSilent {
		t.Errorf("outcomes %v, want the silent ones to time out and all others to pass", outcomes)
	}
}

// peak keeps the highest value it saw.
type peak struct {
	mu sync.Mutex
	n  int64
}

func (p *peak) see(n int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.n = max(p.n, n)
}

// mostOpen is how many of the spans overlap at most.
func mostOpen(spans [][2]time.Time) int {
	most := 0
	for _, a := range spans {
		n := 0
		for _, b := range spans {
			if !b[0].After(a[0]) && b[1].After(a[0]) {
				n++
			}
		}
		most = max(most, n)
	}
	return most
}

// liveHeap is what the last garbage collection found alive.
func liveHeap() int64 {
	s := []metrics.Sample{{Name: "/gc/heap/live:bytes"}}
	metrics.Read(s)
	return int64(s[0].Value.Uint64()) //nolint:gosec // G115: a heap fits in an int64
}

// anonymous is the memory of this process that no file holds.
func anonymous() int64 {
	text, _ := os.ReadFile("/proc/self/status")
	for line := range strings.Lines(string(text)) {
		if rest, ok := strings.CutPrefix(line, "RssAnon:"); ok {
			var kilobytes int64
			_, _ = fmt.Sscan(rest, &kilobytes)
			return kilobytes * 1024
		}
	}
	return 0
}
