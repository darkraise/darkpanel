package headscale

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/headscale/hsapi"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// leave has the host look as after an uninstall: a server runs that Darkpanel no longer knows, and version wrote its
// data.
func (r *rig) leave(version string) {
	r.t.Helper()
	r.deploy(wire.RunInput{Domain: rigDomain})
	r.exec("DELETE FROM headscale_server")
	r.docker.change(func() {
		mark := `{"domain":"` + rigDomain + `","baseDomain":"home.internal","version":"` + version + `"}`
		if err := os.WriteFile(filepath.Join(r.docker.volumes[volumeName].Mountpoint, markerFile), []byte(mark), 0o600); err != nil {
			r.t.Fatal(err)
		}
	})
}

// TestRunPlanRefuses: what a host cannot take is refused in the plan, by its own code, and nothing is touched.
func TestRunPlanRefuses(t *testing.T) {
	for _, tt := range []struct {
		name  string
		host  func(r *rig)
		in    wire.RunInput
		code  errcode.Code
		words string
	}{
		{"data of an earlier server", func(r *rig) { r.leave("0.29.4") }, wire.RunInput{}, errcode.HeadscaleDataExists, "holds the data of hs.example.com; use it"},
		{"data of another server", func(r *rig) { r.leave("0.29.4") }, wire.RunInput{Domain: "hs.other.com", UseExisting: true}, errcode.HeadscaleDataExists, "hs.example.com"},
		{"data of a newer minor release", func(r *rig) { r.leave("0.30.0") }, wire.RunInput{UseExisting: true}, errcode.HeadscaleDataExists, "Headscale 0.30.0 wrote it"},
		{"data of two minor releases ago", func(r *rig) { r.leave("0.27.2") }, wire.RunInput{UseExisting: true}, errcode.HeadscaleDataExists, "Headscale 0.27.2 wrote it"},
		{"data with other device names", func(r *rig) { r.leave("0.28.0") }, wire.RunInput{UseExisting: true, BaseDomain: "lan.internal"}, errcode.InvalidInput, "home.internal"},
		{"a volume that says nothing", func(r *rig) {
			if _, err := r.docker.CreateVolume(t.Context(), dockerapi.VolumeCreate{Name: volumeName}); err != nil {
				t.Fatal(err)
			}
		}, wire.RunInput{UseExisting: true}, errcode.HeadscaleDataExists, "does not say whose data"},
		{"no data to use", nil, wire.RunInput{UseExisting: true}, errcode.InvalidInput, volumeName},
		{"a container of somebody else", func(r *rig) {
			r.leave("0.29.9")
			r.docker.containers[containerName].Config.Labels = nil
		}, wire.RunInput{UseExisting: true}, errcode.DockerInUse, "container named " + containerName},
		{"a network of somebody else", func(r *rig) {
			r.docker.networks[networkName] = &dockerapi.Network{Name: networkName, ID: "n"}
		}, wire.RunInput{}, errcode.DockerInUse, "network named " + networkName},
		{"no relay list", func(r *rig) { r.relays = func() ([]byte, error) { return nil, errors.New("no route") } }, wire.RunInput{},
			errcode.HeadscaleRelaysUnreachable, relayList},
		{"a relay list without a relay", func(r *rig) { r.relays = func() ([]byte, error) { return []byte(`{"Regions":{}}`), nil } }, wire.RunInput{},
			errcode.HeadscaleRelaysUnreachable, relayList},
		{"a name behind Cloudflare", func(r *rig) {
			r.leads = func() ([]netip.Addr, bool, error) { return []netip.Addr{netip.MustParseAddr("104.16.1.1")}, true, nil }
		}, wire.RunInput{}, errcode.HeadscaleNameProxied, "DNS only"},
		{"a name below the ending", nil, wire.RunInput{Domain: "hs.lan.example.com", BaseDomain: "lan.example.com"}, errcode.InvalidInput, "below it"},
		{"a name with capitals", nil, wire.RunInput{Domain: "HS.example.com"}, errcode.InvalidInput, "lower-case"},
		{"a name with a port", nil, wire.RunInput{Domain: "hs.example.com:8443"}, errcode.InvalidInput, "DNS name"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newRig(t)
			if tt.host != nil {
				tt.host(r)
			}
			before, calls := r.docker.left(), 0
			r.setStep(func(step string) error {
				if step != "read relays" {
					calls++
				}
				return nil
			})
			if tt.in.Domain == "" {
				tt.in.Domain = rigDomain
			}
			_, err := r.plan("server.run", tt.in)
			if e := errcode.From(err); err == nil || e.Code != tt.code || !strings.Contains(e.Detail, tt.words) {
				t.Errorf("the plan answers %v, want %s with %q", err, tt.code, tt.words)
			}
			if after := r.docker.left(); calls != 0 || !slices.Equal(after, before) || r.count("SELECT count(*) FROM headscale_server") != 0 {
				t.Errorf("the plan made %d calls and left %q of %q", calls, after, before)
			}
		})
	}
	r := newRig(t)
	r.deploy(wire.RunInput{Domain: rigDomain})
	if _, err := r.plan("server.run", wire.RunInput{Domain: "hs2.example.com"}); errcode.From(err).Code != errcode.HeadscaleAlreadyDeployed {
		t.Errorf("a second server: %v, want %s", err, errcode.HeadscaleAlreadyDeployed)
	}
}

