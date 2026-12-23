package server

import (
	"fmt"
	"net/netip"

	"github.com/darkraise/darkpanel/internal/controller/audit"
	"github.com/darkraise/darkpanel/internal/controller/backup"
	"github.com/darkraise/darkpanel/internal/controller/dispatch"
	"github.com/darkraise/darkpanel/internal/controller/events"
	"github.com/darkraise/darkpanel/internal/controller/fleet"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/ext"
	"github.com/darkraise/darkpanel/internal/modules"
)

// The controller's own types are what the extension package's interfaces
// describe, so contributions get them without adapters.
var (
	_ ext.Publisher      = (*events.Bus)(nil)
	_ ext.Dispatcher     = (*dispatch.Dispatcher)(nil)
	_ ext.Resources      = (*dispatch.Dispatcher)(nil)
	_ core.HostDirectory = (*dispatch.Hosts)(nil)
	_ core.Audit         = (*audit.Store)(nil)
	_ backup.TokenIssuer = (*fleet.Authority)(nil)
)

// controllerFunc is a contribution given as a function, such as the
// Contribute method of a backup.Backup built from the server's backup.Config.
type controllerFunc func(deps ext.Deps) ([]ext.Route, []ext.Service, error)

func (f controllerFunc) Controller(deps ext.Deps) ([]ext.Route, []ext.Service, error) { return f(deps) }

// contributor is one controller contribution and the name its errors carry.
type contributor struct {
	name string
	c    ext.Controller
}

// backupConfig is what the server gives the backup package beside ext.Deps.
// Tokens stays a nil interface while there is no fleet authority: a typed nil
// pointer would pass the backup package's nil check and look like an issuer.
func (s *Server) backupConfig() backup.Config {
	cfg := backup.Config{KeyFile: s.opts.Paths.ControllerKey, AgentAdvertise: s.opts.AgentAdvertise}
	if s.authority != nil {
		cfg.Tokens = s.authority
	}
	return cfg
}

// extDeps is what the assembly gives controller contributions (spec 1.12).
func (s *Server) extDeps() ext.Deps {
	return ext.Deps{
		DB: s.controllerDB, Sealer: s.controllerSealer, Clock: s.clock, Log: s.log, Hosts: s.hosts,
		Dispatch: s.dispatcher, Events: s.events, Listeners: s.runtimeListeners, Audit: s.auditLog, LocalHostID: s.localHostID,
		Notifier: s.notifier, Resources: s.dispatcher, AgentAddr: s.agentAddr,
	}
}

// agentAddr is where the live session of hostID's agent comes from. The
// embedded agent has none and is always there.
func (s *Server) agentAddr(hostID string) (netip.Addr, bool) {
	if s.sessions == nil {
		return netip.IPv6Loopback(), hostID == s.localHostID
	}
	return s.sessions.PeerOf(hostID)
}

// contributions calls Controller on every compiled-in module that has a
// controller-side contribution and whose controller migrations applied, on
// Options.Contributors, and on the Contribute method of a backup.Backup built
// from backupConfig, in that order, and returns their routes and services.
// A contribution's error fails startup.
func (s *Server) contributions() ([]ext.Route, []ext.Service, error) {
	var all []contributor
	for _, m := range modules.All() {
		if c, ok := m.(ext.Controller); ok && !s.unmigrated[m.Manifest().ID] {
			all = append(all, contributor{name: "module " + m.Manifest().ID, c: c})
		}
	}
	for i, c := range s.opts.Contributors {
		all = append(all, contributor{name: fmt.Sprintf("contributor %d", i), c: c})
	}
	all = append(all, contributor{name: "backup", c: controllerFunc(backup.New(s.backupConfig()).Contribute)})
	deps := s.extDeps()
	var routes []ext.Route
	var services []ext.Service
	for _, c := range all {
		r, svc, err := c.c.Controller(deps)
		if err != nil {
			return nil, nil, fmt.Errorf("server: the controller contribution of %s: %w", c.name, err)
		}
		routes = append(routes, r...)
		services = append(services, svc...)
	}
	return routes, services, nil
}
