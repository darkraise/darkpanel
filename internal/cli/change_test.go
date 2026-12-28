package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
)

func TestChangeList(t *testing.T) {
	pending := changeJSON("c1", "demo.rule.set", "revertible", "pending",
		`"object":"web server","revertDeadline":"2026-10-18T12:02:00Z","output":{"name":"web"},"error":null,"compensatedBy":null`)
	base := newFakeAPI(t, testToken,
		exchange{method: "GET", path: "/api/v1/changes?limit=5&state=pending", reply: `{"changes":[` + pending + `]}`},
		hostList("h1:web"),
		exchange{method: "GET", path: "/api/v1/changes?before=c9&hostId=h1", reply: `{"changes":[]}`},
		exchange{method: "GET", path: "/api/v1/changes", reply: `{"changes":[` + pending + `]}`},
		exchange{method: "GET", path: "/api/v1/changes", reply: `{"changes":[],"missingHosts":["h2","h3"]}`},
	)
	cli := cliEnv{env: tokenEnv}
	out, errOut, code := cli.run(t, "change", "list", "--state", "pending", "--limit", "5", "--url", base)
	want := "id  hostId  action         object      version  class       state    actor     updatedAt             revertDeadline\n" +
		"c1  h1      demo.rule.set  web server  1        revertible  pending  token:t1  2026-10-18T12:00:01Z  2026-10-18T12:02:00Z\n"
	if code != 0 || out != want {
		t.Errorf("list: exit %d\nout %q\nwant %q\nerr %q", code, out, want, errOut)
	}
	out, errOut, code = cli.run(t, "change", "list", "--host", "web", "--before", "c9", "--url", base)
	if code != 0 || out != "(none)\n" {
		t.Errorf("empty list: exit %d, out %q, err %q", code, out, errOut)
	}
	out, errOut, code = cli.run(t, "change", "list", "--json", "--url", base)
	if code != 0 || out != `{"changes":[`+pending+"]}\n" {
		t.Errorf("--json: exit %d, out %q, err %q", code, out, errOut)
	}
	out, errOut, code = cli.run(t, "change", "list", "--url", base)
	if want := "This list lacks changes of h2, h3. List a host alone with --host to see them, or why it does not answer.\n"; code != 0 || out != "(none)\n" || errOut != want {
		t.Errorf("a list that lacks two hosts: exit %d, out %q, err %q; want it said", code, out, errOut)
	}
}

func TestChangeShow(t *testing.T) {
	interrupted := changeJSON("c2", "demo.item.add", "compensable", "interrupted",
		`"object":"web","revertDeadline":null,"output":null,"error":{"code":"internal","message":"it was put back\nThe end of the log: \nstate: completed"},"compensatedBy":"demo.item.remove"`)
	base := newFakeAPI(t, testToken,
		exchange{method: "GET", path: "/api/v1/changes/c2", reply: interrupted},
		exchange{method: "GET", path: "/api/v1/changes/nope", status: 404, problem: true,
			reply: `{"type":"about:blank","title":"Change not found","status":404,"detail":"no change nope","code":"change.not_found"}`},
	)
	cli := cliEnv{env: tokenEnv}
	out, errOut, code := cli.run(t, "change", "show", "c2", "--url", base)
	for _, line := range []string{"id: c2\n", "object: web\n", "state: interrupted\n", "error.code: internal\n", "compensatedBy: demo.item.remove\n",
		"error.message: it was put back\n    The end of the log: \n    state: completed\n",
		"\nThis change was interrupted and may be partly applied; its compensating action is demo.item.remove:\n" +
			"  darkpanel demo item remove\n"} {
		if !strings.Contains(out, line) {
			t.Errorf("show: out %q lacks %q (exit %d, err %q)", out, line, code, errOut)
		}
	}
	if code != 0 {
		t.Errorf("show: exit %d", code)
	}
	if _, errOut, code := cli.run(t, "change", "show", "nope", "--url", base); code != ExitError ||
		errOut != "darkpanel: no change nope (change.not_found)\n" {
		t.Errorf("not found: exit %d, err %q", code, errOut)
	}
}

