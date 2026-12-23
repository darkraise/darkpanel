// Package server assembles `darkpanel serve` (spec section 1): the controller
// with its agent listener, or, with the development-only embedded agent, the
// controller and the M1 in-process agent in one process. Start opens the
// stores and starts the services and listeners in the order the spec sets;
// Shutdown stops them in reverse.
package server

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/oklog/ulid/v2"
	"golang.org/x/sys/unix"

	"github.com/darkraise/darkpanel/internal/buildinfo"
	"github.com/darkraise/darkpanel/internal/controller/auth"
	"github.com/darkraise/darkpanel/internal/controller/listen"
	"github.com/darkraise/darkpanel/internal/controller/rollout"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/ext"
	"github.com/darkraise/darkpanel/internal/core/secret"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/modules"
	"github.com/darkraise/darkpanel/internal/paths"
)

// LockName is the single-instance lock file, taken in the controller
// socket's directory and in the controller's data directory, and in the
// agent's with the embedded agent, so two serves that share either the
// socket or a database refuse each other.
const LockName = "controller.lock"

// BackupsKept is how many migration backups the controller database keeps.
const BackupsKept = 5

// How long a shutdown takes. systemd kills the controller TimeoutStopSec after
// it was asked to stop and calls that a failure, which rolls back an update that
// runs, so nothing may hold the shutdown up for as long as it likes.
const (
	// RequestGrace is how long the requests that run may go on. Then their
	// contexts end.
	RequestGrace = 2 * time.Second
	// requestEnd is how long they, and the services, may take to end after that.
	requestEnd = time.Second
	// ChangeGrace is how long the changes that the controller makes itself may go
	// on. The rest of ShutdownTimeout is for recording what was cut off then.
	ChangeGrace = 5 * time.Second
	// ShutdownTimeout bounds the whole shutdown. What still runs then ends with
	// the process, and the next start finds it as after a power cut.
	ShutdownTimeout = 7 * time.Second
	// stepLeast is what a step has although another one used up the time.
	stepLeast = 100 * time.Millisecond
)

// lockStep names the Shutdown steps that release the locks.
const lockStep = "lock"

// timeFormat is the fixed-width RFC 3339 UTC form of every stored time.
const timeFormat = "2006-01-02T15:04:05.000000000Z"

// Options configure Start. Paths is required. Production passes
// paths.Resolve(dev), the parsed --listen and --agent-listen values, the
// --agent-advertise address and nil or zero for every other field; tests
// override the rest.
type Options struct {
	Paths paths.Paths
	// Listen are the listeners to serve, from listen.ParseSpecs; nil means
	// the defaults, loopback and tailscale.
	Listen []listen.Spec
	// Dev accepts the service's own non-root uid on the controller socket.
	Dev bool
	// Clock is nil for core.SystemClock.
	Clock core.Clock
	// Log is nil to discard the service log.
	Log *slog.Logger
	// Hostname is nil for os.Hostname.
	Hostname func() (string, error)
	// Bind is nil for listen.Bind.
	Bind listen.BindFunc
	// Interfaces is nil for listen.SystemInterfaceAddrs.
	Interfaces listen.InterfaceAddrs
	// ListenSocket is nil for api.ListenSocket.
	ListenSocket func(path string) (net.Listener, error)
	// AuthParams is zero for auth.DefaultParams.
	AuthParams auth.Params
	// EmbeddedAgent runs the M1 in-process agent over agent.db and the agent
	// key instead of the agent listener; only --dev may set it.
	EmbeddedAgent bool
	// AgentListen are the agent listener's extra binds, from
	// listen.ParseAgentListen.
	AgentListen []netip.AddrPort
	// AgentAdvertise is the address an enrollment token carries when the
	// request names none; empty means there is none.
	AgentAdvertise string
	// AgentBind is nil for listen.Bind.
	AgentBind listen.BindFunc
	// HealthStatus is the status /healthz reports; empty means ok.
	HealthStatus string
	// ReleaseIndex is the release index the update scheduler reads; nil
	// means the published index under trustedkeys.BaseURL().
	ReleaseIndex rollout.ReleaseSource
	// Contributors are controller contributions beside the compiled-in
	// modules' and the backup package's (spec 1.12); production passes nil.
	Contributors []ext.Controller
}

