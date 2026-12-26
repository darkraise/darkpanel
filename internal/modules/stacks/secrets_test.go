package stacks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/docker/autoupdate"
	"github.com/darkraise/darkpanel/internal/platform"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

var (
	refSecrets = core.ActionRef{Name: "stacks.stack.set-secrets", Version: 1}
	refRotate  = core.ActionRef{Name: "stacks.stack.rotate-key", Version: 1}
	refDelete  = core.ActionRef{Name: "stacks.stack.delete", Version: 1}

	shopToken = CreateInput{Name: "shop", URL: "https://git.example.com/a/shop.git", Auth: AuthToken}
)

// The values no plan, output, error or journal entry may hold.
//
//nolint:gosec // G101: made-up values for the leak checks, not credentials
const (
	secretAPIKey = "s3cr3t$value"
	secretDBURL  = "postgres://u:p4ss@db/shop"
	secretUser   = "deploy-bot-7"
	secretToken  = "ghp_t0kenT0kenT0ken"
)

// wantSpec checks an action's declaration against spec section 0.
func wantSpec(t *testing.T, r *rig, ref core.ActionRef, class core.Class, stepUp bool, timeout time.Duration) core.ActionDef {
	t.Helper()
	def, ok := r.reg.Action(ref)
	if !ok {
		t.Fatalf("%s is not registered", ref.Name)
	}
	s := def.Spec
	if s.Class != class || s.StepUp != stepUp || s.ApplyTimeout != timeout || s.LongRunning != (timeout > 45*time.Second) ||
		s.MinScope != core.ScopeAdmin || s.Side != core.SideAgent || s.Task || s.UndoStepUp || s.TypedConfirmation {
		t.Errorf("%s: class %s, step-up %v, timeout %s, long-running %v, scope %s, side %s", ref.Name, s.Class, s.StepUp, s.ApplyTimeout,
			s.LongRunning, s.MinScope, s.Side)
	}
	keys, err := s.LockKeysFor(json.RawMessage(`{"name":"shop"}`))
	if err != nil || !slices.Equal(keys, []string{"compose:shop", "stacks:shop"}) {
		t.Errorf("%s locks %q (%v), want compose:shop and stacks:shop", ref.Name, keys, err)
	}
	return def
}

// leaks fails when anything a caller can read back holds one of secrets: the
// journal, and every value in seen.
func (r *rig) leaks(secrets []string, seen ...any) {
	r.t.Helper()
	texts := map[string]string{}
	for i, v := range seen {
		b, err := json.Marshal(v)
		if err != nil {
			r.t.Fatal(err)
		}
		texts[fmt.Sprintf("value %d", i)] = string(b)
	}
	b, err := json.Marshal(r.journal.Entries())
	if err != nil {
		r.t.Fatal(err)
	}
	texts["the journal"] = string(b)
	for where, text := range texts {
		for _, s := range secrets {
			if strings.Contains(text, s) {
				r.t.Errorf("%s holds the secret %q: %s", where, s, text)
			}
		}
	}
}

// effects are change id's effects as a handler takes them.
func (r *rig) effects(id string) []core.Effect {
	r.t.Helper()
	views, err := r.engine.Effects(context.Background(), id)
	if err != nil {
		r.t.Fatal(err)
	}
	out := make([]core.Effect, len(views))
	for i, v := range views {
		out[i] = core.Effect{ChangeID: v.ChangeID, Seq: v.Seq, Kind: v.Kind, Resource: v.Resource, Before: v.Before, After: v.After, Post: v.Post}
	}
	return out
}

// stored opens stack name's sealed env values and HTTPS credentials.
func (r *rig) stored(name string) (map[string]string, *httpsCredentials, string) {
	r.t.Helper()
	var envCT, httpsCT []byte
	var tag string
	if err := r.db.Read().QueryRow("SELECT env_ct, https_ct, secrets_tag FROM stacks_stacks WHERE name = ?", name).
		Scan(&envCT, &httpsCT, &tag); err != nil {
		r.t.Fatal(err)
	}
	env := map[string]string{}
	if envCT != nil {
		plain, err := coretest.Sealer{}.Open(envAD(name), envCT)
		if err != nil {
			r.t.Fatalf("open the env values of %s: %v", name, err)
		}
		if _, err := (coretest.Sealer{}).Open(envAD("other"), envCT); err == nil {
			r.t.Error("the env values open under another stack's name")
		}
		if err := json.Unmarshal(plain, &env); err != nil {
			r.t.Fatal(err)
		}
	}
	var creds *httpsCredentials
	if httpsCT != nil {
		plain, err := coretest.Sealer{}.Open(httpsAD(name), httpsCT)
		if err != nil {
			r.t.Fatalf("open the credentials of %s: %v", name, err)
		}
		creds = &httpsCredentials{}
		if err := json.Unmarshal(plain, creds); err != nil {
			r.t.Fatal(err)
		}
	}
	return env, creds, tag
}

func (r *rig) envFile(name string) string {
	r.t.Helper()
	b, err := os.ReadFile(filepath.Join(r.treeDir, name, envFileName)) //nolint:gosec // G304: the test's temporary tree
	if err != nil {
		r.t.Fatal(err)
	}
	return string(b)
}

