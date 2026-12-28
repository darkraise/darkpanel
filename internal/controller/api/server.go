package api

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/darkraise/darkpanel/internal/controller/auth"
	"github.com/darkraise/darkpanel/internal/controller/events"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/ext"
)

// Session cookie names and the CSRF header (spec section 9). HTTPS
// listeners use the __Host- cookie with Secure; the plain-HTTP listeners
// (loopback, or an explicitly listed address) use the other name without
// Secure.
const (
	SessionCookieSecure = "__Host-darkpanel_session"
	SessionCookiePlain  = "darkpanel_session"
	CSRFHeader          = "X-CSRF-Token"
)

const loginPath = "/api/v1/auth/login"

// Authenticator is the part of *auth.Service the API calls.
type Authenticator interface {
	Login(ctx context.Context, r auth.LoginRequest) (auth.LoginResult, error)
	Logout(ctx context.Context, sessionID, source string) error
	Authenticate(ctx context.Context, c auth.Credentials) (auth.Identity, error)
	CSRFToken(sessionID string) string
	VerifyCSRF(sessionID, token string) bool
	BeginEnrollment(ctx context.Context, token, source string, trusted bool) (auth.EnrollmentStart, error)
	FinishEnrollment(ctx context.Context, r auth.EnrollRequest) (auth.LoginResult, error)
	SignInMethods(ctx context.Context) (auth.SignInSettings, error)
	StartOIDC(ctx context.Context, origin string) (auth.OIDCStart, error)
	FinishOIDC(ctx context.Context, c auth.OIDCCallback) (auth.SignInResult, error)
	FinishTOTPStep(ctx context.Context, r auth.TOTPStepRequest) (auth.LoginResult, error)
	TailscaleMatchFor(ctx context.Context, r auth.TailscaleRequest) (auth.TailscaleMatch, error)
	SignInTailscale(ctx context.Context, r auth.TailscaleRequest) (auth.SignInResult, error)
	RefuseTailscale(ctx context.Context, source string, err error) error
	StepUp(ctx context.Context, p core.Principal, sessionID, code string) error
	Elevated(ctx context.Context, sessionID string) (bool, error)
}

var _ Authenticator = (*auth.Service)(nil)

// WebCA is the web certificate root that the controller socket serves. Its
// method set is listen.WebCA's.
type WebCA interface {
	// RootPEM is the root certificate as one PEM CERTIFICATE block.
	RootPEM() []byte
	// Fingerprint is the lowercase hex SHA-256 of the root's DER encoding.
	Fingerprint() string
}

// Config configures New. Every field but UI and Log is required.
type Config struct {
	Dispatcher core.Dispatcher
	Auth       Authenticator
	Registry   *core.Registry
	WebCA      WebCA
	// SchemaVersion returns the highest applied core migration of the
	// controller database, which /healthz reports.
	SchemaVersion func(ctx context.Context) (int, error)
	// HostID is the controller host's id, part of the socket actors.
	HostID string
	// Dev accepts the service's own non-root uid on the controller socket.
	Dev bool
	// Whois runs tailscale.whois.get for addr on the controller host's
	// agent; nil turns Tailscale identity sign-in away.
	Whois func(ctx context.Context, addr netip.Addr) (json.RawMessage, error)
	// UI is the web UI served at /; nil serves none.
	UI fs.FS
	// HealthStatus is the status GET /healthz reports, always with HTTP 200;
	// empty means "ok".
	HealthStatus string
	// Availability is a host's cached answer about a module's actions
	// (dispatch.Dispatcher.Availability); nil answers its route not_found.
	Availability func(ctx context.Context, hostID, moduleID string) (core.ModuleAvailability, error)
	// Log receives internal errors and panics; nil discards.
	Log *slog.Logger
	// Events is the bus GET /api/v1/events streams; nil answers that route
	// with not_found.
	Events *events.Bus
	// Clock times the event streams; nil means core.SystemClock{}.
	Clock core.Clock
	// Extensions are the routes modules and the backup package contribute
	// (spec 1.12): web routes join the network mux, socket routes the
	// controller socket's.
	Extensions []ext.Route
}

