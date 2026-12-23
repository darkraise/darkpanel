package tailscale

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/core/schema"
	"github.com/darkraise/darkpanel/internal/modules/tailscale/control"
	"github.com/darkraise/darkpanel/internal/platform/tslocal"
)

const (
	lsServer = "https://hs.example.com"
	lsOther  = "https://old.example.com"
	lsKey    = "hskey-auth-0123456789ab-0123456789abcdefghij"
	lsPlain  = "0123456789abcdef0123456789abcdef"
)

func lsInput(t *testing.T, in LoginInput) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(in) //nolint:gosec // G117: a key of the test
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// lsRefused requires err to be a definite refusal under code, whose first field is path.
func lsRefused(t *testing.T, err error, code errcode.Code, path string) string {
	t.Helper()
	e := errcode.From(err)
	if err == nil || e.Code != code || !core.IsDefinite(err) || path != "" && (len(e.Fields) == 0 || e.Fields[0].Path != path) {
		t.Fatalf("err = %v (definite %v, fields %+v), want a definite %s at %q", err, core.IsDefinite(err), e.Fields, code, path)
	}
	return e.Detail
}

// lsUntouched requires that nothing was started or journaled.
func lsUntouched(t *testing.T, h *tsHost) {
	t.Helper()
	if len(h.local.Starts) != 0 || h.local.Logouts != 0 || len(liEffects(t, h)) != 0 {
		t.Errorf("starts %+v, %d logouts, effects %+v; want none", h.local.Starts, h.local.Logouts, liEffects(t, h))
	}
}

func TestLoginServerNeedsAdmin(t *testing.T) {
	ctx := context.Background()
	h, tt := liSetup(t, "NeedsLogin", tslocal.Prefs{}, 0)
	handler := tt.nodeLogin().Handler
	operator := func(change string) core.Env {
		env := h.env(change)
		env.Principal.Scope = core.ScopeOperate
		return env
	}
	named := lsInput(t, LoginInput{AuthKey: lsKey, LoginServer: lsServer})
	_, err := handler.Plan(ctx, operator(""), named)
	lsRefused(t, err, errcode.Forbidden, "")
	_, err = handler.Apply(ctx, operator("c1"), named)
	lsRefused(t, err, errcode.Forbidden, "")
	lsUntouched(t, h)
	if len(h.probes.asked) != 0 {
		t.Errorf("an operator made the agent ask %v", h.probes.asked)
	}
	if _, err := handler.Plan(ctx, operator(""), liLoginIn("")); err != nil {
		t.Errorf("an operator's login without a server: %v", err)
	}
	if _, err := handler.Plan(ctx, h.env(""), named); err != nil {
		t.Errorf("an admin's login with one: %v", err)
	}
}

