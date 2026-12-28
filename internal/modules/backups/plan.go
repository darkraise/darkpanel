package backups

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
	"github.com/darkraise/darkpanel/internal/modules/backups/controller"
	"github.com/darkraise/darkpanel/internal/modules/jobs"
)

const (
	planEffectPrefix = ID + ".plan:"
	planTimeout      = 30 * time.Second

	defaultSchedule     = "daily"
	defaultRandomDelay  = 3600
	hourlyRandomDelay   = 600
	maxRandomDelay      = 6 * 3600
	defaultPlanTimeout  = 6 * 3600
	minPlanTimeout      = 10 * 60
	maxPlanTimeout      = 24 * 3600
	maxExcludes         = 50
	maxExcludeLen       = 1024
	maxSourcePaths      = 100
	maxSourcePathLen    = 4096
	maxRetentionPerRule = 10000
)

var (
	slugPattern     = lazyregexp.New(`^[a-z0-9][a-z0-9-]{0,39}$`)
	volumePattern   = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,254}$`)
	instancePattern = lazyregexp.New(`^[a-z0-9][a-z0-9-]{0,30}$`)
)

// RefusedRoots are the paths no source may equal or lie below: the
// kernel's file systems, runtime state and Darkpanel's own keys and
// databases.
var RefusedRoots = []string{"/proc", "/sys", "/dev", "/run", "/etc/darkpanel", "/var/lib/darkpanel"}

// ownDirs are the module's cache and restored copies, which every run leaves
// out: a source in one would store nothing and pass for a success.
var ownDirs = []string{CacheDir, RestoresDir}

// leftOut follows the path of a source in one of ownDirs.
const leftOut = "is left out of every backup, as restored copies and restic's cache are: copy the files elsewhere and back them up there"

// Sources are what a plan backs up.
type Sources struct {
	Paths     []string       `json:"paths,omitempty" jsonschema:"maxItems=100" jsonschema_description:"Absolute, clean paths on the host."`
	Volumes   []VolumeSource `json:"volumes,omitempty" jsonschema:"maxItems=100" jsonschema_description:"Docker volumes, by name."`
	Instances []string       `json:"instances,omitempty" jsonschema:"maxItems=100" jsonschema_description:"Managed database instances; every database of each is dumped."`
}

// VolumeSource is a Docker volume a plan backs up.
type VolumeSource struct {
	Name           string `json:"name" jsonschema:"minLength=1,maxLength=255"`
	StopContainers bool   `json:"stopContainers,omitempty" jsonschema_description:"Stop the containers that mount the volume while it is read."`
}

// Retention is how many snapshots of each period a plan keeps.
type Retention struct {
	Last    int `json:"last,omitempty" jsonschema:"minimum=0,maximum=10000"`
	Hourly  int `json:"hourly,omitempty" jsonschema:"minimum=0,maximum=10000"`
	Daily   int `json:"daily,omitempty" jsonschema:"minimum=0,maximum=10000"`
	Weekly  int `json:"weekly,omitempty" jsonschema:"minimum=0,maximum=10000"`
	Monthly int `json:"monthly,omitempty" jsonschema:"minimum=0,maximum=10000"`
	Yearly  int `json:"yearly,omitempty" jsonschema:"minimum=0,maximum=10000"`
}

func defaultRetention() Retention { return Retention{Daily: 7, Weekly: 4, Monthly: 6} }

// PlanInput is the input of backups.plan.create.
type PlanInput struct {
	Slug               string     `json:"slug" jsonschema:"pattern=^[a-z0-9][a-z0-9-]{0\\,39}$" jsonschema_description:"The plan's name: lower case letters, digits and hyphens."`
	Repo               string     `json:"repo" jsonschema:"minLength=1" jsonschema_description:"The destination id of the host's repository the plan backs up into."`
	Sources            Sources    `json:"sources"`
	Excludes           []string   `json:"excludes,omitempty" jsonschema:"maxItems=50" jsonschema_description:"restic exclude patterns, at most 50."`
	Schedule           string     `json:"schedule,omitempty" jsonschema:"maxLength=256" jsonschema_description:"A systemd calendar expression; daily when omitted."`
	RandomDelaySeconds *int       `json:"randomDelaySeconds,omitempty" jsonschema:"minimum=0,maximum=21600" jsonschema_description:"Delay each run by up to this many seconds, at most 6 hours; when omitted 1 hour, 10 minutes for a schedule of each hour or of several hours of a day, and none for one that runs several times an hour."`
	Retention          *Retention `json:"retention,omitempty" jsonschema_description:"Snapshots to keep; daily 7, weekly 4 and monthly 6 when omitted."`
	TimeoutSeconds     int        `json:"timeoutSeconds,omitempty" jsonschema:"minimum=600,maximum=86400" jsonschema_description:"How long a run may take, 10 minutes to 24 hours; 6 hours when omitted."`
}

// PlanUpdateInput is the input of backups.plan.update: a field left out keeps
// its value.
type PlanUpdateInput struct {
	Slug               string     `json:"slug" jsonschema:"pattern=^[a-z0-9][a-z0-9-]{0\\,39}$" jsonschema_description:"The plan to change."`
	Repo               *string    `json:"repo,omitempty" jsonschema:"minLength=1" jsonschema_description:"The destination id of the host's repository the plan backs up into from now on. Its snapshots so far stay in the one before."`
	Sources            *Sources   `json:"sources,omitempty" jsonschema_description:"All that the plan backs up from now on. The snapshots of what it no longer backs up together stay in the repository."`
	Excludes           *[]string  `json:"excludes,omitempty" jsonschema:"maxItems=50" jsonschema_description:"All its restic exclude patterns from now on, at most 50."`
	Schedule           *string    `json:"schedule,omitempty" jsonschema:"minLength=1,maxLength=256" jsonschema_description:"A systemd calendar expression."`
	RandomDelaySeconds *int       `json:"randomDelaySeconds,omitempty" jsonschema:"minimum=0,maximum=21600" jsonschema_description:"Delay each run by up to this many seconds, at most 6 hours."`
	Retention          *Retention `json:"retention,omitempty" jsonschema_description:"All the snapshots to keep from now on; a period left out here keeps none. The next run removes what this no longer keeps."`
	TimeoutSeconds     *int       `json:"timeoutSeconds,omitempty" jsonschema:"minimum=600,maximum=86400" jsonschema_description:"How long a run may take, 10 minutes to 24 hours."`
}

// planInput is what create and update take: whole is the plan that it asks
// for, of which now is what there is.
type planInput interface {
	PlanInput | PlanUpdateInput
	slug() string
	whole(now *planRecord) PlanInput
}

func (in PlanInput) slug() string                { return in.Slug }
func (in PlanInput) whole(*planRecord) PlanInput { return in }

func (in PlanUpdateInput) slug() string { return in.Slug }
func (in PlanUpdateInput) whole(now *planRecord) PlanInput {
	delay, keep := cmp.Or(in.RandomDelaySeconds, &now.RandomDelaySeconds), cmp.Or(in.Retention, &now.Retention)
	return PlanInput{Slug: now.Slug, Repo: *cmp.Or(in.Repo, &now.Repo), Sources: *cmp.Or(in.Sources, &now.Sources),
		Excludes: *cmp.Or(in.Excludes, &now.Excludes), Schedule: *cmp.Or(in.Schedule, &now.Schedule), RandomDelaySeconds: delay,
		Retention: keep, TimeoutSeconds: *cmp.Or(in.TimeoutSeconds, &now.TimeoutSeconds)}
}

// SlugInput names a plan.
type SlugInput struct {
	Slug string `json:"slug" jsonschema:"pattern=^[a-z0-9][a-z0-9-]{0\\,39}$" jsonschema_description:"The plan's name."`
}

// PlanChanged is the answer of the plan actions.
type PlanChanged struct {
	Slug string `json:"slug"`
}

// planRecord is a plan's settings as its backups_plans row holds them.
type planRecord struct {
	// ID is the change that created the plan: a later plan of its name has
	// another.
	ID                 string    `json:"id"`
	Slug               string    `json:"slug"`
	Repo               string    `json:"repo"`
	Sources            Sources   `json:"sources"`
	Excludes           []string  `json:"excludes"`
	Schedule           string    `json:"schedule"`
	RandomDelaySeconds int       `json:"randomDelaySeconds"`
	Retention          Retention `json:"retention"`
	TimeoutSeconds     int       `json:"timeoutSeconds"`
	Enabled            bool      `json:"enabled"`
	CreatedAt          string    `json:"createdAt"`
	// EnabledAt is when the plan's timer was last turned on, ScheduledAt when
	// its schedule or random delay last changed. The row alone has them: a
	// clock value in the state document would refuse every apply.
	EnabledAt   string `json:"-"`
	ScheduledAt string `json:"-"`
}

// countsFrom is since when the plan has run by the schedule it has now: its
// creation, or when its timer was last turned on or its schedule changed.
func (p *planRecord) countsFrom() string { return max(p.CreatedAt, p.EnabledAt, p.ScheduledAt) }

func fieldRefusal(code errcode.Code, path, msg string) error {
	return core.Definite(&errcode.Error{Code: code, Detail: msg, Fields: []errcode.FieldError{{Path: path, Message: msg}}})
}

func invalid(path, msg string) error { return fieldRefusal(errcode.InvalidInput, path, msg) }

func hasControl(s string) bool { return strings.ContainsFunc(s, unicode.IsControl) }

// refusedSource reports whether the clean path p equals or lies below a
// refused root.
func refusedSource(p string) (bool, error) { return within(p, RefusedRoots) }

// within reports whether the clean path p equals or lies below one of roots,
// as written or where it is on this host, compared by path component.
func within(p string, roots []string) (bool, error) {
	forms, err := hostForms(roots)
	return slices.ContainsFunc(forms, func(root string) bool { return p == root || strings.HasPrefix(p, root+"/") }), err
}

// hostForms are roots and, for each that a symbolic link on this host leads
// elsewhere, where it leads: restic walks resolved paths, where the written
// name of a root matches nothing. A root the host lacks is only written.
func hostForms(roots []string) ([]string, error) {
	out := slices.Clone(roots)
	for _, root := range roots {
		resolved, err := evalSymlinks(root)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return nil, fmt.Errorf("backups: resolve %s: %w", root, err)
		case !slices.Contains(out, resolved):
			out = append(out, resolved)
		}
	}
	return out, nil
}

// severalValues are what a part of a calendar expression has that is not one number.
const severalValues = "*/,."

// defaultDelay is the random delay of a plan that names none: it spreads the plans
// of many hosts, and must not push a run past the next one. It goes by the
// expression alone, since the time between two runs can change from one to the next,
// and a plan and its apply have to come to the same.
func defaultDelay(schedule string) int {
	switch strings.TrimSpace(schedule) {
	case "minutely":
		return 0
	case "hourly":
		return hourlyRandomDelay
	}
	for _, part := range strings.Fields(schedule) {
		hour, rest, ok := strings.Cut(part, ":")
		if !ok {
			continue
		}
		minute, _, _ := strings.Cut(rest, ":")
		switch {
		case strings.ContainsAny(minute, severalValues):
			return 0
		case strings.ContainsAny(hour, severalValues):
			return hourlyRandomDelay
		}
	}
	return defaultRandomDelay
}

// check validates in against the host and returns the plan it describes,
// not yet enabled or created.
func (m module) check(ctx context.Context, env core.Env, in PlanInput) (planRecord, error) {
	p := planRecord{Slug: in.Slug, Repo: in.Repo, Sources: in.Sources, Excludes: in.Excludes, Schedule: in.Schedule,
		Retention: defaultRetention(), TimeoutSeconds: in.TimeoutSeconds}
	if p.Schedule == "" {
		p.Schedule = defaultSchedule
	}
	p.RandomDelaySeconds = defaultDelay(p.Schedule)
	if in.RandomDelaySeconds != nil {
		p.RandomDelaySeconds = *in.RandomDelaySeconds
	}
	if in.Retention != nil {
		p.Retention = *in.Retention
	}
	if p.TimeoutSeconds == 0 {
		p.TimeoutSeconds = defaultPlanTimeout
	}
	if p.Excludes == nil {
		p.Excludes = []string{}
	}
	if !slugPattern.MatchString(p.Slug) {
		return planRecord{}, invalid("/slug", "Use lower case letters, digits and hyphens, at most 40")
	}
	if _, err := loadRepo(ctx, env.DB.Read(), p.Repo); err != nil {
		if errcode.From(err).Code == errcode.NotFound {
			return planRecord{}, invalid("/repo", "This host has no repository at that destination")
		}
		return planRecord{}, err
	}
	if err := m.checkSources(ctx, env, p.Sources); err != nil {
		return planRecord{}, err
	}
	if len(p.Excludes) > maxExcludes {
		return planRecord{}, invalid("/excludes", "Use at most 50 exclude patterns")
	}
	for i, x := range p.Excludes {
		if x == "" || len(x) > maxExcludeLen || hasControl(x) {
			return planRecord{}, invalid(fmt.Sprintf("/excludes/%d", i), "Use one line of 1 to 1024 characters")
		}
	}
	if err := m.checkExcludes(ctx, p); err != nil {
		return planRecord{}, err
	}
	r := p.Retention
	switch {
	case p.TimeoutSeconds < minPlanTimeout || p.TimeoutSeconds > maxPlanTimeout:
		return planRecord{}, invalid("/timeoutSeconds", "Use 10 minutes to 24 hours")
	case p.RandomDelaySeconds < 0 || p.RandomDelaySeconds > maxRandomDelay:
		return planRecord{}, invalid("/randomDelaySeconds", "Use 0 to 6 hours")
	case slices.ContainsFunc(r.rules(), func(k keepRule) bool { return k.n < 0 || k.n > maxRetentionPerRule }):
		return planRecord{}, invalid("/retention", "Keep 0 to 10000 snapshots of each period")
	case r == Retention{}:
		return planRecord{}, invalid("/retention", "Keep at least one snapshot")
	}
	if _, err := jobs.CheckSchedule(ctx, env, p.Schedule); err != nil {
		return planRecord{}, err
	}
	return p, nil
}

func (m module) checkSources(ctx context.Context, env core.Env, s Sources) error {
	if len(s.Paths)+len(s.Volumes)+len(s.Instances) == 0 {
		return invalid("/sources", "Add at least one path, volume or database instance")
	}
	if len(s.Paths) > maxSourcePaths || len(s.Volumes) > maxSourcePaths || len(s.Instances) > maxSourcePaths {
		return invalid("/sources", "Use at most 100 of each kind of source")
	}
	for i, p := range s.Paths {
		at := fmt.Sprintf("/sources/paths/%d", i)
		refused, err := refusedSource(p)
		if err != nil {
			return err
		}
		own, err := within(p, ownDirs)
		switch {
		case err != nil:
			return err
		case len(p) > maxSourcePathLen || hasControl(p) || !filepath.IsAbs(p) || filepath.Clean(p) != p:
			return invalid(at, "Use an absolute path with no . or .. part and no trailing /")
		case refused:
			return fieldRefusal(errcode.BackupsSourceRefused, at, p+" holds system or Darkpanel state and cannot be backed up")
		case own:
			return fieldRefusal(errcode.BackupsSourceRefused, at, p+" "+leftOut)
		case slices.Index(s.Paths, p) != i:
			return invalid(at, p+" is listed twice")
		}
		if _, err := m.d.stat(p); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return invalid(at, "No such path on this host: "+p)
			}
			return invalid(at, "Cannot read "+p+": "+err.Error())
		}
	}
	for i, v := range s.Volumes {
		at := fmt.Sprintf("/sources/volumes/%d/name", i)
		if !volumePattern.MatchString(v.Name) {
			return invalid(at, "Use a Docker volume name")
		}
		if slices.IndexFunc(s.Volumes, func(o VolumeSource) bool { return o.Name == v.Name }) != i {
			return invalid(at, v.Name+" is listed twice")
		}
		_, ok, err := m.d.volume(ctx, v.Name)
		switch {
		case err != nil:
			return invalid(at, silent("Docker did not say whether there is a volume "+v.Name, err))
		case !ok:
			return invalid(at, "No Docker volume "+v.Name+" on this host")
		}
	}
	for i, name := range s.Instances {
		at := fmt.Sprintf("/sources/instances/%d", i)
		if !instancePattern.MatchString(name) {
			return invalid(at, "Use a database instance name")
		}
		if slices.Index(s.Instances, name) != i {
			return invalid(at, name+" is listed twice")
		}
		ok, err := m.d.instance(ctx, env, name)
		switch {
		case err != nil:
			return err
		case !ok:
			return invalid(at, "No managed database instance "+name+" on this host")
		}
	}
	return nil
}

// checkExcludes refuses an exclude that leaves nothing of a source of p: a
// run would store that directory empty and count as a success. A source that
// is a file is stored whatever the excludes say.
func (m module) checkExcludes(ctx context.Context, p planRecord) error {
	if len(p.Excludes) == 0 {
		return nil
	}
	refuse := func(source string, at place) error {
		i := emptiedBy(p.Excludes, at)
		if i < 0 {
			return nil
		}
		if at.real != source {
			source += " (" + at.real + ")"
		}
		return invalid(fmt.Sprintf("/excludes/%d", i), p.Excludes[i]+" covers the whole source "+source+
			": exclude only parts of it, or add !"+literalPattern.Replace(at.named)+" after it to keep the source")
	}
	for _, path := range p.Sources.Paths {
		info, err := m.d.stat(path)
		if err != nil {
			return fmt.Errorf("backups: look at %s: %w", path, err)
		}
		if !info.IsDir() {
			continue
		}
		resolved, err := evalSymlinks(path)
		if err != nil {
			return fmt.Errorf("backups: resolve %s: %w", path, err)
		}
		if err := refuse(path, place{named: path, real: resolved}); err != nil {
			return err
		}
	}
	for _, v := range p.Sources.Volumes {
		at, _, err := m.d.volume(ctx, v.Name)
		if err != nil {
			return errcode.Wrap(errcode.Unavailable, err, "Docker did not answer for volume "+v.Name)
		}
		if at.real == "" {
			continue
		}
		if err := refuse("volume "+v.Name, at); err != nil {
			return err
		}
	}
	return nil
}

// loadPlan reads plan slug's record, nil when there is none.
func loadPlan(ctx context.Context, q querier, slug string) (*planRecord, error) {
	var p planRecord
	var sources, excludes, retention, delay string
	var enabled int
	err := q.QueryRowContext(ctx, `SELECT id, slug, repo, sources_json, excludes_json, schedule, random_delay, retention_json,
		timeout_s, enabled, created_at, enabled_at, scheduled_at FROM backups_plans WHERE slug = ?`, slug).
		Scan(&p.ID, &p.Slug, &p.Repo, &sources, &excludes, &p.Schedule, &delay, &retention, &p.TimeoutSeconds, &enabled, &p.CreatedAt,
			&p.EnabledAt, &p.ScheduledAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("backups: read plan %s: %w", slug, err)
	}
	p.Enabled = enabled == 1
	if p.RandomDelaySeconds, err = strconv.Atoi(delay); err != nil {
		return nil, fmt.Errorf("backups: read plan %s: random delay %q: %w", slug, delay, err)
	}
	for _, f := range []struct {
		raw string
		to  any
	}{{sources, &p.Sources}, {excludes, &p.Excludes}, {retention, &p.Retention}} {
		if err := json.Unmarshal([]byte(f.raw), f.to); err != nil {
			return nil, fmt.Errorf("backups: read plan %s: %w", slug, err)
		}
	}
	return &p, nil
}

// planSlugs are every plan's slug, sorted.
func planSlugs(ctx context.Context, q querier) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT slug FROM backups_plans ORDER BY slug`)
	if err != nil {
		return nil, fmt.Errorf("backups: read the plans: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, fmt.Errorf("backups: read the plans: %w", err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// PlansOf are the plans that dump database instance name, those whose timer is
// off too: they still run when asked to.
func PlansOf(ctx context.Context, db *store.DB, name string) ([]string, error) {
	slugs, err := planSlugs(ctx, db.Read())
	if err != nil {
		return nil, err
	}
	var out []string
	for _, slug := range slugs {
		p, err := loadPlan(ctx, db.Read(), slug)
		if err != nil {
			return nil, err
		}
		if p != nil && slices.Contains(p.Sources.Instances, name) {
			out = append(out, slug)
		}
	}
	return out, nil
}

// storePlan writes p's record at the time now, keeping the run state a run
// wrote. A plan that was off or not there and is on now was turned on now,
// and one that is new or runs by another schedule was scheduled now.
func storePlan(ctx context.Context, tx *sql.Tx, p planRecord, now time.Time) error {
	sources, err := json.Marshal(p.Sources)
	if err != nil {
		return err
	}
	excludes, err := json.Marshal(p.Excludes)
	if err != nil {
		return err
	}
	retention, err := json.Marshal(p.Retention)
	if err != nil {
		return err
	}
	at := now.UTC().Format(timeFormat)
	enabled, enabledAt := 0, ""
	if p.Enabled {
		enabled, enabledAt = 1, at
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO backups_plans (id, slug, repo, sources_json, excludes_json, schedule, random_delay,
		retention_json, timeout_s, enabled, created_at, enabled_at, scheduled_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (slug) DO UPDATE SET id = excluded.id, repo = excluded.repo, sources_json = excluded.sources_json,
		excludes_json = excluded.excludes_json, schedule = excluded.schedule, random_delay = excluded.random_delay,
		retention_json = excluded.retention_json, timeout_s = excluded.timeout_s, enabled = excluded.enabled,
		created_at = excluded.created_at,
		enabled_at = CASE WHEN excluded.enabled = 1 AND backups_plans.enabled = 0 THEN excluded.enabled_at ELSE backups_plans.enabled_at END,
		scheduled_at = CASE WHEN excluded.schedule = backups_plans.schedule AND excluded.random_delay = backups_plans.random_delay
			THEN backups_plans.scheduled_at ELSE excluded.scheduled_at END`,
		p.ID, p.Slug, p.Repo, string(sources), string(excludes), p.Schedule, strconv.Itoa(p.RandomDelaySeconds), string(retention),
		p.TimeoutSeconds, enabled, p.CreatedAt, enabledAt, at)
	if err != nil {
		return fmt.Errorf("backups: write plan %s: %w", p.Slug, err)
	}
	return nil
}

// planDoc is the state document of a plan's effect: its record and units.
type planDoc struct {
	Record  planRecord `json:"record"`
	Service string     `json:"service"`
	Timer   string     `json:"timer"`
}

func (m module) doc(p *planRecord) core.StateDoc {
	if p == nil {
		return core.StateDoc{State: json.RawMessage("null")}
	}
	u := renderUnits(m.d.binary, *p)
	b, _ := json.Marshal(planDoc{Record: *p, Service: u.Service, Timer: u.Timer})
	return core.StateDoc{State: b}
}

func docRecord(d core.StateDoc) (*planRecord, error) {
	var doc *planDoc
	if err := json.Unmarshal(d.State, &doc); err != nil {
		return nil, err
	}
	if doc == nil {
		return nil, nil
	}
	return &doc.Record, nil
}

func digest(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

// setPlan takes plan slug from now to want, nil for no plan. Observe reads
// the record alone, so a change writes it before the units, and an undo
// after them: cut off in between, a change counts as made and can be undone,
// and an undo is run again.
func (m module) setPlan(ctx context.Context, env core.Env, slug string, now, want *planRecord) error {
	if err := writePlan(ctx, env, slug, want); err != nil {
		return err
	}
	return m.setUnits(ctx, env, slug, now, want)
}

// writePlan makes want the record of plan slug; nil deletes it.
func writePlan(ctx context.Context, env core.Env, slug string, want *planRecord) error {
	return env.DB.Write(ctx, func(tx *sql.Tx) error {
		if want != nil {
			return storePlan(ctx, tx, *want, env.Clock.Now())
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM backups_plans WHERE slug = ?`, slug); err != nil {
			return fmt.Errorf("backups: delete plan %s: %w", slug, err)
		}
		return nil
	})
}

// setUnits takes the units of plan slug from now's to want's: nil removes
// them; otherwise the timer runs when want is enabled. A change that failed
// may have left other units than now's, so what the host has decides too.
func (m module) setUnits(ctx context.Context, env core.Env, slug string, now, want *planRecord) error {
	w, ok := env.Files.(core.UnitSetWriter)
	if !ok {
		return errors.New("backups: the file writer cannot write unit sets")
	}
	timer := timerName(slug)
	if want == nil {
		if err := stopTimer(ctx, env, timer); err != nil {
			return err
		}
		for _, name := range []string{timer, serviceName(slug)} {
			if err := w.RemoveUnitInSet(ctx, ID, name); err != nil {
				return err
			}
		}
		// systemd goes on listing a failed unit after its file is gone.
		if st, err := env.Units.State(ctx, serviceName(slug)); err == nil && st.ActiveState == "failed" {
			if err := env.Units.ResetFailed(ctx, serviceName(slug)); err != nil {
				env.Log.Warn("backups: clear the failed state of a deleted plan", "plan", slug, "error", err)
			}
		}
		return env.Units.Reload(ctx)
	}
	files, err := m.unitFiles(slug)
	if err != nil {
		return err
	}
	var before planUnits
	if now != nil {
		before = renderUnits(m.d.binary, *now)
	}
	u := renderUnits(m.d.binary, *want)
	if u != before || u != files {
		for name, text := range map[string]string{serviceName(slug): u.Service, timer: u.Timer} {
			if err := w.WriteUnitInSet(ctx, ID, name, []byte(text)); err != nil {
				return err
			}
		}
		if err := env.Units.Reload(ctx); err != nil {
			return err
		}
	}
	if !want.Enabled {
		return stopTimer(ctx, env, timer)
	}
	start := env.Units.Start
	if u.Timer != before.Timer || u.Timer != files.Timer {
		// A running timer keeps the schedule it started with.
		start = env.Units.Restart
	}
	return errors.Join(env.Units.Enable(ctx, timer), start(ctx, timer))
}

// stopTimer stops timer and keeps it off at boot. systemd refuses to stop
// or disable a unit without a file, which is stopped already.
func stopTimer(ctx context.Context, env core.Env, timer string) error {
	err := errors.Join(env.Units.Stop(ctx, timer), env.Units.Disable(ctx, timer))
	if err == nil {
		return nil
	}
	// Until a reload systemd still knows a unit whose file is gone.
	if rerr := env.Units.Reload(ctx); rerr != nil {
		return errors.Join(err, rerr)
	}
	if st, serr := env.Units.State(ctx, timer); serr == nil && st.LoadState == "not-found" && st.ActiveState != "active" {
		return nil
	}
	return err
}

// unitFiles are the texts of plan slug's unit files on the host, "" for one
// that is missing.
func (m module) unitFiles(slug string) (planUnits, error) {
	var u planUnits
	for name, text := range map[string]*string{serviceName(slug): &u.Service, timerName(slug): &u.Timer} {
		b, err := m.d.readFile(filepath.Join(m.d.unitDir, name))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return planUnits{}, fmt.Errorf("backups: read %s: %w", name, err)
		}
		*text = string(b)
	}
	return u, nil
}

