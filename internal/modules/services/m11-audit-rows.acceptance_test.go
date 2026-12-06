package services_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/services"
	"github.com/darkraise/darkpanel/internal/platform"
)

// arJournalctl stands in for journalctl: it prints every entry it holds,
// whatever the arguments, and with --follow then waits for ctx.
type arJournalctl struct {
	entries []map[string]any
}

func (f *arJournalctl) Run(_ context.Context, cmd core.Cmd) (core.CmdResult, error) {
	if cmd.Path != platform.JournalctlPath {
		return core.CmdResult{}, fmt.Errorf("unexpected run %s", cmd.Path)
	}
	return core.CmdResult{ExitCode: 1}, nil
}

func (f *arJournalctl) Stream(ctx context.Context, path string, args []string, onLine func([]byte) error) error {
	if path != platform.JournalctlPath {
		return fmt.Errorf("unexpected stream %s", path)
	}
	for _, e := range f.entries {
		line, _ := json.Marshal(e)
		if err := onLine(line); err != nil {
			return err
		}
	}
	if slices.Contains(args, "--follow") {
		<-ctx.Done()
		return ctx.Err()
	}
	return nil
}

func (*arJournalctl) Pipe(context.Context, core.Cmd, io.Reader, io.Writer) error {
	return errors.New("arJournalctl: Pipe is not faked")
}

func arEntry(i int, unit string) map[string]any {
	return map[string]any{
		"__CURSOR":              fmt.Sprintf("s=0a1b;i=%x;b=2c3d;m=%x;t=%x;x=4e5f", i, i, i),
		"__REALTIME_TIMESTAMP":  fmt.Sprint(1764000000000000 + int64(i)),
		"__MONOTONIC_TIMESTAMP": "12345",
		"_BOOT_ID":              "0123456789abcdef",
		"PRIORITY":              "6",
		"_SYSTEMD_UNIT":         unit,
		"_PID":                  "4242",
		"MESSAGE":               "message of " + unit,
	}
}

var arOwnUnits = []string{
	"darkpanel-agent.service", "darkpanel-controller.service", "darkpanel-update-recover.service",
	"darkpanel-rollback.service", "darkpanel-task-sync.service",
}

const arJobUnit = "darkpanel-job-backup.service"

func arEnv() (core.Env, func(p core.Principal) core.Env) {
	var all []map[string]any
	for i, u := range append(slices.Clone(arOwnUnits), arJobUnit, "nginx.service") {
		all = append(all, arEntry(i+1, u))
	}
	f := &arJournalctl{entries: all}
	return core.Env{Exec: f}, func(p core.Principal) core.Env { return core.Env{Exec: f, Principal: p} }
}

var (
	arAdmin  = core.Principal{Actor: "user:admin", UserID: "admin", Scope: core.ScopeAdmin}
	arRead   = core.Principal{Actor: "user:r", UserID: "r", Access: core.Access{All: core.ScopeRead}}
	arOperat = core.Principal{Actor: "user:o", UserID: "o", Access: core.Access{All: core.ScopeOperate}}
)

func arQuery(t *testing.T, env core.Env, in services.JournalQuery) (services.JournalPage, error) {
	t.Helper()
	var def core.ActionDef
	for _, a := range services.Module().Manifest().Actions {
		if a.Spec.Name == "services.journal.query" {
			def = a
		}
	}
	raw, _ := json.Marshal(in)
	out, err := def.Handler.Read(context.Background(), env, raw)
	if err != nil {
		return services.JournalPage{}, err
	}
	var page services.JournalPage
	b, _ := json.Marshal(out)
	if err := json.Unmarshal(b, &page); err != nil {
		t.Fatal(err)
	}
	return page, nil
}

func arFollow(t *testing.T, env core.Env, in services.JournalFollow) (units []string, err error) {
	t.Helper()
	var def core.StreamDef
	for _, s := range services.Module().(core.Streamer).Streams() {
		if s.Name == "journal-follow" {
			def = s
		}
	}
	raw, _ := json.Marshal(in)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var mu sync.Mutex
	done := make(chan error, 1)
	go func() {
		done <- def.Run(ctx, env, raw, func(e any) error {
			b, _ := json.Marshal(e)
			var en services.Entry
			_ = json.Unmarshal(b, &en)
			mu.Lock()
			units = append(units, strings.TrimPrefix(en.Message, "message of "))
			mu.Unlock()
			return nil
		})
	}()
	select {
	case err = <-done:
		return units, err
	case <-time.After(400 * time.Millisecond):
	}
	cancel()
	<-done //nolint:errcheck // the follow ends with the cancel's error
	mu.Lock()
	defer mu.Unlock()
	return slices.Clone(units), nil
}

func arUnitsOf(page services.JournalPage) []string {
	var out []string
	for _, e := range page.Entries {
		out = append(out, strings.TrimPrefix(e.Message, "message of "))
	}
	return out
}

