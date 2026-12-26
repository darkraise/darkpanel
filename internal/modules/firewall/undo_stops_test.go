package firewall

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/core/schema"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/modules/firewall/eval"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/modules/firewall/predict"
	"github.com/darkraise/darkpanel/internal/platform/netfilter"
)

// usAgent is a host as one agent process sees it. At its write number at that
// process ends, before the write or behind it, and changes nothing more: neither
// the host nor its database.
type usAgent struct {
	*gnHost
	at    int // none for a negative number
	after bool
	ended bool
	names []string
	each  func(name string) // runs behind every write
	db    *store.DB
	log   bytes.Buffer
}

var errUsEnded = errors.New("us: the agent has ended")

func usStart(h *gnHost, at int, after bool) *usAgent {
	return &usAgent{gnHost: h, at: at, after: after, db: h.db}
}

func (a *usAgent) step(name string, do func() error) error {
	if a.ended {
		return errUsEnded
	}
	end := func() error {
		a.ended = true
		return errors.Join(errUsEnded, a.db.Close())
	}
	last := len(a.names) == a.at
	a.names = append(a.names, name)
	if last && !a.after {
		return end()
	}
	err := do()
	if a.each != nil {
		a.each(name)
	}
	if last {
		return end()
	}
	return err
}

func (a *usAgent) Run(ctx context.Context, cmd core.Cmd) (res core.CmdResult, err error) {
	if cmd.Path == nftPath && cmd.Args[0] == "-c" {
		return a.gnHost.Run(ctx, cmd)
	}
	err = a.step(filepath.Base(cmd.Path)+" "+strings.Join(cmd.Args, " "), func() (err error) { res, err = a.gnHost.Run(ctx, cmd); return err })
	return res, err
}

func (a *usAgent) WriteFile(ctx context.Context, m, p string, data []byte, mode fs.FileMode) error {
	return a.step("write "+p, func() error { return a.gnHost.WriteFile(ctx, m, p, data, mode) })
}

func (a *usAgent) Remove(ctx context.Context, m, p string) error {
	return a.step("remove "+p, func() error { return a.gnHost.Remove(ctx, m, p) })
}

func (a *usAgent) Restore(ctx context.Context, m string, e core.RestoreEntry) error {
	return a.step("restore "+e.Path, func() error { return a.gnHost.Restore(ctx, m, e) })
}

func (a *usAgent) WriteSysctl(ctx context.Context, m, key, value string) error {
	return a.step("sysctl "+key, func() error { return a.gnHost.WriteSysctl(ctx, m, key, value) })
}

type usUnits struct {
	gnUnits
	a *usAgent
}

func (u usUnits) Enable(ctx context.Context, names ...string) error {
	return u.a.step("unit on", func() error { return u.gnUnits.Enable(ctx, names...) })
}

func (u usUnits) Disable(ctx context.Context, names ...string) error {
	return u.a.step("unit off", func() error { return u.gnUnits.Disable(ctx, names...) })
}

func (a *usAgent) engine(t *testing.T) *lifecycle.Engine {
	t.Helper()
	reg, err := core.NewRegistry(module{f: a.fw()})
	if err != nil {
		t.Fatal(err)
	}
	eng, err := lifecycle.New(lifecycle.Config{
		Side: core.SideAgent, Registry: reg, Validator: schema.NewValidator(), Journal: &coretest.MemJournal{}, Redact: schema.Redact,
		Base:        core.Env{HostID: "h1", DB: a.db, Exec: a, Files: a, Sealer: coretest.Sealer{}, Clock: a.clock, Log: slog.New(slog.NewTextHandler(&a.log, nil))},
		ModuleUnits: func(string) core.Units { return usUnits{gnUnits{h: a.gnHost}, a} },
	})
	if err != nil {
		t.Fatal(err)
	}
	return eng
}

// change makes a change that waits to be confirmed.
func (a *usAgent) change(eng *lifecycle.Engine, action, input string) error {
	ctx := context.Background()
	pv, err := eng.Plan(ctx, eeUser, core.ActionRef{Name: action, Version: 1}, json.RawMessage(input), core.PlanOptions{})
	if err != nil {
		return err
	}
	for _, g := range pv.Guards {
		if !g.OK {
			return fmt.Errorf("the guard: %s", g.Message)
		}
	}
	cv, err := eng.Apply(ctx, eeUser, pv.PlanID, core.ApplyOptions{ConfirmTimeout: 10 * time.Second})
	if err == nil && cv.State != core.StatePending {
		err = fmt.Errorf("the change ends %s: %+v", cv.State, cv.Error)
	}
	return err
}

