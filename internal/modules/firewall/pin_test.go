package firewall

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

const (
	pkFile   = dockerfw.DaemonFile
	pkUnit   = "/usr/lib/systemd/system/docker.service"
	pkBefore = "{\n\t\"debug\": true\n}"
	pkAfter  = "{\n\t\"firewall-backend\": \"iptables\",\n\t\"debug\": true\n}"
	pkAlone  = "{\n  \"firewall-backend\": \"iptables\"\n}\n"
)

// pkHost is the end-to-end host with a dockerd that checks its file.
type pkHost struct {
	*deeHost
	refuses string // what Docker does not take in the file
	checked int    // how often dockerd ran
	let     int    // so many writes of the file pass before some fail
	fail    int    // so many fail then
}

func pkNewHost(t *testing.T, file string) *pkHost {
	t.Helper()
	h := &pkHost{deeHost: deeNewHost(t)}
	h.write("/usr/bin/dockerd", nil)
	if file != "" {
		h.write(pkFile, []byte(file))
	}
	return h
}

func (h *pkHost) Run(ctx context.Context, cmd core.Cmd) (core.CmdResult, error) {
	if cmd.Path != "/usr/bin/dockerd" {
		return h.deeHost.Run(ctx, cmd)
	}
	h.checked++
	if !slices.Equal(cmd.Args, []string{"--validate", "--config-file=/etc/docker/daemon.json"}) {
		return core.CmdResult{}, errors.New("pk: dockerd is only modelled as a check of its file")
	}
	data, err := os.ReadFile(filepath.Join(h.root, pkFile))
	if err != nil || len(bytes.TrimSpace(data)) > 0 && !json.Valid(data) || h.refuses != "" && strings.Contains(string(data), h.refuses) {
		return core.CmdResult{ExitCode: 1, Stderr: []byte("unable to configure the Docker daemon: s3cret\n")}, nil
	}
	return core.CmdResult{}, nil
}

func (h *pkHost) Restore(ctx context.Context, module string, e core.RestoreEntry) error {
	switch {
	case e.Path != pkFile:
	case h.let > 0:
		h.let--
	case h.fail > 0:
		h.fail--
		return errors.New("pk: the disk is full")
	}
	return h.deeHost.Restore(ctx, module, e)
}

// MakeDir makes a directory below the root, as platform.Files does.
func (h *e2eHost) MakeDir(_ context.Context, _, dir string) error {
	return os.MkdirAll(filepath.Join(h.root, dir), 0o750)
}

// MayRestore says what the test has the host say about Docker's file.
func (h *e2eHost) MayRestore(module, path string) error {
	if module != ID || path != pkFile {
		return fmt.Errorf("pk: may %s write %s", module, path)
	}
	return h.mayNot
}

func (h *pkHost) env() core.Env {
	env := h.deeHost.env()
	env.Exec, env.Files = h, h
	return env
}

// file is the content of daemon.json, "" without one.
func (h *pkHost) file(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(h.root, pkFile))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return string(data)
}

// is checks the file and whose the line in it is.
func (h *pkHost) is(t *testing.T, when, file string, own bool) {
	t.Helper()
	row, err := readDockerHost(t.Context(), h.db)
	if got := h.file(t); err != nil || got != file || row.Pinned != own || !own && row != (dockerHost{}) {
		t.Errorf("%s: the file holds %q and the row is %+v (%v), want %q, Darkpanel's: %t", when, got, row, err, file, own)
	}
}

func (h *pkHost) engine(t *testing.T) *lifecycle.Engine { return deeEngineWith(t, h.deeHost, h) }

// expire applies an action and lets the time to confirm it run out; meanwhile
// runs in between.
func (h *pkHost) expire(t *testing.T, name, input string, meanwhile func()) core.PlanView {
	t.Helper()
	ctx, eng := t.Context(), h.engine(t)
	pv, err := eng.Plan(ctx, eeUser, core.ActionRef{Name: name, Version: 1}, json.RawMessage(input), core.PlanOptions{})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	cv, err := eng.Apply(ctx, eeUser, pv.PlanID, core.ApplyOptions{ConfirmTimeout: 10 * time.Second})
	if err != nil || cv.State != core.StatePending {
		t.Fatalf("%s = %+v, %v; want pending", name, cv, err)
	}
	meanwhile()
	h.clock.Advance(11 * time.Second)
	if cv, err = eng.Change(ctx, cv.ID); err != nil || cv.State != core.StateReverted {
		t.Fatalf("%s after the time to confirm = %+v, %v; want reverted", name, cv, err)
	}
	return pv
}