// Server serves the API. Its handlers are safe for concurrent use.
type Server struct {
	cfg        Config
	log        *slog.Logger
	mux        *http.ServeMux
	handler    http.Handler
	socket     http.Handler   // SocketHandler's answer, built once by New
	streamMux  *http.ServeMux // the contributed web stream routes' patterns
	listeners  atomic.Pointer[func() ListenerState]
	tailscale  atomic.Pointer[func() []netip.Addr]
	whoisLimit whoisThrottle

	streamsDone  chan struct{} // closed by CloseStreams
	closeStreams sync.Once
	// longLived counts the long-lived requests (event streams, terminals,
	// file transfers) and holds the terminal tickets; CloseStreams ends them
	// all.
	longLived longLived
	// transferIdle is TransferChunkTimeout; tests shorten it.
	transferIdle time.Duration
	// bridgeStep, set only by tests, sees each step a terminal bridge took:
	// "idle" as it waits with no ping out, with its next timer's deadline;
	// "ping" with the pong deadline it armed; and "data" once a browser data
	// frame has counted as activity.
	bridgeStep func(step string, next time.Time)
}

// ListenerState is the listener state the UI footer shows (spec section 13):
// whether a Tailscale listener is bound, and the listener service's message.
type ListenerState struct {
	TailscaleBound bool   `json:"tailscaleBound"`
	Message        string `json:"message"`
}

const listenersNotStarted = "The listeners are not started yet."

// SetListenerState sets the source of the listener state the API reports.
// The listener service is started with Handler, so it exists only after New;
// the source is therefore set late, and may be set while requests are
// served. A nil source reports that the listeners are not started.
func (s *Server) SetListenerState(state func() ListenerState) {
	if state == nil {
		s.listeners.Store(nil)
		return
	}
	s.listeners.Store(&state)
}

// SetTailscaleAddrs sets the source of the served Tailscale addresses that
// TrustedListener accepts. Like SetListenerState it is set after New, while
// requests may be served; nil clears it, and then no Tailscale address is
// trusted.
func (s *Server) SetTailscaleAddrs(addrs func() []netip.Addr) {
	if addrs == nil {
		s.tailscale.Store(nil)
		return
	}
	s.tailscale.Store(&addrs)
}

// TrustedListener reports whether r arrived on a loopback or served Tailscale
// listener: its local address is loopback, or one of the addresses the
// SetTailscaleAddrs source returns. A request a runtime listener proxied is
// never trusted, and neither is one without a TCP local address.
func (s *Server) TrustedListener(r *http.Request) bool {
	if _, proxied := core.ProxiedFrom(r.Context()); proxied {
		return false
	}
	local, ok := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
	if !ok {
		return false
	}
	addr := local.AddrPort().Addr().Unmap()
	if addr.IsLoopback() {
		return true
	}
	if addrs := s.tailscale.Load(); addrs != nil {
		return slices.Contains((*addrs)(), addr)
	}
	return false
}

// listenerState reads the source SetListenerState set.
func (s *Server) listenerState() ListenerState {
	if state := s.listeners.Load(); state != nil {
		return (*state)()
	}
	return ListenerState{Message: listenersNotStarted}
}

