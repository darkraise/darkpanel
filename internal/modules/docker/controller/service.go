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
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/ext"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
	"github.com/darkraise/darkpanel/internal/modules/docker/autoupdate"
	"github.com/darkraise/darkpanel/internal/modules/docker/imagecheck"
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
	holdFor    = time.Hour
	timeFormat = "2006-01-02T15:04:05Z"

	// maxProjects, maxReferences and maxSignIns bound what of one host's answer
	// is read, and maxNotices and maxUpdates what a host's answers can announce,
	// start and store in each budgetWindow. A project gets one automatic update
	// for each new set of digests, and a host has its images checked once a day.
	// The window is shorter than that, so each daily check finds a new budget.
	maxProjects   = 500
	maxReferences = 1000
	maxSignIns    = 20
	maxNotices    = 200
	maxUpdates    = 1000
	budgetWindow  = 23 * time.Hour
)

// The forms of what a host's answers name: a Compose project or what its
// owner calls it, a registry digest, and a registry as the notification's
// template takes it.
var (
	projectName  = lazyregexp.New(`^[a-z0-9][a-z0-9_-]{0,254}$`)
	digestForm   = lazyregexp.New(`^[a-z0-9]{1,16}:[A-Za-z0-9]{32,128}$`)
	registryName = lazyregexp.New(`^[a-z0-9][a-z0-9.-]{0,253}(:[0-9]{1,5})?$`)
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

// hostBudget counts the notices and the automatic updates a host's answers
// caused since start. warned holds what the log said about the host since.
type hostBudget struct {
	start            time.Time
	notices, updates int
	warned           map[string]bool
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
// creates the automatic updates due, starts the check a rate-limited
// reference waited for and announces each registry that refuses the host's
// sign-in. The audit ingest announces an automatic update that failed, from
// the change's own journal entry.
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
	budgets  map[string]*hostBudget // by host
	refusals map[string][]string    // by host, the registries whose refusal was announced: its rows of docker_registry_notices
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
		budgets: map[string]*hostBudget{}, refusals: map[string][]string{}}
}

func (c *checker) run(ctx context.Context) error {
	defer c.wg.Wait()
	if err := c.forgetGone(ctx); err != nil && ctx.Err() == nil {
		c.log.Warn("docker: forget the notices of hosts that are gone", "error", err)
	}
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
			c.updates(ctx, h)
		})
	}
	for _, h := range hosts {
		s := slot(h, now)
		c.mu.Lock()
		last, ok := c.last[h]
		c.mu.Unlock()
		if !ok {
			last = c.start
		}
		if s.After(last) {
			c.startCheck(ctx, h, func() { c.last[h] = s })
		}
	}
	return nil
}

// startCheck checks host in the background, unless a check of it still
// runs. It calls answered, under c.mu, once the host answered.
func (c *checker) startCheck(ctx context.Context, host string, answered func()) {
	c.mu.Lock()
	busy := c.checking[host]
	c.checking[host] = true
	c.mu.Unlock()
	if busy {
		return
	}
	c.wg.Go(func() {
		ok := c.check(context.WithoutCancel(ctx), host)
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.checking, host)
		if ok {
			answered()
		}
	})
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
	for _, r := range capped(c, host, "references", ans.References, maxReferences) {
		if r.Status != "update_available" {
			continue
		}
		if ref, ok := imagecheck.Normalize(r.Ref); !ok || ref != r.Ref || imagecheck.IsPinned(ref) || !digestForm.MatchString(r.RegistryDigest) {
			c.malformed(host, "references")
			continue
		}
		c.announce(ctx, host, r)
	}
	return true
}

