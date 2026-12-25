package firewall

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/modules/firewall/model"
	"github.com/darkraise/darkpanel/internal/modules/firewall/predict"
)

// TestManyRules: when a change of Docker's backend adds or deletes many rules for
// containers, they go into UFW's files at once and are loaded once for each family.
// ufw waits meanwhile, so a rule that somebody adds then is kept, as is one that comes
// in the time to confirm. Few go through ufw.
func TestManyRules(t *testing.T) {
	raws := func(ts []model.Tuple) []string {
		var out []string
		for _, tp := range ts {
			out = append(out, tp.Raw)
		}
		return out
	}
	for _, n := range []int{20, 500} {
		h := gnOnIPTables(t)
		h.deePublishV6(t)
		h.store(t, dockerConfig{Enabled: true, Settings: dockerfw.DefaultSettings()}, usMany(n)...)
		// Somebody closes a port with ufw at the very moment at which UFW's files are
		// written. What the lock keeps from running runs as soon as it can.
		const mine = "insert 1 deny in proto tcp from 203.0.113.66 to any port 443"
		var waits []string
		h.hook = func(path string) {
			if !slices.Contains(userRuleFiles, path) || waits != nil {
				return
			}
			if waits = []string{}; ufwLocked(t, h.root) {
				waits = []string{mine}
			} else {
				h.byHand(t, mine)
			}
		}
		someone := func(when string) {
			t.Helper()
			if ufwLocked(t, h.root) {
				t.Errorf("%d rules, %s: ufw's lock is still held", n, when)
			}
			for _, args := range waits {
				h.byHand(t, args)
			}
			if in, loaded := strings.Contains(h.read(t, userRuleFiles[0]), "203.0.113.66"), strings.Contains(strings.Join(deeTexts(h.deeHost, fwstate.V4, "ufw-user-input"), " "), "203.0.113.66"); n > maxSingleRules && (!in || !loaded) {
				t.Errorf("%d rules, %s: the rule added meanwhile is in the file: %t, in the kernel: %t", n, when, in, loaded)
			}
			h.byHand(t, "delete deny in proto tcp from 203.0.113.66 to any port 443")
			waits = nil
		}
		made := func(when, verb string) {
			t.Helper()
			single, loads := 0, 0
			for _, l := range h.log {
				switch {
				case strings.HasPrefix(l, "ufw route "+verb), strings.HasPrefix(l, "ufw "+verb+" "):
					single++
				case l == "rules":
					loads++
				}
			}
			if n > 20 && (single != 0 || loads != 2) || n <= 20 && (single != n || loads != 0) {
				t.Errorf("%d rules, %s: ufw ran %d times and the rules were loaded %d times", n, when, single, loads)
			}
			files, err := predict.Files(h.config())
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range userRuleFiles {
				if h.read(t, p) != string(files[p]) {
					t.Errorf("%d rules, %s: %s is not what ufw would write", n, when, p)
				}
			}
			if s, err := h.fw().status(t.Context(), h.env()); err != nil || !s.InSync {
				t.Errorf("%d rules, %s: out of sync %+v, %v", n, when, s.OutOfSync, err)
			}
		}
		h.log = nil
		deeConfirm(t, h.engine(t), gnApply, gnNoOps)
		someone("added")
		made("added", "allow")
		if got := len(deeContainerRules(h.config())); got != n {
			t.Fatalf("UFW holds %d rules for containers, want %d", got, n)
		}

		h.toNFT(t)
		// docker-proxy serves IPv6 for this container, and that needs its rules still.
		h.deeContainer(t, "web").NetworkSettings.Ports["80/tcp"] = h.deeContainer(t, "web").NetworkSettings.Ports["80/tcp"][:1]
		want := raws(h.config().Rules4)
		h.expire(t, gnApply, gnNoOps, func() {
			someone("deleted")
			made("deleted", "delete")
			if got := deeContainerRules(h.config()); len(got) > 0 {
				t.Errorf("%d rules for containers are left", len(got))
			}
			h.byHand(t, "allow in proto tcp from any to any port 8088")
			rules := h.config().Rules4
			want = append(want, rules[len(rules)-1].Raw)
		})
		someone("undone")
		if got := raws(h.config().Rules4); !slices.Equal(got, want) {
			t.Errorf("%d rules: undone, UFW holds %d rules, want the %d from before in their order with the new one behind", n, len(got), len(want))
		}
	}
}