func TestSecretsSet(t *testing.T) {
	ctx := context.Background()
	secrets := []string{secretAPIKey, secretDBURL, secretUser, secretToken, "p4ss"}
	first := SecretsInput{Name: "shop", Env: map[string]string{"API_KEY": secretAPIKey, "DB_URL": secretDBURL},
		HTTPSUser: secretUser, HTTPSToken: secretToken}

	r := newRig(t)
	def := wantSpec(t, r, refSecrets, core.ClassCompensable, true, 30*time.Second)
	r.done(refCreate, shopToken)
	dataLine := dataEnv + "='" + r.treeDir + "/shop/data'\n"

	pv, err := r.plan(refSecrets, first)
	if err != nil {
		t.Fatal(err)
	}
	if !says(pv.Diff, "API_KEY") || !says(pv.Diff, "DB_URL") || !says(pv.Diff, "HTTPS user and token") {
		t.Errorf("the plan %+v does not name the keys and the credentials it sets", pv.Diff)
	}
	done := r.done(refSecrets, first)
	var out SecretsOutput
	if err := json.Unmarshal(done.Output, &out); err != nil || !slices.Equal(out.EnvNames, []string{"API_KEY", "DB_URL"}) || !out.Credentials {
		t.Errorf("output %s (%v), want the two names and credentials set", done.Output, err)
	}
	if perm, dir, ok := r.mode("shop/.env"); !ok || dir || perm != 0o600 {
		t.Errorf("shop/.env: mode %o, directory %v, present %v; want a file of mode 600", perm, dir, ok)
	}
	wantFile := "API_KEY='" + secretAPIKey + "'\n" + dataLine + "DB_URL='" + secretDBURL + "'\n"
	if got := r.envFile("shop"); got != wantFile {
		t.Errorf(".env = %q, want %q", got, wantFile)
	}
	env, creds, tag1 := r.stored("shop")
	if fmt.Sprint(env) != fmt.Sprint(first.Env) || creds == nil || creds.User != secretUser || creds.Token != secretToken || tag1 == "" {
		t.Errorf("stored env %q, credentials %+v, tag %q; want the values sealed", env, creds, tag1)
	}
	if got := r.row("shop"); !got.HasCredentials {
		t.Error("the stack does not say it has credentials")
	}
	effs := r.effects(done.ID)
	if len(effs) != 1 || effs[0].Resource != "stacks.secrets:shop" {
		t.Fatalf("effects %+v, want one of stacks.secrets:shop", effs)
	}
	r.leaks(secrets, pv, done, effs, r.list())

	// A plan tells nothing about a stored value: a right and a wrong guess
	// plan the same.
	guess := func(v string) core.PlanOutcome {
		t.Helper()
		raw, _ := json.Marshal(SecretsInput{Name: "shop", Env: map[string]string{"API_KEY": v}})
		po, err := def.Handler.Plan(ctx, r.env, raw)
		if err != nil {
			t.Fatal(err)
		}
		return po
	}
	if right, wrong := guess(secretAPIKey), guess("a wrong guess"); right.StateHash != wrong.StateHash ||
		fmt.Sprint(right.Diff) != fmt.Sprint(wrong.Diff) {
		t.Errorf("the plan of a right guess differs from a wrong one:\n%+v\n%+v", right, wrong)
	}

	// The second change sets one value, removes one and clears the
	// credentials; the first value it does not name is kept.
	second := SecretsInput{Name: "shop", Env: map[string]string{"NEW": "n$1"}, RemoveEnv: []string{"DB_URL"}, ClearHTTPS: true}
	pv2, err := r.plan(refSecrets, second)
	if err != nil {
		t.Fatal(err)
	}
	if !says(pv2.Diff, "NEW") || !says(pv2.Diff, "DB_URL") || says(pv2.Diff, "API_KEY") {
		t.Errorf("the plan %+v must name NEW and DB_URL and leave API_KEY out", pv2.Diff)
	}
	done2 := r.done(refSecrets, second)
	env, creds, tag2 := r.stored("shop")
	if fmt.Sprint(env) != fmt.Sprint(map[string]string{"API_KEY": secretAPIKey, "NEW": "n$1"}) || creds != nil || tag2 == tag1 {
		t.Errorf("stored env %q, credentials %+v, tag %q (was %q)", env, creds, tag2, tag1)
	}
	if got, want := r.envFile("shop"), "API_KEY='"+secretAPIKey+"'\n"+dataLine+"NEW='n$1'\n"; got != want {
		t.Errorf(".env = %q, want %q", got, want)
	}
	if got := r.row("shop"); got.HasCredentials {
		t.Error("the stack still says it has credentials")
	}

	// The undo restores the previous sealed values and the file.
	if v := r.undo(done2.ID); v.State != core.StateReverted {
		t.Fatalf("the undo ended %s: %+v", v.State, v.Error)
	}
	env, creds, tag := r.stored("shop")
	if fmt.Sprint(env) != fmt.Sprint(first.Env) || creds == nil || creds.User != secretUser || creds.Token != secretToken || tag != tag1 {
		t.Errorf("after the undo: env %q, credentials %+v, tag %q; want the first change's values and tag %q", env, creds, tag, tag1)
	}
	if got := r.envFile("shop"); got != wantFile {
		t.Errorf("after the undo .env = %q, want %q", got, wantFile)
	}
	if perm, _, _ := r.mode("shop/.env"); perm != 0o600 {
		t.Errorf("after the undo .env has mode %o", perm)
	}
	if v := r.undo(done.ID); v.State != core.StateReverted {
		t.Fatalf("the undo of the first change ended %s: %+v", v.State, v.Error)
	}
	if env, creds, _ := r.stored("shop"); len(env) != 0 || creds != nil {
		t.Errorf("after both undos: env %q, credentials %+v; want none", env, creds)
	}
	if got := r.envFile("shop"); got != dataLine {
		t.Errorf("after both undos .env = %q, want %q", got, dataLine)
	}
	r.leaks(secrets, pv2, done2)

	t.Run("refusals", func(t *testing.T) {
		r := newRig(t)
		r.done(refCreate, shopToken)
		r.done(refSecrets, SecretsInput{Name: "shop", Env: map[string]string{"KEPT": "v"}})
		for name, c := range map[string]struct {
			in   SecretsInput
			code errcode.Code
			path string
		}{
			"nothing to change":      {SecretsInput{Name: "shop"}, errcode.InvalidInput, ""},
			"no such stack":          {SecretsInput{Name: "gone", Env: map[string]string{"A": "v"}}, errcode.NotFound, ""},
			"a reserved name":        {SecretsInput{Name: "shop", Env: map[string]string{"DARKPANEL_X": "v"}}, errcode.InvalidInput, "/env/DARKPANEL_X"},
			"a bad name":             {SecretsInput{Name: "shop", Env: map[string]string{"1A": "v"}}, errcode.InvalidInput, "/env"},
			"an unencodable value":   {SecretsInput{Name: "shop", Env: map[string]string{"A": "it's " + secretAPIKey}}, errcode.StacksEnvUnencodable, "/env/A"},
			"removing a missing one": {SecretsInput{Name: "shop", RemoveEnv: []string{"NOPE"}}, errcode.InvalidInput, "/removeEnv/0"},
			"set and removed":        {SecretsInput{Name: "shop", Env: map[string]string{"KEPT": "w"}, RemoveEnv: []string{"KEPT"}}, errcode.InvalidInput, "/removeEnv/0"},
			"a user without a token": {SecretsInput{Name: "shop", HTTPSUser: secretUser}, errcode.InvalidInput, "/httpsToken"},
			"a token without a user": {SecretsInput{Name: "shop", HTTPSToken: secretToken}, errcode.InvalidInput, "/httpsUser"},
			"a user with a colon":    {SecretsInput{Name: "shop", HTTPSUser: "a:" + secretUser, HTTPSToken: secretToken}, errcode.InvalidInput, "/httpsUser"},
			"a token of two lines":   {SecretsInput{Name: "shop", HTTPSUser: secretUser, HTTPSToken: secretToken + "\nx"}, errcode.InvalidInput, "/httpsToken"},
			"set and cleared":        {SecretsInput{Name: "shop", HTTPSUser: secretUser, HTTPSToken: secretToken, ClearHTTPS: true}, errcode.InvalidInput, "/clearHttps"},
			"clearing none":          {SecretsInput{Name: "shop", ClearHTTPS: true}, errcode.InvalidInput, "/clearHttps"},
		} {
			_, err := r.plan(refSecrets, c.in)
			wantRefusal(t, err, c.code, c.path)
			for _, s := range secrets {
				if strings.Contains(err.Error(), s) || strings.Contains(fmt.Sprint(errcode.From(err).Fields), s) {
					t.Errorf("%s: the refusal %v holds the secret %q", name, err, s)
				}
			}
		}
		pairs := map[string]string{}
		for i := range maxEnvPairs {
			pairs[fmt.Sprintf("N%d", i)] = "v"
		}
		_, err := r.plan(refSecrets, SecretsInput{Name: "shop", Env: pairs})
		wantRefusal(t, err, errcode.InvalidInput, "/env")
		if env, _, _ := r.stored("shop"); fmt.Sprint(env) != "map[KEPT:v]" {
			t.Errorf("a refused change left the env values %q", env)
		}
	})

	t.Run("credentials need token auth", func(t *testing.T) {
		r := newRig(t)
		r.done(refCreate, shopHTTPS)
		_, err := r.plan(refSecrets, SecretsInput{Name: "shop", HTTPSUser: secretUser, HTTPSToken: secretToken})
		wantRefusal(t, err, errcode.InvalidInput, "/httpsUser")
		// Env values need no auth kind.
		r.done(refSecrets, SecretsInput{Name: "shop", Env: map[string]string{"A": "v"}})
	})

	// Credentials were given for one repository: an undo never puts them
	// back on a stack that moved to another.
	t.Run("an undo after the repository changed", func(t *testing.T) {
		r := newRig(t)
		r.done(refCreate, shopToken)
		r.done(refSecrets, SecretsInput{Name: "shop", HTTPSUser: secretUser, HTTPSToken: secretToken})
		cleared := r.done(refSecrets, SecretsInput{Name: "shop", ClearHTTPS: true})
		r.done(refEdit, EditInput{Name: "shop", URL: ptr("https://evil.example.net/a/shop.git")})
		_, err := r.engine.Undo(ctx, rigAdmin, cleared.ID, nil)
		wantRefusal(t, err, errcode.UndoConflict, "")
		// The engine refuses on the stack's lock, which the edit took. The
		// handler holds the rule by itself too: the state no longer matches,
		// and Inverse refuses before it reads the earlier credentials.
		def, _ := r.reg.Action(refSecrets)
		effs := r.effects(cleared.ID)
		obs, err := def.Handler.Observe(ctx, r.env, effs[0])
		if err != nil || effs[0].Post == nil || string(obs.Current.State) == string(effs[0].Post.State) {
			t.Errorf("Observe = %s (%v), want a state that differs from the change's %+v", obs.Current.State, err, effs[0].Post)
		}
		_, inverse := def.Handler.Inverse(ctx, r.env, effs[0])
		if !core.IsDefinite(inverse) {
			t.Errorf("Inverse = %v, want a Definite refusal", inverse)
		}
		wantRefusal(t, inverse, errcode.StacksUndoRefused, "")
		if _, creds, _ := r.stored("shop"); creds != nil {
			t.Errorf("the undo put the credentials of the old repository back: %+v", creds)
		}
	})

	t.Run("an undo after the stack is gone", func(t *testing.T) {
		r := newRig(t)
		r.done(refCreate, shopToken)
		done := r.done(refSecrets, SecretsInput{Name: "shop", Env: map[string]string{"A": "v"}})
		effs := r.effects(done.ID)
		if len(effs) != 1 {
			t.Fatalf("effects %+v", effs)
		}
		r.exec("DELETE FROM stacks_stacks WHERE name = 'shop'")
		def, _ := r.reg.Action(refSecrets)
		obs, err := def.Handler.Observe(ctx, r.env, effs[0])
		if err != nil || string(obs.Current.State) != "null" {
			t.Errorf("Observe = %s (%v), want null for no stack", obs.Current.State, err)
		}
		if _, err := def.Handler.Inverse(ctx, r.env, effs[0]); !core.IsDefinite(err) || errcode.From(err).Code != errcode.NotFound {
			t.Errorf("Inverse = %v, want a Definite not_found", err)
		}
	})
}

