package firewall

import (
	"fmt"
	"net/netip"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/modules/firewall/model"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
	"github.com/darkraise/darkpanel/internal/platform/netfilter"
)

var (
	rgApply    = []rcApplied{{gnApply, gnNoOps}}
	rgGateOnly = []rcApplied{{pkRepair, `{"gateOnly":true}`}}
	rgNew      = netip.MustParseAddr("172.17.0.99")
)

// TestPassConverts: after somebody has switched Docker's backend, in either
// direction, or a container has another address, the pass brings files, rules,
// chains and gate in step, whatever stands beside them.
func TestPassConverts(t *testing.T) {
	for name, cause := range map[string]func(t *testing.T, h *gnHost){
		"alone": func(*testing.T, *gnHost) {},
		"something unread in Docker's tables": func(t *testing.T, h *gnHost) {
			h.load(t, strings.Replace(h.ip, "tcp dport 8080 ", "tcp dport 8080 ip dscp cs1 ", 1), h.ip6, "")
		},
		"a foreign rule": func(t *testing.T, h *gnHost) { h.foreign(t) },
		"SSH closed before": func(t *testing.T, h *gnHost) {
			cfg := h.config()
			for _, r := range model.Merge(cfg.Rules4, cfg.Rules6) {
				if r.ToPort == "22" {
					h.byHand(t, strings.Join(model.DeleteArgs(r), " "))
				}
			}
			if out, err := h.plan(t, gnApply, gnNoOps); err != nil || out.Guards[0].OK {
				t.Errorf("the same change by a person: %+v, %v; want the guard to fail", out.Guards, err)
			}
		},
	} {
		h := gnSwitched(t)
		cause(t, h)
		h.passes(t, name+", to nftables", rgApply)
		h.hasGate(t, name+", to nftables", true)
		h.hasLine(t, name+", to nftables", true)
		if routes, chains := gsRoutes(h), deeOwnedChains(h.deeHost); len(routes)+len(chains) > 0 {
			t.Errorf("%s, to nftables: the rules %q and the chains %q are left", name, routes, chains)
		}

		h.recreate(t, "web", rgNew)
		h.passes(t, name+", a new address", rgApply)
		h.hasGate(t, name+", a new address", true)
		if text := h.read(t, gatePath); !strings.Contains(text, "ip daddr "+rgNew.String()+" tcp dport 80 ") {
			t.Errorf("%s: the gate does not know the new address:\n%s", name, text)
		}

		h.toIPTables()
		if name == "a foreign rule" {
			// There it stops the pass, and the gate goes on deciding.
			h.passes(t, name+", back to iptables", nil)
			if h.read(t, gatePath) == "" || !gateIsLoaded(h.loaded.NFT) {
				t.Error("the gate is gone although the block is not loaded")
			}
			continue
		}
		h.passes(t, name+", back to iptables", rgApply)
		h.hasGate(t, name+", back to iptables", false)
		h.hasLine(t, name+", back to iptables", false)
		if deeBindingLine(h.deeHost, rgNew) == "" || len(gsRoutes(h)) == 0 {
			t.Errorf("%s, back to iptables: the block or its rule is missing", name)
		}
	}
}

// TestPassKeepsGate: where the pass has to leave UFW alone it never takes the gate
// away, and all it changes is a gate that is not in step.
func TestPassKeepsGate(t *testing.T) {
	const silent = "Docker does not answer"
	for name, cause := range map[string]func(t *testing.T, h *gnHost){
		silent:               func(_ *testing.T, h *gnHost) { h.docker.err = fmt.Errorf("dockerapi: %w", dockerapi.ErrUnavailable) },
		"UFW is off by hand": func(t *testing.T, h *gnHost) { h.byHand(t, "disable") },
		"an older Docker":    func(_ *testing.T, h *gnHost) { h.docker.info.ServerVersion = "29.4.1" },
		"a table of others":  func(_ *testing.T, h *gnHost) { h.loaded.Unsupported = []string{"nft table inet mine"} },
		"every rule is flushed": func(t *testing.T, h *gnHost) {
			for _, rs := range []**netfilter.Ruleset{&h.loaded.V4, &h.loaded.V6} {
				*rs = fhParse(t, nbNoUFW)
			}
		},
		"UFW is out of sync": func(t *testing.T, h *gnHost) { h.byHandInKernel(t) },
		"Docker Swarm":       func(_ *testing.T, h *gnHost) { h.docker.info.Swarm.LocalNodeState = "active" },
	} {
		h := gnOn(t)
		cause(t, h)
		text, files, v4 := h.read(t, gatePath), h.config().Files, h.loaded.V4
		h.passes(t, name, nil)
		h.load(t, h.ip, h.ip6, "")
		h.passes(t, name+", after a flush", rgGateOnly)
		if got := h.read(t, gatePath); got != text || gateDiffers([]byte(text), h.loaded.NFT) != "" {
			t.Errorf("%s: the gate is not the one from before:\n%s", name, got)
		}
		if name != silent {
			h.deeContainer(t, "web").NetworkSettings.Networks["bridge"].IPAddress = rgNew
			h.passes(t, name+", a new address", rgGateOnly)
			h.hasGate(t, name+", a new address", true)
		}
		for p, e := range h.config().Files {
			if string(e.Data) != string(files[p].Data) {
				t.Errorf("%s: %s has changed", name, p)
			}
		}
		if h.loaded.V4 != v4 {
			t.Errorf("%s: UFW's loaded rules have changed", name)
		}
	}

	// A host that starts with nftables next is prepared also beside a foreign rule.
	h := gnOnIPTables(t)
	h.foreign(t)
	h.passes(t, "a foreign rule on iptables", nil)
	h.write(pkFile, []byte(`{"firewall-backend": "nftables"}`))
	h.passes(t, "a foreign rule before the switch", rgGateOnly)
	h.hasGate(t, "a foreign rule before the switch", true)
}

// byHandInKernel adds a rule to a chain of UFW's that its files do not have.
func (h *gnHost) byHandInKernel(t *testing.T) {
	t.Helper()
	if res := h.restore("v4", []byte("*filter\n-A ufw-user-input -s 203.0.113.9/32 -j DROP\nCOMMIT\n")); res.ExitCode != 0 {
		t.Fatal(string(res.Stderr))
	}
}

// TestPassNoPin: the pass changes neither UFW's default for routed traffic nor
// Docker's own file.
func TestPassNoPin(t *testing.T) {
	h := gnOn(t)
	h.write("/usr/bin/dockerd", nil)
	h.byHand(t, "default allow routed")
	h.load(t, h.ip, h.ip6, "")
	h.passes(t, "the gate is missing", []rcApplied{{pkRepair, `{}`}})
	h.hasGate(t, "the gate is missing", true)
	h.routedIs(t, "after the pass", "ACCEPT", "")

	h = gnOnIPTables(t)
	h.write("/usr/bin/dockerd", nil)
	h.recreate(t, "web", rgNew)
	h.pass(t)
	if b := h.status(t).Backend; b.Pin != pinUnset || h.read(t, pkFile) != "" {
		t.Errorf("after the pass Docker's file holds %q and the card says %q", h.read(t, pkFile), b.Pin)
	}
}
