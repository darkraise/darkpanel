package firewall

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/platform/netfilter"
)

const (
	unClosed    = "UFW does not let routed traffic pass: Docker's published ports are closed, and containers have no connections. The command sudo ufw default allow routed gives them"
	unClosedYet = "the rules that UFW has left loaded do not let routed traffic pass: until the next start of the host Docker's published ports are closed"
	unDocker    = "Docker alone decides about its published ports while it uses iptables, and they are open to everyone"

	dunBlock = "# BEGIN DARKPANEL docker\n*filter\n:DOCKER-USER - [0:0]\n:darkpanel-docker-deny - [0:0]\n" +
		"-A DOCKER-USER -j RETURN\n-A darkpanel-docker-deny -j DROP\nCOMMIT\n# END DARKPANEL docker\n"
	dunOwned = "*filter\n:INPUT DROP [0:0]\n:FORWARD DROP [0:0]\n:OUTPUT ACCEPT [0:0]\n:ufw-user-input - [0:0]\n" +
		":DOCKER-USER - [0:0]\n:darkpanel-docker-deny - [0:0]\n" +
		"-A INPUT -j ufw-user-input\n-A ufw-user-input -p tcp -m tcp --dport 22 -j ACCEPT\n" +
		"-A DOCKER-USER -j RETURN\n-A darkpanel-docker-deny -j DROP\nCOMMIT\n"
	dunForeignOnly = "*filter\n:INPUT DROP [0:0]\n:FORWARD DROP [0:0]\n:OUTPUT ACCEPT [0:0]\n:DOCKER-USER - [0:0]\n" +
		"-A DOCKER-USER -s 192.0.2.0/24 -j DROP\n-A DOCKER-USER -j RETURN\nCOMMIT\n"
	dunForeign = "-A DOCKER-USER -s 192.0.2.0/24 -j DROP\n"
	dunCleanup = "-X darkpanel-docker-deny"
)

// dunHost is unSetup's host with iptables installed, the Docker block in
// both after files and the block's chains loaded; a restore program removes
// them. h.stdin holds every input a program received, in order: the
// cleanup's chain load is followed by the DOCKER-USER reload.
func dunHost(t *testing.T) (*fakeHost, module, core.Env, *bytes.Buffer) {
	t.Helper()
	h, m, env, log := unSetup(t)
	h.writeFile("/usr/sbin/iptables", []byte("#!/bin/sh\n"))
	h.writeFile("/etc/ufw/after.rules", []byte("*filter\n# after\nCOMMIT\n"+dunBlock))
	h.writeFile("/etc/ufw/after6.rules", []byte("*filter\n# after6\nCOMMIT\n"+dunBlock))
	h.loaded.V4, h.loaded.V6 = fhParse(t, dunOwned), fhParse(t, dunOwned)
	inputs := map[string][]byte{}
	h.onRun = func(h *fakeHost, cmd core.Cmd) core.CmdResult {
		inputs[cmd.Path] = append(inputs[cmd.Path], cmd.Stdin...)
		h.stdin[cmd.Path] = inputs[cmd.Path]
		if strings.HasSuffix(cmd.Path, "-restore") {
			h.loaded.V4, h.loaded.V6 = fhParse(t, fhSave), fhParse(t, fhSave)
		}
		return core.CmdResult{}
	}
	return h, m, env, log
}

// dunCleaned fails the test unless the cleanup ran: the block is out of
// both files, the chains were flushed and deleted, and none is loaded.
func dunCleaned(t *testing.T, h *fakeHost) {
	t.Helper()
	cfg := h.config()
	for _, p := range []string{"/etc/ufw/after.rules", "/etc/ufw/after6.rules"} {
		if strings.Contains(string(cfg.Files[p].Data), "DARKPANEL docker") {
			t.Errorf("%s still holds the block", p)
		}
	}
	if in := string(h.stdin["/usr/sbin/iptables-nft-restore"]); !strings.Contains(in, dunCleanup) {
		t.Errorf("iptables-nft-restore inputs %q, want the owned chains deleted (%s)", in, dunCleanup)
	}
	for _, tables := range [][]netfilter.Table{h.loaded.V4.Tables, h.loaded.V6.Tables} {
		for _, tb := range tables {
			if tb.Chain("darkpanel-docker-deny") != nil {
				t.Errorf("table %s still holds the chain darkpanel-docker-deny", tb.Name)
			}
		}
	}
}

