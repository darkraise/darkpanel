package server

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	agentapi "github.com/darkraise/darkpanel/internal/agent/api"
	"github.com/darkraise/darkpanel/internal/agent/runtime"
	"github.com/darkraise/darkpanel/internal/buildinfo"
	"github.com/darkraise/darkpanel/internal/controller/api"
	"github.com/darkraise/darkpanel/internal/controller/events"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/core/schema"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/modules/backups"
	"github.com/darkraise/darkpanel/internal/transport"
	"github.com/darkraise/darkpanel/schemas"
)

// m12Restic answers restic as a server that holds the repositories in made:
// cat config opens one of them, and init makes one.
type m12Restic struct {
	mu   sync.Mutex
	made map[string]bool
}

func (r *m12Restic) Run(_ context.Context, cmd core.Cmd) (core.CmdResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	repo := cmd.Args[slices.Index(cmd.Args, "--repo")+1]
	switch {
	case cmd.Args[0] == "init":
		r.made[repo] = true
	case cmd.Args[0] == "cat" && !r.made[repo]:
		return core.CmdResult{ExitCode: 10, Stderr: []byte("Fatal: repository does not exist\nIs there a repository at the following location?\n" + repo + "\n")}, nil
	}
	return core.CmdResult{Stdout: []byte("{}")}, nil
}

func (r *m12Restic) Stream(context.Context, string, []string, func([]byte) error) error {
	return errors.New("m12Restic: Stream")
}

func (r *m12Restic) Pipe(context.Context, core.Cmd, io.Reader, io.Writer) error {
	return errors.New("m12Restic: Pipe")
}

type m12Tools struct{}

func (m12Tools) Ensure(context.Context, string) (string, error) { return "/restic", nil }

// m12Host enrolls host and connects its agent: a real engine over the
// backups module with run as its programs, behind the agent API and a
// transport session.
func m12Host(e *e2e, host string, run core.Runner) {
	t := e.t
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "agent.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	set, err := store.CoreMigrations(store.SideAgent)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Migrate(ctx, db, store.MigrateOptions{Side: store.SideAgent, BinaryVersion: "test",
		BackupRoot: filepath.Join(t.TempDir(), "backups"), Keep: 5, Now: e.clock.Now()},
		set, []store.MigrationSet{{Module: backups.ID, FS: backups.Module().Manifest().Migrations[core.SideAgent]}}); err != nil {
		t.Fatal(err)
	}
	quiet := slog.New(slog.DiscardHandler)
	journal := lifecycle.NewAgentJournal(db)
	eng, err := lifecycle.New(lifecycle.Config{
		Side: core.SideAgent, Registry: e.s.Registry(), Validator: schema.NewValidator(), Journal: journal, Redact: schema.Redact,
		Base: core.Env{HostID: host, DB: db, Exec: run, Tools: m12Tools{}, Sealer: coretest.Sealer{}, Clock: e.clock, Log: quiet},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(eng.Close)
	hashes, err := schemas.ActionHashes(e.s.Registry(), core.SideAgent)
	if err != nil {
		t.Fatal(err)
	}
	agent := &coretest.FakeAgent{
		HelloFunc: func(context.Context) (core.AgentHello, error) {
			return core.AgentHello{ProtocolVersion: runtime.ProtocolVersion, BinaryVersion: buildinfo.Version, HostID: host,
				Modules: []core.ModuleStatus{{ID: backups.ID, Version: 1, Available: true}}, SchemaHashes: hashes}, nil
		},
		SetModuleEnabledFunc: func(context.Context, string, bool) error { return nil },
		ReadFunc:             eng.Read, PlanFunc: eng.Plan, ApplyFunc: eng.Apply, UndoFunc: eng.Undo,
		ChangeFunc: eng.Change, ChangesFunc: eng.Changes, LookupFunc: eng.Lookup, RetireFunc: eng.Retire,
		AckPrivateFunc: eng.AckPrivate, TakeOutputFunc: eng.TakeOutput, JournalFunc: journal.Entries, AckFunc: journal.Ack,
		EffectsFunc: func(ctx context.Context, _ core.Principal, id string) ([]core.EffectView, error) {
			return eng.Effects(ctx, id)
		},
		RevealFunc: func(ctx context.Context, p core.Principal, a core.ActionRef, in json.RawMessage, internal bool) (json.RawMessage, error) {
			if internal {
				return eng.ReadInternal(ctx, p, a, in)
			}
			return eng.Reveal(ctx, p, a, in)
		},
	}

	qaHost(e, host)
	exec(t, e.s, `UPDATE core_hosts SET state = 'enrolled' WHERE id = ?`, host)
	at := e.clock.Now().UTC()
	exec(t, e.s, `INSERT INTO core_agent_certs (serial, host_id, not_before, not_after, created_at) VALUES ('m12', ?, ?, ?, ?)`,
		host, at.Format(qaTimeFormat), at.AddDate(1, 0, 0).Format(qaTimeFormat), at.Format(qaTimeFormat))
	near, far := net.Pipe()
	agentSide := make(chan *transport.Session, 1)
	go func() {
		s, err := transport.AgentSession(far)
		if err != nil {
			t.Errorf("agent session: %v", err)
		}
		agentSide <- s
	}()
	ctrl, err := transport.ControllerSession(near)
	if err != nil {
		t.Fatal(err)
	}
	session := <-agentSide
	if session == nil {
		t.FailNow()
	}
	srv := &http.Server{Handler: agentapi.NewHandler(agentapi.Config{Agent: agent, Log: quiet}), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(session) }()
	t.Cleanup(func() { _ = srv.Close(); _ = session.Close() })
	if err := e.s.sessions.Register(ctx, host, "m12", ctrl); err != nil {
		t.Fatal(err)
	}
}

// m12Run plans and applies name as c, on host unless it is "", and waits
// until the change completes.
func m12Run(e *e2e, c credentials, host, name string, input map[string]any) string {
	e.t.Helper()
	base := "/api/v1/actions/" + name + "/v1/"
	if host != "" {
		base = "/api/v1/hosts/" + host + "/actions/" + name + "/v1/"
	}
	var plan struct {
		PlanID       string  `json:"planId"`
		Confirmation *string `json:"confirmation"`
	}
	e.want(e.do("POST", base+"plan", map[string]any{"input": input}, c), 200, &plan)
	body := map[string]any{"planId": plan.PlanID}
	if plan.Confirmation != nil {
		body["confirmation"] = *plan.Confirmation
	}
	r := e.do("POST", base+"apply", body, c)
	var ch struct {
		change
		Error json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(r.body, &ch); err != nil || ch.ID == "" {
		e.t.Fatalf("%s: %d %s", name, r.status, r.body)
	}
	eventually(e.t, name+" settled", func() { e.clock.Advance(time.Second) }, func() bool {
		e.want(e.do("GET", "/api/v1/changes/"+ch.ID, nil, c), 200, &ch)
		return ch.State != core.StateApplying
	})
	if ch.State != core.StateCompleted {
		e.t.Fatalf("%s: %s %s", name, ch.State, ch.Error)
	}
	return ch.ID
}

// m12Events is what the event stream answers c from the server's first event
// on. It publishes a last one on host to know where to stop.
func m12Events(e *e2e, c credentials, host string) []byte {
	e.t.Helper()
	e.s.events.Publish(events.TypeModule, events.ModuleEvent{HostID: host, ModuleID: "m12-last"})
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, e.url+"/api/v1/events", nil)
	if err != nil {
		e.t.Fatal(err)
	}
	req.Header.Set("Last-Event-ID", events.FormatID(e.s.events.Epoch(), 0))
	if c.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+c.bearer)
	} else {
		req.AddCookie(&http.Cookie{Name: api.SessionCookiePlain, Value: c.session}) //nolint:gosec // G124: a request cookie carries only name and value
	}
	resp, err := plainClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out []byte
	for lines := bufio.NewScanner(resp.Body); lines.Scan(); {
		out = append(append(out, lines.Bytes()...), '\n')
		if strings.Contains(lines.Text(), "m12-last") {
			return out
		}
	}
	e.t.Fatalf("the event stream ended early (%d): %s", resp.StatusCode, out)
	return nil
}

