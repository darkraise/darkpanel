package firewall

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// leftHost is a host with the integration on, on which "ufw reset" has put back UFW's
// own files. The chains of the block are still loaded. With on, UFW is enabled again.
func leftHost(t *testing.T, on bool) *deeHost {
	t.Helper()
	h := deeNewHost(t)
	eng := deeEngine(t, h)
	deeConfirm(t, eng, "firewall.docker.enable", `{}`)
	deeConfirm(t, eng, "firewall.docker.set-sources", `{"privateSources":["192.168.0.0/16","fd00::/8"]}`)
	deeConfirm(t, eng, "firewall.container.allow", `{"binding":`+deeBinding+`}`)
	h.ufw([]string{"disable"})
	for _, p := range []string{"etc/ufw/after.rules", "etc/ufw/after6.rules", "etc/ufw/user.rules", "etc/ufw/user6.rules"} {
		h.write("/"+p, deeFile(t, "files/"+p))
	}
	if on {
		h.ufw([]string{"--force", "enable"})
	}
	if len(deeOwnedChains(h)) == 0 || h.config().Enabled != on {
		t.Fatal("setup: the chains are gone, or UFW is not as wanted")
	}
	return h
}

func TestLeftBlockIsDarkpanels(t *testing.T) {
	for name, tc := range map[string]struct {
		on     bool
		action string
		input  string
		health string
	}{
		"enable UFW":        {false, "firewall.state.enable", `{}`, "degraded"},
		"disable, UFW off":  {false, "firewall.docker.disable", `{}`, "off"},
		"disable":           {true, "firewall.docker.disable", `{}`, "off"},
		"repair the block":  {true, "firewall.docker.repair", `{}`, "degraded"},
		"set the sources":   {true, "firewall.docker.set-sources", `{"privateSources":["10.0.0.0/8"]}`, "degraded"},
		"turn UFW off":      {true, "firewall.state.disable", `{}`, "degraded"},
		"allow a port":      {true, "firewall.rule.add", `{"rule":{"action":"allow","direction":"in","proto":"tcp","from":"any","to":"any","toPort":"9443","family":"both"}}`, "broken"},
		"repair the reload": {true, "firewall.state.repair", `{}`, "broken"},
	} {
		t.Run(name, func(t *testing.T) {
			h := leftHost(t, tc.on)
			if st := deeRead[DockerStatus](t, h, "firewall.docker"); len(st.ForeignRules) != 0 ||
				slices.ContainsFunc(h.issues(t), func(s string) bool { return strings.Contains(s, "foreign") }) {
				t.Errorf("foreign rules %q, issues %q; want none of Darkpanel's own among them", st.ForeignRules, h.issues(t))
			}
			before := h.loaded
			eng := deeEngine(t, h)
			_, cv, err := deePlanApply(t, eng, tc.action, tc.input)
			if err != nil || cv.State != core.StatePending {
				t.Fatalf("%s = %+v (%+v), %v; want it pending", tc.action, cv, cv.Error, err)
			}
			if st := deeRead[DockerStatus](t, h, "firewall.docker"); st.Health != tc.health || len(st.ForeignRules) != 0 {
				t.Errorf("health %s, issues %+v, foreign %q; want %s", st.Health, st.Issues, st.ForeignRules, tc.health)
			}
			if got := deeInternet(t, h, "tcp", "0.0.0.0", 9090); tc.health != "off" && tc.action != "firewall.state.disable" && got == "open" {
				t.Error("a published port that nobody allowed is open")
			}
			if cv, err = eng.Revert(context.Background(), eeUser, cv.ID); err != nil || cv.State != core.StateReverted {
				t.Fatalf("revert = %+v, %v; want it reverted", cv, err)
			}
			for _, d := range deeKernelDiffs(before, h.loaded) {
				t.Errorf("after the undo: %s", chainDiffText(d))
			}
		})
	}
}

func (h *deeHost) issues(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, is := range deeRead[DockerStatus](t, h, "firewall.docker").Issues {
		out = append(out, is.Reason)
	}
	return out
}

