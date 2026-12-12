// Package controller is the stacks module's controller side: the service
// that fetches each stack at its poll interval and deploys new heads of
// stacks with auto-deploy on (M12 spec 1.8).
package controller

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/ext"
)

const (
	moduleID = "stacks"
	// ServiceName is the service's name; its audit actor is system:stacks.poll.
	ServiceName = moduleID + ".poll"
	tick        = 20 * time.Second
	readTimeout = 20 * time.Second
	// fetchBudget is a fetch's own budget, its ApplyTimeout on the agent.
	fetchBudget = 5 * time.Minute
	// noticeWindow is the notifier's dedupe window: a failure first seen
	// after a restart is notified only when it is newer, so a restart sends
	// none twice.
	noticeWindow = 10 * time.Minute
	timeFormat   = "2006-01-02T15:04:05Z"
)

var (
	refList   = core.ActionRef{Name: moduleID + ".stack.list", Version: 1}
	refFetch  = core.ActionRef{Name: moduleID + ".stack.fetch", Version: 1}
	refDeploy = core.ActionRef{Name: moduleID + ".stack.deploy", Version: 1}

	pollPrincipal = core.Principal{Actor: "system:" + ServiceName, Scope: core.ScopeOperate, Source: "service"}
	autoPrincipal = core.Principal{Actor: core.ActorAutoDeploy, Scope: core.ScopeOperate, Source: "service"}
)

type auto struct {
	Commit   string `json:"commit"`
	Result   string `json:"result"`
	Code     string `json:"code"`
	ChangeID string `json:"changeId"`
	At       string `json:"at"`
}

type stack struct {
	Name        string `json:"name"`
	PollMinutes int    `json:"pollMinutes"`
	AutoDeploy  bool   `json:"autoDeploy"`
	Deployed    string `json:"deployed"`
	FetchedAt   string `json:"fetchedAt"`
	Auto        *auto  `json:"auto"`
}

type fetched struct {
	Head string `json:"head"`
}

type key struct{ host, stack string }

// Services returns the stacks.poll service.
func Services(deps ext.Deps) []ext.Service {
	p := newPoller(deps)
	return []ext.Service{{Name: ServiceName, Run: p.run}}
}

// poller is stacks.poll: every tick it reads each host's stack list, starts
// a fetch for each stack whose poll interval elapsed, and after a fetch
// that found a new head of a stack with auto-deploy on, plans and applies
// its deploy as system:auto-deploy.
type poller struct {
	deps     ext.Deps
	clock    core.Clock
	notifier core.Notifier
	log      *slog.Logger
	start    time.Time

	mu       sync.Mutex
	last     map[key]time.Time // the last fetch the service started or the host reported
	fetching map[key]bool
	heads    map[key]string // the head each stack's last fetch found
	planning map[key]bool
	seen     map[string]bool // the failed changes already notified
	wg       sync.WaitGroup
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
	return &poller{deps: deps, clock: clock, notifier: core.NotifierOrNop(deps.Notifier), log: log, start: clock.Now(),
		last: map[key]time.Time{}, fetching: map[key]bool{}, heads: map[key]string{}, planning: map[key]bool{}, seen: map[string]bool{}}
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
			p.host(ctx, h, ans.Stacks)
		})
	}
	wg.Wait()
	return nil
}

func (p *poller) host(ctx context.Context, host string, stacks []stack) {
	now := p.clock.Now()
	for _, s := range stacks {
		if a := s.Auto; a != nil && a.Result == "failed" && a.ChangeID != "" {
			p.failed(ctx, host, s.Name, a)
		}
		k := key{host, s.Name}
		p.mu.Lock()
		if at, err := time.Parse(timeFormat, s.FetchedAt); err == nil && at.After(p.last[k]) {
			p.last[k] = at
		}
		due := !p.fetching[k] && now.Sub(p.last[k]) >= time.Duration(max(s.PollMinutes, 1))*time.Minute
		if due {
			p.fetching[k], p.last[k] = true, now
		}
		head := p.heads[k]
		p.mu.Unlock()
		if head != "" {
			p.deploy(ctx, host, s, head)
		}
		if due {
			p.wg.Go(func() {
				defer func() {
					p.mu.Lock()
					delete(p.fetching, k)
					p.mu.Unlock()
				}()
				p.fetch(context.WithoutCancel(ctx), host, s)
			})
		}
	}
}

