package tailscale

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
	"github.com/darkraise/darkpanel/internal/modules/tailscale/control"
	"github.com/darkraise/darkpanel/internal/modules/tailscale/link"
	"github.com/darkraise/darkpanel/internal/platform/tslocal"
)

const (
	nodeLoginResource = ID + ".node:self"
	// nodeLoginCommitWait is how long a login whose answer was lost may still complete: tailscaled keeps trying
	// the control server after the call returns.
	nodeLoginCommitWait = 2 * time.Minute
	// nodeLoginTime is what a login has, with nodeLoginWait and then twice nodeSettleWait and a logout to take back one that
	// went through too late. It is the most that an action may have without being a long one.
	nodeLoginTime = 45 * time.Second
	// nodeLoginWait is how long after its start a login may still go through.
	nodeLoginWait = 20 * time.Second
	nodeLoginPoll = 500 * time.Millisecond
	// nodeLoginErrorStands is how long tailscaled must report the same error before a login ends with it: it tries again
	// by itself, and an error that goes was not the last word.
	nodeLoginErrorStands = 3 * time.Second
	// nodeSettleWait is how long tailscaled has to say where it stands after it was started or signed out.
	nodeSettleWait = 5 * time.Second
	// nodeLogoutWait is how long the control server has to take a logout.
	nodeLogoutWait = 10 * time.Second
	// nodeLoginAnswer covers a plan that asks a control server.
	nodeLoginAnswer = controlCheckWait + 5*time.Second
	// maxLoginError is the most characters of tailscaled's own words that a refusal quotes.
	maxLoginError = 200
)

