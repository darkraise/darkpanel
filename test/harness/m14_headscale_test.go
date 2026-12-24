//go:build harness

package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/controller/auth"
	"github.com/darkraise/darkpanel/internal/controller/coreactions"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/backups"
	"github.com/darkraise/darkpanel/internal/modules/derp"
	"github.com/darkraise/darkpanel/internal/modules/derp/server"
	"github.com/darkraise/darkpanel/internal/modules/docker"
	"github.com/darkraise/darkpanel/internal/modules/headscale"
	"github.com/darkraise/darkpanel/internal/modules/headscale/hsapi"
	"github.com/darkraise/darkpanel/internal/modules/headscale/hsapi/hsapitest"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
	"github.com/darkraise/darkpanel/internal/modules/npm"
	"github.com/darkraise/darkpanel/internal/modules/npm/npmapi"
	"github.com/darkraise/darkpanel/internal/paths"
	"github.com/darkraise/darkpanel/internal/update"
)

var m14hFlag = flag.Bool("m14h", false, "run TestM14Headscale; needs -os, -m2 and -derper, and is a go test run of its own")

// m14hDeadline bounds TestM14Headscale. The workflow step's -timeout keeps 10 minutes more for the cleanups that stop
// the VMs.
const m14hDeadline = 50 * time.Minute

// TestM14Headscale is the harness job of a Headscale server of one's own: deployed on the agent's host and published
// through a real Nginx Proxy Manager with a certificate from Pebble, with the two hosts of the lab and a laptop in its
// network. The later steps take away the server, its container, its name, its key, its data and Darkpanel itself, and
// look at what becomes of the network and at what brings each of them back. The workflow selects it with -run, -os, -m2
// and -m14h.
func TestM14Headscale(t *testing.T) {
	if *osFlag == "" || *m2Flag == "" || !*m14hFlag {
		t.Skip("no -os, -m2 or -m14h given: the VM tests run in .github/workflows/harness.yml")
	}
	if err := m5dCheckBinary(*m5dDerperFlag); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), m14hDeadline)
	t.Cleanup(cancel)
	f := m5dLab(ctx, t)
	r := &m14hRun{ctx: ctx, f: f, n: &m6nRun{ctx: ctx, f: f}, b: &m12Run{m11Run: m11Run{ctx: ctx, f: f}},
		own:   &m14hPeer{name: "the server's host", vm: f.agent, id: f.agentID},
		other: &m14hPeer{name: "the controller's host", vm: f.controller, id: f.localID}}
	for _, s := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{"prepare", r.prepare},
		{"deploy-npm", r.n.deploy},
		{"harness-settings", r.n.harnessSettings},
		{"public", r.n.public},
		{"names", r.names},
		{"certificate-refused", r.certificateRefused},
		{"deploy", r.deploy},
		{"join-own-host", r.joinOwnHost},
		{"join-second-host", r.joinSecondHost},
		{"reach", r.reach},
		{"contract", r.contract},
		{"manage", r.manage},
		{"policy-holds", r.policyHolds},
		{"sign-in-refused", r.signInRefused},
		{"server-down", r.serverDown},
		{"without-line", r.withoutLine},
		{"container-gone", r.containerGone},
		{"websockets-off", r.websocketsOff},
		{"join-fails", r.joinFails},
		{"renew", r.renew},
		{"relays", r.relays},
		{"update", r.update},
		{"restore", r.restore},
		{"own-proxy", r.ownProxy},
		{"publish", r.publish},
		{"remove-and-reuse", r.removeAndReuse},
		{"reboot", r.reboot},
		{"server-gone", r.serverGone},
		// Last: it takes Darkpanel off the server's host and enrolls the host anew.
		{"uninstall", r.uninstall},
	} {
		if t.Run(s.name, s.run) {
			continue
		}
		r.logState(t)
		if r.stands() != nil {
			r.mend(t)
		}
		if err := r.stands(); err != nil {
			t.Fatalf("nothing after %s can run: %v", s.name, err)
		}
	}
}

// prepare pulls the server's image too, because the registries refuse anonymous pulls now and then.
func (r *m14hRun) prepare(t *testing.T) {
	r.n.prepare(t)
	m6nPull(r.ctx, t, r.own.vm, headscale.Image)
}

// names has both hosts find the server's name and trust the harness's certificate authority, which stand in for a DNS
// record and for Let's Encrypt.
func (r *m14hRun) names(t *testing.T) {
	for _, h := range []*m14hPeer{r.own, r.other} {
		const ca = "/usr/local/share/ca-certificates/m14h.crt"
		if _, err := h.vm.RunInput(r.ctx, "sudo tee "+ca+" >/dev/null && sudo update-ca-certificates", bytes.NewReader(r.n.root)); err != nil {
			t.Fatal(err)
		}
		m3Run(r.ctx, t, h.vm, "echo "+agentIPv4+" "+m14hDomain+" | sudo tee -a /etc/hosts")
	}
	// Each program reads the authorities once.
	m3Run(r.ctx, t, r.own.vm, "sudo systemctl restart tailscaled "+update.AgentUnit)
	m3Run(r.ctx, t, r.other.vm, "sudo systemctl restart tailscaled "+update.ControllerUnit+" "+update.AgentUnit)
	waitHosts(r.ctx, t, r.f, 3*time.Minute, hostsAt(versionN, r.own.id, r.other.id))
	r.b.waitUsable(t, "headscale")
}

func (r *m14hRun) deployInput() wire.DeployInput {
	return wire.DeployInput{HostID: r.own.id, Domain: m14hDomain, Proxy: wire.ProxyNPM}
}