// New returns a server for cfg. It fails when a contributed route is
// malformed or clashes with another route of its surface.
func New(cfg Config) (*Server, error) {
	if cfg.Dispatcher == nil || cfg.Auth == nil || cfg.Registry == nil || cfg.WebCA == nil ||
		cfg.SchemaVersion == nil || cfg.HostID == "" {
		return nil, errors.New("api: Config needs Dispatcher, Auth, Registry, WebCA, SchemaVersion and HostID")
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.Clock == nil {
		cfg.Clock = core.SystemClock{}
	}
	s := &Server{cfg: cfg, log: cfg.Log, mux: http.NewServeMux(), streamsDone: make(chan struct{}),
		transferIdle: TransferChunkTimeout}
	for _, rt := range s.networkRoutes() {
		h := rt.handler
		if !rt.public {
			h = requireCaller(s.log, h)
		}
		s.mux.Handle(rt.method+" "+rt.path, h)
	}
	for _, rt := range cfg.Extensions {
		if err := checkExtension(rt); err != nil {
			return nil, err
		}
	}
	if err := s.mountWebExtensions(); err != nil {
		return nil, err
	}
	if err := s.checkWebDocument(); err != nil {
		return nil, err
	}
	s.mux.HandleFunc("/", s.networkFallback)
	s.handler = securityHeaders(recoverPanics(s.log, s.authenticate(s.mux)))
	socket, err := s.buildSocketHandler()
	if err != nil {
		return nil, err
	}
	s.socket = socket
	return s, nil
}

// Handler serves the network listeners. A request is HTTPS exactly when
// Request.TLS is set, which picks the session cookie and HSTS.
func (s *Server) Handler() http.Handler { return s.handler }

// caller is the authenticated party of a request.
type caller struct {
	principal core.Principal
	identity  auth.Identity // zero on the controller socket
	session   string        // the session cookie's value, for a session principal only
}

type callerKey struct{}

func withCaller(ctx context.Context, c caller) context.Context {
	return context.WithValue(ctx, callerKey{}, c)
}

func callerFrom(ctx context.Context) (caller, bool) {
	c, ok := ctx.Value(callerKey{}).(caller)
	return c, ok
}

// sessionCookieName is the session cookie of the listener r arrived on.
func sessionCookieName(r *http.Request) string {
	if r.TLS != nil {
		return SessionCookieSecure
	}
	return SessionCookiePlain
}

// clientAddr is the host part of the peer address. Forwarded headers are
// ignored; only a runtime listener names the client, from the one header
// its proxy sets (spec 1.10), and then the address keeps both ends as
// "<client> via <proxy>": that text is what the audit log and the principal
// record, and the login limits key on the client address in core.Proxied.
func clientAddr(r *http.Request) string {
	if p, ok := core.ProxiedFrom(r.Context()); ok {
		return p.Client.String() + " via " + p.Transport.Addr().String()
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// clientPeer is the transport's peer of r, an IPv4-mapped address unmapped,
// or for a request through a runtime listener the client its proxy named,
// whose port the proxy does not pass on. A request without an IP peer, such
// as one on a Unix socket, has none.
func clientPeer(r *http.Request) (core.Peer, bool) {
	if p, ok := core.ProxiedFrom(r.Context()); ok {
		return core.Peer{Addr: p.Client}, true
	}
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return core.Peer{}, false
	}
	return core.Peer{Addr: ap.Addr().Unmap(), Port: ap.Port()}, true
}

type access int

const (
	accessAuthenticated access = iota // credentials required
	accessPublic                      // credentials ignored
	accessOptional                    // valid credentials used, invalid ones ignored
)

// routeAccess is the public list of spec section 12: login, the enrollment
// link's routes (M10 spec section 1.5), the sign-in method routes (C8),
// /healthz, and GET or HEAD of the UI's
// files and index fallback. Everything else, on any
// method and any path, needs credentials.
func routeAccess(method, path string) access {
	get := method == http.MethodGet || method == http.MethodHead
	switch {
	case method == http.MethodPost && (path == loginPath || path == enrollBeginPath || path == enrollFinishPath || path == totpStepPath):
		return accessPublic
	case (get || method == http.MethodPost) && path == tailscalePath:
		return accessPublic
	case get && (path == oidcStartPath || path == oidcCallbackPath || path == methodsPath):
		return accessPublic
	case get && path == healthzPath:
		return accessOptional
	case get && !isAPIPath(path):
		return accessPublic
	default:
		return accessAuthenticated
	}
}

// streamRoute reports whether r asks for a stream: GET or HEAD of
// /api/v1/events, of a relay, /api/v1/hosts/{host}/streams/{module}/{name},
// or of a channel, /api/v1/hosts/{host}/channels/{module}/{name}.
// Its credentials are checked passively, so a stream never extends its
// session's idle limit.
func streamRoute(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	if r.URL.Path == "/api/v1/events" {
		return true
	}
	seg := strings.Split(r.URL.Path, "/")
	return len(seg) == 8 && seg[0] == "" && seg[1] == "api" && seg[2] == "v1" && seg[3] == "hosts" && seg[4] != "" &&
		(seg[5] == "streams" || seg[5] == "channels") && seg[6] != "" && seg[7] != ""
}

// unattendedHeader marks a request of a page that nobody has used for a minute. It
// can only shorten its own session, so nothing else has to vouch for it.
const unattendedHeader = "X-Darkpanel-Unattended"

func safeMethod(method string) bool {
	return method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions
}

// identify authenticates r. When an Authorization header is present only
// its bearer token counts and the cookie is never read (spec section 9). A
// stream request is authenticated passively (streamRoute, and the
// contributed stream routes), and so are a file transfer (transferRoute) and a
// request that the page sent by itself while nobody used it (unattendedHeader).
func (s *Server) identify(r *http.Request) (caller, error) {
	var session string
	if ck, err := r.Cookie(sessionCookieName(r)); err == nil {
		session = ck.Value
	}
	id, err := s.cfg.Auth.Authenticate(r.Context(), auth.Credentials{
		Authorization: r.Header.Values("Authorization"),
		Session:       session,
		Source:        clientAddr(r),
		Passive:       streamRoute(r) || transferRoute(r) || s.extensionStreamRoute(r) || r.Header.Get(unattendedHeader) != "",
	})
	if err != nil {
		return caller{}, err
	}
	c := caller{principal: id.Principal, identity: id}
	if id.FromSession {
		c.session = session
	}
	return c, nil
}

// authenticate is the one authentication middleware of the network
// listeners: it denies every request whose route is not public unless it
// carries valid credentials, and a session request with an unsafe method
// unless its CSRF token matches. It records the request's peer for the guard
// context (spec 1.5).
func (s *Server) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if peer, ok := clientPeer(r); ok {
			r = r.WithContext(core.WithClientPeer(r.Context(), peer))
		}
		if err := proxiedOrigin(r); err != nil {
			writeProblem(w, s.log, err)
			return
		}
		switch routeAccess(r.Method, r.URL.Path) {
		case accessPublic:
			next.ServeHTTP(w, r)
			return
		case accessOptional:
			if c, err := s.identify(r); err == nil {
				r = r.WithContext(withCaller(r.Context(), c))
			}
			next.ServeHTTP(w, r)
			return
		}
		c, err := s.identify(r)
		if err != nil {
			writeProblem(w, s.log, err)
			return
		}
		if c.identity.FromSession && !safeMethod(r.Method) && !s.cfg.Auth.VerifyCSRF(c.session, r.Header.Get(CSRFHeader)) {
			writeProblem(w, s.log, errcode.New(errcode.CSRF, "missing or invalid "+CSRFHeader+" header"))
			return
		}
		next.ServeHTTP(w, r.WithContext(withCaller(r.Context(), c)))
	})
}

