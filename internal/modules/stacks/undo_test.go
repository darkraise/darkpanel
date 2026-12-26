package stacks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/platform"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

const rootCompose = "services:\n  web:\n    image: nginx:1\n    privileged: true\n"

// prune takes image id off the host, or puts it back.
func (r *deployRig) prune(id string, gone bool) {
	r.w.mu.Lock()
	defer r.w.mu.Unlock()
	r.w.known[id] = !gone
}

// updated runs an update of stack shop, whose pull brings image next, through
// the engine.
func (r *autoRig) updated(next string) core.ChangeView {
	r.t.Helper()
	r.w.mu.Lock()
	r.w.next["nginx:1"] = next
	r.w.mu.Unlock()
	pv, err := r.plan(refUpdate, UpdateInput{Name: "shop"})
	if err != nil {
		r.t.Fatal(err)
	}
	v := r.applied(pv)
	if v.State != core.StateCompleted {
		r.t.Fatalf("the update ended %s: %+v", v.State, v.Error)
	}
	return v
}

// refusesUndo fails unless the undo of change id is refused with code and
// nothing else happens: the change stays completed, the stack's locks free,
// its containers and its checkout as they were, and no plan directory stays.
func (r *autoRig) refusesUndo(id string, code errcode.Code) {
	r.t.Helper()
	ctx := context.Background()
	at, runs, head := r.w.mark(), r.w.running("shop")["web"], r.w.at[r.repo("shop")]
	_, err := r.engine.Undo(ctx, rigAdmin, id, nil)
	r.ended()
	if got := errcode.From(err); err == nil || got.Code != code {
		r.t.Errorf("the undo answered %v, want %s", err, code)
	}
	if v, err := r.engine.Change(ctx, id); err != nil || v.State != core.StateCompleted {
		r.t.Errorf("after the refused undo the change is %s (%v), want it still completed", v.State, err)
	}
	const run = "backup-run:nightly"
	for _, key := range []string{"compose:shop", "stacks:shop"} {
		if ok, err := lifecycle.HoldLockKey(ctx, r.db, key, run); err != nil || !ok {
			r.t.Errorf("%s is not free after the refused undo: %t, %v", key, ok, err)
		}
	}
	if err := lifecycle.ReleaseLockOwner(ctx, r.db, run); err != nil {
		r.t.Fatal(err)
	}
	if got := r.w.since(at); hasEvent(got, "checkout") || hasEvent(got, "tag ") || hasEvent(got, "up ") || hasEvent(got, "down") ||
		r.w.running("shop")["web"] != runs || r.w.at[r.repo("shop")] != head {
		r.t.Errorf("the refused undo did %q", got)
	}
	entries, err := os.ReadDir(filepath.Join(r.treeDir, "shop"))
	if err != nil {
		r.t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), planDirPrefix) {
			r.t.Errorf("the check left %s", e.Name())
		}
	}
}

// undone fails unless the undo of change id runs and puts image was back.
func (r *autoRig) undone(id, was string) {
	r.t.Helper()
	if _, err := r.engine.Undo(context.Background(), rigAdmin, id, nil); err != nil {
		r.t.Fatal(err)
	}
	r.ended()
	v, err := r.engine.Change(context.Background(), id)
	if err != nil || v.State != core.StateReverted || r.w.running("shop")["web"] != was {
		r.t.Errorf("the undo ended %s: %+v, %v; web runs %s, want %s", v.State, v.Error, err, r.w.running("shop")["web"], was)
	}
}