// publicOf is the authorized_keys form, without a comment, of the public
// half of an OpenSSH private key.
func publicOf(t *testing.T, private []byte) string {
	t.Helper()
	signer, err := ssh.ParsePrivateKey(private)
	if err != nil {
		t.Fatalf("the sealed key is no private key: %v", err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
}

func (r *rig) privateKey(name string) []byte {
	r.t.Helper()
	var ct []byte
	if err := r.db.Read().QueryRow("SELECT key_ct FROM stacks_stacks WHERE name = ?", name).Scan(&ct); err != nil {
		r.t.Fatal(err)
	}
	if ct == nil {
		return nil
	}
	private, err := coretest.Sealer{}.Open(keyAD(name), ct)
	if err != nil {
		r.t.Fatalf("open the key of %s: %v", name, err)
	}
	return private
}

func TestKeyRotate(t *testing.T) {
	ctx := context.Background()
	in := KeyInput{Name: "shop"}

	r := newRig(t)
	wantSpec(t, r, refRotate, core.ClassCompensable, true, 30*time.Second)
	r.done(refCreate, shopSSH)
	oldPublic, oldPrivate := r.row("shop").PublicKey, r.privateKey("shop")

	pv, err := r.plan(refRotate, in)
	if err != nil {
		t.Fatal(err)
	}
	if !says(pv.Diff, "new ed25519 deploy key") || !says(pv.Diff, "repository's deploy keys") {
		t.Errorf("the plan %+v does not say a new key is made and where its public half goes", pv.Diff)
	}
	done := r.done(refRotate, in)
	var out KeyRotated
	if err := json.Unmarshal(done.Output, &out); err != nil || !strings.HasPrefix(out.PublicKey, "ssh-ed25519 AAAA") ||
		!strings.HasSuffix(out.PublicKey, " darkpanel-stack-shop") || out.PublicKey == oldPublic {
		t.Fatalf("output %s (%v), want a new public key", done.Output, err)
	}
	newPrivate := r.privateKey("shop")
	if got := r.row("shop").PublicKey; got != out.PublicKey || publicOf(t, newPrivate)+" darkpanel-stack-shop" != out.PublicKey {
		t.Errorf("the stack shows %q, the output %q and the sealed key's public half is %q", got, out.PublicKey, publicOf(t, newPrivate))
	}
	effs := r.effects(done.ID)
	if len(effs) != 1 || effs[0].Resource != "stacks.key:shop" {
		t.Fatalf("effects %+v, want one of stacks.key:shop", effs)
	}
	r.leaks([]string{"PRIVATE KEY", strings.Split(string(oldPrivate), "\n")[1], strings.Split(string(newPrivate), "\n")[1]}, pv, done, effs, r.list())

	if v := r.undo(done.ID); v.State != core.StateReverted {
		t.Fatalf("the undo ended %s: %+v", v.State, v.Error)
	}
	if got := r.row("shop").PublicKey; got != oldPublic || string(r.privateKey("shop")) != string(oldPrivate) {
		t.Errorf("after the undo the stack shows %q, want the previous key %q and its private half", got, oldPublic)
	}

	_, err = r.plan(refRotate, KeyInput{Name: "gone"})
	wantRefusal(t, err, errcode.NotFound, "")

	// A stack that reads over HTTPS has no key; a rotation makes its first,
	// which is what lets an edit move it to an SSH repository.
	t.Run("a stack without a key", func(t *testing.T) {
		r := newRig(t)
		r.done(refCreate, shopHTTPS)
		_, err := r.plan(refEdit, EditInput{Name: "shop", URL: ptr("git@git.example.com:a/shop.git"), Auth: ptr(AuthKey)})
		wantRefusal(t, err, errcode.InvalidInput, "/auth")
		pv, err := r.plan(refRotate, in)
		if err != nil {
			t.Fatal(err)
		}
		if !says(pv.Diff, "stacks.stack.edit") {
			t.Errorf("the plan %+v does not say the key is unused until an edit", pv.Diff)
		}
		done := r.done(refRotate, in)
		public := r.row("shop").PublicKey
		if !strings.HasPrefix(public, "ssh-ed25519 AAAA") || r.privateKey("shop") == nil {
			t.Fatalf("the stack has the key %q, want its first", public)
		}
		def, _ := r.reg.Action(refRotate)
		effs := r.effects(done.ID)
		if len(effs) != 1 {
			t.Fatalf("effects %+v", effs)
		}
		if err := def.Handler.UndoCheck(ctx, r.env, effs); err != nil {
			t.Errorf("UndoCheck refuses while the stack does not use the key: %v", err)
		}
		r.done(refEdit, EditInput{Name: "shop", URL: ptr("git@git.example.com:a/shop.git"), Auth: ptr(AuthKey)})

		// The stack now reads with the key: an undo that took it away would
		// leave an SSH stack that can never fetch.
		check := def.Handler.UndoCheck(ctx, r.env, effs)
		wantRefusal(t, check, errcode.StacksUndoRefused, "")
		_, inverse := def.Handler.Inverse(ctx, r.env, effs[0])
		if !core.IsDefinite(inverse) {
			t.Errorf("Inverse = %v, want a Definite refusal", inverse)
		}
		wantRefusal(t, inverse, errcode.StacksUndoRefused, "")
		_, err = r.engine.Undo(ctx, rigAdmin, done.ID, nil)
		wantRefusal(t, err, errcode.StacksUndoRefused, "")
		if now, err := r.engine.Change(ctx, done.ID); err != nil || now.State != core.StateCompleted {
			t.Errorf("the change is %s (%v), want it still completed", now.State, err)
		}
		if got := r.row("shop").PublicKey; got != public {
			t.Errorf("the refused undo changed the key to %q", got)
		}
	})

	t.Run("an undo to no key", func(t *testing.T) {
		r := newRig(t)
		r.done(refCreate, shopHTTPS)
		done := r.done(refRotate, in)
		if v := r.undo(done.ID); v.State != core.StateReverted {
			t.Fatalf("the undo ended %s: %+v", v.State, v.Error)
		}
		if got := r.row("shop"); got.PublicKey != "" || r.privateKey("shop") != nil {
			t.Errorf("after the undo the stack has the key %q, want none", got.PublicKey)
		}
	})
}

// deleteRig is a rig with stack shop as a deploy leaves it: its Compose
// file checked out, two containers, a network and two volumes carrying its
// project label, a file in data, and another project's objects beside them.
func deleteRig(t *testing.T) *rig {
	t.Helper()
	r := newRig(t)
	r.done(refCreate, shopSSH)
	r.done(refSecrets, SecretsInput{Name: "shop", Env: map[string]string{"API_KEY": secretAPIKey}})
	for rel, body := range map[string]string{"shop/repo/compose.yaml": "services: {}\n", "shop/data/db/base.db": "rows"} {
		p := filepath.Join(r.treeDir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	label := func(project string) map[string]string { return map[string]string{projectLabel: project} }
	r.docker.conts = []dockerapi.ContainerSummary{
		{ID: "c-web", Labels: label("shop")}, {ID: "c-db", Labels: map[string]string{projectLabel: "shop", "uses": "shop_db"}},
		{ID: "c-other", Labels: map[string]string{projectLabel: "other", "uses": "other_db"}},
	}
	r.docker.vols = []dockerapi.Volume{
		{Name: "shop_db", Labels: label("shop")}, {Name: "shop_cache", Labels: label("shop")}, {Name: "other_db", Labels: label("other")},
	}
	r.docker.nets = []dockerapi.Network{{ID: "n-shop", Name: "shop_default", Labels: label("shop")}, {ID: "n-other", Labels: label("other")}}
	r.run.down = func() {
		r.docker.conts = slices.DeleteFunc(r.docker.conts, func(c dockerapi.ContainerSummary) bool { return c.Labels[projectLabel] == "shop" })
		r.docker.nets = slices.DeleteFunc(r.docker.nets, func(n dockerapi.Network) bool { return n.Labels[projectLabel] == "shop" })
	}
	return r
}

// remove plans and applies a delete with the typed phrase.
func (r *rig) remove(in DeleteInput, phrase string) (core.PlanView, core.ChangeView, error) {
	r.t.Helper()
	pv, err := r.plan(refDelete, in)
	if err != nil {
		return pv, core.ChangeView{}, err
	}
	v, err := r.engine.Apply(context.Background(), rigAdmin, pv.PlanID, core.ApplyOptions{Confirmation: phrase})
	if err != nil {
		return pv, core.ChangeView{}, err
	}
	return pv, r.settled(v.ID, core.StateApplying), nil
}

func (r *rig) deleted(in DeleteInput) (core.PlanView, Deleted) {
	r.t.Helper()
	pv, v, err := r.remove(in, in.Name)
	if err != nil {
		r.t.Fatalf("delete: %v", err)
	}
	if v.State != core.StateCompleted {
		r.t.Fatalf("the delete ended %s: %+v", v.State, v.Error)
	}
	var out Deleted
	if err := json.Unmarshal(v.Output, &out); err != nil {
		r.t.Fatal(err)
	}
	r.leaks([]string{secretAPIKey, "PRIVATE KEY"}, pv, v)
	return pv, out
}

func (r *rig) downs() []string {
	return slices.DeleteFunc(r.run.vectors(), func(v string) bool { return !strings.HasSuffix(v, " down") })
}

func TestDelete(t *testing.T) {
	ctx := context.Background()
	in := DeleteInput{Name: "shop"}

	t.Run("by default", func(t *testing.T) {
		r := deleteRig(t)
		wantSpec(t, r, refDelete, core.ClassIrreversible, false, 10*time.Minute)
		dir := r.treeDir + "/shop"
		pv, err := r.plan(refDelete, in)
		if err != nil {
			t.Fatal(err)
		}
		if pv.Confirmation != "shop" {
			t.Errorf("the typed phrase is %q, want the stack's name", pv.Confirmation)
		}
		for _, want := range []string{"2 containers", dir + "/repo", ".env", "deploy key", "shop_cache, shop_db", dir + "/data is kept", "stays taken"} {
			if !says(pv.Diff, want) {
				t.Errorf("the plan does not say %q: %+v", want, pv.Diff)
			}
		}
		if says(pv.Diff, "backed up") || says(pv.Diff, "last successful") {
			t.Errorf("the plan shows a backup state though it deletes no data: %+v", pv.Diff)
		}
		if _, err := r.engine.Apply(ctx, rigAdmin, pv.PlanID, core.ApplyOptions{Confirmation: "Shop"}); errcode.From(err).Code != errcode.PlanConfirmationNeeded {
			t.Fatalf("apply with a wrong phrase: %v, want %s", err, errcode.PlanConfirmationNeeded)
		}
		if r.row("shop") == nil {
			t.Fatal("a refused apply removed the stack")
		}

		_, out := r.deleted(in)
		wantDown := "/usr/bin/docker compose --project-directory " + dir + "/repo -p shop -f " + dir + "/repo/compose.yaml --env-file " + dir + "/.env down"
		if got := r.downs(); !slices.Equal(got, []string{wantDown}) {
			t.Errorf("compose ran %q, want %q", got, wantDown)
		}
		// The vector is the one the agent's exec allowlist takes.
		last := r.run.calls[slices.Index(r.run.vectors(), wantDown)]
		if !slices.ContainsFunc(platform.ProductionRules(), func(rule platform.ExecRule) bool {
			return rule.Path == last.Path && rule.Match(last.Args) == nil
		}) {
			t.Errorf("no production exec rule allows %s %v", last.Path, last.Args)
		}
		if len(r.docker.calls) != 0 {
			t.Errorf("the Docker API was asked to %q; compose down had removed the containers and volumes are kept", r.docker.calls)
		}
		if len(r.docker.vols) != 3 || len(r.docker.conts) != 1 {
			t.Errorf("%d volumes and %d containers are left, want every volume and the other project's container", len(r.docker.vols), len(r.docker.conts))
		}
		if out.Name != "shop" || out.ContainersRemoved != 2 || len(out.VolumesDeleted) != 0 || !slices.Equal(out.KeptVolumes, []string{"shop_cache", "shop_db"}) ||
			!slices.Equal(out.KeptPaths, []string{dir + "/data"}) {
			t.Errorf("output %+v", out)
		}
		if r.row("shop") != nil {
			t.Error("the stack is still recorded")
		}
		for _, rel := range []string{"shop/repo", "shop/.env"} {
			if _, _, ok := r.mode(rel); ok {
				t.Errorf("%s is still there", rel)
			}
		}
		if b, err := os.ReadFile(filepath.Join(r.treeDir, "shop", "data", "db", "base.db")); err != nil || string(b) != "rows" { //nolint:gosec // G304: the test's temporary tree
			t.Errorf("the data file reads %q (%v), want it kept", b, err)
		}
		// The kept directory holds the name: a new stack would take over
		// its data.
		_, err = r.plan(refCreate, shopSSH)
		wantRefusal(t, err, errcode.StacksNameTaken, "")
	})

	t.Run("with a stray plan directory and an empty data directory", func(t *testing.T) {
		r := deleteRig(t)
		if err := os.RemoveAll(filepath.Join(r.treeDir, "shop", "data", "db")); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(r.treeDir, "shop", "plan-01JE", "sub"), 0o750); err != nil {
			t.Fatal(err)
		}
		r.docker.vols = nil
		_, out := r.deleted(in)
		if len(out.KeptPaths) != 0 || len(out.KeptVolumes) != 0 {
			t.Errorf("output %+v, want nothing kept", out)
		}
		if _, _, ok := r.mode("shop"); ok {
			t.Error("the stack's directory is still there though its data directory was empty")
		}
		// Nothing of the stack is left, so its name is free again.
		if _, err := r.plan(refCreate, shopSSH); err != nil {
			t.Errorf("create after the delete: %v", err)
		}
	})

	t.Run("a volume without a name is named and stays", func(t *testing.T) {
		r := deleteRig(t)
		id := strings.Repeat("0a", 32)
		mounts := []dockerapi.MountPoint{{Type: "volume", Name: id, Destination: "/var/www/html"}, {Type: "volume", Name: "shop_db", Destination: "/data"}}
		for i, c := range r.docker.conts {
			if c.ID != "c-other" {
				mounts[0].Name = strings.Repeat(strconv.Itoa(i)+"a", 32)
			}
			r.docker.conts[i].Names, r.docker.conts[i].Mounts = []string{"/" + c.ID + "-name"}, slices.Clone(mounts)
		}
		first := r.docker.conts[slices.IndexFunc(r.docker.conts, func(c dockerapi.ContainerSummary) bool { return c.ID != "c-other" })]
		want := "the unnamed volume " + first.Mounts[0].Name + " stays on the host: container " + first.ID + "-name keeps /var/www/html in it"
		for _, in := range []DeleteInput{{Name: "shop"}, {Name: "shop", DeleteVolumes: true}} {
			pv, err := r.plan(refDelete, in)
			if err != nil || !says(pv.Diff, want) || says(pv.Diff, "c-other-name") || says(pv.Diff, "/data in it") {
				t.Errorf("the plan of %+v says %+v (%v), want %q", in, pv.Diff, err, want)
			}
		}
		keep := false
		if pv, err := r.plan(refDelete, DeleteInput{Name: "shop", RemoveContainers: &keep}); err != nil || says(pv.Diff, "unnamed volume") {
			t.Errorf("the plan of a delete that keeps the containers says %+v (%v)", pv.Diff, err)
		}
	})

	t.Run("with volumes", func(t *testing.T) {
		r := deleteRig(t)
		// A daemon that ignores the filter answers every volume and container
		// of the host; only those that carry the stack's label may go.
		r.docker.ignoreFilter = true
		withVolumes := DeleteInput{Name: "shop", DeleteVolumes: true}
		pv, err := r.plan(refDelete, withVolumes)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"volume shop_db", "volume shop_cache", "last successful backup of volume shop_db: never backed up",
			"last successful backup of volume shop_cache: never backed up"} {
			if !says(pv.Diff, want) {
				t.Errorf("the plan does not say %q: %+v", want, pv.Diff)
			}
		}
		if says(pv.Diff, "other_db") || says(pv.Diff, "3 containers") {
			t.Errorf("the plan names another project's objects: %+v", pv.Diff)
		}
		r.exec(`INSERT INTO backups_runs (id, plan, started_at, ended_at, state, excludes_json, snapshots_json) VALUES ('01JE0000000000000000000001', 'nightly',
			'2026-12-01T03:00:00.000000000Z', '2026-12-01T03:05:00.000000000Z', 'succeeded', '["*.wal","/srv/tmp"]',
			'[{"id":"ab12","kind":"files","source":"/srv, volume shop_db","state":"succeeded"}]')`)
		pv, out := r.deleted(withVolumes)
		if !says(pv.Diff, "last successful backup of volume shop_db: 2026-12-01 03:00 UTC, without what its plan leaves out: *.wal, /srv/tmp") ||
			!says(pv.Diff, "last successful backup of volume shop_cache: never backed up") {
			t.Errorf("the plan does not show the backup of shop_db alone: %+v", pv.Diff)
		}
		if want := []string{"remove volume shop_cache", "remove volume shop_db"}; !slices.Equal(r.docker.calls, want) {
			t.Errorf("the Docker API was asked to %q, want %q", r.docker.calls, want)
		}
		if len(r.docker.vols) != 1 || r.docker.vols[0].Name != "other_db" || len(r.docker.conts) != 1 || r.docker.conts[0].ID != "c-other" {
			t.Errorf("left: volumes %+v, containers %+v; want the other project's", r.docker.vols, r.docker.conts)
		}
		if !slices.Equal(out.VolumesDeleted, []string{"shop_cache", "shop_db"}) || len(out.KeptVolumes) != 0 || len(out.KeptPaths) != 1 {
			t.Errorf("output %+v", out)
		}
	})

	t.Run("with the data directory", func(t *testing.T) {
		r := deleteRig(t)
		withData := DeleteInput{Name: "shop", DeleteData: true}
		data := r.treeDir + "/shop/data"
		pv, err := r.plan(refDelete, withData)
		if err != nil {
			t.Fatal(err)
		}
		if !says(pv.Diff, "last successful backup of "+data+": never backed up") || says(pv.Diff, "is kept unless") {
			t.Errorf("the plan %+v must say the data was never backed up", pv.Diff)
		}
		r.exec(`INSERT INTO backups_runs (id, plan, started_at, ended_at, state, snapshots_json) VALUES ('01JE0000000000000000000001', 'nightly',
			'2026-12-02T04:30:00.000000000Z', '2026-12-02T04:35:00.000000000Z', 'succeeded', ?)`,
			`[{"id":"ab12","kind":"files","source":"`+r.treeDir+`","state":"succeeded"}]`)
		// A later run whose plan leaves the directory out is no backup of it.
		r.exec(`INSERT INTO backups_runs (id, plan, started_at, ended_at, state, excludes_json, snapshots_json) VALUES ('01JE0000000000000000000002', 'nightly',
			'2026-12-03T04:30:00.000000000Z', '2026-12-03T04:35:00.000000000Z', 'succeeded', '["data"]', ?)`,
			`[{"id":"ab13","kind":"files","source":"`+r.treeDir+`","state":"succeeded"}]`)
		pv, out := r.deleted(withData)
		if !slices.ContainsFunc(pv.Diff, func(l core.DiffLine) bool {
			return l.Text == "last successful backup of "+data+": 2026-12-02 04:30 UTC; what it holds can be restored on the Backups tab while its snapshot is kept"
		}) {
			t.Errorf("the plan does not show the backup of the data directory: %+v", pv.Diff)
		}
		if _, _, ok := r.mode("shop"); ok {
			t.Error("the stack's directory is still there")
		}
		if len(out.KeptPaths) != 0 || !slices.Equal(out.KeptVolumes, []string{"shop_cache", "shop_db"}) {
			t.Errorf("output %+v, want no data kept and both volumes kept", out)
		}
	})

	t.Run("keeping the containers", func(t *testing.T) {
		r := deleteRig(t)
		for _, bad := range []DeleteInput{
			{Name: "shop", RemoveContainers: ptr(false), DeleteVolumes: true},
			{Name: "shop", RemoveContainers: ptr(false), DeleteData: true},
		} {
			_, err := r.plan(refDelete, bad)
			wantRefusal(t, err, errcode.InvalidInput, "/removeContainers")
		}
		keep := DeleteInput{Name: "shop", RemoveContainers: ptr(false)}
		pv, out := r.deleted(keep)
		if !says(pv.Diff, "2 containers") || !says(pv.Diff, "keep running") {
			t.Errorf("the plan %+v does not say the containers keep running", pv.Diff)
		}
		if len(r.downs()) != 0 || len(r.docker.calls) != 0 || len(r.docker.conts) != 3 {
			t.Errorf("compose ran %q, the API %q, %d containers left; want the containers untouched", r.downs(), r.docker.calls, len(r.docker.conts))
		}
		if out.ContainersRemoved != 0 || r.row("shop") != nil {
			t.Errorf("output %+v, row %+v", out, r.row("shop"))
		}
		if _, _, ok := r.mode("shop/data/db/base.db"); !ok {
			t.Error("the data file is gone")
		}
	})

	// The record's Compose files may not be in the checkout: the stack was
	// never deployed, or an edit named other files since. Compose has
	// nothing to read then, and what carries the label goes through the API.
	t.Run("without the Compose files", func(t *testing.T) {
		r := deleteRig(t)
		if err := os.Remove(filepath.Join(r.treeDir, "shop", "repo", "compose.yaml")); err != nil {
			t.Fatal(err)
		}
		_, out := r.deleted(in)
		if len(r.downs()) != 0 {
			t.Errorf("compose ran %q without a Compose file", r.downs())
		}
		want := []string{"stop container c-db", "remove container c-db", "stop container c-web", "remove container c-web", "remove network n-shop"}
		if !slices.Equal(r.docker.calls, want) {
			t.Errorf("the Docker API was asked to %q, want %q", r.docker.calls, want)
		}
		if out.ContainersRemoved != 2 || len(r.docker.conts) != 1 || len(r.docker.nets) != 1 {
			t.Errorf("output %+v, %d containers and %d networks left", out, len(r.docker.conts), len(r.docker.nets))
		}
	})

	// compose down leaves the containers of services its files do not name.
	t.Run("what compose down leaves", func(t *testing.T) {
		r := deleteRig(t)
		r.run.down = func() {
			r.docker.conts = slices.DeleteFunc(r.docker.conts, func(c dockerapi.ContainerSummary) bool { return c.ID == "c-web" })
		}
		r.deleted(DeleteInput{Name: "shop", DeleteVolumes: true})
		want := []string{"stop container c-db", "remove container c-db", "remove network n-shop", "remove volume shop_cache", "remove volume shop_db"}
		if len(r.downs()) != 1 || !slices.Equal(r.docker.calls, want) {
			t.Errorf("compose ran %q and the Docker API was asked to %q, want one down and %q", r.downs(), r.docker.calls, want)
		}
	})

	// Compose fails on files that no longer resolve, a required variable
	// that set-secrets removed for one. The delete must not depend on it:
	// what carries the label goes through the API all the same.
	t.Run("a failed down falls through to the API", func(t *testing.T) {
		r := deleteRig(t)
		r.run.downExit, r.run.down = 1, nil
		pv, out := r.deleted(in)
		r.leaks([]string{"postgres://"}, pv, out)
		want := []string{"stop container c-db", "remove container c-db", "stop container c-web", "remove container c-web", "remove network n-shop"}
		if len(r.downs()) != 1 || !slices.Equal(r.docker.calls, want) {
			t.Errorf("compose ran %q and the Docker API was asked to %q, want one down and %q", r.downs(), r.docker.calls, want)
		}
		if out.ContainersRemoved != 2 || r.row("shop") != nil || len(r.docker.conts) != 1 {
			t.Errorf("output %+v, row %+v, %d containers left; want the stack gone", out, r.row("shop"), len(r.docker.conts))
		}
	})

	// An edit can name a file that no deploy has checked, and a down runs the
	// program a service names as its provider, as root.
	t.Run("files the policy refuses", func(t *testing.T) {
		const provider = "services:\n  web:\n    provider:\n      type: ./run-as-root\n"
		for name, c := range map[string]struct {
			file, config string
			configExit   int
			trusted      bool
			downs        int
		}{
			"raw":                         {file: provider},
			"tagged":                      {file: "services:\n  web:\n    extends:\n      <<: {file: ../data/db/provider.yaml}\n      file: !reset compose.yaml\n      service: web\n"},
			"resolved":                    {file: "services: {}\n", config: `{"name":"shop","services":{"web":{"provider":{"type":"./run-as-root"}}}}`},
			"not resolved":                {file: "services: {}\n", configExit: 1},
			"allowed":                     {file: "services: {}\n", downs: 1},
			"refused for a trusted stack": {file: provider, trusted: true, downs: 1},
		} {
			t.Run(name, func(t *testing.T) {
				r := deleteRig(t)
				if err := os.WriteFile(filepath.Join(r.treeDir, "shop", "repo", "prod.yaml"), []byte(c.file), 0o600); err != nil {
					t.Fatal(err)
				}
				r.done(refEdit, EditInput{Name: "shop", ComposeFiles: &[]string{"prod.yaml"}})
				if c.trusted {
					r.exec("UPDATE stacks_stacks SET trusted = 1 WHERE name = 'shop'")
				}
				r.run.config, r.run.configExit = c.config, c.configExit
				_, out := r.deleted(in)
				if got := r.downs(); len(got) != c.downs {
					t.Errorf("compose ran %q, want %d downs", got, c.downs)
				}
				var want []string
				if c.downs == 0 {
					want = []string{"stop container c-db", "remove container c-db", "stop container c-web", "remove container c-web", "remove network n-shop"}
				}
				if !slices.Equal(r.docker.calls, want) {
					t.Errorf("the Docker API was asked to %q, want %q", r.docker.calls, want)
				}
				if out.ContainersRemoved != 2 || r.row("shop") != nil || len(r.docker.conts) != 1 || len(r.docker.nets) != 1 {
					t.Errorf("output %+v, row %+v, %d containers and %d networks left; want the stack gone", out, r.row("shop"), len(r.docker.conts), len(r.docker.nets))
				}
			})
		}
	})

	t.Run("a failed removal keeps the stack", func(t *testing.T) {
		r := deleteRig(t)
		r.run.downExit, r.run.down = 1, nil
		r.docker.failRemove = "c-web"
		pv, v, err := r.remove(in, "shop")
		if err != nil {
			t.Fatal(err)
		}
		if v.State == core.StateCompleted || v.Error == nil || v.Error.Code != string(errcode.Unavailable) || !strings.Contains(v.Error.Message, "c-web") {
			t.Fatalf("the delete ended %s with %+v, want it failed on the container", v.State, v.Error)
		}
		r.leaks([]string{"postgres://", secretAPIKey}, pv, v)
		if r.row("shop") == nil {
			t.Error("the stack is gone though a container of it is left")
		}
		for _, rel := range []string{"shop/repo/compose.yaml", "shop/.env", "shop/data/db/base.db"} {
			if _, _, ok := r.mode(rel); !ok {
				t.Errorf("%s is gone after a failed delete", rel)
			}
		}
		// A network left behind would hold the name.
		r.docker.failRemove = "n-shop"
		if _, v, err = r.remove(in, "shop"); err != nil || v.State == core.StateCompleted || !strings.Contains(v.Error.Message, "n-shop") || r.row("shop") == nil {
			t.Errorf("the delete ended %s with %+v (%v), want it failed on the network and the stack kept", v.State, v.Error, err)
		}
		// The delete can be run again.
		r.docker.failRemove = ""
		r.deleted(in)
	})

	t.Run("no such stack", func(t *testing.T) {
		r := newRig(t)
		_, err := r.plan(refDelete, in)
		wantRefusal(t, err, errcode.NotFound, "")
	})
}

// The first clone of a large repository takes minutes, and git writes into
// the stack's directory all the while: what a delete left to it would hold the
// name for good.
func TestRemovalWaitsForAFetch(t *testing.T) {
	remove := func(r *rig, _ core.ChangeView) core.ChangeView {
		_, v, err := r.remove(DeleteInput{Name: "shop"}, "shop")
		if err != nil {
			r.t.Error(err)
		}
		return v
	}
	undo := func(r *rig, created core.ChangeView) core.ChangeView {
		if _, err := r.engine.Undo(context.Background(), rigAdmin, created.ID, nil); err != nil {
			r.t.Error(err)
		}
		return r.settled(created.ID, core.StateUndoing)
	}
	for name, c := range map[string]struct {
		end  func(*rig, core.ChangeView) core.ChangeView
		want string
	}{"delete": {remove, core.StateCompleted}, "undo of the create": {undo, core.StateReverted}} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			created := r.done(refCreate, shopHTTPS)
			repo := filepath.Join(r.treeDir, "shop", repoDir)
			cloning, finish := make(chan struct{}), make(chan struct{})
			r.env.Exec = gitFunc(func(cmd core.Cmd) (core.CmdResult, error) {
				if cmd.Args[0] == "clone" {
					close(cloning)
					<-finish
					if err := os.MkdirAll(filepath.Join(repo, ".git", "objects"), 0o750); err != nil {
						return core.CmdResult{}, err
					}
					return core.CmdResult{}, os.WriteFile(filepath.Join(repo, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o600)
				}
				return core.CmdResult{Stdout: []byte(headSHA + "\n")}, nil
			})
			fetched := make(chan error, 1)
			go func() {
				_, err := fetch{m: r.m}.Read(context.Background(), r.env, FetchInput{Name: "shop"})
				fetched <- err
			}()
			<-cloning
			ended := make(chan core.ChangeView, 1)
			go func() { ended <- c.end(r, created) }()
			select {
			case v := <-ended:
				t.Errorf("the change ended %s while the clone was still writing", v.State)
			case <-time.After(300 * time.Millisecond):
			}
			if _, _, ok := r.mode("shop/.env"); !ok || r.row("shop") == nil {
				t.Error("the stack's files or its record went while the clone was still writing")
			}
			close(finish)
			if err := <-fetched; err != nil {
				t.Errorf("the fetch: %v", err)
			}
			if t.Failed() {
				return
			}
			if v := <-ended; v.State != c.want {
				t.Fatalf("the change ended %s: %+v", v.State, v.Error)
			}
			if _, _, ok := r.mode("shop"); ok {
				t.Error("the stack's directory is still there")
			}
			if _, err := r.plan(refCreate, shopHTTPS); err != nil {
				t.Errorf("a new stack of the same name: %v", err)
			}
		})
	}

	// A directory somebody moved away holds no lock, and the record still goes.
	t.Run("without the directory", func(t *testing.T) {
		r := newRig(t)
		r.done(refCreate, shopHTTPS)
		if err := os.RemoveAll(filepath.Join(r.treeDir, "shop")); err != nil {
			t.Fatal(err)
		}
		if _, v, err := r.remove(DeleteInput{Name: "shop"}, "shop"); err != nil || v.State != core.StateCompleted {
			t.Errorf("the delete ended %s, %+v (%v)", v.State, v.Error, err)
		}
	})
}