// failed sends stack.deploy_failed once for a failed automatic deploy.
func (p *poller) failed(ctx context.Context, host, name string, a *auto) {
	p.mu.Lock()
	sent := p.seen[a.ChangeID]
	p.seen[a.ChangeID] = true
	p.mu.Unlock()
	if sent {
		return
	}
	if at, err := time.Parse(timeFormat, a.At); err != nil || at.Before(p.start.Add(-noticeWindow)) {
		return
	}
	p.notify(ctx, host, name, core.NotifyStackDeployFailed+":"+host+":"+a.ChangeID)
}

func (p *poller) notify(ctx context.Context, host, name, dedupe string) {
	if err := p.deps.DB.Write(ctx, func(tx *sql.Tx) error {
		return p.notifier.Emit(ctx, tx, core.NotifyEvent{Kind: core.NotifyStackDeployFailed, HostID: host, DedupeKey: dedupe,
			Facts: &core.NotifyFacts{Subject: name}})
	}); err != nil {
		p.log.Warn("stacks: send stack.deploy_failed", "host", host, "stack", name, "error", err)
	}
}

// fetch fetches stack s and, when auto-deploy is on and the head is new and
// not already attempted, deploys it.
func (p *poller) fetch(ctx context.Context, host string, s stack) {
	fctx, cancel := context.WithTimeout(ctx, fetchBudget)
	defer cancel()
	in, _ := json.Marshal(map[string]string{"name": s.Name})
	raw, err := p.deps.Dispatch.Read(fctx, pollPrincipal, host, refFetch, in)
	if err != nil {
		p.log.Debug("stacks: a fetch did not answer", "host", host, "stack", s.Name, "error", err)
		return
	}
	var f fetched
	if err := json.Unmarshal(raw, &f); err != nil || f.Head == "" {
		return
	}
	p.mu.Lock()
	p.heads[key{host, s.Name}] = f.Head
	p.mu.Unlock()
	p.deploy(ctx, host, s, f.Head)
}

// deploy plans and applies a deploy of head as system:auto-deploy when
// stack s has auto-deploy on, runs another commit and no automatic deploy
// tried head yet, whatever its result: a deploy by a person clears that
// row, and a busy plan writes none, so it is tried again at the next tick.
func (p *poller) deploy(ctx context.Context, host string, s stack, head string) {
	if !s.AutoDeploy || head == s.Deployed || s.Auto != nil && s.Auto.Commit == head {
		return
	}
	k := key{host, s.Name}
	p.mu.Lock()
	busy := p.planning[k]
	p.planning[k] = true
	p.mu.Unlock()
	if busy {
		return
	}
	defer func() {
		p.mu.Lock()
		delete(p.planning, k)
		p.mu.Unlock()
	}()
	in, _ := json.Marshal(map[string]string{"name": s.Name, "commit": head})
	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), fetchBudget)
	defer cancel()
	pv, err := p.deps.Dispatch.Plan(pctx, autoPrincipal, host, refDeploy, in, core.PlanOptions{})
	if err != nil {
		if errcode.From(err).Code != errcode.ChangeBusy {
			p.notify(ctx, host, s.Name, core.NotifyStackDeployFailed+":"+host+":"+s.Name+":"+head)
		}
		return
	}
	if _, err := p.deps.Dispatch.Apply(pctx, autoPrincipal, host, refDeploy, pv.PlanID, core.ApplyOptions{}); err != nil {
		p.log.Warn("stacks: an automatic deploy was not applied", "host", host, "stack", s.Name, "error", err)
	}
}
