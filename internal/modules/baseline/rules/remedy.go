package rules

import (
	"maps"
	"slices"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/baseline/report"
)

// The scopes a remedy can need. A command is for a root shell, so a remedy
// without a page needs admin.
const (
	operate = string(core.ScopeOperate)
	admin   = string(core.ScopeAdmin)
)

// remedy is what to do about a finding of one cause. In its text and its
// commands {name} stands for the finding's argument of that name, and the
// names of the page's controls stand between two asterisks each.
type remedy struct {
	cause    string
	page     string // below the host's address, "" for none
	scope    string
	text     string
	commands []command
}

// command is a command line for a root shell on the host.
type command struct {
	label string
	line  string
	// each names an argument for each of whose values the line is written.
	each string
}

// The commands that several remedies share. sshd tests nothing without
// /run/sshd, which is not there before the first connection where systemd
// listens for SSH.
var (
	findMatch = command{label: "Find the Match blocks", line: "sudo grep -rnA9 -iE '^ *match' /etc/ssh/sshd_config /etc/ssh/sshd_config.d"}
	reloadSSH = command{label: "Test and reload", line: "sudo mkdir -p /run/sshd && sudo sshd -t && sudo systemctl try-reload-or-restart ssh"}
)

// args are the names in the texts of a remedy.
type args = map[string][]string

// write is c with a's names in it, or false when one of them is missing or is
// not to go into a command. A word that holds a name stands in quotes as a
// whole, once for each value of the name.
func (c command) write(a args) (report.Command, bool) {
	var out []string
	for word := range strings.SplitSeq(c.line, " ") {
		before, rest, found := strings.Cut(word, "{")
		if !found {
			out = append(out, word)
			continue
		}
		name, after, _ := strings.Cut(rest, "}")
		if len(a[name]) == 0 {
			return report.Command{}, false
		}
		for _, value := range a[name] {
			whole := before + value + after
			if !typable(value) || strings.HasPrefix(whole, "-") {
				return report.Command{}, false
			}
			out = append(out, "'"+strings.ReplaceAll(whole, "'", `'\''`)+"'")
		}
	}
	return report.Command{Label: c.label, Text: strings.Join(out, " ")}, true
}

// typable reports whether a name is printable ASCII: any other may look like
// what it is not.
func typable(name string) bool {
	return name != "" && !strings.ContainsFunc(name, func(r rune) bool { return r < ' ' || r > '~' })
}

// show is r for a finding with the arguments a on a host.
func (r remedy) show(a args, on Host) report.Remedy {
	var names []string
	for name, values := range a {
		names = append(names, "{"+name+"}", strings.Join(values, ", "))
	}
	out := report.Remedy{Cause: r.cause, Page: r.page, Scope: r.scope, Text: strings.NewReplacer(names...).Replace(r.text), Commands: []report.Command{}}
	if module, _, _ := strings.Cut(r.page, "/"); slices.Contains(on.Off, module) {
		out.Text = off(module) + " Turn it on first. " + out.Text
		out.Scope = admin
		out.Commands = append(out.Commands, report.Command{Label: "Turn the module on",
			Text: "darkpanel module enable --host-id " + on.ID + " --module-id " + module})
	}
	for _, c := range r.commands {
		for _, one := range c.apart(a) {
			if written, ok := c.write(one); ok {
				out.Commands = append(out.Commands, written)
			}
		}
	}
	if !on.Admin {
		out.Commands = []report.Command{}
	}
	return out
}

// apart is a once for each value of the argument c.each, or as it is.
func (c command) apart(a args) []args {
	if c.each == "" {
		return []args{a}
	}
	var out []args
	for _, value := range a[c.each] {
		one := maps.Clone(a)
		one[c.each] = []string{value}
		out = append(out, one)
	}
	return out
}