// ended is the state of the newest change once nothing works on it any more.
func (h *gnHost) ended(t *testing.T) (state, msg string) {
	t.Helper()
	for range 2000 {
		var cause *string
		if err := h.db.Read().QueryRow("SELECT state, error_message FROM core_changes ORDER BY id DESC LIMIT 1").Scan(&state, &cause); err != nil {
			t.Fatal(err)
		}
		if state != core.StateApplying && state != core.StatePending && state != core.StateRecovering {
			if cause != nil {
				msg = *cause
			}
			return state, msg
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("the change is still %s", state)
	return "", ""
}

// restart is the start of the next agent, which ends what the one before has left.
func (h *gnHost) restart(t *testing.T) (state, msg string) {
	t.Helper()
	db, err := store.Open(t.Context(), h.db.Path())
	if err != nil {
		t.Fatal(err)
	}
	h.db = db
	a := usStart(h, -1, false)
	eng := a.engine(t)
	defer eng.Close()
	if err := eng.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	if state, msg = h.ended(t); state != core.StateReverted {
		msg += "\n" + a.log.String()
	}
	return state, msg
}

// usState is what an undo has to bring back.
type usState struct {
	loaded     fwstate.Loaded
	files      map[string]core.RestoreEntry
	gate, unit string
	starts     bool // the boot loads the gate
	docker     string
	rules      []string // UFW's for containers
}

func (h *gnHost) state(t *testing.T) usState {
	t.Helper()
	cfg, err := readDockerConfig(t.Context(), h.db)
	if err != nil {
		t.Fatal(err)
	}
	host, err := readDockerHost(t.Context(), h.db)
	if err != nil {
		t.Fatal(err)
	}
	s := usState{loaded: h.loaded, files: h.config().Files, gate: h.read(t, gatePath), unit: h.read(t, gateUnit), starts: h.fw().regular(gateWants) == nil,
		docker: string(mustJSON([]any{cfg.Enabled, deNormalized(cfg.Settings), h.rows(t), host}))}
	for _, r := range deeContainerRules(h.config()) {
		s.rules = append(s.rules, ruleText(r))
	}
	return s
}

// differs says where the host is not as in s. After an edit by hand, edited, UFW's
// rule files and the kernel have that too, and the kernel has to be as the files say.
// With kept the host has the gate that belongs to it now, whatever s has.
func (s usState) differs(t *testing.T, h *gnHost, edited, kept bool) []string {
	t.Helper()
	now := h.state(t)
	var out []string
	for p, e := range s.files {
		if (!edited || !slices.Contains(userRuleFiles, p)) && !bytes.Equal(e.Data, now.files[p].Data) {
			out = append(out, p)
		}
	}
	if !slices.Equal(s.rules, now.rules) {
		out = append(out, fmt.Sprintf("%d rules for containers, not %d", len(now.rules), len(s.rules)))
	}
	diffs := deeKernelDiffs(s.loaded, now.loaded)
	if edited {
		diffs = nil
		if st, err := h.fw().status(t.Context(), h.env()); err != nil || !st.InSync {
			out = append(out, fmt.Sprintf("out of sync: %+v, %v", st.OutOfSync, err))
		}
		if a, b := deeOwnedChains(&deeHost{e2eHost: &e2eHost{loaded: s.loaded}}), deeOwnedChains(h.deeHost); !slices.Equal(a, b) {
			out = append(out, fmt.Sprintf("the chains %q, not %q", b, a))
		}
	}
	for _, d := range diffs {
		out = append(out, "in the kernel "+chainDiffText(d))
	}
	if kept {
		s.gate, s.unit, s.starts, s.loaded.NFT = h.gate(t), gateUnitText, true, withGateText(s.loaded.NFT, []byte(h.gate(t)))
	}
	if s.gate != now.gate || s.unit != now.unit || s.starts != now.starts || gateHash(s.loaded.NFT) != gateHash(now.loaded.NFT) {
		out = append(out, fmt.Sprintf("the gate: file %t, unit %t, on %t, table %t", now.gate != "", now.unit != "", now.starts, gateIsLoaded(now.loaded.NFT)))
	}
	if s.docker != now.docker {
		out = append(out, now.docker+", not "+s.docker)
	}
	return out
}

// usMoved switches the Docker of h, which uses iptables, to nftables as it goes on a
// running host: its own iptables rules go, but for DOCKER-USER and the jump to it.
func (h *gnHost) usMoved(t *testing.T) {
	t.Helper()
	web := h.deeAddr(t, "web").String()
	h.ip = strings.NewReplacer("172.17.0.2 ", web+" ", "172.17.0.2:", web+":").Replace(h.ip)
	h.toNFT(t)
	gone := func(chain string) bool { return strings.HasPrefix(chain, "DOCKER") && chain != "DOCKER-USER" }
	for _, rs := range []**netfilter.Ruleset{&h.loaded.V4, &h.loaded.V6} {
		tables := deeModel(*rs)
		for i := range tables {
			tb := &tables[i]
			tb.chains = slices.DeleteFunc(tb.chains, func(c deeChain) bool { return gone(c.name) })
			for j := range tb.chains {
				tb.chains[j].rules = slices.DeleteFunc(tb.chains[j].rules, func(rule string) bool {
					f := strings.Fields(rule)
					at := slices.IndexFunc(f, func(w string) bool { return w == "-j" || w == "-g" })
					return at >= 0 && gone(f[at+1]) || (tb.name == "nat" || tb.name == "raw") && (strings.Contains(rule, "docker0") || strings.Contains(rule, "br-") || strings.Contains(rule, "172.1"))
				})
			}
		}
		next, err := deeBuild(tables)
		if err != nil {
			t.Fatal(err)
		}
		*rs = next
	}
}

// reboot starts a host again whose Docker uses nftables: UFW loads its files, the
// unit the gate and Docker its own tables.
func (h *gnHost) reboot(t *testing.T) {
	t.Helper()
	var empty strings.Builder
	for table, chains := range map[string]string{"filter": "INPUT FORWARD OUTPUT", "nat": "PREROUTING INPUT OUTPUT POSTROUTING", "mangle": "PREROUTING INPUT FORWARD OUTPUT POSTROUTING", "raw": "PREROUTING OUTPUT", "security": "INPUT FORWARD OUTPUT"} {
		empty.WriteString("*" + table + "\n")
		for _, c := range strings.Fields(chains) {
			empty.WriteString(":" + c + " ACCEPT [0:0]\n")
		}
		empty.WriteString("COMMIT\n")
	}
	h.loaded = fwstate.Loaded{Variant: "nft", V4: fhParse(t, empty.String()), V6: fhParse(t, empty.String())}
	if cfg := h.config(); cfg.Enabled {
		next, err := predict.Predict(cfg, h.loaded, fwstate.TransEnable)
		if err != nil {
			t.Fatal(err)
		}
		h.loaded = next
	}
	gate := ""
	if h.fw().regular(gateWants) == nil && h.read(t, gateUnit) != "" {
		gate = h.read(t, gatePath)
	}
	h.load(t, h.ip, h.ip6, gate)
}

const (
	usDenied  = "a denied source"
	usUnruled = "a port without a rule"
	usAllowed = "an allowed source"
	usOut     = "a container's connection out"
	usSSH     = "SSH"
)

// reaches reports whether the rules that are loaded let a new connection from src to a
// TCP port of the host pass, which Docker may send on to a container.
func (h *gnHost) reaches(t *testing.T, src string, port uint16) bool {
	t.Helper()
	return h.pass4(fwstate.Packet{Family: fwstate.V4, Path: "input", InIface: "eth0", Src: netip.MustParseAddr(src), Dst: netip.MustParseAddr("192.0.2.1"),
		SrcPort: 50000, DstPort: port, Proto: "tcp", CtState: "NEW"})
}

func (h *gnHost) pass4(p fwstate.Packet) bool {
	return eval.Evaluate(h.loaded.Evaluated(fwstate.V4, true), p, func(p fwstate.Packet) (string, string, error) {
		for _, n := range h.docker.networks {
			for _, c := range n.IPAM.Config {
				if c.Subnet.Contains(p.Dst) {
					return "forward", deeBridge(n), nil
				}
			}
		}
		return "input", "", nil
	}).Verdict == fwstate.Accept
}

// lets says for each of the connections above whether it passes. Port 8080 of the
// container web has a rule, 9090 has none.
func (h *gnHost) lets(t *testing.T) map[string]bool {
	t.Helper()
	return map[string]bool{
		usDenied: h.reaches(t, "203.0.113.50", 8080), usUnruled: h.reaches(t, "198.51.100.9", 9090),
		usAllowed: h.reaches(t, "198.51.100.9", 8080), usSSH: h.reaches(t, "203.0.113.7", 22),
		usOut: h.pass4(fwstate.Packet{Family: fwstate.V4, Path: "forward", InIface: "docker0", OutIface: "eth0", Src: h.deeAddr(t, "web"), Dst: netip.MustParseAddr("198.51.100.1"),
			SrcPort: 40000, DstPort: 443, Proto: "tcp", CtState: "NEW"}),
	}
}

const usDeny = `{"binding":` + deeBinding + `,"from":"203.0.113.0/24"}`

// usIPTables is a host on iptables with the integration on, on which web's port is
// allowed for all but one range.
func usIPTables(t *testing.T) *gnHost {
	t.Helper()
	h := gnOnIPTables(t)
	for _, c := range [][2]string{{gsAllow, `{"binding":` + deeBinding + `}`}, {"firewall.container.deny", usDeny}} {
		deeConfirm(t, h.engine(t), c[0], c[1])
		h.clock.Advance(time.Minute)
	}
	return h
}

// usReset is that host after "ufw reset": UFW is off and has its own files again, and the
// kernel still holds the chains of the Docker block.
func usReset(t *testing.T) *gnHost {
	t.Helper()
	h := usIPTables(t)
	h.byHand(t, "disable")
	for _, p := range []string{"etc/ufw/after.rules", "etc/ufw/after6.rules", "etc/ufw/user.rules", "etc/ufw/user6.rules"} {
		h.write("/"+p, deeFile(t, "files/"+p))
	}
	return h
}

// usSwitched is that host with its Docker on nftables, before Darkpanel has done
// anything about it.
func usSwitched(t *testing.T) *gnHost {
	t.Helper()
	h := usIPTables(t)
	h.usMoved(t)
	return h
}

// usMany are n rules for the container web, for sources of both families.
func usMany(n int) []dockerfw.ContainerRule {
	var rows []dockerfw.ContainerRule
	for i := range n {
		from := netip.PrefixFrom(netip.AddrFrom4([4]byte{198, 51, byte(i >> 8), byte(i)}), 32)
		if i%2 == 1 {
			a := netip.MustParseAddr("2001:db8:5::").As16()
			a[14], a[15] = byte(i>>8), byte(i)
			from = netip.PrefixFrom(netip.AddrFrom16(a), 128)
		}
		rows = append(rows, dockerfw.ContainerRule{ID: fmt.Sprintf("01J%023d", i), Kind: dockerfw.Allow, Binding: dockerfw.Binding{Selector: "web", HostPort: 8080, Proto: "tcp"}, From: from})
	}
	return rows
}

type usCase struct {
	name   string
	host   func(t *testing.T) *gnHost
	action string
	input  string // %s is the newest snapshot
	keeps  bool   // the undo leaves the host the gate that belongs to it, which it did not have before
}

func usCases() []usCase {
	allowed := func(host func(*testing.T) *gnHost) func(*testing.T) *gnHost {
		return func(t *testing.T) *gnHost { h := host(t); h.byHand(t, "default allow routed"); return h }
	}
	after := func(host func(*testing.T) *gnHost, action, input string) func(*testing.T) *gnHost {
		return func(t *testing.T) *gnHost {
			h := host(t)
			deeConfirm(t, h.engine(t), action, input)
			h.clock.Advance(time.Minute)
			return h
		}
	}
	stopped := func(host func(*testing.T) *gnHost) func(*testing.T) *gnHost {
		return func(t *testing.T) *gnHost { h := host(t); h.byHand(t, "disable"); return h }
	}
	many := func(t *testing.T) *gnHost {
		h := gnOnIPTables(t)
		h.deePublishV6(t)
		h.store(t, dockerConfig{Enabled: true, Settings: dockerfw.DefaultSettings()}, usMany(30)...)
		return h
	}
	logging := func(t *testing.T) *gnHost { return after(usIPTables, "firewall.logging.set", `{"level":"high"}`)(t) }
	enabled := func(t *testing.T) *gnHost { h := usReset(t); h.byHand(t, "--force enable"); return h }
	const old = `{"manual":true,"id":"%s"}`
	return []usCase{
		{"iptables, disable after ufw disable", stopped(usIPTables), rdOff, `{}`, false},
		{"iptables, disable after ufw reset", usReset, rdOff, `{}`, false},
		{"iptables, UFW on after ufw reset", usReset, gsOn, `{}`, false},
		{"iptables, disable after ufw reset and enable", enabled, rdOff, `{}`, false},
		{"iptables, UFW off after ufw reset and enable", enabled, gsOff, `{}`, false},
		{"iptables, enable", func(t *testing.T) *gnHost {
			h := &gnHost{nbHost: &nbHost{deeHost: deeNewHost(t)}}
			h.write(nftPath, nil)
			return h
		}, pkOn, `{}`, false},
		{"iptables, disable", usIPTables, rdOff, `{}`, false},
		{"iptables, UFW off", usIPTables, gsOff, `{}`, false},
		{"iptables, UFW on after ufw disable", stopped(usIPTables), gsOn, `{}`, false},
		{"iptables, UFW on", after(usIPTables, gsOff, `{}`), gsOn, `{}`, false},
		{"iptables, an old snapshot", logging, gsRestore, old, false},
		{"iptables, an old snapshot with other sources", after(usIPTables, "firewall.docker.set-sources", `{"privateSources":["198.51.100.0/24"]}`), gsRestore, old, false},
		{"iptables, other sources", usIPTables, "firewall.docker.set-sources", `{"privateSources":["198.51.100.0/24"]}`, false},
		{"iptables, many rules", many, gnApply, gnNoOps, false},
		{"enable, allow before", rdAllow, pkOn, `{}`, false},
		{"disable, allow before", after(rdAllow, pkOn, `{}`), rdOff, `{}`, false},
		{"to nftables", usSwitched, gnApply, gnNoOps, true},
		{"to nftables by a person, allow before", allowed(usSwitched), pkRepair, `{}`, true},
		{"back to iptables", func(t *testing.T) *gnHost { h := after(gnSwitched, gnApply, gnNoOps)(t); h.toIPTables(); return h }, gnApply, gnNoOps, false},
		{"another rule", gnOn, gsAllow, gsSix, false},
		{"UFW on", after(gnOn, gsOff, `{}`), gsOn, `{}`, false},
		{"UFW on after a switch and ufw disable", stopped(usSwitched), gsOn, `{}`, false},
		{"an old snapshot after a switch", func(t *testing.T) *gnHost { h := logging(t); h.usMoved(t); return h }, gsRestore, old, true},
		{"the gate alone after a flush", func(t *testing.T) *gnHost { h := gnOn(t); h.load(t, h.ip, h.ip6, ""); return h }, pkRepair, `{"gateOnly":true}`, true},
	}
}

// clone is a host of its own in the state of h, until away is called.
func (h *gnHost) clone(t *testing.T) (c *gnHost, away func()) {
	t.Helper()
	dir, err := os.MkdirTemp("", "us")
	if err != nil {
		t.Fatal(err)
	}
	root, path := filepath.Join(dir, "root"), filepath.Join(dir, "agent.db")
	if err := os.CopyFS(root, os.DirFS(h.root)); err != nil {
		t.Fatal(err)
	}
	if _, err := h.db.Writer().Exec("VACUUM INTO ?", path); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	e, d, n, g := *h.e2eHost, *h.deeHost, *h.nbHost, *h
	e.root, e.db, e.ran, e.sysctl, e.clock = root, db, nil, maps.Clone(h.sysctl), coretest.NewFakeClock(h.clock.Now())
	d.e2eHost, n.deeHost, g.nbHost, g.log = &e, &d, &n, nil
	return &g, func() { _, _ = g.db.Close(), os.RemoveAll(dir) }
}

const (
	usMake  = "making it"
	usDown  = "making it when the host goes down"
	usWhole = "undoing it as a whole"
	usSteps = "undoing it step by step"
)

// TestAgentStops: an agent that ends at any write of a change, or of its undo, leaves
// a change that the next agent undoes, with the host as it was before. Where Docker uses
// nftables that is so as well when the whole host goes down and starts anew: nothing
// passes then that would not have after such a start before the change.
func TestAgentStops(t *testing.T) {
	for _, c := range usCases() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			host := c.host(t)
			input := c.input
			if strings.Contains(input, "%s") {
				input = fmt.Sprintf(input, host.newest(t))
			}
			// run makes the change with an agent that ends at write at of what mode
			// says, or not at all, and has the next one end it.
			run := func(mode string, at int, after bool, before int) []string {
				h, away := host.clone(t)
				defer away()
				was, a := h.state(t), usStart(h, -1, after)
				var passed map[string]bool
				if mode == usDown {
					up, gone := host.clone(t)
					up.reboot(t)
					was, passed = up.state(t), up.lets(t)
					gone()
				}
				if at >= 0 {
					a.at = before + at
				}
				eng := a.engine(t)
				defer eng.Close()
				err := a.change(eng, c.action, input)
				made := len(a.names)
				if mode == usWhole || mode == usSteps {
					if err != nil {
						t.Fatalf("%v\n%s", err, a.log.String())
					}
					switch {
					case mode == usSteps && c.action == gsRestore:
						// It writes the files of UFW's rules itself.
						const edited = "/etc/ufw/before.rules"
						was.files[edited] = core.RestoreEntry{Data: append(slices.Clone(was.files[edited].Data), "# edited\n"...)}
						h.write(edited, was.files[edited].Data)
					case mode == usSteps:
						h.byHand(t, "allow in proto tcp from any to any port 8099")
					}
					h.clock.Advance(11 * time.Second)
				}
				eng.Close()
				if a.ended != (at >= 0) {
					t.Fatalf("%s, at write %d: the agent has ended: %t", mode, at, a.ended)
				}
				var state, msg string
				if mode == usDown {
					h.reboot(t)
				}
				if a.ended {
					state, msg = h.restart(t)
				} else {
					state, msg = h.ended(t)
				}
				if mode == usDown {
					// The undo also loads the rules of iptables that went with the start.
					was.loaded.V4, was.loaded.V6 = h.loaded.V4, h.loaded.V6
					for name, passes := range h.lets(t) {
						if passes && !passed[name] || !passes && name == usSSH {
							t.Errorf("%s, at write %d, %s: %s passes: %t, before: %t", mode, at, a.names[len(a.names)-1], name, passes, passed[name])
						}
					}
				}
				// Writing the file that is there already is no change yet.
				kept := c.keeps && (mode != usMake && mode != usDown || at > 0 || was.gate == "")
				if d := was.differs(t, h, mode == usSteps, kept); state != core.StateReverted || len(d) > 0 {
					t.Errorf("%s, at write %d, %s: the change ends %s and the host differs in %q: %s\n%s", mode, at, a.names[len(a.names)-1], state, d, msg, a.log.String())
				}
				return a.names[made:]
			}
			undone := map[string][]string{}
			for _, mode := range []string{usWhole, usSteps} {
				undone[mode] = run(mode, -1, false, 0)
			}
			if t.Failed() {
				return
			}
			h, away := host.clone(t)
			defer away()
			a := usStart(h, -1, false)
			eng := a.engine(t)
			if err := a.change(eng, c.action, input); err != nil {
				t.Fatal(err)
			}
			eng.Close()
			sysctl := func(names []string, i int) bool {
				return i >= 0 && i < len(names) && strings.HasPrefix(names[i], "sysctl ")
			}
			for i := range a.names {
				// The sysctl values are alike: the first of them stands for all.
				if !sysctl(a.names, i) || !sysctl(a.names, i-1) {
					run(usMake, i, true, 0)
					if dockerOnNFT(host.loaded) {
						run(usDown, i, true, 0)
					}
				}
			}
			for mode, names := range undone {
				for i := range names {
					// Before a write the host is as behind the last one, but not the journal.
					if !sysctl(names, i) || !sysctl(names, i-1) {
						run(mode, i, i == len(names)-1, len(a.names))
					}
				}
			}
		})
	}
}