// An undo that cannot be done is refused with its reason before it starts. One
// that started and then failed would leave the change in needs_repair and the
// stack locked.
func TestDeployUndoRefusedUpFront(t *testing.T) {
	// second is a rig whose stack ran image was at c1 and runs the next one
	// at c2, and the change that deployed c2.
	second := func(t *testing.T) (r *autoRig, was, id string) {
		t.Helper()
		r = newFreshRig(t)
		r.push(c1)
		r.person(c1)
		was = r.w.running("shop")["web"]
		r.push(c2)
		r.w.next["nginx:1"] = "sha256:next"
		return r, was, r.person(c2).ID
	}

	t.Run("an image the services ran was pruned", func(t *testing.T) {
		r, was, id := second(t)
		r.prune(was, true)
		r.refusesUndo(id, errcode.DockerImageGone)
		r.prune(was, false)
		r.undone(id, was)
		if got := r.deployedNow("shop"); got != c1 {
			t.Errorf("deployed %s after the undo, want c1", got)
		}
	})

	t.Run("the policy refuses the previous commit", func(t *testing.T) {
		r := newFreshRig(t)
		r.done(refTrust, TrustInput{Name: "shop"})
		r.w.commit(c1, map[string]string{"compose.yaml": rootCompose})
		r.person(c1)
		r.done(refUntrust, TrustInput{Name: "shop"})
		r.push(c2)
		r.refusesUndo(r.person(c2).ID, errcode.StacksRestricted)
	})

	// The undo writes the .env file before it asks Compose, so what is on the
	// host until then says nothing.
	t.Run("the policy refuses the previous commit with the stored env values", func(t *testing.T) {
		r := newFreshRig(t)
		r.done(refSecrets, SecretsInput{Name: "shop", Env: map[string]string{"DIR": "/etc"}})
		r.done(refTrust, TrustInput{Name: "shop"})
		r.w.commit(c1, map[string]string{"compose.yaml": strings.Replace(webCompose, "${DARKPANEL_STACK_DATA}/db", "${DIR}", 1)})
		r.person(c1)
		r.done(refUntrust, TrustInput{Name: "shop"})
		r.push(c2)
		id := r.person(c2).ID
		if err := os.Remove(filepath.Join(r.treeDir, "shop", envFileName)); err != nil {
			t.Fatal(err)
		}
		r.refusesUndo(id, errcode.StacksRestricted)
	})

	t.Run("the previous commit has none of the stack's Compose files", func(t *testing.T) {
		r := newFreshRig(t)
		r.push(c1)
		r.person(c1)
		files := []string{"deploy/compose.yaml"}
		r.done(refEdit, EditInput{Name: "shop", ComposeFiles: &files})
		r.w.commit(c2, map[string]string{"deploy/compose.yaml": webCompose})
		r.refusesUndo(r.person(c2).ID, errcode.InvalidInput)
	})

	t.Run("a data directory is no directory", func(t *testing.T) {
		r, was, id := second(t)
		db := filepath.Join(r.treeDir, "shop", dataDir, "db")
		for kind, plant := range map[string]func() error{
			"file": func() error { return os.WriteFile(db, []byte("x"), 0o600) },
			"link": func() error { return os.Symlink("/etc", db) },
		} {
			if err := errors.Join(os.RemoveAll(db), plant()); err != nil {
				t.Fatal(kind, err)
			}
			r.refusesUndo(id, errcode.StacksRestricted)
		}
		if err := os.Remove(db); err != nil {
			t.Fatal(err)
		}
		r.undone(id, was)
	})

	t.Run("a first deploy needs no image", func(t *testing.T) {
		r := newFreshRig(t)
		r.push(c1)
		id := r.person(c1).ID
		r.prune(r.w.running("shop")["web"], true)
		r.undone(id, "")
	})
}