const (
	pkEnable = `{"pinBackend":true}`
	pkOn     = "firewall.docker.enable"
	pkRepair = "firewall.docker.repair"
)

// TestPinUndo: what a change did to the setting in Docker's file goes back with
// the change, and what others wrote there stays. So it does when somebody has edited
// a file of UFW's meanwhile, which has the change undone effect by effect.
func TestPinUndo(t *testing.T) {
	const before = "/etc/ufw/before.rules"
	edited := func(s string) string { return strings.Replace(s, `"debug": true`, `"debug": false`, 1) }
	for _, action := range []string{pkOn, pkRepair} {
		for name, tt := range map[string]struct {
			before, pinned string
			edit, ufw      bool
		}{
			"a file":                      {pkBefore, pkAfter, false, false},
			"no file":                     {"", pkAlone, false, false},
			"an edit in between":          {pkBefore, pkAfter, true, false},
			"an edit of UFW's in between": {pkBefore, pkAfter, false, true},
			"both, and no file":           {"", pkAlone, true, true},
			"an empty file":               {"\n", pkAlone + "\n", false, false},
			"a file of one object":        {"{}", `{"firewall-backend": "iptables"}`, false, false},
		} {
			h := pkNewHost(t, tt.before)
			if action == pkRepair {
				deeConfirm(t, h.engine(t), pkOn, `{}`)
			}
			after := tt.before
			pv := h.expire(t, action, pkEnable, func() {
				h.is(t, action+", "+name+", applied", tt.pinned, true)
				if tt.edit {
					h.write(pkFile, []byte(edited(h.file(t))))
					after = edited(tt.before)
				}
				if tt.ufw {
					h.write(before, append(h.config().Files[before].Data, "# an admin's\n"...))
				}
			})
			if cfg := h.config(); strings.HasSuffix(string(cfg.Files[before].Data), "# an admin's\n") != tt.ufw {
				t.Errorf("%s, %s: the edit of UFW's file has gone", action, name)
			}
			if c, err := readDockerConfig(t.Context(), h.db); err != nil || c.Enabled != (action == pkRepair) {
				t.Errorf("%s, %s: the integration is on: %t, %v", action, name, c.Enabled, err)
			}
			if !slices.Contains(pv.Diff, core.DiffLine{Op: "+", Text: "/etc/docker/daemon.json: firewall-backend = iptables"}) {
				t.Errorf("%s, %s: plan %+v", action, name, pv.Diff)
			}
			h.is(t, action+", "+name+", undone", after, false)
			if _, err := os.Stat(filepath.Join(h.root, pkFile)); tt.before == "" && !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s: Darkpanel's own file is still there: %v", action, err)
			}
		}
	}

	// Somebody else's value stays, whether the change is undone or the
	// integration is turned off.
	other := strings.Replace(pkAfter, "iptables", "nftables", 1)
	h := pkNewHost(t, pkBefore)
	h.expire(t, pkOn, pkEnable, func() { h.write(pkFile, []byte(other)) })
	h.is(t, "undone after another value was set", other, false)
	h = pkNewHost(t, pkBefore)
	deeConfirm(t, h.engine(t), pkOn, pkEnable)
	h.write(pkFile, []byte(other))
	deeConfirm(t, h.engine(t), "firewall.docker.disable", `{}`)
	h.is(t, "disabled after another value was set", other, false)

	h = pkNewHost(t, pkBefore)
	deeConfirm(t, h.engine(t), pkOn, pkEnable)
	h.clock.Advance(time.Minute) // the snapshots are listed by their time
	pv := h.expire(t, "firewall.docker.disable", `{}`, func() { h.is(t, "disabled", pkBefore, false) })
	if !slices.Contains(pv.Diff, core.DiffLine{Op: "-", Text: "/etc/docker/daemon.json: firewall-backend removed"}) {
		t.Errorf("disable: plan %+v", pv.Diff)
	}
	h.is(t, "the end of disable", pkAfter, true)

	// The newest first: that of the disable, with the integration, then that of
	// the enable, without it.
	list := deeRead[SnapshotList](t, h.deeHost, "firewall.snapshots").Snapshots
	if len(list) != 2 {
		t.Fatalf("snapshots %+v", list)
	}
	deeConfirm(t, h.engine(t), "firewall.snapshot.restore", `{"id":"`+list[0].ID+`","manual":true}`)
	h.is(t, "a snapshot with the integration restored", pkAfter, true)
	deeConfirm(t, h.engine(t), "firewall.snapshot.restore", `{"id":"`+list[1].ID+`","manual":true}`)
	h.is(t, "a snapshot without the integration restored", pkBefore, false)

	for _, rules := range []string{rulesRemove, rulesKeep, rulesBaseline} {
		for before, pinned := range map[string]string{pkBefore: pkAfter, "": pkAlone} {
			h := pkNewHost(t, before)
			deeConfirm(t, h.engine(t), pkOn, pkEnable)
			h.is(t, "before the uninstall", pinned, true)
			h.write(ufwPath, nil)
			h.write("/usr/sbin/iptables", nil)
			env := h.env()
			for range 2 {
				if err := (module{f: h.fw()}).Uninstall(t.Context(), env, false, map[string]string{"rules": rules}); err != nil {
					t.Fatalf("uninstall with rules=%s: %v", rules, err)
				}
				h.is(t, "uninstalled with rules="+rules, before, false)
			}
		}
	}
}