var (
	nodeLoginTag      = lazyregexp.New(`^tag:[a-z0-9][a-z0-9-]{0,62}$`)
	nodeLoginHostname = lazyregexp.New(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
)

// nodeLogin is tailscale.node.login: it logs the node in with an auth key, or logs it in again with relogin. Its
// undo logs out a node that was logged out before; the identity a relogin replaced cannot be restored.
func (t ts) nodeLogin() core.ActionDef {
	return core.DefineMutating[LoginInput, LoginResult](core.ActionSpec{
		Name: ID + ".node.login", Summary: "Log the node in to a tailnet with an auth key.",
		Version: 1, Class: core.ClassCompensable, Side: core.SideAgent, LockKeys: []string{lockKey},
		Guards:        []core.GuardSpec{{ID: link.GuardID, Overridable: true}},
		Available:     t.available,
		AnswerTimeout: nodeLoginAnswer,
		ApplyTimeout:  nodeLoginTime,
	}, nodeLoginHandler{t: t})
}

// nodeLoginHandler is node.login's handler.
type nodeLoginHandler struct{ t ts }

// nodeLoginLoggedIn reads whether the node is logged in; known is false while the backend has not started.
func nodeLoginLoggedIn(st *tslocal.Status) (loggedIn, known bool) {
	switch st.BackendState {
	case "NoState":
		return false, false
	case "NeedsLogin":
		return false, true
	}
	return true, true
}

// nodeLoginSettled reports whether a login has finished: the node runs, or waits for an admin's approval.
func nodeLoginSettled(st *tslocal.Status) bool {
	return st.BackendState == "Running" || st.BackendState == "NeedsMachineAuth"
}

// nodeLoginDoc is the login effect's state document: State is what an undo restores, Version what it cannot.
func nodeLoginDoc(st *tslocal.Status) core.StateDoc {
	loggedIn, _ := nodeLoginLoggedIn(st)
	doc := nodeLoginFlagDoc(loggedIn)
	doc.Version, _ = json.Marshal(map[string]string{"backendState": st.BackendState})
	return doc
}

// nodeLoginFlagDoc is a state document holding only the login flag.
func nodeLoginFlagDoc(loggedIn bool) core.StateDoc {
	b, _ := json.Marshal(map[string]bool{"loggedIn": loggedIn})
	return core.StateDoc{State: b}
}

// nodeLoginSelfName is the node's MagicDNS name, or "this node" when it has none.
func nodeLoginSelfName(st *tslocal.Status) string {
	if st.Self == nil || st.Self.DNSName == "" {
		return "this node"
	}
	return strings.TrimSuffix(st.Self.DNSName, ".")
}

// nodeLoginInvalid is a definite request.invalid_input refusal, with one field error at path when path is set.
func nodeLoginInvalid(path, detail string) error {
	e := &errcode.Error{Code: errcode.InvalidInput, Detail: detail}
	if path != "" {
		e.Fields = []errcode.FieldError{{Path: path, Message: detail}}
	}
	return core.Definite(e)
}

// nodeLoginNotStarted refuses a plan on a node whose backend has not started, which says nothing of its login.
func nodeLoginNotStarted() error {
	return core.Definite(errcode.New(errcode.TailscaleUnavailable, "tailscaled has not finished starting; plan again in a moment"))
}

// nodeLoginValidate checks the input's shape, and that the caller may name a control server: that server decides whose
// network the host is in.
func nodeLoginValidate(env core.Env, in LoginInput) error {
	if in.LoginServer != "" {
		if err := core.RequireScope(env, core.ScopeAdmin); err != nil {
			return core.Definite(err)
		}
	}
	switch {
	case in.AuthKey == "":
		return nodeLoginInvalid("/authKey", "the auth key is empty")
	case strings.ContainsFunc(in.AuthKey, unicode.IsSpace):
		return nodeLoginInvalid("/authKey", "the auth key contains whitespace")
	case in.Hostname != "" && !nodeLoginHostname.MatchString(in.Hostname):
		return nodeLoginInvalid("/hostname", "the host name must be one DNS label: letters, digits and inner hyphens, at most 63 characters")
	}
	for i, tag := range in.AdvertiseTags {
		if !nodeLoginTag.MatchString(tag) {
			return nodeLoginInvalid("/advertiseTags/"+strconv.Itoa(i), tag+" is not a tag:<name> with a lower-case name")
		}
	}
	return nil
}

// nodeLoginRefusal classifies a failed call with secret taken out of every text: a socket that does not answer and
// a 4xx answer guarantee tailscaled did nothing, so they come back definite; any other error is in doubt.
func nodeLoginRefusal(err error, what, secret string) error {
	redact := func(s string) string {
		if secret == "" {
			return s
		}
		return strings.ReplaceAll(s, secret, "[redacted]")
	}
	cause := errors.New(redact(err.Error()))
	var api *tslocal.APIError
	switch {
	case errors.Is(err, tslocal.ErrUnavailable):
		return core.Definite(errcode.Wrap(errcode.TailscaleUnavailable, cause, "tailscaled does not answer on its socket"))
	case errors.As(err, &api) && api.StatusCode >= 400 && api.StatusCode <= 499:
		return core.Definite(errcode.Wrap(errcode.InvalidInput, cause, "tailscaled refused the "+what+": "+redact(api.Message)))
	}
	// A new error, not a wrap: the original's text may carry the secret.
	return errors.New("tailscale: " + what + ": " + cause.Error())
}

// nodeLoginStatus reads the node's status.
func nodeLoginStatus(ctx context.Context, local localAPI) (*tslocal.Status, error) {
	st, err := local.Status(ctx)
	if err != nil {
		return nil, fmt.Errorf("tailscale: read the status: %w", err)
	}
	return st, nil
}

// nodeLoginTarget is the control server that a login with in goes to, on a node whose preferences name stored. The kind
// of the key decides where none is named: a host whose sign-in at another server failed still names that server, and
// would send it a key of Tailscale.
func nodeLoginTarget(in LoginInput, stored string, loggedIn bool) (string, error) {
	target := stored
	switch tailscaleKey := strings.HasPrefix(in.AuthKey, "tskey-"); {
	case in.LoginServer != "" && tailscaleKey:
		return "", nodeLoginInvalid("/authKey", "this is a key of Tailscale; leave the control server empty, or use a key of that server")
	case in.LoginServer != "":
		var err error
		if target, err = loginServer(in.LoginServer); err != nil {
			return "", err
		}
	case tailscaleKey:
		target = tslocal.TailscaleControl
	case strings.HasPrefix(in.AuthKey, "hskey-") && stored == tslocal.TailscaleControl:
		return "", nodeLoginInvalid("/loginServer", "this is a key of a Headscale server; name that server")
	}
	if loggedIn && target != stored {
		return "", core.Definite(errcode.New(errcode.TailscaleOtherNetwork, "this host is signed in to "+stored+"; log it out first"))
	}
	return target, nil
}

// checkServer refuses a control server that this host cannot sign in to.
func (h nodeLoginHandler) checkServer(ctx context.Context, env core.Env, target, client string) error {
	switch r := h.t.probeControl(ctx, env, target); {
	case r.State != control.OK:
		return core.Definite(errcode.New(errcode.TailscaleControlUnreachable, "this host cannot reach "+target+": "+r.Detail))
	case ClientTooOld(client):
		return ClientTooOldError(r.Version, client)
	}
	return nil
}

// nodeLoginRemarks says what a host gives away that signs in at target, a server other than Tailscale's own.
func nodeLoginRemarks(ctx context.Context, env core.Env, target string, runSSH bool, client string) ([]core.DiffLine, error) {
	if target == tslocal.TailscaleControl {
		return nil, nil
	}
	lines := []string{target + " decides about this host's network, its DNS names and its access rules"}
	if runSSH {
		lines = append(lines, "Tailscale SSH is on, so the policy of that server decides who gets a shell")
	}
	controller, err := controllerPID(ctx, env)
	if err != nil {
		return nil, err
	}
	if controller != 0 {
		lines = append(lines, "this host runs the controller: signing in to Darkpanel by Tailscale identity stops",
			"new hosts can no longer join the tailnet while they are enrolled")
	}
	if ClientForgets(client) {
		lines = append(lines, "Tailscale "+client+" is older than 1.104 and loses its addresses when it restarts while the server is down")
	}
	diff := make([]core.DiffLine, len(lines))
	for i, l := range lines {
		diff[i] = core.DiffLine{Op: " ", Text: l}
	}
	return diff, nil
}

func (h nodeLoginHandler) Plan(ctx context.Context, env core.Env, in LoginInput) (core.PlanOutcome, error) {
	if err := nodeLoginValidate(env, in); err != nil {
		return core.PlanOutcome{}, err
	}
	// A join plans this as soon as it has installed tailscaled, and nobody plans again there.
	st, known, err := nodeUntil(ctx, env, h.t.d.local(), func(st *tslocal.Status) bool {
		_, known := nodeLoginLoggedIn(st)
		return known
	})
	if err != nil {
		return core.PlanOutcome{}, err
	}
	if !known {
		return core.PlanOutcome{}, nodeLoginNotStarted()
	}
	loggedIn, _ := nodeLoginLoggedIn(st)
	lp, prefs, err := h.t.currentLinkPrefs(ctx)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	stored := tslocal.ControlServer(prefs)
	target, err := nodeLoginTarget(in, stored, loggedIn)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	if loggedIn && !in.Relogin {
		return core.PlanOutcome{}, nodeLoginInvalid("/relogin", "the node is logged in as "+nodeLoginSelfName(st)+"; set relogin to log it in again")
	}
	if in.LoginServer != "" {
		if err := h.checkServer(ctx, env, target, st.Version); err != nil {
			return core.PlanOutcome{}, err
		}
	}
	after := lp
	after.WantRunning = true
	change := link.Change{Kind: "prefs", After: after}
	diff := []core.DiffLine{{Op: "-", Text: "node: logged out"}, {Op: "+", Text: "node: logged in with an auth key"}}
	if loggedIn {
		change.Kind = "relogin"
		diff = []core.DiffLine{{Op: "-", Text: "node: logged in as " + nodeLoginSelfName(st)}, {Op: "+", Text: "node: logged in again with an auth key"}}
	} else if st.HaveNodeKey && st.AuthURL == "" {
		// tailscaled is still connected and comes back when its network takes the end back. Started for a login it waits for a
		// visit to a link instead, also after the login was taken back.
		diff = append(diff, core.DiffLine{Op: " ", Text: "its last sign-in at " + stored + " ended and could still be renewed there; " +
			"after this login, even a failed one, the host notices that only when Tailscale restarts on it"})
	}
	g, err := h.t.linkGuard(ctx, env, in.Guarded, lp, change)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	if target != stored {
		diff = append(diff, core.DiffLine{Op: "-", Text: "control server: " + stored}, core.DiffLine{Op: "+", Text: "control server: " + target})
	}
	if in.Hostname != "" {
		diff = append(diff, core.DiffLine{Op: "+", Text: "hostname: " + in.Hostname})
	}
	if len(in.AdvertiseTags) > 0 {
		diff = append(diff, core.DiffLine{Op: "+", Text: "advertiseTags: " + strings.Join(in.AdvertiseTags, ", ")})
	}
	remarks, err := nodeLoginRemarks(ctx, env, target, prefs.RunSSH, st.Version)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	var self string
	if st.Self != nil {
		self = st.Self.ID
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{strconv.FormatBool(loggedIn), self, stored, target}, "|")))
	return core.PlanOutcome{Diff: append(diff, remarks...), Guards: []core.Guard{g}, StateHash: hex.EncodeToString(sum[:])}, nil
}

