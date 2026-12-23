package databases

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/docker/registryauth"
	"github.com/darkraise/darkpanel/internal/modules/docker/registryauth/registryauthtest"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// TestM12NoSecretsAnywhere seeds two instances' superuser and owner
// passwords and a user's created and reset passwords, then runs every read
// for each role, every plan and creates that a registry refuses, and checks
// that no password comes back in an answer, a plan, a change, an error, the
// journal or the log (M12 A3, A7), nor does the one that the registry repeats.
func TestM12NoSecretsAnywhere(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	var log bytes.Buffer
	r.cfg.Base.Log = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	var mu sync.Mutex
	var passwords []string
	issue := r.m.d.password
	r.m.d.password = func() (string, error) {
		pw, err := issue()
		mu.Lock()
		passwords = append(passwords, pw)
		mu.Unlock()
		return pw, err
	}
	r.open()

	r.withInstances()
	var seen []any
	keep := func(v any, err error) {
		seen = append(seen, v)
		if err != nil {
			seen = append(seen, err.Error(), errcode.From(err))
		}
	}
	r.answers(facts{Database: 1}, facts{User: 1, Database: 1})
	keep(r.completed(refUserCreate, UserCreateInput{Name: "pg1", User: "reader", Database: "app", Access: AccessReadOnly}, ""), nil)
	r.answer(facts{User: 1})
	keep(r.completed(refPasswordReset, UserInput{Name: "pg1", User: "reader"}, ""), nil)
	mu.Lock()
	secrets := append([]string{rigSuper}, passwords...)
	mu.Unlock()
	if len(secrets) < 5 {
		t.Fatalf("the rig issued %d passwords, want the instances' and the user's", len(secrets))
	}

	// The engines list their databases and users for instance.get.
	const listing = `{"databases":[{"name":"app","bytes":7500000}],"users":[{"name":"reader","grants":[{"database":"app","access":"read-only"}]}]}`
	r.docker.edit(func() {
		r.docker.execOut = func(c execCall) string {
			if c.Cmd[0] == "psql" {
				return listing + "\n"
			}
			return strings.ToUpper(hex.EncodeToString([]byte(listing))) + "\n"
		}
	})
	gets := 0
	operator := core.Principal{Actor: "user:u4", UserID: "u4", Scope: core.ScopeOperate, Source: "test"}
	for _, p := range []core.Principal{rigViewer, operator, rigAdmin} {
		raw, err := r.engine.Read(ctx, p, refList, json.RawMessage(`{}`))
		keep(string(raw), err)
		for _, name := range []string{"pg1", "my1"} {
			raw, err := r.engine.Read(ctx, p, refGet, json.RawMessage(`{"name":"`+name+`"}`))
			if err == nil {
				gets++
			}
			keep(string(raw), err)
		}
	}

	if gets != 6 {
		t.Errorf("%d of 6 instance reads answered", gets)
	}

	r.answer(facts{User: 1, Database: 1})
	plans := []struct {
		ref core.ActionRef
		in  any
	}{
		{refCreate, CreateInput{Name: "pg2", Engine: EnginePostgres, Major: "16", Database: "app", Owner: "app_owner"}},
		{refStart, NameInput{Name: "pg1"}},
		{refStop, NameInput{Name: "pg1"}},
		{refRestart, NameInput{Name: "my1"}},
		{refUpdate, UpdateInput{Name: "pg1"}},
		{refAuto, AutoUpdateInput{Name: "pg1", Start: "02:00", End: "04:00"}},
		{refRemove, RemoveInput{Name: "my1"}},
		{refVolumeDelete, VolumeInput{Volume: "darkpanel-db-my1-data"}},
		{refDatabaseCreate, DatabaseInput{Name: "pg1", Database: "other"}},
		{refDatabaseDrop, DatabaseInput{Name: "pg1", Database: "app"}},
		{refUserCreate, UserCreateInput{Name: "my1", User: "app_rw", Database: "shop", Access: AccessOwner}},
		{refUserDrop, UserInput{Name: "pg1", User: "reader"}},
		{refPasswordReset, UserInput{Name: "pg1", User: "reader"}},
	}
	planned := 0
	for _, pl := range plans {
		pv, err := r.planOf(pl.ref, pl.in)
		if err == nil {
			planned++
		}
		keep(pv, err)
	}
	if planned < len(plans)/2 {
		t.Errorf("%d of %d plans succeeded; the sweep reads too few", planned, len(plans))
	}

	// The registry repeats the password of the host's sign-in to Compose and to the
	// Engine, and refuses it or says nothing that the Engine knows.
	const password = "m12-registry-password" //nolint:gosec // G101: a test value, not a credential
	secrets = append(secrets, registryauthtest.Forms(password)...)
	repeated := strings.Join(registryauthtest.Forms(password), " ")
	r.run.answer = func(verb string) *core.CmdResult {
		switch verb {
		case "config":
			return &core.CmdResult{Stdout: []byte(`{"services":{"db":{"image":"postgres:16"}}}`)}
		case "up":
			return &core.CmdResult{ExitCode: 18, Stderr: []byte(" db Error unauthorized: " + repeated + "\nError response from daemon: unauthorized: " + repeated + "\n")}
		}
		return nil
	}
	for words, code := range map[string]errcode.Code{"unauthorized: ": errcode.DockerRegistryRefused, "strange: ": errcode.DockerRegistryUnreachable} {
		registryauthtest.SignIn(t, r.cfg.Base, registryauth.Hub, password)
		r.docker.Answer = func(dockerapi.RegistryAuth) error {
			return &dockerapi.APIError{StatusCode: 500, Message: words + repeated}
		}
		v := r.create(CreateInput{Name: "pg3", Engine: EnginePostgres, Major: "16", Database: "app", Owner: "app_owner"})
		if v.State != core.StateFailed || v.Error == nil || v.Error.Code != string(code) {
			t.Errorf("a create that the registry answers with %q ended %s: %+v, want %s", words, v.State, v.Error, code)
		}
		keep(v, nil)
	}
	if !strings.Contains(log.String(), "strange: [redacted]") {
		t.Error("the log has nothing of an answer that the Engine does not know")
	}

	seen = append(seen, log.String())
	b, err := json.Marshal(seen)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range secrets {
		r.wantNowhere(s)
		if strings.Contains(string(b), s) {
			t.Errorf("an answer, plan, change, error or the log holds the password %s", s)
		}
	}
}