// verifyPlan checks the host holds want for slug, or nothing for nil.
func (m module) verifyPlan(ctx context.Context, env core.Env, slug string, want *planRecord) error {
	got, err := loadPlan(ctx, env.DB.Read(), slug)
	if err != nil {
		return err
	}
	if !bytes.Equal(m.doc(got).State, m.doc(want).State) {
		return fmt.Errorf("backups: plan %s differs from the change", slug)
	}
	var u planUnits
	if want != nil {
		u = renderUnits(m.d.binary, *want)
	}
	files, err := m.unitFiles(slug)
	if err != nil {
		return err
	}
	if files != u {
		return fmt.Errorf("backups: the units of plan %s differ from the change", slug)
	}
	return nil
}

// planChange is one action's move of a plan from now to want.
type planChange struct {
	slug      string
	now, want *planRecord
}

func planResource(slug string) string { return planEffectPrefix + slug }

// apply records the effect, moves the plan and marks the effect made.
func (m module) apply(ctx context.Context, env core.Env, c planChange) (PlanChanged, error) {
	after := m.doc(c.want)
	seq, err := env.Effects.Intend(ctx, core.Effect{
		Kind: core.EffectModify, Resource: planResource(c.slug), Local: true, InverseLocal: true,
		Before: m.doc(c.now), After: &after,
	}, nil)
	if err != nil {
		return PlanChanged{}, err
	}
	if err := m.setPlan(ctx, env, c.slug, c.now, c.want); err != nil {
		return PlanChanged{}, err
	}
	return PlanChanged{Slug: c.slug}, env.Effects.Made(ctx, seq, planResource(c.slug), after)
}