// The undo of a restored snapshot brings back what only the kernel had, also beside a
// rule that somebody added in the meantime.
func TestLeftBlockComesBackAfterARestore(t *testing.T) {
	const foreign = "-A DOCKER-USER -s 203.0.113.9/32 -j RETURN"
	h := leftHost(t, true)
	snapshots := deeRead[SnapshotList](t, h, "firewall.snapshots").Snapshots
	if len(snapshots) < 2 {
		t.Fatalf("setup: %d snapshots, want the baseline and later ones", len(snapshots))
	}
	for i := range snapshots {
		for _, added := range []bool{false, true} {
			h := leftHost(t, true)
			s := deeRead[SnapshotList](t, h, "firewall.snapshots").Snapshots[i]
			before, eng := h.loaded, deeEngine(t, h)
			_, cv, err := deePlanApply(t, eng, "firewall.snapshot.restore", `{"id":"`+s.ID+`","manual":true}`)
			if err != nil || cv.State != core.StatePending {
				t.Fatalf("snapshot %d: restore = %+v (%+v), %v; want it pending", i, cv, cv.Error, err)
			}
			if added {
				h.addForeign(t, "-I"+foreign[2:])
			}
			if cv, err = eng.Revert(context.Background(), eeUser, cv.ID); err != nil || cv.State != core.StateReverted {
				t.Fatalf("snapshot %d, rule added %t: revert = %+v (%+v), %v; want it reverted", i, added, cv, cv.Error, err)
			}
			if added {
				if got := deeTexts(h, fwstate.V4, "DOCKER-USER"); len(got) == 0 || got[0] != foreign {
					t.Errorf("snapshot %d: DOCKER-USER is %q after the undo, want the added rule first", i, got)
				}
			}
			for _, d := range deeKernelDiffs(before, h.loaded) {
				if added && len(d.OnlyA) == 0 && slices.Equal(d.OnlyB, []string{foreign[len("-A DOCKER-USER "):]}) {
					continue
				}
				t.Errorf("snapshot %d, rule added %t, after the undo: %s", i, added, chainDiffText(d))
			}
		}
	}
}

// With UFW off nothing loads new sources, so changing them waits for UFW.
func TestLeftBlockKeepsItsSources(t *testing.T) {
	const set, input = "firewall.docker.set-sources", `{"privateSources":["10.0.0.0/8"]}`
	h := leftHost(t, false)
	eng := deeEngine(t, h)
	_, _, err := deePlanApply(t, eng, set, input)
	if e := errcode.From(err); e == nil || e.Code != errcode.FirewallUnsupportedIntegration || !strings.Contains(e.Detail, "Turn UFW on first") {
		t.Fatalf("%s with UFW off = %v; want it refused", set, err)
	}
	deeConfirm(t, eng, "firewall.state.enable", `{}`)
	deeConfirm(t, eng, set, input)

	deeConfirm(t, eng, "firewall.state.disable", `{}`)
	deeConfirm(t, eng, set, `{"privateSources":["192.168.0.0/16"]}`)
	deeConfirm(t, eng, "firewall.state.enable", `{}`)
}

func TestLeftBlockIsNotEnabledAgain(t *testing.T) {
	for _, on := range []bool{false, true} {
		h := leftHost(t, on)
		eng := deeEngine(t, h)
		_, _, err := deePlanApply(t, eng, "firewall.docker.enable", `{}`)
		if e := errcode.From(err); e == nil || e.Code != errcode.InvalidInput || !strings.Contains(e.Detail, "run firewall.docker.repair") {
			t.Errorf("UFW on %t: enable = %v; want it to name the repair", on, err)
		}
		deeConfirm(t, eng, "firewall.docker.repair", `{}`)
		if pv, _, err := deePlanApply(t, eng, "firewall.docker.enable", `{}`); err != nil || len(pv.Diff) > 0 {
			t.Errorf("UFW on %t: enable after the repair = %+v, %v; want nothing to do", on, pv.Diff, err)
		}
	}
}

// The plan of a repair names the foreign rules alone, and says when they stay.
func TestLeftBlockDiscardsForeignRules(t *testing.T) {
	const foreign, stays = "-A DOCKER-USER -s 203.0.113.9/32 -j RETURN", "UFW is off, so the kernel keeps these foreign rules"
	for _, on := range []bool{false, true} {
		h := leftHost(t, on)
		h.addForeign(t, "-I"+foreign[2:])
		eng := deeEngine(t, h)
		pv, cv, err := deePlanApply(t, eng, "firewall.docker.repair", `{"discardForeign":true,"manual":true}`)
		if err != nil || cv.State != core.StatePending {
			t.Fatalf("UFW on %t: repair = %+v (%+v), %v; want it pending", on, cv, cv.Error, err)
		}
		var named, said []string
		for _, l := range pv.Diff {
			if strings.HasPrefix(l.Text, "foreign DOCKER-USER rule") {
				named = append(named, l.Text)
			}
			if strings.HasPrefix(l.Text, stays) {
				said = append(said, l.Text)
			}
		}
		if !slices.Equal(named, []string{"foreign DOCKER-USER rule (v4): " + foreign}) || (len(said) == 1) == on {
			t.Errorf("UFW on %t: the plan names %q and says %q", on, named, said)
		}
		if got := slices.Contains(deeTexts(h, fwstate.V4, "DOCKER-USER"), foreign); got == on {
			t.Errorf("UFW on %t: the rule is loaded after the repair: %t", on, got)
		}
		if !on {
			h.ufw([]string{"--force", "enable"})
			if got := deeTexts(h, fwstate.V4, "DOCKER-USER"); slices.Contains(got, foreign) {
				t.Errorf("DOCKER-USER is %q after ufw enable, want the rule gone", got)
			}
		}
	}
}