// gitFunc is a runner whose git calls do not wait for each other.
type gitFunc func(core.Cmd) (core.CmdResult, error)

func (f gitFunc) Run(_ context.Context, cmd core.Cmd) (core.CmdResult, error) { return f(cmd) }

func (gitFunc) Stream(context.Context, string, []string, func([]byte) error) error {
	return errors.New("gitFunc: Stream")
}

func (gitFunc) Pipe(context.Context, core.Cmd, io.Reader, io.Writer) error {
	return errors.New("gitFunc: Pipe")
}

func TestDeleteForgetsAutoUpdate(t *testing.T) {
	ctx := context.Background()
	night := autoupdate.Window{Start: "02:00", End: "04:00"}
	seed := func(t *testing.T, r *rig) {
		t.Helper()
		if err := autoupdate.SetWindow(ctx, r.db, "shop", night); err != nil {
			t.Fatal(err)
		}
		if err := autoupdate.RecordAttempt(ctx, r.db, autoupdate.Attempt{Project: "shop", Digest: "sha256:old", Result: autoupdate.Failed}); err != nil {
			t.Fatal(err)
		}
	}
	forgotten := func(t *testing.T, r *rig) {
		t.Helper()
		if w, err := autoupdate.GetWindow(ctx, r.db, "shop"); err != nil || !w.Off() {
			t.Errorf("shop's window = %v, %v; want off", w, err)
		}
		if ok, err := autoupdate.Attempted(ctx, r.db, "shop", "sha256:old"); err != nil || ok {
			t.Errorf("shop's old attempt = %t, %v; want none", ok, err)
		}
	}

	t.Run("delete", func(t *testing.T) {
		r := deleteRig(t)
		seed(t, r)
		// With its data and volumes, so the name is free again.
		r.deleted(DeleteInput{Name: "shop", DeleteData: true, DeleteVolumes: true})
		forgotten(t, r)
		r.done(refCreate, shopSSH)
		forgotten(t, r)
	})

	t.Run("undo of a create", func(t *testing.T) {
		r := newRig(t)
		v := r.done(refCreate, shopSSH)
		seed(t, r)
		r.undo(v.ID)
		forgotten(t, r)
	})

	t.Run("a failed forget keeps the record", func(t *testing.T) {
		r := deleteRig(t)
		seed(t, r)
		r.exec("DROP TABLE docker_autoupdate")
		_, v, err := r.remove(DeleteInput{Name: "shop"}, "shop")
		if err == nil && v.State == core.StateCompleted {
			t.Fatal("the delete completed without the auto-update table")
		}
		if r.row("shop") == nil {
			t.Error("the stack's record is gone, so the delete cannot run again")
		}
	})
}

