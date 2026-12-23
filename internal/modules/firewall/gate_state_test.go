package firewall

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/modules/firewall/model"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

const (
	gsOn      = "firewall.state.enable"
	gsOff     = "firewall.state.disable"
	gsAllow   = "firewall.container.allow"
	gsRestore = "firewall.snapshot.restore"
	gsSix     = `{"binding":{"selector":"six","hostPort":8443,"proto":"tcp"}}`
)

// TestStateGate: the gate is loaded before UFW starts and goes once UFW is off. One
// that is there while UFW is off by hand is kept in step until somebody turns UFW
// off through Darkpanel.
func TestStateGate(t *testing.T) {
	h := gnOn(t)
	deeConfirm(t, h.engine(t), gsOff, `{}`)
	gnOrder(t, "UFW turned off", h.log, false)
	h.hasGate(t, "UFW turned off", false)
	if c, err := readDockerConfig(t.Context(), h.db); err != nil || !c.Enabled {
		t.Errorf("the integration is on: %t, %v; want it to stay on", c.Enabled, err)
	}
	deeConfirm(t, h.engine(t), gsAllow, gsSix)
	h.hasGate(t, "a port allowed while UFW is off", false)
	h.log = nil
	deeConfirm(t, h.engine(t), gsOn, `{}`)
	gnOrder(t, "UFW turned on", h.log, true)
	h.hasGate(t, "UFW turned on", true)
	h.hasLine(t, "UFW turned on", true)

	h.byHand(t, "disable")
	before := h.read(t, gatePath)
	for _, change := range [][2]string{{"firewall.container.deny", `{"binding":{"selector":"web","hostPort":8080,"proto":"tcp"},"from":"192.0.2.0/24"}`}, {pkRepair, `{}`}, {repairAction, `{}`}} {
		deeConfirm(t, h.engine(t), change[0], change[1])
		h.hasGate(t, change[0]+" with UFW off by hand", true)
	}
	if h.read(t, gatePath) == before {
		t.Error("the rule added while UFW was off is not in the gate")
	}
	deeConfirm(t, h.engine(t), gsOff, `{}`)
	h.hasGate(t, "UFW turned off again", false)

	// A host that the integration cannot manage gets the gate and nothing of UFW.
	h = gnOn(t)
	deeConfirm(t, h.engine(t), gsOff, `{}`)
	h.docker.info.ServerVersion = "29.4.1"
	deeConfirm(t, h.engine(t), gsOn, `{}`)
	h.hasGate(t, "UFW turned on beside an older Docker", true)
	h.hasLine(t, "UFW turned on beside an older Docker", false)
}

// newest is the id of the newest snapshot.
func (h *gnHost) newest(t *testing.T) string {
	t.Helper()
	list, err := listSnapshots(t.Context(), h.db, snapshotFilter{Limit: 1})
	if err != nil || len(list) != 1 {
		t.Fatalf("snapshots %+v, %v", list, err)
	}
	return list[0].ID
}

func gsRoutes(h *gnHost) []string {
	var out []string
	for _, r := range deeContainerRules(h.config()) {
		if r.Direction == model.DirRoute {
			out = append(out, r.To+" port "+r.ToPort)
		}
	}
	return out
}