// TestPinUndoCutOff: an undo that was cut off at Docker's file, or right behind
// it, comes to its end when it runs again.
func TestPinUndoCutOff(t *testing.T) {
	for _, action := range []string{pkOn, pkRepair} {
		for _, behind := range []bool{false, true} {
			h := pkNewHost(t, pkBefore)
			if action == pkRepair {
				deeConfirm(t, h.engine(t), pkOn, `{}`)
			}
			ctx, env := t.Context(), h.env()
			env.ChangeID, env.Effects = "c1", &fhJournal{}
			i := slices.IndexFunc(h.fw().actions(), func(d core.ActionDef) bool { return d.Spec.Name == action })
			handler := h.fw().actions()[i].Handler
			snap, err := handler.Snapshot(ctx, env, json.RawMessage(pkEnable))
			if err == nil {
				_, err = handler.Apply(ctx, env, json.RawMessage(pkEnable))
			}
			if err != nil {
				t.Fatal(err)
			}
			h.is(t, action+" applied", pkAfter, true)
			if behind {
				h.write(pkFile, []byte(pkBefore))
			} else {
				h.fail = 1
				if _, err := handler.Revert(ctx, env, snap); err == nil {
					t.Errorf("%s: the undo that was cut off is no error", action)
				}
			}
			out, err := handler.Revert(ctx, env, snap)
			if err != nil || out.Override || slices.ContainsFunc(out.Effects, func(e core.EffectOutcome) bool { return e.State != core.EffectUndone }) {
				t.Errorf("%s, behind the file %t: %+v, %v; want every effect undone", action, behind, out, err)
			}
			h.is(t, action+" undone at the second attempt", pkBefore, false)
		}
	}
}