func TestChangeConfirmAndRevert(t *testing.T) {
	base := newFakeAPI(t, testToken,
		exchange{method: "POST", path: "/api/v1/changes/c1/confirm", reply: changeJSON("c1", "demo.rule.set", "revertible", "confirmed", noExtra)},
		exchange{method: "POST", path: "/api/v1/changes/c2/revert", reply: changeJSON("c2", "demo.rule.set", "revertible", "reverted", noExtra)},
		exchange{method: "POST", path: "/api/v1/changes/c3/revert", reply: changeJSON("c3", "demo.rule.set", "revertible", "failed",
			`"revertDeadline":null,"output":null,"error":{"code":"change.revert_failed","message":"Revert failed"},"compensatedBy":null`)},
	)
	cli := cliEnv{env: tokenEnv}
	if out, errOut, code := cli.run(t, "change", "confirm", "c1", "--url", base); code != 0 || out != "Change c1: confirmed\n" {
		t.Errorf("confirm: exit %d, out %q, err %q", code, out, errOut)
	}
	if out, errOut, code := cli.run(t, "change", "revert", "c2", "--url", base); code != 0 || out != "Change c2: reverted\n" {
		t.Errorf("revert: exit %d, out %q, err %q", code, out, errOut)
	}
	if out, errOut, code := cli.run(t, "change", "revert", "c3", "--url", base); code != ExitError || out != "Change c3: failed\n" ||
		errOut != "darkpanel: change c3 is failed, not reverted: Revert failed (change.revert_failed)\n" {
		t.Errorf("failed revert: exit %d, out %q, err %q", code, out, errOut)
	}
	for _, args := range [][]string{{"change", "confirm"}, {"change", "revert", "a", "b"}, {"change", "show"}} {
		if _, errOut, code := cli.run(t, args...); code != ExitUsage {
			t.Errorf("%q: exit %d, err %q", args, code, errOut)
		}
	}
}

// changeFastPoll makes the change polling of one test immediate.
func changeFastPoll(t *testing.T) {
	t.Helper()
	saved := changePoll
	changePoll = time.Millisecond
	t.Cleanup(func() { changePoll = saved })
}

func TestChangeWaitsForAnAsynchronousApply(t *testing.T) {
	changeFastPoll(t)
	completed := changeJSON("c1", "demo.item.add", "compensable", "completed",
		`"revertDeadline":null,"output":{"id":"i9","token":"tok-secret"},"error":null,"compensatedBy":"demo.item.remove"`)
	base := newFakeAPI(t, testToken,
		hostList("h1:web"),
		exchange{method: "POST", path: "/api/v1/hosts/h1/actions/demo.item.add/v1/plan",
			body:  `{"input":{"name":"n1","apiKey":"key-1","passphrase":"pass-1"}}`,
			reply: planJSON("p1", "demo.item.add", "h1", "", `[]`)},
		exchange{method: "POST", path: "/api/v1/hosts/h1/actions/demo.item.add/v1/apply", body: `{"planId":"p1"}`, status: 202,
			reply: changeJSON("c1", "demo.item.add", "compensable", "applying", noExtra)},
		exchange{method: "GET", path: "/api/v1/changes/c1", reply: changeJSON("c1", "demo.item.add", "compensable", "applying", noExtra)},
		exchange{method: "GET", path: "/api/v1/changes/c1", reply: completed},
	)
	out, errOut, code := cliEnv{env: tokenEnv, stdin: "key-1\npass-1\n"}.run(t,
		"demo", "item", "add", "--name", "n1", "--yes", "--url", base)
	if code != 0 || !strings.Contains(out, "Change c1: completed\n") || strings.Contains(out, "applying") {
		t.Errorf("exit %d, out %q, err %q; want the completed change only", code, out, errOut)
	}
}

// away is what the API and the agent socket answer in place of a change while
// its host's agent starts again.
const away = "away"

// reading is one GET of change c1 for each of states.
func reading(action, class string, states ...string) []exchange {
	var xs []exchange
	for _, s := range states {
		x := exchange{method: "GET", path: "/api/v1/changes/c1", reply: changeJSON("c1", action, class, s, endOf(s))}
		if s == away {
			x.status, x.problem = 503, true
			x.reply = `{"type":"about:blank","title":"Host offline","status":503,"detail":"host h1 is offline","code":"host.offline"}`
		}
		xs = append(xs, x)
	}
	return xs
}

// endOf is the rest of a change in state: one that did not end well has an error.
func endOf(state string) string {
	if slices.Contains([]string{"failed", "interrupted", "needs_repair"}, state) {
		return `"revertDeadline":null,"output":null,"error":{"code":"core.x","message":"it broke"},"compensatedBy":null`
	}
	return noExtra
}