// nodeBefore is a node as a login finds it.
type nodeBefore struct {
	at       time.Time
	loggedIn bool
	key      string // its public key
	server   string // the control server its preferences name
	prefs    *tslocal.Prefs
	failure  string // the sign-in error its health tells already
}

// Apply journals the effect before Start, so a lost answer leaves an intended effect for the engine to settle. A login
// that does not go through is taken back.
func (h nodeLoginHandler) Apply(ctx context.Context, env core.Env, in LoginInput) (LoginResult, error) {
	if err := nodeLoginValidate(env, in); err != nil {
		return LoginResult{}, err
	}
	began := env.Clock.Now()
	local := h.t.d.local()
	st, err := nodeLoginStatus(ctx, local)
	if err != nil {
		return LoginResult{}, err
	}
	// The engine planned again just before, but tailscaled may have restarted since: an unknown login journaled as
	// logged out would make the undo log out a node that was logged in.
	was, known := nodeLoginLoggedIn(st)
	if !known {
		return LoginResult{}, nodeLoginNotStarted()
	}
	p, err := local.Prefs(ctx)
	if err != nil {
		return LoginResult{}, fmt.Errorf("tailscale: read the preferences: %w", err)
	}
	before := nodeBefore{at: began, loggedIn: was, key: nodeKey(st.Self), server: tslocal.ControlServer(p), prefs: p, failure: loginError(st.Health)}
	target, err := nodeLoginTarget(in, before.server, was)
	if err != nil {
		return LoginResult{}, err
	}
	prefs := *p
	prefs.WantRunning, prefs.LoggedOut = true, false
	if target != before.server {
		prefs.ControlURL = target
	}
	if in.Hostname != "" {
		prefs.Hostname = in.Hostname
	}
	if len(in.AdvertiseTags) > 0 {
		prefs.AdvertiseTags = slices.Clone(in.AdvertiseTags)
	}
	after := nodeLoginFlagDoc(true)
	seq, err := env.Effects.Intend(ctx, core.Effect{
		Kind: core.EffectModify, Resource: nodeLoginResource, Local: false, CommitWait: nodeLoginCommitWait,
		Before: nodeLoginFlagDoc(was), After: &after,
	}, nil)
	if err != nil {
		return LoginResult{}, err
	}
	settled, why, refusal := nodeSignIn(ctx, env, local, in.AuthKey, &prefs, before)
	if settled == nil && refusal == nil {
		why = loginText(why, in.AuthKey)
		if settled, err = nodeTakeBack(ctx, env, local, before); err != nil {
			if ctx.Err() != nil {
				return LoginResult{}, ctx.Err()
			}
			return LoginResult{}, fmt.Errorf("tailscale: %s; the login could not be taken back: %s", why, loginText(err.Error(), in.AuthKey))
		}
		refusal = core.Definite(errcode.New(errcode.TailscaleLoginFailed, why))
	}
	if settled == nil {
		if err := env.Effects.Skipped(ctx, seq); err != nil {
			return LoginResult{}, err
		}
		return LoginResult{}, refusal
	}
	if err := env.Effects.Made(ctx, seq, nodeLoginResource, nodeLoginDoc(settled)); err != nil {
		return LoginResult{}, err
	}
	res := LoginResult{BackendState: settled.BackendState, Addresses: []string{}, ControlServer: target}
	if settled.Self != nil {
		res.DNSName = strings.TrimSuffix(settled.Self.DNSName, ".")
	}
	addrs := slices.Clone(settled.TailscaleIPs)
	slices.SortStableFunc(addrs, func(a, b netip.Addr) int {
		switch {
		case a.Is4() == b.Is4():
			return 0
		case a.Is4():
			return -1
		}
		return 1
	})
	for _, a := range addrs {
		res.Addresses = append(res.Addresses, a.String())
	}
	return res, nil
}