// closer is one thing Shutdown stops, in reverse order of acquisition.
type closer struct {
	name  string
	close func(ctx context.Context) error
}

// Server is one running controller, with its agent listener or its embedded
// agent.
type Server struct {
	opts     Options
	clock    core.Clock
	log      *slog.Logger
	hostname string // "" when unknown

	controllerDB *store.DB
	agentDB      *store.DB
	// unmigrated holds the modules whose controller migrations failed; they
	// contribute nothing, since their tables may be missing.
	unmigrated       map[string]bool
	controllerSealer *secret.Sealer
	agentSealer      *secret.Sealer
	localHostID      string

	services
	listeners

	// requests is the base context of every request; cutRequests ends it.
	requests    context.Context
	cutRequests context.CancelFunc
	// changes ends when the controller's own changes may not go on any more.
	changes    context.Context
	cutChanges context.CancelFunc

	mu      sync.Mutex // serialises Shutdown
	closers []closer
	// requestSteps is the first of closers that ends with the requests, by
	// requestEnd after RequestGrace.
	requestSteps int
	shutdown     bool
	err          error
}

// Start opens the stores and starts the services and the listeners. On an
// error it stops what it started and returns the error.
func Start(ctx context.Context, opts Options) (*Server, error) {
	if opts.Paths == (paths.Paths{}) {
		return nil, errors.New("server: Options.Paths is required")
	}
	s := &Server{opts: opts, clock: opts.Clock, log: opts.Log}
	s.requests, s.cutRequests = context.WithCancel(context.Background())
	s.changes, s.cutChanges = context.WithCancel(context.Background())
	if s.clock == nil {
		s.clock = core.SystemClock{}
	}
	if s.log == nil {
		s.log = slog.New(slog.DiscardHandler)
	}
	for _, step := range []func(context.Context) error{s.openStorage, s.startServices, s.startListeners} {
		if err := step(ctx); err != nil {
			return nil, errors.Join(err, s.Shutdown(context.WithoutCancel(ctx)))
		}
	}
	return s, nil
}

// onShutdown registers a step for Shutdown, which runs the steps in reverse.
func (s *Server) onShutdown(name string, stop func(ctx context.Context) error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closers = append(s.closers, closer{name, stop})
}

// onStop registers stop, which asks what runs to end and waits until it has.
// Shutdown gives it up when the time is over, and after stepLeast at the
// earliest.
func (s *Server) onStop(name string, stop func()) {
	s.onShutdown(name, func(ctx context.Context) error {
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			stop()
		}()
		select {
		case <-stopped:
			return nil
		case <-ctx.Done():
		}
		select {
		case <-stopped:
			return nil
		case <-time.After(stepLeast):
			return ctx.Err()
		}
	})
}