// TestM12LocationsAreForAdmins sets up, reveals, re-credentials, adopts and
// forgets repositories of a host as an admin, then signs in as a viewer and
// an operator of the host and uses an admin's read and operate tokens, and
// checks that nothing a caller below admin reads of those changes says where
// the repositories are, as backups.repo.list does not (spec section 0),
// while an admin still reads it.
func TestM12LocationsAreForAdmins(t *testing.T) {
	const host = "h-m12"
	e := qaStart(t)
	restic := &m12Restic{made: map[string]bool{}}
	m12Host(e, host, restic)
	group := e.qaGroup("Backed up", host)
	viewer, operator := e.qaJoin("viewer", qaGrant{group, "viewer"}), e.qaJoin("operator", qaGrant{group, "operator"})
	admin := e.qaEnroll("boss", e.qaInvite("boss", "admin", nil, nil))
	bearer := func(scope string) credentials {
		tok, r := e.qaToken(e.admin(), scope)
		if !r.ok() {
			t.Fatalf("an admin's %s token: %s %s", scope, r.plan.body, r.apply.body)
		}
		return credentials{bearer: tok.Token}
	}
	below := map[string]credentials{"viewer": viewer.creds, "operator": operator.creds,
		"an admin's read token": bearer("read"), "an admin's operate token": bearer("operate")}

	// Every setting that tells where a destination is, and the key id, holds
	// the word that is looked for.
	const hidden = "hidden"
	s3 := func(bucket, keyID string) map[string]any {
		return map[string]any{"endpoint": "https://s3.hidden.example", "bucket": bucket, "prefix": "hidden/hosts", "accessKeyId": keyID, "secretKey": "s"}
	}
	var made struct {
		ID string `json:"id"`
	}
	destination := func(name string, settings map[string]any) string {
		id := m12Run(e, admin.creds, "", "backups.destination.create", map[string]any{"name": name, "kind": "s3", "s3": settings})
		var ch change
		e.want(e.do("GET", "/api/v1/changes/"+id, nil, admin.creds), 200, &ch)
		if err := json.Unmarshal(ch.Output, &made); err != nil || made.ID == "" {
			t.Fatalf("backups.destination.create output %s: %v", ch.Output, err)
		}
		return made.ID
	}
	offsite, attic := destination("offsite", s3("hidden-one", "HIDDENKEY1")), destination("attic", s3("hidden-two", "HIDDENKEY2"))

	m12Run(e, admin.creds, "", "backups.repo.init", map[string]any{"hostId": host, "destination": offsite})
	update := map[string]any{"id": offsite, "name": "offsite", "kind": "s3", "s3": s3("hidden-one", "HIDDENKEY3")}
	m12Run(e, admin.creds, "", "backups.destination.update", update)
	e.want(e.qaRead(admin.creds, "backups.destination.test", map[string]any{"destination": offsite, "hostId": host}), 200, nil)
	e.want(e.do("POST", "/api/v1/auth/step-up", map[string]string{"code": e.qaNextCode(admin.secret)}, admin.creds), 204, nil)
	e.want(e.do("POST", "/api/v1/hosts/"+host+"/actions/backups.repo.reveal/v1/reveal",
		map[string]any{"input": map[string]any{"destination": offsite}}, admin.creds), 200, nil)
	restic.mu.Lock()
	restic.made["s3:https://s3.hidden.example/hidden-two/hidden/hosts/"+host] = true
	restic.mu.Unlock()
	m12Run(e, admin.creds, "", "backups.repo.adopt", map[string]any{"hostId": host, "destination": attic, "password": "pasted"})

	audit := func(c credentials) reply { return e.qaRead(c, "core.audit.list", map[string]any{"limit": 500}) }
	eventually(t, "the credentials push and the reveal in the audit log", func() { e.clock.Advance(time.Second) }, func() bool {
		rows := string(audit(admin.creds).body)
		return strings.Contains(rows, `"backups.repo.credentials"`) && strings.Contains(rows, `"backups.repo.reveal"`)
	})
	m12Run(e, admin.creds, host, "backups.repo.forget", map[string]any{"destination": offsite})
	eventually(t, "the forget in the audit log", func() { e.clock.Advance(time.Second) }, func() bool {
		return strings.Contains(string(audit(admin.creds).body), `"backups.repo.forget"`)
	})

	var all struct {
		Changes []change `json:"changes"`
	}
	e.want(e.do("GET", "/api/v1/changes?limit=500", nil, admin.creds), 200, &all)
	byAction := map[string]string{}
	for _, ch := range all.Changes {
		byAction[ch.Action] = ch.ID
	}
	onHost := []string{"backups.repo.attach", "backups.repo.credentials", "backups.repo.forget"}
	for _, name := range append([]string{"backups.destination.create", "backups.destination.update", "backups.repo.init",
		"backups.repo.store", "backups.repo.adopt"}, onHost...) {
		if byAction[name] == "" {
			t.Fatalf("no change of %s among %+v", name, all.Changes)
		}
	}

	// sees is every read of c that tells about the changes, by name.
	sees := func(c credentials) map[string]string {
		out := map[string]string{
			"the change list": string(e.do("GET", "/api/v1/changes?limit=500", nil, c).body),
			"the audit list":  string(audit(c).body),
			"the events":      string(m12Events(e, c, host)),
			"the repositories": string(e.do("POST", "/api/v1/hosts/"+host+"/actions/backups.repo.list/v1/read",
				map[string]any{"input": map[string]any{}}, c).body),
			"a forget's plan": string(e.do("POST", "/api/v1/hosts/"+host+"/actions/backups.repo.forget/v1/plan",
				map[string]any{"input": map[string]any{"destination": offsite}}, c).body),
		}
		for name, id := range byAction {
			for _, part := range []string{"", "/effects", "/steps"} {
				out[name+part] = string(e.do("GET", "/api/v1/changes/"+id+part, nil, c).body)
			}
			out[name+"/output"] = string(e.do("POST", "/api/v1/changes/"+id+"/output", nil, c).body)
		}
		return out
	}
	tells := func(body string) bool { return strings.Contains(strings.ToLower(body), hidden) }
	for who, c := range below {
		got := sees(c)
		for what, body := range got {
			if tells(body) {
				t.Errorf("%s: %s tells where the backups are: %s", who, what, body)
			}
		}
		for _, name := range onHost {
			if !strings.Contains(got["the change list"], name) || !strings.Contains(got[name], `"state":"completed"`) ||
				!strings.Contains(got["the audit list"], name) {
				t.Errorf("%s does not see that %s ran", who, name)
			}
		}
	}
	got := sees(admin.creds)
	for _, what := range []string{"the change list", "the audit list", "backups.repo.attach", "backups.repo.attach/effects",
		"backups.repo.credentials", "backups.repo.forget", "backups.destination.update", "backups.destination.update/effects"} {
		if !tells(got[what]) {
			t.Errorf("an admin no longer reads where the backups are in %s: %s", what, got[what])
		}
	}
}