// planUndo is the shared Observe and Inverse of the compensable plan
// actions: a plan's effect is its whole record and units, which the undo
// puts back.
type planUndo struct{ m module }

func (u planUndo) Observe(ctx context.Context, env core.Env, e core.Effect) (core.Observation, error) {
	now, err := loadPlan(ctx, env.DB.Read(), strings.TrimPrefix(e.Resource, planEffectPrefix))
	if err != nil {
		return core.Observation{}, err
	}
	// A run sets back a creation time stamped while the clock was ahead. That
	// is no change of the plan, which an undo would stop at.
	if now != nil && e.After != nil {
		if was, err := docRecord(*e.After); err == nil && was != nil && was.CreatedAt > now.CreatedAt {
			now.CreatedAt = was.CreatedAt
		}
	}
	return core.Observation{Current: u.m.doc(now), Resource: e.Resource, Matches: 1, Exclusive: true}, nil
}

func (u planUndo) Inverse(ctx context.Context, env core.Env, e core.Effect) (core.InverseResult, error) {
	slug := strings.TrimPrefix(e.Resource, planEffectPrefix)
	want, err := docRecord(e.Before)
	if err != nil {
		return core.InverseResult{}, core.Definite(fmt.Errorf("backups: read the effect's prior state: %w", err))
	}
	now, err := loadPlan(ctx, env.DB.Read(), slug)
	if err != nil {
		return core.InverseResult{}, err
	}
	if err := u.m.setUnits(ctx, env, slug, now, want); err != nil {
		return core.InverseResult{}, err
	}
	return core.InverseResult{}, writePlan(ctx, env, slug, want)
}

