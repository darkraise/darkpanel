package platform

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
)

const (
	systemdDest      = "org.freedesktop.systemd1"
	systemdPath      = dbus.ObjectPath("/org/freedesktop/systemd1")
	managerInterface = "org.freedesktop.systemd1.Manager"
	unitInterface    = "org.freedesktop.systemd1.Unit"
	serviceInterface = "org.freedesktop.systemd1.Service"
	jobInterface     = "org.freedesktop.systemd1.Job"
	timerInterface   = "org.freedesktop.systemd1.Timer"
	unknownObject    = "org.freedesktop.DBus.Error.UnknownObject"
)

// Systemd is core.Units, the contract the lifecycle engine starts task units
// through; DBusSystemd implements it.
type Systemd = core.Units

// TransientService is core.TransientService.
type TransientService = core.TransientService

// TransientTimer is core.TransientTimer.
type TransientTimer = core.TransientTimer

// UnitState is core.UnitState.
type UnitState = core.UnitState

// UnitStatus is core.UnitStatus.
type UnitStatus = core.UnitStatus

// busCaller calls one method of a systemd object, so tests can stand in for
// the system bus.
type busCaller interface {
	call(ctx context.Context, path dbus.ObjectPath, method string, args ...any) ([]any, error)
}

type connCaller struct{ conn *dbus.Conn }

func (c connCaller) call(ctx context.Context, path dbus.ObjectPath, method string, args ...any) ([]any, error) {
	call := c.conn.Object(systemdDest, path).CallWithContext(ctx, method, 0, args...)
	return call.Body, call.Err
}

// property, auxUnit and execCommand encode as the D-Bus structures
// StartTransientUnit takes: a(sv), a(sa(sv)) and ExecStart's a(sasb).
type property struct {
	Name  string
	Value dbus.Variant
}

type auxUnit struct {
	Name  string
	Props []property
}

type execCommand struct {
	Path          string
	Args          []string
	IgnoreFailure bool
}

// DBusSystemd is the Systemd of a host, over the system bus.
type DBusSystemd struct {
	bus  busCaller
	conn *dbus.Conn
	// proc is where StartScope reads a moved process's cgroup; "" skips
	// that wait, for a bus that moves nothing.
	proc string
}

var _ Systemd = (*DBusSystemd)(nil)

// NewSystemd connects to the system bus and checks that systemd answers on
// it. Call Close when done.
func NewSystemd(ctx context.Context) (*DBusSystemd, error) {
	conn, err := dbus.ConnectSystemBus()
	if err != nil {
		return nil, fmt.Errorf("platform: connect to the system bus: %w", err)
	}
	s := &DBusSystemd{bus: connCaller{conn}, conn: conn, proc: "/proc"}
	if _, err := s.bus.call(ctx, systemdPath, "org.freedesktop.DBus.Peer.Ping"); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("platform: systemd does not answer on the system bus: %w", err)
	}
	return s, nil
}

func newSystemd(bus busCaller) *DBusSystemd { return &DBusSystemd{bus: bus} }

// Close closes the bus connection.
func (s *DBusSystemd) Close() error { return s.conn.Close() }

func (s *DBusSystemd) manager(ctx context.Context, what, method string, args ...any) ([]any, error) {
	body, err := s.bus.call(ctx, systemdPath, managerInterface+"."+method, args...)
	if err != nil {
		return nil, fmt.Errorf("platform: %s: %w", what, err)
	}
	return body, nil
}

// StartTransientService starts name, which must end in .service. The
// "fail" mode refuses the job when name is already loaded, so a stale unit
// of the same name is never reused.
func (s *DBusSystemd) StartTransientService(ctx context.Context, name string, svc TransientService) error {
	what := "start " + name
	props, err := serviceProps(svc)
	if err == nil && !strings.HasSuffix(name, ".service") {
		err = errors.New("the unit name must end in .service")
	}
	if err != nil {
		return fmt.Errorf("platform: %s: %w", what, err)
	}
	_, err = s.manager(ctx, what, "StartTransientUnit", name, "fail", props, []auxUnit{})
	return err
}