// The command that applies a change ends when nothing but a person moves the
// change any more. Its exit status and its words are those of that end, through
// the API and with --local.
func TestAnApplyEndsAsItsChangeEnds(t *testing.T) {
	changeFastPoll(t)
	for _, c := range []struct {
		reads  []string
		code   int
		prints string // on standard output, beside the state
		says   string // on standard error
	}{
		{reads: []string{"applying", "completed"}},
		{reads: []string{"confirmed"}},
		{reads: []string{"pending"}},
		{reads: []string{"awaiting_confirmation"}, prints: "Confirm it with: darkpanel change confirm c1\n"},
		{reads: []string{away, "applying", "recovering", "recovering", "completed"}, says: "Change c1 is recovering: waiting for it to end.\n"},
		{reads: []string{"recovering", "failed"}, code: ExitError, says: "darkpanel: change c1 failed: it broke (core.x)\n"},
		{reads: []string{"undoing", "reverted"}, code: ExitError, says: "darkpanel: change c1 reverted\n"},
		{reads: []string{"interrupted"}, code: ExitError, says: "darkpanel: change c1 interrupted: it broke (core.x)\n"},
		{reads: []string{"needs_repair"}, code: ExitError, prints: "Needs repair: it broke (core.x)\nRepair it with: darkpanel change repair c1\n",
			says: "darkpanel: change c1 needs_repair: it broke (core.x)\n"},
		{reads: []string{"releasing"}, code: ExitError, says: "darkpanel: change c1 releasing\n"},
		{reads: []string{"abandoned"}, code: ExitError, says: "darkpanel: change c1 abandoned\n"},
		{reads: []string{"quarantined"}, code: ExitError, says: "darkpanel: change c1 quarantined\n"},
		{reads: []string{"of a later release"}, code: ExitError, says: "darkpanel: change c1 of a later release\n"},
	} {
		end := c.reads[len(c.reads)-1]
		check := func(t *testing.T, out, errOut string, code int) {
			t.Helper()
			if code != c.code || !strings.Contains(out, "Change c1: "+end+"\n"+c.prints) || strings.Count(out, "Change c1: ") != 1 ||
				!strings.Contains(errOut, c.says) {
				t.Errorf("exit %d, out %q, err %q; want exit %d, the change %s, %q and %q", code, out, errOut, c.code, end, c.prints, c.says)
			}
			if c.says == "" && errOut != "Change c1: applying\n" {
				t.Errorf("err %q, want the change named alone", errOut)
			}
			if offline := strings.Contains(errOut, "waiting up to 10 minutes"); offline != slices.Contains(c.reads, away) {
				t.Errorf("err %q; want it said once the host is away, and only then", errOut)
			}
		}
		args := []string{"demo", "item", "add", "--name", "n1", "--yes"}
		t.Run(strings.Join(c.reads, " "), func(t *testing.T) {
			base := newFakeAPI(t, testToken, append([]exchange{
				hostList("h1:web"),
				{method: "POST", path: "/api/v1/hosts/h1/actions/demo.item.add/v1/plan",
					body:  `{"input":{"name":"n1","apiKey":"key-1","passphrase":"pass-1"}}`,
					reply: planJSON("p1", "demo.item.add", "h1", "", `[]`)},
				{method: "POST", path: "/api/v1/hosts/h1/actions/demo.item.add/v1/apply", body: `{"planId":"p1"}`, status: 202,
					reply: changeJSON("c1", "demo.item.add", "compensable", "applying", noExtra)},
			}, reading("demo.item.add", "compensable", c.reads...)...)...)
			out, errOut, code := cliEnv{env: tokenEnv, stdin: "key-1\npass-1\n"}.run(t, append(args, "--url", base)...)
			check(t, out, errOut, code)
		})
		t.Run(strings.Join(c.reads, " ")+" on the agent socket", func(t *testing.T) {
			reads := slices.Clone(c.reads)
			agent := &coretest.FakeAgent{
				PlanFunc: func(_ context.Context, _ core.Principal, a core.ActionRef, _ json.RawMessage, _ core.PlanOptions) (core.PlanView, error) {
					return core.PlanView{PlanID: "p1", HostID: "h1", Action: a.Name, Version: a.Version}, nil
				},
				ApplyFunc: func(context.Context, core.Principal, string, core.ApplyOptions) (core.ChangeView, error) {
					return core.ChangeView{ID: "c1", HostID: "h1", State: core.StateApplying}, nil
				},
				ChangeFunc: func(_ context.Context, id string) (core.ChangeView, error) {
					if len(reads) == 0 || id != "c1" {
						return core.ChangeView{}, fmt.Errorf("read %s after its end", id)
					}
					state := reads[0]
					reads = reads[1:]
					v := core.ChangeView{ID: "c1", HostID: "h1", State: state}
					if state == away {
						return core.ChangeView{}, errors.New("the agent stops")
					}
					if endOf(state) != noExtra {
						v.Error = &core.ChangeError{Code: "core.x", Message: "it broke"}
					}
					return v, nil
				},
			}
			out, errOut, code := cliEnv{stdin: "key-1\npass-1\n", agentSocket: agentSocket(t, agent)}.run(t, append(args, "--local")...)
			check(t, out, errOut, code)
			if len(reads) != 0 {
				t.Errorf("the command did not wait for %q", reads)
			}
		})
	}
}

