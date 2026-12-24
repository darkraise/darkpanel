package listen

import (
	"context"
	"crypto/tls"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/store"
)

// CheckInterval is how often the service reads the Tailscale addresses and
// checks the leaf's age (spec section 20).
const CheckInterval = 10 * time.Second

// Config configures Start.
type Config struct {
	Specs     []Spec // from ParseSpecs
	Hostname  string // the leaf's first DNS SAN
	DB        *store.DB
	Authority *Authority
	Clock     core.Clock
	Handler   http.Handler
	// BaseContext is SetConfig.BaseContext.
	BaseContext func(net.Listener) context.Context
	// Log receives the listener changes and the state message; nil discards.
	Log *slog.Logger
	// Interfaces lists interface addresses; nil means SystemInterfaceAddrs.
	Interfaces InterfaceAddrs
	// Bind opens the sockets; nil means Bind.
	Bind BindFunc
	// OnServeError is SetConfig.OnServeError.
	OnServeError func(error)
	// Sources are the certificate sources' dependencies; nil means no
	// source and no extra name: every handshake gets the Darkpanel CA leaf.
	Sources *SourceDeps
}

// State is what the UI footer and serve's log report.
type State struct {
	// TailscaleBound is true while at least one Tailscale address is served.
	TailscaleBound bool
	// Message is one sentence for the operator, such as "No Tailscale
	// address found; serving loopback only."
	Message   string
	Listeners []Bound
	// Tailscale holds the Tailscale addresses with a bound endpoint.
	Tailscale []netip.Addr
}

// Service runs the controller's listeners: it binds the endpoints of the
// specs, keeps the leaf current and, every CheckInterval, follows the
// Tailscale addresses and renews the leaf when due.
type Service struct {
	cfg   Config
	leaf  *Leaf
	tls   *tls.Config // the one configuration every HTTPS listener clones
	set   *Set
	state atomic.Pointer[State]
	// checks is every check's context. Shutdown ends it, since a check may
	// wait for the host's agent or for a request while it holds mu.
	checks     context.Context
	stopChecks context.CancelFunc
	onTailnet  atomic.Bool // whether the last look found a Tailscale address

	mu     sync.Mutex        // serialises checks and Shutdown
	ts     *TailscaleWatcher // nil without the tailscale listener
	timer  core.Timer
	closed bool
}

// Start binds the listeners and arms the periodic check. With the tailscale
// listener it first binds the addresses saved in core_meta, replaced by
// those of tailscale0 when that interface exists, so a restart serves the
// tailnet before tailscaled is up. A failed bind fails Start, except an
// IPv6 loopback address the host lacks and a Retry endpoint, which later
// checks retry.
func Start(ctx context.Context, cfg Config) (*Service, error) {
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	s := &Service{cfg: cfg, leaf: NewLeaf(cfg.Authority, cfg.Clock, cfg.Hostname)}
	s.checks, s.stopChecks = context.WithCancel(context.Background())
	if cfg.Sources != nil {
		sources := *cfg.Sources
		if HasTailscale(cfg.Specs) {
			sources.OnTailnet = s.onTailnet.Load
		}
		s.leaf.useSources(sources)
	}
	s.tls = s.leaf.TLSConfig()
	s.set = NewSet(SetConfig{Handler: cfg.Handler, BaseContext: cfg.BaseContext, TLS: s.tls, Bind: cfg.Bind, Log: cfg.Log,
		OnServeError: cfg.OnServeError})
	if HasTailscale(cfg.Specs) {
		ts, err := NewTailscaleWatcher(ctx, cfg.DB, cfg.Interfaces, cfg.Log)
		if err != nil {
			return nil, err
		}
		s.ts = ts
		s.onTailnet.Store(len(ts.Addrs()) > 0)
	}
	if err := s.apply(ctx); err != nil {
		_ = s.set.Shutdown(ctx)
		return nil, err
	}
	s.publish(true)
	s.mu.Lock()
	s.timer = cfg.Clock.AfterFunc(CheckInterval, s.check)
	s.mu.Unlock()
	return s, nil
}

// TLSConfig is the configuration the HTTPS listeners serve with. Other
// listeners that serve the web certificate, such as the runtime listeners,
// clone it, so every listener presents the same leaf. No session ticket keys
// are set on it, and http.Server clones it once more when it serves, so each
// listener generates its own keys: a TLS session resumes only on the listener
// that issued it. It first issues the leaf when none exists yet: with only
// plain listeners nothing else issues one.
func (s *Service) TLSConfig(ctx context.Context) (*tls.Config, error) {
	ctx, cancel := context.WithTimeout(ctx, CheckInterval)
	defer cancel()
	if err := s.leaf.EnsureIssued(ctx); err != nil {
		return nil, err
	}
	return s.tls, nil
}