func (m module) planActions() []core.ActionDef {
	spec := func(verb, summary string) core.ActionSpec {
		return core.ActionSpec{
			Name: ID + ".plan." + verb, Version: 1, Summary: summary, Class: core.ClassCompensable, Side: core.SideAgent,
			LockKeys: []string{LockKey}, MinScope: core.ScopeAdmin, ApplyTimeout: planTimeout,
		}
	}
	run := spec("run", "Run a backup plan now.")
	run.MinScope, run.ForwardOnly, run.Converges = core.ScopeOperate, true, true
	return []core.ActionDef{
		core.DefineMutating[PlanInput, PlanChanged](spec("create", "Create a backup plan: its record, a service that runs it and a timer that starts it."),
			planWrite[PlanInput]{planUndo{m: m}}),
		core.DefineMutating[PlanUpdateInput, PlanChanged](spec("update", "Change a backup plan's sources, schedule, retention or limits; what is left out stays as it is."),
			planWrite[PlanUpdateInput]{planUndo{m: m}}),
		core.DefineMutating[SlugInput, PlanChanged](spec("delete", "Delete a backup plan and its units; its snapshots stay in the repository."),
			planState{m: m, verb: "delete"}),
		core.DefineMutating[SlugInput, PlanChanged](spec("enable", "Start a backup plan's timer and start it at boot."),
			planState{m: m, verb: "enable"}),
		core.DefineMutating[SlugInput, PlanChanged](spec("disable", "Stop a backup plan's timer and keep it off at boot."),
			planState{m: m, verb: "disable"}),
		core.DefineMutating[SlugInput, PlanChanged](run, planRun{m: m}),
		core.DefineRead[controller.NoInput, PlanList](core.ActionSpec{
			Name: ID + ".plan.list", Version: 1, Class: core.ClassRead, Side: core.SideAgent, MinScope: core.ScopeRead,
			Summary: "List this host's backup plans: schedule, next run, last run and whether one runs now.",
		}, planList{m: m}),
		core.DefineRead[jobs.ScheduleInput, ScheduleCheck](core.ActionSpec{
			Name: ID + ".schedule.check", Version: 1, Class: core.ClassRead, Side: core.SideAgent, MinScope: core.ScopeAdmin,
			Summary: "Check a backup schedule and show its next three runs, before any random delay.",
		}, scheduleCheck{m: m}),
	}
}