// Darkpanel's own rules are none that stop working once Docker uses nftables.
func TestLeftBlockBesideNFTables(t *testing.T) {
	h := gnOnIPTables(t)
	h.byHand(t, "disable")
	for _, p := range []string{"etc/ufw/after.rules", "etc/ufw/after6.rules"} {
		h.write("/"+p, deeFile(t, "files/"+p))
	}
	h.byHand(t, "--force enable")
	h.toNFT(t)
	if len(deeOwnedChains(h.deeHost)) == 0 {
		t.Fatal("setup: the chains are gone")
	}
	stop := func(s string) bool { return strings.Contains(s, "stop working at the next start") }
	if got := h.issues(t); slices.ContainsFunc(got, stop) {
		t.Errorf("issues %q; want none about foreign rules", got)
	}
	h.addForeign(t, "-I DOCKER-USER -s 203.0.113.9/32 -j RETURN")
	if got := h.issues(t); !slices.ContainsFunc(got, stop) {
		t.Errorf("issues %q; want one about the foreign rule", got)
	}
}

// The pass that leaves the host alone for foreign rules says so once until they change.
func TestLeftBlockSkipIsLoggedOnce(t *testing.T) {
	h := leftHost(t, true)
	f := h.fw()
	f.logged = new([]core.DiffLine)
	var log bytes.Buffer
	env := h.env()
	env.Log = slog.New(slog.NewTextHandler(&log, nil))
	for i, rule := range []string{"-I DOCKER-USER -s 203.0.113.9/32 -j RETURN", "-I DOCKER-USER -s 203.0.113.10/32 -j RETURN"} {
		h.addForeign(t, rule)
		for range 2 {
			if err := f.reconcile(t.Context(), core.TaskContext{Env: env}); err != nil {
				t.Fatal(err)
			}
		}
		if n := strings.Count(log.String(), "reconcile skipped"); n != i+1 {
			t.Errorf("%d foreign rules, two passes each: logged %d times, want %d: %s", i+1, n, i+1, log.String())
		}
	}
}

func TestLeftBlockIsRepairedByThePass(t *testing.T) {
	h := leftHost(t, true)
	eng := deeEngine(t, h)
	env := h.env()
	env.Principal = core.Principal{Actor: "system:firewall.reconcile", Scope: core.ScopeAdmin}
	tc := core.TaskContext{Env: env, Apply: func(ctx context.Context, action string, input any) (core.ChangeView, error) {
		raw, err := json.Marshal(input)
		if err != nil {
			return core.ChangeView{}, err
		}
		return eng.ApplySystem(ctx, env.Principal, core.ActionRef{Name: action, Version: 1}, raw)
	}}
	if err := h.fw().reconcile(context.Background(), tc); err != nil {
		t.Fatal(err)
	}
	if st := deeRead[DockerStatus](t, h, "firewall.docker"); st.Health != "degraded" {
		t.Errorf("health %s, issues %+v after the pass; want nothing broken", st.Health, st.Issues)
	}
	if got := deeInternet(t, h, "tcp", "0.0.0.0", 8080); got != "open" {
		t.Errorf("the allowed port is %s after the pass, want open", got)
	}
}

func TestLeftBlockGoesWithTheUninstall(t *testing.T) {
	h := leftHost(t, false)
	if err := h.fw().cleanupChains(context.Background(), h.env(), "uninstall", cleanupRefuse); err != nil {
		t.Fatal(err)
	}
	if got := append(deeOwnedChains(h), deeTexts(h, fwstate.V4, "DOCKER-USER")...); !slices.Equal(got, []string{"-A DOCKER-USER -j RETURN"}) {
		t.Errorf("the kernel holds %q after the uninstall, want Docker's own rule alone", got)
	}
}