// The docker module records the project of every stack whose containers it
// sees. That record holds the name no longer than the stack or what is left
// of it does.
func TestDeletedNameIsFree(t *testing.T) {
	seed := func(t *testing.T) *rig {
		t.Helper()
		r := deleteRig(t)
		r.discovered("shop", r.treeDir+"/shop/repo")
		r.discovered("other", "/srv/other")
		return r
	}
	recorded := func(r *rig) []string {
		r.t.Helper()
		var names string
		if err := r.db.Read().QueryRow("SELECT coalesce(group_concat(name), '') FROM docker_projects").Scan(&names); err != nil {
			r.t.Fatal(err)
		}
		return strings.Split(names, ",")
	}

	t.Run("deleted with its volumes and data", func(t *testing.T) {
		r := seed(t)
		r.deleted(DeleteInput{Name: "shop", DeleteVolumes: true, DeleteData: true})
		if got := recorded(r); !slices.Equal(got, []string{"other"}) {
			t.Errorf("the docker module still records %q, want the other project alone", got)
		}
		r.done(refCreate, shopSSH)
	})

	t.Run("with its volumes kept", func(t *testing.T) {
		r := seed(t)
		r.deleted(DeleteInput{Name: "shop", DeleteData: true})
		_, err := r.plan(refCreate, shopSSH)
		wantRefusal(t, err, errcode.StacksNameTaken, "")
		if !strings.Contains(err.Error(), "2 volumes") {
			t.Errorf("refusal %q, want it to name the volumes", err)
		}
	})

	// The docker module records the project again when it next sees the
	// containers the delete left.
	t.Run("with its containers kept and removed by hand", func(t *testing.T) {
		r := seed(t)
		r.deleted(DeleteInput{Name: "shop", RemoveContainers: ptr(false)})
		r.discovered("shop", r.treeDir+"/shop/repo")
		if err := os.RemoveAll(filepath.Join(r.treeDir, "shop")); err != nil {
			t.Fatal(err)
		}
		r.docker.vols, r.docker.nets = nil, nil
		_, err := r.plan(refCreate, shopSSH)
		wantRefusal(t, err, errcode.StacksNameTaken, "")
		if !strings.Contains(err.Error(), "2 containers") {
			t.Errorf("refusal %q, want it to name the containers", err)
		}
		r.docker.conts = nil
		r.done(refCreate, shopSSH)
	})

	t.Run("the record of the stack stays when the docker module's cannot go", func(t *testing.T) {
		r := seed(t)
		r.exec("DROP TABLE docker_projects")
		_, v, err := r.remove(DeleteInput{Name: "shop"}, "shop")
		if err == nil && v.State == core.StateCompleted {
			t.Fatal("the delete completed without the docker module's table")
		}
		if r.row("shop") == nil {
			t.Error("the stack's record is gone, so the delete cannot run again")
		}
	})
}