// scheduleCheck is jobs.schedule.check for a plan's schedule, which works
// while the jobs module is off.
type scheduleCheck struct{ m module }

// ScheduleCheck is the answer of backups.schedule.check.
type ScheduleCheck struct {
	Next []string `json:"next"`
	// TimeZone is optional: an older agent leaves it out, and the default delay too.
	TimeZone            string `json:"timeZone,omitempty" jsonschema_description:"The host's time zone, in which systemd reads an expression that names none; left out when it is not known."`
	DefaultDelaySeconds *int   `json:"defaultDelaySeconds,omitempty" jsonschema:"nullable" jsonschema_description:"The random delay of a new plan with this schedule that names none."`
}

func (c scheduleCheck) Read(ctx context.Context, env core.Env, in jobs.ScheduleInput) (ScheduleCheck, error) {
	next, err := jobs.CheckSchedule(ctx, env, in.Schedule)
	delay := defaultDelay(in.Schedule)
	return ScheduleCheck{Next: next, TimeZone: c.m.d.zone(), DefaultDelaySeconds: &delay}, err
}

// planWrite is backups.plan.create and backups.plan.update.
type planWrite[In planInput] struct{ planUndo }

func (h planWrite[In]) plan(ctx context.Context, env core.Env, in In) (planChange, error) {
	now, err := loadPlan(ctx, env.DB.Read(), in.slug())
	if err != nil {
		return planChange{}, err
	}
	_, create := any(in).(PlanInput)
	switch {
	case create && now != nil:
		return planChange{}, invalid("/slug", "A plan "+now.Slug+" exists already; update it or pick another name")
	case !create && now == nil:
		return planChange{}, invalid("/slug", "There is no plan "+in.slug())
	}
	want, err := h.m.check(ctx, env, in.whole(now))
	if err != nil {
		return planChange{}, err
	}
	if create {
		want.ID, want.Enabled, want.CreatedAt = env.ChangeID, true, env.Clock.Now().UTC().Format(timeFormat)
		return planChange{slug: want.Slug, want: &want}, nil
	}
	want.ID, want.Enabled, want.CreatedAt = now.ID, now.Enabled, now.CreatedAt
	if bytes.Equal(h.m.doc(now).State, h.m.doc(&want).State) {
		return planChange{}, invalid("", "Plan "+want.Slug+" is like this already")
	}
	return planChange{slug: want.Slug, now: now, want: &want}, nil
}