// StartTransientTimer starts name, which must end in .timer, together with
// the service it starts.
func (s *DBusSystemd) StartTransientTimer(ctx context.Context, name string, t TransientTimer) error {
	what := "start " + name
	base, ok := strings.CutSuffix(name, ".timer")
	svcProps, err := serviceProps(t.Service)
	switch {
	case err != nil:
	case !ok:
		err = errors.New("the unit name must end in .timer")
	case t.OnActive <= 0:
		err = errors.New("the timer needs a positive delay")
	case t.Accuracy < 0:
		err = errors.New("the timer's accuracy is negative")
	}
	if err != nil {
		return fmt.Errorf("platform: %s: %w", what, err)
	}
	props := []property{
		{"Description", dbus.MakeVariant(t.Description)},
		// systemd takes both in microseconds.
		{"OnActiveSec", dbus.MakeVariant(uint64(t.OnActive.Microseconds()))},  //nolint:gosec // G115: positive, checked above
		{"AccuracyUSec", dbus.MakeVariant(uint64(t.Accuracy.Microseconds()))}, //nolint:gosec // G115: non-negative, checked above
	}
	aux := []auxUnit{{Name: base + ".service", Props: svcProps}}
	_, err = s.manager(ctx, what, "StartTransientUnit", name, "fail", props, aux)
	return err
}

func serviceProps(svc TransientService) ([]property, error) {
	switch {
	case len(svc.ExecStart) == 0 || !filepath.IsAbs(svc.ExecStart[0]):
		return nil, errors.New("ExecStart must start with an absolute program path")
	case svc.RuntimeMax < 0:
		return nil, errors.New("the service's maximum runtime is negative")
	case strings.Contains(svc.RuntimeDirectory, "/") || svc.RuntimeDirectory == "." || svc.RuntimeDirectory == "..":
		return nil, errors.New("the service's runtime directory must be one plain name")
	}
	props := []property{
		{"Description", dbus.MakeVariant(svc.Description)},
		{"ExecStart", dbus.MakeVariant([]execCommand{{Path: svc.ExecStart[0], Args: slices.Clone(svc.ExecStart)}})},
		// By default systemd stops the whole unit when the kernel kills one
		// of its programs for memory, before the service can undo its work.
		{"OOMPolicy", dbus.MakeVariant("continue")},
	}
	if len(svc.OnFailure) > 0 {
		props = append(props, property{"OnFailure", dbus.MakeVariant(slices.Clone(svc.OnFailure))})
	}
	if svc.RuntimeMax > 0 {
		// Rounded up, so a bound below a microsecond stays a bound instead of 0.
		usec := svc.RuntimeMax.Microseconds()
		if svc.RuntimeMax%time.Microsecond != 0 {
			usec++
		}
		props = append(props, property{"RuntimeMaxUSec", dbus.MakeVariant(uint64(usec))}) //nolint:gosec // G115: positive, checked above
	}
	if svc.CollectMode != "" {
		props = append(props, property{"CollectMode", dbus.MakeVariant(svc.CollectMode)})
	}
	if svc.RuntimeDirectory != "" {
		props = append(props,
			property{"RuntimeDirectory", dbus.MakeVariant([]string{svc.RuntimeDirectory})},
			property{"RuntimeDirectoryMode", dbus.MakeVariant(uint32(0o700))})
	}
	return props, nil
}

// Start queues a start job for unit.
func (s *DBusSystemd) Start(ctx context.Context, unit string) error {
	_, err := s.manager(ctx, "start "+unit, "StartUnit", unit, "replace")
	return err
}

// Stop queues a stop job for unit.
func (s *DBusSystemd) Stop(ctx context.Context, unit string) error {
	_, err := s.manager(ctx, "stop "+unit, "StopUnit", unit, "replace")
	return err
}

// Restart queues a restart job for unit.
func (s *DBusSystemd) Restart(ctx context.Context, unit string) error {
	_, err := s.manager(ctx, "restart "+unit, "RestartUnit", unit, "replace")
	return err
}

// Kill sends sig to every process of unit.
func (s *DBusSystemd) Kill(ctx context.Context, unit string, sig syscall.Signal) error {
	_, err := s.manager(ctx, "kill "+unit, "KillUnit", unit, "all", int32(sig)) //nolint:gosec // G115: signal numbers are below 65
	return err
}