// Nobody answers for a while: a proxy in front of a controller that starts
// again, or a host that is gone. A command that waits says so, and after
// changeSilence that it does not know the end, never that all went well.
func TestAChangeWhoseEndIsUnknown(t *testing.T) {
	changeFastPoll(t)
	saved := changeSilence
	t.Cleanup(func() { changeSilence = saved })
	plan := []exchange{
		hostList("h1:web"),
		{method: "POST", path: "/api/v1/hosts/h1/actions/demo.item.add/v1/plan",
			body:  `{"input":{"name":"n1","apiKey":"key-1","passphrase":"pass-1"}}`,
			reply: planJSON("p1", "demo.item.add", "h1", "", `[]`)},
	}
	applied := exchange{method: "POST", path: "/api/v1/hosts/h1/actions/demo.item.add/v1/apply", body: `{"planId":"p1"}`, status: 202,
		reply: changeJSON("c1", "demo.item.add", "compensable", "applying", noExtra)}
	proxy := exchange{method: "GET", path: "/api/v1/changes/c1", status: 502, reply: "<html>"}
	run := func(t *testing.T, xs ...exchange) (string, int) {
		t.Helper()
		_, errOut, code := cliEnv{env: tokenEnv, stdin: "key-1\npass-1\n"}.run(t,
			"demo", "item", "add", "--name", "n1", "--yes", "--url", newFakeAPI(t, testToken, slices.Concat(plan, xs)...))
		return errOut, code
	}
	t.Run("until the controller is back", func(t *testing.T) {
		changeSilence = time.Minute
		errOut, code := run(t, append([]exchange{applied, proxy, proxy}, reading("demo.item.add", "compensable", "completed")...)...)
		if code != ExitOK || strings.Count(errOut, "502 Bad Gateway") != 1 || !strings.Contains(errOut, "waiting up to 1 minute") {
			t.Errorf("exit %d, err %q; want 0, and the wait said once", code, errOut)
		}
	})
	t.Run("for too long", func(t *testing.T) {
		changeSilence = 0
		errOut, code := run(t, append([]exchange{applied}, reading("demo.item.add", "compensable", away)...)...)
		want := "Change c1: applying\ndarkpanel: change c1 was applying and may still run: host h1 is offline (host.offline); " +
			"see how it ended with: darkpanel change show c1\n"
		if code != ExitError || errOut != want {
			t.Errorf("exit %d, err %q; want exit 1 and %q", code, errOut, want)
		}
	})
	t.Run("to one that may not read it", func(t *testing.T) {
		changeSilence = time.Minute
		errOut, code := run(t, applied, exchange{method: "GET", path: "/api/v1/changes/c1", status: 401, problem: true,
			reply: `{"type":"about:blank","title":"t","status":401,"detail":"the token has expired","code":"auth.unauthenticated"}`})
		want := "Change c1: applying\ndarkpanel: change c1 was applying and may still run: the token has expired (auth.unauthenticated); " +
			"see how it ended with: darkpanel change show c1\n"
		if code != ExitAuth || errOut != want {
			t.Errorf("exit %d, err %q; want exit 4 at once and %q", code, errOut, want)
		}
	})
	t.Run("whether it began", func(t *testing.T) {
		lost := applied
		for name, answer := range map[string]exchange{
			"POST /api/v1/hosts/h1/actions/demo.item.add/v1/apply: unexpected answer 502 Bad Gateway": {status: 502, reply: "<html>"},
			"Internal error (internal)": {status: 500, problem: true,
				reply: `{"type":"about:blank","title":"Internal error","status":500,"detail":"Internal error","code":"internal"}`},
			// The controller stops while it waits for the host.
			"Unavailable (unavailable)": {status: 503, problem: true,
				reply: `{"type":"about:blank","title":"Unavailable","status":503,"detail":"Unavailable","code":"unavailable"}`},
		} {
			lost.status, lost.reply, lost.problem = answer.status, answer.reply, answer.problem
			errOut, code := run(t, lost)
			want := "darkpanel: " + name + "; whether plan p1 was applied is unknown: see darkpanel change list --host h1 before you apply it again\n"
			if code != ExitError || errOut != want {
				t.Errorf("exit %d, err %q; want exit 1 and %q", code, errOut, want)
			}
		}
	})
}