// TestRestoreAcrossBackends: a restored snapshot gives the host the rules of the
// backend that Docker uses now, whichever it used when the snapshot was taken, and
// its undo, as a whole or step by step, what was there before. Only the gate stays
// where Docker uses nftables.
func TestRestoreAcrossBackends(t *testing.T) {
	const logging, edited = "firewall.logging.set", "/etc/ufw/before.rules"
	onNFT := func(h *gnHost, when string, is, gate bool) {
		t.Helper()
		h.hasGate(t, when, gate)
		h.hasLine(t, when, is)
		routes, chains := gsRoutes(h), deeOwnedChains(h.deeHost)
		if is != (len(routes) == 0) || is != (len(chains) == 0) || is == (deeBindingLine(h.deeHost, h.deeAddr(t, "web")) != "") {
			t.Errorf("%s: routed rules %q, chains %q; want those of nftables: %t", when, routes, chains, is)
		}
	}
	for _, tt := range []struct {
		policy, note string
		steps        bool
	}{{"DROP", "", false}, {"DROP", "", true}, {"ACCEPT", "allow", false}, {"ACCEPT", "allow", true}} {
		policy, note := tt.policy, tt.note
		h := gnOnIPTables(t)
		if policy == "ACCEPT" {
			h.byHand(t, "default allow routed")
		}
		deeConfirm(t, h.engine(t), gsAllow, `{"binding":`+deeBinding+`}`)
		h.clock.Advance(time.Minute)
		deeConfirm(t, h.engine(t), logging, `{"level":"high"}`)
		id := h.newest(t)
		h.toNFT(t)
		before, files := h.loaded, h.config().Files
		pv := h.expire(t, gsRestore, `{"id":"`+id+`"}`, func() {
			onNFT(h, "restored on nftables", true, true)
			h.routedIs(t, "restored on nftables", "DROP", note)
			gnOrder(t, "restored on nftables", h.log, true)
			if tt.steps {
				e := files[edited]
				e.Data = append(slices.Clone(e.Data), "# edited\n"...)
				files[edited] = e
				h.write(edited, e.Data)
			}
		})
		says := "the snapshot's default for routed traffic is allow, and becomes deny, which the Docker integration needs while Docker uses its nftables backend"
		if slices.Contains(pv.Diff, core.DiffLine{Op: " ", Text: says}) != (note != "") {
			t.Errorf("restore a snapshot with %s: plan %+v", policy, pv.Diff)
		}
		onNFT(h, "undone", false, true)
		h.routedIs(t, "undone", policy, "")
		if diffs := deeKernelDiffs(before, h.loaded); len(diffs) > 0 {
			t.Errorf("undone: the kernel's chains differ: %+v", diffs)
		}
		for p, e := range h.config().Files {
			if string(e.Data) != string(files[p].Data) {
				t.Errorf("undone: %s is not as before", p)
			}
		}
	}

	h := gnSwitched(t)
	deeConfirm(t, h.engine(t), gnApply, gnNoOps)
	h.clock.Advance(time.Minute)
	deeConfirm(t, h.engine(t), logging, `{"level":"high"}`)
	id, text := h.newest(t), h.read(t, gatePath)
	h.toIPTables()
	for when, meanwhile := range map[string]func(){
		"undone as a whole":   func() {},
		"undone step by step": func() { h.write(edited, append(h.config().Files[edited].Data, "# edited\n"...)) },
	} {
		h.log = nil
		h.expire(t, gsRestore, `{"id":"`+id+`","manual":true}`, func() {
			onNFT(h, "restored on iptables", false, false)
			gnOrder(t, "restored on iptables", h.log, false)
			meanwhile()
		})
		h.hasLine(t, when, true)
		if h.read(t, gatePath) != text || !gateIsLoaded(h.loaded.NFT) || gateDiffers([]byte(text), h.loaded.NFT) != "" {
			t.Errorf("%s: the gate is not back", when)
		}
		if chains := deeOwnedChains(h.deeHost); len(chains) > 0 {
			t.Errorf("%s: the chains %q are left", when, chains)
		}
		if s, err := h.fw().status(t.Context(), h.env()); err != nil || !s.InSync {
			t.Errorf("%s: the host is out of sync: %+v, %v", when, s.OutOfSync, err)
		}
	}
	h.passes(t, "after the undo", []rcApplied{{gnApply, gnNoOps}})
	onNFT(h, "after the undo and a pass", false, false)
}