// ResetFailed clears unit's failed state and start-limit counter, which a
// crash-looping unit needs before it starts again.
func (s *DBusSystemd) ResetFailed(ctx context.Context, unit string) error {
	_, err := s.manager(ctx, "reset-failed "+unit, "ResetFailedUnit", unit)
	return err
}

// Enable enables unit files in /etc, as systemctl enable does.
func (s *DBusSystemd) Enable(ctx context.Context, unitFiles ...string) error {
	_, err := s.manager(ctx, "enable "+strings.Join(unitFiles, " "), "EnableUnitFiles", slices.Clone(unitFiles), false, false)
	return err
}

// Disable disables unit files in /etc, as systemctl disable does.
func (s *DBusSystemd) Disable(ctx context.Context, unitFiles ...string) error {
	_, err := s.manager(ctx, "disable "+strings.Join(unitFiles, " "), "DisableUnitFiles", slices.Clone(unitFiles), false)
	return err
}

// Reload reloads every unit file, as systemctl daemon-reload does.
func (s *DBusSystemd) Reload(ctx context.Context) error {
	_, err := s.manager(ctx, "daemon-reload", "Reload")
	return err
}

// SystemdReason is systemd's own text when err is its refusal of a call, such
// as "Unit x.service is masked.", and "" for any other error.
func SystemdReason(err error) string {
	var dbusErr dbus.Error
	if !errors.As(err, &dbusErr) {
		return ""
	}
	return busReason(dbusErr)
}

// refusedUnit is the unit a refusal of systemd names.
var refusedUnit = lazyregexp.New(`[A-Za-z0-9:_.\\@-]{1,240}\.(?:service|socket|timer|mount|path|target|swap|slice|scope|device|automount)\b`)

// SystemdCause is why systemd refused a call on unit, in words of Darkpanel's,
// when err is a refusal whose reason its name tells, and "" for any other
// error. Of systemd's own text it takes the name of a unit alone, which can be
// another than unit: one that unit needs.
func SystemdCause(err error, unit string) string {
	var dbusErr dbus.Error
	if !errors.As(err, &dbusErr) {
		return ""
	}
	if named := refusedUnit.FindString(busReason(dbusErr)); named != "" && named != dbusErr.Name {
		unit = named
	}
	switch strings.TrimPrefix(dbusErr.Name, systemdDest+".") {
	case "UnitMasked":
		return "unit " + unit + " is masked; run systemctl unmask " + unit + " on the host first"
	case "NoSuchUnit":
		return "there is no unit " + unit
	case "OnlyByDependency":
		return "only other units start or stop unit " + unit + ", by its own settings"
	case "JobTypeNotApplicable":
		return "unit " + unit + " does not support it"
	case "BadUnitSetting":
		return "the unit file of " + unit + " has a wrong setting; its logs name the line"
	case "TransactionIsDestructive":
		return "another start or stop is under way that it would cancel"
	}
	return ""
}

// maxBusReason is the most characters of a refusal's text busReason keeps.
const maxBusReason = 300

// busReason is the text of an error answer on the bus, or its name when it
// has none.
func busReason(e dbus.Error) string {
	reason := e.Name
	if len(e.Body) > 0 {
		if s, ok := e.Body[0].(string); ok && s != "" {
			reason = s
		}
	}
	if r := []rune(reason); len(r) > maxBusReason {
		reason = string(r[:maxBusReason]) + "..."
	}
	return reason
}

// unitJob is a unit's Job property, D-Bus (uo); id 0 means no job is queued.
type unitJob struct {
	ID   uint32
	Path dbus.ObjectPath
}

