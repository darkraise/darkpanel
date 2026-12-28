package stacks

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// What a repository may cost the host. A few lines in it can ask git or
// Compose for hours of work or for all the memory there is, in more ways than a
// check of the files can foresee, so each run on one has a bound.
const (
	// planTimeout bounds a plan, which holds the stack's mutex. The API waits
	// that long for its answer, and the controller gives an automatic deploy 5
	// minutes for its plan and the apply's own.
	planTimeout = 2 * time.Minute
	// configTimeout bounds one docker compose config, with the check of the
	// files before it. Compose takes some 10 milliseconds for each file that is
	// included.
	configTimeout = time.Minute
	// maxRunMemory bounds docker compose config, git archive and git
	// checkout. Less than 400 MiB are enough for 14000 services, and less
	// than 256 MiB for a million files.
	maxRunMemory core.Memory = 512 << 20
	// maxFetchMemory bounds a clone and a fetch, in which git holds whole
	// objects of the server's making in memory. It leaves room for the long
	// history of an honest repository.
	maxFetchMemory core.Memory = 2 << 30
)

// What the Compose files of an untrusted stack may hold, far above what any
// needs: the check reads them in the agent's own memory, and writes them for
// Compose with nothing left out of sight.
const (
	maxFiles    = 500
	maxNested   = 20
	maxFileSize = 1 << 20
	// maxChecked bounds the files together, as committed and as encodeYAML
	// writes them.
	maxChecked = 4 << 20
	// maxValues bounds the values of the files together, with every alias
	// written out. Compose 5.1.4 reads no file that has more.
	maxValues = 100000
	maxLevels = 100
)

// What an answer holds of names that are of the repository's making. The
// controller takes none of more than 4 MiB.
const (
	maxNamed = 50  // violations of a refusal, or changed keys of a service
	maxName  = 300 // bytes of a name
	maxLines = 500 // lines of a plan about services, or about data directories
)

// cut is name, cut to maxName bytes.
func cut(name string) string {
	if len(name) <= maxName {
		return name
	}
	return strings.ToValidUTF8(name[:maxName], "") + "…"
}

// firstNames joins names, each cut, to a list of maxNamed and a count of the
// rest.
func firstNames(names []string) string {
	list := make([]string, 0, maxNamed+1)
	for _, name := range names[:min(len(names), maxNamed)] {
		list = append(list, cut(name))
	}
	if more := len(names) - maxNamed; more > 0 {
		list = append(list, fmt.Sprintf("and %d more", more))
	}
	return strings.Join(list, ", ")
}

// firstLines is lines, cut to maxLines and a count of the rest.
func firstLines(lines []core.DiffLine, what string) []core.DiffLine {
	more := len(lines) - maxLines
	if more <= 0 {
		return lines
	}
	return append(lines[:maxLines:maxLines], core.DiffLine{Op: " ", Text: fmt.Sprintf("and %d more %s", more, what)})
}

// limitError is why files that ask for more than that are refused. It is the Key
// of a Violation, and no file is read after it.
type limitError string

func (e limitError) Error() string { return string(e) }

const (
	errFileSize      limitError = "larger than 1 MiB"
	errTooLarge      limitError = "larger than 4 MiB with its aliases written out"
	errTogether      limitError = "the Compose files are larger than 4 MiB together"
	errTooManyValues limitError = "the Compose files hold more than 100000 values, with their aliases written out"
	errTooDeep       limitError = "nested more than 100 levels deep"
	errTooManyFiles  limitError = "more than 500 files and YAML documents to read, each counted as often as it is included"
	errTooNested     limitError = "includes nested more than 20 deep"
)

// visit is a Compose file as it is read. Which files it names depends on the
// directory its paths start from, and one file may be read from several.
type visit struct{ file, dir string }

// inclusion is a path of an include entry: where it stands and what it names.
type inclusion struct {
	at string
	to visit
}

// source is what a visit found. files and nested are what Compose reads for
// it, once its includes are followed.
type source struct {
	documents     int
	includes      []inclusion
	following     bool
	files, nested int
}