// TestUndoBesideAPersonsRules: UFW does not load a block that the kernel alone held, or
// that stayed when UFW went off by hand. An undo that ends at any write brings all of it
// back, for both families, and keeps a rule that somebody has added to DOCKER-USER.
func TestUndoBesideAPersonsRules(t *testing.T) {
	const late = "-A DOCKER-USER -s 203.0.113.77/32 -j RETURN"
	off := func(t *testing.T) *gnHost { h := usIPTables(t); h.byHand(t, "disable"); return h }
	for _, c := range []usCase{
		{"disable after ufw disable", off, rdOff, `{}`, false},
		{"disable after ufw reset", usReset, rdOff, `{}`, false},
		{"repair after ufw reset", usReset, pkRepair, `{}`, false},
		{"enable after ufw disable", off, gsOn, `{}`, false},
		{"enable after a disable through Darkpanel", func(t *testing.T) *gnHost {
			h := usIPTables(t)
			deeConfirm(t, h.engine(t), gsOff, `{}`)
			h.clock.Advance(time.Second) // ended takes the newest change by its id
			return h
		}, gsOn, `{}`, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			host := c.host(t)
			chains, passed := deeOwnedChains(host.deeHost), host.lets(t)
			run := func(at int) (writes int) {
				h, away := host.clone(t)
				defer away()
				a := usStart(h, -1, false)
				eng := a.engine(t)
				defer eng.Close()
				if err := a.change(eng, c.action, c.input); err != nil {
					t.Fatal(err)
				}
				made := len(a.names)
				if at >= 0 {
					a.at, a.after = made+at, true
				}
				h.byHand(t, "allow in proto tcp from any to any port 8099")
				h.addForeign(t, "-I"+late[2:])
				h.clock.Advance(11 * time.Second)
				eng.Close()
				if a.ended {
					h.restart(t)
				} else {
					h.ended(t)
				}
				when := "whole"
				if at >= 0 {
					when = a.names[len(a.names)-1]
				}
				if got := deeTexts(h.deeHost, fwstate.V4, "DOCKER-USER"); !slices.Contains(got, late) {
					t.Errorf("the undo that ends at %d, %s: DOCKER-USER is %q, want the added rule kept", at, when, got)
				}
				if got := deeOwnedChains(h.deeHost); !slices.Equal(got, chains) {
					t.Errorf("the undo that ends at %d, %s: the chains are %q, want %q", at, when, got, chains)
				}
				for what, passes := range h.lets(t) {
					if passes != passed[what] {
						t.Errorf("the undo that ends at %d, %s: %s passes: %t, before: %t", at, when, what, passes, passed[what])
					}
				}
				return len(a.names) - made
			}
			for at := range run(-1) {
				run(at)
			}
		})
	}
}

