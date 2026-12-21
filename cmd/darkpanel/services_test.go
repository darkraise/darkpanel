package main

import (
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/darkraise/darkpanel/internal/cli"
)

func countCommands(c *cobra.Command) int {
	n := 1
	for _, sub := range c.Commands() {
		n += countCommands(sub)
	}
	return n
}

// TestServiceTree: a process that stays up is not given the operator's
// commands, and its own command is the one of the full tree.
func TestServiceTree(t *testing.T) {
	full, err := newRoot(cli.Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"serve", "serve --dev", "agent run", "agent run --dev", "agent task id apply 1", "agent backup run nightly"} {
		args := strings.Fields(line)
		root, err := commandTree(args, cli.Options{})
		if err != nil {
			t.Fatalf("%s: %v", line, err)
		}
		if n := countCommands(root); n > 40 {
			t.Errorf("%s: a tree of %d commands, want the hand-written ones alone", line, n)
		}
		got, _, err := root.Find(args)
		if err != nil {
			t.Fatalf("%s: %v", line, err)
		}
		want, _, err := full.Find(args)
		if err != nil {
			t.Fatal(err)
		}
		if got.CommandPath() != want.CommandPath() || got.UsageString() != want.UsageString() {
			t.Errorf("%s is %q with the usage\n%s\nwant %q\n%s", line, got.CommandPath(), got.UsageString(), want.CommandPath(), want.UsageString())
		}
	}
}

func TestOtherCommandsGetTheFullTree(t *testing.T) {
	full, err := newRoot(cli.Options{})
	if err != nil {
		t.Fatal(err)
	}
	want := countCommands(full)
	for _, line := range []string{"", "--help", "agent", "agent --help", "agent enroll", "--local agent run", "update rollback", "version", "help serve", "servers"} {
		root, err := commandTree(strings.Fields(line), cli.Options{})
		if err != nil {
			t.Fatalf("%q: %v", line, err)
		}
		if n := countCommands(root); n != want {
			t.Errorf("%q: a tree of %d commands, want all %d", line, n, want)
		}
	}
}