// What the check cannot tell is left to the undo, which writes the .env file
// itself, waits for the stack and reads the checkout and no archive. A program
// that was killed says nothing about what it read.
func TestStackUndoStartsWhenTheCheckCannotTell(t *testing.T) {
	envFile := func(r *autoRig) string { return filepath.Join(r.treeDir, "shop", envFileName) }
	for name, spoil := range map[string]func(*autoRig) error{
		"the .env file is lost":   func(r *autoRig) error { return os.Remove(envFile(r)) },
		"the .env file is edited": func(r *autoRig) error { return os.WriteFile(envFile(r), []byte("A='1'\n"), 0o600) },
		"git cannot read the commit": func(r *autoRig) error {
			r.w.archiveErr = errors.New("platform: /usr/bin/git exited with status 128: fatal: unable to read tree: Input/output error")
			return nil
		},
		"git runs out of memory": func(r *autoRig) error {
			r.w.archiveErr = &platform.StreamExit{Path: platform.GitPath, Code: 128, Stderr: "fatal: Out of memory, malloc failed\n"}
			return nil
		},
		"Compose is killed": func(r *autoRig) error {
			r.w.onConfig = func(context.Context) (core.CmdResult, error) {
				r.w.onConfig = nil
				return core.CmdResult{ExitCode: 255}, nil
			}
			return nil
		},
		"the archive cannot be written": func(r *autoRig) error {
			if r.w.checkouts[c1] == nil {
				r.w.checkouts[c1], r.w.archives[c1] = r.w.archives[c1], map[string]string{strings.Repeat("n", 300): ""}
			}
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newFreshRig(t)
			r.push(c1)
			r.person(c1)
			was := r.w.running("shop")["web"]
			env := r.envFile("shop")
			undone := func(id string) {
				t.Helper()
				if err := spoil(r); err != nil {
					t.Fatal(err)
				}
				r.undone(id, was)
				if got := r.envFile("shop"); got != env {
					t.Errorf("the .env file holds %q after the undo, want %q", got, env)
				}
			}
			undone(r.updated("sha256:next").ID)
			r.w.archiveErr = nil
			r.push(c2)
			r.w.next["nginx:1"] = "sha256:next"
			undone(r.person(c2).ID)
		})
	}

	t.Run("a fetch or a plan holds the stack", func(t *testing.T) {
		r := newFreshRig(t)
		r.push(c1)
		r.person(c1)
		was := r.w.running("shop")["web"]
		r.push(c2)
		r.w.next["nginx:1"] = "sha256:next"
		id := r.person(c2).ID
		unlock, ok, err := tryLockStack(filepath.Join(r.treeDir, "shop"))
		if err != nil || !ok {
			t.Fatal(err)
		}
		time.AfterFunc(200*time.Millisecond, unlock)
		r.undone(id, was)
	})

	t.Run("a trusted stack is read by git and Compose in the undo alone", func(t *testing.T) {
		r := newFreshRig(t)
		r.done(refTrust, TrustInput{Name: "shop"})
		r.w.commit(c1, map[string]string{"compose.yaml": rootCompose})
		r.person(c1)
		was := r.w.running("shop")["web"]
		r.push(c2)
		id := r.person(c2).ID
		r.w.archiveErr = errors.New("a trusted stack's commit is not extracted")
		at := r.w.mark()
		r.undone(id, was)
		if got := r.w.since(at); len(got) < 2 || got[0] != "checkout c1" || !strings.HasPrefix(got[1], "config ") || hasEvent(got[2:], "config ") {
			t.Errorf("events = %q, want one docker compose config of a trusted stack, of what the undo checked out", got)
		}
	})
}

func TestUpdateUndoRefusedUpFront(t *testing.T) {
	fresh := func(t *testing.T) (r *autoRig, was, id string) {
		t.Helper()
		r = newFreshRig(t)
		r.push(c1)
		r.person(c1)
		was = r.w.running("shop")["web"]
		return r, was, r.updated("sha256:next").ID
	}

	t.Run("an image the services ran was pruned", func(t *testing.T) {
		r, was, id := fresh(t)
		r.prune(was, true)
		r.refusesUndo(id, errcode.DockerImageGone)
		r.prune(was, false)
		r.undone(id, was)
	})

	t.Run("the stack runs another commit", func(t *testing.T) {
		r, _, id := fresh(t)
		r.push(c2)
		r.person(c2)
		r.refusesUndo(id, errcode.StacksUndoRefused)
	})

	t.Run("the policy refuses the checkout", func(t *testing.T) {
		r, _, id := fresh(t)
		if err := os.WriteFile(filepath.Join(r.repo("shop"), "compose.yaml"), []byte(rootCompose), 0o600); err != nil {
			t.Fatal(err)
		}
		r.refusesUndo(id, errcode.StacksRestricted)
	})

	t.Run("a data directory is no directory", func(t *testing.T) {
		r, was, id := fresh(t)
		db := filepath.Join(r.treeDir, "shop", dataDir, "db")
		if err := errors.Join(os.RemoveAll(db), os.WriteFile(db, []byte("x"), 0o600)); err != nil {
			t.Fatal(err)
		}
		r.refusesUndo(id, errcode.StacksRestricted)
		if err := os.Remove(db); err != nil {
			t.Fatal(err)
		}
		r.undone(id, was)
	})
}

