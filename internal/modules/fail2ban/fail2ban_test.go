package fail2ban

import (
	"context"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/platform"
)

// TestManageWithCrowdSec checks that CrowdSec on the host refuses only the
// install: an installed fail2ban's settings, bans and unbans still plan and
// apply.
func TestManageWithCrowdSec(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	r.units[crowdsecUnit] = core.UnitState{LoadState: "loaded", ActiveState: "active"}

	set := settingsHandler{m: r.module()}
	in := SettingsInput{Settings: settings()}
	if _, err := set.Plan(ctx, r.env(adminP), in); err != nil {
		t.Errorf("settings plan with CrowdSec present: %v", err)
	}
	if _, err := set.Apply(ctx, r.env(adminP), in); err != nil {
		t.Errorf("settings apply with CrowdSec present: %v", err)
	}

	r.files[SettingsFile] = []byte(testdata(t, "zz-darkpanel.local"))
	add, remove := banHandler{m: r.module(), ban: true}, banHandler{m: r.module()}
	ban := BanInput{Jail: "sshd", Address: "192.0.2.50"}
	if _, err := add.Plan(ctx, r.env(adminP), ban); err != nil {
		t.Errorf("ban plan with CrowdSec present: %v", err)
	}
	r.answer(platform.Fail2banClientPath, platform.Fail2banBan("sshd", "192.0.2.50"), "1\n")
	if _, err := add.Apply(ctx, r.env(adminP), ban); err != nil {
		t.Errorf("ban apply with CrowdSec present: %v", err)
	}
	unban := BanInput{Jail: "sshd", Address: "192.0.2.10"}
	if _, err := remove.Plan(ctx, r.env(adminP), unban); err != nil {
		t.Errorf("unban plan with CrowdSec present: %v", err)
	}
	r.answer(platform.Fail2banClientPath, platform.Fail2banUnban("sshd", "192.0.2.10"), "1\n")
	if _, err := remove.Apply(ctx, r.env(adminP), unban); err != nil {
		t.Errorf("unban apply with CrowdSec present: %v", err)
	}

	_, err := installHandler{m: r.module()}.Plan(ctx, r.env(adminP), struct{}{})
	if e := errcode.From(err); err == nil || e.Code != errcode.ModuleUnavailable || e.Detail != "CrowdSec is installed on this host" {
		t.Errorf("install plan with CrowdSec present: %v; want module.unavailable, CrowdSec is installed on this host", err)
	}
}