func (h planWrite[In]) Plan(ctx context.Context, env core.Env, in In) (core.PlanOutcome, error) {
	c, err := h.plan(ctx, env, in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	diff, err := h.m.planDiff(ctx, env.DB.Read(), c)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	diff = append(diff, h.m.containerLines(ctx, env, c.want.Sources)...)
	// The apply plans again and gives a new plan its own id and creation time.
	want := *c.want
	want.ID, want.CreatedAt = "", ""
	return core.PlanOutcome{Diff: diff, StateHash: digest(string(h.m.doc(c.now).State), string(h.m.doc(&want).State))}, nil
}

func (h planWrite[In]) Apply(ctx context.Context, env core.Env, in In) (PlanChanged, error) {
	c, err := h.plan(ctx, env, in)
	if err != nil {
		return PlanChanged{}, err
	}
	return h.m.apply(ctx, env, c)
}

func (h planWrite[In]) Verify(ctx context.Context, env core.Env, in In, _ PlanChanged) error {
	now, err := loadPlan(ctx, env.DB.Read(), in.slug())
	if err != nil {
		return err
	}
	if now == nil {
		return fmt.Errorf("backups: plan %s is not on the host", in.slug())
	}
	want, err := h.m.check(ctx, env, in.whole(now))
	if err != nil {
		return err
	}
	want.ID, want.Enabled, want.CreatedAt = now.ID, now.Enabled, now.CreatedAt
	return h.m.verifyPlan(ctx, env, want.Slug, &want)
}

// existing reads plan slug, refusing a plan that is not there.
func existing(ctx context.Context, env core.Env, slug string) (*planRecord, error) {
	if !slugPattern.MatchString(slug) {
		return nil, invalid("/slug", "Use lower case letters, digits and hyphens, at most 40")
	}
	p, err := loadPlan(ctx, env.DB.Read(), slug)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, invalid("/slug", "There is no plan "+slug)
	}
	return p, nil
}