func TestChangeUndo(t *testing.T) {
	changeFastPoll(t)
	needsRepair := changeJSON("c2", "demo.item.add", "compensable", "needs_repair",
		`"revertDeadline":null,"output":null,"error":{"code":"core.needs_repair","message":"effect 1 (demo.item:i1) is unresolved",`+
			`"cause":"change.revert_failed"},"compensatedBy":null,"owner":null`)
	base := newFakeAPI(t, testToken,
		exchange{method: "POST", path: "/api/v1/changes/c1/undo", status: 202,
			reply: changeJSON("c1", "demo.item.add", "compensable", "undoing", noExtra)},
		exchange{method: "GET", path: "/api/v1/changes/c1", reply: changeJSON("c1", "demo.item.add", "compensable", "undoing", noExtra)},
		exchange{method: "GET", path: "/api/v1/changes/c1", reply: changeJSON("c1", "demo.item.add", "compensable", "reverted", noExtra)},
		exchange{method: "POST", path: "/api/v1/changes/c2/undo", status: 202,
			reply: changeJSON("c2", "demo.item.add", "compensable", "undoing", noExtra)},
		exchange{method: "GET", path: "/api/v1/changes/c2", reply: needsRepair},
	)
	cli := cliEnv{env: tokenEnv}
	if out, errOut, code := cli.run(t, "change", "undo", "c1", "--url", base); code != 0 || out != "Change c1: reverted\n" {
		t.Errorf("undo: exit %d, out %q, err %q", code, out, errOut)
	}
	out, errOut, code := cli.run(t, "change", "undo", "c2", "--url", base)
	wantOut := "Change c2: needs_repair\n" +
		"Needs repair: effect 1 (demo.item:i1) is unresolved (core.needs_repair, caused by change.revert_failed)\n" +
		"Repair it with: darkpanel change repair c2\n" +
		"Or give it up with: darkpanel change release c2 --reason <why>\n"
	if code != ExitError || out != wantOut ||
		errOut != "Change c2: undoing\ndarkpanel: change c2 needs_repair: effect 1 (demo.item:i1) is unresolved (core.needs_repair)\n" {
		t.Errorf("undo to needs_repair: exit %d\nout %q\nwant %q\nerr %q", code, out, wantOut, errOut)
	}
}

// An undo, a repair, a confirmation and a revert answer before the change has
// ended too, and each has ends of its own that are good.
func TestAChangeCommandEndsAsItsChangeEnds(t *testing.T) {
	changeFastPoll(t)
	repairOf := func(state string) string {
		return `{"change":` + changeJSON("c1", "cfx.deploy.add", "composite", state, endOf(state)) + `}`
	}
	for _, c := range []struct {
		args  []string
		body  string
		first string // what the command's request answers
		reads []string
		code  int
		says  string
	}{
		{args: []string{"undo"}, first: "undoing", reads: []string{away, "recovering", "undoing", "reverted"}},
		{args: []string{"undo"}, first: "undoing", reads: []string{"kept"}},
		{args: []string{"undo"}, first: "undoing", reads: []string{"completed"}, code: ExitError, says: "change c1 completed"},
		{args: []string{"undo"}, first: "undoing", reads: []string{"abandoned"}, code: ExitError, says: "change c1 abandoned"},
		{args: []string{"repair"}, body: `{}`, first: "applying", reads: []string{"recovering", "completed"}},
		{args: []string{"repair"}, body: `{}`, first: "applying", reads: []string{"awaiting_confirmation"}},
		{args: []string{"repair"}, body: `{}`, first: "recovering", reads: []string{"needs_repair"}, code: ExitError,
			says: "change c1 needs_repair: it broke (core.x)"},
		{args: []string{"repair"}, body: `{}`, first: "undoing", reads: []string{"abandoned"}, code: ExitError, says: "change c1 abandoned"},
		// A decision settles one step, and the change waits for its next repair.
		{args: []string{"repair", "--step", "db", "--as", "applied"}, body: `{"step":"db","as":"applied"}`, first: "needs_repair"},
		{args: []string{"confirm"}, first: "completed"},
		{args: []string{"confirm"}, first: "applying", reads: []string{away, "completed"}},
		{args: []string{"confirm"}, first: "applying", reads: []string{"needs_repair"}, code: ExitError,
			says: "change c1 is needs_repair, not confirmed: it broke (core.x)"},
		{args: []string{"confirm"}, first: "awaiting_confirmation", code: ExitError, says: "change c1 is awaiting_confirmation, not confirmed"},
		{args: []string{"revert"}, first: "undoing", reads: []string{"undoing", "reverted"}},
		{args: []string{"revert"}, first: "undoing", reads: []string{"needs_repair"}, code: ExitError,
			says: "change c1 is needs_repair, not reverted: it broke (core.x)"},
	} {
		t.Run(strings.Join(append(append(slices.Clone(c.args), c.first), c.reads...), " "), func(t *testing.T) {
			ask := exchange{method: "POST", path: "/api/v1/changes/c1/" + c.args[0], body: c.body, status: 202,
				reply: changeJSON("c1", "cfx.deploy.add", "composite", c.first, endOf(c.first))}
			if c.args[0] == "repair" {
				ask.reply = repairOf(c.first)
			}
			base := newFakeAPI(t, testToken, append([]exchange{ask}, reading("cfx.deploy.add", "composite", c.reads...)...)...)
			out, errOut, code := cliEnv{env: tokenEnv}.run(t, append(append([]string{"change"}, c.args...), "c1", "--url", base)...)
			end := append([]string{c.first}, c.reads...)[len(c.reads)]
			if code != c.code || !strings.HasPrefix(out, "Change c1: "+end+"\n") || c.says != "" && !strings.Contains(errOut, "darkpanel: "+c.says) {
				t.Errorf("exit %d, out %q, err %q; want exit %d, the change %s and %q", code, out, errOut, c.code, end, c.says)
			}
		})
	}
}

