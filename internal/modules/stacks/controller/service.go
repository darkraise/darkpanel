// Package controller is the stacks module's controller side: the service
// that fetches each stack at its poll interval and deploys new heads of
// stacks with auto-deploy on (M12 spec 1.8).
package controller

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/ext"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
)

const (
	moduleID = "stacks"
	// ServiceName is the service's name; its audit actor is system:stacks.poll.
	ServiceName = moduleID + ".poll"
	tick        = 20 * time.Second
	readTimeout = 20 * time.Second
	// deployBudget bounds the plan of an automatic deploy and its apply, which
	// plans once more, each for at most 2 minutes.
	deployBudget = 5 * time.Minute
	timeFormat   = "2006-01-02T15:04:05Z"

	// maxStacks, and maxNotices and maxDeploys in each noticeWindow, bound
	// what one host's answers can start, store and announce. maxFlying bounds
	// the automatic deploys that a tick starts for a host, with those still
	// being planned or applied. A stack has one of them at a time, and at the
	// default poll interval of 15 minutes at most 96 new heads a day, so a
	// host with 50 stacks meets neither maxFlying nor maxDeploys.
	maxStacks    = 500
	maxNotices   = 200
	maxFlying    = 50
	maxDeploys   = 5000
	noticeWindow = 24 * time.Hour
)

