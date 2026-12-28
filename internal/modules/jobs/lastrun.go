package jobs

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
	"github.com/darkraise/darkpanel/internal/platform"
)

const (
	journalTime = 3 * time.Second
	// journalLines are more than systemd writes about one run.
	journalLines = 20
	// interrupted is the result of a run whose end nothing recorded, as when the
	// host lost its power.
	interrupted = "interrupted"
)

// What systemd writes about a service, which is the same in every language.
var (
	runResult = lazyregexp.New(`: Failed with result '([a-z-]+)'\.$`)
	runStatus = lazyregexp.New(`: Main process exited, code=[a-z]+, status=(\d+)`)
	runEnded  = lazyregexp.New(`: (?:Deactivated successfully|Succeeded)\.$`)
)

// journaledRun is the last run of the job that the journal tells of, for when
// systemd has none: it forgets a service that nothing refers to any more, as when
// its timer was stopped, and all of them at a boot. A run from before the job was
// made is of another one of its name.
func (m module) journaledRun(ctx context.Context, env core.Env, slug string) (core.ServiceRun, error) {
	args := platform.JournalArgs{Unit: serviceName(slug), Priority: -1, Lines: journalLines, Reverse: true, OfSystemd: true}
	if d, ok := env.Files.(core.OwnedDates); ok {
		made, err := d.OwnedSince(ctx, ID, filepath.Join(m.unitDir, serviceName(slug)))
		if err != nil {
			return core.ServiceRun{}, err
		}
		args.Since = max(0, made.Unix())
	}
	ctx, cancel := context.WithTimeout(ctx, journalTime)
	defer cancel()
	res, err := env.Exec.Run(ctx, core.Cmd{Path: platform.JournalctlPath, Args: platform.JournalctlRead(args)})
	if err != nil {
		return core.ServiceRun{}, fmt.Errorf("jobs: read the journal of %s: %w", slug, err)
	}
	return runOf(string(res.Stdout)), nil
}

// runOf is the newest run in the lines of journalctl, newest first.
func runOf(lines string) core.ServiceRun {
	var run core.ServiceRun
	for line := range strings.Lines(lines) {
		var e struct {
			Realtime string `json:"__REALTIME_TIMESTAMP"`
			Message  string `json:"MESSAGE"`
		}
		if json.Unmarshal([]byte(line), &e) != nil {
			continue
		}
		if m := runResult.FindStringSubmatch(e.Message); m != nil {
			run.Result = m[1]
		} else if m := runStatus.FindStringSubmatch(e.Message); m != nil {
			n, _ := strconv.ParseInt(m[1], 10, 32)
			run.ExitStatus = int32(n)
		} else if runEnded.MatchString(e.Message) {
			run.Result = "success"
		} else if strings.HasPrefix(e.Message, "Starting ") {
			if run.Result == "" {
				run.Result = interrupted
			}
			us, _ := strconv.ParseInt(e.Realtime, 10, 64)
			run.Started = time.UnixMicro(us)
			return run
		}
	}
	return core.ServiceRun{}
}