func TestChangeRepair(t *testing.T) {
	changeFastPoll(t)
	base := newFakeAPI(t, testToken,
		exchange{method: "POST", path: "/api/v1/changes/c1/repair", body: `{}`, status: 202,
			reply: `{"change":` + changeJSON("c1", "demo.item.add", "compensable", "undoing", noExtra) + `}`},
		exchange{method: "GET", path: "/api/v1/changes/c1", reply: changeJSON("c1", "demo.item.add", "compensable", "reverted", noExtra)},
		exchange{method: "POST", path: "/api/v1/changes/c2/repair", body: `{"input":{"outcome":"keep"}}`,
			reply: `{"plan":` + planJSON("p9", "demo.item.add", "h1", "", `[]`) + `}`},
		exchange{method: "POST", path: "/api/v1/hosts/h1/actions/demo.item.add/v1/apply", body: `{"planId":"p9"}`,
			reply: changeJSON("c3", "demo.item.add", "compensable", "completed", noExtra)},
		exchange{method: "POST", path: "/api/v1/changes/c4/repair", body: `{"step":"db","as":"applied"}`, status: 202,
			reply: `{"change":` + changeJSON("c4", "cfx.deploy.add", "composite", "completed", noExtra) + `}`},
		exchange{method: "POST", path: "/api/v1/changes/c5/repair", body: `{}`,
			reply: `{"plan":` + planJSON("p8", "other.thing.do", "h1", "", `[]`) + `}`},
	)
	cli := cliEnv{env: tokenEnv}
	if out, errOut, code := cli.run(t, "change", "repair", "c1", "--url", base); code != 0 || out != "Change c1: reverted\n" {
		t.Errorf("repair by undo: exit %d, out %q, err %q", code, out, errOut)
	}
	out, errOut, code := cli.run(t, "change", "repair", "c2", "--input", `{"outcome":"keep"}`, "--yes", "--url", base)
	wantOut := "Plan for demo.item.add/v1 on host h1:\n  + add demo.item.add\n    keep\nChange c3: completed\n"
	if code != 0 || out != wantOut {
		t.Errorf("repair by plan: exit %d\nout %q\nwant %q\nerr %q", code, out, wantOut, errOut)
	}
	if out, errOut, code := cli.run(t, "change", "repair", "c4", "--step", "db", "--as", "applied", "--url", base); code != 0 ||
		out != "Change c4: completed\n" {
		t.Errorf("step decision: exit %d, out %q, err %q", code, out, errOut)
	}
	if _, errOut, code := cli.run(t, "change", "repair", "c5", "--yes", "--url", base); code != ExitError ||
		!strings.Contains(errOut, "other.thing.do/v1, which this darkpanel does not know") {
		t.Errorf("plan of an unknown action: exit %d, err %q", code, errOut)
	}
	for _, args := range [][]string{
		{"change", "repair", "c1", "--step", "db"},
		{"change", "repair", "c1", "--as", "applied"},
		{"change", "repair", "c1", "--step", "db", "--as", "maybe"},
		{"change", "repair", "c1", "--input", `[1]`},
		{"change", "repair", "c1", "--input", `{}`, "--step", "db", "--as", "applied"},
	} {
		if _, errOut, code := cli.run(t, append(args, "--url", base)...); code != ExitUsage {
			t.Errorf("%q: exit %d, err %q; want a usage error", args, code, errOut)
		}
	}
}

