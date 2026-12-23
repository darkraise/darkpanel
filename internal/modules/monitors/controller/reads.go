package controller

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/monitors/check"
	"github.com/darkraise/darkpanel/internal/modules/notify"
)

const (
	recentResolved = day // how long monitors.alert.list keeps a resolved alert
	eventPage      = 50
)

func reads() []core.ActionDef {
	return []core.ActionDef{
		core.DefineRead[NoInput, MonitorList](core.ActionSpec{
			Name: moduleID + ".monitor.list", Version: 1, Side: core.SideController, HostData: core.HostDataFiltered,
			Summary: "List the monitors with their states, and the hosts that check them.",
		}, monitorList{}),
		core.DefineRead[IDInput, MonitorDetails](core.ActionSpec{
			Name: moduleID + ".monitor.get", Version: 1, Side: core.SideController, HostData: core.HostDataFiltered,
			Summary: "Show one monitor with its settings, its uptime and its days.",
		}, monitorGet{}),
		core.DefineRead[HistoryInput, History](core.ActionSpec{
			Name: moduleID + ".monitor.history", Version: 1, Side: core.SideController, HostData: core.HostDataFiltered,
			Summary: "Show how fast a monitor's target answered over a time range.",
		}, monitorHistory{}),
		core.DefineRead[EventsInput, EventList](core.ActionSpec{
			Name: moduleID + ".monitor.events", Version: 1, Side: core.SideController, HostData: core.HostDataFiltered,
			Summary: "List the state changes of a monitor, the newest first.",
		}, monitorEvents{}),
		core.DefineRead[CheckInput, CheckOutput](core.ActionSpec{
			Name: moduleID + ".monitor.check", Version: 1, Side: core.SideController, HostData: core.HostDataNone,
			MinScope: core.ScopeOperate, AnyHostScope: true,
			Summary: "Check monitors now and wait for the results. It needs operate on the host each monitor belongs to, or on the whole fleet for one of no host.",
		}, monitorCheck{}),
		core.DefineRead[TestInput, TestOutput](core.ActionSpec{
			Name: moduleID + ".monitor.test", Version: 1, Side: core.SideController, HostData: core.HostDataFleet,
			MinScope: core.ScopeAdmin,
			Summary:  "Take checks from a host once, without a monitor. Nothing is stored but an audit entry with the caller and the targets, without paths and queries.",
		}, monitorTest{}),
		core.DefineRead[NoInput, AlertList](core.ActionSpec{
			Name: moduleID + ".alert.list", Version: 1, Side: core.SideController, HostData: core.HostDataFiltered,
			Summary: "List the firing alerts of the monitors and of the hosts that check them, and those resolved in the last 24 hours.",
		}, alertList{}),
		core.DefineRead[NoInput, SuggestionList](core.ActionSpec{
			Name: moduleID + ".suggestion.list", Version: 1, Side: core.SideController, HostData: core.HostDataFleet,
			MinScope: core.ScopeAdmin,
			Summary:  "List the websites Darkpanel knows and no monitor watches: proxy hosts, tunnel hostnames, DERP and Headscale servers and the panel itself.",
		}, suggestionList{}),
	}
}

// NoInput is the input of a read that takes none.
type NoInput struct{}

// Monitor is a monitor with what is known of it.
type Monitor struct {
	ID              string            `json:"id"`
	Name            string            `json:"name"`
	Kind            string            `json:"kind" jsonschema:"enum=http,enum=tcp,enum=tls,enum=ping" jsonschema_description:"http watches a website, tcp a port, tls a certificate, ping a machine."`
	Address         string            `json:"address" jsonschema_description:"The target; a URL is cut to its scheme, host and port below admin."`
	HostID          string            `json:"hostId" jsonschema_description:"The host it belongs to; empty for none."`
	HostName        string            `json:"hostName"`
	PlaceID         string            `json:"placeId" jsonschema_description:"The host that checks it; empty when the caller may not see that host, and when it was deleted."`
	PlaceName       string            `json:"placeName"`
	PlaceGone       bool              `json:"placeGone" jsonschema_description:"Whether the host that checked it was deleted, so nothing is measured until another one is chosen."`
	Severity        string            `json:"severity" jsonschema:"enum=warning,enum=critical" jsonschema_description:"Of its alerts."`
	IntervalSeconds int               `json:"intervalSeconds"`
	CreatedAt       time.Time         `json:"createdAt"`
	State           string            `json:"state" jsonschema:"enum=waiting,enum=up,enum=down,enum=unmeasured,enum=paused" jsonschema_description:"waiting: since it was added, resumed or changed it has neither passed a check nor failed often enough to be down. unmeasured: nothing is known at the moment, which says nothing about the target."`
	Detail          string            `json:"detail" jsonschema_description:"Why it is in that state, in words; empty when it is up or paused."`
	Since           time.Time         `json:"since" jsonschema_description:"When the state began."`
	Last            *Last             `json:"last" jsonschema:"nullable" jsonschema_description:"The last check that brought a result; null without one."`
	Run             *Run              `json:"run" jsonschema:"nullable" jsonschema_description:"Checks in a row that point to another state; null without one."`
	FinalHost       string            `json:"finalHost" jsonschema_description:"http: the host the last redirect led to, when it is not the target's."`
	Uptime30        *float64          `json:"uptime30" jsonschema:"nullable" jsonschema_description:"The percentage of the measured time of the last 30 days in which it was up, rounded down to two decimals; null when nothing was measured."`
	Measured30      *float64          `json:"measured30" jsonschema:"nullable" jsonschema_description:"The percentage of the last 30 days that was measured, without the time before its creation and the pauses; null when nothing was measured."`
	Certificate     *CertificateState `json:"certificate" jsonschema:"nullable" jsonschema_description:"The certificate that counts, of several seen lately the one that ends first; null when none was seen. One that is for another name, self-signed or from an unknown authority counts only until another is seen, unless the monitor accepts untrusted ones."`
	PausedUntil     *time.Time        `json:"pausedUntil" jsonschema:"nullable" jsonschema_description:"When the pause ends by itself; null when it does not, or when it is not paused."`
	MayCheck        bool              `json:"mayCheck" jsonschema_description:"Whether the caller may check it now with monitors.monitor.check."`
}