func TestLoginTarget(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name, key, server, stored string
		want                      string // the control server of the login
		path, says                string // the refusal
	}{
		{name: "Tailscale's key on a fresh node", key: liKey, want: tslocal.TailscaleControl},
		{name: "Tailscale's key where another server is stored", key: liKey, stored: lsOther, want: tslocal.TailscaleControl},
		{name: "Tailscale's key for a server", key: liKey, server: lsServer, path: "/authKey", says: "leave the control server empty"},
		{name: "a Headscale key for nobody", key: lsKey, path: "/loginServer", says: "name that server"},
		{name: "a Headscale key where Tailscale is stored", key: lsKey, stored: "https://login.tailscale.com", path: "/loginServer", says: "name that server"},
		{name: "a Headscale key where its server is stored", key: lsKey, stored: lsOther, want: lsOther},
		{name: "another key on a fresh node", key: lsPlain, want: tslocal.TailscaleControl},
		{name: "another key where a server is stored", key: lsPlain, stored: lsOther, want: lsOther},
		{name: "a Headscale key for a server", key: lsKey, server: lsServer, want: lsServer},
		{name: "another key for a server, another one stored", key: lsPlain, server: "https://HS.example.com:443/", stored: lsOther, want: lsServer},
		{name: "a server that is none", key: lsKey, server: "http://hs.example.com", path: "/loginServer", says: "https://"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, tt := liSetup(t, "NeedsLogin", tslocal.Prefs{ControlURL: tc.stored}, 0)
			handler, in := tt.nodeLogin().Handler, lsInput(t, LoginInput{AuthKey: tc.key, LoginServer: tc.server})
			plan, err := handler.Plan(ctx, h.env(""), in)
			if tc.path != "" {
				if detail := lsRefused(t, err, errcode.InvalidInput, tc.path); !strings.Contains(detail, tc.says) {
					t.Errorf("detail %q does not say %q", detail, tc.says)
				}
				_, err = handler.Apply(ctx, h.env("c1"), in)
				lsRefused(t, err, errcode.InvalidInput, tc.path)
				lsUntouched(t, h)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			stored := tslocal.ControlServer(&tslocal.Prefs{ControlURL: tc.stored})
			moves := slices.Contains(plan.Diff, core.DiffLine{Op: "-", Text: "control server: " + stored}) &&
				slices.Contains(plan.Diff, core.DiffLine{Op: "+", Text: "control server: " + tc.want})
			if moves != (stored != tc.want) {
				t.Errorf("diff %+v, want the servers in it exactly when %s becomes %s", plan.Diff, stored, tc.want)
			}
			raw, err := handler.Apply(ctx, h.env("c1"), in)
			if err != nil {
				t.Fatal(err)
			}
			var out LoginResult
			if err := json.Unmarshal(raw, &out); err != nil || out.ControlServer != tc.want {
				t.Errorf("output %s (%v), want the server %s", raw, err, tc.want)
			}
			if got := tslocal.ControlServer(h.local.Starts[0].UpdatePrefs); got != tc.want {
				t.Errorf("tailscaled was started for %s, want %s", got, tc.want)
			}
			if asked := len(h.probes.asked) != 0; asked != (tc.server != "") {
				t.Errorf("asked %v, want a check only of a server that was named", h.probes.asked)
			}
		})
	}
}

// A server that this host cannot use is refused in the plan.
func TestLoginServerIsChecked(t *testing.T) {
	in := lsInput(t, LoginInput{AuthKey: lsKey, LoginServer: lsServer})
	h, tt := liSetup(t, "NeedsLogin", tslocal.Prefs{}, 0)
	h.probes.answer = control.Result{State: control.DNS, Detail: "the name does not resolve"}
	_, err := tt.nodeLogin().Handler.Plan(context.Background(), h.env(""), in)
	if d := lsRefused(t, err, errcode.TailscaleControlUnreachable, ""); d != "this host cannot reach https://hs.example.com: the name does not resolve" {
		t.Errorf("detail %q", d)
	}

	for version, tooOld := range map[string]bool{"1.76.1-t0a1b2c3d4-g5e6f7a8b9": true, "1.80.0": false, "2.0.1": false, "unreadable": false} {
		h, tt := liSetup(t, "NeedsLogin", tslocal.Prefs{}, 0)
		h.local.Status.Version = version
		_, err := tt.nodeLogin().Handler.Plan(context.Background(), h.env(""), in)
		if !tooOld {
			if err != nil {
				t.Errorf("%s: %v", version, err)
			}
			continue
		}
		if d := lsRefused(t, err, errcode.TailscaleClientTooOld, ""); d != "Headscale 0.29.9 accepts Tailscale 1.80 and later; this host runs "+version {
			t.Errorf("detail %q", d)
		}
	}
}

