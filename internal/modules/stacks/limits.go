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
	// configTimeout bounds one docker compose config. Compose takes some 10
	// milliseconds for each file that is included.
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

// errCutShort is in the chain of the error of a plan that ran out of time, or
// whose program was killed or failed for no known reason. The repository can
// bring that about, and so can a host that is busy for a moment: one such end
// is no verdict on a commit.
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
			name, limit)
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
		cause, why = errCutShort, "was stopped after "+limit.String()+"; services that depend on one another in very many ways can take it that long"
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
