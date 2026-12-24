//go:build harness

package harness

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/derp/artifact"
	"github.com/darkraise/darkpanel/internal/modules/headscale"
	"github.com/darkraise/darkpanel/internal/modules/headscale/hsapi"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
	"github.com/darkraise/darkpanel/internal/modules/npm"
	"github.com/darkraise/darkpanel/internal/modules/tailscale"
	"github.com/darkraise/darkpanel/internal/modules/tailscale/link"
	"github.com/darkraise/darkpanel/internal/paths"
	"github.com/darkraise/darkpanel/internal/update"
	"github.com/darkraise/darkpanel/test/harness/release"
	"github.com/darkraise/darkpanel/test/harness/vm"
)

const (
	m14hName   = "darkpanel-headscale" // of the server's container and of its network
	m14hVolume = m14hName + "-data"
	m14hDomain = "hs.example.test"
	m14hURL    = "https://" + m14hDomain
	m14hTag    = "tag:server"
	m14hPerson = "alice" // the user who owns the laptop

	// m14hBundle is where every system keeps the certificate authorities it trusts, the laptop's image too.
	m14hBundle = "/etc/ssl/certs/ca-certificates.crt"
	// m14hSettings leave a laptop's container without a firewall and DNS settings of Tailscale's, which it does not need.
	m14hSettings = "--accept-dns=false --netfilter-mode=off"
)

var (
	// m14hLink is the link that a device shows which wants to sign in.
	m14hLink   = regexp.MustCompile(regexp.QuoteMeta(m14hURL) + `/register/\S+`)
	m14hAPIKey = regexp.MustCompile(`^hskey-api-([A-Za-z0-9_-]{12})-[A-Za-z0-9_-]{64}$`)
)

// m14hRun is what the steps of TestM14Headscale share.
type m14hRun struct {
	ctx context.Context
	f   *fleet
	n   *m6nRun // Nginx Proxy Manager with its certificate authority, as in TestM6NPM
	b   *m12Run // the backups of the agent's host, as in TestM12

	own, other *m14hPeer // the server's own host, and the controller's
	laptop     *m14hPeer // nil until it is in the network
}

// m14hPeer is a member of the server's network: a host of the fleet, or a person's machine, which is a container on the
// controller's host with a network interface of its own.
type m14hPeer struct {
	name      string
	vm        *vm.VM
	id        string   // a host's id at the controller
	container string   // a person's machine
	ips       []string // its addresses in the network, IPv4 first
}

// cli runs Tailscale's command line on p.
func (p *m14hPeer) cli(ctx context.Context, args ...string) (string, error) {
	words := []string{"sudo"}
	if p.container != "" {
		words = append(words, "docker", "exec", p.container)
	}
	return p.vm.Run(ctx, m3dxShell(slices.Concat(words, []string{"tailscale"}, args)...))
}

// inside runs a program of the machine that p is on, with p's network.
func (p *m14hPeer) inside(ctx context.Context, program string) (string, error) {
	if p.container != "" {
		program = "nsenter -n -t $(docker inspect -f '{{.State.Pid}}' " + p.container + ") " + program
	}
	return p.vm.Run(ctx, "sudo sh -c "+m3Quote(program))
}

// m14hState is what tailscaled says of its machine.
type m14hState struct {
	BackendState string
	TailscaleIPs []string
	Health       []string
	Peer         map[string]struct{ HostName, CurAddr, Relay string }
}

func (p *m14hPeer) state(ctx context.Context) (st m14hState, err error) {
	out, err := p.cli(ctx, "status", "--json")
	if err == nil {
		err = json.Unmarshal([]byte(out), &st)
	}
	return st, err
}

// m14hNode is what tailscale.status says of a host's place in a network.
type m14hNode struct {
	Version, BackendState, ControlServer string
	Self                                 *struct {
		Addresses []string
		NodeKey   string
	}
}

// m14hLogin is the input of tailscale.node.login at a control server of one's own.
type m14hLogin struct {
	AuthKey     string `json:"authKey"`
	LoginServer string `json:"loginServer"`
	Relogin     bool   `json:"relogin,omitempty"`
}

// m14hAsk reads on host, or on the controller when host is empty.
func m14hAsk[Out any](ctx context.Context, r *m14hRun, host, action string, in any) (out Out, err error) {
	err = r.f.api.Read(ctx, host, action+"/v1", in, &out)
	return out, err
}

