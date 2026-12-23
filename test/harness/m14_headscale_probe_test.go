//go:build harness

package harness

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/modules/npm"
	"github.com/darkraise/darkpanel/internal/modules/tailscale"
	"github.com/darkraise/darkpanel/internal/platform/tslocal"
	"github.com/darkraise/darkpanel/test/harness/vm"
)

var m14hFlag = flag.Bool("m14h", false, "run the Headscale scenarios of M14; needs -os and -m2, and is a go test run of its own")

// m14hProbeDeadline stays under the 60-minute -timeout of the vm-m14h job's step, so the lab's cleanups run before go
// test kills the binary.
const m14hProbeDeadline = 50 * time.Minute

const (
	m14hImage  = "ghcr.io/juanfont/headscale:0.29.9@sha256:283bc78297214ae91da36c90ac0ee71c81a98afc2d47e0f4bd1eecde049ae1c8"
	m14hName   = "darkpanel-headscale" // of the container and of its network
	m14hVolume = m14hName + "-data"
	m14hLabel  = "darkpanel.module=headscale"
	m14hUser   = 65532
	m14hAddr   = "172.31.254.242"
	m14hDomain = "hs.example.test"

	m14hConfig = `server_url: https://` + m14hDomain + `
listen_addr: 0.0.0.0:8080
metrics_listen_addr: ""
grpc_listen_addr: 127.0.0.1:50443
noise: {private_key_path: /var/lib/headscale/data/noise_private.key}
prefixes: {v4: 100.64.0.0/10, v6: "fd7a:115c:a1e0::/48", allocation: sequential}
database: {type: sqlite, sqlite: {path: /var/lib/headscale/data/db.sqlite, write_ahead_log: true}}
policy: {mode: database}
derp: {server: {enabled: false}, urls: [], paths: [/var/lib/headscale/config/relays-tailscale.yaml, /var/lib/headscale/config/relays-own.yaml], auto_update_enabled: true, update_frequency: 24h}
dns: {magic_dns: true, base_domain: tailnet.internal, override_local_dns: false}
node: {expiry: 0s, ephemeral: {inactivity_timeout: 30m}}
unix_socket: /tmp/headscale.sock
unix_socket_permission: "0700"
disable_check_updates: true
logtail: {enabled: false}
log: {level: warn, format: json}
`
	// m14hRelays are two of Tailscale's public relays, which a server's devices use by default.
	m14hRelays = `regions:
  1: {"regionid": 1, "regioncode": "nyc", "regionname": "New York City", "nodes": [{"name": "1f", "regionid": 1, "hostname": "derp1f.tailscale.com", "ipv4": "199.38.181.104"}]}
  3: {"regionid": 3, "regioncode": "sin", "regionname": "Singapore", "nodes": [{"name": "3e", "regionid": 3, "hostname": "derp3e.tailscale.com", "ipv4": "172.237.72.43"}]}
`
	m14hPolicy = `{
	"tagOwners": {"tag:server": []},
	"grants": [
		{"src": ["autogroup:member"], "dst": ["*"], "ip": ["*"]},
		{"src": ["autogroup:tagged"], "dst": ["autogroup:tagged"], "ip": ["*"]},
	],
	// Keep a device's addresses when it restarts while this server is down.
	"nodeAttrs": [{"target": ["autogroup:member", "autogroup:tagged"], "attr": ["cache-network-maps"]}],
}
`
)

// m14hHost is a system of the lab that signs in at the server.
type m14hHost struct {
	name string
	vm   *vm.VM
	id   string // the host's id at the controller
	node tailscale.LoginResult
}

// m14hRun is what the steps of TestM14HeadscaleProbe share. Nginx Proxy Manager and its certificate authority are those
// of TestM6NPM.
type m14hRun struct {
	m6nRun
	hosts []*m14hHost // the server's own host, then the other one
	key   string      // a key for the server's API
}

// TestM14HeadscaleProbe: two hosts, one of them the server's own, sign in through Darkpanel's own login at the pinned
// Headscale, which runs unprivileged at a fixed address behind a proxy host of the pinned Nginx Proxy Manager. They keep
// their addresses, and reach each other, when tailscaled restarts while the server is down, when the server is made anew,
// and after a reboot of either.
func TestM14HeadscaleProbe(t *testing.T) {
	if *osFlag == "" || *m2Flag == "" || !*m14hFlag {
		t.Skip("no -os, -m2 or -m14h given: the VM tests run in .github/workflows/harness.yml")
	}
	ctx, cancel := context.WithTimeout(context.Background(), m14hProbeDeadline)
	t.Cleanup(cancel)
	m14hProbe(ctx, t, m5dLab(ctx, t))
}

