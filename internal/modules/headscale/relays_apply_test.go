package headscale

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
)

// home and office are DERP servers of the fleet, one with a certificate of its own and one with an authority's.
var (
	home = wire.Relay{HostID: "h3", RegionID: 900, Code: "home", Name: "Home", HostName: "203.0.113.9", IPv4: "203.0.113.9",
		CertName: "sha256-raw:" + strings.Repeat("ab", 32)}
	office = wire.Relay{HostID: "h4", RegionID: 901, Code: "office", Name: "Office", HostName: "derp.example.com"}
)

// goesBy checks which relays the server reads and its record has.
func (r *rig) goesBy(tailscale bool, relays ...wire.Relay) {
	r.t.Helper()
	s := r.status()
	if !s.Healthy || s.OtherConfig || s.Phase != wire.PhaseReady || (s.RelaysFrom != nil) != tailscale || !reflect.DeepEqual(s.Relays, append([]wire.Relay{}, relays...)) {
		r.t.Errorf("the server is %+v, want one with Tailscale's relays %v and %+v", s, tailscale, relays)
	}
	at := r.docker.volumes[volumeName].Mountpoint
	public, err := os.ReadFile(filepath.Join(at, relaysFile)) //nolint:gosec // G304: a file of the test's own volume
	if err != nil || strings.Contains(string(public), "derp1f.tailscale.com") != tailscale {
		r.t.Errorf("Tailscale's relays are %s, %v; want them there: %v", public, err, tailscale)
	}
	own, err := os.ReadFile(filepath.Join(at, ownRelaysFile)) //nolint:gosec // G304: as above
	if err != nil || strings.Count(string(own), "regionname") != len(relays) {
		r.t.Errorf("the relays of the fleet are %s, %v", own, err)
	}
	for _, relay := range relays {
		if !strings.Contains(string(own), `"hostname":"`+relay.HostName+`"`) || relay.CertName != "" && !strings.Contains(string(own), `"certname":"`+relay.CertName+`"`) {
			r.t.Errorf("the relays of the fleet lack %+v: %s", relay, own)
		}
	}
	if n := r.count("SELECT count(*) FROM core_locks"); n != 0 {
		r.t.Errorf("%d locks are held", n)
	}
}

