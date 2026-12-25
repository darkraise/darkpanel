package firewall

import (
	"encoding/hex"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/modules/firewall/model"
)

// TestRuleOrderNotes: a plan names the rules before a new one that decide its traffic
// the other way, for the whole of it or for a part. The host allows port 22 to
// everyone.
func TestRuleOrderNotes(t *testing.T) {
	h := newE2EHost(t, "rules", "rules")
	const other = "01J00000000000000000000091"
	batch := func(rule, rest string) string {
		return `{"add":[{"id":"` + other + `","direction":"in","to":"any",` + rule + `}]` + rest + `}`
	}
	deny22 := `"action":"deny","proto":"tcp","from":"203.0.113.0/24","toPort":"22","family":"v4"`
	for _, c := range []struct{ name, action, input, want string }{
		{"a part of an open port", "firewall.rule.add", deny22, "this rule has no effect: rule "},
		{"in a batch", "firewall.rules.apply", batch(deny22, ""), "this rule has no effect: rule "},
		{"with a range around the port", "firewall.rules.apply", `{"add":[{"id":"` + other + `","direction":"in","to":"any","action":"deny","proto":"tcp","from":"any","toPort":"20:30","family":"both"}]}`,
			"this rule does not close what a rule before it lets in: rule "},
		{"with a rejection", "firewall.rule.add", `"action":"reject","proto":"tcp","from":"203.0.113.0/24","toPort":"22","family":"v4"`, "this rule has no effect: rule "},
		{"with a limit", "firewall.rule.add", `"action":"limit","proto":"tcp","from":"203.0.113.0/24","toPort":"22","family":"v4"`, "this rule has no effect: rule "},
		{"every port of an address", "firewall.rule.add", `"action":"deny","proto":"any","from":"203.0.113.7","family":"v4"`, "this rule does not close what a rule before it lets in: rule "},
		{"another port", "firewall.rule.add", `"action":"deny","proto":"tcp","from":"203.0.113.0/24","toPort":"23","family":"v4"`, ""},
		{"the same way", "firewall.rule.add", `"action":"allow","proto":"tcp","from":"203.0.113.0/24","toPort":"22","family":"v4"`, ""},
	} {
		input := c.input
		if c.action == "firewall.rule.add" {
			input = `{"rule":{"direction":"in","to":"any",` + c.input + `}}`
		}
		plan, err := e2ePlan(t, h, c.action, input)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		lines := acDiff(plan)
		switch {
		case c.want == "" && len(lines) != 1:
			t.Errorf("%s: %q, want the rule alone", c.name, lines)
		case c.want != "" && (len(lines) < 2 || !strings.HasPrefix(lines[1], "  "+c.want) || !strings.Contains(lines[1], "port 22")):
			t.Errorf("%s: %q, want %q and the rule for port 22", c.name, lines, c.want)
		}
	}

	plan, err := e2ePlan(t, h, "firewall.rules.apply", batch(deny22, `,"delete":["01J00000000000000000000000"]`))
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Join(acDiff(plan), "\n"); strings.Contains(lines, "no effect") {
		t.Errorf("a batch that deletes the rule before: %s", lines)
	}

	const second = "01J00000000000000000000092"
	rule := func(id, rest string) string {
		return `{"id":"` + id + `","direction":"in","proto":"tcp","to":"any","toPort":"23",` + rest + `}`
	}
	deny, allow := rule(other, `"action":"deny","from":"203.0.113.0/24","family":"v4"`), rule(second, `"action":"allow","from":"any","family":"both"`)
	for add, noted := range map[string]bool{deny + "," + allow: false, allow + "," + deny: true} {
		plan, err := e2ePlan(t, h, "firewall.rules.apply", `{"add":[`+add+`]}`)
		if err != nil {
			t.Fatal(err)
		}
		if lines := strings.Join(acDiff(plan), "\n"); strings.Contains(lines, "has no effect") != noted {
			t.Errorf("a batch with %s: %s, want a note: %v", add, lines, noted)
		}
	}
}

// TestRuleOrderNotesWays: a note names a way out that the agent does not refuse. A rule
// drawn for a container rule cannot be deleted by itself.
func TestRuleOrderNotesWays(t *testing.T) {
	const first, added = "01J00000000000000000000091", "01J00000000000000000000092"
	const remove = "belongs to the container rule " + ctrRow1 + ": remove the container rule with firewall.container.remove"
	for _, c := range []struct{ name, before, comment, action, want string }{
		{"a container's allowance", "allow", model.Tag(first, "ctr "+ctrRow1), "deny", "firewall.container.deny to close the port to some addresses, or remove the container rule with firewall.container.remove"},
		{"a container's deny", "deny", model.Tag(first, "ctr "+ctrRow1), "allow", remove},
		{"a rule of Darkpanel", "allow", model.Tag(first, "web"), "deny", "Delete that one and add it again"},
		{"an allowance after a limit", "limit", model.Tag(first, "web"), "allow", "Delete that one and add it again"},
		{"a manual rule with such a comment", "allow", "ctr " + ctrRow1, "deny", "Delete that one and add it again"},
	} {
		route, iface := "route:", "out_docker0"
		if c.before == "limit" { // UFW has it for incoming traffic alone
			route, iface = "", "in"
		}
		tuple := func(action, from, comment string) model.Tuple {
			parsed, err := model.ParseTuple("### tuple ### "+route+action+" tcp 80 172.17.0.2 any "+from+" "+iface+" comment="+hex.EncodeToString([]byte(comment)), false)
			if err != nil {
				t.Fatal(err)
			}
			return parsed
		}
		cfg := fwstate.Config{Rules4: []model.Tuple{tuple(c.before, "0.0.0.0/0", c.comment), tuple(c.action, "203.0.113.7", model.Tag(added, ""))}}
		got := pdLines(orderNotes(cfg, []string{added}))
		if len(got) != 1 || !strings.Contains(got[0], c.want) || strings.Contains(got[0], "Delete that one") != strings.Contains(c.want, "Delete that one") {
			t.Errorf("%s: %q, want one note with %q", c.name, got, c.want)
		}
	}
}