// Last is a monitor's last check that brought a result.
type Last struct {
	At     time.Time `json:"at"`
	Passed bool      `json:"passed"`
	Detail string    `json:"detail" jsonschema_description:"Why it failed, in words; empty when it passed."`
	Ms     int       `json:"ms" jsonschema_description:"How long the answer took, in milliseconds."`
	Status int       `json:"status" jsonschema_description:"http: the code of the answer; 0 without one."`
}

// Run is a row of equal checks that has not changed the state yet.
type Run struct {
	Failed bool `json:"failed" jsonschema_description:"Whether these checks failed, towards down, or passed, towards up."`
	Count  int  `json:"count"`
	Needs  int  `json:"needs" jsonschema_description:"How many in a row change the state."`
}

// CertificateState is what is known of a target's certificate. Of several seen lately the one that ends first counts.
type CertificateState struct {
	Level      string     `json:"level" jsonschema:"enum=fine,enum=warning,enum=critical,enum=ended"`
	Issuer     string     `json:"issuer"`
	NotAfter   time.Time  `json:"notAfter" jsonschema_description:"When it ends, or its chain when that ends first."`
	WarnsAt    time.Time  `json:"warnsAt" jsonschema_description:"When the level becomes warning."`
	CriticalAt time.Time  `json:"criticalAt" jsonschema_description:"When the level becomes critical."`
	Newer      *time.Time `json:"newer" jsonschema:"nullable" jsonschema_description:"The later end that the last check showed, while this one still counts: a server behind the name can still use it. Null without one."`
	Faults     []string   `json:"faults" jsonschema_description:"What is wrong with it, a sentence each."`
}

// Place is a host that checks monitors.
type Place struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Problem    string     `json:"problem" jsonschema_description:"What keeps it from checking: place_offline | place_revoked | module_off | agent_old | agent_new | place_failed, or what it is cut off from: cut_all | cut_public | cut_tailnet | cut_names | cut_public_names | cut_tailnet_names, or of one address family only: cut_all_ipv4 | cut_all_ipv6 | cut_public_ipv4 | cut_public_ipv6; empty for nothing."`
	Detail     string     `json:"detail" jsonschema_description:"The problem in words."`
	Since      *time.Time `json:"since" jsonschema:"nullable" jsonschema_description:"When the problem began; null without one."`
	Monitors   int        `json:"monitors" jsonschema_description:"How many of the monitors in this answer it checks."`
	Unmeasured int        `json:"unmeasured" jsonschema_description:"How many of these are not measured."`
}

// MonitorList is the output of monitors.monitor.list/v1.
type MonitorList struct {
	Monitors []Monitor `json:"monitors" jsonschema_description:"By name: those of the hosts the caller may read, and those of no host for a caller with access to the whole fleet."`
	Places   []Place   `json:"places" jsonschema_description:"The hosts that check these monitors, by name, without those the caller may not read."`
	Running  bool      `json:"running" jsonschema_description:"Whether the controller runs checks. It does not while a restored backup waits for its release, nor right after a start until its clock can be trusted."`
	Untold   *int      `json:"untold" jsonschema:"nullable" jsonschema_description:"How many monitors have alerts that no notification channel takes; null below admin."`
	Unwarned *int      `json:"unwarned" jsonschema:"nullable" jsonschema_description:"Of how many others no channel takes the warnings about the certificate, which are no critical alerts even for a critical monitor; null below admin."`
}

