package jobs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
)

// The names of a job's files.
func serviceName(slug string) string { return unitPrefix + slug + ".service" }
func timerName(slug string) string   { return unitPrefix + slug + ".timer" }
func scriptName(slug string) string  { return slug + ".sh" }

// job is what a job's files say: its input, read back.
type job struct {
	Slug, Description, Schedule, User, Command string
	TimeoutSeconds, RandomDelaySeconds         int
	CatchUp                                    bool
}

// jobFiles is the state of one job on the host: the bytes of its three
// files, the run-as user that names the script's group, and whether its
// timer runs.
type jobFiles struct {
	Service string
	Timer   string
	Script  string
	User    string
	Enabled bool
}

// jobState is the state document of a job's effect. A viewer can read
// effects and a script can hold secrets, so the script is named by its
// SHA-256; the script an undo restores is the effect's sealed secret.
type jobState struct {
	Service      string `json:"service"`
	Timer        string `json:"timer"`
	ScriptSHA256 string `json:"scriptSha256"`
	User         string `json:"user"`
	Enabled      bool   `json:"enabled"`
}

func jobDoc(f *jobFiles) core.StateDoc {
	if f == nil {
		return core.StateDoc{State: json.RawMessage("null")}
	}
	b, _ := json.Marshal(jobState{Service: f.Service, Timer: f.Timer, ScriptSHA256: digest(f.Script), User: f.User, Enabled: f.Enabled})
	return core.StateDoc{State: b}
}

// docFiles is the job a state document names, its script given.
func docFiles(d core.StateDoc, script func() ([]byte, error)) (*jobFiles, error) {
	var st *jobState
	if err := json.Unmarshal(d.State, &st); err != nil {
		return nil, err
	}
	if st == nil {
		return nil, nil
	}
	f := &jobFiles{Service: st.Service, Timer: st.Timer, User: st.User, Enabled: st.Enabled}
	if st.ScriptSHA256 == digest("") {
		return f, nil
	}
	b, err := script()
	if err != nil {
		return nil, err
	}
	if digest(string(b)) != st.ScriptSHA256 {
		return nil, errors.New("the sealed script does not match the state's digest")
	}
	f.Script = string(b)
	return f, nil
}

// escapeUnit keeps a value literal in a unit file: % starts a specifier.
func escapeUnit(s string) string { return strings.ReplaceAll(s, "%", "%%") }

// render writes the files of j, enabled or not.
func render(j job, enabled bool) *jobFiles {
	desc := "Darkpanel job " + j.Slug
	if j.Description != "" {
		desc += ": " + j.Description
	}
	var svc strings.Builder
	svc.WriteString("# Written by Darkpanel; change the job in Darkpanel.\n[Unit]\n")
	svc.WriteString("Description=" + escapeUnit(desc) + "\n\n[Service]\nType=oneshot\n")
	svc.WriteString("User=" + j.User + "\n")
	svc.WriteString("TimeoutStartSec=" + strconv.Itoa(j.TimeoutSeconds) + "\n")
	// The script is root-only on disk; systemd hands the job a copy it can
	// read, so another member of the user's group cannot read the command.
	svc.WriteString("LoadCredential=script:" + filepath.Join(scriptDir, scriptName(j.Slug)) + "\n")
	svc.WriteString("ExecStart=/bin/sh ${CREDENTIALS_DIRECTORY}/script\n")
	var tmr strings.Builder
	tmr.WriteString("# Written by Darkpanel; change the job in Darkpanel.\n[Unit]\n")
	tmr.WriteString("Description=" + escapeUnit("Schedule of Darkpanel job "+j.Slug) + "\n\n[Timer]\n")
	tmr.WriteString("OnCalendar=" + escapeUnit(j.Schedule) + "\n")
	tmr.WriteString("Persistent=" + strconv.FormatBool(j.CatchUp) + "\n")
	tmr.WriteString("RandomizedDelaySec=" + strconv.Itoa(j.RandomDelaySeconds) + "\n\n[Install]\nWantedBy=timers.target\n")
	script := j.Command
	if !strings.HasSuffix(script, "\n") {
		script += "\n"
	}
	return &jobFiles{Service: svc.String(), Timer: tmr.String(), Script: script, User: j.User, Enabled: enabled}
}

// unitValues are the Key=value lines of a unit file Darkpanel wrote.
func unitValues(text string) map[string]string {
	out := map[string]string{}
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		if k, v, ok := strings.Cut(line, "="); ok && !strings.HasPrefix(line, "#") {
			out[k] = strings.ReplaceAll(v, "%%", "%")
		}
	}
	return out
}