// capped is at most the first n of what host's answer lists as what.
func capped[T any](c *checker, host, what string, list []T, n int) []T {
	if len(list) <= n {
		return list
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.warn(host, "docker: a host lists too many "+what+"; the rest is left out", "count", len(list), "limit", n)
	return list[:n]
}

// malformed logs that host's answer holds an item of what that no host has.
func (c *checker) malformed(host, what string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.warn(host, "docker: a host lists malformed "+what+", which are left out")
}

// warn logs msg about host once in a budgetWindow. The caller holds c.mu.
func (c *checker) warn(host, msg string, args ...any) {
	b := c.budget(host)
	if !b.warned[msg] {
		b.warned[msg] = true
		c.log.Warn(msg, append([]any{"host", host, "until", b.start.Add(budgetWindow)}, args...)...)
	}
}

// budget is host's budget, a new one once the window of the last is over.
// The caller holds c.mu.
func (c *checker) budget(host string) *hostBudget {
	now := c.clock.Now()
	b := c.budgets[host]
	if b == nil || now.Sub(b.start) >= budgetWindow {
		b = &hostBudget{start: now, warned: map[string]bool{}}
		c.budgets[host] = b
	}
	return b
}

// allowNotice takes one notice from host's budget and reports whether there
// was one left.
func (c *checker) allowNotice(host string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	b := c.budget(host)
	if b.notices >= maxNotices {
		c.warn(host, "docker: a host used up its notices; the rest is announced later", "limit", maxNotices)
		return false
	}
	b.notices++
	return true
}

// announce sends image.update_available for r unless it was sent for r's
// digest already, recording the digest in the same transaction. A digest
// the host has no notice left for is not recorded, so a later check of the
// host announces it. A host's checks never overlap.
func (c *checker) announce(ctx context.Context, host string, r reference) {
	var sent string
	err := c.deps.DB.Read().QueryRowContext(ctx, `SELECT digest FROM docker_image_notices WHERE host_id = ? AND ref = ?`, host, r.Ref).Scan(&sent)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		c.log.Warn("docker: read the image notices", "host", host, "ref", r.Ref, "error", err)
		return
	}
	if sent == r.RegistryDigest || !c.allowNotice(host) {
		return
	}
	err = c.deps.DB.Write(ctx, func(tx *sql.Tx) error {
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

// forgetGone deletes the notices about refused sign-ins of hosts that are gone.
func (c *checker) forgetGone(ctx context.Context) error {
	return c.deps.DB.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM docker_registry_notices WHERE host_id NOT IN (SELECT id FROM core_hosts WHERE state != 'revoked')`)
		return err
	})
}

// announced is the registries of host's rows in docker_registry_notices, which
// are read once: only refused changes them. A host's reads never overlap.
func (c *checker) announced(ctx context.Context, host string) ([]string, error) {
	c.mu.Lock()
	known, ok := c.refusals[host]
	c.mu.Unlock()
	if ok {
		return known, nil
	}
	rows, err := c.deps.DB.Read().QueryContext(ctx, `SELECT registry FROM docker_registry_notices WHERE host_id = ?`, host)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var registry string
		if err := rows.Scan(&registry); err != nil {
			return nil, err
		}
		known = append(known, registry)
	}
	return known, rows.Err()
}

// refused sends registry.sign_in_refused for each of the registries that host
// says refuse its sign-in, once until the host no longer says so. One that the
// host has no notice left for is announced when it has.
func (c *checker) refused(ctx context.Context, host string, registries []string) {
	known, err := c.announced(ctx, host)
	if err != nil {
		c.log.Warn("docker: read the notices about refused sign-ins", "host", host, "error", err)
		return
	}
	var now []string
	for _, registry := range capped(c, host, "refused sign-ins", registries, maxSignIns) {
		if !registryName.MatchString(registry) {
			c.malformed(host, "refused sign-ins")
			continue
		}
		if slices.Contains(now, registry) {
			continue
		}
		if slices.Contains(known, registry) || c.allowNotice(host) && c.announceRefusal(ctx, host, registry) {
			now = append(now, registry)
		}
	}
	for _, registry := range known {
		if slices.Contains(now, registry) {
			continue
		}
		if err := c.deps.DB.Write(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `DELETE FROM docker_registry_notices WHERE host_id = ? AND registry = ?`, host, registry)
			return err
		}); err != nil {
			c.log.Warn("docker: forget the notice about a refused sign-in", "host", host, "registry", registry, "error", err)
			now = append(now, registry)
		}
	}
	c.mu.Lock()
	c.refusals[host] = now
	c.mu.Unlock()
}

// announceRefusal sends the notice that registry refuses host's sign-in and
// records it in the same transaction. It reports whether it did. One that fails
// goes back to host's budget, or the tries at every tick would use that up.
func (c *checker) announceRefusal(ctx context.Context, host, registry string) bool {
	at := c.clock.Now().UTC().Format(timeFormat)
	err := c.deps.DB.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO docker_registry_notices (host_id, registry, sent_at) VALUES (?, ?, ?)`, host, registry, at); err != nil {
			return err
		}
		return c.notifier.Emit(ctx, tx, core.NotifyEvent{
			Kind: core.NotifyRegistrySignInRefused, HostID: host,
			DedupeKey: core.NotifyRegistrySignInRefused + ":" + host + ":" + registry + ":" + at,
			Facts:     &core.NotifyFacts{Subject: registry},
		})
	})
	if err != nil {
		c.log.Warn("docker: send registry.sign_in_refused", "host", host, "registry", registry, "error", err)
		c.mu.Lock()
		if b := c.budget(host); b.notices > 0 {
			b.notices--
		}
		c.mu.Unlock()
	}
	return err == nil
}