// A rule of somebody else among Darkpanel's stays somebody else's, also one that looks
// like one of the block's lines.
func TestLeftBlockKeepsForeignRules(t *testing.T) {
	h := leftHost(t, false)
	foreign := []string{
		"-A DOCKER-USER -s 203.0.113.9/32 -j RETURN",
		"-A DOCKER-USER -i eth0 -j RETURN",
		"-A DOCKER-USER -s 203.0.113.0/24 -j darkpanel-docker-deny",
		"-A DOCKER-USER -s 10.0.0.0/8 -j RETURN", // one of the default sources, not of the stored ones
	}
	for i, r := range foreign {
		if i%2 == 0 {
			r = "-I" + r[2:]
		}
		h.addForeign(t, r)
	}
	_, _, err := deePlanApply(t, deeEngine(t, h), "firewall.state.enable", `{}`)
	refusal := errcode.From(err)
	if refusal == nil || refusal.Code != errcode.FirewallDockerUserInUse || !strings.Contains(refusal.Detail, "holds 4 rule(s)") {
		t.Fatalf("enable = %v; want it refused for the 4 rules alone", err)
	}
	for _, r := range foreign {
		if !strings.Contains(refusal.Detail, r) {
			t.Errorf("the refusal %q lacks %q", refusal.Detail, r)
		}
	}

	// Without Darkpanel's chains the same lines are anybody's.
	bare := fwstate.Loaded{V4: drefSave(t, fwstate.V4, false, "-A DOCKER-USER -i docker0 -j RETURN\n")}
	if got := withLeftBlock(fwstate.Config{}, bare, dockerfw.DefaultSettings()); len(got.Files) != 0 {
		t.Errorf("a chain without Darkpanel's jumps gives %d files, want none", len(got.Files))
	}
}

// With UFW off nothing loads a block whose lines have changed, so writing one waits for
// UFW, or for the chains to go.
func TestLeftBlockWaitsForUFW(t *testing.T) {
	const custom, source = `{"privateSources":["198.51.100.0/24"]}`, "-A DOCKER-USER -s 198.51.100.0/24 -j RETURN"
	refused := func(t *testing.T, h *deeHost, action, input, want string) {
		t.Helper()
		_, _, err := deePlanApply(t, deeEngine(t, h), action, input)
		if e := errcode.From(err); e == nil || e.Code != errcode.FirewallUnsupportedIntegration || !strings.Contains(e.Detail, want) {
			t.Fatalf("%s = %v; want it refused with %q", action, err, want)
		}
	}
	t.Run("a network has gone", func(t *testing.T) {
		h := leftHost(t, false)
		h.docker.networks = slices.DeleteFunc(slices.Clone(h.docker.networks), func(n dockerapi.Network) bool { return deeBridge(n) == "dpcustom" })
		refused(t, h, "firewall.docker.repair", `{}`, "Turn UFW on in Darkpanel first")
		eng := deeEngine(t, h)
		deeConfirm(t, eng, "firewall.state.enable", `{}`)
		deeConfirm(t, eng, "firewall.docker.repair", `{}`)
	})
	t.Run("a snapshot with UFW off", func(t *testing.T) {
		h := deeNewHost(t)
		eng := deeEngine(t, h)
		deeConfirm(t, eng, "firewall.docker.enable", `{}`)
		deeConfirm(t, eng, "firewall.state.disable", `{}`)
		h.clock.Advance(time.Minute)
		deeConfirm(t, eng, "firewall.state.enable", `{}`)
		id := deeRead[SnapshotList](t, h, "firewall.snapshots").Snapshots[0].ID
		old := `{"manual":true,"id":"` + id + `"}`
		h.clock.Advance(time.Minute)
		deeConfirm(t, eng, "firewall.docker.set-sources", custom)
		if !slices.Contains(deeTexts(h, fwstate.V4, "DOCKER-USER"), source) {
			t.Fatal("setup: the source is not loaded")
		}
		refused(t, h, "firewall.snapshot.restore", old, "Turn UFW off in Darkpanel first")
		s, err := getSnapshot(t.Context(), h.db, id)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.fw().prepare(t.Context(), h.env(), func(cfg fwstate.Config, cur fwstate.Loaded) (change, error) {
			return h.fw().repairRestoreChange(t.Context(), h.env(), s, cfg, cur)
		}); err != nil {
			t.Errorf("the repair of another change = %v; want it to go on", err)
		}
		h.ufw([]string{"disable"})
		refused(t, h, "firewall.snapshot.restore", old, "Turn UFW on and off again in Darkpanel first")
		deeConfirm(t, eng, "firewall.state.enable", `{}`)
		deeConfirm(t, eng, "firewall.state.disable", `{}`)
		deeConfirm(t, eng, "firewall.snapshot.restore", old)
		deeConfirm(t, eng, "firewall.state.enable", `{}`)
	})
}