// TestRunPlanName: the plan says where the name leads, and lets a deployment begin before the DNS record is there.
func TestRunPlanName(t *testing.T) {
	addrs := func(list ...string) func() ([]netip.Addr, bool, error) {
		return func() (out []netip.Addr, _ bool, _ error) {
			for _, a := range list {
				out = append(out, netip.MustParseAddr(a))
			}
			return out, false, nil
		}
	}
	fails := func(err error) func() ([]netip.Addr, bool, error) {
		return func() ([]netip.Addr, bool, error) { return nil, false, err }
	}
	for _, tt := range []struct {
		name  string
		leads func() ([]netip.Addr, bool, error)
		want  string
	}{
		{"here", addrs("203.0.113.7"), "hs.example.com leads to 203.0.113.7, which is this host"},
		{"elsewhere", addrs("203.0.113.9"), "hs.example.com leads to 203.0.113.9, and this host has 203.0.113.7; that is right only if a router passes ports 80 and 443 on to it"},
		{"here and elsewhere", addrs("203.0.113.7", "2001:db8::9"), "hs.example.com leads to 2001:db8::9, and this host has 203.0.113.7;"},
		{"nowhere", fails(&net.DNSError{Err: "no such host", IsNotFound: true}), "hs.example.com does not resolve yet; until its DNS record exists no certificate is issued"},
		{"unknown", fails(&net.DNSError{Err: "timeout", IsTimeout: true}), "hs.example.com could not be looked up"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newRig(t)
			r.leads = tt.leads
			p, err := r.plan("server.run", wire.RunInput{Domain: rigDomain})
			if err != nil || !strings.Contains(text(p), "  "+tt.want) {
				t.Errorf("the plan is\n%s%v, want the line %q", text(p), err, tt.want)
			}
		})
	}
}

// runSteps are what a deployment does on a new host, in order, up to the point where the server is ready.
var runSteps = []string{"read relays", "pull image", "create network", "create volume", "create container", "write files", "start container", "GET /health",
	"make key", "GET /api/v1/apikey", "GET /api/v1/policy", "POST /api/v1/policy/check", "PUT /api/v1/policy"}