// TestPinBlocked: the setting is not written where Docker would not start with
// it, or where Darkpanel cannot be sure of the file. Enabling goes on without it
// and says why; the repair that asks for nothing else is refused.
func TestPinBlocked(t *testing.T) {
	const check = `"sudo dockerd --validate --config-file=/etc/docker/daemon.json"`
	unit := func(option string) string { return "[Service]\nExecStart=/usr/bin/dockerd " + option + "\n" }
	for name, tt := range map[string]struct {
		file   string
		cause  func(t *testing.T, h *pkHost)
		reason string
		later  bool // only Docker can tell
	}{
		"an older Docker":      {pkBefore, func(_ *testing.T, h *pkHost) { h.docker.info.ServerVersion = "28.5.2" }, "Docker knows this setting from 29.0 on, and this host has 28.5.2", false},
		"a byte order mark":    {"\ufeff{}", nil, "it starts with a byte order mark", false},
		"a repeated key":       {"{\"debug\": true,\n\"debug\": false}", nil, "line 2 repeats a key", false},
		"no JSON":              {"{s3cret}", nil, "line 1 is not valid JSON", false},
		"the option of Docker": {pkBefore, func(_ *testing.T, h *pkHost) { h.write(pkUnit, []byte(unit("--firewall-backend=iptables"))) }, `"firewall-backend" is set to "iptables" already in ` + pkUnit, false},
		"another file": {"", func(_ *testing.T, h *pkHost) {
			h.write(pkUnit, []byte(unit("--config-file=/srv/d.json")))
			h.write("/srv/d.json", []byte("{}"))
		}, "Docker reads /srv/d.json instead", false},
		"the key is there":      {`{"firewall-backend": "iptables"}`, nil, `"firewall-backend" is set to "iptables" already in /etc/docker/daemon.json`, false},
		"an empty value":        {`{"firewall-backend": ""}`, nil, `"firewall-backend" has an empty value in /etc/docker/daemon.json`, false},
		"a file Docker refuses": {`{"s3cret": 1}`, func(_ *testing.T, h *pkHost) { h.refuses = "s3cret" }, "Docker refuses the file; " + check + " says why", true},
		"a link":                {"", func(t *testing.T, h *pkHost) { h.write("/srv/d.json", []byte("{}")); pkLink(t, h) }, "it is not a regular file", false},
		"a directory that others can write": {pkBefore, func(_ *testing.T, h *pkHost) {
			h.mayNot = errors.New("platform: directory /etc/docker/ is writable by group or others")
		}, "directory /etc/docker/ is writable by group or others", false},
		"a directory that is a link": {pkBefore, func(_ *testing.T, h *pkHost) { h.mayNot = fmt.Errorf("platform: a link: %w", syscall.ELOOP) }, "its directory is a link", false},
		"no dockerd to check it":     {pkBefore, func(t *testing.T, h *pkHost) { pkRemove(t, h, "/usr/bin/dockerd") }, "dockerd is neither in /usr/bin nor in /usr/sbin, so nothing can check the file with " + check, false},
	} {
		h := pkNewHost(t, tt.file)
		if tt.cause != nil {
			tt.cause(t, h)
		}
		before, line := h.file(t), "Docker's backend cannot be kept in /etc/docker/daemon.json: "+tt.reason

		b := deeRead[DockerStatus](t, h.deeHost, "firewall.docker").Backend
		switch {
		case h.checked > 0:
			t.Errorf("%s: the status ran dockerd", name)
		case tt.later && b.Pin != pinUnset, !tt.later && b.Pin == pinUnset, b.Pin == pinBlocked && b.PinBlocked != tt.reason:
			t.Errorf("%s: the status says %q, %q", name, b.Pin, b.PinBlocked)
		}
		eng := h.engine(t)
		pv, cv, err := deePlanApply(t, eng, pkOn, pkEnable)
		if err != nil || !slices.Contains(pv.Diff, core.DiffLine{Op: " ", Text: line}) {
			t.Fatalf("%s: enable: %+v, %v; want it to go on and say %q", name, pv.Diff, err, line)
		}
		if _, err := eng.Confirm(t.Context(), eeUser, cv.ID); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if c, err := readDockerConfig(t.Context(), h.db); err != nil || !c.Enabled {
			t.Errorf("%s: the integration is on: %t, %v", name, c.Enabled, err)
		}
		h.is(t, name+", enabled", before, false)

		_, err = pkPlan(t, h, pkRepair, pkEnable)
		if e := errcode.From(err); e.Code != errcode.FirewallUnsupportedIntegration || e.Detail != line {
			t.Errorf("%s: repair: %v, want it refused with %q", name, err, line)
		}
	}
}

func pkLink(t *testing.T, h *pkHost) {
	t.Helper()
	h.write("/etc/docker/key.json", nil)
	if err := os.Symlink("/srv/d.json", filepath.Join(h.root, pkFile)); err != nil {
		t.Fatal(err)
	}
	h.write("/srv/d.json", []byte("{}"))
}

func pkRemove(t *testing.T, h *pkHost, path string) {
	t.Helper()
	if err := os.Remove(filepath.Join(h.root, path)); err != nil {
		t.Fatal(err)
	}
}

func pkPlan(t *testing.T, h *pkHost, name, input string) (core.PlanOutcome, error) {
	t.Helper()
	i := slices.IndexFunc(h.fw().actions(), func(d core.ActionDef) bool { return d.Spec.Name == name })
	return h.fw().actions()[i].Handler.Plan(t.Context(), h.env(), json.RawMessage(input))
}