// running reports whether plan slug's service runs, its finish included.
func running(ctx context.Context, env core.Env, slug string) (bool, error) {
	st, err := env.Units.State(ctx, serviceName(slug))
	if err != nil {
		return false, err
	}
	return slices.Contains([]string{"activating", "active", "deactivating", "reloading"}, st.ActiveState), nil
}

func refuseRunning(slug string) error {
	return core.Definite(errcode.New(errcode.BackupsRunning, "plan "+slug+" is running; wait until its run ends"))
}

// planState is backups.plan.delete, enable and disable.
type planState struct {
	m    module
	verb string
}

func (h planState) plan(ctx context.Context, env core.Env, in SlugInput) (planChange, error) {
	now, err := existing(ctx, env, in.Slug)
	if err != nil {
		return planChange{}, err
	}
	if h.verb == "delete" {
		// The run of a deleted plan would record runs nothing lists.
		run, err := running(ctx, env, in.Slug)
		if err != nil {
			return planChange{}, err
		}
		if run {
			return planChange{}, refuseRunning(in.Slug)
		}
		return planChange{slug: in.Slug, now: now}, nil
	}
	want := *now
	want.Enabled = h.verb == "enable"
	if want.Enabled == now.Enabled {
		return planChange{}, invalid("/slug", "Plan "+in.Slug+" is "+h.verb+"d already")
	}
	return planChange{slug: in.Slug, now: now, want: &want}, nil
}

