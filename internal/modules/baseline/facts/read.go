package facts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// SSHSocket is the unit that listens for SSH where systemd starts sshd. The
// module's manifest declares it, so that the read may ask for its state.
const SSHSocket = "ssh.socket"

const (
	// budget is the read's time budget, its ApplyTimeout.
	budget = 90 * time.Second
	// enough is when the read answers with what it has, well before budget
	// ends, because a read that runs out of that answers nothing.
	enough = 75 * time.Second
	// maxReason bounds a Gap's reason, in characters.
	maxReason = 400
)

// partTime is how long a part may take.
func partTime(part string) time.Duration {
	switch part {
	case PartExposure, PartDocker:
		return 20 * time.Second
	case PartSetuid:
		return searchTime + searchRest
	}
	return 10 * time.Second
}

// Ref names the read by which the controller gets a host's facts.
func Ref() core.ActionRef { return core.ActionRef{Name: "baseline.host.facts", Version: 1} }

// Action is baseline.host.facts. It declares Refreshes for its time budget
// alone: it writes nothing.
func Action() core.ActionDef { return newReader(hostDeps()).action() }

func (r *reader) action() core.ActionDef {
	return core.DefineRead[Input, Facts](core.ActionSpec{
		Name: Ref().Name, Version: Ref().Version, Side: core.SideAgent, MinScope: core.ScopeAdmin,
		Refreshes: true, ApplyTimeout: budget,
		Summary: "Read what the security check judges: SSH, accounts, package sources, ports, containers, files that root runs and kernel settings. It writes nothing.",
	}, r)
}

// partFunc reads one part. It may be left behind when its time is over, so it
// touches nothing that another part uses.
type partFunc func(ctx context.Context, env core.Env, in Input) (reading, error)

// reading is what reading a part gave.
type reading struct {
	set    func(*Facts) // puts the part into an answer
	missed []string     // why some of the part is missing
	cut    bool         // its list reached its limit
	failed string       // why there is nothing of the part
}

// reader reads the parts of a host's facts, one read at a time.
type reader struct {
	parts map[string]partFunc
	turn  chan struct{} // holds one value while a read runs

	mu    sync.Mutex
	stuck map[string]bool // the parts whose reading has not returned
}

// Read reads one part after the other. A part that does not end in its time
// is left behind, so that a daemon or a file system that never answers costs
// its own part alone.
func (r *reader) Read(ctx context.Context, env core.Env, in Input) (Facts, error) {
	ctx, cancel := context.WithTimeout(ctx, enough)
	defer cancel()
	select {
	case r.turn <- struct{}{}:
		defer func() { <-r.turn }()
	case <-ctx.Done():
		return Facts{}, errcode.New(errcode.DeadlineExceeded, "another reading of this host has not ended")
	}
	got := map[string]reading{}
	for _, part := range Parts() {
		if part != PartExposure || in.Exposure {
			got[part] = r.part(ctx, env, in, part)
		}
	}
	return fit(got)
}

// part reads one part in a goroutine of its own.
func (r *reader) part(ctx context.Context, env core.Env, in Input, part string) reading {
	if ctx.Err() != nil {
		return reading{failed: ReasonLate}
	}
	if !r.begin(part) {
		return reading{failed: "An earlier reading has not ended"}
	}
	ctx, cancel := context.WithTimeout(ctx, partTime(part))
	defer cancel()
	done := make(chan reading, 1)
	go func() {
		var got reading
		err := lifecycle.Protect(env.Log, Ref().Name, "Reading "+part, func() (err error) {
			got, err = r.parts[part](ctx, env, in)
			return err
		})
		if err != nil {
			env.Log.Warn("baseline: a part of the host was not read", "part", part, "error", err)
			got = reading{failed: reason(err)}
		}
		r.end(part)
		done <- got
	}()
	select {
	case got := <-done:
		return got
	case <-ctx.Done():
		return reading{failed: ReasonLate}
	}
}

func (r *reader) begin(part string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stuck[part] {
		return false
	}
	r.stuck[part] = true
	return true
}

func (r *reader) end(part string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.stuck, part)
}

// fit is the answer from what was read, without its largest parts while it
// takes more than MaxBytes.
func fit(got map[string]reading) (Facts, error) {
	for {
		f := answerOf(got)
		raw, err := json.Marshal(f)
		if err != nil || len(raw) <= MaxBytes {
			return f, err
		}
		var parts map[string]json.RawMessage
		if err := json.Unmarshal(raw, &parts); err != nil {
			return Facts{}, err
		}
		largest := slices.MaxFunc(Parts(), func(a, b string) int { return len(parts[a]) - len(parts[b]) })
		got[largest] = reading{failed: "it takes more than an answer may hold"}
	}
}

func answerOf(got map[string]reading) Facts {
	f := Facts{Failed: []Gap{}, Cut: []string{}, Accounts: []Account{}, Sudo: []SudoRule{}, Packages: []Package{},
		Listeners: []Listener{}, Files: []File{}, Secrets: []File{}, Sysctls: []Sysctl{}}
	for _, part := range Parts() {
		g, ok := got[part]
		switch {
		case !ok:
			continue
		case g.failed != "":
			f.Failed = append(f.Failed, Gap{Part: part, Reason: g.failed})
			continue
		case len(g.missed) > 0:
			f.Failed = append(f.Failed, Gap{Part: part, Reason: oneLine(strings.Join(g.missed, "; ")), Partly: true})
		}
		g.set(&f)
		if g.cut {
			f.Cut = append(f.Cut, part)
		}
	}
	return f
}

// packageName is what the packages of Darkpanel begin their errors with.
var packageName = lazyregexp.New(`^[a-z0-9]+: `)

// reason is err as a Gap gives it.
func reason(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return ReasonLate
	}
	if dockerapi.IsAnswer(err) {
		return errcode.DockerFailed.Title()
	}
	if e := (*errcode.Error)(nil); errors.As(err, &e) {
		if e.Code.AdminDetail() {
			return e.Code.Title()
		}
		return oneLine(e.Detail)
	}
	return oneLine(packageName.ReplaceAllString(err.Error(), ""))
}

// oneLine is s on one line of at most maxReason characters.
func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > maxReason {
		s = fmt.Sprintf("%s…", string(r[:maxReason-1]))
	}
	return s
}