// TestPinRefused: when Docker does not take the file with the setting in it, the
// old bytes are back and the whole change has failed.
func TestPinRefused(t *testing.T) {
	for _, before := range []string{pkBefore, ""} {
		h := pkNewHost(t, before)
		h.refuses = "firewall-backend"
		_, cv, err := deePlanApply(t, h.engine(t), pkOn, pkEnable)
		if err != nil || cv.State != core.StateReverted || cv.Error == nil {
			t.Fatalf("with %q: %+v, %v; want the change undone", before, cv, err)
		}
		if text := fmt.Sprintf("%+v", *cv.Error); !strings.Contains(text, "Docker does not accept the file") || strings.Contains(text, "s3cret") {
			t.Errorf("the error is %s; want ours, and nothing that Docker says", text)
		}
		h.is(t, "refused", before, false)
		if c, err := readDockerConfig(t.Context(), h.db); err != nil || c.Enabled {
			t.Errorf("the integration is on: %t, %v; want everything as before", c.Enabled, err)
		}
	}
}

// TestPinNotWritten: a host that does not take Docker's file costs the integration
// nothing but the setting, and the repair that asks for it alone fails. The row never
// claims a line that is not in the file.
func TestPinNotWritten(t *testing.T) {
	for _, before := range []string{pkBefore, ""} {
		for _, fail := range []int{1, 2} { // the write, and the one that puts the old file back
			h := pkNewHost(t, before)
			h.fail = fail
			deeConfirm(t, h.engine(t), pkOn, pkEnable)
			h.is(t, fmt.Sprintf("enabled, %d writes fail", fail), before, false)
			if c, err := readDockerConfig(t.Context(), h.db); err != nil || !c.Enabled || h.fail > 0 {
				t.Errorf("%d writes fail: the integration is on: %t, %v", fail, c.Enabled, err)
			}
			if b := deeRead[DockerStatus](t, h.deeHost, "firewall.docker").Backend; b.Pin != pinUnset {
				t.Errorf("the status says %q, want the setting offered again", b.Pin)
			}
			h.fail = fail
			_, cv, err := deePlanApply(t, h.engine(t), pkRepair, pkEnable)
			if text := fmt.Sprintf("%+v", cv.Error); err != nil || cv.State != core.StateReverted || !strings.Contains(text, "Docker's backend cannot be kept in /etc/docker/daemon.json: pk: the disk is full") {
				t.Errorf("the repair, %d writes fail: %s, %s, %v; want it failed", fail, cv.State, text, err)
			}
			h.is(t, fmt.Sprintf("the repair, %d writes fail", fail), before, false)
		}

		h := pkNewHost(t, before)
		deeConfirm(t, h.engine(t), pkOn, pkEnable)
		h.fail = 1
		const stays = "Darkpanel's line cannot be taken out of /etc/docker/daemon.json: pk: the disk is full"
		if _, cv, err := deePlanApply(t, h.engine(t), "firewall.docker.disable", `{}`); err != nil || cv.Error == nil || cv.Error.Message != stays {
			t.Errorf("disable, and the write fails: %+v, %v; want it undone with %q", cv, err, stays)
		}
		if row, err := readDockerHost(t.Context(), h.db); err != nil || !row.Pinned || !strings.Contains(h.file(t), "iptables") {
			t.Errorf("after the undo of disable the row is %+v (%v) and the file %q", row, err, h.file(t))
		}

		// Docker refuses the file, and the old one cannot be put back at once: the undo does it.
		h = pkNewHost(t, before)
		h.refuses, h.let, h.fail = "firewall-backend", 1, 1
		if _, cv, err := deePlanApply(t, h.engine(t), pkOn, pkEnable); err != nil || cv.State != core.StateReverted {
			t.Errorf("refused, and the old file not put back: %+v, %v; want the change undone", cv, err)
		}
		h.is(t, "refused, and undone", before, false)
	}
}

// TestPinForgotten: a row whose line is not in Docker's file goes with the next pass,
// whether an agent was killed before the write or an admin took the line out. A line
// that an admin writes later is his, also when the integration is turned off.
func TestPinForgotten(t *testing.T) {
	for name, tt := range map[string]struct {
		file string
		kept bool
	}{
		"the line is not there": {pkBefore, false},
		"nor is the file":       {"", false},
		"another value":         {`{"firewall-backend": "nftables"}`, false},
		"the line":              {pkAfter, true},
		"nobody can tell":       {"{", true},
	} {
		h := pkNewHost(t, tt.file)
		if err := writeDockerHost(t.Context(), h.db, dockerHost{Pinned: true, PinCreated: true}); err != nil {
			t.Fatal(err)
		}
		if err := h.fw().reconcile(t.Context(), core.TaskContext{Env: h.env()}); err != nil {
			t.Fatal(err)
		}
		if row, err := readDockerHost(t.Context(), h.db); err != nil || row.Pinned != tt.kept || row.PinCreated != tt.kept {
			t.Errorf("%s: the row is %+v, %v; want it kept: %t", name, row, err, tt.kept)
		}
		if name != "nor is the file" {
			continue
		}
		h.write(pkFile, []byte(pkAlone))
		if b := deeRead[DockerStatus](t, h.deeHost, "firewall.docker").Backend; b.Pin != pinOther {
			t.Errorf("the admin's own line: the status says %q", b.Pin)
		}
		deeConfirm(t, h.engine(t), pkOn, pkEnable)
		deeConfirm(t, h.engine(t), "firewall.docker.disable", `{}`)
		h.is(t, "the admin's own line, disabled", pkAlone, false)
	}
}