func (h planState) Plan(ctx context.Context, env core.Env, in SlugInput) (core.PlanOutcome, error) {
	c, err := h.plan(ctx, env, in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	var line core.DiffLine
	switch h.verb {
	case "delete":
		line = core.DiffLine{Op: "-", Text: "Delete backup plan " + c.slug + " and its units; its snapshots stay in the repository, and no run removes them any more"}
	case "enable":
		line = core.DiffLine{Op: "+", Text: "Start the timer of backup plan " + c.slug + " and start it at boot"}
	default:
		line = core.DiffLine{Op: "-", Text: "Stop the timer of backup plan " + c.slug + " and keep it off at boot"}
	}
	return core.PlanOutcome{Diff: []core.DiffLine{line}, StateHash: digest(string(h.m.doc(c.now).State), h.verb)}, nil
}

func (h planState) Apply(ctx context.Context, env core.Env, in SlugInput) (PlanChanged, error) {
	c, err := h.plan(ctx, env, in)
	if err != nil {
		return PlanChanged{}, err
	}
	return h.m.apply(ctx, env, c)
}

func (h planState) Verify(ctx context.Context, env core.Env, in SlugInput, _ PlanChanged) error {
	if h.verb == "delete" {
		return h.m.verifyPlan(ctx, env, in.Slug, nil)
	}
	now, err := loadPlan(ctx, env.DB.Read(), in.Slug)
	if err != nil {
		return err
	}
	if now == nil || now.Enabled != (h.verb == "enable") {
		return fmt.Errorf("backups: plan %s is not %sd", in.Slug, h.verb)
	}
	return nil
}

func (h planState) Observe(ctx context.Context, env core.Env, e core.Effect) (core.Observation, error) {
	return planUndo{m: h.m}.Observe(ctx, env, e)
}

func (h planState) Inverse(ctx context.Context, env core.Env, e core.Effect) (core.InverseResult, error) {
	return planUndo{m: h.m}.Inverse(ctx, env, e)
}

// planRun is backups.plan.run: it starts the plan's service once.
type planRun struct{ m module }

func (h planRun) check(ctx context.Context, env core.Env, slug string) (*planRecord, error) {
	p, err := existing(ctx, env, slug)
	if err != nil {
		return nil, err
	}
	run, err := running(ctx, env, slug)
	if err != nil {
		return nil, err
	}
	if run {
		return nil, refuseRunning(slug)
	}
	return p, nil
}

func (h planRun) Plan(ctx context.Context, env core.Env, in SlugInput) (core.PlanOutcome, error) {
	p, err := h.check(ctx, env, in.Slug)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	diff := []core.DiffLine{{Op: " ", Text: "Run backup plan " + in.Slug + " now (" + serviceName(in.Slug) + ")"}}
	return core.PlanOutcome{Diff: append(diff, h.m.containerLines(ctx, env, p.Sources)...), StateHash: digest(string(h.m.doc(p).State))}, nil
}

func (h planRun) Apply(ctx context.Context, env core.Env, in SlugInput) (PlanChanged, error) {
	if _, err := h.check(ctx, env, in.Slug); err != nil {
		return PlanChanged{}, err
	}
	return PlanChanged(in), env.Units.Start(ctx, serviceName(in.Slug))
}

func (h planRun) Verify(context.Context, core.Env, SlugInput, PlanChanged) error { return nil }

// PlanList is the answer of backups.plan.list.
type PlanList struct {
	Plans []PlanView `json:"plans"`
	// TimeZone is optional: an older agent leaves it out.
	TimeZone string `json:"timeZone,omitempty" jsonschema_description:"The host's time zone, such as Europe/Berlin, in which systemd reads a schedule that names none; left out when it is not known."`
}

// PlanView is one plan. Times are RFC 3339 in UTC, "" when there is none.
type PlanView struct {
	Slug               string    `json:"slug"`
	Repo               string    `json:"repo"`
	Sources            Sources   `json:"sources"`
	Excludes           []string  `json:"excludes"`
	Schedule           string    `json:"schedule"`
	ScheduleText       string    `json:"scheduleText" jsonschema_description:"The schedule and its random delay in words."`
	RandomDelaySeconds int       `json:"randomDelaySeconds"`
	Retention          Retention `json:"retention"`
	TimeoutSeconds     int       `json:"timeoutSeconds"`
	Enabled            bool      `json:"enabled"`
	CreatedAt          string    `json:"createdAt"`
	NextRun            string    `json:"nextRun,omitempty"`
	LastRunState       string    `json:"lastRunState,omitempty" jsonschema:"enum=succeeded,enum=partial,enum=failed,enum=skipped"`
	LastRunAt          string    `json:"lastRunAt,omitempty"`
	Running            bool      `json:"running"`
}

type planList struct{ m module }

func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func (l planList) Read(ctx context.Context, env core.Env, _ controller.NoInput) (PlanList, error) {
	tr, ok := env.Units.(core.TimerReader)
	if !ok {
		return PlanList{}, errors.New("backups: the unit client cannot list timers")
	}
	timers, err := tr.Timers(ctx)
	if err != nil {
		return PlanList{}, err
	}
	next := map[string]time.Time{}
	for _, t := range timers {
		next[t.Name] = t.Next
	}
	slugs, err := planSlugs(ctx, env.DB.Read())
	if err != nil {
		return PlanList{}, err
	}
	out := PlanList{Plans: []PlanView{}, TimeZone: l.m.d.zone()}
	for _, slug := range slugs {
		p, err := loadPlan(ctx, env.DB.Read(), slug)
		if err != nil {
			return PlanList{}, err
		}
		if p == nil {
			continue
		}
		v := PlanView{Slug: p.Slug, Repo: p.Repo, Sources: p.Sources, Excludes: p.Excludes, Schedule: p.Schedule,
			ScheduleText: scheduleText(p.Schedule, p.RandomDelaySeconds), RandomDelaySeconds: p.RandomDelaySeconds,
			Retention: p.Retention, TimeoutSeconds: p.TimeoutSeconds, Enabled: p.Enabled, NextRun: stamp(next[timerName(slug)])}
		created, err := time.Parse(timeFormat, p.CreatedAt)
		if err != nil {
			return PlanList{}, fmt.Errorf("backups: read plan %s: %w", slug, err)
		}
		v.CreatedAt = stamp(created)
		var started string
		err = env.DB.Read().QueryRowContext(ctx, `SELECT state, started_at FROM backups_runs WHERE plan = ?
			ORDER BY started_at DESC, id DESC LIMIT 1`, slug).Scan(&v.LastRunState, &started)
		switch {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return PlanList{}, fmt.Errorf("backups: read the last run of %s: %w", slug, err)
		default:
			at, err := time.Parse(timeFormat, started)
			if err != nil {
				return PlanList{}, fmt.Errorf("backups: read the last run of %s: %w", slug, err)
			}
			v.LastRunAt = stamp(at)
		}
		if v.Running, err = running(ctx, env, slug); err != nil {
			return PlanList{}, err
		}
		out.Plans = append(out.Plans, v)
	}
	return out, nil
}
