package firewall

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/modules/firewall/model"
	"github.com/darkraise/darkpanel/internal/modules/firewall/predict"
)

// TestManyRules: when a change of Docker's backend adds or deletes many rules for
// containers, they go into UFW's files at once and are loaded once for each family,
// and the undo keeps a rule that somebody adds meanwhile. Few go through ufw.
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
		var rows []dockerfw.ContainerRule
		for i := range n {
			rows = append(rows, dockerfw.ContainerRule{ID: fmt.Sprintf("01J%023d", i), Kind: dockerfw.Allow,
				Binding: dockerfw.Binding{Selector: "web", HostPort: 8080, Proto: "tcp"}, From: netip.PrefixFrom(netip.AddrFrom4([4]byte{198, 51, byte(i >> 8), byte(i)}), 32)})
		}
		h.store(t, dockerConfig{Enabled: true, Settings: dockerfw.DefaultSettings()}, rows...)
		made := func(when, verb string) {
			t.Helper()
			single, loads := 0, 0
			for _, l := range h.log {
				switch {
				case strings.HasPrefix(l, "ufw route "+verb):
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
		made("added", "allow")
		if got := len(deeContainerRules(h.config())); got != n {
			t.Fatalf("UFW holds %d rules for containers, want %d", got, n)
		}

		h.toNFT(t)
		want := raws(h.config().Rules4)
		h.expire(t, gnApply, gnNoOps, func() {
			made("deleted", "delete")
			if got := deeContainerRules(h.config()); len(got) > 0 {
				t.Errorf("%d rules for containers are left", len(got))
			}
			h.byHand(t, "allow in proto tcp from any to any port 8088")
			rules := h.config().Rules4
			want = append(want, rules[len(rules)-1].Raw)
		})
		if got := raws(h.config().Rules4); !slices.Equal(got, want) {
			t.Errorf("%d rules: undone, UFW holds %d rules, want the %d from before in their order with the new one behind", n, len(got), len(want))
		}
	}
}
