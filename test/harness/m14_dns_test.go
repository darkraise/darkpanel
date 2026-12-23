//go:build harness

package harness

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/controller/coreactions"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/cloudflare"
	"github.com/darkraise/darkpanel/internal/modules/hostinfo"
	"github.com/darkraise/darkpanel/internal/update"
	"github.com/darkraise/darkpanel/test/harness/vm"
)

var m14dFlag = flag.Bool("m14d", false, "run TestM14DNS; needs -os and -m2")

// m14dDeadline bounds TestM14DNS. The workflow step that runs it has 10
// minutes for it, and the other 40 of its -timeout for the WireGuard test.
const m14dDeadline = 10 * time.Minute

// m14dRun is what the steps of TestM14DNS share.
type m14dRun struct {
	ctx context.Context
	f   *fleet
}

// TestM14DNS shows what the pages and checks of DNS records take from real
// hosts: the public addresses each agent reports, and the address it dials.
// It also shows what the four reads of domains answer while no Cloudflare
// account is connected. Nothing here reaches Cloudflare. The workflow selects
// it with -run, -os, -m2 and -m14d.
func TestM14DNS(t *testing.T) {
	if *osFlag == "" || *m2Flag == "" || !*m14dFlag {
		t.Skip("no -os, -m2 or -m14d given: the VM tests run in .github/workflows/harness.yml")
	}
	ctx, cancel := context.WithTimeout(context.Background(), m14dDeadline)
	t.Cleanup(cancel)
	r := &m14dRun{ctx: ctx, f: m5dLab(ctx, t)}
	passed := t.Run("addresses", r.addresses)
	if !t.Run("unconnected", r.unconnected) || !passed {
		r.logHosts(t)
	}
}

// addresses: each agent reports the addresses of its host's public interface,
// and neither those of the management and private interfaces nor that of a
// Docker bridge, which is outside every private range here.
func (r *m14dRun) addresses(t *testing.T) {
	m3dDocker(r.ctx, t, r.f.agent, "network", "create", "--subnet", "203.0.113.0/24", "m14d")
	t.Logf("Docker's bridge on the agent: %s", m3Run(r.ctx, t, r.f.agent, "ip -o -4 addr | grep ' 203.0.113.1/24 '"))
	for _, h := range []struct {
		name, id string
		vm       *vm.VM
		want     []string
	}{
		{"controller", r.f.localID, r.f.controller, []string{targetIPv4, targetIPv6}},
		{"agent", r.f.agentID, r.f.agent, []string{agentIPv4, agentIPv6}},
	} {
		// Those that the default routes send from come first, which the systems choose differently here.
		from := m3Run(r.ctx, t, h.vm, "for a in 198.51.100.1 2001:db8:ffff::1; do ip -o route get $a 2>/dev/null; done; true")
		slices.SortStableFunc(h.want, func(a, b string) int { return m14dSends(from, b) - m14dSends(from, a) })
		var sum hostinfo.Summary
		if err := r.f.api.Resource(r.ctx, h.id, "hostinfo.summary", &sum); err != nil {
			t.Errorf("%s: %v", h.name, err)
			continue
		}
		t.Logf("%s reports %s; its routes:\n%s", h.name, m3JSON(sum.PublicAddresses), from)
		if err := m14dAddresses(sum.PublicAddresses, h.want); err != nil {
			t.Errorf("%s: %v", h.name, err)
		}
	}
}

// unconnected: the host list names the address each agent dials, and the four
// reads of domains answer that no account is connected, to the admin's session
// and to a command with a token that may only read.
func (r *m14dRun) unconnected(t *testing.T) {
	hosts, err := r.f.api.Hosts(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range []struct{ name, id, want string }{
		{"controller", r.f.localID, coreactions.LocalAgentAddress},
		{"agent", r.f.agentID, agentAddress},
	} {
		listed, _ := findHost(hosts, h.id)
		got, want := m3JSON(listed.ControllerAddress), m3JSON(h.want)
		t.Logf("%s dials %s", h.name, got)
		if got != want {
			t.Errorf("%s: the host list says that its agent dials %s, want %s", h.name, got, want)
		}
	}

	var tok coreactions.NewToken
	if _, err := r.f.api.Apply(r.ctx, "", "core.token.create/v1", coreactions.TokenCreateInput{Name: "m14d", Scope: core.ScopeRead}, &tok); err != nil {
		t.Fatal(err)
	}
	const zone = "example.com"
	for _, read := range []struct {
		action string
		input  any
		args   string
	}{
		{"cloudflare.zone.list", cloudflare.ZoneListInput{}, "cloudflare zone list"},
		{"cloudflare.zone.get", cloudflare.ZoneInput{Zone: zone}, "cloudflare zone get --zone " + zone},
		{"cloudflare.record.list", cloudflare.RecordListInput{Zone: zone}, "cloudflare record list --zone " + zone},
		{"cloudflare.zone.export", cloudflare.ZoneInput{Zone: zone}, "cloudflare zone export --zone " + zone},
	} {
		if err := m11xRefused(r.f.api.Read(r.ctx, "", read.action+"/v1", read.input, nil), string(errcode.CloudNotConnected)); err != nil {
			t.Errorf("%s by the API: %v", read.action, err)
		}
		_, err := r.f.controller.RunInput(r.ctx, "read -r DARKPANEL_TOKEN && export DARKPANEL_TOKEN && "+installPath+" "+read.args, strings.NewReader(tok.Token+"\n"))
		if err := m14dCommandRefused(err, errcode.CloudNotConnected); err != nil {
			t.Errorf("darkpanel %s: %v", read.args, err)
		}
	}
}

// logHosts logs what the answers of a failed step rest on: the addresses,
// routes and Docker networks of both hosts, and the journals of their services.
func (r *m14dRun) logHosts(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), time.Minute)
	defer cancel()
	for _, h := range []struct {
		name string
		vm   *vm.VM
	}{{"controller", r.f.controller}, {"agent", r.f.agent}} {
		out, err := h.vm.Run(ctx, "ip -o addr; ip -4 route; ip -6 route; sudo docker network ls; "+
			"sudo journalctl -u "+update.ControllerUnit+" -u "+update.AgentUnit+" --no-pager -n 60")
		if err != nil {
			out += "\n" + err.Error()
		}
		t.Logf("%s:\n%s", h.name, out)
	}
}

// m14dSends is 1 when one of routes, the answers of ip route get, sends from addr.
func m14dSends(routes, addr string) int {
	if strings.Contains(routes, " src "+addr+" ") {
		return 1
	}
	return 0
}

// m14dAddresses checks the public addresses in a host's summary.
func m14dAddresses(got *[]string, want []string) error {
	if got == nil {
		return errors.New("harness: the summary holds no list of public addresses; the agent's journal says why it could not read them")
	}
	if !slices.Equal(*got, want) {
		return fmt.Errorf("harness: the summary holds the public addresses %q, want %q", *got, want)
	}
	return nil
}

// m14dCommandRefused accepts err, that of a darkpanel command on a host, when
// the command printed a refusal of the API with code.
func m14dCommandRefused(err error, code errcode.Code) error {
	switch {
	case err == nil:
		return fmt.Errorf("harness: the command went through, want it refused with %s", code)
	case !strings.Contains(err.Error(), "("+string(code)+")"):
		return fmt.Errorf("harness: %w, want it refused with %s", err, code)
	}
	return nil
}