// State reports unit's load, active and sub state, its main process and its
// queued job. LoadUnit, unlike GetUnit, answers for a unit that is not
// loaded, so a missing unit reports LoadState "not-found" instead of an
// error.
func (s *DBusSystemd) State(ctx context.Context, unit string) (UnitState, error) {
	what := "state of " + unit
	body, err := s.manager(ctx, what, "LoadUnit", unit)
	if err != nil {
		return UnitState{}, err
	}
	var path dbus.ObjectPath
	if err := dbus.Store(body, &path); err != nil {
		return UnitState{}, fmt.Errorf("platform: %s: %w", what, err)
	}
	var st UnitState
	// The job comes first: a state read before a job that then ended would look
	// like the state the job left.
	var job unitJob
	if err := s.property(ctx, path, unitInterface, "Job", &job); err != nil {
		return UnitState{}, fmt.Errorf("platform: %s: read Job: %w", what, err)
	}
	if job.ID != 0 {
		err := s.property(ctx, job.Path, jobInterface, "JobType", &st.PendingJob)
		var dbusErr dbus.Error
		// An unknown job finished between the two reads, so none is queued now.
		if err != nil && (!errors.As(err, &dbusErr) || dbusErr.Name != unknownObject) {
			return UnitState{}, fmt.Errorf("platform: %s: read the type of job %d: %w", what, job.ID, err)
		}
	}
	for _, p := range []struct {
		name string
		dst  any
	}{{"LoadState", &st.LoadState}, {"ActiveState", &st.ActiveState}, {"SubState", &st.SubState}} {
		if err := s.property(ctx, path, unitInterface, p.name, p.dst); err != nil {
			return UnitState{}, fmt.Errorf("platform: %s: read %s: %w", what, p.name, err)
		}
	}
	if st.MainPID, err = s.mainPID(ctx, path, unit, st.LoadState); err != nil {
		return UnitState{}, fmt.Errorf("platform: %s: read MainPID: %w", what, err)
	}
	return st, nil
}

// listedUnit is one entry of ListUnitsByPatterns' answer, D-Bus
// (ssssssouso).
type listedUnit struct {
	Name, Description, LoadState, ActiveState, SubState, Following string
	Path                                                           dbus.ObjectPath
	JobID                                                          uint32
	JobType                                                        string
	JobPath                                                        dbus.ObjectPath
}

// List returns the loaded units whose names match pattern, with their
// states as State reports them.
func (s *DBusSystemd) List(ctx context.Context, pattern string) ([]UnitStatus, error) {
	what := "list units " + pattern
	body, err := s.manager(ctx, what, "ListUnitsByPatterns", []string{}, []string{pattern})
	if err != nil {
		return nil, err
	}
	var units []listedUnit
	if err := dbus.Store(body, &units); err != nil {
		return nil, fmt.Errorf("platform: %s: %w", what, err)
	}
	out := make([]UnitStatus, 0, len(units))
	for _, u := range units {
		st := UnitStatus{Name: u.Name, UnitState: UnitState{
			LoadState: u.LoadState, ActiveState: u.ActiveState, SubState: u.SubState, PendingJob: u.JobType,
		}}
		if st.MainPID, err = s.mainPID(ctx, u.Path, u.Name, u.LoadState); err != nil {
			return nil, fmt.Errorf("platform: %s: read MainPID of %s: %w", what, u.Name, err)
		}
		out = append(out, st)
	}
	return out, nil
}

// mainPID reads the MainPID of a service unit systemd knows; any other unit
// has none.
func (s *DBusSystemd) mainPID(ctx context.Context, path dbus.ObjectPath, unit, loadState string) (uint32, error) {
	if !strings.HasSuffix(unit, ".service") || loadState == "not-found" {
		return 0, nil
	}
	var pid uint32
	err := s.property(ctx, path, serviceInterface, "MainPID", &pid)
	return pid, err
}

// property reads one D-Bus property of the object at path into dst.
func (s *DBusSystemd) property(ctx context.Context, path dbus.ObjectPath, iface, name string, dst any) error {
	body, err := s.bus.call(ctx, path, "org.freedesktop.DBus.Properties.Get", iface, name)
	if err != nil {
		return err
	}
	var v dbus.Variant
	if err := dbus.Store(body, &v); err != nil {
		return err
	}
	return v.Store(dst)
}

// ReloadUnit queues a reload job for unit, as systemctl reload does.
func (s *DBusSystemd) ReloadUnit(ctx context.Context, unit string) error {
	_, err := s.manager(ctx, "reload "+unit, "ReloadUnit", unit, "replace")
	return err
}