// follow walks the includes of v as Compose does, which reads a file again each
// time one includes it, and answers how many files that takes and how deep they
// nest. What a file includes that another only extends is not followed: Compose
// leaves it out.
func (r *reader) follow(v visit) (files, nested int) {
	s := r.read[v]
	if s.files > 0 {
		return s.files, s.nested
	}
	s.following, files = true, max(s.documents, 1)
	for _, inc := range s.includes {
		to := r.read[inc.to]
		switch {
		case to == nil: // A limit was met before it was read.
			continue
		case to.following:
			r.refuse(v.file, errors.New(inc.at+" leads back to this file"))
			continue
		}
		n, deep := r.follow(inc.to)
		files, nested = min(files+n, maxFiles+1), max(nested, deep+1)
	}
	s.following, s.files, s.nested = false, files, nested
	return files, nested
}

// errCutShort is in the chain of the error of a plan that ran out of time, that
// found git's index locked, or whose program was killed or failed for no known
// reason. The repository can bring that about, and so can a host that is busy
// for a moment: one such end is no verdict on a commit.
var errCutShort = errors.New("cut short")

// cutShort is refuse for a plan that was cut short.
func cutShort(code errcode.Code, format string, args ...any) error {
	return core.Definite(errcode.Wrap(code, errCutShort, fmt.Sprintf(format, args...)))
}

// inTime runs a plan of stack name for planTimeout at most.
func (m module) inTime(ctx context.Context, name string, plan func(context.Context) (core.PlanOutcome, error)) (core.PlanOutcome, error) {
	limit := cmp.Or(m.d.plan, planTimeout)
	pctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	out, err := plan(pctx)
	if err != nil && pctx.Err() != nil && ctx.Err() == nil {
		return core.PlanOutcome{}, cutShort(errcode.Unavailable, "the plan for stack %s did not end within %s; a repository of very many files can take it that long",
			name, core.InWords(limit))
	}
	return out, err
}

// greedy is the error of a docker compose config of st that met one of its
// limits or was killed, nil for any other end. It names what is known to get
// there.
func greedy(st stackCtx, limit time.Duration, timedOut bool, res core.CmdResult, err error) error {
	var cause error
	why := ""
	switch {
	case timedOut:
		cause, why = errCutShort, "was stopped after "+limit.String()+"; a file that includes itself, or services that depend on one another in very many ways, can take it that long"
	case err != nil && errcode.From(err).Code == errcode.ExecOutputTooLarge:
		why = "resolves to more than 4 MiB; a wide range of ports is one entry for each port"
	case err == nil && (res.ExitCode < 0 || res.ExitCode > 128):
		// A signal ended docker, or Compose, for which docker answers 255.
		cause, why = errCutShort, "was killed, which the system does when the host has no memory left; values of an env file that repeat one another, or wide ranges of ports, can take much of it"
	case res.ExitCode == 2 && bytes.Contains(res.Stderr, []byte("goroutine ")):
		// Without memory a Go program ends in more than one way, a
		// segmentation fault in its garbage collector among them. The status is
		// 2 for each: the program catches that signal itself.
		why = "crashed, as it does at its limit of " + maxRunMemory.String() + " of memory; values of an env file that repeat one another, or wide ranges of ports, can take that much"
	default:
		return nil
	}
	return errcode.Wrap(errcode.DockerComposeUnavailable, cause, "docker compose config of stack "+st.name+" "+why)
}

// gitMemory is the memory limit of a git call.
func gitMemory(args []string) core.Memory {
	if verb := gitVerb(args); verb == "clone" || verb == "fetch" {
		return maxFetchMemory
	}
	return maxRunMemory
}

// outOfMemory reports whether git ended with err for want of memory.
func outOfMemory(err error) bool {
	text := strings.ToLower(err.Error())
	return strings.Contains(text, "out of memory") || strings.Contains(text, "cannot allocate memory")
}