var (
	stackName  = lazyregexp.New(`^[a-z0-9][a-z0-9-]{0,39}$`)
	commitHash = lazyregexp.New(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
)

var (
	refList   = core.ActionRef{Name: moduleID + ".stack.list", Version: 1}
	refFetch  = core.ActionRef{Name: moduleID + ".stack.fetch", Version: 1}
	refDeploy = core.ActionRef{Name: moduleID + ".stack.deploy", Version: 1}

	pollPrincipal = core.Principal{Actor: "system:" + ServiceName, Scope: core.ScopeOperate, Source: "service"}
	autoPrincipal = core.Principal{Actor: core.ActorAutoDeploy, Scope: core.ScopeOperate, Source: "service"}
)

type auto struct {
	Commit string `json:"commit"`
	Result string `json:"result"`
	Code   string `json:"code"`
	At     string `json:"at"`
}

// stack is one stack of stacks.stack.list. The host decides autoDue, from
// what it recorded of the deploys before.
type stack struct {
	Name        string `json:"name"`
	PollMinutes int    `json:"pollMinutes"`
	Head        string `json:"head"`
	AutoDue     bool   `json:"autoDue"`
	FetchedAt   string `json:"fetchedAt"`
	Auto        *auto  `json:"auto"`
}

type key struct{ host, stack string }

// state is what the service keeps of a stack between ticks.
type state struct {
	fetchedAt string    // the last fetch's time, as the host reported it
	last      time.Time // when that fetch was, by the controller's clock
	fetching  bool
	planning  bool
	// applied is the head whose deploy the host accepted, while the host
	// still reports it due: it records the attempt only once the task runs.
	// before is when the attempt was that it had on record until then.
	applied, before string
}

// hostBudget counts the notices of refusals and the automatic deploys a host
// caused since start. flying are the deploys still being planned or applied.
type hostBudget struct {
	start                    time.Time
	notices, deploys, flying int
	warned                   bool // that the deploys ran out
}

// Services returns the stacks.poll service.
func Services(deps ext.Deps) []ext.Service {
	p := newPoller(deps)
	return []ext.Service{{Name: ServiceName, Run: p.run}}
}

// poller is stacks.poll: every tick it reads each host's stack list, starts
// a fetch for each stack whose poll interval elapsed, plans and applies the
// automatic deploys that are due as system:auto-deploy, and announces the
// refused ones. A deploy that failed is announced from the agent's journal.
type poller struct {
	deps     ext.Deps
	clock    core.Clock
	notifier core.Notifier
	log      *slog.Logger

	mu      sync.Mutex
	stacks  map[key]*state
	budgets map[string]*hostBudget // by host
	wg      sync.WaitGroup
}

func newPoller(deps ext.Deps) *poller {
	clock := deps.Clock
	if clock == nil {
		clock = core.SystemClock{}
	}
	log := deps.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &poller{deps: deps, clock: clock, notifier: core.NotifierOrNop(deps.Notifier), log: log, stacks: map[key]*state{}, budgets: map[string]*hostBudget{}}
}

func (p *poller) run(ctx context.Context) error {
	defer p.wg.Wait()
	for {
		if err := p.tick(ctx); err != nil && ctx.Err() == nil {
			p.log.Warn("stacks: poll the hosts' stacks", "error", err)
		}
		fired := make(chan struct{})
		t := p.clock.AfterFunc(tick, func() { close(fired) })
		select {
		case <-ctx.Done():
			t.Stop()
			return nil
		case <-fired:
		}
	}
}

func (p *poller) hosts(ctx context.Context) ([]string, error) {
	rows, err := p.deps.DB.Read().QueryContext(ctx, `SELECT h.id FROM core_hosts h
		LEFT JOIN core_module_state s ON s.host_id = h.id AND s.module_id = ?
		WHERE h.state != 'revoked' AND coalesce(s.enabled, 1) = 1 ORDER BY h.id`, moduleID)
	if err != nil {
		return nil, fmt.Errorf("stacks: read the hosts: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("stacks: read the hosts: %w", err)
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// tick reads every host's list side by side, so a slow or offline host
// delays no other; a host that does not answer is skipped until the next.
func (p *poller) tick(ctx context.Context) error {
	hosts, err := p.hosts(ctx)
	if err != nil {
		return err
	}
	var wg sync.WaitGroup
	for _, h := range hosts {
		wg.Go(func() {
			rctx, cancel := context.WithTimeout(ctx, readTimeout)
			defer cancel()
			raw, err := p.deps.Dispatch.Read(rctx, pollPrincipal, h, refList, json.RawMessage(`{}`))
			if err != nil {
				return
			}
			var ans struct {
				Stacks []stack `json:"stacks"`
			}
			if err := json.Unmarshal(raw, &ans); err != nil {
				p.log.Warn("stacks: a host's stack list cannot be read", "host", h, "error", err)
				return
			}
			p.host(ctx, h, p.checked(h, ans.Stacks))
		})
	}
	wg.Wait()
	return nil
}

// checked is what of host's answer the service works with: the host is not
// trusted to name only stacks it can have.
func (p *poller) checked(host string, stacks []stack) []stack {
	out := slices.DeleteFunc(stacks, func(s stack) bool { return !stackName.MatchString(s.Name) })
	if dropped := len(stacks) - len(out); dropped > 0 || len(out) > maxStacks {
		p.log.Warn("stacks: a host's stack list holds names no stack has, or too many stacks", "host", host, "invalid", dropped, "stacks", len(out))
	}
	return out[:min(len(out), maxStacks)]
}

func (p *poller) host(ctx context.Context, host string, stacks []stack) {
	now := p.clock.Now()
	p.forget(host, stacks)
	free := p.freeDeploys(host)
	for _, s := range stacks {
		if a := s.Auto; a != nil && a.Result == "refused" && commitHash.MatchString(a.Commit) {
			p.refused(ctx, host, s.Name, a)
		}
		k := key{host, s.Name}
		fetch, deploy := p.due(k, s, now, free > 0)
		if deploy {
			free--
			p.wg.Go(func() { p.deploy(ctx, k, s.Head) })
		}
		if fetch {
			p.wg.Go(func() { p.fetch(ctx, k) })
		}
	}
}

// forget drops the state of host's stacks that its answer no longer lists.
func (p *poller) forget(host string, listed []stack) {
	names := make(map[string]bool, len(listed))
	for _, s := range listed {
		names[s.Name] = true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for k, st := range p.stacks {
		if k.host == host && !names[k.stack] && !st.fetching && !st.planning {
			delete(p.stacks, k)
		}
	}
}

// budget is host's budget, a new one once the window of the last is over.
// The caller holds p.mu.
func (p *poller) budget(host string) *hostBudget {
	now := p.clock.Now()
	b := p.budgets[host]
	if b == nil {
		b = &hostBudget{start: now}
		p.budgets[host] = b
	}
	if now.Sub(b.start) >= noticeWindow {
		*b = hostBudget{start: now, flying: b.flying}
	}
	return b
}

// allow takes one notice from host's budget and reports whether there was
// one left.
func (p *poller) allow(host string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	b := p.budget(host)
	if b.notices >= maxNotices {
		return false
	}
	b.notices++
	return true
}

// freeDeploys is how many automatic deploys a tick may start for host.
func (p *poller) freeDeploys(host string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	b := p.budget(host)
	left := maxDeploys - b.deploys - b.flying
	if left <= 0 && !b.warned {
		b.warned = true
		p.log.Warn("stacks: a host used up its automatic deploys", "host", host, "deploys", maxDeploys, "until", b.start.Add(noticeWindow))
	}
	return min(left, maxFlying-b.flying)
}

// due takes in what the host reports of stack s and claims the fetch and,
// while the host has one free, the automatic deploy to start now.
func (p *poller) due(k key, s stack, now time.Time, free bool) (fetch, deploy bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	st, known := p.stacks[k]
	if !known {
		st = &state{fetchedAt: s.FetchedAt}
		p.stacks[k] = st
		// A time ahead of now is another clock's and tells nothing.
		if at, err := time.Parse(timeFormat, s.FetchedAt); err == nil && !at.After(now) {
			st.last = at
		}
	}
	if s.FetchedAt != st.fetchedAt {
		switch {
		case s.FetchedAt == "":
			// The stack was made again, or reads another repository now.
			st.last = time.Time{}
		case !st.fetching:
			st.last = now
		}
		st.fetchedAt = s.FetchedAt
	}
	if fetch = !st.fetching && now.Sub(st.last) >= time.Duration(max(s.PollMinutes, 1))*time.Minute; fetch {
		st.fetching, st.last = true, now
	}
	recorded := ""
	if s.Auto != nil {
		recorded = s.Auto.At
	}
	if !s.AutoDue || s.Head != st.applied || recorded != st.before {
		st.applied = ""
	}
	if deploy = free && s.AutoDue && commitHash.MatchString(s.Head) && st.applied == "" && !st.planning; deploy {
		st.planning, st.before = true, recorded
		p.budget(k.host).flying++
	}
	return fetch, deploy
}

// errNoBudget undoes the record of a refusal that is not announced now, so
// that it is once the host has a budget again.
var errNoBudget = errors.New("the host's notification budget ran out")

// refused sends stack.deploy_failed for a refused automatic deploy unless it
// was sent for that refusal already, recording it in the same transaction.
func (p *poller) refused(ctx context.Context, host, name string, a *auto) {
	err := p.deps.DB.Write(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `INSERT INTO stacks_refusals_sent (host_id, stack, commit_hash, refused_at) VALUES (?, ?, ?, ?)
			ON CONFLICT (host_id, stack) DO UPDATE SET commit_hash = excluded.commit_hash, refused_at = excluded.refused_at
			WHERE commit_hash != excluded.commit_hash OR refused_at != excluded.refused_at`, host, name, a.Commit, a.At)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err
		}
		if !p.allow(host) {
			return errNoBudget
		}
		return p.notifier.Emit(ctx, tx, core.NotifyEvent{Kind: core.NotifyStackDeployFailed, HostID: host,
			DedupeKey: core.NotifyStackDeployFailed + ":" + host + ":" + name + ":" + a.Commit, Facts: &core.NotifyFacts{Subject: name, ErrorCode: a.Code}})
	})
	if err != nil {
		p.log.Warn("stacks: send stack.deploy_failed", "host", host, "stack", name, "error", err)
	}
}

// fetch fetches stack k. What it finds is read, and deployed when due, at
// the next tick. One that the host never answered is due again then.
func (p *poller) fetch(ctx context.Context, k key) {
	in, _ := json.Marshal(map[string]string{"name": k.stack})
	var ans struct {
		FetchedAt string `json:"fetchedAt"`
	}
	raw, err := p.deps.Dispatch.Read(ctx, pollPrincipal, k.host, refFetch, in)
	lost := core.Unanswered(err)
	if err == nil {
		err = json.Unmarshal(raw, &ans)
	}
	if err != nil {
		p.log.Debug("stacks: a fetch did not answer", "host", k.host, "stack", k.stack, "error", err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	st := p.stacks[k]
	st.fetching = false
	switch {
	case err == nil:
		st.fetchedAt = ans.FetchedAt
	case lost:
		st.last = time.Time{}
	}
}

// deploy plans and applies a deploy of head as system:auto-deploy. A plan
// the host refused is recorded there, which ends the attempt; after any
// other error the head stays due and is tried again at the next tick. That
// also holds for one that ctx cuts off: the host has the change or it has not,
// and it tells which by whether it still reports the head as due.
func (p *poller) deploy(ctx context.Context, k key, head string) {
	in, _ := json.Marshal(map[string]string{"name": k.stack, "commit": head})
	pctx, cancel := context.WithTimeout(ctx, deployBudget)
	defer cancel()
	pv, err := p.deps.Dispatch.Plan(pctx, autoPrincipal, k.host, refDeploy, in, core.PlanOptions{})
	planned := err == nil
	if planned {
		_, err = p.deps.Dispatch.Apply(pctx, autoPrincipal, k.host, refDeploy, pv.PlanID, core.ApplyOptions{})
	}
	code := errcode.From(err).Code
	busy := code == errcode.ChangeBusy || code == errcode.LockHeld
	if err != nil && ctx.Err() == nil {
		level := slog.LevelInfo
		if busy {
			level = slog.LevelDebug
		}
		p.log.Log(ctx, level, "stacks: an automatic deploy was not started", "host", k.host, "stack", k.stack, "commit", head, "error", err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	b := p.budget(k.host)
	b.flying--
	// A plan refused as busy leaves nothing on the controller, and is asked
	// for at every tick while a backup or another change holds the stack.
	if planned || !busy {
		b.deploys++
	}
	st := p.stacks[k]
	st.planning = false
	if err == nil {
		st.applied = head
	}
}