// TestRelaysApply: the plan says which relays come and go, a list in another order is the same one, and each undo brings
// back the list from before, Tailscale's included, also where that cannot be read then.
func TestRelaysApply(t *testing.T) {
	r := newRig(t)
	r.deploy(wire.RunInput{Domain: rigDomain})
	plan := func(in wire.RelaysInput) string {
		t.Helper()
		p, err := r.plan("relays.apply", in)
		if err != nil {
			t.Fatal(err)
		}
		return text(p)
	}
	both := wire.RelaysInput{Tailscale: true, Relays: []wire.Relay{office, home}}
	if got := plan(both); !strings.Contains(got, "+ relay Home, region 900 (home), at 203.0.113.9, certificate abababababab\n") ||
		!strings.Contains(got, "+ relay Office, region 901 (office), at derp.example.com\n") || strings.Contains(got, "Tailscale") || !strings.Contains(got, "restarts") {
		t.Errorf("the plan is\n%s", got)
	}
	added := r.done("relays.apply", both)
	r.goesBy(true, home, office)
	if got := plan(wire.RelaysInput{Tailscale: true, Relays: []wire.Relay{home, office}}); got != "" {
		t.Errorf("the same relays in another order plan\n%s", got)
	}

	renewed := home
	renewed.CertName = "sha256-raw:" + strings.Repeat("cd", 32)
	own := wire.RelaysInput{Relays: []wire.Relay{renewed}}
	if got := plan(own); !strings.Contains(got, "- relay Home, region 900 (home), at 203.0.113.9, certificate abababababab\n") || !strings.Contains(got, "- relay Office") ||
		!strings.Contains(got, "+ relay Home, region 900 (home), at 203.0.113.9, certificate cdcdcdcdcdcd\n") || !strings.Contains(got, "- Tailscale's public relays") {
		t.Errorf("the plan is\n%s", got)
	}
	r.relays = func() ([]byte, error) { return nil, errors.New("no route") }
	alone := r.done("relays.apply", own)
	r.goesBy(false, renewed)
	_, err := r.plan("relays.apply", both)
	refuses(t, "Tailscale's relays without their list", err, errcode.HeadscaleRelaysUnreachable, relayList)
	r.undone(alone)
	r.goesBy(true, home, office)
	if s := r.status(); !s.RelaysFrom.Equal(rigT0) {
		t.Errorf("Tailscale's relays are of %v, want the list from before", s.RelaysFrom)
	}
	r.undone(added)
	r.goesBy(true)

	for name, bad := range map[string]struct {
		change func(*wire.RelaysInput)
		path   string
	}{
		"no relay at all":      {func(in *wire.RelaysInput) { *in = wire.RelaysInput{Relays: []wire.Relay{}} }, "/relays"},
		"one region twice":     {func(in *wire.RelaysInput) { in.Relays[1].RegionID = 900 }, "/relays/1/regionId"},
		"one code twice":       {func(in *wire.RelaysInput) { in.Relays[1].Code = "home" }, "/relays/1/code"},
		"one host twice":       {func(in *wire.RelaysInput) { in.Relays[1].HostID = "h3" }, "/relays/1/hostId"},
		"a name in two lines":  {func(in *wire.RelaysInput) { in.Relays[0].Name = "Ho\nme" }, "/relays/0/name"},
		"a code with a quote":  {func(in *wire.RelaysInput) { in.Relays[0].Code = `ho"me` }, "/relays/0/code"},
		"a name that is a URL": {func(in *wire.RelaysInput) { in.Relays[1].HostName = "http://x" }, "/relays/1/hostId"},
		"a pin that is none":   {func(in *wire.RelaysInput) { in.Relays[0].CertName = "sha256-raw:ab" }, "/relays/0/hostId"},
	} {
		in := wire.RelaysInput{Relays: []wire.Relay{home, office}}
		bad.change(&in)
		_, err := r.plan("relays.apply", in)
		if e := errcode.From(err); e.Code != errcode.InvalidInput || len(e.Fields) != 1 || e.Fields[0].Path != bad.path {
			t.Errorf("%s: %v with %+v, want it refused at %s", name, err, e.Fields, bad.path)
		}
	}
}

// TestRelaysUndoneInTurn: each undo brings back the list from before its own change, also when a later change failed or was
// undone itself, some time after it began, and whichever of the two turned Tailscale's relays on or off.
func TestRelaysUndoneInTurn(t *testing.T) {
	with := func(tailscale bool, relays ...wire.Relay) wire.RelaysInput {
		return wire.RelaysInput{Tailscale: tailscale, Relays: append([]wire.Relay{}, relays...)}
	}
	for name, tt := range map[string]struct{ had, first, later wire.RelaysInput }{
		"off, then another relay": {with(true), with(false, office), with(false, home, office)},
		"off beside own relays":   {with(true, home), with(false, home), with(false, home, office)},
		"on, then another relay":  {with(false, office), with(true, office), with(true, home, office)},
		"off, then on again":      {with(true, home), with(false, home), with(true, home)},
	} {
		for _, end := range []string{"undone", "failed"} {
			t.Run(name+", "+end, func(t *testing.T) {
				r := newRig(t)
				r.deploy(wire.RunInput{Domain: rigDomain})
				r.done("relays.apply", tt.had)
				first := r.done("relays.apply", tt.first)
				if end == "failed" {
					asked := false
					r.setStep(func(step string) error {
						if step == "start container" && !asked {
							asked = true
							return errors.New("no more room")
						}
						return nil
					})
				}
				later := r.apply("relays.apply", tt.later)
				if err := r.engine.Purge(t.Context()); err != nil {
					t.Fatal(err)
				}
				if end == "undone" {
					r.undone(later)
				} else if later.State != core.StateFailed {
					t.Fatalf("the later change ended %s: %+v", later.State, later.Error)
				}
				r.goesBy(tt.first.Tailscale, tt.first.Relays...)
				r.relays = func() ([]byte, error) { return nil, errors.New("no route") }
				r.undone(first)
				r.goesBy(tt.had.Tailscale, tt.had.Relays...)
			})
		}
	}
}

