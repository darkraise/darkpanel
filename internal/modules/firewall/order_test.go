package firewall

import (
	"strings"
	"testing"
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
}
