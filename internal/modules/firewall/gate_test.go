package firewall

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/core/schema"
	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/modules/firewall/model"
	"github.com/darkraise/darkpanel/internal/modules/firewall/predict"
	"github.com/darkraise/darkpanel/internal/platform"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
)

const (
	gnMark4 = "-A ufw-after-forward -m mark --mark 0x1000000/0x1000000 -j ACCEPT"
	gnMark6 = "-A ufw6-after-forward -m mark --mark 0x1000000/0x1000000 -j ACCEPT"

	gnLoaded  = "Darkpanel's table for Docker: written and loaded"
	gnRemoved = "Darkpanel's table for Docker: removed"
	gnUnitOn  = "darkpanel-docker-gate.service: enabled"
	gnUnitOff = "darkpanel-docker-gate.service: removed"

	// The background pass carries out what is stored with this.
	gnApply = "firewall.containers.apply"
	gnNoOps = `{"ops":[]}`
)

// gnHost is a host with Docker whose nft loads Darkpanel's table and whose
// systemd turns its unit on. log is what wrote to the host, in order.
type gnHost struct {
	*nbHost
	log     []string
	refuses string              // what nft says instead of taking a text
	locked  bool                // the lockout guard finds the admin shut out, for an undo
	more    []netstat.Interface // further interfaces, or others of the same name
	hook    func(path string)   // runs before a file is written back whole
}

// gnNewHost is the recorded host on nftables with the integration off: nothing of
// Darkpanel's but the stored rules, and UFW loaded as its files say.
func gnNewHost(t *testing.T) *gnHost {
	t.Helper()
	h := &gnHost{nbHost: nbNewHost(t)}
	for _, p := range cleanupFiles {
		data, err := dockerfw.WithoutBlock(h.config().Files[p].Data)
		if err != nil {
			t.Fatal(err)
		}
		h.write(p, data)
	}
	for _, p := range []string{gatePath, gateUnit, gateWants} {
		if err := os.Remove(filepath.Join(h.root, p)); err != nil {
			t.Fatal(err)
		}
	}
	// The recording opens by hand what the integration opens for docker-proxy.
	cfg := h.config()
	for _, r := range model.Merge(cfg.Rules4, cfg.Rules6) {
		if r.Direction == model.DirIn && r.Family == model.FamilyV6 {
			if res := h.ufw(model.DeleteArgs(r)); res.ExitCode != 0 {
				t.Fatal(string(res.Stderr))
			}
		}
	}
	h.ran = nil
	h.store(t, dockerConfig{Settings: nbSettings()}, h.rows(t)...)
	h.load(t, h.ip, h.ip6, "")
	h.reload(t)
	return h
}

// gnOn is that host with the integration turned on.
func gnOn(t *testing.T) *gnHost {
	t.Helper()
	h := gnNewHost(t)
	deeConfirm(t, h.engine(t), pkOn, `{}`)
	h.log = nil
	h.clock.Advance(time.Minute)
	return h
}

// gnOnIPTables is a host with the integration on whose Docker uses iptables and
// could use nftables.
func gnOnIPTables(t *testing.T) *gnHost {
	t.Helper()
	h := &gnHost{nbHost: &nbHost{deeHost: deeNewHost(t), ip: nbRecorded(t, "nft/ip-docker-bridges.txt"), ip6: nbRecorded(t, "nft/ip6-docker-bridges.txt")}}
	h.write(nftPath, nil)
	deeConfirm(t, h.engine(t), pkOn, `{}`)
	h.hasGate(t, "on iptables", false)
	h.clock.Advance(time.Minute)
	return h
}

// gnSwitched is that host with one port allowed whose Docker has been switched to
// nftables, before Darkpanel has done anything about it.
func gnSwitched(t *testing.T) *gnHost {
	t.Helper()
	h := gnOnIPTables(t)
	deeConfirm(t, h.engine(t), "firewall.container.allow", `{"binding":`+deeBinding+`}`)
	h.toNFT(t)
	return h
}

// toNFT switches Docker to nftables, and toIPTables back.
func (h *gnHost) toNFT(t *testing.T) {
	t.Helper()
	h.docker.info.ServerVersion, h.docker.info.FirewallBackend.Driver = "29.10.2", "nftables"
	h.load(t, h.ip, h.ip6, "")
	h.log = nil
	h.clock.Advance(time.Minute)
}

func (h *gnHost) toIPTables() {
	h.docker.info.FirewallBackend.Driver = "iptables"
	h.loaded.NFT.Docker4, h.loaded.NFT.Docker6 = nil, nil
	h.log = nil
	h.clock.Advance(time.Minute)
}

// byHand runs ufw as the admin does.
func (h *gnHost) byHand(t *testing.T, args string) {
	t.Helper()
	if res := h.ufw(strings.Fields(args)); res.ExitCode != 0 {
		t.Fatalf("ufw %s: %s", args, res.Stderr)
	}
}

