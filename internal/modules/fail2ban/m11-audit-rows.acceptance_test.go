package fail2ban

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/platform"
)

func TestA17_WithCrowdSecAndFail2banInstalledSettingsBansAndUnbansWorkAndInstallIsRefused(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	r.units[crowdsecUnit] = core.UnitState{LoadState: "loaded", ActiveState: "active"}
	r.files[SettingsFile] = []byte(testdata(t, "zz-darkpanel.local"))

	in := SettingsInput{Settings: settings()}
	in.Settings.MaxRetry = 4
	if plan, err := (settingsHandler{m: r.module()}).Plan(ctx, r.env(adminP), in); err != nil || len(plan.Diff) == 0 {
		t.Fatalf("settings plan with CrowdSec present: %+v, %v", plan, err)
	}
	if _, err := (settingsHandler{m: r.module()}).Apply(ctx, r.env(adminP), in); err != nil {
		t.Fatalf("settings apply with CrowdSec present: %v", err)
	}
	if !strings.Contains(string(r.files[SettingsFile]), "maxretry = 4") {
		t.Errorf("the settings file was not rewritten:\n%s", r.files[SettingsFile])
	}

	add, remove := banHandler{m: r.module(), ban: true}, banHandler{m: r.module()}
	ban := BanInput{Jail: "sshd", Address: "192.0.2.50"}
	if _, err := add.Plan(ctx, r.env(adminP), ban); err != nil {
		t.Fatalf("ban plan with CrowdSec present: %v", err)
	}
	r.answer(platform.Fail2banClientPath, platform.Fail2banBan("sshd", "192.0.2.50"), "1\n")
	if _, err := add.Apply(ctx, r.env(adminP), ban); err != nil {
		t.Fatalf("ban apply with CrowdSec present: %v", err)
	}
	unban := BanInput{Jail: "sshd", Address: "192.0.2.10"}
	if _, err := remove.Plan(ctx, r.env(adminP), unban); err != nil {
		t.Fatalf("unban plan with CrowdSec present: %v", err)
	}
	r.answer(platform.Fail2banClientPath, platform.Fail2banUnban("sshd", "192.0.2.10"), "1\n")
	if _, err := remove.Apply(ctx, r.env(adminP), unban); err != nil {
		t.Fatalf("unban apply with CrowdSec present: %v", err)
	}

	var install core.ActionDef
	for _, a := range r.module().Manifest().Actions {
		if a.Spec.Name == "fail2ban.package.install" {
			install = a
		}
	}
	if _, err := install.Handler.Plan(ctx, r.env(adminP), json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), "CrowdSec") {
		t.Errorf("install plan with CrowdSec present: %v; want a refusal naming CrowdSec", err)
	}
}
