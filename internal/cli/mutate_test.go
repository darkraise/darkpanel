package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/darkraise/darkpanel/internal/core"
)

// planJSON is a Plan answer (spec section 12); host and confirmation ""
// are null, and guards is the JSON list of guards.
func planJSON(planID, action, host, confirmation, guards string) string {
	nullable := func(s string) string {
		if s == "" {
			return "null"
		}
		return fmt.Sprintf("%q", s)
	}
	return fmt.Sprintf(`{"planId":%q,"hostId":%s,"action":%q,"version":1,"inputHash":"ih",`+
		`"diff":[{"op":"+","text":"add %s"},{"op":" ","text":"keep"}],"guards":%s,`+
		`"expiresAt":"2026-10-18T12:05:00Z","confirmation":%s}`,
		planID, nullable(host), action, action, guards, nullable(confirmation))
}

// changeJSON is a Change answer; extra holds the fields after "state".
func changeJSON(id, action, class, state, extra string) string {
	return fmt.Sprintf(`{"id":%q,"hostId":"h1","action":%q,"version":1,"class":%q,"state":%q,"actor":"token:t1",`+
		`"createdAt":"2026-10-18T12:00:00Z","updatedAt":"2026-10-18T12:00:01Z",%s}`, id, action, class, state, extra)
}

const noExtra = `"revertDeadline":null,"output":null,"error":null,"compensatedBy":null`

func TestEveryActionHasACommand(t *testing.T) {
	reg := testRegistry(t)
	root, err := NewRoot(Options{Registry: reg})
	if err != nil {
		t.Fatal(err)
	}
	for _, def := range reg.Actions() {
		cmd, ok := FindCommand(root, def.Spec.Name)
		if !ok {
			t.Errorf("%s has no command", def.Spec.Name)
			continue
		}
		mutating := def.Spec.Class != core.ClassRead
		if (cmd.Flags().Lookup("yes") != nil) != mutating {
			t.Errorf("%s: --yes present %v, want %v", def.Spec.Name, !mutating, mutating)
		}
		if (cmd.Flags().Lookup("confirmation") != nil) != (def.Spec.Class == core.ClassIrreversible || def.Spec.TypedConfirmation) {
			t.Errorf("%s: --confirmation only on irreversible and TypedConfirmation actions", def.Spec.Name)
		}
		if (cmd.Flags().Lookup("confirm") != nil) != (def.Spec.Class == core.ClassRevertible) {
			t.Errorf("%s: --confirm only on revertible actions", def.Spec.Name)
		}
		if (cmd.Flags().Lookup("confirm-timeout") != nil) != (def.Spec.Class == core.ClassRevertible) {
			t.Errorf("%s: --confirm-timeout only on revertible actions", def.Spec.Name)
		}
	}
}

func TestMutatingCompensable(t *testing.T) {
	base := newFakeAPI(t, testToken,
		hostList("h1:web"),
		exchange{method: "POST", path: "/api/v1/hosts/h1/actions/demo.item.add/v1/plan",
			body:  `{"input":{"name":"n1","apiKey":"key-1","passphrase":"pass-1"}}`,
			reply: planJSON("p1", "demo.item.add", "h1", "", `[{"id":"name-free","ok":true,"message":"the name is free"}]`)},
		exchange{method: "POST", path: "/api/v1/hosts/h1/actions/demo.item.add/v1/apply", body: `{"planId":"p1"}`,
			reply: changeJSON("c1", "demo.item.add", "compensable", "completed",
				`"revertDeadline":null,"output":{"id":"i9","token":"tok-secret"},"error":null,"compensatedBy":"demo.item.remove"`)},
	)
	out, errOut, code := cliEnv{env: tokenEnv, stdin: "key-1\npass-1\n"}.run(t,
		"demo", "item", "add", "--name", "n1", "--yes", "--url", base)
	want := "Plan for demo.item.add/v1 on host h1:\n" +
		"  + add demo.item.add\n" +
		"    keep\n" +
		"Guards:\n" +
		"  ok      name-free: the name is free\n" +
		"Change c1: completed\n" +
		"id: i9\n" +
		"token: tok-secret\n" +
		"\nThe token above will not be shown again; store it now.\n"
	if code != 0 || out != want {
		t.Errorf("exit %d\nout %q\nwant %q\nerr %q", code, out, want, errOut)
	}
}

