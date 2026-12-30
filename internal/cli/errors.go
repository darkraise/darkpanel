// Package cli is the darkpanel command line (spec section 15): commands
// generated from the module registry, the hand-written change, controller
// and user enrollment commands, and the HTTP and controller-socket clients
// they share.
package cli

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// Exit codes (spec section 15).
const (
	ExitOK      = 0
	ExitError   = 1
	ExitUsage   = 2
	ExitRefused = 3 // a guard failed or a prompt was declined
	ExitAuth    = 4

	exitInterrupted = 130 // as a shell gives for SIGINT
)

// usageError is a command line the CLI cannot act on: a missing or invalid
// flag, argument or input.
type usageError struct{ msg string }

func (e *usageError) Error() string { return e.msg }

func usagef(format string, args ...any) error {
	return &usageError{msg: fmt.Sprintf(format, args...)}
}

// refusedError is a change the CLI did not apply: a failing guard, a
// declined prompt or a confirmation phrase that does not match.
type refusedError struct{ msg string }

func (e *refusedError) Error() string { return e.msg }

func refusedf(format string, args ...any) error {
	return &refusedError{msg: fmt.Sprintf(format, args...)}
}

// problemError is a refusal the API answered as RFC 9457 problem details
// (spec section 12).
type problemError struct {
	Status int
	Code   errcode.Code
	Detail string
	Fields []errcode.FieldError
	Hint   string // what to do about it, when the CLI knows
}

func (e *problemError) Error() string {
	msg := withCode(e.Detail, string(e.Code))
	if e.Hint != "" {
		msg += "; " + e.Hint
	}
	return msg
}

// withCode is message with code behind its first line, since the lines after that
// can quote what a program wrote.
func withCode(message, code string) string {
	first, rest, more := strings.Cut(message, "\n")
	first, colon := strings.CutSuffix(strings.TrimRight(first, "\r"), ":")
	first += " (" + code + ")"
	if colon {
		first += ":"
	}
	if more {
		first += "\n" + rest
	}
	return first
}

// runError marks an error that a command's run returned. Cobra's own flag,
// argument and unknown-command errors are never marked, which is how
// ExitCode tells them apart as usage errors.
type runError struct{ err error }

func (e *runError) Error() string { return e.err.Error() }

func (e *runError) Unwrap() error { return e.err }

func ranError(err error) error {
	if err == nil {
		return nil
	}
	return &runError{err: err}
}

// markRuns wraps the RunE of root and of every command below it, so their
// errors are marked as run errors.
func markRuns(root *cobra.Command) {
	if run := root.RunE; run != nil {
		root.RunE = func(cmd *cobra.Command, args []string) error { return ranError(run(cmd, args)) }
	}
	for _, c := range root.Commands() {
		markRuns(c)
	}
}

// exitError is an error with the exit code a hand-written command chose.
type exitError struct {
	code int
	err  error
}

func (e *exitError) Error() string {
	if e.err == nil {
		return ""
	}
	return e.err.Error()
}

func (e *exitError) Unwrap() error { return e.err }

// ExitWith returns an error that makes ExitCode answer code, also when it is
// wrapped; PrintError prints err, and nothing when err is nil, for a command
// whose exit status is its answer.
func ExitWith(code int, err error) error {
	return &exitError{code: code, err: err}
}

// ExitCode is the process exit code for err, the error of a command tree
// that NewRoot built: 0 for nil, the code of an ExitWith error, 2 for a
// usage error (including every error cobra raises while parsing the command
// line), 3 for a refused change or an API refusal with plan.guard_failed, 4
// when the API refused with an auth.* code, and 1 for any other error.
func ExitCode(err error) int {
	var (
		exit    *exitError
		usage   *usageError
		refused *refusedError
		problem *problemError
		run     *runError
	)
	switch {
	case err == nil:
		return ExitOK
	case errors.As(err, &exit):
		return exit.code
	case errors.As(err, &usage):
		return ExitUsage
	case errors.As(err, &refused):
		return ExitRefused
	case errors.As(err, &problem) && problem.Code == errcode.PlanGuardFailed:
		return ExitRefused
	case errors.As(err, &problem) && strings.HasPrefix(string(problem.Code), "auth."):
		return ExitAuth
	case errors.As(err, &run):
		return ExitError
	default:
		return ExitUsage
	}
}

// PrintError writes err as "darkpanel: <message>", followed by one indented
// line per field error of an API refusal that the message does not hold yet,
// all sanitized. A nil err, or an
// ExitWith error without one, prints nothing.
func PrintError(w io.Writer, err error) {
	var exit *exitError
	if err == nil || errors.As(err, &exit) && exit.err == nil {
		return
	}
	_, _ = fmt.Fprintf(w, "darkpanel: %s\n", sanitizeLines(err.Error()))
	var problem *problemError
	if errors.As(err, &problem) {
		for _, f := range problem.Fields {
			if f.Message != "" && strings.Contains(problem.Detail, f.Message) {
				continue
			}
			_, _ = fmt.Fprintf(w, "  %s: %s\n", sanitize(f.Path), sanitize(f.Message))
		}
	}
}

// sanitize makes server-supplied text safe to write to a terminal: every
// control character (C0 including ESC, DEL, C1), the line and paragraph
// separators and the bidirectional controls become a visible escape, \xNN
// below U+0080 and \uNNNN above, so no answer can move the cursor, recolour
// the screen or reorder what the operator reads. Every string the CLI
// writes for people passes through it; --json output does not.
func sanitize(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r < 0x80 && unicode.IsControl(r):
			fmt.Fprintf(&b, "\\x%02x", r)
		case unicode.IsControl(r) || isFormatHazard(r):
			fmt.Fprintf(&b, "\\u%04x", r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// sanitizeLines is sanitize for a message that can have several lines, such as
// one that quotes apt. Every line after the first is indented, so none of an
// answer can pass for a line of the CLI's own. The tabs a line starts with, as
// cobra's suggestions do, become spaces.
func sanitizeLines(s string) string {
	lines := strings.Split(strings.ReplaceAll(strings.TrimRight(s, "\r\n"), "\r\n", "\n"), "\n")
	for i, line := range lines {
		text := strings.TrimLeft(line, "\t")
		lines[i] = strings.Repeat("  ", len(line)-len(text)) + sanitize(text)
	}
	return strings.Join(lines, "\n    ")
}

func isFormatHazard(r rune) bool {
	return r == 0x061c || r == 0x2028 || r == 0x2029 || r == 0x200e || r == 0x200f ||
		(r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069)
}