// TestChangeRepairConfirmTimeout: change repair sends --confirm-timeout with
// the apply of a revertible repair plan, refuses it for any other plan
// before applying, and refuses a value out of range before the repair
// request.
func TestChangeRepairConfirmTimeout(t *testing.T) {
	base := newFakeAPI(t, testToken,
		exchange{method: "POST", path: "/api/v1/changes/c6/repair", body: `{}`,
			reply: `{"plan":` + planJSON("p6", "demo.rule.set", "h1", "", `[]`) + `}`},
		exchange{method: "POST", path: "/api/v1/hosts/h1/actions/demo.rule.set/v1/apply", body: `{"planId":"p6","confirmTimeoutSeconds":120}`,
			reply: changeJSON("c7", "demo.rule.set", "revertible", "pending",
				`"revertDeadline":"2026-10-18T12:02:00Z","output":null,"error":null,"compensatedBy":null`)},
		exchange{method: "POST", path: "/api/v1/changes/c8/repair", body: `{}`,
			reply: `{"plan":` + planJSON("p8", "demo.item.add", "h1", "", `[]`) + `}`},
	)
	cli := cliEnv{env: tokenEnv}
	out, errOut, code := cli.run(t, "change", "repair", "c6", "--yes", "--confirm-timeout", "120", "--url", base)
	if code != 0 || !strings.Contains(out, "Change c7: pending") || !strings.Contains(out, "Confirm it before 2026-10-18T12:02:00Z") {
		t.Errorf("revertible repair plan: exit %d, out %q, err %q", code, out, errOut)
	}
	if _, errOut, code := cli.run(t, "change", "repair", "c8", "--yes", "--confirm-timeout", "120", "--url", base); code != ExitUsage ||
		!strings.Contains(errOut, "--confirm-timeout applies only to a revertible repair action; demo.item.add/v1 is compensable") {
		t.Errorf("compensable repair plan: exit %d, err %q; want a usage error", code, errOut)
	}
	if _, errOut, code := cli.run(t, "change", "repair", "c9", "--confirm-timeout", "5", "--url", base); code != ExitUsage ||
		!strings.Contains(errOut, "--confirm-timeout must be 10 to 900 seconds, not 5") {
		t.Errorf("out of range: exit %d, err %q; want a usage error before the repair request", code, errOut)
	}
}

func TestChangeRelease(t *testing.T) {
	base := newFakeAPI(t, testToken,
		exchange{method: "POST", path: "/api/v1/changes/c1/release", body: `{"reason":"host rebuilt"}`,
			reply: `{"change":` + changeJSON("c1", "demo.item.add", "compensable", "abandoned", noExtra) +
				`,"abandoned":[{"changeId":"c1","seq":1,"kind":"create","resource":"demo.item:i1","state":"abandoned"}]}`},
	)
	cli := cliEnv{env: tokenEnv}
	out, errOut, code := cli.run(t, "change", "release", "c1", "--reason", "host rebuilt", "--url", base)
	if code != 0 || !strings.HasPrefix(out, "Change c1: abandoned\nAbandoned effects:\n") ||
		!strings.Contains(out, "demo.item:i1") || !strings.Contains(out, "create") {
		t.Errorf("release: exit %d, out %q, err %q", code, out, errOut)
	}
	if _, errOut, code := cli.run(t, "change", "release", "c1", "--url", base); code != ExitUsage {
		t.Errorf("release without a reason: exit %d, err %q", code, errOut)
	}
}

func TestChangeResolve(t *testing.T) {
	base := newFakeAPI(t, testToken,
		exchange{method: "POST", path: "/api/v1/changes/c1/effects/2/resolve",
			body:  `{"resolution":"reconcile","resource":"demo.item:i7"}`,
			reply: `{"changeId":"c1","seq":2,"state":"made","resolution":"reconcile","resolvedBy":"token:t1"}`},
	)
	cli := cliEnv{env: tokenEnv}
	out, errOut, code := cli.run(t, "change", "resolve", "c1", "reconcile", "--effect", "2", "--resource", "demo.item:i7", "--url", base)
	if want := "changeId: c1\nseq: 2\nstate: made\nresolution: reconcile\nresolvedBy: token:t1\n"; code != 0 || out != want {
		t.Errorf("resolve: exit %d\nout %q\nwant %q\nerr %q", code, out, want, errOut)
	}
	for _, args := range [][]string{
		{"change", "resolve", "c1", "ignore", "--effect", "2"},
		{"change", "resolve", "c1", "accept"},
		{"change", "resolve", "c1"},
	} {
		if _, errOut, code := cli.run(t, append(args, "--url", base)...); code != ExitUsage {
			t.Errorf("%q: exit %d, err %q; want a usage error", args, code, errOut)
		}
	}
}