func m14hProbe(ctx context.Context, t *testing.T, f *fleet) {
	r := &m14hRun{m6nRun: m6nRun{ctx: ctx, f: f}, hosts: []*m14hHost{
		{name: "server's host", vm: f.agent, id: f.agentID}, {name: "other host", vm: f.controller, id: f.localID},
	}}
	for _, s := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{"prepare", r.prepare},
		{"deploy-npm", r.deploy},
		{"harness-settings", r.harnessSettings},
		{"public", r.public},
		{"server", r.server},
		{"publish", r.publish},
		{"join", r.join},
		{"server-made-anew", r.serverMadeAnew},
		{"server-down", r.serverDown},
		{"reboot-server", func(t *testing.T) { r.reboot(t, r.hosts[0]) }},
		{"reboot-other", func(t *testing.T) { r.reboot(t, r.hosts[1]) }},
	} {
		if !t.Run(s.name, s.run) {
			r.logDiagnostics(t)
			r.logHosts(t)
			return
		}
	}
}

// logHosts logs what the server and each host's tailscaled say.
func (r *m14hRun) logHosts(t *testing.T) {
	for _, h := range r.hosts {
		for _, cmd := range []string{"sudo docker logs --tail 60 " + m14hName + " 2>&1", "sudo tailscale status 2>&1", "sudo journalctl -u tailscaled --no-pager -n 80"} {
			ctx, cancel := w10hxDiagnosticContext(r.ctx)
			out, _ := h.vm.Run(ctx, cmd)
			cancel()
			t.Logf("%s\n$ %s\n%s", h.name, cmd, out)
		}
	}
}

// server runs Headscale on the agent's host and gives it its first access policy.
func (r *m14hRun) server(t *testing.T) {
	v := r.f.agent
	m6nPull(r.ctx, t, v, m14hImage)
	m3dDocker(r.ctx, t, v, "network", "create", "--label", m14hLabel, "--subnet", "172.31.254.240/28", "--gateway", "172.31.254.241",
		"--ip-range", "172.31.254.248/29", m14hName)
	m3dDocker(r.ctx, t, v, "volume", "create", "--label", m14hLabel, m14hVolume)
	r.create(t)
	files, err := m14hFiles()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.RunInput(r.ctx, "sudo docker cp - "+m14hName+":/var/lib/headscale", bytes.NewReader(files)); err != nil {
		t.Fatal(err)
	}
	r.start(t)
	r.key = strings.TrimSpace(m3dDocker(r.ctx, t, v, "exec", m14hName, "headscale", "apikeys", "create", "--expiration", "2h"))
	if err := r.call(r.ctx, http.MethodPut, "/api/v1/policy", map[string]string{"policy": m14hPolicy}, nil); err != nil {
		t.Fatal(err)
	}
}

// create makes the server's container as headscale.server.run does.
func (r *m14hRun) create(t *testing.T) {
	m3dDocker(r.ctx, t, r.f.agent, "create", "--name", m14hName, "--label", m14hLabel, "--network", m14hName, "--ip", m14hAddr,
		"--user", fmt.Sprintf("%d:%d", m14hUser, m14hUser), "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--tmpfs", "/tmp",
		"--restart", "unless-stopped", "--log-driver", "json-file", "--log-opt", "max-size=10m", "--log-opt", "max-file=3",
		"--env", "HEADSCALE_CONFIG=/var/lib/headscale/config/config.yaml", "--volume", m14hVolume+":/var/lib/headscale", m14hImage, "serve")
}

// m14hFiles is the archive that a new volume is filled with: the configuration, which the server cannot change, and an
// empty directory for its data.
func m14hFiles() ([]byte, error) {
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	for _, f := range []struct {
		name, text string
		mode       int64
		owner      int
	}{
		{"config/", "", 0o755, 0},
		{"config/config.yaml", m14hConfig, 0o444, 0},
		{"config/relays-tailscale.yaml", m14hRelays, 0o444, 0},
		{"config/relays-own.yaml", "regions: {}\n", 0o444, 0},
		{"data/", "", 0o700, m14hUser},
	} {
		err := w.WriteHeader(&tar.Header{Name: f.name, Mode: f.mode, Uid: f.owner, Gid: f.owner, Size: int64(len(f.text))})
		if err != nil {
			return nil, err
		}
		if _, err := w.Write([]byte(f.text)); err != nil {
			return nil, err
		}
	}
	err := w.Close()
	return buf.Bytes(), err
}

// start starts the server's container and waits until it answers at its address.
func (r *m14hRun) start(t *testing.T) {
	began := time.Now()
	m3dDocker(r.ctx, t, r.f.agent, "start", m14hName)
	r.healthy(t, began)
}

