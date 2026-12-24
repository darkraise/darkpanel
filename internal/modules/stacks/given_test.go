package stacks

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

func TestGiven(t *testing.T) {
	cfg := func(content, more string) []byte {
		return []byte(`{"services": {
			"web": {"image": "nginx:1", "configs": [{"source": "greet", "target": "/greet"}], "secrets": ["tok"]},
			"db": {"image": "postgres:17", "secrets": [{"source": "tok"}]},
			"files": {"image": "nginx:1", "secrets": [{"source": "cert"}]},
			"plain": {"image": "nginx:1"}` + more + `},
			"configs": {"greet": {"name": "shop_greet", "content": "` + content + `"}},
			"secrets": {"tok": {"name": "shop_tok", "environment": "TOK"}, "cert": {"file": "/srv/cert"}}}`)
	}
	of := func(key string, cfg []byte, tok string) map[string]string {
		t.Helper()
		got, err := given([]byte(key), cfg, map[string]string{"TOK": tok, "OTHER": tok})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	was := of("k", cfg("hallo", ""), "placeholder-1")
	if got := slices.Sorted(maps.Keys(was)); !slices.Equal(got, []string{"db", "web"}) {
		t.Fatalf("services %q, want the two that are given a value", got)
	}
	for name, tc := range map[string]struct {
		now     map[string]string
		web, db bool // whether it changed
	}{
		"nothing":        {of("k", cfg("hallo", `, "new": {"image": "x"}`), "placeholder-1"), false, false},
		"a config":       {of("k", cfg("moin", ""), "placeholder-1"), true, false},
		"an env value":   {of("k", cfg("hallo", ""), "placeholder-2"), true, true},
		"the host's key": {of("other", cfg("hallo", ""), "placeholder-1"), true, true},
	} {
		if web, db := tc.now["web"] != was["web"], tc.now["db"] != was["db"]; web != tc.web || db != tc.db {
			t.Errorf("%s: web changed %v and db %v, want %v and %v", name, web, db, tc.web, tc.db)
		}
	}
	for _, v := range was {
		if strings.Contains(v, "placeholder") || len(v) != 64 {
			t.Errorf("fingerprint %q", v)
		}
	}
}

const givenCompose = `services:
  web:
    image: nginx:1
    secrets: [tok]
  side:
    image: nginx:1
secrets:
  tok:
    environment: TOK
`

// A value that Compose does not compare reaches the containers with the next
// deploy, update, rollback or undo, and a service whose values are the same
// keeps its containers.
func TestStackGivesAChangedValue(t *testing.T) {
	r := newDeployRig(t)
	r.w.commit(c1, map[string]string{"compose.yaml": givenCompose})
	set := func(v string) {
		r.t.Helper()
		r.done(refSecrets, SecretsInput{Name: "shop", Env: map[string]string{"TOK": v}})
	}
	set("placeholder-1")
	const anew = "up -d --no-build --force-recreate -- web"
	const back = "up -d --no-build --pull missing --force-recreate -- web"
	events := func(when, want string, run func()) {
		t.Helper()
		at := r.w.mark()
		run()
		got := slices.DeleteFunc(r.w.since(at), func(e string) bool { return !strings.Contains(e, "--force-recreate") })
		if strings.Join(got, ", ") != want {
			t.Errorf("%s made anew by %q, want %q", when, got, want)
		}
	}
	line := func(plan func() (core.PlanOutcome, error), want string) {
		t.Helper()
		out, err := plan()
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, l := range out.Diff {
			if strings.Contains(l.Text, givenChange) {
				got = append(got, l.Text)
			}
		}
		if strings.Join(got, ", ") != want {
			t.Errorf("the plan says %q, want %q", got, want)
		}
	}
	deployed := func(commit string) func() (core.PlanOutcome, error) {
		return func() (core.PlanOutcome, error) { return r.planDeploy("shop", commit) }
	}
	updated := func() (core.PlanOutcome, error) {
		return r.updater().Plan(context.Background(), r.planEnv(), UpdateInput{Name: "shop"})
	}
	const says = "service web: configuration changed (" + givenChange + ")"

	events("a first deploy", "", func() { r.mustDeploy("shop", c1) })
	line(deployed(c1), "")
	events("the same deploy", "", func() { r.mustDeploy("shop", c1) })

	set("placeholder-2")
	line(deployed(c1), says)
	line(updated, says)
	var e core.Effect
	events("a deploy with a new value", anew, func() { e = r.mustDeploy("shop", c1) })
	events("its undo, which leaves the value", "", func() {
		if err := r.undo(e, rigAdmin); err != nil {
			t.Fatal(err)
		}
	})

	set("placeholder-3")
	events("an update with a new value", anew, func() {
		if _, _, err := r.update("shop"); err != nil {
			t.Fatal(err)
		}
	})
	line(updated, "")

	// The containers of a deploy that fails got the new value, and those of the
	// rollback need the one that the previous commit has.
	r.w.commit(c2, map[string]string{"compose.yaml": strings.Replace(givenCompose, "environment: TOK", "environment: NEW", 1)})
	r.w.next["nginx:1"], r.w.unhealthy["sha256:next"] = "sha256:next", true
	events("a failed deploy and its rollback", anew+", "+back, func() {
		_, _, err := r.deploy("shop", c2)
		wantCode(t, err, errcode.Unavailable)
	})
	line(updated, "")
	delete(r.w.unhealthy, "sha256:next")

	r.exec("UPDATE stacks_stacks SET given_json = '{}'")
	line(updated, strings.Replace(says, "(", "(perhaps ", 1))
	events("a deploy that knows nothing of the containers", anew, func() { r.mustDeploy("shop", c1) })
}