// MonitorDetails is the output of monitors.monitor.get/v1.
type MonitorDetails struct {
	Monitor    Monitor    `json:"monitor"`
	Definition Definition `json:"definition" jsonschema_description:"Its settings, defaults included. Below admin the target is cut as address is, and the expected text is left out."`
	Uptime     []Uptime   `json:"uptime" jsonschema_description:"For the last 24 hours, and for the last 7, 30 and 90 days in UTC, today included."`
	Days       []Day      `json:"days" jsonschema_description:"The last 90 days in UTC, today included, the oldest first, from its creation on."`
}

// Uptime is how much of a time range a monitor was up.
type Uptime struct {
	Range           string   `json:"range" jsonschema:"enum=24h,enum=7d,enum=30d,enum=90d"`
	Percent         *float64 `json:"percent" jsonschema:"nullable" jsonschema_description:"The percentage of the measured time in which it was up, rounded down to two decimals; null when nothing was measured."`
	MeasuredPercent *float64 `json:"measuredPercent" jsonschema:"nullable" jsonschema_description:"The percentage of the time that was measured, without the time before its creation and the pauses; null when that leaves none."`
	DownSeconds     int      `json:"downSeconds"`
}

// Day is how one day of a monitor went, in seconds of each state. A day has 86,400, but for the one of the creation
// and today.
type Day struct {
	Day        string `json:"day" jsonschema_description:"The date in UTC, such as 2026-12-22."`
	Up         int    `json:"up"`
	Down       int    `json:"down"`
	Unmeasured int    `json:"unmeasured"`
	Paused     int    `json:"paused"`
}

// HistoryInput is the input of monitors.monitor.history/v1.
type HistoryInput struct {
	ID    string `json:"id" jsonschema:"minLength=1" jsonschema_description:"The monitor's id."`
	Range string `json:"range" jsonschema:"enum=24h,enum=7d,enum=30d,enum=90d" jsonschema_description:"How far back from now."`
}

// History is the output of monitors.monitor.history/v1.
type History struct {
	StepSeconds int     `json:"stepSeconds" jsonschema_description:"The length of a point's step, at least two intervals of the monitor."`
	Points      []Point `json:"points" jsonschema_description:"One for each step of the range, the oldest first, at most 720."`
}

// Point is one step of a history.
type Point struct {
	At     time.Time `json:"at" jsonschema_description:"When the step begins."`
	AvgMs  *int      `json:"avgMs" jsonschema:"nullable" jsonschema_description:"The average time an answer took in the checks that passed; null without one."`
	MaxMs  *int      `json:"maxMs" jsonschema:"nullable" jsonschema_description:"The longest such time; null without one."`
	Checks int       `json:"checks" jsonschema_description:"How many checks brought a result."`
	Failed int       `json:"failed" jsonschema_description:"How many of them failed."`
}

// EventsInput is the input of monitors.monitor.events/v1.
type EventsInput struct {
	ID     string     `json:"id" jsonschema:"minLength=1" jsonschema_description:"The monitor's id."`
	Before *time.Time `json:"before,omitempty" jsonschema_description:"Only events before this time, such as the next of the page before; the newest when left out."`
}

// EventList is the output of monitors.monitor.events/v1.
type EventList struct {
	Events []Event    `json:"events" jsonschema_description:"At most 50, the newest first."`
	Next   *time.Time `json:"next" jsonschema:"nullable" jsonschema_description:"The before of the next page; null on the last."`
}

// Event is one change of a monitor's state.
type Event struct {
	At      time.Time `json:"at"`
	State   string    `json:"state" jsonschema:"enum=waiting,enum=up,enum=down,enum=unmeasured,enum=paused" jsonschema_description:"The state that began."`
	Detail  string    `json:"detail" jsonschema_description:"Why, in words; empty for up, paused and waiting."`
	Seconds int       `json:"seconds" jsonschema_description:"How long it lasted, or has lasted so far."`
}

// CheckInput is the input of monitors.monitor.check/v1.
type CheckInput struct {
	IDs []string `json:"ids" jsonschema_description:"The ids of 1 to 50 monitors, none of them paused."`
}

// CheckOutput is the output of monitors.monitor.check/v1.
type CheckOutput struct {
	Results []Checked `json:"results" jsonschema_description:"One for each id, in order, but none for a monitor that was deleted meanwhile."`
}

// Checked is what monitors.monitor.check found out about one monitor.
type Checked struct {
	ID      string  `json:"id"`
	Problem string  `json:"problem" jsonschema_description:"Why it was not checked, in words; empty when it was, whether the check passed or failed."`
	Monitor Monitor `json:"monitor" jsonschema_description:"The monitor afterwards."`
}

// TestInput is the input of monitors.monitor.test/v1.
type TestInput struct {
	PlaceID string        `json:"placeId,omitempty" jsonschema_description:"The host to check from; the controller's own when left out."`
	Checks  []check.Check `json:"checks" jsonschema_description:"1 to 100."`
}

// TestOutput is the output of monitors.monitor.test/v1.
type TestOutput struct {
	Problem string   `json:"problem" jsonschema_description:"Why nothing was checked, in words; empty when the host checked."`
	Results []Tested `json:"results" jsonschema_description:"One for each check, in order; empty with a problem."`
}