func (r *m14hRun) healthy(t *testing.T, since time.Time) {
	t.Helper()
	err := eventually(r.ctx, 3*time.Minute, func(ctx context.Context) error {
		_, err := r.f.agent.Run(ctx, "curl -fsS --max-time 5 http://"+m14hAddr+":8080/health")
		return err
	})
	if err != nil {
		t.Fatalf("the server does not answer: %v", err)
	}
	t.Logf("the server answers at %s after %s", m14hAddr, time.Since(since).Round(100*time.Millisecond))
}

// call sends a request to the server's API from its host.
func (r *m14hRun) call(ctx context.Context, method, path string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://"+m14hAddr+":8080"+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+r.key)
	client := http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{DialContext: r.f.agent.DialContext, DisableKeepAlives: true}}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("harness: %s %s: %s", method, path, res.Status)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(res.Body).Decode(out)
}

// publish gives the server its name through Nginx Proxy Manager, with the steps and settings of
// headscale.server.deploy.
func (r *m14hRun) publish(t *testing.T) {
	api, host := r.f.api, r.f.agentID
	m4ApplyAsync(r.ctx, t, api, host, "npm.network.attach", npm.AttachInput{Network: m14hName, Claimant: "headscale", Target: m14hName})
	var cert npm.CertificateView
	ch := m4ApplyAsync(r.ctx, t, api, host, "npm.certificate.request", npm.CertificateInput{Domains: []string{m14hDomain}})
	if err := json.Unmarshal(ch.Output, &cert); err != nil || cert.ID == 0 {
		t.Fatalf("npm.certificate.request answered %s (%v), want a certificate", ch.Output, err)
	}
	m4ApplyAsync(r.ctx, t, api, host, "npm.proxyhost.add", npm.ProxyHostInput{
		Domains: []string{m14hDomain}, ForwardScheme: "http", ForwardHost: m14hAddr, ForwardPort: 8080, CertificateID: cert.ID,
		SSLForced: true, HSTS: true, Websockets: true,
	})
}

// join signs both hosts in, each with a key of its own, and has each find the other by its name. They trust the
// harness's certificate authority and have the server's name in their hosts file, which stands in for its DNS record.
func (r *m14hRun) join(t *testing.T) {
	prefs, err := json.Marshal(map[string]any{"ControlURLSet": true, "ControlURL": "https://" + m14hDomain})
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range r.hosts {
		const ca = "/usr/local/share/ca-certificates/m14h.crt"
		if _, err := h.vm.RunInput(r.ctx, "sudo tee "+ca+" >/dev/null && sudo update-ca-certificates", bytes.NewReader(r.root)); err != nil {
			t.Fatal(err)
		}
		m3Run(r.ctx, t, h.vm, "echo "+agentIPv4+" "+m14hDomain+" | sudo tee -a /etc/hosts")
		// tailscaled reads the authorities once.
		m3Run(r.ctx, t, h.vm, "sudo systemctl restart tailscaled")
		m3Run(r.ctx, t, h.vm, "sudo curl -fsS -o /dev/null --retry 5 --retry-all-errors --unix-socket "+tslocal.DefaultSocket+
			" -X PATCH -H 'Content-Type: application/json' -d "+m3Quote(string(prefs))+" http://local-tailscaled.sock/localapi/v0/prefs")

		var made struct{ PreAuthKey struct{ Key string } }
		if err := r.call(r.ctx, http.MethodPost, "/api/v1/preauthkey", map[string]any{
			"aclTags": []string{"tag:server"}, "expiration": time.Now().Add(10 * time.Minute).UTC(),
		}, &made); err != nil {
			t.Fatal(err)
		}
		began := time.Now()
		ch := m4ApplyAsync(r.ctx, t, r.f.api, h.id, "tailscale.node.login", tailscale.LoginInput{AuthKey: made.PreAuthKey.Key})
		if err := json.Unmarshal(ch.Output, &h.node); err != nil || len(h.node.Addresses) != 2 {
			t.Fatalf("tailscale.node.login on the %s answered %s (%v), want two addresses", h.name, ch.Output, err)
		}
		t.Logf("%s: %s at %v as %s after %s", h.name, h.node.BackendState, h.node.Addresses, h.node.DNSName, time.Since(began).Round(100*time.Millisecond))
	}
	r.together(t)
	for i, h := range r.hosts {
		other := r.hosts[1-i].node
		if out, err := h.vm.Run(r.ctx, "getent hosts "+other.DNSName); err != nil || !slices.Contains(other.Addresses, strings.Fields(out + " -")[0]) {
			t.Errorf("on the %s %s is %q (%v), want an address of %v", h.name, other.DNSName, out, err, other.Addresses)
		}
	}
}

// m14hStatus is what tailscaled says of its host.
type m14hStatus struct {
	BackendState string
	TailscaleIPs []string
	Health       []string
	Peer         map[string]struct{ CurAddr, Relay string }
}