func TestOtherNetworkRefused(t *testing.T) {
	ctx := context.Background()
	for _, state := range []string{"Running", "Stopped", "Starting", "NeedsMachineAuth"} {
		for _, relogin := range []bool{false, true} {
			for _, tc := range []struct {
				stored, here string
				in           LoginInput
			}{
				{"", tslocal.TailscaleControl, LoginInput{AuthKey: lsKey, LoginServer: lsServer}},
				{lsOther, lsOther, LoginInput{AuthKey: lsKey, LoginServer: lsServer}},
				{lsOther, lsOther, LoginInput{AuthKey: liKey}},
			} {
				h, tt := liSetup(t, state, tslocal.Prefs{ControlURL: tc.stored, WantRunning: true}, 0)
				tc.in.Relogin = relogin
				handler, in := tt.nodeLogin().Handler, lsInput(t, tc.in)
				_, err := handler.Plan(ctx, h.env(""), in)
				if d := lsRefused(t, err, errcode.TailscaleOtherNetwork, ""); d != "this host is signed in to "+tc.here+"; log it out first" {
					t.Errorf("%s: detail %q", state, d)
				}
				_, err = handler.Apply(ctx, h.env("c1"), in)
				lsRefused(t, err, errcode.TailscaleOtherNetwork, "")
				lsUntouched(t, h)
			}
		}
	}
}

func TestLoginPlanLines(t *testing.T) {
	const decides, ssh, identity, enroll, forgets = "decides about this host's network", "decides who gets a shell",
		"signing in to Darkpanel by Tailscale identity stops", "new hosts can no longer join", "older than 1.104"
	all := []string{decides, ssh, identity, enroll, forgets}
	controller := func(h *tsHost) {
		h.units.States[controllerUnit] = core.UnitState{LoadState: "loaded", ActiveState: "active", MainPID: 77}
	}
	old := func(h *tsHost) { h.local.Status.Version = "1.102.3" }
	everything := func(h *tsHost) {
		h.local.Prefs.RunSSH = true
		controller(h)
		old(h)
	}
	for _, tc := range []struct {
		name  string
		setup func(h *tsHost)
		in    LoginInput
		want  []string
	}{
		{"nothing special", func(*tsHost) {}, LoginInput{AuthKey: lsKey, LoginServer: lsServer}, []string{decides}},
		{"Tailscale SSH", func(h *tsHost) { h.local.Prefs.RunSSH = true }, LoginInput{AuthKey: lsKey, LoginServer: lsServer}, []string{decides, ssh}},
		{"the controller's host", controller, LoginInput{AuthKey: lsKey, LoginServer: lsServer}, []string{decides, identity, enroll}},
		{"an older client", old, LoginInput{AuthKey: lsKey, LoginServer: lsServer}, []string{decides, forgets}},
		{"all of it, at the stored server", func(h *tsHost) {
			everything(h)
			h.local.Prefs.ControlURL = lsServer
		}, LoginInput{AuthKey: lsKey}, all},
		{"all of it, at Tailscale", everything, LoginInput{AuthKey: liKey}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, tt := liSetup(t, "NeedsLogin", tslocal.Prefs{}, 0)
			tc.setup(h)
			plan, err := tt.nodeLogin().Handler.Plan(context.Background(), h.env(""), lsInput(t, tc.in))
			if err != nil {
				t.Fatal(err)
			}
			for _, says := range all {
				got := slices.ContainsFunc(plan.Diff, func(l core.DiffLine) bool { return l.Op == " " && strings.Contains(l.Text, says) })
				if got != slices.Contains(tc.want, says) {
					t.Errorf("the plan says %q: %v; diff %+v", says, got, plan.Diff)
				}
			}
		})
	}
}

// lsApply applies in and reports how long that took on the host's clock.
func lsApply(t *testing.T, h *tsHost, tt ts, in LoginInput) (LoginResult, time.Duration, error) {
	t.Helper()
	start := h.clock.Now()
	var raw json.RawMessage
	var err error
	liDrive(t, h, func() { raw, err = tt.nodeLogin().Handler.Apply(context.Background(), h.env("c1"), lsInput(t, in)) })
	var out LoginResult
	if err == nil {
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
	}
	return out, h.clock.Now().Sub(start), err
}