func TestA25_BelowAdminOwnUnitsAreRefusedAndHiddenFromAnUnfilteredRead(t *testing.T) {
	_, envFor := arEnv()
	for _, p := range []core.Principal{arRead, arOperat} {
		for _, unit := range arOwnUnits {
			if _, err := arQuery(t, envFor(p), services.JournalQuery{Unit: unit}); errcode.From(err).Code != errcode.Forbidden {
				t.Errorf("%s query of %s: %v; want auth.forbidden", p.Actor, unit, err)
			}
			if _, err := arFollow(t, envFor(p), services.JournalFollow{Unit: unit}); errcode.From(err).Code != errcode.Forbidden {
				t.Errorf("%s follow of %s: %v; want auth.forbidden", p.Actor, unit, err)
			}
		}
		page, err := arQuery(t, envFor(p), services.JournalQuery{})
		if err != nil {
			t.Fatal(err)
		}
		got := arUnitsOf(page)
		for _, own := range arOwnUnits {
			if slices.Contains(got, own) {
				t.Errorf("%s: the unfiltered query returned an entry of %s", p.Actor, own)
			}
		}
		if !slices.Contains(got, "nginx.service") || !slices.Contains(got, arJobUnit) {
			t.Errorf("%s: the unfiltered query returned %v; want nginx and the job unit", p.Actor, got)
		}
		followed, err := arFollow(t, envFor(p), services.JournalFollow{})
		if err != nil {
			t.Fatal(err)
		}
		for _, own := range arOwnUnits {
			if slices.Contains(followed, own) {
				t.Errorf("%s: the unfiltered follow emitted an entry of %s", p.Actor, own)
			}
		}
		if !slices.Contains(followed, arJobUnit) {
			t.Errorf("%s: the unfiltered follow emitted %v; want the job unit's entry", p.Actor, followed)
		}
		if _, err := arQuery(t, envFor(p), services.JournalQuery{Unit: arJobUnit}); err != nil {
			t.Errorf("%s: a query naming %s: %v; want it readable", p.Actor, arJobUnit, err)
		}
		if _, err := arFollow(t, envFor(p), services.JournalFollow{Unit: arJobUnit}); err != nil {
			t.Errorf("%s: a follow naming %s: %v; want it readable", p.Actor, arJobUnit, err)
		}
	}
}

func TestA25_AnAdminSeesEveryUnit(t *testing.T) {
	_, envFor := arEnv()
	page, err := arQuery(t, envFor(arAdmin), services.JournalQuery{})
	if err != nil {
		t.Fatal(err)
	}
	got := arUnitsOf(page)
	for _, own := range arOwnUnits {
		if !slices.Contains(got, own) {
			t.Errorf("an admin's unfiltered query lacks %s: %v", own, got)
		}
	}
	for _, unit := range arOwnUnits {
		if _, err := arQuery(t, envFor(arAdmin), services.JournalQuery{Unit: unit}); err != nil {
			t.Errorf("an admin's query of %s: %v", unit, err)
		}
	}
}

func arInFlight(h *host, action, state string) {
	h.t.Helper()
	at := time.Now().UTC().Format(time.RFC3339Nano)
	id := "qa-" + action + "-" + state
	if _, err := h.db.Writer().Exec(`INSERT INTO core_plans (id, host_id, action, version, actor, input_hash, state_hash,
		diff_json, guards_json, confirmation, created_at, expires_at) VALUES (?, 'h1', ?, 1, 'user:admin', '', '', '[]', '[]', '', ?, ?)`,
		"p-"+id, action, at, at); err != nil {
		h.t.Fatal(err)
	}
	if _, err := h.db.Writer().Exec(`INSERT INTO core_changes (id, plan_id, host_id, action, version, class, compensated_by,
		actor, state, input_json, created_at, updated_at) VALUES (?, ?, 'h1', ?, 1, 'compensable', '', 'user:admin', ?, '{}', ?, ?)`,
		id, "p-"+id, action, state, at, at); err != nil {
		h.t.Fatal(err)
	}
}

func TestA23_AnAdminsPlanOnAManagedUnitCarriesTheModuleChangeGuard(t *testing.T) {
	for _, c := range []struct{ unit, module string }{
		{"ufw.service", "firewall"}, {"docker.service", "docker"}, {"fail2ban.service", "fail2ban"}, {"tailscaled.service", "tailscale"},
	} {
		for _, state := range []string{"", core.StateApplying, core.StateAwaitingConfirmation} {
			t.Run(c.unit+"/"+state, func(t *testing.T) {
				h := newHost(t, mk(c.unit))
				if state != "" {
					arInFlight(h, c.module+".something.set", state)
				}
				out, err := h.plan("restart", admin, c.unit)
				if err != nil {
					t.Fatalf("an admin's plan of restart %s: %v", c.unit, err)
				}
				i := slices.IndexFunc(out.Guards, func(g core.Guard) bool { return g.ID == "services.module_change" })
				if i < 0 {
					t.Fatalf("guards %+v hold no services.module_change", out.Guards)
				}
				g := out.Guards[i]
				if want := state == ""; g.OK != want {
					t.Errorf("guard ok = %v with change %q in flight, want %v", g.OK, state, want)
				}
				if !strings.Contains(g.Message, c.module) {
					t.Errorf("guard message %q does not name the managing module %s", g.Message, c.module)
				}
			})
		}
	}
}