// The undo checks again once the engine claimed it: what an image prune or a
// file that git leaves out of an archive changed since then is refused before
// anything of the stack moved, the checkout included.
func TestDeployUndoRefusedInTheTask(t *testing.T) {
	second := func(t *testing.T, c1Files, c1Checkout map[string]string) (*deployRig, core.Effect, string) {
		t.Helper()
		r := newDeployRig(t)
		r.w.commit(c1, c1Files)
		r.mustDeploy("shop", c1)
		was := r.w.running("shop")["web"]
		r.w.commit(c2, map[string]string{"compose.yaml": webCompose + "    restart: always\n"})
		e := r.mustDeploy("shop", c2)
		if c1Checkout != nil {
			r.w.checkouts[c1] = c1Checkout
		}
		return r, e, was
	}
	refused := func(t *testing.T, r *deployRig, e core.Effect, code errcode.Code) []string {
		t.Helper()
		at := r.w.mark()
		err := r.undo(e, rigAdmin)
		wantCode(t, err, code)
		got := r.w.since(at)
		if !core.IsDefinite(err) || r.w.at[r.repo("shop")] != c2 || r.deployedNow("shop") != c2 || hasEvent(got, "tag ") || hasEvent(got, "up ") {
			t.Errorf("error %v (definite %t) after %q, the checkout at %.2s; want a Definite refusal that leaves c2 as it is",
				err, core.IsDefinite(err), got, r.w.at[r.repo("shop")])
		}
		return got
	}
	web := map[string]string{"compose.yaml": webCompose}

	t.Run("a pruned image", func(t *testing.T) {
		r, e, was := second(t, web, nil)
		r.prune(was, true)
		if got := refused(t, r, e, errcode.DockerImageGone); len(got) != 0 {
			t.Errorf("events = %q, want none", got)
		}
	})
	t.Run("a checkout the policy refuses", func(t *testing.T) {
		r, e, _ := second(t, web, map[string]string{"compose.yaml": rootCompose})
		if got := refused(t, r, e, errcode.StacksRestricted); !slices.Equal(got, []string{"checkout c1", "checkout c2"}) {
			t.Errorf("events = %q, want c1 checked out and then c2 again", got)
		}
	})
}