// certificateRefused: the authority looks for the server at an address where no web server is, so the certificate, the
// last step but one, is refused. The deployment says so and takes back all that it made.
func (r *m14hRun) certificateRefused(t *testing.T) {
	dns := m6nContainerIP(r.ctx, t, r.own.vm, m6nChallName, m6nNPMName)
	tell := func(what, body string) {
		m3Run(r.ctx, t, r.own.vm, "curl -fsS --max-time 10 --data "+m3Quote(body)+" http://"+dns+":8055/"+what)
	}
	tell("add-a", `{"host": "`+m14hDomain+`", "addresses": ["`+dns+`"]}`)
	t.Cleanup(func() { tell("clear-a", `{"host": "`+m14hDomain+`"}`) })
	r.fails(t, "", "headscale.server.deploy", r.deployInput(), string(errcode.NPMCertificateFailed))

	if st := r.status(t); st.Deployed || st.KeptData != nil {
		t.Errorf("after the refused certificate the host has the server %s", m3JSON(st))
	}
	const named = " -f name=" + m14hName + "; "
	left := m3Run(r.ctx, t, r.own.vm, "sudo docker ps -aq"+named+"sudo docker network ls -q"+named+"sudo docker volume ls -q"+named+
		"sudo sqlite3 -cmd '.timeout 10000' "+paths.Production().AgentDB()+" \"SELECT network FROM npm_attachments WHERE claimant = 'headscale'\"")
	if left = strings.TrimSpace(left); left != "" {
		t.Errorf("the deployment left containers, networks, volumes or claims: %q", left)
	}
	if ids := r.certificates(t); len(ids) != 0 || m6nHasDomain(r.n.listProxyHosts(t), m14hDomain) {
		t.Errorf("the deployment left the certificates %v or a proxy host for %s", ids, m14hDomain)
	}
	r.unlocked(t)
}

// deploy: with the right answer for the authority the same deployment goes through, the server's name leads to it, and
// its container can do as little as the design says.
func (r *m14hRun) deploy(t *testing.T) {
	const listeners = "sudo ss -H -ltn | awk '{print $4}' | sort -u"
	before := m3Run(r.ctx, t, r.own.vm, listeners)
	if out := m14hDo[wire.Deployed](t, r, "", "headscale.server.deploy", r.deployInput()); out.URL != m14hURL {
		t.Errorf("headscale.server.deploy answered %q, want %s", out.URL, m14hURL)
	}
	r.leads(t, "ok")
	l := m14hGet[wire.Servers](t, r, "", "headscale.server.list", wire.ServerListInput{})
	if len(l.Servers) != 1 || l.Servers[0].Public.State != "ok" || l.Servers[0].Proxy != wire.ProxyNPM || !l.Servers[0].Recorded {
		t.Errorf("headscale.server.list answers %s, want the one server, published and recorded", m3JSON(l))
	}
	inspect := m3dDocker(r.ctx, t, r.own.vm, "inspect", m14hName)
	process := m3Run(r.ctx, t, r.own.vm, "sudo cat /proc/$(sudo docker inspect -f '{{.State.Pid}}' "+m14hName+")/status")
	if err := m14hxHardened(inspect, process); err != nil {
		t.Error(err)
	}
	if after := m3Run(r.ctx, t, r.own.vm, listeners); after != before {
		t.Errorf("the deployment changed the ports the host listens on:\nbefore\n%safter\n%s", before, after)
	}
}

func (r *m14hRun) joinOwnHost(t *testing.T) {
	r.join(t, r.own, false)
	r.online(t, r.own)
}

// joinSecondHost: a key that was used before is refused soon and in the server's words, on a host that is signed out and
// on one that signs in again, and both stay what they were. Then the second host joins.
func (r *m14hRun) joinSecondHost(t *testing.T) {
	login := m14hLogin{AuthKey: r.key(t, wire.KeyCreateInput{Tags: []string{m14hTag}, ExpiresInSeconds: 3600}), LoginServer: m14hURL}
	r.change(t, r.other.id, "tailscale.node.login", login)
	r.logout(t, r.other)
	for _, h := range []*m14hPeer{r.other, r.own} {
		login.Relogin = h == r.own
		before := r.node(t, h)
		ch := r.fails(t, h.id, "tailscale.node.login", login, "authkey")
		if ch.Error.Code != string(errcode.TailscaleLoginFailed) {
			t.Errorf("on %s a used key ends with %s, want %s", h.name, m3JSON(ch.Error), errcode.TailscaleLoginFailed)
		}
		if took := r.took(t, ch.ID); took > 15*time.Second {
			t.Errorf("on %s a used key was refused after %s, want at most 15 seconds", h.name, took)
		}
		t.Logf("%s: %s", h.name, m3JSON(ch.Error))
		if after := r.node(t, h); m3JSON(after) != m3JSON(before) {
			t.Errorf("after a used key %s is %s, want it as it was, %s", h.name, m3JSON(after), m3JSON(before))
		}
	}
	r.online(t, r.own)
	r.join(t, r.other, false)
	r.online(t, r.own, r.other)
}

// reach: the hosts reach each other at their addresses and find each other by name.
func (r *m14hRun) reach(t *testing.T) {
	r.meet(t)
	for _, way := range [][2]*m14hPeer{{r.own, r.other}, {r.other, r.own}} {
		from, to := way[0], way[1]
		name := r.device(t, to).Name + "." + r.status(t).BaseDomain
		out, err := from.inside(r.ctx, "getent hosts "+name)
		if err != nil || !slices.Contains(to.ips, strings.Fields(out + " -")[0]) {
			t.Errorf("on %s the name %s is %q (%v), want one of %v", from.name, name, out, err, to.ips)
		}
	}
}