// m14hGet is m14hAsk for a read that has to answer.
func m14hGet[Out any](t *testing.T, r *m14hRun, host, action string, in any) Out {
	t.Helper()
	out, err := m14hAsk[Out](r.ctx, r, host, action, in)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// m14hDo completes a change and answers its output.
func m14hDo[Out any](t *testing.T, r *m14hRun, host, action string, in any) (out Out) {
	t.Helper()
	ch := r.change(t, host, action, in)
	if err := json.Unmarshal(ch.Output, &out); err != nil {
		t.Fatalf("%s answered %s: %v", action, ch.Output, err)
	}
	return out
}

// change completes a change, or tells how far it got.
func (r *m14hRun) change(t *testing.T, host, action string, in any) Change {
	t.Helper()
	began := time.Now()
	ch, err := m4ApplySettled(r.ctx, r.f.api, host, action, in)
	if err == nil && ch.State != core.StateCompleted {
		err = fmt.Errorf("harness: change %s ended %s, want %s: %s", ch.ID, ch.State, core.StateCompleted, m3JSON(ch.Error))
	}
	if err != nil {
		t.Fatalf("%s: %v%s", action, err, r.steps(ch.ID))
	}
	t.Logf("%s completed after %s", action, time.Since(began).Round(100*time.Millisecond))
	return ch
}

// fails requires that a change ends without success for a reason with these words in it, and leaves nothing in doubt.
func (r *m14hRun) fails(t *testing.T, host, action string, in any, words string) Change {
	t.Helper()
	ch, err := m4ApplySettled(r.ctx, r.f.api, host, action, in)
	if err == nil {
		err = m14hxTakenBack(ch, words)
	}
	if err != nil {
		t.Fatalf("%s: %v%s", action, err, r.steps(ch.ID))
	}
	return ch
}

// m14hxTakenBack accepts a change that failed for a reason with these words in it. A composite that took back what it had
// done ends reverted, and every other change failed.
func m14hxTakenBack(ch Change, words string) error {
	reason := ""
	if ch.Error != nil {
		reason = ch.Error.Code + ": " + ch.Error.Message
	}
	if ch.State != core.StateFailed && ch.State != core.StateReverted {
		return fmt.Errorf("harness: change %s ended %s (%s), want it failed or reverted", ch.ID, ch.State, reason)
	}
	if !strings.Contains(reason, words) {
		return fmt.Errorf("harness: change %s ended %s for the reason %q, want one with %q", ch.ID, ch.State, reason, words)
	}
	return nil
}

// steps tells how far the steps of a composite got; "" for every other change.
func (r *m14hRun) steps(id string) string {
	ctx, cancel := w10hxDiagnosticContext(r.ctx)
	defer cancel()
	var l struct{ Steps []core.StepView }
	if id == "" || r.f.api.do(ctx, http.MethodGet, "/api/v1/changes/"+url.PathEscape(id)+"/steps", nil, &l) != nil {
		return ""
	}
	var b strings.Builder
	for _, s := range l.Steps {
		fmt.Fprintf(&b, "\n  step %s (%s): %s", s.ID, s.Action.Name, s.State)
		if s.Error != nil {
			fmt.Fprintf(&b, ": %s: %s", s.Error.Code, s.Error.Message)
		}
	}
	return b.String()
}

// stepDone reports whether a step of a composite has completed.
func (r *m14hRun) stepDone(ctx context.Context, id, step string) (bool, error) {
	var l struct{ Steps []core.StepView }
	if err := r.f.api.do(ctx, http.MethodGet, "/api/v1/changes/"+url.PathEscape(id)+"/steps", nil, &l); err != nil {
		return false, err
	}
	return slices.ContainsFunc(l.Steps, func(s core.StepView) bool {
		return s.ID == step && (s.State == core.StepApplied || s.State == core.StepConfirmed)
	}), nil
}

func (r *m14hRun) undo(t *testing.T, ch Change) {
	t.Helper()
	if err := m4Undo(r.ctx, r.f.api, ch.ID); err != nil {
		var ended *m4UndoError
		if errors.As(err, &ended) {
			err = fmt.Errorf("%w: %s", err, m3JSON(ended.Change.Error))
		}
		t.Fatalf("%v%s", err, r.steps(ch.ID))
	}
}

// took is how long the change id was under way.
func (r *m14hRun) took(t *testing.T, id string) time.Duration {
	t.Helper()
	var c struct{ CreatedAt, UpdatedAt time.Time }
	if err := r.f.api.do(r.ctx, http.MethodGet, "/api/v1/changes/"+url.PathEscape(id), nil, &c); err != nil {
		t.Fatal(err)
	}
	return c.UpdatedAt.Sub(c.CreatedAt)
}

// status is what the server's host says of the server.
func (r *m14hRun) status(t *testing.T) wire.Status {
	t.Helper()
	return m14hGet[wire.Status](t, r, r.own.id, "headscale.server.status", wire.StatusInput{})
}

// at is the input that names the server by its host.
func (r *m14hRun) at() wire.HostInput { return wire.HostInput{HostID: r.own.id} }

// leads waits until the controller finds that the server's name leads to what want says, "ok" for the server itself.
func (r *m14hRun) leads(t *testing.T, want string) (s wire.Server) {
	t.Helper()
	err := eventually(r.ctx, 2*time.Minute, func(ctx context.Context) (err error) {
		s, err = r.check(ctx, want)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// proxyReady waits until the API of Nginx Proxy Manager answers.
func (r *m14hRun) proxyReady(t *testing.T) {
	t.Helper()
	if err := eventually(r.ctx, 3*time.Minute, func(ctx context.Context) error {
		st, err := m14hAsk[npm.InstanceStatus](ctx, r, r.own.id, "npm.instance.status", npm.StatusInput{})
		if err == nil && (!st.Running || !st.APIReady) {
			err = fmt.Errorf("harness: Nginx Proxy Manager runs: %t, its API answers: %t", st.Running, st.APIReady)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// check has the controller read the server and its name now. Of a host that it cannot read, and of a name whose server
// does not answer, it tells what it last knew.
func (r *m14hRun) check(ctx context.Context, want string) (wire.Server, error) {
	s, err := m14hAsk[wire.Server](ctx, r, "", "headscale.server.check", r.at())
	if err == nil && (s.Error != "" || !s.Healthy || s.Public.State != want) {
		err = fmt.Errorf("harness: the state of %s is %q (%s), want %q; its container is %q, healthy %t, behind %q; of the host: %q",
			m14hDomain, s.Public.State, s.Public.Detail, want, s.Container, s.Healthy, s.Proxy, s.Error)
	}
	return s, err
}

// nodes are the devices that the server knows.
func (r *m14hRun) nodes(t *testing.T) []wire.Node {
	t.Helper()
	return m14hGet[wire.Nodes](t, r, r.own.id, "headscale.node.list", wire.NodeListInput{}).Nodes
}

// device is what the server says of p.
func (r *m14hRun) device(t *testing.T, p *m14hPeer) wire.Node {
	t.Helper()
	nodes := r.nodes(t)
	i := slices.IndexFunc(nodes, func(n wire.Node) bool { return slices.Equal(n.Addresses, p.ips) })
	if i < 0 {
		t.Fatalf("the server knows no device at the addresses %v of %s: %s", p.ips, p.name, m3JSON(nodes))
	}
	return nodes[i]
}

// m14hxWho tells who devices are, a line for each, without what changes by itself.
func m14hxWho(nodes []wire.Node) string {
	lines := make([]string, len(nodes))
	for i, n := range nodes {
		lines[i] = fmt.Sprintf("%s %s of %q %v at %v with %s", n.ID, n.Name, n.User, n.Tags, n.Addresses, n.NodeKey)
	}
	slices.Sort(lines)
	return strings.Join(lines, "\n")
}

// members are the hosts, and the laptop once it is in the network.
func (r *m14hRun) members() []*m14hPeer {
	if r.laptop == nil {
		return []*m14hPeer{r.own, r.other}
	}
	return []*m14hPeer{r.own, r.other, r.laptop}
}

// needLaptop ends a step without the laptop, which the step manage signs in.
func (r *m14hRun) needLaptop(t *testing.T) {
	t.Helper()
	if r.laptop == nil {
		t.Fatal("the step manage left no laptop in the network")
	}
}

// running waits until p is in the network, at the addresses it had when it had any, and takes these down.
func (r *m14hRun) running(t *testing.T, p *m14hPeer) {
	t.Helper()
	began := time.Now()
	var st m14hState
	err := eventually(r.ctx, 2*time.Minute, func(ctx context.Context) (err error) {
		if st, err = p.state(ctx); err == nil && (st.BackendState != "Running" || len(st.TailscaleIPs) != 2) {
			err = fmt.Errorf("harness: tailscaled is %s with the addresses %v, health %q", st.BackendState, st.TailscaleIPs, st.Health)
		}
		return err
	})
	if err != nil {
		t.Fatalf("%s: %v", p.name, err)
	}
	if p.ips != nil && !slices.Equal(st.TailscaleIPs, p.ips) {
		t.Fatalf("%s has the addresses %v, want those it had, %v", p.name, st.TailscaleIPs, p.ips)
	}
	p.ips = st.TailscaleIPs
	t.Logf("%s is in the network at %v after %s, health %q", p.name, p.ips, time.Since(began).Round(100*time.Millisecond), st.Health)
}

// online waits until the server counts peers as connected at their addresses.
func (r *m14hRun) online(t *testing.T, peers ...*m14hPeer) {
	t.Helper()
	err := eventually(r.ctx, 3*time.Minute, func(ctx context.Context) error {
		l, err := m14hAsk[wire.Nodes](ctx, r, r.own.id, "headscale.node.list", wire.NodeListInput{})
		if err != nil {
			return err
		}
		for _, p := range peers {
			if !slices.ContainsFunc(l.Nodes, func(n wire.Node) bool { return n.Online && slices.Equal(n.Addresses, p.ips) }) {
				return fmt.Errorf("harness: the server does not count %s at %v as connected: %s", p.name, p.ips, m3JSON(l.Nodes))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// meet waits until the two hosts reach each other at both their addresses.
func (r *m14hRun) meet(t *testing.T) {
	t.Helper()
	for _, way := range [][2]*m14hPeer{{r.own, r.other}, {r.other, r.own}} {
		from, to := way[0], way[1]
		began := time.Now()
		for _, addr := range to.ips {
			err := eventually(r.ctx, 2*time.Minute, func(ctx context.Context) error {
				_, err := from.inside(ctx, "ping -c 1 -W 2 "+addr)
				return err
			})
			if err != nil {
				st, _ := from.state(r.ctx)
				t.Fatalf("%s does not reach %s at %s: %v; its peers are %s", from.name, to.name, addr, err, m3JSON(st.Peer))
			}
		}
		t.Logf("%s reaches %s after %s", from.name, to.name, time.Since(began).Round(100*time.Millisecond))
	}
}

// restartClients restarts tailscaled on hosts, which have to be in the network again at the same addresses.
func (r *m14hRun) restartClients(t *testing.T, hosts ...*m14hPeer) {
	t.Helper()
	for _, h := range hosts {
		m3Run(r.ctx, t, h.vm, "sudo systemctl restart tailscaled")
	}
	for _, h := range hosts {
		r.running(t, h)
	}
}

// stop stops the server's container by hand. It runs again when the step ends, however that does.
func (r *m14hRun) stop(t *testing.T) {
	t.Helper()
	m3dDocker(r.ctx, t, r.own.vm, "stop", m14hName)
	t.Cleanup(func() { _, _ = r.own.vm.Run(r.ctx, "sudo docker start "+m14hName) })
	if st := r.status(t); st.Container != wire.ContainerStopped || st.Healthy {
		t.Errorf("the status of a stopped server is %s", m3JSON(st))
	}
}

// restart is the button Start, and Restart, of the server's page.
func (r *m14hRun) restart(t *testing.T) wire.Status {
	t.Helper()
	st := m14hDo[wire.Status](t, r, r.own.id, "headscale.server.restart", wire.RestartInput{})
	if !st.Healthy {
		t.Fatalf("the restarted server is %s", m3JSON(st))
	}
	return st
}

// join adds a host to the network.
func (r *m14hRun) join(t *testing.T, h *m14hPeer, install bool) {
	t.Helper()
	out := m14hDo[wire.Joined](t, r, "", "headscale.host.join", r.joinInput(h, install))
	if h.ips = out.Addresses; len(h.ips) != 2 {
		t.Fatalf("headscale.host.join of %s answered %s, want two addresses", h.name, m3JSON(out))
	}
	t.Logf("%s is in the network as %s at %v", h.name, out.DNSName, h.ips)
}

func (r *m14hRun) joinInput(h *m14hPeer, install bool) wire.JoinInput {
	return wire.JoinInput{ServerHostID: r.own.id, HostID: h.id, Tags: []string{m14hTag}, Install: install}
}

// logout is the button "Log out" of a host's Tailscale tab. The panel listens at the address that the controller's host
// has in the network, so its guard refuses that until a person overrides it.
func (r *m14hRun) logout(t *testing.T, h *m14hPeer) {
	t.Helper()
	r.change(t, h.id, "tailscale.node.logout", tailscale.LogoutInput{Guarded: core.Guarded{Overrides: []string{link.GuardID}}})
	if n := r.node(t, h); n.BackendState != "NeedsLogin" || n.Self != nil {
		t.Fatalf("after its logout %s is %s", h.name, m3JSON(n))
	}
}

func (r *m14hRun) node(t *testing.T, h *m14hPeer) (n m14hNode) {
	t.Helper()
	if err := r.f.api.Resource(r.ctx, h.id, "tailscale.status", &n); err != nil {
		t.Fatal(err)
	}
	return n
}

// key makes a key that signs devices in. Its text is taken once, after the change has ended.
func (r *m14hRun) key(t *testing.T, in wire.KeyCreateInput) string {
	t.Helper()
	var k wire.NewJoinKey
	r.b.take(t, r.change(t, r.own.id, "headscale.key.create", in).ID, &k)
	if k.Key == "" {
		t.Fatal("headscale.key.create ended without a key")
	}
	return k.Key
}

// server answers a client of the server's own interface, with an API key that its container makes, and the prefix that
// names this key.
func (r *m14hRun) server(t *testing.T) (api *hsapi.V1, prefix string) {
	t.Helper()
	key := strings.TrimSpace(m3dDocker(r.ctx, t, r.own.vm, "exec", m14hName, "headscale", "apikeys", "create", "--expiration", "2h"))
	form := m14hAPIKey.FindStringSubmatch(key)
	if form == nil {
		t.Fatalf("headscale apikeys create printed %d characters that are no API key", len(key))
	}
	return hsapi.New("http://"+r.status(t).Address+":8080", key, r.own.vm.DialContext), form[1]
}

// machine starts a person's machine, which is in no network yet.
func (r *m14hRun) machine(t *testing.T, name string) *m14hPeer {
	t.Helper()
	p := &m14hPeer{name: "the " + name, vm: r.other.vm, container: "m14h-" + name}
	image := r.n.image(t, "tailscale")
	m6nPull(r.ctx, t, p.vm, image)
	m3dDocker(r.ctx, t, p.vm, "run", "-d", "--name", p.container, "--hostname", name, "--cap-add", "NET_ADMIN", "--device", "/dev/net/tun",
		"--add-host", m14hDomain+":"+agentIPv4, "-v", m14hBundle+":"+m14hBundle+":ro", "-v", p.container+":/var/lib/tailscale",
		"--entrypoint", "tailscaled", image, "--state=/var/lib/tailscale/tailscaled.state")
	m3dWaitRunning(r.ctx, t, p.vm, p.container)
	return p
}

// discard takes a person's machine away.
func (r *m14hRun) discard(t *testing.T, p *m14hPeer) {
	t.Helper()
	m3dDocker(r.ctx, t, p.vm, "rm", "-f", p.container)
	m3dDocker(r.ctx, t, p.vm, "volume", "rm", p.container)
}

// signIn starts the sign-in that the user guide tells a person to make, and answers the link it shows.
func (r *m14hRun) signIn(t *testing.T, p *m14hPeer) (link string) {
	t.Helper()
	const shown = "/tmp/sign-in"
	exec := "sudo docker exec " + p.container + " "
	m3Run(r.ctx, t, p.vm, exec+"rm -f "+shown)
	m3Run(r.ctx, t, p.vm, "sudo docker exec -d "+p.container+" sh -c "+m3Quote("tailscale login --login-server "+m14hURL+" "+m14hSettings+" >"+shown+" 2>&1"))
	err := eventually(r.ctx, time.Minute, func(ctx context.Context) error {
		text, err := p.vm.Run(ctx, exec+"cat "+shown)
		if link = m14hLink.FindString(text); link == "" {
			return errors.Join(fmt.Errorf("harness: tailscale login shows %q, want a link", text), err)
		}
		return nil
	})
	if err != nil {
		st, _ := p.state(r.ctx)
		t.Fatalf("%s: %v; tailscaled: %s", p.name, err, m3JSON(st))
	}
	return link
}

// signInWith signs a person's machine in with a key.
func (r *m14hRun) signInWith(t *testing.T, p *m14hPeer, key string) {
	t.Helper()
	const file = "/tmp/key"
	if _, err := p.vm.RunInput(r.ctx, "sudo docker exec -i "+p.container+" sh -c 'cat >"+file+"'", strings.NewReader(key)); err != nil {
		t.Fatal(err)
	}
	args := append([]string{"login", "--login-server", m14hURL, "--auth-key", "file:" + file, "--timeout", "1m"}, strings.Fields(m14hSettings)...)
	if out, err := p.cli(r.ctx, args...); err != nil {
		t.Fatalf("%s does not get in with a key: %v\n%s", p.name, err, out)
	}
	r.running(t, p)
}

// setPolicy gives the server another access policy.
func (r *m14hRun) setPolicy(t *testing.T, text string) Change {
	t.Helper()
	return r.change(t, r.own.id, "headscale.policy.set", wire.PolicySetInput{Base: r.policy(t).Hash, Text: text})
}

func (r *m14hRun) policy(t *testing.T) wire.Policy {
	t.Helper()
	return m14hGet[wire.Policy](t, r, r.own.id, "headscale.policy.get", wire.PolicyInput{})
}

// m14hCacheLine names the attribute with which a device keeps its addresses while the server is down.
const m14hCacheLine = "cache-network-maps"

// m14hxWithout is text without the lines that hold any of words.
func m14hxWithout(text string, words ...string) string {
	return strings.Join(slices.DeleteFunc(strings.SplitAfter(text, "\n"), func(line string) bool {
		return slices.ContainsFunc(words, func(w string) bool { return strings.Contains(line, w) })
	}), "")
}

// certificate is the one certificate that Nginx Proxy Manager holds for the server's name.
func (r *m14hRun) certificate(t *testing.T) int {
	t.Helper()
	ids := r.certificates(t)
	if len(ids) != 1 {
		t.Fatalf("Nginx Proxy Manager holds the certificates %v for %s, want one", ids, m14hDomain)
	}
	return ids[0]
}

func (r *m14hRun) certificates(t *testing.T) (ids []int) {
	t.Helper()
	for _, c := range m14hGet[npm.CertificateList](t, r, r.own.id, "npm.certificate.list", npm.CertificateListInput{}).Items {
		if slices.Contains(c.Domains, m14hDomain) {
			ids = append(ids, c.ID)
		}
	}
	return ids
}

// set changes the one row that statement means in a database of Darkpanel, which reads it anew each time.
func (r *m14hRun) set(t *testing.T, v *vm.VM, db, statement string) {
	t.Helper()
	out := m3Run(r.ctx, t, v, "sudo sqlite3 -cmd '.timeout 10000' "+db+" "+m3Quote(statement+"; SELECT changes();"))
	if err := w10hxChanged(out); err != nil {
		t.Fatal(err)
	}
}

// unlocked waits until no change holds a lock that a change of a server or of a host in its network needs.
func (r *m14hRun) unlocked(t *testing.T) {
	t.Helper()
	const query = "SELECT key || ' of ' || owner FROM core_locks WHERE key LIKE '%headscale%' OR key LIKE '%npm%' OR key LIKE 'tailscale%'"
	p := paths.Production()
	err := eventually(r.ctx, time.Minute, func(ctx context.Context) error {
		for _, db := range []struct {
			v    *vm.VM
			path string
		}{{r.own.vm, p.AgentDB()}, {r.other.vm, p.AgentDB()}, {r.other.vm, p.ControllerDB()}} {
			out, err := db.v.Run(ctx, "sudo sqlite3 -cmd '.timeout 10000' "+db.path+" "+m3Quote(query))
			if err != nil {
				return err
			}
			if out = strings.TrimSpace(out); out != "" {
				return fmt.Errorf("harness: %s still holds the locks %q", db.path, out)
			}
		}
		return nil
	})
	if err != nil {
		t.Error(err)
	}
}

// renewed waits until the controller's service has given the server an API key that it accepts, by itself.
func (r *m14hRun) renewed(t *testing.T) {
	t.Helper()
	began := time.Now()
	err := eventually(r.ctx, 4*time.Minute, func(ctx context.Context) error {
		st, err := m14hAsk[wire.Status](ctx, r, r.own.id, "headscale.server.status", wire.StatusInput{})
		if err == nil && st.Key != wire.KeyOK {
			err = fmt.Errorf("harness: the server's API key is %s: %s", st.Key, st.LastError)
		}
		if err == nil {
			_, err = m14hAsk[wire.Nodes](ctx, r, r.own.id, "headscale.node.list", wire.NodeListInput{})
		}
		return err
	})
	if err != nil {
		t.Fatalf("nobody renews the API key: %v", err)
	}
	t.Logf("the server has another API key after %s", time.Since(began).Round(time.Second))
	var l struct {
		Changes []struct{ Action, Actor, State string }
	}
	if err := r.f.api.do(r.ctx, http.MethodGet, "/api/v1/changes?limit=50&hostId="+url.QueryEscape(r.own.id), nil, &l); err != nil {
		t.Fatal(err)
	}
	for _, c := range l.Changes {
		if c.Action == "headscale.apikey.renew" {
			if c.Actor != "system:headscale.servers" || c.State != core.StateCompleted {
				t.Errorf("the newest renewal is %+v, want one of system:headscale.servers that completed", c)
			}
			return
		}
	}
	t.Errorf("the newest %d changes of the server's host hold no renewal", len(l.Changes))
}

// forgetRenewal stands in for the 6 hours that the service leaves between two renewals on a host.
func (r *m14hRun) forgetRenewal(t *testing.T) {
	t.Helper()
	r.set(t, r.other.vm, paths.Production().ControllerDB(), "UPDATE headscale_servers SET renew_tried_at = ''")
}

// m14hDerperRelease makes the release of Darkpanel that the lab runs once more, now with derper in it as a real release
// has it, and answers the directory that holds the release's files.
func m14hDerperRelease(dir, darkpanel, derper string) (string, error) {
	bin, err := os.ReadFile(derper) //nolint:gosec // G304: the path of the -derper flag
	if err != nil {
		return "", err
	}
	manifest, err := json.Marshal(artifact.Manifest{DarkpanelVersion: versionN, DerperVersion: artifact.DerperVersion,
		Artifacts: map[string]string{"amd64": fmt.Sprintf("%x", sha256.Sum256(bin)), "arm64": strings.Repeat("0", 64)}})
	if err != nil {
		return "", err
	}
	named := filepath.Join(dir, artifact.ManifestName)
	if err := os.WriteFile(named, manifest, 0o600); err != nil {
		return "", err
	}
	key, err := release.LoadKey(harnessKey)
	if err != nil {
		return "", err
	}
	out := filepath.Join(dir, "release")
	return filepath.Join(out, "v"+versionN), release.Publish(out, key,
		[]release.Version{{Version: versionN, Channel: releaseChannel, Binary: darkpanel}}, named, derper)
}

// m14hForward serves, on a loopback port of the runner, what dial reaches at addr.
func m14hForward(t *testing.T, dial hsapi.Dial, addr string) (base string) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			here, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = here.Close() }()
				there, err := dial(context.Background(), "tcp", addr)
				if err != nil {
					return
				}
				defer func() { _ = there.Close() }()
				go func() {
					_, _ = io.Copy(there, here)
					_ = there.Close()
				}()
				_, _ = io.Copy(here, there)
			}()
		}
	}()
	return "http://" + l.Addr().String()
}

// m14hxHardened accepts the server's container as the Engine describes it and its process as the kernel does: an
// unprivileged user without any capability, a root it cannot write to, a bounded log and no port of the host.
func m14hxHardened(inspect, process string) error {
	var cs []struct {
		Config     struct{ Image, User string }
		HostConfig struct {
			ReadonlyRootfs       bool
			CapDrop, SecurityOpt []string
			PortBindings         map[string]any
			RestartPolicy        struct{ Name string }
			LogConfig            struct {
				Type   string
				Config map[string]string
			}
		}
	}
	if err := json.Unmarshal([]byte(inspect), &cs); err != nil || len(cs) != 1 {
		return errors.Join(fmt.Errorf("harness: docker inspect shows %d containers, want one", len(cs)), err)
	}
	c, h := cs[0].Config, cs[0].HostConfig
	var errs []error
	for _, x := range []struct {
		what      string
		got, want any
	}{
		{"image", c.Image, headscale.Image},
		{"user", c.User, "65532:65532"},
		{"read-only root", h.ReadonlyRootfs, true},
		{"list of dropped capabilities", h.CapDrop, []string{"ALL"}},
		{"list of security options", h.SecurityOpt, []string{"no-new-privileges"}},
		{"number of published ports", len(h.PortBindings), 0},
		{"restart policy", h.RestartPolicy.Name, "unless-stopped"},
		{"log driver", h.LogConfig.Type, "json-file"},
		{"log's limit", h.LogConfig.Config, map[string]string{"max-size": "10m", "max-file": "3"}},
	} {
		if !reflect.DeepEqual(x.got, x.want) {
			errs = append(errs, fmt.Errorf("harness: the container's %s is %v, want %v", x.what, x.got, x.want))
		}
	}
	for _, line := range []string{"Uid:\t65532\t65532\t65532\t65532", "CapEff:\t0000000000000000", "CapBnd:\t0000000000000000", "NoNewPrivs:\t1"} {
		if !strings.Contains(process, line+"\n") {
			errs = append(errs, fmt.Errorf("harness: the server's process lacks %q", line))
		}
	}
	return errors.Join(errs...)
}

// m14hxRelay is the relay of a region in what tailscale debug derp-map prints: its host name and the pin of its
// certificate, both empty when the map has no such region.
func m14hxRelay(derpMap string, region string) (host, pin string, err error) {
	var m struct {
		Regions map[string]struct {
			Nodes []struct{ HostName, CertName string }
		}
	}
	if err := json.Unmarshal([]byte(derpMap), &m); err != nil {
		return "", "", fmt.Errorf("harness: the relay map: %w", err)
	}
	if nodes := m.Regions[region].Nodes; len(nodes) == 1 {
		return nodes[0].HostName, nodes[0].CertName, nil
	} else if len(nodes) > 1 {
		return "", "", fmt.Errorf("harness: region %s has %d relays, want one", region, len(nodes))
	}
	return "", "", nil
}

// stands reports why the lab is not what most steps begin with: the server answers under its name, and both hosts are in
// its network.
func (r *m14hRun) stands() error {
	return eventually(r.ctx, time.Minute, func(ctx context.Context) error {
		s, err := r.check(ctx, "ok")
		if err != nil {
			return err
		}
		if s.Key != wire.KeyOK {
			return fmt.Errorf("harness: the server's API key is %s", s.Key)
		}
		l, err := m14hAsk[wire.Hosts](ctx, r, "", "headscale.host.list", r.at())
		if err != nil {
			return err
		}
		if slices.ContainsFunc(l.Hosts, func(h wire.Host) bool { return h.State != wire.HostJoined }) {
			return fmt.Errorf("harness: a host is not in the network: %s", m3JSON(l.Hosts))
		}
		return nil
	})
}

// mend puts back what a failed step may have left undone, so that the steps after it still say something. What it cannot
// mend shows in stands.
func (r *m14hRun) mend(t *testing.T) {
	out, err := r.own.vm.Run(r.ctx, "sudo systemctl disable --now nginx 2>&1; sudo docker start "+m6nNPMName+" "+m14hName+" 2>&1")
	t.Logf("mending: %v %s", err, out)
	try := func(host, action string, in any) {
		ch, err := m4ApplySettled(r.ctx, r.f.api, host, action, in)
		t.Logf("mending: %s: %s %s %v", action, ch.State, m3JSON(ch.Error), err)
	}
	try(r.own.id, "headscale.server.restart", wire.RestartInput{})
	try("", "headscale.server.publish", r.at())
	try(r.own.id, "npm.proxyhost.websockets", npm.ProxyHostWebsocketsInput{Domain: m14hDomain, Websockets: true})
	for _, h := range []*m14hPeer{r.own, r.other} {
		_, missing := h.vm.Run(r.ctx, "command -v tailscale")
		try("", "headscale.host.join", r.joinInput(h, missing != nil))
		if st, err := h.state(r.ctx); err == nil && st.BackendState == "Running" {
			h.ips = st.TailscaleIPs
		}
	}
}

// logState logs what the server, the hosts and the services of Darkpanel said last.
func (r *m14hRun) logState(t *testing.T) {
	r.n.logDiagnostics(t)
	const journal = "sudo journalctl --no-pager -n 60 -u "
	for _, d := range []struct {
		v   *vm.VM
		cmd string
	}{
		{r.own.vm, "sudo docker logs --tail 60 " + m14hName + " 2>&1"},
		{r.own.vm, "sudo docker network inspect " + m14hName + " 2>&1"},
		{r.own.vm, "sudo sh -c 'tail -n 20 " + m12VolumeDir("darkpanel-npm-data") + "/logs/*error.log' 2>&1"},
		{r.own.vm, "sudo tailscale status 2>&1"},
		{r.own.vm, journal + "tailscaled"},
		{r.own.vm, journal + update.AgentUnit},
		{r.other.vm, "sudo docker ps -a"},
		{r.other.vm, "sudo tailscale status 2>&1"},
		{r.other.vm, journal + "tailscaled"},
		{r.other.vm, journal + update.AgentUnit},
		{r.other.vm, journal + update.ControllerUnit},
		{r.other.vm, "sudo docker logs --tail 40 m14h-laptop 2>&1"},
	} {
		ctx, cancel := w10hxDiagnosticContext(r.ctx)
		out, err := d.v.Run(ctx, d.cmd)
		cancel()
		host := r.own.name
		if d.v == r.other.vm {
			host = r.other.name
		}
		t.Logf("%s\n$ %s\n%s (%v)", host, d.cmd, m5dCapDiagnostic(out, true), err)
	}
}