// Shutdown stops everything Start started, in reverse order, one step at a
// time, within ShutdownTimeout or until ctx ends. Streams end at once, other
// requests once RequestGrace is over, and the controller's own changes once
// ChangeGrace is. A step that would wait longer than it may is given up and
// logged, which is no error. The locks are then kept until the process exits:
// what still runs may change the host, and another serve must not recover its
// change meanwhile. A second call, concurrent or later, waits for the first and
// returns its result.
func (s *Server) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.shutdown {
		return s.err
	}
	s.shutdown = true
	s.topo.close()
	if s.apiServer != nil {
		s.apiServer.CloseStreams()
	}
	defer s.cutRequests()
	defer time.AfterFunc(RequestGrace, s.cutRequests).Stop()
	defer s.cutChanges()
	defer time.AfterFunc(ChangeGrace, s.cutChanges).Stop()
	ctx, cancel := context.WithTimeout(ctx, ShutdownTimeout)
	defer cancel()
	requests, cancel := context.WithTimeout(ctx, RequestGrace+requestEnd)
	defer cancel()
	var errs []error
	cut := false
	for i := len(s.closers) - 1; i >= 0; i-- {
		c, limit := s.closers[i], ctx
		if i >= s.requestSteps {
			limit = requests
		}
		if c.name == lockStep && cut {
			s.log.Warn("server: the lock is kept until the process exits, since something may still run")
			continue
		}
		switch err := c.close(limit); {
		case errors.Is(err, context.DeadlineExceeded):
			cut = true
			s.log.Warn("server: the shutdown cut off what a step still waited for", "step", c.name, "err", err)
		case err != nil:
			errs = append(errs, fmt.Errorf("server: stop %s: %w", c.name, err))
		}
	}
	s.closers = nil
	s.err = errors.Join(errs...)
	return s.err
}

// openStorage creates the directories, checks the socket's directory, loads
// or creates the keys, takes the single-instance locks, opens the databases,
// migrates the controller database and records the local host. Only the
// embedded agent opens agent.db and the agent key: the controller alone
// leaves the agent's files to the agent, which runs as another user.
func (s *Server) openStorage(ctx context.Context) error {
	p := s.opts.Paths
	runDir := filepath.Dir(p.ControllerSocket)
	dirs := []string{runDir, p.ControllerDir}
	if s.opts.EmbeddedAgent {
		dirs = append(dirs, p.AgentDir)
		if err := p.MkdirAll(); err != nil {
			return err
		}
	} else {
		for _, d := range []string{p.ControllerDir, filepath.Dir(p.ControllerKey), runDir} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				return fmt.Errorf("server: create %s: %w", d, err)
			}
		}
	}
	if err := checkPrivateDir(runDir); err != nil {
		return err
	}
	var err error
	if s.controllerSealer, err = loadSealer(p.ControllerKey); err != nil {
		return err
	}
	if s.opts.EmbeddedAgent {
		if s.agentSealer, err = loadSealer(p.AgentKey); err != nil {
			return err
		}
	}
	locked := map[string]bool{}
	for _, dir := range dirs {
		// flock refuses a second lock on one file even within a process.
		if dir = filepath.Clean(dir); locked[dir] {
			continue
		}
		locked[dir] = true
		if err := s.lock(filepath.Join(dir, LockName)); err != nil {
			return err
		}
	}
	if s.controllerDB, err = s.openDB(ctx, "controller database", p.ControllerDB()); err != nil {
		return err
	}
	if s.opts.EmbeddedAgent {
		if s.agentDB, err = s.openDB(ctx, "agent database", p.AgentDB()); err != nil {
			return err
		}
	}
	if err := s.migrateController(ctx); err != nil {
		return err
	}
	return s.ensureLocalHost(ctx)
}

// checkPrivateDir refuses a directory that another user could write, so no
// one else can replace the controller socket or the lock file (register row
// 69, obligation 4).
func checkPrivateDir(dir string) error {
	st, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("server: %w", err)
	}
	if !st.IsDir() {
		return fmt.Errorf("server: the controller socket directory %s is not a directory", dir)
	}
	if st.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("server: the controller socket directory %s is writable by group or other; run chmod 700 %s", dir, dir)
	}
	if sys, ok := st.Sys().(*syscall.Stat_t); ok && int64(sys.Uid) != int64(os.Geteuid()) {
		return fmt.Errorf("server: the controller socket directory %s is owned by uid %d, not by this process's uid %d", dir, sys.Uid, os.Geteuid())
	}
	return nil
}

func loadSealer(path string) (*secret.Sealer, error) {
	key, err := secret.LoadOrCreateKey(path)
	if err != nil {
		return nil, err
	}
	return secret.NewSealer(key)
}