func TestLoginGivesUp(t *testing.T) {
	always := func(s string) func(int) string { return func(int) string { return s } }
	for _, tc := range []struct {
		name  string
		state string
		says  func(int) string
		slips int
		took  time.Duration
		want  string
		outs  int
	}{
		{name: "a refused key on a node that is signed out", state: "NeedsLogin", says: always("authkey expired"),
			took: nodeLoginErrorStands, want: "tailscaled could not sign in: authkey expired"},
		{name: "a refused key on a node that is signed in", state: "Running", says: always("authkey expired"),
			took: nodeLoginErrorStands, want: "tailscaled could not sign in: authkey expired"},
		{name: "a silent server", state: "NeedsLogin", took: nodeLoginWait, want: "no sign-in within 20 s: tailscaled is still in the state Starting"},
		{name: "a silent server on a node that is signed in", state: "Running", took: nodeLoginWait, want: "no sign-in within 20 s: tailscaled is still in the state Running"},
		{name: "a sign-in that went through while it was taken back", state: "NeedsLogin", says: always("fetch control key: timeout"), slips: 1,
			took: nodeLoginErrorStands, want: "tailscaled could not sign in: fetch control key: timeout", outs: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, tt, f := liSetupFlow(t, tc.state, tslocal.Prefs{ControlURL: lsServer, Hostname: "old", ShieldsUp: true}, -1)
			f.says, f.slips = tc.says, tc.slips
			_, took, err := lsApply(t, h, tt, LoginInput{AuthKey: lsKey, Hostname: "new", Relogin: true})
			if d := lsRefused(t, err, errcode.TailscaleLoginFailed, ""); d != tc.want {
				t.Errorf("detail %q, want %q", d, tc.want)
			}
			if took != tc.took {
				t.Errorf("gave up after %s, want %s", took, tc.took)
			}
			if effects := liEffects(t, h); len(effects) != 1 || effects[0].State != core.EffectSkipped {
				t.Errorf("effects %+v, want one skipped", effects)
			}
			if last := h.local.Starts[len(h.local.Starts)-1]; last.AuthKey != "" || h.local.Logouts != tc.outs {
				t.Errorf("last start %+v after %d logouts, want one without a key after %d", last, h.local.Logouts, tc.outs)
			}
			if p := h.local.Prefs; p.ControlURL != lsServer || p.Hostname != "old" || !p.ShieldsUp {
				t.Errorf("preferences %+v, want those from before", p)
			}
			if st := h.local.Status; st.BackendState != tc.state || nodeKey(st.Self) != nodeKey(liStatus(tc.state).Self) {
				t.Errorf("the node is %s with the key %q, want it as it was", st.BackendState, nodeKey(st.Self))
			}
		})
	}

	t.Run("only a new public key is a sign-in on a node that is signed in", func(t *testing.T) {
		h, tt := liSetup(t, "Running", tslocal.Prefs{}, 4)
		out, took, err := lsApply(t, h, tt, LoginInput{AuthKey: liKey, Relogin: true})
		if err != nil || out.BackendState != "Running" || took != 4*nodeLoginPoll || h.local.Status.Self.PublicKey != liNewKey {
			t.Errorf("output %+v after %s, %v; want the login after the four reads it took", out, took, err)
		}
	})
	// Its identity from before is gone, so there is nothing to take back.
	t.Run("a repeated sign-in that went through while it was taken back", func(t *testing.T) {
		h, tt, f := liSetupFlow(t, "Running", tslocal.Prefs{}, -1)
		f.slips = 1
		if _, _, err := lsApply(t, h, tt, LoginInput{AuthKey: liKey, Relogin: true}); err != nil {
			t.Fatal(err)
		}
		if effects := liEffects(t, h); len(effects) != 1 || effects[0].State != core.EffectMade || h.local.Logouts != 0 {
			t.Errorf("effects %+v and %d logouts, want the login made", effects, h.local.Logouts)
		}
	})
	t.Run("what tailscaled says is cut and holds no key", func(t *testing.T) {
		h, tt, f := liSetupFlow(t, "NeedsLogin", tslocal.Prefs{ControlURL: lsServer}, -1)
		f.says = always("no\x1b[31m " + lsKey + " here\n" + strings.Repeat("ä", 300))
		_, _, err := lsApply(t, h, tt, LoginInput{AuthKey: lsKey})
		d := lsRefused(t, err, errcode.TailscaleLoginFailed, "")
		if strings.Contains(d, lsKey) || strings.ContainsAny(d, "\x1b\n") || len([]rune(d)) != maxLoginError {
			t.Errorf("detail %q, want %d characters without the key and control characters", d, maxLoginError)
		}
	})
}