// TestDunRunsCleanup: the owned-chain cleanup runs for every
// value of rules, after the rules work, and on a host without UFW.
func TestDunRunsCleanup(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name       string
		rules      string
		noUFW      bool
		wantDelete bool
	}{
		{name: "keep", rules: "keep"},
		{name: "remove", rules: "remove", wantDelete: true},
		{name: "baseline without a baseline snapshot", rules: "baseline"},
		{name: "remove without UFW", rules: "remove", noUFW: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, m, env, _ := dunHost(t)
			if c.noUFW {
				s := h.state()
				s.Enabled = false
				h.setState(s)
				pfRemove(t, h.root, ufwPath)
			}
			if err := m.Uninstall(ctx, env, false, map[string]string{"rules": c.rules}); err != nil {
				t.Fatal(err)
			}
			deleted := slices.ContainsFunc(unRan(h, 0), func(v string) bool { return strings.HasPrefix(v, "delete ") })
			if deleted != c.wantDelete {
				t.Errorf("ufw ran %q, want a rule delete: %v", unRan(h, 0), c.wantDelete)
			}
			if c.noUFW && len(unRan(h, 0)) > 0 {
				t.Errorf("ufw ran %q on a host without UFW", unRan(h, 0))
			}
			if c.wantDelete {
				del := slices.IndexFunc(h.calls, func(v string) bool { return strings.HasPrefix(v, "run /usr/sbin/ufw delete ") })
				clean := slices.IndexFunc(h.calls, func(v string) bool { return strings.HasPrefix(v, "run /usr/sbin/iptables-nft-restore -n") })
				if del < 0 || clean < del {
					t.Errorf("calls %q, want the rules deleted before the cleanup loads", h.calls)
				}
			}
			dunCleaned(t, h)
		})
	}
}

// TestDunNeedsDarkpanelState: foreign DOCKER-USER rules
// alone are no reason to run the cleanup, which would refuse them; the block
// in a file or a loaded owned chain is.
func TestDunNeedsDarkpanelState(t *testing.T) {
	ctx := context.Background()
	h, m, env, _ := dunHost(t)
	own4, own6 := h.config().Files["/etc/ufw/after.rules"], h.config().Files["/etc/ufw/after6.rules"]
	h.writeFile("/etc/ufw/after.rules", []byte("*filter\n# after\nCOMMIT\n"))
	h.writeFile("/etc/ufw/after6.rules", []byte("*filter\n# after6\nCOMMIT\n"))
	h.loaded.V4, h.loaded.V6 = fhParse(t, dunForeignOnly), fhParse(t, fhSave)
	n := len(h.calls)
	if err := m.Uninstall(ctx, env, false, map[string]string{"rules": "keep"}); err != nil || len(h.calls) != n {
		t.Errorf("uninstall = %v and ran %q, want nothing", err, h.calls[n:])
	}

	h.loaded.V4, h.loaded.V6 = fhParse(t, dunOwned), fhParse(t, dunOwned)
	h.writeFile("/etc/ufw/after.rules", own4.Data)
	h.writeFile("/etc/ufw/after6.rules", own6.Data)
	if err := m.Uninstall(ctx, env, false, map[string]string{"rules": "keep"}); err != nil {
		t.Fatal(err)
	}
	dunCleaned(t, h)
}

// TestDunCleanupRefused: a foreign rule in DOCKER-USER refuses
// the cleanup, which fails the uninstall after the rules were deleted.
func TestDunCleanupRefused(t *testing.T) {
	ctx := context.Background()
	h, m, env, _ := dunHost(t)
	h.loaded.V4 = fhParse(t, strings.Replace(dunOwned, "-A DOCKER-USER -j RETURN\n", "-A DOCKER-USER -j RETURN\n"+dunForeign, 1))
	err := m.Uninstall(ctx, env, false, map[string]string{"rules": "remove"})
	if errcode.From(err).Code != errcode.FirewallDockerUserInUse || !strings.Contains(err.Error(), "192.0.2.0/24") {
		t.Fatalf("uninstall = %v, want firewall.docker_user_in_use naming the foreign rule", err)
	}
	if !slices.Contains(unRan(h, 0), "delete allow in proto tcp from any to any port 22") {
		t.Errorf("ufw ran %q, want the Darkpanel rule deleted before the refusal", unRan(h, 0))
	}
}