// Nothing keeps a deploy from starting while an undo is checked. What the check
// wrote into the checkout then would run without the deploy's own check, and what
// it read there would be another commit's.
func TestUndoCheckLeavesTheCheckoutAlone(t *testing.T) {
	r, _ := deployed(t)
	// check asks undo about e while the checkout holds text, and answers the
	// directories it had Compose read.
	check := func(undo core.UndoChecker, e core.Effect, text string) (configs []string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(r.repo("shop"), "compose.yaml"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		var written []string
		env, _ := r.changeEnv(rigAdmin)
		env.Files = countedFiles{FileWriter: env.Files, written: &written}
		at := len(r.w.configCalls)
		if err := undo.UndoCheck(context.Background(), env, []core.Effect{e}); err != nil {
			t.Error(err)
		}
		if got := r.repoFile("shop", "compose.yaml"); got != text || len(written) != 0 {
			t.Errorf("the check of %T wrote %q and left\n%s", undo, written, got)
		}
		return r.w.configCalls[at:]
	}

	_, updated, err := r.update("shop")
	if err != nil {
		t.Fatal(err)
	}
	asUpdated := r.repoFile("shop", "compose.yaml")
	if got := check(r.updater(), updated, asUpdated); !slices.Equal(got, []string{r.repo("shop")}) {
		t.Errorf("the check of an update's undo had Compose read %q, want the checkout as the update left it", got)
	}
	if got := check(r.updater(), updated, webCompose); len(got) != 0 {
		t.Errorf("the check of an update's undo had Compose read %q as it was committed", got)
	}
	unlock, ok, err := tryLockStack(filepath.Join(r.treeDir, "shop"))
	if err != nil || !ok {
		t.Fatal(err)
	}
	if got := check(r.updater(), updated, asUpdated); len(got) != 0 {
		t.Errorf("the check of an update's undo had Compose read %q, which a deploy may be changing", got)
	}

	next := webCompose + "    restart: always\n"
	r.w.commit(c2, map[string]string{"compose.yaml": next})
	unlock()
	e := r.mustDeploy("shop", c2)
	if unlock, ok, err = tryLockStack(filepath.Join(r.treeDir, "shop")); err != nil || !ok {
		t.Fatal(err)
	}
	defer unlock()
	if got := check(r.handler(), e, next); len(got) != 1 || !strings.HasPrefix(got[0], r.treeDir+"/shop/"+planDirPrefix) {
		t.Errorf("the check of a deploy's undo had Compose read %q, want an extract of its own", got)
	}
}

// What an undo and the rollback of a failed deploy or update start is what ran,
// also when the configuration that they put back names another image by then.
func TestRollbackStartsTheRecordedImages(t *testing.T) {
	const byEnv = "services:\n  web:\n    image: ${IMG}\n    volumes:\n      - ${DARKPANEL_STACK_DATA}/db:/var/lib/db\n  db:\n    image: ${DB}\n"
	set := func(r *deployRig, values map[string]string) {
		t.Helper()
		r.done(refSecrets, SecretsInput{Name: "shop", Env: values})
	}
	same := func(t *testing.T, r *deployRig, want map[string]string, refs map[string]string) {
		t.Helper()
		if got := r.w.running("shop"); !maps.Equal(got, want) {
			t.Errorf("the stack runs %v, want what ran before: %v", got, want)
		}
		for service, ref := range refs {
			if got := r.w.containers["shop-"+service].Config.Image; got != ref {
				t.Errorf("%s was made from %s, want %s", service, got, ref)
			}
		}
		if left, _ := filepath.Glob(filepath.Join(r.m.d.runtime, "stacks-images-*")); len(left) != 0 {
			t.Errorf("the rollback left %q", left)
		}
	}
	first := map[string]string{"IMG": "shop:7", "DB": "db:8.0"}
	refs := map[string]string{"web": "shop:7", "db": "db:8.0"}
	// onEnv is a stack that runs first, whose value then became shop:8.
	onEnv := func(t *testing.T) (*deployRig, map[string]string) {
		t.Helper()
		r := newDeployRig(t)
		set(r, first)
		r.w.commit(c1, map[string]string{"compose.yaml": byEnv})
		r.mustDeploy("shop", c1)
		was := r.w.running("shop")
		set(r, map[string]string{"IMG": "shop:8"})
		return r, was
	}

	t.Run("the undo of a deploy", func(t *testing.T) {
		r, was := onEnv(t)
		e := r.mustDeploy("shop", c1)
		if err := r.undo(e, rigAdmin); err != nil {
			t.Fatal(err)
		}
		same(t, r, was, refs)
		if got := r.w.tags["shop:8"]; got == was["web"] {
			t.Error("the undo gave the new image's name to the old one")
		}
	})

	t.Run("a deploy that fails", func(t *testing.T) {
		r, was := onEnv(t)
		r.w.unhealthy["sha256:shop-8-1"] = true
		_, e, err := r.deploy("shop", c1)
		if err == nil || e.State != core.EffectSkipped || !strings.Contains(err.Error(), "were put back") {
			t.Errorf("effect %s, error %v; want a deploy that was rolled back", e.State, err)
		}
		same(t, r, was, refs)
	})

	t.Run("the undo of an update", func(t *testing.T) {
		r, was := onEnv(t)
		_, e, err := r.update("shop")
		if err != nil || maps.Equal(r.w.running("shop"), was) {
			t.Fatalf("the update answered %v and left %v", err, was)
		}
		env, _ := r.changeEnv(rigAdmin)
		if _, err := r.updater().Inverse(context.Background(), env, e); err != nil {
			t.Fatal(err)
		}
		same(t, r, was, refs)
	})

	t.Run("an update that fails", func(t *testing.T) {
		r, was := onEnv(t)
		r.w.unhealthy["sha256:shop-8-1"] = true
		if _, e, err := r.update("shop"); err == nil || e.State != core.EffectSkipped {
			t.Errorf("effect %s, error %v; want an update that was rolled back", e.State, err)
		}
		same(t, r, was, refs)
	})

	// Both the name's image in the registry and the name moved.
	t.Run("a tag that was moved too", func(t *testing.T) {
		r, was := onEnv(t)
		r.w.next["db:8.0"] = "sha256:moved"
		e := r.mustDeploy("shop", c1)
		if r.w.running("shop")["db"] != "sha256:moved" {
			t.Fatal("the deploy did not take the moved tag")
		}
		if err := r.undo(e, rigAdmin); err != nil {
			t.Fatal(err)
		}
		same(t, r, was, refs)
	})

	// The deployed commit names db:8.4, and the containers run db:8.0 since an undo
	// that failed.
	t.Run("a failed undo before", func(t *testing.T) {
		r := newDeployRig(t)
		at := func(db string) map[string]string {
			return map[string]string{"compose.yaml": strings.NewReplacer("${IMG}", "shop:7", "${DB}", db).Replace(byEnv)}
		}
		r.w.commit(c1, at("db:8.0"))
		r.mustDeploy("shop", c1)
		was := r.w.running("shop")
		r.w.commit(c2, at("db:8.4"))
		r.mustDeploy("shop", c2)
		old := r.w.containers["shop-db"]
		old.Image, old.Config.Image = was["db"], "db:8.0"
		r.w.containers["shop-db"] = old
		r.w.commit(c3, at("db:8.0"))
		e := r.mustDeploy("shop", c3)
		if err := r.undo(e, rigAdmin); err != nil {
			t.Fatal(err)
		}
		same(t, r, was, refs)
		if got := r.deployedNow("shop"); got != c2 {
			t.Errorf("deployed %s after the undo, want c2", got)
		}
	})

	t.Run("an old image that is gone", func(t *testing.T) {
		r, was := onEnv(t)
		e := r.mustDeploy("shop", c1)
		now := r.w.running("shop")
		r.prune(was["web"], true)
		at := r.w.mark()
		wantCode(t, r.undo(e, rigAdmin), errcode.DockerImageGone)
		if got := r.w.since(at); len(got) != 0 || !maps.Equal(r.w.running("shop"), now) {
			t.Errorf("the refused undo did %q", got)
		}
	})

	t.Run("no automatic update takes the new name", func(t *testing.T) {
		r, _ := onEnv(t)
		env := r.planEnv()
		env.Principal = core.Principal{Actor: core.ActorAutoUpdate, Scope: core.ScopeOperate, Source: "service"}
		_, err := r.updater().Plan(context.Background(), env, UpdateInput{Name: "shop", AutoDigest: "sha256:d"})
		wantCode(t, err, errcode.DockerComposeConfigChanged)
		if strings.Contains(err.Error(), "shop:") {
			t.Errorf("the refusal names an image: %v", err)
		}
		set(r, first)
		if _, err := r.updater().Plan(context.Background(), env, UpdateInput{Name: "shop", AutoDigest: "sha256:d"}); err != nil {
			t.Errorf("with the old value back: %v", err)
		}
	})
}

// An env value that names the image can name the data too. An old image that
// starts on the directory or volume of the newer one can convert or spoil it.
func TestRollbackStartsOnTheDataOfBefore(t *testing.T) {
	const (
		inDirs    = "services:\n  web:\n    image: db:${V}\n    volumes:\n      - ${DARKPANEL_STACK_DATA}/v${V}:/data\n"
		inVolumes = "services:\n  web:\n    image: db:${V}\n    volumes:\n      - data${V}:/data\nvolumes:\n  data7: {}\n  data8: {}\n"
		inPaths   = "services:\n  web:\n    image: db:${V}\n    volumes:\n      - ${DARKPANEL_STACK_DATA}/db:/data/${V}\n"
	)
	set := func(r *deployRig, v string) {
		t.Helper()
		r.done(refSecrets, SecretsInput{Name: "shop", Env: map[string]string{"V": v}})
	}
	// ran is a stack of file that runs with V of was, whose value then became now.
	ran := func(t *testing.T, file, was, now string) (*autoRig, dockerapi.ContainerJSON) {
		t.Helper()
		r := newFreshRig(t)
		set(r.deployRig, was)
		r.push(c1)
		r.w.commit(c1, map[string]string{"compose.yaml": file})
		r.person(c1)
		c := r.w.containers["shop-web"]
		set(r.deployRig, now)
		return r, c
	}
	same := func(t *testing.T, r *autoRig, was dockerapi.ContainerJSON) {
		t.Helper()
		got := r.w.containers["shop-web"]
		if got.Image != was.Image || len(got.Mounts) != 1 || got.Mounts[0].Destination != "/data" ||
			path.Base(got.Mounts[0].Source) != path.Base(was.Mounts[0].Source) || !strings.HasSuffix(got.Mounts[0].Name, was.Mounts[0].Name) {
			t.Errorf("web runs %s on %+v, want %s on %+v", got.Image, got.Mounts, was.Image, was.Mounts)
		}
	}
	for name, file := range map[string]string{"directories": inDirs, "volumes": inVolumes} {
		for _, v := range [][2]string{{"7", "8"}, {"8", "7"}} {
			t.Run(name+" from "+v[0]+" to "+v[1], func(t *testing.T) {
				r, was := ran(t, file, v[0], v[1])
				id := r.person(c1).ID
				if got := r.w.containers["shop-web"]; got.Image == was.Image || got.Mounts[0] == was.Mounts[0] {
					t.Fatalf("the deploy left web on %s and %+v", got.Image, got.Mounts)
				}
				r.undone(id, was.Image)
				same(t, r, was)

				r.undone(r.updated("sha256:next").ID, was.Image)
				same(t, r, was)

				r.w.unhealthy["sha256:db-"+v[1]+"-1"] = true
				if _, e, err := r.deploy("shop", c1); err == nil || e.State != core.EffectSkipped {
					t.Errorf("effect %s, error %v; want a deploy that was rolled back", e.State, err)
				}
				same(t, r, was)
				if _, e, err := r.update("shop"); err == nil || e.State != core.EffectSkipped {
					t.Errorf("effect %s, error %v; want an update that was rolled back", e.State, err)
				}
				same(t, r, was)
			})
		}
	}

	t.Run("no automatic update takes the other data", func(t *testing.T) {
		for _, file := range []string{inDirs, inVolumes, inPaths} {
			r, _ := ran(t, strings.Replace(file, "db:${V}", "db:7", 1), "7", "8")
			env := r.planEnv()
			env.Principal = core.Principal{Actor: core.ActorAutoUpdate, Scope: core.ScopeOperate, Source: "service"}
			_, err := r.updater().Plan(context.Background(), env, UpdateInput{Name: "shop", AutoDigest: "sha256:d"})
			wantCode(t, err, errcode.DockerComposeConfigChanged)
			set(r.deployRig, "7")
			if _, err := r.updater().Plan(context.Background(), env, UpdateInput{Name: "shop", AutoDigest: "sha256:d"}); err != nil {
				t.Errorf("with the old value back: %v", err)
			}
		}
	})
	t.Run("the plans say that the data is another", func(t *testing.T) {
		const line = "service web gets another directory or volume in the place of one that it writes to now; the data stays where it is"
		r, _ := ran(t, inVolumes, "7", "8")
		out, err := r.planUpdate("shop")
		if err != nil || !slices.Contains(out.Diff, core.DiffLine{Op: "-", Text: line}) {
			t.Errorf("update: %+v (%v), want %q", out.Diff, err, line)
		}
		out, err = r.planDeploy("shop", c1)
		if err != nil || !slices.Contains(out.Diff, core.DiffLine{Op: "-", Text: line}) {
			t.Errorf("deploy: %+v (%v), want %q", out.Diff, err, line)
		}
	})
	t.Run("the directory is gone", func(t *testing.T) {
		r, was := ran(t, inDirs, "7", "8")
		id := r.person(c1).ID
		if err := os.RemoveAll(was.Mounts[0].Source); err != nil {
			t.Fatal(err)
		}
		r.refusesUndo(id, errcode.StacksUndoRefused)
	})
	t.Run("the path in the container moved", func(t *testing.T) {
		r, _ := ran(t, inPaths, "7", "8")
		r.refusesUndo(r.person(c1).ID, errcode.StacksUndoRefused)
	})
	t.Run("the containers are from when the stack was trusted", func(t *testing.T) {
		for _, m := range []dockerapi.MountPoint{{Type: "bind", Source: "/etc", Destination: "/data", RW: true},
			{Type: "volume", Name: "other_data", Destination: "/data", RW: true}} {
			r, was := ran(t, inDirs, "7", "8")
			was.Mounts = []dockerapi.MountPoint{m}
			r.w.containers["shop-web"] = was
			r.refusesUndo(r.person(c1).ID, errcode.StacksRestricted)
		}
	})
	// Agents up to 1.0.0-rc.11 recorded the images alone.
	t.Run("an effect without the data", func(t *testing.T) {
		r, was := ran(t, inDirs, "7", "8")
		_, e, err := r.deploy("shop", c1)
		if err != nil {
			t.Fatal(err)
		}
		var before deployState
		if err := json.Unmarshal(e.Before.State, &before); err != nil || len(before.Mounts) != 1 {
			t.Fatalf("the effect holds %s (%v), want the mounts of web", e.Before.State, err)
		}
		before.Mounts = nil
		e.Before = before.doc()
		if err := r.undo(e, rigAdmin); err != nil {
			t.Fatal(err)
		}
		if got := r.w.containers["shop-web"]; got.Image != was.Image {
			t.Errorf("web runs %s, want %s", got.Image, was.Image)
		}
		e.State, e.UndoTo = core.EffectUndoing, &e.Before
		env, _ := r.changeEnv(rigAdmin)
		if obs, err := r.handler().Observe(context.Background(), env, e); err != nil || !bytes.Equal(obs.Current.State, e.Before.State) {
			t.Errorf("after the undo the state is %s (%v), want %s", obs.Current.State, err, e.Before.State)
		}
	})
}

// A service that had no container before a deploy has none after its rollback: its
// image may be the one that made the deploy fail.
func TestRollbackMakesNoContainerThatWasNotThere(t *testing.T) {
	const file = "services:\n  app:\n    image: shop:${V}\n  worker:\n    image: shop:${V}\n"
	for name, gone := range map[string][]string{"one service": {"shop-worker"}, "all of them": {"shop-app", "shop-worker"}} {
		t.Run(name, func(t *testing.T) {
			r := newDeployRig(t)
			r.done(refSecrets, SecretsInput{Name: "shop", Env: map[string]string{"V": "7"}})
			r.w.commit(c1, map[string]string{"compose.yaml": file})
			r.mustDeploy("shop", c1)
			for _, c := range gone {
				delete(r.w.containers, c)
			}
			was := r.w.running("shop")
			r.done(refSecrets, SecretsInput{Name: "shop", Env: map[string]string{"V": "99"}})
			r.w.unhealthy["sha256:shop-99-1"] = true
			_, e, err := r.deploy("shop", c1)
			if err == nil || e.State != core.EffectSkipped || !maps.Equal(r.w.running("shop"), was) {
				t.Errorf("effect %s, error %v, the stack runs %v; want what ran before: %v", e.State, err, r.w.running("shop"), was)
			}
		})
	}
}