// TestUndoneDisabledUFW: "ufw disable" by hand leaves the Docker block in the kernel,
// where it keeps published ports closed. Turning UFW on through Darkpanel and not
// confirming it leaves that as it was, also for a snapshot of the last release.
func TestUndoneDisabledUFW(t *testing.T) {
	for _, switched := range []bool{false, true} {
		for _, steps := range []bool{false, true} {
			for _, older := range []bool{false, true} {
				when := fmt.Sprintf("Docker on nftables %t, step by step %t, a snapshot of an older agent %t", switched, steps, older)
				h := usIPTables(t)
				if switched {
					h.usMoved(t)
				}
				h.byHand(t, "disable")
				before := h.state(t)
				if got := h.lets(t); got[usDenied] || got[usUnruled] {
					t.Fatalf("%s: after ufw disable passes %v", when, got)
				}
				h.expire(t, gsOn, `{}`, func() {
					if steps {
						h.byHand(t, "allow in proto tcp from any to any port 8099")
					}
					if older {
						h.asReleased(t)
					}
				})
				if got := h.lets(t); got[usDenied] || got[usUnruled] || !got[usSSH] {
					t.Errorf("%s: undone passes %v", when, got)
				}
				if d := before.differs(t, h, steps, false); len(d) > 0 {
					t.Errorf("%s: undone it differs in %q", when, d)
				}
			}
		}
	}

	// An agent of the last release has taken the block away in its undo, stopped UFW and
	// ended there.
	h := usIPTables(t)
	h.byHand(t, "disable")
	before := h.state(t)
	h.expire(t, gsOn, `{}`, func() {
		h.asReleased(t)
		if err := beginRestore(t.Context(), h.db, h.newest(t), fwstate.TransDisable, h.clock.Now()); err != nil {
			t.Fatal(err)
		}
		for _, family := range preserveFamilies {
			if res := h.restore(family, dockerfw.CleanupInput(familyRules(h.loaded, family))); res.ExitCode != 0 {
				t.Fatal(string(res.Stderr))
			}
		}
		h.byHand(t, "disable")
		if got := h.lets(t); !got[usDenied] {
			t.Fatal("the block is still there")
		}
	})
	if d := before.differs(t, h, false, false); len(d) > 0 {
		t.Errorf("an undo of the last release, finished: it differs in %q", d)
	}

	// UFW was turned off through Darkpanel, so nothing of the block is there. After a
	// start of the host with UFW off by hand it is in the files alone.
	for name, off := range map[string]func(h *gnHost){
		"off through Darkpanel": func(h *gnHost) { deeConfirm(t, h.engine(t), gsOff, `{}`) },
		"off by hand, and the host started anew": func(h *gnHost) {
			h.byHand(t, "disable")
			for _, family := range preserveFamilies {
				input := string(dockerfw.CleanupInput(familyRules(h.loaded, family)))
				if family == fwstate.V4 {
					// UFW could not delete this one while the block led to it.
					input = strings.Replace(input, "COMMIT", "-X ufw-user-forward\nCOMMIT", 1)
				}
				if res := h.restore(family, []byte(input)); res.ExitCode != 0 {
					t.Fatal(string(res.Stderr))
				}
			}
		},
	} {
		h := usIPTables(t)
		off(h)
		before := h.state(t)
		h.expire(t, gsOn, `{}`, func() {})
		if d := before.differs(t, h, false, false); len(d) > 0 {
			t.Errorf("%s: turning it on undone differs in %q", name, d)
		}
	}
}