// parse reads a job back from its files.
func parse(slug string, f *jobFiles) job {
	svc, tmr := unitValues(f.Service), unitValues(f.Timer)
	j := job{Slug: slug, Schedule: tmr["OnCalendar"], User: svc["User"], Command: strings.TrimSuffix(f.Script, "\n")}
	j.Description = strings.TrimPrefix(strings.TrimPrefix(svc["Description"], "Darkpanel job "+slug), ": ")
	j.TimeoutSeconds, _ = strconv.Atoi(svc["TimeoutStartSec"])
	j.RandomDelaySeconds, _ = strconv.Atoi(tmr["RandomizedDelaySec"])
	j.CatchUp = tmr["Persistent"] == "true"
	return j
}

// readJob reads the job slug's files, nil when none of them exists. A file
// the ownership store does not record as the module's is refused: Darkpanel
// never takes over a job it did not write.
func (m module) readJob(ctx context.Context, env core.Env, slug string) (*jobFiles, error) {
	paths := []string{filepath.Join(m.unitDir, serviceName(slug)), filepath.Join(m.unitDir, timerName(slug)), filepath.Join(m.scriptDir, scriptName(slug))}
	var texts [3]string
	found := 0
	for i, p := range paths {
		data, err := m.d.readFile(p)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			continue
		case err != nil:
			return nil, fmt.Errorf("jobs: read %s: %w", p, err)
		}
		ours, err := env.Files.Owns(ctx, ID, p)
		if err != nil {
			return nil, err
		}
		if !ours {
			return nil, invalid("/slug", p+" exists and Darkpanel did not write it; pick another name")
		}
		texts[i] = string(data)
		found++
	}
	if found == 0 {
		return nil, nil
	}
	f := &jobFiles{Service: texts[0], Timer: texts[1], Script: texts[2]}
	f.User = unitValues(f.Service)["User"]
	st, err := env.Units.State(ctx, timerName(slug))
	if err != nil {
		return nil, err
	}
	// A timer that jobs being off paused counts as enabled: the on hook
	// starts it.
	paused, err := remembered(ctx, env, timerName(slug))
	if err != nil {
		return nil, err
	}
	f.Enabled = st.ActiveState == "active" || paused
	return f, nil
}

// setJob takes the job slug from now to want: nil ends its run and removes its
// timer, unit files and script; otherwise the files are written and the timer is
// started and enabled, or stopped and disabled, as want says. It reports
// paused when jobs is off on this host: the files are written and the
// timer is stopped, disabled and remembered for the on hook to start.
func (m module) setJob(ctx context.Context, env core.Env, slug string, now, want *jobFiles) (paused bool, err error) {
	w, ok := env.Files.(core.UnitSetWriter)
	if !ok {
		return false, fmt.Errorf("jobs: the file writer cannot write unit sets")
	}
	timer := timerName(slug)
	if now != nil && now.Enabled && (want == nil || !want.Enabled) {
		if err := env.Units.Stop(ctx, timer); err != nil {
			return false, err
		}
		if err := m.waitTimer(ctx, env, timer, false); err != nil {
			return false, err
		}
		if err := env.Units.Disable(ctx, timer); err != nil {
			return false, err
		}
		// A job turned off while paused must not start at the next on.
		if err := forget(ctx, env, timer); err != nil {
			return false, err
		}
	}
	if want == nil {
		if err := m.endRun(ctx, env, slug); err != nil {
			return false, err
		}
		for _, name := range []string{timer, serviceName(slug)} {
			if err := w.RemoveUnitInSet(ctx, ID, name); err != nil {
				return false, err
			}
		}
		if err := w.RemoveDirFile(ctx, ID, m.scriptDir, scriptName(slug)); err != nil {
			return false, err
		}
		if err := forget(ctx, env, timer); err != nil {
			return false, err
		}
		// systemd goes on listing a failed unit after its file is gone.
		if st, err := env.Units.State(ctx, serviceName(slug)); err == nil && st.ActiveState == "failed" {
			if err := env.Units.ResetFailed(ctx, serviceName(slug)); err != nil {
				env.Log.Warn("jobs: clear the failed state of a deleted job", "job", slug, "err", err)
			}
		}
		return false, env.Units.Reload(ctx)
	}
	if err := w.WriteDirFile(ctx, ID, m.scriptDir, scriptName(slug), []byte(want.Script), scriptMode, -1); err != nil {
		return false, err
	}
	for name, text := range map[string]string{serviceName(slug): want.Service, timer: want.Timer} {
		if err := w.WriteUnitInSet(ctx, ID, name, []byte(text)); err != nil {
			return false, err
		}
	}
	if err := env.Units.Reload(ctx); err != nil {
		return false, err
	}
	switch {
	case want.Enabled && (now == nil || !now.Enabled):
		return m.startTimer(ctx, env, timer, func() error {
			if err := env.Units.Enable(ctx, timer); err != nil {
				return err
			}
			return env.Units.Start(ctx, timer)
		})
	case want.Enabled && now.Timer != want.Timer:
		// A running timer keeps the schedule it started with.
		return m.startTimer(ctx, env, timer, func() error { return env.Units.Restart(ctx, timer) })
	case want.Enabled:
		// An enabled job that jobs being off paused stays paused.
		return remembered(ctx, env, timer)
	}
	return false, nil
}