func TestLoginErrorMustStand(t *testing.T) {
	for name, tc := range map[string]struct {
		before string
		says   func(read int) string
	}{
		"an error that comes and goes": {says: func(read int) string {
			if read%6 != 0 { // gone every three seconds
				return "register request: http 502"
			}
			return ""
		}},
		"an error that changes":            {says: func(read int) string { return strings.Repeat("x", 1+read/6) }},
		"an attempt that replaced another": {says: func(int) string { return "fetch control key: context canceled" }},
		"an error from before the login":   {before: "authkey expired", says: func(int) string { return "authkey expired" }},
	} {
		t.Run(name, func(t *testing.T) {
			h, tt, f := liSetupFlow(t, "NeedsLogin", tslocal.Prefs{}, 20)
			f.says = tc.says
			if tc.before != "" {
				h.local.Status.Health = []string{"You are logged out. The last login error was: " + tc.before}
			}
			out, took, err := lsApply(t, h, tt, LoginInput{AuthKey: liKey})
			if err != nil || out.BackendState != "Running" || took != 20*nodeLoginPoll {
				t.Errorf("output %+v after %s, %v; want the login that went through after 10 s", out, took, err)
			}
		})
	}
}

// lsSlow is a tailscaled that takes its time over the start of a login.
type lsSlow struct {
	localAPI
	h *tsHost
	d time.Duration
}

func (l lsSlow) Start(ctx context.Context, o tslocal.StartOptions) error {
	if o.AuthKey != "" {
		l.h.clock.Advance(l.d)
	}
	return l.localAPI.Start(ctx, o)
}

// TestLoginStaysInItsTime: a slow tailscaled, a server that is silent, a sign-in that slips through as it is taken back and
// a logout that nobody answers do not leave a login in doubt.
func TestLoginStaysInItsTime(t *testing.T) {
	for _, start := range []time.Duration{0, 16 * time.Second, 21 * time.Second} {
		h, tt, f := liSetupFlow(t, "NeedsLogin", tslocal.Prefs{ControlURL: lsServer}, -1)
		f.slips, f.silent = 1, true
		inner := tt.d.local
		tt.d.local = func() localAPI { return lsSlow{inner(), h, start} }
		_, took, err := lsApply(t, h, tt, LoginInput{AuthKey: lsKey})
		lsRefused(t, err, errcode.TailscaleLoginFailed, "")
		if limit := tt.nodeLogin().Spec.ApplyTimeout; took < max(start, nodeLoginWait) || took >= limit-5*time.Second {
			t.Errorf("with a start of %s the login took %s of its %s", start, took, limit)
		}
		if effects := liEffects(t, h); len(effects) != 1 || effects[0].State != core.EffectSkipped {
			t.Errorf("effects %+v, want one skipped", effects)
		}
	}
}

// TestLoginEndsAnEarlierSignIn: the plan says what is lost with a sign-in that ended but could still be renewed, and says
// nothing of one that is gone already.
func TestLoginEndsAnEarlierSignIn(t *testing.T) {
	const says = "its last sign-in at https://old.example.com ended and could still be renewed there; " +
		"after this login, even a failed one, the host notices that only when Tailscale restarts on it"
	for name, tc := range map[string]struct {
		state, link string
		key, want   bool
	}{
		"its key expired":                   {state: "NeedsLogin", key: true, want: true},
		"tailscaled asks for a visit":       {state: "NeedsLogin", key: true, link: lsOther + "/register/x"},
		"logged out":                        {state: "NeedsLogin"},
		"signed in, for a login once again": {state: "Running", key: true},
	} {
		h, tt := liSetup(t, tc.state, tslocal.Prefs{ControlURL: lsOther}, 0)
		h.local.Status.HaveNodeKey, h.local.Status.AuthURL = tc.key, tc.link
		plan, err := tt.nodeLogin().Handler.Plan(context.Background(), h.env(""), lsInput(t, LoginInput{AuthKey: lsKey, Relogin: true}))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := slices.Contains(plan.Diff, core.DiffLine{Op: " ", Text: says}); got != tc.want {
			t.Errorf("%s: the plan says so: %v; diff %+v", name, got, plan.Diff)
		}
		if st, _, err := stRead(t, h); err != nil || st.Expired != (tc.key && tc.state == "NeedsLogin") {
			t.Errorf("%s: the status says expired: %v, %v", name, st.Expired, err)
		}
	}
}