// TestPinUnreadable: a file of Docker's that nobody can read fails no change of the
// firewall that has nothing to do with it, unless Darkpanel's own line is in it: the
// undo would then not know what to bring back.
func TestPinUnreadable(t *testing.T) {
	for name, cause := range map[string]func(h *pkHost){
		"no directory for it": func(h *pkHost) { h.write("/etc/docker", nil) },
		"a file of 1 MiB":     func(h *pkHost) { h.write(pkFile, []byte("{}"+strings.Repeat(" ", 1<<20))) },
		"no JSON":             func(h *pkHost) { h.write(pkFile, []byte("{")) },
	} {
		h := pkNewHost(t, "")
		cause(h)
		if _, cv, err := deePlanApply(t, h.engine(t), "firewall.logging.set", `{"level":"high"}`); err != nil || cv.State != core.StatePending {
			t.Errorf("%s: another change is %+v, %v; want it applied", name, cv, err)
		}
	}

	h := pkNewHost(t, pkBefore)
	deeConfirm(t, h.engine(t), pkOn, pkEnable)
	h.write(pkFile, []byte(strings.Repeat(" ", 1<<20)+pkAfter))
	_, cv, err := deePlanApply(t, h.engine(t), "firewall.logging.set", `{"level":"high"}`)
	if text := fmt.Sprintf("%+v %v", cv.Error, err); !strings.Contains(text, "read /etc/docker/daemon.json: it is longer than 1 MiB") {
		t.Errorf("with Darkpanel's line in a file that cannot be read: %s", text)
	}

	// Where there is no directory there is no line either, whatever the row says.
	h = pkNewHost(t, "")
	h.write("/etc/docker", nil)
	if err := writeDockerHost(t.Context(), h.db, dockerHost{Pinned: true}); err != nil {
		t.Fatal(err)
	}
	if _, cv, err := deePlanApply(t, h.engine(t), "firewall.logging.set", `{"level":"high"}`); err != nil || cv.State != core.StatePending {
		t.Errorf("without the directory of Darkpanel's line: %+v, %v; want another change applied", cv, err)
	}
}

// TestEnableWithoutPin: without the new input nothing concerns Docker's file.
func TestEnableWithoutPin(t *testing.T) {
	for _, before := range []string{pkBefore, ""} {
		h := pkNewHost(t, before)
		pv, _, err := deePlanApply(t, h.engine(t), pkOn, `{}`)
		if err != nil || h.checked > 0 || slices.ContainsFunc(pv.Diff, func(l core.DiffLine) bool { return strings.Contains(l.Text, "daemon.json") }) {
			t.Errorf("enable: plan %+v, %v; want nothing about Docker's file", pv.Diff, err)
		}
		h.is(t, "enabled", before, false)
	}
}