// TestUndoBesideAnApplicationOfTwoProtocols: ufw counts its rule once, though it has two
// lines in each file, and refuses the last but one place there. The undo puts a deleted
// rule back into it all the same.
func TestUndoBesideAnApplicationOfTwoProtocols(t *testing.T) {
	h := gnOnIPTables(t)
	for i, all := range []string{"0.0.0.0/0", "::/0"} {
		p := userRuleFiles[i]
		lines := "### tuple ### allow udp 137,138 " + all + " any " + all + " CIFS - in\n### tuple ### allow tcp 139,445 " + all + " any " + all + " CIFS - in\n"
		h.write(p, []byte(strings.Replace(h.read(t, p), "### RULES ###\n", "### RULES ###\n\n"+lines, 1)))
		files, err := predict.Files(h.config())
		if err != nil {
			t.Fatal(err)
		}
		h.write(p, files[p])
		if res := h.restore(preserveFamilies[i], files[p]); res.ExitCode != 0 {
			t.Fatalf("load %s: %s", p, res.Stderr)
		}
	}
	h.byHand(t, "allow in proto tcp from any to any port 8181")
	h.byHand(t, "deny in proto tcp from any to any port 8000:8999")
	ports := func(but string) []string {
		cfg := h.config()
		var out []string
		for _, tuple := range slices.Concat(cfg.Rules4, cfg.Rules6) {
			if tuple.DPort != but {
				out = append(out, string(tuple.Family)+" "+tuple.DPort)
			}
		}
		return out
	}
	before := ports("")
	var id string
	for _, r := range model.Merge(h.config().Rules4, h.config().Rules6) {
		if r.ToPort == "8181" {
			id = r.ID
		}
	}
	// With a rule that came meanwhile the snapshot's files do not fit any more. In front of
	// the others it takes the deleted one's place beyond ufw's count.
	for _, meanwhile := range []string{"allow in proto tcp from any to any port 8088", "insert 1 allow in proto tcp from any to any port 8089"} {
		added := meanwhile[len(meanwhile)-4:]
		h.expire(t, "firewall.rule.delete", `{"id":"`+id+`","manual":true}`, func() {
			if slices.Contains(ports(""), "v4 8181") {
				t.Fatal("the rule is still there")
			}
			h.byHand(t, meanwhile)
		})
		if after := ports(added); !slices.Equal(after, before) {
			t.Errorf("ufw %s meanwhile: undone, UFW's ports are %q, want %q", meanwhile, after, before)
		}
		h.byHand(t, "delete allow in proto tcp from any to any port "+added)
		if s, err := h.fw().status(t.Context(), h.env()); err != nil || !s.InSync {
			t.Errorf("ufw %s meanwhile: out of sync %+v, %v", meanwhile, s.OutOfSync, err)
		}
	}
}

// ufwLocked reports whether ufw would wait now: it takes a record lock of its process.
func ufwLocked(t *testing.T, root string) bool {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(root, "/run/ufw.lock"), os.O_WRONLY, 0) //nolint:gosec // G304: ufw's lock on the test's host
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	switch err := unix.FcntlFlock(f.Fd(), unix.F_SETLK, &unix.Flock_t{Type: unix.F_WRLCK}); {
	case errors.Is(err, unix.EAGAIN), errors.Is(err, unix.EACCES):
		return true
	case err != nil:
		t.Fatal(err)
	}
	return false
}