func m14hRead(ctx context.Context, h *m14hHost) (st m14hStatus, err error) {
	out, err := h.vm.Run(ctx, "sudo tailscale status --json")
	if err == nil {
		err = json.Unmarshal([]byte(out), &st)
	}
	return st, err
}

// kept waits until both hosts run with the addresses they were given and reach each other.
func (r *m14hRun) kept(t *testing.T, since time.Time) {
	t.Helper()
	for _, h := range r.hosts {
		var st m14hStatus
		err := eventually(r.ctx, 3*time.Minute, func(ctx context.Context) (err error) {
			if st, err = m14hRead(ctx, h); err == nil && st.BackendState != "Running" {
				err = fmt.Errorf("harness: tailscaled is %s", st.BackendState)
			}
			return err
		})
		if err != nil {
			t.Fatalf("%s: %v", h.name, err)
		}
		if !slices.Equal(st.TailscaleIPs, h.node.Addresses) {
			t.Fatalf("%s has the addresses %v, want those it had, %v", h.name, st.TailscaleIPs, h.node.Addresses)
		}
		t.Logf("%s: %s at %v after %s, health %q", h.name, st.BackendState, st.TailscaleIPs, time.Since(since).Round(100*time.Millisecond), st.Health)
	}
	r.together(t)
}

// together waits until each host reaches the other in the network.
func (r *m14hRun) together(t *testing.T) {
	t.Helper()
	began := time.Now()
	for i, h := range r.hosts {
		other := r.hosts[1-i]
		for _, addr := range other.node.Addresses {
			if err := eventually(r.ctx, 2*time.Minute, func(ctx context.Context) error {
				_, err := h.vm.Run(ctx, "ping -c 1 -W 2 "+addr)
				return err
			}); err != nil {
				t.Fatalf("the %s does not reach the %s at %s: %v", h.name, other.name, addr, err)
			}
		}
		st, err := m14hRead(r.ctx, h)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range st.Peer {
			t.Logf("the %s reaches the %s after %s, directly at %q or through the relay %q", h.name, other.name, time.Since(began).Round(100*time.Millisecond),
				p.CurAddr, p.Relay)
		}
	}
}

// online waits until the server knows both hosts at their addresses, and no other device, and counts them as connected.
func (r *m14hRun) online(t *testing.T, since time.Time) {
	t.Helper()
	err := eventually(r.ctx, 3*time.Minute, func(ctx context.Context) error {
		var got struct {
			Nodes []struct {
				IPAddresses []string
				Online      bool
			}
		}
		if err := r.call(ctx, http.MethodGet, "/api/v1/node", nil, &got); err != nil {
			return err
		}
		connected := 0
		for _, n := range got.Nodes {
			if n.Online && slices.ContainsFunc(r.hosts, func(h *m14hHost) bool { return slices.Equal(h.node.Addresses, n.IPAddresses) }) {
				connected++
			}
		}
		if connected != len(r.hosts) || len(got.Nodes) != len(r.hosts) {
			return fmt.Errorf("harness: the server's devices are %+v, want the two hosts, connected", got.Nodes)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the server counts both as connected after %s", time.Since(since).Round(100*time.Millisecond))
}

// serverMadeAnew: another container on the same volume, at the same address, is the same server to both hosts.
func (r *m14hRun) serverMadeAnew(t *testing.T) {
	r.online(t, time.Now())
	m3dDocker(r.ctx, t, r.f.agent, "stop", m14hName)
	m3dDocker(r.ctx, t, r.f.agent, "rm", m14hName)
	r.create(t)
	r.start(t)
	r.online(t, time.Now())
	r.kept(t, r.restartTailscaled(t))
}

// serverDown: tailscaled restarts on both hosts while nobody answers for the server, and goes on with the map of the
// network that it stored. It applies new access rules at once but stores them only with a whole map, such as the one it
// gets when it connects, so a host in this state lets nobody in who joined after that. Here both hosts have connected
// since the last join.
func (r *m14hRun) serverDown(t *testing.T) {
	r.online(t, time.Now())
	m3dDocker(r.ctx, t, r.f.agent, "stop", m14hName)
	r.kept(t, r.restartTailscaled(t))
	r.start(t)
	r.online(t, time.Now())
}

func (r *m14hRun) restartTailscaled(t *testing.T) time.Time {
	t.Helper()
	began := time.Now()
	for _, h := range r.hosts {
		m3Run(r.ctx, t, h.vm, "sudo systemctl restart tailscaled")
	}
	return began
}

// reboot: after a reboot of h the hosts are in the network again, though nobody touches either.
func (r *m14hRun) reboot(t *testing.T, h *m14hHost) {
	if err := h.vm.Reboot(r.ctx); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	r.healthy(t, began)
	r.kept(t, began)
	r.online(t, began)
}