// Tested is the result of one check of a test.
type Tested struct {
	ID              string     `json:"id" jsonschema_description:"The check's."`
	Passed          bool       `json:"passed"`
	Detail          string     `json:"detail" jsonschema_description:"Why it did not pass, in words; empty when it did."`
	Ms              int        `json:"ms" jsonschema_description:"How long the answer took, in milliseconds."`
	Status          int        `json:"status" jsonschema_description:"http: the code of the answer; 0 without one."`
	CertificateEnds *time.Time `json:"certificateEnds" jsonschema:"nullable" jsonschema_description:"When the target's certificate ends; null when none was seen."`
}

// AlertList is the output of monitors.alert.list/v1.
type AlertList struct {
	Alerts []Alert `json:"alerts" jsonschema_description:"The firing alerts, then those resolved in the last 24 hours, each the newest first: of monitors the caller may read, and of hosts that check."`
}

// Alert is an alert about a monitor or about a host that checks.
type Alert struct {
	Kind      string    `json:"kind" jsonschema:"enum=down,enum=certificate,enum=cut_off,enum=no_result" jsonschema_description:"down and certificate are about a monitor. cut_off, for a host that reaches none of its targets, and no_result, for monitors without a result for 10 minutes, are about a host that checks."`
	MonitorID string    `json:"monitorId" jsonschema_description:"Empty for an alert about a host that checks."`
	HostID    string    `json:"hostId" jsonschema_description:"The host the monitor belongs to, or the one that checks; empty for a monitor of no host, and for the monitors that no host checks."`
	HostName  string    `json:"hostName"`
	Title     string    `json:"title" jsonschema_description:"Such as: shop is down."`
	Detail    string    `json:"detail" jsonschema_description:"In at most 90 characters: why it fires, or how long it lasted once it is resolved. For a certificate it is when that ends, the new one's once it is resolved."`
	Severity  string    `json:"severity" jsonschema:"enum=warning,enum=critical"`
	State     string    `json:"state" jsonschema:"enum=firing,enum=resolved"`
	Since     time.Time `json:"since" jsonschema_description:"When it fired, or when it was resolved."`
	Monitors  int       `json:"monitors" jsonschema_description:"1 for an alert about a monitor; for one about a host, how many monitors that host checks, and for the one about monitors without such a host, how many these are, as far as the caller may read them."`
}

// SuggestionList is the output of monitors.suggestion.list/v1.
type SuggestionList struct {
	Suggestions []Suggestion `json:"suggestions" jsonschema_description:"By name."`
	Monitored   int          `json:"monitored" jsonschema_description:"How many names are left out because an http monitor watches them already."`
	TurnedOff   int          `json:"turnedOff" jsonschema_description:"How many proxy hosts are left out because they are turned off."`
	Unreadable  []string     `json:"unreadable" jsonschema_description:"The names of the hosts that did not answer in time, so their names are missing."`
	Unlisted    []string     `json:"unlisted" jsonschema_description:"Where Darkpanel knows more names than the 300 of one answer, in words as sources has them. They follow once some of these are monitored."`
}

// Suggestion is a website that could be monitored, as monitors.suggestion.add takes it.
type Suggestion struct {
	Name            string   `json:"name" jsonschema_description:"A free name for the monitor."`
	Target          string   `json:"target" jsonschema_description:"The URL to check."`
	HostID          string   `json:"hostId" jsonschema_description:"The host it belongs to; empty when that is none or not certain."`
	HostName        string   `json:"hostName"`
	ExpectStatus    string   `json:"expectStatus" jsonschema_description:"The accepted codes and ranges; empty for the default. Behind an access list they include 401 and 403, which the proxy answers without asking the site: such a monitor tells whether the proxy works, and nothing about the site."`
	AcceptUntrusted bool     `json:"acceptUntrusted" jsonschema_description:"Whether its certificate is self-signed on purpose."`
	Sources         []string `json:"sources" jsonschema_description:"Where Darkpanel knows it from, in words, such as: Nginx Proxy Manager on web-1."`
}

// known is a stored monitor with what is known of it.
type known struct {
	monitor
	host, place string // their names
	standing
	problem      string   // what keeps its place from checking, a reason
	cut          string   // what its place is cut off from, a reason; it checks all the same
	problemSince int64    // when the problem began, or else the cut
	changes      []change // of its state, that are to be written

	// What only the service that takes the checks knows.
	trace   *trace
	looksUp string // the name that a check looks up, "" when the target is an address
	behind  string // the scope its host was cut off from when the pass began, and which hid it
}

// cutOrder is which of several scopes a place is cut off from stands for all of them.
var cutOrder = []string{check.CutAll, check.CutPublic, check.CutAllIPv4, check.CutAllIPv6, check.CutPublicIPv4, check.CutPublicIPv6,
	check.CutTailnet, check.CutNames, check.CutPublicNames, check.CutTailnetNames}