// TestRestoreSilentDocker: while Docker does not answer, a snapshot from before a port
// was allowed closes that port with the gate it holds, and one with the container rules
// of today keeps today's. One without a gate is refused.
func TestRestoreSilentDocker(t *testing.T) {
	const logging = "firewall.logging.set"
	silence := func(h *gnHost) { h.docker.err = fmt.Errorf("dockerapi: %w", dockerapi.ErrUnavailable) }
	open := func(h *gnHost) bool { return h.reaches(t, "198.51.100.9", 8443) }
	h := gnOn(t)
	deeConfirm(t, h.engine(t), logging, `{"level":"high"}`)
	id, old := h.newest(t), h.read(t, gatePath)
	h.clock.Advance(time.Minute)
	deeConfirm(t, h.engine(t), gsAllow, gsSix)
	h.clock.Advance(time.Minute)
	if !open(h) {
		t.Fatal("the allowed port is closed")
	}
	silence(h)
	pv := h.expire(t, gsRestore, `{"manual":true,"id":"`+id+`"}`, func() {
		if open(h) || h.read(t, gatePath) != old || slices.ContainsFunc(h.rows(t), func(r dockerfw.ContainerRule) bool { return r.Binding.HostPort == 8443 }) {
			t.Errorf("restored: the port is open: %t, the rules are %+v and the gate is\n%s", open(h), h.rows(t), h.read(t, gatePath))
		}
	})
	says := "Darkpanel's table for Docker is that of the snapshot, and follows the containers of today once Docker answers: the Docker daemon is not reachable"
	if !slices.Contains(pv.Diff, core.DiffLine{Op: " ", Text: says}) {
		t.Errorf("the plan %+v does not say %q", pv.Diff, says)
	}
	if !open(h) {
		t.Error("undone: the port is closed")
	}
	text := h.read(t, gatePath)
	h.expire(t, gsRestore, `{"manual":true,"id":"`+h.newest(t)+`"}`, func() {
		if h.read(t, gatePath) != text || !open(h) {
			t.Error("restored with the same container rules: the gate has changed")
		}
	})

	h = gnSwitched(t)
	h.docker.info.FirewallBackend.Driver = "iptables"
	deeConfirm(t, h.engine(t), logging, `{"level":"high"}`)
	before := h.newest(t)
	h.docker.info.FirewallBackend.Driver = "nftables"
	h.clock.Advance(time.Minute)
	deeConfirm(t, h.engine(t), gnApply, gnNoOps)
	h.clock.Advance(time.Minute)
	silence(h)
	_, err := h.plan(t, gsRestore, `{"manual":true,"id":"`+before+`"}`)
	want := "the snapshot cannot come back while the integration is on and Docker is unavailable: the Docker daemon is not reachable"
	if e := errcode.From(err); e.Code != errcode.FirewallUnsupportedIntegration || e.Detail != want {
		t.Errorf("a snapshot without a gate: %v, want it refused with %q", err, want)
	}
}

// TestRestoreTakenMark: a snapshot does not bring UFW's line for the gate's mark back
// where another program uses the mark by now. The gate then closes the same ports and
// leaves the mark on that program's packets. Neither does turning UFW on.
func TestRestoreTakenMark(t *testing.T) {
	taken := func(h *gnHost) {
		if res := h.restore(fwstate.V4, []byte("*filter\n-A FORWARD -m mark --mark 0x1000000/0x1000000 -j ACCEPT\nCOMMIT\n")); res.ExitCode != 0 {
			t.Fatal(string(res.Stderr))
		}
	}
	leaves := func(h *gnHost, when string) {
		t.Helper()
		h.hasLine(t, when, false)
		if text := h.read(t, gatePath); !strings.Contains(text, "jump deny") || strings.Contains(text, "mark set") || gateDiffers([]byte(text), h.loaded.NFT) != "" {
			t.Errorf("%s: the gate is\n%s", when, text)
		}
		for _, p := range cleanupFiles {
			if strings.Contains(h.read(t, p), "0x1000000") {
				t.Errorf("%s: %s has the line for the mark", when, p)
			}
		}
	}
	h := gnOn(t)
	deeConfirm(t, h.engine(t), "firewall.logging.set", `{"level":"high"}`)
	id := h.newest(t)
	h.clock.Advance(time.Minute)
	deeConfirm(t, h.engine(t), rdOff, `{}`)
	h.clock.Advance(time.Minute)
	taken(h)
	deeConfirm(t, h.engine(t), gsRestore, `{"manual":true,"id":"`+id+`"}`)
	leaves(h, "restored")
	h.passes(t, "after the restore", nil)
	leaves(h, "after a pass")

	h = gnOn(t)
	h.byHand(t, "disable")
	taken(h)
	deeConfirm(t, h.engine(t), gsOn, `{}`)
	leaves(h, "UFW turned on")

	// With Docker on iptables the mark means nothing, and its block comes back.
	h = gnOn(t)
	deeConfirm(t, h.engine(t), "firewall.logging.set", `{"level":"high"}`)
	id = h.newest(t)
	h.clock.Advance(time.Minute)
	deeConfirm(t, h.engine(t), rdOff, `{}`)
	h.clock.Advance(time.Minute)
	taken(h)
	h.toIPTables()
	deeConfirm(t, h.engine(t), gsRestore, `{"manual":true,"id":"`+id+`"}`)
	h.hasLine(t, "restored on iptables", false)
	if deeBindingLine(h.deeHost, h.deeAddr(t, "web")) == "" {
		t.Error("restored on iptables: the Docker block is not loaded")
	}
}