// listedTypes are the unit types ListAll returns.
var listedTypes = []string{"*.service", "*.socket", "*.timer", "*.mount", "*.path", "*.target"}

// listedFile is one entry of ListUnitFilesByPatterns' answer, D-Bus (ss).
type listedFile struct{ Path, State string }

// ListAll returns the loaded units and the unit files of listedTypes, unit
// file templates left out, sorted by name.
func (s *DBusSystemd) ListAll(ctx context.Context) ([]core.UnitInfo, error) {
	what := "list units"
	body, err := s.manager(ctx, what, "ListUnitsByPatterns", []string{}, slices.Clone(listedTypes))
	if err != nil {
		return nil, err
	}
	var units []listedUnit
	if err := dbus.Store(body, &units); err != nil {
		return nil, fmt.Errorf("platform: %s: %w", what, err)
	}
	if body, err = s.manager(ctx, "list unit files", "ListUnitFilesByPatterns", []string{}, slices.Clone(listedTypes)); err != nil {
		return nil, err
	}
	var files []listedFile
	if err := dbus.Store(body, &files); err != nil {
		return nil, fmt.Errorf("platform: list unit files: %w", err)
	}
	fileState := make(map[string]string, len(files))
	for _, f := range files {
		fileState[filepath.Base(f.Path)] = f.State
	}
	out := make([]core.UnitInfo, 0, len(units)+len(files))
	seen := make(map[string]bool, len(units))
	for _, u := range units {
		info := core.UnitInfo{ID: u.Name, Description: u.Description, LoadState: u.LoadState,
			ActiveState: u.ActiveState, SubState: u.SubState, UnitFileState: fileState[u.Name]}
		if info.MainPID, err = s.mainPID(ctx, u.Path, u.Name, u.LoadState); err != nil {
			return nil, fmt.Errorf("platform: %s: read MainPID of %s: %w", what, u.Name, err)
		}
		seen[u.Name] = true
		out = append(out, info)
	}
	for name, state := range fileState {
		if seen[name] || strings.Contains(name, "@.") {
			continue
		}
		out = append(out, core.UnitInfo{ID: name, LoadState: "not-loaded", ActiveState: "inactive", SubState: "dead", UnitFileState: state})
	}
	slices.SortFunc(out, func(a, b core.UnitInfo) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

// typeInterfaces are the D-Bus interfaces of the unit types whose processes
// systemd accounts.
var typeInterfaces = map[string]string{
	"service": serviceInterface,
	"socket":  "org.freedesktop.systemd1.Socket",
	"mount":   "org.freedesktop.systemd1.Mount",
	"swap":    "org.freedesktop.systemd1.Swap",
}

var _ core.TimerReader = (*DBusSystemd)(nil)

// usecTime is a systemd timestamp in microseconds since 1970, zero for none.
func usecTime(usec uint64) time.Time {
	if usec == 0 || usec == ^uint64(0) {
		return time.Time{}
	}
	return time.UnixMicro(int64(usec)).UTC() //nolint:gosec // G115: microseconds since 1970 fit in int64
}

// Timers returns every loaded timer with the unit it starts, its next
// elapse on the realtime clock and its last trigger.
func (s *DBusSystemd) Timers(ctx context.Context) ([]core.TimerInfo, error) {
	const what = "list timers"
	body, err := s.manager(ctx, what, "ListUnitsByPatterns", []string{}, []string{"*.timer"})
	if err != nil {
		return nil, err
	}
	var units []listedUnit
	if err := dbus.Store(body, &units); err != nil {
		return nil, fmt.Errorf("platform: %s: %w", what, err)
	}
	out := make([]core.TimerInfo, 0, len(units))
	for _, u := range units {
		tp, err := s.allProperties(ctx, u.Path, timerInterface)
		if err != nil {
			return nil, fmt.Errorf("platform: %s: %s: %w", what, u.Name, err)
		}
		info := core.TimerInfo{Name: u.Name, ActiveState: u.ActiveState}
		var next, last uint64
		for name, dst := range map[string]any{"Unit": &info.Unit, "NextElapseUSecRealtime": &next, "LastTriggerUSec": &last} {
			if err := storeProperty(tp, name, dst); err != nil {
				return nil, fmt.Errorf("platform: %s: %s: read %s: %w", what, u.Name, name, err)
			}
		}
		if err := s.property(ctx, u.Path, unitInterface, "FragmentPath", &info.FragmentPath); err != nil {
			return nil, fmt.Errorf("platform: %s: %s: read FragmentPath: %w", what, u.Name, err)
		}
		info.Next, info.Last = usecTime(next), usecTime(last)
		out = append(out, info)
	}
	return out, nil
}

// LastRun loads the service unit and reads its last run: when its main
// process started, systemd's result and the exit status.
func (s *DBusSystemd) LastRun(ctx context.Context, unit string) (core.ServiceRun, error) {
	what := "read the last run of " + unit
	if !strings.HasSuffix(unit, ".service") {
		return core.ServiceRun{}, fmt.Errorf("platform: %s: not a service", what)
	}
	body, err := s.manager(ctx, what, "LoadUnit", unit)
	if err != nil {
		return core.ServiceRun{}, err
	}
	var path dbus.ObjectPath
	if err := dbus.Store(body, &path); err != nil {
		return core.ServiceRun{}, fmt.Errorf("platform: %s: %w", what, err)
	}
	var run core.ServiceRun
	if err := s.property(ctx, path, unitInterface, "ActiveState", &run.ActiveState); err != nil {
		return core.ServiceRun{}, fmt.Errorf("platform: %s: %w", what, err)
	}
	props, err := s.allProperties(ctx, path, serviceInterface)
	if err != nil {
		return core.ServiceRun{}, fmt.Errorf("platform: %s: %w", what, err)
	}
	var started uint64
	for name, dst := range map[string]any{"Result": &run.Result, "ExecMainStatus": &run.ExitStatus, "ExecMainStartTimestamp": &started} {
		if err := storeProperty(props, name, dst); err != nil {
			return core.ServiceRun{}, fmt.Errorf("platform: %s: read %s: %w", what, name, err)
		}
	}
	run.Started = usecTime(started)
	return run, nil
}

// maxUnitFileText is the most of a unit file Inspect returns.
const maxUnitFileText = 64 << 10

// Inspect loads unit and reads its properties: names and dependencies are
// those systemd resolved, so an alias reports the unit it names.
func (s *DBusSystemd) Inspect(ctx context.Context, unit string) (core.UnitInfo, error) {
	what := "inspect " + unit
	body, err := s.manager(ctx, what, "LoadUnit", unit)
	if err != nil {
		return core.UnitInfo{}, err
	}
	var path dbus.ObjectPath
	if err := dbus.Store(body, &path); err != nil {
		return core.UnitInfo{}, fmt.Errorf("platform: %s: %w", what, err)
	}
	props, err := s.allProperties(ctx, path, unitInterface)
	if err != nil {
		return core.UnitInfo{}, fmt.Errorf("platform: %s: %w", what, err)
	}
	var info core.UnitInfo
	var startedUsec uint64
	for name, dst := range map[string]any{
		"Id": &info.ID, "Description": &info.Description, "LoadState": &info.LoadState, "ActiveState": &info.ActiveState,
		"SubState": &info.SubState, "UnitFileState": &info.UnitFileState, "Names": &info.Names,
		"Requires": &info.Requires, "Wants": &info.Wants, "Triggers": &info.Triggers, "TriggeredBy": &info.TriggeredBy,
		"BindsTo": &info.BindsTo, "RequiredBy": &info.RequiredBy, "BoundBy": &info.BoundBy, "ConsistsOf": &info.ConsistsOf,
		"RefuseManualStart": &info.RefuseManualStart, "AllowIsolate": &info.AllowIsolate,
		"SuccessAction": &info.SuccessAction, "FailureAction": &info.FailureAction,
		"JobTimeoutAction": &info.JobTimeoutAction, "StartLimitAction": &info.StartLimitAction,
		"FragmentPath": &info.FragmentPath, "DropInPaths": &info.DropInPaths, "ActiveEnterTimestamp": &startedUsec,
		"InactiveExitTimestamp": &info.LeftInactive,
	} {
		if err := storeProperty(props, name, dst); err != nil {
			return core.UnitInfo{}, fmt.Errorf("platform: %s: read %s: %w", what, name, err)
		}
	}
	if info.ID == "" {
		info.ID = unit
	}
	if info.LoadState == "not-found" {
		return info, nil
	}
	if startedUsec > 0 {
		info.StartedAt = time.UnixMicro(int64(startedUsec)).UTC() //nolint:gosec // G115: microseconds since 1970 fit in int64
	}
	if iface := typeInterfaces[info.ID[strings.LastIndexByte(info.ID, '.')+1:]]; iface != "" {
		tp, err := s.allProperties(ctx, path, iface)
		if err != nil {
			return core.UnitInfo{}, fmt.Errorf("platform: %s: %w", what, err)
		}
		var memory, tasks uint64
		for name, dst := range map[string]any{
			"MainPID": &info.MainPID, "NRestarts": &info.Restarts, "Result": &info.Result, "ReloadResult": &info.ReloadResult, "MemoryCurrent": &memory, "TasksCurrent": &tasks,
		} {
			if err := storeProperty(tp, name, dst); err != nil {
				return core.UnitInfo{}, fmt.Errorf("platform: %s: read %s: %w", what, name, err)
			}
		}
		// systemd reports an unaccounted value as the maximum uint64.
		if _, ok := tp["MemoryCurrent"]; ok && memory != ^uint64(0) {
			info.MemoryCurrent = &memory
		}
		if _, ok := tp["TasksCurrent"]; ok && tasks != ^uint64(0) {
			info.TasksCurrent = &tasks
		}
	}
	if info.FragmentPath != "" {
		info.FileText, info.FileTruncated = readUnitFile(info.FragmentPath)
	}
	return info, nil
}

// Hold keeps unit loaded for as long as the connection lives or until Release.
func (s *DBusSystemd) Hold(ctx context.Context, unit string) error {
	_, err := s.manager(ctx, "hold "+unit, "RefUnit", unit)
	return err
}

// Release ends one Hold of unit.
func (s *DBusSystemd) Release(ctx context.Context, unit string) error {
	_, err := s.manager(ctx, "release "+unit, "UnrefUnit", unit)
	return err
}

// allProperties reads every property of iface of the object at path.
func (s *DBusSystemd) allProperties(ctx context.Context, path dbus.ObjectPath, iface string) (map[string]dbus.Variant, error) {
	body, err := s.bus.call(ctx, path, "org.freedesktop.DBus.Properties.GetAll", iface)
	if err != nil {
		return nil, fmt.Errorf("read the properties of %s: %w", iface, err)
	}
	var props map[string]dbus.Variant
	if err := dbus.Store(body, &props); err != nil {
		return nil, fmt.Errorf("read the properties of %s: %w", iface, err)
	}
	return props, nil
}

// storeProperty stores props[name] in dst; a missing property leaves dst.
func storeProperty(props map[string]dbus.Variant, name string, dst any) error {
	v, ok := props[name]
	if !ok {
		return nil
	}
	return v.Store(dst)
}

// readUnitFile reads the first 64 KiB of the file systemd loaded a unit
// from, and whether it cut it there. It reads only a regular file every user
// may read, as systemctl cat run by any user would: a unit file kept from
// other users may carry credentials in Environment=, and the read scope is
// enough to see the text. A masked unit (a link to /dev/null), a deleted
// file or one that fails to read leaves the text empty.
func readUnitFile(path string) (string, bool) {
	f, err := os.Open(path) //nolint:gosec // G304: the FragmentPath systemd reports, read only
	if err != nil {
		return "", false
	}
	defer func() { _ = f.Close() }()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0o004 == 0 {
		return "", false
	}
	b, err := io.ReadAll(io.LimitReader(f, maxUnitFileText+1))
	if err != nil {
		return "", false
	}
	if len(b) > maxUnitFileText {
		return string(b[:maxUnitFileText]), true
	}
	return string(b), false
}

var _ core.UnitAdmin = (*DBusSystemd)(nil)