// TestDunFinishesInterrupted: an intent that an earlier
// change left is repeated, and cleared, by the next uninstall.
func TestDunFinishesInterrupted(t *testing.T) {
	ctx := context.Background()
	h, m, env, _ := dunHost(t)
	if err := beginCleanup(ctx, h.db, "01J00000000000000000000C01", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := m.Uninstall(ctx, env, false, map[string]string{"rules": "keep"}); err != nil {
		t.Fatal(err)
	}
	if left, err := pendingCleanups(ctx, h.db); err != nil || !reflect.DeepEqual(left, []string(nil)) {
		t.Errorf("pending cleanups %v (%v), want none", left, err)
	}
	dunCleaned(t, h)
}

// TestUninstallGate: the uninstall takes the gate and UFW's line for its mark away,
// puts back the default for routed traffic that enabling had changed, for each value
// of rules and also without UFW's program, and says what published ports are then.
// It finds nothing the second time. On a host that is only prepared for nftables
// Docker's own iptables rules decide, and it says that.
func TestUninstallGate(t *testing.T) {
	for _, rules := range []string{rulesRemove, rulesKeep, rulesBaseline} {
		for _, tt := range []struct {
			prepared, allow, noUFW bool
			says, policy           string
			open                   bool // a published port without a rule, to a stranger
		}{{false, true, false, rdOpen, "ACCEPT", true}, {false, false, false, unClosed, "DROP", false}, {false, true, true, unClosedYet, "ACCEPT", false},
			{true, false, false, unDocker, "DROP", true}} {
			when := fmt.Sprintf("rules=%s, only prepared %t, allow before %t, without ufw %t", rules, tt.prepared, tt.allow, tt.noUFW)
			var h *gnHost
			switch {
			case tt.prepared:
				h = gnOnIPTables(t)
				h.write(pkFile, []byte(`{"firewall-backend": "nftables"}`))
				h.passes(t, when, rgApply)
				h.hasGate(t, when, true)
			case tt.allow:
				h = rdAllow(t)
			default:
				h = gnNewHost(t)
			}
			if !tt.prepared {
				deeConfirm(t, h.engine(t), pkOn, `{}`)
			}
			h.write("/usr/sbin/iptables", nil)
			if tt.noUFW {
				pfRemove(t, h.root, ufwPath)
			}
			var log bytes.Buffer
			env := h.env()
			env.Units, env.Log = nil, slog.New(slog.NewTextHandler(&log, nil))
			for run := range 2 {
				log.Reset()
				if err := (module{f: h.fw()}).Uninstall(t.Context(), env, false, map[string]string{"rules": rules}); err != nil {
					t.Fatalf("%s, run %d: %v", when, run+1, err)
				}
				says := tt.says
				if rules == rulesKeep && says == unClosed {
					// The rule that lets everybody in to what docker-proxy serves stays.
					says = strings.Replace(says, "are closed,", "are closed but for port 8080/tcp of docker-proxy over IPv6,", 1)
				}
				if got := strings.Contains(log.String(), "firewall: "+says); got != (run == 0) || strings.Contains(log.String(), "published ports") != got {
					t.Errorf("%s, run %d: the report is\n%s", when, run+1, log.String())
				}
				// The installer removes the units of all modules itself.
				for _, p := range []string{gateUnit, gateWants} {
					if err := os.Remove(filepath.Join(h.root, p)); err != nil && run == 0 {
						t.Fatal(err)
					}
				}
				h.hasGate(t, when, false)
				h.hasLine(t, when, false)
				for _, p := range cleanupFiles {
					if strings.Contains(h.read(t, p), "DARKPANEL") {
						t.Errorf("%s: %s still holds the block", when, p)
					}
				}
				if got := h.reaches(t, "198.51.100.9", 9090); tt.prepared && got != tt.open {
					t.Errorf("%s: a port without a rule is open: %t, want %t", when, got, tt.open)
				}
				if row, err := readDockerHost(t.Context(), h.db); err != nil || row != (dockerHost{}) || h.config().DefaultForward != tt.policy {
					t.Errorf("%s: the default for routed traffic is %s and the note %+v (%v), want %s and none", when, h.config().DefaultForward, row, err, tt.policy)
				}
			}
		}
	}
}

// TestUninstallOpenPorts: a rule of the admin's keeps ports open that UFW closes
// otherwise, and the report names them, as well as those of which it cannot be told.
func TestUninstallOpenPorts(t *testing.T) {
	const route, in6 = "route allow proto tcp from any to 172.30.0.2 port 80", "allow proto tcp from 2001:db8:5::/48 to any port 7004"
	for name, tt := range map[string]struct {
		byHand []string
		noUFW  bool
		unread bool
		says   string
	}{
		"a routed rule":                {[]string{route}, false, false, "are closed but for port 9090/tcp of 172.30.0.2, and containers"},
		"a rule for docker-proxy":      {[]string{in6}, false, false, "are closed but for port 7004/tcp of docker-proxy over IPv6, and containers"},
		"both, and UFW has gone":       {[]string{route, in6}, true, false, "are closed but for port 9090/tcp of 172.30.0.2, port 7004/tcp of docker-proxy over IPv6"},
		"a part of Docker's is unread": {nil, false, true, "are closed, but perhaps not port 9090/tcp of docker-proxy over IPv4 or others (not all of Docker's rules could be read), and containers"},
	} {
		h := gnNewHost(t)
		for _, args := range tt.byHand {
			h.byHand(t, args)
		}
		h.reload(t)
		deeConfirm(t, h.engine(t), pkOn, `{}`)
		if tt.unread {
			h.load(t, strings.Replace(h.ip, "tcp dport 9090 ", "tcp dport 9090 ip dscp cs1 ", 1), h.ip6, h.gate(t))
		}
		h.write("/usr/sbin/iptables", nil)
		if tt.noUFW {
			pfRemove(t, h.root, ufwPath)
		}
		var log bytes.Buffer
		env := h.env()
		env.Units, env.Log = nil, slog.New(slog.NewTextHandler(&log, nil))
		if err := (module{f: h.fw()}).Uninstall(t.Context(), env, false, map[string]string{"rules": rulesRemove}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !strings.Contains(log.String(), tt.says) {
			t.Errorf("%s: the report is\n%s\nwant %q", name, log.String(), tt.says)
		}
	}
}