func TestChangeEffectsAndSteps(t *testing.T) {
	base := newFakeAPI(t, testToken,
		exchange{method: "GET", path: "/api/v1/changes/c1/effects", reply: `{"effects":[{"seq":1,"kind":"modify","state":"made"}]}`},
		exchange{method: "GET", path: "/api/v1/changes/c1/effects/1/observe",
			reply: `{"effect":{"seq":1},"observation":{"matches":1},"allowed":["accept","reconcile"]}`},
		exchange{method: "GET", path: "/api/v1/changes/c1/steps", reply: `{"steps":[{"id":"db","state":"applied"}]}`},
		exchange{method: "GET", path: "/api/v1/changes/c1/steps", reply: `{"steps":[]}`},
	)
	cli := cliEnv{env: tokenEnv}
	if out, errOut, code := cli.run(t, "change", "effects", "c1", "--url", base); code != 0 ||
		out != "seq  kind    state\n1    modify  made\n" {
		t.Errorf("effects: exit %d, out %q, err %q", code, out, errOut)
	}
	if out, errOut, code := cli.run(t, "change", "effects", "c1", "--observe", "1", "--url", base); code != 0 ||
		out != "effect.seq: 1\nobservation.matches: 1\nallowed: accept, reconcile\n" {
		t.Errorf("observe: exit %d, out %q, err %q", code, out, errOut)
	}
	if out, errOut, code := cli.run(t, "change", "steps", "c1", "--url", base); code != 0 || out != "id  state\ndb  applied\n" {
		t.Errorf("steps: exit %d, out %q, err %q", code, out, errOut)
	}
	if out, errOut, code := cli.run(t, "change", "steps", "c1", "--json", "--url", base); code != 0 || out != `{"steps":[]}`+"\n" {
		t.Errorf("steps --json: exit %d, out %q, err %q", code, out, errOut)
	}
	if _, errOut, code := cli.run(t, "change", "effects", "c1", "--observe", "0", "--url", base); code != ExitUsage {
		t.Errorf("--observe 0: exit %d, err %q", code, errOut)
	}
}

func TestChangeShowsLifecycleFields(t *testing.T) {
	base := newFakeAPI(t, testToken,
		exchange{method: "GET", path: "/api/v1/changes/c5", reply: changeJSON("c5", "demo.rule.set", "revertible", "needs_repair",
			`"revertDeadline":null,"output":null,"error":{"code":"core.needs_repair","message":"m","cause":"change.revert_failed"},`+
				`"compensatedBy":null,"parentChangeId":null,"owner":"repair","repairedBy":"c6","repairOutcome":null,"override":null`)},
	)
	out, errOut, code := cliEnv{env: tokenEnv}.run(t, "change", "show", "c5", "--url", base)
	for _, line := range []string{"owner: repair\n", "error.cause: change.revert_failed\n", "repairedBy: c6\n"} {
		if !strings.Contains(out, line) {
			t.Errorf("show: out %q lacks %q (exit %d, err %q)", out, line, code, errOut)
		}
	}
}

// An unset variable of a script is refused before anything is asked or done.
func TestEmptyHostAndChangeIDAreRefused(t *testing.T) {
	cli := cliEnv{env: tokenEnv, stdin: "key-1\npass-1\n"}
	for _, args := range [][]string{
		{"change", "undo", ""}, {"change", "show", ".."}, {"change", "show", "a/b"}, {"change", "list", "--host", ""},
		{"demo", "item", "add", "--name", "n1", "--yes", "--host", ""},
	} {
		if out, errOut, code := cli.run(t, append(args, "--url", newFakeAPI(t, testToken))...); code != ExitUsage || out != "" {
			t.Errorf("%q: exit %d, out %q, err %q; want a usage error", args, code, out, errOut)
		}
	}
}

func TestCompletionOfAnUnknownShell(t *testing.T) {
	if out, errOut, code := (cliEnv{}).run(t, "completion", "powershel"); code != ExitUsage || out != "" || !strings.Contains(errOut, `unknown command "powershel" for "darkpanel completion"`) {
		t.Errorf("exit %d, out %q, err %q", code, out, errOut)
	}
	if out, errOut, code := (cliEnv{}).run(t, "completion", "bash"); code != ExitOK || !strings.Contains(out, "darkpanel") {
		t.Errorf("bash: exit %d, err %q", code, errOut)
	}
}