// TestRunCutOff: a deployment that fails, or whose agent is killed, at any of its steps leaves nothing that it made and
// holds no lock, and the next one goes through. One that was cut off when the server was ready is complete.
func TestRunCutOff(t *testing.T) {
	in := wire.RunInput{Domain: rigDomain}
	// apply is under way once the server has a record: before, the engine plans again.
	begun := func(r *rig) bool { return r.count("SELECT count(*) FROM headscale_server") == 1 }
	clean := func(t *testing.T, r *rig, c core.ChangeView, words string) {
		t.Helper()
		if c.State != core.StateFailed || c.Error == nil || !strings.Contains(c.Error.Message, words) {
			t.Errorf("the change ended %s: %+v, want failed with %q", c.State, c.Error, words)
		}
		if left, rows, locks := r.docker.left(), r.count("SELECT count(*) FROM headscale_server"), r.count("SELECT count(*) FROM core_locks"); len(left)+rows+locks > 0 {
			t.Errorf("it left %q, %d records and %d locks", left, rows, locks)
		}
		r.setStep(nil)
		r.deploy(in)
	}
	for _, step := range runSteps {
		t.Run("failed at "+step, func(t *testing.T) {
			r := newRig(t)
			reached := 0
			r.setStep(func(s string) error {
				if s != step || !begun(r) {
					return nil
				}
				reached++
				return errors.New("no more room")
			})
			c := r.apply("server.run", in)
			words := "no more room"
			switch step {
			case "read relays":
				words = relayList
			case "pull image":
				words = "Docker could not pull " + Image
			case "GET /health":
				words = "says that it is not healthy"
			}
			if reached == 0 {
				t.Fatal("the deployment never came there")
			}
			clean(t, r, c, words)
		})
	}
	for _, step := range append(slices.Clone(runSteps), "GET /api/v1/user") {
		t.Run("killed at "+step, func(t *testing.T) {
			r := newRig(t)
			reached, release, first := make(chan struct{}), make(chan struct{}), true
			t.Cleanup(func() { close(release) })
			r.setStep(func(s string) error {
				if s != step || !first || !begun(r) {
					return nil
				}
				first = false
				close(reached)
				<-release
				return errors.New("the process is gone")
			})
			c := r.start("server.run", in)
			select {
			case <-reached:
			case <-time.After(20 * time.Second):
				t.Fatal("the deployment never came there")
			}
			r.open()
			c = r.ended(c.ID)
			if step == "GET /api/v1/user" {
				if c.State != core.StateCompleted || !strings.Contains(string(c.Output), `"address":"172.31.254.242"`) || r.status().Key != wire.KeyOK {
					t.Errorf("the change ended %s with %s: %+v, want the server that is ready", c.State, c.Output, c.Error)
				}
				return
			}
			clean(t, r, c, "the agent stopped while the server was being deployed")
		})
	}
	t.Run("somebody else makes the volume meanwhile", func(t *testing.T) {
		r := newRig(t)
		r.setStep(func(s string) error {
			if s != "pull image" {
				return nil
			}
			_, err := r.docker.CreateVolume(t.Context(), dockerapi.VolumeCreate{Name: volumeName})
			return err
		})
		c := r.apply("server.run", in)
		if left := r.docker.left(); c.State != core.StateFailed || c.Error.Code != string(errcode.DockerInUse) || !slices.Equal(left, []string{"volume"}) {
			t.Errorf("the change ended %s and left %q: %+v, want the volume left alone", c.State, left, c.Error)
		}
	})
	t.Run("stopped", func(t *testing.T) {
		r := newRig(t)
		r.m.d.healthWait = time.Minute
		r.open()
		asked := make(chan struct{}, 1000)
		r.setStep(func(s string) error {
			if s != "GET /health" {
				return nil
			}
			asked <- struct{}{}
			return errors.New("not yet")
		})
		c := r.start("server.run", in)
		<-asked
		r.engine.Close()
		r.open()
		clean(t, r, r.ended(c.ID), "the agent stopped while the server was being deployed")
	})
}

// TestTakeOver: after an uninstall and a new installation a deployment goes on with the network, the address and the
// data of the server that is there, and none of its API keys works any more. One that fails leaves all of them.
func TestTakeOver(t *testing.T) {
	r := newRig(t)
	r.leave("0.28.1")
	old, network := r.docker.server(), r.docker.networks[networkName].ID
	old.Join("web-1", true, "tag:server")
	stolen := old.NewAPIKey(time.Hour)
	in := wire.RunInput{Domain: rigDomain, UseExisting: true}

	running := r.docker.containers[containerName].ID
	for _, tt := range []struct {
		step string
		left []string
	}{{"pull image", []string{"container", "network", "volume"}}, {"make key", []string{"network", "volume"}}} {
		r.setStep(func(step string) error {
			if step == tt.step {
				return errors.New("no more room")
			}
			return nil
		})
		if tt.step == "pull image" {
			r.docker.change(func() { clear(r.docker.images) })
		} else {
			r.docker.images[Image] = true
		}
		if c := r.apply("server.run", in); c.State != core.StateFailed {
			t.Fatalf("the deployment ended %s: %+v, want failed", c.State, c.Error)
		}
		if left := r.docker.left(); !slices.Equal(left, tt.left) || r.docker.server() != old || r.count("SELECT count(*) FROM headscale_server") != 0 {
			t.Fatalf("the deployment that failed at %q left %q, want %q of the earlier installation", tt.step, left, tt.left)
		}
		if c := r.docker.containers[containerName]; c != nil && (c.ID != running || !c.State.Running) {
			t.Fatal("the server of the earlier installation no longer runs, though nothing took its place")
		}
	}
	r.setStep(nil)

	p, err := r.plan("server.run", in)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"with the data of hs.example.com, written by Headscale 0.29.9", "those deleted since included", "every other API key", "end in home.internal"} {
		if !strings.Contains(text(p), want) {
			t.Errorf("the plan lacks %q:\n%s", want, text(p))
		}
	}
	r.deploy(in)
	s := r.status()
	if r.docker.server() != old || r.docker.networks[networkName].ID != network || s.Address != "172.31.254.242" || s.Nodes == nil || *s.Nodes != 1 ||
		s.BaseDomain != "home.internal" {
		t.Errorf("the server is %+v, want the one that was there", s)
	}
	if err := hsapi.New(r.docker.srv.URL, stolen, (&net.Dialer{}).DialContext).Check(t.Context()); !errors.Is(err, hsapi.ErrKeyRefused) {
		t.Errorf("a key from before: %v, want it refused", err)
	}
}