// The control server is gone, refuses, or takes the logout and says nothing.
func TestLogoutWithoutServer(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		err    error
		silent bool
		took   time.Duration
	}{
		"gone or refusing": {err: &tslocal.APIError{StatusCode: 500, Message: "logout: fetch control key: connection refused"}},
		"hanging":          {silent: true, took: nodeLogoutWait},
	} {
		t.Run(name, func(t *testing.T) {
			signedOut := func(t *testing.T, h *tsHost, start time.Time) {
				t.Helper()
				if h.local.Status.BackendState != "NeedsLogin" || h.local.Prefs.ControlURL != "" || h.local.Drops != 1 {
					t.Errorf("the node is %s and names %q after %d drops, want it signed out of every server", h.local.Status.BackendState, h.local.Prefs.ControlURL, h.local.Drops)
				}
				if took := h.clock.Now().Sub(start); took != tc.took {
					t.Errorf("took %s, want %s", took, tc.took)
				}
			}
			setup := func(t *testing.T, state string) (*tsHost, ts, time.Time) {
				h, tt, f := liSetupFlow(t, state, tslocal.Prefs{ControlURL: lsServer, WantRunning: true}, 0)
				h.local.Errs["Logout"], f.silent = tc.err, tc.silent
				return h, tt, h.clock.Now()
			}
			t.Run("logout", func(t *testing.T) {
				h, tt, start := setup(t, "Running")
				handler := tt.nodeLogout().Handler
				var err error
				liDrive(t, h, func() { _, err = handler.Apply(ctx, h.env("c1"), json.RawMessage(`{}`)) })
				if err != nil {
					t.Fatal(err)
				}
				if err := handler.Verify(ctx, h.env("c1"), json.RawMessage(`{}`), json.RawMessage(`{}`)); err != nil {
					t.Error(err)
				}
				signedOut(t, h, start)
			})
			t.Run("the undo of a login", func(t *testing.T) {
				h, tt, start := setup(t, "NeedsLogin")
				handler := tt.nodeLogin().Handler
				if _, err := handler.Apply(ctx, h.env("c1"), lsInput(t, LoginInput{AuthKey: lsKey})); err != nil {
					t.Fatal(err)
				}
				var err error
				liDrive(t, h, func() { _, err = handler.Inverse(ctx, h.env("c1"), liEffects(t, h)[0]) })
				if err != nil {
					t.Fatal(err)
				}
				signedOut(t, h, start)
			})
		})
	}
	// The logout that failed has stopped the node, so the change did something.
	h, tt := liSetup(t, "Running", tslocal.Prefs{}, 0)
	h.local.Errs["Logout"], h.local.Errs["DropProfile"] = &tslocal.APIError{StatusCode: 500}, tslocal.ErrUnavailable
	if _, err := tt.nodeLogout().Handler.Apply(ctx, h.env("c1"), json.RawMessage(`{}`)); err == nil || core.IsDefinite(err) {
		t.Errorf("err = %v, want one that is not definite", err)
	}
}

// neighbour is another module of the host, with one action.
type neighbour struct{}

func (neighbour) Manifest() core.Manifest {
	return core.Manifest{ID: "neighbour", Version: 1, DefaultEnabled: true, Actions: []core.ActionDef{
		core.DefineMutating[struct{}, struct{}](core.ActionSpec{Name: "neighbour.thing.touch", Version: 1, Class: core.ClassCompensable,
			Side: core.SideAgent, LockKeys: []string{"neighbour"}, ForwardOnly: true, Converges: true}, neighbour{}),
	}}
}