func TestMutatingRevertible(t *testing.T) {
	limits := filepath.Join(t.TempDir(), "limits.json")
	if err := os.WriteFile(limits, []byte(`{"limits":{"max":10}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	input := `{"input":{"limits":{"max":10},"name":"web","port":443}}`
	base := newFakeAPI(t, testToken,
		hostList("h1:web"),
		exchange{method: "POST", path: "/api/v1/hosts/h1/actions/demo.rule.set/v1/plan", body: input,
			reply: planJSON("p2", "demo.rule.set", "h1", "", `[]`)},
		exchange{method: "POST", path: "/api/v1/hosts/h1/actions/demo.rule.set/v1/apply", body: `{"planId":"p2"}`,
			reply: changeJSON("c2", "demo.rule.set", "revertible", "pending",
				`"revertDeadline":"2026-10-18T12:02:00Z","output":{"name":"web","port":443},"error":null,"compensatedBy":null`)},
		hostList("h1:web"),
		exchange{method: "POST", path: "/api/v1/hosts/h1/actions/demo.rule.set/v1/plan", body: input,
			reply: planJSON("p3", "demo.rule.set", "h1", "", `[]`)},
		exchange{method: "POST", path: "/api/v1/hosts/h1/actions/demo.rule.set/v1/apply", body: `{"planId":"p3","confirmNow":true}`,
			reply: changeJSON("c3", "demo.rule.set", "revertible", "confirmed", noExtra)},
	)
	cli := cliEnv{env: tokenEnv}
	args := []string{"demo", "rule", "set", "--name", "web", "--port", "443", "--input", limits, "--yes", "--url", base}
	out, errOut, code := cli.run(t, args...)
	if code != 0 || !strings.Contains(out, "Change c2: pending\n") ||
		!strings.Contains(out, "Confirm it before 2026-10-18T12:02:00Z with: darkpanel change confirm c2\n") ||
		!strings.Contains(out, "name: web\nport: 443\n") {
		t.Errorf("pending: exit %d, out %q, err %q", code, out, errOut)
	}
	out, errOut, code = cli.run(t, append(args, "--confirm")...)
	if code != 0 || !strings.Contains(out, "Change c3: confirmed\n") || strings.Contains(out, "Confirm it before") {
		t.Errorf("--confirm: exit %d, out %q, err %q", code, out, errOut)
	}
}

// TestMutatingConfirmTimeout: --confirm-timeout sends confirmTimeoutSeconds
// with the apply, 0 leaves the server's default, and a value outside 10 to
// 900 is refused before the plan is requested.
func TestMutatingConfirmTimeout(t *testing.T) {
	limits := filepath.Join(t.TempDir(), "limits.json")
	if err := os.WriteFile(limits, []byte(`{"limits":{"max":10}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	input := `{"input":{"limits":{"max":10},"name":"web","port":443}}`
	base := newFakeAPI(t, testToken,
		hostList("h1:web"),
		exchange{method: "POST", path: "/api/v1/hosts/h1/actions/demo.rule.set/v1/plan", body: input,
			reply: planJSON("p4", "demo.rule.set", "h1", "", `[]`)},
		exchange{method: "POST", path: "/api/v1/hosts/h1/actions/demo.rule.set/v1/apply", body: `{"planId":"p4","confirmTimeoutSeconds":300}`,
			reply: changeJSON("c4", "demo.rule.set", "revertible", "pending",
				`"revertDeadline":"2026-10-18T12:05:00Z","output":null,"error":null,"compensatedBy":null`)},
		hostList("h1:web"),
		exchange{method: "POST", path: "/api/v1/hosts/h1/actions/demo.rule.set/v1/plan", body: input,
			reply: planJSON("p5", "demo.rule.set", "h1", "", `[]`)},
		exchange{method: "POST", path: "/api/v1/hosts/h1/actions/demo.rule.set/v1/apply", body: `{"planId":"p5"}`,
			reply: changeJSON("c5", "demo.rule.set", "revertible", "pending",
				`"revertDeadline":"2026-10-18T12:01:00Z","output":null,"error":null,"compensatedBy":null`)},
		hostList("h1:web"),
		exchange{method: "POST", path: "/api/v1/hosts/h1/actions/demo.rule.set/v1/plan", body: input,
			reply: planJSON("p6", "demo.rule.set", "h1", "", `[]`)},
		exchange{method: "POST", path: "/api/v1/hosts/h1/actions/demo.rule.set/v1/apply", body: `{"planId":"p6","confirmTimeoutSeconds":10}`,
			reply: changeJSON("c6", "demo.rule.set", "revertible", "pending",
				`"revertDeadline":"2026-10-18T12:00:10Z","output":null,"error":null,"compensatedBy":null`)},
		hostList("h1:web"),
		exchange{method: "POST", path: "/api/v1/hosts/h1/actions/demo.rule.set/v1/plan", body: input,
			reply: planJSON("p7", "demo.rule.set", "h1", "", `[]`)},
		exchange{method: "POST", path: "/api/v1/hosts/h1/actions/demo.rule.set/v1/apply", body: `{"planId":"p7","confirmTimeoutSeconds":900}`,
			reply: changeJSON("c7", "demo.rule.set", "revertible", "pending",
				`"revertDeadline":"2026-10-18T12:15:00Z","output":null,"error":null,"compensatedBy":null`)},
	)
	cli := cliEnv{env: tokenEnv}
	args := []string{"demo", "rule", "set", "--name", "web", "--port", "443", "--input", limits, "--yes", "--url", base}
	if out, errOut, code := cli.run(t, append(args, "--confirm-timeout", "300")...); code != 0 ||
		!strings.Contains(out, "Confirm it before 2026-10-18T12:05:00Z") {
		t.Errorf("--confirm-timeout 300: exit %d, out %q, err %q", code, out, errOut)
	}
	if out, errOut, code := cli.run(t, append(args, "--confirm-timeout", "0")...); code != 0 || !strings.Contains(out, "Change c5: pending") {
		t.Errorf("--confirm-timeout 0: exit %d, out %q, err %q", code, out, errOut)
	}
	for _, b := range []struct{ secs, change string }{{"10", "c6"}, {"900", "c7"}} {
		if out, errOut, code := cli.run(t, append(args, "--confirm-timeout", b.secs)...); code != 0 || !strings.Contains(out, "Change "+b.change+": pending") {
			t.Errorf("--confirm-timeout %s: exit %d, out %q, err %q", b.secs, code, out, errOut)
		}
	}
	for _, v := range []string{"9", "901", "-10"} {
		_, errOut, code := cli.run(t, append(args, "--confirm-timeout", v)...)
		if code != ExitUsage || !strings.Contains(errOut, "--confirm-timeout must be 10 to 900 seconds, not "+v) {
			t.Errorf("--confirm-timeout %s: exit %d, err %q; want a usage error before any request", v, code, errOut)
		}
	}
}

func TestMutatingIrreversible(t *testing.T) {
	plan := func(id string) exchange {
		return exchange{method: "POST", path: "/api/v1/hosts/h1/actions/demo.item.remove/v1/plan", body: `{"input":{"id":"i1"}}`,
			reply: planJSON(id, "demo.item.remove", "h1", "i1", `[]`)}
	}
	apply := func(id string) exchange {
		return exchange{method: "POST", path: "/api/v1/hosts/h1/actions/demo.item.remove/v1/apply",
			body: `{"planId":"` + id + `","confirmation":"i1"}`, reply: changeJSON("c"+id, "demo.item.remove", "irreversible", "completed", noExtra)}
	}
	base := newFakeAPI(t, testToken,
		hostList("h1:web"), plan("p1"), apply("p1"),
		hostList("h1:web"), plan("p2"),
		hostList("h1:web"), plan("p3"),
		hostList("h1:web"), plan("p4"), apply("p4"),
		hostList("h1:web"), plan("p5"),
	)
	args := []string{"demo", "item", "remove", "--id", "i1", "--url", base}
	cli := cliEnv{env: tokenEnv}
	if out, errOut, code := cli.run(t, append(args, "--yes", "--confirmation", "i1")...); code != 0 || !strings.Contains(out, "Change cp1: completed") {
		t.Errorf("--confirmation: exit %d, out %q, err %q", code, out, errOut)
	}
	if _, errOut, code := cli.run(t, append(args, "--yes", "--confirmation", "i2")...); code != ExitRefused || !strings.Contains(errOut, `"i1"`) {
		t.Errorf("wrong --confirmation: exit %d, err %q", code, errOut)
	}
	if _, errOut, code := cli.run(t, append(args, "--yes")...); code != ExitRefused || !strings.Contains(errOut, "--confirmation i1") {
		t.Errorf("no terminal, no --confirmation: exit %d, err %q", code, errOut)
	}
	term := cliEnv{env: tokenEnv, terminal: true, stdin: "y\ni1\n"}
	if out, errOut, code := term.run(t, args...); code != 0 || !strings.Contains(out, "Change cp4: completed") ||
		errOut != "Apply? [y/N] This cannot be undone. Type i1 to confirm: " {
		t.Errorf("terminal: exit %d, out %q, err %q", code, out, errOut)
	}
	term.stdin = "y\ni2\n"
	if _, errOut, code := term.run(t, args...); code != ExitRefused || !strings.Contains(errOut, "does not match") {
		t.Errorf("terminal, wrong phrase: exit %d, err %q", code, errOut)
	}
}

func TestMutatingRefusals(t *testing.T) {
	plan := func(id, guards string) exchange {
		return exchange{method: "POST", path: "/api/v1/actions/core.token.create/v1/plan", body: `{"input":{"name":"ci","scope":"read"}}`,
			reply: planJSON(id, "core.token.create", "", "", guards)}
	}
	base := newFakeAPI(t, testToken,
		plan("p1", `[{"id":"owner-active","ok":false,"message":"the owner is not active"}]`),
		plan("p2", `[]`),
		plan("p3", `[]`),
		plan("p4", `[]`),
	)
	args := []string{"token", "create", "--name", "ci", "--scope", "read", "--url", base}
	cli := cliEnv{env: tokenEnv}
	if out, errOut, code := cli.run(t, append(args, "--yes")...); code != ExitRefused ||
		!strings.Contains(out, "FAILED  owner-active: the owner is not active") || !strings.Contains(errOut, "owner-active") {
		t.Errorf("failing guard: exit %d, out %q, err %q", code, out, errOut)
	}
	if _, errOut, code := cli.run(t, args...); code != ExitRefused || !strings.Contains(errOut, "--yes") {
		t.Errorf("no terminal: exit %d, err %q", code, errOut)
	}
	for _, answer := range []string{"n\n", ""} {
		_, errOut, code := cliEnv{env: tokenEnv, terminal: true, stdin: answer}.run(t, args...)
		if code != ExitRefused || !strings.Contains(errOut, "not applied") {
			t.Errorf("answer %q: exit %d, err %q", answer, code, errOut)
		}
	}
}

func TestMutatingFailedChangeAndJSON(t *testing.T) {
	base := newFakeAPI(t, testToken,
		exchange{method: "POST", path: "/api/v1/actions/core.token.create/v1/plan", body: `{"input":{"name":"ci","scope":"read"}}`,
			reply: planJSON("p1", "core.token.create", "", "", `[]`)},
		exchange{method: "POST", path: "/api/v1/actions/core.token.create/v1/apply", body: `{"planId":"p1"}`,
			reply: changeJSON("c1", "core.token.create", "compensable", "failed",
				`"revertDeadline":null,"output":null,"error":{"code":"internal","message":"Internal error"},"compensatedBy":"core.token.revoke"`)},
		exchange{method: "POST", path: "/api/v1/actions/core.token.create/v1/plan", body: `{"input":{"name":"ci","scope":"read"}}`,
			reply: planJSON("p2", "core.token.create", "", "", `[]`)},
		exchange{method: "POST", path: "/api/v1/actions/core.token.create/v1/apply", body: `{"planId":"p2"}`,
			reply: changeJSON("c2", "core.token.create", "compensable", "completed", noExtra)},
	)
	args := []string{"token", "create", "--name", "ci", "--scope", "read", "--yes", "--url", base}
	cli := cliEnv{env: tokenEnv}
	if out, errOut, code := cli.run(t, args...); code != ExitError || !strings.Contains(out, "Change c1: failed") ||
		errOut != "darkpanel: change c1 failed: Internal error (internal)\n" {
		t.Errorf("failed change: exit %d, out %q, err %q", code, out, errOut)
	}
	out, errOut, code := cli.run(t, append(args, "--json")...)
	if code != 0 || out != changeJSON("c2", "core.token.create", "compensable", "completed", noExtra)+"\n" ||
		!strings.Contains(errOut, "Plan for core.token.create/v1:") {
		t.Errorf("--json: exit %d, out %q, err %q", code, out, errOut)
	}
}

func TestBreakGlassMutatingUsesTheSocket(t *testing.T) {
	sock := newFakeSocket(t,
		exchange{method: "POST", path: "/api/v1/actions/core.user.delete/v1/plan", body: `{"input":{"username":"bob"}}`,
			reply: planJSON("p1", "core.user.delete", "", "bob", `[{"id":"not-last-admin","ok":true,"message":"another admin remains"}]`)},
		exchange{method: "POST", path: "/api/v1/actions/core.user.delete/v1/apply", body: `{"planId":"p1","confirmation":"bob"}`,
			reply: changeJSON("c1", "core.user.delete", "irreversible", "completed", `"revertDeadline":null,"output":{},"error":null,"compensatedBy":null`)},
	)
	out, errOut, code := cliEnv{}.run(t, "user", "delete", "--username", "bob", "--yes", "--confirmation", "bob", "--socket", sock)
	if code != 0 || !strings.Contains(out, "Change c1: completed\n") {
		t.Errorf("exit %d, out %q, err %q", code, out, errOut)
	}
}

func TestMutatingSanitizesThePlan(t *testing.T) {
	base := newFakeAPI(t, testToken,
		exchange{method: "POST", path: "/api/v1/actions/core.token.create/v1/plan", body: `{"input":{"name":"ci","scope":"read"}}`,
			reply: `{"planId":"p1","hostId":null,"action":"core.token.create","version":1,"inputHash":"ih",` +
				`"diff":[{"op":"+","text":"name \u001b[2Jci\u202e"}],"guards":[{"id":"g\u001b","ok":false,"message":"no\u2066pe"}],` +
				`"expiresAt":"2026-10-18T12:05:00Z","confirmation":null}`},
	)
	out, errOut, code := cliEnv{env: tokenEnv}.run(t, "token", "create", "--name", "ci", "--scope", "read", "--yes", "--url", base)
	if code != ExitRefused || !strings.Contains(out, `  + name \x1b[2Jci\u202e`) || !strings.Contains(out, `FAILED  g\x1b: no\u2066pe`) ||
		strings.ContainsAny(out+errOut, "\x1b\u202e\u2066") {
		t.Errorf("exit %d, out %q, err %q", code, out, errOut)
	}
}

// covPlan is the plan exchange of cov.rule.set on h1 for input, answered
// with guards.
func covPlan(planID, input, guards string) exchange {
	return exchange{method: "POST", path: "/api/v1/hosts/h1/actions/cov.rule.set/v1/plan", body: `{"input":` + input + `}`,
		reply: planJSON(planID, "cov.rule.set", "h1", "", guards)}
}

func TestGuardedInputFlags(t *testing.T) {
	root, err := NewRoot(Options{Registry: testRegistry(t)})
	if err != nil {
		t.Fatal(err)
	}
	cmd, ok := FindCommand(root, "cov.rule.set")
	if !ok {
		t.Fatal("cov.rule.set has no command")
	}
	for _, name := range []string{"guard", "overrides"} {
		if cmd.Flags().Lookup(name) != nil {
			t.Errorf("a guarded action has --%s", name)
		}
	}
	override := cmd.Flags().Lookup("override")
	if override == nil || !strings.Contains(override.Usage, "cov.lockout, cov.other") || strings.Contains(override.Usage, "cov.quota") {
		t.Errorf("--override %+v, want it listing the overridable guards", override)
	}
	if cmd.Flags().Lookup("name") == nil || cmd.Flags().Lookup("input") == nil {
		t.Error("a guarded action lost its own input flags")
	}
	if cmd, _ := FindCommand(root, "demo.item.add"); cmd.Flags().Lookup("override") != nil {
		t.Error("an action without guards has --override")
	}
}

func TestOverrideReplans(t *testing.T) {
	overridden := `[{"id":"cov.lockout","ok":true,"message":"locks you out","overridable":true,"overridden":true}]`
	base := newFakeAPI(t, testToken,
		hostList("h1:web"),
		covPlan("p1", `{"name":"web","overrides":["cov.lockout","cov.other"]}`, overridden),
		exchange{method: "POST", path: "/api/v1/hosts/h1/actions/cov.rule.set/v1/apply", body: `{"planId":"p1"}`,
			reply: changeJSON("c1", "cov.rule.set", "revertible", "pending", noExtra)},
		hostList("h1:web"),
		covPlan("p2", `{"name":"web"}`, `[]`),
		exchange{method: "POST", path: "/api/v1/hosts/h1/actions/cov.rule.set/v1/apply", body: `{"planId":"p2"}`,
			reply: changeJSON("c2", "cov.rule.set", "revertible", "pending", noExtra)},
	)
	cli := cliEnv{env: tokenEnv}
	args := []string{"cov", "rule", "set", "--name", "web", "--yes", "--url", base}
	if out, errOut, code := cli.run(t, append(args, "--override", "cov.lockout", "--override", "cov.other")...); code != 0 ||
		!strings.Contains(out, "Change c1: pending") {
		t.Errorf("--override: exit %d, out %q, err %q", code, out, errOut)
	}
	if out, errOut, code := cli.run(t, args...); code != 0 || !strings.Contains(out, "Change c2: pending") {
		t.Errorf("without --override: exit %d, out %q, err %q", code, out, errOut)
	}
}

func TestFailedOverridableGuardHint(t *testing.T) {
	for _, tc := range []struct {
		guards string
		hint   bool
	}{
		{`[{"id":"cov.lockout","ok":false,"message":"locks you out","overridable":true,"overridden":false}]`, true},
		{`[{"id":"cov.quota","ok":false,"message":"over quota","overridable":false,"overridden":false}]`, false},
	} {
		base := newFakeAPI(t, testToken, hostList("h1:web"), covPlan("p1", `{"name":"web"}`, tc.guards))
		out, errOut, code := cliEnv{env: tokenEnv}.run(t, "cov", "rule", "set", "--name", "web", "--yes", "--url", base)
		if code != ExitRefused || !strings.Contains(out, "FAILED") || !strings.Contains(errOut, "nothing was applied") {
			t.Errorf("%s: exit %d, out %q, err %q; want the guard refused", tc.guards, code, out, errOut)
		}
		if got := strings.Contains(out, "override it with --override cov.lockout\n"); got != tc.hint {
			t.Errorf("%s: hint shown %v, want %v; out %q", tc.guards, got, tc.hint, out)
		}
	}
}

func TestConfirmUnchanged(t *testing.T) {
	base := newFakeAPI(t, testToken,
		hostList("h1:web"),
		covPlan("p1", `{"name":"web","overrides":["cov.lockout"]}`, `[]`),
		exchange{method: "POST", path: "/api/v1/hosts/h1/actions/cov.rule.set/v1/apply", body: `{"planId":"p1","confirmNow":true}`,
			reply: changeJSON("c1", "cov.rule.set", "revertible", "confirmed", noExtra)},
	)
	out, errOut, code := cliEnv{env: tokenEnv}.run(t,
		"cov", "rule", "set", "--name", "web", "--override", "cov.lockout", "--yes", "--confirm", "--url", base)
	if code != 0 || !strings.Contains(out, "Change c1: confirmed") || strings.Contains(out, "Confirm it before") {
		t.Errorf("--confirm with --override: exit %d, out %q, err %q", code, out, errOut)
	}
}

// An invite can be undone (cancel-invite) but still asks for the username:
// the flag exists, and the prompts do not say it cannot be undone.
func TestInviteAsksForItsPhrase(t *testing.T) {
	plan := exchange{method: "POST", path: "/api/v1/actions/core.user.invite/v1/plan",
		body: `{"input":{"role":"member","username":"noor"}}`, reply: planJSON("p1", "core.user.invite", "", "noor", "[]")}
	base := newFakeAPI(t, testToken, plan, plan)
	args := []string{"user", "invite", "--username", "noor", "--role", "member", "--url", base}
	cli := cliEnv{env: tokenEnv}
	if _, errOut, code := cli.run(t, append(args, "--yes")...); code != ExitRefused ||
		!strings.Contains(errOut, "needs its confirmation phrase: pass --confirmation noor") {
		t.Errorf("no terminal, no --confirmation: exit %d, err %q", code, errOut)
	}
	term := cliEnv{env: tokenEnv, terminal: true, stdin: "y\nnobody\n"}
	if _, errOut, code := term.run(t, args...); code != ExitRefused ||
		!strings.HasPrefix(errOut, "Apply? [y/N] Type noor to confirm: ") || strings.Contains(errOut, "cannot be undone") {
		t.Errorf("terminal: exit %d, err %q", code, errOut)
	}
}

type lrInput struct {
	Name string `json:"name" jsonschema_description:"Name."`
}

type lrOutput struct {
	ConnectionString string `json:"connectionString" secret:"true"`
	Password         string `json:"password" secret:"true"`
}

// lrModule is module "lr": an agent-side LongRunning action whose output
// holds two secrets, as databases.instance.create's does.
type lrModule struct{ stepUp bool }

func (m lrModule) Manifest() core.Manifest {
	return core.Manifest{
		ID: "lr", Version: 1, DefaultEnabled: true,
		Actions: []core.ActionDef{
			core.DefineMutating(core.ActionSpec{
				Name: "lr.db.create", Version: 1, Class: core.ClassCompensable, Side: core.SideAgent, Summary: "Create an lr database.",
				LockKeys: []string{"lr"}, ApplyTimeout: 5 * time.Minute, LongRunning: true, ForwardOnly: true, Converges: true, StepUp: m.stepUp,
			}, fixtureHandler[lrInput, lrOutput]{}),
		},
	}
}

func lrRegistry(t *testing.T) *core.Registry {
	t.Helper()
	reg, err := core.NewRegistry(lrModule{})
	if err != nil {
		t.Fatal(err)
	}
	return reg
}

// TestLongRunningSecretOutputTaken shows that the CLI takes a LongRunning
// change's secret output once, after the change completed. The fake API
// fails the test on any request it does not expect, so the cases without
// an output exchange also show that no take is sent; the synchronous
// actions of the other tests show the same.
func TestLongRunningSecretOutputTaken(t *testing.T) {
	const (
		redacted = `"revertDeadline":null,"output":{"connectionString":"[redacted]","password":"[redacted]"},"error":null,"compensatedBy":null`
		values   = `{"connectionString":"postgresql://app:pw-1@darkpanel-db-pg1:5432/app","password":"pw-1"}`
	)
	upTo := func(state, extra string) []exchange {
		return []exchange{
			hostList("h1:web"),
			{method: "POST", path: "/api/v1/hosts/h1/actions/lr.db.create/v1/plan", body: `{"input":{"name":"pg1"}}`,
				reply: planJSON("p1", "lr.db.create", "h1", "", `[]`)},
			{method: "POST", path: "/api/v1/hosts/h1/actions/lr.db.create/v1/apply", body: `{"planId":"p1"}`, status: 202,
				reply: changeJSON("c 1", "lr.db.create", "compensable", "applying", noExtra)},
			{method: "GET", path: "/api/v1/changes/c%201", reply: changeJSON("c 1", "lr.db.create", "compensable", state, extra)},
		}
	}
	take := exchange{method: "POST", path: "/api/v1/changes/c%201/output", reply: `{"value":` + values + `}`}
	args := func(base string, more ...string) []string {
		return append([]string{"lr", "db", "create", "--name", "pg1", "--yes", "--url", base}, more...)
	}
	saved := changePoll
	changePoll = time.Millisecond
	t.Cleanup(func() { changePoll = saved })
	cli := cliEnv{env: tokenEnv, reg: lrRegistry(t)}
	plan := "Plan for lr.db.create/v1 on host h1:\n  + add lr.db.create\n    keep\n"

	t.Run("the values are taken once and shown", func(t *testing.T) {
		base := newFakeAPI(t, testToken, append(upTo("completed", redacted), take)...)
		out, errOut, code := cli.run(t, args(base)...)
		want := plan + "Change c 1: completed\n" +
			"connectionString: postgresql://app:pw-1@darkpanel-db-pg1:5432/app\n" +
			"password: pw-1\n" +
			"\nThe connectionString and password above will not be shown again; store them now.\n"
		if code != 0 || out != want || errOut != "Change c 1: applying\n" {
			t.Errorf("exit %d\nout %q\nwant %q\nerr %q", code, out, want, errOut)
		}
	})

	t.Run("--json prints the change with the taken output", func(t *testing.T) {
		base := newFakeAPI(t, testToken, append(upTo("completed", redacted), take)...)
		out, errOut, code := cli.run(t, args(base, "--json")...)
		want := changeJSON("c 1", "lr.db.create", "compensable", "completed",
			`"revertDeadline":null,"output":`+values+`,"error":null,"compensatedBy":null`) + "\n"
		if code != 0 || out != want {
			t.Errorf("exit %d\nout %q\nwant %q\nerr %q", code, out, want, errOut)
		}
	})

	t.Run("an output already taken", func(t *testing.T) {
		gone := exchange{method: "POST", path: "/api/v1/changes/c%201/output", status: 404, problem: true,
			reply: `{"status":404,"code":"change.not_found","detail":"no change c 1"}`}
		base := newFakeAPI(t, testToken, append(upTo("completed", redacted), gone)...)
		out, errOut, code := cli.run(t, args(base)...)
		want := plan + "Change c 1: completed\nconnectionString: [redacted]\npassword: [redacted]\n"
		wantErr := "Change c 1: applying\nThe secret outputs of change c 1 were already taken or are older than 24 hours; they cannot be shown again.\n"
		if code != 0 || out != want || errOut != wantErr {
			t.Errorf("exit %d\nout %q\nwant %q\nerr %q\nwant %q", code, out, want, errOut, wantErr)
		}
	})

	t.Run("a take that fails says how to take later", func(t *testing.T) {
		down := exchange{method: "POST", path: "/api/v1/changes/c%201/output", status: 503, problem: true,
			reply: `{"status":503,"code":"host.offline","detail":"host h1 is offline"}`}
		base := newFakeAPI(t, testToken, append(upTo("completed", redacted), down)...)
		out, errOut, code := cli.run(t, args(base)...)
		if code != ExitError || !strings.Contains(out, "Change c 1: completed\n") || strings.Contains(out, "will not be shown again") ||
			!strings.Contains(errOut, "host h1 is offline") ||
			!strings.Contains(errOut, "Take the secret outputs within 24 hours with POST /api/v1/changes/c%201/output using the same token.") {
			t.Errorf("exit %d\nout %q\nerr %q", code, out, errOut)
		}
	})

	t.Run("a failed change is not taken", func(t *testing.T) {
		base := newFakeAPI(t, testToken, upTo("failed",
			`"revertDeadline":null,"output":null,"error":{"code":"unavailable","message":"not healthy"},"compensatedBy":null`)...)
		out, errOut, code := cli.run(t, args(base)...)
		if code != ExitError || !strings.Contains(out, "Change c 1: failed") || errOut != "Change c 1: applying\ndarkpanel: change c 1 failed: not healthy (unavailable)\n" {
			t.Errorf("exit %d\nout %q\nerr %q", code, out, errOut)
		}
	})
}

// TestLocalRefusesLongRunningSecrets shows that --local refuses a
// LongRunning action with secret outputs before it plans: the agent socket
// has no take route, so the values would be lost.
func TestLocalRefusesLongRunningSecrets(t *testing.T) {
	sock := newFakeSocket(t)
	out, errOut, code := cliEnv{reg: lrRegistry(t), agentSocket: sock}.run(t, "lr", "db", "create", "--name", "pg1", "--yes", "--local")
	want := "lr.db.create's secret outputs are given out only through the controller API; run it without --local"
	if code != ExitUsage || out != "" || !strings.Contains(errOut, want) {
		t.Errorf("exit %d, out %q, err %q; want a usage error saying %q", code, out, errOut, want)
	}
}

func TestShellWord(t *testing.T) {
	for in, want := range map[string]string{
		"web-1.example": "web-1.example", "web cli two": "'web cli two'", "it's": `'it'\''s'`, "": "''", "$HOME": "'$HOME'", "Büro": "'Büro'",
	} {
		if got := shellWord(in); got != want {
			t.Errorf("shellWord(%q) = %s, want %s", in, got, want)
		}
	}
}

// TestTheConfirmationHintCanBeCopied: a phrase with a space is one word of the flag that the message gives.
func TestTheConfirmationHintCanBeCopied(t *testing.T) {
	base := newFakeAPI(t, testToken, hostList("h1:web"),
		exchange{method: "POST", path: "/api/v1/hosts/h1/actions/demo.item.remove/v1/plan", body: `{"input":{"id":"i1"}}`,
			reply: planJSON("p1", "demo.item.remove", "h1", "web cli two", `[]`)})
	_, errOut, code := cliEnv{env: tokenEnv}.run(t, "demo", "item", "remove", "--id", "i1", "--yes", "--url", base)
	if code != ExitRefused || !strings.Contains(errOut, "pass --confirmation 'web cli two', or run on a terminal") {
		t.Errorf("exit %d, err %q", code, errOut)
	}
}

// TestHostsByNameInTheInput: the actions of the controller take ids of hosts in
// their input, and the command takes names there too, as --host does.
func TestHostsByNameInTheInput(t *testing.T) {
	const id1, id2 = "01M54VR9SG73GX5E56MBCZC941", "01M54VR9SG73GX5E56MBCZC942"
	setMembers := func(body string) []exchange {
		return []exchange{
			{method: "POST", path: "/api/v1/actions/core.group.set-members/v1/plan", body: body,
				reply: planJSON("p1", "core.group.set-members", "", "", `[]`)},
			{method: "POST", path: "/api/v1/actions/core.group.set-members/v1/apply", body: `{"planId":"p1"}`,
				reply: changeJSON("c1", "core.group.set-members", "compensable", "completed", noExtra)},
		}
	}
	url := newFakeAPI(t, testToken, append([]exchange{hostList(id1+":web", id2+":tools")},
		setMembers(`{"input":{"id":"g1","hostIds":["`+id2+`","`+id1+`"]}}`)...)...)
	if _, errOut, code := (cliEnv{env: tokenEnv}).run(t, "group", "set-members", "--id", "g1", "--host-ids", "tools", "--host-ids", id1, "--yes", "--url", url); code != 0 {
		t.Errorf("by name: exit %d, err %q", code, errOut)
	}

	url = newFakeAPI(t, testToken, setMembers(`{"input":{"id":"g1","hostIds":["`+id1+`"]}}`)...)
	if _, errOut, code := (cliEnv{env: tokenEnv}).run(t, "group", "set-members", "--id", "g1", "--host-ids", id1, "--yes", "--url", url); code != 0 {
		t.Errorf("by id: exit %d, err %q", code, errOut)
	}

	url = newFakeAPI(t, testToken, hostList(id1+":web"), exchange{method: "POST", path: "/api/v1/actions/core.module.list/v1/read",
		body: `{"input":{"hostId":"` + id1 + `"}}`, reply: `{"output":{"modules":[]}}`})
	if _, errOut, code := (cliEnv{env: tokenEnv}).run(t, "module", "list", "--host-id", "web", "--url", url); code != 0 {
		t.Errorf("a read by name: exit %d, err %q", code, errOut)
	}

	url = newFakeAPI(t, testToken, hostList(id1+":web"))
	if _, errOut, code := (cliEnv{env: tokenEnv}).run(t, "module", "list", "--host-id", "tools", "--url", url); code != ExitUsage ||
		errOut != "darkpanel: no host \"tools\"; hosts: "+id1+" (web)\n" {
		t.Errorf("an unknown name: exit %d, err %q", code, errOut)
	}
}

// TestWaitNamesTheChangeAndLeavesIt: the change is named as soon as it runs,
// and a signal ends the waiting, says that the change goes on, and is no silent
// death of the command.
func TestWaitNamesTheChangeAndLeavesIt(t *testing.T) {
	saved := changePoll
	changePoll = time.Millisecond
	t.Cleanup(func() { changePoll = saved })
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		cmd, errOut := &cobra.Command{}, &strings.Builder{}
		cmd.SetErr(errOut)
		cmd.SetContext(context.Background())
		read := func(ctx context.Context, _ string) (changeWire, json.RawMessage, error) {
			if err := syscall.Kill(os.Getpid(), sig); err != nil {
				t.Fatal(err)
			}
			<-ctx.Done()
			return changeWire{}, nil, ctx.Err()
		}
		_, _, err := waitChange(cmd, read, changeWire{ID: "c1", State: core.StateApplying}, nil)
		if ExitCode(err) != 130 || !strings.Contains(err.Error(), "change c1 goes on; see how it ends with: darkpanel change show c1") {
			t.Errorf("%v: exit %d, %v", sig, ExitCode(err), err)
		}
		if errOut.String() != "Change c1: applying\n" {
			t.Errorf("%v: standard error %q", sig, errOut)
		}
	}
}

// fullDisk is a standard output that takes nothing.
type fullDisk struct{}

func (fullDisk) Write([]byte) (int, error) { return 0, syscall.ENOSPC }

func TestAnAnswerThatCannotBeWrittenNamesTheChange(t *testing.T) {
	for _, asJSON := range []bool{false, true} {
		cmd := &cobra.Command{}
		cmd.Flags().Bool("json", asJSON, "")
		cmd.Flags().Bool("yes", true, "")
		cmd.SetOut(fullDisk{})
		cmd.SetErr(io.Discard)
		cmd.SetContext(context.Background())
		calls := actionCalls{
			plan: func(context.Context, any) (planWire, error) { return planWire{PlanID: "p1"}, nil },
			apply: func(context.Context, string, string, bool, time.Duration) (changeWire, json.RawMessage, error) {
				return changeWire{ID: "c1", State: core.StateCompleted}, json.RawMessage(`{}`), nil
			},
		}
		err := (&app{}).applyAndShow(cmd, calls, nil, nil)
		if !errors.Is(err, syscall.ENOSPC) || !strings.Contains(err.Error(), "change c1 is completed, but") {
			t.Errorf("json %v: %v", asJSON, err)
		}
	}
}

// A token can never run an action that needs a step-up, so nothing is asked for
// and nothing is sent.
func TestAStepUpActionIsRefusedBeforeItsInput(t *testing.T) {
	reg, err := core.NewRegistry(lrModule{stepUp: true})
	if err != nil {
		t.Fatal(err)
	}
	cli := cliEnv{env: tokenEnv, reg: reg, terminal: true}
	out, errOut, code := cli.run(t, "lr", "db", "create", "--name", "pg1", "--url", newFakeAPI(t, testToken))
	if code != ExitAuth || out != "" || !strings.Contains(errOut, "an API token cannot give") || !strings.Contains(errOut, "as root on the host itself with --local") {
		t.Errorf("exit %d, out %q, err %q", code, out, errOut)
	}
	if out, _, _ := cli.run(t, "lr", "db", "create", "--help"); !strings.Contains(out, "needs an authenticator code") {
		t.Errorf("the help does not say it:\n%s", out)
	}
}