// lock takes an exclusive flock on path, held until Shutdown, so a second
// serve on the same paths fails before it opens a database or touches the
// socket (register row 76).
func (s *Server) lock(path string) error {
	// A raw descriptor rather than an *os.File: no finalizer closes a lock
	// that Shutdown keeps before the process exits.
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_CREAT|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return fmt.Errorf("server: open the lock file: %w", err)
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = unix.Close(fd)
		if errors.Is(err, unix.EWOULDBLOCK) {
			return fmt.Errorf("server: another darkpanel serve holds %s; stop it first", path)
		}
		return fmt.Errorf("server: lock %s: %w", path, err)
	}
	// Closing the file releases the lock. The file stays, so a waiting
	// serve never locks a file that a third one has just replaced.
	s.onShutdown(lockStep, func(context.Context) error { return unix.Close(fd) })
	return nil
}

func (s *Server) openDB(ctx context.Context, name, path string) (*store.DB, error) {
	db, err := store.Open(ctx, path)
	if err != nil {
		return nil, err
	}
	s.onShutdown(name, func(context.Context) error { return db.Close() })
	return db, nil
}

// migrateController applies the core controller migrations and then each
// module's controller migrations. A failed module migration is logged and
// does not stop startup (R9); the error may quote SQL, so it is only logged.
func (s *Server) migrateController(ctx context.Context) error {
	coreSet, err := store.CoreMigrations(store.SideController)
	if err != nil {
		return err
	}
	var sets []store.MigrationSet
	for _, m := range modules.All() {
		man := m.Manifest()
		if fsys, ok := man.Migrations[core.SideController]; ok && fsys != nil {
			sets = append(sets, store.MigrationSet{Module: man.ID, FS: fsys})
		}
	}
	res, err := store.Migrate(ctx, s.controllerDB, store.MigrateOptions{
		Side: store.SideController, BinaryVersion: buildinfo.Version, BackupRoot: s.opts.Paths.ControllerBackups(),
		Keep: BackupsKept, Now: s.clock.Now(),
	}, coreSet, sets)
	if err != nil {
		return fmt.Errorf("server: controller migrations: %w", err)
	}
	if res.BackupDir != "" {
		s.log.Info("server: controller database backed up before migrating", "dir", res.BackupDir)
	}
	if res.PruneErr != nil {
		s.log.Warn("server: old controller database backups could not be pruned", "error", res.PruneErr)
	}
	s.unmigrated = make(map[string]bool, len(res.Failed))
	for _, f := range res.Failed {
		s.log.Error("server: module controller migrations failed", "module", f.Module, "error", f.Err)
		s.unmigrated[f.Module] = true
	}
	return nil
}

// ensureLocalHost creates this host's core_hosts row and core_meta's
// local_host_id on the first start, named from the hostname, and reads the
// id on every later start.
func (s *Server) ensureLocalHost(ctx context.Context) error {
	hostname := "localhost"
	lookup := s.opts.Hostname
	if lookup == nil {
		lookup = os.Hostname
	}
	if h, err := lookup(); err != nil || h == "" {
		s.log.Warn("server: the hostname is unknown; the local host is named localhost", "error", err)
	} else {
		hostname, s.hostname = h, h
	}
	err := s.controllerDB.Write(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `SELECT value FROM core_meta WHERE key = 'local_host_id'`).Scan(&s.localHostID)
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		now := s.clock.Now().UTC()
		id := ulid.MustNew(ulid.Timestamp(now), rand.Reader).String()
		if _, err := tx.ExecContext(ctx, `INSERT INTO core_hosts (id, name, is_local, created_at) VALUES (?, ?, 1, ?)`,
			id, hostname, now.Format(timeFormat)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO core_meta (key, value) VALUES ('local_host_id', ?)`, id); err != nil {
			return err
		}
		s.localHostID = id
		return nil
	})
	if err != nil {
		return fmt.Errorf("server: local host record: %w", err)
	}
	return nil
}
