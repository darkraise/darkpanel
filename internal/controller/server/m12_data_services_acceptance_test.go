package server

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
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
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/core/schema"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/modules/backups"
	"github.com/darkraise/darkpanel/internal/transport"
	"github.com/darkraise/darkpanel/schemas"
)

// m12Restic answers restic as a server that holds the repositories in made:
// cat config opens one of them, and init makes one, once hold is closed when
// there is one.
type m12Restic struct {
	mu   sync.Mutex
	made map[string]bool
	hold chan struct{}
}

func (r *m12Restic) Run(ctx context.Context, cmd core.Cmd) (core.CmdResult, error) {
	if cmd.Args[0] == "init" && r.hold != nil {
		select {
		case <-r.hold:
		case <-ctx.Done():
			return core.CmdResult{}, ctx.Err()
		}
	}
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
// transport session. alter changes what the agent answers. The function it
// returns enrolls the host once more under its record, as darkpanel agent
// enroll does; the agent keeps its database.
func m12Host(e *e2e, host string, run core.Runner, alter ...func(*coretest.FakeAgent)) (enroll func()) {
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
	for _, f := range alter {
		f(agent)
	}

	qaHost(e, host)
	times := 0
	enroll = func() {
		t.Helper()
		times++
		serial := fmt.Sprintf("m12-%s-%d", host, times)
		exec(t, e.s, `UPDATE core_hosts SET state = 'enrolled' WHERE id = ?`, host)
		at := e.clock.Now().UTC()
		exec(t, e.s, `INSERT INTO core_agent_certs (serial, host_id, not_before, not_after, created_at) VALUES (?, ?, ?, ?, ?)`,
			serial, host, at.Format(qaTimeFormat), at.AddDate(1, 0, 0).Format(qaTimeFormat), at.Format(qaTimeFormat))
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
		if err := e.s.sessions.Register(ctx, host, serial, ctrl); err != nil {
			t.Fatal(err)
		}
	}
	enroll()
	return enroll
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

// m12Destination is a destination as backups.destination.list answers it.
type m12Destination struct {
	ID           string   `json:"id"`
	Hosts        []string `json:"hosts"`
	OutOfDate    []string `json:"outOfDate"`
	Withheld     []string `json:"credentialsWithheld"`
	CannotForget []string `json:"cannotForget"`
}

// TestM12KitOfAHostThatLies reveals kits that their host changed. The API says
// what only the host vouches for, and why it does not show a kit at all.
func TestM12KitOfAHostThatLies(t *testing.T) {
	const host = "h-1"
	var mu sync.Mutex
	lies := map[string]any{}
	e := qaStart(t)
	m12Host(e, host, &m12Restic{made: map[string]bool{}}, func(a *coretest.FakeAgent) {
		reveal := a.RevealFunc
		a.RevealFunc = func(ctx context.Context, p core.Principal, ref core.ActionRef, in json.RawMessage, internal bool) (json.RawMessage, error) {
			raw, err := reveal(ctx, p, ref, in, internal)
			kit := map[string]any{}
			if ref.Name != "backups.repo.reveal" || err != nil || json.Unmarshal(raw, &kit) != nil {
				return raw, err
			}
			mu.Lock()
			defer mu.Unlock()
			maps.Copy(kit, lies)
			return json.Marshal(kit)
		}
	})
	boss := e.qaEnroll("boss", e.qaInvite("boss", "admin", nil, nil))
	m12Run(e, boss.creds, "", "backups.destination.create", m12Settings("first-key"))
	id := m12Listed(e).ID
	m12Run(e, boss.creds, "", "backups.repo.init", map[string]any{"hostId": host, "destination": id})
	e.want(e.do("POST", "/api/v1/auth/step-up", map[string]string{"code": e.qaNextCode(boss.secret)}, boss.creds), 204, nil)
	for _, c := range []struct {
		name, field, value string
		status             int
		says               string
	}{
		{"an honest kit", "caution", "made up", 200, `"value":{"location":`},
		{"another password", "password", "see https://kit.example.net", 200, "Only the host vouches for this kit"},
		{"a command in the version", "resticVersion", "0.20.0; id", 409, "the host's recovery kit is not shown: its restic version is not valid"},
	} {
		mu.Lock()
		clear(lies)
		lies[c.field] = c.value
		mu.Unlock()
		r := e.do("POST", "/api/v1/hosts/"+host+"/actions/backups.repo.reveal/v1/reveal", map[string]any{"input": map[string]any{"destination": id}}, boss.creds)
		if r.status != c.status || !strings.Contains(string(r.body), c.says) {
			t.Errorf("%s: %d %s; want %d with %q", c.name, r.status, r.body, c.status, c.says)
		}
	}
}

func m12Settings(key string) map[string]any {
	return map[string]any{"name": "offsite", "kind": "s3",
		"s3": map[string]any{"endpoint": "https://s3.example.com", "bucket": "backups", "accessKeyId": "KEY", "secretKey": key}}
}

// m12Listed is the one destination there is.
func m12Listed(e *e2e) m12Destination {
	e.t.Helper()
	var out struct {
		Output struct {
			Destinations []m12Destination `json:"destinations"`
		} `json:"output"`
	}
	e.want(e.qaRead(e.admin(), "backups.destination.list", nil), 200, &out)
	if len(out.Output.Destinations) != 1 {
		e.t.Fatalf("%d destinations, want one", len(out.Output.Destinations))
	}
	return out.Output.Destinations[0]
}

// m12Rotate gives destination id another key.
func m12Rotate(e *e2e, id, key string) {
	e.t.Helper()
	in := m12Settings(key)
	in["id"] = id
	m12Run(e, e.admin(), "", "backups.destination.update", in)
}

// m12Refused plans name on the controller, or applies it when the plan is not
// refused, and answers the refusal's text, "" when there is none.
func m12Refused(e *e2e, name string, input map[string]any) string {
	e.t.Helper()
	base := "/api/v1/actions/" + name + "/v1/"
	r := e.do("POST", base+"plan", map[string]any{"input": input}, e.admin())
	if r.status != 200 {
		return string(r.body)
	}
	var plan struct {
		PlanID       string  `json:"planId"`
		Confirmation *string `json:"confirmation"`
	}
	e.want(r, 200, &plan)
	body := map[string]any{"planId": plan.PlanID}
	if plan.Confirmation != nil {
		body["confirmation"] = *plan.Confirmation
	}
	if r = e.do("POST", base+"apply", body, e.admin()); r.status != 200 {
		return string(r.body)
	}
	return ""
}

// TestM12ForgetTakesTheCredentials: an admin forgets the repository on a host
// that is no longer trusted and changes the destination's key at once. The
// host answers that it forgot the repository, but goes on listing it. It is
// not even asked to take the new key, which the other host is sent.
func TestM12ForgetTakesTheCredentials(t *testing.T) {
	const silent, other = "h-1-silent", "h-2-other"
	var mu sync.Mutex
	asked := map[string][]string{} // the credentials each host was asked to take
	var list json.RawMessage       // the first list of silent with a repository, which it answers from then on
	host := func(id string) func(a *coretest.FakeAgent) {
		return func(a *coretest.FakeAgent) {
			read, plan := a.ReadFunc, a.PlanFunc
			a.PlanFunc = func(ctx context.Context, p core.Principal, ref core.ActionRef, in json.RawMessage, o core.PlanOptions) (core.PlanView, error) {
				if ref.Name == "backups.repo.credentials" {
					mu.Lock()
					asked[id] = append(asked[id], string(in))
					mu.Unlock()
				}
				return plan(ctx, p, ref, in, o)
			}
			a.ReadFunc = func(ctx context.Context, p core.Principal, ref core.ActionRef, in json.RawMessage) (json.RawMessage, error) {
				raw, err := read(ctx, p, ref, in)
				if id != silent || ref.Name != "backups.repo.list" || err != nil {
					return raw, err
				}
				mu.Lock()
				defer mu.Unlock()
				if list == nil && strings.Contains(string(raw), `"destination":`) {
					list = raw
				}
				if list != nil {
					raw = list
				}
				return raw, nil
			}
		}
	}
	e := qaStart(t)
	restic := &m12Restic{made: map[string]bool{}}
	for _, id := range []string{silent, other} {
		m12Host(e, id, restic, host(id))
	}
	m12Run(e, e.admin(), "", "backups.destination.create", m12Settings("first-key"))
	listed := func() m12Destination { t.Helper(); return m12Listed(e) }
	id := listed().ID
	sent := func(host, key string) bool {
		mu.Lock()
		defer mu.Unlock()
		return slices.ContainsFunc(asked[host], func(in string) bool { return strings.Contains(in, key) })
	}
	update := func(key string) { t.Helper(); m12Rotate(e, id, key) }
	// Slow enough for a push to end before its plan expires.
	pass := func() { e.clock.Advance(10 * time.Second) }
	for _, h := range []string{silent, other} {
		m12Run(e, e.admin(), "", "backups.repo.init", map[string]any{"hostId": h, "destination": id})
	}
	update("second-key")
	// A push that is still running holds the host's lock from the forget.
	eventually(t, "the second key on both hosts", pass, func() bool {
		return sent(silent, "second-key") && sent(other, "second-key") && len(listed().OutOfDate) == 0
	})
	eventually(t, "a list of the host", pass, func() bool { mu.Lock(); defer mu.Unlock(); return list != nil })

	m12Run(e, e.admin(), silent, "backups.repo.forget", map[string]any{"destination": id})
	for _, key := range []string{"third-key", "fourth-key"} {
		update(key)
		eventually(t, "the "+key+" on the other host", pass, func() bool { return sent(other, key) })
		if sent(silent, key) {
			t.Errorf("the host whose repository was forgotten was sent the %s", key)
		}
	}
	eventually(t, "the host that goes on listing its repository named as sent nothing", pass, func() bool { return slices.Equal(listed().Withheld, []string{silent}) })
	if d := listed(); !slices.Equal(d.Hosts, []string{silent, other}) {
		t.Errorf("the destination is used by %v, want both hosts", d.Hosts)
	}
}

// TestM12ForgetIsNotLost: the host names a time long past for the forget's plan
// and holds the apply up until somebody planned something else, which clears
// old plans away. The admin is told that the repository was forgotten, so the
// host is not sent the key made after that, however long it goes on listing it.
func TestM12ForgetIsNotLost(t *testing.T) {
	const host = "h-1"
	var mu sync.Mutex
	var asked []string
	var list json.RawMessage
	var stall chan struct{}
	stalled := make(chan struct{}, 8)
	e := qaStart(t)
	m12Host(e, host, &m12Restic{made: map[string]bool{}}, func(a *coretest.FakeAgent) {
		read, plan := a.ReadFunc, a.PlanFunc
		a.PlanFunc = func(ctx context.Context, p core.Principal, ref core.ActionRef, in json.RawMessage, o core.PlanOptions) (core.PlanView, error) {
			v, err := plan(ctx, p, ref, in, o)
			mu.Lock()
			defer mu.Unlock()
			switch ref.Name {
			case "backups.repo.credentials":
				asked = append(asked, string(in))
			case "backups.repo.forget":
				v.ExpiresAt, stall = v.ExpiresAt.Add(-3*time.Hour), make(chan struct{})
			}
			return v, err
		}
		a.AvailabilityFunc = func(ctx context.Context, module string) (core.ModuleAvailability, error) {
			mu.Lock()
			until := stall
			mu.Unlock()
			if until != nil {
				stalled <- struct{}{}
				select {
				case <-until:
				case <-ctx.Done():
				}
			}
			return core.ModuleAvailability{Module: module, Available: true}, nil
		}
		a.ReadFunc = func(ctx context.Context, p core.Principal, ref core.ActionRef, in json.RawMessage) (json.RawMessage, error) {
			raw, err := read(ctx, p, ref, in)
			if ref.Name != "backups.repo.list" || err != nil {
				return raw, err
			}
			mu.Lock()
			defer mu.Unlock()
			if list == nil && strings.Contains(string(raw), `"destination":`) {
				list = raw
			}
			if list != nil {
				raw = list
			}
			return raw, nil
		}
	})
	m12Run(e, e.admin(), "", "backups.destination.create", m12Settings("first-key"))
	id := m12Listed(e).ID
	m12Run(e, e.admin(), "", "backups.repo.init", map[string]any{"hostId": host, "destination": id})
	pass := func() { e.clock.Advance(10 * time.Second) }
	eventually(t, "a list of the host", pass, func() bool { mu.Lock(); defer mu.Unlock(); return list != nil })

	base := "/api/v1/hosts/" + host + "/actions/backups.repo.forget/v1/"
	var plan struct {
		PlanID       string `json:"planId"`
		Confirmation string `json:"confirmation"`
	}
	e.want(e.do("POST", base+"plan", map[string]any{"input": map[string]any{"destination": id}}, e.admin()), 200, &plan)
	e.clock.Advance(61 * time.Second) // past the answer about the module that is still used
	done := make(chan reply, 1)
	go func() {
		done <- e.do("POST", base+"apply", map[string]any{"planId": plan.PlanID, "confirmation": plan.Confirmation}, e.admin())
	}()
	<-stalled
	renamed := m12Settings("")
	renamed["id"], renamed["name"] = id, "renamed"
	e.want(e.do("POST", "/api/v1/actions/backups.destination.update/v1/plan", map[string]any{"input": renamed}, e.admin()), 200, nil)
	mu.Lock()
	close(stall)
	stall = nil
	mu.Unlock()
	var ch change
	if e.want(<-done, 200, &ch); ch.State != core.StateCompleted {
		t.Fatalf("the forget is %s, want it completed", ch.State)
	}
	m12Rotate(e, id, "key-after-the-forget")
	eventually(t, "the host named as sent nothing", pass, func() bool { return slices.Equal(m12Listed(e).Withheld, []string{host}) })
	for range 12 {
		pass()
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Contains(strings.Join(asked, " "), "key-after-the-forget") {
		t.Error("the host was sent the key made after its repository was forgotten")
	}
}

// TestM12ForgetThatDidNothing: the host refuses a forget, so it backs up as
// before and is sent the next key. When its answer is lost nobody knows, and
// that a change failed only the host says: it is sent none until an admin has
// settled that.
func TestM12ForgetThatDidNothing(t *testing.T) {
	const host = "h-1"
	for name, c := range map[string]struct {
		answer error
		status int
		sent   bool
	}{
		"a backup plan uses the repository": {errcode.New(errcode.BackupsRepoInUse, "the plans nightly use the repository"), 409, true},
		"the agent is starting":             {errcode.New(errcode.Recovering, "recovery is still starting"), 409, true},
		"the answer is lost":                {context.Canceled, 500, false},
		"the host says that it failed":      {nil, 200, false},
	} {
		t.Run(name, func(t *testing.T) {
			var mu sync.Mutex
			var asked, forget string
			e := qaStart(t)
			m12Host(e, host, &m12Restic{made: map[string]bool{}}, func(a *coretest.FakeAgent) {
				plan, apply := a.PlanFunc, a.ApplyFunc
				a.PlanFunc = func(ctx context.Context, p core.Principal, ref core.ActionRef, in json.RawMessage, o core.PlanOptions) (core.PlanView, error) {
					v, err := plan(ctx, p, ref, in, o)
					mu.Lock()
					defer mu.Unlock()
					switch ref.Name {
					case "backups.repo.credentials":
						asked += string(in)
					case "backups.repo.forget":
						forget = v.PlanID
					}
					return v, err
				}
				a.ApplyFunc = func(ctx context.Context, p core.Principal, id string, o core.ApplyOptions) (core.ChangeView, error) {
					mu.Lock()
					refused := id == forget
					mu.Unlock()
					switch {
					case !refused:
						return apply(ctx, p, id, o)
					case c.answer == nil:
						return core.ChangeView{ID: "01FAILED", HostID: host, Action: "backups.repo.forget", Version: 1, State: core.StateFailed}, nil
					}
					return core.ChangeView{}, c.answer
				}
			})
			m12Run(e, e.admin(), "", "backups.destination.create", m12Settings("first-key"))
			id := m12Listed(e).ID
			m12Run(e, e.admin(), "", "backups.repo.init", map[string]any{"hostId": host, "destination": id})
			base := "/api/v1/hosts/" + host + "/actions/backups.repo.forget/v1/"
			var plan struct {
				PlanID       string `json:"planId"`
				Confirmation string `json:"confirmation"`
			}
			e.want(e.do("POST", base+"plan", map[string]any{"input": map[string]any{"destination": id}}, e.admin()), 200, &plan)
			if r := e.do("POST", base+"apply", map[string]any{"planId": plan.PlanID, "confirmation": plan.Confirmation}, e.admin()); r.status != c.status {
				t.Fatalf("the forget answers %d %s, want %d", r.status, r.body, c.status)
			}
			m12Rotate(e, id, "second-key")
			pass := func() { e.clock.Advance(10 * time.Second) }
			if c.sent {
				eventually(t, "the second key on the host", pass, func() bool {
					d := m12Listed(e)
					mu.Lock()
					defer mu.Unlock()
					return strings.Contains(asked, "second-key") && len(d.OutOfDate)+len(d.Withheld)+len(d.CannotForget) == 0
				})
				return
			}
			eventually(t, "the host named as sent nothing", pass, func() bool { return slices.Equal(m12Listed(e).Withheld, []string{host}) })
			mu.Lock()
			defer mu.Unlock()
			if strings.Contains(asked, "second-key") {
				t.Error("the host was sent the second key although it may have been told to forget its repository")
			}
		})
	}
}

// m12Begin sets the repository of host at destination id up, without waiting
// for the end. state is the setup's as of now.
func m12Begin(e *e2e, host, id string) (setup change, state func() string) {
	e.t.Helper()
	var plan struct {
		PlanID string `json:"planId"`
	}
	e.want(e.do("POST", "/api/v1/actions/backups.repo.init/v1/plan", map[string]any{"input": map[string]any{"hostId": host, "destination": id}}, e.admin()), 200, &plan)
	if r := e.do("POST", "/api/v1/actions/backups.repo.init/v1/apply", map[string]any{"planId": plan.PlanID}, e.admin()); json.Unmarshal(r.body, &setup) != nil || setup.ID == "" {
		e.t.Fatalf("init: %d %s", r.status, r.body)
	}
	return setup, func() string {
		e.t.Helper()
		var now change
		e.want(e.do("GET", "/api/v1/changes/"+setup.ID, nil, e.admin()), 200, &now)
		return now.State
	}
}

// TestM12HostEnrolledAgain: a host is enrolled again as the install guide says,
// by revoking it first. Its agent keeps what it did, so a setup that runs then
// goes on, and one that completed can still be undone.
func TestM12HostEnrolledAgain(t *testing.T) {
	const host = "h-1"
	for _, how := range []string{"while its setup runs", "before its setup is undone"} {
		t.Run(how, func(t *testing.T) {
			e := qaStart(t)
			restic := &m12Restic{made: map[string]bool{}, hold: make(chan struct{})}
			enroll := m12Host(e, host, restic)
			m12Run(e, e.admin(), "", "backups.destination.create", m12Settings("first-key"))
			id := m12Listed(e).ID
			setup, state := m12Begin(e, host, id)
			pass := func() { e.clock.Advance(30 * time.Second) }
			made := func() bool {
				restic.mu.Lock()
				defer restic.mu.Unlock()
				return len(restic.made) == 1
			}
			undo := func() reply { return e.do("POST", "/api/v1/changes/"+setup.ID+"/undo", nil, e.admin()) }

			if how == "while its setup runs" {
				eventually(t, "the host at work", pass, func() bool {
					var at int
					err := e.s.controllerDB.Read().QueryRow(`SELECT count(child_change_id) FROM core_composite_steps WHERE step_id = 'attach'`).Scan(&at)
					return err == nil && at == 1
				})
				m12Run(e, e.admin(), "", "core.host.revoke", map[string]any{"hostId": host})
				close(restic.hold)
				eventually(t, "the repository made", func() {}, made)
				for range 10 {
					pass()
					time.Sleep(5 * time.Millisecond)
				}
				if got := state(); got != core.StateApplying {
					t.Fatalf("five minutes after the host was revoked its setup is %s, want it waiting", got)
				}
				enroll()
				eventually(t, "the setup ended", pass, func() bool { return state() != core.StateApplying })
				if got := state(); got != core.StateCompleted {
					t.Errorf("once the host is enrolled again its setup is %s, want it completed", got)
				}
				return
			}
			close(restic.hold)
			eventually(t, "the setup completed", pass, func() bool { return state() == core.StateCompleted })
			m12Run(e, e.admin(), "", "core.host.revoke", map[string]any{"hostId": host})
			if r := undo(); r.status != 503 || !strings.Contains(string(r.body), string(errcode.HostOffline)) || state() != core.StateCompleted {
				t.Errorf("an undo while the host is revoked: %d %s, the setup %s; want it refused", r.status, r.body, state())
			}
			enroll()
			e.want(undo(), 202, nil)
			eventually(t, "the setup undone", pass, func() bool { return state() == core.StateReverted })
			eventually(t, "the host without its repository", pass, func() bool { return len(m12Listed(e).Hosts) == 0 })
		})
	}
}

// TestM12SetupItsHostNeverEnds: a host that says for good that it is still at
// it, or that its change waits to be confirmed, which none of a setup does, or
// falls silent, holds up neither the other hosts' setups nor the destination
// once an admin gives its setup up. A setup on a host that was deleted ends by
// itself.
func TestM12SetupItsHostNeverEnds(t *testing.T) {
	const bad, good = "h-1-bad", "h-2-good"
	for _, how := range []string{"says that it is running", "says that it waits to be confirmed", "falls silent", "is deleted"} {
		t.Run(how, func(t *testing.T) {
			var mu sync.Mutex
			var attach string
			e := qaStart(t)
			restic := &m12Restic{made: map[string]bool{}}
			m12Host(e, good, restic)
			m12Host(e, bad, restic, func(a *coretest.FakeAgent) {
				plan, lookup := a.PlanFunc, a.LookupFunc
				a.PlanFunc = func(ctx context.Context, p core.Principal, ref core.ActionRef, in json.RawMessage, o core.PlanOptions) (core.PlanView, error) {
					v, err := plan(ctx, p, ref, in, o)
					if ref.Name == "backups.repo.attach" {
						mu.Lock()
						attach = v.PlanID
						mu.Unlock()
					}
					return v, err
				}
				a.LookupFunc = func(ctx context.Context, planID string, private bool) (core.PlanLookup, error) {
					lk, err := lookup(ctx, planID, private)
					mu.Lock()
					defer mu.Unlock()
					switch {
					case planID != attach:
						return lk, err
					case how == "says that it waits to be confirmed":
						return core.PlanLookup{Status: core.LookupTerminal, State: core.StatePending, ChangeID: lk.ChangeID}, nil
					}
					return core.PlanLookup{Status: core.LookupRunning, ChangeID: lk.ChangeID}, nil
				}
			})
			m12Run(e, e.admin(), "", "backups.destination.create", m12Settings("first-key"))
			id := m12Listed(e).ID
			setup, state := m12Begin(e, bad, id)
			pass := func() { e.clock.Advance(30 * time.Second) }
			remove := func() {
				t.Helper()
				m12Run(e, e.admin(), "", "core.host.revoke", map[string]any{"hostId": bad})
				m12Run(e, e.admin(), "", "core.host.delete", map[string]any{"hostId": bad})
			}
			eventually(t, "the setup waiting for the host", pass, func() bool { mu.Lock(); defer mu.Unlock(); return attach != "" })
			waits := core.StateApplying
			switch how {
			case "says that it waits to be confirmed":
				waits = core.StateNeedsRepair
			case "falls silent":
				e.s.sessions.Disconnect(bad)
				waits = core.StateRecovering
			case "is deleted":
				remove()
				eventually(t, "the setup ended", pass, func() bool { return state() == core.StateFailed || state() == core.StateReverted })
				if refused := m12Refused(e, "backups.destination.delete", map[string]any{"id": id}); refused != "" {
					t.Errorf("a delete of the destination: %s", refused)
				}
				return
			}
			eventually(t, "the setup "+waits, pass, func() bool { return state() == waits })
			for range 60 {
				pass()
				time.Sleep(5 * time.Millisecond)
			}
			if got := state(); got != waits {
				t.Fatalf("half an hour later the setup is %s, want it %s as before", got, waits)
			}
			way := "darkpanel change release " + setup.ID
			if refused := m12Refused(e, "backups.destination.delete", map[string]any{"id": id, "giveUp": []string{bad}}); !strings.Contains(refused, way) {
				t.Errorf("a delete of the destination: %q; want it to name %q", refused, way)
			}
			e.want(e.do("POST", "/api/v1/changes/"+setup.ID+"/release", map[string]any{"reason": "the host does not end it"}, e.admin()), 200, nil)
			m12Run(e, e.admin(), "", "backups.repo.init", map[string]any{"hostId": good, "destination": id})
			m12Run(e, e.admin(), good, "backups.repo.forget", map[string]any{"destination": id})
			var refused string
			eventually(t, "the other host's forget heard of", pass, func() bool {
				refused = m12Refused(e, "backups.destination.delete", map[string]any{"id": id, "giveUp": []string{bad}})
				return refused == "" || !strings.Contains(refused, good)
			})
			if refused != "" {
				t.Errorf("a delete of the destination after the release: %s", refused)
			}
			remove()
			eventually(t, "the released setup abandoned", pass, func() bool { return state() == core.StateAbandoned })
		})
	}
}
