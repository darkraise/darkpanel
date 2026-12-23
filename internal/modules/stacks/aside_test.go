package stacks

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/platform"
)

// runGit runs a git call of the module with the machine's git, once the
// agent's allowlist would let it: as if its checkout were in TreeDir.
func runGit(ctx context.Context, cmd core.Cmd, out io.Writer) error {
	args := slices.Clone(cmd.Args)
	args[1] = TreeDir + "/shop/" + repoDir
	if !slices.ContainsFunc(platform.ProductionRules(), func(rule platform.ExecRule) bool { return rule.Path == cmd.Path && rule.Match(args) == nil }) {
		return errors.New("no production exec rule allows git " + strings.Join(cmd.Args, " "))
	}
	c := exec.CommandContext(ctx, cmd.Path, cmd.Args...) //nolint:gosec // G204: the module's own vector
	for k, v := range cmd.Env {
		c.Env = append(c.Env, k+"="+v)
	}
	var stderr bytes.Buffer
	c.Stdout, c.Stderr = out, &stderr
	err := c.Run()
	var x *exec.ExitError
	if errors.As(err, &x) {
		return &platform.StreamExit{Path: cmd.Path, Code: x.ExitCode(), Stderr: stderr.String()}
	}
	return err
}

// gitRig is a deploy rig whose stack shop is trusted, so that its containers
// may write in its checkout, and whose checkouts the machine's git makes.
type gitRig struct{ *deployRig }

func newGitRig(t *testing.T) gitRig {
	t.Helper()
	if _, err := os.Stat(platform.GitPath); err != nil {
		t.Skip("this machine has no " + platform.GitPath)
	}
	r := gitRig{newDeployRig(t)}
	r.w.realGit = true
	r.exec("UPDATE stacks_stacks SET trusted = 1 WHERE name = 'shop'")
	return r
}

// commits clones a repository into the checkout of shop whose commits hold
// the given files, one after the other, and answers their ids.
func (r gitRig) commits(trees ...map[string]string) []string {
	r.t.Helper()
	src := r.t.TempDir()
	machineGit(r.t, src, committer, "init", "--quiet")
	machineGit(r.t, src, committer, "symbolic-ref", "HEAD", "refs/heads/main")
	ids := make([]string, 0, len(trees))
	for _, files := range trees {
		machineGit(r.t, src, committer, "rm", "-r", "--quiet", "--force", "--ignore-unmatch", ".")
		write(r.t, src, files)
		machineGit(r.t, src, committer, "add", "--all")
		machineGit(r.t, src, committer, "commit", "--quiet", "--allow-empty", "--message", "a commit")
		ids = append(ids, machineGit(r.t, src, committer, "rev-parse", "HEAD"))
	}
	machineGit(r.t, r.treeDir, committer, "clone", "--quiet", "--no-checkout", src, r.repo("shop"))
	return ids
}