// TestTakeOverCutOff: a deployment that fails, or whose agent is killed, while it takes the container of an earlier server
// away has that server run again, and leaves one alone that did not run.
func TestTakeOverCutOff(t *testing.T) {
	in := wire.RunInput{Domain: rigDomain, UseExisting: true}
	check := func(t *testing.T, r *rig, c core.ChangeView, earlier string, ran bool) {
		t.Helper()
		if c.State != core.StateFailed || r.count("SELECT count(*) FROM headscale_server") != 0 || r.count("SELECT count(*) FROM core_locks") != 0 {
			t.Errorf("the deployment ended %s: %+v", c.State, c.Error)
		}
		if left := r.docker.containers[containerName]; left == nil || left.ID != earlier || left.State.Running != ran {
			t.Errorf("the container of the earlier server is %+v, want it to run: %v", left, ran)
		}
		r.setStep(nil)
		r.deploy(in)
	}
	for _, ran := range []bool{true, false} {
		t.Run(fmt.Sprintf("failed, and it ran %v", ran), func(t *testing.T) {
			r := newRig(t)
			r.leave("0.29.9")
			if !ran {
				if _, err := r.docker.StopContainer(t.Context(), containerName, 0); err != nil {
					t.Fatal(err)
				}
			}
			earlier := r.docker.containers[containerName].ID
			r.setStep(func(step string) error {
				if step == "remove container" {
					return errors.New("device or resource busy")
				}
				return nil
			})
			c := r.apply("server.run", in)
			if !strings.Contains(c.Error.Message, "Docker could not remove the container") {
				t.Errorf("the deployment failed with %+v", c.Error)
			}
			check(t, r, c, earlier, ran)
		})
	}
	for _, step := range []string{"stop container", "remove container"} {
		t.Run("killed at "+step, func(t *testing.T) {
			r := newRig(t)
			r.leave("0.29.9")
			earlier := r.docker.containers[containerName].ID
			reached, release, first := make(chan struct{}), make(chan struct{}), true
			t.Cleanup(func() { close(release) })
			r.setStep(func(s string) error {
				if s != step || !first {
					return nil
				}
				first = false
				close(reached)
				<-release
				return errors.New("the process is gone")
			})
			c := r.start("server.run", in)
			select {
			case <-reached:
			case <-time.After(20 * time.Second):
				t.Fatal("the deployment never came there")
			}
			r.open()
			check(t, r, r.ended(c.ID), earlier, true)
		})
	}
}