// asReleased takes out of the snapshots what an agent of the last release does not
// write.
func (h *gnHost) asReleased(t *testing.T) {
	t.Helper()
	const q = `UPDATE firewall_snapshots SET state = json_remove(state, '$.noBlock', '$.gate', '$.pinned', '$.routedBefore'),
		post_hashes = json_remove(post_hashes, '$."` + gatePath + `"', '$."` + gateUnit + `"')`
	if _, err := h.db.Writer().Exec(q); err != nil {
		t.Fatal(err)
	}
}

// TestAllowedStaysConnected: what is allowed before a change and after it stays so
// behind every write of the change and of its undo, and nothing that is closed before
// and after opens.
func TestAllowedStaysConnected(t *testing.T) {
	for _, c := range usCases() {
		if !slices.Contains([]string{"enable, allow before", "disable, allow before", "to nftables", "to nftables by a person, allow before", "back to iptables", "an old snapshot after a switch", "another rule"}, c.name) {
			continue
		}
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h := c.host(t)
			input := c.input
			if strings.Contains(input, "%s") {
				input = fmt.Sprintf(input, h.newest(t))
			}
			type moment struct {
				write string
				lets  map[string]bool
			}
			a := usStart(h, -1, false)
			seen := []moment{{"the start", h.lets(t)}}
			a.each = func(name string) { seen = append(seen, moment{name, h.lets(t)}) }
			eng := a.engine(t)
			defer eng.Close()
			if err := a.change(eng, c.action, input); err != nil {
				t.Fatal(err)
			}
			made := len(seen) - 1
			h.clock.Advance(11 * time.Second)
			for i, when := range []string{"making it", "undoing it"} {
				moments := [][]moment{seen[:made+1], seen[made:]}[i]
				first, last := moments[0].lets, moments[len(moments)-1].lets
				for _, m := range moments {
					for name, passes := range m.lets {
						if first[name] == last[name] && passes != first[name] {
							t.Errorf("%s, behind %q: %s passes: %t, before and after: %t", when, m.write, name, passes, first[name])
						}
					}
				}
			}
		})
	}
}
