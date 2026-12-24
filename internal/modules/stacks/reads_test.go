package stacks

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/platform"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

var (
	refGet        = core.ActionRef{Name: "stacks.stack.get", Version: 1}
	errDockerDown = errors.New("fakeDocker: the daemon does not answer")
)

func (r *rig) get(name string) (StackDetail, error) {
	r.t.Helper()
	raw, err := r.engine.Read(context.Background(), rigAdmin, refGet, json.RawMessage(`{"name":"`+name+`"}`))
	if err != nil {
		return StackDetail{}, err
	}
	var out StackDetail
	if err := json.Unmarshal(raw, &out); err != nil {
		r.t.Fatal(err)
	}
	return out, nil
}

func (r *rig) rawList() string {
	r.t.Helper()
	raw, err := r.engine.Read(context.Background(), rigAdmin, refList, json.RawMessage(`{}`))
	if err != nil {
		r.t.Fatal(err)
	}
	return string(raw)
}

func TestStackReads(t *testing.T) {
	r := newRig(t)
	r.done(refCreate, shopToken)
	r.done(refSecrets, SecretsInput{Name: "shop", Env: map[string]string{"API_KEY": secretAPIKey}, HTTPSUser: secretUser, HTTPSToken: secretToken})
	r.done(refRotate, KeyInput{Name: "shop"})
	r.done(refCreate, CreateInput{Name: "web", URL: "ssh://git@git.example.com/a/web.git", Auth: AuthKey, KnownHosts: testHostKey})
	d := &deployRig{rig: r, w: newWorld(t, r)}
	d.w.commit(c1, map[string]string{"compose.yaml": webCompose})
	d.w.commit(c2, map[string]string{"compose.yaml": webCompose + "    environment:\n      A: \"2\"\n"})
	d.w.commit(c3, map[string]string{"compose.yaml": webCompose + "    environment:\n      A: \"3\"\n"})
	d.mustDeploy("shop", c1)
	r.docker.conts = []dockerapi.ContainerSummary{{ID: "x", State: "exited", Labels: map[string]string{projectLabel: "shop"}}}
	c4 := strings.Repeat("c4", 20)
	commits, _ := json.Marshal([]Commit{{Hash: c4, Subject: "Change c4"}, {Hash: c3, Subject: "Change c3"}, {Hash: c2, Subject: "Change c2"}})
	r.exec(`INSERT INTO stacks_fetch (stack, deployed, head, commits_json, fetched_at, result_code) VALUES ('shop', ?, ?, ?, '2026-12-08T12:05:00Z', 'ok')`,
		c1, c4, string(commits))
	r.exec(`INSERT OR REPLACE INTO stacks_auto (stack, commit_hash, result, code, change_id, at) VALUES ('shop', ?, 'failed', 'stacks.restricted', 'ch-9', '2026-12-08T12:06:00Z')`, c3)

	// hashes are the commits stacks.stack.get names, which count as many as
	// the stack is behind.
	hashes := func() []string {
		t.Helper()
		got, err := r.get("shop")
		if err != nil || got.Commits == nil {
			t.Fatalf("get = %+v, %v; want a list of commits", got, err)
		}
		out := []string{}
		for _, c := range got.Commits {
			out = append(out, c.Hash)
		}
		if n := got.Behind; n != nil && *n != len(out) || n == nil && len(out) != 0 {
			t.Errorf("behind = %v with commits %q, want one number", n, out)
		}
		return out
	}
	if got := hashes(); !slices.Equal(got, []string{c4, c3, c2}) {
		t.Errorf("commits %q, want the last fetch's three, newest first", got)
	}

	list := r.list()
	if len(list) != 2 || list[0].Name != "shop" || list[1].Name != "web" {
		t.Fatalf("list = %+v, want shop and web", list)
	}
	shop := list[0]
	if shop.URL != shopToken.URL || shop.Branch != "main" || shop.Deployed != c1 || shop.DeployedAt != "2026-12-08T12:00:00Z" ||
		shop.Head != c4 || shop.Behind == nil || *shop.Behind != 3 || shop.Trusted || shop.AutoDeploy || shop.AutoDue ||
		shop.Running == nil || *shop.Running != 1 || shop.Containers == nil || *shop.Containers != 2 ||
		shop.FetchedAt != "2026-12-08T12:05:00Z" || shop.FetchResult != fetchOK {
		t.Errorf("shop = %+v", shop)
	}
	if a := shop.Auto; a == nil || *a != (AutoAttempt{Commit: c3, Result: "failed", Code: "stacks.restricted", ChangeID: "ch-9", At: "2026-12-08T12:06:00Z"}) {
		t.Errorf("auto = %+v, want the failed attempt at c3", shop.Auto)
	}
	r.exec("UPDATE stacks_stacks SET auto_deploy = 1")
	if on := r.list(); !on[0].AutoDue || on[1].AutoDue {
		t.Errorf("with auto-deploy on due = %t and %t, want shop's untried head alone", on[0].AutoDue, on[1].AutoDue)
	}
	web := list[1]
	if web.Head != "" || web.Deployed != "" || web.Behind != nil || web.Auto != nil || web.FetchResult != "" || web.Running == nil || *web.Running != 0 {
		t.Errorf("web = %+v, want a stack never deployed, fetched or attempted", web)
	}
	raw := r.rawList()
	if !strings.Contains(raw, `"auto":null`) || strings.Contains(raw, "publicKey") {
		t.Errorf("the list %s gives no null auto, or carries the deploy key", raw)
	}

	d.mustDeploy("shop", c2)
	if b := r.list()[0].Behind; b == nil || *b != 2 {
		t.Errorf("after a deploy of c2 behind = %v, want 2 from the last fetch's commits", b)
	}
	if got := hashes(); !slices.Equal(got, []string{c4, c3}) {
		t.Errorf("after a deploy of c2 commits %q, want those after it", got)
	}
	d.mustDeploy("shop", c3)
	if b := r.list()[0].Behind; b == nil || *b != 1 {
		t.Errorf("after a deploy of c3 behind = %v, want 1", b)
	}
	r.exec(`UPDATE stacks_fetch SET head = ? WHERE stack = 'shop'`, c3)
	if b := r.list()[0].Behind; b == nil || *b != 0 {
		t.Errorf("at the head behind = %v, want 0", b)
	}
	if got := hashes(); len(got) != 0 {
		t.Errorf("at the head commits %q, want none", got)
	}
	one, _ := json.Marshal([]Commit{{Hash: c4, Subject: "Change c4"}})
	r.exec(`UPDATE stacks_fetch SET deployed = ?, head = ?, commits_json = ? WHERE stack = 'shop'`, c3, c4, string(one))
	if b := r.list()[0].Behind; b == nil || *b != 1 {
		t.Errorf("after a fetch at c3 behind = %v, want its 1 commit", b)
	}
	r.exec(`UPDATE stacks_fetch SET deployed = ?, commits_json = '[]', head = ? WHERE stack = 'shop'`, c1, strings.Repeat("c9", 20))
	if b := r.list()[0].Behind; b != nil {
		t.Errorf("behind = %v, want unknown when the deployed commit is not in the last fetch", *b)
	}
	if got := hashes(); len(got) != 0 {
		t.Errorf("commits %q when the last fetch does not hold the deployed one, want none", got)
	}

	got, err := r.get("shop")
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "shop" || got.Deployed != c3 || got.Auto != nil || len(got.Deploys) != 3 {
		t.Errorf("get = %+v, want the list's fields, no auto after a person's deploys, and three deploys", got)
	}
	if dep := got.Deploys[0]; dep.Actor != rigAdmin.Actor || dep.From != c2 || dep.To != c3 || dep.Result != deploySucceeded || dep.ChangeID == "" || dep.At == "" {
		t.Errorf("newest deploy = %+v, want %s's c2 → c3", dep, rigAdmin.Actor)
	}
	if !strings.HasPrefix(got.PublicKey, "ssh-ed25519 ") || got.PublicKey != r.row("shop").PublicKey {
		t.Errorf("public key = %q, want the deploy key's public half", got.PublicKey)
	}
	if len(got.EnvNames) != 1 || got.EnvNames[0] != "API_KEY" || !got.Credentials || got.HostKeyFingerprint != "" {
		t.Errorf("get = %+v, want env name API_KEY, credentials and no fingerprint for https", got)
	}
	webGot, err := r.get("web")
	if err != nil || webGot.HostKeyFingerprint != hostKeyFingerprint(testHostKey) || webGot.HostKeyFingerprint == "" ||
		webGot.Deploys == nil || len(webGot.Deploys) != 0 || webGot.EnvNames == nil || webGot.Credentials {
		t.Errorf("get web = %+v, %v; want the pasted key's fingerprint and empty lists", webGot, err)
	}
	r.leaks([]string{secretAPIKey, secretUser, secretToken, "PRIVATE KEY"}, list, r.rawList(), got)

	_, err = r.get("nope")
	wantCode(t, err, errcode.NotFound)

	t.Run("docker not answering leaves the counts unknown", func(t *testing.T) {
		r.docker.w = nil
		r.docker.conts = nil
		r.docker.versionErr = errDockerDown
		r.docker.listErr = errDockerDown
		shop := r.list()[0]
		if shop.Running != nil || shop.Containers != nil || shop.Deployed != c3 {
			t.Errorf("shop = %+v, want unknown counts and the rest", shop)
		}
	})
}

// stoppedDocker is systemd on a host whose Docker somebody has stopped: it
// waits at the socket.
type stoppedDocker struct{ core.Units }

func (stoppedDocker) State(context.Context, string) (core.UnitState, error) {
	return core.UnitState{LoadState: "loaded", ActiveState: "active", SubState: "listening"}, nil
}

// A connection would start a Docker that somebody has stopped. The fake would
// answer.
func TestContainerCountsLeaveAStoppedDockerAlone(t *testing.T) {
	r := newRig(t)
	if n := r.m.containerCounts(t.Context(), r.env); n == nil {
		t.Fatal("a Docker that runs was not asked")
	}
	r.env.Units = platform.ScopeUnits(stoppedDocker{}, r.m.Manifest())
	if n := r.m.containerCounts(t.Context(), r.env); n != nil {
		t.Errorf("a stopped Docker answered %v", n)
	}
}