// TestPinOnly: the repair that keeps Docker on iptables runs on a host that every
// other change refuses, and neither it nor its undo touches anything of UFW.
func TestPinOnly(t *testing.T) {
	h := pkNewHost(t, pkBefore)
	if _, err := pkPlan(t, h, pkRepair, pkEnable); errcode.From(err).Code != errcode.InvalidInput {
		t.Errorf("with the integration off: %v, want it refused", err)
	}
	deeConfirm(t, h.engine(t), pkOn, `{}`)
	h.addForeign(t, strings.TrimSpace(dstForeign4))
	if res := h.restore("v4", []byte("*filter\n-A ufw-user-input -s 203.0.113.9/32 -j DROP\nCOMMIT\n")); res.ExitCode != 0 {
		t.Fatal(string(res.Stderr))
	}
	h.loaded.Unsupported = []string{"nft table inet mine: base chain \"in\" on hook \"input\" has 1 rule(s) and policy accept"}
	if _, err := pkPlan(t, h, "firewall.logging.set", `{"level":"high"}`); errcode.From(err).Code != errcode.FirewallUnsupportedConfiguration {
		t.Fatalf("another change: %v, want it refused", err)
	}

	files, kernel, ran := h.config().Files, h.loaded, len(h.ran)
	same := func(when string) {
		t.Helper()
		if !reflect.DeepEqual(h.config().Files, files) || !reflect.DeepEqual(h.loaded, kernel) || len(h.ran) != ran {
			t.Errorf("%s: UFW's files or rules have changed, or ufw ran: %q", when, h.ran[ran:])
		}
	}
	out, err := pkPlan(t, h, pkRepair, pkEnable)
	if err != nil || len(out.Guards) != 1 || !out.Guards[0].OK || out.Guards[0].Overridden ||
		!slices.Equal(out.Diff, []core.DiffLine{{Op: "+", Text: "/etc/docker/daemon.json: firewall-backend = iptables"}}) {
		t.Errorf("plan %+v, %v; want one line and the guard passed", out, err)
	}
	h.expire(t, pkRepair, pkEnable, func() {
		h.is(t, "applied", pkAfter, true)
		same("applied")
	})
	h.is(t, "undone", pkBefore, false)
	same("undone")

	if _, err := pkPlan(t, h, pkRepair, `{"pinBackend":true,"discardForeign":true,"manual":true}`); errcode.From(err).Code != errcode.InvalidInput {
		t.Errorf("with discardForeign: %v, want it refused", err)
	}
	// The integration is on, so asking to enable it with the setting adds that alone.
	if out, err := pkPlan(t, h, pkOn, pkEnable); err != nil || len(out.Diff) != 1 || out.Diff[0].Op != "+" {
		t.Errorf("enable while it is on: %+v, %v; want the one line", out.Diff, err)
	}
}

// TestUpdateNotice: an update of Docker can change its backend only where the
// integration is on and nothing names one, on iptables from Docker 29.0 on. Its plan
// then names the way to prevent it, or what is in the way.
func TestUpdateNotice(t *testing.T) {
	const (
		may   = "Docker may change its firewall backend with this update. "
		offer = may + `To stay on iptables, choose "Keep iptables" on the Firewall page first`
		not   = may + "Docker's backend cannot be kept in /etc/docker/daemon.json: "
	)
	unit := func(option string) []byte { return []byte("[Service]\nExecStart=/usr/bin/dockerd " + option + "\n") }
	for name, tt := range map[string]struct {
		off   bool
		cause func(h *pkHost)
		want  string
	}{
		"nothing names a backend":  {false, func(*pkHost) {}, offer},
		"Docker does not answer":   {false, func(h *pkHost) { h.docker.err = dockerapi.ErrUnavailable }, offer},
		"the integration is off":   {true, func(*pkHost) {}, ""},
		"daemon.json names one":    {false, func(h *pkHost) { h.write(pkFile, []byte(pkAfter)) }, ""},
		"an option names one":      {false, func(h *pkHost) { h.write(pkUnit, unit("--firewall-backend iptables")) }, ""},
		"Docker uses nftables":     {false, func(h *pkHost) { h.docker.info.FirewallBackend.Driver = "nftables" }, ""},
		"the setting is not known": {false, func(h *pkHost) { h.docker.info.ServerVersion = "28.5.2" }, ""},
		"Docker reads another file": {false, func(h *pkHost) {
			h.write(pkUnit, unit("--config-file=/srv/d.json"))
			h.write("/srv/d.json", []byte("{}"))
		}, not + "Docker reads /srv/d.json instead"},
		"an empty value names none": {false, func(h *pkHost) { h.write(pkFile, []byte(`{"firewall-backend": ""}`)) }, not + `"firewall-backend" has an empty value in /etc/docker/daemon.json`},
	} {
		h := pkNewHost(t, "")
		(&nbHost{deeHost: h.deeHost}).store(t, dockerConfig{Enabled: !tt.off, Settings: dockerfw.DefaultSettings()})
		tt.cause(h)
		if got, err := h.fw().updateNotice(t.Context(), h.env()); err != nil || got != tt.want {
			t.Errorf("%s: %q, %v; want %q", name, got, err, tt.want)
		}
	}
}