// endRun ends a run of the job that is in progress. systemd gives a run 90
// seconds to end by itself, longer than the action has, so one that ignores
// the stop is killed. What even that does not end waits in the kernel, and
// does not keep the job from being deleted.
func (m module) endRun(ctx context.Context, env core.Env, slug string) error {
	running, err := runs(ctx, env, slug)
	if err != nil || !running {
		return err
	}
	service := serviceName(slug)
	if err := env.Units.Stop(ctx, service); err != nil {
		return err
	}
	if running, err = m.waitRun(ctx, env, slug); err != nil || !running {
		return err
	}
	killErr := env.Units.Kill(ctx, service, syscall.SIGKILL)
	if running, err = m.waitRun(ctx, env, slug); err != nil {
		return err
	}
	if running {
		env.Log.Warn("jobs: the run of a deleted job does not end", "job", slug, "err", killErr)
	}
	return nil
}

// waitRun waits a third of m.wait for the job's run to end and reports whether
// it still goes on.
func (m module) waitRun(ctx context.Context, env core.Env, slug string) (bool, error) {
	deadline := time.Now().Add(m.wait / 3)
	for {
		running, err := runs(ctx, env, slug)
		if err != nil || !running || time.Now().After(deadline) {
			return running, err
		}
		select {
		case <-ctx.Done():
			return true, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// startTimer runs start, which starts or restarts timer, and waits until
// the timer is active. When jobs is off on this host, the runtime's guard
// refuses start, or the off hook remembers the timer during the wait; then
// Enable and Start are tried once more through the guard. If they are
// refused as well, the timer is remembered and left stopped and disabled
// for the on hook, and paused is true. If they pass, jobs came back on and
// the start goes on as usual.
func (m module) startTimer(ctx context.Context, env core.Env, timer string, start func() error) (paused bool, err error) {
	err = start()
	if err == nil {
		err = m.waitTimer(ctx, env, timer, true)
	}
	if err == nil || (!jobsOff(err) && !errors.Is(err, errPaused)) {
		return false, err
	}
	// The row goes before the retry: an off hook that runs once the retry
	// passed must find no row, so the row it writes is the one that stays.
	if err := forget(ctx, env, timer); err != nil {
		return false, err
	}
	err = env.Units.Enable(ctx, timer)
	if err == nil {
		err = env.Units.Start(ctx, timer)
	}
	switch {
	case err == nil:
		err = m.waitTimer(ctx, env, timer, true)
		if errors.Is(err, errPaused) {
			// Off again: the off hook remembered and stopped the timer.
			return true, nil
		}
		return false, err
	case !jobsOff(err):
		// The off hook's row went before the retry; the on hook still owes
		// this timer its start.
		return false, errors.Join(err, remember(ctx, env, timer))
	}
	if err := remember(ctx, env, timer); err != nil {
		return false, err
	}
	if err := errors.Join(env.Units.Stop(ctx, timer), env.Units.Disable(ctx, timer)); err != nil {
		return false, err
	}
	return true, nil
}

// waitTimer waits until the timer is active, or not, as systemd runs the
// queued job; unit jobs return before they finish. A wait for an active
// timer ends with errPaused as soon as the timer has a jobs_paused row: the
// off hook stopped it, so it will not become active.
func (m module) waitTimer(ctx context.Context, env core.Env, timer string, active bool) error {
	deadline := time.Now().Add(m.wait)
	for {
		if active {
			paused, err := remembered(ctx, env, timer)
			if err != nil {
				return err
			}
			if paused {
				return errPaused
			}
		}
		st, err := env.Units.State(ctx, timer)
		if err != nil {
			return err
		}
		if (st.ActiveState == "active") == active && st.PendingJob == "" {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("jobs: %s is %s after %s, want active %t", timer, st.ActiveState, m.wait, active)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// verifyJob checks the host holds want for slug, or nothing for nil.
func (m module) verifyJob(ctx context.Context, env core.Env, slug string, want *jobFiles) error {
	got, err := m.readJob(ctx, env, slug)
	if err != nil {
		return err
	}
	if want == nil {
		if got != nil {
			return fmt.Errorf("jobs: job %s is still on the host", slug)
		}
		return nil
	}
	if got == nil || !bytes.Equal(jobDoc(got).State, jobDoc(want).State) {
		return fmt.Errorf("jobs: job %s on the host differs from the change", slug)
	}
	return nil
}
