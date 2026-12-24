package main

import (
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/darkraise/darkpanel/internal/cli"
)

// TestEveryCommandGroupSaysWhatItIsFor: a group of the first level has a
// sentence, and one below it names its commands.
func TestEveryCommandGroupSaysWhatItIsFor(t *testing.T) {
	root, err := newRoot(cli.Options{})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]string{}
	for _, c := range root.Commands() {
		if c.HasSubCommands() {
			first := c.Commands()[0].Name()
			if strings.HasPrefix(c.Short, first+",") || strings.HasPrefix(c.Short, first+":") {
				t.Errorf("darkpanel %s: %q; write what it is for in groupTexts of internal/cli", c.Name(), c.Short)
			}
		}
		if other := seen[c.Short]; other != "" {
			t.Errorf("darkpanel %s and %s have the same text %q", other, c.Name(), c.Short)
		}
		seen[c.Short] = c.Name()
	}
	for path, want := range map[string]string{
		"docker container":  "inspect, logs, ",
		"docker containers": "get: Read ",
		"system updates":    "get: Read ",
	} {
		var c *cobra.Command
		if c, _, err = root.Find(strings.Fields(path)); err != nil || !strings.HasPrefix(c.Short, want) {
			t.Errorf("darkpanel %s: %q, %v; want %q", path, c.Short, err, want)
		}
	}
}
