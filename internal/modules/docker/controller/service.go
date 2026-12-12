// Package controller is the docker module's controller side: the service
// that checks each host's images once a day, announces updates and runs
// the automatic updates due inside their windows (M12 spec 1.8 and 5).
package controller

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io/fs"
	"log/slog"
	"sync"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/ext"
	"github.com/darkraise/darkpanel/internal/modules/docker/autoupdate"
)

const (
	moduleID = "docker"
	// ServiceName is the service's name; its audit actor is system:docker.imagecheck.
	ServiceName = moduleID + ".imagecheck"
	tick        = 20 * time.Second
	// checkBudget is a check's own budget, its ApplyTimeout on the agent.
	checkBudget = 5 * time.Minute
	readTimeout = 20 * time.Second
	planBudget  = 5 * time.Minute
	// flightFor is how long a project whose automatic change the service
	// applied is not planned again for the same digests while its attempt
	// is not recorded: the update's 30-minute budget and a margin.
	flightFor = 35 * time.Minute
	// holdFor is how long the digests of a project whose automatic plan or
	// apply failed before its action recorded an attempt, other than as
	// busy, are not planned again.
	holdFor = time.Hour
	// noticeWindow is the notifier's dedupe window: a failure first seen
	// after a restart is notified only when it is newer, so a restart sends
	// none twice.
	noticeWindow = 10 * time.Minute
	timeFormat   = "2006-01-02T15:04:05Z"
)