// write writes files below dir. A text that starts with -> is a link.
func write(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, text := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		to, link := strings.CutPrefix(text, "->")
		var err error
		if link {
			err = os.Symlink(to, p)
		} else {
			err = os.WriteFile(p, []byte(text), 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

// held is every file below the directory rel of stack shop but git's own, as
// write takes them, and nil when there is no such directory.
func (r gitRig) held(rel string) map[string]string {
	r.t.Helper()
	root := filepath.Join(r.treeDir, "shop", rel)
	files := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name, _ := filepath.Rel(root, p)
		switch {
		case name == ".git":
			return fs.SkipDir
		case d.IsDir():
			return nil
		case d.Type() == fs.ModeSymlink:
			to, err := os.Readlink(p)
			files[name] = "->" + to
			return err
		}
		b, err := os.ReadFile(p) //nolint:gosec // G304: the test's own tree
		files[name] = string(b)
		return err
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		r.t.Fatal(err)
	}
	return files
}

func (r gitRig) wantHeld(what, rel string, want map[string]string) {
	r.t.Helper()
	if got := r.held(rel); !maps.Equal(got, want) {
		r.t.Errorf("%s holds %q, want %q", what, got, want)
	}
}

// with is files with those of more in their place, without the names whose
// text is "-".
func with(files, more map[string]string) map[string]string {
	out := maps.Clone(files)
	maps.Copy(out, more)
	maps.DeleteFunc(out, func(_, text string) bool { return text == "-" })
	return out
}

// Two commits, and what the containers of the first write in its checkout.
var (
	firstTree = map[string]string{"compose.yaml": webCompose, "state.json": "{}", "conf/app.ini": "debug=0", "dropped.txt": "old",
		"media/.gitkeep": "", "run.sh": "#!/bin/sh\n"}
	secondTree = map[string]string{"compose.yaml": webCompose + "    restart: always\n", "state.json": `{"v":2}`, "conf/app.ini": "debug=0",
		"media/.gitkeep": "", "run.sh": "#!/bin/sh\n", "pgdata": "a file now", "up/index": "new", "notes.txt": "new"}
	// inTheWay is what the second commit has its own of.
	inTheWay = map[string]string{"state.json": "42 users", "conf/app.ini": "debug=1", "dropped.txt": "mine", "media": "->/srv/media",
		"pgdata/base/1": "rows", "up/index": "mine", "notes.txt": "mine"}
	beside = map[string]string{"up/other": "other", "kept/deep/file": "kept"}
)

// used deploys the first commit and lets its containers write.
func (r gitRig) used() (ids []string, checkout map[string]string) {
	r.t.Helper()
	ids = r.commits(firstTree, secondTree)
	r.mustDeploy("shop", ids[0])
	if err := os.RemoveAll(filepath.Join(r.repo("shop"), "media")); err != nil {
		r.t.Fatal(err)
	}
	write(r.t, r.repo("shop"), inTheWay)
	write(r.t, r.repo("shop"), beside)
	if err := os.Chmod(filepath.Join(r.repo("shop"), "run.sh"), 0o700); err != nil { //nolint:gosec // G302: a container made it executable
		r.t.Fatal(err)
	}
	return ids, with(with(firstTree, map[string]string{"media/.gitkeep": "-"}), with(inTheWay, beside))
}

// What containers wrote in the checkout and a commit has its own of is
// named by the plan and moved, not lost, and an undo moves it back.
func TestDeployKeepsWhatContainersWrote(t *testing.T) {
	r := newGitRig(t)
	ids, before := r.used()
	plan, err := r.planDeploy("shop", ids[1])
	if err != nil {
		t.Fatal(err)
	}
	const names = "conf/app.ini, dropped.txt, media, notes.txt, pgdata/, state.json, up/index"
	dir := r.treeDir + "/shop/" + replacedDir
	if !says(plan.Diff, names) || !says(plan.Diff, dir) {
		t.Errorf("the plan %+v does not name what makes way (%s) and where it goes (%s)", plan.Diff, names, dir)
	}
	r.wantHeld("after the plan the checkout", repoDir, before)
	if got := r.held(replacedDir); got != nil {
		t.Errorf("the plan moved %q", got)
	}

	out, e, err := r.deploy("shop", ids[1])
	if err != nil {
		t.Fatal(err)
	}
	if out.Replaced != dir+"/"+e.ChangeID {
		t.Errorf("the output names %q, want %s", out.Replaced, dir+"/"+e.ChangeID)
	}
	r.wantHeld("after the deploy the checkout", repoDir, with(secondTree, beside))
	r.wantHeld("what made way", replacedDir+"/"+e.ChangeID, inTheWay)
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("%s: %v, %v; want it for root alone", dir, info, err)
	}

	// The containers of the second commit write too.
	after := map[string]string{"state.json": "43 users", "up/index": "newer"}
	write(t, r.repo("shop"), after)
	if err := r.undo(e, rigAdmin); err != nil {
		t.Fatal(err)
	}
	r.wantHeld("after the undo the checkout", repoDir, before)
	r.wantHeld("what the undo moved", replacedDir+"/"+e.ChangeID+undoneSuffix, after)
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 2 {
		t.Errorf("%s holds %v (%v), want what the undo moved and its list alone", dir, entries, err)
	}
}

// Somebody may have cleared out what a deploy moved. Its undo leaves the commit
// before with its own files then, not with those of the one that is undone.
func TestUndoWithoutWhatWasMoved(t *testing.T) {
	r := newGitRig(t)
	ids, before := r.used()
	e := r.mustDeploy("shop", ids[1])
	if err := os.Remove(filepath.Join(r.treeDir, "shop", replacedDir, e.ChangeID, "state.json")); err != nil {
		t.Fatal(err)
	}
	if err := r.undo(e, rigAdmin); err != nil {
		t.Fatal(err)
	}
	r.wantHeld("after the undo the checkout", repoDir, with(before, map[string]string{"state.json": firstTree["state.json"]}))
}

// A commit that nothing is in the way of moves nothing.
func TestDeployMovesNothingNeedlessly(t *testing.T) {
	r := newGitRig(t)
	ids := r.commits(firstTree, secondTree)
	r.mustDeploy("shop", ids[0])
	write(t, r.repo("shop"), beside)
	// The policy for untrusted stacks writes a Compose file back.
	write(t, r.repo("shop"), map[string]string{"compose.yaml": checkedHeader + webCompose, "conf/other": "other"})
	if err := os.Remove(filepath.Join(r.repo("shop"), "dropped.txt")); err != nil {
		t.Fatal(err)
	}
	plan, err := r.planDeploy("shop", ids[1])
	if err != nil {
		t.Fatal(err)
	}
	if says(plan.Diff, replacedDir) {
		t.Errorf("the plan %+v moves something", plan.Diff)
	}
	out, e, err := r.deploy("shop", ids[1])
	if err != nil || out.Replaced != "" {
		t.Fatalf("the deploy ended %+v, %v; want nothing moved", out, err)
	}
	if err := r.undo(e, rigAdmin); err != nil {
		t.Fatal(err)
	}
	r.wantHeld("after the undo the checkout", repoDir, with(with(firstTree, beside), map[string]string{"conf/other": "other"}))
	if got := r.held(replacedDir); got != nil {
		t.Errorf("%q was moved", got)
	}
}

// A stack whose first deploy failed has nothing to go back to: what its
// containers wrote stays where the next deploy moved it, and its error says so.
func TestFirstDeployAgainSaysWhereItMoved(t *testing.T) {
	r := newGitRig(t)
	ids := r.commits(firstTree)
	r.w.unhealthy["sha256:nginx-1-1"] = true
	r.w.onPull = func() { write(t, r.repo("shop"), map[string]string{"state.json": "42 users"}) }
	if _, _, err := r.deploy("shop", ids[0]); err == nil {
		t.Fatal("the first deploy passed")
	}
	plan, err := r.planDeploy("shop", ids[0])
	if err != nil {
		t.Fatal(err)
	}
	if !says(plan.Diff, "state.json; it is moved to "+r.treeDir) || says(plan.Diff, "and back by") {
		t.Errorf("the plan %+v does not say that state.json is moved, or says that it comes back", plan.Diff)
	}
	_, e, err := r.deploy("shop", ids[0])
	if dir := replacedDir + "/" + e.ChangeID; err == nil || !strings.Contains(err.Error(), dir) {
		t.Errorf("error %v, want one that names %s", err, dir)
	}
	r.wantHeld("what the deploy moved", replacedDir+"/"+e.ChangeID, map[string]string{"state.json": "42 users"})
}

// A deploy that fails puts back what it moved, and says where it left what
// its own containers wrote.
func TestFailedDeployPutsBackWhatItMoved(t *testing.T) {
	r := newGitRig(t)
	ids, before := r.used()
	r.w.next["nginx:1"], r.w.unhealthy["sha256:bad"] = "sha256:bad", true
	broken := map[string]string{"state.json": "broken"}
	r.w.onPull = func() { write(t, r.repo("shop"), broken) }
	_, e, err := r.deploy("shop", ids[1])
	wantCode(t, err, errcode.Unavailable)
	left := replacedDir + "/" + e.ChangeID + undoneSuffix
	if !strings.Contains(err.Error(), "were put back") || !strings.Contains(err.Error(), r.treeDir+"/shop/"+left) {
		t.Errorf("error %q, want one that names %s", err, left)
	}
	r.wantHeld("after the rollback the checkout", repoDir, before)
	r.wantHeld("what the rollback moved", left, broken)
	r.wantHeld("what the deploy moved", replacedDir+"/"+e.ChangeID, nil)
}

// What somebody put into git's index or committed in the checkout is git's own to
// see, but nothing else has it: a deploy moves it as it does a changed file, and
// an undo moves it back.
func TestDeployKeepsWhatSomebodyStagedOrCommitted(t *testing.T) {
	for _, how := range []string{"staged", "committed"} {
		t.Run(how, func(t *testing.T) {
			r := newGitRig(t)
			second := with(secondTree, map[string]string{"both.txt": "the same"})
			ids := r.commits(firstTree, second)
			r.mustDeploy("shop", ids[0])
			keep := func(files map[string]string) {
				t.Helper()
				write(t, r.repo("shop"), files)
				machineGit(t, r.repo("shop"), committer, "add", "--all")
				if how == "committed" {
					machineGit(t, r.repo("shop"), committer, "commit", "--quiet", "--message", "edited on the host")
				}
			}
			theirs := map[string]string{"state.json": "42 users", "pages/home.md": "written by hand", "dropped.txt": "mine"}
			keep(with(theirs, map[string]string{"both.txt": "the same", "compose.yaml": checkedHeader + webCompose}))
			if how == "committed" {
				if _, err := (stackUpdate{m: r.m}).Plan(context.Background(), r.planEnv(), UpdateInput{Name: "shop"}); err == nil || !strings.Contains(err.Error(), "deploy a commit") {
					t.Errorf("the update answers %v, want a refusal that says to deploy", err)
				}
			}
			plan, err := r.planDeploy("shop", ids[1])
			if err != nil || !says(plan.Diff, "dropped.txt, pages/home.md, state.json; it is moved to") {
				t.Errorf("the plan %+v (%v) does not name what makes way", plan.Diff, err)
			}
			e := r.mustDeploy("shop", ids[1])
			r.wantHeld("after the deploy the checkout", repoDir, second)
			r.wantHeld("what made way", replacedDir+"/"+e.ChangeID, theirs)

			since := map[string]string{"state.json": "43 users", "new.md": "since"}
			keep(since)
			if err := r.undo(e, rigAdmin); err != nil {
				t.Fatal(err)
			}
			r.wantHeld("after the undo the checkout", repoDir, with(firstTree, theirs))
			r.wantHeld("what the undo moved", replacedDir+"/"+e.ChangeID+undoneSuffix, since)
		})
	}

	// Nobody wrote what an admin pulled on the host or a first deploy that failed
	// left there.
	t.Run("another commit of the branch", func(t *testing.T) {
		r := newGitRig(t)
		ids := r.commits(firstTree, secondTree)
		r.w.unhealthy["sha256:nginx-1-1"] = true
		if _, _, err := r.deploy("shop", ids[0]); err == nil {
			t.Fatal("the first deploy passed")
		}
		if got := r.held(replacedDir); got != nil {
			t.Errorf("the first deploy left %q", got)
		}
		r.w.unhealthy["sha256:nginx-1-1"] = false
		if out, _, err := r.deploy("shop", ids[1]); err != nil || out.Replaced != "" {
			t.Errorf("the deploy ended %+v, %v; want nothing moved", out, err)
		}
	})
}

// cutOff runs a deploy of commit that ends in at, as when the host loses its
// power, and answers its effect.
func (r gitRig) cutOff(commit string, at *func()) core.Effect {
	r.t.Helper()
	*at = func() { panic("the power is gone") }
	defer func() { *at = nil }()
	env, j := r.changeEnv(rigAdmin)
	func() {
		defer func() { _ = recover() }()
		_, err := r.handler().Task(context.Background(), env, DeployInput{Name: "shop", Commit: commit})
		r.t.Errorf("the deploy ended: %v", err)
	}()
	list, err := j.List(context.Background())
	if err != nil || len(list) != 1 {
		r.t.Fatalf("effects %+v, %v; want one", list, err)
	}
	return list[0]
}

// observed is what the engine sees of e.
func (r gitRig) observed(e core.Effect) core.StateDoc {
	r.t.Helper()
	obs, err := r.handler().Observe(context.Background(), r.planEnv(), e)
	if err != nil {
		r.t.Fatal(err)
	}
	return obs.Current
}

// A deploy that was cut off once it touched the checkout is no deploy that did
// nothing: the old containers start on the files of the new commit. Its undo puts
// all of it back.
func TestDeployCutOffNeedsItsUndo(t *testing.T) {
	for name, move := range map[string]bool{"with files moved": true, "with nothing moved": false} {
		t.Run(name, func(t *testing.T) {
			r := newGitRig(t)
			var ids []string
			before := firstTree
			if move {
				ids, before = r.used()
			} else {
				ids = r.commits(firstTree, secondTree)
				r.mustDeploy("shop", ids[0])
			}
			e := r.cutOff(ids[1], &r.w.onPull)
			found := r.observed(e)
			if bytes.Equal(found.State, e.Before.State) || e.State != core.EffectIntended {
				t.Fatalf("effect %s; the engine finds %s, as before the deploy", e.State, found.State)
			}
			plan, err := r.planDeploy("shop", ids[0])
			if err != nil || says(plan.Diff, "did not bring back") != move || move && !says(plan.Diff, "pgdata/, state.json, up/index in "+r.treeDir+"/shop/"+replacedDir+"/"+e.ChangeID) {
				t.Errorf("the next plan %+v (%v), want what was left named: %t", plan.Diff, err, move)
			}

			// The containers write before somebody undoes it.
			since := map[string]string{"state.json": "0 users"}
			write(t, r.repo("shop"), since)
			e.State, e.Post = core.EffectMade, &found
			if now := r.observed(e); !bytes.Equal(now.State, found.State) {
				t.Errorf("the undo finds %s and stops, want %s", now.State, found.State)
			}
			if err := r.undo(e, rigAdmin); err != nil {
				t.Fatal(err)
			}
			r.wantHeld("after the undo the checkout", repoDir, before)
			r.wantHeld("what the undo moved", replacedDir+"/"+e.ChangeID+undoneSuffix, since)
			r.wantHeld("what the deploy moved", replacedDir+"/"+e.ChangeID, nil)
			e.State, e.UndoTo = core.EffectUndoing, &e.Before
			if now := r.observed(e); !bytes.Equal(now.State, e.Before.State) {
				t.Errorf("the undo left %s, want %s", now.State, e.Before.State)
			}
			if r.deployedNow("shop") != ids[0] {
				t.Errorf("the stack is said to run %s", r.deployedNow("shop"))
			}
		})
	}
}

// git that was killed leaves its lock, with which it checks nothing out, and not
// the commit before either.
func TestDeployRefusedWhileGitIsLocked(t *testing.T) {
	r := newGitRig(t)
	ids, before := r.used()
	lock := filepath.Join(r.repo("shop"), ".git", "index.lock")
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, perr := r.planDeploy("shop", ids[1])
	_, e, derr := r.deploy("shop", ids[1])
	for _, err := range []error{perr, derr} {
		wantCode(t, err, errcode.ChangeBusy)
		if !core.IsDefinite(err) || !strings.Contains(err.Error(), lock) {
			t.Errorf("error %v, want a definite one that names %s", err, lock)
		}
	}
	r.wantHeld("the checkout", repoDir, before)
	if got := r.held(replacedDir); got != nil || e.State != "" {
		t.Errorf("%q was moved, effect %q", got, e.State)
	}
}

// When neither commit can be checked out, what the deploy moved is back all the
// same, and the undo does the rest once git can write again.
func TestCheckoutThatCannotGoBack(t *testing.T) {
	r := newGitRig(t)
	ids, before := r.used()
	var gone [][2]string
	for _, file := range []string{ids[1] + ":up/index", ids[0] + ":conf/app.ini"} {
		blob := machineGit(t, r.repo("shop"), committer, "rev-parse", file)
		from := filepath.Join(r.repo("shop"), ".git", "objects", blob[:2], blob[2:])
		gone = append(gone, [2]string{from, filepath.Join(t.TempDir(), "blob")})
		if err := os.Rename(from, gone[len(gone)-1][1]); err != nil {
			t.Fatal(err)
		}
	}
	_, e, err := r.deploy("shop", ids[1])
	if err == nil || !strings.Contains(err.Error(), "could not be checked out again") || strings.Contains(err.Error(), replacedDir) {
		t.Fatalf("error %v, want one that says so and names no directory", err)
	}
	for _, name := range []string{"state.json", "pgdata/base/1", "dropped.txt", "notes.txt"} {
		if got := r.repoFile("shop", name); got != before[name] {
			t.Errorf("%s reads %q, want %q", name, got, before[name])
		}
	}
	found := r.observed(e)
	if e.State != core.EffectIntended || bytes.Equal(found.State, e.Before.State) {
		t.Fatalf("effect %s; the engine finds %s, want the change to need its undo", e.State, found.State)
	}
	for _, g := range gone {
		if err := os.Rename(g[1], g[0]); err != nil {
			t.Fatal(err)
		}
	}
	e.State, e.Post = core.EffectMade, &found
	if err := r.undo(e, rigAdmin); err != nil {
		t.Fatal(err)
	}
	r.wantHeld("after the undo the checkout", repoDir, before)
	if got := r.held(replacedDir); got != nil {
		t.Errorf("%q is left", got)
	}
}

// A checkout that fails half way leaves the files of two commits.
func TestRefusedDeployPutsBackWhatItMoved(t *testing.T) {
	r := newGitRig(t)
	ids, before := r.used()
	blob := machineGit(t, r.repo("shop"), committer, "rev-parse", ids[1]+":up/index")
	if err := os.Remove(filepath.Join(r.repo("shop"), ".git", "objects", blob[:2], blob[2:])); err != nil {
		t.Fatal(err)
	}
	_, e, err := r.deploy("shop", ids[1])
	if err == nil || !strings.Contains(err.Error(), "nothing was pulled or started") {
		t.Fatalf("error %v, want the refusal", err)
	}
	if e.State != core.EffectSkipped || r.deployedNow("shop") != ids[0] {
		t.Errorf("effect %s, deployed %s; want nothing done", e.State, r.deployedNow("shop"))
	}
	r.wantHeld("after the refusal the checkout", repoDir, before)
	r.wantHeld("what the deploy moved", replacedDir+"/"+e.ChangeID, nil)
}

// An undo that is run again, since the containers did not get healthy the
// first time, leaves alone what they wrote in between.
func TestUndoRunAgainMovesNothing(t *testing.T) {
	r := newGitRig(t)
	ids, before := r.used()
	first := r.w.running("shop")["web"]
	r.w.next["nginx:1"] = "sha256:next"
	e := r.mustDeploy("shop", ids[1])
	r.w.unhealthy[first] = true
	if err := r.undo(e, rigAdmin); err == nil {
		t.Fatal("the undo passed though the container never got healthy")
	}
	r.wantHeld("after the first undo the checkout", repoDir, before)
	since := map[string]string{"state.json": "44 users", "up/other": "more"}
	write(t, r.repo("shop"), since)
	r.w.unhealthy[first] = false
	if err := r.undo(e, rigAdmin); err != nil {
		t.Fatal(err)
	}
	r.wantHeld("after the second undo the checkout", repoDir, with(before, since))
}

// A deploy of the commit that runs resets its files, and its undo gives
// back what the containers had made of them.
func TestDeployOfTheSameCommitKeepsWhatContainersWrote(t *testing.T) {
	r := newGitRig(t)
	ids := r.commits(firstTree)
	r.mustDeploy("shop", ids[0])
	write(t, r.repo("shop"), map[string]string{"state.json": "42 users"})
	e := r.mustDeploy("shop", ids[0])
	r.wantHeld("after the deploy the checkout", repoDir, firstTree)
	write(t, r.repo("shop"), map[string]string{"state.json": "1 user"})
	if err := r.undo(e, rigAdmin); err != nil {
		t.Fatal(err)
	}
	r.wantHeld("after the undo the checkout", repoDir, with(firstTree, map[string]string{"state.json": "42 users"}))
	r.wantHeld("what the undo moved", replacedDir+"/"+e.ChangeID+undoneSuffix, map[string]string{"state.json": "1 user"})
}

// git leaves the directory of a submodule alone, which Darkpanel does not
// fetch, but somebody on the host may have.
func TestDeployLeavesSubmodulesAlone(t *testing.T) {
	r := newGitRig(t)
	ids := r.commits(firstTree)
	repo := r.repo("shop")
	link := func(to string) string {
		t.Helper()
		machineGit(t, repo, committer, "update-index", "--add", "--cacheinfo", "160000,"+to+",vendor/lib")
		tree := machineGit(t, repo, committer, "write-tree")
		return machineGit(t, repo, committer, "commit-tree", "-p", ids[0], "-m", "a submodule", tree)
	}
	r.mustDeploy("shop", ids[0])
	first, second := link(ids[0]), link(strings.Repeat("ab", 20))
	machineGit(t, repo, gitEnv(stackCtx{}), "checkout", "--force", "--detach", ids[0])
	r.mustDeploy("shop", first)
	write(t, repo, map[string]string{"vendor/lib/file": "theirs"})
	machineGit(t, repo+"/vendor/lib", committer, "init", "--quiet")
	machineGit(t, repo+"/vendor/lib", committer, "commit", "--quiet", "--allow-empty", "--message", "theirs")
	for _, commit := range []string{second, first} {
		if out, _, err := r.deploy("shop", commit); err != nil || out.Replaced != "" {
			t.Errorf("the deploy ended %+v, %v; want nothing moved", out, err)
		}
	}
	if got := r.repoFile("shop", "vendor/lib/file"); got != "theirs" {
		t.Errorf("the submodule's file reads %q", got)
	}
}

type failingRename struct {
	core.TreeFiles
	left *int
}

func (f failingRename) Rename(from, to string) error {
	if *f.left--; *f.left == 0 {
		return errors.New("platform: move: device or resource busy")
	}
	return f.TreeFiles.Rename(from, to)
}

// What cannot be moved keeps the commit from being checked out, and what was
// moved before it is back.
func TestSetAsideIsAllOrNothing(t *testing.T) {
	r := newGitRig(t)
	ids, before := r.used()
	st := r.checkoutCtx()
	left := 4
	st.tree = failingRename{st.tree, &left}
	err := st.setAside(context.Background(), ids[1], ids[0], "c-1")
	if !core.IsDefinite(err) || !strings.Contains(err.Error(), "device or resource busy") || !strings.Contains(err.Error(), "notes.txt") {
		t.Errorf("error %v, want a definite one that names the file and says why", err)
	}
	r.wantHeld("the checkout", repoDir, before)
	if got := r.held(replacedDir); got != nil {
		t.Errorf("%q is left", got)
	}
}

// A container that may write to the checkout can point its branch at a commit
// that is not there. That ends the look, and does not begin it again.
func TestStagedWithoutTheBranchsCommit(t *testing.T) {
	r := newGitRig(t)
	ids, _ := r.used()
	st, gone := r.checkoutCtx(), strings.Repeat("1", 40)
	if _, err := st.staged(context.Background(), gone); err != nil {
		t.Errorf("a commit that a fresh clone lacks: %v, want a look against the branch instead", err)
	}
	write(t, r.repo("shop"), map[string]string{".git/refs/remotes/origin/main": gone + "\n"})
	for _, commit := range []string{gone, ""} {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		if _, err := st.staged(ctx, commit); err == nil || !strings.Contains(err.Error(), "bad object") {
			t.Errorf("staged against %q: %v, want what git says", commit, err)
		}
		cancel()
	}
	if _, err := st.staged(context.Background(), ids[0]); err != nil {
		t.Errorf("staged against the commit that is there: %v", err)
	}
}

func (r gitRig) checkoutCtx() stackCtx {
	r.t.Helper()
	row := r.row("shop")
	st, err := r.m.checkoutCtx(r.planEnv(), *row)
	if err != nil {
		r.t.Fatal(err)
	}
	return st
}

// What a container wrote since the commit went back is not overwritten: a
// database that found its directory missing may have made a new one.
func TestBringBackOverwritesNothing(t *testing.T) {
	r := newGitRig(t)
	ids, before := r.used()
	st, ctx := r.checkoutCtx(), context.Background()
	for _, step := range []func() error{
		func() error { return st.setAside(ctx, ids[1], ids[0], "c-1") },
		func() error { return checkout(ctx, st, ids[1]) },
		func() error { return checkout(ctx, st, ids[0]) },
	} {
		if err := step(); err != nil {
			t.Fatal(err)
		}
	}
	fresh := map[string]string{"pgdata/base/1": "no rows", "notes.txt": "a new one", "state.json": "0 users"}
	write(t, r.repo("shop"), fresh)
	if err := st.goBack(ctx, ids[0], ids[1], "c-1", "c-1"+undoneSuffix, false); err != nil {
		t.Fatal(err)
	}
	r.wantHeld("the checkout", repoDir, before)
	r.wantHeld("what stood in the way", replacedDir+"/c-1"+undoneSuffix, fresh)
}

// deleteGitRig is deleteRig with a checkout that the machine's git made of
// firstTree.
func deleteGitRig(t *testing.T) gitRig {
	t.Helper()
	if _, err := os.Stat(platform.GitPath); err != nil {
		t.Skip("this machine has no " + platform.GitPath)
	}
	r := gitRig{&deployRig{rig: deleteRig(t)}}
	r.run.realGit = true
	if err := os.RemoveAll(r.repo("shop")); err != nil {
		t.Fatal(err)
	}
	ids := r.commits(firstTree)
	machineGit(t, r.repo("shop"), gitEnv(stackCtx{}), "checkout", "--quiet", "--force", "--detach", ids[0])
	return r
}

// A delete that is to keep the data keeps what containers wrote in the
// checkout too, and one that is not to names it.
func TestDeleteKeepsWhatContainersWrote(t *testing.T) {
	in, all := DeleteInput{Name: "shop"}, DeleteInput{Name: "shop", DeleteData: true}
	const names = "pgdata/, state.json"
	used := func(t *testing.T) (r gitRig, repo string) {
		r = deleteGitRig(t)
		r.exec("UPDATE stacks_stacks SET trusted = 1 WHERE name = 'shop'")
		write(t, r.repo("shop"), map[string]string{"pgdata/base/1": "rows", "state.json": "42 users"})
		write(t, filepath.Join(r.treeDir, "shop"), map[string]string{replacedDir + "/c-1/old": "older", "pgdata2/base": "beside the checkout",
			planDirPrefix + "1/f": "", "." + envFileName + ".darkpanel-0a1b": "API_KEY=" + secretAPIKey})
		return r, r.treeDir + "/shop/" + repoDir
	}

	t.Run("by default", func(t *testing.T) {
		r, repo := used(t)
		pv, out := r.deleted(in)
		for _, want := range []string{repo + " is kept", names, r.treeDir + "/shop/pgdata2", r.treeDir + "/shop/" + replacedDir} {
			if !says(pv.Diff, want) {
				t.Errorf("the plan %+v does not say %q", pv.Diff, want)
			}
		}
		if slices.ContainsFunc(pv.Diff, func(l core.DiffLine) bool { return l.Op == "-" && strings.Contains(l.Text, repo) }) {
			t.Errorf("the plan %+v removes the checkout", pv.Diff)
		}
		dir := r.treeDir + "/shop/"
		if want := []string{dir + dataDir, dir + "pgdata2", dir + replacedDir, repo}; !slices.Equal(out.KeptPaths, want) {
			t.Errorf("kept %q, want %q", out.KeptPaths, want)
		}
		entries, err := os.ReadDir(filepath.Join(r.treeDir, "shop"))
		if err != nil || len(entries) != 4 {
			t.Errorf("%v (%v) are left, want what is kept and none of Darkpanel's own files", entries, err)
		}
		r.wantHeld("the checkout", repoDir, with(firstTree, map[string]string{"pgdata/base/1": "rows", "state.json": "42 users"}))
	})

	// Darkpanel may have deployed what is checked out, or never, or that before
	// somebody made the clone anew.
	for how, deployed := range map[string]string{"staged": "HEAD", "committed": "HEAD", "staged, never deployed": "", "committed, never deployed": "",
		"committed in another clone": strings.Repeat("ab", 20)} {
		t.Run("what somebody "+how, func(t *testing.T) {
			r := deleteGitRig(t)
			repo := r.treeDir + "/shop/" + repoDir
			if deployed == "HEAD" {
				deployed = machineGit(t, repo, committer, "rev-parse", "HEAD")
			}
			if deployed != "" {
				r.exec(`INSERT INTO stacks_deploys (stack, change_id, actor, to_commit, result, at) VALUES ('shop', 'c-1', 'user:a', '` + deployed + `', 'succeeded', '')`)
			}
			write(t, repo, map[string]string{"state.json": "42 users", "pages/home.md": "written by hand"})
			machineGit(t, repo, committer, "add", "--all")
			if strings.HasPrefix(how, "committed") {
				machineGit(t, repo, committer, "commit", "--quiet", "--message", "edited on the host")
			}
			pv, out := r.deleted(in)
			if !says(pv.Diff, repo+" is kept") || !says(pv.Diff, "pages/home.md, state.json") || !slices.Contains(out.KeptPaths, repo) {
				t.Errorf("the plan %+v and the output %+v, want the checkout kept for what is in it", pv.Diff, out)
			}
		})
	}

	t.Run("with the data", func(t *testing.T) {
		r, repo := used(t)
		pv, out := r.deleted(all)
		if !says(pv.Diff, names) || !says(pv.Diff, "last successful backup of "+repo+": never backed up") || !says(pv.Diff, "pgdata2") || says(pv.Diff, "is kept") {
			t.Errorf("the plan %+v does not name what is lost and its last backup", pv.Diff)
		}
		if _, _, ok := r.mode("shop"); ok || len(out.KeptPaths) != 0 {
			t.Errorf("the stack's directory is still there, or %q is said to be", out.KeptPaths)
		}
	})

	// What containers write goes on while a person reads the plan.
	t.Run("a plan holds while containers write", func(t *testing.T) {
		r, _ := used(t)
		pv, err := r.plan(refDelete, all)
		if err != nil {
			t.Fatal(err)
		}
		write(t, r.repo("shop"), map[string]string{"pgdata/base/2": "rows", "conf/app.ini": "debug=1", "up/new": "new"})
		if _, err := r.engine.Apply(context.Background(), rigAdmin, pv.PlanID, core.ApplyOptions{Confirmation: "shop"}); err != nil {
			t.Errorf("the plan no longer holds: %v", err)
		}
	})
	t.Run("a plan that names nothing takes nothing", func(t *testing.T) {
		r := deleteGitRig(t)
		pv, err := r.plan(refDelete, all)
		if err != nil {
			t.Fatal(err)
		}
		write(t, r.repo("shop"), map[string]string{"pgdata/base/1": "rows"})
		_, err = r.engine.Apply(context.Background(), rigAdmin, pv.PlanID, core.ApplyOptions{Confirmation: "shop"})
		wantCode(t, err, errcode.PlanStateChanged)
	})

	// Not even by Darkpanel, which writes the Compose files of an untrusted
	// stack back before the down.
	t.Run("nothing written", func(t *testing.T) {
		r := deleteGitRig(t)
		pv, out := r.deleted(in)
		if !says(pv.Diff, r.treeDir+"/shop/"+repoDir+" and ") || !slices.Equal(out.KeptPaths, []string{r.treeDir + "/shop/" + dataDir}) {
			t.Errorf("the plan %+v and the output %+v, want the checkout removed", pv.Diff, out)
		}
		if _, _, ok := r.mode("shop/" + repoDir); ok {
			t.Error("the checkout is still there")
		}
	})

	t.Run("a submodule somebody fetched", func(t *testing.T) {
		r := deleteGitRig(t)
		machineGit(t, r.repo("shop"), committer, "update-index", "--add", "--cacheinfo", "160000,"+strings.Repeat("ab", 20)+",vendor/lib")
		write(t, r.repo("shop"), map[string]string{"vendor/lib/file": "theirs"})
		if pv, out := r.deleted(in); !says(pv.Diff, "vendor/lib/") || len(out.KeptPaths) != 2 {
			t.Errorf("the plan %+v and the output %+v, want the checkout kept for the submodule", pv.Diff, out)
		}
	})

	t.Run("a checkout git cannot read", func(t *testing.T) {
		r, repo := used(t)
		r.run.gitErr = &platform.StreamExit{Code: 128, Stderr: "fatal: detected dubious ownership in repository"}
		pv, out := r.deleted(in)
		if !says(pv.Diff, repo+" is kept") || !says(pv.Diff, "dubious ownership") || !slices.Contains(out.KeptPaths, repo) {
			t.Errorf("the plan %+v and the output %+v, want the checkout kept, and why", pv.Diff, out)
		}
	})
}
