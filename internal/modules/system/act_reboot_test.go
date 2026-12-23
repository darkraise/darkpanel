package system

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/platform"
)

func TestAutoupdatesSet(t *testing.T) {
	h := newSysHost(t)
	_, err := h.planErr("system.autoupdates.set", `{"enabled":true}`)
	if errcode.From(err).Code != "system.unattended_absent" {
		t.Fatalf("absent package: err = %v", err)
	}
	h.installed("unattended-upgrades")
	if _, err := h.applyTask("system.autoupdates.set", `{"enabled":true}`); err != nil {
		t.Fatal(err)
	}
	want := "APT::Periodic::Enable \"1\";\nAPT::Periodic::Update-Package-Lists \"1\";\nAPT::Periodic::Unattended-Upgrade \"1\";\n"
	if got := string(h.written("/etc/apt/apt.conf.d/52darkpanel-auto-upgrades")); got != want {
		t.Fatalf("file = %q", got)
	}
	if err := h.undo("system.autoupdates.set"); err != nil {
		t.Fatal(err)
	}
	if h.exists("/etc/apt/apt.conf.d/52darkpanel-auto-upgrades") {
		t.Fatal("undo left the file")
	}
}

// TestAutoupdatesOverridden: Darkpanel's file is not the last one apt reads.
// When a later one decides, the change fails and names the setting, and so does
// the plan of the next try, which has nothing to write.
func TestAutoupdatesOverridden(t *testing.T) {
	const lists, upgrade, enable = `APT::Periodic::Update-Package-Lists "1";`, `APT::Periodic::Unattended-Upgrade "1";`, `APT::Periodic::Enable "0";`
	for name, c := range map[string]struct {
		on   bool
		dump []string // what apt makes of all files after the change
		says string   // the setting the refusal names, "" for none
	}{
		"on":                                      {on: true, dump: []string{lists, upgrade}},
		"on, once a week by a later file":         {on: true, dump: []string{lists, `APT::Periodic::Unattended-Upgrade "7";`}},
		"on, and a later file turns all off":      {on: true, dump: []string{lists, upgrade, enable}, says: `APT::Periodic::Enable "0"`},
		"on, and a later file turns upgrades off": {on: true, dump: []string{lists, `APT::Periodic::Unattended-Upgrade "0";`}, says: `APT::Periodic::Unattended-Upgrade "0"`},
		"on, and a later file takes the lists":    {on: true, dump: []string{`APT::Periodic::Update-Package-Lists "";`, upgrade}, says: `APT::Periodic::Update-Package-Lists ""`},
		"off":                                     {dump: []string{`APT::Periodic::Update-Package-Lists "0";`, `APT::Periodic::Unattended-Upgrade "0";`}},
		"off by a later file":                     {dump: []string{lists, upgrade, enable}},
		"off, and a later file turns it on":       {dump: []string{lists, upgrade}, says: `APT::Periodic::Unattended-Upgrade "1"`},
	} {
		h := newSysHost(t)
		h.installed("unattended-upgrades")
		input := fmt.Sprintf(`{"enabled":%v}`, c.on)
		out, err := h.applyTask("system.autoupdates.set", input)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		h.run(shJoin(aptConfig, platform.SystemAptConfigDump()), strings.Join(c.dump, "\n")+"\n", 0)
		a, err := h.action("system.autoupdates.set")
		if err != nil {
			t.Fatal(err)
		}
		_, again := h.planErr("system.autoupdates.set", input)
		for step, err := range map[string]error{"verify": a.Handler.Verify(t.Context(), h.env(), json.RawMessage(input), json.RawMessage(out)), "plan again": again} {
			if c.says == "" && err != nil || c.says != "" && (errcode.From(err).Code != "system.setting_overridden" || !strings.Contains(err.Error(), "apt still has "+c.says)) {
				t.Errorf("%s: %s: %v, want a refusal that names %q", name, step, err, c.says)
			}
		}
	}
}