// proxiedOrigin refuses an unsafe request through a runtime listener whose
// Origin names another site than the exposure's public host. Browsers send
// Origin on every cross-site unsafe request, and a request from the panel's
// own pages names the public host; requests on other listeners keep the
// CSRF token alone.
func proxiedOrigin(r *http.Request) error {
	p, ok := core.ProxiedFrom(r.Context())
	if !ok || safeMethod(r.Method) {
		return nil
	}
	origin := r.Header.Values("Origin")
	if len(origin) == 0 || (len(origin) == 1 && origin[0] == "https://"+p.PublicHost) {
		return nil
	}
	return errcode.New(errcode.CSRF, "the request's Origin is not https://"+p.PublicHost)
}

// requireCaller refuses a request that reached a protected handler without
// a caller. authenticate already guarantees one; this keeps a mistake in
// routeAccess from exposing a handler.
func requireCaller(log *slog.Logger, next http.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := callerFrom(r.Context()); !ok {
			writeProblem(w, log, errcode.New(errcode.AuthRequired, "authentication required"))
			return
		}
		next.ServeHTTP(w, r)
	}
}

// networkFallback serves the UI for GET and HEAD outside the API, and
// answers not_found or method_not_allowed for everything else that no route
// matched, only once the request is authenticated.
func (s *Server) networkFallback(w http.ResponseWriter, r *http.Request) {
	if routeAccess(r.Method, r.URL.Path) == accessPublic && !isAPIPath(r.URL.Path) {
		if !serveUI(w, r, s.cfg.UI) {
			writeProblem(w, s.log, errcode.New(errcode.NotFound, "no such page"))
		}
		return
	}
	if _, ok := callerFrom(r.Context()); !ok {
		writeProblem(w, s.log, errcode.New(errcode.AuthRequired, "authentication required"))
		return
	}
	s.unrouted(w, r, s.mux, s.cfg.UI != nil)
}

// unrouted answers a request no route of mux matched: method_not_allowed
// with Allow when another method has a route at the path, else not_found.
// With ui, every path outside the API allows GET and HEAD.
func (s *Server) unrouted(w http.ResponseWriter, r *http.Request, mux *http.ServeMux, ui bool) {
	allow := []string{http.MethodGet, http.MethodHead}
	if !ui || isAPIPath(r.URL.Path) {
		allow = allowedMethods(mux, r)
	}
	if len(allow) == 0 {
		writeProblem(w, s.log, errcode.New(errcode.NotFound, "no such route"))
		return
	}
	w.Header().Set("Allow", strings.Join(allow, ", "))
	writeProblem(w, s.log, errcode.New(errcode.MethodNotAllowed, r.Method+" is not allowed here"))
}

// allowedMethods lists the methods that a route other than the fallback
// serves at r's path.
func allowedMethods(mux *http.ServeMux, r *http.Request) []string {
	var allow []string
	for _, m := range []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		probe := r.Clone(r.Context())
		probe.Method = m
		if _, pattern := mux.Handler(probe); pattern != "" && pattern != "/" {
			allow = append(allow, m)
		}
	}
	return allow
}