// TestRelaysTakenBack: relays with which the server does not answer are taken back, also when the agent is killed in
// between, and so is an undo that brings back such ones.
func TestRelaysTakenBack(t *testing.T) {
	in := wire.RelaysInput{Relays: []wire.Relay{office}}
	broken := func(r *rig) func(string) error {
		return func(step string) error {
			own, err := os.ReadFile(filepath.Join(r.docker.volumes[volumeName].Mountpoint, ownRelaysFile)) //nolint:gosec // G304: a file of the test's own volume
			if step == "GET /health" && err == nil && strings.Contains(string(own), office.HostName) {
				return errors.New("not healthy")
			}
			return nil
		}
	}
	t.Run("not healthy", func(t *testing.T) {
		r := newRig(t)
		r.deploy(wire.RunInput{Domain: rigDomain})
		r.done("relays.apply", wire.RelaysInput{Tailscale: true, Relays: []wire.Relay{home}})
		r.setStep(broken(r))
		r.relays = func() ([]byte, error) { return nil, errors.New("no route") }
		c := r.apply("relays.apply", in)
		if c.State != core.StateFailed || !strings.Contains(c.Error.Message, "says that it is not healthy") || !strings.HasSuffix(c.Error.Message, "; the server goes by the relays from before again") {
			t.Errorf("the change ended %s: %+v", c.State, c.Error)
		}
		r.goesBy(true, home)
		if _, err := r.plan("relays.apply", wire.RelaysInput{Tailscale: true, Relays: []wire.Relay{}}); err != nil {
			t.Errorf("the next change: %v", err)
		}
	})
	for _, step := range []string{"write files", "stop container", "start container", "GET /health"} {
		t.Run("killed at "+step, func(t *testing.T) {
			r := newRig(t)
			r.deploy(wire.RunInput{Domain: rigDomain})
			reached, release, first := make(chan struct{}), make(chan struct{}), true
			t.Cleanup(func() { close(release) })
			r.setStep(func(s string) error {
				if s != step || !first || r.count("SELECT count(*) FROM core_effects WHERE state = 'intended'") == 0 {
					return nil
				}
				first = false
				close(reached)
				<-release
				return errors.New("the process is gone")
			})
			c := r.start("relays.apply", in)
			select {
			case <-reached:
			case <-time.After(20 * time.Second):
				t.Fatal("the change never came there")
			}
			r.open()
			if c = r.ended(c.ID); c.State != core.StateFailed || c.Error.Message != "the agent stopped while the relays were being changed; the server goes by the relays from before again" {
				t.Errorf("the change ended %s: %+v", c.State, c.Error)
			}
			r.goesBy(true)
		})
	}
	t.Run("an undo", func(t *testing.T) {
		r := newRig(t)
		r.deploy(wire.RunInput{Domain: rigDomain})
		r.done("relays.apply", in)
		c := r.done("relays.apply", wire.RelaysInput{Relays: []wire.Relay{home}})
		r.setStep(broken(r))
		u, err := r.undo(c.ID)
		if err != nil || u.State != core.StateNeedsRepair {
			t.Errorf("the undo ended %s, %v: %+v", u.State, err, u.Error)
		}
		if s := r.status(); !s.Healthy || !reflect.DeepEqual(s.Relays, []wire.Relay{home}) {
			t.Errorf("the undo left the server as %+v, want it with the relays of now", s)
		}
		r.setStep(nil)
		r.undone(c)
		r.goesBy(false, office)
	})
}