func (neighbour) Plan(context.Context, core.Env, struct{}) (core.PlanOutcome, error) {
	return core.PlanOutcome{Diff: []core.DiffLine{}, Guards: []core.Guard{}, StateHash: "same"}, nil
}
func (neighbour) Apply(context.Context, core.Env, struct{}) (struct{}, error) { return struct{}{}, nil }
func (neighbour) Verify(context.Context, core.Env, struct{}, struct{}) error  { return nil }

func TestLoginPlanHoldsUpNobody(t *testing.T) {
	ctx := context.Background()
	h, tt := liSetup(t, "NeedsLogin", tslocal.Prefs{}, 0)
	reg, err := core.NewRegistry(module{t: tt}, neighbour{})
	if err != nil {
		t.Fatal(err)
	}
	eng, err := lifecycle.New(lifecycle.Config{
		Side: core.SideAgent, Registry: reg, Validator: schema.NewValidator(), Journal: &coretest.MemJournal{}, Redact: schema.Redact,
		Base: h.env(""), ModuleUnits: func(string) core.Units { return h.units },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(eng.Close)
	admin := h.env("").Principal
	plan := func(action string, in json.RawMessage) string {
		pv, err := eng.Plan(ctx, admin, core.ActionRef{Name: action, Version: 1}, in, core.PlanOptions{})
		if err != nil {
			t.Fatalf("plan %s: %v", action, err)
		}
		return pv.PlanID
	}
	login := plan("tailscale.node.login", lsInput(t, LoginInput{AuthKey: lsKey, LoginServer: lsServer}))
	touch := plan("neighbour.thing.touch", json.RawMessage(`{}`))

	asked, answer := make(chan struct{}), make(chan struct{})
	h.probes.on = func() {
		close(asked)
		<-answer
	}
	type applied struct {
		v   core.ChangeView
		err error
	}
	apply := func(id string) <-chan applied {
		out := make(chan applied, 1)
		go func() {
			v, err := eng.Apply(ctx, admin, id, core.ApplyOptions{})
			out <- applied{v, err}
		}()
		return out
	}
	slow := apply(login)
	select {
	case <-asked:
	case r := <-slow:
		t.Fatalf("the login ended before the server was asked again: %+v, %v", r.v, r.err)
	}
	select {
	case r := <-apply(touch):
		if r.err != nil || r.v.State != core.StateCompleted {
			t.Errorf("the other change: %+v, %v", r.v, r.err)
		}
	case <-time.After(10 * time.Second):
		t.Error("the other change waited for the control server")
	}
	close(answer)
	if r := <-slow; r.err != nil || r.v.State != core.StateCompleted {
		t.Errorf("the login: %+v, %v", r.v, r.err)
	}
}

func TestControlCheckRead(t *testing.T) {
	h := newTSHost(t)
	h.local.Errs = map[string]error{"Status": tslocal.ErrUnavailable, "Prefs": tslocal.ErrUnavailable}
	h.probes.answer = control.Result{State: control.Upgrade, Detail: "the proxy there drops the upgrade", Version: "0.29.9", ServerKey: "mkey:aa", Cloudflare: true}
	def := h.ts().controlCheck()
	raw, err := def.Handler.Read(context.Background(), h.env(""), json.RawMessage(`{"loginServer":"https://HS.example.com/"}`))
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"state":"upgrade","detail":"the proxy there drops the upgrade","version":"0.29.9","serverKey":"mkey:aa","cloudflare":true}`
	if string(raw) != want || !slices.Equal(h.probes.asked, []string{lsServer}) {
		t.Errorf("answer %s after asking %v, want %s of %s", raw, h.probes.asked, want, lsServer)
	}
	if _, err := def.Handler.Read(context.Background(), h.env(""), json.RawMessage(`{"loginServer":"hs.example.com"}`)); errcode.From(err).Code != errcode.InvalidInput {
		t.Errorf("a server without https: %v", err)
	}
}

// lsMoving changes the node while it answers a whois.
type lsMoving struct {
	localAPI
	change func()
}

func (m lsMoving) WhoIs(ctx context.Context, addr netip.Addr) (*tslocal.WhoIs, error) {
	m.change()
	return m.localAPI.WhoIs(ctx, addr)
}

// TestWhoisInAMove: while the controller's host moves from a Headscale network to Tailscale, its preferences name
// Tailscale from the first moment, and a whois answers from the Headscale network, whose admin gives users any name, until
// the new sign-in has ended. No answer of that time names Tailscale.
func TestWhoisInAMove(t *testing.T) {
	h := newTSHost(t)
	boss := netip.MustParseAddr("100.64.0.1")
	h.local.Whois = map[netip.Addr]*tslocal.WhoIs{boss: {Node: &tslocal.WhoIsNode{StableID: "1"}, UserProfile: &tslocal.UserProfile{ID: 1, LoginName: "boss@example.com"}}}
	node := func(server string, online bool) {
		self := *h.local.Status.Self
		self.Online = online
		st := *h.local.Status
		st.Self = &self
		h.local.Status, h.local.Prefs = &st, &tslocal.Prefs{ControlURL: server, WantRunning: true}
	}
	asks := func(what, want string, during func()) {
		t.Helper()
		tt := h.ts()
		if during != nil {
			inner := tt.d.local
			tt.d.local = func() localAPI { return lsMoving{inner(), during} }
		}
		_, raw, err := tt.whois().Handler.Reveal(context.Background(), h.env(""), json.RawMessage(`{"addr":"`+boss.String()+`"}`))
		var got Whois
		if err == nil {
			err = json.Unmarshal(raw, &got)
		}
		if err != nil || got.LoginName != "boss@example.com" || got.ControlServer != want {
			t.Errorf("%s: the whois answers %s, %v; want the server %q", what, raw, err, want)
		}
	}
	node(lsServer, true)
	asks("in the Headscale network", lsServer, nil)
	asks("the move begins during the whois", "", func() { node(tslocal.TailscaleControl, false) })
	asks("the move has begun", "", nil)
	h.local.Status.BackendState = "NeedsLogin"
	asks("tailscaled waits for the sign-in", "", nil)
	asks("the move ends during the whois", "", func() { node(tslocal.TailscaleControl, true) })
	asks("the move has ended", tslocal.TailscaleControl, nil)
	h.local.Status.Self = nil
	asks("tailscaled knows nothing of itself", "", nil)
}

func TestReadsNameTheControlServer(t *testing.T) {
	h := newTSHost(t)
	h.local.Prefs = &tslocal.Prefs{ControlURL: "https://HS.example.com:443"}
	h.local.Status.Self.PublicKey = "nodekey:" + strings.Repeat("0", 64)
	st, _, err := stRead(t, h)
	if err != nil || st.ControlServer != lsServer || st.Self.NodeKey != "" {
		t.Errorf("status names %q and the key %q, %v; want %s and none", st.ControlServer, st.Self.NodeKey, err, lsServer)
	}
	if _, w, err := whoisRead(t, h, `{"addr":"100.64.0.9"}`); err != nil || w.ControlServer != lsServer {
		t.Errorf("whois names %q, %v; want %s", w.ControlServer, err, lsServer)
	}

	tt := h.ts()
	inner := tt.d.local
	tt.d.local = func() localAPI { return lsMoving{inner(), func() { h.local.Prefs = &tslocal.Prefs{} }} }
	_, raw, err := tt.whois().Handler.Reveal(context.Background(), h.env(""), json.RawMessage(`{"addr":"100.64.0.9"}`))
	if err != nil || !strings.Contains(string(raw), `"controlServer":""`) {
		t.Errorf("a whois during which the server changed: %s, %v; want no server", raw, err)
	}
	h.local.Errs = map[string]error{"Prefs": errors.New("gone")}
	if _, _, err := whoisRead(t, h, `{"addr":"100.64.0.9"}`); errcode.From(err).Code != errcode.TailscaleUnavailable {
		t.Errorf("a whois without preferences: %v, want tailscale.unavailable", err)
	}
}