var (
	refCheck   = core.ActionRef{Name: moduleID + ".images.check", Version: 1}
	refUpdates = core.ActionRef{Name: moduleID + ".images.updates", Version: 1}

	// updateRefs is the update action of each owner of a Compose project.
	updateRefs = map[string]core.ActionRef{
		"docker":    {Name: moduleID + ".compose.update", Version: 1},
		"stacks":    {Name: "stacks.stack.update", Version: 1},
		"databases": {Name: "databases.instance.update", Version: 1},
	}

	checkPrincipal = core.Principal{Actor: "system:" + ServiceName, Scope: core.ScopeOperate, Source: "service"}
	autoPrincipal  = core.Principal{Actor: core.ActorAutoUpdate, Scope: core.ScopeOperate, Source: "service"}
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// Migrations returns the module's controller migrations.
func Migrations() fs.FS {
	sub, err := fs.Sub(migrationsFS, "migrations")
	if err != nil {
		// fs.Sub fails only for an invalid path, and this one is a constant.
		panic(err)
	}
	return sub
}

type reference struct {
	Ref            string `json:"ref"`
	Status         string `json:"status"`
	RegistryDigest string `json:"registryDigest"`
}

// project is one project of docker.images.updates; the host decides
// windowOpen and updateDue on its own clock.
type project struct {
	Project     string              `json:"project"`
	Owner       string              `json:"owner"`
	Target      string              `json:"target"`
	WindowOpen  bool                `json:"windowOpen"`
	Digest      string              `json:"digest"`
	UpdateDue   bool                `json:"updateDue"`
	LastAttempt *autoupdate.Attempt `json:"lastAttempt"`
}

type projectKey struct{ host, project string }

// flight is an automatic change the service applied whose attempt the
// host has not recorded yet.
type flight struct {
	digest string
	until  time.Time
}

// Services returns the docker.imagecheck service.
func Services(deps ext.Deps) []ext.Service {
	c := newChecker(deps)
	return []ext.Service{{Name: ServiceName, Run: c.run}}
}

// Minute is the minute of the UTC day, 0-1439, at which host is checked:
// spread over the day by the host id, the same every day.
func Minute(host string) int {
	h := fnv.New32()
	_, _ = h.Write([]byte(host))
	return int(h.Sum32() % 1440)
}

// checker is docker.imagecheck: every tick it starts the daily check of
// each host whose minute of the day passed since its last check, and
// announces each reference that moved to a new registry digest with an
// update available; and it reads each host's project update states,
// creates the automatic updates due and announces the failed ones.
type checker struct {
	deps     ext.Deps
	clock    core.Clock
	notifier core.Notifier
	log      *slog.Logger
	start    time.Time

	mu       sync.Mutex
	last     map[string]time.Time // the slot of each host's last completed check
	checking map[string]bool
	reading  map[string]bool // hosts whose update states are being read
	flights  map[projectKey]flight
	seen     map[string]bool // the failed automatic changes already notified, by host and change
	wg       sync.WaitGroup
}

func newChecker(deps ext.Deps) *checker {
	clock := deps.Clock
	if clock == nil {
		clock = core.SystemClock{}
	}
	log := deps.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &checker{deps: deps, clock: clock, notifier: core.NotifierOrNop(deps.Notifier), log: log, start: clock.Now(),
		last: map[string]time.Time{}, checking: map[string]bool{}, reading: map[string]bool{}, flights: map[projectKey]flight{},
		seen: map[string]bool{}}
}

func (c *checker) run(ctx context.Context) error {
	defer c.wg.Wait()
	for {
		if err := c.tick(ctx); err != nil && ctx.Err() == nil {
			c.log.Warn("docker: check the hosts' images", "error", err)
		}
		fired := make(chan struct{})
		t := c.clock.AfterFunc(tick, func() { close(fired) })
		select {
		case <-ctx.Done():
			t.Stop()
			return nil
		case <-fired:
		}
	}
}

func (c *checker) hosts(ctx context.Context) ([]string, error) {
	rows, err := c.deps.DB.Read().QueryContext(ctx, `SELECT h.id FROM core_hosts h
		LEFT JOIN core_module_state s ON s.host_id = h.id AND s.module_id = ?
		WHERE h.state != 'revoked' AND coalesce(s.enabled, 1) = 1 ORDER BY h.id`, moduleID)
	if err != nil {
		return nil, fmt.Errorf("docker: read the hosts: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("docker: read the hosts: %w", err)
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// slot is the latest instant at or before now at host's minute of the day.
func slot(host string, now time.Time) time.Time {
	now = now.UTC()
	s := time.Date(now.Year(), now.Month(), now.Day(), 0, Minute(host), 0, 0, time.UTC)
	if s.After(now) {
		s = s.AddDate(0, 0, -1)
	}
	return s
}

// tick starts the check of each host whose slot passed since its last
// check, or since the service started for a host not checked yet, so a
// restart starts no burst of checks. A check that fails is tried again at
// the next tick; the agent asks each registry at most once a day whatever
// the number of checks. Every tick also reads each host's update states.
func (c *checker) tick(ctx context.Context) error {
	hosts, err := c.hosts(ctx)
	if err != nil {
		return err
	}
	now := c.clock.Now()
	for _, h := range hosts {
		c.mu.Lock()
		busy := c.reading[h]
		c.reading[h] = true
		c.mu.Unlock()
		if busy {
			continue
		}
		c.wg.Go(func() {
			defer func() {
				c.mu.Lock()
				delete(c.reading, h)
				c.mu.Unlock()
			}()
			c.updates(context.WithoutCancel(ctx), h)
		})
	}
	for _, h := range hosts {
		s := slot(h, now)
		c.mu.Lock()
		last, ok := c.last[h]
		if !ok {
			last = c.start
		}
		due := !c.checking[h] && s.After(last)
		if due {
			c.checking[h] = true
		}
		c.mu.Unlock()
		if !due {
			continue
		}
		c.wg.Go(func() {
			defer func() {
				c.mu.Lock()
				delete(c.checking, h)
				c.mu.Unlock()
			}()
			if c.check(context.WithoutCancel(ctx), h) {
				c.mu.Lock()
				c.last[h] = s
				c.mu.Unlock()
			}
		})
	}
	return nil
}

// check runs docker.images.check on host and announces its updates; ok is
// false when the host did not answer.
func (c *checker) check(ctx context.Context, host string) bool {
	cctx, cancel := context.WithTimeout(ctx, checkBudget)
	defer cancel()
	raw, err := c.deps.Dispatch.Read(cctx, checkPrincipal, host, refCheck, json.RawMessage(`{}`))
	if err != nil {
		c.log.Debug("docker: an image check did not answer", "host", host, "error", err)
		return false
	}
	var ans struct {
		References []reference `json:"references"`
	}
	if err := json.Unmarshal(raw, &ans); err != nil {
		c.log.Warn("docker: a host's image check cannot be read", "host", host, "error", err)
		return false
	}
	for _, r := range ans.References {
		if r.Status == "update_available" && r.RegistryDigest != "" {
			c.announce(ctx, host, r)
		}
	}
	return true
}

// announce sends image.update_available for r unless it was sent for r's
// digest already, recording the digest in the same transaction.
func (c *checker) announce(ctx context.Context, host string, r reference) {
	err := c.deps.DB.Write(ctx, func(tx *sql.Tx) error {
		var sent string
		err := tx.QueryRowContext(ctx, `SELECT digest FROM docker_image_notices WHERE host_id = ? AND ref = ?`, host, r.Ref).Scan(&sent)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if sent == r.RegistryDigest {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO docker_image_notices (host_id, ref, digest, sent_at) VALUES (?, ?, ?, ?)
			ON CONFLICT (host_id, ref) DO UPDATE SET digest = excluded.digest, sent_at = excluded.sent_at`,
			host, r.Ref, r.RegistryDigest, c.clock.Now().UTC().Format(timeFormat)); err != nil {
			return err
		}
		return c.notifier.Emit(ctx, tx, core.NotifyEvent{
			Kind: core.NotifyImageUpdateAvailable, HostID: host,
			DedupeKey: core.NotifyImageUpdateAvailable + ":" + host + ":" + r.Ref + ":" + r.RegistryDigest,
			Facts:     &core.NotifyFacts{Subject: subject(r)},
		})
	})
	if err != nil {
		c.log.Warn("docker: send image.update_available", "host", host, "ref", r.Ref, "error", err)
	}
}

// subject names the reference and the start of its new digest, as the
// notification's template shows them.
func subject(r reference) string {
	return r.Ref + "@" + r.RegistryDigest[:min(len(r.RegistryDigest), len("sha256:")+12)]
}

// updates reads host's project update states, announces each failed
// automatic update and creates the automatic updates due.
func (c *checker) updates(ctx context.Context, host string) {
	rctx, cancel := context.WithTimeout(ctx, readTimeout)
	raw, err := c.deps.Dispatch.Read(rctx, checkPrincipal, host, refUpdates, json.RawMessage(`{}`))
	cancel()
	if err != nil {
		c.log.Debug("docker: a host's image updates did not answer", "host", host, "error", err)
		return
	}
	var ans struct {
		Projects []project `json:"projects"`
	}
	if err := json.Unmarshal(raw, &ans); err != nil {
		c.log.Warn("docker: a host's image updates cannot be read", "host", host, "error", err)
		return
	}
	for _, p := range ans.Projects {
		if a := p.LastAttempt; a != nil && a.Result == autoupdate.Failed && a.ChangeID != "" {
			c.failed(ctx, host, p.Project, a)
		}
		c.update(ctx, host, p)
	}
}

// update plans and applies the automatic update of p as
// system:auto-update when the host reports it due and no change the
// service applied for the same digests awaits its recorded attempt. A
// plan the action refused is recorded by the host as the attempt, which
// makes the update no longer due. A busy plan or apply is tried again at
// the next tick; any other failure, such as a module turned off on the
// host, holds the digests for holdFor, so it is not asked again every
// tick for the whole window.
func (c *checker) update(ctx context.Context, host string, p project) {
	k := projectKey{host, p.Project}
	now := c.clock.Now()
	c.mu.Lock()
	f, flying := c.flights[k]
	if flying && (p.LastAttempt != nil && p.LastAttempt.Digest == f.digest || !now.Before(f.until)) {
		delete(c.flights, k)
		flying = false
	}
	ref, known := updateRefs[p.Owner]
	due := p.UpdateDue && known && (!flying || f.digest != p.Digest)
	if due {
		c.flights[k] = flight{digest: p.Digest, until: now.Add(flightFor)}
	}
	c.mu.Unlock()
	if !due {
		return
	}
	field := "name"
	if p.Owner == "docker" {
		field = "project"
	}
	in, _ := json.Marshal(map[string]string{field: p.Target, "autoDigest": p.Digest})
	pctx, cancel := context.WithTimeout(ctx, planBudget)
	defer cancel()
	pv, err := c.deps.Dispatch.Plan(pctx, autoPrincipal, host, ref, in, core.PlanOptions{})
	if err == nil {
		_, err = c.deps.Dispatch.Apply(pctx, autoPrincipal, host, ref, pv.PlanID, core.ApplyOptions{})
	}
	if err == nil {
		return
	}
	code := errcode.From(err).Code
	c.mu.Lock()
	if code == errcode.ChangeBusy || code == errcode.LockHeld {
		delete(c.flights, k)
	} else {
		c.flights[k] = flight{digest: p.Digest, until: now.Add(holdFor)}
	}
	c.mu.Unlock()
	if code == errcode.ChangeBusy || code == errcode.LockHeld {
		c.log.Debug("docker: an automatic update is busy; it is tried again at the next tick", "host", host, "project", p.Project, "error", err)
		return
	}
	c.log.Warn("docker: an automatic update was not started; it is tried again in an hour", "host", host, "project", p.Project,
		"owner", p.Owner, "code", code, "error", err)
}

// failed sends image.auto_update_failed once for the failed automatic
// change a.
func (c *checker) failed(ctx context.Context, host, name string, a *autoupdate.Attempt) {
	key := host + ":" + a.ChangeID
	c.mu.Lock()
	sent := c.seen[key]
	c.mu.Unlock()
	if sent {
		return
	}
	if at, err := time.Parse(timeFormat, a.At); err != nil || at.Before(c.start.Add(-noticeWindow)) {
		c.mu.Lock()
		c.seen[key] = true
		c.mu.Unlock()
		return
	}
	if err := c.deps.DB.Write(ctx, func(tx *sql.Tx) error {
		return c.notifier.Emit(ctx, tx, core.NotifyEvent{Kind: core.NotifyImageAutoUpdateFailed, HostID: host,
			DedupeKey: core.NotifyImageAutoUpdateFailed + ":" + host + ":" + a.ChangeID, Facts: &core.NotifyFacts{Subject: name}})
	}); err != nil {
		c.log.Warn("docker: send image.auto_update_failed", "host", host, "project", name, "error", err)
		return
	}
	c.mu.Lock()
	c.seen[key] = true
	c.mu.Unlock()
}
