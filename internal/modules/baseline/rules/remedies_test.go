package rules

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"strings"
	"testing"
)

const remediesFile = "../../../../web/src/modules/baseline/remedies.json"

// update rewrites the file: go test -run '^TestRemediesFile$' ./internal/modules/baseline/rules -args -update
var update = flag.Bool("update", false, "rewrite "+remediesFile)

// The web's tests open the page of every remedy and look for the controls it
// names, so they need the list of them.
func TestRemediesFile(t *testing.T) {
	type entry struct {
		Check    string   `json:"check"`
		Cause    string   `json:"cause"`
		Page     string   `json:"page"`
		Scope    string   `json:"scope"`
		Controls []string `json:"controls"`
	}
	var lines []string
	for _, c := range Checks() {
		for _, r := range c.remedies {
			e := entry{Check: c.ID, Cause: r.cause, Page: r.page, Scope: r.scope, Controls: []string{}}
			for i, part := range strings.Split(r.text, "**") {
				if i%2 == 1 {
					e.Controls = append(e.Controls, part)
				}
			}
			if len(e.Controls) > 0 && e.Page == "" {
				t.Errorf("%s %s names %q, but no page that holds them", e.Check, e.Cause, e.Controls)
			}
			line, err := json.Marshal(e)
			if err != nil {
				t.Fatal(err)
			}
			lines = append(lines, "  "+string(line))
		}
	}
	want := []byte("[\n" + strings.Join(lines, ",\n") + "\n]\n")
	if *update {
		if err := os.WriteFile(remediesFile, want, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(remediesFile)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Error("web/src/modules/baseline/remedies.json is out of date; run go test -run '^TestRemediesFile$' ./internal/modules/baseline/rules -args -update")
	}
}