// nodeSignIn starts a login and waits for it. It answers the status of a login that went through, or why one did not; the
// error is a refusal under which tailscaled did nothing at all.
func nodeSignIn(ctx context.Context, env core.Env, local localAPI, key string, prefs *tslocal.Prefs, before nodeBefore) (st *tslocal.Status, why string, err error) {
	if err := local.Start(ctx, tslocal.StartOptions{AuthKey: key, UpdatePrefs: prefs}); err != nil {
		if refusal := nodeLoginRefusal(err, "login", key); core.IsDefinite(refusal) {
			return nil, "", refusal
		}
		return nil, "tailscaled did not start the login: " + err.Error(), nil
	}
	if err := local.LoginInteractive(ctx); err != nil {
		return nil, "tailscaled did not start the login: " + err.Error(), nil
	}
	st, why = nodeLoginAwait(ctx, env, local, before)
	return st, why, nil
}

// nodeLoginAwait polls the status until the node is signed in, until nodeLoginWait after the login began, or until the same
// error has stood for nodeLoginErrorStands. A node that was signed in reads Running throughout; there a new public key tells.
func nodeLoginAwait(ctx context.Context, env core.Env, local localAPI, before nodeBefore) (*tslocal.Status, string) {
	var failure string
	var since time.Time
	for {
		st, err := nodeLoginStatus(ctx, local)
		if err != nil {
			return nil, err.Error()
		}
		if key := nodeKey(st.Self); nodeLoginSettled(st) && (!before.loggedIn || key != "" && key != before.key) {
			return st, ""
		}
		now := env.Clock.Now()
		if said := loginError(st.Health); said != failure {
			failure, since = said, now
		}
		// What tailscaled said before this login began tells nothing of it, until it has said something else.
		if failure != before.failure {
			before.failure = ""
		}
		if failure != "" && failure != before.failure && now.Sub(since) >= nodeLoginErrorStands {
			return nil, "tailscaled could not sign in: " + failure
		}
		if now.Sub(before.at) >= nodeLoginWait {
			if failure == "" {
				failure = "tailscaled is still in the state " + st.BackendState
			}
			return nil, fmt.Sprintf("no sign-in within %d s: %s", int(nodeLoginWait/time.Second), failure)
		}
		if err := nodePause(ctx, env); err != nil {
			return nil, err.Error()
		}
	}
}

