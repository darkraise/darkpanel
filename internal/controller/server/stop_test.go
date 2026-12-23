package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/controller/rollout"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/ext"
	"github.com/darkraise/darkpanel/internal/update"
)

// soon is how long a shutdown may take that has only to wait for requests.
const soon = RequestGrace + requestEnd

// cutOff is what a request on /wait answers.
const cutOff = "cut off"

// stopWork is a contribution with work under way: requests on /wait last until
// their context ends, requests on /deaf and the service until release closes.
type stopWork struct {
	deps    ext.Deps
	entered chan string // receives the path of each request
	serving chan struct{}
	release chan struct{}
	service func(ctx context.Context) error
}

func newStopWork(t *testing.T) *stopWork {
	w := &stopWork{entered: make(chan string, 16), serving: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(func() { close(w.release) })
	return w
}

func (w *stopWork) Controller(deps ext.Deps) ([]ext.Route, []ext.Service, error) {
	w.deps = deps
	wait := http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		w.entered <- r.URL.Path
		<-r.Context().Done()
		_, _ = io.WriteString(rw, cutOff)
	})
	deaf := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		// It is in the middle of the database, too.
		if rows, err := deps.DB.Read().QueryContext(context.Background(), "SELECT id FROM core_hosts"); err == nil {
			defer func() { _ = rows.Close() }()
			rows.Next()
		}
		w.entered <- r.URL.Path
		<-w.release
	})
	routes := []ext.Route{
		{Surface: ext.SurfaceWeb, Method: http.MethodGet, Path: "/api/v1/test/wait", Summary: "Wait", Scope: core.ScopeRead, Handler: wait},
		{Surface: ext.SurfaceWeb, Method: http.MethodGet, Path: "/api/v1/test/deaf", Summary: "Wait on", Scope: core.ScopeRead, Handler: deaf},
		{Surface: ext.SurfaceSocket, Method: http.MethodGet, Path: "/api/v1/controller/test-wait", Summary: "Wait", Handler: wait},
	}
	return routes, []ext.Service{{Name: "test.work", Run: func(ctx context.Context) error {
		close(w.serving)
		return w.service(ctx)
	}}}, nil
}

// asked starts a GET of url with c and returns its answer once there is one.
func (w *stopWork) asked(t *testing.T, c *http.Client, url, token, client string) <-chan string {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if client != "" {
		req.Header.Set(core.ClientHeaderNPM, client)
		req.Header.Set("X-Forwarded-Proto", "https")
	}
	answer := make(chan string, 1)
	go func() {
		resp, err := c.Do(req)
		if err != nil {
			answer <- "error: " + err.Error()
			return
		}
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(resp.Body)
		answer <- string(body)
	}()
	select {
	case <-w.entered:
	case got := <-answer:
		t.Fatalf("GET %s answered %q before it ran", url, got)
	case <-time.After(10 * time.Second):
		t.Fatalf("GET %s did not reach its handler", url)
	}
	return answer
}

// stopped shuts s down and returns how long that took and its error.
func stopped(t *testing.T, s *Server) (time.Duration, error) {
	t.Helper()
	began := time.Now()
	done := make(chan error, 1)
	go func() { done <- s.Shutdown(context.Background()) }()
	select {
	case err := <-done:
		return time.Since(began), err
	case <-time.After(2 * time.Minute):
		t.Fatal("the server did not stop")
		return 0, nil
	}
}