// TestTakeOverRelays: a server that is deployed on the data of an earlier one has its devices use the relays from before,
// also without Tailscale's, and its plan names them. Relays that nobody could use are not taken from a volume.
func TestTakeOverRelays(t *testing.T) {
	in := wire.RunInput{Domain: rigDomain, UseExisting: true}
	for _, tt := range []struct {
		had   wire.RelaysInput
		names string
	}{
		{wire.RelaysInput{Relays: []wire.Relay{home, office}}, "Home, Office"},
		{wire.RelaysInput{Tailscale: true, Relays: []wire.Relay{office}}, "Tailscale's, Office"},
	} {
		r := newRig(t)
		r.deploy(wire.RunInput{Domain: rigDomain})
		r.done("relays.apply", tt.had)
		r.done("server.remove", wire.RemoveInput{})
		if !tt.had.Tailscale {
			r.relays = func() ([]byte, error) { return nil, errors.New("no route") }
		}
		p, err := r.plan("server.run", in)
		if err != nil || !strings.Contains(text(p), "  its devices use the relays that it had: "+tt.names+"\n") {
			t.Errorf("the plan is %v\n%s", err, text(p))
		}
		r.deploy(in)
		r.goesBy(tt.had.Tailscale, tt.had.Relays...)
	}

	r := newRig(t)
	r.deploy(wire.RunInput{Domain: rigDomain})
	r.done("server.remove", wire.RemoveInput{})
	mark := `{"domain":"` + rigDomain + `","baseDomain":"tailnet.internal","version":"0.29.9","relays":{"tailscale":false,"relays":[{"hostId":"h3","regionId":900,"code":"home","name":"Home","hostName":"x\"}, y"}]}}`
	if err := os.WriteFile(filepath.Join(r.docker.volumes[volumeName].Mountpoint, markerFile), []byte(mark), 0o600); err != nil {
		t.Fatal(err)
	}
	r.deploy(in)
	r.goesBy(true)
}

// TestRunUndoRefusedInUse: a deployment is undone as long as nobody was added to the network, for whom it would be gone.
// Who was in the data that it went on with does not count.
func TestRunUndoRefusedInUse(t *testing.T) {
	for name, tt := range map[string]struct {
		add  func(r *rig)
		says string
	}{
		"a user with a device": {func(r *rig) { r.docker.server().Join("laptop", false) }, "the user laptop, the device laptop"},
		"a user without a device": {func(r *rig) {
			if _, err := r.somebody().CreateUser(r.t.Context(), "alice"); err != nil {
				r.t.Fatal(err)
			}
		}, "the user alice"},
		"a device with a tag": {func(r *rig) { r.docker.server().Join("web-1", true, "tag:server") }, "the device web-1"},
	} {
		for _, earlier := range []bool{false, true} {
			title := name + " on a new server"
			if earlier {
				title = name + " on the data of an earlier one"
			}
			t.Run(title, func(t *testing.T) {
				r := newRig(t)
				if earlier {
					r.leave("0.29.9")
					r.docker.server().Join("phone", false)
				}
				c := r.deploy(wire.RunInput{Domain: rigDomain, UseExisting: earlier})
				tt.add(r)
				_, err := r.undo(c.ID)
				if e := errcode.From(err); err == nil || e.Code != errcode.HeadscaleInUse || !strings.HasPrefix(e.Detail, tt.says+" was added to hs.example.com") {
					t.Errorf("the undo answers %v, want %s with who was added", err, errcode.HeadscaleInUse)
				}
				if s := r.status(); !s.Healthy {
					t.Errorf("the refused undo left the server as %+v", s)
				}
			})
		}
	}
	for _, earlier := range []bool{false, true} {
		r := newRig(t)
		if earlier {
			r.leave("0.29.9")
		}
		c := r.deploy(wire.RunInput{Domain: rigDomain, UseExisting: earlier})
		r.exec(`INSERT INTO npm_reserved (kind, object_id, owner, exposure, change_id) VALUES ('proxy_host', 3, 'headscale.server.publish', 'hs.example.com', 'c1')`)
		_, err := r.undo(c.ID)
		refuses(t, "the undo for a server that was published since", err, errcode.HeadscaleInUse, "hs.example.com is still published through Nginx Proxy Manager; stop publishing it first")
		if s := r.status(); !s.Healthy {
			t.Errorf("the refused undo left the server as %+v", s)
		}
	}
	for _, earlier := range []bool{false, true} {
		r := newRig(t)
		var want []string
		if earlier {
			r.leave("0.29.9")
			r.docker.server().Join("phone", false)
			want = []string{"network", "volume"}
		}
		c := r.deploy(wire.RunInput{Domain: rigDomain, UseExisting: earlier})
		u, err := r.undo(c.ID)
		if err != nil || u.State != core.StateReverted {
			t.Fatalf("the undo ended %s, %v: %+v", u.State, err, u.Error)
		}
		if left, rows := r.docker.left(), r.count("SELECT count(*) FROM headscale_server"); !slices.Equal(left, want) && len(left)+len(want) > 0 || rows != 0 {
			t.Errorf("the undo left %q and %d records, want %q", left, rows, want)
		}
	}
}