// nodePause waits for nodeLoginPoll.
func nodePause(ctx context.Context, env core.Env) error {
	tick := make(chan struct{})
	timer := env.Clock.AfterFunc(nodeLoginPoll, func() { close(tick) })
	select {
	case <-tick:
		return nil
	case <-ctx.Done():
		timer.Stop()
		return ctx.Err()
	}
}

// nodeUntil polls the status until ok holds, for at most nodeSettleWait, and answers the last one it read.
func nodeUntil(ctx context.Context, env core.Env, local localAPI, ok func(*tslocal.Status) bool) (*tslocal.Status, bool, error) {
	deadline := env.Clock.Now().Add(nodeSettleWait)
	for {
		st, err := nodeLoginStatus(ctx, local)
		if err != nil {
			return nil, false, err
		}
		if ok(st) {
			return st, true, nil
		}
		if !env.Clock.Now().Before(deadline) {
			return st, false, nil
		}
		if err := nodePause(ctx, env); err != nil {
			return nil, false, err
		}
	}
}

// nodeTakeBack ends a login that did not go through: started with the preferences from before, tailscaled gives the
// attempt up for good and leaves the key unused. It answers no status once the node is as it was, and that of a login
// that went through at the last moment on a node that was signed in, whose identity from before is gone. A node that was
// signed out is signed out again. The error leaves the login in doubt.
func nodeTakeBack(ctx context.Context, env core.Env, local localAPI, before nodeBefore) (*tslocal.Status, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for range 2 {
		if err := local.Start(ctx, tslocal.StartOptions{UpdatePrefs: before.prefs}); err != nil {
			return nil, err
		}
		st, settled, err := nodeUntil(ctx, env, local, func(st *tslocal.Status) bool {
			if before.loggedIn {
				key := nodeKey(st.Self)
				return key == before.key || key != "" && nodeLoginSettled(st)
			}
			return st.BackendState == "NeedsLogin" || nodeLoginSettled(st)
		})
		if err != nil {
			return nil, err
		}
		if !settled {
			return nil, errors.New("tailscaled is in the state " + st.BackendState)
		}
		if before.loggedIn && nodeKey(st.Self) != before.key {
			return st, nil
		}
		if before.loggedIn || st.BackendState == "NeedsLogin" {
			p, err := local.Prefs(ctx)
			if err != nil {
				return nil, err
			}
			if server := tslocal.ControlServer(p); server != before.server {
				return nil, errors.New("tailscaled still names " + server)
			}
			return nil, nil
		}
		if err := nodeSignOut(ctx, env, local); err != nil {
			return nil, err
		}
	}
	return nil, errors.New("the node signs in again and again")
}