// gsRepair repairs the change c1 with outcome, or none for "".
func gsRepair(t *testing.T, f fw, env core.Env, outcome string) error {
	t.Helper()
	ctx, handler := t.Context(), f.stateRepair().Handler
	env.ChangeID, env.Effects, env.Call.RepairOf = "c2", &fhJournal{}, "c1"
	in := json.RawMessage(`{"manual":true}`)
	if outcome != "" {
		in = json.RawMessage(`{"manual":true,"outcome":"` + outcome + `"}`)
	}
	if out, err := handler.Plan(ctx, env, in); err != nil || !out.Guards[0].OK {
		return err
	}
	_, err := handler.Snapshot(ctx, env, in)
	var out json.RawMessage
	if err == nil {
		out, err = handler.Apply(ctx, env, in)
	}
	if err == nil {
		err = handler.Verify(ctx, env, in, out)
	}
	return err
}

// gsApplied makes a change as c1 without its end.
func gsApplied(t *testing.T, f fw, env core.Env, name string) {
	t.Helper()
	ctx := t.Context()
	env.ChangeID, env.Effects = "c1", &fhJournal{}
	i := slices.IndexFunc(f.actions(), func(d core.ActionDef) bool { return d.Spec.Name == name })
	handler, in := f.actions()[i].Handler, json.RawMessage(`{}`)
	_, err := handler.Snapshot(ctx, env, in)
	if err == nil {
		_, err = handler.Apply(ctx, env, in)
	}
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

// TestStateRepairGate: after an undo that failed, the repair of UFW's loaded state
// loads the gate's file, and the repair of the change brings everything of its
// snapshot back or keeps what the change left, but not once the gate's file is
// another one. Where Docker has moved to nftables since the snapshot, bringing it back
// leaves the host what it needs there.
func TestStateRepairGate(t *testing.T) {
	for _, allowed := range []bool{false, true} {
		for _, silent := range []bool{false, true} {
			when := fmt.Sprintf("a conversion repaired, routed traffic allowed before %t, Docker silent %t", allowed, silent)
			h := usSwitched(t)
			note := ""
			if allowed {
				h.byHand(t, "default allow routed")
				note = "allow"
			}
			gsApplied(t, h.fw(), h.env(), gnApply)
			h.reboot(t)
			text := h.read(t, gatePath)
			if silent {
				h.docker.err = fmt.Errorf("dockerapi: %w", dockerapi.ErrUnavailable)
			}
			if err := gsRepair(t, h.fw(), h.env(), outcomeRestore); err != nil {
				t.Errorf("%s: %v", when, err)
			}
			h.docker.err = nil
			h.hasLine(t, when, !silent)
			h.routedIs(t, when, "DROP", note)
			if h.read(t, gatePath) != text {
				t.Errorf("%s: the gate is\n%s", when, h.read(t, gatePath))
			}
			for _, reboot := range []bool{false, true} {
				if reboot {
					h.reboot(t)
				}
				if got := h.lets(t); got[usDenied] || got[usUnruled] || !got[usAllowed] || got[usOut] == silent || !got[usSSH] {
					t.Errorf("%s, reboot %t: what passes: %v", when, reboot, got)
				}
			}
		}
	}

	h := rdAllow(t)
	gsApplied(t, h.fw(), h.env(), pkOn)
	h.load(t, h.ip, h.ip6, "")
	if err := gsRepair(t, h.fw(), h.env(), outcomeKeep); err != nil {
		t.Errorf("keep: %v", err)
	}
	h.hasGate(t, "kept", true)
	h.load(t, h.ip, h.ip6, "")
	deeConfirm(t, h.engine(t), repairAction, `{}`)
	h.hasGate(t, "repaired on its own", true)

	text := h.read(t, gatePath)
	h.write(gatePath, []byte(strings.Replace(text, "ip saddr 203.0.113.0/24 jump deny", "ip saddr 203.0.113.0/25 jump deny", 1)))
	h.load(t, h.ip, h.ip6, h.read(t, gatePath))
	if err := gsRepair(t, h.fw(), h.env(), outcomeKeep); errcode.From(err).Code != errcode.InvalidInput || !strings.Contains(err.Error(), gatePath) {
		t.Errorf("keep with another file: %v, want it refused for the file", err)
	}
	if err := gsRepair(t, h.fw(), h.env(), ""); err != nil {
		t.Errorf("restore: %v", err)
	}
	h.hasGate(t, "enabling repaired", false)
	h.routedIs(t, "enabling repaired", "ACCEPT", "")

	h = rdAllow(t)
	deeConfirm(t, h.engine(t), pkOn, `{}`)
	gsApplied(t, h.fw(), h.env(), rdOff)
	h.routedIs(t, "disabled", "ACCEPT", "")
	if err := gsRepair(t, h.fw(), h.env(), outcomeRestore); err != nil {
		t.Errorf("restore after disabling: %v", err)
	}
	h.hasGate(t, "disabling repaired", true)
	h.hasLine(t, "disabling repaired", true)
	h.routedIs(t, "disabling repaired", "DROP", "allow")

	pinned := pkNewHost(t, pkBefore)
	deeConfirm(t, pinned.engine(t), pkOn, pkEnable)
	gsApplied(t, pinned.fw(), pinned.env(), rdOff)
	pinned.is(t, "disabled", pkBefore, false)
	if err := gsRepair(t, pinned.fw(), pinned.env(), ""); err != nil {
		t.Errorf("restore the pin: %v", err)
	}
	pinned.is(t, "disabling repaired", pkAfter, true)
}

// TestSnapshotFields: an older agent reads a snapshot with what this one adds, and
// a snapshot without that restores no note and, where Docker uses iptables, no gate.
func TestSnapshotFields(t *testing.T) {
	// The type of the last release.
	type released struct {
		Enabled        bool                     `json:"enabled"`
		Sysctl         map[string]string        `json:"sysctl"`
		Guard          *core.GuardContext       `json:"guard,omitempty"`
		Image          *beforeImage             `json:"beforeImage,omitempty"`
		Docker         bool                     `json:"docker"`
		Live           bool                     `json:"live,omitempty"`
		DockerSettings *dockerfw.Settings       `json:"dockerSettings,omitempty"`
		ContainerRules []dockerfw.ContainerRule `json:"containerRules,omitempty"`
	}
	ctx := context.Background()
	h := rdAllow(t)
	deeConfirm(t, h.engine(t), pkOn, `{}`)
	raw, err := capture(ctx, h.env(), h.fw().d, nil, imageNone)
	if err != nil {
		t.Fatal(err)
	}
	s, err := getSnapshot(ctx, h.db, string(raw))
	if err != nil {
		t.Fatal(err)
	}
	if g := s.State.Gate; g == nil || !g.Unit || string(g.File) != h.read(t, gatePath) || s.State.RoutedBefore != "allow" {
		t.Fatalf("the snapshot holds the gate %+v and the note %q", g, s.State.RoutedBefore)
	}
	state := string(mustJSON(s.State))
	var old released
	if err := json.Unmarshal([]byte(state), &old); err != nil || !old.Docker || !old.Enabled || len(old.ContainerRules) != len(s.State.ContainerRules) || old.DockerSettings == nil || len(old.Sysctl) == 0 {
		t.Errorf("the last release reads %+v, %v", old, err)
	}
	if _, err := h.fw().snapshotConfig(s); err != nil {
		t.Errorf("the entries are not UFW's files alone: %v", err)
	}

	s.State = snapshotState{}
	if err := json.Unmarshal(mustJSON(old), &s.State); err != nil {
		t.Fatal(err)
	}
	for _, nft := range []bool{true, false} {
		if !nft {
			h.toIPTables()
		}
		if _, err := restore(ctx, h.env(), h.fw().d, s); err != nil {
			t.Fatal(err)
		}
		h.hasGate(t, "an older snapshot restored", nft)
		h.routedIs(t, "an older snapshot restored", "DROP", "")
	}
}
