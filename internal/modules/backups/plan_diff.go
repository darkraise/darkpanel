package backups

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
)

func (k Retention) text() string {
	var out []string
	for _, r := range k.rules() {
		if r.n > 0 {
			out = append(out, fmt.Sprintf("%s %d", r.period, r.n))
		}
	}
	return strings.Join(out, ", ")
}

// keepsLess reports whether k can keep fewer snapshots than was: every rule
// keeps some of its own.
func (k Retention) keepsLess(was Retention) bool {
	before := was.rules()
	for i, r := range k.rules() {
		if r.n < before[i].n {
			return true
		}
	}
	return false
}

// kept is a series of snapshots that a plan's runs add to.
type kept struct{ series, of string }

// keeps are the series that a run of p adds to when it finds every source.
func (p *planRecord) keeps() []kept {
	files := slices.Clone(p.Sources.Paths)
	var own []kept
	for _, v := range p.Sources.Volumes {
		name := "volume " + v.Name
		if v.StopContainers {
			own = append(own, kept{p.series("volume", name), name})
		} else {
			files = append(files, name)
		}
	}
	for _, i := range p.Sources.Instances {
		own = append(own, kept{p.series("db", i), "database instance " + i})
	}
	if len(files) == 0 {
		return own
	}
	return append([]kept{{p.series("files", files...), strings.Join(files, ", ")}}, own...)
}

// planDiff says what c makes of a plan: each setting that differs, as it is
// and as it will be, and what becomes of the snapshots there are.
func (m module) planDiff(ctx context.Context, q querier, c planChange) ([]core.DiffLine, error) {
	var diff []core.DiffLine
	line := func(op, text string) { diff = append(diff, core.DiffLine{Op: op, Text: text}) }
	// setting tells the values of a setting that only one of the two has, and
	// all when they are the same in another order.
	setting := func(label string, was, is []string) {
		gone, added := without(was, is), without(is, was)
		if !slices.Equal(without(was, gone), without(is, added)) {
			gone, added = was, is
		}
		for _, v := range gone {
			line("-", label+": "+v)
		}
		for _, v := range added {
			line("+", label+": "+v)
		}
	}
	was, before, here := planTexts{}, planUnits{}, ""
	if c.now != nil {
		repo, err := loadRepo(ctx, q, c.now.Repo)
		if err != nil {
			return nil, err
		}
		here = repo.DestinationName
		was, before = c.now.texts(here), renderUnits(m.d.binary, *c.now)
	}
	repo, err := loadRepo(ctx, q, c.want.Repo)
	if err != nil {
		return nil, err
	}
	is, after := c.want.texts(repo.DestinationName), renderUnits(m.d.binary, *c.want)

	// The series that go on counting, and those that no run adds to any more.
	var goOn, end []string
	if c.now != nil {
		next := c.want.keeps()
		for _, k := range c.now.keeps() {
			if c.now.Repo == c.want.Repo && slices.ContainsFunc(next, func(n kept) bool { return n.series == k.series }) {
				goOn = append(goOn, k.of)
			} else {
				end = append(end, k.of)
			}
		}
		line(" ", "Change backup plan "+c.slug)
	} else {
		line("+", "Create backup plan "+c.slug)
	}
	setting("keeps", was.keeps, is.keeps)
	if len(goOn) > 0 && c.want.Retention.keepsLess(c.now.Retention) {
		line("-", "the next run removes the snapshots that the new rules do not keep; an undo of this change does not bring them back")
	}
	setting("source", was.sources, is.sources)
	setting("exclude", was.excludes, is.excludes)
	if len(goOn) > 0 && len(without(is.excludes, was.excludes)) > 0 {
		line(" ", "what a new exclude leaves out stays in the snapshots so far, until the rules no longer keep those")
	}
	setting("schedule", was.schedule, is.schedule)
	setting("timeout", was.timeout, is.timeout)
	setting("repository", was.repository, is.repository)
	op := "+"
	if c.now != nil {
		op = "~"
	}
	if after.Service != before.Service {
		line(op, filepath.Join(m.d.unitDir, serviceName(c.slug)))
	}
	if after.Timer != before.Timer {
		line(op, filepath.Join(m.d.unitDir, timerName(c.slug)))
	}
	switch {
	case c.now == nil:
		line(" ", "the snapshots of an earlier plan of this name stay in the repository: no run of this one removes them")
	case c.now.Repo != c.want.Repo:
		line(" ", "the snapshots so far stay in the repository at "+here+": no run removes them any more")
	case len(end) > 0:
		line(" ", "the snapshots so far of "+strings.Join(end, "; ")+" stay in the repository: no run removes them any more")
	}
	return diff, nil
}

// planTexts are a plan's settings in words; nil stands for no plan.
type planTexts struct{ keeps, sources, excludes, schedule, timeout, repository []string }

// texts are p's settings in words; repo is the name of its destination.
func (p *planRecord) texts(repo string) planTexts {
	t := planTexts{keeps: []string{p.Retention.text()}, sources: slices.Clone(p.Sources.Paths), excludes: p.Excludes,
		timeout: []string{spanText(p.TimeoutSeconds)}, repository: []string{repo}}
	for _, v := range p.Sources.Volumes {
		text := "volume " + v.Name
		if v.StopContainers {
			text += ", its containers stopped meanwhile"
		}
		t.sources = append(t.sources, text)
	}
	for _, i := range p.Sources.Instances {
		t.sources = append(t.sources, "database instance "+i)
	}
	schedule := scheduleText(p.Schedule, p.RandomDelaySeconds)
	if !strings.HasPrefix(schedule, p.Schedule) {
		schedule += " (" + p.Schedule + ")"
	}
	t.schedule = []string{schedule}
	return t
}

// without is a without the values that b has.
func without(a, b []string) []string {
	return slices.DeleteFunc(slices.Clone(a), func(v string) bool { return slices.Contains(b, v) })
}