// contract: the client that the module's unit tests try on a stand-in asks the same of the pinned release. That server is
// one of its own, which starts empty, with the configuration that the module wrote for the real one.
func (r *m14hRun) contract(t *testing.T) {
	const (
		name = "m14h-contract"
		data = "/var/lib/headscale"
	)
	v := r.own.vm
	m3dDocker(r.ctx, t, v, "run", "-d", "--name", name, "--user", "65532:65532", "--read-only", "--tmpfs", "/tmp",
		"--tmpfs", data+"/data:uid=65532,gid=65532,mode=0700", "-v", m12VolumeDir(m14hVolume)+"/config:"+data+"/config:ro",
		"-e", "HEADSCALE_CONFIG="+data+"/config/config.yaml", headscale.Image, "serve")
	t.Cleanup(func() {
		if t.Failed() {
			out, _ := v.Run(r.ctx, "sudo docker logs --tail 40 "+name+" 2>&1")
			t.Logf("the log of %s:\n%s", name, out)
		}
		_, _ = v.Run(r.ctx, "sudo docker rm -f -v "+name)
	})
	addr := net.JoinHostPort(m6nContainerIP(r.ctx, t, v, name, "bridge"), "8080")
	err := eventually(r.ctx, time.Minute, func(ctx context.Context) error {
		_, err := v.Run(ctx, "curl -fsS --max-time 5 http://"+addr+"/health")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	key := strings.TrimSpace(m3dDocker(r.ctx, t, v, "exec", name, "headscale", "apikeys", "create", "--expiration", "1h"))
	hsapitest.Run(t, m14hForward(t, v.DialContext, addr), key)
}

// manage: a laptop gets in by the link it shows, and out of the network again with the undo, its new user with it. In the
// network to stay, it keeps its place when it signs out and in, and when an admin signs it out and takes that back, also
// when it restarted meanwhile.
func (r *m14hRun) manage(t *testing.T) {
	p := r.machine(t, "laptop")
	register := wire.NodeRegisterInput{Code: r.signIn(t, p), User: m14hPerson, CreateUser: true}
	ch := r.change(t, r.own.id, "headscale.node.register", register)
	r.running(t, p)
	r.undo(t, ch)
	if n := len(r.nodes(t)); n != 2 {
		t.Errorf("after the undo the server knows %d devices, want the two hosts", n)
	}
	if u := m14hGet[wire.Users](t, r, r.own.id, "headscale.user.list", wire.UserListInput{}); len(u.Users) != 0 {
		t.Errorf("after the undo the server has the users %s, want none", m3JSON(u))
	}

	p.ips = nil
	register.Code = r.signIn(t, p)
	first := m14hDo[wire.Registered](t, r, r.own.id, "headscale.node.register", register)
	r.running(t, p)
	r.laptop = p
	if first.Again || first.User != m14hPerson || len(first.Tags) != 0 || !slices.Equal(first.Addresses, p.ips) {
		t.Errorf("the laptop is %s, want a new device of %s at %v", m3JSON(first), m14hPerson, p.ips)
	}

	if out, err := p.cli(r.ctx, "logout"); err != nil {
		t.Fatalf("the laptop does not sign out: %v\n%s", err, out)
	}
	again := m14hDo[wire.Registered](t, r, r.own.id, "headscale.node.register", wire.NodeRegisterInput{Code: r.signIn(t, p), User: m14hPerson})
	r.running(t, p)
	if !again.Again || again.ID != first.ID || again.Name != first.Name || again.NodeKey == first.NodeKey {
		t.Errorf("the laptop came back as %s, want the device that it was, with another key: %s", m3JSON(again), m3JSON(first))
	}

	expire := func() Change {
		t.Helper()
		ch := r.change(t, r.own.id, "headscale.node.expire", wire.NodeInput{Node: again.ID})
		err := eventually(r.ctx, time.Minute, func(ctx context.Context) error {
			st, err := p.state(ctx)
			if err == nil && st.BackendState == "Running" {
				err = errors.New("harness: the laptop is still in the network")
			}
			return err
		})
		if err != nil {
			t.Errorf("after an admin signed it out: %v", err)
		}
		return ch
	}
	ch = expire()
	r.undo(t, ch)
	r.running(t, p)
	// Started while it is signed out, tailscaled waits for a visit to a link. Once started after the undo, it is back too.
	restart := func() {
		t.Helper()
		m3dDocker(r.ctx, t, p.vm, "restart", p.container)
		m3dWaitRunning(r.ctx, t, p.vm, p.container)
	}
	ch = expire()
	restart()
	r.undo(t, ch)
	restart()
	r.running(t, p)
	r.online(t, r.members()...)

	for _, n := range r.nodes(t) {
		if n.Expires != nil {
			t.Errorf("%s has to sign in again at %s, want never", n.Name, n.Expires)
		}
	}
}

// m14hOpen lets everybody reach everybody.
const m14hOpen = `{
	"tagOwners": {"tag:server": []},
	"grants": [{"src": ["*"], "dst": ["*"], "ip": ["*"]}],
	"nodeAttrs": [{"target": ["autogroup:member", "autogroup:tagged"], "attr": ["` + m14hCacheLine + `"]}],
}
`

// policyHolds: a host reaches a page on the laptop while the policy lets everybody through, and no longer under the one
// that a new server has. The laptop reaches the host under both.
func (r *m14hRun) policyHolds(t *testing.T) {
	r.needLaptop(t)
	const (
		unit = "m14h-page"
		port = "8066"
	)
	m3Run(r.ctx, t, r.laptop.vm, "sudo systemd-run --quiet --collect --unit="+unit+" nsenter -n -t $(sudo docker inspect -f '{{.State.Pid}}' "+r.laptop.container+
		") /usr/bin/python3 -m http.server "+port+" --bind 0.0.0.0 --directory /usr/share/doc")
	t.Cleanup(func() { _, _ = r.laptop.vm.Run(r.ctx, "sudo systemctl stop "+unit) })
	toLaptop := func(ctx context.Context) error {
		_, err := r.own.inside(ctx, "curl -fsS --max-time 5 -o /dev/null http://"+r.laptop.ips[0]+":"+port+"/")
		return err
	}
	toHost := func(ctx context.Context) error {
		out, err := r.laptop.inside(ctx, "timeout 10 bash -c 'head -c 4 </dev/tcp/"+r.own.ips[0]+"/22'")
		if err == nil && out != "SSH-" {
			err = fmt.Errorf("harness: %s answered %q on port 22", r.own.name, out)
		}
		return err
	}
	first := r.policy(t)
	open := r.setPolicy(t, m14hOpen)
	for what, check := range map[string]func(context.Context) error{"the host does not reach the laptop": toLaptop, "the laptop does not reach the host": toHost} {
		if err := eventually(r.ctx, time.Minute, check); err != nil {
			t.Errorf("where everybody reaches everybody, %s: %v", what, err)
		}
	}
	r.undo(t, open)
	if now := r.policy(t); now.Text != first.Text {
		t.Errorf("the undo left the policy\n%s\nwant\n%s", now.Text, first.Text)
	}
	err := eventually(r.ctx, time.Minute, func(ctx context.Context) error {
		if toLaptop(ctx) == nil {
			return errors.New("harness: the page still answers")
		}
		return toHost(ctx)
	})
	if err != nil {
		t.Errorf("under the first policy the host has to be kept from the laptop, and the laptop to reach the host: %v", err)
	}
	if toLaptop(r.ctx) == nil {
		t.Error("the host reaches the laptop again under the first policy")
	}
}

// signInRefused: the laptop's user bears the login name that belongs to the panel's admin. In a network of Tailscale's
// that would be the admin; whoever runs a Headscale server can call a user what they like.
func (r *m14hRun) signInRefused(t *testing.T) {
	r.needLaptop(t)
	out, err := r.other.cli(r.ctx, "whois", "--json", r.laptop.ips[0])
	var who struct{ UserProfile struct{ LoginName string } }
	if err == nil {
		err = json.Unmarshal([]byte(out), &who)
	}
	if err != nil || who.UserProfile.LoginName == "" {
		t.Fatalf("tailscaled does not say whose the laptop is: %v\n%s", err, out)
	}
	r.change(t, "", "core.user.set-identity", coreactions.IdentityInput{Username: adminName, TailnetLogin: who.UserProfile.LoginName})
	r.change(t, "", "auth.tailscale.set", auth.TailscaleSetInput{Enabled: true})

	panel := "https://" + net.JoinHostPort(r.other.ips[0], "8443")
	ask := func(ctx context.Context, path string, args ...string) (body, code string, err error) {
		args = slices.Concat([]string{"curl", "-ksS", "--max-time", "15", "-w", `\n%{http_code}`}, args, []string{panel + path})
		out, err := r.laptop.inside(ctx, m3dxShell(args...))
		if err != nil {
			return "", "", err
		}
		return m6pBodyAndCode(out)
	}
	err = eventually(r.ctx, 2*time.Minute, func(ctx context.Context) error {
		body, code, err := ask(ctx, "/api/v1/auth/methods")
		if err == nil && (code != "200" || !strings.Contains(body, `"tailscale":true`)) {
			err = fmt.Errorf("harness: the sign-in methods are %s %s", code, body)
		}
		return err
	})
	if err != nil {
		t.Fatalf("the panel does not offer the sign-in by identity at %s: %v", panel, err)
	}
	for what, args := range map[string][]string{
		"the offer to continue as somebody": nil,
		"the sign-in":                       {"-X", "POST", "-H", "Origin: " + panel, "-H", "Content-Type: application/json", "--data", "{}"},
	} {
		body, code, err := ask(r.ctx, "/api/v1/auth/tailscale", args...)
		if err != nil || code != strconv.Itoa(http.StatusUnauthorized) || !strings.Contains(body, string(errcode.InvalidCredentials)) {
			t.Errorf("the laptop asks for %s and gets %s %s (%v), want 401 %s", what, code, body, err, errcode.InvalidCredentials)
		}
	}
	log := m14hGet[coreactions.AuditList](t, r, "", "core.audit.list", coreactions.AuditListInput{Action: auth.AuditLoginAction, Limit: 20})
	if !slices.ContainsFunc(log.Entries, func(e coreactions.AuditEntry) bool {
		var in struct{ Method, Login, Refused string }
		return json.Unmarshal(e.Input, &in) == nil && e.Result == "error" && in.Method == auth.MethodTailscale && in.Login == who.UserProfile.LoginName && in.Refused == "control"
	}) {
		t.Errorf("the audit log holds no refusal of %s for the control server: %s", who.UserProfile.LoginName, m3JSON(log.Entries))
	}
}

// serverDown: tailscaled restarts on both hosts while nobody answers for the server, and goes on with the map of the
// network that it stored. It applies new access rules at once but stores them only with a whole map, such as the one it
// gets when it connects, so a host lets nobody in who joined after that. That is why both connect once more before.
func (r *m14hRun) serverDown(t *testing.T) {
	r.restartClients(t, r.own, r.other)
	r.online(t, r.own, r.other)
	r.stop(t)
	r.restartClients(t, r.own, r.other)
	r.meet(t)
	r.restart(t)
	r.online(t, r.members()...)
}

// withoutLine: without the attribute in the policy a host that restarts while the server is down has no address, and the
// same ones again once the server runs.
func (r *m14hRun) withoutLine(t *testing.T) {
	mapped := func(want bool) {
		t.Helper()
		err := eventually(r.ctx, time.Minute, func(ctx context.Context) error {
			netmap, err := r.other.cli(ctx, "debug", "netmap")
			if has := strings.Contains(netmap, m14hCacheLine); err == nil && has != want {
				err = fmt.Errorf("harness: the map of %s holds %s: %t, want %t", r.other.name, m14hCacheLine, has, want)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	mapped(true)
	ch := r.setPolicy(t, m14hxWithout(r.policy(t).Text, m14hCacheLine))
	if r.policy(t).CacheLine {
		t.Error("headscale.policy.get finds the line that was taken away")
	}
	mapped(false)
	r.stop(t)
	m3Run(r.ctx, t, r.other.vm, "sudo systemctl restart tailscaled")
	for began := time.Now(); time.Since(began) < 15*time.Second; time.Sleep(pollInterval) {
		out := m3Run(r.ctx, t, r.other.vm, "ip -o addr show dev tailscale0 scope global 2>/dev/null || true")
		if strings.TrimSpace(out) != "" {
			t.Fatalf("without the line and the server the host still has the address %s", out)
		}
	}
	r.restart(t)
	r.running(t, r.other)
	r.undo(t, ch)
	mapped(true)
	r.online(t, r.members()...)
	r.meet(t)
}

// containerGone: somebody removes the container. The button Start makes it anew at the same address, where the proxy
// finds it without nginx reading its configuration again: new workers would show that.
func (r *m14hRun) containerGone(t *testing.T) {
	const workers = "pgrep -d ' ' -f '^nginx: worker process'"
	before, address := m3Run(r.ctx, t, r.own.vm, workers), r.status(t).Address
	m3dDocker(r.ctx, t, r.own.vm, "rm", "-f", m14hName)
	if st := r.status(t); st.Container != wire.ContainerMissing || st.DataMissing {
		t.Errorf("without its container the server is %s", m3JSON(st))
	}
	if st := r.restart(t); st.Address != address {
		t.Errorf("the new container is at %s, want %s", st.Address, address)
	}
	r.leads(t, "ok")
	if after := m3Run(r.ctx, t, r.own.vm, workers); after != before {
		t.Errorf("nginx has the workers %q, want those from before, %q", after, before)
	}
	r.online(t, r.members()...)
}

// websocketsOff: somebody turns WebSockets off on Nginx Proxy Manager's own pages. The server's name says so, a host is
// refused before a key is made for it, and the button that turns them on again helps.
func (r *m14hRun) websocketsOff(t *testing.T) {
	r.logout(t, r.other)
	var pw npm.AdminPassword
	if err := m4Reveal(r.ctx, r.f.api, r.own.id, "npm.admin.reveal-password", npm.RevealInput{}, &pw); err != nil {
		t.Fatal(err)
	}
	pages := npmapi.New("http://127.0.0.1:81", &http.Client{Transport: &http.Transport{DialContext: r.own.vm.DialContext, DisableKeepAlives: true}})
	token, err := pages.Token(r.ctx, pw.Email, pw.Password)
	if err != nil {
		t.Fatal(err)
	}
	pages = pages.WithToken(token)
	hosts, err := pages.ProxyHosts(r.ctx)
	i := slices.IndexFunc(hosts, func(h npmapi.ProxyHost) bool { return slices.Contains(h.DomainNames, m14hDomain) })
	if err != nil || i < 0 {
		t.Fatalf("Nginx Proxy Manager lists %d proxy hosts and none for %s: %v", len(hosts), m14hDomain, err)
	}
	h := hosts[i]
	if _, err := pages.UpdateProxyHost(r.ctx, h.ID, npmapi.ProxyHostBody{
		DomainNames: h.DomainNames, ForwardScheme: h.ForwardScheme, ForwardHost: h.ForwardHost, ForwardPort: h.ForwardPort, CertificateID: h.CertificateID,
		AccessListID: h.AccessListID, SSLForced: h.SSLForced, HSTSEnabled: h.HSTSEnabled, Locations: h.Locations, AdvancedConfig: h.AdvancedConfig,
	}); err != nil {
		t.Fatal(err)
	}

	r.leads(t, "upgrade")
	keys := r.keys(t)
	_, err = m4Plan(r.ctx, r.f.api, "", "headscale.host.join", r.joinInput(r.other, false))
	m6nRefused(t, "a join without WebSockets", err, errcode.TailscaleControlUnreachable, "WebSockets are off")
	if now := r.keys(t); now != keys {
		t.Errorf("the refused join changed the keys from %s to %s", keys, now)
	}
	r.change(t, r.own.id, "npm.proxyhost.websockets", npm.ProxyHostWebsocketsInput{Domain: m14hDomain, Websockets: true})
	r.leads(t, "ok")

	place := r.other.ips
	r.join(t, r.other, false)
	if !slices.Equal(r.other.ips, place) {
		t.Errorf("the host that came back is at %v, want its addresses from before, %v", r.other.ips, place)
	}
	r.online(t, r.members()...)
}

// keys are the keys that sign devices in, as text to compare.
func (r *m14hRun) keys(t *testing.T) string {
	t.Helper()
	return m3JSON(m14hGet[wire.JoinKeys](t, r, r.own.id, "headscale.key.list", wire.KeyListInput{}).Keys)
}

// m14hPurge takes Tailscale off a host with all that it remembers.
const m14hPurge = "sudo DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=120 purge -y -q tailscale >/dev/null && sudo rm -rf /var/lib/tailscale"

// joinFails: the server dies between the key of a join and its login, once for a host that has Tailscale and once for
// one that the join gives it. Neither has a trace of the network afterwards, and the next join goes through.
func (r *m14hRun) joinFails(t *testing.T) {
	r.logout(t, r.other)
	r.interrupted(t, false)
	if n := r.node(t, r.other); n.BackendState != "NeedsLogin" {
		t.Errorf("after the failed join %s is %s, want it signed out", r.other.name, m3JSON(n))
	}
	if prefs, err := r.other.cli(r.ctx, "debug", "prefs"); err != nil || strings.Contains(prefs, m14hDomain) {
		t.Errorf("after the failed join tailscaled remembers the server (%v):\n%s", err, prefs)
	}

	// Without its state the host will be another device, so the present one goes.
	r.change(t, r.own.id, "headscale.node.delete", wire.NodeInput{Node: r.device(t, r.other).ID})
	m3Run(r.ctx, t, r.other.vm, m14hPurge)
	r.interrupted(t, true)
	if out, _ := r.other.vm.Run(r.ctx, "dpkg-query -W -f '${Status}' tailscale 2>/dev/null"); strings.HasSuffix(out, " installed") {
		t.Errorf("the failed join left the package tailscale it had installed: %s", out)
	}
	r.join(t, r.other, true)
	r.online(t, r.members()...)
	r.meet(t)
}

// interrupted has the controller's host join, kills the server's container as soon as the join has made its key, and
// starts it again once the join has given up, since the key can only be deleted on a server that runs. The join has to
// fail and to leave neither the key nor a lock. One that was faster than the kill is taken back and tried again.
func (r *m14hRun) interrupted(t *testing.T, install bool) {
	t.Helper()
	const start = "sudo docker start " + m14hName
	t.Cleanup(func() { _, _ = r.own.vm.Run(r.ctx, start) })
	for try := 1; ; try++ {
		before := r.keys(t)
		id := r.start(t, "headscale.host.join", r.joinInput(r.other, install))
		watching, enough := context.WithCancel(r.ctx)
		killed := make(chan error, 1)
		go func() {
			for {
				// Once the key is there the step still reads it back, so it is the step that is waited for.
				made, err := r.stepDone(watching, id, "key")
				if made {
					_, err = r.own.vm.Run(r.ctx, "sudo docker kill "+m14hName)
				} else if err == nil {
					time.Sleep(20 * time.Millisecond)
					continue
				}
				killed <- err
				return
			}
		}()
		err := eventually(r.ctx, 5*time.Minute, func(ctx context.Context) error {
			ch, err := r.f.api.m3Change(ctx, id)
			if err == nil && ch.Error == nil && !m4xTerminal(ch.State) {
				err = fmt.Errorf("harness: the join is %s and has no error yet%s", ch.State, r.steps(id))
			}
			return err
		})
		enough()
		kill := <-killed
		m3Run(r.ctx, t, r.own.vm, start)
		if err != nil {
			t.Fatal(err)
		}
		ch, err := m4Settle(r.ctx, r.f.api, id)
		if err != nil {
			t.Fatalf("%v%s", err, r.steps(id))
		}
		if ch.State == core.StateCompleted && kill == nil && try < 3 {
			t.Logf("the join was done before the server died; trying again")
			r.logout(t, r.other)
			if install {
				m3Run(r.ctx, t, r.other.vm, m14hPurge)
			}
			continue
		}
		if kill != nil {
			t.Fatalf("the server was not killed between key and login: %v; the join ended %s: %s%s", kill, ch.State, m3JSON(ch.Error), r.steps(id))
		}
		if err := m14hxTakenBack(ch, "step login"); err != nil {
			t.Fatalf("%v%s", err, r.steps(id))
		}
		t.Logf("the join ended %s: %s", ch.State, ch.Error.Message)
		r.leads(t, "ok")
		if after := r.keys(t); after != before {
			t.Errorf("the failed join left the keys %s, want %s", after, before)
		}
		r.unlocked(t)
		return
	}
}

// start applies an action of the controller and answers the change's id while it is under way.
func (r *m14hRun) start(t *testing.T, action string, in any) string {
	t.Helper()
	p, err := m4Plan(r.ctx, r.f.api, "", action, in)
	if err != nil {
		t.Fatal(err)
	}
	path, err := actionPath("", action+"/v1", "apply")
	if err != nil {
		t.Fatal(err)
	}
	var ch Change
	if err := r.f.api.do(r.ctx, http.MethodPost, path, map[string]any{"planId": p.PlanID}, &ch); err != nil {
		t.Fatalf("apply %s: %v", action, err)
	}
	return ch.ID
}

// renew: every API key is deleted on the server, Darkpanel's too. The controller's service makes another one.
func (r *m14hRun) renew(t *testing.T) {
	api, mine := r.server(t)
	keys, err := api.APIKeys(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	r.forgetRenewal(t)
	keys = slices.DeleteFunc(keys, func(k hsapi.APIKey) bool { return k.Prefix == mine })
	for _, k := range append(keys, hsapi.APIKey{Prefix: mine}) {
		if err := api.DeleteAPIKey(r.ctx, k.Prefix); err != nil {
			t.Fatal(err)
		}
	}
	_, err = m14hAsk[wire.Nodes](r.ctx, r, r.own.id, "headscale.node.list", wire.NodeListInput{})
	m6nRefused(t, "a list without a key", err, errcode.HeadscaleNotReady, "")
	r.renewed(t)
}

// relays: a DERP server that Darkpanel installs on the other host becomes a relay of this network. Every client gets its
// address with the pin of its certificate, which no authority signed, and none has it after the undo.
func (r *m14hRun) relays(t *testing.T) {
	files, err := m14hDerperRelease(t.TempDir(), filepath.Join(*m2Flag, "darkpanel-"+versionN), *m5dDerperFlag)
	if err != nil {
		t.Fatal(err)
	}
	if err := copyTree(r.ctx, r.f.scanner, files, releaseDir+"/v"+versionN); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range m5dFirewallCommands() {
		m3Run(r.ctx, t, r.other.vm, cmd)
	}
	pin := m14hDo[derp.ServerInstalled](t, r, r.other.id, "derp.server.install", derp.ServerInstallInput{Mode: server.ModeIP, HostName: targetIPv4}).CertName
	err = eventually(r.ctx, 3*time.Minute, func(ctx context.Context) error {
		l, err := m14hAsk[derp.Servers](ctx, r, "", "derp.server.list", derp.ServerListInput{})
		if err == nil && !slices.ContainsFunc(l.Servers, func(s derp.ServerView) bool { return s.HostID == r.other.id && s.UnitActive && s.CertName == pin }) {
			err = fmt.Errorf("harness: the controller knows the relays %s, want the new one with the pin %s", m3JSON(l), pin)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	has := func(wantHost, wantPin string) {
		t.Helper()
		for _, p := range r.members() {
			err := eventually(r.ctx, 2*time.Minute, func(ctx context.Context) error {
				out, err := p.cli(ctx, "debug", "derp-map")
				if err != nil {
					return err
				}
				host, cert, err := m14hxRelay(out, "900")
				if err == nil && (host != wantHost || cert != wantPin) {
					err = fmt.Errorf("harness: its relay map has region 900 at %q with the pin %q, want %q and %q", host, cert, wantHost, wantPin)
				}
				return err
			})
			if err != nil {
				t.Errorf("%s: %v", p.name, err)
			}
		}
	}
	ch := r.change(t, "", "headscale.relays.set", wire.RelaysSetInput{HostID: r.own.id, Tailscale: true,
		Relays: []wire.RelayChoice{{HostID: r.other.id, RegionID: 900, Code: "home", Name: "Home"}}})
	has(targetIPv4, pin)
	r.online(t, r.members()...)
	r.undo(t, ch)
	has("", "")
	r.online(t, r.members()...)
}

// update: a server of the release before gets the pinned one and keeps everybody. The undo goes back to the old release
// and keeps who came after the update.
func (r *m14hRun) update(t *testing.T) {
	old := r.n.image(t, "headscale-previous")
	m6nPull(r.ctx, t, r.own.vm, old)
	// Darkpanel deploys the pinned release alone. Start makes a container anew that is not the one of its record.
	r.set(t, r.own.vm, paths.Production().AgentDB(), "UPDATE headscale_server SET image = '"+old+"' WHERE id = 1")
	before := r.restart(t)
	if before.Image != old || before.Version == "" || !strings.Contains(old, ":"+before.Version+"@") {
		t.Fatalf("the server runs %s of %s, want %s", before.Version, before.Image, old)
	}
	runs := func(image string, peers ...*m14hPeer) {
		t.Helper()
		if st := r.status(t); st.Image != image || !strings.Contains(image, ":"+st.Version+"@") || st.Phase != wire.PhaseReady || st.Key != wire.KeyOK {
			t.Fatalf("the server is %s, want it to run %s", m3JSON(st), image)
		}
		r.leads(t, "ok")
		r.online(t, peers...)
	}
	runs(old, r.members()...)
	who := m14hxWho(r.nodes(t))

	ch := r.change(t, r.own.id, "headscale.server.update", wire.UpdateInput{})
	var out wire.Updated
	if err := json.Unmarshal(ch.Output, &out); err != nil || out.From != before.Version || !strings.Contains(headscale.Image, ":"+out.To+"@") {
		t.Errorf("headscale.server.update answered %s (%v), want it to go from %s to the release of %s", ch.Output, err, before.Version, headscale.Image)
	}
	runs(headscale.Image, r.members()...)
	m12Same(t, "the devices after the update", m14hxWho(r.nodes(t)), who)

	phone := r.machine(t, "phone")
	r.signInWith(t, phone, r.key(t, wire.KeyCreateInput{Tags: []string{m14hTag}, ExpiresInSeconds: 3600}))
	who = m14hxWho(r.nodes(t))
	r.undo(t, ch)
	runs(old, append(r.members(), phone)...)
	m12Same(t, "the devices after the undo of the update", m14hxWho(r.nodes(t)), who)

	r.change(t, r.own.id, "headscale.server.update", wire.UpdateInput{})
	runs(headscale.Image, append(r.members(), phone)...)
	r.change(t, r.own.id, "headscale.node.delete", wire.NodeInput{Node: r.device(t, phone).ID})
	r.discard(t, phone)
}

// restore: the server's data is gone and comes back from a backup that is older than its API key.
func (r *m14hRun) restore(t *testing.T) {
	const plan = "m14h"
	r.b.waitUsable(t, "backups")
	repo := r.b.sftpDestination(t)
	r.b.reachable(t, repo)
	r.b.repository(t, repo)
	r.b.plan(t, plan, repo, m12Never, backups.Sources{Volumes: []backups.VolumeSource{{Name: m14hVolume, StopContainers: true}}})
	snapshot := m12Snapshot(t, r.b.runNow(t, plan, 10*time.Minute), "volume")
	r.leads(t, "ok")
	who := m14hxWho(r.nodes(t))

	r.change(t, r.own.id, "headscale.apikey.renew", wire.APIKeyInput{Force: true})
	r.forgetRenewal(t)
	m3dDocker(r.ctx, t, r.own.vm, "rm", "-f", m14hName)
	m3dDocker(r.ctx, t, r.own.vm, "volume", "rm", m14hVolume)
	if st := r.status(t); st.Container != wire.ContainerMissing || !st.DataMissing {
		t.Errorf("without container and data the server is %s", m3JSON(st))
	}
	_, err := m4Plan(r.ctx, r.f.api, r.own.id, "headscale.server.restart", wire.RestartInput{})
	m6nRefused(t, "a start without data", err, errcode.HeadscaleDataMissing, m14hVolume)

	r.change(t, r.own.id, "docker.volume.create", docker.VolumeCreateInput{Name: m14hVolume})
	r.b.stepUp(t)
	r.change(t, r.own.id, "backups.restore.inplace", backups.RestoreInplaceInput{Repo: repo, Snapshot: snapshot, Kind: "volume"})
	r.restart(t)
	r.renewed(t)
	m12Same(t, "the devices after the restore", m14hxWho(r.nodes(t)), who)
	r.online(t, r.members()...)
	r.leads(t, "ok")
}

// m14hNginx is the nginx example of the user guide: a proxy of the admin's own on the server's host.
const m14hNginx = `map $http_upgrade $connection_upgrade {
    default upgrade;
    ''      close;
}

server {
    listen 443 ssl;
    server_name hs.example.com;

    ssl_certificate     /etc/letsencrypt/live/hs.example.com/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/hs.example.com/privkey.pem;

    location / {
        proxy_pass http://172.31.254.242:8080;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection $connection_upgrade;
        proxy_buffering off;
    }
}
`

// ownProxy: Nginx Proxy Manager is given up for the nginx of the host's own distribution with the guide's example. A host
// joins through it. Without the lines for the upgrade no device could, which the server's name shows.
func (r *m14hRun) ownProxy(t *testing.T) {
	const (
		certs = "/etc/nginx/m14h"
		conf  = "/etc/nginx/conf.d/headscale.conf"
	)
	held := fmt.Sprintf("%s/live/npm-%d/", m12VolumeDir("darkpanel-npm-letsencrypt"), r.certificate(t))
	address := r.status(t).Address
	if out := m14hDo[wire.Unpublished](t, r, "", "headscale.server.unpublish", r.at()); out.Domain != m14hDomain {
		t.Errorf("headscale.server.unpublish answered %q, want %s", out.Domain, m14hDomain)
	}
	m3dDocker(r.ctx, t, r.own.vm, "stop", m6nNPMName)
	t.Cleanup(func() {
		m3Run(r.ctx, t, r.own.vm, "sudo systemctl disable --now nginx; sudo docker start "+m6nNPMName)
		if err := eventually(r.ctx, 3*time.Minute, func(ctx context.Context) error {
			_, err := r.own.vm.Run(ctx, "curl -fsS --max-time 10 -o /dev/null http://127.0.0.1:81/api/")
			return err
		}); err != nil {
			t.Errorf("Nginx Proxy Manager does not come back: %v", err)
		}
	})
	const apt = "DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=120 -y -q "
	r.b.retry(t, apt+"update >/dev/null && "+apt+"install nginx >/dev/null")
	r.b.root(t, "install -d -m 0700 "+certs+" && cp -L "+held+"fullchain.pem "+held+"privkey.pem "+certs+"/")
	example := strings.NewReplacer("/etc/letsencrypt/live/hs.example.com", certs, "hs.example.com", m14hDomain, "172.31.254.242", address).Replace(m14hNginx)
	serve := func(config string) {
		r.b.put(t, conf, "0644", []byte(config))
		r.b.root(t, "nginx -t && systemctl reload-or-restart nginx")
	}
	serve(m14hxWithout(example, "proxy_set_header Upgrade", "proxy_set_header Connection"))
	r.leads(t, "upgrade")
	serve(example)
	if s := r.leads(t, "ok"); s.Proxy != wire.ProxyOwn {
		t.Errorf("the server counts as published through %q, want %q", s.Proxy, wire.ProxyOwn)
	}
	r.logout(t, r.other)
	r.join(t, r.other, false)
	r.online(t, r.members()...)
}

// publish goes back to Nginx Proxy Manager, with the certificate it still has: only so many are given for a name in a
// week.
func (r *m14hRun) publish(t *testing.T) {
	before := r.certificate(t)
	if out := m14hDo[wire.Deployed](t, r, "", "headscale.server.publish", r.at()); out.URL != m14hURL {
		t.Errorf("headscale.server.publish answered %q, want %s", out.URL, m14hURL)
	}
	if s := r.leads(t, "ok"); s.Proxy != wire.ProxyNPM {
		t.Errorf("the server counts as published through %q, want %q", s.Proxy, wire.ProxyNPM)
	}
	if after := r.certificate(t); after != before || !slices.ContainsFunc(r.n.listProxyHosts(t), func(h npm.ProxyHostView) bool {
		return slices.Contains(h.Domains, m14hDomain) && h.CertificateID == before && h.Websockets
	}) {
		t.Errorf("the certificate is %d and the proxy hosts %s, want one for %s with the certificate %d from before", after, m3JSON(r.n.listProxyHosts(t)), m14hDomain, before)
	}
	r.online(t, r.members()...)
}

// removeAndReuse: a server that was removed is deployed again with the data it left. Its devices come back by
// themselves, and nobody else's API key works on it.
func (r *m14hRun) removeAndReuse(t *testing.T) {
	who := m14hxWho(r.nodes(t))
	r.server(t) // leaves an API key that Darkpanel does not know
	r.change(t, "", "headscale.server.unpublish", r.at())
	if out := m14hDo[wire.Removed](t, r, r.own.id, "headscale.server.remove", wire.RemoveInput{}); out.KeptVolume != m14hVolume {
		t.Errorf("headscale.server.remove answered %s, want it to keep %s", m3JSON(out), m14hVolume)
	}
	if st := r.status(t); st.Deployed || st.KeptData == nil || st.KeptData.Domain != m14hDomain || !st.KeptData.Usable {
		t.Errorf("after the removal the host has %s, want the data of %s to use again", m3JSON(st), m14hDomain)
	}
	in := r.deployInput()
	in.UseExisting = true
	r.change(t, "", "headscale.server.deploy", in)
	r.leads(t, "ok")
	m12Same(t, "the devices of the kept data", m14hxWho(r.nodes(t)), who)
	r.online(t, r.members()...)
	var keys []json.RawMessage
	out := m3dDocker(r.ctx, t, r.own.vm, "exec", m14hName, "headscale", "apikeys", "list", "--output", "json")
	if err := json.Unmarshal([]byte(out), &keys); err != nil || len(keys) != 1 {
		t.Errorf("the server knows %d API keys, want Darkpanel's alone (%v): %s", len(keys), err, out)
	}
}

// reboot: after a reboot of the server's host everything is as before, though nobody touches anything.
func (r *m14hRun) reboot(t *testing.T) {
	if err := r.own.vm.Reboot(r.ctx); err != nil {
		t.Fatal(err)
	}
	r.leads(t, "ok")
	// NPM serves the name some time before its API answers, which the next step needs.
	r.proxyReady(t)
	r.running(t, r.own)
	r.running(t, r.other)
	r.online(t, r.members()...)
	r.meet(t)
}

// serverGone: server and data are removed under a network in use. A host leaves it though nobody answers for it, and one
// that still believes in it is told apart. Both join the next server of the same name.
func (r *m14hRun) serverGone(t *testing.T) {
	r.change(t, "", "headscale.server.unpublish", r.at())
	if out := m14hDo[wire.Removed](t, r, r.own.id, "headscale.server.remove", wire.RemoveInput{DeleteData: true}); out.KeptVolume != "" {
		t.Errorf("headscale.server.remove answered %s, want no data left", m3JSON(out))
	}
	if r.laptop != nil {
		r.discard(t, r.laptop)
		r.laptop = nil
	}
	r.logout(t, r.other)
	if n := r.node(t, r.other); n.ControlServer == m14hURL {
		t.Errorf("after its logout %s still names %s", r.other.name, n.ControlServer)
	}
	r.change(t, "", "headscale.server.deploy", r.deployInput())
	r.leads(t, "ok")
	l := m14hGet[wire.Hosts](t, r, "", "headscale.host.list", r.at())
	want := map[string]string{r.own.id: wire.HostElsewhere, r.other.id: wire.HostReady}
	got := map[string]string{}
	for _, h := range l.Hosts {
		got[h.HostID] = h.State
	}
	if !maps.Equal(got, want) {
		t.Errorf("towards the new server the hosts are %s, want %s", m3JSON(l), m3JSON(want))
	}
	r.logout(t, r.own)
	r.join(t, r.other, false)
	r.join(t, r.own, false)
	r.online(t, r.own, r.other)
	r.meet(t)
}

// uninstall: Darkpanel goes from the server's host, and the server stays and serves: a device signs in with a key made
// before. Installed again, Darkpanel takes the server over at its address, with its devices.
func (r *m14hRun) uninstall(t *testing.T) {
	key := r.key(t, wire.KeyCreateInput{Tags: []string{m14hTag}, ExpiresInSeconds: 3600})
	address, who := r.status(t).Address, m14hxWho(r.nodes(t))
	const objects = "sudo docker inspect -f '{{.Id}} {{.State.StartedAt}}' " + m14hName + " && sudo docker network inspect -f '{{.Id}}' " + m14hName +
		" && sudo docker volume inspect -f '{{.CreatedAt}}' " + m14hVolume
	before := m3Run(r.ctx, t, r.own.vm, objects)
	if out, err := r.own.vm.Run(r.ctx, "sudo darkpanel uninstall --yes"); err != nil {
		t.Fatalf("uninstall: %v\n%s", err, out)
	}
	m12Same(t, "the container, the network and the volume after the uninstall", m3Run(r.ctx, t, r.own.vm, objects), before)
	m3Run(r.ctx, t, r.other.vm, "curl -fsS --max-time 10 "+m14hURL+"/health")
	tablet := r.machine(t, "tablet")
	r.signInWith(t, tablet, key)

	r.change(t, "", "core.host.revoke", core.HostIDInput{HostID: r.own.id})
	var grant core.EnrollmentGrant
	if _, err := r.f.api.Apply(r.ctx, "", "core.host.token/v1", core.HostTokenInput{HostID: r.own.id, ControllerAddress: agentAddress}, &grant); err != nil {
		t.Fatal(err)
	}
	writeToken(r.ctx, t, r.own.vm, grant.Token)
	installRole(r.ctx, t, r.own.vm, versionN, "--role agent --token-file "+enrollFile)
	removeToken(r.ctx, t, r.own.vm)
	waitHosts(r.ctx, t, r.f, 2*time.Minute, hostsAt(versionN, r.own.id, r.other.id))
	r.b.waitUsable(t, "headscale")

	// The proxy still forwards to the server, and Darkpanel no longer knows that it is its own.
	in := r.deployInput()
	in.Proxy, in.UseExisting = wire.ProxyOwn, true
	r.change(t, "", "headscale.server.deploy", in)
	r.leads(t, "ok")
	if st := r.status(t); st.Address != address {
		t.Errorf("the server that was taken over is at %s, want %s", st.Address, address)
	}
	r.online(t, r.own, r.other, tablet)
	added := r.device(t, tablet)
	m12Same(t, "the devices from before the uninstall",
		m14hxWho(slices.DeleteFunc(r.nodes(t), func(n wire.Node) bool { return n.ID == added.ID })), who)
	r.meet(t)
}