// survey reads the monitors that a condition on m selects, "TRUE" for all, with what is known of them, by name.
func survey(ctx context.Context, q querier, condition string, args ...any) ([]known, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+monitorColumns+`, `+standingColumns+`, coalesce(h.name, ''), coalesce(p.name, ''),
		coalesce(l.problem, 0), coalesce(l.problem_since, 0), coalesce(l.cuts, '{}')
		FROM monitors_monitors m JOIN monitors_state s ON s.monitor = m.n LEFT JOIN core_hosts h ON h.id = m.host_id
		LEFT JOIN core_hosts p ON p.id = m.place_id LEFT JOIN monitors_places l ON l.host_id = m.place_id
		WHERE `+condition+` ORDER BY m.name`, args...)
	if err != nil {
		return nil, fmt.Errorf("monitors: read the monitors: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []known
	for rows.Next() {
		var k known
		var problem int
		var cutsJSON string
		if err := rows.Scan(append(append(k.monitor.fields(), k.standing.fields()...), &k.host, &k.place, &problem, &k.problemSince,
			&cutsJSON)...); err != nil {
			return nil, fmt.Errorf("monitors: read the monitors: %w", err)
		}
		cuts, err := cutsOf(cutsJSON)
		if err != nil {
			return nil, err
		}
		if k.problem = check.Reason(problem); k.problem == "" {
			if i := slices.IndexFunc(cutOrder, func(scope string) bool { _, ok := cuts[scope]; return ok }); i >= 0 {
				k.cut, k.problemSince = cutOrder[i], cuts[cutOrder[i]].Since
			}
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// reader is who reads, and when.
type reader struct {
	core.Access
	now int64
}

func readerOf(env core.Env) reader {
	return reader{Access: env.Principal.HostAccess(), now: env.Clock.Now().Unix()}
}

func (r reader) admin() bool { return r.Fleet && r.AllHosts(core.ScopeAdmin) }

// at is a stored time as r sees it: none lies ahead, even when the clock did.
func (r reader) at(unix int64) time.Time { return time.Unix(min(unix, r.now), 0).UTC() }

// find is survey for the one monitor that r asks for. One that r may not see does not exist.
func (r reader) find(ctx context.Context, q querier, id string) (known, error) {
	list, err := survey(ctx, q, "m.id = ?", id)
	if err != nil {
		return known{}, err
	}
	if len(list) == 0 || !r.Sees(list[0].HostID) {
		return known{}, notFound(id)
	}
	return list[0], nil
}

// placeName is the name of the host that checks k, or "" when r may not see that host.
func (r reader) placeName(k known) string {
	if k.PlaceID == "" || !r.Sees(k.PlaceID) {
		return ""
	}
	return k.place
}

// cutTarget is d's target as others than admins see it: a URL is cut to its scheme, host and port, because the rest can
// hold a token.
func (d Definition) cutTarget() string {
	if d.Kind != check.KindHTTP {
		return d.Target
	}
	scheme, rest, _ := strings.Cut(d.Target, "://")
	if i := strings.IndexAny(rest, "/?"); i >= 0 {
		rest = rest[:i]
	}
	return scheme + "://" + rest
}

// view shows k, which has been brought to the time of r, without its uptime.
func (r reader) view(k known) Monitor {
	place := r.placeName(k)
	out := Monitor{ID: k.id, Name: k.Name, Kind: k.Kind, Address: k.cutTarget(), HostID: k.HostID, HostName: k.host,
		PlaceName: place, PlaceGone: k.PlaceID == "", Severity: k.Severity, IntervalSeconds: k.IntervalSeconds, CreatedAt: r.at(k.createdAt),
		State: k.state, Since: r.at(k.since), FinalHost: k.finalHost, Certificate: r.certificate(k)}
	// For a monitor of no host this is the scope on every host.
	out.MayCheck = r.On(k.HostID).Allows(core.ScopeOperate)
	if r.admin() {
		out.Address = k.Target
	}
	if place != "" {
		out.PlaceID = k.PlaceID
	}
	if k.pausedUntil != 0 {
		until := time.Unix(k.pausedUntil, 0).UTC()
		out.PausedUntil = &until
	}
	why := func(reason, status int, fault string) string {
		return check.Sentence(check.Reason(reason), check.Words{Place: place, TimeoutSeconds: k.TimeoutSeconds, Status: status, Fault: fault})
	}
	if k.checkedAt != 0 {
		out.Last = &Last{At: r.at(k.checkedAt), Passed: k.code == 0, Detail: why(k.code, k.status, k.fault), Ms: k.ms, Status: k.status}
	}
	switch {
	case k.state == stateDown || k.state == stateUnmeasured:
		out.Detail = why(k.reason, k.detailStatus, k.detailFault)
	case k.state == stateWaiting && out.Last != nil: // it failed, and the next ones decide
		out.Detail = out.Last.Detail
	case k.state == stateWaiting:
		out.Detail = k.firstCheck(place)
	}
	switch {
	case k.settled != stateDown && k.failures > 0:
		out.Run = &Run{Failed: true, Count: min(k.failures, k.DownAfter), Needs: k.DownAfter}
	case k.settled == stateDown && k.successes > 0:
		out.Run = &Run{Count: k.successes, Needs: k.UpAfter}
	}
	return out
}

// firstCheck says when a waiting monitor is checked, or why its last check brought no result. place is the name of the
// host that checks, "" for a reader who may not see it.
func (k known) firstCheck(place string) string {
	words := check.Words{Place: place}
	switch {
	case k.PlaceID == "":
		return check.Sentence(check.PlaceGone, words)
	case !running.Load():
		return "the first check runs when the controller checks again"
	case k.problem != "":
		return check.Sentence(k.problem, words) + ": the first check runs when it is back"
	case k.miss != 0:
		return check.Sentence(check.Reason(k.miss), words)
	}
	return "the first check runs now"
}

// catchUp brings k to the time of r while no service does it: a pause that is over ends, after which a monitor counts as
// never checked, and a monitor whose last result is too old is not measured. It answers the changes of state this takes,
// which no history holds.
func (r reader) catchUp(k *known) []change {
	if running.Load() {
		return nil
	}
	if k.state == statePaused && k.pausedUntil != 0 && k.pausedUntil <= r.now {
		end := k.pausedUntil
		k.standing, k.pausedAt, k.pausedUntil = standing{countsUntil: lasting(end, k.IntervalSeconds)}, 0, 0
		k.enter(change{at: end, state: stateWaiting})
	}
	if k.state != statePaused {
		k.lapse(r.now, "")
	}
	return k.changes
}

func (r reader) certificate(k known) *CertificateState {
	if k.certUntil == 0 {
		return nil
	}
	warns, critical := steps(k.certFrom, k.certUntil, k.CertDays)
	c := &CertificateState{Level: level(k.certUntil, warns, critical, r.now), Issuer: k.certIssuer, NotAfter: time.Unix(k.certUntil, 0).UTC(),
		WarnsAt: check.Sendable(time.Unix(warns, 0)), CriticalAt: check.Sendable(time.Unix(critical, 0)), Faults: []string{}}
	if k.certNewer != 0 {
		newer := time.Unix(k.certNewer, 0).UTC()
		c.Newer = &newer
	}
	if k.certFaults != "" {
		for f := range strings.SplitSeq(k.certFaults, ",") {
			c.Faults = append(c.Faults, check.Sentence(check.BadCertificate, check.Words{Fault: f}))
		}
	}
	return c
}

// The levels of a certificate.
const (
	levelFine     = "fine"
	levelWarning  = "warning"
	levelCritical = "critical"
	levelEnded    = "ended"
)

// steps are the times at which the warning about a certificate and its last step begin. days is the monitor's own
// setting for the warning, 0 for a share of the lifetime; the last step never comes before it.
func steps(from, until int64, days int) (warns, critical int64) {
	life := until - from
	warning := min(21*day, life*15/100)
	if days > 0 {
		warning = int64(days) * day
	}
	return until - warning, until - min(7*day, life*5/100, warning)
}

func level(until, warns, critical, now int64) string {
	switch {
	case now >= until:
		return levelEnded
	case now >= critical:
		return levelCritical
	case now >= warns:
		return levelWarning
	}
	return levelFine
}

type monitorList struct{}

func (monitorList) Read(ctx context.Context, env core.Env, _ NoInput) (MonitorList, error) {
	q, r := env.DB.Read(), readerOf(env)
	list, err := survey(ctx, q, "TRUE")
	if err != nil {
		return MonitorList{}, err
	}
	list = slices.DeleteFunc(list, func(k known) bool { return !r.Sees(k.HostID) })
	out := MonitorList{Running: running.Load()}
	if out.Monitors, err = r.views(ctx, q, list); err != nil {
		return MonitorList{}, err
	}
	places := map[string]*Place{}
	for i, k := range list {
		m := out.Monitors[i]
		if m.PlaceID == "" {
			continue
		}
		p := places[m.PlaceID]
		if p == nil {
			problem := cmp.Or(k.problem, k.cut)
			p = &Place{ID: m.PlaceID, Name: m.PlaceName, Problem: problem, Detail: check.Sentence(problem, check.Words{Place: m.PlaceName})}
			if problem != "" {
				since := r.at(k.problemSince)
				p.Since = &since
			}
			places[m.PlaceID] = p
		}
		p.Monitors++
		if m.State == stateUnmeasured {
			p.Unmeasured++
		}
	}
	out.Places = make([]Place, 0, len(places))
	for _, p := range places {
		out.Places = append(out.Places, *p)
	}
	slices.SortFunc(out.Places, func(a, b Place) int { return strings.Compare(a.Name+"\x00"+a.ID, b.Name+"\x00"+b.ID) })
	if r.admin() {
		alerts, warnings, err := untold(ctx, q, list)
		if err != nil {
			return MonitorList{}, err
		}
		out.Untold, out.Unwarned = &alerts, &warnings
	}
	return out, nil
}

// untold counts the monitors whose alerts no notification channel takes, and those others of which none takes the
// warnings about the certificate.
func untold(ctx context.Context, q querier, list []known) (alerts, warnings int, err error) {
	type route struct{ severity, host string }
	taken := map[route]bool{}
	for _, k := range list {
		all, mildest := route{k.Severity, k.HostID}, route{k.leastSeverity(), k.HostID}
		if k.certUntil != 0 { // a redirect led to a certificate
			mildest.severity = core.SeverityWarning
		}
		for _, r := range []route{all, mildest} {
			if _, ok := taken[r]; ok {
				continue
			}
			names, err := notify.Receivers(ctx, q, core.NotifyAlertFiring, r.severity, r.host)
			if err != nil {
				return 0, 0, err
			}
			taken[r] = len(names) > 0
		}
		switch {
		case !taken[all]:
			alerts++
		case !taken[mildest]:
			warnings++
		}
	}
	return alerts, warnings, nil
}

type monitorGet struct{}

func (monitorGet) Read(ctx context.Context, env core.Env, in IDInput) (MonitorDetails, error) {
	q, r := env.DB.Read(), readerOf(env)
	k, err := r.find(ctx, q, in.ID)
	if err != nil {
		return MonitorDetails{}, err
	}
	list := []known{k}
	views, err := r.views(ctx, q, list)
	if err != nil {
		return MonitorDetails{}, err
	}
	out := MonitorDetails{Monitor: views[0], Definition: k.Definition}
	out.Definition.Target, out.Definition.PlaceID = out.Monitor.Address, out.Monitor.PlaceID
	if !r.admin() {
		out.Definition.ExpectText = ""
	}
	out.Uptime, out.Days, err = r.days(ctx, q, list[0])
	return out, err
}

type monitorHistory struct{}

func (monitorHistory) Read(ctx context.Context, env core.Env, in HistoryInput) (History, error) {
	q, r := env.DB.Read(), readerOf(env)
	k, err := r.find(ctx, q, in.ID)
	if err != nil {
		return History{}, err
	}
	// Results are kept for a day, and what each hour came to for longer.
	span, step, unit := int64(day), int64(120), int64(1)
	switch in.Range {
	case "7d":
		span, step, unit = 7*day, hour, hour
	case "30d":
		span, step, unit = 30*day, hour, hour
	case "90d":
		span, step, unit = 90*day, 3*hour, hour
	}
	// With two intervals in a step, neighbouring steps both hold a check.
	step = max(step, (2*int64(k.IntervalSeconds)+unit-1)/unit*unit)
	first, last := (r.now-span)/step+1, r.now/step
	out := History{StepSeconds: int(step), Points: make([]Point, last-first+1)}
	for i := range out.Points {
		out.Points[i].At = time.Unix((first+int64(i))*step, 0).UTC()
	}
	query, args := `SELECT at / ?1, count(*), sum(code <> 0), avg(ms) FILTER (WHERE code = 0), max(ms) FILTER (WHERE code = 0)
		FROM monitors_results WHERE at >= ?2 AND at <= ?3 AND monitor = ?4 GROUP BY 1`, []any{step, first * step, r.now, k.n}
	if unit == hour {
		open, err := unbooked(ctx, q, "hour", r.now/hour, openHours)
		if err != nil {
			return History{}, err
		}
		query, args = `SELECT hour * 3600 / ?1, sum(checks), sum(failed), sum(ms_avg * (checks - failed)) * 1.0 / nullif(sum(checks - failed), 0),
			max(ms_max) FROM (SELECT hour, checks, failed, ms_avg, ms_max FROM monitors_hours WHERE monitor = ?4 AND hour >= ?2 / 3600 AND hour < ?5
			UNION ALL SELECT at / 3600, count(*), sum(code <> 0), avg(ms) FILTER (WHERE code = 0), max(ms) FILTER (WHERE code = 0)
			FROM monitors_results WHERE at >= max(?2, ?5 * 3600) AND at <= ?3 AND monitor = ?4 GROUP BY 1) GROUP BY 1`, append(args, open)
	}
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return History{}, fmt.Errorf("monitors: read the history of monitor %s: %w", k.id, err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var at int64
		var checks, failed int
		var avg sql.NullFloat64
		var longest sql.NullInt64
		if err := rows.Scan(&at, &checks, &failed, &avg, &longest); err != nil {
			return History{}, fmt.Errorf("monitors: read the history of monitor %s: %w", k.id, err)
		}
		p := &out.Points[at-first]
		p.Checks, p.Failed = checks, failed
		if avg.Valid {
			a, m := int(math.Round(avg.Float64)), int(longest.Int64)
			p.AvgMs, p.MaxMs = &a, &m
		}
	}
	return out, rows.Err()
}

type monitorEvents struct{}

func (monitorEvents) Read(ctx context.Context, env core.Env, in EventsInput) (EventList, error) {
	q, r := env.DB.Read(), readerOf(env)
	k, err := r.find(ctx, q, in.ID)
	if err != nil {
		return EventList{}, err
	}
	before := r.now + 1
	if in.Before != nil {
		before = min(before, in.Before.Add(time.Second-1).Unix()) // events are dated to the second
	}
	out := EventList{Events: []Event{}}
	last := r.now // when the next older event ended
	for _, c := range slices.Backward(r.catchUp(&k)) {
		if c.at < before {
			out.Events = append(out.Events, Event{At: time.Unix(c.at, 0).UTC(), State: c.state, Seconds: int(last - c.at),
				Detail: check.Sentence(check.Reason(c.reason), check.Words{})})
		}
		last = c.at
	}
	rows, err := q.QueryContext(ctx, `SELECT c.at, c.state, c.reason, c.status, c.fault, coalesce((SELECT min(n.at) FROM monitors_changes n
		WHERE n.monitor = c.monitor AND n.at > c.at AND n.at <= ?), ?) FROM monitors_changes c
		WHERE c.monitor = ? AND c.at < ? ORDER BY c.at DESC LIMIT ?`, r.now, last, k.n, before, eventPage+1)
	if err != nil {
		return EventList{}, fmt.Errorf("monitors: read the events of monitor %s: %w", k.id, err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var at, end int64
		var e Event
		var reason int
		var words check.Words // without the host that checks, which may have been another one then
		if err := rows.Scan(&at, &e.State, &reason, &words.Status, &words.Fault, &end); err != nil {
			return EventList{}, fmt.Errorf("monitors: read the events of monitor %s: %w", k.id, err)
		}
		words.TimeoutSeconds = words.Status // the reason tells which of the two it is
		if len(out.Events) == eventPage {
			out.Next = &out.Events[eventPage-1].At
			break
		}
		e.At, e.Seconds, e.Detail = time.Unix(at, 0).UTC(), int(end-at), check.Sentence(check.Reason(reason), words)
		out.Events = append(out.Events, e)
	}
	return out, rows.Err()
}

type alertList struct{}

func (alertList) Read(ctx context.Context, env core.Env, _ NoInput) (AlertList, error) {
	q, r := env.DB.Read(), readerOf(env)
	checked, err := r.checkedFrom(ctx, q)
	if err != nil {
		return AlertList{}, err
	}
	rows, err := q.QueryContext(ctx, `SELECT a.kind, a.state, a.severity, a.level, a.detail, a.since, coalesce(m.id, ''),
		coalesce(m.name, ''), coalesce(h.id, ''), coalesce(h.name, ''), coalesce(s.cert_until, 0)
		FROM monitors_alerts a LEFT JOIN monitors_monitors m ON m.n = a.monitor LEFT JOIN monitors_state s ON s.monitor = a.monitor
		LEFT JOIN core_hosts h ON h.id = coalesce(m.host_id, a.place_id)
		WHERE a.state = ? OR a.since >= ? ORDER BY a.state = ? DESC, a.since DESC, a.kind, a.ref`,
		alertFiring, r.now-recentResolved, alertFiring)
	if err != nil {
		return AlertList{}, fmt.Errorf("monitors: read the alerts: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := AlertList{Alerts: []Alert{}}
	for rows.Next() {
		var a Alert
		var level, name string
		var since, certUntil int64
		if err := rows.Scan(&a.Kind, &a.State, &a.Severity, &level, &a.Detail, &since, &a.MonitorID, &name, &a.HostID, &a.HostName,
			&certUntil); err != nil {
			return AlertList{}, fmt.Errorf("monitors: read the alerts: %w", err)
		}
		if !r.Sees(a.HostID) {
			continue
		}
		a.Monitors = 1
		if a.MonitorID == "" {
			name, a.Monitors = a.HostName, checked[a.HostID]
		}
		a.Since, a.Title = r.at(since), title(a.Kind, level, name, a.State == alertFiring, certUntil-r.now)
		a.Detail = sentence(a.Detail, a.HostName)
		out.Alerts = append(out.Alerts, a)
	}
	return out, rows.Err()
}

// checkedFrom counts, for each host that checks and "" for none, the monitors that r may see.
func (r reader) checkedFrom(ctx context.Context, q querier) (map[string]int, error) {
	rows, err := q.QueryContext(ctx, `SELECT coalesce(host_id, ''), coalesce(place_id, ''), count(*) FROM monitors_monitors GROUP BY 1, 2`)
	if err != nil {
		return nil, fmt.Errorf("monitors: count the monitors: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]int{}
	for rows.Next() {
		var host, place string
		var n int
		if err := rows.Scan(&host, &place, &n); err != nil {
			return nil, fmt.Errorf("monitors: count the monitors: %w", err)
		}
		if r.Sees(host) {
			out[place] += n
		}
	}
	return out, rows.Err()
}