// nodeSignOut logs the node out. A control server that does not take that within nodeLogoutWait is not needed for it:
// the sign-in is then dropped on this host alone, together with the server's name.
func nodeSignOut(ctx context.Context, env core.Env, local localAPI) error {
	asking, cancel := within(ctx, env.Clock, nodeLogoutWait)
	err := local.Logout(asking)
	cancel()
	if err == nil {
		return nil
	}
	if refusal := nodeLoginRefusal(err, "logout", ""); core.IsDefinite(refusal) || ctx.Err() != nil {
		return refusal
	}
	// Not a refusal, whatever it is: the logout has stopped the node already.
	if err := local.DropProfile(ctx); err != nil {
		return fmt.Errorf("tailscale: drop the sign-in on this host: %w", err)
	}
	return nil
}

// loginError is the reason that tailscaled's health list tells for the last login that failed, "" when it tells none. A
// canceled login is none: a second attempt has replaced it.
func loginError(health []string) string {
	for _, line := range health {
		if _, reason, ok := strings.Cut(line, "The last login error was: "); ok && !strings.Contains(reason, "context canceled") {
			return strings.TrimSpace(reason)
		}
	}
	return ""
}

// loginText is what tailscaled or a control server said, fit for a refusal: without the auth key and without control
// characters, cut at maxLoginError characters.
func loginText(s, key string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, strings.ReplaceAll(s, key, "[redacted]"))
	if r := []rune(s); len(r) > maxLoginError {
		return string(r[:maxLoginError])
	}
	return s
}

// Verify checks the host from the input alone, as recovery calls it without an output.
func (h nodeLoginHandler) Verify(ctx context.Context, _ core.Env, _ LoginInput, _ LoginResult) error {
	st, err := nodeLoginStatus(ctx, h.t.d.local())
	if err != nil {
		return err
	}
	if !nodeLoginSettled(st) {
		return fmt.Errorf("tailscale: the backend state is %s after the login, want Running or NeedsMachineAuth", st.BackendState)
	}
	return nil
}

func (h nodeLoginHandler) Observe(ctx context.Context, _ core.Env, e core.Effect) (core.Observation, error) {
	if e.Resource != nodeLoginResource {
		return core.Observation{}, fmt.Errorf("tailscale: observe %s: the login handler observes only %s", e.Resource, nodeLoginResource)
	}
	st, err := nodeLoginStatus(ctx, h.t.d.local())
	if err != nil {
		return core.Observation{}, err
	}
	return core.Observation{Current: nodeLoginDoc(st), Matches: 1, Exclusive: true}, nil
}

// Inverse logs out a node the login found logged out. After a relogin it does nothing: the node stays logged in,
// which is the state the undo restores, and the identity the relogin replaced cannot be brought back.
func (h nodeLoginHandler) Inverse(ctx context.Context, env core.Env, e core.Effect) (core.InverseResult, error) {
	var before struct {
		LoggedIn *bool `json:"loggedIn"`
	}
	if err := json.Unmarshal(e.Before.State, &before); err != nil {
		return core.InverseResult{}, fmt.Errorf("tailscale: decode the before state of effect %d: %w", e.Seq, err)
	}
	if before.LoggedIn == nil {
		return core.InverseResult{}, fmt.Errorf("tailscale: the before state of effect %d has no loggedIn flag", e.Seq)
	}
	if *before.LoggedIn {
		return core.InverseResult{}, nil
	}
	return core.InverseResult{}, nodeSignOut(ctx, env, h.t.d.local())
}