func (h *gnHost) rows(t *testing.T) []dockerfw.ContainerRule {
	t.Helper()
	rows, err := listContainerRules(t.Context(), h.db)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// reload makes the kernel hold what UFW's files say.
func (h *gnHost) reload(t *testing.T) {
	t.Helper()
	next, err := predict.Predict(h.config(), h.loaded, fwstate.TransReload)
	if err != nil {
		t.Fatal(err)
	}
	h.loaded = next
}

func (h *gnHost) Run(ctx context.Context, cmd core.Cmd) (core.CmdResult, error) {
	switch {
	case cmd.Path == nftPath:
		return h.nft(cmd)
	case cmd.Path == ufwPath:
		h.log = append(h.log, "ufw "+strings.Join(cmd.Args, " "))
	case strings.HasSuffix(cmd.Path, "-restore") && bytes.Contains(cmd.Stdin, []byte("### RULES ###")):
		h.log = append(h.log, "rules")
	case strings.HasSuffix(cmd.Path, "-restore"):
		h.log = append(h.log, "chains")
	}
	return h.nbHost.Run(ctx, cmd)
}

// nft takes only what the agent may give it, and loads it as one transaction.
func (h *gnHost) nft(cmd core.Cmd) (core.CmdResult, error) {
	if !slices.ContainsFunc(platform.ProductionRules(), func(r platform.ExecRule) bool {
		return r.Path == cmd.Path && r.Match(cmd.Args) == nil && r.Stdin != nil && r.Stdin(cmd.Stdin) == nil
	}) {
		return core.CmdResult{}, fmt.Errorf("gn: nft %q may not run with this input", cmd.Args)
	}
	check := cmd.Args[0] == "-c"
	what := map[bool]string{true: "table checked", false: "table loaded"}[check]
	if string(cmd.Stdin) == gateRemoval {
		what = "table removed"
	}
	h.log = append(h.log, what)
	if h.refuses != "" && string(cmd.Stdin) != gateRemoval {
		return core.CmdResult{ExitCode: 1, Stderr: []byte(h.refuses + "\nand more\n")}, nil
	}
	if !check {
		var text []byte
		if string(cmd.Stdin) != gateRemoval {
			text = cmd.Stdin
		}
		h.loaded.NFT = withGateText(h.loaded.NFT, text)
	}
	return core.CmdResult{}, nil
}

func (h *gnHost) WriteFile(_ context.Context, module, path string, data []byte, mode fs.FileMode) error {
	if module != ID || path != gatePath && path != gateUnit || mode != map[string]fs.FileMode{gatePath: 0o640, gateUnit: 0o644}[path] {
		return fmt.Errorf("gn: %s writes %s with mode %o", module, path, mode)
	}
	h.log = append(h.log, "write "+filepath.Base(path))
	h.write(path, data)
	return nil
}

func (h *gnHost) Remove(_ context.Context, _, path string) error {
	h.log = append(h.log, "remove "+filepath.Base(path))
	if err := os.Remove(filepath.Join(h.root, path)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func (h *gnHost) Restore(ctx context.Context, module string, e core.RestoreEntry) error {
	h.log = append(h.log, "restore "+filepath.Base(e.Path))
	if h.hook != nil {
		h.hook(e.Path)
	}
	return h.nbHost.Restore(ctx, module, e)
}

// gnUnits is systemd, which knows the unit once it has read it.
type gnUnits struct {
	core.Units
	h *gnHost
}

func (u gnUnits) known(name string) bool {
	_, err := os.Stat(filepath.Join(u.h.root, "/etc/systemd/system", name))
	return err == nil
}

func (u gnUnits) State(_ context.Context, name string) (core.UnitState, error) {
	if !u.known(name) {
		return core.UnitState{LoadState: "not-found", ActiveState: "inactive"}, nil
	}
	return core.UnitState{LoadState: "loaded", ActiveState: "inactive"}, nil
}

func (u gnUnits) Reload(context.Context) error { return nil }

func (u gnUnits) Stop(_ context.Context, name string) error {
	if !u.known(name) {
		return errors.New("gn: unit " + name + " not loaded")
	}
	return nil
}

func (u gnUnits) Enable(_ context.Context, names ...string) error {
	if !slices.Equal(names, []string{"darkpanel-docker-gate.service"}) || !u.known(names[0]) {
		return fmt.Errorf("gn: units %q do not exist", names)
	}
	u.h.log = append(u.h.log, "unit on")
	u.h.write(gateWants, nil)
	return nil
}

func (u gnUnits) Disable(_ context.Context, names ...string) error {
	if !u.known(names[0]) {
		return fmt.Errorf("gn: units %q do not exist", names)
	}
	u.h.log = append(u.h.log, "unit off")
	if err := os.Remove(filepath.Join(u.h.root, gateWants)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func (h *gnHost) fw() fw {
	f := h.nbHost.fw()
	f.d.interfaces = func() ([]netstat.Interface, error) {
		out, err := h.interfaces()
		for _, m := range h.more {
			out = append(slices.DeleteFunc(out, func(i netstat.Interface) bool { return i.Name == m.Name }), m)
		}
		return out, err
	}
	if h.locked {
		f.d.lockout = func(context.Context, core.Env, fwstate.Loaded, *core.GuardContext) (bool, string, error) {
			return false, "cut", nil
		}
	}
	return f
}

func (h *gnHost) env() core.Env {
	env := h.nbHost.env()
	env.Exec, env.Files, env.Units = h, h, gnUnits{h: h}
	return env
}

func (h *gnHost) engine(t *testing.T) *lifecycle.Engine {
	t.Helper()
	reg, err := core.NewRegistry(module{f: h.fw()})
	if err != nil {
		t.Fatal(err)
	}
	eng, err := lifecycle.New(lifecycle.Config{
		Side: core.SideAgent, Registry: reg, Validator: schema.NewValidator(), Journal: &coretest.MemJournal{}, Redact: schema.Redact,
		Base: core.Env{HostID: "h1", DB: h.db, Exec: h, Files: h, Sealer: coretest.Sealer{}, Clock: h.clock,
			Log: slog.New(slog.NewTextHandler(io.Discard, nil))},
		ModuleUnits: func(string) core.Units { return gnUnits{h: h} },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(eng.Close)
	return eng
}

// expire applies an action and lets the time to confirm it run out; meanwhile
// runs in between.
func (h *gnHost) expire(t *testing.T, name, input string, meanwhile func()) core.PlanView {
	t.Helper()
	ctx, eng := t.Context(), h.engine(t)
	pv, err := eng.Plan(ctx, eeUser, core.ActionRef{Name: name, Version: 1}, json.RawMessage(input), core.PlanOptions{})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	cv, err := eng.Apply(ctx, eeUser, pv.PlanID, core.ApplyOptions{ConfirmTimeout: 10 * time.Second})
	if err != nil || cv.State != core.StatePending {
		t.Fatalf("%s = %+v, %v, %+v; want pending", name, cv, err, cv.Error)
	}
	meanwhile()
	h.clock.Advance(11 * time.Second)
	if cv, err = eng.Change(ctx, cv.ID); err != nil || cv.State != core.StateReverted {
		t.Fatalf("%s after the time to confirm = %+v, %v, %+v; want reverted", name, cv, err, cv.Error)
	}
	return pv
}

func (h *gnHost) plan(t *testing.T, name, input string) (core.PlanOutcome, error) {
	t.Helper()
	i := slices.IndexFunc(h.fw().actions(), func(d core.ActionDef) bool { return d.Spec.Name == name })
	return h.fw().actions()[i].Handler.Plan(t.Context(), h.env(), json.RawMessage(input))
}

// read is the content of a file, "" without one.
func (h *gnHost) read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(h.root, path)) //nolint:gosec // G304: a file of the test's own host
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return string(data)
}

// hasGate checks that file, table and unit are those of the stored rules, or that
// there is none of them.
func (h *gnHost) hasGate(t *testing.T, when string, want bool) {
	t.Helper()
	text, unit, link := h.read(t, gatePath), h.read(t, gateUnit), h.fw().regular(gateWants) == nil
	if !want {
		if text != "" || unit != "" || link || gateIsLoaded(h.loaded.NFT) {
			t.Errorf("%s: something of the gate is left: file %q, unit %q, turned on %t, table %+v", when, text, unit, link, h.loaded.NFT)
		}
		return
	}
	if text == "" || text != h.gate(t) || unit != gateUnitText || !link || !gateIsLoaded(h.loaded.NFT) || gateDiffers([]byte(text), h.loaded.NFT) != "" {
		t.Errorf("%s: the gate is not that of the stored rules: file\n%s\nwant\n%s\nunit %q, turned on %t", when, text, h.gate(t), unit, link)
	}
}

// hasLine checks whether UFW's line for the mark is loaded, in both families.
func (h *gnHost) hasLine(t *testing.T, when string, want bool) {
	t.Helper()
	for family, line := range map[fwstate.Family]string{fwstate.V4: gnMark4, fwstate.V6: gnMark6} {
		if got := slices.Contains(deeTexts(h.deeHost, family, strings.Fields(line)[1]), line); got != want {
			t.Errorf("%s: UFW's %s line for the mark is loaded: %t, want %t", when, family, got, want)
		}
	}
}

func (h *gnHost) foreign(t *testing.T) {
	t.Helper()
	if res := h.restore(fwstate.V4, []byte("*filter\n:DOCKER-USER - [0:0]\n"+dstForeign4+"-A DOCKER-USER -j RETURN\nCOMMIT\n")); res.ExitCode != 0 {
		t.Fatal(string(res.Stderr))
	}
}

// gnOrder checks that every step on the gate stands on the side of UFW's part that
// it belongs to: one that sets it before, one that removes it after.
func gnOrder(t *testing.T, when string, log []string, sets bool) {
	t.Helper()
	gate := func(s string) bool {
		return strings.HasPrefix(s, "table ") || strings.HasPrefix(s, "unit ") || strings.HasSuffix(s, "darkpanel-docker.nft") || strings.HasSuffix(s, "darkpanel-docker-gate.service")
	}
	ufw := func(s string) bool { return !gate(s) }
	gates := slices.DeleteFunc(slices.Clone(log), ufw)
	first, last := slices.IndexFunc(log, ufw), len(log)-1
	for last >= 0 && !ufw(log[last]) {
		last--
	}
	set := []string{"write darkpanel-docker.nft", "write darkpanel-docker-gate.service", "unit on", "table loaded"}
	removed := []string{"table removed", "unit off", "remove darkpanel-docker-gate.service", "remove darkpanel-docker.nft"}
	if first < 0 {
		t.Fatalf("%s: nothing of UFW changed: %q", when, log)
	}
	if sets && (!slices.Equal(log[:first], gates) || !slices.Equal(slices.DeleteFunc(gates, func(s string) bool { return s == "table checked" }), set)) {
		t.Errorf("%s: %q, want the gate set before anything of UFW", when, log)
	}
	if !sets && (!slices.Equal(log[last+1:], gates) || !slices.Equal(gates, removed)) {
		t.Errorf("%s: %q, want the gate removed after everything of UFW", when, log)
	}
}

// gnHandled applies an action through its handler and undoes it, with meanwhile
// in between; journal is what the change recorded.
func gnHandled(t *testing.T, h *gnHost, name string, meanwhile func(j *fhJournal)) core.RevertOutcome {
	t.Helper()
	ctx, env := t.Context(), h.env()
	j := &fhJournal{}
	env.ChangeID, env.Effects = "c1", j
	i := slices.IndexFunc(h.fw().actions(), func(d core.ActionDef) bool { return d.Spec.Name == name })
	handler := h.fw().actions()[i].Handler
	snap, err := handler.Snapshot(ctx, env, json.RawMessage(`{}`))
	if err == nil {
		_, err = handler.Apply(ctx, env, json.RawMessage(`{}`))
	}
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	h.log = nil
	meanwhile(j)
	out, err := h.fw().actions()[i].Handler.Revert(ctx, env, snap)
	if err != nil {
		t.Fatalf("%s undone: %v", name, err)
	}
	return out
}

// TestGateOrder: the gate is loaded before anything of UFW's part changes and goes
// after all of it, whether a change is applied, undone step by step, undone as a
// whole or taken back to let the admin in again.
func TestGateOrder(t *testing.T) {
	edited := func(h *gnHost) {
		h.write("/etc/ufw/before.rules", append(h.config().Files["/etc/ufw/before.rules"].Data, "# edited\n"...))
	}
	for name, meanwhile := range map[string]func(h *gnHost, j *fhJournal){
		"as a whole":   func(*gnHost, *fhJournal) {},
		"step by step": func(h *gnHost, _ *fhJournal) { edited(h) },
		"in an emergency": func(h *gnHost, j *fhJournal) {
			h.locked = true
			j.effects[len(j.effects)-1].State = core.EffectUnresolved
		},
	} {
		h := gnNewHost(t)
		deeConfirm(t, h.engine(t), pkOn, `{}`)
		gnOrder(t, "enabled", h.log, true)
		h.hasGate(t, "enabled", true)
		h.hasLine(t, "enabled", true)
		h.log = nil
		deeConfirm(t, h.engine(t), "firewall.docker.disable", `{}`)
		gnOrder(t, "disabled", h.log, false)
		h.hasGate(t, "disabled", false)

		h = gnNewHost(t)
		out := gnHandled(t, h, pkOn, func(j *fhJournal) { meanwhile(h, j) })
		gnOrder(t, "enabling undone "+name, h.log, false)
		h.hasGate(t, "enabling undone "+name, false)
		h.hasLine(t, "enabling undone "+name, false)
		if out.Override != h.locked {
			t.Errorf("enabling undone %s: %+v", name, out)
		}
		h = gnOn(t)
		out = gnHandled(t, h, "firewall.docker.disable", func(j *fhJournal) { meanwhile(h, j) })
		gnOrder(t, "disabling undone "+name, h.log, true)
		h.hasGate(t, "disabling undone "+name, true)
		h.hasLine(t, "disabling undone "+name, true)
		if out.Override != h.locked {
			t.Errorf("disabling undone %s: %+v", name, out)
		}
	}

	// Docker is switched to nftables and back: UFW's line for the mark is there
	// before the rules for containers go, and these are there before the block.
	h := gnSwitched(t)
	ufw, route := func(s string) bool { return strings.HasPrefix(s, "ufw ") }, "allow out on docker0"
	deeConfirm(t, h.engine(t), gnApply, gnNoOps)
	gnOrder(t, "to nftables", h.log, true)
	if line, rule := slices.Index(h.log, "chains"), slices.IndexFunc(h.log, ufw); line < 0 || rule < line || !strings.HasPrefix(h.log[rule], "ufw route delete ") || !strings.Contains(h.log[rule], route) {
		t.Errorf("to nftables: %q, want UFW's line before the rule for the container goes", h.log)
	}
	h.hasGate(t, "to nftables", true)
	h.hasLine(t, "to nftables", true)
	if left := deeOwnedChains(h.deeHost); len(left) > 0 {
		t.Errorf("to nftables: the chains %q are left", left)
	}
	// So it is where the change sets UFW's default for routed traffic, too, for which
	// ufw restarts UFW in the middle of it.
	person := gnSwitched(t)
	person.byHand(t, "default allow routed")
	person.log = nil
	deeConfirm(t, person.engine(t), pkRepair, `{}`)
	if line, first := slices.Index(person.log, "chains"), slices.IndexFunc(person.log, ufw); line < 0 || first < line || !slices.Contains(person.log, "ufw default deny routed") {
		t.Errorf("to nftables by a person: %q, want UFW's line before every command of ufw", person.log)
	}
	h.toIPTables()
	deeConfirm(t, h.engine(t), gnApply, gnNoOps)
	gnOrder(t, "back to iptables", h.log, false)
	if block, rule := slices.Index(h.log, "chains"), slices.IndexFunc(h.log, ufw); rule < 0 || block < rule || !strings.Contains(h.log[rule], route) {
		t.Errorf("back to iptables: %q, want the rule for the container before the block", h.log)
	}
	h.hasGate(t, "back to iptables", false)
	h.hasLine(t, "back to iptables", false)
	if deeBindingLine(h.deeHost, h.deeAddr(t, "web")) == "" {
		t.Error("back to iptables: the block is not loaded")
	}
}

// TestGateRefused: a table that nft does not take, or that is too large, changes
// nothing on the host.
func TestGateRefused(t *testing.T) {
	h := gnNewHost(t)
	files, kernel := h.config().Files, h.loaded
	h.refuses = "/dev/stdin:7:3-9: Error: Could not process rule: No such file or directory"
	_, cv, err := deePlanApply(t, h.engine(t), pkOn, `{}`)
	want := "load Darkpanel's table for Docker: " + h.refuses
	if err != nil || cv.State != core.StateReverted || cv.Error == nil || cv.Error.Message != want {
		t.Fatalf("enable = %+v, %v, %+v; want it undone with %q", cv, err, cv.Error, want)
	}
	if !slices.Equal(h.log, []string{"table checked"}) || !reflect.DeepEqual(h.config().Files, files) || !reflect.DeepEqual(h.loaded, kernel) {
		t.Errorf("something changed: %q", h.log)
	}
	h.hasGate(t, "refused", false)

	web := dockerfw.Binding{Selector: "web", HostPort: 8080, Proto: "tcp"}
	var rows []dockerfw.ContainerRule
	for i := range 40000 {
		from := netip.PrefixFrom(netip.AddrFrom4([4]byte{198, 51, byte(i >> 8), byte(i)}), 32)
		rows = append(rows, dockerfw.ContainerRule{ID: fmt.Sprintf("%026d", i), Binding: web, Kind: dockerfw.Allow, From: from})
	}
	h.store(t, dockerConfig{Settings: nbSettings()}, rows...)
	h.refuses, h.log = "", nil
	if _, _, err := deePlanApply(t, h.engine(t), pkOn, `{}`); errcode.From(err).Detail != "Darkpanel's table for Docker would be larger than 2 MiB" {
		t.Errorf("a table with 40,000 sources: %v, want it refused for its size", err)
	}
	if len(h.log) > 0 || !reflect.DeepEqual(h.config().Files, files) || !reflect.DeepEqual(h.loaded, kernel) {
		t.Errorf("a table that is too large changed something: %q", h.log)
	}
	h.hasGate(t, "too large", false)
}

// gnAdmin writes rules of the admin's into UFW's chains with the line for the mark,
// before and after the block of the files, and loads them. A rule's comment names
// it.
func (h *gnHost) gnAdmin(t *testing.T, before, after []string) {
	t.Helper()
	rules := func(chain string, names []string) string {
		out := "*filter\n"
		for _, n := range names {
			out += "-A " + chain + " -i eth7 -m comment --comment " + n + " -j DROP\n"
		}
		return out + "COMMIT\n"
	}
	const begin = "# BEGIN DARKPANEL docker\n"
	for p, chain := range map[string]string{"/etc/ufw/after.rules": "ufw-after-forward", "/etc/ufw/after6.rules": "ufw6-after-forward"} {
		data := string(h.config().Files[p].Data)
		if strings.Count(data, begin) != 1 {
			t.Fatalf("%s holds no block", p)
		}
		h.write(p, []byte(strings.Replace(data, begin, rules(chain, before)+begin, 1)+rules(chain, after)))
	}
	h.reload(t)
}

// comments are the names of the admin's rules in UFW's chain of a family, with ""
// for the line for the mark.
func (h *gnHost) comments(t *testing.T, family fwstate.Family) []string {
	t.Helper()
	var out []string
	for _, line := range deeTexts(h.deeHost, family, map[fwstate.Family]string{fwstate.V4: "ufw-after-forward", fwstate.V6: "ufw6-after-forward"}[family]) {
		_, name, _ := strings.Cut(strings.TrimSuffix(line, " -j DROP"), "--comment ")
		out = append(out, name)
	}
	return out
}

// TestDisableMarkLine: turning the integration off takes UFW's line for the mark
// out of the files and the kernel, in both families, without a restart of UFW, and
// leaves the admin's rule beside it.
func TestDisableMarkLine(t *testing.T) {
	h := gnOn(t)
	h.gnAdmin(t, []string{"mine"}, nil)
	h.hasLine(t, "before", true)
	h.ran = nil
	deeConfirm(t, h.engine(t), "firewall.docker.disable", `{}`)
	h.hasLine(t, "disabled", false)
	for _, family := range preserveFamilies {
		if got := h.comments(t, family); !slices.Equal(got, []string{"mine"}) {
			t.Errorf("%s: the chain holds %q, want the admin's rule", family, got)
		}
	}
	for _, p := range cleanupFiles {
		if data := string(h.config().Files[p].Data); strings.Contains(data, "DARKPANEL") || strings.Contains(data, "0x1000000") || !strings.Contains(data, "--comment mine") {
			t.Errorf("%s = %q, want the admin's rule and nothing of Darkpanel's", p, data)
		}
	}
	for _, args := range h.ran {
		if !strings.HasPrefix(args, "delete ") {
			t.Errorf("ufw %s ran, want nothing that restarts UFW", args)
		}
	}
}

// TestMarkLineUndo: an undo step by step, because a file has been edited in the
// time to confirm, leaves UFW's line for the mark as it was before, and with it
// the chains of the block that a change of Docker's backend had taken out. That is so
// as well where the change has set UFW's default for routed traffic, for which ufw
// restarts UFW by itself. The gate stays where Docker uses nftables and the
// integration is on.
func TestMarkLineUndo(t *testing.T) {
	const disable = "firewall.docker.disable"
	allowed := func(h *gnHost) *gnHost { h.byHand(t, "default allow routed"); return h }
	for _, tt := range []struct {
		action, input string
		host          func(*testing.T) *gnHost
	}{
		{pkOn, `{}`, gnNewHost}, {pkOn, `{}`, rdAllow}, {disable, `{}`, gnOn}, {gnApply, gnNoOps, gnSwitched},
		{pkRepair, `{}`, func(t *testing.T) *gnHost { return allowed(gnSwitched(t)) }},
	} {
		h, action := tt.host(t), tt.action
		before, files := h.loaded, h.config().Files
		const edited = "/etc/ufw/before.rules"
		data := append(slices.Clone(files[edited].Data), "# edited\n"...)
		pv := h.expire(t, action, tt.input, func() {
			h.hasLine(t, action+" applied", action != disable)
			h.write(edited, data)
		})
		lines := []core.DiffLine{{Op: "+", Text: gnLoaded}, {Op: "+", Text: gnUnitOn}}
		if action == disable {
			lines = []core.DiffLine{{Op: "-", Text: gnRemoved}, {Op: "-", Text: gnUnitOff}}
		}
		for _, l := range lines {
			if !slices.Contains(pv.Diff, l) {
				t.Errorf("%s: plan %+v, want %+v in it", action, pv.Diff, l)
			}
		}
		if diffs := deeKernelDiffs(before, h.loaded); len(diffs) > 0 {
			t.Errorf("%s undone: the kernel's chains differ: %+v", action, diffs)
		}
		for p, e := range h.config().Files {
			if want := map[bool][]byte{true: data, false: files[p].Data}[p == edited]; !bytes.Equal(e.Data, want) {
				t.Errorf("%s undone: %s is not as before", action, p)
			}
		}
		if s, err := h.fw().status(t.Context(), h.env()); err != nil || !s.InSync {
			t.Errorf("%s undone: the host is out of sync: %+v, %v", action, s.OutOfSync, err)
		}
		h.hasGate(t, action+" undone", action != pkOn)
	}
}

// TestMarkLinePlace: UFW's line for the mark is loaded where a reload would put
// it, between the admin's rules before and after the block, also where some of them
// are the same.
func TestMarkLinePlace(t *testing.T) {
	h := gnOn(t)
	h.gnAdmin(t, []string{"same", "one"}, []string{"same", "two"})
	want := h.loaded
	for _, family := range preserveFamilies {
		if got := h.comments(t, family); !slices.Equal(got, []string{"same", "one", "", "same", "two"}) {
			t.Fatalf("%s: a reload leaves %q, want the line for the mark in the middle", family, got)
		}
		chain, _ := dockerfw.MarkLine(family)
		lines := slices.DeleteFunc(deeTexts(h.deeHost, family, chain), func(l string) bool { return l == gnMark4 || l == gnMark6 })
		if res := h.restore(family, []byte("*filter\n:"+chain+" - [0:0]\n"+strings.Join(lines, "\n")+"\nCOMMIT\n")); res.ExitCode != 0 {
			t.Fatal(string(res.Stderr))
		}
	}
	h.hasLine(t, "without the lines", false)
	h.ran = nil
	deeConfirm(t, h.engine(t), pkRepair, `{}`)
	if diffs := deeKernelDiffs(want, h.loaded); len(diffs) > 0 || len(h.ran) > 0 {
		t.Errorf("after the repair the chains differ from those of a reload: %+v; ufw ran %q", diffs, h.ran)
	}
}

// TestGateOnly: the repair of the gate alone runs where every other change of the
// firewall is refused, and neither it nor its undo touches anything of UFW.
func TestGateOnly(t *testing.T) {
	const only = `{"gateOnly":true}`
	reached := func(h *gnHost, text string) {
		h.write(gatePath, []byte(strings.Replace(text, "ip saddr 203.0.113.0/24 jump deny", "ip saddr 203.0.113.0/25 jump deny", 1)))
	}
	for name, tt := range map[string]struct {
		cause func(t *testing.T, h *gnHost)
		code  errcode.Code // of another change
	}{
		"out of sync": {func(t *testing.T, h *gnHost) {
			if res := h.restore(fwstate.V4, []byte("*filter\n-A ufw-user-input -s 203.0.113.9/32 -j DROP\nCOMMIT\n")); res.ExitCode != 0 {
				t.Fatal(string(res.Stderr))
			}
		}, ""},
		"a table of another program": {func(_ *testing.T, h *gnHost) {
			h.loaded.Unsupported = []string{`nft table inet mine: base chain "in" on hook "input" has 1 rule(s) and policy accept`}
		}, errcode.FirewallUnsupportedConfiguration},
		"an older Docker": {func(_ *testing.T, h *gnHost) { h.docker.info.ServerVersion = "29.4.1" }, errcode.FirewallUnsupportedIntegration},
		"a foreign rule":  {func(t *testing.T, h *gnHost) { h.foreign(t) }, ""},
		"Docker does not answer": {func(_ *testing.T, h *gnHost) {
			h.docker.err = fmt.Errorf("dockerapi: %w", dockerapi.ErrUnavailable)
		}, errcode.FirewallUnsupportedIntegration},
	} {
		h := gnOn(t)
		text := h.read(t, gatePath)
		tt.cause(t, h)
		h.load(t, h.ip, h.ip6, "") // somebody has flushed it
		if name != "Docker does not answer" {
			reached(h, text)
		}
		old := h.read(t, gatePath)
		if _, err := h.plan(t, pkRepair, `{}`); tt.code != "" && errcode.From(err).Code != tt.code {
			t.Errorf("%s: the whole repair: %v, want it refused with %s", name, err, tt.code)
		}

		files, v4, v6, ran := h.config().Files, h.loaded.V4, h.loaded.V6, len(h.ran)
		same := func(when string) {
			t.Helper()
			if !reflect.DeepEqual(h.config().Files, files) || !reflect.DeepEqual(h.loaded.V4, v4) || !reflect.DeepEqual(h.loaded.V6, v6) || len(h.ran) != ran ||
				slices.ContainsFunc(h.log, func(s string) bool { return s == "chains" || strings.HasPrefix(s, "restore ") }) {
				t.Errorf("%s, %s: something of UFW has changed: %q", name, when, h.log)
			}
		}
		h.log = nil
		out, err := h.plan(t, pkRepair, only)
		if err != nil || len(out.Guards) != 1 || !out.Guards[0].OK || out.Guards[0].Overridden || !slices.Equal(out.Diff, []core.DiffLine{{Op: "+", Text: gnLoaded}}) {
			t.Fatalf("%s: plan %+v, %v; want one line and the guard passed", name, out, err)
		}
		h.expire(t, pkRepair, only, func() {
			if got := h.read(t, gatePath); got != text || gateDiffers([]byte(text), h.loaded.NFT) != "" {
				t.Errorf("%s: the gate is not that of the stored rules:\n%s", name, got)
			}
			same("applied")
		})
		if got := h.read(t, gatePath); got != old || !gateIsLoaded(h.loaded.NFT) || gateDiffers([]byte(old), h.loaded.NFT) != "" {
			t.Errorf("%s: undone, the gate is not that of the file before:\n%s", name, got)
		}
		same("undone")
		// Asked for again it does the same again.
		for range 2 {
			deeConfirm(t, h.engine(t), pkRepair, only)
			same("applied again")
		}
	}

	// On a host that starts with nftables next, a rule of another program uses the
	// mark: the gate then only closes and marks nothing.
	h := &gnHost{nbHost: &nbHost{deeHost: deeNewHost(t)}}
	refused := func(when, detail string, code errcode.Code) {
		t.Helper()
		if _, err := h.plan(t, pkRepair, only); errcode.From(err).Code != code || errcode.From(err).Detail != detail {
			t.Errorf("%s: %v, want it refused with %q", when, err, detail)
		}
	}
	refused("the integration is off", "the Docker integration is off, so there is nothing to repair", errcode.InvalidInput)
	deeConfirm(t, h.engine(t), pkOn, `{}`)
	refused("iptables now and next", "there is nothing to prepare: Docker uses iptables, and its next start does not use nftables", errcode.FirewallUnsupportedIntegration)
	h.write(pkFile, []byte(`{"firewall-backend": "nftables"}`))
	refused("no program nft", "install the nftables package: without the program nft neither Docker nor Darkpanel can use nftables", errcode.FirewallUnsupportedIntegration)
	deeConfirm(t, h.engine(t), "firewall.container.allow", `{"binding":`+deeBinding+`}`)
	h.write(nftPath, nil)
	if res := h.restore(fwstate.V4, []byte("*filter\n-A FORWARD -m mark --mark 0x1000000/0x1000000 -j ACCEPT\nCOMMIT\n")); res.ExitCode != 0 {
		t.Fatal(string(res.Stderr))
	}
	chains := h.loaded.V4
	deeConfirm(t, h.engine(t), pkRepair, only)
	if text := h.read(t, gatePath); !strings.Contains(text, "jump deny") || strings.Contains(text, "mark") || gateDiffers([]byte(text), h.loaded.NFT) != "" || !reflect.DeepEqual(h.loaded.V4, chains) {
		t.Errorf("beside another program's mark the gate is\n%s", text)
	}
	for _, both := range []string{`{"gateOnly":true,"pinBackend":true}`, `{"gateOnly":true,"discardForeign":true,"manual":true}`} {
		if _, err := h.plan(t, pkRepair, both); errcode.From(err).Code != errcode.InvalidInput {
			t.Errorf("%s: %v, want it refused", both, err)
		}
	}
}

// TestForeignRuleNFT: a rule of somebody else's in DOCKER-USER stops nothing where
// Docker uses nftables, and stays; the plan says what becomes of it.
func TestForeignRuleNFT(t *testing.T) {
	const allow, defaults, disable = "firewall.container.allow", "firewall.defaults.set", "firewall.docker.disable"
	inputs := map[string]string{allow: `{"binding":{"selector":"six","hostPort":8443,"proto":"tcp"}}`, defaults: `{"incoming":"REJECT"}`, disable: `{}`}
	h := gnOn(t)
	h.foreign(t)
	rule := strings.TrimSpace(dstForeign4)
	note := core.DiffLine{Op: " ", Text: "DOCKER-USER holds rules that stop working at the next start: v4 " + rule}
	for _, action := range []string{allow, defaults, disable} {
		pv, cv, err := deePlanApply(t, h.engine(t), action, inputs[action])
		if err != nil || cv.State != core.StatePending || !slices.Contains(pv.Diff, note) {
			t.Fatalf("%s on nftables = %+v, %v, %+v, plan %+v; want it to go on and name the rule", action, cv, err, cv.Error, pv.Diff)
		}
		if _, err := h.engine(t).Confirm(t.Context(), eeUser, cv.ID); err != nil {
			t.Fatal(err)
		}
		if got := deeTexts(h.deeHost, fwstate.V4, "DOCKER-USER"); !slices.Equal(got, []string{rule, "-A DOCKER-USER -j RETURN"}) {
			t.Errorf("%s: DOCKER-USER = %q, want the foreign rule where it was", action, got)
		}
	}

	old := deeNewHost(t)
	deeConfirm(t, deeEngine(t, old), pkOn, `{}`)
	old.addForeign(t, rule)
	inputs[allow] = `{"binding":` + deeBinding + `}`
	for action, input := range inputs {
		if _, _, err := deePlanApply(t, deeEngine(t, old), action, input); errcode.From(err).Code != errcode.FirewallDockerUserInUse {
			t.Errorf("%s on iptables: %v, want it refused for the foreign rule", action, err)
		}
	}
}

// TestManualRouteDenial: where Docker uses nftables, a manual rule that denies
// routed traffic to a container's port closes it: the view, the card and the plans
// of enabling and of allowing the port say so. On iptables they say it only of one
// that stands before Darkpanel's own rule for the port.
func TestManualRouteDenial(t *testing.T) {
	says := func(pv core.PlanOutcome, end string) bool {
		return slices.ContainsFunc(pv.Diff, func(l core.DiffLine) bool {
			return l.Op == " " && strings.HasPrefix(l.Text, "manual route rule ") && strings.HasSuffix(l.Text, " port 80: "+end)
		})
	}
	deny := func(h *gnHost) {
		t.Helper()
		if res := h.ufw(strings.Fields("route deny proto tcp from any to " + h.deeAddr(t, "web").String() + " port 80")); res.ExitCode != 0 {
			t.Fatal(string(res.Stderr))
		}
	}
	const closes, nothing = "closes a container's port, whatever Darkpanel allows", "no effect without a Darkpanel binding"
	h := gnNewHost(t)
	deny(h)
	pv, err := h.plan(t, pkOn, `{}`)
	if err != nil || !says(pv, closes) {
		t.Errorf("enable on nftables: %+v, %v; want the plan to name the denial", pv.Diff, err)
	}
	deeConfirm(t, h.engine(t), pkOn, `{}`)
	if pv, err = h.plan(t, "firewall.container.allow", `{"binding":{"selector":"web","hostPort":8080,"proto":"tcp"},"from":"198.51.100.0/24"}`); err != nil || !says(pv, closes) {
		t.Errorf("allow on nftables: %+v, %v; want the plan to name the denial", pv.Diff, err)
	}
	if pv, err = h.plan(t, "firewall.container.allow", `{"binding":{"selector":"six","hostPort":8443,"proto":"tcp"}}`); err != nil || says(pv, closes) {
		t.Errorf("allow another container's port: %+v, %v; want nothing about the denial", pv.Diff, err)
	}
	if ds := h.status(t); len(ds.ManualDenials) != 1 || len(ds.ManualRoutes) != 0 {
		t.Errorf("the card on nftables: denials %q, without effect %q", ds.ManualDenials, ds.ManualRoutes)
	}
	const denial = ": route deny proto tcp from 0.0.0.0/0 to 172.17.0.2 port 80]"
	if got := gnDecidedBy(t, h, 8080); !strings.HasPrefix(got, "filtered ") || !strings.HasSuffix(got, denial) {
		t.Errorf("port 8080 from the internet: %q, want it closed and the denial named", got)
	}
	if got := gnDecidedBy(t, gnOn(t), 8080); strings.HasPrefix(got, "filtered ") {
		t.Errorf("port 8080 from the internet without the denial: %q, want it open to somebody", got)
	}

	old := &gnHost{nbHost: &nbHost{deeHost: deeNewHost(t)}}
	deny(old)
	if pv, err := old.plan(t, pkOn, `{}`); err != nil || !says(pv, nothing) || says(pv, closes) {
		t.Errorf("enable on iptables: %+v, %v; want the plan to call it without effect", pv.Diff, err)
	}
	deeConfirm(t, deeEngine(t, old.deeHost), pkOn, `{}`)
	if ds := old.status(t); len(ds.ManualDenials) != 0 || len(ds.ManualRoutes) != 1 {
		t.Errorf("the card on iptables: denials %q, without effect %q", ds.ManualDenials, ds.ManualRoutes)
	}
	if got := gnDecidedBy(t, old, 8080); !strings.HasPrefix(got, "filtered ") || strings.Contains(got, "ufw-user-forward") {
		t.Errorf("port 8080 from the internet on iptables: %q, want it closed for want of a rule and not by the denial", got)
	}
	notes := func(h *gnHost) string {
		t.Helper()
		view, err := h.fw().exposureView(t.Context(), h.env())
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(view.Notes, "\n")
	}
	const allow = `{"binding":{"selector":"web","hostPort":8080,"proto":"tcp"}}`
	if pv, err := old.plan(t, "firewall.container.allow", allow); err != nil || !says(pv, closes) {
		t.Errorf("allow on iptables: %+v, %v; want the plan to name the denial", pv.Diff, err)
	}
	old.clock.Advance(time.Minute)
	deeConfirm(t, deeEngine(t, old.deeHost), "firewall.container.allow", allow)
	if got := gnDecidedBy(t, old, 8080); !strings.HasPrefix(got, "filtered ") || !strings.Contains(got, "ufw-user-forward") {
		t.Errorf("the allowed port 8080 on iptables: %q, want it closed by the denial", got)
	}
	if ds := old.status(t); len(ds.ManualDenials) != 1 || len(ds.ManualRoutes) != 0 || !strings.Contains(notes(old), closes) || strings.Contains(notes(old), nothing) {
		t.Errorf("a denial before Darkpanel's rule: denials %q, without effect %q, notes %q", ds.ManualDenials, ds.ManualRoutes, notes(old))
	}

	after := gnOnIPTables(t)
	deeConfirm(t, after.engine(t), "firewall.container.allow", allow)
	deny(after)
	after.reload(t)
	if got := gnDecidedBy(t, after, 8080); strings.HasPrefix(got, "filtered ") {
		t.Errorf("port 8080 with a denial behind Darkpanel's rule: %q, want it open", got)
	}
	if ds := after.status(t); len(ds.ManualDenials)+len(ds.ManualRoutes) != 0 || strings.Contains(notes(after), "manual-") {
		t.Errorf("a denial behind Darkpanel's rule: denials %q, without effect %q, notes %q", ds.ManualDenials, ds.ManualRoutes, notes(after))
	}
}

// gnDecidedBy is what the exposure view says about a TCP port on every address
// from the internet: the verdict and the rule that decides it.
func gnDecidedBy(t *testing.T, h *gnHost, port uint16) string {
	t.Helper()
	view, err := h.fw().exposureView(t.Context(), h.env())
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range view.Rows {
		if row.Proto != "tcp" || row.Addr != "0.0.0.0" || row.Port != port {
			continue
		}
		for _, c := range row.Classes {
			if c.Class == "internet" {
				return c.Verdict + " " + c.DecidedBy
			}
		}
	}
	t.Fatalf("no row for port %d", port)
	return ""
}

// TestGateInSync: a table that is not the one of its file, or without one of the
// two, makes the host out of sync, and only repairs are planned then. A gate that
// is asked for and has neither is not.
func TestGateInSync(t *testing.T) {
	inSync := func(t *testing.T, h *gnHost) (bool, []ChainDifference) {
		t.Helper()
		s, err := h.fw().status(t.Context(), h.env())
		if err != nil || s.SyncError != "" {
			t.Fatalf("status: %v, %s", err, s.SyncError)
		}
		return s.InSync, s.OutOfSync
	}
	const other = "firewall.logging.set"
	for name, tt := range map[string]struct {
		cause func(t *testing.T, h *gnHost)
		chain string
	}{
		"another rule in the kernel": {func(t *testing.T, h *gnHost) {
			h.load(t, h.ip, h.ip6, strings.Replace(h.read(t, gatePath), "ip saddr 203.0.113.0/24 jump deny", "ip saddr 203.0.113.0/25 jump deny", 1))
		}, "dp-b-76d26265fc2a"},
		"no table": {func(t *testing.T, h *gnHost) { h.load(t, h.ip, h.ip6, "") }, "gate"},
		"no file": {func(t *testing.T, h *gnHost) {
			if err := os.Remove(filepath.Join(h.root, gatePath)); err != nil {
				t.Fatal(err)
			}
		}, "gate"},
	} {
		for _, repair := range []string{pkRepair, repairAction} {
			h := gnOn(t)
			if ok, diffs := inSync(t, h); !ok {
				t.Fatalf("the host is out of sync: %+v", diffs)
			}
			tt.cause(t, h)
			if ok, diffs := inSync(t, h); ok || len(diffs) != 1 || diffs[0].Family != "inet" || diffs[0].Table != "darkpanel_docker" || diffs[0].Chain != tt.chain {
				t.Errorf("%s: in sync %t, %+v; want chain %s", name, ok, diffs, tt.chain)
			}
			out, err := h.plan(t, other, `{"level":"high","overrides":["firewall.lockout"]}`)
			if err != nil || out.Guards[0].OK || !strings.Contains(out.Guards[0].Message, "inet darkpanel_docker/"+tt.chain) {
				t.Errorf("%s: %s: %+v, %v; want it refused for the gate", name, other, out.Guards, err)
			}
			deeConfirm(t, h.engine(t), repair, `{}`)
			if ok, diffs := inSync(t, h); !ok {
				t.Errorf("%s: after %s the host is out of sync: %+v", name, repair, diffs)
			}
			h.hasGate(t, name+", after "+repair, true)
		}
	}

	h := gnOn(t)
	h.load(t, h.ip, h.ip6, "")
	if err := os.Remove(filepath.Join(h.root, gatePath)); err != nil {
		t.Fatal(err)
	}
	if ok, diffs := inSync(t, h); !ok {
		t.Errorf("without table and file: out of sync %+v", diffs)
	}
	if out, err := h.plan(t, other, `{"level":"high"}`); err != nil || !out.Guards[0].OK {
		t.Errorf("without table and file: %s: %+v, %v; want it planned", other, out.Guards, err)
	}
	if b := h.status(t).Backend; b.Table != dockerfw.TableMissing {
		t.Errorf("without table and file: the card says %q", b.Table)
	}
}

// pass runs the background task once and returns what it applied, every change of
// which has to hold.
func (h *gnHost) pass(t *testing.T) []rcApplied {
	t.Helper()
	eng, system := h.engine(t), core.Principal{Actor: "system:firewall.reconcile", Scope: core.ScopeAdmin}
	env := h.env()
	env.Principal = system
	var applied []rcApplied
	tc := core.TaskContext{Env: env, Apply: func(ctx context.Context, action string, input any) (core.ChangeView, error) {
		raw, err := json.Marshal(input)
		if err != nil {
			return core.ChangeView{}, err
		}
		applied = append(applied, rcApplied{action, string(raw)})
		cv, err := eng.ApplySystem(ctx, system, core.ActionRef{Name: action, Version: 1}, raw)
		if err == nil && cv.State != core.StateConfirmed {
			err = fmt.Errorf("%s ended %s: %+v", action, cv.State, cv.Error)
		}
		return cv, err
	}}
	if err := (module{f: h.fw()}).BackgroundTasks()[0].Run(t.Context(), tc); err != nil {
		t.Fatalf("the pass after %+v: %v", applied, err)
	}
	return applied
}

// passes runs it twice: once to apply want, and once to find nothing more.
func (h *gnHost) passes(t *testing.T, when string, want []rcApplied) {
	t.Helper()
	if got := h.pass(t); !slices.Equal(got, want) {
		t.Errorf("%s: the pass applied %+v, want %+v", when, got, want)
	}
	if got := h.pass(t); len(got) > 0 {
		t.Errorf("%s: a second pass applied %+v", when, got)
	}
}