// State returns the current listener state.
func (s *Service) State() State {
	st := *s.state.Load()
	st.Listeners = slices.Clone(st.Listeners)
	return st
}

// Shutdown stops the checks and the listeners, letting running requests
// finish until ctx ends.
func (s *Service) Shutdown(ctx context.Context) error {
	s.stopChecks()
	s.mu.Lock()
	s.closed = true
	if s.timer != nil {
		s.timer.Stop()
	}
	s.mu.Unlock()
	err := s.set.Shutdown(ctx)
	st := &State{Message: "The listeners are shut down."}
	if prev := s.state.Swap(st); prev == nil || prev.Message != st.Message {
		s.cfg.Log.Info("listen: " + st.Message)
	}
	return err
}

func (s *Service) check() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	ctx, cancel := context.WithTimeout(s.checks, CheckInterval)
	defer cancel()
	if s.ts != nil {
		s.ts.Refresh(ctx)
		s.onTailnet.Store(len(s.ts.Addrs()) > 0)
	}
	if err := s.apply(ctx); err != nil {
		s.cfg.Log.Warn("listen: not every listener is bound; retrying at the next check", "err", err)
	}
	s.publish(false)
	s.timer = s.cfg.Clock.AfterFunc(CheckInterval, s.check)
}

// tailscale returns the Tailscale addresses to serve, none without the
// tailscale listener.
func (s *Service) tailscale() []netip.Addr {
	if s.ts == nil {
		return nil
	}
	return s.ts.Addrs()
}

func (s *Service) apply(ctx context.Context) error {
	eps := Endpoints(s.cfg.Specs, s.tailscale())
	var ips []netip.Addr
	for _, e := range eps {
		if e.TLS {
			ips = append(ips, e.Addr.Addr())
		}
	}
	// A leaf with no HTTPS listener behind it still serves the runtime
	// listeners, so it keeps renewing with the addresses it already carries.
	cur := s.leaf.cur.Load()
	if len(ips) == 0 && cur != nil {
		ips = cur.ips
	}
	if len(ips) > 0 || cur != nil {
		issued, err := s.leaf.Ensure(ctx, ips)
		if err != nil {
			return err
		}
		if issued {
			s.cfg.Log.Info("listen: issued the web certificate", "hostname", s.cfg.Hostname, "ips", ips,
				"expires", s.cfg.Clock.Now().Add(LeafValidity).UTC().Format(time.RFC3339))
		}
	}
	return s.set.Update(ctx, eps)
}

// publish stores the state for State and logs its message when it changed,
// or always when force is set.
func (s *Service) publish(force bool) {
	bound := s.set.Bound()
	addrs := s.tailscale()
	st := &State{Listeners: bound}
	var tsURLs []string
	loopbackOnly, servesLoopback := true, false
	for _, b := range bound {
		if slices.Contains(addrs, b.Endpoint.Addr.Addr()) {
			tsURLs = append(tsURLs, b.Endpoint.URL())
			st.Tailscale = append(st.Tailscale, b.Endpoint.Addr.Addr())
		}
		if b.Endpoint.Addr.Addr().IsLoopback() {
			servesLoopback = true
		} else {
			loopbackOnly = false
		}
	}
	st.TailscaleBound = len(tsURLs) > 0
	switch {
	case !HasTailscale(s.cfg.Specs):
		st.Message = "Tailscale listener disabled by --listen."
	case st.TailscaleBound:
		st.Message = "Serving on Tailscale: " + strings.Join(tsURLs, ", ") + "."
	case len(addrs) > 0:
		st.Message = "Tailscale addresses found but not bound; see the serve log."
	case loopbackOnly && servesLoopback:
		st.Message = "No Tailscale address found; serving loopback only."
	default:
		st.Message = "No Tailscale address found; not serving on the tailnet."
	}
	var plain, unbound []string
	for _, b := range bound {
		if !b.Endpoint.TLS && !b.Endpoint.Addr.Addr().IsLoopback() {
			plain = append(plain, b.Endpoint.URL())
		}
	}
	for _, e := range Endpoints(s.cfg.Specs, addrs) {
		if e.Retry && !slices.ContainsFunc(bound, func(b Bound) bool { return b.Endpoint == e }) {
			unbound = append(unbound, e.URL())
		}
	}
	if len(plain) > 0 {
		st.Message += " Plain HTTP, not encrypted: " + strings.Join(plain, ", ") + "."
	}
	if len(unbound) > 0 {
		st.Message += " Not bound: " + strings.Join(unbound, ", ") + "; see the serve log."
	}
	prev := s.state.Swap(st)
	if force || prev == nil || prev.Message != st.Message {
		s.cfg.Log.Info("listen: " + st.Message)
	}
}