// TestStopEndsWhatRuns: a request, on a network listener, a runtime listener
// or the socket, may go on for RequestGrace and is then ended with an answer;
// a service is ended at once.
func TestStopEndsWhatRuns(t *testing.T) {
	opts := testOptions(t)
	work := newStopWork(t)
	serviceEnded := make(chan struct{})
	work.service = func(ctx context.Context) error {
		<-ctx.Done()
		close(serviceEnded)
		return ctx.Err()
	}
	opts.Contributors = []ext.Controller{work}
	s, err := Start(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	spec := core.ListenerSpec{Addr: netip.MustParseAddrPort("127.0.0.1:9443"), AllowedPeer: netip.MustParseAddr("127.0.0.1"),
		ClientHeader: core.ClientHeaderNPM, PublicHost: "panel.example.com", ChangeID: "01STOPENDSWHATRUNS0000000"}
	if _, err := work.deps.Listeners.Open(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	exposed, _ := s.runtimeListeners.Addrs()
	token := asAdminToken(t, s, opts.Clock.(*coretest.FakeClock))
	tls := asWebCAClient(t, s)
	plainClient := &http.Client{}
	answers := map[string]<-chan string{
		"network": work.asked(t, plainClient, baseURL(t, s)+"/api/v1/test/wait", token, ""),
		"runtime": work.asked(t, tls, "https://"+exposed[0].String()+"/api/v1/test/wait", token, "203.0.113.9"),
		"socket":  work.asked(t, socketClient(s.SocketPath()), "http://controller/api/v1/controller/test-wait", "", ""),
	}

	xcWait(t, work.serving, "the service")
	took, err := stopped(t, s)
	if err != nil {
		t.Errorf("stop = %v; requests it cut off are no failure", err)
	}
	if took < RequestGrace || took > soon+time.Second {
		t.Errorf("stop took %v with requests running, want about %v", took, RequestGrace)
	}
	select {
	case <-serviceEnded:
	default:
		t.Error("the service still runs after stop")
	}
	for name, answer := range answers {
		if got := <-answer; got != cutOff {
			t.Errorf("the %s listener's request got %q, want its context ended and its answer sent", name, got)
		}
	}
}

// TestStopGivesUpOnWhatIgnoresIt: a request and a service that do not end when
// they are asked to cannot keep the controller either. They may still act, so
// the lock stays until the process is gone.
func TestStopGivesUpOnWhatIgnoresIt(t *testing.T) {
	opts := testOptions(t)
	logs := &lockedBuffer{}
	opts.Log = slog.New(slog.NewTextHandler(logs, nil))
	work := newStopWork(t)
	work.service = func(context.Context) error {
		<-work.release
		return nil
	}
	opts.Contributors = []ext.Controller{work}
	s, err := Start(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	token := readToken(t, s, opts.Clock.(*coretest.FakeClock))
	work.asked(t, &http.Client{}, baseURL(t, s)+"/api/v1/test/deaf", token, "")

	xcWait(t, work.serving, "the service")
	took, err := stopped(t, s)
	if err != nil {
		t.Errorf("stop = %v, want nil: the process is asked to end and does", err)
	}
	if took > ShutdownTimeout {
		t.Errorf("stop took %v, more than %v", took, ShutdownTimeout)
	}
	for _, step := range []string{"controller services", "listeners"} {
		if !regexp.MustCompile(`level=WARN msg="server: [^"]*cut off[^"]*" step="?` + step).MatchString(logs.String()) {
			t.Errorf("the log does not say that %q was cut off:\n%s", step, logs)
		}
	}
	if err := s.controllerDB.Read().PingContext(context.Background()); err == nil {
		t.Error("the controller database is still open")
	}
	opts.Contributors = nil
	if _, err := Start(context.Background(), opts); err == nil || !strings.Contains(err.Error(), "another darkpanel serve holds") {
		t.Errorf("Start while a request of the stopped server still runs: %v, want the lock refusal", err)
	}
}

// silentHost is a host that answers what its script does and nothing else: any
// other call it takes and never comes back from.
type silentHost struct {
	mu    sync.Mutex
	asked map[string]bool
	never chan struct{}
	plans map[string]int // how many plans of an action it still answers
	// firewall is its firewall's status, "" for no answer.
	firewall string
}

func (h *silentHost) plan(host string, ref core.ActionRef) (core.PlanView, error) {
	h.mu.Lock()
	n := h.plans[ref.Name]
	h.plans[ref.Name]--
	h.mu.Unlock()
	if n <= 0 {
		return core.PlanView{}, h.hang("plan " + ref.Name)
	}
	return core.PlanView{PlanID: fmt.Sprintf("plan-%d", n), HostID: host, Action: ref.Name, Version: ref.Version, ExpiresAt: t0.AddDate(1, 0, 0)}, nil
}

func (h *silentHost) hang(what string) error {
	h.mu.Lock()
	h.asked[what] = true
	h.mu.Unlock()
	<-h.never
	return errors.New("the test is over")
}

func (h *silentHost) has(what ...string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return !slices.ContainsFunc(what, func(w string) bool { return !h.asked[w] })
}

func (h *silentHost) list() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Sorted(maps.Keys(h.asked))
}

// connectSilentHost connects a host that says hello and lists a stack and a
// Compose project whose automatic changes are due.
func connectSilentHost(e *e2e, id string) *silentHost {
	h := &silentHost{asked: map[string]bool{}, plans: map[string]int{}, never: make(chan struct{})}
	e.t.Cleanup(func() { close(h.never) })
	m12Host(e, id, &m12Restic{made: map[string]bool{}}, func(a *coretest.FakeAgent) {
		hello := a.HelloFunc
		a.HelloFunc = func(ctx context.Context) (core.AgentHello, error) {
			v, err := hello(ctx)
			v.Modules = nil
			for _, m := range e.s.Registry().Modules() {
				v.Modules = append(v.Modules, core.ModuleStatus{ID: m.ID, Version: m.Version, Available: true})
			}
			return v, err
		}
		a.AvailabilityFunc = func(context.Context, string) (core.ModuleAvailability, error) {
			return core.ModuleAvailability{}, errcode.New(errcode.NotFound, "no such route")
		}
		a.ReadFunc = func(_ context.Context, _ core.Principal, ref core.ActionRef, _ json.RawMessage) (json.RawMessage, error) {
			switch ref.Name {
			case "stacks.stack.list":
				return json.RawMessage(`{"stacks":[{"name":"web","pollMinutes":1,"autoDue":true,"head":"` + strings.Repeat("a", 40) + `"}]}`), nil
			case "docker.images.updates":
				return json.RawMessage(`{"projects":[{"project":"shop","owner":"docker","target":"shop","windowOpen":true,"updateDue":true,"digest":"sha256:` +
					strings.Repeat("b", 64) + `"}]}`), nil
			}
			return nil, h.hang("read " + ref.Name)
		}
		a.PlanFunc = func(_ context.Context, _ core.Principal, ref core.ActionRef, _ json.RawMessage, _ core.PlanOptions) (core.PlanView, error) {
			return h.plan(id, ref)
		}
		a.JournalFunc = func(context.Context, int64, int) ([]core.JournalEntry, error) { return nil, h.hang("journal") }
		a.ResourceFunc = func(_ context.Context, _ core.Principal, name string) (json.RawMessage, error) {
			if name == "firewall.status" && h.firewall != "" {
				return json.RawMessage(h.firewall), nil
			}
			return nil, h.hang("resource " + name)
		}
	})
	return h
}

// TestStopWithAHostThatNeverAnswers: whatever the controller asks of a host may
// be under way when it is asked to stop, and the host holds none of it up.
func TestStopWithAHostThatNeverAnswers(t *testing.T) {
	e, _ := qaStartOpts(t)
	const host = "01SILENTHOST00000000000000"
	h := connectSilentHost(e, host)
	if err := e.s.controllerDB.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := rollout.Create(context.Background(), tx, rollout.CreateParams{
			Input:             core.RolloutInput{Hosts: []string{host}, Version: "0.2.0", Channel: core.ChannelStable},
			ControllerVersion: "0.2.0", Now: e.clock.Now(),
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// A pass runs in the goroutine that moves the clock, so each step has its own.
	eventually(t, "every service at work on the host", func() { go e.clock.Advance(5 * time.Second) }, func() bool {
		return h.has("journal", "read stacks.stack.fetch", "plan stacks.stack.deploy", "plan docker.compose.update",
			"read metrics.samples.get", "read backups.run.list", "plan "+update.ActionApply)
	})
	answers := make(chan reply, 2)
	go func() { answers <- e.do("GET", "/api/v1/hosts/"+host+"/resources/hostinfo/summary", nil, e.admin()) }()
	go func() {
		answers <- e.do("POST", "/api/v1/hosts/"+host+"/actions/stacks.stack.fetch/v1/read",
			map[string]any{"input": map[string]any{"name": "web"}}, e.admin())
	}()
	eventually(t, "a request at the host", nil, func() bool { return h.has("resource hostinfo.summary") })

	took, err := stopped(t, e.s)
	if err != nil {
		t.Errorf("stop = %v", err)
	}
	if took > soon+time.Second {
		t.Errorf("stop took %v while the host had %v to answer, want about %v", took, h.list(), RequestGrace)
	}
	if out := qaLog(t); strings.Contains(out, "cut off what") {
		t.Errorf("a step had to be given up:\n%s", out)
	}
	for range 2 {
		if r := <-answers; r.status != http.StatusServiceUnavailable || r.problemCode() != errcode.Unavailable {
			t.Errorf("a request that was cut off got %d %s, want 503 unavailable", r.status, r.body)
		}
	}
}

// TestStopLeavesAChangeToTheNextStart: a change of several steps that waits for a
// host when the controller stops is taken up by the next start, as after a power
// cut. The lost call is no failure of the step.
func TestStopLeavesAChangeToTheNextStart(t *testing.T) {
	e, opts := qaStartOpts(t)
	const host = "01SILENTHOST00000000000000"
	h := connectSilentHost(e, host)
	h.firewall = `{"active":false}`
	// The plan and the apply of the whole change ask for its step's plan too.
	h.plans["system.docker.engine-install"] = 2
	in := map[string]any{"input": map[string]any{"hostId": host, "firewallIntegration": false}}
	var plan struct{ PlanID string }
	e.want(e.do("POST", "/api/v1/actions/system.docker.install/v1/plan", in, e.admin()), 200, &plan)
	var ch change
	r := e.do("POST", "/api/v1/actions/system.docker.install/v1/apply", map[string]any{"planId": plan.PlanID}, e.admin())
	if err := json.Unmarshal(r.body, &ch); err != nil || ch.ID == "" {
		t.Fatalf("apply: %d %s", r.status, r.body)
	}
	eventually(t, "the host asked for the plan of the second step", nil, func() bool { return h.has("plan system.docker.engine-install") })
	// The ingester may still have to store what it read when the sessions close.
	sessions := slices.IndexFunc(e.s.closers, func(c closer) bool { return c.name == "agent sessions" })
	e.s.closers = slices.Insert(e.s.closers, sessions, closer{"slow step", func(context.Context) error {
		time.Sleep(300 * time.Millisecond)
		return nil
	}})

	if took, err := stopped(t, e.s); err != nil || took > soon {
		t.Errorf("stop took %v: %v", took, err)
	}
	e.s = start(t, opts)
	e.url = baseURL(t, e.s)
	var after struct {
		State string
		Error struct{ Message string }
	}
	eventually(t, "the change taken up after the restart", func() { e.clock.Advance(5 * time.Second) }, func() bool {
		e.want(e.do("GET", "/api/v1/changes/"+ch.ID, nil, e.admin()), 200, &after)
		return after.State != core.StateApplying
	})
	if after.State != core.StateFailed || !strings.Contains(after.Error.Message, "the controller restarted before the step was applied") {
		t.Errorf("after the restart the change is %+v, want it failed because the controller restarted", after)
	}
}

// TestStopGivesAChangeOfItsOwnTime: a change that the controller makes itself goes
// on after the requests ended, since the host or provider it waits for may only be
// slow. One that is late is cut off, and its record says that the stop did it.
func TestStopGivesAChangeOfItsOwnTime(t *testing.T) {
	for _, c := range []struct {
		name    string
		answers bool
		state   string
		err     string
	}{
		{"the host answers", true, core.StateCompleted, ""},
		{"the host stays silent", false, core.StateFailed, "core.module.enable/v1 was cut off when the controller stopped"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, opts := qaStartOpts(t)
			const host = "01SLOWHOST0000000000000000"
			asked, answer := make(chan struct{}, 4), make(chan struct{})
			m12Host(e, host, &m12Restic{made: map[string]bool{}}, func(a *coretest.FakeAgent) {
				a.PreflightFunc = func(ctx context.Context, id string) (core.ModuleStatus, error) {
					asked <- struct{}{}
					select {
					case <-answer:
						return core.ModuleStatus{ID: id, Version: 1, Available: true}, nil
					case <-ctx.Done():
						return core.ModuleStatus{}, ctx.Err()
					}
				}
			})
			in := map[string]any{"input": map[string]any{"hostId": host, "moduleId": "backups"}}
			var plan struct{ PlanID string }
			e.want(e.do("POST", "/api/v1/actions/core.module.enable/v1/plan", in, e.admin()), 200, &plan)
			applied := make(chan reply, 1)
			go func() {
				applied <- e.do("POST", "/api/v1/actions/core.module.enable/v1/apply", map[string]any{"planId": plan.PlanID}, e.admin())
			}()
			xcWait(t, asked, "the call to the host")

			began, ended := time.Now(), make(chan error, 1)
			go func() { ended <- e.s.Shutdown(context.Background()) }()
			r := <-applied
			var ch change
			if err := json.Unmarshal(r.body, &ch); err != nil || ch.State != core.StateApplying {
				t.Fatalf("the asker got %d %s, want the applying change", r.status, r.body)
			}
			if c.answers {
				// By now the stop waits for nothing but the change.
				time.Sleep(500 * time.Millisecond)
				close(answer)
			}
			if err := <-ended; err != nil || time.Since(began) > ShutdownTimeout {
				t.Errorf("stop took %v: %v", time.Since(began), err)
			}

			e.s = start(t, opts)
			e.url = baseURL(t, e.s)
			var after struct {
				State string
				Error struct{ Code, Message string }
			}
			e.want(e.do("GET", "/api/v1/changes/"+ch.ID, nil, e.admin()), 200, &after)
			if after.State != c.state || after.Error.Message != c.err || c.err != "" && after.Error.Code != string(errcode.Unavailable) {
				t.Errorf("after the restart the change is %+v, want %s %q", after, c.state, c.err)
			}
		})
	}
}
