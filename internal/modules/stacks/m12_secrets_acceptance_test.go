package stacks

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/core/schema"
	"github.com/darkraise/darkpanel/internal/modules/docker/registryauth"
	"github.com/darkraise/darkpanel/internal/modules/docker/registryauth/registryauthtest"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// m12Principals are a viewer, an operator and an admin of the rig's host.
var m12Principals = []core.Principal{
	{Actor: "user:u2", UserID: "u2", Scope: core.ScopeRead, Source: "test"},
	{Actor: "user:u3", UserID: "u3", Scope: core.ScopeOperate, Source: "test"},
	rigAdmin,
}

// captureLog rebuilds the rig's engine over a log that writes to the
// returned buffer, so a test can read what the module and the engine
// logged.
func captureLog(r *rig) *bytes.Buffer {
	r.t.Helper()
	var buf bytes.Buffer
	r.env.Log = slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	engine, err := lifecycle.New(lifecycle.Config{
		Side: core.SideAgent, Validator: schema.NewValidator(), Journal: r.journal, Redact: schema.Redact, Base: r.env, Registry: r.reg,
	})
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(engine.Close)
	r.engine = engine
	return &buf
}

// TestM12NoSecretsAnywhere seeds a stack's HTTPS token, env values and a
// second stack's deploy key, then runs every read for each role, every
// plan, a refused deploy plan and deploys that a registry refuses, and checks
// that no value comes back in an answer, a plan, an error, the journal or the
// log (M12 A3, A7), nor does the password that the registry repeats.
func TestM12NoSecretsAnywhere(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	log := captureLog(r)
	w := newWorld(t, r)
	r.run.gitRun = func(_ context.Context, c core.Cmd) (core.CmdResult, error) { return w.git(c) }
	dr := &deployRig{rig: r, w: w}

	r.done(refCreate, shopToken)
	r.done(refSecrets, SecretsInput{Name: "shop", Env: map[string]string{"API_KEY": secretAPIKey, "DB_URL": secretDBURL},
		HTTPSUser: secretUser, HTTPSToken: secretToken})
	r.done(refCreate, CreateInput{Name: "web", URL: "ssh://git@git.example.com/a/web.git", Auth: AuthKey, KnownHosts: testHostKey})
	r.done(refRotate, KeyInput{Name: "web"})
	private := r.privateKey("web")
	if len(private) == 0 {
		t.Fatal("stack web holds no deploy key")
	}
	secrets := []string{secretAPIKey, secretDBURL, secretUser, secretToken, "p4ss"}
	// Every line of the key's body is a value a leak would carry.
	for _, line := range strings.Split(string(private), "\n") {
		if len(line) >= 40 && !strings.HasPrefix(line, "-----") {
			secrets = append(secrets, line)
		}
	}

	var seen []any
	keep := func(v any, err error) {
		seen = append(seen, v)
		if err != nil {
			seen = append(seen, err.Error(), errcode.From(err))
		}
	}

	w.commit(c1, map[string]string{"compose.yaml": webCompose})
	reads := []struct {
		ref core.ActionRef
		in  string
	}{
		{refList, `{}`}, {refGet, `{"name":"shop"}`}, {refGet, `{"name":"web"}`}, {refFetch, `{"name":"shop"}`},
	}
	for _, p := range m12Principals {
		for _, rd := range reads {
			raw, err := r.engine.Read(ctx, p, rd.ref, json.RawMessage(rd.in))
			keep(string(raw), err)
		}
	}

	plans := []struct {
		ref core.ActionRef
		in  any
	}{
		{refCreate, CreateInput{Name: "other", URL: "https://git.example.com/a/other.git", Auth: AuthToken}},
		{refEdit, EditInput{Name: "shop", PollMinutes: ptr(30)}},
		{refSecrets, SecretsInput{Name: "shop", Env: map[string]string{"API_KEY": secretAPIKey}}},
		{refSecrets, SecretsInput{Name: "shop", HTTPSUser: secretUser, HTTPSToken: secretToken}},
		{refSecrets, SecretsInput{Name: "shop", RemoveEnv: []string{"DB_URL"}, ClearHTTPS: true}},
		{refRotate, KeyInput{Name: "web"}},
		{refTrust, TrustInput{Name: "shop"}},
		{refUntrust, TrustInput{Name: "shop"}},
		{refUpdate, UpdateInput{Name: "shop"}},
		{refDelete, DeleteInput{Name: "shop"}},
		{refDelete, DeleteInput{Name: "web", DeleteData: true}},
	}
	for _, pl := range plans {
		pv, err := r.plan(pl.ref, pl.in)
		keep(pv, err)
	}
	po, err := dr.planDeploy("shop", c1)
	keep(po, err)

	// A refused plan: the commit asks for a privileged container and names
	// the env values the stack holds.
	w.commit(c2, map[string]string{"compose.yaml": "services:\n  web:\n    image: nginx:1\n    privileged: true\n" +
		"    environment:\n      API_KEY: ${API_KEY}\n      DB_URL: ${DB_URL}\n"})
	_, err = dr.planDeploy("shop", c2)
	wantCode(t, err, errcode.StacksRestricted)
	keep(nil, err)

	// The registry repeats the password of the host's sign-in to Compose and to the
	// Engine, and refuses it or says nothing that the Engine knows.
	const password = "m12-registry-password" //nolint:gosec // G101: a test value, not a credential
	secrets = append(secrets, registryauthtest.Forms(password)...)
	repeated := strings.Join(registryauthtest.Forms(password), " ")
	w.refused = func(c composeCall) []byte {
		if c.verb != "pull" {
			return nil
		}
		return []byte(" Image nginx:1 Error unauthorized: " + repeated + "\nError response from daemon: unauthorized: " + repeated + "\n")
	}
	for words, code := range map[string]errcode.Code{"unauthorized: ": errcode.DockerRegistryRefused, "strange: ": errcode.DockerRegistryUnreachable} {
		registryauthtest.SignIn(t, r.env, registryauth.Hub, password)
		r.docker.Answer = func(dockerapi.RegistryAuth) error {
			return &dockerapi.APIError{StatusCode: 500, Message: words + repeated}
		}
		out, e, err := dr.deploy("shop", c1)
		wantCode(t, err, code)
		keep(out, err)
		seen = append(seen, e)
		for _, p := range m12Principals {
			raw, err := r.engine.Read(ctx, p, refGet, json.RawMessage(`{"name":"shop"}`))
			keep(string(raw), err)
		}
	}
	if !strings.Contains(log.String(), "strange: [redacted]") {
		t.Error("the log has nothing of an answer that the Engine does not know")
	}

	seen = append(seen, log.String())
	r.leaks(secrets, seen...)
}