func TestRebootRefusalsAndSchedule(t *testing.T) {
	h := newSysHost(t)
	refused := func(what string) {
		t.Helper()
		_, err := h.planErr("system.host.reboot", `{}`)
		if errcode.From(err).Code != errcode.SystemChangePending || !strings.Contains(errcode.From(err).Detail, what) {
			t.Errorf("err = %v, want a refusal that names %q", err, what)
		}
		h.clearChanges()
	}
	// The states that an agent's engine gives a change which has not ended. An
	// agent that restarts finds a running task recovering.
	for _, state := range []string{core.StateApplying, core.StatePending, core.StateUndoing, core.StateRecovering} {
		h.pendingChange("c-other", "backups.restore.inplace", state)
		refused("c-other (backups.restore.inplace, " + state + ")")
	}
	h.hold("compose:shop", "backup-run:nightly")
	refused("backup run nightly")
	// Nothing runs of a change that waits for its repair, which a reboot may be part of.
	h.pendingChange("c-broken", "docker.compose.update", core.StateNeedsRepair)
	plan := h.plan(t, "system.host.reboot", `{}`)
	if plan.Phrase != h.hostName() {
		t.Fatalf("phrase = %q", plan.Phrase)
	}
	h.file("/proc/uptime", []byte("3600.00 7000.00\n")) // bootTimeBefore = clock now − uptime, truncated to the second, as hostinfo computes it
	out, err := h.applyTask("system.host.reboot", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	at := h.reboot.scheduledAt
	if d := at.Sub(h.now()); d != 15*time.Second {
		t.Fatalf("scheduled %v after now", d)
	}
	if !strings.Contains(out, `"scheduledAt":"`+at.Format(time.RFC3339)+`"`) || !strings.Contains(out, `"bootTimeBefore":"2026-11-19T11:00:00Z"`) {
		t.Fatalf("output = %s", out)
	}
	h.reboot.err = &platform.LogindError{Reason: "blocked by inhibitor"}
	if _, err := h.applyTask("system.host.reboot", `{}`); errcode.From(err).Code != "system.logind_refused" || !strings.Contains(err.Error(), "blocked by inhibitor") {
		t.Fatalf("logind refusal: err = %v", err)
	}
}

// Additions to the plan's cases.

func TestAutoupdatesUndoRestoresThePriorFile(t *testing.T) {
	h := newSysHost(t)
	h.installed("unattended-upgrades")
	prior := "APT::Periodic::Update-Package-Lists \"7\";\n"
	h.file("/etc/apt/apt.conf.d/52darkpanel-auto-upgrades", []byte(prior))
	if _, err := h.applyTask("system.autoupdates.set", `{"enabled":false}`); err != nil {
		t.Fatal(err)
	}
	if got := string(h.written("/etc/apt/apt.conf.d/52darkpanel-auto-upgrades")); !strings.Contains(got, `Unattended-Upgrade "0";`) {
		t.Fatalf("file = %q", got)
	}
	if err := h.undo("system.autoupdates.set"); err != nil {
		t.Fatal(err)
	}
	if got := string(h.written("/etc/apt/apt.conf.d/52darkpanel-auto-upgrades")); got != prior {
		t.Fatalf("undo left %q, want the prior bytes", got)
	}
	if last := h.restores[len(h.restores)-1]; !last.Present || last.Mode != 0o640 || last.UID != 0 || last.GID != 4 {
		t.Fatalf("undo restored %+v, want the prior mode and owner", last)
	}
	if p := h.plan(t, "system.autoupdates.set", `{"enabled":false}`); !strings.Contains(p.Text(), "Turn automatic updates off") {
		t.Fatalf("plan:\n%s", p.Text())
	}
}

func TestRebootTaskRefusesAPendingChangeOtherThanItsOwn(t *testing.T) {
	h := newSysHost(t)
	h.file("/proc/uptime", []byte("60.5 1.0\n"))
	h.pendingChange("c1", "system.host.reboot", "applying") // the reboot's own change: applyTask names it c1
	if _, err := h.applyTask("system.host.reboot", `{}`); err != nil {
		t.Fatalf("own change counted as pending: %v", err)
	}
	h.pendingChange("c-other", "system.packages.install", "applying")
	if _, err := h.applyTask("system.host.reboot", `{}`); errcode.From(err).Code != "system.change_pending" {
		t.Fatalf("err = %v", err)
	}
}

func TestAutoupdatesObserveOfAnUnchangedPriorFileEqualsBefore(t *testing.T) {
	h := newSysHost(t)
	h.installed("unattended-upgrades")
	h.file("/etc/apt/apt.conf.d/52darkpanel-auto-upgrades", []byte("APT::Periodic::Unattended-Upgrade \"1\";\n"))
	if _, err := h.applyTask("system.autoupdates.set", `{"enabled":false}`); err != nil {
		t.Fatal(err)
	}
	if err := h.undo("system.autoupdates.set"); err != nil {
		t.Fatal(err)
	}
	e := h.journal.of(h.last["system.autoupdates.set"])[0]
	a, err := h.action("system.autoupdates.set")
	if err != nil {
		t.Fatal(err)
	}
	obs, err := a.Handler.Observe(t.Context(), h.env(), e)
	if err != nil {
		t.Fatal(err)
	}
	// Settlement skips an effect only when the observation equals Before, Version included.
	if string(obs.Current.State) != string(e.Before.State) || string(obs.Current.Version) != string(e.Before.Version) || len(e.Before.Version) == 0 {
		t.Fatalf("observed %s %s, before %s %s", obs.Current.State, obs.Current.Version, e.Before.State, e.Before.Version)
	}
}