// updates reads host's project update states, creates the automatic updates
// due, announces the registries that refuse its sign-in, and starts a check
// when a rate-limited reference waited long enough or a sign-in changed: the
// agent asks the registry only for the references that are due. An update that
// is being created is not cut off when ctx ends, but no other follows it.
func (c *checker) updates(ctx context.Context, host string) {
	work := context.WithoutCancel(ctx)
	rctx, cancel := context.WithTimeout(work, readTimeout)
	raw, err := c.deps.Dispatch.Read(rctx, checkPrincipal, host, refUpdates, json.RawMessage(`{}`))
	cancel()
	if err != nil {
		c.log.Debug("docker: a host's image updates did not answer", "host", host, "error", err)
		return
	}
	var ans struct {
		Projects       []project `json:"projects"`
		RetryDue       bool      `json:"retryDue"`
		RefusedSignIns []string  `json:"refusedSignIns"`
	}
	if err := json.Unmarshal(raw, &ans); err != nil {
		c.log.Warn("docker: a host's image updates cannot be read", "host", host, "error", err)
		return
	}
	if ans.RetryDue {
		c.startCheck(ctx, host, func() {})
	}
	c.refused(work, host, ans.RefusedSignIns)
	c.forget(host)
	for _, p := range capped(c, host, "projects", ans.Projects, maxProjects) {
		if ctx.Err() != nil {
			return
		}
		if p.UpdateDue && (!projectName.MatchString(p.Project) || !projectName.MatchString(p.Target) || !validDigests(p.Digest)) {
			c.malformed(host, "projects")
			continue
		}
		c.update(work, host, p)
	}
}

// validDigests reports whether digests are registry digests joined by commas.
func validDigests(digests string) bool {
	for d := range strings.SplitSeq(digests, ",") {
		if !digestForm.MatchString(d) {
			return false
		}
	}
	return true
}

// forget drops host's flights whose time is over.
func (c *checker) forget(host string) {
	now := c.clock.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, f := range c.flights {
		if k.host == host && !now.Before(f.until) {
			delete(c.flights, k)
		}
	}
}

// canUpdate reports whether host has an automatic update left. The caller
// holds c.mu.
func (c *checker) canUpdate(host string) bool {
	if c.budget(host).updates < maxUpdates {
		return true
	}
	c.warn(host, "docker: a host used up its automatic updates", "limit", maxUpdates)
	return false
}

// update plans and applies the automatic update of p as
// system:auto-update when the host reports it due, has one left and no
// change the service applied for the same digests awaits its recorded
// attempt. A plan the action refused is recorded by the host as the attempt,
// which makes the update no longer due. A busy plan or apply is tried again
// at the next tick; any other failure, such as a module turned off on the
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
	due := p.UpdateDue && known && (!flying || !autoupdate.Attempt{Digest: f.digest}.Covers(p.Digest)) && c.canUpdate(host)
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
	planned := err == nil
	if planned {
		_, err = c.deps.Dispatch.Apply(pctx, autoPrincipal, host, ref, pv.PlanID, core.ApplyOptions{})
	}
	code := errcode.From(err).Code
	busy := code == errcode.ChangeBusy || code == errcode.LockHeld
	c.mu.Lock()
	// A plan refused as busy leaves nothing on the controller, and is asked
	// for at every tick while a backup or another change holds the project.
	if planned || !busy {
		c.budget(host).updates++
	}
	switch {
	case err == nil:
	case busy:
		delete(c.flights, k)
	default:
		c.flights[k] = flight{digest: p.Digest, until: now.Add(holdFor)}
	}
	c.mu.Unlock()
	switch {
	case err == nil:
	case busy:
		c.log.Debug("docker: an automatic update is busy; it is tried again at the next tick", "host", host, "project", p.Project, "error", err)
	default:
		c.log.Warn("docker: an automatic update was not started; it is tried again in an hour", "host", host, "project", p.Project,
			"owner", p.Owner, "code", code, "error", err)
	}
}
